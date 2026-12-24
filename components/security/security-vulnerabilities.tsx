"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { Download, Link2, RefreshCw, Sparkles, Upload } from "lucide-react"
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
  SegmentedControl,
  Select,
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  Skeleton,
  StatusBanner,
  Textarea,
  type ColumnDef,
} from "@/components/ui"
import type { Session, Target } from "@/lib/core/client"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
import { formatDateTime } from "@/lib/core/format"
import type { FindingSeverity } from "@/lib/monitor/inspection-scoring"
import { SEVERITY_LABELS } from "@/lib/security/security-center"
import {
  VULN_CATEGORY_META,
  VULN_SOURCE_LABELS,
  VULN_STATUS_META,
  buildVulnReportImportPrompt,
  buildVulnerabilityCsv,
  deleteVulnerability,
  fetchVulnerabilities,
  fetchVulnerabilityCMDBCatalog,
  isAggregateReportSystemName,
  isVulnerabilityOverdue,
  resolveVulnerabilityCategory,
  resolveVulnerabilityDraftWithCMDB,
  syncTitleSeverityTag,
  upsertVulnerability,
  vulnCategoryToAssetKind,
  type VulnerabilityCMDBCatalog,
  type VulnerabilityCategory,
  type VulnerabilityRecord,
  type VulnerabilityStatus,
} from "@/lib/security/vulnerabilities"
import { uploadFileToFileLibrary } from "@/lib/files/workspace-upload"

const SEVERITY_BADGE: Record<FindingSeverity, "danger" | "warning" | "primary" | "default"> = {
  critical: "danger",
  high: "danger",
  medium: "warning",
  low: "primary",
  info: "default",
}

function downloadCsv(filename: string, content: string) {
  const url = URL.createObjectURL(new Blob([content], { type: "text/csv;charset=utf-8" }))
  const a = document.createElement("a")
  a.href = url
  a.download = filename
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function SecurityVulnerabilitiesView({
  session,
  targets,
  selectedTarget,
  onAskAiFollowUp,
  onOpenInspectionRun,
  onOpenFileInLibrary,
  onCountChange,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  onAskAiFollowUp?: (request: AiFollowUpRequest) => void
  onOpenInspectionRun?: (runId: string) => void
  onOpenFileInLibrary?: (path: string, target?: Target | null) => void
  onCountChange?: (openCount: number) => void
}) {
  const [rows, setRows] = useState<VulnerabilityRecord[]>([])
  const [cmdb, setCmdb] = useState<VulnerabilityCMDBCatalog>({ systems: [], machines: [], repositories: [] })
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [alignBusy, setAlignBusy] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")

  const [categoryFilter, setCategoryFilter] = useState<"all" | VulnerabilityCategory>("all")
  const [statusFilter, setStatusFilter] = useState<string>("active")
  const [severityFilter, setSeverityFilter] = useState<string>("all")
  const [systemFilter, setSystemFilter] = useState<string>("all")
  const [sourceFilter, setSourceFilter] = useState<string>("all")
  const [search, setSearch] = useState("")

  // Upload report dialog state
  const [uploadOpen, setUploadOpen] = useState(false)
  const [uploadTargetKey, setUploadTargetKey] = useState("")
  const [uploadSubdir, setUploadSubdir] = useState("security-reports")
  const [uploadFile, setUploadFile] = useState<File | null>(null)
  const [uploadNote, setUploadNote] = useState("")
  const [uploadBusy, setUploadBusy] = useState(false)
  const [uploadProgress, setUploadProgress] = useState("")
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  // Detail & status transition sheet state
  const [activeVuln, setActiveVuln] = useState<VulnerabilityRecord | null>(null)
  const [editCategory, setEditCategory] = useState<VulnerabilityCategory>("web")
  const [editSeverity, setEditSeverity] = useState<FindingSeverity>("medium")
  const [editAssetName, setEditAssetName] = useState("")
  const [editSystemId, setEditSystemId] = useState("")
  const [editSystemName, setEditSystemName] = useState("")
  const [editStatus, setEditStatus] = useState<VulnerabilityStatus>("open")
  const [editOwner, setEditOwner] = useState("")
  const [editDueDate, setEditDueDate] = useState("")
  const [editVerifiedRunId, setEditVerifiedRunId] = useState("")
  const [editWaiveReason, setEditWaiveReason] = useState("")
  const [editNote, setEditNote] = useState("")

  const onlineTargets = useMemo(() => targets.filter((t) => t.status !== "offline"), [targets])

  const loadRows = useCallback(async () => {
    setError("")
    try {
      const [list, catalog] = await Promise.all([
        fetchVulnerabilities(session),
        fetchVulnerabilityCMDBCatalog(),
      ])
      setRows(list)
      setCmdb(catalog)
      const activeCount = list.filter((r) => r.status !== "closed" && r.status !== "waived").length
      onCountChange?.(activeCount)
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoading(false)
    }
  }, [session, onCountChange])

  useEffect(() => {
    void loadRows()
  }, [loadRows])

  useEffect(() => {
    if (!uploadOpen) return
    const preferred =
      (selectedTarget && selectedTarget.status !== "offline" ? selectedTarget.key : "") ||
      onlineTargets[0]?.key ||
      ""
    setUploadTargetKey((prev) => prev || preferred)
  }, [uploadOpen, selectedTarget, onlineTargets])

  const cmdbSystemById = useMemo(
    () => new Map(cmdb.systems.map((s) => [s.asset_id, s])),
    [cmdb.systems],
  )
  const cmdbSystemByLowerName = useMemo(
    () => new Map(cmdb.systems.map((s) => [s.name.trim().toLowerCase(), s])),
    [cmdb.systems],
  )
  const sortedCmdbSystems = useMemo(
    () => [...cmdb.systems].sort((a, b) => a.name.localeCompare(b.name, "zh-Hans-CN")),
    [cmdb.systems],
  )

  const isRowAlignedToCmdb = useCallback(
    (r: VulnerabilityRecord) => {
      if (r.business_system_id && cmdbSystemById.has(r.business_system_id)) return true
      const name = r.business_system.trim().toLowerCase()
      if (!name || isAggregateReportSystemName(r.business_system)) return false
      return cmdbSystemByLowerName.has(name)
    },
    [cmdbSystemById, cmdbSystemByLowerName],
  )

  const systemFilterOptions = useMemo(() => {
    const counts = new Map<string, number>()
    let unalignedCount = 0
    for (const r of rows) {
      if (!isRowAlignedToCmdb(r)) unalignedCount++
      const label = r.business_system.trim()
      if (label) counts.set(label, (counts.get(label) ?? 0) + 1)
    }
    const items = [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], "zh-Hans-CN"))
    return { items, unalignedCount }
  }, [rows, isRowAlignedToCmdb])

  const openDetail = useCallback(
    (record: VulnerabilityRecord) => {
      setActiveVuln(record)
      setEditCategory(resolveVulnerabilityCategory(record.asset_kind))
      setEditSeverity(record.severity)
      setEditAssetName(record.asset_name)
      const matchedSys =
        (record.business_system_id ? cmdbSystemById.get(record.business_system_id) : undefined) ??
        cmdbSystemByLowerName.get(record.business_system.trim().toLowerCase())
      setEditSystemId(matchedSys?.asset_id || "")
      setEditSystemName(matchedSys?.name || record.business_system)
      setEditStatus(record.status)
      setEditOwner(record.owner)
      setEditDueDate(record.due_date)
      setEditVerifiedRunId(record.verified_run_id)
      setEditWaiveReason(record.waive_reason)
      setEditNote("")
    },
    [cmdbSystemById, cmdbSystemByLowerName],
  )

  const categoryCounts = useMemo(() => {
    let host = 0
    let code = 0
    let web = 0
    for (const r of rows) {
      const cat = resolveVulnerabilityCategory(r.asset_kind)
      if (cat === "host") host++
      else if (cat === "code") code++
      else web++
    }
    return { all: rows.length, host, code, web }
  }, [rows])

  const kpis = useMemo(() => {
    let highOpen = 0
    let overdue = 0
    let pendingVerify = 0
    let resolved = 0
    for (const r of rows) {
      if (categoryFilter !== "all" && resolveVulnerabilityCategory(r.asset_kind) !== categoryFilter) continue
      if (r.status === "closed" || r.status === "waived") {
        resolved++
        continue
      }
      if (r.severity === "critical" || r.severity === "high") highOpen++
      if (isVulnerabilityOverdue(r)) overdue++
      if (r.status === "pending_verify") pendingVerify++
    }
    return { highOpen, overdue, pendingVerify, resolved }
  }, [rows, categoryFilter])

  const filteredRows = useMemo(() => {
    const q = search.trim().toLowerCase()
    return rows.filter((r) => {
      if (categoryFilter !== "all" && resolveVulnerabilityCategory(r.asset_kind) !== categoryFilter) return false
      if (statusFilter === "active" && (r.status === "closed" || r.status === "waived")) return false
      if (statusFilter === "overdue" && !isVulnerabilityOverdue(r)) return false
      if (statusFilter !== "all" && statusFilter !== "active" && statusFilter !== "overdue" && r.status !== statusFilter) {
        return false
      }
      if (severityFilter !== "all" && r.severity !== severityFilter) return false
      if (systemFilter === "__unaligned__" && isRowAlignedToCmdb(r)) return false
      if (systemFilter !== "all" && systemFilter !== "__unaligned__" && r.business_system.trim() !== systemFilter) {
        return false
      }
      if (sourceFilter !== "all" && r.source_type !== sourceFilter) return false
      if (q) {
        const hay = `${r.title} ${r.cve_id} ${r.asset_name} ${r.endpoint_path} ${r.business_system} ${r.machine_name} ${r.owner} ${r.source_report}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [rows, categoryFilter, statusFilter, severityFilter, systemFilter, sourceFilter, search, isRowAlignedToCmdb])

  const handleUploadAndAnalyze = useCallback(async () => {
    if (!uploadFile) {
      setError("请先选择一份漏洞报告文件")
      return
    }
    const target = onlineTargets.find((t) => t.key === uploadTargetKey) ?? onlineTargets[0]
    if (!target) {
      setError("当前没有在线 Agent，无法上传并交由 AI 解析漏洞报告")
      return
    }
    if (!onAskAiFollowUp) {
      setError("当前页面未接入 AI 对话通道")
      return
    }
    setUploadBusy(true)
    setError("")
    setUploadProgress("正在上传报告到持久化文件库…")
    try {
      const importSessionId = `vuln-import-${Date.now().toString(36)}`
      const uploaded = await uploadFileToFileLibrary({
        session,
        target,
        sessionId: importSessionId,
        subdir: uploadSubdir,
        file: uploadFile,
        onProgress: setUploadProgress,
      })
      const prompt = buildVulnReportImportPrompt({
        filename: uploaded.filename,
        relativePath: uploaded.relativePath,
        workspacePath: uploaded.workspacePath,
        userNote: uploadNote,
        target,
      })
      setUploadOpen(false)
      setUploadFile(null)
      setUploadNote("")
      setUploadProgress("")
      onAskAiFollowUp({
        target,
        dedicatedSessionId: importSessionId,
        autoSend: true,
        origin: { view: "security", page: { section: "vulnerabilities" }, label: "返回漏洞管理" },
        prompt,
      })
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setUploadBusy(false)
      setUploadProgress("")
    }
  }, [uploadFile, uploadTargetKey, uploadSubdir, onlineTargets, onAskAiFollowUp, session, uploadNote])

  const handleAlignCmdbAssets = useCallback(async () => {
    if (alignBusy || rows.length === 0) return
    setAlignBusy(true)
    setError("")
    setNotice("")
    try {
      const latestCatalog = cmdb.systems.length > 0 ? cmdb : await fetchVulnerabilityCMDBCatalog()
      let updated = 0
      let matched = 0
      let fixedCategory = 0
      let fixedSeverity = 0
      let clearedAggregate = 0
      for (const row of rows) {
        const res = resolveVulnerabilityDraftWithCMDB(
          {
            title: row.title,
            severity: row.severity,
            status: row.status,
            cve_id: row.cve_id,
            asset_name: row.asset_name,
            asset_kind: row.asset_kind,
            endpoint_path: row.endpoint_path,
            business_system: row.business_system,
            business_system_id: row.business_system_id,
            machine_id: row.machine_id,
            machine_name: row.machine_name,
            owner: row.owner,
            due_date: row.due_date,
            summary: row.summary,
            remediation: row.remediation,
            source_type: row.source_type,
            source_report: row.source_report,
            workspace_path: row.workspace_path,
          },
          latestCatalog,
        )
        const d = res.draft
        const nextTitle = syncTitleSeverityTag(row.title, (d.severity as FindingSeverity) || row.severity)
        const changed =
          (d.business_system ?? "") !== row.business_system ||
          (d.business_system_id ?? "") !== row.business_system_id ||
          (d.asset_kind ?? row.asset_kind) !== row.asset_kind ||
          (d.severity ?? row.severity) !== row.severity ||
          (d.asset_name ?? row.asset_name) !== row.asset_name ||
          (d.endpoint_path ?? "") !== row.endpoint_path ||
          (d.machine_id ?? "") !== row.machine_id ||
          nextTitle !== row.title
        if (!changed) continue
        if (d.business_system_id && d.business_system_id !== row.business_system_id) matched++
        if ((d.asset_kind ?? row.asset_kind) !== row.asset_kind) fixedCategory++
        if ((d.severity ?? row.severity) !== row.severity) fixedSeverity++
        if (res.matchStatus === "rejected_aggregate") clearedAggregate++
        await upsertVulnerability(
          session,
          { ...d, title: nextTitle },
          {
            existing: row,
            action: "cmdb_aligned",
            note: res.matchReason || res.warnings.join("；") || "自动对齐 CMDB 资产台账",
          },
        )
        updated++
      }
      if (updated === 0) {
        setNotice("全部漏洞记录已与当前 CMDB 台账、分类及等级保持一致，无需更新。")
      } else {
        const parts = [
          `更新 ${updated} 条`,
          matched > 0 ? `CMDB 系统关联 ${matched} 条` : "",
          fixedCategory > 0 ? `校正分类 ${fixedCategory} 条` : "",
          fixedSeverity > 0 ? `校正等级 ${fixedSeverity} 条` : "",
          clearedAggregate > 0 ? `清理汇总报告名 ${clearedAggregate} 条` : "",
        ].filter(Boolean)
        setNotice(`批量对齐完成：${parts.join("，")}。`)
      }
      await loadRows()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setAlignBusy(false)
    }
  }, [alignBusy, rows, cmdb, session, loadRows])

  const handleSaveTransition = useCallback(async () => {
    if (!activeVuln) return
    if (editStatus === "waived" && !editWaiveReason.trim()) {
      setError("标为「已豁免」时请填写豁免或误报理由")
      return
    }
    setBusy(true)
    setError("")
    try {
      const selectedSys = editSystemId ? cmdbSystemById.get(editSystemId) : undefined
      const nextBusinessSystem = selectedSys ? selectedSys.name : editSystemName.trim()
      const nextTitle = syncTitleSeverityTag(activeVuln.title, editSeverity)
      await upsertVulnerability(
        session,
        {
          title: nextTitle,
          severity: editSeverity,
          asset_name: editAssetName.trim(),
          asset_kind: vulnCategoryToAssetKind(editCategory),
          business_system_id: selectedSys ? selectedSys.asset_id : "",
          business_system: nextBusinessSystem,
          status: editStatus,
          owner: editOwner,
          due_date: editDueDate,
          verified_run_id: editVerifiedRunId,
          waive_reason: editWaiveReason,
        },
        {
          existing: activeVuln,
          action: editStatus !== activeVuln.status ? `status:${editStatus}` : "updated",
          note: editNote || (editStatus === "waived" ? editWaiveReason : undefined),
        },
      )
      setNotice(`漏洞「${nextTitle}」已更新为「${VULN_STATUS_META[editStatus].label}」`)
      setActiveVuln(null)
      await loadRows()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }, [
    activeVuln,
    cmdbSystemById,
    editAssetName,
    editCategory,
    editSeverity,
    editSystemId,
    editSystemName,
    editStatus,
    editOwner,
    editDueDate,
    editVerifiedRunId,
    editWaiveReason,
    editNote,
    session,
    loadRows,
  ])

  const handleDelete = useCallback(
    async (record: VulnerabilityRecord) => {
      setBusy(true)
      setError("")
      try {
        await deleteVulnerability(session, record)
        setNotice(`已删除漏洞记录「${record.title}」`)
        if (activeVuln?.id === record.id) setActiveVuln(null)
        await loadRows()
      } catch (err: unknown) {
        setError(err instanceof Error ? err.message : String(err))
      } finally {
        setBusy(false)
      }
    },
    [session, activeVuln, loadRows],
  )

  const askAiForVuln = useCallback(
    (record: VulnerabilityRecord) => {
      if (!onAskAiFollowUp) return
      const target =
        targets.find((t) => t.cluster === record.cluster && t.instance === record.instance && t.status !== "offline") ??
        (selectedTarget && selectedTarget.status !== "offline" ? selectedTarget : null) ??
        onlineTargets[0] ??
        null
      onAskAiFollowUp({
        target,
        dedicatedSessionId: `vuln-${record.id}`,
        autoSend: false,
        origin: { view: "security", page: { section: "vulnerabilities" }, vulnId: record.id, label: "返回漏洞管理" },
        prompt: [
          `请帮我核实并协助制定漏洞「${record.title}」的修复与复测方案（先只读核查，不要直接执行变更）：`,
          `- 严重等级：${SEVERITY_LABELS[record.severity] || record.severity} · 当前状态：${VULN_STATUS_META[record.status].label}`,
          record.cve_id ? `- CVE/通报号：${record.cve_id}` : "",
          record.asset_name ? `- 关联资产：${record.asset_name}${record.business_system ? `（${record.business_system}）` : ""}` : "",
          record.summary ? `- 漏洞简述：${record.summary}` : "",
          record.remediation ? `- 现有整改建议：${record.remediation}` : "",
        ]
          .filter(Boolean)
          .join("\n"),
      })
    },
    [onAskAiFollowUp, targets, selectedTarget, onlineTargets],
  )

  const columns = useMemo<ColumnDef<VulnerabilityRecord>[]>(
    () => [
      {
        id: "title",
        header: "漏洞与编号",
        cell: ({ row }) => {
          const r = row.original
          return (
            <div className="min-w-48 space-y-0.5">
              <button
                type="button"
                onClick={() => openDetail(r)}
                className="cursor-pointer text-left font-medium text-foreground hover:text-primary hover:underline"
              >
                <DataTableEllipsis maxWidth="lg">{r.title}</DataTableEllipsis>
              </button>
              <div className="flex flex-wrap items-center gap-1.5 text-2xs text-muted-foreground">
                {r.cve_id && <span className="font-mono">{r.cve_id}</span>}
                {r.source_report && <span className="truncate">{r.source_report}</span>}
              </div>
            </div>
          )
        },
      },
      {
        id: "category",
        header: "分类",
        cell: ({ row }) => {
          const meta = VULN_CATEGORY_META[resolveVulnerabilityCategory(row.original.asset_kind)]
          return <Badge variant={meta.variant}>{meta.label}</Badge>
        },
      },
      {
        id: "severity",
        header: "等级",
        cell: ({ row }) => (
          <Badge variant={SEVERITY_BADGE[row.original.severity]}>
            {SEVERITY_LABELS[row.original.severity] || row.original.severity}
          </Badge>
        ),
      },
      {
        id: "status",
        header: "状态",
        cell: ({ row }) => {
          const r = row.original
          const meta = VULN_STATUS_META[r.status]
          const overdue = isVulnerabilityOverdue(r)
          return (
            <div className="flex flex-wrap items-center gap-1">
              <Badge variant={meta.variant}>{meta.label}</Badge>
              {overdue && <Badge variant="danger">已超期</Badge>}
            </div>
          )
        },
      },
      {
        id: "asset",
        header: "关联资产 / 业务系统",
        cell: ({ row }) => {
          const r = row.original
          const aligned = isRowAlignedToCmdb(r)
          return (
            <div className="space-y-0.5 text-xs">
              <div className="font-mono text-foreground">{r.asset_name || "未关联资产"}</div>
              {r.endpoint_path && (
                <div className="truncate font-mono text-2xs text-muted-foreground" title={r.endpoint_path}>
                  {r.endpoint_path}
                </div>
              )}
              <div className="flex flex-wrap items-center gap-1 text-2xs text-muted-foreground">
                <span>{r.business_system || (r.machine_name ? `主机：${r.machine_name}` : "未关联业务系统")}</span>
                {!aligned && cmdb.systems.length > 0 && (
                  <Badge variant="warning">未对齐台账</Badge>
                )}
              </div>
            </div>
          )
        },
      },
      {
        id: "owner",
        header: "负责人 / 期限",
        cell: ({ row }) => {
          const r = row.original
          return (
            <div className="space-y-0.5 text-xs">
              <div>{r.owner || "未分配"}</div>
              <div className="font-mono text-2xs text-muted-foreground">{r.due_date || "—"}</div>
            </div>
          )
        },
      },
      {
        id: "source",
        header: "来源",
        cell: ({ row }) => (
          <span className="text-xs text-muted-foreground">
            {VULN_SOURCE_LABELS[row.original.source_type]}
          </span>
        ),
      },
      {
        id: "actions",
        header: "操作",
        cell: ({ row }) => {
          const r = row.original
          return (
            <DataTableRowActions
              primary={[{ label: "详情/流转", onClick: () => openDetail(r) }]}
              items={[
                ...(onAskAiFollowUp ? [{ label: "问 AI", onClick: () => askAiForVuln(r) }] : []),
                { label: "删除", onClick: () => void handleDelete(r), disabled: busy, destructive: true },
              ]}
            />
          )
        },
      },
    ],
    [openDetail, onAskAiFollowUp, askAiForVuln, busy, handleDelete, isRowAlignedToCmdb, cmdb.systems.length],
  )

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-0.5">
          <h2 className="text-sm font-semibold text-foreground">漏洞台账与闭环跟踪</h2>
          <p className="text-xs text-muted-foreground">
            报告统一归档至持久化知识库（<code className="font-mono">/root/kb/security-reports/</code>），由 AI 解析并按「主机漏洞 / 代码漏洞 / 网站漏洞」三大类入库管理。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="primary"
            disabled={onlineTargets.length === 0 || !onAskAiFollowUp}
            onClick={() => setUploadOpen(true)}
          >
            <Upload className="size-3.5" aria-hidden="true" />
            上传报告至文件库（AI 分析）
          </Button>
          {cmdb.systems.length > 0 && rows.length > 0 && (
            <Button
              size="sm"
              variant="default"
              disabled={alignBusy || loading}
              onClick={() => void handleAlignCmdbAssets()}
            >
              <Link2 className="size-3.5" aria-hidden="true" />
              {alignBusy ? "对齐中…" : "对齐 CMDB 资产"}
            </Button>
          )}
          <Button
            size="sm"
            variant="default"
            disabled={filteredRows.length === 0}
            onClick={() => downloadCsv("doops-vulnerabilities.csv", buildVulnerabilityCsv(filteredRows))}
          >
            <Download className="size-3.5" aria-hidden="true" />
            导出 CSV
          </Button>
          <Button size="sm" variant="default" disabled={loading} onClick={() => void loadRows()}>
            <RefreshCw className={`size-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
            刷新
          </Button>
        </div>
      </div>

      {error && <StatusBanner tone="error">{error}</StatusBanner>}
      {notice && <StatusBanner tone="success">{notice}</StatusBanner>}

      <SegmentedControl<"all" | VulnerabilityCategory>
        ariaLabel="漏洞分类筛选"
        value={categoryFilter}
        onChange={setCategoryFilter}
        options={[
          { value: "all", label: `全部 (${categoryCounts.all})` },
          { value: "host", label: `主机漏洞 (${categoryCounts.host})` },
          { value: "code", label: `代码漏洞 (${categoryCounts.code})` },
          { value: "web", label: `网站漏洞 (${categoryCounts.web})` },
        ]}
      />

      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <button
          type="button"
          onClick={() => {
            setStatusFilter("active")
            setSeverityFilter("all")
          }}
          className="cursor-pointer rounded-lg border bg-card p-3 text-left transition-colors hover:bg-muted/40"
        >
          <div className="text-xs text-muted-foreground">待处理严重 / 高危</div>
          <div className="mt-1 font-mono text-xl font-semibold text-destructive">{kpis.highOpen}</div>
        </button>
        <button
          type="button"
          onClick={() => setStatusFilter("overdue")}
          className="cursor-pointer rounded-lg border bg-card p-3 text-left transition-colors hover:bg-muted/40"
        >
          <div className="text-xs text-muted-foreground">已超期未关闭</div>
          <div className="mt-1 font-mono text-xl font-semibold text-warning">{kpis.overdue}</div>
        </button>
        <button
          type="button"
          onClick={() => setStatusFilter("pending_verify")}
          className="cursor-pointer rounded-lg border bg-card p-3 text-left transition-colors hover:bg-muted/40"
        >
          <div className="text-xs text-muted-foreground">待复测验证</div>
          <div className="mt-1 font-mono text-xl font-semibold text-primary">{kpis.pendingVerify}</div>
        </button>
        <button
          type="button"
          onClick={() => setStatusFilter("closed")}
          className="cursor-pointer rounded-lg border bg-card p-3 text-left transition-colors hover:bg-muted/40"
        >
          <div className="text-xs text-muted-foreground">已关闭 / 已豁免</div>
          <div className="mt-1 font-mono text-xl font-semibold text-success">{kpis.resolved}</div>
        </button>
      </div>

      <FilterBar>
        <Select scale="sm" className="w-36" value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
          <option value="active">全部未关闭</option>
          <option value="all">全部状态</option>
          <option value="overdue">仅已超期</option>
          <option value="open">待确认</option>
          <option value="triaged">待修复</option>
          <option value="in_progress">修复中</option>
          <option value="pending_verify">待复测</option>
          <option value="closed">已关闭</option>
          <option value="waived">已豁免</option>
        </Select>
        <Select scale="sm" className="w-32" value={severityFilter} onChange={(e) => setSeverityFilter(e.target.value)}>
          <option value="all">全部等级</option>
          <option value="critical">严重</option>
          <option value="high">高危</option>
          <option value="medium">中危</option>
          <option value="low">低危</option>
          <option value="info">提示</option>
        </Select>
        <Select scale="sm" className="w-44" value={systemFilter} onChange={(e) => setSystemFilter(e.target.value)}>
          <option value="all">全部业务系统</option>
          {systemFilterOptions.unalignedCount > 0 && (
            <option value="__unaligned__">未对齐 CMDB（{systemFilterOptions.unalignedCount}）</option>
          )}
          {systemFilterOptions.items.map(([name, count]) => (
            <option key={name} value={name}>
              {name}（{count}）
            </option>
          ))}
        </Select>
        <Select scale="sm" className="w-40" value={sourceFilter} onChange={(e) => setSourceFilter(e.target.value)}>
          <option value="all">全部来源</option>
          <option value="external_report">外部报告（AI 导入）</option>
          <option value="internal_scan">平台巡检转入</option>
          <option value="manual">手工登记</option>
        </Select>
        <Input
          scale="sm"
          className="min-w-52 flex-1"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="搜索漏洞标题、CVE、资产、负责人或报告名…"
          aria-label="搜索漏洞"
        />
      </FilterBar>

      {loading ? (
        <Skeleton className="h-44 w-full" />
      ) : filteredRows.length === 0 ? (
        <EmptyState
          title="暂无匹配的漏洞记录"
          description="点击右上角「上传报告（AI 解析入库）」导入渗透测试或通报报告，或在「巡检风险发现」中将高危项一键转入跟踪。"
        />
      ) : (
        <DataTable columns={columns} data={filteredRows} getRowId={(r) => r.id} />
      )}

      {/* 上传漏洞报告并交由 AI 对话解析入库弹窗 */}
      <Dialog open={uploadOpen} onOpenChange={(open) => !uploadBusy && setUploadOpen(open)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>上传漏洞报告到知识库并由 AI 分析</DialogTitle>
            <DialogDescription>
              报告将持久化保存至目标 Agent 知识库目录 <code className="font-mono">/root/kb/security-reports/</code>，随后自动进入 AI 对话按「主机漏洞 / 代码漏洞 / 网站漏洞」解析归类，确认后一键入库。
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">执行解析的在线 Agent</label>
              <Select
                scale="sm"
                value={uploadTargetKey}
                onChange={(e) => setUploadTargetKey(e.target.value)}
                disabled={uploadBusy}
              >
                {onlineTargets.map((t) => (
                  <option key={t.key} value={t.key}>
                    {t.cluster}/{t.instance}
                  </option>
                ))}
              </Select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">归档到文件库目录</label>
              <Select
                scale="sm"
                value={uploadSubdir}
                onChange={(e) => setUploadSubdir(e.target.value)}
                disabled={uploadBusy}
              >
                <option value="security-reports">security-reports/（综合报告，AI 自动按主机/代码/网站三分类）</option>
                <option value="security-reports/host">security-reports/host/（主机漏扫报告）</option>
                <option value="security-reports/code">security-reports/code/（代码安全审查报告）</option>
                <option value="security-reports/web">security-reports/web/（网站渗透测试报告）</option>
              </Select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">漏洞报告文件（PDF / DOCX / XLSX / CSV / HTML / MD / 截图）</label>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  disabled={uploadBusy}
                  onClick={() => fileInputRef.current?.click()}
                >
                  选择文件
                </Button>
                <span className="text-xs text-muted-foreground">
                  {uploadFile ? `${uploadFile.name}（${Math.max(1, Math.round(uploadFile.size / 1024))} KB）` : "尚未选择文件"}
                </span>
                <input
                  ref={fileInputRef}
                  type="file"
                  className="hidden"
                  accept=".pdf,.doc,.docx,.xls,.xlsx,.csv,.html,.htm,.md,.txt,.json,.png,.jpg,.jpeg"
                  onChange={(e) => setUploadFile(e.target.files?.[0] ?? null)}
                />
              </div>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">给 AI 的补充要求（可选）</label>
              <Textarea
                rows={3}
                value={uploadNote}
                onChange={(e) => setUploadNote(e.target.value)}
                disabled={uploadBusy}
                placeholder="例如：忽略测试环境漏洞、高危项默认截止日期设为本周五、优先核查公网站点是否仍可复现…"
              />
            </div>
            {uploadProgress && <StatusBanner tone="info">{uploadProgress}</StatusBanner>}
          </DialogBody>
          <DialogFooter>
            <Button size="sm" variant="ghost" disabled={uploadBusy} onClick={() => setUploadOpen(false)}>
              取消
            </Button>
            <Button
              size="sm"
              variant="primary"
              disabled={uploadBusy || !uploadFile}
              onClick={() => void handleUploadAndAnalyze()}
            >
              <Sparkles className="size-3.5" aria-hidden="true" />
              {uploadBusy ? "上传中…" : "上传并进入 AI 解析对话"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 漏洞详情与生命周期流转抽屉 */}
      <Sheet open={Boolean(activeVuln)} onOpenChange={(open) => !open && setActiveVuln(null)}>
        <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-xl">
          {activeVuln && (
            <div className="space-y-4">
              <SheetHeader>
                <SheetTitle>{activeVuln.title}</SheetTitle>
                <SheetDescription>
                  {activeVuln.cve_id ? `${activeVuln.cve_id} · ` : ""}
                  {VULN_SOURCE_LABELS[activeVuln.source_type]}
                  {activeVuln.source_report ? ` · ${activeVuln.source_report}` : ""}
                </SheetDescription>
              </SheetHeader>

              <div className="flex flex-wrap items-center gap-2">
                <Badge variant={SEVERITY_BADGE[activeVuln.severity]}>
                  {SEVERITY_LABELS[activeVuln.severity] || activeVuln.severity}
                </Badge>
                <Badge variant={VULN_STATUS_META[activeVuln.status].variant}>
                  {VULN_STATUS_META[activeVuln.status].label}
                </Badge>
                {activeVuln.asset_name && (
                  <Badge variant="outline" className="font-mono">
                    {activeVuln.asset_name}
                  </Badge>
                )}
                {onAskAiFollowUp && (
                  <Button size="sm" variant="primary" onClick={() => askAiForVuln(activeVuln)}>
                    <Sparkles className="size-3.5" aria-hidden="true" />
                    让 AI 核实 / 协助修复
                  </Button>
                )}
              </div>

              {activeVuln.summary && (
                <div className="space-y-1 rounded-md bg-muted/25 p-3 text-xs">
                  <div className="font-medium text-foreground">漏洞描述</div>
                  <p className="whitespace-pre-wrap text-muted-foreground">{activeVuln.summary}</p>
                </div>
              )}

              {activeVuln.remediation && (
                <div className="space-y-1 rounded-md bg-muted/25 p-3 text-xs">
                  <div className="font-medium text-foreground">整改建议</div>
                  <p className="whitespace-pre-wrap text-muted-foreground">{activeVuln.remediation}</p>
                </div>
              )}

              {activeVuln.workspace_path && (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/25 px-3 py-2 text-xs">
                  <span className="min-w-0 truncate text-muted-foreground">
                    关联原始报告：<span className="font-mono text-foreground">{activeVuln.workspace_path}</span>
                  </span>
                  {onOpenFileInLibrary && (
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() => {
                        const target =
                          targets.find(
                            (t) =>
                              t.cluster === activeVuln.cluster &&
                              t.instance === activeVuln.instance &&
                              t.status !== "offline",
                          ) ??
                          selectedTarget ??
                          onlineTargets[0] ??
                          null
                        setActiveVuln(null)
                        onOpenFileInLibrary(activeVuln.workspace_path, target)
                      }}
                    >
                      在文件库中打开
                    </Button>
                  )}
                </div>
              )}

              {activeVuln.verified_run_id && onOpenInspectionRun && (
                <div className="flex items-center justify-between rounded-md bg-muted/25 px-3 py-2 text-xs">
                  <span className="text-muted-foreground">
                    关联复测报告：<span className="font-mono text-foreground">{activeVuln.verified_run_id}</span>
                  </span>
                  <Button size="sm" variant="ghost" onClick={() => onOpenInspectionRun(activeVuln.verified_run_id)}>
                    查看复测报告
                  </Button>
                </div>
              )}

              <div className="space-y-3 border-t pt-3">
                <div className="text-xs font-semibold text-foreground">资产关联与生命周期流转</div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">漏洞分类</label>
                    <Select
                      scale="sm"
                      value={editCategory}
                      onChange={(e) => setEditCategory(e.target.value as VulnerabilityCategory)}
                    >
                      <option value="host">主机漏洞</option>
                      <option value="code">代码漏洞</option>
                      <option value="web">网站漏洞</option>
                    </Select>
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">严重等级</label>
                    <Select
                      scale="sm"
                      value={editSeverity}
                      onChange={(e) => setEditSeverity(e.target.value as FindingSeverity)}
                    >
                      <option value="critical">严重</option>
                      <option value="high">高危</option>
                      <option value="medium">中危</option>
                      <option value="low">低危</option>
                      <option value="info">提示</option>
                    </Select>
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">关联资产（域名 / IP:端口 / 仓库）</label>
                    <Input
                      scale="sm"
                      value={editAssetName}
                      onChange={(e) => setEditAssetName(e.target.value)}
                      placeholder="例如：portal.example.edu 或 192.0.2.10:8443"
                    />
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">关联业务系统（CMDB 台账）</label>
                    <Select
                      scale="sm"
                      value={editSystemId}
                      onChange={(e) => {
                        const nextId = e.target.value
                        setEditSystemId(nextId)
                        const matched = nextId ? cmdbSystemById.get(nextId) : undefined
                        setEditSystemName(matched ? matched.name : "")
                      }}
                    >
                      <option value="">暂不关联 CMDB 系统</option>
                      {sortedCmdbSystems.map((s) => (
                        <option key={s.asset_id} value={s.asset_id}>
                          {s.name}
                          {s.owner ? `（${s.owner}）` : ""}
                        </option>
                      ))}
                    </Select>
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">当前状态</label>
                    <Select
                      scale="sm"
                      value={editStatus}
                      onChange={(e) => setEditStatus(e.target.value as VulnerabilityStatus)}
                    >
                      <option value="open">待确认</option>
                      <option value="triaged">待修复</option>
                      <option value="in_progress">修复中</option>
                      <option value="pending_verify">待复测</option>
                      <option value="closed">已关闭</option>
                      <option value="waived">已豁免（误报/风险接受）</option>
                    </Select>
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">负责人</label>
                    <Input
                      scale="sm"
                      value={editOwner}
                      onChange={(e) => setEditOwner(e.target.value)}
                      placeholder="例如：张工 / 业务运维"
                    />
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">整改截止日期</label>
                    <Input
                      scale="sm"
                      value={editDueDate}
                      onChange={(e) => setEditDueDate(e.target.value)}
                      placeholder="YYYY-MM-DD"
                    />
                  </div>
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">复测执行报告 ID（可选）</label>
                    <Input
                      scale="sm"
                      value={editVerifiedRunId}
                      onChange={(e) => setEditVerifiedRunId(e.target.value)}
                      placeholder="run_xxxxxxxx"
                    />
                  </div>
                </div>
                {editStatus === "waived" && (
                  <div className="space-y-1">
                    <label className="text-2xs text-muted-foreground">豁免 / 误报理由（必填）</label>
                    <Input
                      scale="sm"
                      value={editWaiveReason}
                      onChange={(e) => setEditWaiveReason(e.target.value)}
                      placeholder="例如：仅内网测试环境可访问，已做 ACL 隔离"
                    />
                  </div>
                )}
                <div className="space-y-1">
                  <label className="text-2xs text-muted-foreground">处置备注（写入时间线）</label>
                  <Input
                    scale="sm"
                    value={editNote}
                    onChange={(e) => setEditNote(e.target.value)}
                    placeholder="记录修复动作、变更单号或复测结果…"
                  />
                </div>
                <div className="flex justify-end gap-2">
                  <Button size="sm" variant="ghost" onClick={() => setActiveVuln(null)}>
                    关闭
                  </Button>
                  <Button size="sm" variant="primary" disabled={busy} onClick={() => void handleSaveTransition()}>
                    {busy ? "保存中…" : "保存状态变更"}
                  </Button>
                </div>
              </div>

              {activeVuln.timeline.length > 0 && (
                <div className="space-y-2 border-t pt-3">
                  <div className="text-xs font-semibold text-foreground">处置时间线</div>
                  <div className="space-y-1.5">
                    {[...activeVuln.timeline].reverse().map((ev, idx) => (
                      <div key={`${ev.at}-${idx}`} className="rounded-md bg-muted/25 px-2.5 py-1.5 text-xs">
                        <div className="flex items-center justify-between gap-2 text-2xs text-muted-foreground">
                          <span>{ev.actor} · {ev.action}</span>
                          <span className="font-mono">{formatDateTime(ev.at)}</span>
                        </div>
                        {ev.note && <div className="mt-0.5 text-foreground">{ev.note}</div>}
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </SheetContent>
      </Sheet>
    </div>
  )
}
