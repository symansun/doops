package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestBuildDoSqlSkillRunArgsRoutesReadAndApplyScripts(t *testing.T) {
	var buf bytes.Buffer
	gotRead, handled, err := buildDoSqlSkillRunArgs([]string{
		"--target", "gw-test",
		"--credential", "lab-test-mysql-migration",
		"--database", "orders_db",
		"--mode", "migrate",
		"--dir", "/root/ws/s1/migrations",
		"--dry-run",
	}, &buf)
	if err != nil || handled {
		t.Fatalf("buildDoSqlSkillRunArgs(dry-run) error=%v handled=%v", err, handled)
	}
	joinedRead := strings.Join(gotRead, " ")
	for _, want := range []string{
		"--target gw-test",
		"--skill dosql",
		"--script scripts/dosql-read",
		"--credential DB=lab-test-mysql-migration",
		"-- --mode migrate",
		"--database orders_db",
		"--dir /root/ws/s1/migrations",
		"--dry-run",
	} {
		if !strings.Contains(joinedRead, want) {
			t.Fatalf("translated read args %q missing %q", joinedRead, want)
		}
	}

	gotApply, handled, err := buildDoSqlSkillRunArgs([]string{
		"--target", "gw-test",
		"--credential", "lab-test-mysql-migration",
		"--mode", "execute",
		"--sql", "UPDATE t SET x=1 WHERE id=1",
	}, &buf)
	if err != nil || handled {
		t.Fatalf("buildDoSqlSkillRunArgs(execute) error=%v handled=%v", err, handled)
	}
	if !strings.Contains(strings.Join(gotApply, " "), "--script scripts/dosql-apply") {
		t.Fatalf("expected execute to route to scripts/dosql-apply, got %q", strings.Join(gotApply, " "))
	}
}

func TestBuildDoSqlSkillRunArgsRejectsMissingCredentialOnQuery(t *testing.T) {
	var buf bytes.Buffer
	_, _, err := buildDoSqlSkillRunArgs([]string{"--target", "gw-test", "--mode", "query", "--sql", "SELECT 1"}, &buf)
	if err == nil || !strings.Contains(err.Error(), "--credential is required") {
		t.Fatalf("expected missing credential error, got %v", err)
	}
}

func TestRunSQLCommandHelpAndSessionAutoGeneration(t *testing.T) {
	var helpBuf bytes.Buffer
	if err := runSQLCommand([]string{"-h"}, "", nil, errors.New("no config"), &helpBuf); err != nil {
		t.Fatalf("sql -h failed: %v", err)
	}
	if !strings.Contains(helpBuf.String(), "--session") || !strings.Contains(helpBuf.String(), "--credential") || !strings.Contains(helpBuf.String(), "--database") {
		t.Fatalf("sql -h output missing expected flags: %s", helpBuf.String())
	}

	generatedPattern := regexp.MustCompile(`^ses_[0-9a-f]{16}$`)
	cases := []struct {
		name          string
		globalSession string
		args          []string
		wantExact     string
	}{
		{
			name:          "omitted session auto-generates valid session id",
			globalSession: "",
			args:          []string{"--target", "gw-test", "--credential", "db-ro", "--mode", "query", "--sql", "SELECT 1"},
			wantExact:     "",
		},
		{
			name:          "subcommand --session forwards to skill run",
			globalSession: "",
			args:          []string{"--target", "gw-test", "--session", "sql-sub-42", "--credential", "db-ro", "--mode", "query", "--sql", "SELECT 1"},
			wantExact:     "sql-sub-42",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var gotPayload map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"skill":"dosql","script":"scripts/dosql-read","exit_code":0,"stdout":"{\"ok\":true}"}`))
			}))
			defer srv.Close()

			t.Setenv("HOME", t.TempDir())
			authStore := &AuthStore{}
			authStore.SetGateway(srv.URL, "test-gateway-token")
			if err := authStore.Save(); err != nil {
				t.Fatal(err)
			}
			servers := []Server{{
				Name:     "gw-test",
				Gateway:  srv.URL,
				Cluster:  "cluster-a",
				Instance: "node-a",
			}}

			var out bytes.Buffer
			if err := runSQLCommand(tc.args, tc.globalSession, servers, nil, &out); err != nil {
				t.Fatalf("runSQLCommand failed: %v", err)
			}
			if gotPath != "/v1/targets/cluster-a/node-a/skills/dosql/run" {
				t.Fatalf("unexpected gateway path: %s", gotPath)
			}
			gotSession, _ := gotPayload["session_id"].(string)
			if tc.wantExact != "" {
				if gotSession != tc.wantExact {
					t.Fatalf("session_id = %q, want %q", gotSession, tc.wantExact)
				}
				return
			}
			if !generatedPattern.MatchString(gotSession) {
				t.Fatalf("expected auto-generated session id matching %s, got %q", generatedPattern, gotSession)
			}
		})
	}
}
