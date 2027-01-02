"use client"

import { useEffect, useMemo, useState } from "react"
import {
  ExternalLink,
  FileText,
  Globe,
  Layers,
  Search,
  Server,
  Shield,
  ShieldCheck,
  Sparkles,
  Zap,
} from "lucide-react"
import {
  Badge,
  Button,
  DataTable,
  DataTableEllipsis,
  DataTableRowActions,
  EmptyState,
  FilterBar,
  Input,
  PageSection,
  SegmentedControl,
  Select,
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  StatusBanner,
  type ColumnDef,
} from "@/components/ui"
import { formatDateTime } from "@/lib/core/format"
import type { FindingSeverity } from "@/lib/monitor/inspection-scoring"
import {
  SEVERITY_LABELS,
  type SecurityDefenseRow,
  type SecurityHostRiskRow,
  type SecurityRiskSurfaces,
  type SecuritySystemRiskRow,
  type SecurityWebExposureRow,
} from "@/lib/security/security-center"

export type SecuritySurfaceLens = "web" | "hosts" | "systems" | "defenses"

type SelectedRiskDossier =
  | { lens: "web"; item: SecurityWebExposureRow }
  | { lens: "hosts"; item: SecurityHostRiskRow }
  | { lens: "systems"; item: SecuritySystemRiskRow }
  | { lens: "defenses"; item: SecurityDefenseRow }

const RISK_STATUS_BADGE: Record<
  "critical" | "warning" | "monitored" | "healthy" | "uncovered",
  { label: string; variant: "danger" | "warning" | "primary" | "success" | "outline" }
> = {
  critical: { label: "严重/高危", variant: "danger" },
  warning: { label: "存在告警", variant: "warning" },
  monitored: { label: "外网暴露监测中", variant: "primary" },
  healthy: { label: "运行正常", variant: "success" },
  uncovered: { label: "待首次采集", variant: "outline" },
}

const SEVERITY_BADGE: Record<FindingSeverity, "danger" | "warning" | "primary" | "default"> = {
  critical: "danger",
  high: "danger",
  medium: "warning",
  low: "primary",
  info: "default",
}

export function SecurityRiskSurfacesView({
  surfaces,
  initialLens = "web",
  onLensChange,
  onOpenPlugin,
  onOpenMachineLedger,
  onOpenSystemsLedger,
  onOpenRepositoryCatalog,
  onLaunchAiWithContext,
  onExportSystemReport,
}: {
  surfaces: SecurityRiskSurfaces
  initialLens?: SecuritySurfaceLens
  onLensChange?: (next: SecuritySurfaceLens) => void
  onOpenPlugin?: (pluginId: string) => void
  onOpenMachineLedger?: (machineId?: string) => void
  onOpenSystemsLedger?: () => void
  onOpenRepositoryCatalog?: () => void
  onLaunchAiWithContext?: (kind: "vuln_hunt" | "incident_diagnose" | "emergency_response", assetContext: string) => void
  onExportSystemReport?: (systemName: string) => void
}) {
  const [lens, setLensState] = useState<SecuritySurfaceLens>(initialLens)
  useEffect(() => {
    setLensState(initialLens)
  }, [initialLens])
  const setLens = (next: SecuritySurfaceLens) => {
    setLensState(next)
    onLensChange?.(next)
  }
  const [query, setQuery] = useState("")
  const [statusFilter, setStatusFilter] = useState("all")
  const [keyOnly, setKeyOnly] = useState("all")
  const [dossier, setDossier] = useState<SelectedRiskDossier | null>(null)
  const hasActiveFilter = Boolean(query.trim()) || statusFilter !== "all" || keyOnly === "key"
  const clearFilters = () => {
    setQuery("")
    setStatusFilter("all")
    setKeyOnly("all")
  }

  const cov = surfaces.coverage

  const filteredWeb = useMemo(() => {
    const q = query.trim().toLowerCase()
    return surfaces.webExposures.filter((w) => {
      if (statusFilter !== "all" && w.status !== statusFilter) return false
      if (keyOnly === "key" && !w.isKeyAsset) return false
      if (!q) return true
      return `${w.name} ${w.domain} ${w.systemName} ${w.owner}`.toLowerCase().includes(q)
    })
  }, [keyOnly, query, statusFilter, surfaces.webExposures])

  const filteredHosts = useMemo(() => {
    const q = query.trim().toLowerCase()
    return surfaces.hostRisks.filter((h) => {
      if (statusFilter !== "all" && h.status !== statusFilter) return false
      if (keyOnly === "key" && !h.isKeyAsset) return false
      if (!q) return true
      return `${h.hostLabel} ${h.ip} ${h.owner} ${h.sysTag}`.toLowerCase().includes(q)
    })
  }, [keyOnly, query, statusFilter, surfaces.hostRisks])

  const filteredSystems = useMemo(() => {
    const q = query.trim().toLowerCase()
    return surfaces.systemRisks.filter((s) => {
      if (statusFilter !== "all" && s.status !== statusFilter) return false
      if (keyOnly === "key" && !s.isKeyAsset) return false
      if (!q) return true
      return `${s.systemName} ${s.owner}`.toLowerCase().includes(q)
    })
  }, [keyOnly, query, statusFilter, surfaces.systemRisks])

  const filteredDefenses = useMemo(() => {
    const q = query.trim().toLowerCase()
    return surfaces.defenses.filter((d) => {
      if (statusFilter !== "all" && d.status !== statusFilter) return false
      if (!q) return true
      return `${d.name} ${d.description} ${d.targetKey}`.toLowerCase().includes(q)
    })
  }, [query, statusFilter, surfaces.defenses])

  const webColumns = useMemo<ColumnDef<SecurityWebExposureRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "暴露入口 / 域名",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.name}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
            </div>
            <DataTableEllipsis maxWidth="md" className="font-mono text-xs text-muted-foreground">
              {row.original.domain}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "exposure",
        header: "暴露面 / 访问量",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <Badge variant={row.original.exposure === "external" ? "danger" : row.original.exposure === "internal" ? "primary" : "outline"}>
              {row.original.exposure === "external" ? "外网可见" : row.original.exposure === "internal" ? "仅内网" : "待确认"}
            </Badge>
            <div className="font-mono text-muted-foreground">
              {row.original.todayPv !== null ? `今日 ${row.original.todayPv.toLocaleString()} PV` : "—"}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "owner",
        header: "归属系统 / 部门",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <DataTableEllipsis maxWidth="sm" className="text-foreground">
              {row.original.systemName}
            </DataTableEllipsis>
            <div className="text-muted-foreground">{row.original.owner}</div>
          </div>
        ),
      },
      {
        accessorKey: "findingCount",
        header: "安全漏洞与暴露命中",
        cell: ({ row }) => (
          <div className="space-y-0.5 font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              风险 {row.original.findingCount}（高危+ {row.original.criticalHighCount}）
            </span>
            <div className="text-muted-foreground">
              Java/Actuator {row.original.actuatorCount} · 敏感/规则 {row.original.exposedPathCount} · TLS {row.original.tlsIssueCount}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "status",
        header: "暴露态",
        cell: ({ row }) => {
          const st = RISK_STATUS_BADGE[row.original.status]
          return <Badge variant={st.variant}>{st.label}</Badge>
        },
      },
      {
        id: "actions",
        header: "安全处置",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: "风险取证",
                onClick: () => setDossier({ lens: "web", item: row.original }),
              },
            ]}
            items={
              onLaunchAiWithContext
                ? [
                    {
                      label: row.original.exposure === "external" ? "应急关外网方案" : "AI 排查加固",
                      onClick: () =>
                        onLaunchAiWithContext(
                          row.original.exposure === "external" ? "emergency_response" : "vuln_hunt",
                          `${row.original.name} (${row.original.domain})`,
                        ),
                    },
                  ]
                : []
            }
          />
        ),
      },
    ],
    [onLaunchAiWithContext],
  )

  const hostColumns = useMemo<ColumnDef<SecurityHostRiskRow>[]>(
    () => [
      {
        accessorKey: "hostLabel",
        header: "涉险主机 / IP",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.hostLabel}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
            </div>
            <div className="font-mono text-xs text-muted-foreground">
              {row.original.ip}
              {row.original.sysTag ? ` · sys:${row.original.sysTag}` : ""}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "findingCount",
        header: "主机 / 端口 / 防线命中",
        cell: ({ row }) => (
          <div className="space-y-0.5 font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              风险 {row.original.findingCount}（高危+ {row.original.criticalHighCount}）
            </span>
            <div className="text-muted-foreground">
              主机安全 {row.original.runtimeFindingCount} · 高危端口 {row.original.portExposureCount} · 防线命中 {row.original.defenseAlertCount}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "owner",
        header: "归属部门",
        cell: ({ row }) => <span className="text-xs text-foreground">{row.original.owner}</span>,
      },
      {
        accessorKey: "status",
        header: "风险态",
        cell: ({ row }) => {
          const st = RISK_STATUS_BADGE[row.original.status]
          return <Badge variant={st.variant}>{st.label}</Badge>
        },
      },
      {
        id: "actions",
        header: "安全处置",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: "安全取证",
                onClick: () => setDossier({ lens: "hosts", item: row.original }),
              },
            ]}
            items={[
              ...(onLaunchAiWithContext
                ? [
                    {
                      label: "AI 入侵溯源",
                      onClick: () =>
                        onLaunchAiWithContext(
                          "incident_diagnose",
                          `涉险主机 ${row.original.hostLabel} (${row.original.ip})`,
                        ),
                    },
                  ]
                : []),
              ...(onOpenMachineLedger && row.original.machineAssetId
                ? [
                    {
                      label: "在机器资产中打开",
                      onClick: () => onOpenMachineLedger(row.original.machineAssetId!),
                    },
                  ]
                : []),
            ]}
          />
        ),
      },
    ],
    [onLaunchAiWithContext, onOpenMachineLedger],
  )

  const systemColumns = useMemo<ColumnDef<SecuritySystemRiskRow>[]>(
    () => [
      {
        accessorKey: "systemName",
        header: "涉险系统 / 代码范围",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.systemName}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点系统</Badge>}
            </div>
            <div className="text-xs text-muted-foreground">{row.original.owner}</div>
          </div>
        ),
      },
      {
        accessorKey: "codeBlockingCount",
        header: "代码安全风险",
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            {row.original.codeOpenCount > 0 ? (
              <span className={row.original.codeBlockingCount > 0 || row.original.codeSecretCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
                阻断 {row.original.codeBlockingCount} · 疑似凭据 {row.original.codeSecretCount} · 待修 {row.original.codeOpenCount}
              </span>
            ) : (
              <span className="text-muted-foreground">无代码阻断项</span>
            )}
          </div>
        ),
      },
      {
        accessorKey: "totalFindingCount",
        header: "跨层安全风险汇总",
        cell: ({ row }) => (
          <div className="space-y-0.5 font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              合计 {row.original.totalFindingCount}（高危+ {row.original.criticalHighCount}）
            </span>
            <div className="text-muted-foreground">
              暴露面 {row.original.webFindingCount} · 主机 {row.original.hostFindingCount} · 外网入口 {row.original.externalExposureCount}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "status",
        header: "风险态",
        cell: ({ row }) => {
          const st = RISK_STATUS_BADGE[row.original.status]
          return <Badge variant={st.variant}>{st.label}</Badge>
        },
      },
      {
        id: "actions",
        header: "安全处置",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: "风险明细",
                onClick: () => setDossier({ lens: "systems", item: row.original }),
              },
            ]}
            items={
              onExportSystemReport
                ? [
                    {
                      label: "生成整改通报",
                      onClick: () => onExportSystemReport(row.original.systemName),
                    },
                  ]
                : []
            }
          />
        ),
      },
    ],
    [onExportSystemReport],
  )

  const defenseColumns = useMemo<ColumnDef<SecurityDefenseRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "安全防线 / 数据安全组件",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="font-medium text-foreground">{row.original.name}</div>
            <DataTableEllipsis maxWidth="lg" className="text-xs text-muted-foreground">
              {row.original.description || row.original.slug}
            </DataTableEllipsis>
          </div>
        ),
      },
      {
        accessorKey: "metrics",
        header: "核心态势读数",
        cell: ({ row }) =>
          row.original.metrics.length > 0 ? (
            <div className="flex flex-wrap gap-1.5">
              {row.original.metrics.slice(0, 3).map((m) => (
                <Badge key={m.key} variant={m.status === "critical" ? "danger" : m.status === "warning" ? "warning" : "outline"}>
                  {m.label} {m.value}{m.unit}
                </Badge>
              ))}
            </div>
          ) : (
            <span className="text-xs text-muted-foreground">尚无采集样本</span>
          ),
      },
      {
        accessorKey: "findingCount",
        header: "告警 / 策略缺口",
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            风险 {row.original.findingCount} · 检查异常 {row.original.checkIssues}
          </div>
        ),
      },
      {
        accessorKey: "lastCollectedAtMs",
        header: "最近采集",
        cell: ({ row }) => (
          <span className="font-mono text-xs text-muted-foreground">
            {row.original.lastCollectedAtMs ? formatDateTime(row.original.lastCollectedAtMs) : "未采集"}
          </span>
        ),
      },
      {
        accessorKey: "status",
        header: "防线态",
        cell: ({ row }) => {
          const st = RISK_STATUS_BADGE[row.original.status]
          return <Badge variant={st.variant}>{st.label}</Badge>
        },
      },
      {
        id: "actions",
        header: "操作",
        cell: ({ row }) => (
          <DataTableRowActions
            primary={[
              {
                label: "防线详情",
                onClick: () => setDossier({ lens: "defenses", item: row.original }),
              },
            ]}
            items={
              row.original.hasWorkbench && row.original.pluginId && onOpenPlugin
                ? [
                    {
                      label: "打开工作台",
                      onClick: () => onOpenPlugin(row.original.pluginId!),
                    },
                  ]
                : []
            }
          />
        ),
      },
    ],
    [onOpenPlugin],
  )

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl<SecuritySurfaceLens>
          ariaLabel="选择安全风险视角"
          value={lens}
          onChange={(next) => {
            setLens(next)
            setQuery("")
            setStatusFilter("all")
            setKeyOnly("all")
          }}
          className="flex-wrap"
          options={[
            { value: "web", label: `对外暴露面 (${surfaces.webExposures.length})`, icon: <Globe className="size-3.5" aria-hidden="true" /> },
            { value: "hosts", label: `涉险主机 (${surfaces.hostRisks.length})`, icon: <Server className="size-3.5" aria-hidden="true" /> },
            { value: "systems", label: `应用与代码风险 (${surfaces.systemRisks.length})`, icon: <Layers className="size-3.5" aria-hidden="true" /> },
            { value: "defenses", label: `安全防线 (${surfaces.defenses.length})`, icon: <Shield className="size-3.5" aria-hidden="true" /> },
          ]}
        />
        <div className="flex flex-wrap items-center gap-1.5">
          {onOpenSystemsLedger && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenSystemsLedger}>
              <ExternalLink className="size-3.5" aria-hidden="true" />
              业务系统台账 ({cov.totalSystemsInCmdb})
            </Button>
          )}
          {onOpenMachineLedger && (
            <Button type="button" size="sm" variant="ghost" onClick={() => onOpenMachineLedger()}>
              <ExternalLink className="size-3.5" aria-hidden="true" />
              机器资产台账 ({cov.totalHostsInCmdb})
            </Button>
          )}
          {onOpenRepositoryCatalog && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenRepositoryCatalog}>
              <ExternalLink className="size-3.5" aria-hidden="true" />
              代码仓库 ({cov.totalRepositoriesInCmdb})
            </Button>
          )}
        </div>
      </div>

      <FilterBar>
        <div className="relative min-w-56 flex-1">
          <Search className="pointer-events-none absolute left-2.5 top-2.5 size-3.5 text-muted-foreground" aria-hidden="true" />
          <Input
            scale="sm"
            className="pl-8"
            placeholder={
              lens === "web"
                ? "搜索外网暴露站点、域名或归属部门…"
                : lens === "hosts"
                  ? "搜索涉险主机名、IP、归属部门或 sys 标签…"
                  : lens === "systems"
                    ? "搜索涉险业务系统或归属部门…"
                    : "搜索防线名称或设备描述…"
            }
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        <Select scale="sm" aria-label="按风险态筛选" value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
          <option value="all">全部状态</option>
          <option value="critical">严重/高危</option>
          <option value="warning">存在告警</option>
          {lens === "web" && <option value="monitored">外网暴露监测中</option>}
          {lens === "defenses" && <option value="healthy">运行正常</option>}
          {lens === "defenses" && <option value="uncovered">待首次采集</option>}
        </Select>
        {lens !== "defenses" && (
          <Select scale="sm" aria-label="按资产重要性筛选" value={keyOnly} onChange={(e) => setKeyOnly(e.target.value)}>
            <option value="all">全部等级</option>
            <option value="key">仅重点资产</option>
          </Select>
        )}
      </FilterBar>

      {lens === "web" && (
        <PageSection
          title="对外暴露面与站点安全风险"
          description={`仅聚焦外网可见或检出暴露漏洞的入口（已纳管去重域名 ${cov.totalWebsitesInCmdb} 个，全量业务系统与站点入口由 DoOps「业务系统」维护）。`}
        >
          {filteredWeb.length === 0 ? (
            <EmptyState
              icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
              title={hasActiveFilter ? "0 个匹配的站点" : "当前未发现高风险或外网暴露异常站点"}
              description={
                hasActiveFilter
                  ? `当前筛选条件${query.trim() ? `（关键词：“${query.trim()}”）` : ""}下没有匹配站点，不代表无安全风险。`
                  : "全量网站台账与可用性状态请在 DoOps「业务系统」中查看；如需专项排查可在「能力与规则」触发暴露面扫描。"
              }
              action={
                hasActiveFilter ? (
                  <Button type="button" size="sm" variant="default" onClick={clearFilters}>
                    清空筛选
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <DataTable columns={webColumns} data={filteredWeb} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "hosts" && (
        <PageSection
          title="涉险主机与运行安全告警"
          description="仅展示检出主机安全风险、高危端口暴露或防线按 IP 命中的涉险主机；全量机器登记、OS 与受管 SSH 凭据由 DoOps「机器资产」统一维护。"
          actions={
            onOpenMachineLedger ? (
              <Button type="button" size="sm" variant="default" onClick={() => onOpenMachineLedger()}>
                <ExternalLink className="size-3.5" aria-hidden="true" />
                前往机器资产查看主机覆盖
              </Button>
            ) : undefined
          }
        >
          {cov.totalHostsInCmdb > 0 && cov.scannedHosts < cov.totalHostsInCmdb && (
            <StatusBanner tone="info">
              主机安全覆盖度：近期已安全巡检 {cov.scannedHosts} / {cov.totalHostsInCmdb} 台（另有{" "}
              {cov.totalHostsInCmdb - cov.scannedHosts} 台未计入本次覆盖，具体原因需在 DoOps「机器资产」核实：可能为停用、未纳入、执行失败或尚未绑定凭据）。
            </StatusBanner>
          )}
          {filteredHosts.length === 0 ? (
            <EmptyState
              icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
              title={hasActiveFilter ? "0 台匹配的主机" : "当前已扫描主机未检出安全告警"}
              description={
                hasActiveFilter
                  ? `当前筛选条件${query.trim() ? `（关键词：“${query.trim()}”）` : ""}下没有匹配主机，不代表无安全风险。`
                  : "安全中心仅呈现涉险主机与安全取证；查看全量主机列表、资源水位与 SSH 凭据请前往 DoOps「机器资产」。"
              }
              action={
                hasActiveFilter ? (
                  <Button type="button" size="sm" variant="default" onClick={clearFilters}>
                    清空筛选
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <DataTable columns={hostColumns} data={filteredHosts} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "systems" && (
        <PageSection
          title="应用与代码安全风险汇聚"
          description="仅聚合存在代码安全阻断/疑似凭据或关联暴露面/主机安全风险的业务系统，点击可一键出具单系统双轨整改通报。"
        >
          {filteredSystems.length === 0 ? (
            <EmptyState
              icon={<ShieldCheck className="size-8 text-muted-foreground" aria-hidden="true" />}
              title={hasActiveFilter ? "0 个匹配的业务系统" : "当前暂无涉险业务系统或代码阻断项"}
              description={
                hasActiveFilter
                  ? `当前筛选条件${query.trim() ? `（关键词：“${query.trim()}”）` : ""}下没有匹配业务系统，不代表无安全风险。`
                  : "全量业务系统与代码仓库目录由 DoOps 资产台账维护；启用代码安全报告插件或暴露面扫描后，涉险系统将自动汇总至此。"
              }
              action={
                hasActiveFilter ? (
                  <Button type="button" size="sm" variant="default" onClick={clearFilters}>
                    清空筛选
                  </Button>
                ) : undefined
              }
            />
          ) : (
            <DataTable columns={systemColumns} data={filteredSystems} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "defenses" && (
        <PageSection
          title="安全防线与数据安全态势"
          description="DoSecurity 原生防线视角：集中汇总出口防火墙、上网行为审计、应用交付反代网关、数据安全平台与 WAF 的实时态势与策略缺口。"
        >
          {filteredDefenses.length === 0 ? (
            <EmptyState
              icon={<Shield className="size-8 text-muted-foreground" aria-hidden="true" />}
              title="尚未接入安全防线或数据安全插件"
              description="安装并启用防火墙、行为审计、反向代理或数据安全平台等安全插件（category: security）后将自动聚合至此。"
            />
          ) : (
            <DataTable columns={defenseColumns} data={filteredDefenses} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      <Sheet open={Boolean(dossier)} onOpenChange={(open) => !open && setDossier(null)}>
        <SheetContent side="right" className="w-full max-w-xl">
          {dossier && (
            <>
              <SheetHeader>
                <SheetTitle>
                  {dossier.lens === "hosts"
                    ? dossier.item.hostLabel
                    : dossier.lens === "systems"
                      ? dossier.item.systemName
                      : dossier.item.name}
                </SheetTitle>
                <SheetDescription>
                  {dossier.lens === "web"
                    ? `${dossier.item.domain} · ${dossier.item.owner}`
                    : dossier.lens === "hosts"
                      ? `涉险主机取证 · ${dossier.item.ip} · ${dossier.item.owner}`
                      : dossier.lens === "systems"
                        ? `系统安全风险汇聚 · 归属 ${dossier.item.owner}`
                        : `安全防线实时态势 · 目标 ${dossier.item.targetKey}`}
                </SheetDescription>
              </SheetHeader>
              <SheetBody className="space-y-4 overflow-y-auto px-4 py-4 text-xs">
                {dossier.lens === "web" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={RISK_STATUS_BADGE[dossier.item.status].variant}>
                        {RISK_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      <Badge variant={dossier.item.exposure === "external" ? "danger" : "primary"}>
                        {dossier.item.accessStrategy}
                      </Badge>
                      {dossier.item.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
                      {dossier.item.todayPv !== null && (
                        <Badge variant="outline">今日 {dossier.item.todayPv.toLocaleString()} PV</Badge>
                      )}
                    </div>
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">检出安全风险（{dossier.item.findings.length} 项）</div>
                      {dossier.item.findings.length === 0 ? (
                        <StatusBanner tone="info">当前为外网可见监测站点，尚未检出高危暴露漏洞。</StatusBanner>
                      ) : (
                        <div className="divide-y divide-border">
                          {dossier.item.findings.map((f) => (
                            <div key={f.uid} className="space-y-1 py-2.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge variant={SEVERITY_BADGE[f.severity]}>{SEVERITY_LABELS[f.severity]}</Badge>
                                <span className="font-medium text-foreground">{f.title}</span>
                              </div>
                              <div className="font-mono text-muted-foreground">{f.evidence}</div>
                              <div className="text-muted-foreground">建议：{f.recommendation}</div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  </>
                )}

                {dossier.lens === "hosts" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={RISK_STATUS_BADGE[dossier.item.status].variant}>
                        {RISK_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      {dossier.item.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
                      {dossier.item.sysTag && <Badge variant="outline">sys:{dossier.item.sysTag}</Badge>}
                    </div>
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">跨源安全告警（{dossier.item.findings.length} 项）</div>
                      <div className="divide-y divide-border">
                        {dossier.item.findings.map((f) => (
                          <div key={f.uid} className="space-y-1 py-2.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={SEVERITY_BADGE[f.severity]}>{SEVERITY_LABELS[f.severity]}</Badge>
                              <span className="font-medium text-foreground">{f.title}</span>
                            </div>
                            <div className="font-mono text-muted-foreground">{f.evidence}</div>
                            <div className="text-muted-foreground">建议：{f.recommendation}</div>
                          </div>
                        ))}
                      </div>
                    </div>
                  </>
                )}

                {dossier.lens === "systems" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={RISK_STATUS_BADGE[dossier.item.status].variant}>
                        {RISK_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      <Badge variant="outline">暴露面风险 {dossier.item.webFindingCount}</Badge>
                      <Badge variant="outline">主机风险 {dossier.item.hostFindingCount}</Badge>
                      {dossier.item.codeBlockingCount > 0 && (
                        <Badge variant="danger">代码阻断 {dossier.item.codeBlockingCount}</Badge>
                      )}
                      {dossier.item.codeSecretCount > 0 && (
                        <Badge variant="danger">疑似凭据 {dossier.item.codeSecretCount}</Badge>
                      )}
                    </div>
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">关联风险清单（{dossier.item.findings.length} 项）</div>
                      <div className="divide-y divide-border">
                        {dossier.item.findings.map((f) => (
                          <div key={f.uid} className="space-y-1 py-2.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={SEVERITY_BADGE[f.severity]}>{SEVERITY_LABELS[f.severity]}</Badge>
                              <span className="font-medium text-foreground">{f.title}</span>
                            </div>
                            <div className="font-mono text-muted-foreground">{f.asset}</div>
                            <div className="text-muted-foreground">建议：{f.recommendation}</div>
                          </div>
                        ))}
                      </div>
                    </div>
                  </>
                )}

                {dossier.lens === "defenses" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={RISK_STATUS_BADGE[dossier.item.status].variant}>
                        {RISK_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      <Badge variant="outline">生效定时计划 {dossier.item.activeScheduleCount}</Badge>
                      <Badge variant="outline">风险发现 {dossier.item.findingCount}</Badge>
                    </div>
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">最新关键防线指标</div>
                      {dossier.item.metrics.length === 0 ? (
                        <StatusBanner tone="info">尚无结构化指标样本，请先在专项工作台执行一次采集。</StatusBanner>
                      ) : (
                        <div className="divide-y divide-border">
                          {dossier.item.metrics.map((m) => (
                            <div key={m.key} className="flex items-center justify-between py-2">
                              <span className="text-muted-foreground">{m.label}</span>
                              <span className="font-mono font-medium text-foreground">
                                {m.value} {m.unit}
                              </span>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  </>
                )}
              </SheetBody>
              <SheetFooter className="flex flex-wrap gap-2 border-t border-border px-4 py-3">
                {dossier.lens === "web" && onLaunchAiWithContext && (
                  <>
                    <Button
                      type="button"
                      size="sm"
                      variant="primary"
                      onClick={() => {
                        const ctx = `${dossier.item.name} (${dossier.item.domain})`
                        setDossier(null)
                        onLaunchAiWithContext("vuln_hunt", ctx)
                      }}
                    >
                      <Sparkles className="size-3.5" aria-hidden="true" />
                      AI 加固方案
                    </Button>
                    {dossier.item.exposure === "external" && (
                      <Button
                        type="button"
                        size="sm"
                        variant="danger"
                        onClick={() => {
                          const ctx = `${dossier.item.name} (${dossier.item.domain})，当前为外网可见`
                          setDossier(null)
                          onLaunchAiWithContext("emergency_response", ctx)
                        }}
                      >
                        <Zap className="size-3.5" aria-hidden="true" />
                        应急关外网方案
                      </Button>
                    )}
                  </>
                )}
                {dossier.lens === "hosts" && (
                  <>
                    {onLaunchAiWithContext && (
                      <Button
                        type="button"
                        size="sm"
                        variant="primary"
                        onClick={() => {
                          const ctx = `涉险主机 ${dossier.item.hostLabel} (${dossier.item.ip})`
                          setDossier(null)
                          onLaunchAiWithContext("incident_diagnose", ctx)
                        }}
                      >
                        <Sparkles className="size-3.5" aria-hidden="true" />
                        AI 入侵溯源
                      </Button>
                    )}
                    {onOpenMachineLedger && dossier.item.machineAssetId && (
                      <Button
                        type="button"
                        size="sm"
                        variant="default"
                        onClick={() => {
                          const id = dossier.item.machineAssetId!
                          setDossier(null)
                          onOpenMachineLedger(id)
                        }}
                      >
                        <ExternalLink className="size-3.5" aria-hidden="true" />
                        前往 DoOps 机器资产
                      </Button>
                    )}
                  </>
                )}
                {dossier.lens === "systems" && onExportSystemReport && (
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      const name = dossier.item.systemName
                      setDossier(null)
                      onExportSystemReport(name)
                    }}
                  >
                    <FileText className="size-3.5" aria-hidden="true" />
                    导出本系统双轨报告
                  </Button>
                )}
                {dossier.lens === "defenses" && dossier.item.hasWorkbench && dossier.item.pluginId && onOpenPlugin && (
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      const pid = dossier.item.pluginId!
                      setDossier(null)
                      onOpenPlugin(pid)
                    }}
                  >
                    <ExternalLink className="size-3.5" aria-hidden="true" />
                    打开防线工作台
                  </Button>
                )}
              </SheetFooter>
            </>
          )}
        </SheetContent>
      </Sheet>
    </div>
  )
}
