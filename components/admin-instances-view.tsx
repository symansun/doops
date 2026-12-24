"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  archiveInstance,
  deleteInstance,
  fetchAdminModelPolicy,
  listInstances,
  setTargetModelPolicy,
  unarchiveInstance,
  type AdminInstance,
  type PlatformModelPolicy,
} from "@/lib/admin"
import {
  ACTIVE_INSTANCE_WINDOW_DAYS,
  groupInstances,
  instanceClusterOptions,
  offlineLabel,
  summarizeInstanceScope,
} from "@/lib/admin-views"
import type { Session } from "@/lib/client"
import { targetModeLabel } from "@/lib/gateway"
import { ErrorBar, StatusDot, Toolbar, fmtTime } from "./admin-shared"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  DataTableRowActions,
  Input,
  Select,
  Switch,
  type DataTableRowAction,
} from "./ui"

export function InstancesView({
  session,
  onOpenScope,
  onOpenGrants,
  onOpenUpgrade,
  onOpenModelPolicy,
  onOpenTargetCredentials,
  onOpenTargetSkills,
  onOpenK8sRBAC,
}: {
  session: Session
  onOpenScope?: (targetKey: string) => void
  onOpenGrants?: (ctx: { cluster: string; instance: string }) => void
  onOpenUpgrade?: (targetKey: string) => void
  onOpenModelPolicy?: () => void
  onOpenTargetCredentials?: (targetKey: string) => void
  onOpenTargetSkills?: (targetKey: string) => void
  onOpenK8sRBAC?: (targetKey: string) => void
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
  const [selectedInstanceKeys, setSelectedInstanceKeys] = useState<string[]>([])
  const [batchArchiveBusy, setBatchArchiveBusy] = useState(false)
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

  async function batchChangeArchive(keys: string[], archive: boolean) {
    if (batchArchiveBusy || !keys.length) return
    setBatchArchiveBusy(true)
    setError("")
    setNotice("")
    let ok = 0
    const failed: string[] = []
    try {
      for (const key of keys) {
        const target = all.find((item) => `${item.cluster}/${item.instance}` === key)
        if (!target || Boolean(target.archived) === archive) continue
        try {
          if (archive) await archiveInstance(session, target)
          else await unarchiveInstance(session, target)
          ok++
        } catch (err) {
          failed.push(`${key}: ${(err as Error).message}`)
        }
      }
      setSelectedInstanceKeys([])
      await load()
      if (failed.length) setError(`已处理 ${ok} 个实例，失败 ${failed.length} 个：${failed.slice(0, 3).join("；")}`)
      else setNotice(`已批量${archive ? "归档" : "恢复"} ${ok} 个实例。`)
    } finally {
      setBatchArchiveBusy(false)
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
        <DataTable<AdminInstance, unknown>
          density="compact"
          paginate
          initialPageSize={20}
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-18rem)]"
          columnToggle
          data={rows}
          getRowId={(r) => `${r.cluster}/${r.instance}`}
          selectedIds={selectedInstanceKeys}
          onSelectedIdsChange={setSelectedInstanceKeys}
          selectionUnit="个实例"
          exportCsv={{
            filename: "doops-instances.csv",
            columns: [
              { header: "集群", value: (r) => r.cluster },
              { header: "实例", value: (r) => r.instance },
              { header: "状态", value: (r) => (r.archived ? "已归档" : r.status) },
              { header: "形态", value: (r) => r.mode ?? "" },
              { header: "版本", value: (r) => r.release_version ?? r.release_commit ?? "" },
              { header: "最后心跳", value: (r) => r.last_seen ?? "" },
            ],
          }}
          batchBar={({ selectedIds: keys }) => (
            <>
              <Button size="sm" className="h-7 px-2 text-xs" disabled={batchArchiveBusy} onClick={() => void batchChangeArchive(keys, true)}>
                批量归档
              </Button>
              <Button size="sm" className="h-7 px-2 text-xs" disabled={batchArchiveBusy} onClick={() => void batchChangeArchive(keys, false)}>
                批量恢复
              </Button>
            </>
          )}
          rowClassName={(r) => {
            const rowKey = `${r.cluster}/${r.instance}`
            return `${historyKeys.has(rowKey) ? "text-muted-foreground" : ""} ${archivedKeys.has(rowKey) ? "bg-muted/40 text-muted-foreground" : ""}`.trim() || undefined
          }}
          empty={
            loading
              ? "加载中…"
              : groups.history.length || groups.archived.length
                ? `没有在线或 ${ACTIVE_INSTANCE_WINDOW_DAYS} 天内离线的实例；历史和已归档实例默认折叠`
                : cluster
                  ? "该集群暂无注册实例"
                  : "暂无注册实例"
          }
          columns={[
            {
              id: "status",
              accessorKey: "status",
              header: "状态",
              meta: { cellClassName: "whitespace-nowrap" },
              cell: ({ row }) => {
                const r = row.original
                return (
                  <span className="flex items-center gap-2">
                    <StatusDot status={r.status} />
                    <span className="whitespace-nowrap text-xs text-muted-foreground">
                      {r.archived ? "已归档" : r.status === "online" ? (r.busy ? "忙碌" : "在线") : offlineLabel(r, now)}
                    </span>
                  </span>
                )
              },
            },
            {
              id: "target",
              accessorFn: (r) => `${r.cluster}/${r.instance}`,
              header: ({ column }) => <DataTableColumnHeader column={column} title="集群 / 实例" />,
              meta: { label: "集群 / 实例", cellClassName: "whitespace-nowrap" },
              cell: ({ row }) => {
                const r = row.original
                return (
                  <div className="flex flex-col leading-tight">
                    <span className="text-xs font-medium text-foreground">{r.instance}</span>
                    <span className="font-mono text-2xs text-muted-foreground">{r.cluster}</span>
                  </div>
                )
              },
            },
            {
              id: "mode",
              header: "形态 / 地址",
              enableSorting: false,
              meta: { label: "形态 / 地址", cellClassName: "text-xs text-muted-foreground" },
              cell: ({ row }) => {
                const r = row.original
                return (
                  <div className="flex flex-col gap-0.5 leading-tight">
                    {r.mode ? <Badge variant="outline" className="w-fit">{targetModeLabel(r.mode)}</Badge> : null}
                    <span className="max-w-44 truncate font-mono" title={r.remote || undefined}>{r.remote || "—"}</span>
                  </div>
                )
              },
            },
            {
              id: "namespace",
              accessorKey: "pod_namespace",
              header: "命名空间",
              enableSorting: false,
              meta: { label: "命名空间", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
              cell: ({ row }) => row.original.pod_namespace || "—",
            },
            {
              id: "version",
              accessorFn: (r) => r.release_version || r.release_commit || "",
              header: "版本",
              enableSorting: false,
              meta: { label: "版本", cellClassName: "text-xs whitespace-nowrap" },
              cell: ({ row }) => {
                const r = row.original
                const ver = r.release_version && r.release_version !== "dev" ? r.release_version : ""
                const sha = r.release_commit ? r.release_commit.slice(0, 8) : ""
                return ver ? (
                  <Badge variant="outline" className="w-fit font-mono" title={r.release_commit || undefined}>
                    {ver}
                  </Badge>
                ) : (
                  <span className="font-mono text-2xs text-muted-foreground" title={r.release_commit || undefined}>
                    {sha || (r.status === "online" ? "未上报" : "—")}
                  </span>
                )
              },
            },
            {
              id: "commit",
              accessorKey: "release_commit",
              header: "Commit SHA",
              enableSorting: false,
              meta: { label: "Commit SHA", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
              cell: ({ row }) => row.original.release_commit ? row.original.release_commit.slice(0, 12) : "—",
            },
            {
              id: "sharedModel",
              header: "公共模型",
              enableSorting: false,
              meta: { label: "公共模型", cellClassName: "whitespace-nowrap" },
              cell: ({ row }) => {
                const r = row.original
                const rowKey = `${r.cluster}/${r.instance}`
                const useSharedModel = modelPolicy?.target_overrides?.[rowKey] ?? true
                return (
                  <label className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                    <Switch
                      aria-label={`${rowKey} 使用平台公共模型`}
                      checked={useSharedModel}
                      disabled={!!busyKey || r.archived || Boolean(session.demo)}
                      onCheckedChange={(checked) => void togglePlatformModel(r, checked)}
                    />
                    <span className="whitespace-nowrap">{useSharedModel ? "公共" : "专属"}</span>
                  </label>
                )
              },
            },
            {
              id: "ops",
              header: "活动/排队",
              enableSorting: false,
              meta: { label: "活动/排队", defaultHidden: true, cellClassName: "text-xs whitespace-nowrap" },
              cell: ({ row }) => (
                <>
                  <span className="text-primary">{row.original.active_ops}</span>
                  <span className="text-muted-foreground"> / {row.original.queued_ops}</span>
                </>
              ),
            },
            {
              id: "last_seen",
              accessorKey: "last_seen",
              header: ({ column }) => <DataTableColumnHeader column={column} title="最后心跳" />,
              meta: {
                label: "最后心跳",
                cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap tabular-nums",
              },
              cell: ({ row }) => {
                const raw = row.original.last_seen
                const full = fmtTime(raw)
                const ms = raw ? Date.parse(raw) : NaN
                let compact = full
                if (Number.isFinite(ms)) {
                  const diffSec = Math.max(0, Math.floor((now - ms) / 1000))
                  if (diffSec < 60) compact = "刚刚"
                  else if (diffSec < 3600) compact = `${Math.floor(diffSec / 60)} 分钟前`
                  else if (diffSec < 86400) compact = `${Math.floor(diffSec / 3600)} 小时前`
                  else {
                    const d = new Date(ms)
                    compact = `${String(d.getMonth() + 1).padStart(2, "0")}/${String(d.getDate()).padStart(2, "0")} ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`
                  }
                }
                return <span title={full}>{compact}</span>
              },
            },
            {
              id: "actions",
              header: "操作",
              enableSorting: false,
              meta: { align: "right", sticky: "right" },
              cell: ({ row }) => {
                const r = row.original
                const rowKey = `${r.cluster}/${r.instance}`
                const primaryActions: DataTableRowAction[] = []
                const overflowActions: DataTableRowAction[] = []
                if (!r.archived && onOpenScope) {
                  primaryActions.push({
                    key: "scope",
                    label: "资产范围",
                    variant: "ghost",
                    onClick: () => onOpenScope(rowKey),
                  })
                }
                if (r.status === "online" && onOpenUpgrade) {
                  primaryActions.push({
                    key: "upgrade",
                    label: "升级",
                    variant: "outline",
                    onClick: () => onOpenUpgrade(rowKey),
                  })
                }
                if (!r.archived && onOpenGrants) {
                  overflowActions.push({
                    key: "grants",
                    label: "授权用户",
                    onClick: () => onOpenGrants({ cluster: r.cluster, instance: r.instance }),
                  })
                }
                if (!r.archived && onOpenTargetSkills) {
                  overflowActions.push({
                    key: "skills",
                    label: "已挂插件",
                    onClick: () => onOpenTargetSkills(rowKey),
                  })
                }
                if (!r.archived && onOpenTargetCredentials) {
                  overflowActions.push({
                    key: "credentials",
                    label: "已绑凭据",
                    onClick: () => onOpenTargetCredentials(rowKey),
                  })
                }
                if (!r.archived && r.status === "online" && (r.mode === "kubernetes" || r.kubernetes_available) && onOpenK8sRBAC) {
                  overflowActions.push({
                    key: "k8s-rbac",
                    label: "K8s 权限",
                    onClick: () => onOpenK8sRBAC(rowKey),
                  })
                }
                if (r.status !== "online") {
                  primaryActions.push({
                    key: "archive",
                    label: busyKey === rowKey && busyAction === "archive" ? "处理中…" : r.archived ? "取消归档" : "归档",
                    disabled: !!busyKey,
                    onClick: () => changeArchive(r),
                  })
                  overflowActions.push({
                    key: "delete",
                    label: busyKey === rowKey && busyAction === "delete" ? "处理中…" : "退役删除",
                    destructive: true,
                    separatorBefore: overflowActions.length > 0,
                    disabled: !!busyKey,
                    onClick: () => removeInstance(r),
                  })
                }
                return <DataTableRowActions primary={primaryActions} items={overflowActions} />
              },
            },
          ]}
        />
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
