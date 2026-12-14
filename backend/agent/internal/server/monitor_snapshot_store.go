package server

// monitorSnapshotStore is the storage boundary for resource snapshots. Run
// facts and lifecycle events remain owned by PersistMonitorRunResults, while
// this interface owns the canonical monitor_resource_snapshots projection.

type sqlMonitorSnapshotStore struct{}

// insertMonitorResourceSnapshot keeps the existing package-local entrypoint
// for callers outside the extracted run-result path. It uses the same storage
// implementation, so all snapshot writes retain one canonical SQL boundary.
