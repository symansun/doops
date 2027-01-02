package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func TestMonitorReadBrokerAndRedaction(t *testing.T) {
	// Use a short /tmp path to stay within macOS Unix socket sun_path limits (104 bytes).
	sockDir, err := os.MkdirTemp("/tmp", "dmr-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(sockDir)
	t.Setenv(agentserver.EnvInventorySearchSock, filepath.Join(sockDir, "inv.sock"))

	var gotMethod string
	var gotParams agentserver.GatewayReverseMonitorReadParams
	unbind := agentserver.BindSessionInventorySearch("sess-mon-1", "tok_ephemeral_1", func(_ context.Context, method string, params any) (json.RawMessage, error) {
		gotMethod = method
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &gotParams); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"returned":1,"runs":[{"id":"run_demo_1","status":"warning"}]}`), nil
	})
	defer unbind()

	out, err := agentserver.HandleMonitorReadMCPCall(context.Background(), "sess-mon-1", json.RawMessage(`{"operation":"runs","skill":"host-security","limit":5}`))
	if err != nil {
		t.Fatalf("handleMonitorReadMCPCall failed: %v", err)
	}
	if gotMethod != agentserver.GatewayMonitorReadMethod {
		t.Fatalf("method = %q, want %q", gotMethod, agentserver.GatewayMonitorReadMethod)
	}
	if gotParams.SearchToken != "tok_ephemeral_1" || gotParams.Operation != "runs" || gotParams.Skill != "host-security" || gotParams.Limit != 5 {
		t.Fatalf("unexpected broker params: %+v", gotParams)
	}
	if !strings.Contains(out, "run_demo_1") {
		t.Fatalf("unexpected broker output: %s", out)
	}

	if _, err := agentserver.HandleMonitorReadMCPCall(context.Background(), "sess-missing", json.RawMessage(`{"operation":"runs"}`)); err == nil {
		t.Fatal("expected missing session to fail closed")
	}

	item := monitorRunItemRecord{
		AssetID:   "m-10",
		AssetName: "demo-app",
		Strategy:  "host-security",
		Reason:    "high auth failures",
		Checks: []api.MonitorInspectCheck{
			{ID: "sec.auth", Name: "SSH 暴力破解审计", Detail: "127.0.0.1 failed 250 times"},
		},
	}
	if !monitorItemMatchesQuery(item, "demo-app") || !monitorItemMatchesQuery(item, "127.0.0.1") || monitorItemMatchesQuery(item, "unrelated-host") {
		t.Fatalf("monitorItemMatchesQuery unexpected result")
	}

	// Verify core MCP contract includes monitor_read as read-only for both target types.
	if err := agentserver.ValidateCoreMCPContracts(); err != nil {
		t.Fatalf("validateCoreMCPContracts failed: %v", err)
	}
	if !sliceContainsString(agentserver.CoreMCPReadToolsForTarget(agentserver.McpDomainDoops, false), agentserver.MonitorReadMCPToolName) {
		t.Fatal("monitor_read must be exposed on non-k8s targets")
	}
	if !sliceContainsString(agentserver.CoreMCPReadToolsForTarget(agentserver.McpDomainDoops, true), agentserver.MonitorReadMCPToolName) {
		t.Fatal("monitor_read must be exposed on k8s targets")
	}
	if sliceContainsString(agentserver.CoreMCPApplyToolsForTarget(agentserver.McpDomainDoops, true), agentserver.MonitorReadMCPToolName) {
		t.Fatal("monitor_read must remain strictly read-only")
	}
}

func TestBuildCompactMonitorOverviewBreakdownAndPagination(t *testing.T) {
	// Construct the synthetic canary at runtime so static secret scanners do not
	// mistake test redaction fixtures for leaked credentials.
	canary := "sk-" + strings.Repeat("a", 28)
	cpu := 42.5
	resources := []monitorResourceSnapshot{
		{
			Cluster: "demo", Instance: "a", AssetID: "m-online-crit", AssetName: "online-crit",
			AssetKind: "vm", Status: "critical", Online: true, CollectedAtMs: 2000,
			CPUPercent: &cpu, Details: map[string]any{"huge": strings.Repeat("x", 2048)},
			Issues: []monitorResourceIssue{{ID: "sec.auth", Name: "SSH", Status: "critical", Detail: "token=" + canary}},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "m-online-warn", AssetName: "online-warn",
			AssetKind: "vm", Status: "warning", Online: true, CollectedAtMs: 3000,
			Tags: []string{"prod"},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "m-offline-raw-crit", AssetName: "offline-crit",
			AssetKind: "vm", Status: "critical", Online: false, Stale: true, CollectedAtMs: 1000,
			Details: map[string]any{"huge": strings.Repeat("y", 2048)},
		},
		{
			Cluster: "demo", Instance: "a", AssetID: "m-offline-norm", AssetName: "offline-norm",
			AssetKind: "vm", Status: "offline", Online: false, CollectedAtMs: 1000,
		},
	}
	// Inflate to ~400 assets to prove compact overview stays small.
	for i := 0; i < 400; i++ {
		resources = append(resources, monitorResourceSnapshot{
			Cluster: "demo", Instance: "a", AssetID: "m-ok-" + string(rune('a'+(i%26))), AssetName: "ok-host",
			AssetKind: "vm", Status: "healthy", Online: true, CollectedAtMs: 500,
			Details: map[string]any{"blob": strings.Repeat("z", 1024)},
		})
	}
	resp := monitorOverviewResponse{
		Scope:     "global",
		Range:     "24h",
		Summary:   monitorOverviewSummary{TotalAssets: len(resources), CriticalAssets: 1, WarningAssets: 1, OfflineAssets: 2, HealthyAssets: 400},
		ByKind:    map[string]int{"vm": len(resources)},
		Resources: resources,
		TopCPU:    resources[:1],
		RecentRuns: []monitorRunRecord{
			{ID: "run_1", Summary: "api_key=" + canary},
		},
	}

	compact := buildCompactMonitorOverview(resp, agentserver.MonitorReadRequest{Operation: "overview"}, 10)
	if _, hasResources := compact["resources"]; hasResources {
		t.Fatal("default compact overview must omit full resources slice")
	}
	rawCompact, err := json.Marshal(compact)
	if err != nil {
		t.Fatalf("marshal compact overview: %v", err)
	}
	if len(rawCompact) > 32<<10 {
		t.Fatalf("compact overview unexpectedly large: %d bytes", len(rawCompact))
	}
	if strings.Contains(string(rawCompact), canary) {
		t.Fatal("compact overview leaked unredacted secret")
	}
	bd := compact["status_breakdown"].(map[string]any)
	if bd["online_critical"] != 1 || bd["online_warning"] != 1 || bd["offline_assets"] != 2 || bd["offline_with_raw_critical_status"] != 1 || bd["stale_assets"] != 1 {
		t.Fatalf("unexpected status_breakdown: %+v", bd)
	}
	rawCounts := bd["raw_status_counts"].(map[string]int)
	if rawCounts["critical"] != 2 {
		t.Fatalf("expected raw critical count 2, got %+v", rawCounts)
	}
	attn := compact["attention_sample"].([]map[string]any)
	if len(attn) != 2 || attn[0]["asset_id"] != "m-online-crit" || attn[1]["asset_id"] != "m-online-warn" {
		t.Fatalf("unexpected attention_sample ordering: %+v", attn)
	}

	paged := buildCompactMonitorOverview(resp, agentserver.MonitorReadRequest{Operation: "overview", IncludeResources: true, Status: "critical", Limit: 1, Offset: 1}, 1)
	if paged["resources_matched"] != 2 || paged["resources_returned"] != 1 || paged["resources_truncated"] != false {
		t.Fatalf("unexpected paginated metadata: %+v", paged)
	}
	rows := paged["resources"].([]map[string]any)
	if rows[0]["asset_id"] != "m-offline-raw-crit" {
		t.Fatalf("unexpected paginated row: %+v", rows[0])
	}
	if _, hasDetails := rows[0]["details"]; hasDetails {
		t.Fatal("compact resource row must drop bulky details map")
	}

	filtered := buildCompactMonitorOverview(resp, agentserver.MonitorReadRequest{Operation: "overview", Query: "prod"}, 5)
	if filtered["resources_matched"] != 1 || filtered["resources"].([]map[string]any)[0]["asset_id"] != "m-online-warn" {
		t.Fatalf("unexpected tag query result: %+v", filtered)
	}
}

func TestExecuteGatewayMonitorReadPaginationAndCap(t *testing.T) {
	items := make([]monitorRunItemRecord, 0, 65)
	for i := 0; i < 65; i++ {
		items = append(items, monitorRunItemRecord{
			AssetID: "m-" + string(rune('a'+(i%26))),
			Status:  "warning",
		})
	}
	runs := make([]monitorRunRecord, 0, 65)
	for i := 0; i < 65; i++ {
		runs = append(runs, monitorRunRecord{
			ID:          "run_p_" + string(rune('a'+(i%26))),
			StartedAtMs: int64(10000 - i),
			Status:      "warning",
		})
	}
	hub := &GatewayHub{monitorStore: &fakeMonitorReadStore{runs: runs, detailItems: items}}
	auth := TokenAuth{UserID: "admin"}

	page1, rpcErr := executeGatewayMonitorRead(context.Background(), hub, auth, agentserver.MonitorReadRequest{
		Operation: "run_detail", RunID: "run_p_1", Limit: 60, Offset: 0,
	})
	if rpcErr != nil {
		t.Fatalf("run_detail page1 failed: %v", rpcErr)
	}
	m1 := page1.(map[string]any)
	if m1["returned"] != 60 || m1["total_matched"] != 65 || m1["truncated"] != true || m1["next_offset"] != 60 {
		t.Fatalf("unexpected run_detail page1: %+v", m1)
	}
	page2, rpcErr := executeGatewayMonitorRead(context.Background(), hub, auth, agentserver.MonitorReadRequest{
		Operation: "run_detail", RunID: "run_p_1", Limit: 60, Offset: 60,
	})
	if rpcErr != nil {
		t.Fatalf("run_detail page2 failed: %v", rpcErr)
	}
	m2 := page2.(map[string]any)
	if m2["returned"] != 5 || m2["truncated"] != false {
		t.Fatalf("unexpected run_detail page2: %+v", m2)
	}

	runsRes, rpcErr := executeGatewayMonitorRead(context.Background(), hub, auth, agentserver.MonitorReadRequest{
		Operation: "runs", Limit: 55, Offset: 5,
	})
	if rpcErr != nil {
		t.Fatalf("runs page failed: %v", rpcErr)
	}
	rm := runsRes.(map[string]any)
	if rm["returned"] != 55 || rm["offset"] != 5 || rm["truncated"] != true || rm["next_offset"] != 60 {
		t.Fatalf("unexpected runs page: %+v", rm)
	}
}

type fakeMonitorReadStore struct {
	monitorPersistence
	runs        []monitorRunRecord
	detailItems []monitorRunItemRecord
}

func (f *fakeMonitorReadStore) UserIsPlatformAdmin(string) bool { return true }
func (f *fakeMonitorReadStore) ListMonitorRunsFiltered(_ context.Context, _ TokenAuth, filter monitorRunListFilter) ([]monitorRunRecord, error) {
	if filter.Limit <= 0 || filter.Limit >= len(f.runs) {
		return append([]monitorRunRecord(nil), f.runs...), nil
	}
	return append([]monitorRunRecord(nil), f.runs[:filter.Limit]...), nil
}
func (f *fakeMonitorReadStore) GetMonitorRunDetail(_ context.Context, _ TokenAuth, runID string) (monitorRunRecord, []monitorRunItemRecord, error) {
	return monitorRunRecord{ID: runID}, f.detailItems, nil
}
