package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuildCLIWebhookProviderOptions(t *testing.T) {
	if got := buildCLIWebhookProviderOptions("", "", false, ""); got != nil {
		t.Fatalf("empty options = %+v, want nil", got)
	}
	opts := buildCLIWebhookProviderOptions(" DoOps ", "13800138000, 13900139000", true, "https://doops.example.test")
	if opts == nil {
		t.Fatal("expected non-nil provider options")
	}
	if opts.Keyword != "DoOps" || len(opts.AtMobiles) != 2 || !opts.AtAllOnRisk || opts.ConsoleURL != "https://doops.example.test" {
		t.Fatalf("unexpected provider options: %+v", opts)
	}
}

func TestReadAdminWebhookSecretFileFromDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(path, []byte("  SEC_synthetic_cli_test_001 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readAdminWebhookSecretFile("--sign-secret-file", path); got != "SEC_synthetic_cli_test_001" {
		t.Fatalf("read secret = %q", got)
	}
}
