package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Only the stores used by the text model are available. No Agent or real model.
type planTestStore struct {
	GatewayRuntimeStore
	model  bool
	audit  AuditEvent
	finish AuditFinish
}

func (*planTestStore) VerifyUserToken(token string) (TokenAuth, error) {
	return TokenAuth{UserID: token}, nil
}
func (*planTestStore) TouchTokenUsage(string, string, time.Time) {}
func (*planTestStore) MaybeRenewPasswordLoginToken(TokenAuth, time.Duration, time.Duration, time.Time) error {
	return nil
}
func (*planTestStore) UserCanUseTarget(user, cluster, instance string) bool {
	return user == "planner" && cluster == "test" && instance == "local"
}
func (*planTestStore) ListAuditFiltered(AuditFilter) ([]AuditEvent, error) { return nil, nil }
func (*planTestStore) MatchSensitiveText(_, _, _, question, _ string) (string, bool) {
	return "rule", question == "blocked"
}
func (s *planTestStore) ResolveEffectiveModelProvider(string, string, string) (*ResolvedModelProvider, error) {
	if !s.model {
		return nil, nil
	}
	return &ResolvedModelProvider{}, nil
}
func (*planTestStore) ResolveCredentialPayload(string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"model":"example/test","provider":{"example":{"options":{"apiKey":"synthetic-model-key","baseURL":"https://model.test","kind":"openai"}}}}`), nil
}
func (s *planTestStore) StartAudit(event AuditEvent) (int64, error) {
	s.audit = event
	return 1, nil
}
func (s *planTestStore) FinishAudit(_ int64, finish AuditFinish) error {
	s.finish = finish
	return nil
}

func TestApplicationPlanGateway(t *testing.T) {
	t.Chdir(t.TempDir()) // The systemd Gateway has no Skill files in its working directory.
	store := &planTestStore{}
	h := &GatewayHub{lifecycleStore: store, runtimeStore: store}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/terminal/ai", h.HandleTerminalAI)
	old := terminalAIHTTPTransport
	t.Cleanup(func() { terminalAIHTTPTransport = old })
	intent := "用 Compose 部署项目 courses，镜像 registry.test/courses:2.4.1"
	modelResult := `{"runtime":"compose","action":"deploy","namespace":"courses","version":"registry.test/courses:2.4.1"}`
	calls := 0
	terminalAIHTTPTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct {
			Tools    json.RawMessage
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Tools != nil || len(body.Messages) != 2 || body.Messages[0].Role != "system" ||
			!strings.Contains(body.Messages[0].Content, "后续明确纠正优先") ||
			!strings.Contains(body.Messages[0].Content, "禁止自动发布网站") || strings.Contains(body.Messages[0].Content, "可执行命令") ||
			body.Messages[1].Content != intent {
			t.Fatal("expected only the app-deploy Skill and the supplied intent")
		}
		quoted, _ := json.Marshal(modelResult)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":` + string(quoted) + `}}]}`))}, nil
	})
	call := func(text string, want int) string {
		t.Helper()
		res := postTerminalAI(mux, "planner", terminalAIRequest{
			Action: applicationPlanAction, Cluster: "test", Instance: "local", SessionID: "app-deploy-test", Question: text,
		})
		if res.Code != want {
			t.Fatalf("status %d, want %d: %s", res.Code, want, res.Body.String())
		}
		return res.Body.String()
	}
	if res := postTerminalAI(mux, "ungranted", terminalAIRequest{
		Action: applicationPlanAction, Cluster: "test", Instance: "local", SessionID: "app-deploy-test", Question: intent,
	}); res.Code != 403 {
		t.Fatalf("ungranted target: %d", res.Code)
	}
	call(intent, 412)
	store.model = true
	call("blocked", 403)
	call("密码为synthetic", 400)
	call("发布 https://u:example@registry.test/x", 400)
	if calls != 0 {
		t.Fatal("blocked or unconfigured requests reached the model")
	}
	var result struct {
		OK       bool
		Plan     map[string]string
		Commands json.RawMessage
	}
	if err := json.Unmarshal([]byte(call(intent, 200)), &result); err != nil || !result.OK || result.Commands != nil ||
		len(result.Plan) != 4 || result.Plan["namespace"] != "courses" || result.Plan["version"] != "registry.test/courses:2.4.1" {
		t.Fatalf("unexpected plan: %v, %v", result, err)
	}
	if store.finish.Status != "success" || strings.Contains(store.audit.CommandSummary, "courses") || calls != 1 {
		t.Fatal("incorrect draft audit or model call count")
	}
	intent = "选课系统"
	modelResult = `{}`
	if body := call(intent, 200); !strings.Contains(body, `"plan":{}`) {
		t.Fatalf("expected a draft ready for clarification, got %s", body)
	}
	intent += "\n用 Helm 部署，release courses\n更正，release 改为 courses-v2"
	modelResult = `{"action":"deploy","runtime":"helm","release":"courses-v2"}`
	if body := call(intent, 200); !strings.Contains(body, `"release":"courses-v2"`) {
		t.Fatalf("expected corrected release, got %s", body)
	}
	modelResult = ""
	call(intent, 502)
	modelResult = `{"commands":["not a draft"]}`
	call(intent, 502)
	if store.finish.Status != "error" {
		t.Fatal("invalid model output must fail the audit")
	}
	original := applicationPlanSkill
	t.Cleanup(func() { applicationPlanSkill = original })
	applicationPlanSkill = ""
	call(intent, 503)
	if calls != 5 {
		t.Fatal("missing Skill must not invoke another planner")
	}
}

func TestApplicationPlanFacts(t *testing.T) {
	intent := "Helm 回滚 release courses，namespace teaching，修订号 3，镜像 registry.test/api:2"
	plan, ok := parseApplicationPlan(intent, `{"runtime":"helm","action":"rollback","release":"courses","namespace":"teaching","revision":"3"}`)
	if !ok || len(plan) != 5 || plan["revision"] != "3" {
		t.Fatal(plan)
	}
	chart := "https://registry.test/courses.tgz"
	if _, valid := parseApplicationPlan("Helm 发布 "+chart, `{"runtime":"helm","action":"deploy","chart":"https://registry.test/courses.tgz"}`); !valid {
		t.Fatal("missing explicit HTTPS chart")
	}
	if _, valid := parseApplicationPlan("Helm 发布 oci://registry.test/courses", `{"chart":"oci://registry.test/courses"}`); valid {
		t.Fatal("accepted unsupported chart source")
	}
	cred, valid := parseApplicationPlan("Helm 凭据资源名 repo-main,registry", `{"runtime":"helm","credentials":"repo-main,registry"}`)
	if !valid || cred["credentials"] != "repo-main,registry" {
		t.Fatal("explicit credential references were lost")
	}
	for _, bad := range []string{
		``, `null`, `[]`, `{"runtime":"compose"}`, `{"action":"deploy"}`, `{"runtime":"helm","apply":"true"}`,
		`{"workload":"api"}`, `{"target":"teaching"}`, `{"namespace":"default"}`, `{"revision":3}`,
		`{"credentials":"courses"}`, `{"version":"teaching"}`, `{"action":"unknown"}`,
		`{"release":"courses","release":"teaching"}`, `{"namespace":"teaching"} {}`,
	} {
		if _, ok := parseApplicationPlan(intent, bad); ok {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestApplicationPlanClarification(t *testing.T) {
	for _, question := range []string{"帮我部署选课", "把选课系统更新到 2.4.1"} {
		got, ok := parseApplicationPlan(question, `{"action":"deploy"}`)
		if !ok || len(got) != 1 || got["action"] != "deploy" {
			t.Fatalf("%s: %v", question, got)
		}
		for _, invented := range []string{`{"release":"选课"}`, `{"version":"2.4.1"}`, `{"workload":"2.4.1"}`, `{"domain":"2.4.1"}`, `{"runtime":"helm"}`} {
			if _, valid := parseApplicationPlan(question, invented); valid {
				t.Fatalf("%s: unsupported inference %s", question, invented)
			}
		}
	}
	for _, key := range []string{"release", "workload", "namespace"} {
		if _, ok := parseApplicationPlan("部署应用 courses", `{"`+key+`":"courses"}`); ok {
			t.Fatalf("inferred %s from the application name", key)
		}
	}
}
