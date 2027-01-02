import type { MonitorOverviewData, MonitorRunDetailData } from "../monitor/monitor-engine.ts"
import { resolveCoreTargetInspectionSkillMap } from "../plugins/types.ts"

const websiteSkill = resolveCoreTargetInspectionSkillMap().apps

type WebDnsStatus = "ok" | "nxdomain" | "dangling_cname" | "drift" | "ip_only"

export type WebProbeInfo = {
  status: "pass" | "warning" | "critical" | "unknown"
  runId: string
  atMs: number
  uncertain: boolean
  code: number
  latencyMs: number
  certDays: number | null
  error: string
  internalUrl?: string
  internalSource?: string
  todayPv?: number
  todayUv?: number
  weekPv?: number
  monthPv?: number
  dnsStatus?: WebDnsStatus
  dnsInternal?: string
  dnsPublic?: string
  dnsCname?: string
  dnsNote?: string
}

export function normalizeProbeUrl(raw?: string): string {
  if (!raw) return ""
  try {
    const url = new URL(raw)
    url.hash = ""
    url.hostname = url.hostname.replace(/\.$/, "")
    return url.href
  } catch {
    return ""
  }
}

export function websiteReportIds(overview: MonitorOverviewData) {
  const ids = new Set<string>()
  for (const run of overview.recent_runs ?? []) {
    if (run.status !== "running" && run.skills?.includes(websiteSkill)) ids.add(run.id)
  }
  for (const r of overview.resources ?? []) {
    if (r.run_id && (r.asset_kind === "app" || r.strategy === websiteSkill)) ids.add(r.run_id)
  }
  return [...ids]
}

const asText = (v: unknown) => typeof v === "string" ? v.trim() : ""
const numberValue = (v: unknown) => typeof v === "number" && Number.isFinite(v) ? v : undefined
const records = (v: unknown): Record<string, unknown>[] => Array.isArray(v) ? v.filter((r) => r && typeof r === "object") : []
const targetKey = (cluster?: string, instance?: string) => JSON.stringify([cluster, instance])

function readProbe(ep: Record<string, unknown>, top: Record<string, unknown> | undefined, runId: string, atMs: number): WebProbeInfo {
  const status = asText(ep.status).toLowerCase()
  const dns = asText(ep.dns_status).toLowerCase()
  const traffic = (field: string) => numberValue(ep[field]) ?? numberValue(top?.[field])
  return {
    status: status === "failed" ? "critical" : status === "critical" || status === "warning" || status === "pass" ? status : "unknown",
    atMs,
    runId,
    uncertain: false,
    code: numberValue(ep.status_code) ?? 0,
    latencyMs: numberValue(ep.latency_ms) ?? 0,
    certDays: numberValue(ep.cert_days_left) ?? null,
    error: asText(ep.error),
    internalUrl: asText(ep.internal_url) || asText(ep.backend_url) || asText(ep.upstream_url) || asText(ep.resolved_ip),
    internalSource: asText(ep.internal_source) || asText(ep.backend_source),
    todayPv: traffic("today_pv"),
    todayUv: traffic("today_uv"),
    weekPv: traffic("week_pv"),
    monthPv: traffic("month_pv"),
    dnsStatus: dns === "ok" || dns === "nxdomain" || dns === "dangling_cname" || dns === "drift" || dns === "ip_only" ? dns : undefined,
    dnsInternal: asText(ep.dns_internal),
    dnsPublic: asText(ep.dns_public),
    dnsCname: asText(ep.dns_cname),
    dnsNote: asText(ep.dns_note),
  }
}

export function buildWebsiteHealth(
  details: MonitorRunDetailData[],
  overview?: MonitorOverviewData | null,
  incomplete = false,
) {
  const byUrl = new Map<string, Map<string, WebProbeInfo>>()
  const stale = new Set((overview?.resources ?? []).filter(r => r.stale && r.run_id && (r.asset_kind === "app" || r.strategy === websiteSkill))
    .map(r => JSON.stringify([r.run_id, r.cluster, r.instance])))
  const gaps = new Map<string, number>()
  const missingReports = incomplete || details.some(({ items }) => !items.length)
  const items = details.flatMap(({ run, items }) =>
    items.map(item => ({ item, run, atMs: numberValue(item.finished_at_ms) || numberValue(run.finished_at_ms) || 0 })))
  // Merge oldest first. A later missing reading must not erase a known failure.
  for (const { item, run, atMs } of items.sort((a, b) => a.atMs - b.atMs)) {
    const source = targetKey(item.cluster, item.instance)
    const artifact = item.artifact_json as Record<string, unknown> | null
    const endpoints = records(artifact?.endpoints)
    if (!endpoints.length && (item.strategy === websiteSkill || (run.skills?.length === 1 && run.skills[0] === websiteSkill))) {
      gaps.set(source, Math.max(gaps.get(source) ?? 0, atMs || Number.POSITIVE_INFINITY))
    }
    const top = new Map(records(artifact?.traffic_top).map(row => [asText(row.domain).toLowerCase(), row]))
    for (const ep of endpoints) {
      const url = normalizeProbeUrl(asText(ep.url))
      if (!url) continue
      const readings = byUrl.get(url) ?? new Map<string, WebProbeInfo>()
      const probe = readProbe(ep, top.get(new URL(url).hostname), run.id, atMs)
      const previous = readings.get(source)
      probe.uncertain = atMs <= 0 || atMs < (overview?.from_ms ?? 0) || atMs > (overview?.to_ms ?? Infinity) ||
        stale.has(JSON.stringify([run.id, item.cluster, item.instance])) || run.artifact_state === "missing" ||
        !!item.artifact_truncated || item.artifact_state === "missing" || ["offline", "skipped", "error"].includes(item.status) ||
        probe.status === "unknown"
      if (probe.uncertain && probe.status === "pass") probe.status = "unknown"
      if (probe.status === "unknown" && (previous?.status === "critical" || previous?.status === "warning")) {
        readings.set(source, { ...previous, uncertain: true })
      } else {
        readings.set(source, probe)
      }
      byUrl.set(url, readings)
    }
  }

  return (rawUrl: string, cluster?: string, instance?: string): WebProbeInfo | undefined => {
    const readings = byUrl.get(normalizeProbeUrl(rawUrl))
    if (!readings || (!cluster && !instance && readings.size !== 1)) return undefined
    const source = cluster || instance ? targetKey(cluster, instance) : readings.keys().next().value!
    const probe = readings.get(source)
    if (probe && (missingReports || (gaps.get(source) ?? -1) >= probe.atMs)) {
      return { ...probe, uncertain: true, status: probe.status === "pass" ? "unknown" : probe.status }
    }
    return probe
  }
}

export function probeRank(p?: WebProbeInfo) {
  return p?.status === "critical" ? 0 : p?.status === "warning" ? 1 : p?.status === "pass" ? 3 : 2
}

export function isCertIssue(p?: WebProbeInfo) {
  return !!p && ((p.certDays != null && p.certDays <= 14) || p.error.includes("certificate") || p.error.includes("SSL"))
}

export function isDnsIssue(p?: WebProbeInfo) {
  return p?.dnsStatus === "nxdomain" || p?.dnsStatus === "dangling_cname" || p?.dnsStatus === "drift"
}

export type HealthFilter = "all" | "ok" | "abnormal" | "traffic_abnormal" | "slow" | "cert" | "dns_issue" | "unprobed" | "closed"

export function matchesHealth(p: WebProbeInfo | undefined, filter: HealthFilter) {
  switch (filter) {
    case "ok": return p?.status === "pass"
    case "abnormal": return p?.status === "critical" || p?.status === "warning"
    case "traffic_abnormal": return (p?.status === "critical" || p?.status === "warning") && (p.todayPv ?? 0) > 0
    case "slow": return !!p && p.latencyMs >= 1000
    case "cert": return isCertIssue(p)
    case "dns_issue": return isDnsIssue(p)
    case "unprobed": return !p || p.status === "unknown"
    default: return true
  }
}

export function selectWebsites<T extends { probe?: WebProbeInfo }>(sites: T[], filter: HealthFilter) {
  if (filter === "ok" && sites.some(({ probe }) => !matchesHealth(probe, "ok"))) return []
  return sites.filter(({ probe }) => matchesHealth(probe, filter))
    .sort((a, b) => probeRank(a.probe) - probeRank(b.probe))
}
