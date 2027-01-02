package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func TestAgentActivityAuditPluginManifestParsesStrictly(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "..", "plugins", "agent-activity-audit")
	skillMDBytes, err := os.ReadFile(filepath.Join(pluginDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "plugin.yaml"))
	if err != nil {
		t.Fatalf("read plugin.yaml: %v", err)
	}
	scriptBytes, err := os.ReadFile(filepath.Join(pluginDir, "scripts", "inspect.sh"))
	if err != nil {
		t.Fatalf("read scripts/inspect.sh: %v", err)
	}

	files := []agentserver.PlatformSkillFile{
		{Path: "plugin.yaml", Content: string(manifestBytes)},
		{Path: "scripts/inspect.sh", Content: string(scriptBytes)},
	}
	meta, err := parseBuiltinSkillPackageMetadata("agent-activity-audit", string(skillMDBytes), files)
	if err != nil {
		t.Fatalf("parseBuiltinSkillPackageMetadata failed: %v", err)
	}
	if meta.Entrypoint != "scripts/inspect.sh" {
		t.Fatalf("entrypoint = %q, want scripts/inspect.sh", meta.Entrypoint)
	}
	manifest, _, err := parseSkillUIManifestFromFiles("agent-activity-audit", files)
	if err != nil || manifest == nil {
		t.Fatalf("parseSkillUIManifestFromFiles failed: manifest=%v err=%v", manifest, err)
	}
	if manifest.Plugin.ID != "skill.agent-activity-audit" || manifest.Plugin.Access != "platform_admin" || !manifest.Plugin.OptIn {
		t.Fatalf("unexpected plugin meta: %+v", manifest.Plugin)
	}
	if manifest.ScheduleTemplate == nil || manifest.ScheduleTemplate.IntervalSeconds != 1800 || manifest.ScheduleTemplate.ScopeMode != "targets" {
		t.Fatalf("unexpected schedule_template: %+v", manifest.ScheduleTemplate)
	}
}

func TestClassifyToolExecutionActivitySuppressesInternalAndPollingNoise(t *testing.T) {
	for _, tc := range []struct {
		tool   string
		action GatewayAction
		args   string
	}{
		{"doops_skill_sync", ActionWrite, `{"slug":"inspect-host"}`},
		{"doops_mcp_sync", ActionWrite, `{"servers":[]}`},
		{"doops_skill_exec", ActionExec, `{"skill":"inspect-host","script":"scripts/inspect.sh"}`},
		{"doops_agent_prompt", ActionAsk, `{"mode":"metadata","session_id":"s1"}`},
		{"doops_agent_upgrade", ActionAgentUpgrade, `{"phase":"observe","image":"img@sha256:abc"}`},
		{"doops_terminal", ActionInfo, `{"op":"read","term":"t1"}`},
	} {
		meta := classifyToolExecutionActivity(tc.tool, tc.action, json.RawMessage(tc.args))
		if !meta.SuppressNotification {
			t.Fatalf("%s(%s) expected SuppressNotification=true, got %+v", tc.tool, tc.args, meta)
		}
	}
	if kind := inferWebhookActorKind("proxy", "proxy"); kind != "system" {
		t.Fatalf("proxy actor kind = %q, want system", kind)
	}
}

func TestInspectionRunDingTalkCardAndQuietIdleSuppression(t *testing.T) {
	now := time.Date(2026, 12, 22, 7, 30, 0, 0, time.UTC)

	// 1. Scheduled idle run -> quiet_idle=true
	idleRun := monitorRunRecord{
		ID:           "run_idle_001",
		ScheduleID:   "sch_30m",
		ScheduleName: "Agent 操作行为定时审计（30分钟）",
		TriggerKind:  "scheduled",
		TriggeredBy:  "system",
		Status:       "success",
		Skills:       []string{"agent-activity-audit"},
		TotalTargets: 2,
		TotalAssets:  2,
		PassedChecks: 8,
		Summary:      "本周期无人工实质操作",
		StartedAtMs:  now.Add(-5 * time.Second).UnixMilli(),
		FinishedAtMs: now.UnixMilli(),
		DurationMs:   5000,
	}
	idleItems := []monitorRunItemRecord{
		{Cluster: "prod-east", Instance: "admin", ArtifactJSON: json.RawMessage(`{"has_meaningful_activity":false,"activities":[]}`)},
		{Cluster: "prod-east", Instance: "worker-01", ArtifactJSON: json.RawMessage(`{"has_meaningful_activity":false,"activities":[]}`)},
	}
	cluster, instance, idleData := buildInspectionRunWebhookPayload(idleRun, idleItems, now.UnixMilli())
	if cluster != "prod-east" || instance != "" {
		t.Fatalf("idle cluster/instance = (%q,%q), want (prod-east, '')", cluster, instance)
	}
	idleEv, err := newPlatformEvent("inspection.run.finished", now, "system", cluster, instance, idleRun.ID, idleData, "inspection:idle")
	if err != nil {
		t.Fatalf("newPlatformEvent: %v", err)
	}
	if !isQuietIdleInspectionEvent(idleEv) {
		t.Fatalf("expected scheduled idle run to be quiet_idle=true: %s", string(idleEv.Body))
	}

	// 2. Active run with illegal operation -> DingTalk card includes username, Agent, resource, AI summary, and @all
	activeRun := monitorRunRecord{
		ID:            "run_alert_002",
		ScheduleID:    "sch_30m",
		ScheduleName:  "Agent 操作行为定时审计（30分钟）",
		TriggerKind:   "scheduled",
		TriggeredBy:   "system",
		Status:        "critical",
		Skills:        []string{"agent-activity-audit"},
		TotalTargets:  1,
		TotalAssets:   1,
		PassedChecks:  2,
		WarningChecks: 1,
		FailedChecks:  1,
		Summary:       "prod-east/worker-01 检出 1 项疑似非法操作",
		StartedAtMs:   now.Add(-8 * time.Second).UnixMilli(),
		FinishedAtMs:  now.UnixMilli(),
		DurationMs:    8000,
		AIAnalysis: &monitorRunAIAnalysis{
			Status:  "completed",
			Verdict: "检测到疑似非法审计日志删除行为",
			Summary: "1. 总体定性：检测到 1 起高危非法操作。\n2. 用户行为：zhangsan 在 prod-east/worker-01 对 file:/etc/shadow 执行读取。",
		},
	}
	activeItems := []monitorRunItemRecord{
		{
			Cluster:  "prod-east",
			Instance: "worker-01",
			ArtifactJSON: json.RawMessage(`{
				"has_meaningful_activity": true,
				"activities": [
					{"actor":"zhangsan","agent":"prod-east/worker-01","channel":"交互终端","resource":"file:/etc/shadow","operation":"cat /etc/shadow","risk":"critical"}
				],
				"user_summaries": [
					{"actor":"zhangsan","agent":"prod-east/worker-01","resources":"file:/etc/shadow","summary":"cat /etc/shadow"}
				]
			}`),
		},
	}
	c2, i2, activeData := buildInspectionRunWebhookPayload(activeRun, activeItems, now.UnixMilli())
	if c2 != "prod-east" || i2 != "worker-01" {
		t.Fatalf("active cluster/instance = (%q,%q), want (prod-east, worker-01)", c2, i2)
	}
	if activeData["scenario"] != "auth_security" {
		t.Fatalf("activity audit scenario = %v, want auth_security (isolated from infra observability schedules)", activeData["scenario"])
	}
	// Regular infra inspection without has_meaningful_activity stays observability
	_, _, infraData := buildInspectionRunWebhookPayload(monitorRunRecord{ID: "run_infra", Status: "success"}, []monitorRunItemRecord{{Cluster: "prod-east", Instance: "admin", ArtifactJSON: json.RawMessage(`{"status":"pass"}`)}}, now.UnixMilli())
	if infraData["scenario"] != "observability" {
		t.Fatalf("infra inspection scenario = %v, want observability", infraData["scenario"])
	}
	activeEv, err := newPlatformEvent("inspection.run.finished", now, "system", c2, i2, activeRun.ID, activeData, "inspection:active")
	if err != nil {
		t.Fatalf("newPlatformEvent active: %v", err)
	}
	if isQuietIdleInspectionEvent(activeEv) {
		t.Fatal("active critical run must NOT be quiet_idle")
	}

	rawPayload, err := renderDingTalkMarkdownPayload(&webhookDeliveryJob{
		EventID:    activeEv.ID,
		EventType:  activeEv.Type,
		OccurredAt: now.Format(time.RFC3339Nano),
		Body:       activeEv.Body,
		ProviderOptions: &WebhookProviderOptions{
			AtAllOnRisk: true,
			ConsoleURL:  "https://doops.example.test",
		},
	})
	if err != nil {
		t.Fatalf("renderDingTalkMarkdownPayload: %v", err)
	}
	var payload dingtalkMarkdownPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		t.Fatalf("unmarshal dingtalk payload: %v", err)
	}
	if payload.At == nil || !payload.At.IsAtAll {
		t.Fatalf("critical illegal finding should trigger @all when AtAllOnRisk=true: %+v", payload.At)
	}
	for _, want := range []string{"zhangsan", "prod-east/worker-01", "file:/etc/shadow", "检测到 1 起高危非法操作", "https://doops.example.test/console?view=console&tab=tasks&sub=runs&run=run_alert_002"} {
		if !strings.Contains(payload.Markdown.Text, want) {
			t.Fatalf("DingTalk inspection card missing %q:\n%s", want, payload.Markdown.Text)
		}
	}
	for _, banned := range []string{"平台自动化巡检", "核查统计", "巡检批次"} {
		if strings.Contains(payload.Markdown.Text, banned) {
			t.Fatalf("executive activity-audit DingTalk card should not include technical jargon %q:\n%s", banned, payload.Markdown.Text)
		}
	}

	// 3. Stage-2 AI digest includes [item_activity_highlights]
	digest := buildMonitorBatchAnalysisDigest(activeRun, activeItems)
	for _, want := range []string{"[item_activity_highlights]", "actor=zhangsan", "agent=prod-east/worker-01", "resource=file:/etc/shadow"} {
		if !strings.Contains(digest, want) {
			t.Fatalf("AI digest missing %q:\n%s", want, digest)
		}
	}
	instr := buildMonitorBatchAnalysisInstruction(activeRun, digest)
	if !strings.Contains(instr, digest) {
		t.Fatalf("AI instruction must include structured activity digest:\n%s", instr)
	}
}

func TestMongoWebhookEnrichesRawUserIDAndSuppressesQuietIdleInspection(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "test-only-synthetic-key-for-webhook-activity-audit-32b")
	store := openTestGatewayStore(t)
	ctx := context.Background()

	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "ops-zhangsan", Password: "ZhangSan!Pass99"})
	if err != nil {
		t.Fatalf("CreateUserWithPassword: %v", err)
	}
	ep, _, err := store.CreateWebhookEndpoint(ctx, WebhookCreateInput{
		Name:       "ops-dt",
		Provider:   WebhookProviderDingTalk,
		URL:        "https://oapi.dingtalk.com/robot/send?access_token=synthetic_tok_enrich_01",
		EventTypes: []string{"execution.finished", "inspection.run.finished"},
		CreatedBy:  user.ID,
	})
	if err != nil {
		t.Fatalf("CreateWebhookEndpoint: %v", err)
	}

	// 1. Enqueue event that accidentally passed raw usr_* in actor_username -> must resolve to ops-zhangsan
	execEv, err := newPlatformEvent("execution.finished", time.Now().UTC(), user.ID, "prod-east", "worker-01", "", map[string]any{
		"audit_id":        "9001",
		"execution_id":    "op-test9001",
		"scenario":        "workspace",
		"operation":       "file:write",
		"operation_label": "写入目标文件",
		"target_resource": "/etc/nginx/conf.d/app.conf",
		"risk_level":      "mutate",
		"status":          "success",
		"cluster":         "prod-east",
		"instance":        "worker-01",
		"actor_user_id":   user.ID,
		"actor_username":  user.ID,
	}, "exec:9001:enrich")
	if err != nil {
		t.Fatalf("newPlatformEvent exec: %v", err)
	}
	if _, _, err := store.EnqueuePlatformEvent(ctx, execEv); err != nil {
		t.Fatalf("EnqueuePlatformEvent exec: %v", err)
	}
	job, err := store.ClaimDueWebhookDelivery(ctx, time.Now().UTC().Add(time.Second))
	if err != nil || job == nil {
		t.Fatalf("ClaimDueWebhookDelivery = (%v, %v), want non-nil job", job, err)
	}
	if job.ActorUsername != "ops-zhangsan" {
		t.Fatalf("job.ActorUsername = %q, want ops-zhangsan", job.ActorUsername)
	}
	rawCard, err := renderDingTalkMarkdownPayload(job)
	if err != nil {
		t.Fatalf("renderDingTalkMarkdownPayload: %v", err)
	}
	var card dingtalkMarkdownPayload
	if err := json.Unmarshal(rawCard, &card); err != nil {
		t.Fatalf("unmarshal dingtalk card: %v", err)
	}
	if strings.Contains(card.Markdown.Text, user.ID) {
		t.Fatalf("DingTalk card must NOT display raw user ID %q:\n%s", user.ID, card.Markdown.Text)
	}
	for _, want := range []string{"ops-zhangsan", "目标 Agent", "`prod-east` / `worker-01`", "操作资源", "/etc/nginx/conf.d/app.conf"} {
		if !strings.Contains(card.Markdown.Text, want) {
			t.Fatalf("DingTalk card missing %q:\n%s", want, card.Markdown.Text)
		}
	}
	if err := store.CompleteWebhookDelivery(ctx, job, 200); err != nil {
		t.Fatalf("CompleteWebhookDelivery: %v", err)
	}

	// 2. Enqueue scheduled quiet_idle inspection run -> must create ZERO webhook deliveries
	idleEv, err := newPlatformEvent("inspection.run.finished", time.Now().UTC(), "system", "prod-east", "worker-01", "run_quiet_1", map[string]any{
		"run_id":                  "run_quiet_1",
		"schedule_name":           "Agent 操作行为定时审计（30分钟）",
		"trigger_kind":            "scheduled",
		"status":                  "success",
		"has_meaningful_activity": false,
		"quiet_idle":              true,
	}, "inspection:run_quiet_1:finished")
	if err != nil {
		t.Fatalf("newPlatformEvent quiet: %v", err)
	}
	if _, _, err := store.EnqueuePlatformEvent(ctx, idleEv); err != nil {
		t.Fatalf("EnqueuePlatformEvent quiet: %v", err)
	}
	deliveries, err := store.ListWebhookDeliveries(ctx, ep.ID, 20)
	if err != nil {
		t.Fatalf("ListWebhookDeliveries: %v", err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("quiet_idle scheduled inspection should NOT enqueue delivery; got %d deliveries", len(deliveries))
	}

	// 3. queryMongoTargetAuditSessionsForTarget resolves username and excludes high-volume schedule noise at DB query time
	if _, err := store.StartAudit(AuditEvent{
		UserID:         user.ID,
		Cluster:        "prod-east",
		Instance:       "worker-01",
		Action:         ActionWrite,
		Session:        "sess-real-1",
		CommandSummary: "doops_file_write /etc/nginx/app.conf",
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("StartAudit real: %v", err)
	}
	// Flood 60 newer scheduled inspection rows so an unfiltered limit=10 would drop sess-real-1.
	for i := 0; i < 60; i++ {
		if _, err := store.StartAudit(AuditEvent{
			UserID:         user.ID,
			Cluster:        "prod-east",
			Instance:       "worker-01",
			Action:         ActionExec,
			Session:        "skill-inspect-run_noise-host-security",
			CommandSummary: "doops_skill_exec skill=host-security",
			StartedAt:      time.Now().UTC(),
		}); err != nil {
			t.Fatalf("StartAudit schedule noise %d: %v", i, err)
		}
	}
	if _, err := store.StartAudit(AuditEvent{
		UserID:         user.ID,
		Cluster:        "prod-east",
		Instance:       "worker-01",
		Action:         ActionInfo,
		Session:        "sess-real-1",
		CommandSummary: "doops_terminal op=read term=t1",
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("StartAudit noise: %v", err)
	}
	rows, err := queryMongoTargetAuditSessionsForTarget(ctx, store.MongoGatewayStore, "prod-east", "worker-01", time.Hour, 10)
	if err != nil {
		t.Fatalf("queryMongoTargetAuditSessionsForTarget: %v", err)
	}
	if len(rows) != 1 || rows[0]["username"] != "ops-zhangsan" || rows[0]["session"] != "sess-real-1" || rows[0]["is_admin"] != "false" {
		t.Fatalf("unexpected target audit rows: %+v", rows)
	}
}

func TestSystemHealthDigestPluginManifestParsesStrictly(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "..", "plugins", "system-health-digest")
	skillMDBytes, err := os.ReadFile(filepath.Join(pluginDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "plugin.yaml"))
	if err != nil {
		t.Fatalf("read plugin.yaml: %v", err)
	}
	scriptBytes, err := os.ReadFile(filepath.Join(pluginDir, "scripts", "inspect.sh"))
	if err != nil {
		t.Fatalf("read scripts/inspect.sh: %v", err)
	}

	files := []agentserver.PlatformSkillFile{
		{Path: "plugin.yaml", Content: string(manifestBytes)},
		{Path: "scripts/inspect.sh", Content: string(scriptBytes)},
	}
	meta, err := parseBuiltinSkillPackageMetadata("system-health-digest", string(skillMDBytes), files)
	if err != nil {
		t.Fatalf("parseBuiltinSkillPackageMetadata failed: %v", err)
	}
	if meta.Entrypoint != "scripts/inspect.sh" {
		t.Fatalf("entrypoint = %q, want scripts/inspect.sh", meta.Entrypoint)
	}
	manifest, _, err := parseSkillUIManifestFromFiles("system-health-digest", files)
	if err != nil || manifest == nil {
		t.Fatalf("parseSkillUIManifestFromFiles failed: manifest=%v err=%v", manifest, err)
	}
	if manifest.Plugin.ID != "skill.system-health-digest" || manifest.Plugin.Access != "platform_admin" || !manifest.Plugin.OptIn {
		t.Fatalf("unexpected plugin meta: %+v", manifest.Plugin)
	}
	if len(manifest.Capabilities.CatalogInputs) != 1 || manifest.Capabilities.CatalogInputs[0] != "fleet_health_digest" {
		t.Fatalf("unexpected catalog_inputs: %+v", manifest.Capabilities.CatalogInputs)
	}
	if manifest.ScheduleTemplate == nil || manifest.ScheduleTemplate.IntervalSeconds != 3600 || manifest.ScheduleTemplate.ScopeMode != "targets" {
		t.Fatalf("unexpected schedule_template: %+v", manifest.ScheduleTemplate)
	}
}

func TestSystemHealthDigestDingTalkCardAndAIPrompt(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	// 1. Healthy idle run -> quiet_idle=true
	idleRun := monitorRunRecord{
		ID:           "run_health_idle",
		ScheduleID:   "sch_health_1h",
		ScheduleName: "系统运维监控（1小时）",
		TriggerKind:  "scheduled",
		TriggeredBy:  "system",
		Status:       "success",
		Skills:       []string{"system-health-digest"},
		TotalTargets: 1,
		TotalAssets:  1,
		PassedChecks: 4,
		StartedAtMs:  now.Add(-2 * time.Second).UnixMilli(),
		FinishedAtMs: now.UnixMilli(),
		DurationMs:   2000,
	}
	idleItems := []monitorRunItemRecord{
		{Cluster: "prod-east", Instance: "admin", ArtifactJSON: json.RawMessage(`{"digest_kind":"health","has_meaningful_activity":false,"health_highlights":[]}`)},
	}
	cIdle, iIdle, idleData := buildInspectionRunWebhookPayload(idleRun, idleItems, now.UnixMilli())
	if idleData["digest_kind"] != "health" || idleData["scenario"] != "auth_security" {
		t.Fatalf("unexpected health idle metadata: digest_kind=%v scenario=%v", idleData["digest_kind"], idleData["scenario"])
	}
	idleEv, err := newPlatformEvent("inspection.run.finished", now, "system", cIdle, iIdle, idleRun.ID, idleData, "inspection:health:idle")
	if err != nil {
		t.Fatalf("newPlatformEvent idle: %v", err)
	}
	if !isQuietIdleInspectionEvent(idleEv) {
		t.Fatalf("expected healthy scheduled system-health-digest run to be quiet_idle")
	}

	// 2. Warning run (resource hotspots, no @all) -> distinct "系统运维监控" card
	warnRun := monitorRunRecord{
		ID:            "run_health_warn",
		ScheduleID:    "sch_health_1h",
		ScheduleName:  "系统运维监控（1小时）",
		TriggerKind:   "scheduled",
		TriggeredBy:   "system",
		Status:        "warning",
		Skills:        []string{"system-health-digest"},
		TotalTargets:  1,
		TotalAssets:   1,
		PassedChecks:  2,
		WarningChecks: 2,
		StartedAtMs:   now.Add(-3 * time.Second).UnixMilli(),
		FinishedAtMs:  now.UnixMilli(),
		DurationMs:    3000,
	}
	warnItems := []monitorRunItemRecord{
		{
			Cluster:  "prod-east",
			Instance: "admin",
			Status:   "warning",
			ArtifactJSON: json.RawMessage(`{
				"digest_kind": "health",
				"has_meaningful_activity": true,
				"health_highlights": [
					{"kind":"fleet_overview","severity":"info","target":"prod-east","detail":"集群 prod-east 当前 7 个 Agent 在线（全部在线），纳管资产 404 台。"},
					{"kind":"resource_hot","severity":"warning","target":"核心门户 (198.51.100.140)","detail":"内存 94.7%"},
					{"kind":"abnormal_inspection","severity":"warning","target":"K8s 集群 · K8s日常巡检","detail":"Pod 重启频繁：ns/app-web 重启 6 次"}
				]
			}`),
		},
	}
	cW, iW, warnData := buildInspectionRunWebhookPayload(warnRun, warnItems, now.UnixMilli())
	warnEv, err := newPlatformEvent("inspection.run.finished", now, "system", cW, iW, warnRun.ID, warnData, "inspection:health:warn")
	if err != nil {
		t.Fatalf("newPlatformEvent warn: %v", err)
	}
	rawCard, err := renderDingTalkMarkdownPayload(&webhookDeliveryJob{
		EventID:    warnEv.ID,
		EventType:  warnEv.Type,
		OccurredAt: now.Format(time.RFC3339Nano),
		Body:       warnEv.Body,
		ProviderOptions: &WebhookProviderOptions{
			AtAllOnRisk: true,
			ConsoleURL:  "https://doops.example.test",
		},
	})
	if err != nil {
		t.Fatalf("renderDingTalkMarkdownPayload: %v", err)
	}
	var card dingtalkMarkdownPayload
	if err := json.Unmarshal(rawCard, &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	if card.At != nil && card.At.IsAtAll {
		t.Fatalf("warning health digest must NOT @all: %+v", card.At)
	}
	for _, want := range []string{"系统运维监控", "核心门户 (198.51.100.140)", "内存 94.7%", "Pod 重启频繁", "查看系统运维详情"} {
		if !strings.Contains(card.Markdown.Text, want) {
			t.Fatalf("health DingTalk card missing %q:\n%s", want, card.Markdown.Text)
		}
	}
	for _, banned := range []string{"人员操作监控", "涉及 Agent", "核查统计"} {
		if strings.Contains(card.Markdown.Text, banned) {
			t.Fatalf("health DingTalk card should not contain %q:\n%s", banned, card.Markdown.Text)
		}
	}

	// 3. Stage-2 AI digest & prompt include [item_health_highlights] and natural ops rules
	digest := buildMonitorBatchAnalysisDigest(warnRun, warnItems)
	for _, want := range []string{"[item_health_highlights]", "核心门户 (198.51.100.140)", "内存 94.7%"} {
		if !strings.Contains(digest, want) {
			t.Fatalf("health AI digest missing %q:\n%s", want, digest)
		}
	}
	instr := buildMonitorBatchAnalysisInstruction(warnRun, digest)
	if !strings.Contains(instr, digest) || !strings.Contains(instr, "系统运维同事") {
		t.Fatalf("health AI instruction missing ops digest context:\n%s", instr)
	}
}

func TestMongoFleetHealthDigestCatalogInput(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "test-only-synthetic-key-for-fleet-health-digest-32b")
	store := openTestGatewayStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// Seed one offline Agent in prod-east (registered in store but not live in hub)
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:  "prod-east",
		Instance: "app-node",
		Status:   "offline",
		LastSeen: now.Add(-20 * time.Minute),
	}); err != nil {
		t.Fatalf("MarkAgentOnline offline seed: %v", err)
	}

	// Seed a high-memory host snapshot and an abnormal K8s run plus a resolved run and a digest run
	memVal := 94.7
	diskVal := 86.2
	cpuVal := 22.5
	k8sRun := monitorRunRecord{
		ID:            "run_k8s_abn",
		ScheduleID:    "sch_k8s",
		ScheduleName:  "K8s 集群日常巡检",
		TriggerKind:   "scheduled",
		TriggeredBy:   "system",
		Status:        "warning",
		Skills:        []string{"inspect-k8s-cluster"},
		TotalTargets:  1,
		TotalAssets:   1,
		WarningChecks: 1,
		Summary:       "发现 1 项告警",
		StartedAtMs:   nowMs - 10*60*1000,
		FinishedAtMs:  nowMs - 9*60*1000,
	}
	k8sItems := []monitorRunItemRecord{{
		RunID:     k8sRun.ID,
		Cluster:   "prod-east",
		Instance:  "admin",
		AssetID:   "k8s-cluster",
		AssetName: "prod-east-k8s",
		Status:    "warning",
		Checks: []api.MonitorInspectCheck{{
			ID: "k8s.pods", Name: "Pod 健康检查", Status: "warning", Value: "1 abnormal", Detail: "doops/web-0 CrashLoopBackOff",
		}},
	}}
	snaps := []monitorResourceSnapshot{{
		Cluster:         "prod-east",
		Instance:        "admin",
		AssetKind:       "vm",
		AssetID:         "198.51.100.140",
		AssetName:       "核心门户 (198.51.100.140)",
		Status:          "warning",
		CollectorMethod: "ssh",
		CPUPercent:      &cpuVal,
		MemoryPercent:   &memVal,
		DiskPercent:     &diskVal,
		CollectedAtMs:   nowMs - 2*60*1000,
	}}
	if err := store.CreateMonitorRun(ctx, k8sRun); err != nil {
		t.Fatalf("CreateMonitorRun k8s: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, k8sRun, k8sItems, snaps, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults k8s: %v", err)
	}

	// Seed a resolved schedule: older critical superseded by newer success -> must NOT appear in abnormal_runs
	oldFail := monitorRunRecord{
		ID: "run_web_old_fail", ScheduleID: "sch_web", ScheduleName: "网站巡检",
		Status: "critical", Skills: []string{"website-inspect"},
		StartedAtMs: nowMs - 30*60*1000, FinishedAtMs: nowMs - 29*60*1000,
	}
	if err := store.CreateMonitorRun(ctx, oldFail); err != nil {
		t.Fatalf("CreateMonitorRun oldFail: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, oldFail, []monitorRunItemRecord{{RunID: oldFail.ID, Cluster: "prod-east", Instance: "admin", AssetID: "web1", Status: "critical"}}, nil, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults oldFail: %v", err)
	}
	newOK := monitorRunRecord{
		ID: "run_web_new_ok", ScheduleID: "sch_web", ScheduleName: "网站巡检",
		Status: "success", Skills: []string{"website-inspect"},
		StartedAtMs: nowMs - 5*60*1000, FinishedAtMs: nowMs - 4*60*1000,
	}
	if err := store.CreateMonitorRun(ctx, newOK); err != nil {
		t.Fatalf("CreateMonitorRun newOK: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, newOK, []monitorRunItemRecord{{RunID: newOK.ID, Cluster: "prod-east", Instance: "admin", AssetID: "web1", Status: "pass"}}, nil, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults newOK: %v", err)
	}

	// Seed a digest plugin run (has_meaningful_activity) -> must be excluded from abnormal_runs
	digestRun := monitorRunRecord{
		ID: "run_activity_digest", ScheduleID: "sch_act", ScheduleName: "人员操作监控（30分钟）",
		Status: "warning", Skills: []string{"agent-activity-audit"},
		StartedAtMs: nowMs - 3*60*1000, FinishedAtMs: nowMs - 2*60*1000,
	}
	if err := store.CreateMonitorRun(ctx, digestRun); err != nil {
		t.Fatalf("CreateMonitorRun digestRun: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, digestRun, []monitorRunItemRecord{{
		RunID: digestRun.ID, Cluster: "prod-east", Instance: "admin", AssetID: "act", Status: "warning",
		ArtifactJSON: json.RawMessage(`{"digest_kind":"activity","has_meaningful_activity":true}`),
	}}, nil, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults digestRun: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	env := resolveFleetHealthDigestEnv(ctx, hub, "prod-east", "admin")
	raw := env["DOOPS_CATALOG_FLEET_HEALTH_DIGEST"]
	if raw == "" || len(raw) > maxPluginCatalogJSONBytes {
		t.Fatalf("unexpected digest env length: %d", len(raw))
	}
	var parsed fleetHealthDigestPayload
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal fleet health digest: %v\nraw=%s", err, raw)
	}
	if parsed.Agents.Offline != 1 || len(parsed.Agents.OfflineList) != 1 || parsed.Agents.OfflineList[0].Instance != "app-node" {
		t.Fatalf("unexpected offline agents: %+v", parsed.Agents)
	}
	if len(parsed.HotResources) != 1 || parsed.HotResources[0].AssetName != "核心门户 (198.51.100.140)" {
		t.Fatalf("unexpected hot_resources: %+v", parsed.HotResources)
	}
	if len(parsed.AbnormalRuns) != 1 || parsed.AbnormalRuns[0].RunID != "run_k8s_abn" {
		t.Fatalf("expected only unresolved infra abnormal run run_k8s_abn (excluding resolved & digest runs), got: %+v", parsed.AbnormalRuns)
	}
	if len(parsed.AbnormalRuns[0].TopIssues) == 0 || !strings.Contains(parsed.AbnormalRuns[0].TopIssues[0], "CrashLoopBackOff") {
		t.Fatalf("expected concrete top_issues detail, got: %+v", parsed.AbnormalRuns[0].TopIssues)
	}
}

func TestSecurityPostureDigestPluginManifestAndIconsParseStrictly(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "..", "plugins", "security-posture-digest")
	skillMDBytes, err := os.ReadFile(filepath.Join(pluginDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "plugin.yaml"))
	if err != nil {
		t.Fatalf("read plugin.yaml: %v", err)
	}
	scriptBytes, err := os.ReadFile(filepath.Join(pluginDir, "scripts", "inspect.sh"))
	if err != nil {
		t.Fatalf("read scripts/inspect.sh: %v", err)
	}

	files := []agentserver.PlatformSkillFile{
		{Path: "plugin.yaml", Content: string(manifestBytes)},
		{Path: "scripts/inspect.sh", Content: string(scriptBytes)},
	}
	meta, err := parseBuiltinSkillPackageMetadata("security-posture-digest", string(skillMDBytes), files)
	if err != nil {
		t.Fatalf("parseBuiltinSkillPackageMetadata failed: %v", err)
	}
	if meta.Entrypoint != "scripts/inspect.sh" {
		t.Fatalf("entrypoint = %q, want scripts/inspect.sh", meta.Entrypoint)
	}
	manifest, _, err := parseSkillUIManifestFromFiles("security-posture-digest", files)
	if err != nil || manifest == nil {
		t.Fatalf("parseSkillUIManifestFromFiles failed: manifest=%v err=%v", manifest, err)
	}
	if manifest.Plugin.ID != "skill.security-posture-digest" || manifest.Plugin.Icon != "shield-alert" || !manifest.Plugin.OptIn {
		t.Fatalf("unexpected plugin meta: %+v", manifest.Plugin)
	}
	if len(manifest.Capabilities.CatalogInputs) != 1 || manifest.Capabilities.CatalogInputs[0] != "security_posture_digest" {
		t.Fatalf("unexpected catalog_inputs: %+v", manifest.Capabilities.CatalogInputs)
	}
	if manifest.ScheduleTemplate == nil || manifest.ScheduleTemplate.IntervalSeconds != 14400 {
		t.Fatalf("unexpected schedule_template: %+v", manifest.ScheduleTemplate)
	}

	// Verify distinct semantic icons across all 3 digest plugins parse without falling back to defaultPluginIconName.
	for _, tc := range []struct {
		dir      string
		slug     string
		wantIcon string
	}{
		{"agent-activity-audit", "agent-activity-audit", "user-check"},
		{"system-health-digest", "system-health-digest", "heart-pulse"},
		{"security-posture-digest", "security-posture-digest", "shield-alert"},
	} {
		rawYAML, err := os.ReadFile(filepath.Join("..", "..", "..", "plugins", tc.dir, "plugin.yaml"))
		if err != nil {
			t.Fatalf("read %s plugin.yaml: %v", tc.dir, err)
		}
		m, _, err := parseSkillUIManifestFromFiles(tc.slug, []agentserver.PlatformSkillFile{{Path: "plugin.yaml", Content: string(rawYAML)}})
		if err != nil || m == nil || m.Plugin.Icon != tc.wantIcon {
			t.Fatalf("%s icon = %v (err=%v), want %q", tc.slug, m, err, tc.wantIcon)
		}
	}
}

func TestSecurityPostureDigestDingTalkCardAndAIPrompt(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	// 1. Clean security posture -> quiet_idle=true
	idleRun := monitorRunRecord{
		ID: "run_sec_idle", ScheduleID: "sch_sec_4h", ScheduleName: "安全态势监控（4小时）",
		TriggerKind: "scheduled", TriggeredBy: "system", Status: "success",
		Skills: []string{"security-posture-digest"}, TotalTargets: 1, TotalAssets: 1, PassedChecks: 5,
		StartedAtMs: now.Add(-2 * time.Second).UnixMilli(), FinishedAtMs: now.UnixMilli(), DurationMs: 2000,
	}
	idleItems := []monitorRunItemRecord{
		{Cluster: "prod-east", Instance: "admin", ArtifactJSON: json.RawMessage(`{"digest_kind":"security","has_meaningful_activity":false,"security_highlights":[]}`)},
	}
	cIdle, iIdle, idleData := buildInspectionRunWebhookPayload(idleRun, idleItems, now.UnixMilli())
	if idleData["digest_kind"] != "security" || idleData["scenario"] != "auth_security" {
		t.Fatalf("unexpected security idle metadata: digest_kind=%v scenario=%v", idleData["digest_kind"], idleData["scenario"])
	}
	idleEv, err := newPlatformEvent("inspection.run.finished", now, "system", cIdle, iIdle, idleRun.ID, idleData, "inspection:sec:idle")
	if err != nil || !isQuietIdleInspectionEvent(idleEv) {
		t.Fatalf("expected clean scheduled security run to be quiet_idle (err=%v)", err)
	}

	// 2. Warning security posture (routine baseline, no @all) -> distinct 🛡️ 安全态势监控 card
	warnRun := monitorRunRecord{
		ID: "run_sec_warn", ScheduleID: "sch_sec_4h", ScheduleName: "安全态势监控（4小时）",
		TriggerKind: "scheduled", TriggeredBy: "system", Status: "warning",
		Skills: []string{"security-posture-digest"}, TotalTargets: 1, TotalAssets: 1, WarningChecks: 1, PassedChecks: 4,
		StartedAtMs: now.Add(-3 * time.Second).UnixMilli(), FinishedAtMs: now.UnixMilli(), DurationMs: 3000,
	}
	warnItems := []monitorRunItemRecord{{
		Cluster: "prod-east", Instance: "admin", Status: "warning",
		ArtifactJSON: json.RawMessage(`{
			"digest_kind": "security",
			"has_meaningful_activity": true,
			"security_highlights": [
				{"kind":"security_overview","severity":"info","target":"prod-east","detail":"集群 prod-east 启用 6 项安全能力。"},
				{"kind":"pillar_runtime","severity":"warning","target":"主机与云原生运行态 · 主机网络安全巡检","detail":"edge-nginx-02 (198.51.100.211) 待更新软件包 283 个"}
			]
		}`),
	}}
	cW, iW, warnData := buildInspectionRunWebhookPayload(warnRun, warnItems, now.UnixMilli())
	warnEv, err := newPlatformEvent("inspection.run.finished", now, "system", cW, iW, warnRun.ID, warnData, "inspection:sec:warn")
	if err != nil {
		t.Fatalf("newPlatformEvent warn: %v", err)
	}
	rawCard, err := renderDingTalkMarkdownPayload(&webhookDeliveryJob{
		EventID: warnEv.ID, EventType: warnEv.Type, OccurredAt: now.Format(time.RFC3339Nano), Body: warnEv.Body,
		ProviderOptions: &WebhookProviderOptions{AtAllOnRisk: true, ConsoleURL: "https://doops.example.test"},
	})
	if err != nil {
		t.Fatalf("renderDingTalkMarkdownPayload: %v", err)
	}
	var card dingtalkMarkdownPayload
	if err := json.Unmarshal(rawCard, &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	if card.At != nil && card.At.IsAtAll {
		t.Fatalf("warning security digest must NOT @all: %+v", card.At)
	}
	for _, want := range []string{"🛡️ 安全态势监控", "edge-nginx-02 (198.51.100.211)", "查看安全态势详情"} {
		if !strings.Contains(card.Markdown.Text, want) {
			t.Fatalf("security DingTalk card missing %q:\n%s", want, card.Markdown.Text)
		}
	}
	for _, banned := range []string{"人员操作监控", "系统运维监控", "涉及 Agent"} {
		if strings.Contains(card.Markdown.Text, banned) {
			t.Fatalf("security DingTalk card should not contain %q:\n%s", banned, card.Markdown.Text)
		}
	}

	// 3. Stage-2 AI digest & prompt include [item_security_highlights]
	digest := buildMonitorBatchAnalysisDigest(warnRun, warnItems)
	if !strings.Contains(digest, "[item_security_highlights]") || !strings.Contains(digest, "edge-nginx-02") {
		t.Fatalf("security AI digest missing highlights:\n%s", digest)
	}
	instr := buildMonitorBatchAnalysisInstruction(warnRun, digest)
	if !strings.Contains(instr, digest) || !strings.Contains(instr, "安全运营同事") {
		t.Fatalf("security AI instruction missing security digest context:\n%s", instr)
	}
}

func TestMongoSecurityPostureDigestCatalogInput(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "test-only-synthetic-key-for-security-posture-digest-32b")
	store := openTestGatewayStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// Seed an unresolved host-security run (category=security) and an ops K8s run (must be excluded from security_runs)
	secRun := monitorRunRecord{
		ID: "run_host_sec_1", ScheduleID: "sch_host_sec", ScheduleName: "主机安全巡检",
		Status: "warning", Skills: []string{"host-security"},
		TotalTargets: 1, TotalAssets: 1, WarningChecks: 1,
		StartedAtMs: nowMs - 8*60*1000, FinishedAtMs: nowMs - 7*60*1000,
	}
	if err := store.CreateMonitorRun(ctx, secRun); err != nil {
		t.Fatalf("CreateMonitorRun sec: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, secRun, []monitorRunItemRecord{{
		RunID: secRun.ID, Cluster: "prod-east", Instance: "admin",
		AssetID: "198.51.100.211", AssetName: "edge-nginx-02 (198.51.100.211) · 主机网络安全与合规治理 Skill", Status: "warning",
		Checks: []api.MonitorInspectCheck{{ID: "sec.patch", Name: "待更新补丁", Status: "warning", Detail: "待更新软件包 283 个"}},
	}}, nil, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults sec: %v", err)
	}

	opsRun := monitorRunRecord{
		ID: "run_ops_k8s_1", ScheduleID: "sch_ops_k8s", ScheduleName: "K8s 巡检",
		Status: "warning", Skills: []string{"inspect-k8s-cluster"},
		StartedAtMs: nowMs - 6*60*1000, FinishedAtMs: nowMs - 5*60*1000,
	}
	if err := store.CreateMonitorRun(ctx, opsRun); err != nil {
		t.Fatalf("CreateMonitorRun ops: %v", err)
	}
	if _, err := store.PersistMonitorRunResults(ctx, opsRun, []monitorRunItemRecord{{
		RunID: opsRun.ID, Cluster: "prod-east", Instance: "admin", AssetID: "k8s", Status: "warning",
	}}, nil, nil); err != nil {
		t.Fatalf("PersistMonitorRunResults ops: %v", err)
	}

	// Seed auth login failed + forbidden events
	for i := 0; i < 6; i++ {
		if _, err := store.StartAudit(AuditEvent{
			UserID: "usr_probe", Username: "ops-probe", ClientIP: "198.51.100.77",
			Action: ActionAuthLoginFailed, Status: "failed", StartedAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatalf("StartAudit login failed %d: %v", i, err)
		}
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	env := resolveSecurityPostureDigestEnv(ctx, hub, "prod-east", "admin")
	raw := env["DOOPS_CATALOG_SECURITY_POSTURE_DIGEST"]
	if raw == "" || len(raw) > maxPluginCatalogJSONBytes {
		t.Fatalf("unexpected security digest env len: %d", len(raw))
	}
	var parsed securityPostureDigestPayload
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal security digest: %v", err)
	}
	if len(parsed.SecurityRuns) != 1 || parsed.SecurityRuns[0].RunID != "run_host_sec_1" || parsed.SecurityRuns[0].Pillar != "runtime" {
		t.Fatalf("expected only host-security runtime run, got: %+v", parsed.SecurityRuns)
	}
	if len(parsed.SecurityRuns[0].TopIssues) == 0 || strings.Contains(parsed.SecurityRuns[0].TopIssues[0], "Skill") {
		t.Fatalf("expected clean asset label without redundant Skill suffix, got: %+v", parsed.SecurityRuns[0].TopIssues)
	}
	if parsed.AuthEvents.LoginFailedCount != 6 || len(parsed.AuthEvents.TopSourceIPs) != 1 {
		t.Fatalf("unexpected auth_events: %+v", parsed.AuthEvents)
	}
}
