package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoRuntimeStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}

	if _, err := nilStore.ListAuditFiltered(AuditFilter{}); err == nil {
		t.Fatal("nil MongoGatewayStore ListAuditFiltered must fail closed")
	}
	if _, err := nilStore.ActiveRegistryBindings("prod-east", "edge-a"); err == nil {
		t.Fatal("nil MongoGatewayStore ActiveRegistryBindings must fail closed")
	}
	if _, err := nilStore.resolveMachineManagedSSHCredential(auth, "mach-1"); err == nil {
		t.Fatal("nil MongoGatewayStore resolveMachineManagedSSHCredential must fail closed")
	}
	if _, err := nilStore.ListProxyRoutes(); err == nil {
		t.Fatal("nil MongoGatewayStore ListProxyRoutes must fail closed")
	}
	if _, err := nilStore.UpsertProxyRoute(agentserver.ProxyRouteInput{Host: "app.prod-east.invalid", Cluster: "prod-east", Instance: "edge-a", Upstream: "http://127.0.0.1:8080"}); err == nil {
		t.Fatal("nil MongoGatewayStore UpsertProxyRoute must fail closed")
	}
	if err := nilStore.DeleteProxyRoute("route_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteProxyRoute must fail closed")
	}
	if _, err := nilStore.ListSensitiveFilter(); err == nil {
		t.Fatal("nil MongoGatewayStore ListSensitiveFilter must fail closed")
	}
	if _, err := nilStore.UpdateSensitiveFilter(new(true), nil); err == nil {
		t.Fatal("nil MongoGatewayStore UpdateSensitiveFilter must fail closed")
	}
	if _, _, err := nilStore.AddSensitiveRules([]SensitiveRuleInput{{Text: "CANARY", Scope: "global"}}); err == nil {
		t.Fatal("nil MongoGatewayStore AddSensitiveRules must fail closed")
	}
	if _, err := nilStore.SetSensitiveRuleEnabled("rule_1", true); err == nil {
		t.Fatal("nil MongoGatewayStore SetSensitiveRuleEnabled must fail closed")
	}
	if err := nilStore.DeleteSensitiveRule("rule_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteSensitiveRule must fail closed")
	}
	if _, err := nilStore.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore AddSensitiveWhitelist must fail closed")
	}
	if err := nilStore.DeleteSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteSensitiveWhitelist must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.ListProxyRoutes(); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ListProxyRoutes must fail closed")
	}
	if _, err := emptyStore.ListSensitiveFilter(); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ListSensitiveFilter must fail closed")
	}
}

func TestGatewayMongoRuntimeDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)

	routeDoc := buildMongoProxyRouteDoc(agentserver.ProxyRoute{
		ID:        "route_1",
		Host:      "console.prod-east.invalid",
		Cluster:   "prod-east",
		Instance:  "edge-a",
		Upstream:  "http://127.0.0.1:8080",
		Enabled:   true,
		CreatedAt: now,
		UpdatedAt: now,
	})
	rawRoute, err := bson.MarshalExtJSON(routeDoc, false, false)
	if err != nil {
		t.Fatalf("marshal proxy route doc: %v", err)
	}
	for _, want := range []string{`"kind":"proxy_route"`, `"host":"console.prod-east.invalid"`, `"status":"enabled"`} {
		if !strings.Contains(string(rawRoute), want) {
			t.Fatalf("proxy route doc missing %s: %s", want, rawRoute)
		}
	}

	filterDoc := buildMongoSensitiveFilterDoc(SensitiveFilterView{
		Enabled: true,
		Rules: []SensitiveRule{{
			ID:        "srule_1",
			Text:      "SYNTHETIC_SECRET_TEXT",
			Scope:     "output",
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}},
		Whitelist: []SensitiveWhitelistEntry{{
			Kind:      "target",
			Cluster:   "prod-east",
			Instance:  "edge-a",
			CreatedAt: now,
		}},
	}, now)
	rawFilter, err := bson.MarshalExtJSON(filterDoc, false, false)
	if err != nil {
		t.Fatalf("marshal sensitive filter doc: %v", err)
	}
	for _, want := range []string{`"kind":"sensitive_filter"`, `"status":"enabled"`, `"srule_1"`} {
		if !strings.Contains(string(rawFilter), want) {
			t.Fatalf("sensitive filter doc missing %s: %s", want, rawFilter)
		}
	}
}

func TestGatewayMongoRuntimeLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed admin user & audit event.
	if _, err := store.Collection("users").InsertOne(ctx, buildMongoUserDoc(GatewayUser{
		ID:           "usr_admin",
		Name:         "rt-admin",
		PasswordHash: "h",
		CreatedAt:    now,
	}, false, true)); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	auditID, err := store.StartAudit(AuditEvent{
		UserID:   "usr_admin",
		Username: "rt-admin",
		Cluster:  "prod-east",
		Instance: "edge-a",
		Action:   ActionExec,
	})
	if err != nil {
		t.Fatalf("StartAudit: %v", err)
	}
	events, err := store.ListAuditFiltered(AuditFilter{Cluster: "prod-east", Instance: "edge-a"})
	if err != nil || len(events) != 1 || events[0].ID != auditID {
		t.Fatalf("ListAuditFiltered = (%+v, %v), want audit %d", events, err, auditID)
	}

	// ActiveRegistryBindings.
	regCred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "prod-east-harbor-cred",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeRegistry,
		CreatedBy: "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited registry: %v", err)
	}
	if _, err := store.CreateCredentialGrantAudited(CredentialGrantCreateRequest{
		CredentialID: regCred.ID,
		Scope:        agentserver.CredentialGrantScope{Cluster: "prod-east", Instance: "edge-a", Namespace: "default", Use: agentserver.CredentialUseImagePull},
		CreatedBy:    "usr_admin",
	}, 0); err != nil {
		t.Fatalf("CreateCredentialGrantAudited registry: %v", err)
	}
	bindings, err := store.ActiveRegistryBindings("prod-east", "edge-a")
	if err != nil || len(bindings) != 1 || bindings[0].Resource.ID != regCred.ID {
		t.Fatalf("ActiveRegistryBindings = (%+v, %v)", bindings, err)
	}

	// Proxy routes CRUD + duplicate + stale OCC + delete.
	route, err := store.UpsertProxyRoute(agentserver.ProxyRouteInput{
		Host:     "app.prod-east.invalid",
		Cluster:  "prod-east",
		Instance: "edge-a",
		Upstream: "http://127.0.0.1:8080",
		Enabled:  true,
	})
	if err != nil || route.ID == "" {
		t.Fatalf("UpsertProxyRoute create = (%+v, %v)", route, err)
	}
	if _, err := store.UpsertProxyRoute(agentserver.ProxyRouteInput{
		Host:     "app.prod-east.invalid",
		Cluster:  "prod-east",
		Instance: "edge-a",
		Upstream: "http://127.0.0.1:9090",
		Enabled:  true,
	}); !errors.Is(err, agentserver.ErrProxyRouteHostInUse) {
		t.Fatalf("expected ErrProxyRouteHostInUse, got %v", err)
	}
	staleTs := route.UpdatedAt.Add(-time.Minute)
	if _, err := store.UpsertProxyRoute(agentserver.ProxyRouteInput{
		ID:              route.ID,
		Host:            "app.prod-east.invalid",
		Cluster:         "prod-east",
		Instance:        "edge-a",
		Upstream:        "http://127.0.0.1:9090",
		Enabled:         true,
		ExpectUpdatedAt: &staleTs,
	}); !errors.Is(err, agentserver.ErrProxyRouteStale) {
		t.Fatalf("expected ErrProxyRouteStale, got %v", err)
	}
	routes, err := store.ListProxyRoutes()
	if err != nil || len(routes) != 1 {
		t.Fatalf("ListProxyRoutes = (%+v, %v)", routes, err)
	}
	if err := store.DeleteProxyRoute(route.ID); err != nil {
		t.Fatalf("DeleteProxyRoute: %v", err)
	}

	// Sensitive filter rules & whitelist lifecycle.
	const rule = "deny_k8s_secret_read"
	updated, err := store.UpdateSensitiveFilter(new(true), map[string]bool{rule: true})
	if err != nil || !updated[rule] {
		t.Fatalf("UpdateSensitiveFilter = (%+v, %v)", updated, err)
	}
	if _, err := store.UpdateSensitiveFilter(new(false), map[string]bool{"unknown_rule": true}); !errors.Is(err, errSensitiveInvalid) {
		t.Fatalf("expected invalid guard rejection, got %v", err)
	}
	created, _, err := store.AddSensitiveRules([]SensitiveRuleInput{{Text: "SYNTHETIC_BLOCK_TERM", Scope: "prompt"}})
	if err != nil || len(created) != 1 {
		t.Fatalf("AddSensitiveRules = (%+v, %v)", created, err)
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", Cluster: "prod-east", Instance: "edge-a"}); err != nil {
		t.Fatalf("AddSensitiveWhitelist: %v", err)
	}
	view, err := store.ListSensitiveFilter()
	if err != nil || !view.Enabled || !view.GuardToggles[rule] || len(view.Rules) != 1 || len(view.Whitelist) != 1 {
		t.Fatalf("ListSensitiveFilter = (%+v, %v)", view, err)
	}
	if err := store.DeleteSensitiveRule(created[0].ID); err != nil {
		t.Fatalf("DeleteSensitiveRule: %v", err)
	}
	if err := store.DeleteSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", Cluster: "prod-east", Instance: "edge-a"}); err != nil {
		t.Fatalf("DeleteSensitiveWhitelist: %v", err)
	}

	_ = json.RawMessage(nil)
}
