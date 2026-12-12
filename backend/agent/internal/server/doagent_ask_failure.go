package server

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/user/doops/agent/api"
)

func promptContextResponse(id interface{}, cause error, beforeAdmission bool) api.JSONRPCResponse {
	if cause == context.DeadlineExceeded {
		if beforeAdmission {
			return buildErrorResponse(id, -32603, doagentPromptAdmissionTimeout)
		}
		return buildErrorResponse(id, -32603, "operation_timeout")
	}
	if beforeAdmission {
		return buildErrorResponse(id, -32007, doagentPromptCancelledBeforeAdmission)
	}
	return buildErrorResponse(id, -32007, "operation canceled")
}

const (
	askToolFailed    = "doagent_tool_failed"
	askToolTimeout   = "doagent_tool_timeout"
	askToolCancelled = "doagent_tool_cancelled"
)

var askReadOnlyTools = []string{"mcp_doops_k8s_read", "mcp_doops_web_read", "mcp_doops_kb_read", "mcp_dosql_read"}
var askWorkspaceProbeTools = []string{"Read", "glob", "grep"}

// A call that did not run or whose nonzero exit / diagnostic error is normal
// exploration is corrected by a later successful call in the same turn, as
// correctedHelmCall does for an unexecuted Helm validation failure. Covered
// failures: a read-only MCP tool error (mcp_error or mcp_tool_error, e.g.
// probing a non-existent K8s resource or namespace) when recovered by a later
// successful read-only MCP or Bash call, a Bash command_failed (nonzero exit),
// and a workspace-sandboxed Read/glob/grep path_denied or not-found probe that
// the model recovers from in the same turn via Read/glob/grep, Bash, or a
// read-only MCP tool.
// A policy-denied Bash call stays a failure so the attempted blocked command
// remains visible. Timeouts, cancellations, mutation failures and unrecovered
// probes stay failures.
func correctedAskFailure(traces []doagentToolTrace, index int) bool {
	failed := traces[index]
	if failed.terminalSequence == 0 {
		return false
	}
	allowCrossToolRecovery := false
	switch {
	case stringSliceContains(askReadOnlyTools, failed.ToolName) &&
		(failed.ErrorCode == "mcp_error" || failed.ErrorCode == "mcp_tool_error"):
		allowCrossToolRecovery = true
	case failed.ToolName == "Bash" && failed.ErrorCode == "command_failed" && failed.policyDenial == "":
	case stringSliceContains(askWorkspaceProbeTools, failed.ToolName) &&
		(failed.ErrorCode == "path_denied" || failed.ErrorCode == "file_not_found" || failed.ErrorCode == "not_found"):
		allowCrossToolRecovery = true
	default:
		return false
	}
	for _, next := range traces[index+1:] {
		if next.sequence <= failed.terminalSequence || next.Status != "completed" {
			continue
		}
		if allowCrossToolRecovery {
			if next.ToolName != "Bash" &&
				!stringSliceContains(askWorkspaceProbeTools, next.ToolName) &&
				!stringSliceContains(askReadOnlyTools, next.ToolName) {
				continue
			}
		} else if next.ToolName != failed.ToolName {
			continue
		}
		var result struct {
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(next.resultJSON, &result) != nil || !result.IsError {
			return true // no parseable isError means success, as in the failure scan
		}
	}
	return false
}

// The collector has received the matching turn_finished before this is called.
// Keep every failed call, including failures followed by a successful retry.
func (c *doagentToolTraceCollector) askFailureResponse(id interface{}) *api.JSONRPCResponse {
	var messages []string
	var failures []map[string]interface{}
	category := askToolFailed
	traces := c.orderedTraces()
	for i, trace := range traces {
		if trace.Status != "failed" {
			var result struct {
				IsError bool `json:"isError"`
			}
			if trace.Status != "completed" || json.Unmarshal(trace.resultJSON, &result) != nil || !result.IsError {
				continue
			}
		}
		if correctedAskFailure(traces, i) {
			continue
		}
		code := trace.ErrorCode
		if code == "" || len(code) > 64 || sanitizeCredentialCategory(code) != code {
			code = "tool_failed"
		}
		switch code {
		case "tool_cancelled", "cancelled":
			category = askToolCancelled
		case "tool_timeout", "timeout":
			if category != askToolCancelled {
				category = askToolTimeout
			}
		}
		name := sanitizeSecretText(trace.ToolName)
		description := name + ": " + code
		switch name {
		case "Bash":
			description = "doagent_native_command_failed: " + description
		case "mcp_dosql_read", "dosql_read":
			description = "dosql_query_failed: " + description
		}
		if trace.policyDenial != "" {
			description += ": " + trace.policyDenial
		}
		messages = append(messages, description)
		failure := map[string]interface{}{
			"toolName": name, "toolCallId": sanitizeSecretText(trace.ToolCallID), "errorCode": code,
		}
		if trace.ExitCode != nil {
			failure["exitCode"] = *trace.ExitCode
		}
		failures = append(failures, failure)
	}
	// A cancelled or expired turn is authoritative even when earlier tools failed.
	turn := c.turnResult
	switch {
	case turn["status"] == "cancelled":
		category = askToolCancelled
	case turn["stopReason"] == "llm_call_timeout" || turn["failureClass"] == "llm_call_timeout":
		category = askToolTimeout
	case len(failures) == 0:
		return nil
	}
	text := category
	if len(messages) > 0 {
		text += ": " + strings.Join(messages, "; ")
	}
	fields := map[string]interface{}{"errorCode": category}
	if len(failures) > 0 {
		fields["toolFailures"] = failures
	}
	response := buildStructuredToolErrorResponse(id, text, fields)
	return &response
}
