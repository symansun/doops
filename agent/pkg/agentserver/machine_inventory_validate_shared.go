package agentserver

import (
	"regexp"
	"strings"
	"unicode"
)

var machineAssetID = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]{0,127}$`)

var MachineSecretMarker = regexp.MustCompile(`(?i)\b(?:dgw_user_|dga_aen_|sk-[a-zA-Z0-9_-]{16,}|(?:password|token|api[_-]?key|secret|client-key-data|client-certificate-data)\s*[:=])`)

func InventoryMetadata(value string) bool {
	return !MachineSecretMarker.MatchString(value) && !CredentialScalarContainsInlineMaterial(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func SafeMachineID(id string) bool { return machineAssetID.MatchString(id) && InventoryMetadata(id) }
