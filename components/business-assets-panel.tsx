"use client"

import { useEffect, useId, useRef, useState, type FormEvent } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { assetRequest } from "@/lib/assets"
import { buildBusinessWebsitePrompt, formatBusinessWebsiteUrl } from "@/lib/asset-agent-link"
import { formatDateTime } from "@/lib/format"
import {
  Badge,
  Button,
  EmptyState,
  FilterBar,
  Input,
  Modal,
  PageHeader,
  Select,
  Skeleton,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui"

export type BusinessDeployment = {
  cluster: string
  instance: string
  namespace: string
  application: string
  database: string
  verified_at: string
}

export type BusinessWebsite = {
  name: string
  environment?: string
  scheme: "https" | "http" | string
  domain: string
  path: string
  cluster?: string
  instance?: string
}

export type BusinessSystem = {
  asset_id: string
  name: string
  owner: string
  active: boolean
  revision: number
  deployments: BusinessDeployment[]
  websites?: BusinessWebsite[]
}

type DatabaseOption = {
  id: string
  name: string
  details?: { database?: string }
}

type Props = {
  session: Session
  targets: Target[]
  onOpenDeployment?: (system: BusinessSystem, deployment: BusinessDeployment, target: Target, tab: "ask" | "terminal" | "k8s") => void
  onOpenWebsite?: (system: BusinessSystem, website: BusinessWebsite, target: Target, mode: "website" | "ask") => void
}

const sourceKey = (cluster: string, instance: string) => JSON.stringify([cluster, instance])
const edgeKey = (d: Omit<BusinessDeployment, "verified_at">) => JSON.stringify([d.cluster, d.instance, d.namespace, d.application, d.database])
const normalizeSitePath = (raw: string) => {
  const trimmed = raw.trim() || "/"
  return trimmed.startsWith("/") ? trimmed : `/${trimmed}`
}
const siteKey = (w: BusinessWebsite) =>
  JSON.stringify([
    (w.scheme === "http" ? "http" : "https"),
    w.domain.trim().toLowerCase().replace(/\.$/, ""),
    normalizeSitePath(w.path || "/"),
    w.cluster ?? "",
    w.instance ?? "",
  ])

export function BusinessAssetsPanel({ session, targets, onOpenDeployment, onOpenWebsite }: Props) {
  const admin = sessionIsAdmin(session)
  const scope = admin ? [] : targets.map((t) => sourceKey(t.cluster, t.instance)).sort()
  const identity = JSON.stringify([session.gateway, session.username, session.tokenId, session.issuedAt, admin, scope])
  return <Ledger key={identity} session={session} targets={targets} onOpenDeployment={onOpenDeployment} onOpenWebsite={onOpenWebsite} />
}

function Ledger({ session, targets, onOpenDeployment, onOpenWebsite }: Props) {
  const admin = sessionIsAdmin(session)
  const [systems, setSystems] = useState<BusinessSystem[] | null>(null)
  const [dbSuggestions, setDbSuggestions] = useState<string[]>([])
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [query, setQuery] = useState("")
  const [version, setVersion] = useState(0)
  const [editor, setEditor] = useState<{ system?: BusinessSystem } | null>(null)
  const [confirmDelete, setConfirmDelete] = useState<BusinessSystem | null>(null)
  const [deleting, setDeleting] = useState(false)

  const onlineBySource = new Map(
    targets.filter((t) => t.status !== "offline").map((t) => [sourceKey(t.cluster, t.instance), t]),
  )

  function refresh() {
    setError("")
    setSystems(null)
    setConfirmDelete(null)
    setVersion((v) => v + 1)
  }

  useEffect(() => {
    let current = true
    assetRequest<{ systems: BusinessSystem[] }>("systems")
      .then((result) => {
        if (!Array.isArray(result.systems)) throw new Error("Gateway 返回的系统列表无效")
        if (current) setSystems(result.systems)
      })
      .catch((cause) => {
        if (current) setError(cause instanceof Error ? cause.message : String(cause))
      })

    if (admin) {
      assetRequest<{ records?: DatabaseOption[] }>("catalog", undefined, new URLSearchParams({ kind: "database" }))
        .then((res) => {
          if (!current || !Array.isArray(res.records)) return
          const names = Array.from(
            new Set(
              res.records
                .flatMap((r) => [r.details?.database?.trim() || "", r.name.trim()])
                .filter(Boolean),
            ),
          )
          setDbSuggestions(names)
        })
        .catch(() => {
          // Optional database autocomplete list; manual entry remains available.
        })
    }

    return () => {
      current = false
    }
  }, [admin, version])

  async function handleDelete(system: BusinessSystem) {
    if (!admin || deleting) return
    setDeleting(true)
    setError("")
    try {
      await assetRequest("systems", {
        action: "delete",
        asset_id: system.asset_id,
        expected_revision: system.revision,
      })
      setConfirmDelete(null)
      setNotice(`已删除业务系统 ${system.name} (${system.asset_id})`)
      refresh()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setDeleting(false)
    }
  }

  const term = query.trim().toLowerCase()
  const filtered = systems?.filter((s) => {
    const websites = s.websites ?? []
    return [
      s.asset_id,
      s.name,
      s.owner,
      ...websites.flatMap((w) => [w.name, w.environment ?? "", w.domain, w.path, w.cluster ?? "", w.instance ?? ""]),
      ...s.deployments.flatMap((d) => [d.cluster, d.instance, d.namespace, d.application, d.database]),
    ].some((field) => field.toLowerCase().includes(term))
  })

  return (
    <section aria-label="业务系统与网站资产" className="min-w-0 space-y-4">
      <PageHeader
        title="业务系统与网站"
        badge={systems ? <Badge variant="outline" className="font-mono">{systems.length}</Badge> : undefined}
        description="统一管理业务系统、关联网站入口、集群部署与数据库依赖；可直接从关联网站进入站点运维或 AI 排查。"
        actions={
          <>
            <Button size="sm" onClick={refresh} disabled={!systems && !error}>
              刷新
            </Button>
            {admin && (
              <Button
                size="sm"
                variant="primary"
                disabled={!systems}
                onClick={() => {
                  setNotice("")
                  setConfirmDelete(null)
                  setEditor({})
                }}
              >
                登记系统
              </Button>
            )}
          </>
        }
      />

      {notice && (
        <p role="status" className="break-all text-sm text-success">
          {notice}
        </p>
      )}

      {error ? (
        <StatusBanner tone="error" className="flex flex-wrap items-center gap-2">
          <span>{error}</span>
          <Button size="sm" onClick={refresh}>
            重新读取
          </Button>
        </StatusBanner>
      ) : !systems ? (
        <div role="status" className="space-y-2.5">
          <span className="sr-only">正在读取业务系统…</span>
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
        </div>
      ) : null}

      {systems && (
        <>
          <FilterBar>
            <Input
              type="search"
              scale="sm"
              className="w-full sm:w-80"
              aria-label="搜索业务系统与网站"
              placeholder="搜索系统编号、名称、域名、负责人或数据库"
              value={query}
              onChange={(ev) => setQuery(ev.target.value)}
            />
          </FilterBar>

          {filtered?.length ? (
            <div className="divide-y rounded-lg border bg-card">
              {filtered.map((s) => {
                const websites = s.websites ?? []
                const isConfirmingDelete = confirmDelete?.asset_id === s.asset_id
                return (
                  <details className="min-w-0 p-3" key={s.asset_id} open={filtered.length === 1}>
                    <summary className="cursor-pointer break-words text-sm">
                      <strong>{s.name}</strong>{" "}
                      <span className="break-all font-mono text-xs text-muted-foreground">{s.asset_id}</span> ·{" "}
                      {s.active ? "在役" : "退役"} · {s.owner} ·{" "}
                      <span className="text-xs text-muted-foreground">
                        {websites.length} 个网站 / {s.deployments.length} 项部署
                      </span>
                    </summary>

                    <div className="mt-3 space-y-4">
                      {admin && (
                        <div className="flex flex-wrap items-center justify-end gap-2">
                          {isConfirmingDelete ? (
                            <div className="flex flex-wrap items-center gap-2 text-xs">
                              <span className="text-destructive">确认删除系统「{s.name}」及其全部网站与部署关系？</span>
                              <Button
                                size="sm"
                                variant="danger"
                                disabled={deleting}
                                onClick={() => void handleDelete(s)}
                              >
                                {deleting ? "正在删除…" : "确认删除"}
                              </Button>
                              <Button size="sm" disabled={deleting} onClick={() => setConfirmDelete(null)}>
                                取消
                              </Button>
                            </div>
                          ) : (
                            <>
                              <Button
                                size="sm"
                                onClick={() => {
                                  setNotice("")
                                  setConfirmDelete(null)
                                  setEditor({ system: s })
                                }}
                              >
                                编辑系统
                              </Button>
                              <Button
                                size="sm"
                                variant="danger-outline"
                                onClick={() => {
                                  setNotice("")
                                  setConfirmDelete(s)
                                }}
                              >
                                删除系统
                              </Button>
                            </>
                          )}
                        </div>
                      )}

                      <div className="space-y-2">
                        <h3 className="text-sm font-semibold">关联网站入口（{websites.length}）</h3>
                        {websites.length ? (
                          <Table>
                            <TableHeader>
                              <TableRow className="hover:bg-transparent">
                                <TableHead className="px-2 py-1.5">站点名称 / 环境</TableHead>
                                <TableHead className="px-2 py-1.5">访问地址</TableHead>
                                <TableHead className="px-2 py-1.5">绑定 Agent</TableHead>
                                {onOpenWebsite && <TableHead className="px-2 py-1.5">操作</TableHead>}
                              </TableRow>
                            </TableHeader>
                            <TableBody>
                              {websites.map((w) => {
                                const onlineTarget =
                                  w.cluster && w.instance
                                    ? onlineBySource.get(sourceKey(w.cluster, w.instance))
                                    : undefined
                                const disabledHint =
                                  !w.cluster || !w.instance
                                    ? "该网站尚未绑定受管 Agent 目标"
                                    : !onlineTarget
                                      ? `目标 ${w.cluster}/${w.instance} 当前离线`
                                      : undefined
                                return (
                                  <TableRow key={siteKey(w)} className="break-all">
                                    <TableCell className="p-2">
                                      <div className="flex flex-wrap items-center gap-1.5">
                                        <span className="font-medium text-foreground">{w.name}</span>
                                        {w.environment && <Badge variant="outline">{w.environment}</Badge>}
                                      </div>
                                    </TableCell>
                                    <TableCell className="p-2 font-mono text-xs">
                                      {formatBusinessWebsiteUrl(w)}
                                    </TableCell>
                                    <TableCell className="p-2 text-xs text-muted-foreground">
                                      {w.cluster && w.instance ? `${w.cluster}/${w.instance}` : "未绑定（仅台账）"}
                                    </TableCell>
                                    {onOpenWebsite && (
                                      <TableCell className="p-2">
                                        <div className="flex flex-wrap gap-1">
                                          <Button
                                            size="sm"
                                            variant="primary"
                                            disabled={!onlineTarget}
                                            title={disabledHint ?? `前往 ${w.cluster}/${w.instance} 站点运维`}
                                            onClick={() => onlineTarget && onOpenWebsite(s, w, onlineTarget, "website")}
                                          >
                                            站点运维
                                          </Button>
                                          <Button
                                            size="sm"
                                            disabled={!onlineTarget}
                                            title={disabledHint ?? buildBusinessWebsitePrompt(s, w)}
                                            onClick={() => onlineTarget && onOpenWebsite(s, w, onlineTarget, "ask")}
                                          >
                                            AI 排查
                                          </Button>
                                        </div>
                                      </TableCell>
                                    )}
                                  </TableRow>
                                )
                              })}
                            </TableBody>
                          </Table>
                        ) : (
                          <p className="text-xs text-muted-foreground">
                            {admin ? "尚未登记关联网站，可点击「编辑系统」统一添加。" : "当前可见范围下没有关联网站入口。"}
                          </p>
                        )}
                      </div>

                      <div className="space-y-2">
                        <h3 className="text-sm font-semibold">部署与数据库依赖（{s.deployments.length}）</h3>
                        {s.deployments.length ? (
                          <Table>
                            <TableHeader>
                              <TableRow className="hover:bg-transparent">
                                {[
                                  "目标 / 命名空间",
                                  "应用",
                                  "依赖数据库",
                                  "人工核验时间",
                                  ...(onOpenDeployment ? ["Agent 联动"] : []),
                                ].map((title) => (
                                  <TableHead key={title} className="px-2 py-1.5">
                                    {title}
                                  </TableHead>
                                ))}
                              </TableRow>
                            </TableHeader>
                            <TableBody>
                              {s.deployments.map((d) => {
                                const onlineTarget = onlineBySource.get(sourceKey(d.cluster, d.instance))
                                return (
                                  <TableRow key={edgeKey(d)} className="break-all">
                                    <TableCell className="p-2">
                                      {d.cluster}/{d.instance}
                                      <small className="block text-muted-foreground">{d.namespace}</small>
                                    </TableCell>
                                    <TableCell className="p-2">{d.application}</TableCell>
                                    <TableCell className="p-2">{d.database || "未登记"}</TableCell>
                                    <TableCell className="p-2">
                                      <time dateTime={d.verified_at}>{formatDateTime(d.verified_at)}</time>
                                    </TableCell>
                                    {onOpenDeployment && (
                                      <TableCell className="p-2">
                                        <div className="flex flex-wrap gap-1">
                                          <Button
                                            size="sm"
                                            variant="primary"
                                            disabled={!onlineTarget}
                                            onClick={() => onlineTarget && onOpenDeployment(s, d, onlineTarget, "ask")}
                                          >
                                            AI 排查
                                          </Button>
                                          <Button
                                            size="sm"
                                            disabled={!onlineTarget || onlineTarget.kubernetes_available === false}
                                            onClick={() => onlineTarget && onOpenDeployment(s, d, onlineTarget, "k8s")}
                                          >
                                            K8s
                                          </Button>
                                          <Button
                                            size="sm"
                                            variant="ghost"
                                            disabled={!onlineTarget}
                                            onClick={() => onlineTarget && onOpenDeployment(s, d, onlineTarget, "terminal")}
                                          >
                                            终端
                                          </Button>
                                        </div>
                                      </TableCell>
                                    )}
                                  </TableRow>
                                )
                              })}
                            </TableBody>
                          </Table>
                        ) : (
                          <p className="text-xs text-muted-foreground">尚未登记部署关系。</p>
                        )}
                      </div>
                    </div>
                  </details>
                )
              })}
            </div>
          ) : (
            <EmptyState
              role="status"
              title={term ? "没有匹配的业务系统。" : admin ? "尚未登记业务系统。" : "当前账号没有可见的业务系统。"}
              action={term ? <Button size="sm" onClick={() => setQuery("")}>清空筛选</Button> : undefined}
            />
          )}
        </>
      )}

      {editor && admin && (
        <Modal
          open
          onClose={() => setEditor(null)}
          size="lg"
          title={editor.system ? "编辑业务系统与关联网站" : "登记业务系统与关联网站"}
          description="网站入口、部署关系与数据库依赖统一归属当前业务系统。"
        >
          <SystemForm
            system={editor.system}
            targets={targets}
            dbSuggestions={dbSuggestions}
            onCancel={() => setEditor(null)}
            onReload={() => {
              setEditor(null)
              refresh()
            }}
            onSaved={(id) => {
              setEditor(null)
              setQuery("")
              setNotice(`已保存业务系统 ${id}`)
              refresh()
            }}
          />
        </Modal>
      )}
    </section>
  )
}

function SystemForm({
  system,
  targets,
  dbSuggestions,
  onCancel,
  onSaved,
  onReload,
}: {
  system?: BusinessSystem
  targets: Target[]
  dbSuggestions: string[]
  onCancel: () => void
  onSaved: (id: string) => void
  onReload: () => void
}) {
  const dbListId = useId()
  const [websiteRows, setWebsiteRows] = useState(() =>
    (system?.websites ?? []).map((w, index) => ({ id: index, initial: w })),
  )
  const [rows, setRows] = useState(() =>
    (system?.deployments ?? []).map((d, index) => ({ id: index, initial: d })),
  )
  const nextSiteId = useRef(websiteRows.length)
  const nextDepId = useRef(rows.length)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  const sources = new Map(
    targets.filter((t) => t.cluster && t.instance).map((t) => [sourceKey(t.cluster, t.instance), t]),
  )

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const data = new FormData(event.currentTarget)
    const field = (name: string) => String(data.get(name) ?? "").trim()

    const websites: BusinessWebsite[] = websiteRows.map(({ id }) => {
      const binding = field(`site-source-${id}`)
      const [cluster, instance] = binding ? (JSON.parse(binding) as [string, string]) : ["", ""]
      const scheme = field(`site-scheme-${id}`) === "http" ? "http" : "https"
      return {
        name: field(`site-name-${id}`),
        environment: field(`site-env-${id}`),
        scheme,
        domain: field(`site-domain-${id}`).replace(/^https?:\/\//i, "").replace(/\/+$/, ""),
        path: normalizeSitePath(field(`site-path-${id}`)),
        cluster,
        instance,
      }
    })

    for (const w of websites) {
      if (!w.domain || /[\s@?#]/.test(w.domain) || w.domain.includes("/")) {
        setError(`网站域名「${w.domain || w.name}」格式无效，请只填写主机名（例如 app.example.com）。`)
        return
      }
    }
    if (new Set(websites.map(siteKey)).size !== websites.length) {
      setError("存在重复的网站入口（同一协议、域名、路径和目标），请移除重复项。")
      return
    }

    const deployments = rows.map(({ id }) => {
      const [cluster, instance] = JSON.parse(field(`source-${id}`)) as [string, string]
      return {
        cluster,
        instance,
        namespace: field(`namespace-${id}`),
        application: field(`application-${id}`),
        database: field(`database-${id}`),
      }
    })
    if (new Set(deployments.map(edgeKey)).size !== deployments.length) {
      setError("存在相同的部署与数据库关系，请移除重复行。")
      return
    }

    const value = {
      asset_id: field("asset_id"),
      name: field("name"),
      owner: field("owner"),
      active: field("active") === "true",
      deployments,
      websites,
    }
    setError("")
    setBusy(true)
    try {
      await assetRequest(
        "systems",
        system
          ? { action: "update", system: value, expected_revision: system.revision }
          : { action: "create", system: value },
      )
      onSaved(value.asset_id)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form data-assist-scope="asset-entry" onSubmit={save} className="space-y-5">
      <datalist id={dbListId}>
        {dbSuggestions.map((db) => (
          <option key={db} value={db} />
        ))}
      </datalist>

      <fieldset disabled={busy} className="grid gap-3 text-sm sm:grid-cols-2 [&_label]:grid [&_label]:gap-1">
        <label>
          系统编号
          <Input name="asset_id" required readOnly={Boolean(system)} maxLength={128} defaultValue={system?.asset_id} />
        </label>
        <label>
          系统名称
          <Input name="name" required maxLength={256} defaultValue={system?.name} />
        </label>
        <label>
          负责人
          <Input name="owner" required maxLength={256} defaultValue={system?.owner} />
        </label>
        <label>
          服役状态
          <Select name="active" defaultValue={String(system?.active ?? true)}>
            <option value="true">在役</option>
            <option value="false">退役</option>
          </Select>
        </label>
      </fieldset>

      <div className="space-y-2">
        <h4 className="text-sm font-semibold">关联网站入口</h4>
        <p className="text-xs text-muted-foreground">
          填写站点域名与路径；绑定受管 Agent 后，可在列表中一键跳转 DoWeb 站点运维或 AI 排查。
        </p>
        {websiteRows.map(({ id, initial: w }, index) => {
          const binding = w.cluster && w.instance ? sourceKey(w.cluster, w.instance) : ""
          return (
            <fieldset
              key={id}
              disabled={busy}
              className="grid min-w-0 gap-2 rounded-lg bg-muted/25 p-3 text-sm sm:grid-cols-3 [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1"
            >
              <legend className="px-1 text-xs">网站 {index + 1}</legend>
              <label>
                站点名称
                <Input name={`site-name-${id}`} required maxLength={128} placeholder="例如 门户首页" defaultValue={w.name} />
              </label>
              <label>
                环境（可选）
                <Input name={`site-env-${id}`} maxLength={64} placeholder="生产 / 预发" defaultValue={w.environment ?? ""} />
              </label>
              <label>
                协议
                <Select name={`site-scheme-${id}`} defaultValue={w.scheme === "http" ? "http" : "https"}>
                  <option value="https">https</option>
                  <option value="http">http</option>
                </Select>
              </label>
              <label className="sm:col-span-2">
                域名
                <Input name={`site-domain-${id}`} required maxLength={253} placeholder="app.example.com" defaultValue={w.domain} />
              </label>
              <label>
                路径
                <Input name={`site-path-${id}`} maxLength={253} placeholder="/" defaultValue={w.path || "/"} />
              </label>
              <label className="sm:col-span-2">
                绑定 Agent（可选）
                <Select name={`site-source-${id}`} defaultValue={binding}>
                  <option value="">暂不绑定（仅台账记录）</option>
                  {binding && !sources.has(binding) && (
                    <option value={binding}>
                      {w.cluster}/{w.instance}（原登记来源）
                    </option>
                  )}
                  {Array.from(sources, ([key, t]) => (
                    <option key={key} value={key}>
                      {t.cluster}/{t.instance}
                      {t.status === "offline" ? "（离线）" : ""}
                    </option>
                  ))}
                </Select>
              </label>
              <div className="flex items-end">
                <Button
                  type="button"
                  size="sm"
                  onClick={() => setWebsiteRows((old) => old.filter((r) => r.id !== id))}
                >
                  移除网站
                </Button>
              </div>
            </fieldset>
          )
        })}
        <Button
          type="button"
          size="sm"
          disabled={busy}
          onClick={() => {
            const id = nextSiteId.current++
            setWebsiteRows((old) => [
              ...old,
              { id, initial: { name: "", environment: "", scheme: "https", domain: "", path: "/", cluster: "", instance: "" } },
            ])
          }}
        >
          添加网站入口
        </Button>
      </div>

      <div className="space-y-2">
        <h4 className="text-sm font-semibold">部署与数据库依赖</h4>
        <p className="text-xs text-muted-foreground">
          请核对所选 Agent 下的命名空间、应用及数据库；保存新关系时会记录人工核验人与时间。
        </p>
        {rows.map(({ id, initial: d }, index) => {
          const binding = d.cluster ? sourceKey(d.cluster, d.instance) : ""
          return (
            <fieldset
              key={id}
              disabled={busy}
              className="grid min-w-0 gap-2 rounded-lg bg-muted/25 p-3 text-sm sm:grid-cols-2 [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1"
            >
              <legend className="px-1 text-xs">关系 {index + 1}</legend>
              <label>
                来源目标
                <Select name={`source-${id}`} required defaultValue={binding}>
                  <option value="">选择 Agent 目标</option>
                  {binding && !sources.has(binding) && (
                    <option value={binding}>
                      {d.cluster}/{d.instance}（原登记来源）
                    </option>
                  )}
                  {Array.from(sources, ([key, t]) => (
                    <option key={key} value={key}>
                      {t.cluster}/{t.instance}
                      {t.status === "offline" ? "（离线）" : ""}
                    </option>
                  ))}
                </Select>
              </label>
              <label>
                命名空间
                <Input name={`namespace-${id}`} required maxLength={63} defaultValue={d.namespace} />
              </label>
              <label>
                应用标识
                <Input name={`application-${id}`} required maxLength={128} defaultValue={d.application} />
              </label>
              <label>
                依赖数据库（可选）
                <Input name={`database-${id}`} maxLength={128} list={dbListId} defaultValue={d.database} />
              </label>
              <Button
                type="button"
                size="sm"
                className="justify-self-start"
                onClick={() => setRows((old) => old.filter((r) => r.id !== id))}
              >
                移除此关系
              </Button>
            </fieldset>
          )
        })}
        <Button
          type="button"
          size="sm"
          disabled={busy || !sources.size}
          onClick={() => {
            const id = nextDepId.current++
            setRows((old) => [
              ...old,
              { id, initial: { cluster: "", instance: "", namespace: "", application: "", database: "", verified_at: "" } },
            ])
          }}
        >
          添加部署关系
        </Button>
        {!sources.size && <p className="text-xs text-muted-foreground">当前没有可选目标，仍可登记系统基本信息与网站入口。</p>}
      </div>

      {error && (
        <StatusBanner tone="error" className="space-y-2">
          <p>{error}</p>
          <Button type="button" size="sm" onClick={onReload}>
            放弃草稿并重新读取
          </Button>
        </StatusBanner>
      )}

      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" variant="primary" disabled={busy}>
          {busy ? "正在保存…" : "保存系统"}
        </Button>
        <Button type="button" size="sm" disabled={busy} onClick={onCancel}>
          取消
        </Button>
      </div>
    </form>
  )
}
