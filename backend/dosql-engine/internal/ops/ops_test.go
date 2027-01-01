package ops

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestHardReadOnlyBlocksWriteModes(t *testing.T) {
	out := Run(context.Background(), Request{
		Mode:         "execute",
		HardReadOnly: true,
		SQL:          "DELETE FROM t WHERE id = 1",
	})
	if out.ExitCode != ExitPolicyOrArg {
		t.Fatalf("expected ExitPolicyOrArg for execute under --readonly, got %d (%+v)", out.ExitCode, out.Payload)
	}

	outMig := Run(context.Background(), Request{
		Mode:         "migrate",
		HardReadOnly: true,
		DryRun:       false,
		DirPath:      ".",
	})
	if outMig.ExitCode != ExitPolicyOrArg {
		t.Fatalf("expected ExitPolicyOrArg for non-dry-run migrate under --readonly, got %d (%+v)", outMig.ExitCode, outMig.Payload)
	}
}

func TestInspectWithoutCredentialReturnsCoverageGapWithSeries(t *testing.T) {
	t.Setenv("DOOPS_CRED_FILE_DB", "")
	t.Setenv("DOOPS_CRED_FILE_DB_CREDENTIAL", "")
	t.Setenv("DOOPS_CRED_FILE_DATABASE", "")

	out := Run(context.Background(), Request{Mode: "inspect", HardReadOnly: true})
	if out.ExitCode != ExitOK {
		t.Fatalf("expected ExitOK for coverage-gap inspect, got %d (%+v)", out.ExitCode, out.Payload)
	}
	payload, ok := out.Payload.(map[string]any)
	if !ok {
		t.Fatalf("unexpected payload type %T", out.Payload)
	}
	if payload["status"] != "pass" {
		t.Fatalf("expected status=pass, got %v", payload["status"])
	}
	series, ok := payload["series"].([]map[string]any)
	if !ok || len(series) != 4 {
		t.Fatalf("expected 4 generic series points, got %#v", payload["series"])
	}
}

func TestMigratePlanDryRunAndPathConfinement(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	migDir := filepath.Join(ws, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "001_init.sql"), []byte("CREATE TABLE t1 (id INT PRIMARY KEY);"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOSQL_WORKSPACE_ROOT", ws)

	out := Run(context.Background(), Request{
		Mode:         "migrate_plan",
		HardReadOnly: true,
		DirPath:      "migrations",
	})
	if out.ExitCode != ExitOK {
		t.Fatalf("expected migrate_plan success, got %d (%+v)", out.ExitCode, out.Payload)
	}

	// Path escape via .. or outside root must fail closed.
	if _, err := ResolveConfinedPath("../etc/passwd", false); err == nil {
		t.Fatal("expected '..' path traversal to fail closed")
	}
	outsideFile := filepath.Join(outside, "leak.sql")
	if err := os.WriteFile(outsideFile, []byte("SELECT 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveConfinedPath(outsideFile, false); err == nil {
		t.Fatal("expected absolute path outside workspace to fail closed")
	}
	symlinkEscape := filepath.Join(ws, "sym.sql")
	if err := os.Symlink(outsideFile, symlinkEscape); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveConfinedPath(symlinkEscape, false); err == nil {
		t.Fatal("expected symlink escape outside workspace to fail closed")
	}
}

func TestSelfCheck(t *testing.T) {
	out := Run(context.Background(), Request{Mode: "self-check"})
	if out.ExitCode != ExitOK {
		t.Fatalf("self-check failed: %+v", out)
	}
}
