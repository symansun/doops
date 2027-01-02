import { TOOLS } from "../core/gateway.ts"
import { callTool, type Session, type Target } from "../core/client.ts"

export const K8S_OVERVIEW_QUERIES = [
  { key: "pods", label: "Pod", kind: "pods", allNamespaces: true },
  { key: "deployments", label: "Deployment", kind: "deployments", allNamespaces: true },
  { key: "statefulsets", label: "StatefulSet", kind: "statefulsets", allNamespaces: true },
  { key: "daemonsets", label: "DaemonSet", kind: "daemonsets", allNamespaces: true },
  { key: "jobs", label: "Job", kind: "jobs", allNamespaces: true },
  { key: "cronjobs", label: "CronJob", kind: "cronjobs", allNamespaces: true },
  { key: "services", label: "Service", kind: "services", allNamespaces: true },
  { key: "ingresses", label: "Ingress", kind: "ingresses", allNamespaces: true },
  { key: "pvcs", label: "PVC", kind: "pvc", allNamespaces: true },
  { key: "namespaces", label: "命名空间", kind: "namespaces", allNamespaces: false },
  { key: "nodes", label: "节点", kind: "nodes", allNamespaces: false },
] as const

export type K8sOverviewKey = (typeof K8S_OVERVIEW_QUERIES)[number]["key"]

export type K8sResource = {
  name: string
  namespace?: string
  status?: string
  ready?: string
  cpu?: string
  memory?: string
  detail?: string
  hosts?: string[]
}

export interface LiveNamespaceProjectSummary {
  namespace: string
  status: string
  deployments: number
  statefulsets: number
  daemonsets: number
  unreadyWorkloads: number
  pods: number
  readyPods: number
  abnormalPods: number
  services: number
  ingresses: number
  hosts: string[]
  pvcs: number
  unboundPvcs: number
}

export type K8sResourceGroup = {
  items: K8sResource[]
  error?: string
}

export type K8sOverview = Partial<Record<K8sOverviewKey, K8sResourceGroup>> & {
  fetchedAt: string
}

type ResourceList = {
  kind?: string
  items?: Array<Record<string, unknown>>
  metadata?: Record<string, unknown>
}

function metadataOf(item: Record<string, unknown>) {
  return (item.metadata && typeof item.metadata === "object" ? item.metadata : {}) as Record<string, unknown>
}

function stringValue(value: unknown): string | undefined {
  return typeof value === "string" && value ? value : undefined
}

function numberValue(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined
}

function itemFor(key: K8sOverviewKey, item: Record<string, unknown>): K8sResource {
  const metadata = metadataOf(item)
  const spec = (item.spec && typeof item.spec === "object" ? item.spec : {}) as Record<string, unknown>
  const status = (item.status && typeof item.status === "object" ? item.status : {}) as Record<string, unknown>
  const name = stringValue(metadata.name)
  if (!name) throw new Error(`${key} 资源缺少名称`)
  const resource: K8sResource = {
    name,
    namespace: stringValue(metadata.namespace),
  }

  if (key === "nodes") {
    const conditions = Array.isArray(status.conditions) ? status.conditions : []
    const ready = conditions.find((condition) => {
      if (!condition || typeof condition !== "object") return false
      const value = condition as Record<string, unknown>
      return value.type === "Ready"
    }) as Record<string, unknown> | undefined
    resource.status = ready?.status === "True" ? "Ready" : ready?.status === "False" ? "NotReady" : "Unknown"
    const capacity = status.capacity as Record<string, unknown> | undefined
    resource.cpu = stringValue(capacity?.cpu)
    resource.memory = stringValue(capacity?.memory)
  } else if (key === "namespaces") {
    resource.status = stringValue(status.phase) || "Unknown"
  } else if (key === "deployments" || key === "statefulsets") {
    const desired = numberValue(spec.replicas) ?? 0
    const ready = numberValue(status.readyReplicas) ?? 0
    resource.ready = `${ready}/${desired}`
    resource.status = ready >= desired ? "Ready" : ready > 0 ? "Progressing" : "Unavailable"
  } else if (key === "daemonsets") {
    const desired = numberValue(status.desiredNumberScheduled)
    const ready = numberValue(status.numberReady)
    if (desired !== undefined && ready !== undefined) {
      resource.ready = `${ready}/${desired}`
      resource.status = ready >= desired ? "Ready" : ready > 0 ? "Progressing" : "Unavailable"
    } else {
      resource.status = "Unknown"
    }
  } else if (key === "jobs") {
    const desired = numberValue(spec.completions)
    const succeeded = numberValue(status.succeeded) ?? 0
    const failed = numberValue(status.failed) ?? 0
    resource.ready = desired === undefined ? `${succeeded}` : `${succeeded}/${desired}`
    resource.status = failed > 0 ? "Failed" : desired !== undefined && succeeded >= desired ? "Complete" : "Running"
  } else if (key === "cronjobs") {
    const active = Array.isArray(status.active) ? status.active.length : 0
    resource.ready = `${active} active`
    resource.status = spec.suspend === true ? "Suspended" : status.lastScheduleTime ? "Scheduled" : "Pending"
  } else if (key === "services") {
    const svcType = stringValue(spec.type) || "ClusterIP"
    const clusterIP = stringValue(spec.clusterIP) || ""
    const ports = Array.isArray(spec.ports)
      ? spec.ports
          .map((p) => {
            if (!p || typeof p !== "object") return ""
            const rec = p as Record<string, unknown>
            const port = numberValue(rec.port)
            const nodePort = numberValue(rec.nodePort)
            return port != null ? (nodePort != null ? `${port}:${nodePort}` : `${port}`) : ""
          })
          .filter(Boolean)
      : []
    resource.status = svcType
    resource.ready = ports.length > 0 ? ports.slice(0, 3).join(", ") : clusterIP || "—"
    resource.detail = clusterIP
  } else if (key === "ingresses") {
    const rules = Array.isArray(spec.rules) ? spec.rules : []
    const hosts = Array.from(
      new Set(
        rules
          .map((r) => (r && typeof r === "object" ? stringValue((r as Record<string, unknown>).host) : undefined))
          .filter((h): h is string => Boolean(h)),
      ),
    )
    const hasTls = Array.isArray(spec.tls) && spec.tls.length > 0
    resource.status = hasTls ? "HTTPS" : "HTTP"
    resource.ready = hosts.length > 0 ? hosts.join(", ") : "—"
    resource.hosts = hosts
  } else if (key === "pvcs") {
    resource.status = stringValue(status.phase) || "Pending"
    const capacity = status.capacity as Record<string, unknown> | undefined
    const req = (spec.resources as Record<string, unknown> | undefined)?.requests as Record<string, unknown> | undefined
    resource.ready = stringValue(capacity?.storage) || stringValue(req?.storage) || "—"
    resource.detail = stringValue(spec.storageClassName)
  } else {
    resource.status = stringValue(status.phase) || "Unknown"
    const containerStatuses = Array.isArray(status.containerStatuses) ? status.containerStatuses : []
    const readyCount = containerStatuses.filter((container) => {
      return Boolean(container && typeof container === "object" && (container as Record<string, unknown>).ready === true)
    }).length
    if (containerStatuses.length > 0) resource.ready = `${readyCount}/${containerStatuses.length}`
  }

  return resource
}

export function parseK8sResourceList(output: string, key: K8sOverviewKey): K8sResource[] {
  let value: ResourceList
  try {
    value = JSON.parse(output) as ResourceList
  } catch {
    throw new Error(`${K8S_OVERVIEW_QUERIES.find((query) => query.key === key)?.label || key} 返回了无法解析的 JSON`)
  }
  const items = value?.items
  if (!Array.isArray(items) || items.some((item) => !item || typeof item !== "object")) {
    throw new Error(`${K8S_OVERVIEW_QUERIES.find((query) => query.key === key)?.label || key} 返回格式无效`)
  }
  return items.map((item) => itemFor(key, item as Record<string, unknown>))
}

async function fetchResourceGroup(
  session: Session,
  target: Pick<Target, "cluster" | "instance">,
  sessionId: string,
  query: (typeof K8S_OVERVIEW_QUERIES)[number],
  signal: AbortSignal,
  namespace: string,
): Promise<K8sResourceGroup> {
  let output = ""
  try {
    await callTool(
      session,
      {
        cluster: target.cluster,
        instance: target.instance,
        tool: TOOLS.k8s,
        signal,
        arguments: {
          session_id: sessionId,
          operation: "get",
          kind: query.kind,
          output: "json",
          ...(namespace ? { namespace } : query.allNamespaces ? { all_namespaces: true } : {}),
        },
      },
      (event) => {
        if (event.type === "output") output += event.data
      },
    )
    return { items: parseK8sResourceList(output, query.key) }
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error)
    const detail = output.split("\n").find((line) => /^Error from server|^error:/i.test(line))
    return { items: [], error: detail ? `${message} · ${detail}` : message }
  }
}

export async function fetchK8sOverview(
  session: Session,
  target: Pick<Target, "cluster" | "instance">,
  sessionId: string,
  signal: AbortSignal,
  namespace = "",
): Promise<K8sOverview> {
  const queries = namespace ? K8S_OVERVIEW_QUERIES.filter((query) => query.allNamespaces) : K8S_OVERVIEW_QUERIES
  const groups = await Promise.all(
    queries.map(async (query) => [query.key, await fetchResourceGroup(session, target, sessionId, query, signal, namespace)] as const),
  )
  const overview = Object.fromEntries(groups)
  return { ...overview, fetchedAt: new Date().toISOString() }
}

/**
 * Aggregates live K8s overview resources by namespace so operators immediately see a
 * project-first view (one namespace = one project) before drilling into individual Pods.
 */
export function buildLiveNamespaceProjects(overview: K8sOverview | null | undefined): LiveNamespaceProjectSummary[] {
  if (!overview) return []
  const byNs = new Map<string, LiveNamespaceProjectSummary>()
  const ensure = (ns: string, status = "Active"): LiveNamespaceProjectSummary => {
    const cur = byNs.get(ns)
    if (cur) return cur
    const next: LiveNamespaceProjectSummary = {
      namespace: ns,
      status,
      deployments: 0,
      statefulsets: 0,
      daemonsets: 0,
      unreadyWorkloads: 0,
      pods: 0,
      readyPods: 0,
      abnormalPods: 0,
      services: 0,
      ingresses: 0,
      hosts: [],
      pvcs: 0,
      unboundPvcs: 0,
    }
    byNs.set(ns, next)
    return next
  }

  for (const ns of overview.namespaces?.items ?? []) {
    ensure(ns.name, ns.status || "Active")
  }
  for (const dep of overview.deployments?.items ?? []) {
    if (!dep.namespace) continue
    const row = ensure(dep.namespace)
    row.deployments++
    if (dep.status && dep.status !== "Ready") row.unreadyWorkloads++
  }
  for (const sts of overview.statefulsets?.items ?? []) {
    if (!sts.namespace) continue
    const row = ensure(sts.namespace)
    row.statefulsets++
    if (sts.status && sts.status !== "Ready") row.unreadyWorkloads++
  }
  for (const ds of overview.daemonsets?.items ?? []) {
    if (!ds.namespace) continue
    const row = ensure(ds.namespace)
    row.daemonsets++
    if (ds.status && ds.status !== "Ready") row.unreadyWorkloads++
  }
  for (const pod of overview.pods?.items ?? []) {
    if (!pod.namespace) continue
    const row = ensure(pod.namespace)
    row.pods++
    const readyParts = pod.ready?.split("/")
    const allContainersReady = !readyParts || (readyParts.length === 2 && readyParts[0] === readyParts[1])
    const ok = (pod.status === "Running" && allContainersReady) || pod.status === "Succeeded"
    if (ok) row.readyPods++
    else row.abnormalPods++
  }
  for (const svc of overview.services?.items ?? []) {
    if (!svc.namespace) continue
    ensure(svc.namespace).services++
  }
  for (const ing of overview.ingresses?.items ?? []) {
    if (!ing.namespace) continue
    const row = ensure(ing.namespace)
    row.ingresses++
    for (const h of ing.hosts ?? []) {
      if (!row.hosts.includes(h)) row.hosts.push(h)
    }
  }
  for (const pvc of overview.pvcs?.items ?? []) {
    if (!pvc.namespace) continue
    const row = ensure(pvc.namespace)
    row.pvcs++
    if (pvc.status && pvc.status !== "Bound") row.unboundPvcs++
  }

  return [...byNs.values()].sort((a, b) => {
    const aErr = a.abnormalPods > 0 || a.unreadyWorkloads > 0 || a.unboundPvcs > 0 ? 0 : 1
    const bErr = b.abnormalPods > 0 || b.unreadyWorkloads > 0 || b.unboundPvcs > 0 ? 0 : 1
    if (aErr !== bErr) return aErr - bErr
    if (b.pods !== a.pods) return b.pods - a.pods
    return a.namespace.localeCompare(b.namespace)
  })
}
