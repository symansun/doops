"use client"

import { useEffect, useId, useMemo, useRef, useState, type FormEvent } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { assetRequest } from "@/lib/assets"
import { buildBusinessWebsitePrompt, formatBusinessWebsiteUrl } from "@/lib/asset-agent-link"
import { formatDateTime } from "@/lib/format"
import { fetchMonitorRunDetail, type MonitorRunDetailData } from "@/lib/monitor-engine"
import { useMonitorOverview } from "@/lib/use-monitor-overview"
import {
  Badge,
  Button,
  Card,
  CardContent,
  EmptyState,
  FilterBar,
  Inline,
  Input,
  Modal,
  PageHeader,
  Select,
  Skeleton,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui"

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
  onOpenWebsite?: (system: BusinessSystem, website: BusinessWebsite, target: Target, mode: "website" | "ask") => void
}

const sourceKey = (cluster: string, instance: string) => JSON.stringify([cluster, instance])
const edgeKey = (d: Omit<BusinessDeployment, "verified_at">) => JSON.stringify([d.cluster, d.instance, d.namespace, d.application, d.database])
const normalizeSitePath = (raw: string) => {
  const trimmed = raw.trim() || "/"
  return trimmed.startsWith("/") ? trimmed : `/${trimmed}`
}
const isPublicWebsiteEnv = (env?: string) => {
  const s = (env || "").trim().toLowerCase()
  if (!s) return false
  if (s.includes("仅内网") || s.includes("仅校内") || s.includes("外网拒绝")) return false
  return s === "public" || s.includes("对外公开") || s.includes("外网") || s.includes("公网") || s.includes("互联网")
}
const siteKey = (w: BusinessWebsite) =>
  JSON.stringify([
    (w.scheme === "http" ? "http" : "https"),
    w.domain.trim().toLowerCase().replace(/\.$/, ""),
    normalizeSitePath(w.path || "/"),
    w.cluster ?? "",
    w.instance ?? "",
  ])

export function BusinessAssetsPanel({ session, targets, onOpenDeployment, onOpenWebsite }: Props) {
  const admin = sessionIsAdmin(session)
  const scope = admin ? [] : targets.map((t) => sourceKey(t.cluster, t.instance)).sort()
  const identity = JSON.stringify([session.gateway, session.username, session.tokenId, session.issuedAt, admin, scope])
  return <Ledger key={identity} session={session} targets={targets} onOpenDeployment={onOpenDeployment} onOpenWebsite={onOpenWebsite} />
}

type WebProbeInfo = {
  status: "pass" | "warning" | "critical"
  code: number
  latencyMs: number
  certDays: number | null
  error: string
  todayPv?: number
  monthPv?: number
}

function normalizeProbeUrl(raw?: string): string {
  return (raw || "").trim().toLowerCase().replace(/\/+$/, "")
}

function Ledger({ session, targets, onOpenDeployment, onOpenWebsite }: Props) {
  const admin = sessionIsAdmin(session)
  const [systems, setSystems] = useState<BusinessSystem[] | null>(null)
  const [dbSuggestions, setDbSuggestions] = useState<string[]>([])
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [query, setQuery] = useState("")
  const [scopeFilter, setScopeFilter] = useState<"all" | "abnormal" | "public" | "internal" | "unprobed">("all")
  const [ownerFilter, setOwnerFilter] = useState("all")
  const [version, setVersion] = useState(0)
  const [editor, setEditor] = useState<{ system?: BusinessSystem } | null>(null)
  const [detailSystem, setDetailSystem] = useState<BusinessSystem | null>(null)
  const [confirmDelete, setConfirmDelete] = useState<BusinessSystem | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [webRunDetail, setWebRunDetail] = useState<MonitorRunDetailData | null>(null)

  const { data: overview, refresh: refreshOverview } = useMonitorOverview(session, { range: "24h" })

  const onlineBySource = new Map(
    targets.filter((t) => t.status !== "offline").map((t) => [sourceKey(t.cluster, t.instance), t]),
  )

  const latestWebRunId = useMemo(() => {
    const res = overview?.resources ?? []
    const runs = overview?.recent_runs ?? []
    return (
      res.find((r) => r.asset_kind === "app" && r.run_id)?.run_id ??
      runs.find((r) => (r.skills ?? []).some((sk) => sk.includes("web")))?.id ??
      ""
    )
  }, [overview])

  useEffect(() => {
    if (!latestWebRunId) {
      setWebRunDetail(null)
      return
    }
    const ctrl = new AbortController()
    fetchMonitorRunDetail(session, latestWebRunId, ctrl.signal)
      .then((det) => {
        if (!ctrl.signal.aborted) setWebRunDetail(det)
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setWebRunDetail(null)
      })
    return () => ctrl.abort()
  }, [session, latestWebRunId])

  const probeByUrl = useMemo(() => {
    const map = new Map<string, WebProbeInfo>()
    for (const it of webRunDetail?.items ?? []) {
      const aj = it.artifact_json as Record<string, unknown> | undefined
      const endpoints = Array.isArray(aj?.endpoints) ? (aj.endpoints as Record<string, unknown>[]) : []
      for (const ep of endpoints) {
        const rawUrl = String(ep.url || "")
        if (!rawUrl) continue
        const stRaw = String(ep.status || "pass")
        const status: "pass" | "warning" | "critical" =
          stRaw === "critical" || stRaw === "failed" ? "critical" : stRaw === "warning" ? "warning" : "pass"
        map.set(normalizeProbeUrl(rawUrl), {
          status,
          code: Number(ep.status_code || 0),
          latencyMs: Number(ep.latency_ms || 0),
          certDays: typeof ep.cert_days_left === "number" ? ep.cert_days_left : null,
          error: String(ep.error || ""),
          todayPv: typeof ep.today_pv === "number" ? ep.today_pv : undefined,
          monthPv: typeof ep.month_pv === "number" ? ep.month_pv : undefined,
        })
      }
    }
    return map
  }, [webRunDetail])

  function refresh() {
    setError("")
    setSystems(null)
    setConfirmDelete(null)
    setDetailSystem(null)
    refreshOverview()
    setVersion((v) => v + 1)
  }

  useEffect(() => {
    let current = true
    assetRequest<{ systems: BusinessSystem[] }>("systems")
      .then((result) => {
        if (!Array.isArray(result.systems)) throw new Error("Gateway 返回的系统列表无效")
        if (current) setSystems(result.systems)
      })
      .catch((cause) => {
        if (current) setError(cause instanceof Error ? cause.message : String(cause))
      })

    if (admin) {
      assetRequest<{ records?: DatabaseOption[] }>("catalog", undefined, new URLSearchParams({ kind: "database" }))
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

  async function handleDelete(system: BusinessSystem) {
    if (!admin || deleting) return
    setDeleting(true)
    setError("")
    try {
      await assetRequest("systems", {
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
    const set = new Set<string>()
    for (const s of systems ?? []) {
      if (s.owner) set.add(s.owner)
    }
    return [...set].sort()
  }, [systems])

  const summary = useMemo(() => {
    const all = systems ?? []
    let totalSites = 0
    let publicSites = 0
    let internalSites = 0
    let okSites = 0
    let abnormalSites = 0
    let unprobedSites = 0
    let certWarnSites = 0
    for (const s of all) {
      const ws = s.websites ?? []
      for (const w of ws) {
        totalSites++
        if (isPublicWebsiteEnv(w.environment)) publicSites++
        else internalSites++
        const p = probeByUrl.get(normalizeProbeUrl(formatBusinessWebsiteUrl(w)))
        if (!p) unprobedSites++
        else if (p.status === "pass") okSites++
        else abnormalSites++
        if (p?.certDays != null && p.certDays <= 14) certWarnSites++
      }
    }
    return { totalSystems: all.length, totalSites, publicSites, internalSites, okSites, abnormalSites, unprobedSites, certWarnSites }
  }, [systems, probeByUrl])

  const term = query.trim().toLowerCase()
  const filtered = useMemo(() => {
    const list = (systems ?? []).filter((s) => {
      if (ownerFilter !== "all" && s.owner !== ownerFilter) return false
      const websites = s.websites ?? []
      const primarySite = websites[0]
      const probe = primarySite ? probeByUrl.get(normalizeProbeUrl(formatBusinessWebsiteUrl(primarySite))) : undefined
      if (scopeFilter === "abnormal" && (!probe || probe.status === "pass")) return false
      if (scopeFilter === "public" && !websites.some((w) => isPublicWebsiteEnv(w.environment))) return false
      if (scopeFilter === "internal" && !websites.some((w) => !isPublicWebsiteEnv(w.environment))) return false
      if (scopeFilter === "unprobed" && Boolean(probe)) return false
      if (!term) return true
      return [
        s.asset_id,
        s.name,
        s.owner,
        ...websites.flatMap((w) => [w.name, w.environment ?? "", w.domain, w.path, w.cluster ?? "", w.instance ?? ""]),
        ...s.deployments.flatMap((d) => [d.cluster, d.instance, d.namespace, d.application, d.database]),
      ].some((field) => field.toLowerCase().includes(term))
    })
    return [...list].sort((a, b) => {
      const pa = a.websites?.[0] ? probeByUrl.get(normalizeProbeUrl(formatBusinessWebsiteUrl(a.websites[0]))) : undefined
      const pb = b.websites?.[0] ? probeByUrl.get(normalizeProbeUrl(formatBusinessWebsiteUrl(b.websites[0]))) : undefined
      const rank = (p?: WebProbeInfo) => (!p ? 2 : p.status === "critical" ? 0 : p.status === "warning" ? 1 : 3)
      return rank(pa) - rank(pb) || a.name.localeCompare(b.name, "zh-CN")
    })
  }, [systems, ownerFilter, scopeFilter, term, probeByUrl])

  return (
    <section aria-label="业务系统与网站资产" className="min-w-0 space-y-4">
      <PageHeader
        title="业务系统与网站"
        badge={systems ? <Badge variant="outline" className="font-mono">{systems.length}</Badge> : undefined}
        description="统一查看网站可用性、响应耗时、证书有效期与暴露面；点击详情查看完整配置、部署依赖与运维操作。"
        actions={
          <>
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
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">业务系统与网站</div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.totalSites} <span className="text-xs font-normal text-muted-foreground">站</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">共 {summary.totalSystems} 套业务系统</div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>探活状态</span>
                  <Badge variant={summary.abnormalSites > 0 ? "danger" : summary.okSites > 0 ? "success" : "outline"}>
                    {summary.abnormalSites > 0 ? `异常 ${summary.abnormalSites}` : summary.okSites > 0 ? "正常" : "待探活"}
                  </Badge>
                </div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.okSites} <span className="text-xs font-normal text-muted-foreground">正常</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">
                  异常 {summary.abnormalSites} · 待探活 {summary.unprobedSites}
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
                  <span>TLS 证书预警</span>
                  <Badge variant={summary.certWarnSites > 0 ? "warning" : "success"}>
                    {summary.certWarnSites > 0 ? `≤14天 ${summary.certWarnSites}` : "正常"}
                  </Badge>
                </div>
                <div className="mt-1 font-mono text-2xl font-semibold text-foreground tabular-nums">
                  {summary.certWarnSites} <span className="text-xs font-normal text-muted-foreground">个</span>
                </div>
                <div className="mt-0.5 text-xs text-muted-foreground">剩余 ≤14 天自动标黄</div>
              </CardContent>
            </Card>
          </div>

          <FilterBar>
            <Input
              type="search"
              scale="sm"
              className="w-full sm:w-72"
              aria-label="搜索业务系统与网站"
              placeholder="搜索站点名称、域名、部门或数据库"
              value={query}
              onChange={(ev) => setQuery(ev.target.value)}
            />
            <Select
              scale="sm"
              aria-label="按状态与暴露面筛选"
              value={scopeFilter}
              onChange={(ev) => setScopeFilter(ev.target.value as typeof scopeFilter)}
            >
              <option value="all">全部站点 ({summary.totalSystems})</option>
              <option value="abnormal">仅看异常 ({summary.abnormalSites})</option>
              <option value="public">外网可见 ({summary.publicSites})</option>
              <option value="internal">仅内网 ({summary.internalSites})</option>
              <option value="unprobed">待探活 ({summary.unprobedSites})</option>
            </Select>
            <Select
              scale="sm"
              aria-label="按归属部门筛选"
              value={ownerFilter}
              onChange={(ev) => setOwnerFilter(ev.target.value)}
            >
              <option value="all">全部归属部门</option>
              {owners.map((o) => (
                <option key={o} value={o}>
                  {o}
                </option>
              ))}
            </Select>
          </FilterBar>

          {filtered.length ? (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>站点与域名</TableHead>
                  <TableHead>健康状态</TableHead>
                  <TableHead className="text-right">响应耗时</TableHead>
                  <TableHead className="text-right">TLS 证书</TableHead>
                  <TableHead>暴露面</TableHead>
                  <TableHead>归属部门</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filtered.map((s) => {
                  const websites = s.websites ?? []
                  const primary = websites[0]
                  const url = primary ? formatBusinessWebsiteUrl(primary) : ""
                  const probe = url ? probeByUrl.get(normalizeProbeUrl(url)) : undefined
                  const onlineTarget =
                    primary?.cluster && primary.instance
                      ? onlineBySource.get(sourceKey(primary.cluster, primary.instance))
                      : undefined
                  const isPublic = isPublicWebsiteEnv(primary?.environment)
                  return (
                    <TableRow key={s.asset_id}>
                      <TableCell>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5 font-medium text-foreground">
                            <span className="truncate">{s.name}</span>
                            {websites.length > 1 && <Badge variant="outline">+{websites.length - 1}</Badge>}
                          </div>
                          {url ? (
                            <a
                              href={url}
                              target="_blank"
                              rel="noreferrer"
                              className="block truncate font-mono text-xs text-muted-foreground hover:text-primary hover:underline"
                            >
                              {url}
                            </a>
                          ) : (
                            <span className="text-xs text-muted-foreground">未登记网站入口</span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell>
                        {probe ? (
                          <Badge variant={probe.status === "critical" ? "danger" : probe.status === "warning" ? "warning" : "success"}>
                            {probe.code > 0 ? `HTTP ${probe.code}` : "连接失败"}
                          </Badge>
                        ) : (
                          <Badge variant="outline">待探活</Badge>
                        )}
                      </TableCell>
                      <TableCell className="text-right font-mono text-xs tabular-nums">
                        {probe && probe.latencyMs > 0 ? (
                          <span className={probe.latencyMs > 1000 ? "text-warning" : "text-foreground"}>
                            {probe.latencyMs.toFixed(0)} ms
                          </span>
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </TableCell>
                      <TableCell className="text-right font-mono text-xs tabular-nums">
                        {probe?.certDays != null ? (
                          <span
                            className={
                              probe.certDays <= 7
                                ? "text-destructive"
                                : probe.certDays <= 14
                                  ? "text-warning"
                                  : "text-foreground"
                            }
                          >
                            剩 {Math.floor(probe.certDays)} 天
                          </span>
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </TableCell>
                      <TableCell>
                        {primary ? (
                          <Badge variant={isPublic ? "primary" : "outline"}>{isPublic ? "外网可见" : "仅内网"}</Badge>
                        ) : (
                          <span className="text-xs text-muted-foreground">—</span>
                        )}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">{s.owner || "—"}</TableCell>
                      <TableCell className="text-right">
                        <Inline gap={1} className="justify-end">
                          <Button size="sm" variant="ghost" onClick={() => setDetailSystem(s)}>
                            详情
                          </Button>
                          {primary && onOpenWebsite && (
                            <>
                              <Button
                                size="sm"
                                variant="primary"
                                disabled={!onlineTarget}
                                title={!onlineTarget ? "绑定的 Agent 未在线" : `前往 ${primary.cluster}/${primary.instance} 站点运维`}
                                onClick={() => onlineTarget && onOpenWebsite(s, primary, onlineTarget, "website")}
                              >
                                运维
                              </Button>
                              <Button
                                size="sm"
                                disabled={!onlineTarget}
                                title={!onlineTarget ? "绑定的 Agent 未在线" : buildBusinessWebsitePrompt(s, primary)}
                                onClick={() => onlineTarget && onOpenWebsite(s, primary, onlineTarget, "ask")}
                              >
                                AI 排查
                              </Button>
                            </>
                          )}
                        </Inline>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          ) : (
            <EmptyState
              role="status"
              title={term ? "没有匹配的业务系统。" : admin ? "尚未登记业务系统。" : "当前账号没有可见的业务系统。"}
              action={term ? <Button size="sm" onClick={() => setQuery("")}>清空筛选</Button> : undefined}
            />
          )}
        </>
      )}

      {detailSystem && (
        <Modal
          open
          onClose={() => {
            setDetailSystem(null)
            setConfirmDelete(null)
          }}
          size="lg"
          title={detailSystem.name}
          description={`${detailSystem.asset_id} · ${detailSystem.active ? "在役" : "退役"} · ${detailSystem.owner || "未指定部门"}`}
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
              {(detailSystem.websites ?? []).length ? (
                <Table>
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead>地址与暴露面</TableHead>
                      <TableHead>状态 / 耗时 / 证书</TableHead>
                      <TableHead>绑定 Agent</TableHead>
                      {onOpenWebsite && <TableHead className="text-right">操作</TableHead>}
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(detailSystem.websites ?? []).map((w) => {
                      const url = formatBusinessWebsiteUrl(w)
                      const p = probeByUrl.get(normalizeProbeUrl(url))
                      const onlineTarget =
                        w.cluster && w.instance ? onlineBySource.get(sourceKey(w.cluster, w.instance)) : undefined
                      return (
                        <TableRow key={siteKey(w)}>
                          <TableCell className="text-xs">
                            <div className="font-medium text-foreground">{w.name}</div>
                            <div className="font-mono text-muted-foreground">{url}</div>
                            <Badge variant={isPublicWebsiteEnv(w.environment) ? "primary" : "outline"}>
                              {w.environment?.trim() ? w.environment.trim() : isPublicWebsiteEnv(w.environment) ? "外网可见" : "仅内网"}
                            </Badge>
                          </TableCell>
                          <TableCell className="text-xs">
                            {p ? (
                              <div className="space-y-1">
                                <Badge variant={p.status === "critical" ? "danger" : p.status === "warning" ? "warning" : "success"}>
                                  {p.code > 0 ? `HTTP ${p.code}` : "连接失败"}
                                </Badge>
                                <div className="font-mono text-muted-foreground">
                                  {p.latencyMs > 0 ? `${p.latencyMs.toFixed(0)}ms` : "—"}
                                  {p.certDays != null ? ` · 证书剩 ${Math.floor(p.certDays)} 天` : ""}
                                </div>
                                {p.error && <div className="text-destructive">{p.error}</div>}
                              </div>
                            ) : (
                              <Badge variant="outline">待探活</Badge>
                            )}
                          </TableCell>
                          <TableCell className="font-mono text-xs text-muted-foreground">
                            {w.cluster && w.instance ? `${w.cluster}/${w.instance}` : "未绑定"}
                          </TableCell>
                          {onOpenWebsite && (
                            <TableCell className="text-right">
                              <Inline gap={1} className="justify-end">
                                <Button
                                  size="sm"
                                  variant="primary"
                                  disabled={!onlineTarget}
                                  onClick={() => onlineTarget && onOpenWebsite(detailSystem, w, onlineTarget, "website")}
                                >
                                  站点运维
                                </Button>
                                <Button
                                  size="sm"
                                  disabled={!onlineTarget}
                                  onClick={() => onlineTarget && onOpenWebsite(detailSystem, w, onlineTarget, "ask")}
                                >
                                  AI 排查
                                </Button>
                              </Inline>
                            </TableCell>
                          )}
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              ) : (
                <p className="text-xs text-muted-foreground">尚未登记关联网站入口。</p>
              )}
            </div>

            <div className="space-y-2">
              <h3 className="text-sm font-semibold">部署与数据库依赖（{detailSystem.deployments.length}）</h3>
              {detailSystem.deployments.length ? (
                <Table>
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead>目标 / 命名空间</TableHead>
                      <TableHead>应用</TableHead>
                      <TableHead>依赖数据库</TableHead>
                      <TableHead>核验时间</TableHead>
                      {onOpenDeployment && <TableHead className="text-right">联动</TableHead>}
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {detailSystem.deployments.map((d) => {
                      const onlineTarget = onlineBySource.get(sourceKey(d.cluster, d.instance))
                      return (
                        <TableRow key={edgeKey(d)}>
                          <TableCell className="text-xs">
                            {d.cluster}/{d.instance}
                            <div className="text-muted-foreground">{d.namespace}</div>
                          </TableCell>
                          <TableCell className="text-xs">{d.application}</TableCell>
                          <TableCell className="text-xs">{d.database || "未登记"}</TableCell>
                          <TableCell className="text-xs">{formatDateTime(d.verified_at)}</TableCell>
                          {onOpenDeployment && (
                            <TableCell className="text-right">
                              <Inline gap={1} className="justify-end">
                                <Button
                                  size="sm"
                                  variant="primary"
                                  disabled={!onlineTarget}
                                  onClick={() => onlineTarget && onOpenDeployment(detailSystem, d, onlineTarget, "ask")}
                                >
                                  AI 排查
                                </Button>
                                <Button
                                  size="sm"
                                  disabled={!onlineTarget || onlineTarget.kubernetes_available === false}
                                  onClick={() => onlineTarget && onOpenDeployment(detailSystem, d, onlineTarget, "k8s")}
                                >
                                  K8s
                                </Button>
                              </Inline>
                            </TableCell>
                          )}
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              ) : (
                <p className="text-xs text-muted-foreground">尚未登记集群部署或数据库依赖。</p>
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
      return {
        name: field(`site-name-${id}`),
        environment: field(`site-env-${id}`),
        scheme,
        domain: field(`site-domain-${id}`).replace(/^https?:\/\//i, "").replace(/\/+$/, ""),
        path: normalizeSitePath(field(`site-path-${id}`)),
        cluster,
        instance,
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
      await assetRequest(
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
    <form data-assist-scope="asset-entry" onSubmit={save} className="space-y-5">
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
          负责人
          <Input name="owner" required maxLength={256} defaultValue={system?.owner} />
        </label>
        <label>
          服役状态
          <Select name="active" defaultValue={String(system?.active ?? true)}>
            <option value="true">在役</option>
            <option value="false">退役</option>
          </Select>
        </label>
      </fieldset>

      <div className="space-y-2">
        <h4 className="text-sm font-semibold">关联网站入口</h4>
        <p className="text-xs text-muted-foreground">
          填写站点域名与路径；绑定受管 Agent 后，可在列表中一键跳转 DoWeb 站点运维或 AI 排查。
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
