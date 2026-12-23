import assert from "node:assert/strict"
import test from "node:test"
import {
  buildDemoCompareReport,
  compareDatabases,
  buildSyncFilename,
  changeKindLabel,
  dataDiffKindLabel,
  dataDiffStrategyLabel,
  parseUploadedSchemaBundle,
  verdictPresentation,
} from "./database-compare.ts"
import { gatewayProxyErrorBody } from "./server/gateway-errors.ts"

test("parseUploadedSchemaBundle parses SchemaBundle v1, legacy inspect envelope, and bare SchemaIR", () => {
  const v1 = parseUploadedSchemaBundle(JSON.stringify({
    bundle_version: "dosql.bundle/v1",
    source: { cluster: "prod-a", instance: "prod-a", engine: "mysql", database: "demo_app" },
    capabilities: { tables: true, views: true, triggers: true, migrations: true },
    schema: { engine: "mysql", database: "demo_app", table_count: 12, tables: [{ name: "users" }] },
  }))
  assert.equal(v1.ok, true)
  if (v1.ok) {
    assert.equal(v1.bundle.source.cluster, "prod-a")
    assert.match(v1.summary, /MYSQL · demo_app（12 张表）/)
  }

  const legacy = parseUploadedSchemaBundle(JSON.stringify({
    mode: "inspect",
    schema: { engine: "postgres", database: "app", tables: [{ name: "orders" }, { name: "items" }] },
  }))
  assert.equal(legacy.ok, true)
  if (legacy.ok) {
    assert.equal(legacy.bundle.source.engine, "postgres")
    assert.equal(legacy.bundle.capabilities.migrations, false)
  }

  const bare = parseUploadedSchemaBundle(JSON.stringify({
    engine: "mysql",
    database: "legacy",
    tables: [{ name: "t1" }],
  }))
  assert.equal(bare.ok, true)

  const invalid = parseUploadedSchemaBundle("{not-json")
  assert.equal(invalid.ok, false)
  if (!invalid.ok) assert.match(invalid.error, /JSON/)
})

test("verdict, change kind, data diff kind, and sync filename formatters return plain Chinese labels", () => {
  assert.equal(verdictPresentation("identical").tone, "success")
  assert.equal(verdictPresentation("behind").label, "目标库滞后")
  assert.equal(verdictPresentation("diverged").tone, "destructive")
  assert.equal(changeKindLabel("add_column"), "新增列")
  assert.equal(changeKindLabel("modify_primary_key"), "修改主键")
  assert.equal(dataDiffKindLabel("missing_in_target").label, "目标缺失")
  assert.equal(dataDiffStrategyLabel("merkle_int"), "整数主键 Merkle 分片二分")

  const demo = buildDemoCompareReport({
    source: { cluster: "prod-a", instance: "prod-a", database: "app_prod" },
    target: { cluster: "staging-b", instance: "staging-b", database: "app_staging" },
    options: { data_tables: [{ table: "sys_menu", key_columns: ["tenant_id", "menu_code"] }] },
  })
  assert.equal(demo.verdict, "behind")
  assert.equal(demo.data_diffs?.length, 1)
  assert.equal(buildSyncFilename(demo), "sync-prod-a-to-staging-b.sql")
})

test("gatewayProxyErrorBody maps SQL compare error codes to user-friendly Chinese messages", () => {
  const cases = [
    ["target_forbidden", 403, /访问授权/],
    ["target_offline", 503, /离线/],
    ["agent_datadiff_unsupported", 502, /v0\.3\.85/],
    ["data_diff_requires_online_targets", 400, /两端目标均在线/],
    ["dosql_database_binding_missing", 400, /数据库凭据/],
    ["sql_compare_incompatible", 400, /引擎类型不同/],
  ]
  for (const [code, status, pattern] of cases) {
    const body = gatewayProxyErrorBody(status, JSON.stringify({ code, message: "internal detail" }), "数据库差异检查")
    assert.equal(body.code, code)
    assert.match(body.message, pattern)
  }
})

test("compareDatabases uses the shared network error when the connection drops", async () => {
  const original = globalThis.fetch
  globalThis.fetch = async () => {
    throw new TypeError("Failed to fetch")
  }
  try {
    await assert.rejects(
      compareDatabases({ demo: false }, {}),
      (err) => err instanceof Error && err.message.includes("网络连接中断"),
    )
  } finally {
    globalThis.fetch = original
  }
})
