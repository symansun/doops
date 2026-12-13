package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestK8SExternalMCPConfigContainsReadOnlyAndDeniedCredentials(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "config", "kubernetes-mcp-server.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read %s: %v", cfgPath, err)
	}
	text := string(raw)
	for _, want := range []string{
		"read_only = true",
		"disable_destructive = true",
		`kind = "Secret"`,
		`kind = "ServiceAccount"`,
		`kind = "TokenRequest"`,
		`kind = "CertificateSigningRequest"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("kubernetes-mcp-server.toml missing required security setting %q", want)
		}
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
	t.Setenv(envK8SExternalMCPBin, bin)
	t.Setenv(envK8SExternalMCPConfig, cfg)

	if !k8sExternalMCPAvailable() {
		t.Fatal("expected k8sExternalMCPAvailable() == true")
	}

	servers := effectiveDoagentMCPServers()
	foundK8S := false
	for _, srv := range servers {
		if srv["name"] == k8sExternalMCPServerName && srv["command"] == bin {
			foundK8S = true
		}
	}
	if !foundK8S {
		t.Fatalf("expected effectiveDoagentMCPServers to include %q, got %#v", k8sExternalMCPServerName, servers)
	}

	// Kubernetes target exposes mcp_k8s_* read tools; non-Kubernetes target does not.
	k8sTools := doagentAllowedTools(false, "", true, "kubernetes")
	if !sliceContainsString(k8sTools, "mcp_k8s_pods_list") || !sliceContainsString(k8sTools, "mcp_k8s_resources_get") || !sliceContainsString(k8sTools, "mcp_k8s_helm_list") {
		t.Fatalf("expected mcp_k8s_* read tools on kubernetes target, got %v", k8sTools)
	}
	nonK8STools := doagentAllowedTools(false, "", false, "linux")
	if sliceContainsString(nonK8STools, "mcp_k8s_pods_list") {
		t.Fatalf("non-kubernetes target must not expose mcp_k8s_* tools, got %v", nonK8STools)
	}
}
