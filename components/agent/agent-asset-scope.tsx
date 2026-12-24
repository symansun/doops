"use client"

import { useEffect, useMemo, useState } from "react"
import { assetGet, assetPost } from "@/lib/assets/assets"
import { type Session, type Target } from "@/lib/core/client"
import type { TargetRef } from "@/lib/console/console-refresh"
import { filterWorkspaceAssets, resourceKindLabel, type WorkspaceAssetRow } from "@/lib/assets/target-manifest"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  EmptyState,
  Input,
  PageHeader,
  Select,
  Skeleton,
  StatusBanner,
  type ColumnDef,
} from "../ui"

export function WorkspaceScopeSection({ target, manage, allowManageToggle = false }: {
  target: TargetRef
  manage: boolean
  allowManageToggle?: boolean
}) {
  const [editing, setEditing] = useState(manage)
  const effectiveManage = manage || editing
  const [assets, setAssets] = useState<WorkspaceAssetRow[] | null>(null)
  const [error, setError] = useState("")
  const [busy, setBusy] = useState(false)
  const [revision, setRevision] = useState(0)
  const [kindFilter, setKindFilter] = useState("all")
  const [stateFilter, setStateFilter] = useState("all")
  const [query, setQuery] = useState("")
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [notice, setNotice] = useState("")

  useEffect(() => {
    let active = true
    const params = new URLSearchParams({ cluster: target.cluster, instance: target.instance })
    if (effectiveManage) params.set("view", "manage")
    setAssets(null)
    setError("")
    assetGet<{ assets: WorkspaceAssetRow[] }>("workspace", params)
      .then(data => { if (active) setAssets(data.assets) })
      .catch(err => { if (active) setError((err as Error).message) })
    return () => { active = false }
  }, [target.cluster, target.instance, effectiveManage, revision])

  const filtered = useMemo(() => {
    const base = assets ? filterWorkspaceAssets(assets, { kind: kindFilter, query }) : []
    return base.filter((row) => {
      if (stateFilter === "assigned") return row.assigned
      if (stateFilter === "linked") return row.linked
      if (stateFilter === "unassigned") return !row.assigned && !row.linked
      return true
    })
  }, [assets, kindFilter, query, stateFilter])

  async function batchAssign(ids: string[], assigned: boolean) {
    if (busy || !assets || ids.length === 0) return
    setBusy(true)
    setError("")
    setNotice("")
    const rowMap = new Map(assets.map((r) => [`${r.kind}:${r.asset_id}`, r]))
    let ok = 0
    let skipped = 0
    const failedIds: string[] = []
    const failures: string[] = []
    for (const id of ids) {
      const row = rowMap.get(id)
      if (!row) continue
      if (row.assigned === assigned || (!assigned && row.linked && !row.assigned)) {
        skipped++
        continue
      }
      try {
        await assetPost("workspace", {
          cluster: target.cluster,
          instance: target.instance,
          kind: row.kind,
          asset_id: row.asset_id,
          assigned,
        })
        ok++
      } catch (err) {
        failedIds.push(id)
        failures.push(`${row.name}：${(err as Error).message}`)
      }
    }
    setBusy(false)
    setSelectedIds(failedIds)
    if (failures.length > 0) {
      setError(`批量${assigned ? "分配" : "撤销"}部分失败（成功 ${ok}，失败 ${failures.length}，跳过 ${skipped}）：${failures.join("；")}`)
    } else {
      setNotice(`已${assigned ? "分配" : "撤销分配"} ${ok} 项资产${skipped > 0 ? `（跳过 ${skipped} 项无需变更或自动关联资产）` : ""}。`)
    }
    setRevision((v) => v + 1)
  }

  const scopeColumns = useMemo<ColumnDef<WorkspaceAssetRow, unknown>[]>(
    () => [
      {
        id: "kind",
        accessorFn: (r) => resourceKindLabel(r.kind),
        header: "类型",
        meta: { label: "类型", cellClassName: "whitespace-nowrap" },
      },
      {
        id: "name",
        accessorFn: (r) => r.name,
        header: ({ column }) => <DataTableColumnHeader column={column} title="名称 / 编号" />,
        meta: { label: "名称 / 编号" },
        cell: ({ row }) => (
          <div>
            <span className="font-medium text-foreground">{row.original.name}</span>
            <small className="ml-1.5 font-mono text-2xs text-muted-foreground">{row.original.asset_id}</small>
          </div>
        ),
      },
      {
        id: "address",
        accessorFn: (r) => r.address || "",
        header: "管理地址",
        meta: { label: "管理地址", cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
        cell: ({ row }) => row.original.address || "—",
      },
      {
        id: "source",
        accessorFn: (r) => [r.linked && "资产关联", r.assigned && "平台分配"].filter(Boolean).join("、") || "未分配",
        header: "范围来源",
        meta: { label: "范围来源", cellClassName: "whitespace-nowrap" },
        cell: ({ row }) => {
          const { linked, assigned } = row.original
          return (
            <div className="flex items-center gap-1">
              {linked && <Badge variant="outline">资产关联</Badge>}
              {assigned && <Badge variant="primary">平台分配</Badge>}
              {!linked && !assigned && <span className="text-xs text-muted-foreground">未分配</span>}
            </div>
          )
        },
      },
      ...(effectiveManage
        ? [
            {
              id: "actions",
              header: "调整范围",
              enableSorting: false,
              meta: { align: "right" as const, sticky: "right" as const, hideable: false },
              cell: ({ row }: { row: { original: WorkspaceAssetRow } }) => {
                const r = row.original
                return (
                  <Button size="sm" disabled={busy || (r.linked && !r.assigned)} onClick={() => void toggle(r)}>
                    {r.assigned ? "撤销分配" : r.linked ? "已关联" : "分配"}
                  </Button>
                )
              },
            },
          ]
        : []),
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [busy, effectiveManage],
  )

  async function toggle(row: WorkspaceAssetRow) {
    setBusy(true)
    setError("")
    try {
      await assetPost("workspace", {
        cluster: target.cluster,
        instance: target.instance,
        kind: row.kind,
        asset_id: row.asset_id,
        assigned: !row.assigned,
      })
      setRevision(v => v + 1)
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card-surface min-w-0 space-y-3 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="font-semibold">
          {target.cluster}/{target.instance} · {effectiveManage ? "Agent 可管理范围" : "Agent 关联资产"}
          {assets ? ` (${assets.length})` : ""}
        </h3>
        <div className="flex flex-wrap gap-2">
          {allowManageToggle && !manage && (
            <Button size="sm" variant={editing ? "primary" : "default"} disabled={busy} onClick={() => setEditing(v => !v)}>
              {editing ? "完成设置" : "设置可管理范围"}
            </Button>
          )}
          <Button size="sm" disabled={busy} onClick={() => setRevision(v => v + 1)}>刷新</Button>
        </div>
      </div>
      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {notice && <StatusBanner tone="success">{notice}</StatusBanner>}
      {assets && assets.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <Select aria-label="按资产类型筛选" scale="sm" value={kindFilter} onChange={e => setKindFilter(e.target.value)}>
              <option value="all">全部类型</option>
              <option value="machine">机器</option>
              <option value="cluster">集群</option>
              <option value="system">业务系统</option>
            </Select>
            <Select aria-label="按分配状态筛选" scale="sm" value={stateFilter} onChange={e => setStateFilter(e.target.value)}>
              <option value="all">全部状态</option>
              <option value="assigned">平台分配</option>
              <option value="linked">资产关联</option>
              <option value="unassigned">未分配</option>
            </Select>
          </div>
          <Input
            type="search"
            scale="sm"
            className="w-full sm:w-64"
            aria-label="搜索资产"
            placeholder="搜索名称、编号或管理地址"
            value={query}
            onChange={e => setQuery(e.target.value)}
          />
        </div>
      )}
      {assets === null ? (
        !error && <p role="status" className="text-sm text-muted-foreground">正在读取资产…</p>
      ) : !assets.length ? (
        <p className="text-sm text-muted-foreground">
          {effectiveManage
            ? "请先在资产登记中登记机器、集群或业务系统。"
            : "当前 Agent 尚未关联可管理资产；平台管理员可在「平台管理 → Agent 资产范围」设置。"}
        </p>
      ) : !filtered.length ? (
        <div className="space-y-2 py-4 text-center text-sm text-muted-foreground" role="status">
          <p>没有匹配当前筛选条件的资产。</p>
          <Button size="sm" onClick={() => { setKindFilter("all"); setStateFilter("all"); setQuery("") }}>清除筛选</Button>
        </div>
      ) : (
        <DataTable
          bordered={false}
          density="compact"
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-20rem)]"
          columnToggle
          paginate={filtered.length > 20}
          initialPageSize={20}
          columns={scopeColumns}
          data={filtered}
          getRowId={(r) => `${r.kind}:${r.asset_id}`}
          selectedIds={effectiveManage ? selectedIds : undefined}
          onSelectedIdsChange={effectiveManage ? setSelectedIds : undefined}
          selectionUnit="项资产"
          exportCsv={{
            filename: `doops-scope-${target.cluster}-${target.instance}.csv`,
            columns: [
              { header: "类型", value: (r) => resourceKindLabel(r.kind) },
              { header: "编号", value: (r) => r.asset_id },
              { header: "名称", value: (r) => r.name },
              { header: "管理地址", value: (r) => r.address || "" },
              { header: "资产关联", value: (r) => (r.linked ? "是" : "否") },
              { header: "平台分配", value: (r) => (r.assigned ? "是" : "否") },
            ],
          }}
          batchBar={
            effectiveManage
              ? ({ selectedIds: ids }) => (
                  <>
                    <Button size="sm" className="h-7 px-2 text-xs" disabled={busy} onClick={() => void batchAssign(ids, true)}>
                      批量分配
                    </Button>
                    <Button size="sm" variant="danger-outline" className="h-7 px-2 text-xs" disabled={busy} onClick={() => void batchAssign(ids, false)}>
                      批量撤销
                    </Button>
                  </>
                )
              : undefined
          }
        />
      )}
    </section>
  )
}

export function AgentAssets({ target, session, manage = false, onOpenMonitor }: {
  target: TargetRef & { manifest_revision?: number; status?: string }
  session?: Session
  manage?: boolean
  onOpenMonitor?: () => void
}) {
  if (manage) {
    return <WorkspaceScopeSection target={target} manage />
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
            <h2 className="text-lg font-semibold">{target.cluster}/{target.instance} · Agent 可管理范围</h2>
          <p className="text-xs text-muted-foreground">
            查看该 Agent 可以操作的机器、集群与业务系统。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {onOpenMonitor && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenMonitor}>
              前往机器资源
            </Button>
          )}
        </div>
      </div>
      <WorkspaceScopeSection target={target} manage={false} allowManageToggle={false} />
    </div>
  )
}

export function AgentDirectory({ targets, error, loading, isAdmin, onRefresh, onEnter, onDeploy }: {
  targets: Target[]
  error: string
  loading: boolean
  isAdmin: boolean
  onRefresh: () => void
  onEnter: (target: Target) => void
  onDeploy: () => void
}) {
  return <section className="space-y-4 overflow-auto p-4">
    <PageHeader
      title="选择 Agent"
      actions={
        <>
          <Button size="sm" disabled={loading} onClick={onRefresh}>刷新列表</Button>
          {isAdmin && targets.length > 0 && (
            <button type="button" className="text-sm text-primary underline-offset-4 hover:underline" onClick={onDeploy}>
              接入新的 Agent
            </button>
          )}
        </>
      }
    />
    {error && <StatusBanner tone="error">{error}</StatusBanner>}
    {targets.length > 0 ? (
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">{targets.map(target => (
        <button key={target.key} type="button" className="card-surface space-y-2 p-4 text-left hover:border-primary" onClick={() => onEnter(target)}>
          <span className="block break-all font-semibold">{target.instance}</span>
          <span className="block break-all font-mono text-xs text-muted-foreground">{target.cluster}/{target.instance}</span>
          <span className="text-sm text-muted-foreground">{target.status === "offline" ? "离线 · 查看资产与历史指标" : "在线 · 进入工作区"}</span>
        </button>
      ))}</div>
    ) : !error ? (
      loading ? (
        <div role="status" className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <span className="sr-only">正在读取 Agent…</span>
          <Skeleton className="h-24 w-full" />
          <Skeleton className="h-24 w-full" />
          <Skeleton className="h-24 w-full" />
        </div>
      ) : (
        <EmptyState role="status" title="当前账号暂无可见 Agent。" action={isAdmin ? <Button size="sm" variant="primary" onClick={onDeploy}>接入 Agent</Button> : undefined} />
      )
    ) : null}
  </section>
}

interface AgentScopeSummaryRow {
  targetKey: string
  cluster: string
  instance: string
  status?: string
  machineCount: number
  clusterCount: number
  systemCount: number
  totalCount: number
}

export function PlatformAssetScope({
  targets,
  loading,
  error,
  initialTargetKey = "",
}: {
  targets: (TargetRef & { status?: string })[]
  loading: boolean
  error: string
  initialTargetKey?: string
}) {
  const [selectedKey, setSelectedKey] = useState(initialTargetKey)
  const [summaryLoading, setSummaryLoading] = useState(false)
  const [summaryError, setSummaryError] = useState("")
  const [summaryRows, setSummaryRows] = useState<AgentScopeSummaryRow[]>([])
  const [unassignedAssets, setUnassignedAssets] = useState<WorkspaceAssetRow[]>([])
  const [showUnassigned, setShowUnassigned] = useState(false)
  const [summaryRev, setSummaryRev] = useState(0)

  useEffect(() => {
    if (initialTargetKey) setSelectedKey(initialTargetKey)
  }, [initialTargetKey])

  useEffect(() => {
    if (selectedKey || !targets.length) return
    let active = true
    setSummaryLoading(true)
    setSummaryError("")
    const pool = targets.slice(0, 30)
    const run = async () => {
      const results: { target: TargetRef & { status?: string }; assets: WorkspaceAssetRow[] }[] = []
      const concurrency = 4
      for (let i = 0; i < pool.length; i += concurrency) {
        const batch = pool.slice(i, i + concurrency)
        const settled = await Promise.allSettled(
          batch.map((t) =>
            assetGet<{ assets: WorkspaceAssetRow[] }>(
              "workspace",
              new URLSearchParams({ cluster: t.cluster, instance: t.instance, view: "manage" }),
            ).then((data) => ({ target: t, assets: data.assets })),
          ),
        )
        for (const res of settled) {
          if (res.status === "fulfilled") results.push(res.value)
        }
      }
      if (!active) return
      const coveredAssetKeys = new Set<string>()
      const allAssets = new Map<string, WorkspaceAssetRow>()
      const rows: AgentScopeSummaryRow[] = results.map(({ target: t, assets }) => {
        let m = 0
        let c = 0
        let s = 0
        for (const a of assets) {
          const ak = `${a.kind}:${a.asset_id}`
          if (!allAssets.has(ak)) allAssets.set(ak, a)
          if (a.assigned || a.linked) {
            coveredAssetKeys.add(ak)
            if (a.kind === "machine") m++
            else if (a.kind === "cluster") c++
            else if (a.kind === "system") s++
          }
        }
        return {
          targetKey: `${t.cluster}/${t.instance}`,
          cluster: t.cluster,
          instance: t.instance,
          status: t.status,
          machineCount: m,
          clusterCount: c,
          systemCount: s,
          totalCount: m + c + s,
        }
      })
      const unassigned = [...allAssets.entries()]
        .filter(([k]) => !coveredAssetKeys.has(k))
        .map(([, v]) => v)
      setSummaryRows(rows)
      setUnassignedAssets(unassigned)
      setSummaryLoading(false)
    }
    run().catch((err) => {
      if (!active) return
      setSummaryError((err as Error).message)
      setSummaryLoading(false)
    })
    return () => { active = false }
  }, [selectedKey, targets, summaryRev])

  const selectedTarget = targets.find((t) => `${t.cluster}/${t.instance}` === selectedKey) ?? null

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-base font-semibold tracking-tight text-foreground">Agent 资产范围</h2>
          <p className="text-xs text-muted-foreground">设置每个 Agent 可见的机器、集群与业务系统。同一资产可分配给多个 Agent。</p>
        </div>
        {selectedTarget ? (
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" variant="ghost" onClick={() => { setSelectedKey(""); setSummaryRev((v) => v + 1) }}>
              ← 返回全部 Agent 总览
            </Button>
            <Select
              scale="sm"
              aria-label="切换目标 Agent"
              value={selectedKey}
              onChange={(e) => setSelectedKey(e.target.value)}
            >
              {targets.map((t) => (
                <option key={`${t.cluster}/${t.instance}`} value={`${t.cluster}/${t.instance}`}>
                  {t.cluster}/{t.instance}
                </option>
              ))}
            </Select>
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            {unassignedAssets.length > 0 && (
              <Button size="sm" variant={showUnassigned ? "primary" : "outline"} onClick={() => setShowUnassigned((v) => !v)}>
                {showUnassigned ? "返回 Agent 总览" : `查看未分配 (${unassignedAssets.length})`}
              </Button>
            )}
            <Button size="sm" disabled={summaryLoading} onClick={() => setSummaryRev((v) => v + 1)}>
              刷新总览
            </Button>
          </div>
        )}
      </div>

      {error ? (
        <StatusBanner tone="error">{error}</StatusBanner>
      ) : !targets.length ? (
        <p role="status" className="text-sm text-muted-foreground">{loading ? "正在读取 Agent…" : "平台尚未登记 Agent。"}</p>
      ) : selectedTarget ? (
        <WorkspaceScopeSection key={`${selectedTarget.cluster}/${selectedTarget.instance}`} target={selectedTarget} manage />
      ) : showUnassigned ? (
        <DataTable
          density="compact"
          paginate={unassignedAssets.length > 20}
          initialPageSize={20}
          data={unassignedAssets}
          getRowId={(r) => `${r.kind}:${r.asset_id}`}
          toolbarMeta={<span>共 <strong className="font-mono text-foreground">{unassignedAssets.length}</strong> 项资产尚未分配给任何 Agent</span>}
          columns={[
            { id: "kind", accessorFn: (r) => resourceKindLabel(r.kind), header: "类型", meta: { cellClassName: "whitespace-nowrap" } },
            { id: "name", accessorFn: (r) => r.name, header: "名称 / 编号", cell: ({ row }) => <span>{row.original.name} <small className="font-mono text-2xs text-muted-foreground">{row.original.asset_id}</small></span> },
            { id: "address", accessorFn: (r) => r.address || "—", header: "管理地址", meta: { cellClassName: "font-mono text-xs text-muted-foreground" } },
          ]}
        />
      ) : summaryError ? (
        <StatusBanner tone="error">{summaryError}</StatusBanner>
      ) : summaryLoading && summaryRows.length === 0 ? (
        <div role="status" className="space-y-2">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-10 w-full" />
        </div>
      ) : (
        <DataTable
          density="compact"
          stickyHeader
          data={summaryRows}
          getRowId={(r) => r.targetKey}
          toolbarMeta={
            <span>
              已注册 Agent <strong className="font-mono text-foreground">{targets.length}</strong> 个
              {unassignedAssets.length > 0 && (
                <> · 未分配资产 <strong className="font-mono text-warning">{unassignedAssets.length}</strong> 项</>
              )}
            </span>
          }
          columns={[
            {
              id: "targetKey",
              accessorKey: "targetKey",
              header: ({ column }) => <DataTableColumnHeader column={column} title="Agent（集群 / 实例）" />,
              meta: { cellClassName: "font-mono text-xs font-medium text-foreground whitespace-nowrap" },
            },
            {
              id: "status",
              header: "在线状态",
              enableSorting: false,
              cell: ({ row }) => (
                <Badge variant={row.original.status === "offline" ? "outline" : "success"}>
                  {row.original.status === "offline" ? "离线" : "在线"}
                </Badge>
              ),
            },
            { id: "machineCount", accessorKey: "machineCount", header: ({ column }) => <DataTableColumnHeader column={column} title="已分配机器" />, meta: { cellClassName: "font-mono text-xs" } },
            { id: "clusterCount", accessorKey: "clusterCount", header: ({ column }) => <DataTableColumnHeader column={column} title="已分配集群" />, meta: { cellClassName: "font-mono text-xs" } },
            { id: "systemCount", accessorKey: "systemCount", header: ({ column }) => <DataTableColumnHeader column={column} title="已分配业务系统" />, meta: { cellClassName: "font-mono text-xs" } },
            { id: "totalCount", accessorKey: "totalCount", header: ({ column }) => <DataTableColumnHeader column={column} title="合计关联" />, meta: { cellClassName: "font-mono text-xs font-semibold" } },
            {
              id: "actions",
              header: "操作",
              enableSorting: false,
              meta: { align: "right", sticky: "right" },
              cell: ({ row }) => (
                <Button size="sm" variant="primary" onClick={() => setSelectedKey(row.original.targetKey)}>
                  管理范围
                </Button>
              ),
            },
          ]}
        />
      )}
    </div>
  )
}
