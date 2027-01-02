package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"testing"
)

func newAdminReadScopeFixture(t *testing.T) *adminAuditFixture {
	t.Helper()
	f := newAdminAuditFixture(t)
	if err := f.store.GrantUser(f.user.ID, ScopeGrant{Cluster: "dev", Instance: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(f.user.ID, ScopeGrant{Cluster: "dev", Instance: "sibling"}); err != nil {
		t.Fatal(err)
	}
	if f.store.UserIsPlatformAdmin(f.user.ID) {
		t.Fatal("fixture must hold target grants only, not platform admin")
	}
	for _, target := range []struct{ cluster, instance string }{{"dev", "node"}, {"dev", "sibling"}, {"prod", "node"}} {
		if err := f.store.MarkAgentOnline(AgentStatus{Cluster: target.cluster, Instance: target.instance, Remote: target.cluster + "/" + target.instance}); err != nil {
			t.Fatal(err)
		}
		if target.cluster == "dev" && target.instance == "node" {
			continue
		}
		if _, err := f.store.UpsertProxyRoute(agentserver.ProxyRouteInput{
			Host: target.instance + "." + target.cluster + ".example.test", Cluster: target.cluster, Instance: target.instance,
			Upstream: "http://localhost:8080", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		_, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		f.hub.client.registerActiveOperation(GatewayActiveOperation{
			Cluster: target.cluster, Instance: target.instance, Action: ActionExec,
		}, cancel)
	}
	return f
}

func assertAdminReadScopeNoAudit(t *testing.T, store *testMongoStore) {
	t.Helper()
	events, err := store.ListAudit(500)
	if err != nil || len(events) != 0 {
		t.Fatalf("read requests created mutation audit events: %v, %#v", err, events)
	}
}

func TestAdminReadScopeGlobalResources(t *testing.T) {
	f := newAdminReadScopeFixture(t)
	for _, path := range []string{
		"/v1/admin/users", "/v1/admin/grants", "/v1/admin/tokens",
	} {
		t.Run(path, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				response := credentialHTTPRequest(t, f.mux, f.userToken, method, path, nil)
				if response.Code != http.StatusForbidden {
					t.Fatalf("target admin read global resources: %s HTTP %d: %s", method, response.Code, response.Body.String())
				}
			}
			response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodGet, path, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("platform admin lost global read: HTTP %d: %s", response.Code, response.Body.String())
			}
			response = credentialHTTPRequest(t, f.mux, "", http.MethodGet, path, nil)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated read = HTTP %d", response.Code)
			}
		})
	}
	assertAdminReadScopeNoAudit(t, f.store)
}

func TestAdminGrantsListUsesExplicitUserIDQuery(t *testing.T) {
	f := newAdminAuditFixture(t)
	if err := f.store.GrantUser(f.user.ID, ScopeGrant{Cluster: "dev", Instance: "node"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"user id", "/v1/admin/grants?user_id=" + f.user.ID, http.StatusOK},
		{"legacy user", "/v1/admin/grants?user=" + f.user.ID, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodGet, tc.path, nil)
			if response.Code != tc.want {
				t.Fatalf("GET %s = HTTP %d %s, want %d", tc.path, response.Code, response.Body.String(), tc.want)
			}
			if tc.want == http.StatusOK {
				var payload struct {
					Grants []StoredGrant `json:"grants"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Grants) != 1 || payload.Grants[0].UserID != f.user.ID {
					t.Fatalf("filtered grants = %#v", payload.Grants)
				}
			}
		})
	}
}

func TestAdminReadScopeCollectionsFilterResources(t *testing.T) {
	f := newAdminReadScopeFixture(t)
	for _, tc := range []struct{ path, key string }{
		{"/v1/admin/instances", "instances"}, {"/v1/admin/proxy-routes", "routes"},
	} {
		for _, role := range []struct {
			name, token string
			count       int
		}{{"target", f.userToken, 0}, {"platform", f.adminToken, 3}} {
			t.Run(tc.key+"/"+role.name, func(t *testing.T) {
				response := credentialHTTPRequest(t, f.mux, role.token, http.MethodGet, tc.path, nil)
				if role.name == "target" {
					if response.Code != http.StatusForbidden {
						t.Fatalf("target grant read admin collection: HTTP %d: %s", response.Code, response.Body.String())
					}
					return
				}
				var result map[string][]struct {
					Cluster  string `json:"cluster"`
					Instance string `json:"instance"`
				}
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result[tc.key]) != role.count {
					t.Fatalf("collection scope mismatch: HTTP %d: %s", response.Code, response.Body.String())
				}
				for _, resource := range result[tc.key] {
					if role.name == "target" && (resource.Cluster != "dev" || resource.Instance != "node") {
						t.Fatalf("sibling resource leaked: %#v", resource)
					}
				}
			})
		}
	}
	assertAdminReadScopeNoAudit(t, f.store)
}

func TestAdminReadScopeWrapperHEADAndUnsupportedMethods(t *testing.T) {
	f := newAdminReadScopeFixture(t)
	for _, tc := range []struct {
		name, route, query, token string
		want                      int
	}{
		{"target-global", "/v1/admin/users", "", f.userToken, http.StatusForbidden},
		{"platform-global", "/v1/admin/users", "", f.adminToken, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := f.hub.auditAdminMutation(tc.route, func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
			})
			response := credentialHTTPRequest(t, handler, tc.token, http.MethodHead, tc.route+tc.query, nil)
			if response.Code != tc.want || called != (tc.want == http.StatusOK) {
				t.Fatalf("HEAD bypassed authorization: HTTP %d, handler called=%t", response.Code, called)
			}
		})
	}
	for _, method := range []string{http.MethodOptions, http.MethodTrace, http.MethodConnect} {
		for _, path := range []string{"/v1/admin/instances", "/v1/admin/proxy-routes"} {
			for _, token := range []string{f.userToken, f.adminToken} {
				response := credentialHTTPRequest(t, f.mux, token, method, path, nil)
				if response.Code != http.StatusMethodNotAllowed {
					t.Errorf("unsupported method reached read handler: %s %s HTTP %d", method, path, response.Code)
				}
			}
		}
	}
	assertAdminReadScopeNoAudit(t, f.store)
}
