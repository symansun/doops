package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "modernc.org/sqlite"
)

func TestAuthLoginAuditSuccessFailureDisabledRateLimitAndRedaction(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "file")
	rootDir := t.TempDir()
	dbPath := filepath.Join(rootDir, "gateway.db")
	store, err := OpenGatewayStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	secret := []byte("synthetic-console-forward-secret-audit-1")
	hub := NewGatewayHub(store, GatewayHubOptions{
		LoginFailureLimit:    2,
		LoginFailureWindow:   time.Minute,
		ConsoleForwardSecret: secret,
	})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	const (
		activePassword   = "Synthetic-Active-Pass!9876"
		wrongPassword    = "Synthetic-Wrong-Pass!5432"
		disabledPassword = "Synthetic-Disabled-Pass!1234"
		signedBrowserIP  = "198.51.100.77"
		cleanBrowserIP   = "203.0.113.88"
		rawUA            = "DoOps-Console/1.0\tTabStrip"
		cleanUA          = "DoOps-Console/1.0TabStrip"
	)

	alice, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: activePassword})
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	if err := store.SetUserAdmin(alice.ID, true); err != nil {
		t.Fatalf("set alice admin: %v", err)
	}
	bob, err := store.CreateUserWithPassword(CreateUserRequest{Name: "bob", Password: disabledPassword})
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	if err := store.SetUserDisabled(bob.ID, true); err != nil {
		t.Fatalf("disable bob: %v", err)
	}

	doLogin := func(username, password, name, browserIP, ua string) (*http.Response, []byte) {
		t.Helper()
		payload := map[string]string{"username": username, "password": password}
		if name != "" {
			payload["name"] = name
		}
		raw, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/auth/login", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", ua)
		req.Header.Set("X-Real-IP", "127.0.0.1")
		if browserIP != "" {
			ip, sig := signConsoleForward(secret, time.Now().Unix(), browserIP)
			req.Header.Set(consoleClientIPHeader, ip)
			req.Header.Set(consoleClientIPSigHeader, sig)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, body
	}

	// 1. Disabled user login: HTTP stays generic 401 while audit distinguishes user_disabled.
	resp, body := doLogin("bob", disabledPassword, "", signedBrowserIP, rawUA)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "gateway_login_invalid_credentials") {
		t.Fatalf("disabled login = %d %s", resp.StatusCode, body)
	}

	// 2. Wrong password x2 triggers rate limit on 3rd attempt.
	for i := 0; i < 2; i++ {
		resp, body = doLogin("alice", wrongPassword, "", signedBrowserIP, rawUA)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "gateway_login_invalid_credentials") {
			t.Fatalf("wrong password attempt %d = %d %s", i, resp.StatusCode, body)
		}
	}
	resp, body = doLogin("alice", activePassword, "", signedBrowserIP, rawUA)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "gateway_login_rate_limited") {
		t.Fatalf("rate-limited login = %d %s", resp.StatusCode, body)
	}

	// 3. Successful login from clean IP.
	resp, body = doLogin("alice", activePassword, "forensics-console", cleanBrowserIP, "DoOps-Web/2.0")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid login = %d %s", resp.StatusCode, body)
	}
	var loginResp gatewayLoginResponse
	if err := json.Unmarshal(body, &loginResp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if loginResp.Token == "" || loginResp.TokenID == "" {
		t.Fatalf("missing token/token_id in login response: %+v", loginResp)
	}

	events, err := store.ListAuditFiltered(AuditFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListAuditFiltered: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("expected 5 login audit events, got %d: %+v", len(events), events)
	}

	var sawSuccess, sawWrong, sawDisabled, sawRateLimited bool
	for _, ev := range events {
		// Never leak passwords or plaintext token in any field.
		joined := strings.Join([]string{ev.Username, ev.TokenName, ev.CommandSummary, ev.Error, ev.Tail, ev.UserAgent}, " ")
		for _, secretCanary := range []string{activePassword, wrongPassword, disabledPassword, loginResp.Token} {
			if strings.Contains(joined, secretCanary) {
				t.Fatalf("secret canary leaked in audit event %d: %+v", ev.ID, ev)
			}
		}
		switch {
		case ev.Action == ActionAuthLogin && ev.Status == "success":
			sawSuccess = true
			if ev.UserID != alice.ID || ev.Username != "alice" || ev.TokenID != loginResp.TokenID || ev.TokenName != "forensics-console" {
				t.Fatalf("unexpected success login audit subject: %+v", ev)
			}
			if ev.ClientIP != cleanBrowserIP || ev.UserAgent != "DoOps-Web/2.0" {
				t.Fatalf("unexpected success login audit client metadata: ip=%q ua=%q", ev.ClientIP, ev.UserAgent)
			}
		case ev.Action == ActionAuthLoginFailed && ev.Error == "gateway_login_user_disabled":
			sawDisabled = true
			if ev.UserID != bob.ID || ev.Username != "bob" || ev.Status != "blocked" || ev.ClientIP != signedBrowserIP || ev.UserAgent != cleanUA {
				t.Fatalf("unexpected disabled login audit event: %+v", ev)
			}
		case ev.Action == ActionAuthLoginFailed && ev.Error == "gateway_login_invalid_credentials":
			sawWrong = true
			if ev.UserID != alice.ID || ev.Username != "alice" || ev.Status != "error" || ev.ClientIP != signedBrowserIP || ev.UserAgent != cleanUA {
				t.Fatalf("unexpected wrong-password login audit event: %+v", ev)
			}
		case ev.Action == ActionAuthLoginRateLimited:
			sawRateLimited = true
			if ev.Username != "alice" || ev.Status != "blocked" || ev.Error != "gateway_login_rate_limited" || ev.ClientIP != signedBrowserIP {
				t.Fatalf("unexpected rate-limited login audit event: %+v", ev)
			}
		}
	}
	if !sawSuccess || !sawWrong || !sawDisabled || !sawRateLimited {
		t.Fatalf("missing expected login audit categories: success=%v wrong=%v disabled=%v limited=%v",
			sawSuccess, sawWrong, sawDisabled, sawRateLimited)
	}

	// Verify File-First JSONL audit documents also never contain passwords or token plaintext.
	recordsDir := filepath.Join(rootDir, "audit", "records")
	entries, err := os.ReadDir(recordsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected File-First audit record files in %s, err=%v", recordsDir, err)
	}
	for _, entry := range entries {
		rawFile, err := os.ReadFile(filepath.Join(recordsDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		text := string(rawFile)
		for _, secretCanary := range []string{activePassword, wrongPassword, disabledPassword, loginResp.Token} {
			if strings.Contains(text, secretCanary) {
				t.Fatalf("secret canary leaked in audit file %s", entry.Name())
			}
		}
		if !strings.Contains(text, `"action":"auth:login"`) || !strings.Contains(text, `"client_ip":"`+cleanBrowserIP+`"`) {
			t.Fatalf("expected auth:login with client_ip in %s, got:\n%s", entry.Name(), text)
		}
	}

	// 4. Fail-closed: if audit_events INSERT fails, login returns 503 and revokes the issued token.
	if _, err := store.db.Exec(`CREATE TRIGGER deny_audit_insert BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit_disk_full'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	resp, body = doLogin("alice", activePassword, "fail-closed-token", cleanBrowserIP, "DoOps-Web/2.0")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "audit_unavailable") {
		t.Fatalf("fail-closed login = %d %s", resp.StatusCode, body)
	}
	tokens, err := store.ListTokens(TokenKindUser)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	for _, tok := range tokens {
		if tok.Name == "fail-closed-token" && !tok.Revoked {
			t.Fatalf("expected fail-closed-token to be revoked when login audit failed: %+v", tok)
		}
	}
}

func TestRequestClientIPAntiSpoofingAndSanitization(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	secret := []byte("synthetic-console-secret-anti-spoof")

	// Direct public peer: forged X-Real-IP, X-Forwarded-For, and unsigned/invalid X-DoOps-Client-IP must be ignored.
	publicReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login", nil)
	publicReq.RemoteAddr = "198.51.100.55:44444"
	publicReq.Header.Set("X-Real-IP", "1.2.3.4")
	publicReq.Header.Set("X-Forwarded-For", "5.6.7.8")
	publicReq.Header.Set(consoleClientIPHeader, "9.9.9.9")
	publicReq.Header.Set(consoleClientIPSigHeader, "t=1700000000,v1=deadbeef")
	if got := requestClientIP(publicReq, secret, now); got != "198.51.100.55" {
		t.Fatalf("public peer IP = %q, want 198.51.100.55", got)
	}

	// Loopback Nginx reverse proxy: trusts X-Real-IP.
	proxyReq := httptest.NewRequest(http.MethodGet, "/v1/audit", nil)
	proxyReq.RemoteAddr = "127.0.0.1:50000"
	proxyReq.Header.Set("X-Real-IP", "203.0.113.42")
	if got := requestClientIP(proxyReq, secret, now); got != "203.0.113.42" {
		t.Fatalf("loopback proxy IP = %q, want 203.0.113.42", got)
	}

	// Loopback Web Console with valid HMAC signature: signed browser IP overrides proxy peer.
	consoleReq := httptest.NewRequest(http.MethodPost, "/v1/rpc", nil)
	consoleReq.RemoteAddr = "127.0.0.1:50001"
	consoleReq.Header.Set("X-Real-IP", "127.0.0.1")
	ip, sig := signConsoleForward(secret, now.Unix(), "203.0.113.88")
	consoleReq.Header.Set(consoleClientIPHeader, ip)
	consoleReq.Header.Set(consoleClientIPSigHeader, sig)
	if got := requestClientIP(consoleReq, secret, now); got != "203.0.113.88" {
		t.Fatalf("signed console IP = %q, want 203.0.113.88", got)
	}

	// User-Agent sanitization strips control characters and bounds UTF-8 length <= 256 bytes.
	oversized := "  Mozilla/5.0\x00\r\n\t" + strings.Repeat("你", 120) + "  "
	cleaned := sanitizeAuditUserAgent(oversized)
	if len(cleaned) > 256 {
		t.Fatalf("sanitized UA exceeds 256 bytes: %d", len(cleaned))
	}
	if strings.ContainsAny(cleaned, "\x00\r\n\t") {
		t.Fatalf("sanitized UA retained control characters: %q", cleaned)
	}
	if !strings.HasPrefix(cleaned, "Mozilla/5.0") {
		t.Fatalf("sanitized UA lost prefix: %q", cleaned)
	}
}

func TestAuditContextPropagationAcrossOperationsAndTokenLastUsed(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	secret := []byte("synthetic-console-secret-ops")
	hub := NewGatewayHub(store, GatewayHubOptions{
		ConsoleForwardSecret: secret,
		TargetReconnectGrace: 50 * time.Millisecond,
	})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "secadmin", Password: "Synthetic-Admin-Pass!99"})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	adminTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: adminUser.ID, Name: "admin-cli-tok"})
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}
	opsUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "opsuser", Password: "Synthetic-Ops-Pass!99"})
	if err != nil {
		t.Fatalf("create opsuser: %v", err)
	}
	opsTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: opsUser.ID, Name: "ops-web-tok"})
	if err != nil {
		t.Fatalf("create ops token: %v", err)
	}
	if err := store.GrantUser(opsUser.ID, ScopeGrant{Cluster: "prod", Instance: "node-1"}); err != nil {
		t.Fatalf("grant user: %v", err)
	}

	// Connect a mock Agent for prod/node-1 that answers doops_shell immediately.
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")
	agentConn, _, err := websocket.DefaultDialer.Dial(wsBase+"/v1/agent/connect?cluster=prod&instance=node-1", nil)
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	t.Cleanup(func() { _ = agentConn.Close() })
	go func() {
		for {
			_, raw, err := agentConn.ReadMessage()
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			method, _ := msg["method"].(string)
			switch method {
			case "initialize":
				_ = agentConn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg["id"],
					"result": map[string]any{
						"protocolVersion": "2024-11-05",
						"serverInfo":      map[string]any{"name": "mock-agent", "version": "test"},
						"capabilities":    map[string]any{},
					},
				})
			case "tools/call":
				_ = agentConn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg["id"],
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "ok-from-agent\n"}},
					},
				})
			case "git/http":
				_ = agentConn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "git/response",
					"params":  map[string]any{"id": msg["id"], "status": 200, "headers": map[string][]string{"Content-Type": {"text/plain"}}},
				})
				_ = agentConn.WriteJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg["id"],
					"result":  map[string]any{"ok": true},
				})
			}
		}
	}()
	// Wait for agent registration.
	deadline := time.Now().Add(2 * time.Second)
	for hub.registry.Get("prod", "node-1") == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hub.registry.Get("prod", "node-1") == nil {
		t.Fatal("mock agent did not register")
	}

	// 1. Web Console signed IP + UA over /v1/rpc executing doops_shell.
	rpcHeaders := http.Header{}
	rpcHeaders.Set("Authorization", "Bearer "+opsTok.Plaintext)
	rpcHeaders.Set("User-Agent", "Mozilla/5.0 DoOps-Console")
	signedIP, signedSig := signConsoleForward(secret, time.Now().Unix(), "203.0.113.10")
	rpcHeaders.Set(consoleClientIPHeader, signedIP)
	rpcHeaders.Set(consoleClientIPSigHeader, signedSig)
	clientConn, _, err := websocket.DefaultDialer.Dial(wsBase+"/v1/rpc?cluster=prod&instance=node-1", rpcHeaders)
	if err != nil {
		t.Fatalf("dial client rpc: %v", err)
	}
	defer clientConn.Close()
	if err := clientConn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := clientConn.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	if err := clientConn.WriteJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "doops_shell",
			"arguments": map[string]any{"session_id": "sess-rpc-1", "command": "uname -a"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := clientConn.ReadMessage(); err != nil {
		t.Fatal(err)
	}

	// 2. Admin mutation via /v1/admin/tokens with X-Real-IP + CLI UA.
	adminReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/admin/tokens", strings.NewReader(`{"user":"opsuser","name":"issued-by-admin"}`))
	adminReq.Header.Set("Authorization", "Bearer "+adminTok.Plaintext)
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("X-Real-IP", "203.0.113.20")
	adminReq.Header.Set("User-Agent", "doops-cli/0.3.98")
	adminResp, err := http.DefaultClient.Do(adminReq)
	if err != nil {
		t.Fatal(err)
	}
	adminResp.Body.Close()
	if adminResp.StatusCode != http.StatusOK {
		t.Fatalf("admin token create = %d", adminResp.StatusCode)
	}

	// 3. Git HTTP with BasicAuth (password = token) and X-Real-IP + git UA.
	gitReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/git/prod/node-1/repo1.git/info/refs?service=git-upload-pack", nil)
	gitReq.SetBasicAuth("doops", opsTok.Plaintext)
	gitReq.Header.Set("X-Real-IP", "203.0.113.30")
	gitReq.Header.Set("User-Agent", "git/2.47.0")
	gitResp, err := http.DefaultClient.Do(gitReq)
	if err != nil {
		t.Fatal(err)
	}
	gitResp.Body.Close()
	if gitResp.StatusCode != http.StatusOK {
		t.Fatalf("git http = %d", gitResp.StatusCode)
	}

	// 4. Account self-service mutation (wrong current password) records audit with IP/UA.
	acctReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/account/password",
		strings.NewReader(`{"current_password":"Wrong-Current!99","new_password":"New-Synthetic-Pass!99"}`))
	acctReq.Header.Set("Authorization", "Bearer "+opsTok.Plaintext)
	acctReq.Header.Set("Content-Type", "application/json")
	acctReq.Header.Set("X-Real-IP", "203.0.113.40")
	acctReq.Header.Set("User-Agent", "DoOps-Account-Test/1.0")
	acctResp, err := http.DefaultClient.Do(acctReq)
	if err != nil {
		t.Fatal(err)
	}
	acctResp.Body.Close()
	if acctResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("account password mismatch = %d", acctResp.StatusCode)
	}

	events, err := store.ListAuditFiltered(AuditFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListAuditFiltered: %v", err)
	}
	var sawExec, sawAdmin, sawPull, sawAccount bool
	for _, ev := range events {
		switch ev.Action {
		case ActionExec:
			sawExec = true
			if ev.Username != "opsuser" || ev.TokenID != opsTok.ID || ev.TokenName != "ops-web-tok" ||
				ev.ClientIP != "203.0.113.10" || ev.UserAgent != "Mozilla/5.0 DoOps-Console" {
				t.Fatalf("exec audit missing context: %+v", ev)
			}
		case ActionAdmin:
			sawAdmin = true
			if ev.Username != "secadmin" || ev.TokenID != adminTok.ID || ev.TokenName != "admin-cli-tok" ||
				ev.ClientIP != "203.0.113.20" || ev.UserAgent != "doops-cli/0.3.98" {
				t.Fatalf("admin audit missing context: %+v", ev)
			}
		case ActionPull:
			sawPull = true
			if ev.Username != "opsuser" || ev.TokenID != opsTok.ID || ev.TokenName != "ops-web-tok" ||
				ev.ClientIP != "203.0.113.30" || ev.UserAgent != "git/2.47.0" {
				t.Fatalf("git pull audit missing context: %+v", ev)
			}
		case ActionAccount:
			sawAccount = true
			if ev.Username != "opsuser" || ev.TokenID != opsTok.ID || ev.TokenName != "ops-web-tok" ||
				ev.ClientIP != "203.0.113.40" || ev.UserAgent != "DoOps-Account-Test/1.0" {
				t.Fatalf("account audit missing context: %+v", ev)
			}
		}
	}
	if !sawExec || !sawAdmin || !sawPull || !sawAccount {
		t.Fatalf("missing audited operations: exec=%v admin=%v pull=%v account=%v", sawExec, sawAdmin, sawPull, sawAccount)
	}

	// 5. GET /v1/admin/tokens returns last_used_at and last_used_ip; throttling skips same-IP updates within interval and flushes on IP change.
	listReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/admin/tokens", nil)
	listReq.Header.Set("Authorization", "Bearer "+adminTok.Plaintext)
	listReq.Header.Set("X-Real-IP", "203.0.113.20")
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	var tokenList struct {
		Tokens []TokenInfo `json:"tokens"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&tokenList); err != nil {
		t.Fatal(err)
	}
	listResp.Body.Close()

	byID := make(map[string]TokenInfo, len(tokenList.Tokens))
	for _, item := range tokenList.Tokens {
		byID[item.ID] = item
	}
	if got := byID[opsTok.ID]; got.LastUsedAt == nil || got.LastUsedIP != "203.0.113.40" {
		t.Fatalf("ops token last_used mismatch: %+v", got)
	}
	if got := byID[adminTok.ID]; got.LastUsedAt == nil || got.LastUsedIP != "203.0.113.20" {
		t.Fatalf("admin token last_used mismatch: %+v", got)
	}

	// Verify throttle behavior directly: same IP within 60s does not overwrite last_used_at; changed IP updates immediately.
	base := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	store.TouchTokenUsage(opsTok.ID, "198.51.100.1", base)
	store.TouchTokenUsage(opsTok.ID, "198.51.100.1", base.Add(10*time.Second))
	var dbLastAt, dbLastIP string
	if err := store.db.QueryRow(`SELECT last_used_at, last_used_ip FROM tokens WHERE id = ?`, opsTok.ID).Scan(&dbLastAt, &dbLastIP); err != nil {
		t.Fatal(err)
	}
	if dbLastAt != formatTime(base) || dbLastIP != "198.51.100.1" {
		t.Fatalf("expected throttled same-IP timestamp %s, got at=%s ip=%s", formatTime(base), dbLastAt, dbLastIP)
	}
	store.TouchTokenUsage(opsTok.ID, "198.51.100.2", base.Add(10*time.Second))
	if err := store.db.QueryRow(`SELECT last_used_at, last_used_ip FROM tokens WHERE id = ?`, opsTok.ID).Scan(&dbLastAt, &dbLastIP); err != nil {
		t.Fatal(err)
	}
	if dbLastAt != formatTime(base.Add(10*time.Second)) || dbLastIP != "198.51.100.2" {
		t.Fatalf("expected immediate flush on IP change, got at=%s ip=%s", dbLastAt, dbLastIP)
	}
}

func TestAuditQueryFiltersDBAndFileFirstAndIsolation(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "file")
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

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "admin", Password: "Synthetic-Admin-Pass!1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatal(err)
	}
	adminTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: admin.ID, Name: "admin-tok"})
	if err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Synthetic-Alice-Pass!1"})
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: alice.ID, Name: "alice-tok"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUserWithPassword(CreateUserRequest{Name: "bob", Password: "Synthetic-Bob-Pass!1"})
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: bob.ID, Name: "bob-tok"})
	if err != nil {
		t.Fatal(err)
	}

	past := time.Now().UTC().Add(-48 * time.Hour)
	idAlice, err := store.StartAudit(AuditEvent{
		UserID: alice.ID, Username: "alice", TokenID: aliceTok.ID, TokenName: "alice-tok",
		ClientIP: "198.51.100.11", UserAgent: "alice-cli/1", Action: ActionExec,
		Cluster: "c1", Instance: "i1", Session: "s1", CommandSummary: "ls /tmp", StartedAt: past,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(idAlice, AuditFinish{Status: "success", EndedAt: past.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	idBob, err := store.StartAudit(AuditEvent{
		UserID: bob.ID, Username: "bob", TokenID: bobTok.ID, TokenName: "bob-tok",
		ClientIP: "198.51.100.22", UserAgent: "bob-cli/1", Action: ActionAuthLogin,
		Session: "auth-login", CommandSummary: "auth:login", StartedAt: past.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(idBob, AuditFinish{Status: "success", EndedAt: past.Add(time.Minute + time.Second)}); err != nil {
		t.Fatal(err)
	}

	queryAudit := func(token, qs string) (int, auditResponse) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/audit?"+qs, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out auditResponse
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				t.Fatalf("decode audit: %v", err)
			}
		}
		return resp.StatusCode, out
	}

	verifyFilters := func(phase string) {
		t.Helper()
		code, res := queryAudit(adminTok.Plaintext, "view=global&client_ip=198.51.100.22")
		if code != http.StatusOK || len(res.Events) != 1 || res.Events[0].ID != idBob || res.Events[0].Username != "bob" || res.Events[0].TokenName != "bob-tok" {
			t.Fatalf("%s client_ip filter = %d %+v", phase, code, res.Events)
		}
		code, res = queryAudit(adminTok.Plaintext, "view=global&username=alice")
		if code != http.StatusOK || len(res.Events) != 1 || res.Events[0].ID != idAlice || res.Events[0].ClientIP != "198.51.100.11" {
			t.Fatalf("%s username filter = %d %+v", phase, code, res.Events)
		}
		code, res = queryAudit(adminTok.Plaintext, "view=global&token_id="+bobTok.ID)
		if code != http.StatusOK || len(res.Events) != 1 || res.Events[0].ID != idBob {
			t.Fatalf("%s token_id filter = %d %+v", phase, code, res.Events)
		}
		// Non-admin isolation: alice cannot query username=bob (403) and cannot see bob's IP.
		if code, _ = queryAudit(aliceTok.Plaintext, "username=bob"); code != http.StatusForbidden {
			t.Fatalf("%s non-admin foreign username = %d, want 403", phase, code)
		}
		code, res = queryAudit(aliceTok.Plaintext, "client_ip=198.51.100.22")
		if code != http.StatusOK || len(res.Events) != 0 {
			t.Fatalf("%s non-admin foreign client_ip leaked events: %d %+v", phase, code, res.Events)
		}
		// Invalid control character filter returns 400.
		if code, _ = queryAudit(adminTok.Plaintext, "view=global&client_ip=198.51.100.1%0a"); code != http.StatusBadRequest {
			t.Fatalf("%s control char client_ip = %d, want 400", phase, code)
		}
	}

	verifyFilters("db-hot")

	// Purge rows from DB so queries must be served from File-First JSONL records.
	deleted, err := store.DeleteAuditBefore(time.Now().UTC().Add(-24 * time.Hour))
	if err != nil || deleted != 2 {
		t.Fatalf("DeleteAuditBefore = %d, err=%v", deleted, err)
	}
	verifyFilters("file-first-fallback")
}

func TestLegacySQLiteAuditAndTokenSchemaMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-gateway.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	legacyDDL := `
	CREATE TABLE users (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL DEFAULT '',
		disabled INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL
	);
	CREATE TABLE tokens (
		id TEXT PRIMARY KEY,
		kind TEXT NOT NULL,
		user_id TEXT,
		name TEXT NOT NULL,
		prefix TEXT NOT NULL,
		hash TEXT NOT NULL,
		cluster TEXT NOT NULL DEFAULT '',
		instance TEXT NOT NULL DEFAULT '',
		expires_at TEXT NOT NULL DEFAULT '',
		revoked_at TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		issued_via TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE audit_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id TEXT NOT NULL DEFAULT '',
		token_id TEXT NOT NULL DEFAULT '',
		cluster TEXT NOT NULL DEFAULT '',
		instance TEXT NOT NULL DEFAULT '',
		credential_id TEXT NOT NULL DEFAULT '',
		credential_version_id TEXT NOT NULL DEFAULT '',
		credential_grant_id TEXT NOT NULL DEFAULT '',
		scope_json TEXT NOT NULL DEFAULT '',
		resource_version TEXT NOT NULL DEFAULT '',
		digest TEXT NOT NULL DEFAULT '',
		correlation_id TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL DEFAULT '',
		session TEXT NOT NULL DEFAULT '',
		command_summary TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		tail TEXT NOT NULL DEFAULT '',
		bytes_in INTEGER NOT NULL DEFAULT 0,
		bytes_out INTEGER NOT NULL DEFAULT 0,
		model TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		total_tokens INTEGER NOT NULL DEFAULT 0,
		started_at_ms INTEGER NOT NULL DEFAULT 0,
		started_at TEXT NOT NULL,
		ended_at TEXT NOT NULL DEFAULT ''
	);
	INSERT INTO users (id, name, password_hash, disabled, created_at)
	VALUES ('usr_legacy1', 'legacy-admin', '', 0, '2026-10-01T00:00:00Z');
	INSERT INTO tokens (id, kind, user_id, name, prefix, hash, created_at)
	VALUES ('tok_legacy1', 'user', 'usr_legacy1', 'legacy-tok', 'dgw_user', 'hash', '2026-10-01T00:00:00Z');
	INSERT INTO audit_events (user_id, token_id, action, status, command_summary, started_at_ms, started_at)
	VALUES ('usr_legacy1', 'tok_legacy1', 'exec', 'success', 'uptime', 1759276800000, '2026-10-01T00:00:00Z');
	`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		rawDB.Close()
		t.Fatalf("seed legacy sqlite: %v", err)
	}
	rawDB.Close()

	store, err := OpenGatewayStore(dbPath)
	if err != nil {
		t.Fatalf("OpenGatewayStore on legacy DB: %v", err)
	}
	defer store.Close()

	events, err := store.ListAudit(10)
	if err != nil || len(events) != 1 || events[0].CommandSummary != "uptime" {
		t.Fatalf("legacy audit read mismatch: events=%+v err=%v", events, err)
	}
	tokens, err := store.ListTokens(TokenKindUser)
	if err != nil || len(tokens) != 1 || tokens[0].ID != "tok_legacy1" || tokens[0].LastUsedAt != nil {
		t.Fatalf("legacy token read mismatch: tokens=%+v err=%v", tokens, err)
	}

	// Write a new event and touch token usage on the upgraded store.
	now := time.Now().UTC()
	store.TouchTokenUsage("tok_legacy1", "203.0.113.99", now)
	newID, err := store.StartAudit(AuditEvent{
		UserID: "usr_legacy1", Username: "legacy-admin", TokenID: "tok_legacy1", TokenName: "legacy-tok",
		ClientIP: "203.0.113.99", UserAgent: "doops-cli/upgraded", Action: ActionAuthLogin, StartedAt: now,
	})
	if err != nil || newID <= 0 {
		t.Fatalf("StartAudit after migration: id=%d err=%v", newID, err)
	}
	events, err = store.ListAuditFiltered(AuditFilter{ClientIP: "203.0.113.99", Limit: 10})
	if err != nil || len(events) != 1 || events[0].Username != "legacy-admin" {
		t.Fatalf("post-migration filtered audit = %+v err=%v", events, err)
	}
	tokens, err = store.ListTokens(TokenKindUser)
	if err != nil || len(tokens) != 1 || tokens[0].LastUsedIP != "203.0.113.99" || tokens[0].LastUsedAt == nil {
		t.Fatalf("post-migration token usage = %+v err=%v", tokens, err)
	}
}

func TestAuditExportPreservesForensicsColumnsAndFileBackfill(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "file")
	rootDir := t.TempDir()
	dbPath := filepath.Join(rootDir, "gateway.db")
	store, err := OpenGatewayStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	old := time.Now().UTC().Add(-72 * time.Hour)
	// Insert a completed row directly (simulating a pre-file-mode row that needs backfill during export).
	if _, err := store.db.Exec(`INSERT INTO audit_events
		(user_id, username, token_id, token_name, client_ip, user_agent, action, session, command_summary, status, started_at_ms, started_at, ended_at)
		VALUES ('usr_exp1', 'exporter', 'tok_exp1', 'export-key', '198.51.100.77', 'doops-cli/export', 'auth:login', 'auth-login', 'auth:login', 'success', ?, ?, ?)`,
		old.UnixMilli(), formatTime(old), formatTime(old.Add(time.Second))); err != nil {
		store.Close()
		t.Fatal(err)
	}
	store.Close()

	exportDir := filepath.Join(rootDir, "exports")
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	exitCode, err := RunGatewayAuditExport(context.Background(), GatewayAuditExportOptions{
		DBPath:    dbPath,
		OutputDir: exportDir,
		Before:    &cutoff,
		Purge:     true,
	}, io.Discard)
	if err != nil || exitCode != GatewayMySQLCopyExitOK {
		t.Fatalf("RunGatewayAuditExport: code=%d err=%v", exitCode, err)
	}

	// Verify exported .jsonl.gz contains all 4 forensics fields.
	matches, err := filepath.Glob(filepath.Join(exportDir, "audit-export-*", "audit-events-*.jsonl.gz"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 archive, got %v err=%v", matches, err)
	}
	f, err := os.Open(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	rawArchive, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	var exported map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(rawArchive), &exported); err != nil {
		t.Fatalf("unmarshal exported line: %v (%s)", err, rawArchive)
	}
	for k, want := range map[string]string{
		"username":   "exporter",
		"token_name": "export-key",
		"client_ip":  "198.51.100.77",
		"user_agent": "doops-cli/export",
		"action":     "auth:login",
	} {
		if fmt.Sprint(exported[k]) != want {
			t.Fatalf("exported[%q] = %v, want %q", k, exported[k], want)
		}
	}

	// Verify purged row was backfilled into File-First JSONL and remains filterable by client_ip.
	reopened, err := OpenGatewayStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	events, err := reopened.ListAuditFiltered(AuditFilter{ClientIP: "198.51.100.77", Limit: 10})
	if err != nil || len(events) != 1 || events[0].Username != "exporter" || events[0].TokenName != "export-key" || events[0].UserAgent != "doops-cli/export" {
		t.Fatalf("backfilled File-First audit mismatch: %+v err=%v", events, err)
	}
}
