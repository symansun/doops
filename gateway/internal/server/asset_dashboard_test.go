package server

import (
	"context"
	"encoding/json"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAssetDashboardUsesVisibleClusterIdentity(t *testing.T) {
	ctx := context.Background()
	f := newNodeLinkFixture(t)
	// Different Agent routes lead to the same cluster, namespace and business system.
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoClusterNamespaceDoc{
			ID:        "cluster_inventory_namespace:agents/one:shared",
			Kind:      "cluster_inventory_namespace",
			Status:    "verified",
			UpdatedAt: "2026-11-19T02:00:00Z",
			Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "one"},
			Namespace: mongoClusterInventoryNamespaceRecord{Cluster: "agents", Instance: "one", Name: "shared", VerifiedAt: "2026-11-19T02:00:00Z", VerifiedBy: "tester", Scope: "list_pods"},
		},
		mongoClusterNamespaceDoc{
			ID:        "cluster_inventory_namespace:agents/two:shared",
			Kind:      "cluster_inventory_namespace",
			Status:    "verified",
			UpdatedAt: "2026-11-19T02:00:00Z",
			Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "two"},
			Namespace: mongoClusterInventoryNamespaceRecord{Cluster: "agents", Instance: "two", Name: "shared", VerifiedAt: "2026-11-19T02:00:00Z", VerifiedBy: "tester", Scope: "list_pods"},
		},
		mongoNodeLinkDoc{
			ID:        "inventory_node_link:agents/one:node-a",
			Kind:      "inventory_node_link",
			UpdatedAt: "2026-11-19T02:00:00Z",
			Target:    mongoResourceCatalogTarget{Cluster: "agents", Instance: "one"},
			Link:      mongoNodeLinkRecord{Cluster: "agents", Instance: "one", NodeName: "node-a", MachineID: "vm-a"},
		},
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:shared",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: "2026-11-19T02:00:00Z",
			System:    mongoBusinessSystemDetail{AssetID: "shared", Name: "Shared", Owner: "ops", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:retired",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: "2026-11-19T02:00:00Z",
			System:    mongoBusinessSystemDetail{AssetID: "retired", Name: "Retired", Owner: "ops", Active: false, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID:         "inventory_business_deployment:shared:agents/one:shared:workload:",
			Kind:       "inventory_business_deployment",
			Status:     "verified",
			UpdatedAt:  "2026-11-19T02:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "agents", Instance: "one"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "shared", Cluster: "agents", Instance: "one", Namespace: "shared", Application: "workload", VerifiedAt: "2026-11-19T02:00:00Z", VerifiedBy: "tester"},
		},
		mongoBusinessDeploymentDoc{
			ID:         "inventory_business_deployment:shared:agents/two:shared:workload:",
			Kind:       "inventory_business_deployment",
			Status:     "verified",
			UpdatedAt:  "2026-11-19T02:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "agents", Instance: "two"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "shared", Cluster: "agents", Instance: "two", Namespace: "shared", Application: "workload", VerifiedAt: "2026-11-19T02:00:00Z", VerifiedBy: "tester"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	read := func(token CreatedToken) assetDashboard {
		t.Helper()
		raw := f.http(t, token, "GET", "/v1/assets/dashboard", "", 200)
		var d assetDashboard
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	admin := read(f.admin)
	if len(admin.Clusters) != 1 || admin.Machines != 2 || admin.Systems != 1 || len(admin.Unassigned) != 1 {
		t.Fatalf("incorrect platform counts: %+v", admin)
	}
	c := admin.Clusters[0]
	if c.Sources != 2 || c.Namespaces != 1 || c.Machines != 1 || c.Systems != 1 {
		t.Fatalf("incorrect cluster counts: %+v", c)
	}
	viewer := f.user(t, "dashboard-reader", ScopeGrant{Cluster: "agents", Instance: "one"})
	d := read(viewer)
	if len(d.Clusters) != 1 || d.Clusters[0].Sources != 1 || d.Clusters[0].Machines != 0 || d.Systems != 1 || len(d.Unassigned) != 0 {
		t.Fatalf("unexpected restricted counts: %+v", d)
	}
	u, err := f.store.VerifyUserToken(viewer.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: u.UserID},
	}); err != nil {
		t.Fatal(err)
	}
	d = read(viewer)
	if len(d.Clusters) != 0 || d.Systems != 0 || d.Machines != 0 {
		t.Fatalf("revoked scope returned assets: %+v", d)
	}
}
