import type { Target } from "../core/client.ts"
import type { MonitorRunDetailData, MonitorRunItemRecord } from "../monitor/monitor-engine.ts"
import type { PlatformSkillRecord } from "../extensions/skill-registry.ts"

export type K8sNamespaceCategory = "project" | "system" | "empty"
export type K8sProjectHealthStatus = "critical" | "warning" | "pass" | "empty"

export interface ClusterInventoryNamespaceRef {
  name: string
  uid?: string
  verified_at?: string
  scope: "list_pods" | "list_namespaces" | string
}

export interface ClusterInventorySourceRef {
  asset_id: string
  name: string
  cluster: string
  instance: string
  scope?: string
  verified_at: string
  namespaces: ClusterInventoryNamespaceRef[]
}

export interface BusinessSystemLinkInput {
  asset_id: string
  name: string
  owner?: string
  active?: boolean
  deployments?: Array<{
    cluster?: string
    instance?: string
    namespace?: string
    application?: string
  }>
  websites?: Array<{
    name?: string
    domain?: string
    scheme?: string
    path?: string
    tags?: string[]
  }>
}

export interface MachineLinkInput {
  asset_id: string
  name: string
  address?: string
  kind?: string
}

export interface K8sArtifactNodeInventoryRow {
  name: string
  ip?: string
  roles?: string[]
  ready?: boolean
  schedulable?: boolean
  pressures?: string[]
  kubelet_version?: string
  os_image?: string
  pod_count?: number
  cpu_allocatable_millicores?: number | null
  memory_allocatable_bytes?: number | null
  cpu_millicores?: number | null
  cpu_percent?: number | null
  memory_bytes?: number | null
  memory_percent?: number | null
  root_fs_percent?: number | null
  image_fs_percent?: number | null
  disk_max_percent?: number | null
  disk_used_bytes?: number | null
  disk_capacity_bytes?: number | null
  inode_max_percent?: number | null
}

export interface K8sArtifactNamespaceInventoryRow {
  namespace: string
  phase?: string
  category?: K8sNamespaceCategory
  status?: K8sProjectHealthStatus
  deployments?: number
  statefulsets?: number
  daemonsets?: number
  jobs?: number
  cronjobs?: number
  unready_workloads?: number
  pod_count?: number
  ready_pod_count?: number
  abnormal_pod_count?: number
  restart_count?: number
  service_count?: number
  ingress_count?: number
  ingress_hosts?: string[]
  pvc_count?: number
  unbound_pvc_count?: number
  cpu_millicores?: number | null
  memory_bytes?: number | null
  cpu_percent_of_allocatable?: number | null
  memory_percent_of_allocatable?: number | null
  has_doops_agent?: boolean
}

export interface K8sArtifactAbnormalPod {
  namespace: string
  pod: string
  phase?: string
  restarts?: number
  reason?: string
  status?: string
}

export interface K8sArtifactWorkloadRow {
  kind: string
  namespace: string
  name: string
  desired?: number | null
  ready?: number | null
  available?: number | null
  updated?: number | null
  status?: string
}

export interface K8sArtifactUnreadyWorkload {
  kind: string
  namespace: string
  name: string
  ready?: string
  status?: string
}

export interface K8sClusterInspectionArtifact {
  runId?: string
  status?: string
  summary?: string
  collected_at?: string
  metrics?: Array<{ key: string; label?: string; value?: number | null; unit?: string; status?: string }>
  checks?: Array<{ id: string; name?: string; category?: string; status?: string; value?: string; detail?: string }>
  abnormal_pods?: K8sArtifactAbnormalPod[]
  workload_inventory?: K8sArtifactWorkloadRow[]
  batch_inventory?: K8sArtifactWorkloadRow[]
  unready_workloads?: K8sArtifactUnreadyWorkload[]
  node_usage?: Array<{
    node: string
    cpu_millicores?: number | null
    cpu_percent?: number | null
    memory_bytes?: number | null
    memory_percent?: number | null
  }>
  node_inventory?: K8sArtifactNodeInventoryRow[]
  namespace_usage?: Array<{
    namespace: string
    pod_count?: number
    abnormal_pod_count?: number
    restart_count?: number
    cpu_millicores?: number | null
    memory_bytes?: number | null
    cpu_percent_of_allocatable?: number | null
    memory_percent_of_allocatable?: number | null
  }>
  namespace_inventory?: K8sArtifactNamespaceInventoryRow[]
  asset_inventory?: {
    namespaces?: number | null
    services?: number | null
    ingresses?: number | null
    jobs?: number | null
    cronjobs?: number | null
    pvcs?: number | null
    bound_pvcs?: number | null
    allocatable?: {
      cpu_millicores?: number | null
      memory_bytes?: number | null
      pods?: number | null
    }
  }
}

export interface ClusterLinkedSystemRef {
  assetId: string
  name: string
  owner?: string
  matchedBy: "deployment" | "ingress"
  domains: string[]
}

export interface ClusterNamespaceProjectRow {
  namespace: string
  phase: string
  category: K8sNamespaceCategory
  status: K8sProjectHealthStatus
  deployments: number
  statefulsets: number
  daemonsets: number
  jobs: number
  cronjobs: number
  totalWorkloads: number
  unreadyWorkloads: number
  podCount: number
  readyPodCount: number
  abnormalPodCount: number
  restartCount: number
  serviceCount: number | null
  ingressCount: number | null
  ingressHosts: string[]
  pvcCount: number | null
  unboundPvcCount: number
  cpuMillicores: number | null
  memoryBytes: number | null
  cpuPercent: number | null
  memoryPercent: number | null
  linkedSystems: ClusterLinkedSystemRef[]
  scopedAgent: Target | null
  hasDoopsAgent: boolean
  inInventory: boolean
  verifiedAt?: string
}

export interface ClusterNodeRow {
  name: string
  ip: string
  roles: string[]
  ready: boolean
  schedulable: boolean
  pressures: string[]
  kubeletVersion: string
  osImage: string
  podCount: number | null
  cpuAllocatableMillicores: number | null
  memoryAllocatableBytes: number | null
  cpuMillicores: number | null
  cpuPercent: number | null
  memoryBytes: number | null
  memoryPercent: number | null
  rootFsPercent: number | null
  imageFsPercent: number | null
  diskMaxPercent: number | null
  diskUsedBytes: number | null
  diskCapacityBytes: number | null
  inodeMaxPercent: number | null
  linkedMachine: { assetId: string; name: string; address: string } | null
}

export interface ClusterOverviewKPIs {
  nodesTotal: number
  nodesReady: number
  nodesNotReady: number
  nodesUnschedulable: number
  nodesPressured: number
  namespacesTotal: number
  projectCount: number
  systemCount: number
  emptyCount: number
  abnormalNamespaceCount: number
  podsTotal: number
  podsReady: number
  podsAbnormal: number
  podsPending: number
  podsFailed: number
  podRestarts: number
  workloadsTotal: number
  workloadsUnready: number
  jobsTotal: number
  cronjobsTotal: number
  servicesTotal: number | null
  ingressesTotal: number | null
  pvcsTotal: number | null
  pvcsBound: number | null
  pvcsUnbound: number
  cpuUsedMillicores: number | null
  cpuAllocatableMillicores: number | null
  cpuPercent: number | null
  memoryUsedBytes: number | null
  memoryAllocatableBytes: number | null
  memoryPercent: number | null
  overallStatus: "pass" | "warning" | "critical" | "unknown"
  collectedAt: string
  runId: string
  summary: string
}

export interface ClusterProjectOverview {
  hasTelemetry: boolean
  kpis: ClusterOverviewKPIs
  projects: ClusterNamespaceProjectRow[]
  nodes: ClusterNodeRow[]
  abnormalPods: K8sArtifactAbnormalPod[]
  unreadyWorkloads: K8sArtifactUnreadyWorkload[]
  unboundPvcs: string[]
  scopedAgents: Target[]
}

const SYSTEM_NAMESPACES = new Set([
  "kube-system",
  "kube-public",
  "kube-node-lease",
  "default",
  "cert-manager",
  "logging",
  "monitoring",
  "ingress-nginx",
  "istio-system",
  "velero",
  "velero-system",
  "longhorn-system",
  "metallb-system",
  "rook-ceph",
  "kubevirt",
  "cdi",
  "dns-system",
  "cloudmonitor",
  "caas-system",
  "caas-terminal",
  "middleware-operator",
  "harbor-system",
  "heimdallr-system",
  "iris-system",
  "mystra-system",
  "sisyphus-system",
  "stellaris-system",
  "stellaris-workspace-cluster",
  "vela-system",
  "calico-system",
  "tigera-operator",
  "cilium-system",
  "cattle-system",
  "kubesphere-system",
])

export function classifyK8sNamespaceCategory(namespace: string, hasResources: boolean): K8sNamespaceCategory {
  const norm = (namespace || "").trim().toLowerCase()
  if (
    SYSTEM_NAMESPACES.has(norm) ||
    norm.startsWith("kube-") ||
    norm.endsWith("-system") ||
    norm.startsWith("cloudservice-")
  ) {
    return "system"
  }
  return hasResources ? "project" : "empty"
}

export function formatMillicores(m?: number | null): string {
  if (m == null || !Number.isFinite(m) || m < 0) return "—"
  if (m >= 1000) return `${(m / 1000).toFixed(2)} 核`
  return `${Math.round(m)}m`
}

export function extractIPv4FromNodeName(name: string): string {
  const octet = "(?:25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)"
  const re = new RegExp(`(?:^|[._-])(${octet}\\.${octet}\\.${octet}\\.${octet})(?=$|[._-])`)
  const match = (name || "").match(re)
  return match ? match[1] : ""
}

/**
 * Dynamically resolves the Kubernetes cluster inspection Skill slug from the platform registry
 * without hardcoding builtin skill slugs in frontend code.
 */
export function findK8sClusterSkillSlug(skills: Array<Pick<PlatformSkillRecord, "slug" | "ui_manifest_json">>): string {
  for (const skill of skills) {
    if (!skill.ui_manifest_json) continue
    let manifest:
      | {
          capabilities?: { target_modes?: string[] }
          ui?: { views?: Array<{ source_key?: string }> }
        }
      | null = null
    try {
      manifest = JSON.parse(skill.ui_manifest_json)
    } catch {
      continue
    }
    const modes = manifest?.capabilities?.target_modes ?? []
    if (!modes.includes("kubernetes")) continue
    const views = manifest?.ui?.views ?? []
    if (views.some((v) => v.source_key === "namespace_usage" || v.source_key === "namespace_inventory" || v.source_key === "workload_inventory")) {
      return skill.slug
    }
  }
  return ""
}

function parseArtifactRecord(item: MonitorRunItemRecord): Record<string, unknown> | null {
  if (item.artifact_json && typeof item.artifact_json === "object" && !Array.isArray(item.artifact_json)) {
    return item.artifact_json as Record<string, unknown>
  }
  const raw = (item.raw_output || "").trim()
  if (!raw) return null
  const fenced = raw.match(/```json\s*([\s\S]*?)\s*```/g)
  if (fenced && fenced.length > 0) {
    const last = fenced[fenced.length - 1]
    const inner = last.replace(/^```json\s*/, "").replace(/\s*```$/, "").trim()
    try {
      const parsed = JSON.parse(inner)
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>
      }
    } catch {
      return null
    }
  }
  return null
}

function isK8sClusterArtifactObject(obj: Record<string, unknown>): boolean {
  return Boolean(
    obj.namespace_inventory ||
      obj.namespace_usage ||
      obj.asset_inventory ||
      obj.workload_inventory ||
      obj.node_inventory ||
      obj.node_usage,
  )
}

export function extractK8sClusterArtifact(
  detail: MonitorRunDetailData | null | undefined,
  cluster: string,
  instance: string,
): K8sClusterInspectionArtifact | null {
  if (!detail?.items?.length) return null
  for (const item of detail.items) {
    if (item.cluster !== cluster || item.instance !== instance) continue
    if (item.status === "skipped") continue
    const parsed = parseArtifactRecord(item)
    if (!parsed || !isK8sClusterArtifactObject(parsed)) continue
    return {
      ...(parsed as K8sClusterInspectionArtifact),
      runId: detail.run?.id || item.run_id,
    }
  }
  return null
}

function metricValue(artifact: K8sClusterInspectionArtifact | null, key: string): number | null {
  if (!artifact?.metrics?.length) return null
  const found = artifact.metrics.find((m) => m.key === key)
  if (!found || found.value == null || !Number.isFinite(Number(found.value))) return null
  return Number(found.value)
}

function parseUnboundPvcsFromChecks(artifact: K8sClusterInspectionArtifact | null): string[] {
  const chk = artifact?.checks?.find((c) => c.id === "k8s.pvc")
  if (!chk || chk.status === "pass" || !chk.detail) return []
  if (chk.detail.includes("全部 PVC 已 Bound")) return []
  return chk.detail
    .split(",")
    .map((s) => s.trim())
    .filter((s) => s.includes("/"))
}

export function buildClusterProjectOverview(params: {
  source: ClusterInventorySourceRef
  artifact?: K8sClusterInspectionArtifact | null
  systems?: BusinessSystemLinkInput[]
  machines?: MachineLinkInput[]
  targets?: Target[]
}): ClusterProjectOverview {
  const { source, artifact = null, systems = [], machines = [], targets = [] } = params
  const hasTelemetry = Boolean(artifact)

  // Identify namespace-scoped project Agents belonging to the same logical cluster.
  const scopedAgents = targets.filter(
    (t) =>
      t.cluster === source.cluster &&
      t.instance !== source.instance &&
      t.kubernetes_available === true &&
      t.manifest_cluster_available === false,
  )
  const scopedAgentByName = new Map<string, Target>()
  for (const agent of scopedAgents) {
    scopedAgentByName.set(agent.instance.trim().toLowerCase(), agent)
  }

  // Index business systems by explicit K8s deployment namespace and by website domain (for Ingress matching).
  const systemsByNamespace = new Map<string, ClusterLinkedSystemRef[]>()
  const systemsByDomain = new Map<string, Array<{ assetId: string; name: string; owner?: string; domain: string }>>()
  for (const sys of systems) {
    if (sys.active === false) continue
    for (const dep of sys.deployments ?? []) {
      const ns = (dep.namespace || "").trim().toLowerCase()
      if (!ns) continue
      if (dep.cluster && dep.cluster !== source.cluster) continue
      const list = systemsByNamespace.get(ns) ?? []
      if (!list.some((x) => x.assetId === sys.asset_id)) {
        list.push({ assetId: sys.asset_id, name: sys.name, owner: sys.owner, matchedBy: "deployment", domains: [] })
        systemsByNamespace.set(ns, list)
      }
    }
    for (const site of sys.websites ?? []) {
      const host = (site.domain || "").trim().toLowerCase()
      if (!host) continue
      const list = systemsByDomain.get(host) ?? []
      list.push({ assetId: sys.asset_id, name: sys.name, owner: sys.owner, domain: host })
      systemsByDomain.set(host, list)
    }
  }

  // Index machines by IP address for automatic Node <-> Machine linking.
  const machineByIp = new Map<string, { assetId: string; name: string; address: string }>()
  for (const m of machines) {
    const ip = (m.address || "").trim()
    if (!ip || machineByIp.has(ip)) continue
    machineByIp.set(ip, { assetId: m.asset_id, name: m.name, address: ip })
  }

  // Inventory namespace map (what was saved in static cluster_inventory_namespaces).
  const inventoryNsMap = new Map<string, ClusterInventoryNamespaceRef>()
  for (const ns of source.namespaces ?? []) {
    inventoryNsMap.set(ns.name.trim(), ns)
  }

  const abnormalPods = artifact?.abnormal_pods ?? []
  const unreadyWorkloads = artifact?.unready_workloads ?? []
  const unboundPvcs = parseUnboundPvcsFromChecks(artifact)
  const unboundPvcByNs = new Map<string, number>()
  for (const ref of unboundPvcs) {
    const ns = ref.split("/", 1)[0]?.trim()
    if (ns) unboundPvcByNs.set(ns, (unboundPvcByNs.get(ns) ?? 0) + 1)
  }

  // Build namespace project rows from either new `namespace_inventory` or synthesized legacy payload + static inventory.
  const projectMap = new Map<string, ClusterNamespaceProjectRow>()
  const ensureProject = (ns: string): ClusterNamespaceProjectRow => {
    const existing = projectMap.get(ns)
    if (existing) return existing
    const inv = inventoryNsMap.get(ns)
    const row: ClusterNamespaceProjectRow = {
      namespace: ns,
      phase: "Active",
      category: classifyK8sNamespaceCategory(ns, false),
      status: "empty",
      deployments: 0,
      statefulsets: 0,
      daemonsets: 0,
      jobs: 0,
      cronjobs: 0,
      totalWorkloads: 0,
      unreadyWorkloads: 0,
      podCount: 0,
      readyPodCount: 0,
      abnormalPodCount: 0,
      restartCount: 0,
      serviceCount: null,
      ingressCount: null,
      ingressHosts: [],
      pvcCount: null,
      unboundPvcCount: unboundPvcByNs.get(ns) ?? 0,
      cpuMillicores: null,
      memoryBytes: null,
      cpuPercent: null,
      memoryPercent: null,
      linkedSystems: [],
      scopedAgent: scopedAgentByName.get(ns.toLowerCase()) ?? null,
      hasDoopsAgent: false,
      inInventory: Boolean(inv),
      verifiedAt: inv?.verified_at,
    }
    projectMap.set(ns, row)
    return row
  }

  for (const ns of source.namespaces ?? []) {
    ensureProject(ns.name)
  }

  if (artifact?.namespace_inventory && artifact.namespace_inventory.length > 0) {
    for (const raw of artifact.namespace_inventory) {
      if (!raw.namespace) continue
      const row = ensureProject(raw.namespace)
      row.phase = raw.phase || "Active"
      row.deployments = raw.deployments ?? 0
      row.statefulsets = raw.statefulsets ?? 0
      row.daemonsets = raw.daemonsets ?? 0
      row.jobs = raw.jobs ?? 0
      row.cronjobs = raw.cronjobs ?? 0
      row.totalWorkloads = row.deployments + row.statefulsets + row.daemonsets
      row.unreadyWorkloads = raw.unready_workloads ?? 0
      row.podCount = raw.pod_count ?? 0
      row.readyPodCount = raw.ready_pod_count ?? Math.max(0, row.podCount - (raw.abnormal_pod_count ?? 0))
      row.abnormalPodCount = raw.abnormal_pod_count ?? 0
      row.restartCount = raw.restart_count ?? 0
      row.serviceCount = raw.service_count ?? 0
      row.ingressCount = raw.ingress_count ?? 0
      row.ingressHosts = (raw.ingress_hosts ?? []).filter(Boolean)
      row.pvcCount = raw.pvc_count ?? 0
      row.unboundPvcCount = raw.unbound_pvc_count ?? row.unboundPvcCount
      row.cpuMillicores = raw.cpu_millicores ?? null
      row.memoryBytes = raw.memory_bytes ?? null
      row.cpuPercent = raw.cpu_percent_of_allocatable ?? null
      row.memoryPercent = raw.memory_percent_of_allocatable ?? null
      row.hasDoopsAgent = Boolean(raw.has_doops_agent || row.scopedAgent)
      const hasRes =
        row.podCount +
          row.totalWorkloads +
          row.jobs +
          row.cronjobs +
          (row.serviceCount ?? 0) +
          (row.ingressCount ?? 0) +
          (row.pvcCount ?? 0) >
        0
      row.category = raw.category ?? classifyK8sNamespaceCategory(row.namespace, hasRes)
      row.status = raw.status ?? (row.category === "empty" ? "empty" : "pass")
    }
  } else if (artifact) {
    // Fallback synthesis from existing inspect-k8s-cluster artifact fields.
    for (const w of artifact.workload_inventory ?? []) {
      if (!w.namespace) continue
      const row = ensureProject(w.namespace)
      if (w.kind === "Deployment") row.deployments++
      else if (w.kind === "StatefulSet") row.statefulsets++
      else if (w.kind === "DaemonSet") row.daemonsets++
      row.totalWorkloads = row.deployments + row.statefulsets + row.daemonsets
      if (w.status === "warning") row.unreadyWorkloads++
    }
    for (const b of artifact.batch_inventory ?? []) {
      if (!b.namespace) continue
      const row = ensureProject(b.namespace)
      if (b.kind === "Job") row.jobs++
      else if (b.kind === "CronJob") row.cronjobs++
    }
    for (const u of artifact.namespace_usage ?? []) {
      if (!u.namespace) continue
      const row = ensureProject(u.namespace)
      row.podCount = u.pod_count ?? row.podCount
      row.abnormalPodCount = u.abnormal_pod_count ?? row.abnormalPodCount
      row.readyPodCount = Math.max(0, row.podCount - row.abnormalPodCount)
      row.restartCount = u.restart_count ?? row.restartCount
      row.cpuMillicores = u.cpu_millicores ?? null
      row.memoryBytes = u.memory_bytes ?? null
      row.cpuPercent = u.cpu_percent_of_allocatable ?? null
      row.memoryPercent = u.memory_percent_of_allocatable ?? null
    }
    const critNs = new Set(abnormalPods.filter((p) => p.status === "critical").map((p) => p.namespace))
    for (const row of projectMap.values()) {
      row.hasDoopsAgent = Boolean(row.scopedAgent)
      const hasRes = row.podCount + row.totalWorkloads + row.jobs + row.cronjobs > 0
      row.category = classifyK8sNamespaceCategory(row.namespace, hasRes)
      if (critNs.has(row.namespace)) row.status = "critical"
      else if (row.abnormalPodCount > 0 || row.unreadyWorkloads > 0 || row.unboundPvcCount > 0) row.status = "warning"
      else if (row.category === "empty") row.status = "empty"
      else row.status = "pass"
    }
  } else {
    // No inspection telemetry yet: classify statically observed namespaces cleanly.
    for (const row of projectMap.values()) {
      row.category = classifyK8sNamespaceCategory(row.namespace, true)
      row.status = "pass"
      row.hasDoopsAgent = Boolean(row.scopedAgent)
    }
  }

  // Attach automatic business system matches (explicit deployment binding + Ingress domain matching).
  for (const row of projectMap.values()) {
    const merged = new Map<string, ClusterLinkedSystemRef>()
    for (const sys of systemsByNamespace.get(row.namespace.toLowerCase()) ?? []) {
      merged.set(sys.assetId, { ...sys, domains: [...sys.domains] })
    }
    for (const host of row.ingressHosts) {
      for (const hit of systemsByDomain.get(host.toLowerCase()) ?? []) {
        const cur = merged.get(hit.assetId)
        if (cur) {
          if (!cur.domains.includes(hit.domain)) cur.domains.push(hit.domain)
        } else {
          merged.set(hit.assetId, {
            assetId: hit.assetId,
            name: hit.name,
            owner: hit.owner,
            matchedBy: "ingress",
            domains: [hit.domain],
          })
        }
      }
    }
    row.linkedSystems = [...merged.values()]
  }

  const catRank: Record<K8sNamespaceCategory, number> = { project: 0, system: 1, empty: 2 }
  const stRank: Record<K8sProjectHealthStatus, number> = { critical: 0, warning: 1, pass: 2, empty: 3 }
  const projects = [...projectMap.values()].sort((a, b) => {
    const c = catRank[a.category] - catRank[b.category]
    if (c !== 0) return c
    const s = stRank[a.status] - stRank[b.status]
    if (s !== 0) return s
    const cpuDiff = (b.cpuMillicores ?? -1) - (a.cpuMillicores ?? -1)
    if (cpuDiff !== 0) return cpuDiff
    const podDiff = b.podCount - a.podCount
    if (podDiff !== 0) return podDiff
    return a.namespace.localeCompare(b.namespace)
  })

  // Build node rows from either new `node_inventory` or legacy `node_usage`.
  const nodes: ClusterNodeRow[] = []
  if (artifact?.node_inventory && artifact.node_inventory.length > 0) {
    for (const n of artifact.node_inventory) {
      const ip = (n.ip || "").trim() || extractIPv4FromNodeName(n.name)
      nodes.push({
        name: n.name,
        ip,
        roles: n.roles ?? [],
        ready: n.ready !== false,
        schedulable: n.schedulable !== false,
        pressures: n.pressures ?? [],
        kubeletVersion: n.kubelet_version || "",
        osImage: n.os_image || "",
        podCount: n.pod_count ?? null,
        cpuAllocatableMillicores: n.cpu_allocatable_millicores ?? null,
        memoryAllocatableBytes: n.memory_allocatable_bytes ?? null,
        cpuMillicores: n.cpu_millicores ?? null,
        cpuPercent: n.cpu_percent ?? null,
        memoryBytes: n.memory_bytes ?? null,
        memoryPercent: n.memory_percent ?? null,
        rootFsPercent: n.root_fs_percent ?? null,
        imageFsPercent: n.image_fs_percent ?? null,
        diskMaxPercent: n.disk_max_percent ?? null,
        diskUsedBytes: n.disk_used_bytes ?? null,
        diskCapacityBytes: n.disk_capacity_bytes ?? null,
        inodeMaxPercent: n.inode_max_percent ?? null,
        linkedMachine: ip ? (machineByIp.get(ip) ?? null) : null,
      })
    }
  } else if (artifact?.node_usage && artifact.node_usage.length > 0) {
    const notReadySet = new Set<string>()
    const nodeChk = artifact.checks?.find((c) => c.id === "k8s.nodes")
    if (nodeChk && nodeChk.status !== "pass" && nodeChk.detail?.includes("：")) {
      for (const name of nodeChk.detail.split("：")[1].split(",")) {
        if (name.trim()) notReadySet.add(name.trim())
      }
    }
    for (const u of artifact.node_usage) {
      const ip = extractIPv4FromNodeName(u.node)
      nodes.push({
        name: u.node,
        ip,
        roles: u.node.includes("master") ? ["control-plane"] : [],
        ready: !notReadySet.has(u.node),
        schedulable: true,
        pressures: [],
        kubeletVersion: "",
        osImage: "",
        podCount: null,
        cpuAllocatableMillicores: null,
        memoryAllocatableBytes: null,
        cpuMillicores: u.cpu_millicores ?? null,
        cpuPercent: u.cpu_percent ?? null,
        memoryBytes: u.memory_bytes ?? null,
        memoryPercent: u.memory_percent ?? null,
        rootFsPercent: null,
        imageFsPercent: null,
        diskMaxPercent: null,
        diskUsedBytes: null,
        diskCapacityBytes: null,
        inodeMaxPercent: null,
        linkedMachine: ip ? (machineByIp.get(ip) ?? null) : null,
      })
    }
  }

  nodes.sort((a, b) => {
    const score = (n: ClusterNodeRow) =>
      (!n.ready
        ? 0
        : n.pressures.length > 0 || (n.diskMaxPercent ?? 0) >= 90
          ? 1
          : (n.diskMaxPercent ?? 0) >= 80 || (n.memoryPercent ?? 0) >= 90 || (n.cpuPercent ?? 0) >= 90
            ? 2
            : !n.schedulable
              ? 3
              : 4)
    const d = score(a) - score(b)
    if (d !== 0) return d
    const diskDiff = (b.diskMaxPercent ?? -1) - (a.diskMaxPercent ?? -1)
    if (diskDiff !== 0) return diskDiff
    const memDiff = (b.memoryPercent ?? -1) - (a.memoryPercent ?? -1)
    if (memDiff !== 0) return memDiff
    return a.name.localeCompare(b.name)
  })

  const nodesTotal = metricValue(artifact, "k8s_nodes_total") ?? nodes.length
  const nodesNotReady = metricValue(artifact, "node_bad") ?? nodes.filter((n) => !n.ready).length
  const nodesReady = Math.max(0, nodesTotal - nodesNotReady)
  const nodesUnschedulable = nodes.filter((n) => !n.schedulable).length
  const nodesPressured = metricValue(artifact, "node_pressure") ?? nodes.filter((n) => n.pressures.length > 0).length

  const podsTotal = metricValue(artifact, "k8s_pods_total") ?? projects.reduce((acc, p) => acc + p.podCount, 0)
  const podsAbnormal = metricValue(artifact, "pod_bad") ?? abnormalPods.length
  const podsReady = Math.max(0, podsTotal - podsAbnormal)
  const podsPending = metricValue(artifact, "pod_pending") ?? 0
  const podsFailed = metricValue(artifact, "pod_fail") ?? 0
  const podRestarts = metricValue(artifact, "pod_restart") ?? projects.reduce((acc, p) => acc + p.restartCount, 0)

  const workloadsTotal = metricValue(artifact, "ctl_total") ?? (artifact?.workload_inventory?.length ?? projects.reduce((acc, p) => acc + p.totalWorkloads, 0))
  const workloadsUnready = metricValue(artifact, "ctl_bad") ?? unreadyWorkloads.length

  const projectCount = projects.filter((p) => p.category === "project").length
  const systemCount = projects.filter((p) => p.category === "system").length
  const emptyCount = projects.filter((p) => p.category === "empty").length
  const abnormalNamespaceCount = projects.filter((p) => p.status === "critical" || p.status === "warning").length

  const cpuUsedMillicores = metricValue(artifact, "k8s_node_cpu_millicores") ?? metricValue(artifact, "k8s_pod_cpu_millicores")
  const cpuAllocatableMillicores = artifact?.asset_inventory?.allocatable?.cpu_millicores ?? metricValue(artifact, "node_cpu_cap")
  const cpuPercent = metricValue(artifact, "node_cpu_pct") ?? metricValue(artifact, "pod_cpu_pct")
  const memoryUsedBytes = metricValue(artifact, "k8s_node_memory_bytes") ?? metricValue(artifact, "k8s_pod_memory_bytes")
  const memoryAllocatableBytes = artifact?.asset_inventory?.allocatable?.memory_bytes ?? metricValue(artifact, "node_mem_cap")
  const memoryPercent = metricValue(artifact, "node_mem_pct") ?? metricValue(artifact, "pod_mem_pct")

  const pvcsTotal = artifact?.asset_inventory?.pvcs ?? metricValue(artifact, "k8s_pvcs_total")
  const pvcsBound = artifact?.asset_inventory?.bound_pvcs ?? metricValue(artifact, "pvc_bound")
  const pvcsUnbound = metricValue(artifact, "pvc_bad") ?? unboundPvcs.length

  const rawStatus = (artifact?.status || "").toLowerCase()
  const overallStatus: ClusterOverviewKPIs["overallStatus"] =
    rawStatus === "critical" || rawStatus === "error"
      ? "critical"
      : rawStatus === "warning"
        ? "warning"
        : rawStatus === "pass" || rawStatus === "ok"
          ? "pass"
          : "unknown"

  return {
    hasTelemetry,
    kpis: {
      nodesTotal,
      nodesReady,
      nodesNotReady,
      nodesUnschedulable,
      nodesPressured,
      namespacesTotal: Math.max(projects.length, artifact?.asset_inventory?.namespaces ?? 0),
      projectCount,
      systemCount,
      emptyCount,
      abnormalNamespaceCount,
      podsTotal,
      podsReady,
      podsAbnormal,
      podsPending,
      podsFailed,
      podRestarts,
      workloadsTotal,
      workloadsUnready,
      jobsTotal: artifact?.asset_inventory?.jobs ?? metricValue(artifact, "k8s_jobs_total") ?? 0,
      cronjobsTotal: artifact?.asset_inventory?.cronjobs ?? metricValue(artifact, "cron_total") ?? 0,
      servicesTotal: artifact?.asset_inventory?.services ?? metricValue(artifact, "svc_total"),
      ingressesTotal: artifact?.asset_inventory?.ingresses ?? metricValue(artifact, "ing_total"),
      pvcsTotal,
      pvcsBound,
      pvcsUnbound,
      cpuUsedMillicores,
      cpuAllocatableMillicores,
      cpuPercent,
      memoryUsedBytes,
      memoryAllocatableBytes,
      memoryPercent,
      overallStatus,
      collectedAt: artifact?.collected_at || "",
      runId: artifact?.runId || "",
      summary: artifact?.summary || "",
    },
    projects,
    nodes,
    abnormalPods,
    unreadyWorkloads,
    unboundPvcs,
    scopedAgents,
  }
}
