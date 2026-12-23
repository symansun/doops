package server

import (
	"context"
	"net/url"
	"testing"
	"time"
)

var (
	_ clusterInventoryStore  = (*MongoGatewayStore)(nil)
	_ clusterProfileStore    = (*MongoGatewayStore)(nil)
	_ businessInventoryStore = (*MongoGatewayStore)(nil)
	_ nodeLinkStore          = (*MongoGatewayStore)(nil)
	_ machineDiagnosticStore = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoInventoryDomainsAndDiagnosticsFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore
	auth := TokenAuth{UserID: "usr_1"}

	if _, err := nilStore.ListInventoryClusters(ctx, auth); err == nil {
		t.Fatal("nil ListInventoryClusters must fail closed")
	}
	if err := nilStore.AuthorizeClusterImport(ctx, auth, inventoryRequest{Cluster: "c", Instance: "i"}); err == nil {
		t.Fatal("nil AuthorizeClusterImport must fail closed")
	}
	if _, err := nilStore.CommitClusterImport(ctx, auth, inventoryRequest{Cluster: "c", Instance: "i"}, 1, nil, 0); err == nil {
		t.Fatal("nil CommitClusterImport must fail closed")
	}
	if _, err := nilStore.ListClusterProfiles(ctx, auth); err == nil {
		t.Fatal("nil ListClusterProfiles must fail closed")
	}
	if err := nilStore.MutateClusterProfile(ctx, auth, "create", clusterProfile{ID: "k-1", Name: "c"}, "", "", ""); err == nil {
		t.Fatal("nil MutateClusterProfile must fail closed")
	}
	if _, err := nilStore.ListBusinessInventory(ctx, auth); err == nil {
		t.Fatal("nil ListBusinessInventory must fail closed")
	}
	if _, err := nilStore.PostBusinessInventory(ctx, auth, businessInventoryRequest{Action: "create"}, nil); err == nil {
		t.Fatal("nil PostBusinessInventory must fail closed")
	}
	if _, err := nilStore.ListNodeLinks(ctx, auth); err == nil {
		t.Fatal("nil ListNodeLinks must fail closed")
	}
	if err := nilStore.ChangeNodeLink(ctx, auth, nodeLinkRequest{Action: "bind"}, true); err == nil {
		t.Fatal("nil ChangeNodeLink must fail closed")
	}
	if _, err := nilStore.ReadMachineDiagnostic(ctx, auth, url.Values{}); err == nil {
		t.Fatal("nil ReadMachineDiagnostic must fail closed")
	}
	if _, err := nilStore.CheckDiagnosticTarget(ctx, auth, diagnosticRequest{}, nil); err == nil {
		t.Fatal("nil CheckDiagnosticTarget must fail closed")
	}
	if _, err := nilStore.PersistDiagnosticSample(ctx, auth, diagnosticRequest{}, nil, diagnosticBinding{}, "", diagnosticSample{}, 0); err == nil {
		t.Fatal("nil PersistDiagnosticSample must fail closed")
	}

	empty := &MongoGatewayStore{}
	if _, err := empty.ListInventoryClusters(ctx, auth); err == nil {
		t.Fatal("empty ListInventoryClusters must fail closed")
	}
	if _, err := empty.ListBusinessInventory(ctx, auth); err == nil {
		t.Fatal("empty ListBusinessInventory must fail closed")
	}
	if _, err := empty.ReadMachineDiagnostic(ctx, auth, url.Values{}); err == nil {
		t.Fatal("empty ReadMachineDiagnostic must fail closed")
	}
}

func TestGatewayMongoInventoryDomainsAndDiagnosticsIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "invdom-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "prod-east",
		Instance:    "admin",
		Generation:  3,
		ConnectedAt: now,
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}

	// Create a cluster profile, commit cluster import, and verify listing + update.
	if err := store.MutateClusterProfile(ctx, adminAuth, "create", clusterProfile{
		ID:          "k-zy",
		Name:        "ProdEast Cluster",
		Environment: "prod",
		Contact:     "ops@example.edu",
	}, "", "", ""); err != nil {
		t.Fatalf("MutateClusterProfile create: %v", err)
	}
	profiles, err := store.ListClusterProfiles(ctx, adminAuth)
	if err != nil || len(profiles) != 1 || profiles[0].ID != "k-zy" {
		t.Fatalf("ListClusterProfiles = (%+v, %v)", profiles, err)
	}

	auditID, err := store.StartAudit(AuditEvent{
		UserID:   admin.ID,
		Username: admin.Name,
		Cluster:  "prod-east",
		Instance: "admin",
		Action:   GatewayAction("cluster_inventory:import"),
	})
	if err != nil {
		t.Fatalf("StartAudit: %v", err)
	}
	imported, err := store.CommitClusterImport(ctx, adminAuth, inventoryRequest{
		Action:   "import",
		Cluster:  "prod-east",
		Instance: "admin",
		AssetID:  "k-zy",
		Name:     "ProdEast Cluster",
	}, 3, []inventoryNamespace{
		{Name: "kube-system", UID: "uid-ks"},
		{Name: "doops", UID: "uid-doops"},
	}, auditID)
	if err != nil || len(imported.Namespaces) != 2 {
		t.Fatalf("CommitClusterImport = (%+v, %v)", imported, err)
	}
	clusters, err := store.ListInventoryClusters(ctx, adminAuth)
	if err != nil || len(clusters) != 1 || len(clusters[0].Namespaces) != 2 {
		t.Fatalf("ListInventoryClusters = (%+v, %v)", clusters, err)
	}

	// Create a machine and bind a manual node link.
	if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action: "create",
		Machine: &machineInventoryInput{
			AssetID:  "node-239",
			Name:     "Node 239",
			Kind:     "physical",
			Address:  "10.0.0.239",
			Cluster:  "prod-east",
			Instance: "admin",
		},
	}, nil); err != nil {
		t.Fatalf("PostMachineInventory create: %v", err)
	}
	if err := store.ChangeNodeLink(ctx, adminAuth, nodeLinkRequest{
		Action: "bind",
		nodeLinkKey: nodeLinkKey{
			AssetID:   "k-zy",
			Cluster:   "prod-east",
			Instance:  "admin",
			NodeName:  "node-239",
			MachineID: "node-239",
		},
	}, true); err != nil {
		t.Fatalf("ChangeNodeLink bind: %v", err)
	}
	links, err := store.ListNodeLinks(ctx, adminAuth)
	if err != nil || len(links) != 1 || links[0].NodeName != "node-239" {
		t.Fatalf("ListNodeLinks = (%+v, %v)", links, err)
	}

	// Create a business system with a deployment on prod-east/admin.
	activeTrue := true
	if _, err := store.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "sys-portal",
			Name:    "Portal",
			Owner:   "Team",
			Active:  &activeTrue,
			Deployments: []inventoryBusinessDeployment{{
				Cluster:     "prod-east",
				Instance:    "admin",
				Namespace:   "doops",
				Application: "portal-web",
				Database:    "portal_db",
			}},
		},
	}, nil); err != nil {
		t.Fatalf("PostBusinessInventory create: %v", err)
	}
	systems, err := store.ListBusinessInventory(ctx, adminAuth)
	if err != nil || len(systems) != 1 || len(systems[0].Deployments) != 1 {
		t.Fatalf("ListBusinessInventory = (%+v, %v)", systems, err)
	}

	// Diagnostic read with missing binding returns binding_missing cleanly.
	diagRes, err := store.ReadMachineDiagnostic(ctx, adminAuth, url.Values{
		"asset_id": {"node-239"},
		"cluster":  {"prod-east"},
		"instance": {"admin"},
		"range":    {"1h"},
	})
	if err != nil {
		t.Fatalf("ReadMachineDiagnostic: %v", err)
	}
	if gap := diagRes.(map[string]any)["gap"]; gap != "binding_missing" {
		t.Fatalf("ReadMachineDiagnostic gap = %v, want binding_missing", gap)
	}

	// Clean up node link and profile update.
	if err := store.ChangeNodeLink(ctx, adminAuth, nodeLinkRequest{
		Action: "unbind",
		nodeLinkKey: nodeLinkKey{
			AssetID:   "k-zy",
			Cluster:   "prod-east",
			Instance:  "admin",
			NodeName:  "node-239",
			MachineID: "node-239",
		},
	}, true); err != nil {
		t.Fatalf("ChangeNodeLink unbind: %v", err)
	}
}
