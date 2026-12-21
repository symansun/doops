"use client"

import { useMemo, useState } from "react"
import {
  ExternalLink,
  FileText,
  Globe,
  Layers,
  Search,
  Server,
  Shield,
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
import { formatDateTime } from "@/lib/format"
import type { FindingSeverity } from "@/lib/inspection-scoring"
import {
  SEVERITY_LABELS,
  type SecurityDefenseAssetRow,
  type SecurityMachineAssetRow,
  type SecurityMultiDimAssets,
  type SecuritySystemAssetRow,
  type SecurityWebsiteAssetRow,
} from "@/lib/security/security-center"

export type AssetLens = "websites" | "machines" | "systems" | "defenses"

type SelectedDossier =
  | { lens: "websites"; item: SecurityWebsiteAssetRow }
  | { lens: "machines"; item: SecurityMachineAssetRow }
  | { lens: "systems"; item: SecuritySystemAssetRow }
  | { lens: "defenses"; item: SecurityDefenseAssetRow }

const ASSET_STATUS_BADGE: Record<
  "critical" | "warning" | "healthy" | "uncovered",
  { label: string; variant: "danger" | "warning" | "success" | "outline" }
> = {
  critical: { label: "严重/高危", variant: "danger" },
  warning: { label: "存在告警", variant: "warning" },
  healthy: { label: "已覆盖正常", variant: "success" },
  uncovered: { label: "待覆盖", variant: "outline" },
}

const SEVERITY_BADGE: Record<FindingSeverity, "danger" | "warning" | "primary" | "default"> = {
  critical: "danger",
  high: "danger",
  medium: "warning",
  low: "primary",
  info: "default",
}

export function SecurityAssetsView({
  assets,
  initialLens = "websites",
  onOpenPlugin,
  onLaunchAiWithContext,
  onExportSystemReport,
}: {
  assets: SecurityMultiDimAssets
  initialLens?: AssetLens
  onOpenPlugin?: (pluginId: string) => void
  onLaunchAiWithContext?: (kind: "vuln_hunt" | "incident_diagnose" | "emergency_response", assetContext: string) => void
  onExportSystemReport?: (systemName: string) => void
}) {
  const [lens, setLens] = useState<AssetLens>(initialLens)
  const [query, setQuery] = useState("")
  const [statusFilter, setStatusFilter] = useState("all")
  const [exposureFilter, setExposureFilter] = useState("all")
  const [keyOnly, setKeyOnly] = useState("all")
  const [dossier, setDossier] = useState<SelectedDossier | null>(null)

  const filteredWebsites = useMemo(() => {
    const q = query.trim().toLowerCase()
    return assets.websites.filter((w) => {
      if (statusFilter !== "all" && w.status !== statusFilter) return false
      if (exposureFilter !== "all" && w.exposure !== exposureFilter) return false
      if (keyOnly === "key" && !w.isKeyAsset) return false
      if (!q) return true
      return `${w.name} ${w.domain} ${w.systemName} ${w.owner} ${w.tags.join(" ")}`.toLowerCase().includes(q)
    })
  }, [assets.websites, exposureFilter, keyOnly, query, statusFilter])

  const filteredMachines = useMemo(() => {
    const q = query.trim().toLowerCase()
    return assets.machines.filter((m) => {
      if (statusFilter !== "all" && m.status !== statusFilter) return false
      if (keyOnly === "key" && !m.isKeyAsset) return false
      if (!q) return true
      return `${m.name} ${m.ip} ${m.assetId} ${m.owner} ${m.os} ${m.tags.join(" ")}`.toLowerCase().includes(q)
    })
  }, [assets.machines, keyOnly, query, statusFilter])

  const filteredSystems = useMemo(() => {
    const q = query.trim().toLowerCase()
    return assets.systems.filter((s) => {
      if (statusFilter !== "all" && s.status !== statusFilter) return false
      if (keyOnly === "key" && !s.isKeyAsset) return false
      if (!q) return true
      return `${s.name} ${s.owner} ${s.domains.join(" ")}`.toLowerCase().includes(q)
    })
  }, [assets.systems, keyOnly, query, statusFilter])

  const filteredDefenses = useMemo(() => {
    const q = query.trim().toLowerCase()
    return assets.defenses.filter((d) => {
      if (statusFilter !== "all" && d.status !== statusFilter) return false
      if (!q) return true
      return `${d.name} ${d.description} ${d.targetKey}`.toLowerCase().includes(q)
    })
  }, [assets.defenses, query, statusFilter])

  const websiteColumns = useMemo<ColumnDef<SecurityWebsiteAssetRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "网站 / 域名",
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
        header: "暴露面与漏洞",
        cell: ({ row }) => (
          <div className="space-y-0.5 font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              共 {row.original.findingCount} 项（高危+ {row.original.criticalHighCount}）
            </span>
            <div className="text-muted-foreground">
              Java/Actuator {row.original.actuatorCount} · 敏感/规则 {row.original.exposedPathCount} · TLS {row.original.tlsIssueCount}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "status",
        header: "安全态",
        cell: ({ row }) => {
          const st = ASSET_STATUS_BADGE[row.original.status]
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
                label: "安全档案",
                onClick: () => setDossier({ lens: "websites", item: row.original }),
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

  const machineColumns = useMemo<ColumnDef<SecurityMachineAssetRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "主机 / 管理 IP",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.name}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
            </div>
            <div className="font-mono text-xs text-muted-foreground">
              {row.original.ip} · {row.original.os}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "hasSshCredential",
        header: "采集通道",
        cell: ({ row }) => (
          <Badge variant={row.original.hasSshCredential ? "success" : "outline"}>
            {row.original.hasSshCredential ? "已绑受管 SSH" : "未绑 SSH 凭据"}
          </Badge>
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
              主机 {row.original.runtimeFindingCount} · 端口 {row.original.portExposureCount} · 防线 {row.original.defenseAlertCount}
            </div>
          </div>
        ),
      },
      {
        accessorKey: "owner",
        header: "归属 / 业务标签",
        cell: ({ row }) => (
          <div className="space-y-0.5 text-xs">
            <div className="text-foreground">{row.original.owner}</div>
            <div className="font-mono text-muted-foreground">{row.original.sysTag || "—"}</div>
          </div>
        ),
      },
      {
        accessorKey: "status",
        header: "安全态",
        cell: ({ row }) => {
          const st = ASSET_STATUS_BADGE[row.original.status]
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
                label: "安全档案",
                onClick: () => setDossier({ lens: "machines", item: row.original }),
              },
            ]}
            items={
              onLaunchAiWithContext
                ? [
                    {
                      label: "AI 入侵溯源",
                      onClick: () =>
                        onLaunchAiWithContext(
                          "incident_diagnose",
                          `主机 ${row.original.name} (${row.original.ip}, ${row.original.assetId})`,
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

  const systemColumns = useMemo<ColumnDef<SecuritySystemAssetRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "业务系统 / 归属",
        cell: ({ row }) => (
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <DataTableEllipsis maxWidth="md" className="font-medium text-foreground">
                {row.original.name}
              </DataTableEllipsis>
              {row.original.isKeyAsset && <Badge variant="danger">重点系统</Badge>}
            </div>
            <div className="text-xs text-muted-foreground">{row.original.owner}</div>
          </div>
        ),
      },
      {
        accessorKey: "websiteCount",
        header: "关联资产拓扑",
        cell: ({ row }) => (
          <div className="font-mono text-xs text-muted-foreground">
            站点 {row.original.websiteCount}（外网 {row.original.externalWebsiteCount}） · 主机 {row.original.machineCount} · 仓库 {row.original.repositoryCount}
          </div>
        ),
      },
      {
        accessorKey: "codeBlockingCount",
        header: "代码安全",
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            {row.original.codeOpenCount > 0 ? (
              <span className={row.original.codeBlockingCount > 0 || row.original.codeSecretCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
                阻断 {row.original.codeBlockingCount} · 凭据 {row.original.codeSecretCount} · 待修 {row.original.codeOpenCount}
              </span>
            ) : (
              <span className="text-muted-foreground">暂无代码阻断项</span>
            )}
          </div>
        ),
      },
      {
        accessorKey: "totalFindingCount",
        header: "全栈风险汇总",
        cell: ({ row }) => (
          <div className="font-mono text-xs">
            <span className={row.original.criticalHighCount > 0 ? "font-semibold text-destructive" : "text-foreground"}>
              合计 {row.original.totalFindingCount}（高危+ {row.original.criticalHighCount}）
            </span>
          </div>
        ),
      },
      {
        accessorKey: "status",
        header: "综合态",
        cell: ({ row }) => {
          const st = ASSET_STATUS_BADGE[row.original.status]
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
                label: "全栈档案",
                onClick: () => setDossier({ lens: "systems", item: row.original }),
              },
            ]}
            items={
              onExportSystemReport
                ? [
                    {
                      label: "生成整改通报",
                      onClick: () => onExportSystemReport(row.original.name),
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

  const defenseColumns = useMemo<ColumnDef<SecurityDefenseAssetRow>[]>(
    () => [
      {
        accessorKey: "name",
        header: "安全防线 / 联动组件",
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
        header: "核心态势指标",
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
          const st = ASSET_STATUS_BADGE[row.original.status]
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
        <SegmentedControl<AssetLens>
          ariaLabel="选择多维资产视角"
          value={lens}
          onChange={(next) => {
            setLens(next)
            setQuery("")
            setStatusFilter("all")
            setExposureFilter("all")
            setKeyOnly("all")
          }}
          options={[
            { value: "websites", label: `网站与暴露面 (${assets.websites.length})`, icon: <Globe className="size-3.5" aria-hidden="true" /> },
            { value: "machines", label: `服务器与主机 (${assets.machines.length})`, icon: <Server className="size-3.5" aria-hidden="true" /> },
            { value: "systems", label: `业务系统与代码 (${assets.systems.length})`, icon: <Layers className="size-3.5" aria-hidden="true" /> },
            { value: "defenses", label: `安全防线与数据 (${assets.defenses.length})`, icon: <Shield className="size-3.5" aria-hidden="true" /> },
          ]}
        />
        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          <span>主机覆盖 {assets.coverage.coveredMachines}/{assets.coverage.totalMachines}</span>
          <span>·</span>
          <span>网站外网可见 {assets.coverage.externalWebsites}/{assets.coverage.totalWebsites}</span>
          <span>·</span>
          <span>防线接入 {assets.coverage.activeDefenses}/{assets.coverage.totalDefenses}</span>
        </div>
      </div>

      <FilterBar>
        <div className="relative min-w-56 flex-1">
          <Search className="pointer-events-none absolute left-2.5 top-2.5 size-3.5 text-muted-foreground" aria-hidden="true" />
          <Input
            scale="sm"
            className="pl-8"
            placeholder={
              lens === "websites"
                ? "搜索站点名、域名、系统或部门…"
                : lens === "machines"
                  ? "搜索主机名、IP、标签或系统…"
                  : lens === "systems"
                    ? "搜索业务系统、负责人或关联域名…"
                    : "搜索防线名称或设备描述…"
            }
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        <Select scale="sm" aria-label="按安全态筛选" value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
          <option value="all">全部安全态</option>
          <option value="critical">严重/高危</option>
          <option value="warning">存在告警</option>
          <option value="healthy">已覆盖正常</option>
          <option value="uncovered">待覆盖盲区</option>
        </Select>
        {lens === "websites" && (
          <Select scale="sm" aria-label="按暴露面筛选" value={exposureFilter} onChange={(e) => setExposureFilter(e.target.value)}>
            <option value="all">全部暴露面</option>
            <option value="external">仅外网可见</option>
            <option value="internal">仅内网可见</option>
            <option value="unknown">暴露面待确认</option>
          </Select>
        )}
        {lens !== "defenses" && (
          <Select scale="sm" aria-label="按资产重要性筛选" value={keyOnly} onChange={(e) => setKeyOnly(e.target.value)}>
            <option value="all">全部等级资产</option>
            <option value="key">仅重点资产</option>
          </Select>
        )}
      </FilterBar>

      {lens === "websites" && (
        <PageSection title="网站与暴露面安全视图" description="融合业务系统台账、反向代理外网策略与实时 PV、关注漏洞与暴露面扫描结果，按重点资产 × 外网暴露 × 风险级别优先排序。">
          {filteredWebsites.length === 0 ? (
            <EmptyState
              icon={<Globe className="size-8 text-muted-foreground" aria-hidden="true" />}
              title="暂无匹配的网站安全档案"
              description="请先在「业务系统」登记网站或安装反向代理插件后运行暴露面扫描。"
            />
          ) : (
            <DataTable columns={websiteColumns} data={filteredWebsites} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "machines" && (
        <PageSection title="服务器与主机安全视图" description="聚合机器台账、受管 SSH 主机安全扫描、高危端口监听及安全防线按 IP 交叉命中的风险，未覆盖机器诚实标注待覆盖。">
          {filteredMachines.length === 0 ? (
            <EmptyState
              icon={<Server className="size-8 text-muted-foreground" aria-hidden="true" />}
              title="暂无匹配的服务器安全档案"
              description="当前筛选条件下无匹配机器，或当前账号无权查看全量机器台账。"
            />
          ) : (
            <DataTable columns={machineColumns} data={filteredMachines} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "systems" && (
        <PageSection title="业务系统、应用与代码全栈视图" description="按业务系统汇总关联网站暴露面、承载主机安全、K8s 命名空间与代码安全报告（阻断/凭据/待修），便于按系统或部门推进整改。">
          {filteredSystems.length === 0 ? (
            <EmptyState
              icon={<Layers className="size-8 text-muted-foreground" aria-hidden="true" />}
              title="暂无匹配的业务系统安全档案"
              description="请先在「业务系统」登记系统或接入代码安全报告插件。"
            />
          ) : (
            <DataTable columns={systemColumns} data={filteredSystems} paginate initialPageSize={20} getRowId={(r) => r.uid} />
          )}
        </PageSection>
      )}

      {lens === "defenses" && (
        <PageSection title="安全防线与数据安全联动视图" description="集中汇总出口防火墙、上网行为审计、应用交付反向代理、数据安全平台与 WAF 的实时健康态、威胁指标与策略缺口。">
          {filteredDefenses.length === 0 ? (
            <EmptyState
              icon={<Shield className="size-8 text-muted-foreground" aria-hidden="true" />}
              title="尚未接入安全防线或数据安全插件"
              description="安装并启用防火墙、行为审计、反向代理或数据安全平台等外部 L2 安全插件（category: security）后将自动聚合至此。"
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
                <SheetTitle>{dossier.item.name}</SheetTitle>
                <SheetDescription>
                  {dossier.lens === "websites"
                    ? `${dossier.item.domain} · ${dossier.item.owner}`
                    : dossier.lens === "machines"
                      ? `${dossier.item.ip} · ${dossier.item.os} · ${dossier.item.owner}`
                      : dossier.lens === "systems"
                        ? `业务系统安全全栈画像 · 负责人 ${dossier.item.owner}`
                        : `安全防线实时遥测 · 目标 ${dossier.item.targetKey}`}
                </SheetDescription>
              </SheetHeader>
              <SheetBody className="space-y-4 overflow-y-auto px-4 py-4 text-xs">
                {dossier.lens === "websites" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={ASSET_STATUS_BADGE[dossier.item.status].variant}>
                        {ASSET_STATUS_BADGE[dossier.item.status].label}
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
                      <div className="font-medium text-foreground">关联风险发现（{dossier.item.findings.length} 项）</div>
                      {dossier.item.findings.length === 0 ? (
                        <StatusBanner tone="success">当前已覆盖扫描未检出该站点安全风险。</StatusBanner>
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

                {dossier.lens === "machines" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={ASSET_STATUS_BADGE[dossier.item.status].variant}>
                        {ASSET_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      <Badge variant={dossier.item.hasSshCredential ? "success" : "outline"}>
                        {dossier.item.hasSshCredential ? "已绑受管 SSH" : "未绑 SSH 凭据"}
                      </Badge>
                      {dossier.item.isKeyAsset && <Badge variant="danger">重点资产</Badge>}
                      {dossier.item.sysTag && <Badge variant="outline">sys:{dossier.item.sysTag}</Badge>}
                    </div>
                    {!dossier.item.hasSshCredential && (
                      <StatusBanner tone="warning">
                        该主机尚未绑定受管 SSH 凭据，可能存在主机内异常进程与后门检测盲区；请在「机器资产」绑定凭据后纳入巡检。
                      </StatusBanner>
                    )}
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">跨源关联风险（{dossier.item.findings.length} 项）</div>
                      {dossier.item.findings.length === 0 ? (
                        <StatusBanner tone={dossier.item.status === "uncovered" ? "info" : "success"}>
                          {dossier.item.status === "uncovered"
                            ? "尚无该主机的安全扫描记录，请触发主机安全巡检。"
                            : "当前扫描周期未检出该主机高危风险。"}
                        </StatusBanner>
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

                {dossier.lens === "systems" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={ASSET_STATUS_BADGE[dossier.item.status].variant}>
                        {ASSET_STATUS_BADGE[dossier.item.status].label}
                      </Badge>
                      <Badge variant="outline">站点 {dossier.item.websiteCount}（外网 {dossier.item.externalWebsiteCount}）</Badge>
                      <Badge variant="outline">主机 {dossier.item.machineCount}</Badge>
                      <Badge variant="outline">仓库 {dossier.item.repositoryCount}</Badge>
                      {dossier.item.codeBlockingCount > 0 && (
                        <Badge variant="danger">代码阻断 {dossier.item.codeBlockingCount}</Badge>
                      )}
                    </div>
                    <div className="space-y-2">
                      <div className="font-medium text-foreground">全栈关联风险（{dossier.item.findings.length} 项）</div>
                      {dossier.item.findings.length === 0 ? (
                        <StatusBanner tone="success">当前该业务系统关联资产未检出风险发现。</StatusBanner>
                      ) : (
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
                      )}
                    </div>
                  </>
                )}

                {dossier.lens === "defenses" && (
                  <>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge variant={ASSET_STATUS_BADGE[dossier.item.status].variant}>
                        {ASSET_STATUS_BADGE[dossier.item.status].label}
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
                {dossier.lens === "websites" && onLaunchAiWithContext && (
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
                {dossier.lens === "machines" && onLaunchAiWithContext && (
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      const ctx = `主机 ${dossier.item.name} (${dossier.item.ip}, ${dossier.item.assetId})`
                      setDossier(null)
                      onLaunchAiWithContext("incident_diagnose", ctx)
                    }}
                  >
                    <Sparkles className="size-3.5" aria-hidden="true" />
                    AI 深度入侵溯源
                  </Button>
                )}
                {dossier.lens === "systems" && onExportSystemReport && (
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      const name = dossier.item.name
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
