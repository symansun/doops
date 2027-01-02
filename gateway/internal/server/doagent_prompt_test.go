package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAgentPromptNotificationIncludesAssistantDeltaKind(t *testing.T) {
	prompted := make(chan struct{})
	receivedPrompt := make(chan string, 1)
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var req map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode rpc: %v", err)
			}
			switch req["method"] {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  doagentAdmissionCapabilities(),
				})
			case "session/new":
				params, _ := req["params"].(map[string]interface{})
				if params["permissionMode"] != "auto" {
					t.Fatalf("doagent sessions must use native auto mode with DoOps tool boundaries: %#v", params)
				}
				if strings.Contains(fmt.Sprint(params["systemPrompt"]), "Current DoOps session_id") {
					t.Fatalf("runtime session leaked into model prompt: %#v", params)
				}
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{"sessionId": "doagent-kind"},
				})
			case "session/setMode":
				params, _ := req["params"].(map[string]interface{})
				if params["modeId"] != "auto" {
					t.Fatalf("generic prompt must use native auto mode: %#v", req)
				}
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{},
				})
			case "session/prompt":
				params, _ := req["params"].(map[string]interface{})
				prompt, _ := params["prompt"].(string)
				allowed, _ := params["allowedTools"].([]interface{})
				if strings.Join(interfaceStringValues(allowed), ",") != "Read,glob,grep,Skill,Agent,mcp_doops_inventory_search,mcp_doops_monitor_read,mcp_doops_kb_read,mcp_doops_readonly_exec,mcp_doops_skill_exec,mcp_doops_ssh_exec" {
					t.Fatalf("ordinary prompt must expose the Auto diagnostic tool surface: %#v", params)
				}
				if params["responseMode"] != "stream" {
					t.Fatalf("prompt must request SSE terminal delivery: %#v", params)
				}
				receivedPrompt <- prompt
				close(prompted)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result": map[string]interface{}{
						"status":   "accepted",
						"delivery": "sse",
						"turnId":   "turn-kind",
					},
				})
			default:
				t.Fatalf("unexpected rpc method: %v", req["method"])
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-prompted
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","turnId":"turn-kind","content":{"type":"text","text":"hello"}}}}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message","turnId":"turn-kind","content":{"type":"text","text":"done"}}}}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_finished","turnId":"turn-kind","status":"completed","stopReason":"end_turn"}}}`)
			fmt.Fprintln(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	rawArgs, _ := json.Marshal(map[string]interface{}{
		"session_id":  "kind-prompt",
		"instruction": "hello",
	})
	if err := conn.WriteJSON(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name":      "doops_agent_prompt",
			"arguments": json.RawMessage(rawArgs),
		},
	}); err != nil {
		t.Fatalf("call prompt: %v", err)
	}

	msg := readNotification(t, conn)
	params, _ := msg["params"].(map[string]interface{})
	if params["kind"] != "assistant_delta" {
		t.Fatalf("expected assistant_delta notification kind, got %#v", params)
	}
	if params["data"] != "hello" {
		t.Fatalf("expected first assistant chunk, got %#v", params["data"])
	}

	for {
		var result map[string]interface{}
		if err := conn.ReadJSON(&result); err != nil {
			t.Fatalf("read prompt result: %v", err)
		}
		if _, ok := result["method"]; ok {
			continue
		}
		toolResult, _ := result["result"].(map[string]interface{})
		content, _ := toolResult["content"].([]interface{})
		if len(content) != 1 {
			t.Fatalf("expected text-only prompt result, got %#v", result)
		}
		if _, ok := toolResult["structuredContent"]; ok {
			t.Fatalf("doops_agent_prompt must not return structured content: %#v", toolResult)
		}
		break
	}

	if prompt := <-receivedPrompt; strings.Contains(prompt, "deploy.sh") {
		t.Fatalf("agent prompt must not inject a deploy.sh generation contract: %s", prompt)
	}
}

func TestAgentPromptRefreshesPermissionModeForReusedSession(t *testing.T) {
	var mu sync.Mutex
	permissionRefreshes := 0
	promptCount := 0
	prompted := make(chan string, 2)
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var req map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode rpc: %v", err)
				return
			}
			id := req["id"]
			switch req["method"] {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": id,
					"result": doagentAdmissionCapabilities(),
				})
			case "session/new":
				params, _ := req["params"].(map[string]interface{})
				if params["permissionMode"] != "auto" {
					t.Fatalf("DoOps must always establish auto permission mode: %#v", params)
				}
				if _, hasCwd := params["cwd"]; !hasCwd {
					mu.Lock()
					permissionRefreshes++
					mu.Unlock()
				}
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": id,
					"result": map[string]interface{}{"sessionId": "reused-agent-session"},
				})
			case "session/setMode":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": id, "result": map[string]interface{}{},
				})
			case "session/prompt":
				mu.Lock()
				promptCount++
				turnID := fmt.Sprintf("reused-turn-%d", promptCount)
				mu.Unlock()
				prompted <- turnID
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": id,
					"result": map[string]interface{}{"status": "accepted", "turnId": turnID},
				})
			default:
				t.Errorf("unexpected rpc method: %v", req["method"])
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			turnID := <-prompted
			fmt.Fprintf(w, "data: %s\n\n", fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_finished","turnId":%q,"status":"completed","stopReason":"end_turn"}}}`, turnID))
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	args := map[string]interface{}{"session_id": "reused-permission", "instruction": "inspect"}
	for range 2 {
		result := callToolResult(t, conn, "doops_agent_prompt", args)
		if _, ok := result["error"]; ok {
			t.Fatalf("reused prompt failed: %#v", result)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if permissionRefreshes != 1 {
		t.Fatalf("expected exactly one permission refresh for the reused session, got %d", permissionRefreshes)
	}
}

// The prompt tells the model which tools to call. Every mcp_* tool it names must be
// one the Agent actually offers in some mode, or the model is sent to a tool that
// does not exist.
func TestAgentSystemPromptNamesOnlyOfferedTools(t *testing.T) {
	prompt, err := os.ReadFile(filepath.Join("..", "..", "..", "skill", "agent", "system_prompt.md"))
	if err != nil {
		t.Fatalf("read system prompt: %v", err)
	}
	offered := map[string]bool{}
	for _, apply := range []bool{false, true} {
		for _, skill := range []string{"", "doweb"} {
			for _, tool := range agentserver.DoagentAllowedTools(apply, skill, true, "") {
				offered[tool] = true
			}
		}
	}
	named := regexp.MustCompile(`mcp_[a-z0-9_]+`).FindAllString(string(prompt), -1)
	if len(named) == 0 {
		t.Fatal("system prompt names no tools")
	}
	for _, tool := range named {
		if !offered[tool] {
			t.Errorf("system prompt names %s, which the Agent never offers", tool)
		}
	}
}

func TestAgentPromptReturnsAdmissionErrorImmediately(t *testing.T) {
	prompted := make(chan struct{})
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var req map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode rpc: %v", err)
				return
			}
			switch req["method"] {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": req["id"], "result": doagentAdmissionCapabilities(),
				})
			case "session/new":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{"sessionId": "admission-error"},
				})
			case "session/setMode":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{},
				})
			case "session/prompt":
				close(prompted)
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"error":   map[string]interface{}{"code": -32003, "message": "queue full"},
				})
			default:
				t.Errorf("unexpected rpc method: %v", req["method"])
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-prompted
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	started := time.Now()
	result := callToolResult(t, conn, "doops_agent_prompt", map[string]interface{}{
		"session_id":  "admission-error",
		"instruction": "inspect",
	})
	if !strings.Contains(fmt.Sprint(result), "doagent_prompt_rejected") ||
		strings.Contains(fmt.Sprint(result), "queue full") {
		t.Fatalf("prompt admission error must return only a stable category: %#v", result)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("prompt admission error must not wait for SSE timeout, took %s", elapsed)
	}
}

func TestAgentApplyPreservesVerifiedHelmWhenTurnIsIncomplete(t *testing.T) {
	for _, terminal := range []struct {
		status, stopReason, failureClass string
	}{
		{"failed", "error", "agent_loop_error"},
		{"interrupted", "budget_exceeded", "budget_exceeded"},
		{"interrupted", "context_limit", "context_limit"},
		{"interrupted", "diminishing_returns", "diminishing_returns"},
		{"failed", "goal_evaluation_failed", "goal_evaluation_failed"},
		{"cancelled", "cancelled", ""},
		{"needs_input", "needs_input", ""},
	} {
		t.Run(terminal.stopReason, func(t *testing.T) {
			testAgentApplyTerminalHelmResult(t, false, false, map[string]interface{}{
				"status": terminal.status, "stopReason": terminal.stopReason,
				"failureClass":  terminal.failureClass,
				"failureReason": `{"password":"` + strings.Repeat("synthetic-turn-json-secret", 100) + `"}`,
				"error":         "token: " + strings.Repeat("synthetic-turn-yaml-secret", 100),
			})
		})
	}
}

func TestAgentApplySucceedsWhenTurnAndHelmComplete(t *testing.T) {
	testAgentApplyTerminalHelmResult(t, false, false, map[string]interface{}{
		"status": "completed", "stopReason": "end_turn",
	})
}

func TestAgentApplyKnownHelmFailureDoesNotBecomeUnknown(t *testing.T) {
	testAgentApplyTerminalHelmResult(t, true, false, nil)
}

func TestAgentApplyEmptyHelmArgumentsThenScopeFailureIsTerminal(t *testing.T) {
	testAgentApplyTerminalHelmResult(t, true, true, nil)
}

func testAgentApplyTerminalHelmResult(t *testing.T, toolFailed, invalidArgumentsFirst bool, terminal map[string]interface{}) {
	t.Helper()
	workspace := t.TempDir()
	t.Setenv("DOOPS_WORKSPACE_ROOT", workspace)
	const (
		doopsSessionID = "apply-final-turn-error"
		agentSessionID = "apply-final-turn-error-agent"
		turnID         = "turn-apply-final-turn-error"
	)
	secret := strings.Repeat("b", 64)
	previousSecret := agentserver.ProcessMutationAuthoritySecret
	agentserver.ProcessMutationAuthoritySecret = secret
	t.Cleanup(func() {
		agentserver.ProcessMutationAuthoritySecret = previousSecret
	})

	promptParamsReady := make(chan map[string]interface{}, 1)
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var request map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode rpc: %v", err)
				return
			}
			id := request["id"]
			switch request["method"] {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": id, "result": doagentAdmissionCapabilities(),
				})
			case "session/new":
				params, ok := request["params"].(map[string]interface{})
				if !ok {
					t.Fatalf("session/new params = %#v", request["params"])
				}
				if params["cwd"] != "/root/ws/"+doopsSessionID {
					t.Fatalf("apply session must use its bound workspace cwd, got %#v", params["cwd"])
				}
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]interface{}{"sessionId": agentSessionID},
				})
			case "session/setMode":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]interface{}{},
				})
			case "session/prompt":
				params, ok := request["params"].(map[string]interface{})
				if !ok {
					t.Errorf("prompt params = %#v", request["params"])
					return
				}
				promptParamsReady <- params
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]interface{}{
						"status": "accepted",
						"turnId": turnID,
					},
				})
			default:
				t.Errorf("unexpected rpc method: %v", request["method"])
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Fatal("SSE response does not support flushing")
			}
			flusher.Flush()
			promptParams := <-promptParamsReady
			authorityID, _ := promptParams["mutationAuthorizationId"].(string)
			issuedAt, _ := promptParams["mutationAuthorizationIssuedAt"].(float64)
			contextDigest, _ := promptParams["mutationContextDigest"].(string)
			_, authorityDigest, err := agentserver.SignMutationAuthorization(
				secret,
				agentSessionID,
				authorityID,
				int64(issuedAt),
				agentserver.DoagentAllowedTools(true, "", true, ""),
				contextDigest,
			)
			if err != nil {
				t.Errorf("sign mutation authority: %v", err)
				return
			}
			input := map[string]interface{}{
				"operation": "upgrade-install",
				"release":   "doops-agent",
				"chart":     "deploy/helm/doops-agent",
				"namespace": "kz-ops",
			}
			trace := attestedMutationTraceForSession(
				t,
				"mcp_doops_helm",
				input,
				doopsSessionID,
				authorityDigest,
			)
			toolStatus, turnStatus := "completed", "failed"
			stopReason, turnError := "error", "final model response failed after Helm completed"
			if toolFailed {
				toolStatus = "failed"
				failure := "helm_verification_failed"
				if invalidArgumentsFirst {
					failure = "helm_mutation_failed"
				}
				failedResult := map[string]interface{}{
					"isError": true,
					"content": []interface{}{map[string]interface{}{"type": "text", "text": failure}},
				}
				trace.ResultJSON, _ = json.Marshal(failedResult)
				trace.AttestedResultDigest, _ = agentserver.DigestRuntimeAttestationJSON(failedResult)
			}
			var rawOutput interface{}
			if err := json.Unmarshal(trace.ResultJSON, &rawOutput); err != nil {
				t.Fatalf("decode raw output: %v", err)
			}
			rawInput := map[string]interface{}{
				"toolName": trace.ToolName,
				"args":     input,
			}
			writeEvent := func(update map[string]interface{}) {
				data, err := json.Marshal(map[string]interface{}{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params":  map[string]interface{}{"update": update},
				})
				if err != nil {
					t.Fatalf("encode SSE event: %v", err)
				}
				fmt.Fprintf(w, "data: %s\n\n", data)
				flusher.Flush()
			}
			toolUpdate := map[string]interface{}{
				"sessionUpdate":            "tool_call_update",
				"turnId":                   turnID,
				"toolCallId":               trace.ToolCallID,
				"toolName":                 trace.ToolName,
				"status":                   toolStatus,
				"rawInput":                 rawInput,
				"rawOutput":                rawOutput,
				"attestationSchemaVersion": trace.AttestationSchema,
				"executionMode":            trace.ExecutionMode,
				"mutationAuthorized":       true,
				"mutationAuthorityDigest":  trace.MutationAuthorityDigest,
				"attestedTool":             trace.AttestedTool,
				"evidenceKind":             trace.EvidenceKind,
				"evidenceSubject":          trace.EvidenceSubject,
				"canonicalScope":           trace.CanonicalScope,
				"scopeDigest":              trace.ScopeDigest,
				"inputDigest":              trace.InputDigest,
				"resultDigest":             trace.AttestedResultDigest,
			}
			if invalidArgumentsFirst {
				rejected := agentserver.CallK8SMCPTool(t.Context(), agentserver.K8sMCPRequest{
					ID: 10, Params: json.RawMessage(`{"name":"helm","arguments":{}}`),
				}, doopsSessionID)
				if rejected.Error != nil {
					t.Errorf("Helm argument rejection must be attestable: %#v", rejected.Error)
					return
				}
				emptyInput := map[string]interface{}{}
				rejectedTrace := attestedMutationTraceForSession(t, "mcp_doops_helm", emptyInput, doopsSessionID, authorityDigest)
				rejectedUpdate := make(map[string]interface{}, len(toolUpdate))
				for key, value := range toolUpdate {
					rejectedUpdate[key] = value
				}
				rejectedUpdate["toolCallId"] = "invalid-arguments"
				rejectedUpdate["rawInput"] = map[string]interface{}{"toolName": trace.ToolName, "args": emptyInput}
				rejectedUpdate["inputDigest"] = rejectedTrace.InputDigest
				rejectedUpdate["rawOutput"] = rejected.Result
				rejectedUpdate["resultDigest"], err = agentserver.DigestRuntimeAttestationJSON(rejected.Result)
				if err != nil {
					t.Errorf("digest rejected Helm result: %v", err)
					return
				}
				writeEvent(rejectedUpdate)
			}
			writeEvent(map[string]interface{}{
				"sessionUpdate": "tool_call",
				"turnId":        turnID,
				"toolCallId":    trace.ToolCallID,
				"toolName":      trace.ToolName,
				"status":        "in_progress",
				"rawInput":      rawInput,
			})
			writeEvent(toolUpdate)
			turnUpdate := map[string]interface{}{
				"sessionUpdate": "turn_finished",
				"turnId":        turnID,
				"status":        turnStatus,
				"stopReason":    stopReason,
				"error":         turnError,
			}
			if terminal != nil {
				delete(turnUpdate, "error")
				for key, value := range terminal {
					turnUpdate[key] = value
				}
			}
			writeEvent(turnUpdate)
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	result := callToolResult(t, conn, "doops_agent_prompt", map[string]interface{}{
		"session_id":      doopsSessionID,
		"instruction":     "upgrade doops-agent and a second release, then verify both",
		"operation":       "apply",
		"response_format": "json",
	})
	if strings.Contains(fmt.Sprint(result), "synthetic-turn-json-secret") ||
		strings.Contains(fmt.Sprint(result), "synthetic-turn-yaml-secret") {
		t.Fatalf("turn error leaked credential-like text: %#v", result)
	}
	if result["error"] != nil {
		t.Fatalf("verified Helm mutation was returned as RPC error: %#v", result)
	}
	response, ok := result["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing successful tool result: %#v", result)
	}
	if toolFailed {
		if response["isError"] != true || !strings.Contains(fmt.Sprint(response), "doagent_apply_tool_failed") {
			t.Fatalf("known Helm failure must remain a failed terminal result: %#v", response)
		}
		if strings.Contains(fmt.Sprint(result), "execution_outcome_unknown") {
			t.Fatalf("known Helm failure quarantined the target: %#v", result)
		}
		structured, _ := response["structuredContent"].(map[string]interface{})
		if structured["verified"] != true || structured["outcome"] != "failed" {
			t.Fatalf("known failure lost the verified receipt: %#v", response)
		}
		followup := callToolResult(t, conn, "doops_shell", map[string]interface{}{
			"session_id": doopsSessionID, "command": "printf followup-ok",
		})
		if followup["error"] != nil {
			t.Fatalf("follow-up command failed after terminal tool failure: %#v", followup)
		}
		return
	}
	if terminal != nil && terminal["status"] != "completed" {
		if response["isError"] != true || !strings.Contains(fmt.Sprint(response), "doagent_apply_incomplete") {
			t.Fatalf("partially completed request was reported as successful: %#v", response)
		}
		structured, _ := response["structuredContent"].(map[string]interface{})
		if structured["verified"] != true || structured["outcome"] != "failed" {
			t.Fatalf("incomplete turn must keep verified receipts without claiming success: %#v", structured)
		}
		turn, _ := structured["turn"].(map[string]interface{})
		if turn["status"] != terminal["status"] || turn["stopReason"] != terminal["stopReason"] {
			t.Fatalf("incomplete turn lost its terminal reason: %#v", turn)
		}
		if terminal["failureClass"] != "" && turn["failureClass"] != terminal["failureClass"] {
			t.Fatalf("incomplete turn lost its failure class: %#v", turn)
		}
		mutations, _ := structured["mutations"].([]interface{})
		if len(mutations) != 1 {
			t.Fatalf("completed mutation missing: %#v", mutations)
		}
		mutation, _ := mutations[0].(map[string]interface{})
		receipt, _ := mutation["result"].(map[string]interface{})
		if mutation["verified"] != true || mutation["status"] != "completed" || receipt["isError"] != false {
			t.Fatalf("successful Helm mutation was rewritten as failed: %#v", mutation)
		}
		if strings.Contains(fmt.Sprint(result), "execution_outcome_unknown") {
			t.Fatalf("known incomplete turn was misclassified as an unknown mutation: %#v", result)
		}
		return
	}
	if response["isError"] == true {
		t.Fatalf("verified Helm mutation was returned as tool error: %#v", response)
	}
	content, _ := response["content"].([]interface{})
	if len(content) == 0 || !strings.Contains(fmt.Sprint(content[0]), "Operation complete") {
		if !strings.Contains(fmt.Sprint(response["structuredContent"]), "doops.verified-mutation") {
			t.Fatalf("unexpected successful tool content: %#v", response)
		}
	}
	structured, _ := response["structuredContent"].(map[string]interface{})
	if structured["kind"] != "doops.verified-mutation" || structured["verified"] != true {
		t.Fatalf("verified mutation structured result missing: %#v", response)
	}
}

func TestBuildDoagentSystemPromptOutputModes(t *testing.T) {
	base := "# Base\n\nKeep evidence factual."
	facts := "目标运行环境: linux"

	interactive := agentserver.BuildDoagentSystemPrompt(base, facts, "console-abc123", "")
	if !strings.Contains(interactive, "禁止在回答末尾附加原始 ```json 汇总块") {
		t.Fatalf("interactive prompt must suppress redundant trailing JSON blocks, got:\n%s", interactive)
	}
	if !strings.Contains(interactive, base) || !strings.Contains(interactive, facts) {
		t.Fatalf("interactive prompt lost base or target facts:\n%s", interactive)
	}

	jsonMode := agentserver.BuildDoagentSystemPrompt(base, facts, "console-abc123", "json")
	if strings.Contains(jsonMode, "禁止在回答末尾附加原始") {
		t.Fatalf("response_format=json must not suppress JSON output:\n%s", jsonMode)
	}

	inspectMode := agentserver.BuildDoagentSystemPrompt(base, facts, "skill-inspect-run_123-inspect-host", "")
	if strings.Contains(inspectMode, "禁止在回答末尾附加原始") {
		t.Fatalf("automated inspect session must not suppress JSON output:\n%s", inspectMode)
	}
}

func TestAgentPromptSelfInstallGuardIsOptInAtRuntime(t *testing.T) {
	runTurn := func(t *testing.T, guardEnv string) string {
		t.Helper()
		t.Setenv("DOOPS_AGENT_SELF_INSTALL_GUARD", guardEnv)

		prompted := make(chan struct{})
		receivedPrompt := make(chan string, 1)
		doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc":
				var req map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatalf("decode rpc: %v", err)
				}
				switch req["method"] {
				case "initialize":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": doagentAdmissionCapabilities(),
					})
				case "session/new":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{"sessionId": "doagent-self-install"},
					})
				case "session/setMode":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{},
					})
				case "session/prompt":
					params, _ := req["params"].(map[string]interface{})
					receivedPrompt <- fmt.Sprint(params["prompt"])
					close(prompted)
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"],
						"result": map[string]interface{}{"status": "accepted", "delivery": "sse", "turnId": "turn-self-install"},
					})
				default:
					t.Fatalf("unexpected rpc method: %v", req["method"])
				}
			case "/events":
				w.Header().Set("Content-Type", "text/event-stream")
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				<-prompted
				fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message","turnId":"turn-self-install","content":{"type":"text","text":"ok"}}}}`)
				fmt.Fprintln(w)
				fmt.Fprintln(w, `data: {"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_finished","turnId":"turn-self-install","status":"completed","stopReason":"end_turn"}}}`)
				fmt.Fprintln(w)
			default:
				http.NotFound(w, r)
			}
		}))
		defer doagent.Close()
		t.Setenv("DO_AGENT_URL", doagent.URL)

		gw := agentserver.NewGateway()
		ts := newGatewayAuthorizedAgentServer(t, gw)
		defer ts.Close()
		conn := dialAgentTestWS(t, ts.URL)
		defer conn.Close()
		initializeAgentTestWS(t, conn)

		rawArgs, _ := json.Marshal(map[string]interface{}{
			"session_id":  "self-install-guard-" + guardEnv,
			"instruction": "帮我在当前 doops agent 容器里直接安装一个 redis-server 并启动起来用",
		})
		if err := conn.WriteJSON(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      77,
			"method":  "tools/call",
			"params": map[string]interface{}{
				"name":      "doops_agent_prompt",
				"arguments": json.RawMessage(rawArgs),
			},
		}); err != nil {
			t.Fatalf("call prompt: %v", err)
		}
		for {
			var result map[string]interface{}
			if err := conn.ReadJSON(&result); err != nil {
				t.Fatalf("read prompt result: %v", err)
			}
			if _, ok := result["method"]; ok {
				continue
			}
			if result["error"] != nil {
				t.Fatalf("prompt returned unexpected error: %#v", result["error"])
			}
			break
		}
		return <-receivedPrompt
	}

	defaultPrompt := runTurn(t, "")
	if strings.Contains(defaultPrompt, "[DoOps 运行时强制限制") {
		t.Fatalf("default env must not inject hard self-install block reminder, got: %s", defaultPrompt)
	}

	optInPrompt := runTurn(t, "1")
	if !strings.Contains(optInPrompt, "[DoOps 运行时强制限制") {
		t.Fatalf("opt-in DOOPS_AGENT_SELF_INSTALL_GUARD=1 must inject self-install block reminder, got: %s", optInPrompt)
	}
}

func TestAgentSelfInstallConfirmationAndRequestDetection(t *testing.T) {
	confirmYes := []string{
		"确认仅用于临时测试，知晓定期升级会被清理，继续安装吧",
		"我明白会定期升级清理，就是测试用途，帮我装一下",
		"confirm temporary test only, proceed",
	}
	for _, msg := range confirmYes {
		if !agentserver.HasAgentSelfInstallTestConfirmation(msg) {
			t.Errorf("expected temp-test confirmation to match %q", msg)
		}
	}

	confirmNo := []string{
		"帮我在当前 doops agent 容器里直接安装一个 redis-server 并启动起来用",
		"不是测试，是正式业务要长期运行，直接装吧",
		"确认安装，用于生产环境长期使用",
		"继续装吧",
	}
	for _, msg := range confirmNo {
		if agentserver.HasAgentSelfInstallTestConfirmation(msg) {
			t.Errorf("expected temp-test confirmation NOT to match %q", msg)
		}
	}

	selfInstallYes := []string{
		"帮我在当前 doops agent 容器里直接安装一个 redis-server 并启动起来用",
		"在 agent 里用 apt-get install nginx",
		"请在这个容器内 pip install flask",
	}
	for _, msg := range selfInstallYes {
		if !agentserver.LooksLikeAgentSelfInstallRequest(msg) {
			t.Errorf("expected self-install request to match %q", msg)
		}
	}

	selfInstallNo := []string{
		"用 Helm 在 apps 命名空间部署一个 redis",
		"通过 ssh 登录 172.16.60.10 安装 nginx",
		"只读检查当前容器里有没有安装 redis-server",
		"在 Kubernetes 集群部署一个 Deployment",
	}
	for _, msg := range selfInstallNo {
		if agentserver.LooksLikeAgentSelfInstallRequest(msg) {
			t.Errorf("expected self-install request NOT to match %q", msg)
		}
	}
}

func TestResolveDoagentTargetContextNamespaceScopedK8s(t *testing.T) {
	k8sTrue := true
	k8sFalse := false

	// Namespace-scoped K8s agent: KubernetesAvailable=true, no registered CMDB cluster yet (hasUsableCluster() == false).
	ctxNamespaceK8s := context.WithValue(context.Background(), agentserver.ExecutionTargetManifestKey{}, agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 2,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "prod-east",
				Instance:            "app-node",
				Mode:                "kubernetes",
				KubernetesAvailable: &k8sTrue,
			},
			Resources: nil,
		},
		LastObservedAt: time.Now().UTC().Format(time.RFC3339),
	})
	facts, k8s, mode := agentserver.ResolveDoagentTargetContext(ctxNamespaceK8s)
	if !k8s {
		t.Fatalf("expected kubernetes=true for namespace-scoped K8s target with KubernetesAvailable=true, got false")
	}
	if mode != "kubernetes" || !strings.Contains(facts, "当前目标清单版本 2") || !strings.Contains(facts, "Kubernetes 可用集群：true") {
		t.Fatalf("unexpected target context (promptFacts must agree with kubernetes=true): mode=%q facts=%q", mode, facts)
	}

	// In-cluster Kubernetes agent whose connect-time probe transiently failed
	// (KubernetesAvailable=false, no conflicting cluster resource) must self-heal
	// from live currentTargetRuntime when the Kubernetes API is reachable.
	stubKubernetesProbe(t, true)
	ctxColdStartK8s := context.WithValue(context.Background(), agentserver.ExecutionTargetManifestKey{}, agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 2,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "prod-east",
				Instance:            "app-node",
				Mode:                "kubernetes",
				KubernetesAvailable: &k8sFalse,
			},
			Resources: nil,
		},
		LastObservedAt: time.Now().UTC().Format(time.RFC3339),
	})
	coldFacts, coldK8s, coldMode := agentserver.ResolveDoagentTargetContext(ctxColdStartK8s)
	if !coldK8s || coldMode != "kubernetes" || !strings.Contains(coldFacts, "Kubernetes 可用集群：true") {
		t.Fatalf("in-cluster cold-start K8s target should self-heal from live probe: k8s=%v mode=%q facts=%q", coldK8s, coldMode, coldFacts)
	}

	// Non-K8s target with explicit KubernetesAvailable=false stays false.
	ctxLinux := context.WithValue(context.Background(), agentserver.ExecutionTargetManifestKey{}, agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 2,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "prod-east",
				Instance:            "host-1",
				Mode:                "linux",
				KubernetesAvailable: &k8sFalse,
			},
		},
		LastObservedAt: time.Now().UTC().Format(time.RFC3339),
	})
	_, k8sLinux, modeLinux := agentserver.ResolveDoagentTargetContext(ctxLinux)
	if k8sLinux {
		t.Fatalf("expected kubernetes=false when Target.KubernetesAvailable=false")
	}
	if modeLinux != "linux" {
		t.Fatalf("expected mode=linux, got %q", modeLinux)
	}

	// Target with an explicit cluster resource in conflict state must disable K8s tools even if KubernetesAvailable=true.
	ctxClusterConflict := context.WithValue(context.Background(), agentserver.ExecutionTargetManifestKey{}, agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 2,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "ops",
				Instance:            "one",
				Mode:                "kubernetes",
				KubernetesAvailable: &k8sTrue,
			},
			Resources: []agentserver.TargetManifestResource{
				{Ref: "cluster/cluster-id", Kind: "cluster", State: "conflict"},
			},
		},
		LastObservedAt: time.Now().UTC().Format(time.RFC3339),
	})
	_, k8sConflict, _ := agentserver.ResolveDoagentTargetContext(ctxClusterConflict)
	if k8sConflict {
		t.Fatalf("expected kubernetes=false when manifest contains a conflicting cluster resource")
	}
}

func TestAgentPromptInputSecretRedaction(t *testing.T) {
	const (
		bearerCanary = "prompt-bearer-canary-value"
		apiKeyCanary = "prompt-apikey-canary-value"
		pemCanary    = "SYNTHETIC-PEM-BODY-CANARY-LINE"
	)
	secretInstruction := strings.Join([]string{
		"请帮我排查 401 错误，刚才执行了：",
		"token " + bearerCanary,
		"secret " + apiKeyCanary,
		"-----BEGIN PRIVATE KEY-----",
		pemCanary,
		"-----END PRIVATE KEY-----",
	}, "\n")
	normalInstruction := "查看命名空间 prod 下的 Pod 状态并执行 kubectl get pods -n prod -o wide"

	runPrompt := func(t *testing.T, sessionID, instruction string) string {
		t.Helper()
		prompted := make(chan struct{})
		received := make(chan string, 1)
		doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc":
				var req map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode rpc: %v", err)
					return
				}
				switch req["method"] {
				case "initialize":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": doagentAdmissionCapabilities(),
					})
				case "session/new":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{"sessionId": "da-" + sessionID},
					})
				case "session/setMode":
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{},
					})
				case "session/prompt":
					params, _ := req["params"].(map[string]interface{})
					prompt, _ := params["prompt"].(string)
					received <- prompt
					close(prompted)
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"jsonrpc": "2.0", "id": req["id"],
						"result": map[string]interface{}{"status": "accepted", "delivery": "sse", "turnId": "turn-" + sessionID},
					})
				default:
					t.Errorf("unexpected rpc method: %v", req["method"])
				}
			case "/events":
				w.Header().Set("Content-Type", "text/event-stream")
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				<-prompted
				fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message\",\"turnId\":\"turn-%s\",\"content\":{\"type\":\"text\",\"text\":\"ok\"}}}}\n\n", sessionID)
				fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"turn_finished\",\"turnId\":\"turn-%s\",\"status\":\"completed\",\"stopReason\":\"end_turn\"}}}\n\n", sessionID)
			default:
				http.NotFound(w, r)
			}
		}))
		defer doagent.Close()
		t.Setenv("DO_AGENT_URL", doagent.URL)

		gw := agentserver.NewGateway()
		ts := newGatewayAuthorizedAgentServer(t, gw)
		defer ts.Close()
		conn := dialAgentTestWS(t, ts.URL)
		defer conn.Close()
		initializeAgentTestWS(t, conn)

		_ = callToolResult(t, conn, "doops_agent_prompt", map[string]interface{}{
			"session_id":  sessionID,
			"instruction": instruction,
		})
		return <-received
	}

	// 1. Default mode redacts Bearer token, API key, and PEM private key before sending to doagent.
	t.Run("default-redacts-secrets", func(t *testing.T) {
		t.Setenv(agentserver.EnvPromptRedaction, "")
		t.Setenv(agentserver.EnvTerminalAIRedaction, "")
		got := runPrompt(t, "redact-default", secretInstruction)
		for _, canary := range []string{bearerCanary, apiKeyCanary, pemCanary} {
			if strings.Contains(got, canary) {
				t.Fatalf("canary %q reached doagent unredacted: %q", canary, got)
			}
		}
		if !strings.Contains(got, "[REDACTED PRIVATE KEY]") || !strings.Contains(got, "请帮我排查 401 错误") {
			t.Fatalf("unexpected redacted prompt: %q", got)
		}
	})

	// 2. DOOPS_PROMPT_REDACTION=off passes original prompt through unchanged.
	t.Run("env-off-passthrough", func(t *testing.T) {
		t.Setenv(agentserver.EnvPromptRedaction, "off")
		t.Setenv(agentserver.EnvTerminalAIRedaction, "")
		got := runPrompt(t, "redact-off", secretInstruction)
		if got != secretInstruction {
			t.Fatalf("expected unchanged prompt when DOOPS_PROMPT_REDACTION=off, got %q", got)
		}
	})

	// 3. DOOPS_PROMPT_REDACTION=redact overrides DOOPS_TERMINAL_AI_REDACTION=off.
	t.Run("prompt-env-overrides-terminal-env", func(t *testing.T) {
		t.Setenv(agentserver.EnvPromptRedaction, "redact")
		t.Setenv(agentserver.EnvTerminalAIRedaction, "off")
		got := runPrompt(t, "redact-override", secretInstruction)
		for _, canary := range []string{bearerCanary, apiKeyCanary, pemCanary} {
			if strings.Contains(got, canary) {
				t.Fatalf("DOOPS_PROMPT_REDACTION=redact did not override terminal off for %q: %q", canary, got)
			}
		}
	})

	// 4. Normal operational text is never altered in default redact mode.
	t.Run("normal-ops-text-untouched", func(t *testing.T) {
		t.Setenv(agentserver.EnvPromptRedaction, "")
		t.Setenv(agentserver.EnvTerminalAIRedaction, "")
		got := runPrompt(t, "redact-normal", normalInstruction)
		if got != normalInstruction {
			t.Fatalf("normal ops prompt altered: got %q want %q", got, normalInstruction)
		}
	})
}

func TestAgentPromptDeduplicatesTargetFactsAcrossReusedSessions(t *testing.T) {
	t.Setenv("DOOPS_WORKSPACE_ROOT", t.TempDir())

	type capturedTurn struct {
		systemPrompt string
		prompt       string
	}
	var (
		mu         sync.Mutex
		lastSystem string
		turns      []capturedTurn
		turnSeq    int
		prompted   chan string
	)

	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var req map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode rpc: %v", err)
				return
			}
			switch req["method"] {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": req["id"], "result": doagentAdmissionCapabilities(),
				})
			case "session/new":
				params, _ := req["params"].(map[string]interface{})
				mu.Lock()
				lastSystem, _ = params["systemPrompt"].(string)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{"sessionId": "da-facts-dedup"},
				})
			case "session/setMode":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": req["id"], "result": map[string]interface{}{},
				})
			case "session/prompt":
				params, _ := req["params"].(map[string]interface{})
				prompt, _ := params["prompt"].(string)
				mu.Lock()
				turnSeq++
				tid := fmt.Sprintf("turn-%d", turnSeq)
				turns = append(turns, capturedTurn{systemPrompt: lastSystem, prompt: prompt})
				ch := prompted
				mu.Unlock()
				ch <- tid
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0", "id": req["id"],
					"result": map[string]interface{}{"status": "accepted", "delivery": "sse", "turnId": tid},
				})
			default:
				t.Errorf("unexpected rpc method: %v", req["method"])
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			mu.Lock()
			ch := prompted
			mu.Unlock()
			tid := <-ch
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message\",\"turnId\":%q,\"content\":{\"type\":\"text\",\"text\":\"ok\"}}}}\n\n", tid)
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"turn_finished\",\"turnId\":%q,\"status\":\"completed\",\"stopReason\":\"end_turn\"}}}\n\n", tid)
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	k8sTrue := true
	nowStr := time.Now().UTC().Format(time.RFC3339)
	manifestV1 := agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 1,
			Target: agentserver.TargetManifestTarget{
				Cluster: "ops", Instance: "node-a", Mode: "kubernetes", KubernetesAvailable: &k8sTrue,
			},
			Counts:    map[string]int{"site": 1},
			Resources: []agentserver.TargetManifestResource{{Ref: "site/portal", Kind: "site", State: "verified"}},
		},
		LastObservedAt: nowStr,
	}
	manifestV2 := agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 2,
			Target: agentserver.TargetManifestTarget{
				Cluster: "ops", Instance: "node-a", Mode: "kubernetes", KubernetesAvailable: &k8sTrue,
			},
			Counts: map[string]int{"site": 2},
			Resources: []agentserver.TargetManifestResource{
				{Ref: "site/portal", Kind: "site", State: "verified"},
				{Ref: "site/orders", Kind: "site", State: "verified"},
			},
		},
		LastObservedAt: nowStr,
	}

	runTurn := func(m agentserver.ExecutionTargetManifest, instr string) {
		mu.Lock()
		prompted = make(chan string, 1)
		mu.Unlock()
		ctx := context.WithValue(context.Background(), agentserver.ExecutionTargetManifestKey{}, m)
		var resp interface{}
		gw.HandleAgentPromptWS(
			ctx,
			"req-1",
			"facts-dedup-session",
			instr,
			nil,
			"",
			"",
			agentserver.AgentPromptExecutionContext{NativeMode: "auto"},
			func(agentserver.NotificationEvent) {},
			func(v interface{}) { resp = v },
		)
		if resp == nil {
			t.Fatalf("expected response for %q", instr)
		}
	}

	// Turn 1: initial session injects facts in systemPrompt only; user turn stays clean.
	runTurn(manifestV1, "第一轮检查")
	// Turn 2: reused session with identical targetFacts must NOT prepend targetFacts again.
	runTurn(manifestV1, "第二轮追问")
	// Turn 3: reused session with updated targetFacts (Revision 2) MUST inject updated facts.
	runTurn(manifestV2, "第三轮核对新增站点")
	// Turn 4: reused session with unchanged Revision 2 must NOT repeat targetFacts again.
	runTurn(manifestV2, "第四轮最终确认")

	mu.Lock()
	defer mu.Unlock()
	if len(turns) != 4 {
		t.Fatalf("captured %d turns, want 4", len(turns))
	}
	if !strings.Contains(turns[0].systemPrompt, "当前目标清单版本 1") || turns[0].prompt != "第一轮检查" {
		t.Fatalf("turn 1 unexpected: system=%q prompt=%q", turns[0].systemPrompt, turns[0].prompt)
	}
	if turns[1].prompt != "第二轮追问" {
		t.Fatalf("turn 2 repeated unchanged targetFacts into user history: %q", turns[1].prompt)
	}
	if !strings.Contains(turns[2].prompt, "当前目标清单版本 2") || !strings.Contains(turns[2].prompt, "site/orders") || !strings.HasSuffix(turns[2].prompt, "第三轮核对新增站点") {
		t.Fatalf("turn 3 did not inject changed targetFacts: %q", turns[2].prompt)
	}
	if turns[3].prompt != "第四轮最终确认" {
		t.Fatalf("turn 4 repeated Revision 2 targetFacts into user history: %q", turns[3].prompt)
	}
}

func TestLoadDoagentSystemPromptEnvAndSkillsRootFallback(t *testing.T) {
	skillsDir := t.TempDir()
	skillsPrompt := filepath.Join(skillsDir, "system_prompt.md")
	if err := os.WriteFile(skillsPrompt, []byte("# skills root prompt"), 0600); err != nil {
		t.Fatal(err)
	}
	overrideDir := t.TempDir()
	overridePrompt := filepath.Join(overrideDir, "custom_prompt.md")
	if err := os.WriteFile(overridePrompt, []byte("# override prompt"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. DOOPS_SYSTEM_PROMPT_PATH takes highest precedence.
	t.Setenv(agentserver.EnvSystemPromptPath, overridePrompt)
	content, loaded, _ := agentserver.LoadDoagentSystemPrompt(skillsDir)
	if loaded != overridePrompt || content != "# override prompt" {
		t.Fatalf("env override: loaded=%q content=%q", loaded, content)
	}

	// 2. Without env override (and outside container without /app/skills/system_prompt.md),
	//    skillsRoot/system_prompt.md is loaded cleanly.
	t.Setenv(agentserver.EnvSystemPromptPath, "")
	if _, err := os.Stat("/app/skills/system_prompt.md"); os.IsNotExist(err) {
		content, loaded, _ = agentserver.LoadDoagentSystemPrompt(skillsDir)
		if loaded != skillsPrompt || content != "# skills root prompt" {
			t.Fatalf("skillsRoot fallback: loaded=%q content=%q", loaded, content)
		}
	}
}

func TestAssembleDoagentSystemPromptDynamicModesAndSkillCatalog(t *testing.T) {
	systemPromptBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "skill", "agent", "system_prompt.md"))
	if err != nil {
		t.Fatalf("read system_prompt.md: %v", err)
	}
	basePrompt := string(systemPromptBytes)

	skillsRoot := t.TempDir()
	for name, body := range map[string]string{
		"k8s":          "---\nname: k8s\ndescription: Kubernetes cluster diagnostics\n---\n",
		"doweb":        "---\nname: doweb\ndescription: Nginx and website operations\n---\n",
		"custom-audit": "---\nname: custom-audit\ndescription: Org custom audit plugin\n---\n",
		"distill":      "---\nname: distill\ndescription: Internal distill pipeline\n---\n",
	} {
		dir := filepath.Join(skillsRoot, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Read-only Linux ask: strips # 发布, hides k8s skill from dynamic catalog,
	//    includes custom-audit and doweb, and includes subagent guidance when Agent is offered.
	readOnlyLinux := agentserver.AssembleDoagentSystemPrompt(agentserver.DoagentPromptAssemblyOptions{
		BasePrompt:   basePrompt,
		TargetFacts:  "目标运行环境: linux",
		SessionID:    "console-linux-1",
		Apply:        false,
		Kubernetes:   false,
		AllowedTools: []string{"Read", "Bash", "Agent"},
		SkillsRoot:   skillsRoot,
	})
	if strings.Contains(readOnlyLinux, "# 发布") || strings.Contains(readOnlyLinux, "doops:section:apply") {
		t.Fatalf("read-only prompt must strip # 发布 section and markers")
	}
	if !strings.Contains(readOnlyLinux, "custom-audit") || !strings.Contains(readOnlyLinux, "doweb") {
		t.Fatalf("dynamic skill catalog missing expected skills:\n%s", readOnlyLinux)
	}
	if strings.Contains(readOnlyLinux, "- `k8s`：") || strings.Contains(readOnlyLinux, "- `distill`：") {
		t.Fatalf("linux dynamic skill catalog must omit k8s and internal distill:\n%s", readOnlyLinux)
	}
	if !strings.Contains(readOnlyLinux, "ops-explorer") || !strings.Contains(readOnlyLinux, "ops-verifier") {
		t.Fatalf("interactive prompt with Agent tool must include subagent role guidance")
	}

	// 2. Apply on Kubernetes: retains # 发布 (without markers) and includes k8s skill.
	applyK8s := agentserver.AssembleDoagentSystemPrompt(agentserver.DoagentPromptAssemblyOptions{
		BasePrompt:   basePrompt,
		TargetFacts:  "目标运行环境: kubernetes",
		SessionID:    "console-k8s-apply",
		Apply:        true,
		Kubernetes:   true,
		AllowedTools: []string{"Read", "Bash", "Agent", "mcp_doops_helm"},
		SkillsRoot:   skillsRoot,
	})
	if !strings.Contains(applyK8s, "# 发布") || strings.Contains(applyK8s, "doops:section:apply") {
		t.Fatalf("apply prompt must keep # 发布 section and strip HTML markers")
	}
	if !strings.Contains(applyK8s, "- `k8s`：") {
		t.Fatalf("kubernetes dynamic skill catalog must include k8s skill")
	}

	// 3. Structured inspection / json mode omits interactive subagent guidance.
	inspectPrompt := agentserver.AssembleDoagentSystemPrompt(agentserver.DoagentPromptAssemblyOptions{
		BasePrompt:     basePrompt,
		SessionID:      "skill-inspect-k8s",
		ResponseFormat: "json",
		AllowedTools:   []string{"Read", "Bash", "Agent"},
		SkillsRoot:     skillsRoot,
	})
	if strings.Contains(inspectPrompt, "只读子 Agent 协作规范") {
		t.Fatalf("structured inspection prompt must not include interactive subagent guidance")
	}
}

func TestValidatePromptCredentialAccess(t *testing.T) {
	cases := []struct {
		name      string
		operation string
		has       bool
		wantError bool
	}{
		{name: "no credentials", operation: "ask", has: false},
		{name: "generic ask denied", operation: "ask", has: true, wantError: true},
		{name: "implicit ask denied", operation: "", has: true, wantError: true},
		{name: "apply generic", operation: "apply", has: true},
		{name: "unsupported operation denied", operation: "inspect", has: true, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := agentserver.ValidatePromptCredentialAccess(tc.operation, tc.has)
			if tc.wantError && err == nil {
				t.Fatal("expected credential access to be denied")
			}
			if !tc.wantError && err != nil {
				t.Fatalf("unexpected denial: %v", err)
			}
		})
	}
}
