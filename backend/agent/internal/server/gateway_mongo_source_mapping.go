package server

// gatewayMongoSourceMapping is the Phase 1 source coverage manifest. The
// source schema has 81 SQL tables, while MongoDB intentionally stores a small
// number of aggregate documents. The importer and parity verifier will use
// this mapping once the Mongo runtime is implemented.
var gatewayMongoSourceMapping = map[string]string{
	"users": "users", "tokens": "users",
	"grants": "targets", "agent_instances": "targets", "agent_instance_assignments": "targets",
	"agent_status": "targets", "agent_connection_events": "targets", "agent_enrollments": "targets",
	"edge_agent_status": "targets", "edge_enrollments": "targets", "edge_routes": "targets",
	"edge_route_revision": "targets", "proxy_routes": "targets",
	"credentials": "credentials", "credential_versions": "credentials", "credential_grants": "credentials",
	"credential_verifications": "credentials", "credential_materializations": "credentials",
	"credential_bundles": "credentials", "credential_bundle_items": "credentials",
	"inventory_machine_credentials": "credentials", "inventory_machine_login_accounts": "credentials",
	"inventory_machine_login_key": "credentials",
	"monitor_schedules":           "runs", "monitor_schedule_machines": "runs", "monitor_runs": "runs",
	"monitor_run_items": "runs", "monitor_resource_snapshots": "runs",
	"inspection_metric_points": "observations", "platform_load_samples": "observations",
	"asset_monitor_series": "observations", "asset_monitor_samples": "observations",
	"asset_monitor_rules": "observations", "asset_monitor_alerts": "observations",
	"agent_observations":         "observations",
	"inventory_image_registries": "assets", "inventory_image_repositories": "assets",
	"inventory_machines": "assets", "inventory_import_attempts": "assets", "inventory_machine_tags": "assets",
	"cluster_inventory_sources": "assets", "cluster_inventory_namespaces": "assets",
	"inventory_node_links": "assets", "inventory_business_systems": "assets",
	"inventory_business_deployments": "assets", "asset_coverage_registers": "assets",
	"asset_coverage_baselines": "assets", "asset_coverage_cluster_versions": "assets",
	"asset_runtime_snapshots": "assets", "asset_runtime_bindings": "assets",
	"machine_diagnostic_bindings": "assets", "machine_diagnostic_samples": "assets",
	"agent_resource_state": "assets", "inventory_cluster_profiles": "assets",
	"inventory_resource_catalog": "assets", "inventory_agent_assets": "assets",
	"platform_skills": "skills", "platform_mcp_servers": "skills", "platform_plugin_config": "skills",
	"platform_plugin_overrides": "skills", "platform_model_policy": "skills",
	"target_model_policies": "skills", "platform_skill_policies": "skills",
	"platform_skill_target_bindings": "skills",
	"detached_tasks":                 "executions", "execution_records": "executions", "upgrade_operations": "executions",
	"scheduler_jobs": "executions", "scheduler_job_leases": "executions", "scheduler_issues": "executions",
	"git_repos": "executions", "release_tickets": "executions", "release_events": "executions",
	"audit_events": "audit_events", "agent_resource_audit": "audit_events",
	"platform_events": "outbox", "webhook_endpoints": "outbox", "webhook_subscriptions": "outbox",
	"webhook_deliveries":        "outbox",
	"gateway_schema_migrations": "system_state", "gateway_secret_key_check": "system_state",
}

var gatewayMongoAggregateCollections = map[string]struct{}{
	"users": {}, "targets": {}, "credentials": {}, "runs": {}, "observations": {},
	"assets": {}, "skills": {}, "executions": {}, "audit_events": {}, "outbox": {}, "system_state": {},
}
