"use client"

import {
  AlertTriangle,
  ArrowLeftRight,
  Check,
  CheckCircle2,
  Copy,
  Database,
  Download,
  FileJson,
  GitCompareArrows,
  Loader2,
  Plus,
  ShieldAlert,
  Trash2,
  Upload,
} from "lucide-react"
import { useEffect, useId, useMemo, useRef, useState } from "react"
import { assetGet } from "@/lib/assets"
import type { Session, Target } from "@/lib/client"
import { listCredentials } from "@/lib/credentials"
import {
  buildSyncFilename,
  changeKindLabel,
  compareDatabases,
  dataDiffKindLabel,
  dataDiffStrategyLabel,
  endpointDisplayName,
  migrationStatusLabel,
  parseUploadedSchemaBundle,
  verdictPresentation,
  type CompareReport,
  type SchemaBundle,
  type SqlCompareEndpointInput,
  type VerdictTone,
} from "@/lib/database-compare"
import {
  Badge,
  Button,
  Card,
  EmptyState,
  Input,
  Label,
  SegmentedControl,
  Select,
  StatusBanner,
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  type BadgeProps,
  type StatusTone,
} from "./ui"

type EndpointMode = "online" | "file"
type ResultTab = "schema" | "migrations" | "data" | "sql"
type SchemaRiskFilter = "all" | "safe" | "destructive"

interface EndpointDraft {
  mode: EndpointMode
  targetKey: string
  database: string
  credential: string
  fileName: string
  fileSummary: string
  fileError: string
  bundle: SchemaBundle | null
}

interface DataTableDraft {
  id: string
  table: string
  keyColumns: string
  ignoreColumns: string
  where: string
}

function makeEndpointDraft(target?: Target): EndpointDraft {
  return {
    mode: "online",
    targetKey: target?.key ?? "",
    database: "",
    credential: "",
    fileName: "",
    fileSummary: "",
    fileError: "",
    bundle: null,
  }
}

function badgeVariantForTone(tone: VerdictTone): BadgeProps["variant"] {
  switch (tone) {
    case "success": return "success"
    case "warning": return "warning"
    case "destructive": return "danger"
    default: return "primary"
  }
}

function bannerToneForVerdict(tone: VerdictTone): StatusTone {
  switch (tone) {
    case "success": return "success"
    case "warning": return "warning"
    case "destructive": return "error"
    default: return "info"
  }
}

function splitCsv(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean)
}

export function DatabaseCompare({
  session,
  targets,
  defaultSourceTarget,
}: {
  session: Session
  targets: Target[]
  defaultSourceTarget?: Target | null
}) {
  const onlineTargets = useMemo(
    () => targets.filter((t) => t.status !== "offline"),
    [targets],
  )
  const [catalogDbs, setCatalogDbs] = useState<Array<{ targetKey: string; database: string }>>([])

  useEffect(() => {
    let active = true
    assetGet<{
      records?: Array<{ cluster?: string; instance?: string; details?: { database?: string }; attributes?: { database?: string } }>
      resources?: Array<{ cluster?: string; instance?: string; details?: { database?: string }; attributes?: { database?: string } }>
    }>(
      "catalog", new URLSearchParams({ kind: "database" }),
    )
      .then((res) => {
        if (!active) return
        const items: Array<{ targetKey: string; database: string }> = []
        const list = res.records ?? res.resources ?? []
        for (const r of list) {
          const db = (r.details?.database ?? r.attributes?.database)?.trim()
          if (!db) continue
          items.push({
            targetKey: r.cluster && r.instance ? `${r.cluster}/${r.instance}` : "",
            database: db,
          })
        }
        setCatalogDbs(items)
      })
      .catch(() => {})
    return () => { active = false }
  }, [session])

  const orderedTargets = useMemo(
    () => [...onlineTargets, ...targets.filter((t) => t.status === "offline")],
    [onlineTargets, targets],
  )

  const initialSource = defaultSourceTarget ?? onlineTargets[0] ?? orderedTargets[0]
  const initialTarget =
    onlineTargets.find((t) => t.key !== initialSource?.key) ??
    orderedTargets.find((t) => t.key !== initialSource?.key) ??
    initialSource

  const [source, setSource] = useState<EndpointDraft>(() => makeEndpointDraft(initialSource))
  const [target, setTarget] = useState<EndpointDraft>(() => makeEndpointDraft(initialTarget))

  const [ignoreComments, setIgnoreComments] = useState(false)
  const [ignoreCollation, setIgnoreCollation] = useState(false)
  const [commentDestructive, setCommentDestructive] = useState(true)
  const [includeDeletes, setIncludeDeletes] = useState(false)
  const [excludeTables, setExcludeTables] = useState("")
  const [dataTables, setDataTables] = useState<DataTableDraft[]>([])

  const [running, setRunning] = useState(false)
  const [error, setError] = useState("")
  const [report, setReport] = useState<CompareReport | null>(null)
  const [resultTab, setResultTab] = useState<ResultTab>("schema")
  const [riskFilter, setRiskFilter] = useState<SchemaRiskFilter>("all")
  const [copiedSql, setCopiedSql] = useState(false)
  const [partialSyncAcknowledged, setPartialSyncAcknowledged] = useState(false)

  const targetByKey = useMemo(() => {
    const map = new Map<string, Target>()
    for (const t of orderedTargets) map.set(t.key, t)
    return map
  }, [orderedTargets])

  function swapSides() {
    setSource(target)
    setTarget(source)
    setReport(null)
    setError("")
  }

  function addDataTableRow() {
    const bytes = new Uint8Array(4)
    globalThis.crypto.getRandomValues(bytes)
    const suffix = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")
    setDataTables((prev) => [
      ...prev,
      {
        id: `dt-${Date.now()}-${suffix}`,
        table: "",
        keyColumns: "id",
        ignoreColumns: "updated_at,created_at",
        where: "",
      },
    ])
  }

  function updateDataTableRow(id: string, patch: Partial<DataTableDraft>) {
    setDataTables((prev) => prev.map((row) => (row.id === id ? { ...row, ...patch } : row)))
  }

  function removeDataTableRow(id: string) {
    setDataTables((prev) => prev.filter((row) => row.id !== id))
  }

  function buildEndpointPayload(draft: EndpointDraft, label: string): { payload?: SqlCompareEndpointInput; error?: string } {
    if (draft.mode === "file") {
      if (!draft.bundle) {
        return { error: `请为${label}上传一份合法的离线快照 JSON 文件` }
      }
      return { payload: { bundle: draft.bundle } }
    }
    const t = targetByKey.get(draft.targetKey)
    if (!t) {
      return { error: `请为${label}选择一个目标节点，或切换为「离线快照文件」模式` }
    }
    return {
      payload: {
        cluster: t.cluster,
        instance: t.instance,
        ...(draft.database.trim() ? { database: draft.database.trim() } : {}),
        ...(draft.credential.trim() ? { credential: draft.credential.trim() } : {}),
      },
    }
  }

  async function runCompare() {
    if (running) return
    setError("")

    const srcBuilt = buildEndpointPayload(source, "基准环境")
    if (srcBuilt.error || !srcBuilt.payload) {
      setError(srcBuilt.error || "请先配置基准环境")
      return
    }
    const dstBuilt = buildEndpointPayload(target, "待核对环境")
    if (dstBuilt.error || !dstBuilt.payload) {
      setError(dstBuilt.error || "请先配置待核对环境")
      return
    }

    const activeDataTables = dataTables
      .map((row) => ({
        table: row.table.trim(),
        key_columns: splitCsv(row.keyColumns),
        ignore_columns: splitCsv(row.ignoreColumns),
        ...(row.where.trim() ? { where: row.where.trim() } : {}),
      }))
      .filter((row) => row.table !== "")

    if (activeDataTables.length > 0 && (source.mode === "file" || target.mode === "file")) {
      setError("行级数据对比需要两端均为在线节点；请移除下方数据对比表，或两端均改为在线节点。")
      return
    }

    setRunning(true)
    try {
      const scopes: Array<"migrations" | "schema" | "data"> = ["migrations", "schema"]
      if (activeDataTables.length > 0) scopes.push("data")
      const res = await compareDatabases(session, {
        source: srcBuilt.payload,
        target: dstBuilt.payload,
        scopes,
        options: {
          exclude_tables: splitCsv(excludeTables),
          ignore_comments: ignoreComments,
          ignore_collation: ignoreCollation,
          comment_destructive: commentDestructive,
          include_sync_sql: true,
          include_deletes: includeDeletes,
          ...(activeDataTables.length > 0 ? { data_tables: activeDataTables } : {}),
        },
      })
      setReport(res)
      setPartialSyncAcknowledged(false)
      if ((res.schema_diff?.changes?.length ?? 0) > 0) {
        setResultTab("schema")
      } else if (res.migration_diff?.available && res.migration_diff.status !== "identical") {
        setResultTab("migrations")
      } else if ((res.data_diffs?.length ?? 0) > 0) {
        setResultTab("data")
      } else {
        setResultTab("schema")
      }
      setRiskFilter("all")
    } catch (err) {
      setError(err instanceof Error ? err.message : "执行数据库对比失败")
    } finally {
      setRunning(false)
    }
  }

  const syncTruncatedTables = useMemo(
    () => (report?.data_diffs ?? []).filter((td) => td.truncated),
    [report],
  )
  const syncOmittedRows = useMemo(() => {
    if (report?.sync_sql_omitted_rows && report.sync_sql_omitted_rows > 0) return report.sync_sql_omitted_rows
    return syncTruncatedTables.reduce(
      (sum, td) => sum + (td.omitted_count ?? Math.max(0, td.diff_count - (td.diffs?.length ?? 0))),
      0,
    )
  }, [report, syncTruncatedTables])
  const isSyncTruncated = Boolean(report?.sync_sql_truncated || syncTruncatedTables.length > 0)

  async function copySyncSql() {
    if (!report?.sync_sql) return
    if (isSyncTruncated && !partialSyncAcknowledged) {
      setError(`当前同步脚本仅包含部分数据差异（省略 ${syncOmittedRows} 行），请先勾选确认不将其当作全量同步后再复制。`)
      return
    }
    try {
      await navigator.clipboard.writeText(report.sync_sql)
      setCopiedSql(true)
      window.setTimeout(() => setCopiedSql(false), 1800)
    } catch {
      setError("复制同步 SQL 失败，请手动选中复制或直接下载 .sql 文件。")
    }
  }

  function downloadSyncSql() {
    if (!report?.sync_sql) return
    if (isSyncTruncated && !partialSyncAcknowledged) {
      setError(`当前同步脚本仅包含部分数据差异（省略 ${syncOmittedRows} 行），请先勾选确认不将其当作全量同步后再下载。`)
      return
    }
    const blob = new Blob([report.sync_sql], { type: "text/sql;charset=utf-8" })
    const url = URL.createObjectURL(blob)
    const link = document.createElement("a")
    link.href = url
    const baseName = buildSyncFilename(report)
    link.download = isSyncTruncated ? baseName.replace(/\.sql$/i, "-partial.sql") : baseName
    link.click()
    URL.revokeObjectURL(url)
  }

  const schemaChanges = report?.schema_diff?.changes ?? []
  const filteredSchemaChanges = useMemo(() => {
    if (riskFilter === "safe") return schemaChanges.filter((c) => !c.destructive)
    if (riskFilter === "destructive") return schemaChanges.filter((c) => c.destructive)
    return schemaChanges
  }, [riskFilter, schemaChanges])

  const totalDataDiffRows = useMemo(
    () => (report?.data_diffs ?? []).reduce((sum, item) => sum + item.diff_count, 0),
    [report],
  )
  const missingMigrationsCount = report?.migration_diff?.missing_in_target?.length ?? 0

  return (
    <section className="min-w-0 space-y-4" aria-label="数据库差异检查">
      <div className="space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <GitCompareArrows className="size-4 text-primary" aria-hidden="true" />
              <h2 className="text-base font-semibold">数据库差异检查</h2>
              <Badge variant="primary">支持网络隔离与离线快照</Badge>
            </div>
            <p className="text-xs leading-relaxed text-muted-foreground">
              两环境数据库无需网络互通，凭据严格留在各自节点执行只读采集。结果用于审阅结构、迁移状态和配置数据差异，并生成仅供审阅的同步 SQL，不会自动写入数据库。
            </p>
          </div>
          <Button type="button" size="sm" variant="outline" disabled={running} onClick={swapSides}>
            <ArrowLeftRight className="size-3.5" aria-hidden="true" />
            互换基准与待核对
          </Button>
        </div>

        <div className="grid gap-4 lg:grid-cols-2">
          <EndpointCard
            title="基准环境（期望标准）"
            subtitle="以该环境为参照标准，例如已发布最新版本的预发或主环境"
            session={session}
            draft={source}
            targets={orderedTargets}
            catalogDbs={catalogDbs}
            disabled={running}
            onChange={(next) => {
              if (next.targetKey !== source.targetKey || next.mode !== source.mode) {
                setReport(null)
                setError("")
              }
              setSource(next)
            }}
          />
          <EndpointCard
            title="待核对环境（待排查 / 待补齐）"
            subtitle="检查该环境是否漏跑迁移、表结构漂移或配置数据落后"
            session={session}
            draft={target}
            targets={orderedTargets}
            catalogDbs={catalogDbs}
            disabled={running}
            onChange={(next) => {
              if (next.targetKey !== target.targetKey || next.mode !== target.mode) {
                setReport(null)
                setError("")
              }
              setTarget(next)
            }}
          />
        </div>

        <Card className="space-y-3 p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-semibold text-foreground">对比选项与安全保护</span>
            <span className="text-xs text-muted-foreground">默认自动忽略 MySQL 5.7/8.0 整型显示宽度与自增计数噪音</span>
          </div>

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <label className="flex cursor-pointer items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2 text-xs">
              <span>忽略表/列注释差异</span>
              <Switch checked={ignoreComments} disabled={running} onCheckedChange={setIgnoreComments} />
            </label>
            <label className="flex cursor-pointer items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2 text-xs">
              <span>忽略字符集/排序规则</span>
              <Switch checked={ignoreCollation} disabled={running} onCheckedChange={setIgnoreCollation} />
            </label>
            <label className="flex cursor-pointer items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2 text-xs">
              <span>高危 DDL 注释保护</span>
              <Switch checked={commentDestructive} disabled={running} onCheckedChange={setCommentDestructive} />
            </label>
            <label className="flex cursor-pointer items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2 text-xs">
              <span>生成多余行 DELETE</span>
              <Switch checked={includeDeletes} disabled={running} onCheckedChange={setIncludeDeletes} />
            </label>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <Label className="text-xs text-muted-foreground">排除表名（逗号分隔，可选）</Label>
              <Input
                scale="sm"
                disabled={running}
                placeholder="例如：flyway_schema_history, temp_import_log"
                value={excludeTables}
                onChange={(e) => setExcludeTables(e.target.value)}
              />
            </div>
            <div className="flex items-end justify-start sm:justify-end">
              <Button type="button" size="sm" variant="outline" disabled={running} onClick={addDataTableRow}>
                <Plus className="size-3.5" aria-hidden="true" />
                添加配置/字典表数据对比
              </Button>
            </div>
          </div>

          {dataTables.length > 0 && (
            <div className="space-y-2 border-t border-border/50 pt-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-xs font-medium text-foreground">
                  配置表行级数据对比（密码与密钥列自动脱敏）
                </span>
                {(source.mode === "file" || target.mode === "file") && (
                  <Badge variant="warning">行级数据对比需要两端均在线</Badge>
                )}
              </div>
              <div className="space-y-2">
                {dataTables.map((row) => (
                  <div key={row.id} className="grid gap-2 rounded-md bg-muted/25 p-2.5 sm:grid-cols-12">
                    <div className="sm:col-span-3">
                      <Input
                        scale="sm"
                        disabled={running}
                        aria-label="数据表名"
                        placeholder="表名，如 sys_menu"
                        value={row.table}
                        onChange={(e) => updateDataTableRow(row.id, { table: e.target.value })}
                      />
                    </div>
                    <div className="sm:col-span-3">
                      <Input
                        scale="sm"
                        disabled={running}
                        aria-label="业务主键列"
                        placeholder="主键/自然键，如 tenant_id,code"
                        value={row.keyColumns}
                        onChange={(e) => updateDataTableRow(row.id, { keyColumns: e.target.value })}
                      />
                    </div>
                    <div className="sm:col-span-3">
                      <Input
                        scale="sm"
                        disabled={running}
                        aria-label="忽略列"
                        placeholder="忽略列，如 updated_at"
                        value={row.ignoreColumns}
                        onChange={(e) => updateDataTableRow(row.id, { ignoreColumns: e.target.value })}
                      />
                    </div>
                    <div className="sm:col-span-2">
                      <Input
                        scale="sm"
                        disabled={running}
                        aria-label="WHERE 过滤"
                        placeholder="WHERE（可选）"
                        value={row.where}
                        onChange={(e) => updateDataTableRow(row.id, { where: e.target.value })}
                      />
                    </div>
                    <div className="flex items-center justify-end sm:col-span-1">
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={running}
                        aria-label="移除该配置表"
                        onClick={() => removeDataTableRow(row.id)}
                      >
                        <Trash2 className="size-3.5 text-muted-foreground" aria-hidden="true" />
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}
        </Card>

        {error && <StatusBanner tone="error">{error}</StatusBanner>}

        <div className="flex flex-wrap items-center justify-between gap-3">
          <p className="text-xs text-muted-foreground">
            离线/隔离环境可先在隔离机运行 <code className="rounded bg-muted px-1 py-0.5 font-mono text-foreground">doops sql --target &lt;节点&gt; --mode inspect --out snapshot.json</code> 导出快照后上传对比。
          </p>
          <Button type="button" variant="primary" disabled={running} onClick={() => void runCompare()}>
            {running ? <Loader2 className="size-4 animate-spin" aria-hidden="true" /> : <GitCompareArrows className="size-4" aria-hidden="true" />}
            {running ? "正在跨环境只读采集并比对…" : "开始对比"}
          </Button>
        </div>
      </div>

      {report && (
        <div className="space-y-4 border-t pt-4">
          {(() => {
            const pres = verdictPresentation(report.verdict)
            return (
              <StatusBanner tone={bannerToneForVerdict(pres.tone)} className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2 font-semibold">
                    {report.verdict === "identical" ? (
                      <CheckCircle2 className="size-4 shrink-0" aria-hidden="true" />
                    ) : (
                      <AlertTriangle className="size-4 shrink-0" aria-hidden="true" />
                    )}
                    <span>结论：{pres.label}</span>
                    <span className="font-normal">— {report.summary}</span>
                  </div>
                  {report.correlation_id && (
                    <span className="font-mono text-xs opacity-80">关联号 {report.correlation_id}</span>
                  )}
                </div>
                <p className="text-xs opacity-90">{pres.hint}</p>
              </StatusBanner>
            )
          })()}

          {(report.warnings?.length ?? 0) > 0 && (
            <div className="space-y-1.5">
              {report.warnings!.map((warn, idx) => (
                <StatusBanner key={idx} tone="warning" compact>
                  {warn}
                </StatusBanner>
              ))}
            </div>
          )}

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="rounded-lg border border-border/60 bg-card p-3">
              <div className="text-xs text-muted-foreground">对比方向</div>
              <div className="mt-1 space-y-0.5 text-xs font-medium">
                <div className="truncate font-mono">基准：{endpointDisplayName(report.source)}</div>
                <div className="truncate font-mono">待核对：{endpointDisplayName(report.target)}</div>
              </div>
            </div>
            <div className="rounded-lg border border-border/60 bg-card p-3">
            <div className="text-xs text-muted-foreground">迁移状态检查</div>
              <div className="mt-1 flex items-baseline gap-2">
                <span className="text-lg font-semibold">
                  {report.migration_diff?.available ? `${missingMigrationsCount} 项落后` : "未核验（无迁移账本）"}
                </span>
                {report.migration_diff?.ledger_kind && report.migration_diff.ledger_kind !== "none" && (
                  <Badge variant="outline">{report.migration_diff.ledger_kind}</Badge>
                )}
              </div>
            </div>
            <div className="rounded-lg border border-border/60 bg-card p-3">
              <div className="text-xs text-muted-foreground">表结构差异</div>
              <div className="mt-1 flex items-baseline gap-2">
                <span className="text-lg font-semibold">{schemaChanges.length} 项</span>
                {(report.schema_diff?.destructive_count ?? 0) > 0 && (
                  <Badge variant="danger">含 {report.schema_diff!.destructive_count} 项高危</Badge>
                )}
              </div>
            </div>
            <div className="rounded-lg border border-border/60 bg-card p-3">
              <div className="text-xs text-muted-foreground">配置表行级差异</div>
              <div className="mt-1 flex items-baseline gap-2">
                <span className="text-lg font-semibold">
                  {(report.data_diffs?.length ?? 0) > 0 ? `${totalDataDiffRows} 行` : "未启用"}
                </span>
                {(report.data_diffs?.length ?? 0) > 0 && (
                  <span className="text-xs text-muted-foreground">覆盖 {report.data_diffs!.length} 张表</span>
                )}
              </div>
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 pb-3">
            <SegmentedControl
              value={resultTab}
              ariaLabel="对比报告分项"
              onChange={setResultTab}
              options={[
                { value: "schema", label: `表结构差异 (${schemaChanges.length})` },
                { value: "migrations", label: `迁移版本 (${missingMigrationsCount})` },
                { value: "data", label: `配置表数据 (${totalDataDiffRows})` },
                { value: "sql", label: "同步 SQL 预览" },
              ]}
            />
            {report.sync_sql && (
              <div className="flex flex-wrap items-center gap-2">
                <Button type="button" size="sm" variant="outline" disabled={isSyncTruncated && !partialSyncAcknowledged} onClick={() => void copySyncSql()}>
                  {copiedSql ? <Check className="size-3.5 text-success" aria-hidden="true" /> : <Copy className="size-3.5" aria-hidden="true" />}
                  {copiedSql ? "已复制 SQL" : isSyncTruncated ? "复制部分同步 SQL" : "复制同步 SQL"}
                </Button>
                <Button type="button" size="sm" variant="outline" disabled={isSyncTruncated && !partialSyncAcknowledged} onClick={downloadSyncSql}>
                  <Download className="size-3.5" aria-hidden="true" />
                  {isSyncTruncated ? `下载部分脚本（省略 ${syncOmittedRows} 行）` : "下载 sync.sql"}
                </Button>
              </div>
            )}
          </div>

          {isSyncTruncated && (
            <StatusBanner tone="warning">
              <div className="space-y-2">
                <p>
                  数据差异已触发上限截断：共省略 <strong className="font-mono">{syncOmittedRows}</strong> 行未写入同步 SQL（涉及表：
                  {syncTruncatedTables.map((td) => `${td.table}（输出 ${td.diffs?.length ?? 0}/${td.diff_count} 行）`).join("、")}
                  ）。该脚本仅为部分结果，禁止当作全量同步执行。
                </p>
                <div className="flex flex-wrap items-center gap-2">
                  <Switch
                    checked={partialSyncAcknowledged}
                    onCheckedChange={setPartialSyncAcknowledged}
                    aria-label="确认仅下载部分同步脚本"
                  />
                  <span className="text-xs font-medium text-foreground">
                    我已知晓该脚本仅覆盖部分差异（缺 {syncOmittedRows} 行），不会将其当作完整全量同步执行
                  </span>
                </div>
              </div>
            </StatusBanner>
          )}

          {resultTab === "schema" && (
            <div className="space-y-3">
              {(report.schema_diff?.possible_renames?.length ?? 0) > 0 && (
                <StatusBanner tone="warning" compact>
                  疑似列重命名提醒（请核实避免误删数据）：{report.schema_diff!.possible_renames!.join("；")}
                </StatusBanner>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <SegmentedControl
                  value={riskFilter}
                  ariaLabel="结构风险筛选"
                  onChange={setRiskFilter}
                  options={[
                    { value: "all", label: `全部 (${schemaChanges.length})` },
                    { value: "safe", label: `安全增量 (${report.schema_diff?.safe_count ?? 0})` },
                    { value: "destructive", label: `高危破坏 (${report.schema_diff?.destructive_count ?? 0})` },
                  ]}
                />
                {report.schema_diff?.engine && (
                  <span className="font-mono text-xs text-muted-foreground">
                    引擎：{report.schema_diff.engine.toUpperCase()}
                    {report.source.server_version ? `（基准 ${report.source.server_version} / 待核对 ${report.target.server_version || "未知"}）` : ""}
                  </span>
                )}
              </div>

              {filteredSchemaChanges.length === 0 ? (
                <EmptyState
                  icon={<Database className="size-6" aria-hidden="true" />}
                  title={schemaChanges.length === 0 ? "两端表结构完全一致" : "当前风险筛选条件下无差异项"}
                />
              ) : (
                <Table wrapperClassName="overflow-auto rounded-lg border border-border/60 bg-card">
                  <TableHeader className="bg-muted/40">
                    <TableRow className="hover:bg-transparent">
                      <TableHead>变更类型</TableHead>
                      <TableHead>表 / 对象</TableHead>
                      <TableHead>风险等级</TableHead>
                      <TableHead>差异详情与建议 DDL</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {filteredSchemaChanges.map((ch, idx) => (
                      <TableRow key={`${ch.kind}-${ch.table}-${ch.object ?? idx}`}>
                        <TableCell className="whitespace-nowrap">
                          <Badge variant={ch.destructive ? "danger" : "primary"}>{changeKindLabel(ch.kind)}</Badge>
                        </TableCell>
                        <TableCell className="font-mono text-xs">
                          <div className="font-semibold text-foreground">{ch.table}</div>
                          {ch.object && ch.object !== ch.table && (
                            <div className="text-muted-foreground">{ch.object}</div>
                          )}
                        </TableCell>
                        <TableCell className="whitespace-nowrap">
                          {ch.destructive ? (
                            <Badge variant="danger">
                              <ShieldAlert className="size-3" aria-hidden="true" />
                              高危破坏
                            </Badge>
                          ) : (
                            <Badge variant="success">安全增量</Badge>
                          )}
                        </TableCell>
                        <TableCell className="space-y-1 font-mono text-xs">
                          {ch.before && <div className="text-destructive">- {ch.before}</div>}
                          {ch.after && <div className="text-success">+ {ch.after}</div>}
                          {ch.ddl && (
                            <pre className="mt-1 overflow-x-auto rounded bg-muted/50 px-2 py-1 text-xs text-foreground">
                              {ch.ddl}
                            </pre>
                          )}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </div>
          )}

          {resultTab === "migrations" && (
            <div className="space-y-3">
              {!report.migration_diff?.available ? (
                <EmptyState
                  icon={<FileJson className="size-6" aria-hidden="true" />}
                  title="未检测到标准数据库迁移账本表"
                  description="当前库未发现 DoSql、Flyway、Liquibase、golang-migrate 或 Alembic 历史表，已自动回退到实时表结构比对。"
                />
              ) : (
                <>
                  <div className="flex flex-wrap items-center gap-2 text-xs">
                    {(() => {
                      const st = migrationStatusLabel(report.migration_diff.status)
                      return <Badge variant={badgeVariantForTone(st.tone)}>{st.label}</Badge>
                    })()}
                    <span className="text-muted-foreground">
                      账本类型：<strong className="text-foreground">{report.migration_diff.ledger_kind}</strong> · 基准已执行{" "}
                      <strong className="text-foreground">{report.migration_diff.source_count ?? 0}</strong> 条 · 待核对已执行{" "}
                      <strong className="text-foreground">{report.migration_diff.target_count ?? 0}</strong> 条
                    </span>
                  </div>

                  {(report.migration_diff.missing_in_target?.length ?? 0) > 0 && (
                    <div className="space-y-1.5">
                      <h3 className="text-xs font-semibold text-warning">待核对环境缺失的迁移版本</h3>
                      <Table wrapperClassName="overflow-auto rounded-lg border border-border/60 bg-card">
                        <TableHeader className="bg-muted/40">
                          <TableRow className="hover:bg-transparent">
                            <TableHead>版本号</TableHead>
                            <TableHead>说明</TableHead>
                            <TableHead>校验和</TableHead>
                            <TableHead>基准执行时间</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {report.migration_diff.missing_in_target!.map((entry) => (
                            <TableRow key={entry.version}>
                              <TableCell className="font-mono text-xs font-semibold">{entry.version}</TableCell>
                              <TableCell className="text-xs">{entry.description || "—"}</TableCell>
                              <TableCell className="font-mono text-xs text-muted-foreground">{entry.checksum || "—"}</TableCell>
                              <TableCell className="font-mono text-xs text-muted-foreground">{entry.installed_on || "—"}</TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </div>
                  )}

                  {(report.migration_diff.extra_in_target?.length ?? 0) > 0 && (
                    <div className="space-y-1.5">
                      <h3 className="text-xs font-semibold text-primary">待核对环境多出的迁移版本</h3>
                      <Table wrapperClassName="overflow-auto rounded-lg border border-border/60 bg-card">
                        <TableHeader className="bg-muted/40">
                          <TableRow className="hover:bg-transparent">
                            <TableHead>版本号</TableHead>
                            <TableHead>说明</TableHead>
                            <TableHead>执行状态</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {report.migration_diff.extra_in_target!.map((entry) => (
                            <TableRow key={entry.version}>
                              <TableCell className="font-mono text-xs font-semibold">{entry.version}</TableCell>
                              <TableCell className="text-xs">{entry.description || "—"}</TableCell>
                              <TableCell>
                                <Badge variant={entry.success ? "success" : "danger"}>{entry.success ? "成功" : "失败"}</Badge>
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </div>
                  )}

                  {(report.migration_diff.checksum_mismatches?.length ?? 0) > 0 && (
                    <StatusBanner tone="error">
                      检测到 {report.migration_diff.checksum_mismatches!.length} 个同版本号但校验和不一致的迁移（版本：
                      {report.migration_diff.checksum_mismatches!.map((m) => m.version).join(", ")}），说明历史脚本曾被原地修改，请人工核对！
                    </StatusBanner>
                  )}

                  {(report.migration_diff.missing_in_target?.length ?? 0) === 0 &&
                    (report.migration_diff.extra_in_target?.length ?? 0) === 0 &&
                    (report.migration_diff.checksum_mismatches?.length ?? 0) === 0 && (
                      <EmptyState icon={<CheckCircle2 className="size-6" aria-hidden="true" />} title="两边迁移版本记录完全一致" />
                    )}
                </>
              )}
            </div>
          )}

          {resultTab === "data" && (
            <div className="space-y-4">
              {(report.data_diffs?.length ?? 0) === 0 ? (
                <EmptyState
                  icon={<Database className="size-6" aria-hidden="true" />}
                  title="本次未配置数据表行级对比"
                  description="如需核对字典表、菜单表或租户配置表，可在上方点击「添加配置/字典表数据对比」后重新执行。"
                />
              ) : (
                report.data_diffs!.map((td) => (
                  <Card key={td.table} className="space-y-2 p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-sm font-semibold">{td.table}</span>
                        <Badge variant={td.identical ? "success" : "warning"}>
                          {td.identical ? "完全一致" : `差异 ${td.diff_count} 行`}
                        </Badge>
                        <Badge variant="outline">{dataDiffStrategyLabel(td.strategy)}</Badge>
                        {(td.redacted_columns?.length ?? 0) > 0 && (
                          <Badge variant="primary">已脱敏敏感列：{td.redacted_columns!.join(", ")}</Badge>
                        )}
                      </div>
                      <span className="font-mono text-xs text-muted-foreground">
                        基准 {td.source_rows} 行 / 待核对 {td.target_rows} 行 · 主键 ({td.key_columns.join(", ")})
                      </span>
                    </div>

                    {td.identical ? (
                      <p className="text-xs text-success">该表所有已对比列的数据与基准环境一致。</p>
                    ) : (
                      <Table>
                        <TableHeader className="bg-muted/40">
                          <TableRow className="hover:bg-transparent">
                            <TableHead>差异类型</TableHead>
                            <TableHead>主键值</TableHead>
                            <TableHead>变更字段 / 详情</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {(td.diffs ?? []).map((row, rIdx) => {
                            const meta = dataDiffKindLabel(row.kind)
                            return (
                              <TableRow key={`${row.key}-${rIdx}`}>
                                <TableCell className="whitespace-nowrap">
                                  <Badge variant={badgeVariantForTone(meta.tone)}>{meta.label}</Badge>
                                </TableCell>
                                <TableCell className="font-mono text-xs">{row.key}</TableCell>
                                <TableCell className="space-y-1 font-mono text-xs">
                                  {(row.changed_columns?.length ?? 0) > 0 && (
                                    <div className="text-muted-foreground">变更列：{row.changed_columns!.join(", ")}</div>
                                  )}
                                  {row.source && (
                                    <div className="break-all text-success">+ 基准：{JSON.stringify(row.source)}</div>
                                  )}
                                  {row.target && (
                                    <div className="break-all text-destructive">- 待核对：{JSON.stringify(row.target)}</div>
                                  )}
                                </TableCell>
                              </TableRow>
                            )
                          })}
                        </TableBody>
                      </Table>
                    )}
                  </Card>
                ))
              )}
            </div>
          )}

          {resultTab === "sql" && (
            <div className="space-y-2">
              {!report.sync_sql ? (
                <EmptyState icon={<CheckCircle2 className="size-6" aria-hidden="true" />} title="无需生成同步 SQL" />
              ) : (
                <>
                  <StatusBanner tone="info" compact>
                    以下 SQL 仅供 DBA 或开发人员审阅与归档到迁移脚本目录（<code className="font-mono">.dosql/migrations/</code>），DoOps 绝不会自动执行。高危语句已默认用 <code className="font-mono">-- [DESTRUCTIVE]</code> 注释保护。
                  </StatusBanner>
                  <pre className="max-h-96 overflow-auto rounded-lg border border-border/60 bg-muted/40 p-3 font-mono text-xs leading-relaxed text-foreground">
                    {report.sync_sql}
                  </pre>
                </>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  )
}

function EndpointCard({
  title,
  subtitle,
  session,
  draft,
  targets,
  catalogDbs,
  disabled,
  onChange,
}: {
  title: string
  subtitle: string
  session: Session
  draft: EndpointDraft
  targets: Target[]
  catalogDbs: Array<{ targetKey: string; database: string }>
  disabled: boolean
  onChange: (next: EndpointDraft) => void
}) {
  const fileInputRef = useRef<HTMLInputElement>(null)
  const dbListId = useId()
  const credListId = useId()
  const [credSuggestions, setCredSuggestions] = useState<string[]>([])

  const selectedTarget = useMemo(
    () => targets.find((t) => t.key === draft.targetKey) ?? null,
    [targets, draft.targetKey],
  )

  const dbSuggestions = useMemo(() => {
    if (!draft.targetKey) return []
    const matched = catalogDbs
      .filter((item) => item.targetKey === draft.targetKey)
      .map((item) => item.database)
    return Array.from(new Set(matched))
  }, [catalogDbs, draft.targetKey])

  useEffect(() => {
    if (draft.mode !== "online" || !selectedTarget) {
      setCredSuggestions([])
      return
    }
    let active = true
    listCredentials(session, selectedTarget, "target")
      .then((rows) => {
        if (!active) return
        const names = rows
          .filter(
            (r) =>
              r.type === "opaque" &&
              r.state === "active" &&
              (r.bindings ?? []).some(
                (b) =>
                  b.state === "active" &&
                  b.scope.use === "database" &&
                  b.scope.cluster === selectedTarget.cluster &&
                  b.scope.instance === selectedTarget.instance,
              ),
          )
          .map((r) => r.name)
          .filter(Boolean)
        setCredSuggestions(Array.from(new Set(names)))
      })
      .catch(() => {
        if (active) setCredSuggestions([])
      })
    return () => { active = false }
  }, [session, draft.mode, selectedTarget])

  async function handleFileSelected(file: File | undefined) {
    if (!file) return
    try {
      const text = await file.text()
      const parsed = parseUploadedSchemaBundle(text)
      if (!parsed.ok) {
        onChange({ ...draft, fileName: file.name, fileSummary: "", fileError: parsed.error, bundle: null })
        return
      }
      onChange({ ...draft, fileName: file.name, fileSummary: parsed.summary, fileError: "", bundle: parsed.bundle })
    } catch {
      onChange({ ...draft, fileName: file.name, fileSummary: "", fileError: "读取快照文件失败，请重试", bundle: null })
    }
  }

  return (
    <Card className="space-y-3 p-3.5">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <h3 className="text-sm font-semibold">{title}</h3>
          <p className="text-xs text-muted-foreground">{subtitle}</p>
        </div>
        <SegmentedControl
          value={draft.mode}
          disabled={disabled}
          ariaLabel={`${title}来源方式`}
          onChange={(mode) => onChange({ ...draft, mode })}
          options={[
            { value: "online", label: "在线节点" },
            { value: "file", label: "离线快照" },
          ]}
        />
      </div>

      {draft.mode === "online" ? (
        <div className="space-y-2.5">
          <div className="space-y-1">
            <Label className="text-xs text-muted-foreground">目标节点</Label>
            <Select
              scale="sm"
              disabled={disabled}
              aria-label={`${title}目标节点`}
              value={draft.targetKey}
              onChange={(e) =>
                onChange({
                  ...draft,
                  targetKey: e.target.value,
                  database: "",
                  credential: "",
                })
              }
            >
              <option value="">请选择目标节点…</option>
              {targets.map((t) => (
                <option key={t.key} value={t.key}>
                  {t.cluster}/{t.instance}{t.status === "offline" ? "（离线）" : ""}
                </option>
              ))}
            </Select>
          </div>
          <div className="grid gap-2.5 sm:grid-cols-2">
            <div className="space-y-1">
              <Label className="text-xs text-muted-foreground">数据库名（可选，多库时必填）</Label>
              <Input
                scale="sm"
                disabled={disabled}
                list={dbSuggestions.length > 0 ? dbListId : undefined}
                placeholder={dbSuggestions.length > 0 ? "选择已登记库名或手动输入" : "例如：orders"}
                value={draft.database}
                onChange={(e) => onChange({ ...draft, database: e.target.value })}
              />
              {dbSuggestions.length > 0 && (
                <datalist id={dbListId}>
                  {dbSuggestions.map((db) => (
                    <option key={db} value={db} />
                  ))}
                </datalist>
              )}
            </div>
            <div className="space-y-1">
              <Label className="text-xs text-muted-foreground">数据库凭据名（可选）</Label>
              <Input
                scale="sm"
                disabled={disabled}
                list={credSuggestions.length > 0 ? credListId : undefined}
                placeholder={credSuggestions.length > 0 ? "选择目标已绑定凭据或留空" : "留空自动匹配已发布凭据"}
                value={draft.credential}
                onChange={(e) => onChange({ ...draft, credential: e.target.value })}
              />
              {credSuggestions.length > 0 && (
                <datalist id={credListId}>
                  {credSuggestions.map((cred) => (
                    <option key={cred} value={cred} />
                  ))}
                </datalist>
              )}
            </div>
          </div>
        </div>
      ) : (
        <div className="space-y-2">
          <input
            ref={fileInputRef}
            type="file"
            accept=".json,application/json"
            className="hidden"
            disabled={disabled}
            onChange={(e) => {
              void handleFileSelected(e.target.files?.[0])
              e.currentTarget.value = ""
            }}
          />
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={disabled}
              onClick={() => fileInputRef.current?.click()}
            >
              <Upload className="size-3.5" aria-hidden="true" />
              {draft.bundle ? "重新选择快照 JSON" : "上传 SchemaBundle JSON"}
            </Button>
            {draft.fileName && <span className="truncate font-mono text-xs text-muted-foreground">{draft.fileName}</span>}
          </div>
          {draft.fileSummary && (
            <StatusBanner tone="success" compact>
              已解析快照：{draft.fileSummary}
            </StatusBanner>
          )}
          {draft.fileError && (
            <StatusBanner tone="error" compact>
              {draft.fileError}
            </StatusBanner>
          )}
        </div>
      )}
    </Card>
  )
}
