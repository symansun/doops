package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSecurityAuditTokenRejectedForbiddenAndConnectRejected(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "file")
	rootDir := t.TempDir()
	dbPath := filepath.Join(rootDir, "gateway.db")
	store, err := OpenGatewayStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	secret := []byte("synthetic-console-forward-secret-sec-audit")
	hub := NewGatewayHub(store, GatewayHubOptions{
		ConsoleForwardSecret:   secret,
		RequireAgentEnrollment: true,
	})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "secadmin", Password: "Synthetic-Admin-Pass!1"})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	memberUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "secmember", Password: "Synthetic-Member-Pass!1"})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	revokedTok, err := store.CreateToken(CreateTokenRequest{
		Kind:   TokenKindUser,
		UserID: adminUser.ID,
		Name:   "stolen-canary-token",
	})
	if err != nil {
		t.Fatalf("create revoked token: %v", err)
	}
	if err := store.RevokeToken(revokedTok.ID); err != nil {
		t.Fatalf("revoke token: %v", err)
	}

	memberTok, err := store.CreateToken(CreateTokenRequest{
		Kind:   TokenKindUser,
		UserID: memberUser.ID,
		Name:   "member-cli-token",
	})
	if err != nil {
		t.Fatalf("create member token: %v", err)
	}

	doReq := func(method, urlPath, bearer, ip, ua string, body io.Reader) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+urlPath, body)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if ip != "" {
			req.Header.Set("X-Real-IP", ip)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp
	}

	const (
		attackerIP     = "198.51.100.44"
		memberIP       = "203.0.113.55"
		bogusToken     = "dgw_user_deadbeef_tok_000000000000000000000000_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		bogusEnrollTok = "dgw_enroll_synthetic_bad_secret_canary_999"
	)

	// 1. Replay of a revoked token must return 401 and audit exact token/user metadata without plaintext.
	resp := doReq(http.MethodGet, "/v1/rpc?cluster=prod-a&instance=node-1", revokedTok.Plaintext, attackerIP, "prl-probe/1.0", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", resp.StatusCode)
	}

	// 2. Forged/unknown token must return 401 and audit without leaking token or enumerating subject.
	resp = doReq(http.MethodGet, "/v1/targets", bogusToken, attackerIP, "prl-probe/1.0", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bogus token status = %d, want 401", resp.StatusCode)
	}

	// 3. Repeated 401 spam from same IP/route/code is bounded by securityAuditBurst.
	for i := 0; i < securityAuditBurst+5; i++ {
		r := doReq(http.MethodGet, "/v1/targets", bogusToken, attackerIP, "prl-probe/1.0", nil)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("spam attempt %d status = %d, want 401", i, r.StatusCode)
		}
	}

	// 3b. Missing Authorization header must return 401 without polluting audit_events.
	resp = doReq(http.MethodGet, "/v1/targets", "", attackerIP, "anon-scanner/1.0", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", resp.StatusCode)
	}

	// 4. Forbidden 403 execution/mutation paths: /v1/rpc, /v1/git, POST /v1/monitor/schedules.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/rpc?cluster=prod-a&instance=node-1", ""},
		{http.MethodGet, "/v1/git/prod-a/node-1/app.git/info/refs?service=git-upload-pack", ""},
		{http.MethodPost, "/v1/monitor/schedules", `{"action":"create","name":"unauth","interval_seconds":3600}`},
	} {
		var bodyReader io.Reader
		if tc.body != "" {
			bodyReader = strings.NewReader(tc.body)
		}
		r := doReq(tc.method, tc.path, memberTok.Plaintext, memberIP, "member-cli/1.0", bodyReader)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s status = %d, want 403", tc.method, tc.path, r.StatusCode)
		}
	}

	// 5. Rejected Agent & Edge enrollment connections must return 401 and audit agent:connect_rejected.
	resp = doReq(http.MethodGet, "/v1/agent/connect?cluster=prod-a&instance=node-1", bogusEnrollTok, attackerIP, "rogue-agent/1", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad agent enrollment status = %d, want 401", resp.StatusCode)
	}
	resp = doReq(http.MethodGet, "/v1/edge/connect?cluster=prod-a&instance=node-1", bogusEnrollTok, attackerIP, "rogue-edge/1", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad edge enrollment status = %d, want 401", resp.StatusCode)
	}

	events, err := store.ListAuditFiltered(AuditFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListAuditFiltered: %v", err)
	}

	var (
		sawRevokedReplay bool
		bogusRejectCount int
		forbiddenRoutes  = map[string]bool{}
		sawAgentReject   bool
		sawEdgeReject    bool
	)
	for _, ev := range events {
		joined := strings.Join([]string{ev.Username, ev.TokenName, ev.CommandSummary, ev.Error, ev.Tail, ev.UserAgent}, " ")
		for _, secretCanary := range []string{revokedTok.Plaintext, memberTok.Plaintext, bogusToken, bogusEnrollTok} {
			if strings.Contains(joined, secretCanary) {
				t.Fatalf("audit event %d leaked secret canary: %+v", ev.ID, ev)
			}
		}
		switch ev.Action {
		case ActionAuthTokenRejected:
			if ev.Error == "gateway_auth_revoked" {
				sawRevokedReplay = true
				if ev.UserID != adminUser.ID || ev.Username != "secadmin" || ev.TokenID != revokedTok.ID || ev.TokenName != "stolen-canary-token" {
					t.Fatalf("revoked replay missing verified subject metadata: %+v", ev)
				}
				if ev.ClientIP != attackerIP || ev.UserAgent != "prl-probe/1.0" || ev.Status != "blocked" {
					t.Fatalf("revoked replay unexpected metadata: %+v", ev)
				}
				if ev.Cluster != "prod-a" || ev.Instance != "node-1" {
					t.Fatalf("revoked replay missing rpc target: %+v", ev)
				}
			} else if ev.Error == "gateway_auth_invalid" {
				bogusRejectCount++
				if ev.UserID != "" || ev.TokenID != "" {
					t.Fatalf("unknown token must not populate subject: %+v", ev)
				}
				if ev.ClientIP != attackerIP {
					t.Fatalf("unknown token client_ip = %q, want %q", ev.ClientIP, attackerIP)
				}
			} else if ev.Error == "gateway_auth_missing" {
				t.Fatalf("missing token probe must not pollute audit_events: %+v", ev)
			}
		case ActionAuthForbidden:
			if ev.UserID != memberUser.ID || ev.Username != "secmember" || ev.TokenID != memberTok.ID || ev.TokenName != "member-cli-token" || ev.ClientIP != memberIP || ev.Status != "forbidden" {
				t.Fatalf("forbidden audit missing actor context: %+v", ev)
			}
			forbiddenRoutes[ev.CommandSummary] = true
		case ActionAgentConnectRejected:
			if ev.ClientIP != attackerIP || ev.Status != "blocked" || ev.Cluster != "prod-a" || ev.Instance != "node-1" {
				t.Fatalf("connect rejected unexpected metadata: %+v", ev)
			}
			if ev.Error == "agent_enrollment_auth_failed" {
				sawAgentReject = true
			}
			if ev.Error == "edge_enrollment_auth_failed" {
				sawEdgeReject = true
			}
		}
	}

	if !sawRevokedReplay {
		t.Fatalf("expected auth:token_rejected event for revoked token replay")
	}
	if bogusRejectCount != securityAuditBurst {
		t.Fatalf("expected bogus token rejections bounded at %d, got %d", securityAuditBurst, bogusRejectCount)
	}
	if len(forbiddenRoutes) != 3 {
		t.Fatalf("expected 3 distinct auth:forbidden events, got %d: %+v", len(forbiddenRoutes), forbiddenRoutes)
	}
	if !sawAgentReject || !sawEdgeReject {
		t.Fatalf("expected both agent and edge connect_rejected events (agent=%v edge=%v)", sawAgentReject, sawEdgeReject)
	}
}

func TestSkillMCPAndMonitorMutationsFailClosedWhenAuditUnavailable(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "auditfailadmin", Password: "Synthetic-FailClosed!1"})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	tok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: admin.ID, Name: "admin-tok"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Simulate audit persistence outage by dropping audit_events after authentication setup.
	if _, err := store.db.Exec(`DROP TABLE audit_events`); err != nil {
		t.Fatalf("drop audit_events: %v", err)
	}

	cases := []struct {
		name string
		path string
		body map[string]any
	}{
		{
			name: "skill upsert",
			path: "/v1/skills",
			body: map[string]any{"action": "upsert", "slug": "custom-audit-test", "skill_md": "# test"},
		},
		{
			name: "skill set_targets",
			path: "/v1/skills",
			body: map[string]any{"action": "set_targets", "slug": "host-security", "target_mode": "all"},
		},
		{
			name: "mcp upsert",
			path: "/v1/mcp-servers",
			body: map[string]any{"action": "upsert", "slug": "custom-mcp-test", "name": "test", "transport": "http", "url": "https://example.com/mcp"},
		},
		{
			name: "monitor schedule create",
			path: "/v1/monitor/schedules",
			body: map[string]any{"action": "create", "name": "test-sched", "interval_seconds": 3600, "scope_mode": "all_online"},
		},
	}

	for _, tc := range cases {
		raw, _ := json.Marshal(tc.body)
		req, err := http.NewRequest(http.MethodPost, ts.URL+tc.path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok.Plaintext)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d body=%s, want 503 audit_unavailable", tc.name, resp.StatusCode, bodyBytes)
		}
		if !strings.Contains(string(bodyBytes), "audit_unavailable") {
			t.Fatalf("%s: body = %s, want audit_unavailable", tc.name, bodyBytes)
		}
	}
}

func TestAuditDocStoreSurvivesOversizedLineAndCaseInsensitiveUsername(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "file")
	rootDir := t.TempDir()
	store, err := OpenGatewayStore(filepath.Join(rootDir, "gateway.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	recordsDir := filepath.Join(store.AuditDocDir(), "records")
	dayFile := filepath.Join(recordsDir, "2026-12-02.jsonl")

	rec1, _ := json.Marshal(auditDocRecord{
		ID: 101, UserID: "usr_a", Username: "AliceAdmin", Action: "exec", Status: "success",
		ClientIP: "198.51.100.1", StartedAtMs: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).UnixMilli(),
		StartedAt: "2026-12-02T10:00:00Z",
	})
	oversized := `{"id":102,"user_id":"usr_a","username":"AliceAdmin","action":"exec","status":"success","tail":"` + strings.Repeat("X", auditDocMaxScanBytes+128) + `"}`
	rec3, _ := json.Marshal(auditDocRecord{
		ID: 103, UserID: "usr_a", Username: "AliceAdmin", Action: "exec", Status: "success",
		ClientIP: "198.51.100.1", StartedAtMs: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC).UnixMilli(),
		StartedAt: "2026-12-02T12:00:00Z",
	})
	content := string(rec1) + "\n" + oversized + "\n" + string(rec3) + "\n"
	if err := os.WriteFile(dayFile, []byte(content), 0600); err != nil {
		t.Fatalf("write jsonl: %v", err)
	}

	// Query with lowercase username against mixed-case record across an oversized line.
	events, err := store.ListAuditFiltered(AuditFilter{Username: "aliceadmin", Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditFiltered: %v", err)
	}
	if len(events) != 2 || events[0].ID != 103 || events[1].ID != 101 {
		t.Fatalf("expected events [103, 101] surviving oversized line, got %+v", events)
	}
}
