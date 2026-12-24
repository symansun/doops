"use client"

import { useMemo, useState } from "react"
import { formatRelativeTime } from "@/lib/core/format"
import { Gauge, Search } from "lucide-react"
import type { Target } from "@/lib/core/client"
import type { ConsoleNavEntry, TargetTab } from "@/lib/console/console-views"
import {
  formatTagChipLabel,
  isTargetKubernetes,
  resolveNodeLoadTone,
  summarizeNodeIssueBadge,
  type AssetDashboardSummary,
  type ClusterFilterMode,
  type DashboardClusterGroup,
  type DashboardNodeRow,
  type MachineTagSummary,
  type TargetTelemetry,
} from "@/lib/console/dashboard-summary"
import { emptyTargetsCopy } from "@/lib/console/console-views"
import { targetModeLabel } from "@/lib/core/gateway"
import type { MonitorOverviewData } from "@/lib/monitor/monitor-engine"
import {
  ActivityIcon,
  ChevronRightIcon,
  HelpIcon,
  LayersIcon,
  PlugIcon,
  RocketIcon,
  ServerIcon,
  SparkIcon,
  TerminalIcon,
} from "../shared/icons"
import {
  Badge,
  Button,
  Card,
  CardContent,
  Input,
  SegmentedControl,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../ui"

export const NODE_VIEW_STORAGE_KEY = "doops.console.homeNodeView.v1"
const DEFAULT_VISIBLE_NODE_ROWS = 8
const DEFAULT_VISIBLE_CLUSTERS = 8
const DEFAULT_VISIBLE_NODES_PER_CLUSTER = 3

export type NodeWorkbenchView = "table" | "groups"

export function readPreferredNodeView(): NodeWorkbenchView {
  try {
    if (typeof window === "undefined") return "table"
    return window.localStorage.getItem(NODE_VIEW_STORAGE_KEY) === "groups" ? "groups" : "table"
  } catch {
    return "table"
  }
}

const fmtRelative = (iso: string) =>
  formatRelativeTime(iso, { fallback: "" })

export function ResourceWaterlineKpiCard({
  loading,
  summary,
  hasSample,
  isStale,
  sampledNodes,
  isK8sSinglePodOnly,
  k8sNodeDiskSamples,
  hostCoverageSamples,
  onlineCount,
  onOpenMonitor,
}: {
  loading: boolean
  summary: MonitorOverviewData["summary"] | null
  hasSample: boolean
  isStale: boolean
  sampledNodes: number
  isK8sSinglePodOnly: boolean
  k8sNodeDiskSamples: number
  hostCoverageSamples: number
  onlineCount: number
  onOpenMonitor?: () => void
}) {
  const resolvePeak = (maxVal: number | undefined, avgVal: number): number => {
    if (typeof maxVal === "number" && Number.isFinite(maxVal) && (maxVal > 0 || avgVal <= 0)) {
      return maxVal
    }
    return avgVal
  }
  const rows = hasSample && summary
    ? [
        {
          label: "CPU",
          value: resolvePeak(summary.max_cpu_percent, summary.avg_cpu_percent),
          avg: summary.avg_cpu_percent,
          peakAsset: summary.peak_cpu_asset,
        },
        {
          label: "内存",
          value: resolvePeak(summary.max_memory_percent, summary.avg_memory_percent),
          avg: summary.avg_memory_percent,
          peakAsset: summary.peak_memory_asset,
        },
        {
          label: "磁盘",
          value: resolvePeak(summary.max_disk_percent, summary.avg_disk_percent),
          avg: summary.avg_disk_percent,
          peakAsset: summary.peak_disk_asset,
        },
      ]
    : []

  const coverageText = (() => {
    if (!hasSample || !summary) return "监控"
    if (isStale) {
      return `最近采样 ${sampledNodes}/${Math.max(summary.total_assets, onlineCount)}（超 15 分钟）`
    }
    if (isK8sSinglePodOnly) {
      return "单 Pod 宿主视角"
    }
    if (k8sNodeDiskSamples > 0 && hostCoverageSamples > 0) {
      return `${hostCoverageSamples} 主机 · ${k8sNodeDiskSamples} 节点`
    }
    if (k8sNodeDiskSamples > 0) {
      return `已采 ${k8sNodeDiskSamples} 节点`
    }
    return `覆盖 ${summary.covered_assets}/${summary.total_assets}`
  })()

  const coverageTitle = (() => {
    if (hasSample && isStale) {
      return "数据来自最近一次巡检，距今已超过 15 分钟；可点击右上角「检查全部 Agent」更新"
    }
    if (hasSample && isK8sSinglePodOnly) {
      return "当前磁盘与主机指标仅来自 K8s 单 Pod 所在宿主机，不代表同集群其余物理节点；建议授予只读 nodes/proxy 权限或接入主机 SSH 巡检"
    }
    if (hasSample && summary?.peak_disk_asset) {
      return `按峰值水位展示（避免均值掩盖单节点高水位）；磁盘最高节点：${summary.peak_disk_asset}`
    }
    return "按峰值水位展示（避免均值掩盖单节点高水位）"
  })()

  return (
    <Card className={onOpenMonitor ? "transition-colors hover:border-primary/40" : ""}>
      <CardContent className="flex h-full flex-col justify-between gap-2 p-3.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Gauge size={14} className="text-primary" aria-hidden="true" />
            <span>资源峰值水位</span>
          </div>
          {onOpenMonitor && (
            <button
              type="button"
              onClick={onOpenMonitor}
              title={coverageTitle}
              className={`inline-flex items-center gap-0.5 text-2xs hover:text-foreground ${
                hasSample && isK8sSinglePodOnly ? "font-medium text-warning" : "text-muted-foreground"
              }`}
            >
              {coverageText}
              <ChevronRightIcon width={11} height={11} />
            </button>
          )}
        </div>

        {loading ? (
          <div role="status" className="text-xs text-muted-foreground">读取采集中…</div>
        ) : hasSample ? (
          <div className="space-y-1.5">
            {rows.map((r) => {
              const clamped = Math.max(0, Math.min(100, Number.isFinite(r.value) ? r.value : 0))
              const barCls = clamped >= 90 ? "bg-destructive" : clamped >= 80 ? "bg-warning" : "bg-primary"
              const txtCls = clamped >= 90 ? "text-destructive" : clamped >= 80 ? "text-warning" : "text-foreground"
              const tip = `${r.label} 最高 ${clamped.toFixed(1)}%${r.peakAsset ? `（${r.peakAsset}）` : ""} · 均值 ${
                Number.isFinite(r.avg) ? r.avg.toFixed(1) : "0.0"
              }%`
              return (
                <div key={r.label} title={tip} className="grid grid-cols-[2rem_1fr_2.4rem] items-center gap-2 text-2xs">
                  <span className="text-muted-foreground">{r.label}</span>
                  <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                    <div className={`h-full rounded-full ${barCls}`} style={{ width: `${Math.max(2, clamped)}%` }} />
                  </div>
                  <span className={`text-right font-mono tabular-nums ${txtCls}`}>{clamped.toFixed(0)}%</span>
                </div>
              )
            })}
            {isK8sSinglePodOnly ? (
              <div className="truncate text-2xs text-warning" title={coverageTitle}>
                仅单 Pod 宿主样本 · 非全集群节点
              </div>
            ) : summary?.peak_disk_asset ? (
              <div className="truncate font-mono text-2xs text-muted-foreground" title={`磁盘最高：${summary.peak_disk_asset}`}>
                磁盘峰值：{summary.peak_disk_asset}
              </div>
            ) : null}
          </div>
        ) : (
          <div className="flex items-center justify-between gap-2">
            <div className="min-w-0">
              <div className="text-sm font-semibold text-muted-foreground">尚未采样</div>
              <div className="truncate text-2xs text-muted-foreground/80">
                {onlineCount > 0 ? `覆盖 0/${onlineCount} Agent` : "接入 Agent 后可采样"}
              </div>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

export function CurrentMachineSection({ selected }: { selected: Target }) {
  return (
    <section className="card-surface p-5">
      <SectionTitle icon={ServerIcon} title="当前机器" />
      <div className="flex items-start gap-3">
        <span className="flex h-11 w-11 shrink-0 items-center justify-center rounded-xl bg-primary/15 text-primary">
          <ServerIcon width={20} height={20} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-base font-semibold text-foreground">{selected.instance}</h3>
            <Badge>{targetModeLabel(selected.mode)}</Badge>
            <StatusPill busy={selected.busy} activeOps={selected.active_ops} status={selected.status} />
          </div>
          <p className="mt-0.5 font-mono text-xs text-muted-foreground">{selected.cluster}</p>
          <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <span>在线连接 {selected.status === "offline" ? 0 : 1}</span>
            <span>活跃会话 {selected.sessions?.length || 0}</span>
            <span>执行中 {selected.active_ops || 0}</span>
            <span>排队 {selected.queued_ops || 0}</span>
            {selected.connected_at ? (
              <span>已连接 {fmtConnectedDuration(selected.connected_at)}</span>
            ) : null}
            {selected.last_seen ? <span>最近心跳 {fmtRelative(selected.last_seen)}</span> : null}
          </div>
          {selected.remote ? (
            <p className="mt-1 font-mono text-2xs text-muted-foreground/80">{selected.remote}</p>
          ) : null}
          {selected.busy && selected.busy_reason ? (
            <p className="mt-1 text-xs text-warning">{busyReasonLabel(selected.busy_reason)}</p>
          ) : null}
        </div>
      </div>
    </section>
  )
}

export function NodeWorkbenchSection({
  totalTargets,
  rows,
  clusters,
  telemetryByTarget,
  tagsByTarget,
  filter,
  onFilterChange,
  query,
  onQueryChange,
  viewMode,
  onViewModeChange,
  showAll,
  onToggleShowAll,
  inspectionEnabled,
  onOpenDestination,
  onOpenTargetTool,
}: {
  totalTargets: number
  rows: DashboardNodeRow[]
  clusters: DashboardClusterGroup[]
  telemetryByTarget: Map<string, TargetTelemetry>
  tagsByTarget: Map<string, string[]>
  filter: ClusterFilterMode
  onFilterChange: (next: ClusterFilterMode) => void
  query: string
  onQueryChange: (next: string) => void
  viewMode: NodeWorkbenchView
  onViewModeChange: (next: NodeWorkbenchView) => void
  showAll: boolean
  onToggleShowAll: () => void
  inspectionEnabled: boolean
  onOpenDestination?: (dest: ConsoleNavEntry["destination"]) => void
  onOpenTargetTool?: (target: Target, tab: TargetTab) => void
}) {
  const [expandedClusters, setExpandedClusters] = useState<Record<string, boolean>>({})
  const displayedRows = showAll ? rows : rows.slice(0, DEFAULT_VISIBLE_NODE_ROWS)
  const displayedClusters = showAll ? clusters : clusters.slice(0, DEFAULT_VISIBLE_CLUSTERS)

  return (
    <section aria-label="实时节点工作台" className="card-surface p-4">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="flex items-center gap-2 text-sm font-semibold text-foreground">
            <ServerIcon width={15} height={15} className="text-primary" aria-hidden="true" />
            实时节点工作台
          </h2>
          <Badge variant="outline" className="font-mono">
            {totalTargets} 在线
          </Badge>
        </div>

        {totalTargets > 0 && (
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl<ClusterFilterMode>
              ariaLabel="按类型筛选在线节点"
              value={filter}
              onChange={onFilterChange}
              options={[
                { value: "all", label: "全部" },
                { value: "busy", label: "异常/忙碌" },
                { value: "k8s", label: "K8s" },
                { value: "host", label: "主机" },
              ]}
            />
            {totalTargets >= 4 && (
              <div className="relative">
                <Search
                  size={13}
                  aria-hidden="true"
                  className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground"
                />
                <Input
                  scale="sm"
                  value={query}
                  onChange={(e) => onQueryChange(e.target.value)}
                  placeholder="搜索节点 / 标签 / IP"
                  aria-label="搜索节点、标签或 IP"
                  className="w-44 pl-7"
                />
              </div>
            )}
            <SegmentedControl<NodeWorkbenchView>
              ariaLabel="切换节点显示方式"
              value={viewMode}
              onChange={onViewModeChange}
              options={[
                { value: "table", label: "列表" },
                { value: "groups", label: "分组" },
              ]}
            />
          </div>
        )}
      </div>

      {totalTargets === 0 ? (
        <p className="py-4 text-center text-sm text-muted-foreground">当前没有已连接的在线节点。</p>
      ) : rows.length === 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/25 px-3 py-4 text-xs text-muted-foreground">
          <span>当前筛选条件下没有匹配的在线节点。</span>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              onFilterChange("all")
              onQueryChange("")
            }}
          >
            重置筛选
          </Button>
        </div>
      ) : viewMode === "table" ? (
        <div className="space-y-2.5">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>节点（实例 / 分组）</TableHead>
                  <TableHead className="hidden md:table-cell">业务标签</TableHead>
                  <TableHead>实时水位 / 状态</TableHead>
                  <TableHead className="text-right">快捷操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {displayedRows.map(({ target, telemetry, tags, isK8s }) => {
                  const dotCls =
                    telemetry?.status === "critical"
                      ? "bg-destructive"
                      : telemetry?.status === "warning" || target.busy
                        ? "bg-warning"
                        : "bg-success"
                  const visibleTags = tags.slice(0, 2)
                  const extraTags = Math.max(0, tags.length - visibleTags.length)
                  const loadTone = resolveNodeLoadTone(telemetry)
                  const issueBadge = summarizeNodeIssueBadge(telemetry)
                  return (
                    <TableRow key={target.key} className="group">
                      <TableCell className="py-2">
                        <div className="flex items-center gap-2">
                          <span className={`size-2 shrink-0 rounded-full ${dotCls}`} aria-hidden="true" />
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              {onOpenTargetTool ? (
                                <button
                                  type="button"
                                  onClick={() => onOpenTargetTool(target, "overview")}
                                  className="truncate font-mono text-xs font-semibold text-foreground hover:text-primary hover:underline"
                                  title={`打开 ${target.key} 概览`}
                                >
                                  {target.instance}
                                </button>
                              ) : (
                                <span className="truncate font-mono text-xs font-semibold text-foreground">
                                  {target.instance}
                                </span>
                              )}
                              <Badge variant="outline">{isK8s ? "K8s" : targetModeLabel(target.mode)}</Badge>
                            </div>
                            <div className="truncate font-mono text-2xs text-muted-foreground">
                              {target.cluster}
                              {target.remote ? ` · ${target.remote}` : ""}
                            </div>
                          </div>
                        </div>
                      </TableCell>

                      <TableCell className="hidden py-2 md:table-cell">
                        {visibleTags.length > 0 ? (
                          <div className="flex flex-wrap items-center gap-1">
                            {visibleTags.map((tag) => (
                              <Badge key={tag} variant="primary" title={tag}>
                                {formatTagChipLabel(tag)}
                              </Badge>
                            ))}
                            {extraTags > 0 && (
                              <Badge variant="default" title={tags.slice(2).join(" · ")}>
                                +{extraTags}
                              </Badge>
                            )}
                          </div>
                        ) : (
                          <span className="text-2xs text-muted-foreground/70">—</span>
                        )}
                      </TableCell>

                      <TableCell className="py-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {telemetry && (telemetry.cpuPercent != null || telemetry.memoryPercent != null) ? (
                            <span className={`font-mono text-xs tabular-nums ${loadTone}`}>
                              {telemetry.cpuPercent != null ? `CPU ${telemetry.cpuPercent.toFixed(0)}%` : ""}
                              {telemetry.cpuPercent != null && telemetry.memoryPercent != null ? " · " : ""}
                              {telemetry.memoryPercent != null ? `内存 ${telemetry.memoryPercent.toFixed(0)}%` : ""}
                            </span>
                          ) : (target.active_ops || 0) > 0 ? (
                            <Badge variant="warning">{target.active_ops} 执行中</Badge>
                          ) : target.busy ? (
                            <Badge variant="warning">独占中</Badge>
                          ) : (
                            <span className="text-xs text-muted-foreground">空闲</span>
                          )}
                          {issueBadge && (
                            <Badge variant={issueBadge.variant} title={issueBadge.title}>
                              {issueBadge.label}
                            </Badge>
                          )}
                          {(target.active_ops || 0) > 0 && telemetry && (
                            <Badge variant="warning">{target.active_ops} 运行</Badge>
                          )}
                        </div>
                      </TableCell>

                      <TableCell className="py-2 text-right">
                        <div className="inline-flex items-center justify-end gap-0.5 opacity-75 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
                          {onOpenTargetTool && (
                            <>
                              <Button
                                size="sm"
                                variant="ghost"
                                className="px-2"
                                title={`在 ${target.instance} 打开 AI 助手`}
                                aria-label={`在 ${target.instance} 打开 AI 助手`}
                                onClick={() => onOpenTargetTool(target, "ask")}
                              >
                                <SparkIcon width={13} height={13} aria-hidden="true" />
                                <span className="hidden sm:inline">AI</span>
                              </Button>
                              <Button
                                size="sm"
                                variant="ghost"
                                className="px-2"
                                title={`在 ${target.instance} 打开终端`}
                                aria-label={`在 ${target.instance} 打开终端`}
                                onClick={() => onOpenTargetTool(target, "terminal")}
                              >
                                <TerminalIcon width={13} height={13} aria-hidden="true" />
                                <span className="hidden sm:inline">终端</span>
                              </Button>
                            </>
                          )}
                          {inspectionEnabled && onOpenDestination && (
                            <Button
                              size="sm"
                              variant="ghost"
                              className="px-2"
                              title={`查看 ${target.instance} 机器资源`}
                              aria-label={`查看 ${target.instance} 机器资源`}
                              onClick={() =>
                                onOpenDestination({
                                  view: "observability",
                                  area: "monitor",
                                  monitorSub: "target",
                                  targetKey: target.key,
                                })
                              }
                            >
                              <ActivityIcon width={13} height={13} aria-hidden="true" />
                            </Button>
                          )}
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>

          {rows.length > DEFAULT_VISIBLE_NODE_ROWS && (
            <div className="flex items-center justify-between pt-1 text-xs text-muted-foreground">
              <span>
                显示 {displayedRows.length} / {rows.length} 台节点（异常与高负载自动置顶）
              </span>
              <Button size="sm" variant="ghost" onClick={onToggleShowAll}>
                {showAll ? "收起节点列表" : `展开其余 ${rows.length - DEFAULT_VISIBLE_NODE_ROWS} 台节点`}
              </Button>
            </div>
          )}
        </div>
      ) : (
        <div className="space-y-3">
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            {displayedClusters.map((cluster) => {
              const isExpanded = Boolean(expandedClusters[cluster.name])
              const visibleMachines = isExpanded
                ? cluster.machines
                : cluster.machines.slice(0, DEFAULT_VISIBLE_NODES_PER_CLUSTER)
              const hiddenCount = cluster.machines.length - visibleMachines.length
              return (
                <div
                  key={cluster.name}
                  className="flex flex-col rounded-lg bg-muted/25 p-3 transition-colors hover:bg-muted/40"
                >
                  <div className="mb-2 flex items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <span className="truncate font-mono text-sm font-semibold text-foreground">
                        {cluster.name}
                      </span>
                      <span className="shrink-0 font-mono text-2xs text-muted-foreground">
                        {cluster.connections} 台
                      </span>
                    </div>
                    <ClusterHealthBadge cluster={cluster} />
                  </div>

                  <div className="divide-y divide-border/50">
                    {visibleMachines.map((machine) => {
                      const telemetry = telemetryByTarget.get(machine.key)
                      const tags = (tagsByTarget.get(machine.key) ?? []).slice(0, 1)
                      const isK8s = isTargetKubernetes(machine)
                      const dotCls =
                        telemetry?.status === "critical"
                          ? "bg-destructive"
                          : telemetry?.status === "warning" || machine.busy
                            ? "bg-warning"
                            : "bg-success"
                      return (
                        <div
                          key={machine.key}
                          className="group flex items-center justify-between gap-2 py-1.5 first:pt-0 last:pb-0"
                        >
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-1.5">
                              <span className={`size-2 shrink-0 rounded-full ${dotCls}`} aria-hidden="true" />
                              {onOpenTargetTool ? (
                                <button
                                  type="button"
                                  onClick={() => onOpenTargetTool(machine, "overview")}
                                  className="truncate font-mono text-xs font-medium text-foreground hover:text-primary hover:underline"
                                  title={`打开 ${machine.key} 概览`}
                                >
                                  {machine.instance}
                                </button>
                              ) : (
                                <span className="truncate font-mono text-xs font-medium text-foreground">
                                  {machine.instance}
                                </span>
                              )}
                              <Badge variant="outline">{targetModeLabel(machine.mode) || (isK8s ? "K8s" : "常规主机")}</Badge>
                              {isK8s && !["kubernetes", "k8s"].includes((machine.mode || "").trim().toLowerCase()) && (
                                <Badge variant="default" title="此节点已配置 Kubernetes 纳管权限">可管 K8s</Badge>
                              )}
                              {tags.map((tag) => (
                                <Badge key={tag} variant="primary" className="hidden sm:inline-flex" title={tag}>
                                  {formatTagChipLabel(tag)}
                                </Badge>
                              ))}
                            </div>
                            {telemetry && (telemetry.cpuPercent != null || telemetry.memoryPercent != null) && (
                              <div className="mt-0.5 flex flex-wrap items-center gap-1.5 pl-3.5">
                                <span className={`font-mono text-2xs tabular-nums ${resolveNodeLoadTone(telemetry)}`}>
                                  {telemetry.cpuPercent != null ? `CPU ${telemetry.cpuPercent.toFixed(0)}%` : ""}
                                  {telemetry.cpuPercent != null && telemetry.memoryPercent != null ? " · " : ""}
                                  {telemetry.memoryPercent != null ? `内存 ${telemetry.memoryPercent.toFixed(0)}%` : ""}
                                </span>
                                {(() => {
                                  const badge = summarizeNodeIssueBadge(telemetry)
                                  return badge ? (
                                    <Badge variant={badge.variant} title={badge.title}>
                                      {badge.label}
                                    </Badge>
                                  ) : null
                                })()}
                              </div>
                            )}
                          </div>

                          <div className="flex shrink-0 items-center gap-0.5 opacity-75 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
                            {onOpenTargetTool && (
                              <>
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  className="px-2"
                                  title={`在 ${machine.instance} 打开 AI 助手`}
                                  aria-label={`在 ${machine.instance} 打开 AI 助手`}
                                  onClick={() => onOpenTargetTool(machine, "ask")}
                                >
                                  <SparkIcon width={13} height={13} aria-hidden="true" />
                                </Button>
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  className="px-2"
                                  title={`在 ${machine.instance} 打开终端`}
                                  aria-label={`在 ${machine.instance} 打开终端`}
                                  onClick={() => onOpenTargetTool(machine, "terminal")}
                                >
                                  <TerminalIcon width={13} height={13} aria-hidden="true" />
                                </Button>
                              </>
                            )}
                            {inspectionEnabled && onOpenDestination && (
                              <Button
                                size="sm"
                                variant="ghost"
                                className="px-2"
                                title={`查看 ${machine.instance} 机器资源`}
                                aria-label={`查看 ${machine.instance} 机器资源`}
                                onClick={() =>
                                  onOpenDestination({
                                    view: "observability",
                                    area: "monitor",
                                    monitorSub: "target",
                                    targetKey: machine.key,
                                  })
                                }
                              >
                                <ActivityIcon width={13} height={13} aria-hidden="true" />
                              </Button>
                            )}
                          </div>
                        </div>
                      )
                    })}
                  </div>

                  {hiddenCount > 0 && (
                    <button
                      type="button"
                      onClick={() =>
                        setExpandedClusters((prev) => ({ ...prev, [cluster.name]: !prev[cluster.name] }))
                      }
                      className="mt-2 self-start text-xs text-primary hover:underline"
                    >
                      展开其余 {hiddenCount} 台节点
                    </button>
                  )}
                  {isExpanded && cluster.machines.length > DEFAULT_VISIBLE_NODES_PER_CLUSTER && (
                    <button
                      type="button"
                      onClick={() =>
                        setExpandedClusters((prev) => ({ ...prev, [cluster.name]: false }))
                      }
                      className="mt-2 self-start text-xs text-muted-foreground hover:underline"
                    >
                      收起节点
                    </button>
                  )}
                </div>
              )
            })}
          </div>

          {clusters.length > DEFAULT_VISIBLE_CLUSTERS && (
            <div className="flex justify-center">
              <Button size="sm" variant="ghost" onClick={onToggleShowAll}>
                {showAll ? "收起分组列表" : `展开全部 ${clusters.length} 个分组`}
              </Button>
            </div>
          )}
        </div>
      )}
    </section>
  )
}

export function CoreAssetsCard({
  isAdmin,
  dashboard,
  dashboardError,
  machineTags,
  systemCount,
  websiteCount,
  databaseCount,
  cmdbEnabled,
  k8sEnabled,
  websiteEnabled,
  databaseEnabled,
  onOpenDestination,
}: {
  isAdmin: boolean
  dashboard: AssetDashboardSummary | null
  dashboardError: string
  machineTags: MachineTagSummary
  systemCount: number | null
  websiteCount: number | null
  databaseCount: number | null
  cmdbEnabled: boolean
  k8sEnabled: boolean
  websiteEnabled: boolean
  databaseEnabled: boolean
  onOpenDestination: (dest: ConsoleNavEntry["destination"]) => void
}) {
  const totalNamespaces = useMemo(
    () => (dashboard?.clusters ?? []).reduce((sum, c) => sum + (c.namespaces || 0), 0),
    [dashboard],
  )
  const unassignedCount = isAdmin ? (dashboard?.unassigned?.length ?? 0) : 0

  const tiles: {
    id: string
    label: string
    value: string
    hint: string
    dest: ConsoleNavEntry["destination"]
  }[] = []

  if (isAdmin && cmdbEnabled) {
    const machineHint =
      machineTags.totalMachines > 0
        ? `已打标签 ${machineTags.taggedMachines} · 未打标签 ${machineTags.untaggedMachines}`
        : "物理机与虚拟机"
    tiles.push({
      id: "machines",
      label: "机器资产",
      value: dashboard ? String(dashboard.machines) : "—",
      hint: machineHint,
      dest: { view: "assets", area: "machines" },
    })
  }
  if (isAdmin && k8sEnabled) {
    tiles.push({
      id: "clusters",
      label: "K8s 集群",
      value: dashboard ? String(dashboard.clusters.length) : "—",
      hint: dashboard ? `${totalNamespaces} 个命名空间` : "Kubernetes 集群资产",
      dest: { view: "assets", area: "clusters" },
    })
  }
  if (websiteEnabled || (isAdmin && cmdbEnabled)) {
    tiles.push({
      id: "systems",
      label: "业务系统",
      value: systemCount != null ? String(systemCount) : dashboard ? String(dashboard.systems) : "—",
      hint: websiteCount != null ? `关联 ${websiteCount} 个网站入口` : "已登记业务系统与网站入口",
      dest: { view: "assets", area: "systems" },
    })
  }
  if (databaseEnabled) {
    tiles.push({
      id: "catalog-db",
      label: "数据库目录",
      value: databaseCount != null ? String(databaseCount) : "—",
      hint: "受管数据库实例",
      dest: { view: "catalog", kind: "database" },
    })
  }

  return (
    <section aria-label="核心资产规模" className="card-surface p-4">
      <div className="mb-3 flex items-center justify-between gap-2">
        <h2 className="flex items-center gap-2 text-sm font-semibold text-foreground">
          <LayersIcon width={15} height={15} className="text-primary" aria-hidden="true" />
          核心资产规模
        </h2>
        {dashboardError ? (
          <span className="truncate text-2xs text-warning" title={dashboardError}>
            统计暂不可用
          </span>
        ) : unassignedCount > 0 && cmdbEnabled ? (
          <button
            type="button"
            onClick={() => onOpenDestination({ view: "assets", area: "machines" })}
            title="这些机器尚未分配到具体业务系统，点击前往机器资产整理"
            className="text-2xs text-warning hover:underline"
          >
            {unassignedCount} 台待分配业务
          </button>
        ) : null}
      </div>

      {tiles.length > 0 && (
        <div className="grid grid-cols-2 gap-2">
          {tiles.map((tile) => (
            <button
              key={tile.id}
              type="button"
              onClick={() => onOpenDestination(tile.dest)}
              className="group rounded-lg bg-muted/30 p-3 text-left transition-colors hover:bg-muted/55"
            >
              <div className="flex items-center justify-between gap-1 text-xs text-muted-foreground">
                <span>{tile.label}</span>
                <ChevronRightIcon
                  width={12}
                  height={12}
                  className="opacity-60 transition-transform group-hover:translate-x-0.5"
                />
              </div>
              <div className="mt-1 font-mono text-lg font-semibold leading-none tabular-nums text-foreground">
                {tile.value}
              </div>
              <div className="mt-1 truncate text-2xs text-muted-foreground">{tile.hint}</div>
            </button>
          ))}
        </div>
      )}
    </section>
  )
}

function SectionTitle({
  icon: Icon,
  title,
}: {
  icon: typeof ServerIcon
  title: string
}) {
  return (
    <h2 className="mb-3 flex items-center gap-2 text-sm font-medium text-foreground">
      <Icon width={16} height={16} className="text-primary" />
      {title}
    </h2>
  )
}

function ClusterHealthBadge({ cluster }: { cluster: DashboardClusterGroup }) {
  if (cluster.criticalCount > 0) {
    return <Badge variant="danger" className="rounded-full">{cluster.criticalCount} 严重</Badge>
  }
  if (cluster.warningCount > 0) {
    return <Badge variant="warning" className="rounded-full">{cluster.warningCount} 告警</Badge>
  }
  if (cluster.busy > 0) {
    return (
      <Badge variant={cluster.busy < cluster.connections ? "warning" : "danger"} className="rounded-full">
        {cluster.busy}/{cluster.connections} 独占
      </Badge>
    )
  }
  if (cluster.activeOps > 0) {
    return <Badge variant="primary" className="rounded-full">{cluster.activeOps} 执行中</Badge>
  }
  if (cluster.queuedOps > 0) {
    return <Badge variant="warning" className="rounded-full">{cluster.queuedOps} 排队中</Badge>
  }
  return <Badge variant="success" className="rounded-full">空闲</Badge>
}

export function KpiCard({
  label,
  value,
  valueSuffix,
  valueTone,
  icon: Icon,
  tone,
  hint,
  onClick,
}: {
  label: string
  value: number | string
  valueSuffix?: string
  valueTone?: "success" | "warning" | "danger"
  icon: typeof ServerIcon
  tone: "primary" | "success" | "warning" | "danger" | "muted"
  hint?: string
  onClick?: () => void
}) {
  const toneCls =
    tone === "primary"
      ? "bg-primary/15 text-primary"
      : tone === "success"
        ? "bg-success/15 text-success"
        : tone === "warning"
          ? "bg-warning/20 text-warning"
          : tone === "danger"
            ? "bg-destructive/15 text-destructive"
            : "bg-muted text-muted-foreground"
  const valCls =
    valueTone === "danger"
      ? "text-destructive"
      : valueTone === "warning"
        ? "text-warning"
        : valueTone === "success"
          ? "text-success"
          : "text-foreground"

  const inner = (
    <CardContent className="flex items-center gap-3 p-3.5">
      <span className={`flex h-10 w-10 shrink-0 items-center justify-center rounded-xl ring-1 ring-inset ring-foreground/5 ${toneCls}`}>
        <Icon width={19} height={19} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="flex items-center justify-between gap-1">
          <span className="text-xs text-muted-foreground">{label}</span>
          {onClick && <ChevronRightIcon width={12} height={12} className="shrink-0 text-muted-foreground/60" />}
        </div>
        <div className="mt-0.5 flex items-baseline gap-1.5">
          <span className={`truncate font-mono text-xl font-semibold leading-tight tabular-nums ${valCls}`}>
            {value}
          </span>
          {valueSuffix && <span className={`shrink-0 text-2xs ${valueTone ? valCls : "text-muted-foreground"}`}>{valueSuffix}</span>}
        </div>
        {hint ? <div className="mt-0.5 truncate text-2xs text-muted-foreground/90">{hint}</div> : null}
      </div>
    </CardContent>
  )

  if (onClick) {
    return (
      <Card className="transition-colors hover:border-primary/40">
        <button type="button" onClick={onClick} className="block w-full text-left">
          {inner}
        </button>
      </Card>
    )
  }

  return <Card>{inner}</Card>
}

// One badge component, so a status reads the same in every panel.
function StatusPill({ busy, activeOps = 0, status }: { busy?: boolean; activeOps?: number; status?: string }) {
  if (status === "offline") return <Badge className="rounded-full">离线</Badge>
  if (busy) return <Badge variant="warning" className="rounded-full">忙碌</Badge>
  if (status === "active" || activeOps > 0) return <Badge variant="primary" className="rounded-full">活动</Badge>
  return <Badge className="rounded-full">空闲</Badge>
}

function busyReasonLabel(reason: string): string {
  const map: Record<string, string> = {
    exclusive_operation: "独占操作中，其他会话需等待",
    target_queue: "任务排队中，等待当前操作完成",
  }
  return map[reason] || reason
}

function fmtConnectedDuration(iso: string): string {
  const hours = Math.floor((Date.now() - new Date(iso).getTime()) / 3_600_000)
  if (hours < 1) return "不足 1 小时"
  if (hours < 24) return `${hours} 小时`
  return `${Math.floor(hours / 24)} 天`
}

export function EmptyState({ isAdmin, onDeployAgent }: { isAdmin: boolean; onDeployAgent: () => void }) {
  const copy = emptyTargetsCopy(isAdmin)
  return (
    <div className="card-surface p-8 text-center">
      <span className="mx-auto mb-4 flex h-14 w-14 items-center justify-center rounded-full bg-muted text-muted-foreground">
        <PlugIcon width={26} height={26} />
      </span>
      <h2 className="text-base font-semibold text-foreground">{copy.title}</h2>
      <p className="mx-auto mt-2 max-w-md text-sm text-muted-foreground text-pretty">
        {copy.description}
      </p>

      <div className={`mx-auto mt-5 grid gap-3 text-left ${copy.showDeployAgent ? "max-w-lg sm:grid-cols-2" : "max-w-sm"}`}>
        {copy.showDeployAgent && (
          <button
            onClick={onDeployAgent}
            className="group flex flex-col rounded-lg bg-muted/30 p-4 text-left transition-colors hover:bg-muted"
          >
            <span className="mb-1.5 flex items-center gap-2 text-sm font-medium text-foreground">
              <RocketIcon width={16} height={16} className="text-primary" />
              接入 Agent
            </span>
            <span className="text-xs leading-relaxed text-muted-foreground">
              查看首次接入步骤并连接 Agent。
            </span>
            <span className="mt-2 flex items-center gap-1 text-xs font-medium text-primary">
              查看部署指南
              <ChevronRightIcon
                width={13}
                height={13}
                className="transition-transform group-hover:translate-x-0.5"
              />
            </span>
          </button>
        )}
        <div className="flex flex-col rounded-lg bg-muted/30 p-4">
          <span className="mb-1.5 flex items-center gap-2 text-sm font-medium text-foreground">
            <HelpIcon width={16} height={16} className="text-primary" />
            {copy.contactTitle}
          </span>
          <span className="text-xs leading-relaxed text-muted-foreground">
            {copy.contactHint}
          </span>
        </div>
      </div>
    </div>
  )
}
