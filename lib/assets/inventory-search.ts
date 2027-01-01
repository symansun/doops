import { apiRequest } from "../core/api-client.ts"
import type { Session } from "../core/client.ts"
import type { AssetArea, CatalogKind } from "../console/console-views.ts"

export type InventorySearchKind =
  | "machine"
  | "cluster"
  | "system"
  | "website"
  | "database"
  | "image"
  | "repository"
  | "credential"

export interface InventorySearchItem {
  kind: InventorySearchKind
  id: string
  name: string
  description?: string
  target?: string
  state?: string
  attributes?: Record<string, unknown>
}

export interface InventorySearchResponse {
  query: string
  match_mode?: string
  scope: {
    is_admin: boolean
    authorized_targets_count?: number
  }
  total: number
  returned: number
  truncated: boolean
  partial?: boolean
  counts_by_kind: Record<string, number>
  source_errors?: Record<string, string>
  items: InventorySearchItem[]
}

export const INVENTORY_SEARCH_KIND_OPTIONS: ReadonlyArray<{
  value: "" | InventorySearchKind
  label: string
}> = [
  { value: "", label: "全部类型" },
  { value: "machine", label: "机器台账" },
  { value: "system", label: "业务系统" },
  { value: "website", label: "站点入口" },
  { value: "cluster", label: "K8s 集群" },
  { value: "database", label: "数据库" },
  { value: "image", label: "镜像" },
  { value: "repository", label: "代码仓库" },
  { value: "credential", label: "托管凭据" },
]

const KIND_LABELS: Record<InventorySearchKind, string> = {
  machine: "机器台账",
  cluster: "K8s 集群",
  system: "业务系统",
  website: "站点入口",
  database: "数据库",
  image: "镜像",
  repository: "代码仓库",
  credential: "托管凭据",
}

export function inventoryKindLabel(kind: string): string {
  return KIND_LABELS[kind as InventorySearchKind] ?? kind
}

export type InventorySearchNavigation =
  | { type: "assets"; area: AssetArea; machineId?: string }
  | { type: "catalog"; kind: Exclude<CatalogKind, "k8s" | "credentials"> }
  | { type: "credentials"; targetKey?: string }

export function resolveInventorySearchNavigation(item: InventorySearchItem): InventorySearchNavigation {
  switch (item.kind) {
    case "machine":
      return { type: "assets", area: "machines", machineId: item.id || undefined }
    case "cluster":
      return { type: "assets", area: "clusters" }
    case "system":
    case "website":
      return { type: "assets", area: "systems" }
    case "database":
      return { type: "catalog", kind: "database" }
    case "image":
      return { type: "catalog", kind: "image" }
    case "repository":
      return { type: "catalog", kind: "repository" }
    case "credential":
      return { type: "credentials", targetKey: item.target || undefined }
    default:
      return { type: "assets", area: "machines" }
  }
}

export function formatInventoryItemSubtitle(item: InventorySearchItem): string {
  const parts: string[] = []
  const attrs = item.attributes ?? {}
  if (typeof attrs.address === "string" && attrs.address) parts.push(attrs.address)
  if (typeof attrs.domain === "string" && attrs.domain) parts.push(attrs.domain)
  if (typeof attrs.url === "string" && attrs.url) parts.push(attrs.url)
  if (typeof attrs.credential_type === "string" && attrs.credential_type) parts.push(attrs.credential_type)
  if (item.target) parts.push(item.target)
  if (item.description) parts.push(item.description)
  return parts.join(" · ")
}

const DEMO_SEARCH_ITEMS: InventorySearchItem[] = [
  {
    kind: "machine",
    id: "vm-web-01",
    name: "统一网关与门户节点 01",
    description: "生产边缘网关与反代节点（已绑定受管 SSH 凭据）",
    target: "prod-cn/web-01",
    state: "active",
    attributes: { address: "10.0.1.11" },
  },
  {
    kind: "machine",
    id: "ssh-legacy-01",
    name: "无 Agent 存量业务主机 (SSH 纳管)",
    description: "经中转 Agent 零入站端口 SSH/SFTP 受管主机",
    target: "prod-cn/web-01",
    state: "active",
    attributes: { address: "10.0.3.41" },
  },
  {
    kind: "cluster",
    id: "k8s-prod-cn",
    name: "核心业务生产集群",
    description: "Kubernetes v1.30.4 · 4 个已核验命名空间",
    target: "prod-cn/web-02",
    state: "active",
  },
  {
    kind: "system",
    id: "sys-cloud-portal",
    name: "统一云控制台与开放网关",
    description: "对外控制台门户与开放 API 网关",
    target: "prod-cn/web-02",
    state: "active",
  },
  {
    kind: "website",
    id: "site-portal-acme",
    name: "https://portal.acme.example/",
    description: "统一云控制台官网入口",
    target: "prod-cn/web-01",
    state: "active",
    attributes: { domain: "portal.acme.example", url: "https://portal.acme.example/", system_id: "sys-cloud-portal" },
  },
  {
    kind: "database",
    id: "db-pg-main",
    name: "PostgreSQL 核心主库",
    description: "acme_core 关系型核心主库",
    target: "staging/db-01",
    state: "ready",
    attributes: { address: "10.0.2.21:5432" },
  },
  {
    kind: "image",
    id: "img-cloud-portal",
    name: "harbor.acme.example/apps/cloud-portal:2.4.1",
    description: "内网 Harbor 生产服务镜像",
    target: "prod-cn/web-02",
    state: "active",
  },
  {
    kind: "repository",
    id: "repo-cloud-portal",
    name: "统一云控制台源码仓库",
    description: "GitOps 源码与 Helm 编排仓库",
    target: "prod-cn/web-01",
    state: "active",
    attributes: { url: "https://git.acme.example/platform/cloud-portal" },
  },
  {
    kind: "credential",
    id: "cred_demo_oss",
    name: "cluster-oss-s3",
    description: "文件库对象存储托管密钥（仅元数据）",
    target: "prod-cn/web-02",
    state: "active",
    attributes: { credential_type: "opaque" },
  },
  {
    kind: "credential",
    id: "cred_demo_registry",
    name: "registry-production",
    description: "生产 Harbor 镜像仓库受管凭据",
    target: "prod-cn/web-02",
    state: "active",
    attributes: { credential_type: "registry" },
  },
  {
    kind: "credential",
    id: "cred_demo_ssh_prod",
    name: "ssh-prod-ops",
    description: "Linux 主机受管 SSH 运维密钥",
    target: "prod-cn/web-01",
    state: "active",
    attributes: { credential_type: "opaque" },
  },
]

export async function fetchInventorySearch(
  session: Session,
  params: {
    q?: string
    kind?: "" | InventorySearchKind
    limit?: number
  },
  signal?: AbortSignal,
): Promise<InventorySearchResponse> {
  const q = (params.q ?? "").trim()
  const kind = params.kind ?? ""
  const limit = params.limit ?? 30

  if (session.demo) {
    const lower = q.toLowerCase()
    const matched = DEMO_SEARCH_ITEMS.filter((item) => {
      if (kind && item.kind !== kind) return false
      if (!lower) return true
      const hay = `${item.name} ${item.id} ${item.description ?? ""} ${item.target ?? ""} ${formatInventoryItemSubtitle(item)}`.toLowerCase()
      return hay.includes(lower)
    })
    const counts: Record<string, number> = {}
    for (const item of matched) {
      counts[item.kind] = (counts[item.kind] ?? 0) + 1
    }
    const sliced = matched.slice(0, limit)
    return {
      query: q,
      scope: { is_admin: Boolean(session.isAdmin), authorized_targets_count: 1 },
      total: matched.length,
      returned: sliced.length,
      truncated: matched.length > sliced.length,
      counts_by_kind: counts,
      items: sliced,
    }
  }

  const qs = new URLSearchParams()
  if (q) qs.set("q", q)
  if (kind) qs.set("kinds", kind)
  qs.set("limit", String(limit))
  const suffix = qs.toString() ? `?${qs.toString()}` : ""
  return await apiRequest<InventorySearchResponse>(`/api/search${suffix}`, {
    method: "GET",
    signal,
  })
}
