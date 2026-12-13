package server

import (
	"context"
	"encoding/json"
	"fmt"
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

// In interactive chat (non-apply; apply has its own strict mutation attestation
// path), a tool call that fails during exploration or retry (e.g. a trailing
// kubectl logs probe failing after 47 successful commands) must not falsely turn
// a completed AI answer into a red "消息发送失败" error when at least one tool
// call in the turn succeeded. The failed attempt remains visible in the tool
// timeline and Gateway audit.
// Policy-denied calls, timeouts, cancellations, and total-wipeout turns (zero
// successful tool calls in the turn) stay failures.
func hasSuccessfulAskTool(traces []doagentToolTrace) bool {
	for _, trace := range traces {
		if trace.Status != "completed" {
			continue
		}
		var result struct {
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(trace.resultJSON, &result) != nil || !result.IsError {
			return true // no parseable isError means success, as in the failure scan
		}
	}
	return false
}

func exploratoryAskFailure(failed doagentToolTrace, hasAnySuccess bool) bool {
	if !hasAnySuccess || failed.policyDenial != "" {
		return false
	}
	switch failed.ErrorCode {
	case "tool_timeout", "timeout", "tool_cancelled", "cancelled":
		return false
	}
	return true
}

func formatDedupedFailureMessages(messages []string) string {
	if len(messages) == 0 {
		return ""
	}
	counts := make(map[string]int, len(messages))
	order := make([]string, 0, len(messages))
	for _, msg := range messages {
		if counts[msg] == 0 {
			order = append(order, msg)
		}
		counts[msg]++
	}
	out := make([]string, 0, len(order))
	for _, msg := range order {
		if counts[msg] > 1 {
			out = append(out, fmt.Sprintf("%s (×%d)", msg, counts[msg]))
		} else {
			out = append(out, msg)
		}
	}
	return strings.Join(out, "; ")
}

// The collector has received the matching turn_finished before this is called.
// Keep every failed call, including failures followed by a successful retry.
func (c *doagentToolTraceCollector) askFailureResponse(id interface{}) *api.JSONRPCResponse {
	var messages []string
	var failures []map[string]interface{}
	category := askToolFailed
	traces := c.orderedTraces()
	hasAnySuccess := hasSuccessfulAskTool(traces)
	for _, trace := range traces {
		if trace.Status != "failed" {
			var result struct {
				IsError bool `json:"isError"`
			}
			if trace.Status != "completed" || json.Unmarshal(trace.resultJSON, &result) != nil || !result.IsError {
				continue
			}
		}
		if exploratoryAskFailure(trace, hasAnySuccess) {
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
		text += ": " + formatDedupedFailureMessages(messages)
	}
	fields := map[string]interface{}{"errorCode": category}
	if len(failures) > 0 {
		fields["toolFailures"] = failures
	}
	response := buildStructuredToolErrorResponse(id, text, fields)
	return &response
}
