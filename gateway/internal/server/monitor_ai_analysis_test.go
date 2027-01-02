package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func TestBuildMonitorBatchAnalysisDigestCorrelationAndBlindSpots(t *testing.T) {
	canary := "sk-" + strings.Repeat("b", 28)
	run := monitorRunRecord{
		ID:             "run_digest_1",
		ScheduleName:   "daily-sec",
		TriggerKind:    "scheduled",
		Status:         "critical",
		Skills:         []string{"host-security"},
		TotalTargets:   1,
		TotalAssets:    5,
		PassedChecks:   10,
		WarningChecks:  2,
		FailedChecks:   3,
		SkippedChecks:  1,
		OfflineTargets: 1,
		StartedAtMs:    1766306102000,
		FinishedAtMs:   1766306126000,
		DurationMs:     24000,
	}
	items := []monitorRunItemRecord{
		{
			Cluster: "demo", Instance: "a", AssetID: "h-1", AssetName: "node-1",
			Status: "critical", DurationMs: 1200,
			Checks: []api.MonitorInspectCheck{
				{ID: "sec.auth", Name: "SSH", Status: "critical", Value: "1554", Detail: "top src 10.20.30.40 failed 1554 token=" + canary},
			},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "h-2", AssetName: "node-2",
			Status: "warning", DurationMs: 1100,
			Checks: []api.MonitorInspectCheck{
				{ID: "sec.auth", Name: "SSH", Status: "warning", Value: "853", Detail: "top src 10.20.30.40 failed 853"},
			},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "h-3", AssetName: "node-3",
			Status: "critical", DurationMs: 900,
			Checks: []api.MonitorInspectCheck{
				{ID: "sec.proxy", Name: "Proxy", Status: "critical", Value: "1", Detail: "conn 127.0.0.1:5555"},
			},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "h-4", AssetName: "node-4",
			Status: "warning", DurationMs: 10,
			Checks: []api.MonitorInspectCheck{
				{ID: "sec.mining", Name: "Mining", Status: "warning", Value: "unknown", Detail: "ps 执行失败 (rc=1)"},
			},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "h-5", AssetName: "node-5",
			Status: "offline", Reason: "timeout",
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "h-6", AssetName: "node-6",
			Status: "healthy", DurationMs: 950,
			Checks: []api.MonitorInspectCheck{{ID: "sec.ssh", Name: "SSH", Status: "pass"}},
		},
	}

	digest := buildMonitorBatchAnalysisDigest(run, items)
	if len(digest) > monitorAIAnalysisMaxDigestBytes {
		t.Fatalf("digest exceeded cap: %d", len(digest))
	}
	if strings.Contains(digest, canary) {
		t.Fatal("digest leaked unredacted canary secret")
	}
	if !strings.Contains(digest, "10.20.30.40: hosts=2") {
		t.Fatalf("expected cross-host IP correlation for 10.20.30.40, got:\n%s", digest)
	}
	if !strings.Contains(digest, "loopback_127_0_0_1_signals") {
		t.Fatalf("expected loopback signal section, got:\n%s", digest)
	}
	if !strings.Contains(digest, "collector_degraded:node-4/sec.mining") {
		t.Fatalf("expected ps rc=1 blind spot, got:\n%s", digest)
	}
	if !strings.Contains(digest, "fast_item:node-4") {
		t.Fatalf("expected fast item blind spot, got:\n%s", digest)
	}
}

func TestRunBatchMonitorAIAnalysisDegradesHonestly(t *testing.T) {
	hub := &GatewayHub{client: NewClientService(nil, &AgentRegistry{}, GatewayHubOptions{})}
	plan := monitorRunPlan{Auth: TokenAuth{UserID: "admin"}}
	run := monitorRunRecord{ID: "run_ai_deg", Status: "warning", WarningChecks: 1}
	items := []monitorRunItemRecord{{Cluster: "demo", Instance: "a", AssetID: "h-1", Status: "warning"}}
	res := runBatchMonitorAIAnalysis(context.Background(), hub, plan, run, items, map[string]struct{}{"demo/a": {}})
	if res == nil || res.Status != "degraded" || res.Error != "ai_analysis_unavailable" {
		t.Fatalf("expected honest degraded result, got %+v", res)
	}
	skipped := runBatchMonitorAIAnalysis(context.Background(), &GatewayHub{}, plan, run, items, nil)
	if skipped == nil || skipped.Status != "skipped" {
		t.Fatalf("expected skipped result with no target, got %+v", skipped)
	}
	if got := extractMonitorAIVerdict("## DoOps 巡检研判（run_1）\n**1. 总体定性**\n当期无活跃攻击，但存在历史扫描线索。\n"); got != "当期无活跃攻击，但存在历史扫描线索。" {
		t.Fatalf("unexpected verdict: %q", got)
	}
	if got := extractMonitorAIVerdict("**巡检研判报告（run_2）**\n当期仅见告警。\n"); got != "当期仅见告警。" {
		t.Fatalf("expected heading to be skipped, got: %q", got)
	}
	if got := extractMonitorAIVerdict("**本轮巡检总结（run_3）**\n一切正常。\n"); got != "一切正常。" {
		t.Fatalf("expected summary heading to be skipped, got: %q", got)
	}
	dup := strings.Repeat("这是完整的一段研判正文内容，长度超过八十个字符以确保去重逻辑命中。", 3)
	if got := dedupeRepeatedAIOutput(dup + "\n" + dup); got != dup {
		t.Fatalf("expected repeated AI output to collapse, got len=%d want=%d", len(got), len(dup))
	}
	prefixed := "[tool:Skill] in_progress[tool:Skill] completed" + dup + "\n" + dup
	if got := dedupeRepeatedAIOutput(prefixed); got != dup {
		t.Fatalf("expected tool-prefixed repeated AI output to collapse, got %q", got)
	}
	if got := stripLeadingToolProgressTokens("[tool:Bash] in_progress[tool:Bash] completed 结论正常"); got != "结论正常" {
		t.Fatalf("unexpected stripped tool prefix: %q", got)
	}
	// Regression: transient SSE [waiting]/[progress] lines must never pollute summary or verdict.
	rawWithWaiting := "[waiting] Still waiting for the terminal result; last event: SSE connected (20s ago).\n[progress] checking hosts\n**1. 总体定性**\n本轮为定时探活异常，属链路波动。\n"
	cleaned := dedupeRepeatedAIOutput(rawWithWaiting)
	if strings.Contains(cleaned, "[waiting]") || strings.Contains(cleaned, "[progress]") {
		t.Fatalf("transient progress lines leaked into cleaned summary: %q", cleaned)
	}
	if got := extractMonitorAIVerdict(cleaned); got != "本轮为定时探活异常，属链路波动。" {
		t.Fatalf("unexpected verdict after stripping waiting line: %q", got)
	}
	// Regression: Chinese prose following "Secret " must not be over-redacted, while ASCII secrets must still be redacted.
	chineseProse := "（K8s 非 Secret 对象来源，Token 过期提醒）"
	if got := agentserver.RedactSecretText(chineseProse); got != chineseProse {
		t.Fatalf("redactSecretText mangled Chinese prose: got=%q want=%q", got, chineseProse)
	}
	asciiSecret := "password " + "CanaryPass99"
	if got := agentserver.RedactSecretText(asciiSecret); strings.Contains(got, "CanaryPass99") || !strings.Contains(got, "...REDACTED") {
		t.Fatalf("redactSecretText failed to redact ASCII space-delimited password: %q", got)
	}
}

func TestExtractNetworkIPv4sAndClockSkewAndModelOverride(t *testing.T) {
	// Embedded IPv4 fragments inside hostname/asset labels must not trigger fake correlation.
	got := extractNetworkIPv4s("node cluster-node0013.198.51.100.247 vs Top IP: 10.20.30.40(853), 127.0.0.1, 0.0.0.0, 999.1.1.1")
	if len(got) != 1 || got[0] != "10.20.30.40" {
		t.Fatalf("unexpected extracted network IPs: %#v", got)
	}

	skewItem := monitorRunItemRecord{
		FinishedAtMs: 1766306126000, // 2025-12-21T08:35:26Z
		ArtifactJSON: json.RawMessage(`{"collected_at":"2025-12-21T16:46:26Z"}`),
	}
	skew := detectHostClockSkewBlindSpot("host-skew", skewItem)
	if !strings.Contains(skew, "clock_skew:host-skew") || !strings.Contains(skew, "+8h11m0s") {
		t.Fatalf("expected clock_skew blind spot, got %q", skew)
	}

	inst := buildMonitorBatchAnalysisInstruction(monitorRunRecord{ID: "run_x", FailedChecks: 1}, "digest")
	if !strings.Contains(inst, "严禁定性为“已确认活跃攻击/爆破”") {
		t.Fatalf("expected evidence grounding discipline in instruction: %s", inst)
	}

	t.Setenv(envMonitorAIModel, "custom-model-v1")
	hub := &GatewayHub{client: NewClientService(nil, &AgentRegistry{}, GatewayHubOptions{})}
	res := runBatchMonitorAIAnalysis(context.Background(), hub, monitorRunPlan{Auth: TokenAuth{UserID: "admin"}}, monitorRunRecord{ID: "run_m", WarningChecks: 1}, []monitorRunItemRecord{{Cluster: "demo", Instance: "a", AssetID: "h-1", Status: "warning"}}, map[string]struct{}{"demo/a": {}})
	if res == nil || res.Model != "custom-model-v1" {
		t.Fatalf("expected configured model recorded on result, got %+v", res)
	}
}

func TestParseMonitorBatchAIJudgmentAndSignalClassBucketing(t *testing.T) {
	canary := "sk-" + strings.Repeat("z", 28)
	raw := "```json\n" + `{
  "verdict_level": "healthy",
  "headline": "全网 110 台主机未发现活跃入侵，opsmgr 为平台自带运维账号",
  "actionable_items": [],
  "explained_normal": [
    {"asset": "视频网关 (198.51.100.226)", "title": "非 root 特权账号 opsmgr", "classification": "explained_normal", "reason": "同机运行 /opt/vendor/web/opsMgrAgent 进程，属平台自带组件 token=` + canary + `"},
    {"asset": "17 台业务机", "title": "yum/apt 待更新软件包", "classification": "baseline", "reason": "常规系统补丁排期更新"}
  ],
  "coverage_notes": ["65 台老旧主机缺少 python3，走 POSIX sh 模式采集"]
}` + "\n```\n\n本轮未发现挖矿、反弹 Shell 或活跃入侵，opsmgr 已核实为厂商自带组件。"

	parsed, prose := parseMonitorBatchAIJudgment(raw)
	if parsed == nil {
		t.Fatal("expected structured AI judgment JSON to parse")
	}
	if parsed.VerdictLevel != "healthy" {
		t.Fatalf("verdict_level=%q want healthy", parsed.VerdictLevel)
	}
	if parsed.Headline != "全网 110 台主机未发现活跃入侵，opsmgr 为平台自带运维账号" {
		t.Fatalf("unexpected headline: %q", parsed.Headline)
	}
	if len(parsed.ExplainedNormal) != 2 || parsed.ExplainedNormal[0].Classification != "explained_normal" || parsed.ExplainedNormal[1].Classification != "baseline" {
		t.Fatalf("unexpected explained_normal: %+v", parsed.ExplainedNormal)
	}
	if strings.Contains(parsed.ExplainedNormal[0].Reason, canary) {
		t.Fatal("expected secret canary redacted in explained_normal reason")
	}
	if strings.Contains(prose, "```json") || !strings.Contains(prose, "本轮未发现挖矿") {
		t.Fatalf("expected clean prose without JSON block, got: %q", prose)
	}

	// Verify baseline & coverage_gap checks do not count as alerts or elevate aggregateCheckStatus.
	checks := []api.MonitorInspectCheck{
		{ID: "sec.mining", Name: "挖矿", Status: "pass"},
		{ID: "sec.updates", Name: "补丁", Status: "info", SignalClass: "baseline"},
		{ID: "sec.runtime", Name: "环境", Status: "info", SignalClass: "coverage_gap"},
		{ID: "sec.persistence", Name: "特权账号", Status: "info", SignalClass: "candidate"},
	}
	for _, ck := range checks[1:] {
		if !monitorCheckIsNonAlert(ck) {
			t.Fatalf("expected non-alert for %+v", ck)
		}
	}
	if st := aggregateCheckStatus(checks); st != "pass" {
		t.Fatalf("expected aggregateCheckStatus=pass for baseline/gap/candidate-info checks, got %q", st)
	}
	// Fail-closed gate checks (critical + coverage_gap, e.g., docodesec) must remain alerting.
	failClosedGap := api.MonitorInspectCheck{ID: "report", Name: "报告读取", Status: "critical", SignalClass: "coverage_gap"}
	if monitorCheckIsNonAlert(failClosedGap) {
		t.Fatal("expected critical+coverage_gap fail-closed gate to stay alerting")
	}
	if st := aggregateCheckStatus([]api.MonitorInspectCheck{failClosedGap}); st != "critical" {
		t.Fatalf("expected aggregateCheckStatus=critical for fail-closed coverage_gap gate, got %q", st)
	}

	// Verify candidate findings & host memory context flow cleanly into the Stage-2 AI digest.
	item := monitorRunItemRecord{
		Cluster:   "prod-east",
		Instance:  "admin",
		AssetID:   "host-198-51-100-226",
		AssetName: "视频网关 (198.51.100.226) · 主机网络安全与合规治理 Skill",
		Status:    "pass",
		Evidence:  map[string]any{"machine_name": "视频网关", "machine_address": "198.51.100.226"},
		Checks: []api.MonitorInspectCheck{
			{ID: "sec.persistence", Name: "特权账号", Status: "info", SignalClass: "candidate", Value: "1 项", Detail: "非root特权账号:opsmgr"},
			{ID: "sec.updates", Name: "补丁", Status: "info", SignalClass: "baseline", Value: "283 个", Detail: "待更新软件包 283 个"},
		},
		ArtifactJSON: json.RawMessage(`{
			"findings": [{"category":"persistence","root_cause":"persistence","severity":"medium","signal_class":"candidate","title":"发现非 root 特权账号 opsmgr","context":"关联进程: /opt/vendor/web/opsMgrAgent/bin/vendor.opsmgr.agent"}],
			"host": {"hostname":"oracle-db","memory_total_bytes":16000000000,"memory_shared_bytes":12000000000,"memory_available_bytes":900000000,"swap_used_bytes":100000000,"memory_shared_percent":75.0},
			"top_mem_processes": [{"comm":"ora_dbw0_orcl","mem_pct":57.1}]
		}`),
	}
	digest := buildMonitorBatchAnalysisDigest(monitorRunRecord{ID: "run_ctx", Status: "success"}, []monitorRunItemRecord{item})
	if !strings.Contains(digest, "[candidate_signals_for_ai_understanding]") || !strings.Contains(digest, "视频网关 (198.51.100.226)") || !strings.Contains(digest, "vendor.opsmgr.agent") {
		t.Fatalf("expected candidate host+process context in digest, got:\n%s", digest)
	}
	if !strings.Contains(digest, "shared=75.0%") || !strings.Contains(digest, "ora_dbw0_orcl") {
		t.Fatalf("expected memory shared context in digest, got:\n%s", digest)
	}
	if !strings.Contains(digest, "[static_baseline_debt_summary]") {
		t.Fatalf("expected baseline debt grouped cleanly in digest, got:\n%s", digest)
	}
}

func TestProjectMonitorRunDropsCrossTargetAIAnalysis(t *testing.T) {
	fullRun := monitorRunRecord{
		ID:           "run_multi_ai",
		Status:       "warning",
		TotalTargets: 2,
		TotalAssets:  2,
		AIAnalysis: &monitorRunAIAnalysis{
			Status:         "completed",
			SessionID:      "run-ai-run_multi_ai",
			TargetCluster:  "qa-cluster",
			TargetInstance: "admin",
			Verdict:        "admin(192.0.2.240) and viewer(198.51.100.5) summary",
			Summary:        "full cluster synthesis mentioning unauthorized target qa-cluster/admin",
		},
	}
	viewerItem := monitorRunItemRecord{
		RunID:    "run_multi_ai",
		Cluster:  "qa-cluster",
		Instance: "viewer",
		AssetID:  "inspect-host",
		Status:   "warning",
	}

	// Partial visibility (1 of 2 targets): shared AI analysis must be dropped completely.
	projected := projectMonitorRunForVisibleItems(fullRun, []monitorRunItemRecord{viewerItem})
	if projected.AIAnalysis != nil {
		t.Fatalf("expected AIAnalysis to be nil for partial-target projection, got %+v", projected.AIAnalysis)
	}

	// Full item visibility on caller's sole target, but AI ran on a different target:
	// keep the analysis text (which only covers caller's target) while stripping the
	// unauthorized execution target metadata.
	singleTargetRun := fullRun
	singleTargetRun.TotalTargets = 1
	singleTargetRun.TotalAssets = 1
	projectedSingle := projectMonitorRunForVisibleItems(singleTargetRun, []monitorRunItemRecord{viewerItem})
	if projectedSingle.AIAnalysis == nil {
		t.Fatal("expected AIAnalysis to be retained when all run items belong to caller")
	}
	if projectedSingle.AIAnalysis.TargetCluster != "" || projectedSingle.AIAnalysis.TargetInstance != "" || projectedSingle.AIAnalysis.SessionID != "" {
		t.Fatalf("expected unauthorized AI execution target metadata to be stripped, got %+v", projectedSingle.AIAnalysis)
	}
	// Original struct must not be mutated.
	if fullRun.AIAnalysis.TargetInstance != "admin" {
		t.Fatalf("expected original AIAnalysis not to be mutated, got %+v", fullRun.AIAnalysis)
	}
}
