package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A request that names a Skill the registry does not know (or has disabled) is
// refused at request time: the run cannot execute anything, so accepting it would
// only produce a vacuous pass (SKILL_FIRST_INSPECTION_SPEC.md 2.5).
func TestMonitorRunRejectsUnknownSkill(t *testing.T) {
	f := monitorEngineFixture(t)
	f.httpTimeout = 60 * time.Second
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", t.TempDir())
	inventoryTestAgent(t, f, "local")

	unknownRaw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["no-such-skill"]}`, 400)
	if !strings.Contains(string(unknownRaw), "unknown_skill") || !strings.Contains(string(unknownRaw), "no-such-skill") {
		t.Fatalf("unknown skill response = %s, want unknown_skill naming no-such-skill", unknownRaw)
	}

	mixedRaw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["inspect-host","ghost-one","ghost-two"]}`, 400)
	mixed := string(mixedRaw)
	if !strings.Contains(mixed, "ghost-one") || !strings.Contains(mixed, "ghost-two") {
		t.Fatalf("mixed selection response = %s, want both unknown slugs listed", mixed)
	}
	if strings.Contains(mixed, "inspect-host") {
		t.Fatalf("mixed selection response = %s, want only the unknown slugs listed", mixed)
	}

	okRaw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["inspect-host"]}`, 200)
	var okResp struct {
		Run monitorRunRecord `json:"run"`
	}
	if err := json.Unmarshal(okRaw, &okResp); err != nil || okResp.Run.ID == "" {
		t.Fatalf("known skill run = %s", okRaw)
	}

	badSched := f.http(t, f.admin, "POST", "/v1/monitor/schedules",
		`{"action":"create","name":"未知 Skill 计划","scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["no-such-skill"]}`, 400)
	if !strings.Contains(string(badSched), "unknown_skill") || !strings.Contains(string(badSched), "no-such-skill") {
		t.Fatalf("unknown skill schedule = %s, want unknown_skill naming no-such-skill", badSched)
	}
	f.http(t, f.admin, "POST", "/v1/monitor/schedules",
		`{"action":"create","name":"有效 Skill 计划","scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["inspect-host"]}`, 200)
}

// A run over an online target with nothing executable must fail with a decidable
// reason, never fall through to the "全部 0 项巡检通过" default.
func TestMonitorRunWithoutExecutableItemsFails(t *testing.T) {
	f := monitorEngineFixture(t)
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", t.TempDir())
	inventoryTestAgent(t, f, "local")

	raw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}]}`, 200)
	var resp struct {
		Run monitorRunRecord `json:"run"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode empty run: %s", raw)
	}
	run := resp.Run
	if run.TotalTargets != 1 || run.OfflineTargets != 0 || run.TotalAssets != 0 {
		t.Fatalf("fixture expected one online target and zero assets, got %+v", run)
	}
	if run.Status != "failed" {
		t.Fatalf("empty run status = %q, want failed (summary %q)", run.Status, run.Summary)
	}
	if !strings.Contains(run.Summary, "未执行任何巡检项") {
		t.Fatalf("empty run summary = %q, want it to state 未执行任何巡检项", run.Summary)
	}
	if !strings.Contains(run.Summary, "请求未指定任何可执行的 Skill") {
		t.Fatalf("empty run summary = %q, want the decidable cause", run.Summary)
	}
	if strings.Contains(run.Summary, "全部 0 项巡检通过") {
		t.Fatalf("empty run summary = %q, still claims a green pass", run.Summary)
	}

	// The runner-level path keeps its own reason when a stored plan (for example a
	// schedule written before request-time validation) selects an unknown Skill.
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	direct, _, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		TriggerKind: "manual",
		Auth:        auth,
		ScopeMode:   "targets",
		Targets:     []monitorTargetRef{{Cluster: "dev", Instance: "local"}},
		Skills:      []string{"no-such-skill"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if direct.Status != "failed" || !strings.Contains(direct.Summary, "请求的 Skill no-such-skill 未解析到可执行包") {
		t.Fatalf("unresolved-skill run = %+v, want failed naming the unresolved Skill", direct)
	}
}

// skillTargetModeIncompatibility follows the console resolver contract exactly:
// an empty declaration is unrestricted, an unknown target mode cannot be proven
// incompatible (fail open), and only a reported mode outside the declared set is
// refused before execution.
func TestSkillTargetModeIncompatibility(t *testing.T) {
	k8sOnly := platformSkillRecord{Slug: "inspect-k8s-cluster", UIManifestJSON: `{"capabilities":{"target_modes":["kubernetes"]}}`}
	universal := platformSkillRecord{Slug: "inspect-host", UIManifestJSON: `{"capabilities":{"target_modes":["kubernetes","docker","linux"]}}`}
	undeclared := platformSkillRecord{Slug: "custom-legacy"}
	broken := platformSkillRecord{Slug: "custom-broken", UIManifestJSON: `{"capabilities":`}
	containerModes := platformSkillRecord{Slug: "inspect-container-runtime", UIManifestJSON: `{"capabilities":{"target_modes":["docker","linux"]}}`}

	linux := GatewayTarget{Mode: "linux"}
	kubernetes := GatewayTarget{Mode: "kubernetes"}
	unknown := GatewayTarget{Mode: ""}

	if got := skillTargetModeIncompatibility(k8sOnly, linux); got == "" {
		t.Fatal("k8s-only skill on a linux target must be incompatible")
	}
	if got := skillTargetModeIncompatibility(k8sOnly, kubernetes); got != "" {
		t.Fatalf("k8s-only skill on a kubernetes target must dispatch, got %q", got)
	}
	if got := skillTargetModeIncompatibility(k8sOnly, unknown); got != "" {
		t.Fatalf("unknown target mode cannot prove incompatibility, got %q", got)
	}
	if got := skillTargetModeIncompatibility(containerModes, kubernetes); got == "" {
		t.Fatal("container-runtime skill must not dispatch on a kubernetes target")
	}
	if got := skillTargetModeIncompatibility(universal, linux); got != "" {
		t.Fatalf("unrestricted-mode skill must dispatch everywhere, got %q", got)
	}
	if got := skillTargetModeIncompatibility(undeclared, linux); got != "" {
		t.Fatalf("skill without plugin.yaml declares no restriction, got %q", got)
	}
	if got := skillTargetModeIncompatibility(broken, linux); got != "" {
		t.Fatalf("invalid manifest projection declares no restriction, got %q", got)
	}
}

func setTestAgentMode(t *testing.T, f *executionLifecycleFixture, cluster, instance, mode string, kubernetesAvailable *bool) {
	t.Helper()
	agent := f.hub.getAgent(cluster, instance)
	if agent == nil {
		t.Fatalf("agent %s/%s is not online", cluster, instance)
	}
	agent.stateMu.Lock()
	agent.Mode = mode
	agent.KubernetesAvailable = kubernetesAvailable
	agent.stateMu.Unlock()
}

// A k8s-only Skill scheduled onto a linux target must never execute: the item is
// skipped with a decidable target_mode_mismatch reason, and a run whose items
// were all refused fails closed instead of reporting a pass built on zero checks.
func TestMonitorRunSkipsSkillOnIncompatibleTargetMode(t *testing.T) {
	f := monitorEngineFixture(t)
	f.httpTimeout = 60 * time.Second
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", t.TempDir())
	inventoryTestAgent(t, f, "local")
	avail := true
	setTestAgentMode(t, f, "dev", "local", "linux", &avail)

	raw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["inspect-k8s-cluster"]}`, 200)
	var resp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode run: %s", raw)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("expected exactly one item, got %+v", resp.Items)
	}
	item := resp.Items[0]
	if item.Status != "skipped" || item.Reason != "target_mode_mismatch" {
		t.Fatalf("incompatible item = %+v, want skipped target_mode_mismatch", item)
	}
	if item.Evidence["target_mode"] != "linux" {
		t.Fatalf("skipped item missing target_mode evidence: %+v", item.Evidence)
	}
	if len(item.Checks) != 1 || item.Checks[0].Status != "skipped" || !strings.Contains(item.Checks[0].Detail, "target_modes") {
		t.Fatalf("skipped item checks = %+v, want a skipped check naming target_modes", item.Checks)
	}
	if resp.Run.Status != "failed" {
		t.Fatalf("fully-skipped run status = %q, want failed (summary %q)", resp.Run.Status, resp.Run.Summary)
	}
	if !strings.Contains(resp.Run.Summary, "未执行任何巡检项") || !strings.Contains(resp.Run.Summary, "target_modes") {
		t.Fatalf("fully-skipped run summary = %q, want the decidable target_modes cause", resp.Run.Summary)
	}
	if resp.Run.PassedChecks != 0 || resp.Run.FailedChecks != 0 {
		t.Fatalf("skipped checks must not count as passed or failed evidence: %+v", resp.Run)
	}
}

// A mode-compatible target must still execute normally through the same skill,
// proving the gate refuses only the incompatible pair instead of the skill itself.
func TestMonitorRunExecutesSkillOnCompatibleTargetMode(t *testing.T) {
	f := monitorEngineFixture(t)
	f.httpTimeout = 60 * time.Second
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", t.TempDir())
	inventoryTestAgent(t, f, "local")
	avail := true
	setTestAgentMode(t, f, "dev", "local", "kubernetes", &avail)

	raw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"local"}],"skills":["inspect-k8s-cluster"]}`, 200)
	var resp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode run: %s", raw)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("expected exactly one item, got %+v", resp.Items)
	}
	item := resp.Items[0]
	if item.Status == "skipped" || item.Reason == "target_mode_mismatch" {
		t.Fatalf("compatible item must execute, got %+v", item)
	}
	if item.Evidence["synced"] != true {
		t.Fatalf("compatible item must sync and execute the skill package: %+v", item.Evidence)
	}
	if resp.Run.Status == "failed" && strings.Contains(resp.Run.Summary, "未执行任何巡检项") {
		t.Fatalf("executed run must not report the vacuous-execution failure: %+v", resp.Run)
	}
}

// A mixed-scope run skips only the incompatible pair: the linux target is
// refused before execution while the kubernetes target still runs the same
// skill, and the run must not collapse into the vacuous-execution failure.
func TestMonitorRunMixedTargetModesSkipsOnlyIncompatiblePair(t *testing.T) {
	f := monitorEngineFixture(t)
	f.httpTimeout = 60 * time.Second
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", t.TempDir())
	inventoryTestAgent(t, f, "node-linux")
	inventoryTestAgent(t, f, "node-k8s")
	avail := true
	setTestAgentMode(t, f, "dev", "node-linux", "linux", &avail)
	setTestAgentMode(t, f, "dev", "node-k8s", "kubernetes", &avail)

	raw := f.http(t, f.admin, "POST", "/v1/monitor/runs",
		`{"scope_mode":"targets","targets":[{"cluster":"dev","instance":"node-linux"},{"cluster":"dev","instance":"node-k8s"}],"skills":["inspect-k8s-cluster"]}`, 200)
	var resp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode run: %s", raw)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected one item per target, got %+v", resp.Items)
	}
	var linuxItem, k8sItem *monitorRunItemRecord
	for i := range resp.Items {
		switch resp.Items[i].Instance {
		case "node-linux":
			linuxItem = &resp.Items[i]
		case "node-k8s":
			k8sItem = &resp.Items[i]
		}
	}
	if linuxItem == nil || k8sItem == nil {
		t.Fatalf("items do not cover both targets: %+v", resp.Items)
	}
	if linuxItem.Status != "skipped" || linuxItem.Reason != "target_mode_mismatch" {
		t.Fatalf("linux item must be skipped with target_mode_mismatch, got %+v", linuxItem)
	}
	if k8sItem.Status == "skipped" || k8sItem.Reason == "target_mode_mismatch" {
		t.Fatalf("kubernetes item must execute, got %+v", k8sItem)
	}
	if k8sItem.Evidence["synced"] != true {
		t.Fatalf("kubernetes item must sync and execute the skill package: %+v", k8sItem.Evidence)
	}
	if resp.Run.Status == "failed" || strings.Contains(resp.Run.Summary, "未执行任何巡检项") {
		t.Fatalf("mixed run with executed evidence must not fail as vacuous: status=%q summary=%q", resp.Run.Status, resp.Run.Summary)
	}
}

func TestMonitorRunSuccessSummaryFilteredTargets(t *testing.T) {
	if got := monitorRunSuccessSummary(10, 1, 4); !strings.Contains(got, "覆盖 1/4 个目标") {
		t.Fatalf("filtered summary = %q, want 覆盖 1/4 个目标", got)
	}
	if got := monitorRunSuccessSummary(10, 4, 4); got != "全部 10 项巡检通过，覆盖 4 个目标" {
		t.Fatalf("full-coverage summary = %q, want 全部 10 项巡检通过，覆盖 4 个目标", got)
	}
	if got := monitorRunSuccessSummary(5, 0, 2); got != "全部 5 项巡检通过，覆盖 2 个目标" {
		t.Fatalf("zero-tracked fallback summary = %q, want 全部 5 项巡检通过，覆盖 2 个目标", got)
	}
}

func TestMonitorScheduleDeterministicIDValidationAndDuplicateConflict(t *testing.T) {
	f := monitorEngineFixture(t)

	// 1. Invalid schedule ID on create returns 400 invalid_schedule_id.
	for _, badID := range []string{"../escape", "bad:colon", "with space", strings.Repeat("a", 65)} {
		raw := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
			"action": "create",
			"id": "`+badID+`",
			"name": "Invalid ID Test",
			"scope_mode": "all_online",
			"skills": ["inspect-host"],
			"interval_seconds": 300
		}`, 400))
		if !strings.Contains(raw, "invalid_schedule_id") {
			t.Fatalf("bad id %q: expected invalid_schedule_id, got %s", badID, raw)
		}
	}

	// 2. Valid deterministic ID succeeds on first create and returns 409 on duplicate create.
	createBody := `{
		"action": "create",
		"id": "sched-gitops-fw-15m",
		"name": "GitOps Firewall Check",
		"scope_mode": "all_online",
		"skills": ["inspect-host"],
		"interval_seconds": 900
	}`
	createdRaw := f.http(t, f.admin, "POST", "/v1/monitor/schedules", createBody, 200)
	if !strings.Contains(string(createdRaw), `"id":"sched-gitops-fw-15m"`) {
		t.Fatalf("expected deterministic schedule ID in response, got %s", string(createdRaw))
	}
	dupRaw := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", createBody, 409))
	if !strings.Contains(dupRaw, "schedule_already_exists") {
		t.Fatalf("expected 409 schedule_already_exists on duplicate create, got %s", dupRaw)
	}
}
