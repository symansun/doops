"use client"

import {
  Badge,
  Button,
  Checkbox,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  Input,
  Modal,
  Select,
  StatusBanner,
} from "../ui"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { Session } from "@/lib/core/client"
import { formatDateTime } from "@/lib/core/format"
import {
  listProxyRoutes,
  setProxyRoute,
  deleteProxyRoute,
  listInstances,
  type ProxyRoute,
  type AdminInstance,
} from "@/lib/admin/admin"
import {
  EMPTY_PROXY_ROUTE_FORM,
  describeProxyRouteError,
  planProxyRouteDelete,
  planProxyRouteSave,
  proxyRouteForm,
  proxyRouteListState,
  proxyRouteSavedNotice,
  proxyRouteTargetStatus,
  proxyRouteTargetWarning,
  type ProxyRouteErrorView,
  type ProxyRouteForm,
  type ProxyRouteTargetStatus,
} from "@/lib/deploy/proxy-routes"
import { RefreshIcon, PlusIcon, TrashIcon, BanIcon, CheckIcon } from "../shared/icons"

const fmtTime = (v?: string) => formatDateTime(v)

const TARGET_BADGE: Partial<Record<ProxyRouteTargetStatus, string>> = {
  offline: "离线",
  unregistered: "未注册",
}

// 网站代理路由：对应 CLI `doops admin proxy list/set/delete`，仅平台管理员可用。
export function ProxyRoutesPanel({ session }: { session: Session }) {
  const [rows, setRows] = useState<ProxyRoute[]>([])
  // null 表示实例列表不可用，此时不提示目标状态。
  const [instances, setInstances] = useState<AdminInstance[] | null>(null)
  const [loaded, setLoaded] = useState(false)
  const [loading, setLoading] = useState(false)
  const [failed, setFailed] = useState(false)
  const [blocked, setBlocked] = useState<ProxyRouteErrorView | null>(null)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [form, setForm] = useState<ProxyRouteForm | null>(null)
  // 打开编辑时的路由快照；保存时拿它和最新列表做三方合并。
  const [base, setBase] = useState<ProxyRoute | null>(null)
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  // 只采用最后一次列表请求的结果，避免慢的旧响应覆盖新数据。
  const seq = useRef(0)

  const showError = useCallback((view: ProxyRouteErrorView) => {
    if (view.kind === "error") setError(view.message)
    else setBlocked(view)
  }, [])

  // 读最新列表并刷新表格，失败返回 null。suffix 非空表示为修改操作取数，失败时总是提示。
  const fetchRoutes = useCallback(
    async (suffix = ""): Promise<ProxyRoute[] | null> => {
      const id = ++seq.current
      try {
        const latest = await listProxyRoutes(session)
        if (id === seq.current) {
          setRows(latest)
          setLoaded(true)
          setFailed(false)
          setBlocked(null)
        }
        return latest
      } catch (e) {
        if (id === seq.current || suffix) {
          if (id === seq.current) setFailed(true)
          const view = describeProxyRouteError(e, "load")
          showError(suffix && view.kind === "error" ? { ...view, message: view.message + suffix } : view)
        }
        return null
      }
    },
    [session, showError],
  )

  const load = useCallback(async () => {
    setLoading(true)
    try {
      await fetchRoutes()
    } finally {
      setLoading(false)
    }
    // 实例列表只用于目标提示，失败不影响路由管理。
    listInstances(session).then(setInstances, () => setInstances(null))
  }, [session, fetchRoutes])

  useEffect(() => {
    load()
  }, [load])

  function patch(change: Partial<ProxyRouteForm>) {
    setForm((f) => (f ? { ...f, ...change } : f))
  }

  function closeForm() {
    setForm(null)
    setBase(null)
  }

  // 保存前重读列表：请求不带 updated_at 时 Gateway 不做版本校验，要在这里查重复域名和并发修改。
  async function save(next: ProxyRouteForm, from: ProxyRoute | null): Promise<boolean> {
    if (busyRef.current) return false
    busyRef.current = true
    setBusy(true)
    setError("")
    setNotice("")
    try {
      const latest = await fetchRoutes("；本次修改未保存")
      if (!latest) return false
      const plan = planProxyRouteSave(next, from, latest)
      if (!plan.ok) {
        if (plan.reason === "conflict") {
          setBase(plan.latest)
          setForm(plan.form)
        }
        setError(plan.error)
        return false
      }
      if (plan.unchanged) {
        setNotice("没有需要保存的修改（最新数据已是这些值）")
        return true
      }
      const saved = await setProxyRoute(session, plan.body)
      setNotice(proxyRouteSavedNotice(saved))
      await fetchRoutes()
      return true
    } catch (e) {
      const view = describeProxyRouteError(e, "save")
      showError(view)
      if (view.reload) await fetchRoutes()
      return false
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function submit() {
    if (form && (await save(form, base))) closeForm()
  }

  async function toggle(route: ProxyRoute) {
    await save({ ...proxyRouteForm(route), enabled: !route.enabled }, route)
  }

  // 删除前检查最新列表，避免按过期的域名删掉已修改的路由。
  async function remove(route: ProxyRoute) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    setNotice("")
    try {
      const latest = await fetchRoutes("；未执行删除")
      if (!latest) return
      const plan = planProxyRouteDelete(route, latest)
      if (!plan.ok) {
        setError(plan.error)
        return
      }
      const target = plan.value
      await deleteProxyRoute(session, target.id)
      if (form?.id === target.id) closeForm()
      setNotice(`已删除域名 ${target.host} 的代理路由`)
      await fetchRoutes()
    } catch (e) {
      const view = describeProxyRouteError(e, "delete")
      showError(view)
      if (view.reload) await fetchRoutes()
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  const [routeQuery, setRouteQuery] = useState("")
  const [routeStatusFilter, setRouteStatusFilter] = useState<"all" | "enabled" | "disabled">("all")
  const [selectedRouteIds, setSelectedRouteIds] = useState<string[]>([])
  const [batchRouteBusy, setBatchRouteBusy] = useState(false)

  const filteredRoutes = useMemo(() => {
    const q = routeQuery.trim().toLowerCase()
    return rows.filter((r) => {
      if (routeStatusFilter === "enabled" && !r.enabled) return false
      if (routeStatusFilter === "disabled" && r.enabled) return false
      if (q && !`${r.host} ${r.cluster}/${r.instance} ${r.upstream} ${r.id}`.toLowerCase().includes(q)) return false
      return true
    })
  }, [rows, routeQuery, routeStatusFilter])

  async function batchToggleRoutes(ids: string[], enabled: boolean) {
    if (batchRouteBusy || !ids.length) return
    setBatchRouteBusy(true)
    setError("")
    setNotice("")
    let ok = 0
    const failed: string[] = []
    try {
      for (const id of ids) {
        const target = rows.find((r) => r.id === id)
        if (!target || target.enabled === enabled) continue
        try {
          await setProxyRoute(session, { ...proxyRouteForm(target), enabled })
          ok++
        } catch (e) {
          failed.push(`${target.host}: ${(e as Error).message}`)
        }
      }
      setSelectedRouteIds([])
      await fetchRoutes()
      if (failed.length) setError(`已处理 ${ok} 条路由，失败 ${failed.length} 条：${failed.slice(0, 3).join("；")}`)
      else setNotice(`已批量${enabled ? "启用" : "停用"} ${ok} 条代理路由。`)
    } finally {
      setBatchRouteBusy(false)
    }
  }

  const listState = proxyRouteListState({ loading, loaded, failed, count: rows.length })
  const targetKey = form ? `${form.cluster}/${form.instance}` : ""
  const knownTarget = (instances || []).some((i) => `${i.cluster}/${i.instance}` === targetKey)
  const targetWarning = form ? proxyRouteTargetWarning(form, proxyRouteTargetStatus(form, instances)) : ""

  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/50 px-4 py-3">
        <div>
          <h2 className="text-sm font-semibold text-foreground">代理路由</h2>
          <p className="text-xs text-muted-foreground">
            把公网域名经 Gateway 转发到指定 target 的上游地址；上游主机需在该 Agent 的 proxy.allowedHosts 中放行
          </p>
        </div>
        <div className="flex items-center gap-2">
          {!blocked && (
            <Button
              onClick={() => {
                setError("")
                setNotice("")
                if (form && !form.id) closeForm()
                else {
                  setBase(null)
                  setForm({ ...EMPTY_PROXY_ROUTE_FORM })
                }
              }}
              disabled={busy}
              variant="primary"
              size="sm"
            >
              <PlusIcon width={14} height={14} /> 新建路由
            </Button>
          )}
          <Button
            onClick={() => {
              setError("")
              setNotice("")
              load()
            }}
            disabled={loading || busy}
            size="sm"
          >
            <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
          </Button>
        </div>
      </div>

      {error && (
        <StatusBanner tone="error" compact className="mx-4 mt-3">
          {error}
        </StatusBanner>
      )}
      {notice && !blocked && (
        <StatusBanner tone="success" compact className="mx-4 mt-3">
          {notice}
        </StatusBanner>
      )}

      {blocked ? (
        <div className="mx-4 mt-6 rounded-lg border bg-muted/40 px-4 py-8 text-center text-sm text-muted-foreground">
          {blocked.message}
        </div>
      ) : (
        <>
          {form && (
            <Modal
              open={Boolean(form)}
              onClose={closeForm}
              title={form.id ? `编辑代理路由` : "新建代理路由"}
              size="lg"
            >
              <div className="flex flex-col gap-3">
                <div className="grid gap-3 sm:grid-cols-2">
                  <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                    域名
                    <Input
                      value={form.host}
                      onChange={(e) => patch({ host: e.target.value })}
                      placeholder="app.example.com"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                    上游地址
                    <Input
                      value={form.upstream}
                      onChange={(e) => patch({ upstream: e.target.value })}
                      placeholder="http://127.0.0.1:8080"
                    />
                  </label>
                  {instances && instances.length > 0 && (
                    <label className="flex flex-col gap-1 text-xs text-muted-foreground sm:col-span-2">
                      快速选择已注册节点
                      <Select
                        value={knownTarget ? targetKey : ""}
                        onChange={(e) => {
                          const [cluster, ...rest] = e.target.value.split("/")
                          if (e.target.value) patch({ cluster, instance: rest.join("/") })
                        }}
                      >
                        <option value="">手动填写集群与实例…</option>
                        {instances.map((i) => (
                          <option key={`${i.cluster}/${i.instance}`} value={`${i.cluster}/${i.instance}`}>
                            {i.cluster}/{i.instance}
                            {i.status === "online" ? "" : "（离线）"}
                          </option>
                        ))}
                      </Select>
                    </label>
                  )}
                  <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                    集群
                    <Input
                      value={form.cluster}
                      onChange={(e) => patch({ cluster: e.target.value })}
                      placeholder="prod-cn"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                    实例
                    <Input
                      value={form.instance}
                      onChange={(e) => patch({ instance: e.target.value })}
                      placeholder="web-01"
                    />
                  </label>
                </div>
                <label className="flex items-center gap-1.5 text-xs text-foreground">
                  <Checkbox
                    checked={form.enabled}
                    onChange={(e) => patch({ enabled: e.target.checked })}
                  />
                  保存后启用此路由
                </label>
                {targetWarning && <p className="text-xs text-warning">{targetWarning}</p>}
                <p className="text-xs text-muted-foreground">
                  域名只填主机名，不带协议、端口和路径；上游是该 Agent 所在网络可访问的 http(s) 地址，不能带账号密码、查询参数或锚点。
                </p>
                <div className="flex justify-end gap-2 border-t pt-3">
                  <Button
                    onClick={closeForm}
                    disabled={busy}
                    size="sm"
                  >
                    取消
                  </Button>
                  <Button
                    onClick={submit}
                    disabled={busy}
                    variant="primary"
                    size="sm"
                  >
                    {busy ? "保存中…" : "保存"}
                  </Button>
                </div>
              </div>
            </Modal>
          )}

          <div className="space-y-3 p-4">
            <div className="flex flex-wrap items-center gap-2">
              <Select
                scale="sm"
                aria-label="按路由状态筛选"
                value={routeStatusFilter}
                onChange={(e) => setRouteStatusFilter(e.target.value as "all" | "enabled" | "disabled")}
                className="w-32 text-xs"
              >
                <option value="all">全部状态</option>
                <option value="enabled">已启用</option>
                <option value="disabled">已停用</option>
              </Select>
              <Input
                type="search"
                scale="sm"
                aria-label="搜索代理路由"
                placeholder="搜索域名、目标或上游"
                value={routeQuery}
                onChange={(e) => setRouteQuery(e.target.value)}
                className="w-56"
              />
            </div>
            <DataTable<ProxyRoute, unknown>
              density="compact"
              paginate
              initialPageSize={20}
              stickyHeader
              maxHeightClassName="max-h-[calc(100dvh-18rem)]"
              columnToggle
              data={listState === "rows" ? filteredRoutes : []}
              getRowId={(r) => r.id}
              selectedIds={selectedRouteIds}
              onSelectedIdsChange={setSelectedRouteIds}
              selectionUnit="条路由"
              exportCsv={{
                filename: "doops-proxy-routes.csv",
                columns: [
                  { header: "域名", value: (r) => r.host },
                  { header: "集群", value: (r) => r.cluster },
                  { header: "实例", value: (r) => r.instance },
                  { header: "上游", value: (r) => r.upstream },
                  { header: "状态", value: (r) => (r.enabled ? "已启用" : "已停用") },
                ],
              }}
              batchBar={({ selectedIds: ids }) => (
                <>
                  <Button size="sm" className="h-7 px-2 text-xs" disabled={batchRouteBusy} onClick={() => void batchToggleRoutes(ids, true)}>
                    批量启用
                  </Button>
                  <Button size="sm" className="h-7 px-2 text-xs" disabled={batchRouteBusy} onClick={() => void batchToggleRoutes(ids, false)}>
                    批量停用
                  </Button>
                </>
              )}
              empty={
                listState === "loading"
                  ? "加载中…"
                  : listState === "error"
                    ? "未能加载代理路由，请点击刷新重试"
                    : "暂无代理路由"
              }
              columns={[
                {
                  id: "host",
                  accessorKey: "host",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="域名" />,
                  cell: ({ row }) => (
                    <>
                      <div className="font-medium text-foreground">{row.original.host}</div>
                      <div className="font-mono text-2xs text-muted-foreground">{row.original.id}</div>
                    </>
                  ),
                },
                {
                  id: "target",
                  accessorFn: (r) => `${r.cluster}/${r.instance}`,
                  header: "目标",
                  meta: { cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
                  cell: ({ row }) => {
                    const r = row.original
                    const badge = TARGET_BADGE[proxyRouteTargetStatus(r, instances)]
                    return (
                      <>
                        {r.cluster}/{r.instance}
                        {badge && <Badge variant="warning" className="ml-1.5 font-sans">{badge}</Badge>}
                      </>
                    )
                  },
                },
                {
                  id: "upstream",
                  accessorKey: "upstream",
                  header: "上游",
                  meta: { cellClassName: "font-mono text-xs text-muted-foreground" },
                  cell: ({ row }) => (
                    <DataTableEllipsis maxWidth="md" mono title={row.original.upstream}>
                      {row.original.upstream}
                    </DataTableEllipsis>
                  ),
                },
                {
                  id: "enabled",
                  accessorFn: (r) => (r.enabled ? 1 : 0),
                  header: "状态",
                  meta: { cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => (
                    <Badge variant={row.original.enabled ? "success" : "default"}>
                      {row.original.enabled ? "启用" : "已停用"}
                    </Badge>
                  ),
                },
                {
                  id: "updated_at",
                  accessorKey: "updated_at",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="更新时间" />,
                  meta: { cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
                  cell: ({ row }) => fmtTime(row.original.updated_at),
                },
                {
                  id: "actions",
                  header: "操作",
                  enableSorting: false,
                  meta: { align: "right", sticky: "right" },
                  cell: ({ row }) => {
                    const r = row.original
                    return (
                      <DataTableRowActions
                        primary={[
                          {
                            key: "edit",
                            label: "编辑",
                            disabled: busy,
                            onClick: () => {
                              setError("")
                              setNotice("")
                              setBase(r)
                              setForm(proxyRouteForm(r))
                            },
                          },
                        ]}
                        items={[
                          {
                            key: "toggle",
                            label: r.enabled ? "停用" : "启用",
                            disabled: busy,
                            icon: r.enabled ? <BanIcon width={12} height={12} /> : <CheckIcon width={12} height={12} />,
                            onClick: () => toggle(r),
                          },
                          {
                            key: "delete",
                            label: "删除",
                            destructive: true,
                            separatorBefore: true,
                            disabled: busy,
                            icon: <TrashIcon width={12} height={12} />,
                            onClick: () => remove(r),
                          },
                        ]}
                      />
                    )
                  },
                },
              ]}
            />
          </div>
        </>
      )}
    </div>
  )
}
