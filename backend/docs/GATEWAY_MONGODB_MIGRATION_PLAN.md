# Gateway MongoDB migration plan

Status: implementation plan and fail-closed migration contract. This document does not authorize a production cutover.

## Current truth

DoOps Gateway control-plane data is stored by `GatewayStore` through `database/sql`. The supported backends are SQLite and MySQL only. The existing MongoDB driver is used by DoSql for user-managed MongoDB targets and is not a Gateway persistence backend.

The Gateway store contains authentication, grants, credentials, agents, assets, skills, webhooks, audit records, monitor schedules, monitor runs, inspection items, metrics, alerts, and platform events. File-first inspection artifacts remain under the configured Gateway data directory and are indexed by the SQL store.

Adding `mongodb` to `DOOPS_GATEWAY_STORE` before the full implementation would create a partial backend and hide missing persistence paths. The selector must continue to reject unsupported values.

## Migration boundary

The target is a MongoDB replica set that provides transactions, retryable writes, TLS with certificate verification, and an operator-managed backup. A standalone MongoDB deployment is not an acceptable Gateway target because monitor run persistence spans multiple collections.

The Mongo implementation must cover every Gateway domain before cutover:

- users, tokens, grants, agents, enrollment and credentials
- cluster, machine, business and Kubernetes asset inventory
- platform skills, plugins, webhooks and execution records
- monitor schedules, runs, run items, artifacts, snapshots, metric points, series, rules, alerts and platform events
- audit records, retention and exports
- schema/version state and operational backup metadata

## Required phases

The repository now provides a read-only preflight gate:

```text
DOOPS_GATEWAY_MONGODB_URI='mongodb://.../doops_gateway?tls=true' \
DOOPS_GATEWAY_MONGODB_DATABASE='doops_gateway' \
doops-gateway store mongo-preflight -confirm-database doops_gateway
```

The command never prints the URI and fails when the URI is missing or invalid, TLS is disabled, the server is not a replica set, transactions are unavailable, the database cannot be listed, or the destination contains any collection. It does not enable MongoDB runtime storage. The runtime opener uses a separate existing-database validation path after migration, so a populated database with the expected schema marker can be reopened safely.

After the Mongo runtime bootstrap is prepared, the offline migration command
is:

```text
DOOPS_GATEWAY_MYSQL_DSN='...' \
DOOPS_GATEWAY_MONGODB_URI='mongodb://.../doops_gateway?tls=true' \
DOOPS_GATEWAY_MONGODB_DATABASE='doops_gateway' \
doops-gateway store mongo-migrate \
  -confirm-source-database zjcm \
  -confirm-destination-database doops_gateway \
  -source-data-dir /var/lib/doops-gateway/mysql-data \
  -target-data-dir /var/lib/doops-gateway/mongodb-data
```

The command reads both connection strings only from environment variables,
requires the Mongo destination to be empty, imports all 81 source tables into
the eleven aggregate collections, and verifies per-table counts and stable
digests in source-row order before reporting success. The source snapshot uses
MySQL repeatable-read isolation so a long read does not take serializable range
locks. It does not change `DOOPS_GATEWAY_STORE` or
switch a running Gateway. When both data-directory flags are supplied, the
`artifacts/`, `skills/`, and `audit/` trees are copied and verified by byte
count and SHA-256. The two data-directory flags are required as a pair and the
destination cannot be nested under the source.

### Phase 0 status — inventory captured 2026-12-06

The current Gateway implementation has 674 Go files under
`backend/agent/internal/server`, with 135 runtime files importing
`database/sql`. The complete native MySQL schema and SQLite fixture each
declare 81 tables. SQLite creates an initial inline subset and then loads the
embedded asset/monitor/resource schema, so the inline bootstrap subset must
not be mistaken for the complete SQLite surface. The source-to-collection
mapping must cover all 81 objects and their foreign keys, triggers, uniqueness
rules, and seed rows before a MongoDB runtime is enabled.

The inventory has identified direct SQL transaction coupling in monitor run
persistence, credential lifecycle, audit lifecycle, webhook outbox, asset and
inventory changes, machine diagnostics, agent orchestration, and topology
reads. These paths currently accept `*sql.DB` or `*sql.Tx` directly. The
MongoDB implementation therefore requires a persistence contract and cannot
be added by extending the backend selector.

File-first state is part of the persistence contract. Inspection artifacts are
stored below `artifacts/`, audit documents below `audit/`, and persisted Skill
packages below `skills/` under the Gateway data directory. The MongoDB mapping
must retain stable references, hashes, sizes, and retention metadata for these
files, and backup/restore must cover them together with the database snapshot.

The detailed working ledger is kept in the ignored local file
`.local/mongodb-gateway-migration-progress.md` so each continuation can
rebuild the migration state without relying on chat history.

The Phase 1 source-to-aggregate manifest is maintained in
[GATEWAY_MONGODB_SOURCE_MAPPING.md](design/GATEWAY_MONGODB_SOURCE_MAPPING.md).
It intentionally maps the 81-table SQL surface into a smaller set of MongoDB
aggregates and must be updated together with the importer and parity verifier.

### Phase 0 — contract freeze

Inventory every current table, query, transaction, trigger, uniqueness rule, retention job, backup path and file-first artifact reference. Record the source SQL digest and a stable export timestamp. No runtime behavior changes in this phase.

### Phase 1 — persistence contract

Introduce a persistence contract independent of `database/sql`. Define document IDs, ownership keys, tenant/target authorization predicates, collection names, unique indexes, time-series indexes, and transaction boundaries. Keep startup fail-closed until an implementation satisfies the contract.

The minimum transaction boundaries are:

1. create a monitor run
2. persist run items, artifacts, metric points, snapshots, schedule result and the idempotent `inspection.run.finished` event
3. rotate or revoke credentials and clean materializations
4. append and finish an audit record

### Phase 2 — Mongo implementation and parity

Implement `MongoGatewayStore` against the contract. Require a replica-set transaction capability check at startup. Add collection/index bootstrap that is versioned and idempotent. Every read and write path currently using `GatewayStore` must resolve through the contract. No SQL fallback is allowed.

### Phase 3 — offline migration

Export one consistent SQLite or MySQL snapshot. Import into an empty Mongo database. The migration must fail closed when the destination is non-empty, indexes are missing, the source schema is unknown, or any sensitive payload appears in migration logs.

The verifier must compare:

- collection and source-table coverage
- row/document counts
- stable IDs and ownership keys
- monitor schedule/run/item relationships
- metric and alert time ranges
- audit record counts and digests
- artifact index references and file hashes
- credential ciphertext presence without exposing plaintext

### Phase 4 — staging Mongo-only

Run Gateway with Mongo as the only configured persistence backend. Verify login, token use, Agent registration and reconnect, target grants, credentials, audit reads, skill registration, scheduled inspection, manual run, retest, metric charts, alerts, webhooks, exports and retention.

Any missing collection, index, transaction capability, or parity mismatch must stop startup or fail the verification. The old SQL store may remain as a backup input, but it must not receive runtime writes during this phase.

### Phase 5 — production cutover

Before the maintenance window:

1. stop schedule dispatch
2. create and integrity-check the final SQL snapshot
3. run the migration into a new Mongo database
4. run the full parity verifier
5. start the Mongo-only Gateway from an immutable build
6. verify health, authentication, target reconnects, credentials, a manual inspection, a scheduled inspection, metrics, alert delivery, webhook delivery and audit reads

Rollback restores the previous Gateway build and the untouched SQL snapshot. A cutover is unsuccessful when any verification is missing, when a run cannot be queried by ID, when a credential lifecycle step fails, or when a persistence error is only logged without a terminal record.

## Failure and rollback rules

- Unsupported `DOOPS_GATEWAY_STORE` values fail during startup.
- Missing Mongo URI, TLS material, replica-set transactions or required indexes fail during startup.
- Migration never overwrites a non-empty destination.
- Runtime errors never switch to SQLite or MySQL.
- A failed migration leaves the source unchanged and the destination marked unusable.
- A failed cutover stops new scheduling before rollback. It does not delete the source snapshot.

## Acceptance scenarios

### Scheduled inspection success

Given a due schedule, when the Gateway claims it and the Agent returns evidence, then one terminal run, one item per target, artifacts, metrics, the idempotent platform event, webhook delivery and a finished audit record are queryable from MongoDB.

### Scheduled inspection failure

Given a due schedule and an execution or persistence error, when the scheduler returns, then the run is terminal `failed` with a persisted failure item and sanitized reason, the schedule records the failure, and the audit record is finished with an error. A claim failure without a run still creates a failed scheduler audit record.

### Denied or unavailable target

Given a schedule whose target is offline or no longer authorized, when it executes, then the run is queryable as `failed` or `partial` with the target-level reason. It must not be reported as success and must not silently retry through another target.

### Mongo unavailable

Given an unavailable Mongo replica set or failed transaction capability check, when Gateway starts or persists a run, then it fails closed with a stable error category. No SQL backend receives a fallback write.
