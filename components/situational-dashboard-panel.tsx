"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import type { Session, Target } from "@/lib/client"
import { assetRequest } from "@/lib/assets"
import type { SituationSubTab, TargetTab } from "@/lib/console-views"
import {
  buildRunReportCSV,
  fetchMonitorRunDetail,
  formatRateBytes,
  type MonitorResourceSnapshot,
  type MonitorRunDetailData,
} from "@/lib/monitor-engine"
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
  Select,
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

interface BusinessDeploymentRow {
  cluster: string
  instance: string
  namespace: string
  application: string
  database: string
  verified_at?: string
}

interface BusinessSystemRow {
  asset_id: string
  name: string
  owner: string
  active: boolean
  deployments?: BusinessDeploymentRow[]
  websites?: BusinessWebsiteRow[]
}

interface ClusterRow {
  asset_id: string
  name: string
  environment?: string
  owner?: string
  sources?: { cluster: string; instance: string; online?: boolean }[]
  namespaces?: { name: string }[]
}

interface MachineRow {
  asset_id: string
  name: string
  kind: "physical" | "vm"
  address?: string
  cpu_count?: number | null
  memory_gib?: number | null
  disk_gib?: number | null
  cluster?: string
  instance?: string
  target_status?: string
  tags?: string[]
  ssh_credential?: {
    credential_id?: string
    credential_name?: string
    username?: string
    ssh_port?: number
  } | null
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

function priorityVariant(p: "P0" | "P1" | "P2" | "P3"): "danger" | "warning" | "primary" | "outline" {
  if (p === "P0") return "danger"
  if (p === "P1") return "warning"
  if (p === "P2") return "primary"
  return "outline"
}

function hasTag(m: MachineRow, tag: string): boolean {
  return (m.tags ?? []).some((t) => t.toLowerCase() === tag.toLowerCase())
}

function isKeyAsset(m: MachineRow): boolean {
  return hasTag(m, "重点资产") || hasTag(m, "tier=core")
}

function isInactiveMachine(m: MachineRow): boolean {
  return hasTag(m, "inactive")
}

function getTagValue(m: MachineRow, prefix: string): string {
  const hit = (m.tags ?? []).find((t) => t.toLowerCase().startsWith(prefix.toLowerCase()))
  return hit ? hit.slice(prefix.length) : ""
}

function osLabel(m: MachineRow): string {
  const v = getTagValue(m, "os=")
  if (v === "linux") return "Linux"
  if (v === "windows") return "Windows"
  if (v === "network-device") return "网络设备"
  if (v === "solaris") return "Solaris"
  return "未标注"
}

function normalizeUrl(raw?: string): string {
  return (raw || "").trim().toLowerCase().replace(/\/+$/, "")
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
  const [systems, setSystems] = useState<BusinessSystemRow[]>([])
  const [clusters, setClusters] = useState<ClusterRow[]>([])
  const [machines, setMachines] = useState<MachineRow[]>([])
  const [assetsLoading, setAssetsLoading] = useState(true)
  const [revision, setRevision] = useState(0)
  const [matrixMode, setMatrixMode] = useState<"groups" | "core">("groups")
  const [coreOnlyAbnormal, setCoreOnlyAbnormal] = useState(false)

  // Custom report drawer
  const [reportOpen, setReportOpen] = useState(false)
  const [reportTitle, setReportTitle] = useState("DoOps 业务态势与重点资产巡检报告")
  const [reportPeriod, setReportPeriod] = useState<"24h" | "7d" | "30d">("7d")
  const [reportSections, setReportSections] = useState<ReportSectionKey[]>([
    "topology_coverage",
    "system_gpu",
    "app_database",
    "inspection_vuln",
    "security_events",
    "ai_remediation",
  ])
  const [generatedMarkdown, setGeneratedMarkdown] = useState("")

  const {
    data: overview,
    loading: overviewLoading,
    error: overviewError,
    refresh: refreshOverview,
  } = useMonitorOverview(session, { range: reportPeriod === "30d" ? "7d" : reportPeriod, cluster: clusterFilter })

  const reload = useCallback(() => {
    refreshOverview()
    setRevision((v) => v + 1)
  }, [refreshOverview])

  useEffect(() => {
    const ctrl = new AbortController()
    setAssetsLoading(true)
    Promise.all([
      assetRequest<{ systems?: BusinessSystemRow[] }>("systems").catch(() => ({ systems: [] })),
      assetRequest<{ clusters?: ClusterRow[] }>("clusters").catch(() => ({ clusters: [] })),
      assetRequest<{ machines?: MachineRow[] }>("machines").catch(() => ({ machines: [] })),
    ])
      .then(([sysRes, cluRes, machRes]) => {
        if (ctrl.signal.aborted) return
        setSystems(Array.isArray(sysRes?.systems) ? sysRes.systems : [])
        setClusters(Array.isArray(cluRes?.clusters) ? cluRes.clusters : [])
        setMachines(Array.isArray(machRes?.machines) ? machRes.machines : [])
        setAssetsLoading(false)
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setAssetsLoading(false)
      })
    return () => ctrl.abort()
  }, [session, clusterFilter, revision])

  const resources = useMemo(() => overview?.resources ?? [], [overview])
  const recentRuns = overview?.recent_runs ?? []
  const latestRun = recentRuns[0] ?? null
  const latestRunId = latestRun?.id ?? ""
  const latestWebRunId = useMemo(
    () =>
      resources.find((r) => r.asset_kind === "app" && r.run_id)?.run_id ??
      recentRuns.find((r) => (r.skills ?? []).some((sk) => sk.includes("web")))?.id ??
      "",
    [resources, recentRuns],
  )

  useEffect(() => {
    if (!latestRunId) {
      setLatestDetail(null)
      return
    }
    const ctrl = new AbortController()
    fetchMonitorRunDetail(session, latestRunId, ctrl.signal)
      .then((det) => {
        if (!ctrl.signal.aborted) setLatestDetail(det)
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setLatestDetail(null)
      })
    return () => ctrl.abort()
  }, [session, latestRunId])

  useEffect(() => {
    if (!latestWebRunId) {
      setWebRunDetail(null)
      return
    }
    if (latestWebRunId === latestRunId && latestDetail) {
      setWebRunDetail(latestDetail)
      return
    }
    const ctrl = new AbortController()
    fetchMonitorRunDetail(session, latestWebRunId, ctrl.signal)
      .then((det) => {
        if (!ctrl.signal.aborted) setWebRunDetail(det)
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setWebRunDetail(null)
      })
    return () => ctrl.abort()
  }, [session, latestWebRunId, latestRunId, latestDetail])

  const loading = overviewLoading || assetsLoading
  const error = overviewError
  const s = overview?.summary

  // Real machine inventory statistics (full ledger, not just online Agents)
  const machineStats = useMemo(() => {
    const active = machines.filter((m) => !isInactiveMachine(m))
    const inactive = machines.filter((m) => isInactiveMachine(m))
    const core = active.filter((m) => isKeyAsset(m))
    const linux = active.filter((m) => getTagValue(m, "os=") === "linux")
    const windows = active.filter((m) => getTagValue(m, "os=") === "windows")
    const otherOS = active.length - linux.length - windows.length
    const unbound = active.filter((m) => !m.cluster || !m.instance)
    const withCred = active.filter((m) => Boolean(m.ssh_credential?.credential_id))
    const linuxNoCred = linux.filter((m) => !m.ssh_credential?.credential_id)
    return { active, inactive, core, linux, windows, otherOS, unbound, withCred, linuxNoCred }
  }, [machines])

  // Snapshot index by machine asset_id
  const snapshotByAsset = useMemo(() => {
    const map = new Map<string, MonitorResourceSnapshot>()
    for (const r of resources) {
      map.set(r.asset_id, r)
    }
    return map
  }, [resources])

  // Real website inventory & probed status from latest inspect-app-web run
  const websiteStats = useMemo(() => {
    const activeSystems = systems.filter((sys) => sys.active !== false)
    const sites: { systemId: string; systemName: string; owner: string; name: string; url: string; env: string }[] = []
    for (const sys of activeSystems) {
      for (const w of sys.websites ?? []) {
        const u = formatWebsiteRowUrl(w)
        if (!u) continue
        if (isClosedWebsiteEnv(w.environment)) continue
        sites.push({
          systemId: sys.asset_id,
          systemName: sys.name,
          owner: sys.owner || "",
          name: w.name || sys.name,
          url: u,
          env: w.environment || "internal",
        })
      }
    }

    const probedByUrl = new Map<
      string,
      { status: "pass" | "warning" | "critical"; code: number; latencyMs: number; error: string; certDays?: number | null }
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
        probedByUrl.set(normalizeUrl(rawUrl), {
          status: st,
          code: Number(ep.status_code || 0),
          latencyMs: Number(ep.latency_ms || 0),
          error: String(ep.error || ""),
          certDays: typeof ep.cert_days_left === "number" ? ep.cert_days_left : null,
        })
      }
    }

    let publicCount = 0
    let internalCount = 0
    let okCount = 0
    let warnCount = 0
    let critCount = 0
    let unprobedCount = 0
    const abnormalSites: {
      name: string
      url: string
      env: string
      status: "warning" | "critical"
      code: number
      latencyMs: number
      error: string
    }[] = []

    for (const site of sites) {
      if (isPublicWebsiteEnv(site.env)) publicCount++
      else internalCount++
      const p = probedByUrl.get(normalizeUrl(site.url))
      if (!p) {
        unprobedCount++
      } else if (p.status === "critical") {
        critCount++
        abnormalSites.push({ ...site, status: "critical", code: p.code, latencyMs: p.latencyMs, error: p.error })
      } else if (p.status === "warning") {
        warnCount++
        abnormalSites.push({ ...site, status: "warning", code: p.code, latencyMs: p.latencyMs, error: p.error })
      } else {
        okCount++
      }
    }
    abnormalSites.sort((a, b) => (a.status === b.status ? a.url.localeCompare(b.url) : a.status === "critical" ? -1 : 1))

    return {
      totalSystems: activeSystems.length,
      totalSites: sites.length,
      publicCount,
      internalCount,
      probedCount: okCount + warnCount + critCount,
      okCount,
      warnCount,
      critCount,
      unprobedCount,
      abnormalSites,
    }
  }, [systems, webRunDetail])

  // Business group matrix from real sys=* tags
  const groupMatrix = useMemo(() => {
    const map = new Map<
      string,
      { group: string; total: number; core: number; linux: number; windows: number; critical: number; warning: number }
    >()
    for (const m of machineStats.active) {
      const grp = getTagValue(m, "sys=") || "未分组"
      const cur = map.get(grp) ?? { group: grp, total: 0, core: 0, linux: 0, windows: 0, critical: 0, warning: 0 }
      cur.total++
      if (isKeyAsset(m)) cur.core++
      const os = getTagValue(m, "os=")
      if (os === "linux") cur.linux++
      else if (os === "windows") cur.windows++
      const snap = snapshotByAsset.get(m.asset_id)
      if (snap) {
        if (snap.status === "critical" || snap.status === "error" || snap.status === "offline") cur.critical++
        else if (snap.status === "warning") cur.warning++
      }
      map.set(grp, cur)
    }
    return [...map.values()].sort((a, b) => b.critical - a.critical || b.core - a.core || b.total - a.total)
  }, [machineStats.active, snapshotByAsset])

  // Key assets list with live snapshot status
  const coreAssetsRows = useMemo(() => {
    const rows = machineStats.core.map((m) => {
      const snap = snapshotByAsset.get(m.asset_id)
      const st: "critical" | "warning" | "ok" | "pending" = snap
        ? snap.status === "critical" || snap.status === "error" || snap.status === "offline"
          ? "critical"
          : snap.status === "warning"
            ? "warning"
            : "ok"
        : "pending"
      return { machine: m, snap, status: st }
    })
    const rank = { critical: 0, warning: 1, ok: 2, pending: 3 }
    rows.sort((a, b) => rank[a.status] - rank[b.status] || (a.machine.address || "").localeCompare(b.machine.address || ""))
    return rows
  }, [machineStats.core, snapshotByAsset])

  const coreAbnormalCount = useMemo(
    () => coreAssetsRows.filter((r) => r.status === "critical" || r.status === "warning").length,
    [coreAssetsRows],
  )
  const coreSampledCount = useMemo(() => coreAssetsRows.filter((r) => r.status !== "pending").length, [coreAssetsRows])

  // AI findings & unified health verdict (eliminates "严重异常" + "异常节点 0" contradiction)
  const ai = useMemo(() => analyzeInspectionWithAi(latestDetail, overview), [latestDetail, overview])
  const openThresholdAlerts = s?.open_threshold_alerts ?? 0
  const abnormalSnapshotCount = useMemo(
    () => resources.filter((r) => r.status === "critical" || r.status === "warning" || r.status === "error" || r.status === "offline").length,
    [resources],
  )
  const totalOpenIssues = Math.max(openThresholdAlerts, ai.findings.length) + websiteStats.critCount
  const p0Count = ai.findings.filter((f) => f.priority === "P0").length + websiteStats.critCount
  const p1Count = ai.findings.filter((f) => f.priority === "P1").length
  const p2Count = ai.findings.filter((f) => f.priority === "P2").length + websiteStats.warnCount

  const globalTone: "danger" | "warning" | "success" =
    p0Count > 0 || (s?.critical_assets ?? 0) > 0
      ? "danger"
      : p1Count > 0 || openThresholdAlerts > 0 || abnormalSnapshotCount > 0
        ? "warning"
        : "success"
  const globalVerdict = globalTone === "danger" ? "存在严重异常" : globalTone === "warning" ? "存在待关注告警" : "运行平稳"

  const totalNetBps = useMemo(() => resources.reduce((sum, r) => sum + (r.net_bytes_per_sec ?? 0), 0), [resources])
  const gpuRes = useMemo(() => resources.find((r) => r.gpu_percent != null), [resources])
  const onlineAgentCount = useMemo(() => targets.filter((t) => t.status !== "offline").length, [targets])

  const topLoadedHosts = useMemo(
    () =>
      [...resources]
        .filter((r) => r.cpu_percent != null || r.memory_percent != null || r.disk_percent != null)
        .sort(
          (a, b) =>
            Math.max(b.disk_percent ?? 0, b.memory_percent ?? 0, b.cpu_percent ?? 0) -
            Math.max(a.disk_percent ?? 0, a.memory_percent ?? 0, a.cpu_percent ?? 0),
        )
        .slice(0, 5),
    [resources],
  )

  const toggleReportSection = (key: ReportSectionKey) => {
    setReportSections((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]))
  }

  const handleGenerateReport = () => {
    const md = buildCustomReportMarkdown(
      {
        title: reportTitle.trim() || "DoOps 业务态势与重点资产巡检报告",
        period: reportPeriod,
        sections: reportSections,
      },
      overview,
      latestDetail,
      ai,
    )
    setGeneratedMarkdown(md)
  }

  const visibleCoreRows = coreOnlyAbnormal
    ? coreAssetsRows.filter((r) => r.status === "critical" || r.status === "warning")
    : coreAssetsRows.slice(0, 12)

  return (
    <section className="space-y-4">
      <PageHeader
        title="业务态势"
        description="基于真实机器台账、重点资产、网站探活与巡检结果呈现全局健康与待处置风险。"
        actions={
          <Inline gap={2} className="flex-wrap">
            {subTab === "dashboard" && (
              <>
                <Button size="sm" onClick={() => setReportOpen((v) => !v)}>
                  {reportOpen ? "收起安全报表" : "导出安全报表"}
                </Button>
                <Button size="sm" disabled={loading} onClick={reload}>
                  <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} />
                  刷新
                </Button>
              </>
            )}
          </Inline>
        }
      />

      <PageTabs
        ariaLabel="业务态势视图"
        value={subTab}
        onChange={(next) => setSubTab(next as SituationSubTab)}
        items={[
          { id: "dashboard", label: "全局态势总览" },
          { id: "topology", label: "业务→集群→机器拓扑" },
        ]}
      />

      {error && <StatusBanner tone="error">{error}</StatusBanner>}

      {subTab === "topology" ? (
        <AssetTopologyPanel clusterId={clusterFilter} />
      ) : (
        <Stack gap={4}>
          {/* Multi-Dimensional Custom Report Drawer */}
          {reportOpen && (
            <Card>
              <CardContent className="space-y-3 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <h2 className="text-sm font-semibold text-foreground">多维度态势与安全自定义报表</h2>
                    <p className="text-xs text-muted-foreground">按需勾选维度，基于当前真实采集与巡检记录一键导出。</p>
                  </div>
                  <Inline gap={2} className="flex-wrap">
                    <Button size="sm" variant="primary" onClick={handleGenerateReport} disabled={reportSections.length === 0}>
                      <SparkIcon width={14} height={14} /> 生成报表
                    </Button>
                    {generatedMarkdown && (
                      <>
                        <Button
                          size="sm"
                          onClick={() =>
                            downloadFile(
                              "doops-situational-report.html",
                              buildCustomReportHtml(reportTitle, generatedMarkdown),
                              "text/html;charset=utf-8",
                            )
                          }
                        >
                          导出 HTML
                        </Button>
                        <Button
                          size="sm"
                          onClick={() => downloadFile("doops-situational-report.md", generatedMarkdown, "text/markdown;charset=utf-8")}
                        >
                          导出 Markdown
                        </Button>
                        {latestDetail && (
                          <Button
                            size="sm"
                            onClick={() => downloadFile(`inspection-${latestDetail.run.id}.csv`, buildRunReportCSV(latestDetail), "text/csv;charset=utf-8")}
                          >
                            导出 CSV
                          </Button>
                        )}
                      </>
                    )}
                  </Inline>
                </div>

                <div className="grid gap-3 md:grid-cols-3">
                  <label className="space-y-1 text-xs md:col-span-2">
                    <span className="text-muted-foreground">报表标题</span>
                    <Input scale="sm" value={reportTitle} onChange={(e) => setReportTitle(e.target.value)} />
                  </label>
                  <label className="space-y-1 text-xs">
                    <span className="text-muted-foreground">统计周期</span>
                    <Select scale="sm" value={reportPeriod} onChange={(e) => setReportPeriod(e.target.value as "24h" | "7d" | "30d")}>
                      <option value="24h">近 24 小时日报</option>
                      <option value="7d">近 7 天周报</option>
                      <option value="30d">近 30 天月度总览</option>
                    </Select>
                  </label>
                </div>

                <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                  {REPORT_SECTIONS.map((sec) => (
                    <label key={sec.key} className="flex cursor-pointer items-center gap-2 rounded-md bg-muted/25 px-2.5 py-2 text-xs hover:bg-muted/40">
                      <Checkbox checked={reportSections.includes(sec.key)} onChange={() => toggleReportSection(sec.key)} />
                      <span>{sec.label}</span>
                    </label>
                  ))}
                </div>

                {generatedMarkdown && (
                  <pre className="max-h-72 overflow-auto whitespace-pre-wrap rounded-md bg-muted/35 p-3 font-mono text-xs leading-relaxed text-foreground">
                    {generatedMarkdown}
                  </pre>
                )}
              </CardContent>
            </Card>
          )}

          {/* Zone 1: Unified Executive Verdict Bar + 4 Truthful KPI Cards */}
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-card px-4 py-2.5">
            <div className="flex flex-wrap items-center gap-2.5">
              <Badge variant={globalTone}>{globalVerdict}</Badge>
              <div className="font-mono text-sm font-semibold text-foreground tabular-nums">
                {latestRun ? (
                  <>
                    健康评分{" "}
                    <span className={ai.score >= 85 ? "text-success" : ai.score >= 70 ? "text-warning" : "text-destructive"}>
                      {ai.score}
                    </span>
                    <span className="text-xs font-normal text-muted-foreground"> / 100</span>
                  </>
                ) : (
                  <span className="text-muted-foreground">待首轮巡检</span>
                )}
              </div>
              <span className="font-mono text-xs text-muted-foreground tabular-nums">
                · 未闭环问题 {totalOpenIssues}（P0:{p0Count} / P1:{p1Count} / P2:{p2Count}）· 在线 Agent {onlineAgentCount}
              </span>
            </div>
            <div className="flex flex-wrap items-center gap-2 font-mono text-xs text-muted-foreground">
              {totalNetBps > 0 && <span>流量 {formatRateBytes(totalNetBps)}</span>}
              {gpuRes?.gpu_percent != null && <span className="text-primary">· GPU {gpuRes.gpu_percent.toFixed(0)}%</span>}
              <span>· 同步 {fmtClock(s?.last_collected_at_ms)}</span>
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <Card className="transition-colors hover:border-primary/40">
              <CardContent className="p-3.5">
                <button type="button" onClick={() => onOpenArea?.("machines")} className="w-full text-left">
                  <div className="flex items-center justify-between text-xs text-muted-foreground">
                    <span>重点资产</span>
                    <Badge variant={coreAbnormalCount > 0 ? "danger" : "success"}>
                      {coreAbnormalCount > 0 ? `异常 ${coreAbnormalCount}` : "平稳"}
                    </Badge>
                  </div>
                  <div className="mt-1.5 font-mono text-2xl font-semibold text-foreground tabular-nums">
                    {machineStats.core.length} <span className="text-xs font-normal text-muted-foreground">台</span>
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    已实采 {coreSampledCount} · 占在用机器{" "}
                    {machineStats.active.length > 0 ? Math.round((machineStats.core.length / machineStats.active.length) * 100) : 0}%
                  </div>
                </button>
              </CardContent>
            </Card>

            <Card className="transition-colors hover:border-primary/40">
              <CardContent className="p-3.5">
                <button type="button" onClick={() => onOpenArea?.("systems")} className="w-full text-left">
                  <div className="flex items-center justify-between text-xs text-muted-foreground">
                    <span>网站服务</span>
                    <Badge variant={websiteStats.critCount > 0 ? "danger" : websiteStats.warnCount > 0 ? "warning" : "outline"}>
                      {websiteStats.probedCount > 0
                        ? websiteStats.critCount > 0
                          ? `故障 ${websiteStats.critCount}`
                          : `正常 ${websiteStats.okCount}`
                        : "待探活"}
                    </Badge>
                  </div>
                  <div className="mt-1.5 font-mono text-2xl font-semibold text-foreground tabular-nums">
                    {websiteStats.totalSites} <span className="text-xs font-normal text-muted-foreground">站</span>
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    公网 {websiteStats.publicCount} · 内网 {websiteStats.internalCount} · 业务系统 {websiteStats.totalSystems}
                  </div>
                </button>
              </CardContent>
            </Card>

            <Card className="transition-colors hover:border-primary/40">
              <CardContent className="p-3.5">
                <button type="button" onClick={() => onOpenArea?.("machines")} className="w-full text-left">
                  <div className="flex items-center justify-between text-xs text-muted-foreground">
                    <span>全量机器台账</span>
                    <Badge variant="outline">集群 {clusters.length}</Badge>
                  </div>
                  <div className="mt-1.5 font-mono text-2xl font-semibold text-foreground tabular-nums">
                    {machines.length} <span className="text-xs font-normal text-muted-foreground">台</span>
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    在用 {machineStats.active.length}（Linux {machineStats.linux.length} / Win {machineStats.windows.length}）· 停用{" "}
                    {machineStats.inactive.length}
                  </div>
                </button>
              </CardContent>
            </Card>

            <Card className="transition-colors hover:border-primary/40">
              <CardContent className="p-3.5">
                <button type="button" onClick={() => onOpenInspection?.(latestRun?.id)} className="w-full text-left">
                  <div className="flex items-center justify-between text-xs text-muted-foreground">
                    <span>未闭环风险</span>
                    <Badge variant={p0Count > 0 ? "danger" : p1Count > 0 ? "warning" : "success"}>
                      {p0Count > 0 ? `P0 ${p0Count}` : p1Count > 0 ? `P1 ${p1Count}` : "无高危"}
                    </Badge>
                  </div>
                  <div className="mt-1.5 font-mono text-2xl font-semibold text-foreground tabular-nums">
                    {totalOpenIssues} <span className="text-xs font-normal text-muted-foreground">项</span>
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    {latestRun ? `最近巡检 ${fmtClock(latestRun.started_at_ms)} · 阈值告警 ${openThresholdAlerts}` : "尚未执行巡检"}
                  </div>
                </button>
              </CardContent>
            </Card>
          </div>

          {/* Zone 2: Actionable Risk Queue (Left 7) | Key Assets & Business Group Matrix (Right 5) */}
          <div className="grid gap-4 lg:grid-cols-12">
            <Card className="lg:col-span-7">
              <CardContent className="flex h-full flex-col justify-between gap-3 p-4">
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2.5">
                    <div className="flex items-center gap-2">
                      <ActivityIcon width={15} height={15} className="text-primary" />
                      <h2 className="text-sm font-semibold text-foreground">当前最需处置的风险清单</h2>
                      {ai.findings.length > 0 && <Badge variant={globalTone}>{ai.findings.length} 项</Badge>}
                    </div>
                    <Inline gap={2}>
                      {onOpenResourceMonitor && (
                        <Button size="sm" variant="ghost" onClick={() => onOpenResourceMonitor()}>
                          前往机器资源
                        </Button>
                      )}
                      {onOpenTarget && targets[0] && (
                        <Button size="sm" variant="ghost" onClick={() => onOpenTarget(targets[0].cluster, targets[0].instance, "ask")}>
                          AI 助手诊断
                        </Button>
                      )}
                    </Inline>
                  </div>

                  {ai.findings.length > 0 ? (
                    <div className="max-h-96 divide-y divide-border/60 overflow-y-auto pr-1">
                      {ai.findings.map((f, idx) => (
                        <div key={`${f.priority}-${idx}`} className="space-y-1.5 py-2.5 text-xs first:pt-0 last:pb-0">
                          <div className="flex flex-wrap items-center justify-between gap-1.5">
                            <Inline gap={2}>
                              <Badge variant={priorityVariant(f.priority)}>
                                {f.priority} · {f.riskLevel}
                              </Badge>
                              <span className="font-semibold text-foreground">{f.title}</span>
                            </Inline>
                            <span className="text-xs text-muted-foreground">{f.businessImpact}</span>
                          </div>
                          <div className="text-xs leading-relaxed text-muted-foreground">根因：{f.rootCause}</div>
                          <div className="rounded bg-muted/40 px-2.5 py-1.5 font-mono text-xs text-foreground">
                            处置：{f.remediation}
                          </div>
                        </div>
                      ))}
                    </div>
                  ) : topLoadedHosts.length > 0 ? (
                    <div className="space-y-2">
                      <div className="text-xs text-muted-foreground">
                        当前无未闭环 P0/P1 异常，以下为实时资源水位 Top 5 主机：
                      </div>
                      <Table>
                        <TableHeader>
                          <TableRow>
                            <TableHead>主机</TableHead>
                            <TableHead className="text-right">CPU</TableHead>
                            <TableHead className="text-right">内存</TableHead>
                            <TableHead className="text-right">磁盘</TableHead>
                            <TableHead className="text-right">状态</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {topLoadedHosts.map((r) => (
                            <TableRow key={`${r.cluster}-${r.instance}-${r.asset_id}`}>
                              <TableCell className="font-medium text-foreground">{r.asset_name || r.asset_id}</TableCell>
                              <TableCell className="text-right font-mono tabular-nums">
                                {r.cpu_percent != null ? `${r.cpu_percent.toFixed(1)}%` : "—"}
                              </TableCell>
                              <TableCell className="text-right font-mono tabular-nums">
                                {r.memory_percent != null ? `${r.memory_percent.toFixed(1)}%` : "—"}
                              </TableCell>
                              <TableCell className="text-right font-mono tabular-nums">
                                {r.disk_percent != null ? `${r.disk_percent.toFixed(1)}%` : "—"}
                              </TableCell>
                              <TableCell className="text-right">
                                <Badge variant={r.status === "critical" ? "danger" : r.status === "warning" ? "warning" : "success"}>
                                  {r.status}
                                </Badge>
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </div>
                  ) : (
                    <p className="py-8 text-center text-xs text-muted-foreground">
                      尚无巡检异常记录，请前往「自动化」发起主机或网站巡检。
                    </p>
                  )}
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-2.5 text-xs">
                  <span className="truncate text-muted-foreground">
                    {latestRun ? (
                      <>
                        最近巡检 <span className="font-mono text-foreground">#{latestRun.id}</span> · {fmtDateTime(latestRun.started_at_ms)}
                      </>
                    ) : (
                      "巡检记录由「自动化」统一归档"
                    )}
                  </span>
                  {onOpenInspection && (
                    <Button size="sm" variant="primary" onClick={() => onOpenInspection(latestRun?.id)}>
                      查看巡检明细 →
                    </Button>
                  )}
                </div>
              </CardContent>
            </Card>

            <Card className="lg:col-span-5">
              <CardContent className="space-y-3 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2.5">
                  <h2 className="text-sm font-semibold text-foreground">重点资产与业务分组</h2>
                  <Inline gap={1}>
                    <Button
                      size="sm"
                      variant={matrixMode === "groups" ? "primary" : "ghost"}
                      onClick={() => setMatrixMode("groups")}
                    >
                      按业务分组 ({groupMatrix.length})
                    </Button>
                    <Button
                      size="sm"
                      variant={matrixMode === "core" ? "primary" : "ghost"}
                      onClick={() => setMatrixMode("core")}
                    >
                      重点资产 ({machineStats.core.length})
                    </Button>
                  </Inline>
                </div>

                {matrixMode === "groups" ? (
                  groupMatrix.length > 0 ? (
                    <div className="max-h-96 divide-y divide-border/60 overflow-y-auto pr-1">
                      {groupMatrix.map((g) => (
                        <div key={g.group} className="flex items-center justify-between gap-2 py-2 text-xs">
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <span className="truncate font-mono font-medium text-foreground">{g.group}</span>
                              {g.core > 0 && <Badge variant="primary">重点 {g.core}</Badge>}
                            </div>
                            <div className="mt-0.5 text-xs text-muted-foreground">
                              共 {g.total} 台（Linux {g.linux} · Win {g.windows}）
                            </div>
                          </div>
                          <Inline gap={1}>
                            {g.critical > 0 && <Badge variant="danger">严重 {g.critical}</Badge>}
                            {g.warning > 0 && <Badge variant="warning">告警 {g.warning}</Badge>}
                            {g.critical === 0 && g.warning === 0 && <Badge variant="success">正常</Badge>}
                          </Inline>
                        </div>
                      ))}
                    </div>
                  ) : (
                    <p className="py-8 text-center text-xs text-muted-foreground">暂无已登记机器分组。</p>
                  )
                ) : (
                  <div className="space-y-2">
                    <div className="flex items-center justify-between text-xs text-muted-foreground">
                      <span>展示前 12 台（按严重度优先排序）</span>
                      <label className="flex cursor-pointer items-center gap-1.5">
                        <Checkbox checked={coreOnlyAbnormal} onChange={() => setCoreOnlyAbnormal((v) => !v)} />
                        <span>仅看异常</span>
                      </label>
                    </div>
                    {visibleCoreRows.length > 0 ? (
                      <div className="max-h-80 divide-y divide-border/60 overflow-y-auto pr-1">
                        {visibleCoreRows.map(({ machine, snap, status }) => (
                          <div key={machine.asset_id} className="flex items-center justify-between gap-2 py-2 text-xs">
                            <div className="min-w-0">
                              <div className="truncate font-medium text-foreground">{machine.name}</div>
                              <div className="truncate font-mono text-xs text-muted-foreground">
                                {machine.address || "无地址"} · {osLabel(machine)}
                                {snap?.disk_percent != null ? ` · 盘 ${snap.disk_percent.toFixed(0)}%` : ""}
                              </div>
                            </div>
                            <Badge
                              variant={
                                status === "critical"
                                  ? "danger"
                                  : status === "warning"
                                    ? "warning"
                                    : status === "ok"
                                      ? "success"
                                      : "outline"
                              }
                            >
                              {status === "critical" ? "严重" : status === "warning" ? "告警" : status === "ok" ? "健康" : "待采"}
                            </Badge>
                          </div>
                        ))}
                      </div>
                    ) : (
                      <p className="py-6 text-center text-xs text-muted-foreground">
                        {coreOnlyAbnormal ? "当前无异常重点资产。" : "尚未标记重点资产（标签 重点资产 或 tier=core）。"}
                      </p>
                    )}
                  </div>
                )}
              </CardContent>
            </Card>
          </div>

          {/* Zone 3: Website Health & Exposure (Left 6) | Asset & Inspection Coverage Gaps (Right 6) */}
          <div className="grid gap-4 lg:grid-cols-12">
            <Card className="lg:col-span-6">
              <CardContent className="space-y-3 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2.5">
                  <div className="flex items-center gap-2">
                    <h2 className="text-sm font-semibold text-foreground">网站可用性与暴露面</h2>
                    <Badge variant="outline">
                      已探活 {websiteStats.probedCount}/{websiteStats.totalSites}
                    </Badge>
                  </div>
                  {onOpenArea && (
                    <Button size="sm" variant="ghost" onClick={() => onOpenArea("systems")}>
                      全部网站 →
                    </Button>
                  )}
                </div>

                <div className="grid grid-cols-3 gap-2 text-center text-xs">
                  <div className="rounded-md bg-muted/25 p-2">
                    <div className="text-muted-foreground">外网可见</div>
                    <div className="mt-0.5 font-mono text-base font-semibold text-foreground tabular-nums">
                      {websiteStats.publicCount}
                    </div>
                  </div>
                  <div className="rounded-md bg-muted/25 p-2">
                    <div className="text-muted-foreground">仅内网</div>
                    <div className="mt-0.5 font-mono text-base font-semibold text-foreground tabular-nums">
                      {websiteStats.internalCount}
                    </div>
                  </div>
                  <div className="rounded-md bg-muted/25 p-2">
                    <div className="text-muted-foreground">待探活</div>
                    <div className="mt-0.5 font-mono text-base font-semibold text-foreground tabular-nums">
                      {websiteStats.unprobedCount}
                    </div>
                  </div>
                </div>

                {websiteStats.abnormalSites.length > 0 ? (
                  <div className="max-h-56 divide-y divide-border/60 overflow-y-auto pr-1">
                    {websiteStats.abnormalSites.slice(0, 10).map((site) => (
                      <div key={site.url} className="flex items-center justify-between gap-2 py-2 text-xs">
                        <div className="min-w-0">
                          <div className="truncate font-medium text-foreground">{site.name}</div>
                          <div className="truncate font-mono text-xs text-muted-foreground">{site.url}</div>
                        </div>
                        <Badge variant={site.status === "critical" ? "danger" : "warning"}>
                          {site.code > 0 ? `HTTP ${site.code}` : "连接失败"}
                        </Badge>
                      </div>
                    ))}
                  </div>
                ) : (
                  <p className="py-4 text-center text-xs text-muted-foreground">
                    {websiteStats.probedCount > 0
                      ? `已探活的 ${websiteStats.probedCount} 个网站均返回正常状态。`
                      : "尚未执行网站拨测巡检，请前往「自动化」触发全量网站探活。"}
                  </p>
                )}
              </CardContent>
            </Card>

            <Card className="lg:col-span-6">
              <CardContent className="space-y-3 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2.5">
                  <h2 className="text-sm font-semibold text-foreground">资产纳管与巡检覆盖缺口</h2>
                  {onOpenArea && (
                    <Button size="sm" variant="ghost" onClick={() => onOpenArea("machines")}>
                      机器台账 →
                    </Button>
                  )}
                </div>

                <div className="divide-y divide-border/60 text-xs">
                  <div className="flex items-center justify-between gap-2 py-2.5 first:pt-0">
                    <div>
                      <div className="font-medium text-foreground">在用 Windows / 非 Linux</div>
                      <div className="text-xs text-muted-foreground">走中转 Agent IP/TCP 端口探测</div>
                    </div>
                    <Badge variant="primary">{machineStats.windows.length + machineStats.otherOS} 台</Badge>
                  </div>

                  <div className="flex items-center justify-between gap-2 py-2.5">
                    <div>
                      <div className="font-medium text-foreground">在用 Linux 缺受管凭据</div>
                      <div className="text-xs text-muted-foreground">补录凭据后可自动 SSH 巡检</div>
                    </div>
                    <Badge variant={machineStats.linuxNoCred.length > 0 ? "warning" : "success"}>
                      {machineStats.linuxNoCred.length} 台
                    </Badge>
                  </div>

                  <div className="flex items-center justify-between gap-2 py-2.5">
                    <div>
                      <div className="font-medium text-foreground">未绑定中转 Agent</div>
                      <div className="text-xs text-muted-foreground">绑定执行节点后可纳入调度</div>
                    </div>
                    <Badge variant={machineStats.unbound.length > 0 ? "warning" : "success"}>
                      {machineStats.unbound.length} 台
                    </Badge>
                  </div>

                  <div className="flex items-center justify-between gap-2 py-2.5 last:pb-0">
                    <div>
                      <div className="font-medium text-foreground">停用 / 归档资产</div>
                      <div className="text-xs text-muted-foreground">标记 inactive，不干扰生产告警</div>
                    </div>
                    <Badge variant="outline">{machineStats.inactive.length} 台</Badge>
                  </div>
                </div>
              </CardContent>
            </Card>
          </div>
        </Stack>
      )}
    </section>
  )
}
