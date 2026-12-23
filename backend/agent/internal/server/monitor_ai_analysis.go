package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	HostCount    int
	SampleDetail string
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
		fmt.Fprintf(&b, "schedule=%s\n", redactSecretText(run.ScheduleName))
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
	var abnormalRows []string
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
		label := it.AssetName
		if label == "" {
			label = it.AssetID
		}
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
		for _, ck := range it.Checks {
			if ck.Status == "pass" {
				continue
			}
			cleanDetail := truncateUTF8Head(redactSecretText(strings.TrimSpace(ck.Detail)), 180)
			if ck.Status == "skipped" {
				blindSpots = append(blindSpots, fmt.Sprintf("skipped:%s/%s(%s)", label, ck.ID, cleanDetail))
			}
			lowerDetail := strings.ToLower(cleanDetail)
			if strings.Contains(lowerDetail, "rc=1") || strings.Contains(lowerDetail, "ps 执行失败") || strings.Contains(lowerDetail, "不可读") {
				blindSpots = append(blindSpots, fmt.Sprintf("collector_degraded:%s/%s(%s)", label, ck.ID, cleanDetail))
			}
			if strings.Contains(cleanDetail, "127.0.0.1") && ck.Status != "skipped" {
				loopbackAlerts = append(loopbackAlerts, fmt.Sprintf("%s/%s:%s", label, ck.ID, cleanDetail))
			}
			gKey := ck.ID + "|" + ck.Status
			g, ok := checkGroups[gKey]
			if !ok {
				g = &monitorCheckGroup{ID: ck.ID, Name: ck.Name, Status: ck.Status, SampleDetail: cleanDetail}
				checkGroups[gKey] = g
			}
			g.HostCount++
			if ck.Status == "critical" || ck.Status == "warning" {
				itemAbn = append(itemAbn, fmt.Sprintf("%s=%s(%s)", ck.ID, ck.Status, truncateUTF8Head(redactSecretText(ck.Value), 48)))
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
		if len(itemAbn) > 0 || it.Status == "critical" || it.Status == "error" || it.Status == "warning" {
			abnormalRows = append(abnormalRows, fmt.Sprintf("- [%s] %s (%s): %s", it.Status, label, it.AssetID, strings.Join(itemAbn, "; ")))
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

	if len(abnormalRows) > 0 {
		b.WriteString("\n[abnormal_hosts_sample]\n")
		for i, row := range abnormalRows {
			if i >= monitorAIAnalysisMaxSampleHosts {
				fmt.Fprintf(&b, "- ...(%d more abnormal hosts omitted)\n", len(abnormalRows)-i)
				break
			}
			fmt.Fprintf(&b, "%s\n", row)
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

	return truncateUTF8Head(b.String(), monitorAIAnalysisMaxDigestBytes)
}

func buildMonitorBatchAnalysisInstruction(run monitorRunRecord, digest string) string {
	allHealthy := run.FailedChecks == 0 && run.WarningChecks == 0 && run.OfflineTargets == 0 && run.Status == "success"
	hasActivityHighlights := strings.Contains(digest, "[item_activity_highlights]")
	hasHealthHighlights := strings.Contains(digest, "[item_health_highlights]")
	hasSecurityHighlights := strings.Contains(digest, "[item_security_highlights]")
	var b strings.Builder
	b.WriteString("你是 DoOps 巡检研判助手。请严格只读分析（不要执行写操作、不要修改任何主机配置、不要输出任何凭据或敏感载荷）。\n")
	if hasSecurityHighlights {
		b.WriteString("请像一位靠谱的安全运营同事给负责人做 30 秒口头同步一样，用自然、平实、分清轻重缓急的中文总结当前平台的安全态势（总字数控制在 360 字以内）：\n")
		b.WriteString("写作原则：\n")
		b.WriteString("1. 禁止僵化套模板：不要使用 # 标题或固定表单字段，直接用 2～4 条自然短句按优先级说明即可。\n")
		b.WriteString("2. 区分紧急威胁与常规整改：如有活跃攻击/挖矿/暴破/高危漏洞/边界防线故障，优先点出具体主机、域名或来源 IP 与立即止损建议；如主要是待更新软件包、0777 文件权限或基线偏离，客观说明“无活跃入侵迹象，建议排期修补和收权”，避免制造不必要恐慌。\n")
		b.WriteString("3. 精炼可读：正常无异常的安全支柱一句话带过即可，不要逐项报流水；严禁输出 run_id、毫秒耗时、通过/告警项计数、原始命令行或任何凭据原文。\n")
		b.WriteString("4. 所有时间使用东八区 +08:00。\n")
	} else if hasHealthHighlights {
		b.WriteString("请像一位靠谱的系统运维同事给负责人做 30 秒口头同步一样，用自然、平实、重点清晰的中文总结当前集群的资源水位与系统异常（总字数控制在 360 字以内）：\n")
		b.WriteString("写作原则：\n")
		b.WriteString("1. 禁止僵化套模板：不要使用 # 标题，不要机械罗列固定表单字段；直接按轻重缓急用 2～4 条自然流畅的短句说明即可。\n")
		b.WriteString("2. 先报关键问题：如有 Agent 离线、内存/磁盘/CPU 高水位（写出具体主机名/IP 和使用率）、未恢复阈值告警，或 K8s/主机/网站/安全巡检中的真实异常，直截了当说清对象、现状和一句务实的排查建议。\n")
		b.WriteString("3. 过滤噪音与重复：健康或正常的机器不必逐台罗列；若同一台机器在资源和巡检里重复出现，自然合并为一句；严禁输出 run_id、毫秒耗时、通过/告警项计数、原始命令行或任何凭据原文。\n")
		b.WriteString("4. 客观克制：高水位但未宕机的资源按“值得尽快排查/清理”平实提醒，不要过度渲染；所有时间使用东八区 +08:00。\n")
	} else if hasActivityHighlights {
		b.WriteString("请像一位靠谱的团队运维同事给负责人做 30 秒口头同步一样，用自然、平实、通俗的中文总结本周期非管理员账号在各 Agent 上做了什么（总字数控制在 320 字以内）：\n")
		b.WriteString("写作原则：\n")
		b.WriteString("1. 禁止僵化套模板：不要对每个人重复套用“操作资源/做了什么/风险判断”固定三段表单，也不要使用 # 标题；直接用自然流畅的短句按人分条说明即可。\n")
		b.WriteString("2. 不强行拔高风险：日常开发、AI 辅助写代码、清理临时/项目目录、装常用工具包、常规环境排查都属于正常行为，如实平实描述即可，不要动辄贴“高风险”“需确认”标签。\n")
		b.WriteString("3. 写清核心事实：每条自然写出 **谁**、在 **哪个 Agent** 上、针对 **什么项目/资源** 做了什么事（把同类连续命令融合成一句人话，严禁贴原始 Shell 命令行、管道、run_id、耗时毫秒或通过/告警计数，严禁出现原始 usr_xxx ID 或凭据原文）。\n")
		b.WriteString("4. 实事求是提醒异常：仅当确实存在破坏系统目录、删审计日志、凭据明文泄露、反弹 Shell 或未授权旁路登录等明确问题时，顺带点出具体风险和一句建议；若均属正常使用，结尾自然带一句“整体均为正常使用，未发现异常”即可。\n")
	} else if allHealthy {
		b.WriteString("本轮巡检全部通过。请用极简中文给出 3～5 行总结：总体定性、覆盖与盲区提示（如有 skipped/未覆盖）、无需处置或常规建议。所有时间使用 +08:00。\n")
	} else {
		b.WriteString("请基于下方本轮巡检聚合证据（必要时可用只读工具核对，如已足够则直接输出，避免冗长），输出精简结构化中文研判：\n")
		b.WriteString("1. 总体定性（1～2 句，识别跨主机同源聚类、疑似误报/回环信号、历史未轮转日志风险）\n")
		b.WriteString("2. 已确认事实（列出关键异常与聚类计数，严禁编造未出现的事实）\n")
		b.WriteString("3. 合理推测（如疑似批量扫描/配置误报/基线漂移）\n")
		b.WriteString("4. 当前盲区（离线、采集失败、耗时异常或缺失的取证面）\n")
		b.WriteString("5. 分级建议（P0/P1/P2 只读核验与处置建议）\n")
		b.WriteString("证据纪律：当聚合证据缺少日志时间戳/时间窗、Accepted 成功登录记录或源主机取证数据时，严禁定性为“已确认活跃攻击/爆破”或断言“非历史未轮转日志”，必须将确定事实与待验证假设分开表述。\n")
		b.WriteString("所有时间统一使用东八区 +08:00，控制总长度在 1200 字以内。\n")
	}
	b.WriteString("\n---\n")
	b.WriteString(digest)
	return b.String()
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
			return truncateUTF8Head(line, 240)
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
	if run.FailedChecks == 0 && run.WarningChecks == 0 && run.OfflineTargets == 0 && run.Status == "success" {
		timeout = monitorAIAnalysisHealthyTimeout
	}
	digest := buildMonitorBatchAnalysisDigest(run, items)
	if kbContext := recallKnowledgeBaseForMonitorRun(ctx, h, plan.Auth, cluster, instance, run, items); kbContext != "" {
		digest += "\n" + kbContext
	}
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
	cleaned := truncateUTF8Head(dedupeRepeatedAIOutput(redactSecretText(rawOut)), monitorAIAnalysisMaxSummaryBytes)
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
	return &monitorRunAIAnalysis{
		Status:         "completed",
		Model:          configuredModel,
		SessionID:      sessionID,
		TargetCluster:  cluster,
		TargetInstance: instance,
		Verdict:        extractMonitorAIVerdict(cleaned),
		Summary:        cleaned,
		AnalyzedAtMs:   time.Now().UnixMilli(),
		DurationMs:     durationMs,
	}
}
