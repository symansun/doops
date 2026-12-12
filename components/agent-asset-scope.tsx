"use client"

import { useEffect, useMemo, useState } from "react"
import { assetRequest } from "@/lib/assets"
import { type Session, type Target } from "@/lib/client"
import type { TargetRef } from "@/lib/console-refresh"
import { filterWorkspaceAssets, resourceKindLabel, type WorkspaceAssetRow } from "@/lib/target-manifest"
import { AgentPicker } from "./agent-picker"
import { Button, EmptyState, Input, PageHeader, Select, Skeleton, StatusBanner, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./ui"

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
  const [query, setQuery] = useState("")

  useEffect(() => {
    let active = true
    const params = new URLSearchParams({ cluster: target.cluster, instance: target.instance })
    if (effectiveManage) params.set("view", "manage")
    setAssets(null)
    setError("")
    assetRequest<{ assets: WorkspaceAssetRow[] }>("workspace", undefined, params)
      .then(data => { if (active) setAssets(data.assets) })
      .catch(err => { if (active) setError((err as Error).message) })
    return () => { active = false }
  }, [target.cluster, target.instance, effectiveManage, revision])

  const filtered = useMemo(
    () => (assets ? filterWorkspaceAssets(assets, { kind: kindFilter, query }) : []),
    [assets, kindFilter, query],
  )

  async function toggle(row: WorkspaceAssetRow) {
    setBusy(true)
    setError("")
    try {
      await assetRequest("workspace", {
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
      {assets && assets.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Select aria-label="按资产类型筛选" scale="sm" value={kindFilter} onChange={e => setKindFilter(e.target.value)}>
            <option value="all">全部类型</option>
            <option value="machine">机器</option>
            <option value="cluster">集群</option>
            <option value="system">业务系统</option>
          </Select>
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
          <Button size="sm" onClick={() => { setKindFilter("all"); setQuery("") }}>清除筛选</Button>
        </div>
      ) : (
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              {["类型", "名称 / 编号", "管理地址", "范围来源", ...(effectiveManage ? ["调整范围"] : [])].map(label => (
                <TableHead key={label}>{label}</TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody>
            {filtered.map(row => (
              <TableRow key={`${row.kind}:${row.asset_id}`}>
                <TableCell className="whitespace-nowrap">{resourceKindLabel(row.kind)}</TableCell>
                <TableCell>
                  {row.name}
                  <small className="block font-mono text-muted-foreground">{row.asset_id}</small>
                </TableCell>
                <TableCell className="font-mono text-xs">{row.address || "—"}</TableCell>
                <TableCell>{[row.linked && "资产关联", row.assigned && "平台分配"].filter(Boolean).join("、") || "未分配"}</TableCell>
                {effectiveManage && (
                  <TableCell>
                    <Button size="sm" disabled={busy || (row.linked && !row.assigned)} onClick={() => void toggle(row)}>
                      {row.assigned ? "撤销分配" : row.linked ? "已关联" : "分配"}
                    </Button>
                  </TableCell>
                )}
              </TableRow>
            ))}
          </TableBody>
        </Table>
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

export function PlatformAssetScope({
  targets,
  loading,
  error,
  initialTargetKey = "",
}: {
  targets: TargetRef[]
  loading: boolean
  error: string
  initialTargetKey?: string
}) {
  return <div className="space-y-4">
    <div>
      <h2 className="text-base font-semibold tracking-tight text-foreground">Agent 资产范围</h2>
      <p className="text-xs text-muted-foreground">设置每个 Agent 可见的机器、集群与业务系统。同一资产可分配给多个 Agent。</p>
    </div>
    {error ? <StatusBanner tone="error">{error}</StatusBanner> : targets.length ? (
      <AgentPicker key={initialTargetKey || "default"} targets={targets} label="目标 Agent" defaultValue={initialTargetKey}>
        {target => <WorkspaceScopeSection target={target} manage />}
      </AgentPicker>
    ) : <p role="status" className="text-sm text-muted-foreground">{loading ? "正在读取 Agent…" : "平台尚未登记 Agent。"}</p>}
  </div>
}
