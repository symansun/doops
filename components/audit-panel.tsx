"use client"

import { useCallback, useEffect, useRef, useState } from "react"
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
import { Badge, Button, Card, Checkbox, EmptyState, FilterBar, Input, Select, Skeleton, StatusBanner } from "./ui"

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

export function AuditPanel({
  session,
  target,
  sessionId,
  operationId = "",
  embedded = false,
}: {
  session: Session
  target: Target
  sessionId: string
  operationId?: string
  embedded?: boolean
}) {
  const [events, setEvents] = useState<AuditEvent[]>([])
  const [loading, setLoading] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState("")
  const [scope, setScope] = useState<AuditScope>(operationId ? "operation" : "target")
  const [action, setAction] = useState("")
  const [status, setStatus] = useState("")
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
  }, [session, target.cluster, target.instance, sessionId, scope, action, status, credentialId, correlationId, usernameFilter, tokenIdFilter, clientIpFilter, since, until, hideObserve])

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
  }

  useEffect(() => {
    load()
    return () => { requestId.current += 1 }
  }, [load])

  return (
    <div className={embedded ? "flex flex-col gap-3" : "flex h-full flex-col"}>
      {!operationId && !embedded && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/60 px-4 py-3 sm:px-6">
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <HistoryIcon width={16} height={16} className="shrink-0 text-primary" />
              <h2 className="text-base font-semibold tracking-tight text-foreground">审计记录</h2>
              <Badge variant="outline" className="font-mono">{target.cluster}/{target.instance}</Badge>
            </div>
            <p className="mt-0.5 text-xs text-muted-foreground">
              追溯登录认证、命令执行、AI 操作、凭据变更与巡检运行的完整来源 IP、令牌与耗时回执。
            </p>
          </div>
          <Button onClick={() => load()} disabled={loading} size="sm" className="shrink-0">
            <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
          </Button>
        </div>
      )}
      <FilterBar className={embedded ? "justify-between gap-3 rounded-none border-x-0 border-t-0 bg-transparent px-0 py-2" : "justify-between gap-3 rounded-none border-x-0 border-t-0 bg-card/30 px-4 py-2.5 sm:px-6"}>
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Select
            value={scope}
            onChange={(e) => setScope(e.target.value as AuditScope)}
            scale="sm"
            aria-label="审计范围"
          >
            <option value="target">该目标</option>
            <option value="session">本会话</option>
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
                className="w-full font-mono sm:w-72"
                aria-label="凭据 ID"
              />
              <Button
                type="submit"
                disabled={loading}
              >
                查询
              </Button>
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
              <Input aria-label="操作 ID" value={operationInput} onChange={(e) => setOperationInput(e.target.value)} spellCheck={false}
                className="w-full font-mono sm:w-80" placeholder="upgrade_operation_id" />
              <Button type="submit" disabled={loading}>查询</Button>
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
                {humanizeAuditAction(item)} ({item})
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
                {humanizeAuditStatus(item)} ({item})
              </option>
            ))}
          </Select>
        </div>
        <div className="flex items-center gap-2">
          {scope === "session" && (
            <span className="break-all font-mono text-sm text-foreground">{sessionId}</span>
          )}
          {operationId && (
            <Button
              onClick={() => load()}
              disabled={loading}
              size="sm"
            >
              <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
            </Button>
          )}
        </div>
        <div className="flex w-full flex-wrap items-center gap-3 text-sm text-muted-foreground">
          <form
            className="flex flex-wrap items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault()
              submitSubjectFilters()
            }}
          >
            <Input
              aria-label="操作用户名"
              value={usernameInput}
              onChange={(e) => setUsernameInput(e.target.value)}
              placeholder="用户名"
              spellCheck={false}
              className="w-36"
            />
            <Input
              aria-label="来源 IP"
              value={clientIpInput}
              onChange={(e) => setClientIpInput(e.target.value)}
              placeholder="来源 IP"
              spellCheck={false}
              className="w-40 font-mono"
            />
            <Input
              aria-label="令牌 ID"
              value={tokenIdInput}
              onChange={(e) => setTokenIdInput(e.target.value)}
              placeholder="tok_…"
              spellCheck={false}
              className="w-44 font-mono"
            />
            <Button type="submit" size="sm" disabled={loading}>筛选</Button>
            {(usernameFilter || tokenIdFilter || clientIpFilter || usernameInput || tokenIdInput || clientIpInput) && (
              <Button type="button" size="sm" variant="ghost" disabled={loading} onClick={clearSubjectFilters}>
                清空
              </Button>
            )}
          </form>
          <label className="flex min-w-0 flex-wrap items-center gap-2">开始时间<Input type="datetime-local" aria-label="开始时间" value={since} onChange={(e) => setSince(e.target.value)} /></label>
          <label className="flex min-w-0 flex-wrap items-center gap-2">结束时间<Input type="datetime-local" aria-label="结束时间" value={until} onChange={(e) => setUntil(e.target.value)} /></label>
          <label className="flex items-center gap-2"><Checkbox checked={!hideObserve} onChange={(e) => setHideObserve(!e.target.checked)} />显示升级进行中的轮询</label>
        </div>
      </FilterBar>

      <div className={embedded ? "min-w-0" : "flex-1 overflow-y-auto p-4 sm:p-6"}>
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="max-w-4xl text-sm leading-6 text-muted-foreground">
            普通用户仅查看本人记录；管理员可查看全局，凭据审计另按授权范围可见。
            {!hint && !error && (
              <> {formatAuditPaginationSummary({ loaded: events.length, pageSize: PAGE_SIZE, hasMore, loading, loadingMore })}</>
            )}
            {scope === "credential" && " 按凭据查询覆盖创建、写入版本、激活、授权、验证和吊销；部署时使用凭据、从 Secret 导入记在部署会话下，请按「该目标」或「本会话」查询。"}
          </p>
          {!error && !hint && events.length > 0 && hasMore && (
            <Button size="sm" disabled={loading} onClick={() => load(events[events.length - 1].id)}>
              {loadingMore ? "正在加载…" : "加载更早记录"}
            </Button>
          )}
        </div>
        {hint && <p className="mb-3 text-sm text-muted-foreground">{hint}</p>}
        {error && (
          <StatusBanner tone="error" className="mb-3">
            {error}
          </StatusBanner>
        )}
        {loading && !loadingMore && (
          <div role="status" className="mb-3 space-y-2">
            <span className="sr-only">正在查询审计记录…</span>
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        )}
        {!error && !hint && events.length === 0 && !loading && (
          <EmptyState
            icon={<HistoryIcon width={28} height={28} />}
            title="暂无审计记录"
            description="可切换审计范围或调整动作、状态与时间筛选条件。"
          />
        )}
        <ul className="flex flex-col gap-2">
          {events.map((e) => {
            const humanizedCmd = humanizeAuditCommand(e)
            const actionLabel = humanizeAuditAction(e.action, { commandSummary: e.command_summary })
            const statusLabel = humanizeAuditStatus(e.status)
            const actorLabel = humanizeAuditActor(e.user_id, e.username)
            const hasTarget = Boolean(e.cluster || e.instance)
            return (
              <Card as="li" key={e.id} className="min-w-0 p-4">
                <div className="flex flex-wrap items-center gap-2.5">
                  <Badge className="px-2 py-1 text-xs text-foreground" title={e.action || undefined}>
                    {actionLabel}
                  </Badge>
                  <Badge
                    variant={
                      e.status === "success"
                        ? "success"
                        : ["running", "executing", "accepted", "observing"].includes(e.status || "")
                          ? "warning"
                          : "danger"
                    }
                    className="px-2 py-1 text-xs"
                    title={e.status ? `原始状态：${e.status}` : undefined}
                  >
                    {statusLabel}
                  </Badge>
                  <span className="ml-auto text-sm text-muted-foreground">
                    {fmtTime(e.started_at)}
                  </span>
                </div>
                <div className="mt-3 grid min-w-0 gap-x-5 gap-y-1.5 text-sm leading-6 text-muted-foreground sm:grid-cols-2">
                  <span className="break-all"><strong className="font-medium text-foreground/80">审计 ID</strong> <span className="font-mono">{e.id}</span></span>
                  <span><strong className="font-medium text-foreground/80">耗时</strong> {duration(e)}</span>
                  <span className="break-all"><strong className="font-medium text-foreground/80">输入 / 输出</strong> {e.bytes_in ?? 0} / {e.bytes_out ?? 0} B</span>
                  {e.correlation_id && (
                    <button className="min-w-0 break-all text-left font-mono text-primary underline underline-offset-2" onClick={() => {
                      setOperationInput(e.correlation_id!)
                      setCorrelationId(e.correlation_id!)
                      setScope("operation")
                    }} title="查询本操作的审计记录">操作 {e.correlation_id}</button>
                  )}
                  <span className="min-w-0 break-all" title={e.user_id || undefined}>
                    <strong className="font-medium text-foreground/80">执行主体</strong> {actorLabel}
                    {e.username && e.user_id && e.username !== e.user_id && (
                      <span className="ml-1.5 font-mono text-xs text-muted-foreground">({e.user_id})</span>
                    )}
                  </span>
                  <span className="min-w-0 break-all">
                    <strong className="font-medium text-foreground/80">令牌</strong>{" "}
                    {e.token_name ? (
                      <>
                        <span>{e.token_name}</span>
                        {e.token_id && <span className="ml-1.5 font-mono text-xs text-muted-foreground">({e.token_id})</span>}
                      </>
                    ) : (
                      <span className="font-mono">{e.token_id || "—"}</span>
                    )}
                  </span>
                  <span className="min-w-0 break-all">
                    <strong className="font-medium text-foreground/80">来源 IP</strong>{" "}
                    <span className="font-mono">{e.client_ip || "—"}</span>
                  </span>
                  <span className="min-w-0 break-all">
                    <strong className="font-medium text-foreground/80">目标</strong>{" "}
                    <span className="font-mono">{hasTarget ? `${e.cluster || "—"}/${e.instance || "—"}` : "—"}</span>
                  </span>
                  {e.session && <span className="min-w-0 break-all font-mono"><strong className="font-sans font-medium text-foreground/80">会话</strong> {e.session}</span>}
                  {e.user_agent && (
                    <span className="min-w-0 break-all sm:col-span-2">
                      <strong className="font-medium text-foreground/80">客户端 UA</strong>{" "}
                      <span className="font-mono text-xs">{e.user_agent}</span>
                    </span>
                  )}
                </div>
                {e.command_summary && (
                  <div className="mt-3 rounded-md bg-muted/25 px-3 py-2.5 text-xs leading-6 text-foreground">
                    {humanizedCmd.isInternal ? (
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="font-medium">{humanizedCmd.label}</span>
                        <span className="font-mono text-2xs text-muted-foreground">{humanizedCmd.raw}</span>
                      </div>
                    ) : (
                      <p className="break-words font-mono">{e.command_summary}</p>
                    )}
                  </div>
                )}
                {e.error && (
                  <StatusBanner tone="error" className="mt-3 break-words">错误：{e.error}</StatusBanner>
                )}
                {e.tail && (
                  <pre className="mt-3 max-h-48 overflow-y-auto whitespace-pre-wrap break-words rounded-md bg-muted/35 p-3 font-mono text-xs leading-6 text-foreground/85">
                    {e.tail}
                  </pre>
                )}
              </Card>
            )
          })}
        </ul>
        {events.length > 0 && (
          <div className="mt-4 flex justify-center">
            {hasMore ? (
              <Button disabled={loading} onClick={() => load(events[events.length - 1].id)}>
                {loadingMore ? "正在加载更早记录…" : "加载更早记录"}
              </Button>
            ) : (
              <p className="text-sm text-muted-foreground">已加载全部 {events.length} 条匹配记录，没有更多数据</p>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
