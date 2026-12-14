package server

import (
	_ "embed"
)

//go:embed gateway_sqlite_asset_schema.sql
var gatewaySQLiteAssetSchemaSQL string

//go:embed gateway_sqlite_asset_monitor_upgrade.sql
var gatewaySQLiteAssetMonitorUpgradeSQL string

// gatewaySchemaBaselineVersion is the single ledger row a database carries
// until incremental migrations exist. Every store that migrate() opens is at
// this revision, whichever dialect it runs on.
const gatewaySchemaBaselineVersion = "0001_baseline"

// A legacy agent_status must be upgraded by the operator before any startup DDL.

// INT-82a: addressable executions survive a Gateway restart, so GET
// /v1/executions/<id> answers after the process comes back. terminal is
// the stored JSON-RPC terminal envelope, never a command line.

// monitor_schedules.strategies_json 已退役：SF-09 起不再读写，保留以兼容既有库（老库升级/冻结导出不删列）。

// The bootstrap rows (the migration ledger baseline and the edge route
// revision) are seeded once, at the end of this function, from
// gatewayStoreBootstrapRows. They used to be written here and in migrateEdge,
// which the MySQL install path never ran; see gateway_store_bootstrap.go.

// INT-87: SQLite files created before the truncation marker keep the flag at
// 0 and the original size at 0, which reads back as "not truncated" exactly
// like the rows written before the columns existed.

// INT-82b: a row written before this column existed reads back with an
// empty owner, i.e. "unbound", never "some other process".

// INT-108: legacy agent tokens written before user_id became NULLable could
// store '' instead of NULL, which violates FOREIGN KEY(user_id) REFERENCES
// users(id) in both SQLite pragma_foreign_key_check and MySQL strict FK.

// Apply the idempotent asset/inventory/monitoring/resource-sync schema inside
// a single transaction so fresh and upgraded SQLite deployments match MySQL
// startup parity atomically without paying per-statement WAL commits.

// The startup seeds (bootstrap rows, built-in system skills, built-in MCP
// servers, audit index maintenance) live in one shared list so the MySQL
// install path runs exactly the same set; see gateway_runtime_seed.go.

// ensureAssetMonitorSeriesSchema upgrades legacy SQLite asset_monitor_series
// tables whose CHECK constraints predate device dimensions, disk I/O,
// container/agent_host origins, or database metrics. Fresh databases already
// pass the rolled-back probe without running any DDL.
