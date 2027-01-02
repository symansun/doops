package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestBusinessInventoryHTTP(t *testing.T) {
	const path = "/v1/assets/systems"
	ctx := context.Background()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	op := f.user(t, "system-reader", ScopeGrant{Cluster: "east", Instance: "a"})
	get := func(token CreatedToken) []inventoryBusinessSystem {
		t.Helper()
		var response struct {
			Systems []inventoryBusinessSystem `json:"systems"`
		}
		body := f.http(t, token, "GET", path, "", 200)
		if err := json.Unmarshal(body, &response); err != nil || response.Systems == nil {
			t.Fatalf("bad systems response %s", body)
		}
		return response.Systems
	}
	f.http(t, CreatedToken{}, "GET", path, "", 401)
	if len(get(f.admin)) != 0 {
		t.Fatal("expected empty ledger on startup")
	}
	for _, instance := range []string{"a", "b"} {
		if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "east", Instance: instance}); err != nil {
			t.Fatal(err)
		}
	}
	a := inventoryBusinessDeployment{Cluster: "east", Instance: "a", Namespace: "orders", Application: "orders-api", Database: "shared-pg"}
	b := inventoryBusinessDeployment{Cluster: "east", Instance: "b", Namespace: "billing", Application: "billing-api", Database: "shared-pg"}
	active := true
	sys := businessSystemInput{AssetID: "SYS-1", Name: "orders", Owner: "ops", Active: &active, Deployments: []inventoryBusinessDeployment{a, a, b}}
	post := func(token CreatedToken, input businessSystemInput, revision int64, status int) []byte {
		t.Helper()
		req := businessInventoryRequest{Action: "create", System: &input}
		if revision > 0 {
			req.Action = "update"
			req.ExpectedRevision = &revision
		}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return f.http(t, token, "POST", path, string(data), status)
	}
	post(op, sys, 0, 403)
	post(f.admin, sys, 0, 200)
	post(f.admin, sys, 0, 409)
	standalone := sys
	standalone.AssetID = "SYS-2"
	standalone.Deployments = nil
	post(f.admin, standalone, 0, 200)
	private := sys
	private.AssetID = "SYS-3"
	private.Deployments = []inventoryBusinessDeployment{b}
	post(f.admin, private, 0, 200)
	rows := get(f.admin)
	if len(rows) != 3 || rows[0].Revision != 1 || len(rows[0].Deployments) != 2 || rows[0].Deployments[0].VerifiedAt == "" || len(rows[1].Deployments) != 0 {
		t.Fatalf("administrator ledger %+v", rows)
	}
	original := rows[0].Deployments[0].VerifiedAt
	visible := get(op)
	if len(visible) != 1 || visible[0].AssetID != "SYS-1" || len(visible[0].Deployments) != 1 || visible[0].Deployments[0].Application != "orders-api" {
		t.Fatalf("scoped ledger %+v", visible)
	}
	sys.Owner = "updated-owner"
	sys.Deployments = nil
	post(f.admin, sys, 1, 200)
	post(f.admin, sys, 1, 409)
	rows = get(f.admin)
	if rows[0].Revision != 2 || rows[0].Owner != sys.Owner || len(rows[0].Deployments) != 2 || rows[0].Deployments[0].VerifiedAt != original {
		t.Fatalf("metadata edit changed evidence %+v", rows[0])
	}
	unknown := a
	unknown.Instance = "absent"
	sys.Deployments = []inventoryBusinessDeployment{unknown}
	post(f.admin, sys, 2, 400)
	forged := a
	forged.VerifiedAt = "2020-01-01"
	sys.Deployments = []inventoryBusinessDeployment{forged}
	post(f.admin, sys, 2, 400)
	optional := a
	optional.Database = ""
	sys.Deployments = []inventoryBusinessDeployment{optional}
	post(f.admin, sys, 2, 200)
	visible = get(op)
	if len(visible) != 1 || len(visible[0].Deployments) != 1 || visible[0].Deployments[0].Database != "" {
		t.Fatalf("replacement failed %+v", visible)
	}
	archived := b
	archived.Application = "archived-app"
	if _, err := f.store.Collection("targets").UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: "east"},
		{Key: "target.instance", Value: "b"},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "agent.archived_at", Value: "2026-01-01"}}}}); err != nil {
		t.Fatal(err)
	}
	sys.Deployments = []inventoryBusinessDeployment{archived}
	post(f.admin, sys, 3, 400)
	auth, err := f.store.VerifyUserToken(op.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: auth.UserID},
	}); err != nil {
		t.Fatal(err)
	}
	if len(get(op)) != 0 {
		t.Fatal("revoked target still visible")
	}
	sys.Deployments = []inventoryBusinessDeployment{}
	*sys.Active = false
	post(f.admin, sys, 3, 200)
	rows = get(f.admin)
	if rows[0].Active || len(rows[0].Deployments) != 0 || rows[0].Revision != 4 {
		t.Fatalf("retirement and removal failed %+v", rows[0])
	}
	events, err := f.store.ListAuditFiltered(AuditFilter{Action: "inventory:system:update", Status: "success", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	audited := 0
	for _, ev := range events {
		if strings.Contains(ev.CommandSummary, "relation_source=manual") {
			audited++
		}
	}
	if audited != 3 {
		t.Fatalf("unexpected committed audit count %d", audited)
	}
	if body := f.http(t, op, "POST", path, `{"action":"update","user_admin":true}`, 403); strings.Contains(string(body), "SYS-1") {
		t.Fatal("denied write disclosed record")
	}
}

func TestBusinessInventoryWebsitesAndDeleteHTTP(t *testing.T) {
	const path = "/v1/assets/systems"
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	op := f.user(t, "site-reader", ScopeGrant{Cluster: "east", Instance: "a"})
	for _, instance := range []string{"a", "b"} {
		if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "east", Instance: instance}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(token CreatedToken) []inventoryBusinessSystem {
		t.Helper()
		var response struct {
			Systems []inventoryBusinessSystem `json:"systems"`
		}
		if err := json.Unmarshal(f.http(t, token, "GET", path, "", 200), &response); err != nil {
			t.Fatal(err)
		}
		return response.Systems
	}
	active := true
	sys := businessSystemInput{
		AssetID: "SYS-WEB",
		Name:    "Portal Suite",
		Owner:   "platform",
		Active:  &active,
		Websites: []inventoryBusinessWebsite{
			{Name: "Permitted", Environment: "prod", Scheme: "https", Domain: "Permitted.Example.COM", Path: "/app", Cluster: "east", Instance: "a", Tags: []string{"反代", "官网", "官网"}},
			{Name: "Restricted", Environment: "prod", Scheme: "https", Domain: "secret.example.com", Path: "/", Cluster: "east", Instance: "b"},
			{Name: "Unbound", Environment: "prod", Scheme: "https", Domain: "unbound.example.com", Path: "/", Tags: []string{"官网"}},
		},
	}
	createReq, _ := json.Marshal(businessInventoryRequest{Action: "create", System: &sys})
	f.http(t, op, "POST", path, string(createReq), 403)
	f.http(t, f.admin, "POST", path, string(createReq), 200)

	// Invalid website inputs fail closed.
	for _, bad := range []inventoryBusinessWebsite{
		{Name: "Dup", Scheme: "https", Domain: "permitted.example.com", Path: "/app", Cluster: "east", Instance: "a"},
		{Name: "BadPath", Scheme: "https", Domain: "bad.example.com", Path: "no-leading-slash"},
		{Name: "BadHost", Scheme: "https", Domain: "https://user:pass@bad.example.com", Path: "/"},
		{Name: "BadTag", Scheme: "https", Domain: "badtag.example.com", Path: "/", Tags: []string{"bad tag with spaces"}},
		{Name: "MissingTarget", Scheme: "https", Domain: "missing.example.com", Path: "/", Cluster: "east", Instance: "absent"},
	} {
		invalid := sys
		invalid.AssetID = "SYS-BAD"
		invalid.Websites = append([]inventoryBusinessWebsite{sys.Websites[0]}, bad)
		raw, _ := json.Marshal(businessInventoryRequest{Action: "create", System: &invalid})
		f.http(t, f.admin, "POST", path, string(raw), 400)
	}

	adminRows := get(f.admin)
	if len(adminRows) != 1 || len(adminRows[0].Websites) != 3 || adminRows[0].Websites[0].Domain != "permitted.example.com" {
		t.Fatalf("admin websites = %+v", adminRows)
	}
	if got := strings.Join(adminRows[0].Websites[0].Tags, ","); got != "反代,官网" {
		t.Fatalf("expected deduplicated sorted website tags, got %q", got)
	}
	if len(adminRows[0].Websites[1].Tags) != 0 {
		t.Fatalf("expected omitted website tags to stay empty, got %+v", adminRows[0].Websites[1].Tags)
	}
	opRows := get(op)
	if len(opRows) != 1 || opRows[0].AssetID != "SYS-WEB" || len(opRows[0].Websites) != 1 || opRows[0].Websites[0].Domain != "permitted.example.com" {
		t.Fatalf("scoped websites leaked or dropped: %+v", opRows)
	}
	var dash struct {
		Systems  int `json:"systems"`
		Websites int `json:"websites"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/assets/dashboard", "", 200), &dash); err != nil {
		t.Fatal(err)
	}
	if dash.Systems != 1 || dash.Websites != 3 {
		t.Fatalf("dashboard website summary = %+v", dash)
	}

	// Delete action enforces admin + expected_revision + existence.
	rev := int64(1)
	wrongRev := int64(9)
	delForbidden, _ := json.Marshal(businessInventoryRequest{Action: "delete", AssetID: "SYS-WEB", ExpectedRevision: &rev})
	f.http(t, op, "POST", path, string(delForbidden), 403)
	delConflict, _ := json.Marshal(businessInventoryRequest{Action: "delete", AssetID: "SYS-WEB", ExpectedRevision: &wrongRev})
	f.http(t, f.admin, "POST", path, string(delConflict), 409)
	delMissing, _ := json.Marshal(businessInventoryRequest{Action: "delete", AssetID: "SYS-NONE", ExpectedRevision: &rev})
	f.http(t, f.admin, "POST", path, string(delMissing), 404)
	delOK, _ := json.Marshal(businessInventoryRequest{Action: "delete", AssetID: "SYS-WEB", ExpectedRevision: &rev})
	f.http(t, f.admin, "POST", path, string(delOK), 200)
	if len(get(f.admin)) != 0 {
		t.Fatal("deleted system still listed")
	}
}

func TestMigrateLegacyCatalogWebsitesToBusinessSystems(t *testing.T) {
	ctx := context.Background()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: "web-1"}); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:portal",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: now,
			System: mongoBusinessSystemDetail{
				AssetID:  "portal",
				Name:     "门户系统",
				Owner:    "ops",
				Active:   true,
				Revision: 1,
				Websites: []inventoryBusinessWebsite{},
			},
		},
		mongoResourceCatalogDoc{
			ID:        "inventory_resource_catalog:w-linked",
			Kind:      "inventory_resource_catalog",
			Status:    "bound",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "ops", Instance: "web-1"},
			Catalog: mongoResourceCatalogRecord{
				ID:          "w-linked",
				Kind:        "website",
				Cluster:     "ops",
				Instance:    "web-1",
				CreatedBy:   "admin",
				Name:        "门户首页",
				Environment: "prod",
				DetailsJSON: `{"scheme":"https","domain":"portal.example.edu","path":"/","system_id":"portal"}`,
				IdentityKey: "w-linked",
				Revision:    1,
			},
		},
		mongoResourceCatalogDoc{
			ID:        "inventory_resource_catalog:w-standalone",
			Kind:      "inventory_resource_catalog",
			Status:    "bound",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "ops", Instance: "web-1"},
			Catalog: mongoResourceCatalogRecord{
				ID:          "w-standalone",
				Kind:        "website",
				Cluster:     "ops",
				Instance:    "web-1",
				CreatedBy:   "admin",
				Name:        "招生网",
				Environment: "prod",
				DetailsJSON: `{"scheme":"https","domain":"admissions.example.edu","path":"/"}`,
				IdentityKey: "w-standalone",
				Revision:    1,
			},
		},
		mongoResourceCatalogDoc{
			ID:        "inventory_resource_catalog:db-keep",
			Kind:      "inventory_resource_catalog",
			Status:    "bound",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "ops", Instance: "web-1"},
			Catalog: mongoResourceCatalogRecord{
				ID:          "db-keep",
				Kind:        "database",
				Cluster:     "ops",
				Instance:    "web-1",
				CreatedBy:   "admin",
				Name:        "业务库",
				Environment: "prod",
				DetailsJSON: `{"engine":"PostgreSQL","host":"pg.internal","port":"5432","database":"app"}`,
				IdentityKey: "db-keep",
				Revision:    1,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := migrateMongoCatalogWebsitesToBusinessSystems(t.Context(), f.store.MongoGatewayStore); err != nil {
		t.Fatal(err)
	}
	if err := migrateMongoCatalogWebsitesToBusinessSystems(t.Context(), f.store.MongoGatewayStore); err != nil {
		t.Fatalf("second migration run not idempotent: %v", err)
	}
	remainingWebsites, err := f.store.Collection("assets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "inventory_resource_catalog"},
		{Key: "catalog.kind", Value: "website"},
	})
	if err != nil || remainingWebsites != 0 {
		t.Fatalf("legacy website rows still present: count=%d err=%v", remainingWebsites, err)
	}
	remainingDBs, err := f.store.Collection("assets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "inventory_resource_catalog"},
		{Key: "catalog.kind", Value: "database"},
	})
	if err != nil || remainingDBs != 1 {
		t.Fatalf("non-website catalog rows changed: count=%d err=%v", remainingDBs, err)
	}
	var res struct {
		Systems []inventoryBusinessSystem `json:"systems"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/assets/systems", "", 200), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Systems) != 2 {
		t.Fatalf("expected 2 systems after migration, got %+v", res.Systems)
	}
	byID := map[string]inventoryBusinessSystem{}
	for _, s := range res.Systems {
		byID[s.AssetID] = s
	}
	if len(byID["portal"].Websites) != 1 || byID["portal"].Websites[0].Domain != "portal.example.edu" {
		t.Fatalf("portal did not absorb linked website: %+v", byID["portal"])
	}
	var standaloneWebsites int
	for _, s := range res.Systems {
		if s.AssetID != "portal" && len(s.Websites) == 1 && s.Websites[0].Domain == "admissions.example.edu" {
			standaloneWebsites++
		}
	}
	if standaloneWebsites != 1 {
		t.Fatalf("standalone website system not created cleanly: %+v", res.Systems)
	}
}
