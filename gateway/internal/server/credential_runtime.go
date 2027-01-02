package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"time"
)

// ErrCredentialTargetUnenrolled refuses to materialize credential payload for
// a live target whose Agent session did not authenticate with a target
// enrollment token. Such a session is not this target and must never receive
// credential material.
var ErrCredentialTargetUnenrolled = errors.New("credential_target_unenrolled")

func validateCredentialMaterializationMetadata(materialization agentserver.CredentialMaterialization) error {
	if !agentserver.ValidCredentialMetadataToken(materialization.CredentialID, 128) ||
		!agentserver.ValidCredentialMetadataToken(materialization.GrantID, 128) ||
		!agentserver.ValidCredentialMetadataToken(materialization.VersionID, 128) ||
		strings.TrimSpace(materialization.Namespace) != materialization.Namespace ||
		!agentserver.ValidKubernetesCredentialName(materialization.Namespace) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.ResourceName != "" &&
		(strings.TrimSpace(materialization.ResourceName) != materialization.ResourceName ||
			!agentserver.ValidKubernetesCredentialName(materialization.ResourceName)) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	switch materialization.SecretType {
	case "", "Opaque", "kubernetes.io/dockerconfigjson", "kubernetes.io/tls":
	default:
		return errors.New("credential_materialization_metadata_invalid")
	}
	switch materialization.Status {
	case "planned", "verified", "outcome_unknown":
	default:
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.ResourceVersion != "" &&
		(!agentserver.ValidCredentialMetadataToken(materialization.ResourceVersion, 256) ||
			agentserver.CredentialScalarContainsInlineMaterial(materialization.ResourceVersion)) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.Digest != "" &&
		(strings.TrimSpace(materialization.Digest) != materialization.Digest ||
			!agentserver.ValidCredentialSHA256Digest(materialization.Digest)) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.Fingerprint != "" &&
		(strings.TrimSpace(materialization.Fingerprint) != materialization.Fingerprint ||
			!agentserver.ValidCredentialSHA256Digest(materialization.Fingerprint)) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, materialization.ExpiresAt); err != nil {
			return errors.New("credential_materialization_metadata_invalid")
		}
	}
	if materialization.ContextKind != "" {
		switch materialization.ContextKind {
		case "helm-native":
			if !agentserver.ValidNativeHelmSocketPath(materialization.ContextSocket) || materialization.SecretType != "" {
				return errors.New("credential_materialization_metadata_invalid")
			}
		case agentserver.RuntimeOpaqueContextKind:
			if !agentserver.ValidRuntimeOpaqueEnvPath(materialization.ContextSocket) || materialization.SecretType != "" {
				return errors.New("credential_materialization_metadata_invalid")
			}
		default:
			return errors.New("credential_materialization_metadata_invalid")
		}
	}
	if materialization.ErrorCategory != "" && !agentserver.ValidCredentialErrorCategory(materialization.ErrorCategory) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	for _, key := range materialization.Keys {
		if !agentserver.ValidCredentialMetadataToken(key, 253) || agentserver.CredentialScalarContainsInlineMaterial(key) {
			return errors.New("credential_materialization_metadata_invalid")
		}
	}
	if materialization.PreviousVersionID != "" &&
		(!strings.HasPrefix(materialization.PreviousVersionID, "credver_") ||
			!agentserver.ValidLowerHex(strings.TrimPrefix(materialization.PreviousVersionID, "credver_"), 24)) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	return nil
}

// materializeOption adjusts one materialization without changing the call
// sites that do not need it.
type materializeOption func(*agentserver.CredentialMaterializeRequest)

// materializeAuthfileOnly asks the Agent to restore only its OCI authfile and
// leave the Kubernetes Secret alone.
func materializeAuthfileOnly(request *agentserver.CredentialMaterializeRequest) {
	request.AuthfileOnly = true
}

func (h *GatewayHub) materializeCredentialVersion(
	ctx context.Context,
	cluster string,
	instance string,
	sessionID string,
	resource CredentialResource,
	version CredentialVersion,
	expectedPreviousVersionID string,
	grantID string,
	ref agentserver.CredentialPlanReference,
	options ...materializeOption,
) (agentserver.CredentialMaterialization, agentserver.CredentialMaterializeRequest, error) {
	return h.materializeCredentialVersionAttempt(
		ctx, cluster, instance, sessionID, resource, version,
		expectedPreviousVersionID, grantID, ref, true, options...,
	)
}

func (h *GatewayHub) materializeCredentialVersionAttempt(
	ctx context.Context,
	cluster string,
	instance string,
	sessionID string,
	resource CredentialResource,
	version CredentialVersion,
	expectedPreviousVersionID string,
	grantID string,
	ref agentserver.CredentialPlanReference,
	recoverBindingFailure bool,
	options ...materializeOption,
) (agentserver.CredentialMaterialization, agentserver.CredentialMaterializeRequest, error) {
	// Gate before decryption: an unenrolled live session never causes payload
	// decryption, intentional metadata, or a send.
	if agent := h.getAgent(cluster, instance); agent != nil && agent.TokenID == "" && !h.opts.AllowUnenrolledCredentialDelivery {
		return agentserver.CredentialMaterialization{}, agentserver.CredentialMaterializeRequest{}, fmt.Errorf(
			"%w: target %s", ErrCredentialTargetUnenrolled, tunnelKey(cluster, instance))
	}
	payload, err := h.credentialStore.ResolveCredentialPayload(resource.ID, version.ID)
	if err != nil {
		return agentserver.CredentialMaterialization{}, agentserver.CredentialMaterializeRequest{}, err
	}
	defer clear(payload)
	requiredKeys := append([]string(nil), ref.Scope.RequiredKeys...)
	if len(requiredKeys) == 0 {
		requiredKeys, err = credentialRequiredKeys(resource.Type, payload)
	}
	if err != nil {
		return agentserver.CredentialMaterialization{}, agentserver.CredentialMaterializeRequest{}, err
	}
	request := agentserver.CredentialMaterializeRequest{
		SessionID: sessionID, Cluster: cluster, Instance: instance,
		CredentialID: resource.ID, GrantID: grantID, VersionID: version.ID,
		CredentialType: resource.Type, Scope: ref.Scope, RequiredKeys: requiredKeys,
		Payload: json.RawMessage(payload),
	}
	if resource.Type == agentserver.CredentialTypeModelProvider && resource.Scope == CredentialScopePersonal {
		request.ModelOwnerID = strings.TrimSpace(resource.OwnerID)
	}
	for _, option := range options {
		if option != nil {
			option(&request)
		}
	}
	intentRequest := request
	intentRequest.Payload = nil
	intent, err := h.credentialStore.RecordCredentialMaterializationIntent(intentRequest)
	if err != nil {
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	toolArgs, err := credentialToolArguments(request)
	if err != nil {
		_ = h.credentialStore.MarkCredentialMaterializationFailed(intent, "credential_request_encode_failed")
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	resultText, err := h.RunInternalToolCall(ctx, cluster, instance, "doops_credential_materialize", toolArgs)
	if err != nil {
		_ = h.credentialStore.MarkCredentialMaterializationFailed(intent, credentialOperationErrorCategory(err))
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	var materialization agentserver.CredentialMaterialization
	if err := json.Unmarshal([]byte(strings.TrimSpace(resultText)), &materialization); err != nil {
		_ = h.credentialStore.MarkCredentialMaterializationUnknown(intent.ID, "credential_materialization_result_invalid")
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	if materialization.CredentialID != resource.ID || materialization.VersionID != version.ID ||
		materialization.Namespace != ref.Scope.Namespace || materialization.Status != "verified" {
		_ = h.credentialStore.MarkCredentialMaterializationUnknown(intent.ID, "credential_materialization_result_mismatch")
		return agentserver.CredentialMaterialization{}, intentRequest, agentserver.ErrCredentialPayloadInvalid
	}
	materialization.GrantID = grantID
	if err := h.validateCredentialMaterializationResult(
		materialization, resource, grantID, ref, requiredKeys, expectedPreviousVersionID,
	); err != nil {
		_ = h.credentialStore.MarkCredentialMaterializationUnknown(intent.ID, err.Error())
		if recoverBindingFailure {
			if recoveryErr := h.recoverRejectedCredentialMaterialization(
				ctx, intentRequest, resource, version, expectedPreviousVersionID, grantID, ref,
			); recoveryErr != nil {
				return agentserver.CredentialMaterialization{}, intentRequest, errors.New("credential_materialization_outcome_unknown")
			}
		}
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	if err := h.credentialStore.CompleteCredentialMaterialization(intent.ID, materialization); err != nil {
		_ = h.credentialStore.MarkCredentialMaterializationUnknown(intent.ID, "credential_materialization_inventory_failed")
		return agentserver.CredentialMaterialization{}, intentRequest, err
	}
	return materialization, intentRequest, nil
}

func credentialMaterializeRequest(
	sessionID string,
	authorized AuthorizedCredentialUse,
	ref agentserver.CredentialPlanReference,
) agentserver.CredentialMaterializeRequest {
	return agentserver.CredentialMaterializeRequest{
		SessionID: sessionID, Cluster: authorized.Grant.Scope.Cluster,
		Instance: authorized.Grant.Scope.Instance, CredentialID: authorized.Resource.ID,
		GrantID: authorized.Grant.ID, VersionID: authorized.Version.ID,
		CredentialType: authorized.Resource.Type, Scope: ref.Scope,
		RequiredKeys: append([]string(nil), ref.Scope.RequiredKeys...),
	}
}

func (h *GatewayHub) recoverRejectedCredentialMaterialization(
	ctx context.Context,
	request agentserver.CredentialMaterializeRequest,
	resource CredentialResource,
	rejectedVersion CredentialVersion,
	expectedPreviousVersionID string,
	grantID string,
	ref agentserver.CredentialPlanReference,
) error {
	if request.AuthfileOnly || request.RuntimeEnvOnly {
		if request.RuntimeEnvOnly {
			_ = h.cleanupRuntimeOpaqueVersion(ctx, request)
		}
		return nil
	}
	if expectedPreviousVersionID == "" {
		return h.cleanupCredentialVersion(ctx, request)
	}
	previous, err := h.credentialStore.CredentialVersionByID(resource.ID, expectedPreviousVersionID)
	if err != nil {
		return err
	}
	if _, _, err := h.materializeCredentialVersionAttempt(
		ctx, request.Cluster, request.Instance, request.SessionID, resource, previous,
		rejectedVersion.ID, grantID, ref, false,
	); err != nil {
		return err
	}
	return h.credentialStore.MarkCredentialMaterializationCleaned(request)
}

func (h *GatewayHub) validateCredentialMaterializationResult(
	materialization agentserver.CredentialMaterialization,
	resource CredentialResource,
	grantID string,
	ref agentserver.CredentialPlanReference,
	requiredKeys []string,
	expectedPreviousVersionID string,
) error {
	if err := validateCredentialMaterializationMetadata(materialization); err != nil {
		return err
	}
	if materialization.ResourceName != agentserver.CredentialSecretName(resource.ID, grantID) ||
		materialization.ResourceVersion == "" || materialization.ErrorCategory != "" ||
		!agentserver.SameCredentialKeys(materialization.Keys, requiredKeys) {
		return errors.New("credential_materialization_metadata_invalid")
	}
	expectedSecretType := "Opaque"
	switch resource.Type {
	case agentserver.CredentialTypeRegistry:
		expectedSecretType = "kubernetes.io/dockerconfigjson"
	case agentserver.CredentialTypeTLS:
		expectedSecretType = "kubernetes.io/tls"
	case agentserver.CredentialTypeHelmRepository, agentserver.CredentialTypeModelProvider:
		expectedSecretType = ""
	case agentserver.CredentialTypeOpaque, agentserver.CredentialTypeGitToken:
		if resource.Type == agentserver.CredentialTypeOpaque && materialization.ContextKind == agentserver.RuntimeOpaqueContextKind {
			expectedSecretType = ""
		}
	default:
		return errors.New("credential_materialization_metadata_invalid")
	}
	if materialization.SecretType != expectedSecretType {
		return errors.New("credential_materialization_metadata_invalid")
	}
	if resource.Type == agentserver.CredentialTypeHelmRepository {
		if materialization.ContextKind != "helm-native" || !agentserver.ValidNativeHelmSocketPath(materialization.ContextSocket) {
			return errors.New("credential_materialization_metadata_invalid")
		}
	} else if resource.Type == agentserver.CredentialTypeOpaque && materialization.ContextKind == agentserver.RuntimeOpaqueContextKind {
		if !agentserver.ValidRuntimeOpaqueEnvPath(materialization.ContextSocket) {
			return errors.New("credential_materialization_metadata_invalid")
		}
	} else if materialization.ContextKind != "" || materialization.ContextSocket != "" {
		return errors.New("credential_materialization_metadata_invalid")
	}
	switch resource.Type {
	case agentserver.CredentialTypeRegistry, agentserver.CredentialTypeHelmRepository, agentserver.CredentialTypeGitToken, agentserver.CredentialTypeModelProvider:
		if resource.Type != agentserver.CredentialTypeRegistry && materialization.Digest == "" {
			return errors.New("credential_materialization_metadata_invalid")
		}
		if resource.Type == agentserver.CredentialTypeRegistry &&
			(ref.Scope.ImageRepository != "" || ref.Scope.ImageDigest != "") && materialization.Digest == "" {
			return errors.New("credential_materialization_metadata_invalid")
		}
		if materialization.Fingerprint != "" || materialization.ExpiresAt != "" {
			return errors.New("credential_materialization_metadata_invalid")
		}
	case agentserver.CredentialTypeTLS:
		if materialization.Digest != "" || materialization.Fingerprint == "" || materialization.ExpiresAt == "" {
			return errors.New("credential_materialization_metadata_invalid")
		}
	case agentserver.CredentialTypeOpaque:
		if materialization.ContextKind == agentserver.RuntimeOpaqueContextKind {
			if materialization.Digest == "" || materialization.Fingerprint != "" || materialization.ExpiresAt != "" {
				return errors.New("credential_materialization_metadata_invalid")
			}
		} else if materialization.Digest != "" || materialization.Fingerprint != "" || materialization.ExpiresAt != "" {
			return errors.New("credential_materialization_metadata_invalid")
		}
	}
	if materialization.PreviousVersionID != "" &&
		materialization.PreviousVersionID != expectedPreviousVersionID {
		return errors.New("credential_materialization_metadata_invalid")
	}
	return nil
}

func credentialToolArguments(request agentserver.CredentialMaterializeRequest) (map[string]any, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var arguments map[string]any
	if err := json.Unmarshal(encoded, &arguments); err != nil {
		return nil, err
	}
	return arguments, nil
}

func credentialReferenceFromRequest(request agentserver.CredentialMaterializeRequest) agentserver.CredentialPlanReference {
	return agentserver.CredentialPlanReference{Scope: request.Scope}
}

func credentialMaterializationContextKey(request agentserver.CredentialMaterializeRequest) string {
	scopeJSON, _ := json.Marshal(agentserver.NormalizeCredentialGrantScope(request.Scope))
	parts := []string{
		request.Cluster, request.Instance, request.GrantID, string(scopeJSON),
	}
	if request.RuntimeEnvOnly && strings.TrimSpace(request.SessionID) != "" {
		parts = append(parts, "runtime-env", strings.TrimSpace(request.SessionID))
	}
	return strings.Join(parts, "\x00")
}

func credentialOperationErrorCategory(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, ErrCredentialTargetUnenrolled):
		return "credential_target_unenrolled"
	case errors.Is(err, ErrCredentialVersionNotFound):
		return "credential_version_not_found"
	case errors.Is(err, ErrCredentialGrantDenied):
		category, _ := credentialGrantDenialCategory(err)
		return category
	case errors.Is(err, ErrCredentialForbidden):
		return "credential_forbidden"
	case errors.Is(err, ErrCredentialRevoked):
		return "credential_revoked"
	case errors.Is(err, agentserver.ErrCredentialPayloadInvalid):
		return "credential_payload_invalid"
	case errors.Is(err, ErrCredentialAuditUnavailable):
		return "credential_audit_unavailable"
	case errors.Is(err, ErrSecretKeyMismatch):
		return "credential_key_mismatch"
	case errors.Is(err, ErrCredentialCiphertextInvalid):
		return "credential_ciphertext_invalid"
	}
	category := agentserver.SanitizeCredentialCategory(err.Error())
	if category != "credential_operation_failed" {
		return category
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "verification_transport_failed"
	case errors.Is(err, agentserver.ErrExecutionOutcomeUnknown):
		// The call may have reached the Agent, so its text is not evidence
		// that the target was offline before dispatch.
		return "credential_operation_failed"
	case strings.Contains(strings.ToLower(err.Error()), "target offline"):
		return "target_offline"
	default:
		return "credential_operation_failed"
	}
}

func credentialRequiredKeys(credentialType agentserver.CredentialType, payload json.RawMessage) ([]string, error) {
	switch credentialType {
	case agentserver.CredentialTypeRegistry:
		return []string{".dockerconfigjson"}, nil
	case agentserver.CredentialTypeTLS:
		return []string{"tls.crt", "tls.key"}, nil
	case agentserver.CredentialTypeHelmRepository, agentserver.CredentialTypeModelProvider:
		return nil, nil
	case agentserver.CredentialTypeGitToken:
		return []string{"password", "url", "username"}, nil
	case agentserver.CredentialTypeOpaque:
		var value struct {
			Data map[string]string `json:"data"`
		}
		if err := json.Unmarshal(payload, &value); err != nil {
			return nil, agentserver.ErrCredentialPayloadInvalid
		}
		return agentserver.NormalizedCredentialKeys(agentserver.MapKeys(value.Data)), nil
	default:
		return nil, agentserver.ErrCredentialPayloadInvalid
	}
}
