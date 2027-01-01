package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
)

func TestAskApplicationPlanCLI(t *testing.T) {
	const plan = `{"runtime":"helm","action":"deploy","release":"courses","namespace":"teaching","chart":"https://charts.example.test/courses-2.4.1.tgz"}`
	const rejected = `{"runtime":"helm","release":"courses","values":{"id":9007199254740993,"enabled":false}}`
	root := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := write("plan.json", plan+strings.Repeat(" ", 64000-len(plan)))
	var connections, calls atomic.Int32
	upgrader := websocket.Upgrader{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connections.Add(1)
		if r.URL.Path != "/v1/rpc" || r.URL.Query().Get("cluster") != "campus" || r.URL.Query().Get("instance") != "node" {
			t.Errorf("unexpected route %s", r.URL)
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		for {
			var req struct {
				ID     int
				Method string
				Params struct {
					Name      string
					Arguments map[string]json.RawMessage
				}
			}
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			if req.Method == "initialize" {
				_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
				continue
			}
			i := calls.Add(1)
			args := req.Params.Arguments
			if req.Method != "tools/call" || req.Params.Name != "doops_agent_prompt" || string(args["session_id"]) != `"reviewed"` {
				t.Errorf("wrong call method, tool or session: %v", req)
			}
			switch i {
			case 1, 2:
				wantPlan, wantFields := plan, 3
				if i == 2 {
					wantPlan, wantFields = rejected, 4
				}
				if string(args["operation"]) != `"apply"` || string(args["application_plan"]) != wantPlan || len(args) != wantFields {
					t.Errorf("changed plan or unexpected top-level fields: %s", args)
				}
				if i == 2 {
					if string(args["credential_refs"]) != `["chart","registry"]` {
						t.Errorf("credential references changed: %s", args)
					}
					_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32602, "message": "application_plan_invalid"}})
					continue
				}
			case 3:
				if len(args) != 3 || string(args["instruction"]) != `"normal chat"` || string(args["model"]) != `"test-model"` {
					t.Errorf("ordinary ask changed: %s", args)
				}
			default:
				t.Errorf("unexpected extra RPC %d", i)
			}
			_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": "synthetic result"}},
			}})
		}
	}))
	defer gateway.Close()
	t.Setenv("DOOPS_CONFIG", filepath.Join(root, "config.json"))
	if err := saveServers([]Server{{Name: "school", Gateway: gateway.URL, Cluster: "campus", Instance: "node"}}); err != nil {
		t.Fatal(err)
	}
	auth := &AuthStore{}
	auth.SetGateway(gateway.URL, "synthetic-login")
	if err := auth.Save(); err != nil {
		t.Fatal(err)
	}
	binary := buildDoopsCLIBinary(t)
	run := func(success bool, want string, flags ...string) {
		t.Helper()
		args := append([]string{"-session", "reviewed", "ask", "--target", "school"}, flags...)
		out, err := exec.Command(binary, args...).CombinedOutput()
		if (err == nil) != success || !strings.Contains(string(out), want) || strings.Contains(string(out), "private-canary") {
			t.Errorf("flags %q expected success=%v and %q, got %v: %s", flags, success, want, err, out)
		}
	}
	run(true, "application-plan FILE", "--help")
	run(false, "--apply", "--application-plan", file)
	for _, conflict := range [][]string{{"--msg", ""}, {"--model", "model"}, {"--repo-ref", "repo"}, {"--database-ref", "db"}, {"instruction"}, {"--application-plan", "other.json"}} {
		run(false, "application-plan", append([]string{"--apply", "--application-plan", file}, conflict...)...)
	}
	run(false, "application-plan", "--apply", "instruction", "--application-plan", file)
	run(false, "application-plan", "--apply", "--application-plan", filepath.Join(root, "missing"))
	for _, invalid := range []string{"", "[]", "null", "{}", plan + plan, `{"unclosed":"private-canary`, plan + strings.Repeat(" ", 64001-len(plan))} {
		run(false, "application-plan", "--apply", "--application-plan", write("bad.json", invalid))
	}
	if connections.Load() != 0 {
		t.Fatal("invalid inputs reached the gateway")
	}
	run(true, "synthetic result", "--apply", "--application-plan", file)
	run(false, "application_plan_invalid", "--apply", "--application-plan", write("reject.json", rejected), "--credential", "chart", "--credential", "registry")
	run(true, "synthetic result", "--msg", "normal chat", "--model", "test-model")
	if calls.Load() != 3 {
		t.Fatalf("unexpected RPC count: %d", calls.Load())
	}
}
