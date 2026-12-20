"use client"

import { useEffect, useMemo, useState } from "react"
import { assetGet, assetPost } from "@/lib/assets"
import { formatCatalogAssetAddress } from "@/lib/asset-agent-link"
import { assetKinds } from "@/lib/console-views"
import type { Session, Target } from "@/lib/client"
import { RepositoryReports } from "./repository-reports"
import { Badge, Button, DataTable, DataTableColumnHeader, EmptyState, FilterBar, Input, PageHeader, Select, Skeleton, StatusBanner, type ColumnDef } from "./ui"

export type ResourceKind = "database" | "image" | "repository"
export type CatalogRow = {
  id: string
  kind: ResourceKind
  name: string
  environment: string
  cluster: string
  instance: string
  details: Record<string, string>
  attributes?: Record<string, unknown>
  revision: number
}
type Field = [key: string, label: string, example: string, options?: string[], optional?: boolean]

const fields: Record<ResourceKind, Field[]> = {
  database: [
    ["engine", "引擎", "", ["PostgreSQL", "MySQL", "MongoDB"]],
    ["host", "实例主机", "db.example.com"],
    ["port", "端口", "5432"],
    ["database", "数据库名", "orders"],
  ],
  image: [
    ["registry", "镜像仓库地址", "registry.example.com"],
    ["repository", "仓库中的镜像路径", "team/service"],
    ["version", "Tag 或 SHA256 Digest", "1.0.0"],
  ],
  repository: [
    ["provider", "托管平台", "", ["CNB", "GitHub", "GitLab", "Gitea", "自建 Git"]],
    ["url", "HTTPS 仓库地址", "https://cnb.cool/org/project"],
    ["default_branch", "默认分支", "main"],
    ["credential_ref", "关联 Git 凭据名（可选）", "例如 git-cnb（仅填受管凭据名，勿填令牌）", undefined, true],
  ],
}

export function resourceAddress(r: CatalogRow) {
  return formatCatalogAssetAddress(r)
}

export function ResourceCatalogPanel({
  session,
  kind,
  targets,
  selectedTarget,
  embedded = false,
  onOperate,
  onAsk,
  onBuildImage,
  onOpenCredentials,
  onOpenTargetTool,
}: {
  session: Session
  kind: ResourceKind
  targets: Target[]
  selectedTarget?: Target | null
  embedded?: boolean
  onOperate: (row: CatalogRow, target: Target) => void
  onAsk?: (row: CatalogRow, target: Target) => void
  onBuildImage?: (row: CatalogRow, target: Target) => void
  onOpenCredentials?: (row: CatalogRow, target: Target) => void
  onOpenTargetTool?: (target: Target) => void
}) {
  const [rows, setRows] = useState<CatalogRow[] | null>(null)
  const [error, setError] = useState("")
  const [busy, setBusy] = useState(false)
  const [query, setQuery] = useState("")
  const [version, refresh] = useState(0)
  const [draft, edit] = useState<CatalogRow | null>(null)
  const [remove, setRemove] = useState<CatalogRow | null>(null)
  const [reports, setReports] = useState<CatalogRow | null>(null)

  const label = assetKinds[kind]
  const cols = fields[kind]
  const onlineSelected = selectedTarget && selectedTarget.status !== "offline" ? selectedTarget : null

  const fresh = (): CatalogRow => ({
    id: "",
    kind,
    revision: 0,
    name: "",
    environment: "",
    cluster: onlineSelected?.cluster ?? "",
    instance: onlineSelected?.instance ?? "",
    details: Object.fromEntries(
      cols.map(([key, , , options]) => [
        key,
        options?.[0] ?? (key === "port" ? "5432" : key === "path" ? "/" : key === "default_branch" ? "main" : ""),
      ]),
    ),
  })

  useEffect(() => {
    let live = true
    setRows(null)
    setError("")
    assetGet<{ records: CatalogRow[] }>("catalog", new URLSearchParams({ kind }))
      .then((r) => {
        if (live) setRows(r.records)
      })
      .catch((e) => {
        if (live) setError(e.message)
      })
    return () => {
      live = false
    }
  }, [version, kind])

  async function save(row: CatalogRow, op: string) {
    setBusy(true)
    setError("")
    try {
      await assetPost("catalog", { ...row, op })
      edit(null)
      setRemove(null)
      refresh((x) => x + 1)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const visible = useMemo(
    () =>
      rows?.filter((r) =>
        [r.name, r.environment, r.cluster, r.instance, resourceAddress(r)]
          .join(" ")
          .toLowerCase()
          .includes(query.trim().toLowerCase()),
      ) ?? [],
    [rows, query],
  )

  const actionLabel =
    kind === "database"
      ? "打开数据库操作"
      : kind === "repository"
        ? "AI 操作仓库"
        : "打开镜像操作"

  const columns = useMemo<ColumnDef<CatalogRow, unknown>[]>(
    () => [
      {
        accessorKey: "name",
        header: ({ column }) => <DataTableColumnHeader column={column} title="名称 / 环境" />,
        cell: ({ row }) => {
          const r = row.original
          const repoStatus = typeof r.attributes?.repo_status === "string" ? r.attributes.repo_status : ""
          const visibility = typeof r.attributes?.visibility === "string" ? r.attributes.visibility : ""
          return (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-foreground">{r.name}</span>
              {r.environment && <Badge variant="outline">{r.environment}</Badge>}
              {kind === "repository" && repoStatus === "archived" && <Badge variant="warning">已归档</Badge>}
              {kind === "repository" && visibility && <Badge variant="outline">{visibility}</Badge>}
            </div>
          )
        },
      },
      {
        id: "address",
        accessorFn: (r) => resourceAddress(r),
        header: ({ column }) => <DataTableColumnHeader column={column} title="连接位置" />,
        cell: ({ row }) => <span className="break-all font-mono text-xs">{resourceAddress(row.original)}</span>,
      },
      {
        id: "agent",
        accessorFn: (r) => (r.cluster ? `${r.cluster}/${r.instance}` : ""),
        header: ({ column }) => <DataTableColumnHeader column={column} title="归属 Agent" />,
        cell: ({ row }) => {
          const r = row.original
          const target = targets.find(
            (t) => t.cluster === r.cluster && t.instance === r.instance && t.status !== "offline",
          )
          return (
            <Badge variant={r.cluster ? (target ? "success" : "warning") : "default"}>
              {r.cluster ? `${r.cluster}/${r.instance}${target ? " · 在线" : " · 离线"}` : "待接入"}
            </Badge>
          )
        },
      },
      {
        id: "actions",
        header: () => <span className="block text-right">操作</span>,
        enableSorting: false,
        cell: ({ row }) => {
          const r = row.original
          const target = targets.find(
            (t) => t.cluster === r.cluster && t.instance === r.instance && t.status !== "offline",
          )
          return (
            <div className="flex flex-wrap justify-end gap-1.5">
              <Button size="sm" variant="primary" disabled={!target || busy} onClick={() => target && onOperate(r, target)}>
                {actionLabel}
              </Button>
              {kind !== "repository" && onAsk && (
                <Button size="sm" disabled={!target || busy} onClick={() => target && onAsk(r, target)}>
                  AI 排查
                </Button>
              )}
              {kind === "repository" && onBuildImage && (
                <Button size="sm" disabled={!target || busy} onClick={() => target && onBuildImage(r, target)}>
                  构建镜像
                </Button>
              )}
              {kind === "repository" && onOpenCredentials && (
                <Button size="sm" disabled={!target || busy} onClick={() => target && onOpenCredentials(r, target)}>
                  Git 凭据
                </Button>
              )}
              {kind === "repository" && <Button size="sm" variant="outline" onClick={() => setReports(r)}>扫描报告</Button>}
              <Button
                size="sm"
                disabled={busy}
                onClick={() => {
                  edit({ ...r, details: { ...r.details } })
                  setRemove(null)
                }}
              >
                编辑
              </Button>
              <Button
                size="sm"
                variant="danger-outline"
                disabled={busy}
                onClick={() => {
                  edit(null)
                  setRemove(r)
                }}
              >
                移除目录项
              </Button>
            </div>
          )
        },
      },
    ],
    [actionLabel, busy, kind, onAsk, onBuildImage, onOpenCredentials, onOperate, targets],
  )

  const actionsNode = (
    <>
      {onlineSelected && onOpenTargetTool && (
        <Button
          size="sm"
          disabled={busy}
          onClick={() => onOpenTargetTool(onlineSelected)}
          title={`无需先添加目录项，直接进入 ${onlineSelected.cluster}/${onlineSelected.instance} 的${label}操作面板`}
        >
          直接操作当前目标（{onlineSelected.instance}）
        </Button>
      )}
      <Button size="sm" onClick={() => refresh((n) => n + 1)} disabled={busy}>
        刷新
      </Button>
      <Button
        size="sm"
        variant="primary"
        disabled={!rows || busy}
        onClick={() => {
          edit(fresh())
          setRemove(null)
        }}
      >
        登记{label}
      </Button>
    </>
  )

  const content = (
    <>
      {embedded ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs text-muted-foreground">
            {rows && <Badge variant="outline" className="font-mono">{rows.length} 条</Badge>}
            <span>手工登记可复用的{label}连接信息并绑定管理 Agent。</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">{actionsNode}</div>
        </div>
      ) : (
        <PageHeader
          title={`${label}目录`}
          badge={rows ? <Badge variant="outline" className="font-mono">{rows.length}</Badge> : undefined}
          description="保存可复用的连接信息并绑定管理 Agent；选中在线 Agent 后，可从资源进入该目标的实时操作。"
          actions={actionsNode}
        />
      )}

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {reports && <RepositoryReports key={reports.id} session={session} row={reports} onClose={() => setReports(null)} />}

      {draft && (
        <form
          data-assist-scope="asset-entry"
          className="card-surface space-y-3 p-4"
          onSubmit={(e) => {
            e.preventDefault()
            void save(draft, draft.id ? "update" : "create")
          }}
        >
          <h2 className="text-sm font-semibold">
            {draft.id ? "编辑" : "登记"}
            {label}
          </h2>
          <fieldset disabled={busy} className="grid gap-3 sm:grid-cols-2">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              显示名称
              <Input
                required
                maxLength={80}
                value={draft.name}
                onChange={(e) => edit({ ...draft, name: e.target.value })}
              />
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              环境
              <Input
                maxLength={80}
                value={draft.environment}
                onChange={(e) => edit({ ...draft, environment: e.target.value })}
              />
            </label>
            {cols.map(([key, field, hint, options, optional]) => (
              <label key={key} className="flex flex-col gap-1 text-xs text-muted-foreground">
                {field}
                {options ? (
                  <Select
                    value={draft.details[key] ?? options[0]}
                    onChange={(e) =>
                      edit({
                        ...draft,
                        details: {
                          ...draft.details,
                          [key]: e.target.value,
                          ...(key === "engine"
                            ? { port: ({ MySQL: "3306", MongoDB: "27017", PostgreSQL: "5432" })[e.target.value as "MySQL"] }
                            : {}),
                        },
                      })
                    }
                  >
                    {options.map((v) => (
                      <option key={v} value={v}>
                        {v}
                      </option>
                    ))}
                  </Select>
                ) : (
                  <Input
                    required={!optional}
                    maxLength={253}
                    placeholder={hint}
                    type={key === "port" ? "number" : "text"}
                    min={key === "port" ? 1 : undefined}
                    max={key === "port" ? 65535 : undefined}
                    value={draft.details[key] ?? ""}
                    onChange={(e) => edit({ ...draft, details: { ...draft.details, [key]: e.target.value } })}
                    className="font-mono"
                  />
                )}
              </label>
            ))}
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              管理 Agent
              <Select
                disabled={!!rows?.find((r) => r.id === draft.id)?.cluster}
                value={draft.cluster ? JSON.stringify([draft.cluster, draft.instance]) : ""}
                onChange={(e) => {
                  const [cluster, instance] = e.target.value ? JSON.parse(e.target.value) : ["", ""]
                  edit({ ...draft, cluster, instance })
                }}
              >
                <option value="">待接入（仅自己可见）</option>
                {targets.map((t) => (
                  <option key={t.key} value={JSON.stringify([t.cluster, t.instance])}>
                    {t.cluster}/{t.instance}
                    {t.status === "offline" ? " · 离线" : ""}
                  </option>
                ))}
              </Select>
            </label>
          </fieldset>
          <p className="text-xs text-muted-foreground">
            选择 Agent 后，该目标的授权用户共同维护这条资产。只登记连接位置，不填写密码或令牌。
          </p>
          <div className="flex gap-2">
            <Button type="submit" variant="primary" size="sm" disabled={busy}>
              保存
            </Button>
            <Button type="button" size="sm" disabled={busy} onClick={() => edit(null)}>
              取消
            </Button>
          </div>
        </form>
      )}

      {remove && (
        <div className="card-surface flex flex-wrap items-center gap-2 p-3 text-sm">
          <span>
            从资源目录移除「{remove.name}」？不会删除实际{label}。
          </span>
          <Button variant="danger" size="sm" disabled={busy} onClick={() => void save(remove, "delete")}>
            确认移除
          </Button>
          <Button size="sm" onClick={() => setRemove(null)}>
            取消
          </Button>
        </div>
      )}

      <FilterBar>
        <Input
          type="search"
          scale="sm"
          className="w-full sm:max-w-sm"
          aria-label="搜索资产"
          placeholder={
            kind === "database"
              ? "搜索实例、引擎或库名"
              : kind === "repository"
                ? "搜索仓库名、地址、分支或关联凭据"
                : "搜索仓库、镜像名或版本"
          }
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
      </FilterBar>

      {!rows && !error ? (
        <div role="status" className="space-y-2">
          <span className="sr-only">正在读取资源目录…</span>
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-36 w-full" />
        </div>
      ) : rows && visible.length === 0 ? (
        <EmptyState
          role="status"
          title={query ? "没有匹配的资源。" : `资源目录中暂无可见的${label}。`}
          action={query ? <Button size="sm" onClick={() => setQuery("")}>清空筛选</Button> : undefined}
        />
      ) : rows ? (
        <DataTable
          density="compact"
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-16rem)]"
          columnToggle
          columns={columns}
          data={visible}
          getRowId={(r) => r.id}
          paginate={visible.length > 20}
          initialPageSize={20}
          toolbarMeta={
            <span>
              匹配 <strong className="font-mono text-foreground">{visible.length}</strong> / {rows.length} 条{label}
            </span>
          }
          exportCsv={{
            filename: `doops-catalog-${kind}.csv`,
            columns: [
              { header: "ID", value: (r) => r.id },
              { header: "名称", value: (r) => r.name },
              { header: "集群", value: (r) => r.cluster ?? "" },
              { header: "实例", value: (r) => r.instance ?? "" },
            ],
          }}
        />
      ) : null}
    </>
  )

  if (embedded) {
    return <div className="min-w-0 space-y-4">{content}</div>
  }

  return <section className="min-h-0 flex-1 space-y-4 overflow-auto p-4">{content}</section>
}
