package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type credentialCreateHTTPBody struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description,omitempty"`
	Scope       CredentialScope            `json:"scope"`
	Type        agentserver.CredentialType `json:"type"`
}

type credentialGrantHTTPBody struct {
	Scope agentserver.CredentialGrantScope `json:"scope"`
}

type credentialGrantRevokeHTTPBody struct {
	GrantID      string `json:"grant_id"`
	ForceOffline bool   `json:"force_offline,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type credentialRevokeHTTPBody struct {
	ForceOffline bool   `json:"force_offline,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type credentialTargetListEntry struct {
	ID          string                      `json:"id"`
	Name        string                      `json:"name"`
	Description string                      `json:"description,omitempty"`
	Scope       CredentialScope             `json:"scope"`
	Type        agentserver.CredentialType  `json:"type"`
	State       CredentialState             `json:"state"`
	UpdatedAt   time.Time                   `json:"updated_at"`
	Grants      []credentialTargetListGrant `json:"grants"`
}

type credentialTargetListGrant struct {
	ID           string                           `json:"id"`
	CredentialID string                           `json:"credential_id"`
	Scope        agentserver.CredentialGrantScope `json:"scope"`
	State        CredentialState                  `json:"state"`
	CreatedAt    time.Time                        `json:"created_at"`
}

type credentialManagedListEntry struct {
	CredentialResource
	Versions []CredentialVersion `json:"versions"`
	Grants   []CredentialGrant   `json:"grants"`
}

func (h *GatewayHub) HandleCredentials(w http.ResponseWriter, r *http.Request) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.handleCredentialList(w, r, auth)
	case http.MethodPost:
		var body credentialCreateHTTPBody
		if err := decodeCredentialJSON(w, r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Scope == CredentialScopePlatform && !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		ownerID := ""
		if body.Scope == CredentialScopePersonal {
			ownerID = auth.UserID
		}
		auditID, ok := h.requireCredentialAudit(
			w, auth, ActionCredentialCreate, "", "credential create "+strings.TrimSpace(body.Name),
		)
		if !ok {
			return
		}
		resource, err := h.credentialStore.CreateCredentialAudited(CredentialCreateRequest{
			Name: body.Name, Description: body.Description, Scope: body.Scope, Type: body.Type, OwnerID: ownerID, CreatedBy: auth.UserID,
		}, auditID)
		if err != nil {
			_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:create", "新建托管凭据", resource, "", "", "")
		agentserver.WriteJSONHTTP(w, resource)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *GatewayHub) HandleCredential(w http.ResponseWriter, r *http.Request) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	r = r.WithContext(contextWithInternalAuditAuth(r.Context(), auth))
	id, operation, ok := credentialPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	resource, err := h.credentialStore.CredentialByID(id)
	if err != nil {
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	switch operation {
	case "":
		switch r.Method {
		case http.MethodGet:
			if !h.canViewCredential(
				auth.UserID,
				resource,
				r.URL.Query().Get("cluster"),
				r.URL.Query().Get("instance"),
			) {
				http.NotFound(w, r)
				return
			}
			if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) &&
				(resource.Scope != CredentialScopePersonal || resource.OwnerID != auth.UserID) {
				agentserver.WriteJSONHTTP(w, credentialTargetListEntry{
					ID:          resource.ID,
					Name:        resource.Name,
					Description: resource.Description,
					Scope:       resource.Scope,
					Type:        resource.Type,
					State:       resource.State,
					UpdatedAt:   resource.UpdatedAt,
					Grants:      []credentialTargetListGrant{},
				})
				return
			}
			agentserver.WriteJSONHTTP(w, resource)
		case http.MethodPatch:
			handleCredentialPatch(h, w, r, auth, resource)
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
	case "payload":
		h.handleCredentialPayload(w, r, auth, resource)
	case "import-secret":
		h.handleCredentialSecretImport(w, r, auth, resource)
	case "versions":
		h.handleCredentialHistory(w, r, auth, resource, false)
	case "grants":
		if r.Method == http.MethodGet {
			h.handleCredentialHistory(w, r, auth, resource, true)
		} else {
			h.handleCredentialGrants(w, r, auth, resource)
		}
	case "verify":
		h.handleCredentialVerify(w, r, auth, resource)
	case "promote":
		h.handleCredentialPromote(w, r, auth, resource)
	case "revoke":
		h.handleCredentialRevoke(w, r, auth, resource)
	default:
		http.NotFound(w, r)
	}
}

func (h *GatewayHub) handleCredentialHistory(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource, grants bool) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) &&
		(resource.Scope != CredentialScopePersonal || resource.OwnerID != auth.UserID) {
		http.NotFound(w, r)
		return
	}
	if grants {
		entries, err := h.credentialStore.CredentialGrants(resource.ID)
		if err != nil {
			http.Error(w, "credential_metadata_unavailable", http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"grants": entries})
		return
	}
	versions, err := h.credentialStore.CredentialVersions(resource.ID)
	if err != nil {
		http.Error(w, "credential_metadata_unavailable", http.StatusInternalServerError)
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]interface{}{"versions": versions})
}

func (h *GatewayHub) handleCredentialPayload(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPut {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.URL.Query().Has("activate") {
		http.Error(w, "credential versions must be verified before promotion", http.StatusBadRequest)
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	defer clear(payload)
	if err != nil || !json.Valid(payload) {
		http.Error(w, "credential payload must be valid JSON", http.StatusBadRequest)
		return
	}
	unlock, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer unlock()
	if h.credentialStore.validateUserTokenAuth(auth) != nil || !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialRotate, resource.ID, "credential payload put")
	if !ok {
		clear(payload)
		return
	}
	version, err := h.credentialStore.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: resource.ID, Payload: payload, CreatedBy: auth.UserID,
	}, auditID)
	clear(payload)
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	agentserver.WriteJSONHTTP(w, version)
}

func (h *GatewayHub) handleCredentialGrants(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	releaseCredentialLocks, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer releaseCredentialLocks()
	if h.credentialStore.validateUserTokenAuth(auth) != nil {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodDelete {
		var body credentialGrantRevokeHTTPBody
		if err := decodeCredentialJSON(w, r, &body); err != nil || strings.TrimSpace(body.GrantID) == "" {
			http.Error(w, "invalid credential grant revoke request", http.StatusBadRequest)
			return
		}
		if resource.Scope == CredentialScopePersonal {
			if resource.OwnerID != auth.UserID && !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		} else if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		reason, category, status := h.validateForceOfflineRevocationRequest(auth.UserID, body.ForceOffline, body.Reason)
		if category != "" {
			http.Error(w, category, status)
			return
		}
		summary := "credential grant revoke"
		if body.ForceOffline {
			summary = agentserver.SanitizeSecretText("credential grant force-offline revoke: " + reason)
		}
		auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialGrant, resource.ID, summary)
		if !ok {
			return
		}
		grant, err := h.credentialStore.BeginCredentialGrantRevocation(resource.ID, body.GrantID, auth.UserID)
		if err != nil {
			_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		target := credentialTargetAudit(grant.Scope, grant.ID)
		if body.ForceOffline {
			materializations, err := h.credentialStore.CredentialMaterializations(resource.ID, "", grant.ID)
			if err != nil {
				_ = h.finishCredentialTargetAudit(auditID, target, "error", "credential_cleanup_context_unavailable")
				http.Error(w, "credential_cleanup_context_unavailable", http.StatusInternalServerError)
				return
			}
			if online := h.onlineCredentialTargets(pendingCredentialCleanups(materializations)); len(online) > 0 {
				const errCat = "credential_force_offline_target_online"
				_ = h.finishCredentialTargetAudit(auditID, target, "error", errCat)
				http.Error(w, errCat+": "+strings.Join(online, ", "), http.StatusConflict)
				return
			}
			grant, _, err = h.credentialStore.ForceFinalizeOfflineCredentialGrantRevocation(resource.ID, grant.ID, reason, auditID)
			if err != nil {
				_ = h.finishCredentialTargetAudit(auditID, target, "error", credentialErrorCategory(err))
				http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
				return
			}
			emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:grant_revoke", "强制离线撤销凭据目标授权", resource, grant.Scope.Cluster, grant.Scope.Instance, grant.ID)
			agentserver.WriteJSONHTTP(w, grant)
			return
		}
		if err := h.cleanupCredentialGrantMaterializations(r.Context(), resource.ID, grant.ID); err != nil {
			// The grant stays revoking: a context that may still hold the
			// credential on the target has not been cleaned yet.
			category, status := credentialCleanupFailure(err, "credential_grant_revocation_outcome_unknown")
			_ = h.finishCredentialTargetAudit(auditID, target, "error", category)
			http.Error(w, category, status)
			return
		}
		grant, err = h.credentialStore.FinalizeCredentialGrantRevocation(resource.ID, grant.ID, auditID)
		if err != nil {
			category, status := credentialErrorCategory(err), credentialHTTPStatus(err)
			if errors.Is(err, ErrCredentialCleanupPending) {
				// A use that began before the revocation finished on the target
				// after the cleanup ran. The grant stays revoking and the next
				// attempt cleans that context.
				category, status = "credential_grant_revocation_outcome_unknown", http.StatusBadGateway
			}
			_ = h.finishCredentialTargetAudit(auditID, target, "error", category)
			http.Error(w, category, status)
			return
		}
		if resource.Type == agentserver.CredentialTypeOpaque {
			h.evictSSHPoolForCredentialBestEffort(auth, resource.ID, sshPoolTarget{
				Cluster:  grant.Scope.Cluster,
				Instance: grant.Scope.Instance,
			})
		}
		emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:grant_revoke", "撤销凭据目标授权", resource, grant.Scope.Cluster, grant.Scope.Instance, grant.ID)
		agentserver.WriteJSONHTTP(w, grant)
		return
	}
	var body credentialGrantHTTPBody
	if err := decodeCredentialJSON(w, r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if resource.Scope == CredentialScopePersonal {
		if resource.OwnerID == auth.UserID {
			if !h.credentialStore.UserCanUseTarget(auth.UserID, body.Scope.Cluster, body.Scope.Instance) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		} else if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
	} else if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	// The summary carries only validated identifiers, so request text never
	// reaches the audit columns. A scope that is not a pair of identifiers keeps
	// the generic summary the same way credentialTargetAudit leaves the target out.
	target := credentialTargetAudit(body.Scope, "")
	summary := "credential grant"
	if target.Cluster != "" && target.Instance != "" {
		summary = fmt.Sprintf("credential grant %s/%s", target.Cluster, target.Instance)
	}
	auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialGrant, resource.ID, summary)
	if !ok {
		return
	}
	grant, err := h.credentialStore.CreateCredentialGrantAudited(CredentialGrantCreateRequest{
		CredentialID: resource.ID,
		Scope:        body.Scope,
		CreatedBy:    auth.UserID,
	}, auditID)
	if err != nil {
		_ = h.finishCredentialTargetAudit(auditID, target, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:grant", "授予凭据目标访问权限", resource, grant.Scope.Cluster, grant.Scope.Instance, grant.ID)
	agentserver.WriteJSONHTTP(w, grant)
}

func (h *GatewayHub) handleCredentialPromote(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	releaseCredentialLocks, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer releaseCredentialLocks()
	if h.credentialStore.validateUserTokenAuth(auth) != nil || !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	var body struct {
		VersionID string `json:"version_id"`
	}
	if err := decodeCredentialJSON(w, r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialRotate, resource.ID, "credential version promote")
	if !ok {
		return
	}
	version, err := h.credentialStore.CredentialVersionByID(resource.ID, body.VersionID)
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	if version.State != CredentialVersionStaged {
		_ = h.finishCredentialAudit(auditID, "error", "credential_version_not_staged")
		http.Error(w, "credential_version_not_staged", http.StatusConflict)
		return
	}
	grants, err := h.credentialStore.ActiveCredentialGrants(resource.ID)
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", "credential_grants_unavailable")
		http.Error(w, "credential_grants_unavailable", http.StatusInternalServerError)
		return
	}
	verifications, err := h.credentialStore.CredentialVerifications(resource.ID, version.ID)
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", "credential_verifications_unavailable")
		http.Error(w, "credential_verifications_unavailable", http.StatusInternalServerError)
		return
	}
	required, verified := activeCredentialVerifications(grants, verifications)
	if !verified {
		_ = h.finishCredentialAudit(auditID, "error", "credential_verification_required")
		http.Error(w, "credential_verification_required", http.StatusConflict)
		return
	}
	previous, previousErr := h.credentialStore.CredentialVersionByState(resource.ID, CredentialVersionActive)
	if previousErr != nil && !errors.Is(previousErr, ErrCredentialVersionNotFound) {
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(previousErr))
		http.Error(w, credentialErrorCategory(previousErr), credentialHTTPStatus(previousErr))
		return
	}
	applied := make([]CredentialVerification, 0, len(required))
	seen := make(map[string]struct{})
	for _, verification := range required {
		request := verification.Request
		key := credentialMaterializationContextKey(request)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ref := credentialReferenceFromRequest(request)
		expectedPreviousVersionID := ""
		if previousErr == nil {
			expectedPreviousVersionID = previous.ID
		}
		evidence, refreshedRequest, err := h.materializeCredentialVersion(
			r.Context(), request.Cluster, request.Instance, request.SessionID,
			resource, version, expectedPreviousVersionID, request.GrantID, ref,
		)
		if err != nil {
			if rollbackErr := h.rollbackCredentialPromotion(r.Context(), resource, previous, previousErr, applied); rollbackErr != nil {
				_ = h.finishCredentialAudit(auditID, "error", "credential_promotion_outcome_unknown")
				http.Error(w, "credential_promotion_outcome_unknown", http.StatusBadGateway)
				return
			}
			_ = h.finishCredentialAudit(auditID, "error", "credential_promotion_materialization_failed")
			http.Error(w, "credential_promotion_materialization_failed", http.StatusBadGateway)
			return
		}
		verification.Request = refreshedRequest
		verification.Evidence = evidence
		applied = append(applied, verification)
	}
	if err := h.credentialStore.PromoteCredentialVersionAudited(resource.ID, body.VersionID, auth.UserID, auditID); err != nil {
		if rollbackErr := h.rollbackCredentialPromotion(r.Context(), resource, previous, previousErr, applied); rollbackErr != nil {
			_ = h.finishCredentialAudit(auditID, "error", "credential_promotion_outcome_unknown")
			http.Error(w, "credential_promotion_outcome_unknown", http.StatusBadGateway)
			return
		}
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	if resource.Type == agentserver.CredentialTypeModelProvider && resource.Scope == CredentialScopePlatform {
		if policy, pErr := h.credentialStore.PlatformModelPolicy(); pErr == nil && policy.SharedCredentialID == resource.ID {
			go h.syncAllConnectedSharedModels(resource.ID)
		}
	}
	if resource.Type == agentserver.CredentialTypeOpaque {
		h.evictSSHPoolForCredentialBestEffort(auth, resource.ID)
	}
	emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:rotate", "凭据新版本发布生效 (promote)", resource, "", "", "")
	agentserver.WriteJSONHTTP(w, map[string]any{"credential_id": resource.ID, "version_id": body.VersionID, "promoted": true})
}

func activeCredentialVerifications(
	grants []CredentialGrant,
	verifications []CredentialVerification,
) ([]CredentialVerification, bool) {
	if len(grants) == 0 {
		return nil, false
	}
	active := make(map[string]struct{}, len(grants))
	for _, grant := range grants {
		active[grant.ID] = struct{}{}
	}
	required := make([]CredentialVerification, 0, len(grants))
	verified := make(map[string]struct{}, len(grants))
	for _, verification := range verifications {
		key := verification.GrantID
		if _, ok := active[key]; !ok {
			continue
		}
		required = append(required, verification)
		verified[key] = struct{}{}
	}
	return required, len(verified) == len(active)
}

func (h *GatewayHub) handleCredentialRevoke(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if resource.Scope == CredentialScopePersonal {
		if resource.OwnerID != auth.UserID && !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
	} else if !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	releaseCredentialLocks, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer releaseCredentialLocks()
	if h.credentialStore.validateUserTokenAuth(auth) != nil {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	var body credentialRevokeHTTPBody
	if err := decodeOptionalCredentialJSON(w, r, &body); err != nil {
		http.Error(w, "invalid credential revoke request", http.StatusBadRequest)
		return
	}
	reason, category, status := h.validateForceOfflineRevocationRequest(auth.UserID, body.ForceOffline, body.Reason)
	if category != "" {
		http.Error(w, category, status)
		return
	}
	summary := "credential revoke"
	if body.ForceOffline {
		summary = agentserver.SanitizeSecretText("credential force-offline revoke: " + reason)
	}
	auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialRevoke, resource.ID, summary)
	if !ok {
		return
	}
	if _, err := h.credentialStore.BeginCredentialRevocation(resource.ID, auth.UserID); err != nil {
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	if resource.Type == agentserver.CredentialTypeModelProvider && resource.Scope == CredentialScopePlatform {
		if cleared, _ := h.credentialStore.ClearPlatformSharedModelIfMatches(resource.ID, auth.UserID); cleared {
			go h.syncAllConnectedSharedModels(resource.ID)
		}
	}
	materializations, err := h.credentialStore.CredentialMaterializations(resource.ID, "", "")
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", "credential_cleanup_context_unavailable")
		http.Error(w, "credential_cleanup_context_unavailable", http.StatusInternalServerError)
		return
	}
	if body.ForceOffline {
		if online := h.onlineCredentialTargets(pendingCredentialCleanups(materializations)); len(online) > 0 {
			const errCat = "credential_force_offline_target_online"
			_ = h.finishCredentialAudit(auditID, "error", errCat)
			http.Error(w, errCat+": "+strings.Join(online, ", "), http.StatusConflict)
			return
		}
		abandonedTargets, err := h.credentialStore.ForceFinalizeOfflineCredentialRevocation(resource.ID, reason, auditID)
		if err != nil {
			_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		if abandonedTargets == nil {
			abandonedTargets = []string{}
		}
		emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:revoke", "强制离线吊销托管凭据", resource, "", "", "")
		agentserver.WriteJSONHTTP(w, map[string]any{
			"credential_id":     resource.ID,
			"revoked":           true,
			"force_offline":     true,
			"abandoned_targets": abandonedTargets,
		})
		return
	}
	if unfinished, err := h.cleanupCredentialMaterializationContexts(r.Context(), materializations); err != nil {
		// The resource and its grants stay revoking until every context that may
		// still hold the credential is cleaned. A resource spans several targets,
		// so the response names the ones left; the audit keeps only the category.
		category, status := credentialCleanupFailure(err, "credential_revocation_outcome_unknown")
		_ = h.finishCredentialAudit(auditID, "error", category)
		http.Error(w, category+": "+strings.Join(unfinished, ", "), status)
		return
	}
	if err := h.credentialStore.FinalizeCredentialRevocationAudited(resource.ID, auditID); err != nil {
		if errors.Is(err, ErrCredentialCleanupPending) {
			// Same as for a grant: a use that began before the revocation left a
			// context after the cleanup ran, so the resource stays revoking.
			const category = "credential_revocation_outcome_unknown"
			_ = h.finishCredentialAudit(auditID, "error", category)
			body := category
			if targets := h.uncleanedCredentialTargets(resource.ID); len(targets) != 0 {
				body += ": " + strings.Join(targets, ", ")
			}
			http.Error(w, body, http.StatusBadGateway)
			return
		}
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	if resource.Type == agentserver.CredentialTypeOpaque {
		h.evictSSHPoolForCredentialBestEffort(auth, resource.ID)
	}
	emitCredentialChangedWebhookEvent(h, auth, r, auditID, "credential:revoke", "吊销托管凭据", resource, "", "", "")
	agentserver.WriteJSONHTTP(w, map[string]any{"credential_id": resource.ID, "revoked": true})
}

func (h *GatewayHub) canViewCredential(
	actorID string,
	resource CredentialResource,
	cluster string,
	instance string,
) bool {
	if h.credentialStore.UserIsPlatformAdmin(actorID) {
		return true
	}
	if resource.Scope == CredentialScopePersonal && resource.OwnerID == actorID {
		return true
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" || !h.credentialStore.UserCanUseTarget(actorID, cluster, instance) {
		return false
	}
	entries, err := h.credentialStore.ListCredentialAccess(actorID, cluster, instance)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.ID == resource.ID {
			return true
		}
	}
	return false
}

func (h *GatewayHub) handleCredentialList(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	view := strings.TrimSpace(r.URL.Query().Get("view"))
	cluster := strings.TrimSpace(r.URL.Query().Get("cluster"))
	instance := strings.TrimSpace(r.URL.Query().Get("instance"))
	if view == "target" || cluster != "" || instance != "" {
		if view != "" && view != "target" {
			http.Error(w, "invalid credential list view", http.StatusBadRequest)
			return
		}
		if cluster == "" || instance == "" {
			http.Error(w, "credential target list requires cluster and instance", http.StatusBadRequest)
			return
		}
		if !h.credentialStore.UserCanUseTarget(auth.UserID, cluster, instance) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		entries, err := h.credentialStore.ListCredentialAccess(auth.UserID, cluster, instance)
		if err != nil {
			http.Error(w, "failed to list target credentials", http.StatusInternalServerError)
			return
		}
		if entries == nil {
			entries = []CredentialListEntry{}
		}
		responseEntries := make([]credentialTargetListEntry, 0, len(entries))
		for _, entry := range entries {
			grants := make([]credentialTargetListGrant, 0, len(entry.Grants))
			for _, grant := range entry.Grants {
				grants = append(grants, credentialTargetListGrant{
					ID:           grant.ID,
					CredentialID: grant.CredentialID,
					Scope:        grant.Scope,
					State:        grant.State,
					CreatedAt:    grant.CreatedAt,
				})
			}
			responseEntries = append(responseEntries, credentialTargetListEntry{
				ID:          entry.ID,
				Name:        entry.Name,
				Description: entry.Description,
				Scope:       entry.Scope,
				Type:        entry.Type,
				State:       entry.State,
				UpdatedAt:   entry.UpdatedAt,
				Grants:      grants,
			})
		}
		agentserver.WriteJSONHTTP(w, map[string]any{
			"view":        "target",
			"cluster":     cluster,
			"instance":    instance,
			"credentials": responseEntries,
		})
		return
	}
	if view != "" && view != "managed" {
		http.Error(w, "invalid credential list view", http.StatusBadRequest)
		return
	}
	includeDetailsRaw := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("include_details")))
	includeDetails := false
	switch includeDetailsRaw {
	case "", "0", "false":
	case "1", "true":
		includeDetails = true
	default:
		http.Error(w, "invalid include_details parameter", http.StatusBadRequest)
		return
	}
	filter := CredentialListFilter{ActorID: auth.UserID}
	if h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
		filter.ActorID = ""
	}
	resources, err := h.credentialStore.ListCredentials(filter)
	if err != nil {
		http.Error(w, "failed to list managed credentials", http.StatusInternalServerError)
		return
	}
	if resources == nil {
		resources = []CredentialResource{}
	}
	if !includeDetails {
		agentserver.WriteJSONHTTP(w, map[string]any{"view": "managed", "credentials": resources})
		return
	}
	ids := make([]string, 0, len(resources))
	for _, res := range resources {
		ids = append(ids, res.ID)
	}
	var (
		versionsByID map[string][]CredentialVersion
		grantsByID   map[string][]CredentialGrant
	)
	if ms, ok := h.credentialStore.(*MongoGatewayStore); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		versionsByID, grantsByID, err = loadMongoManagedCredentialDetails(ctx, ms, ids)
		if err != nil {
			http.Error(w, "failed to list managed credentials", http.StatusInternalServerError)
			return
		}
	} else {
		versionsByID = make(map[string][]CredentialVersion, len(resources))
		grantsByID = make(map[string][]CredentialGrant, len(resources))
		for _, res := range resources {
			vers, vErr := h.credentialStore.CredentialVersions(res.ID)
			if vErr != nil {
				http.Error(w, "failed to list managed credentials", http.StatusInternalServerError)
				return
			}
			grants, gErr := h.credentialStore.CredentialGrants(res.ID)
			if gErr != nil {
				http.Error(w, "failed to list managed credentials", http.StatusInternalServerError)
				return
			}
			versionsByID[res.ID] = vers
			grantsByID[res.ID] = grants
		}
	}
	detailed := make([]credentialManagedListEntry, 0, len(resources))
	for _, res := range resources {
		vers := versionsByID[res.ID]
		if vers == nil {
			vers = []CredentialVersion{}
		}
		grants := grantsByID[res.ID]
		if grants == nil {
			grants = []CredentialGrant{}
		}
		detailed = append(detailed, credentialManagedListEntry{
			CredentialResource: res,
			Versions:           vers,
			Grants:             grants,
		})
	}
	agentserver.WriteJSONHTTP(w, map[string]any{"view": "managed", "credentials": detailed})
}

func (h *GatewayHub) canRotateCredential(actorID string, resource CredentialResource) bool {
	if resource.Scope == CredentialScopePersonal && resource.OwnerID == actorID {
		return true
	}
	return h.credentialStore.UserIsPlatformAdmin(actorID)
}

func (h *GatewayHub) canVerifyCredential(actorID string, resource CredentialResource) bool {
	if resource.Scope == CredentialScopePersonal && resource.OwnerID == actorID {
		return true
	}
	return h.credentialStore.UserIsPlatformAdmin(actorID)
}

func credentialPath(path string) (id, operation string, ok bool) {
	const prefix = "/v1/credentials/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	rest := strings.Trim(strings.TrimPrefix(path, prefix), "/")
	if rest == "" {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 2 || strings.TrimSpace(parts[0]) == "" {
		return "", "", false
	}
	id = strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		operation = strings.TrimSpace(parts[1])
	}
	return id, operation, true
}

func decodeCredentialJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid credential request")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("credential request must contain exactly one JSON object")
	}
	return nil
}

func decodeOptionalCredentialJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("invalid credential request")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid credential request")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("credential request must contain exactly one JSON object")
	}
	return nil
}

func (h *GatewayHub) validateForceOfflineRevocationRequest(actorID string, forceOffline bool, rawReason string) (string, string, int) {
	reason := strings.TrimSpace(rawReason)
	if !forceOffline {
		if reason != "" {
			return "", "credential_force_offline_reason_unexpected", http.StatusBadRequest
		}
		return "", "", 0
	}
	if !h.credentialStore.UserIsPlatformAdmin(actorID) {
		return "", "credential_force_offline_forbidden", http.StatusForbidden
	}
	if reason == "" || utf8.RuneCountInString(reason) > 256 {
		return "", "credential_force_offline_reason_required", http.StatusBadRequest
	}
	for _, r := range reason {
		if r < 0x20 || r == 0x7f {
			return "", "credential_force_offline_reason_required", http.StatusBadRequest
		}
	}
	return reason, "", 0
}
