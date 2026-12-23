package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestOpsAlertGovernanceStoreSilenceAckAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ops_alert_governance.json")
	store := newOpsAlertGovernanceStore(path)
	now := time.Now().UnixMilli()

	// Create scoped silence for cluster=prod-east, instance=admin (2 hours).
	sil, err := store.CreateSilence(alertSilenceRecord{
		ID:          "sil_1",
		Cluster:     "prod-east",
		Instance:    "admin",
		Reason:      "演出现场重保静默",
		CreatedBy:   "admin",
		CreatedAtMs: now,
		EndsAtMs:    now + 2*60*60*1000,
	}, now)
	if err != nil {
		t.Fatalf("CreateSilence: %v", err)
	}
	if _, ok := store.IsSilenced(now+1000, alertSilenceMatch{Cluster: "prod-east", Instance: "admin", AssetID: "host-1"}); !ok {
		t.Fatal("expected matching target to be silenced")
	}
	if _, ok := store.IsSilenced(now+1000, alertSilenceMatch{Cluster: "hdu", Instance: "node-121"}); ok {
		t.Fatal("expected unrelated cluster not to be silenced")
	}
	if _, ok := store.IsSilenced(now+3*60*60*1000, alertSilenceMatch{Cluster: "prod-east", Instance: "admin"}); ok {
		t.Fatal("expected expired silence not to match")
	}

	// Ack an alert and verify persistence across store reload.
	if _, err := store.AckAlert(alertAckRecord{
		AlertKey:    "run:sched-1",
		Note:        "正在处理时钟同步",
		AckedBy:     "ops-1",
		AckedAtMs:   now,
		ExpiresAtMs: now + 60*60*1000,
	}, now); err != nil {
		t.Fatalf("AckAlert: %v", err)
	}

	reloaded := newOpsAlertGovernanceStore(path)
	snap := reloaded.Snapshot(now + 1000)
	if len(snap.Silences) != 1 || snap.Silences[0].ID != sil.ID {
		t.Fatalf("expected 1 persisted silence, got %+v", snap.Silences)
	}
	if len(snap.Acks) != 1 || snap.Acks[0].AlertKey != "run:sched-1" || snap.Acks[0].AckedBy != "ops-1" {
		t.Fatalf("expected 1 persisted ack, got %+v", snap.Acks)
	}

	// Delete silence and unack.
	if deleted, err := reloaded.DeleteSilence(sil.ID, now+2000); err != nil || !deleted {
		t.Fatalf("DeleteSilence: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := reloaded.UnackAlert("run:sched-1", now+2000); err != nil || !deleted {
		t.Fatalf("UnackAlert: deleted=%v err=%v", deleted, err)
	}
	empty := reloaded.Snapshot(now + 3000)
	if len(empty.Silences) != 0 || len(empty.Acks) != 0 {
		t.Fatalf("expected empty governance snapshot after delete/unack, got %+v", empty)
	}
}

func TestOpsAlertSilenceSuppressor(t *testing.T) {
	store := newOpsAlertGovernanceStore("")
	now := time.Now().UnixMilli()
	if _, err := store.CreateSilence(alertSilenceRecord{
		ID:          "sil_sched",
		ScheduleID:  "sched-k8s",
		Reason:      "夜间维护窗口",
		CreatedBy:   "admin",
		CreatedAtMs: now,
		EndsAtMs:    now + 60*60*1000,
	}, now); err != nil {
		t.Fatalf("CreateSilence: %v", err)
	}
	suppress := makeAlertSilenceSuppressor(store)

	if ok, id := suppress(&webhookDeliveryJob{
		EventType: "inspection.run.finished",
		Body:      []byte(`{"data":{"schedule_id":"sched-k8s","status":"critical"}}`),
	}); !ok || id != "sil_sched" {
		t.Fatalf("expected critical schedule webhook to be suppressed, got ok=%v id=%q", ok, id)
	}
	if ok, _ := suppress(&webhookDeliveryJob{
		EventType: "monitor.alert.resolved",
		Body:      []byte(`{"data":{"schedule_id":"sched-k8s","status":"success"}}`),
	}); ok {
		t.Fatal("expected resolved recovery notification never to be suppressed")
	}
	if ok, _ := suppress(&webhookDeliveryJob{
		EventType: "inspection.run.finished",
		Body:      []byte(`{"data":{"schedule_id":"sched-other","status":"critical"}}`),
	}); ok {
		t.Fatal("expected unrelated schedule not to be suppressed")
	}
}

func TestOpsAlertGovernanceHTTPTargetScopeAndAntiOverwrite(t *testing.T) {
	f := monitorEngineFixture(t)
	ctx := context.Background()

	noGrantUser, err := f.store.CreateUser("ops-nogrant")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	noGrantTok, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: noGrantUser.ID, Name: "nogrant-tok"})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	aliceTok := f.user(t, "ops-alice", ScopeGrant{Cluster: "prod-east", Instance: "node-a"})
	alicePeerTok := f.user(t, "ops-alice-peer", ScopeGrant{Cluster: "prod-east", Instance: "node-a"})
	bobTok := f.user(t, "ops-bob", ScopeGrant{Cluster: "prod-east", Instance: "node-b"})

	// Seed a multi-target failed run covering prod-east/node-a and prod-east/admin (not node-b).
	now := time.Now().UTC().UnixMilli()
	run := monitorRunRecord{
		ID:           "run_multi_rbac",
		TriggerKind:  "scheduled",
		Status:       "critical",
		StartedAtMs:  now - 5000,
		FinishedAtMs: now - 1000,
		Skills:       []string{"inspect-host"},
	}
	if err := f.store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("CreateMonitorRun: %v", err)
	}
	items := []monitorRunItemRecord{
		{RunID: run.ID, Cluster: "prod-east", Instance: "node-a", AssetID: "host-a", Status: "critical", Strategy: "inspect-host", FinishedAtMs: now - 1000},
		{RunID: run.ID, Cluster: "prod-east", Instance: "admin", AssetID: "host-admin", Status: "critical", Strategy: "inspect-host", FinishedAtMs: now - 1000},
	}
	if _, err := persistMonitorRunResultsAfterExecution(ctx, f.store, run, items, nil, nil); err != nil {
		t.Fatalf("persistMonitorRunResultsAfterExecution: %v", err)
	}

	// 1. 0-grant user cannot ack any alert (even with target params).
	f.http(t, noGrantTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"offline:prod-east/node-a","cluster":"prod-east","instance":"node-a","note":"no grant"}`,
		http.StatusForbidden)

	// 2. Non-admin cannot ack an ungranted target or spoof a mismatched cluster/instance against another target's alert_key.
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"offline:prod-east/admin","note":"ungranted"}`,
		http.StatusForbidden)
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"offline:prod-east/admin","cluster":"prod-east","instance":"node-a","note":"spoofed target"}`,
		http.StatusForbidden)
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"threshold:prod-east/node-b:cpu:","cluster":"prod-east","instance":"node-a","note":"sibling target"}`,
		http.StatusForbidden)

	// 3. Non-admin cannot ack a bare run:<id> without an authorized target that actually belongs to the run.
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"run:run_multi_rbac","note":"missing target"}`,
		http.StatusForbidden)
	f.http(t, bobTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"run:run_multi_rbac","cluster":"prod-east","instance":"node-b","note":"not in run"}`,
		http.StatusForbidden)

	// 4. Admin acks platform-wide run:run_multi_rbac; alice then acks run:run_multi_rbac scoped to prod-east/node-a.
	// Both coexist without overwriting each other, and bob sees neither.
	f.http(t, f.admin, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"run:run_multi_rbac","note":"admin platform ack","duration_mins":60}`,
		http.StatusOK)
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"run:run_multi_rbac","cluster":"prod-east","instance":"node-a","note":"alice scoped ack","duration_mins":60}`,
		http.StatusOK)

	var adminSnap, aliceSnap, bobSnap opsAlertGovernanceSnapshot
	if err := json.Unmarshal(f.http(t, f.admin, http.MethodGet, "/v1/monitor/alert-governance", "", http.StatusOK), &adminSnap); err != nil {
		t.Fatalf("admin snap: %v", err)
	}
	if len(adminSnap.Acks) != 2 {
		t.Fatalf("expected admin to see both global and scoped acks without overwrite, got %+v", adminSnap.Acks)
	}
	if err := json.Unmarshal(f.http(t, aliceTok, http.MethodGet, "/v1/monitor/alert-governance", "", http.StatusOK), &aliceSnap); err != nil {
		t.Fatalf("alice snap: %v", err)
	}
	if len(aliceSnap.Acks) != 1 || aliceSnap.Acks[0].Cluster != "prod-east" || aliceSnap.Acks[0].Instance != "node-a" {
		t.Fatalf("expected alice to see only prod-east/node-a ack, got %+v", aliceSnap.Acks)
	}
	if err := json.Unmarshal(f.http(t, bobTok, http.MethodGet, "/v1/monitor/alert-governance", "", http.StatusOK), &bobSnap); err != nil {
		t.Fatalf("bob snap: %v", err)
	}
	if len(bobSnap.Acks) != 0 {
		t.Fatalf("expected bob to see 0 acks, got %+v", bobSnap.Acks)
	}

	// 5. Target-embedded ack for authorized target succeeds; peer on same target cannot overwrite or unack alice's ack.
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"offline:prod-east/node-a","note":"alice investigating","duration_minutes":120}`,
		http.StatusOK)
	f.http(t, alicePeerTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"ack_alert","alert_key":"offline:prod-east/node-a","note":"peer overwrite"}`,
		http.StatusForbidden)
	f.http(t, alicePeerTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"unack_alert","alert_key":"offline:prod-east/node-a"}`,
		http.StatusForbidden)
	f.http(t, aliceTok, http.MethodPost, "/v1/monitor/alert-governance",
		`{"action":"unack_alert","alert_key":"offline:prod-east/node-a"}`,
		http.StatusOK)
}

func TestNonAdminInfoRedactionPlatformMonitorSkillsPlugins(t *testing.T) {
	f := monitorEngineFixture(t)
	ctx := context.Background()

	opTok := f.user(t, "ops-redaction", ScopeGrant{Cluster: "prod-east", Instance: "node-r"})
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "prod-east", Instance: "node-r", Remote: "10.244.9.88"}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}

	// 1. GET /v1/platform-monitor: ConnectionEvents[].remote must be empty for non-admin, populated for admin.
	var opPM, adminPM platformMonitorResponse
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/platform-monitor?range=24h", "", http.StatusOK), &opPM); err != nil {
		t.Fatalf("op platform-monitor: %v", err)
	}
	if len(opPM.ConnectionEvents) == 0 {
		t.Fatal("expected at least 1 connection event for granted target")
	}
	for _, ev := range opPM.ConnectionEvents {
		if ev.Remote != "" {
			t.Fatalf("non-admin connection event leaked remote IP: %+v", ev)
		}
	}
	if err := json.Unmarshal(f.http(t, f.admin, http.MethodGet, "/v1/platform-monitor?range=24h", "", http.StatusOK), &adminPM); err != nil {
		t.Fatalf("admin platform-monitor: %v", err)
	}
	foundAdminRemote := false
	for _, ev := range adminPM.ConnectionEvents {
		if ev.Remote == "10.244.9.88" {
			foundAdminRemote = true
			break
		}
	}
	if !foundAdminRemote {
		t.Fatalf("expected admin to see connection event remote IP, got %+v", adminPM.ConnectionEvents)
	}

	// 2. GET /v1/skills: system skill global run_count / last_run_at_ms must be redacted for non-admin.
	now := time.Now().UTC().UnixMilli()
	f.store.RecordPlatformSkillRun(ctx, []string{"inspect-host"}, now-1000)

	var adminSkillDetail, opSkillDetail struct {
		Skill platformSkillRecord `json:"skill"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, http.MethodGet, "/v1/skills/inspect-host", "", http.StatusOK), &adminSkillDetail); err != nil {
		t.Fatalf("admin skill detail: %v", err)
	}
	if adminSkillDetail.Skill.RunCount < 1 {
		t.Fatalf("expected admin skill run_count >= 1, got %+v", adminSkillDetail.Skill)
	}
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/skills/inspect-host", "", http.StatusOK), &opSkillDetail); err != nil {
		t.Fatalf("op skill detail: %v", err)
	}
	if opSkillDetail.Skill.RunCount != 0 || opSkillDetail.Skill.LastRunAtMs != 0 {
		t.Fatalf("expected non-admin system skill run_count/last_run_at_ms redacted, got %+v", opSkillDetail.Skill)
	}
	var opSkillList struct {
		Skills []platformSkillRecord `json:"skills"`
	}
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/skills", "", http.StatusOK), &opSkillList); err != nil {
		t.Fatalf("op skill list: %v", err)
	}
	for _, sk := range opSkillList.Skills {
		if sk.Scope == "system" && (sk.RunCount != 0 || sk.LastRunAtMs != 0) {
			t.Fatalf("non-admin /v1/skills leaked global system run stats: %+v", sk)
		}
	}

	// 3. GET /v1/plugins: updated_by admin user ID must be omitted for non-admin, visible for admin.
	f.http(t, f.admin, http.MethodPost, "/v1/admin/plugins",
		`{"action":"apply_scenario","scenario_id":"all-in-one","expected_revision":0}`,
		http.StatusOK)
	var adminPlugins, opPlugins PluginStateResponse
	if err := json.Unmarshal(f.http(t, f.admin, http.MethodGet, "/v1/plugins", "", http.StatusOK), &adminPlugins); err != nil {
		t.Fatalf("admin plugins: %v", err)
	}
	if adminPlugins.UpdatedBy == "" {
		t.Fatalf("expected admin to see updated_by, got empty")
	}
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/plugins", "", http.StatusOK), &opPlugins); err != nil {
		t.Fatalf("op plugins: %v", err)
	}
	if opPlugins.UpdatedBy != "" {
		t.Fatalf("non-admin /v1/plugins leaked updated_by=%q", opPlugins.UpdatedBy)
	}
}
