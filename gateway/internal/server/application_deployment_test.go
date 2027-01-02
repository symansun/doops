package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func TestApplicationDeploymentPlan(t *testing.T) {
	const helm = `{"runtime":"helm","action":"deploy","namespace":"teaching","release":"courses","chart":"https://charts.example.test/courses.tgz","values":"https://charts.example.test/test.yaml","workload":"course-api","version":"registry.test/api:2.4.1","domain":"courses.example.test"}`
	const compose = `{"runtime":"compose","action":"rollback","namespace":"teaching","workload":"courses","version":"registry.test/courses:2.3.0","directory":"/srv/courses"}`
	args := func(p string) json.RawMessage {
		return json.RawMessage(`{"session_id":"deploy-test","operation":"apply","credential_refs":["chart-reader"],"application_plan":` + p + `}`)
	}
	for _, tc := range []struct{ plan, skill, summary, required string }{
		{helm, "k8s", "deployment=helm action=deploy namespace=teaching release=courses workload=course-api version=registry.test/api:2.4.1", "https://charts.example.test/test.yaml"},
		{`{"runtime":"helm","action":"rollback","namespace":"teaching","release":"courses","revision":"3"}`, "k8s", "deployment=helm action=rollback namespace=teaching release=courses revision=3", `"revision":"3"`},
		{compose, "vm-deploy", "deployment=compose action=rollback namespace=teaching workload=courses version=registry.test/courses:2.3.0", "/srv/courses"},
	} {
		raw, summary, err := prepareApplicationPlan(args(tc.plan))
		if err != nil {
			t.Fatal(err)
		}
		var prompt api.AgentPromptParams
		if json.Unmarshal(raw, &prompt) != nil || prompt.SessionID != "deploy-test" || prompt.Skill != tc.skill || agentPromptAction(raw) != ActionExec ||
			len(prompt.CredentialRefs) != 1 || prompt.CredentialRefs[0] != "chart-reader" || !strings.Contains(prompt.Instruction, tc.required) ||
			strings.Contains(prompt.Instruction, "courses.example.test") || strings.Contains(prompt.Instruction, "chart-reader") ||
			summary != "doops_agent_prompt operation=apply skill="+tc.skill+" "+tc.summary {
			t.Fatalf("invalid routed plan %s %s", raw, summary)
		}
		if (tc.skill == "k8s") != agentserver.SkillRequiresStructuredMutationMCP(prompt.Skill) {
			t.Fatal("incorrect evidence channel")
		}
	}
	for _, invalid := range []string{
		strings.Replace(helm, `"runtime"`, `"action":"rollback","runtime"`, 1),
		strings.Replace(helm, `"runtime"`, `"command":"unknown","runtime"`, 1),
		strings.Replace(helm, "https://", "oci://", 1),
		strings.Replace(helm, "https://", "https://user:pass@", 1),
		strings.Replace(helm, "courses.tgz", "courses.tgz?key=abc", 1),
		strings.Replace(helm, "2.4.1", "latest", 1),
		strings.Replace(helm, "course-api", "", 1),
		strings.Replace(helm, "deploy", "rollback", 1),
		strings.Replace(compose, "/srv/courses", "../unbound", 1),
		strings.Replace(compose, `"runtime"`, `"chart":"https://charts.test/a","runtime"`, 1),
	} {
		if _, _, err := prepareApplicationPlan(args(invalid)); err == nil {
			t.Errorf("accepted invalid plan %s", invalid)
		}
	}
	for _, replacement := range []string{`"operation":"ask"`, `"instruction":"extra","operation":"apply"`, `"skill":"other","operation":"apply"`} {
		if _, _, err := prepareApplicationPlan(json.RawMessage(strings.Replace(string(args(helm)), `"operation":"apply"`, replacement, 1))); err == nil {
			t.Errorf("accepted %s", replacement)
		}
	}
	ordinary := json.RawMessage(`{"session_id":"s","operation":"apply","instruction":"ordinary"}`)
	if raw, summary, err := prepareApplicationPlan(ordinary); err != nil || string(raw) != string(ordinary) || summary != "" {
		t.Fatal("ordinary ask changed")
	}
}
