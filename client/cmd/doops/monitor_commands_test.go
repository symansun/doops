package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMonitorRunsGetFailedOnlyExtractsChecks(t *testing.T) {
	artifact := `{"checks":[{"id":"app.http.1","name":"HTTP 探活 https://ok.campus.example.edu/","category":"availability","status":"pass","value":"HTTP 200"},{"id":"app.http.2","name":"HTTP 探活 https://legacy.example.edu/","category":"availability","status":"critical","value":"失败","detail":"HTTP Error 488: "}]}`
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/monitor/runs/run-123" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"run": map[string]any{"id": "run-123", "status": "critical"},
			"items": []map[string]any{
				{"cluster": "cluster-a", "instance": "admin", "skill": "inspect-app-web", "status": "critical", "artifact_json": artifact},
				{"cluster": "cluster-a", "instance": "node2", "skill": "inspect-host", "status": "ok", "artifact_json": `{"checks":[{"id":"host.cpu","status":"pass"}]}`},
			},
		})
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var out bytes.Buffer
	if err := runMonitorCommand([]string{"runs", "get", "--target", "cluster-a-node1", "--id", "run-123", "--failed-only"}, servers, nil, &out); err != nil {
		t.Fatalf("runs get failed: %v", err)
	}
	var got struct {
		Items        []any               `json:"items"`
		FailedChecks []cliExtractedCheck `json:"failed_checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(got.Items) != 1 || len(got.FailedChecks) != 1 || got.FailedChecks[0].CheckID != "app.http.2" || !strings.Contains(got.FailedChecks[0].Detail, "488") {
		t.Fatalf("unexpected failed-only projection: %+v", got)
	}
}

func TestMonitorRunsTriggerWithWaitPollsUntilTerminal(t *testing.T) {
	prevPoll := monitorRunPollInterval
	monitorRunPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { monitorRunPollInterval = prevPoll })

	var mu sync.Mutex
	polls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/monitor/runs":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if body["scope_mode"] != "targets" {
				t.Errorf("expected scope_mode=targets, got %v", body["scope_mode"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run":   map[string]any{"id": "run-recheck", "status": "running"},
				"items": []any{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/monitor/runs/run-recheck":
			polls++
			status := "running"
			if polls >= 2 {
				status = "ok"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run":   map[string]any{"id": "run-recheck", "status": status},
				"items": []map[string]any{{"cluster": "cluster-a", "instance": "admin", "status": status}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var out bytes.Buffer
	if err := runMonitorCommand([]string{
		"runs", "trigger", "--target", "cluster-a-node1",
		"--skill", "inspect-app-web", "--bound-target", "cluster-a/node-1",
		"--wait", "--wait-timeout", "2s",
	}, servers, nil, &out); err != nil {
		t.Fatalf("trigger --wait failed: %v", err)
	}
	if polls < 2 || !strings.Contains(out.String(), `"status": "ok"`) {
		t.Fatalf("expected polled terminal ok status, polls=%d out=%s", polls, out.String())
	}
}

func TestMonitorScheduleToggleAndDeleteAndRuleActions(t *testing.T) {
	schedules := []cliMonitorSchedule{{ID: "sch-1", Name: "Web 探活", ScopeMode: "all_online", Enabled: true, IntervalSeconds: 300}}
	postCount := 0
	var lastRuleReq map[string]any

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/monitor/schedules":
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"schedules": schedules})
				return
			}
			postCount++
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req["action"] {
			case "toggle":
				schedules[0].Enabled = req["enabled"].(bool)
				_ = json.NewEncoder(w).Encode(map[string]any{"schedule": schedules[0]})
			case "delete":
				schedules = nil
				_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true, "id": req["id"]})
			}
		case "/v1/assets/monitor":
			if r.Method == http.MethodPost {
				_ = json.NewDecoder(r.Body).Decode(&lastRuleReq)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"assets": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var out bytes.Buffer
	if err := runMonitorCommand([]string{"schedule", "toggle", "--target", "cluster-a-node1", "--id", "sch-1", "--enabled", "false", "--dry-run"}, servers, nil, &out); err != nil {
		t.Fatalf("schedule toggle dry-run failed: %v", err)
	}
	if postCount != 0 || !strings.Contains(out.String(), `"dry_run": true`) {
		t.Fatalf("unexpected dry-run result: postCount=%d out=%s", postCount, out.String())
	}

	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "toggle", "--target", "cluster-a-node1", "--id", "sch-1", "--enabled", "false"}, servers, nil, &out); err != nil {
		t.Fatalf("schedule toggle failed: %v", err)
	}
	if !strings.Contains(out.String(), `"enabled": false`) || !strings.Contains(out.String(), `"verified": true`) {
		t.Fatalf("unexpected toggle output: %s", out.String())
	}

	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "delete", "--target", "cluster-a-node1", "--id", "sch-1"}, servers, nil, &out); err != nil {
		t.Fatalf("schedule delete failed: %v", err)
	}
	if !strings.Contains(out.String(), `"deleted": true`) || !strings.Contains(out.String(), `"verified": true`) {
		t.Fatalf("unexpected delete output: %s", out.String())
	}

	out.Reset()
	if err := runMonitorCommand([]string{
		"rule", "delete", "--target", "cluster-a-node1", "--bound-target", "cluster-a/node-1",
		"--type", "machine", "--asset-id", "m-1", "--origin", "agent_host", "--metric", "cpu",
	}, servers, nil, &out); err != nil {
		t.Fatalf("rule delete failed: %v", err)
	}
	if lastRuleReq["action"] != "delete_rule" || lastRuleReq["metric"] != "cpu" || lastRuleReq["cluster"] != "cluster-a" {
		t.Fatalf("unexpected delete_rule payload: %+v", lastRuleReq)
	}
}
