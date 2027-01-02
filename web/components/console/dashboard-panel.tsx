"use client"

import { useEffect, useMemo, useState } from "react"
import { formatRelativeAge, formatRelativeTime } from "@/lib/core/format"
import { AlertTriangle, Clock, Zap } from "lucide-react"
import {
  fetchAudit,
  sessionIsAdmin,
  type Session,
  type Target,
  type AuditEvent,
  type AuditSummary,
} from "@/lib/core/client"
import { listInstances } from "@/lib/admin/admin"
import { commandPreview, summarizeInstanceScope, type InstanceScope } from "@/lib/admin/admin-views"
import type { SystemFocus } from "../assets/asset-inventory-panel"
import { assetGet, fetchMachines, fetchSystems, type BusinessSystemRecord } from "@/lib/assets/assets"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
import type { ConsoleNavEntry, TargetTab } from "@/lib/console/console-views"
import {
  buildAttentionItems,
  buildClusterGroups,
  buildNodeRows,
  buildTargetModeBreakdown,
  formatDashboardStatusLine,
  indexHostTelemetry,
  indexMachineTags,
  isFailedAuditEvent,
  isFailedAuditStatus,
  resolveDefaultActivityTab,
  resolveFleetWaterlineState,
  summarizeRunTitle,
  type AssetDashboardSummary,
  type ClusterFilterMode,
  type MachineTagSummary,
} from "@/lib/console/dashboard-summary"
import { runFleetHealthInspection } from "@/lib/monitor/monitor-engine"
import {
  humanizeAuditAction,
  humanizeAuditActor,
  humanizeAuditCommand,
  humanizeAuditStatus,
} from "@/lib/core/humanize-messages"
import {
  describeMonitorStatus,
  TRIGGER_LABELS,
  type MonitorRunRecord,
} from "@/lib/monitor/monitor-engine"
import { invalidateMonitorOverviewCache, useMonitorOverview } from "@/lib/hooks/use-monitor-overview"
import { isPluginEnabled } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import type { SecurityHeadlineBrief } from "@/lib/security/security-brief"
import { AttentionSection } from "./dashboard-attention-section"
import {
  CoreAssetsCard,
  CurrentMachineSection,
  EmptyState,
  KpiCard,
  NODE_VIEW_STORAGE_KEY,
  NodeWorkbenchSection,
  readPreferredNodeView,
  ResourceWaterlineKpiCard,
  type NodeWorkbenchView,
} from "./dashboard-workbench-sections"
import { HomePluginWidgetGrid } from "../plugins/home-widget-grid"
import {
  ChevronRightIcon,
  HistoryIcon,
  PlugIcon,
  RefreshIcon,
  RocketIcon,
  ShieldIcon,
  UsersIcon,
} from "../shared/icons"
import {
  Badge,
  Button,
  ConsolePage,
  Grid,
  SegmentedControl,
  Stack,
  StatusBanner,
} from "../ui"

export { CurrentMachineSection }

export function DashboardPanel({
  session,
  targets,
  directory,
  loading,
  onRefresh,
  onDeployAgent,
  pluginState,
  securityBrief,
  onOpenDestination,
  onOpenTargetTool,
  onOpenSystem,
  onAskAiFollowUp,
  onOpenInspectionRun,
}: {
  session: Session
  targets: Target[]
  directory?: Target[]
  loading: boolean
  onRefresh: () => void
  onDeployAgent: () => void
  pluginState?: PluginStateResponse | null
  securityBrief?: SecurityHeadlineBrief | null
  onOpenDestination?: (dest: ConsoleNavEntry["destination"]) => void
  onOpenTargetTool?: (target: Target, tab: TargetTab) => void
  onOpenSystem?: (focus: SystemFocus) => void
  onAskAiFollowUp: (req: AiFollowUpRequest) => void
  onOpenInspectionRun?: (runId: string) => void
}) {
  const [refreshVersion, setRefreshVersion] = useState(0)
  const [auditLoading, setAuditLoading] = useState(true)
  const [audit, setAudit] = useState<AuditEvent[]>([])
  const [auditSummary, setAuditSummary] = useState<AuditSummary | null>(null)
  const [managed, setManaged] = useState<InstanceScope | null>(null)
  const [auditDenied, setAuditDenied] = useState(false)
  const [auditError, setAuditError] = useState("")
  const [managedError, setManagedError] = useState("")
  const [assetDashboard, setAssetDashboard] = useState<AssetDashboardSummary | null>(null)
  const [assetDashboardError, setAssetDashboardError] = useState("")
  const [machineTags, setMachineTags] = useState<MachineTagSummary>({
    byTarget: new Map(),
    totalMachines: 0,
    taggedMachines: 0,
    untaggedMachines: 0,
  })
  const [systems, setSystems] = useState<BusinessSystemRecord[]>([])
  const [websiteCount, setWebsiteCount] = useState<number | null>(null)
  const [scopedSystemCount, setScopedSystemCount] = useState<number | null>(null)
  const [databaseCount, setDatabaseCount] = useState<number | null>(null)

  const [collectingFleet, setCollectingFleet] = useState(false)
  const [fleetNotice, setFleetNotice] = useState<{ tone: "success" | "error"; text: string; runId?: string } | null>(null)

  const [nodeFilter, setNodeFilter] = useState<ClusterFilterMode>("all")
  const [nodeQuery, setNodeQuery] = useState("")
  const [nodeView, setNodeView] = useState<NodeWorkbenchView>(() => readPreferredNodeView())
  const [showAllNodes, setShowAllNodes] = useState(false)
  const [activityTabOverride, setActivityTabOverride] = useState<"audit" | "runs" | null>(null)

  const isAdmin = sessionIsAdmin(session)
  const inspectionEnabled = isPluginEnabled(pluginState, "doops.inspection")
  const securityEnabled = isPluginEnabled(pluginState, "doops.security")
  const automationEnabled = isPluginEnabled(pluginState, "doops.automation")
  const cmdbEnabled = isPluginEnabled(pluginState, "doops.cmdb")
  const k8sEnabled = isPluginEnabled(pluginState, "doops.k8s")
  const websiteEnabled = isPluginEnabled(pluginState, "doops.website")
  const databaseEnabled = isPluginEnabled(pluginState, "doops.database")
  const shouldLoadMonitor = inspectionEnabled || automationEnabled
  const shouldLoadAssets = isAdmin && (cmdbEnabled || k8sEnabled || websiteEnabled)
  const shouldLoadScopedSystems = (!isAdmin && (cmdbEnabled || websiteEnabled)) || (websiteEnabled && Boolean(onOpenSystem))

  const { data: monitorOverview, loading: monitorLoading } = useMonitorOverview(
    session,
    { range: "24h" },
    { enabled: shouldLoadMonitor, refreshKey: refreshVersion },
  )

  useEffect(() => {
    let alive = true
    const ctrl = new AbortController()
    setAuditLoading(true)
    setAuditError("")
    setManagedError("")
    setAssetDashboardError("")

    Promise.allSettled([
      fetchAudit(session, { limit: "10" }),
      isAdmin ? listInstances(session) : Promise.resolve(null),
      shouldLoadAssets ? assetGet<AssetDashboardSummary>("dashboard", undefined, ctrl.signal) : Promise.resolve(null),
      isAdmin && cmdbEnabled ? fetchMachines(ctrl.signal).then((machines) => ({ machines })) : Promise.resolve(null),
      shouldLoadScopedSystems ? fetchSystems(ctrl.signal).then((systems) => ({ systems })) : Promise.resolve(null),
      databaseEnabled ? assetGet<{ records?: { id: string }[] }>("catalog", new URLSearchParams({ kind: "database" }), ctrl.signal) : Promise.resolve(null),
    ]).then(([auditResult, instancesResult, assetResult, machinesResult, scopedSystemsResult, databaseResult]) => {
      if (!alive || ctrl.signal.aborted) return
      setAuditLoading(false)

      if (auditResult.status === "rejected") {
        setAuditError(auditResult.reason instanceof Error ? auditResult.reason.message : "查询审计失败")
        setAuditDenied(false)
        setAudit([])
        setAuditSummary(null)
      } else if (auditResult.value.error && auditResult.value.status === 403) {
        setAuditDenied(true)
        setAudit([])
        setAuditSummary(null)
      } else if (auditResult.value.error) {
        setAuditDenied(false)
        setAuditError(auditResult.value.error)
        setAudit([])
        setAuditSummary(null)
      } else {
        setAuditDenied(false)
        setAudit((auditResult.value.events || []).slice(0, 10))
        setAuditSummary(auditResult.value.summary || null)
      }

      if (instancesResult.status === "rejected") {
        setManagedError(instancesResult.reason instanceof Error ? instancesResult.reason.message : "查询实例状态失败")
        setManaged(null)
      } else if (!instancesResult.value) {
        setManaged(null)
      } else {
        setManaged(summarizeInstanceScope(instancesResult.value, Date.now()))
      }

      if (assetResult.status === "fulfilled" && assetResult.value) {
        setAssetDashboard(assetResult.value)
        setWebsiteCount(typeof assetResult.value.websites === "number" ? assetResult.value.websites : null)
        setScopedSystemCount(assetResult.value.systems)
      } else if (assetResult.status === "rejected") {
        setAssetDashboard(null)
        setAssetDashboardError(assetResult.reason instanceof Error ? assetResult.reason.message : "资产统计暂不可用")
        setWebsiteCount(null)
        setScopedSystemCount(null)
      } else {
        setAssetDashboard(null)
      }

      if (machinesResult.status === "fulfilled" && machinesResult.value?.machines) {
        setMachineTags(indexMachineTags(machinesResult.value.machines))
      } else {
        setMachineTags({ byTarget: new Map(), totalMachines: 0, taggedMachines: 0, untaggedMachines: 0 })
      }

      setSystems(scopedSystemsResult.status === "fulfilled" ? scopedSystemsResult.value?.systems ?? [] : [])
      if (scopedSystemsResult.status === "rejected" && assetResult.status !== "rejected") {
        setAssetDashboardError("业务系统读取失败，无法定位异常网站")
      }
      if (!shouldLoadAssets) {
        if (scopedSystemsResult.status === "fulfilled" && scopedSystemsResult.value && Array.isArray(scopedSystemsResult.value.systems)) {
          const list = scopedSystemsResult.value.systems
          setScopedSystemCount(list.length)
          setWebsiteCount(list.reduce((sum, s) => sum + (s.active === false ? 0 : (s.websites?.length ?? 0)), 0))
        } else {
          setScopedSystemCount(null)
          setWebsiteCount(null)
        }
      }

      if (databaseResult.status === "fulfilled" && databaseResult.value && Array.isArray(databaseResult.value.records)) {
        setDatabaseCount(databaseResult.value.records.length)
      } else {
        setDatabaseCount(null)
      }
    })

    return () => {
      alive = false
      ctrl.abort()
    }
  }, [session, isAdmin, shouldLoadAssets, shouldLoadScopedSystems, cmdbEnabled, databaseEnabled, refreshVersion])

  async function handleRunFleetHealthCheck() {
    if (collectingFleet || targets.length === 0) return
    setCollectingFleet(true)
    setFleetNotice(null)
    try {
      const { run } = await runFleetHealthInspection(session, targets)
      invalidateMonitorOverviewCache(session)
      setFleetNotice({
        tone: "success",
        text: `全网体检已完成（${run.summary || `写入 ${run.metrics_written} 项指标`}）`,
        runId: run.id,
      })
      onRefresh()
      setRefreshVersion((v) => v + 1)
    } catch (err) {
      setFleetNotice({
        tone: "error",
        text: err instanceof Error ? err.message : "发起全网体检失败",
      })
    } finally {
      setCollectingFleet(false)
    }
  }

  function changeNodeView(next: NodeWorkbenchView) {
    setNodeView(next)
    try {
      window.localStorage.setItem(NODE_VIEW_STORAGE_KEY, next)
    } catch {
      // ignore storage errors
    }
  }

  const metrics = useMemo(() => computeTargetMetrics(targets), [targets])
  const modeBreakdown = useMemo(() => buildTargetModeBreakdown(targets), [targets])
  const telemetryByTarget = useMemo(
    () => indexHostTelemetry(monitorOverview?.resources),
    [monitorOverview?.resources],
  )
  const nodeRows = useMemo(
    () => buildNodeRows(targets, telemetryByTarget, machineTags.byTarget, nodeFilter, nodeQuery),
    [targets, telemetryByTarget, machineTags.byTarget, nodeFilter, nodeQuery],
  )
  const filteredClusters = useMemo(
    () => buildClusterGroups(targets, telemetryByTarget, nodeFilter, nodeQuery, machineTags.byTarget),
    [targets, telemetryByTarget, nodeFilter, nodeQuery, machineTags.byTarget],
  )
  const attention = useMemo(
    () => buildAttentionItems({ onlineTargets: targets, directoryTargets: directory, monitorOverview, maxItems: 12 }),
    [targets, directory, monitorOverview],
  )

  const recentRuns = auditSummary?.total ?? audit.length
  const recentFailed = auditSummary?.failed ?? audit.filter(isFailedAuditEvent).length
  const inspectionRuns = monitorOverview?.recent_runs ?? []
  const monitorSummary = monitorOverview?.summary ?? null

  const activeActivityTab =
    activityTabOverride && (activityTabOverride === "audit" || shouldLoadMonitor)
      ? activityTabOverride
      : resolveDefaultActivityTab({ auditDenied, hasInspectionRuns: shouldLoadMonitor && inspectionRuns.length > 0 })

  const secCritHigh = securityEnabled && securityBrief ? securityBrief.criticalHighCount : 0
  const secTopUrgent = securityEnabled && securityBrief && secCritHigh > 0 ? securityBrief.topItems : []
  const infraCritical = attention.items.filter(
    (i) => i.severity === "critical" && !/gateway_draining|Gateway is restarting/i.test(`${i.title} ${i.detail}`),
  )
  const totalIssueCount = attention.total + secCritHigh
  const hasCriticalIssue = infraCritical.length > 0 || secCritHigh > 0
  const hasRedLineAlert = hasCriticalIssue
  const statusPillText = formatDashboardStatusLine({
    onlineAgents: metrics.agentConnections,
    activeOps: metrics.activeOps,
    issueCount: totalIssueCount,
  })
  const statusDotCls = hasCriticalIssue
    ? "bg-destructive"
    : totalIssueCount > 0 || metrics.onlineZero
      ? "bg-warning"
      : "bg-success"

  const waterline = useMemo(
    () => resolveFleetWaterlineState(monitorSummary, telemetryByTarget),
    [monitorSummary, telemetryByTarget],
  )
  const issueTone: "success" | "warning" | "danger" | "muted" = hasCriticalIssue
    ? "danger"
    : totalIssueCount > 0 || recentFailed > 0
      ? "warning"
      : targets.length > 0
        ? "success"
        : "muted"

  const canRunFleetCheck = inspectionEnabled && targets.length > 0
  const showCoreAssetsCard = isAdmin
    ? cmdbEnabled || k8sEnabled || websiteEnabled || databaseEnabled
    : cmdbEnabled || websiteEnabled || databaseEnabled
  const primaryOnlineTarget = targets[0] ?? null

  return (
    <ConsolePage aria-label="控制台首页">
      <header className="mb-4 flex flex-wrap items-center justify-between gap-3 border-b border-border/60 pb-3">
          <div className="flex min-w-0 flex-wrap items-center gap-2.5">
            <h1 className="text-lg font-semibold text-foreground">运行总览</h1>
            <span className="inline-flex items-center gap-2 rounded-full border border-border/80 bg-card px-2.5 py-1 text-xs text-muted-foreground">
              <span className={`size-2 shrink-0 rounded-full ${statusDotCls}`} aria-hidden="true" />
              <span>{statusPillText}</span>
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            {canRunFleetCheck && (
              <Button
                size="sm"
                variant="primary"
                disabled={collectingFleet}
                onClick={() => void handleRunFleetHealthCheck()}
              >
                <Zap size={13} className={collectingFleet ? "animate-pulse" : ""} aria-hidden="true" />
                {collectingFleet
                  ? "检查中…"
                  : "检查全部 Agent"}
              </Button>
            )}
            <Button
              onClick={() => {
                onRefresh()
                setRefreshVersion((version) => version + 1)
              }}
              disabled={loading}
              size="sm"
            >
              <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} aria-hidden="true" />
              刷新
            </Button>
          </div>
        </header>

        {fleetNotice && (
          <StatusBanner
            tone={fleetNotice.tone === "error" ? "error" : "success"}
            compact
            className="mb-3 flex flex-wrap items-center justify-between gap-2"
          >
            <span>{fleetNotice.text}</span>
            <div className="flex items-center gap-1">
              {fleetNotice.runId && automationEnabled && onOpenInspectionRun && (
                <Button size="sm" variant="ghost" onClick={() => onOpenInspectionRun(fleetNotice.runId!)}>
                  查看报告
                </Button>
              )}
              <Button size="sm" variant="ghost" onClick={() => setFleetNotice(null)}>
                关闭
              </Button>
            </div>
          </StatusBanner>
        )}

        {hasRedLineAlert && (
          <section
            aria-label="今日必看红线告警"
            className="mb-4 flex flex-wrap items-center justify-between gap-2.5 rounded-xl border border-destructive/40 bg-destructive/5 px-3.5 py-2.5"
          >
            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-xs">
              <Badge variant="danger">
                <AlertTriangle size={11} className="mr-1" aria-hidden="true" />
                今日必看
              </Badge>
              <span className="font-medium text-foreground">
                {[
                  secCritHigh > 0 && securityBrief ? securityBrief.headline : "",
                  infraCritical.length > 0
                    ? `基础设施严重异常 ${infraCritical.length} 项（${infraCritical[0].title}${infraCritical.length > 1 ? " 等" : ""}）`
                    : "",
                ]
                  .filter(Boolean)
                  .join("；")}
              </span>
            </div>
            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
              {secCritHigh > 0 && onOpenDestination && (
                <Button
                  size="sm"
                  variant="danger"
                  onClick={() => onOpenDestination({ view: "security", area: "overview" })}
                >
                  处理安全高危
                  <ChevronRightIcon width={13} height={13} />
                </Button>
              )}
              {infraCritical.length > 0 && inspectionEnabled && onOpenDestination && (
                <Button
                  size="sm"
                  variant="default"
                  onClick={() =>
                    onOpenDestination({ view: "observability", area: "monitor", monitorSub: isAdmin ? "fleet" : "target" })
                  }
                >
                  查看严重异常
                </Button>
              )}
            </div>
          </section>
        )}

        {targets.length > 0 && <Grid className="mb-4" cols={2} lgCols={4} gap={3}>
          <KpiCard
            label="在线 Agent"
            value={managed ? `${metrics.agentConnections}/${Math.max(managed.active, metrics.agentConnections)}` : metrics.agentConnections}
            icon={PlugIcon}
            tone={metrics.agentConnections > 0 ? "primary" : "muted"}
            hint={
              managedError
                ? "实例状态暂不可用"
                : managed && managed.history > 0
                  ? `${modeBreakdown.label} · 另 ${managed.history} 历史离线`
                  : modeBreakdown.label
            }
            onClick={
              onOpenDestination && inspectionEnabled
                ? () =>
                    onOpenDestination(
                      isAdmin
                        ? { view: "observability", area: "board" }
                        : { view: "observability", area: "monitor", monitorSub: "target" },
                    )
                : isAdmin && onOpenDestination && cmdbEnabled
                  ? () => onOpenDestination({ view: "assets", area: "machines" })
                  : undefined
            }
          />
          <KpiCard
            label="健康与告警"
            value={totalIssueCount}
            valueSuffix={totalIssueCount > 0 ? "项待关注" : targets.length > 0 ? "全部正常" : undefined}
            valueTone={hasCriticalIssue ? "danger" : totalIssueCount > 0 ? "warning" : targets.length > 0 ? "success" : undefined}
            icon={ShieldIcon}
            tone={issueTone}
            hint={
              totalIssueCount > 0
                ? [
                    secCritHigh > 0 ? `安全高危 ${secCritHigh}` : "",
                    infraCritical.length > 0 ? `${infraCritical.length} 严重` : "",
                    attention.items.filter((i) => i.severity === "warning").length > 0
                      ? `${attention.items.filter((i) => i.severity === "warning").length} 告警/提醒`
                      : "",
                    attention.items.filter((i) => i.severity === "offline").length > 0
                      ? `${attention.items.filter((i) => i.severity === "offline").length} 离线`
                      : "",
                  ]
                    .filter(Boolean)
                    .join(" · ")
                : recentFailed > 0
                  ? `近期操作失败 ${recentFailed} 次`
                  : "全部节点运行正常，无待处理异常"
            }
            onClick={
              onOpenDestination && inspectionEnabled
                ? () => onOpenDestination({ view: "observability", area: "monitor", monitorSub: isAdmin ? "fleet" : "target" })
                : undefined
            }
          />
          {inspectionEnabled ? (
            <ResourceWaterlineKpiCard
              loading={monitorLoading && !monitorSummary}
              summary={monitorSummary}
              hasSample={waterline.hasSample}
              isStale={waterline.isStale}
              sampledNodes={waterline.sampledNodes}
              isK8sSinglePodOnly={waterline.isK8sSinglePodOnly}
              k8sNodeDiskSamples={waterline.k8sNodeDiskSamples}
              hostCoverageSamples={waterline.hostCoverageSamples}
              onlineCount={metrics.agentConnections}
              onOpenMonitor={
                onOpenDestination
                  ? () => onOpenDestination({ view: "observability", area: "monitor", monitorSub: isAdmin ? "fleet" : "target" })
                  : undefined
              }
            />
          ) : (
            <KpiCard
              label="活跃会话"
              value={metrics.activeSessions}
              icon={UsersIcon}
              tone={metrics.activeSessions > 0 ? "primary" : "muted"}
              hint="当前打开的控制台与终端连接"
            />
          )}
          <KpiCard
            label="任务与调度"
            value={metrics.activeOps}
            valueSuffix="执行中"
            icon={RocketIcon}
            tone={metrics.activeOps > 0 ? "warning" : "muted"}
            hint={
              metrics.queuedOps > 0
                ? isAdmin
                  ? `排队 ${metrics.queuedOps} · 定时 ${monitorSummary?.active_schedules ?? 0}`
                  : `排队 ${metrics.queuedOps} · 活跃会话 ${metrics.activeSessions}`
                : isAdmin && automationEnabled && monitorSummary
                  ? `定时任务 ${monitorSummary.active_schedules} · 近期操作 ${auditLoading || auditDenied || auditError ? "—" : recentRuns}`
                  : `活跃会话 ${metrics.activeSessions} · 近期操作 ${auditLoading || auditDenied || auditError ? "—" : recentRuns}`
            }
            onClick={
              onOpenDestination && automationEnabled
                ? () => onOpenDestination({ view: "console", tab: "tasks" })
                : undefined
            }
          />
        </Grid>}

        {!loading && targets.length === 0 && (
          <div className="mb-4">
            <EmptyState isAdmin={isAdmin} onDeployAgent={onDeployAgent} />
          </div>
        )}

        {(attention.total > 0 || secCritHigh > 0) && (
          <AttentionSection
            key={refreshVersion}
            session={session}
            items={attention.items}
            total={attention.total + secCritHigh}
            securityItems={secTopUrgent}
            securityCriticalCount={secCritHigh}
            isAdmin={isAdmin}
            inspectionEnabled={inspectionEnabled}
            automationEnabled={automationEnabled}
            onOpenDestination={onOpenDestination}
            targets={targets}
            systems={systems}
            onOpenSystem={websiteEnabled ? onOpenSystem : undefined}
            onAskAiFollowUp={onAskAiFollowUp}
            onOpenInspectionRun={onOpenInspectionRun}
          />
        )}

        {targets.length > 0 && <div className="grid grid-cols-1 gap-4 xl:grid-cols-12">
          <Stack gap={3} className="xl:col-span-8">
            <NodeWorkbenchSection
              totalTargets={targets.length}
              rows={nodeRows}
              clusters={filteredClusters}
              telemetryByTarget={telemetryByTarget}
              tagsByTarget={machineTags.byTarget}
              filter={nodeFilter}
              onFilterChange={setNodeFilter}
              query={nodeQuery}
              onQueryChange={setNodeQuery}
              viewMode={nodeView}
              onViewModeChange={changeNodeView}
              showAll={showAllNodes}
              onToggleShowAll={() => setShowAllNodes((v) => !v)}
              inspectionEnabled={inspectionEnabled}
              onOpenDestination={onOpenDestination}
              onOpenTargetTool={onOpenTargetTool}
            />

            {isAdmin && pluginState && onOpenDestination && (
              <HomePluginWidgetGrid
                session={session}
                pluginState={pluginState}
                refreshVersion={refreshVersion}
                onOpenDestination={onOpenDestination}
              />
            )}
          </Stack>

          <Stack gap={3} className="xl:col-span-4">
            {showCoreAssetsCard && onOpenDestination && (
              <CoreAssetsCard
                isAdmin={isAdmin}
                dashboard={assetDashboard}
                dashboardError={assetDashboardError}
                machineTags={machineTags}
                systemCount={scopedSystemCount}
                websiteCount={websiteCount}
                databaseCount={databaseCount}
                cmdbEnabled={cmdbEnabled}
                k8sEnabled={k8sEnabled}
                websiteEnabled={websiteEnabled}
                databaseEnabled={databaseEnabled}
                onOpenDestination={onOpenDestination}
              />
            )}

            <ActivityFeedCard
              activeTab={activeActivityTab}
              onSelectTab={(next) => setActivityTabOverride(next)}
              showRunsTab={shouldLoadMonitor}
              auditLoading={auditLoading}
              audit={audit}
              auditDenied={auditDenied}
              auditError={auditError}
              auditSummary={auditSummary}
              failedCount={recentFailed}
              monitorLoading={monitorLoading}
              runs={inspectionRuns}
              automationEnabled={automationEnabled}
              primaryTarget={primaryOnlineTarget}
              onOpenInspectionRun={onOpenInspectionRun}
              onOpenDestination={onOpenDestination}
              onOpenTargetTool={onOpenTargetTool}
            />
          </Stack>
        </div>}
    </ConsolePage>
  )
}

function computeTargetMetrics(targets: Target[]) {
  return {
    agentConnections: targets.length,
    onlineZero: targets.length === 0,
    activeSessions: targets.reduce((sum, target) => sum + (target.sessions?.length || 0), 0),
    busyCount: targets.filter((target) => target.busy).length,
    activeOps: targets.reduce((sum, target) => sum + (target.active_ops || 0), 0),
    queuedOps: targets.reduce((sum, target) => sum + (target.queued_ops || 0), 0),
  }
}

function ActivityFeedCard({
  activeTab,
  onSelectTab,
  showRunsTab,
  auditLoading,
  audit,
  auditDenied,
  auditError,
  auditSummary,
  failedCount,
  monitorLoading,
  runs,
  automationEnabled,
  primaryTarget,
  onOpenInspectionRun,
  onOpenDestination,
  onOpenTargetTool,
}: {
  activeTab: "audit" | "runs"
  onSelectTab: (next: "audit" | "runs") => void
  showRunsTab: boolean
  auditLoading: boolean
  audit: AuditEvent[]
  auditDenied: boolean
  auditError: string
  auditSummary: AuditSummary | null
  failedCount: number
  monitorLoading: boolean
  runs: MonitorRunRecord[]
  automationEnabled: boolean
  primaryTarget: Target | null
  onOpenInspectionRun?: (runId: string) => void
  onOpenDestination?: (dest: ConsoleNavEntry["destination"]) => void
  onOpenTargetTool?: (target: Target, tab: TargetTab) => void
}) {
  return (
    <section aria-label="近期动态" className="card-surface p-4">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <h2 className="flex items-center gap-2 text-sm font-semibold text-foreground">
          <HistoryIcon width={15} height={15} className="text-primary" aria-hidden="true" />
          近期动态
        </h2>
        {showRunsTab ? (
          <SegmentedControl<"audit" | "runs">
            ariaLabel="切换近期动态视图"
            value={activeTab}
            onChange={onSelectTab}
            options={[
              { value: "audit", label: "操作审计" },
              { value: "runs", label: "巡检记录" },
            ]}
          />
        ) : null}
      </div>

      {activeTab === "runs" ? (
        monitorLoading && runs.length === 0 ? (
          <p role="status" className="py-6 text-center text-xs text-muted-foreground">正在读取巡检记录…</p>
        ) : runs.length === 0 ? (
          <div className="space-y-2 py-6 text-center text-xs text-muted-foreground">
            <p>暂无巡检执行记录</p>
            {automationEnabled && onOpenDestination && (
              <Button size="sm" variant="ghost" onClick={() => onOpenDestination({ view: "console", tab: "tasks" })}>
                前往自动化配置定时任务
              </Button>
            )}
          </div>
        ) : (
          <>
            <div className="flex flex-col divide-y divide-border/60">
              {runs.slice(0, 6).map((run) => {
                const st = describeMonitorStatus(run.status)
                const title = summarizeRunTitle(run)
                const trigger = TRIGGER_LABELS[run.trigger_kind] || run.trigger_kind
                return (
                  <div key={run.id} className="flex items-start justify-between gap-2 py-2 first:pt-0 last:pb-0">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <Badge variant={st.variant}>{st.label}</Badge>
                        {automationEnabled && onOpenInspectionRun ? (
                          <button
                            type="button"
                            onClick={() => onOpenInspectionRun(run.id)}
                            className="truncate text-left text-xs font-medium text-foreground hover:text-primary hover:underline"
                            title={title}
                          >
                            {title}
                          </button>
                        ) : (
                          <span className="truncate text-xs font-medium text-foreground" title={title}>
                            {title}
                          </span>
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-2 text-2xs text-muted-foreground">
                        <span>{trigger}</span>
                        <span className="font-mono">
                          通过 {run.passed_checks}
                          {run.warning_checks > 0 ? ` · 告警 ${run.warning_checks}` : ""}
                          {run.failed_checks > 0 ? ` · 失败 ${run.failed_checks}` : ""}
                        </span>
                        {run.started_at_ms > 0 && (
                          <span className="inline-flex items-center gap-0.5">
                            <Clock size={10} aria-hidden="true" />
                            {fmtRelativeMs(run.started_at_ms)}
                          </span>
                        )}
                      </div>
                    </div>
                    {automationEnabled && onOpenInspectionRun && (
                      <Button size="sm" variant="ghost" className="shrink-0 px-2" onClick={() => onOpenInspectionRun(run.id)}>
                        详情
                      </Button>
                    )}
                  </div>
                )
              })}
            </div>
            {automationEnabled && onOpenDestination && (
              <div className="mt-2.5 border-t border-border/60 pt-2 text-right">
                <button
                  type="button"
                  onClick={() => onOpenDestination({ view: "console", tab: "tasks" })}
                  className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline"
                >
                  查看全部巡检记录
                  <ChevronRightIcon width={12} height={12} />
                </button>
              </div>
            )}
          </>
        )
      ) : auditLoading ? (
        <p role="status" className="py-6 text-center text-xs text-muted-foreground">正在读取近期活动…</p>
      ) : auditError ? (
        <p className="rounded-md bg-destructive/10 px-3 py-6 text-center text-xs text-destructive">
          审计数据暂时不可用：{auditError}
        </p>
      ) : auditDenied ? (
        <p className="py-6 text-center text-xs text-muted-foreground">
          全局审计日志仅管理员可见；可在各节点的 AI 助手 / 终端中查看本人操作记录。
        </p>
      ) : audit.length === 0 ? (
        <p className="py-6 text-center text-xs text-muted-foreground">暂无操作记录</p>
      ) : (
        <>
          {auditSummary ? (
            <div className="mb-2 flex flex-wrap gap-3 text-xs text-muted-foreground">
              <span>共 {auditSummary.total} 次</span>
              <span className="text-success">成功 {auditSummary.success}</span>
              {failedCount > 0 ? <span className="text-destructive">失败 {failedCount}</span> : null}
              {auditSummary.running > 0 ? <span className="text-warning">进行中 {auditSummary.running}</span> : null}
            </div>
          ) : null}
          <div className="flex flex-col divide-y divide-border/60">
            {audit.slice(0, 6).map((event) => (
              <RecentActivityRow key={event.id} event={event} />
            ))}
          </div>
          {(onOpenTargetTool && primaryTarget) || onOpenDestination ? (
            <div className="mt-2.5 border-t border-border/60 pt-2 text-right">
              <button
                type="button"
                onClick={() => {
                  if (primaryTarget && onOpenTargetTool) onOpenTargetTool(primaryTarget, "audit")
                  else onOpenDestination?.({ view: "console", tab: "audit" })
                }}
                className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline"
              >
                查看全部审计记录
                <ChevronRightIcon width={12} height={12} />
              </button>
            </div>
          ) : null}
        </>
      )}
    </section>
  )
}

// 命令摘要只显示一行；系统内部调用翻译为易懂中文并在悬停时保留原始标识，超长命令可点击展开。
function RecentActivityRow({ event }: { event: AuditEvent }) {
  const [expanded, setExpanded] = useState(false)
  const humanized = humanizeAuditCommand(event)
  const preview = commandPreview(humanized.label)
  const hoverTitle = humanized.isInternal
    ? `${humanized.label}（系统内部调用：${humanized.raw}）`
    : preview.shortened
      ? preview.title
      : preview.full
  const targetLabel =
    event.cluster && event.instance ? `${event.cluster}/${event.instance}` : event.instance || ""
  const actorLabel = humanizeAuditActor(event.user_id)
  const actorAndTarget = [actorLabel, targetLabel].filter(Boolean).join(" · ")
  return (
    <div className="py-2 text-xs first:pt-0 last:pb-0">
      <div className="flex items-center gap-1.5">
        <ActionBadge action={event.action} commandSummary={event.command_summary} />
        {preview.shortened ? (
          <button
            type="button"
            title={hoverTitle}
            aria-expanded={expanded}
            onClick={() => setExpanded((v) => !v)}
            className="min-w-0 flex-1 truncate text-left text-foreground hover:underline"
          >
            {preview.text}
          </button>
        ) : (
          <span title={hoverTitle} className="min-w-0 flex-1 truncate text-foreground">
            {preview.text}
          </span>
        )}
        <StatusTag status={event.status} />
      </div>
      {(actorAndTarget || event.started_at) && (
        <div className="mt-0.5 flex items-center justify-between gap-2 text-2xs text-muted-foreground">
          <span className="truncate font-mono">{actorAndTarget}</span>
          {event.started_at ? <span className="shrink-0">{fmtRelative(event.started_at)}</span> : null}
        </div>
      )}
      {expanded && (
        <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted/60 px-3 py-2 font-mono text-xs text-muted-foreground">
          {humanized.raw || preview.full}
        </pre>
      )}
    </div>
  )
}

function ActionBadge({ action, commandSummary }: { action?: string; commandSummary?: string }) {
  const label = humanizeAuditAction(action, { compact: true, commandSummary })
  return (
    <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-2xs text-muted-foreground" title={action || undefined}>
      {label}
    </span>
  )
}

function StatusTag({ status }: { status?: string }) {
  if (!status) return null
  const ok = status === "success" || status === "ok" || status === "completed"
  const fail = isFailedAuditStatus(status)
  const cls = ok ? "text-success" : fail ? "text-destructive" : "text-muted-foreground"
  const label = humanizeAuditStatus(status)
  return <span className={`shrink-0 text-2xs ${cls}`} title={status}>{label}</span>
}

const fmtRelativeMs = (ms: number) =>
  formatRelativeAge(Date.now() - ms, { allowNegative: true })

const fmtRelative = (iso: string) =>
  formatRelativeTime(iso, { fallback: "" })
