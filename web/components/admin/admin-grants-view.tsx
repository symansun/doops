"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  createGrant,
  deleteGrant,
  listGrants,
  listInstances,
  listUsers,
  type AdminGrant,
  type AdminInstance,
  type AdminUser,
} from "@/lib/admin/admin"
import { canJumpToTargetResources, matchesGrantFilter } from "@/lib/admin/authorization-links"
import type { Session } from "@/lib/core/client"
import {
  GRANT_ALL,
  grantInstanceChoices,
  grantScopeOptions,
  grantScopeWarning,
  validateGrantForm,
} from "@/lib/admin/grant-form"
import { ErrorBar, Toolbar } from "./admin-shared"
import { PlusIcon, TrashIcon } from "../shared/icons"
import {
  Button,
  DataTable,
  DataTableColumnHeader,
  DataTableRowActions,
  Select,
  type DataTableRowAction,
} from "../ui"

export function GrantsView({
  session,
  initialUserId = "",
  initialCluster = "",
  initialInstance = "",
  autoOpenCreate = false,
  contextNonce = 0,
  onOpenTargetCredentials,
  onOpenTargetSkills,
  onOpenK8sRBAC,
}: {
  session: Session
  initialUserId?: string
  initialCluster?: string
  initialInstance?: string
  autoOpenCreate?: boolean
  contextNonce?: number
  onOpenTargetCredentials?: (targetKey: string) => void
  onOpenTargetSkills?: (targetKey: string) => void
  onOpenK8sRBAC?: (targetKey: string) => void
}) {
  const [grants, setGrants] = useState<AdminGrant[]>([])
  const [users, setUsers] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [showCreate, setShowCreate] = useState(autoOpenCreate)
  const [userId, setUserId] = useState(initialUserId)
  // 集群和实例默认不选；Gateway 会把空值存成 "*"，所以未选择时不允许提交。
  const [cluster, setCluster] = useState(initialCluster)
  const [instance, setInstance] = useState(initialInstance)
  const [filterUserId, setFilterUserId] = useState(initialUserId)
  const [filterCluster, setFilterCluster] = useState(initialCluster)
  const [filterInstance, setFilterInstance] = useState(initialInstance)
  const [instances, setInstances] = useState<AdminInstance[]>([])
  const [instancesError, setInstancesError] = useState("")
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)

  useEffect(() => {
    setFilterUserId(initialUserId)
    setUserId(initialUserId)
    setFilterCluster(initialCluster)
    setCluster(initialCluster)
    setFilterInstance(initialInstance)
    setInstance(initialInstance)
    if (autoOpenCreate) setShowCreate(true)
  }, [initialUserId, initialCluster, initialInstance, autoOpenCreate, contextNonce])

  const filteredGrants = useMemo(
    () =>
      grants.filter((g) =>
        matchesGrantFilter(g, {
          userId: filterUserId,
          cluster: filterCluster,
          instance: filterInstance,
        }),
      ),
    [grants, filterUserId, filterCluster, filterInstance],
  )

  const scope = useMemo(() => grantScopeOptions(instances), [instances])
  const instanceChoices = grantInstanceChoices(scope, cluster)
  const filterInstanceChoices = grantInstanceChoices(scope, filterCluster)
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

  const [selectedGrantIds, setSelectedGrantIds] = useState<string[]>([])
  const [batchGrantBusy, setBatchGrantBusy] = useState(false)

  async function batchRemoveGrants(ids: string[]) {
    if (batchGrantBusy || !ids.length) return
    setBatchGrantBusy(true)
    setError("")
    let ok = 0
    const failed: string[] = []
    try {
      for (const rawId of ids) {
        const id = Number(rawId)
        if (!Number.isFinite(id)) continue
        try {
          await deleteGrant(session, id)
          ok++
        } catch (e) {
          failed.push(`#${rawId}: ${(e as Error).message}`)
        }
      }
      setSelectedGrantIds([])
      await load()
      if (failed.length) setError(`已撤销 ${ok} 条授权，失败 ${failed.length} 条：${failed.slice(0, 3).join("；")}`)
    } finally {
      setBatchGrantBusy(false)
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
          onChange={(e) => {
            setFilterCluster(e.target.value)
            setFilterInstance("")
          }}
          className="w-40 text-xs"
        >
          <option value="">全部集群</option>
          {scope.map((item) => (
            <option key={item.name} value={item.name}>{item.name}</option>
          ))}
        </Select>
        <Select
          aria-label="按实例筛选授权"
          value={filterInstance}
          onChange={(e) => setFilterInstance(e.target.value)}
          disabled={!filterCluster}
          className="w-40 text-xs disabled:opacity-60"
        >
          <option value="">{filterCluster ? "全部实例" : "先选集群"}</option>
          {filterInstanceChoices.map((inst) => (
            <option key={inst} value={inst}>{inst}</option>
          ))}
        </Select>
        {(filterUserId || filterCluster || filterInstance) && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => {
              setFilterUserId("")
              setFilterCluster("")
              setFilterInstance("")
            }}
          >
            清空筛选
          </Button>
        )}
        <Button
          onClick={() => setShowCreate((v) => !v)}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 新建授权
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />

      {showCreate && (
        <div className="mx-4 mt-3 flex flex-col gap-3 rounded-lg border bg-muted/40 p-3">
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
            授权后用户可使用该目标的常规运维能力（含 Agent 升级）、已挂载的 target_member 插件/技能与已激活凭据（不暴露明文）；平台管理、凭据管理与安全中心等 platform_admin 能力不随目标授权下发。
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
        <DataTable<AdminGrant, unknown>
          density="compact"
          paginate
          initialPageSize={20}
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-18rem)]"
          columnToggle
          data={filteredGrants}
          getRowId={(g) => String(g.id)}
          selectedIds={selectedGrantIds}
          onSelectedIdsChange={setSelectedGrantIds}
          selectionUnit="条授权"
          exportCsv={{
            filename: "doops-grants.csv",
            columns: [
              { header: "用户", value: (g) => g.user_name ?? g.user_id },
              { header: "集群", value: (g) => g.cluster },
              { header: "实例", value: (g) => g.instance },
              { header: "创建时间", value: (g) => g.created_at ?? "" },
            ],
          }}
          batchBar={({ selectedIds: ids }) => (
            <Button size="sm" variant="danger" className="h-7 px-2 text-xs" disabled={batchGrantBusy} onClick={() => void batchRemoveGrants(ids)}>
              批量撤销
            </Button>
          )}
          empty={loading ? "加载中…" : grants.length ? "没有符合当前筛选条件的授权" : "暂无授权"}
          columns={[
            {
              id: "user",
              accessorFn: (g) => g.user_name || g.user_id,
              header: ({ column }) => <DataTableColumnHeader column={column} title="用户" />,
              meta: { cellClassName: "font-medium text-foreground whitespace-nowrap" },
            },
            {
              id: "cluster",
              accessorKey: "cluster",
              header: ({ column }) => <DataTableColumnHeader column={column} title="集群" />,
              meta: { cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
            },
            {
              id: "instance",
              accessorKey: "instance",
              header: ({ column }) => <DataTableColumnHeader column={column} title="实例" />,
              meta: { cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
            },
            {
              id: "actions",
              header: "操作",
              enableSorting: false,
              meta: { align: "right", sticky: "right" },
              cell: ({ row }) => {
                const g = row.original
                const targetKey = canJumpToTargetResources(g) ? `${g.cluster}/${g.instance}` : ""
                const overflow: DataTableRowAction[] = []
                if (targetKey && onOpenTargetCredentials) {
                  overflow.push({
                    key: "credentials",
                    label: "已绑凭据",
                    onClick: () => onOpenTargetCredentials(targetKey),
                  })
                }
                if (targetKey && onOpenTargetSkills) {
                  overflow.push({
                    key: "skills",
                    label: "已挂插件",
                    onClick: () => onOpenTargetSkills(targetKey),
                  })
                }
                if (targetKey && onOpenK8sRBAC) {
                  overflow.push({
                    key: "k8s-rbac",
                    label: "K8s 权限",
                    onClick: () => onOpenK8sRBAC(targetKey),
                  })
                }
                return (
                  <DataTableRowActions
                    primary={[
                      {
                        key: "delete",
                        label: "删除",
                        variant: "danger-outline",
                        disabled: busy,
                        icon: <TrashIcon width={12} height={12} />,
                        onClick: () => remove(g.id),
                      },
                    ]}
                    items={overflow}
                  />
                )
              },
            },
          ]}
        />
      </div>
    </div>
  )
}
