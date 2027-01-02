package server

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"unicode/utf8"
)

const maxCredentialDescriptionRunes = 256

func normalizeCredentialDescription(raw string) (string, error) {
	desc := strings.TrimSpace(raw)
	if desc == "" {
		return "", nil
	}
	if utf8.RuneCountInString(desc) > maxCredentialDescriptionRunes {
		return "", ErrCredentialDescriptionInvalid
	}
	for _, r := range desc {
		if r < 0x20 || r == 0x7f {
			return "", ErrCredentialDescriptionInvalid
		}
	}
	return desc, nil
}

func credentialPayloadDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func credentialPayloadAAD(credentialID, versionID string, credentialType agentserver.CredentialType, digest string) []byte {
	return []byte(strings.Join([]string{"credential", credentialID, versionID, string(credentialType), digest}, "\x00"))
}

func validCredentialScope(scope CredentialScope) bool {
	return scope == CredentialScopePersonal || scope == CredentialScopePlatform
}
