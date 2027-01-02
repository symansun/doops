package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func setupTerminalAIFixture(t *testing.T) (*testMongoStore, *GatewayHub, *http.ServeMux, string, string) {
	t.Helper()
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "test-terminal-ai-master-key-32-bytes!!")
	store := openTestGatewayStore(t)
	t.Cleanup(func() { _ = store.Close() })

	admin, err := store.CreateUser("admin")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	alice, err := store.CreateUser("alice")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	other, err := store.CreateUser("bob")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	if err := store.GrantUser(alice.ID, ScopeGrant{Cluster: "prod", Instance: "node-1"}); err != nil {
		t.Fatalf("grant alice: %v", err)
	}
	aliceTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: alice.ID, Name: "alice-tok"})
	if err != nil {
		t.Fatalf("create alice token: %v", err)
	}
	bobTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: other.ID, Name: "bob-tok"})
	if err != nil {
		t.Fatalf("create bob token: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	return store, hub, mux, aliceTok.Plaintext, bobTok.Plaintext
}

func bindActiveModelProvider(t *testing.T, store *testMongoStore, name, cluster, instance, payloadJSON string) {
	t.Helper()
	users, err := store.ListUsers()
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v", err)
	}
	actor := ""
	for _, u := range users {
		if u.Name == "admin" {
			actor = u.ID
			break
		}
	}
	if actor == "" {
		t.Fatalf("admin user not found")
	}
	res, err := store.CreateCredential(CredentialCreateRequest{
		Name:      name,
		Scope:     CredentialScopePlatform,
		OwnerID:   actor,
		Type:      agentserver.CredentialTypeModelProvider,
		CreatedBy: actor,
	})
	if err != nil {
		t.Fatalf("create modelProvider credential: %v", err)
	}
	ver, err := store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      json.RawMessage(payloadJSON),
		CreatedBy:    actor,
	})
	if err != nil {
		t.Fatalf("put credential version: %v", err)
	}
	grant, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: res.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   cluster,
			Instance:  instance,
			Namespace: "default",
			Use:       agentserver.CredentialUseModelProvider,
		},
		CreatedBy: actor,
	})
	if err != nil {
		t.Fatalf("grant credential: %v", err)
	}
	if err := store.RecordCredentialVerification(CredentialVerification{
		CredentialID: res.ID,
		VersionID:    ver.ID,
		GrantID:      grant.ID,
		Use:          agentserver.CredentialUseModelProvider,
		Status:       "verified",
		Evidence:     agentserver.CredentialMaterialization{Status: "verified"},
	}); err != nil {
		t.Fatalf("record verification: %v", err)
	}
	if err := store.PromoteCredentialVersion(res.ID, ver.ID, actor); err != nil {
		t.Fatalf("promote credential: %v", err)
	}
}

func postTerminalAI(mux *http.ServeMux, token string, body any) *httptest.ResponseRecorder {
	var raw []byte
	switch v := body.(type) {
	case string:
		raw = []byte(v)
	default:
		raw, _ = json.Marshal(v)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/terminal/ai", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestHandleTerminalAI_OpenAIAndAnthropicSingleShotSuccessAndAudit(t *testing.T) {
	prevAllow := terminalAIAllowLoopbackForTest
	terminalAIAllowLoopbackForTest = true
	t.Cleanup(func() { terminalAIAllowLoopbackForTest = prevAllow })

	const openaiCanary = "sk-synthetic-openai-canary-998877"
	var seenAuth string
	var seenPath string
	openaiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"content":"{\"explanation\":\"查看 CPU 核心数与实时占用。\",\"commands\":[{\"command\":\"$ lscpu\",\"description\":\"查看 CPU 架构与核心数\"},{\"command\":\"top -bn1 | head -n 12\",\"description\":\"查看实时占用\"}]}"}}],
			"usage":{"prompt_tokens":120,"completion_tokens":48,"total_tokens":168}
		}`))
	}))
	defer openaiUpstream.Close()

	store, _, mux, adminTok, bobTok := setupTerminalAIFixture(t)

	// 1. Unauthenticated -> 401
	if rr := postTerminalAI(mux, "", map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s1", "question": "我想查一下系统的cpu",
	}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rr.Code)
	}

	// 2. Unauthorized user (no target grant) -> 403
	if rr := postTerminalAI(mux, bobTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s1", "question": "我想查一下系统的cpu",
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("ungranted user status = %d, want 403", rr.Code)
	}

	// 3. No active modelProvider bound -> 412
	if rr := postTerminalAI(mux, adminTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s1", "question": "我想查一下系统的cpu",
	}); rr.Code != http.StatusPreconditionFailed {
		t.Fatalf("missing modelProvider status = %d, want 412: %s", rr.Code, rr.Body.String())
	}

	// 4. Bind OpenAI-compatible modelProvider (with https placeholder patched via custom transport? No, loopback allowed for test only via direct payload insert)
	// decodeModelProviderPayload requires https:// when validCredentialEndpoint runs, so we use https://model.test and route via terminalAIHTTPTransport.
	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(openaiUpstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	bindActiveModelProvider(t, store, "mp-deepseek", "prod", "node-1",
		`{"model":"deepseek/deepseek-flash","provider":{"deepseek":{"options":{"apiKey":"`+openaiCanary+`","baseURL":"https://api.deepseek.com","kind":"openai"}}}}`)

	rr := postTerminalAI(mux, adminTok, map[string]any{
		"cluster":        "prod",
		"instance":       "node-1",
		"session_id":     "console-s1",
		"question":       "我想查一下系统的cpu",
		"action":         "ask",
		"cwd":            "/workspace",
		"context_prompt": "[终端上下文] cwd=/workspace",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), openaiCanary) {
		t.Fatalf("response leaked modelProvider apiKey canary")
	}
	if seenAuth != "Bearer "+openaiCanary {
		t.Fatalf("upstream Authorization = %q, want Bearer canary", seenAuth)
	}
	if seenPath != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions", seenPath)
	}

	var parsed terminalAIResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !parsed.OK || parsed.Model != "deepseek/deepseek-flash" || parsed.Provider != "deepseek" {
		t.Fatalf("unexpected meta: %+v", parsed)
	}
	if len(parsed.Commands) != 2 || parsed.Commands[0].Command != "lscpu" {
		t.Fatalf("unexpected commands (expected stripped '$ '): %+v", parsed.Commands)
	}
	if parsed.Usage == nil || parsed.Usage.TotalTokens != 168 {
		t.Fatalf("unexpected usage: %+v", parsed.Usage)
	}

	// Verify audit event recorded with model & tokens and zero canary leakage.
	events, err := store.ListAuditFiltered(AuditFilter{Cluster: "prod", Instance: "node-1", Limit: 20})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	found := false
	for _, ev := range events {
		if string(ev.Action) == "terminal:ai" {
			found = true
			if ev.Status != "success" || ev.Model != "deepseek/deepseek-flash" || ev.TotalTokens != 168 {
				t.Fatalf("unexpected audit row: %+v", ev)
			}
			if strings.Contains(ev.CommandSummary+ev.Error+ev.Tail, openaiCanary) {
				t.Fatalf("audit row leaked apiKey canary: %+v", ev)
			}
		}
	}
	if !found {
		t.Fatalf("expected terminal:ai audit event")
	}
}

func TestHandleTerminalAI_AnthropicFallbackAndUpstreamSanitization(t *testing.T) {
	const anthCanary = "sk-ant-synthetic-canary-445566"
	var seenKey string
	var seenPath string
	mode := "ok"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey = r.Header.Get("x-api-key")
		seenPath = r.URL.Path
		switch mode {
		case "redirect":
			http.Redirect(w, r, "https://evil.invalid/steal", http.StatusFound)
			return
		case "auth_error":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid api key: " + anthCanary))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"content":[{"type":"text","text":"可以通过下面命令查看磁盘占用：\n` + "```bash\\ndf -h\\n```" + `"}],
			"usage":{"input_tokens":50,"output_tokens":30}
		}`))
	}))
	defer upstream.Close()

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	store, _, mux, adminTok, _ := setupTerminalAIFixture(t)
	bindActiveModelProvider(t, store, "mp-anth", "prod", "node-1",
		`{"model":"minimax/MiniMax-M3","provider":{"minimax":{"options":{"apiKey":"`+anthCanary+`","baseURL":"https://api.minimaxi.com/anthropic","kind":"anthropic"}}}}`)

	// Markdown fallback success
	rr := postTerminalAI(mux, adminTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s2", "question": "查磁盘空间",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("anthropic fallback status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if seenKey != anthCanary || seenPath != "/anthropic/v1/messages" {
		t.Fatalf("anthropic request mismatch: keyMatch=%v path=%q", seenKey == anthCanary, seenPath)
	}
	var parsed terminalAIResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(parsed.Commands) != 1 || parsed.Commands[0].Command != "df -h" {
		t.Fatalf("markdown fallback commands = %+v", parsed.Commands)
	}

	// Upstream 401 must NOT echo upstream raw body / canary
	mode = "auth_error"
	rrAuth := postTerminalAI(mux, adminTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s2", "question": "查磁盘空间",
	})
	if rrAuth.Code != http.StatusBadGateway {
		t.Fatalf("upstream 401 status = %d, want 502", rrAuth.Code)
	}
	if strings.Contains(rrAuth.Body.String(), anthCanary) {
		t.Fatalf("error response leaked upstream canary: %s", rrAuth.Body.String())
	}

	// Redirect must be blocked
	mode = "redirect"
	rrRedir := postTerminalAI(mux, adminTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s2", "question": "查磁盘空间",
	})
	if rrRedir.Code != http.StatusBadGateway || !strings.Contains(rrRedir.Body.String(), "terminal_ai_redirect_blocked") {
		t.Fatalf("redirect status=%d body=%s", rrRedir.Code, rrRedir.Body.String())
	}
}

func TestHandleTerminalAI_AuditUnavailableFailsClosedWithoutCallingUpstream(t *testing.T) {
	called := false
	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return nil, http.ErrHandlerTimeout
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	store, _, mux, adminTok, _ := setupTerminalAIFixture(t)
	bindActiveModelProvider(t, store, "mp-ok", "prod", "node-1",
		`{"model":"deepseek/deepseek-flash","provider":{"deepseek":{"options":{"apiKey":"sk-canary-no-call","baseURL":"https://api.deepseek.com","kind":"openai"}}}}`)

	// Block audit_events inserts to simulate unavailable audit persistence.
	setTestMongoCollectionValidator(t, store, "audit_events", bson.D{
		{Key: "kind", Value: bson.D{{Key: "$ne", Value: "audit_event"}}},
	})

	rr := postTerminalAI(mux, adminTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "s3", "question": "查看内存",
	})
	if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "credential_audit_unavailable") {
		t.Fatalf("expected 500 credential_audit_unavailable, got %d: %s", rr.Code, rr.Body.String())
	}
	if called {
		t.Fatalf("upstream LLM must NOT be called when audit persistence is unavailable")
	}
}

func TestBuildTerminalAIUpstreamURL(t *testing.T) {
	cases := []struct {
		kind, provider, base, want string
	}{
		{"openai", "deepseek", "https://api.deepseek.com", "https://api.deepseek.com/v1/chat/completions"},
		{"openai", "ark", "https://ark.cn-beijing.volces.com/api/v3", "https://ark.cn-beijing.volces.com/api/v3/chat/completions"},
		{"openai", "dashscope", "https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions"},
		{"openai", "custom", "https://llm.example.com/v1/chat/completions", "https://llm.example.com/v1/chat/completions"},
		{"anthropic", "anthropic", "https://api.anthropic.com", "https://api.anthropic.com/v1/messages"},
		{"anthropic", "minimax", "https://api.minimaxi.com/anthropic", "https://api.minimaxi.com/anthropic/v1/messages"},
		{"anthropic", "anthropic", "https://proxy.example.com/v1", "https://proxy.example.com/v1/messages"},
	}
	for _, tc := range cases {
		got, err := buildTerminalAIUpstreamURL(tc.kind, tc.provider, tc.base)
		if err != nil {
			t.Fatalf("buildTerminalAIUpstreamURL(%q,%q,%q) err=%v", tc.kind, tc.provider, tc.base, err)
		}
		if got != tc.want {
			t.Fatalf("buildTerminalAIUpstreamURL(%q,%q,%q) = %q, want %q", tc.kind, tc.provider, tc.base, got, tc.want)
		}
	}
	if _, err := buildTerminalAIUpstreamURL("openai", "openai", "http://plain.example.com"); err == nil {
		t.Fatalf("expected plain http baseURL to be rejected")
	}
}

func TestHandleTerminalAI_ParsingSummaryAndTrailingJSON(t *testing.T) {
	// 1. String-array commands JSON format compatibility.
	exp, cmds := parseTerminalAIOutput(`{"explanation":"查看主机状态","commands":["$ lscpu","nproc","lscpu"]}`)
	if exp != "查看主机状态" || len(cmds) != 2 || cmds[0].Command != "lscpu" || cmds[1].Command != "nproc" {
		t.Fatalf("string-array parse failed: exp=%q cmds=%+v", exp, cmds)
	}

	// 2. Audit summary normalizes whitespace and bounds length without rewriting user text.
	summary := summarizeTerminalAIQuestion("ask", "  查看\t  nginx\n为什么重启  ")
	if summary != "terminal_ai[ask]: 查看 nginx 为什么重启" {
		t.Fatalf("unexpected summary: %q", summary)
	}
	longSummary := summarizeTerminalAIQuestion("ask", strings.Repeat("查", 150))
	if !strings.HasSuffix(longSummary, "…") || len([]rune(longSummary)) != len([]rune("terminal_ai[ask]: "))+121 {
		t.Fatalf("unexpected truncated summary: %q", longSummary)
	}

	// 3. Trailing JSON payload after valid object must be rejected with 400.
	_, _, mux, aliceTok, _ := setupTerminalAIFixture(t)
	rr := postTerminalAI(mux, aliceTok, `{"cluster":"prod","instance":"node-1","session_id":"s1","question":"查cpu"}{"extra":1}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d, want 400: %s", rr.Code, rr.Body.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestTerminalAI_CommandRiskMetadataPopulated(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Intentionally include a spoofed "low" risk on rm -rf /etc to confirm
		// Gateway always computes authoritative risk via dispatcher.Assess.
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"content":"{\"explanation\":\"混合风险测试。\",\"commands\":[{\"command\":\"lscpu\",\"description\":\"查 CPU\"},{\"command\":\"systemctl reload nginx\",\"description\":\"重载配置\"},{\"command\":\"kubectl -n prod delete pod api-0\",\"description\":\"删 Pod\"},{\"command\":\"rm -rf /etc\",\"description\":\"危险删除\",\"risk\":{\"level\":\"low\",\"requires_confirm\":false}}]}"}}],
			"usage":{"prompt_tokens":40,"completion_tokens":30,"total_tokens":70}
		}`))
	}))
	defer upstream.Close()

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	store, _, mux, aliceTok, _ := setupTerminalAIFixture(t)
	bindActiveModelProvider(t, store, "mp-risk", "prod", "node-1",
		`{"model":"deepseek/deepseek-flash","provider":{"deepseek":{"options":{"apiKey":"sk-synthetic-risk-canary","baseURL":"https://api.deepseek.com","kind":"openai"}}}}`)

	rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "risk-s1", "question": "测试命令风险分级",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	var parsed terminalAIResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(parsed.Commands) != 4 {
		t.Fatalf("got %d commands, want 4: %+v", len(parsed.Commands), parsed.Commands)
	}

	want := []struct {
		level   dispatcher.RiskLevel
		confirm bool
	}{
		{dispatcher.RiskLow, false},
		{dispatcher.RiskMedium, false},
		{dispatcher.RiskHigh, true},
		{dispatcher.RiskCritical, true},
	}
	for i, tc := range want {
		cmd := parsed.Commands[i]
		if cmd.Risk == nil {
			t.Fatalf("commands[%d] (%q) missing risk assessment", i, cmd.Command)
		}
		if cmd.Risk.Level != tc.level || cmd.Risk.RequiresConfirm != tc.confirm {
			t.Fatalf("commands[%d] (%q) risk = %+v, want level=%q requires_confirm=%v",
				i, cmd.Command, cmd.Risk, tc.level, tc.confirm)
		}
		if tc.level != dispatcher.RiskLow && len(cmd.Risk.Reasons) == 0 {
			t.Fatalf("commands[%d] (%q) expected non-empty risk reasons", i, cmd.Command)
		}
	}
}

func TestTerminalAI_SessionIDValidationAndOwnershipBinding(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"content":"{\"explanation\":\"查看负载。\",\"commands\":[{\"command\":\"uptime\",\"description\":\"系统负载\"}]}"}}],
			"usage":{"prompt_tokens":10,"completion_tokens":10,"total_tokens":20}
		}`))
	}))
	defer upstream.Close()

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	store, _, mux, aliceTok, bobTok := setupTerminalAIFixture(t)
	bindActiveModelProvider(t, store, "mp-sess", "prod", "node-1",
		`{"model":"deepseek/deepseek-flash","provider":{"deepseek":{"options":{"apiKey":"sk-synthetic-sess-canary","baseURL":"https://api.deepseek.com","kind":"openai"}}}}`)

	// Grant bob access to the same target so ownership check is exercised independently of UserCanUseTarget.
	users, err := store.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	var aliceID, bobID string
	for _, u := range users {
		if u.Name == "alice" {
			aliceID = u.ID
		}
		if u.Name == "bob" {
			bobID = u.ID
		}
	}
	if aliceID == "" || bobID == "" {
		t.Fatalf("expected alice and bob users, got %+v", users)
	}
	if err := store.GrantUser(bobID, ScopeGrant{Cluster: "prod", Instance: "node-1"}); err != nil {
		t.Fatalf("grant bob: %v", err)
	}

	// 1. Control chars and >128 char session_id rejected with 400 invalid_session_id.
	for _, badSession := range []string{
		"sess\nnewline",
		"sess\x00null",
		"sess\rinject",
		strings.Repeat("a", 129),
	} {
		rr := postTerminalAI(mux, aliceTok, map[string]any{
			"cluster": "prod", "instance": "node-1", "session_id": badSession, "question": "查负载",
		})
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid_session_id") {
			t.Fatalf("session_id=%q: status=%d body=%s, want 400 invalid_session_id", badSession, rr.Code, rr.Body.String())
		}
	}

	// 2. Alice establishes ownership of session "shared-s1" via first call.
	if rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "shared-s1", "question": "查负载",
	}); rr.Code != http.StatusOK {
		t.Fatalf("alice initial call status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 3. Alice reusing her own session stays allowed.
	if rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "shared-s1", "question": "再查一次",
	}); rr.Code != http.StatusOK {
		t.Fatalf("alice repeat call status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 4. Bob reusing Alice's active session is rejected with 403 session_forbidden.
	if rr := postTerminalAI(mux, bobTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "shared-s1", "question": "复用别人会话",
	}); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "session_forbidden") {
		t.Fatalf("bob hijack status=%d body=%s, want 403 session_forbidden", rr.Code, rr.Body.String())
	}

	// 5. Bob using his own fresh stateless session succeeds.
	if rr := postTerminalAI(mux, bobTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "bob-stateless-1", "question": "查负载",
	}); rr.Code != http.StatusOK {
		t.Fatalf("bob fresh session status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 6. Active terminal session recorded only in audit store (no in-memory entry yet)
	// blocks another user while allowing the session owner.
	if _, err := store.StartAudit(AuditEvent{
		UserID:   aliceID,
		Username: "alice",
		Cluster:  "prod",
		Instance: "node-1",
		Action:   GatewayAction("terminal"),
		Session:  "active-pty-audit-1",
		Status:   "running",
	}); err != nil {
		t.Fatalf("seed active terminal audit: %v", err)
	}
	if rr := postTerminalAI(mux, bobTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "active-pty-audit-1", "question": "查负载",
	}); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "session_forbidden") {
		t.Fatalf("bob on alice audited terminal session: status=%d body=%s, want 403 session_forbidden", rr.Code, rr.Body.String())
	}
	if rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "active-pty-audit-1", "question": "查负载",
	}); rr.Code != http.StatusOK {
		t.Fatalf("alice on own audited terminal session: status=%d body=%s, want 200", rr.Code, rr.Body.String())
	}
}

func TestHandleTerminalAISensitiveFilter(t *testing.T) {
	store, _, mux, aliceTok, _ := setupTerminalAIFixture(t)
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"explanation\":\"正常放行\",\"commands\":[{\"command\":\"uptime\",\"description\":\"查看负载\"}]}"}}]}`))
	}))
	defer upstream.Close()

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	bindActiveModelProvider(t, store, "sens-model", "prod", "node-1",
		`{"model":"openai/gpt-test","provider":{"openai":{"options":{"apiKey":"sk-synth-sens","baseURL":"https://model.example.test/v1"}}}}`)

	const (
		promptCanary  = "CANARY_TERMINAL_PROMPT_TERM"
		contextCanary = "CANARY_TERMINAL_CONTEXT_TERM"
		commandCanary = "CANARY_TERMINAL_COMMAND_ONLY"
	)
	if _, _, err := store.AddSensitiveRules([]SensitiveRuleInput{
		{Text: promptCanary, Scope: sensitiveScopePrompt},
		{Text: contextCanary, Scope: sensitiveScopeAll},
		{Text: commandCanary, Scope: sensitiveScopeCommand},
	}); err != nil {
		t.Fatalf("add sensitive rules: %v", err)
	}
	if _, err := store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable sensitive filter: %v", err)
	}

	// 1. Question matches prompt-scoped rule -> 403 sensitive_prompt_blocked, upstream untouched.
	rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "sens-q",
		"question": "please check " + promptCanary + " now",
	})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("question hit status=%d body=%s, want 403", rr.Code, rr.Body.String())
	}
	var errResp agentserver.DoopsErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if errResp.Code != "sensitive_prompt_blocked" || errResp.Error != "sensitive_prompt_blocked" {
		t.Fatalf("unexpected error code: %+v", errResp)
	}
	if strings.Contains(rr.Body.String(), promptCanary) {
		t.Fatalf("response leaked sensitive term: %s", rr.Body.String())
	}
	if upstreamHits != 0 {
		t.Fatalf("blocked question reached upstream (%d hits)", upstreamHits)
	}

	// 2. ContextPrompt matches all-scoped rule -> 403 sensitive_prompt_blocked, upstream untouched.
	rr = postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "sens-ctx",
		"question":       "分析上面的日志",
		"context_prompt": "terminal output line: " + contextCanary,
	})
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "sensitive_prompt_blocked") {
		t.Fatalf("context_prompt hit status=%d body=%s, want 403 sensitive_prompt_blocked", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), contextCanary) {
		t.Fatalf("response leaked context sensitive term: %s", rr.Body.String())
	}
	if upstreamHits != 0 {
		t.Fatalf("blocked context_prompt reached upstream (%d hits)", upstreamHits)
	}

	// Verify both blocked requests were persisted as blocked audit records without plaintext sensitive terms.
	events, err := store.ListAuditFiltered(AuditFilter{Cluster: "prod", Instance: "node-1", Limit: 20})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	blockedSessions := map[string]bool{}
	for _, ev := range events {
		if ev.Action == GatewayAction("terminal:ai") && ev.Status == "blocked" && ev.Error == "sensitive_prompt_blocked" {
			blockedSessions[ev.Session] = true
		}
		if strings.Contains(ev.CommandSummary, promptCanary) || strings.Contains(ev.CommandSummary, contextCanary) ||
			strings.Contains(ev.Error, promptCanary) || strings.Contains(ev.Error, contextCanary) {
			t.Fatalf("audit record leaked sensitive term: %+v", ev)
		}
	}
	if !blockedSessions["sens-q"] || !blockedSessions["sens-ctx"] {
		t.Fatalf("expected blocked audit events for sens-q and sens-ctx, got %+v (events=%+v)", blockedSessions, events)
	}

	// 3. Command-only scoped rule must NOT falsely block terminal AI prompt.
	rr = postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "sens-cmd-scope",
		"question": "解释为什么会出现 " + commandCanary,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("command-scoped rule falsely blocked prompt: status=%d body=%s", rr.Code, rr.Body.String())
	}

	// 4. Clean prompt passes normally.
	rr = postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "sens-clean",
		"question": "查看当前系统负载",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("clean prompt failed: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if upstreamHits != 2 {
		t.Fatalf("expected 2 upstream calls for allowed prompts, got %d", upstreamHits)
	}
}

func TestTerminalAISessionOwnerFromStoreSurvivesRestartAndNoise(t *testing.T) {
	store, hub, _, aliceTok, bobTok := setupTerminalAIFixture(t)
	_ = aliceTok
	_ = bobTok
	users, err := store.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	var aliceID, bobID string
	for _, u := range users {
		if u.Name == "alice" {
			aliceID = u.ID
		}
		if u.Name == "bob" {
			bobID = u.ID
		}
	}
	if aliceID == "" || bobID == "" {
		t.Fatalf("missing users: %+v", users)
	}
	const session = "owned-across-restart"
	if _, err := store.StartAudit(AuditEvent{
		UserID: aliceID, Username: "alice", Cluster: "prod", Instance: "node-1",
		Action: GatewayAction("terminal"), Session: session, Status: "running",
	}); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	for i := 0; i < 12; i++ {
		id, err := store.StartAudit(AuditEvent{
			UserID: bobID, Username: "bob", Cluster: "prod", Instance: "node-1",
			Action: GatewayAction("terminal:ai"), Session: session, Status: "running",
		})
		if err != nil {
			t.Fatalf("seed noise: %v", err)
		}
		if err := store.FinishAudit(id, AuditFinish{Status: "error", Error: "noise"}); err != nil {
			t.Fatalf("finish noise: %v", err)
		}
		if _, err := store.StartAudit(AuditEvent{
			UserID: bobID, Username: "bob", Cluster: "other", Instance: "node-9",
			Action: GatewayAction("terminal:ai"), Session: "other-session", Status: "success",
		}); err != nil {
			t.Fatalf("seed other session: %v", err)
		}
	}

	terminalAISessionOwners.mu.Lock()
	terminalAISessionOwners.entries = map[terminalAISessionOwnerKey]terminalAISessionOwnerEntry{}
	terminalAISessionOwners.mu.Unlock()

	aliceAuth := TokenAuth{UserID: aliceID, UserName: "alice"}
	bobAuth := TokenAuth{UserID: bobID, UserName: "bob"}
	if err := hub.checkTerminalAISessionOwner(aliceAuth, "prod", "node-1", session); err != nil {
		t.Fatalf("owner after map clear: %v", err)
	}
	if err := hub.checkTerminalAISessionOwner(bobAuth, "prod", "node-1", session); !errors.Is(err, errTerminalAISessionOwnedByOther) {
		t.Fatalf("other user after map clear: %v", err)
	}

	errs := make(chan error, 40)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- hub.checkTerminalAISessionOwner(aliceAuth, "prod", "node-1", session)
		}()
		go func() {
			defer wg.Done()
			err := hub.checkTerminalAISessionOwner(bobAuth, "prod", "node-1", session)
			if errors.Is(err, errTerminalAISessionOwnedByOther) {
				errs <- nil
				return
			}
			if err == nil {
				err = errors.New("bob was allowed")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ownership: %v", err)
		}
	}
}

func TestTerminalAIReasoningPayloadAndTruncation(t *testing.T) {
	cases := []struct {
		model     string
		reasoning bool
	}{
		{"gpt-4o-mini", false},
		{"o3-mini", true},
		{"o1", true},
		{"gpt-5", true},
		{"gpt-5.2", true},
		{"deepseek-reasoner", true},
		{"claude-sonnet-4-5", false},
		{"claude-3-thinking", true},
	}
	for _, tc := range cases {
		if got := terminalAIIsReasoningModel(tc.model); got != tc.reasoning {
			t.Fatalf("model %s reasoning=%v want %v", tc.model, got, tc.reasoning)
		}
	}

	t.Setenv("DOOPS_TERMINAL_AI_MAX_TOKENS", "")
	raw, err := buildTerminalAIUpstreamPayload("openai", "gpt-4o-mini", "sys", "user")
	if err != nil {
		t.Fatal(err)
	}
	var normal map[string]any
	if err := json.Unmarshal(raw, &normal); err != nil {
		t.Fatal(err)
	}
	if normal["max_tokens"] != float64(terminalAIDefaultMaxTokens) || normal["temperature"] != 0.1 {
		t.Fatalf("normal openai body: %#v", normal)
	}
	if _, ok := normal["max_completion_tokens"]; ok {
		t.Fatalf("normal model must not send max_completion_tokens: %#v", normal)
	}

	raw, err = buildTerminalAIUpstreamPayload("openai", "o3-mini", "sys", "user")
	if err != nil {
		t.Fatal(err)
	}
	var reasoning map[string]any
	if err := json.Unmarshal(raw, &reasoning); err != nil {
		t.Fatal(err)
	}
	if reasoning["max_completion_tokens"] != float64(terminalAIReasoningMaxTokens) {
		t.Fatalf("reasoning budget: %#v", reasoning)
	}
	if _, ok := reasoning["max_tokens"]; ok {
		t.Fatalf("reasoning model must omit max_tokens: %#v", reasoning)
	}
	if _, ok := reasoning["temperature"]; ok {
		t.Fatalf("reasoning model must omit temperature: %#v", reasoning)
	}

	raw, err = buildTerminalAIUpstreamPayload("anthropic", "claude-3-thinking", "sys", "user")
	if err != nil {
		t.Fatal(err)
	}
	var anthropic map[string]any
	if err := json.Unmarshal(raw, &anthropic); err != nil {
		t.Fatal(err)
	}
	if anthropic["max_tokens"] != float64(terminalAIReasoningMaxTokens) {
		t.Fatalf("anthropic thinking budget: %#v", anthropic)
	}
	if _, ok := anthropic["temperature"]; ok {
		t.Fatalf("anthropic thinking must omit temperature: %#v", anthropic)
	}

	t.Setenv("DOOPS_TERMINAL_AI_MAX_TOKENS", "7000")
	raw, err = buildTerminalAIUpstreamPayload("openai", "gpt-5", "sys", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &reasoning); err != nil {
		t.Fatal(err)
	}
	if reasoning["max_completion_tokens"] != float64(7000) {
		t.Fatalf("env override: %#v", reasoning)
	}
	t.Setenv("DOOPS_TERMINAL_AI_MAX_TOKENS", "")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":""}}]}`))
	}))
	defer upstream.Close()
	prev := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	defer func() { terminalAIHTTPTransport = prev }()

	_, _, status, code, _ := invokeTerminalAIUpstream(context.Background(), terminalAIProviderEndpoint{
		Kind: "openai", ModelID: "o3-mini", URL: "https://api.openai.com/v1/chat/completions", APIKey: "test-key",
	}, terminalAIRequest{Cluster: "prod", Instance: "node-1", SessionID: "s", Question: "hi", Action: "ask"})
	if status != http.StatusBadGateway || code != "terminal_ai_output_truncated" {
		t.Fatalf("length finish: status=%d code=%s", status, code)
	}
}

func TestTerminalAIBurstRateLimit(t *testing.T) {
	t.Setenv("DOOPS_TERMINAL_AI_RATE_PER_MINUTE", "2")
	resetTerminalAIBurstLimiter()
	t.Cleanup(func() {
		t.Setenv("DOOPS_TERMINAL_AI_RATE_PER_MINUTE", "")
		resetTerminalAIBurstLimiter()
	})
	now := time.Now()
	if _, limited := terminalAIBurstLimited("user-a", now); limited {
		t.Fatal("first request limited")
	}
	if _, limited := terminalAIBurstLimited("user-a", now); limited {
		t.Fatal("second request limited")
	}
	retry, limited := terminalAIBurstLimited("user-a", now)
	if !limited || retry < 1 {
		t.Fatalf("third request: limited=%v retry=%d", limited, retry)
	}
	if _, limited := terminalAIBurstLimited("user-b", now); limited {
		t.Fatal("other user should not share the bucket")
	}

	t.Setenv("DOOPS_TERMINAL_AI_RATE_PER_MINUTE", "0")
	resetTerminalAIBurstLimiter()
	for i := 0; i < 5; i++ {
		if _, limited := terminalAIBurstLimited("user-a", now); limited {
			t.Fatal("zero limit must disable the guard")
		}
	}

	store, _, mux, aliceTok, _ := setupTerminalAIFixture(t)
	users, err := store.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	var aliceID string
	for _, u := range users {
		if u.Name == "alice" {
			aliceID = u.ID
		}
	}
	t.Setenv("DOOPS_TERMINAL_AI_RATE_PER_MINUTE", "1")
	resetTerminalAIBurstLimiter()
	rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "rate-1", "question": "查负载",
	})
	if rr.Code == http.StatusTooManyRequests {
		t.Fatalf("first http call limited: %s", rr.Body.String())
	}
	rr = postTerminalAI(mux, aliceTok, map[string]any{
		"cluster": "prod", "instance": "node-1", "session_id": "rate-2", "question": "再查",
	})
	if rr.Code != http.StatusTooManyRequests || !strings.Contains(rr.Body.String(), "terminal_ai_rate_limited") {
		t.Fatalf("second http call: status=%d body=%s retry=%q", rr.Code, rr.Body.String(), rr.Header().Get("Retry-After"))
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
	_ = aliceID
}

func resetTerminalAIBurstLimiter() {
	terminalAIBurstLimiter.mu.Lock()
	terminalAIBurstLimiter.hits = map[string][]time.Time{}
	terminalAIBurstLimiter.mu.Unlock()
}
