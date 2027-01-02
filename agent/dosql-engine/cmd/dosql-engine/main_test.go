package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/dosql-engine/internal/ops"
)

func buildTestEngineBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dosql-engine")
	cmd := exec.Command("go", "build", "-ldflags", "-X main.version=vTest -X main.commit=deadbeef", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build dosql-engine: %v\n%s", err, string(out))
	}
	return bin
}

func cleanEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DOOPS_CRED_FILE_") || strings.HasPrefix(kv, "DOOPS_INPUT_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func TestCLIBinaryContractsAndExitCodes(t *testing.T) {
	bin := buildTestEngineBinary(t)

	t.Run("version and self-check", func(t *testing.T) {
		out, err := exec.Command(bin, "--version").CombinedOutput()
		if err != nil {
			t.Fatalf("--version failed: %v (%s)", err, out)
		}
		if strings.TrimSpace(string(out)) != "dosql-engine vTest (deadbeef)" {
			t.Fatalf("unexpected --version: %q", string(out))
		}

		scOut, err := exec.Command(bin, "self-check").CombinedOutput()
		if err != nil {
			t.Fatalf("self-check failed: %v (%s)", err, scOut)
		}
		var payload map[string]any
		if err := json.Unmarshal(scOut, &payload); err != nil || payload["ok"] != true {
			t.Fatalf("unexpected self-check payload: %s", scOut)
		}
	})

	t.Run("readonly flag blocks execute and non-dry-run migrate with exit 2", func(t *testing.T) {
		for _, args := range [][]string{
			{"--readonly", "--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"},
			{"--readonly", "--readonly=false", "--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"},
			{"--readonly", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"},
			{"--readonly", "--mode", "migrate", "--dir", "."},
			{"--readonly", "--mode", "migrate_apply", "--dir", "."},
		} {
			cmd := exec.Command(bin, args...)
			cmd.Env = cleanEnv()
			out, err := cmd.CombinedOutput()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != ops.ExitPolicyOrArg {
				t.Fatalf("args=%v: expected exit %d, got err=%v out=%s", args, ops.ExitPolicyOrArg, err, out)
			}
			if !strings.Contains(string(out), "readonly_entrypoint_violation") {
				t.Fatalf("args=%v: expected readonly_entrypoint_violation, got %s", args, out)
			}
		}
	})

	t.Run("missing credential returns exit 3", func(t *testing.T) {
		cmd := exec.Command(bin, "--mode", "query", "--sql", "SELECT 1")
		cmd.Env = cleanEnv()
		out, err := cmd.CombinedOutput()
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != ops.ExitCredError {
			t.Fatalf("expected exit %d, got err=%v out=%s", ops.ExitCredError, err, out)
		}
	})

	t.Run("unreachable host returns exit 4 and redacts canary password", func(t *testing.T) {
		// Grab a closed ephemeral port so connection fails deterministically & fast.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().(*net.TCPAddr)
		_ = ln.Close()

		canary := "CanarySecretPass#778899"
		credFile := filepath.Join(t.TempDir(), "env.json")
		rawCred, _ := json.Marshal(map[string]any{
			"engine":   "mysql",
			"host":     "127.0.0.1",
			"port":     addr.Port,
			"user":     "probe",
			"password": canary,
			"database": "app",
		})
		if err := os.WriteFile(credFile, rawCred, 0o600); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(bin, "--readonly", "--mode", "query", "--sql", "SELECT 1", "--timeout", "5")
		cmd.Env = cleanEnv("DOOPS_CRED_FILE_DB=" + credFile)
		out, err := cmd.CombinedOutput()
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != ops.ExitConnectError {
			t.Fatalf("expected exit %d, got err=%v out=%s", ops.ExitConnectError, err, out)
		}
		if strings.Contains(string(out), canary) {
			t.Fatalf("canary password leaked in connect error output: %s", out)
		}
	})

	t.Run("invalid flag returns exit 2 with structured json", func(t *testing.T) {
		cmd := exec.Command(bin, "--nonexistent-flag")
		cmd.Env = cleanEnv()
		out, err := cmd.Output()
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != ops.ExitPolicyOrArg {
			t.Fatalf("expected exit %d, got err=%v out=%s", ops.ExitPolicyOrArg, err, out)
		}
		var payload map[string]any
		if err := json.Unmarshal(out, &payload); err != nil || payload["ok"] != false {
			t.Fatalf("expected JSON error envelope, got %s", out)
		}
	})
}
