"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import type { Session, Target } from "@/lib/client"
import {
  fetchClusters,
  fetchMachines,
  fetchSystems,
  type BusinessSystemRecord,
  type ClusterAssetRecord,
  type MachineAssetRecord,
} from "@/lib/assets"
import type { SituationSubTab, TargetTab } from "@/lib/console-views"
import {
  buildRunReportCSV,
  fetchMonitorRunDetail,
  formatBytesCompact,
  type MonitorResourceSnapshot,
  type MonitorRunDetailData,
} from "@/lib/monitor-engine"
import { buildAttentionItems } from "@/lib/dashboard-summary"
import { isMachineResourceSnapshot, isSSHCollectedSnapshot } from "@/lib/machine-resource-summary"
import {
  extractSecurityDeviceCards,
  formatWebsiteKpiBadge,
  formatWebsitePanelBadge,
  selectLatestSecurityRuns,
} from "@/lib/situational-dashboard"
import { fetchPlatformSkills } from "@/lib/skills-registry"
import { useMonitorOverview } from "@/lib/use-monitor-overview"
import {
  analyzeInspectionWithAi,
  buildCustomReportHtml,
  buildCustomReportMarkdown,
  type ReportSectionKey,
} from "@/lib/inspection-report"
import { ActivityIcon, RefreshIcon, SparkIcon } from "./icons"
import { AssetTopologyPanel } from "./asset-topology-panel"
import {
  Badge,
  Button,
  Card,
  CardContent,
  Checkbox,
  Inline,
  Input,
  PageHeader,
  PageTabs,
  SegmentedControl,
  Stack,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui"

interface BusinessWebsiteRow {
  name: string
  url?: string
  entry_url?: string
  scheme?: string
  domain?: string
  path?: string
  environment?: string
  cluster?: string
  instance?: string
  bound_target?: string
}

function formatWebsiteRowUrl(w: BusinessWebsiteRow): string {
  const direct = (w.url || w.entry_url || "").trim()
  if (direct) return direct
  const domain = (w.domain || "").trim().replace(/\.$/, "")
  if (!domain) return ""
  const scheme = w.scheme === "http" ? "http" : "https"
  const rawPath = (w.path || "/").trim() || "/"
  const path = rawPath.startsWith("/") ? rawPath : `/${rawPath}`
  return `${scheme}://${domain}${path}`
}

function isPublicWebsiteEnv(env?: string): boolean {
  const s = (env || "").trim().toLowerCase()
  if (!s) return false
  if (s.includes("仅内网") || s.includes("仅校内") || s.includes("外网拒绝")) return false
  return s === "public" || s.includes("对外公开") || s.includes("外网") || s.includes("公网") || s.includes("互联网")
}

function isClosedWebsiteEnv(env?: string): boolean {
  const s = (env || "").trim().toLowerCase()
  return s.includes("已关闭") || s.includes("已停用") || s === "closed" || s === "disabled"
}

const REPORT_SECTIONS: { key: ReportSectionKey; label: string }[] = [
  { key: "topology_coverage", label: "业务 → 集群 → 机器整体架构" },
  { key: "system_gpu", label: "机器与集群资源水位（含 GPU）" },
  { key: "app_database", label: "应用与数据库运行观测" },
  { key: "inspection_vuln", label: "巡检执行与产物概览" },
  { key: "security_events", label: "实时阈值告警记录" },
  { key: "ai_remediation", label: "异常项与处置建议" },
]

function downloadFile(filename: string, content: string, mime: string) {
  const url = URL.createObjectURL(new Blob([content], { type: mime }))
  const a = document.createElement("a")
  a.href = url
  a.download = filename
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function fmtClock(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return "—"
  return new Date(ms).toLocaleTimeString("zh-CN", { hour12: false })
}

function fmtDateTime(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return "—"
  return new Date(ms).toLocaleString("zh-CN", { hour12: false })
}

function normalizeUrl(raw?: string): string {
  return (raw || "").trim().toLowerCase().replace(/\/+$/, "")
}

function hasTag(m: MachineAssetRecord, tag: string): boolean {
  return (m.tags ?? []).some((t) => t.toLowerCase() === tag.toLowerCase())
}

function isKeyAsset(m: MachineAssetRecord): boolean {
  return hasTag(m, "重点资产") || hasTag(m, "tier=core")
}

function isInactiveMachine(m: MachineAssetRecord): boolean {
  return hasTag(m, "inactive")
}

function priorityVariant(p: "P0" | "P1" | "P2"): "danger" | "warning" | "outline" {
  if (p === "P0") return "danger"
  if (p === "P1") return "warning"
  return "outline"
}

function humanizeError(raw: string): string {
  const s = (raw || "").trim()
  if (!s) return "连接异常"
  if (s.includes("certificate has expired")) return "TLS 证书已过期"
  if (s.includes("Hostname mismatch")) return "TLS 证书域名不匹配"
  if (s.includes("self-signed")) return "自签名证书不可信"
  if (s.includes("timed out")) return "请求超时"
  const httpMatch = s.match(/HTTP Error (\d{3})(?::\s*(.*))?/i)
  if (httpMatch) return `HTTP ${httpMatch[1]}${httpMatch[2] ? ` ${httpMatch[2]}` : ""}`
  return s.length > 64 ? `${s.slice(0, 64)}…` : s
}

interface ActionableRiskItem {
  id: string
  priority: "P0" | "P1" | "P2"
  source: string
  title: string
  evidence: string
  targetCluster?: string
  targetInstance?: string
  runId?: string
}

export function SituationalDashboardPanel({
  session,
  targets,
  subTab: controlledSubTab,
  onSubTabChange,
  clusterFilter,
  onOpenTarget,
  onOpenInspection,
  onOpenResourceMonitor,
  onOpenArea,
}: {
  session: Session
  targets: Target[]
  subTab?: SituationSubTab
  onSubTabChange?: (next: SituationSubTab) => void
  clusterFilter?: string
  onOpenTarget?: (cluster: string, instance: string, tab: TargetTab) => void
  onOpenInspection?: (runId?: string) => void
  onOpenResourceMonitor?: (targetKey?: string) => void
  onOpenArea?: (area: "systems" | "clusters" | "machines") => void
}) {
  const [internalSubTab, setInternalSubTab] = useState<SituationSubTab>(controlledSubTab ?? "dashboard")
  const subTab: SituationSubTab = controlledSubTab ?? internalSubTab
  const setSubTab = (next: SituationSubTab) => {
    if (next !== "dashboard") setReportOpen(false)
    if (controlledSubTab === undefined) setInternalSubTab(next)
    onSubTabChange?.(next)
  }

  const [latestDetail, setLatestDetail] = useState<MonitorRunDetailData | null>(null)
  const [webRunDetail, setWebRunDetail] = useState<MonitorRunDetailData | null>(null)
  const [securityRunDetails, setSecurityRunDetails] = useState<MonitorRunDetailData[]>([])
  const [securitySkillSlugs, setSecuritySkillSlugs] = useState<Set<string> | null>(null)
  const [securitySkillsError, setSecuritySkillsError] = useState("")
  const [websiteSeverityFilter, setWebsiteSeverityFilter] = useState<"all" | "critical" | "warning">("all")
  const [systems, setSystems] = useState<BusinessSystemRecord[]>([])
  const [clusters, setClusters] = useState<ClusterAssetRecord[]>([])
  const [machines, setMachines] = useState<MachineAssetRecord[]>([])
  const [assetWarning, setAssetWarning] = useState("")
  const [rankDim, setRankDim] = useState<"disk" | "memory" | "cpu">("disk")

  // Report export modal state
  const [reportOpen, setReportOpen] = useState(false)
  const [reportTitle, setReportTitle] = useState("平台运维态势与安全巡检报告")
  const [reportSections, setReportSections] = useState<ReportSectionKey[]>(REPORT_SECTIONS.map((s) => s.key))

  const {
    data: overview,
    loading,
    error,
    refresh: reloadOverview,
  } = useMonitorOverview(session, { range: "24h", cluster: clusterFilter })

  const loadAssets = useCallback(async () => {
    const [sysRes, clsRes, mchRes] = await Promise.allSettled([
      fetchSystems(),
      fetchClusters(),
      fetchMachines(),
    ])
    const failures: string[] = []
    if (sysRes.status === "fulfilled") {
      setSystems(sysRes.value)
    } else {
      failures.push(`业务系统（${(sysRes.reason as Error)?.message || "读取失败"}）`)
    }
    if (clsRes.status === "fulfilled") {
      setClusters(clsRes.value)
    } else {
      failures.push(`集群资产（${(clsRes.reason as Error)?.message || "读取失败"}）`)
    }
    if (mchRes.status === "fulfilled") {
      setMachines(mchRes.value)
    } else {
      failures.push(`机器资产（${(mchRes.reason as Error)?.message || "读取失败"}）`)
    }
    setAssetWarning(failures.length ? `部分台账读取失败：${failures.join("；")}，请点击「刷新」重试。` : "")
  }, [])

  useEffect(() => {
    void loadAssets()
  }, [loadAssets])

  useEffect(() => {
    let cancelled = false
    setSecuritySkillsError("")
    fetchPlatformSkills(session, { category: "security" })
      .then((res) => {
        if (cancelled) return
        setSecuritySkillSlugs(new Set((res.skills ?? []).map((s) => s.slug.trim().toLowerCase()).filter(Boolean)))
      })
      .catch((err) => {
        if (cancelled) return
        setSecuritySkillSlugs(null)
        setSecuritySkillsError((err as Error)?.message || "读取安全类能力包目录失败")
      })
    return () => {
      cancelled = true
    }
  }, [session])

  // Fetch details of latest website probe run, latest security-category telemetry runs, and latest overall run
  useEffect(() => {
    let cancelled = false
    const runs = overview?.recent_runs ?? []
    const latestRun = runs[0]
    const webRun = runs.find(
      (r) =>
        (r.skills ?? []).some((sk) => sk.toLowerCase().includes("web") || sk.toLowerCase().includes("site")) &&
        (r.passed_checks + r.warning_checks + r.failed_checks > 0),
    )
    const secRuns = securitySkillSlugs ? selectLatestSecurityRuns(runs, securitySkillSlugs) : []
    const secRunIds = secRuns.map((r) => r.id)

    const idsToFetch = Array.from(new Set([latestRun?.id, webRun?.id, ...secRunIds].filter(Boolean) as string[]))
    if (idsToFetch.length === 0) {
      setLatestDetail(null)
      setWebRunDetail(null)
      setSecurityRunDetails([])
      return
    }

    Promise.all(
      idsToFetch.map((id) =>
        fetchMonitorRunDetail(session, id)
          .then((d) => [id, d] as const)
          .catch(() => [id, null] as const),
      ),
    ).then((entries) => {
      if (cancelled) return
      const byId = new Map(entries)
      setLatestDetail(latestRun?.id ? (byId.get(latestRun.id) ?? null) : null)
      setWebRunDetail(webRun?.id ? (byId.get(webRun.id) ?? null) : null)
      setSecurityRunDetails(secRunIds.map((id) => byId.get(id)).filter((d): d is MonitorRunDetailData => Boolean(d)))
    })
    return () => {
      cancelled = true
    }
  }, [overview?.recent_runs, securitySkillSlugs, session])

  const reload = useCallback(() => {
    reloadOverview()
    void loadAssets()
  }, [reloadOverview, loadAssets])

  const onlineTargets = useMemo(() => targets.filter((t) => t.status !== "offline"), [targets])
  const resources = useMemo(() => overview?.resources ?? [], [overview?.resources])
  const recentRuns = useMemo(() => overview?.recent_runs ?? [], [overview?.recent_runs])
  const thresholdAlerts = useMemo(() => overview?.threshold_alerts ?? [], [overview?.threshold_alerts])

  // Real machine snapshots first; fall back to sampled host/cluster snapshots if CMDB SSH rows are absent
  // so the situational dashboard never reports 0 sampled hosts when telemetry actually exists.
  const machineSnapshots = useMemo(() => {
    let raw = resources.filter((r) => isMachineResourceSnapshot(r) || isSSHCollectedSnapshot(r))
    if (raw.length === 0) {
      raw = resources.filter(
        (r) =>
          (r.cpu_percent != null || r.memory_percent != null || r.disk_percent != null) &&
          r.asset_kind !== "container" &&
          r.asset_kind !== "app" &&
          r.asset_kind !== "database",
      )
    }
    // Deduplicate legacy "asset_id:skill" vs "asset_id" keeping newest non-stale snapshot per machine
    const byId = new Map<string, MonitorResourceSnapshot>()
    for (const r of raw) {
      const baseId = `${r.cluster}/${r.instance}/${(r.asset_id || "").split(":")[0] || r.asset_id}`
      const prev = byId.get(baseId)
      if (!prev || (!r.stale && prev.stale) || (r.collected_at_ms > prev.collected_at_ms && r.stale === prev.stale)) {
        byId.set(baseId, r)
      }
    }
    return Array.from(byId.values())
  }, [resources])

  // Security & specialized device telemetry cards strictly filtered by skill category === "security"
  const securityCards = useMemo(
    () => (securitySkillSlugs ? extractSecurityDeviceCards(securityRunDetails, securitySkillSlugs) : []),
    [securityRunDetails, securitySkillSlugs],
  )

  // Real website inventory & probed status from latest website probe run
  const websiteStats = useMemo(() => {
    const activeSystems = systems.filter((sys) => sys.active !== false)
    const sites: { systemId: string; systemName: string; owner: string; name: string; url: string; env: string; isPublic: boolean }[] = []
    let closedCount = 0
    for (const sys of activeSystems) {
      for (const w of sys.websites ?? []) {
        const u = formatWebsiteRowUrl(w)
        if (!u) continue
        if (isClosedWebsiteEnv(w.environment)) {
          closedCount++
          continue
        }
        sites.push({
          systemId: sys.asset_id,
          systemName: sys.name,
          owner: sys.owner || "",
          name: w.name || sys.name,
          url: u,
          env: w.environment || "仅内网",
          isPublic: isPublicWebsiteEnv(w.environment),
        })
      }
    }

    const probedByUrl = new Map<
      string,
      { status: "pass" | "warning" | "critical"; code: number; latencyMs: number; error: string; certDays?: number | null; internalUrl?: string }
    >()
    for (const it of webRunDetail?.items ?? []) {
      const aj = it.artifact_json as Record<string, unknown> | undefined
      const endpoints = Array.isArray(aj?.endpoints) ? (aj.endpoints as Record<string, unknown>[]) : []
      for (const ep of endpoints) {
        const rawUrl = String(ep.url || "")
        if (!rawUrl) continue
        const stRaw = String(ep.status || "pass")
        const st: "pass" | "warning" | "critical" =
          stRaw === "critical" || stRaw === "failed" ? "critical" : stRaw === "warning" ? "warning" : "pass"
        const internalUrl =
          (typeof ep.internal_url === "string" && ep.internal_url.trim()) ||
          (typeof ep.backend_url === "string" && ep.backend_url.trim()) ||
          (typeof ep.upstream_url === "string" && ep.upstream_url.trim()) ||
          (typeof ep.resolved_ip === "string" && ep.resolved_ip.trim()) ||
          (typeof ep.dns_internal === "string" && ep.dns_internal.trim()) ||
          ""
        probedByUrl.set(normalizeUrl(rawUrl), {
          status: st,
          code: Number(ep.status_code || 0),
          latencyMs: Number(ep.latency_ms || 0),
          error: String(ep.error || ""),
          certDays: typeof ep.cert_days_left === "number" ? ep.cert_days_left : null,
          internalUrl: internalUrl || undefined,
        })
      }
    }

    let publicCount = 0
    let internalCount = 0
    let okCount = 0
    let warnCount = 0
    let critCount = 0
    let unprobedCount = 0
    let certIssueCount = 0
    const abnormalSites: {
      name: string
      url: string
      internalUrl?: string
      env: string
      isPublic: boolean
      status: "warning" | "critical"
      code: number
      latencyMs: number
      error: string
      certDays?: number | null
    }[] = []

    for (const site of sites) {
      if (site.isPublic) publicCount++
      else internalCount++
      const p = probedByUrl.get(normalizeUrl(site.url))
      if (!p) {
        unprobedCount++
      } else {
        const isCertProblem =
          (p.certDays != null && p.certDays <= 30) ||
          p.error.includes("certificate") ||
          p.error.includes("SSL")
        if (isCertProblem) certIssueCount++
        if (p.status === "critical") {
          critCount++
          abnormalSites.push({ ...site, status: "critical", code: p.code, latencyMs: p.latencyMs, error: p.error, certDays: p.certDays, internalUrl: p.internalUrl })
        } else if (p.status === "warning") {
          warnCount++
          abnormalSites.push({ ...site, status: "warning", code: p.code, latencyMs: p.latencyMs, error: p.error, certDays: p.certDays, internalUrl: p.internalUrl })
        } else {
          okCount++
        }
      }
    }

    // Prioritize public-facing & TLS cert failures first
    abnormalSites.sort((a, b) => {
      if (a.isPublic !== b.isPublic) return a.isPublic ? -1 : 1
      if (a.status !== b.status) return a.status === "critical" ? -1 : 1
      return a.url.localeCompare(b.url)
    })

    const probedCount = okCount + warnCount + critCount
    const availabilityPct = probedCount > 0 ? Math.round((okCount / probedCount) * 1000) / 10 : null

    return {
      totalSystems: activeSystems.length,
      totalSites: sites.length,
      closedCount,
      publicCount,
      internalCount,
      probedCount,
      okCount,
      warnCount,
      critCount,
      unprobedCount,
      certIssueCount,
      availabilityPct,
      abnormalSites,
      lastRunId: webRunDetail?.run.id,
      lastRunAtMs: webRunDetail?.run.finished_at_ms || webRunDetail?.run.started_at_ms,
    }
  }, [systems, webRunDetail])

  // Machine inventory summary (real CMDB machines only)
  const machineStats = useMemo(() => {
    const active = machines.filter((m) => !isInactiveMachine(m))
    const keyAssets = active.filter((m) => isKeyAsset(m))
    const highDisk = machineSnapshots.filter((s) => (s.disk_percent ?? 0) >= 80)
    const highMem = machineSnapshots.filter((s) => (s.memory_percent ?? 0) >= 80)
    const highCpu = machineSnapshots.filter((s) => (s.cpu_percent ?? 0) >= 80)
    return {
      total: machines.length,
      activeCount: active.length,
      keyCount: keyAssets.length,
      sampledCount: machineSnapshots.length,
      highDiskCount: highDisk.length,
      highMemCount: highMem.length,
      highCpuCount: highCpu.length,
    }
  }, [machines, machineSnapshots])

  // High-watermark real machine ranking (never includes Agent self-skill rows)
  const rankedMachines = useMemo(() => {
    const list = [...machineSnapshots]
    list.sort((a, b) => {
      if (rankDim === "disk") return (b.disk_percent ?? -1) - (a.disk_percent ?? -1)
      if (rankDim === "memory") return (b.memory_percent ?? -1) - (a.memory_percent ?? -1)
      return (b.cpu_percent ?? -1) - (a.cpu_percent ?? -1)
    })
    return list.slice(0, 8)
  }, [machineSnapshots, rankDim])

  // Actionable risk queue unified with Home dashboard buildAttentionItems + website/security checks
  const riskQueue = useMemo<ActionableRiskItem[]>(() => {
    const items: ActionableRiskItem[] = []
    const seenIds = new Set<string>()
    const coveredTargets = new Set<string>()
    const pushUnique = (item: ActionableRiskItem) => {
      if (seenIds.has(item.id)) return
      seenIds.add(item.id)
      items.push(item)
    }

    // 0. Unified platform attention items (same source of truth as Home dashboard:
    // threshold alerts, critical/warning host & Agent snapshots, failed/critical runs, offline targets).
    const attention = buildAttentionItems({
      onlineTargets,
      directoryTargets: targets,
      monitorOverview: overview,
      maxItems: 50,
    })
    for (const att of attention.items) {
      const priority: "P0" | "P1" | "P2" =
        att.severity === "critical" ? "P0" : att.severity === "warning" || att.severity === "offline" ? "P1" : "P2"
      const source =
        att.kind === "threshold_alert"
          ? "阈值告警"
          : att.kind === "failed_run"
            ? "巡检异常"
            : att.kind === "offline_target"
              ? "节点离线"
              : "资源健康"
      const [clusterPart, instancePart] = att.targetKey ? att.targetKey.split("/") : [undefined, undefined]
      if (att.targetKey && (att.kind === "threshold_alert" || att.kind === "resource_health")) {
        coveredTargets.add(att.targetKey)
      }
      pushUnique({
        id: `att:${att.id}`,
        priority,
        source,
        title: att.title,
        evidence: att.detail,
        targetCluster: clusterPart,
        targetInstance: instancePart,
        runId: att.runId,
      })
    }

    // 1. High-watermark machine disk / memory alerts not already covered by target-level attention
    for (const snap of machineSnapshots) {
      const cleanName = (snap.asset_name || snap.asset_id).replace(/\s*·\s*.*$/, "").trim()
      const targetKey = `${snap.cluster}/${snap.instance}`
      if (coveredTargets.has(targetKey) && snap.asset_id === snap.instance) {
        continue
      }
      if ((snap.disk_percent ?? 0) >= 85) {
        pushUnique({
          id: `disk:${snap.cluster}/${snap.instance}/${snap.asset_id}`,
          priority: (snap.disk_percent ?? 0) >= 92 ? "P0" : "P1",
          source: "主机磁盘",
          title: `${cleanName} 磁盘使用率 ${(snap.disk_percent ?? 0).toFixed(1)}%`,
          evidence: `已用 ${formatBytesCompact(snap.disk_used_bytes)} / ${formatBytesCompact(snap.disk_total_bytes)}，存在写满宕机风险`,
          targetCluster: snap.cluster,
          targetInstance: snap.instance,
          runId: snap.run_id,
        })
      }
      if ((snap.memory_percent ?? 0) >= 85) {
        pushUnique({
          id: `mem:${snap.cluster}/${snap.instance}/${snap.asset_id}`,
          priority: (snap.memory_percent ?? 0) >= 95 ? "P0" : "P1",
          source: "主机内存",
          title: `${cleanName} 内存使用率 ${(snap.memory_percent ?? 0).toFixed(1)}%`,
          evidence: `已用 ${formatBytesCompact(snap.memory_used_bytes)} / ${formatBytesCompact(snap.memory_total_bytes)}，负载 ${snap.load_1m?.toFixed(2) ?? "—"}`,
          targetCluster: snap.cluster,
          targetInstance: snap.instance,
          runId: snap.run_id,
        })
      }
    }

    // 2. TLS certificate expired/invalid & public-facing website outages
    const certBroken = websiteStats.abnormalSites.filter(
      (s) => s.error.includes("certificate") || s.error.includes("SSL") || (s.certDays != null && s.certDays <= 14),
    )
    for (const site of certBroken.slice(0, 4)) {
      pushUnique({
        id: `cert:${site.url}`,
        priority: "P0",
        source: "网站证书",
        title: `${site.name}（${site.url}）`,
        evidence: humanizeError(site.error),
        runId: websiteStats.lastRunId,
      })
    }

    const publicOutages = websiteStats.abnormalSites.filter(
      (s) => s.isPublic && !certBroken.includes(s),
    )
    if (publicOutages.length > 0) {
      const sample = publicOutages.slice(0, 3).map((s) => `${s.name}(${humanizeError(s.error)})`).join("、")
      pushUnique({
        id: "web:public-outages",
        priority: "P0",
        source: "外网网站",
        title: `${publicOutages.length} 个对外公开网站探活异常`,
        evidence: `${sample}${publicOutages.length > 3 ? ` 等 ${publicOutages.length} 个站点` : ""}`,
        runId: websiteStats.lastRunId,
      })
    }

    // 3. Security & specialized scheduled inspection warnings/criticals
    for (const detail of securityRunDetails) {
      for (const it of detail.items ?? []) {
        const aj = it.artifact_json as Record<string, unknown> | undefined
        const checks = Array.isArray(aj?.checks) ? (aj.checks as Record<string, unknown>[]) : []
        for (const c of checks) {
          const st = String(c.status || "pass")
          if (st === "pass" || st === "ok") continue
          pushUnique({
            id: `sec:${it.asset_id}:${String(c.id || c.name)}`,
            priority: st === "critical" || st === "failed" ? "P0" : "P2",
            source: "安全防线",
            title: `${String(c.name || it.asset_name)}：${String(c.value || "")}`.trim(),
            evidence: String(c.detail || aj?.summary || ""),
            targetCluster: it.cluster,
            targetInstance: it.instance,
            runId: it.run_id,
          })
        }
      }
    }

    const rank: Record<"P0" | "P1" | "P2", number> = { P0: 0, P1: 1, P2: 2 }
    items.sort((a, b) => rank[a.priority] - rank[b.priority])
    return items
  }, [onlineTargets, targets, overview, machineSnapshots, websiteStats, securityRunDetails])

  // Latest scheduled runs deduplicated by schedule_name so admin sees every patrol's health at a glance
  const scheduledStatusRows = useMemo(() => {
    const seen = new Set<string>()
    const rows: typeof recentRuns = []
    for (const r of recentRuns) {
      const key = r.schedule_name || (r.skills ?? []).join(",") || r.id
      if (!key || seen.has(key)) continue
      seen.add(key)
      rows.push(r)
      if (rows.length >= 6) break
    }
    return rows
  }, [recentRuns])

  const p0Count = riskQueue.filter((r) => r.priority === "P0").length
  const p1Count = riskQueue.filter((r) => r.priority === "P1").length
  const p2Count = riskQueue.filter((r) => r.priority === "P2").length
  const summary = overview?.summary

  const analysis = useMemo(
    () => analyzeInspectionWithAi(latestDetail, overview),
    [latestDetail, overview],
  )

  function toggleSection(key: ReportSectionKey) {
    setReportSections((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]))
  }

  function exportReport(format: "html" | "md") {
    const title = reportTitle.trim() || "平台运维态势与安全巡检报告"
    const md = buildCustomReportMarkdown(
      {
        title,
        period: "24h",
        sections: reportSections,
      },
      overview,
      latestDetail,
      analysis,
    )
    if (format === "html") {
      downloadFile("doops-report.html", buildCustomReportHtml(title, md), "text/html;charset=utf-8")
    } else {
      downloadFile("doops-report.md", md, "text/markdown;charset=utf-8")
    }
  }

  const primaryOnline = onlineTargets[0]

  return (
    <Stack gap={5}>
      <PageHeader
        title="业务态势"
        description="面向运维值守的实时运行态总览：网络安全防线、站点可用性与证书、高水位机器与今日待处置故障。"
        actions={
          <Inline gap={2}>
            {onOpenResourceMonitor && (
              <Button variant="secondary" size="sm" onClick={() => onOpenResourceMonitor()}>
                前往机器资源
              </Button>
            )}
            <Button variant="secondary" size="sm" onClick={() => setReportOpen((v) => !v)}>
              导出值守报告
            </Button>
            <Button variant="secondary" size="sm" onClick={reload} disabled={loading}>
              <RefreshIcon className={loading ? "animate-spin" : ""} /> 刷新
            </Button>
          </Inline>
        }
      />

      <PageTabs
        items={[
          { id: "dashboard", label: "实时值守总览" },
          { id: "topology", label: "业务→集群→机器拓扑" },
        ]}
        value={subTab}
        onChange={(k) => setSubTab(k as SituationSubTab)}
      />

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {assetWarning && <StatusBanner tone="warning">{assetWarning}</StatusBanner>}

      {subTab === "topology" ? (
        <AssetTopologyPanel />
      ) : (
        <Stack gap={5}>
          {/* 1. Unified Duty Verdict Strip */}
          <Card>
            <CardContent className="flex flex-wrap items-center justify-between gap-3 py-3">
              <Inline gap={3} className="flex-wrap">
                {(() => {
                  const hasSamplingData =
                    machineSnapshots.length > 0 ||
                    resources.length > 0 ||
                    websiteStats.probedCount > 0 ||
                    recentRuns.length > 0
                  if (loading && !overview) {
                    return <Badge variant="outline">正在同步态势…</Badge>
                  }
                  if (error || !overview) {
                    return <Badge variant="warning">态势数据拉取异常</Badge>
                  }
                  if (p0Count > 0) {
                    return <Badge variant="danger">需立即处置 {p0Count} 项 P0</Badge>
                  }
                  if (p1Count > 0) {
                    return <Badge variant="warning">需关注 {p1Count} 项告警</Badge>
                  }
                  if (p2Count > 0) {
                    return <Badge variant="warning">存在 {p2Count} 项提醒</Badge>
                  }
                  if (!hasSamplingData) {
                    return <Badge variant="outline">暂无采样数据</Badge>
                  }
                  return <Badge variant="success">全网运行平稳</Badge>
                })()}
                <span className="text-sm text-foreground">
                  网站可用率{" "}
                  <strong className="font-mono">
                    {websiteStats.availabilityPct != null ? `${websiteStats.availabilityPct}%` : "待探活"}
                  </strong>
                  （{websiteStats.okCount}/{websiteStats.probedCount || websiteStats.totalSites}）
                </span>
                <span className="text-xs text-muted-foreground">
                  · 待办风险 {riskQueue.length} 项（P0:{p0Count} / P1:{p1Count} / P2:{p2Count}）
                  · 定时巡检 {summary?.active_schedules ?? 0} 个 · 在线 Agent {onlineTargets.length}/{targets.length}
                </span>
              </Inline>
              <span className="font-mono text-xs text-muted-foreground">
                同步 {fmtClock(summary?.last_collected_at_ms)}
              </span>
            </CardContent>
          </Card>

          {/* 2. Four Operational Decision KPI Cards */}
          <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
            <Card>
              <CardContent className="space-y-1.5 py-4">
                <div className="flex items-center justify-between">
                  <span className="text-xs text-muted-foreground">站点可用性</span>
                  {(() => {
                    const badge = formatWebsiteKpiBadge(websiteStats)
                    return <Badge variant={badge.variant}>{badge.label}</Badge>
                  })()}
                </div>
                <div className="font-mono text-2xl font-semibold text-foreground">
                  {websiteStats.okCount}
                  <span className="ml-1 text-sm font-normal text-muted-foreground">/ {websiteStats.totalSites} 站</span>
                </div>
                <div className="text-xs text-muted-foreground">
                  已测 {websiteStats.probedCount} · 未测 {websiteStats.unprobedCount} · 外网 {websiteStats.publicCount} · 内网 {websiteStats.internalCount}
                  {websiteStats.certIssueCount > 0 ? ` · 证书异常 ${websiteStats.certIssueCount}` : ""}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardContent className="space-y-1.5 py-4">
                <div className="flex items-center justify-between">
                  <span className="text-xs text-muted-foreground">今日待处置故障</span>
                  <Badge variant={p0Count > 0 ? "danger" : p1Count > 0 ? "warning" : "success"}>
                    {p0Count > 0 ? `P0 ${p0Count}` : "无 P0"}
                  </Badge>
                </div>
                <div className="font-mono text-2xl font-semibold text-foreground">
                  {riskQueue.length}
                  <span className="ml-1 text-sm font-normal text-muted-foreground">项</span>
                </div>
                <div className="text-xs text-muted-foreground">
                  P0 严重 {p0Count} · P1 告警 {p1Count} · P2 提醒 {p2Count}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardContent className="space-y-1.5 py-4">
                <div className="flex items-center justify-between">
                  <span className="text-xs text-muted-foreground">算力与存储实时水位</span>
                  <Badge variant={machineStats.highDiskCount > 0 ? "warning" : "outline"}>
                    {machineStats.highDiskCount > 0 ? `${machineStats.highDiskCount} 台高磁盘` : "水位正常"}
                  </Badge>
                </div>
                <div className="font-mono text-2xl font-semibold text-foreground">
                  {summary ? `${summary.avg_memory_percent.toFixed(0)}%` : "—"}
                  <span className="ml-1 text-sm font-normal text-muted-foreground">内存均载</span>
                </div>
                <div className="text-xs text-muted-foreground">
                  CPU {summary ? `${summary.avg_cpu_percent.toFixed(1)}%` : "—"} · 磁盘均值{" "}
                  {summary ? `${summary.avg_disk_percent.toFixed(1)}%` : "—"}
                  {summary && typeof summary.max_disk_percent === "number" && summary.max_disk_percent > 0
                    ? `（峰值 ${summary.max_disk_percent.toFixed(1)}%${summary.peak_disk_asset ? ` · ${summary.peak_disk_asset}` : ""}）`
                    : ""} · {summary?.total_cpu_cores ?? 0} 核 / {formatBytesCompact(summary?.total_memory_bytes)}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardContent className="space-y-1.5 py-4">
                <div className="flex items-center justify-between">
                  <span className="text-xs text-muted-foreground">在用机器与重点资产</span>
                  <Badge variant="outline">
                    {machineStats.activeCount === 0 && machineStats.sampledCount > 0
                      ? "未登记台账"
                      : `重点 ${machineStats.keyCount}`}
                  </Badge>
                </div>
                <div className="font-mono text-2xl font-semibold text-foreground">
                  {machineStats.activeCount > 0 ? machineStats.activeCount : machineStats.sampledCount}
                  <span className="ml-1 text-sm font-normal text-muted-foreground">
                    {machineStats.activeCount > 0 ? "台在用" : "台已实采"}
                  </span>
                </div>
                <div className="text-xs text-muted-foreground">
                  {machineStats.total > 0
                    ? `台账总计 ${machineStats.total} 台 · 实时已采 ${machineStats.sampledCount} 台 · 集群 ${clusters.length} 个`
                    : `未登记台账 · 实时已采 ${machineStats.sampledCount} 台 · 集群 ${clusters.length} 个`}
                </div>
              </CardContent>
            </Card>
          </div>

          {/* 3. Network Security & Perimeter Defense Live Telemetry (Strictly category === "security") */}
          <Card>
            <CardContent className="space-y-4 py-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Inline gap={2}>
                  <ActivityIcon />
                  <h2 className="text-sm font-semibold text-foreground">网络安全防线与专项设备实况</h2>
                  <Badge variant="outline">
                    {securityCards.length > 0 ? `${securityCards.length} 项安全设备/基线` : securitySkillsError ? "读取失败" : "待接入"}
                  </Badge>
                </Inline>
              </div>

              {securitySkillsError ? (
                <StatusBanner tone="error" compact>
                  无法读取安全类能力包目录：{securitySkillsError}（为避免误展示非安全任务，此处不会回退显示其他类别巡检结果）
                </StatusBanner>
              ) : securityCards.length === 0 ? (
                <p className="py-3 text-xs text-muted-foreground">
                  尚未接入分类为「安全」的巡检能力，或尚无已完成的巡检样本；可在「插件中心」或「自动化 → 计划任务」启用安全类巡检任务。
                </p>
              ) : (
                <div className="divide-y divide-border">
                  {securityCards.map((card) => (
                    <div key={card.id} className="space-y-2 py-3 first:pt-0 last:pb-0">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <Inline gap={2}>
                          <Badge variant={card.status === "critical" ? "danger" : card.status === "warning" ? "warning" : "success"}>
                            {card.status === "critical" ? "异常" : card.status === "warning" ? "告警" : "正常"}
                          </Badge>
                          <span className="text-sm font-medium text-foreground">{card.title}</span>
                          <Badge variant="outline" className="font-mono">{card.targetLabel}</Badge>
                          <span className="text-xs text-muted-foreground">
                            {card.scheduleName} · {fmtClock(card.finishedAtMs)}
                          </span>
                        </Inline>
                        <div className="flex items-center gap-2">
                          <span className="text-xs text-muted-foreground">{card.summary}</span>
                          {onOpenInspection && card.runId && (
                            <Button variant="ghost" size="sm" onClick={() => onOpenInspection(card.runId)}>
                              查看巡检产物 →
                            </Button>
                          )}
                        </div>
                      </div>
                      {card.metrics.length > 0 && (
                        <div className="grid gap-3 pt-1 sm:grid-cols-3 lg:grid-cols-6">
                          {card.metrics.map((m) => (
                            <div key={`${card.id}:${m.label}`} className="space-y-0.5">
                              <div className="text-xs text-muted-foreground">{m.label}</div>
                              <div className="font-mono text-base font-semibold text-foreground">
                                {m.value}
                                {m.unit && <span className="ml-1 text-xs font-normal text-muted-foreground">{m.unit}</span>}
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}
            </CardContent>
          </Card>

          {/* 4. Actionable Risk Queue + Abnormal Websites Table */}
          <div className="grid gap-4 lg:grid-cols-12">
            {/* Left: Today's Actionable Risk Queue */}
            <Card className="lg:col-span-5">
              <CardContent className="space-y-3 py-4">
                <div className="flex items-center justify-between gap-2">
                  <Inline gap={2}>
                    <h2 className="text-sm font-semibold text-foreground">今日待处置故障与隐患</h2>
                    <Badge variant={p0Count > 0 ? "danger" : riskQueue.length > 0 ? "warning" : "success"}>
                      {riskQueue.length} 项
                    </Badge>
                  </Inline>
                  {primaryOnline && onOpenTarget && (
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => onOpenTarget(primaryOnline.cluster, primaryOnline.instance, "ask")}
                    >
                      <SparkIcon /> AI 排障
                    </Button>
                  )}
                </div>

                {riskQueue.length === 0 ? (
                  <p className="py-6 text-center text-sm text-muted-foreground">
                    当前无 P0/P1 故障或高水位隐患，各项核心业务与定时巡检均处于正常状态。
                  </p>
                ) : (
                  <div className="divide-y divide-border">
                    {riskQueue.slice(0, 8).map((item) => (
                      <div key={item.id} className="space-y-1 py-2.5 first:pt-0 last:pb-0">
                        <div className="flex items-start justify-between gap-2">
                          <Inline gap={1} className="flex-wrap">
                            <Badge variant={priorityVariant(item.priority)}>{item.priority}</Badge>
                            <Badge variant="outline">{item.source}</Badge>
                            <span className="text-sm font-medium text-foreground">{item.title}</span>
                          </Inline>
                          {item.runId && onOpenInspection && (
                            <Button variant="ghost" size="sm" onClick={() => onOpenInspection(item.runId)}>
                              明细
                            </Button>
                          )}
                        </div>
                        <p className="text-xs text-muted-foreground">{item.evidence}</p>
                      </div>
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>

            {/* Right: Abnormal & Expiring Websites Table */}
            <Card className="lg:col-span-7">
              <CardContent className="space-y-3 py-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Inline gap={2}>
                    <h2 className="text-sm font-semibold text-foreground">待关注网站与证书告警</h2>
                    {(() => {
                      const badge = formatWebsitePanelBadge(websiteStats)
                      return <Badge variant={badge.variant}>{badge.label}</Badge>
                    })()}
                  </Inline>
                  <Inline gap={2}>
                    {websiteStats.abnormalSites.length > 0 && (
                      <SegmentedControl
                        ariaLabel="按严重度筛选异常网站"
                        value={websiteSeverityFilter}
                        onChange={(v) => setWebsiteSeverityFilter(v)}
                        options={[
                          { value: "all" as const, label: `全部 (${websiteStats.abnormalSites.length})` },
                          { value: "critical" as const, label: `严重 (${websiteStats.critCount})` },
                          { value: "warning" as const, label: `告警 (${websiteStats.warnCount})` },
                        ]}
                      />
                    )}
                    {onOpenArea && (
                      <Button variant="ghost" size="sm" onClick={() => onOpenArea("systems")}>
                        全部 {websiteStats.totalSites} 站 →
                      </Button>
                    )}
                  </Inline>
                </div>

                {(() => {
                  const visibleSites = websiteStats.abnormalSites.filter((s) =>
                    websiteSeverityFilter === "all" ? true : s.status === websiteSeverityFilter,
                  )
                  if (websiteStats.abnormalSites.length === 0) {
                    return (
                      <p className="py-6 text-center text-sm text-muted-foreground">
                        {websiteStats.probedCount > 0
                          ? `已探活 ${websiteStats.probedCount} 个在用网站全部返回正常，未发现证书过期或超时站点。`
                          : "尚未执行网站探活巡检，请前往「资产台账 → 业务系统」登记网站入口并绑定受管 Agent，或在「自动化 → 计划任务」启用网站可用性巡检。"}
                      </p>
                    )
                  }
                  if (visibleSites.length === 0) {
                    return (
                      <p className="py-6 text-center text-sm text-muted-foreground">
                        当前级别下无异常站点。
                      </p>
                    )
                  }
                  return (
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>级别</TableHead>
                          <TableHead>站点名称 / URL</TableHead>
                          <TableHead>暴露面</TableHead>
                          <TableHead>异常原因</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {visibleSites.slice(0, 8).map((site) => (
                          <TableRow key={site.url}>
                            <TableCell className="whitespace-nowrap">
                              <Badge variant={site.status === "critical" ? "danger" : "warning"}>
                                {site.status === "critical" ? "严重" : "告警"}
                              </Badge>
                            </TableCell>
                            <TableCell>
                              <div className="text-xs font-medium text-foreground">{site.name}</div>
                              <div className="font-mono text-xs text-muted-foreground">{site.url}</div>
                              {site.internalUrl && site.internalUrl !== site.url && (
                                <div className="font-mono text-2xs text-foreground">内网：{site.internalUrl}</div>
                              )}
                            </TableCell>
                            <TableCell>
                              <Badge variant={site.isPublic ? "primary" : "outline"}>
                                {site.isPublic ? "外网可见" : "仅内网"}
                              </Badge>
                            </TableCell>
                            <TableCell className={site.status === "critical" ? "text-xs text-destructive" : "text-xs text-warning"}>
                              {humanizeError(site.error)}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  )
                })()}
              </CardContent>
            </Card>
          </div>

          {/* 5. High-Watermark Real Machines Top List + Scheduled Inspection Health */}
          <div className="grid gap-4 lg:grid-cols-12">
            {/* Left: Real Machine High-Watermark Ranking */}
            <Card className="lg:col-span-7">
              <CardContent className="space-y-3 py-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Inline gap={2}>
                    <h2 className="text-sm font-semibold text-foreground">主机资源高水位排行</h2>
                    <Badge variant="outline">已实采 {machineSnapshots.length} 台机器</Badge>
                  </Inline>
                  <Inline gap={1}>
                    <Button size="sm" variant={rankDim === "disk" ? "primary" : "ghost"} onClick={() => setRankDim("disk")}>
                      磁盘 Top
                    </Button>
                    <Button size="sm" variant={rankDim === "memory" ? "primary" : "ghost"} onClick={() => setRankDim("memory")}>
                      内存 Top
                    </Button>
                    <Button size="sm" variant={rankDim === "cpu" ? "primary" : "ghost"} onClick={() => setRankDim("cpu")}>
                      CPU Top
                    </Button>
                  </Inline>
                </div>

                {rankedMachines.length === 0 ? (
                  <p className="py-6 text-center text-sm text-muted-foreground">
                    暂无实采机器快照，请前往「资产台账 → 机器资产」登记主机并绑定凭据，或在「机器资源」点击「采集全部资源」。
                  </p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>机器名称</TableHead>
                        <TableHead>CPU</TableHead>
                        <TableHead>内存</TableHead>
                        <TableHead>磁盘</TableHead>
                        <TableHead>状态</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {rankedMachines.map((snap) => {
                        const cleanName = (snap.asset_name || snap.asset_id).replace(/\s*·\s*.*$/, "").trim()
                        return (
                          <TableRow key={`${snap.cluster}/${snap.instance}/${snap.asset_id}`}>
                            <TableCell>
                              <div className="text-xs font-medium text-foreground">{cleanName}</div>
                              <div className="font-mono text-xs text-muted-foreground">{snap.os_info || snap.asset_id}</div>
                            </TableCell>
                            <TableCell className="font-mono text-xs">
                              {snap.cpu_percent != null ? `${snap.cpu_percent.toFixed(1)}%` : "—"}
                            </TableCell>
                            <TableCell className="font-mono text-xs">
                              {snap.memory_percent != null ? `${snap.memory_percent.toFixed(1)}%` : "—"}
                            </TableCell>
                            <TableCell className="font-mono text-xs">
                              {snap.disk_percent != null ? `${snap.disk_percent.toFixed(1)}%` : "—"}
                            </TableCell>
                            <TableCell>
                              <Badge
                                variant={
                                  !snap.online || snap.status === "critical" || snap.status === "failed"
                                    ? "danger"
                                    : snap.status === "warning"
                                      ? "warning"
                                      : "success"
                                }
                              >
                                {!snap.online ? "离线" : snap.status === "warning" ? "告警" : snap.status === "critical" ? "严重" : "正常"}
                              </Badge>
                            </TableCell>
                          </TableRow>
                        )
                      })}
                    </TableBody>
                  </Table>
                )}
              </CardContent>
            </Card>

            {/* Right: Recent Scheduled Patrol Runs */}
            <Card className="lg:col-span-5">
              <CardContent className="space-y-3 py-4">
                <div className="flex items-center justify-between gap-2">
                  <h2 className="text-sm font-semibold text-foreground">定时值守巡检状态</h2>
                  {onOpenInspection && (
                    <Button variant="ghost" size="sm" onClick={() => onOpenInspection()}>
                      巡检记录 →
                    </Button>
                  )}
                </div>

                {scheduledStatusRows.length === 0 ? (
                  <p className="py-6 text-center text-sm text-muted-foreground">暂无巡检记录。</p>
                ) : (
                  <div className="divide-y divide-border">
                    {scheduledStatusRows.map((run) => (
                      <div key={run.id} className="flex items-center justify-between gap-2 py-2.5 first:pt-0 last:pb-0">
                        <div className="min-w-0">
                          <div className="truncate text-xs font-medium text-foreground">
                            {run.schedule_name || (run.skills ?? []).join("、")}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground">
                            通过 {run.passed_checks} · 告警 {run.warning_checks} · 异常 {run.failed_checks} · {fmtClock(run.finished_at_ms || run.started_at_ms)}
                          </div>
                        </div>
                        <Inline gap={1}>
                          <Badge
                            variant={
                              run.status === "critical" || run.status === "failed"
                                ? "danger"
                                : run.status === "warning"
                                  ? "warning"
                                  : "success"
                            }
                          >
                            {run.status === "critical" || run.status === "failed" ? "异常" : run.status === "warning" ? "告警" : "正常"}
                          </Badge>
                          {onOpenInspection && (
                            <Button variant="ghost" size="sm" onClick={() => onOpenInspection(run.id)}>
                              查看
                            </Button>
                          )}
                        </Inline>
                      </div>
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>
          </div>

          {/* 6. Report Export Drawer (on-demand) */}
          {reportOpen && (
            <Card>
              <CardContent className="space-y-4 py-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h2 className="text-sm font-semibold text-foreground">导出值守与安全巡检报告</h2>
                  <Button variant="ghost" size="sm" onClick={() => setReportOpen(false)}>
                    关闭
                  </Button>
                </div>

                <div className="grid gap-3 sm:grid-cols-2">
                  <label className="space-y-1 text-xs text-muted-foreground">
                    <span>报告标题</span>
                    <Input value={reportTitle} onChange={(e) => setReportTitle(e.target.value)} />
                  </label>
                </div>

                <div className="flex flex-wrap gap-3">
                  {REPORT_SECTIONS.map((sec) => (
                    <label key={sec.key} className="flex items-center gap-1.5 text-xs text-foreground">
                      <Checkbox
                        checked={reportSections.includes(sec.key)}
                        onChange={() => toggleSection(sec.key)}
                      />
                      <span>{sec.label}</span>
                    </label>
                  ))}
                </div>

                <Inline gap={2} className="flex-wrap">
                  <Button size="sm" variant="primary" onClick={() => exportReport("html")}>
                    导出 HTML 报告
                  </Button>
                  <Button size="sm" variant="secondary" onClick={() => exportReport("md")}>
                    导出 Markdown
                  </Button>
                  {latestDetail && (
                    <Button
                      size="sm"
                      variant="secondary"
                      onClick={() => downloadFile("doops-run.csv", buildRunReportCSV(latestDetail), "text/csv;charset=utf-8")}
                    >
                      导出巡检 CSV ({fmtDateTime(latestDetail.run.started_at_ms)})
                    </Button>
                  )}
                </Inline>
              </CardContent>
            </Card>
          )}
        </Stack>
      )}
    </Stack>
  )
}
