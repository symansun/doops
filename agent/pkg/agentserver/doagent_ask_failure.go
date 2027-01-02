package agentserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/user/doops/protocol/api"
)

func promptContextResponse(id interface{}, cause error, beforeAdmission bool) api.JSONRPCResponse {
	if cause == context.DeadlineExceeded {
		if beforeAdmission {
			return BuildErrorResponse(id, -32603, DoagentPromptAdmissionTimeout)
		}
		return BuildErrorResponse(id, -32603, "operation_timeout")
	}
	if beforeAdmission {
		return BuildErrorResponse(id, -32007, DoagentPromptCancelledBeforeAdmission)
	}
	return BuildErrorResponse(id, -32007, "operation canceled")
}

const (
	AskToolFailed    = "doagent_tool_failed"
	AskToolTimeout   = "doagent_tool_timeout"
	AskToolCancelled = "doagent_tool_cancelled"
)

// In interactive chat (non-apply; apply has its own strict mutation attestation
// path), a tool call that fails during exploration or retry (e.g. a trailing
// kubectl logs probe failing after 47 successful commands) must not falsely turn
// a completed AI answer into a red "消息发送失败" error when at least one tool
// call in the turn succeeded. The failed attempt remains visible in the tool
// timeline and Gateway audit.
// Policy-denied calls, timeouts, cancellations, and total-wipeout turns (zero
// successful tool calls in the turn) stay failures.
func hasSuccessfulAskTool(traces []DoagentToolTrace) bool {
	for _, trace := range traces {
		if trace.Status != "completed" {
			continue
		}
		var result struct {
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(trace.ResultJSON, &result) != nil || !result.IsError {
			return true // no parseable isError means success, as in the failure scan
		}
	}
	return false
}

func exploratoryAskFailure(failed DoagentToolTrace, hasAnySuccess bool) bool {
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
func (c *DoagentToolTraceCollector) AskFailureResponse(id interface{}) *api.JSONRPCResponse {
	var messages []string
	var failures []map[string]interface{}
	category := AskToolFailed
	traces := c.orderedTraces()
	hasAnySuccess := hasSuccessfulAskTool(traces)
	for _, trace := range traces {
		if trace.Status != "failed" {
			var result struct {
				IsError bool `json:"isError"`
			}
			if trace.Status != "completed" || json.Unmarshal(trace.ResultJSON, &result) != nil || !result.IsError {
				continue
			}
		}
		if exploratoryAskFailure(trace, hasAnySuccess) {
			continue
		}
		code := trace.ErrorCode
		if code == "" || len(code) > 64 || SanitizeCredentialCategory(code) != code {
			code = "tool_failed"
		}
		switch code {
		case "tool_cancelled", "cancelled":
			category = AskToolCancelled
		case "tool_timeout", "timeout":
			if category != AskToolCancelled {
				category = AskToolTimeout
			}
		}
		name := SanitizeSecretText(trace.ToolName)
		description := name + ": " + code
		switch name {
		case "Bash":
			description = "doagent_native_command_failed: " + description
		}
		if trace.policyDenial != "" {
			description += ": " + trace.policyDenial
		}
		messages = append(messages, description)
		failure := map[string]interface{}{
			"toolName": name, "toolCallId": SanitizeSecretText(trace.ToolCallID), "errorCode": code,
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
		category = AskToolCancelled
	case turn["stopReason"] == "llm_call_timeout" || turn["failureClass"] == "llm_call_timeout":
		category = AskToolTimeout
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
