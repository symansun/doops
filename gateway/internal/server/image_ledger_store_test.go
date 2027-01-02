package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoImageLedgerStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	ctx := context.Background()
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}

	if nilStore.imageLedgerTablesReady(ctx) {
		t.Fatal("nil MongoGatewayStore imageLedgerTablesReady must return false")
	}
	if _, _, err := nilStore.IngestImageDiscoveryResult(ctx, "prod-east", "edge-a", "run_1", &ImageDiscoveryPayload{}); err == nil {
		t.Fatal("nil MongoGatewayStore IngestImageDiscoveryResult must fail closed")
	}
	if env := nilStore.ResolveImageDiscoveryEnvForTarget(ctx, "prod-east", "edge-a"); env != nil {
		t.Fatal("nil MongoGatewayStore ResolveImageDiscoveryEnvForTarget must return nil")
	}
	if _, err := nilStore.QueryImageLedger(ctx, auth, imageLedgerFilter{}); err == nil {
		t.Fatal("nil MongoGatewayStore QueryImageLedger must fail closed")
	}
	if _, err := nilStore.GetImageRepositoryDetail(ctx, auth, "imgp_1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetImageRepositoryDetail must fail closed")
	}
	if _, err := nilStore.UpsertImageRegistry(ctx, auth, imageRegistryUpsertInput{Cluster: "prod-east", Instance: "edge-a"}); err == nil {
		t.Fatal("nil MongoGatewayStore UpsertImageRegistry must fail closed")
	}
	if err := nilStore.DeleteImageRegistry(ctx, auth, "imgr_1", true); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteImageRegistry must fail closed")
	}
	if err := nilStore.DeleteImageRepository(ctx, auth, "imgp_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteImageRepository must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if emptyStore.imageLedgerTablesReady(ctx) {
		t.Fatal("uninitialized MongoGatewayStore imageLedgerTablesReady must return false")
	}
	if _, err := emptyStore.QueryImageLedger(ctx, auth, imageLedgerFilter{}); err == nil {
		t.Fatal("uninitialized MongoGatewayStore QueryImageLedger must fail closed")
	}
}

func TestGatewayMongoImageLedgerDocBuilders(t *testing.T) {
	nowText := "2026-12-08T04:00:00Z"
	regDoc := buildMongoImageRegistryDoc(mongoImageRegistryRecord{
		ID:          "imgr_1",
		IdentityKey: imageRegistryIdentityKey("prod-east", "edge-a", "harbor.prod-east.invalid"),
		Cluster:     "prod-east",
		Instance:    "edge-a",
		Registry:    "harbor.prod-east.invalid",
		Name:        "ProdEast Harbor",
		EndpointURL: "https://harbor.prod-east.invalid",
		Provider:    "harbor",
		Enabled:     true,
		UpdatedAt:   nowText,
		Revision:    1,
	})
	rawReg, err := bson.MarshalExtJSON(regDoc, false, false)
	if err != nil {
		t.Fatalf("marshal registry doc: %v", err)
	}
	for _, want := range []string{`"kind":"inventory_image_registry"`, `"status":"enabled"`, `"harbor.prod-east.invalid"`} {
		if !strings.Contains(string(rawReg), want) {
			t.Fatalf("registry doc missing %s: %s", want, rawReg)
		}
	}

	repoDoc := buildMongoImageRepositoryDoc(mongoImageRepositoryRecord{
		ID:          "imgp_1",
		IdentityKey: imageRepoIdentityKey("prod-east", "edge-a", "harbor.prod-east.invalid", "doops/gateway"),
		Cluster:     "prod-east",
		Instance:    "edge-a",
		Registry:    "harbor.prod-east.invalid",
		Project:     "doops",
		Repository:  "doops/gateway",
		ImageName:   "gateway",
		LatestTag:   "v0.3.118",
		UpdatedAt:   nowText,
	})
	rawRepo, err := bson.MarshalExtJSON(repoDoc, false, false)
	if err != nil {
		t.Fatalf("marshal repository doc: %v", err)
	}
	for _, want := range []string{`"kind":"inventory_image_repository"`, `"status":"active"`, `"doops/gateway"`} {
		if !strings.Contains(string(rawRepo), want) {
			t.Fatalf("repository doc missing %s: %s", want, rawRepo)
		}
	}
}

func TestGatewayMongoImageLedgerLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	nowText := formatTime(now)

	if _, err := store.Collection("users").InsertMany(ctx, []any{
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "img-admin", PasswordHash: "h", CreatedAt: now}, false, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_op", Name: "img-op", PasswordHash: "h", CreatedAt: now}, false, false),
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoTargetGrantDoc("usr_op", "prod-east", "edge-a", now)); err != nil {
		t.Fatalf("seed target grant: %v", err)
	}

	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}
	opAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_op"}

	regID, err := store.UpsertImageRegistry(ctx, adminAuth, imageRegistryUpsertInput{
		IdentityKey: imageRegistryIdentityKey("prod-east", "edge-a", "harbor.prod-east.invalid"),
		Cluster:     "prod-east",
		Instance:    "edge-a",
		Registry:    "harbor.prod-east.invalid",
		Name:        "Primary Harbor",
		EndpointURL: "https://harbor.prod-east.invalid",
		Provider:    "harbor",
		Enabled:     true,
		ActorID:     "usr_admin",
		Now:         nowText,
	})
	if err != nil || regID == "" {
		t.Fatalf("UpsertImageRegistry create = (%q, %v)", regID, err)
	}

	// OCC revision mismatch must fail closed with 409.
	if _, err := store.UpsertImageRegistry(ctx, adminAuth, imageRegistryUpsertInput{
		ID:               regID,
		ExpectedRevision: 99,
		IdentityKey:      imageRegistryIdentityKey("prod-east", "edge-a", "harbor.prod-east.invalid"),
		Cluster:          "prod-east",
		Instance:         "edge-a",
		Registry:         "harbor.prod-east.invalid",
		Name:             "Conflict",
		EndpointURL:      "https://harbor.prod-east.invalid",
		Provider:         "harbor",
		Enabled:          true,
		ActorID:          "usr_admin",
		Now:              nowText,
	}); err == nil {
		t.Fatal("expected conflict error on mismatched ExpectedRevision")
	}

	// Ingest discovery keeps custom registry name and ingests repos.
	regCount, repoCount, err := store.IngestImageDiscoveryResult(ctx, "prod-east", "edge-a", "run_1", &ImageDiscoveryPayload{
		ScannedAt: nowText,
		Registries: []imageDiscoveredRegistry{{
			Registry:        "harbor.prod-east.invalid",
			EndpointURL:     "https://harbor.prod-east.invalid",
			Name:            "Auto Overwrite Attempt",
			Provider:        "harbor",
			ScanStatus:      "ok",
			RepositoryCount: 2,
		}},
		Repositories: []imageDiscoveredRepoEntry{
			{
				Registry:     "harbor.prod-east.invalid",
				Project:      "doops",
				Repository:   "doops/gateway",
				ImageName:    "gateway",
				SourceKind:   "harbor",
				LatestTag:    "v1",
				TagCount:     1,
				RunningCount: 1,
				Tags:         []ImageTagEntry{{Name: "v1"}},
			},
			{
				Registry:   "harbor.prod-east.invalid",
				Project:    "doops",
				Repository: "doops/agent",
				ImageName:  "agent",
				SourceKind: "harbor",
				LatestTag:  "v1",
				TagCount:   1,
			},
		},
	})
	if err != nil || regCount != 1 || repoCount != 2 {
		t.Fatalf("IngestImageDiscoveryResult = (%d, %d, %v), want (1, 2, nil)", regCount, repoCount, err)
	}

	env := store.ResolveImageDiscoveryEnvForTarget(ctx, "prod-east", "edge-a")
	if env == nil || !strings.Contains(env["DOOPS_IMAGE_REGISTRY_SOURCES"], "harbor.prod-east.invalid") {
		t.Fatalf("unexpected ResolveImageDiscoveryEnvForTarget = %+v", env)
	}

	ledger, err := store.QueryImageLedger(ctx, opAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "edge-a", IncludeTags: true})
	if err != nil {
		t.Fatalf("QueryImageLedger: %v", err)
	}
	if len(ledger.Registries) != 1 || ledger.Registries[0].Name != "Primary Harbor" || len(ledger.Repositories) != 2 {
		t.Fatalf("unexpected ledger: %+v", ledger)
	}

	detail, err := store.GetImageRepositoryDetail(ctx, opAuth, ledger.Repositories[0].ID)
	if err != nil || detail == nil || detail.ID != ledger.Repositories[0].ID {
		t.Fatalf("GetImageRepositoryDetail = (%+v, %v)", detail, err)
	}

	// Second scan omitting doops/agent marks it stale.
	if _, _, err := store.IngestImageDiscoveryResult(ctx, "prod-east", "edge-a", "run_2", &ImageDiscoveryPayload{
		ScannedAt: now.Add(time.Minute).Format(time.RFC3339),
		Repositories: []imageDiscoveredRepoEntry{{
			Registry:     "harbor.prod-east.invalid",
			Project:      "doops",
			Repository:   "doops/gateway",
			ImageName:    "gateway",
			SourceKind:   "harbor",
			LatestTag:    "v2",
			TagCount:     2,
			RunningCount: 1,
		}},
	}); err != nil {
		t.Fatalf("IngestImageDiscoveryResult run_2: %v", err)
	}

	activeOnly, err := store.QueryImageLedger(ctx, opAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "edge-a"})
	if err != nil || len(activeOnly.Repositories) != 1 || activeOnly.Repositories[0].Repository != "doops/gateway" {
		t.Fatalf("expected 1 active repo, got %+v (err=%v)", activeOnly, err)
	}
	withStale, err := store.QueryImageLedger(ctx, opAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "edge-a", IncludeStale: true})
	if err != nil || len(withStale.Repositories) != 2 || withStale.Summary.StaleReposTotal != 1 {
		t.Fatalf("expected 1 active & 1 stale repo, got %+v (err=%v)", withStale, err)
	}

	if err := store.DeleteImageRegistry(ctx, adminAuth, regID, true); err != nil {
		t.Fatalf("DeleteImageRegistry: %v", err)
	}
	afterDel, err := store.QueryImageLedger(ctx, opAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "edge-a", IncludeStale: true})
	if err != nil || len(afterDel.Registries) != 0 || len(afterDel.Repositories) != 0 {
		t.Fatalf("expected empty ledger after delete, got %+v (err=%v)", afterDel, err)
	}
}

func TestGatewayMongoImageLedgerBulkIngestIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	nowText := formatTime(now)
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}

	if _, err := store.Collection("users").InsertOne(ctx,
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "bulk-admin", PasswordHash: "h", CreatedAt: now}, false, true),
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	const totalRepos = 260
	repos := make([]imageDiscoveredRepoEntry, 0, totalRepos+1)
	for i := 0; i < totalRepos; i++ {
		name := fmt.Sprintf("svc/app-%03d", i)
		repos = append(repos, imageDiscoveredRepoEntry{
			Registry:   "harbor.prod-east.invalid",
			Project:    "svc",
			Repository: name,
			ImageName:  fmt.Sprintf("app-%03d", i),
			SourceKind: "harbor",
			LatestTag:  "v1",
			TagCount:   1,
		})
	}
	// Include a duplicate identity key in the same payload to ensure BulkWrite deduplicates cleanly.
	repos = append(repos, imageDiscoveredRepoEntry{
		Registry:   "harbor.prod-east.invalid",
		Project:    "svc",
		Repository: "svc/app-000",
		ImageName:  "app-000",
		SourceKind: "harbor",
		LatestTag:  "v1-dup",
		TagCount:   2,
	})

	regN, repoN, err := store.IngestImageDiscoveryResult(ctx, "prod-east", "bulk", "run_bulk_1", &ImageDiscoveryPayload{
		ScannedAt: nowText,
		Registries: []imageDiscoveredRegistry{{
			Registry:        "harbor.prod-east.invalid",
			EndpointURL:     "https://harbor.prod-east.invalid",
			Provider:        "harbor",
			ScanStatus:      "ok",
			RepositoryCount: totalRepos,
		}},
		Repositories: repos,
	})
	if err != nil || regN != 1 || repoN != totalRepos+1 {
		t.Fatalf("IngestImageDiscoveryResult bulk1 = (%d, %d, %v), want (1, %d, nil)", regN, repoN, err, totalRepos+1)
	}

	ledger, err := store.QueryImageLedger(ctx, adminAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "bulk"})
	if err != nil || len(ledger.Repositories) != totalRepos {
		t.Fatalf("expected %d unique repos, got %d (err=%v)", totalRepos, len(ledger.Repositories), err)
	}

	// Second bulk pass removes svc/app-001 and updates the rest across chunk boundary.
	repos2 := repos[:totalRepos]
	repos2 = append(repos2[:1], repos2[2:]...)
	if _, _, err := store.IngestImageDiscoveryResult(ctx, "prod-east", "bulk", "run_bulk_2", &ImageDiscoveryPayload{
		ScannedAt:    now.Add(time.Minute).Format(time.RFC3339),
		Repositories: repos2,
	}); err != nil {
		t.Fatalf("IngestImageDiscoveryResult bulk2: %v", err)
	}

	active, err := store.QueryImageLedger(ctx, adminAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "bulk"})
	if err != nil || len(active.Repositories) != totalRepos-1 {
		t.Fatalf("expected %d active repos, got active=%d summary=%+v err=%v", totalRepos-1, len(active.Repositories), active.Summary, err)
	}
	withStale, err := store.QueryImageLedger(ctx, adminAuth, imageLedgerFilter{Cluster: "prod-east", Instance: "bulk", IncludeStale: true})
	if err != nil || len(withStale.Repositories) != totalRepos || withStale.Summary.StaleReposTotal != 1 {
		t.Fatalf("expected %d total & 1 stale, got total=%d summary=%+v err=%v", totalRepos, len(withStale.Repositories), withStale.Summary, err)
	}
}
