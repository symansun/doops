"use client"

import { Check, Copy, Download, SlidersHorizontal } from "lucide-react"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { fetchAudit, sessionIsAdmin, type AuditEvent, type Session, type Target } from "@/lib/client"
import { formatDateTime } from "@/lib/format"
import {
  AUDIT_ACTIONS,
  AUDIT_STATUSES,
  auditQueryParams,
  formatAuditPaginationSummary,
  sliceAuditPage,
  type AuditScope,
} from "@/lib/gateway"
import {
  humanizeAuditAction,
  humanizeAuditActor,
  humanizeAuditCommand,
  humanizeAuditStatus,
} from "@/lib/humanize-messages"
import { HistoryIcon, RefreshIcon } from "./icons"
import {
  Badge,
  Button,
  Checkbox,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  EmptyState,
  FilterBar,
  Input,
  Select,
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  Skeleton,
  StatusBanner,
  type ColumnDef,
} from "./ui"

const PAGE_SIZE = 50

function fmtTime(s?: string) {
  if (!s) return "—"
  try {
    return formatDateTime(s)
  } catch {
    return s
  }
}

function duration(event: AuditEvent) {
  if (!event.started_at || !event.ended_at) return "—"
  const milliseconds = Date.parse(event.ended_at) - Date.parse(event.started_at)
  return Number.isFinite(milliseconds) && milliseconds >= 0 ? `${(milliseconds / 1000).toFixed(2)} s` : "—"
}

function statusBadgeVariant(rawStatus?: string): "success" | "warning" | "danger" {
  if (rawStatus === "success") return "success"
  if (["running", "executing", "accepted", "observing"].includes(rawStatus || "")) return "warning"
  return "danger"
}

function isErrorAuditStatus(rawStatus?: string): boolean {
  return statusBadgeVariant(rawStatus) === "danger"
}

function exportAuditCsv(events: readonly AuditEvent[]) {
  const esc = (v: unknown) => {
    const s = String(v ?? "")
    return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
  }
  const header = ["id", "started_at", "action", "status", "actor", "client_ip", "target", "duration", "command_summary", "error"]
  const lines = [
    header.join(","),
    ...events.map((e) =>
      [
        esc(e.id),
        esc(e.started_at || ""),
        esc(humanizeAuditAction(e.action, { commandSummary: e.command_summary })),
        esc(humanizeAuditStatus(e.status)),
        esc(humanizeAuditActor(e.user_id, e.username)),
        esc(e.client_ip || ""),
        esc(e.cluster || e.instance ? `${e.cluster || "—"}/${e.instance || "—"}` : ""),
        esc(duration(e)),
        esc(e.command_summary || ""),
        esc(e.error || ""),
      ].join(","),
    ),
  ]
  const url = URL.createObjectURL(new Blob(["\uFEFF" + lines.join("\n")], { type: "text/csv;charset=utf-8" }))
  const a = document.createElement("a")
  a.href = url
  a.download = `doops-audit-${new Date().toISOString().slice(0, 10)}.csv`
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function AuditPanel({
  session,
  target = null,
  sessionId = "",
  operationId = "",
  defaultScope,
  embedded = false,
}: {
  session: Session
  target?: Target | null
  sessionId?: string
  operationId?: string
  defaultScope?: AuditScope
  embedded?: boolean
}) {
  const [events, setEvents] = useState<AuditEvent[]>([])
  const [loading, setLoading] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState("")
  const [scope, setScope] = useState<AuditScope>(
    operationId ? "operation" : defaultScope ?? (target ? "target" : sessionIsAdmin(session) ? "global" : "self"),
  )
  const [action, setAction] = useState("")
  const [status, setStatus] = useState("")
  const [quickQuery, setQuickQuery] = useState("")
  const [onlyErrors, setOnlyErrors] = useState(false)
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [selectedEvent, setSelectedEvent] = useState<AuditEvent | null>(null)
  const [copiedId, setCopiedId] = useState<number | null>(null)
  // 输入框的草稿；按回车或点「查询」后才写入 credentialId 并发起查询。
  const [credentialInput, setCredentialInput] = useState("")
  const [credentialId, setCredentialId] = useState("")
  const [operationInput, setOperationInput] = useState(operationId)
  const [correlationId, setCorrelationId] = useState(operationId)
  const [usernameInput, setUsernameInput] = useState("")
  const [usernameFilter, setUsernameFilter] = useState("")
  const [tokenIdInput, setTokenIdInput] = useState("")
  const [tokenIdFilter, setTokenIdFilter] = useState("")
  const [clientIpInput, setClientIpInput] = useState("")
  const [clientIpFilter, setClientIpFilter] = useState("")
  const [since, setSince] = useState("")
  const [until, setUntil] = useState("")
  const [hideObserve, setHideObserve] = useState(true)
  const [hasMore, setHasMore] = useState(false)
  const [hint, setHint] = useState("")
  const requestId = useRef(0)

  const load = useCallback(async (beforeId?: number) => {
    const id = ++requestId.current
    const isLoadMore = beforeId !== undefined
    setError("")
    setHint("")
    if (!isLoadMore) {
      setEvents([])
      setHasMore(false)
    }
    const plan = auditQueryParams({
      scope,
      target,
      sessionId,
      credentialId,
      action,
      status,
      limit: PAGE_SIZE + 1,
      correlationId,
      username: usernameFilter,
      tokenId: tokenIdFilter,
      clientIp: clientIpFilter,
      beforeId,
      since,
      until,
      hideUpgradeObserve: hideObserve,
    })
    if (!plan.ok) {
      setLoading(false)
      setLoadingMore(false)
      if (plan.reason === "missing") setHint(plan.message)
      else setError(plan.message)
      return
    }
    setLoading(true)
    setLoadingMore(isLoadMore)

    try {
      const r = await fetchAudit(session, plan.params)
      if (id !== requestId.current) return
      if (r.error) {
        setError(r.status === 403 ? "当前账号无权查看此审计范围" : r.error)
      } else {
        const { items: page, hasMore: more } = sliceAuditPage(r.events || [], PAGE_SIZE)
        setEvents((previous) => !isLoadMore ? page : [...previous, ...page.filter((event) => !previous.some((item) => item.id === event.id))])
        setHasMore(more)
      }
    } catch (err) {
      if (id !== requestId.current) return
      setError(err instanceof Error ? err.message : "查询审计失败")
    } finally {
      if (id === requestId.current) {
        setLoading(false)
        setLoadingMore(false)
      }
    }
    // The target poll replaces the object on every heartbeat; reload only when
    // the target itself changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session, target?.cluster, target?.instance, sessionId, scope, action, status, credentialId, correlationId, usernameFilter, tokenIdFilter, clientIpFilter, since, until, hideObserve])

  function submitCredential() {
    const next = credentialInput.trim()
    setCredentialInput(next)
    // 值没变时 load 不会重建，手动再查一次。
    if (next === credentialId) load()
    else setCredentialId(next)
  }

  function submitSubjectFilters() {
    const nextUser = usernameInput.trim()
    const nextToken = tokenIdInput.trim()
    const nextIp = clientIpInput.trim()
    setUsernameInput(nextUser)
    setTokenIdInput(nextToken)
    setClientIpInput(nextIp)
    if (nextUser === usernameFilter && nextToken === tokenIdFilter && nextIp === clientIpFilter) {
      void load()
      return
    }
    setUsernameFilter(nextUser)
    setTokenIdFilter(nextToken)
    setClientIpFilter(nextIp)
  }

  function clearSubjectFilters() {
    setUsernameInput("")
    setTokenIdInput("")
    setClientIpInput("")
    setUsernameFilter("")
    setTokenIdFilter("")
    setClientIpFilter("")
    setSince("")
    setUntil("")
  }

  useEffect(() => {
    load()
    return () => { requestId.current += 1 }
  }, [load])

  const advancedFilterCount = useMemo(() => {
    let count = 0
    if (usernameFilter) count += 1
    if (clientIpFilter) count += 1
    if (tokenIdFilter) count += 1
    if (since) count += 1
    if (until) count += 1
    if (!hideObserve) count += 1
    return count
  }, [usernameFilter, clientIpFilter, tokenIdFilter, since, until, hideObserve])

  const stats = useMemo(() => {
    let ok = 0
    let running = 0
    let failed = 0
    for (const e of events) {
      const variant = statusBadgeVariant(e.status)
      if (variant === "success") ok += 1
      else if (variant === "warning") running += 1
      else failed += 1
    }
    return { ok, running, failed }
  }, [events])

  const visibleEvents = useMemo(() => {
    const q = quickQuery.trim().toLowerCase()
    return events.filter((e) => {
      if (onlyErrors && !isErrorAuditStatus(e.status)) return false
      if (!q) return true
      const humanizedCmd = humanizeAuditCommand(e)
      const haystack = [
        String(e.id),
        humanizeAuditAction(e.action, { commandSummary: e.command_summary }),
        e.action || "",
        humanizeAuditStatus(e.status),
        humanizeAuditActor(e.user_id, e.username),
        e.username || "",
        e.client_ip || "",
        e.cluster || "",
        e.instance || "",
        e.session || "",
        e.correlation_id || "",
        humanizedCmd.label,
        e.command_summary || "",
        e.error || "",
      ]
        .join(" ")
        .toLowerCase()
      return haystack.includes(q)
    })
  }, [events, onlyErrors, quickQuery])

  const copySelectedJson = useCallback((event: AuditEvent) => {
    void navigator.clipboard?.writeText(JSON.stringify(event, null, 2)).then(() => {
      setCopiedId(event.id)
      setTimeout(() => setCopiedId((curr) => (curr === event.id ? null : curr)), 1800)
    })
  }, [])

  return (
    <div className={embedded ? "flex flex-col gap-3" : "flex h-full flex-col"}>
      {!operationId && !embedded && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/60 px-4 py-3 sm:px-6">
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <HistoryIcon width={16} height={16} className="shrink-0 text-primary" />
              <h2 className="text-base font-semibold tracking-tight text-foreground">审计记录</h2>
              <Badge variant="outline" className={target ? "font-mono" : undefined}>
                {target ? `${target.cluster}/${target.instance}` : scope === "global" ? "全站全局" : "本人跨目标"}
              </Badge>
            </div>
          </div>
          <div className="flex items-center gap-2">
            {visibleEvents.length > 0 && (
              <Button size="sm" variant="outline" onClick={() => exportAuditCsv(visibleEvents)}>
                <Download aria-hidden="true" className="size-3.5" />
                导出 CSV
              </Button>
            )}
            <Button onClick={() => load()} disabled={loading} size="sm" className="shrink-0">
              <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
            </Button>
          </div>
        </div>
      )}
      <FilterBar className={embedded ? "flex-col items-stretch gap-2.5 rounded-none border-x-0 border-t-0 bg-transparent px-0 py-2" : "flex-col items-stretch gap-2.5 rounded-none border-x-0 border-t-0 bg-card/30 px-4 py-2.5 sm:px-6"}>
        <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            <Select
              value={scope}
              onChange={(e) => setScope(e.target.value as AuditScope)}
              scale="sm"
              aria-label="审计范围"
            >
              {target && <option value="target">该目标</option>}
              {target && <option value="session">本会话</option>}
              <option value="self">本人跨目标</option>
              {sessionIsAdmin(session) && <option value="global">全局（管理员）</option>}
              <option value="credential">按凭据</option>
              <option value="operation">按操作</option>
            </Select>
            {scope === "credential" && (
              <form
                className="flex w-full flex-wrap items-center gap-2 sm:w-auto"
                onSubmit={(e) => {
                  e.preventDefault()
                  submitCredential()
                }}
              >
                <Input
                  value={credentialInput}
                  onChange={(e) => setCredentialInput(e.target.value)}
                  placeholder="cred_…"
                  spellCheck={false}
                  scale="sm"
                  className="w-full font-mono sm:w-64"
                  aria-label="凭据 ID"
                />
                <Button type="submit" size="sm" disabled={loading}>查询</Button>
              </form>
            )}
            {scope === "operation" && (
              <form className="flex w-full flex-wrap items-center gap-2 sm:w-auto" onSubmit={(e) => {
                e.preventDefault()
                const next = operationInput.trim()
                setOperationInput(next)
                if (next === correlationId) void load()
                else setCorrelationId(next)
              }}>
                <Input
                  aria-label="操作 ID"
                  value={operationInput}
                  onChange={(e) => setOperationInput(e.target.value)}
                  spellCheck={false}
                  scale="sm"
                  className="w-full font-mono sm:w-72"
                  placeholder="输入操作 ID"
                />
                <Button type="submit" size="sm" disabled={loading}>查询</Button>
              </form>
            )}
            <Select
              value={action}
              onChange={(e) => setAction(e.target.value)}
              scale="sm"
              aria-label="审计动作"
            >
              <option value="">全部动作</option>
              {AUDIT_ACTIONS.map((item) => (
                <option key={item} value={item}>
                  {humanizeAuditAction(item)}
                </option>
              ))}
            </Select>
            <Select
              value={status}
              onChange={(e) => setStatus(e.target.value)}
              scale="sm"
              aria-label="审计状态"
            >
              <option value="">全部状态</option>
              {AUDIT_STATUSES.map((item) => (
                <option key={item} value={item}>
                  {humanizeAuditStatus(item)}
                </option>
              ))}
            </Select>
            <Input
              type="search"
              scale="sm"
              value={quickQuery}
              onChange={(e) => setQuickQuery(e.target.value)}
              placeholder="快速过滤摘要、主体、IP、错误…"
              aria-label="快速过滤当前页审计记录"
              className="w-52 sm:w-60"
            />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {scope === "session" && (
              <span className="max-w-44 truncate font-mono text-xs text-muted-foreground" title={sessionId}>
                {sessionId}
              </span>
            )}
            <Button
              type="button"
              size="sm"
              variant={advancedOpen || advancedFilterCount > 0 ? "primary" : "ghost"}
              onClick={() => setAdvancedOpen((prev) => !prev)}
            >
              <SlidersHorizontal aria-hidden="true" className="size-3.5" />
              高级筛选{advancedFilterCount > 0 ? ` (${advancedFilterCount})` : ""}
            </Button>
            {(embedded || operationId) && (
              <Button onClick={() => load()} disabled={loading} size="sm">
                <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
              </Button>
            )}
          </div>
        </div>

        {advancedOpen && (
          <div className="flex w-full flex-wrap items-center gap-2.5 border-t pt-2.5 text-xs text-muted-foreground">
            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault()
                submitSubjectFilters()
              }}
            >
              <Input
                aria-label="操作用户名"
                scale="sm"
                value={usernameInput}
                onChange={(e) => setUsernameInput(e.target.value)}
                placeholder="用户名"
                spellCheck={false}
                className="w-32"
              />
              <Input
                aria-label="来源 IP"
                scale="sm"
                value={clientIpInput}
                onChange={(e) => setClientIpInput(e.target.value)}
                placeholder="来源 IP"
                spellCheck={false}
                className="w-36 font-mono"
              />
              <Input
                aria-label="令牌 ID"
                scale="sm"
                value={tokenIdInput}
                onChange={(e) => setTokenIdInput(e.target.value)}
                placeholder="tok_…"
                spellCheck={false}
                className="w-40 font-mono"
              />
              <Button type="submit" size="sm" disabled={loading}>应用</Button>
              {(usernameFilter || tokenIdFilter || clientIpFilter || usernameInput || tokenIdInput || clientIpInput || since || until) && (
                <Button type="button" size="sm" variant="ghost" disabled={loading} onClick={clearSubjectFilters}>
                  清空
                </Button>
              )}
            </form>
            <label className="flex min-w-0 items-center gap-1.5">
              <span>起</span>
              <Input type="datetime-local" scale="sm" aria-label="开始时间" className="w-auto" value={since} onChange={(e) => setSince(e.target.value)} />
            </label>
            <label className="flex min-w-0 items-center gap-1.5">
              <span>止</span>
              <Input type="datetime-local" scale="sm" aria-label="结束时间" className="w-auto" value={until} onChange={(e) => setUntil(e.target.value)} />
            </label>
            <label className="flex cursor-pointer items-center gap-1.5">
              <Checkbox checked={!hideObserve} onChange={(e) => setHideObserve(!e.target.checked)} />
              <span>显示升级轮询</span>
            </label>
          </div>
        )}
      </FilterBar>

      <div className={embedded ? "min-w-0" : "flex-1 overflow-y-auto p-4 sm:p-6"}>
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            <span>
              {!hint && !error
                ? formatAuditPaginationSummary({ loaded: events.length, pageSize: PAGE_SIZE, hasMore, loading, loadingMore })
                : "普通用户仅查看本人记录；管理员可查看全局。"}
            </span>
            {events.length > 0 && (
              <>
                <Badge variant="success">成功 {stats.ok}</Badge>
                {stats.running > 0 && <Badge variant="warning">进行中 {stats.running}</Badge>}
                {stats.failed > 0 && (
                  <Button
                    type="button"
                    size="sm"
                    variant={onlyErrors ? "danger" : "danger-outline"}
                    onClick={() => setOnlyErrors((prev) => !prev)}
                  >
                    {onlyErrors ? `仅看异常中 (${stats.failed}) · 点击取消` : `异常 / 失败 ${stats.failed}`}
                  </Button>
                )}
              </>
            )}
          </div>
          {!error && !hint && events.length > 0 && hasMore && (
            <Button size="sm" variant="outline" disabled={loading} onClick={() => load(events[events.length - 1].id)}>
              {loadingMore ? "正在加载…" : "加载更早记录"}
            </Button>
          )}
        </div>

        {scope === "credential" && (
          <StatusBanner tone="info" compact className="mb-3">
            按凭据查询覆盖创建、写入版本、激活、授权、验证和吊销；部署时使用凭据、从 Secret 导入记在部署会话下，请按「该目标」或「本会话」查询。
          </StatusBanner>
        )}
        {hint && <p className="mb-3 text-sm text-muted-foreground">{hint}</p>}
        {error && (
          <StatusBanner tone="error" className="mb-3">
            {error}
          </StatusBanner>
        )}
        {loading && !loadingMore && (
          <div role="status" className="mb-3 space-y-2">
            <span className="sr-only">正在查询审计记录…</span>
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-full" />
          </div>
        )}
        {!error && !hint && visibleEvents.length === 0 && !loading && (
          <EmptyState
            icon={<HistoryIcon width={28} height={28} />}
            title={events.length > 0 ? "没有符合过滤条件的记录" : "暂无审计记录"}
            description={events.length > 0 ? "可清空快速搜索关键词或取消「仅看异常」。" : "可切换审计范围或调整动作、状态与时间筛选条件。"}
            action={
              events.length > 0 ? (
                <Button
                  size="sm"
                  onClick={() => {
                    setQuickQuery("")
                    setOnlyErrors(false)
                  }}
                >
                  重置本地过滤
                </Button>
              ) : undefined
            }
          />
        )}

        {visibleEvents.length > 0 && (
          <DataTable<AuditEvent, unknown>
            density="compact"
            stickyHeader
            maxHeightClassName="max-h-[calc(100dvh-18rem)]"
            columnToggle
            data={visibleEvents}
            getRowId={(e) => String(e.id)}
            onRowClick={(e) => setSelectedEvent(e)}
            rowClassName={(e) => (selectedEvent?.id === e.id ? "bg-primary/10" : undefined)}
            toolbarMeta={
              <span>
                当前展示 <strong className="font-mono text-foreground">{visibleEvents.length}</strong> 条审计记录
              </span>
            }
            exportCsv={{
              filename: "doops-audit-events.csv",
              columns: [
                { header: "ID", value: (e) => e.id },
                { header: "时间", value: (e) => e.started_at ?? "" },
                { header: "状态", value: (e) => e.status },
                { header: "动作", value: (e) => e.action },
                { header: "用户", value: (e) => e.username ?? e.user_id ?? "" },
                { header: "来源 IP", value: (e) => e.client_ip ?? "" },
                { header: "目标", value: (e) => (e.cluster && e.instance ? `${e.cluster}/${e.instance}` : "") },
                { header: "摘要", value: (e) => e.command_summary ?? "" },
                { header: "错误", value: (e) => e.error ?? "" },
                {
                  header: "耗时ms",
                  value: (e) => {
                    const s = Date.parse(e.started_at || "")
                    const end = Date.parse(e.ended_at || "")
                    return Number.isFinite(s) && Number.isFinite(end) && end >= s ? end - s : ""
                  },
                },
              ],
            }}
            columns={
              [
                {
                  id: "started_at",
                  accessorFn: (e) => Date.parse(e.started_at || "") || 0,
                  header: ({ column }) => <DataTableColumnHeader column={column} title="时间" />,
                  meta: {
                    headerClassName: "w-36",
                    cellClassName: "whitespace-nowrap align-top font-mono text-xs text-muted-foreground",
                  },
                  cell: ({ row }) => (
                    <>
                      <div>{fmtTime(row.original.started_at)}</div>
                      <div className="text-2xs text-muted-foreground/75">#{row.original.id}</div>
                    </>
                  ),
                },
                {
                  id: "status",
                  accessorKey: "status",
                  header: "状态",
                  meta: {
                    headerClassName: "w-20",
                    cellClassName: "whitespace-nowrap align-top",
                  },
                  cell: ({ row }) => {
                    const e = row.original
                    return (
                      <Badge
                        variant={statusBadgeVariant(e.status)}
                        title={e.status ? `原始状态：${e.status}` : undefined}
                      >
                        {humanizeAuditStatus(e.status)}
                      </Badge>
                    )
                  },
                },
                {
                  id: "action",
                  accessorFn: (e) => humanizeAuditAction(e.action, { commandSummary: e.command_summary }),
                  header: "动作",
                  meta: {
                    headerClassName: "w-32",
                    cellClassName: "align-top",
                  },
                  cell: ({ row }) => {
                    const e = row.original
                    const actionLabel = humanizeAuditAction(e.action, { commandSummary: e.command_summary })
                    return (
                      <Badge
                        variant="outline"
                        className="max-w-36 truncate text-foreground"
                        title={e.action || undefined}
                      >
                        {actionLabel}
                      </Badge>
                    )
                  },
                },
                {
                  id: "summary",
                  header: "操作摘要 / 错误",
                  enableSorting: false,
                  meta: {
                    headerClassName: "min-w-44",
                    cellClassName: "max-w-xs align-top",
                  },
                  cell: ({ row }) => {
                    const e = row.original
                    const humanizedCmd = humanizeAuditCommand(e)
                    return (
                      <>
                        {e.command_summary ? (
                          <div className="line-clamp-2 break-all text-xs text-foreground">
                            {humanizedCmd.isInternal ? (
                              <span className="font-medium">{humanizedCmd.label}</span>
                            ) : (
                              <span className="font-mono">{e.command_summary}</span>
                            )}
                          </div>
                        ) : (
                          <span className="text-xs text-muted-foreground">—</span>
                        )}
                        {e.error && (
                          <div className="mt-1 line-clamp-1 break-all text-2xs font-medium text-destructive">
                            错误：{e.error}
                          </div>
                        )}
                      </>
                    )
                  },
                },
                {
                  id: "actor",
                  accessorFn: (e) => humanizeAuditActor(e.user_id, e.username),
                  header: "执行主体 / IP",
                  meta: {
                    headerClassName: "hidden w-36 md:table-cell",
                    cellClassName: "hidden max-w-36 align-top text-xs md:table-cell",
                  },
                  cell: ({ row }) => {
                    const e = row.original
                    const actorLabel = humanizeAuditActor(e.user_id, e.username)
                    return (
                      <>
                        <DataTableEllipsis
                          maxWidth="xs"
                          title={e.user_id || actorLabel}
                          className="font-medium text-foreground"
                        >
                          {actorLabel}
                        </DataTableEllipsis>
                        <DataTableEllipsis
                          maxWidth="xs"
                          mono
                          title={e.client_ip || "—"}
                          className="text-2xs text-muted-foreground"
                        >
                          {e.client_ip || "—"}
                        </DataTableEllipsis>
                      </>
                    )
                  },
                },
                {
                  id: "target",
                  accessorFn: (e) =>
                    e.cluster || e.instance ? `${e.cluster || "—"}/${e.instance || "—"}` : "",
                  header: "目标",
                  meta: {
                    headerClassName: "hidden w-40 lg:table-cell",
                    cellClassName: "hidden max-w-40 align-top font-mono text-xs text-muted-foreground lg:table-cell",
                  },
                  cell: ({ row }) => {
                    const e = row.original
                    const hasTarget = Boolean(e.cluster || e.instance)
                    const label = hasTarget ? `${e.cluster || "—"}/${e.instance || "—"}` : "—"
                    return (
                      <>
                        <DataTableEllipsis maxWidth="sm" mono title={hasTarget ? label : undefined}>
                          {label}
                        </DataTableEllipsis>
                        {e.session && (
                          <DataTableEllipsis
                            maxWidth="sm"
                            mono
                            title={e.session}
                            className="text-2xs text-muted-foreground/75"
                          >
                            {e.session}
                          </DataTableEllipsis>
                        )}
                      </>
                    )
                  },
                },
                {
                  id: "duration",
                  accessorFn: (e) => {
                    if (!e.started_at || !e.ended_at) return -1
                    const ms = Date.parse(e.ended_at) - Date.parse(e.started_at)
                    return Number.isFinite(ms) ? ms : -1
                  },
                  header: ({ column }) => <DataTableColumnHeader column={column} title="耗时" />,
                  meta: {
                    align: "right",
                    headerClassName: "w-20",
                    cellClassName: "whitespace-nowrap align-top font-mono text-xs text-muted-foreground",
                  },
                  cell: ({ row }) => duration(row.original),
                },
              ] satisfies ColumnDef<AuditEvent, unknown>[]
            }
          />
        )}

        {events.length > 0 && (
          <div className="mt-4 flex justify-center">
            {hasMore ? (
              <Button size="sm" disabled={loading} onClick={() => load(events[events.length - 1].id)}>
                {loadingMore ? "正在加载更早记录…" : "加载更早记录"}
              </Button>
            ) : (
              <p className="text-xs text-muted-foreground">已加载全部 {events.length} 条匹配记录，没有更多数据</p>
            )}
          </div>
        )}
      </div>

      {/* 完整取证详情抽屉 */}
      <Sheet open={Boolean(selectedEvent)} onOpenChange={(open) => { if (!open) setSelectedEvent(null) }}>
        <SheetContent side="right" className="w-full max-w-xl">
          {selectedEvent && (() => {
            const e = selectedEvent
            const humanizedCmd = humanizeAuditCommand(e)
            const actionLabel = humanizeAuditAction(e.action, { commandSummary: e.command_summary })
            const statusLabel = humanizeAuditStatus(e.status)
            const actorLabel = humanizeAuditActor(e.user_id, e.username)
            const hasTarget = Boolean(e.cluster || e.instance)
            return (
              <>
                <SheetHeader>
                  <div className="flex flex-wrap items-center gap-2 pr-8">
                    <Badge variant="outline">{actionLabel}</Badge>
                    <Badge variant={statusBadgeVariant(e.status)}>{statusLabel}</Badge>
                    <span className="font-mono text-xs text-muted-foreground">#{e.id}</span>
                  </div>
                  <SheetTitle className="mt-1 text-base">审计取证详情</SheetTitle>
                  <SheetDescription className="font-mono text-xs">
                    {fmtTime(e.started_at)} · 耗时 {duration(e)}
                  </SheetDescription>
                </SheetHeader>
                <SheetBody className="space-y-4">
                  <div className="grid grid-cols-1 gap-x-4 gap-y-2 rounded-lg bg-muted/25 p-3 text-xs sm:grid-cols-2">
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">执行主体</div>
                      <div className="break-all font-medium text-foreground">
                        {actorLabel}
                        {e.username && e.user_id && e.username !== e.user_id && (
                          <span className="ml-1 font-mono text-2xs text-muted-foreground">({e.user_id})</span>
                        )}
                      </div>
                    </div>
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">来源 IP</div>
                      <div className="break-all font-mono text-foreground">{e.client_ip || "—"}</div>
                    </div>
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">目标</div>
                      <div className="break-all font-mono text-foreground">
                        {hasTarget ? `${e.cluster || "—"}/${e.instance || "—"}` : "—"}
                      </div>
                    </div>
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">令牌</div>
                      <div className="break-all text-foreground">
                        {e.token_name ? (
                          <>
                            <span>{e.token_name}</span>
                            {e.token_id && <span className="ml-1 font-mono text-2xs text-muted-foreground">({e.token_id})</span>}
                          </>
                        ) : (
                          <span className="font-mono">{e.token_id || "—"}</span>
                        )}
                      </div>
                    </div>
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">输入 / 输出流量</div>
                      <div className="font-mono text-foreground">{e.bytes_in ?? 0} / {e.bytes_out ?? 0} B</div>
                    </div>
                    <div className="min-w-0">
                      <div className="text-2xs text-muted-foreground">会话</div>
                      <div className="break-all font-mono text-foreground">{e.session || "—"}</div>
                    </div>
                    {e.correlation_id && (
                      <div className="min-w-0 sm:col-span-2">
                        <div className="text-2xs text-muted-foreground">关联操作 ID</div>
                        <Button
                          type="button"
                          size="sm"
                          variant="link"
                          className="h-auto p-0 font-mono text-xs"
                          onClick={() => {
                            setOperationInput(e.correlation_id!)
                            setCorrelationId(e.correlation_id!)
                            setScope("operation")
                            setSelectedEvent(null)
                          }}
                        >
                          {e.correlation_id}（追踪整条操作链）
                        </Button>
                      </div>
                    )}
                    {e.user_agent && (
                      <div className="min-w-0 sm:col-span-2">
                        <div className="text-2xs text-muted-foreground">客户端 UA</div>
                        <div className="break-all font-mono text-2xs text-muted-foreground">{e.user_agent}</div>
                      </div>
                    )}
                  </div>

                  {e.command_summary && (
                    <div className="space-y-1">
                      <div className="text-xs font-medium text-foreground">操作内容 / 命令摘要</div>
                      <div className="rounded-md bg-muted/30 p-3 text-xs leading-6 text-foreground">
                        {humanizedCmd.isInternal ? (
                          <div className="space-y-1">
                            <div className="font-medium">{humanizedCmd.label}</div>
                            <div className="break-all font-mono text-2xs text-muted-foreground">{humanizedCmd.raw}</div>
                          </div>
                        ) : (
                          <p className="whitespace-pre-wrap break-words font-mono">{e.command_summary}</p>
                        )}
                      </div>
                    </div>
                  )}

                  {e.error && (
                    <StatusBanner tone="error" className="break-words">
                      错误：{e.error}
                    </StatusBanner>
                  )}

                  {e.tail && (
                    <div className="space-y-1">
                      <div className="text-xs font-medium text-foreground">输出尾日志</div>
                      <pre className="max-h-72 overflow-y-auto whitespace-pre-wrap break-words rounded-md bg-muted/35 p-3 font-mono text-xs leading-5 text-foreground/85">
                        {e.tail}
                      </pre>
                    </div>
                  )}
                </SheetBody>
                <SheetFooter>
                  <Button type="button" size="sm" variant="outline" onClick={() => copySelectedJson(e)}>
                    {copiedId === e.id ? (
                      <>
                        <Check aria-hidden="true" className="size-3.5 text-success" />
                        已复制 JSON
                      </>
                    ) : (
                      <>
                        <Copy aria-hidden="true" className="size-3.5" />
                        复制取证 JSON
                      </>
                    )}
                  </Button>
                  <Button type="button" size="sm" variant="ghost" onClick={() => setSelectedEvent(null)}>
                    关闭
                  </Button>
                </SheetFooter>
              </>
            )
          })()}
        </SheetContent>
      </Sheet>
    </div>
  )
}
