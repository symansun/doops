package server

// INT-48 contract: metrics_written is the number of metric rows a run left
// behind. Skill-driven runs persist their metrics into inspection_metric_points
// and the bridged snapshots, so a run whose metrics are readable from
// /v1/monitor/metrics must never report 0.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func openWrittenTestStore(t *testing.T) *testMongoStore {
	t.Helper()
	return openTestGatewayStore(t)
}

func writtenTestRun(store *testMongoStore, t *testing.T, runID string) monitorRunRecord {
	t.Helper()
	run := monitorRunRecord{
		ID:           runID,
		TriggerKind:  "manual",
		TriggeredBy:  "metrics-admin",
		Status:       "success",
		StartedAtMs:  1764000000000,
		FinishedAtMs: 1764000001000,
	}
	if err := store.CreateMonitorRun(context.Background(), run); err != nil {
		t.Fatalf("create monitor run: %v", err)
	}
	return run
}

func writtenTestItem(runID string) monitorRunItemRecord {
	return monitorRunItemRecord{
		RunID:           runID,
		Cluster:         "local",
		Instance:        "host-metrics",
		AssetID:         "inspect-host",
		AssetName:       "host-metrics",
		AssetKind:       "vm",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		StartedAtMs:     1764000000100,
		FinishedAtMs:    1764000000900,
		Status:          "pass",
		Checks:          []api.MonitorInspectCheck{{ID: "host.cpu_memory", Status: "pass", Detail: "ok"}},
		Evidence:        map[string]any{"skill_slug": "inspect-host"},
	}
}

func countRunRows(t *testing.T, store *testMongoStore, table, runID string) int {
	t.Helper()
	ctx := context.Background()
	var (
		n   int64
		err error
	)
	switch table {
	case "inspection_metric_points":
		n, err = store.Collection("observations").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "inspection_metric_point"},
			{Key: "metric.run_id", Value: runID},
		})
	case "monitor_resource_snapshots":
		n, err = store.Collection("runs").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "monitor_resource_snapshot"},
			{Key: "snap.run_id", Value: runID},
		})
	default:
		t.Fatalf("unsupported table %q", table)
	}
	if err != nil {
		t.Fatalf("count %s rows: %v", table, err)
	}
	return int(n)
}

// TestMonitorRunCountsInspectionMetricRows pins the whole definition: the
// returned count, the persisted column, and the rows actually present in the
// metric series and snapshot tables agree.
func TestMonitorRunCountsInspectionMetricRows(t *testing.T) {
	store := openWrittenTestStore(t)
	const runID = "run_metrics_written_skill"
	artifact := `{"status":"pass","metrics":[
		{"key":"cpu_percent","value":42.5,"unit":"%"},
		{"key":"memory_percent","value":61.2,"unit":"%"},
		{"key":"disk_percent","value":71,"unit":"%"},
		{"key":"load_1m","value":1.75}
	]}`
	run := writtenTestRun(store, t, runID)
	item := writtenTestItem(runID)
	item.ArtifactJSON = json.RawMessage(artifact)

	written, err := store.PersistMonitorRunResults(context.Background(), run, []monitorRunItemRecord{item}, nil, nil)
	if err != nil {
		t.Fatalf("persist run: %v", err)
	}
	points := countRunRows(t, store, "inspection_metric_points", runID)
	snapshots := countRunRows(t, store, "monitor_resource_snapshots", runID)
	if points != 4 {
		t.Fatalf("inspection_metric_points rows = %d, want 4", points)
	}
	if snapshots != 1 {
		t.Fatalf("bridged snapshot rows = %d, want 1", snapshots)
	}
	if written != points+snapshots {
		t.Fatalf("metrics_written = %d, want %d (points %d + snapshots %d)", written, points+snapshots, points, snapshots)
	}
	var runDoc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "monitor_run"}, {Key: "run.id", Value: runID}},
	).Decode(&runDoc); err != nil {
		t.Fatalf("read stored metrics_written: %v", err)
	}
	if runDoc.Run.MetricsWritten != written {
		t.Fatalf("stored metrics_written = %d, want the returned %d", runDoc.Run.MetricsWritten, written)
	}
}

// TestMonitorRunWithStrategySnapshotSkipsTheBridge keeps the counter honest when
// the caller already supplied a richer snapshot for the same target: the bridge
// is skipped, so the count is the series rows plus that one supplied snapshot.
func TestMonitorRunWithStrategySnapshotSkipsTheBridge(t *testing.T) {
	store := openWrittenTestStore(t)
	const runID = "run_metrics_written_snapshot"
	artifact := `{"status":"pass","metrics":[
		{"key":"cpu_percent","value":11.5,"unit":"%"},
		{"key":"memory_percent","value":22.5,"unit":"%"}
	]}`
	run := writtenTestRun(store, t, runID)
	item := writtenTestItem(runID)
	item.ArtifactJSON = json.RawMessage(artifact)
	provided := []monitorResourceSnapshot{{
		Cluster:         "local",
		Instance:        "host-metrics",
		AssetID:         "inspect-host",
		AssetKind:       "vm",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
	}}

	written, err := store.PersistMonitorRunResults(context.Background(), run, []monitorRunItemRecord{item}, provided, nil)
	if err != nil {
		t.Fatalf("persist run: %v", err)
	}
	points := countRunRows(t, store, "inspection_metric_points", runID)
	snapshots := countRunRows(t, store, "monitor_resource_snapshots", runID)
	if points != 2 {
		t.Fatalf("inspection_metric_points rows = %d, want 2", points)
	}
	if snapshots != 1 {
		t.Fatalf("snapshot rows = %d, want 1 (the supplied snapshot only)", snapshots)
	}
	if written != points+snapshots {
		t.Fatalf("metrics_written = %d, want %d", written, points+snapshots)
	}
}
