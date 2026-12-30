package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/api"
)

func TestInspectHostClockSyncSkill(t *testing.T) {
	scriptPath := filepath.Join("skills_builtin", "inspect-host", "scripts", "inspect.sh")
	scriptBytes, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read inspect-host script: %v", err)
	}
	var machine inventoryMachine
	machine.AssetID = "srv-1"
	machine.Name = "node-1"
	machine.Cluster = "cluster-a"
	machine.Instance = "admin"
	if _, err := encodeSSHScriptCommand(string(scriptBytes), machine, "run_ref_host", nil); err != nil {
		t.Fatalf("encodeSSHScriptCommand(inspect-host) exceeded limit or failed: %v", err)
	}

	runHost := func(t *testing.T, chronycBody string, inputRefEpochMS string) map[string]any {
		t.Helper()
		dir := t.TempDir()
		if chronycBody != "" {
			if err := os.WriteFile(filepath.Join(dir, "chronyc"), []byte("#!/bin/sh\n"+chronycBody+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("sh", scriptPath)
		env := []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=dev",
			"DOOPS_TARGET_INSTANCE=node-1",
		}
		if inputRefEpochMS != "" {
			env = append(env, "DOOPS_INPUT_REF_EPOCH_MS="+inputRefEpochMS)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-host failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-host", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal host artifact: %v", err)
		}
		return doc
	}

	findClockCheck := func(t *testing.T, doc map[string]any) map[string]any {
		t.Helper()
		checks, _ := doc["checks"].([]any)
		for _, item := range checks {
			m, _ := item.(map[string]any)
			if m["id"] == "host.clock_sync" {
				return m
			}
		}
		t.Fatalf("missing host.clock_sync check in %#v", checks)
		return nil
	}
	findMetric := func(doc map[string]any, key string) (float64, bool) {
		metrics, _ := doc["metrics"].([]any)
		for _, item := range metrics {
			m, _ := item.(map[string]any)
			if m["key"] == key {
				v, _ := m["value"].(float64)
				return v, true
			}
		}
		return 0, false
	}

	nowMS := time.Now().UTC().UnixMilli()

	// The script only probes chronyc/timedatectl/ntpq on Linux hosts, so the
	// chronyc stub cases can only run there.
	requireLinuxNTPProbe := func(t *testing.T) {
		t.Helper()
		if runtime.GOOS != "linux" {
			t.Skip("inspect-host NTP probes run only on Linux")
		}
	}

	t.Run("healthy chrony tracking", func(t *testing.T) {
		requireLinuxNTPProbe(t)
		doc := runHost(t, `cat <<'EOF'
Reference ID    : A9FEA97B (ntp.example)
Stratum         : 3
System time     : 0.000420000 seconds fast of NTP time
Leap status     : Normal
EOF`, "")
		chk := findClockCheck(t, doc)
		if chk["status"] != "pass" {
			t.Fatalf("expected pass for healthy chrony, got %#v", chk)
		}
		if v, ok := findMetric(doc, "clock_offset_ms"); !ok || v > 1.0 {
			t.Fatalf("expected clock_offset_ms <= 1.0, got ok=%v v=%v", ok, v)
		}
	})

	t.Run("drifted chrony 12.5s triggers critical", func(t *testing.T) {
		requireLinuxNTPProbe(t)
		doc := runHost(t, `cat <<'EOF'
Reference ID    : A9FEA97B (ntp.example)
Stratum         : 3
System time     : 12.500000000 seconds fast of NTP time
Leap status     : Normal
EOF`, "")
		chk := findClockCheck(t, doc)
		if chk["status"] != "critical" || doc["status"] != "critical" {
			t.Fatalf("expected critical on 12.5s NTP offset, check=%#v doc.status=%v", chk, doc["status"])
		}
		if v, ok := findMetric(doc, "clock_offset_ms"); !ok || v < 12000 {
			t.Fatalf("expected clock_offset_ms >= 12000, got ok=%v v=%v", ok, v)
		}
	})

	t.Run("unsynchronised chrony triggers warning", func(t *testing.T) {
		requireLinuxNTPProbe(t)
		doc := runHost(t, `cat <<'EOF'
Reference ID    : 00000000 ()
Stratum         : 16
System time     : 0.000000000 seconds fast of NTP time
Leap status     : Not synchronised
EOF`, "")
		chk := findClockCheck(t, doc)
		if chk["status"] != "warning" {
			t.Fatalf("expected warning on unsynced chrony, got %#v", chk)
		}
	})

	t.Run("optional DOOPS_INPUT_REF_EPOCH_MS +175s skew triggers critical", func(t *testing.T) {
		doc := runHost(t, `exit 1`, fmt.Sprintf("%d", nowMS-175*1000))
		chk := findClockCheck(t, doc)
		if chk["status"] != "critical" || doc["status"] != "critical" {
			t.Fatalf("expected critical on +175s ref skew, check=%#v doc.status=%v", chk, doc["status"])
		}
		if v, ok := findMetric(doc, "clock_offset_ms"); !ok || v < 170000 {
			t.Fatalf("expected clock_offset_ms >= 170000, got ok=%v v=%v", ok, v)
		}
	})
}

func TestInspectK8sClusterNodeClockSkewSkill(t *testing.T) {
	scriptPath := filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh")
	runK8s := func(t *testing.T, kubectlScript string) (map[string]any, api.MonitorInspectCheck) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+kubectlScript+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=cluster-a",
			"DOOPS_TARGET_INSTANCE=admin",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal k8s artifact: %v", err)
		}
		if status := aggregateCheckStatus(parsed.Checks); status != doc["status"] {
			t.Fatalf("gateway aggregate status %q differs from skill status %v", status, doc["status"])
		}
		for _, check := range parsed.Checks {
			if check.ID == "k8s.clock_sync" {
				return doc, check
			}
		}
		t.Fatal("missing k8s.clock_sync check")
		return nil, api.MonitorInspectCheck{}
	}

	now := time.Now().UTC()
	fmtTS := func(offset time.Duration) string {
		return now.Add(offset).Format("2006-01-02T15:04:05.000000Z")
	}

	nodesJSON := `{"items":[
{"metadata":{"name":"cluster-node0011"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"cluster-node0012"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"master0002"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"node0013"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"node-down"},"status":{"conditions":[{"type":"Ready","status":"False"}]}}
]}`

	t.Run("detects +175s cluster clock split self-contained without env vars", func(t *testing.T) {
		leasesJSON := fmt.Sprintf(`{"items":[
{"metadata":{"name":"cluster-node0011"},"spec":{"renewTime":%q}},
{"metadata":{"name":"cluster-node0012"},"spec":{"renewTime":%q}},
{"metadata":{"name":"master0002"},"spec":{"renewTime":%q}},
{"metadata":{"name":"node0013"},"spec":{"renewTime":%q}},
{"metadata":{"name":"node-down"},"spec":{"renewTime":%q}}
]}`,
			fmtTS(175*time.Second),
			fmtTS(175*time.Second),
			fmtTS(175*time.Second),
			fmtTS(0),
			fmtTS(-600*time.Second),
		)
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) printf '%%s\n' '%s' ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, leasesJSON)

		doc, clockChk := runK8s(t, shim)
		if doc["status"] != "critical" {
			t.Fatalf("expected critical overall status on 175s cluster clock split, got %v (summary=%v)", doc["status"], doc["summary"])
		}
		if clockChk.Status != "critical" || monitorCheckIsNonAlert(clockChk) {
			t.Fatalf("expected critical k8s.clock_sync check, got %#v", clockChk)
		}
		detail := clockChk.Detail
		for _, wantNode := range []string{"cluster-node0011", "cluster-node0012", "master0002", "node0013"} {
			if !strings.Contains(detail, wantNode) {
				t.Fatalf("expected detail %q to surface node %q", detail, wantNode)
			}
		}
		if strings.Contains(detail, "node-down") {
			t.Fatalf("NotReady node must not appear in drifted clock detail: %q", detail)
		}
		rows, _ := doc["node_clock_skew"].([]any)
		if len(rows) != 4 {
			t.Fatalf("expected 4 Ready nodes in node_clock_skew, got %d (%#v)", len(rows), rows)
		}
		var maxMetric float64
		for _, item := range doc["metrics"].([]any) {
			m, _ := item.(map[string]any)
			if m["key"] == "k8s_clock_skew_max_sec" {
				maxMetric, _ = m["value"].(float64)
			}
		}
		if maxMetric < 170.0 {
			t.Fatalf("expected k8s_clock_skew_max_sec >= 170, got %v", maxMetric)
		}
	})

	for _, tc := range []struct {
		name string
		skew time.Duration
		want string
	}{
		{"healthy leases pass", time.Second, "pass"},
		{"45s clock split warns", 45 * time.Second, "warning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leasesJSON := fmt.Sprintf(`{"items":[
{"metadata":{"name":"cluster-node0011"},"spec":{"renewTime":%q}},
{"metadata":{"name":"node0013"},"spec":{"renewTime":%q}}
]}`, fmtTS(tc.skew), fmtTS(0))
			healthyNodes := `{"items":[{"metadata":{"name":"cluster-node0011"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"node0013"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
			shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) printf '%%s\n' '%s' ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, healthyNodes, leasesJSON)
			doc, clockChk := runK8s(t, shim)
			if doc["status"] != tc.want || clockChk.Status != tc.want || (tc.want == "warning" && monitorCheckIsNonAlert(clockChk)) {
				t.Fatalf("expected measured clock status %q, got %v (%+v)", tc.want, doc["status"], clockChk)
			}
		})
	}

	t.Run("leases forbidden degrades check without failing healthy cluster", func(t *testing.T) {
		healthyNodes := `{"items":[{"metadata":{"name":"node-a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) echo "leases.coordination.k8s.io is forbidden" >&2; exit 1 ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, healthyNodes)
		doc, clockChk := runK8s(t, shim)
		if doc["status"] != "pass" {
			t.Fatalf("expected overall status=pass when only lease RBAC is missing, got %v", doc["status"])
		}
		if clockChk.Status != "info" || clockChk.SignalClass != "coverage_gap" || clockChk.Value != "未采集" || !monitorCheckIsNonAlert(clockChk) {
			t.Fatalf("expected an unmeasured k8s.clock_sync coverage gap, got %#v", clockChk)
		}
		if rows, ok := doc["node_clock_skew"].([]any); !ok || len(rows) != 0 {
			t.Fatalf("forbidden leases must produce an empty clock series, got %#v", doc["node_clock_skew"])
		}
		gaps, _ := doc["coverage_gaps"].([]any)
		found := false
		for _, item := range gaps {
			gap, _ := item.(map[string]any)
			if gap["module"] == "k8s.clock_sync" {
				reason, _ := gap["reason"].(string)
				found = strings.Contains(reason, "leases.coordination.k8s.io is forbidden")
			}
		}
		if !found {
			t.Fatalf("missing clock coverage gap with the lease permission error: %#v", gaps)
		}
		for _, item := range doc["metrics"].([]any) {
			metric, _ := item.(map[string]any)
			if metric["key"] == "k8s_clock_skew_max_sec" {
				t.Fatalf("forbidden leases must not emit a clock measurement: %#v", metric)
			}
		}
	})
}

func TestInspectAppWebClockSkewSkill(t *testing.T) {
	scriptPath := filepath.Join("skills_builtin", "inspect-app-web", "scripts", "inspect.sh")
	runAppWeb := func(t *testing.T, dateOffset time.Duration) map[string]any {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", time.Now().UTC().Add(dateOffset).Format(http.TimeFormat))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer srv.Close()

		// Provide a minimal ss shim so app.listeners passes cleanly on macOS as well.
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ss"), []byte("#!/bin/sh\necho 'LISTEN 0 128 0.0.0.0:80 0.0.0.0:*'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=dev",
			"DOOPS_TARGET_INSTANCE=app-1",
			"DOOPS_INSPECT_URLS=" + srv.URL,
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-app-web failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-app-web", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal app-web artifact: %v", err)
		}
		return doc
	}

	t.Run("detects +175s HTTP Date header clock skew", func(t *testing.T) {
		doc := runAppWeb(t, 175*time.Second)
		if doc["status"] != "critical" {
			t.Fatalf("expected critical on +175s Date header, got %v (checks=%#v)", doc["status"], doc["checks"])
		}
		var clkChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "app.clock_sync" {
				clkChk = m
				break
			}
		}
		if clkChk == nil || clkChk["status"] != "critical" {
			t.Fatalf("expected critical app.clock_sync, got %#v", clkChk)
		}
	})

	t.Run("normal HTTP Date header passes", func(t *testing.T) {
		doc := runAppWeb(t, 0)
		var clkChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "app.clock_sync" {
				clkChk = m
				break
			}
		}
		if clkChk == nil || clkChk["status"] != "pass" {
			t.Fatalf("expected pass app.clock_sync, got %#v", clkChk)
		}
	})
}

// Every declared URL is probed; there is no 12-endpoint cap and long lists run
// concurrently rather than serializing into a timeout.
func TestInspectAppWebProbesEveryURL(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	urls := make([]string, 0, 15)
	for i := 0; i < 15; i++ {
		urls = append(urls, fmt.Sprintf("%s?n=%d", srv.URL, i))
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ss"), []byte("#!/bin/sh\necho 'LISTEN 0 128 0.0.0.0:80 0.0.0.0:*'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", filepath.Join("skills_builtin", "inspect-app-web", "scripts", "inspect.sh"))
	cmd.Env = []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"DOOPS_TARGET_CLUSTER=dev",
		"DOOPS_TARGET_INSTANCE=app-1",
		"DOOPS_INSPECT_URLS=" + strings.Join(urls, ","),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect-app-web failed: %v\n%s", err, string(out))
	}
	parsed := extractInspectionArtifact(string(out), "inspect-app-web", "inspection")
	var doc map[string]any
	if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
		t.Fatalf("unmarshal app-web artifact: %v", err)
	}
	endpoints, _ := doc["endpoints"].([]any)
	if len(endpoints) != len(urls) {
		t.Fatalf("endpoints = %d, want all %d", len(endpoints), len(urls))
	}
	httpChecks := 0
	for _, item := range doc["checks"].([]any) {
		chk, _ := item.(map[string]any)
		if id, _ := chk["id"].(string); strings.HasPrefix(id, "app.http.") {
			httpChecks++
		}
	}
	if httpChecks != len(urls) {
		t.Fatalf("app.http checks = %d, want %d", httpChecks, len(urls))
	}
}

// TestInspectK8sClusterNamespacePodUsage covers the declared NAMESPACE input:
// namespace mode reads kubectl top pods -n <ns> and emits every Pod (2 series
// points each) plus node and namespace curves, while an invalid/absent input
// keeps the existing scope. No top-N cap applies.
func TestInspectK8sClusterNamespacePodUsage(t *testing.T) {
	scriptPath := filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh")
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	var nsPods strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&nsPods, "pod-%03d %dm 64Mi\n", i, 150-i)
	}
	topNodes := "node1 1000m 10% 1Gi 10%\nnode2 2000m 20% 2Gi 20%\n"
	topAll := "default web-1 10m 32Mi\nkube-system dns-1 5m 16Mi\nteam-a api-1 90m 48Mi\n"
	nodesJSON := `{"items":[{"metadata":{"name":"node1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"node2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`

	run := func(t *testing.T, namespaceEnv string) map[string]any {
		t.Helper()
		dir := t.TempDir()
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"top nodes --no-headers"*) printf '%%s\n' '%s' ;;
  *"top pods -n team-a --no-headers"*) printf '%%s' '%s' ;;
  *"top pods -A --no-headers"*) printf '%%s\n' '%s' ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, topNodes, nsPods.String(), topAll)
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+shim+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", scriptPath)
		env := []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=cluster-a",
			"DOOPS_TARGET_INSTANCE=admin",
		}
		if namespaceEnv != "" {
			env = append(env, "DOOPS_INPUT_NAMESPACE="+namespaceEnv)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
		}
		var doc map[string]any
		if err := json.Unmarshal(extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection").JSON, &doc); err != nil {
			t.Fatalf("unmarshal k8s artifact: %v", err)
		}
		return doc
	}

	t.Run("NAMESPACE scopes top pods and emits every pod plus node curves", func(t *testing.T) {
		doc := run(t, "team-a")
		pods, _ := doc["pod_usage"].([]any)
		if len(pods) != 150 {
			t.Fatalf("pod_usage len = %d, want all 150 pods", len(pods))
		}
		first, _ := pods[0].(map[string]any)
		if first["namespace"] != "team-a" || first["pod"] != "pod-000" || first["cpu_millicores"] != float64(150) {
			t.Fatalf("expected CPU-desc first pod team-a/pod-000/150m, got %#v", first)
		}
		series, _ := doc["series"].([]any)
		// 150 pods x 2 (CPU/memory) + 2 nodes x 2 + 1 namespace x 2.
		if len(series) != 300+4+2 {
			t.Fatalf("series len = %d, want 306 points (all pods + nodes + namespace)", len(series))
		}
		appPoints, nodePoints := 0, 0
		for _, item := range series {
			pt, _ := item.(map[string]any)
			switch pt["asset_type"] {
			case "app":
				appPoints++
				if pt["origin"] != "k8s_top" || pt["namespace"] != "team-a" {
					t.Fatalf("namespace mode app points stay team-a/k8s_top, got %#v", pt)
				}
			case "machine":
				nodePoints++
			}
		}
		if appPoints != 300 || nodePoints != 4 {
			t.Fatalf("app points = %d node points = %d, want 300/4", appPoints, nodePoints)
		}
		var usageChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.metrics" {
				usageChk = m
			}
		}
		if usageChk == nil {
			t.Fatal("missing k8s.metrics check")
		}
		if v, _ := usageChk["value"].(string); !strings.Contains(v, "命名空间 team-a") || !strings.Contains(v, "150") {
			t.Fatalf("k8s.metrics value = %q, want namespace + all pods", v)
		}
		if nodes, _ := doc["node_usage"].([]any); len(nodes) != 2 {
			t.Fatalf("node_usage len = %d, want 2", len(nodes))
		}
	})

	t.Run("invalid NAMESPACE falls back to cluster-wide input", func(t *testing.T) {
		doc := run(t, "Bad/Ns")
		pods, _ := doc["pod_usage"].([]any)
		if len(pods) != 3 {
			t.Fatalf("pod_usage len = %d, want 3 cluster-wide pods", len(pods))
		}
		first, _ := pods[0].(map[string]any)
		if first["namespace"] != "team-a" || first["pod"] != "api-1" {
			t.Fatalf("expected cluster-wide CPU leader team-a/api-1, got %#v", first)
		}
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.metrics" {
				if v, _ := m["value"].(string); strings.Contains(v, "命名空间") {
					t.Fatalf("invalid input must not scope usage, got %q", v)
				}
			}
		}
	})
}

// TestInspectK8sClusterEmitsAllPodsUncapped runs the real script against a
// 3000-Pod cluster and stores the artifact through the engine: every Pod and
// every series point must survive to the run-detail read path.
func TestInspectK8sClusterEmitsAllPodsUncapped(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	const podCount = 3000
	var nsPods strings.Builder
	for i := 0; i < podCount; i++ {
		fmt.Fprintf(&nsPods, "pod-%04d %dm 64Mi\n", i, podCount-i)
	}
	nodesJSON := `{"items":[{"metadata":{"name":"node1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"node2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	dir := t.TempDir()
	topNodes := "node1 1000m 10% 1Gi 10%\nnode2 2000m 20% 2Gi 20%\n"
	shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"top nodes --no-headers"*) printf '%%s\n' '%s' ;;
  *"top pods -n team-a --no-headers"*) printf '%%s' '%s' ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, topNodes, nsPods.String())
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+shim+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh"))
	cmd.Env = []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"DOOPS_TARGET_CLUSTER=cluster-a",
		"DOOPS_TARGET_INSTANCE=admin",
		"DOOPS_INPUT_NAMESPACE=team-a",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
	}
	parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
	var doc map[string]any
	if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
		t.Fatalf("unmarshal k8s artifact: %v", err)
	}
	pods, _ := doc["pod_usage"].([]any)
	if len(pods) != podCount {
		t.Fatalf("pod_usage len = %d, want %d", len(pods), podCount)
	}
	series, _ := doc["series"].([]any)
	if len(series) != podCount*2+4+2 {
		t.Fatalf("series len = %d, want %d", len(series), podCount*2+4+2)
	}

	store, _ := openMetricTestStore(t)
	startedAtMs := time.Now().Add(-time.Hour).UnixMilli()
	run := persistMetricTestRun(t, store, "run_k8s_3000", startedAtMs, nil, string(parsed.JSON), nil)
	_, items, err := store.GetMonitorRunDetail(context.Background(), metricTestAdminAuth(t, store), run.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	var stored map[string]any
	if err := json.Unmarshal(items[0].ArtifactJSON, &stored); err != nil {
		t.Fatalf("stored artifact JSON: %v", err)
	}
	storedPods, _ := stored["pod_usage"].([]any)
	storedSeries, _ := stored["series"].([]any)
	if len(storedPods) != podCount || len(storedSeries) != podCount*2+4+2 {
		t.Fatalf("stored pods=%d series=%d, want %d/%d", len(storedPods), len(storedSeries), podCount, podCount*2+4+2)
	}
	if items[0].ArtifactTruncated {
		t.Fatalf("stored artifact must not be marked truncated")
	}
}
