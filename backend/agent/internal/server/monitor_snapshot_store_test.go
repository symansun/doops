package server

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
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
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin legacy transaction: %v", err)
	}
	if err := insertMonitorResourceSnapshot(ctx, tx, "run-legacy", snapshot); err != nil {
		t.Fatalf("legacy snapshot insert: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit legacy transaction: %v", err)
	}

	tx, err = store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin extracted transaction: %v", err)
	}
	writer := monitorSnapshotStore(sqlMonitorSnapshotStore{})
	if err := writer.InsertResourceSnapshot(ctx, tx, "run-extracted", snapshot); err != nil {
		t.Fatalf("extracted snapshot insert: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit extracted transaction: %v", err)
	}

	legacy := readStoredMonitorSnapshot(t, store.db, "run-legacy")
	extracted := readStoredMonitorSnapshot(t, store.db, "run-extracted")
	if !reflect.DeepEqual(legacy, extracted) {
		t.Fatalf("snapshot projection differs between entry points\nlegacy:   %#v\nextracted: %#v", legacy, extracted)
	}
}

func readStoredMonitorSnapshot(t *testing.T, db *sql.DB, runID string) []any {
	t.Helper()
	row := db.QueryRow(`SELECT cluster, instance, asset_id, asset_name, asset_kind, strategy, collector_method,
		collected_at_ms, status, cpu_cores, cpu_total_cores, cpu_percent,
		memory_used_bytes, memory_total_bytes, memory_percent,
		disk_used_bytes, disk_total_bytes, disk_percent,
		net_bytes_per_sec, disk_iops, disk_latency_ms, gpu_percent,
		response_time_ms, error_rate, active_connections, requests_per_sec,
		uptime_seconds, load_1m, os_info, kernel_info, tags_json, details_json
		FROM monitor_resource_snapshots WHERE run_id=?`, runID)
	values := make([]any, 32)
	destinations := make([]any, len(values))
	for i := range values {
		destinations[i] = &values[i]
	}
	if err := row.Scan(destinations...); err != nil {
		t.Fatalf("read stored snapshot %s: %v", runID, err)
	}
	return values
}

func float64Ptr(value float64) *float64 { return &value }
