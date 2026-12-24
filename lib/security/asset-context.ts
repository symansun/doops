// Read-only CMDB Context Bridge for DoSecurity.
// Ownership boundary:
//   - DoOps Core (CMDB / assets) owns machine ledgers, OS/SSH credentials, business systems, and repositories.
//   - DoSecurity consumes ONLY lightweight read-only enrichment references (display name, owner, key-asset tag,
//     exposure tag, aggregate totals) via this adapter so security-center.ts never couples to CMDB schemas.

import {
  assetGet,
  assetPost,
  type BusinessSystemRecord,
  type MachineAssetRecord,
} from "../assets/assets.ts"

export { assetGet, assetPost }

export interface SecurityDomainContextRef {
  domain: string
  name: string
  url: string
  systemName: string
  owner: string
  isKeyAsset: boolean
  tagExposure: "external" | "internal" | "unknown"
}

export interface SecurityHostContextRef {
  assetId: string
  name: string
  ip: string
  owner: string
  sysTag: string
  isKeyAsset: boolean
}

export interface SecuritySystemContextRef {
  assetId: string
  name: string
  owner: string
  domains: string[]
  isKeyAsset: boolean
}

export interface SecurityInventoryTotals {
  machines: number
  websites: number
  systems: number
  repositories: number
}

export interface SecurityAssetContext {
  domains: ReadonlyMap<string, SecurityDomainContextRef>
  hostsByIp: ReadonlyMap<string, SecurityHostContextRef>
  hostsById: ReadonlyMap<string, SecurityHostContextRef>
  systems: readonly SecuritySystemContextRef[]
  totals: SecurityInventoryTotals
}

export interface RawSecurityInventorySnapshot {
  machines?: readonly MachineAssetRecord[]
  systems?: readonly BusinessSystemRecord[]
  repositoryCount?: number
}

export function normalizeSecurityDomain(raw: string): string {
  const s = String(raw ?? "").trim().toLowerCase()
  if (!s) return ""
  try {
    if (s.includes("://")) {
      return new URL(s).hostname.toLowerCase()
    }
  } catch {
    // fall through
  }
  return s.replace(/^https?:\/\//, "").split(/[/?#:]/)[0].trim().toLowerCase()
}

function hasKeyAssetTag(tags?: readonly string[]): boolean {
  if (!tags?.length) return false
  return tags.some((raw) => {
    const t = raw.trim().toLowerCase()
    return t === "重点资产" || t === "tier:core" || t === "core" || t === "critical-asset"
  })
}

function inferTagExposure(tags?: readonly string[]): "external" | "internal" | "unknown" {
  if (!tags?.length) return "unknown"
  for (const raw of tags) {
    const t = raw.trim().toLowerCase()
    if (t.includes("外网") || t === "public" || t === "external" || t === "internet") return "external"
    if (t.includes("仅内网") || t.includes("内网") || t === "internal" || t === "intranet") return "internal"
  }
  return "unknown"
}

function extractSysTag(tags?: readonly string[]): string {
  if (!tags?.length) return ""
  const hit = tags.find((t) => t.trim().toLowerCase().startsWith("sys:"))
  return hit ? hit.trim().slice(4) : ""
}

export function createEmptySecurityAssetContext(): SecurityAssetContext {
  return {
    domains: new Map(),
    hostsByIp: new Map(),
    hostsById: new Map(),
    systems: [],
    totals: { machines: 0, websites: 0, systems: 0, repositories: 0 },
  }
}

export function buildSecurityAssetContext(snapshot?: RawSecurityInventorySnapshot): SecurityAssetContext {
  if (!snapshot) return createEmptySecurityAssetContext()
  const machines = snapshot.machines ?? []
  const systems = snapshot.systems ?? []

  const domains = new Map<string, SecurityDomainContextRef>()
  const hostsByIp = new Map<string, SecurityHostContextRef>()
  const hostsById = new Map<string, SecurityHostContextRef>()
  const systemRefs: SecuritySystemContextRef[] = []
  const systemNameByKey = new Map<string, string>()

  for (const sys of systems) {
    const sysDomains: string[] = []
    let sysIsKey = false
    const registerKey = (raw: string | undefined) => {
      const k = (raw ?? "").trim().toLowerCase()
      if (k && !systemNameByKey.has(k)) systemNameByKey.set(k, sys.name)
    }
    registerKey(sys.name)
    registerKey(sys.asset_id)
    if (sys.asset_id.toLowerCase().startsWith("sys-")) {
      registerKey(sys.asset_id.slice(4))
    }
    for (const dep of sys.deployments ?? []) {
      registerKey(dep.application)
      registerKey(dep.namespace)
    }
    for (const site of sys.websites ?? []) {
      const dom = normalizeSecurityDomain(site.domain)
      if (!dom) continue
      sysDomains.push(dom)
      const isKey = hasKeyAssetTag(site.tags)
      if (isKey) sysIsKey = true
      if (!domains.has(dom)) {
        const scheme = site.scheme || "https"
        const path = site.path && site.path.startsWith("/") ? site.path : "/"
        domains.set(dom, {
          domain: dom,
          name: site.name || sys.name || dom,
          url: `${scheme}://${site.domain}${path === "/" ? "" : path}`,
          systemName: sys.name || site.name || dom,
          owner: sys.owner || "未分配",
          isKeyAsset: isKey,
          tagExposure: inferTagExposure(site.tags),
        })
      }
    }
    systemRefs.push({
      assetId: sys.asset_id,
      name: sys.name,
      owner: sys.owner || "未分配",
      domains: sysDomains,
      isKeyAsset: sysIsKey,
    })
  }

  for (const m of machines) {
    const rawSysTag = extractSysTag(m.tags)
    const resolvedSys = rawSysTag ? systemNameByKey.get(rawSysTag.toLowerCase()) || rawSysTag : ""
    const ref: SecurityHostContextRef = {
      assetId: m.asset_id,
      name: m.name,
      ip: (m.address ?? "").trim(),
      owner: m.owner || "未分配",
      sysTag: resolvedSys,
      isKeyAsset: hasKeyAssetTag(m.tags),
    }
    if (ref.ip) hostsByIp.set(ref.ip, ref)
    if (ref.assetId) hostsById.set(ref.assetId.trim().toLowerCase(), ref)
  }

  return {
    domains,
    hostsByIp,
    hostsById,
    systems: systemRefs,
    totals: {
      machines: machines.length,
      websites: domains.size,
      systems: systemRefs.length,
      repositories: snapshot.repositoryCount ?? 0,
    },
  }
}

export async function fetchSecurityAssetContext(signal?: AbortSignal): Promise<SecurityAssetContext> {
  const [machinesRes, systemsRes, reposRes] = await Promise.all([
    assetGet<{ machines?: MachineAssetRecord[] }>("machines", undefined, signal).catch(() => ({
      machines: [] as MachineAssetRecord[],
    })),
    assetGet<{ systems?: BusinessSystemRecord[] }>("systems", undefined, signal).catch(() => ({
      systems: [] as BusinessSystemRecord[],
    })),
    assetGet<{ records?: Array<{ id: string }> }>(
      "catalog",
      new URLSearchParams({ kind: "repository" }),
      signal,
    ).catch(() => ({ records: [] as Array<{ id: string }> })),
  ])
  return buildSecurityAssetContext({
    machines: Array.isArray(machinesRes.machines) ? machinesRes.machines : [],
    systems: Array.isArray(systemsRes.systems) ? systemsRes.systems : [],
    repositoryCount: Array.isArray(reposRes.records) ? reposRes.records.length : 0,
  })
}

export interface VulnerabilityCMDBWebsiteRef {
  name?: string
  scheme?: string
  domain: string
  path?: string
}

export interface VulnerabilityCMDBSystemRef {
  asset_id: string
  name: string
  owner?: string
  active?: boolean
  websites?: readonly VulnerabilityCMDBWebsiteRef[]
}

export interface VulnerabilityCMDBMachineRef {
  asset_id: string
  name: string
  address?: string
  tags?: readonly string[]
}

export interface VulnerabilityCMDBRepoRef {
  id: string
  name: string
  details?: Record<string, string>
}

export interface VulnerabilityCMDBCatalog {
  systems: readonly VulnerabilityCMDBSystemRef[]
  machines?: readonly VulnerabilityCMDBMachineRef[]
  repositories?: readonly VulnerabilityCMDBRepoRef[]
}

export async function fetchVulnerabilityCMDBCatalog(signal?: AbortSignal): Promise<VulnerabilityCMDBCatalog> {
  const [systemsRes, machinesRes, reposRes] = await Promise.all([
    assetGet<{ systems?: BusinessSystemRecord[] }>("systems", undefined, signal).catch(() => ({
      systems: [] as BusinessSystemRecord[],
    })),
    assetGet<{ machines?: MachineAssetRecord[] }>("machines", undefined, signal).catch(() => ({
      machines: [] as MachineAssetRecord[],
    })),
    assetGet<{ records?: VulnerabilityCMDBRepoRef[] }>(
      "catalog",
      new URLSearchParams({ kind: "repository" }),
      signal,
    ).catch(() => ({ records: [] as VulnerabilityCMDBRepoRef[] })),
  ])
  return {
    systems: Array.isArray(systemsRes.systems) ? systemsRes.systems : [],
    machines: Array.isArray(machinesRes.machines) ? machinesRes.machines : [],
    repositories: Array.isArray(reposRes.records) ? reposRes.records : [],
  }
}
