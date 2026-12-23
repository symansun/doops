import type { Session } from "./client"
import { consoleFetch } from "./network-error.ts"

export interface BundleSource {
  cluster?: string
  instance?: string
  engine: string
  server_version?: string
  database: string
  credential?: string
}

export interface BundleCapabilities {
  tables: boolean
  views: boolean
  triggers: boolean
  migrations: boolean
}

export interface MigrationEntryIR {
  version: string
  description?: string
  checksum?: string
  success: boolean
  installed_on?: string
}

export interface MigrationLedgerIR {
  ledger_kind: string
  table?: string
  applied?: MigrationEntryIR[]
}

export interface SchemaBundle {
  bundle_version: string
  captured_at?: string
  source: BundleSource
  capabilities: BundleCapabilities
  migrations?: MigrationLedgerIR | null
  schema: {
    engine: string
    database: string
    server_version?: string
    schema_hash?: string
    structural_hash?: string
    table_count?: number
    tables?: unknown[]
    views?: unknown[]
    triggers?: unknown[]
  }
}

export interface MigrationChecksumMismatch {
  version: string
  source_checksum: string
  target_checksum: string
  description?: string
}

export interface MigrationDiff {
  available: boolean
  ledger_kind?: string
  status: "identical" | "behind" | "ahead" | "diverged" | "unavailable" | string
  source_count?: number
  target_count?: number
  missing_in_target?: MigrationEntryIR[]
  extra_in_target?: MigrationEntryIR[]
  checksum_mismatches?: MigrationChecksumMismatch[]
  failed_in_target?: MigrationEntryIR[]
}

export interface SchemaChange {
  kind: string
  table: string
  object?: string
  before?: string
  after?: string
  destructive?: boolean
  ddl?: string
}

export interface SchemaDiff {
  engine: string
  from_database: string
  to_database: string
  from_hash?: string
  to_hash?: string
  from_structural_hash?: string
  to_structural_hash?: string
  identical: boolean
  safe_count?: number
  destructive_count?: number
  possible_renames?: string[]
  changes?: SchemaChange[] | null
  suggested_ddl?: string[]
}

export interface RowDiff {
  kind: "missing_in_target" | "extra_in_target" | "value_mismatch" | string
  key: string
  key_values?: Record<string, string>
  source?: Record<string, string>
  target?: Record<string, string>
  changed_columns?: string[]
  destructive?: boolean
  fix_sql?: string
}

export interface TableDataDiff {
  engine: string
  table: string
  key_columns: string[]
  compare_columns: string[]
  ignored_columns?: string[]
  redacted_columns?: string[]
  strategy: string
  source_rows: number
  target_rows: number
  chunks_checked: number
  chunks_matched: number
  chunks_diffed: number
  identical: boolean
  missing_count: number
  extra_count: number
  mismatch_count: number
  diff_count: number
  emitted_count?: number
  omitted_count?: number
  delete_count?: number
  omitted_delete_count?: number
  truncated?: boolean
  diffs?: RowDiff[]
}

export interface CompareReport {
  verdict: "identical" | "behind" | "ahead" | "drifted" | "diverged" | string
  summary: string
  migrations_verified?: boolean
  correlation_id?: string
  source: BundleSource
  target: BundleSource
  capabilities: {
    source: BundleCapabilities
    target: BundleCapabilities
  }
  warnings?: string[]
  migration_diff?: MigrationDiff | null
  schema_diff?: SchemaDiff | null
  data_diffs?: TableDataDiff[]
  sync_sql?: string
  sync_sql_truncated?: boolean
  sync_sql_omitted_rows?: number
}

export interface SqlCompareEndpointInput {
  cluster?: string
  instance?: string
  database?: string
  credential?: string
  bundle?: SchemaBundle
}

export interface SqlCompareDataTableInput {
  table: string
  key_columns?: string[]
  columns?: string[]
  ignore_columns?: string[]
  where?: string
}

export interface SqlCompareRequest {
  source: SqlCompareEndpointInput
  target: SqlCompareEndpointInput
  scopes?: Array<"migrations" | "schema" | "data">
  options?: {
    tables?: string[]
    exclude_tables?: string[]
    ignore_comments?: boolean
    ignore_collation?: boolean
    comment_destructive?: boolean
    include_sync_sql?: boolean
    include_deletes?: boolean
    data_tables?: SqlCompareDataTableInput[]
  }
}

export type VerdictTone = "success" | "warning" | "destructive" | "info"

export function verdictPresentation(verdict: string): {
  label: string
  tone: VerdictTone
  hint: string
} {
  switch (verdict) {
    case "identical":
      return {
        label: "完全一致",
        tone: "success",
        hint: "基准环境与待核对环境的数据库结构和已检项目保持一致，无需同步。",
      }
    case "behind":
      return {
        label: "目标库滞后",
        tone: "warning",
        hint: "待核对环境缺少基准环境已上线的增量更新，建议审阅同步 SQL 后按变更流程补齐。",
      }
    case "ahead":
      return {
        label: "目标库超前",
        tone: "info",
        hint: "待核对环境包含基准环境尚未合入的变更或版本，请确认基准方向是否选择正确。",
      }
    case "diverged":
      return {
        label: "版本分叉",
        tone: "destructive",
        hint: "两端存在迁移校验和不一致、执行失败或双向分叉差异，请勿盲目覆盖，先人工核对。",
      }
    default:
      return {
        label: "存在漂移",
        tone: "destructive",
        hint: "待核对环境与基准环境存在差异（含高危结构或数据变更），请逐项审阅后再处理。",
      }
  }
}

export function changeKindLabel(kind: string): string {
  switch (kind) {
    case "create_table": return "新建表"
    case "drop_table": return "删除表"
    case "add_column": return "新增列"
    case "modify_column": return "修改列"
    case "drop_column": return "删除列"
    case "modify_primary_key": return "修改主键"
    case "add_index": return "新增索引"
    case "drop_index": return "删除索引"
    case "add_fk": return "新增外键"
    case "drop_fk": return "删除外键"
    case "create_view": return "新建视图"
    case "modify_view": return "修改视图"
    case "drop_view": return "删除视图"
    case "create_trigger": return "新建触发器"
    case "modify_trigger": return "修改触发器"
    case "drop_trigger": return "删除触发器"
    case "modify_table_options": return "修改表选项"
    default: return kind || "结构变更"
  }
}

export function dataDiffKindLabel(kind: string): { label: string; tone: VerdictTone } {
  switch (kind) {
    case "missing_in_target":
      return { label: "目标缺失", tone: "warning" }
    case "value_mismatch":
      return { label: "值不一致", tone: "info" }
    case "extra_in_target":
      return { label: "目标多余", tone: "destructive" }
    default:
      return { label: kind || "差异", tone: "info" }
  }
}

export function dataDiffStrategyLabel(strategy: string): string {
  switch (strategy) {
    case "key_digest": return "全表主键摘要（2-RTT）"
    case "merkle_int": return "整数主键 Merkle 分片二分"
    case "merkle_prefix": return "哈希前缀 Merkle 分片二分"
    default: return strategy || "分布式分片比对"
  }
}

export function migrationStatusLabel(status: string): { label: string; tone: VerdictTone } {
  switch (status) {
    case "identical": return { label: "版本一致", tone: "success" }
    case "behind": return { label: "目标滞后", tone: "warning" }
    case "ahead": return { label: "目标超前", tone: "info" }
    case "diverged": return { label: "版本分叉", tone: "destructive" }
    default: return { label: "未检测到迁移表", tone: "info" }
  }
}

export function endpointDisplayName(source: BundleSource): string {
  const host = source.cluster && source.instance ? `${source.cluster}/${source.instance}` : "离线快照"
  return source.database ? `${host} · ${source.database}` : host
}

export function buildSyncFilename(report: CompareReport): string {
  const clean = (s?: string) => (s || "env").replace(/[^A-Za-z0-9_-]+/g, "_").slice(0, 32)
  const src = clean(report.source.instance || report.source.database || "source")
  const dst = clean(report.target.instance || report.target.database || "target")
  return `sync-${src}-to-${dst}.sql`
}

export interface ParsedBundleResult {
  ok: true
  bundle: SchemaBundle
  summary: string
}

export interface ParsedBundleError {
  ok: false
  error: string
}

export function parseUploadedSchemaBundle(rawText: string): ParsedBundleResult | ParsedBundleError {
  const trimmed = rawText.trim()
  if (!trimmed) {
    return { ok: false, error: "所选文件内容为空，请上传由 doops sql --mode inspect --out 导出的 JSON 快照文件。" }
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(trimmed)
  } catch {
    return { ok: false, error: "所选文件不是合法的 JSON 格式，请确认未损坏。" }
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { ok: false, error: "快照文件顶层必须是 JSON 对象。" }
  }
  const obj = parsed as Record<string, unknown>

  // 1. Standard SchemaBundle v1 or inspect envelope containing `schema`
  if (obj.schema && typeof obj.schema === "object" && !Array.isArray(obj.schema)) {
    const schema = obj.schema as SchemaBundle["schema"]
    if (!schema.engine || !Array.isArray(schema.tables)) {
      return { ok: false, error: "快照中的 schema 字段缺少 engine 或 tables 信息。" }
    }
    const rawSource = (obj.source && typeof obj.source === "object" ? obj.source : {}) as Partial<BundleSource>
    const rawCaps = (obj.capabilities && typeof obj.capabilities === "object" ? obj.capabilities : null) as Partial<BundleCapabilities> | null
    const bundle: SchemaBundle = {
      bundle_version: typeof obj.bundle_version === "string" && obj.bundle_version ? obj.bundle_version : "dosql.bundle/v1",
      captured_at: typeof obj.captured_at === "string" ? obj.captured_at : undefined,
      source: {
        cluster: typeof rawSource.cluster === "string" ? rawSource.cluster : undefined,
        instance: typeof rawSource.instance === "string" ? rawSource.instance : undefined,
        engine: rawSource.engine || schema.engine,
        server_version: rawSource.server_version || schema.server_version,
        database: rawSource.database || schema.database || "",
        credential: typeof rawSource.credential === "string" ? rawSource.credential : undefined,
      },
      capabilities: rawCaps
        ? {
            tables: rawCaps.tables !== false,
            views: Boolean(rawCaps.views),
            triggers: Boolean(rawCaps.triggers),
            migrations: Boolean(rawCaps.migrations),
          }
        : {
            tables: true,
            views: Array.isArray(schema.views),
            triggers: Array.isArray(schema.triggers),
            migrations: Boolean(obj.migrations),
          },
      migrations: (obj.migrations as MigrationLedgerIR | undefined) ?? undefined,
      schema,
    }
    const tableCount = schema.table_count ?? schema.tables.length
    const dbName = bundle.source.database || "未命名库"
    return {
      ok: true,
      bundle,
      summary: `${bundle.source.engine.toUpperCase()} · ${dbName}（${tableCount} 张表）`,
    }
  }

  // 2. Bare SchemaIR fallback
  if (typeof obj.engine === "string" && Array.isArray(obj.tables)) {
    const schema = obj as unknown as SchemaBundle["schema"]
    const bundle: SchemaBundle = {
      bundle_version: "dosql.bundle/v1",
      source: {
        engine: schema.engine,
        server_version: schema.server_version,
        database: schema.database || "",
      },
      capabilities: { tables: true, views: Array.isArray(schema.views), triggers: Array.isArray(schema.triggers), migrations: false },
      schema,
    }
    return {
      ok: true,
      bundle,
      summary: `${bundle.source.engine.toUpperCase()} · ${bundle.source.database || "未命名库"}（${schema.tables?.length ?? 0} 张表）`,
    }
  }

  return { ok: false, error: "未能识别该 JSON 为数据库结构快照，请使用 doops sql --mode inspect --out 导出。" }
}

export function buildDemoCompareReport(req: SqlCompareRequest): CompareReport {
  const srcCluster = req.source.bundle?.source.cluster || req.source.cluster || "prod-a"
  const srcInstance = req.source.bundle?.source.instance || req.source.instance || "node-a"
  const srcDb = req.source.bundle?.source.database || req.source.database || "app_prod"
  const dstCluster = req.target.bundle?.source.cluster || req.target.cluster || "staging-b"
  const dstInstance = req.target.bundle?.source.instance || req.target.instance || "node-b"
  const dstDb = req.target.bundle?.source.database || req.target.database || "app_staging"

  const dataDiffs: TableDataDiff[] = (req.options?.data_tables || []).map((dt) => ({
    engine: "mysql",
    table: dt.table,
    key_columns: dt.key_columns?.length ? dt.key_columns : ["id"],
    compare_columns: ["title", "enabled"],
    ignored_columns: dt.ignore_columns,
    redacted_columns: ["api_secret"],
    strategy: "key_digest",
    source_rows: 48,
    target_rows: 47,
    chunks_checked: 1,
    chunks_matched: 0,
    chunks_diffed: 1,
    identical: false,
    missing_count: 1,
    extra_count: 0,
    mismatch_count: 1,
    diff_count: 2,
    diffs: [
      {
        kind: "missing_in_target",
        key: "t1|ai_lab",
        key_values: { tenant_id: "t1", menu_code: "ai_lab" },
        source: { tenant_id: "t1", menu_code: "ai_lab", title: "AI 实验台", enabled: "1" },
        fix_sql: `INSERT INTO \`${dt.table}\` (\`tenant_id\`, \`menu_code\`, \`title\`, \`enabled\`) VALUES ('t1', 'ai_lab', 'AI 实验台', '1') ON DUPLICATE KEY UPDATE \`title\`=VALUES(\`title\`), \`enabled\`=VALUES(\`enabled\`);`,
      },
      {
        kind: "value_mismatch",
        key: "t1|exam",
        key_values: { tenant_id: "t1", menu_code: "exam" },
        source: { tenant_id: "t1", menu_code: "exam", title: "在线考试 v2", enabled: "1" },
        target: { tenant_id: "t1", menu_code: "exam", title: "在线考试 v1", enabled: "1" },
        changed_columns: ["title"],
        fix_sql: `INSERT INTO \`${dt.table}\` (\`tenant_id\`, \`menu_code\`, \`title\`, \`enabled\`) VALUES ('t1', 'exam', '在线考试 v2', '1') ON DUPLICATE KEY UPDATE \`title\`=VALUES(\`title\`), \`enabled\`=VALUES(\`enabled\`);`,
      },
    ],
  }))

  return {
    verdict: "behind",
    summary: dataDiffs.length > 0
      ? "目标库落后 1 个迁移版本；表结构存在 2 项待补齐增量变更；1 张配置表存在 2 行数据差异（演示数据）"
      : "目标库落后 1 个迁移版本；表结构存在 2 项待补齐增量变更（演示数据）",
    correlation_id: "cmp_demo_preview",
    source: { cluster: srcCluster, instance: srcInstance, engine: "mysql", server_version: "8.0.36", database: srcDb },
    target: { cluster: dstCluster, instance: dstInstance, engine: "mysql", server_version: "8.0.36", database: dstDb },
    capabilities: {
      source: { tables: true, views: true, triggers: true, migrations: true },
      target: { tables: true, views: true, triggers: true, migrations: true },
    },
    migration_diff: {
      available: true,
      ledger_kind: "flyway",
      status: "behind",
      source_count: 14,
      target_count: 13,
      missing_in_target: [
        { version: "20261128.01", description: "add_course_ai_lab_columns", checksum: "884129104", success: true, installed_on: "2026-11-28 19:20:00" },
      ],
    },
    schema_diff: {
      engine: "mysql",
      from_database: dstDb,
      to_database: srcDb,
      identical: false,
      safe_count: 2,
      destructive_count: 0,
      changes: [
        {
          kind: "add_column",
          table: "courses",
          object: "ai_lab_enabled",
          after: "`ai_lab_enabled` tinyint(1) NOT NULL DEFAULT 0",
          destructive: false,
          ddl: "ALTER TABLE `courses` ADD COLUMN `ai_lab_enabled` tinyint(1) NOT NULL DEFAULT 0;",
        },
        {
          kind: "add_index",
          table: "courses",
          object: "idx_courses_tenant_lab",
          after: "INDEX idx_courses_tenant_lab (tenant_id, ai_lab_enabled)",
          destructive: false,
          ddl: "CREATE INDEX `idx_courses_tenant_lab` ON `courses` (`tenant_id`, `ai_lab_enabled`);",
        },
      ],
      suggested_ddl: [
        "ALTER TABLE `courses` ADD COLUMN `ai_lab_enabled` tinyint(1) NOT NULL DEFAULT 0;",
        "CREATE INDEX `idx_courses_tenant_lab` ON `courses` (`tenant_id`, `ai_lab_enabled`);",
      ],
    },
    data_diffs: dataDiffs,
    sync_sql: [
      "-- DoSql Cross-Environment Sync Plan (Demo Preview)",
      "ALTER TABLE `courses` ADD COLUMN `ai_lab_enabled` tinyint(1) NOT NULL DEFAULT 0;",
      "CREATE INDEX `idx_courses_tenant_lab` ON `courses` (`tenant_id`, `ai_lab_enabled`);",
      ...dataDiffs.flatMap((d) => (d.diffs || []).map((r) => r.fix_sql).filter(Boolean)),
    ].join("\n"),
  }
}

export async function compareDatabases(session: Session, req: SqlCompareRequest): Promise<CompareReport> {
  if (session.demo) {
    return buildDemoCompareReport(req)
  }
  const response = await consoleFetch("/api/sql/compare", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(req),
  })
  const text = await response.text().catch(() => "")
  let parsed: Record<string, unknown> | null = null
  try {
    parsed = text ? (JSON.parse(text) as Record<string, unknown>) : null
  } catch {
    parsed = null
  }
  if (!response.ok) {
    const msg =
      (parsed && typeof parsed.message === "string" && parsed.message) ||
      (parsed && typeof parsed.error === "string" && parsed.error) ||
      `数据库差异检查失败（HTTP ${response.status}）`
    throw new Error(msg)
  }
  if (!parsed || typeof parsed.verdict !== "string") {
    throw new Error("Gateway 返回了无效的数据库对比结果格式")
  }
  return parsed as unknown as CompareReport
}
