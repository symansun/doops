package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConsumeAgentEnrollTokenUnsetsEnv(t *testing.T) {
	const canary = "synthetic-agent-enroll-canary-123456"

	t.Setenv(agentEnrollTokenEnv, canary)
	got, err := consumeAgentEnrollToken("", "")
	if err != nil {
		t.Fatalf("consumeAgentEnrollToken from env: %v", err)
	}
	if got != canary {
		t.Fatalf("consumeAgentEnrollToken = %q, want %q", got, canary)
	}
	if v, ok := os.LookupEnv(agentEnrollTokenEnv); ok {
		t.Fatalf("%s remained set in process env after consumption: %q", agentEnrollTokenEnv, v)
	}

	// File-backed token via DOOPS_AGENT_ENROLL_TOKEN_FILE avoids env exposure.
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("synthetic-file-token-789012\n"), 0o400); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	t.Setenv(agentEnrollTokenFileEnv, tokenPath)
	t.Setenv(agentEnrollTokenEnv, canary)
	got, err = consumeAgentEnrollToken("", "")
	if err != nil {
		t.Fatalf("consumeAgentEnrollToken from file env: %v", err)
	}
	if got != "synthetic-file-token-789012" {
		t.Fatalf("consumeAgentEnrollToken file env = %q, want file value", got)
	}
	if v, ok := os.LookupEnv(agentEnrollTokenEnv); ok {
		t.Fatalf("%s remained set in process env when file env was supplied: %q", agentEnrollTokenEnv, v)
	}

	// Explicit -enroll-token-file flag takes precedence over env file.
	flagFilePath := filepath.Join(t.TempDir(), "flag-token")
	if err := os.WriteFile(flagFilePath, []byte("synthetic-flag-file-345678\n"), 0o400); err != nil {
		t.Fatalf("write flag token file: %v", err)
	}
	got, err = consumeAgentEnrollToken("", flagFilePath)
	if err != nil {
		t.Fatalf("consumeAgentEnrollToken from file flag: %v", err)
	}
	if got != "synthetic-flag-file-345678" {
		t.Fatalf("consumeAgentEnrollToken file flag = %q, want flag file value", got)
	}

	// Flag takes precedence, and the environment variable is still scrubbed.
	t.Setenv(agentEnrollTokenEnv, canary)
	got, err = consumeAgentEnrollToken("synthetic-flag-token-654321", flagFilePath)
	if err != nil {
		t.Fatalf("consumeAgentEnrollToken from flag: %v", err)
	}
	if got != "synthetic-flag-token-654321" {
		t.Fatalf("consumeAgentEnrollToken flag = %q, want flag value", got)
	}
	// Convention path (/run/secrets/doops-enrollment/token) is picked up with zero env vars.
	convPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(convPath, []byte("synthetic-convention-token-999999\n"), 0o400); err != nil {
		t.Fatalf("write convention token file: %v", err)
	}
	t.Setenv(agentEnrollTokenFileEnv, "")
	got, err = consumeAgentEnrollTokenFrom("", "", convPath)
	if err != nil {
		t.Fatalf("consumeAgentEnrollTokenFrom convention path: %v", err)
	}
	if got != "synthetic-convention-token-999999" {
		t.Fatalf("consumeAgentEnrollTokenFrom convention = %q, want convention value", got)
	}
}

func TestConfiguredTokenFilesMustBeReadableAndNonempty(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o400); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{empty, filepath.Join(dir, "missing"), dir} {
		t.Setenv(agentEnrollTokenEnv, "test-only")
		if got, err := consumeAgentEnrollTokenFrom("", file, empty); err == nil || got != "" {
			t.Error("bad enrollment file must reject startup even when env is set")
		}
		t.Setenv(tunnelGatewayURLEnv, "https://tunnel.example.test")
		t.Setenv(tunnelAgentTokenFileEnv, file)
		t.Setenv(tunnelAgentTokenEnv, "test-only")
		if cfg, err := consumeTunnelPreviewConfigFrom(empty); err == nil || cfg.Token != "" {
			t.Error("bad tunnel file must not select a second token source")
		}
		for _, key := range []string{agentEnrollTokenEnv, tunnelAgentTokenEnv} {
			if _, exists := os.LookupEnv(key); exists {
				t.Errorf("%s retained after configuration error", key)
			}
		}
	}
}

func TestTunnelPreviewRequiresBothSettingsOrNeither(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv(tunnelAgentTokenFileEnv, "")
	t.Setenv(tunnelAgentTokenEnv, "")
	t.Setenv(tunnelGatewayURLEnv, "")
	if cfg, err := consumeTunnelPreviewConfigFrom(missing); err != nil || cfg.GatewayURL != "" {
		t.Fatal("omitting both settings must leave preview disabled")
	}
	t.Setenv(tunnelAgentTokenEnv, "test-only")
	if _, err := consumeTunnelPreviewConfigFrom(missing); err == nil {
		t.Fatal("missing gateway URL must fail")
	}
	t.Setenv(tunnelGatewayURLEnv, "https://tunnel.example.test")
	if _, err := consumeTunnelPreviewConfigFrom(missing); err == nil {
		t.Fatal("missing token must fail")
	}
}

func TestConsumeTunnelPreviewConfigReadsFileAndUnsetsEnv(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "tunnel-token")
	if err := os.WriteFile(tokenPath, []byte("synthetic-tunnel-file-jwt-123456\n"), 0o400); err != nil {
		t.Fatalf("write tunnel token file: %v", err)
	}
	t.Setenv(tunnelGatewayURLEnv, "https://tunnel.example.test")
	t.Setenv(tunnelAgentTokenFileEnv, tokenPath)
	t.Setenv(tunnelAgentTokenEnv, "synthetic-env-fallback-jwt")

	cfg, err := consumeTunnelPreviewConfigFrom(defaultTunnelAgentTokenFile)
	if err != nil || cfg.GatewayURL == "" {
		t.Fatal("expected tunnel preview config to be enabled")
	}
	if cfg.Token != "synthetic-tunnel-file-jwt-123456" {
		t.Fatalf("cfg.Token = %q, want file value", cfg.Token)
	}
	if v, exists := os.LookupEnv(tunnelAgentTokenEnv); exists {
		t.Fatalf("%s remained set after consumption: %q", tunnelAgentTokenEnv, v)
	}

	// Convention path (/run/secrets/doops-tunnel/token) works with zero env vars.
	t.Setenv(tunnelAgentTokenFileEnv, "")
	convCfg, err := consumeTunnelPreviewConfigFrom(tokenPath)
	if err != nil || convCfg.Token != "synthetic-tunnel-file-jwt-123456" {
		t.Fatalf("tunnel convention file did not load: %v", err)
	}
}
