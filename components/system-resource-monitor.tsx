"use client"

import { useEffect, useMemo, useState } from "react"
import type { MonitorAssetFocus } from "@/lib/agent-monitor"
import { assetGet, fetchMachines, fetchSystems } from "@/lib/assets"
import {
  resolveAssetImpactRadius,
  type ImpactCatalogSource,
  type ImpactRadiusResult,
  type ImpactSystemSource,
} from "@/lib/impact-analysis"
import type { Session, Target } from "@/lib/client"
import type { TargetTab } from "@/lib/console-views"
import { runFleetHealthInspection } from "@/lib/fleet-inspection"
import {
  formatResourceSnapshotAttentionDetail,
  formatResourceSnapshotAttentionTooltip,
} from "@/lib/dashboard-summary"
import {
  formatThresholdMetricLabel,
  formatThresholdValue,
  humanizeMonitorIssue,
} from "@/lib/humanize-messages"
import {
  ASSET_KIND_LABELS,
  COLLECTOR_METHOD_LABELS,
  MONITOR_RANGES,
  describeMonitorStatus,
  fetchMonitorResourceHistory,
  formatBytesCompact,
  formatPercent,
  formatRateBytes,
  triggerMonitorRun,
  type MonitorHistoryData,
  type MonitorOverviewData,
  type MonitorRange,
  type MonitorResourceSnapshot,
} from "@/lib/monitor-engine"
import {
  buildUnifiedMachineRows,
  classifyMachineHealth,
  filterDisplayMachineTags,
  summarizeMachineResources,
  type RegisteredMachineSummary,
} from "@/lib/machine-resource-summary"
import {
  DEFAULT_MACHINE_PAGE_SIZE,
  paginateItems,
  visiblePageNumbers,
} from "@/lib/machine-pagination"
import { invalidateMonitorOverviewCache, useMonitorOverview } from "@/lib/use-monitor-overview"
import { fetchPlatformSkills, type PlatformSkillRecord } from "@/lib/skills-registry"
import { ActivityIcon, RefreshIcon, RocketIcon, ServerIcon } from "./icons"
import {
  Badge,
  Button,
  Card,
  CardContent,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  Grid,
  Inline,
  Input,
  SegmentedControl,
  Stack,
  StatusBanner,
  type DataTableRowAction,
} from "./ui"

function fmtTime(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return "—"
  return new Date(ms).toLocaleString("zh-CN", { hour12: false })
}

function fmtRelative(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return "尚无采集"
  const diff = Math.max(0, Date.now() - ms)
  if (diff < 10_000) return "刚刚"
  if (diff < 60_000) return `${Math.floor(diff / 1000)} 秒前`
  const min = Math.floor(diff / 60_000)
  if (min < 60) return `${min} 分钟前`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr} 小时前`
  return `${Math.floor(hr / 24)} 天前`
}

function fmtAxis(ms: number, range: MonitorRange): string {
  const d = new Date(ms)
  if (range === "1h" || range === "6h" || range === "24h") {
    return d.toLocaleTimeString("zh-CN", { hour12: false, hour: "2-digit", minute: "2-digit" })
  }
  return d.toLocaleDateString("zh-CN", { month: "2-digit", day: "2-digit" })
}

function UsageBar({ pct, sub, compact = false }: { pct?: number | null; sub?: string; compact?: boolean }) {
  if (pct == null || !Number.isFinite(pct)) {
    return <span className="font-mono text-xs text-muted-foreground">{sub || "—"}</span>
  }
  const clamped = Math.max(0, Math.min(100, pct))
  const tone = clamped >= 90 ? "bg-destructive" : clamped >= 80 ? "bg-warning" : "bg-primary"
  if (compact) {
    return (
      <div className="flex min-w-20 items-center gap-1.5" title={sub ? `${clamped.toFixed(1)}% · ${sub}` : `${clamped.toFixed(1)}%`}>
        <div className="h-1.5 w-10 shrink-0 overflow-hidden rounded-full bg-muted">
          <div className={`h-full rounded-full ${tone}`} style={{ width: `${Math.max(4, clamped)}%` }} />
        </div>
        <span className="font-mono text-xs tabular-nums text-foreground">{clamped.toFixed(1)}%</span>
      </div>
    )
  }
  return (
    <div className="min-w-20 space-y-1">
      <div className="flex items-center justify-between gap-1 font-mono text-xs tabular-nums">
        <span className="font-medium text-foreground">{clamped.toFixed(1)}%</span>
        {sub && <span className="max-w-16 truncate text-2xs text-muted-foreground" title={sub}>{sub}</span>}
      </div>
      <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
        <div className={`h-full rounded-full ${tone}`} style={{ width: `${Math.max(2, clamped)}%` }} />
      </div>
    </div>
  )
}

function FleetTrendChart({ data }: { data: MonitorOverviewData }) {
  const width = 720
  const height = 164
  const padTop = 12
  const padBottom = 24
  const plotH = height - padTop - padBottom
  const buckets = data.trends
  const n = Math.max(1, buckets.length)

  const buildPolyline = (pick: (b: MonitorOverviewData["trends"][number]) => number | null | undefined) => {
    const pts: string[] = []
    buckets.forEach((b, idx) => {
      const v = pick(b)
      if (v == null || !Number.isFinite(v)) return
      const x = n === 1 ? width / 2 : (idx / (n - 1)) * (width - 16) + 8
      const y = padTop + plotH - (Math.max(0, Math.min(100, v)) / 100) * plotH
      pts.push(`${x.toFixed(1)},${y.toFixed(1)}`)
    })
    return pts.join(" ")
  }

  const cpuLine = buildPolyline((b) => b.avg_cpu_percent)
  const memLine = buildPolyline((b) => b.avg_memory_percent)
  const diskLine = buildPolyline((b) => b.avg_disk_percent)
  const hasAny = Boolean(cpuLine || memLine || diskLine)

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
        <span>全系统主机与集群平均使用率趋势（0%–100%）</span>
        <span className="inline-flex flex-wrap items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-primary" /> CPU
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-success" /> 内存
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-warning" /> 磁盘
          </span>
        </span>
      </div>
      {!hasAny ? (
        <div className="flex h-40 items-center justify-center rounded-md bg-muted/25 text-xs text-muted-foreground">
          所选时间窗内暂无时序样本。点击上方「采集全部资源」或在「自动化 → 计划任务」中启用主机巡检后即可生成趋势曲线。
        </div>
      ) : (
        <svg viewBox={`0 0 ${width} ${height}`} className="h-44 w-full overflow-visible rounded-md bg-muted/25 p-2">
          {[0, 50, 100].map((mark) => {
            const y = padTop + plotH - (mark / 100) * plotH
            return (
              <g key={mark}>
                <line x1={8} y1={y} x2={width - 8} y2={y} stroke="var(--border)" strokeDasharray={mark === 0 ? undefined : "3 3"} strokeWidth="0.75" />
                <text x={8} y={y - 3} fill="var(--muted-foreground)" fontSize="10" fontFamily="var(--font-mono)">
                  {mark}%
                </text>
              </g>
            )
          })}
          {diskLine && <polyline points={diskLine} fill="none" stroke="var(--warning)" strokeWidth="1.75" />}
          {memLine && <polyline points={memLine} fill="none" stroke="var(--success)" strokeWidth="2" />}
          {cpuLine && <polyline points={cpuLine} fill="none" stroke="var(--primary)" strokeWidth="2" />}
          {buckets[0] && (
            <text x={8} y={height - 4} fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
              {fmtAxis(buckets[0].start_ms, data.range)}
            </text>
          )}
          {buckets[Math.floor(buckets.length / 2)] && buckets.length > 3 && (
            <text x={width / 2} y={height - 4} textAnchor="middle" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
              {fmtAxis(buckets[Math.floor(buckets.length / 2)].start_ms, data.range)}
            </text>
          )}
          {buckets[buckets.length - 1] && (
            <text x={width - 8} y={height - 4} textAnchor="end" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
              {fmtAxis(buckets[buckets.length - 1].end_ms, data.range)}
            </text>
          )}
        </svg>
      )}
    </div>
  )
}

function MiniSparkline({
  points,
  pick,
  unit,
  label,
  maxBound,
}: {
  points: MonitorResourceSnapshot[]
  pick: (p: MonitorResourceSnapshot) => number | null | undefined
  unit: string
  label: string
  maxBound?: number
}) {
  const vals = points
    .map((p) => ({ ts: p.collected_at_ms, v: pick(p) }))
    .filter((item): item is { ts: number; v: number } => item.v != null && Number.isFinite(item.v))
  const latest = vals[vals.length - 1]?.v
  const maxV = Math.max(maxBound ?? 1, ...vals.map((x) => x.v), 1)
  const poly = vals
    .map((item, i) => {
      const x = vals.length === 1 ? 150 : 6 + (i / (vals.length - 1)) * 288
      const y = 54 - (item.v / maxV) * 46
      return `${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(" ")

  return (
    <div className="rounded-md bg-muted/30 p-3">
      <div className="flex items-center justify-between gap-2 text-xs">
        <span className="font-medium text-foreground">{label}</span>
        <span className="font-mono text-muted-foreground">
          {latest != null ? `${latest.toFixed(1)} ${unit}` : "—"}
        </span>
      </div>
      {vals.length === 0 ? (
        <p className="mt-3 text-2xs text-muted-foreground">暂无该指标样本</p>
      ) : (
        <svg viewBox="0 0 300 60" className="mt-2 h-14 w-full text-primary">
          <line x1={6} y1={54} x2={294} y2={54} stroke="var(--border)" strokeWidth="1" />
          {vals.length > 1 && <polyline points={poly} fill="none" stroke="currentColor" strokeWidth="1.75" />}
          {vals.length === 1 && <circle cx={150} cy={54 - (vals[0].v / maxV) * 46} r="3" fill="currentColor" />}
        </svg>
      )}
    </div>
  )
}

function snapshotToAssetFocus(resource: MonitorResourceSnapshot): MonitorAssetFocus {
  const type =
    resource.asset_kind === "vm" || resource.asset_kind === "physical"
      ? "machine"
      : resource.asset_kind === "container"
        ? "container"
        : resource.asset_kind === "app"
          ? "app"
          : resource.asset_kind === "database"
            ? "database"
            : undefined
  return {
    type,
    assetId: resource.asset_kind === "container" || resource.asset_kind === "skill" ? undefined : resource.asset_id,
    origin: resource.collector_method === "agent_host" || resource.collector_method === "container_stats" || resource.collector_method === "app_probe"
      ? resource.collector_method
      : undefined,
  }
}

function AssetDetailDrawer({
  session,
  resource,
  range,
  onClose,
  onOpenTarget,
}: {
  session: Session
  resource: MonitorResourceSnapshot
  range: MonitorRange
  onClose: () => void
  onOpenTarget?: (cluster: string, instance: string, tab: TargetTab, focus?: MonitorAssetFocus) => void
}) {
  const [history, setHistory] = useState<MonitorHistoryData | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  const [impact, setImpact] = useState<ImpactRadiusResult | null>(null)

  useEffect(() => {
    const ctrl = new AbortController()
    void Promise.allSettled([
      fetchSystems(ctrl.signal),
      assetGet<{ records?: ImpactCatalogSource[] }>("catalog", undefined, ctrl.signal),
    ]).then(([sysRes, catRes]) => {
      if (ctrl.signal.aborted) return
      const systems = sysRes.status === "fulfilled" ? sysRes.value : []
      const catalog = catRes.status === "fulfilled" && Array.isArray(catRes.value?.records) ? catRes.value.records : []
      setImpact(
        resolveAssetImpactRadius({
          cluster: resource.cluster,
          instance: resource.instance,
          assetId: resource.asset_id,
          hostname: resource.asset_name,
          systems,
          catalog,
        }),
      )
    })
    return () => ctrl.abort()
  }, [resource.cluster, resource.instance, resource.asset_id, resource.asset_name])

  useEffect(() => {
    const ctrl = new AbortController()
    setLoading(true)
    setError("")
    fetchMonitorResourceHistory(
      session,
      {
        cluster: resource.cluster,
        instance: resource.instance,
        assetKind: resource.asset_kind,
        assetId: resource.asset_id,
        range,
      },
      ctrl.signal,
    )
      .then((res) => {
        if (!ctrl.signal.aborted) {
          setHistory(res)
          setLoading(false)
        }
      })
      .catch((err) => {
        if (!ctrl.signal.aborted) {
          setError((err as Error).message)
          setLoading(false)
        }
      })
    return () => ctrl.abort()
  }, [session, resource.cluster, resource.instance, resource.asset_kind, resource.asset_id, range])

  const details = (history?.latest?.details ?? resource.details ?? {}) as Record<string, unknown>
  const mounts = Array.isArray(details.mounts) ? (details.mounts as Record<string, unknown>[]) : []
  const disks = Array.isArray(details.disks) ? (details.disks as Record<string, unknown>[]) : []
  const networks = Array.isArray(details.networks) ? (details.networks as Record<string, unknown>[]) : []
  const gpus = Array.isArray(details.gpus) ? (details.gpus as Record<string, unknown>[]) : []
  const nodes = Array.isArray(details.nodes) ? (details.nodes as Record<string, unknown>[]) : []
  const abnormalPods = Array.isArray(details.abnormal_pods) ? (details.abnormal_pods as Record<string, unknown>[]) : []
  const containers = Array.isArray(details.containers) ? (details.containers as Record<string, unknown>[]) : []

  return (
    <div className="space-y-4 rounded-lg bg-muted/20 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <h4 className="text-sm font-semibold text-foreground">
              {resource.asset_name} <span className="font-mono text-xs text-muted-foreground">({resource.asset_id})</span>
            </h4>
            <Badge variant="outline">{ASSET_KIND_LABELS[resource.asset_kind] || resource.asset_kind}</Badge>
            <Badge variant="outline">{COLLECTOR_METHOD_LABELS[resource.collector_method] || resource.collector_method}</Badge>
            {resource.os_info && <span className="text-xs text-muted-foreground">{resource.os_info}</span>}
            {resource.kernel_info && <span className="font-mono text-2xs text-muted-foreground">{resource.kernel_info}</span>}
          </div>
          <p className="text-xs text-muted-foreground">
            所属 Agent：<span className="font-mono">{resource.cluster}/{resource.instance}</span> · 最近采集：{fmtTime(resource.collected_at_ms)}
            {resource.load_1m != null && ` · 1m 负载 ${resource.load_1m.toFixed(2)}`}
            {resource.uptime_seconds != null && ` · 运行时长 ${Math.floor(resource.uptime_seconds / 3600)}h`}
          </p>
        </div>
        <Inline gap={2}>
          {onOpenTarget && (
            <Button size="sm" onClick={() => onOpenTarget(resource.cluster, resource.instance, "monitor", snapshotToAssetFocus(resource))}>
              细粒度曲线与告警
            </Button>
          )}
          <Button size="sm" variant="ghost" onClick={onClose}>
            收起详情
          </Button>
        </Inline>
      </div>

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {impact && impact.totalCount > 0 && (
        <div className="space-y-1.5 rounded-md bg-muted/40 px-3 py-2 text-xs">
          <div className="flex flex-wrap items-center gap-2 font-medium text-foreground">
            <span>业务影响面</span>
            <Badge variant="outline">业务系统 {impact.systems.length}</Badge>
            <Badge variant="outline">网站 {impact.websites.length}</Badge>
            <Badge variant="outline">数据库 {impact.databases.length}</Badge>
          </div>
          <div className="flex flex-wrap gap-x-4 gap-y-1 text-2xs text-muted-foreground">
            {impact.systems.length > 0 && (
              <span>系统：{impact.systems.slice(0, 6).map((s) => s.name).join("、")}{impact.systems.length > 6 ? " 等" : ""}</span>
            )}
            {impact.databases.length > 0 && (
              <span>数据库：{impact.databases.slice(0, 4).map((d) => d.name).join("、")}{impact.databases.length > 4 ? " 等" : ""}</span>
            )}
            {impact.websites.length > 0 && (
              <span>关联站点：{impact.websites.slice(0, 4).map((w) => w.name).join("、")}{impact.websites.length > 4 ? " 等" : ""}</span>
            )}
          </div>
        </div>
      )}
      {resource.issues && resource.issues.length > 0 && (
        <div className="space-y-1.5 rounded-md bg-warning/10 px-3 py-2.5 text-xs">
          <div className="font-semibold text-foreground">当前巡检提醒（{resource.issues.length} 项）</div>
          <ul className="space-y-1.5">
            {resource.issues.map((issue, idx) => {
              const h = humanizeMonitorIssue(issue, { diskPercent: resource.disk_percent })
              const badgeVariant = issue.status === "critical" || issue.status === "error" ? "danger" : "warning"
              return (
                <li key={`${issue.id || issue.name}-${idx}`} className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant={badgeVariant}>{h.categoryLabel}</Badge>
                    <span className="font-medium text-foreground">{h.headline}</span>
                  </div>
                  {h.technicalDetail && h.technicalDetail !== h.headline && (
                    <div className="font-mono text-2xs text-muted-foreground">原始明细：{h.technicalDetail}</div>
                  )}
                </li>
              )
            })}
          </ul>
        </div>
      )}
      {loading ? (
        <p className="text-xs text-muted-foreground">正在加载历史时序与设备明细…</p>
      ) : (
        <>
          <Grid cols={1} smCols={2} lgCols={4} gap={3}>
            <MiniSparkline points={history?.points ?? []} pick={(p) => p.cpu_percent} unit="%" label="CPU 使用率" maxBound={100} />
            <MiniSparkline points={history?.points ?? []} pick={(p) => p.memory_percent} unit="%" label="内存使用率" maxBound={100} />
            <MiniSparkline points={history?.points ?? []} pick={(p) => p.disk_percent} unit="%" label="磁盘峰值占用" maxBound={100} />
            {resource.asset_kind === "app" || resource.asset_kind === "database" ? (
              <MiniSparkline points={history?.points ?? []} pick={(p) => p.response_time_ms} unit="ms" label="响应延迟" />
            ) : (
              <MiniSparkline points={history?.points ?? []} pick={(p) => (p.net_bytes_per_sec != null ? p.net_bytes_per_sec / 1024 : null)} unit="KiB/s" label="网络吞吐" />
            )}
          </Grid>

          {mounts.length > 0 && (
            <div className="space-y-1.5">
              <h5 className="text-xs font-semibold text-foreground">文件系统挂载点 ({mounts.length})</h5>
              <DataTable
                bordered={false}
                density="compact"
                data={mounts}
                getRowId={(m, idx) => String(m.mount ?? idx)}
                columns={[
                  {
                    id: "mount",
                    header: "挂载点",
                    meta: { cellClassName: "font-mono text-xs" },
                    cell: ({ row }) => String(row.original.mount ?? ""),
                  },
                  {
                    id: "usage",
                    header: "已用 / 总量",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      `${formatBytesCompact(Number(row.original.used_bytes))} / ${formatBytesCompact(Number(row.original.total_bytes))}`,
                  },
                  {
                    id: "avail",
                    header: "可用",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) => formatBytesCompact(Number(row.original.avail_bytes)),
                  },
                  {
                    id: "pct",
                    header: "使用率",
                    cell: ({ row }) => <UsageBar pct={Number(row.original.used_pct)} />,
                  },
                ]}
              />
            </div>
          )}

          {disks.length > 0 && (
            <div className="space-y-1.5">
              <h5 className="text-xs font-semibold text-foreground">物理磁盘 I/O ({disks.length})</h5>
              <DataTable
                bordered={false}
                density="compact"
                data={disks}
                getRowId={(d, idx) => String(d.device_id ?? idx)}
                columns={[
                  {
                    id: "device",
                    header: "块设备",
                    meta: { cellClassName: "font-mono text-xs" },
                    cell: ({ row }) => String(row.original.device_id ?? ""),
                  },
                  {
                    id: "iops",
                    header: "读 / 写 IOPS",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      `${row.original.read_iops != null ? Number(row.original.read_iops).toFixed(1) : "—"} / ${row.original.write_iops != null ? Number(row.original.write_iops).toFixed(1) : "—"} ops/s`,
                  },
                  {
                    id: "throughput",
                    header: "读 / 写吞吐",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      `${formatRateBytes(row.original.read_bytes_per_sec as number | null)} / ${formatRateBytes(row.original.write_bytes_per_sec as number | null)}`,
                  },
                  {
                    id: "latency",
                    header: "读 / 写延迟",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      `${row.original.read_latency_ms != null ? `${Number(row.original.read_latency_ms).toFixed(1)}ms` : "—"} / ${row.original.write_latency_ms != null ? `${Number(row.original.write_latency_ms).toFixed(1)}ms` : "—"}`,
                  },
                ]}
              />
            </div>
          )}

          {(networks.length > 0 || gpus.length > 0) && (
            <Grid cols={1} lgCols={2} gap={3}>
              {networks.length > 0 && (
                <div className="space-y-1.5">
                  <h5 className="text-xs font-semibold text-foreground">网卡实时吞吐 ({networks.length})</h5>
                  <div className="space-y-1 rounded-md bg-muted/30 p-3 text-xs">
                    {networks.map((n, idx) => (
                      <div key={String(n.device_id ?? idx)} className="flex items-center justify-between font-mono">
                        <span>{String(n.device_id ?? "")}</span>
                        <span>{formatRateBytes(Number(n.bytes_per_sec))}</span>
                      </div>
                    ))}
                  </div>
                </div>
              )}
              {gpus.length > 0 && (
                <div className="space-y-1.5">
                  <h5 className="text-xs font-semibold text-foreground">NVIDIA GPU ({gpus.length})</h5>
                  <div className="space-y-1.5 rounded-md bg-muted/30 p-3 text-xs">
                    {gpus.map((g, idx) => (
                      <div key={String(g.uuid ?? idx)} className="flex items-center justify-between gap-2 font-mono">
                        <span className="truncate">{String(g.name || g.uuid)}</span>
                        <span>
                          {Number(g.util_percent).toFixed(0)}%
                          {g.mem_used_mib != null && g.mem_total_mib != null && ` · ${g.mem_used_mib}/${g.mem_total_mib} MiB`}
                          {g.temp_c != null && ` · ${g.temp_c}°C`}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </Grid>
          )}

          {nodes.length > 0 && (
            <div className="space-y-1.5">
              <h5 className="text-xs font-semibold text-foreground">Kubernetes 节点 ({nodes.length})</h5>
              <div className="flex flex-wrap gap-2">
                {nodes.map((n, idx) => (
                  <Badge key={String(n.name ?? idx)} variant={n.ready ? "success" : "danger"}>
                    {String(n.name)} · {n.ready ? "Ready" : "NotReady"}
                    {Array.isArray(n.pressures) && n.pressures.length > 0 ? ` (${n.pressures.join(",")})` : ""}
                  </Badge>
                ))}
              </div>
            </div>
          )}

          {abnormalPods.length > 0 && (
            <div className="space-y-1.5">
              <h5 className="text-xs font-semibold text-destructive">异常 Pod 清单 ({abnormalPods.length})</h5>
              <DataTable
                bordered={false}
                density="compact"
                data={abnormalPods}
                getRowId={(p, idx) => `${p.namespace}/${p.name}/${idx}`}
                columns={[
                  {
                    id: "pod",
                    header: "命名空间 / Pod",
                    meta: { cellClassName: "font-mono text-xs" },
                    cell: ({ row }) => `${String(row.original.namespace)}/${String(row.original.name)}`,
                  },
                  {
                    id: "reason",
                    header: "状态原因",
                    cell: ({ row }) => (
                      <Badge variant="danger">{String(row.original.reason || row.original.phase)}</Badge>
                    ),
                  },
                  {
                    id: "restarts",
                    header: "重启次数",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) => String(row.original.restarts ?? 0),
                  },
                ]}
              />
            </div>
          )}

          {containers.length > 0 && (
            <div className="space-y-1.5">
              <h5 className="text-xs font-semibold text-foreground">运行中容器 ({containers.length})</h5>
              <DataTable
                bordered={false}
                density="compact"
                data={containers}
                getRowId={(c, idx) => String(c.name ?? idx)}
                columns={[
                  {
                    id: "name",
                    header: "容器名",
                    meta: { cellClassName: "font-mono text-xs" },
                    cell: ({ row }) => String(row.original.name ?? ""),
                  },
                  {
                    id: "cpu",
                    header: "CPU",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      row.original.cpu_cores != null ? `${Number(row.original.cpu_cores).toFixed(2)} cores` : "—",
                  },
                  {
                    id: "memory",
                    header: "内存 / 上限",
                    meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                    cell: ({ row }) =>
                      `${formatBytesCompact(row.original.memory_bytes as number | null)} / ${formatBytesCompact(row.original.memory_limit_bytes as number | null)}`,
                  },
                ]}
              />
            </div>
          )}
        </>
      )}
    </div>
  )
}

export function SystemResourceMonitor({
  session,
  targets,
  clusterFilter,
  onOpenTarget,
  onOpenRunDetail,
  onOpenMachineLedger,
}: {
  session: Session
  targets: Target[]
  clusterFilter?: string
  onOpenTarget?: (cluster: string, instance: string, tab: TargetTab, focus?: MonitorAssetFocus) => void
  onOpenRunDetail?: (runId: string) => void
  onOpenMachineLedger?: (machineId: string) => void
}) {
  const [range, setRange] = useState<MonitorRange>("1h")
  const [machineFilter, setMachineFilter] = useState<"active" | "all" | "attention" | "inactive" | "unsampled">("active")
  const [query, setQuery] = useState("")
  const [page, setPage] = useState(1)
  const [skills, setSkills] = useState<PlatformSkillRecord[]>([])
  const [registeredMachines, setRegisteredMachines] = useState<RegisteredMachineSummary[]>([])
  const [collecting, setCollecting] = useState(false)
  const [sshCollectingIds, setSshCollectingIds] = useState<string[]>([])
  const [notice, setNotice] = useState("")
  const [lastRunId, setLastRunId] = useState("")
  const [actionError, setActionError] = useState("")
  const [expandedKey, setExpandedKey] = useState<string | null>(null)
  const [showTrendPanel, setShowTrendPanel] = useState(false)

  const {
    data,
    loading,
    error: overviewError,
    refresh: reload,
  } = useMonitorOverview(session, {
    range,
    cluster: clusterFilter || undefined,
  })
  const error = actionError || overviewError

  const onlineTargets = useMemo(
    () =>
      targets.filter(
        (t) => t.status !== "offline" && (!clusterFilter || t.cluster === clusterFilter),
      ),
    [targets, clusterFilter],
  )

  const onlineTargetKeys = useMemo(
    () => new Set(onlineTargets.map((t) => `${t.cluster}/${t.instance}`)),
    [onlineTargets],
  )

  const hostInspectionSkillSlug = useMemo(() => {
    const enabled = skills.filter((sk) => sk.enabled && sk.category === "inspection")
    const hostSkill =
      enabled.find((sk) => /主机/.test(sk.name) && !/安全|挖矿|应用/.test(sk.name)) ??
      enabled.find((sk) => /主机|系统/.test(sk.name)) ??
      enabled[0]
    return hostSkill?.slug || ""
  }, [skills])

  useEffect(() => {
    const ctrl = new AbortController()
    fetchPlatformSkills(session, {}, ctrl.signal)
      .then((res) => {
        if (!ctrl.signal.aborted) setSkills(res.skills || [])
      })
      .catch(() => {})
    fetchMachines(ctrl.signal)
      .then((machines) => {
        if (!ctrl.signal.aborted) setRegisteredMachines(machines)
      })
      .catch((err) => {
        if (!ctrl.signal.aborted) {
          setRegisteredMachines([])
          setActionError(`读取机器台账失败：${(err as Error).message}`)
        }
      })
    return () => ctrl.abort()
  }, [session])

  async function collectAllNow() {
    if (collecting || onlineTargets.length === 0) return
    setCollecting(true)
    setNotice("")
    setLastRunId("")
    setActionError("")
    try {
      const { run, skills: fleetSkills, fetchedSkills } = await runFleetHealthInspection(session, onlineTargets, {
        cachedSkills: skills,
        clusterFilter,
      })
      invalidateMonitorOverviewCache(session)
      if (skills.length === 0 && fetchedSkills.length > 0) {
        setSkills(fetchedSkills)
      }
      setLastRunId(run.id)
      setNotice(
        `全量巡检采集完成（#${run.id}，能力包：${fleetSkills.join("、")}）：${run.summary || `写入 ${run.metrics_written} 条指标`}`,
      )
      reload()
    } catch (err) {
      setActionError((err as Error).message)
    } finally {
      setCollecting(false)
    }
  }

  async function collectSSHMachinesNow(machineIds: string[]) {
    if (!machineIds.length || sshCollectingIds.length > 0) return
    if (!hostInspectionSkillSlug) {
      setActionError("未找到可用的主机巡检能力包，请先在「插件中心 → 技能包 (Skills)」启用主机巡检 Skill。")
      return
    }
    setSshCollectingIds(machineIds)
    setNotice("")
    setLastRunId("")
    setActionError("")
    try {
      const { run } = await triggerMonitorRun(session, {
        scope_mode: "ssh_machines",
        machine_ids: machineIds,
        skills: [hostInspectionSkillSlug],
      })
      invalidateMonitorOverviewCache(session)
      setLastRunId(run.id)
      setNotice(
        `受管 SSH 机器采样完成（#${run.id}，覆盖 ${machineIds.length} 台）：${run.summary || `写入 ${run.metrics_written} 条指标`}`,
      )
      reload()
    } catch (err) {
      setActionError((err as Error).message)
    } finally {
      setSshCollectingIds([])
    }
  }

  const breakdown = useMemo(
    () => summarizeMachineResources(data?.resources ?? [], registeredMachines, clusterFilter),
    [data, registeredMachines, clusterFilter],
  )

  const unifiedRows = useMemo(
    () => buildUnifiedMachineRows(breakdown.machineSnapshots, breakdown.registeredMachines),
    [breakdown.machineSnapshots, breakdown.registeredMachines],
  )

  const sshReadyUnsampledIds = useMemo(
    () =>
      unifiedRows
        .filter(
          (row) =>
            !row.sampled &&
            row.machine &&
            row.hasRelay &&
            row.hasSshCredential &&
            onlineTargetKeys.has(`${row.cluster}/${row.instance}`),
        )
        .map((row) => row.assetId),
    [unifiedRows, onlineTargetKeys],
  )

  const sampledCount = useMemo(() => unifiedRows.filter((r) => r.sampled).length, [unifiedRows])
  const activeCount = useMemo(() => unifiedRows.filter((r) => r.lifecycle.bucket !== "inactive").length, [unifiedRows])
  const inactiveCount = useMemo(() => unifiedRows.filter((r) => r.lifecycle.bucket === "inactive").length, [unifiedRows])
  const attentionCount = useMemo(() => unifiedRows.filter((r) => r.attention).length, [unifiedRows])
  const unsampledCount = useMemo(() => unifiedRows.filter((r) => !r.sampled && r.lifecycle.bucket !== "inactive").length, [unifiedRows])

  const filteredRows = useMemo(() => {
    const q = query.trim().toLowerCase()
    return unifiedRows.filter((row) => {
      if (machineFilter === "active" && row.lifecycle.bucket === "inactive") return false
      if (machineFilter === "inactive" && row.lifecycle.bucket !== "inactive") return false
      if (machineFilter === "attention" && !row.attention) return false
      if (machineFilter === "unsampled" && (row.sampled || row.lifecycle.bucket === "inactive")) return false
      if (!q) return true
      return [
        row.assetId,
        row.name,
        row.address,
        row.cluster,
        row.instance,
        row.assetType.osLabel,
        row.assetType.kindLabel,
        row.lifecycle.label,
        row.connectivity.label,
        row.snapshot?.os_info,
        ...row.tags,
      ].some((field) => field?.toLowerCase().includes(q))
    })
  }, [unifiedRows, machineFilter, query])

  const pagedRows = useMemo(
    () => paginateItems(filteredRows, page, DEFAULT_MACHINE_PAGE_SIZE),
    [filteredRows, page],
  )

  const s = data?.summary
  const hasMachineMetrics = breakdown.machineSnapshots.length > 0
  const m = breakdown.metrics

  const topMachineCpu = useMemo(
    () =>
      [...breakdown.machineSnapshots]
        .filter((r) => r.cpu_percent != null || r.memory_percent != null)
        .sort((a, b) => (b.cpu_percent ?? -1) - (a.cpu_percent ?? -1))
        .slice(0, 4),
    [breakdown.machineSnapshots],
  )

  const filterOptions = useMemo(
    () => [
      { value: "active" as const, label: `在用 (${activeCount})` },
      { value: "attention" as const, label: `异常 / 告警 (${attentionCount})` },
      { value: "inactive" as const, label: `已停用 (${inactiveCount})` },
      { value: "unsampled" as const, label: `待采集 (${unsampledCount})` },
      { value: "all" as const, label: `全部 (${unifiedRows.length})` },
    ],
    [unifiedRows.length, activeCount, inactiveCount, attentionCount, unsampledCount],
  )

  return (
    <Stack gap={4}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-0.5">
          <h2 className="text-base font-semibold text-foreground">全网机器资源监控</h2>
          <p className="text-xs text-muted-foreground">
            统一呈现全量纳管主机的在用状态、连通性、CPU/内存/磁盘水位与开放端口探活结果。
          </p>
        </div>
        <Inline gap={2} className="flex-wrap">
          <SegmentedControl ariaLabel="机器资源时间窗" value={range} options={MONITOR_RANGES} onChange={setRange} />
          {sshReadyUnsampledIds.length > 0 && (
            <Button
              size="sm"
              disabled={sshCollectingIds.length > 0}
              onClick={() => void collectSSHMachinesNow(sshReadyUnsampledIds)}
            >
              {sshCollectingIds.length > 0
                ? "SSH 采集中…"
                : `SSH 采集待采机器 (${sshReadyUnsampledIds.length})`}
            </Button>
          )}
          <Button
            size="sm"
            variant="primary"
            disabled={collecting || onlineTargets.length === 0}
            title={onlineTargets.length === 0 ? "当前范围内暂无在线 Agent，无法下发实时采集" : undefined}
            onClick={() => void collectAllNow()}
          >
            <RocketIcon width={14} height={14} />
            {collecting ? "下发采集中…" : "采集全部资源"}
          </Button>
          <Button size="sm" disabled={loading} onClick={reload}>
            <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} />
            刷新
          </Button>
        </Inline>
      </div>

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {notice && (
        <StatusBanner tone="info" className="flex flex-wrap items-center justify-between gap-2">
          <span>{notice}</span>
          {lastRunId && onOpenRunDetail && (
            <Button size="sm" variant="ghost" onClick={() => onOpenRunDetail(lastRunId)}>
              查看报告
            </Button>
          )}
        </StatusBanner>
      )}

      {data?.threshold_alerts && data.threshold_alerts.length > 0 && (
        <Card>
          <CardContent className="space-y-2.5 p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Badge variant="danger">超阈值告警 · {data.threshold_alerts.length}</Badge>
                <span className="text-xs text-muted-foreground">来自已配置阈值规则并持续超限的时序指标（可在「机器资源 → 单机监控」调整规则）</span>
              </div>
            </div>
            <div className="divide-y text-xs">
              {data.threshold_alerts.slice(0, 6).map((a) => (
                <div key={`${a.cluster}/${a.instance}/${a.type}/${a.asset_id}/${a.metric}/${a.device_id || ""}/${a.opened_ms}`} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <div className="min-w-0">
                    <strong className="text-foreground">
                      {a.asset_id} · {formatThresholdMetricLabel(a.metric)}{a.device_id ? `（${a.device_id}）` : ""}
                    </strong>
                    <span className="ml-2 font-mono text-2xs text-muted-foreground">
                      {a.cluster}/{a.instance} · 超过阈值 {formatThresholdValue(a.metric, a.threshold)}（持续 {a.duration_seconds} 秒）· 触发于 {fmtTime(a.opened_ms)}
                    </span>
                  </div>
                  {onOpenTarget && (
                    <Button
                      size="sm"
                      onClick={() =>
                        onOpenTarget(a.cluster, a.instance, "monitor", {
                          type: a.type,
                          assetId: a.asset_id,
                          namespace: a.namespace,
                          origin: a.origin,
                          metric: a.metric,
                        })
                      }
                    >
                      查看曲线与规则
                    </Button>
                  )}
                </div>
              ))}
            </div>
          </CardContent>
        </Card>
      )}

      {!data && loading ? (
        <p role="status" className="py-8 text-sm text-muted-foreground">正在汇总全系统资源快照…</p>
      ) : data && s ? (
        <>
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">托管机器总数</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {unifiedRows.length}
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  在用 {activeCount} · 已停用 {inactiveCount}（已采 {sampledCount}）
                </div>
                <div className="mt-0.5 text-2xs text-muted-foreground">
                  SSH {breakdown.sshCollectedCount} · TCP 探活 {breakdown.tcpCollectedCount} · 待采集 {unsampledCount}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">机器平均 CPU</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {(hasMachineMetrics ? m.avgCpuPercent : s.avg_cpu_percent).toFixed(1)}%
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  已用 {(hasMachineMetrics ? m.usedCpuCores : s.used_cpu_cores).toFixed(2)} / 总 {(hasMachineMetrics ? m.totalCpuCores : s.total_cpu_cores).toFixed(0)} 核
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">机器平均内存</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {(hasMachineMetrics ? m.avgMemoryPercent : s.avg_memory_percent).toFixed(1)}%
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  {formatBytesCompact(hasMachineMetrics ? m.usedMemoryBytes : s.used_memory_bytes)} / {formatBytesCompact(hasMachineMetrics ? m.totalMemoryBytes : s.total_memory_bytes)}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">
                  {typeof s.max_disk_percent === "number" && s.max_disk_percent > 0 ? "磁盘峰值 / 均值" : "机器磁盘均值"}
                </div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {typeof s.max_disk_percent === "number" && s.max_disk_percent > 0
                    ? `${s.max_disk_percent.toFixed(1)}%`
                    : `${(hasMachineMetrics ? m.avgDiskPercent : s.avg_disk_percent).toFixed(1)}%`}
                </div>
                <div className="mt-1 truncate text-2xs text-muted-foreground" title={s.peak_disk_asset || undefined}>
                  {typeof s.max_disk_percent === "number" && s.max_disk_percent > 0
                    ? `均值 ${(hasMachineMetrics ? m.avgDiskPercent : s.avg_disk_percent).toFixed(1)}%${s.peak_disk_asset ? ` · 峰值 ${s.peak_disk_asset}` : ""}`
                    : `${formatBytesCompact(hasMachineMetrics ? m.usedDiskBytes : s.used_disk_bytes)} / ${formatBytesCompact(hasMachineMetrics ? m.totalDiskBytes : s.total_disk_bytes)}`}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">在用机器健康状态</div>
                <div className="mt-1 flex items-center gap-1.5 font-mono text-lg font-semibold tabular-nums">
                  <span className="text-success">{hasMachineMetrics ? m.healthyCount : s.healthy_assets}</span>
                  <span className="text-muted-foreground">/</span>
                  <span className="text-warning">{hasMachineMetrics ? m.warningCount : s.warning_assets}</span>
                  <span className="text-muted-foreground">/</span>
                  <span className="text-destructive">{hasMachineMetrics ? m.criticalOrOfflineCount : s.critical_assets + s.offline_assets}</span>
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  正常 / 告警 / 异常·不通 · {fmtRelative(hasMachineMetrics && m.lastCollectedAtMs ? m.lastCollectedAtMs : s.last_collected_at_ms)}
                </div>
              </CardContent>
            </Card>
          </div>

          {/* Collapsible trend & Top-4 summary so the detail table stays visible above the fold at 1440×900 */}
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-card/60 px-3 py-2 text-xs">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <ActivityIcon width={14} height={14} className="shrink-0 text-muted-foreground" />
              <span className="font-medium text-foreground">高负载 Top 4：</span>
              {topMachineCpu.length === 0 ? (
                <span className="text-muted-foreground">暂无排行样本</span>
              ) : (
                topMachineCpu.slice(0, 4).map((r) => (
                  <Badge
                    key={`top-chip-${r.cluster}/${r.instance}/${r.asset_kind}/${r.asset_id}`}
                    variant={(r.cpu_percent ?? 0) >= 90 ? "danger" : (r.cpu_percent ?? 0) >= 80 ? "warning" : "outline"}
                    className="font-mono"
                    title={`${r.asset_name} · ${r.cluster}/${r.instance} · 内存 ${formatPercent(r.memory_percent)}`}
                  >
                    {r.asset_name} {formatPercent(r.cpu_percent)}
                  </Badge>
                ))
              )}
            </div>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-7 shrink-0 px-2 text-xs"
              aria-expanded={showTrendPanel}
              onClick={() => setShowTrendPanel((v) => !v)}
            >
              {showTrendPanel ? "收起趋势图 ▴" : "展开趋势图 ▾"}
            </Button>
          </div>

          {showTrendPanel && (
            <div className="grid gap-4 lg:grid-cols-5">
              <Card className="lg:col-span-3">
                <CardContent className="p-4">
                  <FleetTrendChart data={data} />
                </CardContent>
              </Card>
              <Card className="lg:col-span-2">
                <CardContent className="space-y-3 p-4">
                  <div className="flex items-center justify-between">
                    <h3 className="text-sm font-semibold text-foreground">高负载机器 Top 4</h3>
                    <ActivityIcon width={15} height={15} className="text-muted-foreground" />
                  </div>
                  {topMachineCpu.length === 0 ? (
                    <p className="text-xs text-muted-foreground">暂无已采样的机器排行数据</p>
                  ) : (
                    <div className="space-y-2.5 text-xs">
                      {topMachineCpu.map((r) => (
                        <div key={`top-${r.cluster}/${r.instance}/${r.asset_kind}/${r.asset_id}`} className="flex items-center justify-between gap-2">
                          <div className="min-w-0">
                            <div className="truncate font-medium text-foreground">{r.asset_name}</div>
                            <div className="truncate font-mono text-2xs text-muted-foreground">管理 Agent：{r.cluster}/{r.instance}</div>
                          </div>
                          <div className="flex shrink-0 items-center gap-2 font-mono text-2xs">
                            <Badge variant={(r.cpu_percent ?? 0) >= 90 ? "danger" : (r.cpu_percent ?? 0) >= 80 ? "warning" : "outline"}>
                              CPU {formatPercent(r.cpu_percent)}
                            </Badge>
                            <Badge variant={(r.memory_percent ?? 0) >= 90 ? "danger" : (r.memory_percent ?? 0) >= 80 ? "warning" : "outline"}>
                              内存 {formatPercent(r.memory_percent)}
                            </Badge>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                  {data.recent_runs.length > 0 && (
                    <div className="border-t pt-2.5">
                      <div className="mb-1.5 text-2xs font-medium text-muted-foreground">最近执行记录</div>
                      <div className="space-y-1 text-xs">
                        {data.recent_runs.slice(0, 3).map((r) => {
                          const st = describeMonitorStatus(r.status)
                          return (
                            <div key={r.id} className="flex items-center justify-between gap-2">
                              <button
                                type="button"
                                onClick={() => onOpenRunDetail?.(r.id)}
                                className="truncate text-left text-primary hover:underline"
                              >
                                {r.schedule_name || r.id} · {fmtRelative(r.started_at_ms)}
                              </button>
                              <Badge variant={st.variant}>{st.label}</Badge>
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  )}
                </CardContent>
              </Card>
            </div>
          )}

          <Card>
            <CardContent className="space-y-3 p-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <ServerIcon width={16} height={16} className="text-muted-foreground" />
                  <h3 className="text-sm font-semibold text-foreground">机器监控明细 ({filteredRows.length})</h3>
                  <SegmentedControl
                    ariaLabel="机器筛选范围"
                    value={machineFilter}
                    options={filterOptions}
                    onChange={(next) => {
                      setMachineFilter(next)
                      setPage(1)
                    }}
                  />
                </div>
                <Inline gap={2} className="flex-wrap">
                  <Input
                    scale="sm"
                    type="search"
                    className="w-60"
                    placeholder="搜索机器名、IP、管理 Agent、标签…"
                    value={query}
                    onChange={(e) => {
                      setQuery(e.target.value)
                      setPage(1)
                    }}
                  />
                </Inline>
              </div>

              {filteredRows.length === 0 ? (
                <p className="py-10 text-center text-sm text-muted-foreground">
                  当前筛选条件下暂无机器记录。可在「资产台账 → 机器资产」登记机器，或点击上方「采集全部资源」发起采集。
                </p>
              ) : (
                <DataTable
                  bordered={false}
                  density="compact"
                  stickyHeader
                  maxHeightClassName="max-h-[calc(100dvh-20rem)]"
                  columnToggle
                  headerClassName="bg-muted/40"
                  data={pagedRows.items}
                  getRowId={(row) => row.rowKey}
                  toolbarMeta={
                    <span>
                      当前筛选 <strong className="font-mono text-foreground">{filteredRows.length}</strong> 台机器
                    </span>
                  }
                  exportCsv={{
                    filename: "doops-machine-monitor.csv",
                    rows: filteredRows,
                    columns: [
                      { header: "名称", value: (r) => r.name },
                      { header: "IP", value: (r) => r.address },
                      { header: "状态", value: (r) => r.lifecycle.label },
                      { header: "标签", value: (r) => r.tags.join(";") },
                      { header: "采集方式", value: (r) => (r.snapshot ? (r.viaTCP ? "TCP" : r.viaSSH ? "SSH" : COLLECTOR_METHOD_LABELS[r.snapshot.collector_method] || "直采") : "待采集") },
                      { header: "连通性", value: (r) => r.connectivity.label },
                      { header: "CPU%", value: (r) => (r.snapshot?.cpu_percent != null ? r.snapshot.cpu_percent.toFixed(1) : "") },
                      { header: "内存%", value: (r) => (r.snapshot?.memory_percent != null ? r.snapshot.memory_percent.toFixed(1) : "") },
                      { header: "磁盘%", value: (r) => (r.snapshot?.disk_percent != null ? r.snapshot.disk_percent.toFixed(1) : "") },
                      { header: "目标", value: (r) => (r.cluster && r.instance ? `${r.cluster}/${r.instance}` : "") },
                    ],
                  }}
                  isRowExpanded={(row) => Boolean(row.snapshot && expandedKey === row.rowKey)}
                  renderSubRow={(row) =>
                    row.snapshot ? (
                      <div className="p-3">
                        <AssetDetailDrawer
                          session={session}
                          resource={row.snapshot}
                          range={range}
                          onClose={() => setExpandedKey(null)}
                          onOpenTarget={onOpenTarget}
                        />
                      </div>
                    ) : null
                  }
                  columns={[
                    {
                      id: "name",
                      accessorKey: "name",
                      header: ({ column }) => <DataTableColumnHeader column={column} title="机器" />,
                      meta: { label: "机器", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const item = row.original
                        return (
                          <div className="flex items-center gap-1.5">
                            <DataTableEllipsis maxWidth="sm" title={item.name} className="font-medium text-foreground">
                              {item.name}
                            </DataTableEllipsis>
                            {item.assetType.isCore && <Badge variant="warning">重点</Badge>}
                          </div>
                        )
                      },
                    },
                    {
                      id: "address",
                      accessorKey: "address",
                      header: "IP / 编号",
                      enableSorting: false,
                      meta: { label: "IP / 编号", cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
                      cell: ({ row }) => (
                        <span title={row.original.hasRelay ? `采集通道：${row.original.cluster}/${row.original.instance}` : undefined}>
                          {row.original.address || row.original.assetId}
                        </span>
                      ),
                    },
                    {
                      id: "lifecycle",
                      accessorFn: (item) => item.lifecycle.label,
                      header: "状态",
                      enableSorting: false,
                      meta: { label: "状态", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => <Badge variant={row.original.lifecycle.variant}>{row.original.lifecycle.label}</Badge>,
                    },
                    {
                      id: "tags",
                      header: "标签",
                      enableSorting: false,
                      meta: { label: "标签", defaultHidden: true, cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const tags = filterDisplayMachineTags(row.original.tags)
                        return tags.length > 0 ? (
                          <div className="flex items-center gap-1">
                            {tags.slice(0, 3).map((tg) => <Badge key={tg} variant="outline">{tg}</Badge>)}
                            {tags.length > 3 && <Badge variant="outline" title={tags.join(", ")}>+{tags.length - 3}</Badge>}
                          </div>
                        ) : "—"
                      },
                    },
                    {
                      id: "type",
                      header: "类型 / 采集方式",
                      enableSorting: false,
                      meta: { label: "类型 / 采集方式", defaultHidden: true, cellClassName: "whitespace-nowrap text-xs" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        const method = r
                          ? item.viaTCP
                            ? "TCP"
                            : item.viaSSH
                              ? "SSH"
                              : (COLLECTOR_METHOD_LABELS[r.collector_method] || "直采")
                          : item.unsampledReason
                        return `${item.assetType.osLabel} · ${item.assetType.kindLabel} / ${method}`
                      },
                    },
                    {
                      id: "cpu",
                      accessorFn: (item) => item.snapshot?.cpu_percent ?? -1,
                      header: ({ column }) => <DataTableColumnHeader column={column} title="CPU" />,
                      meta: { label: "CPU", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        if (!r) {
                          return (
                            <span className="font-mono text-xs text-muted-foreground">
                              {item.machine?.cpu_count ? `${item.machine.cpu_count} 核` : "—"}
                            </span>
                          )
                        }
                        return (
                          <UsageBar
                            compact
                            pct={r.cpu_percent}
                            sub={r.cpu_cores != null ? `${r.cpu_cores.toFixed(2)}c` : (item.machine?.cpu_count ? `${item.machine.cpu_count} 核` : undefined)}
                          />
                        )
                      },
                    },
                    {
                      id: "memory",
                      accessorFn: (item) => item.snapshot?.memory_percent ?? -1,
                      header: ({ column }) => <DataTableColumnHeader column={column} title="内存" />,
                      meta: { label: "内存", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        if (!r) {
                          return (
                            <span className="font-mono text-xs text-muted-foreground">
                              {item.machine?.memory_gib ? `${item.machine.memory_gib} GiB` : "—"}
                            </span>
                          )
                        }
                        return (
                          <UsageBar
                            compact
                            pct={r.memory_percent}
                            sub={r.memory_used_bytes != null ? formatBytesCompact(r.memory_used_bytes) : (item.machine?.memory_gib ? `${item.machine.memory_gib} GiB` : undefined)}
                          />
                        )
                      },
                    },
                    {
                      id: "disk",
                      accessorFn: (item) => item.snapshot?.disk_percent ?? -1,
                      header: ({ column }) => <DataTableColumnHeader column={column} title="磁盘" />,
                      meta: { label: "磁盘", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        if (!r) {
                          return (
                            <span className="font-mono text-xs text-muted-foreground">
                              {item.machine?.disk_gib ? `${item.machine.disk_gib} GiB` : "—"}
                            </span>
                          )
                        }
                        return (
                          <UsageBar
                            compact
                            pct={r.disk_percent}
                            sub={r.disk_used_bytes != null ? formatBytesCompact(r.disk_used_bytes) : (item.machine?.disk_gib ? `${item.machine.disk_gib} GiB` : undefined)}
                          />
                        )
                      },
                    },
                    {
                      id: "net",
                      header: "网络 / 负载",
                      enableSorting: false,
                      meta: { label: "网络 / 负载", defaultHidden: true, cellClassName: "whitespace-nowrap font-mono text-xs text-muted-foreground" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        if (!r) return "—"
                        if (item.viaTCP) {
                          return [
                            item.connectivity.openPorts.length > 0 ? `端口 ${item.connectivity.openPorts.slice(0, 4).join(",")}` : "",
                            r.response_time_ms != null && r.response_time_ms > 0 ? `${Math.round(r.response_time_ms)}ms` : "",
                          ].filter(Boolean).join(" · ") || "—"
                        }
                        return [
                          r.net_bytes_per_sec != null ? `网 ${formatRateBytes(r.net_bytes_per_sec)}` : "",
                          r.gpu_percent != null ? `GPU ${r.gpu_percent.toFixed(0)}%` : "",
                          r.load_1m != null ? `负载 ${r.load_1m.toFixed(2)}` : "",
                        ].filter(Boolean).join(" · ") || "—"
                      },
                    },
                    {
                      id: "agent",
                      accessorFn: (item) => (item.cluster && item.instance ? `${item.cluster}/${item.instance}` : ""),
                      header: "归属 Agent",
                      enableSorting: false,
                      meta: { label: "归属 Agent", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
                      cell: ({ row }) => (row.original.cluster && row.original.instance ? `${row.original.cluster}/${row.original.instance}` : "—"),
                    },
                    {
                      id: "collected_at",
                      accessorFn: (item) => item.snapshot?.collected_at_ms ?? 0,
                      header: "采集时间",
                      enableSorting: false,
                      meta: { label: "采集时间", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
                      cell: ({ row }) => (row.original.snapshot ? fmtRelative(row.original.snapshot.collected_at_ms) : "—"),
                    },
                    {
                      id: "health",
                      header: "连通与健康",
                      enableSorting: false,
                      meta: { label: "连通与健康", cellClassName: "whitespace-nowrap" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        const health = r ? classifyMachineHealth(r) : null
                        const st =
                          r && health
                            ? describeMonitorStatus(
                                !r.online
                                  ? "offline"
                                  : health.bucket === "critical"
                                    ? "critical"
                                    : health.bucket === "warning"
                                      ? "warning"
                                      : "pass",
                              )
                            : null
                        const isInactive = item.lifecycle.bucket === "inactive"
                        if (isInactive) {
                          return (
                            <div className="flex items-center gap-1" title={r ? `采集于 ${fmtRelative(r.collected_at_ms)}` : undefined}>
                              <Badge variant="outline">已停用</Badge>
                              {r && item.connectivity.bucket === "reachable" && (
                                <Badge variant="warning" title="台账标为已停用，但网络或 SSH 仍有响应">
                                  仍有响应
                                </Badge>
                              )}
                            </div>
                          )
                        }
                        if (r && st) {
                          const tip = item.viaTCP && item.connectivity.subLabel
                            ? item.connectivity.subLabel
                            : item.connectivity.bucket === "unreachable" && item.connectivity.subLabel
                              ? formatResourceSnapshotAttentionTooltip(r)
                              : r.online && health && (health.bucket === "warning" || health.bucket === "critical")
                                ? formatResourceSnapshotAttentionTooltip(r)
                                : `采集于 ${fmtRelative(r.collected_at_ms)}`
                          return (
                            <div className="flex items-center gap-1" title={tip}>
                              {item.viaTCP ? (
                                <Badge variant={item.connectivity.variant}>
                                  {item.connectivity.bucket === "reachable" ? "TCP 连通" : "网络不通"}
                                </Badge>
                              ) : item.connectivity.bucket === "unreachable" ? (
                                <Badge
                                  variant={
                                    item.connectivity.label === "认证失败" || item.connectivity.label === "采集异常"
                                      ? "warning"
                                      : "danger"
                                  }
                                >
                                  {item.connectivity.label === "认证失败"
                                    ? "SSH 认证失败"
                                    : item.connectivity.label === "采集异常"
                                      ? "SSH 采集异常"
                                      : "SSH 不通"}
                                </Badge>
                              ) : (
                                <Badge variant={st.variant}>{st.label}</Badge>
                              )}
                              {r.stale && <Badge variant="outline" title="最近一次采集距今超过周期上限">较旧</Badge>}
                            </div>
                          )
                        }
                        return <Badge variant="outline" title={item.unsampledReason}>待采集</Badge>
                      },
                    },
                    {
                      id: "actions",
                      header: "操作",
                      enableSorting: false,
                      meta: { align: "right", sticky: "right" },
                      cell: ({ row }) => {
                        const item = row.original
                        const r = item.snapshot
                        const isExpanded = Boolean(r && expandedKey === item.rowKey)
                        const isInactive = item.lifecycle.bucket === "inactive"
                        const canInlineSsh =
                          !r &&
                          !isInactive &&
                          Boolean(item.machine) &&
                          item.hasRelay &&
                          item.hasSshCredential &&
                          onlineTargetKeys.has(`${item.cluster}/${item.instance}`)
                        const rowSampling = sshCollectingIds.includes(item.assetId)
                        const primaryActions: DataTableRowAction[] = []
                        if (r) {
                          primaryActions.push({
                            key: "expand",
                            label: isExpanded ? "收起" : "曲线与明细",
                            onClick: () => setExpandedKey(isExpanded ? null : item.rowKey),
                          })
                        }
                        if (canInlineSsh) {
                          primaryActions.push({
                            key: "ssh-sample",
                            label: rowSampling ? "采集中…" : "SSH 采样",
                            variant: "primary",
                            disabled: sshCollectingIds.length > 0,
                            onClick: () => void collectSSHMachinesNow([item.assetId]),
                          })
                        }
                        if (item.machine && onOpenMachineLedger) {
                          primaryActions.push({
                            key: "ledger",
                            label: "台账",
                            variant: "ghost",
                            onClick: () => onOpenMachineLedger(item.assetId),
                          })
                        }
                        return <DataTableRowActions primary={primaryActions} />
                      },
                    },
                  ]}
                />
              )}
              {pagedRows.totalPages > 1 && (
                <nav aria-label="机器监控分页" className="flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs text-muted-foreground">
                  <span>
                    第 {pagedRows.startIndex}–{pagedRows.endIndex} 台，共 {pagedRows.totalItems} 台（第 {pagedRows.page}/{pagedRows.totalPages} 页）
                  </span>
                  <Inline gap={1}>
                    <Button size="sm" disabled={!pagedRows.hasPrev} onClick={() => setPage(pagedRows.page - 1)}>
                      上一页
                    </Button>
                    {visiblePageNumbers(pagedRows.page, pagedRows.totalPages).map((entry, idx) =>
                      entry === "ellipsis" ? (
                        <span key={`e-${idx}`} className="px-1.5">…</span>
                      ) : (
                        <Button
                          key={entry}
                          size="sm"
                          variant={entry === pagedRows.page ? "primary" : "default"}
                          onClick={() => setPage(entry)}
                        >
                          {entry}
                        </Button>
                      ),
                    )}
                    <Button size="sm" disabled={!pagedRows.hasNext} onClick={() => setPage(pagedRows.page + 1)}>
                      下一页
                    </Button>
                  </Inline>
                </nav>
              )}
            </CardContent>
          </Card>
        </>
      ) : null}
    </Stack>
  )
}
