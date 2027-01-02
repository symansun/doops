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
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentPromptTurnHubAttachReplayAfterSeqAndWatcherDisconnect(t *testing.T) {
	hub := agentserver.NewAgentPromptTurnHub()
	turnCtx, cancelTurn := context.WithCancel(context.Background())
	defer cancelTurn()

	turn := hub.Begin("sess-live-1", "turn-1", "exec-1", "检查集群健康", false, cancelTurn)
	s1 := turn.Publish(agentserver.NotificationEvent{Kind: "acp_update", Data: `{"sessionUpdate":"turn_started"}`})
	s2 := turn.Publish(agentserver.NotificationEvent{Kind: "acp_update", Data: `{"sessionUpdate":"tool_call","toolCallId":"tc-1"}`})
	if s1 != 1 || s2 != 2 {
		t.Fatalf("expected monotonic seq 1, 2; got %d, %d", s1, s2)
	}

	view := hub.Status("sess-live-1")
	if !view.Active || view.TurnID != "turn-1" || view.ExecutionID != "exec-1" || view.LatestSeq != 2 || !view.HasOutputEvents || view.BufferTruncated {
		t.Fatalf("unexpected live status view: %+v", view)
	}

	// Watcher 1 disconnects mid-turn: must NOT cancel the live turn.
	w1Ctx, w1Cancel := context.WithCancel(context.Background())
	var w1Mu sync.Mutex
	var w1Events []agentserver.NotificationEvent
	w1Attached := make(chan struct{}, 1)
	w1Done := make(chan struct{})
	go func() {
		defer close(w1Done)
		hub.Attach(w1Ctx, 101, "sess-live-1", "turn-1", 0, false, func(evt agentserver.NotificationEvent) {
			w1Mu.Lock()
			w1Events = append(w1Events, evt)
			count := len(w1Events)
			w1Mu.Unlock()
			if count >= 3 {
				select {
				case w1Attached <- struct{}{}:
				default:
				}
			}
		}, func(interface{}) {})
	}()

	select {
	case <-w1Attached:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watcher 1 replay")
	}
	w1Cancel()
	select {
	case <-w1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher 1 did not exit promptly after disconnect")
	}
	if turnCtx.Err() != nil {
		t.Fatal("watcher disconnect must NEVER cancel the live Agent turn")
	}

	// Watcher 2 reconnects with afterSeq=1 -> receives turn_attached + seq=2 + live seq=3 + rewritten terminal id=202.
	var w2Mu sync.Mutex
	var w2Events []agentserver.NotificationEvent
	var w2Terminal map[string]interface{}
	w2Ready := make(chan struct{}, 1)
	w2Done := make(chan struct{})
	go func() {
		defer close(w2Done)
		hub.Attach(context.Background(), 202, "sess-live-1", "turn-1", 1, false, func(evt agentserver.NotificationEvent) {
			w2Mu.Lock()
			w2Events = append(w2Events, evt)
			if evt.Seq == 2 {
				select {
				case w2Ready <- struct{}{}:
				default:
				}
			}
			w2Mu.Unlock()
		}, func(v interface{}) {
			raw, _ := json.Marshal(v)
			_ = json.Unmarshal(raw, &w2Terminal)
		})
	}()

	select {
	case <-w2Ready:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher 2 did not receive seq=2 replay")
	}

	s3 := turn.Publish(agentserver.NotificationEvent{Kind: "acp_update", Data: `{"sessionUpdate":"turn_finished"}`})
	if s3 != 3 {
		t.Fatalf("expected seq=3, got %d", s3)
	}
	turn.Finish(agentserver.BuildSuccessResponse(999, "巡检完成"))

	select {
	case <-w2Done:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher 2 did not receive terminal response")
	}

	w2Mu.Lock()
	defer w2Mu.Unlock()
	if len(w2Events) != 3 {
		t.Fatalf("expected [turn_attached, seq=2, seq=3], got %d events: %+v", len(w2Events), w2Events)
	}
	if w2Events[0].Kind != "turn_attached" || w2Events[1].Seq != 2 || w2Events[2].Seq != 3 {
		t.Fatalf("unexpected watcher 2 event sequence: %+v", w2Events)
	}
	if gotID, ok := w2Terminal["id"].(float64); !ok || int(gotID) != 202 {
		t.Fatalf("expected terminal response id rewritten to 202, got %+v", w2Terminal)
	}

	// Post-finish status is inactive, while recent cache still serves a late attach with afterSeq=2.
	if afterView := hub.Status("sess-live-1"); afterView.Active {
		t.Fatalf("finished turn must not appear active in status: %+v", afterView)
	}
	var lateEvents []agentserver.NotificationEvent
	var lateTerminal map[string]interface{}
	hub.Attach(context.Background(), 303, "sess-live-1", "turn-1", 2, false, func(evt agentserver.NotificationEvent) {
		lateEvents = append(lateEvents, evt)
	}, func(v interface{}) {
		raw, _ := json.Marshal(v)
		_ = json.Unmarshal(raw, &lateTerminal)
	})
	if len(lateEvents) != 2 || lateEvents[0].Kind != "turn_attached" || lateEvents[1].Seq != 3 {
		t.Fatalf("late attach should replay turn_attached + seq=3 from recent cache, got %+v", lateEvents)
	}
	if gotID, ok := lateTerminal["id"].(float64); !ok || int(gotID) != 303 {
		t.Fatalf("late attach terminal id mismatch: %+v", lateTerminal)
	}
}

func TestAgentPromptTurnHubRingBufferTruncationAndCancel(t *testing.T) {
	hub := agentserver.NewAgentPromptTurnHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	turn := hub.Begin("sess-ring", "turn-ring", "turn-ring", "大输出任务", false, cancel)
	total := agentserver.AgentTurnMaxBufferedEvents + 5
	for i := 1; i <= total; i++ {
		turn.Publish(agentserver.NotificationEvent{Kind: "acp_update", Data: fmt.Sprintf(`{"n":%d}`, i)})
	}
	view := hub.Status("sess-ring")
	if !view.BufferTruncated || view.LatestSeq != int64(total) {
		t.Fatalf("expected buffer_truncated=true and latest_seq=%d, got %+v", total, view)
	}

	// A recent after_seq reconnect after ring eviction still receives all newest events without loss.
	watcherDone := make(chan struct{})
	var gotSeqs []int64
	var gotTerm map[string]interface{}
	go func() {
		defer close(watcherDone)
		hub.Attach(context.Background(), 404, "sess-ring", "turn-ring", int64(total-2), false, func(evt agentserver.NotificationEvent) {
			if evt.Seq > 0 {
				gotSeqs = append(gotSeqs, evt.Seq)
			}
		}, func(v interface{}) {
			raw, _ := json.Marshal(v)
			_ = json.Unmarshal(raw, &gotTerm)
		})
	}()

	// Wrong turnID cancel must be rejected.
	if ok, _ := hub.Cancel("sess-ring", "wrong-turn"); ok {
		t.Fatal("cancel with mismatched turnID must fail")
	}
	ok, activeID := hub.Cancel("sess-ring", "turn-ring")
	if !ok || activeID != "turn-ring" {
		t.Fatalf("expected cancel to succeed for turn-ring, got ok=%t id=%q", ok, activeID)
	}
	if ctx.Err() == nil {
		t.Fatal("turn context should be canceled after hub.cancel")
	}
	turn.Finish(agentserver.BuildErrorResponse(1, -32007, "operation canceled"))

	select {
	case <-watcherDone:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not receive cancel terminal response")
	}
	if len(gotSeqs) != 2 || gotSeqs[0] != int64(total-1) || gotSeqs[1] != int64(total) {
		t.Fatalf("expected latest 2 seqs replayed from ring buffer, got %v", gotSeqs)
	}
	errObj, _ := gotTerm["error"].(map[string]interface{})
	if errObj == nil || int(errObj["code"].(float64)) != -32007 {
		t.Fatalf("expected -32007 cancel error delivered to watcher, got %+v", gotTerm)
	}

	// Non-existent turn attach returns clean JSON not_active response.
	var notActiveRaw map[string]interface{}
	hub.Attach(context.Background(), 505, "sess-missing", "missing-turn", 0, false, func(agentserver.NotificationEvent) {}, func(v interface{}) {
		raw, _ := json.Marshal(v)
		_ = json.Unmarshal(raw, &notActiveRaw)
	})
	resObj, _ := notActiveRaw["result"].(map[string]interface{})
	content, _ := resObj["content"].([]interface{})
	if len(content) == 0 {
		t.Fatalf("expected not_active success envelope, got %+v", notActiveRaw)
	}
	text := content[0].(map[string]interface{})["text"].(string)
	var body map[string]interface{}
	if err := json.Unmarshal([]byte(text), &body); err != nil || body["attached"] != false || body["not_active"] != true {
		t.Fatalf("expected attached=false not_active=true, got %q", text)
	}
}

func TestGatewayPassthroughRoutesPromptLiveTurnModesWithoutLocking(t *testing.T) {
	for _, mode := range []string{"status", "attach", "cancel"} {
		rawArgs, _ := json.Marshal(map[string]interface{}{"session_id": "console-1", "mode": mode})
		action := actionForTool("doops_agent_prompt", rawArgs)
		if action != ActionInfo {
			t.Fatalf("mode=%s must map to concurrent ActionInfo passthrough, got %q", mode, action)
		}
		if key := resourceKeyForTool(action, "doops_agent_prompt", rawArgs, "ops", "admin"); key != "" {
			t.Fatalf("mode=%s must not acquire workspace lock, got resourceKey=%q", mode, key)
		}
	}
}

func TestAgentMetadataAdvertisesLiveTurnSchemaAndWSHandlersEndToEnd(t *testing.T) {
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	previousSettingsFile := agentserver.DoagentSettingsFile
	agentserver.DoagentSettingsFile = settingsPath
	t.Cleanup(func() { agentserver.DoagentSettingsFile = previousSettingsFile })
	if err := os.WriteFile(settingsPath, []byte(`{
  "model": "openai/test-model",
  "provider": {
    "openai": {
      "options": {"apiKey": "synthetic-key", "baseURL": "https://api.example.test/v1", "kind": "openai"},
      "models": {"test-model": {"name": "test-model"}}
    }
  }
}`), 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	t.Setenv("DOOPS_WORKSPACE_ROOT", t.TempDir())
	var cancelCalled atomic.Int32
	prompted := make(chan struct{})
	sseRelease := make(chan struct{})
	var closePromptedOnce sync.Once
	var closeReleaseOnce sync.Once
	t.Cleanup(func() {
		closePromptedOnce.Do(func() { close(prompted) })
		closeReleaseOnce.Do(func() { close(sseRelease) })
	})
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc":
			var req map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode rpc: %v", err)
				return
			}
			method, _ := req["method"].(string)
			switch method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  doagentAdmissionCapabilities(),
				})
			case "session/new":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{"sessionId": "da-sess-1"},
				})
			case "session/setMode":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{},
				})
			case "session/prompt":
				closePromptedOnce.Do(func() { close(prompted) })
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result": map[string]interface{}{
						"status":   "accepted",
						"delivery": "sse",
						"turnId":   "da-turn-1",
					},
				})
			case "session/cancel":
				cancelCalled.Add(1)
				closeReleaseOnce.Do(func() { close(sseRelease) })
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"jsonrpc": "2.0",
					"id":      req["id"],
					"result":  map[string]interface{}{"canceled": true},
				})
			default:
				http.NotFound(w, r)
			}
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-prompted:
			case <-r.Context().Done():
				return
			}
			writeEvt := func(payload string) {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
				if flusher != nil {
					flusher.Flush()
				}
			}
			writeEvt(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_started","turnId":"da-turn-1","status":"inProgress"}}}`)
			writeEvt(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","turnId":"da-turn-1","toolCallId":"tc-live-1","title":"Bash","status":"in_progress","rawInput":{"command":"kubectl get nodes"}}}}`)
			select {
			case <-sseRelease:
				writeEvt(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_finished","turnId":"da-turn-1","status":"cancelled","stopReason":"cancelled"}}}`)
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer doagent.Close()
	defer func() {
		closePromptedOnce.Do(func() { close(prompted) })
		closeReleaseOnce.Do(func() { close(sseRelease) })
	}()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()

	// 1. Metadata advertises live_turn_schema.
	conn1 := dialAgentTestWS(t, ts.URL)
	defer conn1.Close()
	initializeAgentTestWS(t, conn1)
	metaRaw := callTool(t, conn1, "doops_agent_prompt", map[string]interface{}{
		"session_id": "e2e-live-meta",
		"mode":       "metadata",
	})
	var meta map[string]interface{}
	if err := json.Unmarshal([]byte(metaRaw), &meta); err != nil {
		t.Fatalf("unmarshal metadata: %v", err)
	}
	if meta["live_turn_schema"] != agentserver.DoagentLiveTurnSchema {
		t.Fatalf("expected live_turn_schema=%q, got %#v", agentserver.DoagentLiveTurnSchema, meta["live_turn_schema"])
	}

	// 2. Start a detached prompt via execution_id on conn1, then drop conn1 to simulate browser/gateway restart.
	execID := fmt.Sprintf("exec-live-e2e-%d", time.Now().UnixNano())
	if err := conn1.WriteJSON(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      50,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name":         "doops_agent_prompt",
			"execution_id": execID,
			"arguments": map[string]interface{}{
				"session_id":   "e2e-live",
				"instruction":  "检查节点状态",
				"event_format": "acp",
			},
		},
	}); err != nil {
		t.Fatalf("send detached prompt: %v", err)
	}

	// Wait until Agent live turn hub registers active turn with output events.
	deadline := time.Now().Add(3 * time.Second)
	for {
		view := gw.PromptTurnHub().Status("e2e-live")
		if view.Active && view.TurnID == execID && view.LatestSeq >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live turn did not become active in time: %+v", view)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Drop the originating WS connection (simulates Gateway restart / browser refresh).
	_ = conn1.Close()
	time.Sleep(50 * time.Millisecond)

	// 3. A brand new WS connection queries mode=status -> turn is still alive on Agent!
	conn2 := dialAgentTestWS(t, ts.URL)
	defer conn2.Close()
	initializeAgentTestWS(t, conn2)
	statusRaw := callTool(t, conn2, "doops_agent_prompt", map[string]interface{}{
		"session_id": "e2e-live",
		"mode":       "status",
	})
	var status map[string]interface{}
	if err := json.Unmarshal([]byte(statusRaw), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status["active"] != true || status["turn_id"] != execID || status["instruction"] != "检查节点状态" {
		t.Fatalf("unexpected status after originating WS drop: %+v", status)
	}

	// 4. Attach on conn3 with after_seq=1, verify seq=2 replay arrives, then cancel via mode=cancel on conn2 and verify conn3 receives -32007!
	conn3 := dialAgentTestWS(t, ts.URL)
	defer conn3.Close()
	initializeAgentTestWS(t, conn3)
	if err := conn3.WriteJSON(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      77,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name": "doops_agent_prompt",
			"arguments": map[string]interface{}{
				"session_id": "e2e-live",
				"mode":       "attach",
				"turn_id":    execID,
				"after_seq":  1,
			},
		},
	}); err != nil {
		t.Fatalf("send attach: %v", err)
	}

	attachReadDone := make(chan error, 1)
	var attachedSeqs []int64
	var gotTurnAttached bool
	var attachTerminalCode int
	go func() {
		for {
			var msg map[string]interface{}
			if err := conn3.ReadJSON(&msg); err != nil {
				attachReadDone <- err
				return
			}
			if msg["method"] == "notifications/message" {
				p, _ := msg["params"].(map[string]interface{})
				if p["kind"] == "turn_attached" {
					gotTurnAttached = true
				}
				if s, ok := p["seq"].(float64); ok && s > 0 {
					attachedSeqs = append(attachedSeqs, int64(s))
				}
				continue
			}
			if id, ok := msg["id"].(float64); ok && int(id) == 77 {
				if errObj, _ := msg["error"].(map[string]interface{}); errObj != nil {
					if code, ok := errObj["code"].(float64); ok {
						attachTerminalCode = int(code)
					}
				}
				attachReadDone <- nil
				return
			}
		}
	}()

	time.Sleep(80 * time.Millisecond)

	// 5. Cancel via mode=cancel on conn2 -> cancels doagent cleanly and delivers -32007 to conn3.
	cancelRaw := callTool(t, conn2, "doops_agent_prompt", map[string]interface{}{
		"session_id": "e2e-live",
		"mode":       "cancel",
		"turn_id":    execID,
	})
	var cancelResp map[string]interface{}
	if err := json.Unmarshal([]byte(cancelRaw), &cancelResp); err != nil {
		t.Fatalf("unmarshal cancel: %v", err)
	}
	if cancelResp["canceled"] != true || cancelResp["turn_id"] != execID {
		t.Fatalf("unexpected cancel response: %+v", cancelResp)
	}
	select {
	case err := <-attachReadDone:
		if err != nil {
			t.Fatalf("attach reader error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for attach watcher to receive cancel terminal response")
	}
	if cancelCalled.Load() == 0 {
		t.Fatal("expected doagent session/cancel to be invoked")
	}
	if !gotTurnAttached {
		t.Fatal("expected turn_attached notification on attach stream")
	}
	if len(attachedSeqs) == 0 || attachedSeqs[0] != 2 {
		t.Fatalf("expected attach with after_seq=1 to start at seq=2, got %v", attachedSeqs)
	}
	if attachTerminalCode != -32007 {
		t.Fatalf("expected attach watcher to receive -32007 after cancel, got %d", attachTerminalCode)
	}
}
