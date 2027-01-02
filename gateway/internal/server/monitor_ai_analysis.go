package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	monitorAIAnalysisAbnormalTimeout = 90 * time.Second
	monitorAIAnalysisHealthyTimeout  = 45 * time.Second
	monitorAIAnalysisMaxDigestBytes  = 16 * 1024
	monitorAIAnalysisMaxSummaryBytes = 12 * 1024
	monitorAIAnalysisMaxSampleHosts  = 40
	monitorAIHostClockSkewThreshold  = 10 * time.Minute
	envMonitorAIModel                = "DOOPS_MONITOR_AI_MODEL"
)

var monitorDigestIPv4Pattern = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}`)

func isASCIIIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '-' || b == '_'
}

func isValidIPv4String(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return false
		}
	}
	return true
}

// extractNetworkIPv4s extracts standalone IPv4 literals while ignoring IPv4
// fragments embedded inside hostnames or asset identifiers (such as
// "cluster-node0013.198.51.100.247").
func extractNetworkIPv4s(text string) []string {
	indices := monitorDigestIPv4Pattern.FindAllStringIndex(text, -1)
	if len(indices) == 0 {
		return nil
	}
	out := make([]string, 0, len(indices))
	for _, idx := range indices {
		start, end := idx[0], idx[1]
		if start > 0 && isASCIIIdentByte(text[start-1]) {
			continue
		}
		if end < len(text) && isASCIIIdentByte(text[end]) {
			continue
		}
		ip := text[start:end]
		if !isValidIPv4String(ip) || ip == "0.0.0.0" || ip == "127.0.0.1" {
			continue
		}
		out = append(out, ip)
	}
	return out
}

func detectHostClockSkewBlindSpot(label string, it monitorRunItemRecord) string {
	if len(bytes.TrimSpace(it.ArtifactJSON)) == 0 || it.FinishedAtMs <= 0 {
		return ""
	}
	var doc struct {
		CollectedAt string `json:"collected_at"`
	}
	if json.Unmarshal(it.ArtifactJSON, &doc) != nil {
		return ""
	}
	raw := strings.TrimSpace(doc.CollectedAt)
	if raw == "" {
		return ""
	}
	hostTime, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return ""
	}
	gwTime := time.UnixMilli(it.FinishedAtMs).UTC()
	delta := hostTime.Sub(gwTime).Truncate(time.Second)
	if delta < monitorAIHostClockSkewThreshold && delta > -monitorAIHostClockSkewThreshold {
		return ""
	}
	sign := "+"
	if delta < 0 {
		sign = ""
	}
	return fmt.Sprintf("clock_skew:%s(host=%s,gateway=%s,delta=%s%s)", label, hostTime.UTC().Format(time.RFC3339), gwTime.Format(time.RFC3339), sign, delta.String())
}

type monitorIPHostCount struct {
	IP     string
	Hosts  map[string]struct{}
	Assets []string
	Hits   int
}

type monitorCheckGroup struct {
	ID           string
	Name         string
	Status       string
	SignalClass  string
	HostCount    int
	SampleDetail string
}

type monitorArtifactContextSnippet struct {
	Findings []struct {
		Category    string `json:"category"`
		RootCause   string `json:"root_cause"`
		Severity    string `json:"severity"`
		SignalClass string `json:"signal_class"`
		Title       string `json:"title"`
		Reason      string `json:"reason"`
		Asset       string `json:"asset"`
		Comm        string `json:"comm"`
		Image       string `json:"image"`
		Context     string `json:"context"`
	} `json:"findings"`
	CoverageGaps []struct {
		Module string `json:"module"`
		Reason string `json:"reason"`
	} `json:"coverage_gaps"`
	Host *struct {
		Hostname          string  `json:"hostname"`
		MemTotalBytes     int64   `json:"memory_total_bytes"`
		MemUsedBytes      int64   `json:"memory_used_bytes"`
		MemSharedBytes    int64   `json:"memory_shared_bytes"`
		MemAvailableBytes int64   `json:"memory_available_bytes"`
		SwapUsedBytes     int64   `json:"swap_used_bytes"`
		MemSharedPct      float64 `json:"memory_shared_percent"`
	} `json:"host"`
	TopMemProcesses []struct {
		Comm   string  `json:"comm"`
		MemPct float64 `json:"mem_pct"`
	} `json:"top_mem_processes"`
}

func monitorDigestItemLabel(it monitorRunItemRecord) string {
	label := cleanDigestAssetLabel(it.AssetName)
	if label == "" {
		if mName, _ := it.Evidence["machine_name"].(string); strings.TrimSpace(mName) != "" {
			label = strings.TrimSpace(mName)
		}
	}
	if label == "" {
		label = strings.TrimSpace(it.AssetID)
	}
	if label == "" && it.Instance != "" {
		label = strings.Trim(it.Cluster+"/"+it.Instance, "/")
	}
	if addr, _ := it.Evidence["machine_address"].(string); strings.TrimSpace(addr) != "" && !strings.Contains(label, strings.TrimSpace(addr)) {
		label = fmt.Sprintf("%s (%s)", label, strings.TrimSpace(addr))
	}
	return agentserver.TruncateUTF8Head(agentserver.RedactSecretText(label), 72)
}

func monitorItemsHaveCandidateSignals(items []monitorRunItemRecord) bool {
	for _, it := range items {
		for _, ck := range it.Checks {
			if strings.EqualFold(strings.TrimSpace(ck.SignalClass), "candidate") {
				return true
			}
		}
	}
	return false
}

// buildMonitorBatchAnalysisDigest builds a compact, redacted Stage-2 evidence
// digest for a completed inspection run, including deterministic cross-host
// IP correlation and blind-spot signals.
func buildMonitorBatchAnalysisDigest(run monitorRunRecord, items []monitorRunItemRecord) string {
	var b strings.Builder
	tz := time.FixedZone("CST", 8*3600)
	started := time.UnixMilli(run.StartedAtMs).In(tz).Format("2006-01-02 15:04:05 -07:00")
	finished := time.UnixMilli(run.FinishedAtMs).In(tz).Format("2006-01-02 15:04:05 -07:00")

	fmt.Fprintf(&b, "run_id=%s status=%s trigger=%s\n", run.ID, run.Status, run.TriggerKind)
	if run.ScheduleName != "" {
		fmt.Fprintf(&b, "schedule=%s\n", agentserver.RedactSecretText(run.ScheduleName))
	}
	if len(run.Skills) > 0 {
		fmt.Fprintf(&b, "skills=%s\n", strings.Join(run.Skills, ","))
	}
	fmt.Fprintf(&b, "window=%s ~ %s (duration_ms=%d)\n", started, finished, run.DurationMs)
	fmt.Fprintf(&b, "targets=%d assets=%d offline=%d pass=%d warning=%d critical=%d skipped=%d\n",
		run.TotalTargets, run.TotalAssets, run.OfflineTargets,
		run.PassedChecks, run.WarningChecks, run.FailedChecks, run.SkippedChecks)

	ipStats := map[string]*monitorIPHostCount{}
	checkGroups := map[string]*monitorCheckGroup{}
	var blindSpots []string
	var loopbackAlerts []string
	var candidateRows []string
	var abnormalRows []string
	var baselineGroups = map[string]*monitorCheckGroup{}
	var diffHighlights []string
	var activityHighlights []string
	var healthHighlights []string
	var securityHighlights []string
	executedDurations := 0
	for _, it := range items {
		if it.Status != "offline" && it.Status != "skipped" {
			executedDurations++
		}
	}

	for _, it := range items {
		hostKey := it.Cluster + "/" + it.Instance + "/" + it.AssetID
		label := monitorDigestItemLabel(it)
		if it.Status == "offline" {
			blindSpots = append(blindSpots, fmt.Sprintf("offline:%s(%s)", label, it.Reason))
		}
		if executedDurations >= 5 && it.Status != "offline" && it.Status != "skipped" && it.DurationMs >= 0 && it.DurationMs <= 15 && len(bytes.TrimSpace(it.ArtifactJSON)) == 0 {
			blindSpots = append(blindSpots, fmt.Sprintf("fast_item:%s(%dms,check_cache_or_truncate)", label, it.DurationMs))
		}
		if skewNote := detectHostClockSkewBlindSpot(label, it); skewNote != "" {
			blindSpots = append(blindSpots, skewNote)
		}
		var itemAbn []string
		var itemCandidates []string
		for _, ck := range it.Checks {
			if ck.Status == "pass" {
				continue
			}
			cleanDetail := agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(ck.Detail)), 200)
			sigClass := strings.ToLower(strings.TrimSpace(ck.SignalClass))
			if ck.Status == "skipped" || sigClass == "coverage_gap" {
				blindSpots = append(blindSpots, fmt.Sprintf("%s:%s/%s(%s)", nonEmptyOr(sigClass, "skipped"), label, ck.ID, cleanDetail))
				continue
			}
			if sigClass == "baseline" {
				bgKey := ck.ID + "|baseline"
				bg, ok := baselineGroups[bgKey]
				if !ok {
					bg = &monitorCheckGroup{ID: ck.ID, Name: ck.Name, Status: "info", SignalClass: "baseline", SampleDetail: fmt.Sprintf("%s: %s", label, cleanDetail)}
					baselineGroups[bgKey] = bg
				}
				bg.HostCount++
				continue
			}
			lowerDetail := strings.ToLower(cleanDetail)
			if strings.Contains(lowerDetail, "rc=1") || strings.Contains(lowerDetail, "ps 执行失败") || strings.Contains(lowerDetail, "不可读") {
				blindSpots = append(blindSpots, fmt.Sprintf("collector_degraded:%s/%s(%s)", label, ck.ID, cleanDetail))
			}
			if strings.Contains(cleanDetail, "127.0.0.1") && ck.Status != "skipped" {
				loopbackAlerts = append(loopbackAlerts, fmt.Sprintf("%s/%s:%s", label, ck.ID, cleanDetail))
			}
			gKey := ck.ID + "|" + ck.Status + "|" + sigClass
			g, ok := checkGroups[gKey]
			if !ok {
				g = &monitorCheckGroup{ID: ck.ID, Name: ck.Name, Status: ck.Status, SignalClass: sigClass, SampleDetail: cleanDetail}
				checkGroups[gKey] = g
			}
			g.HostCount++
			if sigClass == "candidate" {
				itemCandidates = append(itemCandidates, fmt.Sprintf("%s(%s): %s", ck.ID, agentserver.TruncateUTF8Head(agentserver.RedactSecretText(ck.Value), 48), cleanDetail))
			} else if ck.Status == "critical" || ck.Status == "warning" {
				itemAbn = append(itemAbn, fmt.Sprintf("%s=%s(%s): %s", ck.ID, ck.Status, agentserver.TruncateUTF8Head(agentserver.RedactSecretText(ck.Value), 48), agentserver.TruncateUTF8Head(cleanDetail, 120)))
				seenInItem := map[string]bool{}
				for _, ip := range extractNetworkIPv4s(cleanDetail) {
					entry, exists := ipStats[ip]
					if !exists {
						entry = &monitorIPHostCount{IP: ip, Hosts: map[string]struct{}{}}
						ipStats[ip] = entry
					}
					entry.Hits++
					if !seenInItem[ip] {
						seenInItem[ip] = true
						entry.Hosts[hostKey] = struct{}{}
						if len(entry.Assets) < 6 {
							entry.Assets = append(entry.Assets, label)
						}
					}
				}
			}
		}
		if it.Diff != nil && len(it.Diff.AddedChecks) > 0 && len(diffHighlights) < 16 {
			for _, ac := range it.Diff.AddedChecks {
				if monitorCheckIsNonAlert(ac) && !strings.EqualFold(ac.SignalClass, "candidate") {
					continue
				}
				if ac.Status == "pass" {
					continue
				}
				diffHighlights = append(diffHighlights, fmt.Sprintf("- [NEW] %s %s(%s): %s", label, ac.ID, ac.Status, agentserver.TruncateUTF8Head(agentserver.RedactSecretText(nonEmptyOr(ac.Detail, ac.Value)), 120)))
				if len(diffHighlights) >= 16 {
					break
				}
			}
		}
		// Extract rich factual context (findings with process/image context, memory shared breakdown, coverage gaps) for AI understanding.
		var memCtxNote string
		if len(it.ArtifactJSON) > 0 {
			var ctxDoc monitorArtifactContextSnippet
			if json.Unmarshal(it.ArtifactJSON, &ctxDoc) == nil {
				for _, cg := range ctxDoc.CoverageGaps {
					if len(blindSpots) < 20 && (cg.Module != "" || cg.Reason != "") {
						blindSpots = append(blindSpots, fmt.Sprintf("gap:%s/%s(%s)", label, agentserver.TruncateUTF8Head(agentserver.RedactSecretText(cg.Module), 32), agentserver.TruncateUTF8Head(agentserver.RedactSecretText(cg.Reason), 80)))
					}
				}
				if ctxDoc.Host != nil && ctxDoc.Host.MemTotalBytes > 0 && ctxDoc.Host.MemSharedPct >= 30 {
					var topProcs []string
					for i, tp := range ctxDoc.TopMemProcesses {
						if i >= 3 || tp.Comm == "" {
							break
						}
						topProcs = append(topProcs, fmt.Sprintf("%s(%.1f%%)", tp.Comm, tp.MemPct))
					}
					memCtxNote = fmt.Sprintf(" [mem_ctx: shared=%.1f%% avail=%dMiB swap=%dMiB top_mem=%s]",
						ctxDoc.Host.MemSharedPct,
						ctxDoc.Host.MemAvailableBytes/(1024*1024),
						ctxDoc.Host.SwapUsedBytes/(1024*1024),
						strings.Join(topProcs, ","))
				}
				for _, f := range ctxDoc.Findings {
					sc := strings.ToLower(strings.TrimSpace(f.SignalClass))
					if sc == "candidate" && len(candidateRows) < 24 {
						desc := nonEmptyOr(strings.TrimSpace(f.Title), strings.TrimSpace(f.Reason))
						extra := []string{}
						if strings.TrimSpace(f.Image) != "" {
							extra = append(extra, "image="+strings.TrimSpace(f.Image))
						}
						if strings.TrimSpace(f.Context) != "" {
							extra = append(extra, "ctx="+agentserver.TruncateUTF8Head(agentserver.RedactSecretText(f.Context), 140))
						}
						suffix := ""
						if len(extra) > 0 {
							suffix = " [" + strings.Join(extra, "; ") + "]"
						}
						candidateRows = append(candidateRows, fmt.Sprintf("- [candidate/%s] %s: %s%s", nonEmptyOr(f.RootCause, nonEmptyOr(f.Category, "signal")), label, agentserver.TruncateUTF8Head(agentserver.RedactSecretText(desc), 140), suffix))
					}
				}
			}
		}
		if len(itemCandidates) > 0 && len(candidateRows) < 24 {
			candidateRows = append(candidateRows, fmt.Sprintf("- [candidate_check] %s: %s%s", label, strings.Join(itemCandidates, "; "), memCtxNote))
		}
		if len(itemAbn) > 0 || it.Status == "critical" || it.Status == "error" || it.Status == "warning" {
			abnormalRows = append(abnormalRows, fmt.Sprintf("- [%s] %s (%s): %s%s", it.Status, label, it.AssetID, strings.Join(itemAbn, "; "), memCtxNote))
		}
		if len(it.ArtifactJSON) > 0 && (len(activityHighlights) < 40 || len(healthHighlights) < 24 || len(securityHighlights) < 24) {
			var doc inspectionArtifactActivitySnippet
			if json.Unmarshal(it.ArtifactJSON, &doc) == nil {
				agentLabel := strings.Trim(it.Cluster+"/"+it.Instance, "/")
				for _, sh := range doc.SecurityHighlights {
					if len(securityHighlights) >= 24 {
						break
					}
					kind := inspectionSnippetStr(sh, "kind", 32)
					sev := inspectionSnippetStr(sh, "severity", 24)
					target := inspectionSnippetStr(sh, "target", 80)
					detail := inspectionSnippetStr(sh, "detail", 180)
					if target != "" || detail != "" {
						securityHighlights = append(securityHighlights, fmt.Sprintf("- [%s/%s] %s: %s", nonEmptyOr(sev, "info"), nonEmptyOr(kind, "security"), target, detail))
					}
				}
				for _, hh := range doc.HealthHighlights {
					if len(healthHighlights) >= 24 {
						break
					}
					kind := inspectionSnippetStr(hh, "kind", 32)
					sev := inspectionSnippetStr(hh, "severity", 24)
					target := inspectionSnippetStr(hh, "target", 80)
					detail := inspectionSnippetStr(hh, "detail", 180)
					if target != "" || detail != "" {
						healthHighlights = append(healthHighlights, fmt.Sprintf("- [%s/%s] %s: %s", nonEmptyOr(sev, "info"), nonEmptyOr(kind, "health"), target, detail))
					}
				}
				for _, u := range doc.UserSummaries {
					if len(activityHighlights) >= 40 {
						break
					}
					actor := inspectionSnippetStr(u, "actor", 48)
					res := inspectionSnippetStr(u, "resources", 96)
					sum := inspectionSnippetStr(u, "summary", 120)
					if actor != "" {
						activityHighlights = append(activityHighlights, fmt.Sprintf("- [user_summary] actor=%s agent=%s resources=%s summary=%s", actor, agentLabel, res, sum))
					}
				}
				for _, act := range doc.Activities {
					if len(activityHighlights) >= 40 {
						break
					}
					actor := inspectionSnippetStr(act, "actor", 48)
					ch := inspectionSnippetStr(act, "channel", 24)
					res := inspectionSnippetStr(act, "resource", 96)
					op := inspectionSnippetStr(act, "operation", 120)
					risk := inspectionSnippetStr(act, "risk", 24)
					if actor != "" || op != "" {
						activityHighlights = append(activityHighlights, fmt.Sprintf("- [%s] actor=%s agent=%s channel=%s resource=%s op=%s", nonEmptyOr(risk, "normal"), actor, agentLabel, ch, res, op))
					}
				}
			}
		}
	}

	// Cross-host repeated IPs (sorted by host count desc, then hits desc).
	var repeatedIPs []*monitorIPHostCount
	for _, st := range ipStats {
		if len(st.Hosts) >= 2 {
			repeatedIPs = append(repeatedIPs, st)
		}
	}
	sort.Slice(repeatedIPs, func(i, j int) bool {
		if len(repeatedIPs[i].Hosts) != len(repeatedIPs[j].Hosts) {
			return len(repeatedIPs[i].Hosts) > len(repeatedIPs[j].Hosts)
		}
		if repeatedIPs[i].Hits != repeatedIPs[j].Hits {
			return repeatedIPs[i].Hits > repeatedIPs[j].Hits
		}
		return repeatedIPs[i].IP < repeatedIPs[j].IP
	})
	if len(repeatedIPs) > 0 {
		b.WriteString("\n[cross_host_correlated_ips]\n")
		for i, st := range repeatedIPs {
			if i >= 10 {
				break
			}
			fmt.Fprintf(&b, "- %s: hosts=%d hits=%d sample=%s\n", st.IP, len(st.Hosts), st.Hits, strings.Join(st.Assets, ","))
		}
	}

	// Grouped checks summary.
	var groups []*monitorCheckGroup
	for _, g := range checkGroups {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		ri, rj := monitorCheckStatusRank(groups[i].Status), monitorCheckStatusRank(groups[j].Status)
		if ri != rj {
			return ri > rj
		}
		if groups[i].HostCount != groups[j].HostCount {
			return groups[i].HostCount > groups[j].HostCount
		}
		return groups[i].ID < groups[j].ID
	})
	if len(groups) > 0 {
		b.WriteString("\n[check_groups]\n")
		for i, g := range groups {
			if i >= 20 {
				break
			}
			fmt.Fprintf(&b, "- %s [%s] hosts=%d sample=%s\n", g.ID, g.Status, g.HostCount, g.SampleDetail)
		}
	}

	if len(loopbackAlerts) > 0 {
		b.WriteString("\n[loopback_127_0_0_1_signals]\n")
		for i, s := range loopbackAlerts {
			if i >= 10 {
				break
			}
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}

	if len(blindSpots) > 0 {
		b.WriteString("\n[blind_spots_and_degraded_checks]\n")
		for i, s := range blindSpots {
			if i >= 15 {
				break
			}
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}

	if len(candidateRows) > 0 {
		b.WriteString("\n[candidate_signals_for_ai_understanding]\n")
		for _, row := range candidateRows {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	if len(diffHighlights) > 0 {
		b.WriteString("\n[new_signals_since_previous_run]\n")
		for _, row := range diffHighlights {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	if len(abnormalRows) > 0 {
		// Prioritize critical/error hosts ahead of warning-only hosts so key evidence is never clipped.
		sort.SliceStable(abnormalRows, func(i, j int) bool {
			ci := strings.HasPrefix(abnormalRows[i], "- [critical]") || strings.HasPrefix(abnormalRows[i], "- [error]")
			cj := strings.HasPrefix(abnormalRows[j], "- [critical]") || strings.HasPrefix(abnormalRows[j], "- [error]")
			return ci && !cj
		})
		b.WriteString("\n[abnormal_hosts_sample]\n")
		for i, row := range abnormalRows {
			if i >= monitorAIAnalysisMaxSampleHosts {
				fmt.Fprintf(&b, "- ...(%d more abnormal hosts omitted)\n", len(abnormalRows)-i)
				break
			}
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	if len(baselineGroups) > 0 {
		var bGroups []*monitorCheckGroup
		for _, bg := range baselineGroups {
			bGroups = append(bGroups, bg)
		}
		sort.Slice(bGroups, func(i, j int) bool {
			if bGroups[i].HostCount != bGroups[j].HostCount {
				return bGroups[i].HostCount > bGroups[j].HostCount
			}
			return bGroups[i].ID < bGroups[j].ID
		})
		b.WriteString("\n[static_baseline_debt_summary]\n")
		for i, bg := range bGroups {
			if i >= 12 {
				break
			}
			fmt.Fprintf(&b, "- %s (%s) hosts=%d sample=%s\n", bg.ID, bg.Name, bg.HostCount, bg.SampleDetail)
		}
	}

	if len(activityHighlights) > 0 {
		b.WriteString("\n[item_activity_highlights]\n")
		for _, row := range activityHighlights {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	if len(healthHighlights) > 0 {
		b.WriteString("\n[item_health_highlights]\n")
		for _, row := range healthHighlights {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	if len(securityHighlights) > 0 {
		b.WriteString("\n[item_security_highlights]\n")
		for _, row := range securityHighlights {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	return agentserver.TruncateUTF8Head(b.String(), monitorAIAnalysisMaxDigestBytes)
}

func buildMonitorBatchAnalysisInstruction(run monitorRunRecord, digest string) string {
	hasCandidates := strings.Contains(digest, "[candidate_signals_for_ai_understanding]")
	allHealthy := run.FailedChecks == 0 && run.WarningChecks == 0 && run.OfflineTargets == 0 && run.Status == "success" && !hasCandidates
	hasActivityHighlights := strings.Contains(digest, "[item_activity_highlights]")
	hasHealthHighlights := strings.Contains(digest, "[item_health_highlights]")
	hasSecurityHighlights := strings.Contains(digest, "[item_security_highlights]")
	var b strings.Builder
	b.WriteString("你是 DoOps 巡检理解与定性引擎。架构红线：脚本只抓客观事实与上下文，代码只做确定性硬底线分桶，语义理解、真伪研判、常态过滤与人话结论全部由你完成。\n")
	b.WriteString("请严格只读分析（不要执行写操作、不要修改任何主机配置、不要输出任何凭据或敏感载荷）。所有时间使用东八区 +08:00。\n\n")
	b.WriteString("【强制输出格式】请先输出**唯一一个** ```json 结构化研判块（供控制台首页、安全中心与通知引擎直接消费），紧随其后输出 2～5 句自然平实的中文总结（禁止僵化套模板、禁止输出 run_id/毫秒耗时/原始命令行/恐慌式“火情”措辞）：\n")
	b.WriteString("```json\n")
	b.WriteString(`{"verdict_level":"healthy|attention|incident","headline":"一句话平实人话结论（写明真实主机/站点与本质，不超过60字）","actionable_items":[{"severity":"incident|warning","asset":"真实主机名(IP)或域名","title":"具体问题短标题","detail":"客观事实与影响","recommendation":"一句务实只读核验或处置建议","category":"availability|resource|security"}],"explained_normal":[{"asset":"真实主机名(IP)或域名","title":"被识别为常态或基线的线索","classification":"explained_normal|baseline","reason":"为什么属于正常架构、厂商常态或常规基线而非真异常"}],"coverage_notes":["简明采集盲区说明（无盲区可为空数组）"]}`)
	b.WriteString("\n```\n\n")
	b.WriteString("【统一异常判定铁律】\n")
	b.WriteString("1. 什么是真异常（verdict_level=incident，进 actionable_items）：已经发生或即将造成业务中断、硬件故障、数据损坏或活跃入侵的真实问题（如挖矿进程、反弹 Shell、(deleted)内存马、ld.so.preload 劫持、恶意 cron、矿池/C2 外联、公网 .env/.git/heapdump 泄露、真高频暴破、陌生新增且无合法厂商归属的 UID=0、核心在用有流量站点真 5xx/不可达、Node NotReady、磁盘逼近写满、真实 OOM 压力）。\n")
	b.WriteString("2. 什么属于正常架构或厂商常态（classification=explained_normal，绝不进 actionable_items，绝不拉高 verdict_level）：\n")
	b.WriteString("   - 数据库宿主机（如 Oracle/PostgreSQL/Redis）高 shared/SGA 共享内存预分配且 CPU 正常、无 Swap 抖动；\n")
	b.WriteString("   - 厂商套件自带运维账号或代理（例如海康安防平台运行 /home/hikvision/web/opsMgr* 对应的 opsmgr 账号）；\n")
	b.WriteString("   - 标准运维自愈/编排容器（如 willfarrell/autoheal、watchtower 等）挂载 docker.sock；\n")
	b.WriteString("   - 纯接口/微服务站点今日 PV 很高但探针访问根路径 / 返回 404/403/400；\n")
	b.WriteString("   - 整点 +8h 时区解读偏差（非真实 NTP 篡改）。\n")
	b.WriteString("3. 什么属于静态合规/加固基线债（classification=baseline，绝不判成 incident，绝不上首页红线）：yum/apt 待更新软件包数量、内网目录 0777 权限、纯内网 Docker 映射 0.0.0.0:3306、PermitRootLogin=yes、kernel.dmesg_restrict=0、缺少安全响应头、停用站点历史 DNS 漂移。\n")
	b.WriteString("4. 采集盲区（如缺 python3 降级 POSIX sh、K8s 单 Pod 视角、SA 权限受限）只写入 coverage_notes，绝不判成异常或故障。\n")
	b.WriteString("5. 若全部线索经理解均为 explained_normal 或 baseline，请将 verdict_level 设为 healthy，actionable_items 置空数组 []，并在 headline 平实说明“未发现真实故障或活跃入侵”。\n")
	b.WriteString("6. 证据纪律：当聚合证据缺少日志时间戳/时间窗、Accepted 成功登录记录或源主机取证数据时，严禁定性为“已确认活跃攻击/爆破”或断言“非历史未轮转日志”，必须将确定事实与待验证假设分开表述。\n")
	if hasSecurityHighlights {
		b.WriteString("7. 请以安全运营同事的口吻汇总安全态势。如无活跃入侵/高危暴露/边界失联，客观说明“无活跃入侵迹象，常规补丁与权限基线建议排期治理”，控制正文在 300 字以内。\n")
	} else if hasHealthHighlights {
		b.WriteString("7. 请以系统运维同事的口吻汇总运行情况。优先说明真实离线、逼近写满磁盘与真故障，合并重复资产，控制正文在 300 字以内。\n")
	} else if hasActivityHighlights {
		b.WriteString("7. 当前为人员操作审计：按人合并连续操作，日常开发/排障属正常行为（verdict_level=healthy），仅真实破坏/窃密/外传/未授权旁路才进 actionable_items，控制正文在 300 字以内。\n")
	} else if allHealthy {
		b.WriteString("7. 本轮全部通过且无待研判线索：verdict_level 填 healthy，actionable_items 为 []，正文 2～3 句极简确认即可。\n")
	}
	b.WriteString("\n---\n")
	b.WriteString(digest)
	return b.String()
}

type rawMonitorAIJudgmentJSON struct {
	VerdictLevel    string                       `json:"verdict_level"`
	Headline        string                       `json:"headline"`
	ActionableItems []monitorRunAIActionableItem `json:"actionable_items"`
	ExplainedNormal []monitorRunAIExplainedItem  `json:"explained_normal"`
	CoverageNotes   []string                     `json:"coverage_notes"`
}

func normalizeAIVerdictLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "healthy", "pass", "ok", "normal":
		return "healthy"
	case "attention", "warning", "warn":
		return "attention"
	case "incident", "critical", "high", "alert":
		return "incident"
	default:
		return ""
	}
}

func parseMonitorBatchAIJudgment(cleaned string) (parsed *rawMonitorAIJudgmentJSON, prose string) {
	prose = strings.TrimSpace(cleaned)
	loc := fencedJSONBlockPattern.FindStringSubmatchIndex(cleaned)
	if len(loc) >= 4 {
		candidate := strings.TrimSpace(cleaned[loc[2]:loc[3]])
		var obj rawMonitorAIJudgmentJSON
		if json.Unmarshal([]byte(candidate), &obj) == nil {
			obj.VerdictLevel = normalizeAIVerdictLevel(obj.VerdictLevel)
			obj.Headline = agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(obj.Headline)), 200)
			if obj.VerdictLevel != "" || obj.Headline != "" || len(obj.ActionableItems) > 0 || len(obj.ExplainedNormal) > 0 || len(obj.CoverageNotes) > 0 {
				sanitizedAct := make([]monitorRunAIActionableItem, 0, len(obj.ActionableItems))
				for _, it := range obj.ActionableItems {
					if len(sanitizedAct) >= 12 {
						break
					}
					title := agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Title)), 120)
					if title == "" {
						continue
					}
					sev := strings.ToLower(strings.TrimSpace(it.Severity))
					if sev == "critical" || sev == "high" || sev == "incident" {
						sev = "incident"
					} else {
						sev = "warning"
					}
					sanitizedAct = append(sanitizedAct, monitorRunAIActionableItem{
						Severity:       sev,
						Asset:          agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Asset)), 80),
						Title:          title,
						Detail:         agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Detail)), 220),
						Recommendation: agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Recommendation)), 180),
						Category:       agentserver.TruncateUTF8Head(strings.ToLower(strings.TrimSpace(it.Category)), 32),
					})
				}
				obj.ActionableItems = sanitizedAct

				sanitizedExp := make([]monitorRunAIExplainedItem, 0, len(obj.ExplainedNormal))
				for _, it := range obj.ExplainedNormal {
					if len(sanitizedExp) >= 12 {
						break
					}
					title := agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Title)), 120)
					if title == "" {
						continue
					}
					cls := strings.ToLower(strings.TrimSpace(it.Classification))
					if cls != "baseline" {
						cls = "explained_normal"
					}
					sanitizedExp = append(sanitizedExp, monitorRunAIExplainedItem{
						Asset:          agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Asset)), 80),
						Title:          title,
						Classification: cls,
						Reason:         agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(it.Reason)), 200),
					})
				}
				obj.ExplainedNormal = sanitizedExp

				sanitizedCov := make([]string, 0, len(obj.CoverageNotes))
				for _, note := range obj.CoverageNotes {
					if len(sanitizedCov) >= 8 {
						break
					}
					n := agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(note)), 160)
					if n != "" {
						sanitizedCov = append(sanitizedCov, n)
					}
				}
				obj.CoverageNotes = sanitizedCov

				if obj.VerdictLevel == "" {
					hasInc := false
					for _, a := range obj.ActionableItems {
						if a.Severity == "incident" {
							hasInc = true
							break
						}
					}
					switch {
					case hasInc:
						obj.VerdictLevel = "incident"
					case len(obj.ActionableItems) > 0:
						obj.VerdictLevel = "attention"
					default:
						obj.VerdictLevel = "healthy"
					}
				}

				before := strings.TrimSpace(cleaned[:loc[0]])
				after := strings.TrimSpace(cleaned[loc[1]:])
				switch {
				case before != "" && after != "":
					prose = before + "\n\n" + after
				case after != "":
					prose = after
				case before != "":
					prose = before
				default:
					prose = obj.Headline
				}
				return &obj, prose
			}
		}
	}
	return nil, prose
}

func extractMonitorAIVerdict(summary string) string {
	lines := strings.Split(summary, "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if isTransientAIProgressLine(line) {
			continue
		}
		line = strings.TrimSpace(strings.TrimLeft(line, "#*-0123456789. "))
		line = strings.TrimSpace(strings.Trim(line, "*"))
		if line == "" ||
			isTransientAIProgressLine(line) ||
			strings.HasPrefix(line, "DoOps 巡检研判") ||
			strings.HasPrefix(line, "巡检研判") ||
			strings.HasPrefix(line, "本轮巡检总结") ||
			(strings.HasPrefix(line, "总体定性") && len([]rune(line)) <= 8) {
			continue
		}
		if strings.HasPrefix(line, "总体定性：") || strings.HasPrefix(line, "总体定性:") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "总体定性："), "总体定性:"))
		}
		if line != "" {
			return agentserver.TruncateUTF8Head(line, 240)
		}
	}
	return ""
}

func isTransientAIProgressLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "[waiting]") ||
		strings.HasPrefix(trimmed, "[progress]") ||
		strings.HasPrefix(trimmed, "[tool:") ||
		strings.HasPrefix(trimmed, "[error] ")
}

func stripTransientAIProgressLines(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if isTransientAIProgressLine(line) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// stripLeadingToolProgressTokens removes concatenated "[tool:<name>] <status>"
// prefixes emitted by legacy runtimes that mix tool lifecycle events into text output.
func stripLeadingToolProgressTokens(s string) string {
	trimmed := strings.TrimSpace(s)
	for strings.HasPrefix(trimmed, "[tool:") {
		closeIdx := strings.IndexByte(trimmed, ']')
		if closeIdx <= len("[tool:") {
			break
		}
		rest := strings.TrimLeft(trimmed[closeIdx+1:], " \t")
		// Consume a single lowercase/underscore status token (e.g. in_progress, completed, failed).
		end := 0
		for end < len(rest) {
			c := rest[end]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
				end++
				continue
			}
			break
		}
		if end == 0 {
			break
		}
		trimmed = strings.TrimLeft(rest[end:], " \t\r\n")
	}
	return trimmed
}

// dedupeRepeatedAIOutput collapses exact duplicated halves emitted when a
// runtime appends the terminal assistant message twice (even if legacy tool
// lifecycle tokens were prefixed before the first copy).
func dedupeRepeatedAIOutput(s string) string {
	trimmed := stripTransientAIProgressLines(stripLeadingToolProgressTokens(s))
	trimmed = stripLeadingToolProgressTokens(trimmed)
	n := len(trimmed)
	if n < 80 {
		return trimmed
	}
	half := n / 2
	// Fast path: exact even split or split around newline/whitespace boundary.
	for delta := -2; delta <= 2; delta++ {
		idx := half + delta
		if idx <= 0 || idx >= n {
			continue
		}
		left := strings.TrimSpace(trimmed[:idx])
		right := strings.TrimSpace(trimmed[idx:])
		if left != "" && left == right {
			return left
		}
	}
	return trimmed
}

func monitorExecutedTargetsFromItems(items []monitorRunItemRecord) map[string]struct{} {
	out := make(map[string]struct{})
	for _, it := range items {
		if it.Status == "offline" || it.Status == "skipped" {
			continue
		}
		if it.Cluster != "" && it.Instance != "" {
			out[tunnelKey(it.Cluster, it.Instance)] = struct{}{}
		}
	}
	return out
}

func isMonitorAITargetBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "busy") || strings.Contains(msg, "in_progress")
}

func runBatchMonitorAIAnalysis(
	ctx context.Context,
	h *GatewayHub,
	plan monitorRunPlan,
	run monitorRunRecord,
	items []monitorRunItemRecord,
	executedTargets map[string]struct{},
) *monitorRunAIAnalysis {
	started := time.Now()
	if h == nil || h.client == nil || len(executedTargets) == 0 {
		return &monitorRunAIAnalysis{
			Status:       "skipped",
			Error:        "ai_analysis_no_online_target",
			AnalyzedAtMs: time.Now().UnixMilli(),
			DurationMs:   time.Since(started).Milliseconds(),
		}
	}
	keys := make([]string, 0, len(executedTargets))
	for k := range executedTargets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cluster, instance, ok := strings.Cut(keys[0], "/")
	if !ok || cluster == "" || instance == "" {
		return &monitorRunAIAnalysis{
			Status:       "skipped",
			Error:        "ai_analysis_target_invalid",
			AnalyzedAtMs: time.Now().UnixMilli(),
			DurationMs:   time.Since(started).Milliseconds(),
		}
	}

	timeout := monitorAIAnalysisAbnormalTimeout
	if run.FailedChecks == 0 && run.WarningChecks == 0 && run.OfflineTargets == 0 && run.Status == "success" && !monitorItemsHaveCandidateSignals(items) {
		timeout = monitorAIAnalysisHealthyTimeout
	}
	digest := buildMonitorBatchAnalysisDigest(run, items)
	instruction := buildMonitorBatchAnalysisInstruction(run, digest)

	auditItem := monitorRunItemRecord{
		RunID:    run.ID,
		Cluster:  cluster,
		Instance: instance,
		AssetID:  "run-ai-analysis",
		Evidence: map[string]any{},
	}
	configuredModel := strings.TrimSpace(os.Getenv(envMonitorAIModel))
	sessionID := "run-ai-" + run.ID
	promptArgs := map[string]any{
		"session_id":  sessionID,
		"instruction": instruction,
		"operation":   "ask",
	}
	if configuredModel != "" {
		promptArgs["model"] = configuredModel
	}
	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, plan.Auth), timeout)
	defer cancel()
	var (
		rawOut string
		err    error
	)
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt*6) * time.Second
			select {
			case <-callCtx.Done():
				err = callCtx.Err()
			case <-time.After(backoff):
			}
			if err != nil {
				break
			}
		}
		rawOut, err = h.runMonitorTool(callCtx, &auditItem, "doops_agent_prompt", promptArgs, "")
		if err == nil || !isMonitorAITargetBusyErr(err) {
			break
		}
	}
	durationMs := time.Since(started).Milliseconds()
	if err != nil {
		errCode := "ai_analysis_unavailable"
		if callCtx.Err() == context.DeadlineExceeded {
			errCode = "ai_analysis_timeout"
		} else if isMonitorAITargetBusyErr(err) {
			errCode = "ai_analysis_target_busy"
		}
		return &monitorRunAIAnalysis{
			Status:         "degraded",
			Model:          configuredModel,
			SessionID:      sessionID,
			TargetCluster:  cluster,
			TargetInstance: instance,
			Error:          errCode,
			AnalyzedAtMs:   time.Now().UnixMilli(),
			DurationMs:     durationMs,
		}
	}
	cleaned := agentserver.TruncateUTF8Head(dedupeRepeatedAIOutput(agentserver.RedactSecretText(rawOut)), monitorAIAnalysisMaxSummaryBytes)
	if cleaned == "" {
		return &monitorRunAIAnalysis{
			Status:         "degraded",
			Model:          configuredModel,
			SessionID:      sessionID,
			TargetCluster:  cluster,
			TargetInstance: instance,
			Error:          "ai_analysis_empty",
			AnalyzedAtMs:   time.Now().UnixMilli(),
			DurationMs:     durationMs,
		}
	}
	parsed, prose := parseMonitorBatchAIJudgment(cleaned)
	res := &monitorRunAIAnalysis{
		Status:         "completed",
		Model:          configuredModel,
		SessionID:      sessionID,
		TargetCluster:  cluster,
		TargetInstance: instance,
		Verdict:        extractMonitorAIVerdict(prose),
		Summary:        prose,
		AnalyzedAtMs:   time.Now().UnixMilli(),
		DurationMs:     durationMs,
	}
	if parsed != nil {
		res.VerdictLevel = parsed.VerdictLevel
		res.Headline = parsed.Headline
		res.ActionableItems = parsed.ActionableItems
		res.ExplainedNormal = parsed.ExplainedNormal
		res.CoverageNotes = parsed.CoverageNotes
		if parsed.Headline != "" {
			res.Verdict = parsed.Headline
		}
	}
	return res
}
