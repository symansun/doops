package agentserver

import (
	"context"
	"errors"
	"log"
	"strings"
)

// doagent answers session/prompt with a normal JSON-RPC result for states that
// are decided before admission. None of them admits a turn, so none of them may
// be reported as an unknown mutation outcome. The RPC codes below are emitted
// before admission and are stable protocol categories, not internal failures.
const (
	doagentRPCInvalidRequest  = -32602
	doagentRPCSessionNotFound = -32001
	doagentRPCRestricted      = -32003
)

// promptAdmissionKind is the Gateway-side classification of one session/prompt
// reply. The handler maps it to the wire error, the audit category and the UI
// state in one place instead of re-parsing result maps mid-flow.
type PromptAdmissionKind string

const (
	PromptAdmissionAccepted        PromptAdmissionKind = "accepted"
	PromptAdmissionQueuedNoTurn    PromptAdmissionKind = "queued_no_turn"
	PromptAdmissionNoPrompt        PromptAdmissionKind = "no_prompt"
	PromptAdmissionRejected        PromptAdmissionKind = "rejected"
	PromptAdmissionBusy            PromptAdmissionKind = "busy"
	PromptAdmissionTimedOut        PromptAdmissionKind = "timed_out"
	PromptAdmissionTransportFailed PromptAdmissionKind = "transport_failed"
	PromptAdmissionMalformed       PromptAdmissionKind = "malformed"
)

// promptQueueScope names the doagent queue that held the request: the
// per-session FIFO (a turn is already running in that session) or the
// process-global admission gate (the session was idle but every global turn
// permit was held).
type PromptQueueScope string

const (
	PromptQueueSession PromptQueueScope = "session"
	PromptQueueGlobal  PromptQueueScope = "global"
)

// promptAdmission is one classified prompt reply. detail carries only stable,
// non-sensitive text for logs; it never carries prompt content or credentials.
type promptAdmission struct {
	Kind           PromptAdmissionKind `json:"-" yaml:"-"`
	TurnID         string              `json:"-" yaml:"-"`
	QueueRequestID string              `json:"-" yaml:"-"`
	QueueScope     PromptQueueScope    `json:"-" yaml:"-"`
	QueuePosition  int                 `json:"-" yaml:"-"`
	GlobalPosition int                 `json:"-" yaml:"-"`
	rpcCode        int
	Detail         string `json:"-" yaml:"-"`
}

// classifyDoagentPromptAdmission maps a session/prompt JSON-RPC response to the
// admission state. A nil response or one without a usable result is malformed;
// the caller still owns what that means on the wire, because only it knows
// whether the transport also failed.
func ClassifyDoagentPromptAdmission(response map[string]interface{}) promptAdmission {
	if response == nil {
		return promptAdmission{Kind: PromptAdmissionMalformed, Detail: "empty response"}
	}
	if rpcErr, ok := response["error"]; ok && rpcErr != nil {
		if response["result"] != nil {
			// An error envelope that still carries a result proves neither an
			// admission nor a pre-admission refusal. Keep the old conservative
			// rule: treat it as a transport failure and probe the session.
			return promptAdmission{Kind: PromptAdmissionTransportFailed, Detail: "error with result"}
		}
		errorObject, _ := rpcErr.(map[string]interface{})
		data, _ := errorObject["data"].(map[string]interface{})
		admission := promptAdmission{rpcCode: doagentIntField(errorObject, "code")}
		if data["failureClass"] == "admission_timeout" {
			// Only an atomic withdrawal before preparation/admission proves the
			// request cannot start later. Older timeout replies lack that fact.
			if data["executionStarted"] == false && data["retryable"] == true {
				admission.Kind = PromptAdmissionTimedOut
				admission.Detail = "request withdrawn before admission"
				return admission
			}
			admission.Kind = PromptAdmissionTransportFailed
			admission.Detail = "admission_timeout"
			return admission
		}
		message, _ := errorObject["message"].(string)
		if admission.rpcCode == -32000 && (message == DoagentPromptBusy || strings.HasPrefix(message, DoagentPromptBusy+":")) {
			admission.Kind = PromptAdmissionBusy
			admission.Detail = "busy request was not queued"
			return admission
		}
		switch admission.rpcCode {
		case doagentRPCInvalidRequest, doagentRPCSessionNotFound, doagentRPCRestricted:
			admission.Kind = PromptAdmissionRejected
			admission.Detail = "pre-admission rpc error"
		default:
			admission.Kind = PromptAdmissionTransportFailed
			admission.Detail = "rpc error"
		}
		return admission
	}
	result, ok := response["result"].(map[string]interface{})
	if !ok {
		return promptAdmission{Kind: PromptAdmissionMalformed, Detail: "result must be an object"}
	}
	switch status, _ := result["status"].(string); status {
	case "accepted":
		turnID := strings.TrimSpace(doagentStringField(result, "turnId"))
		if turnID == "" {
			return promptAdmission{Kind: PromptAdmissionMalformed, Detail: "accepted without turn id"}
		}
		return promptAdmission{Kind: PromptAdmissionAccepted, TurnID: turnID}
	case "queued":
		// A queued reply that already names its turn was promoted to admission:
		// that is a normal turn, not a pre-admission state.
		if turnID := strings.TrimSpace(doagentStringField(result, "turnId")); turnID != "" {
			return promptAdmission{Kind: PromptAdmissionAccepted, TurnID: turnID}
		}
		admission := promptAdmission{
			Kind:           PromptAdmissionQueuedNoTurn,
			QueueScope:     PromptQueueSession,
			QueuePosition:  doagentIntField(result, "queuePosition"),
			QueueRequestID: strings.TrimSpace(doagentStringField(result, "queueRequestId")),
		}
		if global, ok := result["globalPosition"]; ok && global != nil {
			// doagent consults the global gate only while the session is idle, so
			// this scope also proves the session had no active turn when the
			// prompt arrived.
			admission.QueueScope = PromptQueueGlobal
			admission.GlobalPosition = doagentIntField(result, "globalPosition")
		}
		return admission
	case "no_prompt":
		return promptAdmission{Kind: PromptAdmissionNoPrompt, Detail: "prompt was empty"}
	default:
		return promptAdmission{Kind: PromptAdmissionMalformed, Detail: "unknown prompt status"}
	}
}

// doagentPromptQueued is the stable category for a queued request whose queue
// entry this call removed: this request has no turn, no mutation can have
// started, and the caller may retry (preferably with a new session).
const DoagentPromptQueued = "doagent_prompt_queued"

// doagentPromptCleanupUnknown is the stable category for a queued request that
// may still run in the background: this request has no turn, but its queue entry
// was not provably removed. It must never be retried automatically.
const DoagentPromptCleanupUnknown = "doagent_prompt_queue_cleanup_unknown"

// doagentPromptNoPrompt is the stable category for an empty prompt.
const DoagentPromptNoPrompt = "doagent_prompt_no_prompt"

const DoagentPromptBusy = "doagent_prompt_busy"
const DoagentPromptAdmissionUnsupported = "doagent_prompt_admission_unsupported"
const DoagentPromptAdmissionUnavailable = "doagent_prompt_admission_unavailable"
const DoagentPromptAdmissionTimeout = "doagent_prompt_admission_timeout"
const DoagentPromptCancelledBeforeAdmission = "doagent_prompt_cancelled_before_admission"

// Reject busy requests before they become background work. Checking the
// capability before each prompt also detects a runtime replaced at the same URL.
func requireDoagentPromptAdmission(ctx context.Context, baseURL string) error {
	response, err := doagentRPCContext(ctx, baseURL, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "prompt-admission-capability",
		"method":  "initialize",
		"params":  map[string]interface{}{},
	})
	if err != nil {
		return errors.New(DoagentPromptAdmissionUnavailable)
	}
	result, ok := response["result"].(map[string]interface{})
	if !ok || response["error"] != nil {
		return errors.New(DoagentPromptAdmissionUnavailable)
	}
	capabilities, _ := result["agentCapabilities"].(map[string]interface{})
	prompt, _ := capabilities["promptCapabilities"].(map[string]interface{})
	if supported, _ := prompt["rejectWhenBusy"].(bool); !supported {
		return errors.New(DoagentPromptAdmissionUnsupported)
	}
	return nil
}

// A queued response violates the negotiated rejectWhenBusy contract. Only an
// exact request cancellation can establish that it will not execute later.
func settleQueuedPromptWS(ctx context.Context, reqID interface{}, doagentURL, targetSessionID string, admission promptAdmission, writeJSON func(v interface{})) {
	log.Printf("doagent violated rejectWhenBusy admission contract: doagent_session=%s", targetSessionID)
	if admission.QueueRequestID != "" {
		// doagent named this queue entry, so the cleanup can remove exactly one
		// request and is safe even in a session the Gateway shares with another
		// caller.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), doagentCancellationTimeout)
		defer cancel()
		status, err := cancelDoagentQueuedRequest(cleanupCtx, doagentURL, targetSessionID, admission.QueueRequestID)
		if err != nil || status != "queued_cancelled" {
			log.Printf("doagent prompt queue cleanup unconfirmed: doagent_session=%s queue_request=%s status=%s error=%v",
				targetSessionID, admission.QueueRequestID, status, err)
			writeJSON(BuildErrorResponse(reqID, -32603, DoagentPromptCleanupUnknown))
			return
		}
		writeJSON(BuildErrorResponse(reqID, -32603, DoagentPromptQueued))
		return
	}
	writeJSON(BuildErrorResponse(reqID, -32603, DoagentPromptCleanupUnknown))
}

// cancelDoagentQueuedRequest removes exactly the queued request the reply named.
// It reports doagent's status (queued_cancelled / queued_not_found) so the
// caller can tell a confirmed cleanup from an unconfirmed one.
func cancelDoagentQueuedRequest(ctx context.Context, baseURL, sessionID, queueRequestID string) (string, error) {
	response, err := doagentRPCContext(ctx, baseURL, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "cancel-queued-" + queueRequestID,
		"method":  "session/cancel",
		"params": map[string]interface{}{
			"sessionId":      sessionID,
			"queueRequestId": queueRequestID,
		},
	})
	if err != nil {
		return "", err
	}
	result, _ := response["result"].(map[string]interface{})
	status, _ := result["status"].(string)
	return status, nil
}

// logDoagentPromptAdmission records the classified admission without prompt
// content, credentials or model payloads.
func logDoagentPromptAdmission(doopsSessionID, targetSessionID string, admission promptAdmission) {
	log.Printf("doagent prompt admission: session=%s doagent_session=%s category=%s queue_scope=%s queue_position=%d global_position=%d rpc_code=%d carried_turn=%t detail=%s",
		doopsSessionID, targetSessionID, admission.Kind, admission.QueueScope,
		admission.QueuePosition, admission.GlobalPosition, admission.rpcCode,
		admission.TurnID != "", admission.Detail)
}

func doagentStringField(fields map[string]interface{}, key string) string {
	value, _ := fields[key].(string)
	return value
}

func doagentIntField(fields map[string]interface{}, key string) int {
	switch value := fields[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	default:
		return 0
	}
}
