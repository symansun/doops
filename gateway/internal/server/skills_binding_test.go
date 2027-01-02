package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func skillBindingTestAgent(t *testing.T, f *executionLifecycleFixture, cluster, instance, skillsRoot string) func() {
	t.Helper()
	gw := &agentserver.Gateway{
		Tasks:      make(map[string]*agentserver.BgTask),
		SessionMap: make(map[string]*agentserver.SessionEntry),
		SkillsRoot: skillsRoot,
	}
	conn := dialFakeGatewayAgent(t, f.server.URL, cluster, instance)
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.ServeGatewayWebSocketConnWithReady(conn, "skill-bind-"+cluster+"-"+instance, nil)
	}()
	closeAgent := func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("Agent %s/%s did not stop", cluster, instance)
		}
		requireEventually(t, 2*time.Second, func() bool {
			return f.hub.getAgent(cluster, instance) == nil
		})
	}
	t.Cleanup(closeAgent)
	requireEventually(t, 2*time.Second, func() bool {
		return f.hub.getAgent(cluster, instance) != nil
	})
	return closeAgent
}

func TestSkillAgentBindingLifecycleIsolationReconnectAndGuards(t *testing.T) {
	f := monitorEngineFixture(t)
	// Tenant operator only has access to Agent B (dev/agent-b), NOT Agent A (dev/agent-a).
	tenantOp := f.user(t, "tenant-op", ScopeGrant{Cluster: "dev", Instance: "agent-b"})

	rootA := t.TempDir()
	rootB := t.TempDir()
	closeA := skillBindingTestAgent(t, f, "dev", "agent-a", rootA)
	skillBindingTestAgent(t, f, "dev", "agent-b", rootB)

	// 1. Given admin uploads a custom skill, Then it defaults to target_mode=targets with empty allowlist.
	createRaw := f.http(t, f.admin, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "admin-only-ops",
		"category": "ops",
		"skill_md": "---\nname: Admin Only Ops\ndescription: Restricted admin skill\nentrypoint: scripts/inspect.sh\n---\n# Admin Ops\n",
		"files": [{"path": "scripts/inspect.sh", "content": "#!/bin/sh\necho '{\"status\":\"pass\",\"summary\":\"admin-ops-ok\"}'\n"}]
	}`, 200)
	var createResp struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(createRaw, &createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createResp.Skill.TargetMode != skillTargetModeTargets || len(createResp.Skill.TargetBindings) != 0 {
		t.Fatalf("custom skill default policy = mode:%q bindings:%+v, want targets/empty",
			createResp.Skill.TargetMode, createResp.Skill.TargetBindings)
	}

	// Built-in system skills still default to target_mode=all.
	sysDetailRaw := f.http(t, f.admin, "GET", "/v1/skills/inspect-host", "", 200)
	var sysDetail struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(sysDetailRaw, &sysDetail); err != nil {
		t.Fatalf("decode system skill detail: %v", err)
	}
	if sysDetail.Skill.TargetMode != skillTargetModeAll {
		t.Fatalf("system skill default target_mode = %q, want %q", sysDetail.Skill.TargetMode, skillTargetModeAll)
	}

	// When triggering sync-all or single-skill sync before binding, NEITHER Agent A nor Agent B receives it.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync"}`, 200)
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync","slug":"admin-only-ops","targets":[{"cluster":"dev","instance":"agent-a"},{"cluster":"dev","instance":"agent-b"}]}`, 200)
	if _, err := os.Stat(filepath.Join(rootA, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("unbound custom skill materialized on Agent A: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("unbound custom skill materialized on Agent B: err=%v", err)
	}

	// 2. Given admin binds admin-only-ops exclusively to Agent A,
	// When saving via PUT /v1/skills/<slug>/targets,
	// Then Agent A receives /root/.agent/skills/admin-only-ops immediately and Agent B stays clean.
	bindRaw := f.http(t, f.admin, "PUT", "/v1/skills/admin-only-ops/targets", `{
		"target_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "agent-a"}]
	}`, 200)
	var bindResp struct {
		Skill      platformSkillRecord     `json:"skill"`
		TargetMode string                  `json:"target_mode"`
		Targets    []monitorTargetRef      `json:"targets"`
		Results    []skillSyncTargetResult `json:"results"`
	}
	if err := json.Unmarshal(bindRaw, &bindResp); err != nil {
		t.Fatalf("decode bind response: %v", err)
	}
	if bindResp.TargetMode != skillTargetModeTargets || len(bindResp.Targets) != 1 || bindResp.Targets[0].Instance != "agent-a" {
		t.Fatalf("unexpected bind response: %+v", bindResp)
	}
	if len(bindResp.Results) != 1 || bindResp.Results[0].Action != "mount" || bindResp.Results[0].Status != "ok" {
		t.Fatalf("expected immediate mount result on Agent A, got %+v", bindResp.Results)
	}
	if _, err := os.Stat(filepath.Join(rootA, "admin-only-ops", "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md mounted on Agent A: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("Agent B must remain clean after binding only Agent A: err=%v", err)
	}

	// Subsequent sync-all and single sync still NEVER push admin-only-ops to unbound Agent B.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync"}`, 200)
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"sync","slug":"admin-only-ops"}`, 200)
	if _, err := os.Stat(filepath.Join(rootB, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("sync leaked admin-only-ops onto unbound Agent B: err=%v", err)
	}

	// Verify audit trail recorded the policy mutation.
	auditCount, err := f.store.Collection("audit_events").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.action", Value: "skill:set_targets"},
		{Key: "status", Value: "success"},
	})
	if err != nil || auditCount < 1 {
		t.Fatalf("expected skill:set_targets audit event, count=%d err=%v", auditCount, err)
	}

	// 3. Given Agent A restarts (disconnects and loses local skills dir) and reconnects,
	// Then Gateway automatically restores admin-only-ops onto Agent A while Agent B stays clean.
	closeA()
	if err := os.RemoveAll(filepath.Join(rootA, "admin-only-ops")); err != nil {
		t.Fatalf("simulate pod restart wipe: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootA, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("expected wiped dir before reconnect")
	}
	skillBindingTestAgent(t, f, "dev", "agent-a", rootA)
	requireEventually(t, 3*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(rootA, "admin-only-ops", "SKILL.md"))
		return err == nil
	})
	if _, err := os.Stat(filepath.Join(rootB, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("Agent B must remain clean after Agent A reconnect restore: err=%v", err)
	}

	// 4. Given admin unbinds Agent A (empty allowlist),
	// When saving via action=set_targets,
	// Then Gateway immediately sends remove=true to unmount Agent A, and subsequent runs fail with skill_target_not_bound.
	unbindRaw := f.http(t, f.admin, "POST", "/v1/skills", `{
		"action": "set_targets",
		"slug": "admin-only-ops",
		"target_mode": "targets",
		"targets": []
	}`, 200)
	var unbindResp struct {
		Results []skillSyncTargetResult `json:"results"`
	}
	if err := json.Unmarshal(unbindRaw, &unbindResp); err != nil {
		t.Fatalf("decode unbind response: %v", err)
	}
	if len(unbindResp.Results) != 1 || unbindResp.Results[0].Action != "unmount" || unbindResp.Results[0].Status != "ok" {
		t.Fatalf("expected immediate unmount result on Agent A, got %+v", unbindResp.Results)
	}
	if _, err := os.Stat(filepath.Join(rootA, "admin-only-ops")); !os.IsNotExist(err) {
		t.Fatalf("expected admin-only-ops unmounted from Agent A, err=%v", err)
	}

	// POST /v1/skills action=run on unbound Agent A fails with skill_target_not_bound.
	runSkillErr := string(f.http(t, f.admin, "POST", "/v1/skills", `{
		"action": "run",
		"slug": "admin-only-ops",
		"targets": [{"cluster": "dev", "instance": "agent-a"}]
	}`, 400))
	if !strings.Contains(runSkillErr, "skill_target_not_bound") {
		t.Fatalf("expected skill_target_not_bound on POST /v1/skills action=run, got: %s", runSkillErr)
	}

	// POST /v1/monitor/runs on unbound Agent A fails with skill_target_not_bound.
	runMonitorErr := string(f.http(t, f.admin, "POST", "/v1/monitor/runs", `{
		"targets": [{"cluster": "dev", "instance": "agent-a"}],
		"skills": ["admin-only-ops"]
	}`, 400))
	if !strings.Contains(runMonitorErr, "skill_target_not_bound") {
		t.Fatalf("expected skill_target_not_bound on POST /v1/monitor/runs, got: %s", runMonitorErr)
	}

	// Scheduled inspection guard: create schedule for system skill inspect-host on Agent A,
	// then restrict inspect-host to Agent B only -> schedule dispatch on Agent A fails with skill_target_not_bound!
	schedRaw := f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "agent-a-vm-check",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "agent-a"}],
		"skills": ["inspect-host"],
		"interval_seconds": 300
	}`, 200)
	var schedResp struct {
		Schedule monitorScheduleRecord `json:"schedule"`
	}
	if err := json.Unmarshal(schedRaw, &schedResp); err != nil {
		t.Fatalf("decode schedule: %v", err)
	}
	// Restrict inspect-host to Agent B only (unmounting from Agent A).
	f.http(t, f.admin, "PUT", "/v1/skills/inspect-host/targets", `{
		"target_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "agent-b"}]
	}`, 200)
	if _, err := os.Stat(filepath.Join(rootA, "inspect-host")); !os.IsNotExist(err) {
		t.Fatalf("expected inspect-host unmounted from Agent A, err=%v", err)
	}
	// Creating a new schedule targeting unbound Agent A must be rejected with skill_target_not_bound.
	newSchedErr := string(f.http(t, f.admin, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "unbound-sched",
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "agent-a"}],
		"skills": ["inspect-host"],
		"interval_seconds": 300
	}`, 400))
	if !strings.Contains(newSchedErr, "skill_target_not_bound") {
		t.Fatalf("expected skill_target_not_bound creating schedule for unbound target, got: %s", newSchedErr)
	}
	// Dispatching the pre-existing schedule through ExecuteMonitorRun must reject Agent A with skill_target_not_bound.
	_, schedItems, err := f.hub.ExecuteMonitorRun(context.Background(), monitorRunPlan{
		ScheduleID:  schedResp.Schedule.ID,
		TriggerKind: "scheduled",
		TriggeredBy: "system",
		ScopeMode:   "targets",
		Targets:     []monitorTargetRef{{Cluster: "dev", Instance: "agent-a"}},
		Skills:      []string{"inspect-host"},
	})
	if err != nil {
		t.Fatalf("ExecuteMonitorRun scheduled: %v", err)
	}
	if len(schedItems) != 1 || schedItems[0].Status != "error" || schedItems[0].Reason != "skill_target_not_bound" {
		t.Fatalf("expected scheduled run item error=skill_target_not_bound, got %+v", schedItems)
	}
	if _, err := os.Stat(filepath.Join(rootA, "inspect-host")); !os.IsNotExist(err) {
		t.Fatalf("scheduled dispatch synced unbound skill to Agent A, err=%v", err)
	}

	// 5. Multi-tenant permission boundaries for non-admin user (only authorized on Agent B):
	// Cannot view or modify admin's custom skill bindings (403).
	f.http(t, tenantOp, "GET", "/v1/skills/admin-only-ops/targets", "", 403)
	f.http(t, tenantOp, "PUT", "/v1/skills/admin-only-ops/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-b"}]}`, 403)
	f.http(t, tenantOp, "POST", "/v1/skills", `{"action":"set_targets","slug":"admin-only-ops","target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-b"}]}`, 403)
	// Cannot modify system skill bindings (403).
	f.http(t, tenantOp, "PUT", "/v1/skills/inspect-host/targets", `{"target_mode":"all","targets":[]}`, 403)

	// Tenant creates their own custom skill.
	f.http(t, tenantOp, "POST", "/v1/skills", `{
		"action": "upsert",
		"slug": "tenant-b-skill",
		"category": "inspection",
		"skill_md": "---\nname: Tenant B Skill\ndescription: Tenant skill\n---\n# Tenant B\n"
	}`, 200)
	// Cannot escalate own custom skill to target_mode=all (403).
	f.http(t, tenantOp, "PUT", "/v1/skills/tenant-b-skill/targets", `{"target_mode":"all","targets":[]}`, 403)
	// Cannot bind own custom skill to unauthorized Agent A (403).
	f.http(t, tenantOp, "PUT", "/v1/skills/tenant-b-skill/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-a"}]}`, 403)
	if _, err := os.Stat(filepath.Join(rootA, "tenant-b-skill")); !os.IsNotExist(err) {
		t.Fatalf("unauthorized target bind wrote to Agent A")
	}
	// CAN bind own custom skill to authorized Agent B (200) -> mounts on Agent B only!
	f.http(t, tenantOp, "PUT", "/v1/skills/tenant-b-skill/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-b"}]}`, 200)
	if _, err := os.Stat(filepath.Join(rootB, "tenant-b-skill", "SKILL.md")); err != nil {
		t.Fatalf("expected tenant-b-skill mounted on Agent B: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootA, "tenant-b-skill")); !os.IsNotExist(err) {
		t.Fatalf("tenant-b-skill must not exist on Agent A")
	}

	// 6. Given a skill is unbound while Agent A is offline,
	// When Agent A reconnects with a stale copy still on disk,
	// Then Gateway automatically unmounts the disallowed skill on reconnect.
	f.http(t, f.admin, "PUT", "/v1/skills/admin-only-ops/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-a"}]}`, 200)
	if _, err := os.Stat(filepath.Join(rootA, "admin-only-ops", "SKILL.md")); err != nil {
		t.Fatalf("expected admin-only-ops mounted on Agent A: %v", err)
	}
	// Disconnect Agent A cleanly by registering a fresh disposable agent-c to avoid double-closing closeA.
	rootC := t.TempDir()
	closeC := skillBindingTestAgent(t, f, "dev", "agent-c", rootC)
	f.http(t, f.admin, "PUT", "/v1/skills/admin-only-ops/targets", `{"target_mode":"targets","targets":[{"cluster":"dev","instance":"agent-c"}]}`, 200)
	if _, err := os.Stat(filepath.Join(rootC, "admin-only-ops", "SKILL.md")); err != nil {
		t.Fatalf("expected admin-only-ops mounted on Agent C: %v", err)
	}
	closeC()
	// Unbind Agent C while offline; local copy stays on rootC until reconnect.
	offlineUnbindRaw := f.http(t, f.admin, "PUT", "/v1/skills/admin-only-ops/targets", `{"target_mode":"targets","targets":[]}`, 200)
	if !strings.Contains(string(offlineUnbindRaw), `"status":"offline"`) {
		t.Fatalf("expected offline unmount status for offline Agent C, got: %s", string(offlineUnbindRaw))
	}
	if _, err := os.Stat(filepath.Join(rootC, "admin-only-ops", "SKILL.md")); err != nil {
		t.Fatalf("stale copy should still exist on offline Agent C before reconnect")
	}
	// Reconnect Agent C -> Gateway reconciles and removes the disallowed skill!
	skillBindingTestAgent(t, f, "dev", "agent-c", rootC)
	requireEventually(t, 3*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(rootC, "admin-only-ops"))
		return os.IsNotExist(err)
	})
}
