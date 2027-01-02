package server

import (
	"context"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMonitorSnapshotStoreMatchesExistingEntryPoint(t *testing.T) {
	store, _ := openMetricTestStore(t)
	snapshot := monitorResourceSnapshot{
		Cluster:         "cluster-a",
		Instance:        "instance-a",
		AssetID:         "asset-a",
		AssetName:       "Asset A",
		AssetKind:       "vm",
		Strategy:        "native",
		CollectorMethod: "agent",
		CollectedAtMs:   1234,
		Status:          "healthy",
		CPUPercent:      float64Ptr(42.5),
		MemoryPercent:   float64Ptr(61.25),
		Tags:            []string{"prod", "edge"},
		Details:         map[string]any{"source": "test", "nested": map[string]any{"ok": true}},
	}

	ctx := context.Background()
	now := time.Now().UTC()
	if err := store.insertMongoResourceSnapshot(ctx, snapshot, now); err != nil {
		t.Fatalf("direct snapshot insert: %v", err)
	}

	run := monitorRunRecord{
		ID:          "run-extracted",
		TriggerKind: "manual",
		Status:      "running",
		StartedAtMs: 1200,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create monitor run: %v", err)
	}
	run.Status = "success"
	if _, err := store.PersistMonitorRunResults(ctx, run, nil, []monitorResourceSnapshot{snapshot}, nil); err != nil {
		t.Fatalf("persist snapshot via run results: %v", err)
	}

	direct := readStoredMonitorSnapshot(t, store, "")
	viaRun := readStoredMonitorSnapshot(t, store, "run-extracted")
	// Normalize ID/RunID so projection fields are compared directly.
	direct.ID, direct.RunID = 0, ""
	viaRun.ID, viaRun.RunID = 0, ""
	if !reflect.DeepEqual(direct, viaRun) {
		t.Fatalf("snapshot projection differs between entry points\ndirect:  %#v\nviaRun:  %#v", direct, viaRun)
	}
}

func readStoredMonitorSnapshot(t *testing.T, store *testMongoStore, runID string) monitorResourceSnapshot {
	t.Helper()
	var doc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}, {Key: "snap.run_id", Value: runID}},
	).Decode(&doc); err != nil {
		t.Fatalf("read stored snapshot %q: %v", runID, err)
	}
	return monitorSnapshotFromMongo(doc.Snap)
}

func float64Ptr(value float64) *float64 { return &value }
