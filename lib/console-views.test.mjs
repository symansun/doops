import assert from "node:assert/strict"
import test from "node:test"
import { readFileSync } from "node:fs"
import { targetClusterAvailable } from "./gateway.ts"
import {
  ADMIN_TABS,
  ASSET_LEDGER_SECTIONS,
  CONSOLE_HOME,
  DEPLOY_SECTIONS,
  consoleNavEntries,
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
  "文件工作区",
  "审计记录",
  "知识库",
  "数据库",
  "网站",
  "镜像",
  "代码仓库",
  "凭据",
  "机器资源",
  "应用看板",
  "插件配置",
  "发布工作负载",
  "CI/CD 接入",
]

const ADMIN_ONLY_LABELS = [
  "机器资产",
  "集群资产",
  "业务系统",
  "业务态势",
  "Agent 连接与用量",
  "升级 Agent",
  "首次接入",
  "平台管理",
]

const ADMIN_LABELS = [
  "首页",
  "Agent 概览",
  "AI 助手",
  "终端",
  "自动化",
  "文件工作区",
  "审计记录",
  "知识库",
  "机器资产",
  "集群资产",
  "业务系统",
  "数据库",
  "网站",
  "镜像",
  "代码仓库",
  "凭据",
  "业务态势",
  "机器资源",
  "Agent 连接与用量",
  "应用看板",
  "插件配置",
  "发布工作负载",
  "升级 Agent",
  "首次接入",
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
  assert.equal(targetTabLabel("kb"), "知识库")
  assert.equal(targetTabLabel("database"), "数据库")
  assert.equal(targetTabLabel("tasks"), "自动化")
  assert.equal(targetTabLabel("assets"), "资源清单")
  assert.equal(targetTabLabel("monitor"), "机器资源")
  assert.deepEqual(ASSET_LEDGER_SECTIONS.map((section) => section.label), ["机器资产", "集群资产", "业务系统"])
  assert.deepEqual(DEPLOY_SECTIONS.filter((section) => section.needsTarget).map((section) => section.label), ["发布工作负载", "升级 Agent"])
  assert.deepEqual(ADMIN_TABS.map((section) => section.label), ["实例", "配置中心", "用户", "权限", "令牌", "敏感词", "代理路由", "出站 Webhook", "Agent 管理"])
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
