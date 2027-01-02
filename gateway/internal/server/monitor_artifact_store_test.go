package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// SF-03 contract: inspection artifacts are persisted cleanly in MongoDB
// (inline in runs for normal payloads, sharded across run_item_artifacts for
// oversized payloads), the detail API reads the full content back, oversized
// payloads are sharded instead of truncated, secrets never reach persistence,
// and direct inline documents remain readable.
func openMonitorArtifactStore(t *testing.T) *testMongoStore {
	t.Helper()
	return openTestGatewayStore(t)
}

func monitorArtifactAdminAuth(t *testing.T, store *testMongoStore) TokenAuth {
	t.Helper()
	user, err := store.CreateUser("artifact-admin")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.SetUserAdmin(user.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	return TokenAuth{UserID: user.ID, Kind: TokenKindUser}
}

type persistedArtifactRow struct {
	id        int64
	markdown  string
	json      string
	raw       string
	dir       string
	bytes     int64
	sha256    string
	truncated int64
	shards    int64
}

func readPersistedArtifactRow(t *testing.T, store *testMongoStore, runID string) persistedArtifactRow {
	t.Helper()
	ctx := context.Background()
	var doc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_run_item"}, {Key: "item.run_id", Value: runID}},
		options.FindOne().SetSort(bson.D{{Key: "item.seq", Value: 1}}),
	).Decode(&doc); err != nil {
		t.Fatalf("read monitor_run_item doc: %v", err)
	}
	shards, err := store.Collection("run_item_artifacts").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: mongoMonitorArtifactChunkKind},
		{Key: "run_id", Value: runID},
		{Key: "item_id", Value: doc.Item.ID},
	})
	if err != nil {
		t.Fatalf("count artifact shards: %v", err)
	}
	return persistedArtifactRow{
		id:       doc.Item.ID,
		markdown: doc.Item.ArtifactMarkdown,
		json:     doc.Item.ArtifactJSON,
		raw:      doc.Item.RawOutput,
		shards:   shards,
	}
}

func persistMonitorArtifactRun(t *testing.T, store *testMongoStore, runID string, startedAtMs int64, item monitorRunItemRecord) monitorRunRecord {
	t.Helper()
	ctx := context.Background()
	run := monitorRunRecord{
		ID:           runID,
		TriggerKind:  "manual",
		TriggeredBy:  "artifact-admin",
		Status:       "running",
		StartedAtMs:  startedAtMs,
		FinishedAtMs: startedAtMs + 1500,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create monitor run: %v", err)
	}
	item.RunID = runID
	if item.StartedAtMs == 0 {
		item.StartedAtMs = startedAtMs
	}
	if item.FinishedAtMs == 0 {
		item.FinishedAtMs = startedAtMs + 1200
	}
	run.Status = "success"
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, nil, nil); err != nil {
		t.Fatalf("persist monitor run results: %v", err)
	}
	return run
}

func TestMonitorArtifactFilesFirstEndToEnd(t *testing.T) {
	store := openMonitorArtifactStore(t)
	auth := monitorArtifactAdminAuth(t, store)
	startedAtMs := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC).UnixMilli()
	markdown := "### 巡检报告\n- 磁盘容量正常 pass"
	artifactJSON := json.RawMessage(`{"status":"pass","summary":"磁盘正常","metrics":[{"key":"disk_percent","value":2.4}]}`)
	rawOutput := "raw stdout line\nsecond line"

	run := persistMonitorArtifactRun(t, store, "run_artifact01", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-a",
		AssetID:          "vm-host-a",
		AssetName:        "host-a",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown+json",
		ArtifactMarkdown: markdown,
		ArtifactJSON:     artifactJSON,
		RawOutput:        rawOutput,
	})

	row := readPersistedArtifactRow(t, store, run.ID)
	if row.shards != 0 {
		t.Fatalf("expected small artifact inline without shards, got %d shards", row.shards)
	}
	if row.markdown != markdown {
		t.Fatalf("stored markdown = %q, want %q", row.markdown, markdown)
	}
	compactExpected, ok := compactValidJSON(string(artifactJSON))
	if !ok || string(compactExpected) != row.json {
		t.Fatalf("stored artifact_json = %q, want compact %q", row.json, string(compactExpected))
	}
	if row.raw != rawOutput {
		t.Fatalf("stored raw_output = %q, want %q", row.raw, rawOutput)
	}

	detailRun, items, err := store.GetMonitorRunDetail(context.Background(), auth, run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if detailRun.ID != run.ID || len(items) != 1 {
		t.Fatalf("detail returned run=%q items=%d", detailRun.ID, len(items))
	}
	item := items[0]
	if item.ArtifactMarkdown != markdown {
		t.Fatalf("detail markdown = %q, want stored content", item.ArtifactMarkdown)
	}
	if string(item.ArtifactJSON) != string(compactExpected) {
		t.Fatalf("detail json = %s, want %s", item.ArtifactJSON, compactExpected)
	}
	if item.RawOutput != rawOutput {
		t.Fatalf("detail raw_output = %q, want stored content", item.RawOutput)
	}
	if item.ArtifactState != monitorArtifactStatePresent || detailRun.ArtifactState != monitorArtifactStatePresent {
		t.Fatalf("detail artifact_state = (run=%q item=%q), want present", detailRun.ArtifactState, item.ArtifactState)
	}
}

func TestMonitorArtifactShardingAndRedaction(t *testing.T) {
	store := openMonitorArtifactStore(t)
	auth := monitorArtifactAdminAuth(t, store)
	startedAtMs := time.Date(2026, 11, 23, 11, 0, 0, 0, time.UTC).UnixMilli()
	oversizedMarkdown := "### 超限报告\nAuthorization: Bearer abc123def456\n" + strings.Repeat("A", monitorArtifactStorageChunkBytes+4096)
	run := persistMonitorArtifactRun(t, store, "run_artifact02", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-b",
		AssetID:          "vm-host-b",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown",
		ArtifactMarkdown: oversizedMarkdown,
	})
	row := readPersistedArtifactRow(t, store, run.ID)
	if row.markdown != "" {
		t.Fatalf("oversized markdown must be stored in run_item_artifacts shards instead of inline, got %d inline bytes", len(row.markdown))
	}
	if row.shards < 2 {
		t.Fatalf("oversized markdown must be stored as multiple shard docs, got %d", row.shards)
	}
	shardCur, err := store.Collection("run_item_artifacts").Find(context.Background(), bson.D{
		{Key: "kind", Value: mongoMonitorArtifactChunkKind},
		{Key: "run_id", Value: run.ID},
		{Key: "field", Value: "artifact_markdown"},
	})
	if err != nil {
		t.Fatalf("find markdown shards: %v", err)
	}
	for shardCur.Next(context.Background()) {
		var chunk mongoMonitorArtifactChunkDoc
		if err := shardCur.Decode(&chunk); err != nil {
			t.Fatalf("decode shard: %v", err)
		}
		if strings.Contains(chunk.Data, "abc123def456") {
			t.Fatalf("secret reached persisted shard doc")
		}
	}
	_ = shardCur.Close(context.Background())

	_, items, err := store.GetMonitorRunDetail(context.Background(), auth, run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("detail items = %d, want 1", len(items))
	}
	if items[0].ArtifactTruncated {
		t.Fatalf("artifact_truncated = true, want false (payloads are sharded, never truncated)")
	}
	wantMarkdown := agentserver.RedactSecretText(oversizedMarkdown)
	if items[0].ArtifactMarkdown != wantMarkdown {
		t.Fatalf("reassembled markdown = %d bytes, want %d", len(items[0].ArtifactMarkdown), len(wantMarkdown))
	}
	if strings.Contains(items[0].ArtifactMarkdown, "abc123def456") {
		t.Fatalf("secret reached persistence")
	}
	if !strings.Contains(items[0].ArtifactMarkdown, "...REDACTED") {
		t.Fatalf("expected redaction marker in reassembled artifact")
	}

	// Oversized JSON is stored as ordered shards and reassembled into a valid,
	// complete payload — never a truncation envelope.
	bigJSON, err := json.Marshal(map[string]any{
		"status": "pass",
		"blob":   strings.Repeat("B", monitorArtifactStorageChunkBytes+4096),
	})
	if err != nil {
		t.Fatalf("marshal oversized json: %v", err)
	}
	jsonRun := persistMonitorArtifactRun(t, store, "run_artifact03", startedAtMs+60000, monitorRunItemRecord{
		Cluster:         "local",
		Instance:        "host-c",
		AssetID:         "vm-host-c",
		AssetKind:       "host",
		Strategy:        "host",
		CollectorMethod: "script",
		Status:          "pass",
		ArtifactFormat:  "json",
		ArtifactJSON:    json.RawMessage(bigJSON),
	})
	jsonRow := readPersistedArtifactRow(t, store, jsonRun.ID)
	if jsonRow.json != "" {
		t.Fatalf("oversized JSON must be stored in shards instead of inline, got %d inline bytes", len(jsonRow.json))
	}
	if jsonRow.shards < 2 {
		t.Fatalf("oversized JSON must be stored as multiple shard docs, got %d", jsonRow.shards)
	}
	_, jsonItems, err := store.GetMonitorRunDetail(context.Background(), auth, jsonRun.ID)
	if err != nil {
		t.Fatalf("json detail: %v", err)
	}
	if len(jsonItems) != 1 {
		t.Fatalf("json detail items = %d, want 1", len(jsonItems))
	}
	var decoded map[string]any
	if err := json.Unmarshal(jsonItems[0].ArtifactJSON, &decoded); err != nil {
		t.Fatalf("reassembled JSON must stay valid: %v", err)
	}
	if blob, _ := decoded["blob"].(string); len(blob) != monitorArtifactStorageChunkBytes+4096 {
		t.Fatalf("reassembled JSON blob = %d bytes, want full payload", len(blob))
	}
}

func TestSplitUTF8ChunksReassemblesExactly(t *testing.T) {
	body := strings.Repeat("巡检-pod-数据-", 500)
	const chunkBytes = 64
	chunks := splitUTF8Chunks(body, chunkBytes)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple shards, got %d", len(chunks))
	}
	var joined strings.Builder
	for _, chunk := range chunks {
		if !utf8.ValidString(chunk) {
			t.Fatalf("shard split a UTF-8 rune")
		}
		if len(chunk) > chunkBytes {
			t.Fatalf("shard exceeds chunk size: %d", len(chunk))
		}
		joined.WriteString(chunk)
	}
	if joined.String() != body {
		t.Fatalf("reassembled %d bytes, want %d", joined.Len(), len(body))
	}
}

func TestMonitorArtifactMissingFilesFallBackToDatabase(t *testing.T) {
	store := openMonitorArtifactStore(t)
	auth := monitorArtifactAdminAuth(t, store)
	ctx := context.Background()
	startedAtMs := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC).UnixMilli()
	largeMarkdown := "### sharded\n" + strings.Repeat("S", monitorArtifactStorageChunkBytes+1024)
	run := persistMonitorArtifactRun(t, store, "run_artifact04", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-d",
		AssetID:          "vm-host-d",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown",
		ArtifactMarkdown: largeMarkdown,
	})
	if _, err := store.Collection("run_item_artifacts").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: mongoMonitorArtifactChunkKind},
		{Key: "run_id", Value: run.ID},
	}); err != nil {
		t.Fatalf("remove artifact shards: %v", err)
	}
	if _, items, err := store.GetMonitorRunDetail(ctx, auth, run.ID); err != nil {
		t.Fatalf("detail must not fail when shard docs are gone: %v", err)
	} else if len(items) != 1 || items[0].ArtifactMarkdown != "" {
		t.Fatalf("missing shards should degrade to the (empty) inline field, got %+v", items)
	}

	// Inline run item documents stored directly in runs must still return their text.
	legacyRunID := "run_artifact05"
	legacyRun := monitorRunRecord{
		ID: legacyRunID, TriggerKind: "manual", TriggeredBy: "artifact-admin", Status: "success",
		StartedAtMs: startedAtMs + 120000, FinishedAtMs: startedAtMs + 121000,
	}
	if err := store.CreateMonitorRun(ctx, legacyRun); err != nil {
		t.Fatalf("create legacy run: %v", err)
	}
	if _, err := store.Collection("runs").InsertOne(ctx, buildMongoMonitorRunItemDoc(
		legacyRunID, 1,
		monitorRunItemRecord{
			Cluster:          "local",
			Instance:         "host-e",
			AssetID:          "vm-host-e",
			AssetKind:        "host",
			Strategy:         "host",
			CollectorMethod:  "script",
			Status:           "pass",
			StartedAtMs:      startedAtMs + 120000,
			ArtifactFormat:   "markdown+json",
			ArtifactMarkdown: "### legacy markdown",
			RawOutput:        "legacy raw",
		},
		"{}",
		`{"status":"warning"}`,
		time.Now().UTC(),
	)); err != nil {
		t.Fatalf("insert legacy item: %v", err)
	}
	_, items, err := store.GetMonitorRunDetail(ctx, auth, legacyRunID)
	if err != nil {
		t.Fatalf("legacy detail: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("legacy items = %d, want 1", len(items))
	}
	if items[0].ArtifactMarkdown != "### legacy markdown" || items[0].RawOutput != "legacy raw" {
		t.Fatalf("legacy fallback broken: markdown=%q raw=%q", items[0].ArtifactMarkdown, items[0].RawOutput)
	}
	if compact, ok := compactValidJSON(string(items[0].ArtifactJSON)); !ok || string(compact) != `{"status":"warning"}` {
		t.Fatalf("legacy artifact_json = %s", items[0].ArtifactJSON)
	}
	if items[0].ArtifactDir != "" || items[0].ArtifactBytes != 0 {
		t.Fatalf("legacy item must have an empty file index, got dir=%q bytes=%d", items[0].ArtifactDir, items[0].ArtifactBytes)
	}
}

func TestMonitorArtifactPruneRemovesFiles(t *testing.T) {
	// SF-15 added a per-schedule keep-runs floor: pin the floor to 1 and add a
	// fresh run in the same (manual) group, then verify retention removes both
	// sharded artifact chunks and any legacy on-disk artifact directory.
	t.Setenv(monitorArtifactKeepRunsEnv, "1")
	store := openMonitorArtifactStore(t)
	ctx := context.Background()
	oldMs := time.Now().UTC().Add(-40 * 24 * time.Hour).UnixMilli()
	run := persistMonitorArtifactRun(t, store, "run_artifact06", oldMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-f",
		AssetID:          "vm-host-f",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown",
		ArtifactMarkdown: "### pruned soon\n" + strings.Repeat("P", monitorArtifactStorageChunkBytes+512),
	})
	row := readPersistedArtifactRow(t, store, run.ID)
	if row.shards < 2 {
		t.Fatalf("expected sharded artifact docs before prune, got %d", row.shards)
	}
	relDir := monitorArtifactDate(oldMs) + "/" + run.ID + "/item_1"
	itemDir := filepath.Join(store.monitorArtifactRoot(), filepath.FromSlash(relDir))
	if err := os.MkdirAll(itemDir, 0o700); err != nil {
		t.Fatalf("mkdir legacy artifact dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(itemDir, monitorArtifactMarkdownName), []byte("### pruned soon"), 0o600); err != nil {
		t.Fatalf("write legacy artifact file: %v", err)
	}
	if _, err := store.Collection("runs").UpdateOne(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_run_item"}, {Key: "item.run_id", Value: run.ID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "item.artifact_dir", Value: relDir}}}},
	); err != nil {
		t.Fatalf("attach legacy artifact_dir: %v", err)
	}
	persistMonitorArtifactRun(t, store, "run_artifact06_newer", time.Now().UTC().Add(-time.Hour).UnixMilli(), monitorRunItemRecord{
		Cluster:         "local",
		Instance:        "host-f",
		AssetID:         "vm-host-f",
		AssetKind:       "host",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		Status:          "pass",
	})
	store.PruneMonitorRetention(time.Now().UTC(), monitorRetentionPolicyFromEnv(), true)
	if _, err := os.Stat(itemDir); !os.IsNotExist(err) {
		t.Fatalf("artifact dir must be removed with the expired run, stat err=%v", err)
	}
	remainingShards, err := store.Collection("run_item_artifacts").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: mongoMonitorArtifactChunkKind},
		{Key: "run_id", Value: run.ID},
	})
	if err != nil || remainingShards != 0 {
		t.Fatalf("artifact shards must be removed with expired run, got %d err=%v", remainingShards, err)
	}
}

func TestMonitorArtifactFallsBackWhenStorageDisabled(t *testing.T) {
	store := openMonitorArtifactStore(t)
	store.dataDir = ""
	startedAtMs := time.Date(2026, 11, 23, 13, 0, 0, 0, time.UTC).UnixMilli()
	run := persistMonitorArtifactRun(t, store, "run_artifact07", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-g",
		AssetID:          "vm-host-g",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown",
		ArtifactMarkdown: "### no db dir",
	})
	row := readPersistedArtifactRow(t, store, run.ID)
	if row.dir != "" || row.bytes != 0 || row.sha256 != "" {
		t.Fatalf("storage disabled must not invent a file index: dir=%q bytes=%d sha=%q", row.dir, row.bytes, row.sha256)
	}
	if row.markdown != "### no db dir" {
		t.Fatalf("storage disabled must keep the payload in MongoDB, got %q", row.markdown)
	}
}

// A large inspection can carry dozens of checks with long evidence text;
// none of them may be truncated or dropped on the store/detail round trip.
func TestMonitorRunDetailKeepsAllChecksAndLongDetails(t *testing.T) {
	store := openMonitorArtifactStore(t)
	auth := monitorArtifactAdminAuth(t, store)
	startedAtMs := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC).UnixMilli()
	checks := make([]api.MonitorInspectCheck, 0, 50)
	for i := 0; i < 50; i++ {
		checks = append(checks, api.MonitorInspectCheck{
			ID:     fmt.Sprintf("check.%02d", i),
			Name:   fmt.Sprintf("检查项 %02d", i),
			Status: "warning",
			Detail: strings.Repeat(fmt.Sprintf("证据-%02d；", i), 4000),
		})
	}
	run := persistMonitorArtifactRun(t, store, "run_checks_50", startedAtMs, monitorRunItemRecord{
		Cluster:         "local",
		Instance:        "host-checks",
		AssetID:         "vm-host-checks",
		AssetKind:       "host",
		Strategy:        "host",
		CollectorMethod: "script",
		Status:          "warning",
		ArtifactFormat:  "json",
		ArtifactJSON:    json.RawMessage(`{"status":"warning","checks":[]}`),
		Checks:          checks,
	})
	_, items, err := store.GetMonitorRunDetail(context.Background(), auth, run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if len(items) != 1 || len(items[0].Checks) != len(checks) {
		t.Fatalf("checks = %d, want %d", len(items[0].Checks), len(checks))
	}
	for i, got := range items[0].Checks {
		if got.ID != checks[i].ID || got.Detail != checks[i].Detail {
			t.Fatalf("check %d lost content: id=%q detail=%d/%d", i, got.ID, len(got.Detail), len(checks[i].Detail))
		}
	}
}
