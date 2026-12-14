package server

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ---------------- Schedules CRUD ----------------

func scanMonitorSchedule(row interface{ Scan(...any) error }) (monitorScheduleRecord, error) {
	var rec monitorScheduleRecord
	var enabledInt int
	var targetsRaw, tagsRaw, skillsRaw, inputsRaw, thresholdsRaw string
	err := row.Scan(
		&rec.ID, &rec.Name, &rec.Description, &enabledInt, &rec.ScopeMode,
		&targetsRaw, &tagsRaw, &skillsRaw, &rec.Prompt, &rec.Command, &inputsRaw, &thresholdsRaw,
		&rec.IntervalSeconds, &rec.NextRunAtMs, &rec.LastRunAtMs,
		&rec.LastRunID, &rec.LastStatus, &rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return rec, err
	}
	rec.Enabled = enabledInt != 0
	rec.Targets = []monitorTargetRef{}
	rec.Tags = []string{}
	rec.Skills = []string{}
	_ = json.Unmarshal([]byte(targetsRaw), &rec.Targets)
	_ = json.Unmarshal([]byte(tagsRaw), &rec.Tags)
	_ = json.Unmarshal([]byte(skillsRaw), &rec.Skills)
	if strings.TrimSpace(inputsRaw) != "" && strings.TrimSpace(inputsRaw) != "{}" {
		var parsedInputs map[string]any
		if json.Unmarshal([]byte(inputsRaw), &parsedInputs) == nil && len(parsedInputs) > 0 {
			rec.Inputs = parsedInputs
		}
	}
	_ = json.Unmarshal([]byte(thresholdsRaw), &rec.Thresholds)
	rec.Skills = normalizeSkillSlugs(rec.Skills)
	rec.Prompt = strings.TrimSpace(rec.Prompt)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.Thresholds = normalizeMonitorThresholds(rec.Thresholds)
	return rec, nil
}

// strategies_json is never read and never updated at runtime. It is still
// named here with the constant "[]" because the frozen MySQL DDL declares
// it NOT NULL with no default (gateway_mysql_schema.sql), and MySQL 8.4 in
// strict mode rejects an INSERT that omits such a column with error 1364.
// SQLite would fill its DDL default; MySQL has none to fill. Drop this
// column from the INSERT once the MySQL DDL may give it a default that does
// not trip the copier guard (INT-05/INT-08: a TEXT column takes no literal
// default, and a DEFAULT_GENERATED extra is reported as schema drift).

// ClaimDueMonitorSchedules atomically picks up to limit due schedules and advances their next_run_at_ms.

// ---------------- Runs, Run Items & Snapshots Persistence ----------------

// Extract trend metrics once; the same extraction both feeds
// inspection_metric_points and records the skipped-entry count on evidence.

// The row id names the on-disk item directory, so insert the light
// columns first and attach either the file index or the legacy text
// columns right after.

// Optionally bridge granular series into asset_monitor_series / asset_monitor_samples when migrated.

// Items carry their own artifact JSON; merge explicit series_points first
// and then derived physical metrics (vm-host, container, k8s node, app probe)
// so every Skill-First run feeds Agent Monitor curves & threshold rules uniformly.

// metrics_written counts every metric row this run left behind: the Skill
// metric series (metricRows), the strategy snapshots, and the bridged asset
// monitor samples. Skill-driven runs have no legacy snapshots, so before this
// they reported 0 while their metrics were readable from /v1/monitor/metrics.

// persistMonitorRunItemArtifact writes the sanitized payload to
// <dbDir>/artifacts (file-first) and stores only the index columns. When file
// storage is unavailable — or a write fails — the sanitized payload stays in
// the SQLite text columns so no inspection evidence is lost. Legacy rows keep
// reading those columns (see GetMonitorRunDetail).

// Keep the run usable: fall back to the SQLite text columns below
// instead of failing the whole persistence.

// ---------------- Queries (Target-Grant Scoped) ----------------

type monitorRunListFilter struct {
	RepositoryID string
	Before       *monitorRunRecord
	ScheduleID   string
	Skill        string
	Status       string
	Cluster      string
	Instance     string
	Limit        int
}

func filterVisibleMonitorSchedulesWithTargetStore(ts targetPersistence, auth TokenAuth, isAdmin bool, schedules []monitorScheduleRecord) []monitorScheduleRecord {
	if isAdmin {
		return schedules
	}
	if ts == nil {
		return []monitorScheduleRecord{}
	}
	if filter, ok := ts.(interface {
		filterVisibleMonitorSchedules(TokenAuth, bool, []monitorScheduleRecord) []monitorScheduleRecord
	}); ok {
		return filter.filterVisibleMonitorSchedules(auth, isAdmin, schedules)
	}
	hasAnyGrant := ts.UserCanUseTarget(auth.UserID, "*", "*")
	if !hasAnyGrant {
		if gl, ok := ts.(interface {
			ListGrants(string) ([]StoredGrant, error)
		}); ok {
			if grants, err := gl.ListGrants(auth.UserID); err == nil && len(grants) > 0 {
				hasAnyGrant = true
			}
		}
	}
	if !hasAnyGrant {
		if statuses, err := ts.ListAgentStatus(); err == nil {
			for _, st := range statuses {
				if ts.UserCanUseTarget(auth.UserID, st.Cluster, st.Instance) {
					hasAnyGrant = true
					break
				}
			}
		}
	}
	ms, hasMonitorStore := ts.(monitorPersistence)
	visible := make([]monitorScheduleRecord, 0, len(schedules))
	for _, sc := range schedules {
		if sc.ScopeMode == "targets" {
			allowedTargets := make([]monitorTargetRef, 0, len(sc.Targets))
			for _, t := range sc.Targets {
				if ts.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
					allowedTargets = append(allowedTargets, t)
				}
			}
			if len(allowedTargets) == 0 {
				continue
			}
			sc.Targets = allowedTargets
		} else if sc.ScopeMode == monitorScopeSSHMachines {
			// SQL-only SSH machine inventory is not available on non-SQL stores; fail closed.
			continue
		} else if !hasAnyGrant {
			continue
		}
		sc.CreatedBy = ""
		if sc.LastRunID != "" && hasMonitorStore {
			if _, items, err := ms.GetMonitorRunDetail(context.Background(), auth, sc.LastRunID); err != nil || len(items) == 0 {
				sc.LastRunID = ""
				sc.LastStatus = ""
			} else {
				projected := projectMonitorRunForVisibleItems(monitorRunRecord{
					ID:           sc.LastRunID,
					TotalTargets: -1,
					TotalAssets:  -1,
				}, items)
				sc.LastStatus = projected.Status
			}
		}
		visible = append(visible, sc)
	}
	return visible
}

// projectMonitorRunForVisibleItems recomputes a run's aggregate counters,
// status, and summary strictly from the items visible to a non-admin tenant
// whenever the underlying run spans targets outside that user's grants.
func projectMonitorRunForVisibleItems(run monitorRunRecord, items []monitorRunItemRecord) monitorRunRecord {
	if len(items) == 0 {
		return run
	}
	targetSet := make(map[string]bool, len(items))
	offlineTargets := make(map[string]bool)
	var passed, warning, failed, skipped int
	var hasError, hasCritical, hasWarning bool
	for _, item := range items {
		key := tunnelKey(item.Cluster, item.Instance)
		targetSet[key] = true
		switch item.Status {
		case "offline":
			offlineTargets[key] = true
		case "error":
			hasError = true
		case "critical":
			hasCritical = true
		case "warning":
			hasWarning = true
		}
		if len(item.Checks) > 0 {
			for _, c := range item.Checks {
				switch c.Status {
				case "pass", "ok":
					passed++
				case "warning":
					warning++
					hasWarning = true
				case "critical":
					failed++
					hasCritical = true
				default:
					skipped++
				}
			}
		} else {
			switch item.Status {
			case "pass", "ok":
				passed++
			case "warning":
				warning++
				hasWarning = true
			case "critical":
				failed++
				hasCritical = true
			}
		}
	}
	if len(items) == run.TotalAssets && len(targetSet) == run.TotalTargets {
		return run
	}
	run.TotalTargets = len(targetSet)
	run.TotalAssets = len(items)
	run.PassedChecks = passed
	run.WarningChecks = warning
	run.FailedChecks = failed
	run.SkippedChecks = skipped
	run.OfflineTargets = len(offlineTargets)
	run.MetricsWritten = 0
	switch {
	case run.OfflineTargets == run.TotalTargets && run.TotalTargets > 0:
		run.Status = "failed"
		run.Summary = fmt.Sprintf("全部 %d 个目标均离线", run.OfflineTargets)
	case run.OfflineTargets > 0 || hasError:
		run.Status = "partial"
		run.Summary = fmt.Sprintf("部分完成：离线 %d，通过 %d，告警 %d，严重 %d", run.OfflineTargets, run.PassedChecks, run.WarningChecks, run.FailedChecks)
	case hasCritical:
		run.Status = "critical"
		run.Summary = fmt.Sprintf("发现 %d 项严重异常、%d 项告警，通过 %d 项", run.FailedChecks, run.WarningChecks, run.PassedChecks)
	case hasWarning:
		run.Status = "warning"
		run.Summary = fmt.Sprintf("发现 %d 项告警，通过 %d 项", run.WarningChecks, run.PassedChecks)
	default:
		run.Status = "success"
		run.Summary = fmt.Sprintf("全部 %d 项巡检通过，覆盖 %d 个目标", run.PassedChecks, run.TotalTargets)
	}
	return run
}

// monitorItemDispatchMode reads the persisted Skill dispatch decision back out of the
// item evidence (SKILL_FIRST_INSPECTION_SPEC.md 2.3.1). Runs written before this
// field existed return "" and the JSON field is omitted.
func monitorItemDispatchMode(evidence map[string]any) string {
	mode, _ := evidence["dispatch_mode"].(string)
	return mode
}

// File-first: a row with an artifact directory reads the full payload
// back from disk. Legacy rows without one keep their SQLite text
// columns, so upgrades stay lossless.

// The index row survives its payload when retention deletes the files
// first (spec §3.3), or when an operator removes the directory by hand.
// Report that instead of returning a silent 200 with an empty body.
// Rows without artifact_dir are legacy text fallbacks (or gap items that
// never had an artifact) and stay present.

// Close the item cursor before the diff lookups so the single write
// connection is free (SQLite store runs with MaxOpenConns=1).

func scanResourceSnapshot(row interface{ Scan(...any) error }) (monitorResourceSnapshot, error) {
	var snap monitorResourceSnapshot
	var tagsRaw, detailsRaw string
	err := row.Scan(
		&snap.ID, &snap.Cluster, &snap.Instance, &snap.AssetID, &snap.AssetName, &snap.AssetKind,
		&snap.Strategy, &snap.CollectorMethod, &snap.CollectedAtMs, &snap.RunID, &snap.Status,
		&snap.CPUCores, &snap.CPUTotalCores, &snap.CPUPercent,
		&snap.MemoryUsedBytes, &snap.MemoryTotalBytes, &snap.MemoryPercent,
		&snap.DiskUsedBytes, &snap.DiskTotalBytes, &snap.DiskPercent,
		&snap.NetBytesPerSec, &snap.DiskIOPS, &snap.DiskLatencyMs, &snap.GPUPercent,
		&snap.ResponseTimeMs, &snap.ErrorRate, &snap.ActiveConnections, &snap.RequestsPerSec,
		&snap.UptimeSeconds, &snap.Load1m, &snap.OSInfo, &snap.KernelInfo, &tagsRaw, &detailsRaw,
	)
	if err != nil {
		return snap, err
	}
	snap.Tags = []string{}
	_ = json.Unmarshal([]byte(tagsRaw), &snap.Tags)
	_ = json.Unmarshal([]byte(detailsRaw), &snap.Details)
	return snap, nil
}

func (h *GatewayHub) BuildMonitorOverview(ctx context.Context, auth TokenAuth, rangeKey, clusterFilter, kindFilter, tagFilter string) (monitorOverviewResponse, error) {
	rName, window, bucketCount, ok := monitorEngineRangeDuration(rangeKey)
	if !ok {
		return monitorOverviewResponse{}, errors.New("invalid_monitor_range")
	}
	now := time.Now().UTC()
	toMs := now.UnixMilli()
	fromMs := now.Add(-window).UnixMilli()
	isAdmin := h.monitorStore.UserIsPlatformAdmin(auth.UserID)
	scope := "self"
	if isAdmin {
		scope = "global"
	}

	// Build live target status map.
	liveTargets := make(map[string]bool)
	for _, t := range h.ListTargets() {
		if isAdmin || h.monitorStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
			if clusterFilter == "" || t.Cluster == clusterFilter {
				liveTargets[tunnelKey(t.Cluster, t.Instance)] = true
			}
		}
	}
	statuses, _ := h.monitorStore.ListAgentStatus()
	knownTargets := make(map[string]bool)
	for _, st := range statuses {
		if meaningfulInstanceTime(st.ArchivedAt) {
			continue
		}
		if !isAdmin && !h.monitorStore.UserCanUseTarget(auth.UserID, st.Cluster, st.Instance) {
			continue
		}
		if clusterFilter != "" && st.Cluster != clusterFilter {
			continue
		}
		knownTargets[tunnelKey(st.Cluster, st.Instance)] = true
	}
	for k := range liveTargets {
		knownTargets[k] = true
	}

	// Query latest snapshot per (cluster, instance, asset_kind, asset_id).
	resources, err := h.monitorStore.ListLatestMonitorResourceSnapshots(ctx, auth, isAdmin, clusterFilter, kindFilter)
	if err != nil {
		return monitorOverviewResponse{}, err
	}
	tagFilterLower := strings.ToLower(strings.TrimSpace(tagFilter))
	filteredResources := make([]monitorResourceSnapshot, 0, len(resources))
	for _, snap := range resources {
		if tagFilterLower != "" {
			matched := false
			for _, t := range snap.Tags {
				if strings.ToLower(t) == tagFilterLower {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		snap.Online = monitorSnapshotOnline(snap, liveTargets[tunnelKey(snap.Cluster, snap.Instance)])
		staleThresholdMs := int64(15 * 60 * 1000)
		if isRemoteMachineSnapshot(snap) {
			staleThresholdMs = 26 * 60 * 60 * 1000
		}
		snap.Stale = toMs-snap.CollectedAtMs > staleThresholdMs
		if snap.AssetKind == "skill" && !monitorSnapshotHasTelemetry(snap) && (!isMonitorHostSkillSnapshot(snap) || snap.Online) {
			continue
		}
		filteredResources = append(filteredResources, snap)
	}
	resources = filteredResources
	extras := resolveMonitorOverviewExtrasStore(h)
	resources = dedupeMonitorOverviewHostSnapshots(resources)
	if extras != nil {
		extras.EnrichMonitorResourceIssues(ctx, resources)
	}

	// Aggregate summary stats.
	var summary monitorOverviewSummary
	summary.OnlineAgents = len(liveTargets)
	summary.OfflineAgents = max(0, len(knownTargets)-len(liveTargets))
	summary.TotalAssets = len(resources)
	byKind := map[string]int{}
	var cpuPctSum, memPctSum, diskPctSum float64
	var cpuPctCnt, memPctCnt, diskPctCnt int
	coveredSet := map[string]bool{}
	for _, r := range resources {
		byKind[r.AssetKind]++
		if r.CollectedAtMs > summary.LastCollectedAtMs {
			summary.LastCollectedAtMs = r.CollectedAtMs
		}
		if r.Online && !r.Stale && r.Status != "offline" && r.Status != "error" {
			summary.CoveredAssets++
			coveredSet[tunnelKey(r.Cluster, r.Instance)] = true
		}
		switch {
		case !r.Online || r.Status == "offline":
			summary.OfflineAssets++
		case r.Status == "critical" || r.Status == "error":
			summary.CriticalAssets++
		case r.Status == "warning":
			summary.WarningAssets++
		default:
			summary.HealthyAssets++
		}
		// Avoid double-counting container/k8s totals on top of host totals in fleet capacity KPIs,
		// while still averaging all host/k8s assets (including Skill-First bridged snapshots).
		isHostSkill := r.AssetKind == "skill" && (r.Strategy == "skill:inspect-host" || r.AssetID == "inspect-host")
		isK8sSkill := r.AssetKind == "skill" && (r.Strategy == "skill:inspect-k8s-cluster" || r.AssetID == "inspect-k8s-cluster")
		if r.AssetKind == "vm" || r.AssetKind == "physical" || r.AssetKind == "k8s" || isHostSkill || isK8sSkill {
			if r.CPUPercent != nil {
				cpuPctSum += *r.CPUPercent
				cpuPctCnt++
			}
			if r.MemoryPercent != nil {
				memPctSum += *r.MemoryPercent
				memPctCnt++
			}
			if r.DiskPercent != nil {
				diskPctSum += *r.DiskPercent
				diskPctCnt++
			}
		}
		if r.AssetKind == "vm" || r.AssetKind == "physical" || isHostSkill {
			if r.CPUTotalCores != nil {
				summary.TotalCPUCores += *r.CPUTotalCores
			}
			if r.CPUCores != nil {
				summary.UsedCPUCores += *r.CPUCores
			} else if r.CPUTotalCores != nil && r.CPUPercent != nil {
				summary.UsedCPUCores += (*r.CPUTotalCores) * (*r.CPUPercent) / 100.0
			}
			if r.MemoryTotalBytes != nil {
				summary.TotalMemoryBytes += *r.MemoryTotalBytes
			}
			if r.MemoryUsedBytes != nil {
				summary.UsedMemoryBytes += *r.MemoryUsedBytes
			}
			if r.DiskTotalBytes != nil {
				summary.TotalDiskBytes += *r.DiskTotalBytes
			}
			if r.DiskUsedBytes != nil {
				summary.UsedDiskBytes += *r.DiskUsedBytes
			}
		}
	}
	summary.UsedCPUCores = math.Round(summary.UsedCPUCores*100) / 100
	if cpuPctCnt > 0 {
		summary.AvgCPUPercent = math.Round((cpuPctSum/float64(cpuPctCnt))*10) / 10
	}
	if memPctCnt > 0 {
		summary.AvgMemoryPercent = math.Round((memPctSum/float64(memPctCnt))*10) / 10
	}
	if diskPctCnt > 0 {
		summary.AvgDiskPercent = math.Round((diskPctSum/float64(diskPctCnt))*10) / 10
	}
	denom := len(resources)
	if len(knownTargets) > denom {
		denom = len(knownTargets)
	}
	if denom > 0 {
		summary.ProbeCoveragePct = math.Round((float64(summary.CoveredAssets)/float64(denom))*1000) / 10
	}

	if schedules, schedErr := h.monitorStore.ListMonitorSchedules(ctx); schedErr == nil {
		visible := schedules
		if !isAdmin {
			visible = filterVisibleMonitorSchedulesWithTargetStore(h.targetStore, auth, false, schedules)
		}
		for _, schedule := range visible {
			if schedule.Enabled {
				summary.ActiveSchedules++
			}
		}
	}
	if totalRuns, countErr := h.monitorStore.CountMonitorRuns(ctx, auth, isAdmin); countErr == nil {
		summary.TotalRuns = totalRuns
	}

	thresholdAlerts := []monitorOpenThresholdAlert{}
	if extras != nil {
		thresholdAlerts = extras.ReadOpenThresholdAlerts(ctx, auth, isAdmin, clusterFilter)
	}
	summary.OpenThresholdAlerts = len(thresholdAlerts)

	// Top consumers (up to 5 each).
	topCPU := topResourcesBy(resources, func(r monitorResourceSnapshot) (float64, bool) {
		if r.CPUPercent == nil {
			return 0, false
		}
		return *r.CPUPercent, true
	}, 5)
	topMem := topResourcesBy(resources, func(r monitorResourceSnapshot) (float64, bool) {
		if r.MemoryPercent == nil {
			return 0, false
		}
		return *r.MemoryPercent, true
	}, 5)
	topDisk := topResourcesBy(resources, func(r monitorResourceSnapshot) (float64, bool) {
		if r.DiskPercent == nil {
			return 0, false
		}
		return *r.DiskPercent, true
	}, 5)

	// Fleet utilization trend buckets over [fromMs, toMs].
	trends := []monitorTrendBucket{}
	if extras != nil {
		var trendErr error
		trends, trendErr = extras.ReadMonitorTrendBuckets(ctx, auth, isAdmin, fromMs, toMs, bucketCount, clusterFilter, kindFilter)
		if trendErr != nil {
			return monitorOverviewResponse{}, trendErr
		}
	}

	recentRuns, err := h.monitorStore.ListMonitorRunsFiltered(ctx, auth, monitorRunListFilter{Limit: 10})
	if err != nil {
		return monitorOverviewResponse{}, err
	}

	return monitorOverviewResponse{
		Scope:           scope,
		Range:           rName,
		FromMs:          fromMs,
		ToMs:            toMs,
		Summary:         summary,
		ByKind:          byKind,
		Resources:       resources,
		TopCPU:          topCPU,
		TopMemory:       topMem,
		TopDisk:         topDisk,
		Trends:          trends,
		ThresholdAlerts: thresholdAlerts,
		RecentRuns:      recentRuns,
	}, nil
}

func monitorSnapshotHasTelemetry(s monitorResourceSnapshot) bool {
	return s.CPUCores != nil ||
		s.CPUTotalCores != nil ||
		s.CPUPercent != nil ||
		s.MemoryUsedBytes != nil ||
		s.MemoryTotalBytes != nil ||
		s.MemoryPercent != nil ||
		s.DiskUsedBytes != nil ||
		s.DiskTotalBytes != nil ||
		s.DiskPercent != nil ||
		s.NetBytesPerSec != nil ||
		s.DiskIOPS != nil ||
		s.DiskLatencyMs != nil ||
		s.GPUPercent != nil ||
		s.ResponseTimeMs != nil ||
		s.ErrorRate != nil ||
		s.ActiveConnections != nil ||
		s.RequestsPerSec != nil ||
		s.UptimeSeconds != nil ||
		s.Load1m != nil
}

func isRemoteMachineCollector(method string) bool {
	m := strings.ToLower(strings.TrimSpace(method))
	return m == "ssh" || strings.HasPrefix(m, "ssh_") || m == "tcp_reachability_probe"
}

func isRemoteMachineSnapshot(r monitorResourceSnapshot) bool {
	return isRemoteMachineCollector(r.CollectorMethod)
}

func monitorSnapshotOnline(snap monitorResourceSnapshot, relayOnline bool) bool {
	if !isRemoteMachineSnapshot(snap) {
		return relayOnline
	}
	if snap.Details != nil {
		if reach, _ := snap.Details["reachability"].(string); reach != "" {
			switch strings.ToLower(strings.TrimSpace(reach)) {
			case "unreachable", "auth_failed", "offline":
				return false
			case "reachable":
				return true
			}
		}
	}
	if snap.ErrorRate != nil && *snap.ErrorRate >= 100 {
		return false
	}
	st := strings.ToLower(strings.TrimSpace(snap.Status))
	if st == "offline" {
		return false
	}
	if (st == "critical" || st == "error") && snap.CPUPercent == nil && snap.MemoryPercent == nil && snap.DiskPercent == nil {
		return false
	}
	return true
}

func isMonitorHostSkillSnapshot(r monitorResourceSnapshot) bool {
	return r.AssetKind == "skill" && (r.Strategy == "skill:inspect-host" || r.AssetID == "inspect-host")
}

// dedupeMonitorOverviewHostSnapshots prevents the same target Agent from being
// listed and capacity-summed twice when both Skill-First (inspect-host) and
// native host collection (vm/physical) have written snapshots into
// monitor_resource_snapshots. It keeps the fresher host snapshot per target
// (preferring the CMDB vm/physical row on equal timestamps).
// Remote CMDB machines collected via SSH or TCP reachability probing share
// their relay Agent's cluster/instance but represent distinct hosts, so they
// are never deduped against the relay Agent's local skill:inspect-host snapshot.
func dedupeMonitorOverviewHostSnapshots(resources []monitorResourceSnapshot) []monitorResourceSnapshot {
	bestHostIdx := map[string]int{}
	bestRemoteIdx := map[string]int{}
	drop := map[int]bool{}
	for i, r := range resources {
		if isRemoteMachineSnapshot(r) {
			baseID := strings.ToLower(strings.TrimSpace(r.AssetID))
			if colon := strings.IndexByte(baseID, ':'); colon > 0 {
				baseID = baseID[:colon]
			}
			if baseID == "" {
				continue
			}
			prevIdx, exists := bestRemoteIdx[baseID]
			if !exists {
				bestRemoteIdx[baseID] = i
				continue
			}
			prev := resources[prevIdx]
			rClean := !strings.Contains(r.AssetID, ":")
			prevClean := !strings.Contains(prev.AssetID, ":")
			replace := (rClean && !prevClean) || (rClean == prevClean && r.CollectedAtMs > prev.CollectedAtMs)
			if replace {
				drop[prevIdx] = true
				bestRemoteIdx[baseID] = i
			} else {
				drop[i] = true
			}
			continue
		}
		isMachine := r.AssetKind == "vm" || r.AssetKind == "physical"
		isSkillHost := isMonitorHostSkillSnapshot(r)
		if !isMachine && !isSkillHost {
			continue
		}
		key := tunnelKey(r.Cluster, r.Instance)
		prevIdx, exists := bestHostIdx[key]
		if !exists {
			bestHostIdx[key] = i
			continue
		}
		prev := resources[prevIdx]
		prevIsMachine := prev.AssetKind == "vm" || prev.AssetKind == "physical"
		// Only dedupe across the Skill-First vs native vm/physical boundary so
		// distinct CMDB machine asset_ids bound to one target are still preserved.
		if prevIsMachine == isMachine {
			continue
		}
		replace := r.CollectedAtMs > prev.CollectedAtMs || (r.CollectedAtMs == prev.CollectedAtMs && isMachine && !prevIsMachine)
		if replace {
			drop[prevIdx] = true
			bestHostIdx[key] = i
		} else {
			drop[i] = true
		}
	}
	if len(drop) == 0 {
		return resources
	}
	out := make([]monitorResourceSnapshot, 0, len(resources)-len(drop))
	for i, r := range resources {
		if !drop[i] {
			out = append(out, r)
		}
	}
	return out
}

func monitorIssueSeverityRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "critical", "error", "failed":
		return 0
	case "warning":
		return 1
	default:
		return 2
	}
}

func formatMonitorResourceIssueSummary(issues []monitorResourceIssue, fallbackReason string) string {
	if len(issues) == 0 {
		return truncateMonitorIssueText(strings.TrimSpace(fallbackReason), 180)
	}
	primary := issues[0]
	label := strings.TrimSpace(primary.Name)
	if label == "" {
		label = strings.TrimSpace(primary.ID)
	}
	detail := strings.TrimSpace(primary.Detail)
	value := strings.TrimSpace(primary.Value)
	var text string
	switch {
	case label != "" && primary.Category == "resource" && value != "":
		if detail != "" && !strings.Contains(detail, value) {
			text = label + " " + value + "：" + detail
		} else {
			text = label + " " + value
		}
	case label != "" && detail != "":
		text = label + "：" + detail
	case label != "" && value != "":
		text = label + " " + value
	case detail != "":
		text = detail
	case value != "":
		text = value
	default:
		text = label
	}
	if len(issues) > 1 {
		text = fmt.Sprintf("%s（共 %d 项异常）", text, len(issues))
	}
	return truncateMonitorIssueText(text, 180)
}

func truncateMonitorIssueText(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// enrichMonitorResourceIssues attaches concrete abnormal checks from
// monitor_run_items to warning/critical/error snapshots returned by
// /v1/monitor/overview. Read-only and zero schema change: works immediately
// for both historical and newly collected snapshots.

func topResourcesBy(list []monitorResourceSnapshot, fn func(monitorResourceSnapshot) (float64, bool), limit int) []monitorResourceSnapshot {
	type scored struct {
		row monitorResourceSnapshot
		val float64
	}
	var items []scored
	for _, r := range list {
		if v, ok := fn(r); ok {
			items = append(items, scored{row: r, val: v})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].val != items[j].val {
			return items[i].val > items[j].val
		}
		return items[i].row.AssetID < items[j].row.AssetID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	out := make([]monitorResourceSnapshot, 0, len(items))
	for _, it := range items {
		out = append(out, it.row)
	}
	return out
}

func (h *GatewayHub) ReadMonitorResourceHistory(ctx context.Context, auth TokenAuth, cluster, instance, assetKind, assetID, rangeKey string) (monitorHistoryResponse, error) {
	if !monitorID(cluster) || !monitorID(instance) || !monitorID(assetID) {
		return monitorHistoryResponse{}, fmt.Errorf("invalid_monitor_target")
	}
	if !h.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		return monitorHistoryResponse{}, ErrForbidden
	}
	rName, window, _, ok := monitorEngineRangeDuration(rangeKey)
	if !ok {
		return monitorHistoryResponse{}, fmt.Errorf("invalid_monitor_range")
	}
	now := time.Now().UTC()
	toMs := now.UnixMilli()
	fromMs := now.Add(-window).UnixMilli()

	points, err := h.monitorStore.ListMonitorResourceHistory(ctx, cluster, instance, assetKind, assetID, fromMs, toMs)
	if err != nil {
		return monitorHistoryResponse{}, err
	}
	online := h.getAgent(cluster, instance) != nil
	for index := range points {
		snap := &points[index]
		snap.Online = online
		snap.Stale = toMs-snap.CollectedAtMs > 15*60*1000
	}
	resp := monitorHistoryResponse{
		Cluster:   cluster,
		Instance:  instance,
		AssetKind: assetKind,
		AssetID:   assetID,
		Range:     rName,
		FromMs:    fromMs,
		ToMs:      toMs,
		Points:    points,
	}
	if len(points) > 0 {
		last := points[len(points)-1]
		resp.Latest = &last
	}
	return resp, nil
}

// PruneMonitorEngineHistory is the hourly fallback entrypoint. It always scans:
// the throttle only applies to the post-run trigger, so a quiet gateway still
// reclaims space (see monitor_retention.go).

type monitorOverviewExtrasStore interface {
	EnrichMonitorResourceIssues(ctx context.Context, resources []monitorResourceSnapshot)
	ReadOpenThresholdAlerts(ctx context.Context, auth TokenAuth, isAdmin bool, clusterFilter string) []monitorOpenThresholdAlert
	ReadMonitorTrendBuckets(ctx context.Context, auth TokenAuth, isAdmin bool, fromMs, toMs int64, bucketCount int, clusterFilter, kindFilter string) ([]monitorTrendBucket, error)
}

func resolveMonitorOverviewExtrasStore(h *GatewayHub) monitorOverviewExtrasStore {
	rt := hubRuntimeStore(h)
	if es, ok := rt.(monitorOverviewExtrasStore); ok {
		return es
	}

	return nil
}
