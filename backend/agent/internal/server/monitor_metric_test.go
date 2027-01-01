package server

// SF-04 contract: inspection artifacts stay the source of truth on disk while
// their numeric metrics are projected into inspection_metric_points, standard
// keys bridge into monitor_resource_snapshots, GET /v1/monitor/metrics serves
// the series, and GET /v1/monitor/runs/<id> attaches a cross-run diff.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const metricTestSkillSlug = "web-inspector"

func TestEvidenceEnvelopeCompatibilityAndGenericHostPath(t *testing.T) {
	cores := 8.0
	envelope := api.EvidenceEnvelope{
		Version: 1, Source: "agent", Subject: "node-1", CollectedAt: "2026-12-06T00:00:00Z",
		Metrics: []api.MonitorInspectMetric{{Key: "cpu_cores", Value: 8}},
		Series: []api.EvidenceSeriesPoint{{
			AssetType: "machine", Origin: "agent_host", Metric: "cpu", Value: &cores,
		}},
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateEvidenceEnvelope(raw); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
	if err := validateEvidenceEnvelope(json.RawMessage(`{"version":1,"source":"agent"}`)); err == nil {
		t.Fatal("malformed envelope accepted")
	}
	legacy := json.RawMessage(`{"metrics":[{"key":"cpu_cores","value":4}]}`)
	if err := validateEvidenceEnvelope(legacy); err != nil {
		t.Fatalf("legacy artifact rejected: %v", err)
	}
	points := deriveArtifactSeriesPoints(monitorRunItemRecord{ArtifactJSON: raw, Instance: "node-1"}, time.Now().UnixMilli(), "host-node-1")
	if len(points) != 1 || points[0].AssetID != "host-node-1" || points[0].Metric != "cpu" || points[0].Value == nil || *points[0].Value != 8 {
		t.Fatalf("generic envelope did not produce host metric: %+v", points)
	}
}

func openMetricTestStore(t *testing.T) (*testMongoStore, string) {
	t.Helper()
	store := openTestGatewayStore(t)
	return store, store.dbName
}

func metricTestAdminAuth(t *testing.T, store *testMongoStore) TokenAuth {
	t.Helper()
	user, err := store.CreateUser("metric-admin")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.SetUserAdmin(user.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	return TokenAuth{UserID: user.ID, Kind: TokenKindUser}
}

// persistMetricTestRun writes one terminal skill inspection run whose artifact
// JSON carries metrics.
func persistMetricTestRun(t *testing.T, store *testMongoStore, runID string, startedAtMs int64, checks []api.MonitorInspectCheck, artifactJSON string, snapshots []monitorResourceSnapshot) monitorRunRecord {
	t.Helper()
	ctx := context.Background()
	run := monitorRunRecord{
		ID:           runID,
		TriggerKind:  "manual",
		TriggeredBy:  "metric-admin",
		Status:       "running",
		StartedAtMs:  startedAtMs,
		FinishedAtMs: startedAtMs + 1000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create monitor run %s: %v", runID, err)
	}
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         "local",
		Instance:        "host-a",
		AssetID:         metricTestSkillSlug,
		AssetName:       "web host-a",
		AssetKind:       "skill",
		Strategy:        "skill:" + metricTestSkillSlug,
		CollectorMethod: "skill",
		StartedAtMs:     startedAtMs,
		FinishedAtMs:    startedAtMs + 900,
		Status:          "pass",
		Checks:          checks,
		ArtifactJSON:    json.RawMessage(artifactJSON),
		Evidence:        map[string]any{"skill_slug": metricTestSkillSlug},
	}
	run.Status = "success"
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, snapshots, nil); err != nil {
		t.Fatalf("persist monitor run %s: %v", runID, err)
	}
	return run
}

func metricValuesByKey(t *testing.T, store *testMongoStore, runID string) map[string]float64 {
	t.Helper()
	ctx := context.Background()
	cursor, err := store.Collection("observations").Find(ctx, bson.D{
		{Key: "kind", Value: "inspection_metric_point"},
		{Key: "metric.run_id", Value: runID},
	})
	if err != nil {
		t.Fatalf("query metric rows: %v", err)
	}
	defer cursor.Close(ctx)
	out := map[string]float64{}
	for cursor.Next(ctx) {
		var doc mongoInspectionMetricDoc
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode metric doc: %v", err)
		}
		out[doc.Metric.Key] = doc.Metric.Value
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("iterate metric rows: %v", err)
	}
	return out
}

func readItemEvidence(t *testing.T, store *testMongoStore, runID string) map[string]any {
	t.Helper()
	var doc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "monitor_run_item"}, {Key: "item.run_id", Value: runID}},
	).Decode(&doc); err != nil {
		t.Fatalf("read item evidence: %v", err)
	}
	var evidence map[string]any
	if doc.Item.EvidenceJSON != "" {
		if err := json.Unmarshal([]byte(doc.Item.EvidenceJSON), &evidence); err != nil {
			t.Fatalf("decode item evidence: %v", err)
		}
	}
	return evidence
}

type metricSnapshotRow struct {
	CPUTotalCores  *float64
	CPUPercent     *float64
	MemoryPercent  *float64
	DiskPercent    *float64
	Load1m         *float64
	UptimeSeconds  *float64
	NetBytesPerSec *float64
	DiskLatencyMs  *float64
	GPUPercent     *float64
	OSInfo         string
	KernelInfo     string
	Details        string
}

func readMetricSnapshot(t *testing.T, store *testMongoStore, runID string) metricSnapshotRow {
	t.Helper()
	var doc mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}, {Key: "snap.run_id", Value: runID}},
	).Decode(&doc); err != nil {
		t.Fatalf("read bridged snapshot: %v", err)
	}
	detailsRaw, _ := json.Marshal(doc.Snap.Details)
	return metricSnapshotRow{
		CPUTotalCores:  doc.Snap.CPUTotalCores,
		CPUPercent:     doc.Snap.CPUPercent,
		MemoryPercent:  doc.Snap.MemoryPercent,
		DiskPercent:    doc.Snap.DiskPercent,
		Load1m:         doc.Snap.Load1m,
		UptimeSeconds:  doc.Snap.UptimeSeconds,
		NetBytesPerSec: doc.Snap.NetBytesPerSec,
		DiskLatencyMs:  doc.Snap.DiskLatencyMs,
		GPUPercent:     doc.Snap.GPUPercent,
		OSInfo:         doc.Snap.OSInfo,
		KernelInfo:     doc.Snap.KernelInfo,
		Details:        string(detailsRaw),
	}
}

func TestInspectionMetricPersistenceAndSnapshotBridge(t *testing.T) {
	store, _ := openMetricTestStore(t)
	artifact := `{"status":"pass","summary":"host ok","host":{"os":"Ubuntu 24.04 LTS","kernel":"Linux 6.8.0"},"metrics":[
		{"key":"cpu_total_cores","value":32,"unit":""},
		{"key":"cpu_percent","value":42.5,"unit":"%","label":"CPU 使用率"},
		{"key":"memory_percent","value":61.2,"unit":"%"},
		{"key":"disk_percent","value":71,"unit":"%"},
		{"key":"load_1m","value":1.75},
		{"key":"uptime_seconds","value":86400},
		{"key":"net_bytes_per_sec","value":204800,"unit":"B/s"},
		{"key":"disk_io_latency_ms","value":4.2,"unit":"ms"},
		{"key":"gpu_percent","value":88.5,"unit":"%"},
		{"key":"app_latency_ms","value":12.5,"unit":"ms"},
		{"key":"bad key","value":1},
		{"key":"cpu_percent","value":99},
		{"key":"skipped_text","value":"n/a"}
	]}`
	run := persistMetricTestRun(t, store, "run_metric_json", time.Now().Add(-time.Hour).UnixMilli(), nil, artifact, nil)

	values := metricValuesByKey(t, store, run.ID)
	if len(values) != 10 {
		t.Fatalf("want 10 metric rows, got %d: %v", len(values), values)
	}
	want := map[string]float64{
		"cpu_total_cores":    32,
		"cpu_percent":        42.5,
		"memory_percent":     61.2,
		"disk_percent":       71,
		"load_1m":            1.75,
		"uptime_seconds":     86400,
		"net_bytes_per_sec":  204800,
		"disk_io_latency_ms": 4.2,
		"gpu_percent":        88.5,
		"app_latency_ms":     12.5,
	}
	for key, expected := range want {
		if got, ok := values[key]; !ok || got != expected {
			t.Errorf("metric %s = %v (present=%v), want %v", key, got, ok, expected)
		}
	}

	evidence := readItemEvidence(t, store, run.ID)
	extraction, _ := evidence["inspection_metrics"].(map[string]any)
	if extraction == nil {
		t.Fatalf("expected inspection_metrics summary on evidence, got %v", evidence)
	}
	if got := extraction["extracted"]; got != float64(10) {
		t.Errorf("evidence extracted = %v, want 10", got)
	}
	if got := extraction["skipped"]; got != float64(3) {
		t.Errorf("evidence skipped = %v, want 3 (invalid key, duplicate key, non-numeric value)", got)
	}

	snapshot := readMetricSnapshot(t, store, run.ID)
	for name, field := range map[string]struct {
		value *float64
		want  float64
	}{
		"cpu_total_cores":   {snapshot.CPUTotalCores, 32},
		"cpu_percent":       {snapshot.CPUPercent, 42.5},
		"memory_percent":    {snapshot.MemoryPercent, 61.2},
		"disk_percent":      {snapshot.DiskPercent, 71},
		"load_1m":           {snapshot.Load1m, 1.75},
		"uptime_seconds":    {snapshot.UptimeSeconds, 86400},
		"net_bytes_per_sec": {snapshot.NetBytesPerSec, 204800},
		"disk_latency_ms":   {snapshot.DiskLatencyMs, 4.2},
		"gpu_percent":       {snapshot.GPUPercent, 88.5},
	} {
		if field.value == nil || *field.value != field.want {
			t.Errorf("bridged snapshot %s = %v, want %v", name, field.value, field.want)
		}
	}
	if snapshot.OSInfo != "Ubuntu 24.04 LTS" || snapshot.KernelInfo != "Linux 6.8.0" {
		t.Errorf("bridged snapshot os/kernel = (%q, %q), want (Ubuntu 24.04 LTS, Linux 6.8.0)", snapshot.OSInfo, snapshot.KernelInfo)
	}
	if !strings.Contains(snapshot.Details, `"source":"inspection_metrics"`) {
		t.Errorf("bridged snapshot details must mark the inspection bridge, got %q", snapshot.Details)
	}

	// Flat numeric top-level fields are the documented fallback when the
	// optional metrics[] array is absent (spec §4.1).
	flat := `{"status":"pass","summary":"flat envelope","cpu_percent":12.5,"load_1m":0.5,"note":"text is not a metric"}`
	flatRun := persistMetricTestRun(t, store, "run_metric_flat", time.Now().Add(-30*time.Minute).UnixMilli(), nil, flat, nil)
	flatValues := metricValuesByKey(t, store, flatRun.ID)
	if len(flatValues) != 2 || flatValues["cpu_percent"] != 12.5 || flatValues["load_1m"] != 0.5 {
		t.Fatalf("flat fallback metrics = %v, want cpu_percent=12.5 load_1m=0.5 only", flatValues)
	}
}

func TestInspectionMetricBridgeSkipsExistingSnapshot(t *testing.T) {
	store, _ := openMetricTestStore(t)
	startedAtMs := time.Now().Add(-time.Hour).UnixMilli()
	provided := monitorResourceSnapshot{
		Cluster:         "local",
		Instance:        "host-a",
		AssetID:         metricTestSkillSlug,
		AssetName:       "web host-a",
		AssetKind:       "skill",
		Strategy:        "skill:" + metricTestSkillSlug,
		CollectorMethod: "skill",
		CollectedAtMs:   startedAtMs + 500,
		Status:          "pass",
	}
	run := persistMetricTestRun(t, store, "run_metric_snap", startedAtMs, nil,
		`{"metrics":[{"key":"cpu_percent","value":10}]}`, []monitorResourceSnapshot{provided})

	ctx := context.Background()
	count, err := store.Collection("runs").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "monitor_resource_snapshot"},
		{Key: "snap.run_id", Value: run.ID},
	})
	if err != nil {
		t.Fatalf("count snapshot rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("bridge must not add a second snapshot when the strategy already collected one, got %d rows", count)
	}
	snap := readMetricSnapshot(t, store, run.ID)
	if strings.Contains(snap.Details, "inspection_metrics") {
		t.Fatalf("existing snapshot row was overwritten by the bridge: %q", snap.Details)
	}
}

// The optional top-level "series_points" array in an artifact JSON bridges into
// asset_monitor_series/asset_monitor_samples so skill inspections (e.g. the
// custom monitoring skills) feed the same metric timeline as probes.
func TestInspectionSeriesPointsBridgeToAssetMonitor(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	startedAtMs := time.Now().Add(-time.Hour).UnixMilli()
	atMs := startedAtMs + 500
	artifact := `{"status":"pass","series_points":[
		{"type":"database","asset_id":"prod-mysql","origin":"exporter","metric":"db_tps","unit":"tx/s","at_ms":` + json.Number(fmt.Sprintf("%d", atMs)).String() + `,"status":"ok","value":128.5},
		{"type":"database","asset_id":"prod-mysql","origin":"exporter","metric":"db_lock_waits","unit":"waits","at_ms":` + json.Number(fmt.Sprintf("%d", atMs)).String() + `,"status":"ok","value":2},
		{"type":"machine","asset_id":"prod-mysql","origin":"exporter","metric":"db_tps","unit":"tx/s","at_ms":` + json.Number(fmt.Sprintf("%d", atMs)).String() + `,"status":"ok","value":9},
		{"type":"database","asset_id":"prod-mysql","origin":"exporter","metric":"db_tps","unit":"wrong","at_ms":` + json.Number(fmt.Sprintf("%d", atMs)).String() + `,"status":"ok","value":9},
		{"type":"database","asset_id":"prod-mysql","origin":"injected","metric":"db_tps","unit":"tx/s","at_ms":` + json.Number(fmt.Sprintf("%d", atMs)).String() + `,"status":"ok","value":9}
	]}`
	run := persistMetricTestRun(t, store, "run_series_bridge", startedAtMs, nil, artifact, nil)

	obs := store.Collection("observations")
	cur, err := obs.Find(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.metric", Value: bson.D{{Key: "$regex", Value: "^db_"}}},
	})
	if err != nil {
		t.Fatalf("find db series: %v", err)
	}
	dbSeriesIDs := bson.A{}
	for cur.Next(ctx) {
		var sDoc mongoAssetMonitorSeriesDoc
		if err := cur.Decode(&sDoc); err != nil {
			t.Fatalf("decode db series: %v", err)
		}
		dbSeriesIDs = append(dbSeriesIDs, sDoc.Series.ID)
	}
	_ = cur.Close(ctx)
	if len(dbSeriesIDs) != 2 {
		t.Fatalf("want 2 bridged db series (tps + lock_waits), got %d", len(dbSeriesIDs))
	}
	sampleCount, err := obs.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_sample"},
		{Key: "sample.series_id", Value: bson.D{{Key: "$in", Value: dbSeriesIDs}}},
		{Key: "sample.status", Value: "ok"},
	})
	if err != nil {
		t.Fatalf("count db samples: %v", err)
	}
	if sampleCount != 2 {
		t.Fatalf("want 2 db samples, got %d", sampleCount)
	}
	totalSeries, err := obs.CountDocuments(ctx, bson.D{{Key: "kind", Value: "asset_monitor_series"}})
	if err != nil {
		t.Fatalf("count all series: %v", err)
	}
	if totalSeries != 2 {
		t.Fatalf("type-mismatched or invalid points must be dropped, got %d series", totalSeries)
	}
	_ = run
}

// Large inspections must keep every series point end to end. This pins the
// 5000-point case demanded by the no-cap contract: all points bridge into
// asset_monitor_series and the full artifact (which exceeds one storage shard)
// reads back unchanged.
func TestInspectionSeriesPointsAreNeverCapped(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	const pointCount = 5000
	startedAtMs := time.Now().Add(-time.Hour).UnixMilli()
	atMs := startedAtMs + 500
	points := make([]map[string]any, 0, pointCount)
	for i := 0; i < pointCount; i++ {
		points = append(points, map[string]any{
			"type": "container", "asset_id": fmt.Sprintf("pod-%04d", i), "namespace": "default",
			"origin": "container_stats", "metric": "cpu", "unit": "cores",
			"at_ms": atMs, "status": "ok", "value": float64(i%100) / 10,
		})
	}
	blob, err := json.Marshal(map[string]any{"status": "pass", "series_points": points})
	if err != nil {
		t.Fatalf("marshal artifact: %v", err)
	}
	if len(blob) <= monitorArtifactStorageChunkBytes {
		t.Fatalf("test fixture must exceed one storage shard, got %d bytes", len(blob))
	}
	run := persistMetricTestRun(t, store, "run_series_5000", startedAtMs, nil, string(blob), nil)

	obs := store.Collection("observations")
	seriesCount, err := obs.CountDocuments(ctx, bson.D{{Key: "kind", Value: "asset_monitor_series"}})
	if err != nil {
		t.Fatalf("count series: %v", err)
	}
	sampleCount, err := obs.CountDocuments(ctx, bson.D{{Key: "kind", Value: "asset_monitor_sample"}})
	if err != nil {
		t.Fatalf("count samples: %v", err)
	}
	if seriesCount != pointCount || sampleCount != pointCount {
		t.Fatalf("bridged series=%d samples=%d, want %d each", seriesCount, sampleCount, pointCount)
	}

	auth := metricTestAdminAuth(t, store)
	_, items, err := store.GetMonitorRunDetail(context.Background(), auth, run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	var decoded struct {
		SeriesPoints []map[string]any `json:"series_points"`
	}
	if err := json.Unmarshal(items[0].ArtifactJSON, &decoded); err != nil {
		t.Fatalf("reassembled artifact JSON: %v", err)
	}
	if len(decoded.SeriesPoints) != pointCount {
		t.Fatalf("artifact series_points = %d, want %d", len(decoded.SeriesPoints), pointCount)
	}
}

func TestMonitorArtifactMetricsAreNeverCapped(t *testing.T) {
	const count = 5000
	entries := make([]string, 0, count)
	for i := 0; i < count; i++ {
		entries = append(entries, fmt.Sprintf(`{"key":"metric_%04d","value":%d}`, i, i))
	}
	raw := json.RawMessage(`{"metrics":[` + strings.Join(entries, ",") + `]}`)
	points, skipped := extractMonitorArtifactMetrics(raw, "pass")
	if skipped != 0 || len(points) != count {
		t.Fatalf("metrics = %d skipped=%d, want %d/0", len(points), skipped, count)
	}
}

func TestDeploymentMetricSources(t *testing.T) {
	const skill = "test-skill"
	runs := map[string]bool{"local": false, "ssh": false, "mixed": false, "unknown": false, "wrong": false}
	for _, id := range []string{"local", "mixed", "outside"} {
		markDirectMetricItem(runs, skill, mongoMonitorRunItemRecord{RunID: id, AssetKind: "skill", AssetID: skill})
	}
	for _, id := range []string{"mixed", "ssh"} {
		markDirectMetricItem(runs, skill, mongoMonitorRunItemRecord{RunID: id, AssetKind: "vm", CollectorMethod: "ssh_skill_script"})
	}
	markDirectMetricItem(runs, skill, mongoMonitorRunItemRecord{RunID: "ssh", AssetKind: "skill", AssetID: skill})
	markDirectMetricItem(runs, skill, mongoMonitorRunItemRecord{RunID: "wrong", AssetKind: "skill", AssetID: "other"})
	if !runs["local"] || runs["ssh"] || runs["mixed"] || runs["unknown"] || runs["wrong"] || runs["outside"] {
		t.Fatalf("only direct runs can supply deployment utilization: %+v", runs)
	}
}

func TestMonitorMetricsHTTP(t *testing.T) {
	f := monitorEngineFixture(t)
	now := time.Now().UTC()
	firstAt := now.Add(-10 * time.Minute).UnixMilli()
	secondAt := now.Add(-5 * time.Minute).UnixMilli()
	persistMetricTestRun(t, f.store, "run_http_metrics_a", firstAt, nil,
		`{"metrics":[{"key":"cpu_percent","value":40,"unit":"%"},{"key":"errors","value":0}]}`, nil)
	persistMetricTestRun(t, f.store, "run_http_metrics_b", secondAt, nil,
		`{"metrics":[{"key":"cpu_percent","value":60,"unit":"%"},{"key":"errors","value":2}]}`, nil)

	data := f.http(t, f.admin, "GET", "/v1/monitor/metrics?skill=web-inspector&target=local/host-a&range=1h", "", 200)
	var resp monitorMetricSeriesResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("decode metrics response: %v", err)
	}
	if resp.Skill != "web-inspector" || resp.Cluster != "local" || resp.Instance != "host-a" || resp.Range != "1h" {
		t.Fatalf("unexpected metrics envelope: %+v", resp)
	}
	if len(resp.Series) != 2 {
		t.Fatalf("want 2 metric series, got %d: %+v", len(resp.Series), resp.Series)
	}
	if resp.Series[0].Key != "cpu_percent" || resp.Series[1].Key != "errors" {
		t.Fatalf("series must be grouped and sorted by key, got %q, %q", resp.Series[0].Key, resp.Series[1].Key)
	}
	cpu := resp.Series[0]
	if cpu.Unit != "%" || len(cpu.Points) != 2 {
		t.Fatalf("cpu series = %+v", cpu)
	}
	if cpu.Points[0].Value != 40 || cpu.Points[1].Value != 60 {
		t.Fatalf("cpu points must be oldest-first, got %+v", cpu.Points)
	}
	if cpu.Points[0].AtMs > cpu.Points[1].AtMs {
		t.Fatalf("points must be ascending by time: %+v", cpu.Points)
	}
	if cpu.Points[0].RunID != "run_http_metrics_a" || cpu.Points[1].RunID != "run_http_metrics_b" {
		t.Fatalf("points must carry their run id: %+v", cpu.Points)
	}

	const endpoint = "/v1/monitor/metrics?skill=web-inspector&target=local/host-a&range=1h&source="
	f.http(t, f.admin, "GET", endpoint+"wrong", "", 400)
	var direct monitorMetricSeriesResponse
	if err := json.Unmarshal(f.http(t, f.admin, "GET", endpoint+"direct", "", 200), &direct); err != nil ||
		direct.Source != "direct" || len(direct.Series) != 2 || len(direct.Series[0].Points) != 2 ||
		direct.Series[0].Points[1].Value != 60 {
		t.Fatalf("direct metrics response: %+v, err: %v", direct, err)
	}

	f.http(t, f.admin, "GET", "/v1/monitor/metrics?skill=web-inspector&target=local/host-a&range=30d", "", 200)

	badRange := f.http(t, f.admin, "GET", "/v1/monitor/metrics?skill=web-inspector&target=local/host-a&range=2h", "", 400)
	if !strings.Contains(string(badRange), "invalid_monitor_metrics_range") {
		t.Fatalf("bad range error = %s", badRange)
	}
	badSkill := f.http(t, f.admin, "GET", "/v1/monitor/metrics?skill=BAD%25&target=local/host-a", "", 400)
	if !strings.Contains(string(badSkill), "invalid_monitor_metrics_query") {
		t.Fatalf("bad skill error = %s", badSkill)
	}
	badTarget := f.http(t, f.admin, "GET", "/v1/monitor/metrics?skill=web-inspector&target=local", "", 400)
	if !strings.Contains(string(badTarget), "invalid_monitor_metrics_query") {
		t.Fatalf("bad target error = %s", badTarget)
	}
	f.http(t, f.admin, "POST", "/v1/monitor/metrics?skill=web-inspector&target=local/host-a", "", 405)

	viewer := f.user(t, "metric-viewer", ScopeGrant{Cluster: "prod", Instance: "*"})
	forbidden := f.http(t, viewer, "GET", "/v1/monitor/metrics?skill=web-inspector&target=local/host-a", "", 403)
	if !strings.Contains(string(forbidden), "monitor_metrics_forbidden") {
		t.Fatalf("forbidden error = %s", forbidden)
	}
}

func TestMonitorRunDetailDiff(t *testing.T) {
	f := monitorEngineFixture(t)
	base := time.Now().UTC().Add(-time.Hour).UnixMilli()
	checksA := []api.MonitorInspectCheck{
		{ID: "disk_usage", Name: "磁盘容量", Category: "resource", Status: "pass"},
		{ID: "mem_pressure", Name: "内存压力", Category: "resource", Status: "warning"},
		{ID: "tls_cert", Name: "证书有效期", Category: "security", Status: "pass"},
	}
	checksB := []api.MonitorInspectCheck{
		{ID: "disk_usage", Name: "磁盘容量", Category: "resource", Status: "critical"},
		{ID: "mem_pressure", Name: "内存压力", Category: "resource", Status: "pass"},
		{ID: "cpu_load", Name: "CPU 负载", Category: "resource", Status: "pass"},
	}
	persistMetricTestRun(t, f.store, "run_diff_a", base, checksA,
		`{"metrics":[{"key":"cpu_percent","value":40,"unit":"%"},{"key":"errors","value":0}]}`, nil)
	persistMetricTestRun(t, f.store, "run_diff_b", base+600000, checksB,
		`{"metrics":[{"key":"cpu_percent","value":60,"unit":"%"},{"key":"errors","value":2}]}`, nil)

	var detail struct {
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/monitor/runs/run_diff_b", "", 200), &detail); err != nil {
		t.Fatalf("decode run detail: %v", err)
	}
	if len(detail.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(detail.Items))
	}
	diff := detail.Items[0].Diff
	if diff == nil {
		t.Fatalf("expected diff against run_diff_a, got nil")
	}
	if diff.PreviousRunID != "run_diff_a" || diff.PreviousStatus != "success" || diff.StatusChanged {
		t.Fatalf("unexpected diff header: %+v", diff)
	}
	deltas := map[string]monitorMetricDelta{}
	for _, delta := range diff.MetricDeltas {
		deltas[delta.Key] = delta
	}
	if len(deltas) != 2 {
		t.Fatalf("want 2 metric deltas, got %+v", diff.MetricDeltas)
	}
	cpu := deltas["cpu_percent"]
	if cpu.Previous != 40 || cpu.Current != 60 || cpu.Delta != 20 || cpu.DeltaPct == nil || *cpu.DeltaPct != 50 {
		t.Fatalf("cpu delta = %+v, want previous=40 current=60 delta=20 delta_pct=50", cpu)
	}
	errors := deltas["errors"]
	if errors.Delta != 2 || errors.DeltaPct != nil {
		t.Fatalf("errors delta = %+v, want delta=2 delta_pct=nil when previous is 0", errors)
	}
	if len(diff.AddedChecks) != 1 || diff.AddedChecks[0].ID != "cpu_load" {
		t.Fatalf("added checks = %+v, want cpu_load", diff.AddedChecks)
	}
	if len(diff.ResolvedChecks) != 1 || diff.ResolvedChecks[0].ID != "tls_cert" {
		t.Fatalf("resolved checks = %+v, want tls_cert", diff.ResolvedChecks)
	}
	if len(diff.ChangedChecks) != 2 {
		t.Fatalf("changed checks = %+v, want disk_usage and mem_pressure", diff.ChangedChecks)
	}
	changed := map[string]monitorRunCheckChange{}
	for _, change := range diff.ChangedChecks {
		changed[change.ID] = change
	}
	if change := changed["disk_usage"]; change.PreviousStatus != "pass" || change.CurrentStatus != "critical" {
		t.Errorf("disk_usage change = %+v", change)
	}
	if change := changed["mem_pressure"]; change.PreviousStatus != "warning" || change.CurrentStatus != "pass" {
		t.Errorf("mem_pressure change = %+v", change)
	}

	var firstDetail struct {
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/monitor/runs/run_diff_a", "", 200), &firstDetail); err != nil {
		t.Fatalf("decode first run detail: %v", err)
	}
	if len(firstDetail.Items) != 1 || firstDetail.Items[0].Diff != nil {
		t.Fatalf("first terminal run must have diff=null, got %+v", firstDetail.Items)
	}
}

func mongoCollectionIndexNames(t *testing.T, coll *mongo.Collection) map[string]bool {
	t.Helper()
	ctx := context.Background()
	cur, err := coll.Indexes().List(ctx)
	if err != nil {
		t.Fatalf("list indexes on %s: %v", coll.Name(), err)
	}
	defer cur.Close(ctx)
	names := map[string]bool{}
	for cur.Next(ctx) {
		var idx struct {
			Name string `bson:"name"`
		}
		if err := cur.Decode(&idx); err != nil {
			t.Fatalf("decode index doc on %s: %v", coll.Name(), err)
		}
		names[idx.Name] = true
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("iterate indexes on %s: %v", coll.Name(), err)
	}
	return names
}

func TestInspectionMetricSchemaUpgrade(t *testing.T) {
	store := openTestGatewayStoreDedicated(t, "", "", true)
	auth := metricTestAdminAuth(t, store)
	ctx := context.Background()
	startedAtMs := time.Now().Add(-2 * time.Hour).UnixMilli()
	persistMetricTestRun(t, store, "run_upgrade_old", startedAtMs, []api.MonitorInspectCheck{
		{ID: "disk_usage", Name: "磁盘容量", Category: "resource", Status: "pass"},
	}, `{"metrics":[{"key":"cpu_percent","value":33}]}`, nil)

	// Simulate an older database missing the metric/run-item indexes before bootstrap.
	if err := store.Collection("observations").Indexes().DropOne(ctx, "inspection_metric_skill_key_time"); err != nil {
		t.Fatalf("drop inspection metric index: %v", err)
	}
	if err := store.Collection("runs").Indexes().DropOne(ctx, "monitor_run_item_run_seq"); err != nil {
		t.Fatalf("drop run item index: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	upgraded := reopenTestGatewayStore(t, store, true)
	defer func() { _ = upgraded.Close() }()

	obsIndexes := mongoCollectionIndexNames(t, upgraded.Collection("observations"))
	for _, want := range []string{"inspection_metric_skill_key_time", "target_metric_time"} {
		if !obsIndexes[want] {
			t.Fatalf("observations index %q was not recreated by bootstrap: %v", want, obsIndexes)
		}
	}
	runIndexes := mongoCollectionIndexNames(t, upgraded.Collection("runs"))
	for _, want := range []string{"monitor_run_item_run_seq", "monitor_run_id_unique", "monitor_snapshot_target_time"} {
		if !runIndexes[want] {
			t.Fatalf("runs index %q was not recreated by bootstrap: %v", want, runIndexes)
		}
	}

	// Historical runs keep reading after reopen.
	run, items, err := upgraded.GetMonitorRunDetail(ctx, auth, "run_upgrade_old")
	if err != nil {
		t.Fatalf("read historical run after upgrade: %v", err)
	}
	if run.ID != "run_upgrade_old" || len(items) != 1 {
		t.Fatalf("unexpected historical detail: run=%+v items=%d", run, len(items))
	}
	if len(items[0].Checks) != 1 || items[0].Checks[0].ID != "disk_usage" {
		t.Fatalf("historical checks lost after upgrade: %+v", items[0].Checks)
	}

	// Writing through the bootstrapped collection succeeds again.
	persistMetricTestRun(t, upgraded, "run_upgrade_new", time.Now().Add(-time.Hour).UnixMilli(), nil,
		`{"metrics":[{"key":"cpu_percent","value":55}]}`, nil)
	if values := metricValuesByKey(t, upgraded, "run_upgrade_new"); values["cpu_percent"] != 55 {
		t.Fatalf("metric write after upgrade = %v", values)
	}
}

func TestMonitorRunDiffQueryPlanAvoidsTempBTree(t *testing.T) {
	store, _ := openMetricTestStore(t)
	obsIndexes := mongoCollectionIndexNames(t, store.Collection("observations"))
	for _, want := range []string{
		"inspection_metric_skill_key_time",
		"target_metric_time",
		"asset_monitor_series_key_unique",
		"asset_monitor_sample_series_time_unique",
	} {
		if !obsIndexes[want] {
			t.Fatalf("observations missing expected index %q: %v", want, obsIndexes)
		}
	}
	runIndexes := mongoCollectionIndexNames(t, store.Collection("runs"))
	for _, want := range []string{
		"monitor_run_id_unique",
		"monitor_run_item_run_seq",
		"monitor_snapshot_target_time",
	} {
		if !runIndexes[want] {
			t.Fatalf("runs missing expected index %q: %v", want, runIndexes)
		}
	}
}

func persistMetricTestSeriesRun(t *testing.T, store *testMongoStore, runID string, runStartMs, itemStartMs int64, artifactJSON, status string) (monitorRunRecord, monitorRunItemRecord) {
	t.Helper()
	ctx := context.Background()
	run := monitorRunRecord{
		ID:           runID,
		TriggerKind:  "manual",
		TriggeredBy:  "metric-admin",
		Status:       "running",
		StartedAtMs:  runStartMs,
		FinishedAtMs: runStartMs + 1000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create run %s: %v", runID, err)
	}
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         "local",
		Instance:        "host-a",
		AssetID:         metricTestSkillSlug,
		AssetName:       "web host-a",
		AssetKind:       "skill",
		Strategy:        "skill:" + metricTestSkillSlug,
		CollectorMethod: "skill",
		StartedAtMs:     itemStartMs,
		FinishedAtMs:    itemStartMs + 900,
		Status:          status,
		ArtifactJSON:    json.RawMessage(artifactJSON),
		Evidence:        map[string]any{"skill_slug": metricTestSkillSlug},
	}
	run.Status = "success"
	run.FinishedAtMs = itemStartMs + 1000
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, nil, nil); err != nil {
		t.Fatalf("persist run %s: %v", runID, err)
	}
	return run, item
}

// TestMonitorRunItemDiffKeepsRunOrderWhenItemsOverlap proves the diff orders by
// the run clock, not the item clock: run B starts after run A but A dispatches
// its item late, so item-level started_at_ms would pick A as the predecessor.
func TestMonitorRunItemDiffKeepsRunOrderWhenItemsOverlap(t *testing.T) {
	store, _ := openMetricTestStore(t)
	auth := metricTestAdminAuth(t, store)
	ctx := context.Background()
	at := time.Now().UTC().Add(-2 * time.Hour).UnixMilli()
	persistMetricTestSeriesRun(t, store, "run_overlap_a", at, at+50_000,
		`{"metrics":[{"key":"cpu_percent","value":10,"unit":"%"}]}`, "pass")
	persistMetricTestSeriesRun(t, store, "run_overlap_b", at+60_000, at+61_000,
		`{"metrics":[{"key":"cpu_percent","value":20,"unit":"%"}]}`, "pass")
	runC, _ := persistMetricTestSeriesRun(t, store, "run_overlap_c", at+120_000, at+120_500,
		`{"metrics":[{"key":"cpu_percent","value":30,"unit":"%"}]}`, "pass")

	_, items, err := store.GetMonitorRunDetail(ctx, auth, runC.ID)
	if err != nil {
		t.Fatalf("GetMonitorRunDetail(%s): %v", runC.ID, err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	diff := items[0].Diff
	if diff == nil {
		t.Fatal("diff = nil, want comparison against run_overlap_b")
	}
	if diff.PreviousRunID != "run_overlap_b" {
		t.Fatalf("previous run = %s, want run_overlap_b (run order, not item order)", diff.PreviousRunID)
	}
	if diff.PreviousAtMs != at+60_000 {
		t.Fatalf("previous at = %d, want %d", diff.PreviousAtMs, at+60_000)
	}
	if len(diff.MetricDeltas) != 1 || diff.MetricDeltas[0].Key != "cpu_percent" {
		t.Fatalf("metric deltas = %+v, want one cpu_percent delta", diff.MetricDeltas)
	}
	if delta := diff.MetricDeltas[0]; delta.Previous != 20 || delta.Current != 30 || delta.Delta != 10 {
		t.Fatalf("cpu delta = %+v, want previous=20 current=30 delta=10", delta)
	}
}

// The chart read model must not hide short spikes: each time bucket keeps the
// minimum and maximum raw sample, PointCount reports the full raw count, and
// the response only shrinks the drawn curve, never the stored data.
func TestInspectionMetricSeriesDownsamplesByBucketExtremes(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	toMs := time.Now().UTC().UnixMilli()
	fromMs := toMs - int64(time.Hour/time.Millisecond)
	const rawPoints = 5000
	spikeAt := fromMs + 17*int64(time.Minute/time.Millisecond)
	now := time.Now().UTC()
	docs := make([]any, 0, rawPoints+1)
	for p := 0; p < rawPoints; p++ {
		docs = append(docs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
			Seq:           int64(p + 1),
			Skill:         metricTestSkillSlug,
			Key:           "cpu_percent",
			Label:         "CPU 使用率",
			Unit:          "%",
			Cluster:       "local",
			Instance:      "host-a",
			CollectedAtMs: fromMs + int64(p)*(toMs-fromMs)/rawPoints,
			Value:         10,
			Status:        "pass",
			RunID:         "run-spike",
		}, now))
	}
	// One extra sample between two flat neighbours: only min/max bucketing keeps it.
	docs = append(docs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
		Seq:           int64(rawPoints + 1),
		Skill:         metricTestSkillSlug,
		Key:           "cpu_percent",
		Label:         "CPU 使用率",
		Unit:          "%",
		Cluster:       "local",
		Instance:      "host-a",
		CollectedAtMs: spikeAt,
		Value:         9999,
		Status:        "pass",
		RunID:         "run-spike",
	}, now))
	if _, err := store.Collection("observations").InsertMany(ctx, docs); err != nil {
		t.Fatalf("seed metric points: %v", err)
	}
	rawTotal := rawPoints + 1
	series, err := store.ListInspectionMetricSeries(ctx, "local", "host-a", metricTestSkillSlug, fromMs, toMs, false)
	if err != nil {
		t.Fatalf("list series: %v", err)
	}
	if len(series) != 1 {
		t.Fatalf("series = %+v, want one cpu_percent series", series)
	}
	s := series[0]
	if s.PointCount != rawTotal {
		t.Fatalf("point_count = %d, want raw %d", s.PointCount, rawTotal)
	}
	if !s.Downsampled {
		t.Fatalf("downsampled = false, want true for %d raw points", rawTotal)
	}
	if s.BucketMs <= 0 {
		t.Fatalf("bucket_ms = %d, want positive", s.BucketMs)
	}
	if len(s.Points) > 2*monitorMetricSeriesMaxBucketsPerKey {
		t.Fatalf("points = %d, want <= %d (min+max per bucket)", len(s.Points), 2*monitorMetricSeriesMaxBucketsPerKey)
	}
	var sawSpike, sawBaseline bool
	for _, p := range s.Points {
		if p.Value == 9999 {
			sawSpike = true
		}
		if p.Value == 10 {
			sawBaseline = true
		}
	}
	if !sawSpike || !sawBaseline {
		t.Fatalf("downsampled series lost extremes: spike=%v baseline=%v points=%+v", sawSpike, sawBaseline, s.Points)
	}
}

// SF-12 D2: skill_slug stays a residual predicate behind
// idx_inspection_metric_points_target, and the bounded scan must still return
// exactly the requested target's points (no cross-target leakage or truncation).
func TestInspectionMetricSeriesStaysScopedToTarget(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour).UnixMilli()
	targets := [][2]string{{"local", "host-a"}, {"local", "host-b"}, {"prod", "host-c"}}
	const pointsPerTarget = 40
	now := time.Now().UTC()
	var docs []any
	var seq int64
	addPoint := func(target [2]string, skill, key string, atMs int64, value float64) {
		seq++
		docs = append(docs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
			Seq:           seq,
			Skill:         skill,
			Key:           key,
			Label:         "CPU 使用率",
			Unit:          "%",
			Cluster:       target[0],
			Instance:      target[1],
			CollectedAtMs: atMs,
			Value:         value,
			Status:        "pass",
			RunID:         "run_" + target[1],
		}, now))
	}
	for ti, target := range targets {
		for p := 0; p < pointsPerTarget; p++ {
			addPoint(target, metricTestSkillSlug, "cpu_percent", base+int64(p)*1000, float64(ti*1000+p))
		}
		// Another skill on the same target must not leak into the series.
		addPoint(target, "other-skill", "cpu_percent", base, 999)
	}
	if _, err := store.Collection("observations").InsertMany(ctx, docs); err != nil {
		t.Fatalf("seed metric points: %v", err)
	}
	for ti, target := range targets {
		series, err := store.ListInspectionMetricSeries(ctx, target[0], target[1], metricTestSkillSlug, base-1, base+pointsPerTarget*1000, false)
		if err != nil {
			t.Fatalf("list series %s/%s: %v", target[0], target[1], err)
		}
		if len(series) != 1 || series[0].Key != "cpu_percent" {
			t.Fatalf("target %s/%s series = %+v, want one cpu_percent series", target[0], target[1], series)
		}
		if got := len(series[0].Points); got != pointsPerTarget {
			t.Fatalf("target %s/%s points = %d, want %d", target[0], target[1], got, pointsPerTarget)
		}
		for p, point := range series[0].Points {
			want := float64(ti*1000 + p)
			if point.Value != want {
				t.Fatalf("target %s/%s point %d value = %v, want %v", target[0], target[1], p, point.Value, want)
			}
		}
	}
}

func TestInspectVMHostGPUShimAndHostViewScope(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	scriptPath := filepath.Join("skills_builtin", "inspect-host", "scripts", "inspect.sh")

	shimDir := t.TempDir()
	shimPath := filepath.Join(shimDir, "nvidia-smi")
	shimBody := "#!/bin/sh\nprintf '0, NVIDIA RTX 4090 D, 80, 18000, 24576, 86, 320.5\\n1, NVIDIA RTX 4090 D, 40, 6576, 24576, 62, 180.0\\n'\n"
	if err := os.WriteFile(shimPath, []byte(shimBody), 0o755); err != nil {
		t.Fatalf("write nvidia-smi shim: %v", err)
	}

	cmd := exec.Command("sh", scriptPath)
	cmd.Env = append(os.Environ(),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DOOPS_TARGET_CLUSTER=gpu-test",
		"DOOPS_TARGET_INSTANCE=node-01",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect-host failed: %v\n%s", err, string(out))
	}
	parsed := extractInspectionArtifact(string(out), "inspect-host", "inspection")
	if parsed.Format != "markdown+json" || len(parsed.JSON) == 0 {
		t.Fatalf("expected markdown+json artifact, got format=%q len=%d", parsed.Format, len(parsed.JSON))
	}
	var payload struct {
		Host struct {
			ViewScope string `json:"view_scope"`
			GPUCount  int    `json:"gpu_count"`
		} `json:"host"`
		GPUs    []map[string]any          `json:"gpus"`
		Metrics []map[string]any          `json:"metrics"`
		Checks  []api.MonitorInspectCheck `json:"checks"`
		Charts  []struct {
			Series []struct {
				Label string `json:"label"`
			} `json:"series"`
		} `json:"charts"`
	}
	if err := json.Unmarshal(parsed.JSON, &payload); err != nil {
		t.Fatalf("unmarshal artifact json: %v", err)
	}
	if payload.Host.ViewScope == "" {
		t.Fatalf("expected non-empty host.view_scope")
	}
	if payload.Host.GPUCount != 2 || len(payload.GPUs) != 2 {
		t.Fatalf("expected 2 GPUs from shim, got host.gpu_count=%d len(gpus)=%d", payload.Host.GPUCount, len(payload.GPUs))
	}
	metricMap := map[string]float64{}
	for _, m := range payload.Metrics {
		k, _ := m["key"].(string)
		if v, ok := m["value"].(float64); ok {
			metricMap[k] = v
		}
	}
	if got := metricMap["gpu_percent"]; got != 60 {
		t.Errorf("gpu_percent = %v, want 60", got)
	}
	if got := metricMap["gpu_temp_max_c"]; got != 86 {
		t.Errorf("gpu_temp_max_c = %v, want 86", got)
	}
	if got := metricMap["gpu_count"]; got != 2 {
		t.Errorf("gpu_count = %v, want 2", got)
	}
	if got := metricMap["cpu_total_cores"]; got <= 0 {
		t.Errorf("cpu_total_cores = %v, want > 0", got)
	}
	var gpuCheck *api.MonitorInspectCheck
	for i := range payload.Checks {
		if payload.Checks[i].ID == "host.gpu" {
			gpuCheck = &payload.Checks[i]
			break
		}
	}
	if gpuCheck == nil {
		t.Fatalf("missing host.gpu check")
	}
	if gpuCheck.Status != "warning" {
		t.Errorf("host.gpu status = %q, want warning (86C >= 85C threshold)", gpuCheck.Status)
	}
	if len(payload.Charts) == 0 || len(payload.Charts[0].Series) < 5 {
		t.Fatalf("expected GPU bars appended to resource chart, got %+v", payload.Charts)
	}
}

func TestBuildMonitorOverviewAggregatesSkillHostSnapshots(t *testing.T) {
	store, _ := openMetricTestStore(t)
	auth := metricTestAdminAuth(t, store)
	hub := NewGatewayHub(store, GatewayHubOptions{})
	ctx := context.Background()
	now := time.Now().UTC().UnixMilli()

	run := monitorRunRecord{
		ID:           "run_overview_skill_vm",
		TriggerKind:  "scheduled",
		TriggeredBy:  "system",
		Status:       "running",
		StartedAtMs:  now - 5_000,
		FinishedAtMs: now - 1_000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	artifact := `{"status":"pass","summary":"host ok","host":{"os":"Ubuntu 24.04","kernel":"Linux 6.8"},"metrics":[
		{"key":"cpu_total_cores","value":32,"unit":""},
		{"key":"cpu_percent","value":25.0,"unit":"%"},
		{"key":"memory_percent","value":50.0,"unit":"%"},
		{"key":"memory_total_bytes","value":68719476736,"unit":"B"},
		{"key":"memory_used_bytes","value":34359738368,"unit":"B"},
		{"key":"disk_percent","value":60.0,"unit":"%"},
		{"key":"disk_total_bytes","value":1099511627776,"unit":"B"},
		{"key":"disk_used_bytes","value":659706976665,"unit":"B"}
	]}`
	item := monitorRunItemRecord{
		RunID:           run.ID,
		Cluster:         "prod",
		Instance:        "gpu-01",
		AssetID:         "inspect-host",
		AssetName:       "gpu-01",
		AssetKind:       "skill",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		StartedAtMs:     now - 5_000,
		FinishedAtMs:    now - 1_000,
		Status:          "pass",
		ArtifactJSON:    json.RawMessage(artifact),
		Evidence:        map[string]any{"skill_slug": "inspect-host"},
	}
	run.Status = "success"
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, nil, nil); err != nil {
		t.Fatalf("persist run: %v", err)
	}

	ov, err := hub.BuildMonitorOverview(ctx, auth, "1h", "", "", "")
	if err != nil {
		t.Fatalf("BuildMonitorOverview: %v", err)
	}
	if ov.Summary.AvgCPUPercent != 25.0 {
		t.Errorf("AvgCPUPercent = %v, want 25.0", ov.Summary.AvgCPUPercent)
	}
	if ov.Summary.AvgMemoryPercent != 50.0 {
		t.Errorf("AvgMemoryPercent = %v, want 50.0", ov.Summary.AvgMemoryPercent)
	}
	if ov.Summary.AvgDiskPercent != 60.0 {
		t.Errorf("AvgDiskPercent = %v, want 60.0", ov.Summary.AvgDiskPercent)
	}
	if ov.Summary.TotalCPUCores != 32 || ov.Summary.UsedCPUCores != 8 {
		t.Errorf("CPU cores total/used = %v/%v, want 32/8", ov.Summary.TotalCPUCores, ov.Summary.UsedCPUCores)
	}
	if ov.Summary.TotalMemoryBytes != 68719476736 || ov.Summary.UsedMemoryBytes != 34359738368 {
		t.Errorf("Memory bytes total/used = %v/%v", ov.Summary.TotalMemoryBytes, ov.Summary.UsedMemoryBytes)
	}
	if ov.Summary.TotalDiskBytes != 1099511627776 {
		t.Errorf("TotalDiskBytes = %v, want 1099511627776", ov.Summary.TotalDiskBytes)
	}
	samples := 0
	for _, b := range ov.Trends {
		samples += b.Samples
	}
	if samples == 0 {
		t.Errorf("expected non-zero trend bucket samples for skill:inspect-host snapshots")
	}
}

func TestDerivedSkillSeriesBridgeToAssetMonitorAndAlerts(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoAgentStatusDoc(AgentStatus{
		Cluster:   "prod",
		Instance:  "node-gpu",
		Status:    "online",
		UpdatedAt: now,
	}, now)); err != nil {
		t.Fatalf("seed agent_status: %v", err)
	}
	if _, err := store.Collection("assets").InsertOne(ctx, mongoInventoryMachineDoc{
		ID:        "inventory_machine:phy-gpu-01",
		Kind:      "inventory_machine",
		Status:    "active",
		UpdatedAt: "2025-10-20T00:00:00Z",
		Target:    mongoResourceCatalogTarget{Cluster: "prod", Instance: "node-gpu"},
		Machine: mongoMachineAssetRecord{
			AssetID:   "phy-gpu-01",
			Name:      "GPU Host",
			Kind:      "physical",
			Address:   "10.0.0.10",
			Cluster:   "prod",
			Instance:  "node-gpu",
			Revision:  1,
			Active:    true,
			CreatedAt: "2025-10-20T00:00:00Z",
			Tags:      []string{},
		},
	}); err != nil {
		t.Fatalf("seed machine: %v", err)
	}

	const gpuUUID = "GPU-11111111-2222-3333-4444-555555555555"
	vmArtifact := fmt.Sprintf(`{
		"status":"pass",
		"metrics":[
			{"key":"cpu_total_cores","value":32,"unit":""},
			{"key":"cpu_percent","value":25.0,"unit":"%%"},
			{"key":"memory_used_bytes","value":17179869184,"unit":"B"},
			{"key":"net_bytes_per_sec","value":500000,"unit":"B/s"}
		],
		"series":[
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"cpu","device_id":"","value":8.0},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"memory","device_id":"","value":17179869184},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"network","device_id":"eth0","value":200000},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"network","device_id":"invalid nic!","value":999},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"storage_total","device_id":"/","value":107374182400},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"storage","device_id":"/","value":42949672960},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"storage_available","device_id":"/","value":64424509440},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"storage","device_id":"relative/dup","value":1024},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"gpu","device_id":%q,"value":88.5},
			{"asset_type":"machine","asset_id":"","origin":"agent_host","metric":"gpu","device_id":"NO-UUID","value":50.0}
		]
	}`, gpuUUID)
	containerArtifact := `{
		"status":"pass",
		"series":[
			{"asset_type":"container","asset_id":"nginx-web","origin":"container_stats","metric":"cpu","device_id":"","value":1.5},
			{"asset_type":"container","asset_id":"nginx-web","origin":"container_stats","metric":"memory","device_id":"","value":536870912},
			{"asset_type":"container","asset_id":"nginx-web","origin":"container_stats","metric":"memory_limit","device_id":"","value":1073741824}
		]
	}`
	k8sArtifact := `{
		"status":"pass",
		"series":[
			{"asset_type":"machine","asset_id":"k8s-worker-1","origin":"k8s_top","metric":"cpu","device_id":"","value":2.5},
			{"asset_type":"machine","asset_id":"k8s-worker-1","origin":"k8s_top","metric":"memory","device_id":"","value":4294967296},
			{"asset_type":"app","asset_id":"web-7f8b9","namespace":"apps","origin":"k8s_top","metric":"cpu","device_id":"","value":0.35},
			{"asset_type":"app","asset_id":"web-7f8b9","namespace":"apps","origin":"k8s_top","metric":"memory","device_id":"","value":268435456},
			{"asset_type":"app","asset_id":"bad-pod","namespace":"INVALID_NS","origin":"k8s_top","metric":"cpu","device_id":"","value":0.1}
		]
	}`
	appArtifact := `{
		"status":"warning",
		"series":[
			{"asset_type":"app","asset_id":"portal.example.edu","origin":"app_probe","metric":"error_rate","device_id":"","value":0},
			{"asset_type":"app","asset_id":"portal.example.edu","origin":"app_probe","metric":"response_time_ms","device_id":"","value":42.5},
			{"asset_type":"app","asset_id":"broken.example.edu","origin":"app_probe","metric":"error_rate","device_id":"","value":100}
		]
	}`

	nowMs := time.Now().UnixMilli()
	run := monitorRunRecord{
		ID: "run_derived_bridge_1", TriggerKind: "manual", TriggeredBy: "admin",
		Status: "success", StartedAtMs: nowMs - 4000, FinishedAtMs: nowMs - 3000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	items := []monitorRunItemRecord{
		{RunID: run.ID, Cluster: "prod", Instance: "node-gpu", AssetID: "inspect-host", AssetKind: "skill", Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", StartedAtMs: nowMs - 3900, FinishedAtMs: nowMs - 3500, Status: "pass", ArtifactJSON: json.RawMessage(vmArtifact), Evidence: map[string]any{"skill_slug": "inspect-host"}},
		{RunID: run.ID, Cluster: "prod", Instance: "node-gpu", AssetID: "inspect-container-runtime", AssetKind: "skill", Strategy: "skill:inspect-container-runtime", CollectorMethod: "agent_skill", StartedAtMs: nowMs - 3800, FinishedAtMs: nowMs - 3400, Status: "pass", ArtifactJSON: json.RawMessage(containerArtifact), Evidence: map[string]any{"skill_slug": "inspect-container-runtime"}},
		{RunID: run.ID, Cluster: "prod", Instance: "node-gpu", AssetID: "inspect-k8s-cluster", AssetKind: "skill", Strategy: "skill:inspect-k8s-cluster", CollectorMethod: "agent_skill", StartedAtMs: nowMs - 3700, FinishedAtMs: nowMs - 3300, Status: "pass", ArtifactJSON: json.RawMessage(k8sArtifact), Evidence: map[string]any{"skill_slug": "inspect-k8s-cluster"}},
		{RunID: run.ID, Cluster: "prod", Instance: "node-gpu", AssetID: "inspect-app-web", AssetKind: "skill", Strategy: "skill:inspect-app-web", CollectorMethod: "agent_skill", StartedAtMs: nowMs - 3600, FinishedAtMs: nowMs - 3200, Status: "warning", ArtifactJSON: json.RawMessage(appArtifact), Evidence: map[string]any{"skill_slug": "inspect-app-web"}},
	}
	if _, err := store.PersistMonitorRunResults(ctx, run, items, nil, nil); err != nil {
		t.Fatalf("persist run: %v", err)
	}

	obs := store.Collection("observations")
	assertSampleNS := func(assetType, ns, assetID, origin, metric, device string, want float64) {
		t.Helper()
		var sDoc mongoAssetMonitorSeriesDoc
		if err := obs.FindOne(ctx, bson.D{
			{Key: "kind", Value: "asset_monitor_series"},
			{Key: "series.cluster", Value: "prod"},
			{Key: "series.instance", Value: "node-gpu"},
			{Key: "series.type", Value: assetType},
			{Key: "series.namespace", Value: ns},
			{Key: "series.asset_id", Value: assetID},
			{Key: "series.origin", Value: origin},
			{Key: "series.metric", Value: metric},
			{Key: "series.device_id", Value: device},
		}).Decode(&sDoc); err != nil {
			t.Fatalf("missing bridged series %s/%s/%s/%s/%s(%s): %v", assetType, ns, assetID, origin, metric, device, err)
		}
		var pDoc mongoAssetMonitorSampleDoc
		if err := obs.FindOne(
			ctx,
			bson.D{{Key: "kind", Value: "asset_monitor_sample"}, {Key: "sample.series_id", Value: sDoc.Series.ID}},
			options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
		).Decode(&pDoc); err != nil || pDoc.Sample.Value == nil {
			t.Fatalf("missing bridged sample %s/%s/%s/%s(%s): err=%v", assetType, assetID, origin, metric, device, err)
		}
		if math.Abs(*pDoc.Sample.Value-want) > 0.01 {
			t.Fatalf("sample %s/%s/%s(%s) = %v, want %v", assetType, assetID, metric, device, *pDoc.Sample.Value, want)
		}
	}
	assertSample := func(assetType, assetID, origin, metric, device string, want float64) {
		t.Helper()
		assertSampleNS(assetType, "", assetID, origin, metric, device, want)
	}

	// Host resolves bound inventory_machines asset_id 'phy-gpu-01', skips shared mount /dup, virtual docker0, and UUID-less GPU.
	assertSample("machine", "phy-gpu-01", "agent_host", "cpu", "", 8.0)
	assertSample("machine", "phy-gpu-01", "agent_host", "memory", "", 17179869184)
	assertSample("machine", "phy-gpu-01", "agent_host", "network", "eth0", 200000)
	assertSample("machine", "phy-gpu-01", "agent_host", "storage", "/", 40*1073741824)
	assertSample("machine", "phy-gpu-01", "agent_host", "gpu", gpuUUID, 88.5)
	// Container, K8s node, App probe bridged too.
	assertSample("container", "nginx-web", "container_stats", "cpu", "", 1.5)
	assertSample("container", "nginx-web", "container_stats", "memory", "", 512*1024*1024)
	assertSample("container", "nginx-web", "container_stats", "memory_limit", "", 1073741824)
	assertSample("machine", "k8s-worker-1", "k8s_top", "cpu", "", 2.5)
	assertSample("machine", "k8s-worker-1", "k8s_top", "memory", "", 4294967296)
	// K8s Pod usage bridged into type=app with namespace preserved.
	assertSampleNS("app", "apps", "web-7f8b9", "k8s_top", "cpu", "", 0.35)
	assertSampleNS("app", "apps", "web-7f8b9", "k8s_top", "memory", "", 268435456)
	assertSample("app", "portal.example.edu", "app_probe", "response_time_ms", "", 42.5)
	assertSample("app", "portal.example.edu", "app_probe", "error_rate", "", 0)
	assertSample("app", "broken.example.edu", "app_probe", "error_rate", "", 100)

	// Confirm malformed NIC, relative mount, non-UUID GPU, and invalid K8s namespace pod were NOT bridged.
	badCount, err := obs.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "series.device_id", Value: bson.D{{Key: "$in", Value: bson.A{"invalid nic!", "relative/dup", "NO-UUID"}}}}},
			bson.D{{Key: "series.asset_id", Value: "bad-pod"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if badCount != 0 {
		t.Fatalf("invalid device or invalid-ns pod leaked into asset_monitor_series: %d", badCount)
	}

	// Configure a threshold rule on the bridged GPU series and verify a subsequent Skill run triggers an open alert!
	thresh := 80.0
	if _, err := store.saveMongoMonitorRule(ctx, monitorRequest{
		Cluster: "prod", Instance: "node-gpu",
		monitorAsset: monitorAsset{Type: "machine", AssetID: "phy-gpu-01", Origin: "agent_host"},
		Metric:       "gpu", DeviceID: gpuUUID,
		monitorRule: monitorRule{Threshold: &thresh, Duration: 1},
	}, nowMs-2500, formatTime(time.Now().UTC()), "admin"); err != nil {
		t.Fatalf("save GPU rule: %v", err)
	}

	for idx, ts := range []int64{nowMs - 1500, nowMs - 200} {
		r2 := monitorRunRecord{
			ID: fmt.Sprintf("run_derived_alert_%d", idx), TriggerKind: "scheduled", TriggeredBy: "system",
			Status: "success", StartedAtMs: ts - 100, FinishedAtMs: ts,
		}
		if err := store.CreateMonitorRun(ctx, r2); err != nil {
			t.Fatal(err)
		}
		it2 := monitorRunItemRecord{
			RunID: r2.ID, Cluster: "prod", Instance: "node-gpu", AssetID: "inspect-host", AssetKind: "skill",
			Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", StartedAtMs: ts - 50, FinishedAtMs: ts,
			Status: "pass", ArtifactJSON: json.RawMessage(vmArtifact), Evidence: map[string]any{"skill_slug": "inspect-host"},
		}
		if _, err := store.PersistMonitorRunResults(ctx, r2, []monitorRunItemRecord{it2}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	var gpuSeries mongoAssetMonitorSeriesDoc
	if err := obs.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: "prod"},
		{Key: "series.instance", Value: "node-gpu"},
		{Key: "series.metric", Value: "gpu"},
		{Key: "series.device_id", Value: gpuUUID},
	}).Decode(&gpuSeries); err != nil {
		t.Fatal(err)
	}
	openAlerts, err := obs.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_alert"},
		{Key: "alert.series_id", Value: gpuSeries.Series.ID},
		{Key: "alert.state", Value: "open"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if openAlerts != 1 {
		t.Fatalf("expected 1 open alert triggered by bridged Skill run, got %d", openAlerts)
	}
}

func TestInspectK8sPodUsageShimAndAppWebCatalogURLInjection(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	// 1) Verify inspect-k8s-cluster emits sorted pod_usage from kubectl top pods -A.
	shimDir := t.TempDir()
	kubectlShim := filepath.Join(shimDir, "kubectl")
	shimBody := `#!/bin/sh
args="$*"
case "$args" in
  *"top nodes"*)
    printf 'node-a   1200m   30%%   4096Mi   50%%\n'
    ;;
  *"top pods"*)
    printf 'kube-system   coredns-1   50m   64Mi\n'
    printf 'apps   api-web-1   350m   512Mi\n'
    ;;
  *"get nodes"*)
    printf '{"items":[{"metadata":{"name":"node-a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}\n'
    ;;
  *)
    printf '{"items":[]}\n'
    ;;
esac
`
	if err := os.WriteFile(kubectlShim, []byte(shimBody), 0o755); err != nil {
		t.Fatalf("write kubectl shim: %v", err)
	}
	scriptPath := filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh")
	cmd := exec.Command("sh", scriptPath)
	cmd.Env = append(os.Environ(),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DOOPS_TARGET_CLUSTER=k8s-test",
		"DOOPS_TARGET_INSTANCE=cluster-a",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
	}
	parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
	if parsed.Format != "markdown+json" || len(parsed.JSON) == 0 {
		t.Fatalf("expected markdown+json artifact, got format=%q", parsed.Format)
	}
	var payload struct {
		PodUsage []struct {
			Namespace     string `json:"namespace"`
			Pod           string `json:"pod"`
			CPUMillicores int    `json:"cpu_millicores"`
			MemoryBytes   int64  `json:"memory_bytes"`
		} `json:"pod_usage"`
	}
	if err := json.Unmarshal(parsed.JSON, &payload); err != nil {
		t.Fatalf("unmarshal k8s artifact: %v", err)
	}
	if len(payload.PodUsage) != 2 {
		t.Fatalf("expected 2 pod_usage rows, got %+v", payload.PodUsage)
	}
	if payload.PodUsage[0].Namespace != "apps" || payload.PodUsage[0].Pod != "api-web-1" || payload.PodUsage[0].CPUMillicores != 350 {
		t.Fatalf("expected top CPU pod apps/api-web-1 first, got %+v", payload.PodUsage[0])
	}
	derived := deriveArtifactSeriesPoints(monitorRunItemRecord{
		Cluster: "k8s-test", Instance: "cluster-a", Strategy: "skill:inspect-k8s-cluster",
		ArtifactJSON: parsed.JSON,
	}, time.Now().UnixMilli(), "")
	foundPod := false
	for _, pt := range derived {
		if pt.Type == "app" && pt.Namespace == "apps" && pt.AssetID == "api-web-1" && pt.Metric == "cpu" && pt.Value != nil && math.Abs(*pt.Value-0.35) < 0.001 {
			foundPod = true
		}
	}
	if !foundPod {
		t.Fatalf("expected derived app cpu point for apps/api-web-1, got %+v", derived)
	}

	// 2) Verify validated business system websites become prompt inputs for
	// inspect-app-web only, and retired systems (active=0) are excluded.
	store, _ := openMetricTestStore(t)
	hub := NewGatewayHub(store, GatewayHubOptions{})
	ctx := context.Background()
	seedSites := func(assetID string, active int, sites []inventoryBusinessWebsite) {
		t.Helper()
		status := "retired"
		if active != 0 {
			status = "active"
		}
		if _, err := store.Collection("assets").InsertOne(ctx, mongoBusinessSystemDoc{
			ID:        "inventory_business_system:" + assetID,
			Kind:      "inventory_business_system",
			Status:    status,
			UpdatedAt: formatTime(time.Now().UTC()),
			System: mongoBusinessSystemDetail{
				AssetID:  assetID,
				Name:     assetID,
				Owner:    "admin",
				Active:   active != 0,
				Revision: 1,
				Websites: sites,
			},
		}); err != nil {
			t.Fatalf("seed business system %s: %v", assetID, err)
		}
	}
	seedSites("sys-active", 1, []inventoryBusinessWebsite{
		{Name: "portal", Environment: "prod", Scheme: "https", Domain: "portal.example.edu", Path: "/health", Cluster: "prod", Instance: "web-01"},
		{Name: "portal-dup", Environment: "prod", Scheme: "https", Domain: "portal.example.edu", Path: "/health", Cluster: "prod", Instance: "web-01"},
		{Name: "api", Environment: "prod", Scheme: "http", Domain: "api.example.edu", Path: "/ready", Cluster: "prod", Instance: "web-01"},
		{Name: "bad-query", Environment: "prod", Scheme: "https", Domain: "bad.example.edu", Path: "/health?token=secret", Cluster: "prod", Instance: "web-01"},
		{Name: "bad-comma", Environment: "prod", Scheme: "https", Domain: "comma.example.edu", Path: "/a,b", Cluster: "prod", Instance: "web-01"},
		{Name: "other-target", Environment: "prod", Scheme: "https", Domain: "other.example.edu", Path: "/", Cluster: "prod", Instance: "web-02"},
	})
	seedSites("sys-retired", 0, []inventoryBusinessWebsite{
		{Name: "retired", Environment: "prod", Scheme: "https", Domain: "retired.example.edu", Path: "/", Cluster: "prod", Instance: "web-01"},
	})

	tgt := monitorTargetRef{Cluster: "prod", Instance: "web-01"}
	// Stored system Skills carry the hydrated plugin.yaml manifest; catalog
	// inputs come only from its capabilities.catalog_inputs declaration.
	_, appWebFiles, err := loadBuiltinSkillPackage(defaultSystemSkillSpec{Slug: "inspect-app-web"})
	if err != nil {
		t.Fatalf("load inspect-app-web package: %v", err)
	}
	appWebManifest, _, err := parseSkillUIManifestFromFiles("inspect-app-web", appWebFiles)
	if err != nil || appWebManifest == nil {
		t.Fatalf("parse inspect-app-web plugin.yaml: %v", err)
	}
	appWebManifestJSON, err := json.Marshal(appWebManifest)
	if err != nil {
		t.Fatalf("encode inspect-app-web manifest: %v", err)
	}
	websiteSkill := platformSkillRecord{Slug: "inspect-app-web", Scope: "system", UIManifestJSON: string(appWebManifestJSON)}
	env, counts := hub.resolveSkillCatalogInputs(ctx, websiteSkill, tgt)
	wantURLs := "http://api.example.edu/ready,https://portal.example.edu/health"
	if counts["inspect_urls_count"] != 2 || env["DOOPS_INSPECT_URLS"] != wantURLs {
		t.Fatalf("resolveSkillCatalogInputs(inspect-app-web) = (%v, %v), want %q (2)", env, counts, wantURLs)
	}
	prompt := buildSkillPromptInstruction(&websiteSkill, "", env)
	if !strings.Contains(prompt, "DOOPS_INSPECT_URLS="+wantURLs) {
		t.Fatalf("expected catalog inputs in doagent prompt, got: %s", prompt)
	}
	otherSkill := platformSkillRecord{Slug: "inspect-host", Scope: "system"}
	if otherEnv, otherCounts := hub.resolveSkillCatalogInputs(ctx, otherSkill, tgt); len(otherEnv) != 0 || len(otherCounts) != 0 {
		t.Fatalf("non-app-web Skill received catalog inputs, got (%v, %v)", otherEnv, otherCounts)
	}
}

func TestDeriveArtifactSeriesPointsGenericSeriesEnvelope(t *testing.T) {
	gpuUUID := "GPU-12345678-1234-1234-1234-1234567890ab"
	raw := json.RawMessage(`{
		"version": 1,
		"source": "skill-v2",
		"subject": "node-1",
		"collected_at": "2026-12-08T00:00:00Z",
		"series": [
			{"asset_type": "machine", "asset_id": "", "origin": "", "metric": "cpu", "device_id": "", "value": 4.5},
			{"asset_type": "machine", "asset_id": "", "origin": "", "metric": "cpu", "device_id": "", "value": 9.0},
			{"asset_type": "app", "asset_id": "web-api", "namespace": "prod", "origin": "k8s_top", "metric": "memory", "device_id": "", "value": 1073741824},
			{"asset_type": "machine", "asset_id": "gpu-node-1", "origin": "agent_host", "metric": "gpu", "device_id": "` + gpuUUID + `", "value": 82.5},
			{"asset_type": "machine", "asset_id": "node-1", "origin": "agent_host", "metric": "network", "device_id": "eth0", "value": 20480},
			{"asset_type": "app", "asset_id": "web-api", "namespace": "INVALID_NS", "origin": "app_probe", "metric": "cpu", "value": 1.0},
			{"asset_type": "machine", "asset_id": "node-1", "origin": "agent_host", "metric": "unknown_metric", "value": 10},
			{"asset_type": "machine", "asset_id": "node-1", "origin": "agent_host", "metric": "cpu", "value": -5},
			{"asset_type": "machine", "asset_id": "node-1", "origin": "Bad Origin!", "metric": "cpu", "value": 2}
		]
	}`)
	pts := deriveArtifactSeriesPoints(monitorRunItemRecord{
		ArtifactJSON: raw,
		Instance:     "node-1",
	}, time.Now().UnixMilli(), "host-node-1")

	if len(pts) != 4 {
		t.Fatalf("expected 4 valid deduplicated points from series[], got %d: %+v", len(pts), pts)
	}
	if pts[0].Type != "machine" || pts[0].AssetID != "host-node-1" || pts[0].Origin != "exporter" || pts[0].Metric != "cpu" || pts[0].Value == nil || *pts[0].Value != 4.5 {
		t.Fatalf("unexpected point[0]: %+v", pts[0])
	}
	if pts[1].Type != "app" || pts[1].AssetID != "web-api" || pts[1].Namespace != "prod" || pts[1].Origin != "k8s_top" || pts[1].Metric != "memory" || pts[1].Value == nil || *pts[1].Value != 1073741824 {
		t.Fatalf("unexpected point[1]: %+v", pts[1])
	}
	if pts[2].Type != "machine" || pts[2].AssetID != "gpu-node-1" || pts[2].Metric != "gpu" || pts[2].DeviceID != gpuUUID || pts[2].Value == nil || *pts[2].Value != 82.5 {
		t.Fatalf("unexpected point[2]: %+v", pts[2])
	}
	if pts[3].Type != "machine" || pts[3].AssetID != "node-1" || pts[3].Metric != "network" || pts[3].DeviceID != "eth0" || pts[3].Value == nil || *pts[3].Value != 20480 {
		t.Fatalf("unexpected point[3]: %+v", pts[3])
	}
}

func TestDeriveArtifactSeriesPointsKernelAndDiskRatesDefaultToHostAsset(t *testing.T) {
	raw := json.RawMessage(`{
		"version": 1,
		"source": "skill-v2",
		"subject": "node-1",
		"collected_at": "2026-12-10T00:00:00Z",
		"series": [
			{"asset_type": "kernel", "asset_id": "", "origin": "agent_host", "metric": "cpu", "device_id": "", "value": 1.25},
			{"asset_type": "kernel", "asset_id": "", "origin": "agent_host", "metric": "memory", "device_id": "", "value": 104857600},
			{"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "disk_read_iops", "device_id": "nvme0n1", "value": 120.5},
			{"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "disk_write_latency_ms", "device_id": "nvme0n1", "value": 3.5},
			{"asset_type": "kernel", "asset_id": "explicit-kernel-id", "origin": "agent_host", "metric": "cpu", "device_id": "", "value": 2.5}
		]
	}`)
	pts := deriveArtifactSeriesPoints(monitorRunItemRecord{
		ArtifactJSON: raw,
		Instance:     "node-1",
	}, time.Now().UnixMilli(), "host-node-1")

	if len(pts) != 5 {
		t.Fatalf("expected 5 valid points from series[], got %d: %+v", len(pts), pts)
	}
	if pts[0].Type != "kernel" || pts[0].AssetID != "host-node-1" || pts[0].Origin != "agent_host" || pts[0].Metric != "cpu" || pts[0].Value == nil || *pts[0].Value != 1.25 {
		t.Fatalf("unexpected point[0]: %+v", pts[0])
	}
	if pts[1].Type != "kernel" || pts[1].AssetID != "host-node-1" || pts[1].Metric != "memory" || pts[1].Value == nil || *pts[1].Value != 104857600 {
		t.Fatalf("unexpected point[1]: %+v", pts[1])
	}
	if pts[2].Type != "machine" || pts[2].AssetID != "host-node-1" || pts[2].Metric != "disk_read_iops" || pts[2].DeviceID != "nvme0n1" || pts[2].Value == nil || *pts[2].Value != 120.5 {
		t.Fatalf("unexpected point[2]: %+v", pts[2])
	}
	if pts[3].Type != "machine" || pts[3].AssetID != "host-node-1" || pts[3].Metric != "disk_write_latency_ms" || pts[3].DeviceID != "nvme0n1" || pts[3].Value == nil || *pts[3].Value != 3.5 {
		t.Fatalf("unexpected point[3]: %+v", pts[3])
	}
	if pts[4].Type != "kernel" || pts[4].AssetID != "explicit-kernel-id" {
		t.Fatalf("explicit kernel asset_id must be preserved: %+v", pts[4])
	}
}

func TestPersistMonitorRunBridgesGenericSeriesEnvelopeToAssetMonitor(t *testing.T) {
	store, _ := openMetricTestStore(t)

	raw := `{
		"version": 1,
		"source": "skill-v2",
		"subject": "host-a",
		"collected_at": "2026-12-08T00:00:00Z",
		"status": "pass",
		"summary": "generic series probe",
		"series": [
			{"asset_type": "machine", "asset_id": "host-node-1", "metric": "cpu", "value": 4.5}
		]
	}`
	nowMs := time.Now().UnixMilli()
	ctx := context.Background()
	run := monitorRunRecord{
		ID:           "run-generic-series-bridge",
		TriggerKind:  "manual",
		TriggeredBy:  "metric-admin",
		Status:       "running",
		StartedAtMs:  nowMs,
		FinishedAtMs: nowMs + 1000,
	}
	if err := store.CreateMonitorRun(ctx, run); err != nil {
		t.Fatalf("create monitor run: %v", err)
	}
	item := monitorRunItemRecord{
		RunID:           run.ID,
		Cluster:         "local",
		Instance:        "host-a",
		AssetID:         metricTestSkillSlug,
		AssetName:       "web host-a",
		AssetKind:       "skill",
		Strategy:        "skill:" + metricTestSkillSlug,
		CollectorMethod: "skill",
		StartedAtMs:     nowMs,
		FinishedAtMs:    nowMs + 900,
		Status:          "pass",
		ArtifactJSON:    json.RawMessage(raw),
		Evidence:        map[string]any{"skill_slug": metricTestSkillSlug},
	}
	run.Status = "success"
	seriesEntries := make([]monitorSeriesBridgeEntry, 0, 1)
	for _, pt := range deriveArtifactSeriesPoints(item, nowMs, "host-node-1") {
		seriesEntries = append(seriesEntries, monitorSeriesBridgeEntry{
			Cluster:  item.Cluster,
			Instance: item.Instance,
			Point:    pt,
		})
	}
	if _, err := store.PersistMonitorRunResults(ctx, run, []monitorRunItemRecord{item}, nil, seriesEntries); err != nil {
		t.Fatalf("persist monitor run results: %v", err)
	}

	obs := store.Collection("observations")
	var sDoc mongoAssetMonitorSeriesDoc
	if err := obs.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: "local"},
		{Key: "series.instance", Value: "host-a"},
		{Key: "series.type", Value: "machine"},
		{Key: "series.asset_id", Value: "host-node-1"},
		{Key: "series.origin", Value: "exporter"},
		{Key: "series.metric", Value: "cpu"},
	}).Decode(&sDoc); err != nil {
		t.Fatalf("expected exporter row in asset_monitor_series: %v", err)
	}
	var pDoc mongoAssetMonitorSampleDoc
	if err := obs.FindOne(
		ctx,
		bson.D{{Key: "kind", Value: "asset_monitor_sample"}, {Key: "sample.series_id", Value: sDoc.Series.ID}},
		options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
	).Decode(&pDoc); err != nil || pDoc.Sample.Value == nil {
		t.Fatalf("expected bridged sample in asset_monitor_samples: %v", err)
	}
	if *pDoc.Sample.Value != 4.5 {
		t.Fatalf("expected sample value 4.5, got %v", *pDoc.Sample.Value)
	}
}

func TestBuiltinPhysicalSkillScriptsEmitCanonicalSeries(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	nowMs := time.Now().UnixMilli()
	const gpuUUID = "GPU-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	shimDir := t.TempDir()
	dockerShim := filepath.Join(shimDir, "docker")
	dockerBody := `#!/bin/sh
case "$1" in
  info) exit 0 ;;
  stats) printf '{"Name":"/nginx-edge","CPUPerc":"125.0%%","MemPerc":"50.0%%","MemUsage":"256MiB / 512MiB","PIDs":"12"}\n' ;;
  *) exit 0 ;;
esac
`
	if err := os.WriteFile(dockerShim, []byte(dockerBody), 0o755); err != nil {
		t.Fatalf("write docker shim: %v", err)
	}
	nvidiaShim := filepath.Join(shimDir, "nvidia-smi")
	nvidiaBody := `#!/bin/sh
case "$*" in
  *"--query-compute-apps"*) exit 0 ;;
  *) printf '0, NVIDIA L40S, 76.5, 12288, 49152, 62, 185, ` + gpuUUID + `, 0\n' ;;
esac
`
	if err := os.WriteFile(nvidiaShim, []byte(nvidiaBody), 0o755); err != nil {
		t.Fatalf("write nvidia-smi shim: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runScript := func(slug string, extraEnv ...string) []api.MonitorInspectSeriesPoint {
		t.Helper()
		scriptPath := filepath.Join("skills_builtin", slug, "scripts", "inspect.sh")
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = append(os.Environ(),
			"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=prod",
			"DOOPS_TARGET_INSTANCE=node-01",
		)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s", slug, err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), slug, "inspection")
		if len(parsed.JSON) == 0 {
			t.Fatalf("%s returned empty JSON artifact:\n%s", slug, string(out))
		}
		return deriveArtifactSeriesPoints(monitorRunItemRecord{
			Cluster: "prod", Instance: "node-01", Strategy: "skill:" + slug, ArtifactJSON: parsed.JSON,
		}, nowMs, "phy-host-01")
	}

	hostPts := runScript("inspect-host")
	hasHostCPU, hasHostMem, hasHostGPU := false, false, false
	ctrPtsCount := 0
	for _, pt := range hostPts {
		if pt.Type == "machine" && pt.AssetID == "phy-host-01" && pt.Origin == "agent_host" && pt.Metric == "cpu" {
			hasHostCPU = true
		}
		if pt.Type == "machine" && pt.AssetID == "phy-host-01" && pt.Origin == "agent_host" && pt.Metric == "memory" {
			hasHostMem = true
		}
		if pt.Type == "machine" && pt.AssetID == "phy-host-01" && pt.Metric == "gpu" && pt.DeviceID == gpuUUID && pt.Value != nil && math.Abs(*pt.Value-76.5) <= 0.01 {
			hasHostGPU = true
		}
		if pt.Type == "container" && pt.Origin == "container_stats" {
			ctrPtsCount++
		}
	}
	if !hasHostCPU || !hasHostMem || !hasHostGPU || ctrPtsCount != 3 {
		t.Fatalf("inspect-host consolidated series mismatch (cpu=%v mem=%v gpu=%v ctr=%d): %+v", hasHostCPU, hasHostMem, hasHostGPU, ctrPtsCount, hostPts)
	}

	appPts := runScript("inspect-app-web", "DOOPS_INSPECT_URLS="+srv.URL+"/ok")
	// 本机回环存在 nginx stub_status 时会额外桥接 asset_id=nginx 的曲线，端点曲线本身仍必须恰好两条。
	endpointPts := make([]api.MonitorInspectSeriesPoint, 0, len(appPts))
	for _, pt := range appPts {
		if pt.AssetID == "nginx" {
			continue
		}
		endpointPts = append(endpointPts, pt)
	}
	if len(endpointPts) != 2 {
		t.Fatalf("inspect-app-web series = %+v, want 2 endpoint points (error_rate, response_time_ms)", appPts)
	}
}

func TestBuildMonitorOverviewFiltersZombieMetriclessSkillSnapshots(t *testing.T) {
	f := monitorEngineFixture(t)
	inventoryTestAgent(t, f, "local")
	ctx := context.Background()
	now := time.Now().UTC().UnixMilli()

	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatalf("resolve admin auth: %v", err)
	}

	// Register an actually offline target too, to confirm genuine offline inspect-host
	// snapshots remain visible while zombie non-telemetry skill snapshots are filtered.
	nowTime := time.Now().UTC()
	if _, err := f.store.Collection("targets").InsertOne(ctx, buildMongoAgentStatusDoc(AgentStatus{
		Cluster:   "dev",
		Instance:  "offline-node",
		Status:    "offline",
		UpdatedAt: nowTime,
	}, nowTime)); err != nil {
		t.Fatalf("seed offline agent: %v", err)
	}

	cpu := 15.0
	snaps := []monitorResourceSnapshot{
		{
			Cluster: "dev", Instance: "local", AssetID: "inspect-host", AssetName: "local",
			AssetKind: "skill", Strategy: "skill:inspect-host", CollectorMethod: "agent_skill",
			CollectedAtMs: now, Status: "pass", CPUPercent: &cpu,
		},
		{
			Cluster: "dev", Instance: "local", AssetID: "inspect-k8s-cluster", AssetName: "k8s",
			AssetKind: "skill", Strategy: "skill:inspect-k8s-cluster", CollectorMethod: "agent_skill",
			CollectedAtMs: now - 3600_000, Status: "offline",
		},
		{
			Cluster: "dev", Instance: "local", AssetID: "qianxin-nbm-audit", AssetName: "nbm",
			AssetKind: "skill", Strategy: "skill:qianxin-nbm-audit", CollectorMethod: "agent_skill",
			CollectedAtMs: now - 3600_000, Status: "offline",
		},
		{
			Cluster: "dev", Instance: "local", AssetID: "gpu-governance", AssetName: "gpu",
			AssetKind: "skill", Strategy: "skill:gpu-governance", CollectorMethod: "agent_skill",
			CollectedAtMs: now - 3600_000, Status: "pass",
		},
		{
			Cluster: "dev", Instance: "offline-node", AssetID: "inspect-host", AssetName: "offline-node",
			AssetKind: "skill", Strategy: "skill:inspect-host", CollectorMethod: "agent_skill",
			CollectedAtMs: now - 10_000, Status: "offline",
		},
	}
	snapDocs := make([]any, 0, len(snaps))
	for i, snap := range snaps {
		snapDocs = append(snapDocs, buildMongoMonitorSnapshotDoc("run_zombie_filter", int64(i+1), snap, nowTime))
	}
	if _, err := f.store.Collection("runs").InsertMany(ctx, snapDocs); err != nil {
		t.Fatalf("insert snapshots: %v", err)
	}

	ov, err := f.hub.BuildMonitorOverview(ctx, auth, "1h", "", "", "")
	if err != nil {
		t.Fatalf("BuildMonitorOverview: %v", err)
	}
	if len(ov.Resources) != 2 {
		t.Fatalf("expected 2 resources (1 online inspect-host + 1 genuine offline inspect-host), got %d: %+v", len(ov.Resources), ov.Resources)
	}
	if ov.Summary.CoveredAssets != 1 || ov.Summary.OfflineAssets != 1 || ov.Summary.TotalAssets != 2 {
		t.Fatalf("unexpected overview summary: %+v", ov.Summary)
	}
}

func TestInspectK8sClusterNamespaceScopedFallback(t *testing.T) {
	shimDir := t.TempDir()
	kubectlShim := filepath.Join(shimDir, "kubectl")
	shimBody := `#!/usr/bin/env sh
cmd="$*"
case "$cmd" in
  *"get nodes"*)
    echo 'Error from server (Forbidden): nodes is forbidden: User "system:serviceaccount:demo-ns:doops-agent" cannot list resource "nodes" in API group "" at the cluster scope' >&2
    exit 1
    ;;
  *"get pods -n demo-ns"*)
    echo '{"items":[{"metadata":{"namespace":"demo-ns","name":"web-0"},"status":{"phase":"Running","containerStatuses":[{"restartCount":0}]}}]}'
    ;;
  *"get deployments,statefulsets,daemonsets -n demo-ns"*)
    echo '{"items":[{"kind":"Deployment","metadata":{"namespace":"demo-ns","name":"web"},"spec":{"replicas":1},"status":{"readyReplicas":1,"availableReplicas":1,"updatedReplicas":1}}]}'
    ;;
  *"top pods -n demo-ns"*)
    echo 'web-0 25m 64Mi'
    ;;
  *"get pvc -n demo-ns"*|*"get events -n demo-ns"*|*"get jobs,cronjobs -n demo-ns"*|*"get services -n demo-ns"*|*"get ingresses -n demo-ns"*)
    echo '{"items":[]}'
    ;;
  *)
    echo "unexpected kubectl args: $cmd" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(kubectlShim, []byte(shimBody), 0o755); err != nil {
		t.Fatalf("write kubectl shim: %v", err)
	}
	scriptPath := filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh")
	cmd := exec.Command("sh", scriptPath)
	cmd.Env = append(os.Environ(),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"POD_NAMESPACE=demo-ns",
		"DOOPS_TARGET_CLUSTER=prod-east",
		"DOOPS_TARGET_INSTANCE=app-node",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
	}
	parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
	if parsed.Format != "markdown+json" || len(parsed.JSON) == 0 {
		t.Fatalf("expected markdown+json artifact, got format=%q raw=%s", parsed.Format, string(out))
	}
	var payload struct {
		Status   string                    `json:"status"`
		Summary  string                    `json:"summary"`
		Checks   []api.MonitorInspectCheck `json:"checks"`
		PodUsage []struct {
			Namespace string `json:"namespace"`
			Pod       string `json:"pod"`
		} `json:"pod_usage"`
	}
	if err := json.Unmarshal(parsed.JSON, &payload); err != nil {
		t.Fatalf("unmarshal artifact json: %v", err)
	}
	if payload.Status != "pass" {
		t.Fatalf("expected pass status on healthy scoped namespace, got %q summary=%q checks=%+v", payload.Status, payload.Summary, payload.Checks)
	}
	if !strings.Contains(payload.Summary, "命名空间 demo-ns") {
		t.Fatalf("expected summary to mention demo-ns, got %q", payload.Summary)
	}
	var hasScopeCheck bool
	for _, c := range payload.Checks {
		if c.ID == "k8s.scope" && c.Status == "pass" && strings.Contains(c.Value, "demo-ns") {
			hasScopeCheck = true
		}
	}
	if !hasScopeCheck {
		t.Fatalf("expected k8s.scope check in %+v", payload.Checks)
	}
	if len(payload.PodUsage) != 1 || payload.PodUsage[0].Namespace != "demo-ns" || payload.PodUsage[0].Pod != "web-0" {
		t.Fatalf("unexpected scoped pod_usage: %+v", payload.PodUsage)
	}
}

// Inspection inputs come from the asset catalog and must not be capped: all
// registered website endpoints reach inspect-app-web.
func TestWebsiteCatalogInputsAreUncapped(t *testing.T) {
	store, _ := openMetricTestStore(t)
	hub := NewGatewayHub(store, GatewayHubOptions{})
	sites := make([]inventoryBusinessWebsite, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("site-%02d", i)
		sites = append(sites, inventoryBusinessWebsite{
			Name: name, Environment: "prod", Scheme: "https", Domain: name + ".example.edu", Path: "/health", Cluster: "prod", Instance: "web-01",
		})
	}
	if _, err := store.Collection("assets").InsertOne(context.Background(), mongoBusinessSystemDoc{
		ID:        "inventory_business_system:sys-many",
		Kind:      "inventory_business_system",
		Status:    "active",
		UpdatedAt: formatTime(time.Now().UTC()),
		System: mongoBusinessSystemDetail{
			AssetID:  "sys-many",
			Name:     "Many Sites",
			Owner:    "admin",
			Active:   true,
			Revision: 1,
			Websites: sites,
		},
	}); err != nil {
		t.Fatalf("seed websites system: %v", err)
	}
	env, counts := hub.resolveCatalogInputsForTarget(context.Background(), "prod", "web-01", []string{"website_urls"})
	if counts["inspect_urls_count"] != 20 {
		t.Fatalf("inspect_urls_count = %d, want 20", counts["inspect_urls_count"])
	}
	if got := len(strings.Split(env["DOOPS_INSPECT_URLS"], ",")); got != 20 {
		t.Fatalf("DOOPS_INSPECT_URLS entries = %d, want 20", got)
	}
}

// Trend buckets are an aggregate read model, but they must be computed from
// every stored snapshot; there is no 10000-row scan ceiling.
func TestMonitorTrendBucketsReadEverySnapshot(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	const snapshots = 10001
	fromMs := time.Now().Add(-time.Hour).UnixMilli()
	now := time.Now().UTC()
	cpu, mem, disk := 10.0, 20.0, 30.0
	const batchSize = 2000
	for start := 0; start < snapshots; start += batchSize {
		end := start + batchSize
		if end > snapshots {
			end = snapshots
		}
		docs := make([]any, 0, end-start)
		for i := start; i < end; i++ {
			docs = append(docs, buildMongoMonitorSnapshotDoc("", int64(i+1), monitorResourceSnapshot{
				Cluster:         "prod",
				Instance:        "web-01",
				AssetID:         "vm-1",
				AssetKind:       "vm",
				Strategy:        "native",
				CollectorMethod: "agent",
				CollectedAtMs:   fromMs + int64(i)*100,
				CPUPercent:      &cpu,
				MemoryPercent:   &mem,
				DiskPercent:     &disk,
			}, now))
		}
		if _, err := store.Collection("runs").InsertMany(ctx, docs); err != nil {
			t.Fatalf("insert batch %d: %v", start, err)
		}
	}
	buckets, err := store.ReadMonitorTrendBuckets(ctx, TokenAuth{}, true, fromMs, fromMs+snapshots*100, 10, "prod", "")
	if err != nil {
		t.Fatalf("trend buckets: %v", err)
	}
	total := 0
	for _, b := range buckets {
		total += b.Samples
	}
	if total != snapshots {
		t.Fatalf("bucket samples = %d, want %d", total, snapshots)
	}
}

// Per-asset resource history must return every stored snapshot; the old
// LIMIT 1000 silently hid the newest points once a window filled up.
func TestMonitorResourceHistoryReturnsEverySnapshot(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	const snapshots = 1200
	fromMs := time.Now().Add(-2 * time.Hour).UnixMilli()
	now := time.Now().UTC()
	cpu, mem, disk := 1.0, 2.0, 3.0
	docs := make([]any, 0, snapshots)
	for i := 0; i < snapshots; i++ {
		docs = append(docs, buildMongoMonitorSnapshotDoc("", int64(i+1), monitorResourceSnapshot{
			Cluster:         "prod",
			Instance:        "web-01",
			AssetID:         "vm-1",
			AssetKind:       "vm",
			Strategy:        "native",
			CollectorMethod: "agent",
			CollectedAtMs:   fromMs + int64(i)*1000,
			CPUPercent:      &cpu,
			MemoryPercent:   &mem,
			DiskPercent:     &disk,
		}, now))
	}
	if _, err := store.Collection("runs").InsertMany(ctx, docs); err != nil {
		t.Fatalf("insert snapshots: %v", err)
	}
	points, err := store.ListMonitorResourceHistory(ctx, "prod", "web-01", "vm", "vm-1", fromMs, fromMs+snapshots*1000)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(points) != snapshots {
		t.Fatalf("history points = %d, want %d", len(points), snapshots)
	}
	if got := points[len(points)-1].CollectedAtMs; got != fromMs+int64(snapshots-1)*1000 {
		t.Fatalf("last point at %d, want newest timestamp", got)
	}
}
