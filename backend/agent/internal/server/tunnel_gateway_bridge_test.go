package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoopsTunnelID(t *testing.T) {
	if got := doopsTunnelID("zheyin", "admin"); got != "doops-zheyin-admin" {
		t.Fatalf("got %q", got)
	}
	if got := doopsTunnelID("Zheyin_Prod", "node.01"); got != "doops-zheyin-prod-node-01" {
		t.Fatalf("got %q", got)
	}
	long := doopsTunnelID(strings.Repeat("a", 40), strings.Repeat("b", 40))
	if len(long) > 63 {
		t.Fatalf("tunnel ID exceeded DNS label limit: len=%d (%q)", len(long), long)
	}
}

func TestTunnelGatewayBridgeAuthGrantAndProxy(t *testing.T) {
	const controlSecret = "synthetic-tunnel-secret-value"
	var gotAuthHeader string
	var gotGrantReq map[string]interface{}
	mockTunnelGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","routingMode":"subdomain","publicOrigin":"https://apps.example.test"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tunnels/doops-zheyin-admin/status":
			gotAuthHeader = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tunnelId":"doops-zheyin-admin","connected":true,"sessionCount":1,"activeStreams":2,"ports":[{"port":8080,"process":"nginx"},{"port":3000,"process":"node"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tunnels/doops-zheyin-admin/preview-grant":
			gotAuthHeader = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotGrantReq)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tunnelId":"doops-zheyin-admin","port":8080,"path":"/","routingMode":"subdomain","previewUrl":"https://doops-zheyin-admin-8080.apps.example.test/__bootstrap?token=synthetic","expiresAt":"2026-12-13T10:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/edge/routes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"routes":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tunnels/agent-token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tunnelId":"worker-abc","token":"synthetic-jwt","connectUrl":"ws://tg:8095","expiresAt":"2026-12-13T12:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tunnels/activity":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"activity":{"worker-abc":"2026-12-13T09:00:00Z"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tunnels/worker-abc/status":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tunnelId":"worker-abc","connected":true,"sessionCount":1,"ports":[{"port":5173,"process":"vite"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tunnels/worker-abc/preview-grant":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tunnelId":"worker-abc","port":5173,"path":"/","routingMode":"path","previewUrl":"https://apps.example.test/p/worker-abc/5173/__bootstrap?token=synthetic","expiresAt":"2026-12-13T10:00:00Z"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/tunnels/worker-abc":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"tunnelId":"worker-abc","closedSessions":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTunnelGW.Close()

	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	adminUser, err := store.CreateUser("admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatal(err)
	}
	adminTokRec, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: adminUser.ID, Name: "admin-tok"})
	if err != nil {
		t.Fatal(err)
	}
	adminTok := adminTokRec.Plaintext
	opsUser, err := store.CreateUser("ops")
	if err != nil {
		t.Fatal(err)
	}
	opsTokRec, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: opsUser.ID, Name: "ops-tok"})
	if err != nil {
		t.Fatal(err)
	}
	opsTok := opsTokRec.Plaintext
	if err := store.GrantUser(opsUser.ID, ScopeGrant{Cluster: "zheyin", Instance: "admin"}); err != nil {
		t.Fatal(err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	// 1. Unconfigured returns configured=false cleanly
	t.Setenv("DOOPS_TUNNEL_GATEWAY_URL", "")
	t.Setenv("DOOPS_TUNNEL_GATEWAY_SECRET", "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/tunnels/status?cluster=zheyin&instance=admin", nil)
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unconfigured status = %d: %s", rec.Code, rec.Body.String())
	}
	var unconf map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &unconf)
	if unconf["configured"] != false || unconf["tunnelId"] != "doops-zheyin-admin" {
		t.Fatalf("unexpected unconfigured payload: %#v", unconf)
	}

	// 2. Configure tunnel-gateway and verify authorized status + ports
	t.Setenv("DOOPS_TUNNEL_GATEWAY_URL", mockTunnelGW.URL)
	t.Setenv("DOOPS_TUNNEL_GATEWAY_SECRET", controlSecret)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/tunnels/status?cluster=zheyin&instance=admin", nil)
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if gotAuthHeader != "Bearer "+controlSecret {
		t.Fatalf("missing bearer control secret: %q", gotAuthHeader)
	}
	if strings.Contains(rec.Body.String(), controlSecret) {
		t.Fatal("control secret leaked in response")
	}
	var st map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["configured"] != true || st["connected"] != true || st["publicOrigin"] != "https://apps.example.test" {
		t.Fatalf("unexpected status payload: %#v", st)
	}

	// 3. Forbidden target is denied fail-closed
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/tunnels/status?cluster=other&instance=box", nil)
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for ungranted target, got %d", rec.Code)
	}

	// 4. Preview grant issues URL for granted target
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/tunnels/preview-grant", bytes.NewBufferString(`{"cluster":"zheyin","instance":"admin","port":8080}`))
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview-grant = %d: %s", rec.Code, rec.Body.String())
	}
	if gotGrantReq["userId"] != opsUser.ID || gotGrantReq["mountKind"] != "app-live" {
		t.Fatalf("unexpected grant request: %#v", gotGrantReq)
	}

	// 5. Edge routes are admin-only
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/tunnels/edge-routes", nil)
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin edge-routes, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/tunnels/edge-routes", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin edge-routes, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Tunnel agent-token (both cluster/instance and custom tunnelId) and upstream integration APIs are admin-only
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/tunnels/agent-token", bytes.NewBufferString(`{"cluster":"zheyin","instance":"admin"}`))
	req.Header.Set("Authorization", "Bearer "+opsTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin cluster/instance agent-token even with target grant, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/tunnels/agent-token", bytes.NewBufferString(`{"cluster":"zheyin","instance":"admin"}`))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin cluster/instance agent-token, got %d: %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/tunnels/agent-token", `{"tunnelId":"worker-abc","tenantId":"t1","ownerId":"u1","mode":"loopback"}`},
		{http.MethodGet, "/v1/tunnels/activity", ""},
		{http.MethodGet, "/v1/tunnels/worker-abc/status", ""},
		{http.MethodPost, "/v1/tunnels/worker-abc/preview-grant", `{"port":5173,"path":"/","mountKind":"sandbox-preview"}`},
		{http.MethodDelete, "/v1/tunnels/worker-abc", ""},
	} {
		// Non-admin must be denied
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+opsTok)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-admin expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		// Admin / service account succeeds
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+adminTok)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s admin expected 200, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
