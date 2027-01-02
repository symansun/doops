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

func TestRunSkillCommandHelpAndValidation(t *testing.T) {
	var out bytes.Buffer
	if err := runSkillCommand(nil, "", nil, nil, &out); err != nil {
		t.Fatalf("skill help failed: %v", err)
	}
	if !strings.Contains(out.String(), "doops -session <s> skill run") {
		t.Fatalf("unexpected skill usage: %s", out.String())
	}

	out.Reset()
	if err := runSkillCommand([]string{"run", "-h"}, "", nil, errors.New("no config"), &out); err != nil {
		t.Fatalf("skill run -h should succeed without session or config: %v", err)
	}
	if !strings.Contains(out.String(), "-session") || !strings.Contains(out.String(), "-target") {
		t.Fatalf("expected skill run -h to list -session and -target, got: %s", out.String())
	}

	out.Reset()
	err := runSkillCommand([]string{"run", "--skill", "wrd", "--script", "scripts/wrd.mjs"}, "", nil, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "--target is required") {
		t.Fatalf("expected missing --target error, got %v", err)
	}
}

func TestRunSkillRunCommandCallsGatewayEndpointAndParsesResponse(t *testing.T) {
	var gotPath string
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"skill":"reverse-proxy-ops","script":"scripts/proxy.mjs","exit_code":0,"duration_ms":42,"stdout":"domain=app.example.com"}`))
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	authStore := &AuthStore{}
	authStore.SetGateway(srv.URL, "test-gateway-token")
	if err := authStore.Save(); err != nil {
		t.Fatal(err)
	}
	servers := []Server{{
		Name:     "node-a",
		Gateway:  srv.URL,
		Cluster:  "cluster-a",
		Instance: "node-a",
	}}
	var out bytes.Buffer
	err := runSkillCommand([]string{
		"run",
		"--target", "node-a",
		"--skill", "reverse-proxy-ops",
		"--script", "scripts/proxy.mjs",
		"--credential", "PROXY_CREDENTIAL=ops-reverse-proxy",
		"--", "find", "--domain", "app.example.com",
	}, "sess-cli-test", servers, nil, &out)
	if err != nil {
		t.Fatalf("runSkillCommand failed: %v", err)
	}
	if gotPath != "/v1/targets/cluster-a/node-a/skills/reverse-proxy-ops/run" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotPayload["session_id"] != "sess-cli-test" || gotPayload["script"] != "scripts/proxy.mjs" {
		t.Fatalf("unexpected payload: %+v", gotPayload)
	}
	creds, _ := gotPayload["credentials"].(map[string]any)
	if creds["PROXY_CREDENTIAL"] != "ops-reverse-proxy" {
		t.Fatalf("unexpected credentials map: %+v", creds)
	}
	if !strings.Contains(out.String(), "domain=app.example.com") {
		t.Fatalf("unexpected stdout: %q", out.String())
	}
}

func TestRunSkillRunCommandResolvesSessionAutomaticallyAndSupportsSubcommandFlag(t *testing.T) {
	generatedPattern := regexp.MustCompile(`^ses_[0-9a-f]{16}$`)
	cases := []struct {
		name          string
		globalSession string
		extraArgs     []string
		wantExact     string
	}{
		{
			name:          "omitted session auto-generates valid session id",
			globalSession: "",
			extraArgs:     nil,
			wantExact:     "",
		},
		{
			name:          "subcommand --session is used when global -session omitted",
			globalSession: "",
			extraArgs:     []string{"--session", "skill-sub-1"},
			wantExact:     "skill-sub-1",
		},
		{
			name:          "global -session takes precedence over subcommand --session",
			globalSession: "skill-global-1",
			extraArgs:     []string{"--session", "skill-sub-ignored"},
			wantExact:     "skill-global-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPayload map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"skill":"demo","script":"scripts/check.sh","exit_code":0,"stdout":"ok"}`))
			}))
			defer srv.Close()

			t.Setenv("HOME", t.TempDir())
			authStore := &AuthStore{}
			authStore.SetGateway(srv.URL, "test-gateway-token")
			if err := authStore.Save(); err != nil {
				t.Fatal(err)
			}
			servers := []Server{{
				Name:     "node-a",
				Gateway:  srv.URL,
				Cluster:  "cluster-a",
				Instance: "node-a",
			}}

			args := append([]string{"run", "--target", "node-a", "--skill", "demo", "--script", "scripts/check.sh"}, tc.extraArgs...)
			var out bytes.Buffer
			if err := runSkillCommand(args, tc.globalSession, servers, nil, &out); err != nil {
				t.Fatalf("runSkillCommand failed: %v", err)
			}
			gotSession, _ := gotPayload["session_id"].(string)
			if tc.wantExact != "" {
				if gotSession != tc.wantExact {
					t.Fatalf("session_id = %q, want %q", gotSession, tc.wantExact)
				}
				return
			}
			if !generatedPattern.MatchString(gotSession) {
				t.Fatalf("session_id = %q, want auto-generated ses_<16 hex>", gotSession)
			}
		})
	}
}
