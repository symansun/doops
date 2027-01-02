package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentMetadataModeReturnsModelStatusWithoutPrompt(t *testing.T) {
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	previousSettingsFile := agentserver.DoagentSettingsFile
	agentserver.DoagentSettingsFile = settingsPath
	t.Cleanup(func() { agentserver.DoagentSettingsFile = previousSettingsFile })
	if err := os.WriteFile(settingsPath, []byte(`{
  "model": "minimax/MiniMax-M3",
  "provider": {
    "minimax": {
      "options": {"apiKey": "real-key", "baseURL": "https://api.minimaxi.com/anthropic", "kind": "anthropic"},
      "models": {"MiniMax-M3": {"name": "MiniMax-M3"}}
    }
  }
}`), 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc" {
			http.NotFound(w, r)
			return
		}
		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode rpc: %v", err)
		}
		if req["method"] != "initialize" {
			t.Fatalf("metadata mode should only initialize doagent, got method %v", req["method"])
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result": map[string]interface{}{
				"_meta": map[string]interface{}{"model": "unconfigured"},
			},
		})
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	got := callTool(t, conn, "doops_agent_prompt", map[string]interface{}{
		"session_id": "metadata-smoke",
		"mode":       "metadata",
	})
	var meta map[string]interface{}
	if err := json.Unmarshal([]byte(got), &meta); err != nil {
		t.Fatalf("metadata should be JSON, got %q: %v", got, err)
	}
	if meta["status"] != "connected" || meta["provider"] != "minimax" || meta["model"] != "minimax/MiniMax-M3" {
		t.Fatalf("metadata mismatch: %+v", meta)
	}
	if meta["history_schema"] != agentserver.DoagentHistorySchema {
		t.Fatalf("metadata must advertise history_schema=%q, got %#v", agentserver.DoagentHistorySchema, meta["history_schema"])
	}
	if meta["metadata"].(map[string]interface{})["model"] != meta["model"] {
		t.Fatal("ACP startup placeholder overrode the delivered model")
	}
}

func TestAgentMetadataAwaitingModelStillAdvertisesACP(t *testing.T) {
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	previousSettingsFile := agentserver.DoagentSettingsFile
	agentserver.DoagentSettingsFile = settingsPath
	t.Cleanup(func() { agentserver.DoagentSettingsFile = previousSettingsFile })
	if err := os.WriteFile(settingsPath, []byte(`{"mcp_servers":[],"permissions":{}}`), 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	t.Setenv("DO_AGENT_URL", "http://127.0.0.1:1")

	got, err := agentserver.NewGateway().HandleAgentMetadataWS(context.Background(), "awaiting-model")
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal([]byte(got), &meta); err != nil {
		t.Fatalf("metadata should be JSON, got %q: %v", got, err)
	}
	formats, _ := meta["event_formats"].([]interface{})
	if meta["status"] != "awaiting_model_provider" || meta["event_schema"] != "doops.sh/acp-events/v1" || meta["history_schema"] != agentserver.DoagentHistorySchema || len(formats) != 1 || formats[0] != "acp" {
		t.Fatalf("awaiting model must still advertise ACP and history schema: %+v", meta)
	}
	if meta["model"] != nil && meta["model"] != "" {
		t.Fatalf("awaiting model leaked a model: %+v", meta["model"])
	}
}

func TestAgentHistoryModeQueriesDoagentEvenWithoutSessionMapAndMapsNotFoundToEmpty(t *testing.T) {
	t.Setenv("DOOPS_WORKSPACE_ROOT", t.TempDir())
	var requestedSession string
	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode rpc: %v", err)
		}
		if req["method"] != "session/messages" {
			t.Fatalf("unexpected doagent method: %v", req["method"])
		}
		params, _ := req["params"].(map[string]interface{})
		requestedSession, _ = params["sessionId"].(string)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"error": map[string]interface{}{
				"code":    -32001,
				"message": "Session not found: " + requestedSession,
			},
		})
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	got := callTool(t, conn, "doops_agent_prompt", map[string]interface{}{
		"session_id": "empty-history",
		"mode":       "history",
	})
	if requestedSession != "empty-history" {
		t.Fatalf("history mode must query doagent directly even without sessionMap entry; got sessionId=%q", requestedSession)
	}
	var history map[string]interface{}
	if err := json.Unmarshal([]byte(got), &history); err != nil {
		t.Fatalf("history should be JSON, got %q: %v", got, err)
	}
	messages, ok := history["messages"].([]interface{})
	if !ok || history["source"] != "doagent" || history["history_schema"] != agentserver.DoagentHistorySchema || history["sessionId"] != "empty-history" || len(messages) != 0 {
		t.Fatalf("history mismatch: %+v", history)
	}
}

func TestConfiguredDoagentURLUsesEntrypointPort(t *testing.T) {
	t.Setenv("DO_AGENT_URL", "")
	t.Setenv("DO_AGENT_PORT", "7749")
	if got := agentserver.ConfiguredDoagentURL(); got != "http://127.0.0.1:7749" {
		t.Fatalf("configured doagent URL = %q", got)
	}

	t.Setenv("DO_AGENT_URL", "http://127.0.0.1:9010")
	if got := agentserver.ConfiguredDoagentURL(); got != "http://127.0.0.1:9010" {
		t.Fatalf("explicit doagent URL = %q", got)
	}
}

func TestMarshalDoagentHistorySanitizesNestedMessages(t *testing.T) {
	history, err := agentserver.MarshalDoagentHistory("history-session", []interface{}{
		map[string]interface{}{
			"role":  "assistant",
			"token": "opaque-history-canary",
			"content": []interface{}{
				map[string]interface{}{"text": "https://storage.example.test/object?signature=history-canary"},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	if strings.Contains(history, "history-canary") ||
		strings.Contains(history, "opaque-history-canary") ||
		!strings.Contains(history, "REDACTED") {
		t.Fatalf("history was not sanitized: %s", history)
	}
}

func TestAgentMetadataDiscoversUpstreamOpenAIModelsWithoutLeakingSecrets(t *testing.T) {
	const apiKeyCanary = "synthetic-discovery-key-9911"
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	previousSettingsFile := agentserver.DoagentSettingsFile
	agentserver.DoagentSettingsFile = settingsPath
	t.Cleanup(func() { agentserver.DoagentSettingsFile = previousSettingsFile })

	var seenAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		seenAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"object": "list",
			"data": []map[string]string{
				{"id": "deepseek-v4.1-flash"},
				{"id": "ollama/qwen4:35b-a3b"},
				{"id": "minimax-m3.1"},
			},
		})
	}))
	defer upstream.Close()

	if err := os.WriteFile(settingsPath, []byte(`{
  "model": "openai/ollama/qwen4:35b-a3b",
  "provider": {
    "openai": {
      "options": {"apiKey": "`+apiKeyCanary+`", "baseURL": "`+upstream.URL+`/v1", "kind": "openai"},
      "models": {"ollama/qwen4:35b-a3b": {"type": "text"}}
    }
  }
}`), 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	doagent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode rpc: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result": map[string]interface{}{
				"_meta": map[string]interface{}{"model": "openai/ollama/qwen4:35b-a3b"},
			},
		})
	}))
	defer doagent.Close()
	t.Setenv("DO_AGENT_URL", doagent.URL)

	got, err := agentserver.NewGateway().HandleAgentMetadataWS(context.Background(), "discover-models")
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if seenAuth != "Bearer "+apiKeyCanary {
		t.Fatalf("expected upstream bearer auth, got %q", seenAuth)
	}
	if strings.Contains(got, apiKeyCanary) {
		t.Fatalf("metadata leaked apiKey canary: %s", got)
	}
	var meta struct {
		Status string   `json:"status"`
		Model  string   `json:"model"`
		Models []string `json:"models"`
	}
	if err := json.Unmarshal([]byte(got), &meta); err != nil {
		t.Fatalf("unmarshal metadata: %v", err)
	}
	if meta.Status != "connected" || meta.Model != "openai/ollama/qwen4:35b-a3b" {
		t.Fatalf("unexpected status/model: %+v", meta)
	}
	want := []string{"openai/ollama/qwen4:35b-a3b", "openai/deepseek-v4.1-flash", "openai/minimax-m3.1"}
	if len(meta.Models) != len(want) {
		t.Fatalf("models = %v, want %v", meta.Models, want)
	}
	for i := range want {
		if meta.Models[i] != want[i] {
			t.Fatalf("models[%d] = %q, want %q (all=%v)", i, meta.Models[i], want[i], meta.Models)
		}
	}
}
