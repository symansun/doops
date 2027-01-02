package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
	"time"
)

func (h *GatewayHub) handleCredentialSecretImport(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req agentserver.CredentialSecretImportRequest
	if decodeCredentialJSON(w, r, &req) != nil || agentserver.ValidateCredentialSecretImport(req) != nil {
		http.Error(w, "credential_import_request_invalid", http.StatusBadRequest)
		return
	}
	if !credentialImportFormatMatchesType(req.Format, resource.Type) {
		http.Error(w, "credential_import_type_invalid", http.StatusBadRequest)
		return
	}
	if !h.canRotateCredential(auth.UserID, resource) || !h.credentialStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		http.Error(w, "credential_import_forbidden", http.StatusForbidden)
		return
	}
	unlock, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer unlock()
	if h.credentialStore.validateUserTokenAuth(auth) != nil || !h.canRotateCredential(auth.UserID, resource) ||
		!h.credentialStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		http.Error(w, "credential_import_forbidden", http.StatusForbidden)
		return
	}
	resource, err = h.credentialStore.CredentialByID(resource.ID)
	if err != nil || resource.State != CredentialStateActive {
		http.Error(w, "credential_revoked", http.StatusConflict)
		return
	}
	if _, err := h.credentialStore.secretGCM(); err != nil {
		http.Error(w, "credential_key_unavailable", http.StatusServiceUnavailable)
		return
	}
	auditID, err := h.credentialStore.StartAudit(AuditEvent{
		CredentialID: resource.ID,
		Cluster:      req.Cluster, Instance: req.Instance, Session: req.SessionID,
		CorrelationID: "credop_" + agentserver.RandomHex(12), Action: ActionCredentialRotate,
		CommandSummary: "credential import Secret " + req.Namespace + "/" + req.SecretName +
			" keys=" + strings.Join(req.Keys, ","), StartedAt: time.Now().UTC(),
	}.withAuth(auth))
	if err != nil {
		http.Error(w, "credential_audit_unavailable", http.StatusInternalServerError)
		return
	}
	fail := func(category string, status int) {
		if h.completeCredentialAudit(w, auditID, "error", category) {
			http.Error(w, category, status)
		}
	}
	raw, _ := json.Marshal(req)
	var args map[string]any
	_ = json.Unmarshal(raw, &args)
	importCtx, cancelImport := context.WithTimeout(contextWithInternalAuditAuth(r.Context(), auth), 60*time.Second)
	defer cancelImport()
	result, err := h.RunInternalToolCall(importCtx,
		req.Cluster, req.Instance, "doops_credential_import", args)
	if err != nil {
		fail(credentialImportFailure(err))
		return
	}
	var imported agentserver.CredentialSecretImportResult
	resultBytes := []byte(result)
	defer clear(resultBytes)
	result = ""
	if agentserver.DecodeStrictCredentialPayload(resultBytes, &imported) != nil || imported.UID == "" || imported.ResourceVersion == "" ||
		len(imported.Payload) > 1<<20 || agentserver.ValidateCredentialPayload(resource.Type, imported.Payload) != nil {
		clear(imported.Payload)
		fail("credential_import_result_invalid", http.StatusBadGateway)
		return
	}
	defer clear(imported.Payload)
	if resource.Type == agentserver.CredentialTypeOpaque {
		var payload struct {
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal(imported.Payload, &payload)
		defer clear(payload.Data)
		expectedKeys := credentialImportOutputKeys(req)
		if req.ConnectionURI != "" {
			expectedKeys = []string{"connection_uri"}
		}
		if !agentserver.SameCredentialKeys(expectedKeys, agentserver.MapKeys(payload.Data)) {
			fail("credential_import_keys_invalid", http.StatusBadGateway)
			return
		}
	}
	if h.credentialStore.validateUserTokenAuth(auth) != nil || !h.canRotateCredential(auth.UserID, resource) ||
		!h.credentialStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		fail("credential_import_forbidden", http.StatusForbidden)
		return
	}
	version, err := h.credentialStore.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: resource.ID, Payload: bytes.TrimSpace(imported.Payload), CreatedBy: auth.UserID,
	}, auditID)
	if err != nil {
		fail(credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	agentserver.WriteJSONHTTP(w, version)
}

// credentialImportFailure turns an internal import call error into a stable
// category and status, so the caller learns why the import did not run instead
// of a bare 502. Categories carry no Secret values or Agent output.
func credentialImportFailure(err error) (string, int) {
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, ErrCredentialTargetUnenrolled):
		return "credential_target_unenrolled", http.StatusConflict
	case errors.Is(err, context.Canceled):
		return "operation_canceled", http.StatusConflict
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(message, "operation timed out"):
		return "credential_import_timeout", http.StatusGatewayTimeout
	case errors.Is(err, errGatewayAgentDisconnected), strings.HasPrefix(message, "target offline"):
		return "target_offline", http.StatusServiceUnavailable
	case strings.HasPrefix(message, "target queue full"):
		return "target_queue_full", http.StatusConflict
	case strings.HasPrefix(message, "target queue timeout"):
		return "target_queue_timeout", http.StatusConflict
	case strings.HasPrefix(message, "target busy"):
		return "target_busy", http.StatusConflict
	case strings.HasPrefix(message, "execution_audit"):
		return "credential_audit_unavailable", http.StatusInternalServerError
	}
	// Agent-side refusals (credential_import_key_missing, ..._source_unavailable)
	// already arrive as a stable category.
	if category := agentserver.SanitizeCredentialCategory(err.Error()); category != "credential_operation_failed" {
		return category, http.StatusBadGateway
	}
	return "credential_import_failed", http.StatusBadGateway
}

func credentialImportOutputKeys(req agentserver.CredentialSecretImportRequest) []string {
	keys := make([]string, 0, len(req.Keys))
	for _, source := range req.Keys {
		if destination, ok := req.KeyMap[source]; ok {
			keys = append(keys, destination)
		} else {
			keys = append(keys, source)
		}
	}
	return keys
}
