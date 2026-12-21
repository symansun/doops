"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import {
  AlertTriangle,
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
import { InlineCatalogManager } from "@/components/plugins/inline-catalog-manager"
import { SecurityAiPlaybookDialog } from "@/components/security/security-ai-dialog"
import { SecurityAssetsView, type AssetLens } from "@/components/security/security-assets-view"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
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
import {
  assetGet,
  type BusinessSystemRecord,
  type MachineAssetRecord,
} from "@/lib/assets"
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
import type { PluginStateResponse, SecurityPillar } from "@/lib/plugins/types"
import { fetchPlatformSkills, type PlatformSkillRecord } from "@/lib/skills-registry"
import {
  SECURITY_PILLAR_META,
  SEVERITY_LABELS,
  aggregateSecurityPosture,
  buildSecurityAiAuditPrompt,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
  sliceSecurityPosture,
  type SecurityAiPlaybookKind,
  type SecurityCatalogAssetSummary,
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
  const [machines, setMachines] = useState<MachineAssetRecord[]>([])
  const [systems, setSystems] = useState<BusinessSystemRecord[]>([])
  const [repositories, setRepositories] = useState<SecurityCatalogAssetSummary[]>([])
  const [images, setImages] = useState<SecurityCatalogAssetSummary[]>([])

  const [targetFilter, setTargetFilter] = useState<string>("all")
  const [severityFilter, setSeverityFilter] = useState<string>("all")
  const [pillarFilter, setPillarFilter] = useState<string>("all")
  const [skillFilter, setSkillFilter] = useState<string>("all")
  const [exposureOnly, setExposureOnly] = useState<string>("all")
  const [findingQuery, setFindingQuery] = useState("")
  const [skillQuery, setSkillQuery] = useState("")
  const [skillPillarFilter, setSkillPillarFilter] = useState<string>("all")
  const [triggeringSlug, setTriggeringSlug] = useState<string | null>(null)
  const [assetLens, setAssetLens] = useState<AssetLens>("websites")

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
        const [skillsRes, schedRes, runsRes, machinesRes, systemsRes, reposRes, imagesRes] = await Promise.all([
          fetchPlatformSkills(session, { category: "security" }, signal).catch(() => ({
            skills: [] as PlatformSkillRecord[],
          })),
          fetchMonitorSchedules(session, signal).catch(() => ({
            schedules: [] as MonitorScheduleRecord[],
            defaults: {},
          })),
          fetchMonitorRuns(session, { limit: 80 }, signal),
          assetGet<{ machines?: MachineAssetRecord[] }>("machines", undefined, signal).catch(() => ({
            machines: [] as MachineAssetRecord[],
          })),
          assetGet<{ systems?: BusinessSystemRecord[] }>("systems", undefined, signal).catch(() => ({
            systems: [] as BusinessSystemRecord[],
          })),
          assetGet<{ records?: SecurityCatalogAssetSummary[] }>(
            "catalog",
            new URLSearchParams({ kind: "repository" }),
            signal,
          ).catch(() => ({ records: [] as SecurityCatalogAssetSummary[] })),
          assetGet<{ records?: SecurityCatalogAssetSummary[] }>(
            "catalog",
            new URLSearchParams({ kind: "image" }),
            signal,
          ).catch(() => ({ records: [] as SecurityCatalogAssetSummary[] })),
        ])
        if (signal?.aborted) return

        const nextPlatformSkills = skillsRes.skills ?? []
        const nextSchedules = schedRes.schedules ?? []
        const nextRuns = runsRes.runs ?? []
        setPlatformSkills(nextPlatformSkills)
        setSchedules(nextSchedules)
        setRuns(nextRuns)
        setMachines(Array.isArray(machinesRes.machines) ? machinesRes.machines : [])
        setSystems(Array.isArray(systemsRes.systems) ? systemsRes.systems : [])
        setRepositories(Array.isArray(reposRes.records) ? reposRes.records : [])
        setImages(Array.isArray(imagesRes.records) ? imagesRes.records : [])

        const discovered = discoverSecuritySkills(pluginState, nextPlatformSkills)
        const slugSet = new Set(discovered.map((s) => s.slug))
        const latestIds = selectLatestRunIdsPerSkill(nextRuns, slugSet, 14)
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
        inventory: { machines, systems, repositories, images },
        targetFilter: targetFilter === "all" ? undefined : targetFilter,
      }),
    [discoveredSkills, images, machines, repositories, runDetails, runs, schedules, systems, targetFilter],
  )

  // Dynamically discover any security skill declaring custom catalog_schemas (e.g. Watchlist rules/ports)
  const watchlistSkills = useMemo(
    () => posture.skills.filter((s) => s.catalogSchemas.length > 0),
    [posture.skills],
  )

  const reportPosture = useMemo(() => {
    if (reportSliceMode === "global" || reportSliceValue === "all") return posture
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
    if (reportSliceMode === "global" || reportSliceValue === "all") return `${targetPrefix} · 四大安全支柱全量态势`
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

  const renderedReport = useMemo(
    () =>
      renderSecurityReport(reportPosture, {
        track: reportTrack,
        title: reportTitle || undefined,
        organization: reportOrg || undefined,
        scopeLabel: reportScopeLabel,
      }),
    [reportOrg, reportPosture, reportScopeLabel, reportTitle, reportTrack],
  )

  const filteredFindings = useMemo(() => {
    const q = findingQuery.trim().toLowerCase()
    return posture.findings.filter((item) => {
      if (severityFilter !== "all" && item.severity !== severityFilter) return false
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
    return posture.skills.filter((sk) => {
      if (skillPillarFilter !== "all" && sk.pillar !== skillPillarFilter) return false
      if (!q) return true
      return (
        sk.name.toLowerCase().includes(q) ||
        sk.slug.toLowerCase().includes(q) ||
        sk.description.toLowerCase().includes(q)
      )
    })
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
      setNotice(`已触发「${skill.name}」安全扫描（运行编号 ${res.run.id}），正在刷新最新结果。`)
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
      targetLabel: targetFilter === "all" ? selectedTarget?.key || "全量已授权资产" : targetFilter,
      posture,
      focusFinding: finding,
    })
    onOpenAskWithPrompt(prompt)
  }

  function openAiPlaybook(kind: SecurityAiPlaybookKind, assetContext = "") {
    setAiDialogKind(kind)
    setAiDialogAsset(assetContext)
    setAiDialogOpen(true)
  }

  function handleJumpToSystemReport(systemName: string) {
    setReportSliceMode("system")
    setReportSliceValue(systemName)
    setReportTitle(`${systemName} 安全整改通报`)
    onPage({ section: "reports" })
  }

  const urgentColumns = useMemo<ColumnDef<SecurityFindingRow>[]>(
    () => [
      {
        accessorKey: "severity",
        header: "级别 / 优先级",
        cell: ({ row }) => (
          <div className="flex flex-wrap items-center gap-1.5">
            <Badge variant={SEVERITY_BADGE_VARIANT[row.original.severity]}>
              {SEVERITY_LABELS[row.original.severity]}
            </Badge>
            <Badge variant="outline">{row.original.priority}</Badge>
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
        accessorKey: "owner",
        header: "归属系统 / 部门",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <div className="text-foreground">{row.original.businessSystem || "—"}</div>
            <div className="text-muted-foreground">{row.original.owner}</div>
          </div>
        ),
      },
      {
        id: "actions",
        header: "闭环处置",
        cell: ({ row }) => {
          const matchingSkill = posture.skills.find((s) => s.slug === row.original.skillSlug)
          return (
            <DataTableRowActions
              primary={
                onOpenAskWithPrompt
                  ? [{ label: "AI 研判", onClick: () => handleLaunchAiAudit(row.original) }]
                  : []
              }
              items={[
                ...(matchingSkill && onlineTargets.length > 0
                  ? [{ label: "定向复测", onClick: () => void handleRunSkillNow(matchingSkill) }]
                  : []),
                ...(row.original.externalExposed && onOpenAskWithPrompt
                  ? [
                      {
                        label: "应急关外网方案",
                        onClick: () => openAiPlaybook("emergency_response", `${row.original.asset} (${row.original.title})`),
                      },
                    ]
                  : []),
                ...(onOpenInspectionRun
                  ? [{ label: "原始取证", onClick: () => onOpenInspectionRun(row.original.runId) }]
                  : []),
              ]}
            />
          )
        },
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [onOpenAskWithPrompt, onOpenInspectionRun, onlineTargets.length, posture.skills],
  )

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
        accessorKey: "systemCount",
        header: "纳管资产",
        cell: ({ row }) => (
          <span className="font-mono text-xs text-muted-foreground">
            系统 {row.original.systemCount} · 网站 {row.original.websiteCount} · 主机 {row.original.machineCount}
          </span>
        ),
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
                ...(onOpenInspectionRun
                  ? [{ label: "查看巡检", onClick: () => onOpenInspectionRun(row.original.runId) }]
                  : []),
              ]}
            />
          )
        },
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [onOpenAskWithPrompt, onOpenInspectionRun, onlineTargets.length, posture.skills],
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
  const critHigh = score.severity_counts.critical + score.severity_counts.high
  const urgentKeyExt = posture.urgentQueue.filter((f) => f.isKeyAsset || f.externalExposed).length
  const cov = posture.assets.coverage
  const defenseAlertCount = posture.pillars.find((p) => p.pillar === "defense")?.findingCount ?? 0

  return (
    <div className="min-h-0 flex-1 overflow-auto p-4 sm:p-6">
      <div className="mx-auto max-w-7xl space-y-6">
        <PageHeader
          title="DoSecurity 安全中心"
          description="四大安全能力支柱热插拔聚合、多维资产安全画像、自定义关注漏洞规则、AI 安全副驾与双轨正式安全报告。"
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
            { value: "assets", label: `多维资产 (${cov.totalWebsites + cov.totalMachines})`, icon: <Layers className="size-3.5" aria-hidden="true" /> },
            { value: "findings", label: `漏洞处置 (${posture.findings.length})`, icon: <ShieldAlert className="size-3.5" aria-hidden="true" /> },
            { value: "skills", label: `能力与规则 (${posture.skills.length})`, icon: <Play className="size-3.5" aria-hidden="true" /> },
            { value: "reports", label: "报告中心", icon: <FileText className="size-3.5" aria-hidden="true" /> },
          ]}
        />

        {error && <StatusBanner tone="error">{error}</StatusBanner>}
        {notice && <StatusBanner tone="success">{notice}</StatusBanner>}

        {loading ? (
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <Skeleton className="h-24" />
            <Skeleton className="h-24" />
            <Skeleton className="h-24" />
            <Skeleton className="h-24" />
          </div>
        ) : activeSection === "overview" ? (
          <div className="space-y-6">
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              <StatCard
                label="安全综合评分"
                value={`${score.score} 分`}
                detail={`评级 ${score.grade} 级 · 根因封顶模型`}
                tone={score.grade === "A" || score.grade === "B" ? "success" : score.grade === "C" ? "warning" : "danger"}
              />
              <StatCard
                label="紧急待处置（P0/P1）"
                value={critHigh}
                detail={`重点/外网高优 ${urgentKeyExt} · 中危 ${score.severity_counts.medium} · 低危 ${score.severity_counts.low}`}
                tone={critHigh > 0 ? "danger" : "success"}
              />
              <StatCard
                label="安全防线联动态势"
                value={`${cov.activeDefenses} / ${cov.totalDefenses}`}
                detail={`外网可见站点 ${cov.externalWebsites} · 防线告警 ${defenseAlertCount} 项`}
                tone={defenseAlertCount > 0 ? "warning" : "default"}
              />
              <StatCard
                label="真实扫描覆盖与盲区"
                value={`${cov.coveredWebsites}/${cov.totalWebsites} 站`}
                detail={`主机 ${cov.coveredMachines}/${cov.totalMachines} · 盲区 ${posture.coverageGaps.length} 项`}
                tone={posture.coverageGaps.length > 0 ? "warning" : "success"}
              />
            </div>

            {posture.coverageGaps.length > 0 && (
              <StatusBanner tone="warning">
                当前存在 {posture.coverageGaps.length} 项检测覆盖盲区（例如未安装外部扫描器或部分主机未绑 SSH 凭据）。评分仅反映已覆盖模块现状，盲区绝不视作安全通过。
              </StatusBanner>
            )}

            <PageSection
              title="四大安全能力支柱健康矩阵"
              description="所有内置、官方与厂商安全插件（category: security）按支柱热插拔归位，点击可直达对应多维视图或能力列表。"
            >
              <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-4">
                {posture.pillars.map((p) => {
                  const st = PILLAR_STATUS_BADGE[p.status]
                  return (
                    <Card key={p.pillar}>
                      <CardHeader className="pb-2">
                        <div className="flex items-start justify-between gap-2">
                          <CardTitle className="text-sm">{p.label}</CardTitle>
                          <Badge variant={st.variant}>{st.label}</Badge>
                        </div>
                      </CardHeader>
                      <CardContent className="space-y-3 text-xs">
                        <p className="text-muted-foreground">{p.description}</p>
                        <div className="flex flex-wrap items-center gap-3 font-mono">
                          <span>能力 {p.enabledSkillCount}/{p.skillCount}</span>
                          <span className={p.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
                            高危+ {p.criticalHighCount}
                          </span>
                          <span>风险 {p.findingCount}</span>
                        </div>
                        {p.headlineMetrics.length > 0 && (
                          <div className="flex flex-wrap gap-1.5">
                            {p.headlineMetrics.slice(0, 2).map((m) => (
                              <Badge key={`${p.pillar}-${m.key}`} variant="outline">
                                {m.label} {m.value}{m.unit}
                              </Badge>
                            ))}
                          </div>
                        )}
                        <div className="flex flex-wrap items-center gap-1.5 pt-1">
                          <Button
                            type="button"
                            size="sm"
                            variant="default"
                            onClick={() => {
                              setPillarFilter(p.pillar)
                              onPage({ section: "findings" })
                            }}
                          >
                            看风险
                          </Button>
                          <Button
                            type="button"
                            size="sm"
                            variant="ghost"
                            onClick={() => {
                              const nextLens: AssetLens =
                                p.pillar === "surface"
                                  ? "websites"
                                  : p.pillar === "runtime"
                                    ? "machines"
                                    : p.pillar === "code"
                                      ? "systems"
                                      : "defenses"
                              setAssetLens(nextLens)
                              onPage({ section: "assets" })
                            }}
                          >
                            看资产
                          </Button>
                        </div>
                      </CardContent>
                    </Card>
                  )
                })}
              </div>
            </PageSection>

            {onOpenAskWithPrompt && (
              <PageSection
                title="AI 安全副驾快捷作战入口"
                description="通过对话直接调用安全能力，覆盖漏洞挖掘核验、外部安全通报解析、跨源入侵诊断与受控应急止血。"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <Button type="button" size="sm" variant="default" onClick={() => openAiPlaybook("vuln_hunt")}>
                    <Sparkles className="size-3.5" aria-hidden="true" />
                    重点资产漏洞挖掘核验
                  </Button>
                  <Button type="button" size="sm" variant="default" onClick={() => openAiPlaybook("report_triage")}>
                    <AlertTriangle className="size-3.5" aria-hidden="true" />
                    粘贴外部安全通报解析处置
                  </Button>
                  <Button type="button" size="sm" variant="default" onClick={() => openAiPlaybook("incident_diagnose")}>
                    <ShieldAlert className="size-3.5" aria-hidden="true" />
                    跨主机与防线联合诊断
                  </Button>
                  <Button type="button" size="sm" variant="default" onClick={() => openAiPlaybook("emergency_response")}>
                    <Zap className="size-3.5" aria-hidden="true" />
                    应急受控止血方案（关外网/封 IP）
                  </Button>
                </div>
              </PageSection>
            )}

            <PageSection
              title="优先处置火情队列（Top 10）"
              description="按「重点资产 × 外网暴露 × 严重级别 × 防线命中」自动加权排序，优先呈现最需要管理员立即处理的问题。"
            >
              {posture.urgentQueue.length === 0 ? (
                <EmptyState
                  icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
                  title="当前暂无 P0/P1 紧急火情"
                  description="已覆盖的安全巡检未检出严重/高危或重点资产风险；可前往「能力与规则」配置自定义关注清单并发起专项扫描。"
                />
              ) : (
                <DataTable columns={urgentColumns} data={posture.urgentQueue} getRowId={(r) => r.uid} />
              )}
            </PageSection>

            {posture.ownerLeaderboard.length > 0 && (
              <PageSection
                title="部门 / 负责人风险分布"
                description="按归属部门汇总纳管系统、站点、主机与未闭环高危风险，一键直达部门脱敏整改通报。"
              >
                <DataTable columns={ownerColumns} data={posture.ownerLeaderboard} getRowId={(r) => r.owner} />
              </PageSection>
            )}

            {score.deductions.length > 0 && (
              <PageSection
                title="根因归并扣分明细（封顶模型）"
                description="同类风险按根因上限封顶扣分，防止单个配置问题刷屏拉低总分，同时确保严重漏洞立即压低评级。"
              >
                <DataTable columns={deductionColumns} data={score.deductions} getRowId={(r) => r.root_cause} />
              </PageSection>
            )}
          </div>
        ) : activeSection === "assets" ? (
          <SecurityAssetsView
            assets={posture.assets}
            initialLens={assetLens}
            onOpenPlugin={onOpenPlugin}
            onLaunchAiWithContext={
              onOpenAskWithPrompt
                ? (kind, assetContext) => openAiPlaybook(kind, assetContext)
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
                  placeholder="搜索风险标题、资产、系统、部门、规则或脱敏证据…"
                  value={findingQuery}
                  onChange={(e) => setFindingQuery(e.target.value)}
                />
              </div>
              <Select scale="sm" aria-label="按级别筛选" value={severityFilter} onChange={(e) => setSeverityFilter(e.target.value)}>
                <option value="all">全部级别</option>
                <option value="critical">严重</option>
                <option value="high">高危</option>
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
                <option value="all">全部资产</option>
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
              description="跨全部安全技能去重归并并关联资产属性，支持一键定向复测、AI 只读复核与原始证据追溯。"
            >
              {filteredFindings.length === 0 ? (
                <EmptyState
                  icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
                  title="当前筛选条件下无安全风险"
                  description="可放宽筛选条件，或在「能力与规则」中触发新一轮关注漏洞与暴露面扫描。"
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
        ) : activeSection === "skills" ? (
          <div className="space-y-6">
            {watchlistSkills.length > 0 && (
              <PageSection
                title="自定义关注漏洞与端口规则清单（Watchlist）"
                description="无需改代码，管理员可随时新增或删改自己关注的只读 Web 探测路径与高危端口，保存后立即注入下一次扫描任务。"
              >
                <div className="space-y-4">
                  {watchlistSkills.map((sk) => (
                    <InlineCatalogManager
                      key={sk.slug}
                      skillSlug={sk.slug}
                      schemas={sk.catalogSchemas}
                      targets={targets}
                      defaultTarget={selectedTarget}
                    />
                  ))}
                </div>
              </PageSection>
            )}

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
              description="自动发现所有已安装的内置、官方与厂商安全插件（category: security），支持一键扫描或进入专项配置工作台。"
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
          </div>
        ) : (
          <div className="space-y-6">
            <PageSection
              title="多维切片 × 双轨安全报告中心"
              description="支持按全网、四大支柱、单个业务系统、归属部门或单个安全能力切片导出：内部技术复核版保留完整只读证据，对外脱敏通报版自动剥离内网 IP、CVE 与代码行号。"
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
                    setReportSliceValue("all")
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
                  <Select scale="sm" aria-label="选择业务系统" value={reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="all">全部业务系统</option>
                    {posture.assets.systems.map((sys) => (
                      <option key={sys.assetId} value={sys.name}>
                        {sys.name}
                      </option>
                    ))}
                  </Select>
                )}
                {reportSliceMode === "owner" && (
                  <Select scale="sm" aria-label="选择归属部门" value={reportSliceValue} onChange={(e) => setReportSliceValue(e.target.value)}>
                    <option value="all">全部部门</option>
                    {posture.ownerLeaderboard.map((o) => (
                      <option key={o.owner} value={o.owner}>
                        {o.owner}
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
                  className="min-w-48 flex-1"
                  placeholder="自定义报告标题（留空使用默认）"
                  value={reportTitle}
                  onChange={(e) => setReportTitle(e.target.value)}
                />
                <Input
                  scale="sm"
                  className="min-w-44"
                  placeholder="出具单位（默认：信息中心）"
                  value={reportOrg}
                  onChange={(e) => setReportOrg(e.target.value)}
                />
              </FilterBar>

              <StatusBanner
                tone={
                  renderedReport.qa.status === "blocked"
                    ? "error"
                    : renderedReport.qa.status === "warning"
                      ? "warning"
                      : "success"
                }
              >
                报告质量与脱敏门禁：
                {renderedReport.qa.status === "pass"
                  ? "通过"
                  : renderedReport.qa.status === "warning"
                    ? "通过（含盲区提示）"
                    : "已拦截"}
                {" · "}纳入风险 {renderedReport.findingCount} 项、盲区 {renderedReport.gapCount} 项、自动脱敏替换{" "}
                {renderedReport.qa.redactionCount} 处
                {renderedReport.qa.warnings.length > 0 ? ` — ${renderedReport.qa.warnings.join("；")}` : ""}
              </StatusBanner>

              <div className="flex flex-wrap items-center gap-2">
                <Button type="button" size="sm" variant="default" onClick={() => setPreviewOpen(true)}>
                  <Eye className="size-3.5" aria-hidden="true" />
                  预览报告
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
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  disabled={renderedReport.qa.status === "blocked"}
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
          targetLabel={targetFilter === "all" ? selectedTarget?.key || "全量已授权资产" : targetFilter}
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
              className="h-96 w-full rounded-md bg-background"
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
    </div>
  )
}
