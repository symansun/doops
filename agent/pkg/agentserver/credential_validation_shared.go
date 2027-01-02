package agentserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
)

func ValidCredentialType(credentialType CredentialType) bool {
	switch credentialType {
	case CredentialTypeRegistry, CredentialTypeTLS, CredentialTypeOpaque, CredentialTypeHelmRepository, CredentialTypeGitToken,
		CredentialTypeModelProvider:
		return true
	default:
		return false
	}
}

func ValidCredentialUse(use CredentialUse) bool {
	switch use {
	case CredentialUseImagePull, CredentialUseGitCheckout, CredentialUseHelmPull, CredentialUseTLS, CredentialUseOpaqueSecret, CredentialUseDatabase,
		CredentialUseModelProvider:
		return true
	default:
		return false
	}
}

func ValidateCredentialPayload(credentialType CredentialType, payload json.RawMessage) error {
	switch credentialType {
	case CredentialTypeRegistry:
		var value struct {
			Server   string `json:"server"`
			Username string `json:"username"`
			Password string `json:"password"`
			Email    string `json:"email,omitempty"`
		}
		if err := DecodeStrictCredentialPayload(payload, &value); err != nil ||
			!validCredentialEndpoint(value.Server, true) ||
			strings.TrimSpace(value.Username) == "" ||
			strings.TrimSpace(value.Password) == "" {
			return ErrCredentialPayloadInvalid
		}
	case CredentialTypeTLS:
		var value struct {
			Certificate string `json:"certificate"`
			PrivateKey  string `json:"privateKey"`
		}
		if err := DecodeStrictCredentialPayload(payload, &value); err != nil ||
			strings.TrimSpace(value.Certificate) == "" ||
			strings.TrimSpace(value.PrivateKey) == "" {
			return ErrCredentialPayloadInvalid
		}
	case CredentialTypeOpaque:
		var value struct {
			Data map[string]string `json:"data"`
		}
		if err := DecodeStrictCredentialPayload(payload, &value); err != nil || len(value.Data) == 0 {
			return ErrCredentialPayloadInvalid
		}
		for key, item := range value.Data {
			if strings.TrimSpace(key) == "" || item == "" {
				return ErrCredentialPayloadInvalid
			}
		}
	case CredentialTypeHelmRepository:
		var value struct {
			URL      string `json:"url"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := DecodeStrictCredentialPayload(payload, &value); err != nil ||
			!validCredentialEndpoint(value.URL, false) ||
			strings.TrimSpace(value.Username) == "" ||
			strings.TrimSpace(value.Password) == "" {
			return ErrCredentialPayloadInvalid
		}
	case CredentialTypeGitToken:
		var value struct {
			URL      string `json:"url"`
			Username string `json:"username"`
			Token    string `json:"token"`
		}
		if err := DecodeStrictCredentialPayload(payload, &value); err != nil ||
			!validCredentialEndpoint(value.URL, false) ||
			strings.TrimSpace(value.Username) == "" ||
			strings.TrimSpace(value.Token) == "" {
			return ErrCredentialPayloadInvalid
		}
	case CredentialTypeModelProvider:
		if _, err := DecodeModelProviderPayload(payload); err != nil {
			return ErrCredentialPayloadInvalid
		}
	default:
		return ErrCredentialPayloadInvalid
	}
	return nil
}

func DecodeStrictCredentialPayload(payload []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return ErrCredentialPayloadInvalid
	}
	return nil
}

func validCredentialEndpoint(raw string, allowRegistryHost bool) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if allowRegistryHost && !strings.Contains(raw, "://") {
		return !strings.ContainsAny(raw, "/?#@ \t\r\n")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" {
		return false
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && CredentialPrivateEndpointAllowed(parsed.Hostname())) {
		return false
	}
	return parsed.RawQuery == "" && parsed.Fragment == ""
}
