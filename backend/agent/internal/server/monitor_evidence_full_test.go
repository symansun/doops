package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestMonitorEvidenceAndSnapshotDetailsStoredInFull is the run-record contract:
// sanitizeMonitorEvidence no longer swaps oversized evidence for a
// {truncated, preview} envelope, and both the evidence column and the snapshot
// details column round-trip the complete payload.
func TestMonitorEvidenceAndSnapshotDetailsStoredInFull(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	runID := "run-evidence-full"

	run := monitorRunRecord{
		ID:           runID,
		TriggerKind:  "manual",
		TriggeredBy:  "evidence-admin",
		Status:       "running",
		StartedAtMs:  now,
		FinishedAtMs: now + 1000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create monitor run: %v", err)
	}

	big := strings.Repeat("警", 40000) // 120 KiB UTF-8, far past the old 32 KiB cap
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         "local",
		Instance:        "host-a",
		AssetID:         "inspect-host",
		AssetName:       "host-a",
		AssetKind:       "skill",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		StartedAtMs:     now,
		FinishedAtMs:    now + 900,
		Status:          "pass",
		Evidence:        map[string]any{"skill_slug": "inspect-host", "note": big},
	}
	snapshot := monitorResourceSnapshot{
		Cluster: "local", Instance: "host-a", AssetID: "host-host-a", AssetName: "host-a",
		AssetKind: "machine", Strategy: "host", CollectorMethod: "agent_host",
		CollectedAtMs: now, Status: "ok", Details: map[string]any{"note": big},
	}
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, []monitorResourceSnapshot{snapshot}, nil); err != nil {
		t.Fatalf("persist monitor run: %v", err)
	}

	evidence := readItemEvidence(t, store, runID)
	if evidence["truncated"] == true || evidence["preview"] != nil {
		t.Fatalf("evidence was replaced by a truncation envelope: %#v", evidence)
	}
	if got, _ := evidence["note"].(string); got != big {
		t.Fatalf("evidence note length = %d, want %d", len(got), len(big))
	}

	var detailsRaw string
	if err := store.db.QueryRow(`SELECT details_json FROM monitor_resource_snapshots WHERE run_id=?`, runID).Scan(&detailsRaw); err != nil {
		t.Fatalf("read snapshot details: %v", err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(detailsRaw), &details); err != nil {
		t.Fatalf("decode snapshot details: %v", err)
	}
	if got, _ := details["note"].(string); got != big {
		t.Fatalf("snapshot details note length = %d, want %d", len(got), len(big))
	}
}
