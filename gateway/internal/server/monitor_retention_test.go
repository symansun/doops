package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// --- INT-34: the batched metric delete must remove the same rows on both backends ---

// metricPruneParityExpired is larger than two retention batches, so one batch is
// never the whole table: LIMIT has to select rows, not merely permit the
// statement.
const metricPruneParityExpired = 620

type metricPruneParityRow struct {
	collectedAtMs int64
	metricKey     string
}

// metricPruneParityFixture lays identical data into both backends. Timestamps do
// not follow insertion order and ten rows share each timestamp, so a statement
// that ordered by collected_at_ms alone, or that let the engine pick arbitrary
// rows, would answer differently on the two servers.
func metricPruneParityFixture(cutoffMs int64) []metricPruneParityRow {
	rows := make([]metricPruneParityRow, 0, metricPruneParityExpired+5)
	for i := 0; i < metricPruneParityExpired; i++ {
		bucket := int64(i % 62)
		rows = append(rows, metricPruneParityRow{
			collectedAtMs: cutoffMs - 1000 - bucket*1000,
			metricKey:     fmt.Sprintf("expired.%03d", i),
		})
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, metricPruneParityRow{
			collectedAtMs: cutoffMs + int64(i+1)*1000,
			metricKey:     fmt.Sprintf("fresh.%d", i),
		})
	}
	return rows
}

func insertMetricPruneParityRows(t *testing.T, store *testMongoStore, rows []metricPruneParityRow) {
	t.Helper()
	now := time.Now().UTC()
	docs := make([]any, 0, len(rows))
	for i, row := range rows {
		docs = append(docs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
			Seq:           int64(i + 1),
			Skill:         "inspect-host",
			Key:           row.metricKey,
			Label:         row.metricKey,
			Unit:          "count",
			Cluster:       "local",
			Instance:      "host_a",
			CollectedAtMs: row.collectedAtMs,
			Value:         1.0,
			Status:        "ok",
			RunID:         "run_parity",
		}, now))
	}
	if _, err := store.Collection("observations").InsertMany(context.Background(), docs); err != nil {
		t.Fatalf("insert metric points: %v", err)
	}
}

func metricPruneParityKeys(t *testing.T, store *testMongoStore) []string {
	t.Helper()
	cursor, err := store.Collection("observations").Find(context.Background(), bson.D{
		{Key: "kind", Value: "inspection_metric_point"},
	})
	if err != nil {
		t.Fatalf("list metric point keys: %v", err)
	}
	defer cursor.Close(context.Background())
	keys := []string{}
	for cursor.Next(context.Background()) {
		var doc mongoInspectionMetricDoc
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode metric point: %v", err)
		}
		keys = append(keys, doc.Metric.Key)
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("list metric point keys: %v", err)
	}
	return keys
}

func TestMonitorRetentionMetricPruneOrder(t *testing.T) {
	resetMonitorRetentionGate()
	now := time.Now().UTC()
	cutoffMs := now.Add(-24 * time.Hour).UnixMilli()
	fixture := metricPruneParityFixture(cutoffMs)

	store := openMonitorArtifactStore(t)
	insertMetricPruneParityRows(t, store, fixture)

	// Full retention scan on the fixture, including the run-level rules: keep_runs
	// protects the newest runs, running runs are never deleted, other expired runs
	// go, and every expired metric point goes while the in-window points stay.
	seedRun := func(store *testMongoStore, runID string, startedAt time.Time, status string) {
		if err := store.CreateMonitorRun(context.Background(), monitorRunRecord{
			ID:          runID,
			ScheduleID:  "sched_parity",
			TriggerKind: "schedule",
			Status:      status,
			StartedAtMs: startedAt.UnixMilli(),
			Summary:     runID,
		}); err != nil {
			t.Fatalf("seed run %s: %v", runID, err)
		}
	}
	seedRun(store, "run_parity_newest", now.Add(-40*24*time.Hour), "passed")
	seedRun(store, "run_parity_second", now.Add(-41*24*time.Hour), "passed")
	seedRun(store, "run_parity_expired_a", now.Add(-42*24*time.Hour), "failed")
	seedRun(store, "run_parity_expired_b", now.Add(-43*24*time.Hour), "failed")
	seedRun(store, "run_parity_running", now.Add(-44*24*time.Hour), "running")

	policy := retentionTestPolicy(30, 1, 2)
	resetMonitorRetentionGate()
	result := store.PruneMonitorRetention(now, policy, true)

	if result.RunsDeleted != 2 {
		t.Fatalf("runs deleted: got=%d, want 2 (keep_runs=2 plus the running run survive)", result.RunsDeleted)
	}
	if result.MetricsDeleted != metricPruneParityExpired {
		t.Fatalf("metrics deleted: got=%d, want %d", result.MetricsDeleted, metricPruneParityExpired)
	}
	for runID, want := range map[string]bool{
		"run_parity_newest":    true,
		"run_parity_second":    true,
		"run_parity_running":   true,
		"run_parity_expired_a": false,
		"run_parity_expired_b": false,
	} {
		if got := monitorRetentionRunExists(t, store, runID); got != want {
			t.Fatalf("run %s exists=%v, want %v", runID, got, want)
		}
	}
	remaining := metricPruneParityKeys(t, store)
	if len(remaining) != 5 {
		t.Fatalf("remaining metric points = %v, want the 5 in-window points", remaining)
	}
	for _, key := range remaining {
		if !strings.HasPrefix(key, "fresh.") {
			t.Fatalf("expected only fresh metric keys to survive, got %q", key)
		}
	}
}

// SF-15 contract: artifacts and metric points have a lifecycle. These tests pin
// the rules in SKILL_FIRST_INSPECTION_SPEC.md 3.5: age windows, the per-schedule
// keep-runs floor, running-run protection, files-before-rows ordering, the
// metric window outliving the artifact window, the forced hourly fallback, and
// the "log and drop the row anyway" failure mode.

// resetMonitorRetentionGate clears the process-wide throttle so one test cannot
// leak its window into the next.
func resetMonitorRetentionGate() {
	monitorRetentionGate.lastMs.Store(0)
	monitorRetentionGate.skipAnnounced.Store(false)
}

func retentionTestPolicy(artifactDays, metricDays, keepRuns int) monitorRetentionPolicy {
	return monitorRetentionPolicy{ArtifactDays: artifactDays, MetricDays: metricDays, KeepRuns: keepRuns}
}

// seedMonitorRetentionRun inserts one run plus an optional legacy on-disk
// artifact directory linked via item.artifact_dir and returns the absolute
// item directory ("" when no artifact was requested).
func seedMonitorRetentionRun(t *testing.T, store *testMongoStore, runID, scheduleID string, startedAtMs int64, status string, withArtifact bool) string {
	t.Helper()
	ctx := context.Background()
	run := monitorRunRecord{
		ID:          runID,
		ScheduleID:  scheduleID,
		TriggerKind: "scheduled",
		TriggeredBy: "retention-test",
		Status:      "running",
		StartedAtMs: startedAtMs,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create run %s: %v", runID, err)
	}
	item := monitorRunItemRecord{
		Cluster:         "local",
		Instance:        "host-retention",
		AssetID:         "inspect-host",
		AssetKind:       "skill",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		Status:          "pass",
	}
	if withArtifact {
		item.ArtifactFormat = "markdown"
		item.ArtifactMarkdown = "### retention " + runID
	}
	run.Status = status
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, nil, nil); err != nil {
		t.Fatalf("persist run %s: %v", runID, err)
	}
	if withArtifact {
		row := readPersistedArtifactRow(t, store, runID)
		relDir, err := monitorArtifactRelativeDir(runID, row.id, startedAtMs)
		if err != nil {
			t.Fatalf("monitorArtifactRelativeDir(%s): %v", runID, err)
		}
		absDir := filepath.Join(store.monitorArtifactRoot(), filepath.FromSlash(relDir))
		if err := os.MkdirAll(absDir, 0o700); err != nil {
			t.Fatalf("mkdir artifact dir %s: %v", absDir, err)
		}
		if err := os.WriteFile(filepath.Join(absDir, "artifact.md"), []byte(item.ArtifactMarkdown), 0o600); err != nil {
			t.Fatalf("write artifact.md: %v", err)
		}
		if _, err := store.Collection("runs").UpdateOne(ctx, bson.D{
			{Key: "kind", Value: "monitor_run_item"},
			{Key: "item.run_id", Value: runID},
			{Key: "item.id", Value: row.id},
		}, bson.D{{Key: "$set", Value: bson.D{
			{Key: "item.artifact_dir", Value: relDir},
		}}}); err != nil {
			t.Fatalf("attach legacy artifact_dir to run %s: %v", runID, err)
		}
		return absDir
	}
	return ""
}

func monitorRetentionRunExists(t *testing.T, store *testMongoStore, runID string) bool {
	t.Helper()
	count, err := store.Collection("runs").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "monitor_run"},
		{Key: "run.id", Value: runID},
	})
	if err != nil {
		t.Fatalf("count run %s: %v", runID, err)
	}
	return count > 0
}

func TestMonitorRetentionArtifactWindowKeepsRecentRuns(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	oldDir := seedMonitorRetentionRun(t, store, "run_ret_old", "sched_ret_a", now.Add(-40*24*time.Hour).UnixMilli(), "success", true)
	recentDir := seedMonitorRetentionRun(t, store, "run_ret_new", "sched_ret_a", now.Add(-2*time.Hour).UnixMilli(), "success", true)

	result := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), true)
	if result.RunsDeleted != 1 || result.DirsRemoved != 1 {
		t.Fatalf("expected the expired run and its directory to go, got %s", result.summary())
	}
	if monitorRetentionRunExists(t, store, "run_ret_old") {
		t.Fatal("expired run must be deleted")
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("expired artifact directory must be removed, stat err=%v", err)
	}
	if !monitorRetentionRunExists(t, store, "run_ret_new") {
		t.Fatal("run inside the window must survive")
	}
	if _, err := os.Stat(recentDir); err != nil {
		t.Fatalf("recent artifact directory must survive: %v", err)
	}
}

func TestMonitorRetentionKeepRunsProtectsScheduleHistory(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	// A schedule that has not run for weeks: every run is outside the window,
	// but the newest two must survive so a woken schedule keeps its history.
	seedMonitorRetentionRun(t, store, "run_ret_keep_newest", "sched_ret_keep", now.Add(-40*24*time.Hour).UnixMilli(), "success", false)
	seedMonitorRetentionRun(t, store, "run_ret_keep_second", "sched_ret_keep", now.Add(-41*24*time.Hour).UnixMilli(), "success", false)
	seedMonitorRetentionRun(t, store, "run_ret_keep_third", "sched_ret_keep", now.Add(-42*24*time.Hour).UnixMilli(), "success", false)
	// Manual runs ("" schedule group) keep their own newest run.
	seedMonitorRetentionRun(t, store, "run_ret_manual", "", now.Add(-45*24*time.Hour).UnixMilli(), "success", false)

	result := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 2), true)
	if result.RunsDeleted != 1 {
		t.Fatalf("only the third-oldest scheduled run may expire, got %s", result.summary())
	}
	for _, keep := range []string{"run_ret_keep_newest", "run_ret_keep_second", "run_ret_manual"} {
		if !monitorRetentionRunExists(t, store, keep) {
			t.Fatalf("run %s must be protected by the keep-runs floor", keep)
		}
	}
	if monitorRetentionRunExists(t, store, "run_ret_keep_third") {
		t.Fatal("the run beyond the keep-runs floor must expire")
	}
}

func TestMonitorRetentionSkipsRunningRuns(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	dir := seedMonitorRetentionRun(t, store, "run_ret_running", "sched_ret_run", now.Add(-40*24*time.Hour).UnixMilli(), "running", true)
	// A newer run takes the keep-runs slot so only the running protection can
	// save the expired one.
	seedMonitorRetentionRun(t, store, "run_ret_running_newer", "sched_ret_run", now.Add(-time.Hour).UnixMilli(), "success", false)

	result := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), true)
	if result.RunsDeleted != 0 {
		t.Fatalf("a running run must never be deleted, got %s", result.summary())
	}
	if !monitorRetentionRunExists(t, store, "run_ret_running") {
		t.Fatal("running run row must survive the scan")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("running run artifacts must survive: %v", err)
	}
}

func TestMonitorRetentionMetricsOutliveArtifactRows(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	collectedAtMs := now.Add(-40 * 24 * time.Hour).UnixMilli()
	seedMonitorRetentionRun(t, store, "run_ret_metrics", "sched_ret_metrics", collectedAtMs, "success", false)
	seedMonitorRetentionRun(t, store, "run_ret_metrics_newer", "sched_ret_metrics", now.Add(-time.Hour).UnixMilli(), "success", false)
	if _, err := store.Collection("observations").InsertOne(context.Background(), buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
		Seq:           1,
		Skill:         "inspect-host",
		Key:           "host.cpu_percent",
		Label:         "host.cpu_percent",
		Unit:          "%",
		Cluster:       "local",
		Instance:      "host-retention",
		CollectedAtMs: collectedAtMs,
		Value:         42.5,
		Status:        "ok",
		RunID:         "run_ret_metrics",
	}, now)); err != nil {
		t.Fatalf("insert metric point: %v", err)
	}

	store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), true)
	if monitorRetentionRunExists(t, store, "run_ret_metrics") {
		t.Fatal("artifact rows must expire after 30 days")
	}
	points, err := store.Collection("observations").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "inspection_metric_point"},
		{Key: "metric.run_id", Value: "run_ret_metrics"},
	})
	if err != nil {
		t.Fatalf("count metric points: %v", err)
	}
	if points != 1 {
		t.Fatalf("metric points must outlive the artifact window (90d), got %d rows", points)
	}
	store.PruneMonitorRetention(now, retentionTestPolicy(30, 30, 1), true)
	points, err = store.Collection("observations").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "inspection_metric_point"},
		{Key: "metric.run_id", Value: "run_ret_metrics"},
	})
	if err != nil {
		t.Fatalf("count metric points after metric window: %v", err)
	}
	if points != 0 {
		t.Fatalf("metric points past the 30d metric window must be deleted, got %d rows", points)
	}
}

func TestMonitorRetentionRemovesFilesBeforeIndexRows(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	dir := seedMonitorRetentionRun(t, store, "run_ret_order", "sched_ret_order", now.Add(-40*24*time.Hour).UnixMilli(), "success", true)
	seedMonitorRetentionRun(t, store, "run_ret_order_newer", "sched_ret_order", now.Add(-time.Hour).UnixMilli(), "success", false)

	result := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), true)
	if result.DirsRemoved != 1 {
		t.Fatalf("the artifact directory must be removed by the same scan, got %s", result.summary())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("artifact directory must be gone, stat err=%v", err)
	}
	// A successful scan may not leave any index document pointing at a directory
	// that no longer exists.
	cursor, err := store.Collection("runs").Find(context.Background(), bson.D{
		{Key: "kind", Value: "monitor_run_item"},
		{Key: "item.artifact_dir", Value: bson.D{{Key: "$exists", Value: true}, {Key: "$ne", Value: ""}}},
	})
	if err != nil {
		t.Fatalf("list artifact rows: %v", err)
	}
	defer cursor.Close(context.Background())
	for cursor.Next(context.Background()) {
		var doc struct {
			Item struct {
				RunID       string `bson:"run_id"`
				ArtifactDir string `bson:"artifact_dir"`
			} `bson:"item"`
		}
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode artifact row: %v", err)
		}
		if _, err := os.Stat(filepath.Join(store.monitorArtifactRoot(), filepath.FromSlash(doc.Item.ArtifactDir))); err != nil {
			t.Fatalf("index row run=%s dir=%s dangles: %v", doc.Item.RunID, doc.Item.ArtifactDir, err)
		}
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("iterate artifact rows: %v", err)
	}
}

func TestMonitorRetentionThrottlesPostRunTriggerButNotFallback(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	seedMonitorRetentionRun(t, store, "run_ret_first", "sched_ret_throttle", now.Add(-40*24*time.Hour).UnixMilli(), "success", false)
	seedMonitorRetentionRun(t, store, "run_ret_throttle_anchor", "sched_ret_throttle", now.Add(-time.Hour).UnixMilli(), "success", false)

	first := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), false)
	if first.SkippedThrottled || first.RunsDeleted != 1 {
		t.Fatalf("the first post-run trigger must scan, got %s", first.summary())
	}

	seedMonitorRetentionRun(t, store, "run_ret_second", "sched_ret_throttle", now.Add(-41*24*time.Hour).UnixMilli(), "success", false)
	second := store.PruneMonitorRetention(now.Add(2*time.Minute), retentionTestPolicy(30, 90, 1), false)
	if !second.SkippedThrottled {
		t.Fatalf("a post-run trigger inside the window must be throttled, got %s", second.summary())
	}
	if !monitorRetentionRunExists(t, store, "run_ret_second") {
		t.Fatal("a throttled scan must not delete anything")
	}

	// The hourly fallback always scans: throttling can never switch cleanup off.
	fallback := store.PruneMonitorRetention(now.Add(3*time.Minute), retentionTestPolicy(30, 90, 1), true)
	if fallback.SkippedThrottled || fallback.RunsDeleted != 1 {
		t.Fatalf("the hourly fallback must ignore the throttle, got %s", fallback.summary())
	}
	// PruneOfflineAgentStatus triggers the forced fallback and must ignore the
	// open throttle window.
	seedMonitorRetentionRun(t, store, "run_ret_third", "sched_ret_throttle", now.Add(-42*24*time.Hour).UnixMilli(), "success", false)
	t.Setenv(monitorArtifactKeepRunsEnv, "1")
	if _, err := store.PruneOfflineAgentStatus(now.Add(4 * time.Minute)); err != nil {
		t.Fatalf("PruneOfflineAgentStatus: %v", err)
	}
	if monitorRetentionRunExists(t, store, "run_ret_third") {
		t.Fatal("PruneOfflineAgentStatus fallback must keep its force=true semantics")
	}
}

// TestMonitorRetentionAnnouncesThrottledDeferralOnce pins the observability
// contract of the throttle: a skipped post-run trigger must say so exactly once
// per window, because otherwise an operator who lowers the retention window and
// watches a run cannot tell "throttled" from "retention is broken".
func TestMonitorRetentionAnnouncesThrottledDeferralOnce(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	seedMonitorRetentionRun(t, store, "run_ret_announce_anchor", "sched_ret_announce", now.Add(-time.Hour).UnixMilli(), "success", false)

	var logs strings.Builder
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)

	ran := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), false)
	if ran.SkippedThrottled {
		t.Fatalf("the first post-run trigger must scan, got %s", ran.summary())
	}
	if strings.Contains(logs.String(), "monitor retention deferred") {
		t.Fatalf("a scan that actually ran must not announce a deferral, got %q", logs.String())
	}

	for i := 1; i <= 3; i++ {
		skip := store.PruneMonitorRetention(now.Add(time.Duration(i)*time.Minute), retentionTestPolicy(30, 90, 1), false)
		if !skip.SkippedThrottled {
			t.Fatalf("attempt %d must be throttled, got %s", i, skip.summary())
		}
		if skip.ThrottledFor <= 0 || skip.ThrottleWindow != agentserver.Timeouts.MonitorRetentionMinInterval {
			t.Fatalf("a throttled skip must explain itself, got for=%s window=%s", skip.ThrottledFor, skip.ThrottleWindow)
		}
	}
	if got := strings.Count(logs.String(), "monitor retention deferred"); got != 1 {
		t.Fatalf("throttled skips must be announced once per window, got %d in %q", got, logs.String())
	}
	if !strings.Contains(logs.String(), "artifacts=30d") || !strings.Contains(logs.String(), "metrics=90d") {
		t.Fatalf("the deferral line must name the pending windows, got %q", logs.String())
	}

	// The hourly fallback re-arms the announcement: the next window explains
	// itself again instead of staying silent for the life of the process.
	forced := store.PruneMonitorRetention(now.Add(20*time.Minute), retentionTestPolicy(30, 90, 1), true)
	if forced.SkippedThrottled {
		t.Fatalf("the fallback always scans, got %s", forced.summary())
	}
	again := store.PruneMonitorRetention(now.Add(21*time.Minute), retentionTestPolicy(30, 90, 1), false)
	if !again.SkippedThrottled {
		t.Fatalf("a trigger inside the new window must be throttled, got %s", again.summary())
	}
	if got := strings.Count(logs.String(), "monitor retention deferred"); got != 2 {
		t.Fatalf("each window must announce its own deferral, got %d in %q", got, logs.String())
	}
}

func TestMonitorRetentionDropsRowsWhenDirectoryRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only directory used to force a removal failure")
	}
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	dir := seedMonitorRetentionRun(t, store, "run_ret_locked", "sched_ret_locked", now.Add(-40*24*time.Hour).UnixMilli(), "success", true)
	seedMonitorRetentionRun(t, store, "run_ret_locked_newer", "sched_ret_locked", now.Add(-time.Hour).UnixMilli(), "success", false)
	// Removing the payload requires write permission on the item directory
	// itself, so a read-only item directory is exactly the "read-only mount"
	// failure the retention path must survive.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod artifact item dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	result := store.PruneMonitorRetention(now, retentionTestPolicy(30, 90, 1), true)
	if result.DirFailures == 0 {
		t.Fatalf("a read-only payload directory must be reported as a failure, got %s", result.summary())
	}
	if monitorRetentionRunExists(t, store, "run_ret_locked") {
		t.Fatal("the index row must be dropped even when the payload directory survives")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the read-only payload must still exist, otherwise the failure was not exercised: %v", err)
	}
}

func TestMonitorRetentionPolicyFromEnv(t *testing.T) {
	defaults := monitorRetentionPolicyFromEnv()
	if defaults.ArtifactDays != defaultMonitorArtifactRetentionDays || defaults.MetricDays != defaultMonitorMetricRetentionDays || defaults.KeepRuns != defaultMonitorArtifactKeepRuns {
		t.Fatalf("unset env must resolve to defaults, got %+v", defaults)
	}
	t.Setenv(monitorArtifactRetentionDaysEnv, "7")
	t.Setenv(monitorMetricRetentionDaysEnv, "180")
	t.Setenv(monitorArtifactKeepRunsEnv, "5")
	overridden := monitorRetentionPolicyFromEnv()
	if overridden.ArtifactDays != 7 || overridden.MetricDays != 180 || overridden.KeepRuns != 5 {
		t.Fatalf("valid overrides must win, got %+v", overridden)
	}
	for name, value := range map[string]string{
		monitorArtifactRetentionDaysEnv: "thirty",
		monitorMetricRetentionDaysEnv:   "0",
		monitorArtifactKeepRunsEnv:      "-3",
	} {
		t.Setenv(name, value)
	}
	invalid := monitorRetentionPolicyFromEnv()
	if invalid.ArtifactDays != defaultMonitorArtifactRetentionDays || invalid.MetricDays != defaultMonitorMetricRetentionDays || invalid.KeepRuns != defaultMonitorArtifactKeepRuns {
		t.Fatalf("invalid overrides must fall back to defaults, got %+v", invalid)
	}
}

func TestMonitorRetentionZeroDaysKeepsEverything(t *testing.T) {
	resetMonitorRetentionGate()
	store := openMonitorArtifactStore(t)
	now := time.Now().UTC()
	dir := seedMonitorRetentionRun(t, store, "run_ret_forever", "sched_ret_forever", now.Add(-400*24*time.Hour).UnixMilli(), "success", true)
	result := store.PruneMonitorRetention(now, retentionTestPolicy(0, 0, 50), true)
	if result.RunsDeleted != 0 || result.MetricsDeleted != 0 || result.DirsRemoved != 0 {
		t.Fatalf("a disabled window must keep everything, got %s", result.summary())
	}
	if !monitorRetentionRunExists(t, store, "run_ret_forever") {
		t.Fatal("disabled retention must not delete the run")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("disabled retention must not delete artifacts: %v", err)
	}
	if !strings.Contains(result.summary(), "throttled=false") {
		t.Fatalf("summary must stay readable, got %q", result.summary())
	}
}
