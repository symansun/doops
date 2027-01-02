package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const nodeLinksPath = "/v1/assets/node-links"

func newNodeLinkFixture(t *testing.T) *executionLifecycleFixture {
	t.Helper()
	ctx := context.Background()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	f.http(t, f.admin, "GET", nodeLinksPath, "", 200)
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{{Key: "kind", Value: "grant"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:vm-a",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: "fixture",
			Target:    mongoResourceCatalogTarget{Cluster: "hosts", Instance: "a"},
			Machine:   mongoMachineAssetRecord{AssetID: "vm-a", Name: "Same name", Kind: "vm", Cluster: "hosts", Instance: "a", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:vm-b",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: "fixture",
			Machine:   mongoMachineAssetRecord{AssetID: "vm-b", Name: "Same name", Kind: "vm", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoClusterSourceDoc{
			ID:        "cluster_inventory_source:agents/one",
			Kind:      "cluster_inventory_source",
			Status:    "verified",
			UpdatedAt: "fixture",
			Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "one"},
			Source:    mongoClusterInventorySourceRecord{Cluster: "agents", Instance: "one", AssetID: "k1", Name: "Cluster", Scope: "list_pods", VerifiedAt: "fixture", VerifiedBy: "fixture"},
		},
		mongoClusterSourceDoc{
			ID:        "cluster_inventory_source:agents/two",
			Kind:      "cluster_inventory_source",
			Status:    "verified",
			UpdatedAt: "fixture",
			Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "two"},
			Source:    mongoClusterInventorySourceRecord{Cluster: "agents", Instance: "two", AssetID: "k1", Name: "Cluster", Scope: "list_pods", VerifiedAt: "fixture", VerifiedBy: "fixture"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestInventoryNodeLinksBothGrantsAndExactSource(t *testing.T) {
	f := newNodeLinkFixture(t)
	req := `{"action":"bind","asset_id":"k1","cluster":"agents","instance":"one","machine_id":"vm-a","node_name":"worker-0.test"}`
	post := func(token CreatedToken, body string, status int) {
		t.Helper()
		f.http(t, token, "POST", nodeLinksPath, body, status)
	}
	read := func(token CreatedToken, want ...nodeLinkKey) {
		t.Helper()
		data := f.http(t, token, "GET", nodeLinksPath, "", 200)
		var list struct{ Links []inventoryNodeLink }
		if err := json.Unmarshal(data, &list); err != nil || list.Links == nil || len(list.Links) != len(want) {
			t.Fatalf("unexpected list %s", data)
		}
		// Assert the entire wire shape so empty responses cannot leak names, IDs or totals.
		links := make([]inventoryNodeLink, len(want))
		for i, k := range want {
			links[i] = inventoryNodeLink{k, "manual"}
		}
		expected, _ := json.Marshal(map[string]any{"links": links})
		if strings.TrimSpace(string(data)) != string(expected) {
			t.Fatalf("got %s want %s", data, expected)
		}
	}
	f.http(t, CreatedToken{}, "GET", nodeLinksPath, "", 401)
	f.http(t, f.admin, "DELETE", nodeLinksPath, "", 405)
	reader := f.user(t, "reader", ScopeGrant{Cluster: "hosts", Instance: "*"})
	sourceOnly := f.user(t, "source-only", ScopeGrant{Cluster: "*", Instance: "one"})
	post(reader, req, 403)
	post(f.admin, strings.Replace(req, "worker-0.test", "Worker-0.test", 1), 400)
	post(f.admin, strings.Replace(req, "worker-0.test", "worker-*", 1), 400)
	post(f.admin, strings.Replace(req, "k1", "other-asset", 1), 404)
	post(f.admin, strings.Replace(req, "vm-a", "absent", 1), 404)
	post(f.admin, strings.Replace(req, "one", "unimported", 1), 404)
	post(f.admin, strings.Replace(req, "{", `{"source":"verified",`, 1), 400)
	post(f.admin, req, 200)
	post(f.admin, req, 409)
	post(f.admin, strings.Replace(req, "vm-a", "vm-b", 1), 409)
	reverse := strings.Replace(req, `"bind"`, `"unbind"`, 1)
	post(f.admin, strings.Replace(reverse, "vm-a", "vm-b", 1), 404)
	post(f.admin, strings.NewReplacer(`"one"`, `"two"`, `"vm-a"`, `"vm-b"`).Replace(req), 200)
	a := nodeLinkKey{"k1", "agents", "one", "worker-0.test", "vm-a"}
	b := nodeLinkKey{"k1", "agents", "two", "worker-0.test", "vm-b"}
	read(f.admin, a, b)
	read(reader)
	read(sourceOnly)
	user, err := f.store.VerifyUserToken(reader.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(user.UserID, ScopeGrant{Cluster: "*", Instance: "one"}); err != nil {
		t.Fatal(err)
	}
	read(reader, a)
	ctx := context.Background()
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: user.UserID},
		{Key: "grant.cluster", Value: "hosts"},
	}); err != nil {
		t.Fatal(err)
	}
	read(reader)
	if err := f.store.GrantUser(user.UserID, ScopeGrant{Cluster: "*", Instance: "*"}); err != nil {
		t.Fatal(err)
	}
	read(reader, a) // */* does not expose the unbound machine associated with source two.
	post(reader, reverse, 403)
	post(f.admin, reverse, 200)
	read(f.admin, b)
	read(reader)
	adminAuth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	n, err := f.store.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: adminAuth.UserID},
	})
	if err != nil || n != 0 {
		t.Fatalf("admin acquired grants: %d, %v", n, err)
	}
	events, err := f.store.ListAuditFiltered(AuditFilter{
		Action:   "inventory:node:unbind",
		Status:   "success",
		Cluster:  "agents",
		Instance: "one",
		Limit:    100,
	})
	if err != nil {
		t.Fatal(err)
	}
	matchedAudit := 0
	for _, ev := range events {
		if strings.Contains(ev.CommandSummary, "machine_id=vm-a node_name=worker-0.test source=manual") {
			matchedAudit++
		}
	}
	if matchedAudit != 1 {
		t.Fatalf("missing unbind audit: %d", matchedAudit)
	}
}

func TestInventoryNodeLinksAtomicAuditAndConstraints(t *testing.T) {
	ctx := context.Background()
	f := newNodeLinkFixture(t)
	bind := `{"action":"bind","asset_id":"k1","cluster":"agents","instance":"one","machine_id":"vm-a","node_name":"node"}`
	unbind := strings.Replace(bind, `"bind"`, `"unbind"`, 1)
	count := func(want int64) {
		t.Helper()
		n, err := f.store.Collection("assets").CountDocuments(ctx, bson.D{{Key: "kind", Value: "inventory_node_link"}})
		if err != nil || n != want {
			t.Fatalf("links=%d want=%d err=%v", n, want, err)
		}
	}
	f.http(t, f.admin, "POST", nodeLinksPath, bind, 200)
	count(1)
	// Duplicate (cluster, instance, node_name) is rejected by unique index.
	if _, err := f.store.Collection("assets").InsertOne(ctx, mongoNodeLinkDoc{
		ID:        "inventory_node_link:dup",
		Kind:      "inventory_node_link",
		UpdatedAt: "fixture",
		Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "one"},
		Link:      mongoNodeLinkRecord{Cluster: "agents", Instance: "one", NodeName: "node", MachineID: "vm-b"},
	}); err == nil {
		t.Fatal("duplicate node link insert unexpectedly succeeded")
	}
	count(1)
	f.http(t, f.admin, "POST", nodeLinksPath, unbind, 200)
	count(0)
	// Concurrent binds on separate Gateway connections contend for the same source and name.
	other := reopenTestGatewayStore(t, f.store, false)
	defer other.Close()
	auth, err := other.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for i, store := range []*testMongoStore{f.store, other} {
		machine := []string{"vm-a", "vm-b"}[i]
		go func() {
			results <- store.ChangeNodeLink(t.Context(), auth, nodeLinkRequest{"bind", nodeLinkKey{"k1", "agents", "one", "node", machine}}, true)
		}()
	}
	success, conflict := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if nodeLinkProblem(err).status == http.StatusConflict {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("concurrent binds: success=%d conflict=%d", success, conflict)
	}
	count(1)
}
