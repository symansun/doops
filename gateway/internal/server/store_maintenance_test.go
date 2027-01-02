package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayMongoMaintenanceOperations(t *testing.T) {
	uri := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	if uri == "" {
		t.Skip("DOOPS_GATEWAY_MONGODB_TEST_URI is not set")
	}

	ctx := context.Background()
	dbName := "doops_mongo_maint_" + agentserver.RandomHex(4)
	dataDir := t.TempDir()

	oldKey := strings.Repeat("a", 64)
	newKey := strings.Repeat("b", 64)

	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", dataDir)
	t.Setenv(GatewayMongoURIEnv, uri)
	t.Setenv(GatewayMongoDatabaseEnv, dbName)
	t.Setenv(secretKeyEnv, oldKey)
	t.Setenv(previousSecretKeyEnv, "")

	rt, err := OpenGatewayRuntimeStore(ctx, "")
	if err != nil {
		t.Fatalf("OpenGatewayRuntimeStore(mongodb): %v", err)
	}
	mongoStore, ok := rt.(*MongoGatewayStore)
	if !ok {
		t.Fatalf("expected *MongoGatewayStore, got %T", rt)
	}
	t.Cleanup(func() {
		_ = mongoStore.database.Drop(context.Background())
		_ = mongoStore.CloseStore()
	})

	if state, err := mongoStore.VerifySecretKey(); err != nil || state != GatewaySecretKeyReady {
		t.Fatalf("VerifySecretKey initial = (%v, %v), want ready", state, err)
	}

	// 1. Alert governance persistence under MongoDB StoreDataDir().
	hub := NewGatewayHubRuntime(mongoStore, GatewayHubOptions{})
	t.Cleanup(hub.CloseTunnels)
	gov := resolveOpsAlertGovernanceStore(hub)
	wantGovPath := filepath.Join(dataDir, "ops_alert_governance.json")
	if gov.path != wantGovPath {
		t.Fatalf("ops_alert_governance path = %q, want %q", gov.path, wantGovPath)
	}
	nowMs := time.Now().UnixMilli()
	if _, err := gov.CreateSilence(alertSilenceRecord{
		ID:          "sil-mongo-1",
		Cluster:     "prod-east",
		Instance:    "admin",
		Reason:      "maintenance",
		CreatedBy:   "maint-admin",
		CreatedAtMs: nowMs,
		EndsAtMs:    nowMs + 3600_000,
	}, nowMs); err != nil {
		t.Fatalf("CreateSilence: %v", err)
	}
	if _, err := os.Stat(wantGovPath); err != nil {
		t.Fatalf("expected persisted governance file %s: %v", wantGovPath, err)
	}

	// 2. Secret key rotation: preview, rotate, self-check, drop previous key and decrypt.
	admin, err := mongoStore.CreateUserWithPassword(CreateUserRequest{Name: "maint-admin", Password: "MaintAdmin!Pass99"})
	if err != nil {
		t.Fatalf("CreateUserWithPassword: %v", err)
	}
	if err := mongoStore.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	cred, err := mongoStore.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "mongo-rot-cred",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: admin.ID,
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited: %v", err)
	}
	const syntheticPayload = `{"data":{"token":"SYNTHETIC_MONGO_ROTATION_CANARY"}}`
	ver, err := mongoStore.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: cred.ID,
		Payload:      json.RawMessage(syntheticPayload),
		CreatedBy:    admin.ID,
		Activate:     true,
	}, 0)
	if err != nil {
		t.Fatalf("PutCredentialVersionAudited: %v", err)
	}

	t.Setenv(secretKeyEnv, newKey)
	t.Setenv(previousSecretKeyEnv, oldKey)

	preview, err := PreviewStoreSecretRotation(ctx, mongoStore)
	if err != nil {
		t.Fatalf("PreviewStoreSecretRotation: %v", err)
	}
	if preview.CredentialVersions != 1 || preview.AlreadyPrimary != 0 {
		t.Fatalf("PreviewStoreSecretRotation = %+v, want CredentialVersions=1 AlreadyPrimary=0", preview)
	}
	report, err := RotateStoreSecretKey(ctx, mongoStore, SecretRotationOptions{})
	if err != nil {
		t.Fatalf("RotateStoreSecretKey: %v", err)
	}
	if report.CredentialVersions != 1 || report.Skipped != 0 {
		t.Fatalf("RotateStoreSecretKey = %+v, want CredentialVersions=1 Skipped=0", report)
	}

	// Drop previous key and verify payload opens strictly with newKey.
	t.Setenv(previousSecretKeyEnv, "")
	if state, err := mongoStore.VerifySecretKey(); err != nil || state != GatewaySecretKeyReady {
		t.Fatalf("VerifySecretKey after rotation = (%v, %v), want ready", state, err)
	}
	resolved, err := mongoStore.ResolveCredentialPayload(cred.ID, ver.ID)
	if err != nil {
		t.Fatalf("ResolveCredentialPayload after rotation: %v", err)
	}
	if string(resolved) != syntheticPayload {
		t.Fatalf("rotated payload mismatch")
	}

	// 3. Audit export + platform events export + purge + reclaim on MongoDB.
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	oldAuditID, err := mongoStore.StartAudit(AuditEvent{
		UserID:         admin.ID,
		Username:       admin.Name,
		Action:         GatewayAction("exec"),
		Status:         "running",
		CommandSummary: "echo hello",
		StartedAt:      oldTime,
	})
	if err != nil {
		t.Fatalf("StartAudit old: %v", err)
	}
	if err := mongoStore.FinishAudit(oldAuditID, AuditFinish{Status: "success", EndedAt: oldTime.Add(time.Second)}); err != nil {
		t.Fatalf("FinishAudit old: %v", err)
	}
	if _, _, err := mongoStore.EnqueuePlatformEvent(ctx, PlatformEvent{
		ID:          "pe-old-1",
		Type:        "system.test",
		Body:        []byte(`{"ok":true}`),
		OccurredAt:  oldTime,
		ActorUserID: admin.ID,
		DedupeKey:   "pe-old-1",
	}); err != nil {
		t.Fatalf("EnqueuePlatformEvent: %v", err)
	}

	exportDir := filepath.Join(t.TempDir(), "audit-exports")
	var exportOut bytes.Buffer
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	code, err := RunGatewayAuditExport(ctx, GatewayAuditExportOptions{
		OutputDir:             exportDir,
		Before:                &cutoff,
		IncludePlatformEvents: true,
		Purge:                 true,
		Reclaim:               true,
	}, &exportOut)
	if err != nil || code != GatewayStoreExitOK {
		t.Fatalf("RunGatewayAuditExport(mongodb) code=%d err=%v out=%s", code, err, exportOut.String())
	}
	if !strings.Contains(exportOut.String(), "audit_export: rows=1") ||
		!strings.Contains(exportOut.String(), "platform_events_export: rows=1") ||
		!strings.Contains(exportOut.String(), "audit_purged: deleted=1") ||
		!strings.Contains(exportOut.String(), "platform_events_purged: events=1") {
		t.Fatalf("unexpected MongoDB audit export output:\n%s", exportOut.String())
	}

	// 4. Local audit purge helper on MongoDB.
	oldAudit2, err := mongoStore.StartAudit(AuditEvent{
		UserID:    admin.ID,
		Action:    GatewayAction("exec"),
		StartedAt: oldTime,
	})
	if err != nil {
		t.Fatalf("StartAudit old 2: %v", err)
	}
	if err := mongoStore.FinishAudit(oldAudit2, AuditFinish{Status: "success", EndedAt: oldTime.Add(time.Second)}); err != nil {
		t.Fatalf("FinishAudit old 2: %v", err)
	}
	deleted, err := PurgeLocalAuditStore(mongoStore, cutoff)
	if err != nil || deleted != 1 {
		t.Fatalf("PurgeLocalAuditStore = (%d, %v), want (1, nil)", deleted, err)
	}

	// 5. Store backup on MongoDB: all 11 collections + dataDir archive.
	skillMarker := filepath.Join(dataDir, "skills", "smoke.txt")
	if err := os.WriteFile(skillMarker, []byte("ok"), 0600); err != nil {
		t.Fatalf("write skill marker: %v", err)
	}
	backupDir := filepath.Join(t.TempDir(), "store-backups")
	var backupOut bytes.Buffer
	code, err = RunGatewayStoreBackup(ctx, GatewayStoreBackupOptions{
		OutputDir: backupDir,
	}, &backupOut)
	if err != nil || code != GatewayStoreExitOK {
		t.Fatalf("RunGatewayStoreBackup(mongodb) code=%d err=%v out=%s", code, err, backupOut.String())
	}
	if !strings.Contains(backupOut.String(), "db_backup: backend=mongodb tables=11") {
		t.Fatalf("unexpected MongoDB store backup output:\n%s", backupOut.String())
	}
	bundles, err := filepath.Glob(filepath.Join(backupDir, "gateway-backup-*", "manifest.json"))
	if err != nil || len(bundles) != 1 {
		t.Fatalf("expected 1 backup manifest, got %v (err=%v)", bundles, err)
	}
	rawManifest, err := os.ReadFile(bundles[0])
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest storeBackupManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Backend != "mongodb" || len(manifest.Tables) != len(gatewayMongoAggregateCollections) {
		t.Fatalf("manifest = %+v, want mongodb with %d collections", manifest, len(gatewayMongoAggregateCollections))
	}
	// Verify tar.gz opens and contains all 11 JSONL collection snapshots.
	archivePath := filepath.Join(filepath.Dir(bundles[0]), manifest.DBArchive.File)
	af, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open backup tar.gz: %v", err)
	}
	defer af.Close()
	gr, err := gzip.NewReader(af)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	entries := 0
	for {
		_, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar entry: %v", err)
		}
		entries++
	}
	if entries != len(gatewayMongoAggregateCollections) {
		t.Fatalf("tar entries = %d, want %d", entries, len(gatewayMongoAggregateCollections))
	}
}
