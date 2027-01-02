"use client"

import { Boxes, RefreshCw } from "lucide-react"
import { useCallback, useMemo, useState } from "react"
import {
  buildLiveNamespaceProjects,
  fetchK8sOverview,
  K8S_OVERVIEW_QUERIES,
  type K8sOverviewKey,
  type K8sResource,
  type LiveNamespaceProjectSummary,
} from "@/lib/assets/k8s-overview"
import { formatDateTime } from "@/lib/core/format"
import { useLoader } from "@/lib/hooks/use-loader"
import type { Session, Target } from "@/lib/core/client"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  EmptyState,
  FilterBar,
  Input,
  Select,
  Skeleton,
  type ColumnDef,
} from "../ui"

type OverviewViewKey = "projects" | K8sOverviewKey

export function K8sResourceOverview({
  session,
  target,
  sessionId,
  initialNamespace = "",
  running,
  onOpenDetails,
}: {
  session: Session
  target: Target
  sessionId: string
  initialNamespace?: string
  running: boolean
  onOpenDetails: (kind: K8sOverviewKey, resource: K8sResource) => void
}) {
  const [refreshKey, setRefreshKey] = useState(0)
  const [kind, setKind] = useState<OverviewViewKey>(initialNamespace ? "pods" : "projects")
  const [filter, setFilter] = useState("")
  const [namespace, setNamespace] = useState(initialNamespace)
  const [namespaceInput, setNamespaceInput] = useState(initialNamespace)
  const { cluster, instance } = target

  const changeScope = useCallback(
    (value: string) => {
      setNamespaceInput(value)
      if (value === namespace) return
      setRefreshKey((n) => n + 1)
      setFilter("")
      setKind(value ? "pods" : "projects")
      setNamespace(value)
    },
    [namespace],
  )

  const { data: overview, loading, error: loadError } = useLoader(
    (signal) => fetchK8sOverview(session, { cluster, instance }, sessionId, signal, namespace),
    [session, cluster, instance, sessionId, refreshKey, namespace],
  )

  const liveProjects = useMemo(() => buildLiveNamespaceProjects(overview), [overview])
  const availableNamespaces = useMemo(
    () => (overview?.namespaces?.items ?? []).map((n) => n.name).sort(),
    [overview],
  )

  const isProjectsView = !namespace && kind === "projects"
  const activeResourceKind: K8sOverviewKey = isProjectsView ? "pods" : (kind as K8sOverviewKey)
  const group = overview?.[activeResourceKind]
  const namespaced = activeResourceKind !== "nodes" && activeResourceKind !== "namespaces"
  const term = filter.trim().toLowerCase()

  const filteredProjects = useMemo(() => {
    if (!term) return liveProjects
    return liveProjects.filter(
      (p) =>
        p.namespace.toLowerCase().includes(term) ||
        p.hosts.some((h) => h.toLowerCase().includes(term)),
    )
  }, [liveProjects, term])

  const items = useMemo(
    () =>
      group?.items.filter(
        (item) =>
          item.name.toLowerCase().includes(term) ||
          item.namespace?.toLowerCase().includes(term) ||
          item.ready?.toLowerCase().includes(term),
      ) ?? [],
    [group, term],
  )

  const projectColumns = useMemo<ColumnDef<LiveNamespaceProjectSummary, unknown>[]>(
    () => [
      {
        accessorKey: "namespace",
        header: ({ column }) => <DataTableColumnHeader column={column} title="项目（命名空间）" />,
        cell: ({ row }) => (
          <Button
            type="button"
            variant="link"
            size="sm"
            disabled={running}
            onClick={() => changeScope(row.original.namespace)}
            className="h-auto p-0 break-all text-left font-mono"
          >
            {row.original.namespace}
          </Button>
        ),
      },
      {
        id: "health",
        header: "健康状态",
        cell: ({ row }) => {
          const p = row.original
          if (p.abnormalPods > 0 || p.unreadyWorkloads > 0 || p.unboundPvcs > 0) {
            return <Badge variant="warning">需关注</Badge>
          }
          if (p.pods === 0 && p.deployments + p.statefulsets + p.daemonsets === 0) {
            return <Badge variant="outline">空置</Badge>
          }
          return <Badge variant="success">正常</Badge>
        },
      },
      {
        id: "workloads",
        header: "工作负载",
        cell: ({ row }) => {
          const p = row.original
          const parts: string[] = []
          if (p.deployments > 0) parts.push(`Deploy ${p.deployments}`)
          if (p.statefulsets > 0) parts.push(`STS ${p.statefulsets}`)
          if (p.daemonsets > 0) parts.push(`DS ${p.daemonsets}`)
          return (
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-xs tabular-nums">
              <span>{parts.length ? parts.join(" · ") : "—"}</span>
              {p.unreadyWorkloads > 0 && <Badge variant="warning">{p.unreadyWorkloads} 未就绪</Badge>}
            </div>
          )
        },
      },
      {
        accessorKey: "pods",
        header: ({ column }) => <DataTableColumnHeader column={column} title="Pod（就绪/总）" />,
        cell: ({ row }) => {
          const p = row.original
          return (
            <div className="flex items-center gap-1.5 font-mono text-xs tabular-nums">
              <span>
                {p.readyPods}/{p.pods}
              </span>
              {p.abnormalPods > 0 && <Badge variant="danger">{p.abnormalPods} 异常</Badge>}
            </div>
          )
        },
      },
      {
        id: "network",
        header: "服务与域名入口",
        cell: ({ row }) => {
          const p = row.original
          return (
            <div className="space-y-0.5 text-xs">
              <div className="font-mono text-muted-foreground tabular-nums">
                SVC {p.services} · Ingress {p.ingresses}
              </div>
              {p.hosts.length > 0 && (
                <div className="max-w-60 truncate font-mono text-2xs text-foreground" title={p.hosts.join(", ")}>
                  {p.hosts.slice(0, 2).join(", ")}
                  {p.hosts.length > 2 ? ` 等 ${p.hosts.length} 个` : ""}
                </div>
              )}
            </div>
          )
        },
      },
      {
        accessorKey: "pvcs",
        header: "存储 (PVC)",
        cell: ({ row }) => {
          const p = row.original
          return (
            <div className="flex items-center gap-1 font-mono text-xs tabular-nums">
              <span>{p.pvcs}</span>
              {p.unboundPvcs > 0 && <Badge variant="warning">{p.unboundPvcs} 未绑定</Badge>}
            </div>
          )
        },
      },
      {
        id: "actions",
        header: "操作",
        enableSorting: false,
        cell: ({ row }) => (
          <Button
            size="sm"
            variant="ghost"
            disabled={running}
            aria-label={`进入项目 ${row.original.namespace}`}
            onClick={() => changeScope(row.original.namespace)}
          >
            进入项目
          </Button>
        ),
      },
    ],
    [changeScope, running],
  )

  const columns = useMemo<ColumnDef<K8sResource, unknown>[]>(() => {
    const cols: ColumnDef<K8sResource, unknown>[] = [
      {
        accessorKey: "name",
        header: ({ column }) => <DataTableColumnHeader column={column} title="名称" />,
        cell: ({ row }) => (
          <Button
            type="button"
            variant="link"
            size="sm"
            disabled={running}
            onClick={() => onOpenDetails(activeResourceKind, row.original)}
            className="h-auto p-0 break-all text-left font-mono"
          >
            {row.original.name}
          </Button>
        ),
      },
    ]
    if (namespaced && !namespace) {
      cols.push({
        accessorKey: "namespace",
        header: ({ column }) => <DataTableColumnHeader column={column} title="命名空间" />,
        cell: ({ row }) =>
          row.original.namespace ? (
            <Button
              type="button"
              variant="link"
              size="sm"
              disabled={running}
              onClick={() => changeScope(row.original.namespace!)}
              className="h-auto p-0 break-all text-left font-mono text-muted-foreground"
            >
              {row.original.namespace}
            </Button>
          ) : (
            "—"
          ),
      })
    }
    cols.push({
      accessorKey: "status",
      header: ({ column }) => <DataTableColumnHeader column={column} title="状态" />,
    })
    if (namespaced) {
      const readyHeader =
        activeResourceKind === "services"
          ? "端口 / IP"
          : activeResourceKind === "ingresses"
            ? "访问域名"
            : activeResourceKind === "pvcs"
              ? "存储容量"
              : "就绪"
      cols.push({
        accessorKey: "ready",
        header: readyHeader,
        cell: ({ row }) => <span className="break-all font-mono tabular-nums">{row.original.ready ?? "—"}</span>,
      })
    }
    if (activeResourceKind === "nodes") {
      cols.push(
        {
          accessorKey: "cpu",
          header: ({ column }) => <DataTableColumnHeader column={column} title="CPU 容量" />,
          cell: ({ row }) => row.original.cpu ?? "未上报",
        },
        {
          accessorKey: "memory",
          header: ({ column }) => <DataTableColumnHeader column={column} title="内存容量" />,
          cell: ({ row }) => row.original.memory ?? "未上报",
        },
      )
    }
    if (activeResourceKind === "namespaces") {
      cols.push({
        id: "workloads",
        header: "工作负载",
        enableSorting: false,
        cell: ({ row }) => (
          <Button
            size="sm"
            variant="ghost"
            disabled={running}
            aria-label={`查看 ${row.original.name} 工作负载`}
            onClick={() => changeScope(row.original.name)}
          >
            查看工作负载
          </Button>
        ),
      })
    }
    return cols
  }, [activeResourceKind, changeScope, namespace, namespaced, onOpenDetails, running])

  return (
    <section aria-label="Kubernetes 资源" className="min-w-0 space-y-3">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <Boxes aria-hidden="true" className="size-5 shrink-0 text-primary" />
          <div className="min-w-0">
            <h2 className="text-base font-semibold">
              {namespace ? `项目资源 · ${namespace}` : "Kubernetes 实时资源"}
            </h2>
            <p className="break-all font-mono text-xs text-muted-foreground">
              {cluster}/{instance}
              {namespace ? ` · 命名空间 ${namespace}` : " · 全集群视图（按命名空间项目聚合）"}
            </p>
          </div>
        </div>
        <div className="flex items-center gap-2">
          <span role="status" className="text-xs text-muted-foreground">
            {loading ? "读取中…" : loadError ? "读取失败" : overview && `${formatDateTime(overview.fetchedAt)} 更新`}
          </span>
          <Button
            size="sm"
            aria-label="刷新 Kubernetes 资源"
            onClick={() => setRefreshKey((value) => value + 1)}
            disabled={loading || running}
          >
            <RefreshCw aria-hidden="true" className={`size-3.5 ${loading ? "motion-safe:animate-spin" : ""}`} />
            刷新
          </Button>
        </div>
      </header>
      {loadError && (
        <p role="alert" className="mb-3 rounded-lg bg-warning/10 px-3 py-2 text-sm text-warning [overflow-wrap:anywhere]">
          读取 Kubernetes 资源失败 · {loadError}
        </p>
      )}
      <form
        className="mb-3 flex flex-wrap items-center gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          changeScope(namespaceInput.trim())
        }}
      >
        {availableNamespaces.length > 0 && !namespace ? (
          <label className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            按项目（命名空间）切换
            <Select
              aria-label="切换项目命名空间"
              className="w-56"
              value={namespace}
              disabled={running}
              onChange={(event) => changeScope(event.target.value)}
            >
              <option value="">全集群项目总览（{availableNamespaces.length}）</option>
              {availableNamespaces.map((ns) => (
                <option key={ns} value={ns}>
                  {ns}
                </option>
              ))}
            </Select>
          </label>
        ) : (
          <>
            <label className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
              查询命名空间
              <Input
                scale="sm"
                className="w-48"
                value={namespaceInput}
                maxLength={63}
                pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
                placeholder="留空查询整个集群"
                title="小写字母、数字和短横线，最多 63 个字符"
                onChange={(event) => setNamespaceInput(event.target.value)}
              />
            </label>
            <Button type="submit" size="sm" disabled={running || namespaceInput === namespace}>
              应用范围
            </Button>
          </>
        )}
        {namespace && (
          <Button type="button" size="sm" variant="ghost" disabled={running} onClick={() => changeScope("")}>
            返回全集群项目总览
          </Button>
        )}
      </form>
      <FilterBar className="mb-3 justify-between">
        <div role="group" aria-label="资源类别" className="flex flex-wrap gap-1">
          {!namespace && (
            <Button
              size="sm"
              aria-pressed={isProjectsView}
              variant={isProjectsView ? "primary" : "ghost"}
              onClick={() => {
                setKind("projects")
                setFilter("")
              }}
            >
              项目总览
              <span className="tabular-nums">{overview ? liveProjects.length : "—"}</span>
            </Button>
          )}
          {K8S_OVERVIEW_QUERIES.filter((query) => !namespace || query.allNamespaces).map(({ key, label }) => {
            const result = overview?.[key]
            return (
              <Button
                key={key}
                size="sm"
                aria-pressed={kind === key}
                variant={kind === key ? "primary" : "ghost"}
                onClick={() => {
                  setKind(key)
                  setFilter("")
                }}
              >
                {label}
                <span className="tabular-nums">{result?.error ? "读取失败" : result?.items.length ?? "—"}</span>
              </Button>
            )
          })}
        </div>
        <Input
          type="search"
          scale="sm"
          className="w-full sm:w-60"
          aria-label="筛选资源"
          value={filter}
          onChange={(event) => setFilter(event.target.value)}
          placeholder={isProjectsView ? "按项目名或访问域名筛选" : namespaced ? "按名称、命名空间或端口筛选" : "按名称筛选"}
        />
      </FilterBar>
      {!overview ? (
        <div role="status" className="space-y-2 py-2">
          <span className="sr-only">正在读取资源…</span>
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-36 w-full" />
        </div>
      ) : isProjectsView ? (
        filteredProjects.length === 0 ? (
          <EmptyState
            role="status"
            icon={<Boxes className="size-6" aria-hidden="true" />}
            title={liveProjects.length ? "没有匹配的项目命名空间" : "当前目标暂无可见命名空间"}
            action={filter ? <Button size="sm" onClick={() => setFilter("")}>清空筛选</Button> : undefined}
          />
        ) : (
          <DataTable
            columns={projectColumns}
            data={filteredProjects}
            getRowId={(item) => item.namespace}
            paginate={filteredProjects.length > 20}
            initialPageSize={20}
          />
        )
      ) : !group ? (
        <div role="status" className="space-y-2 py-2">
          <span className="sr-only">正在读取资源…</span>
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-36 w-full" />
        </div>
      ) : group.error ? (
        <p role="alert" className="rounded-lg bg-warning/10 px-3 py-3 text-sm text-warning [overflow-wrap:anywhere]">
          {group.error}
        </p>
      ) : items.length === 0 ? (
        <EmptyState
          role="status"
          icon={<Boxes className="size-6" aria-hidden="true" />}
          title={group.items.length ? "没有匹配的资源" : namespace ? `项目 ${namespace} 当前没有此类资源` : "当前目标没有此类资源"}
          action={filter ? <Button size="sm" onClick={() => setFilter("")}>清空筛选</Button> : undefined}
        />
      ) : (
        <DataTable
          columns={columns}
          data={items}
          getRowId={(item) => `${item.namespace ?? ""}/${item.name}`}
          paginate={items.length > 20}
          initialPageSize={20}
        />
      )}
    </section>
  )
}
