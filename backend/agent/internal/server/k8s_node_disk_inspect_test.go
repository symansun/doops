package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInspectK8sClusterNodeDiskSummary(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	scriptPath := filepath.Join("skills_builtin", "inspect-k8s-cluster", "scripts", "inspect.sh")

	runK8s := func(t *testing.T, kubectlShim string, extraEnv ...string) map[string]any {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+kubectlShim+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = append([]string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=cluster-a",
			"DOOPS_TARGET_INSTANCE=k8s-prod",
		}, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal artifact JSON: %v", err)
		}
		return doc
	}

	t.Run("collects kubelet imageFs/rootFs via capacity-available and escalates critical disk", func(t *testing.T) {
		nodesJSON := `{"items":[
{"metadata":{"name":"worker-01"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"worker-02"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"worker-03"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}
]}`
		// worker-01: imageFs usedBytes is tiny (20 GiB) while capacity-available is 68.6% (2400/3500 GiB).
		// worker-02: healthy 12.0%.
		// worker-03: critical 92.0% imageFs (pre-DiskPressure warning/critical detection).
		const gib = 1024 * 1024 * 1024
		sum1 := fmt.Sprintf(`{"node":{"nodeName":"worker-01","fs":{"capacityBytes":%d,"availableBytes":%d,"usedBytes":%d},"runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d,"usedBytes":%d,"inodes":100000,"inodesFree":90000}}}}`,
			200*gib, 190*gib, 10*gib, 3500*gib, 1100*gib, 20*gib)
		sum2 := fmt.Sprintf(`{"node":{"nodeName":"worker-02","fs":{"capacityBytes":%d,"availableBytes":%d},"runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d,"inodes":100000,"inodesFree":95000}}}}`,
			200*gib, 195*gib, 3500*gib, 3080*gib)
		sum3 := fmt.Sprintf(`{"node":{"nodeName":"worker-03","fs":{"capacityBytes":%d,"availableBytes":%d},"runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d,"inodes":100000,"inodesFree":70000}}}}`,
			200*gib, 180*gib, 1000*gib, 80*gib)

		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/worker-01/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/worker-02/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/worker-03/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, sum1, sum2, sum3)

		doc := runK8s(t, shim)
		if doc["status"] != "critical" {
			t.Fatalf("expected critical overall when worker-03 disk is 92%%, got %v (summary=%v)", doc["status"], doc["summary"])
		}
		if doc["node_disk_peak_node"] != "worker-03" {
			t.Fatalf("node_disk_peak_node = %v, want worker-03", doc["node_disk_peak_node"])
		}
		if doc["node_disk_sampled_nodes"] != float64(3) {
			t.Fatalf("node_disk_sampled_nodes = %v, want 3", doc["node_disk_sampled_nodes"])
		}
		var diskChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.node_disk" {
				diskChk = m
				break
			}
		}
		if diskChk == nil || diskChk["status"] != "critical" {
			t.Fatalf("expected critical k8s.node_disk check, got %#v", diskChk)
		}
		metrics := map[string]float64{}
		for _, item := range doc["metrics"].([]any) {
			m, _ := item.(map[string]any)
			if k, ok := m["key"].(string); ok {
				if v, ok := m["value"].(float64); ok {
					metrics[k] = v
				}
			}
		}
		if metrics["node_disk_max_pct"] != 92.0 || metrics["disk_percent"] != 92.0 {
			t.Fatalf("expected node_disk_max_pct=92.0 and disk_percent=92.0, got %+v", metrics)
		}
		inv, _ := doc["node_inventory"].([]any)
		if len(inv) != 3 {
			t.Fatalf("node_inventory len = %d, want 3", len(inv))
		}
		// Sorted descending by disk_max_percent: worker-03 (92.0), worker-01 (68.6), worker-02 (12.0).
		first, _ := inv[0].(map[string]any)
		second, _ := inv[1].(map[string]any)
		if first["name"] != "worker-03" || first["disk_max_percent"] != 92.0 {
			t.Fatalf("expected worker-03 (92.0) first, got %#v", first)
		}
		if second["name"] != "worker-01" || second["image_fs_percent"] != 68.6 {
			t.Fatalf("expected worker-01 image_fs_percent=68.6 (capacity-available, not tiny usedBytes), got %#v", second)
		}
		// Verify per-node storage series emitted with valid k8s_top origin and /rootfs /imagefs device paths.
		storagePts := 0
		for _, item := range doc["series"].([]any) {
			pt, _ := item.(map[string]any)
			if pt["metric"] == "storage" && pt["origin"] == "k8s_top" && pt["asset_type"] == "machine" {
				storagePts++
			}
		}
		if storagePts != 6 { // 3 nodes * (/rootfs + /imagefs)
			t.Fatalf("storage series points = %d, want 6", storagePts)
		}
	})

	t.Run("multi-tenant namespace with minimal read-only nodes+proxy scopes strictly to hosted nodes", func(t *testing.T) {
		nodesJSON := `{"items":[
{"metadata":{"name":"pool-a-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"pool-a-2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"unrelated-node-9"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}
]}`
		tenantPods := `{"items":[
{"metadata":{"namespace":"tenant-a","name":"app-1"},"spec":{"nodeName":"pool-a-1"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0}]}},
{"metadata":{"namespace":"tenant-a","name":"app-2"},"spec":{"nodeName":"pool-a-2"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0}]}}
]}`
		const gib = 1024 * 1024 * 1024
		sumA1 := fmt.Sprintf(`{"node":{"nodeName":"pool-a-1","runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d}}}}`, 1000*gib, 570*gib)
		sumA2 := fmt.Sprintf(`{"node":{"nodeName":"pool-a-2","runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d}}}}`, 1000*gib, 330*gib)
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get namespaces"*) echo 'Error from server (Forbidden): namespaces is forbidden' >&2; exit 1 ;;
  *"get pods -A"*) echo 'Error from server (Forbidden): pods is forbidden at cluster scope' >&2; exit 1 ;;
  *"get pods -n tenant-a"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/pool-a-1/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/pool-a-2/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"/api/v1/nodes/unrelated-node-9/proxy/stats/summary"*) echo 'must not query unrelated node' >&2; exit 1 ;;
  *"top nodes"*) echo 'Error from server (Forbidden): nodes.metrics.k8s.io is forbidden' >&2; exit 1 ;;
  *"top pods -n tenant-a"*) printf 'app-1 10m 64Mi\napp-2 20m 128Mi\n' ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, tenantPods, sumA1, sumA2)

		doc := runK8s(t, shim, "POD_NAMESPACE=tenant-a")
		if doc["status"] != "pass" {
			t.Fatalf("expected pass for healthy multi-tenant node-read mode, got %v (summary=%v)", doc["status"], doc["summary"])
		}
		inv, _ := doc["node_inventory"].([]any)
		if len(inv) != 2 {
			t.Fatalf("expected strictly 2 hosted nodes (excluding unrelated-node-9), got %d: %#v", len(inv), inv)
		}
		for _, item := range inv {
			m, _ := item.(map[string]any)
			if m["name"] == "unrelated-node-9" {
				t.Fatalf("unrelated cluster node leaked into namespace-scoped node_inventory")
			}
		}
		if doc["node_disk_peak_node"] != "pool-a-2" || doc["node_disk_sampled_nodes"] != float64(2) {
			t.Fatalf("unexpected peak=%v sampled=%v", doc["node_disk_peak_node"], doc["node_disk_sampled_nodes"])
		}
		var scopeChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "k8s.scope" {
				scopeChk = m
			}
		}
		if scopeChk == nil || scopeChk["status"] != "pass" || !strings.Contains(fmt.Sprint(scopeChk["value"]), "2 宿主节点") {
			t.Fatalf("unexpected k8s.scope check: %#v", scopeChk)
		}
	})

	t.Run("multi-node namespace without nodes RBAC reports a coverage gap", func(t *testing.T) {
		tenantPods := `{"items":[
{"metadata":{"namespace":"tenant-b","name":"svc-1"},"spec":{"nodeName":"node-a"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0}]}},
{"metadata":{"namespace":"tenant-b","name":"svc-2"},"spec":{"nodeName":"node-b"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0}]}},
{"metadata":{"namespace":"tenant-b","name":"svc-3"},"spec":{"nodeName":"node-c"},"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":0}]}}
]}`
		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) echo 'Error from server (Forbidden): nodes is forbidden' >&2; exit 1 ;;
  *"get pods -n tenant-b"*) printf '%%s\n' '%s' ;;
  *"top pods -n tenant-b"*) printf 'svc-1 10m 32Mi\n' ;;
  *) printf '{"items":[]}\n' ;;
esac`, tenantPods)

		doc := runK8s(t, shim, "POD_NAMESPACE=tenant-b")
		if doc["status"] != "pass" || doc["node_disk_sampled_nodes"] != float64(0) || doc["node_disk_total_nodes"] != float64(3) {
			t.Fatalf("expected pass with 0/3 disks measured, got %v, %v/%v", doc["status"], doc["node_disk_sampled_nodes"], doc["node_disk_total_nodes"])
		}
		var scopeChk, diskChk map[string]any
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			switch m["id"] {
			case "k8s.scope":
				scopeChk = m
			case "k8s.node_disk":
				diskChk = m
			}
		}
		for _, check := range []map[string]any{scopeChk, diskChk} {
			detail, _ := check["detail"].(string)
			if check["status"] != "info" || check["signal_class"] != "coverage_gap" || !strings.Contains(detail, "node-a, node-b, node-c") || !strings.Contains(detail, "nodes/proxy") {
				t.Fatalf("expected explicit coverage gap naming all nodes and missing permission, got %#v", check)
			}
		}
		if diskChk["value"] != "未采集（3 节点盲区）" {
			t.Fatalf("missing node disk blindspot count: %#v", diskChk)
		}
		for _, item := range doc["metrics"].([]any) {
			m, _ := item.(map[string]any)
			if m["key"] == "node_disk_max_pct" || m["key"] == "node_disk_max_inode_pct" {
				t.Fatalf("unexpected disk measurement for unobserved nodes: %#v", m)
			}
		}
		for _, item := range doc["coverage_gaps"].([]any) {
			gap, _ := item.(map[string]any)
			reason, _ := gap["reason"].(string)
			if gap["module"] == "k8s.node_disk" && strings.Contains(reason, "nodes/proxy") && strings.Contains(reason, "tenant-b") {
				return
			}
		}
		t.Fatal("missing disk coverage gap with the namespace and denied permission")
	})
}

func TestInspectHostK8sSingleNodeScope(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	scriptPath := filepath.Join("skills_builtin", "inspect-host", "scripts", "inspect.sh")

	t.Run("inside multi-node K8s namespace reports coverage gap and k8s_pod_scope metadata", func(t *testing.T) {
		dir := t.TempDir()
		podsJSON := `{"items":[
{"metadata":{"namespace":"team-x","name":"app-1"},"spec":{"nodeName":"node-01"}},
{"metadata":{"namespace":"team-x","name":"app-2"},"spec":{"nodeName":"node-02"}},
{"metadata":{"namespace":"team-x","name":"app-3"},"spec":{"nodeName":"node-03"}}
]}`
		shim := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in\n  *\"get pods -n team-x\"*) printf '%%s\\n' '%s' ;;\n  *) exit 1 ;;\nesac\n", podsJSON)
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"KUBERNETES_SERVICE_HOST=10.96.0.1",
			"POD_NAMESPACE=team-x",
			"NODE_NAME=node-01",
			"DOOPS_TARGET_CLUSTER=cluster-a",
			"DOOPS_TARGET_INSTANCE=team-x",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-host failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-host", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal inspect-host artifact: %v", err)
		}
		hostObj, _ := doc["host"].(map[string]any)
		if hostObj["k8s_pod_scope"] != true || hostObj["k8s_node_name"] != "node-01" {
			t.Fatalf("expected k8s_pod_scope=true and k8s_node_name=node-01, got %#v", hostObj)
		}
		scopeFound := false
		for _, check := range parsed.Checks {
			if check.ID != "host.k8s_single_node_scope" {
				continue
			}
			scopeFound = true
			if check.Status != "info" || check.SignalClass != "coverage_gap" || !monitorCheckIsNonAlert(check) ||
				!strings.Contains(check.Value, "1/3") || !strings.Contains(check.Detail, "node-02, node-03") {
				t.Fatalf("expected non-alerting host scope gap naming both uncovered nodes, got %+v", check)
			}
		}
		if !scopeFound {
			t.Fatal("missing host.k8s_single_node_scope check")
		}
		for _, item := range doc["coverage_gaps"].([]any) {
			gap, _ := item.(map[string]any)
			reason, _ := gap["reason"].(string)
			if gap["module"] == "k8s_single_node_scope" && strings.Contains(reason, "node-02, node-03") {
				return
			}
		}
		t.Fatal("missing host coverage gap naming both uncovered nodes")
	})

	t.Run("outside K8s does not emit k8s_single_node_scope", func(t *testing.T) {
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=cluster-a",
			"DOOPS_TARGET_INSTANCE=bare-metal-01",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-host failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-host", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal inspect-host artifact: %v", err)
		}
		for _, item := range doc["checks"].([]any) {
			m, _ := item.(map[string]any)
			if m["id"] == "host.k8s_single_node_scope" {
				t.Fatalf("non-K8s host must not emit host.k8s_single_node_scope: %#v", m)
			}
		}
	})
}

func TestMonitorOverviewPeakSummaryAndK8sScope(t *testing.T) {
	// Unit-test buildInspectionMetricSnapshot metadata bridging without requiring MongoDB.
	k8sItem := monitorRunItemRecord{
		Cluster:         "cluster-a",
		Instance:        "tenant-a",
		AssetID:         "inspect-k8s-cluster",
		AssetName:       "tenant-a (inspect-k8s-cluster)",
		AssetKind:       "skill",
		Strategy:        "skill:inspect-k8s-cluster",
		CollectorMethod: "agent_skill",
		Status:          "pass",
		ArtifactJSON: json.RawMessage(`{
			"status":"pass",
			"node_disk_peak_node":"worker-05",
			"node_disk_sampled_nodes":5,
			"node_disk_total_nodes":5,
			"metrics":[{"key":"node_disk_max_pct","value":66.6,"unit":"%"},{"key":"disk_percent","value":66.6,"unit":"%"}]
		}`),
	}
	runRec := monitorRunRecord{ID: "run_k8s_disk", StartedAtMs: time.Now().UnixMilli()}
	ext := extractInspectionMetricForItem(runRec, k8sItem)
	snap, ok := buildInspectionMetricSnapshot(runRec, k8sItem, ext)
	if !ok {
		t.Fatal("expected buildInspectionMetricSnapshot to bridge inspect-k8s-cluster disk_percent")
	}
	if snap.DiskPercent == nil || *snap.DiskPercent != 66.6 {
		t.Fatalf("DiskPercent = %v, want 66.6", snap.DiskPercent)
	}
	if got := monitorDetailString(snap.Details, "node_disk_peak_node"); got != "worker-05" {
		t.Fatalf("node_disk_peak_node = %q, want worker-05", got)
	}
	if got := monitorDetailInt(snap.Details, "node_disk_sampled_nodes"); got != 5 {
		t.Fatalf("node_disk_sampled_nodes = %d, want 5", got)
	}
	if lbl := monitorSnapshotPeakAssetLabel(snap, true); lbl != "tenant-a · worker-05" {
		t.Fatalf("peak asset label = %q, want tenant-a · worker-05", lbl)
	}

	hostItem := monitorRunItemRecord{
		Cluster:         "cluster-a",
		Instance:        "tenant-a",
		AssetID:         "inspect-host",
		AssetName:       "tenant-a (inspect-host)",
		AssetKind:       "skill",
		Strategy:        "skill:inspect-host",
		CollectorMethod: "agent_skill",
		Status:          "warning",
		ArtifactJSON: json.RawMessage(`{
			"status":"warning",
			"host":{"os":"Linux","kernel":"Linux 5.10","k8s_pod_scope":true,"k8s_node_name":"worker-01","k8s_namespace_nodes":["worker-01","worker-02","worker-03","worker-04","worker-05"]},
			"metrics":[{"key":"cpu_percent","value":12.0,"unit":"%"},{"key":"memory_percent","value":40.0,"unit":"%"},{"key":"disk_percent","value":42.5,"unit":"%"}]
		}`),
	}
	extHost := extractInspectionMetricForItem(runRec, hostItem)
	hostSnap, ok := buildInspectionMetricSnapshot(runRec, hostItem, extHost)
	if !ok {
		t.Fatal("expected buildInspectionMetricSnapshot to bridge inspect-host")
	}
	if !monitorDetailBool(hostSnap.Details, "k8s_pod_scope") || monitorDetailString(hostSnap.Details, "k8s_node_name") != "worker-01" || monitorDetailInt(hostSnap.Details, "k8s_namespace_node_count") != 5 {
		t.Fatalf("unexpected k8s host snapshot details: %#v", hostSnap.Details)
	}

	// End-to-end BuildMonitorOverview test when MongoDB test replica set is available.
	if strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI")) == "" {
		return
	}
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	auth := metricTestAdminAuth(t, store)
	hub := NewGatewayHub(store, GatewayHubOptions{})
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	cpu10, mem20, disk10, disk95 := 10.0, 20.0, 10.0, 95.0
	snaps := []monitorResourceSnapshot{
		{Cluster: "cluster-a", Instance: "relay", AssetID: "srv-1", AssetName: "srv-1", AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "ssh", CollectedAtMs: nowMs - 1000, Status: "pass", CPUPercent: &cpu10, MemoryPercent: &mem20, DiskPercent: &disk10},
		{Cluster: "cluster-a", Instance: "relay", AssetID: "srv-2", AssetName: "srv-2", AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "ssh", CollectedAtMs: nowMs - 1000, Status: "pass", CPUPercent: &cpu10, MemoryPercent: &mem20, DiskPercent: &disk10},
		{Cluster: "cluster-a", Instance: "relay", AssetID: "srv-3", AssetName: "srv-3", AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "ssh", CollectedAtMs: nowMs - 1000, Status: "pass", CPUPercent: &cpu10, MemoryPercent: &mem20, DiskPercent: &disk10},
		{Cluster: "cluster-a", Instance: "relay", AssetID: "srv-4", AssetName: "srv-4", AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "ssh", CollectedAtMs: nowMs - 1000, Status: "critical", CPUPercent: &cpu10, MemoryPercent: &mem20, DiskPercent: &disk95},
		{Cluster: "cluster-a", Instance: "tenant-a", AssetID: "inspect-host", AssetName: "tenant-a (inspect-host)", AssetKind: "skill", Strategy: "skill:inspect-host", CollectorMethod: "agent_skill", CollectedAtMs: nowMs - 1000, Status: "warning", CPUPercent: &cpu10, MemoryPercent: &mem20, DiskPercent: hostSnap.DiskPercent, Details: hostSnap.Details},
		{Cluster: "cluster-a", Instance: "tenant-a", AssetID: "inspect-k8s-cluster", AssetName: "tenant-a (inspect-k8s-cluster)", AssetKind: "skill", Strategy: "skill:inspect-k8s-cluster", CollectorMethod: "agent_skill", CollectedAtMs: nowMs - 1000, Status: "pass", DiskPercent: snap.DiskPercent, Details: snap.Details},
	}
	docs := make([]any, 0, len(snaps))
	for i, s := range snaps {
		docs = append(docs, buildMongoMonitorSnapshotDoc("run_peak_test", int64(i+1), s, now))
	}
	if _, err := store.Collection("runs").InsertMany(ctx, docs); err != nil {
		t.Fatalf("insert snapshots: %v", err)
	}
	ov, err := hub.BuildMonitorOverview(ctx, auth, "1h", "", "", "")
	if err != nil {
		t.Fatalf("BuildMonitorOverview: %v", err)
	}
	if ov.Summary.MaxDiskPercent != 95.0 || ov.Summary.PeakDiskAsset != "srv-4" {
		t.Fatalf("expected MaxDiskPercent=95.0 PeakDiskAsset=srv-4, got max=%v peak=%q avg=%v", ov.Summary.MaxDiskPercent, ov.Summary.PeakDiskAsset, ov.Summary.AvgDiskPercent)
	}
	if ov.Summary.HostCoverageSamples != 4 || ov.Summary.K8sPodOnlySamples != 1 || ov.Summary.K8sNodeDiskSamples != 5 {
		t.Fatalf("unexpected coverage counters: host=%d k8sPodOnly=%d k8sNodeDisk=%d", ov.Summary.HostCoverageSamples, ov.Summary.K8sPodOnlySamples, ov.Summary.K8sNodeDiskSamples)
	}
}
