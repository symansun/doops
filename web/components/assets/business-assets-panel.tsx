"use client"

import { useEffect, useId, useMemo, useRef, useState, type FormEvent } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { assetGet, assetPost, isClosedWebsiteEnv, isPublicWebsiteEnv } from "@/lib/assets/assets"
import { buildBusinessWebsitePrompt, formatBusinessWebsiteUrl } from "@/lib/assets/asset-agent-link"
import { formatDateTime } from "@/lib/core/format"
import { isCertIssue, isDnsIssue, matchesHealth, normalizeProbeUrl, probeRank, selectWebsites, type HealthFilter, type WebProbeInfo } from "@/lib/assets/website-health"
import { useWebsiteHealth } from "@/lib/assets/use-website-health"
import type { SystemFocus } from "./asset-inventory-panel"
import { DeploymentEvidence } from "./deployment-evidence"
import { useMonitorOverview } from "@/lib/hooks/use-monitor-overview"
import {
  Badge,
  Button,
  Card,
  CardContent,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  EmptyState,
  FilterBar,
  Inline,
  Input,
  Modal,
  PageHeader,
  SegmentedControl,
  Select,
  Skeleton,
  StatusBanner,
  type ColumnDef,
  type DataTableRowAction,
} from "../ui"

export type BusinessDeployment = {
  cluster: string
  instance: string
  namespace: string
  application: string
  database: string
  verified_at: string
}

export type BusinessWebsite = {
  name: string
  environment?: string
  scheme: "https" | "http" | string
  domain: string
  path: string
  cluster?: string
  instance?: string
  tags?: string[]
}

export type BusinessSystem = {
  asset_id: string
  name: string
  owner: string
  active: boolean
  revision: number
  deployments: BusinessDeployment[]
  websites?: BusinessWebsite[]
}

type DatabaseOption = {
  id: string
  name: string
  details?: { database?: string }
}

type Props = {
  session: Session
  targets: Target[]
  onOpenDeployment?: (system: BusinessSystem, deployment: BusinessDeployment, target: Target, tab: "ask" | "terminal" | "k8s") => void
  focusSystem?: SystemFocus
  directory: Target[]
  onOpenInspection?: (runId: string) => void
  onOpenWorkspace?: () => void
  onOpenWebsite?: (system: BusinessSystem, website: BusinessWebsite, target: Target, mode: "website" | "ask") => void
}

const sourceKey = (cluster: string, instance: string) => JSON.stringify([cluster, instance])
const edgeKey = (d: Omit<BusinessDeployment, "verified_at">) => JSON.stringify([d.cluster, d.instance, d.namespace, d.application, d.database])
const normalizeSitePath = (raw: string) => {
  const trimmed = raw.trim() || "/"
  return trimmed.startsWith("/") ? trimmed : `/${trimmed}`
}
const siteKey = (w: BusinessWebsite) =>
  JSON.stringify([
    (w.scheme === "http" ? "http" : "https"),
    w.domain.trim().toLowerCase().replace(/\.$/, ""),
    normalizeSitePath(w.path || "/"),
    w.cluster ?? "",
    w.instance ?? "",
  ])

export function BusinessAssetsPanel(props: Props) {
  const { session, targets } = props
  const admin = sessionIsAdmin(session)
  const scope = admin ? [] : targets.map((t) => sourceKey(t.cluster, t.instance)).sort()
  const identity = JSON.stringify([session.gateway, session.username, session.tokenId, session.issuedAt, admin, scope])
  return <Ledger key={identity} {...props} />
}

function ProbeBadge({ probe }: { probe?: WebProbeInfo }) {
  if (!probe) return <Badge variant="outline">待探活</Badge>
  const { status, code } = probe
  const text = status === "critical" ? "异常" : status === "warning" ? "预警" : status === "pass" ? "通过" : "待核实"
  return (
    <Badge variant={status === "critical" ? "danger" : status === "pass" ? "success" : "warning"}>
      {text}{code > 0 ? ` · HTTP ${code}` : ""}{probe.uncertain && status !== "unknown" ? " · 待复核" : ""}
    </Badge>
  )
}

function normalizeInternalSourceLabel(raw?: string): string {
  const s = (raw || "").trim()
  if (!s) return ""
  switch (s.toLowerCase()) {
    case "reverse_proxy":
    case "proxy":
    case "upstream":
    case "backend":
      return "反代回源"
    case "dns":
    case "internal_dns":
      return "内网 DNS"
    case "direct_ip":
    case "direct":
      return "直连内网"
    default:
      return s
  }
}

function resolveInternalEndpoint(
  probe?: WebProbeInfo,
  siteUrl?: string,
): { address: string; source: string; isProxyOrigin: boolean } {
  const address = (probe?.internalUrl || probe?.dnsInternal || "").trim()
  if (!address) return { address: "", source: "", isProxyOrigin: false }
  const explicit = normalizeInternalSourceLabel(probe?.internalSource)
  if (explicit) {
    const isProxyOrigin = explicit.includes("反代") || explicit.includes("回源")
    return { address, source: explicit, isProxyOrigin }
  }
  const hasScheme = /^https?:\/\//i.test(address)
  const normSite = normalizeProbeUrl(siteUrl)
  const normAddr = normalizeProbeUrl(address)
  if (hasScheme && normSite && normAddr !== normSite) {
    return { address, source: "反代回源", isProxyOrigin: true }
  }
  if (hasScheme && normSite && normAddr === normSite) {
    return { address, source: "直连内网", isProxyOrigin: false }
  }
  return { address, source: "内网 DNS", isProxyOrigin: false }
}

function formatOwnerLabel(owner?: string): string {
  const v = (owner || "").trim()
  if (!v) return "归属待确认"
  if (/^usr_[a-f0-9]{12,}$/i.test(v)) return "历史负责人待确认"
  return v
}

function formatCompactPv(pv?: number | null): string {
  if (pv == null || !Number.isFinite(pv)) return "—"
  if (pv >= 100000000) return `${(pv / 100000000).toFixed(2)}亿`
  if (pv >= 10000) return `${(pv / 10000).toFixed(1)}万`
  return pv.toLocaleString("zh-CN")
}

function isSystemInactive(system: BusinessSystem): boolean {
  const sites = system.websites ?? []
  return system.active === false || (sites.length > 0 && sites.every(w => isClosedWebsiteEnv(w.environment)))
}

function collectSystemTags(system: BusinessSystem): string[] {
  const seen = new Set<string>()
  for (const w of system.websites ?? []) {
    for (const raw of w.tags ?? []) {
      const t = raw.trim()
      if (t) seen.add(t)
    }
  }
  return [...seen].sort((a, b) => a.localeCompare(b, "zh-CN"))
}

function parseWebsiteTagsInput(raw: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of raw.split(/[,，\s]+/)) {
    const t = part.trim()
    if (t && !seen.has(t.toLowerCase())) {
      seen.add(t.toLowerCase())
      out.push(t)
    }
  }
  return out
}

function renderDnsSummary(p?: WebProbeInfo): {
  label: string
  sub: string
  variant: "success" | "warning" | "danger" | "outline"
} {
  if (!p?.dnsStatus) {
    return { label: "待核对", sub: "", variant: "outline" }
  }
  if (p.dnsStatus === "ip_only") {
    return { label: "仅 IP", sub: "无域名记录", variant: "outline" }
  }
  if (p.dnsStatus === "dangling_cname") {
    return {
      label: "悬空 CNAME",
      sub: p.dnsCname ? `${p.dnsCname} → NXDOMAIN` : "公网 NXDOMAIN",
      variant: "danger",
    }
  }
  if (p.dnsStatus === "nxdomain") {
    return { label: "NXDOMAIN", sub: p.dnsNote || "域名解析失败", variant: "danger" }
  }
  if (p.dnsStatus === "drift") {
    return {
      label: "解析漂移",
      sub: p.dnsNote || p.dnsCname || p.dnsPublic || "",
      variant: "warning",
    }
  }
  const sub = p.dnsCname
    ? p.dnsCname
    : p.dnsPublic && p.dnsInternal && p.dnsPublic !== p.dnsInternal
      ? `内 ${p.dnsInternal} / 外 ${p.dnsPublic}`
      : p.dnsPublic || p.dnsInternal || ""
  return {
    label: p.dnsCname ? "CNAME 正常" : "DNS 正常",
    sub,
    variant: "success",
  }
}

const lifecycleOptions = [
  { value: "all", label: "全部" },
  { value: "active", label: "在用" },
  { value: "inactive", label: "已停用" },
] as const

type LedgerFilters = {
  query: string
  lifecycleFilter: "all" | "active" | "inactive"
  healthFilter: HealthFilter
  exposureFilter: "all" | "public" | "internal"
  tagFilter: string
  trafficFilter: "all" | "high" | "active" | "zero"
  ownerFilter: string
  sortBy: "status" | "pv_desc" | "latency_desc" | "cert_asc" | "name"
}

// A return from another workspace should restore this login's list, never another user's.
const savedFilters = new WeakMap<Session, LedgerFilters>()

function Ledger({ session, targets, directory, onOpenDeployment, onOpenWebsite, onOpenWorkspace, focusSystem, onOpenInspection }: Props) {
  const admin = sessionIsAdmin(session)
  const [systems, setSystems] = useState<BusinessSystem[] | null>(null)
  const [dbSuggestions, setDbSuggestions] = useState<string[]>([])
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [targetFilter, setTargetFilter] = useState(focusSystem?.target)
  const restored = focusSystem?.target ? undefined : savedFilters.get(session)
  const [query, setQuery] = useState<LedgerFilters["query"]>(restored?.query ?? "")
  const [lifecycleFilter, setLifecycleFilter] = useState<LedgerFilters["lifecycleFilter"]>(restored?.lifecycleFilter ?? "all")
  const [healthFilter, setHealthFilter] = useState<LedgerFilters["healthFilter"]>(restored?.healthFilter ?? "all")
  const [exposureFilter, setExposureFilter] = useState<LedgerFilters["exposureFilter"]>(restored?.exposureFilter ?? "all")
  const [tagFilter, setTagFilter] = useState<LedgerFilters["tagFilter"]>(restored?.tagFilter ?? "all")
  const [trafficFilter, setTrafficFilter] = useState<LedgerFilters["trafficFilter"]>(restored?.trafficFilter ?? "all")
  const [ownerFilter, setOwnerFilter] = useState<LedgerFilters["ownerFilter"]>(restored?.ownerFilter ?? "all")
  const [sortBy, setSortBy] = useState<LedgerFilters["sortBy"]>(restored?.sortBy ?? "status")
  useEffect(() => {
    if (!focusSystem?.target) {
      savedFilters.set(session, { query, lifecycleFilter, healthFilter, exposureFilter, tagFilter, trafficFilter, ownerFilter, sortBy })
    }
  }, [session, focusSystem, query, lifecycleFilter, healthFilter, exposureFilter, tagFilter, trafficFilter, ownerFilter, sortBy])
  const [version, setVersion] = useState(0)
  const [editor, setEditor] = useState<{ system?: BusinessSystem } | null>(null)
  const [detailSystem, setDetailSystem] = useState<BusinessSystem | null>(null)
  const [confirmDelete, setConfirmDelete] = useState<BusinessSystem | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [togglingId, setTogglingId] = useState<string | null>(null)
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [batchBusy, setBatchBusy] = useState(false)
  const { data: overview, refresh: refreshOverview, loading, error: overviewError } = useMonitorOverview(session, { range: "24h" })
  const { probeFor, loading: readingReports, error: reportError } = useWebsiteHealth(session, overview, overviewError)
  const reading = loading || readingReports
  const onlineBySource = new Map(
    targets.filter((t) => t.status !== "offline").map((t) => [sourceKey(t.cluster, t.instance), t]),
  )

  const [dismissedFocus, setDismissedFocus] = useState<SystemFocus>()
  const focusedId = focusSystem !== dismissedFocus ? focusSystem?.systemId : undefined
  useEffect(() => {
    if (systems && focusedId) setDetailSystem(systems.find(s => s.asset_id === focusedId) ?? null)
  }, [systems, focusedId, focusSystem])
  const focusUrl = detailSystem && detailSystem.asset_id === focusedId ? normalizeProbeUrl(focusSystem?.siteUrl) : ""
  const source = focusSystem?.siteTarget
  const matchesFocus = (w: BusinessWebsite) => Boolean(focusUrl && normalizeProbeUrl(formatBusinessWebsiteUrl(w)) === focusUrl &&
    (!source || (source.cluster === w.cluster && source.instance === w.instance)))
  const focusedSites = detailSystem?.websites?.filter(matchesFocus) ?? []
  const focusedSite = focusedSites.length === 1 ? focusedSites[0] : undefined
  const detailSites = detailSystem?.websites ?? []
  const siteProbe = (w: BusinessWebsite) => probeFor(formatBusinessWebsiteUrl(w), w.cluster, w.instance)

  function refresh() {
    setDismissedFocus(focusSystem)
    setError("")
    setSystems(null)
    setConfirmDelete(null)
    setDetailSystem(null)
    refreshOverview()
    setVersion((v) => v + 1)
  }

  useEffect(() => {
    let current = true
    assetGet<{ systems: BusinessSystem[] }>("systems")
      .then((result) => {
        if (!Array.isArray(result.systems)) throw new Error("Gateway 返回的系统列表无效")
        if (current) setSystems(result.systems)
      })
      .catch((cause) => {
        if (current) setError(cause instanceof Error ? cause.message : String(cause))
      })

    if (admin) {
      assetGet<{ records?: DatabaseOption[] }>("catalog", new URLSearchParams({ kind: "database" }))
        .then((res) => {
          if (!current || !Array.isArray(res.records)) return
          const names = Array.from(
            new Set(
              res.records
                .flatMap((r) => [r.details?.database?.trim() || "", r.name.trim()])
                .filter(Boolean),
            ),
          )
          setDbSuggestions(names)
        })
        .catch(() => {
          // Optional database autocomplete list; manual entry remains available.
        })
    }

    return () => {
      current = false
    }
  }, [admin, version])

  async function handleToggleActive(system: BusinessSystem) {
    if (!admin || togglingId) return
    const nextActive = !system.active
    setTogglingId(system.asset_id)
    setError("")
    setNotice("")
    try {
      await assetPost("systems", {
        action: "update",
        system: {
          asset_id: system.asset_id,
          name: system.name,
          owner: system.owner,
          active: nextActive,
          deployments: system.deployments.map(({ verified_at: _verifiedAt, ...rest }) => rest),
          websites: system.websites ?? [],
        },
        expected_revision: system.revision,
      })
      setNotice(`已将「${system.name}」设为${nextActive ? "在用" : "已停用"}。`)
      refresh()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setTogglingId(null)
    }
  }

  async function handleBatchSetActive(ids: string[], nextActive: boolean) {
    if (!admin || !ids.length || batchBusy) return
    setBatchBusy(true)
    setError("")
    setNotice("")
    try {
      let updated = 0
      let unchanged = 0
      for (let i = 0; i < ids.length; i += 100) {
        const res = await assetPost<{ updated: number; unchanged: number }>("systems", {
          action: "batch_set_active",
          asset_ids: ids.slice(i, i + 100),
          active: nextActive,
        })
        updated += res.updated ?? 0
        unchanged += res.unchanged ?? 0
      }
      setSelectedIds((cur) => cur.filter((id) => !ids.includes(id)))
      setNotice(`已批量将 ${updated} 个业务系统设为${nextActive ? "在用" : "已停用"}${unchanged > 0 ? `（${unchanged} 个无变化）` : ""}。`)
      refresh()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBatchBusy(false)
    }
  }

  async function handleDelete(system: BusinessSystem) {
    if (!admin || deleting) return
    setDeleting(true)
    setError("")
    try {
      await assetPost("systems", {
        action: "delete",
        asset_id: system.asset_id,
        expected_revision: system.revision,
      })
      setConfirmDelete(null)
      setNotice(`已删除业务系统 ${system.name} (${system.asset_id})`)
      refresh()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setDeleting(false)
    }
  }

  const owners = useMemo(() => {
    const counts = new Map<string, number>()
    for (const s of systems ?? []) {
      const label = formatOwnerLabel(s.owner)
      counts.set(label, (counts.get(label) ?? 0) + 1)
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], "zh-CN"))
  }, [systems])

  const { availableTags, untaggedCount } = useMemo(() => {
    const counts = new Map<string, number>()
    let untagged = 0
    for (const s of systems ?? []) {
      const tags = collectSystemTags(s)
      if (!tags.length) {
        untagged++
        continue
      }
      for (const tag of tags) {
        counts.set(tag, (counts.get(tag) ?? 0) + 1)
      }
    }
    return {
      availableTags: [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], "zh-CN")),
      untaggedCount: untagged,
    }
  }, [systems])

  const summary = useMemo(() => {
    const all = systems ?? []
    let totalSites = 0
    let activeSites = 0
    let closedSites = 0
    let publicSites = 0
    let internalSites = 0
    let okSites = 0
    let abnormalSites = 0
    let trafficAbnormalSites = 0
    let slowSites = 0
    let unprobedSites = 0
    let certWarnSites = 0
    let dnsIssueSites = 0
    const traffic = new Map<string, WebProbeInfo>()
    for (const s of all) {
      const ws = s.websites ?? []
      const sysInactive = isSystemInactive(s)
      for (const w of ws) {
        totalSites++
        const closed = sysInactive || isClosedWebsiteEnv(w.environment)
        if (closed) closedSites++
        else activeSites++
        if (isPublicWebsiteEnv(w.environment)) publicSites++
        else internalSites++
        if (closed) continue
        const p = probeFor(formatBusinessWebsiteUrl(w), w.cluster, w.instance)
        if (matchesHealth(p, "unprobed")) unprobedSites++
        if (!p) continue
        if (isDnsIssue(p)) dnsIssueSites++
        if (p.status === "pass") okSites++
        if (matchesHealth(p, "abnormal")) abnormalSites++
        if (matchesHealth(p, "traffic_abnormal")) trafficAbnormalSites++
        if (p.latencyMs >= 1000) slowSites++
        if (isCertIssue(p)) certWarnSites++
        if (p.todayPv != null) {
          const domain = new URL(formatBusinessWebsiteUrl(w)).hostname.replace(/\.$/, "")
          if ((traffic.get(domain)?.atMs ?? -1) < p.atMs) traffic.set(domain, p)
        }
      }
    }
    const trafficByDomain = [...traffic.values()]
    return {
      totalSystems: all.length,
      totalSites,
      activeSites,
      closedSites,
      publicSites,
      internalSites,
      okSites,
      abnormalSites,
      trafficAbnormalSites,
      slowSites,
      unprobedSites,
      certWarnSites,
      dnsIssueSites,
      activeTrafficSites: trafficByDomain.filter(p => p.todayPv! > 0).length,
      dayVisits: trafficByDomain.length ? trafficByDomain.reduce((sum, p) => sum + p.todayPv!, 0) : null,
      monthVisits: trafficByDomain.length && trafficByDomain.every(p => p.monthPv != null)
        ? trafficByDomain.reduce((sum, p) => sum + p.monthPv!, 0) : null,
    }
  }, [systems, probeFor])

  const hasActiveFilter =
    !!targetFilter || Boolean(query.trim()) ||
    lifecycleFilter !== "all" ||
    healthFilter !== "all" ||
    exposureFilter !== "all" ||
    tagFilter !== "all" ||
    trafficFilter !== "all" ||
    ownerFilter !== "all"

  function resetFilters() {
    setTargetFilter(undefined)
    setQuery("")
    setLifecycleFilter("all")
    setHealthFilter("all")
    setExposureFilter("all")
    setTagFilter("all")
    setTrafficFilter("all")
    setOwnerFilter("all")
    setSortBy("status")
  }

  const term = query.trim().toLowerCase()
  const { filtered, selectedSites } = useMemo(() => {
    const selectedSites = new Map<BusinessSystem, { site: BusinessWebsite; probe?: WebProbeInfo }>()
    const list = (systems ?? []).filter((s) => {
      if (targetFilter && !s.deployments.some(d => d.cluster === targetFilter.cluster && d.instance === targetFilter.instance)) return false
      const ownerLabel = formatOwnerLabel(s.owner)
      if (ownerFilter !== "all" && ownerLabel !== ownerFilter) return false
      const closed = isSystemInactive(s)
      if (lifecycleFilter === "active" && closed) return false
      if (lifecycleFilter === "inactive" && !closed) return false
      if (healthFilter === "closed" ? !closed : healthFilter !== "all" && closed) return false

      const systemTags = collectSystemTags(s)
      if (tagFilter === "__untagged__" && systemTags.length > 0) return false
      if (tagFilter !== "all" && tagFilter !== "__untagged__" && !systemTags.includes(tagFilter)) return false

      const sites = (s.websites ?? []).map(site => ({
        site, probe: probeFor(formatBusinessWebsiteUrl(site), site.cluster, site.instance),
      }))
      const inScope = sites.filter(({ site }) => closed || !isClosedWebsiteEnv(site.environment))
      const matches = selectWebsites(inScope, healthFilter).filter(({ site, probe }) => {
        if (exposureFilter !== "all" && isPublicWebsiteEnv(site.environment) !== (exposureFilter === "public")) return false
        if (trafficFilter === "high") return (probe?.todayPv ?? 0) >= 1000
        if (trafficFilter === "active") return (probe?.todayPv ?? 0) > 0
        if (trafficFilter === "zero") return probe?.todayPv === 0
        return true
      })
      if (matches.length) selectedSites.set(s, matches[0])
      else if (!["all", "closed"].includes(healthFilter) || exposureFilter !== "all" || trafficFilter !== "all") return false
      if (!term) return true
      return [
        s.asset_id, s.name, ownerLabel, closed ? "已停用" : "在用", ...systemTags,
        ...sites.flatMap(({ site: w, probe }) => [
          w.name, w.environment, w.domain, w.path, w.cluster, w.instance, probe?.internalUrl,
          probe?.internalSource, probe?.dnsInternal, probe?.dnsPublic, probe?.dnsCname, probe?.dnsNote,
        ]),
        ...s.deployments.flatMap((d) => [d.cluster, d.instance, d.namespace, d.application, d.database]),
      ].some((field) => field?.toLowerCase().includes(term))
    })

    list.sort((a, b) => {
      const pa = selectedSites.get(a)?.probe
      const pb = selectedSites.get(b)?.probe
      const byName = a.name.localeCompare(b.name, "zh-CN")
      if (sortBy === "pv_desc") return (pb?.todayPv ?? -1) - (pa?.todayPv ?? -1) || byName
      if (sortBy === "latency_desc") return (pb?.latencyMs ?? -1) - (pa?.latencyMs ?? -1) || byName
      if (sortBy === "cert_asc") return (pa?.certDays ?? Infinity) - (pb?.certDays ?? Infinity) || byName
      if (sortBy === "name") return byName
      return Number(isSystemInactive(a)) - Number(isSystemInactive(b)) || probeRank(pa) - probeRank(pb) ||
        (pb?.todayPv ?? -1) - (pa?.todayPv ?? -1) || byName
    })
    return { filtered: list, selectedSites }
  }, [systems, targetFilter, ownerFilter, lifecycleFilter, healthFilter, exposureFilter, tagFilter, trafficFilter, sortBy, term, probeFor])

  return (
    <section aria-label="业务系统与网站资产" className="min-w-0 space-y-4">
      <PageHeader
        title="业务系统与网站"
        badge={systems ? <Badge variant="outline" className="font-mono">{systems.length}</Badge> : undefined}
        description="统一查看网站可用性、响应耗时、证书有效期与暴露面；点击详情查看完整配置、部署依赖与运维操作。"
        actions={
          <>
            {onOpenWorkspace && <Button size="sm" onClick={onOpenWorkspace}>站点运维</Button>}
            <Button size="sm" onClick={refresh} disabled={!systems && !error}>
              刷新
            </Button>
            {admin && (
              <Button
                size="sm"
                variant="primary"
                disabled={!systems}
                onClick={() => {
                  setNotice("")
                  setConfirmDelete(null)
                  setEditor({})
                }}
              >
                登记系统
              </Button>
            )}
          </>
        }
      />

      {notice && (
        <p role="status" className="break-all text-sm text-success">
          {notice}
        </p>
      )}

      {error ? (
        <StatusBanner tone="error" className="flex flex-wrap items-center gap-2">
          <span>{error}</span>
          <Button size="sm" onClick={refresh}>
            重新读取
          </Button>
        </StatusBanner>
      ) : !systems ? (
        <div role="status" className="space-y-2.5">
          <span className="sr-only">正在读取业务系统…</span>
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
        </div>
      ) : null}

      {systems && (
        <>
          {targetFilter && <Inline>
            <Badge variant="outline">部署目标 · {targetFilter.cluster}/{targetFilter.instance}</Badge>
            <Button size="sm" variant="ghost" onClick={() => setTargetFilter(undefined)}>查看全部目标</Button>
          </Inline>}
          {focusedId && !systems.some(s => s.asset_id === focusedId) && (
            <StatusBanner tone="warning">未找到对应业务系统，或当前账号无权查看。</StatusBanner>
          )}
          {reportError && <StatusBanner tone="warning">网站健康信息不完整。{reportError}</StatusBanner>}
          {reading && <p role="status" className="text-xs text-muted-foreground">正在读取各入口巡检结果…</p>}
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <Card>
              <CardContent className="p-3.5">
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>探活可用状态</span>
                  <Badge variant={summary.abnormalSites > 0 ? "danger" : !summary.unprobedSites && summary.okSites > 0 ? "success" : "outline"}>
                    {summary.abnormalSites > 0 ? `异常 ${summary.abnormalSites}` : summary.unprobedSites ? `待核实 ${summary.unprobedSites}` : summary.okSites > 0 ? "全部正常" : "无在用入口"}
                  </Badge>
                </div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.okSites} <span className="text-xs font-normal text-muted-foreground">/ {summary.activeSites} 在用站</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">
                  待核实 {summary.unprobedSites} · 已停用 {summary.closedSites} · 慢响应 {summary.slowSites}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>今日访问流量（按域名去重）</span>
                  <Badge variant="outline">活跃域名 {summary.activeTrafficSites}</Badge>
                </div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {formatCompactPv(summary.dayVisits)}
                  <span className="ml-1 text-xs font-normal text-muted-foreground">PV</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">
                  {summary.monthVisits != null
                    ? `本月累计 ${formatCompactPv(summary.monthVisits)} PV`
                    : `共登记 ${summary.totalSystems} 套业务系统`}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">访问暴露面</div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.publicSites} <span className="text-xs font-normal text-muted-foreground">外网</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">仅内网可见 {summary.internalSites} 站</div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>TLS 证书 / DNS 核对</span>
                  <Badge variant={summary.certWarnSites > 0 || summary.dnsIssueSites > 0 ? "warning" : "outline"}>
                    {summary.dnsIssueSites > 0
                      ? `DNS 异常 ${summary.dnsIssueSites}`
                      : summary.certWarnSites > 0
                        ? `证书预警 ${summary.certWarnSites}`
                        : "无已知预警"}
                  </Badge>
                </div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.dnsIssueSites} <span className="text-xs font-normal text-muted-foreground">DNS 异常 · 证书预警 {summary.certWarnSites}</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">自动核对内外网解析、悬空 CNAME 与证书有效期</div>
              </CardContent>
            </Card>
          </div>

          <FilterBar>
            <SegmentedControl
              ariaLabel="网站在用状态"
              value={lifecycleFilter}
              options={lifecycleOptions}
              onChange={(next) => setLifecycleFilter(next)}
            />
            <Input
              type="search"
              scale="sm"
              className="w-full sm:w-56"
              aria-label="搜索业务系统与网站"
              placeholder="搜索名称、域名、标签、DNS、部门"
              value={query}
              onChange={(ev) => setQuery(ev.target.value)}
            />
            <Select
              scale="sm"
              aria-label="按健康状态筛选"
              value={healthFilter}
              onChange={(ev) => setHealthFilter(ev.target.value as typeof healthFilter)}
            >
              <option value="all">全部状态 ({summary.totalSystems})</option>
              <option value="traffic_abnormal">有流量且异常 ({summary.trafficAbnormalSites} 入口)</option>
              <option value="abnormal">全部异常 ({summary.abnormalSites} 入口)</option>
              <option value="dns_issue">DNS 异常/漂移 ({summary.dnsIssueSites} 入口)</option>
              <option value="ok">全部在用入口通过</option>
              <option value="slow">慢响应 ≥1s ({summary.slowSites} 入口)</option>
              <option value="cert">证书异常/临期 ({summary.certWarnSites} 入口)</option>
              <option value="unprobed">待探活 / 待核实 ({summary.unprobedSites} 入口)</option>
              <option value="closed">已停用/已关闭</option>
            </Select>
            <Select
              scale="sm"
              aria-label="按暴露面筛选"
              value={exposureFilter}
              onChange={(ev) => setExposureFilter(ev.target.value as typeof exposureFilter)}
            >
              <option value="all">全部暴露面</option>
              <option value="public">外网可见 ({summary.publicSites} 入口)</option>
              <option value="internal">仅内网 ({summary.internalSites} 入口)</option>
            </Select>
            {availableTags.length > 0 && (
              <Select
                scale="sm"
                aria-label="按网站标签筛选"
                value={tagFilter}
                onChange={(ev) => setTagFilter(ev.target.value)}
              >
                <option value="all">全部标签 ({availableTags.length})</option>
                {availableTags.map(([tag, cnt]) => (
                  <option key={tag} value={tag}>
                    {tag} ({cnt})
                  </option>
                ))}
                {untaggedCount > 0 && <option value="__untagged__">未打标签 ({untaggedCount})</option>}
              </Select>
            )}
            <Select
              scale="sm"
              aria-label="按访问流量筛选"
              value={trafficFilter}
              onChange={(ev) => setTrafficFilter(ev.target.value as typeof trafficFilter)}
            >
              <option value="all">全部流量</option>
              <option value="high">高流量 ≥1,000 PV</option>
              <option value="active">有流量</option>
              <option value="zero">零流量</option>
            </Select>
            <Select
              scale="sm"
              aria-label="按部门或负责人筛选"
              value={ownerFilter}
              onChange={(ev) => setOwnerFilter(ev.target.value)}
            >
              <option value="all">全部部门与负责人 ({owners.length})</option>
              {owners.map(([dept, cnt]) => (
                <option key={dept} value={dept}>
                  {dept} ({cnt})
                </option>
              ))}
            </Select>
            <Select
              scale="sm"
              aria-label="排序方式"
              value={sortBy}
              onChange={(ev) => setSortBy(ev.target.value as typeof sortBy)}
            >
              <option value="status">排序：异常优先</option>
              <option value="pv_desc">排序：今日流量降序</option>
              <option value="latency_desc">排序：响应耗时降序</option>
              <option value="cert_asc">排序：证书剩余升序</option>
              <option value="name">排序：站点名称</option>
            </Select>
            {hasActiveFilter && (
              <Button size="sm" variant="ghost" onClick={resetFilters}>
                重置筛选 ({filtered.length})
              </Button>
            )}
          </FilterBar>

          {availableTags.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5" aria-label="网站标签快捷筛选">
              <span className="text-xs text-muted-foreground">标签：</span>
              <Button
                size="sm"
                variant={tagFilter === "all" ? "primary" : "ghost"}
                onClick={() => setTagFilter("all")}
              >
                全部 ({summary.totalSystems})
              </Button>
              {availableTags.map(([tag, cnt]) => (
                <Button
                  key={tag}
                  size="sm"
                  variant={tagFilter === tag ? "primary" : "outline"}
                  onClick={() => setTagFilter(tagFilter === tag ? "all" : tag)}
                >
                  {tag} ({cnt})
                </Button>
              ))}
              {untaggedCount > 0 && (
                <Button
                  size="sm"
                  variant={tagFilter === "__untagged__" ? "primary" : "ghost"}
                  onClick={() => setTagFilter(tagFilter === "__untagged__" ? "all" : "__untagged__")}
                >
                  未打标签 ({untaggedCount})
                </Button>
              )}
            </div>
          )}

          {filtered.length ? (
            <DataTable<BusinessSystem, unknown>
              density="compact"
              paginate
              initialPageSize={20}
              stickyHeader
              maxHeightClassName="max-h-[calc(100dvh-18rem)]"
              columnToggle
              data={filtered}
              getRowId={(s) => s.asset_id}
              selectedIds={admin ? selectedIds : undefined}
              onSelectedIdsChange={admin ? setSelectedIds : undefined}
              selectionUnit="个系统"
              toolbarMeta={
                <span>
                  匹配 <strong className="font-mono text-foreground">{filtered.length}</strong> / {(systems ?? []).length} 个系统
                </span>
              }
              exportCsv={{
                filename: "doops-business-systems.csv",
                columns: [
                  { header: "编号", value: (s) => s.asset_id },
                  { header: "名称", value: (s) => s.name },
                  { header: "在用状态", value: (s) => (isSystemInactive(s) ? "已停用" : "在用") },
                  { header: "当前显示入口", value: (s) => { const p = selectedSites.get(s)?.site; return p ? formatBusinessWebsiteUrl(p) : "" } },
                  {
                    header: "内网地址",
                    value: (s) => {
                      const p = selectedSites.get(s)?.site
                      if (!p) return ""
                      const url = formatBusinessWebsiteUrl(p)
                      return resolveInternalEndpoint(selectedSites.get(s)?.probe, url).address
                    },
                  },
                  {
                    header: "内网地址来源",
                    value: (s) => {
                      const p = selectedSites.get(s)?.site
                      if (!p) return ""
                      const url = formatBusinessWebsiteUrl(p)
                      return resolveInternalEndpoint(selectedSites.get(s)?.probe, url).source
                    },
                  },
                  {
                    header: "内网 DNS",
                    value: (s) => {
                      const p = selectedSites.get(s)?.site
                      if (!p) return ""
                      return selectedSites.get(s)?.probe?.dnsInternal || ""
                    },
                  },
                  { header: "部门 / 负责人", value: (s) => formatOwnerLabel(s.owner) },
                  { header: "暴露面", value: (s) => { const p = selectedSites.get(s)?.site; return p ? (isPublicWebsiteEnv(p.environment) ? "外网可见" : "仅内网") : "" } },
                  { header: "标签", value: (s) => collectSystemTags(s).join(" ") },
                ],
              }}
              batchBar={({ selectedIds: ids }) => (
                <>
                  <Button size="sm" variant="primary" className="h-7 px-2 text-xs" disabled={batchBusy} onClick={() => void handleBatchSetActive(ids, true)}>
                    批量启用
                  </Button>
                  <Button size="sm" className="h-7 px-2 text-xs" disabled={batchBusy} onClick={() => void handleBatchSetActive(ids, false)}>
                    批量停用
                  </Button>
                </>
              )}
              columns={
                [
                  {
                    id: "name",
                    accessorKey: "name",
                    header: ({ column }) => <DataTableColumnHeader column={column} title="站点与域名" />,
                    meta: {
                      headerClassName: "max-w-48",
                      cellClassName: "max-w-48",
                    },
                    cell: ({ row }) => {
                      const s = row.original
                      const websites = s.websites ?? []
                      const primary = selectedSites.get(s)?.site
                      const url = primary ? formatBusinessWebsiteUrl(primary) : ""
                      const systemTags = collectSystemTags(s)
                      return (
                        <div className="min-w-0">
                          <div className="flex flex-wrap items-center gap-1.5 font-medium text-foreground">
                            <DataTableEllipsis maxWidth="sm" title={s.name}>
                              {s.name}
                            </DataTableEllipsis>
                            {websites.length > 1 && <Badge variant="outline">+{websites.length - 1}</Badge>}
                          </div>
                          {url ? (
                            <a
                              href={url}
                              target="_blank"
                              rel="noreferrer"
                              title={url}
                              className="block max-w-44 truncate font-mono text-xs text-muted-foreground hover:text-primary hover:underline"
                            >
                              {url}
                            </a>
                          ) : (
                            <span className="text-xs text-muted-foreground">未登记网站入口</span>
                          )}
                          {systemTags.length > 0 && (
                            <div className="mt-1 flex flex-wrap items-center gap-1">
                              {systemTags.map((tag) => (
                                <Badge key={tag} variant="default">
                                  {tag}
                                </Badge>
                              ))}
                            </div>
                          )}
                        </div>
                      )
                    },
                  },
                  {
                    id: "internalUrl",
                    accessorFn: (s) => {
                      const primary = selectedSites.get(s)?.site
                      if (!primary) return ""
                      const probe = selectedSites.get(s)?.probe
                      return probe?.internalUrl || probe?.dnsInternal || ""
                    },
                    header: "内网地址",
                    enableSorting: false,
                    meta: {
                      headerClassName: "max-w-44",
                      cellClassName: "max-w-44",
                    },
                    cell: ({ row }) => {
                      const primary = selectedSites.get(row.original)?.site
                      const url = primary ? formatBusinessWebsiteUrl(primary) : ""
                      const probe = selectedSites.get(row.original)?.probe
                      const resolved = resolveInternalEndpoint(probe, url)
                      if (!resolved.address) {
                        return <span className="text-xs text-muted-foreground">—</span>
                      }
                      const tooltip = [
                        `内网地址：${resolved.address}`,
                        resolved.source ? `数据来源：${resolved.source}` : "",
                        probe?.dnsInternal && probe.dnsInternal !== resolved.address ? `内网 DNS：${probe.dnsInternal}` : "",
                      ]
                        .filter(Boolean)
                        .join("\n")
                      return (
                        <div className="min-w-0">
                          <DataTableEllipsis
                            maxWidth="sm"
                            mono
                            title={tooltip}
                            className="text-xs text-foreground"
                          >
                            {resolved.address}
                          </DataTableEllipsis>
                          <div className="mt-0.5 flex flex-wrap items-center gap-1">
                            {resolved.source && (
                              <Badge variant={resolved.isProxyOrigin ? "primary" : "outline"} title={tooltip}>
                                {resolved.source}
                              </Badge>
                            )}
                            {probe?.dnsInternal && probe.dnsInternal !== resolved.address && (
                              <DataTableEllipsis
                                maxWidth="xs"
                                mono
                                title={`内网 DNS：${probe.dnsInternal}`}
                                className="text-2xs text-muted-foreground"
                              >
                                DNS {probe.dnsInternal}
                              </DataTableEllipsis>
                            )}
                          </div>
                        </div>
                      )
                    },
                  },
                  {
                    id: "active",
                    accessorFn: (s) => (isSystemInactive(s) ? 0 : 1),
                    header: "在用状态",
                    meta: { cellClassName: "whitespace-nowrap" },
                    cell: ({ row }) => {
                      const closed = isSystemInactive(row.original)
                      return <Badge variant={closed ? "outline" : "success"}>{closed ? "已停用" : "在用"}</Badge>
                    },
                  },
                  {
                    id: "health",
                    header: "健康状态",
                    enableSorting: false,
                    meta: { cellClassName: "whitespace-nowrap" },
                    cell: ({ row }) => {
                      const s = row.original
                      const probe = selectedSites.get(s)?.probe
                      const closed = isSystemInactive(s)
                      if (closed) {
                        return (
                          <Badge
                            variant={probe?.code === 200 ? "warning" : "outline"}
                            title={probe?.code === 200 ? "台账已停用但仍返回 HTTP 200" : undefined}
                          >
                            {probe?.code === 200 ? "已停用(仍200)" : "已停用"}
                          </Badge>
                        )
                      }
                      if (!s.websites?.length) return <Badge variant="outline">无网站入口</Badge>
                      return <ProbeBadge probe={probe} />
                    },
                  },
                  {
                    id: "dns",
                    header: "DNS 解析",
                    enableSorting: false,
                    meta: { cellClassName: "max-w-32" },
                    cell: ({ row }) => {
                      const probe = selectedSites.get(row.original)?.probe
                      const dnsInfo = renderDnsSummary(probe)
                      const dnsTitle = probe
                        ? [
                            probe.dnsInternal ? `内网 DNS：${probe.dnsInternal}` : "",
                            probe.dnsPublic ? `公网 DNS：${probe.dnsPublic}` : "",
                            probe.dnsCname ? `CNAME：${probe.dnsCname}` : "",
                            probe.dnsNote ? `核对：${probe.dnsNote}` : "",
                          ]
                            .filter(Boolean)
                            .join("\n")
                        : "尚未执行 DNS 解析核对"
                      return (
                        <>
                          <Badge variant={dnsInfo.variant} title={dnsTitle}>
                            {dnsInfo.label}
                          </Badge>
                          {dnsInfo.sub && (
                            <DataTableEllipsis
                              maxWidth="xs"
                              mono
                              title={dnsTitle}
                              className="mt-0.5 text-xs text-muted-foreground"
                            >
                              {dnsInfo.sub}
                            </DataTableEllipsis>
                          )}
                        </>
                      )
                    },
                  },
                  {
                    id: "todayPv",
                    accessorFn: (s) => {
                      return selectedSites.get(s)?.probe?.todayPv ?? -1
                    },
                    header: ({ column }) => <DataTableColumnHeader column={column} title="今日流量" />,
                    meta: {
                      align: "right",
                      cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap",
                    },
                    cell: ({ row }) => {
                      const probe = selectedSites.get(row.original)?.probe
                      if (probe?.todayPv == null) return <span className="text-muted-foreground">—</span>
                      return (
                        <div>
                          <div className={probe.todayPv > 0 ? "font-medium text-foreground" : "text-muted-foreground"}>
                            {formatCompactPv(probe.todayPv)} PV
                          </div>
                          {probe.monthPv != null && (
                            <div className="text-2xs text-muted-foreground">月 {formatCompactPv(probe.monthPv)}</div>
                          )}
                        </div>
                      )
                    },
                  },
                  {
                    id: "latency",
                    accessorFn: (s) => {
                      return selectedSites.get(s)?.probe?.latencyMs ?? -1
                    },
                    header: ({ column }) => <DataTableColumnHeader column={column} title="响应 / 证书" />,
                    meta: {
                      align: "right",
                      cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap",
                    },
                    cell: ({ row }) => {
                      const probe = selectedSites.get(row.original)?.probe
                      return (
                        <>
                          <div className={probe && probe.latencyMs >= 1000 ? "text-warning" : "text-foreground"}>
                            {probe && probe.latencyMs > 0 ? `${probe.latencyMs.toFixed(0)} ms` : "—"}
                          </div>
                          {probe?.certDays != null && (
                            <div
                              className={
                                probe.certDays <= 7
                                  ? "text-destructive"
                                  : probe.certDays <= 14
                                    ? "text-warning"
                                    : "text-muted-foreground"
                              }
                            >
                              证书 {Math.floor(probe.certDays)} 天
                            </div>
                          )}
                        </>
                      )
                    },
                  },
                  {
                    id: "exposure",
                    header: "暴露面",
                    enableSorting: false,
                    meta: { cellClassName: "whitespace-nowrap" },
                    cell: ({ row }) => {
                      const primary = selectedSites.get(row.original)?.site
                      if (!primary) return <span className="text-xs text-muted-foreground">—</span>
                      const isPublic = isPublicWebsiteEnv(primary.environment)
                      return <Badge variant={isPublic ? "primary" : "outline"}>{isPublic ? "外网可见" : "仅内网"}</Badge>
                    },
                  },
                  {
                    id: "owner",
                    accessorFn: (s) => formatOwnerLabel(s.owner),
                    header: "部门 / 负责人",
                    meta: { cellClassName: "whitespace-nowrap text-xs text-muted-foreground" },
                    cell: ({ row }) => {
                      const ownerLabel = formatOwnerLabel(row.original.owner)
                      return (
                        <Badge variant="outline" className="max-w-24 truncate" title={ownerLabel}>
                          {ownerLabel}
                        </Badge>
                      )
                    },
                  },
                  {
                    id: "actions",
                    header: "操作",
                    enableSorting: false,
                    meta: {
                      align: "right",
                      sticky: "right",
                    },
                    cell: ({ row }) => {
                      const s = row.original
                      const primary = selectedSites.get(s)?.site
                      const onlineTarget =
                        primary?.cluster && primary.instance
                          ? onlineBySource.get(sourceKey(primary.cluster, primary.instance))
                          : undefined
                      const primaryActions: DataTableRowAction[] = [
                        {
                          key: "detail",
                          label: "详情",
                          variant: "ghost",
                          onClick: () => setDetailSystem(s),
                        },
                      ]
                      if (primary && onOpenWebsite) {
                        primaryActions.push({
                          key: "ask",
                          label: "AI 排查",
                          variant: "secondary",
                          disabled: !onlineTarget,
                          title: !onlineTarget ? "绑定的 Agent 未在线" : buildBusinessWebsitePrompt(s, primary),
                          onClick: () => {
                            if (onlineTarget) onOpenWebsite(s, primary, onlineTarget, "ask")
                          },
                        })
                      }
                      const overflowActions: DataTableRowAction[] = []
                      if (admin) {
                        overflowActions.push({
                          key: "toggle",
                          label: togglingId === s.asset_id ? "保存中…" : s.active ? "停用" : "启用",
                          disabled: Boolean(togglingId),
                          onClick: () => void handleToggleActive(s),
                        })
                        overflowActions.push({
                          key: "edit",
                          label: "编辑系统",
                          onClick: () => setEditor({ system: s }),
                        })
                      }
                      return <DataTableRowActions primary={primaryActions} items={overflowActions} />
                    },
                  },
                ] satisfies ColumnDef<BusinessSystem, unknown>[]
              }
            />
          ) : (
            <EmptyState
              role="status"
              title={hasActiveFilter ? "当前筛选条件下没有匹配的业务系统。" : admin ? "尚未登记业务系统。" : "当前账号没有可见的业务系统。"}
              action={hasActiveFilter ? <Button size="sm" onClick={resetFilters}>清空筛选</Button> : undefined}
            />
          )}
        </>
      )}

      {detailSystem && (
        <Modal
          open
          onClose={() => {
            setDismissedFocus(focusSystem)
            setDetailSystem(null)
            setConfirmDelete(null)
          }}
          size="xl"
          title={detailSystem.name}
          description={`${detailSystem.asset_id} · ${isSystemInactive(detailSystem) ? "已停用" : "在用"} · ${formatOwnerLabel(detailSystem.owner)}`}
        >
          <div className="space-y-4">
            {admin && (
              <div className="flex flex-wrap items-center justify-end gap-2">
                {confirmDelete?.asset_id === detailSystem.asset_id ? (
                  <Inline gap={2} className="text-xs">
                    <span className="text-destructive">确认删除「{detailSystem.name}」及其全部网站与部署？</span>
                    <Button size="sm" variant="danger" disabled={deleting} onClick={() => void handleDelete(detailSystem)}>
                      {deleting ? "正在删除…" : "确认删除"}
                    </Button>
                    <Button size="sm" disabled={deleting} onClick={() => setConfirmDelete(null)}>
                      取消
                    </Button>
                  </Inline>
                ) : (
                  <>
                    <Button
                      size="sm"
                      disabled={Boolean(togglingId)}
                      onClick={() => void handleToggleActive(detailSystem)}
                    >
                      {togglingId === detailSystem.asset_id ? "保存中…" : detailSystem.active ? "设为停用" : "恢复在用"}
                    </Button>
                    <Button
                      size="sm"
                      onClick={() => {
                        const targetSys = detailSystem
                        setDetailSystem(null)
                        setConfirmDelete(null)
                        setEditor({ system: targetSys })
                      }}
                    >
                      编辑系统
                    </Button>
                    <Button size="sm" variant="danger-outline" onClick={() => setConfirmDelete(detailSystem)}>
                      删除系统
                    </Button>
                  </>
                )}
              </div>
            )}

            <div className="space-y-2">
              <h3 className="text-sm font-semibold">关联网站入口（{(detailSystem.websites ?? []).length}）</h3>
              {focusSystem?.siteUrl && detailSystem.asset_id === focusedId && !focusedSite && (
                <StatusBanner tone="warning">{focusedSites.length > 1 ? "该入口绑定多个目标，请核对绑定 Agent。" : "此系统已找不到选定入口，请核对网站登记。"}</StatusBanner>
              )}
              {detailSites.length ? (
                <DataTable<BusinessWebsite, unknown>
                  bordered={false}
                  density="compact"
                  data={focusedSite ? [focusedSite, ...detailSites.filter(w => w !== focusedSite)] : detailSites}
                  rowClassName={w => w === focusedSite ? "bg-primary/10" : undefined}
                  getRowId={(w) => siteKey(w)}
                  columns={[{
                    id: "entry",
                    header: "网站、巡检结果与排查",
                    meta: { cellClassName: "whitespace-normal break-all text-xs" },
                    cell: ({ row }) => {
                      const w = row.original
                      const url = formatBusinessWebsiteUrl(w)
                      const closed = isSystemInactive(detailSystem) || isClosedWebsiteEnv(w.environment)
                      const p = closed ? undefined : siteProbe(w)
                      const resolved = resolveInternalEndpoint(p, url)
                      const agent = w.cluster && w.instance ? onlineBySource.get(sourceKey(w.cluster, w.instance)) : undefined
                      return <div className="space-y-2 py-1">
                        <div className="flex flex-wrap items-center gap-2">
                          {w === focusedSite && <Badge variant="primary">当前入口</Badge>}
                          <strong>{w.name}</strong>
                          <Badge variant="outline">{w.environment?.trim() || "仅内网"}</Badge>
                          {w.tags?.map(tag => <Badge key={tag}>{tag}</Badge>)}
                          {closed ? <Badge variant="outline">已停用</Badge> : <ProbeBadge probe={p} />}
                        </div>
                        <div className="font-mono">{url}</div>
                        {p?.error && <p className="text-destructive">{p.error}</p>}
                        <div className="space-y-1 text-muted-foreground">
                          <p>Agent · {w.cluster && w.instance ? `${w.cluster}/${w.instance}` : "未绑定"}
                            {resolved.address && ` · 内网 ${resolved.address} ${resolved.source}`}</p>
                          {p && <p>{p.atMs ? formatDateTime(p.atMs, { unit: "ms" }) : "时间待核实"} · {p.runId}
                            {p.latencyMs > 0 && ` · ${p.latencyMs.toFixed(0)} ms`}
                            {p.certDays != null && ` · 证书剩 ${Math.floor(p.certDays)} 天`}</p>}
                          {p?.todayPv != null && <p>域名今日 {formatCompactPv(p.todayPv)} PV
                            {p.todayUv != null && ` / ${formatCompactPv(p.todayUv)} UV`}
                            {p.weekPv != null && ` · 周 ${formatCompactPv(p.weekPv)}`}
                            {p.monthPv != null && ` · 月 ${formatCompactPv(p.monthPv)}`}</p>}
                          {p?.dnsStatus && <p>DNS · {renderDnsSummary(p).label} {p.dnsNote}</p>}
                          {p?.dnsInternal && <p>内网 DNS · {p.dnsInternal}</p>}
                          {p?.dnsPublic && <p>公网 DNS · {p.dnsPublic}</p>}
                          {p?.dnsCname && <p>CNAME · {p.dnsCname}</p>}
                        </div>
                        <div className="flex flex-wrap gap-2">
                          {onOpenInspection && p?.runId && <Button size="sm" onClick={() => onOpenInspection(p.runId)}>原始报告</Button>}
                          {onOpenWebsite && <>
                            <Button size="sm" disabled={!agent} title={agent ? w.domain : "绑定的 Agent 未在线"}
                              onClick={() => agent && onOpenWebsite(detailSystem, w, agent, "website")}>站点运维</Button>
                            <Button size="sm" variant="secondary" disabled={!agent}
                              onClick={() => agent && onOpenWebsite(detailSystem, w, agent, "ask")}>AI 排查</Button>
                          </>}
                        </div>
                      </div>
                    },
                  }]}
                />
              ) : (
                <p className="text-xs text-muted-foreground">尚未登记关联网站入口。</p>
              )}
            </div>

            <div className="space-y-2">
              {detailSystem.deployments.length ? (
                <DeploymentEvidence
                  session={session}
                  targets={directory}
                  systemId={detailSystem.asset_id}
                  revision={detailSystem.revision}
                  deployments={detailSystem.deployments}
                  onOpen={onOpenDeployment && ((d, target, tab) => onOpenDeployment(detailSystem, d, target, tab))}
                />
              ) : (
                <p className="text-xs text-muted-foreground">尚未登记部署或数据库依赖。</p>
              )}
            </div>
          </div>
        </Modal>
      )}

      {editor && admin && (
        <Modal
          open
          onClose={() => setEditor(null)}
          size="lg"
          title={editor.system ? "编辑业务系统与关联网站" : "登记业务系统与关联网站"}
          description="网站入口、部署关系与数据库依赖统一归属当前业务系统。"
        >
          <SystemForm
            system={editor.system}
            targets={targets}
            dbSuggestions={dbSuggestions}
            onCancel={() => setEditor(null)}
            onReload={() => {
              setEditor(null)
              refresh()
            }}
            onSaved={(id) => {
              setEditor(null)
              setQuery("")
              setNotice(`已保存业务系统 ${id}`)
              refresh()
            }}
          />
        </Modal>
      )}
    </section>
  )
}

function SystemForm({
  system,
  targets,
  dbSuggestions,
  onCancel,
  onSaved,
  onReload,
}: {
  system?: BusinessSystem
  targets: Target[]
  dbSuggestions: string[]
  onCancel: () => void
  onSaved: (id: string) => void
  onReload: () => void
}) {
  const dbListId = useId()
  const [websiteRows, setWebsiteRows] = useState(() =>
    (system?.websites ?? []).map((w, index) => ({ id: index, initial: w })),
  )
  const [rows, setRows] = useState(() =>
    (system?.deployments ?? []).map((d, index) => ({ id: index, initial: d })),
  )
  const nextSiteId = useRef(websiteRows.length)
  const nextDepId = useRef(rows.length)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  const sources = new Map(
    targets.filter((t) => t.cluster && t.instance).map((t) => [sourceKey(t.cluster, t.instance), t]),
  )

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const data = new FormData(event.currentTarget)
    const field = (name: string) => String(data.get(name) ?? "").trim()

    const websites: BusinessWebsite[] = websiteRows.map(({ id }) => {
      const binding = field(`site-source-${id}`)
      const [cluster, instance] = binding ? (JSON.parse(binding) as [string, string]) : ["", ""]
      const scheme = field(`site-scheme-${id}`) === "http" ? "http" : "https"
      const tags = parseWebsiteTagsInput(field(`site-tags-${id}`))
      return {
        name: field(`site-name-${id}`),
        environment: field(`site-env-${id}`),
        scheme,
        domain: field(`site-domain-${id}`).replace(/^https?:\/\//i, "").replace(/\/+$/, ""),
        path: normalizeSitePath(field(`site-path-${id}`)),
        cluster,
        instance,
        ...(tags.length ? { tags } : {}),
      }
    })

    for (const w of websites) {
      if (!w.domain || /[\s@?#]/.test(w.domain) || w.domain.includes("/")) {
        setError(`网站域名「${w.domain || w.name}」格式无效，请只填写主机名（例如 app.example.com）。`)
        return
      }
    }
    if (new Set(websites.map(siteKey)).size !== websites.length) {
      setError("存在重复的网站入口（同一协议、域名、路径和目标），请移除重复项。")
      return
    }

    const deployments = rows.map(({ id }) => {
      const [cluster, instance] = JSON.parse(field(`source-${id}`)) as [string, string]
      return {
        cluster,
        instance,
        namespace: field(`namespace-${id}`),
        application: field(`application-${id}`),
        database: field(`database-${id}`),
      }
    })
    if (new Set(deployments.map(edgeKey)).size !== deployments.length) {
      setError("存在相同的部署与数据库关系，请移除重复行。")
      return
    }

    const value = {
      asset_id: field("asset_id"),
      name: field("name"),
      owner: field("owner"),
      active: field("active") === "true",
      deployments,
      websites,
    }
    setError("")
    setBusy(true)
    try {
      await assetPost(
        "systems",
        system
          ? { action: "update", system: value, expected_revision: system.revision }
          : { action: "create", system: value },
      )
      onSaved(value.asset_id)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={save} className="space-y-5">
      <datalist id={dbListId}>
        {dbSuggestions.map((db) => (
          <option key={db} value={db} />
        ))}
      </datalist>

      <fieldset disabled={busy} className="grid gap-3 text-sm sm:grid-cols-2 [&_label]:grid [&_label]:gap-1">
        <label>
          系统编号
          <Input name="asset_id" required readOnly={Boolean(system)} maxLength={128} defaultValue={system?.asset_id} />
        </label>
        <label>
          系统名称
          <Input name="name" required maxLength={256} defaultValue={system?.name} />
        </label>
        <label>
          归属部门或负责人（保留原登记值）
          <Input name="owner" required maxLength={256} defaultValue={system?.owner} />
        </label>
        <label>
          使用状态
          <Select name="active" defaultValue={String(system?.active ?? true)}>
            <option value="true">在用</option>
            <option value="false">已停用</option>
          </Select>
        </label>
      </fieldset>

      <div className="space-y-2">
        <h4 className="text-sm font-semibold">关联网站入口</h4>
        <p className="text-xs text-muted-foreground">
          填写站点域名与路径；绑定受管 Agent 后，可在列表中自动探活并一键 AI 排查。
        </p>
        {websiteRows.map(({ id, initial: w }, index) => {
          const binding = w.cluster && w.instance ? sourceKey(w.cluster, w.instance) : ""
          return (
            <fieldset
              key={id}
              disabled={busy}
              className="grid min-w-0 gap-2 rounded-lg bg-muted/25 p-3 text-sm sm:grid-cols-3 [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1"
            >
              <legend className="px-1 text-xs">网站 {index + 1}</legend>
              <label>
                站点名称
                <Input name={`site-name-${id}`} required maxLength={128} placeholder="例如 门户首页" defaultValue={w.name} />
              </label>
              <label>
                环境（可选）
                <Input name={`site-env-${id}`} maxLength={64} placeholder="生产 / 预发" defaultValue={w.environment ?? ""} />
              </label>
              <label>
                协议
                <Select name={`site-scheme-${id}`} defaultValue={w.scheme === "http" ? "http" : "https"}>
                  <option value="https">https</option>
                  <option value="http">http</option>
                </Select>
              </label>
              <label className="sm:col-span-2">
                域名
                <Input name={`site-domain-${id}`} required maxLength={253} placeholder="app.example.com" defaultValue={w.domain} />
              </label>
              <label>
                路径
                <Input name={`site-path-${id}`} maxLength={253} placeholder="/" defaultValue={w.path || "/"} />
              </label>
              <label className="sm:col-span-3">
                标签（可选，逗号或空格分隔）
                <Input
                  name={`site-tags-${id}`}
                  maxLength={256}
                  placeholder="例如 官网, 反代"
                  defaultValue={(w.tags ?? []).join(", ")}
                />
              </label>
              <label className="sm:col-span-2">
                绑定 Agent（可选）
                <Select name={`site-source-${id}`} defaultValue={binding}>
                  <option value="">暂不绑定（仅台账记录）</option>
                  {binding && !sources.has(binding) && (
                    <option value={binding}>
                      {w.cluster}/{w.instance}（原登记来源）
                    </option>
                  )}
                  {Array.from(sources, ([key, t]) => (
                    <option key={key} value={key}>
                      {t.cluster}/{t.instance}
                      {t.status === "offline" ? "（离线）" : ""}
                    </option>
                  ))}
                </Select>
              </label>
              <div className="flex items-end">
                <Button
                  type="button"
                  size="sm"
                  onClick={() => setWebsiteRows((old) => old.filter((r) => r.id !== id))}
                >
                  移除网站
                </Button>
              </div>
            </fieldset>
          )
        })}
        <Button
          type="button"
          size="sm"
          disabled={busy}
          onClick={() => {
            const id = nextSiteId.current++
            setWebsiteRows((old) => [
              ...old,
              { id, initial: { name: "", environment: "", scheme: "https", domain: "", path: "/", cluster: "", instance: "" } },
            ])
          }}
        >
          添加网站入口
        </Button>
      </div>

      <div className="space-y-2">
        <h4 className="text-sm font-semibold">部署与数据库依赖</h4>
        <p className="text-xs text-muted-foreground">
          请核对所选 Agent 下的命名空间、应用及数据库；保存新关系时会记录人工核验人与时间。
        </p>
        {rows.map(({ id, initial: d }, index) => {
          const binding = d.cluster ? sourceKey(d.cluster, d.instance) : ""
          return (
            <fieldset
              key={id}
              disabled={busy}
              className="grid min-w-0 gap-2 rounded-lg bg-muted/25 p-3 text-sm sm:grid-cols-2 [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1"
            >
              <legend className="px-1 text-xs">关系 {index + 1}</legend>
              <label>
                来源目标
                <Select name={`source-${id}`} required defaultValue={binding}>
                  <option value="">选择 Agent 目标</option>
                  {binding && !sources.has(binding) && (
                    <option value={binding}>
                      {d.cluster}/{d.instance}（原登记来源）
                    </option>
                  )}
                  {Array.from(sources, ([key, t]) => (
                    <option key={key} value={key}>
                      {t.cluster}/{t.instance}
                      {t.status === "offline" ? "（离线）" : ""}
                    </option>
                  ))}
                </Select>
              </label>
              <label>
                命名空间
                <Input name={`namespace-${id}`} required maxLength={63} defaultValue={d.namespace} />
              </label>
              <label>
                应用标识
                <Input name={`application-${id}`} required maxLength={128} defaultValue={d.application} />
              </label>
              <label>
                依赖数据库（可选）
                <Input name={`database-${id}`} maxLength={128} list={dbListId} defaultValue={d.database} />
              </label>
              <Button
                type="button"
                size="sm"
                className="justify-self-start"
                onClick={() => setRows((old) => old.filter((r) => r.id !== id))}
              >
                移除此关系
              </Button>
            </fieldset>
          )
        })}
        <Button
          type="button"
          size="sm"
          disabled={busy || !sources.size}
          onClick={() => {
            const id = nextDepId.current++
            setRows((old) => [
              ...old,
              { id, initial: { cluster: "", instance: "", namespace: "", application: "", database: "", verified_at: "" } },
            ])
          }}
        >
          添加部署关系
        </Button>
        {!sources.size && <p className="text-xs text-muted-foreground">当前没有可选目标，仍可登记系统基本信息与网站入口。</p>}
      </div>

      {error && (
        <StatusBanner tone="error" className="space-y-2">
          <p>{error}</p>
          <Button type="button" size="sm" onClick={onReload}>
            放弃草稿并重新读取
          </Button>
        </StatusBanner>
      )}

      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" variant="primary" disabled={busy}>
          {busy ? "正在保存…" : "保存系统"}
        </Button>
        <Button type="button" size="sm" disabled={busy} onClick={onCancel}>
          取消
        </Button>
      </div>
    </form>
  )
}
