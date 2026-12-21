"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import {
  AlertTriangle,
  Download,
  ExternalLink,
  Eye,
  FileText,
  Play,
  Printer,
  RefreshCw,
  Search,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
} from "lucide-react"
import {
  Badge,
  Button,
  DataTable,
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
  PageSection,
  SegmentedControl,
  Select,
  Skeleton,
  StatCard,
  StatusBanner,
  type ColumnDef,
} from "@/components/ui"
import type { Session, Target } from "@/lib/client"
import type { SecurityArea, SecurityPage } from "@/lib/console-views"
import { formatDateTime } from "@/lib/format"
import type { FindingSeverity, RootCauseDeduction } from "@/lib/inspection-scoring"
import {
  describeMonitorStatus,
  fetchMonitorRunDetail,
  fetchMonitorRuns,
  fetchMonitorSchedules,
  triggerMonitorRun,
  type MonitorRunDetailData,
  type MonitorRunRecord,
  type MonitorScheduleRecord,
} from "@/lib/monitor-engine"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { fetchPlatformSkills, type PlatformSkillRecord } from "@/lib/skills-registry"
import {
  SEVERITY_LABELS,
  aggregateSecurityPosture,
  buildSecurityAiAuditPrompt,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
  type SecurityCoverageGapRow,
  type SecurityFindingRow,
  type SecuritySkillDescriptor,
} from "@/lib/security/security-center"
import {
  downloadSecurityReportHtml,
  printSecurityReportPdf,
  renderSecurityReport,
  type SecurityReportTrack,
} from "@/lib/security/security-report"

const SEVERITY_BADGE_VARIANT: Record<FindingSeverity, "danger" | "warning" | "primary" | "default"> = {
  critical: "danger",
  high: "danger",
  medium: "warning",
  low: "primary",
  info: "default",
}

const ORIGIN_LABEL: Record<SecuritySkillDescriptor["origin"], string> = {
  builtin: "内置核心",
  external: "外部插件",
  custom: "自定义技能",
}

export function SecurityCenterHub({
  session,
  targets,
  selectedTarget,
  pluginState,
  page,
  onPage,
  onOpenPlugin,
  onOpenInspectionRun,
  onOpenAskWithPrompt,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  pluginState?: PluginStateResponse | null
  page: SecurityPage
  onPage: (next: SecurityPage) => void
  onOpenPlugin?: (pluginId: string) => void
  onOpenInspectionRun?: (runId: string) => void
  onOpenAskWithPrompt?: (prompt: string) => void
}) {
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [platformSkills, setPlatformSkills] = useState<PlatformSkillRecord[]>([])
  const [schedules, setSchedules] = useState<MonitorScheduleRecord[]>([])
  const [runs, setRuns] = useState<MonitorRunRecord[]>([])
  const [runDetails, setRunDetails] = useState<MonitorRunDetailData[]>([])
  const [targetFilter, setTargetFilter] = useState<string>("all")
  const [severityFilter, setSeverityFilter] = useState<string>("all")
  const [skillFilter, setSkillFilter] = useState<string>("all")
  const [findingQuery, setFindingQuery] = useState("")
  const [skillQuery, setSkillQuery] = useState("")
  const [triggeringSlug, setTriggeringSlug] = useState<string | null>(null)
  const [reportTrack, setReportTrack] = useState<SecurityReportTrack>("technical")
  const [reportSkillScope, setReportSkillScope] = useState<string>("all")
  const [reportTitle, setReportTitle] = useState("")
  const [reportOrg, setReportOrg] = useState("")
  const [previewOpen, setPreviewOpen] = useState(false)

  const activeSection: SecurityArea = page.section ?? "overview"

  const onlineTargets = useMemo(
    () => targets.filter((t) => t.status !== "offline"),
    [targets],
  )

  const loadData = useCallback(
    async (signal?: AbortSignal, mode: "initial" | "refresh" = "initial") => {
      if (mode === "initial") setLoading(true)
      else setRefreshing(true)
      setError("")
      try {
        const [skillsRes, schedRes, runsRes] = await Promise.all([
          fetchPlatformSkills(session, { category: "security" }, signal).catch(() => ({
            skills: [] as PlatformSkillRecord[],
          })),
          fetchMonitorSchedules(session, signal).catch(() => ({
            schedules: [] as MonitorScheduleRecord[],
            defaults: {},
          })),
          fetchMonitorRuns(session, { limit: 60 }, signal),
        ])
        if (signal?.aborted) return
        const nextPlatformSkills = skillsRes.skills ?? []
        const nextSchedules = schedRes.schedules ?? []
        const nextRuns = runsRes.runs ?? []
        setPlatformSkills(nextPlatformSkills)
        setSchedules(nextSchedules)
        setRuns(nextRuns)

        const discovered = discoverSecuritySkills(pluginState, nextPlatformSkills)
        const slugSet = new Set(discovered.map((s) => s.slug))
        const latestIds = selectLatestRunIdsPerSkill(nextRuns, slugSet, 10)
        if (latestIds.length === 0) {
          setRunDetails([])
          return
        }
        const detailResults = await Promise.all(
          latestIds.map((id) => fetchMonitorRunDetail(session, id, signal).catch(() => null)),
        )
        if (signal?.aborted) return
        setRunDetails(detailResults.filter((item): item is MonitorRunDetailData => Boolean(item)))
      } catch (err) {
        if (signal?.aborted) return
        setError(err instanceof Error ? err.message : "加载 DoSecurity 安全中心数据失败")
      } finally {
        if (!signal?.aborted) {
          setLoading(false)
          setRefreshing(false)
        }
      }
    },
    [pluginState, session],
  )

  useEffect(() => {
    const controller = new AbortController()
    void loadData(controller.signal, "initial")
    return () => controller.abort()
  }, [loadData])

  const discoveredSkills = useMemo(
    () => discoverSecuritySkills(pluginState, platformSkills),
    [platformSkills, pluginState],
  )

  const posture = useMemo(
    () =>
      aggregateSecurityPosture({
        skills: discoveredSkills,
        schedules,
        runs,
        runDetails,
        targetFilter: targetFilter === "all" ? undefined : targetFilter,
      }),
    [discoveredSkills, runDetails, runs, schedules, targetFilter],
  )

  const reportPosture = useMemo(
    () =>
      reportSkillScope === "all"
        ? posture
        : aggregateSecurityPosture({
            skills: discoveredSkills,
            schedules,
            runs,
            runDetails,
            targetFilter: targetFilter === "all" ? undefined : targetFilter,
            selectedSkillSlugs: [reportSkillScope],
          }),
    [discoveredSkills, posture, reportSkillScope, runDetails, runs, schedules, targetFilter],
  )

  const renderedReport = useMemo(
    () =>
      renderSecurityReport(reportPosture, {
        track: reportTrack,
        title: reportTitle || undefined,
        organization: reportOrg || undefined,
        scopeLabel:
          targetFilter === "all"
            ? reportSkillScope === "all"
              ? "全量已授权目标与 DoSecurity 安全技能族"
              : `全量已授权目标 · ${reportPosture.skills[0]?.name || reportSkillScope}`
            : `${targetFilter} · ${reportSkillScope === "all" ? "全部安全技能" : reportPosture.skills[0]?.name || reportSkillScope}`,
      }),
    [reportOrg, reportPosture, reportSkillScope, reportTitle, reportTrack, targetFilter],
  )

  const filteredFindings = useMemo(() => {
    const q = findingQuery.trim().toLowerCase()
    return posture.findings.filter((item) => {
      if (severityFilter !== "all" && item.severity !== severityFilter) return false
      if (skillFilter !== "all" && item.skillSlug !== skillFilter) return false
      if (!q) return true
      return (
        item.title.toLowerCase().includes(q) ||
        item.asset.toLowerCase().includes(q) ||
        item.root_cause.toLowerCase().includes(q) ||
        item.skillName.toLowerCase().includes(q) ||
        item.evidence.toLowerCase().includes(q)
      )
    })
  }, [findingQuery, posture.findings, severityFilter, skillFilter])

  const filteredSkills = useMemo(() => {
    const q = skillQuery.trim().toLowerCase()
    if (!q) return posture.skills
    return posture.skills.filter(
      (sk) =>
        sk.name.toLowerCase().includes(q) ||
        sk.slug.toLowerCase().includes(q) ||
        sk.description.toLowerCase().includes(q),
    )
  }, [posture.skills, skillQuery])

  async function handleRunSkillNow(skill: SecuritySkillDescriptor) {
    if (triggeringSlug) return
    setTriggeringSlug(skill.slug)
    setError("")
    setNotice("")
    try {
      const targetScope =
        targetFilter !== "all"
          ? targets.find((t) => t.key === targetFilter)
          : selectedTarget && selectedTarget.status !== "offline"
            ? selectedTarget
            : undefined
      const payload = targetScope
        ? {
            scope_mode: "targets",
            targets: [{ cluster: targetScope.cluster, instance: targetScope.instance }],
            skills: [skill.slug],
          }
        : {
            scope_mode: "all_online",
            skills: [skill.slug],
          }
      const res = await triggerMonitorRun(session, payload)
      setNotice(`已触发「${skill.name}」安全巡检（运行编号 ${res.run.id}），正在刷新最新结果。`)
      await loadData(undefined, "refresh")
    } catch (err) {
      setError(err instanceof Error ? err.message : `触发「${skill.name}」失败`)
    } finally {
      setTriggeringSlug(null)
    }
  }

  function handleLaunchAiAudit(finding?: SecurityFindingRow) {
    if (!onOpenAskWithPrompt) return
    const prompt = buildSecurityAiAuditPrompt({
      targetLabel: targetFilter === "all" ? selectedTarget?.key || "全量已授权目标" : targetFilter,
      posture,
      focusFinding: finding,
    })
    onOpenAskWithPrompt(prompt)
  }

  const deductionColumns = useMemo<ColumnDef<RootCauseDeduction>[]>(
    () => [
      {
        accessorKey: "label",
        header: "风险根因归类",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <DataTableEllipsis maxWidth="lg" className="font-medium text-foreground">
              {row.original.label}
            </DataTableEllipsis>
            <DataTableEllipsis maxWidth="md" mono className="text-2xs text-muted-foreground">
              {row.original.root_cause}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "severity",
        header: "最高级别",
        cell: ({ row }) => (
          <Badge variant={SEVERITY_BADGE_VARIANT[row.original.severity]}>
            {SEVERITY_LABELS[row.original.severity]}
          </Badge>
        ),
      },
      {
        accessorKey: "count",
        header: "命中项数",
        cell: ({ row }) => <span className="font-mono text-xs">{row.original.count} 项</span>,
      },
      {
        accessorKey: "penalty",
        header: "封顶扣分",
        cell: ({ row }) => (
          <span className="font-mono text-xs text-destructive">
            -{row.original.penalty} 分{row.original.capped ? "（已封顶）" : ""}
          </span>
        ),
      },
    ],
    [],
  )

  const gapColumns = useMemo<ColumnDef<SecurityCoverageGapRow>[]>(
    () => [
      {
        accessorKey: "skillName",
        header: "来源安全技能",
        cell: ({ row }) => <DataTableEllipsis maxWidth="sm">{row.original.skillName}</DataTableEllipsis>,
      },
      {
        accessorKey: "module",
        header: "未覆盖模块",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="sm" mono className="text-xs">
            {row.original.module}
          </DataTableEllipsis>
        ),
      },
      {
        accessorKey: "reason",
        header: "缺口原因",
        cell: ({ row }) => <DataTableEllipsis maxWidth="lg">{row.original.reason}</DataTableEllipsis>,
      },
      {
        accessorKey: "impact",
        header: "评估边界影响",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="xl" className="text-muted-foreground">
            {row.original.impact}
          </DataTableEllipsis>
        ),
      },
    ],
    [],
  )

  const recentRunColumns = useMemo<ColumnDef<MonitorRunRecord>[]>(
    () => [
      {
        accessorKey: "id",
        header: "执行编号",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="sm" mono className="text-xs">
            {row.original.id}
          </DataTableEllipsis>
        ),
      },
      {
        accessorKey: "skills",
        header: "安全技能",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="md">
            {(row.original.skills ?? []).join(", ") || "—"}
          </DataTableEllipsis>
        ),
      },
      {
        accessorKey: "status",
        header: "状态",
        cell: ({ row }) => {
          const st = describeMonitorStatus(row.original.status)
          return <Badge variant={st.variant}>{st.label}</Badge>
        },
      },
      {
        accessorKey: "summary",
        header: "摘要",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="xl" className="text-muted-foreground">
            {row.original.summary || `检查通过 ${row.original.passed_checks} · 告警 ${row.original.warning_checks} · 失败 ${row.original.failed_checks}`}
          </DataTableEllipsis>
        ),
      },
      {
        accessorKey: "finished_at_ms",
        header: "完成时间",
        cell: ({ row }) => (
          <span className="whitespace-nowrap font-mono text-xs text-muted-foreground">
            {formatDateTime(row.original.finished_at_ms || row.original.started_at_ms, { unit: "ms" })}
          </span>
        ),
      },
      {
        id: "actions",
        header: "操作",
        meta: { sticky: "right", align: "right" },
        cell: ({ row }) => (
          <DataTableRowActions
            primary={
              onOpenInspectionRun
                ? [
                    {
                      label: "查看明细",
                      variant: "ghost",
                      onClick: () => onOpenInspectionRun(row.original.id),
                    },
                  ]
                : []
            }
          />
        ),
      },
    ],
    [onOpenInspectionRun],
  )

  const findingColumns = useMemo<ColumnDef<SecurityFindingRow>[]>(
    () => [
      {
        accessorKey: "severity",
        header: "级别 / 优先级",
        cell: ({ row }) => (
          <div className="flex items-center gap-1.5">
            <Badge variant={SEVERITY_BADGE_VARIANT[row.original.severity]}>
              {SEVERITY_LABELS[row.original.severity]}
            </Badge>
            <span className="font-mono text-2xs text-muted-foreground">{row.original.priority}</span>
          </div>
        ),
      },
      {
        accessorKey: "title",
        header: "风险问题与根因",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <DataTableEllipsis maxWidth="lg" className="font-medium text-foreground">
              {row.original.title}
            </DataTableEllipsis>
            <DataTableEllipsis maxWidth="md" mono className="text-2xs text-muted-foreground">
              {row.original.root_cause}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "asset",
        header: "影响资产",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <DataTableEllipsis maxWidth="md" mono className="text-xs">
              {row.original.asset}
            </DataTableEllipsis>
            <DataTableEllipsis maxWidth="sm" className="text-2xs text-muted-foreground">
              目标：{row.original.targetKey}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "skillName",
        header: "来源技能",
        cell: ({ row }) => <Badge variant="outline">{row.original.skillName}</Badge>,
      },
      {
        accessorKey: "evidence",
        header: "脱敏证据与建议",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <DataTableEllipsis maxWidth="lg" mono className="text-2xs text-muted-foreground">
              {row.original.evidence}
            </DataTableEllipsis>
            <DataTableEllipsis maxWidth="lg" className="text-xs text-foreground">
              {row.original.recommendation}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        id: "actions",
        header: "操作",
        meta: { sticky: "right", align: "right" },
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              ...(onOpenAskWithPrompt
                ? [
                    {
                      label: "AI 复核",
                      variant: "primary" as const,
                      onClick: () => handleLaunchAiAudit(row.original),
                    },
                  ]
                : []),
              ...(onOpenInspectionRun
                ? [
                    {
                      label: "原始运行",
                      variant: "ghost" as const,
                      onClick: () => onOpenInspectionRun(row.original.runId),
                    },
                  ]
                : []),
            ]}
          />
        ),
      },
    ],
    [onOpenAskWithPrompt, onOpenInspectionRun],
  )

  const skillColumns = useMemo<ColumnDef<SecuritySkillDescriptor>[]>(
    () => [
      {
        accessorKey: "name",
        header: "安全技能",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.name}
              </DataTableEllipsis>
              <Badge variant={row.original.origin === "builtin" ? "primary" : "outline"}>
                {ORIGIN_LABEL[row.original.origin]}
              </Badge>
            </div>
            <DataTableEllipsis maxWidth="lg" className="text-xs text-muted-foreground">
              {row.original.description || row.original.slug}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "activeScheduleCount",
        header: "定时策略",
        cell: ({ row }) => (
          <span className="font-mono text-xs">
            {row.original.activeScheduleCount} 启用 / {row.original.scheduleCount} 总计
          </span>
        ),
      },
      {
        accessorKey: "latestRun",
        header: "最近扫描状态",
        cell: ({ row }) => {
          const latest = row.original.latestRun
          if (!latest) return <Badge variant="default">待巡检</Badge>
          const st = describeMonitorStatus(latest.status)
          return (
            <div className="flex items-center gap-1.5">
              <Badge variant={st.variant}>{st.label}</Badge>
              <span className="whitespace-nowrap font-mono text-2xs text-muted-foreground">
                {formatDateTime(latest.finished_at_ms || latest.started_at_ms, { unit: "ms" })}
              </span>
            </div>
          )
        },
      },
      {
        accessorKey: "findingCount",
        header: "检出风险 / 盲区",
        cell: ({ row }) => (
          <div className="flex items-center gap-1.5 font-mono text-xs">
            <Badge variant={row.original.criticalHighCount > 0 ? "danger" : row.original.findingCount > 0 ? "warning" : "success"}>
              {row.original.findingCount} 风险
            </Badge>
            {row.original.gapCount > 0 && (
              <Badge variant="outline">{row.original.gapCount} 盲区</Badge>
            )}
          </div>
        ),
      },
      {
        id: "actions",
        header: "操作",
        meta: { sticky: "right", align: "right" },
        cell: ({ row }) => {
          const sk = row.original
          const running = triggeringSlug === sk.slug
          return (
            <DataTableRowActions
              primary={[
                {
                  label: running ? "扫描中…" : "立即扫描",
                  variant: "primary",
                  disabled: !sk.enabled || Boolean(triggeringSlug) || onlineTargets.length === 0,
                  icon: <Play className="size-3" aria-hidden="true" />,
                  onClick: () => void handleRunSkillNow(sk),
                },
                ...(sk.hasWorkbench && sk.pluginId && onOpenPlugin
                  ? [
                      {
                        label: "看板",
                        variant: "ghost" as const,
                        icon: <ExternalLink className="size-3" aria-hidden="true" />,
                        onClick: () => onOpenPlugin(sk.pluginId!),
                      },
                    ]
                  : []),
              ]}
              items={
                sk.latestRun && onOpenInspectionRun
                  ? [
                      {
                        label: "查看最近一次执行报告",
                        onClick: () => onOpenInspectionRun(sk.latestRun!.id),
                      },
                    ]
                  : []
              }
            />
          )
        },
      },
    ],
    [onOpenInspectionRun, onOpenPlugin, onlineTargets.length, triggeringSlug],
  )

  const scoreTone =
    posture.scoreSummary.grade === "A" || posture.scoreSummary.grade === "B"
      ? "success"
      : posture.scoreSummary.grade === "C"
        ? "warning"
        : "danger"

  const critHighCount =
    posture.scoreSummary.severity_counts.critical + posture.scoreSummary.severity_counts.high
  const medLowCount =
    posture.scoreSummary.severity_counts.medium + posture.scoreSummary.severity_counts.low

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-auto p-4">
      <div className="space-y-4">
        <PageHeader
          title="DoSecurity 安全中心"
          badge={
            <Badge variant={scoreTone === "danger" ? "danger" : scoreTone === "warning" ? "warning" : "success"}>
              安全评级 {posture.scoreSummary.grade} · {posture.scoreSummary.score} 分
            </Badge>
          }
          description="统一编排主机安全、Web/Actuator 暴露面与已安装安全插件，聚合根因风险并输出双轨正式安全报告"
          actions={
            <>
              <div className="w-48">
                <Select
                  scale="sm"
                  aria-label="按目标筛选安全态势"
                  value={targetFilter}
                  onChange={(e) => setTargetFilter(e.target.value)}
                >
                  <option value="all">全部已授权目标（{targets.length}）</option>
                  {targets.map((t) => (
                    <option key={t.key} value={t.key}>
                      {t.cluster}/{t.instance}
                      {t.status === "offline" ? "（离线）" : ""}
                    </option>
                  ))}
                </Select>
              </div>
              <Button
                type="button"
                size="sm"
                variant="default"
                disabled={refreshing || loading}
                onClick={() => void loadData(undefined, "refresh")}
              >
                <RefreshCw className={`size-3.5 ${refreshing ? "animate-spin" : ""}`} aria-hidden="true" />
                {refreshing ? "刷新中…" : "刷新"}
              </Button>
              {onOpenAskWithPrompt && (
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  disabled={onlineTargets.length === 0}
                  onClick={() => handleLaunchAiAudit()}
                >
                  <Sparkles className="size-3.5" aria-hidden="true" />
                  AI 五层安全研判
                </Button>
              )}
            </>
          }
        />

        {error && <StatusBanner tone="error">{error}</StatusBanner>}
        {notice && <StatusBanner tone="success">{notice}</StatusBanner>}

        <SegmentedControl
          value={activeSection}
          ariaLabel="DoSecurity 安全中心分栏"
          onChange={(next) => onPage({ section: next })}
          options={[
            { value: "overview", label: "安全态势" },
            { value: "findings", label: `风险与暴露面 (${posture.findings.length})` },
            { value: "skills", label: `安全技能族 (${posture.skills.length})` },
            { value: "reports", label: "双轨安全报告" },
          ]}
        />

        {loading ? (
          <div role="status" aria-label="正在加载 DoSecurity 安全中心" className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            {Array.from({ length: 4 }).map((_, idx) => (
              <Skeleton key={idx} className="h-28 w-full rounded-lg" />
            ))}
          </div>
        ) : activeSection === "overview" ? (
          <div className="space-y-4">
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              <StatCard
                label="综合安全评分（根因封顶）"
                value={`${posture.scoreSummary.score} / 100`}
                detail={`安全评级 ${posture.scoreSummary.grade} 级 · 涉及 ${posture.scannedTargetCount} 个目标`}
                tone={scoreTone}
                icon={<Shield className="size-4" aria-hidden="true" />}
              />
              <StatCard
                label="严重 / 高危风险 (P1)"
                value={critHighCount}
                detail={`严重 ${posture.scoreSummary.severity_counts.critical} 项 · 高危 ${posture.scoreSummary.severity_counts.high} 项`}
                tone={critHighCount > 0 ? "danger" : "success"}
                icon={<ShieldAlert className="size-4" aria-hidden="true" />}
              />
              <StatCard
                label="中危 / 低危基线 (P2/P3)"
                value={medLowCount}
                detail={`中危 ${posture.scoreSummary.severity_counts.medium} 项 · 低危 ${posture.scoreSummary.severity_counts.low} 项`}
                tone={medLowCount > 0 ? "warning" : "default"}
                icon={<AlertTriangle className="size-4" aria-hidden="true" />}
              />
              <StatCard
                label="安全技能与定时覆盖"
                value={`${posture.enabledSkillCount} / ${posture.skills.length}`}
                detail={`启用定时策略 ${posture.activeScheduleCount} 条 · 检测盲区 ${posture.coverageGaps.length} 项`}
                tone={posture.coverageGaps.length > 0 ? "warning" : "primary"}
                icon={<ShieldCheck className="size-4" aria-hidden="true" />}
              />
            </div>

            {posture.scoreSummary.quality_audit.warnings.length > 0 && (
              <StatusBanner tone="warning" compact>
                {posture.scoreSummary.quality_audit.warnings.join("；")}
              </StatusBanner>
            )}

            <PageSection
              title="根因归并扣分明细"
              description="同一根因跨多站点或主机命中时按封顶模型计分，避免单类问题掩盖核心隐患"
            >
              {posture.scoreSummary.deductions.length === 0 ? (
                <EmptyState
                  icon={<ShieldCheck className="size-8" aria-hidden="true" />}
                  title="当前已覆盖安全检查无扣分项"
                  description="若尚未执行安全巡检，请前往「安全技能族」一键发起暴露面或主机安全扫描。"
                  action={
                    <Button size="sm" variant="primary" onClick={() => onPage({ section: "skills" })}>
                      查看安全技能族
                    </Button>
                  }
                />
              ) : (
                <DataTable
                  columns={deductionColumns}
                  data={posture.scoreSummary.deductions}
                  getRowId={(row) => row.root_cause}
                  density="compact"
                />
              )}
            </PageSection>

            {posture.coverageGaps.length > 0 && (
              <PageSection
                title="检测覆盖盲区（诚实边界声明）"
                description="缺少外部工具、站点不可达或达到低速预算上限时记入盲区；盲区绝不视作安全通过"
              >
                <DataTable
                  columns={gapColumns}
                  data={posture.coverageGaps}
                  getRowId={(row) => row.uid}
                  density="compact"
                />
              </PageSection>
            )}

            <PageSection
              title="近期安全巡检执行记录"
              description="展示 DoSecurity 技能族最近执行的只读安全扫描任务"
            >
              {posture.recentRuns.length === 0 ? (
                <EmptyState
                  icon={<Shield className="size-8" aria-hidden="true" />}
                  title="暂无安全巡检执行记录"
                  description="可在「安全技能族」中立即执行主机安全或 Web/Actuator 暴露面巡检。"
                />
              ) : (
                <DataTable
                  columns={recentRunColumns}
                  data={posture.recentRuns.slice(0, 12)}
                  getRowId={(row) => row.id}
                  density="compact"
                />
              )}
            </PageSection>
          </div>
        ) : activeSection === "findings" ? (
          <div className="space-y-4">
            <FilterBar className="justify-between">
              <div className="flex flex-wrap items-center gap-2">
                <div className="w-32">
                  <Select
                    scale="sm"
                    aria-label="按风险级别筛选"
                    value={severityFilter}
                    onChange={(e) => setSeverityFilter(e.target.value)}
                  >
                    <option value="all">全部级别</option>
                    <option value="critical">严重</option>
                    <option value="high">高危</option>
                    <option value="medium">中危</option>
                    <option value="low">低危</option>
                    <option value="info">信息</option>
                  </Select>
                </div>
                <div className="w-48">
                  <Select
                    scale="sm"
                    aria-label="按来源安全技能筛选"
                    value={skillFilter}
                    onChange={(e) => setSkillFilter(e.target.value)}
                  >
                    <option value="all">全部安全技能</option>
                    {posture.skills.map((sk) => (
                      <option key={sk.slug} value={sk.slug}>
                        {sk.name}
                      </option>
                    ))}
                  </Select>
                </div>
              </div>
              <div className="relative w-full sm:w-64">
                <Search
                  className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                  aria-hidden="true"
                />
                <Input
                  scale="sm"
                  value={findingQuery}
                  onChange={(e) => setFindingQuery(e.target.value)}
                  placeholder="搜索风险标题、根因、资产或证据…"
                  aria-label="搜索风险发现"
                  className="pl-8"
                />
              </div>
            </FilterBar>

            {filteredFindings.length === 0 ? (
              <EmptyState
                icon={<ShieldCheck className="size-8" aria-hidden="true" />}
                title={posture.findings.length === 0 ? "暂无跨技能风险发现" : "没有符合筛选条件的风险项"}
                description={
                  posture.findings.length === 0
                    ? "请先在「安全技能族」发起一次主机安全或 Web/Actuator 暴露面巡检。"
                    : "可清空筛选关键词或放宽级别与技能过滤。"
                }
              />
            ) : (
              <DataTable
                columns={findingColumns}
                data={filteredFindings}
                getRowId={(row) => row.uid}
                density="compact"
                paginate
                initialPageSize={20}
              />
            )}
          </div>
        ) : activeSection === "skills" ? (
          <div className="space-y-4">
            <FilterBar className="justify-between">
              <div className="text-xs text-muted-foreground">
                自动聚合所有分类为 <code className="font-mono">security</code> 的内置核心、外部可安装与自定义安全技能（含定时联动与一键触发）
              </div>
              <div className="relative w-full sm:w-64">
                <Search
                  className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                  aria-hidden="true"
                />
                <Input
                  scale="sm"
                  value={skillQuery}
                  onChange={(e) => setSkillQuery(e.target.value)}
                  placeholder="搜索安全技能名称或说明…"
                  aria-label="搜索安全技能"
                  className="pl-8"
                />
              </div>
            </FilterBar>

            {filteredSkills.length === 0 ? (
              <EmptyState
                icon={<Shield className="size-8" aria-hidden="true" />}
                title="未发现匹配的安全技能"
                description="可在插件中心启用内置安全插件，或上传分类为 security 的自定义安全巡检 Skill 包。"
              />
            ) : (
              <DataTable
                columns={skillColumns}
                data={filteredSkills}
                getRowId={(row) => row.slug}
                density="compact"
              />
            )}
          </div>
        ) : (
          <div className="space-y-4">
            <FilterBar className="justify-between gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedControl
                  value={reportTrack}
                  ariaLabel="选择安全报告受众轨道"
                  onChange={setReportTrack}
                  options={[
                    { value: "technical", label: "内部技术复核版" },
                    { value: "notice", label: "对外脱敏通报版" },
                  ]}
                />
                <div className="w-48">
                  <Select
                    scale="sm"
                    aria-label="报告纳入技能范围"
                    value={reportSkillScope}
                    onChange={(e) => setReportSkillScope(e.target.value)}
                  >
                    <option value="all">全部安全技能聚合</option>
                    {posture.skills.map((sk) => (
                      <option key={sk.slug} value={sk.slug}>
                        仅 {sk.name}
                      </option>
                    ))}
                  </Select>
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  onClick={() => setPreviewOpen(true)}
                >
                  <Eye className="size-3.5" aria-hidden="true" />
                  预览报告
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  disabled={renderedReport.qa.status === "blocked"}
                  onClick={() => downloadSecurityReportHtml(renderedReport.html, renderedReport.filename)}
                >
                  <Download className="size-3.5" aria-hidden="true" />
                  下载 HTML 报告
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  disabled={renderedReport.qa.status === "blocked"}
                  onClick={() => {
                    const ok = printSecurityReportPdf(renderedReport.html)
                    if (!ok) setError("浏览器拦截了打印弹窗，请允许弹窗或先下载 HTML 报告后打印为 PDF。")
                  }}
                >
                  <Printer className="size-3.5" aria-hidden="true" />
                  打印 / 导出 A4 PDF
                </Button>
              </div>
            </FilterBar>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label htmlFor="sec-report-title" className="text-xs font-medium text-muted-foreground">
                  报告标题（可选）
                </label>
                <Input
                  id="sec-report-title"
                  scale="sm"
                  value={reportTitle}
                  onChange={(e) => setReportTitle(e.target.value)}
                  placeholder={
                    reportTrack === "notice"
                      ? "默认：信息系统网络安全风险整改通报"
                      : "默认：DoSecurity 安全态势与暴露面技术复核报告"
                  }
                />
              </div>
              <div className="space-y-1">
                <label htmlFor="sec-report-org" className="text-xs font-medium text-muted-foreground">
                  出具单位 / 部门（可选）
                </label>
                <Input
                  id="sec-report-org"
                  scale="sm"
                  value={reportOrg}
                  onChange={(e) => setReportOrg(e.target.value)}
                  placeholder="默认：信息中心 / 安全运维团队"
                />
              </div>
            </div>

            <StatusBanner
              tone={
                renderedReport.qa.status === "blocked"
                  ? "error"
                  : renderedReport.qa.status === "warning"
                    ? "warning"
                    : "success"
              }
            >
              {renderedReport.qa.status === "blocked"
                ? `外发质检拦截：${renderedReport.qa.warnings.join("；")}`
                : reportTrack === "notice"
                  ? `对外脱敏通报版质检通过：已自动脱敏内网 IP、原始 CVE 编号、源码行号与疑似凭据共 ${renderedReport.qa.redactionCount} 处。${renderedReport.qa.warnings.length ? `提示：${renderedReport.qa.warnings.join("；")}` : ""}`
                  : `内部技术复核版质检通过：保留资产地址与脱敏取证便于管理员复核，已拦截敏感凭据模式 ${renderedReport.qa.redactionCount} 处。${renderedReport.qa.warnings.length ? `提示：${renderedReport.qa.warnings.join("；")}` : ""}`}
            </StatusBanner>

            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              <StatCard
                label="报告版本轨道"
                value={reportTrack === "notice" ? "对外脱敏通报版" : "内部技术复核版"}
                detail={renderedReport.filename}
                icon={<FileText className="size-4" aria-hidden="true" />}
              />
              <StatCard
                label="纳入安全评分"
                value={`${reportPosture.scoreSummary.score} (${reportPosture.scoreSummary.grade})`}
                detail={`涵盖 ${reportPosture.skills.length} 个安全技能`}
                tone={scoreTone}
              />
              <StatCard
                label="纳入风险发现"
                value={renderedReport.findingCount}
                detail={`覆盖盲区 ${renderedReport.gapCount} 项（独立声明）`}
                tone={renderedReport.findingCount > 0 ? "warning" : "success"}
              />
              <StatCard
                label="自动脱敏与 QA 门禁"
                value={renderedReport.qa.status === "blocked" ? "已拦截" : "可交付"}
                detail={`脱敏替换 ${renderedReport.qa.redactionCount} 处 · 检出泄露 ${renderedReport.qa.leakedPatterns.length} 处`}
                tone={renderedReport.qa.status === "blocked" ? "danger" : "success"}
              />
            </div>
          </div>
        )}
      </div>

      <Dialog open={previewOpen} onOpenChange={setPreviewOpen}>
        <DialogContent size="xl">
          <DialogHeader>
            <DialogTitle>
              安全报告预览（{reportTrack === "notice" ? "对外脱敏通报版" : "内部技术复核版"}）
            </DialogTitle>
            <DialogDescription>
              沙箱隔离只读预览（禁用脚本执行）；确认无误后可直接下载 HTML 或打印为 A4 PDF。
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="p-0">
            <iframe
              title="DoSecurity 双轨安全报告预览"
              sandbox=""
              srcDoc={renderedReport.html}
              className="h-96 min-h-96 w-full bg-background"
            />
          </DialogBody>
          <DialogFooter>
            <Button type="button" size="sm" variant="default" onClick={() => setPreviewOpen(false)}>
              关闭
            </Button>
            <Button
              type="button"
              size="sm"
              variant="default"
              disabled={renderedReport.qa.status === "blocked"}
              onClick={() => downloadSecurityReportHtml(renderedReport.html, renderedReport.filename)}
            >
              <Download className="size-3.5" aria-hidden="true" />
              下载 HTML
            </Button>
            <Button
              type="button"
              size="sm"
              variant="primary"
              disabled={renderedReport.qa.status === "blocked"}
              onClick={() => {
                const ok = printSecurityReportPdf(renderedReport.html)
                if (!ok) setError("浏览器拦截了打印弹窗，请先下载 HTML 报告后打印为 PDF。")
              }}
            >
              <Printer className="size-3.5" aria-hidden="true" />
              打印 / 导出 A4 PDF
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
