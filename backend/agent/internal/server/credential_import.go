package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// This request contains references only. Secret values travel on the private
// Agent control channel, never through a public tool result or shell stream.
type credentialSecretImportRequest struct {
	SessionID     string            `json:"session_id"`
	Cluster       string            `json:"cluster"`
	Instance      string            `json:"instance"`
	Namespace     string            `json:"namespace"`
	SecretName    string            `json:"secret_name"`
	Keys          []string          `json:"keys"`
	KeyMap        map[string]string `json:"key_map,omitempty"`
	ConnectionURI string            `json:"connection_uri,omitempty"`
	PasswordKey   string            `json:"password_key,omitempty"`
	// Format "doagent_settings" reads one key holding a doagent settings.json
	// and keeps only the fields a modelProvider credential owns.
	Format string `json:"format,omitempty"`
}

const credentialImportFormatDoagentSettings = "doagent_settings"

type credentialSecretImportResult struct {
	Payload         json.RawMessage `json:"payload"`
	UID             string          `json:"uid"`
	ResourceVersion string          `json:"resource_version"`
}

func validateCredentialSecretImport(req credentialSecretImportRequest) error {
	if validateSession(req.SessionID) != nil || req.Cluster == "" || req.Instance == "" ||
		!validKubernetesCredentialName(req.Namespace) || !validKubernetesCredentialName(req.SecretName) ||
		len(req.Keys) == 0 || len(req.Keys) > 64 {
		return errors.New("credential_import_request_invalid")
	}
	seen := make(map[string]bool, len(req.Keys))
	for _, key := range req.Keys {
		if len(key) == 0 || len(key) > 253 || seen[key] {
			return errors.New("credential_import_keys_invalid")
		}
		for _, char := range key {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
				char >= '0' && char <= '9' || char == '.' || char == '_' || char == '-') {
				return errors.New("credential_import_keys_invalid")
			}
		}
		seen[key] = true
	}
	destinations := make(map[string]string, len(req.KeyMap))
	for source, destination := range req.KeyMap {
		if !seen[source] || !validCredentialMetadataToken(destination, 253) {
			return errors.New("credential_import_key_map_invalid")
		}
		if previous, exists := destinations[destination]; exists && previous != source {
			return errors.New("credential_import_key_map_invalid")
		}
		destinations[destination] = source
	}
	if req.ConnectionURI != "" && len(req.KeyMap) != 0 {
		return errors.New("credential_import_key_map_invalid")
	}
	switch req.Format {
	case "":
	case credentialImportFormatDoagentSettings:
		if len(req.Keys) != 1 || len(req.KeyMap) != 0 || req.ConnectionURI != "" || req.PasswordKey != "" {
			return errors.New("credential_import_format_invalid")
		}
		return nil
	default:
		return errors.New("credential_import_format_invalid")
	}
	if req.ConnectionURI == "" && req.PasswordKey == "" {
		return nil
	}
	u, err := url.Parse(req.ConnectionURI)
	if err != nil || u == nil || !databaseCredentialSchemePattern.MatchString(u.Scheme) ||
		u.Hostname() == "" || u.User == nil || u.User.Username() == "" ||
		u.Path == "" || u.Path == "/" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		len(req.Keys) != 1 || req.Keys[0] != req.PasswordKey {
		return errors.New("credential_import_connection_invalid")
	}
	if _, hasPassword := u.User.Password(); hasPassword {
		return errors.New("credential_import_connection_invalid")
	}
	return nil
}

func handleCredentialSecretImportTool(ctx context.Context, raw json.RawMessage) (string, error) {
	var req credentialSecretImportRequest
	if decodeStrictCredentialPayload(raw, &req) != nil {
		return "", errors.New("credential_import_request_invalid")
	}
	if err := validateCredentialSecretImport(req); err != nil {
		return "", err
	}
	// Only the Agent knows which drivers are installed, so the Gateway checks
	// the scheme's syntax and this is where an unknown engine is refused.
	if req.ConnectionURI != "" {
		if u, err := url.Parse(req.ConnectionURI); err != nil || !databaseCredentialSchemeSupported(u.Scheme) {
			return "", errors.New("credential_import_connection_invalid")
		}
	}
	secret, err := inspectCredentialSecret(ctx, req.Namespace, req.SecretName)
	defer clear(secret.Data)
	if err != nil {
		return "", errors.New("credential_import_source_unavailable")
	}
	if secret.SecretType != "Opaque" {
		return "", errors.New("credential_import_source_type_invalid")
	}
	data := make(map[string]string, len(req.Keys))
	defer clear(data)
	for _, key := range req.Keys {
		value, exists := secret.Data[key]
		if !exists || value == "" {
			return "", errors.New("credential_import_key_missing")
		}
		destination := key
		if mapped, ok := req.KeyMap[key]; ok {
			destination = mapped
		}
		data[destination] = value
	}
	if req.ConnectionURI != "" {
		u, _ := url.Parse(req.ConnectionURI)
		u.User = url.UserPassword(u.User.Username(), data[req.PasswordKey])
		clear(data)
		data["connection_uri"] = u.String()
	}
	var payload []byte
	if req.Format == credentialImportFormatDoagentSettings {
		payload, err = modelProviderPayloadFromSettings([]byte(data[req.Keys[0]]))
	} else {
		payload, err = json.Marshal(map[string]any{"data": data})
	}
	if err != nil || len(payload) > 1<<20 {
		return "", ErrCredentialPayloadInvalid
	}
	defer clear(payload)
	result, err := json.Marshal(credentialSecretImportResult{
		Payload: payload, UID: secret.UID, ResourceVersion: secret.ResourceVersion,
	})
	if err != nil {
		return "", errors.New("credential_import_result_invalid")
	}
	defer clear(result)
	return string(result), nil
}

func (h *GatewayHub) handleCredentialSecretImport(w http.ResponseWriter, r *http.Request, auth TokenAuth, resource CredentialResource) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req credentialSecretImportRequest
	if decodeCredentialJSON(w, r, &req) != nil || validateCredentialSecretImport(req) != nil {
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
		CorrelationID: "credop_" + randomHex(12), Action: ActionCredentialRotate,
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
	var imported credentialSecretImportResult
	resultBytes := []byte(result)
	defer clear(resultBytes)
	result = ""
	if decodeStrictCredentialPayload(resultBytes, &imported) != nil || imported.UID == "" || imported.ResourceVersion == "" ||
		len(imported.Payload) > 1<<20 || validateCredentialPayload(resource.Type, imported.Payload) != nil {
		clear(imported.Payload)
		fail("credential_import_result_invalid", http.StatusBadGateway)
		return
	}
	defer clear(imported.Payload)
	if resource.Type == CredentialTypeOpaque {
		var payload struct {
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal(imported.Payload, &payload)
		defer clear(payload.Data)
		expectedKeys := credentialImportOutputKeys(req)
		if req.ConnectionURI != "" {
			expectedKeys = []string{"connection_uri"}
		}
		if !sameCredentialKeys(expectedKeys, mapKeys(payload.Data)) {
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
	writeJSONHTTP(w, version)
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
	if category := sanitizeCredentialCategory(err.Error()); category != "credential_operation_failed" {
		return category, http.StatusBadGateway
	}
	return "credential_import_failed", http.StatusBadGateway
}

func credentialImportOutputKeys(req credentialSecretImportRequest) []string {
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

var databaseCredentialSchemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]{0,31}$`)

var supportedDatabaseCredentialSchemes = map[string]bool{
	"postgres": true, "postgresql": true,
	"kingbase": true, "kingbase8": true,
	"opengauss": true, "gaussdb": true,
	"mysql": true, "mariadb": true, "tidb": true,
	"oracle": true, "sqlserver": true, "mssql": true,
	"mongodb": true, "redis": true,
}

func databaseCredentialSchemeSupported(scheme string) bool {
	return supportedDatabaseCredentialSchemes[strings.ToLower(strings.TrimSpace(scheme))]
}
