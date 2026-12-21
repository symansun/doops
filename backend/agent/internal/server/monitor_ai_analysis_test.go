package server

import (
	"context"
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
			Status: "warning", DurationMs: 90,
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
	dup := strings.Repeat("这是完整的一段研判正文内容，长度超过八十个字符以确保去重逻辑命中。", 3)
	if got := dedupeRepeatedAIOutput(dup + "\n" + dup); got != dup {
		t.Fatalf("expected repeated AI output to collapse, got len=%d want=%d", len(got), len(dup))
	}
}
