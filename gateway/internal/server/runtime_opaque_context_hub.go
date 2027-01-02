package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"time"
)

func materializeRuntimeEnvOnly(request *agentserver.CredentialMaterializeRequest) {
	request.RuntimeEnvOnly = true
}

// prepareSkillRuntimeOpaqueCredentials materializes validated opaqueSecret
// credential_ref inputs over the private internal channel for a Skill script
// run, returning DOOPS_CRED_FILE_<KEY> environment mappings (opaque 0600 file
// paths — never secret values) and a cleanup callback that shreds every file.
func (h *GatewayHub) prepareSkillRuntimeOpaqueCredentials(
	ctx context.Context,
	auth TokenAuth,
	sk platformSkillRecord,
	target monitorTargetRef,
	sessionID string,
	inputs map[string]string,
) (map[string]string, func(), error) {
	if h == nil || len(inputs) == 0 {
		return nil, func() {}, nil
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || len(manifest.UI.Inputs) == 0 {
		return nil, func() {}, nil
	}

	envFiles := make(map[string]string)
	var cleanups []agentserver.CredentialMaterializeRequest
	cleanupAll := func() {
		for _, req := range cleanups {
			cleanCtx, cancel := context.WithTimeout(withoutReconnectWait(context.Background()), 10*time.Second)
			if h.cleanupRuntimeOpaqueVersion(cleanCtx, req) == nil && h.credentialStore != nil {
				_ = h.credentialStore.MarkCredentialMaterializationCleaned(req)
			}
			cancel()
		}
	}

	for _, spec := range manifest.UI.Inputs {
		if spec.Type != "credential_ref" {
			continue
		}
		credName := strings.TrimSpace(inputs[spec.Key])
		if credName == "" {
			continue
		}
		wantUse := agentserver.CredentialUseOpaqueSecret
		if spec.CredentialUse == string(agentserver.CredentialUseDatabase) {
			wantUse = agentserver.CredentialUseDatabase
		} else if spec.CredentialUse != "" && spec.CredentialUse != string(agentserver.CredentialUseOpaqueSecret) {
			continue
		}
		if h.credentialStore == nil {
			cleanupAll()
			return nil, func() {}, ErrCredentialGrantDenied
		}
		actorID := strings.TrimSpace(auth.UserID)
		if actorID == "" || actorID == "system" {
			cleanupAll()
			return nil, func() {}, ErrCredentialGrantDenied
		}
		resolved, err := h.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
			ActorID:    actorID,
			Credential: credName,
			Scope: agentserver.CredentialGrantScope{
				Cluster:  target.Cluster,
				Instance: target.Instance,
				Use:      wantUse,
			},
		})
		if err != nil {
			cleanupAll()
			return nil, func() {}, err
		}
		if resolved.Resource.Type != agentserver.CredentialTypeOpaque {
			if spec.CredentialUse == string(agentserver.CredentialUseOpaqueSecret) || spec.CredentialUse == string(agentserver.CredentialUseDatabase) {
				cleanupAll()
				return nil, func() {}, errors.New("credential_type_unsupported")
			}
			continue
		}
		if resolved.Grant.Scope.Use != wantUse {
			if spec.CredentialUse == string(agentserver.CredentialUseOpaqueSecret) || spec.CredentialUse == string(agentserver.CredentialUseDatabase) {
				cleanupAll()
				return nil, func() {}, ErrCredentialGrantDenied
			}
			continue
		}
		scope := agentserver.NormalizeCredentialGrantScope(resolved.Grant.Scope)
		scope.Use = wantUse
		ref := agentserver.CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
		mat, req, err := h.materializeCredentialVersion(
			ctx, target.Cluster, target.Instance, sessionID,
			resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
			materializeRuntimeEnvOnly,
		)
		if err != nil {
			cleanupAll()
			return nil, func() {}, err
		}
		cleanups = append(cleanups, req)
		if mat.ContextKind != agentserver.RuntimeOpaqueContextKind || !agentserver.ValidRuntimeOpaqueEnvPath(mat.ContextSocket) {
			cleanupAll()
			return nil, func() {}, errors.New("runtime_opaque_materialization_invalid")
		}
		envFiles["DOOPS_CRED_FILE_"+spec.Key] = mat.ContextSocket
	}
	if len(envFiles) == 0 {
		return nil, func() {}, nil
	}
	return envFiles, cleanupAll, nil
}

func (h *GatewayHub) cleanupRuntimeOpaqueVersion(ctx context.Context, request agentserver.CredentialMaterializeRequest) error {
	cleanupReq := agentserver.CredentialCleanupRequest{
		CredentialType: request.CredentialType,
		SessionID:      request.SessionID,
		CredentialID:   request.CredentialID,
		GrantID:        request.GrantID,
		VersionID:      request.VersionID,
		Namespace:      request.Scope.Namespace,
		RuntimeEnvOnly: true,
	}
	encoded, err := json.Marshal(cleanupReq)
	if err != nil {
		return err
	}
	var toolArgs map[string]any
	if err := json.Unmarshal(encoded, &toolArgs); err != nil {
		return err
	}
	_, err = h.RunInternalToolCall(ctx, request.Cluster, request.Instance, "doops_credential_cleanup", toolArgs)
	return err
}
