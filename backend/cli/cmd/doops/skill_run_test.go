package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	err := runSkillCommand([]string{"run", "--target", "admin", "--skill", "wrd", "--script", "scripts/wrd.mjs"}, "", nil, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "-session") {
		t.Fatalf("expected missing -session error, got %v", err)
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
