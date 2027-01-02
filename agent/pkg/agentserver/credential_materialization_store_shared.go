package agentserver

import (
	"strings"
)

func SanitizeCredentialCategory(category string) string {
	category = strings.TrimSpace(category)
	if category == "" {
		return "credential_operation_failed"
	}
	for _, char := range category {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' {
			return "credential_operation_failed"
		}
	}
	return category
}
