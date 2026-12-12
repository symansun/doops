export interface ImpactSystemSource {
  id?: string
  asset_id?: string
  name: string
  cluster?: string
  instance?: string
  active?: boolean
  machine_ids?: string[]
  websites?: { name?: string; url?: string }[]
}

export interface ImpactCatalogSource {
  id?: string
  kind?: string
  name: string
  cluster?: string
  instance?: string
  host?: string
  address?: string
  endpoint?: string
  machine_id?: string
}

export interface ImpactRadiusResult {
  systems: { id: string; name: string; websiteCount: number }[]
  websites: { name: string; url: string }[]
  databases: { id: string; name: string; address?: string }[]
  totalCount: number
}

function norm(s?: string): string {
  return (s || "").trim().toLowerCase()
}

export function resolveAssetImpactRadius(params: {
  cluster?: string
  instance?: string
  assetId?: string
  hostIp?: string
  hostname?: string
  systems?: ImpactSystemSource[]
  catalog?: ImpactCatalogSource[]
}): ImpactRadiusResult {
  const targetCluster = norm(params.cluster)
  const targetInstance = norm(params.instance)
  const assetId = norm(params.assetId)
  const hostIp = norm(params.hostIp)
  const hostname = norm(params.hostname)

  const matchTarget = (c?: string, i?: string): boolean => {
    const nc = norm(c)
    const ni = norm(i)
    if (!targetCluster) return false
    if (nc !== targetCluster) return false
    if (targetInstance && ni && ni !== targetInstance) return false
    return true
  }

  const systems: ImpactRadiusResult["systems"] = []
  const websites: ImpactRadiusResult["websites"] = []
  const seenSystems = new Set<string>()
  const seenWebsites = new Set<string>()

  for (const sys of params.systems || []) {
    if (sys.active === false) continue
    const byMachine =
      assetId !== "" &&
      Array.isArray(sys.machine_ids) &&
      sys.machine_ids.some((id) => norm(id) === assetId)
    const byTarget = matchTarget(sys.cluster, sys.instance)
    if (!byMachine && !byTarget) continue

    const sysKey = sys.id || sys.asset_id || sys.name
    if (!seenSystems.has(sysKey)) {
      seenSystems.add(sysKey)
      const siteList = Array.isArray(sys.websites) ? sys.websites : []
      systems.push({ id: sysKey, name: sys.name, websiteCount: siteList.length })
      for (const w of siteList) {
        const url = (w.url || "").trim()
        const wKey = url || w.name || ""
        if (wKey && !seenWebsites.has(wKey)) {
          seenWebsites.add(wKey)
          websites.push({ name: (w.name || url).trim(), url })
        }
      }
    }
  }

  const databases: ImpactRadiusResult["databases"] = []
  const seenDbs = new Set<string>()

  for (const item of params.catalog || []) {
    const kind = norm(item.kind)
    if (kind && kind !== "database" && kind !== "db" && kind !== "website") continue
    const addr = norm(item.host || item.address || item.endpoint)
    const byHost = (hostIp && addr.includes(hostIp)) || (hostname && addr.includes(hostname))
    const byMachine = assetId !== "" && norm(item.machine_id) === assetId
    const byTarget = matchTarget(item.cluster, item.instance)
    if (!byHost && !byMachine && !byTarget) continue

    if (kind === "website") {
      const url = (item.endpoint || item.address || item.host || "").trim()
      const wKey = url || item.name
      if (wKey && !seenWebsites.has(wKey)) {
        seenWebsites.add(wKey)
        websites.push({ name: item.name, url })
      }
      continue
    }

    const dbKey = item.id || item.name
    if (!seenDbs.has(dbKey)) {
      seenDbs.add(dbKey)
      databases.push({
        id: dbKey,
        name: item.name,
        address: (item.host || item.address || item.endpoint || "").trim() || undefined,
      })
    }
  }

  return {
    systems,
    websites,
    databases,
    totalCount: systems.length + websites.length + databases.length,
  }
}
