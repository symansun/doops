package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// This request contains references only. Secret values travel on the private
// Agent control channel, never through a public tool result or shell stream.
type CredentialSecretImportRequest struct {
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

const CredentialImportFormatDoagentSettings = "doagent_settings"

type CredentialSecretImportResult struct {
	Payload         json.RawMessage `json:"payload"`
	UID             string          `json:"uid"`
	ResourceVersion string          `json:"resource_version"`
}

func ValidateCredentialSecretImport(req CredentialSecretImportRequest) error {
	if ValidateSession(req.SessionID) != nil || req.Cluster == "" || req.Instance == "" ||
		!ValidKubernetesCredentialName(req.Namespace) || !ValidKubernetesCredentialName(req.SecretName) ||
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
		if !seen[source] || !ValidCredentialMetadataToken(destination, 253) {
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
	case CredentialImportFormatDoagentSettings:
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
	var req CredentialSecretImportRequest
	if DecodeStrictCredentialPayload(raw, &req) != nil {
		return "", errors.New("credential_import_request_invalid")
	}
	if err := ValidateCredentialSecretImport(req); err != nil {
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
	if req.Format == CredentialImportFormatDoagentSettings {
		payload, err = ModelProviderPayloadFromSettings([]byte(data[req.Keys[0]]))
	} else {
		payload, err = json.Marshal(map[string]any{"data": data})
	}
	if err != nil || len(payload) > 1<<20 {
		return "", ErrCredentialPayloadInvalid
	}
	defer clear(payload)
	result, err := json.Marshal(CredentialSecretImportResult{
		Payload: payload, UID: secret.UID, ResourceVersion: secret.ResourceVersion,
	})
	if err != nil {
		return "", errors.New("credential_import_result_invalid")
	}
	defer clear(result)
	return string(result), nil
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
