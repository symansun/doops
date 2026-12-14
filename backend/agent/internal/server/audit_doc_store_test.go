package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAuditStorageModeRejectsUnknownValue(t *testing.T) {
	t.Setenv("DOOPS_AUDIT_STORAGE", "bogus")
	_, err := gatewayAuditStorageMode()
	if err == nil || !strings.Contains(err.Error(), "gateway_audit_storage_invalid") {
		t.Fatalf("expected gateway_audit_storage_invalid, got err=%v", err)
	}
}

func TestMongoAuditNativeStorageLargeTailExportAndPurge(t *testing.T) {
	uri := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	rootDir := t.TempDir()
	store := openTestGatewayStoreDedicated(t, "", rootDir, false)
	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", rootDir)
	t.Setenv(GatewayMongoURIEnv, uri)
	t.Setenv(GatewayMongoDatabaseEnv, store.dbName)

	if store.AuditStorageMode() != "database" || store.AuditDocDir() != "" {
		t.Fatalf("unexpected audit storage mode=%q dir=%q", store.AuditStorageMode(), store.AuditDocDir())
	}

	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	cutoff := now.Add(-24 * time.Hour)
	largeTail := strings.Repeat("审计日志正文-中文输出-", 200) // > 5 KiB

	// 1. Ordinary action stores the full UTF-8 tail natively in MongoDB audit_events.
	id1, err := store.StartAudit(AuditEvent{
		UserID:         "u-alice",
		Cluster:        "prod-c1",
		Instance:       "node-1",
		Action:         ActionExec,
		Session:        "sess-doc-1",
		CommandSummary: "kubectl get pods",
		StartedAt:      old,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(id1, AuditFinish{
		Status:   "success",
		Tail:     largeTail,
		BytesOut: int64(len(largeTail)),
		EndedAt:  old.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("FinishAudit(mongo): %v", err)
	}

	// 2. agent:upgrade keeps its JSON tail inline.
	idUpgrade, err := store.StartAudit(AuditEvent{
		UserID:        "u-alice",
		Cluster:       "prod-c1",
		Instance:      "node-1",
		Action:        ActionAgentUpgrade,
		CorrelationID: "upg-1",
		StartedAt:     old.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	upgradeTail := `{"result":{"job":"job-1","outcome":"succeeded"}}`
	if err := store.FinishAudit(idUpgrade, AuditFinish{Status: "success", Tail: upgradeTail, EndedAt: old.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}

	// 3. Fresh hot row stays in DB after 24h cutoff.
	idFresh, err := store.StartAudit(AuditEvent{
		UserID:         "u-alice",
		Cluster:        "prod-c1",
		Instance:       "node-1",
		Action:         ActionExec,
		Session:        "sess-fresh",
		CommandSummary: "uptime",
		StartedAt:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(idFresh, AuditFinish{Status: "success", Tail: "up 10 days", EndedAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}

	// Verify ListAuditFiltered returns full tails natively.
	listed, err := store.ListAuditFiltered(AuditFilter{Cluster: "prod-c1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundLarge, foundUpgrade := false, false
	for _, ev := range listed {
		if ev.ID == id1 && ev.Tail == largeTail {
			foundLarge = true
		}
		if ev.ID == idUpgrade && ev.Tail == upgradeTail {
			foundUpgrade = true
		}
	}
	if !foundLarge || !foundUpgrade {
		t.Fatalf("ListAuditFiltered mismatch: foundLarge=%v foundUpgrade=%v", foundLarge, foundUpgrade)
	}
	_ = store.Close()

	// 4. Run audit export with -purge and -reclaim against MongoDB.
	outDir := t.TempDir()
	var buf bytes.Buffer
	code, err := RunGatewayAuditExport(context.Background(), GatewayAuditExportOptions{
		OutputDir: outDir,
		Before:    &cutoff,
		Purge:     true,
		Reclaim:   true,
	}, &buf)
	if code != GatewayStoreExitOK || err != nil {
		t.Fatalf("RunGatewayAuditExport(mongodb) failed: code=%d err=%v out=%s", code, err, buf.String())
	}

	// Verify exported .jsonl.gz contains full UTF-8 tail text and no $audit_doc pointer.
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 export bundle, got %d (err=%v)", len(entries), err)
	}
	bundleFiles, _ := filepath.Glob(filepath.Join(outDir, entries[0].Name(), "audit-events-*.jsonl.gz"))
	if len(bundleFiles) != 1 {
		t.Fatalf("expected 1 audit archive in bundle, got %v", bundleFiles)
	}
	f, err := os.Open(bundleFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	rawExport, err := io.ReadAll(gz)
	_ = gz.Close()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawExport), largeTail) || strings.Contains(string(rawExport), `"$audit_doc"`) {
		t.Fatalf("exported archive should contain full UTF-8 tail text and no raw $audit_doc pointer")
	}

	// 5. Reopen store: DB holds only idFresh + audit:purge receipt.
	store2 := reopenTestGatewayStore(t, store, false)
	defer store2.Close()

	dbCount, err := store2.Collection("audit_events").CountDocuments(
		context.Background(),
		bson.D{{Key: "kind", Value: "audit_event"}},
	)
	if err != nil || dbCount != 2 {
		t.Fatalf("expected only 2 hot rows in DB (fresh + receipt), got %d (err=%v)", dbCount, err)
	}
	allEvents, err := store2.ListAuditFiltered(AuditFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[int64]AuditEvent, len(allEvents))
	for _, ev := range allEvents {
		byID[ev.ID] = ev
	}
	if got, ok := byID[idFresh]; !ok || got.Tail != "up 10 days" {
		t.Fatalf("missing fresh hot row idFresh: ok=%v got=%+v", ok, got)
	}
}
