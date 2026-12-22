package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentActivityAuditPluginManifestParsesStrictly(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "..", "..", "plugins", "agent-activity-audit")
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

	files := []platformSkillFile{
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
		{Cluster: "zheyin", Instance: "admin", ArtifactJSON: json.RawMessage(`{"has_meaningful_activity":false,"activities":[]}`)},
		{Cluster: "zheyin", Instance: "ryjx", ArtifactJSON: json.RawMessage(`{"has_meaningful_activity":false,"activities":[]}`)},
	}
	cluster, instance, idleData := buildInspectionRunWebhookPayload(idleRun, idleItems, now.UnixMilli())
	if cluster != "zheyin" || instance != "" {
		t.Fatalf("idle cluster/instance = (%q,%q), want (zheyin, '')", cluster, instance)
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
		ID:           "run_alert_002",
		ScheduleID:   "sch_30m",
		ScheduleName: "Agent 操作行为定时审计（30分钟）",
		TriggerKind:  "scheduled",
		TriggeredBy:  "system",
		Status:       "critical",
		Skills:       []string{"agent-activity-audit"},
		TotalTargets: 1,
		TotalAssets:  1,
		PassedChecks: 2,
		WarningChecks: 1,
		FailedChecks: 1,
		Summary:      "zheyin/ryjx 检出 1 项疑似非法操作",
		StartedAtMs:  now.Add(-8 * time.Second).UnixMilli(),
		FinishedAtMs: now.UnixMilli(),
		DurationMs:   8000,
		AIAnalysis: &monitorRunAIAnalysis{
			Status:  "completed",
			Verdict: "检测到疑似非法审计日志删除行为",
			Summary: "1. 总体定性：检测到 1 起高危非法操作。\n2. 用户行为：zhangsan 在 zheyin/ryjx 对 file:/etc/shadow 执行读取。",
		},
	}
	activeItems := []monitorRunItemRecord{
		{
			Cluster:  "zheyin",
			Instance: "ryjx",
			ArtifactJSON: json.RawMessage(`{
				"has_meaningful_activity": true,
				"activities": [
					{"actor":"zhangsan","agent":"zheyin/ryjx","channel":"交互终端","resource":"file:/etc/shadow","operation":"cat /etc/shadow","risk":"critical"}
				],
				"user_summaries": [
					{"actor":"zhangsan","agent":"zheyin/ryjx","resources":"file:/etc/shadow","summary":"cat /etc/shadow"}
				]
			}`),
		},
	}
	c2, i2, activeData := buildInspectionRunWebhookPayload(activeRun, activeItems, now.UnixMilli())
	if c2 != "zheyin" || i2 != "ryjx" {
		t.Fatalf("active cluster/instance = (%q,%q), want (zheyin, ryjx)", c2, i2)
	}
	if activeData["scenario"] != "auth_security" {
		t.Fatalf("activity audit scenario = %v, want auth_security (isolated from infra observability schedules)", activeData["scenario"])
	}
	// Regular infra inspection without has_meaningful_activity stays observability
	_, _, infraData := buildInspectionRunWebhookPayload(monitorRunRecord{ID: "run_infra", Status: "success"}, []monitorRunItemRecord{{Cluster: "zheyin", Instance: "admin", ArtifactJSON: json.RawMessage(`{"status":"pass"}`)}}, now.UnixMilli())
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
	for _, want := range []string{"zhangsan", "zheyin/ryjx", "file:/etc/shadow", "检测到 1 起高危非法操作", "https://doops.example.test/console?view=console&tab=tasks&sub=runs&run=run_alert_002"} {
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
	for _, want := range []string{"[item_activity_highlights]", "actor=zhangsan", "agent=zheyin/ryjx", "resource=file:/etc/shadow"} {
		if !strings.Contains(digest, want) {
			t.Fatalf("AI digest missing %q:\n%s", want, digest)
		}
	}
	instr := buildMonitorBatchAnalysisInstruction(activeRun, digest)
	if !strings.Contains(instr, "禁止僵化套模板") {
		t.Fatalf("AI instruction missing natural non-template briefing rule:\n%s", instr)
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
	execEv, err := newPlatformEvent("execution.finished", time.Now().UTC(), user.ID, "zheyin", "ryjx", "", map[string]any{
		"audit_id":        "9001",
		"execution_id":    "op-test9001",
		"scenario":        "workspace",
		"operation":       "file:write",
		"operation_label": "写入目标文件",
		"target_resource": "/etc/nginx/conf.d/app.conf",
		"risk_level":      "mutate",
		"status":          "success",
		"cluster":         "zheyin",
		"instance":        "ryjx",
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
	for _, want := range []string{"ops-zhangsan", "目标 Agent", "`zheyin` / `ryjx`", "操作资源", "/etc/nginx/conf.d/app.conf"} {
		if !strings.Contains(card.Markdown.Text, want) {
			t.Fatalf("DingTalk card missing %q:\n%s", want, card.Markdown.Text)
		}
	}
	if err := store.CompleteWebhookDelivery(ctx, job, 200); err != nil {
		t.Fatalf("CompleteWebhookDelivery: %v", err)
	}

	// 2. Enqueue scheduled quiet_idle inspection run -> must create ZERO webhook deliveries
	idleEv, err := newPlatformEvent("inspection.run.finished", time.Now().UTC(), "system", "zheyin", "ryjx", "run_quiet_1", map[string]any{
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
		Cluster:        "zheyin",
		Instance:       "ryjx",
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
			Cluster:        "zheyin",
			Instance:       "ryjx",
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
		Cluster:        "zheyin",
		Instance:       "ryjx",
		Action:         ActionInfo,
		Session:        "sess-real-1",
		CommandSummary: "doops_terminal op=read term=t1",
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("StartAudit noise: %v", err)
	}
	rows, err := queryMongoTargetAuditSessionsForTarget(ctx, store.MongoGatewayStore, "zheyin", "ryjx", time.Hour, 10)
	if err != nil {
		t.Fatalf("queryMongoTargetAuditSessionsForTarget: %v", err)
	}
	if len(rows) != 1 || rows[0]["username"] != "ops-zhangsan" || rows[0]["session"] != "sess-real-1" || rows[0]["is_admin"] != "false" {
		t.Fatalf("unexpected target audit rows: %+v", rows)
	}
}
