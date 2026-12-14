package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func machineDiagnosticFixture(t *testing.T) (*executionLifecycleFixture, string, int64) {
	t.Helper()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	ctx := context.Background()
	root := t.TempDir()
	t.Setenv("DOOPS_MACHINE_DIAGNOSTICS_ROOT", root)
	at := time.Now().Add(-time.Minute).UnixMilli()
	fp := strings.Repeat("a", 64)
	now := formatTime(time.Now().UTC())
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:host1",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Machine:   mongoMachineAssetRecord{AssetID: "host1", Name: "Host One", Kind: "physical", Cluster: "east", Instance: "a", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:host2",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Machine:   mongoMachineAssetRecord{AssetID: "host2", Name: "Host Two", Kind: "physical", Cluster: "east", Instance: "a", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:host3",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "b"},
			Machine:   mongoMachineAssetRecord{AssetID: "host3", Name: "Other", Kind: "physical", Cluster: "east", Instance: "b", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoClusterSourceDoc{
			ID:        "cluster_inventory_source:east/a",
			Kind:      "cluster_inventory_source",
			Status:    "verified",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Source:    mongoClusterInventorySourceRecord{Cluster: "east", Instance: "a", AssetID: "source-a", Name: "East", VerifiedAt: "2020-01-01", VerifiedBy: "test", Scope: "list_pods"},
		},
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:sys",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: now,
			System:    mongoBusinessSystemDetail{AssetID: "sys", Name: "Orders", Owner: "Team", Active: true, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID:         "inventory_business_deployment:sys:east/a:orders:app:orders-db",
			Kind:       "inventory_business_deployment",
			Status:     "verified",
			UpdatedAt:  now,
			Target:     mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys", Cluster: "east", Instance: "a", Namespace: "orders", Application: "app", DatabaseName: "orders-db", VerifiedAt: "2020-02-01T00:00:00Z", VerifiedBy: "reviewer"},
		},
		mongoMachineDiagnosticBindingDoc{
			ID:        "machine_diagnostic_binding:host1:east/a",
			Kind:      "machine_diagnostic_binding",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Binding:   mongoMachineDiagnosticBindingRecord{AssetID: "host1", Cluster: "east", Instance: "a", HostSHA256: fp},
		},
		mongoMachineDiagnosticBindingDoc{
			ID:        "machine_diagnostic_binding:host2:east/a",
			Kind:      "machine_diagnostic_binding",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Binding:   mongoMachineDiagnosticBindingRecord{AssetID: "host2", Cluster: "east", Instance: "a", HostSHA256: strings.Repeat("b", 64)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Collection("observations").InsertMany(ctx, []any{
		mongoAssetMonitorSeriesDoc{
			Kind:      "asset_monitor_series",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "east", Instance: "a"},
			Series: mongoAssetMonitorSeriesRecord{
				ID: 1, Cluster: "east", Instance: "a", Namespace: "orders", Type: "app", AssetID: "app", Origin: "exporter", Metric: "memory",
			},
		},
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "updated_at", Value: now},
			{Key: "target", Value: mongoResourceCatalogTarget{Cluster: "east", Instance: "a"}},
			{Key: "sample", Value: bson.D{
				{Key: "series_id", Value: int64(1)},
				{Key: "namespace", Value: "orders"},
				{Key: "type", Value: "app"},
				{Key: "asset_id", Value: "app"},
				{Key: "origin", Value: "exporter"},
				{Key: "metric", Value: "memory"},
				{Key: "device_id", Value: ""},
				{Key: "at_ms", Value: at - 1000},
				{Key: "status", Value: "ok"},
				{Key: "value", Value: float64(500)},
			}},
		},
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "updated_at", Value: now},
			{Key: "target", Value: mongoResourceCatalogTarget{Cluster: "east", Instance: "a"}},
			{Key: "sample", Value: bson.D{
				{Key: "series_id", Value: int64(1)},
				{Key: "namespace", Value: "orders"},
				{Key: "type", Value: "app"},
				{Key: "asset_id", Value: "app"},
				{Key: "origin", Value: "exporter"},
				{Key: "metric", Value: "memory"},
				{Key: "device_id", Value: ""},
				{Key: "at_ms", Value: at + 5000},
				{Key: "status", Value: "ok"},
				{Key: "value", Value: float64(999)},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sample := diagnosticSample{AssetID: "host1", Cluster: "east", Instance: "a", Fingerprint: fp, At: at, Source: "host-procfs", OS: "linux", Version: "1", Kernel: "6.8", BootAt: at/1000 - 200, BootID: "12345678-1234-1234-1234-123456789012"}
	small, big, start := int64(1), int64(24<<20), int64(350)
	sample.Processes = []diagnosticProcess{{PID: 1, Name: "app", Start: &start, RSS: &small}, {PID: 22, Name: "worker", Start: &start, RSS: &big, Deployment: &diagnosticApp{SystemID: "sys", Namespace: "orders", Application: "app"}}, {PID: 23, Name: "app", Start: &start, RSS: &small, Deployment: &diagnosticApp{SystemID: "sys", Namespace: "billing", Application: "app"}}}
	raw, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "east/a/host1")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := strconv.FormatInt(at/60000%diagSlots, 10) + ".json"
	file := filepath.Join(dir, name)
	if err = os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return f, file, at
}

func TestMachineDiagnosticsHTTP(t *testing.T) {
	f, file, at := machineDiagnosticFixture(t)
	reader := f.user(t, "diag-reader", ScopeGrant{Cluster: "east", Instance: "a"})
	url := "/v1/assets/machine-diagnostics?cluster=east&instance=a&asset_id=host1&range=6h&to_ms=" + strconv.FormatInt(at, 10)
	get := func(url string, status int) string {
		t.Helper()
		return string(f.http(t, reader, "GET", url, "", status))
	}
	var details struct {
		Sample diagnosticSample `json:"sample"`
		From   int64            `json:"from_ms"`
		To     int64            `json:"to_ms"`
	}
	if err := json.Unmarshal([]byte(get(url, 200)), &details); err != nil {
		t.Fatal(err)
	}
	p := details.Sample.Processes
	if len(p) != 3 || p[0].PID != 22 || p[0].Deployment == nil || p[1].Deployment != nil || p[2].Deployment != nil || details.To != at || details.To-details.From != 6*time.Hour.Milliseconds() {
		t.Fatalf("incorrect scope or ordering %+v", details)
	}
	detail := url + "&at_ms=" + strconv.FormatInt(at, 10) + "&pid=22&start_ticks=350"
	app := get(detail, 200)
	if !strings.Contains(app, "orders-db") || !strings.Contains(app, `"value":500`) || strings.Contains(app, `"value":999`) || strings.Contains(app, "host_sha256") {
		t.Fatalf("application not scoped to exact window: %s", app)
	}
	get(strings.Replace(detail, "&start_ticks=350", "&start_ticks=351", 1), 404)
	get(strings.Replace(detail, "pid=22", "pid=1", 1), 404)
	get(strings.Replace(url, "instance=a", "instance=b", 1), 403)
	get(strings.Replace(url, "host1", "host3", 1), 404)
	get(url+"&range=7d", 400)
	f.http(t, reader, "PUT", url, "{}", 405)
	if gap := get(strings.Replace(url, "host1", "host2", 1), 200); !strings.Contains(gap, "sample_missing") {
		t.Fatal(gap)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	wrong := filepath.Join(filepath.Dir(filepath.Dir(file)), "host2", filepath.Base(file))
	if err := os.MkdirAll(filepath.Dir(wrong), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrong, []byte(strings.Replace(string(data), `"host1"`, `"host2"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	get(strings.Replace(url, "host1", "host2", 1), 503)
	ctx := context.Background()
	if _, err = f.store.Collection("assets").DeleteMany(ctx, bson.D{{Key: "kind", Value: "inventory_business_deployment"}}); err != nil {
		t.Fatal(err)
	}
	get(detail, 404)
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.cluster", Value: "east"},
		{Key: "grant.instance", Value: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	get(url, 403)
}

func TestMachineDiagnosticsComparisonHTTP(t *testing.T) {
	f, file, at := machineDiagnosticFixture(t)
	reader := f.user(t, "diag-compare", ScopeGrant{Cluster: "east", Instance: "a"})
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var current diagnosticSample
	if err = json.Unmarshal(data, &current); err != nil {
		t.Fatal(err)
	}
	count := func(n int64) *int64 { return &n }
	current.CPUTotal = count(200)
	current.CPUIdle = count(80)
	save := func(v diagnosticSample) string {
		t.Helper()
		p := filepath.Join(filepath.Dir(file), strconv.FormatInt(v.At/60000%diagSlots, 10)+".json")
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	save(current)
	for _, tc := range []struct {
		status      string
		minutes     int64
		boot        string
		total, idle *int64
		percentage  float64
	}{
		{"ok", 1, current.BootID, count(100), count(30), 50},
		{"unknown", 1, current.BootID, nil, nil, 0},
		{"gap", 6, current.BootID, count(100), count(30), 0},
		{"reboot", 1, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", count(100), count(30), 0},
		{"counter_discontinuity", 1, current.BootID, count(201), count(80), 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			prev := current
			prev.At -= tc.minutes * 60000
			prev.BootAt = prev.At/1000 - 100
			prev.BootID = tc.boot
			prev.CPUTotal, prev.CPUIdle = tc.total, tc.idle
			p := save(prev)
			defer os.Remove(p)
			body := f.http(t, reader, "GET", "/v1/assets/machine-diagnostics?asset_id=host1&cluster=east&instance=a&range=1h&to_ms="+strconv.FormatInt(at, 10), "", 200)
			var report struct {
				Comparison struct {
					Status   string
					Percent  *float64 `json:"cpu_percent"`
					Previous struct {
						At   int64  `json:"at_ms"`
						Used *int64 `json:"memory_used_bytes"`
					}
				}
			}
			if err := json.Unmarshal(body, &report); err != nil {
				t.Fatal(err)
			}
			c := report.Comparison
			if c.Status != tc.status || c.Previous.At != prev.At || c.Previous.Used != nil || (c.Percent != nil) != (tc.status == "ok") || (c.Percent != nil && *c.Percent != tc.percentage) {
				t.Fatalf("unexpected comparison: %+v", c)
			}
		})
	}
}
