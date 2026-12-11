# Gateway SQL source to MongoDB aggregate mapping

Status: Phase 1 draft. This mapping intentionally compresses the legacy SQL
surface into eleven MongoDB aggregates. It is the source coverage manifest for
the importer and parity verifier.

| MongoDB collection | Source tables |
| --- | --- |
| `users` | `users`, `tokens` |
| `targets` | `grants`, `agent_instances`, `agent_instance_assignments`, `agent_status`, `agent_connection_events`, `agent_enrollments`, `edge_agent_status`, `edge_enrollments`, `edge_routes`, `edge_route_revision`, `proxy_routes` |
| `credentials` | `credentials`, `credential_versions`, `credential_grants`, `credential_verifications`, `credential_materializations`, `credential_bundles`, `credential_bundle_items`, `inventory_machine_credentials`, `inventory_machine_login_accounts`, `inventory_machine_login_key` |
| `runs` | `monitor_schedules`, `monitor_schedule_machines`, `monitor_runs`, `monitor_run_items`, `monitor_resource_snapshots` |
| `observations` | `inspection_metric_points`, `platform_load_samples`, `asset_monitor_series`, `asset_monitor_samples`, `asset_monitor_rules`, `asset_monitor_alerts`, `agent_observations` |
| `assets` | `inventory_image_registries`, `inventory_image_repositories`, `inventory_machines`, `inventory_import_attempts`, `inventory_machine_tags`, `cluster_inventory_sources`, `cluster_inventory_namespaces`, `inventory_node_links`, `inventory_business_systems`, `inventory_business_deployments`, `asset_coverage_registers`, `asset_coverage_baselines`, `asset_coverage_cluster_versions`, `asset_runtime_snapshots`, `asset_runtime_bindings`, `machine_diagnostic_bindings`, `machine_diagnostic_samples`, `agent_resource_state`, `inventory_cluster_profiles`, `inventory_resource_catalog`, `inventory_agent_assets` |
| `skills` | `platform_skills`, `platform_mcp_servers`, `platform_plugin_config`, `platform_plugin_overrides`, `platform_model_policy`, `target_model_policies`, `platform_skill_policies`, `platform_skill_target_bindings` |
| `executions` | `detached_tasks`, `execution_records` |
| `audit_events` | `audit_events`, `agent_resource_audit` |
| `outbox` | `platform_events`, `webhook_endpoints`, `webhook_subscriptions`, `webhook_deliveries` |
| `system_state` | `gateway_schema_migrations`, `gateway_secret_key_check` |

## Mapping rules

- A source table must appear exactly once in this manifest. Embedded arrays and
  subdocuments keep the source primary key in a `source_id` field until the
  parity verifier has checked stable identity.
- SQL join rows with independent authorization or lifecycle state become
  subdocuments with their own stable IDs. They do not become standalone
  collections by default.
- `runs` stores low-volume run state and file references. High-volume samples
  and time-series points use `observations` with compound target/metric/time
  indexes.
- `audit_events` remains append-oriented. `platform_events` and webhook
  delivery state stay in `outbox` because their retry and idempotency lifecycle
  is coupled.
- Credential payloads remain encrypted bytes. The importer may verify
  ciphertext presence and digest, but it must never decrypt or log payloads.
- Artifact, audit-document, and Skill contents remain under the Gateway data
  directory. Mongo documents store relative paths, digests, sizes, and
  retention fields.

## Retired SQL tables in upgraded databases

Upgraded production MySQL databases may retain legacy tables removed from the
current 74-table schema (`gateway_mysql_schema.sql`). Those tables are optional
on fresh installs and are classified explicitly by exact table name:

- **Retired empty tables** (`git_repos`, `inspection_items`, `inspection_plans`,
  `inspection_receipts`, `inspection_runs`, `inspection_scope`,
  `personal_asset_records`, `release_events`, `release_tickets`,
  `scheduler_issues`, `scheduler_job_leases`, `scheduler_jobs`): permitted only
  when empty (`0` rows), skipped from row import, and recorded in
  `retired_empty_tables` in the migration report. Any non-empty row fails closed
  (`gateway_mongodb_retired_table_non_empty`).
- **Retired append-only history table** (`upgrade_operations`): optional in
  the source schema; when present, its rows are archived into `audit_events` as
  `kind: "source_row"` documents and verified by row count and SHA-256 digest
  through `VerifyGatewayMongoMigration`.
- Any other unmapped table fails closed (`gateway_mongodb_source_table_unmapped`).

## Parity requirements

The importer must emit a manifest containing source table, source row count,
destination collection, document count, stable-key digest, and skipped-row
count. A non-zero skipped-row count fails the migration unless the row is
explicitly classified as an obsolete SQL-only index record in this document.

The verifier must check cross-aggregate references for users, targets,
credentials, grants, schedules, runs, artifacts, events, and audit records.
It must also check that each file reference exists and matches its recorded
digest and byte count.
