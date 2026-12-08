package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

var (
	_ resourceCatalogStore   = (*MongoGatewayStore)(nil)
	_ agentResourceSyncStore = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoAssetCatalogAndResourceSyncFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore

	if _, err := nilStore.ListCatalogRows(ctx, TokenAuth{UserID: "usr_1"}, "website", nil); err == nil {
		t.Fatal("nil MongoGatewayStore ListCatalogRows must fail closed")
	}
	if err := nilStore.MutateCatalogRow(ctx, TokenAuth{UserID: "usr_1"}, "create", catalogRow{ID: "cat_1", Kind: "website"}, catalogStoredValues{}, "k1"); err == nil {
		t.Fatal("nil MongoGatewayStore MutateCatalogRow must fail closed")
	}
	if got, err := nilStore.QueryCatalogDetailsForTarget(ctx, "zheyin", "admin", []string{"website"}); err != nil || got != nil {
		t.Fatalf("nil MongoGatewayStore QueryCatalogDetailsForTarget = (%v, %v), want (nil, nil)", got, err)
	}
	if nilStore.AgentResourceSyncReady(ctx) {
		t.Fatal("nil MongoGatewayStore AgentResourceSyncReady must return false")
	}
	if _, err := nilStore.ReconcileAgentResources(ctx, &GatewayAgent{Cluster: "zheyin", Instance: "admin"}, nil, ""); !errors.Is(err, errResourceSyncMigration) {
		t.Fatalf("nil MongoGatewayStore ReconcileAgentResources = %v, want %v", err, errResourceSyncMigration)
	}
	if err := nilStore.SaveAgentResourceApplied(ctx, &GatewayAgent{Cluster: "zheyin", Instance: "admin"}, 1); !errors.Is(err, errResourceSyncMigration) {
		t.Fatalf("nil MongoGatewayStore SaveAgentResourceApplied = %v, want %v", err, errResourceSyncMigration)
	}
	if err := nilStore.RegisterObservedResource(ctx, TokenAuth{UserID: "usr_1"}, "zheyin", "admin", "cluster/current"); !errors.Is(err, errResourceSyncMigration) {
		t.Fatalf("nil MongoGatewayStore RegisterObservedResource = %v, want %v", err, errResourceSyncMigration)
	}
	if _, err := nilStore.ReadTargetManifest(ctx, "zheyin", "admin"); !errors.Is(err, errResourceSyncMigration) {
		t.Fatalf("nil MongoGatewayStore ReadTargetManifest = %v, want %v", err, errResourceSyncMigration)
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.ListCatalogRows(ctx, TokenAuth{UserID: "usr_1"}, "website", nil); err == nil {
		t.Fatal("empty MongoGatewayStore ListCatalogRows must fail closed")
	}
	if emptyStore.AgentResourceSyncReady(ctx) {
		t.Fatal("empty MongoGatewayStore AgentResourceSyncReady must return false")
	}
	if err := emptyStore.SaveAgentResourceApplied(ctx, &GatewayAgent{Cluster: "zheyin", Instance: "admin"}, 1); !errors.Is(err, errResourceSyncMigration) {
		t.Fatalf("empty MongoGatewayStore SaveAgentResourceApplied = %v, want %v", err, errResourceSyncMigration)
	}
}

func assertCatalogProblemCode(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	var p machineInventoryProblem
	if !errors.As(err, &p) {
		t.Fatalf("err = %v, want machineInventoryProblem(%d, %q)", err, wantStatus, wantCode)
	}
	if p.status != wantStatus || p.code != wantCode {
		t.Fatalf("problem = (%d, %q), want (%d, %q)", p.status, p.code, wantStatus, wantCode)
	}
}

func TestGatewayMongoAssetCatalogAndResourceSyncIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "cat-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	op, err := store.CreateUserWithPassword(CreateUserRequest{Name: "cat-op", Password: "OperCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser op: %v", err)
	}
	if err := store.GrantUser(op.ID, ScopeGrant{Cluster: "zheyin", Instance: "admin"}); err != nil {
		t.Fatalf("GrantUser op: %v", err)
	}

	agent := &GatewayAgent{
		Cluster:           "zheyin",
		Instance:          "admin",
		Generation:        7,
		ConnectedAt:       now,
		AgentResourceSync: true,
	}
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:      agent.Cluster,
		Instance:     agent.Instance,
		Generation:   agent.Generation,
		ConnectedAt:  agent.ConnectedAt,
		LastSeen:     agent.ConnectedAt,
		resourceSync: true,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}

	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}
	opAuth := TokenAuth{Kind: TokenKindUser, UserID: op.ID}

	// Create personal pending website entries for two different users with identical identity (allowed).
	siteRow := catalogRow{
		ID:          "site_op_1",
		Kind:        "website",
		Name:        "Portal",
		Environment: "prod",
		Details: map[string]string{
			"scheme": "https",
			"domain": "portal.example.edu",
			"path":   "/",
		},
	}
	storedSite, ok := catalogStoredValuesForWrite(siteRow, nil)
	if !ok {
		t.Fatal("catalogStoredValuesForWrite site failed")
	}
	siteIDKey, ok := catalogIdentity(siteRow)
	if !ok {
		t.Fatal("catalogIdentity site failed")
	}
	if err := store.MutateCatalogRow(ctx, opAuth, "create", siteRow, storedSite, siteIDKey); err != nil {
		t.Fatalf("MutateCatalogRow create pending op: %v", err)
	}
	adminPending := siteRow
	adminPending.ID = "site_admin_1"
	if err := store.MutateCatalogRow(ctx, adminAuth, "create", adminPending, storedSite, siteIDKey); err != nil {
		t.Fatalf("MutateCatalogRow create pending admin: %v", err)
	}
	// Duplicate pending identity for the same user fails with 409 asset_identity_exists.
	dupPending := siteRow
	dupPending.ID = "site_op_dup"
	assertCatalogProblemCode(t, store.MutateCatalogRow(ctx, opAuth, "create", dupPending, storedSite, siteIDKey), http.StatusConflict, "asset_identity_exists")

	// Bind site_op_1 to zheyin/admin and verify QueryCatalogDetailsForTarget.
	boundSite := siteRow
	boundSite.Cluster = "zheyin"
	boundSite.Instance = "admin"
	boundSite.Revision = 1
	if err := store.MutateCatalogRow(ctx, opAuth, "update", boundSite, storedSite, siteIDKey); err != nil {
		t.Fatalf("MutateCatalogRow bind target: %v", err)
	}
	// Cannot move bound asset to another target.
	movedSite := boundSite
	movedSite.Cluster = "other"
	movedSite.Revision = 2
	assertCatalogProblemCode(t, store.MutateCatalogRow(ctx, opAuth, "update", movedSite, storedSite, siteIDKey), http.StatusConflict, "asset_target_immutable")
	// Stale revision fails with 409 record_conflict.
	assertCatalogProblemCode(t, store.MutateCatalogRow(ctx, opAuth, "delete", boundSite, catalogStoredValues{}, ""), http.StatusConflict, "record_conflict")

	detailsByKind, err := store.QueryCatalogDetailsForTarget(ctx, "zheyin", "admin", []string{"website"})
	if err != nil || len(detailsByKind["website"]) != 1 || detailsByKind["website"][0]["domain"] != "portal.example.edu" {
		t.Fatalf("QueryCatalogDetailsForTarget = (%+v, %v)", detailsByKind, err)
	}
	opRows, err := store.ListCatalogRows(ctx, opAuth, "website", nil)
	if err != nil || len(opRows) != 1 || opRows[0].ID != "site_op_1" || opRows[0].Revision != 2 {
		t.Fatalf("ListCatalogRows op = (%+v, %v)", opRows, err)
	}

	// Reconcile agent observations, apply revision, and register observed cluster/namespace.
	snapshot := agentResourceSnapshot{
		Mode:                "kubernetes",
		KubernetesAvailable: true,
		Complete:            []string{"cluster", "namespace", "site"},
		Resources: []agentResourceObservation{
			{Kind: "cluster", Key: "current", Name: "zheyin", Identity: "uid-cluster-1"},
			{Kind: "namespace", Key: "doops", Name: "doops", Identity: "uid-ns-doops"},
			{Kind: "site", Key: "portal-example-edu", Name: "portal.example.edu", Identity: siteObservationIdentity("portal.example.edu")},
		},
	}
	snapshot.canonicalize()
	digest := agentResourceDigest(snapshot)
	status, err := store.ReconcileAgentResources(ctx, agent, &snapshot, digest)
	if err != nil {
		t.Fatalf("ReconcileAgentResources: %v", err)
	}
	if !status.Supported || status.Manifest.Revision == 0 {
		t.Fatalf("unexpected manifest status: %+v", status)
	}
	if err := store.SaveAgentResourceApplied(ctx, agent, status.Manifest.Revision); err != nil {
		t.Fatalf("SaveAgentResourceApplied: %v", err)
	}
	// Idempotent apply on same revision succeeds.
	if err := store.SaveAgentResourceApplied(ctx, agent, status.Manifest.Revision); err != nil {
		t.Fatalf("idempotent SaveAgentResourceApplied: %v", err)
	}

	if err := store.RegisterObservedResource(ctx, adminAuth, "zheyin", "admin", "cluster/current"); err != nil {
		t.Fatalf("RegisterObservedResource cluster: %v", err)
	}
	// Idempotent cluster register succeeds.
	if err := store.RegisterObservedResource(ctx, adminAuth, "zheyin", "admin", "cluster/current"); err != nil {
		t.Fatalf("idempotent RegisterObservedResource cluster: %v", err)
	}
	if err := store.RegisterObservedResource(ctx, adminAuth, "zheyin", "admin", "namespace/zheyin/doops"); err != nil {
		t.Fatalf("RegisterObservedResource namespace: %v", err)
	}

	readBack, err := store.ReadTargetManifest(ctx, "zheyin", "admin")
	if err != nil {
		t.Fatalf("ReadTargetManifest: %v", err)
	}
	if readBack.AppliedRevision == 0 || readBack.Manifest.Counts["cluster"] == 0 || readBack.Manifest.Counts["namespace"] == 0 || readBack.Manifest.Counts["site"] == 0 {
		t.Fatalf("ReadTargetManifest missing expected verified resources: %+v", readBack)
	}

	// Clean up test catalog doc.
	delSite := boundSite
	delSite.Revision = 2
	if err := store.MutateCatalogRow(ctx, opAuth, "delete", delSite, catalogStoredValues{}, ""); err != nil {
		t.Fatalf("MutateCatalogRow delete: %v", err)
	}
}
