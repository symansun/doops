package server

// Generic, declarative catalog-input resolver registry for Skill-First L2+
// plugins (PLUGIN_ARCHITECTURE_SPEC.md / CAPABILITY_PLUGIN_INTEGRATION_SPEC.md).
//
// Core catalog_inputs expose the 4 built-in Core asset catalogs
// (website_urls, website_domains, database_refs, image_refs).
// Any plugin (installed or builtin) can ALSO declare its own domain-specific
// asset collections via `catalog_schemas[]` in plugin.yaml, stored in
// inventory_resource_catalog under kind="plugin:<slug>:<key>" and automatically
// injected into `DOOPS_PLUGIN_*` env vars — with zero hardcoded domain logic
// in DoOps Core.

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
)

const maxPluginCatalogJSONBytes = 16 * 1024

type catalogInputSpec struct {
	Key           string
	EnvVar        string
	JSONEnvVar    string
	EvidenceKey   string
	MaxItems      int
	SourceKind    string
	Extract       func(details map[string]string) (string, bool)
	ExtractRow    func(details map[string]string) (map[string]string, bool)
	CustomResolve func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string
}

var catalogInputRegistry = map[string]catalogInputSpec{
	"website_urls": {
		Key:         "website_urls",
		EnvVar:      "DOOPS_INSPECT_URLS",
		EvidenceKey: "inspect_urls_count",
		MaxItems:    0, // 0 = 全部：巡检不得因输入条数上限漏掉已登记端点
		SourceKind:  "website",
		Extract:     extractCatalogWebsiteURL,
	},
	"website_domains": {
		Key:         "website_domains",
		EnvVar:      "DOOPS_INSPECT_DOMAINS",
		EvidenceKey: "inspect_domains_count",
		MaxItems:    24,
		SourceKind:  "website",
		Extract:     extractCatalogWebsiteDomain,
	},
	"database_refs": {
		Key:         "database_refs",
		EnvVar:      "DOOPS_CATALOG_DATABASES",
		EvidenceKey: "catalog_databases_count",
		MaxItems:    16,
		SourceKind:  "database",
		Extract:     extractCatalogDatabaseRef,
	},
	"image_refs": {
		Key:         "image_refs",
		EnvVar:      "DOOPS_CATALOG_IMAGES",
		EvidenceKey: "catalog_images_count",
		MaxItems:    16,
		SourceKind:  "image",
		Extract:     extractCatalogImageRef,
	},
	"image_registry_sources": {
		Key:         "image_registry_sources",
		EnvVar:      "DOOPS_IMAGE_REGISTRY_SOURCES",
		EvidenceKey: "catalog_image_registries_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			out := map[string]string{
				"DOOPS_IMAGE_SCAN_BUDGET_SECONDS": "42",
			}
			if h != nil && h.monitorStore != nil {
				for k, v := range h.monitorStore.ResolveImageDiscoveryEnvForTarget(ctx, cluster, instance) {
					out[k] = v
				}
			}
			return out
		},
	},
	"target_audit_sessions": {
		Key:         "target_audit_sessions",
		EnvVar:      "DOOPS_CATALOG_TARGET_AUDIT_SESSIONS",
		EvidenceKey: "catalog_audit_sessions_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			return resolveTargetAuditSessionsEnv(ctx, h, cluster, instance)
		},
	},
	"fleet_health_digest": {
		Key:         "fleet_health_digest",
		EnvVar:      "DOOPS_CATALOG_FLEET_HEALTH_DIGEST",
		EvidenceKey: "catalog_fleet_health_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			return resolveFleetHealthDigestEnv(ctx, h, cluster, instance)
		},
	},
	"security_posture_digest": {
		Key:         "security_posture_digest",
		EnvVar:      "DOOPS_CATALOG_SECURITY_POSTURE_DIGEST",
		EvidenceKey: "catalog_security_posture_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			return resolveSecurityPostureDigestEnv(ctx, h, cluster, instance)
		},
	},
}

type fleetHealthDigestPayload struct {
	Cluster            string                   `json:"cluster"`
	CollectedAt        string                   `json:"collected_at"`
	Agents             fleetAgentHealthSummary  `json:"agents"`
	Overview           fleetOverviewHealthStats `json:"overview"`
	HotResources       []fleetHotResourceRow    `json:"hot_resources,omitempty"`
	OpenAlerts         []fleetOpenAlertRow      `json:"open_alerts,omitempty"`
	AbnormalRuns       []fleetAbnormalRunDigest `json:"abnormal_runs,omitempty"`
	RecentOfflineHosts []fleetOfflineHostRow    `json:"recent_offline_hosts,omitempty"`
}

type fleetAgentHealthSummary struct {
	Online      int                 `json:"online"`
	Offline     int                 `json:"offline"`
	OnlineNames []string            `json:"online_names,omitempty"`
	OfflineList []fleetOfflineAgent `json:"offline_list,omitempty"`
}

type fleetOfflineAgent struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
	LastSeen string `json:"last_seen,omitempty"`
}

type fleetOverviewHealthStats struct {
	TotalAssets      int     `json:"total_assets"`
	CoveredAssets    int     `json:"covered_assets"`
	HealthyAssets    int     `json:"healthy_assets"`
	WarningAssets    int     `json:"warning_assets"`
	CriticalAssets   int     `json:"critical_assets"`
	OfflineAssets    int     `json:"offline_assets"`
	AvgCPUPercent    float64 `json:"avg_cpu_pct"`
	AvgMemoryPercent float64 `json:"avg_mem_pct"`
	AvgDiskPercent   float64 `json:"avg_disk_pct"`
	MaxCPUPercent    float64 `json:"max_cpu_pct"`
	MaxMemoryPercent float64 `json:"max_mem_pct"`
	MaxDiskPercent   float64 `json:"max_disk_pct"`
	PeakCPUAsset     string  `json:"peak_cpu_asset,omitempty"`
	PeakMemoryAsset  string  `json:"peak_mem_asset,omitempty"`
	PeakDiskAsset    string  `json:"peak_disk_asset,omitempty"`
	OpenAlertsCount  int     `json:"open_alerts_count"`
}

type fleetHotResourceRow struct {
	AssetName     string   `json:"asset_name"`
	AssetID       string   `json:"asset_id"`
	Cluster       string   `json:"cluster"`
	Instance      string   `json:"instance"`
	AssetKind     string   `json:"asset_kind"`
	Status        string   `json:"status"`
	CPUPercent    *float64 `json:"cpu_pct,omitempty"`
	MemoryPercent *float64 `json:"mem_pct,omitempty"`
	DiskPercent   *float64 `json:"disk_pct,omitempty"`
	GPUPercent    *float64 `json:"gpu_pct,omitempty"`
	IssueSummary  string   `json:"issue_summary,omitempty"`
	CollectedAtMs int64    `json:"collected_at_ms"`
}

type fleetOpenAlertRow struct {
	Cluster         string  `json:"cluster"`
	Instance        string  `json:"instance"`
	AssetID         string  `json:"asset_id"`
	AssetType       string  `json:"asset_type,omitempty"`
	Metric          string  `json:"metric"`
	Threshold       float64 `json:"threshold"`
	DurationSeconds int     `json:"duration_seconds"`
	OpenedMs        int64   `json:"opened_ms"`
}

type fleetOfflineHostRow struct {
	AssetName     string `json:"asset_name"`
	AssetID       string `json:"asset_id"`
	Instance      string `json:"instance"`
	AssetKind     string `json:"asset_kind"`
	CollectedAtMs int64  `json:"collected_at_ms"`
}

type fleetAbnormalRunDigest struct {
	RunID             string   `json:"run_id"`
	ScheduleName      string   `json:"schedule_name"`
	Skills            []string `json:"skills"`
	Category          string   `json:"category,omitempty"`
	Pillar            string   `json:"pillar,omitempty"`
	Status            string   `json:"status"`
	FinishedAtMs      int64    `json:"finished_at_ms"`
	CriticalCount     int      `json:"critical_count"`
	WarningCount      int      `json:"warning_count"`
	OfflineCount      int      `json:"offline_count"`
	TotalAssets       int      `json:"total_assets"`
	Summary           string   `json:"summary,omitempty"`
	AIVerdict         string   `json:"ai_verdict,omitempty"`
	AIVerdictLevel    string   `json:"ai_verdict_level,omitempty"`
	AIHeadline        string   `json:"ai_headline,omitempty"`
	AIActionableCount int      `json:"ai_actionable_count,omitempty"`
	AIActionable      []string `json:"ai_actionable,omitempty"`
	TopIssues         []string `json:"top_issues,omitempty"`
}

type securityPostureDigestPayload struct {
	Cluster             string                    `json:"cluster"`
	CollectedAt         string                    `json:"collected_at"`
	SecuritySkillsTotal int                       `json:"security_skills_total"`
	Pillars             []securityPillarOverview  `json:"pillars"`
	SecurityRuns        []fleetAbnormalRunDigest  `json:"security_runs,omitempty"`
	AuthEvents          securityAuthEventSummary  `json:"auth_events"`
	Vulnerabilities     *securityVulnLedgerDigest `json:"vulnerabilities,omitempty"`
}

type securityVulnLedgerDigest struct {
	OpenTotal        int      `json:"open_total"`
	OpenHighCount    int      `json:"open_high_count"`
	OverdueTotal     int      `json:"overdue_total"`
	OverdueHighCount int      `json:"overdue_high_count"`
	TopOverdue       []string `json:"top_overdue,omitempty"`
}

type securityPillarOverview struct {
	Pillar         string `json:"pillar"`
	Label          string `json:"label"`
	EnabledSkills  int    `json:"enabled_skills"`
	AbnormalRuns   int    `json:"abnormal_runs"`
	CriticalChecks int    `json:"critical_checks"`
	WarningChecks  int    `json:"warning_checks"`
}

type securityAuthEventSummary struct {
	LoginFailedCount int      `json:"login_failed_count"`
	RateLimitedCount int      `json:"rate_limited_count"`
	ForbiddenCount   int      `json:"forbidden_count"`
	TopSourceIPs     []string `json:"top_source_ips,omitempty"`
	TopActors        []string `json:"top_actors,omitempty"`
}

func roundOneDecimalPtr(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	r := math.Round(*v*10) / 10
	return &r
}

func buildFleetHealthDigestPayload(ctx context.Context, h *GatewayHub, cluster string) fleetHealthDigestPayload {
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	clusterFilter := strings.TrimSpace(cluster)
	digest := fleetHealthDigestPayload{
		Cluster:     nonEmptyOr(clusterFilter, "all"),
		CollectedAt: now.Format(time.RFC3339),
	}
	if h == nil || h.monitorStore == nil {
		return digest
	}

	// 1. Live vs offline registered Agents (non-archived).
	liveTargets := make(map[string]bool)
	onlineNames := make([]string, 0, 16)
	for _, t := range h.ListTargets() {
		if clusterFilter != "" && t.Cluster != clusterFilter {
			continue
		}
		key := tunnelKey(t.Cluster, t.Instance)
		if !liveTargets[key] {
			liveTargets[key] = true
			label := strings.TrimSpace(t.Instance)
			if clusterFilter == "" {
				label = strings.Trim(t.Cluster+"/"+t.Instance, "/")
			}
			onlineNames = append(onlineNames, label)
		}
	}
	sort.Strings(onlineNames)
	if len(onlineNames) > 30 {
		onlineNames = onlineNames[:30]
	}

	offlineSeen := make(map[string]bool)
	offlineAgents := make([]fleetOfflineAgent, 0, 8)
	if statuses, err := h.monitorStore.ListAgentStatus(); err == nil {
		for _, st := range statuses {
			if meaningfulInstanceTime(st.ArchivedAt) {
				continue
			}
			if clusterFilter != "" && st.Cluster != clusterFilter {
				continue
			}
			key := tunnelKey(st.Cluster, st.Instance)
			if liveTargets[key] || offlineSeen[key] {
				continue
			}
			offlineSeen[key] = true
			lastSeen := ""
			if !st.LastSeen.IsZero() {
				lastSeen = st.LastSeen.UTC().Format(time.RFC3339)
			}
			offlineAgents = append(offlineAgents, fleetOfflineAgent{
				Cluster:  st.Cluster,
				Instance: st.Instance,
				LastSeen: lastSeen,
			})
		}
	}
	sort.Slice(offlineAgents, func(i, j int) bool {
		if offlineAgents[i].Cluster != offlineAgents[j].Cluster {
			return offlineAgents[i].Cluster < offlineAgents[j].Cluster
		}
		return offlineAgents[i].Instance < offlineAgents[j].Instance
	})
	digest.Agents = fleetAgentHealthSummary{
		Online:      len(liveTargets),
		Offline:     len(offlineAgents),
		OnlineNames: onlineNames,
	}
	if len(offlineAgents) > 15 {
		digest.Agents.OfflineList = offlineAgents[:15]
	} else {
		digest.Agents.OfflineList = offlineAgents
	}

	// 2. Latest resource snapshots + overview KPIs + hot resources.
	systemAuth := TokenAuth{UserID: "system"}
	resources, err := h.monitorStore.ListLatestMonitorResourceSnapshots(ctx, systemAuth, true, clusterFilter, "")
	if err == nil {
		filtered := make([]monitorResourceSnapshot, 0, len(resources))
		for _, snap := range resources {
			snap.Online = monitorSnapshotOnline(snap, liveTargets[tunnelKey(snap.Cluster, snap.Instance)])
			staleThresholdMs := int64(15 * 60 * 1000)
			if isRemoteMachineSnapshot(snap) {
				staleThresholdMs = 26 * 60 * 60 * 1000
			}
			snap.Stale = nowMs-snap.CollectedAtMs > staleThresholdMs
			if snap.AssetKind == "skill" && !monitorSnapshotHasTelemetry(snap) && (!isMonitorHostSkillSnapshot(snap) || snap.Online) {
				continue
			}
			filtered = append(filtered, snap)
		}
		resources = dedupeMonitorOverviewHostSnapshots(filtered)
		extras := resolveMonitorOverviewExtrasStore(h)
		if extras != nil {
			extras.EnrichMonitorResourceIssues(ctx, resources)
		}

		var ov fleetOverviewHealthStats
		ov.TotalAssets = len(resources)
		var cpuSum, memSum, diskSum float64
		var cpuCnt, memCnt, diskCnt int
		var cpuMax, memMax, diskMax float64
		var peakCPU, peakMem, peakDisk string

		type scoredHot struct {
			row  fleetHotResourceRow
			rank int
			peak float64
		}
		hotCandidates := make([]scoredHot, 0, 24)
		recentOffline := make([]fleetOfflineHostRow, 0, 8)
		recentOfflineCutoffMs := nowMs - 24*60*60*1000

		for _, r := range resources {
			if r.Online && !r.Stale && r.Status != "offline" && r.Status != "error" {
				ov.CoveredAssets++
			}
			switch {
			case !r.Online || r.Status == "offline":
				ov.OfflineAssets++
				if r.CollectedAtMs >= recentOfflineCutoffMs {
					recentOffline = append(recentOffline, fleetOfflineHostRow{
						AssetName:     truncateMonitorIssueText(agentserver.RedactSecretText(nonEmptyOr(r.AssetName, r.AssetID)), 64),
						AssetID:       truncateMonitorIssueText(agentserver.RedactSecretText(r.AssetID), 48),
						Instance:      r.Instance,
						AssetKind:     r.AssetKind,
						CollectedAtMs: r.CollectedAtMs,
					})
				}
			case r.Status == "critical" || r.Status == "error":
				ov.CriticalAssets++
			case r.Status == "warning":
				ov.WarningAssets++
			default:
				ov.HealthyAssets++
			}

			if isMonitorFleetHostOrClusterSnapshot(r) {
				if r.CPUPercent != nil {
					v := *r.CPUPercent
					cpuSum += v
					if cpuCnt == 0 || v > cpuMax {
						cpuMax = v
						peakCPU = monitorSnapshotPeakAssetLabel(r, false)
					}
					cpuCnt++
				}
				if r.MemoryPercent != nil {
					v := *r.MemoryPercent
					memSum += v
					if memCnt == 0 || v > memMax {
						memMax = v
						peakMem = monitorSnapshotPeakAssetLabel(r, false)
					}
					memCnt++
				}
				if r.DiskPercent != nil {
					v := *r.DiskPercent
					diskSum += v
					if diskCnt == 0 || v > diskMax {
						diskMax = v
						peakDisk = monitorSnapshotPeakAssetLabel(r, true)
					}
					diskCnt++
				}
			}

			if !r.Online || r.Stale {
				continue
			}
			peak := 0.0
			for _, p := range []*float64{r.CPUPercent, r.MemoryPercent, r.DiskPercent, r.GPUPercent} {
				if p != nil && !math.IsNaN(*p) && !math.IsInf(*p, 0) && *p > peak {
					peak = *p
				}
			}
			issueSummary := truncateMonitorIssueText(strings.TrimSpace(agentserver.RedactSecretText(r.IssueSummary)), 120)
			if peak >= 60.0 || ((r.Status == "critical" || r.Status == "error" || r.Status == "warning") && issueSummary != "") {
				rank := 2
				if r.Status == "critical" || r.Status == "error" || peak >= 90.0 {
					rank = 0
				} else if r.Status == "warning" || peak >= 80.0 {
					rank = 1
				}
				hotCandidates = append(hotCandidates, scoredHot{
					row: fleetHotResourceRow{
						AssetName:     truncateMonitorIssueText(agentserver.RedactSecretText(nonEmptyOr(r.AssetName, r.AssetID)), 64),
						AssetID:       truncateMonitorIssueText(agentserver.RedactSecretText(r.AssetID), 48),
						Cluster:       r.Cluster,
						Instance:      r.Instance,
						AssetKind:     r.AssetKind,
						Status:        r.Status,
						CPUPercent:    roundOneDecimalPtr(r.CPUPercent),
						MemoryPercent: roundOneDecimalPtr(r.MemoryPercent),
						DiskPercent:   roundOneDecimalPtr(r.DiskPercent),
						GPUPercent:    roundOneDecimalPtr(r.GPUPercent),
						IssueSummary:  issueSummary,
						CollectedAtMs: r.CollectedAtMs,
					},
					rank: rank,
					peak: peak,
				})
			}
		}

		if cpuCnt > 0 {
			ov.AvgCPUPercent = math.Round((cpuSum/float64(cpuCnt))*10) / 10
			ov.MaxCPUPercent = math.Round(cpuMax*10) / 10
			ov.PeakCPUAsset = truncateMonitorIssueText(agentserver.RedactSecretText(peakCPU), 64)
		}
		if memCnt > 0 {
			ov.AvgMemoryPercent = math.Round((memSum/float64(memCnt))*10) / 10
			ov.MaxMemoryPercent = math.Round(memMax*10) / 10
			ov.PeakMemoryAsset = truncateMonitorIssueText(agentserver.RedactSecretText(peakMem), 64)
		}
		if diskCnt > 0 {
			ov.AvgDiskPercent = math.Round((diskSum/float64(diskCnt))*10) / 10
			ov.MaxDiskPercent = math.Round(diskMax*10) / 10
			ov.PeakDiskAsset = truncateMonitorIssueText(agentserver.RedactSecretText(peakDisk), 64)
		}

		sort.Slice(hotCandidates, func(i, j int) bool {
			if hotCandidates[i].rank != hotCandidates[j].rank {
				return hotCandidates[i].rank < hotCandidates[j].rank
			}
			if hotCandidates[i].peak != hotCandidates[j].peak {
				return hotCandidates[i].peak > hotCandidates[j].peak
			}
			return hotCandidates[i].row.AssetName < hotCandidates[j].row.AssetName
		})
		if len(hotCandidates) > 18 {
			hotCandidates = hotCandidates[:18]
		}
		for _, hc := range hotCandidates {
			digest.HotResources = append(digest.HotResources, hc.row)
		}

		sort.Slice(recentOffline, func(i, j int) bool {
			return recentOffline[i].CollectedAtMs > recentOffline[j].CollectedAtMs
		})
		if len(recentOffline) > 8 {
			recentOffline = recentOffline[:8]
		}
		digest.RecentOfflineHosts = recentOffline

		if extras != nil {
			alerts := extras.ReadOpenThresholdAlerts(ctx, systemAuth, true, clusterFilter)
			ov.OpenAlertsCount = len(alerts)
			for i, a := range alerts {
				if i >= 10 {
					break
				}
				digest.OpenAlerts = append(digest.OpenAlerts, fleetOpenAlertRow{
					Cluster:         a.Cluster,
					Instance:        a.Instance,
					AssetID:         truncateMonitorIssueText(agentserver.RedactSecretText(a.AssetID), 48),
					AssetType:       a.AssetType,
					Metric:          a.Metric,
					Threshold:       a.Threshold,
					DurationSeconds: a.DurationSeconds,
					OpenedMs:        a.OpenedMs,
				})
			}
		}
		digest.Overview = ov
	}

	// 3. Latest abnormal inspection runs per schedule/skill in last 24h (excluding digest plugins).
	if mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h)); ok {
		if runs, runErr := queryMongoRecentAbnormalRunsForCluster(ctx, mongoStore, clusterFilter, 24*time.Hour, 10); runErr == nil && len(runs) > 0 {
			digest.AbnormalRuns = runs
		}
	}

	return digest
}

func marshalCappedFleetHealthDigestJSON(payload fleetHealthDigestPayload, maxBytes int) string {
	if maxBytes <= 128 {
		return "{}"
	}
	if b, err := json.Marshal(payload); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	cp := payload
	cp.HotResources = append([]fleetHotResourceRow(nil), payload.HotResources...)
	cp.AbnormalRuns = append([]fleetAbnormalRunDigest(nil), payload.AbnormalRuns...)
	cp.OpenAlerts = append([]fleetOpenAlertRow(nil), payload.OpenAlerts...)
	cp.RecentOfflineHosts = append([]fleetOfflineHostRow(nil), payload.RecentOfflineHosts...)
	for i := 0; i < 32; i++ {
		if len(cp.RecentOfflineHosts) > 3 {
			cp.RecentOfflineHosts = cp.RecentOfflineHosts[:len(cp.RecentOfflineHosts)-1]
		} else if len(cp.HotResources) > 6 {
			cp.HotResources = cp.HotResources[:len(cp.HotResources)-1]
		} else if len(cp.AbnormalRuns) > 4 {
			cp.AbnormalRuns = cp.AbnormalRuns[:len(cp.AbnormalRuns)-1]
		} else if len(cp.OpenAlerts) > 4 {
			cp.OpenAlerts = cp.OpenAlerts[:len(cp.OpenAlerts)-1]
		} else if len(cp.AbnormalRuns) > 0 {
			cp.AbnormalRuns = cp.AbnormalRuns[:len(cp.AbnormalRuns)-1]
		} else if len(cp.HotResources) > 0 {
			cp.HotResources = cp.HotResources[:len(cp.HotResources)-1]
		} else {
			break
		}
		if b, err := json.Marshal(cp); err == nil && len(b) <= maxBytes {
			return string(b)
		}
	}
	cp.HotResources = nil
	cp.AbnormalRuns = nil
	cp.OpenAlerts = nil
	cp.RecentOfflineHosts = nil
	if b, err := json.Marshal(cp); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	return "{}"
}

func resolveFleetHealthDigestEnv(ctx context.Context, h *GatewayHub, cluster, _ string) map[string]string {
	payload := buildFleetHealthDigestPayload(ctx, h, cluster)
	return map[string]string{
		"DOOPS_CATALOG_FLEET_HEALTH_DIGEST": marshalCappedFleetHealthDigestJSON(payload, maxPluginCatalogJSONBytes),
	}
}

func buildSecurityPostureDigestPayload(ctx context.Context, h *GatewayHub, cluster string) securityPostureDigestPayload {
	now := time.Now().UTC()
	clusterFilter := strings.TrimSpace(cluster)
	pillarLabels := map[string]string{
		"surface": "暴露面与关注漏洞",
		"runtime": "主机与云原生运行态",
		"code":    "代码与供应链安全",
		"defense": "边界防线与数据安全",
	}
	pillarOrder := []string{"surface", "runtime", "code", "defense"}
	pillarIndex := make(map[string]*securityPillarOverview, len(pillarOrder))
	pillars := make([]securityPillarOverview, len(pillarOrder))
	for i, pid := range pillarOrder {
		pillars[i] = securityPillarOverview{Pillar: pid, Label: pillarLabels[pid]}
		pillarIndex[pid] = &pillars[i]
	}

	out := securityPostureDigestPayload{
		Cluster:     nonEmptyOr(clusterFilter, "all"),
		CollectedAt: now.Format(time.RFC3339),
	}
	if h == nil {
		out.Pillars = pillars
		return out
	}
	mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h))
	if !ok {
		out.Pillars = pillars
		return out
	}

	// 1. Dynamically discover enabled security skills by pillar (zero hardcoded slugs).
	skillMap := loadMongoSkillCategoryPillarMap(ctx, mongoStore)
	for _, sm := range skillMap {
		if sm.Category != "security" || !sm.Enabled || sm.IsDigest {
			continue
		}
		out.SecuritySkillsTotal++
		p := sm.Pillar
		if _, exists := pillarIndex[p]; !exists {
			p = "defense"
		}
		pillarIndex[p].EnabledSkills++
	}

	// 2. Collect latest unresolved abnormal security runs over the last 24h.
	if allRuns, err := queryMongoRecentAbnormalRunsForCluster(ctx, mongoStore, clusterFilter, 24*time.Hour, 16); err == nil {
		for _, r := range allRuns {
			if r.Category != "security" {
				continue
			}
			out.SecurityRuns = append(out.SecurityRuns, r)
			p := r.Pillar
			if _, exists := pillarIndex[p]; !exists {
				p = "defense"
			}
			pillarIndex[p].AbnormalRuns++
			pillarIndex[p].CriticalChecks += r.CriticalCount
			pillarIndex[p].WarningChecks += r.WarningCount
		}
	}

	// 3. Aggregate recent Gateway auth security events (login failures / rate limits / forbidden).
	out.AuthEvents = queryMongoRecentSecurityAuthEvents(ctx, mongoStore, 24*time.Hour)

	// 4. Aggregate open & overdue vulnerabilities from the unified resource catalog.
	if cs := resolveResourceCatalogStore(h); cs != nil {
		if rows, err := cs.ListCatalogRows(ctx, TokenAuth{UserID: "system"}, "vulnerability", nil); err == nil && len(rows) > 0 {
			today := now.Format("2006-01-02")
			summary := &securityVulnLedgerDigest{}
			for _, r := range rows {
				if clusterFilter != "" && clusterFilter != "all" && r.Cluster != "" && r.Cluster != clusterFilter {
					continue
				}
				st := strings.TrimSpace(r.Details["status"])
				if st == "closed" || st == "waived" {
					continue
				}
				sev := strings.TrimSpace(r.Details["severity"])
				due := strings.TrimSpace(r.Details["due_date"])
				isHigh := sev == "critical" || sev == "high"
				summary.OpenTotal++
				if isHigh {
					summary.OpenHighCount++
				}
				if due != "" && due < today {
					summary.OverdueTotal++
					if isHigh {
						summary.OverdueHighCount++
					}
					if len(summary.TopOverdue) < 5 {
						label := r.Name
						if asset := strings.TrimSpace(r.Details["asset_name"]); asset != "" {
							label = asset + ": " + label
						}
						summary.TopOverdue = append(summary.TopOverdue, label+" (截止 "+due+")")
					}
				}
			}
			if summary.OpenTotal > 0 {
				out.Vulnerabilities = summary
			}
		}
	}

	out.Pillars = pillars
	return out
}

func marshalCappedSecurityPostureDigestJSON(payload securityPostureDigestPayload, maxBytes int) string {
	if maxBytes <= 128 {
		return "{}"
	}
	if b, err := json.Marshal(payload); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	cp := payload
	cp.SecurityRuns = append([]fleetAbnormalRunDigest(nil), payload.SecurityRuns...)
	for len(cp.SecurityRuns) > 0 {
		cp.SecurityRuns = cp.SecurityRuns[:len(cp.SecurityRuns)-1]
		if b, err := json.Marshal(cp); err == nil && len(b) <= maxBytes {
			return string(b)
		}
	}
	if b, err := json.Marshal(cp); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	return "{}"
}

func resolveSecurityPostureDigestEnv(ctx context.Context, h *GatewayHub, cluster, _ string) map[string]string {
	payload := buildSecurityPostureDigestPayload(ctx, h, cluster)
	return map[string]string{
		"DOOPS_CATALOG_SECURITY_POSTURE_DIGEST": marshalCappedSecurityPostureDigestJSON(payload, maxPluginCatalogJSONBytes),
	}
}

func resolveTargetAuditSessionsEnv(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
	out := map[string]string{
		"DOOPS_CATALOG_TARGET_AUDIT_SESSIONS": "[]",
	}
	if h == nil {
		return out
	}
	mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h))
	if !ok {
		return out
	}
	rows, err := queryMongoTargetAuditSessionsForTarget(ctx, mongoStore, cluster, instance, 24*time.Hour, 250)
	if err != nil || len(rows) == 0 {
		return out
	}
	if encoded := marshalCappedPluginCatalogJSON(rows, maxPluginCatalogJSONBytes); encoded != "" {
		out["DOOPS_CATALOG_TARGET_AUDIT_SESSIONS"] = encoded
	}
	return out
}

func isAllowedCatalogInput(key string) bool {
	_, ok := catalogInputRegistry[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

func allowedCatalogInputKeys() []string {
	keys := make([]string, 0, len(catalogInputRegistry))
	for k := range catalogInputRegistry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func extractCatalogWebsiteURL(d map[string]string) (string, bool) {
	scheme := strings.TrimSpace(d["scheme"])
	domain := strings.TrimSpace(d["domain"])
	p := strings.TrimSpace(d["path"])
	if (scheme != "http" && scheme != "https") || !agentserver.CatalogHost(domain) || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "", false
	}
	if strings.ContainsAny(p, ", \t\r\n?#@\\") {
		return "", false
	}
	candidate := scheme + "://" + domain + p
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.User != nil || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	return candidate, true
}

func extractCatalogWebsiteDomain(d map[string]string) (string, bool) {
	domain := strings.ToLower(strings.TrimSpace(d["domain"]))
	if !agentserver.CatalogHost(domain) || strings.ContainsAny(domain, ", \t\r\n?#@\\/") {
		return "", false
	}
	return domain, true
}

func extractCatalogDatabaseRef(d map[string]string) (string, bool) {
	engine := strings.ToLower(strings.TrimSpace(d["engine"]))
	host := strings.ToLower(strings.TrimSpace(d["host"]))
	port := strings.TrimSpace(d["port"])
	dbName := strings.TrimSpace(d["database"])
	if (engine != "postgresql" && engine != "mysql" && engine != "mongodb") ||
		!agentserver.CatalogHost(host) || !agentserver.CatalogPort(port) || !agentserver.AssetLabel.MatchString(dbName) {
		return "", false
	}
	ref := engine + "://" + host + ":" + port + "/" + dbName
	if strings.ContainsAny(ref, ", \t\r\n?#@\\") {
		return "", false
	}
	return ref, true
}

func extractCatalogImageRef(d map[string]string) (string, bool) {
	registry := strings.ToLower(strings.TrimSpace(d["registry"]))
	repo := strings.TrimSpace(d["repository"])
	ver := strings.TrimSpace(d["version"])
	if registry == "" || !repoPart.MatchString(repo) || !imageVersion.MatchString(ver) {
		return "", false
	}
	sep := ":"
	if strings.HasPrefix(ver, "sha256:") {
		sep = "@"
	}
	ref := registry + "/" + repo + sep + ver
	if strings.ContainsAny(ref, ", \t\r\n?#\\") {
		return "", false
	}
	return ref, true
}

// declaredCatalogInputsForSkill returns the deduplicated list of Core catalog
// input keys declared by a platform-installed or builtin system Skill. Custom
// personal skills never qualify for automatic fleet Core catalog injection.
func declaredCatalogInputsForSkill(sk platformSkillRecord) []string {
	if sk.Scope != "system" {
		return nil
	}
	var requested []string
	if manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON); manifest != nil && len(manifest.Capabilities.CatalogInputs) > 0 {
		requested = manifest.Capabilities.CatalogInputs
	}
	if len(requested) == 0 {
		return nil
	}
	out := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, key := range requested {
		k := strings.ToLower(strings.TrimSpace(key))
		if _, ok := catalogInputRegistry[k]; !ok || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func skillDeclaresCatalogInput(sk platformSkillRecord, targetKey string) bool {
	want := strings.ToLower(strings.TrimSpace(targetKey))
	if want == "" {
		return false
	}
	for _, k := range declaredCatalogInputsForSkill(sk) {
		if k == want {
			return true
		}
	}
	return false
}

// resolveCatalogInputsForTarget performs a single batched query across the
// target's catalog entries for all requested Core catalog keys.
func (h *GatewayHub) resolveCatalogInputsForTarget(
	ctx context.Context,
	cluster, instance string,
	inputKeys []string,
) (map[string]string, map[string]int) {
	if len(inputKeys) == 0 {
		return nil, nil
	}
	mergedEnv := make(map[string]string)
	specs := make([]catalogInputSpec, 0, len(inputKeys))
	kindSet := make(map[string]bool, len(inputKeys))
	kinds := make([]string, 0, len(inputKeys))
	for _, rawKey := range inputKeys {
		spec, ok := catalogInputRegistry[strings.ToLower(strings.TrimSpace(rawKey))]
		if !ok {
			continue
		}
		if spec.CustomResolve != nil {
			for k, v := range spec.CustomResolve(ctx, h, cluster, instance) {
				mergedEnv[k] = v
			}
		}
		if spec.SourceKind == "" {
			continue
		}
		specs = append(specs, spec)
		if !kindSet[spec.SourceKind] {
			kindSet[spec.SourceKind] = true
			kinds = append(kinds, spec.SourceKind)
		}
	}
	if len(specs) > 0 && len(kinds) > 0 && resolveResourceCatalogStore(h) != nil {
		env, counts := h.queryCatalogSpecsForTarget(ctx, cluster, instance, kinds, specs)
		for k, v := range env {
			mergedEnv[k] = v
		}
		if len(mergedEnv) == 0 {
			return nil, nil
		}
		return mergedEnv, counts
	}
	if len(mergedEnv) == 0 {
		return nil, nil
	}
	return mergedEnv, nil
}

func (h *GatewayHub) resolvePluginCatalogSchemaInputs(
	ctx context.Context,
	sk platformSkillRecord,
	target monitorTargetRef,
) (map[string]string, map[string]int) {
	if resolveResourceCatalogStore(h) == nil || sk.Scope != "system" {
		return nil, nil
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || len(manifest.CatalogSchemas) == 0 {
		return nil, nil
	}
	specs := make([]catalogInputSpec, 0, len(manifest.CatalogSchemas))
	kinds := make([]string, 0, len(manifest.CatalogSchemas))
	for _, sc := range manifest.CatalogSchemas {
		var primaryField SkillPluginCatalogField
		found := false
		for _, f := range sc.Fields {
			if f.Key == sc.PrimaryField {
				primaryField = f
				found = true
				break
			}
		}
		if !found {
			continue
		}
		kind := "plugin:" + sk.Slug + ":" + sc.Key
		maxItems := sc.MaxItems
		if maxItems <= 0 {
			maxItems = 24
		}
		pf := primaryField
		fields := append([]SkillPluginCatalogField(nil), sc.Fields...)
		kinds = append(kinds, kind)
		specs = append(specs, catalogInputSpec{
			Key:         sc.Key,
			EnvVar:      sc.EnvVar,
			JSONEnvVar:  sc.EnvVar + "_JSON",
			EvidenceKey: "plugin_catalog_" + sc.Key + "_count",
			MaxItems:    maxItems,
			SourceKind:  kind,
			Extract: func(d map[string]string) (string, bool) {
				v, exists := d[pf.Key]
				if !exists {
					return "", false
				}
				norm, ok := validatePluginCatalogFieldValue(pf, v)
				if !ok || strings.ContainsAny(norm, ", \t\r\n?#@\\") {
					return "", false
				}
				return norm, true
			},
			ExtractRow: func(d map[string]string) (map[string]string, bool) {
				row := make(map[string]string, len(fields))
				for _, f := range fields {
					v, exists := d[f.Key]
					if !exists {
						return nil, false
					}
					norm, ok := validatePluginCatalogFieldValue(f, v)
					if !ok {
						return nil, false
					}
					row[f.Key] = norm
				}
				return row, true
			},
		})
	}
	if len(specs) == 0 {
		return nil, nil
	}
	return h.queryCatalogSpecsForTarget(ctx, target.Cluster, target.Instance, kinds, specs)
}

func resolveBusinessWebsiteDetailsForTarget(ctx context.Context, h *GatewayHub, cluster, instance string) []map[string]string {
	if h == nil {
		return nil
	}
	if mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h)); ok {
		rows, err := queryMongoBusinessWebsiteDetailsForTarget(ctx, mongoStore, cluster, instance)
		if err == nil {
			return rows
		}
	}
	return nil
}

func (h *GatewayHub) queryCatalogSpecsForTarget(
	ctx context.Context,
	cluster, instance string,
	kinds []string,
	specs []catalogInputSpec,
) (map[string]string, map[string]int) {
	catalogKinds := make([]string, 0, len(kinds))
	wantsWebsites := false
	for _, k := range kinds {
		if k == "website" {
			wantsWebsites = true
			continue
		}
		catalogKinds = append(catalogKinds, k)
	}
	detailsByKind := make(map[string][]map[string]string, len(kinds))
	if len(catalogKinds) > 0 {
		if store := resolveResourceCatalogStore(h); store != nil {
			if res, err := store.QueryCatalogDetailsForTarget(ctx, cluster, instance, catalogKinds); err == nil {
				for k, v := range res {
					detailsByKind[k] = v
				}
			}
		}
	}
	if wantsWebsites {
		if siteRows := resolveBusinessWebsiteDetailsForTarget(ctx, h, cluster, instance); len(siteRows) > 0 {
			detailsByKind["website"] = siteRows
		}
	}
	if len(detailsByKind) == 0 {
		return nil, nil
	}

	env := make(map[string]string, len(specs))
	counts := make(map[string]int, len(specs))
	for _, spec := range specs {
		rowsForKind := detailsByKind[spec.SourceKind]
		if len(rowsForKind) == 0 {
			continue
		}
		type extractedEntry struct {
			key string
			row map[string]string
		}
		entries := make([]extractedEntry, 0, spec.MaxItems)
		seen := make(map[string]bool, spec.MaxItems)
		for _, d := range rowsForKind {
			val, ok := spec.Extract(d)
			if !ok || seen[val] {
				continue
			}
			var row map[string]string
			if spec.ExtractRow != nil {
				r, rowOK := spec.ExtractRow(d)
				if !rowOK {
					continue
				}
				row = r
			}
			seen[val] = true
			entries = append(entries, extractedEntry{key: val, row: row})
			if spec.MaxItems > 0 && len(entries) >= spec.MaxItems {
				break
			}
		}
		if len(entries) > 0 {
			sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
			vals := make([]string, len(entries))
			for i, e := range entries {
				vals[i] = e.key
			}
			env[spec.EnvVar] = strings.Join(vals, ",")
			counts[spec.EvidenceKey] = len(vals)
			if spec.JSONEnvVar != "" && spec.ExtractRow != nil {
				rows := make([]map[string]string, 0, len(entries))
				for _, e := range entries {
					if e.row != nil {
						rows = append(rows, e.row)
					}
				}
				if encoded := marshalCappedPluginCatalogJSON(rows, maxPluginCatalogJSONBytes); encoded != "" {
					env[spec.JSONEnvVar] = encoded
				}
			}
		}
	}
	if len(env) == 0 {
		return nil, nil
	}
	return env, counts
}

// resolveSkillCatalogInputs resolves both Core catalog_inputs and plugin-owned
// catalog_schemas for a Skill execution on a target. Zero per-skill slug switches.
func (h *GatewayHub) resolveSkillCatalogInputs(
	ctx context.Context,
	sk platformSkillRecord,
	target monitorTargetRef,
) (map[string]string, map[string]int) {
	mergedEnv := make(map[string]string)
	mergedCounts := make(map[string]int)

	if keys := declaredCatalogInputsForSkill(sk); len(keys) > 0 {
		env, counts := h.resolveCatalogInputsForTarget(ctx, target.Cluster, target.Instance, keys)
		for k, v := range env {
			mergedEnv[k] = v
		}
		for k, v := range counts {
			mergedCounts[k] = v
		}
	}
	if pEnv, pCounts := h.resolvePluginCatalogSchemaInputs(ctx, sk, target); len(pEnv) > 0 {
		for k, v := range pEnv {
			mergedEnv[k] = v
		}
		for k, v := range pCounts {
			mergedCounts[k] = v
		}
	}
	if len(mergedEnv) == 0 {
		return nil, nil
	}
	return mergedEnv, mergedCounts
}

// marshalCappedPluginCatalogJSON serializes validated non-secret catalog rows
// into a compact JSON array bounded by maxBytes so shell command lines stay
// well below ARG_MAX on both target Agents and remote SSH hosts.
func marshalCappedPluginCatalogJSON(rows []map[string]string, maxBytes int) string {
	if len(rows) == 0 || maxBytes <= 2 {
		return ""
	}
	if b, err := json.Marshal(rows); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	lo, hi := 0, len(rows)
	var best string
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, err := json.Marshal(rows[:mid])
		if err == nil && len(b) <= maxBytes {
			best = string(b)
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return best
}
