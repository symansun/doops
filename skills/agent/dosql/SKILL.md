---
name: dosql
description: DoSql 数据库结构治理与数据变更引擎。通过统一 Go 内核与 MCP（mcp_dosql_read / mcp_dosql_exec）对 MySQL、PostgreSQL、Kingbase、OpenGauss、MongoDB、Oracle、SQL Server 执行读写、一键结构探索、结构探测与对比、表内容比对、规范门禁、分批回填与多环境幂等迁移。
metadata:
  family: executable
  runtime: go
  mcp_domain: dosql
---

# DoSql Agent (DoOps Managed Go Runtime)

> **Scope & Runtime Boundary**: This skill is the **DoOps Gateway-managed Go runtime (`dosql`)** embedded inside the DoOps Agent process. Use it for all online DoOps Gateway targets via `doops sql`, Web Console, or MCP (`mcp_dosql_read` / `mcp_dosql_exec`). Do **not** route online DoOps tasks to standalone offline local Node executors (such as local `dosql-agent` 0.2.28 reading `~/.config/dosql/connections.json`), and never fall back to local connection files.

DoSql is a built-in database governance and change engine inside the DoOps Agent
runtime. The user authenticates once to the DoOps Gateway, selects a Gateway
target, and routes database tasks through `doops sql` or the `dosql` MCP domain
(`mcp_dosql_read` and `mcp_dosql_exec`). DoSql does not implement a second login
or target authorization system: one Gateway target grant authorizes operations on
that target and its bound database credentials.

The canonical skill name and DoOps domain are both `dosql`. Load `Skill name=dosql`.
Use the bound credential resource name or `credential_id` as `credential_ref`;
`grant_id` and `version_id` are audit metadata, not credential selectors.

Never fall back to `Bash`, `kubectl`, `psql`, `mysql`, `mongosh`, or local
connection files to bypass DoSql's policy gate, timeouts, version journal, and
automatic statement recorder.

## Entry-Point Write Boundaries & Receipts

| Entry point | Plan / Read-only modes | Write / Dry-run modes | Required receipt & evidence |
| --- | --- | --- | --- |
| CLI (`doops sql`) | `--mode discover\|query\|plan\|inspect\|diff\|datadiff\|status\|versions\|history\|lint` (`--request` supports `discover`/`query`/`plan`; `--database` is sent as structured `sql_database`) | `--mode apply --sql/--file [--verify] [--dry-run]`, `--mode migrate --dir <path> [--dry-run] [--release-tag <tag>]`, `--mode backfill [--dry-run]`, `--mode apply --copy-from` (CLI `--mode apply` requires explicit `--sql`/`--file`, never translates `--request`) | Direct JSON report (`operation_id`, `version`, `committed`, `applied`/`total`, `verification_status`, `business_verified`, `evidence_path`, `record_warnings`). |
| Web Console (`数据库 → 数据库操作`) | `只读查询` (`query`), `扫描发现` (`discover`), `变更计划` (`plan`) + structured SQL editor & cross-env compare | `预演回滚` (`operation=apply` + `sql_dry_run=true`, server-enforced rollback), `执行变更` (`operation=apply`, requires explicit confirmation & blocks dry-run intent conflict) | Sends locked `sql_database`, `sql_credential`, and `sql_database_asset_id`; attested `mcp_dosql_exec` tool evidence (`doops.verified-mutation`). |
| Agent MCP (`dosql` domain) | `mcp_dosql_read` (`query`, `discover`, `explore`, `inspect`, `diff`, `datadiff`, `status`, `versions`, `history`, `lint`; available in both ordinary `ask` and `dosql` sessions via ephemeral `0600` runtime leases) | `mcp_dosql_exec` (`apply`, `migrate`, `backfill`, `lint`; only injected when prompt `operation=apply` & `skill=dosql`; `sql_dry_run=true` forces `dry_run=true` server-side) | Attested `doops.tool-attestation/v2` + `structuredContent` (`operationId`, `committed`, `dryRun`, `verificationStatus`, `businessVerified`). On missing evidence, inspect `operation_id` via `history` before retrying. |

## Operation Routing

All CLI (`doops sql`), Web Console, and MCP (`mcp_dosql_read` / `mcp_dosql_exec`)
calls execute directly in-process through the unified Go `internal/dosql` engine.

| User intent | CLI route | MCP route | Behavior |
| --- | --- | --- | --- |
| Apply schema / data changes (DDL, DML, stored routines, mysqldump) | `doops sql --mode apply --sql/--file` | `mcp_dosql_exec operation=apply` | Enforces `.dosql/policy.yaml` (with audited `--override-rule` + `--override-reason`), supports batches up to 4 MiB, MySQL `DELIMITER` / `BEGIN..END` / standalone `/*!40101 SET ... */`, Oracle PL/SQL `/`, MSSQL `GO`, automatic segmentation for mixed MySQL DDL+DML and PG non-transactional `CONCURRENTLY`/`VACUUM`, per-request `--lock-timeout` (sets both row lock and MySQL MDL `lock_wait_timeout`) and `--statement-timeout`, records committed/rolled-back statement status (`committed: true/false`), takes a version in the journal, and persists a `SchemaIR` snapshot. Verification queries report `verification_status=query_executed_unasserted` and `business_verified=false` alongside raw values rather than falsely claiming business assertions passed. |
| Chunked large-table data backfill | `doops sql --mode backfill --table <t> --set '<expr>'` | `mcp_dosql_exec operation=backfill` | Updates large integer-key tables in small primary-key cursor transactions with optional `--where`, `--batch-size`, `--throttle`, `--start-after`, and `--dry-run`. On mid-run failure, records and reports `committed_batches`, `committed_rows`, `last_key`, and `--start-after` resume cursor. |
| Multi-environment idempotent migration | `doops sql --mode migrate --dir <path> [--dry-run] [--release-tag <tag>]` | `mcp_dosql_exec operation=migrate` (`migrations`: workspace-relative dir e.g. `.dosql/migrations` or JSON array) | Executes pending `V00N__desc.sql` / `.mongo.json` files. `dosql.sum` checksum state is explicitly distinguished as `verified`, `missing`, or `mismatch`; release runs (`--release-tag` or `--require-checksum`) fail closed with `dosql_migrate_sum_missing` unless `--allow-missing-checksum` is passed. `--dry-run` rolls back without modifying `_dosql_schema_history`. Resume advances only on committed segments. |
| Audit SQL against governance policy | `doops sql --mode lint --sql/--file` | `mcp_dosql_read` or `mcp_dosql_exec` `operation=lint` | Runs `.dosql/policy.yaml` checks (`forbid_unbounded_update_delete`, `require_primary_key`, `require_charset_utf8mb4`, `forbid_float_types`, `require_concurrent_index`, `expand_contract_guard`) and previews execution segments. |
| Inspect live database schema | `doops sql --mode inspect` | `mcp_dosql_read operation=inspect` (`summary_only`, `tables`) | Runs batched catalog queries (`information_schema` / `pg_catalog`) to return canonical `SchemaIR` (tables, columns, indexes, FKs, estimated rows, deterministic `schema_hash`) and migration ledger (`_dosql_schema_history` first, then legacy tables). Pass `summary_only: true` for compact table counts or `tables` to narrow output. |
| Compare schemas / detect drift | `doops sql --mode diff [--from latest] [--to live]` | `mcp_dosql_read operation=diff` | Compares versioned `SchemaIR` snapshots (`vN`, `latest`) or live DB, orders incremental DDL by FK topology, flags destructive changes (including DECIMAL integer narrowing), preserves generated expressions/collations/PG comments, and flags unverified migration ledgers instead of claiming identical. |
| Compare table row content | `doops sql --mode datadiff --source <src> --database <dst> --table <t> [--generate-fix] [--include-deletes]` | `mcp_dosql_read operation=datadiff` (`generate_fix`, `include_deletes`) | Compares integer-key tables via chunked `COUNT(*) + BIT_XOR(MD5(...))` pushdown, recursive bisection, row merge-join, and optional `fix_sql` generation. `DELETE` statements are disabled by default (`include_deletes: false`) and only generated when explicitly requested. |
| Check migration status, version journal, or SQL history | `doops sql --mode status\|versions\|history [--all-sessions]` | `mcp_dosql_read operation=status\|versions\|history` (`all_sessions`, `migrations`) | Inspects `_dosql_schema_history` pending files, hash-chained version journal, and secret-sanitized recorded SQL statement logs (explicitly reporting `total`, `limit`, `truncated`, and `committed`). |
| Initialize project governance workspace | `doops sql --mode init [--project-dir <dir>]` | — (local repo scaffold via CLI) | Scaffolds `<project>/.dosql/{policy.yaml,README.md,schema/,migrations/}` idempotently without credentials; CLI auto-discovers `.dosql/policy.yaml` and `.dosql/migrations` when flags are omitted. |
| Pack recorded SQL history into migration file | `doops sql --mode pack [--out <dir>] --desc <slug> [--all-sessions]` | — (local repo write via CLI) | Turns committed (`committed != false`) `apply` mutating statements from untruncated history into `V00N__<slug>.sql` (or `.mongo.json`) and atomically updates `dosql.sum`. Tracks `(operation_id, seq)` watermarks so distinct identical operations are preserved while repeated packs on the same history range do not create duplicate versions. |
| Copy whole tables between bound databases | `doops sql --mode apply --copy-from <src> --database <dst> --tables a,b` | — | Streams batches directly between two same-engine databases on the target without passing rows through the model. |
| Discover database workloads & bound credentials | `doops sql --mode discover` | `mcp_dosql_read operation=discover` | Scans non-Secret Kubernetes metadata and returns Gateway-authorized `bound_credentials` metadata (works on both K8s and standalone Linux targets). Never reads Secret values. |
| One-shot schema & sample exploration | — | `mcp_dosql_read operation=explore` (`keywords`, `max_tables`, `sample_rows`) | Lists non-template databases on the instance, ranks matching tables/comments/columns by keywords, and returns bounded redacted sample rows in a single call (MySQL / PostgreSQL / Kingbase / OpenGauss). For shared instance credentials anchored on default server databases (`mysql`/`postgres`/`kingbase`) with no explicit single-DB grant lock, `explore` automatically scans business databases and read-only `explore`/`inspect`/`query` accept any validated sibling `database_name` on the same authorized instance. |
| Read business data | `doops sql --mode query --sql '...'` | `mcp_dosql_read operation=query` | Runs read-only statements in a read-only transaction with bounded row output (200 rows), typed `values` preserving SQL `NULL` vs `""` vs `"NULL"`, and audit recording. |

## Standard Playbook for AI Agents

0. **Locate database & credential metadata first**: when the user names a business system, database, or credential remark without giving an exact `credential_ref`, call `mcp_doops_inventory_search` (scoped strictly to the current user's authorized targets, zero plaintext secrets) to confirm the exact database metadata and bound credential resource name before running DoSql tools.
1. **Before writing DDL or DML**: call `mcp_dosql_read operation=inspect` (returns MySQL/PG tables, columns, indexes, and foreign keys) and `operation=versions` / `status` to know live table structure, current version, and pending migrations.
2. **Validate with Policy-as-Code**: run `operation=lint` before executing mutations; fix `error` findings (e.g. missing `WHERE` clause—keywords inside string literals or comments do not bypass checks) rather than overriding them unless the operator provides an explicit audit reason. Policy is enforced on both `apply` and `migrate`.
3. **Prefer safe execution primitives**:
   - Mixed MySQL DDL + DML backfill runs cleanly via automatic segmentation; review per-segment `atomic` and `committed` results.
   - For large-table updates, prefer `operation=backfill` (chunked PK cursor) over a single huge `UPDATE`.
   - For PostgreSQL indexes on live tables, use `CREATE INDEX CONCURRENTLY` (automatically executed outside a transaction block).
4. **MongoDB**: submit structured `mongo_operation` (a single JSON document object or a JSON array of documents for batch execution). Raw JavaScript (`$where`, `$function`, `$accumulator`) is rejected.
   - Single-document example: `{"operation": "query", "credential_ref": "app-mongo", "engine": "mongodb", "database_name": "app", "mongo_operation": {"collection": "users", "action": "find", "filter": {"active": true}, "limit": 20}}`
   - Batch array example: `{"operation": "apply", "credential_ref": "app-mongo", "engine": "mongodb", "database_name": "app", "mongo_operation": [{"collection": "users", "action": "updateOne", "filter": {"_id": "u1"}, "update": {"$set": {"status": "ok"}}}]}`
5. **Pack & roll out across environments**: after validating changes in dev, guide the operator to pack committed `apply` history via `doops sql --mode pack --desc <slug>` into `.dosql/migrations/` (which generates `dosql.sum`), then roll out idempotently via `status` -> `migrate [--dry-run] [--baseline <n>] [--resume] --release-tag <tag>` (`--release-tag` or `--require-checksum` enforces `dosql.sum` presence and integrity).
6. **Verify post-change state**: run `operation=diff` (`latest` vs `live` or `vN`) to detect drift, `operation=datadiff` for cross-database table consistency, and read-back `operation=query` against acceptance criteria.
7. **Truthful reporting**: report exact `operation_id`, `version`, `committed`, `applied`/`total`, `segments`, `verification_status`, `business_verified`, `schema_hash`, `evidence_path`, `record_warnings`, and any `partially_committed` note from tool output. Never claim success when a tool returned an error, missing evidence (inspect `operation_id` via `history` first), or unknown outcome; never equate `verification_status=query_executed_unasserted` with a passed business assertion.

## DBA Read-Only Diagnostic Queries (via `mcp_dosql_read operation=query`)

When troubleshooting database slowness, lock contention, connection exhaustion, or disk growth, run bounded read-only queries through `mcp_dosql_read operation=query` (200-row cap, 5s lock wait, 60s statement timeout):

| Dimension | MySQL | PostgreSQL |
|---|---|---|
| Active sessions & slow queries | `SHOW FULL PROCESSLIST` | `SELECT pid, usename, state, wait_event_type, now() - query_start AS dur, left(query, 200) FROM pg_stat_activity WHERE state <> 'idle' ORDER BY dur DESC LIMIT 50` |
| Lock contention | `SELECT * FROM information_schema.INNODB_TRX ORDER BY trx_started LIMIT 30` | `SELECT blocked.pid, blocking.pid AS blocker_pid, left(blocked.query, 150) FROM pg_stat_activity blocked JOIN pg_stat_activity blocking ON blocking.pid = ANY(pg_blocking_pids(blocked.pid)) LIMIT 30` |
| Database / table size | `SELECT table_schema, table_name, round((data_length+index_length)/1048576, 1) AS mb FROM information_schema.tables ORDER BY (data_length+index_length) DESC LIMIT 20` | `SELECT relname, pg_size_pretty(pg_total_relation_size(relid)) AS total FROM pg_catalog.pg_statio_user_tables ORDER BY pg_total_relation_size(relid) DESC LIMIT 20` |
| Replication lag | `SHOW REPLICA STATUS` (or `SHOW SLAVE STATUS`) | `SELECT client_addr, state, pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn) AS replay_lag_bytes FROM pg_stat_replication` |

Note: `EXPLAIN ANALYZE` on DML (`INSERT`/`UPDATE`/`DELETE`) is rejected in read-only mode because it executes the write; use plain `EXPLAIN <sql>` or `EXPLAIN ANALYZE SELECT ...`.

## Target & Credential Boundaries

- Database credentials are DoOps managed credentials (`create -> put -> grant -> verify -> promote`). Pass only resource names or `credential_id`; never print or store passwords, URIs, or tokens.
- Server-side `dosql_resolution` pins `credential_ref`, `engine`, and `database_name` when `--database` is specified; do not guess or switch databases on binding failure.
- MySQL URI/JDBC query parameters (`tls`, `useSSL`, `sslMode`, `charset`, `loc`, `parseTime`) are preserved into the driver DSN; unsupported parameters fail closed instead of silently downgrading TLS.
- Persistent Agent state (`versions/`, `history/`, `snapshots/`, `drivers/`) is unified under `DOOPS_DOSQL_STATE_DIR` (Helm `dosql.stateDir`) when configured as an absolute path, or falls back to legacy `.doops-dosql-versions` / `.doops-dosql-drivers` beside the workspace root.
- Detailed operational contract: [DOOPS_USAGE_GUIDE.md](../../../backend/docs/DOOPS_USAGE_GUIDE.md#dosql-直接执行-sql) and [DOSQL_ENGINE_SPEC.md](../../../backend/docs/design/DOSQL_ENGINE_SPEC.md).
