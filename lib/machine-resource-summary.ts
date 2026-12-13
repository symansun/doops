import type { MonitorResourceSnapshot } from "./monitor-engine.ts"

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
  }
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
  hasRelay: boolean
  hasSshCredential: boolean
  attention: boolean
  unsampledReason: string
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
  lastCollectedAtMs: number
}

export interface MachineResourceBreakdown {
  machineSnapshots: MonitorResourceSnapshot[]
  otherSnapshots: MonitorResourceSnapshot[]
  agentCollectedCount: number
  sshCollectedCount: number
  registeredMachines: RegisteredMachineSummary[]
  unsampledMachines: RegisteredMachineSummary[]
  metrics: MachineResourceMetricsSummary
}

const NON_MACHINE_KINDS = new Set(["k8s", "container", "app", "database", "command", "prompt", "skill"])

export function isSSHCollectedSnapshot(snapshot: Pick<MonitorResourceSnapshot, "collector_method">): boolean {
  const method = (snapshot.collector_method || "").trim().toLowerCase()
  return method === "ssh" || method.startsWith("ssh_") || method === "tcp_reachability_probe"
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
    snapshot.status === "warning" ||
    snapshot.stale ||
    (cpu != null && cpu >= 80) ||
    (mem != null && mem >= 80) ||
    (disk != null && disk >= 80)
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

export function summarizeMachineResources(
  resources: MonitorResourceSnapshot[],
  registeredMachines: RegisteredMachineSummary[],
  clusterFilter?: string,
): MachineResourceBreakdown {
  const machineSnapshots: MonitorResourceSnapshot[] = []
  const otherSnapshots: MonitorResourceSnapshot[] = []
  let agentCollectedCount = 0
  let sshCollectedCount = 0

  for (const snapshot of resources) {
    if (isMachineResourceSnapshot(snapshot)) {
      machineSnapshots.push(snapshot)
      if (isSSHCollectedSnapshot(snapshot)) {
        sshCollectedCount++
      } else {
        agentCollectedCount++
      }
    } else {
      otherSnapshots.push(snapshot)
    }
  }

  const scopedRegistered = clusterFilter
    ? registeredMachines.filter((m) => (m.cluster || "").trim() === clusterFilter)
    : registeredMachines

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
  let lastCollectedAtMs = 0

  for (const r of machineSnapshots) {
    if (r.collected_at_ms > lastCollectedAtMs) {
      lastCollectedAtMs = r.collected_at_ms
    }
    if (!r.online || r.status === "offline" || r.status === "critical" || r.status === "error") {
      criticalOrOfflineCount++
    } else if (r.status === "warning") {
      warningCount++
    } else {
      healthyCount++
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
      lastCollectedAtMs,
    },
  }
}

function rowSeverityRank(row: UnifiedMachineRow): number {
  if (row.snapshot) {
    if (!row.snapshot.online || row.snapshot.status === "critical" || row.snapshot.status === "error") return 0
    if (row.snapshot.status === "warning") return 1
    if (row.snapshot.stale) return 2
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
  const usedSnapshotIndexes = new Set<number>()
  const snapshotIndex = buildSnapshotIndex(machineSnapshots)
  const rows: UnifiedMachineRow[] = []

  for (const machine of registeredMachines) {
    const matchedIndex = findMatchingSnapshotIndex(machine, snapshotIndex, usedSnapshotIndexes)
    const snapshot = matchedIndex >= 0 ? machineSnapshots[matchedIndex] : null
    if (matchedIndex >= 0) usedSnapshotIndexes.add(matchedIndex)

    const cluster = (machine.cluster || snapshot?.cluster || "").trim()
    const instance = (machine.instance || snapshot?.instance || "").trim()
    const hasRelay = Boolean(cluster && instance)
    const hasSshCredential = Boolean(
      machine.ssh_credential?.credential_id || machine.ssh_credential?.credential_name,
    )
    const viaSSH = snapshot ? isSSHCollectedSnapshot(snapshot) : hasSshCredential
    const attention = snapshot
      ? !snapshot.online || snapshot.stale || snapshot.status !== "ok"
      : false
    const unsampledReason = snapshot
      ? ""
      : !hasRelay
        ? "未绑定管理 Agent"
        : !hasSshCredential
          ? "未绑定受管 SSH 凭据"
          : "待发起 SSH 采样"

    rows.push({
      rowKey: `machine:${machine.asset_id}`,
      assetId: machine.asset_id,
      name: machine.name || snapshot?.asset_name || machine.asset_id,
      address: (machine.address || "").trim(),
      kind: machine.kind || snapshot?.asset_kind || "vm",
      cluster,
      instance,
      tags: Array.from(new Set([...(machine.tags ?? []), ...(snapshot?.tags ?? [])])),
      machine,
      snapshot,
      sampled: Boolean(snapshot),
      viaSSH,
      hasRelay,
      hasSshCredential,
      attention,
      unsampledReason,
    })
  }

  // Only include unmatched snapshots if they came from managed SSH/TCP machine collection
  // (never leak Agent self-inspection rows into the Machine Resources table).
  for (let i = 0; i < machineSnapshots.length; i++) {
    if (usedSnapshotIndexes.has(i)) continue
    const snapshot = machineSnapshots[i]
    if (!isSSHCollectedSnapshot(snapshot)) continue
    rows.push({
      rowKey: `snap:${snapshot.cluster}/${snapshot.instance}/${snapshot.asset_kind}/${snapshot.asset_id}`,
      assetId: snapshot.asset_id,
      name: snapshot.asset_name || snapshot.asset_id,
      address: "",
      kind: snapshot.asset_kind || "vm",
      cluster: snapshot.cluster,
      instance: snapshot.instance,
      tags: snapshot.tags ?? [],
      machine: null,
      snapshot,
      sampled: true,
      viaSSH: true,
      hasRelay: Boolean(snapshot.cluster && snapshot.instance),
      hasSshCredential: false,
      attention: !snapshot.online || snapshot.stale || snapshot.status !== "ok",
      unsampledReason: "",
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
