"use client"

import { AtSign, CheckCircle2, ExternalLink, RefreshCw, Send, Sparkles, X } from "lucide-react"
import { useCallback, useEffect, useMemo, useState } from "react"
import {
  composeResourceTaskPrompt,
  extractReferencedSkillSlugs,
  loadAgentResourceCatalog,
  rankAgentResourceOptions,
  resolveDispatchTargets,
  resourceKindLabel,
  type AgentResourceKind,
  type AgentResourceOption,
} from "@/lib/agent-resource-mentions"
import type { Session, Target } from "@/lib/client"
import {
  triggerMonitorRun,
  type MonitorRunItemRecord,
  type MonitorRunRecord,
} from "@/lib/monitor-engine"
import {
  Badge,
  Button,
  Checkbox,
  Input,
  Modal,
  SegmentedControl,
  Separator,
  StatusBanner,
  Textarea,
} from "./ui"

type DispatchMode = "run" | "chat"
type KindFilter = "all" | AgentResourceKind

const KIND_FILTERS: Array<{ value: KindFilter; label: string }> = [
  { value: "all", label: "全部" },
  { value: "repository", label: "代码仓库" },
  { value: "machine", label: "机器" },
  { value: "system", label: "业务系统" },
  { value: "database", label: "数据库" },
  { value: "website", label: "网站" },
  { value: "image", label: "镜像" },
  { value: "cluster", label: "集群" },
  { value: "credential", label: "凭据" },
  { value: "skill", label: "Skill" },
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
  const [query, setQuery] = useState("")
  const [kindFilter, setKindFilter] = useState<KindFilter>("all")
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [manualTargetKeys, setManualTargetKeys] = useState<string[] | null>(null)
  const [mode, setMode] = useState<DispatchMode>("run")
  const [instruction, setInstruction] = useState(initialInstruction)
  const [shellCommand, setShellCommand] = useState("")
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
    setResult(null)
    if (initialInstruction) setInstruction(initialInstruction)
    void loadCatalog(false)
  }, [open, initialInstruction, loadCatalog])

  const selectedResources = useMemo(() => {
    const byId = new Map(catalog.map((item) => [item.id, item]))
    return selectedIds.flatMap((id) => {
      const hit = byId.get(id)
      return hit ? [hit] : []
    })
  }, [catalog, selectedIds])

  const inferredTargets = useMemo(
    () => resolveDispatchTargets(selectedResources, targets, target),
    [selectedResources, targets, target],
  )

  const activeTargetKeys = useMemo(() => {
    if (manualTargetKeys !== null) return manualTargetKeys
    return inferredTargets.matchedOnline.map((t) => t.key)
  }, [manualTargetKeys, inferredTargets.matchedOnline])

  const activeTargets = useMemo(() => {
    const keySet = new Set(activeTargetKeys)
    return onlineTargets.filter((t) => keySet.has(t.key))
  }, [activeTargetKeys, onlineTargets])

  const referencedSkills = useMemo(
    () => extractReferencedSkillSlugs(selectedResources),
    [selectedResources],
  )

  const visibleResources = useMemo(() => {
    const scoped = kindFilter === "all"
      ? catalog
      : catalog.filter((item) => item.resourceKind === kindFilter)
    return rankAgentResourceOptions(scoped, query, 40)
  }, [catalog, kindFilter, query])

  const toggleResource = (id: string) => {
    setSelectedIds((prev) => (prev.includes(id) ? prev.filter((item) => item !== id) : [...prev, id]))
    setManualTargetKeys(null)
    setResult(null)
    setSubmitError("")
  }

  const toggleTarget = (key: string) => {
    const base = manualTargetKeys ?? activeTargetKeys
    const next = base.includes(key) ? base.filter((k) => k !== key) : [...base, key]
    setManualTargetKeys(next)
    setSubmitError("")
  }

  const handleDispatch = async () => {
    setSubmitError("")
    const cleanInstruction = instruction.trim()
    const cleanCommand = shellCommand.trim()
    if (activeTargets.length === 0) {
      setSubmitError("请至少选择一个在线目标 Agent。")
      return
    }
    if (mode === "chat") {
      if (!cleanInstruction && selectedResources.length === 0) {
        setSubmitError("请至少选择一个 @资源 或填写任务说明。")
        return
      }
      const chosen = activeTargets[0]
      const prompt = composeResourceTaskPrompt(
        selectedResources,
        cleanInstruction || "请先读取工作区 target.json 核对所引用资源的非秘密坐标，并汇报当前状态与建议操作。",
      )
      onDispatchToChat?.(chosen, prompt)
      onClose()
      return
    }

    if (!cleanInstruction && !cleanCommand && referencedSkills.length === 0) {
      setSubmitError("请填写 AI 任务说明、@一个 Skill，或提供只读 Shell 命令。")
      return
    }

    setSubmitting(true)
    try {
      const prompt = cleanInstruction || (selectedResources.length > 0 && !cleanCommand && referencedSkills.length === 0)
        ? composeResourceTaskPrompt(selectedResources, cleanInstruction || "请核对已引用资源的当前运行状态并输出结构化结论。")
        : ""
      const res = await triggerMonitorRun(session, {
        scope_mode: "targets",
        targets: activeTargets.map((t) => ({ cluster: t.cluster, instance: t.instance })),
        ...(referencedSkills.length > 0 ? { skills: referencedSkills } : {}),
        ...(prompt ? { prompt } : {}),
        ...(cleanCommand ? { command: cleanCommand } : {}),
      })
      setResult(res)
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "派发任务失败")
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!submitting) onClose()
      }}
      title="向 Agent 派发任务（@资源联动）"
      description="按 @资源 自动匹配归属在线 Agent 并附带非秘密坐标上下文；可单目标进入 AI 助手流式执行，或单/多目标派发至任务引擎留存执行报告。"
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
          刷新资源
        </Button>
      }
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-2">
          <span className="text-xs text-muted-foreground">
            已选 {selectedResources.length} 项 @资源 · 目标 {activeTargets.length} 台在线 Agent
            {referencedSkills.length > 0 ? ` · ${referencedSkills.length} 项 Skill` : ""}
          </span>
          <div className="flex items-center gap-2">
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
                在自动化中查看报告
              </Button>
            )}
            <Button type="button" size="sm" variant="ghost" disabled={submitting} onClick={onClose}>
              关闭
            </Button>
            <Button
              type="button"
              size="sm"
              variant="primary"
              disabled={submitting || activeTargets.length === 0}
              onClick={() => void handleDispatch()}
            >
              {mode === "chat" ? (
                <>
                  <Sparkles aria-hidden="true" className="size-3.5" />
                  发送到 AI 助手
                </>
              ) : (
                <>
                  <Send aria-hidden="true" className="size-3.5" />
                  {submitting ? "正在派发执行…" : `立即派发任务（${activeTargets.length} 台）`}
                </>
              )}
            </Button>
          </div>
        </div>
      }
    >
      <div className="space-y-4">
        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
              <AtSign aria-hidden="true" className="size-3.5 text-primary" />
              <span>1. 选择要 @ 的资源（仅传递非秘密坐标与凭据名）</span>
            </div>
            {selectedResources.length > 0 && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                onClick={() => {
                  setSelectedIds([])
                  setManualTargetKeys(null)
                }}
              >
                清空已选
              </Button>
            )}
          </div>

          {selectedResources.length > 0 && (
            <div className="flex flex-wrap gap-1.5 rounded-lg border border-border bg-muted/30 p-2">
              {selectedResources.map((item) => (
                <Badge key={item.id} variant="primary" className="flex max-w-full items-center gap-1 pr-1">
                  <span className="truncate">@{item.label}</span>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    icon
                    aria-label={`移除 ${item.label}`}
                    className="size-4 p-0"
                    onClick={() => toggleResource(item.id)}
                  >
                    <X aria-hidden="true" className="size-3" />
                  </Button>
                </Badge>
              ))}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-1.5">
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="搜索资源名、代码仓库、数据库、机器、业务系统、凭据或 Skill…"
              aria-label="搜索 @资源"
              className="min-w-48 flex-1"
            />
          </div>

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

          {loadError && <StatusBanner tone="error" compact>{loadError}</StatusBanner>}

          <div className="max-h-48 space-y-1 overflow-y-auto rounded-lg border border-border p-1.5">
            {loading && catalog.length === 0 ? (
              <div className="px-2 py-4 text-center text-xs text-muted-foreground">正在加载已授权资源目录…</div>
            ) : visibleResources.length === 0 ? (
              <div className="px-2 py-4 text-center text-xs text-muted-foreground">没有匹配的资源项</div>
            ) : (
              visibleResources.map((item) => {
                const checked = selectedIds.includes(item.id)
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

        <Separator />

        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-foreground">
              2. 执行目标 Agent（{manualTargetKeys === null ? "已按 @资源 自动匹配" : "已手工调整"}）
            </span>
            {manualTargetKeys !== null && (
              <Button type="button" size="sm" variant="ghost" onClick={() => setManualTargetKeys(null)}>
                恢复自动匹配
              </Button>
            )}
          </div>

          {inferredTargets.matchedOffline.length > 0 && (
            <StatusBanner tone="warning" compact>
              所引用资源关联的目标 {inferredTargets.matchedOffline.map((t) => `${t.cluster}/${t.instance}`).join("、")} 当前离线或未授权，无法直接执行。
            </StatusBanner>
          )}
          {inferredTargets.unboundResources.length > 0 && (
            <StatusBanner tone="info" compact>
              资源 {inferredTargets.unboundResources.map((r) => r.name).join("、")} 尚未绑定归属 Agent，将通过下方勾选的在线目标执行。
            </StatusBanner>
          )}

          <div className="flex flex-wrap gap-2">
            {onlineTargets.length === 0 ? (
              <span className="text-xs text-muted-foreground">当前没有在线目标 Agent</span>
            ) : (
              onlineTargets.map((t) => {
                const checked = activeTargetKeys.includes(t.key)
                return (
                  <label
                    key={t.key}
                    className={`inline-flex cursor-pointer items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs ${checked ? "border-primary/50 bg-primary/10 text-foreground" : "border-border bg-card text-muted-foreground hover:text-foreground"}`}
                  >
                    <Checkbox checked={checked} onChange={() => toggleTarget(t.key)} />
                    <span className="font-mono">{t.cluster}/{t.instance}</span>
                    {t.key === target.key && <Badge variant="primary">当前</Badge>}
                  </label>
                )
              })
            )}
          </div>
        </div>

        <Separator />

        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-foreground">3. 任务内容与派发方式</span>
            <SegmentedControl<DispatchMode>
              value={mode}
              onChange={(next) => {
                setMode(next)
                setSubmitError("")
              }}
              options={[
                { value: "run", label: "派发至任务引擎（支持多目标）" },
                { value: "chat", label: "AI 助手流式对话" },
              ]}
            />
          </div>

          {mode === "chat" && activeTargets.length > 1 && (
            <StatusBanner tone="info" compact>
              AI 助手流式对话面向单一目标，将发送至首个已选目标 <span className="font-mono">{activeTargets[0].cluster}/{activeTargets[0].instance}</span>；如需同时向 {activeTargets.length} 台 Agent 派发，请切换为「派发至任务引擎」。
            </StatusBanner>
          )}

          <label className="block space-y-1">
            <span className="text-xs text-muted-foreground">
              AI 任务说明（自动在顶部附带全部 @资源的非秘密坐标与凭据名）
            </span>
            <Textarea
              rows={3}
              value={instruction}
              onChange={(e) => setInstruction(e.target.value)}
              placeholder="例如：请核对所引用代码仓库与目标主机当前服务状态，列出异常项与建议操作（只读检查，不做变更）。"
            />
          </label>

          {mode === "run" && (
            <label className="block space-y-1">
              <span className="text-xs text-muted-foreground">可选 Shell 命令（与 AI 任务/Skill 组合派发，留空仅执行 AI 或已 @ 的 Skill）</span>
              <Input
                value={shellCommand}
                onChange={(e) => setShellCommand(e.target.value)}
                placeholder="例如：uptime && df -h"
                className="font-mono"
              />
            </label>
          )}
        </div>

        {submitError && <StatusBanner tone="error" compact>{submitError}</StatusBanner>}

        {result && (
          <div className="space-y-2 rounded-lg border border-border bg-muted/20 p-3">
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
                  <div key={`${item.cluster}/${item.instance}/${item.asset_id}/${item.id}`} className="rounded-md border border-border bg-card p-2 text-xs">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-foreground">{item.cluster}/{item.instance} · {item.asset_name || item.asset_id}</span>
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
