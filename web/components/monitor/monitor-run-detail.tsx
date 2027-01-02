"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import type { Session, Target } from "@/lib/core/client"
import { formatDateTime, formatDuration } from "@/lib/core/format"
import { humanizeAuditActor } from "@/lib/core/humanize-messages"
import { describeInspectionRunTitle } from "@/lib/monitor/inspection-run-groups"
import {
  ASSET_KIND_LABELS,
  COLLECTOR_METHOD_LABELS,
  STRATEGY_LABELS,
  TRIGGER_LABELS,
  buildRunReportCSV,
  describeMonitorStatus,
  fetchMonitorRunDetail,
  triggerMonitorRun,
  type MonitorRunDetailData,
  type MonitorRunItemRecord,
  type MonitorScheduleRecord,
} from "@/lib/monitor/monitor-engine"
import { toInspectionViewerProps } from "@/lib/monitor/monitor-metrics"
import {
  buildMonitorRunFollowUpPrompt,
  buildMonitorRunQuickPrompts,
  resolveMonitorRunFollowUpTarget,
  resolveMonitorRunSessionId,
  type AiFollowUpRequest,
} from "@/lib/console/console-navigation"
import { upsertVulnerability } from "@/lib/security/vulnerabilities"
import { buildFindingContextFromCheck, type ControlPlaneFindingContext } from "@/lib/console/control-plane-ai"
import type { PlatformSkillRecord } from "@/lib/extensions/skill-registry"
import { ControlPlaneAssistantSheet } from "../console/control-plane-assistant-sheet"
import { RefreshIcon } from "../shared/icons"
import { InspectionArtifactViewer } from "./inspection-artifact-viewer"
import { Markdown } from "../shared/markdown"
import { Badge, Button, Card, CardContent, Inline, Input, Select, Stack, StatusBanner } from "../ui"

const fmtStamp = (ms?: number) => formatDateTime(ms || undefined, { unit: "ms" })
const fmtDuration = (ms?: number) => formatDuration(ms)

function downloadText(filename: string, content: string, mime: string) {
  const url = URL.createObjectURL(new Blob([content], { type: mime }))
  const a = document.createElement("a")
  a.href = url
  a.download = filename
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function buildLegacyFallbackArtifact(item: MonitorRunItemRecord): Record<string, unknown> {
  const out: Record<string, unknown> = {
    asset_id: item.asset_id,
    asset_name: item.asset_name,
    asset_kind: item.asset_kind,
    strategy: item.strategy,
    status: item.status,
  }
  const m = item.metrics || {}
  if (m.cpu_percent != null) out.cpu_percent = m.cpu_percent
  if (m.memory_percent != null) out.memory_percent = m.memory_percent
  if (m.disk_percent != null) out.disk_percent = m.disk_percent
  if (m.disk_iops != null) out.disk_iops = m.disk_iops
  if (m.response_time_ms != null) out.response_time_ms = m.response_time_ms
  if (m.os_info) out.os_info = m.os_info
  if (m.kernel_info) out.kernel_info = m.kernel_info
  if (item.checks?.length) {
    out.checks = item.checks.map((c) => ({
      name: c.name,
      status: c.status,
      value: c.value || "—",
      threshold: c.threshold || "—",
      detail: c.detail || "—",
    }))
  }
  if (item.evidence && Object.keys(item.evidence).length > 0) {
    out.evidence = item.evidence
  }
  return out
}

const SEVERITY_RANK: Record<string, number> = {
  critical: 0,
  error: 0,
  failed: 0,
  warning: 1,
  offline: 2,
  skipped: 3,
  pass: 4,
  ok: 4,
  success: 4,
}

function itemSeverityRank(item: MonitorRunItemRecord): number {
  const base = SEVERITY_RANK[item.status] ?? 4
  if (base <= 1) return base
  let best = base
  for (const c of item.checks ?? []) {
    const r = SEVERITY_RANK[c.status] ?? 4
    if (r < best) best = r
  }
  return best
}

function isItemAnomalous(item: MonitorRunItemRecord): boolean {
  return itemSeverityRank(item) <= 2
}

interface AnomalyEntry {
  key: string
  item: MonitorRunItemRecord
  checkId?: string
  severity: "critical" | "warning" | "offline"
  title: string
  detail: string
  value?: string
  threshold?: string
}

function collectRunAnomalies(items: readonly MonitorRunItemRecord[]): AnomalyEntry[] {
  const entries: AnomalyEntry[] = []
  for (const item of items) {
    const badChecks = (item.checks ?? []).filter((c) =>
      ["critical", "error", "failed", "warning"].includes(c.status),
    )
    if (badChecks.length > 0) {
      for (const c of badChecks) {
        const isCrit = c.status === "critical" || c.status === "error" || c.status === "failed"
        entries.push({
          key: `${item.id}:${c.id || c.name}`,
          item,
          checkId: c.id || undefined,
          severity: isCrit ? "critical" : "warning",
          title: c.name || c.id || "检查项异常",
          detail: c.detail || item.reason || "",
          value: c.value,
          threshold: c.threshold,
        })
      }
      continue
    }
    if (["critical", "error", "failed", "warning", "offline"].includes(item.status)) {
      const severity: AnomalyEntry["severity"] =
        item.status === "offline"
          ? "offline"
          : item.status === "warning"
            ? "warning"
            : "critical"
      entries.push({
        key: `${item.id}:item`,
        item,
        severity,
        title: item.status === "offline" ? "目标 Agent 离线" : item.asset_name || item.asset_id || "执行异常",
        detail: item.reason || (item.status === "offline" ? "Agent 未连接 Gateway，本次跳过采集" : "请展开下方目标产物查看完整证据"),
      })
    }
  }
  entries.sort((a, b) => (SEVERITY_RANK[a.severity] ?? 9) - (SEVERITY_RANK[b.severity] ?? 9))
  return entries
}

function matchesStatusFilter(item: MonitorRunItemRecord, filter: string): boolean {
  if (!filter) return true
  if (filter === "anomalies") return isItemAnomalous(item)
  if (filter === "critical") {
    return (
      ["critical", "error", "failed"].includes(item.status) ||
      (item.checks ?? []).some((c) => ["critical", "error", "failed"].includes(c.status))
    )
  }
  if (filter === "warning") {
    return item.status === "warning" || (item.checks ?? []).some((c) => c.status === "warning")
  }
  return item.status === filter
}

export function MonitorRunDetailView({
  session,
  runId,
  skillBySlug,
  scheduleById,
  focusTarget,
  headingLabel = "执行报告与产物",
  backLabel = "返回执行记录",
  onBack,
  onSelectRun,
  onRunCreated,
  targets = [],
  onAskAiFollowUp,
}: {
  session: Session
  runId: string
  skillBySlug: ReadonlyMap<string, PlatformSkillRecord>
  scheduleById: ReadonlyMap<string, MonitorScheduleRecord>
  focusTarget?: Target | null
  headingLabel?: string
  backLabel?: string
  onBack: () => void
  onSelectRun: (nextRunId: string) => void
  onRunCreated?: () => void
  targets?: Target[]
  onAskAiFollowUp?: (request: AiFollowUpRequest) => void
}) {
  const [runDetail, setRunDetail] = useState<MonitorRunDetailData | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [itemStatusFilter, setItemStatusFilter] = useState("")
  const [itemStrategyFilter, setItemStrategyFilter] = useState("")
  const [showAllTargets, setShowAllTargets] = useState(false)
  const [userPinnedScope, setUserPinnedScope] = useState(false)
  const [revision, setRevision] = useState(0)
  const [disposalFinding, setDisposalFinding] = useState<ControlPlaneFindingContext | null>(null)
  const [followUpInput, setFollowUpInput] = useState("")

  const reload = useCallback(() => setRevision((v) => v + 1), [])

  useEffect(() => {
    setShowAllTargets(false)
    setUserPinnedScope(false)
    setItemStatusFilter("")
    setItemStrategyFilter("")
  }, [runId, focusTarget?.key])

  useEffect(() => {
    const ctrl = new AbortController()
    setLoading(true)
    setError("")
    fetchMonitorRunDetail(session, runId, ctrl.signal)
      .then((res) => {
        if (!ctrl.signal.aborted) {
          setRunDetail(res)
          setLoading(false)
        }
      })
      .catch((err) => {
        if (!ctrl.signal.aborted) {
          setError((err as Error)?.message || "无法加载执行产物")
          setLoading(false)
        }
      })
    return () => ctrl.abort()
  }, [session, runId, revision])

  const skillNameBySlug = useMemo(() => {
    const map = new Map<string, string>()
    for (const [slug, sk] of skillBySlug) map.set(slug, sk.name)
    return map
  }, [skillBySlug])

  const allAnomalies = useMemo(() => collectRunAnomalies(runDetail?.items ?? []), [runDetail])
  const anomalousItemCount = useMemo(
    () => (runDetail?.items ?? []).filter(isItemAnomalous).length,
    [runDetail],
  )

  const focusTargetItems = useMemo(() => {
    const items = runDetail?.items ?? []
    if (!focusTarget) return items
    return items.filter((it) => it.cluster === focusTarget.cluster && it.instance === focusTarget.instance)
  }, [runDetail, focusTarget])

  const hasOtherTargets = Boolean(
    focusTarget && runDetail && runDetail.items.length > focusTargetItems.length,
  )

  // 当整批执行存在严重/告警/离线项、而当前选中目标本身全部正常时，自动展开「全部目标」避免隐藏真实问题。
  useEffect(() => {
    if (userPinnedScope || !runDetail || !hasOtherTargets) return
    const focusHasAnomaly = focusTargetItems.some(isItemAnomalous)
    if (!focusHasAnomaly && anomalousItemCount > 0) {
      setShowAllTargets(true)
    }
  }, [userPinnedScope, runDetail, hasOtherTargets, focusTargetItems, anomalousItemCount])

  const scopeItems =
    focusTarget && hasOtherTargets && focusTargetItems.length > 0 && !showAllTargets
      ? focusTargetItems
      : (runDetail?.items ?? [])

  const filteredItems = useMemo(() => {
    return scopeItems
      .filter((it) => {
        if (!matchesStatusFilter(it, itemStatusFilter)) return false
        if (itemStrategyFilter && it.strategy !== itemStrategyFilter) return false
        return true
      })
      .sort((a, b) => itemSeverityRank(a) - itemSeverityRank(b))
  }, [scopeItems, itemStatusFilter, itemStrategyFilter])

  const jumpToItem = useCallback((itemId: number) => {
    setUserPinnedScope(true)
    setShowAllTargets(true)
    setItemStatusFilter("")
    setItemStrategyFilter("")
    setTimeout(() => {
      document.getElementById(`run-item-${itemId}`)?.scrollIntoView({ behavior: "smooth", block: "start" })
    }, 50)
  }, [])

  const applyKpiFilter = useCallback((nextFilter: string) => {
    setUserPinnedScope(true)
    setShowAllTargets(true)
    setItemStatusFilter((prev) => (prev === nextFilter ? "" : nextFilter))
  }, [])

  async function retestRun() {
    if (busy) return
    setBusy(true)
    setError("")
    setNotice("")
    try {
      const res = await triggerMonitorRun(session, { retest_run_id: runId })
      setNotice(`已完成异常项复检（#${res.run.id}）`)
      onRunCreated?.()
      onSelectRun(res.run.id)
    } catch (err) {
      setError((err as Error)?.message || "复检失败")
    } finally {
      setBusy(false)
    }
  }

  const run = runDetail?.run
  const st = describeMonitorStatus(run?.status || "running")
  const hasRetestable = (runDetail?.items ?? []).some((i) =>
    ["warning", "critical", "error", "offline"].includes(i.status),
  )

  return (
    <Stack gap={4}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" onClick={onBack}>
            {backLabel}
          </Button>
          <h2 className="text-base font-semibold text-foreground">
            {headingLabel} <span className="font-mono text-sm text-muted-foreground">#{runId}</span>
          </h2>
          {run && <Badge variant={st.variant}>{st.label}</Badge>}
        </div>
        <Inline gap={2} wrap>
          {hasRetestable && (
            <Button size="sm" variant="primary" disabled={busy} onClick={() => void retestRun()}>
              {busy ? "复检中…" : "复检异常项"}
            </Button>
          )}
          {runDetail && (
            <>
              <Button
                size="sm"
                onClick={() => downloadText(`run-${runId}.csv`, buildRunReportCSV(runDetail), "text/csv;charset=utf-8")}
              >
                导出 CSV
              </Button>
              <Button
                size="sm"
                onClick={() => downloadText(`run-${runId}.json`, JSON.stringify(runDetail, null, 2), "application/json")}
              >
                导出完整 JSON
              </Button>
            </>
          )}
          <Button size="sm" disabled={loading} onClick={reload}>
            <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} />
            刷新
          </Button>
        </Inline>
      </div>

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {notice && <StatusBanner tone="info">{notice}</StatusBanner>}

      {loading && !runDetail ? (
        <p role="status" className="py-8 text-sm text-muted-foreground">正在加载执行产物…</p>
      ) : runDetail && run ? (
        <>
          <Card>
            <CardContent className="space-y-3 p-4">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                <span>
                  任务：<strong className="text-foreground">{describeInspectionRunTitle(run, skillNameBySlug, scheduleById)}</strong>
                  {" · "}触发：{TRIGGER_LABELS[run.trigger_kind] || run.trigger_kind}
                  {" · "}执行人：{humanizeAuditActor(run.triggered_by)}
                </span>
                <span className="font-mono">
                  {fmtStamp(run.started_at_ms)} · 耗时 {fmtDuration(run.duration_ms)}
                </span>
              </div>

              {(run.skills?.length || run.prompt || run.command) && (
                <div className="space-y-2 border-t pt-2.5 text-xs">
                  {run.skills && run.skills.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-muted-foreground">关联能力包：</span>
                      {run.skills.map((slug) => (
                        <Badge key={slug} variant="primary">
                          {skillBySlug.get(slug)?.name || slug}
                        </Badge>
                      ))}
                    </div>
                  )}
                  {run.prompt && (
                    <div className="space-y-0.5">
                      <span className="text-muted-foreground">执行提示词：</span>
                      <p className="whitespace-pre-wrap text-foreground">{run.prompt}</p>
                    </div>
                  )}
                  {run.command && (
                    <div className="space-y-0.5">
                      <span className="text-muted-foreground">执行命令：</span>
                      <pre className="max-h-28 overflow-auto rounded-md bg-muted/35 px-2 py-1.5 font-mono text-2xs text-foreground">
                        {run.command}
                      </pre>
                    </div>
                  )}
                </div>
              )}

              {run.summary && <p className="text-sm font-medium text-foreground">{run.summary}</p>}
              {run.ai_analysis && (
                <div className="space-y-2 border-t pt-2.5 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-foreground">AI 批次理解与研判</span>
                      <Badge
                        variant={
                          run.ai_analysis.status === "completed"
                            ? run.ai_analysis.verdict_level === "incident"
                              ? "danger"
                              : run.ai_analysis.verdict_level === "attention"
                                ? "warning"
                                : "success"
                            : run.ai_analysis.status === "degraded"
                              ? "warning"
                              : "outline"
                        }
                      >
                        {run.ai_analysis.status === "completed"
                          ? run.ai_analysis.verdict_level === "incident"
                            ? "AI 研判：需处理"
                            : run.ai_analysis.verdict_level === "attention"
                              ? "AI 研判：建议关注"
                              : run.ai_analysis.verdict_level === "healthy"
                                ? "AI 研判：运行平稳"
                                : "已研判"
                          : run.ai_analysis.status === "degraded"
                            ? "研判降级"
                            : "已跳过"}
                      </Badge>
                      {run.ai_analysis.model && (
                        <span className="font-mono text-2xs text-muted-foreground">{run.ai_analysis.model}</span>
                      )}
                    </div>
                    {typeof run.ai_analysis.duration_ms === "number" && (
                      <span className="font-mono text-2xs text-muted-foreground">
                        耗时 {fmtDuration(run.ai_analysis.duration_ms)}
                      </span>
                    )}
                  </div>
                  {run.ai_analysis.status === "completed" && run.ai_analysis.headline && (
                    <p className="font-medium text-foreground">{run.ai_analysis.headline}</p>
                  )}
                  {run.ai_analysis.status === "completed" &&
                    Array.isArray(run.ai_analysis.actionable_items) &&
                    run.ai_analysis.actionable_items.length > 0 && (
                      <div className="space-y-1.5 border-t border-border/50 pt-2">
                        <div className="font-medium text-foreground">
                          AI 确认待处理项（{run.ai_analysis.actionable_items.length}）
                        </div>
                        {run.ai_analysis.actionable_items.map((act, idx) => (
                          <div key={`ai-act-${idx}`} className="flex flex-wrap items-baseline gap-1.5 text-xs">
                            <Badge variant={act.severity === "incident" ? "danger" : "warning"}>
                              {act.severity === "incident" ? "需处理" : "关注"}
                            </Badge>
                            {act.asset && <span className="font-mono font-medium text-foreground">{act.asset}</span>}
                            <span className="font-medium text-foreground">{act.title}</span>
                            {act.detail && <span className="text-muted-foreground">· {act.detail}</span>}
                            {act.recommendation && (
                              <span className="text-muted-foreground">（建议：{act.recommendation}）</span>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  {run.ai_analysis.status === "completed" &&
                    Array.isArray(run.ai_analysis.explained_normal) &&
                    run.ai_analysis.explained_normal.length > 0 && (
                      <div className="space-y-1 border-t border-border/50 pt-2">
                        <div className="font-medium text-muted-foreground">
                          AI 已识别为常态/基线（自动静音，{run.ai_analysis.explained_normal.length} 项）
                        </div>
                        {run.ai_analysis.explained_normal.map((ex, idx) => (
                          <div key={`ai-exp-${idx}`} className="flex flex-wrap items-baseline gap-1.5 text-xs text-muted-foreground">
                            <Badge variant="outline">
                              {ex.classification === "baseline" ? "基线" : "已知常态"}
                            </Badge>
                            {ex.asset && <span className="font-mono text-foreground">{ex.asset}</span>}
                            <span className="text-foreground">{ex.title}</span>
                            {ex.reason && <span>— {ex.reason}</span>}
                          </div>
                        ))}
                      </div>
                    )}
                  {run.ai_analysis.status === "completed" &&
                    Array.isArray(run.ai_analysis.coverage_notes) &&
                    run.ai_analysis.coverage_notes.length > 0 && (
                      <div className="text-2xs text-muted-foreground">
                        覆盖说明：{run.ai_analysis.coverage_notes.join("；")}
                      </div>
                    )}
                  {run.ai_analysis.status === "completed" && run.ai_analysis.summary ? (
                    <Markdown content={run.ai_analysis.summary} variant="compact" allowImages={false} />
                  ) : (
                    <p className="text-muted-foreground">
                      {run.ai_analysis.error
                        ? `Stage 1 原始采集已完整落盘，批次 AI 研判暂不可用（${run.ai_analysis.error}）。`
                        : "本轮未执行批次 AI 研判。"}
                    </p>
                  )}
                </div>
              )}
              {onAskAiFollowUp && (() => {
                const skillLabels = (run.skills ?? []).map((slug) => skillBySlug.get(slug)?.name || slug)
                const runTitle = describeInspectionRunTitle(run, skillNameBySlug, scheduleById)
                const quickPrompts = buildMonitorRunQuickPrompts(run, skillLabels)
                const followUpTarget = resolveMonitorRunFollowUpTarget(run, runDetail.items, targets, focusTarget)
                const followUpSessionId = resolveMonitorRunSessionId(run)
                const submitFollowUp = (question: string, autoSend = true) => {
                  const trimmed = question.trim()
                  if (!trimmed) return
                  onAskAiFollowUp({
                    target: followUpTarget,
                    dedicatedSessionId: followUpSessionId,
                    autoSend,
                    origin: { view: "tasks", sub: "runs", runId, label: `返回执行报告 #${runId}` },
                    prompt: buildMonitorRunFollowUpPrompt({
                      run,
                      items: runDetail.items,
                      question: trimmed,
                      runTitle,
                      skillLabels,
                    }),
                  })
                  setFollowUpInput("")
                }
                return (
                  <div className="space-y-2 border-t pt-3">
                    <form
                      className="flex flex-wrap items-center gap-2"
                      onSubmit={(e) => {
                        e.preventDefault()
                        submitFollowUp(followUpInput, true)
                      }}
                    >
                      <Input
                        scale="sm"
                        className="min-w-56 flex-1"
                        value={followUpInput}
                        onChange={(e) => setFollowUpInput(e.target.value)}
                        placeholder="针对本次巡检继续追问 AI，例如：排查异常站点 503 的反代与源站日志…"
                        aria-label="针对本次巡检继续追问 AI"
                      />
                      <Button
                        type="submit"
                        size="sm"
                        variant="primary"
                        disabled={!followUpInput.trim()}
                      >
                        追问 AI
                      </Button>
                    </form>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-2xs text-muted-foreground">快捷追问：</span>
                      {quickPrompts.map((qp) => (
                        <Button
                          key={qp.id}
                          type="button"
                          size="sm"
                          variant="ghost"
                          onClick={() => submitFollowUp(qp.prompt, true)}
                        >
                          {qp.label}
                        </Button>
                      ))}
                    </div>
                  </div>
                )
              })()}
              <Inline gap={2} wrap>
                <button
                  type="button"
                  onClick={() => applyKpiFilter("")}
                  className={`min-w-28 flex-1 cursor-pointer rounded-md p-2.5 text-left transition-colors ${
                    itemStatusFilter === "" ? "bg-muted/40 ring-1 ring-inset ring-primary/40" : "bg-muted/25 hover:bg-muted/40"
                  }`}
                >
                  <div className="text-2xs text-muted-foreground">目标 / 产物数</div>
                  <div className="font-mono text-base font-semibold">{run.total_targets} / {run.total_assets}</div>
                </button>
                <button
                  type="button"
                  onClick={() => applyKpiFilter("pass")}
                  className={`min-w-28 flex-1 cursor-pointer rounded-md p-2.5 text-left transition-colors ${
                    itemStatusFilter === "pass" ? "bg-muted/40 ring-1 ring-inset ring-primary/40" : "bg-muted/25 hover:bg-muted/40"
                  }`}
                >
                  <div className="text-2xs text-muted-foreground">通过</div>
                  <div className="font-mono text-base font-semibold text-success">{run.passed_checks}</div>
                </button>
                <button
                  type="button"
                  onClick={() => applyKpiFilter("warning")}
                  className={`min-w-28 flex-1 cursor-pointer rounded-md p-2.5 text-left transition-colors ${
                    itemStatusFilter === "warning" ? "bg-muted/40 ring-1 ring-inset ring-warning/60" : "bg-muted/25 hover:bg-muted/40"
                  }`}
                >
                  <div className="text-2xs text-muted-foreground">告警（点击筛选）</div>
                  <div className="font-mono text-base font-semibold text-warning">{run.warning_checks}</div>
                </button>
                <button
                  type="button"
                  onClick={() => applyKpiFilter("critical")}
                  className={`min-w-28 flex-1 cursor-pointer rounded-md p-2.5 text-left transition-colors ${
                    itemStatusFilter === "critical" ? "bg-muted/40 ring-1 ring-inset ring-destructive/60" : "bg-muted/25 hover:bg-muted/40"
                  }`}
                >
                  <div className="text-2xs text-muted-foreground">严重 / 失败（点击筛选）</div>
                  <div className="font-mono text-base font-semibold text-destructive">{run.failed_checks}</div>
                </button>
                <button
                  type="button"
                  onClick={() => applyKpiFilter("offline")}
                  className={`min-w-28 flex-1 cursor-pointer rounded-md p-2.5 text-left transition-colors ${
                    itemStatusFilter === "offline" ? "bg-muted/40 ring-1 ring-inset ring-primary/40" : "bg-muted/25 hover:bg-muted/40"
                  }`}
                >
                  <div className="text-2xs text-muted-foreground">离线 / 跳过（点击筛选）</div>
                  <div className="font-mono text-base font-semibold">{run.offline_targets} / {run.skipped_checks}</div>
                </button>
              </Inline>
            </CardContent>
          </Card>

          {allAnomalies.length > 0 && (
            <Card>
              <CardContent className="space-y-2.5 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="text-sm font-semibold text-foreground">异常问题速览</h3>
                    <Badge variant="danger">{allAnomalies.filter((a) => a.severity === "critical").length} 严重</Badge>
                    {allAnomalies.some((a) => a.severity === "warning") && (
                      <Badge variant="warning">{allAnomalies.filter((a) => a.severity === "warning").length} 告警</Badge>
                    )}
                    {allAnomalies.some((a) => a.severity === "offline") && (
                      <Badge variant="default">{allAnomalies.filter((a) => a.severity === "offline").length} 离线</Badge>
                    )}
                  </div>
                  <Button
                    size="sm"
                    variant={itemStatusFilter === "anomalies" ? "primary" : "outline"}
                    onClick={() => applyKpiFilter("anomalies")}
                  >
                    {itemStatusFilter === "anomalies" ? "显示全部产物" : `仅看异常目标 (${anomalousItemCount})`}
                  </Button>
                </div>
                <div className="divide-y">
                  {allAnomalies.map((entry) => (
                    <div key={entry.key} className="flex flex-wrap items-start justify-between gap-2 py-2 text-xs">
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge
                            variant={
                              entry.severity === "critical"
                                ? "danger"
                                : entry.severity === "warning"
                                  ? "warning"
                                  : "default"
                            }
                          >
                            {entry.severity === "critical" ? "严重" : entry.severity === "warning" ? "告警" : "离线"}
                          </Badge>
                          <span className="font-mono font-medium text-foreground">
                            {entry.item.cluster}/{entry.item.instance}
                          </span>
                          <span className="font-medium text-foreground">{entry.title}</span>
                          {entry.value && (
                            <span className="font-mono text-2xs text-muted-foreground">
                              实测 {entry.value}{entry.threshold ? `（阈值 ${entry.threshold}）` : ""}
                            </span>
                          )}
                        </div>
                        {entry.detail && (
                          <p className="whitespace-pre-wrap text-muted-foreground">{entry.detail}</p>
                        )}
                      </div>
                      <div className="flex shrink-0 items-center gap-1">
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() =>
                            setDisposalFinding(
                              buildFindingContextFromCheck({
                                source: "inspection_check",
                                runId,
                                skillSlug: entry.item.strategy.startsWith("skill:")
                                  ? entry.item.strategy.slice(6)
                                  : undefined,
                                cluster: entry.item.cluster,
                                instance: entry.item.instance,
                                checkId: entry.checkId,
                                checkName: entry.title,
                                status: entry.severity,
                                detail: entry.detail,
                              }),
                            )
                          }
                        >
                          AI 排查与处置
                        </Button>
                        {onAskAiFollowUp && (
                          <Button
                            size="sm"
                            variant="ghost"
                            onClick={() => {
                              const target = resolveMonitorRunFollowUpTarget(run, [entry.item], targets, focusTarget)
                              const skillLabels = (run.skills ?? []).map((slug) => skillBySlug.get(slug)?.name || slug)
                              const runTitle = describeInspectionRunTitle(run, skillNameBySlug, scheduleById)
                              onAskAiFollowUp({
                                target,
                                dedicatedSessionId: resolveMonitorRunSessionId(run),
                                autoSend: false,
                                origin: { view: "tasks", sub: "runs", runId, label: `返回执行报告 #${runId}` },
                                prompt: buildMonitorRunFollowUpPrompt({
                                  run,
                                  items: [entry.item],
                                  runTitle,
                                  skillLabels,
                                  question: `请针对巡检异常项「${entry.title}」（目标 ${entry.item.cluster}/${entry.item.instance}，资产 ${entry.item.asset_name || entry.item.asset_id}，级别 ${entry.severity}${entry.detail ? `，详情：${entry.detail}` : ""}）做进一步只读排查，定位根因并给出修复建议。`,
                                }),
                              })
                            }}
                          >
                            追问 AI
                          </Button>
                        )}
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => {
                            const sev = entry.severity === "critical" ? "high" : "medium"
                            void upsertVulnerability(
                              session,
                              {
                                title: `${entry.item.asset_name || entry.item.asset_id} · ${entry.title}`,
                                severity: sev,
                                status: "open",
                                asset_name: entry.item.asset_name || entry.item.asset_id || `${entry.item.cluster}/${entry.item.instance}`,
                                asset_kind: entry.item.asset_kind || "other",
                                summary: entry.detail || entry.title,
                                source_type: "internal_scan",
                                source_report: `执行报告 #${runId}`,
                                cluster: entry.item.cluster,
                                instance: entry.item.instance,
                              },
                              { action: "promoted_from_run", note: `从执行报告 #${runId} 转入漏洞管理` },
                            )
                              .then(() => setNotice(`已将「${entry.title}」转入安全中心漏洞管理`))
                              .catch((err: unknown) => setError(err instanceof Error ? err.message : String(err)))
                          }}
                        >
                          转入漏洞管理
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => jumpToItem(entry.item.id)}
                        >
                          定位产物
                        </Button>
                      </div>
                    </div>
                  ))}
                </div>
              </CardContent>
            </Card>
          )}

          {(hasOtherTargets || scopeItems.length > 1 || anomalousItemCount > 0) && (
            <div className="flex flex-wrap items-center gap-2">
              {hasOtherTargets && focusTarget && focusTargetItems.length > 0 && (
                <div className="flex items-center gap-1.5" role="group" aria-label="产物目标筛选">
                  <button
                    type="button"
                    aria-pressed={!showAllTargets}
                    onClick={() => {
                      setUserPinnedScope(true)
                      setShowAllTargets(false)
                    }}
                    className={`rounded-md border px-2.5 py-1 text-xs transition-colors ${
                      !showAllTargets
                        ? "border-primary/60 bg-primary/15 font-medium text-primary"
                        : "border-border bg-card text-muted-foreground hover:bg-muted/50 hover:text-foreground"
                    }`}
                  >
                    仅当前目标 ({focusTargetItems.length})
                  </button>
                  <button
                    type="button"
                    aria-pressed={showAllTargets}
                    onClick={() => {
                      setUserPinnedScope(true)
                      setShowAllTargets(true)
                    }}
                    className={`rounded-md border px-2.5 py-1 text-xs transition-colors ${
                      showAllTargets
                        ? "border-primary/60 bg-primary/15 font-medium text-primary"
                        : "border-border bg-card text-muted-foreground hover:bg-muted/50 hover:text-foreground"
                    }`}
                  >
                    全部目标 ({runDetail.items.length})
                  </button>
                </div>
              )}
              {(scopeItems.length > 1 || itemStatusFilter !== "") && (
                <>
                  <Select scale="sm" className="w-36" value={itemStatusFilter} onChange={(e) => setItemStatusFilter(e.target.value)}>
                    <option value="">全部状态</option>
                    <option value="anomalies">全部异常（严重/告警/离线）</option>
                    <option value="critical">严重 / 失败</option>
                    <option value="warning">告警</option>
                    <option value="offline">离线</option>
                    <option value="error">错误</option>
                    <option value="pass">正常</option>
                    <option value="skipped">跳过</option>
                  </Select>
                  <Select scale="sm" className="w-52" value={itemStrategyFilter} onChange={(e) => setItemStrategyFilter(e.target.value)}>
                    <option value="">全部来源 / 能力包</option>
                    {Array.from(new Set(scopeItems.map((i) => i.strategy))).map((k) => (
                      <option key={k} value={k}>
                        {k.startsWith("skill:") ? `能力包：${k.slice(6)}` : STRATEGY_LABELS[k] || k}
                      </option>
                    ))}
                  </Select>
                </>
              )}
              <span className="text-xs text-muted-foreground">
                显示 {filteredItems.length} / {runDetail.items.length} 份目标产物
              </span>
            </div>
          )}

          <Stack gap={3}>
            {filteredItems.length === 0 ? (
              <Card>
                <CardContent className="flex flex-col items-center gap-2 py-8 text-center">
                  <p className="text-sm text-muted-foreground">没有符合当前筛选条件的巡检明细。</p>
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => {
                      setItemStatusFilter("")
                      setItemStrategyFilter("")
                      setShowAllTargets(true)
                    }}
                  >
                    重置筛选
                  </Button>
                </CardContent>
              </Card>
            ) : filteredItems.map((it) => {
              const itSt = describeMonitorStatus(it.status)
              const drivenSkillSlug = it.strategy.startsWith("skill:")
                ? it.strategy.slice(6)
                : typeof it.evidence?.skill_slug === "string"
                  ? it.evidence.skill_slug
                  : ""
              const hasNativeArtifact = Boolean(
                it.artifact_json !== undefined ||
                  (it.artifact_markdown && it.artifact_markdown.trim()) ||
                  (it.raw_output && it.raw_output.trim()),
              )
              const effectiveJson = hasNativeArtifact ? it.artifact_json : buildLegacyFallbackArtifact(it)
              const effectiveFormat = hasNativeArtifact ? it.artifact_format : "json"

              return (
                <Card key={it.id} id={`run-item-${it.id}`}>
                  <CardContent className="space-y-3 p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge variant={itSt.variant}>{itSt.label}</Badge>
                        <strong className="text-sm text-foreground">{it.asset_name || it.asset_id}</strong>
                        <span className="font-mono text-xs text-muted-foreground">{it.cluster}/{it.instance}</span>
                        {drivenSkillSlug && (
                          <Badge variant="primary" title={`能力包：${drivenSkillSlug}`}>
                            {skillBySlug.get(drivenSkillSlug)?.name || drivenSkillSlug}
                          </Badge>
                        )}
                        <Badge variant="outline">{COLLECTOR_METHOD_LABELS[it.collector_method] || it.collector_method}</Badge>
                        <Badge variant="outline">{ASSET_KIND_LABELS[it.asset_kind] || it.asset_kind}</Badge>
                      </div>
                      <span className="font-mono text-2xs text-muted-foreground">
                        耗时 {fmtDuration(it.duration_ms)}{it.reason ? ` · ${it.reason}` : ""}
                      </span>
                    </div>

                    <InspectionArtifactViewer
                      embedded
                      format={effectiveFormat}
                      markdown={it.artifact_markdown}
                      jsonData={effectiveJson}
                      rawOutput={it.raw_output}
                      filePrefix={`${runId}-${it.cluster}-${it.instance}-${it.asset_id}`}
                      {...toInspectionViewerProps(it, session, drivenSkillSlug)}
                    />
                  </CardContent>
                </Card>
              )
            })}
          </Stack>
        </>
      ) : null}
      <ControlPlaneAssistantSheet
        open={Boolean(disposalFinding)}
        onOpenChange={(open) => {
          if (!open) setDisposalFinding(null)
        }}
        finding={disposalFinding}
        onMutated={(receipt) => {
          setNotice(receipt.summary + (receipt.verified ? "（已回读确认）" : ""))
          onRunCreated?.()
        }}
      />
    </Stack>
  )
}
