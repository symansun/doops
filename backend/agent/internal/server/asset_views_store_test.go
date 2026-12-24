package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

var (
	_ assetDashboardStore = (*MongoGatewayStore)(nil)
	_ assetTopologyStore  = (*MongoGatewayStore)(nil)
	_ assetCoverageStore  = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoAssetViewsAndCoverageFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_1"}
	req := httptest.NewRequest(http.MethodGet, "/v1/assets/coverage", nil)

	if _, err := nilStore.AssetDashboard(ctx, auth); err == nil {
		t.Fatal("nil AssetDashboard must fail closed")
	}
	if _, err := nilStore.ReadAssetTopology(ctx, auth, ""); err == nil {
		t.Fatal("nil ReadAssetTopology must fail closed")
	}
	if _, err := nilStore.CurrentRuntimeStamp(ctx, auth, runtimeKey{}); err == nil {
		t.Fatal("nil CurrentRuntimeStamp must fail closed")
	}
	if err := nilStore.CommitRuntimeAction(ctx, auth, runtimeRequest{}, runtimeStamp{}, nil, "", 0); err == nil {
		t.Fatal("nil CommitRuntimeAction must fail closed")
	}
	if _, err := nilStore.RunCoverageTransaction(req, auth, url.Values{}, coverageRequest{}, 0, nil); err == nil {
		t.Fatal("nil RunCoverageTransaction must fail closed")
	}

	empty := &MongoGatewayStore{}
	if _, err := empty.AssetDashboard(ctx, auth); err == nil {
		t.Fatal("empty AssetDashboard must fail closed")
	}
	if _, err := empty.ReadAssetTopology(ctx, auth, ""); err == nil {
		t.Fatal("empty ReadAssetTopology must fail closed")
	}
	if _, err := empty.CurrentRuntimeStamp(ctx, auth, runtimeKey{}); err == nil {
		t.Fatal("empty CurrentRuntimeStamp must fail closed")
	}
	if err := empty.CommitRuntimeAction(ctx, auth, runtimeRequest{}, runtimeStamp{}, nil, "", 0); err == nil {
		t.Fatal("empty CommitRuntimeAction must fail closed")
	}
	if _, err := empty.RunCoverageTransaction(req, auth, url.Values{}, coverageRequest{}, 0, nil); err == nil {
		t.Fatal("empty RunCoverageTransaction must fail closed")
	}
}

func TestGatewayMongoAssetViewsAndCoverageIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "views-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "prod-east",
		Instance:    "admin",
		Generation:  5,
		ConnectedAt: now,
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}

	if err := store.MutateClusterProfile(ctx, adminAuth, "create", clusterProfile{
		ID:          "k-zy",
		Name:        "ProdEast Cluster",
		Environment: "prod",
		Contact:     "ops@example.edu",
	}, "", "", ""); err != nil {
		t.Fatalf("MutateClusterProfile: %v", err)
	}
	if err := store.AuthorizeClusterImport(ctx, adminAuth, inventoryRequest{
		Action:   "import",
		Cluster:  "prod-east",
		Instance: "admin",
		AssetID:  "k-zy",
		Name:     "ProdEast Cluster",
	}); err != nil {
		t.Fatalf("AuthorizeClusterImport: %v", err)
	}
	if _, err := store.CommitClusterImport(ctx, adminAuth, inventoryRequest{
		Action:   "import",
		Cluster:  "prod-east",
		Instance: "admin",
		AssetID:  "k-zy",
		Name:     "ProdEast Cluster",
	}, 5, []inventoryNamespace{
		{Name: "doops", UID: "uid-doops"},
	}, 0); err != nil {
		t.Fatalf("CommitClusterImport: %v", err)
	}

	activeTrue := true
	if _, err := store.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "b-portal",
			Name:    "Portal",
			Owner:   "Team",
			Active:  &activeTrue,
			Deployments: []inventoryBusinessDeployment{{
				Cluster:     "prod-east",
				Instance:    "admin",
				Namespace:   "doops",
				Application: "portal-web",
			}},
		},
	}, nil); err != nil {
		t.Fatalf("PostBusinessInventory create: %v", err)
	}
	if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action: "create",
		Machine: &machineInventoryInput{
			AssetID:  "h-node-1",
			Name:     "node-1",
			Kind:     "physical",
			Address:  "10.0.0.11",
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
			NodeName:  "node-1",
			MachineID: "h-node-1",
		},
	}, true); err != nil {
		t.Fatalf("ChangeNodeLink: %v", err)
	}

	dash, err := store.AssetDashboard(ctx, adminAuth)
	if err != nil {
		t.Fatalf("AssetDashboard: %v", err)
	}
	if dash.Systems != 1 || dash.Machines != 1 || len(dash.Clusters) != 1 || dash.Clusters[0].Machines != 1 {
		t.Fatalf("unexpected dashboard: %+v", dash)
	}

	rKey := runtimeKey{AssetID: "k-zy", Cluster: "prod-east", Instance: "admin", Namespace: "doops"}
	stamp, err := store.CurrentRuntimeStamp(ctx, adminAuth, rKey)
	if err != nil {
		t.Fatalf("CurrentRuntimeStamp: %v", err)
	}
	objects := map[string]runtimeObject{
		"uid-deploy-1": {UID: "uid-deploy-1", Kind: "Deployment", Name: "portal-web"},
	}
	if err := store.CommitRuntimeAction(ctx, adminAuth, runtimeRequest{
		runtimeKey: rKey,
		Action:     "collect",
	}, stamp, objects, "rev-1", 0); err != nil {
		t.Fatalf("CommitRuntimeAction collect: %v", err)
	}

	stamp2, err := store.CurrentRuntimeStamp(ctx, adminAuth, rKey)
	if err != nil {
		t.Fatalf("CurrentRuntimeStamp after collect: %v", err)
	}
	if stamp2.Revision != "rev-1" {
		t.Fatalf("expected revision rev-1, got %+v", stamp2)
	}
	if err := store.CommitRuntimeAction(ctx, adminAuth, runtimeRequest{
		runtimeKey:  rKey,
		Action:      "bind",
		Application: "portal-web",
		Workload:    "uid-deploy-1",
		Revision:    "rev-1",
	}, stamp2, nil, "", 0); err != nil {
		t.Fatalf("CommitRuntimeAction bind: %v", err)
	}

	topo, err := store.ReadAssetTopology(ctx, adminAuth, "")
	if err != nil {
		t.Fatalf("ReadAssetTopology: %v", err)
	}
	if !topo.CanBind || len(topo.Nodes) == 0 || len(topo.Runtime) != 1 || len(topo.Runtime[0].Bindings) != 1 {
		t.Fatalf("unexpected topology: %+v", topo)
	}

	if err := store.CommitRuntimeAction(ctx, adminAuth, runtimeRequest{
		runtimeKey:  rKey,
		Action:      "unbind",
		Application: "portal-web",
		Workload:    "uid-deploy-1",
		Revision:    "rev-1",
	}, stamp2, nil, "", 0); err != nil {
		t.Fatalf("CommitRuntimeAction unbind: %v", err)
	}

	clusterID := "k-zy"
	saveReq := httptest.NewRequest(http.MethodPost, "/v1/assets/coverage", nil)
	saved, err := store.RunCoverageTransaction(saveReq, adminAuth, url.Values{}, coverageRequest{
		ClusterID:        &clusterID,
		Action:           "save_register",
		ExpectedRevision: new(int64),
		Register: &coverageRegister{
			Document: "doc-1",
			Entries: []coverageEntry{
				{Kind: "machines", AssetID: "h-node-1", Name: "node-1", Source: coverageTarget{Cluster: "prod-east", Instance: "admin"}},
			},
		},
	}, 0, nil)
	if err != nil {
		t.Fatalf("RunCoverageTransaction save_register: %v", err)
	}
	if saved.RegisterRevision != 1 {
		t.Fatalf("expected register revision 1, got %d", saved.RegisterRevision)
	}

	activeFalse := false
	rev1 := int64(1)
	deactReq := httptest.NewRequest(http.MethodPost, "/v1/assets/coverage", nil)
	deact, err := store.RunCoverageTransaction(deactReq, adminAuth, url.Values{}, coverageRequest{
		Action:           "set_machine_active",
		MachineID:        "h-node-1",
		Active:           &activeFalse,
		ExpectedRevision: &rev1,
	}, 0, nil)
	if err != nil {
		t.Fatalf("RunCoverageTransaction set_machine_active: %v", err)
	}
	if len(deact.Lifecycle) != 1 || deact.Lifecycle[0].Active {
		t.Fatalf("expected machine inactive in lifecycle, got %+v", deact.Lifecycle)
	}

	freezeReq := httptest.NewRequest(http.MethodPost, "/v1/assets/coverage", nil)
	frozen, err := store.RunCoverageTransaction(freezeReq, adminAuth, url.Values{}, coverageRequest{
		Action: "freeze",
	}, 0, nil)
	if err != nil {
		t.Fatalf("RunCoverageTransaction freeze: %v", err)
	}
	if frozen.State != "frozen" || len(frozen.Baselines) != 1 {
		t.Fatalf("expected frozen baseline, got %+v", frozen)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/v1/assets/coverage", nil)
	readBack, err := store.RunCoverageTransaction(getReq, adminAuth, url.Values{}, coverageRequest{}, 0, nil)
	if err != nil {
		t.Fatalf("RunCoverageTransaction GET: %v", err)
	}
	if len(readBack.Baselines) != 1 || len(readBack.Metrics) == 0 {
		t.Fatalf("unexpected coverage GET result: %+v", readBack)
	}
}
