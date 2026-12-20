import assert from "node:assert/strict"
import test from "node:test"
import { buttonNamed, componentHarness, componentStubs, elementText } from "./component-test-harness.mjs"

const targetA = { key: "c1/node-a", cluster: "c1", instance: "node-a", status: "online" }
const targetB = { key: "c2/node-b", cluster: "c2", instance: "node-b", status: "online" }
const session = { gateway: "qa" }

test("P0-3a, P0-3b, P0-3d, EXP-02: DatabasePanel syncs context, sends credential/db/asset, enforces dry_run and table selector", async () => {
  const rpcCalls = []
  const csvDownloads = []

  const assetOrders = {
    database_asset_id: "dbscan_c1_node-a_prod_pg_postgres",
    namespace: "prod",
    service: "pg",
    engine: "postgres",
    database_name: "orders",
  }

  const MockInventory = () => null
  const MockExplorer = () => null

  const view = componentHarness(
    "../components/database-panel.tsx",
    "DatabasePanel",
    { session, target: targetA, sessionId: "sess-12345678", onRunningChange() {} },
    {
      "lucide-react": { Download: () => null, Send: () => null, Square: () => null },
      "./ui": componentStubs,
      "./database-inventory": { DatabaseInventory: MockInventory },
      "./database-explorer": { DatabaseExplorer: MockExplorer },
      "@/components/agent-run-output": { AgentRunOutput: () => null },
      "@/lib/gateway": { TOOLS: { prompt: "doops_agent_prompt" } },
      "@/lib/client": {
        extractText: (r) => r?.text ?? "",
        callTool: async (_sess, req, onEvent) => {
          rpcCalls.push(req)
          onEvent({
            type: "result",
            result: {
              text: [
                "| id | name |",
                "| --- | --- |",
                "| 1 | first |",
                "",
                "| code | label |",
                "| --- | --- |",
                "| A | second |",
              ].join("\n"),
            },
          })
        },
      },
      "@/lib/database-export": {
        unwrapAssistantText: (t) => t,
        extractTablesFromAgentText: (t) =>
          t.includes("second")
            ? [
                { name: "结果表1", columns: ["id", "name"], rows: [["1", "first"]], source: "markdown" },
                { name: "结果表2", columns: ["code", "label"], rows: [["A", "second"]], source: "markdown" },
              ]
            : [],
        downloadXlsx: async () => {},
        downloadTableCsv: (filename, table) => csvDownloads.push({ filename, table }),
      },
      "@/lib/agent-output": {
        startAgentRun: (title) => ({ title, answer: "", notes: [] }),
        addAgentRunOutput: (run) => run,
        addAgentRunResult: (run, answer) => ({ ...run, answer }),
        addAgentRunNote: (run, note) => ({ ...run, notes: [...run.notes, note] }),
      },
    },
  )
  await view.flush()

  // Open asset in explorer so context callbacks wire up.
  view.one((n) => n.type === MockInventory).props.onOpen(assetOrders)
  await view.flush()
  const explorerProps = () => view.one((n) => n.type === MockExplorer).props

  // 1. Select orders + orders-reader, switch to apply mode.
  explorerProps().onContextChange({
    asset: assetOrders,
    database: "orders",
    credential: { id: "cred-1", name: "orders-reader" },
  })
  await view.flush()
  const seg = () => view.one((n) => n.type === "SegmentedControl")
  seg().props.onChange("apply")
  await view.flush()
  assert.equal(seg().props.value, "apply")

  // P0-3d: Writing "只预演，不提交" in apply mode MUST block submission and offer switching to dry_run.
  const textarea = () => view.one((n) => n.type === "Textarea" || n.type === "textarea")
  textarea().props.onChange({ target: { value: "给表加字段，只预演，不提交" } })
  await view.flush()
  const submitApplyBtn = view.one((n) => (n.type === "Button" || n.type === "button") && n.props.variant === "danger-outline" && elementText(n).includes("执行数据库变更"))
  assert.ok(submitApplyBtn.props.disabled)
  view.one(buttonNamed("切换至「预演回滚」模式")).props.onClick()
  await view.flush()
  assert.equal(seg().props.value, "dry_run")

  // P0-3a: Switching database from orders -> archive invalidates dry_run/apply back to query and updates context!
  explorerProps().onContextChange({
    asset: assetOrders,
    database: "archive",
    credential: { id: "cred-2", name: "orders-second", boundAssetId: "dbscan_c1_node-a_prod_pg-0_postgres" },
  })
  await view.flush()
  assert.equal(seg().props.value, "query")

  // P0-3b: Switch to dry_run and run -> must send sql_credential=cred-2, sql_database=archive, sql_database_asset_id, sql_dry_run=true!
  seg().props.onChange("dry_run")
  await view.flush()
  await view.one(buttonNamed("执行预演回滚")).props.onClick()
  await view.flush()
  assert.equal(rpcCalls.length, 1)
  assert.equal(rpcCalls[0].arguments.operation, "apply")
  assert.equal(rpcCalls[0].arguments.sql_dry_run, true)
  assert.equal(rpcCalls[0].arguments.sql_database, "archive")
  assert.equal(rpcCalls[0].arguments.sql_credential, "cred-2")
  assert.equal(rpcCalls[0].arguments.sql_database_asset_id, "dbscan_c1_node-a_prod_pg-0_postgres")

  // EXP-02: Two result tables -> Select lets user pick table 2 and CSV downloads table 2!
  const tableSelect = view.one((n) => n.type === "Select" && n.props["aria-label"] === "选择要导出 CSV 的结果表")
  tableSelect.props.onChange({ target: { value: "1" } })
  await view.flush()
  view.one(buttonNamed("导出 CSV（结果表2 · 1 行）")).props.onClick()
  assert.equal(csvDownloads.length, 1)
  assert.equal(csvDownloads[0].table.name, "结果表2")
  assert.match(csvDownloads[0].filename, /-table2\.csv$/)
})

test("AST-03: DatabaseExplorer matches credentials bound to related_asset_ids members", async () => {
  const asset = {
    database_asset_id: "dbscan_c1_node-a_prod_pg_postgres",
    related_asset_ids: ["dbscan_c1_node-a_prod_pg-0_postgres"],
    namespace: "prod",
    service: "pg",
    engine: "postgres",
    source: "StatefulSet",
  }
  const view = componentHarness(
    "../components/database-explorer.tsx",
    "DatabaseExplorer",
    { session, target: targetA, sessionId: "s1", asset, busy: false, onRunningChange() {}, onBack() {}, onQuery() {} },
    {
      "lucide-react": { ChevronRight: () => null, Database: () => null, Table2: () => null },
      "./ui": componentStubs,
      "./database-governance": { DatabaseGovernance: () => null },
      "./database-sql": { DatabaseRows: () => null, DatabaseSql: () => null },
      "@/lib/database-browser": {
        CATALOG_PAGE_SIZE: 40,
        databaseListSql: () => "SELECT 1",
        tableListSql: () => "SELECT 1",
        tablePreviewSql: () => "SELECT 1",
        queryDatabase: async () => ({
          operation_id: "op1",
          mode: "query",
          engine: "postgres",
          database: "orders",
          credential: "member-cred",
          result: { status: "verified", statements: [{ columns: ["name"], rows: [["orders"]] }] },
        }),
      },
      "@/lib/credentials": {
        listCredentials: async () => [
          {
            id: "cred-member",
            name: "member-cred",
            type: "opaque",
            state: "active",
            bindings: [{
              state: "active",
              scope: {
                cluster: "c1",
                instance: "node-a",
                namespace: "prod",
                use: "database",
                database_engine: "postgres",
                database_asset_id: "dbscan_c1_node-a_prod_pg-0_postgres",
              },
            }],
          },
        ],
      },
    },
  )
  await view.flush()
  await view.flush()
  const select = view.one((n) => n.type === "Select")
  assert.match(elementText(select), /member-cred（关联成员绑定）/)
})

test("WEB-01, WEB-02, WEB-03: DatabaseCompare reads records.details.database, filters out helmPull creds, and clears stale fields on target switch", async () => {
  const compareDeps = {
    "lucide-react": new Proxy({}, { get: () => () => null }),
    "./ui": componentStubs,
    "@/lib/assets": {
      assetGet: async () => ({
        records: [
          { cluster: "c1", instance: "node-a", details: { database: "orders_a" } },
          { cluster: "c2", instance: "node-b", details: { database: "orders_b" } },
        ],
      }),
    },
    "@/lib/credentials": {
      listCredentials: async (_s, tgt) =>
        tgt.cluster === "c1"
          ? [
              {
                id: "c-db",
                name: "orders-db-cred",
                type: "opaque",
                state: "active",
                bindings: [{ state: "active", scope: { cluster: "c1", instance: "node-a", use: "database" } }],
              },
              {
                id: "c-helm",
                name: "helm-pull-cred",
                type: "opaque",
                state: "active",
                bindings: [{ state: "active", scope: { cluster: "c1", instance: "node-a", use: "helmPull" } }],
              },
            ]
          : [],
    },
    "@/lib/database-compare": {
      buildSyncFilename: () => "sync.sql",
      changeKindLabel: (k) => k,
      compareDatabases: async () => ({ verdict: "identical", summary: "", source: {}, target: {}, capabilities: { source: {}, target: {} } }),
      dataDiffKindLabel: (k) => ({ label: k, tone: "info" }),
      dataDiffStrategyLabel: (k) => k,
      endpointDisplayName: () => "ep",
      migrationStatusLabel: (s) => ({ label: s, tone: "info" }),
      parseUploadedSchemaBundle: () => ({ ok: false, error: "bad" }),
      verdictPresentation: () => ({ label: "一致", tone: "success", hint: "" }),
    },
  }

  // WEB-01: DatabaseCompare reads `records[].details.database` and passes catalogDbs into EndpointCard.
  const parent = componentHarness(
    "../components/database-compare.tsx",
    "DatabaseCompare",
    { session, targets: [targetA, targetB], defaultSourceTarget: targetA },
    compareDeps,
  )
  await parent.flush()
  const cards = parent.nodes((n) => n.type?.name === "EndpointCard")
  assert.equal(cards.length, 2)
  const catalogDbs = cards[0].props.catalogDbs
  assert.deepEqual(catalogDbs, [
    { targetKey: "c1/node-a", database: "orders_a" },
    { targetKey: "c2/node-b", database: "orders_b" },
  ])

  // WEB-01 + WEB-02 + WEB-03 on EndpointCard directly:
  const changes = []
  const cardProps = {
    title: "基准环境",
    subtitle: "测试",
    session,
    draft: {
      mode: "online",
      targetKey: "c1/node-a",
      database: "orders_a",
      credential: "orders-db-cred",
      fileName: "",
      fileSummary: "",
      fileError: "",
      bundle: null,
    },
    targets: [targetA, targetB],
    catalogDbs,
    disabled: false,
    onChange: (next) => {
      changes.push(next)
      cardProps.draft = next
    },
  }
  const card = componentHarness("../components/database-compare.tsx", "EndpointCard", cardProps, compareDeps)
  await card.flush()
  const optionValues = card.nodes((n) => n.type === "option").map((o) => o.props.value)
  // WEB-01: Only node-a's registered DB orders_a is suggested, NEVER node-b's orders_b!
  assert.ok(optionValues.includes("orders_a"))
  assert.ok(!optionValues.includes("orders_b"))
  // WEB-02: Only active use=database credential orders-db-cred is suggested, NEVER helmPull!
  assert.ok(optionValues.includes("orders-db-cred"))
  assert.ok(!optionValues.includes("helm-pull-cred"))

  // WEB-03: Switching target node clears stale database and credential immediately!
  const nodeSelect = card.one((n) => n.type === "Select")
  nodeSelect.props.onChange({ target: { value: "c2/node-b" } })
  assert.equal(changes.length, 1)
  assert.equal(changes[0].targetKey, "c2/node-b")
  assert.equal(changes[0].database, "")
  assert.equal(changes[0].credential, "")
})
