# Gateway MongoDB persistence contract

Status: Phase 1 draft, based on the 2026-12-06 Phase 0 inventory.

This document defines the contract that must exist before
`DOOPS_GATEWAY_STORE=mongodb` can be accepted. It does not enable MongoDB
runtime storage and it does not authorize a production cutover.

## Store boundary

`GatewayStore` currently exposes domain operations while each implementation
directly uses `*sql.DB` and `*sql.Tx`. The MongoDB implementation must preserve
the domain operation behavior and move transaction ownership into a persistence
contract. HTTP handlers, authentication, authorization, Agent orchestration,
and monitor execution must depend on that contract rather than SQL handles.

The contract has three layers.

1. **Document operations** provide typed reads, inserts, updates, deletes,
   pagination, and unique-key checks for one domain.
2. **Unit of work** provides a context-bound transaction for operations that
   must commit together.
3. **File references** provide artifact, audit-document, and Skill package
   metadata without placing file contents into MongoDB documents.

No caller may obtain a raw Mongo client or SQL handle from the contract.

The first code boundary is `monitorPersistence`. `GatewayHub` now uses this
interface for schedule, run, metric, audit, target-authorization, Skill, and
image-ledger operations. The current `GatewayStore` satisfies it, so SQLite and
MySQL behavior remain unchanged. A future MongoDB `runs` aggregate must satisfy
the same interface before it can be selected at runtime.

The Agent registration path now has a separate `targetPersistence` boundary.
It covers enrollment verification, online/offline state, heartbeat flushing,
target authorization, load samples, and the audit lifecycle used for rejected
registrations. The current SQL store satisfies it. This is the first step
toward replacing the `targets` aggregate without exposing raw SQL handles to
the Agent registry.

The Skills, MCP servers, plugins, model policy, and target-binding paths now
use `skillsPersistence` (`GatewayHub.skillsStore`), removing direct `*GatewayStore`
and `readDB()` coupling from those HTTP and delivery paths while keeping the
SQL store implementation behind the contract.

The admin, account, token, audit, webhook-management, and agent-orchestration
handlers now use `adminPersistence` (`GatewayHub.adminStore`), replacing direct
`*GatewayStore` and `h.store.db` access in `audit_access.go`.

The image-ledger HTTP handlers now use `imageLedgerPersistence`
(`GatewayHub.imageLedgerStore`) for registry/repository queries, access checks,
schedule lookups, and audit calls.

The runtime, proxy-routing, sensitive-filter, detached-task, execution-resume,
terminal-AI, upgrade-audit, registry-delivery, COS, SQL-compare, and SSH-login
handlers now use `runtimePersistence` (`GatewayHub.runtimeStore`).

Phase 2 has started with `MongoGatewayStore` implementing `auditPersistence`
(`StartAudit` and `FinishAudit` against `audit_events` plus an atomic
`system_state` counter), `authPersistence` (`users` and `tokens` documents in the
`users` collection), `webhookPersistence` (`ClaimDueWebhookDelivery`,
`CompleteWebhookDelivery`, `FailWebhookDelivery`, `NextWebhookDueAt`, and
`PruneWebhookData` on the `outbox` collection), `targetPersistence`
(`agent_status`, `agent_connection_events`, `agent_enrollment`, and `grant`
documents in `targets`, `agent_resource_state` in `assets`, and
`platform_load_sample` in `observations`), `credentialPersistence`
(`credential`, `credential_version`, `credential_grant`,
`credential_verification`, `credential_materialization`, and `credential_bundle`
documents in `credentials`, `platform_model_policy` updates in `skills`, plus
`validateUserTokenAuth` and `secretGCM`), and `skillsPersistence`
(`platform_mcp_server` with AAD-encrypted env/headers, `platform_skill`,
`platform_skill_policy`, `platform_skill_target_binding`,
`platform_plugin_config`, `platform_plugin_override`, `platform_model_policy`,
and `target_model_policy` in `skills`, plus `LookupUserNameByID` and
`ListMonitorSchedules`), and `imageLedgerPersistence` (`inventory_image_registry`
and `inventory_image_repository` aggregates in `assets` plus
`IngestImageDiscoveryResult` and `ResolveImageDiscoveryEnvForTarget`), and `monitorPersistence` (`monitor_schedule`, `monitor_run`, `monitor_run_item`,
and `monitor_resource_snapshot` in `runs`, `inspection_metric_point` in
`observations`, plus `RecordPlatformSkillRun` and `ListMonitorTargetsByTags`),
and `runtimePersistence` (`ListAuditFiltered` on `audit_events`,
`ActiveRegistryBindings`, `resolveMachineLogin`, and
`resolveMachineManagedSSHCredential` on `assets`/`credentials`, `ProxyRoute`
operations on `targets`, and `SensitiveFilter` configuration in `system_state`),
and `adminPersistence` (`startMutationAudit`/`LoadManifestAudit` on `audit_events`,
users/tokens/grants management in `users`/`targets`/`system_state`, offline agent
status archive/decommission, agent orchestration & assignments, and webhook
endpoint/outbox management — all 10 of 10 persistence contracts implemented on
`MongoGatewayStore`), plus `GatewayRuntimeStore` runtime wiring across
`GatewayHub`, `ClientService`, `EdgeRegistry`, `executionRegistry`,
`detachedTaskRegistry`, `audit_purge`, and `gatewaycmd`. `DOOPS_GATEWAY_STORE=mongodb`
is enabled in `OpenGatewayRuntimeStore`, enforcing fail-closed TLS, replica-set,
master-key, and writable `DOOPS_GATEWAY_DATA_DIR` checks on startup.

## Target MongoDB collections

The 81-table SQL schema is the source coverage boundary, not the target
MongoDB shape. The target model deliberately uses a small number of aggregate
collections. Join tables and SQL-only indexes are embedded into their owning
documents when they do not have an independent lifecycle.

| Collection | Aggregates | Required invariants |
| --- | --- | --- |
| `users` | users and login token metadata | user identity and token hashes remain stable |
| `targets` | Agent instances, enrollment, status, assignments, grants, connection events, edge and proxy route state | target identity and authorization predicates remain stable |
| `credentials` | credential metadata, encrypted versions, grants, bundles, materializations, verifications | ciphertext stays opaque, active version is unique, revocation cleans materializations |
| `runs` | monitor schedules, embedded run items, artifact references, inspection metrics, snapshots, alerts, and platform-event references | run relationships, terminal state, idempotency, and time ranges remain queryable |
| `observations` | high-volume resource observations and time-series samples | target identity, metric key, timestamp, and retention policy are indexed |
| `assets` | machines, clusters, namespaces, workloads, business systems, images, diagnostics, coverage, catalog attributes, node links, and tags | target identity, revision, ownership, and optimistic concurrency remain stable |
| `skills` | Skill metadata and file references, MCP servers, plugin configuration, model and Skill policies, target bindings | package digest, ownership, policy scope, and target bindings remain isolated |
| `executions` | detached tasks, execution records, upgrades, scheduler jobs and leases, issues, release tickets and events | execution ownership, lease fencing, and terminal state are durable and idempotent |
| `audit_events` | append-only audit records and lifecycle state | audit IDs, actor context, status transitions, and retention are durable |
| `outbox` | webhook endpoints, subscriptions, deliveries, and event delivery state | event and delivery idempotency keys prevent duplicate side effects |
| `system_state` | schema version, encrypted-key marker metadata, and backup/cutover markers | bootstrap is versioned and fail-closed |

The initial target is eleven collections. A later split is allowed only when a
measured access pattern or document-size limit requires it. A source table may
be embedded, merged, or represented as an index inside one of these aggregates,
but the importer and parity verifier must record the mapping explicitly and
must not silently drop a source table.

## Transaction boundaries

The following units must be atomic on MongoDB transactions.

- Claim due schedules and advance their lease fields in `runs`.
- Create a monitor run and update its embedded run items, artifact references,
  metric references, schedule result, outbox event, and audit completion.
- Create, rotate, promote, revoke, and clean up a credential lifecycle in one
  `credentials` transaction.
- Append and finish an audit record in `audit_events`, including its
  idempotency marker.
- Update an `outbox` delivery record and its attempt state.
- Apply an authorized asset or inventory mutation in `assets` with its
  revision check and audit event.
- Update a target status, observation revision, and connection event in the
  `targets` aggregate.

Each unit must define its retry behavior. A retryable transaction error may be
retried only when the operation has an idempotency key. A non-retryable error
must leave a terminal record where the current SQL implementation records one.

## Index and authorization requirements

Every collection must define indexes for its stable ID, ownership key, target
identity, lifecycle state, and time-range access where applicable. Unique
indexes must cover at least:

- user names and token IDs
- cluster/instance target identity
- credential names and active version identity
- grant identity and active binding identity
- schedule IDs and due-claim identity
- run IDs and `(schedule_id, trigger_kind, due)` identity
- platform event idempotency keys
- webhook delivery idempotency keys

Authorization predicates are part of the contract. Reads and writes must apply
the same `(user, cluster, instance)` target boundary and tenant projection that
the current Gateway enforces. A collection query without its authorization
predicate is a contract violation.

## File-first references

MongoDB documents store only stable metadata for files.

- Inspection artifacts keep relative path, SHA-256, byte count, media type,
  truncation state, and retention timestamps.
- Audit documents keep the file pointer and record digest while sensitive
  payloads remain in the existing file-first path.
- Skill packages keep the package slug, revision, content digest, and relative
  storage directory.

The migration verifier must check file existence and hashes against the source
data directory. MongoDB runtime writes must fail when a referenced file cannot
be materialized or verified.

## Gating conditions

The runtime selector remains fail-closed until all contract operations have a
Mongo implementation and parity coverage. The implementation must pass:

- collection and index bootstrap checks
- source-to-Mongo count and stable-key parity checks
- credential ciphertext and file-reference checks
- monitor success, failure, denied-target, and unavailable-Mongo scenarios
- staging tests proving that SQL receives no runtime writes
