package server

import (
	"context"
	"database/sql"
	"encoding/json"
)

// monitorSnapshotStore is the storage boundary for resource snapshots. Run
// facts and lifecycle events remain owned by PersistMonitorRunResults, while
// this interface owns the canonical monitor_resource_snapshots projection.
type monitorSnapshotStore interface {
	InsertResourceSnapshot(context.Context, *sql.Tx, string, monitorResourceSnapshot) error
}

type sqlMonitorSnapshotStore struct{}

var _ monitorSnapshotStore = sqlMonitorSnapshotStore{}

func (sqlMonitorSnapshotStore) InsertResourceSnapshot(
	ctx context.Context,
	tx *sql.Tx,
	runID string,
	snapshot monitorResourceSnapshot,
) error {
	tagsJSON, _ := json.Marshal(snapshot.Tags)
	detailsJSON, _ := json.Marshal(sanitizeMonitorEvidence(snapshot.Details))
	_, err := tx.ExecContext(ctx, `INSERT INTO monitor_resource_snapshots(
		cluster, instance, asset_id, asset_name, asset_kind, strategy, collector_method,
		collected_at_ms, run_id, status,
		cpu_cores, cpu_total_cores, cpu_percent,
		memory_used_bytes, memory_total_bytes, memory_percent,
		disk_used_bytes, disk_total_bytes, disk_percent,
		net_bytes_per_sec, disk_iops, disk_latency_ms, gpu_percent,
		response_time_ms, error_rate, active_connections, requests_per_sec,
		uptime_seconds, load_1m, os_info, kernel_info, tags_json, details_json
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		snapshot.Cluster, snapshot.Instance, snapshot.AssetID, snapshot.AssetName, snapshot.AssetKind, snapshot.Strategy, snapshot.CollectorMethod,
		snapshot.CollectedAtMs, runID, snapshot.Status,
		snapshot.CPUCores, snapshot.CPUTotalCores, snapshot.CPUPercent,
		snapshot.MemoryUsedBytes, snapshot.MemoryTotalBytes, snapshot.MemoryPercent,
		snapshot.DiskUsedBytes, snapshot.DiskTotalBytes, snapshot.DiskPercent,
		snapshot.NetBytesPerSec, snapshot.DiskIOPS, snapshot.DiskLatencyMs, snapshot.GPUPercent,
		snapshot.ResponseTimeMs, snapshot.ErrorRate, snapshot.ActiveConnections, snapshot.RequestsPerSec,
		snapshot.UptimeSeconds, snapshot.Load1m, snapshot.OSInfo, snapshot.KernelInfo, string(tagsJSON), string(detailsJSON),
	)
	return err
}

// insertMonitorResourceSnapshot keeps the existing package-local entrypoint
// for callers outside the extracted run-result path. It uses the same storage
// implementation, so all snapshot writes retain one canonical SQL boundary.
func insertMonitorResourceSnapshot(ctx context.Context, tx *sql.Tx, runID string, snapshot monitorResourceSnapshot) error {
	return (sqlMonitorSnapshotStore{}).InsertResourceSnapshot(ctx, tx, runID, snapshot)
}
