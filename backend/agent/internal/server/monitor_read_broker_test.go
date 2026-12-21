package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
)

func TestMonitorReadBrokerAndRedaction(t *testing.T) {
	// Use a short /tmp path to stay within macOS Unix socket sun_path limits (104 bytes).
	sockDir, err := os.MkdirTemp("/tmp", "dmr-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(sockDir)
	t.Setenv(envInventorySearchSock, filepath.Join(sockDir, "inv.sock"))

	var gotMethod string
	var gotParams gatewayReverseMonitorReadParams
	unbind := bindSessionInventorySearch("sess-mon-1", "tok_ephemeral_1", func(_ context.Context, method string, params any) (json.RawMessage, error) {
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

	out, err := handleMonitorReadMCPCall(context.Background(), "sess-mon-1", json.RawMessage(`{"operation":"runs","skill":"host-security","limit":5}`))
	if err != nil {
		t.Fatalf("handleMonitorReadMCPCall failed: %v", err)
	}
	if gotMethod != gatewayMonitorReadMethod {
		t.Fatalf("method = %q, want %q", gotMethod, gatewayMonitorReadMethod)
	}
	if gotParams.SearchToken != "tok_ephemeral_1" || gotParams.Operation != "runs" || gotParams.Skill != "host-security" || gotParams.Limit != 5 {
		t.Fatalf("unexpected broker params: %+v", gotParams)
	}
	if !strings.Contains(out, "run_demo_1") {
		t.Fatalf("unexpected broker output: %s", out)
	}

	if _, err := handleMonitorReadMCPCall(context.Background(), "sess-missing", json.RawMessage(`{"operation":"runs"}`)); err == nil {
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
	if err := validateCoreMCPContracts(); err != nil {
		t.Fatalf("validateCoreMCPContracts failed: %v", err)
	}
	if !sliceContainsString(coreMCPReadToolsForTarget(mcpDomainDoops, false), monitorReadMCPToolName) {
		t.Fatal("monitor_read must be exposed on non-k8s targets")
	}
	if !sliceContainsString(coreMCPReadToolsForTarget(mcpDomainDoops, true), monitorReadMCPToolName) {
		t.Fatal("monitor_read must be exposed on k8s targets")
	}
	if sliceContainsString(coreMCPApplyToolsForTarget(mcpDomainDoops, true), monitorReadMCPToolName) {
		t.Fatal("monitor_read must remain strictly read-only")
	}
}
