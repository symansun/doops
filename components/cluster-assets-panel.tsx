"use client"

import { RefreshCw } from "lucide-react"
import { useCallback, useEffect, useMemo, useState } from "react"
import { assetGet, assetPost, fetchMachines, fetchSystems } from "@/lib/assets"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { formatDateTime } from "@/lib/format"
import { targetClusterAvailable } from "@/lib/gateway"
import {
  buildClusterProjectOverview,
  extractK8sClusterArtifact,
  findK8sClusterSkillSlug,
  formatMillicores,
  type BusinessSystemLinkInput,
  type ClusterInventorySourceRef,
  type K8sClusterInspectionArtifact,
  type MachineLinkInput,
} from "@/lib/k8s-cluster-summary"
import {
  fetchMonitorRunDetail,
  fetchMonitorRuns,
  formatBytesCompact,
  triggerMonitorRun,
} from "@/lib/monitor-engine"
import { fetchPlatformSkills } from "@/lib/skills-registry"
import {
  Badge,
  Button,
  Card,
  CardContent,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  EmptyState,
  FilterBar,
  Inline,
  Input,
  PageHeader,
  SegmentedControl,
  Select,
  Skeleton,
  StatusBanner,
  type DataTableRowAction,
} from "./ui"
import type { AssetPage, ClusterListState, ClusterSourcePage, RenderAssetTargetAction } from "./asset-inventory"
import { AssetNodeLinks } from "./asset-node-links"

type NamespaceRecord = { name: string; verified_at?: string; scope: "list_pods" | "list_namespaces" }
type ClusterRecord = ClusterInventorySourceRef & { namespaces: NamespaceRecord[] }
type Profile = { id: string; name: string; environment: string; contact: string; revision: number }
const emptyProfile: Profile = { id: "", name: "", environment: "", contact: "", revision: 0 }
type ImportInput = { asset_id: string; name: string; cluster: string; instance: string; namespace?: string }
const emptyForm = { id: "", name: "", target: "", namespace: "" }

type ClusterViewTab = "projects" | "nodes" | "anomalies" | "sources"
type ProjectScopeFilter = "project" | "abnormal" | "system" | "empty" | "all"

const observedTime = (value?: string) => formatDateTime(value)

function UsageMeter({ pct, detail }: { pct?: number | null; detail?: string }) {
  if (pct == null || !Number.isFinite(pct)) {
    return <span className="font-mono text-xs text-muted-foreground">{detail || "—"}</span>
  }
  const clamped = Math.max(0, Math.min(100, pct))
  const tone = clamped >= 90 ? "bg-destructive" : clamped >= 80 ? "bg-warning" : "bg-primary"
  return (
    <div className="min-w-24 space-y-1">
      <div className="flex items-center justify-between gap-2 font-mono text-xs tabular-nums">
        <span className="font-medium text-foreground">{clamped.toFixed(1)}%</span>
        {detail && <span className="max-w-24 truncate text-2xs text-muted-foreground" title={detail}>{detail}</span>}
      </div>
      <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
        <div className={`h-full rounded-full ${tone}`} style={{ width: `${Math.max(2, clamped)}%` }} />
      </div>
    </div>
  )
}

function projectStatusBadge(status: "critical" | "warning" | "pass" | "empty") {
  if (status === "critical") return <Badge variant="danger">严重</Badge>
  if (status === "warning") return <Badge variant="warning">告警</Badge>
  if (status === "empty") return <Badge variant="outline">空置</Badge>
  return <Badge variant="success">正常</Badge>
}

export function ClusterAssetsPanel({
  session,
  targets,
  selectedTarget,
  initialPage,
  onOpenTargetK8s,
  onOpenNamespaceK8s,
  onAskNamespace,
  onOpenInspection,
  renderTargetAction,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  onOpenTargetK8s?: (target: Target) => void
  onOpenNamespaceK8s?: (target: Target, namespace: string, origin: AssetPage) => void
  onAskNamespace?: (target: Target, clusterName: string, namespace: string, systemNames: string[], origin: AssetPage) => void
  onOpenInspection?: (runId?: string) => void
  initialPage?: ClusterListState
  renderTargetAction: RenderAssetTargetAction
}) {
  const [records, setRecords] = useState<ClusterRecord[]>([])
  const [profiles, setProfiles] = useState<Profile[]>([])
  const [systems, setSystems] = useState<BusinessSystemLinkInput[]>([])
  const [machines, setMachines] = useState<MachineLinkInput[]>([])
  const [k8sSkillSlug, setK8sSkillSlug] = useState("")
  const [artifactsBySource, setArtifactsBySource] = useState<Record<string, K8sClusterInspectionArtifact | null>>({})
  const [telemetryLoading, setTelemetryLoading] = useState(false)
  const [inspectingSource, setInspectingSource] = useState("")

  const [selectedAssetId, setSelectedAssetId] = useState("")
  const [activeTab, setActiveTab] = useState<ClusterViewTab>("projects")
  const [projectScope, setProjectScope] = useState<ProjectScopeFilter>("project")
  const [query, setQuery] = useState(initialPage?.query ?? "")

  const [editor, setEditor] = useState<Profile | null>(null)
  const [confirm, setConfirm] = useState<{ profile: Profile; source?: ClusterRecord } | null>(null)
  const [reading, setReading] = useState(true)
  const [readError, setReadError] = useState("")
  const [form, setForm] = useState({ ...emptyForm })
  const [open, setOpen] = useState(false)
  const [attaching, setAttaching] = useState(false)
  const [expanded, setExpanded] = useState(() => new Set(initialPage?.expanded))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [preview, setPreview] = useState<{ input: ImportInput; namespaces: NamespaceRecord[] } | null>(null)

  const online = useMemo(() => targets.filter((target) => target.status !== "offline"), [targets])
  const admin = sessionIsAdmin(session)

  const loadTelemetryForSources = useCallback(
    async (sources: ClusterRecord[], resolvedSlug: string) => {
      if (!sources.length) {
        setArtifactsBySource({})
        return
      }
      setTelemetryLoading(true)
      try {
        const entries = await Promise.all(
          sources.map(async (src) => {
            const key = `${src.cluster}/${src.instance}`
            try {
              const { runs } = await fetchMonitorRuns(session, {
                limit: 20,
                cluster: src.cluster,
                instance: src.instance,
              })
              const candidateRuns = runs.filter(
                (r) =>
                  r.status !== "running" &&
                  (!resolvedSlug || !r.skills?.length || r.skills.includes(resolvedSlug)),
              )
              for (const run of candidateRuns.slice(0, 4)) {
                const detail = await fetchMonitorRunDetail(session, run.id)
                const artifact = extractK8sClusterArtifact(detail, src.cluster, src.instance)
                if (artifact) return [key, artifact] as const
              }
              return [key, null] as const
            } catch {
              return [key, null] as const
            }
          }),
        )
        setArtifactsBySource(Object.fromEntries(entries))
      } finally {
        setTelemetryLoading(false)
      }
    },
    [session],
  )

  const read = useCallback(async () => {
    setReading(true)
    setReadError("")
    try {
      const [{ clusters }, { profiles: profileRows }, sysRes, machRes, skillRes] = await Promise.all([
        assetGet<{ clusters: ClusterRecord[] }>("clusters"),
        assetGet<{ profiles: Profile[] }>("cluster-profiles"),
        fetchSystems().catch(() => []),
        fetchMachines().catch(() => []),
        fetchPlatformSkills(session).catch(() => ({ skills: [] })),
      ])
      setProfiles(profileRows)
      setRecords(clusters)
      setSystems(sysRes)
      setMachines(machRes)
      const slug = findK8sClusterSkillSlug(skillRes.skills ?? [])
      setK8sSkillSlug(slug)
      void loadTelemetryForSources(clusters, slug)
    } catch (reason) {
      setRecords([])
      setProfiles([])
      setReadError((reason as Error).message)
    } finally {
      setReading(false)
    }
  }, [loadTelemetryForSources, session])

  useEffect(() => {
    void read()
  }, [read])

  function toggleDetail(key: string, show: boolean) {
    setExpanded((previous) => {
      const next = new Set(previous)
      if (show) next.add(key)
      else next.delete(key)
      return next
    })
  }

  function start(record?: ClusterRecord, pending?: Profile) {
    setEditor(null)
    setConfirm(null)
    setAttaching(!!pending)
    const target = record && online.find((item) => item.cluster === record.cluster && item.instance === record.instance)
    setForm(
      record
        ? { id: record.asset_id, name: record.name, target: target?.key || "", namespace: "" }
        : { ...emptyForm, id: pending?.id || "k-" + crypto.randomUUID(), name: pending?.name || "" },
    )
    setError("")
    setNotice("")
    setPreview(null)
    setOpen(true)
  }

  function change(field: keyof typeof form, value: string) {
    setForm((old) => ({ ...old, [field]: value }))
    setPreview(null)
    setError("")
  }

  async function discover() {
    const target = online.find((item) => item.key === form.target)
    if (!target) {
      setError("请选择一个在线 Agent")
      return
    }
    const input: ImportInput = {
      asset_id: form.id.trim(),
      name: form.name.trim(),
      cluster: target.cluster,
      instance: target.instance,
      ...(form.namespace.trim() ? { namespace: form.namespace.trim() } : {}),
    }
    setPreview(null)
    setError("")
    setBusy(true)
    try {
      const result = await assetPost<{ namespaces: NamespaceRecord[] }>("clusters", { action: "discover", ...input })
      setPreview({ input, namespaces: result.namespaces })
    } catch (reason) {
      setError((reason as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function save() {
    if (!preview) return
    setBusy(true)
    setError("")
    try {
      const result = await assetPost<{ namespaces: NamespaceRecord[] }>("clusters", {
        action: attaching ? "attach" : "import",
        ...preview.input,
      })
      setNotice(`已保存「${preview.input.name}」，本次验证 ${result.namespaces.length} 个命名空间。`)
      setOpen(false)
      setPreview(null)
      await read()
    } catch (reason) {
      setError((reason as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function maintain(op: string, profile: Profile, source?: ClusterRecord) {
    setBusy(true)
    setError("")
    setNotice("")
    try {
      await assetPost("cluster-profiles", {
        ...profile,
        op,
        ...(source ? { cluster: source.cluster, instance: source.instance, verified_at: source.verified_at } : {}),
      })
      setEditor(null)
      setConfirm(null)
      setNotice(
        op === "unlink"
          ? "已解除来源关联，未修改实际集群。"
          : op === "delete"
            ? "已移除待接入登记。"
            : "集群资料已保存。",
      )
      await read()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function triggerClusterInspection(source: ClusterRecord) {
    if (!k8sSkillSlug || inspectingSource) return
    const key = `${source.cluster}/${source.instance}`
    setInspectingSource(key)
    setError("")
    setNotice("")
    try {
      const res = await triggerMonitorRun(session, {
        scope_mode: "targets",
        targets: [{ cluster: source.cluster, instance: source.instance }],
        skills: [k8sSkillSlug],
      })
      const detail = await fetchMonitorRunDetail(session, res.run.id)
      const artifact = extractK8sClusterArtifact(detail, source.cluster, source.instance)
      if (artifact) {
        setArtifactsBySource((prev) => ({ ...prev, [key]: artifact }))
      }
      setNotice(`已完成「${source.name}」全集群巡检刷新。`)
    } catch (reason) {
      setError(`触发集群巡检失败：${(reason as Error).message}`)
    } finally {
      setInspectingSource("")
    }
  }

  const byId = useMemo(() => new Map(profiles.map((p) => [p.id, p])), [profiles])
  const pending = useMemo(
    () => profiles.filter((p) => !records.some((r) => r.asset_id === p.id)),
    [profiles, records],
  )

  const byAsset = useMemo(() => {
    const map = new Map<string, ClusterRecord[]>()
    for (const source of records) {
      const list = map.get(source.asset_id)
      if (list) list.push(source)
      else map.set(source.asset_id, [source])
    }
    return map
  }, [records])

  const assetEntries = useMemo(() => [...byAsset.entries()], [byAsset])
  const activeAssetId = useMemo(() => {
    if (selectedAssetId && byAsset.has(selectedAssetId)) return selectedAssetId
    return assetEntries[0]?.[0] ?? ""
  }, [assetEntries, byAsset, selectedAssetId])

  const activeSources = activeAssetId ? (byAsset.get(activeAssetId) ?? []) : []
  const primarySource = useMemo(() => {
    if (!activeSources.length) return null
    return (
      activeSources.find((s) => s.scope === "list_namespaces" && online.some((t) => t.cluster === s.cluster && t.instance === s.instance)) ??
      activeSources.find((s) => s.scope === "list_namespaces") ??
      activeSources[0]
    )
  }, [activeSources, online])

  const primaryTarget = primarySource
    ? online.find((t) => t.cluster === primarySource.cluster && t.instance === primarySource.instance)
    : undefined

  const primaryArtifact = primarySource
    ? (artifactsBySource[`${primarySource.cluster}/${primarySource.instance}`] ?? null)
    : null

  const overview = useMemo(() => {
    if (!primarySource) return null
    return buildClusterProjectOverview({
      source: primarySource,
      artifact: primaryArtifact,
      systems,
      machines,
      targets,
    })
  }, [machines, primaryArtifact, primarySource, systems, targets])

  const term = query.toLowerCase().trim()

  const filteredProjects = useMemo(() => {
    if (!overview) return []
    return overview.projects.filter((p) => {
      if (projectScope === "project" && p.category !== "project") return false
      if (projectScope === "system" && p.category !== "system") return false
      if (projectScope === "empty" && p.category !== "empty") return false
      if (projectScope === "abnormal" && p.status !== "critical" && p.status !== "warning") return false
      if (!term) return true
      return (
        p.namespace.toLowerCase().includes(term) ||
        p.linkedSystems.some((s) => s.name.toLowerCase().includes(term)) ||
        p.ingressHosts.some((h) => h.toLowerCase().includes(term)) ||
        (p.scopedAgent?.key.toLowerCase().includes(term) ?? false)
      )
    })
  }, [overview, projectScope, term])

  const filteredNodes = useMemo(() => {
    if (!overview) return []
    if (!term) return overview.nodes
    return overview.nodes.filter(
      (n) =>
        n.name.toLowerCase().includes(term) ||
        n.ip.toLowerCase().includes(term) ||
        n.roles.some((r) => r.toLowerCase().includes(term)) ||
        (n.linkedMachine?.name.toLowerCase().includes(term) ?? false),
    )
  }, [overview, term])

  const totalAnomalies = overview
    ? overview.unreadyWorkloads.length + overview.abnormalPods.length + overview.unboundPvcs.length
    : 0

  const primaryOrigin: ClusterSourcePage | null = primarySource
    ? {
        section: "clusters",
        source: { assetId: primarySource.asset_id, cluster: primarySource.cluster, instance: primarySource.instance },
        query,
        expanded: [...expanded],
      }
    : null

  const pendingMatches = (p: Profile) =>
    [p.id, p.name, p.environment, p.contact, "待接入"].join(" ").toLowerCase().includes(term)

  return (
    <section aria-label="K8s 集群资产" className="space-y-4">
      <PageHeader
        title="Kubernetes 集群资产"
        description="按集群与项目（命名空间）呈现节点、工作负载、Pod、资源占用、对外域名与业务系统关联全景。"
        actions={
          <>
            {selectedTarget &&
              selectedTarget.status !== "offline" &&
              targetClusterAvailable(selectedTarget) !== false &&
              onOpenTargetK8s && (
                <Button
                  size="sm"
                  disabled={busy}
                  onClick={() => onOpenTargetK8s(selectedTarget)}
                  title={`直接浏览 ${selectedTarget.cluster}/${selectedTarget.instance} 的实时项目与工作负载`}
                >
                  实时资源（{selectedTarget.instance}）
                </Button>
              )}
            {admin && (
              <Button
                size="sm"
                disabled={reading || busy || !!readError}
                onClick={() => {
                  setOpen(false)
                  setConfirm(null)
                  setError("")
                  setEditor({ ...emptyProfile })
                }}
              >
                登记待接入集群
              </Button>
            )}
            <Button size="sm" disabled={reading || busy} onClick={() => void read()}>
              刷新
            </Button>
            <Button size="sm" variant="primary" disabled={busy || !online.length} onClick={() => start()}>
              {admin ? "从 Agent 导入" : "从 Agent 发现"}
            </Button>
          </>
        }
      />

      {notice && (
        <p role="status" className="text-sm text-primary">
          {notice}
        </p>
      )}
      {!open && error && <StatusBanner tone="error">{error}</StatusBanner>}

      {editor && (
        <form
          data-assist-scope="asset-entry"
          className="card-surface space-y-3 p-4"
          onSubmit={(e) => {
            e.preventDefault()
            void maintain(editor.id ? "update" : "create", editor)
          }}
        >
          <h2 className="text-sm font-semibold">{editor.id ? "编辑集群资料" : "登记待接入集群"}</h2>
          <fieldset className="grid gap-3 sm:grid-cols-3" disabled={busy}>
            {(
              [
                ["name", "集群名称"],
                ["environment", "环境"],
                ["contact", "负责人"],
              ] as const
            ).map(([key, label]) => (
              <label key={key} className="space-y-1 text-sm">
                <span>{label}</span>
                <Input
                  value={editor[key]}
                  required={key === "name"}
                  maxLength={80}
                  onChange={(e) => setEditor({ ...editor, [key]: e.target.value })}
                />
              </label>
            ))}
          </fieldset>
          <Inline gap={2}>
            <Button disabled={busy} size="sm" variant="primary" type="submit">
              保存集群资料
            </Button>
            <Button size="sm" variant="ghost" type="button" onClick={() => setEditor(null)}>
              取消
            </Button>
          </Inline>
        </form>
      )}

      {confirm && (
        <div className="card-surface space-y-2 p-4">
          <p className="text-sm">
            {confirm.source
              ? `解除 ${confirm.source.cluster}/${confirm.source.instance} 的来源关联？此来源的命名空间台账将移除，不会修改实际集群。`
              : `仅移除「${confirm.profile.name}」的待接入登记，不销毁集群。`}
          </p>
          <Inline gap={2}>
            <Button
              size="sm"
              variant="danger"
              disabled={busy}
              onClick={() => void maintain(confirm.source ? "unlink" : "delete", confirm.profile, confirm.source)}
            >
              确认{confirm.source ? "解除关联" : "移除"}
            </Button>
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => setConfirm(null)}>
              取消
            </Button>
          </Inline>
        </div>
      )}

      {open && (
        <form
          data-assist-scope="asset-entry"
          className="card-surface space-y-3 p-4"
          onSubmit={(e) => {
            e.preventDefault()
            void discover()
          }}
        >
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            {attaching && <p className="text-sm">纳管「{form.name}」后，对所选来源有授权的用户将能查看其资料。</p>}
            {admin && !attaching && (
              <>
                <label className="space-y-1 text-sm">
                  <span>归入集群</span>
                  <Select
                    value={form.id}
                    disabled={busy}
                    onChange={(e) => {
                      const p = profiles.find((x) => x.id === e.target.value)
                      const r = records.find((x) => x.asset_id === e.target.value)
                      setForm({ ...form, id: e.target.value, name: p?.name ?? r?.name ?? form.name })
                      setPreview(null)
                    }}
                  >
                    {!profiles.some((p) => p.id === form.id) && !records.some((r) => r.asset_id === form.id) && (
                      <option value={form.id}>新集群（自动编号）</option>
                    )}
                    {[
                      ...new Map([
                        ...records.map((r) => [r.asset_id, r.name] as const),
                        ...profiles.map((p) => [p.id, p.name] as const),
                      ]),
                    ].map(([id, name]) => (
                      <option key={id} value={id}>
                        {name} · {id}
                      </option>
                    ))}
                  </Select>
                </label>
                <label className="space-y-1 text-sm">
                  <span>集群名称</span>
                  <Input required value={form.name} disabled={busy} onChange={(e) => change("name", e.target.value)} />
                </label>
              </>
            )}
            <label className="space-y-1 text-sm">
              <span>来源 Agent</span>
              <Select required value={form.target} disabled={busy} onChange={(e) => change("target", e.target.value)}>
                <option value="">请选择目标</option>
                {online.map((t) => (
                  <option key={t.key} value={t.key}>
                    {t.cluster}/{t.instance}
                  </option>
                ))}
              </Select>
            </label>
            <label className="space-y-1 text-sm">
              <span>指定命名空间</span>
              <Input
                maxLength={63}
                value={form.namespace}
                disabled={busy}
                placeholder="留空发现整个集群"
                onChange={(e) => change("namespace", e.target.value)}
              />
            </label>
          </div>
          <p className="text-xs text-muted-foreground">
            {form.namespace.trim()
              ? "将验证该命名空间的 Pod 列举权限。"
              : "将读取来源 Agent 有权列举的全部命名空间。"}
          </p>
          {error && (
            <p role="alert" className="text-sm text-destructive">
              {error}
            </p>
          )}
          {preview && (
            <div aria-label="发现结果" className="border-t pt-3 text-sm">
              <p className="font-medium">发现结果 · {preview.namespaces.length} 个命名空间</p>
              <div className="mt-1.5 flex max-h-40 flex-wrap gap-1.5 overflow-auto">
                {preview.namespaces.map((ns) => (
                  <Badge key={ns.name} variant="outline" className="font-mono">
                    {ns.name}
                  </Badge>
                ))}
              </div>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Button disabled={busy} size="sm" type="submit">
              验证并预览
            </Button>
            {(admin || attaching) && preview && (
              <Button disabled={busy} size="sm" type="button" variant="primary" onClick={() => void save()}>
                确认导入
              </Button>
            )}
            <Button disabled={busy} type="button" size="sm" variant="ghost" onClick={() => setOpen(false)}>
              关闭
            </Button>
            {busy && (
              <span role="status" className="text-xs text-muted-foreground">
                正在处理…
              </span>
            )}
          </div>
        </form>
      )}

      {!reading &&
        !readError &&
        pending.filter(pendingMatches).map((p) => (
          <Card key={p.id}>
            <CardContent className="flex flex-wrap items-center justify-between gap-3 p-4">
              <div>
                <div className="flex items-center gap-2">
                  <h3 className="font-semibold">{p.name}</h3>
                  <Badge variant="outline">待接入</Badge>
                </div>
                <p className="mt-0.5 text-xs text-muted-foreground">
                  {p.environment || "未填环境"} · {p.contact || "未填负责人"} · 未关联来源 Agent
                </p>
              </div>
              {admin && (
                <Inline gap={2}>
                  <Button
                    size="sm"
                    onClick={() => {
                      setOpen(false)
                      setConfirm(null)
                      setEditor(p)
                    }}
                  >
                    编辑资料
                  </Button>
                  <Button size="sm" variant="primary" disabled={!online.length} onClick={() => start(undefined, p)}>
                    关联来源 Agent
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      setOpen(false)
                      setEditor(null)
                      setConfirm({ profile: p })
                    }}
                  >
                    移除
                  </Button>
                </Inline>
              )}
            </CardContent>
          </Card>
        ))}

      {readError ? (
        <StatusBanner tone="error">{readError}</StatusBanner>
      ) : reading ? (
        <div role="status" className="space-y-3">
          <span className="sr-only">正在读取集群资产…</span>
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-5">
            {Array.from({ length: 5 }).map((_, i) => (
              <Skeleton key={i} className="h-24 w-full" />
            ))}
          </div>
          <Skeleton className="h-48 w-full" />
        </div>
      ) : !primarySource || !overview ? (
        <EmptyState
          title="当前没有已纳管的 Kubernetes 集群"
          description="点击右上角「从 Agent 导入」发现并纳管集群，即可按项目（命名空间）总览全部工作负载与资源状态。"
          action={
            online.length ? (
              <Button size="sm" variant="primary" onClick={() => start()}>
                从 Agent 导入
              </Button>
            ) : undefined
          }
        />
      ) : (
        <>
          {assetEntries.length > 1 && (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted-foreground">当前集群</span>
              <SegmentedControl
                ariaLabel="切换集群"
                value={activeAssetId}
                onChange={(next) => {
                  setSelectedAssetId(next)
                  setQuery("")
                }}
                options={assetEntries.map(([id, sources]) => ({
                  value: id,
                  label: sources[0].name,
                }))}
              />
            </div>
          )}

          {/* 集群主栏信息与快捷操作 */}
          <div className="flex flex-wrap items-center justify-between gap-3 border-b pb-3">
            <div className="space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold text-foreground">{primarySource.name}</h2>
                {primaryTarget ? (
                  <Badge variant="success">在线</Badge>
                ) : (
                  <Badge variant="danger">离线</Badge>
                )}
                {overview.hasTelemetry && (
                  <Badge
                    variant={
                      overview.kpis.overallStatus === "critical"
                        ? "danger"
                        : overview.kpis.overallStatus === "warning"
                          ? "warning"
                          : "success"
                    }
                  >
                    {overview.kpis.overallStatus === "critical"
                      ? "存在严重异常"
                      : overview.kpis.overallStatus === "warning"
                        ? "存在告警"
                        : "运行平稳"}
                  </Badge>
                )}
                {byId.get(primarySource.asset_id)?.environment && (
                  <Badge variant="outline">{byId.get(primarySource.asset_id)?.environment}</Badge>
                )}
                {byId.get(primarySource.asset_id)?.contact && (
                  <span className="text-xs text-muted-foreground">
                    负责人：{byId.get(primarySource.asset_id)?.contact}
                  </span>
                )}
              </div>
              <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
                <span className="font-mono">
                  采集通道：{primarySource.cluster}/{primarySource.instance}
                </span>
                <span>
                  最近巡检：
                  {telemetryLoading
                    ? "读取中…"
                    : overview.kpis.collectedAt
                      ? observedTime(overview.kpis.collectedAt)
                      : "暂无巡检记录"}
                </span>
                {overview.scopedAgents.length > 0 && (
                  <span>已识别 {overview.scopedAgents.length} 个项目专属 Agent</span>
                )}
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {primaryTarget && k8sSkillSlug && (
                <Button
                  size="sm"
                  variant="primary"
                  disabled={busy || Boolean(inspectingSource)}
                  onClick={() => void triggerClusterInspection(primarySource)}
                >
                  <RefreshCw
                    aria-hidden="true"
                    className={`size-3.5 ${inspectingSource ? "motion-safe:animate-spin" : ""}`}
                  />
                  {inspectingSource ? "巡检采集中…" : "立即巡检刷新"}
                </Button>
              )}
              {overview.kpis.runId && onOpenInspection && (
                <Button size="sm" variant="ghost" onClick={() => onOpenInspection(overview.kpis.runId)}>
                  巡检报告
                </Button>
              )}
              {primaryOrigin &&
                targetClusterAvailable(primaryTarget) !== false &&
                renderTargetAction({ target: primaryTarget, origin: primaryOrigin, tab: "k8s", label: "实时资源" })}
              {admin && (
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    setOpen(false)
                    setConfirm(null)
                    setEditor(
                      byId.get(primarySource.asset_id) ?? {
                        ...emptyProfile,
                        id: primarySource.asset_id,
                        name: primarySource.name,
                      },
                    )
                  }}
                >
                  编辑资料
                </Button>
              )}
            </div>
          </div>

          {/* 5 卡集群整体态势 KPI */}
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-5">
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">集群节点</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {overview.hasTelemetry ? overview.kpis.nodesTotal : "—"}
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  {overview.hasTelemetry
                    ? `${overview.kpis.nodesReady} 就绪 · ${overview.kpis.nodesNotReady} 异常${
                        overview.kpis.nodesUnschedulable > 0 ? ` · ${overview.kpis.nodesUnschedulable} 维护中` : ""
                      }`
                    : "点击「立即巡检刷新」采集节点"}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">项目与命名空间</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {overview.kpis.namespacesTotal}
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  业务项目 {overview.kpis.projectCount} · 系统底座 {overview.kpis.systemCount} · 空置 {overview.kpis.emptyCount}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">Pod 与工作负载</div>
                <div className="mt-1 font-mono text-xl font-semibold tabular-nums">
                  {overview.hasTelemetry ? overview.kpis.podsTotal : "—"}
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  {overview.hasTelemetry
                    ? `异常 Pod ${overview.kpis.podsAbnormal} · 控制器 ${overview.kpis.workloadsTotal}（${overview.kpis.workloadsUnready} 未就绪）`
                    : "等待巡检采集"}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">集群实时资源</div>
                <div className="mt-1 flex items-baseline gap-2 font-mono text-lg font-semibold tabular-nums">
                  <span>
                    CPU {overview.kpis.cpuPercent != null ? `${overview.kpis.cpuPercent.toFixed(1)}%` : "—"}
                  </span>
                  <span className="text-muted-foreground">/</span>
                  <span>
                    内存 {overview.kpis.memoryPercent != null ? `${overview.kpis.memoryPercent.toFixed(1)}%` : "—"}
                  </span>
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  {overview.kpis.cpuAllocatableMillicores != null || overview.kpis.memoryAllocatableBytes != null
                    ? `总量 ${formatMillicores(overview.kpis.cpuAllocatableMillicores)} · ${formatBytesCompact(overview.kpis.memoryAllocatableBytes)}`
                    : "等待实时用量上报"}
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="p-3.5">
                <div className="text-xs text-muted-foreground">网络入口与存储</div>
                <div className="mt-1 font-mono text-lg font-semibold tabular-nums">
                  {overview.kpis.ingressesTotal != null ? `${overview.kpis.ingressesTotal} 域名入口` : "—"}
                </div>
                <div className="mt-1 text-2xs text-muted-foreground">
                  {overview.kpis.servicesTotal != null
                    ? `Service ${overview.kpis.servicesTotal} · PVC ${overview.kpis.pvcsBound ?? 0}/${overview.kpis.pvcsTotal ?? 0} 已绑定`
                    : "等待网络与存储采集"}
                </div>
              </CardContent>
            </Card>
          </div>

          {/* 视图切换 + 搜索栏 */}
          <FilterBar className="justify-between">
            <div className="flex flex-wrap items-center gap-2">
              <SegmentedControl
                ariaLabel="集群视图切换"
                value={activeTab}
                onChange={(next) => setActiveTab(next as ClusterViewTab)}
                options={[
                  { value: "projects", label: `项目总览 (${overview.projects.length})` },
                  { value: "nodes", label: `集群节点 (${overview.nodes.length})` },
                  { value: "anomalies", label: `异常清单 (${totalAnomalies})` },
                  { value: "sources", label: `纳管与来源 (${activeSources.length})` },
                ]}
              />
              {activeTab === "projects" && (
                <SegmentedControl
                  ariaLabel="项目分类筛选"
                  value={projectScope}
                  onChange={(next) => setProjectScope(next as ProjectScopeFilter)}
                  options={[
                    { value: "project", label: `业务项目 (${overview.kpis.projectCount})` },
                    { value: "abnormal", label: `存在异常 (${overview.kpis.abnormalNamespaceCount})` },
                    { value: "system", label: `系统底座 (${overview.kpis.systemCount})` },
                    { value: "empty", label: `空置 (${overview.kpis.emptyCount})` },
                    { value: "all", label: `全部 (${overview.projects.length})` },
                  ]}
                />
              )}
            </div>
            {(activeTab === "projects" || activeTab === "nodes") && (
              <Input
                type="search"
                scale="sm"
                className="w-full sm:w-64"
                aria-label="搜索项目、业务名、域名或节点"
                placeholder={activeTab === "projects" ? "搜索命名空间、业务系统名或域名…" : "搜索节点名、IP、角色或宿主机…"}
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            )}
          </FilterBar>

          {/* Tab 1：按命名空间（项目）总览 */}
          {activeTab === "projects" &&
            (filteredProjects.length === 0 ? (
              <EmptyState
                title="当前筛选条件下暂无项目"
                description={
                  term
                    ? "尝试清空关键词或切换项目分类筛选。"
                    : "可切换至「全部」查看系统底座或空置命名空间。"
                }
                action={
                  term ? (
                    <Button size="sm" onClick={() => setQuery("")}>
                      清空搜索
                    </Button>
                  ) : projectScope !== "all" ? (
                    <Button size="sm" onClick={() => setProjectScope("all")}>
                      查看全部命名空间
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <DataTable
                density="compact"
                stickyHeader
                maxHeightClassName="max-h-[calc(100dvh-18rem)]"
                columnToggle
                headerClassName="bg-muted/40"
                data={filteredProjects}
                getRowId={(proj) => proj.namespace}
                exportCsv={{
                  filename: "doops-cluster-projects.csv",
                  columns: [
                    { header: "命名空间", value: (p) => p.namespace },
                    { header: "类型", value: (p) => p.category },
                    { header: "工作负载数", value: (p) => p.totalWorkloads },
                    { header: "Pod 总数", value: (p) => p.podCount },
                    { header: "异常 Pod", value: (p) => p.abnormalPodCount },
                    { header: "关联 Agent", value: (p) => (p.scopedAgent ? `${p.scopedAgent.cluster}/${p.scopedAgent.instance}` : "") },
                  ],
                }}
                columns={[
                  {
                    id: "namespace",
                    accessorKey: "namespace",
                    header: ({ column }) => <DataTableColumnHeader column={column} title="项目（命名空间 / 对应业务）" />,
                    cell: ({ row }) => {
                      const proj = row.original
                      return (
                        <>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-mono text-sm font-medium text-foreground">
                              {proj.namespace}
                            </span>
                            {proj.category === "system" && <Badge variant="outline">系统底座</Badge>}
                            {proj.scopedAgent && (
                              <Badge
                                variant="primary"
                                title={`已部署专属项目 Agent：${proj.scopedAgent.key}`}
                              >
                                专属 Agent
                              </Badge>
                            )}
                            {!proj.inInventory && (
                              <Badge variant="outline" title="巡检新发现的命名空间，可点击更新纳管范围同步台账">
                                新发现
                              </Badge>
                            )}
                          </div>
                          {proj.linkedSystems.length > 0 && (
                            <div className="mt-0.5 text-xs text-muted-foreground">
                              {proj.linkedSystems.map((s) => s.name).join(" / ")}
                            </div>
                          )}
                        </>
                      )
                    },
                  },
                  {
                    id: "status",
                    accessorKey: "status",
                    header: "健康状态",
                    meta: { cellClassName: "whitespace-nowrap" },
                    cell: ({ row }) => projectStatusBadge(row.original.status),
                  },
                  {
                    id: "workloads",
                    accessorFn: (proj) => proj.deployments + proj.statefulsets + proj.daemonsets,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="工作负载" />,
                    meta: { cellClassName: "text-xs whitespace-nowrap" },
                    cell: ({ row }) => {
                      const proj = row.original
                      const workloadParts: string[] = []
                      if (proj.deployments > 0) workloadParts.push(`Deploy ${proj.deployments}`)
                      if (proj.statefulsets > 0) workloadParts.push(`STS ${proj.statefulsets}`)
                      if (proj.daemonsets > 0) workloadParts.push(`DS ${proj.daemonsets}`)
                      const batchCount = proj.jobs + proj.cronjobs
                      return (
                        <>
                          <div className="font-mono tabular-nums text-foreground">
                            {workloadParts.length > 0 ? workloadParts.join(" · ") : "—"}
                          </div>
                          <div className="mt-0.5 flex flex-wrap items-center gap-1 text-2xs text-muted-foreground">
                            {proj.unreadyWorkloads > 0 && (
                              <Badge variant="warning">{proj.unreadyWorkloads} 未就绪</Badge>
                            )}
                            {batchCount > 0 && <span>任务 {batchCount}</span>}
                          </div>
                        </>
                      )
                    },
                  },
                  {
                    id: "pods",
                    accessorKey: "podCount",
                    header: ({ column }) => <DataTableColumnHeader column={column} title="Pod 状态" />,
                    meta: { cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap" },
                    cell: ({ row }) => {
                      const proj = row.original
                      return (
                        <>
                          <div className="flex items-center gap-1.5">
                            <span>
                              {proj.readyPodCount}/{proj.podCount}
                            </span>
                            {proj.abnormalPodCount > 0 && (
                              <Badge variant={proj.status === "critical" ? "danger" : "warning"}>
                                {proj.abnormalPodCount} 异常
                              </Badge>
                            )}
                          </div>
                          {proj.restartCount > 0 && (
                            <div className="mt-0.5 text-2xs text-muted-foreground">
                              累计重启 {proj.restartCount} 次
                            </div>
                          )}
                        </>
                      )
                    },
                  },
                  {
                    id: "resources",
                    accessorFn: (proj) => proj.cpuMillicores ?? -1,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="CPU / 内存占用" />,
                    meta: { cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap" },
                    cell: ({ row }) => {
                      const proj = row.original
                      if (proj.cpuMillicores == null && proj.memoryBytes == null) {
                        return <span className="text-muted-foreground">—</span>
                      }
                      return (
                        <div className="space-y-0.5">
                          <div>
                            CPU {formatMillicores(proj.cpuMillicores)}
                            {proj.cpuPercent != null ? (
                              <span className="ml-1 text-2xs text-muted-foreground">
                                ({proj.cpuPercent.toFixed(1)}%)
                              </span>
                            ) : null}
                          </div>
                          <div className="text-muted-foreground">
                            内存 {formatBytesCompact(proj.memoryBytes)}
                            {proj.memoryPercent != null ? (
                              <span className="ml-1 text-2xs">({proj.memoryPercent.toFixed(1)}%)</span>
                            ) : null}
                          </div>
                        </div>
                      )
                    },
                  },
                  {
                    id: "ingress",
                    header: "对外入口与服务",
                    enableSorting: false,
                    meta: { cellClassName: "text-xs" },
                    cell: ({ row }) => {
                      const proj = row.original
                      if (proj.ingressHosts.length > 0) {
                        return (
                          <div className="space-y-0.5">
                            {proj.ingressHosts.slice(0, 2).map((host) => (
                              <DataTableEllipsis key={host} maxWidth="md" mono title={host} className="text-foreground">
                                {host}
                              </DataTableEllipsis>
                            ))}
                            {proj.ingressHosts.length > 2 && (
                              <div className="text-2xs text-muted-foreground">
                                等 {proj.ingressHosts.length} 个域名
                              </div>
                            )}
                            {proj.serviceCount != null && (
                              <div className="font-mono text-2xs text-muted-foreground">
                                SVC {proj.serviceCount}
                              </div>
                            )}
                          </div>
                        )
                      }
                      if (proj.serviceCount != null) {
                        return (
                          <span className="font-mono text-muted-foreground">
                            SVC {proj.serviceCount} · 无外部域名
                          </span>
                        )
                      }
                      return <span className="text-muted-foreground">—</span>
                    },
                  },
                  {
                    id: "pvc",
                    accessorFn: (proj) => proj.pvcCount ?? -1,
                    header: "存储 (PVC)",
                    meta: { cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap" },
                    cell: ({ row }) => {
                      const proj = row.original
                      if (proj.pvcCount == null) return <span className="text-muted-foreground">—</span>
                      return (
                        <div className="flex items-center gap-1">
                          <span>{proj.pvcCount}</span>
                          {proj.unboundPvcCount > 0 && (
                            <Badge variant="warning">{proj.unboundPvcCount} 未绑定</Badge>
                          )}
                        </div>
                      )
                    },
                  },
                  {
                    id: "actions",
                    header: "操作",
                    enableSorting: false,
                    meta: { align: "right", sticky: "right" },
                    cell: ({ row }) => {
                      const proj = row.original
                      const actionTarget = proj.scopedAgent ?? primaryTarget
                      const openNsOrigin: ClusterSourcePage = {
                        section: "clusters",
                        source: {
                          assetId: primarySource.asset_id,
                          cluster: primarySource.cluster,
                          instance: primarySource.instance,
                          namespace: proj.namespace,
                        },
                        query,
                        expanded: [...expanded],
                      }
                      const primaryActions: DataTableRowAction[] = []
                      if (actionTarget && targetClusterAvailable(actionTarget) !== false && onOpenNamespaceK8s) {
                        primaryActions.push({
                          key: "k8s",
                          label: "项目明细",
                          onClick: () => onOpenNamespaceK8s(actionTarget, proj.namespace, openNsOrigin),
                        })
                      }
                      if (actionTarget && onAskNamespace) {
                        primaryActions.push({
                          key: "ask",
                          label: "AI 排查",
                          variant: "ghost",
                          onClick: () =>
                            onAskNamespace(
                              actionTarget,
                              primarySource.name,
                              proj.namespace,
                              proj.linkedSystems.map((s) => s.name),
                              openNsOrigin,
                            ),
                        })
                      }
                      return <DataTableRowActions primary={primaryActions} />
                    },
                  },
                ]}
              />
            ))}

          {/* Tab 2：集群节点与机器台账自动映射 */}
          {activeTab === "nodes" &&
            (filteredNodes.length === 0 ? (
              <EmptyState
                title={overview.nodes.length ? "无匹配节点" : "暂无节点采集数据"}
                description={
                  overview.nodes.length
                    ? "可尝试清空搜索词。"
                    : "点击上方「立即巡检刷新」采集全集群节点容量与实时水位。"
                }
                action={
                  term ? (
                    <Button size="sm" onClick={() => setQuery("")}>
                      清空搜索
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <DataTable
                density="compact"
                stickyHeader
                maxHeightClassName="max-h-[calc(100dvh-18rem)]"
                columnToggle
                headerClassName="bg-muted/40"
                data={filteredNodes}
                getRowId={(node) => node.name}
                exportCsv={{
                  filename: "doops-cluster-nodes.csv",
                  columns: [
                    { header: "节点名", value: (n) => n.name },
                    { header: "IP", value: (n) => n.ip || "" },
                    { header: "状态", value: (n) => (n.ready ? "就绪" : "未就绪") },
                    { header: "CPU%", value: (n) => (n.cpuPercent != null ? n.cpuPercent.toFixed(1) : "") },
                    { header: "内存%", value: (n) => (n.memoryPercent != null ? n.memoryPercent.toFixed(1) : "") },
                    { header: "磁盘%", value: (n) => (n.diskMaxPercent != null ? n.diskMaxPercent.toFixed(1) : "") },
                    { header: "Pod 数", value: (n) => n.podCount },
                  ],
                }}
                columns={[
                  {
                    id: "name",
                    accessorKey: "name",
                    header: ({ column }) => <DataTableColumnHeader column={column} title="节点 / 内网 IP" />,
                    cell: ({ row }) => (
                      <>
                        <div className="font-mono text-xs font-medium text-foreground">{row.original.name}</div>
                        <div className="mt-0.5 font-mono text-2xs text-muted-foreground">
                          {row.original.ip || "未上报 IP"}
                        </div>
                      </>
                    ),
                  },
                  {
                    id: "roles",
                    header: "角色 / 版本",
                    enableSorting: false,
                    meta: { cellClassName: "text-xs" },
                    cell: ({ row }) => {
                      const node = row.original
                      const metaLine = [node.kubeletVersion, node.osImage].filter(Boolean).join(" · ")
                      return (
                        <>
                          <div className="flex flex-wrap gap-1">
                            {node.roles.length > 0 ? (
                              node.roles.slice(0, 3).map((role) => (
                                <Badge key={role} variant="outline">
                                  {role}
                                </Badge>
                              ))
                            ) : (
                              <Badge variant="outline">worker</Badge>
                            )}
                          </div>
                          {metaLine && (
                            <DataTableEllipsis
                              maxWidth="md"
                              title={node.osImage || metaLine}
                              className="mt-0.5 text-2xs text-muted-foreground"
                            >
                              {metaLine}
                            </DataTableEllipsis>
                          )}
                        </>
                      )
                    },
                  },
                  {
                    id: "ready",
                    accessorFn: (node) => (node.ready ? 1 : 0),
                    header: "节点状态",
                    cell: ({ row }) => {
                      const node = row.original
                      return (
                        <div className="flex flex-wrap items-center gap-1">
                          <Badge variant={node.ready ? "success" : "danger"}>
                            {node.ready ? "Ready" : "NotReady"}
                          </Badge>
                          {!node.schedulable && <Badge variant="warning">不可调度</Badge>}
                          {node.pressures.map((pr) => (
                            <Badge key={pr} variant="danger">
                              {pr}
                            </Badge>
                          ))}
                        </div>
                      )
                    },
                  },
                  {
                    id: "cpu",
                    accessorFn: (node) => node.cpuPercent ?? -1,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="CPU 占用" />,
                    cell: ({ row }) => (
                      <UsageMeter pct={row.original.cpuPercent} detail={formatMillicores(row.original.cpuMillicores)} />
                    ),
                  },
                  {
                    id: "memory",
                    accessorFn: (node) => node.memoryPercent ?? -1,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="内存占用" />,
                    cell: ({ row }) => (
                      <UsageMeter pct={row.original.memoryPercent} detail={formatBytesCompact(row.original.memoryBytes)} />
                    ),
                  },
                  {
                    id: "disk",
                    accessorFn: (node) => node.diskMaxPercent ?? -1,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="本地磁盘" />,
                    cell: ({ row }) => {
                      const n = row.original
                      const detail =
                        n.diskUsedBytes != null && n.diskCapacityBytes != null
                          ? `${formatBytesCompact(n.diskUsedBytes)} / ${formatBytesCompact(n.diskCapacityBytes)}`
                          : n.imageFsPercent != null || n.rootFsPercent != null
                            ? [
                                n.imageFsPercent != null ? `镜像 ${n.imageFsPercent.toFixed(0)}%` : "",
                                n.rootFsPercent != null ? `根盘 ${n.rootFsPercent.toFixed(0)}%` : "",
                              ]
                                .filter(Boolean)
                                .join(" · ")
                            : undefined
                      return <UsageMeter pct={n.diskMaxPercent} detail={detail} />
                    },
                  },
                  {
                    id: "pods",
                    accessorFn: (node) => node.podCount ?? -1,
                    header: ({ column }) => <DataTableColumnHeader column={column} title="运行 Pod" />,
                    meta: { cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap" },
                    cell: ({ row }) => (row.original.podCount != null ? row.original.podCount : "—"),
                  },
                  {
                    id: "machine",
                    header: "关联机器台账",
                    enableSorting: false,
                    meta: { cellClassName: "text-xs" },
                    cell: ({ row }) => {
                      const linked = row.original.linkedMachine
                      if (!linked) return <span className="text-muted-foreground">未在机器台账匹配到该 IP</span>
                      return (
                        <div>
                          <div className="font-medium text-foreground">{linked.name}</div>
                          <div className="font-mono text-2xs text-muted-foreground">
                            IP 自动匹配 · {linked.address}
                          </div>
                        </div>
                      )
                    },
                  },
                ]}
              />
            ))}

          {/* Tab 3：全集群异常清单 */}
          {activeTab === "anomalies" &&
            (totalAnomalies === 0 ? (
              <EmptyState
                title="当前集群无异常工作负载或 Pod"
                description="所有控制器副本就绪、无 CrashLoopBackOff/Pending/高重启 Pod，PVC 全部正常绑定。"
              />
            ) : (
              <div className="space-y-4">
                {overview.unreadyWorkloads.length > 0 && (
                  <section className="space-y-2">
                    <h3 className="text-sm font-semibold text-foreground">
                      未就绪工作负载（{overview.unreadyWorkloads.length}）
                    </h3>
                    <DataTable
                      density="compact"
                      stickyHeader
                      maxHeightClassName="max-h-96"
                      columnToggle
                      headerClassName="bg-muted/40"
                      data={overview.unreadyWorkloads}
                      getRowId={(w) => `${w.namespace}/${w.kind}/${w.name}`}
                      exportCsv={{
                        filename: "doops-unready-workloads.csv",
                        columns: [
                          { header: "命名空间", value: (w) => w.namespace },
                          { header: "类型", value: (w) => w.kind },
                          { header: "名称", value: (w) => w.name },
                          { header: "就绪状态", value: (w) => w.ready || "" },
                        ],
                      }}
                      columns={[
                        {
                          id: "namespace",
                          accessorKey: "namespace",
                          header: "项目（命名空间）",
                          meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                        },
                        {
                          id: "kind",
                          accessorKey: "kind",
                          header: "类型",
                          meta: { cellClassName: "whitespace-nowrap" },
                          cell: ({ row }) => <Badge variant="outline">{row.original.kind}</Badge>,
                        },
                        {
                          id: "name",
                          accessorKey: "name",
                          header: "工作负载名称",
                          meta: { cellClassName: "font-mono text-xs" },
                        },
                        {
                          id: "ready",
                          header: "副本就绪",
                          meta: { cellClassName: "whitespace-nowrap" },
                          cell: ({ row }) => <Badge variant="warning">{row.original.ready || "未就绪"}</Badge>,
                        },
                        {
                          id: "actions",
                          header: "操作",
                          enableSorting: false,
                          meta: { align: "right", sticky: "right" },
                          cell: ({ row }) => {
                            const w = row.original
                            if (!primaryTarget || !onOpenNamespaceK8s || !primaryOrigin) return null
                            return (
                              <DataTableRowActions
                                primary={[
                                  {
                                    key: "view",
                                    label: "查看项目",
                                    variant: "ghost",
                                    onClick: () =>
                                      onOpenNamespaceK8s(primaryTarget, w.namespace, {
                                        ...primaryOrigin,
                                        source: { ...primaryOrigin.source, namespace: w.namespace },
                                      }),
                                  },
                                ]}
                              />
                            )
                          },
                        },
                      ]}
                    />
                  </section>
                )}

                {overview.abnormalPods.length > 0 && (
                  <section className="space-y-2">
                    <h3 className="text-sm font-semibold text-foreground">
                      异常与高重启 Pod（{overview.abnormalPods.length}）
                    </h3>
                    <DataTable
                      density="compact"
                      stickyHeader
                      maxHeightClassName="max-h-96"
                      columnToggle
                      paginate={overview.abnormalPods.length > 20}
                      initialPageSize={20}
                      headerClassName="bg-muted/40"
                      data={overview.abnormalPods}
                      getRowId={(pod) => `${pod.namespace}/${pod.pod}`}
                      exportCsv={{
                        filename: "doops-abnormal-pods.csv",
                        columns: [
                          { header: "命名空间", value: (p) => p.namespace },
                          { header: "Pod", value: (p) => p.pod },
                          { header: "阶段", value: (p) => p.phase || "" },
                          { header: "原因", value: (p) => p.reason || "" },
                          { header: "重启次数", value: (p) => p.restarts },
                        ],
                      }}
                      columns={[
                        {
                          id: "namespace",
                          accessorKey: "namespace",
                          header: "项目（命名空间）",
                          meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                        },
                        {
                          id: "pod",
                          accessorKey: "pod",
                          header: "Pod 名称",
                          meta: { cellClassName: "font-mono text-xs" },
                        },
                        {
                          id: "reason",
                          header: "阶段 / 原因",
                          meta: { cellClassName: "whitespace-nowrap" },
                          cell: ({ row }) => (
                            <Badge variant={row.original.status === "critical" ? "danger" : "warning"}>
                              {row.original.reason || row.original.phase || "异常"}
                            </Badge>
                          ),
                        },
                        {
                          id: "restarts",
                          accessorFn: (pod) => pod.restarts ?? 0,
                          header: ({ column }) => <DataTableColumnHeader column={column} title="重启次数" />,
                          meta: { cellClassName: "font-mono text-xs tabular-nums whitespace-nowrap" },
                          cell: ({ row }) => row.original.restarts ?? 0,
                        },
                        {
                          id: "actions",
                          header: "操作",
                          enableSorting: false,
                          meta: { align: "right", sticky: "right" },
                          cell: ({ row }) => {
                            const pod = row.original
                            const primaryActions: DataTableRowAction[] = []
                            if (primaryTarget && onOpenNamespaceK8s && primaryOrigin) {
                              primaryActions.push({
                                key: "view",
                                label: "查看项目",
                                variant: "ghost",
                                onClick: () =>
                                  onOpenNamespaceK8s(primaryTarget, pod.namespace, {
                                    ...primaryOrigin,
                                    source: { ...primaryOrigin.source, namespace: pod.namespace },
                                  }),
                              })
                            }
                            if (primaryTarget && onAskNamespace && primaryOrigin) {
                              primaryActions.push({
                                key: "ask",
                                label: "AI 排查",
                                variant: "ghost",
                                onClick: () =>
                                  onAskNamespace(primaryTarget, primarySource.name, pod.namespace, [], {
                                    ...primaryOrigin,
                                    source: { ...primaryOrigin.source, namespace: pod.namespace },
                                  }),
                              })
                            }
                            return <DataTableRowActions primary={primaryActions} />
                          },
                        },
                      ]}
                    />
                  </section>
                )}

                {overview.unboundPvcs.length > 0 && (
                  <Card>
                    <CardContent className="space-y-2 p-4">
                      <h3 className="text-sm font-semibold text-foreground">
                        未绑定存储卷 PVC（{overview.unboundPvcs.length}）
                      </h3>
                      <div className="flex flex-wrap gap-1.5">
                        {overview.unboundPvcs.map((pvc) => (
                          <Badge key={pvc} variant="warning" className="font-mono">
                            {pvc}
                          </Badge>
                        ))}
                      </div>
                    </CardContent>
                  </Card>
                )}
              </div>
            ))}

          {/* Tab 4：纳管来源、项目级 Agent 与手工节点关联 */}
          {activeTab === "sources" && (
            <div className="space-y-3">
              {activeSources.map((row) => {
                const target = online.find((t) => t.cluster === row.cluster && t.instance === row.instance)
                const sourceKey = JSON.stringify([row.asset_id, row.cluster, row.instance])
                const origin: ClusterSourcePage = {
                  section: "clusters",
                  source: { assetId: row.asset_id, cluster: row.cluster, instance: row.instance },
                  query,
                  expanded: [...expanded],
                }
                const nodesKey = `nodes:${sourceKey}`
                return (
                  <Card key={sourceKey}>
                    <CardContent className="space-y-3 p-4">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div>
                          <div className="flex items-center gap-2">
                            <span className="font-mono text-sm font-medium">
                              {row.cluster}/{row.instance}
                            </span>
                            <Badge variant={target ? "success" : "danger"}>
                              {target ? "Agent 在线" : "Agent 离线"}
                            </Badge>
                            <Badge variant="outline">
                              {row.scope === "list_namespaces" ? "全集群发现" : "单命名空间验证"}
                            </Badge>
                          </div>
                          <p className="mt-1 text-xs text-muted-foreground">
                            台账登记 {row.namespaces.length} 个命名空间 · 最近台账验证 {observedTime(row.verified_at)}
                          </p>
                        </div>
                        <div className="flex flex-wrap gap-2">
                          {admin && (
                            <Button size="sm" disabled={!target || busy} onClick={() => start(row)}>
                              更新纳管范围
                            </Button>
                          )}
                          {renderTargetAction({ target, origin, tab: "credentials", label: "查看目标凭据" })}
                          {targetClusterAvailable(target) !== false &&
                            renderTargetAction({ target, origin, tab: "k8s", label: "进入 K8s 实时资源" })}
                          {admin && (
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={busy}
                              onClick={() => {
                                setOpen(false)
                                setEditor(null)
                                setConfirm({
                                  profile: byId.get(row.asset_id) ?? {
                                    ...emptyProfile,
                                    id: row.asset_id,
                                    name: row.name,
                                  },
                                  source: row,
                                })
                              }}
                            >
                              解除来源关联
                            </Button>
                          )}
                        </div>
                      </div>
                      <AssetNodeLinks
                        assetId={row.asset_id}
                        cluster={row.cluster}
                        instance={row.instance}
                        session={session}
                        open={expanded.has(nodesKey)}
                        onOpenChange={(show) => toggleDetail(nodesKey, show)}
                      />
                    </CardContent>
                  </Card>
                )
              })}

              {overview.scopedAgents.length > 0 && (
                <Card>
                  <CardContent className="space-y-2 p-4">
                    <h3 className="text-sm font-semibold text-foreground">
                      同集群项目专属 Agent（{overview.scopedAgents.length}）
                    </h3>
                    <p className="text-xs text-muted-foreground">
                      以下 Agent 运行在同一集群的独立项目命名空间内，仅授权操作对应项目，已自动收敛至项目总览中。
                    </p>
                    <div className="flex flex-wrap gap-2 pt-1">
                      {overview.scopedAgents.map((agent) => (
                        <Badge key={agent.key} variant={agent.status !== "offline" ? "outline" : "danger"} className="font-mono">
                          {agent.cluster}/{agent.instance}
                        </Badge>
                      ))}
                    </div>
                  </CardContent>
                </Card>
              )}
            </div>
          )}
        </>
      )}
    </section>
  )
}
