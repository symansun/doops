package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockAMPUserState struct {
	UnionID  string
	Username string
	TenantID string
	Password string
	Grants   []map[string]any
}

func startMockAMPServer(t *testing.T, initial map[string]*mockAMPUserState) (*httptest.Server, *sync.Mutex, map[string]*mockAMPUserState) {
	t.Helper()
	var mu sync.Mutex
	tokens := map[string]string{} // sessionToken -> username

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/public/login/apps/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"loginMethods": []string{"password", "feishu"},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sessions"):
			var req struct {
				LoginMethod  string `json:"loginMethod"`
				TenantID     string `json:"tenantId"`
				Account      string `json:"account"`
				Username     string `json:"username"`
				Password     string `json:"password"`
				LoginVariant string `json:"loginVariant"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			acct := req.Account
			if acct == "" {
				acct = req.Username
			}
			u, ok := initial[acct]
			if !ok || u.Password != req.Password {
				http.Error(w, `{"message":"invalid credentials"}`, http.StatusUnauthorized)
				return
			}
			tok := "amp-synth-" + acct
			tokens[tok] = acct
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"sessionToken": tok,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/public/session":
			bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			uname, ok := tokens[bearer]
			if !ok {
				http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			u := initial[uname]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"unionId":   u.UnionID,
					"username":  u.Username,
					"tenantId":  u.TenantID,
					"expiresAt": time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/public/permissions":
			bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			uname, ok := tokens[bearer]
			if !ok {
				http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			u := initial[uname]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"grants": u.Grants,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, initial
}

func writeTempAMPConfig(t *testing.T, cfg map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "amp-auth.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newAMPTestMux(f *executionLifecycleFixture) *http.ServeMux {
	mux := http.NewServeMux()
	f.hub.RegisterRoutes(mux)
	return mux
}

func TestAMPAuthPluginDisabledByDefault(t *testing.T) {
	t.Setenv(ampAuthConfigEnv, "")
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	mux := newAMPTestMux(f)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/auth/amp/config", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/auth/amp/config = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var cfg ampPublicConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if cfg.Enabled || cfg.LocalLoginMode != ampLocalLoginModeAll {
		t.Fatalf("unexpected default config: %+v", cfg)
	}

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/v1/auth/amp/login", strings.NewReader(`{"username":"a","password":"b"}`))
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusNotFound {
		t.Fatalf("POST /v1/auth/amp/login when disabled = %d, want 404", loginRec.Code)
	}
}

func TestAMPAuthPluginLoginRoleAndTargetSyncLifecycle(t *testing.T) {
	users := map[string]*mockAMPUserState{
		"alice": {
			UnionID:  "u-alice-01",
			Username: "alice",
			TenantID: "8",
			Password: "amp-synthetic-pass-1",
			Grants: []map[string]any{
				{
					"scope": map[string]any{"type": "TENANT_APP", "tenantId": "8", "appCode": "DOOPS"},
					"role": map[string]any{
						"roleKey":         "DOOPS/PLATFORM_ADMIN",
						"permissionCodes": []string{"doops:platform:admin"},
						"status":          "enabled",
					},
				},
			},
		},
		"nogrant": {
			UnionID:  "u-nogrant-02",
			Username: "nogrant",
			TenantID: "8",
			Password: "amp-synthetic-pass-2",
			Grants:   []map[string]any{},
		},
		"wrongtenant": {
			UnionID:  "u-wrong-03",
			Username: "wrongtenant",
			TenantID: "99",
			Password: "amp-synthetic-pass-3",
			Grants: []map[string]any{
				{
					"scope": map[string]any{"type": "TENANT_APP", "tenantId": "99", "appCode": "DOOPS"},
					"role": map[string]any{
						"roleKey":         "DOOPS/OPERATOR",
						"permissionCodes": []string{"doops:console:access"},
						"status":          "enabled",
					},
				},
			},
		},
	}
	ampSrv, mu, _ := startMockAMPServer(t, users)

	cfgPath := writeTempAMPConfig(t, map[string]any{
		"base_url":               ampSrv.URL + "/api/v1",
		"app_code":               "DOOPS",
		"tenant_id":              "8",
		"local_login_mode":       "admin_only",
		"target_grant_mode":      "amp_sync",
		"user_provisioning_mode": "jit",
		"allow_insecure_http":    true,
	})
	t.Setenv(ampAuthConfigEnv, cfgPath)
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{LoginTokenTTL: time.Hour})
	mux := newAMPTestMux(f)

	// 1. Public config reports enabled + AMP login methods.
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/v1/auth/amp/config", nil))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("config status = %d: %s", cfgRec.Code, cfgRec.Body.String())
	}
	var pubCfg ampPublicConfigResponse
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &pubCfg); err != nil {
		t.Fatal(err)
	}
	if !pubCfg.Enabled || pubCfg.LocalLoginMode != ampLocalLoginModeAdminOnly || pubCfg.TargetGrantMode != ampTargetGrantModeSync {
		t.Fatalf("unexpected public config: %+v", pubCfg)
	}

	// 2. AMP admin login creates JIT user amp:u-alice-01 with is_admin=true.
	postLogin := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/amp/login", bytes.NewReader(raw))
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := postLogin(map[string]any{"username": "alice", "password": "amp-synthetic-pass-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice AMP login = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var loginResp gatewayLoginResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}
	if loginResp.Username != "amp:u-alice-01" || loginResp.Token == "" {
		t.Fatalf("unexpected login response: %+v", loginResp)
	}

	// Verify /v1/auth/me reports is_admin=true.
	meRec := httptest.NewRecorder()
	meReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	mux.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("/v1/auth/me = %d: %s", meRec.Code, meRec.Body.String())
	}
	var me gatewayCurrentTokenResponse
	_ = json.Unmarshal(meRec.Body.Bytes(), &me)
	if !me.IsAdmin {
		t.Fatalf("expected alice is_admin=true, got false")
	}

	// Verify logout revokes AMP-issued session token.
	logoutRec := httptest.NewRecorder()
	logoutReq := httptest.NewRequest(http.MethodPost, "/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK || !strings.Contains(logoutRec.Body.String(), `"revoked":true`) {
		t.Fatalf("logout = %d %s, want revoked=true", logoutRec.Code, logoutRec.Body.String())
	}

	// 3. Demote alice in AMP to operator + RESOURCE grant prod/k8s-a; re-login reconciles is_admin=false and target grants.
	mu.Lock()
	users["alice"].Grants = []map[string]any{
		{
			"scope": map[string]any{
				"type":     "RESOURCE",
				"tenantId": "8",
				"appCode":  "DOOPS",
				"constraints": []map[string]any{
					{"field": "target", "operator": "IN", "values": []string{"prod/k8s-a"}},
				},
			},
			"role": map[string]any{
				"roleKey":         "DOOPS/OPERATOR",
				"permissionCodes": []string{"doops:console:access"},
				"status":          "enabled",
			},
		},
	}
	mu.Unlock()

	rec = postLogin(map[string]any{"username": "alice", "password": "amp-synthetic-pass-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice demoted login = %d: %s", rec.Code, rec.Body.String())
	}
	if f.store.UserIsPlatformAdmin(me.UserID) {
		t.Fatalf("expected alice demoted to is_admin=false after AMP grant change")
	}
	grants, err := f.store.ListGrants(me.UserID)
	if err != nil || len(grants) != 1 || grants[0].Cluster != "prod" || grants[0].Instance != "k8s-a" {
		t.Fatalf("expected synced target grant prod/k8s-a, got %+v (err=%v)", grants, err)
	}

	// 4. Replace RESOURCE grant with staging/web-1 -> old prod/k8s-a removed, staging/web-1 added.
	mu.Lock()
	users["alice"].Grants[0]["scope"].(map[string]any)["constraints"] = []map[string]any{
		{"field": "target", "operator": "IN", "values": []string{"staging/web-1"}},
	}
	mu.Unlock()
	rec = postLogin(map[string]any{"username": "alice", "password": "amp-synthetic-pass-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice re-sync login = %d: %s", rec.Code, rec.Body.String())
	}
	grants, err = f.store.ListGrants(me.UserID)
	if err != nil || len(grants) != 1 || grants[0].Cluster != "staging" || grants[0].Instance != "web-1" {
		t.Fatalf("expected reconciled target grant staging/web-1, got %+v (err=%v)", grants, err)
	}

	// 5. User with no AMP grants is denied (fail-closed) and not provisioned.
	rec = postLogin(map[string]any{"username": "nogrant", "password": "amp-synthetic-pass-2"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "amp_access_denied") {
		t.Fatalf("nogrant login = %d %s, want 403 amp_access_denied", rec.Code, rec.Body.String())
	}
	if _, err := f.store.FindUserByNameAny("amp:u-nogrant-02"); err == nil {
		t.Fatalf("nogrant user must not be provisioned on denied login")
	}

	// 6. Wrong tenant is denied.
	rec = postLogin(map[string]any{"username": "wrongtenant", "password": "amp-synthetic-pass-3"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "amp_tenant_mismatch") {
		t.Fatalf("wrongtenant login = %d %s, want 403 amp_tenant_mismatch", rec.Code, rec.Body.String())
	}

	// 7. local_login_mode=admin_only blocks local non-admin password login, allows emergency local admin.
	localOp, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "local-op", Password: "LocalOp!Canary99"})
	if err != nil {
		t.Fatal(err)
	}
	_ = localOp
	localOpRec := httptest.NewRecorder()
	mux.ServeHTTP(localOpRec, httptest.NewRequest(http.MethodPost, "/v1/auth/login",
		strings.NewReader(`{"username":"local-op","password":"LocalOp!Canary99"}`)))
	if localOpRec.Code != http.StatusForbidden || !strings.Contains(localOpRec.Body.String(), "gateway_local_login_admin_only") {
		t.Fatalf("local non-admin login = %d %s, want 403 gateway_local_login_admin_only", localOpRec.Code, localOpRec.Body.String())
	}

	localAdmin, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "emergency-admin", Password: "LocalAdm!Canary99"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetUserAdmin(localAdmin.ID, true); err != nil {
		t.Fatal(err)
	}
	localAdminRec := httptest.NewRecorder()
	mux.ServeHTTP(localAdminRec, httptest.NewRequest(http.MethodPost, "/v1/auth/login",
		strings.NewReader(`{"username":"emergency-admin","password":"LocalAdm!Canary99"}`)))
	if localAdminRec.Code != http.StatusOK {
		t.Fatalf("emergency local admin login = %d %s, want 200", localAdminRec.Code, localAdminRec.Body.String())
	}
}

func TestAMPAuthPluginExistingOnlyAndLocalLoginDisabled(t *testing.T) {
	users := map[string]*mockAMPUserState{
		"bob": {
			UnionID:  "u-bob-01",
			Username: "bob",
			TenantID: "8",
			Password: "amp-synthetic-pass-bob",
			Grants: []map[string]any{
				{
					"scope": map[string]any{"type": "TENANT_APP", "tenantId": "8", "appCode": "DOOPS"},
					"role": map[string]any{
						"roleKey":         "DOOPS/OPERATOR",
						"permissionCodes": []string{"doops:console:access"},
						"status":          "enabled",
					},
				},
			},
		},
	}
	ampSrv, _, _ := startMockAMPServer(t, users)
	cfgPath := writeTempAMPConfig(t, map[string]any{
		"base_url":               ampSrv.URL + "/api/v1",
		"app_code":               "DOOPS",
		"tenant_id":              "8",
		"local_login_mode":       "disabled",
		"user_provisioning_mode": "existing_only",
		"allow_insecure_http":    true,
	})
	t.Setenv(ampAuthConfigEnv, cfgPath)
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{LoginTokenTTL: time.Hour})
	mux := newAMPTestMux(f)

	// Unprovisioned user rejected in existing_only mode.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/amp/login",
		strings.NewReader(`{"username":"bob","password":"amp-synthetic-pass-bob"}`)))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "amp_user_not_provisioned") {
		t.Fatalf("existing_only unprovisioned = %d %s, want 403 amp_user_not_provisioned", rec.Code, rec.Body.String())
	}

	// Local password login disabled even for admin.
	localRec := httptest.NewRecorder()
	mux.ServeHTTP(localRec, httptest.NewRequest(http.MethodPost, "/v1/auth/login",
		strings.NewReader(`{"username":"admin","password":"any"}`)))
	if localRec.Code != http.StatusForbidden || !strings.Contains(localRec.Body.String(), "gateway_local_login_disabled") {
		t.Fatalf("disabled local login = %d %s, want 403 gateway_local_login_disabled", localRec.Code, localRec.Body.String())
	}
}

func TestAMPAuthConfigValidationRejectsInsecureNonLoopback(t *testing.T) {
	cfg := ampAuthConfig{
		BaseURL:           "http://amp.example.com/api/v1",
		AppCode:           "DOOPS",
		TenantID:          "8",
		AllowInsecureHTTP: true,
	}
	if err := cfg.normalizeAndValidate(); err == nil {
		t.Fatalf("expected non-loopback http base_url to be rejected")
	}
}

func TestAMPAuthEvaluateGrantsAndClientFlowWithoutMongo(t *testing.T) {
	users := map[string]*mockAMPUserState{
		"alice": {
			UnionID:  "u-alice-mem",
			Username: "alice",
			TenantID: "8",
			Password: "amp-synthetic-pass-mem",
			Grants: []map[string]any{
				{
					"scope": map[string]any{
						"type":     "RESOURCE",
						"tenantId": "8",
						"appCode":  "DOOPS",
						"constraints": []map[string]any{
							{"field": "target", "operator": "IN", "values": []string{"prod/k8s-a", "staging/*", "invalid-entry"}},
						},
					},
					"roleKey":         "DOOPS/OPERATOR",
					"permissionCodes": []string{"doops:console:access"},
				},
				{
					"scope": map[string]any{"type": "TENANT_APP", "tenantId": "99", "appCode": "DOOPS"},
					"role": map[string]any{
						"roleKey":         "DOOPS/PLATFORM_ADMIN",
						"permissionCodes": []string{"doops:platform:admin"},
						"status":          "enabled",
					},
				},
				{
					"scope": map[string]any{"type": "TENANT_APP", "tenantId": "8", "appCode": "DOOPS"},
					"role": map[string]any{
						"roleKey":         "DOOPS/PLATFORM_ADMIN",
						"permissionCodes": []string{"doops:platform:admin"},
						"status":          "disabled",
					},
				},
			},
		},
	}
	ampSrv, _, _ := startMockAMPServer(t, users)
	cfgPath := writeTempAMPConfig(t, map[string]any{
		"base_url":               ampSrv.URL + "/api/v1",
		"app_code":               "DOOPS",
		"tenant_id":              "8",
		"local_login_mode":       "admin_only",
		"target_grant_mode":      "amp_sync",
		"user_provisioning_mode": "jit",
		"allow_insecure_http":    true,
	})
	t.Setenv(ampAuthConfigEnv, cfgPath)
	p := newAMPAuthPlugin(nil)
	if !p.enabled || p.configErr != nil {
		t.Fatalf("expected enabled AMP plugin, got enabled=%v err=%v", p.enabled, p.configErr)
	}

	methods, reachable := p.fetchAMPLoginMethods(t.Context())
	if !reachable || len(methods) != 2 {
		t.Fatalf("fetchAMPLoginMethods = %v reachable=%v, want 2 methods", methods, reachable)
	}
	tok, err := p.createAMPSession(t.Context(), "alice", "amp-synthetic-pass-mem")
	if err != nil || tok == "" {
		t.Fatalf("createAMPSession failed: %v", err)
	}
	info, err := p.fetchAMPSession(t.Context(), tok)
	if err != nil || info.UnionID != "u-alice-mem" || info.TenantID != "8" {
		t.Fatalf("fetchAMPSession = %+v err=%v", info, err)
	}
	grants, err := p.fetchAMPPermissions(t.Context(), tok)
	if err != nil {
		t.Fatalf("fetchAMPPermissions: %v", err)
	}
	hasAccess, isAdmin, targets := p.evaluateAMPGrants(grants)
	if !hasAccess || isAdmin {
		t.Fatalf("evaluateAMPGrants = (access=%v, admin=%v), want (true, false) because cross-tenant and disabled admin grants must be ignored", hasAccess, isAdmin)
	}
	if len(targets) != 2 || targets[0].Cluster != "prod" || targets[0].Instance != "k8s-a" || targets[1].Cluster != "staging" || targets[1].Instance != "*" {
		t.Fatalf("unexpected parsed targets: %+v", targets)
	}

	// Verify /v1/auth/amp/upstream/* proxy forwards to AMP and rejects path traversal.
	proxyRec := httptest.NewRecorder()
	proxyReq := httptest.NewRequest(http.MethodGet, "/v1/auth/amp/upstream/public/login/apps/DOOPS?tenantId=8", nil)
	p.handleUpstreamProxy(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusOK || !strings.Contains(proxyRec.Body.String(), "loginMethods") {
		t.Fatalf("upstream proxy = %d %s, want 200 with loginMethods", proxyRec.Code, proxyRec.Body.String())
	}

	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodGet, "/v1/auth/amp/upstream/../secret", nil)
	p.handleUpstreamProxy(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("traversal proxy = %d, want 400", badRec.Code)
	}
}
