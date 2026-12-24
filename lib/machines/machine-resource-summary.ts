import type { MonitorResourceSnapshot } from "../monitor/monitor-engine.ts"

export interface RegisteredMachineSummary {
  asset_id: string
  name: string
  kind?: "physical" | "vm" | string
  address?: string
  cpu_count?: number | null
  memory_gib?: number | null
  disk_gib?: number | null
  cluster?: string
  instance?: string
  tags?: string[]
  ssh_credential?: {
    credential_id?: string
    credential_name?: string
    credential_state?: string
    ssh_port?: number
    username?: string
  } | null
}

export interface UnifiedMachineRow {
  rowKey: string
  assetId: string
  name: string
  address: string
  kind: string
  cluster: string
  instance: string
  tags: string[]
  machine: RegisteredMachineSummary | null
  snapshot: MonitorResourceSnapshot | null
  sampled: boolean
  viaSSH: boolean
  viaTCP: boolean
  hasRelay: boolean
  hasSshCredential: boolean
  attention: boolean
  unsampledReason: string
  lifecycle: MachineLifecycleInfo
  assetType: MachineAssetTypeInfo
  connectivity: MachineConnectivityInfo
}

export interface MachineResourceMetricsSummary {
  avgCpuPercent: number
  avgMemoryPercent: number
  avgDiskPercent: number
  totalCpuCores: number
  usedCpuCores: number
  totalMemoryBytes: number
  usedMemoryBytes: number
  totalDiskBytes: number
  usedDiskBytes: number
  healthyCount: number
  warningCount: number
  criticalOrOfflineCount: number
  inactiveCount: number
  lastCollectedAtMs: number
}

export interface MachineResourceBreakdown {
  machineSnapshots: MonitorResourceSnapshot[]
  otherSnapshots: MonitorResourceSnapshot[]
  agentCollectedCount: number
  sshCollectedCount: number
  tcpCollectedCount: number
  registeredMachines: RegisteredMachineSummary[]
  unsampledMachines: RegisteredMachineSummary[]
  metrics: MachineResourceMetricsSummary
}

const NON_MACHINE_KINDS = new Set(["k8s", "container", "app", "database", "command", "prompt", "skill"])

export function isTCPProbedSnapshot(snapshot: Pick<MonitorResourceSnapshot, "collector_method">): boolean {
  return (snapshot.collector_method || "").trim().toLowerCase() === "tcp_reachability_probe"
}

export function isSSHCollectedSnapshot(snapshot: Pick<MonitorResourceSnapshot, "collector_method">): boolean {
  const method = (snapshot.collector_method || "").trim().toLowerCase()
  return method === "ssh" || method.startsWith("ssh_") || method === "tcp_reachability_probe"
}

export function isHealthySnapshotStatus(status?: string | null): boolean {
  const s = (status || "").trim().toLowerCase()
  return s === "pass" || s === "ok" || s === "healthy"
}

/**
 * Returns true when an online warning snapshot contains only non-actionable advisory notes
 * (for example CentOS 7 POSIX sh fallback that still collected valid CPU/memory/disk metrics,
 * or container overlay mount-dedup notices when disk usage is below threshold).
 * Never treats snapshots with high CPU/memory/disk (>=80%) as advisory-only.
 */
export function isAdvisoryOnlyWarningSnapshot(
  snapshot: Pick<
    MonitorResourceSnapshot,
    "online" | "status" | "cpu_percent" | "memory_percent" | "disk_percent" | "issues"
  > | null | undefined,
): boolean {
  if (!snapshot || !snapshot.online || snapshot.status !== "warning") {
    return false
  }
  const cpu = snapshot.cpu_percent ?? null
  const mem = snapshot.memory_percent ?? null
  const disk = snapshot.disk_percent ?? null
  if ((cpu != null && cpu >= 80) || (mem != null && mem >= 80) || (disk != null && disk >= 80)) {
    return false
  }
  const issues = snapshot.issues ?? []
  if (issues.length === 0) {
    return false
  }
  const hasCoreMetrics = cpu != null || mem != null || disk != null
  return issues.every((issue) => {
    const id = (issue.id || "").trim().toLowerCase()
    const value = (issue.value || "").trim().toLowerCase()
    const detail = (issue.detail || "").trim()
    if (id === "runtime.python3" && value === "posix_fallback" && hasCoreMetrics) {
      return true
    }
    if (id === "host.disk_dedup") {
      return true
    }
    if (
      id === "host.disk" &&
      (disk == null || disk < 80) &&
      (detail.includes("近似去重") || detail.includes("无法证明为同一底层设备"))
    ) {
      return true
    }
    return false
  })
}

export type MachineHealthBucket = "healthy" | "warning" | "critical" | "unsampled"

export interface MachineHealthStatus {
  bucket: MachineHealthBucket
  label: string
  variant: "success" | "warning" | "danger" | "outline"
}

export function classifyMachineHealth(snapshot: MonitorResourceSnapshot | null | undefined): MachineHealthStatus {
  if (!snapshot) {
    return { bucket: "unsampled", label: "待采集", variant: "outline" }
  }
  const cpu = snapshot.cpu_percent ?? null
  const mem = snapshot.memory_percent ?? null
  const disk = snapshot.disk_percent ?? null
  if (!snapshot.online || snapshot.status === "offline") {
    return { bucket: "critical", label: "离线", variant: "danger" }
  }
  if (
    snapshot.status === "critical" ||
    snapshot.status === "error" ||
    (cpu != null && cpu >= 90) ||
    (mem != null && mem >= 90) ||
    (disk != null && disk >= 90)
  ) {
    return { bucket: "critical", label: "异常", variant: "danger" }
  }
  if (
    snapshot.stale ||
    (cpu != null && cpu >= 80) ||
    (mem != null && mem >= 80) ||
    (disk != null && disk >= 80) ||
    (snapshot.status === "warning" && !isAdvisoryOnlyWarningSnapshot(snapshot))
  ) {
    return { bucket: "warning", label: snapshot.stale ? "数据陈旧" : "告警", variant: "warning" }
  }
  return { bucket: "healthy", label: "正常", variant: "success" }
}

function formatProcessEntry(entry: unknown): string {
  if (typeof entry === "string") {
    return entry.trim()
  }
  if (!entry || typeof entry !== "object") return ""
  const rec = entry as Record<string, unknown>
  const name = String(rec.name ?? rec.comm ?? rec.process ?? rec.command ?? rec.cmd ?? "").trim()
  if (!name) return ""
  const cpu = typeof rec.cpu_percent === "number" ? rec.cpu_percent : typeof rec.cpu === "number" ? rec.cpu : null
  const mem = typeof rec.mem_percent === "number" ? rec.mem_percent : typeof rec.memory_percent === "number" ? rec.memory_percent : null
  if (cpu != null && Number.isFinite(cpu) && cpu >= 1) {
    return `${name} (${cpu.toFixed(0)}%)`
  }
  if (mem != null && Number.isFinite(mem) && mem >= 1) {
    return `${name} (${mem.toFixed(0)}%)`
  }
  return name
}

export function extractTopProcesses(snapshot: MonitorResourceSnapshot | null | undefined, max = 3): string[] {
  const details = snapshot?.details
  if (!details || typeof details !== "object") return []
  const candidates = [
    details.top_processes,
    details.top_cpu_processes,
    details.top_mem_processes,
    details.processes,
    details.main_processes,
  ]
  const seen = new Set<string>()
  const out: string[] = []
  for (const list of candidates) {
    if (!Array.isArray(list)) continue
    for (const item of list) {
      const formatted = formatProcessEntry(item)
      if (!formatted || seen.has(formatted)) continue
      seen.add(formatted)
      out.push(formatted)
      if (out.length >= max) return out
    }
  }
  return out
}

export function formatGiBUsage(usedBytes?: number | null, totalBytes?: number | null): string {
  const gib = 1024 ** 3
  if (usedBytes != null && totalBytes != null && totalBytes > 0) {
    return `${(usedBytes / gib).toFixed(1)}/${(totalBytes / gib).toFixed(0)}G`
  }
  if (totalBytes != null && totalBytes > 0) {
    return `${(totalBytes / gib).toFixed(0)}G`
  }
  return ""
}

export type MachineLifecycleBucket = "active" | "inactive" | "unknown"

export interface MachineLifecycleInfo {
  bucket: MachineLifecycleBucket
  label: string
  variant: "success" | "outline" | "warning"
}

export function classifyMachineLifecycle(tags?: readonly string[] | null): MachineLifecycleInfo {
  const norm = (tags ?? []).map((t) => t.trim().toLowerCase())
  if (norm.includes("inactive") || norm.includes("retired") || norm.includes("decommissioned")) {
    return { bucket: "inactive", label: "已停用", variant: "outline" }
  }
  if (norm.includes("active") || norm.includes("in-use")) {
    return { bucket: "active", label: "在用", variant: "success" }
  }
  return { bucket: "unknown", label: "未标注", variant: "warning" }
}

export type MachineOSBucket = "linux" | "windows" | "network" | "other"

export interface MachineAssetTypeInfo {
  osBucket: MachineOSBucket
  osLabel: string
  kindLabel: string
  isCore: boolean
}

export function classifyMachineAssetType(machine: {
  kind?: string
  tags?: readonly string[] | null
}): MachineAssetTypeInfo {
  const norm = (machine.tags ?? []).map((t) => t.trim().toLowerCase())
  const kindLabel = machine.kind === "physical" ? "物理机" : "虚拟机"
  const isCore = norm.includes("tier=core") || norm.includes("重点资产") || norm.includes("critical")
  if (norm.includes("os=linux") || norm.includes("linux")) {
    return { osBucket: "linux", osLabel: "Linux", kindLabel, isCore }
  }
  if (norm.includes("os=windows") || norm.includes("windows")) {
    return { osBucket: "windows", osLabel: "Windows", kindLabel, isCore }
  }
  if (norm.includes("os=network-device") || norm.includes("network-device")) {
    return { osBucket: "network", osLabel: "网络设备", kindLabel, isCore }
  }
  if (norm.includes("os=solaris") || norm.includes("solaris")) {
    return { osBucket: "other", osLabel: "Solaris", kindLabel, isCore }
  }
  return { osBucket: "other", osLabel: "未知系统", kindLabel, isCore }
}

export function extractOpenPorts(snapshot: MonitorResourceSnapshot | null | undefined): number[] {
  const raw = snapshot?.details?.open_ports
  if (!Array.isArray(raw)) return []
  const out: number[] = []
  for (const entry of raw) {
    const num = typeof entry === "number" ? entry : Number(entry)
    if (Number.isInteger(num) && num >= 1 && num <= 65535 && !out.includes(num)) {
      out.push(num)
    }
  }
  return out
}

export type MachineConnectivityBucket = "reachable" | "unreachable" | "unprobed"

export interface MachineConnectivityInfo {
  bucket: MachineConnectivityBucket
  mode: "ssh" | "tcp" | "none"
  label: string
  subLabel: string
  variant: "success" | "warning" | "danger" | "outline"
  openPorts: number[]
}

export function classifyMachineConnectivity(
  machine: Pick<RegisteredMachineSummary, "tags" | "ssh_credential"> | null | undefined,
  snapshot: MonitorResourceSnapshot | null | undefined,
): MachineConnectivityInfo {
  if (!snapshot) {
    return {
      bucket: "unprobed",
      mode: "none",
      label: "未探测",
      subLabel: "",
      variant: "outline",
      openPorts: [],
    }
  }
  const method = (snapshot.collector_method || "").trim().toLowerCase()
  const details = (snapshot.details && typeof snapshot.details === "object" ? snapshot.details : {}) as Record<string, unknown>
  const reach = typeof details.reachability === "string" ? details.reachability.trim().toLowerCase() : ""
  const reason = typeof details.reason === "string" ? details.reason.trim().toLowerCase() : ""
  const credMissing = details.ssh_credential_missing === true || reason === "machine_login_not_found"
  const openPorts = extractOpenPorts(snapshot)

  if (method === "tcp_reachability_probe") {
    const ok =
      reach === "reachable" ||
      (reach !== "unreachable" &&
        snapshot.online !== false &&
        snapshot.status !== "critical" &&
        snapshot.status !== "error" &&
        snapshot.status !== "offline" &&
        (snapshot.error_rate == null || snapshot.error_rate < 100))
    if (ok) {
      const portText = openPorts.length > 0 ? openPorts.slice(0, 4).join(",") : ""
      const msText =
        snapshot.response_time_ms != null && Number.isFinite(snapshot.response_time_ms) && snapshot.response_time_ms > 0
          ? `${Math.round(snapshot.response_time_ms)}ms`
          : ""
      const parts = [portText, msText, credMissing ? "未绑SSH凭据" : ""].filter(Boolean)
      return {
        bucket: "reachable",
        mode: "tcp",
        label: "TCP 连通",
        subLabel: parts.join(" · "),
        variant: "success",
        openPorts,
      }
    }
    return {
      bucket: "unreachable",
      mode: "tcp",
      label: "不通",
      subLabel: credMissing ? "端口无响应 · 未绑凭据" : "端口无响应",
      variant: "danger",
      openPorts,
    }
  }

  const isFailed =
    reach === "unreachable" ||
    reach === "auth_failed" ||
    !snapshot.online ||
    snapshot.status === "offline" ||
    (snapshot.error_rate != null && snapshot.error_rate >= 100) ||
    ((snapshot.status === "critical" || snapshot.status === "error") &&
      snapshot.cpu_percent == null &&
      snapshot.memory_percent == null &&
      snapshot.disk_percent == null)

  if (isFailed) {
    if (reason === "machine_login_not_found") {
      return {
        bucket: "unreachable",
        mode: "ssh",
        label: "未绑凭据",
        subLabel: "缺少受管 SSH 凭据",
        variant: "warning",
        openPorts,
      }
    }
    const diagText = [
      snapshot.issue_summary || "",
      ...(snapshot.issues ?? []).map((iss) => iss.detail || ""),
    ]
      .join(" ")
      .toLowerCase()
    const isAuthFailure =
      reach === "auth_failed" ||
      reason === "auth_failed" ||
      /unable to authenticate|unexpected message type 51|authentication failed|permission denied|no supported methods remain/.test(
        diagText,
      )
    if (isAuthFailure) {
      return {
        bucket: "unreachable",
        mode: "ssh",
        label: "认证失败",
        subLabel: "SSH 账号/密码不匹配",
        variant: "danger",
        openPorts,
      }
    }
    const isNetworkError =
      /dial tcp|i\/o timeout|connection refused|no route to host|network is unreachable|host is unreachable|ssh connect/.test(
        diagText,
      )
    if (reason === "ssh_skill_script_failed" && !isNetworkError) {
      return {
        bucket: "unreachable",
        mode: "ssh",
        label: "采集异常",
        subLabel: "SSH 终端不支持标准脚本采集",
        variant: "warning",
        openPorts,
      }
    }
    return {
      bucket: "unreachable",
      mode: "ssh",
      label: "不通",
      subLabel: "SSH 连接超时或拒绝",
      variant: "danger",
      openPorts,
    }
  }

  const health = classifyMachineHealth(snapshot)
  if (health.bucket === "critical") {
    return {
      bucket: "reachable",
      mode: "ssh",
      label: "SSH 连通 · 异常",
      subLabel: "资源过载",
      variant: "danger",
      openPorts,
    }
  }
  if (health.bucket === "warning") {
    return {
      bucket: "reachable",
      mode: "ssh",
      label: snapshot.stale ? "SSH 连通 · 陈旧" : "SSH 连通 · 告警",
      subLabel: snapshot.stale ? "超期未更新" : "水位偏高",
      variant: "warning",
      openPorts,
    }
  }
  return {
    bucket: "reachable",
    mode: "ssh",
    label: "SSH 连通",
    subLabel: machine?.ssh_credential?.username ? `SSH:${machine.ssh_credential.username}` : "",
    variant: "success",
    openPorts,
  }
}

const PROMOTED_MACHINE_TAGS = new Set([
  "active",
  "inactive",
  "retired",
  "decommissioned",
  "tier=core",
  "重点资产",
  "os=linux",
  "os=windows",
  "os=network-device",
  "os=solaris",
  "os=unknown",
  "linux",
  "windows",
  "network-device",
  "solaris",
])

export function filterDisplayMachineTags(tags?: readonly string[] | null): string[] {
  if (!tags?.length) return []
  return tags.filter((t) => !PROMOTED_MACHINE_TAGS.has(t.trim().toLowerCase()))
}

/**
 * Classifies whether a monitor resource snapshot represents a real machine (physical/VM host
 * collected via managed SSH or TCP reachability probe, or registered vm/physical host) vs.
 * a DoOps Agent self-inspection (asset_kind="skill" / collector_method="agent_skill") or
 * non-machine object (K8s cluster, container runtime, app/web, database).
 * Agents are NOT machines; their own host checks belong in Agent monitoring, not Machine Resources.
 */
export function isMachineResourceSnapshot(snapshot: MonitorResourceSnapshot): boolean {
  const kind = (snapshot.asset_kind || "").trim().toLowerCase()
  const method = (snapshot.collector_method || "").trim().toLowerCase()
  if (NON_MACHINE_KINDS.has(kind) || method === "agent_skill") {
    return false
  }
  if (isSSHCollectedSnapshot(snapshot)) {
    return true
  }
  if (kind === "vm" || kind === "physical" || kind === "host") {
    // Exclude bare Agent-local host snapshots unless explicitly matched to a registered CMDB machine.
    if (method === "agent_host") {
      return false
    }
    return true
  }
  return false
}

function normalizeToken(value?: string): string {
  return (value || "").trim().toLowerCase()
}

interface SnapshotLookupIndex {
  byExactId: Map<string, number[]>
  byPrefixId: Map<string, number[]>
  byExactName: Map<string, number[]>
  snapshots: MonitorResourceSnapshot[]
}

function buildSnapshotIndex(snapshots: MonitorResourceSnapshot[]): SnapshotLookupIndex {
  const byExactId = new Map<string, number[]>()
  const byPrefixId = new Map<string, number[]>()
  const byExactName = new Map<string, number[]>()

  const push = (map: Map<string, number[]>, key: string, idx: number) => {
    if (!key) return
    const list = map.get(key)
    if (list) list.push(idx)
    else map.set(key, [idx])
  }

  for (let i = 0; i < snapshots.length; i++) {
    const snap = snapshots[i]
    const snapId = normalizeToken(snap.asset_id)
    if (snapId) {
      push(byExactId, snapId, i)
      const colon = snapId.indexOf(":")
      if (colon > 0) {
        push(byPrefixId, snapId.slice(0, colon), i)
      }
    }
    const snapName = normalizeToken(snap.asset_name)
    if (snapName) {
      push(byExactName, snapName, i)
    }
  }

  return { byExactId, byPrefixId, byExactName, snapshots }
}

function findMatchingSnapshotIndex(
  machine: RegisteredMachineSummary,
  index: SnapshotLookupIndex,
  used?: Set<number>,
): number {
  const pickFirstUnused = (candidates?: number[]): number => {
    if (!candidates) return -1
    for (const idx of candidates) {
      if (!used || !used.has(idx)) return idx
    }
    return -1
  }

  const machineId = normalizeToken(machine.asset_id)
  if (machineId) {
    const exact = pickFirstUnused(index.byExactId.get(machineId))
    if (exact >= 0) return exact
    const prefixed = pickFirstUnused(index.byPrefixId.get(machineId))
    if (prefixed >= 0) return prefixed
  }

  const machineAddress = normalizeToken(machine.address)
  if (machineAddress) {
    const byAddrId = pickFirstUnused(index.byExactId.get(machineAddress))
    if (byAddrId >= 0) return byAddrId
  }

  const machineName = normalizeToken(machine.name)
  if (machineName) {
    const byName = pickFirstUnused(index.byExactName.get(machineName))
    if (byName >= 0) return byName
  }

  if (machineAddress) {
    for (let i = 0; i < index.snapshots.length; i++) {
      if (used?.has(i)) continue
      if (normalizeToken(index.snapshots[i].asset_name).includes(machineAddress)) {
        return i
      }
    }
  }

  return -1
}

function canonicalMachineSnapshotId(assetId?: string): string {
  const norm = normalizeToken(assetId)
  const colon = norm.indexOf(":")
  return colon > 0 ? norm.slice(0, colon) : norm
}

function dedupeMachineSnapshots(snapshots: MonitorResourceSnapshot[]): MonitorResourceSnapshot[] {
  const bestByBase = new Map<string, number>()
  const drop = new Set<number>()
  for (let i = 0; i < snapshots.length; i++) {
    const snap = snapshots[i]
    const base = canonicalMachineSnapshotId(snap.asset_id)
    if (!base) continue
    const prevIdx = bestByBase.get(base)
    if (prevIdx === undefined) {
      bestByBase.set(base, i)
      continue
    }
    const prev = snapshots[prevIdx]
    const currClean = !String(snap.asset_id || "").includes(":")
    const prevClean = !String(prev.asset_id || "").includes(":")
    const replace =
      (currClean && !prevClean) ||
      (currClean === prevClean && (snap.collected_at_ms ?? 0) > (prev.collected_at_ms ?? 0))
    if (replace) {
      drop.add(prevIdx)
      bestByBase.set(base, i)
    } else {
      drop.add(i)
    }
  }
  if (drop.size === 0) return snapshots
  return snapshots.filter((_, idx) => !drop.has(idx))
}

export function summarizeMachineResources(
  resources: MonitorResourceSnapshot[],
  registeredMachines: RegisteredMachineSummary[],
  clusterFilter?: string,
): MachineResourceBreakdown {
  const rawMachineSnapshots: MonitorResourceSnapshot[] = []
  const otherSnapshots: MonitorResourceSnapshot[] = []

  for (const snapshot of resources) {
    if (isMachineResourceSnapshot(snapshot)) {
      rawMachineSnapshots.push(snapshot)
    } else {
      otherSnapshots.push(snapshot)
    }
  }

  const machineSnapshots = dedupeMachineSnapshots(rawMachineSnapshots)
  let agentCollectedCount = 0
  let sshCollectedCount = 0
  let tcpCollectedCount = 0
  for (const snapshot of machineSnapshots) {
    if (isTCPProbedSnapshot(snapshot)) {
      tcpCollectedCount++
    } else if (isSSHCollectedSnapshot(snapshot)) {
      sshCollectedCount++
    } else {
      agentCollectedCount++
    }
  }

  const scopedRegistered = clusterFilter
    ? registeredMachines.filter((m) => (m.cluster || "").trim() === clusterFilter)
    : registeredMachines

  const inactiveMachineIds = new Set<string>()
  for (const m of scopedRegistered) {
    if (classifyMachineLifecycle(m.tags).bucket === "inactive") {
      inactiveMachineIds.add(normalizeToken(m.asset_id))
    }
  }

  const snapshotIndex = buildSnapshotIndex(machineSnapshots)
  const unsampledMachines = scopedRegistered.filter(
    (machine) => findMatchingSnapshotIndex(machine, snapshotIndex) < 0,
  )

  let cpuSum = 0
  let cpuCount = 0
  let memSum = 0
  let memCount = 0
  let diskSum = 0
  let diskCount = 0
  let totalCpuCores = 0
  let usedCpuCores = 0
  let totalMemoryBytes = 0
  let usedMemoryBytes = 0
  let totalDiskBytes = 0
  let usedDiskBytes = 0
  let healthyCount = 0
  let warningCount = 0
  let criticalOrOfflineCount = 0
  let inactiveCount = inactiveMachineIds.size
  let lastCollectedAtMs = 0

  for (const r of machineSnapshots) {
    if (r.collected_at_ms > lastCollectedAtMs) {
      lastCollectedAtMs = r.collected_at_ms
    }
    const baseId = canonicalMachineSnapshotId(r.asset_id)
    const isInactive = inactiveMachineIds.has(baseId) || classifyMachineLifecycle(r.tags).bucket === "inactive"
    if (!isInactive) {
      const health = classifyMachineHealth(r)
      if (health.bucket === "critical") {
        criticalOrOfflineCount++
      } else if (health.bucket === "warning") {
        warningCount++
      } else {
        healthyCount++
      }
    } else if (!inactiveMachineIds.has(baseId)) {
      inactiveCount++
    }
    if (r.cpu_percent != null && Number.isFinite(r.cpu_percent)) {
      cpuSum += r.cpu_percent
      cpuCount++
    }
    if (r.memory_percent != null && Number.isFinite(r.memory_percent)) {
      memSum += r.memory_percent
      memCount++
    }
    if (r.disk_percent != null && Number.isFinite(r.disk_percent)) {
      diskSum += r.disk_percent
      diskCount++
    }
    if (r.cpu_total_cores != null && Number.isFinite(r.cpu_total_cores)) {
      totalCpuCores += r.cpu_total_cores
    }
    if (r.cpu_cores != null && Number.isFinite(r.cpu_cores)) {
      usedCpuCores += r.cpu_cores
    }
    if (r.memory_total_bytes != null && Number.isFinite(r.memory_total_bytes)) {
      totalMemoryBytes += r.memory_total_bytes
    }
    if (r.memory_used_bytes != null && Number.isFinite(r.memory_used_bytes)) {
      usedMemoryBytes += r.memory_used_bytes
    }
    if (r.disk_total_bytes != null && Number.isFinite(r.disk_total_bytes)) {
      totalDiskBytes += r.disk_total_bytes
    }
    if (r.disk_used_bytes != null && Number.isFinite(r.disk_used_bytes)) {
      usedDiskBytes += r.disk_used_bytes
    }
  }

  return {
    machineSnapshots,
    otherSnapshots,
    agentCollectedCount,
    sshCollectedCount,
    tcpCollectedCount,
    registeredMachines: scopedRegistered,
    unsampledMachines,
    metrics: {
      avgCpuPercent: cpuCount > 0 ? cpuSum / cpuCount : 0,
      avgMemoryPercent: memCount > 0 ? memSum / memCount : 0,
      avgDiskPercent: diskCount > 0 ? diskSum / diskCount : 0,
      totalCpuCores,
      usedCpuCores,
      totalMemoryBytes,
      usedMemoryBytes,
      totalDiskBytes,
      usedDiskBytes,
      healthyCount,
      warningCount,
      criticalOrOfflineCount,
      inactiveCount,
      lastCollectedAtMs,
    },
  }
}

function rowSeverityRank(row: UnifiedMachineRow): number {
  if (row.lifecycle.bucket === "inactive") {
    return 9
  }
  if (row.snapshot) {
    const health = classifyMachineHealth(row.snapshot)
    if (row.snapshot.online && health.bucket === "critical") return 0
    if (!row.snapshot.online || row.snapshot.status === "offline") return 1
    if (health.bucket === "warning") return 2
    return 3
  }
  return 4
}

/**
 * Joins CMDB registered machines 1-to-1 with live machine resource snapshots so operators see
 * every machine in one unified monitoring table (sampled with live telemetry, or pending with
 * exact collection readiness and reason).
 */
export function buildUnifiedMachineRows(
  machineSnapshots: MonitorResourceSnapshot[],
  registeredMachines: RegisteredMachineSummary[],
): UnifiedMachineRow[] {
  const cleanSnapshots = dedupeMachineSnapshots(machineSnapshots)
  const usedSnapshotIndexes = new Set<number>()
  const snapshotIndex = buildSnapshotIndex(cleanSnapshots)
  const registeredIdSet = new Set(registeredMachines.map((m) => normalizeToken(m.asset_id)))
  const rows: UnifiedMachineRow[] = []

  for (const machine of registeredMachines) {
    const matchedIndex = findMatchingSnapshotIndex(machine, snapshotIndex, usedSnapshotIndexes)
    const snapshot = matchedIndex >= 0 ? cleanSnapshots[matchedIndex] : null
    if (matchedIndex >= 0) usedSnapshotIndexes.add(matchedIndex)

    const cluster = (machine.cluster || snapshot?.cluster || "").trim()
    const instance = (machine.instance || snapshot?.instance || "").trim()
    const hasRelay = Boolean(cluster && instance)
    const hasSshCredential = Boolean(
      machine.ssh_credential?.credential_id || machine.ssh_credential?.credential_name,
    )
    const mergedTags = Array.from(new Set([...(machine.tags ?? []), ...(snapshot?.tags ?? [])]))
    const lifecycle = classifyMachineLifecycle(mergedTags)
    const assetType = classifyMachineAssetType({ kind: machine.kind || snapshot?.asset_kind || "vm", tags: mergedTags })
    const connectivity = classifyMachineConnectivity(machine, snapshot)
    const viaTCP = Boolean(snapshot && isTCPProbedSnapshot(snapshot))
    const viaSSH = snapshot ? isSSHCollectedSnapshot(snapshot) && !viaTCP : hasSshCredential
    const attention =
      lifecycle.bucket !== "inactive" && Boolean(snapshot)
        ? classifyMachineHealth(snapshot).bucket !== "healthy"
        : false
    const unsampledReason = snapshot
      ? ""
      : !hasRelay
        ? "未绑定管理节点"
        : !hasSshCredential
          ? "未绑定 SSH 凭据"
          : "待发起采集"

    rows.push({
      rowKey: `machine:${machine.asset_id}`,
      assetId: machine.asset_id,
      name: machine.name || snapshot?.asset_name || machine.asset_id,
      address: (machine.address || "").trim(),
      kind: machine.kind || snapshot?.asset_kind || "vm",
      cluster,
      instance,
      tags: mergedTags,
      machine,
      snapshot,
      sampled: Boolean(snapshot),
      viaSSH,
      viaTCP,
      hasRelay,
      hasSshCredential,
      attention,
      unsampledReason,
      lifecycle,
      assetType,
      connectivity,
    })
  }

  // Only include unmatched snapshots if they came from managed SSH/TCP machine collection
  // and do NOT duplicate an already registered CMDB machine (e.g. legacy `<id>:inspect-host`).
  for (let i = 0; i < cleanSnapshots.length; i++) {
    if (usedSnapshotIndexes.has(i)) continue
    const snapshot = cleanSnapshots[i]
    if (!isSSHCollectedSnapshot(snapshot)) continue
    const baseId = canonicalMachineSnapshotId(snapshot.asset_id)
    if (baseId && registeredIdSet.has(baseId)) continue
    const tags = snapshot.tags ?? []
    const lifecycle = classifyMachineLifecycle(tags)
    const assetType = classifyMachineAssetType({ kind: snapshot.asset_kind || "vm", tags })
    const connectivity = classifyMachineConnectivity(null, snapshot)
    const viaTCP = isTCPProbedSnapshot(snapshot)
    rows.push({
      rowKey: `snap:${snapshot.cluster}/${snapshot.instance}/${snapshot.asset_kind}/${snapshot.asset_id}`,
      assetId: snapshot.asset_id,
      name: snapshot.asset_name || snapshot.asset_id,
      address: "",
      kind: snapshot.asset_kind || "vm",
      cluster: snapshot.cluster,
      instance: snapshot.instance,
      tags,
      machine: null,
      snapshot,
      sampled: true,
      viaSSH: !viaTCP,
      viaTCP,
      hasRelay: Boolean(snapshot.cluster && snapshot.instance),
      hasSshCredential: false,
      attention:
        lifecycle.bucket !== "inactive"
          ? classifyMachineHealth(snapshot).bucket !== "healthy"
          : false,
      unsampledReason: "",
      lifecycle,
      assetType,
      connectivity,
    })
  }

  return rows.sort((a, b) => {
    const rankDiff = rowSeverityRank(a) - rowSeverityRank(b)
    if (rankDiff !== 0) return rankDiff
    const cpuDiff = (b.snapshot?.cpu_percent ?? -1) - (a.snapshot?.cpu_percent ?? -1)
    if (cpuDiff !== 0) return cpuDiff
    return a.name.localeCompare(b.name, "zh-CN")
  })
}
