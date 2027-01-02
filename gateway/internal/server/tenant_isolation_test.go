package server

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestTenantIsolationTargetBoundSystemSkillsAndPlugins(t *testing.T) {
	f := monitorEngineFixture(t)
	tenantA := f.user(t, "tenant-a", ScopeGrant{Cluster: "dev", Instance: "node-a"})
	tenantB := f.user(t, "tenant-b", ScopeGrant{Cluster: "dev", Instance: "node-b"})

	// Given admin binds built-in system skill inspect-k8s-cluster exclusively to dev/admin-node.
	f.http(t, f.admin, "PUT", "/v1/skills/inspect-k8s-cluster/targets", `{
		"target_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "admin-node"}]
	}`, 200)

	// Then admin still sees inspect-k8s-cluster in skills list, detail, and plugins.
	f.http(t, f.admin, "GET", "/v1/skills/inspect-k8s-cluster", "", 200)
	adminSkillsRaw := f.http(t, f.admin, "GET", "/v1/skills", "", 200)
	var adminSkills struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	if err := json.Unmarshal(adminSkillsRaw, &adminSkills); err != nil {
		t.Fatalf("decode admin skills: %v", err)
	}
	foundAdmin := false
	for _, sk := range adminSkills.Skills {
		if sk.Slug == "inspect-k8s-cluster" {
			foundAdmin = true
		}
	}
	if !foundAdmin {
		t.Fatalf("admin should still see target-bound system skill inspect-k8s-cluster")
	}

	// When tenant-b (granted only dev/node-b) queries /v1/skills, /v1/skills/<slug>, and /v1/plugins,
	// Then inspect-k8s-cluster is completely hidden while target_mode=all inspect-host remains visible.
	f.http(t, tenantB, "GET", "/v1/skills/inspect-k8s-cluster", "", 404)
	f.http(t, tenantB, "GET", "/v1/skills/inspect-host", "", 200)

	tenantBSkillsRaw := f.http(t, tenantB, "GET", "/v1/skills", "", 200)
	var tenantBSkills struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	if err := json.Unmarshal(tenantBSkillsRaw, &tenantBSkills); err != nil {
		t.Fatalf("decode tenant-b skills: %v", err)
	}
	hasK8s, hasVM := false, false
	for _, sk := range tenantBSkills.Skills {
		if sk.Slug == "inspect-k8s-cluster" {
			hasK8s = true
		}
		if sk.Slug == "inspect-host" {
			hasVM = true
		}
	}
	if hasK8s {
		t.Fatalf("tenant-b must NOT see target-bound system skill inspect-k8s-cluster")
	}
	if !hasVM {
		t.Fatalf("tenant-b must still see target_mode=all system skill inspect-host")
	}

	tenantBPluginsRaw := f.http(t, tenantB, "GET", "/v1/plugins", "", 200)
	var tenantBPlugins struct {
		Plugins []struct {
			ID string `json:"id"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(tenantBPluginsRaw, &tenantBPlugins); err != nil {
		t.Fatalf("decode tenant-b plugins: %v", err)
	}
	hasK8sPlugin, hasVMPlugin := false, false
	for _, p := range tenantBPlugins.Plugins {
		if p.ID == "skill.inspect-k8s-cluster" {
			hasK8sPlugin = true
		}
		if p.ID == "skill.inspect-host" {
			hasVMPlugin = true
		}
	}
	if hasK8sPlugin {
		t.Fatalf("tenant-b must NOT see declarative plugin skill.inspect-k8s-cluster in /v1/plugins")
	}
	if !hasVMPlugin {
		t.Fatalf("tenant-b must still see declarative plugin skill.inspect-host in /v1/plugins")
	}

	// When admin adds dev/node-b alongside dev/admin-node,
	// Then tenant-b sees inspect-k8s-cluster with ONLY dev/node-b in its visible bindings (admin-node redacted).
	f.http(t, f.admin, "PUT", "/v1/skills/inspect-k8s-cluster/targets", `{
		"target_mode": "targets",
		"targets": [
			{"cluster": "dev", "instance": "admin-node"},
			{"cluster": "dev", "instance": "node-b"}
		]
	}`, 200)
	detailBRaw := f.http(t, tenantB, "GET", "/v1/skills/inspect-k8s-cluster", "", 200)
	var detailB struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(detailBRaw, &detailB); err != nil {
		t.Fatalf("decode tenant-b detail: %v", err)
	}
	if len(detailB.Skill.TargetBindings) != 1 || detailB.Skill.TargetBindings[0].Instance != "node-b" {
		t.Fatalf("tenant-b bindings = %+v, want only dev/node-b", detailB.Skill.TargetBindings)
	}
	// tenant-a still cannot see it.
	f.http(t, tenantA, "GET", "/v1/skills/inspect-k8s-cluster", "", 404)

	// Given tenant-b uploads a brand-new custom skill (default target_mode=targets, empty allowlist),
	// Then tenant-b STILL sees and manages their own custom skill while tenant-a gets 404.
	f.http(t, tenantB, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "tenant-b-own-tool",
		"scope": "custom",
		"category": "ops",
		"skill_md": "---\nname: Tenant B Own Tool\ndescription: Private custom skill\n---\n# Own Tool\n"
	}`, 200)
	f.http(t, tenantB, "GET", "/v1/skills/tenant-b-own-tool", "", 200)
	f.http(t, tenantA, "GET", "/v1/skills/tenant-b-own-tool", "", 404)
}

func TestTenantIsolationMonitorOverviewSchedulesAndRunProjection(t *testing.T) {
	f := monitorEngineFixture(t)
	ctx := context.Background()
	tenantB := f.user(t, "tenant-b", ScopeGrant{Cluster: "dev", Instance: "node-b"})
	noGrantUser, err := f.store.CreateUser("no-grant")
	if err != nil {
		t.Fatalf("create no-grant user: %v", err)
	}
	noGrant, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: noGrantUser.ID, Name: "no-grant"})
	if err != nil {
		t.Fatalf("create no-grant token: %v", err)
	}

	nowMs := time.Now().UTC().UnixMilli()

	// Seed 3 enabled schedules: admin-only, multi-target (admin + node-b), and all_online.
	f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Admin Only Check",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "admin-node"}],
		"skills": ["inspect-host"],
		"interval_seconds": 900,
		"enabled": true
	}`, 200)
	f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Shared Target Check",
		"scope_mode": "targets",
		"targets": [
			{"cluster": "dev", "instance": "admin-node"},
			{"cluster": "dev", "instance": "node-b"}
		],
		"skills": ["inspect-host"],
		"interval_seconds": 900,
		"enabled": true
	}`, 200)
	f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Fleet Baseline Check",
		"scope_mode": "all_online",
		"skills": ["inspect-host"],
		"interval_seconds": 900,
		"enabled": true
	}`, 200)
	f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "SSH Fleet Check",
		"scope_mode": "ssh_machines",
		"skills": ["inspect-host"],
		"interval_seconds": 900,
		"enabled": true
	}`, 200)

	// Seed 2 runs: one admin-only critical run, and one multi-target run (admin critical + node-b warning).
	adminRun := monitorRunRecord{
		ID:           "run_admin_only",
		TriggerKind:  "scheduled",
		TriggeredBy:  "system",
		Status:       "critical",
		Skills:       []string{"inspect-host"},
		TotalTargets: 1,
		TotalAssets:  1,
		FailedChecks: 1,
		PassedChecks: 2,
		StartedAtMs:  nowMs - 8000,
		FinishedAtMs: nowMs - 7000,
		DurationMs:   1000,
		Summary:      "发现 1 项严重异常、0 项告警，通过 2 项",
	}
	if err := f.store.CreateMonitorRun(ctx, adminRun); err != nil {
		t.Fatalf("create adminRun: %v", err)
	}
	if _, err := f.store.PersistMonitorRunResults(ctx, adminRun, []monitorRunItemRecord{
		{
			RunID: adminRun.ID, Cluster: "dev", Instance: "admin-node",
			AssetID: "inspect-host", AssetName: "主机巡检", AssetKind: "skill",
			Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", Status: "critical",
			StartedAtMs: nowMs - 8000, FinishedAtMs: nowMs - 7000,
			Checks: []api.MonitorInspectCheck{
				{ID: "c1", Name: "Disk", Status: "critical"},
				{ID: "c2", Name: "CPU", Status: "pass"},
				{ID: "c3", Name: "Mem", Status: "pass"},
			},
		},
	}, nil, nil); err != nil {
		t.Fatalf("persist adminRun: %v", err)
	}

	fleetRun := monitorRunRecord{
		ID:             "run_fleet_shared",
		TriggerKind:    "scheduled",
		TriggeredBy:    "system",
		Status:         "critical",
		Skills:         []string{"inspect-host"},
		TotalTargets:   2,
		TotalAssets:    2,
		PassedChecks:   10,
		WarningChecks:  1,
		FailedChecks:   1,
		MetricsWritten: 50,
		StartedAtMs:    nowMs - 4000,
		FinishedAtMs:   nowMs - 3000,
		DurationMs:     1000,
		Summary:        "发现 1 项严重异常、1 项告警，通过 10 项",
	}
	if err := f.store.CreateMonitorRun(ctx, fleetRun); err != nil {
		t.Fatalf("create fleetRun: %v", err)
	}
	fleetRun.AIAnalysis = &monitorRunAIAnalysis{
		Status: "completed", SessionID: "test-fleet-analysis",
		TargetCluster: "dev", TargetInstance: "admin-node",
		VerdictLevel: "incident", Summary: "admin-node disk critical, node-b sysctl warning",
		ActionableItems: []monitorRunAIActionableItem{{Severity: "incident", Asset: "admin-node", Title: "Disk critical"}},
	}
	if _, err := f.store.PersistMonitorRunResults(ctx, fleetRun, []monitorRunItemRecord{
		{
			RunID: fleetRun.ID, Cluster: "dev", Instance: "admin-node",
			AssetID: "inspect-host", AssetName: "主机巡检", AssetKind: "skill",
			Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", Status: "critical",
			StartedAtMs: nowMs - 4000, FinishedAtMs: nowMs - 3500,
			Checks: []api.MonitorInspectCheck{
				{ID: "a1", Name: "Disk", Status: "critical"},
				{ID: "a2", Name: "CPU", Status: "pass"},
				{ID: "a3", Name: "Mem", Status: "pass"},
				{ID: "a4", Name: "Net", Status: "pass"},
			},
		},
		{
			RunID: fleetRun.ID, Cluster: "dev", Instance: "node-b",
			AssetID: "inspect-host", AssetName: "主机巡检", AssetKind: "skill",
			Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", Status: "warning",
			StartedAtMs: nowMs - 4000, FinishedAtMs: nowMs - 3500,
			Checks: []api.MonitorInspectCheck{
				{ID: "b1", Name: "Sysctl", Status: "warning"},
				{ID: "b2", Name: "CPU", Status: "pass"},
				{ID: "b3", Name: "Mem", Status: "pass"},
				{ID: "b4", Name: "Disk", Status: "pass"},
				{ID: "b5", Name: "IO", Status: "pass"},
				{ID: "b6", Name: "Net", Status: "pass"},
				{ID: "b7", Name: "Proc", Status: "pass"},
				{ID: "b8", Name: "Uptime", Status: "pass"},
			},
		},
	}, nil, nil); err != nil {
		t.Fatalf("persist fleetRun: %v", err)
	}

	if _, err := f.store.Collection("runs").UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.name", Value: "Fleet Baseline Check"},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "schedule.last_run_id", Value: fleetRun.ID},
		{Key: "schedule.last_status", Value: "critical"},
	}}}); err != nil {
		t.Fatalf("seed Fleet Baseline Check last_run_id: %v", err)
	}

	// 1. Schedules: tenant-b sees 2 schedules (admin-only and unscoped ssh_machines hidden; shared schedule's targets redacted to node-b only).
	var schedB struct {
		Schedules []monitorScheduleRecord `json:"schedules"`
	}
	if err := json.Unmarshal(f.http(t, tenantB, "GET", "/v1/monitor/schedules", "", 200), &schedB); err != nil {
		t.Fatalf("decode tenant-b schedules: %v", err)
	}
	if len(schedB.Schedules) != 2 {
		t.Fatalf("tenant-b schedules count = %d, want 2 (%+v)", len(schedB.Schedules), schedB.Schedules)
	}
	for _, sc := range schedB.Schedules {
		if sc.Name == "Admin Only Check" || sc.Name == "SSH Fleet Check" {
			t.Fatalf("tenant-b must not see %s", sc.Name)
		}
		if sc.CreatedBy != "" {
			t.Fatalf("non-admin schedule %s leaked created_by=%q", sc.Name, sc.CreatedBy)
		}
		if sc.Name == "Fleet Baseline Check" && sc.LastStatus != "warning" {
			t.Fatalf("Fleet Baseline Check last_status = %q, want projected tenant warning", sc.LastStatus)
		}
		if sc.Name == "Shared Target Check" {
			if len(sc.Targets) != 1 || sc.Targets[0].Instance != "node-b" {
				t.Fatalf("Shared Target Check targets = %+v, want only dev/node-b", sc.Targets)
			}
		}
	}

	// User with zero grants sees 0 schedules (not even all_online).
	var schedNone struct {
		Schedules []monitorScheduleRecord `json:"schedules"`
	}
	if err := json.Unmarshal(f.http(t, noGrant, "GET", "/v1/monitor/schedules", "", 200), &schedNone); err != nil {
		t.Fatalf("decode no-grant schedules: %v", err)
	}
	if len(schedNone.Schedules) != 0 {
		t.Fatalf("no-grant schedules count = %d, want 0", len(schedNone.Schedules))
	}

	// 2. Monitor Overview counters: scoped strictly to caller's visible schedules and runs.
	var ovAdmin, ovB, ovNone monitorOverviewResponse
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/monitor/overview?range=24h", "", 200), &ovAdmin); err != nil {
		t.Fatalf("decode admin overview: %v", err)
	}
	if ovAdmin.Summary.ActiveSchedules != 4 || ovAdmin.Summary.TotalRuns != 2 {
		t.Fatalf("admin overview summary = schedules:%d runs:%d, want 4/2", ovAdmin.Summary.ActiveSchedules, ovAdmin.Summary.TotalRuns)
	}

	if err := json.Unmarshal(f.http(t, tenantB, "GET", "/v1/monitor/overview?range=24h", "", 200), &ovB); err != nil {
		t.Fatalf("decode tenant-b overview: %v", err)
	}
	if ovB.Summary.ActiveSchedules != 2 || ovB.Summary.TotalRuns != 1 {
		t.Fatalf("tenant-b overview summary = schedules:%d runs:%d, want 2/1", ovB.Summary.ActiveSchedules, ovB.Summary.TotalRuns)
	}
	if len(ovB.RecentRuns) != 1 || ovB.RecentRuns[0].ID != fleetRun.ID || ovB.RecentRuns[0].TotalTargets != 1 || ovB.RecentRuns[0].Status != "warning" {
		t.Fatalf("tenant-b overview recent_runs = %+v, want projected 1-target warning run", ovB.RecentRuns)
	}

	if err := json.Unmarshal(f.http(t, noGrant, "GET", "/v1/monitor/overview?range=24h", "", 200), &ovNone); err != nil {
		t.Fatalf("decode no-grant overview: %v", err)
	}
	if ovNone.Summary.ActiveSchedules != 0 || ovNone.Summary.TotalRuns != 0 {
		t.Fatalf("no-grant overview summary = schedules:%d runs:%d, want 0/0", ovNone.Summary.ActiveSchedules, ovNone.Summary.TotalRuns)
	}
	if len(ovNone.RecentRuns) != 0 {
		t.Fatalf("no-grant recent runs = %d, want 0", len(ovNone.RecentRuns))
	}

	// 3. Run list & detail projection + IDOR + status filter oracle check.
	f.http(t, tenantB, "GET", "/v1/monitor/runs/run_admin_only", "", 404)
	f.http(t, noGrant, "GET", "/v1/monitor/runs/run_fleet_shared", "", 404)

	var detailB struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(f.http(t, tenantB, "GET", "/v1/monitor/runs/run_fleet_shared", "", 200), &detailB); err != nil {
		t.Fatalf("decode tenant-b run detail: %v", err)
	}
	if len(detailB.Items) != 1 || detailB.Items[0].Instance != "node-b" {
		t.Fatalf("tenant-b detail items = %+v, want only dev/node-b", detailB.Items)
	}
	if detailB.Run.TotalTargets != 1 || detailB.Run.TotalAssets != 1 ||
		detailB.Run.PassedChecks != 7 || detailB.Run.WarningChecks != 1 || detailB.Run.FailedChecks != 0 ||
		detailB.Run.Status != "warning" || detailB.Run.Summary != "发现 1 项告警，通过 7 项" {
		t.Fatalf("tenant-b projected detail run = %+v, want 1-target warning (7 pass, 1 warn, 0 fail)", detailB.Run)
	}

	// Status filter must match projected tenant status (no oracle for hidden admin critical status).
	var critRuns, warnRuns, noGrantRuns, adminRuns struct {
		Runs []monitorRunRecord `json:"runs"`
	}
	if err := json.Unmarshal(f.http(t, noGrant, "GET", "/v1/monitor/runs", "", 200), &noGrantRuns); err != nil || len(noGrantRuns.Runs) != 0 {
		t.Fatalf("no-grant runs = %d, want 0, err=%v", len(noGrantRuns.Runs), err)
	}
	if err := json.Unmarshal(f.http(t, tenantB, "GET", "/v1/monitor/runs?status=critical", "", 200), &critRuns); err != nil {
		t.Fatalf("decode tenant-b critical runs: %v", err)
	}
	if len(critRuns.Runs) != 0 {
		t.Fatalf("tenant-b ?status=critical leaked hidden admin critical status: %+v", critRuns.Runs)
	}
	if err := json.Unmarshal(f.http(t, tenantB, "GET", "/v1/monitor/runs?status=warning", "", 200), &warnRuns); err != nil {
		t.Fatalf("decode tenant-b warning runs: %v", err)
	}
	if len(warnRuns.Runs) != 1 || warnRuns.Runs[0].ID != fleetRun.ID || warnRuns.Runs[0].Summary != "发现 1 项告警，通过 7 项" {
		t.Fatalf("tenant-b ?status=warning = %+v, want projected fleetRun", warnRuns.Runs)
	}
	if ovB.RecentRuns[0].AIAnalysis != nil || warnRuns.Runs[0].AIAnalysis != nil || detailB.Run.AIAnalysis != nil {
		t.Fatal("partial target visibility must omit shared AI analysis from overview, list and detail")
	}

	// Admin still sees unmodified global summary & counts on fleetRun.
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/monitor/runs", "", 200), &adminRuns); err != nil {
		t.Fatalf("decode admin runs: %v", err)
	}
	var detailAdmin struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/monitor/runs/run_fleet_shared", "", 200), &detailAdmin); err != nil {
		t.Fatalf("decode admin run detail: %v", err)
	}
	if len(detailAdmin.Items) != 2 || detailAdmin.Run.TotalTargets != 2 || detailAdmin.Run.Status != "critical" || detailAdmin.Run.FailedChecks != 1 {
		t.Fatalf("admin run detail = %+v (items=%d), want global 2-target critical", detailAdmin.Run, len(detailAdmin.Items))
	}
	if len(ovAdmin.RecentRuns) != 2 || len(adminRuns.Runs) != 2 {
		t.Fatalf("admin recent/list counts = %d/%d, want 2/2", len(ovAdmin.RecentRuns), len(adminRuns.Runs))
	}
	for view, run := range map[string]monitorRunRecord{"overview": ovAdmin.RecentRuns[0], "list": adminRuns.Runs[0], "detail": detailAdmin.Run} {
		if run.ID != fleetRun.ID || !reflect.DeepEqual(run.AIAnalysis, fleetRun.AIAnalysis) {
			t.Fatalf("admin %s must preserve the full shared AI analysis for %s", view, fleetRun.ID)
		}
	}
}
