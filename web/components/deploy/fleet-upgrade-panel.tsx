"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  CheckCircle2,
  GitBranch,
  Layers,
  PauseCircle,
  Play,
  Plus,
  RefreshCw,
  Rocket,
  RotateCcw,
  Search,
  Server,
  Settings2,
  ShieldCheck,
  Square,
  Trash2,
} from "lucide-react"
import type { Session, Target } from "@/lib/core/client"
import { formatDateTime } from "@/lib/core/format"
import { randomSession, targetModeLabel } from "@/lib/core/gateway"
import {
  cancelFleetRollout,
  createFleetRollout,
  deleteFleetClusterPolicy,
  deleteFleetRelease,
  discoverFleetTarget,
  fetchFleetUpgradeOverview,
  formatShortCommit,
  isRolloutActive,
  resumeFleetRollout,
  rollbackFleetRollout,
  ROLLOUT_STATUS_LABELS,
  selectDriftedOnlineTargetKeys,
  TARGET_PHASE_LABELS,
  upsertFleetClusterPolicy,
  upsertFleetRelease,
  VERSION_STATE_LABELS,
  type FleetClusterPolicy,
  type FleetReleaseRecord,
  type FleetRollout,
  type FleetTargetOverride,
  type FleetUpgradeOverview,
  type FleetVersionMatrixItem,
} from "@/lib/deploy/fleet-upgrade"
import { AgentUpgradePanel } from "../agent/agent-upgrade-panel"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Checkbox,
  DataTable,
  DataTableColumnHeader,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  Label,
  PageTabs,
  Select,
  StatCard,
  StatusBanner,
  Switch,
  Textarea,
  type ColumnDef,
} from "../ui"

type SubTab = "matrix" | "rollouts" | "catalog" | "policies" | "manual"

function versionStateVariant(state: string): "success" | "warning" | "default" {
  switch (state) {
    case "aligned":
      return "success"
    case "drifted":
    case "unknown":
      return "warning"
    default:
      return "default"
  }
}

function rolloutStatusVariant(status: string): "success" | "primary" | "warning" | "danger" | "default" {
  switch (status) {
    case "succeeded":
      return "success"
    case "running":
    case "pending":
      return "primary"
    case "paused":
      return "warning"
    case "failed":
      return "danger"
    default:
      return "default"
  }
}

function targetPhaseVariant(phase: string): "success" | "primary" | "warning" | "danger" | "default" {
  switch (phase) {
    case "succeeded":
      return "success"
    case "rolled_back":
      return "warning"
    case "failed":
      return "danger"
    case "pending":
    case "cancelled":
    case "skipped":
      return "default"
    default:
      return "primary"
  }
}

export function FleetUpgradeCenter({
  session,
  initialTargetKey = "",
}: {
  session: Session
  initialTargetKey?: string
}) {
  const [subTab, setSubTab] = useState<SubTab>("matrix")
  const [overview, setOverview] = useState<FleetUpgradeOverview | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")

  // Matrix selection & launch controls
  const [selectedKeys, setSelectedKeys] = useState<string[]>(() => (initialTargetKey ? [initialTargetKey] : []))
  const [clusterFilter, setClusterFilter] = useState("")
  const [selectedReleaseId, setSelectedReleaseId] = useState("")
  const [strategy, setStrategy] = useState<"auto" | "self" | "delegate">("auto")
  const [canaryFirst, setCanaryFirst] = useState(true)
  const [batchSize, setBatchSize] = useState(2)
  const [pauseOnFailure, setPauseOnFailure] = useState(true)
  const [waitForDrain, setWaitForDrain] = useState(true)
  const [submitting, setSubmitting] = useState(false)

  // Rollout detail selection
  const [activeRolloutId, setActiveRolloutId] = useState("")

  // Release catalog dialog
  const [releaseDialogOpen, setReleaseDialogOpen] = useState(false)
  const [relVersion, setRelVersion] = useState("")
  const [relCommit, setRelCommit] = useState("")
  const [relImage, setRelImage] = useState("")
  const [relChannel, setRelChannel] = useState<"stable" | "canary">("stable")
  const [relCiUrl, setRelCiUrl] = useState("")
  const [relNotes, setRelNotes] = useState("")
  const [savingRelease, setSavingRelease] = useState(false)

  // Policy dialog
  const [policyDialogOpen, setPolicyDialogOpen] = useState(false)
  const [polCluster, setPolCluster] = useState("")
  const [polDelegate, setPolDelegate] = useState("")
  const [polMirrorRepo, setPolMirrorRepo] = useState("")
  const [polSyncMirror, setPolSyncMirror] = useState(false)
  const [polOverrides, setPolOverrides] = useState<
    { instance: string; namespace: string; workload: string; mirrorRepo: string; strategy: "" | "auto" | "self" | "delegate" }[]
  >([])
  const [savingPolicy, setSavingPolicy] = useState(false)

  // Manual single-agent escape hatch
  const [manualKey, setManualKey] = useState(initialTargetKey)
  const sessionIdRef = useRef(randomSession("fleet-upgrade"))

  const load = useCallback(
    async (silent = false) => {
      if (!silent) setLoading(true)
      try {
        const data = await fetchFleetUpgradeOverview(session)
        setOverview(data)
        setError("")
        setSelectedReleaseId((prev) => {
          if (prev && data.releases.some((r) => r.id === prev || r.version === prev)) return prev
          return data.latest_release?.id ?? data.releases[0]?.id ?? ""
        })
        setActiveRolloutId((prev) => {
          if (prev && data.rollouts.some((r) => r.id === prev)) return prev
          return data.rollouts[0]?.id ?? ""
        })
        setManualKey((prev) => {
          if (prev && data.agents.some((a) => a.key === prev && a.status === "online")) return prev
          if (initialTargetKey && data.agents.some((a) => a.key === initialTargetKey && a.status === "online")) {
            return initialTargetKey
          }
          return data.agents.find((a) => a.status === "online")?.key ?? ""
        })
      } catch (err) {
        if (!silent) {
          setError(err instanceof Error ? err.message : "加载版本升级总览失败")
        }
      } finally {
        if (!silent) setLoading(false)
      }
    },
    [session, initialTargetKey],
  )

  useEffect(() => {
    void load(false)
  }, [load])

  const hasActiveRollout = useMemo(
    () => Boolean(overview?.rollouts.some((r) => isRolloutActive(r.status))),
    [overview],
  )

  useEffect(() => {
    if (!hasActiveRollout) return
    const timer = window.setInterval(() => {
      void load(true)
    }, 4000)
    return () => window.clearInterval(timer)
  }, [hasActiveRollout, load])

  const agents = overview?.agents ?? []
  const releases = overview?.releases ?? []
  const policies = overview?.policies ?? []
  const rollouts = overview?.rollouts ?? []

  const clusters = useMemo(() => {
    const set = new Set<string>()
    for (const a of agents) set.add(a.cluster)
    for (const p of policies) set.add(p.cluster)
    return [...set].sort()
  }, [agents, policies])

  const filteredAgents = useMemo(
    () => (clusterFilter ? agents.filter((a) => a.cluster === clusterFilter) : agents),
    [agents, clusterFilter],
  )

  const selectedSet = useMemo(() => new Set(selectedKeys), [selectedKeys])

  const toggleSelected = useCallback((key: string, checked: boolean) => {
    setSelectedKeys((prev) => {
      const next = new Set(prev)
      if (checked) next.add(key)
      else next.delete(key)
      return [...next]
    })
  }, [])

  const selectedAgentObjects = useMemo(
    () => agents.filter((a) => selectedSet.has(a.key)),
    [agents, selectedSet],
  )

  const launchRollout = async (mode: "preflight" | "apply", overrideTargets?: { cluster: string; instance: string }[]) => {
    const targets = overrideTargets ?? selectedAgentObjects.map((a) => ({ cluster: a.cluster, instance: a.instance }))
    if (targets.length === 0) {
      setError("请先勾选至少一个目标 Agent 节点")
      return
    }
    if (!selectedReleaseId) {
      setError("请先在「版本目录」中登记并选择一个目标发布版本")
      return
    }
    setSubmitting(true)
    setError("")
    setNotice("")
    try {
      const created = await createFleetRollout(session, {
        release_id: selectedReleaseId,
        targets,
        mode,
        strategy,
        canary_first: canaryFirst,
        batch_size: batchSize,
        pause_on_failure: pauseOnFailure,
        wait_for_drain: waitForDrain,
      })
      setActiveRolloutId(created.id)
      setSubTab("rollouts")
      setNotice(
        mode === "preflight"
          ? `已启动服务端自动化预检 ${created.id}（共 ${created.targets.length} 台节点，刷新页面不会中断）`
          : `已启动服务端自动化升级 ${created.id}（共 ${created.targets.length} 台节点，分 ${created.total_waves} 批推进）`,
      )
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "启动升级任务失败")
    } finally {
      setSubmitting(false)
    }
  }

  const handleDiscover = async (agent: FleetVersionMatrixItem) => {
    setError("")
    setNotice("")
    try {
      const res = await discoverFleetTarget(session, {
        cluster: agent.cluster,
        instance: agent.instance,
        delegate_instance: agent.delegate_instance || undefined,
        namespace: agent.pod_namespace || undefined,
      })
      if (res.found) {
        setNotice(
          `探测成功：${agent.key} → 命名空间 ${res.namespace} / Deployment ${res.workload}（镜像：${res.current_image || "—"}）`,
        )
      } else {
        setNotice(`未在集群中探测到 ${agent.key} 对应的 Deployment：${res.message || "请确认是否为单机 Docker 或配置代理节点"}`)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "探测工作负载失败")
    }
  }

  const openNewReleaseDialog = (prefill?: FleetReleaseRecord) => {
    setRelVersion(prefill?.version ?? (overview?.gateway_version && overview.gateway_version !== "dev" ? overview.gateway_version : ""))
    setRelCommit(prefill?.commit ?? overview?.gateway_commit ?? "")
    setRelImage(prefill?.agent_image ?? "")
    setRelChannel(prefill?.channel === "canary" ? "canary" : "stable")
    setRelCiUrl(prefill?.ci_url ?? "")
    setRelNotes(prefill?.notes ?? "")
    setReleaseDialogOpen(true)
  }

  const handleSaveRelease = async () => {
    setSavingRelease(true)
    setError("")
    try {
      const saved = await upsertFleetRelease(session, {
        version: relVersion.trim(),
        commit: relCommit.trim(),
        agent_image: relImage.trim(),
        channel: relChannel,
        ci_url: relCiUrl.trim() || undefined,
        notes: relNotes.trim() || undefined,
      })
      setReleaseDialogOpen(false)
      setSelectedReleaseId(saved.id)
      setNotice(`已登记发布版本 ${saved.version}（${formatShortCommit(saved.commit)}）`)
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "保存发布版本失败")
    } finally {
      setSavingRelease(false)
    }
  }

  const handleDeleteRelease = async (rec: FleetReleaseRecord) => {
    setError("")
    try {
      await deleteFleetRelease(session, rec.id)
      setNotice(`已删除版本目录项 ${rec.version}`)
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "删除发布版本失败")
    }
  }

  const openPolicyDialog = (existing?: FleetClusterPolicy) => {
    setPolCluster(existing?.cluster ?? clusters[0] ?? "")
    setPolDelegate(existing?.delegate_instance ?? "")
    setPolMirrorRepo(existing?.image_mirror_repository ?? "")
    setPolSyncMirror(Boolean(existing?.sync_mirror))
    const rows = Object.entries(existing?.target_overrides ?? {}).map(([instance, ov]) => ({
      instance,
      namespace: ov.namespace ?? "",
      workload: ov.workload ?? "",
      mirrorRepo: ov.image_mirror_repository ?? "",
      strategy: (ov.strategy ?? "") as "" | "auto" | "self" | "delegate",
    }))
    setPolOverrides(rows)
    setPolicyDialogOpen(true)
  }

  const handleSavePolicy = async () => {
    setSavingPolicy(true)
    setError("")
    try {
      const target_overrides: Record<string, FleetTargetOverride> = {}
      for (const row of polOverrides) {
        const inst = row.instance.trim()
        if (!inst) continue
        target_overrides[inst] = {
          namespace: row.namespace.trim() || undefined,
          workload: row.workload.trim() || undefined,
          image_mirror_repository: row.mirrorRepo.trim() || undefined,
          strategy: row.strategy || undefined,
        }
      }
      const saved = await upsertFleetClusterPolicy(session, {
        cluster: polCluster.trim(),
        delegate_instance: polDelegate.trim() || undefined,
        image_mirror_repository: polMirrorRepo.trim() || undefined,
        sync_mirror: polSyncMirror,
        target_overrides,
      })
      setPolicyDialogOpen(false)
      setNotice(`已保存集群 ${saved.cluster} 升级策略`)
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "保存集群升级策略失败")
    } finally {
      setSavingPolicy(false)
    }
  }

  const handleDeletePolicy = async (cluster: string) => {
    setError("")
    try {
      await deleteFleetClusterPolicy(session, cluster)
      setNotice(`已删除集群 ${cluster} 升级策略`)
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "删除集群策略失败")
    }
  }

  const handleRolloutAction = async (id: string, action: "resume" | "cancel" | "rollback", targets?: { cluster: string; instance: string }[]) => {
    setError("")
    setNotice("")
    try {
      let result: FleetRollout
      if (action === "resume") {
        result = await resumeFleetRollout(session, id)
        setNotice(`已恢复升级任务 ${result.id}，继续推进剩余批次`)
      } else if (action === "cancel") {
        result = await cancelFleetRollout(session, id)
        setNotice(`已取消升级任务 ${result.id}`)
      } else {
        result = await rollbackFleetRollout(session, id, targets)
        setActiveRolloutId(result.id)
        setNotice(`已创建服务端自动化回滚任务 ${result.id}`)
      }
      await load(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : "操作升级任务失败")
    }
  }

  const matrixColumns = useMemo<ColumnDef<FleetVersionMatrixItem, unknown>[]>(
    () => [
      {
        id: "select",
        header: () => {
          const allSelected =
            filteredAgents.length > 0 && filteredAgents.every((a) => selectedSet.has(a.key))
          return (
            <Checkbox
              aria-label="全选当前筛选节点"
              checked={allSelected}
              onChange={(e) => {
                if (e.target.checked) {
                  setSelectedKeys(filteredAgents.map((a) => a.key))
                } else {
                  setSelectedKeys([])
                }
              }}
            />
          )
        },
        enableSorting: false,
        cell: ({ row }) => {
          const a = row.original
          return (
            <Checkbox
              aria-label={`选择 ${a.key}`}
              checked={selectedSet.has(a.key)}
              onChange={(e) => toggleSelected(a.key, e.target.checked)}
            />
          )
        },
      },
      {
        id: "key",
        accessorKey: "key",
        header: ({ column }) => <DataTableColumnHeader column={column} title="目标 Agent" />,
        cell: ({ row }) => {
          const a = row.original
          return (
            <div className="space-y-0.5">
              <div className="font-mono text-xs font-medium text-foreground">{a.key}</div>
              <div className="flex flex-wrap items-center gap-1">
                {a.mode ? <Badge variant="outline">{targetModeLabel(a.mode)}</Badge> : null}
                {a.pod_namespace ? <Badge variant="default" className="font-mono">ns:{a.pod_namespace}</Badge> : null}
                {a.delegate_upgrade ? <Badge variant="primary">支持代理控制</Badge> : null}
              </div>
            </div>
          )
        },
      },
      {
        id: "status",
        accessorKey: "status",
        header: "连接 / 负载",
        enableSorting: false,
        cell: ({ row }) => {
          const a = row.original
          return (
            <div className="space-y-0.5 text-xs">
              <Badge variant={a.status === "online" ? (a.busy ? "warning" : "success") : "default"}>
                {a.status === "online" ? (a.busy ? "忙碌" : "在线") : "离线"}
              </Badge>
              {a.status === "online" ? (
                <div className="font-mono text-2xs text-muted-foreground">
                  运行 {a.active_ops} · 排队 {a.queued_ops}
                </div>
              ) : null}
            </div>
          )
        },
      },
      {
        id: "version",
        header: "当前版本",
        enableSorting: false,
        cell: ({ row }) => {
          const a = row.original
          const ver = a.release_version && a.release_version !== "dev" ? a.release_version : ""
          return (
            <div className="space-y-1">
              <div className="flex flex-wrap items-center gap-1.5">
                {ver ? <Badge variant="outline" className="font-mono">{ver}</Badge> : null}
                <span className="font-mono text-xs text-muted-foreground" title={a.release_commit || undefined}>
                  {formatShortCommit(a.release_commit)}
                </span>
                <Badge variant={versionStateVariant(a.version_state)}>
                  {VERSION_STATE_LABELS[a.version_state] ?? a.version_state}
                </Badge>
              </div>
            </div>
          )
        },
      },
      {
        id: "strategy",
        header: "升级策略 / 镜像源",
        enableSorting: false,
        cell: ({ row }) => {
          const a = row.original
          return (
            <div className="space-y-0.5 text-xs">
              <div className="flex flex-wrap items-center gap-1">
                <Badge variant={a.effective_strategy === "delegate" ? "primary" : "outline"}>
                  {a.effective_strategy === "delegate"
                    ? `同集群代理 (${a.delegate_instance})`
                    : "节点自升级"}
                </Badge>
                {a.sync_mirror ? <Badge variant="default">自动同步 Harbor</Badge> : null}
              </div>
              {a.effective_mirror_repo ? (
                <div className="max-w-xs truncate font-mono text-2xs text-muted-foreground" title={a.effective_mirror_repo}>
                  {a.effective_mirror_repo}
                </div>
              ) : (
                <div className="text-2xs text-muted-foreground">默认源仓库</div>
              )}
            </div>
          )
        },
      },
      {
        id: "actions",
        header: "操作",
        enableSorting: false,
        cell: ({ row }) => {
          const a = row.original
          const canUpgrade =
            (a.status === "online" || a.effective_strategy === "delegate") && Boolean(selectedReleaseId)
          return (
            <div className="flex flex-wrap items-center gap-1.5">
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={submitting || !canUpgrade}
                onClick={() => void launchRollout("apply", [{ cluster: a.cluster, instance: a.instance }])}
              >
                <Rocket className="h-3.5 w-3.5" />
                升级
              </Button>
              {a.effective_strategy === "delegate" || a.delegate_upgrade ? (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() => void handleDiscover(a)}
                >
                  <Search className="h-3.5 w-3.5" />
                  探测
                </Button>
              ) : null}
            </div>
          )
        },
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [filteredAgents, selectedSet, selectedReleaseId, submitting],
  )

  const activeRollout = useMemo(
    () => rollouts.find((r) => r.id === activeRolloutId) ?? rollouts[0] ?? null,
    [rollouts, activeRolloutId],
  )

  const manualAgent = agents.find((a) => a.key === manualKey && a.status === "online") ?? null
  const manualTarget: Target | null = manualAgent
    ? {
        key: manualAgent.key,
        cluster: manualAgent.cluster,
        instance: manualAgent.instance,
        status: "online",
        mode:
          manualAgent.mode === "kubernetes" || manualAgent.mode === "docker" || manualAgent.mode === "linux"
            ? manualAgent.mode
            : undefined,
        sessions: [],
      }
    : null

  const summary = overview?.summary

  return (
    <div className="space-y-4 p-4 sm:p-6">
      {/* Header */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-lg font-semibold tracking-tight text-foreground">自动化版本与升级中心</h2>
            <Badge variant="primary">服务端编排</Badge>
          </div>
          <p className="text-xs text-muted-foreground">
            统一观测 Gateway 与全量 Agent 版本漂移，支持版本目录选择、金丝雀灰度、内网 Harbor 镜像映射与同集群代理升级（刷新页面不中断）。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" size="sm" variant="outline" onClick={() => openNewReleaseDialog()}>
            <Plus className="h-3.5 w-3.5" />
            登记发布版本
          </Button>
          <Button type="button" size="sm" variant="outline" onClick={() => openPolicyDialog()}>
            <Settings2 className="h-3.5 w-3.5" />
            配置集群策略
          </Button>
          <Button type="button" size="sm" variant="outline" onClick={() => void load(false)} disabled={loading}>
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
            刷新
          </Button>
        </div>
      </div>

      {/* Top KPI strip */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <StatCard
          label="Gateway 控制面版本"
          value={overview?.gateway_version || "dev"}
          detail={overview?.gateway_commit ? `commit ${formatShortCommit(overview.gateway_commit)}` : "本地开发构建"}
          icon={<Server className="h-4 w-4" />}
          tone="primary"
        />
        <StatCard
          label="版本目录最新推荐"
          value={overview?.latest_release?.version || "未登记"}
          detail={
            overview?.latest_release
              ? `${overview.latest_release.channel} · ${formatShortCommit(overview.latest_release.commit)}`
              : "点击「登记发布版本」录入一次即可全网复用"
          }
          icon={<GitBranch className="h-4 w-4" />}
          tone={overview?.latest_release ? "default" : "warning"}
        />
        <StatCard
          label="Agent 版本对齐度"
          value={summary ? `${summary.aligned} / ${summary.online}` : "—"}
          detail={
            summary
              ? `漂移/待升级 ${summary.drifted + summary.unknown} 台 · 离线 ${summary.offline} 台`
              : "加载中"
          }
          icon={<CheckCircle2 className="h-4 w-4" />}
          tone={summary && summary.drifted + summary.unknown > 0 ? "warning" : "success"}
        />
        <StatCard
          label="服务端升级任务"
          value={summary ? String(summary.active_rollouts) : "0"}
          detail={rollouts[0] ? `最近：${rollouts[0].target_version || rollouts[0].mode}（${ROLLOUT_STATUS_LABELS[rollouts[0].status] ?? rollouts[0].status}）` : "暂无升级任务"}
          icon={<Layers className="h-4 w-4" />}
          tone={hasActiveRollout ? "primary" : "default"}
        />
      </div>

      {error ? <StatusBanner tone="error" title="操作提示">{error}</StatusBanner> : null}
      {notice ? <StatusBanner tone="info">{notice}</StatusBanner> : null}

      {/* Sub navigation */}
      <PageTabs
        value={subTab}
        onChange={(v) => setSubTab(v as SubTab)}
        items={[
          { id: "matrix", label: <>版本矩阵与批量升级 <Badge>{agents.length}</Badge></> },
          { id: "rollouts", label: <>服务端升级任务 <Badge>{rollouts.length}</Badge></> },
          { id: "catalog", label: <>版本目录 <Badge>{releases.length}</Badge></> },
          { id: "policies", label: <>集群代理与内网镜像 <Badge>{policies.length}</Badge></> },
          { id: "manual", label: "单机手工模式" },
        ]}
      />

      {/* Tab 1: Fleet Version Matrix & One-Click Automated Rollout */}
      {subTab === "matrix" ? (
        <div className="space-y-4">
          <Card>
            <CardHeader className="pb-3">
              <CardTitle className="text-sm">自动化升级编排栏</CardTitle>
              <CardDescription>
                勾选下方目标节点后选择发布版本即可启动服务端灰度升级；若集群已配置代理节点（如 admin），老版本或非 Helm 节点将自动走新镜像控制器安全滚动。
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              <div className="grid gap-3 md:grid-cols-4">
                <label className="flex min-w-0 flex-col gap-1 text-xs">
                  <span className="font-medium text-muted-foreground">目标发布版本</span>
                  <Select
                    aria-label="选择目标发布版本"
                    className="w-full"
                    value={selectedReleaseId}
                    onChange={(e) => setSelectedReleaseId(e.target.value)}
                  >
                    {releases.length === 0 ? (
                      <option value="">请先登记发布版本</option>
                    ) : (
                      releases.map((r) => (
                        <option key={r.id} value={r.id}>
                          {r.version} ({r.channel} · {formatShortCommit(r.commit)})
                        </option>
                      ))
                    )}
                  </Select>
                </label>

                <label className="flex min-w-0 flex-col gap-1 text-xs">
                  <span className="font-medium text-muted-foreground">执行策略</span>
                  <Select
                    aria-label="选择执行策略"
                    className="w-full"
                    value={strategy}
                    onChange={(e) => setStrategy(e.target.value as "auto" | "self" | "delegate")}
                  >
                    <option value="auto">自动（优先代理，否则自升级）</option>
                    <option value="delegate">强制走同集群代理控制器</option>
                    <option value="self">强制走目标节点自升级</option>
                  </Select>
                </label>

                <label className="flex min-w-0 flex-col gap-1 text-xs">
                  <span className="font-medium text-muted-foreground">批次并发数（金丝雀之后）</span>
                  <Select
                    aria-label="选择批次并发数"
                    className="w-full"
                    value={String(batchSize)}
                    onChange={(e) => setBatchSize(Number(e.target.value) || 2)}
                  >
                    <option value="1">串行（每次 1 台）</option>
                    <option value="2">每批 2 台（推荐）</option>
                    <option value="4">每批 4 台</option>
                    <option value="8">每批 8 台</option>
                  </Select>
                </label>

                <label className="flex min-w-0 flex-col gap-1 text-xs">
                  <span className="font-medium text-muted-foreground">按集群筛选</span>
                  <Select
                    aria-label="按集群筛选节点"
                    className="w-full"
                    value={clusterFilter}
                    onChange={(e) => setClusterFilter(e.target.value)}
                  >
                    <option value="">全部集群（{clusters.length}）</option>
                    {clusters.map((c) => (
                      <option key={c} value={c}>{c}</option>
                    ))}
                  </Select>
                </label>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border pt-3">
                <div className="flex flex-wrap items-center gap-4 text-xs text-muted-foreground">
                  <label className="inline-flex items-center gap-2">
                    <Switch checked={canaryFirst} onCheckedChange={setCanaryFirst} aria-label="金丝雀首台验证" />
                    <span>金丝雀首台先行</span>
                  </label>
                  <label className="inline-flex items-center gap-2">
                    <Switch checked={pauseOnFailure} onCheckedChange={setPauseOnFailure} aria-label="失败自动暂停" />
                    <span>单批失败自动熔断暂停</span>
                  </label>
                  <label className="inline-flex items-center gap-2">
                    <Switch checked={waitForDrain} onCheckedChange={setWaitForDrain} aria-label="等待活跃任务排空" />
                    <span>等待活跃任务排空</span>
                  </label>
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setSelectedKeys(selectDriftedOnlineTargetKeys(filteredAgents))}
                    disabled={filteredAgents.length === 0}
                  >
                    勾选全部待升级节点
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={submitting || selectedAgentObjects.length === 0 || !selectedReleaseId}
                    onClick={() => void launchRollout("preflight")}
                  >
                    <ShieldCheck className="h-3.5 w-3.5" />
                    一键预检（{selectedAgentObjects.length}）
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    disabled={submitting || selectedAgentObjects.length === 0 || !selectedReleaseId}
                    onClick={() => void launchRollout("apply")}
                  >
                    <Rocket className="h-3.5 w-3.5" />
                    开始自动化升级（{selectedAgentObjects.length}）
                  </Button>
                </div>
              </div>
            </CardContent>
          </Card>

          <DataTable<FleetVersionMatrixItem, unknown>
            density="compact"
            stickyHeader
            maxHeightClassName="max-h-[calc(100dvh-20rem)]"
            columnToggle
            exportCsv={{
              filename: "doops-fleet-versions.csv",
              columns: [
                { header: "目标", value: (a) => a.key },
                { header: "集群", value: (a) => a.cluster },
                { header: "实例", value: (a) => a.instance },
                { header: "状态", value: (a) => a.status },
                { header: "版本", value: (a) => a.release_version ?? "" },
                { header: "Commit", value: (a) => a.release_commit ?? "" },
              ],
            }}
            data={filteredAgents}
            columns={matrixColumns}
            getRowId={(r) => r.key}
            empty={loading ? "正在加载集群与 Agent 版本矩阵…" : "暂无活跃 Agent 节点"}
          />
        </div>
      ) : null}

      {/* Tab 2: Server-Side Rollout Monitor */}
      {subTab === "rollouts" ? (
        rollouts.length === 0 ? (
          <EmptyState
            title="暂无服务端升级记录"
            description="在「版本矩阵与批量升级」中勾选目标节点并发起预检或升级后，进度将持久化展示在此。"
            action={
              <Button type="button" size="sm" onClick={() => setSubTab("matrix")}>
                前往选择节点
              </Button>
            }
          />
        ) : (
          <div className="grid gap-4 lg:grid-cols-3">
            <Card className="lg:col-span-1">
              <CardHeader className="pb-2">
                <CardTitle className="text-sm">最近任务（{rollouts.length}）</CardTitle>
              </CardHeader>
              <CardContent className="divide-y divide-border p-0">
                {rollouts.map((r) => {
                  const active = r.id === activeRollout?.id
                  return (
                    <button
                      key={r.id}
                      type="button"
                      onClick={() => setActiveRolloutId(r.id)}
                      className={`w-full px-4 py-3 text-left transition-colors ${
                        active
                          ? "bg-primary/10"
                          : "hover:bg-muted/50"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono text-xs font-medium text-foreground">
                          {r.target_version || r.mode}
                        </span>
                        <Badge variant={rolloutStatusVariant(r.status)}>
                          {ROLLOUT_STATUS_LABELS[r.status] ?? r.status}
                        </Badge>
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-2 text-2xs text-muted-foreground">
                        <span className="font-mono">{r.id}</span>
                        <span>·</span>
                        <span>{r.mode}</span>
                        <span>·</span>
                        <span>第 {r.current_wave}/{r.total_waves} 批</span>
                      </div>
                      <div className="mt-1 text-2xs text-muted-foreground">
                        成功 {r.summary.succeeded} / 总计 {r.summary.total}
                        {r.summary.rolled_back > 0 ? ` · 回滚 ${r.summary.rolled_back}` : ""}
                        {r.summary.failed > 0 ? ` · 失败 ${r.summary.failed}` : ""}
                      </div>
                    </button>
                  )
                })}
              </CardContent>
            </Card>

            {activeRollout ? (
              <Card className="lg:col-span-2">
                <CardHeader className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <CardTitle className="font-mono text-sm">{activeRollout.id}</CardTitle>
                      <Badge variant={rolloutStatusVariant(activeRollout.status)}>
                        {ROLLOUT_STATUS_LABELS[activeRollout.status] ?? activeRollout.status}
                      </Badge>
                      <Badge variant="outline">{activeRollout.mode}</Badge>
                      {activeRollout.target_version ? (
                        <Badge variant="primary" className="font-mono">
                          {activeRollout.target_version} ({formatShortCommit(activeRollout.target_commit)})
                        </Badge>
                      ) : null}
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {activeRollout.status === "paused" ? (
                        <Button
                          type="button"
                          size="sm"
                          onClick={() => void handleRolloutAction(activeRollout.id, "resume")}
                        >
                          <Play className="h-3.5 w-3.5" />
                          继续下一批
                        </Button>
                      ) : null}
                      {activeRollout.status === "running" || activeRollout.status === "paused" ? (
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          onClick={() => void handleRolloutAction(activeRollout.id, "cancel")}
                        >
                          <Square className="h-3.5 w-3.5" />
                          取消任务
                        </Button>
                      ) : null}
                      {activeRollout.mode === "apply" &&
                      (activeRollout.summary.succeeded > 0 || activeRollout.summary.failed > 0) ? (
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          onClick={() => void handleRolloutAction(activeRollout.id, "rollback")}
                        >
                          <RotateCcw className="h-3.5 w-3.5" />
                          一键回滚
                        </Button>
                      ) : null}
                    </div>
                  </div>
                  <CardDescription className="flex flex-wrap gap-3 text-xs">
                    <span>发起人：{activeRollout.created_by_name || activeRollout.created_by || "admin"}</span>
                    <span>开始：{formatDateTime(activeRollout.created_at)}</span>
                    <span>批次数：{activeRollout.current_wave} / {activeRollout.total_waves}</span>
                  </CardDescription>
                  {activeRollout.pause_reason ? (
                    <StatusBanner tone="warning" title="自动熔断暂停">
                      <span className="inline-flex items-center gap-1.5">
                        <PauseCircle className="h-3.5 w-3.5" />
                        {activeRollout.pause_reason}
                      </span>
                    </StatusBanner>
                  ) : null}
                </CardHeader>

                <CardContent className="divide-y divide-border pt-0">
                  {activeRollout.targets.map((t) => (
                    <div key={t.operation_id} className="space-y-2 py-3 first:pt-0 last:pb-0">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <Badge variant="outline">Wave {t.wave}</Badge>
                          <span className="font-mono text-xs font-semibold text-foreground">{t.key}</span>
                          <Badge variant={targetPhaseVariant(t.phase)}>
                            {TARGET_PHASE_LABELS[t.phase] ?? t.phase}
                          </Badge>
                          <Badge variant="default">
                            {t.strategy === "delegate" ? `代理:${t.delegate_instance}` : "自升级"}
                          </Badge>
                        </div>
                        <div className="flex flex-wrap items-center gap-2 text-2xs text-muted-foreground">
                          {t.verified_version || t.verified_commit ? (
                            <span className="font-mono text-success">
                              已验收 {t.verified_version || ""} ({formatShortCommit(t.verified_commit)})
                            </span>
                          ) : null}
                          {t.rollback_outcome ? (
                            <Badge variant={t.rollback_outcome === "succeeded" ? "warning" : "danger"}>
                              自动回滚：{t.rollback_outcome}
                            </Badge>
                          ) : null}
                        </div>
                      </div>

                      <div className="grid gap-1 text-2xs text-muted-foreground sm:grid-cols-2">
                        {t.effective_image ? (
                          <div className="truncate font-mono" title={t.effective_image}>
                            镜像：{t.effective_image}
                          </div>
                        ) : null}
                        {t.job_name ? (
                          <div className="truncate font-mono">
                            Job：{t.job_namespace ? `${t.job_namespace}/` : ""}{t.job_name}
                          </div>
                        ) : null}
                      </div>

                      {t.error ? (
                        <StatusBanner tone="error">{t.error}</StatusBanner>
                      ) : null}

                      {t.events && t.events.length > 0 ? (
                        <div className="space-y-1 border-t border-border/60 pt-2">
                          {t.events.slice(-6).map((ev, idx) => (
                            <div key={`${t.operation_id}-${idx}`} className="flex items-start gap-2 text-2xs">
                              <span className="shrink-0 font-mono text-muted-foreground">
                                {formatDateTime(ev.time)}
                              </span>
                              <Badge variant="outline" className="shrink-0">
                                {TARGET_PHASE_LABELS[ev.phase] ?? ev.phase}
                              </Badge>
                              <span className="min-w-0 break-all text-foreground">{ev.message}</span>
                            </div>
                          ))}
                        </div>
                      ) : null}
                    </div>
                  ))}
                </CardContent>
              </Card>
            ) : null}
          </div>
        )
      ) : null}

      {/* Tab 3: Release Catalog */}
      {subTab === "catalog" ? (
        <div className="space-y-3">
          <div className="flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              每次发布版本只需在此登记一次版本号、40 位 commit 和不可变 digest 镜像；后续升级任何节点都可直接下拉选择。
            </p>
            <Button type="button" size="sm" onClick={() => openNewReleaseDialog()}>
              <Plus className="h-3.5 w-3.5" />
              登记新版本
            </Button>
          </div>
          {releases.length === 0 ? (
            <EmptyState
              title="版本目录为空"
              description="登记一个不可变 digest 镜像版本后，即可在版本矩阵中一键驱动全网升级。"
              action={
                <Button type="button" size="sm" onClick={() => openNewReleaseDialog()}>
                  登记首个版本
                </Button>
              }
            />
          ) : (
            <div className="grid gap-3 md:grid-cols-2">
              {releases.map((r) => (
                <Card key={r.id}>
                  <CardHeader className="pb-2">
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <CardTitle className="font-mono text-base">{r.version}</CardTitle>
                        <Badge variant={r.channel === "stable" ? "success" : "warning"}>{r.channel}</Badge>
                      </div>
                      <div className="flex items-center gap-1">
                        <Button type="button" size="sm" variant="ghost" onClick={() => openNewReleaseDialog(r)}>
                          编辑
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          onClick={() => void handleDeleteRelease(r)}
                          aria-label={`删除版本 ${r.version}`}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-destructive" />
                        </Button>
                      </div>
                    </div>
                    <CardDescription className="font-mono text-2xs">
                      commit {r.commit}
                    </CardDescription>
                  </CardHeader>
                  <CardContent className="space-y-1.5 text-xs">
                    <div className="break-all font-mono text-2xs text-foreground">{r.agent_image}</div>
                    {r.notes ? <p className="text-muted-foreground">{r.notes}</p> : null}
                    <div className="text-2xs text-muted-foreground">
                      登记人：{r.created_by || "admin"} · {formatDateTime(r.created_at)}
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>
          )}
        </div>
      ) : null}

      {/* Tab 4: Cluster Delegate & Air-Gap Mirror Policies */}
      {subTab === "policies" ? (
        <div className="space-y-3">
          <div className="flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              配置集群级代理升级节点（如 admin）与内网 Harbor 镜像映射（自动保留不可变 sha256 digest，支持升级前 skopeo 自动同步）。
            </p>
            <Button type="button" size="sm" onClick={() => openPolicyDialog()}>
              <Plus className="h-3.5 w-3.5" />
              新增 / 编辑集群策略
            </Button>
          </div>
          {policies.length === 0 ? (
            <EmptyState
              title="尚未配置集群升级策略"
              description="默认所有节点使用「节点自升级」与源仓库。如集群内有多命名空间老旧节点或内网 Harbor 镜像隔离，请在此配置同集群代理与镜像映射。"
              action={
                <Button type="button" size="sm" onClick={() => openPolicyDialog()}>
                  配置集群策略
                </Button>
              }
            />
          ) : (
            <div className="grid gap-3 md:grid-cols-2">
              {policies.map((p) => (
                <Card key={p.cluster}>
                  <CardHeader className="pb-2">
                    <div className="flex items-center justify-between gap-2">
                      <CardTitle className="font-mono text-sm">{p.cluster}</CardTitle>
                      <div className="flex items-center gap-1">
                        <Button type="button" size="sm" variant="ghost" onClick={() => openPolicyDialog(p)}>
                          编辑
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          onClick={() => void handleDeletePolicy(p.cluster)}
                          aria-label={`删除集群策略 ${p.cluster}`}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-destructive" />
                        </Button>
                      </div>
                    </div>
                  </CardHeader>
                  <CardContent className="space-y-2 text-xs">
                    <div className="flex flex-wrap gap-2">
                      <Badge variant={p.delegate_instance ? "primary" : "default"}>
                        代理节点：{p.delegate_instance || "未指定（走自升级）"}
                      </Badge>
                      <Badge variant={p.sync_mirror ? "success" : "default"}>
                        镜像预同步：{p.sync_mirror ? "开启" : "关闭"}
                      </Badge>
                    </div>
                    <div className="font-mono text-2xs text-muted-foreground">
                      默认镜像源：{p.image_mirror_repository || "使用发布目录原仓库"}
                    </div>
                    {p.target_overrides && Object.keys(p.target_overrides).length > 0 ? (
                      <div className="space-y-1 border-t border-border pt-2">
                        <div className="text-2xs font-medium text-muted-foreground">实例级覆盖：</div>
                        {Object.entries(p.target_overrides).map(([inst, ov]) => (
                          <div key={inst} className="rounded bg-muted/40 px-2 py-1 font-mono text-2xs text-foreground">
                            {inst}
                            {ov.namespace ? ` · ns=${ov.namespace}` : ""}
                            {ov.workload ? ` · deploy=${ov.workload}` : ""}
                            {ov.image_mirror_repository ? ` · mirror=${ov.image_mirror_repository}` : ""}
                            {ov.strategy ? ` · strategy=${ov.strategy}` : ""}
                          </div>
                        ))}
                      </div>
                    ) : null}
                  </CardContent>
                </Card>
              ))}
            </div>
          )}
        </div>
      ) : null}

      {/* Tab 5: Manual Single-Target Escape Hatch */}
      {subTab === "manual" ? (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center gap-3">
            <Label className="text-xs text-muted-foreground">选择在线节点</Label>
            <Select
              aria-label="选择手工升级的在线节点"
              value={manualKey}
              onChange={(e) => setManualKey(e.target.value)}
              className="w-72 text-xs"
            >
              {agents.filter((a) => a.status === "online").map((a) => (
                <option key={a.key} value={a.key}>
                  {a.key}{a.release_version ? ` (${a.release_version})` : ""}
                </option>
              ))}
            </Select>
          </div>
          {manualTarget ? (
            <AgentUpgradePanel
              key={manualTarget.key}
              session={session}
              target={manualTarget}
              sessionId={sessionIdRef.current}
            />
          ) : (
            <EmptyState title="暂无在线 Agent" description="当前没有在线节点可用于手工单机升级。" />
          )}
        </div>
      ) : null}

      {/* Release Catalog Modal */}
      <Dialog open={releaseDialogOpen} onOpenChange={setReleaseDialogOpen}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>登记发布版本</DialogTitle>
            <DialogDescription>
              登记带有不可变 sha256 digest 的 Agent 镜像与 40 位发布 commit，后续全网升级可直接下拉选用。
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="space-y-1 text-xs">
                <span className="font-medium text-muted-foreground">版本号 *</span>
                <Input value={relVersion} onChange={(e) => setRelVersion(e.target.value)} placeholder="v0.3.219" />
              </label>
              <label className="space-y-1 text-xs">
                <span className="font-medium text-muted-foreground">通道</span>
                <Select value={relChannel} onChange={(e) => setRelChannel(e.target.value as "stable" | "canary")}>
                  <option value="stable">stable（正式版）</option>
                  <option value="canary">canary（灰度版）</option>
                </Select>
              </label>
            </div>
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-muted-foreground">40 位 Release Commit SHA *</span>
              <Input
                value={relCommit}
                onChange={(e) => setRelCommit(e.target.value)}
                placeholder="08c48c6327b50fbf14dc2cc2e15779f99b9e5a6d"
                className="font-mono"
              />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-muted-foreground">Agent 不可变镜像（repository@sha256:...）*</span>
              <Input
                value={relImage}
                onChange={(e) => setRelImage(e.target.value)}
                placeholder="docker.cnb.cool/l8ai/ai/doops.sh@sha256:..."
                className="font-mono"
              />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-muted-foreground">CI 构建链接（可选，HTTPS）</span>
              <Input
                value={relCiUrl}
                onChange={(e) => setRelCiUrl(e.target.value)}
                placeholder="https://cnb.cool/l8ai/ai/doops.sh/-/build/logs/..."
                className="font-mono"
              />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-muted-foreground">变更说明（可选）</span>
              <Textarea
                rows={3}
                value={relNotes}
                onChange={(e) => setRelNotes(e.target.value)}
                placeholder="简述本次发布核心修复或新增能力"
              />
            </label>
          </DialogBody>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setReleaseDialogOpen(false)}>
              取消
            </Button>
            <Button type="button" disabled={savingRelease} onClick={() => void handleSaveRelease()}>
              {savingRelease ? "保存中…" : "保存到版本目录"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Cluster Policy Modal */}
      <Dialog open={policyDialogOpen} onOpenChange={setPolicyDialogOpen}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>集群升级与内网镜像策略</DialogTitle>
            <DialogDescription>
              指定同集群代理升级节点（例如 prod-cluster 的 admin）和内网 Harbor 仓库映射；网关自动改写仓库前缀并保持 sha256 摘要一致。
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="space-y-1 text-xs">
                <span className="font-medium text-muted-foreground">集群名称 *</span>
                <Input value={polCluster} onChange={(e) => setPolCluster(e.target.value)} placeholder="prod-cluster" />
              </label>
              <label className="space-y-1 text-xs">
                <span className="font-medium text-muted-foreground">同集群代理升级实例（可选）</span>
                <Input value={polDelegate} onChange={(e) => setPolDelegate(e.target.value)} placeholder="admin" />
              </label>
            </div>
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-muted-foreground">默认内网镜像仓库（不含 tag/digest，可选）</span>
              <Input
                value={polMirrorRepo}
                onChange={(e) => setPolMirrorRepo(e.target.value)}
                placeholder="registry.internal.example/doops/doops-agent"
                className="font-mono"
              />
            </label>
            <label className="inline-flex items-center gap-2 text-xs text-muted-foreground">
              <Switch checked={polSyncMirror} onCheckedChange={setPolSyncMirror} aria-label="升级前自动同步内网镜像" />
              <span>升级前自动通过代理节点执行 skopeo copy --preserve-digests 预同步镜像</span>
            </label>

            <div className="space-y-2 border-t border-border pt-3">
              <div className="flex items-center justify-between">
                <span className="text-xs font-medium text-foreground">实例级覆盖（按实例指定命名空间或专属内网仓库）</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() =>
                    setPolOverrides((prev) => [
                      ...prev,
                      { instance: "", namespace: "", workload: "", mirrorRepo: "", strategy: "" },
                    ])
                  }
                >
                  <Plus className="h-3.5 w-3.5" />
                  添加覆盖
                </Button>
              </div>
              {polOverrides.map((row, idx) => (
                <div key={idx} className="grid gap-2 py-1.5 sm:grid-cols-5">
                  <Input
                    scale="sm"
                    placeholder="实例名 (如 worker-a)"
                    value={row.instance}
                    onChange={(e) =>
                      setPolOverrides((prev) => prev.map((it, i) => (i === idx ? { ...it, instance: e.target.value } : it)))
                    }
                  />
                  <Input
                    scale="sm"
                    placeholder="命名空间"
                    value={row.namespace}
                    onChange={(e) =>
                      setPolOverrides((prev) => prev.map((it, i) => (i === idx ? { ...it, namespace: e.target.value } : it)))
                    }
                  />
                  <Input
                    scale="sm"
                    placeholder="Deployment 名"
                    value={row.workload}
                    onChange={(e) =>
                      setPolOverrides((prev) => prev.map((it, i) => (i === idx ? { ...it, workload: e.target.value } : it)))
                    }
                  />
                  <Input
                    scale="sm"
                    placeholder="专属镜像仓库"
                    value={row.mirrorRepo}
                    onChange={(e) =>
                      setPolOverrides((prev) => prev.map((it, i) => (i === idx ? { ...it, mirrorRepo: e.target.value } : it)))
                    }
                  />
                  <div className="flex items-center gap-1">
                    <Select
                      scale="sm"
                      value={row.strategy}
                      onChange={(e) =>
                        setPolOverrides((prev) =>
                          prev.map((it, i) =>
                            i === idx
                              ? { ...it, strategy: e.target.value as "" | "auto" | "self" | "delegate" }
                              : it,
                          ),
                        )
                      }
                    >
                      <option value="">默认</option>
                      <option value="delegate">代理</option>
                      <option value="self">自升级</option>
                    </Select>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      onClick={() => setPolOverrides((prev) => prev.filter((_, i) => i !== idx))}
                      aria-label="删除此覆盖项"
                    >
                      <Trash2 className="h-3.5 w-3.5 text-destructive" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          </DialogBody>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setPolicyDialogOpen(false)}>
              取消
            </Button>
            <Button type="button" disabled={savingPolicy} onClick={() => void handleSavePolicy()}>
              {savingPolicy ? "保存中…" : "保存策略"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
