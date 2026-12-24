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
      const credNote = d.credential_ref ? `，已关联访问凭据「${d.credential_ref}」` : ""
      return `请检查代码仓库「${row.name}」${envNote}（地址 ${d.url}，默认分支 ${d.default_branch || "main"}${credNote}）的状态并协助排查：`
    }
    case "database":
      return `请对数据库「${row.name}」${envNote}（${d.engine} / ${d.database}，${d.host}:${d.port}）进行只读巡检与状态检查：`
    case "image":
      return `请核对镜像「${row.name}」${envNote}（${formatCatalogAssetAddress(row)}）的使用情况与同步状态：`
  }
}

export function buildBusinessWebsitePrompt(system: BusinessSystemLike, site: BusinessWebsiteLike): string {
  const envNote = site.environment ? `（${site.environment}）` : ""
  const label = site.name || site.domain
  return `请检查业务系统「${system.name}」网站「${label}」${envNote}（${formatBusinessWebsiteUrl(site)}）的访问可用性、响应耗时、HTTPS 证书有效期与近期异常：`
}

export function buildBusinessDeploymentPrompt(system: BusinessSystemLike, dep: BusinessDeploymentLike): string {
  const dbPart = dep.database ? `，关联数据库「${dep.database}」` : ""
  return `请检查业务系统「${system.name}」在 ${dep.cluster}/${dep.instance}（${dep.namespace}）下应用「${dep.application}」${dbPart} 的当前运行状态与近期异常：`
}

export function buildMachineAssetPrompt(machine: MachineAssetLike): string {
  const addrPart = machine.address ? `（${machine.address}）` : ""
  return `请巡检主机「${machine.name}」${addrPart}的负载、内存、磁盘、关键进程与系统健康状态：`
}

export function buildK8sNamespacePrompt(clusterName: string, namespace: string, systemNames: string[] = []): string {
  const sysPart = systemNames.length > 0 ? `（对应业务：${systemNames.slice(0, 3).join("、")}）` : ""
  return `请只读排查集群「${clusterName}」下项目命名空间「${namespace}」${sysPart}的工作负载副本、异常或高重启 Pod、近期事件、资源占用与入口服务状态：`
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
