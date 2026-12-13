package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMonitorScheduleYAMLApplyExportAndRoundTrip(t *testing.T) {
	defaults := map[string]any{
		"cpu_warn_percent":     float64(80),
		"cpu_crit_percent":     float64(90),
		"mem_warn_percent":     float64(80),
		"mem_crit_percent":     float64(90),
		"disk_warn_percent":    float64(85),
		"disk_crit_percent":    float64(95),
		"disk_latency_warn_ms": float64(50),
		"latency_warn_ms":      float64(1000),
		"error_rate_warn_pct":  float64(5),
		"cert_warn_days":       float64(14),
		"min_uptime_seconds":   float64(300),
	}

	schedules := []cliMonitorSchedule{
		{
			ID:              "sched-keep",
			Name:            "保持不变的巡检",
			Description:     "unchanged schedule",
			ScopeMode:       "targets",
			Targets:         []cliMonitorTargetRef{{Cluster: "zheyin", Instance: "admin"}},
			Tags:            []string{},
			Enabled:         true,
			IntervalSeconds: 900,
			Skills:          []string{"qianxin-secgate-fw"},
			Inputs:          map[string]any{"FW_CREDENTIAL": "zjcm-qianxin-secgate-fw", "CPU_WARN": float64(75)},
			Thresholds:      defaults,
		},
		{
			ID:              "sched-update",
			Name:            "待更新的巡检",
			Description:     "old description",
			ScopeMode:       "targets",
			Targets:         []cliMonitorTargetRef{{Cluster: "zheyin", Instance: "admin"}},
			Tags:            []string{},
			Enabled:         true,
			IntervalSeconds: 600,
			Skills:          []string{"wangruida-reverse-proxy"},
			Inputs:          map[string]any{"WRD_CREDENTIAL": "zjcm-wangruida-proxy"},
			Thresholds:      defaults,
		},
		{
			ID:              "sched-byname-1",
			Name:            "按名称匹配更新",
			Description:     "before",
			ScopeMode:       "ssh_machines",
			Targets:         []cliMonitorTargetRef{},
			Tags:            []string{"dsc"},
			Enabled:         true,
			IntervalSeconds: 86400,
			Skills:          []string{"data-security-platform"},
			Thresholds:      defaults,
		},
	}

	var mutations []map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/monitor/schedules" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schedules": schedules,
				"defaults":  defaults,
			})
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mutations = append(mutations, req)

		var rec cliMonitorSchedule
		raw, _ := json.Marshal(req)
		_ = json.Unmarshal(raw, &rec)
		if rec.Thresholds == nil {
			rec.Thresholds = defaults
		} else {
			merged := map[string]any{}
			for k, v := range defaults {
				merged[k] = v
			}
			for k, v := range rec.Thresholds {
				merged[k] = v
			}
			rec.Thresholds = merged
		}
		if rec.Targets == nil {
			rec.Targets = []cliMonitorTargetRef{}
		}
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		switch req["action"] {
		case "create":
			if rec.ID == "" {
				rec.ID = "sched_generated_1"
			}
			schedules = append(schedules, rec)
			_ = json.NewEncoder(w).Encode(map[string]any{"schedule": rec})
		case "update":
			for i := range schedules {
				if schedules[i].ID == rec.ID {
					schedules[i] = rec
					_ = json.NewEncoder(w).Encode(map[string]any{"schedule": rec})
					return
				}
			}
			http.Error(w, "not found", http.StatusNotFound)
		default:
			http.Error(w, "bad action", http.StatusBadRequest)
		}
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	dir := t.TempDir()
	yamlFile := filepath.Join(dir, "01-security.yaml")
	yamlContent := `apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  id: sched-keep
  name: 保持不变的巡检
  description: unchanged schedule
spec:
  enabled: true
  interval: 15m
  scope:
    mode: targets
    targets:
      - zheyin/admin
  skills:
    - qianxin-secgate-fw
  inputs:
    FW_CREDENTIAL: zjcm-qianxin-secgate-fw
    CPU_WARN: 75
---
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  id: sched-update
  name: 待更新的巡检
  description: updated description
spec:
  enabled: true
  interval: 15m
  scope:
    mode: targets
    targets:
      - cluster: zheyin
        instance: admin
  skills:
    - wangruida-reverse-proxy
  inputs:
    WRD_CREDENTIAL: zjcm-wangruida-proxy
    EXTERNAL_SITE_WARN: 60
---
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  name: 按名称匹配更新
  description: after
spec:
  enabled: false
  interval: 1d
  scope:
    mode: ssh_machines
    tags:
      - dsc
  skills:
    - data-security-platform
---
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  id: sched-new-nbm
  name: 奇安信上网行为 NBM 定时巡检
  description: 每 15 分钟经凭据中心采集 NBM
spec:
  enabled: true
  interval: 15m
  scope:
    mode: targets
    targets:
      - zheyin/admin
  skills:
    - qianxin-nbm-audit
  inputs:
    NBM_CREDENTIAL: zjcm-qianxin-nbm
`
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0o644); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	// 1. Dry-run on directory reports 1 create, 2 update, 1 unchanged with ZERO POST mutations.
	var out bytes.Buffer
	if err := runMonitorCommand([]string{"schedule", "apply", "--target", "cluster-a-node1", "-f", dir, "--dry-run"}, servers, nil, &out); err != nil {
		t.Fatalf("apply --dry-run failed: %v", err)
	}
	if len(mutations) != 0 {
		t.Fatalf("dry-run must not send POST mutations, got %d", len(mutations))
	}
	var dryResp struct {
		DryRun  bool           `json:"dry_run"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryResp); err != nil {
		t.Fatalf("decode dry-run output: %v\n%s", err, out.String())
	}
	if !dryResp.DryRun || dryResp.Summary["create"] != 1 || dryResp.Summary["update"] != 2 || dryResp.Summary["unchanged"] != 1 {
		t.Fatalf("unexpected dry-run summary: %+v", dryResp)
	}

	// 2. Real apply executes only create (1) + update (2), skips unchanged (1), verifies read-after-write.
	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "apply", "--target", "cluster-a-node1", "-f", yamlFile}, servers, nil, &out); err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if len(mutations) != 3 {
		t.Fatalf("expected 3 POST mutations (1 create + 2 update), got %d", len(mutations))
	}
	var applyResp struct {
		DryRun   bool           `json:"dry_run"`
		Verified bool           `json:"verified"`
		Summary  map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(out.Bytes(), &applyResp); err != nil {
		t.Fatalf("decode apply output: %v\n%s", err, out.String())
	}
	if applyResp.DryRun || !applyResp.Verified || applyResp.Summary["create"] != 1 || applyResp.Summary["update"] != 2 || applyResp.Summary["unchanged"] != 1 {
		t.Fatalf("unexpected apply response: %+v", applyResp)
	}

	// 3. Second apply is 100% idempotent (0 POST mutations, all 4 unchanged).
	mutations = nil
	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "apply", "--target", "cluster-a-node1", "-f", yamlFile}, servers, nil, &out); err != nil {
		t.Fatalf("second apply failed: %v", err)
	}
	if len(mutations) != 0 {
		t.Fatalf("second apply should be no-op, got %d mutations", len(mutations))
	}
	if !strings.Contains(out.String(), `"unchanged": 4`) {
		t.Fatalf("expected all 4 unchanged on re-apply: %s", out.String())
	}

	// 4. Export all schedules to YAML, then pipe back into apply -f - --dry-run -> 100% unchanged!
	var exported bytes.Buffer
	if err := runMonitorCommand([]string{"schedule", "export", "--target", "cluster-a-node1"}, servers, nil, &exported); err != nil {
		t.Fatalf("export failed: %v", err)
	}
	exportedYAML := exported.String()
	if !strings.Contains(exportedYAML, "kind: MonitorSchedule") || !strings.Contains(exportedYAML, "FW_CREDENTIAL: zjcm-qianxin-secgate-fw") {
		t.Fatalf("unexpected exported YAML:\n%s", exportedYAML)
	}
	if strings.Contains(exportedYAML, "cpu_warn_percent") {
		t.Fatalf("export should omit default-only thresholds:\n%s", exportedYAML)
	}

	prevStdin := cliScheduleStdin
	cliScheduleStdin = strings.NewReader(exportedYAML)
	defer func() { cliScheduleStdin = prevStdin }()

	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "apply", "--target", "cluster-a-node1", "-f", "-", "--dry-run"}, servers, nil, &out); err != nil {
		t.Fatalf("round-trip apply from stdin failed: %v", err)
	}
	if !strings.Contains(out.String(), `"unchanged": 4`) || !strings.Contains(out.String(), `"create": 0`) || !strings.Contains(out.String(), `"update": 0`) {
		t.Fatalf("export -> apply round-trip should be 100%% unchanged, got:\n%s", out.String())
	}

	// 5. Filtered export (--skill + --out)
	outFile := filepath.Join(dir, "nbm-only.yaml")
	out.Reset()
	if err := runMonitorCommand([]string{"schedule", "export", "--target", "cluster-a-node1", "--skill", "qianxin-nbm-audit", "--out", outFile}, servers, nil, &out); err != nil {
		t.Fatalf("filtered export failed: %v", err)
	}
	written, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	if !strings.Contains(string(written), "id: sched-new-nbm") || strings.Contains(string(written), "sched-keep") {
		t.Fatalf("unexpected filtered export content:\n%s", string(written))
	}
}

func TestMonitorScheduleYAMLValidationFailClosed(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "unknown_field_rejected",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  name: Bad\nspec:\n  strategies: [host]\n  skills: [inspect-host]\n",
			want: "strategies",
		},
		{
			name: "wrong_kind",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: WrongKind\nmetadata:\n  name: Bad\nspec:\n  skills: [inspect-host]\n",
			want: "unsupported kind",
		},
		{
			name: "invalid_id",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  id: ../escape\n  name: Bad\nspec:\n  skills: [inspect-host]\n",
			want: "invalid metadata.id",
		},
		{
			name: "interval_too_short",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  name: Fast\nspec:\n  interval: 10s\n  skills: [inspect-host]\n",
			want: "out of range",
		},
		{
			name: "interval_conflict",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  name: Conflict\nspec:\n  interval: 15m\n  interval_seconds: 300\n  skills: [inspect-host]\n",
			want: "conflicts",
		},
		{
			name: "inputs_require_single_skill",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  name: Multi\nspec:\n  skills: [qianxin-secgate-fw, qianxin-nbm-audit]\n  inputs:\n    FW_CREDENTIAL: cred-a\n",
			want: "exactly 1 skill",
		},
		{
			name: "targets_mode_missing_targets",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  name: NoTarget\nspec:\n  scope:\n    mode: targets\n  skills: [inspect-host]\n",
			want: "spec.scope.targets is required",
		},
		{
			name: "duplicate_id_in_batch",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  id: dup-1\n  name: A\nspec:\n  skills: [inspect-host]\n---\napiVersion: doops.sh/v1alpha1\nkind: MonitorSchedule\nmetadata:\n  id: dup-1\n  name: B\nspec:\n  skills: [inspect-host]\n",
			want: "duplicate metadata.id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "test.yaml")
			if err := os.WriteFile(f, []byte(tc.yaml), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			_, err := loadMonitorScheduleYAMLFiles([]string{f})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
