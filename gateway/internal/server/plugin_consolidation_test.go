package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMonitorRunsSkillFilterAndRetiredBuiltinCleanup(t *testing.T) {
	store, _, mux, adminTok, _ := newPluginTestServer(t)
	ctx := context.Background()

	// 1. Seed a retired builtin skill owned by 'system' AND an admin-installed external
	// copy of image-registry-discovery owned by an admin user; re-running SeedBuiltinSystemSkills
	// must purge the retired system-seeded copy while preserving the admin-installed plugin.
	nowMs := time.Now().UnixMilli()
	nowText := formatTime(time.Now().UTC())
	_, err := store.Collection("skills").InsertMany(ctx, []any{
		bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "status", Value: "enabled"},
			{Key: "updated_at", Value: nowText},
			{Key: "skill", Value: mongoPlatformSkillRecord{
				Slug:        "gpu-governance",
				Name:        "GPU",
				Description: "retired",
				Scope:       "system",
				Category:    "inspection",
				Enabled:     true,
				Files:       []agentserver.PlatformSkillFile{},
				SHA256:      "sha1",
				OwnerID:     "system",
				OwnerName:   "DoOps 系统内置",
				CreatedAtMs: nowMs,
				UpdatedAtMs: nowMs,
			}},
		},
		bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "status", Value: "enabled"},
			{Key: "updated_at", Value: nowText},
			{Key: "skill", Value: mongoPlatformSkillRecord{
				Slug:        "image-registry-discovery",
				Name:        "Harbor",
				Description: "installed external",
				Scope:       "system",
				Category:    "inspection",
				Enabled:     true,
				Files:       []agentserver.PlatformSkillFile{},
				SHA256:      "sha2",
				OwnerID:     "usr_admin",
				OwnerName:   "admin",
				CreatedAtMs: nowMs,
				UpdatedAtMs: nowMs,
			}},
		},
	})
	if err != nil {
		t.Fatalf("seed retired + external rows: %v", err)
	}
	if err := seedMongoBuiltinSystemSkills(ctx, store.MongoGatewayStore); err != nil {
		t.Fatalf("seedMongoBuiltinSystemSkills: %v", err)
	}
	if _, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "gpu-governance"); err == nil {
		t.Fatal("expected system-owned retired gpu-governance to be purged on startup")
	}
	ext, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "image-registry-discovery")
	if err != nil || ext.OwnerID != "usr_admin" {
		t.Fatalf("expected admin-installed image-registry-discovery preserved, got (%+v, %v)", ext, err)
	}

	// 2. GET /v1/monitor/runs?skill=<slug> filters exact skill slugs even when crowded by other runs.
	for i := 0; i < 6; i++ {
		skills := []string{"inspect-host"}
		if i == 0 {
			skills = []string{"data-security-platform"}
		} else if i == 3 {
			skills = []string{"host-security", "inspect-app-web"}
		}
		if err := store.CreateMonitorRun(ctx, monitorRunRecord{
			ID:          "run_skill_" + string(rune('a'+i)),
			TriggerKind: "scheduled",
			TriggeredBy: "system",
			Status:      "success",
			Skills:      skills,
			StartedAtMs: nowMs + int64(i)*1000,
		}); err != nil {
			t.Fatalf("create run %d: %v", i, err)
		}
	}

	rec := doPluginRequest(t, mux, http.MethodGet, "/v1/monitor/runs?skill=data-security-platform&limit=5", adminTok, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/monitor/runs?skill=... = %d (%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		Runs []monitorRunRecord `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal runs: %v", err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].ID != "run_skill_a" {
		t.Fatalf("expected only run_skill_a for data-security-platform, got %+v", resp.Runs)
	}

	// Invalid skill slug must be rejected with 400.
	bad := doPluginRequest(t, mux, http.MethodGet, "/v1/monitor/runs?skill=../bad", adminTok, nil, nil)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid skill filter = %d, want 400", bad.Code)
	}
}

func TestSyncOneSkillToAgentRetriesTargetBusy(t *testing.T) {
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	agent := f.agent(t, "skill-sync-retry")

	prevBackoffs := skillSyncBusyBackoffs
	skillSyncBusyBackoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	defer func() { skillSyncBusyBackoffs = prevBackoffs }()

	sk := platformSkillRecord{
		Slug:    "inspect-host",
		SkillMD: "# inspect-host",
	}
	target := monitorTargetRef{Cluster: "dev", Instance: "local"}

	// Two transient "target busy" responses followed by success must succeed.
	done := make(chan error, 1)
	go func() {
		done <- f.hub.syncOneSkillToAgent(context.Background(), TokenAuth{UserID: "usr_admin"}, target, sk)
	}()
	for attempt := 0; attempt < 2; attempt++ {
		call := agent.call(t, agentserver.SkillSyncTool, "skill-sync")
		if err := agent.write(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      call.id,
			"error":   map[string]interface{}{"code": -32000, "message": "target busy"},
		}); err != nil {
			t.Fatalf("write busy error attempt %d: %v", attempt, err)
		}
	}
	third := agent.call(t, agentserver.SkillSyncTool, "skill-sync")
	agent.complete(t, third, "")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("syncOneSkillToAgent after transient busy = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("syncOneSkillToAgent timed out")
	}

	// Non-busy error must fail fast on the first attempt without retrying.
	done2 := make(chan error, 1)
	go func() {
		done2 <- f.hub.syncOneSkillToAgent(context.Background(), TokenAuth{UserID: "usr_admin"}, target, sk)
	}()
	failCall := agent.call(t, agentserver.SkillSyncTool, "skill-sync")
	if err := agent.write(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      failCall.id,
		"error":   map[string]interface{}{"code": -32000, "message": "permission denied"},
	}); err != nil {
		t.Fatalf("write non-busy error: %v", err)
	}
	select {
	case err := <-done2:
		if err == nil {
			t.Fatal("expected non-busy error to fail")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("non-busy syncOneSkillToAgent timed out")
	}
	select {
	case unexpected := <-agent.calls:
		t.Fatalf("non-busy error retried unexpectedly: %+v", unexpected)
	default:
	}
}

func TestMonitorRunScheduleIDSingleSkillNarrowing(t *testing.T) {
	store, _, mux, adminTok, _ := newPluginTestServer(t)
	ctx := context.Background()

	saved, err := store.SaveMonitorSchedule(ctx, monitorScheduleRecord{
		Name:            "多 Skill 组合巡检",
		Enabled:         true,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "prod", Instance: "node-1"}},
		Skills:          []string{"inspect-host", "host-security"},
		IntervalSeconds: 900,
		CreatedBy:       "usr_admin",
	}, false)
	if err != nil {
		t.Fatalf("SaveMonitorSchedule: %v", err)
	}

	// Triggering with schedule_id + single skill in sched.Skills + inputs override must
	// accept the inputs (not reject with inputs_require_single_skill) and narrow the run to that skill.
	rec := doPluginRequest(t, mux, http.MethodPost, "/v1/monitor/runs", adminTok, map[string]any{
		"schedule_id": saved.ID,
		"skills":      []string{"host-security"},
		"inputs": map[string]any{
			"CHECK_PROXY": true,
		},
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/monitor/runs with schedule_id narrowing = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var resp struct {
		Run monitorRunRecord `json:"run"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal run: %v", err)
	}
	if resp.Run.ScheduleID != saved.ID {
		t.Fatalf("run.ScheduleID = %q, want %q", resp.Run.ScheduleID, saved.ID)
	}
	if len(resp.Run.Skills) != 1 || resp.Run.Skills[0] != "host-security" {
		t.Fatalf("run.Skills = %v, want [host-security]", resp.Run.Skills)
	}
}
