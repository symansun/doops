package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/api"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoMonitorStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	ctx := context.Background()
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}

	if _, err := nilStore.GetMonitorSchedule(ctx, "sched_1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetMonitorSchedule must fail closed")
	}
	if _, err := nilStore.SaveMonitorSchedule(ctx, monitorScheduleRecord{Name: "s"}, false); err == nil {
		t.Fatal("nil MongoGatewayStore SaveMonitorSchedule must fail closed")
	}
	if _, err := nilStore.ToggleMonitorSchedule(ctx, "sched_1", true); err == nil {
		t.Fatal("nil MongoGatewayStore ToggleMonitorSchedule must fail closed")
	}
	if err := nilStore.DeleteMonitorSchedule(ctx, "sched_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteMonitorSchedule must fail closed")
	}
	if _, err := nilStore.ClaimDueMonitorSchedules(ctx, time.Now(), 4); err == nil {
		t.Fatal("nil MongoGatewayStore ClaimDueMonitorSchedules must fail closed")
	}
	if err := nilStore.CreateMonitorRun(ctx, monitorRunRecord{ID: "run_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore CreateMonitorRun must fail closed")
	}
	if _, err := nilStore.PersistMonitorRunResults(ctx, monitorRunRecord{ID: "run_1"}, nil, nil, nil); err == nil {
		t.Fatal("nil MongoGatewayStore PersistMonitorRunResults must fail closed")
	}
	if _, err := nilStore.ListMonitorRunsFiltered(ctx, auth, monitorRunListFilter{}); err == nil {
		t.Fatal("nil MongoGatewayStore ListMonitorRunsFiltered must fail closed")
	}
	if _, _, err := nilStore.GetMonitorRunDetail(ctx, auth, "run_1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetMonitorRunDetail must fail closed")
	}
	if _, err := nilStore.ListInspectionMetricSeries(ctx, "zheyin", "zjcm", "sk", 0, 1); err == nil {
		t.Fatal("nil MongoGatewayStore ListInspectionMetricSeries must fail closed")
	}
	if _, err := nilStore.ListLatestInspectionMetricPairs(ctx, []monitorLatestMetricPair{{Skill: "sk", Key: "k"}}, nil); err == nil {
		t.Fatal("nil MongoGatewayStore ListLatestInspectionMetricPairs must fail closed")
	}
	if _, err := nilStore.ListLatestInspectionMetrics(ctx, []string{"sk"}, []string{"k"}, nil); err == nil {
		t.Fatal("nil MongoGatewayStore ListLatestInspectionMetrics must fail closed")
	}
	if _, err := nilStore.ListMonitorTargetsByTags(ctx, []string{"prod"}); err == nil {
		t.Fatal("nil MongoGatewayStore ListMonitorTargetsByTags must fail closed")
	}
	if _, err := nilStore.ListLatestMonitorResourceSnapshots(ctx, auth, true, "", ""); err == nil {
		t.Fatal("nil MongoGatewayStore ListLatestMonitorResourceSnapshots must fail closed")
	}
	if _, err := nilStore.CountMonitorRuns(ctx, auth, true); err == nil {
		t.Fatal("nil MongoGatewayStore CountMonitorRuns must fail closed")
	}
	if _, err := nilStore.ListMonitorResourceHistory(ctx, "zheyin", "zjcm", "vm", "host-1", 0, 1); err == nil {
		t.Fatal("nil MongoGatewayStore ListMonitorResourceHistory must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.GetMonitorSchedule(ctx, "sched_1"); err == nil {
		t.Fatal("uninitialized MongoGatewayStore GetMonitorSchedule must fail closed")
	}
	if _, err := emptyStore.CountMonitorRuns(ctx, auth, true); err == nil {
		t.Fatal("uninitialized MongoGatewayStore CountMonitorRuns must fail closed")
	}
}

func TestGatewayMongoMonitorDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)

	schedDoc := buildMongoMonitorScheduleDoc(monitorScheduleRecord{
		ID:              "sched_1",
		Name:            "Daily Health",
		Enabled:         true,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "zheyin", Instance: "zjcm"}},
		Skills:          []string{"health-check"},
		IntervalSeconds: 300,
		CreatedAt:       formatTime(now),
		UpdatedAt:       formatTime(now),
	})
	runDoc := buildMongoMonitorRunDoc(monitorRunRecord{
		ID:          "run_1",
		ScheduleID:  "sched_1",
		TriggerKind: "scheduled",
		Status:      "running",
		StartedAtMs: now.UnixMilli(),
	}, now)
	itemDoc := buildMongoMonitorRunItemDoc("run_1", 1, monitorRunItemRecord{
		Cluster:  "zheyin",
		Instance: "zjcm",
		AssetID:  "zjcm",
		Status:   "success",
	}, "{}", "", now)
	cpu := 12.5
	snapDoc := buildMongoMonitorSnapshotDoc("run_1", 1, monitorResourceSnapshot{
		Cluster:       "zheyin",
		Instance:      "zjcm",
		AssetID:       "zjcm",
		AssetKind:     "k8s",
		CollectedAtMs: now.UnixMilli(),
		Status:        "success",
		CPUPercent:    &cpu,
	}, now)
	metricDoc := buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
		Seq:           1,
		Skill:         "health-check",
		Key:           "cpu_percent",
		Cluster:       "zheyin",
		Instance:      "zjcm",
		CollectedAtMs: now.UnixMilli(),
		Value:         12.5,
		Status:        "ok",
		RunID:         "run_1",
	}, now)

	checks := []struct {
		name string
		doc  bson.D
		want string
	}{
		{"schedule", schedDoc, `"kind":"monitor_schedule"`},
		{"run", runDoc, `"kind":"monitor_run"`},
		{"item", itemDoc, `"kind":"monitor_run_item"`},
		{"snapshot", snapDoc, `"kind":"monitor_resource_snapshot"`},
		{"metric", metricDoc, `"kind":"inspection_metric_point"`},
	}
	for _, c := range checks {
		raw, err := bson.MarshalExtJSON(c.doc, false, false)
		if err != nil {
			t.Fatalf("marshal %s doc: %v", c.name, err)
		}
		if !strings.Contains(string(raw), c.want) {
			t.Fatalf("%s doc missing %s: %s", c.name, c.want, raw)
		}
	}
}

func TestGatewayMongoMonitorLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if _, err := store.Collection("users").InsertMany(ctx, []any{
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "mon-admin", PasswordHash: "h", CreatedAt: now}, false, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_op", Name: "mon-op", PasswordHash: "h", CreatedAt: now}, false, false),
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoTargetGrantDoc("usr_op", "zheyin", "zjcm", now)); err != nil {
		t.Fatalf("seed target grant: %v", err)
	}

	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}
	opAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_op"}

	// Seed Skill for RecordPlatformSkillRun check.
	if _, err := store.UpsertPlatformSkill(ctx, platformSkillRecord{
		Slug:      "zjcm-mon-skill",
		Name:      "ZJCM Mon",
		Scope:     "custom",
		Category:  "ops",
		Enabled:   true,
		SkillMD:   "---\nname: ZJCM Mon\ndescription: check\n---\n",
		OwnerID:   "usr_admin",
		OwnerName: "mon-admin",
	}); err != nil {
		t.Fatalf("UpsertPlatformSkill: %v", err)
	}

	dueAt := now.Add(-time.Minute).UnixMilli()
	sched, err := store.SaveMonitorSchedule(ctx, monitorScheduleRecord{
		Name:            "ZJCM Schedule",
		Enabled:         true,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "zheyin", Instance: "zjcm"}},
		Skills:          []string{"zjcm-mon-skill"},
		IntervalSeconds: 300,
		NextRunAtMs:     dueAt,
		CreatedBy:       "usr_admin",
	}, false)
	if err != nil || sched.ID == "" {
		t.Fatalf("SaveMonitorSchedule = (%+v, %v)", sched, err)
	}

	claimed, err := store.ClaimDueMonitorSchedules(ctx, now, 4)
	if err != nil || len(claimed) != 1 || claimed[0].ID != sched.ID || claimed[0].NextRunAtMs <= now.UnixMilli() {
		t.Fatalf("ClaimDueMonitorSchedules = (%+v, %v)", claimed, err)
	}

	run := monitorRunRecord{
		ID:           "run_zjcm_1",
		ScheduleID:   sched.ID,
		ScheduleName: sched.Name,
		TriggerKind:  "scheduled",
		TriggeredBy:  "usr_admin",
		Status:       "running",
		Skills:       []string{"zjcm-mon-skill"},
		StartedAtMs:  now.UnixMilli(),
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("CreateMonitorRun: %v", err)
	}

	artifactRaw := json.RawMessage(`{"status":"ok","cpu_usage":27.5,"mem_usage":55.0}`)
	run.Status = "success"
	run.TotalTargets = 2
	run.TotalAssets = 2
	run.PassedChecks = 2
	run.FinishedAtMs = now.Add(time.Second).UnixMilli()
	run.DurationMs = 1000
	run.Summary = "ok"

	cpu1 := 27.5
	written, err := store.PersistMonitorRunResults(
		ctx,
		run,
		[]monitorRunItemRecord{
			{
				RunID:        run.ID,
				Cluster:      "zheyin",
				Instance:     "zjcm",
				AssetID:      "zjcm",
				AssetName:    "zjcm",
				AssetKind:    "k8s",
				Strategy:     "skill:zjcm-mon-skill",
				Status:       "ok",
				StartedAtMs:  now.UnixMilli(),
				FinishedAtMs: now.Add(time.Second).UnixMilli(),
				Checks:       []api.MonitorInspectCheck{{Name: "cpu", Status: "ok"}},
				ArtifactJSON: artifactRaw,
			},
			{
				RunID:        run.ID,
				Cluster:      "other",
				Instance:     "priv",
				AssetID:      "priv",
				AssetKind:    "k8s",
				Strategy:     "skill:zjcm-mon-skill",
				Status:       "critical",
				StartedAtMs:  now.UnixMilli(),
				FinishedAtMs: now.Add(time.Second).UnixMilli(),
				Checks:       []api.MonitorInspectCheck{{Name: "cpu", Status: "critical"}},
			},
		},
		[]monitorResourceSnapshot{{
			Cluster:       "zheyin",
			Instance:      "zjcm",
			AssetID:       "zjcm",
			AssetName:     "zjcm",
			AssetKind:     "k8s",
			CollectedAtMs: now.UnixMilli(),
			Status:        "ok",
			CPUPercent:    &cpu1,
		}},
		nil,
	)
	if err != nil || written < 3 {
		t.Fatalf("PersistMonitorRunResults = (%d, %v), want >=3", written, err)
	}

	// Non-admin operator sees only zheyin/zjcm item and projected status "success".
	opRuns, err := store.ListMonitorRunsFiltered(ctx, opAuth, monitorRunListFilter{})
	if err != nil || len(opRuns) != 1 || opRuns[0].TotalTargets != 1 || opRuns[0].Status != "success" {
		t.Fatalf("op ListMonitorRunsFiltered = (%+v, %v)", opRuns, err)
	}
	_, opItems, err := store.GetMonitorRunDetail(ctx, opAuth, run.ID)
	if err != nil || len(opItems) != 1 || opItems[0].Cluster != "zheyin" {
		t.Fatalf("op GetMonitorRunDetail = (%+v, %v)", opItems, err)
	}

	adminCount, err := store.CountMonitorRuns(ctx, adminAuth, true)
	if err != nil || adminCount != 1 {
		t.Fatalf("admin CountMonitorRuns = (%d, %v)", adminCount, err)
	}
	opCount, err := store.CountMonitorRuns(ctx, opAuth, false)
	if err != nil || opCount != 1 {
		t.Fatalf("op CountMonitorRuns = (%d, %v)", opCount, err)
	}

	series, err := store.ListInspectionMetricSeries(ctx, "zheyin", "zjcm", "zjcm-mon-skill", 0, now.Add(time.Minute).UnixMilli())
	if err != nil || len(series) != 2 {
		t.Fatalf("ListInspectionMetricSeries = (%+v, %v), want 2 series", series, err)
	}

	latest, err := store.ListLatestInspectionMetrics(ctx, []string{"zjcm-mon-skill"}, []string{"cpu_usage"}, func(c, i string) bool {
		return c == "zheyin" && i == "zjcm"
	})
	if err != nil || len(latest) != 1 || latest[0].Latest != 27.5 {
		t.Fatalf("ListLatestInspectionMetrics = (%+v, %v)", latest, err)
	}

	snaps, err := store.ListLatestMonitorResourceSnapshots(ctx, opAuth, false, "zheyin", "k8s")
	if err != nil || len(snaps) != 1 || snaps[0].CPUPercent == nil || *snaps[0].CPUPercent != 27.5 {
		t.Fatalf("ListLatestMonitorResourceSnapshots = (%+v, %v)", snaps, err)
	}
	hist, err := store.ListMonitorResourceHistory(ctx, "zheyin", "zjcm", "k8s", "zjcm", 0, now.Add(time.Minute).UnixMilli())
	if err != nil || len(hist) != 1 {
		t.Fatalf("ListMonitorResourceHistory = (%+v, %v)", hist, err)
	}

	store.RecordPlatformSkillRun(ctx, []string{"zjcm-mon-skill"}, now.UnixMilli())
	sk, err := store.GetPlatformSkill(ctx, adminAuth, "zjcm-mon-skill")
	if err != nil || sk.RunCount != 1 {
		t.Fatalf("expected skill run_count=1, got (%+v, %v)", sk, err)
	}

	if _, err := store.ToggleMonitorSchedule(ctx, sched.ID, false); err != nil {
		t.Fatalf("ToggleMonitorSchedule: %v", err)
	}
	if err := store.DeleteMonitorSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("DeleteMonitorSchedule: %v", err)
	}
}
