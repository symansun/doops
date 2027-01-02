package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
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

	var snapDoc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}, {Key: "snap.run_id", Value: runID}},
	).Decode(&snapDoc); err != nil {
		t.Fatalf("read snapshot details: %v", err)
	}
	if got, _ := snapDoc.Snap.Details["note"].(string); got != big {
		t.Fatalf("snapshot details note length = %d, want %d", len(got), len(big))
	}
}
