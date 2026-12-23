package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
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
	if got := redactSecretText(chineseProse); got != chineseProse {
		t.Fatalf("redactSecretText mangled Chinese prose: got=%q want=%q", got, chineseProse)
	}
	asciiSecret := "password " + "CanaryPass99"
	if got := redactSecretText(asciiSecret); strings.Contains(got, "CanaryPass99") || !strings.Contains(got, "...REDACTED") {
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
