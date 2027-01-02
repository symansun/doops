"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import {
  AlertTriangle,
  ChevronRight,
  Download,
  ExternalLink,
  Eye,
  FileText,
  Layers,
  Play,
  Printer,
  RefreshCw,
  Search,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Zap,
} from "lucide-react"
import { InlineCatalogManager } from "@/components/extensions/plugin-catalog-manager"
import { SecurityAiPlaybookDialog } from "@/components/security/security-ai-dialog"
import {
  SecurityRiskSurfacesView,
  type SecuritySurfaceLens,
} from "@/components/security/security-risk-surfaces"
import { SecurityVulnerabilitiesView } from "@/components/security/security-vulnerabilities"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
import { upsertVulnerability } from "@/lib/security/vulnerabilities"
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
  StatusBanner,
  type ColumnDef,
  ConsolePage,
} from "@/components/ui"
import type { Session, Target } from "@/lib/core/client"
import type { SecurityArea, SecurityPage } from "@/lib/console/console-views"
import { formatDateTime } from "@/lib/core/format"
import type { FindingSeverity, RootCauseDeduction } from "@/lib/monitor/inspection-scoring"
import {
  describeMonitorStatus,
  fetchMonitorRunDetail,
  fetchMonitorRuns,
  fetchMonitorSchedules,
  triggerMonitorRun,
  type MonitorRunDetailData,
  type MonitorRunRecord,
  type MonitorScheduleRecord,
} from "@/lib/monitor/monitor-engine"
import type { PluginStateResponse, SecurityPillar } from "@/lib/plugins/types"
import { fetchPlatformSkills, type PlatformSkillRecord } from "@/lib/extensions/skill-registry"
import {
  createEmptySecurityAssetContext,
  fetchSecurityAssetContext,
  type SecurityAssetContext,
} from "@/lib/security/asset-context"
import {
  SECURITY_PILLAR_META,
  SEVERITY_LABELS,
  aggregateSecurityPosture,
  buildSecurityAiAuditPrompt,
  buildSecurityExecutiveBrief,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
  sliceSecurityPosture,
  type SecurityAiPlaybookKind,
  type SecurityCoverageGapRow,
  type SecurityFindingRow,
  type SecurityOwnerRiskSummary,
  type SecurityPillarSummary,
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

const PILLAR_STATUS_BADGE: Record<
  SecurityPillarSummary["status"],
  { label: string; variant: "danger" | "warning" | "success" | "outline" }
> = {
  critical: { label: "需立即处置", variant: "danger" },
  warning: { label: "待治理", variant: "warning" },
  pass: { label: "态势正常", variant: "success" },
  uncovered: { label: "待首次采集", variant: "outline" },
}

const ORIGIN_LABEL: Record<SecuritySkillDescriptor["origin"], string> = {
  builtin: "内置核心",
  external: "外部/厂商插件",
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
  onAskAiFollowUp,
  onOpenFileInLibrary,
  onOpenMachineLedger,
  onOpenSystemsLedger,
  onOpenRepositoryCatalog,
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
  onAskAiFollowUp?: (request: AiFollowUpRequest) => void
  onOpenFileInLibrary?: (path: string, target?: Target | null) => void
  onOpenMachineLedger?: (machineId?: string) => void
  onOpenSystemsLedger?: () => void
  onOpenRepositoryCatalog?: () => void
}) {
  const [vulnOpenCount, setVulnOpenCount] = useState<number | null>(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [platformSkills, setPlatformSkills] = useState<PlatformSkillRecord[]>([])
  const [schedules, setSchedules] = useState<MonitorScheduleRecord[]>([])
  const [runs, setRuns] = useState<MonitorRunRecord[]>([])
  const [runDetails, setRunDetails] = useState<MonitorRunDetailData[]>([])
  const [assetContext, setAssetContext] = useState<SecurityAssetContext>(() =>
    createEmptySecurityAssetContext(),
  )

  const [targetFilter, setTargetFilter] = useState<string>("all")
  const [severityFilter, setSeverityFilter] = useState<string>("all")
  const [pillarFilter, setPillarFilter] = useState<string>("all")
  const [skillFilter, setSkillFilter] = useState<string>("all")
  const [exposureOnly, setExposureOnly] = useState<string>("all")
  const [findingQuery, setFindingQuery] = useState("")
  const [skillQuery, setSkillQuery] = useState("")
  const [skillPillarFilter, setSkillPillarFilter] = useState<string>("all")
  const [triggeringSlug, setTriggeringSlug] = useState<string | null>(null)
  const surfaceLens: SecuritySurfaceLens = page.lens ?? "web"
  const updateSurfaceLens = useCallback(
    (next: SecuritySurfaceLens) => {
      onPage(next === "web" ? { section: "surfaces" } : { section: "surfaces", lens: next })
    },
    [onPage],
  )

  // Report Center controls
  const [reportTrack, setReportTrack] = useState<SecurityReportTrack>("technical")
  const [reportSliceMode, setReportSliceMode] = useState<"global" | "pillar" | "system" | "owner" | "skill">("global")
  const [reportSliceValue, setReportSliceValue] = useState<string>("all")
  const [reportTitle, setReportTitle] = useState("")
  const [reportOrg, setReportOrg] = useState("")
  const [previewOpen, setPreviewOpen] = useState(false)

  // AI Playbook dialog
  const [aiDialogOpen, setAiDialogOpen] = useState(false)
  const [aiDialogKind, setAiDialogKind] = useState<SecurityAiPlaybookKind>("vuln_hunt")
  const [aiDialogAsset, setAiDialogAsset] = useState("")

  const activeSection: SecurityArea = page.section ?? "overview"
  const onlineTargets = useMemo(() => targets.filter((t) => t.status !== "offline"), [targets])

  const loadData = useCallback(
    async (signal?: AbortSignal, mode: "initial" | "refresh" = "initial") => {
      if (mode === "initial") setLoading(true)
      else setRefreshing(true)
      setError("")
      try {
        const [skillsRes, schedRes, runsRes, nextAssetContext] = await Promise.all([
          fetchPlatformSkills(session, { category: "security" }, signal).catch(() => ({
            skills: [] as PlatformSkillRecord[],
          })),
          fetchMonitorSchedules(session, signal).catch(() => ({
            schedules: [] as MonitorScheduleRecord[],
            defaults: {},
          })),
          fetchMonitorRuns(session, { limit: 200 }, signal),
          fetchSecurityAssetContext(signal).catch(() => createEmptySecurityAssetContext()),
        ])
        if (signal?.aborted) return

        const nextPlatformSkills = skillsRes.skills ?? []
        const nextSchedules = schedRes.schedules ?? []
        const nextRuns = runsRes.runs ?? []
        setPlatformSkills(nextPlatformSkills)
        setSchedules(nextSchedules)
        setRuns(nextRuns)
        setAssetContext(nextAssetContext)

        const discovered = discoverSecuritySkills(pluginState, nextPlatformSkills)
        const slugSet = new Set(discovered.map((s) => s.slug))
        const latestIds = selectLatestRunIdsPerSkill(nextRuns, slugSet, 18)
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
        assetContext,
        targetFilter: targetFilter === "all" ? undefined : targetFilter,
      }),
    [assetContext, discoveredSkills, runDetails, runs, schedules, targetFilter],
  )

  const isRuleSchema = (sc: { fields: Array<{ type: string }> }) =>
    !sc.fields.some((f) => f.type === "ip" || f.type === "host") &&
    sc.fields.some((f) => f.type === "path" || f.type === "port")

  const ruleSchemasSkills = useMemo(
    () =>
      posture.skills
        .map((sk) => ({
          ...sk,
          ruleSchemas: sk.catalogSchemas.filter((sc) => isRuleSchema(sc)),
        }))
        .filter((sk) => sk.ruleSchemas.length > 0),
    [posture.skills],
  )
  const deviceCatalogSkills = useMemo(
    () =>
      posture.skills
        .map((sk) => ({
          ...sk,
          deviceSchemas: sk.catalogSchemas.filter((sc) => !isRuleSchema(sc)),
        }))
        .filter((sk) => sk.deviceSchemas.length > 0),
    [posture.skills],
  )

  const reportDepartmentUnselected =
    (reportSliceMode === "owner" || reportSliceMode === "system") &&
    (!reportSliceValue || reportSliceValue === "all")

  const reportPosture = useMemo(() => {
    if (reportSliceMode === "global" || !reportSliceValue || reportSliceValue === "all") return posture
    if (reportSliceMode === "pillar") {
      return sliceSecurityPosture(posture, { pillar: reportSliceValue as SecurityPillar })
    }
    if (reportSliceMode === "skill") {
      return sliceSecurityPosture(posture, { skillSlug: reportSliceValue })
    }
    if (reportSliceMode === "owner") {
      return sliceSecurityPosture(posture, { owner: reportSliceValue })
    }
    if (reportSliceMode === "system") {
      return sliceSecurityPosture(posture, { systemName: reportSliceValue })
    }
    return posture
  }, [posture, reportSliceMode, reportSliceValue])

  const reportScopeLabel = useMemo(() => {
    const targetPrefix = targetFilter === "all" ? "全量已授权目标" : targetFilter
    if (reportSliceMode === "owner" && (!reportSliceValue || reportSliceValue === "all")) {
      return `${targetPrefix} · 请先选定归属部门`
    }
    if (reportSliceMode === "system" && (!reportSliceValue || reportSliceValue === "all")) {
      return `${targetPrefix} · 请先选定业务系统`
    }
    if (reportSliceMode === "global" || !reportSliceValue || reportSliceValue === "all") {
      return `${targetPrefix} · 四大安全支柱全量态势`
    }
    if (reportSliceMode === "pillar") {
      return `${targetPrefix} · ${SECURITY_PILLAR_META[reportSliceValue as SecurityPillar]?.label ?? reportSliceValue}`
    }
    if (reportSliceMode === "skill") {
      const sk = posture.skills.find((s) => s.slug === reportSliceValue)
      return `${targetPrefix} · ${sk?.name || reportSliceValue}`
    }
    if (reportSliceMode === "owner") return `${targetPrefix} · 归属部门：${reportSliceValue}`
    return `${targetPrefix} · 业务系统：${reportSliceValue}`
  }, [posture.skills, reportSliceMode, reportSliceValue, targetFilter])

  const reportScopeSlug = useMemo(() => {
    if (reportSliceMode === "global" || !reportSliceValue || reportSliceValue === "all") return "global"
    return `${reportSliceMode}-${reportSliceValue}`
  }, [reportSliceMode, reportSliceValue])

  const renderedReport = useMemo(
    () =>
      renderSecurityReport(reportPosture, {
        track: reportTrack,
        title: reportTitle || undefined,
        organization: reportOrg || undefined,
        scopeLabel: reportScopeLabel,
        scopeSlug: reportScopeSlug,
      }),
    [reportOrg, reportPosture, reportScopeLabel, reportScopeSlug, reportTitle, reportTrack],
  )

  const filteredFindings = useMemo(() => {
    const q = findingQuery.trim().toLowerCase()
    return posture.findings.filter((item) => {
      if (severityFilter === "critical_high" && item.severity !== "critical" && item.severity !== "high") return false
      if (severityFilter !== "all" && severityFilter !== "critical_high" && item.severity !== severityFilter) return false
      if (pillarFilter !== "all" && item.pillar !== pillarFilter) return false
      if (skillFilter !== "all" && item.skillSlug !== skillFilter) return false
      if (exposureOnly === "external" && !item.externalExposed) return false
      if (exposureOnly === "key" && !item.isKeyAsset) return false
      if (!q) return true
      return (
        item.title.toLowerCase().includes(q) ||
        item.asset.toLowerCase().includes(q) ||
        item.root_cause.toLowerCase().includes(q) ||
        item.skillName.toLowerCase().includes(q) ||
        item.businessSystem.toLowerCase().includes(q) ||
        item.owner.toLowerCase().includes(q) ||
        item.evidence.toLowerCase().includes(q)
      )
    })
  }, [exposureOnly, findingQuery, pillarFilter, posture.findings, severityFilter, skillFilter])

  const filteredSkills = useMemo(() => {
    const q = skillQuery.trim().toLowerCase()
    const rankOf = (sk: SecuritySkillDescriptor): number => {
      const st = String(sk.latestRun?.status || "").toLowerCase()
      if (sk.enabled && (st === "failed" || st === "error" || st === "timeout")) return 0
      if (sk.enabled && !sk.latestRun) return 1
      if (sk.criticalHighCount > 0) return 2
      if (sk.findingCount > 0 || sk.gapCount > 0) return 3
      if (sk.enabled) return 4
      return 5
    }
    return posture.skills
      .filter((sk) => {
        if (skillPillarFilter !== "all" && sk.pillar !== skillPillarFilter) return false
        if (!q) return true
        return (
          sk.name.toLowerCase().includes(q) ||
          sk.slug.toLowerCase().includes(q) ||
          sk.description.toLowerCase().includes(q)
        )
      })
      .sort((a, b) => rankOf(a) - rankOf(b) || a.name.localeCompare(b.name, "zh-CN"))
  }, [posture.skills, skillPillarFilter, skillQuery])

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
      const runId = res.run.id
      setNotice(`已启动「${skill.name}」安全扫描（${runId}），正在等待执行结果…`)
      await loadData(undefined, "refresh")

      // Poll up to ~90s for completion and surface exact failure reason inline.
      let finalRun: MonitorRunRecord | null = res.run
      let failedDetail = ""
      for (let attempt = 0; attempt < 18; attempt++) {
        await new Promise((resolve) => setTimeout(resolve, 5000))
        try {
          const detail = await fetchMonitorRunDetail(session, runId)
          if (detail.run.status !== "running") {
            finalRun = detail.run
            const firstErrItem = (detail.items ?? []).find((it) => it.status === "critical" || it.status === "error" || it.status === "failed")
            const firstErrCheck = firstErrItem?.checks?.find((c) => c.status === "critical" || c.status === "error" || c.status === "failed")
            failedDetail = String(firstErrCheck?.detail ?? firstErrItem?.reason ?? "").trim()
            break
          }
        } catch {
          // transient poll failure — retry silently
        }
      }
      await loadData(undefined, "refresh")
      if (finalRun?.status === "failed" || finalRun?.status === "error") {
        setNotice("")
        setError(
          `「${skill.name}」执行失败（${runId}）：${failedDetail || finalRun.summary || "请查看巡检记录了解详情"}`,
        )
      } else if (finalRun && finalRun.status !== "running") {
        setNotice(`「${skill.name}」扫描已完成（${finalRun.summary || finalRun.status}）。`)
      } else {
        setNotice(`「${skill.name}」仍在后台运行（${runId}），稍后可点击「刷新」查看结果。`)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : `触发「${skill.name}」失败`)
    } finally {
      setTriggeringSlug(null)
    }
  }

  function handleLaunchAiAudit(finding?: SecurityFindingRow) {
    if (!onOpenAskWithPrompt) return
    const prompt = buildSecurityAiAuditPrompt({
      targetLabel: targetFilter === "all" ? selectedTarget?.key || "全量已授权范围" : targetFilter,
      posture,
      focusFinding: finding,
    })
    onOpenAskWithPrompt(prompt)
  }

  function openAiPlaybook(kind: SecurityAiPlaybookKind, assetContextText = "") {
    setAiDialogKind(kind)
    setAiDialogAsset(assetContextText)
    setAiDialogOpen(true)
  }

  function handleJumpToSystemReport(systemName: string) {
    setReportSliceMode("system")
    setReportSliceValue(systemName)
    setReportTitle(`${systemName} 安全整改通报`)
    onPage({ section: "reports" })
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
            <div className="font-mono text-xs text-muted-foreground">{row.original.root_cause}</div>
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
        header: "命中数",
        cell: ({ row }) => <span className="font-mono text-xs">{row.original.count} 项</span>,
      },
      {
        accessorKey: "penalty",
        header: "封顶扣分",
        cell: ({ row }) => (
          <div className="flex items-center gap-1.5 font-mono text-xs">
            <span>-{row.original.penalty}</span>
            {row.original.capped && <Badge variant="outline">已封顶</Badge>}
          </div>
        ),
      },
    ],
    [],
  )

  const ownerColumns = useMemo<ColumnDef<SecurityOwnerRiskSummary>[]>(
    () => [
      {
        accessorKey: "owner",
        header: "归属部门 / 负责人",
        cell: ({ row }) => <span className="font-medium text-foreground">{row.original.owner}</span>,
      },
      {
        accessorKey: "affectedObjects",
        header: "涉险对象数",
        cell: ({ row }) => <span className="font-mono text-xs">{row.original.affectedObjects} 处</span>,
      },
      {
        accessorKey: "criticalHighCount",
        header: "高危 / 重点资产风险",
        cell: ({ row }) => (
          <span className={row.original.criticalHighCount > 0 ? "font-mono text-xs font-semibold text-destructive" : "font-mono text-xs text-muted-foreground"}>
            高危+ {row.original.criticalHighCount}（重点 {row.original.keyAssetFindingCount}）
          </span>
        ),
      },
      {
        accessorKey: "findingCount",
        header: "风险合计",
        cell: ({ row }) => <span className="font-mono text-xs">{row.original.findingCount} 项</span>,
      },
      {
        id: "actions",
        header: "操作",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: "部门通报",
                onClick: () => {
                  setReportSliceMode("owner")
                  setReportSliceValue(row.original.owner)
                  setReportTitle(`${row.original.owner} 安全风险整改通报`)
                  onPage({ section: "reports" })
                },
              },
            ]}
          />
        ),
      },
    ],
    [onPage],
  )

  const findingColumns = useMemo<ColumnDef<SecurityFindingRow>[]>(
    () => [
      {
        accessorKey: "severity",
        header: "级别",
        cell: ({ row }) => (
          <div className="flex items-center gap-1.5">
            <Badge variant={SEVERITY_BADGE_VARIANT[row.original.severity]}>
              {SEVERITY_LABELS[row.original.severity]}
            </Badge>
            <span className="font-mono text-xs text-muted-foreground">{row.original.priority}</span>
          </div>
        ),
      },
      {
        accessorKey: "title",
        header: "风险问题与影响对象",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="lg" className="font-medium text-foreground">
                {row.original.title}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
              {row.original.externalExposed && <Badge variant="warning">外网可见</Badge>}
            </div>
            <DataTableEllipsis maxWidth="lg" className="font-mono text-xs text-muted-foreground">
              {row.original.asset}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "pillar",
        header: "支柱 / 来源能力",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <Badge variant="outline">{SECURITY_PILLAR_META[row.original.pillar].shortLabel}</Badge>
            <div className="text-muted-foreground">{row.original.skillName}</div>
          </div>
        ),
      },
      {
        accessorKey: "evidence",
        header: "脱敏取证",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="lg" className="font-mono text-xs text-muted-foreground">
            {row.original.evidence}
          </DataTableEllipsis>
        ),
      },
      {
        accessorKey: "recommendation",
        header: "加固建议",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="lg" className="text-xs text-muted-foreground">
            {row.original.recommendation}
          </DataTableEllipsis>
        ),
      },
      {
        id: "actions",
        header: "操作",
        cell: ({ row }) => {
          const matchingSkill = posture.skills.find((s) => s.slug === row.original.skillSlug)
          return (
            <DataTableRowActions
              primary={
                onOpenAskWithPrompt
                  ? [{ label: "AI 复核", onClick: () => handleLaunchAiAudit(row.original) }]
                  : []
              }
              items={[
                ...(matchingSkill && onlineTargets.length > 0
                  ? [{ label: "定向复测", onClick: () => void handleRunSkillNow(matchingSkill) }]
                  : []),
                ...(onOpenMachineLedger && row.original.machineAssetId
                  ? [{ label: "在机器资产中打开", onClick: () => onOpenMachineLedger(row.original.machineAssetId!) }]
                  : []),
                ...(onOpenInspectionRun
                  ? [{ label: "查看巡检", onClick: () => onOpenInspectionRun(row.original.runId) }]
                  : []),
                {
                  label: "转入漏洞管理",
                  onClick: () => {
                    const f = row.original
                    const [fCluster = "", fInstance = ""] = (f.targetKey || "").split("/")
                    void upsertVulnerability(
                      session,
                      {
                        title: f.title,
                        severity: f.severity,
                        status: "open",
                        asset_name: f.asset || f.targetKey,
                        asset_kind: f.machineAssetId ? "machine" : "other",
                        business_system: f.businessSystem || "",
                        owner: f.owner || "",
                        summary: f.evidence || f.title,
                        remediation: f.recommendation || "",
                        source_type: "internal_scan",
                        source_report: `${f.skillName} (#${f.runId})`,
                        verified_run_id: "",
                        cluster: fCluster,
                        instance: fInstance,
                      },
                      { action: "promoted_from_finding", note: `从巡检发现 #${f.runId} 转入漏洞跟踪` },
                    )
                      .then(() => {
                        setNotice(`已将「${f.title}」转入漏洞管理台账`)
                      })
                      .catch((err: unknown) => {
                        setError(err instanceof Error ? err.message : String(err))
                      })
                  },
                },
              ]}
            />
          )
        },
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [onOpenAskWithPrompt, onOpenInspectionRun, onOpenMachineLedger, onlineTargets.length, posture.skills],
  )

  const gapColumns = useMemo<ColumnDef<SecurityCoverageGapRow>[]>(
    () => [
      {
        accessorKey: "pillar",
        header: "支柱 / 能力",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <Badge variant="outline">{SECURITY_PILLAR_META[row.original.pillar].shortLabel}</Badge>
            <div className="font-medium text-foreground">{row.original.skillName}</div>
          </div>
        ),
      },
      {
        accessorKey: "module",
        header: "盲区模块",
        cell: ({ row }) => <span className="font-mono text-xs">{row.original.module}</span>,
      },
      {
        accessorKey: "reason",
        header: "未覆盖原因",
        cell: ({ row }) => <DataTableEllipsis maxWidth="lg">{row.original.reason}</DataTableEllipsis>,
      },
      {
        accessorKey: "impact",
        header: "证据边界说明",
        cell: ({ row }) => (
          <DataTableEllipsis maxWidth="lg" className="text-xs text-muted-foreground">
            {row.original.impact}
          </DataTableEllipsis>
        ),
      },
    ],
    [],
  )

  const skillColumns = useMemo<ColumnDef<SecuritySkillDescriptor>[]>(
    () => [
      {
        accessorKey: "name",
        header: "安全能力 / 支柱",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-foreground">{row.original.name}</span>
              <Badge variant="primary">{SECURITY_PILLAR_META[row.original.pillar].shortLabel}</Badge>
              <Badge variant="outline">{ORIGIN_LABEL[row.original.origin]}</Badge>
            </div>
            <DataTableEllipsis maxWidth="lg" className="text-xs text-muted-foreground">
              {row.original.description || row.original.slug}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "latestRun",
        header: "最近扫描态",
        cell: ({ row }) => {
          const run = row.original.latestRun
          if (!run) return <Badge variant="outline">尚未执行</Badge>
          const desc = describeMonitorStatus(run.status)
          return (
            <div className="space-y-0.5">
              <Badge variant={desc.variant}>{desc.label}</Badge>
              <div className="text-xs text-muted-foreground">
                {formatDateTime(run.finished_at_ms || run.started_at_ms)}
              </div>
            </div>
          )
        },
      },
      {
        accessorKey: "activeScheduleCount",
        header: "定时计划",
        cell: ({ row }) => (
          <span className="font-mono text-xs">
            {row.original.activeScheduleCount} / {row.original.scheduleCount} 生效
          </span>
        ),
      },
      {
        accessorKey: "findingCount",
        header: "风险 / 盲区",
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              风险 {row.original.findingCount}（高危+ {row.original.criticalHighCount}）
            </span>
            {row.original.gapCount > 0 && <span className="ml-2 text-muted-foreground">盲区 {row.original.gapCount}</span>}
          </div>
        ),
      },
      {
        id: "actions",
        header: "操作",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: triggeringSlug === row.original.slug ? "执行中…" : "立即扫描",
                disabled: !row.original.enabled || triggeringSlug !== null || onlineTargets.length === 0,
                onClick: () => void handleRunSkillNow(row.original),
              },
            ]}
            items={
              row.original.hasWorkbench && row.original.pluginId && onOpenPlugin
                ? [{ label: "打开工作台", onClick: () => onOpenPlugin(row.original.pluginId!) }]
                : []
            }
          />
        ),
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [onOpenPlugin, onlineTargets.length, triggeringSlug],
  )

  const score = posture.scoreSummary
  const brief = useMemo(() => buildSecurityExecutiveBrief(posture), [posture])
  const critHigh = brief.criticalHighCount
  const cov = posture.surfaces.coverage
  const defenseAlertCount = posture.pillars.find((p) => p.pillar === "defense")?.findingCount ?? 0
  const failedSkills = useMemo(
    () =>
      posture.skills.filter((s) => {
        const st = String(s.latestRun?.status || "").toLowerCase()
        return s.enabled && (st === "failed" || st === "error" || st === "timeout")
      }),
    [posture.skills],
  )
  const reportCov = reportPosture.surfaces.coverage
  const reportIncludesRuntime = reportPosture.skills.some((s) => s.pillar === "runtime" && s.enabled)

  const verdictToneClasses =
    brief.level === "critical"
      ? "border-destructive/40 bg-destructive/5"
      : brief.level === "incomplete" || brief.level === "warning"
        ? "border-warning/40 bg-warning/5"
        : brief.level === "healthy"
          ? "border-success/35 bg-success/5"
          : "border-border bg-card"

  const gradeBadgeVariant: "danger" | "warning" | "success" | "outline" =
    brief.level === "critical"
      ? "danger"
      : brief.level === "incomplete" || brief.level === "warning"
        ? "warning"
        : brief.level === "healthy"
          ? "success"
          : "outline"

  const gradeBadgeLabel =
    brief.level === "incomplete"
      ? brief.hostCoveragePct !== null
        ? `评估不完整 · 主机覆盖 ${brief.hostCoveragePct}%`
        : "评估不完整"
      : brief.level === "uncovered"
        ? "待首次采集"
        : brief.hostCoveragePct !== null && brief.hostCoveragePct < 50
          ? `${score.grade} 级 · ${score.score} 分（覆盖 ${brief.hostCoveragePct}%）`
          : `${score.grade} 级 · ${score.score} 分`

  return (
    <ConsolePage>
      <div className="space-y-5">
        <PageHeader
          title="DoSecurity 安全中心"
          badge={
            posture.lastCollectedAtMs ? (
              <Badge variant="outline">最近采集：{formatDateTime(posture.lastCollectedAtMs)}</Badge>
            ) : undefined
          }
          actions={
            <div className="flex flex-wrap items-center gap-2">
              <Select
                scale="sm"
                aria-label="按目标范围筛选"
                value={targetFilter}
                onChange={(e) => setTargetFilter(e.target.value)}
              >
                <option value="all">全部已授权目标 ({targets.length})</option>
                {targets.map((t) => (
                  <option key={t.key} value={t.key}>
                    {t.key}
                    {t.status === "offline" ? "（离线）" : ""}
                  </option>
                ))}
              </Select>
              {onOpenAskWithPrompt && (
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  onClick={() => openAiPlaybook("vuln_hunt")}
                >
                  <Sparkles className="size-3.5" aria-hidden="true" />
                  AI 安全副驾
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="default"
                disabled={refreshing}
                onClick={() => void loadData(undefined, "refresh")}
              >
                <RefreshCw className={`size-3.5 ${refreshing ? "animate-spin" : ""}`} aria-hidden="true" />
                刷新
              </Button>
            </div>
          }
        />

        <SegmentedControl<SecurityArea>
          ariaLabel="DoSecurity 安全中心视图"
          value={activeSection}
          onChange={(section) => onPage({ section })}
          className="flex-wrap"
          options={[
            { value: "overview", label: "全局态势", icon: <Shield className="size-3.5" aria-hidden="true" /> },
            { value: "surfaces", label: "按对象查看", icon: <Layers className="size-3.5" aria-hidden="true" /> },
            { value: "findings", label: `巡检风险发现 (${posture.findings.length})`, icon: <ShieldAlert className="size-3.5" aria-hidden="true" /> },
            {
              value: "vulnerabilities",
              label: vulnOpenCount !== null ? `漏洞管理 (${vulnOpenCount})` : "漏洞管理",
              icon: <ShieldCheck className="size-3.5" aria-hidden="true" />,
            },
            { value: "skills", label: `能力与规则 (${posture.skills.length})`, icon: <Play className="size-3.5" aria-hidden="true" /> },
            { value: "reports", label: "报告中心", icon: <FileText className="size-3.5" aria-hidden="true" /> },
          ]}
        />

        {error && <StatusBanner tone="error">{error}</StatusBanner>}
        {notice && <StatusBanner tone="success">{notice}</StatusBanner>}

        {loading ? (
          <div className="space-y-3">
            <Skeleton className="h-28 w-full" />
            <Skeleton className="h-44 w-full" />
          </div>
        ) : activeSection === "overview" ? (
          <div className="space-y-5">
            <section
              aria-label="安全态势一句话研判"
              className={`space-y-3 rounded-xl border p-4 ${verdictToneClasses}`}
            >
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0 basis-full space-y-1 sm:flex-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge variant={gradeBadgeVariant}>
                      {gradeBadgeLabel}
                    </Badge>
                    {brief.level === "critical" && (
                      <Badge variant="danger">
                        <AlertTriangle className="mr-1 size-3" aria-hidden="true" />
                        紧急待处置
                      </Badge>
                    )}
                    {brief.level === "incomplete" && (
                      <Badge variant="warning">
                        <AlertTriangle className="mr-1 size-3" aria-hidden="true" />
                        覆盖率不足
                      </Badge>
                    )}
                    <h2 className="text-sm font-semibold text-foreground sm:text-base">
                      {brief.headline}
                    </h2>
                  </div>
                  <p className="text-xs text-muted-foreground">{brief.subline}</p>
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-2">
                  {brief.topUrgent[0] && onOpenAskWithPrompt ? (
                    <Button
                      type="button"
                      size="sm"
                      variant={brief.level === "critical" ? "danger" : "primary"}
                      onClick={() => handleLaunchAiAudit(brief.topUrgent[0])}
                    >
                      <Sparkles className="size-3.5" aria-hidden="true" />
                      复核首条风险
                    </Button>
                  ) : (
                    <Button
                      type="button"
                      size="sm"
                      variant="primary"
                      onClick={() => onPage({ section: "skills" })}
                    >
                      <Play className="size-3.5" aria-hidden="true" />
                      发起安全扫描
                    </Button>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant="default"
                    onClick={() => {
                      setReportTrack("notice")
                      onPage({ section: "reports" })
                    }}
                  >
                    <FileText className="size-3.5" aria-hidden="true" />
                    导出脱敏通报
                  </Button>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2 border-t border-border/50 pt-3">
                <button
                  type="button"
                  onClick={() => {
                    setSeverityFilter(critHigh > 0 ? "critical_high" : "all")
                    setPillarFilter("all")
                    onPage({ section: "findings" })
                  }}
                  className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition-colors ${
                    critHigh > 0
                      ? "border-destructive/40 bg-destructive/10 text-destructive hover:bg-destructive/15"
                      : "border-border bg-background/80 text-foreground hover:bg-muted/60"
                  }`}
                >
                  <span>P0/P1 高危</span>
                  <span className="font-mono font-semibold">{critHigh}</span>
                  <ChevronRight className="size-3 opacity-70" aria-hidden="true" />
                </button>
                <button
                  type="button"
                  onClick={() => updateSurfaceLens("web")}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-background/80 px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-muted/60"
                >
                  <span>对外暴露面</span>
                  <span className="font-mono font-semibold">{cov.externalExposedWebsites} 站</span>
                  {cov.atRiskWebsites > 0 && (
                    <span className="font-mono text-destructive">涉险 {cov.atRiskWebsites}</span>
                  )}
                  <ChevronRight className="size-3 opacity-70" aria-hidden="true" />
                </button>
                <button
                  type="button"
                  onClick={() => updateSurfaceLens("hosts")}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-background/80 px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-muted/60"
                >
                  <span>涉险主机</span>
                  <span className={`font-mono font-semibold ${cov.atRiskHosts > 0 ? "text-destructive" : ""}`}>
                    {cov.atRiskHosts} 台
                  </span>
                  {cov.totalHostsInCmdb > 0 && (
                    <span className="font-mono text-muted-foreground">
                      覆盖 {cov.scannedHosts}/{cov.totalHostsInCmdb}
                    </span>
                  )}
                  <ChevronRight className="size-3 opacity-70" aria-hidden="true" />
                </button>
                <button
                  type="button"
                  onClick={() => updateSurfaceLens("defenses")}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-background/80 px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-muted/60"
                >
                  <span>安全防线</span>
                  <span className="font-mono font-semibold">
                    {cov.activeDefenses}/{cov.totalDefenses}
                  </span>
                  {defenseAlertCount > 0 && (
                    <span className="font-mono text-warning">告警 {defenseAlertCount}</span>
                  )}
                  <ChevronRight className="size-3 opacity-70" aria-hidden="true" />
                </button>
                {posture.coverageGaps.length > 0 && (
                  <button
                    type="button"
                    onClick={() => onPage({ section: "findings" })}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-warning/40 bg-warning/10 px-2.5 py-1 text-xs font-medium text-warning transition-colors hover:bg-warning/15"
                  >
                    <span>检测盲区</span>
                    <span className="font-mono font-semibold">{posture.coverageGaps.length} 项</span>
                    <ChevronRight className="size-3 opacity-70" aria-hidden="true" />
                  </button>
                )}
              </div>
            </section>

            <PageSection
              title="此刻最需优先处置"
              actions={
                posture.findings.length > 0 ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      setSeverityFilter("all")
                      setPillarFilter("all")
                      onPage({ section: "findings" })
                    }}
                  >
                    查看全部风险发现 ({posture.findings.length})
                    <ChevronRight className="size-3.5" aria-hidden="true" />
                  </Button>
                ) : undefined
              }
            >
              {brief.topUrgent.length === 0 ? (
                brief.level === "incomplete" || brief.level === "uncovered" || failedSkills.length > 0 || posture.coverageGaps.length > 0 ? (
                  <EmptyState
                    icon={<AlertTriangle className="size-8 text-warning" aria-hidden="true" />}
                    title={
                      failedSkills.length > 0
                        ? `${failedSkills.length} 项安全检查最近执行失败`
                        : "暂无已确认紧急风险，但当前评估尚未完整"
                    }
                    description={
                      failedSkills.length > 0
                        ? `失败能力：${failedSkills.map((s) => s.name).join("、")}。检查失败不代表无风险，请先查看执行状态与原因。`
                        : `${brief.incompleteReasons.join("；") || "尚有能力未完成首次采集"}。补齐覆盖前不应视为全网安全。`
                    }
                    action={
                      <div className="flex flex-wrap items-center justify-center gap-2">
                        <Button type="button" size="sm" variant="primary" onClick={() => onPage({ section: "skills" })}>
                          查看能力与执行状态
                        </Button>
                        {posture.coverageGaps.length > 0 && (
                          <Button type="button" size="sm" variant="default" onClick={() => onPage({ section: "findings" })}>
                            查看覆盖盲区 ({posture.coverageGaps.length})
                          </Button>
                        )}
                      </div>
                    }
                  />
                ) : (
                  <EmptyState
                    icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
                    title="本次已覆盖检查未发现紧急风险"
                    description="可在「能力与规则」维护自定义关注漏洞规则并发起复测。"
                    action={
                      <Button type="button" size="sm" variant="default" onClick={() => onPage({ section: "skills" })}>
                        管理关注规则与能力
                      </Button>
                    }
                  />
                )
              ) : (
                <div className="divide-y divide-border/60 rounded-xl border border-border bg-card">
                  {brief.topUrgent.map((item, idx) => {
                    const matchingSkill = posture.skills.find((s) => s.slug === item.skillSlug)
                    return (
                      <div
                        key={item.uid}
                        className="flex flex-col gap-2.5 p-3.5 sm:flex-row sm:items-center sm:justify-between"
                      >
                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-mono text-xs font-semibold text-muted-foreground">
                              #{idx + 1}
                            </span>
                            <Badge variant={SEVERITY_BADGE_VARIANT[item.severity]}>
                              {SEVERITY_LABELS[item.severity]}
                            </Badge>
                            {item.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
                            {item.externalExposed && <Badge variant="warning">外网可见</Badge>}
                            <Badge variant="outline">{SECURITY_PILLAR_META[item.pillar].shortLabel}</Badge>
                            <span className="font-medium text-foreground">{item.title}</span>
                          </div>
                          <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
                            <span className="font-mono text-foreground/90">{item.asset}</span>
                            {item.businessSystem && <span>系统：{item.businessSystem}</span>}
                            <span>归属：{item.owner}</span>
                            <span>来源：{item.skillName}</span>
                          </div>
                          {item.evidence && item.evidence.trim() !== item.title.trim() && (
                            <p className="truncate font-mono text-xs text-muted-foreground" title={item.evidence}>
                              {item.evidence}
                            </p>
                          )}
                        </div>
                        <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                          {onOpenAskWithPrompt && (
                            <Button
                              type="button"
                              size="sm"
                              variant="primary"
                              onClick={() => handleLaunchAiAudit(item)}
                            >
                              <Sparkles className="size-3.5" aria-hidden="true" />
                              AI 复核
                            </Button>
                          )}
                          {item.externalExposed && onOpenAskWithPrompt && (
                            <Button
                              type="button"
                              size="sm"
                              variant="default"
                              onClick={() => openAiPlaybook("emergency_response", `${item.asset} (${item.title})`)}
                            >
                              <Zap className="size-3.5" aria-hidden="true" />
                              应急止血
                            </Button>
                          )}
                          {matchingSkill && onlineTargets.length > 0 && (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              disabled={triggeringSlug === matchingSkill.slug}
                              onClick={() => void handleRunSkillNow(matchingSkill)}
                            >
                              复测
                            </Button>
                          )}
                          {item.machineAssetId && onOpenMachineLedger && (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              onClick={() => onOpenMachineLedger(item.machineAssetId!)}
                            >
                              <ExternalLink className="size-3.5" aria-hidden="true" />
                              机器资产
                            </Button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </PageSection>

            <PageSection title="四大安全支柱概览">
              <div className="grid gap-2.5 sm:grid-cols-2 xl:grid-cols-4">
                {posture.pillars.map((p) => {
                  const isFailedOnly = p.failedSkillCount > 0 && p.findingCount === 0
                  const st = isFailedOnly
                    ? { label: "检查失败 · 查看原因", variant: "danger" as const }
                    : PILLAR_STATUS_BADGE[p.status]
                  return (
                    <button
                      key={p.pillar}
                      type="button"
                      onClick={() => {
                        if (isFailedOnly || p.status === "uncovered" || p.findingCount === 0) {
                          setSkillPillarFilter(p.pillar)
                          onPage({ section: "skills" })
                        } else {
                          setPillarFilter(p.pillar)
                          setSeverityFilter("all")
                          onPage({ section: "findings" })
                        }
                      }}
                      className="flex flex-col gap-2 rounded-xl border border-border bg-card p-3.5 text-left transition-colors hover:bg-muted/40"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-sm font-medium text-foreground">{p.shortLabel}</span>
                        <Badge variant={st.variant}>{st.label}</Badge>
                      </div>
                      <div className="flex flex-wrap items-center gap-3 font-mono text-xs">
                        <span className={p.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
                          高危+ {p.criticalHighCount}
                        </span>
                        <span className="text-muted-foreground">风险 {p.findingCount}</span>
                        <span className="text-muted-foreground">能力 {p.enabledSkillCount}/{p.skillCount}</span>
                      </div>
                      {p.headlineMetrics[0] && (
                        <div className="truncate font-mono text-xs text-muted-foreground">
                          {p.headlineMetrics[0].label}：{p.headlineMetrics[0].value}
                          {p.headlineMetrics[0].unit}
                        </div>
                      )}
                    </button>
                  )
                })}
              </div>
            </PageSection>

            {posture.ownerLeaderboard.length > 0 && (
              <PageSection title="部门 / 负责人风险排行">
                <DataTable columns={ownerColumns} data={posture.ownerLeaderboard} getRowId={(r) => r.owner} />
              </PageSection>
            )}

            {score.deductions.length > 0 && (
              <details className="space-y-3">
                <summary className="cursor-pointer select-none text-xs font-medium text-muted-foreground hover:text-foreground">
                  展开根因归并扣分细则（共 {score.deductions.length} 类 · 封顶模型）
                </summary>
                <DataTable columns={deductionColumns} data={score.deductions} getRowId={(r) => r.root_cause} />
              </details>
            )}
          </div>
        ) : activeSection === "surfaces" ? (
          <SecurityRiskSurfacesView
            surfaces={posture.surfaces}
            initialLens={surfaceLens}
            onLensChange={updateSurfaceLens}
            onOpenPlugin={onOpenPlugin}
            onOpenMachineLedger={onOpenMachineLedger}
            onOpenSystemsLedger={onOpenSystemsLedger}
            onOpenRepositoryCatalog={onOpenRepositoryCatalog}
            onLaunchAiWithContext={
              onOpenAskWithPrompt
                ? (kind, assetCtx) => openAiPlaybook(kind, assetCtx)
                : undefined
            }
            onExportSystemReport={handleJumpToSystemReport}
          />
        ) : activeSection === "findings" ? (
          <div className="space-y-6">
            <FilterBar>
              <div className="relative min-w-56 flex-1">
                <Search className="pointer-events-none absolute left-2.5 top-2.5 size-3.5 text-muted-foreground" aria-hidden="true" />
                <Input
                  scale="sm"
                  className="pl-8"
                  placeholder="搜索风险标题、影响对象、系统、部门、规则或脱敏证据…"
                  value={findingQuery}
                  onChange={(e) => setFindingQuery(e.target.value)}
                />
              </div>
              <Select scale="sm" aria-label="按级别筛选" value={severityFilter} onChange={(e) => setSeverityFilter(e.target.value)}>
                <option value="all">全部级别</option>
                <option value="critical_high">严重 + 高危 (P0/P1)</option>
                <option value="critical">仅严重</option>
                <option value="high">仅高危</option>
                <option value="medium">中危</option>
                <option value="low">低危</option>
                <option value="info">信息</option>
              </Select>
              <Select scale="sm" aria-label="按安全支柱筛选" value={pillarFilter} onChange={(e) => setPillarFilter(e.target.value)}>
                <option value="all">全部支柱</option>
                <option value="surface">暴露面与关注漏洞</option>
                <option value="runtime">主机与云原生运行态</option>
                <option value="code">代码与供应链安全</option>
                <option value="defense">安全防线与数据安全</option>
              </Select>
              <Select scale="sm" aria-label="按暴露面与重点资产筛选" value={exposureOnly} onChange={(e) => setExposureOnly(e.target.value)}>
                <option value="all">全部风险</option>
                <option value="external">仅外网可见</option>
                <option value="key">仅重点资产</option>
              </Select>
              <Select scale="sm" aria-label="按来源能力筛选" value={skillFilter} onChange={(e) => setSkillFilter(e.target.value)}>
                <option value="all">全部来源能力</option>
                {posture.skills.map((sk) => (
                  <option key={sk.slug} value={sk.slug}>
                    {sk.name}
                  </option>
                ))}
              </Select>
            </FilterBar>

            <PageSection
              title="统一漏洞与风险处置台"
              description="跨全部安全技能去重归并并关联风险标签，支持一键定向复测、AI 只读复核与原始证据追溯。"
            >
              {filteredFindings.length === 0 ? (
                <EmptyState
                  icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
                  title={
                    pillarFilter === "code"
                      ? "暂无代码安全检查结果"
                      : findingQuery.trim() || severityFilter !== "all" || pillarFilter !== "all" || skillFilter !== "all" || exposureOnly !== "all"
                        ? "0 条匹配的风险发现"
                        : posture.coverageGaps.length > 0
                          ? "暂无已确认风险（存在覆盖缺口）"
                          : "当前筛选条件下无安全风险"
                  }
                  description={
                    pillarFilter === "code"
                      ? "请前往「能力与规则」查看代码安全能力接入状态与最近执行记录。"
                      : findingQuery.trim() || severityFilter !== "all" || pillarFilter !== "all" || skillFilter !== "all" || exposureOnly !== "all"
                        ? "请放宽或清空筛选条件后重试。"
                        : posture.coverageGaps.length > 0
                          ? "当前仍有未完成检查或执行失败项，请先核查下方覆盖盲区或前往「自动化 → 执行记录」查看失败原因。"
                          : "可前往「能力与规则」查看各能力最近执行状态。"
                  }
                  action={
                    pillarFilter === "code" ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="default"
                        onClick={() => {
                          setSkillPillarFilter("code")
                          onPage({ section: "skills" })
                        }}
                      >
                        查看代码安全能力
                      </Button>
                    ) : findingQuery.trim() || severityFilter !== "all" || pillarFilter !== "all" || skillFilter !== "all" || exposureOnly !== "all" ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="default"
                        onClick={() => {
                          setFindingQuery("")
                          setSeverityFilter("all")
                          setPillarFilter("all")
                          setSkillFilter("all")
                          setExposureOnly("all")
                        }}
                      >
                        清空筛选
                      </Button>
                    ) : undefined
                  }
                />
              ) : (
                <DataTable
                  columns={findingColumns}
                  data={filteredFindings}
                  paginate
                  initialPageSize={20}
                  getRowId={(r) => r.uid}
                />
              )}
            </PageSection>

            {posture.coverageGaps.length > 0 && (
              <PageSection
                title="诚实覆盖盲区清单"
                description="记录所有未执行或缺少外部依赖的检查模块，方便管理员有针对性补齐凭据或工具能力。"
              >
                <DataTable columns={gapColumns} data={posture.coverageGaps} getRowId={(r) => r.uid} />
              </PageSection>
            )}
          </div>
        ) : activeSection === "vulnerabilities" ? (
          <SecurityVulnerabilitiesView
            session={session}
            targets={targets}
            selectedTarget={selectedTarget}
            onAskAiFollowUp={onAskAiFollowUp}
            onOpenInspectionRun={onOpenInspectionRun}
            onOpenFileInLibrary={onOpenFileInLibrary}
            onCountChange={setVulnOpenCount}
          />
        ) : activeSection === "skills" ? (
          <div className="space-y-6">
            <FilterBar>
              <div className="relative min-w-56 flex-1">
                <Search className="pointer-events-none absolute left-2.5 top-2.5 size-3.5 text-muted-foreground" aria-hidden="true" />
                <Input
                  scale="sm"
                  className="pl-8"
                  placeholder="搜索安全能力名称、标识或说明…"
                  value={skillQuery}
                  onChange={(e) => setSkillQuery(e.target.value)}
                />
              </div>
              <Select scale="sm" aria-label="按支柱筛选能力" value={skillPillarFilter} onChange={(e) => setSkillPillarFilter(e.target.value)}>
                <option value="all">全部安全支柱</option>
                <option value="surface">暴露面与关注漏洞</option>
                <option value="runtime">主机与云原生运行态</option>
                <option value="code">代码与供应链安全</option>
                <option value="defense">安全防线与数据安全</option>
              </Select>
            </FilterBar>

            <PageSection
              title="四大支柱安全能力目录"
              description="按失败与未执行优先展示各安全能力的最近扫描状态，支持立即扫描或进入专项配置工作台。"
            >
              {filteredSkills.length === 0 ? (
                <EmptyState
                  icon={<Shield className="size-8 text-muted-foreground" aria-hidden="true" />}
                  title="未发现匹配的安全能力"
                  description="可在「插件中心」启用内置安全技能或安装防火墙、审计、反代、数据安全与代码安全插件包。"
                />
              ) : (
                <DataTable columns={skillColumns} data={filteredSkills} getRowId={(r) => r.slug} />
              )}
            </PageSection>

            {ruleSchemasSkills.length > 0 && (
              <PageSection
                title="自定义关注漏洞与端口规则清单"
                description="管理员可随时新增或删改只读 Web 探测路径与高危端口，保存后自动应用于下一次扫描任务。"
              >
                <div className="space-y-4">
                  {ruleSchemasSkills.map((sk) => (
                    <InlineCatalogManager
                      key={sk.slug}
                      skillSlug={sk.slug}
                      schemas={sk.ruleSchemas}
                      targets={targets}
                      defaultTarget={selectedTarget}
                    />
                  ))}
                </div>
              </PageSection>
            )}

            {deviceCatalogSkills.length > 0 && (
              <details className="rounded-xl border border-border bg-card p-3.5">
                <summary className="cursor-pointer select-none text-sm font-medium text-foreground">
                  安全防线设备与纳管节点台账（{deviceCatalogSkills.length} 类 · 默认折叠）
                </summary>
                <div className="mt-3 space-y-4">
                  {deviceCatalogSkills.map((sk) => (
                    <InlineCatalogManager
                      key={sk.slug}
                      skillSlug={sk.slug}
                      schemas={sk.deviceSchemas}
                      targets={targets}
                      defaultTarget={selectedTarget}
                    />
                  ))}
                </div>
              </details>
            )}
          </div>
        ) : (
          <div className="space-y-6">
            <PageSection
              title="报告中心"
              description="先选定用途与评估范围，核对评估结论与脱敏状态后预览或导出。"
            >
              <FilterBar>
                <SegmentedControl<SecurityReportTrack>
                  ariaLabel="选择报告轨道"
                  value={reportTrack}
                  onChange={setReportTrack}
                  options={[
                    { value: "technical", label: "内部技术复核版" },
                    { value: "notice", label: "对外脱敏通报版" },
                  ]}
                />
                <Select
                  scale="sm"
                  aria-label="选择报告切片维度"
                  value={reportSliceMode}
                  onChange={(e) => {
                    const next = e.target.value as "global" | "pillar" | "system" | "owner" | "skill"
                    setReportSliceMode(next)
                    setReportSliceValue(next === "owner" || next === "system" ? "" : "all")
                  }}
                >
                  <option value="global">全网综合态势</option>
                  <option value="pillar">按四大安全支柱</option>
                  <option value="system">按业务系统</option>
                  <option value="owner">按归属部门</option>
                  <option value="skill">按单项安全能力</option>
                </Select>
                {reportSliceMode === "pillar" && (
                  <Select scale="sm" aria-label="选择安全支柱" value={reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="all">全部支柱</option>
                    <option value="surface">暴露面与关注漏洞</option>
                    <option value="runtime">主机与云原生运行态</option>
                    <option value="code">代码与供应链安全</option>
                    <option value="defense">安全防线与数据安全</option>
                  </Select>
                )}
                {reportSliceMode === "system" && (
                  <Select scale="sm" aria-label="选择业务系统" value={reportSliceValue === "all" ? "" : reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="">
                      {posture.availableSystems.length > 0 ? "请选择业务系统…" : "当前授权范围内无可选业务系统"}
                    </option>
                    {posture.availableSystems.map((sysName) => (
                      <option key={sysName} value={sysName}>
                        {sysName}
                      </option>
                    ))}
                  </Select>
                )}
                {reportSliceMode === "owner" && (
                  <Select scale="sm" aria-label="选择归属部门" value={reportSliceValue === "all" ? "" : reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="">
                      {posture.availableOwners.length > 0 ? "请选择归属部门…" : "当前授权范围内无可选部门"}
                    </option>
                    {posture.availableOwners.map((ownerName) => (
                      <option key={ownerName} value={ownerName}>
                        {ownerName}
                      </option>
                    ))}
                  </Select>
                )}
                {reportSliceMode === "skill" && (
                  <Select scale="sm" aria-label="选择安全能力" value={reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="all">全部安全能力</option>
                    {posture.skills.map((sk) => (
                      <option key={sk.slug} value={sk.slug}>
                        {sk.name}
                      </option>
                    ))}
                  </Select>
                )}
                <Input
                  scale="sm"
                  className="min-w-52 flex-1"
                  placeholder="自定义报告标题（留空使用默认）"
                  value={reportTitle}
                  onChange={(e) => setReportTitle(e.target.value)}
                />
                <Input
                  scale="sm"
                  className="w-full sm:w-56 sm:shrink-0"
                  placeholder="出具单位（默认：运维与安全团队）"
                  value={reportOrg}
                  onChange={(e) => setReportOrg(e.target.value)}
                />
              </FilterBar>

              <StatusBanner
                tone={
                  renderedReport.qa.status === "blocked"
                    ? "error"
                    : reportDepartmentUnselected || !renderedReport.qa.evaluationValid || renderedReport.qa.status === "warning"
                      ? "warning"
                      : "success"
                }
              >
                {reportDepartmentUnselected ? (
                  reportSliceMode === "owner"
                    ? "请先选定具体归属部门再生成部门通报；如需全网综合报告，请主动切换为「全网综合态势」。"
                    : "请先选定具体业务系统再生成系统报告；如需全网综合报告，请主动切换为「全网综合态势」。"
                ) : (
                  <>
                    脱敏检查：{renderedReport.qa.leakedPatterns.length > 0 ? "已拦截" : "通过"}（替换{" "}
                    {renderedReport.qa.redactionCount} 处）
                    {" · "}评估结论：{renderedReport.qa.evaluationLabel}
                    {" · "}纳入风险 {renderedReport.findingCount} 项、盲区 {renderedReport.gapCount} 项
                    {renderedReport.qa.warnings.length > 0
                      ? ` — ${renderedReport.qa.warnings.join("；")}`
                      : ""}
                  </>
                )}
              </StatusBanner>

              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  disabled={reportDepartmentUnselected}
                  onClick={() => setPreviewOpen(true)}
                >
                  <Eye className="size-3.5" aria-hidden="true" />
                  预览报告
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  disabled={reportDepartmentUnselected || renderedReport.qa.status === "blocked"}
                  onClick={() => downloadSecurityReportHtml(renderedReport)}
                >
                  <Download className="size-3.5" aria-hidden="true" />
                  导出单文件 HTML
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  disabled={reportDepartmentUnselected || renderedReport.qa.status === "blocked"}
                  onClick={() => {
                    const ok = printSecurityReportPdf(renderedReport)
                    if (!ok) setError("浏览器拦截了打印窗口，请允许弹窗或改用“导出单文件 HTML”。")
                  }}
                >
                  <Printer className="size-3.5" aria-hidden="true" />
                  打印 / 另存 A4 PDF
                </Button>
                {onOpenAskWithPrompt && (
                  <Button type="button" size="sm" variant="ghost" onClick={() => handleLaunchAiAudit()}>
                    <ExternalLink className="size-3.5" aria-hidden="true" />
                    在 AI 助手生成整改解读
                  </Button>
                )}
              </div>

              <div className="space-y-3 rounded-xl border border-border bg-card p-4">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/50 pb-2.5">
                  <div className="space-y-0.5">
                    <h3 className="text-sm font-semibold text-foreground">
                      {reportTitle.trim() ||
                        (reportTrack === "notice" ? "安全风险脱敏整改通报" : "DoSecurity 内部安全技术复核报告")}
                    </h3>
                    <p className="text-xs text-muted-foreground">
                      出具单位：{reportOrg.trim() || "运维与安全团队"} · 轨道：
                      {reportTrack === "notice" ? "对外脱敏通报版" : "内部技术复核版"} · 文件名：
                      {reportDepartmentUnselected ? "待选定对象后生成" : renderedReport.filename}
                    </p>
                  </div>
                  <Badge
                    variant={
                      renderedReport.qa.status === "blocked"
                        ? "danger"
                        : reportDepartmentUnselected || !renderedReport.qa.evaluationValid || renderedReport.qa.status === "warning"
                          ? "warning"
                          : "success"
                    }
                  >
                    {renderedReport.qa.status === "blocked"
                      ? "敏感内容拦截"
                      : reportDepartmentUnselected
                        ? reportSliceMode === "owner"
                          ? "待选定部门"
                          : "待选定系统"
                        : !renderedReport.qa.evaluationValid
                          ? renderedReport.qa.evaluationLabel
                          : "评估有效"}
                  </Badge>
                </div>
                <div className="grid gap-2.5 text-xs sm:grid-cols-2 lg:grid-cols-4">
                  <div className="rounded-lg bg-muted/40 p-2.5">
                    <div className="text-muted-foreground">评估结论</div>
                    <div className="mt-0.5 font-semibold text-foreground">
                      {reportDepartmentUnselected
                        ? reportSliceMode === "owner"
                          ? "待选定部门"
                          : "待选定系统"
                        : renderedReport.qa.evaluationLabel}
                    </div>
                  </div>
                  <div className="rounded-lg bg-muted/40 p-2.5">
                    <div className="text-muted-foreground">纳入风险条目</div>
                    <div className="mt-0.5 font-mono font-semibold text-foreground">
                      {reportDepartmentUnselected ? "—" : `${renderedReport.findingCount} 项`}
                    </div>
                  </div>
                  <div className="rounded-lg bg-muted/40 p-2.5">
                    <div className="text-muted-foreground">
                      {reportIncludesRuntime ? "主机安全覆盖" : "纳入安全能力"}
                    </div>
                    <div className="mt-0.5 font-mono font-semibold text-foreground">
                      {reportDepartmentUnselected
                        ? "—"
                        : reportIncludesRuntime
                          ? reportCov.totalHostsInCmdb > 0
                            ? `${reportCov.scannedHosts}/${reportCov.totalHostsInCmdb}`
                            : "—"
                          : `${reportPosture.skills.length} 项`}
                    </div>
                  </div>
                  <div className="rounded-lg bg-muted/40 p-2.5">
                    <div className="text-muted-foreground">自动脱敏替换</div>
                    <div className="mt-0.5 font-mono font-semibold text-foreground">
                      {reportDepartmentUnselected ? "—" : `${renderedReport.qa.redactionCount} 处`}
                    </div>
                  </div>
                </div>
                <p className="text-xs text-muted-foreground">
                  {reportDepartmentUnselected
                    ? "选定具体对象后即可预览、导出 HTML 或打印 A4 PDF。"
                    : `评估范围：${reportScopeLabel} · ${renderedReport.qa.evaluationLabel}。点击上方「预览报告」查看完整排版版式，或直接导出 HTML / 打印 A4 PDF。`}
                </p>
              </div>
            </PageSection>
          </div>
        )}
      </div>

      {onOpenAskWithPrompt && (
        <SecurityAiPlaybookDialog
          key={`${aiDialogKind}:${aiDialogAsset}:${aiDialogOpen ? "open" : "closed"}`}
          open={aiDialogOpen}
          onOpenChange={setAiDialogOpen}
          initialKind={aiDialogKind}
          initialAssetContext={aiDialogAsset}
          targetLabel={targetFilter === "all" ? selectedTarget?.key || "全量已授权范围" : targetFilter}
          posture={posture}
          onLaunchPrompt={onOpenAskWithPrompt}
        />
      )}

      <Dialog open={previewOpen} onOpenChange={setPreviewOpen}>
        <DialogContent size="xl">
          <DialogHeader>
            <DialogTitle>
              安全报告预览（{reportTrack === "notice" ? "对外脱敏通报版" : "内部技术复核版"}）
            </DialogTitle>
            <DialogDescription>
              文件名：{renderedReport.filename} · 范围：{reportScopeLabel} · 脱敏替换 {renderedReport.qa.redactionCount} 处
            </DialogDescription>
          </DialogHeader>
          <DialogBody>
            <iframe
              title="DoSecurity 报告预览"
              sandbox=""
              srcDoc={renderedReport.html}
              className="h-144 min-h-96 w-full rounded-md bg-background"
            />
          </DialogBody>
          <DialogFooter>
            <Button type="button" size="sm" variant="default" onClick={() => setPreviewOpen(false)}>
              关闭
            </Button>
            <Button
              type="button"
              size="sm"
              variant="primary"
              disabled={renderedReport.qa.status === "blocked"}
              onClick={() => downloadSecurityReportHtml(renderedReport)}
            >
              <Download className="size-3.5" aria-hidden="true" />
              导出单文件 HTML
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </ConsolePage>
  )
}
