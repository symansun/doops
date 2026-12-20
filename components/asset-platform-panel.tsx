"use client"

import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from "react"
import { callTool, extractText, sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { formatDateTime } from "@/lib/format"
import { TOOLS } from "@/lib/gateway"
import type { PlatformMonitorTab, TargetTab } from "@/lib/console-views"
import {
  PLATFORM_MONITOR_RANGES,
  classifyAgentConnectionChurn,
  describeAuditStatus,
  describePlatformAuditItem,
  fetchPlatformMonitor,
  filterPlatformAgents,
  formatActionLabel,
  formatBytes,
  formatDurationMs,
  formatSuccessRate,
  formatTokens,
  formatVersionLabel,
  isAgentVersionDrifted,
  parseAdmissionSnapshot,
  resolveOfflineTotal,
  summarizePlatformIssues,
  summarizeVersionConsistency,
  type AgentQuickFilter,
  type AgentVisibilityScope,
  type AdmissionSnapshot,
  type PlatformAuditItem,
  type PlatformDetachedTaskItem,
  type PlatformLoadBucket,
  type PlatformMonitorAgent,
  type PlatformMonitorData,
  type PlatformMonitorRange,
  type PlatformUsageBucket,
} from "@/lib/platform-monitor"
import { ActivityIcon, HistoryIcon, PlugIcon, RefreshIcon, RocketIcon, ServerIcon, SparkIcon, UsersIcon } from "./icons"
import {
  Badge,
  Button,
  Card,
  CardContent,
  DataTable,
  DataTableColumnHeader,
  EmptyState,
  FilterBar,
  Grid,
  Inline,
  Input,
  PageHeader,
  PageSection,
  PageTabs,
  SegmentedControl,
  Select,
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  Skeleton,
  Stack,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  type ColumnDef,
} from "./ui"

type MonitorTab = PlatformMonitorTab
type TrendMode = "calls" | "load"

type ProbeState = {
  loading: boolean
  error?: string
  snapshot?: AdmissionSnapshot | null
  raw?: string
}

function fmtStamp(iso?: string): string {
  return formatDateTime(iso)
}

function fmtRelativeAge(ageMs?: number): string {
  if (ageMs === undefined || !Number.isFinite(ageMs) || ageMs < 0) return "未知"
  if (ageMs < 5000) return "刚刚"
  if (ageMs < 60_000) return `${Math.floor(ageMs / 1000)} 秒前`
  const min = Math.floor(ageMs / 60_000)
  if (min < 60) return `${min} 分钟前`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr} 小时前`
  return `${Math.floor(hr / 24)} 天前`
}

function fmtConnectedSpan(iso?: string): string {
  if (!iso) return "—"
  const ms = Date.parse(iso)
  if (!Number.isFinite(ms) || ms <= 0) return "—"
  const diff = Math.max(0, Date.now() - ms)
  return formatDurationMs(diff)
}

function busyReasonText(reason?: string): string {
  if (!reason) return ""
  if (reason === "exclusive_operation") return "独占操作执行中"
  if (reason === "target_queue") return "目标队列等待中"
  return reason
}

function renderChurnBadge(agent: PlatformMonitorAgent) {
  const churn = classifyAgentConnectionChurn(agent)
  if (churn.severity === "none") return null
  return (
    <Badge variant={churn.severity === "warning" ? "warning" : "outline"} title={churn.detail}>
      {churn.label}
    </Badge>
  )
}

function agentStateBadge(agent: PlatformMonitorAgent) {
  if (agent.activity === "archived") return <Badge variant="default">已归档</Badge>
  if (agent.activity === "history") return <Badge variant="outline">历史离线</Badge>
  if (agent.activity === "recent_offline") return <Badge variant="warning">近期离线</Badge>
  if (agent.busy) return <Badge variant="warning">忙碌独占</Badge>
  if (agent.status === "active" || agent.active_ops > 0 || agent.queued_ops > 0) {
    return <Badge variant="primary">执行中</Badge>
  }
  return <Badge variant="success">在线空闲</Badge>
}

function toTargetModel(
  cluster: string,
  instance: string,
  liveTargets: Target[],
  fallback?: Partial<PlatformMonitorAgent>,
): Target {
  const key = `${cluster}/${instance}`
  const live = liveTargets.find((item) => item.key === key)
  if (live) return live
  return {
    cluster,
    instance,
    key,
    status: fallback?.activity === "online" ? fallback.status || "idle" : "offline",
    remote: fallback?.remote,
    connected_at: fallback?.connected_at,
    last_seen: fallback?.last_seen,
    busy: fallback?.busy,
    busy_reason: fallback?.busy_reason,
    active_ops: fallback?.active_ops,
    queued_ops: fallback?.queued_ops,
    resources: fallback?.resources,
    sessions: fallback?.sessions,
  }
}

function fmtAxisTime(ms: number, range: PlatformMonitorRange): string {
  const d = new Date(ms)
  if (range === "1h" || range === "24h") {
    return d.toLocaleTimeString("zh-CN", { hour12: false, hour: "2-digit", minute: "2-digit" })
  }
  return d.toLocaleDateString("zh-CN", { month: "2-digit", day: "2-digit" })
}

function UsageTrendChart({
  buckets,
  range,
}: {
  buckets: PlatformUsageBucket[]
  range: PlatformMonitorRange
}) {
  const maxTotal = Math.max(1, ...buckets.map((b) => b.total))
  const width = 720
  const height = 168
  const padTop = 12
  const padBottom = 24
  const plotH = height - padTop - padBottom
  const count = Math.max(1, buckets.length)
  const slotW = width / count
  const barW = Math.max(6, Math.min(28, slotW * 0.64))

  const first = buckets[0]
  const mid = buckets[Math.floor(buckets.length / 2)]
  const last = buckets[buckets.length - 1]
  const peak = Math.max(0, ...buckets.map((b) => b.total))

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
        <span>单桶峰值 <strong className="font-mono text-foreground">{peak}</strong> 次</span>
        <span className="inline-flex items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-primary" aria-hidden="true" />
            成功 / 执行中
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-destructive" aria-hidden="true" />
            异常 / 未完成
          </span>
        </span>
      </div>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        className="h-44 w-full overflow-visible rounded-md bg-muted/25 p-2"
        role="img"
        aria-label={`调用趋势图，共 ${buckets.length} 个时间分桶，单桶最高 ${peak} 次`}
      >
        <line x1={0} y1={padTop + plotH} x2={width} y2={padTop + plotH} stroke="var(--border)" strokeWidth="1" />
        <line x1={0} y1={padTop + plotH / 2} x2={width} y2={padTop + plotH / 2} stroke="var(--border)" strokeDasharray="3 3" strokeWidth="0.75" />
        {buckets.map((bucket, idx) => {
          const x = idx * slotW + (slotW - barW) / 2
          const totalH = bucket.total > 0 ? Math.max(3, (bucket.total / maxTotal) * plotH) : 0
          const failedH = bucket.failed > 0 ? Math.max(3, (bucket.failed / maxTotal) * plotH) : 0
          const okH = Math.max(0, totalH - failedH)
          const baseY = padTop + plotH
          return (
            <g key={bucket.start_ms}>
              <title>
                {`${fmtAxisTime(bucket.start_ms, range)} – ${fmtAxisTime(bucket.end_ms, range)}：共 ${bucket.total} 次，成功 ${bucket.success}，异常 ${bucket.failed}，Token ${formatTokens(bucket.total_tokens)}`}
              </title>
              {bucket.total === 0 ? (
                <rect x={x} y={baseY - 2} width={barW} height={2} rx={1} fill="var(--muted)" />
              ) : (
                <>
                  {okH > 0 && (
                    <rect x={x} y={baseY - totalH} width={barW} height={okH} rx={2} fill="var(--primary)" />
                  )}
                  {failedH > 0 && (
                    <rect x={x} y={baseY - failedH} width={barW} height={failedH} rx={2} fill="var(--destructive)" />
                  )}
                </>
              )}
            </g>
          )
        })}
        {first && (
          <text x={4} y={height - 5} fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(first.start_ms, range)}
          </text>
        )}
        {mid && buckets.length > 4 && (
          <text x={width / 2} y={height - 5} textAnchor="middle" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(mid.start_ms, range)}
          </text>
        )}
        {last && (
          <text x={width - 4} y={height - 5} textAnchor="end" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(last.end_ms, range)}
          </text>
        )}
      </svg>
    </div>
  )
}

function LoadTrendChart({
  buckets,
  range,
}: {
  buckets: PlatformLoadBucket[]
  range: PlatformMonitorRange
}) {
  const maxLoad = Math.max(1, ...buckets.map((b) => b.max_active_ops + b.max_queued_ops))
  const peakActive = Math.max(0, ...buckets.map((b) => b.max_active_ops))
  const peakQueue = Math.max(0, ...buckets.map((b) => b.max_queued_ops))
  const peakOnline = Math.max(0, ...buckets.map((b) => b.max_online_agents))
  const width = 720
  const height = 168
  const padTop = 12
  const padBottom = 24
  const plotH = height - padTop - padBottom
  const count = Math.max(1, buckets.length)
  const slotW = width / count
  const barW = Math.max(6, Math.min(28, slotW * 0.64))

  const first = buckets[0]
  const mid = buckets[Math.floor(buckets.length / 2)]
  const last = buckets[buckets.length - 1]

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
        <span>
          峰值在线 <strong className="font-mono text-foreground">{peakOnline}</strong> 台 · 并发峰值{" "}
          <strong className="font-mono text-foreground">{peakActive}</strong> · 排队峰值{" "}
          <strong className="font-mono text-foreground">{peakQueue}</strong>
        </span>
        <span className="inline-flex items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-primary" aria-hidden="true" />
            并发执行峰值
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rounded-xs bg-warning" aria-hidden="true" />
            队列等待峰值
          </span>
        </span>
      </div>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        className="h-44 w-full overflow-visible rounded-md bg-muted/25 p-2"
        role="img"
        aria-label={`并发与排队水位趋势图，最高并发 ${peakActive}，最高排队 ${peakQueue}`}
      >
        <line x1={0} y1={padTop + plotH} x2={width} y2={padTop + plotH} stroke="var(--border)" strokeWidth="1" />
        <line x1={0} y1={padTop + plotH / 2} x2={width} y2={padTop + plotH / 2} stroke="var(--border)" strokeDasharray="3 3" strokeWidth="0.75" />
        {buckets.map((bucket, idx) => {
          const x = idx * slotW + (slotW - barW) / 2
          const combined = bucket.max_active_ops + bucket.max_queued_ops
          const totalH = combined > 0 ? Math.max(3, (combined / maxLoad) * plotH) : 0
          const queueH = bucket.max_queued_ops > 0 ? Math.max(3, (bucket.max_queued_ops / maxLoad) * plotH) : 0
          const activeH = Math.max(0, totalH - queueH)
          const baseY = padTop + plotH
          return (
            <g key={bucket.start_ms}>
              <title>
                {`${fmtAxisTime(bucket.start_ms, range)} – ${fmtAxisTime(bucket.end_ms, range)}：在线峰值 ${bucket.max_online_agents} 台，并发峰值 ${bucket.max_active_ops}，排队峰值 ${bucket.max_queued_ops}，会话峰值 ${bucket.max_active_sessions}`}
              </title>
              {combined === 0 ? (
                <rect x={x} y={baseY - 2} width={barW} height={2} rx={1} fill="var(--muted)" />
              ) : (
                <>
                  {activeH > 0 && (
                    <rect x={x} y={baseY - totalH} width={barW} height={activeH} rx={2} fill="var(--primary)" />
                  )}
                  {queueH > 0 && (
                    <rect x={x} y={baseY - queueH} width={barW} height={queueH} rx={2} fill="var(--warning)" />
                  )}
                </>
              )}
            </g>
          )
        })}
        {first && (
          <text x={4} y={height - 5} fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(first.start_ms, range)}
          </text>
        )}
        {mid && buckets.length > 4 && (
          <text x={width / 2} y={height - 5} textAnchor="middle" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(mid.start_ms, range)}
          </text>
        )}
        {last && (
          <text x={width - 4} y={height - 5} textAnchor="end" fill="var(--muted-foreground)" fontSize="11" fontFamily="var(--font-mono)">
            {fmtAxisTime(last.end_ms, range)}
          </text>
        )}
      </svg>
    </div>
  )
}

function MetricCard({
  label,
  value,
  hint,
  icon: Icon,
  tone = "default",
}: {
  label: string
  value: string | number
  hint?: string
  icon: typeof ServerIcon
  tone?: "default" | "primary" | "warning"
}) {
  const iconTone =
    tone === "primary"
      ? "bg-primary/15 text-primary"
      : tone === "warning"
        ? "bg-warning/20 text-warning"
        : "bg-muted text-muted-foreground"
  return (
    <Card>
      <CardContent className="flex items-start gap-3 p-4">
        <span className={`flex h-9 w-9 shrink-0 items-center justify-center rounded-lg ring-1 ring-inset ring-foreground/5 ${iconTone}`}>
          <Icon width={18} height={18} aria-hidden="true" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="text-xs text-muted-foreground">{label}</div>
          <div className="mt-1 font-mono text-xl font-semibold leading-tight tabular-nums text-foreground">{value}</div>
          {hint && <div className="mt-1 truncate text-2xs text-muted-foreground" title={hint}>{hint}</div>}
        </div>
      </CardContent>
    </Card>
  )
}

export interface PlatformMonitorPanelProps {
  session: Session
  targets: Target[]
  initialClusterId?: string
  initialTab?: PlatformMonitorTab
  onClusterChange?: (cluster?: string) => void
  onTabChange?: (next: PlatformMonitorTab) => void
  onOpenTarget?: (target: Target, tab: TargetTab, operationId?: string) => void
  onOpenResourceMonitor?: (targetKey?: string) => void
  onOpenAdminInstances?: () => void
  onDeployAgent?: () => void
  onRunningChange?: (running: boolean) => void
}

export function AssetPlatformPanel({
  session,
  targets,
  initialClusterId,
  initialTab,
  onClusterChange,
  onTabChange,
  onOpenTarget,
  onOpenResourceMonitor,
  onOpenAdminInstances,
  onDeployAgent,
  onRunningChange,
}: PlatformMonitorPanelProps) {
  const isAdmin = sessionIsAdmin(session)
  const [range, setRange] = useState<PlatformMonitorRange>("24h")
  const [cluster, setCluster] = useState(initialClusterId ?? "")
  const [tab, setTab] = useState<MonitorTab>(initialTab ?? "overview")
  const [trendMode, setTrendMode] = useState<TrendMode>("calls")
  const [visibility, setVisibility] = useState<AgentVisibilityScope>("active")
  const [quickFilter, setQuickFilter] = useState<AgentQuickFilter>("all")
  const [agentQuery, setAgentQuery] = useState("")
  const [data, setData] = useState<PlatformMonitorData | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  const [revision, setRevision] = useState(0)
  const [probes, setProbes] = useState<Record<string, ProbeState>>({})
  const [detailAgentKey, setDetailAgentKey] = useState("")
  const probingRef = useRef(0)

  const detailAgent = useMemo(
    () => (detailAgentKey ? data?.agents.find((a) => a.key === detailAgentKey) ?? null : null),
    [data?.agents, detailAgentKey],
  )
  const detailEvents = useMemo(
    () =>
      detailAgent && data
        ? data.connection_events.filter(
            (ev) => ev.cluster === detailAgent.cluster && ev.instance === detailAgent.instance,
          )
        : [],
    [data, detailAgent],
  )
  const detailIssues = useMemo(
    () =>
      detailAgent && data
        ? data.recent_issues.filter(
            (item) => item.cluster === detailAgent.cluster && item.instance === detailAgent.instance,
          )
        : [],
    [data, detailAgent],
  )

  useEffect(() => {
    setCluster(initialClusterId ?? "")
  }, [initialClusterId])

  useEffect(() => {
    if (initialTab) setTab(initialTab)
  }, [initialTab])

  function switchTab(next: MonitorTab) {
    setTab(next)
    onTabChange?.(next)
  }

  useEffect(() => {
    const ctrl = new AbortController()
    setLoading(true)
    setError("")
    fetchPlatformMonitor(session, { range, cluster: cluster || undefined }, ctrl.signal)
      .then((res) => {
        if (!ctrl.signal.aborted) {
          setData(res)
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
  }, [session, range, cluster, revision])

  function selectCluster(next: string) {
    setCluster(next)
    onClusterChange?.(next || undefined)
  }

  const probeAdmission = useCallback(async (agent: PlatformMonitorAgent) => {
    if (agent.activity !== "online") return
    setProbes((prev) => ({ ...prev, [agent.key]: { loading: true } }))
    probingRef.current += 1
    onRunningChange?.(true)
    let output = ""
    let toolErr = ""
    try {
      await callTool(
        session,
        {
          cluster: agent.cluster,
          instance: agent.instance,
          tool: TOOLS.nodeInfo,
          arguments: { session_id: "platform-monitor-admission", section: "admission" },
        },
        (ev) => {
          if (ev.type === "output") output += ev.data
          else if (ev.type === "result") output = extractText(ev.result) || output
          else if (ev.type === "error") toolErr = ev.error
        },
      )
      if (toolErr) throw new Error(toolErr)
      setProbes((prev) => ({
        ...prev,
        [agent.key]: {
          loading: false,
          snapshot: parseAdmissionSnapshot(output),
          raw: output.trim(),
        },
      }))
    } catch (err) {
      setProbes((prev) => ({
        ...prev,
        [agent.key]: { loading: false, error: (err as Error).message },
      }))
    } finally {
      probingRef.current = Math.max(0, probingRef.current - 1)
      if (probingRef.current === 0) onRunningChange?.(false)
    }
  }, [session, onRunningChange])

  const versionInfo = useMemo(
    () =>
      summarizeVersionConsistency(data?.agent_summary.versions ?? [], {
        gatewayReleaseCommit: data?.agent_summary.gateway_release_commit,
        gatewayReleaseVersion: data?.agent_summary.gateway_release_version,
        driftedOnline: data?.agent_summary.drifted_online,
      }),
    [data],
  )

  const severeFlappingCount = useMemo(
    () => (data?.agents ?? []).filter((a) => classifyAgentConnectionChurn(a).severity === "warning").length,
    [data],
  )

  const versionLabelByCommit = useMemo(() => {
    const map = new Map<string, string>()
    for (const v of data?.agent_summary.versions ?? []) {
      if (v.release_commit && v.release_version) {
        map.set(v.release_commit, v.release_version)
      }
    }
    for (const a of data?.agents ?? []) {
      if (a.release_commit && a.release_version && !map.has(a.release_commit)) {
        map.set(a.release_commit, a.release_version)
      }
    }
    return map
  }, [data])

  const issuesSummaryText = useMemo(
    () => (data ? summarizePlatformIssues(data.recent_issues, data.usage_summary.failed) : ""),
    [data],
  )

  const driftedOnlineCount = versionInfo.driftedOnline
  const offlineTotalCount = useMemo(
    () => resolveOfflineTotal(data?.agent_summary),
    [data],
  )

  const filteredAgents = useMemo(
    () =>
      data
        ? filterPlatformAgents(data.agents, visibility, agentQuery, {
            quickFilter,
            summary: data.agent_summary,
          })
        : [],
    [data, visibility, agentQuery, quickFilter],
  )

  const runningDetached = useMemo(
    () => (data?.detached_tasks ?? []).filter((t) => t.status === "running").length,
    [data],
  )

  const hasLoadSamples = (data?.load_trend ?? []).some((b) => b.samples > 0)
  const attentionCount = (data?.running_ops.length ?? 0) + runningDetached + (data?.recent_issues.length ?? 0)
  const activeAgentCount = (data?.agent_summary.online ?? 0) + (data?.agent_summary.recent_offline ?? 0)

  function openAgentsWithFilter(nextFilter: AgentQuickFilter) {
    setQuickFilter(nextFilter)
    setTab("agents")
  }

  const visibilityOptions = useMemo(() => {
    const base: { value: AgentVisibilityScope; label: string }[] = [
      { value: "active", label: `活跃 (${activeAgentCount})` },
      { value: "with_history", label: `含历史 (${activeAgentCount + (data?.agent_summary.history ?? 0)})` },
    ]
    if (isAdmin && (data?.agent_summary.archived ?? 0) > 0) {
      base.push({ value: "all", label: `含归档 (${data?.agents.length ?? 0})` })
    }
    return base
  }, [isAdmin, activeAgentCount, data])

  const jumpToTarget = useCallback((clusterName: string, instanceName: string, targetTab: TargetTab, operationId?: string) => {
    if (!onOpenTarget || !clusterName || !instanceName) return
    const fallback = data?.agents.find((a) => a.cluster === clusterName && a.instance === instanceName)
    onOpenTarget(toTargetModel(clusterName, instanceName, targets, fallback), targetTab, operationId)
  }, [data, onOpenTarget, targets])

  const connectionEventColumns = useMemo<ColumnDef<PlatformMonitorData["connection_events"][number], unknown>[]>(
    () => [
      {
        accessorKey: "event",
        header: ({ column }) => <DataTableColumnHeader column={column} title="事件" />,
        cell: ({ row }) => (
          <Badge variant={row.original.event === "online" ? "success" : "warning"}>
            {row.original.event === "online" ? "上线连接" : "断开离线"}
          </Badge>
        ),
      },
      {
        accessorKey: "key",
        header: ({ column }) => <DataTableColumnHeader column={column} title="目标 Agent" />,
        cell: ({ row }) => <span className="font-mono text-xs font-medium text-foreground">{row.original.key}</span>,
      },
      {
        accessorKey: "generation",
        header: ({ column }) => <DataTableColumnHeader column={column} title="连接代次" />,
        cell: ({ row }) => <span className="font-mono text-xs text-muted-foreground">#{row.original.generation}</span>,
      },
      {
        accessorKey: "release_commit",
        header: "版本提交",
        cell: ({ row }) => (
          <span className="font-mono text-xs text-muted-foreground" title={row.original.release_commit}>
            {row.original.release_commit ? row.original.release_commit.slice(0, 8) : "—"}
          </span>
        ),
      },
      {
        accessorKey: "remote",
        header: "远端地址",
        cell: ({ row }) => <span className="font-mono text-xs text-muted-foreground">{row.original.remote || "—"}</span>,
      },
      {
        accessorKey: "occurred_at",
        header: ({ column }) => <DataTableColumnHeader column={column} title="发生时间" />,
        cell: ({ row }) => <span className="text-xs text-muted-foreground">{fmtStamp(row.original.occurred_at)}</span>,
      },
    ],
    [],
  )

  const targetUsageColumns = useMemo<ColumnDef<PlatformMonitorData["by_target"][number], unknown>[]>(
    () => [
      {
        accessorKey: "key",
        header: ({ column }) => <DataTableColumnHeader column={column} title="目标 Agent" />,
        cell: ({ row }) => (
          <div>
            <div className="flex items-center gap-2">
              <span className={`inline-block h-2 w-2 rounded-full ${row.original.online ? "bg-success" : "bg-muted-foreground/40"}`} aria-hidden="true" />
              <span className="font-mono font-medium text-foreground">{row.original.key}</span>
            </div>
            <div className="text-2xs text-muted-foreground">最近调用 {fmtStamp(row.original.last_used_at)}</div>
          </div>
        ),
      },
      {
        accessorKey: "total",
        header: ({ column }) => <DataTableColumnHeader column={column} title="调用 / 成功率" />,
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <div>{row.original.total} 次</div>
            <div className="text-2xs text-muted-foreground">{formatSuccessRate(row.original)} · {formatDurationMs(row.original.avg_duration_ms)}</div>
          </div>
        ),
      },
      {
        accessorKey: "failed",
        header: ({ column }) => <DataTableColumnHeader column={column} title="异常 / 未知" />,
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <span className={row.original.failed > 0 ? "text-destructive" : "text-muted-foreground"}>
              {row.original.failed}
            </span>
            {row.original.outcome_unknown > 0 && (
              <Badge variant="warning" className="ml-1.5">未知 {row.original.outcome_unknown}</Badge>
            )}
          </div>
        ),
      },
      {
        accessorKey: "total_tokens",
        header: ({ column }) => <DataTableColumnHeader column={column} title="Token / 流量" />,
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <div>{row.original.total_tokens > 0 ? `${formatTokens(row.original.total_tokens)} tok` : "—"}</div>
            <div className="text-2xs text-muted-foreground">{formatBytes(row.original.bytes_in + row.original.bytes_out)}</div>
          </div>
        ),
      },
      {
        id: "actions",
        header: () => <span className="block text-right">追溯</span>,
        enableSorting: false,
        cell: ({ row }) =>
          onOpenTarget ? (
            <div className="flex justify-end gap-1.5">
              <Button size="sm" onClick={() => jumpToTarget(row.original.cluster, row.original.instance, "audit")}>
                审计
              </Button>
              {row.original.online && (
                <Button size="sm" onClick={() => jumpToTarget(row.original.cluster, row.original.instance, "overview")}>
                  进入
                </Button>
              )}
            </div>
          ) : null,
      },
    ],
    [jumpToTarget, onOpenTarget],
  )

  const userUsageColumns = useMemo<ColumnDef<PlatformMonitorData["by_user"][number], unknown>[]>(
    () => [
      {
        accessorKey: "user_name",
        header: ({ column }) => <DataTableColumnHeader column={column} title="账号" />,
        cell: ({ row }) => (
          <div className="flex items-center gap-2">
            <span className="font-medium text-foreground">{row.original.user_name}</span>
            {row.original.is_admin && <Badge variant="primary">admin</Badge>}
          </div>
        ),
      },
      {
        accessorKey: "total",
        header: ({ column }) => <DataTableColumnHeader column={column} title="调用 / 异常" />,
        cell: ({ row }) => (
          <span className="font-mono text-xs">
            {row.original.total} 次
            {row.original.failed > 0 && <span className="ml-1.5 text-destructive">异常 {row.original.failed}</span>}
          </span>
        ),
      },
      {
        accessorKey: "active_targets",
        header: ({ column }) => <DataTableColumnHeader column={column} title="目标 / 令牌" />,
        cell: ({ row }) => (
          <span className="font-mono text-xs text-muted-foreground">
            {row.original.active_targets} 目标 · {row.original.token_count} 令牌
          </span>
        ),
      },
      {
        accessorKey: "total_tokens",
        header: ({ column }) => <DataTableColumnHeader column={column} title="Token / 流量" />,
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <div>{row.original.total_tokens > 0 ? `${formatTokens(row.original.total_tokens)} tok` : "—"}</div>
            <div className="text-2xs text-muted-foreground">{formatBytes(row.original.bytes_in + row.original.bytes_out)}</div>
          </div>
        ),
      },
      {
        accessorKey: "last_active_at",
        header: ({ column }) => <DataTableColumnHeader column={column} title="最近活跃" />,
        cell: ({ row }) => <span className="text-xs text-muted-foreground">{fmtStamp(row.original.last_active_at)}</span>,
      },
    ],
    [],
  )

  return (
    <section aria-label="Agent 连接与用量" className="space-y-4">
      <PageHeader
        title="Agent 连接与用量"
        badge={
          <>
            <Badge variant="outline">隧道与控制面</Badge>
            <Badge variant={isAdmin ? "primary" : "outline"}>
              {isAdmin ? "全局视角" : "本人授权范围"}
            </Badge>
            {data && !versionInfo.consistent && (
              <Badge variant="warning">{versionInfo.headline}</Badge>
            )}
            {data && offlineTotalCount > 0 && (
              <Badge variant="warning">离线目标 {offlineTotalCount} 台</Badge>
            )}
            {data && severeFlappingCount > 0 ? (
              <Badge variant="warning" title="所选时窗内断开 ≥ 2 次或重连 ≥ 5 次的 Agent">
                频繁闪断 {severeFlappingCount} 台
              </Badge>
            ) : data && data.agent_summary.flapping_agents > 0 ? (
              <Badge variant="outline" title="所选时窗内存在低频重连（常见于升级或控制面重启）">
                时窗重连 {data.agent_summary.flapping_agents} 台
              </Badge>
            ) : null}
          </>
        }
        description="查看 Agent 隧道连接、版本一致、调用量、Token 消耗与执行异常（机器/容器/K8s 时序与告警在「机器资源」）。"
        actions={
          <>
            <Button size="sm" disabled={loading} onClick={() => setRevision((v) => v + 1)}>
              <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} />
              刷新
            </Button>
            {isAdmin && onDeployAgent && (
              <Button size="sm" variant="primary" onClick={onDeployAgent}>
                接入 Agent
              </Button>
            )}
          </>
        }
      />

      <FilterBar className="justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-xs text-muted-foreground">集群范围：</span>
          <Select
            aria-label="按集群筛选"
            scale="sm"
            className="w-48"
            value={cluster}
            disabled={!data && loading}
            onChange={(e) => selectCluster(e.target.value)}
          >
            <option value="">全部集群{data ? ` (${data.clusters.length})` : ""}</option>
            {cluster && data && !data.clusters.some((c) => c.name === cluster) && (
              <option value={cluster}>{cluster}</option>
            )}
            {data?.clusters.map((item) => (
              <option key={item.name} value={item.name}>
                {item.name}（在线 {item.online}/{item.total}）
              </option>
            ))}
          </Select>
        </div>
        <SegmentedControl
          ariaLabel="统计时间范围"
          value={range}
          options={PLATFORM_MONITOR_RANGES}
          onChange={setRange}
        />
      </FilterBar>

      {error && <StatusBanner tone="error">{error}</StatusBanner>}

      {!data && loading ? (
        <div role="status" className="space-y-4">
          <span className="sr-only">正在读取平台监控数据…</span>
          <Grid cols={2} smCols={3} lgCols={3} gap={3}>
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
          </Grid>
          <Skeleton className="h-52 w-full" />
        </div>
      ) : data ? (
        <>
          <Grid cols={2} smCols={3} lgCols={3} gap={3}>
            <MetricCard
              label="在线 Agent"
              value={data.agent_summary.online}
              icon={PlugIcon}
              tone={driftedOnlineCount > 0 || data.agent_summary.unenrolled_online > 0 || severeFlappingCount > 0 || (data.agent_summary.online === 0 && offlineTotalCount > 0) ? "warning" : "primary"}
              hint={
                driftedOnlineCount > 0
                  ? `版本漂移 ${driftedOnlineCount} · 离线目标 ${offlineTotalCount}`
                  : data.agent_summary.unenrolled_online > 0
                    ? `已注册 ${data.agent_summary.enrolled_online} · 未绑定凭证 ${data.agent_summary.unenrolled_online}`
                    : severeFlappingCount > 0
                      ? `离线目标 ${offlineTotalCount} · 频繁闪断 ${severeFlappingCount} 台`
                      : `离线目标 ${offlineTotalCount}（近期 ${data.agent_summary.recent_offline}） · 重连 ${data.agent_summary.flapping_agents} 台`
              }
            />
            <MetricCard
              label="执行中 / 排队"
              value={`${data.agent_summary.active_ops} / ${data.agent_summary.queued_ops}`}
              icon={RocketIcon}
              tone={data.agent_summary.queued_ops > 0 || data.agent_summary.busy > 0 ? "warning" : "default"}
              hint={`独占忙碌 ${data.agent_summary.busy} · 资源锁 ${data.agent_summary.resource_locks}`}
            />
            <MetricCard
              label="活跃会话"
              value={data.agent_summary.active_sessions}
              icon={UsersIcon}
              tone={data.agent_summary.active_sessions > 0 ? "primary" : "default"}
              hint={`脱离后台运行中 ${runningDetached}`}
            />
            <MetricCard
              label="时窗调用量"
              value={data.usage_summary.total}
              icon={ActivityIcon}
              tone="primary"
              hint={`活跃目标 ${data.usage_summary.active_targets} · 活跃账号 ${data.usage_summary.active_users}`}
            />
            <MetricCard
              label="大模型 Token"
              value={formatTokens(data.usage_summary.total_tokens)}
              icon={SparkIcon}
              tone={data.usage_summary.total_tokens > 0 ? "primary" : "default"}
              hint={`输入 ${formatTokens(data.usage_summary.input_tokens)} · 输出 ${formatTokens(data.usage_summary.output_tokens)} · ${data.usage_summary.active_models} 个模型`}
            />
            <MetricCard
              label="执行成功率"
              value={formatSuccessRate(data.usage_summary)}
              icon={HistoryIcon}
              tone={data.usage_summary.outcome_unknown > 0 || data.usage_summary.failed > 0 ? "warning" : "primary"}
              hint={
                data.usage_summary.outcome_unknown > 0
                  ? `结果未知 ${data.usage_summary.outcome_unknown} · 均耗 ${formatDurationMs(data.usage_summary.avg_duration_ms)}`
                  : `均耗 ${data.usage_summary.avg_duration_ms ? formatDurationMs(data.usage_summary.avg_duration_ms) : "—"} · 流量 ${formatBytes(data.usage_summary.bytes_in + data.usage_summary.bytes_out)}`
              }
            />
          </Grid>

          <PageTabs
            ariaLabel="Agent 连接与用量视图"
            value={tab}
            onChange={(next) => switchTab(next as MonitorTab)}
            items={[
              { id: "overview", label: "运行总览" },
              { id: "agents", label: `Agent 节点 (${activeAgentCount})` },
              { id: "usage", label: `使用排行 (${data.usage_summary.total})` },
              { id: "operations", label: `运行与异常 (${attentionCount})` },
            ]}
          />

          {tab === "overview" && (
            <Stack gap={4}>
              <div className="grid gap-4 lg:grid-cols-5">
                <Card className="lg:col-span-3">
                  <CardContent className="space-y-3 p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h2 className="text-base font-semibold text-foreground">
                          {trendMode === "load" && hasLoadSamples ? "正在执行与等待" : "调用与异常趋势"}
                        </h2>
                        <p className="text-xs text-muted-foreground">
                          {trendMode === "load" && hasLoadSamples
                            ? "按分钟水位采样统计各分桶最高在线 Agent、并发操作与排队等待数"
                            : `统计已排除升级观测轮询；出入总流量 ${formatBytes(data.usage_summary.bytes_in + data.usage_summary.bytes_out)}`}
                        </p>
                      </div>
                      <Inline gap={2} className="flex-wrap">
                        {data.usage_summary.outcome_unknown > 0 && (
                          <Badge variant="warning">含 {data.usage_summary.outcome_unknown} 条结果未知</Badge>
                        )}
                        {hasLoadSamples && (
                          <SegmentedControl
                            ariaLabel="趋势图指标"
                            value={trendMode}
                            onChange={setTrendMode}
                            options={[
                              { value: "calls", label: "调用量" },
                              { value: "load", label: "繁忙程度" },
                            ]}
                          />
                        )}
                      </Inline>
                    </div>
                    {trendMode === "load" && hasLoadSamples ? (
                      <LoadTrendChart buckets={data.load_trend} range={data.range} />
                    ) : (
                      <UsageTrendChart buckets={data.trend} range={data.range} />
                    )}
                  </CardContent>
                </Card>

                <Card className="lg:col-span-2">
                  <CardContent className="space-y-3 p-4">
                    <div className="flex items-center justify-between gap-2">
                      <h2 className="text-base font-semibold text-foreground">工具动作与模型分布</h2>
                      <span className="text-xs text-muted-foreground">共 {data.by_action.length} 类</span>
                    </div>
                    {!data.by_action.length ? (
                      <p className="py-6 text-center text-sm text-muted-foreground">所选时间范围内暂无调用记录</p>
                    ) : (
                      <ul className="space-y-2.5">
                        {data.by_action.slice(0, 5).map((item) => {
                          const share = data.usage_summary.total > 0
                            ? Math.round((item.total / data.usage_summary.total) * 100)
                            : 0
                          return (
                            <li key={item.action} className="space-y-1 text-sm">
                              <div className="flex items-center justify-between gap-2">
                                <span className="min-w-0 truncate">
                                  <span className="font-medium text-foreground">{formatActionLabel(item.action)}</span>{" "}
                                  <span className="font-mono text-2xs text-muted-foreground">{item.action}</span>
                                </span>
                                <span className="shrink-0 font-mono text-xs tabular-nums text-foreground">
                                  {item.total} <span className="text-muted-foreground">({share}%)</span>
                                </span>
                              </div>
                              <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                                <div
                                  className="h-full rounded-full bg-primary"
                                  style={{ width: `${Math.max(share, item.total > 0 ? 3 : 0)}%` }}
                                />
                              </div>
                              <div className="flex flex-wrap gap-3 text-2xs text-muted-foreground">
                                <span>平均 {formatDurationMs(item.avg_duration_ms)}</span>
                                {item.total_tokens > 0 && <span>Token {formatTokens(item.total_tokens)}</span>}
                                {item.failed > 0 && <span className="text-destructive">异常 {item.failed}</span>}
                              </div>
                            </li>
                          )
                        })}
                      </ul>
                    )}

                    {data.by_model.length > 0 && (
                      <div className="border-t pt-3">
                        <div className="mb-2 flex items-center justify-between text-xs text-muted-foreground">
                          <span className="font-medium text-foreground">大模型消耗</span>
                          <span>总计 {formatTokens(data.usage_summary.total_tokens)} Token</span>
                        </div>
                        <ul className="space-y-1.5 text-xs">
                          {data.by_model.slice(0, 3).map((m) => (
                            <li key={m.model} className="flex items-center justify-between gap-2">
                              <span className="truncate font-mono text-foreground">{m.model}</span>
                              <span className="shrink-0 font-mono text-muted-foreground">
                                {formatTokens(m.total_tokens)} <span className="text-2xs">({m.total} 次)</span>
                              </span>
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}
                  </CardContent>
                </Card>
              </div>

              <div className="grid gap-4 lg:grid-cols-2">
                <Card>
                  <CardContent className="space-y-3 p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h2 className="text-base font-semibold text-foreground">Agent 运行与版本状态</h2>
                        <p className="text-xs text-muted-foreground">{versionInfo.headline}</p>
                      </div>
                      <Inline gap={1} className="flex-wrap">
                        {driftedOnlineCount > 0 && (
                          <Button size="sm" variant="ghost" onClick={() => openAgentsWithFilter("drifted")}>
                            查看漂移 ({driftedOnlineCount})
                          </Button>
                        )}
                        {offlineTotalCount > 0 && (
                          <Button size="sm" variant="ghost" onClick={() => openAgentsWithFilter("offline")}>
                            查看离线 ({offlineTotalCount})
                          </Button>
                        )}
                        <Button size="sm" variant="ghost" onClick={() => openAgentsWithFilter("all")}>
                          查看全部节点
                        </Button>
                      </Inline>
                    </div>

                    {(versionInfo.baselineCommit || data.agent_summary.versions.length > 0) && (
                      <div className="flex flex-wrap gap-2">
                        {versionInfo.baselineCommit && (
                          <span
                            title={`Gateway 发布基线 ${versionInfo.baselineCommit}`}
                            className="inline-flex items-center gap-1.5 rounded-md border bg-background/60 px-2.5 py-1 text-xs"
                          >
                            <span className="text-muted-foreground">Gateway 基线</span>
                            <span className="font-mono text-foreground">
                              {formatVersionLabel(versionInfo.baselineCommit, data.agent_summary.gateway_release_version)}
                            </span>
                          </span>
                        )}
                        {data.agent_summary.versions.map((v) => {
                          const isDriftedVersion = isAgentVersionDrifted(
                            { activity: "online", release_commit: v.release_commit },
                            data.agent_summary,
                          )
                          const resolvedVer = v.release_version || versionLabelByCommit.get(v.release_commit)
                          return (
                            <span
                              key={v.release_commit || "unreported"}
                              title={v.release_commit || "Agent 未上报 releaseCommit"}
                              className="inline-flex items-center gap-1.5 rounded-md border bg-background/60 px-2.5 py-1 text-xs"
                            >
                              <span className="font-mono text-foreground">
                                {formatVersionLabel(v.release_commit, resolvedVer)}
                              </span>
                              <Badge variant={isDriftedVersion ? "warning" : versionInfo.baselineCommit ? "success" : "outline"}>
                                {v.count} 台{isDriftedVersion && v.release_commit ? " · 漂移" : ""}
                              </Badge>
                            </span>
                          )
                        })}
                      </div>
                    )}

                    {!data.agents.length ? (
                      <div className="rounded-md bg-muted/25 p-4 text-sm text-muted-foreground">
                        <p>{isAdmin ? "当前尚无已登记的 Agent 节点。" : "当前账号暂无获授权的 Agent 节点，请联系平台管理员开通目标授权。"}</p>
                        {isAdmin && onDeployAgent && (
                          <Button size="sm" variant="primary" className="mt-3" onClick={onDeployAgent}>
                            查看首次接入指南
                          </Button>
                        )}
                      </div>
                    ) : (
                      <div className="divide-y">
                        {data.agents.slice(0, 5).map((agent) => (
                          <div key={agent.key} className="flex flex-wrap items-center justify-between gap-2 py-2.5 text-sm">
                            <div className="min-w-0 space-y-0.5">
                              <div className="flex flex-wrap items-center gap-2">
                                <span className="font-mono font-medium text-foreground">{agent.key}</span>
                                {agentStateBadge(agent)}
                                {isAgentVersionDrifted(agent, data.agent_summary) && (
                                  <Badge
                                    variant="warning"
                                    title={
                                      versionInfo.baselineCommit
                                        ? `当前 ${formatVersionLabel(agent.release_commit, agent.release_version)}，与 Gateway 基线 ${formatVersionLabel(versionInfo.baselineCommit, data.agent_summary.gateway_release_version)} 不一致，可在平台管理「Agent 版本升级」对齐`
                                        : "相对在线主版本存在版本漂移或未上报版本"
                                    }
                                  >
                                    {agent.release_version && agent.release_version !== "dev" ? `漂移 ${agent.release_version}` : "版本漂移"}
                                  </Badge>
                                )}
                                {!agent.enrolled && agent.activity === "online" && (
                                  <Badge variant="warning">未绑定注册凭证</Badge>
                                )}
                                {renderChurnBadge(agent)}
                              </div>
                              <div className="flex flex-wrap gap-3 text-xs text-muted-foreground">
                                <span>并发 {agent.active_ops} / 排队 {agent.queued_ops}</span>
                                <span>会话 {agent.sessions.length}</span>
                                <span>最近联系 {fmtRelativeAge(agent.heartbeat_age_ms)}</span>
                                <span>调用 {agent.window_calls}</span>
                                {agent.window_tokens > 0 && <span>Token {formatTokens(agent.window_tokens)}</span>}
                              </div>
                            </div>
                            {(onOpenTarget || onOpenResourceMonitor) && (
                              <Button
                                size="sm"
                                onClick={() => {
                                  if (agent.activity !== "online" && onOpenResourceMonitor) {
                                    onOpenResourceMonitor(agent.key)
                                  } else {
                                    jumpToTarget(agent.cluster, agent.instance, agent.activity === "online" ? "overview" : "monitor")
                                  }
                                }}
                              >
                                {agent.activity === "online" ? "进入工作区" : "机器资源"}
                              </Button>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </CardContent>
                </Card>

                <Card>
                  <CardContent className="space-y-3 p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h2 className="text-base font-semibold text-foreground">近期异常与运行追踪</h2>
                        <p className="text-xs text-muted-foreground">
                          异常 {data.recent_issues.length}
                          {data.usage_summary.failed > data.recent_issues.length ? ` / 时窗共 ${data.usage_summary.failed}` : ""}
                          {" · "}正在执行 {data.running_ops.length} · 脱离后台 {runningDetached}
                        </p>
                      </div>
                      <Button size="sm" variant="ghost" onClick={() => setTab("operations")}>
                        查看全部记录
                      </Button>
                    </div>

                    {issuesSummaryText && (
                      <p className="border-b pb-2.5 text-xs font-medium text-warning">
                        {issuesSummaryText}
                      </p>
                    )}

                    {!data.recent_issues.length && !data.running_ops.length ? (
                      <p className="py-8 text-center text-sm text-muted-foreground">
                        当前没有执行中任务或未恢复异常记录
                      </p>
                    ) : (
                      <div className="space-y-4">
                        {data.recent_issues.length > 0 && (
                          <div className="space-y-1">
                            <div className="text-xs font-medium text-destructive">
                              近期异常（{data.recent_issues.length}）
                            </div>
                            <div className="divide-y">
                              {data.recent_issues.map((item) => {
                                const meta = describeAuditStatus(item.status)
                                const desc = describePlatformAuditItem(item)
                                return (
                                  <div key={item.id} className="space-y-1 py-2.5 text-sm">
                                    <div className="flex flex-wrap items-center justify-between gap-2">
                                      <div className="flex flex-wrap items-center gap-2">
                                        <Badge variant={meta.variant}>{meta.label}</Badge>
                                        <span className="font-medium text-foreground">{desc.headline}</span>
                                        {item.cluster && item.instance && (
                                          <span className="font-mono text-xs text-muted-foreground">
                                            {item.cluster}/{item.instance}
                                          </span>
                                        )}
                                      </div>
                                      <div className="flex items-center gap-2">
                                        <span className="text-2xs text-muted-foreground" title={fmtStamp(item.started_at)}>
                                          {fmtStamp(item.started_at)}
                                          {item.duration_ms !== undefined ? ` · ${formatDurationMs(item.duration_ms)}` : ""}
                                        </span>
                                        {onOpenTarget && item.cluster && item.instance && (
                                          <Button
                                            size="sm"
                                            variant="ghost"
                                            onClick={() => jumpToTarget(item.cluster!, item.instance!, "audit", item.correlation_id)}
                                          >
                                            审计回执
                                          </Button>
                                        )}
                                      </div>
                                    </div>
                                    {desc.reason && (
                                      <p className="text-xs text-destructive">{desc.reason}</p>
                                    )}
                                    {desc.technicalDetail && (
                                      <details className="text-2xs text-muted-foreground">
                                        <summary className="cursor-pointer select-none hover:text-foreground">查看原始诊断信息</summary>
                                        <p className="mt-1 break-words rounded bg-muted/40 p-2 font-mono">{desc.technicalDetail}</p>
                                      </details>
                                    )}
                                  </div>
                                )
                              })}
                            </div>
                          </div>
                        )}

                        {data.running_ops.length > 0 && (
                          <div className="space-y-1">
                            <div className="text-xs font-medium text-muted-foreground">
                              正在执行 / 待收口（{data.running_ops.length}）
                            </div>
                            <div className="divide-y">
                              {data.running_ops.map((item) => {
                                const meta = describeAuditStatus(item.status)
                                const desc = describePlatformAuditItem(item)
                                return (
                                  <div key={item.id} className="space-y-1 py-2.5 text-sm">
                                    <div className="flex flex-wrap items-center justify-between gap-2">
                                      <div className="flex flex-wrap items-center gap-2">
                                        <Badge variant={meta.variant}>{meta.label}</Badge>
                                        <span className="font-medium text-foreground">{desc.headline}</span>
                                        {item.cluster && item.instance && (
                                          <span className="font-mono text-xs text-muted-foreground">
                                            {item.cluster}/{item.instance}
                                          </span>
                                        )}
                                      </div>
                                      <div className="flex items-center gap-2">
                                        <span className="text-2xs text-muted-foreground" title={fmtStamp(item.started_at)}>
                                          {fmtStamp(item.started_at)}
                                        </span>
                                        {onOpenTarget && item.cluster && item.instance && (
                                          <Button
                                            size="sm"
                                            variant="ghost"
                                            onClick={() => jumpToTarget(item.cluster!, item.instance!, "audit", item.correlation_id)}
                                          >
                                            审计回执
                                          </Button>
                                        )}
                                      </div>
                                    </div>
                                    {desc.reason && (
                                      <p className="text-xs text-muted-foreground">{desc.reason}</p>
                                    )}
                                    {desc.technicalDetail && (
                                      <details className="text-2xs text-muted-foreground">
                                        <summary className="cursor-pointer select-none hover:text-foreground">查看原始参数</summary>
                                        <p className="mt-1 break-words rounded bg-muted/40 p-2 font-mono">{desc.technicalDetail}</p>
                                      </details>
                                    )}
                                  </div>
                                )
                              })}
                            </div>
                          </div>
                        )}
                      </div>
                    )}
                  </CardContent>
                </Card>
              </div>
            </Stack>
          )}

          {tab === "agents" && (
            <Stack gap={4}>
              <FilterBar className="justify-between">
                <Inline gap={2} className="flex-wrap">
                  <SegmentedControl
                    ariaLabel="实例显示范围"
                    value={visibility}
                    options={visibilityOptions}
                    onChange={(next) => {
                      setVisibility(next)
                      if (quickFilter !== "all") setQuickFilter("all")
                    }}
                  />
                  <SegmentedControl
                    ariaLabel="快捷状态筛选"
                    value={quickFilter}
                    options={[
                      { value: "all", label: "全部" },
                      { value: "drifted", label: `版本漂移 (${driftedOnlineCount})` },
                      { value: "offline", label: `离线 (${offlineTotalCount})` },
                    ]}
                    onChange={setQuickFilter}
                  />
                  <Input
                    type="search"
                    scale="sm"
                    aria-label="搜索 Agent"
                    placeholder="搜索 cluster/instance、地址、会话或 commit"
                    value={agentQuery}
                    onChange={(e) => setAgentQuery(e.target.value)}
                    className="w-full sm:w-72"
                  />
                </Inline>
                <Inline gap={2} className="flex-wrap text-xs text-muted-foreground">
                  {versionInfo.baselineCommit && (
                    <span className="font-mono" title={versionInfo.baselineCommit}>
                      Gateway 基线 {formatVersionLabel(versionInfo.baselineCommit, data.agent_summary.gateway_release_version)}
                    </span>
                  )}
                  {isAdmin && onOpenAdminInstances && (
                    <Button
                      type="button"
                      size="sm"
                      variant="link"
                      className="h-auto p-0 text-xs"
                      onClick={onOpenAdminInstances}
                    >
                      打开实例归档管理
                    </Button>
                  )}
                </Inline>
              </FilterBar>

              <Card>
                <CardContent className="p-4">
                  <Table className="min-w-full">
                      <TableHeader>
                        <TableRow>
                          <TableHead>状态与注册</TableHead>
                          <TableHead>目标 Agent</TableHead>
                          <TableHead>版本提交</TableHead>
                          <TableHead>并发 / 队列 / 锁</TableHead>
                          <TableHead>在线状态</TableHead>
                          <TableHead>调用与 Token ({data.range})</TableHead>
                          <TableHead className="text-right">操作</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {filteredAgents.map((agent) => {
                          const probe = probes[agent.key]
                          const staleHeartbeat = agent.activity === "online" && (agent.heartbeat_age_ms ?? 0) > 90_000
                          const drifted = isAgentVersionDrifted(agent, data.agent_summary)
                          const driftTitle = versionInfo.baselineCommit
                            ? `当前 ${formatVersionLabel(agent.release_commit, agent.release_version)}，相对 Gateway 基线 ${formatVersionLabel(versionInfo.baselineCommit, data.agent_summary.gateway_release_version)} 存在版本漂移`
                            : "相对在线主版本存在版本漂移或未上报版本"
                          return (
                            <Fragment key={agent.key}>
                              <TableRow className={agent.activity === "history" || agent.activity === "archived" ? "opacity-65" : undefined}>
                                <TableCell>
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    {agentStateBadge(agent)}
                                    {agent.enrolled ? (
                                      <Badge variant="outline">已注册</Badge>
                                    ) : agent.activity === "online" ? (
                                      <Badge variant="warning">开放接入</Badge>
                                    ) : null}
                                    {renderChurnBadge(agent)}
                                  </div>
                                  {agent.busy_reason && (
                                    <div className="mt-1 text-2xs text-warning">{busyReasonText(agent.busy_reason)}</div>
                                  )}
                                </TableCell>
                                <TableCell>
                                  <button
                                    type="button"
                                    className="cursor-pointer text-left font-mono font-medium text-foreground underline-offset-4 hover:underline"
                                    onClick={() => setDetailAgentKey(agent.key)}
                                  >
                                    {agent.key}
                                  </button>
                                  <div className="font-mono text-2xs text-muted-foreground">{agent.remote || "—"}</div>
                                </TableCell>
                                <TableCell>
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    {agent.release_version && agent.release_version !== "dev" ? (
                                      <Badge variant="outline" className="font-mono">
                                        {agent.release_version}
                                      </Badge>
                                    ) : null}
                                    {agent.release_commit ? (
                                      <span className="font-mono text-xs text-foreground" title={agent.release_commit}>
                                        {agent.release_commit.slice(0, 8)}
                                      </span>
                                    ) : (
                                      <span className="text-xs text-muted-foreground">
                                        {agent.activity === "online" ? "未上报" : "—"}
                                      </span>
                                    )}
                                    {drifted && (
                                      <Badge variant="warning" title={driftTitle}>
                                        版本漂移
                                      </Badge>
                                    )}
                                  </div>
                                  {agent.activity !== "online" && agent.release_commit && (
                                    <span className="block text-2xs text-muted-foreground">最后上报</span>
                                  )}
                                </TableCell>
                                <TableCell>
                                  <div className="font-mono text-xs">
                                    执行 <span className={agent.active_ops > 0 ? "text-primary" : "text-foreground"}>{agent.active_ops}</span>
                                    {" · "}排队 <span className={agent.queued_ops > 0 ? "text-warning" : "text-foreground"}>{agent.queued_ops}</span>
                                    {" · "}会话 {agent.sessions.length}
                                  </div>
                                  {agent.resources.length > 0 && (
                                    <div className="mt-1 truncate font-mono text-2xs text-muted-foreground" title={agent.resources.join(", ")}>
                                      锁：{agent.resources.slice(0, 2).join(", ")}{agent.resources.length > 2 ? ` +${agent.resources.length - 2}` : ""}
                                    </div>
                                  )}
                                </TableCell>
                                <TableCell className="text-xs">
                                  <div className={staleHeartbeat ? "text-warning" : "text-foreground"}>
                                    心跳 {fmtRelativeAge(agent.heartbeat_age_ms)}
                                  </div>
                                  <div className="text-2xs text-muted-foreground">
                                    {agent.activity === "online"
                                      ? `已连接 ${fmtConnectedSpan(agent.connected_at)}`
                                      : `最后在线 ${fmtStamp(agent.last_seen)}`}
                                  </div>
                                  {(agent.window_connects > 0 || agent.window_disconnects > 0) && (
                                    <div className="font-mono text-2xs text-muted-foreground">
                                      上线 {agent.window_connects} · 离线 {agent.window_disconnects}
                                    </div>
                                  )}
                                </TableCell>
                                <TableCell className="text-xs">
                                  <div className="font-mono text-foreground">
                                    {agent.window_calls} 次
                                    {agent.window_failed > 0 && (
                                      <span className="ml-1.5 text-destructive">异常 {agent.window_failed}</span>
                                    )}
                                  </div>
                                  <div className="font-mono text-2xs text-muted-foreground">
                                    {agent.window_tokens > 0 ? `${formatTokens(agent.window_tokens)} tok · ` : ""}
                                    {formatBytes(agent.window_bytes_in + agent.window_bytes_out)}
                                  </div>
                                </TableCell>
                                <TableCell className="text-right">
                                  <div className="inline-flex flex-wrap justify-end gap-1.5">
                                    <Button
                                      size="sm"
                                      variant="ghost"
                                      onClick={() => setDetailAgentKey(agent.key)}
                                    >
                                      详情
                                    </Button>
                                    {agent.activity === "online" && (
                                      <Button
                                        size="sm"
                                        disabled={probe?.loading}
                                        onClick={() => void probeAdmission(agent)}
                                      >
                                        {probe?.loading ? "读取中…" : "准入队列"}
                                      </Button>
                                    )}
                                    {(onOpenResourceMonitor || onOpenTarget) && (
                                      <>
                                        {onOpenResourceMonitor && (
                                          <Button
                                            size="sm"
                                            onClick={() => onOpenResourceMonitor(agent.key)}
                                          >
                                            机器监控
                                          </Button>
                                        )}
                                        {onOpenTarget && (
                                          <Button
                                            size="sm"
                                            onClick={() => jumpToTarget(agent.cluster, agent.instance, "audit")}
                                          >
                                            审计
                                          </Button>
                                        )}
                                        {onOpenTarget && agent.activity === "online" && (
                                          <Button
                                            size="sm"
                                            variant="primary"
                                            onClick={() => jumpToTarget(agent.cluster, agent.instance, "overview")}
                                          >
                                            进入工作区
                                          </Button>
                                        )}
                                      </>
                                    )}
                                  </div>
                                </TableCell>
                              </TableRow>
                              {probe && !probe.loading && (
                                <TableRow className="bg-muted/30">
                                  <TableCell colSpan={7}>
                                    {probe.error ? (
                                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-destructive">
                                        <span>读取 do-agent 准入状态失败：{probe.error}</span>
                                        <Button size="sm" variant="ghost" onClick={() => setProbes((p) => { const next = { ...p }; delete next[agent.key]; return next })}>
                                          收起
                                        </Button>
                                      </div>
                                    ) : probe.snapshot ? (
                                      <div className="space-y-2 text-xs">
                                        <div className="flex flex-wrap items-center justify-between gap-2">
                                          <div className="flex flex-wrap items-center gap-3 font-mono">
                                            <span>do-agent 准入名额：<strong className="text-foreground">{probe.snapshot.inUse} / {probe.snapshot.limit}</strong>（可用 {probe.snapshot.available}）</span>
                                            <span>占用 Turn：{probe.snapshot.holders}</span>
                                            <span className={probe.snapshot.queues > 0 ? "text-warning" : undefined}>排队会话：{probe.snapshot.queues}</span>
                                          </div>
                                          <Button size="sm" variant="ghost" onClick={() => setProbes((p) => { const next = { ...p }; delete next[agent.key]; return next })}>
                                            收起
                                          </Button>
                                        </div>
                                        <details className="text-2xs text-muted-foreground">
                                          <summary className="cursor-pointer">查看原始准入快照 JSON</summary>
                                          <pre className="mt-1.5 max-h-40 overflow-auto rounded-md bg-muted/35 p-2 font-mono text-foreground">
                                            {probe.snapshot.raw}
                                          </pre>
                                        </details>
                                      </div>
                                    ) : (
                                      <pre className="max-h-36 overflow-auto font-mono text-xs text-foreground">{probe.raw || "无返回内容"}</pre>
                                    )}
                                  </TableCell>
                                </TableRow>
                              )}
                            </Fragment>
                          )
                        })}
                        {!filteredAgents.length && (
                          <TableRow>
                            <TableCell colSpan={7} className="py-8 text-center text-sm text-muted-foreground">
                              没有匹配当前筛选条件的 Agent 节点
                            </TableCell>
                          </TableRow>
                        )}
                      </TableBody>
                    </Table>
                </CardContent>
              </Card>

              <PageSection
                title={`Agent 上下线事件（${data.connection_events.length}）`}
                description="所选时间窗口内持久化的隧道连接与断开记录，用于排查频繁重连或版本切换"
              >
                {!data.connection_events.length ? (
                  <EmptyState title="所选时间范围内无上下线状态变化记录" />
                ) : (
                  <DataTable
                    columns={connectionEventColumns}
                    data={data.connection_events}
                    getRowId={(ev) => String(ev.id)}
                    paginate={data.connection_events.length > 20}
                    initialPageSize={20}
                  />
                )}
              </PageSection>
            </Stack>
          )}

          {tab === "usage" && (
            <Stack gap={4}>
              <div className="grid gap-4 lg:grid-cols-2">
                <PageSection
                  title="目标 Agent 使用与异常排行"
                  description="按所选时间窗内调用次数与异常数排序（前 20）"
                >
                  <DataTable
                    columns={targetUsageColumns}
                    data={data.by_target}
                    getRowId={(row) => row.key}
                    empty="所选范围内暂无目标调用记录"
                  />
                </PageSection>

                <PageSection
                  title="账号与令牌使用排行"
                  description={isAdmin ? "统计各账号调用次数、覆盖目标数、令牌数与大模型 Token" : "普通账号仅展示本人及自有凭据范围内的调用统计"}
                >
                  <DataTable
                    columns={userUsageColumns}
                    data={data.by_user}
                    getRowId={(user) => String(user.user_id)}
                    empty="所选范围内暂无账号活动记录"
                  />
                </PageSection>
              </div>

              <div className="grid gap-4 lg:grid-cols-2">
                <Card>
                  <CardContent className="space-y-3 p-4">
                    <h2 className="text-base font-semibold text-foreground">大模型 Token 消耗明细</h2>
                      <Table className="min-w-full">
                        <TableHeader>
                          <TableRow>
                            <TableHead>模型标识</TableHead>
                            <TableHead>调用轮次</TableHead>
                            <TableHead>输入 Token</TableHead>
                            <TableHead>输出 Token</TableHead>
                            <TableHead>总 Token</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {data.by_model.map((m) => (
                            <TableRow key={m.model}>
                              <TableCell className="font-mono text-xs font-medium text-foreground">{m.model}</TableCell>
                              <TableCell className="font-mono text-xs">{m.total}</TableCell>
                              <TableCell className="font-mono text-xs text-muted-foreground">{formatTokens(m.input_tokens)}</TableCell>
                              <TableCell className="font-mono text-xs text-muted-foreground">{formatTokens(m.output_tokens)}</TableCell>
                              <TableCell className="font-mono text-xs font-semibold text-foreground">{formatTokens(m.total_tokens)}</TableCell>
                            </TableRow>
                          ))}
                          {!data.by_model.length && (
                            <TableRow>
                              <TableCell colSpan={5} className="py-8 text-center text-sm text-muted-foreground">
                                所选时间窗内暂无大模型 Token 消耗记录
                              </TableCell>
                            </TableRow>
                          )}
                        </TableBody>
                      </Table>
                  </CardContent>
                </Card>

                <Card>
                  <CardContent className="space-y-3 p-4">
                    <h2 className="text-base font-semibold text-foreground">动作调用明细</h2>
                      <Table className="min-w-full">
                        <TableHeader>
                          <TableRow>
                            <TableHead>动作名称</TableHead>
                            <TableHead>总调用</TableHead>
                            <TableHead>成功 / 异常</TableHead>
                            <TableHead>平均耗时</TableHead>
                            <TableHead>流量 / Token</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {data.by_action.map((act) => (
                            <TableRow key={act.action}>
                              <TableCell>
                                <span className="font-medium text-foreground">{formatActionLabel(act.action)}</span>{" "}
                                <span className="font-mono text-2xs text-muted-foreground">{act.action}</span>
                              </TableCell>
                              <TableCell className="font-mono text-xs">{act.total}</TableCell>
                              <TableCell className="font-mono text-xs">
                                <span className="text-success">{act.success}</span>
                                {" / "}
                                <span className={act.failed > 0 ? "text-destructive" : "text-muted-foreground"}>{act.failed}</span>
                              </TableCell>
                              <TableCell className="font-mono text-xs">{formatDurationMs(act.avg_duration_ms)}</TableCell>
                              <TableCell className="font-mono text-xs text-muted-foreground">
                                {formatBytes(act.bytes_in + act.bytes_out)}
                                {act.total_tokens > 0 ? ` · ${formatTokens(act.total_tokens)} tok` : ""}
                              </TableCell>
                            </TableRow>
                          ))}
                          {!data.by_action.length && (
                            <TableRow>
                              <TableCell colSpan={5} className="py-8 text-center text-sm text-muted-foreground">
                                暂无动作统计数据
                              </TableCell>
                            </TableRow>
                          )}
                        </TableBody>
                      </Table>
                  </CardContent>
                </Card>
              </div>
            </Stack>
          )}

          {tab === "operations" && (
            <Stack gap={4}>
              <Card>
                <CardContent className="space-y-3 p-4">
                  <div>
                    <h2 className="text-base font-semibold text-foreground">正在执行的操作（{data.running_ops.length}）</h2>
                    <p className="text-xs text-muted-foreground">Gateway 当前尚未收到终态回执的实时调用</p>
                  </div>
                  <AuditItemsTable
                    items={data.running_ops}
                    emptyText="当前没有正在执行的实时操作"
                    onOpenTarget={onOpenTarget ? jumpToTarget : undefined}
                  />
                </CardContent>
              </Card>

              <Card>
                <CardContent className="space-y-3 p-4">
                  <div>
                    <h2 className="text-base font-semibold text-foreground">后台任务异常摘要（{data.detached_tasks.length}）</h2>
                    <p className="text-xs text-muted-foreground">
                      这里保留每一条脱离后台任务的状态、目标与命令上下文。任务台账与继续排障在「自动化」，审计明细在目标「审计记录」。
                    </p>
                  </div>
                  <DetachedTasksTable
                    items={data.detached_tasks}
                    onOpenTarget={onOpenTarget ? jumpToTarget : undefined}
                  />
                </CardContent>
              </Card>

              <Card>
                <CardContent className="space-y-3 p-4">
                  <div>
                    <h2 className="text-base font-semibold text-foreground">近期异常与结果未知（{data.recent_issues.length}）</h2>
                    <p className="text-xs text-muted-foreground">
                      「结果未知」表示网络或隧道在终态回执前中断，请先进入目标或审计核对实际状态，切勿盲目重复提交变更
                    </p>
                  </div>
                  <AuditItemsTable
                    items={data.recent_issues}
                    emptyText="所选时间范围内没有失败、阻断或结果未知事件"
                    showError
                    onOpenTarget={onOpenTarget ? jumpToTarget : undefined}
                  />
                </CardContent>
              </Card>
            </Stack>
          )}
        </>
      ) : null}

      <Sheet
        open={Boolean(detailAgent)}
        onOpenChange={(open) => {
          if (!open) setDetailAgentKey("")
        }}
      >
        <SheetContent side="right" className="max-w-lg overflow-y-auto p-5">
          {detailAgent && (
            <Stack gap={4}>
              <SheetHeader>
                <SheetTitle className="font-mono">{detailAgent.key}</SheetTitle>
                <SheetDescription>
                  Agent 隧道与控制面状态（主机/容器/K8s 资源指标在「机器资源」）
                </SheetDescription>
              </SheetHeader>

              <div className="flex flex-wrap items-center gap-1.5">
                {agentStateBadge(detailAgent)}
                {renderChurnBadge(detailAgent)}
                {data && isAgentVersionDrifted(detailAgent, data.agent_summary) && (
                  <Badge variant="warning">版本漂移</Badge>
                )}
                {(detailAgent.release_commit || detailAgent.release_version) && (
                  <Badge variant="outline" className="font-mono">
                    {formatVersionLabel(detailAgent.release_commit, detailAgent.release_version)}
                  </Badge>
                )}
              </div>

              <div className="grid grid-cols-2 gap-3 border-y py-3 text-xs">
                <div>
                  <div className="text-muted-foreground">隧道地址</div>
                  <div className="mt-0.5 font-mono text-foreground">{detailAgent.remote || "—"}</div>
                </div>
                <div>
                  <div className="text-muted-foreground">心跳 / 连接</div>
                  <div className="mt-0.5 font-mono text-foreground">
                    {fmtRelativeAge(detailAgent.heartbeat_age_ms)}
                    {detailAgent.activity === "online"
                      ? ` · 已连 ${fmtConnectedSpan(detailAgent.connected_at)}`
                      : ` · 最后在线 ${fmtStamp(detailAgent.last_seen)}`}
                  </div>
                </div>
                <div>
                  <div className="text-muted-foreground">执行与会话</div>
                  <div className="mt-0.5 font-mono text-foreground">
                    执行 {detailAgent.active_ops} · 排队 {detailAgent.queued_ops} · 会话 {detailAgent.sessions.length}
                  </div>
                </div>
                <div>
                  <div className="text-muted-foreground">时窗调用与 Token</div>
                  <div className="mt-0.5 font-mono text-foreground">
                    {detailAgent.window_calls} 次（异常 {detailAgent.window_failed}）
                    {detailAgent.window_tokens > 0 ? ` · ${formatTokens(detailAgent.window_tokens)} tok` : ""}
                  </div>
                </div>
              </div>

              <div className="flex flex-wrap gap-2">
                {onOpenResourceMonitor && (
                  <Button
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      const key = detailAgent.key
                      setDetailAgentKey("")
                      onOpenResourceMonitor(key)
                    }}
                  >
                    查看机器监控
                  </Button>
                )}
                {onOpenTarget && detailAgent.activity === "online" && (
                  <Button
                    size="sm"
                    onClick={() => {
                      const { cluster: c, instance: i } = detailAgent
                      setDetailAgentKey("")
                      jumpToTarget(c, i, "overview")
                    }}
                  >
                    进入工作区
                  </Button>
                )}
                {onOpenTarget && (
                  <Button
                    size="sm"
                    onClick={() => {
                      const { cluster: c, instance: i } = detailAgent
                      setDetailAgentKey("")
                      jumpToTarget(c, i, "audit")
                    }}
                  >
                    审计记录
                  </Button>
                )}
              </div>

              <div className="space-y-2">
                <h3 className="text-sm font-semibold text-foreground">
                  连接时间线（{detailEvents.length}）
                </h3>
                {!detailEvents.length ? (
                  <p className="text-xs text-muted-foreground">当前时间窗内无上下线变化记录。</p>
                ) : (
                  <ul className="divide-y border-t text-xs">
                    {detailEvents.slice(0, 10).map((ev) => (
                      <li key={ev.id} className="flex items-center justify-between gap-2 py-2">
                        <div className="flex items-center gap-2">
                          <Badge variant={ev.event === "online" ? "success" : "warning"}>
                            {ev.event === "online" ? "上线" : "断开"}
                          </Badge>
                          <span className="font-mono text-muted-foreground">{ev.remote || "—"}</span>
                        </div>
                        <span className="font-mono text-2xs text-muted-foreground">{fmtStamp(ev.occurred_at)}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>

              <div className="space-y-2">
                <h3 className="text-sm font-semibold text-foreground">
                  近期执行异常（{detailIssues.length}）
                </h3>
                {!detailIssues.length ? (
                  <p className="text-xs text-muted-foreground">当前时间窗内无异常调用记录。</p>
                ) : (
                  <ul className="divide-y border-t text-xs">
                    {detailIssues.slice(0, 10).map((item) => {
                      const meta = describeAuditStatus(item.status)
                      return (
                        <li key={item.id} className="space-y-1 py-2">
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5">
                              <Badge variant={meta.variant}>{meta.label}</Badge>
                              <span className="font-medium text-foreground">{formatActionLabel(item.action)}</span>
                            </div>
                            <span className="font-mono text-2xs text-muted-foreground">{fmtStamp(item.started_at)}</span>
                          </div>
                          {item.error && (
                            <p className="break-words font-mono text-2xs text-destructive">{item.error}</p>
                          )}
                        </li>
                      )
                    })}
                  </ul>
                )}
              </div>
            </Stack>
          )}
        </SheetContent>
      </Sheet>
    </section>
  )
}

function AuditItemsTable({
  items,
  emptyText,
  showError = false,
  onOpenTarget,
}: {
  items: PlatformAuditItem[]
  emptyText: string
  showError?: boolean
  onOpenTarget?: (cluster: string, instance: string, tab: TargetTab, operationId?: string) => void
}) {
  if (!items.length) {
    return <p className="py-6 text-center text-sm text-muted-foreground">{emptyText}</p>
  }
  return (
      <Table className="min-w-full">
        <TableHeader>
          <TableRow>
            <TableHead>状态 / 动作</TableHead>
            <TableHead>目标与会话</TableHead>
            <TableHead>发起账号</TableHead>
            <TableHead>命令或摘要</TableHead>
            <TableHead>时间 / 耗时</TableHead>
            <TableHead className="text-right">操作</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {items.map((item) => {
            const meta = describeAuditStatus(item.status)
            const desc = describePlatformAuditItem(item)
            return (
              <TableRow key={item.id}>
                <TableCell>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant={meta.variant}>{meta.label}</Badge>
                    <span className="text-xs font-medium text-foreground">{formatActionLabel(item.action)}</span>
                  </div>
                  <div className="mt-1 font-mono text-2xs text-muted-foreground">
                    #{item.id}
                    {item.total_tokens ? ` · ${formatTokens(item.total_tokens)} tok` : ""}
                  </div>
                </TableCell>
                <TableCell>
                  <div className="font-mono text-xs text-foreground">
                    {item.cluster && item.instance ? `${item.cluster}/${item.instance}` : "平台资源"}
                  </div>
                  {item.session && <div className="font-mono text-2xs text-muted-foreground">{item.session}</div>}
                </TableCell>
                <TableCell className="text-xs text-foreground">{item.user_name || item.user_id || "—"}</TableCell>
                <TableCell className="max-w-md">
                  <div className="text-xs font-medium text-foreground">{desc.headline}</div>
                  {item.model && (
                    <div className="mt-0.5 font-mono text-2xs text-muted-foreground">模型 {item.model}</div>
                  )}
                  {showError && desc.reason && (
                    <div className="mt-1 text-2xs text-destructive">{desc.reason}</div>
                  )}
                  {!showError && desc.reason && (
                    <div className="mt-1 text-2xs text-muted-foreground">{desc.reason}</div>
                  )}
                  {desc.technicalDetail && (
                    <details className="mt-1 text-2xs text-muted-foreground">
                      <summary className="cursor-pointer select-none hover:text-foreground">查看原始参数</summary>
                      <div className="mt-1 break-words rounded bg-muted/40 p-1.5 font-mono">{desc.technicalDetail}</div>
                    </details>
                  )}
                  {item.correlation_id && (
                    <div className="mt-0.5 font-mono text-2xs text-muted-foreground">操作 {item.correlation_id}</div>
                  )}
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  <div>{fmtStamp(item.started_at)}</div>
                  <div className="font-mono text-2xs">{formatDurationMs(item.duration_ms)}</div>
                </TableCell>
                <TableCell className="text-right">
                  {onOpenTarget && item.cluster && item.instance && (
                    <div className="inline-flex gap-1.5">
                      <Button
                        size="sm"
                        onClick={() => onOpenTarget(item.cluster!, item.instance!, "audit", item.correlation_id)}
                      >
                        {item.correlation_id ? "追踪操作" : "查审计"}
                      </Button>
                    </div>
                  )}
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
  )
}

function DetachedTasksTable({
  items,
  onOpenTarget,
}: {
  items: PlatformDetachedTaskItem[]
  onOpenTarget?: (cluster: string, instance: string, tab: TargetTab, operationId?: string) => void
}) {
  if (!items.length) {
    return <p className="py-6 text-center text-sm text-muted-foreground">当前没有脱离后台任务</p>
  }
  return (
      <Table className="min-w-full">
        <TableHeader>
          <TableRow>
            <TableHead>状态</TableHead>
            <TableHead>目标 / 会话</TableHead>
            <TableHead>账号</TableHead>
            <TableHead>任务与命令摘要</TableHead>
            <TableHead>启动时间</TableHead>
            <TableHead className="text-right">操作</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {items.map((task) => {
            const meta = describeAuditStatus(task.status)
            const canOpenTaskTab = task.is_own !== false
            return (
              <TableRow key={task.audit_id}>
                <TableCell>
                  <Badge variant={meta.variant}>{meta.label}</Badge>
                  {task.cancel_requested && task.status === "running" && (
                    <div className="mt-1 text-2xs text-warning">正在请求停止</div>
                  )}
                </TableCell>
                <TableCell>
                  <div className="font-mono text-xs text-foreground">{task.cluster}/{task.instance}</div>
                  <div className="font-mono text-2xs text-muted-foreground">{task.session}</div>
                </TableCell>
                <TableCell className="text-xs text-foreground">{task.user_name || task.user_id || "—"}</TableCell>
                <TableCell className="max-w-md">
                  <div className="break-words font-mono text-xs text-foreground">{task.command_summary}</div>
                  <div className="mt-0.5 font-mono text-2xs text-muted-foreground">
                    audit #{task.audit_id}{task.task_id ? ` · ${task.task_id}` : ""}
                  </div>
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">{fmtStamp(task.started_at)}</TableCell>
                <TableCell className="text-right">
                  {onOpenTarget && (
                    <Button
                      size="sm"
                      onClick={() => onOpenTarget(task.cluster, task.instance, canOpenTaskTab ? "tasks" : "audit")}
                    >
                      {canOpenTaskTab ? "前往自动化" : "查审计"}
                    </Button>
                  )}
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
  )
}
