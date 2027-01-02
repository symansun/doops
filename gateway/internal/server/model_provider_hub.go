package server

import "github.com/user/doops/agent/pkg/agentserver"

var doagentRuntimePermissions = map[string]any{
	"default_mode": "restricted",
	"presets": map[string]any{
		"always_allow": []string{"mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_kb_read"},
		"always_deny":  []string{},
	},
	"timeout_seconds": 30,
}

// credentialImportFormatMatchesType pairs each Secret import format with the
// credential type it produces.
func credentialImportFormatMatchesType(format string, credentialType agentserver.CredentialType) bool {
	switch format {
	case "":
		return credentialType == agentserver.CredentialTypeOpaque
	case agentserver.CredentialImportFormatDoagentSettings:
		return credentialType == agentserver.CredentialTypeModelProvider
	default:
		return false
	}
}
