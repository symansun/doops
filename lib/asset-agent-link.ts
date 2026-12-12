import type { ManifestResource } from "./assets.ts"
import { resourceKindLabel } from "./target-manifest.ts"

export interface CatalogAssetLike {
  kind: "database" | "image" | "repository"
  name: string
  environment?: string
  details: Record<string, string>
}

export interface BusinessWebsiteLike {
  name: string
  environment?: string
  scheme: string
  domain: string
  path?: string
  cluster?: string
  instance?: string
}

export interface BusinessDeploymentLike {
  cluster: string
  instance: string
  namespace: string
  application: string
  database?: string
}

export interface BusinessSystemLike {
  asset_id: string
  name: string
  owner?: string
}

export interface MachineAssetLike {
  asset_id: string
  name: string
  kind?: string
  address?: string
}

export function formatCatalogAssetAddress(row: CatalogAssetLike): string {
  const d = row.details
  switch (row.kind) {
    case "image":
      return `${d.registry ?? ""}/${d.repository ?? ""}${d.version?.startsWith("sha256:") ? "@" : ":"}${d.version ?? ""}`
    case "repository": {
      const base = `${d.provider ? `${d.provider} · ` : ""}${d.url ?? ""}${d.default_branch ? ` (${d.default_branch})` : ""}`
      return d.credential_ref ? `${base} · 凭据 ${d.credential_ref}` : base
    }
    case "database":
      return `${d.engine ?? ""} · ${d.host ?? ""}:${d.port ?? ""} / ${d.database ?? ""}`
  }
}

export function formatBusinessWebsiteUrl(site: Pick<BusinessWebsiteLike, "scheme" | "domain" | "path">): string {
  const scheme = site.scheme === "http" ? "http" : "https"
  const rawPath = (site.path ?? "/").trim() || "/"
  const path = rawPath.startsWith("/") ? rawPath : `/${rawPath}`
  return `${scheme}://${site.domain}${path}`
}

export function buildCatalogAssetPrompt(row: CatalogAssetLike): string {
  const envNote = row.environment ? `（环境 ${row.environment}）` : ""
  const d = row.details
  switch (row.kind) {
    case "repository": {
      const credNote = d.credential_ref
        ? `，关联 Git 凭据「${d.credential_ref}」（请走受管 gitCheckout 凭据，不要输出明文令牌）`
        : ""
      return `请基于资源目录中的代码仓库「${row.name}」${envNote}：平台 ${d.provider || "Git"}，地址 ${d.url}，默认分支 ${d.default_branch || "main"}${credNote}。请先读取工作区 target.json 核对元数据并协助检查仓库状态或执行后续操作：`
    }
    case "database":
      return `请基于资源目录中的数据库「${row.name}」${envNote}：${d.engine} 数据库 ${d.database}（${d.host}:${d.port}）。请先核对 target.json 与已绑定的受管数据库凭据，协助只读巡检或查询：`
    case "image":
      return `请基于资源目录中的镜像「${row.name}」${envNote}：${formatCatalogAssetAddress(row)}。请协助核对目标集群中的镜像使用情况、拉取或构建同步：`
  }
}

export function buildBusinessWebsitePrompt(system: BusinessSystemLike, site: BusinessWebsiteLike): string {
  const envNote = site.environment ? `（环境 ${site.environment}）` : ""
  const label = site.name || site.domain
  return `请基于业务系统「${system.name}」（编号 ${system.asset_id}）的网站入口「${label}」${envNote}：${formatBusinessWebsiteUrl(site)}。请核查站点可用性、Nginx/Ingress 路由、TLS 证书与近期日志异常（只读）：`
}

export function buildBusinessDeploymentPrompt(system: BusinessSystemLike, dep: BusinessDeploymentLike): string {
  const dbPart = dep.database ? `，依赖数据库「${dep.database}」` : ""
  return `请基于业务系统「${system.name}」（编号 ${system.asset_id}）：排查目标 ${dep.cluster}/${dep.instance} 命名空间 ${dep.namespace} 下的应用「${dep.application}」${dbPart} 的当前运行状态、工作负载健康与近期事件：`
}

export function buildMachineAssetPrompt(machine: MachineAssetLike): string {
  const addrPart = machine.address ? `（地址 ${machine.address}）` : ""
  return `请基于机器资产「${machine.name}」（编号 ${machine.asset_id}）${addrPart}，巡检主机负载、内存、磁盘、关键进程与系统健康状态：`
}

export function formatManifestAttributes(attrs?: Record<string, string>): string {
  if (!attrs) return ""
  const entries = Object.entries(attrs).filter(([, v]) => Boolean(v && v.trim()))
  if (!entries.length) return ""
  const labels: Record<string, string> = {
    provider: "平台",
    url: "地址",
    default_branch: "分支",
    credential_ref: "凭据",
    environment: "环境",
    engine: "引擎",
    database: "库名",
    scheme: "协议",
    domain: "域名",
    path: "路径",
    registry: "仓库",
    repository: "镜像",
    version: "版本",
    address: "地址",
    owner: "负责人",
    deployments: "部署",
  }
  return entries
    .filter(([k]) => k !== "active")
    .map(([k, v]) => `${labels[k] ?? k}: ${v}`)
    .join(" · ")
}

export function buildManifestResourcePrompt(resource: ManifestResource): string {
  const kindLabel = resourceKindLabel(resource.kind)
  const attrSummary = formatManifestAttributes(resource.attributes)
  const detailPart = attrSummary ? `（${attrSummary}）` : ""
  return `请基于目标资源清单中的${kindLabel}「${resource.name}」（ref: ${resource.ref}）${detailPart}，核对现场状态并协助排查：`
}
