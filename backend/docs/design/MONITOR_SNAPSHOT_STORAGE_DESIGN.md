# Monitor Snapshot Storage Boundary

`PersistMonitorRunResults` (`gateway_mongo_monitor_store.go`) owns the atomic run-persistence boundary: it records monitor run items, run status, schedule state, platform outbox events, generic `EvidenceEnvelope.series[]` metric samples, and derived `monitor_resource_snapshots` documents inside the frozen MongoDB `runs`, `observations`, and `outbox` collections.

Metric projection and standard host/container snapshot derivation remain encapsulated in `monitor_metric_store.go` (`buildInspectionMetricSnapshot` over the frozen declarative `standardResourceSnapshotProjectors` table), while retention pruning and tenant-scoped read queries stay in their dedicated store methods.
