package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAssetTopologyHTTPVisibleEvidenceAndRevocation(t *testing.T) {
	const path = "/v1/assets/topology"
	ctx := context.Background()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	f.http(t, CreatedToken{}, "GET", path, "", 401)
	f.http(t, f.admin, "DELETE", path, "", 405)
	f.http(t, f.admin, "GET", path, "", 200)
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:dev/agent-a", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2026-11-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Source: mongoClusterInventorySourceRecord{Cluster: "dev", Instance: "agent-a", AssetID: "east", Name: "East", Scope: "list_pods", VerifiedAt: "2026-11-01T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:dev/agent-b", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2026-11-02T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-b"},
			Source: mongoClusterInventorySourceRecord{Cluster: "dev", Instance: "agent-b", AssetID: "east", Name: "East", Scope: "list_pods", VerifiedAt: "2026-11-02T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:dev/west-only", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2026-11-03T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "west-only"},
			Source: mongoClusterInventorySourceRecord{Cluster: "dev", Instance: "west-only", AssetID: "west", Name: "West", Scope: "list_pods", VerifiedAt: "2026-11-03T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:hidden-host", Kind: "inventory_machine", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-b"},
			Machine: mongoMachineAssetRecord{AssetID: "hidden-host", Name: "restricted host", Kind: "physical", Cluster: "dev", Instance: "agent-b", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:standalone", Kind: "inventory_machine", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			Machine: mongoMachineAssetRecord{AssetID: "standalone", Name: "independent machine", Kind: "physical", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:other-machine", Kind: "inventory_machine", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "dev", Instance: "west-only"},
			Machine: mongoMachineAssetRecord{AssetID: "other-machine", Name: "West", Kind: "physical", Cluster: "dev", Instance: "west-only", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:vm", Kind: "inventory_machine", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Machine: mongoMachineAssetRecord{AssetID: "vm", Name: "authorized VM", Kind: "vm", HostAssetID: "hidden-host", Cluster: "dev", Instance: "agent-a", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:dev/agent-a:linked-node", Kind: "inventory_node_link", UpdatedAt: "2026-11-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Link:   mongoNodeLinkRecord{Cluster: "dev", Instance: "agent-a", NodeName: "linked-node", MachineID: "vm"},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:dev/agent-a:node-hidden-endpoint", Kind: "inventory_node_link", UpdatedAt: "2026-11-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Link:   mongoNodeLinkRecord{Cluster: "dev", Instance: "agent-a", NodeName: "node-hidden-endpoint", MachineID: "hidden-host"},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:dev/agent-b:node-hidden-source", Kind: "inventory_node_link", UpdatedAt: "2026-11-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-b"},
			Link:   mongoNodeLinkRecord{Cluster: "dev", Instance: "agent-b", NodeName: "node-hidden-source", MachineID: "vm"},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:sys", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "sys", Name: "Orders", Owner: "Ops", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:sys-b", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "sys-b", Name: "Billing", Owner: "Ops", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:sys-west", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2026-11-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "sys-west", Name: "West App", Owner: "Ops", Active: true, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys:dev/agent-a:orders:order-api:shared-db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2026-11-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys", Cluster: "dev", Instance: "agent-a", Namespace: "orders", Application: "order-api", DatabaseName: "shared-db", VerifiedAt: "2026-11-01T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys:dev/agent-b:orders:order-api:shared-db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2026-11-02T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-b"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys", Cluster: "dev", Instance: "agent-b", Namespace: "orders", Application: "order-api", DatabaseName: "shared-db", VerifiedAt: "2026-11-02T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys-b:dev/agent-b:billing:billing-api:shared-db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2026-11-02T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-b"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-b", Cluster: "dev", Instance: "agent-b", Namespace: "billing", Application: "billing-api", DatabaseName: "shared-db", VerifiedAt: "2026-11-02T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys-west:dev/west-only:orders:order-api:shared-db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2026-11-03T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "dev", Instance: "west-only"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-west", Cluster: "dev", Instance: "west-only", Namespace: "orders", Application: "order-api", DatabaseName: "shared-db", VerifiedAt: "2026-11-03T00:00:00Z", VerifiedBy: "tester"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys:dev/agent-a:orders:unverified-app:unverified-db", Kind: "inventory_business_deployment", Status: "pending", UpdatedAt: "2026-11-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "dev", Instance: "agent-a"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys", Cluster: "dev", Instance: "agent-a", Namespace: "orders", Application: "unverified-app", DatabaseName: "unverified-db", VerifiedAt: "", VerifiedBy: "tester"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	read := func(token CreatedToken, query string) (assetTopology, string) {
		t.Helper()
		wire := f.http(t, token, "GET", path+query, "", 200)
		var g assetTopology
		if err := json.Unmarshal(wire, &g); err != nil || g.Nodes == nil || g.Edges == nil {
			t.Fatalf("invalid graph: %s, %v", wire, err)
		}
		ids := map[string]bool{}
		for _, n := range g.Nodes {
			if ids[n.ID] {
				t.Fatal("duplicate", n.ID)
			}
			ids[n.ID] = true
		}
		for _, e := range g.Edges {
			if !ids[e.From] || !ids[e.To] || len(e.Evidence) == 0 {
				t.Fatal("dangling or unattributed edge", e)
			}
		}
		return g, string(wire)
	}
	dependencies := func(g assetTopology, scope string) map[string][]topologyEvidence {
		t.Helper()
		got := map[string][]topologyEvidence{}
		for _, e := range g.Edges {
			if e.Kind == "uses" && e.To == topologyID("database", "cluster", scope, "shared-db") {
				got[e.From] = e.Evidence
			}
		}
		return got
	}
	assertAbsent := func(body string, values ...string) {
		t.Helper()
		for _, v := range values {
			if strings.Contains(body, v) {
				t.Fatalf("response exposed %q", v)
			}
		}
	}
	platform, wire := read(f.admin, "")
	if !strings.Contains(wire, "standalone") || len(dependencies(platform, "west")) != 1 {
		t.Fatal("admin missing isolated machine or independent cluster database")
	}
	assertAbsent(wire, "unverified-app", "unverified-db")
	for _, q := range []string{"?cluster_id=", "?cluster_id=east&cluster_id=west", "?scope=east", "?cluster_id=%ZZ"} {
		f.http(t, f.admin, "GET", path+q, "", 400)
	}
	operator := f.user(t, "topology-reader", ScopeGrant{Cluster: "dev", Instance: "agent-a"})
	auth, err := f.store.VerifyUserToken(operator.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.GrantUser(auth.UserID, ScopeGrant{Cluster: "dev", Instance: "agent-b"}); err != nil {
		t.Fatal(err)
	}
	first, wire := read(operator, "?cluster_id=east")
	before := dependencies(first, "east")
	order := topologyID("application", "cluster", "east", "orders", "order-api")
	if len(before) != 2 || len(before[order]) != 2 || !strings.Contains(wire, "hosted_on") || !strings.Contains(wire, "maps_to") {
		t.Fatal("expected both authorized dependencies, providers and physical relations", wire)
	}
	assertAbsent(wire, "west-only", "standalone", "unverified")
	unknown := f.http(t, operator, "GET", path+"?cluster_id=unknown", "", 404)
	private := f.http(t, operator, "GET", path+"?cluster_id=west", "", 404)
	if string(private) != string(unknown) {
		t.Fatal("cluster existence oracle")
	}
	if _, err = f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: auth.UserID},
		{Key: "grant.instance", Value: "agent-b"},
	}); err != nil {
		t.Fatal(err)
	}
	second, wire := read(operator, "?cluster_id=east")
	after := dependencies(second, "east")
	if len(after) != 1 || len(after[order]) != 1 || after[order][0].Instance != "agent-a" {
		t.Fatal("unexpected dependencies after revocation", after)
	}
	assertAbsent(wire, "agent-b", "billing", "sys-b", "hidden-host", "node-hidden-endpoint", "node-hidden-source", "hosted_on", "2026-11-02", "standalone")
	if !strings.Contains(wire, "linked-node") {
		t.Fatal("authorized Node mapping removed")
	}
	if _, err = f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: auth.UserID},
	}); err != nil {
		t.Fatal(err)
	}
	empty, _ := read(operator, "")
	if len(empty.Nodes) != 0 || len(empty.Edges) != 0 {
		t.Fatal("nonempty graph after all grants revoked")
	}
	f.http(t, operator, "GET", path+"?cluster_id=east", "", 404)
}
