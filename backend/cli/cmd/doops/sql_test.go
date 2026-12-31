package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestBuildDoSqlSkillRunArgsTranslatesToDosqlPlugin(t *testing.T) {
	var buf bytes.Buffer
	got, handled, err := buildDoSqlSkillRunArgs([]string{
		"--target", "gw-test",
		"--credential", "lab-test-mysql-migration",
		"--mode", "migrate",
		"--dir", "/root/ws/s1/migrations",
		"--dry-run",
	}, &buf)
	if err != nil || handled {
		t.Fatalf("buildDoSqlSkillRunArgs error=%v handled=%v", err, handled)
	}
	joined := strings.Join(got, " ")
	for _, want := range []string{
		"--target gw-test",
		"--skill dosql",
		"--script scripts/dosql_exec.py",
		"--credential DB=lab-test-mysql-migration",
		"-- --mode migrate",
		"--dir /root/ws/s1/migrations",
		"--dry-run",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("translated args %q missing %q", joined, want)
		}
	}
}

func TestBuildDoSqlSkillRunArgsRejectsMissingCredentialOnQuery(t *testing.T) {
	var buf bytes.Buffer
	_, _, err := buildDoSqlSkillRunArgs([]string{"--target", "gw-test", "--mode", "query", "--sql", "SELECT 1"}, &buf)
	if err == nil || !strings.Contains(err.Error(), "--credential is required") {
		t.Fatalf("expected missing credential error, got %v", err)
	}
}
