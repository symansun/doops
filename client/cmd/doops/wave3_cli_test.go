package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func setupWave3CLIEnv(t *testing.T, gatewayURL, token string, expiresAt string) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := map[string]any{
		"servers": []map[string]any{
			{
				"name":     "demo",
				"gateway":  gatewayURL,
				"cluster":  "prod",
				"instance": "node-1",
				"use":      "demo target",
			},
		},
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if token != "" {
		store := &AuthStore{
			Version: authStoreVersion,
			Credentials: map[string]GatewayAuth{
				gatewayAuthKey(gatewayURL): {
					Token:     token,
					TokenID:   "tok_wave3",
					Username:  "alice",
					IssuedAt:  time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
					ExpiresAt: expiresAt,
					Source:    "password-login",
				},
			},
		}
		rawAuth, err := json.Marshal(store)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), rawAuth, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return cfgPath
}

func runWave3Binary(t *testing.T, bin, cfgPath string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	env := append(os.Environ(), "DOOPS_CONFIG="+cfgPath)
	env = append(env, extraEnv...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			t.Fatalf("failed executing %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

func TestWave3SkillListTargetSkillsAndLegacyFallback(t *testing.T) {
	var useLegacy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/skills" || r.URL.Query().Get("target") != "prod/node-1" {
			t.Errorf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if useLegacy.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{
					{"slug": "dosql", "name": "DoSql", "scope": "system", "category": "database", "entrypoint": "scripts/query.sh"},
				},
				"agent_skills": []map[string]any{
					{"slug": "dosql", "name": "DoSql", "source": "synced"},
					{"slug": "nginx-ops", "name": "Nginx Ops", "source": "image"},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"target_skills": []map[string]any{
				{
					"slug":            "dosql",
					"name":            "DoSql",
					"source":          "synced",
					"scope":           "system",
					"category":        "database",
					"synced_on_agent": true,
					"scripts_probed":  true,
					"scripts": []map[string]any{
						{"path": "scripts/query.sh", "apply_only": false},
						{"path": "scripts/migrate.sh", "apply_only": true},
					},
					"mcp_tools": []string{"mcp_dosql_query"},
					"triggers":  []string{"skill_run", "ask", "ask_apply"},
				},
				{
					"slug":            "nginx-ops",
					"name":            "Nginx Ops",
					"source":          "image",
					"scope":           "system",
					"category":        "web",
					"synced_on_agent": true,
					"scripts_probed":  true,
					"scripts":         []any{},
					"triggers":        []string{"ask", "ask_apply"},
				},
			},
		})
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	// 1. Default table output with target_skills[]
	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, "skill", "list", "--target", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("skill list failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{"SLUG", "SOURCE", "SCRIPTS (*apply)", "MCP_APPLY", "TRIGGERS", "dosql", "scripts/migrate.sh*", "nginx-ops"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("skill list table missing %q:\n%s", want, stdout)
		}
	}

	// 2. Filtered JSON output (--runnable --source synced)
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "skill", "list", "--target", "demo", "--runnable", "--source", "synced", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("skill list --json failed: code=%d stderr=%q", code, stderr)
	}
	var parsed struct {
		Target       string               `json:"target"`
		TargetSkills []cliTargetSkillView `json:"target_skills"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	if parsed.Target != "prod/node-1" || len(parsed.TargetSkills) != 1 || parsed.TargetSkills[0].Slug != "dosql" {
		t.Fatalf("unexpected filtered skills: %+v", parsed)
	}

	// 3. Legacy Gateway fallback emits stderr upgrade warning and still renders skills
	useLegacy.Store(true)
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "skill", "list", "--target", "demo")
	if code != 0 {
		t.Fatalf("legacy fallback failed: code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "upgrade Gateway") || !strings.Contains(stdout, "dosql") || !strings.Contains(stdout, "nginx-ops") {
		t.Fatalf("legacy fallback mismatch: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestWave3AskSkillValidationAndWireField(t *testing.T) {
	var seenSkill string
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var req map[string]any
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			switch req["method"] {
			case "initialize":
				_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": agentInitializeResult()})
			case "tools/call":
				params, _ := req["params"].(map[string]any)
				args, _ := params["arguments"].(map[string]any)
				seenSkill, _ = args["skill"].(string)
				_ = conn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": "skill-routed-ok"}}},
				})
			}
		}
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	// Valid --skill forwards arguments["skill"]
	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, "-session", "ask-skill-1", "ask", "--target", "demo", "--skill", "nginx-ops", "--msg", "check nginx")
	if code != 0 || seenSkill != "nginx-ops" || !strings.Contains(stdout, "skill-routed-ok") {
		t.Fatalf("ask --skill failed: code=%d seenSkill=%q stdout=%q stderr=%q", code, seenSkill, stdout, stderr)
	}

	// Invalid slug exits 2
	_, stderr, code = runWave3Binary(t, bin, cfg, nil, "-session", "ask-skill-2", "ask", "--target", "demo", "--skill", "Bad_Slug!", "--msg", "check")
	if code != 2 || !strings.Contains(stderr, "invalid --skill") {
		t.Fatalf("invalid --skill should exit 2: code=%d stderr=%q", code, stderr)
	}

	// Mutually exclusive with --application-plan exits 2
	planFile := filepath.Join(t.TempDir(), "plan.json")
	_ = os.WriteFile(planFile, []byte(`{"release":"app"}`), 0o600)
	_, stderr, code = runWave3Binary(t, bin, cfg, nil, "-session", "ask-skill-3", "ask", "--target", "demo", "--apply", "--skill", "nginx-ops", "--application-plan", planFile)
	if code != 2 || !strings.Contains(stderr, "--application-plan cannot be combined") {
		t.Fatalf("--skill + --application-plan should exit 2: code=%d stderr=%q", code, stderr)
	}
}

func TestWave3CredentialGrantsVersionsAndListJSON(t *testing.T) {
	const secretCanary = "CANARY_SECRET_DO_NOT_ECHO"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"credentials": []map[string]any{
					{"id": "cred_1", "name": "reg-cred", "scope": "personal", "type": "registry", "state": "active"},
				},
			})
		case "/v1/credentials/cred_1/grants":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"grants": []map[string]any{
					{
						"id": "grant_1", "credential_id": "cred_1", "state": "active",
						"scope": map[string]any{"cluster": "prod", "instance": "node-1", "namespace": "apps", "use": "imagePull"},
					},
				},
			})
		case "/v1/credentials/cred_1/versions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"versions": []map[string]any{
					{"id": "ver_1", "credential_id": "cred_1", "payload_digest": "sha256:abc", "state": "active", "payload": secretCanary},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	// credential list --json
	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, "credential", "list", "--target", "demo", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("credential list --json failed: code=%d stderr=%q", code, stderr)
	}
	var listResp map[string]any
	if err := json.Unmarshal([]byte(stdout), &listResp); err != nil {
		t.Fatalf("credential list --json not valid JSON: %v", err)
	}

	// credential grants --json
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "credential", "grants", "--target", "demo", "--id", "cred_1", "--json")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "grant_1") {
		t.Fatalf("credential grants --json failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var grantsResp map[string]any
	if err := json.Unmarshal([]byte(stdout), &grantsResp); err != nil {
		t.Fatalf("credential grants --json not valid JSON: %v", err)
	}

	// credential versions --json must NOT leak payload field even if server sent one
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "credential", "versions", "--target", "demo", "--id", "cred_1", "--json")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "ver_1") {
		t.Fatalf("credential versions --json failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, secretCanary) {
		t.Fatalf("credential versions leaked payload canary: %s", stdout)
	}
}

func TestWave3AuditListFiltersAndGlobalView(t *testing.T) {
	var seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audit" {
			http.NotFound(w, r)
			return
		}
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"events": []map[string]any{
				{
					"id": 42, "user_id": "usr_1", "username": "alice", "token_id": "tok_1",
					"cluster": "prod", "instance": "node-1", "action": "exec",
					"session": "s1", "command_summary": "uptime", "status": "success",
					"started_at": "2026-01-01T12:00:00Z",
				},
			},
		})
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil,
		"audit", "list", "--target", "demo",
		"--bound-target", "prod/node-1", "--session", "s1", "--action", "exec",
		"--status", "success", "--user", "alice", "--correlation-id", "corr_1",
		"--since", "2026-01-01T00:00:00Z", "--until", "2026-01-02T00:00:00Z",
		"--before-id", "99", "--limit", "25", "--global", "--json",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("audit list failed: code=%d stderr=%q", code, stderr)
	}
	for _, kv := range []string{"cluster=prod", "instance=node-1", "session=s1", "action=exec", "status=success", "username=alice", "correlation_id=corr_1", "before_id=99", "limit=25", "view=global"} {
		if !strings.Contains(seenQuery, kv) {
			t.Fatalf("audit query missing %q: %s", kv, seenQuery)
		}
	}
	var resp cliAuditResponse
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil || len(resp.Events) != 1 || resp.Events[0].ID != 42 {
		t.Fatalf("unexpected audit json: err=%v out=%s", err, stdout)
	}

	// Invalid --since exits 2
	_, _, code = runWave3Binary(t, bin, cfg, nil, "audit", "list", "--target", "demo", "--since", "not-a-time")
	if code != 2 {
		t.Fatalf("invalid --since should exit 2, got %d", code)
	}
}

func TestWave3MonitorAlertGovernanceLifecycle(t *testing.T) {
	var actions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/monitor/alert-governance" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			actions = append(actions, "GET")
			_ = json.NewEncoder(w).Encode(map[string]any{"silences": []any{}, "acks": []any{}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		act, _ := body["action"].(string)
		actions = append(actions, act)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "action": act})
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	// dry-run should not hit server
	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil,
		"monitor", "alert-governance", "silence-create", "--target", "demo",
		"--reason", "planned maintenance", "--duration-mins", "30", "--bound-target", "prod/node-1", "--freeze-changes", "--dry-run",
	)
	if code != 0 || stderr != "" || !strings.Contains(stdout, `"dry_run": true`) || len(actions) != 0 {
		t.Fatalf("dry-run failed: code=%d actions=%v out=%s err=%s", code, actions, stdout, stderr)
	}

	// live list -> silence-create -> silence-delete -> ack -> unack
	for _, cmdArgs := range [][]string{
		{"monitor", "alert-governance", "list", "--target", "demo"},
		{"monitor", "alert-governance", "silence-create", "--target", "demo", "--reason", "upgrade", "--duration-mins", "60", "--bound-target", "prod/node-1"},
		{"monitor", "alert-governance", "silence-delete", "--target", "demo", "--id", "sil_123"},
		{"monitor", "alert-governance", "ack", "--target", "demo", "--alert-key", "run:123", "--note", "investigating"},
		{"monitor", "alert-governance", "unack", "--target", "demo", "--alert-key", "run:123"},
	} {
		stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, cmdArgs...)
		if code != 0 || stderr != "" {
			t.Fatalf("command %v failed: code=%d stderr=%q stdout=%q", cmdArgs, code, stderr, stdout)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
			t.Fatalf("command %v returned non-JSON: %v\n%s", cmdArgs, err, stdout)
		}
	}
	want := "GET,create_silence,delete_silence,ack_alert,unack_alert"
	if strings.Join(actions, ",") != want {
		t.Fatalf("actions = %v, want %s", actions, want)
	}
}

func TestWave3TunnelStatusPreviewGrantAndRoutes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"configured": true, "connected": true, "tunnelId": "doops-prod-node-1", "publicOrigin": "https://preview.example",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels/preview-grant":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url": "https://preview.example/t/grant-1/", "expiresAt": "2027-01-02T14:00:00Z",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/edge-routes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"routes": []map[string]any{
					{"hostname": "app.example.com", "tunnelId": "doops-prod-node-1", "backend": "127.0.0.1:443", "mode": "tls-passthrough", "enabled": true},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels/edge-routes":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "hostname": "app.example.com"})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/tunnels/edge-routes/app.example.com":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "hostname": "app.example.com"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, "tunnel", "status", "--target", "demo", "--json")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "doops-prod-node-1") {
		t.Fatalf("tunnel status failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "tunnel", "preview-grant", "--target", "demo", "--port", "8080", "--path", "/health", "--ttl", "300")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "preview_url=https://preview.example/t/grant-1/") {
		t.Fatalf("tunnel preview-grant failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "tunnel", "routes", "list", "--target", "demo")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "app.example.com") {
		t.Fatalf("tunnel routes list failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "tunnel", "routes", "set", "--target", "demo", "--hostname", "app.example.com", "--backend", "127.0.0.1:443")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "tunnel_id=doops-prod-node-1") {
		t.Fatalf("tunnel routes set failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runWave3Binary(t, bin, cfg, nil, "tunnel", "routes", "delete", "--target", "demo", "--hostname", "app.example.com")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "deleted=true") {
		t.Fatalf("tunnel routes delete failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestWave3StandardizedExitCodesAndTokenExpiry(t *testing.T) {
	var statusToReturn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(statusToReturn.Load())
		if code == 0 {
			code = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    "test_error",
			"message": "synthetic status error",
		})
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)

	// Exit 2: invalid arg
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")
	_, _, code := runWave3Binary(t, bin, cfg, nil, "audit", "list")
	if code != 2 {
		t.Fatalf("missing required flag: got exit %d, want 2", code)
	}

	// Exit 3: missing local login
	cfgNoLogin := setupWave3CLIEnv(t, srv.URL, "", "")
	_, stderr, code := runWave3Binary(t, bin, cfgNoLogin, nil, "audit", "list", "--target", "demo")
	if code != 3 || !strings.Contains(stderr, "next: doops login --gateway") {
		t.Fatalf("missing login: got exit %d stderr=%q, want 3 + login next", code, stderr)
	}

	// Exit 3: expired local token detected before network call
	cfgExpired := setupWave3CLIEnv(t, srv.URL, "synthetic-expired-token", time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	_, stderr, code = runWave3Binary(t, bin, cfgExpired, nil, "audit", "list", "--target", "demo")
	if code != 3 || !strings.Contains(stderr, "expired") || !strings.Contains(stderr, "next: doops login --gateway") {
		t.Fatalf("expired token: got exit %d stderr=%q, want 3 + expiry + login next", code, stderr)
	}

	// Exit 3: HTTP 401
	statusToReturn.Store(http.StatusUnauthorized)
	_, stderr, code = runWave3Binary(t, bin, cfg, nil, "audit", "list", "--target", "demo")
	if code != 3 || !strings.Contains(stderr, "next: doops login --gateway") {
		t.Fatalf("HTTP 401: got exit %d stderr=%q, want 3 + login next", code, stderr)
	}

	// Exit 4: HTTP 403
	statusToReturn.Store(http.StatusForbidden)
	_, _, code = runWave3Binary(t, bin, cfg, nil, "audit", "list", "--target", "demo")
	if code != 4 {
		t.Fatalf("HTTP 403: got exit %d, want 4", code)
	}

	// Exit 5: HTTP 503
	statusToReturn.Store(http.StatusServiceUnavailable)
	_, stderr, code = runWave3Binary(t, bin, cfg, nil, "audit", "list", "--target", "demo")
	if code != 5 || !strings.Contains(stderr, "next: doops list --status") {
		t.Fatalf("HTTP 503: got exit %d stderr=%q, want 5 + list --status next", code, stderr)
	}

	// Exit 1: HTTP 500
	statusToReturn.Store(http.StatusInternalServerError)
	_, _, code = runWave3Binary(t, bin, cfg, nil, "audit", "list", "--target", "demo")
	if code != 1 {
		t.Fatalf("HTTP 500: got exit %d, want 1", code)
	}

	// Unit verify RPC -32004 -> exit 5 + next: doops list --status, and -32003 -> exit 4
	c5, msg5 := classifyCLIError(&gatewayRPCError{Code: -32004, Message: "target offline: prod/node-1"})
	if c5 != 5 || !strings.Contains(msg5, "next: doops list --status") {
		t.Fatalf("RPC -32004 classified as (%d, %q), want (5, next: doops list --status)", c5, msg5)
	}
	c4, _ := classifyCLIError(&gatewayRPCError{Code: -32003, Message: "skill_exec_apply_required"})
	if c4 != 4 {
		t.Fatalf("RPC -32003 classified as %d, want 4", c4)
	}
}

func TestWave3LogoutServerRevocationAndLocalOnly(t *testing.T) {
	var logoutCalls atomic.Int32
	var failLogout atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout" {
			logoutCalls.Add(1)
			if failLogout.Load() {
				http.Error(w, "gateway down", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "revoked": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)

	// 1. Default logout calls server and reports server_revoked=true
	cfg1 := setupWave3CLIEnv(t, srv.URL, "synthetic-logout-tok-1", "")
	stdout, stderr, code := runWave3Binary(t, bin, cfg1, nil, "logout", "--target", "demo")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "server_revoked=true") || logoutCalls.Load() != 1 {
		t.Fatalf("default logout failed: code=%d calls=%d stdout=%q stderr=%q", code, logoutCalls.Load(), stdout, stderr)
	}

	// 2. Server failure warns on stderr, still cleans auth.json, reports server_revoked=false
	failLogout.Store(true)
	cfg2 := setupWave3CLIEnv(t, srv.URL, "synthetic-logout-tok-2", "")
	stdout, stderr, code = runWave3Binary(t, bin, cfg2, nil, "logout", "--target", "demo")
	if code != 0 || !strings.Contains(stderr, "warning: server logout failed") || !strings.Contains(stdout, "server_revoked=false") {
		t.Fatalf("fallback logout failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	rawAuth, _ := os.ReadFile(filepath.Join(filepath.Dir(cfg2), "auth.json"))
	if strings.Contains(string(rawAuth), "synthetic-logout-tok-2") {
		t.Fatalf("local auth was not cleaned after failed server logout")
	}

	// 3. --local-only skips network completely
	callsBefore := logoutCalls.Load()
	cfg3 := setupWave3CLIEnv(t, srv.URL, "synthetic-logout-tok-3", "")
	stdout, stderr, code = runWave3Binary(t, bin, cfg3, nil, "logout", "--target", "demo", "--local-only")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "server_revoked=skipped") || logoutCalls.Load() != callsBefore {
		t.Fatalf("--local-only logout failed: code=%d calls=%d stdout=%q stderr=%q", code, logoutCalls.Load(), stdout, stderr)
	}
}

func TestWave3QueryCommandsJSONAndCommandRegistry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/targets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"targets": []map[string]any{
					{"cluster": "prod", "instance": "node-1", "key": "prod/node-1", "status": "online", "enrolled": true},
				},
			})
		case "/v1/background-tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": []map[string]any{{"audit_id": 7, "status": "success", "command_summary": "sleep 1"}}})
		case "/v1/background-tasks/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"audit_id": 7, "status": "success", "output": "done\n"})
		case "/v1/admin/users":
			_ = json.NewEncoder(w).Encode(map[string]any{"users": []map[string]any{{"id": "u1", "name": "alice", "is_admin": true}}})
		case "/v1/admin/grants":
			_ = json.NewEncoder(w).Encode(map[string]any{"grants": []map[string]any{{"id": 1, "user_id": "u1", "cluster": "prod", "instance": "node-1"}}})
		case "/v1/admin/instances":
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []map[string]any{{"cluster": "prod", "instance": "node-1", "status": "online"}}})
		case "/v1/admin/proxy-routes":
			_ = json.NewEncoder(w).Encode(map[string]any{"routes": []map[string]any{{"id": "pr1", "host": "app.example", "cluster": "prod", "instance": "node-1", "upstream": "http://127.0.0.1:8080"}}})
		case "/v1/admin/webhooks":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoints": []map[string]any{{"id": "wh1", "name": "ops", "enabled": true}}})
		case "/v1/admin/tokens":
			_ = json.NewEncoder(w).Encode(map[string]any{"tokens": []map[string]any{{"id": "tok1", "kind": "user", "name": "cli"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	cases := [][]string{
		{"list", "--json"},
		{"list", "--status", "--json"},
		{"targets", "--target", "demo", "--json"},
		{"task", "list", "--target", "demo", "--json"},
		{"task", "status", "--target", "demo", "--id", "7", "--json"},
		{"admin", "user", "list", "--target", "demo", "--json"},
		{"admin", "grant", "list", "--target", "demo", "--json"},
		{"admin", "instance", "list", "--target", "demo", "--json"},
		{"admin", "proxy", "list", "--target", "demo", "--json"},
		{"admin", "webhook", "list", "--target", "demo", "--json"},
		{"admin", "token", "list", "--target", "demo", "--json"},
	}
	for _, cmdArgs := range cases {
		stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, cmdArgs...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v failed: code=%d stderr=%q stdout=%q", cmdArgs, code, stderr, stdout)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
			t.Fatalf("%v did not produce single valid JSON: %v\n%s", cmdArgs, err, stdout)
		}
	}

	// Verify unknownCommand suggests Wave 3 & previously missing top-level commands
	for typo, want := range map[string]string{
		"audti":  "audit",
		"tunel":  "tunnel",
		"skil":   "skill",
		"monitr": "monitor",
		"exprot": "export",
	} {
		msg := unknownCommand(typo)
		if !strings.Contains(msg, want) {
			t.Fatalf("unknownCommand(%q) = %q, want suggestion %q", typo, msg, want)
		}
	}
}

func TestWave3OutputGuardSanitizationEnvelopeAndJSONRawBypass(t *testing.T) {
	// 1. Unit test chunk-split OSC & Bidi stripping
	var san untrustedOutputSanitizer
	part1 := san.Process("hello \x1b]0;malicious")
	part2 := san.Process(" title\x07world \u202eevil\u2066ok\x1b]52;c;YmFk\x1b\\!")
	got := part1 + part2 + san.Flush()
	if got != "hello world evilok!" {
		t.Fatalf("sanitizer output = %q, want %q", got, "hello world evilok!")
	}

	// 2. End-to-end WS exec: non-TTY strips OSC/Bidi + wraps envelope; --raw skips both; JSON skips envelope
	payload := "ok\x1b]0;pwn\x07\u202eend\n"
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var req map[string]any
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			switch req["method"] {
			case "initialize":
				_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": agentInitializeResult()})
			case "tools/call":
				_ = conn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "notifications/message",
					"params":  map[string]any{"request_id": req["id"], "kind": "raw", "data": payload},
				})
				_ = conn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result": map[string]any{
						"content":           []map[string]any{{"type": "text", "text": "Command completed."}},
						"structuredContent": map[string]any{"kind": "doops.command-result", "streamed": true},
					},
				})
			}
		}
	}))
	defer srv.Close()

	bin := buildDoopsCLIBinary(t)
	cfg := setupWave3CLIEnv(t, srv.URL, "synthetic-wave3-token", "")

	// Non-raw + -output-envelope: strips OSC/Bidi and wraps with matching 16-hex nonce
	stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, "-output-envelope", "-session", "env-1", "exec", "--target", "demo", "--cmd", "echo hi")
	if code != 0 || stderr != "" {
		t.Fatalf("exec with envelope failed: code=%d stderr=%q", code, stderr)
	}
	if strings.Contains(stdout, "\x1b]0;") || strings.Contains(stdout, "\u202e") {
		t.Fatalf("non-TTY non-raw output leaked OSC/Bidi: %q", stdout)
	}
	reStart := regexp.MustCompile(`<<<DOOPS_UNTRUSTED_OUTPUT_START nonce=([0-9a-f]{16}) source=doops_shell>>>`)
	m := reStart.FindStringSubmatch(stdout)
	if len(m) != 2 || !strings.Contains(stdout, "<<<DOOPS_UNTRUSTED_OUTPUT_END nonce="+m[1]+">>>") {
		t.Fatalf("missing matching envelope nonce markers in:\n%s", stdout)
	}

	// --raw with DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1 strictly skips envelope and preserves exact raw bytes
	stdout, stderr, code = runWave3Binary(t, bin, cfg, []string{"DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1"}, "-session", "env-raw", "exec", "--target", "demo", "--raw", "--cmd", "echo hi")
	if code != 0 || stderr != "" {
		t.Fatalf("exec --raw failed: code=%d stderr=%q", code, stderr)
	}
	if stdout != payload {
		t.Fatalf("exec --raw must skip envelope and sanitizer: got %q, want %q", stdout, payload)
	}

	// JSON command with DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1 strictly skips envelope
	stdout, stderr, code = runWave3Binary(t, bin, cfg, []string{"DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1"}, "list", "--json")
	if code != 0 || stderr != "" || strings.Contains(stdout, "DOOPS_UNTRUSTED_OUTPUT") {
		t.Fatalf("list --json must skip envelope: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
		t.Fatalf("list --json polluted by envelope: %v\n%s", err, stdout)
	}
}

func TestWave3AllNewSubcommandsHelpExitZero(t *testing.T) {
	bin := buildDoopsCLIBinary(t)
	cfg := filepath.Join(t.TempDir(), "config.json")
	cases := [][]string{
		{"skill", "--help"},
		{"skill", "list", "--help"},
		{"credential", "grants", "--help"},
		{"credential", "versions", "--help"},
		{"audit", "--help"},
		{"audit", "list", "--help"},
		{"monitor", "alert-governance", "--help"},
		{"monitor", "alert-governance", "silence-create", "--help"},
		{"tunnel", "--help"},
		{"tunnel", "status", "--help"},
		{"tunnel", "preview-grant", "--help"},
		{"tunnel", "routes", "--help"},
		{"logout", "--help"},
	}
	for _, cmdArgs := range cases {
		stdout, stderr, code := runWave3Binary(t, bin, cfg, nil, cmdArgs...)
		if code != 0 || stdout == "" || stderr != "" {
			t.Fatalf("%v --help contract broken: code=%d stdout=%q stderr=%q", cmdArgs, code, stdout, stderr)
		}
	}
}
