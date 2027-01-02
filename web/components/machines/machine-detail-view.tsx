"use client"

import { copyToClipboard } from "@/lib/core/clipboard"
import { useCallback, useEffect, useMemo, useState } from "react"
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  Check,
  Copy,
  Cpu,
  ExternalLink,
  FolderOpen,
  HardDrive,
  KeyRound,
  Layers,
  MemoryStick,
  MoreHorizontal,
  RefreshCw,
  Server,
  ShieldAlert,
  Sparkles,
  Terminal as TerminalIcon,
} from "lucide-react"
import { fetchAudit, type AuditEvent, type Session, type Target } from "@/lib/core/client"
import { fetchSystems } from "@/lib/assets/assets"
import { formatMachineCreatedDetail } from "@/lib/machines/machine-detail"
import {
  classifyMachineHealth,
  formatGiBUsage,
} from "@/lib/machines/machine-resource-summary"
import { canShowMachineSSHActions } from "@/lib/machines/machine-ssh"
import {
  describeMonitorStatus,
  fetchMonitorResourceHistory,
  fetchMonitorRunDetail,
  fetchMonitorRuns,
  type MonitorHistoryData,
  type MonitorRange,
  type MonitorResourceSnapshot,
  type MonitorRunRecord,
} from "@/lib/monitor/monitor-engine"
import { normalizeSuggestedTags } from "@/lib/machines/machine-tag-discovery"
import { MachineTagSyncCard } from "./machine-tag-sync-card"
import {
  detectMachineOsRisk,
  filterMachineAuditEvents,
  formatMachineRelativeTime,
  formatMachineTimestamp,
  formatUptime,
  matchRelatedBusinessSystems,
  parseMachineTags,
  parseTopProcessEntries,
  type BusinessSystemSummary,
} from "@/lib/machines/machine-detail"
import type { MachinePage, RenderAssetTargetAction } from "../assets/asset-inventory-panel"
import { AssetNodeLinks } from "../assets/asset-node-links"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  SegmentedControl,
  Skeleton,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../ui"

export interface MachineDetailItem {
  asset_id: string
  name: string
  kind: "physical" | "vm"
  address: string
  cpu_count?: number | null
  memory_gib?: number | null
  disk_gib?: number | null
  host_asset_id?: string
  cluster?: string
  instance?: string
  created_at?: string
  last_seen?: string
  last_sample_ms?: number
  tags?: string[]
  revision: number
  ssh_credential?: {
    credential_id: string
    credential_name: string
    credential_state: string
    ssh_port: number
    username?: string
  }
}

export interface MachineDetailSSHVerifyResult {
  asset_id: string
  status: "ok" | "error"
  error_code?: string
  message?: string
  hostname?: string
  os?: string
  duration_ms: number
}

type DetailTab = "overview" | "monitor" | "access" | "audit"

const DETAIL_TABS: readonly { value: DetailTab; label: string }[] = [
  { value: "overview", label: "概览与业务归属" },
  { value: "monitor", label: "监控与进程" },
  { value: "access", label: "连接与凭据" },
  { value: "audit", label: "巡检与审计" },
]

const HISTORY_RANGES: readonly { value: MonitorRange; label: string }[] = [
  { value: "6h", label: "6 小时" },
  { value: "24h", label: "24 小时" },
  { value: "7d", label: "7 天" },
]

function barToneClass(pct: number | null | undefined): string {
  if (pct == null || !Number.isFinite(pct)) return "bg-muted-foreground/30"
  if (pct >= 90) return "bg-destructive"
  if (pct >= 80) return "bg-warning"
  return "bg-primary"
}

function pctToneClass(pct: number | null | undefined): string {
  if (pct == null || !Number.isFinite(pct)) return "text-muted-foreground"
  if (pct >= 90) return "text-destructive"
  if (pct >= 80) return "text-warning"
  return "text-foreground"
}

function healthBadgeVariant(level: string): "success" | "warning" | "danger" | "outline" {
  if (level === "critical" || level === "offline") return "danger"
  if (level === "warning") return "warning"
  if (level === "healthy") return "success"
  return "outline"
}

function MiniTrendChart({
  title,
  points,
  accessor,
  colorClass,
}: {
  title: string
  points: readonly MonitorResourceSnapshot[]
  accessor: (p: MonitorResourceSnapshot) => number | null | undefined
  colorClass: string
}) {
  const values = points
    .map((p) => accessor(p))
    .filter((v): v is number => v != null && Number.isFinite(v))

  if (values.length < 2) {
    return (
      <div className="space-y-1.5 rounded-lg bg-muted/20 p-3">
        <div className="flex items-center justify-between text-xs">
          <span className="font-medium text-foreground">{title}</span>
          <span className="text-muted-foreground">暂无趋势点</span>
        </div>
        <p className="text-2xs text-muted-foreground">至少需要 2 次周期采样后生成趋势曲线。</p>
      </div>
    )
  }

  const max = Math.max(100, ...values)
  const latest = values[values.length - 1]
  const peak = Math.max(...values)
  const avg = values.reduce((acc, v) => acc + v, 0) / values.length

  const width = 240
  const height = 56
  const coords = values.map((val, idx) => {
    const x = (idx / Math.max(1, values.length - 1)) * width
    const y = height - Math.min(1, Math.max(0, val / max)) * (height - 6) - 3
    return `${x.toFixed(1)},${y.toFixed(1)}`
  })
  const polyline = coords.join(" ")

  return (
    <div className="space-y-2 rounded-lg bg-muted/20 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
        <span className="font-medium text-foreground">{title}</span>
        <span className="font-mono text-foreground">{latest.toFixed(1)}%</span>
      </div>
      <svg viewBox={`0 0 ${width} ${height}`} className={`h-14 w-full ${colorClass}`} role="img" aria-label={`${title} 趋势图`}>
        <polyline
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          strokeLinejoin="round"
          strokeLinecap="round"
          points={polyline}
        />
      </svg>
      <div className="flex items-center justify-between text-2xs text-muted-foreground">
        <span>均值 {avg.toFixed(1)}%</span>
        <span>峰值 {peak.toFixed(1)}%</span>
        <span>{values.length} 个采样点</span>
      </div>
    </div>
  )
}

export function MachineDetailView({
  session,
  admin,
  machine,
  machines,
  snapshot,
  target,
  monitorTarget,
  nodesOpen,
  onNodesOpenChange,
  origin,
  renderTargetAction,
  onBack,
  onSelectMachine,
  onEdit,
  onDelete,
  onToggleLifecycle,
  lifecycleBusy,
  lifecycleState,
  deleting,
  onBindCredential,
  onVerifySSH,
  onUnbindCredential,
  onOpenSshInspect,
  onOpenSshTerminal,
  onOpenSftpBrowser,
  onAskMachine,
  onOpenInspection,
  verifyingSSH,
  verifyResult,
  credError,
  credNotice,
  lastSshRun,
}: {
  session: Session
  admin: boolean
  machine: MachineDetailItem
  machines: readonly MachineDetailItem[]
  snapshot?: MonitorResourceSnapshot | null
  target?: Target
  monitorTarget?: Target
  nodesOpen: boolean
  onNodesOpenChange: (open: boolean) => void
  origin: MachinePage
  renderTargetAction: RenderAssetTargetAction
  onBack: () => void
  onSelectMachine: (id: string) => void
  onEdit?: () => void
  onDelete?: () => void
  onToggleLifecycle?: () => void
  lifecycleBusy?: boolean
  lifecycleState?: "active" | "inactive" | "unknown"
  deleting?: boolean
  onBindCredential?: () => void
  onVerifySSH?: () => void
  onUnbindCredential?: () => void
  onOpenSshInspect?: () => void
  onOpenSshTerminal: () => void
  onOpenSftpBrowser: () => void
  onAskMachine?: (machine: MachineDetailItem, target: Target) => void
  onOpenInspection?: (runId?: string) => void
  verifyingSSH: boolean
  verifyResult?: MachineDetailSSHVerifyResult | null
  credError?: string
  credNotice?: string
  lastSshRun?: MonitorRunRecord | null
}) {
  const [tab, setTab] = useState<DetailTab>("overview")
  const [copiedIp, setCopiedIp] = useState(false)

  // Related business systems
  const [systems, setSystems] = useState<BusinessSystemSummary[] | null>(null)
  useEffect(() => {
    const controller = new AbortController()
    fetchSystems(controller.signal)
      .then((list) => setSystems(list))
      .catch(() => setSystems([]))
    return () => controller.abort()
  }, [machine.asset_id])

  // Single-machine history (lazy loaded when opening Monitor tab)
  const [historyRange, setHistoryRange] = useState<MonitorRange>("24h")
  const [historyData, setHistoryData] = useState<MonitorHistoryData | null>(null)
  const [historyLoading, setHistoryLoading] = useState(false)
  const [historyError, setHistoryError] = useState("")

  const loadHistory = useCallback(async (signal?: AbortSignal) => {
    const cluster = snapshot?.cluster || machine.cluster
    const instance = snapshot?.instance || machine.instance
    if (!cluster || !instance) {
      setHistoryData(null)
      return
    }
    setHistoryLoading(true)
    setHistoryError("")
    try {
      const data = await fetchMonitorResourceHistory(
        session,
        {
          cluster,
          instance,
          assetKind: snapshot?.asset_kind || "machine",
          assetId: machine.asset_id,
          range: historyRange,
        },
        signal,
      )
      setHistoryData(data)
    } catch (err) {
      if ((err as Error).name === "AbortError") return
      setHistoryError((err as Error).message)
    } finally {
      setHistoryLoading(false)
    }
  }, [session, snapshot?.cluster, snapshot?.instance, snapshot?.asset_kind, machine.cluster, machine.instance, machine.asset_id, historyRange])

  useEffect(() => {
    if (tab !== "monitor") return
    const controller = new AbortController()
    void loadHistory(controller.signal)
    return () => controller.abort()
  }, [tab, loadHistory])

  // Inspection runs & audit events (lazy loaded when opening Audit tab)
  const [runs, setRuns] = useState<MonitorRunRecord[] | null>(null)
  const [discoveredTagArtifact, setDiscoveredTagArtifact] = useState<unknown>(null)
  const [auditEvents, setAuditEvents] = useState<AuditEvent[] | null>(null)
  const [auditLoading, setAuditLoading] = useState(false)
  const [auditNotice, setAuditNotice] = useState("")

  const loadAuditAndRuns = useCallback(async (signal?: AbortSignal) => {
    setAuditLoading(true)
    setAuditNotice("")
    try {
      const [runsRes, auditRes] = await Promise.allSettled([
        fetchMonitorRuns(
          session,
          {
            limit: 12,
            cluster: machine.cluster || undefined,
            instance: machine.instance || undefined,
          },
          signal,
        ),
        fetchAudit(session, {
          limit: "100",
          ...(machine.cluster ? { cluster: machine.cluster } : {}),
          ...(machine.instance ? { instance: machine.instance } : {}),
        }),
      ])
      if (runsRes.status === "fulfilled") {
        const nextRuns = Array.isArray(runsRes.value.runs) ? runsRes.value.runs : []
        setRuns(nextRuns)
        if (admin && machine.cluster && machine.instance && nextRuns.length > 0) {
          let matchedArtifact: unknown = null
          for (const candidate of nextRuns.slice(0, 4)) {
            try {
              const detail = await fetchMonitorRunDetail(session, candidate.id, signal)
              const hit = (detail.items ?? []).find(
                (it) =>
                  it.cluster === machine.cluster &&
                  it.instance === machine.instance &&
                  normalizeSuggestedTags(it.artifact_json).length > 0,
              )
              if (hit) {
                matchedArtifact = hit.artifact_json
                break
              }
            } catch {
              // skip unreachable run detail
            }
          }
          setDiscoveredTagArtifact(matchedArtifact)
        } else {
          setDiscoveredTagArtifact(null)
        }
      } else {
        setRuns([])
        setDiscoveredTagArtifact(null)
      }
      if (auditRes.status === "fulfilled") {
        setAuditEvents(filterMachineAuditEvents(auditRes.value.events ?? [], machine))
      } else {
        setAuditEvents([])
        setAuditNotice("当前账号无全局审计查看权限或审计服务暂不可用。")
      }
    } finally {
      setAuditLoading(false)
    }
  }, [session, machine])

  useEffect(() => {
    if (tab !== "audit") return
    const controller = new AbortController()
    void loadAuditAndRuns(controller.signal)
    return () => controller.abort()
  }, [tab, loadAuditAndRuns])

  const parsedTags = useMemo(() => parseMachineTags(machine.tags), [machine.tags])
  const osRisk = useMemo(
    () => detectMachineOsRisk(machine.name, snapshot?.os_info, machine.tags),
    [machine.name, snapshot?.os_info, machine.tags],
  )
  const relatedSystems = useMemo(
    () => matchRelatedBusinessSystems(machine, systems ?? []),
    [machine, systems],
  )
  const topProcesses = useMemo(() => parseTopProcessEntries(snapshot, 6), [snapshot])
  const hasKubelet = useMemo(
    () => topProcesses.some((p) => p.name.toLowerCase().includes("kubelet")),
    [topProcesses],
  )

  const health = classifyMachineHealth(snapshot)
  const sshActionCheck = canShowMachineSSHActions(machine)
  const host = machines.find((m) => m.kind === "physical" && m.asset_id === machine.host_asset_id)
  const children = machines.filter((m) => m.kind === "vm" && m.host_asset_id === machine.asset_id)
  const lastSeen = target?.last_seen || machine.last_seen
  const issueCount = snapshot?.issues?.length ?? 0
  const uptimeText = formatUptime(snapshot?.uptime_seconds)
  const hasRelay = Boolean(machine.cluster && machine.instance)
  const relayOnline = Boolean(target && target.status !== "offline")

  const copyIp = useCallback(async () => {
    if (!machine.address) return
    if (await copyToClipboard(machine.address)) {
      setCopiedIp(true)
      setTimeout(() => setCopiedIp(false), 1800)
    }
  }, [machine.address])

  return (
    <div className="space-y-4" data-testid="machine-detail-view">
      {/* 1. 顶部身份与高频操作指挥栏 */}
      <header className="flex flex-wrap items-start justify-between gap-3 border-b border-border pb-3">
        <div className="min-w-0 space-y-1.5">
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" size="sm" variant="ghost" onClick={onBack}>
              <ArrowLeft aria-hidden="true" className="size-3.5" />
              <span>返回资产列表</span>
            </Button>
            <h3 className="break-all text-base font-semibold text-foreground">{machine.name}</h3>
            <Badge variant={health.variant}>{health.label}</Badge>
            <Badge variant="outline">{machine.kind === "vm" ? "虚拟机" : "物理机"}</Badge>
            {parsedTags.isCore && <Badge variant="primary">核心资产</Badge>}
            {parsedTags.zone && <Badge variant="outline">区域 {parsedTags.zone}</Badge>}
            {osRisk && <Badge variant="warning">{osRisk.label}</Badge>}
          </div>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <span className="inline-flex items-center gap-1 font-mono text-foreground">
              <span>{machine.address || "未登记 IP"}</span>
              {machine.address && (
                <button
                  type="button"
                  onClick={() => void copyIp()}
                  className="rounded p-0.5 text-muted-foreground hover:bg-muted hover:text-foreground"
                  title="复制管理地址"
                  aria-label="复制管理地址"
                >
                  {copiedIp ? <Check aria-hidden="true" className="size-3 text-success" /> : <Copy aria-hidden="true" className="size-3" />}
                </button>
              )}
            </span>
            <span className="font-mono">编号 {machine.asset_id}</span>
            <span>
              中转 Agent：
              {hasRelay
                ? `${machine.cluster}/${machine.instance}（${relayOnline ? "在线" : "离线"}）`
                : "未关联"}
            </span>
            {snapshot?.collected_at_ms && (
              <span title={formatMachineTimestamp(snapshot.collected_at_ms)}>
                最近采集 {formatMachineRelativeTime(snapshot.collected_at_ms)}
              </span>
            )}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            size="sm"
            variant="primary"
            disabled={!sshActionCheck.ok}
            title={sshActionCheck.reason || "打开交互式 SSH 终端"}
            onClick={onOpenSshTerminal}
          >
            <TerminalIcon aria-hidden="true" className="size-3.5" />
            <span>SSH 终端</span>
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={!sshActionCheck.ok}
            title={sshActionCheck.reason || "通过 SFTP 浏览机器文件"}
            onClick={onOpenSftpBrowser}
          >
            <FolderOpen aria-hidden="true" className="size-3.5" />
            <span>文件浏览</span>
          </Button>
          {onAskMachine && target && (
            <Button
              type="button"
              size="sm"
              onClick={() => onAskMachine(machine, target)}
            >
              <Sparkles aria-hidden="true" className="size-3.5" />
              <span>AI 排查</span>
            </Button>
          )}
          {admin && onOpenSshInspect && (
            <Button
              type="button"
              size="sm"
              disabled={verifyingSSH || !machine.ssh_credential}
              onClick={onOpenSshInspect}
            >
              <Activity aria-hidden="true" className="size-3.5" />
              <span>立即巡检</span>
            </Button>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="sm" variant="ghost" aria-label="更多机器操作">
                <MoreHorizontal aria-hidden="true" className="size-4" />
                <span>更多</span>
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {onEdit && <DropdownMenuItem onSelect={onEdit}>编辑机器档案</DropdownMenuItem>}
              {admin && onToggleLifecycle && (
                <DropdownMenuItem disabled={lifecycleBusy} onSelect={onToggleLifecycle}>
                  {lifecycleBusy
                    ? "保存中…"
                    : lifecycleState === "inactive"
                      ? "恢复在用"
                      : "标记下线（停用）"}
                </DropdownMenuItem>
              )}
              {admin && onBindCredential && (
                <DropdownMenuItem onSelect={onBindCredential}>
                  {machine.ssh_credential ? "更换受管 SSH 凭据" : "绑定受管 SSH 凭据"}
                </DropdownMenuItem>
              )}
              {admin && onVerifySSH && (
                <DropdownMenuItem
                  disabled={verifyingSSH || !machine.ssh_credential}
                  onSelect={onVerifySSH}
                >
                  测试 SSH 连通
                </DropdownMenuItem>
              )}
              {onDelete && (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    disabled={deleting}
                    className="text-destructive focus:text-destructive"
                    onSelect={onDelete}
                  >
                    {deleting ? "删除中…" : "删除机器"}
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </header>

      {/* 全局操作反馈与风险提醒 */}
      {osRisk && (
        <StatusBanner tone="warning">
          <strong>{osRisk.label}：</strong>
          {osRisk.detail}
        </StatusBanner>
      )}
      {credError && <StatusBanner tone="error">{credError}</StatusBanner>}
      {credNotice && (
        <StatusBanner tone="info" className="flex flex-wrap items-center justify-between gap-2">
          <span>{credNotice}</span>
          {lastSshRun && onOpenInspection && (
            <Button type="button" size="sm" variant="link" className="h-auto p-0 text-xs" onClick={() => onOpenInspection(lastSshRun.id)}>
              查看巡检报告 →
            </Button>
          )}
        </StatusBanner>
      )}
      {verifyResult && (
        <StatusBanner tone={verifyResult.status === "ok" ? "success" : "error"}>
          {verifyResult.status === "ok"
            ? `SSH 连通正常（${verifyResult.duration_ms}ms）：主机名 ${verifyResult.hostname || "—"}，系统 ${verifyResult.os || "—"}`
            : `SSH 验证失败（${verifyResult.error_code || "error"}）：${verifyResult.message || "无法连接"}`}
        </StatusBanner>
      )}

      {/* 2. 四列核心水位 KPI 条 */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <Card>
          <CardContent className="space-y-2 p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <Cpu aria-hidden="true" className="size-3.5" />
                实时 CPU
              </span>
              <span className="font-mono">
                {machine.cpu_count != null ? `${machine.cpu_count} 核` : snapshot?.cpu_total_cores ? `${snapshot.cpu_total_cores} 核` : "未登记"}
              </span>
            </div>
            <div className={`text-xl font-semibold font-mono ${pctToneClass(snapshot?.cpu_percent)}`}>
              {snapshot?.cpu_percent != null ? `${snapshot.cpu_percent.toFixed(1)}%` : "待采集"}
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className={`h-full rounded-full transition-all ${barToneClass(snapshot?.cpu_percent)}`}
                style={{ width: `${Math.min(100, Math.max(0, snapshot?.cpu_percent ?? 0))}%` }}
              />
            </div>
            <div className="text-2xs text-muted-foreground">
              {snapshot?.load_1m != null ? `1 分钟负载 ${snapshot.load_1m.toFixed(2)}` : topProcesses[0] ? `最高进程 ${topProcesses[0].raw}` : "暂无负载详情"}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="space-y-2 p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <MemoryStick aria-hidden="true" className="size-3.5" />
                实时内存
              </span>
              <span className="font-mono">{machine.memory_gib != null ? `${machine.memory_gib} GiB` : "未登记"}</span>
            </div>
            <div className={`text-xl font-semibold font-mono ${pctToneClass(snapshot?.memory_percent)}`}>
              {snapshot?.memory_percent != null ? `${snapshot.memory_percent.toFixed(1)}%` : "待采集"}
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className={`h-full rounded-full transition-all ${barToneClass(snapshot?.memory_percent)}`}
                style={{ width: `${Math.min(100, Math.max(0, snapshot?.memory_percent ?? 0))}%` }}
              />
            </div>
            <div className="text-2xs text-muted-foreground">
              {formatGiBUsage(snapshot?.memory_used_bytes, snapshot?.memory_total_bytes) || "等待内存用量采集"}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="space-y-2 p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <HardDrive aria-hidden="true" className="size-3.5" />
                实时存储
              </span>
              <span className="font-mono">{machine.disk_gib != null ? `${machine.disk_gib} GiB` : "未登记"}</span>
            </div>
            <div className={`text-xl font-semibold font-mono ${pctToneClass(snapshot?.disk_percent)}`}>
              {snapshot?.disk_percent != null ? `${snapshot.disk_percent.toFixed(1)}%` : "待采集"}
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className={`h-full rounded-full transition-all ${barToneClass(snapshot?.disk_percent)}`}
                style={{ width: `${Math.min(100, Math.max(0, snapshot?.disk_percent ?? 0))}%` }}
              />
            </div>
            <div className="text-2xs text-muted-foreground">
              {formatGiBUsage(snapshot?.disk_used_bytes, snapshot?.disk_total_bytes) || "等待磁盘用量采集"}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="space-y-2 p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-1.5">
                <ShieldAlert aria-hidden="true" className="size-3.5" />
                告警与连通
              </span>
              <Badge variant={machine.ssh_credential?.credential_state === "active" ? "success" : "outline"}>
                {machine.ssh_credential ? `SSH :${machine.ssh_credential.ssh_port}` : "未绑 SSH"}
              </Badge>
            </div>
            <div className={`text-xl font-semibold ${issueCount > 0 ? "text-warning" : "text-foreground"}`}>
              {issueCount > 0 ? `${issueCount} 项异常` : "无活跃告警"}
            </div>
            <div className="truncate text-2xs text-muted-foreground">
              {snapshot?.issue_summary || (uptimeText ? `已连续运行 ${uptimeText}` : `业务归属 ${relatedSystems.length} 项`)}
            </div>
          </CardContent>
        </Card>
      </div>

      {/* 3. 四个主题页签 */}
      <SegmentedControl
        value={tab}
        onChange={setTab}
        ariaLabel="机器详情视图"
        options={DETAIL_TABS}
      />

      {/* 页签 1：概览与业务归属 */}
      {tab === "overview" && (
        <div className="grid gap-4 lg:grid-cols-3">
          <div className="space-y-4 lg:col-span-2">
            {/* 承载的业务系统（影响面） */}
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center justify-between text-sm">
                  <span className="inline-flex items-center gap-1.5">
                    <Layers aria-hidden="true" className="size-4 text-primary" />
                    承载的业务系统与影响面
                  </span>
                  <span className="text-xs font-normal text-muted-foreground">
                    {systems === null ? "加载中…" : `关联 ${relatedSystems.length} 个业务系统`}
                  </span>
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-2.5 text-xs">
                {systems === null ? (
                  <Skeleton className="h-12 w-full" />
                ) : relatedSystems.length > 0 ? (
                  <ul className="divide-y divide-border/60">
                    {relatedSystems.map((sys) => (
                      <li key={sys.asset_id} className="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                        <div className="min-w-0 space-y-0.5">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-medium text-foreground">{sys.name}</span>
                            <span className="font-mono text-2xs text-muted-foreground">{sys.asset_id}</span>
                            {sys.owner && <Badge variant="outline">负责人 {sys.owner}</Badge>}
                          </div>
                          {sys.websites && sys.websites.length > 0 && (
                            <div className="flex flex-wrap gap-2 text-2xs text-muted-foreground">
                              {sys.websites.slice(0, 3).map((site, idx) => (
                                <span key={`${sys.asset_id}-${idx}`} className="font-mono">
                                  {(site.scheme || "https")}://{site.domain}{site.path || ""}
                                </span>
                              ))}
                            </div>
                          )}
                        </div>
                        <Badge variant={sys.active === false ? "outline" : "success"}>
                          {sys.active === false ? "已停用" : "运行中"}
                        </Badge>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p className="text-muted-foreground">
                    尚未匹配到业务系统台账。可在「编辑机器」中打上 <code className="font-mono text-foreground">sys=&lt;业务编号&gt;</code> 标签，自动建立影响面关联。
                  </p>
                )}
              </CardContent>
            </Card>

            {/* 基础设施与拓扑归属 */}
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center gap-1.5 text-sm">
                  <Server aria-hidden="true" className="size-4 text-primary" />
                  基础设施与拓扑归属
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-4 text-xs">
                <div className="space-y-1.5">
                  <div className="font-medium text-foreground">
                    {machine.kind === "vm" ? "宿主物理机" : `名下虚拟机（${children.length}）`}
                  </div>
                  {machine.kind === "vm" ? (
                    host ? (
                      <Button type="button" size="sm" variant="ghost" onClick={() => onSelectMachine(host.asset_id)}>
                        {host.name} · <span className="font-mono">{host.asset_id}</span>
                      </Button>
                    ) : (
                      <p className="text-muted-foreground">未登记宿主物理机（可在编辑机器中补充关联）。</p>
                    )
                  ) : children.length > 0 ? (
                    <div className="flex flex-wrap gap-1.5">
                      {children.map((vm) => (
                        <Button key={vm.asset_id} type="button" size="sm" variant="ghost" onClick={() => onSelectMachine(vm.asset_id)}>
                          {vm.name} · {vm.address || vm.asset_id}
                        </Button>
                      ))}
                    </div>
                  ) : (
                    <p className="text-muted-foreground">名下暂无已登记虚拟机。</p>
                  )}
                </div>

                {hasKubelet && (
                  <StatusBanner tone="info">
                    检测到本机运行 <code className="font-mono">kubelet</code> 进程，疑似 Kubernetes 集群节点，建议确认下方 K8s Node 关联关系。
                  </StatusBanner>
                )}

                <AssetNodeLinks
                  key={machine.asset_id}
                  machineId={machine.asset_id}
                  session={session}
                  open={nodesOpen || hasKubelet}
                  onOpenChange={onNodesOpenChange}
                />
              </CardContent>
            </Card>
          </div>

          {/* 右侧：基础档案与治理标签 */}
          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="text-sm">基础档案与治理信息</CardTitle>
            </CardHeader>
            <CardContent className="space-y-3 text-xs">
              <dl className="divide-y divide-border/50">
                {[
                  ["操作系统", snapshot?.os_info || parsedTags.os || "未采集"],
                  ["内核版本", snapshot?.kernel_info || "未采集"],
                  ["运行时长", uptimeText || "未采集"],
                  ["硬件规格", `${machine.cpu_count ?? "—"} 核 / ${machine.memory_gib ?? "—"} GiB / ${machine.disk_gib ?? "—"} GiB`],
                  ["重要等级", parsedTags.tierLabel || (parsedTags.isCore ? "核心级" : "未分级")],
                  ["归属区域", parsedTags.zone || "未登记"],
                  ["责任人 / 部门", [parsedTags.owner, parsedTags.dept].filter(Boolean).join(" · ") || "未登记"],
                  ["录入时间", formatMachineCreatedDetail(machine.created_at)],
                  ["最近采集", formatMachineTimestamp(snapshot?.collected_at_ms)],
                  ["最后在线", formatMachineTimestamp(lastSeen)],
                ].map(([label, value]) => (
                  <div key={label} className="flex items-start justify-between gap-3 py-1.5">
                    <dt className="shrink-0 text-muted-foreground">{label}</dt>
                    <dd className="min-w-0 break-all text-right font-medium text-foreground">{value}</dd>
                  </div>
                ))}
              </dl>

              <div className="space-y-1.5 border-t border-border/60 pt-2">
                <div className="text-muted-foreground">全部标签</div>
                {machine.tags && machine.tags.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5">
                    {machine.tags.map((tag) => (
                      <Badge key={tag} variant="outline" className="font-mono text-2xs">
                        {tag}
                      </Badge>
                    ))}
                  </div>
                ) : (
                  <p className="text-muted-foreground">未打标签</p>
                )}
              </div>

              {hasRelay && (
                <div className="flex flex-wrap gap-1.5 border-t border-border/60 pt-2">
                  {renderTargetAction({ target, origin, tab: "overview", label: "进入目标运维" })}
                  {renderTargetAction({
                    target: monitorTarget ?? target,
                    origin,
                    tab: "monitor",
                    label: target ? "机器资源与告警" : "历史资源与告警",
                  })}
                </div>
              )}
            </CardContent>
          </Card>
        </div>
      )}

      {/* 页签 2：监控与进程 */}
      {tab === "monitor" && (
        <div className="space-y-4">
          {snapshot?.issues && snapshot.issues.length > 0 && (
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center gap-1.5 text-sm text-warning">
                  <AlertTriangle aria-hidden="true" className="size-4" />
                  当前检测到的异常（{snapshot.issues.length}）
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-2 text-xs">
                {snapshot.issues.map((issue, idx) => (
                  <div key={`${issue.id || idx}`} className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2">
                    <div className="min-w-0">
                      <span className="font-medium text-foreground">{issue.name}</span>
                      {issue.detail && <p className="text-muted-foreground">{issue.detail}</p>}
                    </div>
                    {issue.value && <Badge variant="warning">{issue.value}</Badge>}
                  </div>
                ))}
              </CardContent>
            </Card>
          )}

          <Card>
            <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2 pb-2">
              <CardTitle className="text-sm">单机资源趋势</CardTitle>
              <div className="flex items-center gap-2">
                <SegmentedControl
                  value={historyRange}
                  onChange={setHistoryRange}
                  ariaLabel="历史时间范围"
                  options={HISTORY_RANGES}
                />
                <Button type="button" size="sm" variant="ghost" disabled={historyLoading} onClick={() => void loadHistory()}>
                  <RefreshCw aria-hidden="true" className={`size-3.5 ${historyLoading ? "motion-safe:animate-spin" : ""}`} />
                </Button>
              </div>
            </CardHeader>
            <CardContent className="space-y-3">
              {historyError && <StatusBanner tone="warning">读取历史趋势失败：{historyError}</StatusBanner>}
              {historyLoading ? (
                <div className="grid gap-3 md:grid-cols-3">
                  <Skeleton className="h-24 w-full" />
                  <Skeleton className="h-24 w-full" />
                  <Skeleton className="h-24 w-full" />
                </div>
              ) : (
                <div className="grid gap-3 md:grid-cols-3">
                  <MiniTrendChart title="CPU 使用率" points={historyData?.points ?? []} accessor={(p) => p.cpu_percent} colorClass="text-primary" />
                  <MiniTrendChart title="内存使用率" points={historyData?.points ?? []} accessor={(p) => p.memory_percent} colorClass="text-accent" />
                  <MiniTrendChart title="存储使用率" points={historyData?.points ?? []} accessor={(p) => p.disk_percent} colorClass="text-warning" />
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="text-sm">主要进程负载</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2.5 text-xs">
              {topProcesses.length > 0 ? (
                topProcesses.map((proc) => (
                  <div key={proc.raw} className="space-y-1">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono font-medium text-foreground">{proc.name}</span>
                      <span className="font-mono text-muted-foreground">
                        {proc.percent != null ? `${proc.percent}%` : proc.raw}
                      </span>
                    </div>
                    {proc.percent != null && (
                      <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                        <div
                          className={`h-full rounded-full ${barToneClass(proc.percent)}`}
                          style={{ width: `${Math.min(100, Math.max(2, proc.percent))}%` }}
                        />
                      </div>
                    )}
                  </div>
                ))
              ) : (
                <p className="text-muted-foreground">暂无进程样本，执行一次 SSH 巡检或周期采样后将自动展示 Top 进程。</p>
              )}
            </CardContent>
          </Card>
        </div>
      )}

      {/* 页签 3：连接与凭据 */}
      {tab === "access" && (
        <Card>
          <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2 pb-2">
            <div>
              <CardTitle className="flex items-center gap-1.5 text-sm">
                <KeyRound aria-hidden="true" className="size-4 text-primary" />
                机器受管 SSH 凭据与接入
              </CardTitle>
              <p className="mt-0.5 text-xs text-muted-foreground">
                仅展示受管凭据元数据（名称、端口与状态），密码/私钥由 Gateway 加密托管，永不回显明文。
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              {admin && onBindCredential && (
                <Button type="button" size="sm" variant="primary" onClick={onBindCredential}>
                  {machine.ssh_credential ? "更换受管凭据" : "绑定受管凭据"}
                </Button>
              )}
              {admin && onVerifySSH && (
                <Button
                  type="button"
                  size="sm"
                  disabled={verifyingSSH || !machine.ssh_credential}
                  onClick={onVerifySSH}
                >
                  {verifyingSSH ? "验证中…" : "测试 SSH 连通"}
                </Button>
              )}
              {admin && machine.ssh_credential && onUnbindCredential && (
                <Button type="button" size="sm" variant="ghost" disabled={verifyingSSH} onClick={onUnbindCredential}>
                  解绑凭据
                </Button>
              )}
            </div>
          </CardHeader>
          <CardContent className="space-y-3 text-xs">
            {machine.ssh_credential ? (
              <div className="flex flex-wrap items-center gap-3 rounded-lg bg-muted/30 p-3">
                <Badge variant={machine.ssh_credential.credential_state === "active" ? "success" : "warning"}>
                  {machine.ssh_credential.credential_state === "active" ? "已绑定受管凭据" : "凭据异常"}
                </Badge>
                <span className="font-mono font-medium text-foreground">
                  {machine.ssh_credential.credential_name || machine.ssh_credential.credential_id}
                </span>
                <span className="font-mono text-muted-foreground">端口 {machine.ssh_credential.ssh_port}</span>
                {machine.ssh_credential.username && (
                  <span className="font-mono text-muted-foreground">覆盖用户 {machine.ssh_credential.username}</span>
                )}
              </div>

            ) : (
              <p className="text-muted-foreground">
                {admin
                  ? "尚无受管 SSH 凭据绑定。点击右上角「绑定受管凭据」即可复用「凭据」中的通用密钥凭据，并支持一对多统一轮换。"
                  : "当前机器尚未绑定受管 SSH 凭据，请联系平台管理员绑定。"}
              </p>
            )}

            {hasRelay && (
              <div className="flex flex-wrap items-center gap-2 border-t border-border/60 pt-3">
                {renderTargetAction({ target, origin, tab: "credentials", label: "查看中转 Agent 可用凭据" })}
                {renderTargetAction({ target, origin, tab: "overview", label: "进入中转 Agent 运维" })}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {/* 页签 4：巡检与审计 */}
      {tab === "audit" && (
        <div className="space-y-4">
          {admin && machine.cluster && machine.instance && discoveredTagArtifact ? (
            <MachineTagSyncCard
              session={session}
              cluster={machine.cluster}
              instance={machine.instance}
              artifactJson={discoveredTagArtifact}
            />
          ) : null}
          <Card>
            <CardHeader className="flex flex-row items-center justify-between gap-2 pb-2">
              <CardTitle className="text-sm">近期巡检记录</CardTitle>
              <Button type="button" size="sm" variant="ghost" disabled={auditLoading} onClick={() => void loadAuditAndRuns()}>
                <RefreshCw aria-hidden="true" className={`size-3.5 ${auditLoading ? "motion-safe:animate-spin" : ""}`} />
                <span>刷新</span>
              </Button>
            </CardHeader>
            <CardContent>
              {auditLoading && runs === null ? (
                <Skeleton className="h-20 w-full" />
              ) : runs && runs.length > 0 ? (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>巡检任务</TableHead>
                      <TableHead>状态</TableHead>
                      <TableHead>触发方式</TableHead>
                      <TableHead>时间</TableHead>
                      <TableHead className="text-right">报告</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {runs.slice(0, 8).map((run) => {
                      const st = describeMonitorStatus(run.status)
                      return (
                        <TableRow key={run.id}>
                          <TableCell className="font-medium">{run.schedule_name || run.summary || run.id}</TableCell>
                          <TableCell>
                            <Badge variant={st.variant === "danger" ? "danger" : st.variant === "warning" ? "warning" : st.variant === "success" ? "success" : "outline"}>
                              {st.label}
                            </Badge>
                          </TableCell>
                          <TableCell className="text-muted-foreground">{run.triggered_by || "—"}</TableCell>
                          <TableCell className="font-mono text-xs text-muted-foreground">{formatMachineTimestamp(run.started_at_ms)}</TableCell>
                          <TableCell className="text-right">
                            {onOpenInspection ? (
                              <Button type="button" size="sm" variant="ghost" onClick={() => onOpenInspection(run.id)}>
                                <ExternalLink aria-hidden="true" className="size-3.5" />
                                <span>查看</span>
                              </Button>
                            ) : (
                              "—"
                            )}
                          </TableCell>
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              ) : (
                <p className="text-xs text-muted-foreground">暂无该目标的近期巡检记录。</p>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="text-sm">单机操作审计（SSH / 文件 / 变更）</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2">
              {auditNotice && <p className="text-xs text-muted-foreground">{auditNotice}</p>}
              {auditLoading && auditEvents === null ? (
                <Skeleton className="h-20 w-full" />
              ) : auditEvents && auditEvents.length > 0 ? (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>操作人</TableHead>
                      <TableHead>动作</TableHead>
                      <TableHead>摘要</TableHead>
                      <TableHead>结果</TableHead>
                      <TableHead>时间</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {auditEvents.slice(0, 15).map((ev) => (
                      <TableRow key={ev.id}>
                        <TableCell className="font-medium">{ev.username || "—"}</TableCell>
                        <TableCell className="font-mono text-xs">{ev.action}</TableCell>
                        <TableCell className="max-w-xs truncate font-mono text-xs text-muted-foreground" title={ev.command_summary}>
                          {ev.command_summary || "—"}
                        </TableCell>
                        <TableCell>
                          <Badge variant={ev.status === "ok" || ev.status === "success" ? "success" : "warning"}>
                            {ev.status}
                          </Badge>
                        </TableCell>
                        <TableCell className="font-mono text-xs text-muted-foreground">{formatMachineTimestamp(ev.started_at)}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              ) : !auditNotice ? (
                <p className="text-xs text-muted-foreground">近期暂无针对本机编号或管理地址的操作审计记录。</p>
              ) : null}
            </CardContent>
          </Card>
        </div>
      )}
    </div>
  )
}
