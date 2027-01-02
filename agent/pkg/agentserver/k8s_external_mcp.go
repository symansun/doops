package agentserver

import (
	"os"
	"strings"
)

const (
	K8sExternalMCPServerName    = "k8s"
	defaultK8SExternalMCPBin    = "/usr/local/bin/kubernetes-mcp-server"
	defaultK8SExternalMCPConfig = "/app/config/kubernetes-mcp-server.toml"
	EnvK8SExternalMCPBin        = "DOOPS_K8S_MCP_BIN"
	EnvK8SExternalMCPConfig     = "DOOPS_K8S_MCP_CONFIG"
)

// k8sExternalMCPReadTools is the curated read-only tool surface exposed by
// Red Hat containers/kubernetes-mcp-server (v0.2.0) when configured with
// read_only=true, disable_destructive=true, and denied_resources for Secret/SA.
var k8sExternalMCPReadTools = []string{
	"pods_list",
	"pods_list_in_namespace",
	"pods_get",
	"pods_log",
	"pods_top",
	"nodes_top",
	"nodes_stats_summary",
	"events_list",
	"namespaces_list",
	"resources_list",
	"resources_get",
	"helm_list",
}

func k8sExternalMCPBinPath() string {
	if v := strings.TrimSpace(os.Getenv(EnvK8SExternalMCPBin)); v != "" {
		return v
	}
	return defaultK8SExternalMCPBin
}

func k8sExternalMCPConfigPath() string {
	if v := strings.TrimSpace(os.Getenv(EnvK8SExternalMCPConfig)); v != "" {
		return v
	}
	return defaultK8SExternalMCPConfig
}

// k8sExternalMCPAvailable reports whether the bundled open-source
// containers/kubernetes-mcp-server binary and its immutable read-only TOML
// configuration are present on disk.
func K8sExternalMCPAvailable() bool {
	bin := k8sExternalMCPBinPath()
	cfg := k8sExternalMCPConfigPath()
	if info, err := os.Stat(bin); err != nil || info.IsDir() {
		return false
	}
	if info, err := os.Stat(cfg); err != nil || info.IsDir() {
		return false
	}
	return true
}

func k8sExternalMCPServerSetting() (map[string]any, bool) {
	if !K8sExternalMCPAvailable() {
		return nil, false
	}
	return map[string]any{
		"name":                       K8sExternalMCPServerName,
		"command":                    k8sExternalMCPBinPath(),
		"args":                       []string{"--config", k8sExternalMCPConfigPath()},
		"env":                        map[string]string{},
		"cwd":                        nil,
		"status":                     "Unknown",
		"capabilities":               []string{"tools"},
		"auto_start":                 true,
		"tool_timeout_secs":          McpToolTimeoutSeconds(),
		"required":                   false,
		"trusted_result_attestation": false,
	}, true
}

func k8sExternalMCPRuntimeToolNames() []string {
	if !K8sExternalMCPAvailable() {
		return nil
	}
	out := make([]string, 0, len(k8sExternalMCPReadTools))
	for _, tool := range k8sExternalMCPReadTools {
		out = append(out, CoreMCPRuntimeToolName(K8sExternalMCPServerName, tool))
	}
	return out
}
