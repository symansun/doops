import assert from "node:assert/strict"
import test from "node:test"
import { readFileSync } from "node:fs"
import { targetClusterAvailable } from "./gateway.ts"
import {
  ADMIN_TABS,
  ALL_CONSOLE_NAV_ENTRIES,
  ASSET_LEDGER_SECTIONS,
  CONSOLE_HOME,
  CONSOLE_NAV_GROUPS,
  DEPLOY_SECTIONS,
  consoleNavEntries,
  consoleNavGroupOf,
  credentialsDestination,
  defaultPluginCenterSubTab,
  targetTabLabel,
} from "./console-views.ts"

const USER_LABELS = [
  "首页",
  "Agent 概览",
  "AI 助手",
  "终端",
  "自动化",
  "文件库",
  "审计记录",
  "业务系统",
  "数据库",
  "镜像",
  "代码仓库",
  "凭据",
  "机器资源",
  "插件中心",
  "CI/CD 接入",
]

const ADMIN_ONLY_LABELS = [
  "机器资产",
  "集群资产",
  "业务态势",
  "安全中心",
  "Agent 连接与用量",
  "平台管理",
]

const ADMIN_LABELS = [
  "首页",
  "Agent 概览",
  "AI 助手",
  "终端",
  "自动化",
  "文件库",
  "审计记录",
  "机器资产",
  "集群资产",
  "业务系统",
  "数据库",
  "镜像",
  "代码仓库",
  "凭据",
  "业务态势",
  "机器资源",
  "安全中心",
  "Agent 连接与用量",
  "插件中心",
  "CI/CD 接入",
  "平台管理",
]

test("Given the account role, When the sidebar lists navigation, Then platform admin views are hidden for non-admin users", () => {
  const nonAdminLabels = consoleNavEntries(false).map((entry) => entry.label)
  assert.deepEqual(nonAdminLabels, USER_LABELS)
  for (const label of ADMIN_ONLY_LABELS) {
    assert.ok(!nonAdminLabels.includes(label), `non-admin sidebar must hide ${label}`)
  }
  assert.deepEqual(consoleNavEntries(true).map((entry) => entry.label), ADMIN_LABELS)
  for (const entry of consoleNavEntries(true)) {
    assert.ok(!("children" in entry), "navigation entries stay a single flat list grouped by view")
  }
  const adminWithoutK8s = consoleNavEntries(true, false).map((entry) => entry.id)
  assert.ok(adminWithoutK8s.includes("k8s"), "global cluster assets ledger stays visible for admins when current target has kubernetes_available=false")
  const withoutK8s = consoleNavEntries(false, false).map((entry) => entry.id)
  assert.ok(!withoutK8s.includes("k8s"), "non-admin sidebar hides global cluster assets ledger")
  assert.ok(!withoutK8s.includes("deploy-workload"), "target-bound workload deploy is omitted when kubernetes_available=false")
})

test("Given the console shell and sidebar navigation, When rendered, Then desktop sidebar and mobile dialog drawer are wired cleanly", () => {
  const shell = readFileSync(new URL("../components/console-shell.tsx", import.meta.url), "utf8")
  assert.ok(shell.includes("<TargetSwitcher"), "the agent switcher stays in the header")
  assert.ok(shell.indexOf("<TargetSwitcher") < shell.indexOf("<ConsoleNav"))
  assert.ok(shell.includes("useState<ConsoleView>(CONSOLE_HOME)"))
  assert.match(shell, /view === CONSOLE_HOME \? \(\s*<DashboardPanel/)
  assert.ok(shell.indexOf("<DashboardPanel") < shell.indexOf("<AgentDirectory"))

  const nav = readFileSync(new URL("../components/console-nav.tsx", import.meta.url), "utf8")
  assert.ok(nav.includes("<Sidebar>"), "desktop renders the shadcn Sidebar rail")
  assert.ok(nav.includes('id="console-nav-drawer"') && nav.includes("<Sheet"), "mobile renders the Radix Sheet navigation drawer")
})

test("Given a target tab, When labeled, Then it uses the canonical navigation label", () => {
  assert.equal(targetTabLabel("overview"), "Agent 概览")
  assert.equal(targetTabLabel("ask"), "AI 助手")
  assert.equal(targetTabLabel("files"), "文件库")
  assert.equal(targetTabLabel("kb"), "文件库")
  assert.equal(targetTabLabel("database"), "数据库")
  assert.equal(targetTabLabel("website"), "站点运维")
  assert.equal(targetTabLabel("tasks"), "自动化")
  assert.equal(targetTabLabel("assets"), "资源清单")
  assert.equal(targetTabLabel("monitor"), "机器资源")
  assert.deepEqual(ASSET_LEDGER_SECTIONS.map((section) => section.label), ["机器资产", "集群资产", "业务系统"])
  assert.deepEqual(DEPLOY_SECTIONS.filter((section) => section.needsTarget).map((section) => section.label), ["升级 Agent"])
  assert.deepEqual(ADMIN_TABS.map((section) => section.label), [
    "Agent 实例",
    "Agent 资产范围",
    "首次接入",
    "版本升级",
    "用户",
    "权限",
    "K8s 权限",
    "令牌",
    "模型策略",
    "敏感词",
    "文件下发",
    "代理路由",
    "出站 Webhook",
    "全局审计",
  ])
  assert.equal(CONSOLE_HOME, "home")
  assert.equal(defaultPluginCenterSubTab(true), "scenarios")
  assert.equal(defaultPluginCenterSubTab(false), "skills")
})

test("Given the account role, When a page asks to open credentials, Then both admins and ordinary users land on the console credentials tab", () => {
  for (const [name, isAdmin, want] of [
    ["admin", true, { view: "console", tab: "credentials" }],
    ["ordinary user", false, { view: "console", tab: "credentials" }],
  ]) {
    assert.deepEqual(credentialsDestination(isAdmin), want, name)
  }
  assert.notEqual(credentialsDestination(true).view, "admin")
  assert.notEqual(credentialsDestination(false).view, "admin")
})

test("Given ConsoleFormAssist scope rules, When inspected, Then AI form assist is restricted strictly to explicit asset-entry forms", () => {
  const domHelper = readFileSync(new URL("./form-assist-dom.ts", import.meta.url), "utf8")
  assert.ok(domHelper.includes("scopeSelector='[data-assist-scope=\"asset-entry\"]'"))
  assert.equal(domHelper.includes("form,[data-assist-scope]"), false, "must not attach globally to every form or dialog")
  for (const file of [
    "../components/machine-assets-panel.tsx",
    "../components/cluster-assets-panel.tsx",
    "../components/business-assets-panel.tsx",
    "../components/resource-catalog-panel.tsx",
  ]) {
    const src = readFileSync(new URL(file, import.meta.url), "utf8")
    assert.ok(src.includes('data-assist-scope="asset-entry"'), `${file} should opt into asset-entry AI form assist`)
  }
})

test("Given targetClusterAvailable, When kubernetes_available is explicit, Then namespace-scoped manifest_cluster_available does not disable K8s actions", () => {
  assert.equal(targetClusterAvailable({ kubernetes_available: true, manifest_cluster_available: false }), true)
  assert.equal(targetClusterAvailable({ kubernetes_available: false, manifest_cluster_available: true }), false)
  assert.equal(targetClusterAvailable({ manifest_cluster_available: false }), false)
})

test("Given consolidated sidebar groups, When grouping admin and non-admin navigation entries, Then 5 balanced groups render with pinned home and zero 1-item orphan groups for admins", () => {
  assert.equal(CONSOLE_NAV_GROUPS.length, 5)
  assert.deepEqual(
    CONSOLE_NAV_GROUPS.map(([, label]) => label),
    ["运维工作台", "监控中心", "资产台账", "资源与凭据", "扩展与交付"],
  )

  const homeEntry = ALL_CONSOLE_NAV_ENTRIES.find((e) => e.id === "home")
  assert.ok(homeEntry)
  assert.equal(consoleNavGroupOf(homeEntry), null, "首页 must be pinned above labeled groups without an orphan 导航 heading")

  const credEntry = ALL_CONSOLE_NAV_ENTRIES.find((e) => e.id === "credentials")
  assert.ok(credEntry)
  assert.equal(consoleNavGroupOf(credEntry), "catalog", "凭据 must merge into 资源与凭据 instead of an orphan 凭据管理 group")

  const adminEntry = ALL_CONSOLE_NAV_ENTRIES.find((e) => e.id === "platform-admin")
  assert.ok(adminEntry)
  assert.equal(consoleNavGroupOf(adminEntry), "platform", "平台管理 must merge into 扩展与交付 instead of a 1-item orphan group")

  // Every admin group has >= 2 items (zero 1-item orphan groups).
  const adminEntries = consoleNavEntries(true)
  for (const [groupId, label] of CONSOLE_NAV_GROUPS) {
    const count = adminEntries.filter((e) => consoleNavGroupOf(e) === groupId).length
    assert.ok(count >= 2, `admin sidebar group ${label} (${groupId}) must not be a 1-item orphan (got ${count})`)
  }

  // Non-admin never produces an empty group heading (ledger shows 业务系统 with authorized scope).
  const userEntries = consoleNavEntries(false)
  const visibleUserGroups = CONSOLE_NAV_GROUPS.filter(([groupId]) =>
    userEntries.some((e) => consoleNavGroupOf(e) === groupId),
  ).map(([groupId]) => groupId)
  assert.deepEqual(visibleUserGroups, ["console", "observability", "ledger", "catalog", "platform"])

  const navSrc = readFileSync(new URL("../components/console-nav.tsx", import.meta.url), "utf8")
  assert.ok(navSrc.includes("CONSOLE_NAV_GROUPS"), "ConsoleNav must render from shared CONSOLE_NAV_GROUPS")
  assert.ok(!navSrc.includes('"导航"'), "ConsoleNav must not render legacy orphan 导航 group heading")
  assert.ok(!navSrc.includes('"凭据管理"'), "ConsoleNav must not render legacy orphan 凭据管理 group heading")
})
