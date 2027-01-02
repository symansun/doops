package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestK8SExternalMCPConfigContainsReadOnlyAndDeniedCredentials(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "..", "agent", "config", "kubernetes-mcp-server.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read %s: %v", cfgPath, err)
	}
	topLevel := map[string]string{}
	var deniedResources []map[string]string
	var curDenied map[string]string
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "[[denied_resources]]" {
			curDenied = map[string]string{}
			deniedResources = append(deniedResources, curDenied)
			continue
		}
		if strings.HasPrefix(line, "[") {
			curDenied = nil
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("malformed TOML line in %s: %q", cfgPath, line)
		}
		key := strings.TrimSpace(k)
		val := strings.Trim(strings.TrimSpace(v), `"'`)
		if curDenied != nil {
			curDenied[key] = val
		} else {
			topLevel[key] = val
		}
	}
	if topLevel["read_only"] != "true" || topLevel["disable_destructive"] != "true" {
		t.Fatalf("expected read_only=true and disable_destructive=true, got %#v", topLevel)
	}
	hasTokenRequest := false
	for _, res := range deniedResources {
		if strings.EqualFold(res["kind"], "Secret") {
			t.Fatalf("kubernetes-mcp-server.toml must not hard-deny Secret reads in default open mode: %#v", res)
		}
		if strings.EqualFold(res["kind"], "TokenRequest") {
			hasTokenRequest = true
		}
	}
	if !hasTokenRequest {
		t.Fatalf("expected TokenRequest in denied_resources, got %#v", deniedResources)
	}
}

func TestK8SExternalMCPWiringWhenBinaryAndConfigExist(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "kubernetes-mcp-server")
	cfg := filepath.Join(dir, "kubernetes-mcp-server.toml")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("read_only = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentserver.EnvK8SExternalMCPBin, bin)
	t.Setenv(agentserver.EnvK8SExternalMCPConfig, cfg)

	if !agentserver.K8sExternalMCPAvailable() {
		t.Fatal("expected k8sExternalMCPAvailable() == true")
	}

	servers := agentserver.EffectiveDoagentMCPServers()
	foundK8S := false
	for _, srv := range servers {
		if srv["name"] == agentserver.K8sExternalMCPServerName && srv["command"] == bin {
			foundK8S = true
		}
	}
	if !foundK8S {
		t.Fatalf("expected effectiveDoagentMCPServers to include %q, got %#v", agentserver.K8sExternalMCPServerName, servers)
	}

	// Kubernetes target exposes mcp_k8s_* read tools; non-Kubernetes target does not.
	k8sTools := agentserver.DoagentAllowedTools(false, "", true, "kubernetes")
	if !sliceContainsString(k8sTools, "mcp_k8s_pods_list") || !sliceContainsString(k8sTools, "mcp_k8s_resources_get") || !sliceContainsString(k8sTools, "mcp_k8s_helm_list") {
		t.Fatalf("expected mcp_k8s_* read tools on kubernetes target, got %v", k8sTools)
	}
	nonK8STools := agentserver.DoagentAllowedTools(false, "", false, "linux")
	if sliceContainsString(nonK8STools, "mcp_k8s_pods_list") {
		t.Fatalf("non-kubernetes target must not expose mcp_k8s_* tools, got %v", nonK8STools)
	}
}
