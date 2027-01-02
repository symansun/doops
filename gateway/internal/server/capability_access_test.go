package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCapabilityAccessPolicyMatrix(t *testing.T) {
	t.Run("plugin.yaml validates access allowlist and supports general non-security platform_admin", func(t *testing.T) {
		validYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.platform-billing-audit
  name: 平台计费审计
  category: ops
  access: platform_admin
  icon: shield
ui:
  slots: {}
`
		manifest, rawJSON, err := parseSkillUIManifestYAML("platform-billing-audit", validYAML)
		if err != nil {
			t.Fatalf("expected valid platform_admin ops manifest, got error: %v", err)
		}
		if manifest.Plugin.Access != CapabilityAccessPlatformAdmin {
			t.Fatalf("manifest.Plugin.Access = %q, want %q", manifest.Plugin.Access, CapabilityAccessPlatformAdmin)
		}
		sk := platformSkillRecord{
			Slug:           "platform-billing-audit",
			Scope:          "system",
			Category:       "ops",
			UIManifestJSON: rawJSON,
		}
		if got := resolveSkillAccess(sk); got != CapabilityAccessPlatformAdmin {
			t.Fatalf("resolveSkillAccess(ops + explicit platform_admin) = %q, want %q", got, CapabilityAccessPlatformAdmin)
		}

		invalidYAML := strings.Replace(validYAML, "access: platform_admin", "access: superuser", 1)
		if _, _, err := parseSkillUIManifestYAML("platform-billing-audit", invalidYAML); err == nil {
			t.Fatalf("expected invalid plugin.access value to be rejected")
		}
	})

	t.Run("category defaults, explicit overrides, and custom skill isolation", func(t *testing.T) {
		// Unspecified access on security system skill defaults to platform_admin (backward compatible with installed vendor plugins).
		legacyVendorSec := platformSkillRecord{Slug: "vendor-fw", Scope: "system", Category: "security"}
		if got := resolveSkillAccess(legacyVendorSec); got != CapabilityAccessPlatformAdmin {
			t.Fatalf("legacy security skill access = %q, want platform_admin", got)
		}

		// Explicit target_member override on security skill is honored.
		overrideYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.member-tls-check
  name: 成员证书检查
  category: security
  access: target_member
  icon: lock
ui:
  slots: {}
`
		_, rawJSON, err := parseSkillUIManifestYAML("member-tls-check", overrideYAML)
		if err != nil {
			t.Fatalf("parse override yaml: %v", err)
		}
		overrideSkill := platformSkillRecord{
			Slug:           "member-tls-check",
			Scope:          "system",
			Category:       "security",
			UIManifestJSON: rawJSON,
		}
		if got := resolveSkillAccess(overrideSkill); got != CapabilityAccessTargetMember {
			t.Fatalf("explicit target_member override = %q, want target_member", got)
		}

		// Non-security system skill defaults to target_member.
		opsSkill := platformSkillRecord{Slug: "inspect-host", Scope: "system", Category: "inspection"}
		if got := resolveSkillAccess(opsSkill); got != CapabilityAccessTargetMember {
			t.Fatalf("inspection skill access = %q, want target_member", got)
		}

		// Custom user skill always remains target_member (isolated strictly by OwnerID).
		customSec := platformSkillRecord{Slug: "my-check", Scope: "custom", Category: "security", OwnerID: "usr_1"}
		if got := resolveSkillAccess(customSec); got != CapabilityAccessTargetMember {
			t.Fatalf("custom skill access = %q, want target_member", got)
		}
		if !userCanAccessSkill(false, TokenAuth{UserID: "usr_1"}, customSec) {
			t.Fatalf("owner must retain access to own custom skill")
		}
		if userCanAccessSkill(false, TokenAuth{UserID: "usr_2"}, customSec) {
			t.Fatalf("non-owner must not access another user's custom skill")
		}
	})

	t.Run("monitorRunRequiresPlatformAdmin detects both run.Skills and legacy item strategies", func(t *testing.T) {
		adminSkills := map[string]bool{"host-security": true, "platform-billing-audit": true}
		if !monitorRunRequiresPlatformAdmin(monitorRunRecord{Skills: []string{"inspect-host", "host-security"}}, nil, adminSkills) {
			t.Fatalf("expected mixed run containing admin skill to require platform_admin")
		}
		if !monitorRunRequiresPlatformAdmin(monitorRunRecord{}, []monitorRunItemRecord{{Strategy: "skill:platform-billing-audit"}}, adminSkills) {
			t.Fatalf("expected legacy item strategy skill:<admin> to require platform_admin")
		}
		if monitorRunRequiresPlatformAdmin(monitorRunRecord{Skills: []string{"inspect-host"}}, []monitorRunItemRecord{{Strategy: "skill:inspect-host"}}, adminSkills) {
			t.Fatalf("expected member skill run to remain accessible to target members")
		}
	})
}

func TestCapabilityAccessEnforcementEndToEnd(t *testing.T) {
	store, hub, mux, adminTok, userTok := newPluginTestServer(t)
	ctx := context.Background()

	adminUser, err := store.FindUserByName("admin-plg")
	if err != nil {
		t.Fatalf("find admin user: %v", err)
	}
	normalUser, err := store.FindUserByName("ops-plg")
	if err != nil {
		t.Fatalf("find normal user: %v", err)
	}
	// Register prod/node-1 online and grant both adminUser and normalUser target access so every
	// denial below proves platform_admin capability enforcement rather than missing target grant.
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "node-1", Generation: 1, LastSeen: time.Now().UTC()}); err != nil {
		t.Fatalf("mark agent online: %v", err)
	}
	if err := store.GrantUser(adminUser.ID, ScopeGrant{Cluster: "prod", Instance: "node-1"}); err != nil {
		t.Fatalf("grant admin prod/node-1: %v", err)
	}
	if err := store.GrantUser(normalUser.ID, ScopeGrant{Cluster: "prod", Instance: "node-1"}); err != nil {
		t.Fatalf("grant user prod/node-1: %v", err)
	}

	// Register a general non-security system L2 plugin explicitly marked access: platform_admin.
	billingYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.platform-billing-audit
  name: 平台计费审计
  description: 仅平台管理员可见的通用非安全领域能力
  category: ops
  access: platform_admin
  icon: gauge
  scenarios:
    - all-in-one
ui:
  slots: {}
`
	createBillingRec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action":      "upsert",
		"slug":        "platform-billing-audit",
		"name":        "平台计费审计",
		"description": "仅平台管理员可见的通用非安全领域能力",
		"scope":       "system",
		"category":    "ops",
		"enabled":     true,
		"skill_md":    "---\nname: 平台计费审计\ndescription: 仅平台管理员\n---\n# Audit\n",
		"files": []map[string]string{
			{"path": "plugin.yaml", "content": billingYAML},
			{"path": "scripts/inspect.sh", "content": "#!/bin/sh\necho ok\n"},
		},
	}, nil)
	if createBillingRec.Code != http.StatusOK {
		t.Fatalf("create platform-billing-audit skill = %d (%s)", createBillingRec.Code, createBillingRec.Body.String())
	}

	// 1. GET /v1/plugins: admin sees platform_admin L1/L2 plugins; member does NOT, while keeping target_member plugins.
	adminPlgRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	if adminPlgRec.Code != http.StatusOK {
		t.Fatalf("admin GET /v1/plugins = %d", adminPlgRec.Code)
	}
	var adminPlg PluginStateResponse
	_ = json.Unmarshal(adminPlgRec.Body.Bytes(), &adminPlg)
	adminPlgByID := map[string]PluginView{}
	for _, p := range adminPlg.Plugins {
		adminPlgByID[p.ID] = p
	}
	for _, id := range []string{"doops.security", "doops.cmdb", "skill.host-security", "skill.dosecurity-surface", "skill.platform-billing-audit"} {
		p, ok := adminPlgByID[id]
		if !ok || p.Access != CapabilityAccessPlatformAdmin {
			t.Fatalf("admin expected %s with access=platform_admin, got found=%v access=%q", id, ok, p.Access)
		}
	}

	userPlgRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", userTok, nil, nil)
	if userPlgRec.Code != http.StatusOK {
		t.Fatalf("user GET /v1/plugins = %d", userPlgRec.Code)
	}
	var userPlg PluginStateResponse
	_ = json.Unmarshal(userPlgRec.Body.Bytes(), &userPlg)
	userPlgByID := map[string]PluginView{}
	for _, p := range userPlg.Plugins {
		userPlgByID[p.ID] = p
	}
	for _, hidden := range []string{"doops.security", "doops.cmdb", "skill.host-security", "skill.dosecurity-surface", "skill.platform-billing-audit"} {
		if _, found := userPlgByID[hidden]; found {
			t.Fatalf("non-admin GET /v1/plugins must hide platform_admin plugin %s", hidden)
		}
	}
	for _, visible := range []string{"doops.delivery", "skill.inspect-host"} {
		p, found := userPlgByID[visible]
		if !found || p.Access != CapabilityAccessTargetMember {
			t.Fatalf("non-admin GET /v1/plugins must keep target_member plugin %s, got found=%v access=%q", visible, found, p.Access)
		}
	}

	// 2. GET /v1/skills & GET /v1/skills/{slug}: hidden in list, 403 capability_admin_required on direct lookup.
	userSkillsRec := doPluginRequest(t, mux, http.MethodGet, "/v1/skills", userTok, nil, nil)
	if userSkillsRec.Code != http.StatusOK {
		t.Fatalf("user GET /v1/skills = %d", userSkillsRec.Code)
	}
	var userSkillsResp struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	_ = json.Unmarshal(userSkillsRec.Body.Bytes(), &userSkillsResp)
	for _, sk := range userSkillsResp.Skills {
		if sk.Slug == "host-security" || sk.Slug == "dosecurity-surface" || sk.Slug == "platform-billing-audit" {
			t.Fatalf("non-admin GET /v1/skills leaked platform_admin skill %s", sk.Slug)
		}
	}
	for _, slug := range []string{"host-security", "dosecurity-surface", "platform-billing-audit"} {
		rec := doPluginRequest(t, mux, http.MethodGet, "/v1/skills/"+slug, userTok, nil, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), capabilityAdminRequiredCode) {
			t.Fatalf("non-admin GET /v1/skills/%s = %d (%s), want 403 %s", slug, rec.Code, rec.Body.String(), capabilityAdminRequiredCode)
		}
		adminRec := doPluginRequest(t, mux, http.MethodGet, "/v1/skills/"+slug, adminTok, nil, nil)
		if adminRec.Code != http.StatusOK {
			t.Fatalf("admin GET /v1/skills/%s = %d", slug, adminRec.Code)
		}
	}

	// 3. Execution paths: POST /v1/monitor/runs, POST /v1/skills (action=run), POST /v1/targets/.../skills/{slug}/run.
	for _, slug := range []string{"host-security", "platform-billing-audit"} {
		runRec := doPluginRequest(t, mux, http.MethodPost, "/v1/monitor/runs", userTok, map[string]any{
			"scope_mode": "targets",
			"targets":    []map[string]string{{"cluster": "prod", "instance": "node-1"}},
			"skills":     []string{slug},
		}, nil)
		if runRec.Code != http.StatusForbidden || !strings.Contains(runRec.Body.String(), capabilityAdminRequiredCode) {
			t.Fatalf("non-admin POST /v1/monitor/runs(%s) = %d (%s), want 403 %s", slug, runRec.Code, runRec.Body.String(), capabilityAdminRequiredCode)
		}

		skillRunRec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
			"action":  "run",
			"slug":    slug,
			"targets": []map[string]string{{"cluster": "prod", "instance": "node-1"}},
		}, nil)
		if skillRunRec.Code != http.StatusForbidden || !strings.Contains(skillRunRec.Body.String(), capabilityAdminRequiredCode) {
			t.Fatalf("non-admin POST /v1/skills run(%s) = %d (%s), want 403 %s", slug, skillRunRec.Code, skillRunRec.Body.String(), capabilityAdminRequiredCode)
		}

		execRec := doPluginRequest(t, mux, http.MethodPost, "/v1/targets/prod/node-1/skills/"+slug+"/run", userTok, map[string]any{
			"session_id": "sess-cap-1",
			"script":     "scripts/inspect.sh",
		}, nil)
		if execRec.Code != http.StatusForbidden || !strings.Contains(execRec.Body.String(), capabilityAdminRequiredCode) {
			t.Fatalf("non-admin POST /v1/targets/.../skills/%s/run = %d (%s), want 403 %s", slug, execRec.Code, execRec.Body.String(), capabilityAdminRequiredCode)
		}
	}

	// 4. Plugin-owned asset catalog (GET & POST /v1/assets/catalog for plugin:dosecurity-surface:focus_rules).
	adminCatPost := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, map[string]any{
		"op":       "create",
		"kind":     "plugin:dosecurity-surface:focus_rules",
		"name":     "Debug endpoint",
		"cluster":  "prod",
		"instance": "node-1",
		"details": map[string]string{
			"probe_path":   "/api/debug",
			"probe_method": "GET",
			"match_hint":   "any-2xx",
			"severity":     "high",
		},
	}, nil)
	if adminCatPost.Code != http.StatusOK {
		t.Fatalf("admin create security catalog rule = %d (%s)", adminCatPost.Code, adminCatPost.Body.String())
	}
	userCatGet := doPluginRequest(t, mux, http.MethodGet, "/v1/assets/catalog?kind=plugin:dosecurity-surface:focus_rules", userTok, nil, nil)
	if userCatGet.Code != http.StatusForbidden || !strings.Contains(userCatGet.Body.String(), capabilityAdminRequiredCode) {
		t.Fatalf("non-admin GET security plugin catalog = %d (%s), want 403 %s", userCatGet.Code, userCatGet.Body.String(), capabilityAdminRequiredCode)
	}
	userCatPost := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", userTok, map[string]any{
		"op":       "create",
		"kind":     "plugin:dosecurity-surface:focus_rules",
		"name":     "Bypass attempt",
		"cluster":  "prod",
		"instance": "node-1",
		"details": map[string]string{
			"probe_path":   "/api/bypass",
			"probe_method": "GET",
		},
	}, nil)
	if userCatPost.Code != http.StatusForbidden || !strings.Contains(userCatPost.Body.String(), capabilityAdminRequiredCode) {
		t.Fatalf("non-admin POST security plugin catalog = %d (%s), want 403 %s", userCatPost.Code, userCatPost.Body.String(), capabilityAdminRequiredCode)
	}

	// 5. Monitor schedules, runs, run detail, retest, schedule trigger, metrics, and MCP monitor_read.
	now := time.Now().UnixMilli()
	secSched, err := store.SaveMonitorSchedule(ctx, monitorScheduleRecord{
		ID:              "sched_sec_admin",
		Name:            "安全巡检",
		Enabled:         true,
		IntervalSeconds: 3600,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "prod", Instance: "node-1"}},
		Skills:          []string{"host-security"},
		CreatedBy:       adminUser.ID,
	}, false)
	if err != nil {
		t.Fatalf("save sec schedule: %v", err)
	}
	memberSched, err := store.SaveMonitorSchedule(ctx, monitorScheduleRecord{
		ID:              "sched_host_member",
		Name:            "基础主机巡检",
		Enabled:         true,
		IntervalSeconds: 3600,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "prod", Instance: "node-1"}},
		Skills:          []string{"inspect-host"},
		CreatedBy:       adminUser.ID,
	}, false)
	if err != nil {
		t.Fatalf("save member schedule: %v", err)
	}
	secRun := monitorRunRecord{
		ID: "run_sec_1", ScheduleID: secSched.ID, TriggerKind: "scheduled", Status: "warning",
		Skills: []string{"host-security"}, TotalTargets: 1, TotalAssets: 1, StartedAtMs: now - 1000, FinishedAtMs: now,
	}
	if err := store.CreateMonitorRun(ctx, secRun); err != nil {
		t.Fatalf("create sec run: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, secRun, []monitorRunItemRecord{
		{
			RunID: "run_sec_1", Cluster: "prod", Instance: "node-1", AssetID: "prod/node-1", AssetName: "prod/node-1",
			AssetKind: "skill", Strategy: "skill:host-security", Status: "warning", StartedAtMs: now - 1000, FinishedAtMs: now,
		},
	}, nil, nil); err != nil {
		t.Fatalf("persist sec run: %v", err)
	}
	hostRun := monitorRunRecord{
		ID: "run_host_1", ScheduleID: memberSched.ID, TriggerKind: "scheduled", Status: "pass",
		Skills: []string{"inspect-host"}, TotalTargets: 1, TotalAssets: 1, StartedAtMs: now - 2000, FinishedAtMs: now - 1500,
	}
	if err := store.CreateMonitorRun(ctx, hostRun); err != nil {
		t.Fatalf("create host run: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, hostRun, []monitorRunItemRecord{
		{
			RunID: "run_host_1", Cluster: "prod", Instance: "node-1", AssetID: "prod/node-1", AssetName: "prod/node-1",
			AssetKind: "skill", Strategy: "skill:inspect-host", Status: "pass", StartedAtMs: now - 2000, FinishedAtMs: now - 1500,
		},
	}, nil, nil); err != nil {
		t.Fatalf("persist host run: %v", err)
	}
	for seq, pt := range []mongoInspectionMetricPointRecord{
		{Seq: 1, Skill: "host-security", Key: "sec_risk_total", Label: "sec_risk_total", Unit: "项", Cluster: "prod", Instance: "node-1", CollectedAtMs: now, Value: 5, Status: "critical", RunID: "run_sec_1"},
		{Seq: 2, Skill: "inspect-host", Key: "cpu_pct", Label: "cpu_pct", Unit: "%", Cluster: "prod", Instance: "node-1", CollectedAtMs: now, Value: 22, Status: "pass", RunID: "run_host_1"},
	} {
		pt.Seq = int64(seq + 1)
		if _, err := store.Collection("observations").InsertOne(ctx, buildMongoInspectionMetricDoc(pt, time.Now().UTC())); err != nil {
			t.Fatalf("insert metric %d: %v", seq, err)
		}
	}

	// Schedules list hides secSched for non-admin, shows both for admin.
	userSchedRec := doPluginRequest(t, mux, http.MethodGet, "/v1/monitor/schedules", userTok, nil, nil)
	if userSchedRec.Code != http.StatusOK || strings.Contains(userSchedRec.Body.String(), secSched.ID) || !strings.Contains(userSchedRec.Body.String(), memberSched.ID) {
		t.Fatalf("non-admin GET /v1/monitor/schedules = %d (%s)", userSchedRec.Code, userSchedRec.Body.String())
	}
	// Runs list hides run_sec_1 for non-admin, keeps run_host_1.
	userRunsRec := doPluginRequest(t, mux, http.MethodGet, "/v1/monitor/runs?limit=20", userTok, nil, nil)
	if userRunsRec.Code != http.StatusOK || strings.Contains(userRunsRec.Body.String(), "run_sec_1") || !strings.Contains(userRunsRec.Body.String(), "run_host_1") {
		t.Fatalf("non-admin GET /v1/monitor/runs = %d (%s)", userRunsRec.Code, userRunsRec.Body.String())
	}
	// Direct skill filter, run detail, retest, and schedule trigger all fail closed with 403 capability_admin_required.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/monitor/runs?skill=host-security", nil},
		{http.MethodGet, "/v1/monitor/runs/run_sec_1", nil},
		{http.MethodPost, "/v1/monitor/runs", map[string]any{"retest_run_id": "run_sec_1"}},
		{http.MethodPost, "/v1/monitor/runs", map[string]any{"schedule_id": secSched.ID}},
		{http.MethodGet, "/v1/monitor/metrics?skill=host-security&target=prod/node-1&range=24h", nil},
	} {
		rec := doPluginRequest(t, mux, tc.method, tc.path, userTok, tc.body, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), capabilityAdminRequiredCode) {
			t.Fatalf("non-admin %s %s = %d (%s), want 403 %s", tc.method, tc.path, rec.Code, rec.Body.String(), capabilityAdminRequiredCode)
		}
	}
	// Latest metrics batch strips host-security while returning inspect-host.
	userLatestRec := doPluginRequest(t, mux, http.MethodGet, "/v1/monitor/metrics/latest?pairs=inspect-host:cpu_pct,host-security:sec_risk_total", userTok, nil, nil)
	if userLatestRec.Code != http.StatusOK {
		t.Fatalf("non-admin latest metrics = %d (%s)", userLatestRec.Code, userLatestRec.Body.String())
	}
	var userLatest monitorLatestMetricsResponse
	_ = json.Unmarshal(userLatestRec.Body.Bytes(), &userLatest)
	if len(userLatest.Items) != 1 || userLatest.Items[0].Skill != "inspect-host" {
		t.Fatalf("non-admin latest metrics expected only inspect-host, got %+v", userLatest.Items)
	}

	// MCP monitor_read broker enforces the exact same policy for non-admin vs admin.
	userAuth := TokenAuth{UserID: normalUser.ID, UserName: normalUser.Name}
	adminAuth := TokenAuth{UserID: adminUser.ID, UserName: adminUser.Name}
	mcpList, rpcErr := executeGatewayMonitorRead(ctx, hub, userAuth, agentserver.MonitorReadRequest{Operation: "runs", Limit: 20})
	if rpcErr != nil {
		t.Fatalf("non-admin monitor_read runs error: %v", rpcErr)
	}
	mcpJSON, _ := json.Marshal(mcpList)
	if strings.Contains(string(mcpJSON), "run_sec_1") || !strings.Contains(string(mcpJSON), "run_host_1") {
		t.Fatalf("non-admin monitor_read runs leaked run_sec_1 or dropped run_host_1: %s", string(mcpJSON))
	}
	if _, rpcErr := executeGatewayMonitorRead(ctx, hub, userAuth, agentserver.MonitorReadRequest{Operation: "runs", Skill: "host-security"}); rpcErr == nil || !strings.Contains(rpcErr.Message, capabilityAdminRequiredCode) {
		t.Fatalf("non-admin monitor_read runs(skill=host-security) want %s, got %v", capabilityAdminRequiredCode, rpcErr)
	}
	if _, rpcErr := executeGatewayMonitorRead(ctx, hub, userAuth, agentserver.MonitorReadRequest{Operation: "run_detail", RunID: "run_sec_1"}); rpcErr == nil || !strings.Contains(rpcErr.Message, capabilityAdminRequiredCode) {
		t.Fatalf("non-admin monitor_read run_detail(run_sec_1) want %s, got %v", capabilityAdminRequiredCode, rpcErr)
	}
	if _, rpcErr := executeGatewayMonitorRead(ctx, hub, adminAuth, agentserver.MonitorReadRequest{Operation: "run_detail", RunID: "run_sec_1"}); rpcErr != nil {
		t.Fatalf("admin monitor_read run_detail(run_sec_1) failed: %v", rpcErr)
	}
}
