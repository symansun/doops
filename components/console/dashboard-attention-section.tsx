"use client"

import { useEffect, useMemo, useState } from "react"
import { AlertTriangle, BellOff, CheckCircle2 } from "lucide-react"
import {
  acknowledgeAlert,
  createAlertSilence,
  deleteAlertSilence,
  fetchAlertGovernance,
  findAlertAck,
  formatSilenceRemaining,
  formatSilenceScope,
  matchAlertSilence,
  parseTargetKeyScope,
  SILENCE_DURATION_PRESETS,
  unacknowledgeAlert,
  type AlertGovernanceSnapshot,
} from "@/lib/monitor/alert-governance"
import type { SystemFocus } from "../assets/asset-inventory-panel"
import type { BusinessSystemRecord } from "@/lib/assets/assets"
import { buildWebsiteHealth } from "@/lib/assets/website-health"
import type { Session, Target } from "@/lib/core/client"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
import type { ConsoleNavEntry } from "@/lib/console/console-views"
import {
  buildAttentionFollowUp,
  findAlertWebsite,
  groupRunAnomalies,
  summarizeRunAnomalies,
  type DashboardAttentionItem,
  type RunAnomalySummary,
} from "@/lib/console/dashboard-summary"
import { fetchMonitorRunDetail } from "@/lib/monitor/monitor-engine"
import type { SecurityHeadlineBrief } from "@/lib/security/security-brief"
import { SEVERITY_LABELS } from "@/lib/security/security-center"
import { ChevronRightIcon } from "../shared/icons"
import { Badge, Button, Input, Modal, Select, Stack } from "../ui"

const DEFAULT_VISIBLE_ALERTS = 3

interface DashboardRunSummary extends RunAnomalySummary {
  byTarget: ReturnType<typeof groupRunAnomalies>
  probeFor: ReturnType<typeof buildWebsiteHealth>
}

function AttentionFollowUp({
  item, summary, targets, systems, onOpenSystem, automationEnabled, onAsk,
}: {
  item: DashboardAttentionItem
  summary?: DashboardRunSummary | null
  targets: Target[]
  systems: BusinessSystemRecord[]
  onOpenSystem?: (focus: SystemFocus) => void
  automationEnabled: boolean
  onAsk: (request: AiFollowUpRequest) => void
}) {
  const [selected, setSelected] = useState("")
  if (item.kind === "offline_target") return null
  if (item.kind === "failed_run" && !summary) {
    return <span className="text-xs text-muted-foreground">{summary === null ? "报告读取失败" : "读取异常明细…"}</span>
  }

  const candidates = summary
    ? targets.filter((t) => t.status !== "offline" && summary.byTarget.has(t.key))
    : []
  const multiple = summary && summary.byTarget.size > 1
  const target = summary ? (multiple ? candidates.find((t) => t.key === selected) : candidates[0]) : item.target
  if (summary && !candidates.length) return <span className="text-xs text-muted-foreground">无可用的异常目标</span>
  if (!summary && !item.target) return null
  const focus = onOpenSystem && target && summary && findAlertWebsite(systems, target, summary.probeFor)
  return (
    <>
      {multiple && (
        <Select scale="sm" aria-label="选择排查目标" className="w-44 max-w-full" value={selected} onChange={(e) => setSelected(e.target.value)}>
          <option value="">选择排查目标</option>
          {candidates.map((t) => <option key={t.key} value={t.key}>{t.key}</option>)}
        </Select>
      )}
      {focus && onOpenSystem && <Button size="sm" variant="ghost" onClick={() => onOpenSystem(focus)}>定位业务</Button>}
      <Button size="sm" variant="ghost" disabled={!target}
        onClick={() => target && onAsk(buildAttentionFollowUp(item, target, automationEnabled, summary?.byTarget.get(target.key)))}>
        AI 排查
      </Button>
    </>
  )
}

export function AttentionSection({
  session,
  items,
  total,
  securityItems = [],
  securityCriticalCount = 0,
  isAdmin,
  inspectionEnabled,
  automationEnabled,
  onOpenDestination,
  targets,
  systems,
  onOpenSystem,
  onAskAiFollowUp,
  onOpenInspectionRun,
}: {
  session: Session
  items: DashboardAttentionItem[]
  total: number
  securityItems?: SecurityHeadlineBrief["topItems"]
  securityCriticalCount?: number
  isAdmin: boolean
  inspectionEnabled: boolean
  automationEnabled: boolean
  onOpenDestination?: (dest: ConsoleNavEntry["destination"]) => void
  targets: Target[]
  systems: BusinessSystemRecord[]
  onOpenSystem?: (focus: SystemFocus) => void
  onAskAiFollowUp: (request: AiFollowUpRequest) => void
  onOpenInspectionRun?: (runId: string) => void
}) {
  const [expanded, setExpanded] = useState(false)
  const [runAnomalies, setRunAnomalies] = useState<Record<string, DashboardRunSummary | null>>({})
  const [governance, setGovernance] = useState<AlertGovernanceSnapshot | null>(null)
  const [govBusyKey, setGovBusyKey] = useState("")
  const [govError, setGovError] = useState("")
  const [silenceDraft, setSilenceDraft] = useState<{
    label: string
    cluster?: string
    instance?: string
    assetId?: string
    durationMins: number
    reason: string
  } | null>(null)
  const hasCritical = items.some((i) => i.severity === "critical") || securityCriticalCount > 0
  const displayed = useMemo(() => expanded ? items : items.slice(0, DEFAULT_VISIBLE_ALERTS), [expanded, items])
  const hiddenCount = Math.max(0, items.length - displayed.length)

  useEffect(() => {
    const ctrl = new AbortController()
    void fetchAlertGovernance(session, ctrl.signal)
      .then((snap) => {
        if (!ctrl.signal.aborted) setGovernance(snap)
      })
      .catch(() => {
        // 告警治理状态为增强能力，加载失败不阻断异常列表展示
      })
    return () => ctrl.abort()
  }, [session])

  async function handleToggleAck(
    item: DashboardAttentionItem,
    acked: boolean,
    scope?: { cluster?: string; instance?: string },
  ) {
    setGovBusyKey(`ack:${item.id}`)
    setGovError("")
    try {
      const snap = acked
        ? await unacknowledgeAlert(session, item.id, scope)
        : await acknowledgeAlert(session, item.id, `${item.title} 已认领排查`, 1440, scope)
      setGovernance(snap)
    } catch (err) {
      setGovError(err instanceof Error ? err.message : "更新认领状态失败")
    } finally {
      setGovBusyKey("")
    }
  }

  async function handleSubmitSilence() {
    if (!silenceDraft) return
    const reason = silenceDraft.reason.trim()
    if (!reason) {
      setGovError("请填写静默维护原因")
      return
    }
    setGovBusyKey("silence:submit")
    setGovError("")
    try {
      const snap = await createAlertSilence(session, {
        cluster: silenceDraft.cluster,
        instance: silenceDraft.instance,
        asset_id: silenceDraft.assetId,
        duration_mins: silenceDraft.durationMins,
        reason,
      })
      setGovernance(snap)
      setSilenceDraft(null)
    } catch (err) {
      setGovError(err instanceof Error ? err.message : "创建维护静默失败")
    } finally {
      setGovBusyKey("")
    }
  }

  async function handleDeleteSilence(id: string) {
    setGovBusyKey(`del:${id}`)
    setGovError("")
    try {
      const snap = await deleteAlertSilence(session, id)
      setGovernance(snap)
    } catch (err) {
      setGovError(err instanceof Error ? err.message : "取消静默失败")
    } finally {
      setGovBusyKey("")
    }
  }

  const visibleFailedRunIds = useMemo(
    () =>
      Array.from(
        new Set(
          displayed
            .filter((i) => i.kind === "failed_run" && i.runId)
            .map((i) => i.runId!),
        ),
      ),
    [displayed],
  )

  // 按需拉取当前展示的失败巡检批次详情，直接告诉用户具体是哪台节点、哪个检查项异常。
  useEffect(() => {
    const missing = visibleFailedRunIds.filter((id) => !Object.hasOwn(runAnomalies, id))
    if (missing.length === 0) return
    const ctrl = new AbortController()
    void Promise.allSettled(
      missing.map(async (runId) => {
        const detail = await fetchMonitorRunDetail(session, runId, ctrl.signal)
        if (detail.run?.id !== runId || detail.items?.some((row) => row.run_id && row.run_id !== runId)) {
          throw new Error("巡检明细与当前报告不匹配")
        }
        return {
          ...summarizeRunAnomalies(detail.items ?? [], 3, detail.run.ai_analysis),
          byTarget: groupRunAnomalies(detail.items ?? []),
          probeFor: buildWebsiteHealth([detail]),
        }
      }),
    ).then((results) => {
      if (ctrl.signal.aborted) return
      const next = Object.fromEntries(results.map((r, i) => [missing[i], r.status === "fulfilled" ? r.value : null]))
      setRunAnomalies((prev) => ({ ...prev, ...next }))
    })
    return () => ctrl.abort()
  }, [session, visibleFailedRunIds, runAnomalies])

  return (
    <section
      aria-label="待处理异常"
      className={`mb-4 rounded-xl border p-3 ${
        hasCritical ? "border-destructive/40 bg-destructive/5" : "border-warning/40 bg-warning/5"
      }`}
    >
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <AlertTriangle
            size={15}
            aria-hidden="true"
            className={hasCritical ? "text-destructive" : "text-warning"}
          />
          <h2 className="text-sm font-semibold text-foreground">待处理异常</h2>
          <Badge variant={hasCritical ? "danger" : "warning"}>{total} 项</Badge>
          {governance && governance.silences.length > 0 && (
            <Badge variant="outline">
              <BellOff size={11} className="mr-1" />
              {governance.silences.length} 个维护静默生效中
            </Badge>
          )}
        </div>
        <div className="flex items-center gap-2">
          {isAdmin && (
            <Button
              size="sm"
              variant="ghost"
              onClick={() =>
                setSilenceDraft({
                  label: "全局维护窗口",
                  durationMins: 120,
                  reason: "",
                })
              }
            >
              <BellOff size={13} className="mr-1" />
              维护静默
            </Button>
          )}
          {items.length > DEFAULT_VISIBLE_ALERTS && (
            <Button size="sm" variant="ghost" onClick={() => setExpanded((v) => !v)}>
              {expanded ? "收起" : `展开其余 ${hiddenCount} 项`}
            </Button>
          )}
          {inspectionEnabled && onOpenDestination && (
            <Button
              size="sm"
              variant="ghost"
              onClick={() => onOpenDestination({ view: "observability", area: "monitor", monitorSub: isAdmin ? "fleet" : "target" })}
            >
              {isAdmin ? "全部监控" : "资源监控"}
              <ChevronRightIcon width={13} height={13} />
            </Button>
          )}
        </div>
      </div>
      {govError && (
        <div className="mb-2 text-xs text-destructive" role="alert">
          {govError}
        </div>
      )}
      {governance && governance.silences.length > 0 && (
        <div className="mb-2 flex flex-wrap items-center gap-2 rounded-lg bg-muted/40 px-2.5 py-1.5 text-2xs text-muted-foreground">
          {governance.silences.map((s) => (
            <span key={s.id} className="inline-flex items-center gap-1.5">
              <BellOff size={11} className="text-foreground/70" />
              <span className="font-medium text-foreground">{formatSilenceScope(s)}</span>
              <span>· {s.reason}</span>
              <span>({formatSilenceRemaining(s.ends_at_ms)})</span>
              <Button
                size="sm"
                variant="ghost"
                disabled={govBusyKey === `del:${s.id}`}
                onClick={() => void handleDeleteSilence(s.id)}
              >
                解除
              </Button>
            </span>
          ))}
        </div>
      )}
      <div className="divide-y divide-border/50">
        {securityItems.map((sec) => (
          <div key={`sec:${sec.uid}`} className="py-2 first:pt-0 last:pb-0">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-xs">
                <Badge variant="danger">安全 · {SEVERITY_LABELS[sec.severity]}</Badge>
                {sec.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
                {sec.externalExposed && <Badge variant="warning">外网可见</Badge>}
                <span className="truncate font-medium text-foreground">{sec.title}</span>
                <span className="min-w-0 truncate font-mono text-muted-foreground" title={sec.asset}>
                  {sec.asset}
                </span>
              </div>
              {onOpenDestination && (
                <div className="flex shrink-0 items-center gap-1">
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => onOpenDestination({ view: "security", area: "overview" })}
                  >
                    前往安全中心
                    <ChevronRightIcon width={13} height={13} />
                  </Button>
                </div>
              )}
            </div>
          </div>
        ))}
        {displayed.map((item) => {
          const runSummary = item.kind === "failed_run" && item.runId ? runAnomalies[item.runId] : undefined
          const inferredTargetKey = item.targetKey || (runSummary?.byTarget.size === 1 ? runSummary.byTarget.keys().next().value : undefined)
          const targetScope = parseTargetKeyScope(inferredTargetKey)
          const ackScope = targetScope.cluster && targetScope.instance ? targetScope : undefined
          const ack = governance ? findAlertAck(governance.acks, item.id, Date.now(), ackScope) : undefined
          const canAck = isAdmin || (ackScope && (item.kind === "offline_target" || targets.some((t) => t.key === inferredTargetKey)))
          const silenced = governance ? matchAlertSilence(governance.silences, targetScope) : undefined
          return (
            <div key={item.id} className="space-y-1 py-2 first:pt-0 last:pb-0">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-xs">
                  <Badge
                    variant={
                      item.severity === "critical"
                        ? "danger"
                        : item.severity === "warning"
                          ? "warning"
                          : "default"
                    }
                  >
                    {item.severity === "critical" ? "严重" : item.severity === "warning" ? "告警" : "离线"}
                  </Badge>
                  {ack && (
                    <Badge variant="success" title={ack.note || undefined}>
                      <CheckCircle2 size={11} className="mr-1" />
                      已认领 · {ack.acked_by}
                    </Badge>
                  )}
                  {silenced && (
                    <Badge variant="outline" title={`${silenced.reason} (${formatSilenceRemaining(silenced.ends_at_ms)})`}>
                      <BellOff size={11} className="mr-1" />
                      已静默
                    </Badge>
                  )}
                  <span className="truncate font-mono font-medium text-foreground">{item.title}</span>
                  <span className="min-w-0 truncate text-muted-foreground" title={item.tooltip || item.detail}>{item.detail}</span>
                </div>
                <div className="flex min-w-0 flex-wrap items-center gap-1">
                  {canAck && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={govBusyKey === `ack:${item.id}`}
                      onClick={() => void handleToggleAck(item, Boolean(ack), ackScope)}
                    >
                      {ack ? "取消认领" : "认领"}
                    </Button>
                  )}
                  {!silenced && canAck && (item.targetKey || isAdmin) && (
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() =>
                        setSilenceDraft({
                          label: item.targetKey ? `目标 ${item.targetKey}` : item.title,
                          cluster: targetScope.cluster,
                          instance: targetScope.instance,
                          durationMins: 120,
                          reason: "",
                        })
                      }
                    >
                      静默
                    </Button>
                  )}
                  {item.targetKey && inspectionEnabled && onOpenDestination && (
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() =>
                        onOpenDestination({
                          view: "observability",
                          area: "monitor",
                          monitorSub: "target",
                          targetKey: item.targetKey,
                        })
                      }
                    >
                      监控
                    </Button>
                  )}
                  <AttentionFollowUp
                    item={item} summary={runSummary} targets={targets} systems={systems}
                    onOpenSystem={onOpenSystem} automationEnabled={automationEnabled} onAsk={onAskAiFollowUp}
                  />
                  {item.runId && automationEnabled && onOpenInspectionRun && (
                    <Button size="sm" variant="ghost" onClick={() => onOpenInspectionRun(item.runId!)}>
                      查看报告
                    </Button>
                  )}
                </div>
              </div>
              {runSummary && runSummary.highlights.length > 0 && (
                <ul className="space-y-1 pl-6 text-2xs text-muted-foreground">
                  {runSummary.highlights.map((h) => (
                    <li key={h.key} className="flex min-w-0 items-start gap-1.5" title={h.fullText}>
                      <span
                        className={`mt-0.5 shrink-0 font-medium ${
                          h.severity === "critical"
                            ? "text-destructive"
                            : h.severity === "warning"
                              ? "text-warning"
                              : "text-muted-foreground"
                        }`}
                      >
                        [{h.severity === "critical" ? "严重" : h.severity === "warning" ? "告警" : "离线"}]
                      </span>
                      <span className="shrink-0 font-mono text-foreground/85">{h.target}</span>
                      <span className="min-w-0 truncate text-foreground/80">{h.text}</span>
                    </li>
                  ))}
                  {runSummary.remainingCount > 0 && (
                    <li className="text-muted-foreground/80">
                      另有 {runSummary.remainingCount} 项异常，点击右侧「查看报告」查看完整明细
                    </li>
                  )}
                </ul>
              )}
            </div>
          )
        })}
      </div>
      {silenceDraft && (
        <Modal
          open
          size="sm"
          title="创建告警静默维护窗口"
          description={`作用范围：${silenceDraft.label}。生效期间外发告警 Webhook 将自动抑制，但恢复通知仍会正常发送。`}
          onClose={() => setSilenceDraft(null)}
          footer={
            <>
              <Button variant="ghost" size="sm" onClick={() => setSilenceDraft(null)}>
                取消
              </Button>
              <Button
                size="sm"
                disabled={govBusyKey === "silence:submit"}
                onClick={() => void handleSubmitSilence()}
              >
                确认静默
              </Button>
            </>
          }
        >
          <Stack gap={3}>
            <div className="space-y-1.5">
              <div className="text-xs font-medium text-foreground">静默时长</div>
              <div className="flex flex-wrap gap-1.5">
                {SILENCE_DURATION_PRESETS.map((preset) => (
                  <Button
                    key={preset.value}
                    type="button"
                    size="sm"
                    variant={silenceDraft.durationMins === preset.value ? "primary" : "outline"}
                    onClick={() => setSilenceDraft((prev) => (prev ? { ...prev, durationMins: preset.value } : prev))}
                  >
                    {preset.label}
                  </Button>
                ))}
              </div>
            </div>
            <div className="space-y-1.5">
              <div className="text-xs font-medium text-foreground">维护原因</div>
              <Input
                value={silenceDraft.reason}
                placeholder="例如：晚间演出现场重保、节点内核升级维护"
                onChange={(e) => setSilenceDraft((prev) => (prev ? { ...prev, reason: e.target.value } : prev))}
              />
            </div>
          </Stack>
        </Modal>
      )}
    </section>
  )
}
