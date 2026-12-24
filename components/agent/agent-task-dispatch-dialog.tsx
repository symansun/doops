"use client"

import {
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  ExternalLink,
  RefreshCw,
  Send,
  SlidersHorizontal,
  Sparkles,
  X,
} from "lucide-react"
import { useCallback, useEffect, useMemo, useState } from "react"
import {
  buildIntentSuggestions,
  composeResourceTaskPrompt,
  extractCatalogEnvironments,
  loadAgentResourceCatalog,
  planAgentIntentDispatch,
  rankAgentResourceOptions,
  resourceKindLabel,
  type AgentResourceKind,
  type AgentResourceOption,
} from "@/lib/agent/agent-resource-mentions"
import type { Session, Target } from "@/lib/core/client"
import { targetClusterAvailable, targetModeLabel } from "@/lib/core/gateway"
import {
  INTERVAL_PRESETS,
  mutateMonitorSchedule,
  triggerMonitorRun,
  type MonitorRunItemRecord,
  type MonitorRunRecord,
} from "@/lib/monitor/monitor-engine"
import {
  Badge,
  Button,
  Checkbox,
  Input,
  Modal,
  SelectContent,
  SelectItem,
  SelectRoot,
  SelectTrigger,
  SelectValue,
  Separator,
  StatusBanner,
  Textarea,
} from "../ui"

type KindFilter = "all" | AgentResourceKind

const KIND_FILTERS: Array<{ value: KindFilter; label: string }> = [
  { value: "all", label: "全部" },
  { value: "website", label: "网站" },
  { value: "cluster", label: "集群" },
  { value: "database", label: "数据库" },
  { value: "machine", label: "机器" },
  { value: "system", label: "业务系统" },
  { value: "repository", label: "代码仓库" },
  { value: "image", label: "镜像" },
  { value: "credential", label: "凭据" },
]

function itemStatusBadge(status: string): { label: string; variant: "success" | "warning" | "danger" | "default" } {
  switch (status) {
    case "pass":
    case "success":
    case "ok":
      return { label: "通过", variant: "success" }
    case "warning":
    case "partial":
      return { label: "警告", variant: "warning" }
    case "critical":
    case "error":
    case "failed":
      return { label: "失败", variant: "danger" }
    case "offline":
      return { label: "离线", variant: "default" }
    default:
      return { label: status || "完成", variant: "default" }
  }
}

function routeBadge(route: ReturnType<typeof planAgentIntentDispatch>["route"], targetCount: number, sshCount: number) {
  switch (route) {
    case "single_target_chat":
      return { label: "单目标 AI 对话", variant: "primary" as const }
    case "multi_target_run":
      return { label: `多目标并行（${targetCount} 台）`, variant: "primary" as const }
    case "ssh_batch":
      return { label: `受管 SSH 巡检（${sshCount} 台）`, variant: "primary" as const }
    default:
      return { label: "待选择在线目标", variant: "warning" as const }
  }
}

export function AgentTaskDispatchDialog({
  open,
  onClose,
  session,
  target,
  targets,
  initialInstruction = "",
  onDispatchToChat,
  onOpenRunDetail,
}: {
  open: boolean
  onClose: () => void
  session: Session
  target: Target
  targets: readonly Target[]
  initialInstruction?: string
  onDispatchToChat?: (target: Target, prompt: string) => void
  onOpenRunDetail?: (runId: string) => void
}) {
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState("")
  const [catalog, setCatalog] = useState<AgentResourceOption[]>([])

  // Intent-first inputs
  const [intent, setIntent] = useState(initialInstruction)
  const [environmentFilter, setEnvironmentFilter] = useState("")

  // Progressive refinement overrides
  const [refineOpen, setRefineOpen] = useState(false)
  const [query, setQuery] = useState("")
  const [kindFilter, setKindFilter] = useState<KindFilter>("all")
  const [addedResourceIds, setAddedResourceIds] = useState<string[]>([])
  const [removedResourceIds, setRemovedResourceIds] = useState<string[]>([])
  const [manualTargetKeys, setManualTargetKeys] = useState<string[] | null>(null)
  const [manualSkillSlugs, setManualSkillSlugs] = useState<string[] | null>(null)

  // Optional schedule saving (admin only)
  const [scheduleOpen, setScheduleOpen] = useState(false)
  const [scheduleName, setScheduleName] = useState("")
  const [scheduleInterval, setScheduleInterval] = useState("3600")
  const [savingSchedule, setSavingSchedule] = useState(false)
  const [scheduleNotice, setScheduleNotice] = useState("")

  // Execution state
  const [submitting, setSubmitting] = useState(false)
  const [submitError, setSubmitError] = useState("")
  const [result, setResult] = useState<{ run: MonitorRunRecord; items: MonitorRunItemRecord[] } | null>(null)

  const onlineTargets = useMemo(
    () => targets.filter((t) => t.status !== "offline"),
    [targets],
  )

  const loadCatalog = useCallback(
    async (force = false) => {
      setLoading(true)
      setLoadError("")
      try {
        const list = await loadAgentResourceCatalog(session, target, undefined, { force })
        setCatalog(list)
      } catch (err) {
        setLoadError(err instanceof Error ? err.message : "读取可用资源失败")
      } finally {
        setLoading(false)
      }
    },
    [session, target],
  )

  useEffect(() => {
    if (!open) return
    setSubmitError("")
    setScheduleNotice("")
    setResult(null)
    if (initialInstruction) setIntent(initialInstruction)
    void loadCatalog(false)
  }, [open, initialInstruction, loadCatalog])

  const environments = useMemo(() => extractCatalogEnvironments(catalog), [catalog])
  const suggestions = useMemo(() => buildIntentSuggestions(catalog), [catalog])

  const plan = useMemo(
    () =>
      planAgentIntentDispatch({
        intent,
        catalog,
        targets,
        currentTarget: target,
        environmentFilter,
        addedResourceIds,
        removedResourceIds,
        manualTargetKeys,
        manualSkillSlugs,
      }),
    [
      intent,
      catalog,
      targets,
      target,
      environmentFilter,
      addedResourceIds,
      removedResourceIds,
      manualTargetKeys,
      manualSkillSlugs,
    ],
  )

  const matchedResourceOptions = useMemo(
    () => plan.matchedResources.map((m) => m.option),
    [plan.matchedResources],
  )
  const matchedIdSet = useMemo(
    () => new Set(matchedResourceOptions.map((item) => item.id)),
    [matchedResourceOptions],
  )
  const activeTargetKeySet = useMemo(
    () => new Set(plan.activeTargets.map((t) => t.key)),
    [plan.activeTargets],
  )

  const allSkills = useMemo(
    () => catalog.filter((item) => item.resourceKind === "skill" && item.skillSlug),
    [catalog],
  )

  const visibleResources = useMemo(() => {
    const nonSkills = catalog.filter((item) => item.resourceKind !== "skill")
    const scoped = kindFilter === "all"
      ? nonSkills
      : nonSkills.filter((item) => item.resourceKind === kindFilter)
    return rankAgentResourceOptions(scoped, query, 40)
  }, [catalog, kindFilter, query])

  const hasManualOverrides =
    addedResourceIds.length > 0 ||
    removedResourceIds.length > 0 ||
    manualTargetKeys !== null ||
    manualSkillSlugs !== null

  const resetAutoPlan = () => {
    setAddedResourceIds([])
    setRemovedResourceIds([])
    setManualTargetKeys(null)
    setManualSkillSlugs(null)
    setSubmitError("")
  }

  const toggleResource = (id: string) => {
    const currentlyIncluded = matchedIdSet.has(id)
    if (currentlyIncluded) {
      setAddedResourceIds((prev) => prev.filter((item) => item !== id))
      setRemovedResourceIds((prev) => (prev.includes(id) ? prev : [...prev, id]))
    } else {
      setRemovedResourceIds((prev) => prev.filter((item) => item !== id))
      setAddedResourceIds((prev) => (prev.includes(id) ? prev : [...prev, id]))
    }
    setManualTargetKeys(null)
    setResult(null)
    setSubmitError("")
  }

  const toggleSkill = (slug: string) => {
    const base = manualSkillSlugs ?? plan.activeSkillSlugs
    const next = base.includes(slug) ? base.filter((s) => s !== slug) : [...base, slug]
    setManualSkillSlugs(next)
    setSubmitError("")
  }

  const toggleTarget = (key: string) => {
    const base = manualTargetKeys ?? plan.activeTargets.map((t) => t.key)
    const next = base.includes(key) ? base.filter((k) => k !== key) : [...base, key]
    setManualTargetKeys(next)
    setSubmitError("")
  }

  const buildComposedPrompt = () => {
    const cleanIntent = intent.trim()
    const fallbackPrompt =
      plan.activeSkillSlugs.length > 0
        ? "请结合已选资源与推荐能力包执行只读核查，汇总异常项与处理建议。"
        : "请先核对所引用资源的当前状态，列出异常项与建议操作（只读）。"
    return composeResourceTaskPrompt(matchedResourceOptions, cleanIntent || fallbackPrompt)
  }

  const handleChatDispatch = () => {
    setSubmitError("")
    if (plan.activeTargets.length === 0) {
      setSubmitError("当前没有可用的在线目标 Agent。")
      return
    }
    if (!intent.trim() && matchedResourceOptions.length === 0 && plan.activeSkillSlugs.length === 0) {
      setSubmitError("请先输入你想完成的运维目标，或点击上方的快捷场景。")
      return
    }
    const chosen = plan.activeTargets[0]
    const skillPrefix =
      plan.activeSkillSlugs.length > 0
        ? `优先使用能力包：${plan.activeSkillSlugs.join("、")}\n`
        : ""
    onDispatchToChat?.(chosen, `${skillPrefix}${buildComposedPrompt()}`)
    onClose()
  }

  const handleEngineRun = async () => {
    setSubmitError("")
    const isSshBatch = plan.route === "ssh_batch"
    if (!isSshBatch && plan.activeTargets.length === 0) {
      setSubmitError("请至少确认一个在线目标 Agent，或选择需 SSH 巡检的机器。")
      return
    }
    if (!intent.trim() && matchedResourceOptions.length === 0 && plan.activeSkillSlugs.length === 0) {
      setSubmitError("请先输入任务目标，或选择推荐能力包。")
      return
    }

    setSubmitting(true)
    try {
      const prompt = intent.trim() || matchedResourceOptions.length > 0 ? buildComposedPrompt() : ""
      const res = await triggerMonitorRun(
        session,
        isSshBatch
          ? {
              scope_mode: "ssh_machines",
              machine_ids: plan.sshMachineIds,
              ...(plan.activeSkillSlugs.length > 0 ? { skills: plan.activeSkillSlugs } : {}),
              ...(prompt ? { prompt } : {}),
            }
          : {
              scope_mode: "targets",
              targets: plan.activeTargets.map((t) => ({ cluster: t.cluster, instance: t.instance })),
              ...(plan.activeSkillSlugs.length > 0 ? { skills: plan.activeSkillSlugs } : {}),
              ...(prompt ? { prompt } : {}),
            },
      )
      setResult(res)
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "派发任务失败")
    } finally {
      setSubmitting(false)
    }
  }

  const handleSaveSchedule = async () => {
    setSubmitError("")
    setScheduleNotice("")
    const name = scheduleName.trim() || intent.trim().slice(0, 28) || "意图巡检计划"
    const isSshBatch = plan.route === "ssh_batch"
    if (!isSshBatch && plan.activeTargets.length === 0) {
      setSubmitError("请至少确认一个在线目标后再保存为定时巡检。")
      return
    }
    if (!intent.trim() && plan.activeSkillSlugs.length === 0) {
      setSubmitError("定时巡检需要至少包含任务说明或一个能力包。")
      return
    }
    setSavingSchedule(true)
    try {
      const prompt = intent.trim() || matchedResourceOptions.length > 0 ? buildComposedPrompt() : ""
      await mutateMonitorSchedule(session, {
        action: "create",
        name,
        description: intent.trim().slice(0, 120),
        enabled: true,
        scope_mode: isSshBatch ? "ssh_machines" : "targets",
        ...(isSshBatch
          ? { machine_ids: plan.sshMachineIds }
          : { targets: plan.activeTargets.map((t) => ({ cluster: t.cluster, instance: t.instance })) }),
        ...(plan.activeSkillSlugs.length > 0 ? { skills: plan.activeSkillSlugs } : {}),
        ...(prompt ? { prompt } : {}),
        interval_seconds: Number(scheduleInterval) || 3600,
      })
      setScheduleNotice(`已沉淀为定时巡检「${name}」，后续将按计划自动执行。`)
      setScheduleOpen(false)
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "保存定时巡检失败")
    } finally {
      setSavingSchedule(false)
    }
  }

  const routeInfo = routeBadge(plan.route, plan.activeTargets.length, plan.sshMachineIds.length)
  const canExecute = plan.route !== "blocked" && !submitting && !savingSchedule

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!submitting && !savingSchedule) onClose()
      }}
      title="向 Agent 派发任务"
      description="描述运维目标，系统自动圈选相关资源、匹配在线 Agent 与推荐能力包；单目标直接进入 AI 对话，多目标或 SSH 机器自动并行执行。"
      size="xl"
      data-testid="agent-task-dispatch-dialog"
      headerExtra={
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={loading || submitting}
          onClick={() => void loadCatalog(true)}
        >
          <RefreshCw aria-hidden="true" className="size-3.5" />
          刷新资产
        </Button>
      }
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-2">
          <span className="text-xs text-muted-foreground">
            已识别 {matchedResourceOptions.length} 项资源
            {plan.activeSkillSlugs.length > 0 ? ` · ${plan.activeSkillSlugs.length} 项能力包` : ""}
            {plan.route === "ssh_batch"
              ? ` · ${plan.sshMachineIds.length} 台 SSH 机器`
              : ` · ${plan.activeTargets.length} 台在线 Agent`}
          </span>
          <div className="flex flex-wrap items-center gap-2">
            {result && onOpenRunDetail && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => {
                  onOpenRunDetail(result.run.id)
                  onClose()
                }}
              >
                <ExternalLink aria-hidden="true" className="size-3.5" />
                查看完整报告
              </Button>
            )}
            {session.isAdmin && plan.route !== "blocked" && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={submitting || savingSchedule}
                onClick={() => {
                  setScheduleOpen((prev) => !prev)
                  setSubmitError("")
                }}
              >
                <CalendarClock aria-hidden="true" className="size-3.5" />
                转为定时巡检
              </Button>
            )}
            <Button type="button" size="sm" variant="ghost" disabled={submitting || savingSchedule} onClick={onClose}>
              关闭
            </Button>
            {plan.route === "single_target_chat" ? (
              <>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={!canExecute}
                  onClick={() => void handleEngineRun()}
                >
                  <Send aria-hidden="true" className="size-3.5" />
                  {submitting ? "后台执行中…" : "后台执行并留存报告"}
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  disabled={!canExecute}
                  onClick={handleChatDispatch}
                >
                  <Sparkles aria-hidden="true" className="size-3.5" />
                  在 AI 助手中执行
                </Button>
              </>
            ) : (
              <Button
                type="button"
                size="sm"
                variant="primary"
                disabled={!canExecute}
                onClick={() => void handleEngineRun()}
              >
                <Send aria-hidden="true" className="size-3.5" />
                {submitting
                  ? "正在派发执行…"
                  : plan.route === "ssh_batch"
                    ? `发起 SSH 巡检（${plan.sshMachineIds.length} 台）`
                    : `并行派发（${plan.activeTargets.length} 台）`}
              </Button>
            )}
          </div>
        </div>
      }
    >
      <div className="space-y-4">
        {/* 1. 意图输入区（首屏核心） */}
        <div className="space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-foreground">你想让 Agent 完成什么任务？</span>
            {environments.length > 0 && (
              <div className="flex flex-wrap items-center gap-1">
                <Button
                  type="button"
                  size="sm"
                  variant={environmentFilter === "" ? "primary" : "ghost"}
                  onClick={() => setEnvironmentFilter("")}
                >
                  全部环境
                </Button>
                {environments.slice(0, 5).map((env) => (
                  <Button
                    key={env}
                    type="button"
                    size="sm"
                    variant={environmentFilter === env ? "primary" : "ghost"}
                    onClick={() => setEnvironmentFilter((prev) => (prev === env ? "" : env))}
                  >
                    {env}
                  </Button>
                ))}
              </div>
            )}
          </div>

          <Textarea
            rows={3}
            value={intent}
            onChange={(e) => {
              setIntent(e.target.value)
              setSubmitError("")
            }}
            placeholder="例如：核查所有对外站点的 TLS 证书与安全头风险；或排查核心业务系统关联的集群和数据库异常（只读）。"
          />

          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-2xs text-muted-foreground">快捷场景：</span>
            {suggestions.map((item) => (
              <Button
                key={item.label}
                type="button"
                size="sm"
                variant="outline"
                onClick={() => {
                  setIntent(item.intent)
                  setSubmitError("")
                }}
              >
                {item.label}
              </Button>
            ))}
          </div>
        </div>

        {loadError && <StatusBanner tone="error" compact>{loadError}</StatusBanner>}

        {/* 2. Agent 自动生成的执行计划确认卡 */}
        <div className="space-y-3 rounded-lg bg-muted/25 p-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Sparkles aria-hidden="true" className="size-3.5 text-primary" />
              <span className="text-xs font-medium text-foreground">Agent 执行计划</span>
              <Badge variant={routeInfo.variant}>{routeInfo.label}</Badge>
            </div>
            <div className="flex items-center gap-1">
              {hasManualOverrides && (
                <Button type="button" size="sm" variant="ghost" onClick={resetAutoPlan}>
                  恢复自动规划
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="ghost"
                onClick={() => setRefineOpen((prev) => !prev)}
              >
                <SlidersHorizontal aria-hidden="true" className="size-3.5" />
                <span>微调资源与目标</span>
                {refineOpen ? (
                  <ChevronUp aria-hidden="true" className="size-3.5" />
                ) : (
                  <ChevronDown aria-hidden="true" className="size-3.5" />
                )}
              </Button>
            </div>
          </div>

          {/* 命中资源 */}
          <div className="space-y-1.5">
            <div className="text-2xs font-medium text-muted-foreground">命中资产（不含密钥）</div>
            {loading && catalog.length === 0 ? (
              <div className="text-xs text-muted-foreground">正在加载已授权资产目录…</div>
            ) : plan.matchedResources.length === 0 ? (
              <div className="text-xs text-muted-foreground">
                暂未命中特定资产，将直接面向当前目标执行；输入关键词或点击「微调资源与目标」可精确圈选。
              </div>
            ) : (
              <div className="flex flex-wrap gap-1.5">
                {plan.matchedResources.map(({ option, reason }) => (
                  <Badge
                    key={option.id}
                    variant="primary"
                    title={reason}
                    className="flex max-w-full items-center gap-1 pr-1"
                  >
                    <span className="truncate">@{option.label}</span>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      icon
                      aria-label={`移除 ${option.label}`}
                      className="size-4 p-0"
                      onClick={() => toggleResource(option.id)}
                    >
                      <X aria-hidden="true" className="size-3" />
                    </Button>
                  </Badge>
                ))}
              </div>
            )}
          </div>

          {/* 推荐能力包 */}
          {(plan.recommendedSkills.length > 0 || plan.activeSkillSlugs.length > 0) && (
            <div className="space-y-1.5">
              <div className="text-2xs font-medium text-muted-foreground">推荐能力包（点击可增删）</div>
              <div className="flex flex-wrap gap-1.5">
                {plan.recommendedSkills.map((skill) => {
                  const selected = plan.activeSkillSlugs.includes(skill.slug)
                  return (
                    <Button
                      key={skill.slug}
                      type="button"
                      size="sm"
                      variant={selected ? "primary" : "outline"}
                      title={skill.reason}
                      onClick={() => toggleSkill(skill.slug)}
                    >
                      <span>{skill.name}</span>
                    </Button>
                  )
                })}
                {plan.activeSkillSlugs
                  .filter((slug) => !plan.recommendedSkills.some((r) => r.slug === slug))
                  .map((slug) => {
                    const hit = allSkills.find((s) => s.skillSlug === slug)
                    return (
                      <Button
                        key={slug}
                        type="button"
                        size="sm"
                        variant="primary"
                        onClick={() => toggleSkill(slug)}
                      >
                        <span>{hit?.name || slug}</span>
                      </Button>
                    )
                  })}
              </div>
            </div>
          )}

          {/* 执行目标 */}
          <div className="space-y-1.5">
            <div className="text-2xs font-medium text-muted-foreground">执行目标</div>
            <div className="flex flex-wrap items-center gap-1.5">
              {plan.activeTargets.map((t) => (
                <Badge key={t.key} variant="default" className="flex items-center gap-1.5 font-mono">
                  <span>{t.cluster}/{t.instance}</span>
                  <span className="font-sans text-2xs text-muted-foreground">
                    {targetClusterAvailable(t) ? "K8s" : targetModeLabel(t.mode)}
                  </span>
                  {t.key === target.key && <span className="font-sans text-2xs text-primary">当前</span>}
                </Badge>
              ))}
              {plan.sshMachineIds.length > 0 && (
                <Badge variant="primary">
                  受管 SSH 机器：{plan.sshMachineIds.length} 台
                </Badge>
              )}
              {plan.activeTargets.length === 0 && plan.sshMachineIds.length === 0 && (
                <span className="text-xs text-muted-foreground">暂无可用在线 Agent，请在下方微调目标。</span>
              )}
            </div>
          </div>

          {plan.matchedOffline.length > 0 && (
            <StatusBanner tone="warning" compact>
              关联目标 {plan.matchedOffline.map((t) => `${t.cluster}/${t.instance}`).join("、")} 当前离线或未授权，已自动跳过。
            </StatusBanner>
          )}
          {plan.unboundResources.length > 0 && (
            <StatusBanner tone="info" compact>
              资源 {plan.unboundResources.map((r) => r.name).join("、")} 尚未绑定归属 Agent，将通过已选在线目标执行。
            </StatusBanner>
          )}
          {plan.warnings.map((warn) => (
            <StatusBanner key={warn} tone="warning" compact>
              {warn}
            </StatusBanner>
          ))}
        </div>

        {/* 3. 渐进展开：微调资源与目标（默认收起） */}
        {refineOpen && (
          <div className="space-y-3 rounded-lg bg-muted/20 p-3">
            <div className="space-y-2">
              <Input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="搜索资源名称、网站域名、数据库、集群、机器或凭据…"
                aria-label="搜索资源"
              />
              <div className="flex flex-wrap gap-1">
                {KIND_FILTERS.map((f) => (
                  <Button
                    key={f.value}
                    type="button"
                    size="sm"
                    variant={kindFilter === f.value ? "primary" : "ghost"}
                    onClick={() => setKindFilter(f.value)}
                  >
                    {f.label}
                  </Button>
                ))}
              </div>
              <div className="max-h-44 space-y-1 overflow-y-auto rounded-md bg-muted/20 p-1.5">
                {visibleResources.length === 0 ? (
                  <div className="px-2 py-3 text-center text-xs text-muted-foreground">没有匹配的资源项</div>
                ) : (
                  visibleResources.map((item) => {
                    const checked = matchedIdSet.has(item.id)
                    return (
                      <label
                        key={item.id}
                        className={`flex cursor-pointer items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs transition-colors ${checked ? "bg-primary/10" : "hover:bg-muted/60"}`}
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <Checkbox checked={checked} onChange={() => toggleResource(item.id)} />
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <span className="truncate font-medium text-foreground">{item.name}</span>
                              <Badge variant="default">{resourceKindLabel(item.resourceKind)}</Badge>
                            </div>
                            <div className="truncate text-2xs text-muted-foreground">{item.description}</div>
                          </div>
                        </div>
                        <Badge variant={item.onCurrentTarget ? "success" : "default"} className="shrink-0">
                          {item.sourceLabel}
                        </Badge>
                      </label>
                    )
                  })
                )}
              </div>
            </div>

            {allSkills.length > 0 && (
              <>
                <Separator />
                <div className="space-y-1.5">
                  <span className="text-xs font-medium text-foreground">可选能力包</span>
                  <div className="flex flex-wrap gap-1.5">
                    {allSkills.map((skill) => {
                      const slug = skill.skillSlug!
                      const checked = plan.activeSkillSlugs.includes(slug)
                      return (
                        <Button
                          key={slug}
                          type="button"
                          size="sm"
                          variant={checked ? "primary" : "ghost"}
                          onClick={() => toggleSkill(slug)}
                        >
                          {skill.name}
                        </Button>
                      )
                    })}
                  </div>
                </div>
              </>
            )}

            <Separator />

            <div className="space-y-1.5">
              <span className="text-xs font-medium text-foreground">调整在线目标 Agent</span>
              <div className="flex flex-wrap gap-2">
                {onlineTargets.length === 0 ? (
                  <span className="text-xs text-muted-foreground">当前没有在线目标 Agent</span>
                ) : (
                  onlineTargets.map((t) => {
                    const checked = activeTargetKeySet.has(t.key)
                    return (
                      <label
                        key={t.key}
                        className={`inline-flex cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 text-xs transition-colors ${checked ? "bg-primary/15 text-foreground ring-1 ring-inset ring-primary/40" : "bg-muted/30 text-muted-foreground hover:text-foreground"}`}
                      >
                        <Checkbox checked={checked} onChange={() => toggleTarget(t.key)} />
                        <span className="font-mono">{t.cluster}/{t.instance}</span>
                        <span className="text-2xs text-muted-foreground">
                          {targetClusterAvailable(t) ? "K8s" : targetModeLabel(t.mode)}
                        </span>
                      </label>
                    )
                  })
                )}
              </div>
            </div>
          </div>
        )}

        {/* 4. 管理员：一键沉淀为定时巡检 */}
        {scheduleOpen && session.isAdmin && (
          <div className="space-y-2.5 rounded-lg bg-muted/25 p-3">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium text-foreground">沉淀为定时巡检计划</span>
              <Button type="button" size="sm" variant="ghost" onClick={() => setScheduleOpen(false)}>
                收起
              </Button>
            </div>
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              <Input
                value={scheduleName}
                onChange={(e) => setScheduleName(e.target.value)}
                placeholder="计划名称（例如：对外站点每日证书巡检）"
                aria-label="定时巡检计划名称"
              />
              <SelectRoot value={scheduleInterval} onValueChange={setScheduleInterval}>
                <SelectTrigger aria-label="巡检周期">
                  <SelectValue placeholder="选择巡检周期" />
                </SelectTrigger>
                <SelectContent>
                  {INTERVAL_PRESETS.map((preset) => (
                    <SelectItem key={preset.value} value={String(preset.value)}>
                      {preset.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </SelectRoot>
            </div>
            <div className="flex justify-end">
              <Button
                type="button"
                size="sm"
                variant="primary"
                disabled={savingSchedule}
                onClick={() => void handleSaveSchedule()}
              >
                <CalendarClock aria-hidden="true" className="size-3.5" />
                {savingSchedule ? "正在保存…" : "确认创建定时巡检"}
              </Button>
            </div>
          </div>
        )}

        {scheduleNotice && <StatusBanner tone="info" compact>{scheduleNotice}</StatusBanner>}
        {submitError && <StatusBanner tone="error" compact>{submitError}</StatusBanner>}

        {/* 5. 批处理回执 */}
        {result && (
          <div className="space-y-2 border-t pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                <CheckCircle2 aria-hidden="true" className="size-4 text-success" />
                <span>任务已派发并完成执行</span>
                <span className="font-mono text-2xs text-muted-foreground">{result.run.id}</span>
              </div>
              <Badge variant={itemStatusBadge(result.run.status).variant}>
                {itemStatusBadge(result.run.status).label}
              </Badge>
            </div>
            {result.run.summary && (
              <p className="text-xs text-muted-foreground">{result.run.summary}</p>
            )}
            <div className="space-y-1.5">
              {result.items.map((item) => {
                const badge = itemStatusBadge(item.status)
                return (
                  <div
                    key={`${item.cluster}/${item.instance}/${item.asset_id}/${item.id}`}
                    className="rounded-md bg-muted/30 p-2 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-foreground">
                        {item.cluster}/{item.instance} · {item.asset_name || item.asset_id}
                      </span>
                      <Badge variant={badge.variant}>{badge.label}</Badge>
                    </div>
                    {(item.reason || item.artifact_markdown) && (
                      <p className="mt-1 line-clamp-4 whitespace-pre-wrap text-2xs text-muted-foreground">
                        {item.reason || item.artifact_markdown}
                      </p>
                    )}
                  </div>
                )
              })}
            </div>
          </div>
        )}
      </div>
    </Modal>
  )
}
