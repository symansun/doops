"use client"

import { useEffect, useMemo, useState, type FormEvent } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { assetRequest } from "@/lib/assets"
import { Badge, Button, Card, Checkbox, EmptyState, FilterBar, Input, PageHeader, SegmentedControl, Select, Skeleton, StatusBanner, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./ui"
import { MachineDiagnosticPanel } from "./machine-diagnostic-panel"
import { formatMachineCreatedDetail, resolveMachineCreatedAtPayload, toMachineDateInput } from "@/lib/machine-created-at"
import {
  DEFAULT_MACHINE_PAGE_SIZE,
  MACHINE_PAGE_SIZE_OPTIONS,
  paginateItems,
  visiblePageNumbers,
} from "@/lib/machine-pagination"
import { MachineCsvImport } from "./machine-csv-import"
import { MachineCredentialBindModal } from "./machine-credential-bind-modal"
import { MachineSSHInspectModal } from "./machine-ssh-inspect-modal"
import { MachineSSHTerminalModal } from "./machine-ssh-terminal-modal"
import { MachineSFTPBrowserModal } from "./machine-sftp-browser-modal"
import { canOpenMachineSSH, canShowMachineSSHActions } from "@/lib/machine-ssh"
import { triggerMonitorRun, type MonitorResourceSnapshot, type MonitorRunRecord } from "@/lib/monitor-engine"
import {
  buildUnifiedMachineRows,
  classifyMachineHealth,
  extractTopProcesses,
  formatGiBUsage,
  summarizeMachineResources,
  type MachineHealthBucket,
  type UnifiedMachineRow,
} from "@/lib/machine-resource-summary"
import { useMonitorOverview } from "@/lib/use-monitor-overview"
import { BUILTIN_L2_MANIFESTS, builtinSkillSlugFromManifest } from "@/lib/plugins/types"
import type { MachinePage, RenderAssetTargetAction } from "./asset-inventory"
import { AssetNodeLinks } from "./asset-node-links"

type Machine = {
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
  login_accounts?: { username: string; credential_id: string }[]
  ssh_credential?: {
    credential_id: string
    credential_name: string
    credential_state: string
    ssh_port: number
    username?: string
  }
}
type MachineSSHVerifyResult = {
  asset_id: string
  name: string
  address: string
  cluster?: string
  instance?: string
  ssh_port: number
  status: "ok" | "error"
  error_code?: string
  message?: string
  hostname?: string
  os?: string
  duration_ms: number
}
type MachineStatusFilter = "all" | MachineHealthBucket
type PanelProps = {
  session: Session
  targets: Target[]
  directory?: Target[]
  initialPage?: MachinePage
  renderTargetAction: RenderAssetTargetAction
  onOpenInspection?: (runId?: string) => void
  onAskMachine?: (machine: Machine, target: Target) => void
}
type Screen = { page: "list" | "create" | "csv" | "text" } | { page: "detail" | "edit"; id: string }
const kindLabel = { physical: "物理机", vm: "虚拟机" }
const kindOptions = [{ value: "all", label: "全部" }, { value: "physical", label: "物理机" }, { value: "vm", label: "虚拟机" }] as const
const statusFilterOptions: readonly { value: MachineStatusFilter; label: string }[] = [
  { value: "all", label: "全部状态" },
  { value: "healthy", label: "正常" },
  { value: "warning", label: "告警" },
  { value: "critical", label: "异常/离线" },
  { value: "unsampled", label: "待采集" },
]
const DEFAULT_HOST_INSPECT_SKILL = (() => {
  const hostManifest = BUILTIN_L2_MANIFESTS.find(
    (m) => !m.plugin.opt_in && (m.capabilities?.target_modes ?? []).includes("linux") && builtinSkillSlugFromManifest(m).endsWith("-host"),
  )
  return hostManifest ? builtinSkillSlugFromManifest(hostManifest) : ""
})()
const capacities = [
  { key: "cpu_count", label: "CPU 数", unit: "核" },
  { key: "memory_gib", label: "内存", unit: "GiB" },
  { key: "disk_gib", label: "磁盘", unit: "GiB" },
] as const

function metricToneClass(pct: number | null | undefined): string {
  if (pct == null || !Number.isFinite(pct)) return "text-muted-foreground"
  if (pct >= 90) return "font-semibold text-destructive"
  if (pct >= 80) return "font-medium text-warning"
  return "font-medium text-foreground"
}

function bindingKey({ cluster, instance }: Pick<Machine, "cluster" | "instance">) {
  return cluster && instance ? JSON.stringify([cluster, instance]) : ""
}

function connection(machine: Machine, target?: Target) {
  if (target) return "Agent 在线"
  return bindingKey(machine) ? "Agent 离线" : "待配置采集目标"
}

export function MachineAssetsPanel({ session, targets, directory, initialPage, renderTargetAction, onOpenInspection, onAskMachine }: PanelProps) {
  const identity = JSON.stringify([session.gateway, session.username, session.tokenId, session.issuedAt, session.isAdmin])
  return <Inventory key={identity} session={session} targets={targets} directory={directory} initialPage={initialPage} renderTargetAction={renderTargetAction} onOpenInspection={onOpenInspection} onAskMachine={onAskMachine} />
}

function Inventory({ session, targets, directory, initialPage, renderTargetAction, onOpenInspection, onAskMachine }: PanelProps) {
  const admin = sessionIsAdmin(session)
  const [machines, setMachines] = useState<Machine[] | null>(null)
  const [readError, setReadError] = useState("")
  const [version, setVersion] = useState(0)
  const [screen, setScreen] = useState<Screen>(initialPage ? { page: "detail", id: initialPage.machineId } : { page: "list" })
  const [nodesOpen, setNodesOpen] = useState(initialPage?.nodesOpen ?? false)
  const [kind, setKind] = useState<Machine["kind"] | "all">(initialPage?.kind ?? "all")
  const [statusFilter, setStatusFilter] = useState<MachineStatusFilter>("all")
  const [inspectingId, setInspectingId] = useState<string | null>(null)
  const [selectedTags, setSelectedTags] = useState<string[]>(initialPage?.tags ?? [])
  const [query, setQuery] = useState(initialPage?.query ?? "")
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [bindModalMachines, setBindModalMachines] = useState<Machine[] | null>(null)
  const [sshInspectModalMachines, setSshInspectModalMachines] = useState<Machine[] | null>(null)
  const [sshTerminalMachine, setSshTerminalMachine] = useState<Machine | null>(null)
  const [sftpBrowserMachine, setSftpBrowserMachine] = useState<Machine | null>(null)
  const [lastSshRun, setLastSshRun] = useState<MonitorRunRecord | null>(null)
  const [credNotice, setCredNotice] = useState("")
  const [credError, setCredError] = useState("")
  const [verifyingSSH, setVerifyingSSH] = useState(false)
  const [verifyResults, setVerifyResults] = useState<MachineSSHVerifyResult[] | null>(null)
  const [page, setPage] = useState<number>(initialPage?.page ?? 1)
  const [pageSize, setPageSize] = useState<number>(initialPage?.pageSize ?? DEFAULT_MACHINE_PAGE_SIZE)

  const monitorOverview = useMonitorOverview(session, { range: "1h" })
  const snapshotByAssetId = useMemo(() => {
    const map = new Map<string, UnifiedMachineRow>()
    if (!machines?.length) return map
    const breakdown = summarizeMachineResources(monitorOverview.data?.resources ?? [], machines)
    for (const row of buildUnifiedMachineRows(breakdown.machineSnapshots, machines)) {
      if (row.assetId) map.set(row.assetId, row)
    }
    return map
  }, [machines, monitorOverview.data?.resources])

  function refresh() {
    setMachines(null)
    setReadError("")
    setVersion((value) => value + 1)
    monitorOverview.refresh()
  }
  useEffect(() => {
    let active = true
    async function load() {
      try {
        const result = await assetRequest<{ machines: Machine[] }>("machines")
        if (!Array.isArray(result.machines)) throw new Error("服务器返回的机器列表无效")
        if (active) setMachines(result.machines)
      } catch (error) {
        if (active) setReadError(error instanceof Error ? error.message : String(error))
      }
    }
    void load()
    return () => { active = false }
  }, [version])

  const online = new Map(targets.filter((t) => t.cluster && t.instance && t.status !== "offline").map((t) => [bindingKey(t), t]))
  const knownTargets = new Map((directory ?? targets).filter((t) => t.cluster && t.instance).map((t) => [bindingKey(t), t]))
  const selected = "id" in screen ? machines?.find((m) => m.asset_id === screen.id) : undefined
  function detail(id: string) {
    setNodesOpen(false)
    setScreen({ page: "detail", id })
    if (!admin) refresh()
  }
  const back = () => setScreen({ page: "list" })
  const availableTags = [...new Set([...(machines ?? []).flatMap(m => m.tags ?? []), ...selectedTags])].sort()
  const term = query.trim().toLowerCase()
  const filtered = screen.page === "list" ? (machines?.filter((m) => {
    if (kind !== "all" && m.kind !== kind) return false
    if (statusFilter !== "all") {
      const health = classifyMachineHealth(snapshotByAssetId.get(m.asset_id)?.snapshot)
      if (health.bucket !== statusFilter) return false
    }
    if (!selectedTags.every(tag => m.tags?.includes(tag))) return false
    return [...(m.tags ?? []), m.asset_id, m.name, m.address, m.cluster && `${m.cluster}/${m.instance}`].some((field) => field?.toLowerCase().includes(term))
  }) ?? []).sort((a, b) => {
    const aInactive = (a.tags ?? []).some((t) => t.toLowerCase() === "inactive") ? 1 : 0
    const bInactive = (b.tags ?? []).some((t) => t.toLowerCase() === "inactive") ? 1 : 0
    if (aInactive !== bInactive) return aInactive - bInactive
    const aSampled = snapshotByAssetId.get(a.asset_id)?.snapshot ? 0 : 1
    const bSampled = snapshotByAssetId.get(b.asset_id)?.snapshot ? 0 : 1
    if (aSampled !== bSampled) return aSampled - bSampled
    return a.name.localeCompare(b.name, "zh-CN")
  }) : []
  const paged = paginateItems(filtered, page, pageSize)

  async function inspectSingleMachine(m: Machine) {
    if (inspectingId) return
    const sshGate = canShowMachineSSHActions(m)
    if (!sshGate.ok) {
      setCredError(`${m.name} 暂无法巡检：${sshGate.reason}`)
      return
    }
    setInspectingId(m.asset_id)
    setCredError("")
    setCredNotice("")
    try {
      const res = await triggerMonitorRun(session, {
        scope_mode: "ssh_machines",
        machine_ids: [m.asset_id],
        ...(DEFAULT_HOST_INSPECT_SKILL ? { skills: [DEFAULT_HOST_INSPECT_SKILL] } : {}),
      })
      setLastSshRun(res.run)
      setCredNotice(`已触发 ${m.name} 的实时 SSH 巡检，最新 CPU / 内存 / 存储 / 进程指标已刷新。`)
      monitorOverview.refresh()
    } catch (cause) {
      setCredError(`${m.name} 巡检失败：${cause instanceof Error ? cause.message : String(cause)}`)
    } finally {
      setInspectingId(null)
    }
  }

  const selectedSet = new Set(selectedIds)
  const selectedMachines = (machines ?? []).filter((m) => selectedSet.has(m.asset_id))
  const pageSelectableIds = paged.items.map((m) => m.asset_id)
  const allPageSelected = pageSelectableIds.length > 0 && pageSelectableIds.every((id) => selectedSet.has(id))

  function toggleRowSelection(assetId: string, checked: boolean) {
    setSelectedIds((cur) => (checked ? (cur.includes(assetId) ? cur : [...cur, assetId]) : cur.filter((id) => id !== assetId)))
  }

  function togglePageSelection(checked: boolean) {
    setSelectedIds((cur) => {
      if (checked) {
        const next = new Set(cur)
        for (const id of pageSelectableIds) next.add(id)
        return [...next]
      }
      const drop = new Set(pageSelectableIds)
      return cur.filter((id) => !drop.has(id))
    })
  }

  async function runVerifySSH(ids: string[]) {
    if (!ids.length || verifyingSSH) return
    setVerifyingSSH(true)
    setCredError("")
    setCredNotice("")
    setVerifyResults(null)
    try {
      const res = await assetRequest<{ total: number; ok: number; failed: number; results: MachineSSHVerifyResult[] }>("machines", {
        action: "verify_ssh",
        asset_ids: ids,
      })
      setVerifyResults(res.results ?? [])
      setCredNotice(`SSH 连通性验证完成：共 ${res.total} 台，通过 ${res.ok} 台，失败 ${res.failed} 台。`)
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setVerifyingSSH(false)
    }
  }

  const [deleting, setDeleting] = useState(false)
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  async function runDeleteMachines(ids: string[]) {
    if (!ids.length || deleting) return
    setDeleting(true)
    setCredError("")
    setCredNotice("")
    try {
      const res = await assetRequest<{ deleted: number; asset_ids?: string[] }>("machines", {
        action: "delete",
        asset_ids: ids,
      })
      setConfirmDeleteId(null)
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      setCredNotice(`已删除 ${res.deleted} 台机器资产。`)
      back()
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setDeleting(false)
    }
  }

  async function runUnbindCredential(ids: string[]) {
    if (!ids.length || verifyingSSH) return
    setCredError("")
    setCredNotice("")
    try {
      const res = await assetRequest<{ unbound: number }>("machines", {
        action: "unbind_credential",
        asset_ids: ids,
      })
      setCredNotice(`已解除 ${res.unbound} 台机器的受管 SSH 凭据绑定。`)
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    }
  }

  const groupedTags = availableTags.reduce<Record<string, string[]>>((acc, tag) => {
    const eq = tag.indexOf("=")
    const group = eq > 0 ? tag.slice(0, eq) : "通用标签"
    ;(acc[group] ||= []).push(tag)
    return acc
  }, {})

  return (
    <section aria-label="机器资产" className="min-w-0 space-y-4">
      <PageHeader
        title="机器资产"
        badge={machines ? <Badge variant="outline" className="font-mono">{machines.length}</Badge> : undefined}
        description="平台长期登记的主机资产，维护归属、环境和标签。"
        actions={
          <>
            {admin && screen.page === "create" && <Button size="sm" onClick={() => setScreen({ page: "text" })}>文本导入</Button>}
            {screen.page === "list" && <>
              <Button size="sm" onClick={refresh} disabled={Boolean(inspectingId) || (!machines && !readError)}>刷新</Button>
              {admin && <>
                <Button size="sm" disabled={!machines} onClick={() => setScreen({ page: "text" })}>文本导入</Button>
                <Button size="sm" disabled={!machines} onClick={() => setScreen({ page: "csv" })}>CSV 导入</Button>
                <Button size="sm" variant="primary" disabled={!machines} onClick={() => setScreen({ page: "create" })}>手工新增</Button>
              </>}
            </>}
          </>
        }
      />
      {machines === null && (
        readError ? <StatusBanner tone="error" className="flex flex-wrap items-center justify-between gap-2">
          <span className="break-words">读取机器资产失败。{readError}</span><Button size="sm" onClick={refresh}>重新读取资产</Button>
        </StatusBanner> : <div role="status" className="space-y-2.5"><span className="sr-only">正在读取机器资产…</span><Skeleton className="h-10 w-full" /><Skeleton className="h-44 w-full" /></div>
      )}
      {admin && (screen.page === "csv" || screen.page === "text") && <MachineCsvImport key={screen.page} textMode={screen.page === "text"} machines={machines ?? []} onClose={back} onReadback={refresh} />}
      {machines && screen.page === "list" && <>
        <FilterBar className="justify-between">
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl ariaLabel="机器类型" value={kind} options={kindOptions} onChange={(next) => { setKind(next); setPage(1) }} />
            <SegmentedControl ariaLabel="机器状态" value={statusFilter} options={statusFilterOptions} onChange={(next) => { setStatusFilter(next); setPage(1) }} />
          </div>
          <Input type="search" scale="sm" className="w-full sm:w-72" aria-label="搜索机器" placeholder="搜索编号、名称、地址、目标或标签" value={query} onChange={(e) => { setQuery(e.target.value); setPage(1) }} />
        </FilterBar>
        {availableTags.length > 0 && <fieldset className="space-y-2 rounded-lg border bg-background/40 p-3"><legend className="px-1 text-xs font-medium text-muted-foreground">按自定义标签筛选（支持 key=value 分组，多选求交集）</legend>
          {Object.entries(groupedTags).map(([group, groupItems]) => (
            <div key={group} className="flex flex-wrap items-center gap-2 text-sm">
              <span className="font-mono text-xs text-muted-foreground">{group}：</span>
              {groupItems.map(tag => {
                const eq = tag.indexOf("=")
                const display = eq > 0 ? tag.slice(eq + 1) : tag
                return <label key={tag} className="inline-flex items-center gap-1.5 text-sm"><Checkbox checked={selectedTags.includes(tag)} onChange={e => { setSelectedTags(current => e.target.checked ? [...current, tag] : current.filter(t => t !== tag)); setPage(1) }} /><span className="font-mono text-xs">{display}</span></label>
              })}
            </div>
          ))}
          {selectedTags.length > 0 && <Button size="sm" onClick={() => { setSelectedTags([]); setPage(1) }}>清除标签</Button>}
        </fieldset>}
        <p className="text-xs text-muted-foreground">当前筛选 {filtered.length} 台机器{paged.totalPages > 1 ? `（第 ${paged.page}/${paged.totalPages} 页，每页 ${paged.pageSize} 台）` : ""}。展示机器实时状态、CPU、内存、存储与主要进程；中转 Agent、SSH 凭据与录入时间可在详情查看。</p>
        {credError && <StatusBanner tone="error">{credError}</StatusBanner>}
        {credNotice && (
          <StatusBanner tone="info" className="flex flex-wrap items-center justify-between gap-2">
            <span>{credNotice}</span>
            {lastSshRun && onOpenInspection && (
              <Button
                type="button"
                size="sm"
                variant="link"
                className="h-auto p-0 text-xs"
                onClick={() => onOpenInspection(lastSshRun.id)}
              >
                查看巡检报告 →
              </Button>
            )}
          </StatusBanner>
        )}
        {verifyResults && verifyResults.length > 0 && (
          <Card className="space-y-2 p-4">
            <div className="flex items-center justify-between gap-2 text-xs font-medium">
              <span>SSH 连通性验证明细（{verifyResults.length} 台）</span>
              <Button size="sm" variant="ghost" onClick={() => setVerifyResults(null)}>关闭明细</Button>
            </div>
            <Table>
              <TableHeader className="bg-muted/40">
                <TableRow className="hover:bg-transparent">
                  <TableHead>机器</TableHead>
                  <TableHead>地址 / 端口</TableHead>
                  <TableHead>结果</TableHead>
                  <TableHead>主机名 / 系统或原因</TableHead>
                  <TableHead className="whitespace-nowrap">耗时</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {verifyResults.map((r) => (
                  <TableRow key={r.asset_id}>
                    <TableCell className="text-xs font-medium">{r.name || r.asset_id}<span className="block font-mono text-muted-foreground">{r.asset_id}</span></TableCell>
                    <TableCell className="font-mono text-xs">{r.address || "-"}:{r.ssh_port}</TableCell>
                    <TableCell><Badge variant={r.status === "ok" ? "success" : "danger"}>{r.status === "ok" ? "连通" : "失败"}</Badge></TableCell>
                    <TableCell className="text-xs">{r.status === "ok" ? `${r.hostname || "-"} · ${r.os || ""}` : `${r.error_code ? `[${r.error_code}] ` : ""}${r.message || "验证失败"}`}</TableCell>
                    <TableCell className="whitespace-nowrap font-mono text-xs text-muted-foreground">{r.duration_ms}ms</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </Card>
        )}
        {admin && selectedMachines.length > 0 && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/40 p-3 text-xs">
            <span className="font-medium">已选 {selectedMachines.length} 台机器</span>
            <div className="flex flex-wrap items-center gap-2">
              <Button size="sm" variant="primary" disabled={verifyingSSH} onClick={() => setBindModalMachines(selectedMachines)}>
                批量绑定受管 SSH 凭据
              </Button>
              <Button size="sm" variant="primary" disabled={verifyingSSH} onClick={() => setSshInspectModalMachines(selectedMachines)}>
                批量 SSH 巡检
              </Button>
              <Button size="sm" disabled={verifyingSSH} onClick={() => void runVerifySSH(selectedMachines.map((m) => m.asset_id))}>
                {verifyingSSH ? "验证中…" : "批量验证 SSH 连通"}
              </Button>
              <Button size="sm" variant="ghost" disabled={verifyingSSH} onClick={() => void runUnbindCredential(selectedMachines.map((m) => m.asset_id))}>
                批量解绑凭据
              </Button>
              <Button size="sm" variant="ghost" onClick={() => setSelectedIds([])}>清空选择</Button>
            </div>
          </div>
        )}
        {filtered.length ? <>
          <Table wrapperClassName="rounded-lg border bg-card">
            <TableHeader className="bg-muted/40"><TableRow className="hover:bg-transparent">
              {admin && <TableHead className="w-10"><Checkbox aria-label="全选当前页机器" checked={allPageSelected} onChange={(e) => togglePageSelection(e.target.checked)} /></TableHead>}
              <TableHead>机器 / 资产编号</TableHead>
              <TableHead className="hidden sm:table-cell">管理地址</TableHead>
              <TableHead className="whitespace-nowrap">状态</TableHead>
              <TableHead className="whitespace-nowrap">CPU</TableHead>
              <TableHead className="whitespace-nowrap">内存</TableHead>
              <TableHead className="whitespace-nowrap">存储</TableHead>
              <TableHead>主要进程</TableHead>
              <TableHead>操作</TableHead>
            </TableRow></TableHeader>
            <TableBody>{paged.items.map((m) => {
              const relayTarget = online.get(bindingKey(m))
              const unified = snapshotByAssetId.get(m.asset_id)
              const snap = unified?.snapshot ?? null
              const health = classifyMachineHealth(snap)
              const topProcs = extractTopProcesses(snap, 3)
              const sshGate = canShowMachineSSHActions(m)
              const collectedTitle = snap?.collected_at_ms
                ? `最近采集：${new Date(snap.collected_at_ms).toLocaleString("zh-CN", { hour12: false })}`
                : unified?.unsampledReason || "尚未采集到运行态样本"
              const cpuPct = snap?.cpu_percent ?? null
              const memPct = snap?.memory_percent ?? null
              const diskPct = snap?.disk_percent ?? null
              const cpuSub = snap?.cpu_total_cores != null ? `${snap.cpu_total_cores} 核` : m.cpu_count != null ? `${m.cpu_count} 核` : ""
              const memSub = formatGiBUsage(snap?.memory_used_bytes, snap?.memory_total_bytes) || (m.memory_gib != null ? `${m.memory_gib}G` : "")
              const diskSub = formatGiBUsage(snap?.disk_used_bytes, snap?.disk_total_bytes) || (m.disk_gib != null ? `${m.disk_gib}G` : "")
              return <TableRow key={m.asset_id}>
                {admin && <TableCell><Checkbox aria-label={`选择 ${m.name}`} checked={selectedSet.has(m.asset_id)} onChange={(e) => toggleRowSelection(m.asset_id, e.target.checked)} /></TableCell>}
                <TableCell>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button type="button" onClick={() => detail(m.asset_id)} className="break-all text-left font-medium text-primary hover:underline">{m.name}</button>
                    <Badge variant="outline">{kindLabel[m.kind]}</Badge>
                  </div>
                  <span className="block font-mono text-xs text-muted-foreground">{m.asset_id}</span>
                  {!!m.tags?.length && <div className="mt-1 flex flex-wrap gap-1">{m.tags.map(tag => <Badge key={tag}>{tag}</Badge>)}</div>}
                </TableCell>
                <TableCell className="hidden break-all font-mono text-xs sm:table-cell">{m.address || "未登记"}</TableCell>
                <TableCell className="whitespace-nowrap">
                  <Badge variant={health.variant} title={collectedTitle}>{health.label}</Badge>
                </TableCell>
                <TableCell className="whitespace-nowrap font-mono text-xs">
                  <span className={metricToneClass(cpuPct)}>{cpuPct != null ? `${cpuPct.toFixed(1)}%` : "—"}</span>
                  {cpuSub && <span className="block text-muted-foreground">{cpuSub}</span>}
                </TableCell>
                <TableCell className="whitespace-nowrap font-mono text-xs">
                  <span className={metricToneClass(memPct)}>{memPct != null ? `${memPct.toFixed(1)}%` : "—"}</span>
                  {memSub && <span className="block text-muted-foreground">{memSub}</span>}
                </TableCell>
                <TableCell className="whitespace-nowrap font-mono text-xs">
                  <span className={metricToneClass(diskPct)}>{diskPct != null ? `${diskPct.toFixed(1)}%` : "—"}</span>
                  {diskSub && <span className="block text-muted-foreground">{diskSub}</span>}
                </TableCell>
                <TableCell className="max-w-xs text-xs">
                  {topProcs.length > 0 ? (
                    <div className="flex flex-wrap gap-1">
                      {topProcs.map((proc) => <Badge key={proc} variant="outline" className="font-mono">{proc}</Badge>)}
                    </div>
                  ) : (
                    <span className="text-muted-foreground">—</span>
                  )}
                </TableCell>
                <TableCell><div className="flex flex-wrap gap-1">
                  <Button
                    size="sm"
                    disabled={Boolean(inspectingId) || !sshGate.ok || !relayTarget}
                    title={!sshGate.ok ? sshGate.reason : !relayTarget ? "中转采集节点离线" : "立即发起受管 SSH 巡检"}
                    onClick={() => void inspectSingleMachine(m)}
                  >
                    {inspectingId === m.asset_id ? "巡检中…" : "巡检"}
                  </Button>
                  {onAskMachine && (
                    <Button size="sm" variant="primary" disabled={!relayTarget} onClick={() => {
                      if (relayTarget) onAskMachine(m, relayTarget)
                    }}>AI 排查</Button>
                  )}
                  {sshGate.ok && (
                    <>
                      <Button size="sm" disabled={!relayTarget} onClick={() => setSshTerminalMachine(m)}>SSH 终端</Button>
                      <Button size="sm" disabled={!relayTarget} onClick={() => setSftpBrowserMachine(m)}>文件浏览</Button>
                    </>
                  )}
                  <Button size="sm" onClick={() => detail(m.asset_id)}>详情</Button>
                </div></TableCell>
              </TableRow>
            })}</TableBody>
          </Table>
          <nav aria-label="机器资产分页" className="flex flex-wrap items-center justify-between gap-3 pt-1 text-xs text-muted-foreground">
            <span>
              显示第 {paged.startIndex}–{paged.endIndex} 条，共 {paged.totalItems} 条
              {filtered.length !== machines.length ? `（共 ${machines.length} 台资产）` : ""}
            </span>
            <div className="flex flex-wrap items-center gap-2">
              <label className="inline-flex items-center gap-1.5">
                <span>每页</span>
                <Select
                  scale="sm"
                  aria-label="每页显示条数"
                  value={String(paged.pageSize)}
                  onChange={(e) => {
                    setPageSize(Number(e.target.value))
                    setPage(1)
                  }}
                >
                  {MACHINE_PAGE_SIZE_OPTIONS.map((size) => (
                    <option key={size} value={size}>{size} 条</option>
                  ))}
                </Select>
              </label>
              <div className="flex flex-wrap items-center gap-1">
                <Button size="sm" disabled={!paged.hasPrev} onClick={() => setPage(paged.page - 1)}>上一页</Button>
                {visiblePageNumbers(paged.page, paged.totalPages).map((entry, idx) =>
                  entry === "ellipsis" ? (
                    <span key={`ellipsis-${idx}`} aria-hidden="true" className="px-1.5">…</span>
                  ) : (
                    <Button
                      key={entry}
                      size="sm"
                      variant={entry === paged.page ? "primary" : "default"}
                      aria-current={entry === paged.page ? "page" : undefined}
                      onClick={() => setPage(entry)}
                    >
                      {entry}
                    </Button>
                  ),
                )}
                <Button size="sm" disabled={!paged.hasNext} onClick={() => setPage(paged.page + 1)}>下一页</Button>
              </div>
              <span className="whitespace-nowrap">第 {paged.page} / {paged.totalPages} 页</span>
            </div>
          </nav>
        </> : <EmptyState
          role="status"
          title={machines.length ? "没有匹配的机器" : admin ? "尚未登记机器" : "当前账号没有可查看的机器"}
          description={machines.length ? "请调整筛选条件或清空关键词后重试。" : admin ? "可手工新增、粘贴文本或从 CSV 导入。" : undefined}
          action={machines.length > 0 ? <Button size="sm" onClick={() => { setQuery(""); setKind("all"); setStatusFilter("all"); setSelectedTags([]); setPage(1) }}>清除筛选</Button> : undefined}
        />}
      </>}
      {machines && "id" in screen && !selected && <div role="status" className="space-y-2 text-sm"><p>这台机器已不在当前可见资产中。</p><Button size="sm" onClick={back}>返回资产列表</Button></div>}
      {screen.page === "detail" && selected && machines && <>
        <MachineDetail
          machine={selected}
          machines={machines}
          snapshot={snapshotByAssetId.get(selected.asset_id)?.snapshot ?? null}
          target={online.get(bindingKey(selected))}
          monitorTarget={
            knownTargets.get(bindingKey(selected)) ??
            (selected.cluster && selected.instance
              ? { key: `${selected.cluster}/${selected.instance}`, cluster: selected.cluster, instance: selected.instance, status: "offline", sessions: [] }
              : undefined)
          }
          onBack={back}
          onSelect={detail}
          onEdit={(admin || Boolean(selected.cluster && selected.instance)) ? () => setScreen({ page: "edit", id: selected.asset_id }) : undefined}
          onDelete={admin ? () => setConfirmDeleteId(selected.asset_id) : undefined}
          confirmDelete={admin && confirmDeleteId === selected.asset_id}
          deleting={deleting}
          onConfirmDelete={() => void runDeleteMachines([selected.asset_id])}
          onCancelDelete={() => setConfirmDeleteId(null)}
          origin={{ section: "machines", machineId: selected.asset_id, kind, query, tags: selectedTags, nodesOpen, page: paged.page, pageSize: paged.pageSize }} renderTargetAction={renderTargetAction} />
        <details className="rounded-lg border bg-card/40 p-3">
          <summary className="cursor-pointer text-sm font-medium text-muted-foreground">
            高级：宿主进程诊断（旧版宿主采样）
          </summary>
          <div className="mt-3">
            <MachineDiagnosticPanel isAdmin={admin} key={JSON.stringify([selected.asset_id, selected.cluster, selected.instance])} assetId={selected.asset_id} cluster={selected.cluster} instance={selected.instance} />
          </div>
        </details>
        <section aria-label="机器登录凭据" className="space-y-2 border-t pt-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h4 className="font-medium">机器受管 SSH 凭据</h4>
              <p className="text-xs text-muted-foreground">仅展示受管凭据元数据（名称、端口与状态），密码/私钥由 Gateway 加密托管，永不回显明文。</p>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {admin && (
                <>
                  <Button size="sm" variant="primary" onClick={() => setBindModalMachines([selected])}>
                    {selected.ssh_credential ? "更换受管凭据" : "绑定受管凭据"}
                  </Button>
                  <Button
                    size="sm"
                    disabled={verifyingSSH || (!selected.ssh_credential && !selected.login_accounts?.length)}
                    onClick={() => void runVerifySSH([selected.asset_id])}
                  >
                    {verifyingSSH ? "验证中…" : "测试 SSH 连通"}
                  </Button>
                  <Button
                    size="sm"
                    disabled={verifyingSSH || (!selected.ssh_credential && !selected.login_accounts?.length)}
                    onClick={() => setSshInspectModalMachines([selected])}
                  >
                    受管 SSH 巡检
                  </Button>
                </>
              )}
              <Button
                size="sm"
                disabled={!canShowMachineSSHActions(selected).ok}
                title={canShowMachineSSHActions(selected).reason}
                onClick={() => setSshTerminalMachine(selected)}
              >
                SSH 终端
              </Button>
              <Button
                size="sm"
                disabled={!canShowMachineSSHActions(selected).ok}
                title={canShowMachineSSHActions(selected).reason}
                onClick={() => setSftpBrowserMachine(selected)}
              >
                文件浏览
              </Button>
              {admin && selected.ssh_credential && (
                <Button size="sm" variant="ghost" disabled={verifyingSSH} onClick={() => void runUnbindCredential([selected.asset_id])}>
                  解绑凭据
                </Button>
              )}
            </div>
          </div>
          {credError && <StatusBanner tone="error">{credError}</StatusBanner>}
          {credNotice && (
          <StatusBanner tone="info" className="flex flex-wrap items-center justify-between gap-2">
            <span>{credNotice}</span>
            {lastSshRun && onOpenInspection && (
              <Button
                type="button"
                size="sm"
                variant="link"
                className="h-auto p-0 text-xs"
                onClick={() => onOpenInspection(lastSshRun.id)}
              >
                查看巡检报告 →
              </Button>
            )}
          </StatusBanner>
        )}
          {verifyResults && verifyResults.some((r) => r.asset_id === selected.asset_id) && (() => {
            const item = verifyResults.find((r) => r.asset_id === selected.asset_id)!
            return (
              <StatusBanner tone={item.status === "ok" ? "success" : "error"}>
                {item.status === "ok"
                  ? `SSH 连通正常（${item.duration_ms}ms）：主机名 ${item.hostname || "-"}，系统 ${item.os || "-"}`
                  : `SSH 验证失败（${item.error_code || "error"}）：${item.message || "无法连接"}`}
              </StatusBanner>
            )
          })()}
          {selected.ssh_credential ? (
            <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-muted/30 p-3 text-sm">
              <Badge variant={selected.ssh_credential.credential_state === "active" ? "success" : "warning"}>
                {selected.ssh_credential.credential_state === "active" ? "已绑定受管凭据" : "凭据异常"}
              </Badge>
              <span className="font-mono font-medium">{selected.ssh_credential.credential_name || selected.ssh_credential.credential_id}</span>
              <span className="font-mono text-xs text-muted-foreground">端口 {selected.ssh_credential.ssh_port}</span>
              {selected.ssh_credential.username && <span className="font-mono text-xs text-muted-foreground">覆盖用户 {selected.ssh_credential.username}</span>}
            </div>
          ) : selected.login_accounts?.length ? (
            <ul>{selected.login_accounts.map(login => <li className="text-sm" key={login.credential_id}>{login.username} · 已保存（历史独立保险库）</li>)}</ul>
          ) : (
            <p className="text-sm text-muted-foreground">
              {admin
                ? "尚无受管 SSH 凭据绑定。点击右上角「绑定受管凭据」即可复用凭据中心的通用密钥（opaque）并支持一对多统一轮换。"
                : "当前机器尚未绑定受管 SSH 凭据，请联系管理员在机器详情页绑定。"}
            </p>
          )}
        </section>
        <AssetNodeLinks key={selected.asset_id} machineId={selected.asset_id} session={session} open={nodesOpen} onOpenChange={(open) => {
          setNodesOpen(open)
          if (open && !admin) refresh()
        }} />
      </>}
      {machines && ((admin && screen.page === "create") || (screen.page === "edit" && selected && (admin || Boolean(selected.cluster && selected.instance)))) && <MachineForm initialKind={kind === "vm" ? "vm" : "physical"} key={selected?.asset_id ?? ""}
        machine={selected} machines={machines} online={online} onCancel={() => selected ? detail(selected.asset_id) : back()}
        onReload={refresh} onSaved={(id) => { detail(id); refresh() }} />}
      {admin && (
        <MachineCredentialBindModal
          open={Boolean(bindModalMachines && bindModalMachines.length > 0)}
          session={session}
          machines={bindModalMachines ?? []}
          targets={directory ?? targets}
          onClose={() => setBindModalMachines(null)}
          onBound={(notice) => {
            if (notice) setCredNotice(notice)
            setSelectedIds([])
            refresh()
          }}
        />
      )}
      {admin && (
        <MachineSSHInspectModal
          open={Boolean(sshInspectModalMachines && sshInspectModalMachines.length > 0)}
          session={session}
          machines={sshInspectModalMachines ?? []}
          onClose={() => setSshInspectModalMachines(null)}
          onCompleted={(notice, run) => {
            setCredError("")
            setCredNotice(notice)
            setLastSshRun(run ?? null)
            setSelectedIds([])
            monitorOverview.refresh()
          }}
        />
      )}
      <MachineSSHTerminalModal
        open={Boolean(sshTerminalMachine)}
        session={session}
        machine={sshTerminalMachine}
        machines={machines ?? []}
        onClose={() => setSshTerminalMachine(null)}
      />
      <MachineSFTPBrowserModal
        open={Boolean(sftpBrowserMachine)}
        session={session}
        machine={sftpBrowserMachine}
        onClose={() => setSftpBrowserMachine(null)}
      />
    </section>
  )
}

function MachineDetail({ machine, machines, snapshot, target, monitorTarget, onBack, onSelect, onEdit, onDelete, confirmDelete, deleting, onConfirmDelete, onCancelDelete, origin, renderTargetAction }: {
  machine: Machine; machines: Machine[]; snapshot?: MonitorResourceSnapshot | null; target?: Target; monitorTarget?: Target; onBack: () => void; onSelect: (id: string) => void
  onEdit?: () => void; onDelete?: () => void; confirmDelete?: boolean; deleting?: boolean; onConfirmDelete?: () => void; onCancelDelete?: () => void
  origin: MachinePage; renderTargetAction: RenderAssetTargetAction
}) {
  const host = machines.find((m) => m.kind === "physical" && m.asset_id === machine.host_asset_id)
  const children = machines.filter((m) => m.kind === "vm" && m.host_asset_id === machine.asset_id)
  const lastSeen = target?.last_seen || machine.last_seen
  const health = classifyMachineHealth(snapshot)
  const topProcs = extractTopProcesses(snapshot, 5)
  const facts = [
    ["资产编号", machine.asset_id], ["类型", kindLabel[machine.kind]], ["管理地址", machine.address || "未登记"], ["运行状态", health.label],
    ["实时 CPU", snapshot?.cpu_percent != null ? `${snapshot.cpu_percent.toFixed(1)}%` : "待采集"],
    ["实时内存", snapshot?.memory_percent != null ? `${snapshot.memory_percent.toFixed(1)}%${formatGiBUsage(snapshot.memory_used_bytes, snapshot.memory_total_bytes) ? ` (${formatGiBUsage(snapshot.memory_used_bytes, snapshot.memory_total_bytes)})` : ""}` : "待采集"],
    ["实时存储", snapshot?.disk_percent != null ? `${snapshot.disk_percent.toFixed(1)}%${formatGiBUsage(snapshot.disk_used_bytes, snapshot.disk_total_bytes) ? ` (${formatGiBUsage(snapshot.disk_used_bytes, snapshot.disk_total_bytes)})` : ""}` : "待采集"],
    ["主要进程", topProcs.length > 0 ? topProcs.join("、") : "暂无进程样本"],
    ...(snapshot?.collected_at_ms ? [["最近采集", new Date(snapshot.collected_at_ms).toLocaleString("zh-CN", { hour12: false })]] : []),
    ["标签", machine.tags?.join("、") || "未打标签"],
    ["录入时间", formatMachineCreatedDetail(machine.created_at)],
    ...capacities.map(({ key, label, unit }) => [label, machine[key] == null ? "未登记" : `${machine[key]} ${unit}`]),
    ["中转 Agent", bindingKey(machine) ? `${machine.cluster}/${machine.instance}（${connection(machine, target)}）` : "未关联"],
    ...(lastSeen ? [["最后在线", lastSeen]] : []),
  ]
  const relation = (m: Machine) => <Button key={m.asset_id} size="sm" className="max-w-full whitespace-normal break-all text-left" onClick={() => onSelect(m.asset_id)}>{m.name} · {m.asset_id}</Button>
  return <div className="space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="break-all font-semibold">{machine.name}</h3>
      <div className="flex flex-wrap gap-2">
        <Button size="sm" onClick={onBack}>返回资产列表</Button>
        {onEdit && <Button variant="primary" size="sm" onClick={onEdit}>编辑机器</Button>}
        {onDelete && !confirmDelete && <Button variant="danger-outline" size="sm" onClick={onDelete}>删除机器</Button>}
        {confirmDelete && (
          <>
            <Button variant="danger" size="sm" disabled={deleting} onClick={onConfirmDelete}>
              {deleting ? "删除中…" : "确认删除"}
            </Button>
            <Button variant="ghost" size="sm" disabled={deleting} onClick={onCancelDelete}>取消</Button>
          </>
        )}
      </div></div>
    <dl className="grid grid-cols-2 gap-4 rounded-lg border p-4 sm:grid-cols-3 lg:grid-cols-4">{facts.map(([label, value]) => <div key={label} className="min-w-0">
      <dt className="text-xs text-muted-foreground">{label}</dt><dd className="mt-1 break-all text-sm">{value}</dd></div>)}</dl>
    <div className="space-y-2"><h4 className="text-sm font-medium">{machine.kind === "vm" ? "宿主物理机" : "名下虚拟机"}</h4>
      <div className="flex flex-wrap gap-2 text-sm text-muted-foreground">{machine.kind === "vm" ? host ? relation(host) : "暂无可查看的宿主" : children.length ? children.map(relation) : "暂无可见虚拟机"}</div></div>
    {bindingKey(machine) ? <div className="flex flex-wrap gap-2">
      {renderTargetAction({ target, origin, tab: "overview", label: "进入目标运维" })}
      {renderTargetAction({
        target: monitorTarget ?? target,
        origin,
        tab: "monitor",
        label: target ? "查看机器资源与告警" : "查看历史机器资源与告警",
      })}
      {renderTargetAction({ target, origin, tab: "credentials", label: "查看当前目标可用凭据" })}
    </div> : <p className="text-xs text-muted-foreground">配置采集目标后可进入目标运维、机器资源和查看凭据（目标离线时仍可查阅历史指标与告警）。</p>}
  </div>
}

function MachineForm({ initialKind, machine, machines, online, onCancel, onSaved, onReload }: {
  initialKind: Machine["kind"]
  machine?: Machine; machines: Machine[]; online: Map<string, Target>; onCancel: () => void; onSaved: (id: string) => void; onReload: () => void
}) {
  const [kind, setKind] = useState(machine?.kind ?? initialKind)
  const savedBinding = machine ? bindingKey(machine) : ""
  const [binding, setBinding] = useState(savedBinding)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const unavailable = Boolean(binding && !online.has(binding) && binding !== savedBinding)
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || unavailable) return
    const data = new FormData(event.currentTarget)
    const field = (key: string) => String(data.get(key) ?? "").trim()
    const asset_id = field("asset_id"), name = field("name")
    if (!asset_id || !name) { setError("请填写资产编号和显示名称。"); return }
    const capacity: Partial<Pick<Machine, (typeof capacities)[number]["key"]>> = {}
    for (const { key, label } of capacities) {
      if (!field(key)) continue
      const value = Number(field(key))
      if (!Number.isFinite(value) || value <= 0 || (key === "cpu_count" && !Number.isInteger(value))) {
        setError(`${label}须为${key === "cpu_count" ? "正整数" : "正数"}。`); return
      }
      capacity[key] = value
    }
    const target = online.get(binding) ?? (binding && binding === savedBinding ? machine : undefined)
    const created_at = resolveMachineCreatedAtPayload(field("created_at"), machine?.created_at)
    const next = { asset_id, name, kind, tags: field("tags").split(/[,，、\s]+/u).filter(Boolean), address: field("address"), ...capacity,
      host_asset_id: kind === "vm" ? field("host_asset_id") || undefined : undefined, cluster: target?.cluster, instance: target?.instance,
      ...(created_at ? { created_at } : {}) }
    setBusy(true)
    setError("")
    try {
      await assetRequest("machines", machine ? { action: "update", machine: next, expected_revision: machine.revision } : { action: "create", machine: next })
      onSaved(asset_id)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally { setBusy(false) }
  }
  return <form data-assist-scope="asset-entry" onSubmit={save} className="space-y-4">
    <h3 className="font-semibold">{machine ? "编辑机器" : "手工新增机器"}</h3>
    <fieldset disabled={busy} className="grid min-w-0 gap-3 text-xs text-muted-foreground sm:grid-cols-2 lg:grid-cols-3 [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1.5">
      <label>资产编号（必填）<Input name="asset_id" required readOnly={!!machine} defaultValue={machine?.asset_id} /></label>
      <label>显示名称（必填）<Input name="name" required defaultValue={machine?.name} /></label>
      <label>机器类型<Select aria-label="机器类型" value={kind} onChange={(e) => setKind(e.target.value as Machine["kind"])}><option value="physical">物理机</option><option value="vm">虚拟机</option></Select></label>
      <label>自定义标签（支持 key=value，空格或逗号分隔）<Input name="tags" placeholder="例如：院系=计算机 机房=A1 用途=数据库" defaultValue={machine?.tags?.join(" ") ?? ""} /></label>
      <label>管理地址<Input name="address" placeholder="IP 或主机名" defaultValue={machine?.address} /></label>
      <label>录入时间（选填，留空默认当前时间）<Input name="created_at" type="date" defaultValue={toMachineDateInput(machine?.created_at)} /></label>
      {capacities.map(({ key, label, unit }) => <label key={key}>{label}（{unit}）<Input name={key} type="number" min={key === "cpu_count" ? 1 : 0} step={key === "cpu_count" ? 1 : "any"} defaultValue={machine?.[key] ?? ""} /></label>)}
      {kind === "vm" && <label>宿主物理机<Select aria-label="宿主物理机" name="host_asset_id" defaultValue={machine?.host_asset_id ?? ""}><option value="">未登记宿主</option>
        {machines.filter((m) => m.kind === "physical" && m.asset_id !== machine?.asset_id).map((m) => <option key={m.asset_id} value={m.asset_id}>{m.name} · {m.asset_id}</option>)}
      </Select></label>}
      <label>关联 Agent 目标<Select aria-label="关联 Agent 目标" value={binding} onChange={(e) => setBinding(e.target.value)}><option value="">不关联目标</option>
        {savedBinding && !online.has(savedBinding) && <option value={savedBinding}>{machine?.cluster}/{machine?.instance}（已保存，离线）</option>}
        {unavailable && <option value={binding} disabled>所选目标已离线，请重新选择</option>}
        {Array.from(online, ([key, t]) => <option key={key} value={key}>{t.cluster}/{t.instance}</option>)}
      </Select></label>
    </fieldset>
    {error && <StatusBanner tone="error" className="space-y-2"><p className="break-words">{error}</p><Button type="button" size="sm" disabled={busy} onClick={onReload}>放弃草稿并重新读取资产</Button></StatusBanner>}
    <div className="flex flex-wrap gap-2"><Button type="submit" size="sm" variant="primary" disabled={busy || unavailable}>{busy ? "正在保存…" : "保存机器"}</Button><Button type="button" size="sm" disabled={busy} onClick={onCancel}>取消</Button></div>
  </form>
}
