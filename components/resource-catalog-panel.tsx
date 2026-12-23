"use client"

import { useEffect, useMemo, useState } from "react"
import { assetGet, assetPost } from "@/lib/assets"
import { formatCatalogAssetAddress } from "@/lib/asset-agent-link"
import { assetKinds } from "@/lib/console-views"
import type { Session, Target } from "@/lib/client"
import { RepositoryReports } from "./repository-reports"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  FilterBar,
  Input,
  PageHeader,
  Select,
  Skeleton,
  StatusBanner,
  type ColumnDef,
  type DataTableRowAction,
  ConsolePage,
} from "./ui"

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
  credential_status?: "bound" | "ambiguous" | "missing_credential" | "public_no_credential"
  credential_name?: string
}

function resolveCatalogCredentialStatus(kind: ResourceKind, r: CatalogRow): CatalogRow["credential_status"] | "" {
  if (r.credential_status) return r.credential_status
  if (kind === "repository") {
    const ref = (r.details?.credential_ref ?? "").trim()
    if (ref) return "bound"
    const vis = (r.details?.visibility || (typeof r.attributes?.visibility === "string" ? r.attributes.visibility : "")).trim().toLowerCase()
    return vis === "public" ? "public_no_credential" : "missing_credential"
  }
  return ""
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
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [batchRemoveOpen, setBatchRemoveOpen] = useState(false)
  const [batchBusy, setBatchBusy] = useState(false)
  const [notice, setNotice] = useState("")
  const [agentFilter, setAgentFilter] = useState("")
  const [envFilter, setEnvFilter] = useState("")
  const [subFilter, setSubFilter] = useState("")
  const [repoStatusFilter, setRepoStatusFilter] = useState("")
  const [credFilter, setCredFilter] = useState<"" | "bound" | "missing">("")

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

  async function confirmBatchRemove() {
    if (batchBusy || selectedIds.length === 0 || !rows) return
    setBatchBusy(true)
    setError("")
    setNotice("")
    const picked = rows.filter((r) => selectedIds.includes(r.id))
    let ok = 0
    const failedIds: string[] = []
    const failures: string[] = []
    for (const r of picked) {
      try {
        await assetPost("catalog", { ...r, op: "delete" })
        ok++
      } catch (e) {
        failedIds.push(r.id)
        failures.push(`${r.name}：${e instanceof Error ? e.message : "移除失败"}`)
      }
    }
    setBatchBusy(false)
    setBatchRemoveOpen(false)
    setSelectedIds(failedIds)
    if (failures.length > 0) {
      setError(`批量移除部分失败（成功 ${ok}，失败 ${failures.length}）：${failures.join("；")}`)
    } else {
      setNotice(`已从目录移除 ${ok} 条${label}（未删除远端实际资源）。`)
    }
    refresh((x) => x + 1)
  }

  const envOptions = useMemo(
    () => [...new Set((rows ?? []).map((r) => r.environment).filter(Boolean))].sort(),
    [rows],
  )
  const agentOptions = useMemo(
    () => [...new Set((rows ?? []).map((r) => (r.cluster && r.instance ? `${r.cluster}/${r.instance}` : "")).filter(Boolean))].sort(),
    [rows],
  )
  const subOptions = useMemo(() => {
    const key = kind === "database" ? "engine" : kind === "repository" ? "provider" : ""
    if (!key) return []
    return [...new Set((rows ?? []).map((r) => r.details?.[key] || "").filter(Boolean))].sort()
  }, [kind, rows])

  const visible = useMemo(() => {
    const q = query.trim().toLowerCase()
    return (rows ?? []).filter((r) => {
      if (envFilter && r.environment !== envFilter) return false
      if (agentFilter === "__unassigned__") {
        if (r.cluster) return false
      } else if (agentFilter && `${r.cluster}/${r.instance}` !== agentFilter) {
        return false
      }
      if (kind === "database" && subFilter && (r.details?.engine || "") !== subFilter) return false
      if (kind === "repository" && subFilter && (r.details?.provider || "") !== subFilter) return false
      if (kind === "repository" && repoStatusFilter) {
        const st = typeof r.attributes?.repo_status === "string" ? r.attributes.repo_status : "active"
        if (repoStatusFilter === "archived" && st !== "archived") return false
        if (repoStatusFilter === "active" && st === "archived") return false
      }
      if ((kind === "database" || kind === "repository") && credFilter) {
        const cs = resolveCatalogCredentialStatus(kind, r)
        if (credFilter === "missing" && cs !== "missing_credential") return false
        if (credFilter === "bound" && cs !== "bound" && cs !== "ambiguous" && cs !== "public_no_credential") return false
      }
      if (!q) return true
      return [r.name, r.environment, r.cluster, r.instance, r.details?.default_branch, r.details?.credential_ref, r.credential_name, resourceAddress(r)]
        .join(" ")
        .toLowerCase()
        .includes(q)
    })
  }, [agentFilter, credFilter, envFilter, kind, query, repoStatusFilter, rows, subFilter])

  const missingCredCount = useMemo(() => {
    if (kind !== "database" && kind !== "repository") return 0
    return (rows ?? []).filter((r) => resolveCatalogCredentialStatus(kind, r) === "missing_credential").length
  }, [kind, rows])

  const actionLabel =
    kind === "database"
      ? "打开"
      : kind === "repository"
        ? "AI 操作"
        : "打开"

  const columns = useMemo<ColumnDef<CatalogRow, unknown>[]>(
    () => [
      {
        accessorKey: "name",
        header: ({ column }) => <DataTableColumnHeader column={column} title="名称 / 环境" />,
        meta: { label: "名称 / 环境", cellClassName: "whitespace-nowrap" },
        cell: ({ row }) => {
          const r = row.original
          const repoStatus = typeof r.attributes?.repo_status === "string" ? r.attributes.repo_status : ""
          const visibility = typeof r.attributes?.visibility === "string" ? r.attributes.visibility : ""
          return (
            <div className="flex items-center gap-1.5">
              <DataTableEllipsis maxWidth="sm" title={r.name} className="font-medium text-foreground">
                {r.name}
              </DataTableEllipsis>
              {r.environment && <Badge variant="outline">{r.environment}</Badge>}
              {kind === "database" && r.details?.engine && <Badge variant="outline">{r.details.engine}</Badge>}
              {kind === "repository" && r.details?.provider && <Badge variant="outline">{r.details.provider}</Badge>}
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
        meta: { label: "连接位置" },
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="md" mono title={resourceAddress(row.original)} className="text-xs">
            {resourceAddress(row.original)}
          </DataTableEllipsis>
        ),
      },
      {
        id: "agent",
        accessorFn: (r) => (r.cluster ? `${r.cluster}/${r.instance}` : ""),
        header: ({ column }) => <DataTableColumnHeader column={column} title="归属 Agent" />,
        meta: { label: "归属 Agent", cellClassName: "whitespace-nowrap" },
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
      ...(kind === "database" || kind === "repository"
        ? [
            {
              id: "credential_status",
              accessorFn: (r: CatalogRow) => resolveCatalogCredentialStatus(kind, r),
              header: "凭据状态",
              enableSorting: false,
              meta: { label: "凭据状态", cellClassName: "whitespace-nowrap" },
              cell: ({ row }: { row: { original: CatalogRow } }) => {
                const r = row.original
                const status = resolveCatalogCredentialStatus(kind, r)
                if (status === "bound") {
                  const name = r.credential_name || r.details?.credential_ref || "已绑凭据"
                  return <Badge variant="success" className="font-mono">{name}</Badge>
                }
                if (status === "ambiguous") {
                  return <Badge variant="outline">多凭据可选</Badge>
                }
                if (status === "public_no_credential") {
                  return <Badge variant="outline">公开免凭据</Badge>
                }
                if (status === "missing_credential") {
                  return (
                    <Badge
                      variant="warning"
                      title={
                        kind === "database"
                          ? "当前数据库尚未绑定可用的受管数据库凭据"
                          : "当前代码仓库尚未绑定有效的受管 Git 凭据"
                      }
                    >
                      缺凭据
                    </Badge>
                  )
                }
                return <span className="text-xs text-muted-foreground">—</span>
              },
            },
          ]
        : [
            {
              id: "credential_ref",
              accessorFn: (r: CatalogRow) => r.details?.credential_ref || "",
              header: "凭据引用",
              enableSorting: false,
              meta: { label: "凭据引用", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
              cell: ({ row }: { row: { original: CatalogRow } }) => row.original.details?.credential_ref || "—",
            },
          ]),
      {
        id: "actions",
        header: () => <span className="block text-right">操作</span>,
        enableSorting: false,
        meta: { align: "right", sticky: "right", hideable: false },
        cell: ({ row }) => {
          const r = row.original
          const target = targets.find(
            (t) => t.cluster === r.cluster && t.instance === r.instance && t.status !== "offline",
          )
          const overflow: DataTableRowAction[] = []
          if (kind !== "repository" && onAsk) {
            overflow.push({
              key: "ask",
              label: "AI 排查",
              disabled: !target || busy,
              onClick: () => target && onAsk(r, target),
            })
          }
          if (kind === "repository" && onBuildImage) {
            overflow.push({
              key: "build",
              label: "构建镜像",
              disabled: !target || busy,
              onClick: () => target && onBuildImage(r, target),
            })
          }
          if ((kind === "repository" || kind === "database") && onOpenCredentials) {
            overflow.push({
              key: "cred",
              label: kind === "repository" ? "Git 凭据" : "配置凭据",
              disabled: !target || busy,
              onClick: () => target && onOpenCredentials(r, target),
            })
          }
          if (kind === "repository") {
            overflow.push({
              key: "reports",
              label: "扫描报告",
              onClick: () => setReports(r),
            })
          }
          overflow.push({
            key: "edit",
            label: "编辑",
            disabled: busy,
            onClick: () => {
              edit({ ...r, details: { ...r.details } })
              setRemove(null)
            },
          })
          overflow.push({
            key: "delete",
            label: "移除目录项",
            destructive: true,
            separatorBefore: true,
            disabled: busy,
            onClick: () => {
              edit(null)
              setRemove(r)
            },
          })
          return (
            <DataTableRowActions
              primary={[
                {
                  key: "operate",
                  label: actionLabel,
                  variant: "primary",
                  disabled: !target || busy,
                  title: target ? undefined : "归属 Agent 当前离线或未绑定",
                  onClick: () => target && onOperate(r, target),
                },
              ]}
              items={overflow}
            />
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
      {notice && <StatusBanner tone="success">{notice}</StatusBanner>}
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
        {subOptions.length > 0 && (
          <Select
            scale="sm"
            aria-label={kind === "database" ? "按引擎筛选" : "按托管平台筛选"}
            value={subFilter}
            onChange={(e) => setSubFilter(e.target.value)}
          >
            <option value="">{kind === "database" ? "全部引擎" : "全部平台"}</option>
            {subOptions.map((opt) => (
              <option key={opt} value={opt}>{opt}</option>
            ))}
          </Select>
        )}
        {envOptions.length > 0 && (
          <Select scale="sm" aria-label="按环境筛选" value={envFilter} onChange={(e) => setEnvFilter(e.target.value)}>
            <option value="">全部环境</option>
            {envOptions.map((opt) => (
              <option key={opt} value={opt}>{opt}</option>
            ))}
          </Select>
        )}
        <Select scale="sm" aria-label="按归属 Agent 筛选" value={agentFilter} onChange={(e) => setAgentFilter(e.target.value)}>
          <option value="">全部归属 Agent</option>
          <option value="__unassigned__">待接入</option>
          {agentOptions.map((opt) => (
            <option key={opt} value={opt}>{opt}</option>
          ))}
        </Select>
        {(kind === "database" || kind === "repository") && (
          <Select
            scale="sm"
            aria-label="按凭据状态筛选"
            value={credFilter}
            onChange={(e) => setCredFilter(e.target.value as "" | "bound" | "missing")}
          >
            <option value="">全部凭据</option>
            <option value="bound">已绑凭据</option>
            <option value="missing">缺凭据{missingCredCount > 0 ? ` (${missingCredCount})` : ""}</option>
          </Select>
        )}
        {kind === "repository" && (
          <Select scale="sm" aria-label="按仓库状态筛选" value={repoStatusFilter} onChange={(e) => setRepoStatusFilter(e.target.value)}>
            <option value="">全部状态</option>
            <option value="active">正常</option>
            <option value="archived">已归档</option>
          </Select>
        )}
        <Input
          type="search"
          scale="sm"
          className="w-full sm:ml-auto sm:max-w-xs"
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
          title={query || subFilter || envFilter || agentFilter || repoStatusFilter || credFilter ? "没有匹配的资源。" : `资源目录中暂无可见的${label}。`}
          action={
            query || subFilter || envFilter || agentFilter || repoStatusFilter || credFilter ? (
              <Button
                size="sm"
                onClick={() => {
                  setQuery("")
                  setSubFilter("")
                  setEnvFilter("")
                  setAgentFilter("")
                  setRepoStatusFilter("")
                  setCredFilter("")
                }}
              >
                清空筛选
              </Button>
            ) : undefined
          }
        />
      ) : rows ? (
        <>
          <DataTable
            density="compact"
            stickyHeader
            maxHeightClassName="max-h-[calc(100dvh-16rem)]"
            columnToggle
            columns={columns}
            data={visible}
            getRowId={(r) => r.id}
            selectedIds={selectedIds}
            onSelectedIdsChange={setSelectedIds}
            selectionUnit={kind === "repository" ? "个仓库" : kind === "database" ? "个数据库" : "项"}
            batchBar={() => (
              <Button
                size="sm"
                variant="danger-outline"
                className="h-7 px-2 text-xs"
                disabled={batchBusy || busy}
                onClick={() => setBatchRemoveOpen(true)}
              >
                批量移除
              </Button>
            )}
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
                { header: "环境", value: (r) => r.environment ?? "" },
                { header: "连接位置", value: (r) => resourceAddress(r) },
                ...(kind === "database"
                  ? [{ header: "引擎", value: (r: CatalogRow) => r.details?.engine ?? "" }]
                  : kind === "repository"
                    ? [
                        { header: "托管平台", value: (r: CatalogRow) => r.details?.provider ?? "" },
                        { header: "默认分支", value: (r: CatalogRow) => r.details?.default_branch ?? "" },
                        { header: "凭据引用名", value: (r: CatalogRow) => r.details?.credential_ref ?? "" },
                      ]
                    : []),
                { header: "集群", value: (r) => r.cluster ?? "" },
                { header: "实例", value: (r) => r.instance ?? "" },
              ],
            }}
          />
          <Dialog open={batchRemoveOpen} onOpenChange={(open) => { if (!open && !batchBusy) setBatchRemoveOpen(false) }}>
            <DialogContent>
              <DialogHeader>
                <DialogTitle>确认批量移除{label}目录项？</DialogTitle>
                <DialogDescription>
                  将从 DoOps 资源目录移除所选 <strong>{selectedIds.length}</strong> 条登记，不会删除远端实际{label}或凭据。
                </DialogDescription>
              </DialogHeader>
              <DialogFooter>
                <Button size="sm" disabled={batchBusy} onClick={() => setBatchRemoveOpen(false)}>取消</Button>
                <Button size="sm" variant="danger" disabled={batchBusy} onClick={() => void confirmBatchRemove()}>
                  {batchBusy ? "正在移除…" : "确认批量移除"}
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        </>
      ) : null}
    </>
  )

  return (
    <ConsolePage embedded={embedded} contentClassName="space-y-4">
      {content}
    </ConsolePage>
  )
}
