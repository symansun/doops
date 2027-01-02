package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// SF-16 contract: run detail responses carry an explicit artifact_state and
// never expose internal storage paths. MongoDB stores artifacts directly in
// collections (inline in runs / sharded in run_item_artifacts), so persisted
// artifacts report artifact_state="present".

func decodeMonitorDetail(t *testing.T, raw []byte) (map[string]any, []map[string]any) {
	t.Helper()
	var detail struct {
		Run   map[string]any   `json:"run"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("decode run detail: %v: %s", err, raw)
	}
	return detail.Run, detail.Items
}

func TestMonitorRunDetailArtifactStateContractHTTP(t *testing.T) {
	f := monitorEngineFixture(t)
	startedAtMs := time.Date(2026, 11, 24, 8, 0, 0, 0, time.UTC).UnixMilli()
	run := persistMonitorArtifactRun(t, f.store, "run_state_present_http", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-state",
		AssetID:          "vm-host-state",
		AssetName:        "host-state",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown+json",
		ArtifactMarkdown: "### 巡检报告\n- 磁盘容量正常 pass",
		ArtifactJSON:     json.RawMessage(`{"status":"pass"}`),
		RawOutput:        "raw stdout",
	})

	raw := f.http(t, f.admin, "GET", "/v1/monitor/runs/"+run.ID, "", 200)
	detailRun, items := decodeMonitorDetail(t, raw)
	if detailRun["artifact_state"] != monitorArtifactStatePresent {
		t.Fatalf("run artifact_state = %v, want present: %s", detailRun["artifact_state"], raw)
	}
	if detailRun["id"] != run.ID || detailRun["status"] != "success" {
		t.Fatalf("run structure incomplete: %s", raw)
	}
	if len(items) != 1 || items[0]["artifact_state"] != monitorArtifactStatePresent {
		t.Fatalf("item artifact_state = %v, want present: %s", items, raw)
	}
	item := items[0]
	if item["id"] == nil || item["run_id"] != run.ID || item["status"] != "pass" || item["artifact_format"] != "markdown+json" {
		t.Fatalf("item structure incomplete: %s", raw)
	}
	if _, exposed := item["artifact_dir"]; exposed {
		t.Fatalf("internal artifact_dir must not be exposed: %s", raw)
	}
}

func TestMonitorArtifactStatePresentForFileBackedAndLegacyRows(t *testing.T) {
	store := openMonitorArtifactStore(t)
	auth := monitorArtifactAdminAuth(t, store)
	startedAtMs := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC).UnixMilli()

	// Payloads larger than one storage shard are still present in full:
	// artifact_truncated is never set because nothing is dropped.
	largeMarkdown := "### 大规模巡检\n" + strings.Repeat("A", monitorArtifactStorageChunkBytes+4096)
	run := persistMonitorArtifactRun(t, store, "run_state_present", startedAtMs, monitorRunItemRecord{
		Cluster:          "local",
		Instance:         "host-large",
		AssetID:          "vm-host-large",
		AssetKind:        "host",
		Strategy:         "host",
		CollectorMethod:  "script",
		Status:           "pass",
		ArtifactFormat:   "markdown",
		ArtifactMarkdown: largeMarkdown,
	})
	detailRun, items, err := store.GetMonitorRunDetail(context.Background(), auth, run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if len(items) != 1 || items[0].ArtifactState != monitorArtifactStatePresent || items[0].ArtifactTruncated {
		t.Fatalf("large artifact must be present and untruncated, got state=%q truncated=%v", items[0].ArtifactState, items[0].ArtifactTruncated)
	}
	if items[0].ArtifactMarkdown != largeMarkdown {
		t.Fatalf("large artifact markdown lost bytes: got %d want %d", len(items[0].ArtifactMarkdown), len(largeMarkdown))
	}
	if detailRun.ArtifactState != monitorArtifactStatePresent {
		t.Fatalf("run artifact_state = %q, want present", detailRun.ArtifactState)
	}
	encoded, err := json.Marshal(map[string]any{"run": detailRun, "items": items})
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	if !strings.Contains(string(encoded), `"artifact_state":"present"`) {
		t.Fatalf("present artifact_state missing from JSON contract: %s", encoded)
	}

	// Inline run item documents stored directly in runs are also present.
	legacyRunID := "run_state_legacy"
	legacyRun := monitorRunRecord{
		ID: legacyRunID, TriggerKind: "manual", TriggeredBy: "artifact-admin", Status: "success",
		StartedAtMs: startedAtMs + 60000, FinishedAtMs: startedAtMs + 61000,
	}
	if err := store.CreateMonitorRun(context.Background(), legacyRun); err != nil {
		t.Fatalf("create legacy run: %v", err)
	}
	if _, err := store.Collection("runs").InsertOne(context.Background(), buildMongoMonitorRunItemDoc(
		legacyRunID, 1,
		monitorRunItemRecord{
			Cluster:          "local",
			Instance:         "host-legacy",
			AssetID:          "vm-host-legacy",
			AssetKind:        "host",
			Strategy:         "host",
			CollectorMethod:  "script",
			Status:           "pass",
			StartedAtMs:      startedAtMs + 60000,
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
	legacyDetailRun, legacyItems, err := store.GetMonitorRunDetail(context.Background(), auth, legacyRunID)
	if err != nil {
		t.Fatalf("legacy detail: %v", err)
	}
	if len(legacyItems) != 1 {
		t.Fatalf("legacy items = %d, want 1", len(legacyItems))
	}
	legacy := legacyItems[0]
	if legacy.ArtifactState != monitorArtifactStatePresent {
		t.Fatalf("legacy artifact_state = %q, want present", legacy.ArtifactState)
	}
	if legacy.ArtifactDir != "" || legacy.ArtifactMarkdown == "" || legacy.RawOutput == "" {
		t.Fatalf("legacy row must keep its text fallback and empty index, got dir=%q markdown=%q raw=%q",
			legacy.ArtifactDir, legacy.ArtifactMarkdown, legacy.RawOutput)
	}
	if legacyDetailRun.ArtifactState != monitorArtifactStatePresent {
		t.Fatalf("legacy run artifact_state = %q, want present", legacyDetailRun.ArtifactState)
	}
	encoded, err = json.Marshal(map[string]any{"run": legacyDetailRun, "items": legacyItems})
	if err != nil {
		t.Fatalf("marshal legacy detail: %v", err)
	}
	if !strings.Contains(string(encoded), `"artifact_state":"present"`) {
		t.Fatalf("legacy present artifact_state missing from JSON contract: %s", encoded)
	}
}
