package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
)

func TestNormalizeControlPlaneKBPath(t *testing.T) {
	valid := []string{
		"runbook.md",
		"postmortems/2026-12-23-redis-oom.md",
		"runbooks/nginx-reload.md",
		"运维手册/集群巡检基线.md",
	}
	for _, p := range valid {
		got, err := normalizeControlPlaneKBPath(p)
		if err != nil {
			t.Fatalf("expected valid path %q, got error: %v", p, err)
		}
		if got != p {
			t.Fatalf("normalized %q = %q, want %q", p, got, p)
		}
	}

	invalid := []string{
		"",
		"notes.txt",
		"../escape.md",
		"a/b/c.md",
		"/leading.md",
		"trailing/.md",
		".hidden.md",
		"dir/.hidden.md",
		"dir\\back.md",
		"a/../b.md",
		"bad\x00.md",
	}
	for _, p := range invalid {
		if _, err := normalizeControlPlaneKBPath(p); err == nil {
			t.Fatalf("expected path %q to be rejected", p)
		}
	}
}

func TestControlPlaneKnowledgeBaseHTTPScopeSearchTrashRestoreAndMCP(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("k", 32))
	store := openCredentialTestStore(t)
	admin, adminTok := createCredentialHTTPUser(t, store, "kb-admin", true)
	alice, aliceTok := createCredentialHTTPUser(t, store, "kb-alice", false)
	bob, bobTok := createCredentialHTTPUser(t, store, "kb-bob", false)

	if err := store.GrantUser(alice.ID, ScopeGrant{Cluster: "cluster-a", Instance: "node-a"}); err != nil {
		t.Fatalf("grant alice: %v", err)
	}
	if err := store.GrantUser(bob.ID, ScopeGrant{Cluster: "cluster-b", Instance: "node-b"}); err != nil {
		t.Fatalf("grant bob: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	doReq := func(method, target, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var reader bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&reader).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, target, &reader)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Non-admin cannot create global doc (403)
	rec := doReq(http.MethodPost, "/v1/kb", aliceTok, map[string]any{
		"scope":   "global",
		"path":    "baselines/ssh-whitelist.md",
		"content": "# SSH Whitelist\n198.51.100.10",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin global create status = %d, want 403, body=%s", rec.Code, rec.Body.String())
	}

	// 2. Admin creates global doc
	rec = doReq(http.MethodPost, "/v1/kb", adminTok, map[string]any{
		"scope":   "global",
		"path":    "baselines/ssh-whitelist.md",
		"tags":    []string{"ssh", "安全基线"},
		"content": "# SSH 巡检白名单基线\n\n内部跳板机 198.51.100.10 属于授权维护主机。",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin global create status = %d, want 201, body=%s", rec.Code, rec.Body.String())
	}
	var globalDoc mongoKnowledgeDocumentRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &globalDoc); err != nil {
		t.Fatalf("decode global doc: %v", err)
	}
	if globalDoc.Category != "baseline" || globalDoc.Revision != 1 || globalDoc.Title != "SSH 巡检白名单基线" {
		t.Fatalf("unexpected global doc metadata: %+v", globalDoc)
	}

	// 3. Alice creates nested postmortem doc in her granted target (cluster-a/node-a)
	rec = doReq(http.MethodPost, "/v1/kb", aliceTok, map[string]any{
		"scope":    "target",
		"cluster":  "cluster-a",
		"instance": "node-a",
		"path":     "postmortems/2026-12-23-redis-oom.md",
		"tags":     []string{"redis", "oom"},
		"content":  "# Redis OOM 事故复盘\n\n根因：缓存未设置 TTL 导致内存打满，扩容后恢复。",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("alice target postmortem create status = %d, want 201, body=%s", rec.Code, rec.Body.String())
	}
	var targetDoc mongoKnowledgeDocumentRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &targetDoc); err != nil {
		t.Fatalf("decode target doc: %v", err)
	}
	if targetDoc.Category != "postmortem" || targetDoc.Path != "postmortems/2026-12-23-redis-oom.md" {
		t.Fatalf("unexpected target doc: %+v", targetDoc)
	}

	// 4. Alice creates cluster-a doc, but cannot write to cluster-b
	rec = doReq(http.MethodPost, "/v1/kb", aliceTok, map[string]any{
		"scope":   "cluster",
		"cluster": "cluster-a",
		"path":    "runbooks/nginx-reload.md",
		"content": "# Nginx 平滑重载手册\n\n先执行 nginx -t 再 reload。",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("alice cluster-a create status = %d, want 201, body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPost, "/v1/kb", aliceTok, map[string]any{
		"scope":    "target",
		"cluster":  "cluster-b",
		"instance": "node-b",
		"path":     "forbidden.md",
		"content":  "should fail",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("alice cross-target write status = %d, want 403", rec.Code)
	}

	// 5. Scope isolation: Bob can see global doc, NOT cluster-a/node-a doc
	rec = doReq(http.MethodGet, "/v1/kb", bobTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob list status = %d", rec.Code)
	}
	var bobList kbListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bobList); err != nil {
		t.Fatalf("decode bob list: %v", err)
	}
	if bobList.Total != 1 || bobList.Documents[0].ID != globalDoc.ID || bobList.CanWriteGlobal {
		t.Fatalf("unexpected bob list: %+v", bobList)
	}
	rec = doReq(http.MethodGet, "/v1/kb/"+targetDoc.ID, bobTok, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob read alice target doc status = %d, want 403", rec.Code)
	}

	// 6. Full-text search by content keyword with snippet
	rec = doReq(http.MethodGet, "/v1/kb?cluster=cluster-a&instance=node-a&q=TTL", aliceTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice search status = %d", rec.Code)
	}
	var searchList kbListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &searchList); err != nil {
		t.Fatalf("decode search list: %v", err)
	}
	if searchList.Total != 1 || searchList.Documents[0].ID != targetDoc.ID || !strings.Contains(searchList.Documents[0].Snippet, "TTL") {
		t.Fatalf("unexpected search response: %+v", searchList)
	}

	// 7. Optimistic concurrency conflict (409) & successful update
	rec = doReq(http.MethodPut, "/v1/kb/"+targetDoc.ID, aliceTok, map[string]any{
		"content":           "# Redis OOM 事故复盘\n\n更新内容",
		"expected_revision": 99,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale revision update status = %d, want 409, body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPut, "/v1/kb/"+targetDoc.ID, aliceTok, map[string]any{
		"content":           "# Redis OOM 事故复盘\n\n根因：缓存未设置 TTL 且 maxmemory 过高。",
		"expected_revision": 1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid revision update status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}

	// 8. Soft delete -> Trash -> Restore
	rec = doReq(http.MethodDelete, "/v1/kb/"+targetDoc.ID, aliceTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("soft delete status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodGet, "/v1/kb?status=trashed&cluster=cluster-a&instance=node-a", aliceTok, nil)
	var trashedList kbListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &trashedList)
	if trashedList.Total != 1 || trashedList.Documents[0].Status != kbStatusTrashed {
		t.Fatalf("expected 1 trashed doc, got %+v", trashedList)
	}
	rec = doReq(http.MethodPost, "/v1/kb/"+targetDoc.ID+"/restore", aliceTok, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 9. Inventory search returns kind="knowledge"
	aliceAuth := TokenAuth{UserID: alice.ID}
	invResp, err := executeUserScopedInventorySearch(context.Background(), hub, aliceAuth, inventorySearchRequest{
		Query: "TTL",
		Kinds: []string{"knowledge"},
	})
	if err != nil {
		t.Fatalf("inventory search knowledge: %v", err)
	}
	if invResp.Total != 1 || invResp.Items[0].Kind != "knowledge" || invResp.Items[0].ID != targetDoc.ID {
		t.Fatalf("unexpected inventory knowledge search result: %+v", invResp)
	}

	// 10. Gateway reverse-RPC kb_read (search + read by nested path)
	mongoStore, ok := asMongoGatewayStore(store)
	if !ok || mongoStore == nil {
		t.Fatalf("expected MongoGatewayStore from test store")
	}
	mcpSearchRes, rpcErr := executeGatewayKBRead(context.Background(), mongoStore, aliceAuth, "cluster-a", "node-a", kbReadMCPRequest{
		Operation: "search",
		Query:     "跳板机",
	})
	if rpcErr != nil {
		t.Fatalf("mcp kb search err: %+v", rpcErr)
	}
	rawSearch, _ := json.Marshal(mcpSearchRes)
	if !strings.Contains(string(rawSearch), "baselines/ssh-whitelist.md") {
		t.Fatalf("expected global baseline in mcp kb search, got %s", string(rawSearch))
	}
	mcpReadRes, rpcErr := executeGatewayKBRead(context.Background(), mongoStore, aliceAuth, "cluster-a", "node-a", kbReadMCPRequest{
		Operation: "read",
		Name:      "postmortems/2026-12-23-redis-oom.md",
	})
	if rpcErr != nil {
		t.Fatalf("mcp kb read err: %+v", rpcErr)
	}
	rawRead, _ := json.Marshal(mcpReadRes)
	if !strings.Contains(string(rawRead), "maxmemory") {
		t.Fatalf("expected updated postmortem content in mcp kb read, got %s", string(rawRead))
	}

	// 11. Stage-2 monitor AI patrol recall injects relevant KB context
	adminAuth := TokenAuth{UserID: admin.ID}
	kbRecall := recallKnowledgeBaseForMonitorRun(context.Background(), hub, adminAuth, "cluster-a", "node-a", monitorRunRecord{
		ScheduleName: "每日安全巡检",
		Skills:       []string{"host-security"},
	}, []monitorRunItemRecord{
		{
			AssetID:   "host-1",
			AssetName: "redis-node-1",
			Status:    "warning",
			Checks: []api.MonitorInspectCheck{
				{ID: "ssh_failed_login", Name: "SSH 失败登录", Status: "warning"},
			},
		},
	})
	if !strings.Contains(kbRecall, "[已沉淀运维知识库参考") || !strings.Contains(kbRecall, "baselines/ssh-whitelist.md") {
		t.Fatalf("expected patrol KB recall to include ssh baseline, got: %q", kbRecall)
	}
}

func TestKnowledgeBaseScoringSnippetAndLocalMCPFallback(t *testing.T) {
	rec := mongoKnowledgeDocumentRecord{
		Path:     "postmortems/2026-12-23-redis-oom.md",
		Title:    "Redis OOM 复盘",
		Category: "postmortem",
		Tags:     []string{"redis", "oom"},
		Content:  "# Redis OOM 复盘\n\n原因：未配置 maxmemory-policy 导致内存耗尽。",
	}
	terms, err := normalizeSearchTerms("redis maxmemory")
	if err != nil {
		t.Fatalf("normalizeSearchTerms: %v", err)
	}
	score, ok := scoreKBDocument(terms, rec)
	if !ok || score <= 0 {
		t.Fatalf("expected positive score, got ok=%v score=%d", ok, score)
	}
	snippet := buildKBSnippet(rec.Content, terms)
	if !strings.Contains(snippet, "maxmemory") && !strings.Contains(snippet, "Redis") {
		t.Fatalf("unexpected snippet: %q", snippet)
	}

	// Local MCP fallback works when no Gateway broker is bound
	kbDir := filepath.Join(t.TempDir(), "kb")
	t.Setenv("DOOPS_KB_ROOT", kbDir)
	t.Setenv(envInventorySearchSock, filepath.Join(t.TempDir(), "missing.sock"))
	if err := os.MkdirAll(kbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, "runbook.md"), []byte("# Nginx 重载\n\n执行 nginx -t 验证"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := handleKBReadMCPCall(context.Background(), "kb-fallback-sess", json.RawMessage(`{"operation":"search","query":"nginx"}`))
	if err != nil {
		t.Fatalf("local fallback search failed: %v", err)
	}
	if !strings.Contains(res, "runbook.md") || !strings.Contains(res, "agent_local_fallback") {
		t.Fatalf("unexpected fallback search output: %s", res)
	}
	if !isGatewayReverseRPCMethod(gatewayKBReadMethod) {
		t.Fatalf("expected %q to be registered in gateway reverse-RPC method dispatch", gatewayKBReadMethod)
	}
}
