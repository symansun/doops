package server

import (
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
	runK8s := func(t *testing.T, kubectlScript string) map[string]any {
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
		return doc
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

		doc := runK8s(t, shim)
		if doc["status"] != "critical" {
			t.Fatalf("expected critical overall status on 175s cluster clock split, got %v (summary=%v)", doc["status"], doc["summary"])
		}
		var clockChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.clock_sync" {
				clockChk = m
				break
			}
		}
		if clockChk == nil || clockChk["status"] != "critical" {
			t.Fatalf("expected critical k8s.clock_sync check, got %#v", clockChk)
		}
		detail, _ := clockChk["detail"].(string)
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

	t.Run("healthy leases pass", func(t *testing.T) {
		leasesJSON := fmt.Sprintf(`{"items":[
{"metadata":{"name":"cluster-node0011"},"spec":{"renewTime":%q}},
{"metadata":{"name":"node0013"},"spec":{"renewTime":%q}}
]}`, fmtTS(1*time.Second), fmtTS(0))
		healthyNodes := `{"items":[{"metadata":{"name":"cluster-node0011"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"node0013"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) printf '%%s\n' '%s' ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, healthyNodes, leasesJSON)
		doc := runK8s(t, shim)
		if doc["status"] != "pass" {
			t.Fatalf("expected pass for synchronized leases, got %v (%v)", doc["status"], doc["summary"])
		}
	})

	t.Run("leases forbidden degrades check without failing healthy cluster", func(t *testing.T) {
		healthyNodes := `{"items":[{"metadata":{"name":"node-a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) echo "leases.coordination.k8s.io is forbidden" >&2; exit 1 ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, healthyNodes)
		doc := runK8s(t, shim)
		if doc["status"] != "pass" {
			t.Fatalf("expected overall status=pass when only lease RBAC is missing, got %v", doc["status"])
		}
		var clockChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.clock_sync" {
				clockChk = m
				break
			}
		}
		if clockChk == nil || clockChk["status"] != "warning" {
			t.Fatalf("expected warning k8s.clock_sync on forbidden leases, got %#v", clockChk)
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
