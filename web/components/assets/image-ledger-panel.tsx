"use client"

import { copyToClipboard } from "@/lib/core/clipboard"
import {
  Boxes,
  Clock,
  Copy,
  FolderGit2,
  Layers,
  Plus,
  RefreshCw,
  ScanSearch,
  Server,
  ShieldAlert,
  Trash2,
} from "lucide-react"
import { useCallback, useEffect, useMemo, useState } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { ConsolePage } from "@/components/ui"
import type { ImageCatalogSubTab } from "@/lib/console/console-views"
import { listCredentials, type CredentialResource } from "@/lib/credentials/credentials"
import {
  aggregateImageProjects,
  aggregateImageRepositories,
  canonicalImageProjectKey,
  fetchImageLedger,
  fetchImageRepositoryDetail,
  filterImageProjects,
  filterImageRepositories,
  formatImageBytes,
  formatImageRef,
  formatScanInterval,
  imageProjectKey,
  mutateImageLedger,
  shortDigest,
  validateImageRegistryDraft,
  type AggregatedImageProject,
  type AggregatedImageRepository,
  type ImageLedgerFilterState,
  type ImageLedgerResponse,
  type ImageProjectSummary,
  type ImageRegistryDraft,
  type ImageRegistryRecord,
  type ImageRepositoryRecord,
  type ImageScanSchedule,
  type ImageSourceRef,
} from "@/lib/assets/image-ledger"
import { ResourceCatalogPanel, type CatalogRow } from "./resource-catalog-panel"
import {
  Badge,
  Button,
  Card,
  CardContent,
  Checkbox,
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
  PageTabs,
  SegmentedControl,
  Select,
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  Skeleton,
  StatusBanner,
  Switch,
  type ColumnDef,
} from "../ui"

type SubTab = ImageCatalogSubTab

const SCAN_INTERVAL_OPTIONS = [
  { value: 3600, label: "每 1 小时" },
  { value: 21600, label: "每 6 小时（推荐）" },
  { value: 43200, label: "每 12 小时" },
  { value: 86400, label: "每天（24 小时）" },
]

function formatTime(raw?: string | number): string {
  if (!raw) return "—"
  const ms = typeof raw === "number" ? raw : Date.parse(raw)
  if (!Number.isFinite(ms) || ms <= 0) return String(raw)
  return new Date(ms).toLocaleString()
}

function scanStatusVariant(status: string): "success" | "warning" | "danger" | "outline" {
  const s = (status || "").toLowerCase()
  if (s === "ok" || s === "pass" || s === "success") return "success"
  if (s === "warning" || s === "partial") return "warning"
  if (s === "error" || s === "critical" || s === "failed") return "danger"
  return "outline"
}

function scanStatusLabel(status: string): string {
  const s = (status || "").toLowerCase()
  if (s === "ok" || s === "pass" || s === "success") return "已同步"
  if (s === "warning" || s === "partial") return "部分告警"
  if (s === "error" || s === "critical" || s === "failed") return "扫描异常"
  return "待扫描"
}

export function ImageLedgerPanel({
  session,
  targets,
  selectedTarget,
  activeTab,
  onTabChange,
  onOperate,
  onOpenTargetTool,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  activeTab?: SubTab
  onTabChange?: (next: SubTab) => void
  onOperate: (row: CatalogRow, target: Target) => void
  onOpenTargetTool?: (target: Target) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const onlineTargets = useMemo(() => targets.filter((t) => t.status !== "offline"), [targets])
  const onlineSelected = selectedTarget && selectedTarget.status !== "offline" ? selectedTarget : null

  const [internalSubTab, setInternalSubTab] = useState<SubTab>(activeTab ?? "projects")
  const rawSubTab: SubTab = activeTab ?? internalSubTab
  const subTab: SubTab = !isAdmin && (rawSubTab === "registries" || rawSubTab === "schedules") ? "projects" : rawSubTab
  const setSubTab = (next: SubTab) => {
    if (!isAdmin && (next === "registries" || next === "schedules")) return
    if (activeTab === undefined) setInternalSubTab(next)
    onTabChange?.(next)
  }
  const [ledger, setLedger] = useState<ImageLedgerResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [scanning, setScanning] = useState(false)
  const [busy, setBusy] = useState(false)
  const [refreshTick, setRefreshTick] = useState(0)

  const [viewMode, setViewMode] = useState<"canonical" | "by_agent">("canonical")
  const [selectedRepoIds, setSelectedRepoIds] = useState<string[]>([])
  const [batchScanning, setBatchScanning] = useState(false)
  const [copySourceCandidates, setCopySourceCandidates] = useState<{ repo: ImageRepositoryRecord; sources: ImageSourceRef[] } | null>(null)

  const [filter, setFilter] = useState<ImageLedgerFilterState>({
    targetKey: "",
    registry: "",
    projectKey: "",
    sourceKind: "",
    onlyRunning: false,
    onlyVulnerable: false,
    query: "",
  })

  // Version Detail Drawer state
  const [detailRepoId, setDetailRepoId] = useState<string | null>(null)
  const [detailRepo, setDetailRepo] = useState<ImageRepositoryRecord | null>(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const [detailError, setDetailError] = useState("")
  const [copiedKey, setCopiedKey] = useState("")

  // Registry source modal state
  const [regModalOpen, setRegModalOpen] = useState(false)
  const [regDraft, setRegDraft] = useState<ImageRegistryDraft | null>(null)
  const [regFormError, setRegFormError] = useState("")
  const [targetCredentials, setTargetCredentials] = useState<CredentialResource[]>([])
  const [credLoading, setCredLoading] = useState(false)

  // Schedule modal state
  const [schedModalOpen, setSchedModalOpen] = useState(false)
  const [schedDraft, setSchedDraft] = useState<{
    id: string
    name: string
    scopeMode: "all_online" | "targets"
    targetKey: string
    intervalSeconds: number
    enabled: boolean
  } | null>(null)

  const loadLedger = useCallback(async (signal?: AbortSignal) => {
    setLoading(true)
    setError("")
    try {
      const data = await fetchImageLedger(signal)
      if (!signal?.aborted) setLedger(data)
    } catch (e) {
      if (!signal?.aborted) setError(e instanceof Error ? e.message : "读取镜像台账失败")
    } finally {
      if (!signal?.aborted) setLoading(false)
    }
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    void loadLedger(controller.signal)
    return () => controller.abort()
  }, [loadLedger, refreshTick])

  useEffect(() => {
    if (!detailRepoId) {
      setDetailRepo(null)
      setDetailError("")
      return
    }
    const controller = new AbortController()
    setDetailLoading(true)
    setDetailError("")
    fetchImageRepositoryDetail(detailRepoId, controller.signal)
      .then((repo) => {
        if (!controller.signal.aborted) setDetailRepo(repo)
      })
      .catch((e) => {
        if (!controller.signal.aborted) setDetailError(e instanceof Error ? e.message : "读取版本详情失败")
      })
      .finally(() => {
        if (!controller.signal.aborted) setDetailLoading(false)
      })
    return () => controller.abort()
  }, [detailRepoId])

  // Load DoOps managed credentials bound to the selected target in Registry modal
  useEffect(() => {
    if (!regModalOpen || !regDraft?.cluster || !regDraft?.instance) {
      setTargetCredentials([])
      return
    }
    const matchedTarget = targets.find((t) => t.cluster === regDraft.cluster && t.instance === regDraft.instance)
    if (!matchedTarget) {
      setTargetCredentials([])
      return
    }
    const controller = new AbortController()
    setCredLoading(true)
    listCredentials(session, matchedTarget, "target", controller.signal)
      .then((items) => {
        if (!controller.signal.aborted) {
          setTargetCredentials(
            items.filter((c) => c.state === "active" && (c.type === "registry" || c.type === "opaque")),
          )
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setTargetCredentials([])
      })
      .finally(() => {
        if (!controller.signal.aborted) setCredLoading(false)
      })
    return () => controller.abort()
  }, [regModalOpen, regDraft?.cluster, regDraft?.instance, session, targets])

  const registries = useMemo(() => ledger?.registries ?? [], [ledger])
  const allProjects = useMemo(() => ledger?.projects ?? [], [ledger])
  const allRepositories = useMemo(() => ledger?.repositories ?? [], [ledger])
  const schedules = useMemo(() => ledger?.schedules ?? [], [ledger])

  const uniqueRegistries = useMemo(
    () => [...new Set([...registries.map((r) => r.registry), ...allRepositories.map((r) => r.registry)])].sort(),
    [registries, allRepositories],
  )

  const uniqueTargetKeys = useMemo(() => {
    const keys = new Set<string>()
    for (const t of targets) keys.add(t.key)
    for (const r of registries) keys.add(`${r.cluster}/${r.instance}`)
    for (const r of allRepositories) keys.add(`${r.cluster}/${r.instance}`)
    return [...keys].sort()
  }, [targets, registries, allRepositories])

  const aggregatedProjects = useMemo(
    () => aggregateImageProjects(allProjects, allRepositories),
    [allProjects, allRepositories],
  )
  const aggregatedRepositories = useMemo(
    () => aggregateImageRepositories(allRepositories),
    [allRepositories],
  )

  const visibleProjects = useMemo<(ImageProjectSummary | AggregatedImageProject)[]>(() => {
    if (viewMode === "by_agent") return filterImageProjects(allProjects, filter)
    return aggregatedProjects.filter((p) => {
      if (filter.targetKey && !p.sources.some((s) => s.targetKey === filter.targetKey)) return false
      if (filter.registry && p.registry.toLowerCase() !== filter.registry.toLowerCase()) return false
      if (filter.sourceKind && !allRepositories.some((r) => canonicalImageProjectKey(r) === p.canonicalKey && r.source_kind === filter.sourceKind)) return false
      if (filter.onlyRunning && p.running_count <= 0) return false
      if (filter.onlyVulnerable && p.vuln_critical + p.vuln_high <= 0) return false
      return true
    })
  }, [aggregatedProjects, allProjects, allRepositories, filter, viewMode])

  const visibleRepositories = useMemo<(ImageRepositoryRecord | AggregatedImageRepository)[]>(() => {
    if (viewMode === "by_agent") return filterImageRepositories(allRepositories, filter)
    const term = filter.query.trim().toLowerCase()
    return aggregatedRepositories.filter((r) => {
      if (filter.targetKey && !r.sources.some((s) => s.targetKey === filter.targetKey)) return false
      if (filter.registry && r.registry.toLowerCase() !== filter.registry.toLowerCase()) return false
      if (filter.projectKey && canonicalImageProjectKey(r) !== filter.projectKey) return false
      if (filter.sourceKind && !r.sources.some((s) => s.source_kind === filter.sourceKind)) return false
      if (filter.onlyRunning && r.running_count <= 0) return false
      if (filter.onlyVulnerable && r.vuln_critical + r.vuln_high <= 0) return false
      if (term) {
        const sourcesText = r.sources.map((s) => s.targetKey).join(" ")
        const hay = `${r.registry} ${r.project} ${r.repository} ${r.image_name} ${r.latest_tag} ${sourcesText}`.toLowerCase()
        if (!hay.includes(term)) return false
      }
      return true
    })
  }, [aggregatedRepositories, allRepositories, filter, viewMode])

  const displayProjectCount = viewMode === "canonical" ? aggregatedProjects.length : allProjects.length
  const displayRepoCount = viewMode === "canonical" ? aggregatedRepositories.length : allRepositories.length

  const openImageToolForRepo = useCallback(
    (repo: ImageRepositoryRecord, tagOverride?: string) => {
      const target = onlineTargets.find((t) => t.cluster === repo.cluster && t.instance === repo.instance)
      if (!target) return
      const version = tagOverride || repo.latest_tag || "latest"
      const syntheticRow: CatalogRow = {
        id: repo.id,
        kind: "image",
        name: `${repo.project}/${repo.image_name}`,
        environment: "",
        cluster: repo.cluster,
        instance: repo.instance,
        details: {
          registry: repo.registry,
          repository: repo.repository,
          version,
        },
        revision: 1,
      }
      onOperate(syntheticRow, target)
    },
    [onlineTargets, onOperate],
  )

  async function triggerScan(opts?: { cluster?: string; instance?: string; registry?: string; credential?: string }) {
    if (scanning) return
    setScanning(true)
    setError("")
    setNotice("")
    try {
      const cluster = opts?.cluster ?? (filter.targetKey ? filter.targetKey.split("/", 2)[0] : onlineSelected?.cluster ?? "")
      const instance = opts?.instance ?? (filter.targetKey ? filter.targetKey.split("/", 2)[1] : onlineSelected?.instance ?? "")
      const payload: Record<string, unknown> = {
        action: "scan",
        scan_harbor: true,
        scan_runtime: !opts?.registry,
        max_tags_per_repo: 15,
      }
      if (cluster && instance) {
        payload.cluster = cluster
        payload.instance = instance
      }
      if (opts?.registry) payload.registry = opts.registry
      if (opts?.credential) payload.harbor_credential = opts.credential

      const res = await mutateImageLedger<{
        run?: { id?: string; status?: string; summary?: string }
        synced_registries?: number
        synced_repositories?: number
      }>(payload)
      const regs = res.synced_registries ?? 0
      const repos = res.synced_repositories ?? 0
      setNotice(`扫描完成（${res.run?.summary || res.run?.status || "ok"}）：同步 ${regs} 个 Harbor 源、${repos} 个镜像仓库。`)
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message : "镜像自动发现扫描失败")
    } finally {
      setScanning(false)
    }
  }

  function openNewRegistryModal() {
    const def = onlineSelected ?? targets[0]
    setRegFormError("")
    setRegDraft({
      id: "",
      cluster: def?.cluster ?? "",
      instance: def?.instance ?? "",
      registry: "",
      name: "",
      endpoint_url: "",
      provider: "harbor",
      credential_name: "",
      tls_insecure: true,
      enabled: true,
      expected_revision: 0,
    })
    setRegModalOpen(true)
  }

  function openEditRegistryModal(reg: ImageRegistryRecord) {
    setRegFormError("")
    setRegDraft({
      id: reg.id,
      cluster: reg.cluster,
      instance: reg.instance,
      registry: reg.registry,
      name: reg.name,
      endpoint_url: reg.endpoint_url,
      provider: reg.provider === "oci" ? "oci" : "harbor",
      credential_name: reg.credential_name,
      tls_insecure: reg.tls_insecure,
      enabled: reg.enabled,
      expected_revision: reg.revision,
    })
    setRegModalOpen(true)
  }

  async function saveRegistry() {
    if (!regDraft) return
    const validationErr = validateImageRegistryDraft(regDraft)
    if (validationErr) {
      setRegFormError(validationErr)
      return
    }
    setBusy(true)
    setRegFormError("")
    try {
      await mutateImageLedger({
        action: "upsert_registry",
        id: regDraft.id || undefined,
        cluster: regDraft.cluster,
        instance: regDraft.instance,
        registry: regDraft.registry.trim(),
        name: regDraft.name.trim() || regDraft.registry.trim(),
        endpoint_url: regDraft.endpoint_url.trim(),
        provider: regDraft.provider,
        credential_name: regDraft.credential_name.trim(),
        tls_insecure: regDraft.tls_insecure,
        enabled: regDraft.enabled,
        expected_revision: regDraft.expected_revision,
      })
      setRegModalOpen(false)
      setRegDraft(null)
      setNotice("Harbor / 仓库源配置已保存。")
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setRegFormError(e instanceof Error ? e.message : "保存仓库源失败")
    } finally {
      setBusy(false)
    }
  }

  async function deleteRegistry(reg: ImageRegistryRecord, deleteRepos: boolean) {
    setBusy(true)
    setError("")
    try {
      await mutateImageLedger({
        action: "delete_registry",
        id: reg.id,
        delete_repositories: deleteRepos,
      })
      setNotice(`已移除仓库源 ${reg.registry}。`)
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message : "删除仓库源失败")
    } finally {
      setBusy(false)
    }
  }

  function openScheduleModal(existing?: ImageScanSchedule) {
    const defKey = onlineSelected?.key ?? targets[0]?.key ?? ""
    if (existing) {
      const firstTarget = existing.targets?.[0]
      setSchedDraft({
        id: existing.id,
        name: existing.name,
        scopeMode: existing.scope_mode === "targets" ? "targets" : "all_online",
        targetKey: firstTarget ? `${firstTarget.cluster}/${firstTarget.instance}` : defKey,
        intervalSeconds: existing.interval_seconds || 21600,
        enabled: existing.enabled,
      })
    } else {
      setSchedDraft({
        id: "",
        name: onlineSelected ? `Harbor 镜像自动扫描 (${onlineSelected.instance})` : "Harbor 镜像台账自动扫描",
        scopeMode: onlineSelected ? "targets" : "all_online",
        targetKey: defKey,
        intervalSeconds: 21600,
        enabled: true,
      })
    }
    setSchedModalOpen(true)
  }

  async function saveSchedule() {
    if (!schedDraft) return
    setBusy(true)
    setError("")
    try {
      const payload: Record<string, unknown> = {
        action: "upsert_schedule",
        schedule_id: schedDraft.id || undefined,
        schedule_name: schedDraft.name.trim() || "Harbor 镜像台账自动扫描",
        scope_mode: schedDraft.scopeMode,
        interval_seconds: schedDraft.intervalSeconds,
        enabled: schedDraft.enabled,
      }
      if (schedDraft.scopeMode === "targets" && schedDraft.targetKey) {
        const [cluster, instance] = schedDraft.targetKey.split("/", 2)
        payload.targets = [{ cluster, instance }]
      }
      await mutateImageLedger(payload)
      setSchedModalOpen(false)
      setSchedDraft(null)
      setNotice("镜像自动扫描计划已更新（由 Gateway 调度引擎统一执行）。")
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message : "保存自动扫描计划失败")
    } finally {
      setBusy(false)
    }
  }

  async function toggleSchedule(s: ImageScanSchedule, nextEnabled: boolean) {
    setBusy(true)
    setError("")
    try {
      await mutateImageLedger({
        action: "upsert_schedule",
        schedule_id: s.id,
        schedule_name: s.name,
        scope_mode: s.scope_mode,
        targets: s.targets,
        interval_seconds: s.interval_seconds,
        enabled: nextEnabled,
      })
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message : "更新计划状态失败")
    } finally {
      setBusy(false)
    }
  }

  async function deleteSchedule(id: string) {
    setBusy(true)
    setError("")
    try {
      await mutateImageLedger({ action: "delete_schedule", schedule_id: id })
      setNotice("已删除自动扫描计划。")
      setRefreshTick((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message : "删除扫描计划失败")
    } finally {
      setBusy(false)
    }
  }

  async function copyText(key: string, text: string) {
    if (await copyToClipboard(text)) {
      setCopiedKey(key)
      setTimeout(() => setCopiedKey((curr) => (curr === key ? "" : curr)), 1600)
    }
  }

  const handleCopyAction = useCallback(
    (repo: ImageRepositoryRecord | AggregatedImageRepository) => {
      const agg = "sources" in repo ? repo : null
      if (!agg || agg.sources.length <= 1) {
        openImageToolForRepo(repo)
        return
      }
      const onlineSources = agg.sources.filter((s) =>
        onlineTargets.some((t) => t.cluster === s.cluster && t.instance === s.instance),
      )
      if (onlineSources.length === 1) {
        const src = onlineSources[0]
        const targetRepo = allRepositories.find((x) => x.id === src.repoId) ?? { ...repo, cluster: src.cluster, instance: src.instance }
        openImageToolForRepo(targetRepo)
        return
      }
      if (onlineSources.length > 1) {
        setCopySourceCandidates({ repo, sources: onlineSources })
      }
    },
    [allRepositories, onlineTargets, openImageToolForRepo],
  )

  async function batchScanSelected(ids: string[]) {
    if (batchScanning || ids.length === 0) return
    setBatchScanning(true)
    setError("")
    setNotice("")
    const selectedItems = visibleRepositories.filter((r) => {
      const rowId = viewMode === "canonical" && "canonicalKey" in r ? r.canonicalKey : r.id
      return ids.includes(rowId)
    })
    const tasks = new Map<string, { cluster: string; instance: string; registry: string }>()
    let skipped = 0
    for (const item of selectedItems) {
      const sources: ImageSourceRef[] = "sources" in item ? item.sources : [{
        repoId: item.id,
        cluster: item.cluster,
        instance: item.instance,
        targetKey: `${item.cluster}/${item.instance}`,
        source_kind: item.source_kind,
        latest_pushed_at: item.latest_pushed_at,
        vuln_status: item.vuln_status,
        vuln_critical: item.vuln_critical,
        vuln_high: item.vuln_high,
        running_count: item.running_count,
        tag_count: item.tag_count,
      }]
      const harborOnline = sources.find(
        (s) =>
          s.source_kind === "harbor" &&
          onlineTargets.some((t) => t.cluster === s.cluster && t.instance === s.instance),
      )
      if (!harborOnline) {
        skipped++
        continue
      }
      const key = `${harborOnline.cluster}/${harborOnline.instance}|${item.registry}`
      if (!tasks.has(key)) {
        tasks.set(key, { cluster: harborOnline.cluster, instance: harborOnline.instance, registry: item.registry })
      }
    }
    if (tasks.size === 0) {
      setBatchScanning(false)
      setError(`所选 ${ids.length} 项中没有在线的 Harbor 仓库来源可触发扫描（已跳过 ${skipped} 项离线或仅运行态镜像）。`)
      return
    }
    let okCount = 0
    const failures: string[] = []
    for (const t of tasks.values()) {
      try {
        await mutateImageLedger({
          action: "scan",
          scan_harbor: true,
          scan_runtime: false,
          max_tags_per_repo: 15,
          cluster: t.cluster,
          instance: t.instance,
          registry: t.registry,
        })
        okCount++
      } catch (e) {
        failures.push(`${t.cluster}/${t.instance} (${t.registry})：${e instanceof Error ? e.message : "扫描失败"}`)
      }
    }
    setBatchScanning(false)
    if (failures.length > 0) {
      setError(`批量扫描部分失败（成功 ${okCount}，失败 ${failures.length}，跳过 ${skipped}）：${failures.join("；")}`)
    } else {
      setNotice(`已完成 ${okCount} 个仓库源扫描${skipped > 0 ? `（跳过 ${skipped} 项离线或仅运行态镜像）` : ""}。`)
      setSelectedRepoIds([])
    }
    setRefreshTick((n) => n + 1)
  }

  const repoColumns = useMemo<ColumnDef<ImageRepositoryRecord | AggregatedImageRepository, unknown>[]>(
    () => [
      {
        accessorKey: "project",
        header: ({ column }) => <DataTableColumnHeader column={column} title="项目" />,
        meta: { label: "项目" },
        cell: ({ row }) => (
          <div className="flex max-w-28 flex-col gap-0.5 leading-tight">
            <DataTableEllipsis maxWidth="xs" mono title={row.original.project} className="text-xs font-medium text-foreground">
              {row.original.project}
            </DataTableEllipsis>
            <DataTableEllipsis maxWidth="xs" title={row.original.registry} className="text-2xs text-muted-foreground">
              {row.original.registry}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "image_name",
        header: ({ column }) => <DataTableColumnHeader column={column} title="镜像" />,
        meta: { label: "镜像" },
        cell: ({ row }) => {
          const r = row.original
          const sources = "sources" in r ? r.sources : null
          const sourceKeys = sources ? [...new Set(sources.map((s) => s.targetKey))] : [`${r.cluster}/${r.instance}`]
          return (
            <div className="flex max-w-52 min-w-0 flex-col gap-1 leading-tight">
              <Button
                type="button"
                variant="link"
                size="sm"
                onClick={() => setDetailRepoId(r.id)}
                className="h-auto justify-start truncate p-0 text-left font-mono text-xs font-semibold"
              >
                {r.image_name}
              </Button>
              <div className="flex flex-wrap items-center gap-1">
                <Badge variant={r.source_kind === "harbor" ? "primary" : "outline"}>
                  {r.source_kind === "harbor" ? "Harbor" : r.source_kind === "runtime" ? "运行发现" : "手工"}
                </Badge>
                {sourceKeys.slice(0, 2).map((k) => (
                  <Badge key={k} variant="outline" className="font-mono">
                    {k}
                  </Badge>
                ))}
                {sourceKeys.length > 2 && (
                  <Badge variant="outline" className="font-mono" title={sourceKeys.join(", ")}>
                    +{sourceKeys.length - 2}
                  </Badge>
                )}
                {!r.project_public && <Badge variant="warning">私有</Badge>}
              </div>
            </div>
          )
        },
      },
      {
        id: "versions",
        accessorFn: (r) => r.tag_count,
        header: ({ column }) => <DataTableColumnHeader column={column} title="版本数 / 最新" />,
        meta: { label: "版本数 / 最新" },
        cell: ({ row }) => {
          const r = row.original
          return (
            <div className="flex max-w-32 flex-col items-start gap-0.5 leading-tight">
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => setDetailRepoId(r.id)}
                className="h-6 whitespace-nowrap px-2 font-mono text-xs"
              >
                {r.tag_count} 个版本
              </Button>
              {r.latest_tag && (
                <DataTableEllipsis maxWidth="xs" mono title={r.latest_tag} className="text-2xs text-muted-foreground">
                  {r.latest_tag}
                </DataTableEllipsis>
              )}
            </div>
          )
        },
      },
      {
        id: "running",
        accessorFn: (r) => r.running_count,
        header: ({ column }) => <DataTableColumnHeader column={column} title="集群使用" />,
        meta: { label: "集群使用" },
        cell: ({ row }) =>
          row.original.running_count > 0 ? (
            <Badge variant="success" className="whitespace-nowrap">{row.original.running_count} 个负载</Badge>
          ) : (
            <span className="whitespace-nowrap text-xs text-muted-foreground">未使用</span>
          ),
      },
      {
        id: "vulns",
        accessorFn: (r) => r.vuln_critical * 1000 + r.vuln_high,
        header: ({ column }) => <DataTableColumnHeader column={column} title="漏洞风险" />,
        meta: { label: "漏洞风险" },
        cell: ({ row }) => {
          const r = row.original
          const scannedBy = "scanned_by" in r ? r.scanned_by : undefined
          if (r.vuln_status !== "scanned" && r.vuln_critical + r.vuln_high + r.vuln_medium + r.vuln_low === 0) {
            return <span className="whitespace-nowrap text-xs text-muted-foreground">未扫描</span>
          }
          if (r.vuln_critical > 0 || r.vuln_high > 0) {
            return (
              <div className="flex flex-wrap items-center gap-1" title={scannedBy ? `扫描来源：${scannedBy}` : undefined}>
                {r.vuln_critical > 0 && <Badge variant="danger">严重 {r.vuln_critical}</Badge>}
                {r.vuln_high > 0 && <Badge variant="warning">高危 {r.vuln_high}</Badge>}
                {scannedBy && <span className="font-mono text-2xs text-muted-foreground">{scannedBy.split("/")[1] || scannedBy}</span>}
              </div>
            )
          }
          return (
            <Badge variant="success" className="whitespace-nowrap" title={scannedBy ? `扫描来源：${scannedBy}` : undefined}>
              无高危
            </Badge>
          )
        },
      },
      {
        id: "actions",
        header: "操作",
        enableSorting: false,
        meta: { align: "right", sticky: "right", hideable: false },
        cell: ({ row }) => {
          const r = row.original
          const sources = "sources" in r ? r.sources : null
          const online = sources
            ? sources.some((s) => onlineTargets.some((t) => t.cluster === s.cluster && t.instance === s.instance))
            : onlineTargets.some((t) => t.cluster === r.cluster && t.instance === r.instance)
          return (
            <DataTableRowActions
              primary={[
                {
                  key: "detail",
                  label: "详情",
                  variant: "primary",
                  onClick: () => setDetailRepoId(r.id),
                },
                {
                  key: "copy",
                  label: "复制",
                  disabled: !online || busy,
                  title: online ? "带入镜像工作台执行复制或同步" : "归属 Agent 当前离线",
                  onClick: () => handleCopyAction(r),
                },
              ]}
            />
          )
        },
      },
    ],
    [busy, handleCopyAction, onlineTargets],
  )

  const summary = ledger?.summary ?? {
    registries_total: 0,
    projects_total: 0,
    repositories_total: 0,
    tags_total: 0,
    running_repos_total: 0,
    vuln_critical_total: 0,
    vuln_high_total: 0,
    stale_repos_total: 0,
    total_size_bytes: 0,
  }

  const runningTagsInDetail = useMemo(() => {
    const s = new Set<string>()
    for (const wk of detailRepo?.workloads ?? []) {
      if (wk.tag) s.add(wk.tag)
    }
    return s
  }, [detailRepo])

  return (
    <ConsolePage aria-label="镜像管理" contentClassName="space-y-4">
      <PageHeader
        title="镜像台账"
        badge={
          <Badge variant="outline" className="font-mono">
            {summary.projects_total} 项目 / {summary.repositories_total} 镜像
          </Badge>
        }
        description="自动发现并收录 Harbor 仓库与集群运行态镜像，按项目与镜像归集，版本号与 Digest 集中在详情查看；仓库凭据统一由 DoOps 托管。"
        actions={
          <>
            {isAdmin && subTab !== "manual" && (
              <Button
                size="sm"
                variant="primary"
                disabled={scanning || busy || onlineTargets.length === 0}
                onClick={() => void triggerScan()}
                title={
                  onlineTargets.length === 0
                    ? "当前没有在线 Agent 目标"
                    : filter.targetKey
                      ? `立即扫描目标 ${filter.targetKey} 的 Harbor 与运行态镜像`
                      : onlineSelected
                        ? `立即扫描当前目标 ${onlineSelected.cluster}/${onlineSelected.instance} 的 Harbor 与运行态镜像`
                        : "立即扫描全部在线目标的 Harbor 与运行态镜像"
                }
              >
                <ScanSearch aria-hidden="true" className={`size-3.5 ${scanning ? "motion-safe:animate-spin" : ""}`} />
                {scanning ? "正在扫描发现…" : "立即发现并扫描"}
              </Button>
            )}
            {onlineSelected && onOpenTargetTool && (
              <Button size="sm" disabled={busy} onClick={() => onOpenTargetTool(onlineSelected)}>
                镜像工作台（{onlineSelected.instance}）
              </Button>
            )}
            {subTab !== "manual" && (
              <Button size="sm" disabled={loading || scanning} onClick={() => setRefreshTick((n) => n + 1)}>
                <RefreshCw aria-hidden="true" className={`size-3.5 ${loading ? "motion-safe:animate-spin" : ""}`} />
                刷新
              </Button>
            )}
          </>
        }
      />

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {notice && <StatusBanner tone="success">{notice}</StatusBanner>}

      {subTab === "projects" && (
        <section aria-label="镜像资产概览" className={isAdmin ? "grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5" : "grid grid-cols-2 gap-3 lg:grid-cols-4"}>
        {isAdmin && (
          <Card>
            <CardContent className="p-3.5">
              <div className="flex items-center justify-between text-xs text-muted-foreground">
                <span>Harbor / 仓库源</span>
                <Server aria-hidden="true" className="size-3.5 text-primary" />
              </div>
              <div className="mt-1 font-mono text-xl font-semibold text-foreground">{summary.registries_total}</div>
              <p className="mt-0.5 text-xs text-muted-foreground">自动发现与登记源</p>
            </CardContent>
          </Card>
        )}
        <Card>
          <CardContent className="p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span>项目总数</span>
              <FolderGit2 aria-hidden="true" className="size-3.5 text-primary" />
            </div>
            <div className="mt-1 font-mono text-xl font-semibold text-foreground">{summary.projects_total}</div>
            <p className="mt-0.5 text-xs text-muted-foreground">按项目分组治理</p>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span>收录镜像</span>
              <Layers aria-hidden="true" className="size-3.5 text-primary" />
            </div>
            <div className="mt-1 font-mono text-xl font-semibold text-foreground">{summary.repositories_total}</div>
            <p className="mt-0.5 text-xs text-muted-foreground">共 {summary.tags_total} 个版本</p>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span>集群运行中</span>
              <Boxes aria-hidden="true" className="size-3.5 text-primary" />
            </div>
            <div className="mt-1 font-mono text-xl font-semibold text-foreground">{summary.running_repos_total}</div>
            <p className="mt-0.5 text-xs text-muted-foreground">已关联在线工作负载</p>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="p-3.5">
            <div className="flex items-center justify-between text-xs text-muted-foreground">
              <span>严重 / 高危漏洞</span>
              <ShieldAlert aria-hidden="true" className="size-3.5 text-warning" />
            </div>
            <div className="mt-1 font-mono text-xl font-semibold text-foreground">
              {summary.vuln_critical_total + summary.vuln_high_total}
            </div>
            <p className="mt-0.5 text-xs text-muted-foreground">
              严重 {summary.vuln_critical_total} · 高危 {summary.vuln_high_total}
            </p>
          </CardContent>
        </Card>
        </section>
      )}

      <PageTabs
        ariaLabel="镜像台账视图"
        value={subTab}
        onChange={setSubTab}
        items={[
          { id: "projects", label: `项目与镜像 (${summary.repositories_total})` },
          ...(isAdmin
            ? [
                { id: "registries" as SubTab, label: `Harbor 仓库源 (${summary.registries_total})` },
                { id: "schedules" as SubTab, label: `自动扫描策略 (${schedules.length})` },
              ]
            : []),
          { id: "manual", label: "手工登记目录" },
        ]}
      />

      {subTab === "projects" && (
        <div className="space-y-4">
          <FilterBar>
            <SegmentedControl
              ariaLabel="镜像台账视角"
              value={viewMode}
              onChange={(next) => {
                setViewMode(next)
                setFilter((f) => ({ ...f, projectKey: "" }))
                setSelectedRepoIds([])
              }}
              options={[
                { value: "canonical" as const, label: `去重总览 (${aggregatedRepositories.length})` },
                { value: "by_agent" as const, label: `按 Agent 明细 (${allRepositories.length})` },
              ]}
            />
            <Select
              scale="sm"
              aria-label="按目标 Agent 筛选"
              value={filter.targetKey}
              onChange={(e) => setFilter((f) => ({ ...f, targetKey: e.target.value, projectKey: "" }))}
            >
              <option value="">全部 Agent 目标</option>
              {uniqueTargetKeys.map((k) => (
                <option key={k} value={k}>
                  {k}
                </option>
              ))}
            </Select>
            <Select
              scale="sm"
              aria-label="按仓库源筛选"
              value={filter.registry}
              onChange={(e) => setFilter((f) => ({ ...f, registry: e.target.value, projectKey: "" }))}
            >
              <option value="">全部仓库源</option>
              {uniqueRegistries.map((reg) => (
                <option key={reg} value={reg}>
                  {reg}
                </option>
              ))}
            </Select>
            <Select
              scale="sm"
              aria-label="按来源类型筛选"
              value={filter.sourceKind}
              onChange={(e) => setFilter((f) => ({ ...f, sourceKind: e.target.value, projectKey: "" }))}
            >
              <option value="">全部来源</option>
              <option value="harbor">Harbor 仓库</option>
              <option value="runtime">集群运行发现</option>
            </Select>
            <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <Checkbox
                checked={filter.onlyRunning}
                onChange={(e) => setFilter((f) => ({ ...f, onlyRunning: e.target.checked }))}
              />
              仅集群运行中
            </label>
            <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <Checkbox
                checked={filter.onlyVulnerable}
                onChange={(e) => setFilter((f) => ({ ...f, onlyVulnerable: e.target.checked }))}
              />
              仅含高危漏洞
            </label>
            <Input
              type="search"
              scale="sm"
              aria-label="搜索项目或镜像"
              className="w-full sm:ml-auto sm:w-64"
              placeholder="搜索项目、镜像、仓库或最新 Tag"
              value={filter.query}
              onChange={(e) => setFilter((f) => ({ ...f, query: e.target.value }))}
            />
          </FilterBar>

          {loading && !ledger ? (
            <div role="status" className="space-y-2">
              <span className="sr-only">正在读取镜像台账…</span>
              <Skeleton className="h-12 w-full" />
              <Skeleton className="h-48 w-full" />
            </div>
          ) : allRepositories.length === 0 ? (
            <EmptyState
              icon={<Layers className="size-6" aria-hidden="true" />}
              title="镜像台账尚未收录 Harbor 或运行镜像"
              description={
                isAdmin
                  ? "点击「立即发现并扫描」自动探测目标上的 Harbor 实例（K8s Service / 机器资产 Harbor 主机）与运行中容器镜像，按项目归集入账。"
                  : "当前授权目标范围内暂无已收录的运行镜像；请联系平台管理员扫描或登记仓库源。"
              }
              action={
                isAdmin ? (
                  <div className="flex flex-wrap gap-2">
                    <Button
                      size="sm"
                      variant="primary"
                      disabled={scanning || onlineTargets.length === 0}
                      onClick={() => void triggerScan()}
                    >
                      <ScanSearch aria-hidden="true" className="size-3.5" />
                      立即发现并扫描
                    </Button>
                    <Button size="sm" onClick={openNewRegistryModal}>
                      <Plus aria-hidden="true" className="size-3.5" />
                      手动登记 Harbor 源
                    </Button>
                  </div>
                ) : undefined
              }
            />
          ) : (
            <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
              <Card className="lg:col-span-3">
                <CardContent className="space-y-2 p-3">
                  <div className="flex items-center justify-between px-1">
                    <h2 className="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
                      项目目录（{visibleProjects.length}）
                    </h2>
                    {filter.projectKey && (
                      <Button
                        size="sm"
                        variant="ghost"
                        className="h-6 px-2 text-xs"
                        onClick={() => setFilter((f) => ({ ...f, projectKey: "" }))}
                      >
                        显示全部
                      </Button>
                    )}
                  </div>
                  <div className="max-h-96 space-y-1 overflow-y-auto pr-1">
                    <Button
                      type="button"
                      variant={filter.projectKey === "" ? "primary" : "ghost"}
                      size="sm"
                      className="h-auto w-full justify-between px-2.5 py-2 text-left"
                      onClick={() => setFilter((f) => ({ ...f, projectKey: "" }))}
                    >
                      <span className="font-medium">全部项目</span>
                      <Badge variant={filter.projectKey === "" ? "outline" : "default"} className="font-mono">
                        {displayRepoCount}
                      </Badge>
                    </Button>
                    {visibleProjects.map((proj) => {
                      const key = viewMode === "canonical" && "canonicalKey" in proj ? proj.canonicalKey : imageProjectKey(proj)
                      const active = filter.projectKey === key
                      return (
                        <Button
                          key={key}
                          type="button"
                          variant={active ? "primary" : "ghost"}
                          size="sm"
                          className="h-auto w-full flex-col items-stretch gap-1 px-2.5 py-2 text-left"
                          onClick={() => setFilter((f) => ({ ...f, projectKey: active ? "" : key }))}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="truncate font-mono text-xs font-semibold">{proj.project}</span>
                            <div className="flex shrink-0 items-center gap-1">
                              {proj.running_count > 0 && (
                                <Badge variant="success" className="font-mono">
                                  运行 {proj.running_count}
                                </Badge>
                              )}
                              <Badge variant="outline" className="font-mono">
                                {proj.repository_count}
                              </Badge>
                            </div>
                          </div>
                          <div className="flex items-center justify-between gap-2 text-xs opacity-80">
                            <span className="truncate font-mono">{proj.registry}</span>
                            <span>
                              {proj.source_kind === "runtime" ? "运行发现" : proj.public ? "公开" : "私有"}
                              {proj.vuln_critical + proj.vuln_high > 0
                                ? ` · 高危 ${proj.vuln_critical + proj.vuln_high}`
                                : ""}
                            </span>
                          </div>
                        </Button>
                      )
                    })}
                  </div>
                </CardContent>
              </Card>

              <div className="min-w-0 lg:col-span-9">
                {visibleRepositories.length === 0 ? (
                  <EmptyState
                    title="当前筛选条件下没有匹配的镜像"
                    action={
                      <Button
                        size="sm"
                        onClick={() =>
                          setFilter({
                            targetKey: "",
                            registry: "",
                            projectKey: "",
                            sourceKind: "",
                            onlyRunning: false,
                            onlyVulnerable: false,
                            query: "",
                          })
                        }
                      >
                        清空筛选
                      </Button>
                    }
                  />
                ) : (
                  <>
                  <DataTable
                    density="compact"
                    stickyHeader
                    maxHeightClassName="max-h-[calc(100dvh-20rem)]"
                    columnToggle
                    columns={repoColumns}
                    data={visibleRepositories}
                    getRowId={(r) => (viewMode === "canonical" && "canonicalKey" in r ? r.canonicalKey : r.id)}
                    selectedIds={selectedRepoIds}
                    onSelectedIdsChange={setSelectedRepoIds}
                    selectionUnit="个镜像"
                    exportCsv={{
                      filename: "doops-images.csv",
                      columns: [
                        { header: "仓库地址", value: (r) => r.registry },
                        { header: "项目", value: (r) => r.project },
                        { header: "镜像名", value: (r) => r.image_name },
                        {
                          header: "来源 Agent",
                          value: (r) => ("sources" in r ? [...new Set(r.sources.map((s) => s.targetKey))].join(";") : `${r.cluster}/${r.instance}`),
                        },
                        { header: "版本数", value: (r) => r.tag_count },
                        { header: "最新 Tag", value: (r) => r.latest_tag },
                        { header: "运行负载数", value: (r) => r.running_count },
                        { header: "严重漏洞", value: (r) => r.vuln_critical },
                        { header: "高危漏洞", value: (r) => r.vuln_high },
                      ],
                    }}
                    toolbarMeta={
                      <span>
                        {viewMode === "canonical" ? "已按仓库与镜像名去重" : "逐 Agent 原始记录"} ·{" "}
                        {displayProjectCount} 项目 / {displayRepoCount} 镜像
                      </span>
                    }
                    batchBar={
                      isAdmin
                        ? ({ selectedIds: ids }) => (
                            <Button
                              size="sm"
                              className="h-7 px-2 text-xs"
                              disabled={batchScanning || scanning}
                              onClick={() => void batchScanSelected(ids)}
                            >
                              {batchScanning ? "扫描中…" : "批量触发扫描"}
                            </Button>
                          )
                        : undefined
                    }
                    paginate={visibleRepositories.length > 20}
                    initialPageSize={20}
                  />
                  <Dialog open={Boolean(copySourceCandidates)} onOpenChange={(open) => { if (!open) setCopySourceCandidates(null) }}>
                    <DialogContent>
                      <DialogHeader>
                        <DialogTitle>选择执行同步的 Agent 来源</DialogTitle>
                        <DialogDescription>
                          该镜像同时存在于多个在线 Agent 扫描范围内，请选择用于带入镜像工作台的目标。
                        </DialogDescription>
                      </DialogHeader>
                      <DialogBody className="space-y-2">
                        {copySourceCandidates?.sources.map((src) => (
                          <Button
                            key={src.repoId}
                            type="button"
                            variant="outline"
                            className="w-full justify-between font-mono text-xs"
                            onClick={() => {
                              const found = allRepositories.find((x) => x.id === src.repoId)
                              const targetRepo = found ?? { ...copySourceCandidates.repo, cluster: src.cluster, instance: src.instance }
                              setCopySourceCandidates(null)
                              openImageToolForRepo(targetRepo)
                            }}
                          >
                            <span>{src.targetKey}</span>
                            <span className="text-muted-foreground">{src.source_kind === "harbor" ? "Harbor" : "运行发现"}</span>
                          </Button>
                        ))}
                      </DialogBody>
                      <DialogFooter>
                        <Button size="sm" onClick={() => setCopySourceCandidates(null)}>取消</Button>
                      </DialogFooter>
                    </DialogContent>
                  </Dialog>
                  </>
                )}
              </div>
            </div>
          )}
        </div>
      )}

      {subTab === "registries" && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-xs text-muted-foreground">
              自动发现 K8s 集群内 Harbor、CMDB 机器资产中的 Harbor 主机，也可手动登记额外 Harbor / OCI 源。凭据统一引用 DoOps 托管凭据，绝不明文保存。
            </p>
            <Button size="sm" variant="primary" disabled={busy || targets.length === 0} onClick={openNewRegistryModal}>
              <Plus aria-hidden="true" className="size-3.5" />
              登记 Harbor 源
            </Button>
          </div>
          {registries.length === 0 ? (
            <EmptyState
              icon={<Server className="size-6" aria-hidden="true" />}
              title="尚未发现或登记 Harbor 仓库源"
              description="执行一次「立即发现并扫描」可自动识别目标上的 Harbor 服务，或直接点击「登记 Harbor 源」。"
              action={
                <Button size="sm" variant="primary" onClick={openNewRegistryModal}>
                  登记 Harbor 源
                </Button>
              }
            />
          ) : (
            <DataTable<ImageRegistryRecord, unknown>
              density="compact"
              headerClassName="bg-muted/40"
              data={registries}
              getRowId={(reg) => reg.id}
              columns={[
                {
                  id: "name",
                  accessorKey: "name",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="名称 / 仓库地址" />,
                  cell: ({ row }) => {
                    const reg = row.original
                    return (
                      <div className="flex flex-col gap-0.5">
                        <div className="flex items-center gap-1.5">
                          <span className="font-medium text-foreground">{reg.name}</span>
                          {reg.auto_discovered && <Badge variant="primary">自动发现</Badge>}
                        </div>
                        <span className="font-mono text-xs text-muted-foreground">{reg.registry}</span>
                      </div>
                    )
                  },
                },
                {
                  id: "endpoint",
                  header: "API 端点 / 版本",
                  cell: ({ row }) => {
                    const reg = row.original
                    return (
                      <div className="flex flex-col gap-0.5">
                        <span className="break-all font-mono text-xs">{reg.endpoint_url}</span>
                        <span className="text-xs text-muted-foreground">
                          {reg.provider.toUpperCase()} {reg.harbor_version || ""}
                        </span>
                      </div>
                    )
                  },
                },
                {
                  id: "target",
                  header: "归属 Agent / 凭据",
                  cell: ({ row }) => {
                    const reg = row.original
                    const online = onlineTargets.some((t) => t.cluster === reg.cluster && t.instance === reg.instance)
                    return (
                      <div className="flex flex-col items-start gap-1">
                        <Badge variant={online ? "success" : "warning"} className="font-mono">
                          {reg.cluster}/{reg.instance}
                        </Badge>
                        <span className="text-xs text-muted-foreground">
                          {reg.credential_name ? `凭据：${reg.credential_name}` : "自动复用目标受管凭据"}
                        </span>
                      </div>
                    )
                  },
                },
                {
                  id: "scale",
                  accessorKey: "repository_count",
                  header: ({ column }) => <DataTableColumnHeader column={column} title="规模" />,
                  meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                  cell: ({ row }) =>
                    `${row.original.project_count} 项目 / ${row.original.repository_count} 镜像 / ${row.original.tag_count} 版本`,
                },
                {
                  id: "status",
                  header: "状态 / 最近扫描",
                  cell: ({ row }) => {
                    const reg = row.original
                    return (
                      <div className="flex flex-col items-start gap-1">
                        <Badge variant={scanStatusVariant(reg.scan_status)}>
                          {scanStatusLabel(reg.scan_status)}
                        </Badge>
                        <span className="text-xs text-muted-foreground">{formatTime(reg.last_scanned_at)}</span>
                        {reg.last_scan_error && (
                          <DataTableEllipsis
                            maxWidth="md"
                            title={reg.last_scan_error}
                            className="text-xs text-destructive"
                          >
                            {reg.last_scan_error}
                          </DataTableEllipsis>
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
                    const reg = row.original
                    const online = onlineTargets.some((t) => t.cluster === reg.cluster && t.instance === reg.instance)
                    return (
                      <DataTableRowActions
                        primary={[
                          {
                            key: "scan",
                            label: "扫描",
                            variant: "primary",
                            disabled: !online || scanning || busy,
                            onClick: () =>
                              void triggerScan({
                                cluster: reg.cluster,
                                instance: reg.instance,
                                registry: reg.registry,
                                credential: reg.credential_name || undefined,
                              }),
                          },
                        ]}
                        items={[
                          {
                            key: "edit",
                            label: "编辑",
                            disabled: busy,
                            onClick: () => openEditRegistryModal(reg),
                          },
                          {
                            key: "delete",
                            label: "移除",
                            destructive: true,
                            separatorBefore: true,
                            disabled: busy,
                            onClick: () => void deleteRegistry(reg, false),
                          },
                        ]}
                      />
                    )
                  },
                },
              ]}
            />
          )}
        </div>
      )}

      {subTab === "schedules" && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-xs text-muted-foreground">
              自动扫描计划由 DoOps Gateway 既有定时调度引擎（monitor_schedules）统一驱动，每次执行后自动更新 Harbor 仓库源与镜像台账。
            </p>
            {isAdmin && (
              <Button size="sm" variant="primary" disabled={busy} onClick={() => openScheduleModal()}>
                <Clock aria-hidden="true" className="size-3.5" />
                新建自动扫描计划
              </Button>
            )}
          </div>
          {schedules.length === 0 ? (
            <EmptyState
              icon={<Clock className="size-6" aria-hidden="true" />}
              title="尚未配置定时自动扫描计划"
              description={
                isAdmin
                  ? "创建周期扫描计划（推荐每 6 小时），系统将自动发现新增 Harbor 项目、镜像版本与漏洞变化并更新台账。"
                  : "请联系平台管理员配置定时自动扫描计划；您仍可随时点击顶部「立即发现并扫描」手动同步。"
              }
              action={
                isAdmin ? (
                  <Button size="sm" variant="primary" onClick={() => openScheduleModal()}>
                    新建自动扫描计划
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <DataTable<ImageScanSchedule, unknown>
              density="compact"
              headerClassName="bg-muted/40"
              data={schedules}
              getRowId={(s) => s.id}
              columns={[
                {
                  id: "name",
                  accessorKey: "name",
                  header: "计划名称",
                  meta: { cellClassName: "font-medium text-foreground" },
                },
                {
                  id: "scope",
                  header: "扫描范围",
                  meta: { cellClassName: "font-mono text-xs" },
                  cell: ({ row }) => {
                    const s = row.original
                    return s.scope_mode === "targets" && s.targets?.length
                      ? s.targets.map((t) => `${t.cluster}/${t.instance}`).join(", ")
                      : "全部在线目标"
                  },
                },
                {
                  id: "interval",
                  header: "周期",
                  meta: { cellClassName: "text-xs whitespace-nowrap" },
                  cell: ({ row }) => formatScanInterval(row.original.interval_seconds),
                },
                {
                  id: "lastRun",
                  header: "最近执行",
                  cell: ({ row }) => {
                    const s = row.original
                    return (
                      <div className="flex flex-col gap-0.5 text-xs">
                        <span>{formatTime(s.last_run_at_ms)}</span>
                        {s.last_run_summary && (
                          <DataTableEllipsis
                            maxWidth="md"
                            title={s.last_run_summary}
                            className="text-muted-foreground"
                          >
                            {s.last_run_summary}
                          </DataTableEllipsis>
                        )}
                      </div>
                    )
                  },
                },
                {
                  id: "enabled",
                  header: "启用",
                  cell: ({ row }) => {
                    const s = row.original
                    return (
                      <Switch
                        aria-label={`切换 ${s.name} 启用状态`}
                        checked={s.enabled}
                        disabled={!isAdmin || busy}
                        onCheckedChange={(checked) => void toggleSchedule(s, checked)}
                      />
                    )
                  },
                },
                ...(isAdmin
                  ? [
                      {
                        id: "actions",
                        header: "操作",
                        enableSorting: false,
                        meta: { align: "right" as const, sticky: "right" as const },
                        cell: ({ row }: { row: { original: ImageScanSchedule } }) => {
                          const s = row.original
                          return (
                            <DataTableRowActions
                              primary={[
                                {
                                  key: "edit",
                                  label: "编辑",
                                  disabled: busy,
                                  onClick: () => openScheduleModal(s),
                                },
                              ]}
                              items={[
                                {
                                  key: "delete",
                                  label: "删除",
                                  destructive: true,
                                  disabled: busy,
                                  icon: <Trash2 aria-hidden="true" className="size-3.5" />,
                                  onClick: () => void deleteSchedule(s.id),
                                },
                              ]}
                            />
                          )
                        },
                      },
                    ]
                  : []),
              ]}
            />
          )}
        </div>
      )}

      {subTab === "manual" && (
        <ResourceCatalogPanel
          session={session}
          embedded
          kind="image"
          targets={targets}
          selectedTarget={onlineSelected}
          onOperate={onOperate}
        />
      )}

      {/* Version & Workloads Detail Drawer */}
      <Sheet open={Boolean(detailRepoId)} onOpenChange={(open) => { if (!open) setDetailRepoId(null) }}>
        <SheetContent side="right" className="w-full sm:max-w-2xl">
          <SheetHeader>
            <SheetTitle className="font-mono text-base">
              {detailRepo ? `${detailRepo.project} / ${detailRepo.image_name}` : "镜像版本详情"}
            </SheetTitle>
            <SheetDescription>
              {detailRepo
                ? `${detailRepo.registry} · 归属 Agent ${detailRepo.cluster}/${detailRepo.instance}`
                : "正在加载版本清单与运行工作负载…"}
            </SheetDescription>
          </SheetHeader>
          <SheetBody className="space-y-5">
            {detailLoading ? (
              <div role="status" className="space-y-2">
                <span className="sr-only">正在读取版本详情…</span>
                <Skeleton className="h-16 w-full" />
                <Skeleton className="h-44 w-full" />
              </div>
            ) : detailError ? (
              <StatusBanner tone="error">{detailError}</StatusBanner>
            ) : detailRepo ? (
              <>
                <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
                  <div className="rounded-lg bg-muted/30 p-3">
                    <div className="text-xs text-muted-foreground">已收录版本</div>
                    <div className="mt-0.5 font-mono text-base font-semibold">{detailRepo.tag_count}</div>
                  </div>
                  <div className="rounded-lg bg-muted/30 p-3">
                    <div className="text-xs text-muted-foreground">占用体积</div>
                    <div className="mt-0.5 font-mono text-base font-semibold">
                      {formatImageBytes(detailRepo.total_size_bytes)}
                    </div>
                  </div>
                  <div className="rounded-lg bg-muted/30 p-3">
                    <div className="text-xs text-muted-foreground">拉取次数</div>
                    <div className="mt-0.5 font-mono text-base font-semibold">{detailRepo.pull_count}</div>
                  </div>
                  <div className="rounded-lg bg-muted/30 p-3">
                    <div className="text-xs text-muted-foreground">运行工作负载</div>
                    <div className="mt-0.5 font-mono text-base font-semibold">{detailRepo.running_count}</div>
                  </div>
                </div>

                <section className="space-y-2">
                  <div className="flex items-center justify-between">
                    <h3 className="text-sm font-semibold text-foreground">
                      全部版本（Tag）列表（{detailRepo.tags?.length ?? 0}）
                    </h3>
                    <span className="text-xs text-muted-foreground">
                      最近扫描：{formatTime(detailRepo.last_seen_at)}
                    </span>
                  </div>
                  {!detailRepo.tags?.length ? (
                    <EmptyState title="当前镜像暂无已采集的 Tag 版本" />
                  ) : (
                    <DataTable
                      bordered={false}
                      density="compact"
                      headerClassName="bg-muted/40"
                      data={detailRepo.tags}
                      getRowId={(tg) => `${tg.name}-${tg.digest || ""}`}
                      columns={[
                        {
                          id: "tag",
                          accessorKey: "name",
                          header: "版本号 (Tag)",
                          cell: ({ row }) => {
                            const tg = row.original
                            const isRunningTag = runningTagsInDetail.has(tg.name)
                            return (
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="break-all font-mono text-xs font-semibold text-foreground">
                                  {tg.name}
                                </span>
                                {isRunningTag && <Badge variant="success">运行中</Badge>}
                              </div>
                            )
                          },
                        },
                        {
                          id: "digest",
                          header: "Digest / 平台",
                          cell: ({ row }) => {
                            const tg = row.original
                            return (
                              <div className="flex flex-col gap-0.5">
                                <span className="font-mono text-xs text-muted-foreground" title={tg.digest}>
                                  {shortDigest(tg.digest)}
                                </span>
                                {(tg.os || tg.arch) && (
                                  <span className="font-mono text-xs text-muted-foreground">
                                    {[tg.os, tg.arch].filter(Boolean).join("/")}
                                  </span>
                                )}
                              </div>
                            )
                          },
                        },
                        {
                          id: "size",
                          header: "体积 / 推送时间",
                          cell: ({ row }) => {
                            const tg = row.original
                            return (
                              <div className="flex flex-col gap-0.5 text-xs">
                                <span className="font-mono">{formatImageBytes(tg.size_bytes)}</span>
                                <span className="text-muted-foreground">{formatTime(tg.pushed_at)}</span>
                              </div>
                            )
                          },
                        },
                        {
                          id: "vuln",
                          header: "漏洞",
                          cell: ({ row }) => {
                            const tg = row.original
                            if (
                              tg.scan_status === "scanned" ||
                              (tg.vuln_critical ?? 0) + (tg.vuln_high ?? 0) > 0
                            ) {
                              return (
                                <div className="flex flex-wrap gap-1">
                                  {(tg.vuln_critical ?? 0) > 0 && (
                                    <Badge variant="danger">C:{tg.vuln_critical}</Badge>
                                  )}
                                  {(tg.vuln_high ?? 0) > 0 && <Badge variant="warning">H:{tg.vuln_high}</Badge>}
                                  {(tg.vuln_critical ?? 0) === 0 && (tg.vuln_high ?? 0) === 0 && (
                                    <Badge variant="success">安全</Badge>
                                  )}
                                </div>
                              )
                            }
                            return <span className="text-xs text-muted-foreground">未扫描</span>
                          },
                        },
                        {
                          id: "actions",
                          header: "操作",
                          enableSorting: false,
                          meta: { align: "right", sticky: "right" },
                          cell: ({ row }) => {
                            const tg = row.original
                            const fullRef = formatImageRef(detailRepo.registry, detailRepo.repository, tg.name)
                            const targetOnline = onlineTargets.some(
                              (t) => t.cluster === detailRepo.cluster && t.instance === detailRepo.instance,
                            )
                            return (
                              <DataTableRowActions
                                primary={[
                                  {
                                    key: "copy",
                                    label: copiedKey === fullRef ? "已复制" : "复制",
                                    variant: "ghost",
                                    title: "复制完整镜像地址",
                                    icon: <Copy aria-hidden="true" className="size-3.5" />,
                                    onClick: () => void copyText(fullRef, fullRef),
                                  },
                                  {
                                    key: "sync",
                                    label: "同步",
                                    disabled: !targetOnline,
                                    onClick: () => {
                                      setDetailRepoId(null)
                                      openImageToolForRepo(detailRepo, tg.name)
                                    },
                                  },
                                ]}
                              />
                            )
                          },
                        },
                      ]}
                    />
                  )}
                </section>

                <section className="space-y-2">
                  <h3 className="text-sm font-semibold text-foreground">
                    集群关联运行工作负载（{detailRepo.workloads?.length ?? 0}）
                  </h3>
                  {!detailRepo.workloads?.length ? (
                    <p className="text-xs text-muted-foreground">
                      最近一次扫描未发现集群 Pod 或容器运行时正在使用该镜像。
                    </p>
                  ) : (
                    <DataTable
                      bordered={false}
                      density="compact"
                      headerClassName="bg-muted/40"
                      data={detailRepo.workloads}
                      getRowId={(wk, idx) => `${wk.namespace}-${wk.kind}-${wk.name}-${wk.tag}-${idx}`}
                      columns={[
                        {
                          id: "namespace",
                          accessorKey: "namespace",
                          header: "命名空间",
                          meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                        },
                        {
                          id: "workload",
                          header: "类型 / 工作负载",
                          meta: { cellClassName: "font-mono text-xs" },
                          cell: ({ row }) => `${row.original.kind}/${row.original.name}`,
                        },
                        {
                          id: "tag",
                          header: "当前运行版本",
                          cell: ({ row }) => {
                            const wk = row.original
                            const drifted =
                              Boolean(detailRepo.latest_tag) &&
                              Boolean(wk.tag) &&
                              wk.tag !== detailRepo.latest_tag
                            return (
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-mono text-xs font-medium">{wk.tag}</span>
                                {drifted && <Badge variant="warning">落后于最新</Badge>}
                              </div>
                            )
                          },
                        },
                      ]}
                    />
                  )}
                </section>
              </>
            ) : null}
          </SheetBody>
        </SheetContent>
      </Sheet>

      {/* Register / Edit Harbor Source Dialog */}
      <Dialog open={regModalOpen} onOpenChange={(open) => { if (!open) { setRegModalOpen(false); setRegDraft(null) } }}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>{regDraft?.id ? "编辑 Harbor / 仓库源" : "登记 Harbor / 仓库源"}</DialogTitle>
            <DialogDescription>
              配置要纳入自动扫描的 Harbor 实例地址与 DoOps 托管凭据引用（绝不输入明文密码）。
            </DialogDescription>
          </DialogHeader>
          {regDraft && (
            <DialogBody className="space-y-3">
              {regFormError && <StatusBanner tone="error">{regFormError}</StatusBanner>}
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  归属 Agent 目标
                  <Select
                    disabled={busy || Boolean(regDraft.id)}
                    value={regDraft.cluster ? `${regDraft.cluster}/${regDraft.instance}` : ""}
                    onChange={(e) => {
                      const [cluster, instance] = e.target.value ? e.target.value.split("/", 2) : ["", ""]
                      setRegDraft((d) => (d ? { ...d, cluster, instance, credential_name: "" } : d))
                    }}
                  >
                    <option value="">请选择 Agent 目标</option>
                    {targets.map((t) => (
                      <option key={t.key} value={t.key}>
                        {t.cluster}/{t.instance}
                        {t.status === "offline" ? " · 离线" : ""}
                      </option>
                    ))}
                  </Select>
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  仓库类型
                  <Select
                    disabled={busy}
                    value={regDraft.provider}
                    onChange={(e) =>
                      setRegDraft((d) => (d ? { ...d, provider: e.target.value as "harbor" | "oci" } : d))
                    }
                  >
                    <option value="harbor">Harbor (v2.0 API)</option>
                    <option value="oci">OCI Registry</option>
                  </Select>
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  显示名称
                  <Input
                    disabled={busy}
                    placeholder="例如：生产集群 Harbor"
                    value={regDraft.name}
                    onChange={(e) => setRegDraft((d) => (d ? { ...d, name: e.target.value } : d))}
                  />
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  镜像仓库地址（主机或 主机:端口）
                  <Input
                    disabled={busy}
                    className="font-mono"
                    placeholder="registry.example.com 或 198.51.100.10"
                    value={regDraft.registry}
                    onChange={(e) => setRegDraft((d) => (d ? { ...d, registry: e.target.value } : d))}
                  />
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground sm:col-span-2">
                  API 端点 URL（集群内可填 Service 地址）
                  <Input
                    disabled={busy}
                    className="font-mono"
                    placeholder="http://harbor-core.harbor-system.svc 或 http://198.51.100.10"
                    value={regDraft.endpoint_url}
                    onChange={(e) => setRegDraft((d) => (d ? { ...d, endpoint_url: e.target.value } : d))}
                  />
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground sm:col-span-2">
                  DoOps 托管凭据引用（可选，私有项目认证）
                  <Select
                    disabled={busy || credLoading}
                    value={regDraft.credential_name}
                    onChange={(e) => setRegDraft((d) => (d ? { ...d, credential_name: e.target.value } : d))}
                  >
                    <option value="">自动复用目标已绑定的 registry 凭据（推荐）</option>
                    {targetCredentials.map((c) => (
                      <option key={c.id} value={c.name}>
                        {c.name} ({c.type} · {c.scope})
                      </option>
                    ))}
                  </Select>
                </label>
              </div>
              <label className="flex items-center gap-2 text-xs text-muted-foreground">
                <Checkbox
                  checked={regDraft.tls_insecure}
                  onChange={(e) => setRegDraft((d) => (d ? { ...d, tls_insecure: e.target.checked } : d))}
                />
                允许内网自签名 HTTPS 证书
              </label>
            </DialogBody>
          )}
          <DialogFooter>
            <Button size="sm" disabled={busy} onClick={() => { setRegModalOpen(false); setRegDraft(null) }}>
              取消
            </Button>
            <Button size="sm" variant="primary" disabled={busy} onClick={() => void saveRegistry()}>
              {busy ? "正在保存…" : "保存仓库源"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Auto-Scan Schedule Dialog */}
      <Dialog open={schedModalOpen} onOpenChange={(open) => { if (!open) { setSchedModalOpen(false); setSchedDraft(null) } }}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>{schedDraft?.id ? "编辑自动扫描计划" : "新建自动扫描计划"}</DialogTitle>
            <DialogDescription>
              由 Gateway 定时调度器周期运行 image-registry-discovery 并自动同步镜像台账。
            </DialogDescription>
          </DialogHeader>
          {schedDraft && (
            <DialogBody className="space-y-3">
              <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                计划名称
                <Input
                  disabled={busy}
                  value={schedDraft.name}
                  onChange={(e) => setSchedDraft((s) => (s ? { ...s, name: e.target.value } : s))}
                />
              </label>
              <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                扫描范围
                <Select
                  disabled={busy}
                  value={schedDraft.scopeMode}
                  onChange={(e) =>
                    setSchedDraft((s) => (s ? { ...s, scopeMode: e.target.value as "all_online" | "targets" } : s))
                  }
                >
                  <option value="all_online">全部在线 Agent 目标</option>
                  <option value="targets">指定单个 Agent 目标</option>
                </Select>
              </label>
              {schedDraft.scopeMode === "targets" && (
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  目标 Agent
                  <Select
                    disabled={busy}
                    value={schedDraft.targetKey}
                    onChange={(e) => setSchedDraft((s) => (s ? { ...s, targetKey: e.target.value } : s))}
                  >
                    {targets.map((t) => (
                      <option key={t.key} value={t.key}>
                        {t.cluster}/{t.instance}
                      </option>
                    ))}
                  </Select>
                </label>
              )}
              <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                扫描周期
                <Select
                  disabled={busy}
                  value={String(schedDraft.intervalSeconds)}
                  onChange={(e) =>
                    setSchedDraft((s) => (s ? { ...s, intervalSeconds: Number(e.target.value) } : s))
                  }
                >
                  {SCAN_INTERVAL_OPTIONS.map((opt) => (
                    <option key={opt.value} value={String(opt.value)}>
                      {opt.label}
                    </option>
                  ))}
                </Select>
              </label>
              <label className="flex items-center gap-2 text-xs text-muted-foreground">
                <Checkbox
                  checked={schedDraft.enabled}
                  onChange={(e) => setSchedDraft((s) => (s ? { ...s, enabled: e.target.checked } : s))}
                />
                保存后立即启用定时扫描
              </label>
            </DialogBody>
          )}
          <DialogFooter>
            <Button size="sm" disabled={busy} onClick={() => { setSchedModalOpen(false); setSchedDraft(null) }}>
              取消
            </Button>
            <Button size="sm" variant="primary" disabled={busy} onClick={() => void saveSchedule()}>
              {busy ? "正在保存…" : "保存计划"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </ConsolePage>
  )
}
