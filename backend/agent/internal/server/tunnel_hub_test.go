package server

import (
	"encoding/json"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGatewayHTTPListsTargetsForGrantedUserToken(t *testing.T) {
	store, err := OpenGatewayStore(t.TempDir() + "/gateway.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	user, err := store.CreateUser("alice")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	userToken, err := store.CreateToken(CreateTokenRequest{
		Kind:   TokenKindUser,
		UserID: user.ID,
		Name:   "alice",
	})
	if err != nil {
		t.Fatalf("create user token: %v", err)
	}
	if err := store.GrantUser(user.ID, ScopeGrant{Cluster: "dev", Instance: "local"}); err != nil {
		t.Fatalf("grant targets list: %v", err)
	}

	gw := NewGatewayHub(store, GatewayHubOptions{AgentLease: time.Minute, LoginTokenTTL: 20 * time.Millisecond, AllowOpenAgentRegistration: true})
	mux := http.NewServeMux()
	gw.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	agentWS := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/agent/connect?cluster=dev&instance=local"
	// Open registration admits a token-less Agent on an unconfirmed target ...
	agentConn, resp, err := websocket.DefaultDialer.Dial(agentWS, nil)
	if err != nil {
		t.Fatalf("open registration must accept a token-less agent before an enrollment is confirmed: %v", err)
	}
	_ = agentConn.Close()
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	// ... but a presented token that is not an enrollment for this target is
	// refused even in open mode, never treated as an open registration.
	_, resp, err = websocket.DefaultDialer.Dial(agentWS, http.Header{"Authorization": []string{"Bearer stale-registration-token"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid token must be refused with 401, got err=%v resp=%v", err, resp)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/v1/targets")
	if err != nil {
		t.Fatalf("get targets without token: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}
	var authError doopsErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&authError); err != nil {
		t.Fatalf("decode unauthenticated error: %v", err)
	}
	if authError.Code != "gateway_auth_missing" || authError.AuthDomain != "gateway" {
		t.Fatalf("unexpected unauthenticated error: %#v", authError)
	}
	resp.Body.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/targets", nil)
	req.Header.Set("Authorization", "Bearer stale-registration-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get targets with stale registration token: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale registration token must not authorize user calls, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/targets", nil)
	req.Header.Set("Authorization", "Bearer "+userToken.Plaintext)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get targets with default user token: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for default user token, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestGatewayHTTPTargetResponseIsScopedByUserRole(t *testing.T) {
	store, err := OpenGatewayStore(t.TempDir() + "/gateway.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	user, err := store.CreateUser("alice")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	userToken, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: user.ID, Name: "alice"})
	if err != nil {
		t.Fatalf("create user token: %v", err)
	}
	if err := store.GrantUser(user.ID, ScopeGrant{Cluster: "dev", Instance: "local"}); err != nil {
		t.Fatalf("grant target: %v", err)
	}

	admin, err := store.CreateUser("admin")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	adminToken, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: admin.ID, Name: "admin"})
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{AllowOpenAgentRegistration: true})
	sensitiveTarget := &GatewayAgent{
		Cluster:       "dev",
		Instance:      "local",
		Key:           "dev/local",
		Remote:        "10.0.0.12:47128",
		TokenID:       "enrollment-token-id",
		ReleaseCommit: strings.Repeat("a", 40),
		Mode:          "kubernetes",
		ConnectedAt:   time.Date(2026, time.May, 14, 12, 0, 0, 0, time.UTC),
		LastSeen:      time.Date(2026, time.May, 14, 12, 0, 10, 0, time.UTC),
		KubernetesAvailable: func() *bool {
			available := true
			return &available
		}(),
		resources:       map[string]*agentResourceSlot{"workspace:secret-session": {queued: 2}},
		sessionWriters:  map[string]int{"target:dev/local": 1},
		activeSessions:  map[string]int{"secret-session": 1},
		pending:         make(map[int64]*gatewayMessageQueue),
		activeByRequest: make(map[int64]*gatewayMessageQueue),
		closed:          make(chan struct{}),
	}
	sensitiveTarget.writers = 1
	sensitiveTarget.queued = 1
	if err := hub.registerAgent(sensitiveTarget); err != nil {
		t.Fatalf("register sensitive target: %v", err)
	}
	if err := hub.registerAgent(&GatewayAgent{
		Cluster:         "prod",
		Instance:        "hidden",
		Key:             "prod/hidden",
		Remote:          "10.0.0.13:47128",
		ConnectedAt:     sensitiveTarget.ConnectedAt,
		LastSeen:        sensitiveTarget.LastSeen,
		pending:         make(map[int64]*gatewayMessageQueue),
		activeByRequest: make(map[int64]*gatewayMessageQueue),
		closed:          make(chan struct{}),
	}); err != nil {
		t.Fatalf("register ungranted target: %v", err)
	}

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()

	readTargets := func(token string) map[string]any {
		req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/targets", nil)
		if err != nil {
			t.Fatalf("create targets request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("get targets: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get targets status = %d", resp.StatusCode)
		}
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode targets: %v", err)
		}
		return body
	}

	userBody := readTargets(userToken.Plaintext)
	userTargets, ok := userBody["targets"].([]any)
	if !ok || len(userTargets) != 1 {
		t.Fatalf("ordinary user targets = %#v", userBody["targets"])
	}
	userTarget, ok := userTargets[0].(map[string]any)
	if !ok || userTarget["key"] != "dev/local" {
		t.Fatalf("ordinary user target = %#v", userTargets[0])
	}
	for _, field := range []string{
		"remote", "token_id", "release_commit", "busy_reason", "active_ops",
		"queued_ops", "resources", "sessions",
	} {
		if _, exists := userTarget[field]; exists {
			t.Fatalf("ordinary user response exposes %q: %#v", field, userTarget)
		}
	}

	adminBody := readTargets(adminToken.Plaintext)
	adminTargets, ok := adminBody["targets"].([]any)
	if !ok || len(adminTargets) != 2 {
		t.Fatalf("admin targets = %#v", adminBody["targets"])
	}
	var adminTarget map[string]any
	for _, raw := range adminTargets {
		target, ok := raw.(map[string]any)
		if ok && target["key"] == "dev/local" {
			adminTarget = target
			break
		}
	}
	if adminTarget == nil {
		t.Fatalf("admin response omitted dev/local: %#v", adminTargets)
	}
	for _, field := range []string{
		"remote", "token_id", "release_commit", "busy_reason", "active_ops",
		"queued_ops", "resources", "sessions",
	} {
		if _, exists := adminTarget[field]; !exists {
			t.Fatalf("admin response omitted %q: %#v", field, adminTarget)
		}
	}
}
