package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const monitorPath = "/v1/assets/monitor"

func monitorFixture(t *testing.T) *executionLifecycleFixture {
	t.Helper()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	srv := httptest.NewServer(http.HandlerFunc(f.hub.HandleAssetMonitor))
	t.Cleanup(srv.Close)
	f.server = srv
	return f
}
func monitorExporter(t *testing.T, f *executionLifecycleFixture, count int) func(CreatedToken) error {
	t.Helper()
	tls := httptest.NewTLSServer(http.HandlerFunc(f.hub.HandleAssetMonitor))
	t.Cleanup(tls.Close)
	client := tls.Client()
	return func(token CreatedToken) error {
		for i := 0; i < count; i++ {
			if i > 0 {
				time.Sleep(1100 * time.Millisecond)
			} else {
				time.Sleep(20 * time.Millisecond)
			}
			at := time.Now().UnixMilli()
			body := fmt.Sprintf(`{"action":"ingest","cluster":"dev","instance":"local","samples":[{"type":"app","asset_id":"test-volume","metric":"storage","device_id":"/","unit":"bytes","at_ms":%d,"status":"ok","value":%d}]}`, at, 1048576*(i+1))
			req, err := http.NewRequest(http.MethodPost, tls.URL+monitorPath, strings.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token.Plaintext)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("ingest status %d", resp.StatusCode)
			}
		}
		return nil
	}
}
func TestAssetMonitorGatewayAndExporter(t *testing.T) {
	f := monitorFixture(t)
	now := time.Now().UTC()
	if _, err := f.store.Collection("targets").InsertMany(context.Background(), []any{
		buildMongoAgentStatusDoc(AgentStatus{Cluster: "dev", Instance: "local", Status: "offline"}, now),
		buildMongoAgentStatusDoc(AgentStatus{Cluster: "dev", Instance: "private", Status: "offline"}, now),
	}); err != nil {
		t.Fatal(err)
	}
	operator := f.user(t, "monitor-reader", ScopeGrant{Cluster: "dev", Instance: "local"})
	f.http(t, operator, "GET", monitorPath+"?cluster=dev&instance=private", "", 403)
	collect1 := monitorExporter(t, f, 1)
	if err := collect1(operator); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("untrusted writer: %v", err)
	}
	if err := collect1(f.admin); err != nil {
		t.Fatal(err)
	}
	rule := `{"action":"rule","cluster":"dev","instance":"local","type":"app","asset_id":"test-volume","origin":"exporter","metric":"storage","device_id":"/","threshold":0,"duration_seconds":1}`
	f.http(t, operator, "POST", monitorPath, rule, 403)
	f.http(t, f.admin, "POST", monitorPath, rule, 200)
	if err := monitorExporter(t, f, 3)(f.admin); err != nil {
		t.Fatal(err)
	}
	query := monitorPath + "?cluster=dev&instance=local&type=app&asset_id=test-volume&origin=exporter&range=1h&metric=storage&device_id=%2F"
	read := func() monitorSeries {
		t.Helper()
		var result struct {
			Series []monitorSeries `json:"series"`
		}
		if err := json.Unmarshal(f.http(t, operator, "GET", query, "", 200), &result); err != nil || len(result.Series) != 1 {
			t.Fatalf("detail: %v", err)
		}
		return result.Series[0]
	}
	s := read()
	if len(s.Points) != 4 || len(s.Alerts) != 1 || s.Alerts[0].State != "open" || s.Unit != "bytes" || s.Latest.Value == nil || *s.Latest.Value <= 0 {
		t.Fatalf("expected real filesystem observations + alert: %+v", s)
	}
	write := func(at int64, status, value string, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"action":"ingest","cluster":"dev","instance":"local","samples":[{"type":"app","asset_id":"test-volume","metric":"storage","device_id":"/","unit":"bytes","at_ms":%d,"status":"%s","value":%s}]}`, at, status, value)
		f.http(t, f.admin, "POST", monitorPath, body, want)
	}
	at := time.Now().UnixMilli()
	write(at, "missing", "null", 200)
	write(at, "missing", "null", 200)
	write(at, "ok", "0", 409)
	s = read()
	if s.Alerts[0].State != "interrupted" || s.Latest.Value != nil || len(s.Points) != 5 {
		t.Fatalf("gap or duplicate mishandled: %+v", s)
	}
	f.http(t, f.admin, "POST", monitorPath, strings.Replace(rule, `"duration_seconds":1`, `"duration_seconds":0`, 1), 400)
	write(at+60000, "ok", "1", 400)
	retiredBody := f.http(t, f.admin, "POST", monitorPath, `{"action":"collect","cluster":"dev","instance":"local","namespace":"orders"}`, 400)
	if !strings.Contains(string(retiredBody), `"native_collect_removed"`) {
		t.Fatalf("expected native_collect_removed error, got %s", retiredBody)
	}
	f.http(t, operator, "POST", monitorPath, `{"action":"collect","cluster":"dev","instance":"local","namespace":"orders"}`, 400)
	f.http(t, f.admin, "POST", monitorPath, strings.Replace(rule, "local", "never-registered", 1), 404)
	f.http(t, operator, "GET", monitorPath+"?cluster=dev&instance=local&range=invalid", "", 400)
	opAuth, err := f.store.VerifyUserToken(operator.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Collection("targets").DeleteMany(context.Background(), bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: opAuth.UserID},
	}); err != nil {
		t.Fatal(err)
	}
	f.http(t, operator, "GET", query, "", 403)
}
func TestAssetMonitorNativeCollectRejectedWith400(t *testing.T) {
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	inventoryTestAgent(t, f, "local")
	srv := httptest.NewServer(http.HandlerFunc(f.hub.HandleAssetMonitor))
	defer srv.Close()
	client := *f
	client.server = srv
	op := f.user(t, "sample-pods", ScopeGrant{Cluster: "dev", Instance: "local"})
	for _, mode := range []string{"", "host", "containers", "apps", "k8s_pods"} {
		body := `{"action":"collect","cluster":"dev","instance":"local","namespace":"orders"}`
		if mode != "" {
			body = fmt.Sprintf(`{"action":"collect","mode":%q,"cluster":"dev","instance":"local"}`, mode)
		}
		res := client.http(t, op, "POST", monitorPath, body, 400)
		if !strings.Contains(string(res), `"native_collect_removed"`) {
			t.Fatalf("mode %q: expected native_collect_removed, got %s", mode, res)
		}
	}

	// Node info sections vm_metrics / container_metrics / app_metrics must also be rejected on Agent.
	gw := &agentserver.Gateway{}
	for _, section := range []string{"vm_metrics", "container_metrics", "app_metrics"} {
		var got []byte
		gw.HandleToolNodeInfo(agentserver.ToolInvocation{
			Ctx:   t.Context(),
			ReqID: 1,
			Args:  []byte(fmt.Sprintf(`{"section":%q}`, section)),
			WriteJSON: func(v interface{}) {
				raw, _ := json.Marshal(v)
				got = raw
			},
			PushProgress: func(agentserver.NotificationEvent) {},
		})
		if !strings.Contains(string(got), "unsupported node info section") {
			t.Fatalf("section %q: expected unsupported node info section, got %s", section, got)
		}
	}
}

func TestAssetMonitorScopeHistoryAndRecovery(t *testing.T) {
	f := monitorFixture(t)
	now := time.Now().UTC()
	if _, err := f.store.Collection("targets").InsertOne(context.Background(), buildMongoAgentStatusDoc(AgentStatus{
		Cluster: "dev", Instance: "local", Status: "online",
	}, now)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Collection("assets").InsertOne(context.Background(), mongoClusterSourceDoc{
		ID:        "cluster_inventory_source:dev/local",
		Kind:      "cluster_inventory_source",
		Status:    "verified",
		UpdatedAt: "now",
		Target:    mongoResourceCatalogTarget{Cluster: "dev", Instance: "local"},
		Source: mongoClusterInventorySourceRecord{
			Cluster:    "dev",
			Instance:   "local",
			AssetID:    "C-1",
			Name:       "test",
			VerifiedAt: "now",
			VerifiedBy: "test",
			Scope:      "list_pods",
		},
	}); err != nil {
		t.Fatal(err)
	}
	reader := f.user(t, "series-reader", ScopeGrant{Cluster: "dev", Instance: "local"})
	route := monitorRequest{Action: "ingest", Cluster: "dev", Instance: "local", ClusterID: "C-1"}
	start := time.Now().Add(-2 * time.Hour).UnixMilli()
	value := 2.0
	write := func(want int, points ...monitorInput) {
		t.Helper()
		body := map[string]any{"action": "ingest", "cluster": route.Cluster, "instance": route.Instance, "cluster_id": route.ClusterID, "samples": points}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		f.http(t, f.admin, "POST", monitorPath, string(data), want)
	}
	for kind := range monitorKinds {
		for metric, unit := range monitorUnits {
			if strings.HasPrefix(metric, "disk_") || metric == "memory_limit" {
				continue // Machine disk I/O and container memory_limit have dedicated HTTP coverage.
			}
			if strings.HasPrefix(metric, "db_") && kind != "database" {
				continue // db_* metrics only exist on database assets.
			}
			p := monitorInput{monitorAsset: monitorAsset{Type: kind, AssetID: "asset-1"}, Metric: metric, Unit: unit, monitorPoint: monitorPoint{At: start, Status: "ok", Value: &value}}
			if metric == "storage_total" || metric == "storage_available" {
				p.DeviceID = "/"
			}
			if metric == "gpu" {
				p.DeviceID = "GPU-11111111-1111-1111-1111-111111111111"
			}
			write(200, p)
		}
	}
	base := monitorPath + "?cluster=dev&instance=local&cluster_id=C-1"
	list := f.http(t, reader, "GET", base, "", 200)
	var catalog struct{ Assets []monitorAsset }
	if json.Unmarshal(list, &catalog) != nil || len(catalog.Assets) != len(monitorKinds) {
		t.Fatalf("all monitor kinds: %s", list)
	}
	f.http(t, reader, "GET", strings.Replace(base, "C-1", "C-2", 1), "", 403)
	path := base + "&type=machine&asset_id=asset-1&origin=exporter"
	read := func(q string) []monitorSeries {
		t.Helper()
		var d struct{ Series []monitorSeries }
		if err := json.Unmarshal(f.http(t, reader, "GET", path+q, "", 200), &d); err != nil {
			t.Fatal(err)
		}
		return d.Series
	}
	for _, s := range read("&range=6h") {
		if len(s.Points) != 1 || s.Unit != monitorUnits[s.Metric] || !s.Stale {
			t.Fatalf("series %+v", s)
		}
	}
	if got := read("&range=1h&metric=cpu"); len(got) != 1 || len(got[0].Points) != 0 {
		t.Fatal("time filter")
	}
	p := monitorInput{monitorAsset: monitorAsset{Type: "machine", AssetID: "asset-1"}, Metric: "cpu", Unit: "cores", monitorPoint: monitorPoint{At: start + 1000, Value: &value, Status: "ok"}}
	bad := p
	bad.At = start
	write(200, bad)
	other := 9.
	bad.Value = &other
	write(409, p, bad)
	if len(read("&range=6h&metric=cpu")[0].Points) != 1 {
		t.Fatal("partial batch committed")
	}
	rule := `{"cluster":"dev","instance":"local","type":"machine","asset_id":"asset-1","origin":"exporter","metric":"cpu","action":"rule","threshold":1,"duration_seconds":1}`
	f.http(t, f.admin, "POST", monitorPath, rule, 200)
	// Move the fixture's rule effective time to exercise a six-minute gap without a wall-clock wait.
	if _, err := f.store.Collection("observations").UpdateMany(context.Background(), bson.D{
		{Key: "kind", Value: "asset_monitor_rule"},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "rule.effective_ms", Value: start},
	}}}); err != nil {
		t.Fatal(err)
	}
	write(200, p)
	p.At += 1000
	write(200, p)
	p.At += 1000
	low := 0.
	p.Value = &low
	write(200, p)
	p.At += 1000
	p.Value = &value
	write(200, p)
	p.At += 360000
	write(200, p)
	p.At += 1000
	write(200, p)
	alerts := read("&range=6h&metric=cpu")[0].Alerts
	if len(alerts) != 2 || alerts[1].State != "recovered" || alerts[0].State != "interrupted" || alerts[0].Opened != p.At {
		t.Fatalf("hold/reset/recovery: %+v", alerts)
	}
}

const gpuA = "GPU-11111111-1111-1111-1111-111111111111"
const gpuB = "GPU-22222222-2222-2222-2222-222222222222"

func monitorGPUFixture(t *testing.T) (*executionLifecycleFixture, func(CreatedToken, ...string) error) {
	t.Helper()
	f := monitorFixture(t)
	if _, err := f.store.Collection("targets").InsertOne(context.Background(), buildMongoAgentStatusDoc(AgentStatus{
		Cluster: "dev", Instance: "local", Status: "online",
	}, time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(f.hub.HandleAssetMonitor))
	t.Cleanup(tlsSrv.Close)
	client := tlsSrv.Client()
	return f, func(token CreatedToken, args ...string) error {
		t.Helper()
		firstGPU := os.Getenv("FIRST_GPU")
		secondGPU := os.Getenv("SECOND_GPU")
		dropB := os.Getenv("DROP_B") != ""
		count := 1
		gpuArgs := []string{}
		for i := 0; i < len(args); i++ {
			if args[i] == "--count" && i+1 < len(args) {
				_, _ = fmt.Sscanf(args[i+1], "%d", &count)
				i++
			} else if args[i] == "--gpu" && i+1 < len(args) {
				gpuArgs = append(gpuArgs, args[i+1])
				i++
			}
		}
		for c := 0; c < count; c++ {
			if c > 0 {
				time.Sleep(1100 * time.Millisecond)
			} else {
				time.Sleep(20 * time.Millisecond)
			}
			at := time.Now().UnixMilli()
			var samples []monitorInput
			for _, g := range gpuArgs {
				id := g
				if g == "0" && firstGPU != "" {
					id = firstGPU
				} else if g == "1" && secondGPU != "" {
					id = secondGPU
				}
				if dropB && id == gpuB {
					samples = append(samples, monitorInput{
						monitorAsset: monitorAsset{Type: "app", AssetID: "dual-host"},
						Metric:       "gpu", DeviceID: id, Unit: "%",
						monitorPoint: monitorPoint{At: at, Status: "missing"},
					})
					continue
				}
				val := 12.0
				if id == gpuA {
					val = 81.0
				}
				samples = append(samples, monitorInput{
					monitorAsset: monitorAsset{Type: "app", AssetID: "dual-host"},
					Metric:       "gpu", DeviceID: id, Unit: "%",
					monitorPoint: monitorPoint{At: at, Status: "ok", Value: &val},
				})
			}
			body, _ := json.Marshal(map[string]any{"action": "ingest", "cluster": "dev", "instance": "local", "samples": samples})
			req, err := http.NewRequest(http.MethodPost, tlsSrv.URL+monitorPath, bytes.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token.Plaintext)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("ingest status %d", resp.StatusCode)
			}
		}
		return nil
	}
}
func monitorGPUSeries(t *testing.T, f *executionLifecycleFixture, device string) []monitorSeries {
	t.Helper()
	query := monitorPath + "?cluster=dev&instance=local&type=app&asset_id=dual-host&origin=exporter&metric=gpu"
	if device != "" {
		query += "&device_id=" + device
	}
	var result struct{ Series []monitorSeries }
	if err := json.Unmarshal(f.http(t, f.admin, "GET", query, "", 200), &result); err != nil {
		t.Fatal(err)
	}
	return result.Series
}
func TestAssetMonitorDualGPUCollectorHTTP(t *testing.T) {
	f, collect := monitorGPUFixture(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FIRST_GPU", gpuA)
	t.Setenv("SECOND_GPU", gpuB)
	// The fixture replaces only the NVIDIA driver output. The production Python
	// collector, HTTPS bearer authentication, MongoDB store and rule engine run normally.
	driver := `#!/bin/sh
[ "$1" = -i ] && [ "$4" = --format=csv,noheader,nounits ] || exit 2
case "$2:$3" in
  0:--query-gpu=uuid) echo "$FIRST_GPU";;
  1:--query-gpu=uuid) echo "$SECOND_GPU";;
  ` + gpuA + `:--query-gpu=uuid,utilization.gpu) echo '` + gpuA + `, 81';;
  ` + gpuB + `:--query-gpu=uuid,utilization.gpu) [ -z "$DROP_B" ] || exit 3; echo '` + gpuB + `, 12';;
  *) exit 2;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "nvidia-smi"), []byte(driver), 0755); err != nil {
		t.Fatal(err)
	}
	if err := collect(f.admin, "--gpu", "0", "--gpu", "1"); err != nil {
		t.Fatal(err)
	}
	both := monitorGPUSeries(t, f, "")
	if len(both) != 2 || both[0].DeviceID != gpuA || both[1].DeviceID != gpuB || *both[0].Latest.Value != 81 || *both[1].Latest.Value != 12 {
		t.Fatalf("initial device split: %+v", both)
	}
	rule := `{"cluster":"dev","instance":"local","type":"app","asset_id":"dual-host","origin":"exporter","metric":"gpu","action":"rule","threshold":50,"duration_seconds":1`
	f.http(t, f.admin, "POST", monitorPath, rule+"}", 400)
	for _, id := range []string{gpuA, gpuB} {
		f.http(t, f.admin, "POST", monitorPath, rule+`,"device_id":"`+id+`"}`, 200)
	}
	t.Setenv("FIRST_GPU", gpuB)
	t.Setenv("SECOND_GPU", gpuA)
	if err := collect(f.admin, "--gpu", "0", "--gpu", "1", "--interval-seconds", "1", "--count", "3"); err != nil {
		t.Fatal(err)
	}
	av, bv := monitorGPUSeries(t, f, gpuA), monitorGPUSeries(t, f, gpuB)
	if len(av) != 1 || len(bv) != 1 || len(av[0].Alerts) != 1 || av[0].Alerts[0].State != "open" || len(bv[0].Alerts) != 0 || av[0].Rule == nil || bv[0].Rule == nil {
		t.Fatalf("device-specific alerts: %+v / %+v", av, bv)
	}
	for _, s := range []monitorSeries{av[0], bv[0]} {
		if len(s.Points) != 4 {
			t.Fatalf("points: %+v", s)
		}
		for _, p := range s.Points {
			if *p.Value != *s.Latest.Value {
				t.Fatal("index swap crossed device histories")
			}
		}
	}
	t.Setenv("DROP_B", "1")
	if err := collect(f.admin, "--gpu", gpuA, "--gpu", gpuB); err != nil {
		t.Fatal(err)
	}
	if monitorGPUSeries(t, f, gpuB)[0].Latest.Status != "missing" || monitorGPUSeries(t, f, gpuA)[0].Latest.Status != "ok" {
		t.Fatal("missing sample crossed device histories")
	}
	p := monitorInput{monitorAsset: monitorAsset{Type: "app", AssetID: "dual-host"}, Metric: "gpu", Unit: "%", monitorPoint: monitorPoint{At: time.Now().UnixMilli(), Status: "ok"}}
	v := 11.
	p.Value = &v
	post := func(points []monitorInput, want int) {
		body, _ := json.Marshal(map[string]any{"cluster": "dev", "instance": "local", "action": "ingest", "samples": points})
		f.http(t, f.admin, "POST", monitorPath, string(body), want)
	}
	post([]monitorInput{p}, 400)
	p.DeviceID = "0"
	post([]monitorInput{p}, 400)
	a, b := p, p
	a.DeviceID = gpuA
	b.DeviceID = gpuB
	post([]monitorInput{a, b}, 200)
	post([]monitorInput{a, b}, 200)
	if monitorGPUSeries(t, f, gpuA)[0].Latest.At != p.At || monitorGPUSeries(t, f, gpuB)[0].Latest.At != p.At {
		t.Fatal("same host and timestamp must accept both cards")
	}
}

func TestAssetMonitorDualGPUHardware(t *testing.T) {
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		t.Skip("no local NVIDIA driver")
	}
	out, err := exec.Command("nvidia-smi", "--query-gpu=uuid", "--format=csv,noheader,nounits").Output()
	if err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(string(out))
	if len(ids) < 2 {
		t.Skip("requires two local NVIDIA GPUs")
	}
	f, collect := monitorGPUFixture(t)
	if err := collect(f.admin, "--gpu", ids[0], "--gpu", ids[1]); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:2] {
		series := monitorGPUSeries(t, f, id)
		if len(series) != 1 || series[0].DeviceID != id || series[0].Latest.Status != "ok" || series[0].Latest.Value == nil {
			t.Fatalf("hardware sample for %s: %+v", id, series)
		}
	}
}

func TestAssetMonitorDeleteRuleHTTP(t *testing.T) {
	f := monitorFixture(t)
	if _, err := f.store.Collection("targets").InsertOne(context.Background(), buildMongoAgentStatusDoc(AgentStatus{
		Cluster: "dev", Instance: "local", Status: "online",
	}, time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	viewer := f.user(t, "rule-viewer", ScopeGrant{Cluster: "dev", Instance: "local"})
	t0 := time.Now().Add(-10 * time.Second).UnixMilli()
	ingest := func(at int64, val float64) {
		body := fmt.Sprintf(`{"action":"ingest","cluster":"dev","instance":"local","samples":[{"type":"machine","asset_id":"vm-del","metric":"cpu","unit":"cores","at_ms":%d,"status":"ok","value":%v}]}`, at, val)
		f.http(t, f.admin, "POST", monitorPath, body, 200)
	}
	readSeries := func() monitorSeries {
		t.Helper()
		var detail struct{ Series []monitorSeries }
		raw := f.http(t, f.admin, "GET", monitorPath+"?cluster=dev&instance=local&type=machine&asset_id=vm-del&origin=exporter&metric=cpu", "", 200)
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.Series) != 1 {
			t.Fatalf("want 1 series, got %+v", detail.Series)
		}
		return detail.Series[0]
	}

	ingest(t0, 2.0)
	f.http(t, f.admin, "POST", monitorPath, `{"action":"rule","cluster":"dev","instance":"local","type":"machine","asset_id":"vm-del","origin":"exporter","metric":"cpu","threshold":1.0,"duration_seconds":1}`, 200)
	time.Sleep(20 * time.Millisecond)
	t1 := time.Now().UnixMilli()
	ingest(t1, 3.0)
	time.Sleep(1100 * time.Millisecond)
	t2 := time.Now().UnixMilli()
	ingest(t2, 3.5)

	before := readSeries()
	if before.Rule == nil || len(before.Alerts) != 1 || before.Alerts[0].State != "open" {
		t.Fatalf("expected active rule and open alert before delete, got %+v", before)
	}

	delPayload := `{"action":"delete_rule","cluster":"dev","instance":"local","type":"machine","asset_id":"vm-del","origin":"exporter","metric":"cpu"}`
	// Non-admin rejected.
	f.http(t, viewer, "POST", monitorPath, delPayload, 403)
	// Rejects extra threshold/duration fields on delete_rule.
	f.http(t, f.admin, "POST", monitorPath, `{"action":"delete_rule","cluster":"dev","instance":"local","type":"machine","asset_id":"vm-del","origin":"exporter","metric":"cpu","threshold":1.0}`, 400)
	// Missing series returns 404.
	f.http(t, f.admin, "POST", monitorPath, `{"action":"delete_rule","cluster":"dev","instance":"local","type":"machine","asset_id":"no-such-vm","origin":"exporter","metric":"cpu"}`, 404)
	// Admin deletes rule and closes open alert as reconfigured.
	f.http(t, f.admin, "POST", monitorPath, delPayload, 200)
	// Idempotent second delete succeeds.
	f.http(t, f.admin, "POST", monitorPath, delPayload, 200)

	after := readSeries()
	if after.Rule != nil {
		t.Fatalf("expected rule removed, got %+v", after.Rule)
	}
	if len(after.Alerts) != 1 || after.Alerts[0].State != "reconfigured" || after.Alerts[0].Ended == nil {
		t.Fatalf("expected open alert closed as reconfigured, got %+v", after.Alerts)
	}

	// Subsequent high sample does not reopen an alert after rule deletion.
	ingest(time.Now().UnixMilli(), 9.0)
	final := readSeries()
	if len(final.Alerts) != 1 || final.Alerts[0].State != "reconfigured" {
		t.Fatalf("alert must stay closed after rule deletion, got %+v", final.Alerts)
	}
}

func TestBuildMonitorOverviewDeduplicatesHistoricalNativeAndSkillSnapshots(t *testing.T) {
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	inventoryTestAgent(t, f, "local")

	// Verify BuildMonitorOverview still renders historical snapshots and deduplicates
	// Skill-First vs historical native host rows for the same target without double-counting.
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	vCPU, vCPU8, vCPUPct, vMem, vMemTot16, vMemPct50, vDiskTot, vDiskUsed, vDiskPct90, vNet, vLat, vErr := 7.2, 8.0, 90.0, float64(8<<30), float64(16<<30), 50.0, float64(100<<30), float64(90<<30), 90.0, 2048.0, 12.5, 0.0
	contMem, contMemTot, contMemPct, podCPU, podMem := float64(128<<20), float64(512<<20), 25.0, 0.25, float64(64<<20)
	vmCPU := int64(8)
	vmMem := float64(16)
	vmDisk := float64(200)
	if _, err := f.store.Collection("assets").InsertOne(t.Context(), mongoInventoryMachineDoc{
		ID:        "inventory_machine:vm-01",
		Kind:      "inventory_machine",
		Status:    "active",
		UpdatedAt: "2026-11-28T00:00:00Z",
		Target:    mongoResourceCatalogTarget{Cluster: "dev", Instance: "local"},
		Machine: mongoMachineAssetRecord{
			AssetID:   "vm-01",
			Name:      "业务节点 01",
			Kind:      "vm",
			Address:   "10.0.0.10",
			CPUCount:  &vmCPU,
			MemoryGiB: &vmMem,
			DiskGiB:   &vmDisk,
			Cluster:   "dev",
			Instance:  "local",
			CreatedAt: "2026-11-28T00:00:00Z",
			Active:    true,
			Tags:      []string{"env=prod"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	olderCores, olderUsed, olderMemTot := 8.0, 2.0, float64(16<<30)
	for i, snap := range []struct {
		runID string
		rec   monitorResourceSnapshot
	}{
		{
			runID: "run-older",
			rec: monitorResourceSnapshot{
				Cluster:          "dev",
				Instance:         "local",
				AssetID:          "inspect-host",
				AssetName:        "local (inspect-host)",
				AssetKind:        "skill",
				Strategy:         "skill:inspect-host",
				CollectorMethod:  "agent_skill",
				CollectedAtMs:    nowMs - 30_000,
				Status:           "ok",
				CPUCores:         &olderUsed,
				CPUTotalCores:    &olderCores,
				MemoryTotalBytes: &olderMemTot,
				Tags:             []string{},
				Details:          map[string]any{"source": "inspection_metrics"},
			},
		},
		{
			rec: monitorResourceSnapshot{
				Cluster:          "dev",
				Instance:         "local",
				AssetID:          "local:containers",
				AssetName:        "local 容器 (docker)",
				AssetKind:        "container",
				Strategy:         "container_stats",
				CollectorMethod:  "container_stats",
				CollectedAtMs:    nowMs,
				Status:           "ok",
				MemoryUsedBytes:  &contMem,
				MemoryTotalBytes: &contMemTot,
				MemoryPercent:    &contMemPct,
				Tags:             []string{},
				Details:          map[string]any{"source": "asset_monitor_collect"},
			},
		},
		{
			rec: monitorResourceSnapshot{
				Cluster:         "dev",
				Instance:        "local",
				AssetID:         "k8s-ns:orders",
				AssetName:       "dev/orders Pods",
				AssetKind:       "app",
				Strategy:        "k8s_top",
				CollectorMethod: "k8s_api",
				CollectedAtMs:   nowMs,
				Status:          "ok",
				CPUCores:        &podCPU,
				MemoryUsedBytes: &podMem,
				Tags:            []string{},
				Details:         map[string]any{"source": "asset_monitor_collect", "namespace": "orders", "pod_count": 1},
			},
		},
		{
			rec: monitorResourceSnapshot{
				Cluster:          "dev",
				Instance:         "local",
				AssetID:          "vm-01",
				AssetName:        "业务节点 01",
				AssetKind:        "vm",
				Strategy:         "agent_host",
				CollectorMethod:  "agent_host",
				CollectedAtMs:    nowMs,
				Status:           "warning",
				CPUCores:         &vCPU,
				CPUTotalCores:    &vCPU8,
				CPUPercent:       &vCPUPct,
				MemoryUsedBytes:  &vMem,
				MemoryTotalBytes: &vMemTot16,
				MemoryPercent:    &vMemPct50,
				DiskTotalBytes:   &vDiskTot,
				DiskUsedBytes:    &vDiskUsed,
				DiskPercent:      &vDiskPct90,
				NetBytesPerSec:   &vNet,
				Tags:             []string{"env=prod"},
				Details:          map[string]any{"source": "asset_monitor_collect"},
			},
		},
		{
			rec: monitorResourceSnapshot{
				Cluster:         "dev",
				Instance:        "local",
				AssetID:         "portal.local",
				AssetName:       "portal.local",
				AssetKind:       "app",
				Strategy:        "app_probe",
				CollectorMethod: "app_probe",
				CollectedAtMs:   nowMs,
				Status:          "ok",
				ResponseTimeMs:  &vLat,
				ErrorRate:       &vErr,
				Tags:            []string{},
				Details:         map[string]any{"source": "asset_monitor_collect"},
			},
		},
	} {
		if _, err := f.store.Collection("runs").InsertOne(t.Context(), buildMongoMonitorSnapshotDoc(snap.runID, int64(i+1), snap.rec, now)); err != nil {
			t.Fatal(err)
		}
	}

	adminAuth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatalf("resolve admin user_id: %v", err)
	}
	overview, err := f.hub.BuildMonitorOverview(t.Context(), adminAuth, "1h", "", "", "")
	if err != nil {
		t.Fatalf("BuildMonitorOverview failed: %v", err)
	}
	var foundContainer, foundK8sPodsApp, foundHost, foundApp, foundSkillHost bool
	for _, r := range overview.Resources {
		if r.AssetKind == "container" && r.AssetID == "local:containers" && r.CollectorMethod == "container_stats" {
			foundContainer = true
			if r.MemoryPercent == nil || *r.MemoryPercent < 24 || *r.MemoryPercent > 26 {
				t.Fatalf("expected bridged container memory percent ~25%%, got %+v", r.MemoryPercent)
			}
		}
		if r.AssetKind == "app" && r.AssetID == "k8s-ns:orders" && r.CollectorMethod == "k8s_api" {
			foundK8sPodsApp = true
			if r.CPUCores == nil || *r.CPUCores != 0.25 {
				t.Fatalf("expected bridged k8s pod cpu 0.25, got %+v", r.CPUCores)
			}
		}
		if r.AssetKind == "vm" && r.AssetID == "vm-01" && r.CollectorMethod == "agent_host" {
			foundHost = true
			if r.DiskPercent == nil || *r.DiskPercent < 89.9 || *r.DiskPercent > 90.1 {
				t.Fatalf("expected bridged host disk percent 90%%, got %+v", r.DiskPercent)
			}
			if r.CPUPercent == nil || *r.CPUPercent < 89.9 || *r.CPUPercent > 90.1 {
				t.Fatalf("expected bridged host cpu percent 90%%, got %+v", r.CPUPercent)
			}
			if r.Status != "warning" {
				t.Fatalf("expected bridged host warning status at 90%% usage, got %q", r.Status)
			}
			if len(r.Tags) != 1 || r.Tags[0] != "env=prod" {
				t.Fatalf("expected bridged host tags [env=prod], got %+v", r.Tags)
			}
		}
		if r.AssetKind == "app" && r.AssetID == "portal.local" && r.CollectorMethod == "app_probe" {
			foundApp = true
			if r.ResponseTimeMs == nil || *r.ResponseTimeMs != 12.5 {
				t.Fatalf("expected bridged app latency 12.5ms, got %+v", r.ResponseTimeMs)
			}
		}
		if r.AssetKind == "skill" && r.AssetID == "inspect-host" {
			foundSkillHost = true
		}
	}
	if !foundContainer || !foundK8sPodsApp || !foundHost || !foundApp {
		t.Fatalf("expected native collect to bridge into monitor_resource_snapshots (container=%v k8sPodsApp=%v host=%v app=%v); resources=%+v",
			foundContainer, foundK8sPodsApp, foundHost, foundApp, overview.Resources)
	}
	if foundSkillHost {
		t.Fatalf("expected older skill:inspect-host snapshot to be deduplicated against fresher native host snapshot; resources=%+v", overview.Resources)
	}
	if overview.Summary.TotalCPUCores != 8 {
		t.Fatalf("expected deduplicated TotalCPUCores=8 (no double-counting), got %v", overview.Summary.TotalCPUCores)
	}
	if overview.ByKind["k8s"] != 0 {
		t.Fatalf("expected native k8s_pods namespace snapshot not to inflate k8s cluster count, got by_kind[k8s]=%d", overview.ByKind["k8s"])
	}
}

func TestAssetMonitorInternalErrorLoggedAndReturns503(t *testing.T) {
	f := monitorFixture(t)
	now := time.Now().UTC()
	if _, err := f.store.Collection("targets").InsertOne(context.Background(), buildMongoAgentStatusDoc(AgentStatus{
		Cluster: "dev", Instance: "local", Status: "online",
	}, now)); err != nil {
		t.Fatal(err)
	}
	// Seed a malformed asset_monitor_series document (non-int64 series.id) so ReadAssetMonitor
	// triggers an unexpected internal decode error.
	if _, err := f.store.Collection("observations").InsertOne(context.Background(), bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "updated_at", Value: formatTime(now)},
		{Key: "series", Value: bson.D{
			{Key: "id", Value: "corrupt-not-int64"},
			{Key: "cluster", Value: "dev"},
			{Key: "instance", Value: "local"},
			{Key: "type", Value: "app"},
			{Key: "asset_id", Value: "order-api"},
			{Key: "namespace", Value: "orders"},
			{Key: "origin", Value: "k8s_top"},
			{Key: "metric", Value: "cpu"},
			{Key: "device_id", Value: ""},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	body := f.http(t, f.admin, "GET", monitorPath+"?cluster=dev&instance=local&type=app&asset_id=order-api&namespace=orders&origin=k8s_top", "", 503)
	if !strings.Contains(string(body), `"asset_monitor_unavailable"`) {
		t.Fatalf("expected asset_monitor_unavailable response, got %s", body)
	}
	if !strings.Contains(logBuf.String(), "asset monitor GET internal error:") {
		t.Fatalf("expected Gateway log to capture internal asset monitor error, got %q", logBuf.String())
	}
}
