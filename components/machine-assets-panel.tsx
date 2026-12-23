"use client"

import { useEffect, useMemo, useState, type FormEvent } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { assetGet, assetPost } from "@/lib/assets"
import {
  Badge,
  Button,
  Card,
  Checkbox,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  EmptyState,
  FilterBar,
  Input,
  Modal,
  PageHeader,
  SegmentedControl,
  Select,
  Skeleton,
  StatusBanner,
  type ColumnDef,
  type DataTableRowAction,
} from "./ui"
import { ChevronDown, Upload } from "lucide-react"
import { formatMachineCreatedDate, resolveMachineCreatedAtPayload, toMachineDateInput } from "@/lib/machine-created-at"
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
import { canShowMachineSSHActions } from "@/lib/machine-ssh"
import { triggerMonitorRun, type MonitorResourceSnapshot, type MonitorRunRecord } from "@/lib/monitor-engine"
import {
  buildUnifiedMachineRows,
  classifyMachineAssetType,
  classifyMachineConnectivity,
  classifyMachineLifecycle,
  extractTopProcesses,
  filterDisplayMachineTags,
  formatGiBUsage,
  summarizeMachineResources,
  type MachineConnectivityBucket,
  type MachineLifecycleBucket,
  type MachineOSBucket,
  type UnifiedMachineRow,
} from "@/lib/machine-resource-summary"
import { useMonitorOverview } from "@/lib/use-monitor-overview"
import { BUILTIN_L2_MANIFESTS, builtinSkillSlugFromManifest } from "@/lib/plugins/types"
import type { MachinePage, RenderAssetTargetAction } from "./asset-inventory"
import { MachineDetailView } from "./machine-detail-view"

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
type MachineLifecycleFilter = "all" | MachineLifecycleBucket
type MachineOSFilter = "all" | MachineOSBucket
type MachineReachFilter = "all" | MachineConnectivityBucket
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
const lifecycleFilterOptions: readonly { value: MachineLifecycleFilter; label: string }[] = [
  { value: "all", label: "全部" },
  { value: "active", label: "在用" },
  { value: "inactive", label: "已停用" },
  { value: "unknown", label: "未标注" },
]
const reachFilterOptions: readonly { value: MachineReachFilter; label: string }[] = [
  { value: "all", label: "全部连通性" },
  { value: "reachable", label: "已连通" },
  { value: "unreachable", label: "不通/异常" },
  { value: "unprobed", label: "未探测" },
]
const credFilterOptions = [
  { value: "all", label: "全部凭据" },
  { value: "bound", label: "已绑 SSH" },
  { value: "unbound", label: "缺凭据" },
] as const
type MachineCredFilter = (typeof credFilterOptions)[number]["value"]

function chunkIds(ids: string[], size = 100): string[][] {
  const out: string[][] = []
  for (let i = 0; i < ids.length; i += size) out.push(ids.slice(i, i + size))
  return out
}

function shortTypeLabel(osLabel: string, kindLabel: string): string {
  const os = osLabel === "Windows" ? "Win" : osLabel === "网络设备" ? "网络" : osLabel
  const k = kindLabel === "虚拟机" ? "虚" : kindLabel === "物理机" ? "物" : kindLabel
  return os === "网络" ? "网络" : `${os}·${k}`
}
const osFilterOptions: readonly { value: MachineOSFilter; label: string }[] = [
  { value: "all", label: "全部系统" },
  { value: "linux", label: "Linux" },
  { value: "windows", label: "Windows" },
  { value: "network", label: "网络设备" },
  { value: "other", label: "其他/未知" },
]
const kindSelectOptions: readonly { value: Machine["kind"] | "all"; label: string }[] = [
  { value: "all", label: "全部形态" },
  { value: "physical", label: "物理机" },
  { value: "vm", label: "虚拟机" },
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
  const [lifecycleFilter, setLifecycleFilter] = useState<MachineLifecycleFilter>("all")
  const [osFilter, setOsFilter] = useState<MachineOSFilter>("all")
  const [reachFilter, setReachFilter] = useState<MachineReachFilter>("all")
  const [credFilter, setCredFilter] = useState<MachineCredFilter>("all")
  const [targetFilter, setTargetFilter] = useState<string>("all")
  const [coreOnly, setCoreOnly] = useState(false)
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
  const [batchBusy, setBatchBusy] = useState(false)
  const [lifecycleBusyId, setLifecycleBusyId] = useState<string | null>(null)
  const [tagModalIds, setTagModalIds] = useState<string[] | null>(null)
  const [tagAddInput, setTagAddInput] = useState("")
  const [tagRemoveInput, setTagRemoveInput] = useState("")
  const [confirmDeleteIds, setConfirmDeleteIds] = useState<string[] | null>(null)
  const [verifyResults, setVerifyResults] = useState<MachineSSHVerifyResult[] | null>(null)
  const [page, setPage] = useState<number>(initialPage?.page ?? 1)
  const [pageSize, setPageSize] = useState<number>(initialPage?.pageSize ?? DEFAULT_MACHINE_PAGE_SIZE)

  const monitorOverview = useMonitorOverview(session, { range: "24h" })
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
        const result = await assetGet<{ machines: Machine[] }>("machines")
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
  const availableTargets = useMemo(() => {
    const keys = new Set<string>()
    for (const m of machines ?? []) {
      if (m.cluster && m.instance) keys.add(`${m.cluster}/${m.instance}`)
    }
    return [...keys].sort()
  }, [machines])
  const term = query.trim().toLowerCase()
  const fleetStats = useMemo(() => {
    let activeCount = 0
    let inactiveCount = 0
    let unknownCount = 0
    let reachableCount = 0
    let unreachableCount = 0
    let unprobedCount = 0
    for (const m of machines ?? []) {
      const life = classifyMachineLifecycle(m.tags)
      if (life.bucket === "active") activeCount++
      else if (life.bucket === "inactive") inactiveCount++
      else unknownCount++
      const conn = classifyMachineConnectivity(m, snapshotByAssetId.get(m.asset_id)?.snapshot)
      if (conn.bucket === "reachable") reachableCount++
      else if (conn.bucket === "unreachable") unreachableCount++
      else unprobedCount++
    }
    return { activeCount, inactiveCount, unknownCount, reachableCount, unreachableCount, unprobedCount }
  }, [machines, snapshotByAssetId])

  const filtered = screen.page === "list" ? (machines?.filter((m) => {
    if (kind !== "all" && m.kind !== kind) return false
    const life = classifyMachineLifecycle(m.tags)
    if (lifecycleFilter !== "all" && life.bucket !== lifecycleFilter) return false
    const assetType = classifyMachineAssetType(m)
    if (osFilter !== "all" && assetType.osBucket !== osFilter) return false
    if (coreOnly && !assetType.isCore) return false
    const hasCred = Boolean(m.ssh_credential?.credential_id || m.login_accounts?.length)
    if (credFilter === "bound" && !hasCred) return false
    if (credFilter === "unbound" && hasCred) return false
    const targetRef = m.cluster && m.instance ? `${m.cluster}/${m.instance}` : ""
    if (targetFilter === "__unbound__" && targetRef) return false
    if (targetFilter !== "all" && targetFilter !== "__unbound__" && targetRef !== targetFilter) return false
    if (reachFilter !== "all") {
      const conn = classifyMachineConnectivity(m, snapshotByAssetId.get(m.asset_id)?.snapshot)
      if (conn.bucket !== reachFilter) return false
    }
    if (!selectedTags.every(tag => m.tags?.includes(tag))) return false
    return [...(m.tags ?? []), m.asset_id, m.name, m.address, m.cluster && `${m.cluster}/${m.instance}`, assetType.osLabel, life.label].some((field) => field?.toLowerCase().includes(term))
  }) ?? []).sort((a, b) => {
    const aLife = classifyMachineLifecycle(a.tags).bucket === "inactive" ? 1 : 0
    const bLife = classifyMachineLifecycle(b.tags).bucket === "inactive" ? 1 : 0
    if (aLife !== bLife) return aLife - bLife
    const reachRank = (m: Machine) => {
      const bucket = classifyMachineConnectivity(m, snapshotByAssetId.get(m.asset_id)?.snapshot).bucket
      if (bucket === "reachable") return 0
      if (bucket === "unreachable") return 1
      return 2
    }
    const ra = reachRank(a)
    const rb = reachRank(b)
    if (ra !== rb) return ra - rb
    const aCore = classifyMachineAssetType(a).isCore ? 0 : 1
    const bCore = classifyMachineAssetType(b).isCore ? 0 : 1
    if (aCore !== bCore) return aCore - bCore
    return a.name.localeCompare(b.name, "zh-CN")
  }) : []
  const paged = paginateItems(filtered, page, pageSize)

  async function inspectSingleMachine(m: Machine) {
    if (inspectingId) return
    const relay = online.get(bindingKey(m))
    if (!relay) {
      setCredError(`${m.name} 暂无法探测：中转采集节点离线或未绑定`)
      return
    }
    if (!m.address?.trim()) {
      setCredError(`${m.name} 暂无法探测：未登记管理地址（IP/主机名）`)
      return
    }
    const isSshMode = canShowMachineSSHActions(m).ok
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
      setCredNotice(
        isSshMode
          ? `已完成 ${m.name} 的受管 SSH 巡检，连通性与 CPU / 内存 / 存储 / 进程指标已刷新。`
          : `已完成 ${m.name} 的 TCP 端口连通性探活，最新通断结果与开放端口已刷新。`,
      )
      monitorOverview.refresh()
    } catch (cause) {
      setCredError(`${m.name} 探测失败：${cause instanceof Error ? cause.message : String(cause)}`)
    } finally {
      setInspectingId(null)
    }
  }

  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds])
  const selectedMachines = (machines ?? []).filter((m) => selectedSet.has(m.asset_id))
  const allFilteredIds = useMemo(() => filtered.map((m) => m.asset_id), [filtered])
  const anyBusy = verifyingSSH || batchBusy

  async function runVerifySSH(ids: string[]) {
    if (!ids.length || verifyingSSH) return
    setVerifyingSSH(true)
    setCredError("")
    setCredNotice("")
    setVerifyResults(null)
    try {
      let total = 0
      let ok = 0
      let failed = 0
      const merged: MachineSSHVerifyResult[] = []
      for (const batch of chunkIds(ids)) {
        const res = await assetPost<{ total: number; ok: number; failed: number; results: MachineSSHVerifyResult[] }>("machines", {
          action: "verify_ssh",
          asset_ids: batch,
        })
        total += res.total ?? batch.length
        ok += res.ok ?? 0
        failed += res.failed ?? 0
        merged.push(...(res.results ?? []))
      }
      setVerifyResults(merged)
      setCredNotice(`SSH 连通性验证完成：共 ${total} 台，通过 ${ok} 台，失败 ${failed} 台。`)
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setVerifyingSSH(false)
    }
  }

  async function runSetLifecycle(ids: string[], state: "active" | "inactive", singleId?: string) {
    if (!ids.length || batchBusy) return
    setBatchBusy(true)
    if (singleId) setLifecycleBusyId(singleId)
    setCredError("")
    setCredNotice("")
    try {
      let updated = 0
      let unchanged = 0
      for (const batch of chunkIds(ids)) {
        const res = await assetPost<{ updated: number; unchanged: number }>("machines", {
          action: "set_lifecycle",
          asset_ids: batch,
          lifecycle_state: state,
        })
        updated += res.updated ?? 0
        unchanged += res.unchanged ?? 0
      }
      setCredNotice(
        `已${state === "inactive" ? "标记下线（已停用）" : "恢复在用"} ${updated} 台机器${unchanged > 0 ? `（${unchanged} 台原已是目标状态）` : ""}。`,
      )
      if (!singleId) setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBatchBusy(false)
      setLifecycleBusyId(null)
    }
  }

  async function runSetTags(ids: string[], addRaw: string, removeRaw: string) {
    const parse = (raw: string) => raw.split(/[,，、\s]+/u).map((s) => s.trim()).filter(Boolean)
    const addTags = parse(addRaw)
    const removeTags = parse(removeRaw)
    if (!addTags.length && !removeTags.length) {
      setCredError("请至少填写要添加或要移除的标签。")
      return
    }
    if (!ids.length || batchBusy) return
    setBatchBusy(true)
    setCredError("")
    setCredNotice("")
    try {
      let updated = 0
      let unchanged = 0
      for (const batch of chunkIds(ids)) {
        const res = await assetPost<{ updated: number; unchanged: number }>("machines", {
          action: "set_tags",
          asset_ids: batch,
          ...(addTags.length ? { add_tags: addTags } : {}),
          ...(removeTags.length ? { remove_tags: removeTags } : {}),
        })
        updated += res.updated ?? 0
        unchanged += res.unchanged ?? 0
      }
      setTagModalIds(null)
      setTagAddInput("")
      setTagRemoveInput("")
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      setCredNotice(`已更新 ${updated} 台机器标签${unchanged > 0 ? `（${unchanged} 台无变化）` : ""}。`)
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBatchBusy(false)
    }
  }

  const [deleting, setDeleting] = useState(false)

  async function runDeleteMachines(ids: string[]) {
    if (!ids.length || deleting) return
    setDeleting(true)
    setCredError("")
    setCredNotice("")
    try {
      let deleted = 0
      for (const batch of chunkIds(ids)) {
        const res = await assetPost<{ deleted: number; asset_ids?: string[] }>("machines", {
          action: "delete",
          asset_ids: batch,
        })
        deleted += res.deleted ?? 0
      }
      setConfirmDeleteIds(null)
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      setCredNotice(`已删除 ${deleted} 台机器资产。`)
      if (screen.page === "detail") back()
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setDeleting(false)
    }
  }

  async function runUnbindCredential(ids: string[]) {
    if (!ids.length || anyBusy) return
    setBatchBusy(true)
    setCredError("")
    setCredNotice("")
    try {
      let unbound = 0
      for (const batch of chunkIds(ids)) {
        const res = await assetPost<{ unbound: number }>("machines", {
          action: "unbind_credential",
          asset_ids: batch,
        })
        unbound += res.unbound ?? 0
      }
      setCredNotice(`已解除 ${unbound} 台机器的受管 SSH 凭据绑定。`)
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      refresh()
    } catch (cause) {
      setCredError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBatchBusy(false)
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
        description="主机资产登记、连通探测与生命周期管理。"
        actions={
          <>
            {admin && screen.page === "create" && <Button size="sm" onClick={() => setScreen({ page: "text" })}>文本导入</Button>}
            {screen.page === "list" && <>
              <Button size="sm" onClick={refresh} disabled={Boolean(inspectingId) || (!machines && !readError)}>刷新</Button>
              {admin && <>
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button size="sm" disabled={!machines} className="gap-1">
                      <Upload className="size-3.5" aria-hidden="true" />
                      <span>导入</span>
                      <ChevronDown className="size-3 opacity-70" aria-hidden="true" />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem onSelect={() => setScreen({ page: "csv" })}>CSV 导入</DropdownMenuItem>
                    <DropdownMenuItem onSelect={() => setScreen({ page: "text" })}>文本粘贴导入</DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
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
        <FilterBar className="justify-between gap-1.5 p-2">
          <div className="flex flex-wrap items-center gap-1.5">
            <SegmentedControl ariaLabel="在用状态" value={lifecycleFilter} options={lifecycleFilterOptions} onChange={(next) => { setLifecycleFilter(next); setPage(1) }} />
            <SegmentedControl ariaLabel="连通性筛选" value={reachFilter} options={reachFilterOptions} onChange={(next) => { setReachFilter(next); setPage(1) }} />
            <Select scale="sm" aria-label="系统类型" value={osFilter} onChange={(e) => { setOsFilter(e.target.value as MachineOSFilter); setPage(1) }}>
              {osFilterOptions.map((opt) => <option key={opt.value} value={opt.value}>{opt.label}</option>)}
            </Select>
            <Select scale="sm" aria-label="机器形态" value={kind} onChange={(e) => { setKind(e.target.value as Machine["kind"] | "all"); setPage(1) }}>
              {kindSelectOptions.map((opt) => <option key={opt.value} value={opt.value}>{opt.label}</option>)}
            </Select>
            <Select scale="sm" aria-label="SSH 凭据" value={credFilter} onChange={(e) => { setCredFilter(e.target.value as MachineCredFilter); setPage(1) }}>
              {credFilterOptions.map((opt) => <option key={opt.value} value={opt.value}>{opt.label}</option>)}
            </Select>
            {availableTargets.length > 0 && (
              <Select scale="sm" aria-label="关联 Agent" value={targetFilter} onChange={(e) => { setTargetFilter(e.target.value); setPage(1) }}>
                <option value="all">全部目标</option>
                <option value="__unbound__">未绑定目标</option>
                {availableTargets.map((key) => <option key={key} value={key}>{key}</option>)}
              </Select>
            )}
            <label className="inline-flex items-center gap-1 text-xs text-muted-foreground">
              <Checkbox checked={coreOnly} onChange={(e) => { setCoreOnly(e.target.checked); setPage(1) }} />
              <span>仅重点</span>
            </label>
          </div>
          <Input type="search" scale="sm" className="w-full sm:w-56" aria-label="搜索机器" placeholder="搜索名称、IP、编号或标签" value={query} onChange={(e) => { setQuery(e.target.value); setPage(1) }} />
        </FilterBar>
        {availableTags.length > 0 && (
          <details open={selectedTags.length > 0} className="text-xs text-muted-foreground">
            <summary className="cursor-pointer select-none px-1 py-0.5 font-medium hover:text-foreground">
              按业务/区域标签筛选{selectedTags.length > 0 ? `（已选 ${selectedTags.length} 项）` : ""}
            </summary>
            <div className="mt-1.5 space-y-1.5 border-b border-border/60 pb-2">
              {Object.entries(groupedTags).map(([group, groupItems]) => (
                <div key={group} className="flex flex-wrap items-center gap-2 text-xs">
                  <span className="font-mono text-muted-foreground">{group}：</span>
                  {groupItems.map(tag => {
                    const eq = tag.indexOf("=")
                    const display = eq > 0 ? tag.slice(eq + 1) : tag
                    return <label key={tag} className="inline-flex items-center gap-1 text-foreground"><Checkbox checked={selectedTags.includes(tag)} onChange={e => { setSelectedTags(current => e.target.checked ? [...current, tag] : current.filter(t => t !== tag)); setPage(1) }} /><span className="font-mono text-xs">{display}</span></label>
                  })}
                </div>
              ))}
              {selectedTags.length > 0 && <Button size="sm" variant="ghost" onClick={() => { setSelectedTags([]); setPage(1) }}>清除标签</Button>}
            </div>
          </details>
        )}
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
            <DataTable<MachineSSHVerifyResult, unknown>
              bordered={false}
              density="compact"
              headerClassName="bg-muted/40"
              data={verifyResults}
              getRowId={(r) => r.asset_id}
              columns={[
                {
                  id: "machine",
                  accessorKey: "name",
                  header: "机器",
                  meta: { cellClassName: "text-xs font-medium" },
                  cell: ({ row }) => (
                    <>
                      {row.original.name || row.original.asset_id}
                      <span className="block font-mono text-muted-foreground">{row.original.asset_id}</span>
                    </>
                  ),
                },
                {
                  id: "address",
                  header: "地址 / 端口",
                  meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                  cell: ({ row }) => `${row.original.address || "-"}:${row.original.ssh_port}`,
                },
                {
                  id: "status",
                  accessorKey: "status",
                  header: "结果",
                  meta: { cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => (
                    <Badge variant={row.original.status === "ok" ? "success" : "danger"}>
                      {row.original.status === "ok" ? "连通" : "失败"}
                    </Badge>
                  ),
                },
                {
                  id: "detail",
                  header: "主机名 / 系统或原因",
                  meta: { cellClassName: "text-xs" },
                  cell: ({ row }) => {
                    const r = row.original
                    return r.status === "ok"
                      ? `${r.hostname || "-"} · ${r.os || ""}`
                      : `${r.error_code ? `[${r.error_code}] ` : ""}${r.message || "验证失败"}`
                  },
                },
                {
                  id: "duration",
                  accessorKey: "duration_ms",
                  header: "耗时",
                  meta: { cellClassName: "whitespace-nowrap font-mono text-xs text-muted-foreground" },
                  cell: ({ row }) => `${row.original.duration_ms}ms`,
                },
              ]}
            />
          </Card>
        )}
        {filtered.length ? <>
          <DataTable<Machine, unknown>
            density="compact"
            stickyHeader
            maxHeightClassName="max-h-[calc(100dvh-16rem)]"
            columnToggle
            headerClassName="bg-muted/40"
            data={paged.items}
            getRowId={(m) => m.asset_id}
            selectedIds={admin ? selectedIds : undefined}
            onSelectedIdsChange={admin ? setSelectedIds : undefined}
            allFilteredIds={admin ? allFilteredIds : undefined}
            selectionUnit="台机器"
            toolbarMeta={
              <span>
                在用 <strong className="font-mono text-foreground">{fleetStats.activeCount}</strong> · 停用{" "}
                <strong className="font-mono text-foreground">{fleetStats.inactiveCount}</strong>
                {fleetStats.unknownCount > 0 && (
                  <> · 未标注 <strong className="font-mono text-warning">{fleetStats.unknownCount}</strong></>
                )}{" "}
                · 连通 <strong className="font-mono text-success">{fleetStats.reachableCount}</strong> · 异常{" "}
                <strong className="font-mono text-destructive">{fleetStats.unreachableCount}</strong>
                {filtered.length !== machines.length ? ` · 筛选命中 ${filtered.length} 台` : ""}
              </span>
            }
            exportCsv={{
              filename: "doops-machines.csv",
              rows: selectedMachines.length > 0 ? selectedMachines : filtered,
              columns: [
                { header: "资产编号", value: (m) => m.asset_id },
                { header: "名称", value: (m) => m.name },
                { header: "IP / 地址", value: (m) => m.address },
                { header: "系统类型", value: (m) => classifyMachineAssetType(m).osLabel },
                { header: "形态", value: (m) => kindLabel[m.kind] },
                { header: "在用状态", value: (m) => classifyMachineLifecycle(m.tags).label },
                { header: "连通性", value: (m) => classifyMachineConnectivity(m, snapshotByAssetId.get(m.asset_id)?.snapshot).label },
                { header: "CPU%", value: (m) => { const v = snapshotByAssetId.get(m.asset_id)?.snapshot?.cpu_percent; return v != null ? v.toFixed(1) : "" } },
                { header: "内存%", value: (m) => { const v = snapshotByAssetId.get(m.asset_id)?.snapshot?.memory_percent; return v != null ? v.toFixed(1) : "" } },
                { header: "存储%", value: (m) => { const v = snapshotByAssetId.get(m.asset_id)?.snapshot?.disk_percent; return v != null ? v.toFixed(1) : "" } },
                { header: "SSH 凭据", value: (m) => m.ssh_credential?.credential_name || "" },
                { header: "关联 Agent", value: (m) => (m.cluster && m.instance ? `${m.cluster}/${m.instance}` : "") },
                { header: "标签", value: (m) => (m.tags ?? []).join(" ") },
                { header: "录入时间", value: (m) => formatMachineCreatedDate(m.created_at) },
              ],
            }}
            batchBar={({ selectedIds: ids }) => (
              <>
                <Button size="sm" variant="primary" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => setBindModalMachines(selectedMachines)}>
                  绑定 SSH
                </Button>
                <Button size="sm" variant="primary" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => setSshInspectModalMachines(selectedMachines)}>
                  SSH 巡检
                </Button>
                <Button size="sm" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => void runVerifySSH(ids)}>
                  {verifyingSSH ? "验证中…" : "验证连通"}
                </Button>
                <Button size="sm" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => void runSetLifecycle(ids, "inactive")}>
                  标记下线
                </Button>
                <Button size="sm" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => void runSetLifecycle(ids, "active")}>
                  恢复在用
                </Button>
                <Button size="sm" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => { setTagAddInput(""); setTagRemoveInput(""); setTagModalIds(ids) }}>
                  打标签
                </Button>
                <Button size="sm" variant="ghost" className="h-7 px-2 text-xs" disabled={anyBusy} onClick={() => void runUnbindCredential(ids)}>
                  解绑凭据
                </Button>
                <Button size="sm" variant="danger" className="h-7 px-2 text-xs" disabled={anyBusy || deleting} onClick={() => setConfirmDeleteIds(ids)}>
                  删除
                </Button>
              </>
            )}
            columns={
              [
                {
                  id: "name",
                  accessorKey: "name",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="机器 / IP" />,
                  meta: { label: "机器 / IP", hideable: false, cellClassName: "max-w-72" },
                  cell: ({ row }) => {
                    const m = row.original
                    const assetType = classifyMachineAssetType(m)
                    const displayTags = filterDisplayMachineTags(m.tags)
                    const tip = `${m.name}\nIP：${m.address || "未登记"}\n编号：${m.asset_id}\n录入时间：${formatMachineCreatedDate(m.created_at)}${displayTags.length ? `\n标签：${displayTags.join(", ")}` : ""}`
                    return (
                      <div className="flex min-w-0 items-center gap-1.5" title={tip}>
                        <button
                          type="button"
                          onClick={() => detail(m.asset_id)}
                          className="truncate text-left font-medium text-primary hover:underline"
                        >
                          {m.name}
                        </button>
                        {assetType.isCore && <Badge variant="warning" className="shrink-0">重点</Badge>}
                        <span className="hidden shrink-0 font-mono text-muted-foreground xl:inline">
                          {m.address || "—"}
                        </span>
                      </div>
                    )
                  },
                },
                {
                  id: "address",
                  accessorKey: "address",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="IP" />,
                  meta: { label: "IP 地址", defaultHidden: true, cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => row.original.address || "—",
                },
                {
                  id: "asset_type",
                  header: "类型",
                  enableSorting: false,
                  meta: { label: "系统 / 形态", cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => {
                    const assetType = classifyMachineAssetType(row.original)
                    return (
                      <Badge variant={assetType.osBucket === "linux" ? "outline" : "warning"} title={`${assetType.osLabel} · ${assetType.kindLabel}`}>
                        {shortTypeLabel(assetType.osLabel, assetType.kindLabel)}
                      </Badge>
                    )
                  },
                },
                {
                  id: "lifecycle",
                  header: "状态",
                  enableSorting: false,
                  meta: { label: "在用状态", cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => {
                    const lifecycle = classifyMachineLifecycle(row.original.tags)
                    return <Badge variant={lifecycle.variant}>{lifecycle.label}</Badge>
                  },
                },
                {
                  id: "connectivity",
                  header: "连通性",
                  enableSorting: false,
                  meta: { label: "连通性", cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => {
                    const m = row.original
                    const unified = snapshotByAssetId.get(m.asset_id)
                    const snap = unified?.snapshot ?? null
                    const connectivity = classifyMachineConnectivity(m, snap)
                    const hasSshCred = Boolean(m.ssh_credential?.credential_id || m.ssh_credential?.credential_name)
                    const isInactive = classifyMachineLifecycle(m.tags).bucket === "inactive"
                    const showMissingCredBadge = !hasSshCred && !isInactive && connectivity.label !== "未绑凭据"
                    const collectedTitle = snap?.collected_at_ms
                      ? `${connectivity.subLabel ? `${connectivity.subLabel}\n` : ""}最近探测：${new Date(snap.collected_at_ms).toLocaleString("zh-CN", { hour12: false })}${typeof snap.details?.detail === "string" && snap.details.detail ? `\n${snap.details.detail}` : ""}`
                      : unified?.unsampledReason || "尚未执行连通性探测或 SSH 巡检"
                    return (
                      <div className="flex items-center gap-1">
                        <Badge variant={connectivity.variant} title={collectedTitle}>{connectivity.label}</Badge>
                        {showMissingCredBadge && (
                          <Badge variant="warning" title="尚未绑定受管 SSH 凭据">缺凭据</Badge>
                        )}
                      </div>
                    )
                  },
                },
                {
                  id: "cpu",
                  accessorFn: (m) => snapshotByAssetId.get(m.asset_id)?.snapshot?.cpu_percent ?? -1,
                  header: ({ column }) => <DataTableColumnHeader column={column} title="CPU" />,
                  meta: { label: "CPU", align: "right", cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => {
                    const m = row.original
                    const snap = snapshotByAssetId.get(m.asset_id)?.snapshot ?? null
                    const cpuPct = snap?.cpu_percent ?? null
                    const cpuSub = snap?.cpu_total_cores != null ? `${snap.cpu_total_cores} 核` : m.cpu_count != null ? `${m.cpu_count} 核` : ""
                    return (
                      <span className={metricToneClass(cpuPct)} title={cpuSub || undefined}>
                        {cpuPct != null ? `${cpuPct.toFixed(1)}%` : cpuSub || "—"}
                      </span>
                    )
                  },
                },
                {
                  id: "memory",
                  accessorFn: (m) => snapshotByAssetId.get(m.asset_id)?.snapshot?.memory_percent ?? -1,
                  header: ({ column }) => <DataTableColumnHeader column={column} title="内存" />,
                  meta: { label: "内存", align: "right", cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => {
                    const m = row.original
                    const snap = snapshotByAssetId.get(m.asset_id)?.snapshot ?? null
                    const memPct = snap?.memory_percent ?? null
                    const memSub = formatGiBUsage(snap?.memory_used_bytes, snap?.memory_total_bytes) || (m.memory_gib != null ? `${m.memory_gib}G` : "")
                    return (
                      <span className={metricToneClass(memPct)} title={memSub || undefined}>
                        {memPct != null ? `${memPct.toFixed(1)}%` : memSub || "—"}
                      </span>
                    )
                  },
                },
                {
                  id: "disk",
                  accessorFn: (m) => snapshotByAssetId.get(m.asset_id)?.snapshot?.disk_percent ?? -1,
                  header: ({ column }) => <DataTableColumnHeader column={column} title="存储" />,
                  meta: { label: "存储", align: "right", cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => {
                    const m = row.original
                    const snap = snapshotByAssetId.get(m.asset_id)?.snapshot ?? null
                    const diskPct = snap?.disk_percent ?? null
                    const diskSub = formatGiBUsage(snap?.disk_used_bytes, snap?.disk_total_bytes) || (m.disk_gib != null ? `${m.disk_gib}G` : "")
                    return (
                      <span className={metricToneClass(diskPct)} title={diskSub || undefined}>
                        {diskPct != null ? `${diskPct.toFixed(1)}%` : diskSub || "—"}
                      </span>
                    )
                  },
                },
                {
                  id: "tags",
                  header: "标签",
                  enableSorting: false,
                  meta: { label: "标签", defaultHidden: true, cellClassName: "max-w-44 text-xs" },
                  cell: ({ row }) => {
                    const displayTags = filterDisplayMachineTags(row.original.tags)
                    return displayTags.length ? (
                      <DataTableEllipsis maxWidth="sm" mono title={displayTags.join(", ")}>
                        {displayTags.join(" ")}
                      </DataTableEllipsis>
                    ) : <span className="text-muted-foreground">—</span>
                  },
                },
                {
                  id: "procs",
                  header: "进程 / 端口",
                  enableSorting: false,
                  meta: { label: "进程 / 开放端口", defaultHidden: true, cellClassName: "max-w-40 text-xs" },
                  cell: ({ row }) => {
                    const m = row.original
                    const snap = snapshotByAssetId.get(m.asset_id)?.snapshot ?? null
                    const connectivity = classifyMachineConnectivity(m, snap)
                    const topProcs = extractTopProcesses(snap, 3)
                    if (topProcs.length > 0) {
                      return <DataTableEllipsis maxWidth="sm" mono>{topProcs.join(" ")}</DataTableEllipsis>
                    }
                    if (connectivity.openPorts.length > 0) {
                      return <DataTableEllipsis maxWidth="sm" mono>{connectivity.openPorts.slice(0, 6).map((p) => `:${p}`).join(" ")}</DataTableEllipsis>
                    }
                    return <span className="text-muted-foreground">—</span>
                  },
                },
                {
                  id: "ssh_cred",
                  header: "SSH 凭据",
                  enableSorting: false,
                  meta: { label: "SSH 凭据", defaultHidden: true, cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => row.original.ssh_credential?.credential_name || <Badge variant="warning">缺凭据</Badge>,
                },
                {
                  id: "target",
                  header: "关联 Agent",
                  enableSorting: false,
                  meta: { label: "关联 Agent", defaultHidden: true, cellClassName: "whitespace-nowrap font-mono text-xs" },
                  cell: ({ row }) => row.original.cluster && row.original.instance
                    ? `${row.original.cluster}/${row.original.instance}`
                    : <span className="text-muted-foreground">—</span>,
                },
                {
                  id: "created_at",
                  accessorKey: "created_at",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="录入时间" />,
                  meta: { label: "录入时间", defaultHidden: true, cellClassName: "whitespace-nowrap font-mono text-xs text-muted-foreground" },
                  cell: ({ row }) => formatMachineCreatedDate(row.original.created_at),
                },
                {
                  id: "actions",
                  header: "操作",
                  enableSorting: false,
                  meta: { label: "操作", hideable: false, align: "right", sticky: "right" },
                  cell: ({ row }) => {
                    const m = row.original
                    const relayTarget = online.get(bindingKey(m))
                    const sshGate = canShowMachineSSHActions(m)
                    const canProbe = Boolean(relayTarget && m.address?.trim())
                    const life = classifyMachineLifecycle(m.tags)
                    const primaryActions: DataTableRowAction[] = [
                      {
                        key: "inspect",
                        label: inspectingId === m.asset_id ? (sshGate.ok ? "巡检中…" : "探活中…") : sshGate.ok ? "巡检" : "探活",
                        disabled: Boolean(inspectingId) || !canProbe,
                        title: !relayTarget
                          ? "中转采集节点离线"
                          : !m.address?.trim()
                            ? "未登记管理地址"
                            : sshGate.ok
                              ? "立即发起受管 SSH 巡检"
                              : "立即发起 TCP 端口连通性探活",
                        onClick: () => void inspectSingleMachine(m),
                      },
                    ]
                    const overflowActions: DataTableRowAction[] = [
                      {
                        key: "detail",
                        label: "查看详情",
                        onClick: () => detail(m.asset_id),
                      },
                    ]
                    if (admin) {
                      overflowActions.push({
                        key: "lifecycle",
                        label: lifecycleBusyId === m.asset_id ? "保存中…" : life.bucket === "inactive" ? "恢复在用" : "标记下线",
                        disabled: batchBusy,
                        onClick: () => void runSetLifecycle([m.asset_id], life.bucket === "inactive" ? "active" : "inactive", m.asset_id),
                      })
                    }
                    if (onAskMachine) {
                      overflowActions.push({
                        key: "ask",
                        label: "AI 排查",
                        disabled: !relayTarget,
                        onClick: () => {
                          if (relayTarget) onAskMachine(m, relayTarget)
                        },
                      })
                    }
                    if (sshGate.ok) {
                      overflowActions.push({
                        key: "ssh",
                        label: "SSH 终端",
                        disabled: !relayTarget,
                        onClick: () => setSshTerminalMachine(m),
                      })
                      overflowActions.push({
                        key: "sftp",
                        label: "文件浏览",
                        disabled: !relayTarget,
                        onClick: () => setSftpBrowserMachine(m),
                      })
                    }
                    if (admin) {
                      overflowActions.push({
                        key: "bind",
                        label: m.ssh_credential ? "更换 SSH 凭据" : "绑定 SSH 凭据",
                        onClick: () => setBindModalMachines([m]),
                      })
                      overflowActions.push({
                        key: "delete",
                        label: "删除机器",
                        destructive: true,
                        separatorBefore: true,
                        onClick: () => setConfirmDeleteIds([m.asset_id]),
                      })
                    }
                    return <DataTableRowActions primary={primaryActions} items={overflowActions} />
                  },
                },
              ] satisfies ColumnDef<Machine, unknown>[]
            }
          />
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
          action={machines.length > 0 ? <Button size="sm" onClick={() => { setQuery(""); setKind("all"); setLifecycleFilter("all"); setOsFilter("all"); setReachFilter("all"); setCredFilter("all"); setTargetFilter("all"); setCoreOnly(false); setSelectedTags([]); setPage(1) }}>清除筛选</Button> : undefined}
        />}
      </>}
      {machines && "id" in screen && !selected && <div role="status" className="space-y-2 text-sm"><p>这台机器已不在当前可见资产中。</p><Button size="sm" onClick={back}>返回资产列表</Button></div>}
      {screen.page === "detail" && selected && machines && (
        <MachineDetailView
          session={session}
          admin={admin}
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
          nodesOpen={nodesOpen}
          onNodesOpenChange={(open) => {
            setNodesOpen(open)
            if (open && !admin) refresh()
          }}
          origin={{ section: "machines", machineId: selected.asset_id, kind, query, tags: selectedTags, nodesOpen, page: paged.page, pageSize: paged.pageSize }}
          renderTargetAction={renderTargetAction}
          onBack={back}
          onSelectMachine={detail}
          onEdit={(admin || Boolean(selected.cluster && selected.instance)) ? () => setScreen({ page: "edit", id: selected.asset_id }) : undefined}
          onToggleLifecycle={
            admin
              ? () => {
                  const life = classifyMachineLifecycle(selected.tags)
                  void runSetLifecycle([selected.asset_id], life.bucket === "inactive" ? "active" : "inactive", selected.asset_id)
                }
              : undefined
          }
          lifecycleBusy={lifecycleBusyId === selected.asset_id}
          lifecycleState={classifyMachineLifecycle(selected.tags).bucket}
          onDelete={admin ? () => setConfirmDeleteIds([selected.asset_id]) : undefined}
          deleting={deleting}
          onBindCredential={admin ? () => setBindModalMachines([selected]) : undefined}
          onVerifySSH={admin ? () => void runVerifySSH([selected.asset_id]) : undefined}
          onUnbindCredential={admin ? () => void runUnbindCredential([selected.asset_id]) : undefined}
          onOpenSshInspect={admin ? () => setSshInspectModalMachines([selected]) : undefined}
          onOpenSshTerminal={() => setSshTerminalMachine(selected)}
          onOpenSftpBrowser={() => setSftpBrowserMachine(selected)}
          onAskMachine={onAskMachine ? (m, t) => onAskMachine(selected, t) : undefined}
          onOpenInspection={onOpenInspection}
          verifyingSSH={verifyingSSH}
          verifyResult={verifyResults?.find((r) => r.asset_id === selected.asset_id) ?? null}
          credError={credError}
          credNotice={credNotice}
          lastSshRun={lastSshRun}
        />
      )}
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
      {admin && (
        <Modal
          open={Boolean(tagModalIds && tagModalIds.length > 0)}
          onClose={() => !batchBusy && setTagModalIds(null)}
          title={`批量编辑标签（${tagModalIds?.length ?? 0} 台机器）`}
          description="空格或逗号分隔，支持标签或 key=value；单台机器最多 20 个标签。"
          footer={
            <>
              <Button size="sm" disabled={batchBusy} onClick={() => setTagModalIds(null)}>取消</Button>
              <Button
                size="sm"
                variant="primary"
                disabled={batchBusy}
                onClick={() => tagModalIds && void runSetTags(tagModalIds, tagAddInput, tagRemoveInput)}
              >
                {batchBusy ? "保存中…" : "应用标签变更"}
              </Button>
            </>
          }
        >
          <div className="space-y-3 text-xs">
            <label className="grid gap-1.5">
              <span className="font-medium text-muted-foreground">添加标签</span>
              <Input
                placeholder="例如：sys=finance zone=dc-center"
                value={tagAddInput}
                onChange={(e) => setTagAddInput(e.target.value)}
              />
            </label>
            <label className="grid gap-1.5">
              <span className="font-medium text-muted-foreground">移除标签</span>
              <Input
                placeholder="例如：tier=temp old-tag"
                value={tagRemoveInput}
                onChange={(e) => setTagRemoveInput(e.target.value)}
              />
            </label>
          </div>
        </Modal>
      )}
      {admin && (
        <Modal
          open={Boolean(confirmDeleteIds && confirmDeleteIds.length > 0)}
          onClose={() => !deleting && setConfirmDeleteIds(null)}
          title={`确认删除 ${confirmDeleteIds?.length ?? 0} 台机器？`}
          description="删除后将移除机器台账记录及关联的 SSH 凭据绑定，不影响目标服务器本身。"
          footer={
            <>
              <Button size="sm" disabled={deleting} onClick={() => setConfirmDeleteIds(null)}>取消</Button>
              <Button
                size="sm"
                variant="danger"
                disabled={deleting}
                onClick={() => confirmDeleteIds && void runDeleteMachines(confirmDeleteIds)}
              >
                {deleting ? "删除中…" : "确认删除"}
              </Button>
            </>
          }
        >
          <p className="text-xs text-muted-foreground">
            涉及编号：{(confirmDeleteIds ?? []).slice(0, 8).join("、")}
            {(confirmDeleteIds?.length ?? 0) > 8 ? ` 等共 ${confirmDeleteIds?.length} 台` : ""}
          </p>
        </Modal>
      )}
    </section>
  )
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
      await assetPost("machines", machine ? { action: "update", machine: next, expected_revision: machine.revision } : { action: "create", machine: next })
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
