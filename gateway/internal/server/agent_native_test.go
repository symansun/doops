package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestApplicationContainerCatalogOnHost(t *testing.T) {
	root := filepath.Join("..", "..", "..", "skill", "agent")
	catalog := agentserver.FormatDynamicSkillCatalog(root, false)
	if !strings.Contains(catalog, "`image-build`") || strings.Contains(catalog, "`k8s`") {
		t.Fatalf("host should see container builds without Kubernetes skills: %s", catalog)
	}
}

func TestDoagentModeForPromptUsesOnlyNativeAskMode(t *testing.T) {
	tests := []struct {
		name          string
		operation     string
		executionMode string
		want          string
		wantErr       bool
	}{
		{name: "general", want: "auto"},
		{name: "ask", operation: "ask", want: "auto"},
		{name: "apply", operation: "apply", want: "build"},
		{name: "mode is not accepted", executionMode: "apply", wantErr: true},
		{name: "unknown operation", operation: "custom", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := agentserver.DoagentModeForPrompt(test.operation, test.executionMode)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected mode mapping error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("map native mode: %v", err)
			}
			if got != test.want {
				t.Fatalf("native mode mismatch: got %q want %q", got, test.want)
			}
		})
	}
}

func TestDoagentAllowedToolsUsesPermissionEngineForDiagnostics(t *testing.T) {
	ordinary := agentserver.DoagentAllowedTools(false, "", true, "")
	wantOrdinary := []string{"Read", "glob", "grep", "Skill", "Agent", "mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_kb_read", "mcp_doops_readonly_exec", "mcp_doops_skill_exec", "mcp_doops_ssh_exec"}
	if !reflect.DeepEqual(ordinary, wantOrdinary) {
		t.Fatalf("ordinary prompt tool directory = %#v, want %#v", ordinary, wantOrdinary)
	}

	apply := agentserver.DoagentAllowedTools(true, "", true, "")
	wantApply := []string{"Read", "glob", "grep", "Skill", "Bash", "Agent", "mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_kb_read", "mcp_doops_readonly_exec", "mcp_doops_skill_exec", "mcp_doops_ssh_exec", "mcp_doops_helm"}
	if !reflect.DeepEqual(apply, wantApply) {
		t.Fatalf("apply prompt tool directory = %#v, want %#v", apply, wantApply)
	}
	if sliceContainsString(ordinary, "mcp_doops_k8s_read") || sliceContainsString(apply, "mcp_doops_k8s_read") {
		t.Fatalf("retired mcp_doops_k8s_read must not be exposed: ordinary=%#v apply=%#v", ordinary, apply)
	}
	if sliceContainsString(agentserver.DoagentAllowedTools(true, "", false, ""), "mcp_doops_helm") {
		t.Fatal("unavailable Kubernetes target still exposes Helm mutation")
	}
	for _, skill := range []string{"k8s", "image-build"} {
		tools := agentserver.DoagentAllowedTools(true, skill, true, "")
		if !sliceContainsString(tools, "mcp_doops_helm") || !sliceContainsString(tools, "Bash") ||
			sliceContainsString(tools, "mcp_doops_web") {
			t.Fatalf("Helm skill %q cannot execute its authorized task: %#v", skill, tools)
		}
	}
	website := agentserver.DoagentAllowedTools(true, "nginx-ops", true, "")
	if !sliceContainsString(website, "Bash") || sliceContainsString(website, "mcp_doops_helm") || sliceContainsString(website, "mcp_doops_web") {
		t.Fatalf("nginx-ops prompt did not retain its native Bash domain boundary: %#v", website)
	}
	// External plugins (e.g. dodns, doemail, third-party plugins) are NOT hardcoded in Core:
	// their tools come strictly from custom synced MCP servers matching their skill slug,
	// with zero leakage into Core mutation MCPs or sibling plugins.
	origSettings := agentserver.DoagentSettingsFile
	agentserver.DoagentSettingsFile = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { agentserver.DoagentSettingsFile = origSettings })
	if err := agentserver.WriteCustomMCPServers([]agentserver.AgentMCPServerEntry{
		{Name: "dodns", Transport: "stdio", Command: "python3", TargetModes: []string{"linux"}, ReadTools: []string{"query"}, ApplyTools: []string{"record_add"}, ProbedTools: []string{"query", "record_add"}},
		{Name: "doemail", Transport: "stdio", Command: "node", ReadTools: []string{"dns_plan"}, ApplyTools: []string{"account_create_plan"}, ProbedTools: []string{"dns_plan", "account_create_plan"}},
		{Name: "unscoped", Transport: "stdio", Command: "node", ProbedTools: []string{"secret_mutation"}},
	}); err != nil {
		t.Fatalf("write custom mcp servers: %v", err)
	}

	extDNSRead := agentserver.DoagentAllowedTools(false, "dodns", true, "")
	if !sliceContainsString(extDNSRead, "mcp_dodns_query") || !sliceContainsString(extDNSRead, "mcp_doemail_dns_plan") {
		t.Fatalf("ordinary read session should see synced custom MCP tools: %#v", extDNSRead)
	}
	if sliceContainsString(extDNSRead, "mcp_dodns_record_add") || sliceContainsString(extDNSRead, "mcp_doemail_account_create_plan") || sliceContainsString(extDNSRead, "mcp_unscoped_secret_mutation") {
		t.Fatalf("ordinary read session exposed mutation or undeclared custom MCP tools: %#v", extDNSRead)
	}
	extDNSApply := agentserver.DoagentAllowedTools(true, "dodns", true, "")
	if !sliceContainsString(extDNSApply, "mcp_dodns_record_add") || !sliceContainsString(extDNSApply, "Bash") ||
		sliceContainsString(extDNSApply, "mcp_doops_helm") || sliceContainsString(extDNSApply, "mcp_doops_web") ||
		sliceContainsString(extDNSApply, "mcp_doemail_account_create_plan") {
		t.Fatalf("external plugin dodns apply boundary leaked outside own MCP + Bash: %#v", extDNSApply)
	}
	if sliceContainsString(agentserver.DoagentAllowedTools(true, "unscoped", true, ""), "mcp_unscoped_secret_mutation") {
		t.Fatal("an MCP tool returned by probing without a read_tools/apply_tools declaration must stay hidden")
	}
	if !sliceContainsString(agentserver.DoagentAllowedTools(true, "dodns", false, "linux"), "mcp_dodns_record_add") {
		t.Fatal("a declared plugin MCP must be visible on a compatible target mode")
	}
	if sliceContainsString(agentserver.DoagentAllowedTools(true, "dodns", true, "kubernetes"), "mcp_dodns_record_add") {
		t.Fatal("a target-mode-incompatible plugin MCP must stay hidden from the interactive session")
	}
	permissions := agentserver.EffectiveDoagentPermissions()
	presets, _ := permissions["presets"].(map[string]any)
	alwaysAllow, _ := presets["always_allow"].([]string)
	if !sliceContainsString(alwaysAllow, "mcp_dodns_query") || !sliceContainsString(alwaysAllow, "mcp_dodns_record_add") {
		t.Fatalf("global PermissionEngine allowlist must include declared read and apply tools: %#v", alwaysAllow)
	}
	if sliceContainsString(alwaysAllow, "mcp_unscoped_secret_mutation") {
		t.Fatalf("global PermissionEngine allowlist exposed an undeclared probed tool: %#v", alwaysAllow)
	}

	for _, skill := range []string{"unknown", " doweb ", " dodns ", " doemail ", "dosecurity"} {
		tools := agentserver.DoagentAllowedTools(true, skill, true, "")
		for _, tool := range []string{"mcp_doops_web", "mcp_doops_helm", "mcp_dodns_record_add", "mcp_doemail_account_create_plan"} {
			if sliceContainsString(tools, tool) {
				t.Fatalf("undeclared or untrimmed skill %q gained structured mutation tool %q", skill, tool)
			}
		}
	}
}

func TestSkillScopedBashApplyEvidenceRequiresCompletedBashAndPreservesFailure(t *testing.T) {
	for _, skill := range []string{"dosecurity", "dodns", "doemail", "custom-ops-skill"} {
		if agentserver.SkillRequiresStructuredMutationMCP(skill) {
			t.Fatalf("external or non-Core-MCP skill %q should allow audited Bash or plugin MCP apply evidence", skill)
		}
	}
	for _, skill := range []string{"", "k8s", "image-build"} {
		if !agentserver.SkillRequiresStructuredMutationMCP(skill) {
			t.Fatalf("Core MCP capability skill %q must require structured MCP attestation", skill)
		}
	}

	// Missing Bash/custom MCP call fails closed.
	empty := agentserver.NewDoagentToolTraceCollector(false)
	empty.AllowBashApplyEvidence = true
	if err := empty.RequireCompletedToolEvidence(); err == nil || !strings.HasPrefix(err.Error(), "doagent_apply_tool_evidence_missing") {
		t.Fatalf("empty bash apply error = %v, want evidence_missing", err)
	}

	// Completed Bash exit=0 passes and emits Bash receipt.
	zero := int32(0)
	okCollector := agentserver.NewDoagentToolTraceCollector(false)
	okCollector.AllowBashApplyEvidence = true
	okCollector.Calls["b1"] = agentserver.DoagentToolTrace{
		ToolCallID: "b1", ToolName: "Bash", Status: "completed", ExitCode: &zero,
	}
	if err := okCollector.RequireCompletedToolEvidence(); err != nil {
		t.Fatalf("completed Bash apply unexpectedly failed: %v", err)
	}
	_, report, err := okCollector.VerifiedMutationResult()
	if err != nil || report["outcome"] != "succeeded" || report["verified"] != true {
		t.Fatalf("unexpected Bash verifiedMutationResult: report=%#v err=%v", report, err)
	}

	// Completed external plugin MCP call passes as verified evidence; isError=true fails truthfully.
	okExtMCP := agentserver.NewDoagentToolTraceCollector(false)
	okExtMCP.AllowBashApplyEvidence = true
	okExtMCP.Calls["m1"] = agentserver.DoagentToolTrace{
		ToolCallID: "m1", ToolName: "mcp_dodns_record_add", Status: "completed",
		ResultJSON: json.RawMessage(`{"ok":true}`),
	}
	if err := okExtMCP.RequireCompletedToolEvidence(); err != nil {
		t.Fatalf("completed external plugin MCP apply unexpectedly failed: %v", err)
	}
	failExtMCP := agentserver.NewDoagentToolTraceCollector(false)
	failExtMCP.AllowBashApplyEvidence = true
	failExtMCP.Calls["m2"] = agentserver.DoagentToolTrace{
		ToolCallID: "m2", ToolName: "mcp_dodns_record_add", Status: "completed",
		ResultJSON: json.RawMessage(`{"isError":true,"message":"zone_check_failed"}`),
	}
	if err := failExtMCP.RequireCompletedToolEvidence(); err == nil || !strings.Contains(err.Error(), "doagent_apply_tool_failed: mcp_dodns_record_add") {
		t.Fatalf("failed external plugin MCP apply error = %v, want doagent_apply_tool_failed", err)
	}

	// Failed Bash fails truthfully.
	one := int32(1)
	failCollector := agentserver.NewDoagentToolTraceCollector(false)
	failCollector.AllowBashApplyEvidence = true
	failCollector.Calls["b2"] = agentserver.DoagentToolTrace{
		ToolCallID: "b2", ToolName: "Bash", Status: "failed", ExitCode: &one, ErrorCode: "command_failed",
	}
	if err := failCollector.RequireCompletedToolEvidence(); err == nil || !strings.Contains(err.Error(), "doagent_apply_tool_failed: Bash") {
		t.Fatalf("failed Bash apply error = %v, want doagent_apply_tool_failed", err)
	}
}

func sliceContainsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestDoagentPermissionRequestFailsClosedWithoutReply(t *testing.T) {
	rpcCalled := make(chan struct{}, 1)
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"permission.updated","params":{"sessionId":"permission-session","permission":{"id":"permission-1","title":"run mutating tool","toolName":"shell"}}}`)
			fmt.Fprintln(w)
		case "/rpc":
			rpcCalled <- struct{}{}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()

	err := agentserver.SubscribeDoagentSSEWithCollector(
		context.Background(),
		doagent.URL,
		"permission-session",
		func(agentserver.NotificationEvent) {},
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "permission required") {
		t.Fatalf("unexpected permission result: %v", err)
	}
	select {
	case <-rpcCalled:
		t.Fatal("DoOps bridge must never reply to doagent permission requests")
	case <-time.After(100 * time.Millisecond):
	}
}
