package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformSkillsCRUDPermissionsSyncAndInspectionDriver(t *testing.T) {
	manifestTestACP(t)
	f := monitorEngineFixture(t)
	operator := f.user(t, "skill-op", ScopeGrant{Cluster: "dev", Instance: "local"})

	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)

	// 1. Built-in system skills are seeded automatically: platform admins see all 6
	//    (including platform_admin security skills), while non-admins see the 4
	//    target_member system skills.
	adminListRaw := f.http(t, f.admin, "GET", "/v1/skills", "", 200)
	var adminListResp struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	if err := json.Unmarshal(adminListRaw, &adminListResp); err != nil {
		t.Fatalf("decode admin skills list: %v", err)
	}
	if len(adminListResp.Skills) != 6 {
		t.Fatalf("expected 6 seeded builtin system skills for admin, got %d", len(adminListResp.Skills))
	}

	listRaw := f.http(t, operator, "GET", "/v1/skills", "", 200)
	var listResp struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	if err := json.Unmarshal(listRaw, &listResp); err != nil {
		t.Fatalf("decode skills list: %v", err)
	}
	if len(listResp.Skills) != 4 {
		t.Fatalf("expected 4 target_member builtin system skills for non-admin, got %d", len(listResp.Skills))
	}
	var foundVM bool
	for _, sk := range listResp.Skills {
		if sk.Slug == "inspect-host" && sk.Scope == "system" {
			foundVM = true
			if sk.CanEdit || sk.CanDelete {
				t.Fatalf("non-admin should not have edit/delete permission on system skill: %+v", sk)
			}
		}
	}
	if !foundVM {
		t.Fatalf("missing seeded inspect-host system skill")
	}

	// System Skill detail is package-driven: it exposes the derived entrypoint /
	// exec_mode and never a builtin_strategy / strategy_id side channel (D9).
	vmDetailRaw := f.http(t, operator, "GET", "/v1/skills/inspect-host", "", 200)
	if strings.Contains(string(vmDetailRaw), "driver_mode") || strings.Contains(string(vmDetailRaw), "strategy_id") {
		t.Fatalf("system skill detail still exposes dead strategy fields: %s", string(vmDetailRaw))
	}
	var vmDetail struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(vmDetailRaw, &vmDetail); err != nil {
		t.Fatalf("decode vm-host detail: %v", err)
	}
	if vmDetail.Skill.Entrypoint != "scripts/inspect.sh" || vmDetail.Skill.ExecMode != skillExecModeAuto {
		t.Fatalf("expected package-derived entrypoint/exec_mode, got %+v", vmDetail.Skill)
	}

	// 2. Non-admin cannot modify or toggle a system skill (403).
	f.http(t, operator, "POST", "/v1/skills", `{"action":"toggle","slug":"inspect-host","enabled":false}`, 403)
	f.http(t, operator, "POST", "/v1/skills", `{"action":"upsert","slug":"inspect-host","skill_md":"# hack"}`, 403)

	// 3. Non-admin CAN upload a custom skill (including attached script file) and edit/delete their own.
	customPayload := `{
		"action": "upsert",
		"slug": "custom-nginx-audit",
		"category": "inspection",
		"skill_md": "---\nname: Nginx 专项巡检\ndescription: 检查 Nginx 配置文件与 worker 进程\nentrypoint: scripts/check.sh\n---\n\n# Nginx Audit\n只读检查配置。",
		"files": [{"path": "scripts/check.sh", "content": "#!/bin/sh\necho ok\n"}]
	}`
	upRaw := f.http(t, operator, "POST", "/v1/skills", customPayload, 200)
	var upResp struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(upRaw, &upResp); err != nil {
		t.Fatalf("decode upsert: %v", err)
	}
	if upResp.Skill.Scope != "custom" || upResp.Skill.Name != "Nginx 专项巡检" || upResp.Skill.FileCount != 1 || upResp.Skill.Entrypoint != "scripts/check.sh" {
		t.Fatalf("unexpected custom skill saved: %+v", upResp.Skill)
	}

	// Path traversal attachment must be rejected.
	f.http(t, operator, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "bad-path-skill",
		"skill_md": "# test",
		"files": [{"path": "../escape.sh", "content": "nope"}]
	}`, 400)

	// Another operator cannot overwrite or delete skill-op's custom skill (403).
	otherOp := f.user(t, "other-op", ScopeGrant{Cluster: "dev", Instance: "local"})
	f.http(t, otherOp, "POST", "/v1/skills", `{"action":"delete","slug":"custom-nginx-audit"}`, 403)

	// Admin CAN edit a system skill and reset it back to builtin defaults.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"upsert","slug":"inspect-host","skill_md":"---\nname: 定制主机巡检\ndescription: 管理员定制\n---\n# Custom Host"}`, 200)
	detailRaw := f.http(t, f.admin, "GET", "/v1/skills/inspect-host", "", 200)
	if !strings.Contains(string(detailRaw), "定制主机巡检") {
		t.Fatalf("expected edited system skill name, got: %s", string(detailRaw))
	}
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"reset_system","slug":"inspect-host"}`, 200)
	resetRaw := f.http(t, f.admin, "GET", "/v1/skills/inspect-host", "", 200)
	if !strings.Contains(string(resetRaw), "主机资源与安全基线巡检 Skill") {
		t.Fatalf("expected reset system skill name, got: %s", string(resetRaw))
	}

	// 4. Register an online Agent and test doops_skill_sync + Skill-driven inspection!
	inventoryTestAgent(t, f, "local")

	// Mount custom skill explicitly to dev/local (custom skills default to target_mode=targets).
	bindRaw := f.http(t, operator, "PUT", "/v1/skills/custom-nginx-audit/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"local"}]}`, 200)
	if !strings.Contains(string(bindRaw), `"status":"ok"`) {
		t.Fatalf("expected ok skill bind result, got: %s", string(bindRaw))
	}

	// Sync custom skill to online Agent and assert files materialized safely under skillsRoot.
	syncRaw := f.http(t, operator, "POST", "/v1/skills", `{"action":"sync","slug":"custom-nginx-audit","targets":[{"cluster":"dev","instance":"local"}]}`, 200)
	if !strings.Contains(string(syncRaw), `"status":"ok"`) {
		t.Fatalf("expected ok skill sync result, got: %s", string(syncRaw))
	}
	gotMD, err := os.ReadFile(filepath.Join(skillsRoot, "custom-nginx-audit", "SKILL.md"))
	if err != nil || !strings.Contains(string(gotMD), "Nginx 专项巡检") {
		t.Fatalf("expected SKILL.md materialized on agent, err=%v content=%q", err, string(gotMD))
	}
	gotScript, err := os.ReadFile(filepath.Join(skillsRoot, "custom-nginx-audit", "scripts", "check.sh"))
	if err != nil || !strings.Contains(string(gotScript), "echo ok") {
		t.Fatalf("expected attached script materialized on agent, err=%v", err)
	}

	// 5. Skill-driven inspection dispatches purely by the package contract: both
	// the builtin script Skill and the custom script Skill run their entrypoint.
	// The synchronous POST includes real host sampling, analysis and persistence.
	f.httpTimeout = monitorRunPersistTimeout
	runRaw := f.http(t, operator, "POST", "/v1/monitor/runs", `{
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["inspect-host", "custom-nginx-audit"]
	}`, 200)
	var runResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(runRaw, &runResp); err != nil {
		t.Fatalf("decode skill-driven run: %v", err)
	}
	if runResp.Run.TotalAssets < 2 {
		t.Fatalf("expected both builtin vm skill and custom skill results, got %d items: %+v", len(runResp.Items), runResp.Items)
	}
	var sawVM, sawCustom bool
	for _, it := range runResp.Items {
		switch it.Strategy {
		case "skill:inspect-host":
			sawVM = true
			_, metrics := builtinSkillE2EMetrics(t, it.ArtifactJSON)
			if len(it.Checks) == 0 || len(metrics) == 0 {
				t.Fatalf("host inspection returned no samples: checks=%d metrics=%d", len(it.Checks), len(metrics))
			}
			if it.CollectorMethod != "agent_skill" || it.Evidence["entrypoint"] != "scripts/inspect.sh" || it.Evidence["synced"] != true {
				t.Fatalf("expected vm-host Agent dispatch, got method=%s evidence=%+v", it.CollectorMethod, it.Evidence)
			}
		case "skill:custom-nginx-audit":
			sawCustom = true
			if it.CollectorMethod != "agent_skill" || it.Evidence["entrypoint"] != "scripts/check.sh" || it.Evidence["synced"] != true {
				t.Fatalf("expected custom Skill Agent dispatch, got method=%s evidence=%+v", it.CollectorMethod, it.Evidence)
			}
		}
	}
	if !sawVM || !sawCustom {
		t.Fatalf("expected both sawVM=%v and sawCustom=%v in items: %+v", sawVM, sawCustom, runResp.Items)
	}

	// 6. System skill cannot be deleted (409); owner can delete custom skill (200).
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"delete","slug":"inspect-host"}`, 409)
	f.http(t, operator, "POST", "/v1/skills", `{"action":"delete","slug":"custom-nginx-audit"}`, 200)
}

func TestInspectionPromptCommandAndArbitraryArtifacts(t *testing.T) {
	// 1. Unit tests for extractInspectionArtifact with arbitrary schemas.
	pureJSON := extractInspectionArtifact(`{"host":"node-1","open_ports":[{"port":443,"proto":"tcp"}],"status":"ok"}`, "端口检查", "network")
	if pureJSON.Format != "json" || pureJSON.Status != "pass" || !strings.Contains(string(pureJSON.JSON), `"open_ports"`) {
		t.Fatalf("unexpected pureJSON parse: %+v", pureJSON)
	}

	mdAndJSON := extractInspectionArtifact("# 巡检结论\n\n发现 1 个异常端口。\n\n```json\n{\"status\":\"warning\",\"summary\":\"发现调试端口\",\"ports\":[{\"port\":8080,\"state\":\"LISTEN\"}]}\n```\n", "自定义检查", "ops")
	if mdAndJSON.Format != "markdown+json" || mdAndJSON.Status != "warning" || mdAndJSON.Summary != "发现调试端口" || !strings.Contains(string(mdAndJSON.JSON), `"port":8080`) {
		t.Fatalf("unexpected markdown+json parse: %+v", mdAndJSON)
	}

	// 2. End-to-end Gateway -> Agent direct command inspection & schedule persistence.
	f := monitorEngineFixture(t)
	operator := f.user(t, "cmd-op", ScopeGrant{Cluster: "dev", Instance: "local"})
	inventoryTestAgent(t, f, "local")

	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)

	// Run an arbitrary shell command producing Markdown + custom JSON payload.
	cmdBody := "printf '## 环境巡检摘要\\n\\n一切正常。\\n\\n```json\\n{\"status\":\"pass\",\"summary\":\"自定义命令采集成功\",\"custom_score\":98,\"rows\":[{\"item\":\"kernel\",\"ok\":true}]}\\n```\\n'"
	reqJSON, _ := json.Marshal(map[string]any{
		"targets": []map[string]string{{"cluster": "dev", "instance": "local"}},
		"prompt":  "检查主机环境与自定义结构化指标",
		"command": cmdBody,
	})
	runRaw := f.http(t, operator, "POST", "/v1/monitor/runs", string(reqJSON), 200)
	var runResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(runRaw, &runResp); err != nil {
		t.Fatalf("decode command run: %v", err)
	}
	if runResp.Run.Prompt != "检查主机环境与自定义结构化指标" || runResp.Run.Command == "" {
		t.Fatalf("expected prompt and command persisted on run, got %+v", runResp.Run)
	}
	if len(runResp.Items) != 1 {
		t.Fatalf("expected exactly 1 item (a command run must not fan out into Skill items), got %d: %+v", len(runResp.Items), runResp.Items)
	}
	it := runResp.Items[0]
	if it.CollectorMethod != "shell_command" || it.ArtifactFormat != "markdown+json" {
		t.Fatalf("expected shell_command markdown+json artifact, got method=%s format=%s raw=%q", it.CollectorMethod, it.ArtifactFormat, it.RawOutput)
	}
	if !strings.Contains(string(it.ArtifactJSON), `"custom_score":98`) || !strings.Contains(it.ArtifactMarkdown, "环境巡检摘要") {
		t.Fatalf("expected arbitrary JSON and Markdown preserved, got json=%s md=%q", string(it.ArtifactJSON), it.ArtifactMarkdown)
	}

	// Verify GET /v1/monitor/runs/<id> returns persisted prompt, command, and artifacts.
	detailRaw := f.http(t, operator, "GET", "/v1/monitor/runs/"+runResp.Run.ID, "", 200)
	var detailResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(detailRaw, &detailResp); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detailResp.Run.Prompt != "检查主机环境与自定义结构化指标" || len(detailResp.Items) != 1 || detailResp.Items[0].ArtifactFormat != "markdown+json" {
		t.Fatalf("persisted detail mismatch: run=%+v items=%+v", detailResp.Run, detailResp.Items)
	}

	// 3. Schedule with Prompt + Command persists cleanly and does not attach Skill items.
	schedRaw := f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "自定义命令与提示词巡检",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"prompt": "每日检查服务状态并输出 JSON",
		"command": "printf '{\"status\":\"ok\",\"service\":\"demo\"}'",
		"interval_seconds": 300
	}`, 200)
	var schedResp struct {
		Schedule monitorScheduleRecord `json:"schedule"`
	}
	if err := json.Unmarshal(schedRaw, &schedResp); err != nil {
		t.Fatalf("decode schedule: %v", err)
	}
	if schedResp.Schedule.Prompt != "每日检查服务状态并输出 JSON" || schedResp.Schedule.Command == "" || len(schedResp.Schedule.Skills) != 0 {
		t.Fatalf("unexpected schedule saved: %+v", schedResp.Schedule)
	}

	// Triggering that schedule executes the saved command and stores pure JSON artifact.
	sRunRaw := f.http(t, operator, "POST", "/v1/monitor/runs", `{"schedule_id":"`+schedResp.Schedule.ID+`"}`, 200)
	var sRunResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(sRunRaw, &sRunResp); err != nil {
		t.Fatalf("decode scheduled run: %v", err)
	}
	if len(sRunResp.Items) != 1 || sRunResp.Items[0].ArtifactFormat != "json" || !strings.Contains(string(sRunResp.Items[0].ArtifactJSON), `"service":"demo"`) {
		t.Fatalf("expected pure JSON artifact from scheduled command, got %+v", sRunResp.Items)
	}
}

func TestPlatformSkillsCrossUserIsolationAndScheduleBoundary(t *testing.T) {
	f := monitorEngineFixture(t)
	alice := f.user(t, "skill-alice", ScopeGrant{Cluster: "dev", Instance: "local"})
	bob := f.user(t, "skill-bob", ScopeGrant{Cluster: "dev", Instance: "local"})
	manifestTestACP(t)
	inventoryTestAgent(t, f, "local")

	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)

	// Alice uploads an enabled custom skill with an executable script.
	f.http(t, alice, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "alice-private-skill",
		"category": "inspection",
		"skill_md": "---\nname: Alice Private\ndescription: Private custom skill\nentrypoint: scripts/inspect.sh\n---\n# Alice",
		"files": [{"path": "scripts/inspect.sh", "content": "#!/bin/sh\necho '{\"status\":\"ok\",\"owner\":\"alice\"}'\n"}]
	}`, 200)

	// 1. Bob must not see, fetch, sync, or run Alice's enabled custom skill.
	bobList := string(f.http(t, bob, "GET", "/v1/skills", "", 200))
	if strings.Contains(bobList, "alice-private-skill") {
		t.Fatalf("bob list exposed alice's custom skill: %s", bobList)
	}
	f.http(t, bob, "GET", "/v1/skills/alice-private-skill", "", 404)
	f.http(t, bob, "POST", "/v1/skills", `{"action":"sync","slug":"alice-private-skill","targets":[{"cluster":"dev","instance":"local"}]}`, 400)
	bobRun := string(f.http(t, bob, "POST", "/v1/monitor/runs", `{"targets":[{"cluster":"dev","instance":"local"}],"skills":["alice-private-skill"]}`, 400))
	if !strings.Contains(bobRun, "unknown_skill") {
		t.Fatalf("bob running alice's skill = %s, want unknown_skill", bobRun)
	}

	// 2. Admin bulk sync and explicit sync must NOT deploy Alice's custom skill to Agents.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync","targets":[{"cluster":"dev","instance":"local"}]}`, 200)
	if _, err := os.Stat(filepath.Join(skillsRoot, "alice-private-skill")); !os.IsNotExist(err) {
		t.Fatalf("admin bulk sync materialized another user's custom skill onto Agent: err=%v", err)
	}
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync","slug":"alice-private-skill","targets":[{"cluster":"dev","instance":"local"}]}`, 400)
	if _, err := os.Stat(filepath.Join(skillsRoot, "alice-private-skill")); !os.IsNotExist(err) {
		t.Fatalf("admin explicit sync materialized another user's custom skill onto Agent: err=%v", err)
	}

	// 3. Schedule boundary for custom Skills (fail-closed):
	//    - Admin CANNOT bind another user's custom skill (Alice's).
	//    - Non-admin CANNOT create schedules (403 HTTP, and 400 custom_skill_schedule_forbidden at mutation layer).
	//    - Admin CAN bind their OWN custom skill ONLY when scope_mode="targets" AND every target is bound via SkillAllowedOnTarget.
	f.http(t, f.admin, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "admin-custom-skill",
		"category": "inspection",
		"skill_md": "---\nname: Admin Custom\ndescription: Custom skill\nentrypoint: scripts/inspect.sh\n---\n# Admin",
		"files": [{"path": "scripts/inspect.sh", "content": "#!/bin/sh\necho '{\"status\":\"ok\",\"owner\":\"admin\"}'\n"}]
	}`, 200)

	// 3a. Admin trying another user's custom Skill -> 400 rejected.
	schedAlice := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "reject-alice-custom",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["alice-private-skill"]
	}`, 400))
	if !strings.Contains(schedAlice, "unknown_skill") && !strings.Contains(schedAlice, "custom_skill_schedule_forbidden") {
		t.Fatalf("schedule with alice custom skill = %s", schedAlice)
	}

	// 3b. Non-admin trying their own custom Skill -> 403 at HTTP handler, and 400 custom_skill_schedule_forbidden at validator.
	f.http(t, alice, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "reject-non-admin-custom",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["alice-private-skill"]
	}`, 403)
	aliceAuth, err := f.store.VerifyUserToken(alice.Plaintext)
	if err != nil {
		t.Fatalf("authenticate alice: %v", err)
	}
	if status, code, _ := f.hub.validateScheduleCustomSkills(
		context.Background(),
		aliceAuth,
		[]string{"alice-private-skill"},
		"targets",
		[]monitorTargetRef{{Cluster: "dev", Instance: "local"}},
	); status != 400 || code != "custom_skill_schedule_forbidden" {
		t.Fatalf("non-admin validateScheduleCustomSkills = (%d, %q), want (400, custom_skill_schedule_forbidden)", status, code)
	}

	// 3c. Admin trying scope_mode="all_online" or "tags" with their own custom Skill -> 400 custom_skill_schedule_requires_targets.
	schedAllOnline := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "reject-admin-custom-all-online",
		"scope_mode": "all_online",
		"skills": ["admin-custom-skill"]
	}`, 400))
	if !strings.Contains(schedAllOnline, "custom_skill_schedule_requires_targets") {
		t.Fatalf("schedule with admin custom skill all_online = %s, want custom_skill_schedule_requires_targets", schedAllOnline)
	}
	schedTags := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "reject-admin-custom-tags",
		"scope_mode": "tags",
		"tags": ["gpu"],
		"skills": ["admin-custom-skill"]
	}`, 400))
	if !strings.Contains(schedTags, "custom_skill_schedule_requires_targets") {
		t.Fatalf("schedule with admin custom skill tags = %s, want custom_skill_schedule_requires_targets", schedTags)
	}

	// 3d. Admin trying unbound target with their own custom Skill -> 400 skill_target_not_bound.
	schedUnbound := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "reject-admin-custom-unbound",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["admin-custom-skill"]
	}`, 400))
	if !strings.Contains(schedUnbound, "skill_target_not_bound") {
		t.Fatalf("schedule with unbound admin custom skill = %s, want skill_target_not_bound", schedUnbound)
	}

	// 3e. Bind admin-custom-skill to dev/local -> admin creating & running scheduled inspection succeeds!
	f.http(t, f.admin, "PUT", "/v1/skills/admin-custom-skill/targets", `{
		"target_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}]
	}`, 200)
	schedOKRaw := f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "allow-admin-custom-bound",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["admin-custom-skill"],
		"interval_seconds": 300
	}`, 200)
	var schedOKResp struct {
		Schedule monitorScheduleRecord `json:"schedule"`
	}
	if err := json.Unmarshal(schedOKRaw, &schedOKResp); err != nil {
		t.Fatalf("decode admin custom schedule: %v", err)
	}
	if schedOKResp.Schedule.ID == "" || schedOKResp.Schedule.CreatedBy == "" {
		t.Fatalf("expected saved schedule with id and created_by, got %+v", schedOKResp.Schedule)
	}

	// Run via scheduled ExecuteMonitorRun with schedule creator -> succeeds and executes on dev/local.
	adminSchedRun, adminSchedItems, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		ScheduleID:        schedOKResp.Schedule.ID,
		ScheduleName:      schedOKResp.Schedule.Name,
		ScheduleCreatedBy: schedOKResp.Schedule.CreatedBy,
		TriggerKind:       "scheduled",
		TriggeredBy:       "system",
		ScopeMode:         "targets",
		Targets:           []monitorTargetRef{{Cluster: "dev", Instance: "local"}},
		Skills:            []string{"admin-custom-skill"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun admin custom scheduled: %v", err)
	}
	if adminSchedRun.Status != "success" || len(adminSchedItems) != 1 || adminSchedItems[0].CollectorMethod != "agent_skill" || adminSchedItems[0].Evidence["synced"] != true || adminSchedItems[0].DispatchMode != skillExecModeScript || !strings.Contains(string(adminSchedItems[0].ArtifactJSON), `"owner":"admin"`) {
		t.Fatalf("expected admin custom scheduled run to succeed on bound target, got status=%s items=%+v", adminSchedRun.Status, adminSchedItems)
	}

	// 4. Direct / unauthorized scheduled ExecuteMonitorRun invocations fail closed:
	// 4a. Direct TriggeredBy="system" with no ScheduleCreatedBy and another user's custom skill -> refused.
	runRec, items, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		TriggerKind: "scheduled",
		TriggeredBy: "system",
		ScopeMode:   "targets",
		Targets:     []monitorTargetRef{{Cluster: "dev", Instance: "local"}},
		Skills:      []string{"alice-private-skill"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun scheduled: %v", err)
	}
	if len(items) != 0 || runRec.Status != "failed" {
		t.Fatalf("scheduled run must not execute custom skill without admin owner, got status=%s items=%+v", runRec.Status, items)
	}
	if _, err := os.Stat(filepath.Join(skillsRoot, "alice-private-skill")); !os.IsNotExist(err) {
		t.Fatalf("scheduled run synced custom skill onto Agent: err=%v", err)
	}

	// 4b. Scheduled run with non-admin creator owning the custom skill -> refused fail-closed.
	nonAdminRun, nonAdminItems, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		ScheduleCreatedBy: aliceAuth.UserID,
		TriggerKind:       "scheduled",
		TriggeredBy:       "system",
		ScopeMode:         "targets",
		Targets:           []monitorTargetRef{{Cluster: "dev", Instance: "local"}},
		Skills:            []string{"alice-private-skill"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun non-admin creator: %v", err)
	}
	if len(nonAdminItems) != 0 || nonAdminRun.Status != "failed" {
		t.Fatalf("scheduled run with non-admin creator must fail closed, got status=%s items=%+v", nonAdminRun.Status, nonAdminItems)
	}

	// 4c. Scheduled run with admin creator but scope_mode="all_online" -> refused fail-closed.
	fleetCustomRun, fleetCustomItems, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		ScheduleCreatedBy: schedOKResp.Schedule.CreatedBy,
		TriggerKind:       "scheduled",
		TriggeredBy:       "system",
		ScopeMode:         "all_online",
		Skills:            []string{"admin-custom-skill"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun fleet custom: %v", err)
	}
	if len(fleetCustomItems) != 0 || fleetCustomRun.Status != "failed" {
		t.Fatalf("scheduled custom skill with all_online must fail closed, got status=%s items=%+v", fleetCustomRun.Status, fleetCustomItems)
	}

	// 4d. If the target is later unbound from admin-custom-skill, scheduled run rejects with skill_target_not_bound.
	f.http(t, f.admin, "PUT", "/v1/skills/admin-custom-skill/targets", `{
		"target_mode": "targets",
		"targets": []
	}`, 200)
	_, unboundItems, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		ScheduleID:        schedOKResp.Schedule.ID,
		ScheduleName:      schedOKResp.Schedule.Name,
		ScheduleCreatedBy: schedOKResp.Schedule.CreatedBy,
		TriggerKind:       "scheduled",
		TriggeredBy:       "system",
		ScopeMode:         "targets",
		Targets:           []monitorTargetRef{{Cluster: "dev", Instance: "local"}},
		Skills:            []string{"admin-custom-skill"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun unbound custom: %v", err)
	}
	if len(unboundItems) != 1 || unboundItems[0].Status != "error" || unboundItems[0].Reason != "skill_target_not_bound" {
		t.Fatalf("expected skill_target_not_bound after unbinding admin custom skill, got %+v", unboundItems)
	}
}

func TestSkillPathValidation(t *testing.T) {
	for _, bad := range []string{
		"scripts/a;id.sh",
		"scripts/$(id).sh",
		"scripts/`id`.sh",
		"scripts/a b.sh",
		"scripts/a'b.sh",
		"scripts/a|id.sh",
		"scripts/a\nid.sh",
		".env",
		"scripts/.hidden.sh",
		".git/config",
		"../escape.sh",
		"SKILL.md",
	} {
		if got, err := agentserver.ValidateSkillRelPath(bad); err == nil {
			t.Fatalf("validateSkillRelPath(%q) = %q, want error", bad, got)
		}
	}
	for _, good := range []string{
		"scripts/inspect.sh",
		"references/check_v1.md",
		"lib/helper-2.py",
	} {
		if got, err := agentserver.ValidateSkillRelPath(good); err != nil || got != good {
			t.Fatalf("validateSkillRelPath(%q) = (%q, %v), want (%q, nil)", good, got, err, good)
		}
	}

	f := monitorEngineFixture(t)
	op := f.user(t, "path-op", ScopeGrant{Cluster: "dev", Instance: "local"})
	f.http(t, op, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "inject-attempt",
		"skill_md": "---\nname: Bad\nentrypoint: scripts/a;id.sh\n---\n# Bad",
		"files": [{"path": "scripts/a;id.sh", "content": "#!/bin/sh\necho ok\n"}]
	}`, 400)

}
