package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"reflect"
	"testing"
	"time"
)

func TestAskToolFailuresReachGatewayAudit(t *testing.T) {
	type call struct{ id, name, status, code string }
	for _, tc := range []struct {
		name, terminal, reason, auditStatus, category string
		calls                                         []call
		wantIDs                                       []string
	}{
		{"normal", "completed", "end_turn", "success", "", []call{{"read", "mcp_doops_web_read", "completed", ""}}, nil},
		{"read-errors-unrecovered", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"k8s", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
			{"web", "mcp_doops_web_read", "failed", ""},
		}, []string{"k8s", "web"}},
		{"rejected-then-corrected", "completed", "end_turn", "success", "", []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_error"},
			{"good", "mcp_doops_k8s_read", "completed", ""},
		}, nil},
		{"rejected-without-retry", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_error"},
		}, []string{"bad"}},
		{"rejected-other-readonly-tool-recovers", "completed", "end_turn", "success", "", []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_error"},
			{"other", "mcp_doops_web_read", "completed", ""},
		}, nil},
		{"trailing-exploratory-probe-after-success", "completed", "end_turn", "success", "", []call{
			{"good", "mcp_doops_k8s_read", "completed", ""},
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_error"},
		}, nil},
		{"repeated-unrecovered-errors-deduped", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"k1", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
			{"k2", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
			{"k3", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
		}, []string{"k1", "k2", "k3"}},
		{"readonly-mcp-tool-error-recovered-by-retry", "completed", "end_turn", "success", "", []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
			{"good", "mcp_doops_k8s_read", "completed", ""},
		}, nil},
		{"readonly-mcp-tool-error-recovered-by-bash", "completed", "end_turn", "success", "", []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
			{"bash", "Bash", "completed", ""},
		}, nil},
		{"write-tool-error-recovered-by-retry", "completed", "end_turn", "success", "", []call{
			{"bad", "mcp_doops_k8s_write", "failed", "mcp_tool_error"},
			{"good", "mcp_doops_k8s_write", "completed", ""},
		}, nil},
		{"write-tool-error-without-recovery", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"bad", "mcp_doops_k8s_write", "failed", "mcp_tool_error"},
		}, []string{"bad"}},
		{"readonly-mcp-tool-error-without-recovery", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"bad", "mcp_doops_k8s_read", "failed", "mcp_tool_error"},
		}, []string{"bad"}},
		{"nonzero-then-corrected", "completed", "end_turn", "success", "", []call{
			{"bad", "Bash", "failed", "command_failed"},
			{"good", "Bash", "completed", ""},
		}, nil},
		{"read-path-denied-then-bash-recovers", "completed", "end_turn", "success", "", []call{
			{"probe1", "Read", "failed", "path_denied"},
			{"probe2", "Read", "failed", "path_denied"},
			{"bash", "Bash", "completed", ""},
		}, nil},
		{"read-path-denied-without-recovery", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"probe1", "Read", "failed", "path_denied"},
		}, []string{"probe1"}},
		{"timeout", "completed", "end_turn", "timeout", agentserver.AskToolTimeout, []call{
			{"bash", "Bash", "failed", "tool_timeout"}, {"retry", "Bash", "completed", ""},
		}, []string{"bash"}},
		{"nonzero", "completed", "end_turn", "error", agentserver.AskToolFailed, []call{
			{"nonzero", "Bash", "failed", "command_failed"},
		}, []string{"nonzero"}},
		{"tool-cancel", "completed", "end_turn", "canceled", agentserver.AskToolCancelled, []call{
			{"web", "mcp_doops_web_read", "failed", "tool_cancelled"},
		}, []string{"web"}},
		{"turn-cancel", "cancelled", "cancelled", "canceled", agentserver.AskToolCancelled, []call{
			{"bash", "Bash", "failed", "tool_timeout"},
		}, []string{"bash"}},
		{"turn-timeout", "failed", "llm_call_timeout", "timeout", agentserver.AskToolTimeout, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newCancellationDoagentMock(t, "", "")
			f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
			startClusterAgent(t, f, "dev")
			client := f.client(t, f.admin)
			session := "audit-" + tc.name
			lifecycleSend(t, client, 2, "doops_agent_prompt", session, map[string]any{"instruction": "check workload"})
			awaitCancellationTestSignal(t, mock.prompted)
			send := func(sid string, update map[string]any) {
				mock.events <- map[string]any{"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{"sessionId": sid, "update": update}}
			}
			const sid, turn = "cancel-agent-session", "cancel-turn"
			for _, stale := range []struct {
				sid, turn string
				replay    bool
			}{{"other-session", turn, false}, {sid, "other-turn", false}, {sid, "", false}, {sid, turn, true}} {
				send(stale.sid, map[string]any{"sessionUpdate": "tool_call_update", "turnId": stale.turn, "replay": stale.replay,
					"toolName": "Bash", "toolCallId": "stale", "status": "failed", "errorCode": "tool_cancelled"})
			}
			for _, call := range tc.calls {
				send(sid, map[string]any{"sessionUpdate": "tool_call", "turnId": turn, "toolCallId": call.id,
					"toolName": call.name, "status": "in_progress"})
				result := map[string]any{"sessionUpdate": "tool_call_update", "turnId": turn,
					"toolCallId": call.id, "status": call.status, "errorCode": call.code}
				if call.id == "nonzero" {
					result["exitCode"] = 37
				}
				for range 2 { // A repeated terminal frame still represents one call.
					send(sid, result)
				}
			}
			send(sid, map[string]any{"sessionUpdate": "agent_message", "turnId": turn,
				"content": map[string]any{"type": "text", "text": `{"errorCode":"tool_timeout","isError":true,"summary":"all checks succeeded"}`}})
			send(sid, map[string]any{"sessionUpdate": "turn_finished", "turnId": turn, "status": tc.terminal, "stopReason": tc.reason})
			result := requireK8SToolResult(t, readK8SFunctionalResponse(t, client, 2))
			if (result["isError"] == true) != (tc.category != "") || agentserver.StringField(result, "errorCode") != tc.category {
				t.Fatalf("unexpected terminal result: %#v", result)
			}
			var ids []string
			failures, _ := result["toolFailures"].([]any)
			for _, item := range failures {
				failure := item.(map[string]any)
				ids = append(ids, agentserver.StringField(failure, "toolCallId"))
				if agentserver.StringField(failure, "toolName") == "" || agentserver.StringField(failure, "errorCode") == "" {
					t.Fatalf("incomplete failed call: %#v", failure)
				}
				if failure["toolCallId"] == "nonzero" && (failure["exitCode"] != float64(37) || failure["errorCode"] != "command_failed") {
					t.Fatalf("lost native command receipt: %#v", failure)
				}
			}
			if !reflect.DeepEqual(ids, tc.wantIDs) {
				t.Fatalf("failed calls %v, want %v", ids, tc.wantIDs)
			}
			events, err := f.store.ListAuditFiltered(AuditFilter{Session: session, Action: ActionAsk})
			if err != nil || len(events) != 1 || events[0].Status != tc.auditStatus || events[0].Error != tc.category {
				t.Fatalf("terminal audit %#v, %v", events, err)
			}
		})
	}
}

func TestAskGatewayInterruptionAudit(t *testing.T) {
	for _, tc := range []struct {
		name, status, category, message string
		limit                           time.Duration
	}{
		{"deadline", "timeout", "operation_timeout", "operation timed out", 150 * time.Millisecond},
		{"cancel", "canceled", "operation_canceled", "operation canceled", 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExecutionLifecycleFixture(t, GatewayHubOptions{OperationTimeout: tc.limit})
			remote := f.agent(t, "ask-interruption")
			client := f.client(t, f.admin)
			session := "ask-" + tc.name
			lifecycleSend(t, client, 2, "doops_agent_prompt", session, map[string]any{"instruction": "check workload"})
			call := remote.call(t, "doops_agent_prompt", session)
			if tc.name == "cancel" {
				writeGatewayJSON(t, client, map[string]any{"jsonrpc": "2.0", "method": "tools/cancel", "id": 3,
					"params": map[string]any{"id": 2}})
				lifecycleResponse(t, client, 3, "")
			}
			select {
			case id := <-remote.cancels:
				if id != call.id {
					t.Fatalf("cancel referred to %d, want %d", id, call.id)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("original operation did not receive cancellation")
			}
			remote.complete(t, call, "operation canceled")
			lifecycleResponse(t, client, 2, tc.message)
			events, err := f.store.ListAuditFiltered(AuditFilter{Session: session, Action: ActionAsk})
			if err != nil || len(events) != 1 || events[0].Status != tc.status || events[0].Error != tc.category {
				t.Fatalf("interruption audit %#v, %v", events, err)
			}
		})
	}
}
