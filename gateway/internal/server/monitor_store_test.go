package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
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
	if _, err := nilStore.ListInspectionMetricSeries(ctx, "prod-east", "edge-a", "sk", 0, 1, false); err == nil {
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
	if _, err := nilStore.ListMonitorResourceHistory(ctx, "prod-east", "edge-a", "vm", "host-1", 0, 1); err == nil {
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
		Targets:         []monitorTargetRef{{Cluster: "prod-east", Instance: "edge-a"}},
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
		Cluster:  "prod-east",
		Instance: "edge-a",
		AssetID:  "edge-a",
		Status:   "success",
	}, "{}", "", now)
	cpu := 12.5
	snapDoc := buildMongoMonitorSnapshotDoc("run_1", 1, monitorResourceSnapshot{
		Cluster:       "prod-east",
		Instance:      "edge-a",
		AssetID:       "edge-a",
		AssetKind:     "k8s",
		CollectedAtMs: now.UnixMilli(),
		Status:        "success",
		CPUPercent:    &cpu,
	}, now)
	metricDoc := buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
		Seq:           1,
		Skill:         "health-check",
		Key:           "cpu_percent",
		Cluster:       "prod-east",
		Instance:      "edge-a",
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
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoTargetGrantDoc("usr_op", "prod-east", "edge-a", now)); err != nil {
		t.Fatalf("seed target grant: %v", err)
	}

	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}
	opAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_op"}

	// Seed Skill for RecordPlatformSkillRun check.
	if _, err := store.UpsertPlatformSkill(ctx, platformSkillRecord{
		Slug:      "edge-a-mon-skill",
		Name:      "ProdEast Mon",
		Scope:     "custom",
		Category:  "ops",
		Enabled:   true,
		SkillMD:   "---\nname: ProdEast Mon\ndescription: check\n---\n",
		OwnerID:   "usr_admin",
		OwnerName: "mon-admin",
	}); err != nil {
		t.Fatalf("UpsertPlatformSkill: %v", err)
	}

	dueAt := now.Add(-time.Minute).UnixMilli()
	sched, err := store.SaveMonitorSchedule(ctx, monitorScheduleRecord{
		Name:            "ACME Schedule",
		Enabled:         true,
		ScopeMode:       "targets",
		Targets:         []monitorTargetRef{{Cluster: "prod-east", Instance: "edge-a"}},
		Skills:          []string{"edge-a-mon-skill"},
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
		ID:           "run_edge-a_1",
		ScheduleID:   sched.ID,
		ScheduleName: sched.Name,
		TriggerKind:  "scheduled",
		TriggeredBy:  "usr_admin",
		Status:       "running",
		Skills:       []string{"edge-a-mon-skill"},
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
				Cluster:      "prod-east",
				Instance:     "edge-a",
				AssetID:      "edge-a",
				AssetName:    "edge-a",
				AssetKind:    "k8s",
				Strategy:     "skill:edge-a-mon-skill",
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
				Strategy:     "skill:edge-a-mon-skill",
				Status:       "critical",
				StartedAtMs:  now.UnixMilli(),
				FinishedAtMs: now.Add(time.Second).UnixMilli(),
				Checks:       []api.MonitorInspectCheck{{Name: "cpu", Status: "critical"}},
			},
		},
		[]monitorResourceSnapshot{{
			Cluster:       "prod-east",
			Instance:      "edge-a",
			AssetID:       "edge-a",
			AssetName:     "edge-a",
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

	// Non-admin operator sees only prod-east/edge-a item and projected status "success".
	opRuns, err := store.ListMonitorRunsFiltered(ctx, opAuth, monitorRunListFilter{})
	if err != nil || len(opRuns) != 1 || opRuns[0].TotalTargets != 1 || opRuns[0].Status != "success" {
		t.Fatalf("op ListMonitorRunsFiltered = (%+v, %v)", opRuns, err)
	}
	_, opItems, err := store.GetMonitorRunDetail(ctx, opAuth, run.ID)
	if err != nil || len(opItems) != 1 || opItems[0].Cluster != "prod-east" {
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

	series, err := store.ListInspectionMetricSeries(ctx, "prod-east", "edge-a", "edge-a-mon-skill", 0, now.Add(time.Minute).UnixMilli(), false)
	if err != nil || len(series) != 2 {
		t.Fatalf("ListInspectionMetricSeries = (%+v, %v), want 2 series", series, err)
	}

	latest, err := store.ListLatestInspectionMetrics(ctx, []string{"edge-a-mon-skill"}, []string{"cpu_usage"}, func(c, i string) bool {
		return c == "prod-east" && i == "edge-a"
	})
	if err != nil || len(latest) != 1 || latest[0].Latest != 27.5 {
		t.Fatalf("ListLatestInspectionMetrics = (%+v, %v)", latest, err)
	}

	snaps, err := store.ListLatestMonitorResourceSnapshots(ctx, opAuth, false, "prod-east", "k8s")
	if err != nil || len(snaps) != 1 || snaps[0].CPUPercent == nil || *snaps[0].CPUPercent != 27.5 {
		t.Fatalf("ListLatestMonitorResourceSnapshots = (%+v, %v)", snaps, err)
	}
	hist, err := store.ListMonitorResourceHistory(ctx, "prod-east", "edge-a", "k8s", "edge-a", 0, now.Add(time.Minute).UnixMilli())
	if err != nil || len(hist) != 1 {
		t.Fatalf("ListMonitorResourceHistory = (%+v, %v)", hist, err)
	}

	store.RecordPlatformSkillRun(ctx, []string{"edge-a-mon-skill"}, now.UnixMilli())
	sk, err := store.GetPlatformSkill(ctx, adminAuth, "edge-a-mon-skill")
	if err != nil || sk.RunCount != 1 {
		t.Fatalf("expected skill run_count=1, got (%+v, %v)", sk, err)
	}

	if _, err := store.ToggleMonitorSchedule(ctx, sched.ID, false); err != nil {
		t.Fatalf("ToggleMonitorSchedule: %v", err)
	}
	if err := store.DeleteMonitorSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("DeleteMonitorSchedule: %v", err)
	}

	// Verify skill-derived snapshots, seriesPoints bridging, and outbox event emission.
	woken := false
	store.webhookWake = func() { woken = true }
	run2Now := time.Now().UTC()
	run2 := monitorRunRecord{
		ID:          "run_edge-a_2",
		TriggerKind: "manual",
		TriggeredBy: "usr_admin",
		Status:      "running",
		Skills:      []string{"edge-a-mon-skill"},
		StartedAtMs: run2Now.Add(-2 * time.Second).UnixMilli(),
	}
	if err := store.CreateMonitorRun(ctx, run2); err != nil {
		t.Fatalf("CreateMonitorRun run2: %v", err)
	}
	run2.Status = "success"
	run2.TotalTargets = 1
	run2.TotalAssets = 1
	run2.PassedChecks = 1
	run2.FinishedAtMs = run2Now.Add(-1 * time.Second).UnixMilli()
	run2.DurationMs = 1000
	run2.Summary = "ok"
	cpu2 := 1.5
	written2, err := store.PersistMonitorRunResults(
		ctx,
		run2,
		[]monitorRunItemRecord{{
			RunID:        run2.ID,
			Cluster:      "prod-east",
			Instance:     "edge-a",
			AssetID:      "edge-a",
			AssetName:    "edge-a",
			AssetKind:    "skill",
			Strategy:     "skill:edge-a-mon-skill",
			Status:       "ok",
			StartedAtMs:  run2.StartedAtMs,
			FinishedAtMs: run2.FinishedAtMs,
			Checks:       []api.MonitorInspectCheck{{Name: "cpu", Status: "ok"}},
			ArtifactJSON: json.RawMessage(`{"status":"ok","cpu_percent":33.2,"memory_percent":41.0,"host":{"os":"Linux","kernel":"6.1"}}`),
		}},
		nil,
		[]monitorSeriesBridgeEntry{{
			Cluster:  "prod-east",
			Instance: "edge-a",
			Point: api.MonitorInspectSeriesPoint{
				Origin:  "agent_host",
				Type:    "machine",
				AssetID: "edge-a",
				Metric:  "cpu",
				Unit:    "cores",
				AtMs:    run2.FinishedAtMs,
				Status:  "ok",
				Value:   &cpu2,
			},
		}},
	)
	if err != nil || written2 < 4 {
		t.Fatalf("PersistMonitorRunResults run2 = (%d, %v), want >=4 (2 metrics + 1 derived snapshot + >=1 series)", written2, err)
	}
	if !woken {
		t.Fatal("expected webhookWake to fire after PersistMonitorRunResults")
	}
	hist2, err := store.ListMonitorResourceHistory(ctx, "prod-east", "edge-a", "skill", "edge-a", 0, now.Add(5*time.Minute).UnixMilli())
	if err != nil || len(hist2) != 1 || hist2[0].CPUPercent == nil || *hist2[0].CPUPercent != 33.2 {
		t.Fatalf("expected derived snapshot in ListMonitorResourceHistory, got (%+v, %v)", hist2, err)
	}
	sampleCount, err := store.Collection("observations").CountDocuments(ctx, bson.D{{Key: "kind", Value: "asset_monitor_sample"}})
	if err != nil || sampleCount == 0 {
		t.Fatalf("expected bridged asset_monitor_sample docs > 0, got (%d, %v)", sampleCount, err)
	}
	outboxCount, err := store.Collection("outbox").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "event"},
		{Key: "event.type", Value: "inspection.run.finished"},
		{Key: "event.idempotency_key", Value: "inspection:" + run2.ID + ":finished"},
	})
	if err != nil || outboxCount != 1 {
		t.Fatalf("expected 1 inspection.run.finished outbox event, got (%d, %v)", outboxCount, err)
	}
}

func TestBuildInspectionMetricSnapshot(t *testing.T) {
	nowMs := time.Now().UTC().UnixMilli()
	run := monitorRunRecord{ID: "run_snap_1"}
	item := monitorRunItemRecord{
		Cluster:      "prod-east",
		Instance:     "admin",
		AssetID:      "admin",
		AssetName:    "admin",
		AssetKind:    "skill",
		Strategy:     "skill:inspect-host",
		Status:       "ok",
		ArtifactJSON: json.RawMessage(`{"host":{"os":"Ubuntu 24.04","kernel":"6.8.0"}}`),
	}
	snap, ok := buildInspectionMetricSnapshot(run, item, monitorMetricExtraction{
		SkillSlug:     "inspect-host",
		CollectedAtMs: nowMs,
		Points: []monitorMetricPoint{
			{Key: "cpu_total_cores", Value: 8},
			{Key: "cpu_percent", Value: 25},
			{Key: "memory_percent", Value: 50},
			{Key: "disk_percent", Value: 42},
		},
	})
	if !ok {
		t.Fatal("expected buildInspectionMetricSnapshot to match")
	}
	if snap.CPUCores == nil || *snap.CPUCores != 2 {
		t.Fatalf("expected derived cpu_cores=2, got %+v", snap.CPUCores)
	}
	if snap.OSInfo != "Ubuntu 24.04" || snap.KernelInfo != "6.8.0" {
		t.Fatalf("expected OS/kernel metadata, got os=%q kernel=%q", snap.OSInfo, snap.KernelInfo)
	}

	if _, ok := buildInspectionMetricSnapshot(run, item, monitorMetricExtraction{
		SkillSlug: "custom",
		Points:    []monitorMetricPoint{{Key: "unrelated_metric", Value: 1}},
	}); ok {
		t.Fatal("expected unmatched metrics not to produce a snapshot")
	}
}

func TestGatewayMongoAlertUniquenessIndexes(t *testing.T) {
	observations, err := gatewayMongoCollectionIndexes("observations")
	if err != nil {
		t.Fatal(err)
	}
	observationKeys := indexKeysByName(t, observations)
	if got := observationKeys["asset_monitor_alert_series_opened_unique"]; !equalStrings(got, []string{"alert.series_id", "alert.opened_ms"}) {
		t.Fatalf("opened identity = %v", got)
	}
	if got := observationKeys["asset_monitor_alert_one_open"]; !equalStrings(got, []string{"alert.series_id"}) {
		t.Fatalf("asset_monitor_alert_one_open = %v, want alert.series_id", got)
	}
}

func indexKeysByName(t *testing.T, models []mongo.IndexModel) map[string][]string {
	t.Helper()
	byName := map[string][]string{}
	for _, model := range models {
		name := mongoIndexOptionName(model)
		if name == "" {
			continue
		}
		keys, ok := model.Keys.(bson.D)
		if !ok {
			t.Fatalf("index %s keys are %T", name, model.Keys)
		}
		fields := make([]string, 0, len(keys))
		for _, key := range keys {
			fields = append(fields, key.Key)
		}
		byName[name] = fields
	}
	return byName
}
