"use client"

import { Badge, Button, Checkbox, Input, Select, StatusBanner, Switch, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./ui"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { Session, Target } from "@/lib/client"
import { formatDateTime } from "@/lib/format"
import { randomSession, targetModeLabel } from "@/lib/gateway"
import {
  GRANT_ALL,
  grantInstanceChoices,
  grantScopeOptions,
  grantScopeWarning,
  validateGrantForm,
} from "@/lib/grant-form"
import {
  ACTIVE_INSTANCE_WINDOW_DAYS,
  TOKEN_STATE_LABELS,
  gatewayTime,
  groupInstances,
  groupTokensByUser,
  instanceClusterOptions,
  isTokenGroupCollapsed,
  offlineLabel,
  sortUsersForDisplay,
  summarizeInstanceScope,
  summarizeUsers,
  type TokenState,
} from "@/lib/admin-views"
import {
  listUsers,
  createUser,
  setUserPassword,
  setUserDisabled,
  setUserAdmin,
  deleteUser,
  listGrants,
  createGrant,
  deleteGrant,
  listTokens,
  createToken,
  revokeToken,
  listInstances,
  archiveInstance,
  unarchiveInstance,
  deleteInstance,
  fetchAdminModelPolicy,
  setTargetModelPolicy,
  type AdminUser,
  type AdminGrant,
  type AdminToken,
  type AdminInstance,
  type PlatformModelPolicy,
} from "@/lib/admin"
import { ADMIN_TABS, ADMIN_TAB_GROUPS, type AdminTab } from "@/lib/console-views"
import { buildAdminSearch, parseAdminTab } from "@/lib/console-url"
import { PlatformAssetScope } from "./agent-asset-scope"
import { assetRequest } from "@/lib/assets"
import type { TargetRef } from "@/lib/console-refresh"
import { AdminConfigDispatch } from "./admin-config-dispatch"
import { AdminModelPolicyPanel } from "./admin-model-policy-panel"
import { AgentUpgradePanel } from "./agent-upgrade-panel"
import { AuditPanel } from "./audit-panel"
import { DeployGuideBody } from "./deploy-guide"
import { ProxyRoutesPanel } from "./proxy-routes-panel"
import { SensitiveFilterPanel } from "./sensitive-filter-panel"
import AdminWebhooksPanel from "./admin-webhooks-panel"
import { useAppDialog } from "./app-dialog"
import { RefreshIcon, PlusIcon, TrashIcon, BanIcon, CheckIcon, CopyIcon } from "./icons"


const fmtTime = (v?: string) => formatDateTime(v)

const TOKEN_EXPIRES_OPTIONS = [
  { value: "", label: "永不过期" },
  { value: "24h", label: "24 小时" },
  { value: "168h", label: "7 天" },
  { value: "720h", label: "30 天" },
  { value: "2160h", label: "90 天" },
] as const

export function AdminConsole({
  session,
  defaultTab = "instances",
  activeTab,
  onTabChange,
  targets = [],
  onEnterConsole,
  onOpenCredentials,
}: {
  session: Session
  defaultTab?: AdminTab
  activeTab?: AdminTab
  onTabChange?: (next: AdminTab) => void
  targets?: Target[]
  onEnterConsole?: () => void
  onOpenCredentials?: () => void
}) {
  const controlled = activeTab !== undefined && onTabChange !== undefined
  const [internalTab, setInternalTab] = useState<AdminTab>(() => {
    if (activeTab) return activeTab
    const search = typeof window !== "undefined" ? window.location?.search ?? "" : ""
    return search ? parseAdminTab(search) : defaultTab
  })
  const tab = controlled ? activeTab : internalTab

  // Cross-tab navigation context (e.g. from Instances -> Scope/Upgrade/Grants, Users -> Grants)
  const [scopeTargetKey, setScopeTargetKey] = useState("")
  const [upgradeTargetKey, setUpgradeTargetKey] = useState("")
  const [grantFilterUserId, setGrantFilterUserId] = useState("")
  const [grantFilterCluster, setGrantFilterCluster] = useState("")

  // Standalone mode writes ?tab= to URL; embedded mode delegates to ConsoleShell.
  const changeTab = useCallback((next: AdminTab) => {
    if (controlled) {
      onTabChange(next)
      return
    }
    setInternalTab(next)
    if (typeof window === "undefined" || !window.location || !window.history) return
    const search = buildAdminSearch(window.location.search, next)
    if (search !== window.location.search) {
      window.history.pushState(null, "", `${window.location.pathname}${search}`)
    }
  }, [controlled, onTabChange])

  useEffect(() => {
    if (controlled || typeof window === "undefined" || !window.addEventListener) return
    function onPopState() {
      setInternalTab(parseAdminTab(window.location?.search ?? ""))
    }
    window.addEventListener("popstate", onPopState)
    return () => window.removeEventListener("popstate", onPopState)
  }, [controlled])

  return (
    <div className="flex min-h-0 flex-1 flex-col md:flex-row">
      {/* Narrow viewport switcher */}
      <div className="border-b bg-card/60 px-4 py-2.5 md:hidden">
        <label className="flex items-center gap-2 text-xs text-muted-foreground">
          <span className="shrink-0 font-medium">管理模块</span>
          <Select
            aria-label="平台管理功能"
            scale="sm"
            value={tab}
            onChange={(e) => changeTab(e.target.value as AdminTab)}
            className="flex-1"
          >
            {ADMIN_TAB_GROUPS.map(([groupId, groupLabel]) => (
              <optgroup key={groupId} label={groupLabel}>
                {ADMIN_TABS.filter((item) => item.group === groupId).map((item) => (
                  <option key={item.id} value={item.id}>{item.label}</option>
                ))}
              </optgroup>
            ))}
          </Select>
        </label>
      </div>

      {/* Desktop grouped sub-navigation */}
      <nav
        aria-label="平台管理功能"
        className="hidden w-52 shrink-0 overflow-y-auto border-r bg-card/40 p-3 md:flex md:flex-col md:gap-4"
      >
        {ADMIN_TAB_GROUPS.map(([groupId, groupLabel]) => {
          const items = ADMIN_TABS.filter((item) => item.group === groupId)
          if (!items.length) return null
          return (
            <div key={groupId} className="space-y-1">
              <p className="px-2.5 text-2xs font-semibold tracking-wider text-muted-foreground uppercase">
                {groupLabel}
              </p>
              <div className="flex flex-col gap-0.5">
                {items.map((item) => {
                  const active = item.id === tab
                  return (
                    <button
                      key={item.id}
                      type="button"
                      aria-current={active ? "page" : undefined}
                      onClick={() => changeTab(item.id)}
                      className={`flex w-full items-center rounded-md px-2.5 py-1.5 text-left text-sm transition-colors ${
                        active
                          ? "bg-primary/10 font-medium text-primary"
                          : "text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                      }`}
                    >
                      <span className="truncate">{item.label}</span>
                    </button>
                  )
                })}
              </div>
            </div>
          )
        })}
      </nav>

      <div className="min-h-0 min-w-0 flex-1 overflow-auto">
        {tab === "instances" && (
          <InstancesView
            session={session}
            onOpenScope={(key) => {
              setScopeTargetKey(key)
              changeTab("scope")
            }}
            onOpenGrants={(clusterName) => {
              setGrantFilterUserId("")
              setGrantFilterCluster(clusterName)
              changeTab("grants")
            }}
            onOpenUpgrade={(key) => {
              setUpgradeTargetKey(key)
              changeTab("upgrade")
            }}
            onOpenModelPolicy={() => changeTab("model-policy")}
          />
        )}
        {tab === "scope" && <AdminAssetScope initialTargetKey={scopeTargetKey} />}
        {tab === "onboard" && (
          <div className="min-h-0 flex-1">
            <DeployGuideBody onEnterConsole={onEnterConsole ?? (() => { window.location.assign("/console") })} />
          </div>
        )}
        {tab === "upgrade" && (
          <AdminAgentUpgrade session={session} initialTargetKey={upgradeTargetKey} />
        )}
        {tab === "users" && (
          <UsersView
            session={session}
            onInspectGrants={(uid) => {
              setGrantFilterCluster("")
              setGrantFilterUserId(uid)
              changeTab("grants")
            }}
          />
        )}
        {tab === "grants" && (
          <GrantsView
            session={session}
            initialUserId={grantFilterUserId}
            initialCluster={grantFilterCluster}
          />
        )}
        {tab === "tokens" && <TokensView session={session} />}
        {tab === "model-policy" && (
          <AdminModelPolicyPanel session={session} onOpenCredentials={onOpenCredentials} />
        )}
        {tab === "sensitive" && <SensitiveFilterPanel session={session} />}
        {tab === "config" && <AdminConfigDispatch session={session} />}
        {tab === "proxy" && <ProxyRoutesPanel session={session} />}
        {tab === "webhooks" && <AdminWebhooksPanel session={session} />}
        {tab === "audit" && <AuditPanel session={session} target={null} defaultScope="global" />}
      </div>
    </div>
  )
}

function AdminAssetScope({ initialTargetKey = "" }: { initialTargetKey?: string }) {
  const [targets, setTargets] = useState<TargetRef[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  useEffect(() => {
    let active = true
    assetRequest<{targets: TargetRef[]}>("workspace", undefined, new URLSearchParams({view: "targets"}))
      .then(data => { if (active) setTargets(data.targets) })
      .catch(err => { if (active) setError(err.message) })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [])
  return (
    <section className="p-4">
      <PlatformAssetScope targets={targets} loading={loading} error={error} initialTargetKey={initialTargetKey} />
    </section>
  )
}

function AdminAgentUpgrade({
  session,
  initialTargetKey = "",
}: {
  session: Session
  initialTargetKey?: string
}) {
  const [instances, setInstances] = useState<AdminInstance[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  const [selectedKey, setSelectedKey] = useState(initialTargetKey)
  const sessionIdRef = useRef(randomSession("admin-upgrade"))

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      const list = await listInstances(session)
      setInstances(list)
      setSelectedKey((prev) => {
        if (prev && list.some((i) => `${i.cluster}/${i.instance}` === prev && i.status === "online")) {
          return prev
        }
        if (initialTargetKey && list.some((i) => `${i.cluster}/${i.instance}` === initialTargetKey && i.status === "online")) {
          return initialTargetKey
        }
        const firstOnline = list.find((i) => i.status === "online")
        return firstOnline ? `${firstOnline.cluster}/${firstOnline.instance}` : ""
      })
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取在线实例失败")
    } finally {
      setLoading(false)
    }
  }, [session, initialTargetKey])

  useEffect(() => {
    void load()
  }, [load])

  const onlineInstances = useMemo(
    () => instances.filter((i) => i.status === "online"),
    [instances],
  )
  const activeInstance = onlineInstances.find((i) => `${i.cluster}/${i.instance}` === selectedKey) ?? null
  const activeTarget: Target | null = activeInstance
    ? {
        key: `${activeInstance.cluster}/${activeInstance.instance}`,
        cluster: activeInstance.cluster,
        instance: activeInstance.instance,
        status: "online",
        mode:
          activeInstance.mode === "kubernetes" ||
          activeInstance.mode === "docker" ||
          activeInstance.mode === "linux"
            ? activeInstance.mode
            : undefined,
        kubernetes_available: activeInstance.kubernetes_available,
        sessions: [],
      }
    : null

  return (
    <div>
      <Toolbar
        title="Agent 版本升级"
        desc="选择一台在线 Agent，执行参数预览、预检、受控升级或回滚"
        onRefresh={load}
        loading={loading}
      >
        <Select
          aria-label="选择要升级的在线 Agent"
          value={selectedKey}
          onChange={(e) => setSelectedKey(e.target.value)}
          className="w-64 text-xs"
          disabled={loading || onlineInstances.length === 0}
        >
          {onlineInstances.length === 0 ? (
            <option value="">暂无在线 Agent</option>
          ) : (
            onlineInstances.map((i) => {
              const key = `${i.cluster}/${i.instance}`
              return (
                <option key={key} value={key}>
                  {key}{i.mode ? ` (${targetModeLabel(i.mode)})` : ""}
                </option>
              )
            })
          )}
        </Select>
      </Toolbar>
      <ErrorBar msg={error} />
      {activeTarget ? (
        <AgentUpgradePanel
          key={activeTarget.key}
          session={session}
          target={activeTarget}
          sessionId={sessionIdRef.current}
        />
      ) : !loading ? (
        <p className="p-6 text-sm text-muted-foreground">
          当前没有在线的 Agent 实例；请先接入 Agent 或等待节点上线后再执行升级。
        </p>
      ) : null}
    </div>
  )
}

function Toolbar({
  title,
  desc,
  onRefresh,
  loading,
  children,
}: {
  title: string
  desc?: string
  onRefresh: () => void
  loading: boolean
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/60 px-4 py-3 sm:px-6">
      <div className="min-w-0 flex-1">
        <h2 className="text-base font-semibold tracking-tight text-foreground">{title}</h2>
        {desc ? <p className="text-xs text-muted-foreground">{desc}</p> : null}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-2">
        {children}
        <Button
          onClick={onRefresh}
          disabled={loading}
          size="sm"
        >
          <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
        </Button>
      </div>
    </div>
  )
}

function ErrorBar({ msg }: { msg: string }) {
  if (!msg) return null
  return (
    <StatusBanner tone="error" compact className="mx-4 mt-3">
      {msg}
    </StatusBanner>
  )
}

function StatusDot({ status }: { status: string }) {
  const online = status === "online"
  return (
    <span
      className={`inline-block h-2 w-2 rounded-full ${online ? "bg-success" : "bg-muted-foreground/40"}`}
      aria-hidden
    />
  )
}

/* ============================ 实例 ============================ */
function InstancesView({
  session,
  onOpenScope,
  onOpenGrants,
  onOpenUpgrade,
  onOpenModelPolicy,
}: {
  session: Session
  onOpenScope?: (targetKey: string) => void
  onOpenGrants?: (cluster: string) => void
  onOpenUpgrade?: (targetKey: string) => void
  onOpenModelPolicy?: () => void
}) {
  const [all, setAll] = useState<AdminInstance[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [now, setNow] = useState(() => Date.now())
  const [cluster, setCluster] = useState("")
  const [query, setQuery] = useState("")
  const [showHistory, setShowHistory] = useState(false)
  const [showArchived, setShowArchived] = useState(false)
  const [busyKey, setBusyKey] = useState("")
  const [busyAction, setBusyAction] = useState<"" | "archive" | "delete" | "model">("")
  const [notice, setNotice] = useState("")
  const [modelPolicy, setModelPolicy] = useState<PlatformModelPolicy | null>(null)
  const archiveRef = useRef(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      const [instancesData, policyData] = await Promise.all([
        listInstances(session, { includeHistory: true }),
        fetchAdminModelPolicy(session).catch(() => null),
      ])
      setAll(instancesData)
      if (policyData) setModelPolicy(policyData)
      setNow(Date.now())
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    load()
  }, [load])

  const clusterOptions = useMemo(() => instanceClusterOptions(all), [all])
  const groups = useMemo(() => groupInstances(all, now, cluster), [all, now, cluster])
  const scope = useMemo(() => summarizeInstanceScope(all, now), [all, now])
  const historyKeys = new Set(groups.history.map((r) => `${r.cluster}/${r.instance}`))
  const archivedKeys = new Set(groups.archived.map((r) => `${r.cluster}/${r.instance}`))
  // Default to active rows. Historical and archived records remain discoverable
  // through separate explicit expanders so neither is mistaken for a live target.
  const rawRows = [
    ...groups.active,
    ...(showHistory ? groups.history : []),
    ...(showArchived ? groups.archived : []),
  ]
  const q = query.trim().toLowerCase()
  const rows = q
    ? rawRows.filter((r) =>
        `${r.cluster}/${r.instance} ${r.remote ?? ""} ${r.mode ?? ""}`.toLowerCase().includes(q),
      )
    : rawRows

  async function changeArchive(row: AdminInstance) {
    if (archiveRef.current) return
    archiveRef.current = true
    const key = `${row.cluster}/${row.instance}`
    setBusyKey(key)
    setBusyAction("archive")
    setError("")
    setNotice("")
    try {
      if (row.archived) await unarchiveInstance(session, row)
      else await archiveInstance(session, row)
      await load()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      archiveRef.current = false
      setBusyKey("")
      setBusyAction("")
    }
  }

  async function togglePlatformModel(row: AdminInstance, nextValue: boolean) {
    if (archiveRef.current) return
    archiveRef.current = true
    const key = `${row.cluster}/${row.instance}`
    setBusyKey(key)
    setBusyAction("model")
    setError("")
    setNotice("")
    try {
      const res = await setTargetModelPolicy(session, {
        cluster: row.cluster,
        instance: row.instance,
        use_platform_model: nextValue,
      })
      setModelPolicy((prev) => ({
        ...(prev ?? { shared_credential_id: "", shared_model_configured: false }),
        target_overrides: { ...(prev?.target_overrides ?? {}), [key]: nextValue },
      }))
      setNotice(
        res.sync_error
          ? `${key} 公共模型开关已保存（当前下发同步提示：${res.sync_error}）`
          : `${key} 已${nextValue ? "开启" : "关闭"}使用平台公共模型`,
      )
    } catch (err) {
      setError((err as Error).message)
    } finally {
      archiveRef.current = false
      setBusyKey("")
      setBusyAction("")
    }
  }

  async function removeInstance(row: AdminInstance) {
    if (archiveRef.current) return
    archiveRef.current = true
    const key = `${row.cluster}/${row.instance}`
    setBusyKey(key)
    setBusyAction("delete")
    setError("")
    setNotice("")
    try {
      const res = await deleteInstance(session, row)
      const rem = res?.remaining
      const parts: string[] = []
      if (rem?.active_credential_grants) parts.push(`有效凭据绑定 ${rem.active_credential_grants}`)
      if (rem?.revoking_credential_grants) parts.push(`吊销中凭据绑定 ${rem.revoking_credential_grants}`)
      if (rem?.proxy_routes) parts.push(`代理路由 ${rem.proxy_routes}`)
      if (rem?.user_grants) parts.push(`用户授权 ${rem.user_grants}`)
      setNotice(
        parts.length
          ? `已退役删除离线实例 ${key}（仍有关联引用未自动删除：${parts.join("、")}）`
          : `已退役删除离线实例 ${key}`,
      )
      await load()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      archiveRef.current = false
      setBusyKey("")
      setBusyAction("")
    }
  }

  return (
    <div>
      <Toolbar
        title="Agent 实例"
        desc={`在线 ${scope.online} · ${ACTIVE_INSTANCE_WINDOW_DAYS} 天内离线 ${scope.active - scope.online} · 历史 ${scope.history} · 已归档 ${scope.archived}${modelPolicy?.shared_model_configured && modelPolicy.shared_credential_name ? ` · 公共模型：${modelPolicy.shared_credential_name}` : " · 尚未指定平台公共模型"}`}
        onRefresh={load}
        loading={loading}
      >
        <Input
          type="search"
          scale="sm"
          aria-label="搜索实例"
          placeholder="搜索集群、实例或地址"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="w-48"
        />
        <Select
          aria-label="按集群筛选"
          value={cluster}
          onChange={(e) => setCluster(e.target.value)}
          className="w-52 text-xs"
        >
          <option value="">全部集群（{clusterOptions.length}）</option>
          {clusterOptions.map((option) => (
            <option key={option.name} value={option.name}>
              {option.name}（在线 {option.online}/{option.total}）
            </option>
          ))}
        </Select>
        {onOpenModelPolicy && (
          <Button type="button" size="sm" variant="outline" onClick={onOpenModelPolicy}>
            模型策略
          </Button>
        )}
      </Toolbar>
      <ErrorBar msg={error} />
      {notice && (
        <div className="mx-4 mt-3 rounded-md border border-border bg-muted/40 px-3 py-2 text-xs text-foreground">
          {notice}
        </div>
      )}
      <div className="p-4">
        <Table wrapperClassName="rounded-lg border bg-card">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>状态</TableHead>
              <TableHead>集群</TableHead>
              <TableHead>实例</TableHead>
              <TableHead>形态 / 地址</TableHead>
              <TableHead>公共模型</TableHead>
              <TableHead>活动/排队</TableHead>
              <TableHead>最后心跳</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((r) => {
              const rowKey = `${r.cluster}/${r.instance}`
              const useSharedModel = modelPolicy?.target_overrides?.[rowKey] ?? true
              return (
              <TableRow
                key={rowKey}
                className={`${historyKeys.has(rowKey) ? "opacity-60" : ""} ${archivedKeys.has(rowKey) ? "bg-muted/40 opacity-60" : ""}`}
              >
                <TableCell>
                  <span className="flex items-center gap-2">
                    <StatusDot status={r.status} />
                    <span className="whitespace-nowrap text-xs text-muted-foreground">
                      {r.archived ? "已归档" : r.status === "online" ? (r.busy ? "忙碌" : "在线") : offlineLabel(r, now)}
                    </span>
                  </span>
                </TableCell>
                <TableCell className="font-mono text-xs text-muted-foreground">{r.cluster}</TableCell>
                <TableCell className="font-medium text-foreground">{r.instance}</TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  <div className="flex flex-col gap-0.5">
                    {r.mode ? <Badge variant="outline" className="w-fit">{targetModeLabel(r.mode)}</Badge> : null}
                    <span className="font-mono">{r.remote || "—"}</span>
                  </div>
                </TableCell>
                <TableCell>
                  <label className="inline-flex items-center gap-2 text-xs text-muted-foreground">
                    <Switch
                      aria-label={`${rowKey} 使用平台公共模型`}
                      checked={useSharedModel}
                      disabled={!!busyKey || r.archived || Boolean(session.demo)}
                      onCheckedChange={(checked) => void togglePlatformModel(r, checked)}
                    />
                    <span className="whitespace-nowrap">{useSharedModel ? "使用公共" : "仅自带/专属"}</span>
                  </label>
                </TableCell>
                <TableCell className="text-xs">
                  <span className="text-primary">{r.active_ops}</span>
                  <span className="text-muted-foreground"> / {r.queued_ops}</span>
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">{fmtTime(r.last_seen)}</TableCell>
                <TableCell className="text-right">
                  <div className="flex flex-wrap items-center justify-end gap-1.5">
                    {!r.archived && onOpenScope && (
                      <Button type="button" size="sm" variant="ghost" onClick={() => onOpenScope(rowKey)}>
                        资产范围
                      </Button>
                    )}
                    {!r.archived && onOpenGrants && (
                      <Button type="button" size="sm" variant="ghost" onClick={() => onOpenGrants(r.cluster)}>
                        授权
                      </Button>
                    )}
                    {r.status === "online" && onOpenUpgrade && (
                      <Button type="button" size="sm" variant="outline" onClick={() => onOpenUpgrade(rowKey)}>
                        升级
                      </Button>
                    )}
                    {r.status !== "online" && (
                      <>
                        <Button
                          type="button"
                          size="sm"
                          onClick={() => changeArchive(r)}
                          disabled={!!busyKey}
                        >
                          {busyKey === rowKey && busyAction === "archive" ? "处理中…" : r.archived ? "取消归档" : "归档"}
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="danger-outline"
                          onClick={() => removeInstance(r)}
                          disabled={!!busyKey}
                        >
                          {busyKey === rowKey && busyAction === "delete" ? "处理中…" : "退役删除"}
                        </Button>
                      </>
                    )}
                  </div>
                </TableCell>
              </TableRow>
              )
            })}
            {!rows.length && !loading && (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={8} className="py-8 text-center text-sm text-muted-foreground">
                  {groups.history.length || groups.archived.length
                    ? `没有在线或 ${ACTIVE_INSTANCE_WINDOW_DAYS} 天内离线的实例；历史和已归档实例默认折叠`
                    : cluster
                      ? "该集群暂无注册实例"
                      : "暂无注册实例"}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
        <div className="mt-2 flex flex-wrap gap-1">
          {groups.history.length > 0 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-expanded={showHistory}
              onClick={() => setShowHistory((v) => !v)}
            >
              <span aria-hidden>{showHistory ? "▾" : "▸"}</span>
              {showHistory ? "收起" : "展开"}历史实例（{groups.history.length}）
              <span className="text-muted-foreground/70">
                · 离线超过 {ACTIVE_INSTANCE_WINDOW_DAYS} 天或没有心跳记录
              </span>
            </Button>
          )}
          {groups.archived.length > 0 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-expanded={showArchived}
              onClick={() => setShowArchived((v) => !v)}
            >
              <span aria-hidden>{showArchived ? "▾" : "▸"}</span>
              {showArchived ? "收起" : "显示"}已归档实例（{groups.archived.length}）
            </Button>
          )}
        </div>
      </div>
    </div>
  )
}

/* ============================ 用户 ============================ */
function UsersView({
  session,
  onInspectGrants,
}: {
  session: Session
  onInspectGrants?: (userId: string) => void
}) {
  const [rows, setRows] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [showCreate, setShowCreate] = useState(false)
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const [admin, setAdmin] = useState(false)
  const [busy, setBusy] = useState(false)
  const [busyUserId, setBusyUserId] = useState("")
  const [busyAction, setBusyAction] = useState<"" | "toggle" | "role" | "delete">("")
  const actionRef = useRef(false)
  const { prompt, confirm, dialog } = useAppDialog()

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      setRows(await listUsers(session))
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    load()
  }, [load])

  async function submit() {
    if (!name.trim() || !password.trim()) return
    setBusy(true)
    setError("")
    try {
      await createUser(session, { name: name.trim(), password, admin })
      setName("")
      setPassword("")
      setAdmin(false)
      setShowCreate(false)
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function toggleDisabled(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    setBusyUserId(u.id)
    setBusyAction("toggle")
    setError("")
    try {
      await setUserDisabled(session, { user_id: u.id, disabled: !u.disabled })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function toggleAdminRole(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    try {
      const nextAdmin = !u.is_admin
      const ok = await confirm({
        title: nextAdmin ? "授予平台管理员角色" : "取消平台管理员角色",
        message: nextAdmin
          ? `确定将用户「${u.name}」设为平台管理员吗？该用户将获得全部平台管理、用户授权与全局审计权限。`
          : `确定取消用户「${u.name}」的平台管理员角色吗？取消后仅保留其显式授权的 Agent 目标访问权。`,
        confirmLabel: nextAdmin ? "确认授予" : "确认取消",
        danger: !nextAdmin,
      })
      if (!ok) return
      setBusyUserId(u.id)
      setBusyAction("role")
      setError("")
      await setUserAdmin(session, { user_id: u.id, is_admin: nextAdmin })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function removeUser(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    try {
      const ok = await confirm({
        title: "删除用户",
        message: `确定永久删除用户「${u.name}」吗？该用户的令牌与目标授权将一并清理，历史审计记录会保留；若该用户仍持有未吊销凭据或关联资源，删除会被拒绝。`,
        confirmLabel: "确认删除",
        danger: true,
      })
      if (!ok) return
      setBusyUserId(u.id)
      setBusyAction("delete")
      setError("")
      await deleteUser(session, { user_id: u.id })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function resetPassword(u: AdminUser) {
    if (actionRef.current) return
    const pw = await prompt({
      title: "设置新密码",
      message: `为用户「${u.name}」设置新密码。`,
      label: "新密码",
      inputType: "password",
      confirmLabel: "保存",
    })
    if (!pw || actionRef.current) return
    actionRef.current = true
    setError("")
    try {
      await setUserPassword(session, { user_id: u.id, password: pw })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
    }
  }

  const userSummary = useMemo(() => summarizeUsers(rows), [rows])
  // 已停用用户排到最后并淡化显示。
  const displayRows = useMemo(() => sortUsersForDisplay(rows), [rows])

  return (
    <div>
      <Toolbar
        title={`用户（共 ${userSummary.total} · admin ${userSummary.admins}${userSummary.disabled ? ` · 已停用 ${userSummary.disabled}` : ""}）`}
        onRefresh={load}
        loading={loading}
      >
        <Button
          onClick={() => setShowCreate((v) => !v)}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 新建用户
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />

      {showCreate && (
        <div data-assist-scope="" className="mx-4 mt-3 flex flex-wrap items-end gap-3 rounded-lg border bg-muted/40 p-3">
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            用户名
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              className="w-40"
              placeholder="ops-wang"
            />
          </label>
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            初始密码
            <Input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="w-40"
              placeholder="••••••••"
            />
          </label>
          <label className="flex items-center gap-1.5 py-2 text-xs text-foreground">
            <Checkbox checked={admin} onChange={(e) => setAdmin(e.target.checked)} />
            授予 admin
          </label>
          <Button
            onClick={submit}
            disabled={busy || !name.trim() || !password.trim()}
            variant="primary" size="sm"
          >
            {busy ? "创建中…" : "创建"}
          </Button>
        </div>
      )}

      <div className="p-4">
        <Table wrapperClassName="rounded-lg border bg-card">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>用户名</TableHead>
              <TableHead>角色</TableHead>
              <TableHead>授权数</TableHead>
              <TableHead>状态</TableHead>
              <TableHead>创建时间</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {displayRows.map((u) => {
              const isSelf = Boolean(
                (session.userId && session.userId === u.id) ||
                (!session.userId && session.username && session.username === u.name),
              )
              const isLastActiveAdmin = u.is_admin && !u.disabled && userSummary.admins <= 1
              const disableBlocked = !u.disabled && (isSelf || isLastActiveAdmin)
              const demoteBlocked = u.is_admin && (isSelf || isLastActiveAdmin)
              const deleteBlocked = isSelf || isLastActiveAdmin
              const rowToggling = busyUserId === u.id && busyAction === "toggle"
              const rowRoleBusy = busyUserId === u.id && busyAction === "role"
              const rowDeleting = busyUserId === u.id && busyAction === "delete"
              return (
                <TableRow key={u.id} className={u.disabled ? "opacity-50" : ""}>
                  <TableCell className="font-medium text-foreground">
                    <span className="inline-flex items-center gap-1.5">
                      <span>{u.name}</span>
                      {isSelf && <Badge variant="outline">当前账号</Badge>}
                    </span>
                  </TableCell>
                  <TableCell>
                    {u.is_admin ? (
                      <Badge variant="primary">admin</Badge>
                    ) : (
                      <span className="text-xs text-muted-foreground">user</span>
                    )}
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {onInspectGrants ? (
                      <button
                        type="button"
                        onClick={() => onInspectGrants(u.id)}
                        className="font-mono text-primary underline-offset-4 hover:underline"
                        title={`查看「${u.name}」的授权明细`}
                      >
                        {u.grant_count}
                      </button>
                    ) : (
                      u.grant_count
                    )}
                  </TableCell>
                  <TableCell>
                    <Badge variant={u.disabled ? "danger" : "success"}>
                      {u.disabled ? "已停用" : "正常"}
                    </Badge>
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">{fmtTime(u.created_at)}</TableCell>
                  <TableCell>
                    <div className="flex items-center justify-end gap-1.5">
                      <Button
                        type="button"
                        onClick={() => toggleAdminRole(u)}
                        disabled={!!busyUserId || demoteBlocked}
                        title={
                          u.is_admin && isSelf
                            ? "不能取消当前登录账号的管理员角色"
                            : u.is_admin && isLastActiveAdmin
                              ? "不能取消最后一位活跃管理员的角色"
                              : undefined
                        }
                        size="sm"
                      >
                        {rowRoleBusy ? "处理中…" : u.is_admin ? "撤管理员" : "设管理员"}
                      </Button>
                      <Button
                        type="button"
                        onClick={() => resetPassword(u)}
                        disabled={!!busyUserId}
                        size="sm"
                      >
                        改密码
                      </Button>
                      <Button
                        type="button"
                        onClick={() => toggleDisabled(u)}
                        disabled={!!busyUserId || disableBlocked}
                        title={
                          !u.disabled && isSelf
                            ? "不能停用当前登录账号"
                            : !u.disabled && isLastActiveAdmin
                              ? "不能停用最后一位活跃管理员"
                              : undefined
                        }
                        size="sm"
                        variant={u.disabled ? "default" : "danger-outline"}
                        className={u.disabled ? "text-success" : undefined}
                      >
                        {rowToggling ? (
                          "处理中…"
                        ) : u.disabled ? (
                          <>
                            <CheckIcon width={12} height={12} /> 启用
                          </>
                        ) : (
                          <>
                            <BanIcon width={12} height={12} /> 停用
                          </>
                        )}
                      </Button>
                      <Button
                        type="button"
                        onClick={() => removeUser(u)}
                        disabled={!!busyUserId || deleteBlocked}
                        title={
                          isSelf
                            ? "不能删除当前登录账号"
                            : isLastActiveAdmin
                              ? "不能删除最后一位活跃管理员"
                              : undefined
                        }
                        size="sm"
                        variant="danger-outline"
                      >
                        {rowDeleting ? (
                          "处理中…"
                        ) : (
                          <>
                            <TrashIcon width={12} height={12} /> 删除
                          </>
                        )}
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              )
            })}
            {!rows.length && !loading && (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={6} className="py-8 text-center text-sm text-muted-foreground">
                  暂无用户
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </div>
      {dialog}
    </div>
  )
}

/* ============================ 权限 ============================ */
function GrantsView({
  session,
  initialUserId = "",
  initialCluster = "",
}: {
  session: Session
  initialUserId?: string
  initialCluster?: string
}) {
  const [grants, setGrants] = useState<AdminGrant[]>([])
  const [users, setUsers] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [showCreate, setShowCreate] = useState(false)
  const [userId, setUserId] = useState(initialUserId)
  // 集群和实例默认不选；Gateway 会把空值存成 "*"，所以未选择时不允许提交。
  const [cluster, setCluster] = useState(initialCluster)
  const [instance, setInstance] = useState("")
  const [filterUserId, setFilterUserId] = useState(initialUserId)
  const [filterCluster, setFilterCluster] = useState(initialCluster)
  const [instances, setInstances] = useState<AdminInstance[]>([])
  const [instancesError, setInstancesError] = useState("")
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)

  useEffect(() => {
    setFilterUserId(initialUserId)
    if (initialUserId) setUserId(initialUserId)
  }, [initialUserId])

  useEffect(() => {
    setFilterCluster(initialCluster)
    if (initialCluster) setCluster(initialCluster)
  }, [initialCluster])

  const filteredGrants = useMemo(
    () =>
      grants.filter((g) => {
        if (filterUserId && g.user_id !== filterUserId) return false
        if (filterCluster && g.cluster !== filterCluster && g.cluster !== GRANT_ALL) return false
        return true
      }),
    [grants, filterUserId, filterCluster],
  )

  const scope = useMemo(() => grantScopeOptions(instances), [instances])
  const instanceChoices = grantInstanceChoices(scope, cluster)
  const validation = validateGrantForm({ userId, cluster, instance }, scope)
  const scopeWarning = grantScopeWarning(cluster, instance)

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    setInstancesError("")
    try {
      const [g, u, i] = await Promise.all([
        listGrants(session),
        listUsers(session),
        listInstances(session, { includeHistory: true }).catch((e: Error) => {
          setInstancesError(`查询实例列表失败：${e.message}`)
          return [] as AdminInstance[]
        }),
      ])
      setGrants(g)
      setUsers(u)
      setInstances(i)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    load()
  }, [load])

  function selectCluster(next: string) {
    setCluster(next)
    setInstance(next === GRANT_ALL ? GRANT_ALL : "")
  }

  async function submit() {
    if (busyRef.current) return
    const checked = validateGrantForm({ userId, cluster, instance }, scope)
    if (!checked.ok) {
      setError(checked.error)
      return
    }
    busyRef.current = true
    setBusy(true)
    setError("")
    try {
      await createGrant(session, checked.body)
      setShowCreate(false)
      setCluster("")
      setInstance("")
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function remove(id: number) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    try {
      await deleteGrant(session, id)
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  return (
    <div>
      <Toolbar
        title="权限"
        desc={`授权：用户 × 集群/实例（显示 ${filteredGrants.length} / 共 ${grants.length} 条）`}
        onRefresh={load}
        loading={loading}
      >
        <Select
          aria-label="按用户筛选授权"
          value={filterUserId}
          onChange={(e) => setFilterUserId(e.target.value)}
          className="w-40 text-xs"
        >
          <option value="">全部用户</option>
          {users.map((u) => (
            <option key={u.id} value={u.id}>{u.name}</option>
          ))}
        </Select>
        <Select
          aria-label="按集群筛选授权"
          value={filterCluster}
          onChange={(e) => setFilterCluster(e.target.value)}
          className="w-40 text-xs"
        >
          <option value="">全部集群</option>
          {scope.map((item) => (
            <option key={item.name} value={item.name}>{item.name}</option>
          ))}
        </Select>
        <Button
          onClick={() => setShowCreate((v) => !v)}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 新建授权
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />

      {showCreate && (
        <div data-assist-scope="" className="mx-4 mt-3 flex flex-col gap-3 rounded-lg border bg-muted/40 p-3">
          <div className="flex flex-wrap items-end gap-3">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              用户
              <Select value={userId} onChange={(e) => setUserId(e.target.value)} className="w-44">
                <option value="">选择用户…</option>
                {users.map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.name}
                  </option>
                ))}
              </Select>
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              集群
              <Select aria-label="集群" value={cluster} onChange={(e) => selectCluster(e.target.value)} className="w-44">
                <option value="">选择集群…</option>
                {scope.map((item) => (
                  <option key={item.name} value={item.name}>
                    {item.name}
                  </option>
                ))}
                <option value={GRANT_ALL}>全部集群（*）</option>
              </Select>
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              实例
              <Select
                aria-label="实例"
                value={instance}
                onChange={(e) => setInstance(e.target.value)}
                disabled={!cluster || cluster === GRANT_ALL}
                className="w-44 disabled:opacity-60"
              >
                {cluster === GRANT_ALL ? (
                  <option value={GRANT_ALL}>全部实例（*）</option>
                ) : (
                  <>
                    <option value="">{cluster ? "选择实例…" : "先选择集群"}</option>
                    {instanceChoices.map((name) => (
                      <option key={name} value={name}>
                        {name}
                      </option>
                    ))}
                    {cluster && <option value={GRANT_ALL}>该集群全部实例（*）</option>}
                  </>
                )}
              </Select>
            </label>
          </div>
          {instancesError && <p className="text-xs text-destructive">{instancesError}</p>}
          {!instancesError && !loading && scope.length === 0 && (
            <p className="text-xs text-muted-foreground">Gateway 还没有登记过实例，Agent 接入后才能按集群/实例授权。</p>
          )}
          {scopeWarning && (
            <p role="alert" className="rounded-md bg-warning/15 px-2.5 py-2 text-xs text-warning">
              {scopeWarning}
            </p>
          )}
          <p className="text-xs text-muted-foreground">
            授权后用户可使用该 target 的全部运维能力（含 Agent 升级）和它绑定的凭据；平台管理员和凭据管理不随 grant 下发。
          </p>
          <div>
            <Button
              onClick={submit}
              disabled={busy || !validation.ok}
              variant="primary" size="sm"
            >
              {busy ? "授权中…" : "授权"}
            </Button>
          </div>
        </div>
      )}

      <div className="p-4">
        <Table wrapperClassName="rounded-lg border bg-card">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>用户</TableHead>
              <TableHead>集群</TableHead>
              <TableHead>实例</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {filteredGrants.map((g) => (
              <TableRow key={g.id}>
                <TableCell className="font-medium text-foreground">{g.user_name || g.user_id}</TableCell>
                <TableCell className="font-mono text-xs text-muted-foreground">{g.cluster}</TableCell>
                <TableCell className="font-mono text-xs text-muted-foreground">{g.instance}</TableCell>
                <TableCell>
                  <div className="flex justify-end">
                    <Button
                      onClick={() => remove(g.id)}
                      disabled={busy}
                      size="sm"
                      variant="danger-outline"
                    >
                      <TrashIcon width={12} height={12} /> 删除
                    </Button>
                  </div>
                </TableCell>
              </TableRow>
            ))}
            {!filteredGrants.length && !loading && (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4} className="py-8 text-center text-sm text-muted-foreground">
                  {grants.length ? "没有符合当前筛选条件的授权" : "暂无授权"}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}

/* ============================ 令牌 ============================ */
function TokensView({ session }: { session: Session }) {
  const [rows, setRows] = useState<AdminToken[]>([])
  const [users, setUsers] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [showCreate, setShowCreate] = useState(false)
  const [userName, setUserName] = useState("")
  const [name, setName] = useState("")
  const [expires, setExpires] = useState("720h")
  const [query, setQuery] = useState("")
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  const [created, setCreated] = useState("")
  const [showRevoked, setShowRevoked] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  const [toggled, setToggled] = useState<ReadonlySet<string>>(() => new Set())

  const filteredRows = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return rows
    return rows.filter((t) =>
      `${t.user_name ?? ""} ${t.name ?? ""} ${t.prefix ?? ""} ${t.last_used_ip ?? ""}`.toLowerCase().includes(q),
    )
  }, [rows, query])

  const groups = useMemo(
    () => groupTokensByUser(filteredRows, users, { now, showRevoked }),
    [filteredRows, users, now, showRevoked],
  )
  const revokedTotal = rows.filter((t) => t.revoked).length

  function toggleGroup(key: string) {
    setToggled((current) => {
      const next = new Set(current)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      const [t, u] = await Promise.all([listTokens(session), listUsers(session)])
      setRows(t)
      setUsers(u)
      setNow(Date.now())
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    load()
  }, [load])

  async function submit() {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    setCreated("")
    try {
      const res = await createToken(session, {
        user: userName,
        name: name.trim() || undefined,
        expires: expires || undefined,
      })
      setCreated(res.token)
      setName("")
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function revoke(id: string) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    try {
      await revokeToken(session, id)
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  return (
    <div>
      <Toolbar
        title="令牌"
        desc={`用户访问令牌 · ${groups.length} 个用户 · 共 ${rows.length} 个，已撤销 ${revokedTotal} 个`}
        onRefresh={load}
        loading={loading}
      >
        <Input
          type="search"
          scale="sm"
          aria-label="搜索令牌"
          placeholder="搜索用户、备注或前缀"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="w-44"
        />
        <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <Checkbox checked={showRevoked} onChange={(e) => setShowRevoked(e.target.checked)} />
          显示已撤销（{revokedTotal}）
        </label>
        <Button
          onClick={() => {
            setShowCreate((v) => !v)
            setCreated("")
          }}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 签发令牌
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />

      {showCreate && (
        <div data-assist-scope="" className="mx-4 mt-3 flex flex-col gap-3 rounded-lg border bg-muted/40 p-3">
          <div className="flex flex-wrap items-end gap-3">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              所属用户
              <Select value={userName} onChange={(e) => setUserName(e.target.value)} className="w-40">
                <option value="">选择用户…</option>
                {users.map((u) => (
                  <option key={u.id} value={u.name}>
                    {u.name}
                  </option>
                ))}
              </Select>
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              备注名
              <Input value={name} onChange={(e) => setName(e.target.value)} className="w-36" placeholder="可选" />
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              有效期
              <Select aria-label="令牌有效期" value={expires} onChange={(e) => setExpires(e.target.value)} className="w-32">
                {TOKEN_EXPIRES_OPTIONS.map((opt) => (
                  <option key={opt.value || "never"} value={opt.value}>{opt.label}</option>
                ))}
              </Select>
            </label>
            <Button
              onClick={submit}
              disabled={busy || !userName}
              variant="primary" size="sm"
            >
              {busy ? "签发中…" : "签发"}
            </Button>
          </div>
          {created && (
            <div className="flex items-center gap-2 rounded-md bg-success/10 p-2.5">
              <span className="text-xs text-muted-foreground">请立即复制（仅显示一次）：</span>
              <code className="flex-1 truncate font-mono text-xs text-foreground">{created}</code>
              <Button
                onClick={() => navigator.clipboard?.writeText(created)}
                size="sm"
              >
                <CopyIcon width={12} height={12} /> 复制
              </Button>
            </div>
          )}
        </div>
      )}

      <div className="p-4">
        <Table wrapperClassName="rounded-lg border bg-card">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>备注名</TableHead>
              <TableHead>前缀</TableHead>
              <TableHead>状态</TableHead>
              <TableHead>创建时间</TableHead>
              <TableHead>最近使用</TableHead>
              <TableHead>过期时间</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          {groups.map((group) => {
            const collapsed = isTokenGroupCollapsed(group, toggled)
            return (
              <TableBody key={group.key || "unknown"}>
                <TableRow className={`bg-muted/40 ${group.userDisabled ? "opacity-60" : ""}`}>
                  <TableCell colSpan={7} className="py-2">
                    <button
                      type="button"
                      aria-expanded={!collapsed}
                      onClick={() => toggleGroup(group.key)}
                      className="flex w-full items-center gap-2 text-left text-xs"
                    >
                      <span aria-hidden className="text-muted-foreground">{collapsed ? "▸" : "▾"}</span>
                      <span className="font-medium text-foreground">{group.userName}</span>
                      {group.userDisabled && <span className="text-warning">用户已停用</span>}
                      <span className="text-muted-foreground">
                        令牌 {group.total} 个 · 可用 {group.usable}
                        {group.revoked > 0 ? ` · 已撤销 ${group.revoked}` : ""}
                      </span>
                    </button>
                  </TableCell>
                </TableRow>
                {!collapsed &&
                  group.rows.map(({ token: t, state }) => (
                    <TableRow key={t.id} className={state === "active" ? "" : "opacity-70"}>
                      <TableCell className="pl-8 text-xs text-foreground">
                        {t.name || "—"}
                        {t.id === session.tokenId && <span className="ml-2 text-primary">当前登录</span>}
                      </TableCell>
                      <TableCell className="font-mono text-xs text-muted-foreground">{t.prefix}…</TableCell>
                      <TableCell>
                        <span className={`whitespace-nowrap text-xs ${TOKEN_STATE_TONE[state]}`}>
                          {TOKEN_STATE_LABELS[state]}
                        </span>
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">{fmtTime(t.created_at)}</TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {gatewayTime(t.last_used_at) === null && !t.last_used_ip ? (
                          "未使用"
                        ) : (
                          <div className="flex flex-col gap-0.5">
                            <span>{gatewayTime(t.last_used_at) === null ? "—" : fmtTime(t.last_used_at)}</span>
                            {t.last_used_ip && <span className="font-mono text-2xs text-muted-foreground">{t.last_used_ip}</span>}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {gatewayTime(t.expires_at) === null ? "不过期" : fmtTime(t.expires_at)}
                      </TableCell>
                      <TableCell>
                        <div className="flex justify-end">
                          {!t.revoked && (
                            <Button
                              onClick={() => revoke(t.id)}
                              disabled={busy}
                              size="sm"
                              variant="danger-outline"
                            >
                              <BanIcon width={12} height={12} /> 撤销
                            </Button>
                          )}
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
              </TableBody>
            )
          })}
          {!groups.length && !loading && (
            <TableBody>
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={7} className="py-8 text-center text-sm text-muted-foreground">
                  {rows.length ? "没有未撤销的令牌，已撤销令牌已隐藏" : "暂无令牌"}
                </TableCell>
              </TableRow>
            </TableBody>
          )}
        </Table>
      </div>
    </div>
  )
}

const TOKEN_STATE_TONE: Record<TokenState, string> = {
  active: "text-success",
  revoked: "text-destructive",
  user_disabled: "text-warning",
  user_missing: "text-warning",
  expired: "text-muted-foreground",
}
