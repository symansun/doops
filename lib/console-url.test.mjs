import assert from "node:assert/strict"
import test from "node:test"
import { buildAdminRedirectUrl, buildAdminSearch, buildConsoleSearch, DEFAULT_ADMIN_TAB, DEFAULT_CONSOLE_ROUTE, parseAdminReturnHref, parseAdminTab, parseConsoleSearch } from "./console-url.ts"

test("Given an empty or unknown search string, When parsed, Then it defaults to the home route cleanly", () => {
  assert.deepEqual(parseConsoleSearch(""), DEFAULT_CONSOLE_ROUTE)
  assert.deepEqual(parseConsoleSearch("?view=unknown&tab=hacked"), DEFAULT_CONSOLE_ROUTE)
})

test("Given canonical console, catalog, deploy, assets, observability, and extensions routes, When serialized and parsed back, Then view state and demo flags round-trip without leaking extraneous params", () => {
  const cases = [
    {
      current: "?demo=1&role=user&stale=abc",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "console", tab: "audit" },
      expectedSearch: "?demo=1&role=user&view=console&tab=audit",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "console", tab: "overview" },
      expectedSearch: "?view=console",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "console", tab: "tasks", tasksSub: "runs", tasksRunId: "run_42" },
      expectedSearch: "?view=console&tab=tasks&sub=runs&run=run_42",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "console", tab: "tasks", tasksSub: "bg" },
      expectedSearch: "?view=console&tab=tasks&sub=bg",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "catalog", catalogKind: "database" },
      expectedSearch: "?view=catalog&kind=database",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "catalog", catalogKind: "database", catalogSub: "compare" },
      expectedSearch: "?view=catalog&kind=database&sub=compare",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "catalog", catalogKind: "image", imageCatalogSub: "registries" },
      expectedSearch: "?view=catalog&kind=image&sub=registries",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "catalog", catalogKind: "image", imageCatalogSub: "manual" },
      expectedSearch: "?view=catalog&kind=image&sub=manual",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "assets", assetPage: { section: "machines", machineId: "m-101" } },
      expectedSearch: "?view=assets&area=machines&machine=m-101",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "assets", assetPage: { section: "clusters", query: "", expanded: [] } },
      expectedSearch: "?view=assets&area=clusters",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "assets", assetPage: { section: "systems" } },
      expectedSearch: "?view=assets&area=systems",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "observability", observabilityPage: { section: "situation", clusterId: "prod-cn" } },
      expectedSearch: "?view=observability&area=situation&cluster=prod-cn",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "observability", observabilityPage: { section: "situation", sub: "topology", clusterId: "prod-cn" } },
      expectedSearch: "?view=observability&area=situation&sub=topology&cluster=prod-cn",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "observability", observabilityPage: { section: "monitor", sub: "fleet" } },
      expectedSearch: "?view=observability&area=monitor",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "observability", observabilityPage: { section: "monitor", sub: "target", targetKey: "prod-cn/node-1" } },
      expectedSearch: "?view=observability&area=monitor&sub=target&target=prod-cn%2Fnode-1",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "console", tab: "tasks", tasksSub: "trends" },
      expectedSearch: "?view=console&tab=tasks&sub=trends",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "observability", observabilityPage: { section: "board", clusterId: "prod-cn" } },
      expectedSearch: "?view=observability&area=board&cluster=prod-cn",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "overview" } },
      expectedSearch: "?view=security",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "surfaces" } },
      expectedSearch: "?view=security&area=surfaces",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "surfaces", lens: "hosts" } },
      expectedSearch: "?view=security&area=surfaces&lens=hosts",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "surfaces", lens: "systems" } },
      expectedSearch: "?view=security&area=surfaces&lens=systems",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "surfaces", lens: "defenses" } },
      expectedSearch: "?view=security&area=surfaces&lens=defenses",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "findings" } },
      expectedSearch: "?view=security&area=findings",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "reports" } },
      expectedSearch: "?view=security&area=reports",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "extensions", extensionPage: { section: "plugins" } },
      expectedSearch: "?view=extensions",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "extensions", extensionPage: { section: "plugins", sub: "scenarios" } },
      expectedSearch: "?view=extensions&sub=scenarios",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "extensions", extensionPage: { section: "plugins", sub: "skills", slug: "inspect-host" } },
      expectedSearch: "?view=extensions&sub=skills&skill=inspect-host",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "extensions", extensionPage: { section: "plugins", sub: "mcp" } },
      expectedSearch: "?view=extensions&sub=mcp",
    },
    {
      current: "",
      state: { ...DEFAULT_CONSOLE_ROUTE, view: "deploy", deploySection: "cicd" },
      expectedSearch: "?view=deploy&section=cicd",
    },
    {
      current: "?view=console&tab=audit",
      state: DEFAULT_CONSOLE_ROUTE,
      expectedSearch: "",
    },
  ]

  for (const item of cases) {
    const search = buildConsoleSearch(item.current, item.state)
    assert.equal(search, item.expectedSearch)
    const parsed = parseConsoleSearch(search)
    assert.equal(parsed.view, item.state.view)
    assert.equal(parsed.tab, item.state.tab)
    assert.equal(parsed.deploySection, item.state.deploySection)
    assert.equal(parsed.catalogKind, item.state.catalogKind)
    assert.equal(parsed.catalogSub, item.state.catalogSub)
    assert.equal(parsed.imageCatalogSub, item.state.imageCatalogSub)
    assert.equal(parsed.overviewSub, item.state.overviewSub)
    assert.equal(parsed.tasksSub, item.state.tasksSub)
    assert.equal(parsed.tasksRunId, item.state.tasksRunId)
    if (item.state.view === "assets") {
      assert.deepEqual(parsed.assetPage, item.state.assetPage)
    }
    if (item.state.view === "observability") {
      assert.deepEqual(parsed.observabilityPage, item.state.observabilityPage)
    }
    if (item.state.view === "security") {
      assert.deepEqual(parsed.securityPage, item.state.securityPage)
    }
    if (item.state.view === "extensions") {
      assert.deepEqual(parsed.extensionPage, item.state.extensionPage)
    }
  }
})

test("Given legacy bookmarks and historical URLs (S5), When parsed once by parseConsoleSearch, Then every legacy route normalizes into canonical top-level domain views", () => {
  // Legacy observability areas under ?view=assets
  const legSituation = parseConsoleSearch("?view=assets&area=situation&sub=topology&cluster=prod-cn")
  assert.equal(legSituation.view, "observability")
  assert.deepEqual(legSituation.observabilityPage, { section: "situation", sub: "topology", clusterId: "prod-cn" })
  assert.equal(buildConsoleSearch("", legSituation), "?view=observability&area=situation&sub=topology&cluster=prod-cn")

  const legMonitor = parseConsoleSearch("?view=assets&area=monitor&sub=target&target=prod-cn%2Fnode-1")
  assert.equal(legMonitor.view, "observability")
  assert.deepEqual(legMonitor.observabilityPage, { section: "monitor", sub: "target", targetKey: "prod-cn/node-1" })

  const legBoard = parseConsoleSearch("?view=assets&area=board&cluster=prod-cn")
  assert.equal(legBoard.view, "observability")
  assert.deepEqual(legBoard.observabilityPage, { section: "board", clusterId: "prod-cn" })

  // Legacy extension areas under ?view=assets and top-level ?view=skills / ?view=mcp
  const legApps = parseConsoleSearch("?view=assets&area=apps")
  assert.equal(legApps.view, "extensions")
  assert.deepEqual(legApps.extensionPage, { section: "plugins" })

  const legPluginsDefault = parseConsoleSearch("?view=assets&area=plugins")
  assert.equal(legPluginsDefault.view, "extensions")
  assert.deepEqual(legPluginsDefault.extensionPage, { section: "plugins", sub: "scenarios" })

  const legPlugins = parseConsoleSearch("?view=assets&area=plugins&sub=mcp")
  assert.equal(legPlugins.view, "extensions")
  assert.deepEqual(legPlugins.extensionPage, { section: "plugins", sub: "mcp" })

  const legSkillsArea = parseConsoleSearch("?view=assets&area=skills&skill=inspect-host")
  assert.equal(legSkillsArea.view, "extensions")
  assert.deepEqual(legSkillsArea.extensionPage, { section: "plugins", sub: "skills", slug: "inspect-host" })
  assert.equal(buildConsoleSearch("", legSkillsArea), "?view=extensions&sub=skills&skill=inspect-host")

  const legSkillsView = parseConsoleSearch("?view=skills&skill=inspect-host")
  assert.equal(legSkillsView.view, "extensions")
  assert.deepEqual(legSkillsView.extensionPage, { section: "plugins", sub: "skills", slug: "inspect-host" })

  const legMcpArea = parseConsoleSearch("?view=assets&area=mcp")
  assert.equal(legMcpArea.view, "extensions")
  assert.deepEqual(legMcpArea.extensionPage, { section: "plugins", sub: "mcp" })

  const legMcpView = parseConsoleSearch("?view=mcp")
  assert.equal(legMcpView.view, "extensions")
  assert.deepEqual(legMcpView.extensionPage, { section: "plugins", sub: "mcp" })

  // Legacy ?view=assets&area=inspection -> unified Automation workbench
  const legInspection = parseConsoleSearch("?view=assets&area=inspection&run=run_1")
  assert.equal(legInspection.view, "console")
  assert.equal(legInspection.tab, "tasks")
  assert.equal(legInspection.tasksSub, "runs")
  assert.equal(legInspection.tasksRunId, "run_1")
  assert.equal(buildConsoleSearch("", legInspection), "?view=console&tab=tasks&sub=runs&run=run_1")

  // Legacy ?view=console&tab=assets -> Agent 概览; ?view=console&tab=monitor -> Observability monitor target
  const legTabAssets = parseConsoleSearch("?view=console&tab=assets")
  assert.equal(legTabAssets.view, "console")
  assert.equal(legTabAssets.tab, "overview")
  assert.equal(legTabAssets.overviewSub, undefined)

  const legTabMonitor = parseConsoleSearch("?view=console&tab=monitor&target=prod-cn%2Fnode-1")
  assert.equal(legTabMonitor.view, "observability")
  assert.deepEqual(legTabMonitor.observabilityPage, { section: "monitor", sub: "target", targetKey: "prod-cn/node-1" })

  // Legacy ?view=security&area=assets normalizes into canonical ?view=security&area=surfaces
  const legSecAssets = parseConsoleSearch("?view=security&area=assets")
  assert.equal(legSecAssets.view, "security")
  assert.deepEqual(legSecAssets.securityPage, { section: "surfaces" })
  assert.equal(buildConsoleSearch("", legSecAssets), "?view=security&area=surfaces")

  // Default lens=web and invalid lens values normalize cleanly without leaking into non-surface security sections
  assert.deepEqual(parseConsoleSearch("?view=security&area=surfaces&lens=web").securityPage, { section: "surfaces" })
  assert.deepEqual(parseConsoleSearch("?view=security&area=surfaces&lens=invalid").securityPage, { section: "surfaces" })
  assert.deepEqual(parseConsoleSearch("?view=security&area=findings&lens=hosts").securityPage, { section: "findings" })
  assert.equal(
    buildConsoleSearch("", { ...DEFAULT_CONSOLE_ROUTE, view: "security", securityPage: { section: "surfaces", lens: "web" } }),
    "?view=security&area=surfaces",
  )

  // Removed legacy scope route and invalid target keys fall back cleanly.
  assert.deepEqual(parseConsoleSearch("?view=assets&area=scope").assetPage, { section: "machines" })
  assert.deepEqual(parseConsoleSearch("?view=observability&area=monitor&sub=target&target=../evil").observabilityPage, {
    section: "monitor",
    sub: "target",
  })
})

test("Given admin search strings, When parsing the tab, Then valid ids restore and invalid ones fall back to the default", () => {
  assert.equal(parseAdminTab(""), DEFAULT_ADMIN_TAB)
  assert.equal(parseAdminTab("?tab=users"), "users")
  assert.equal(parseAdminTab("?demo=1&tab=proxy"), "proxy")
  assert.equal(parseAdminTab("?tab=hacked"), DEFAULT_ADMIN_TAB)
})

test("Given an admin tab, When serialized, Then runtime flags are preserved and the default tab is omitted", () => {
  assert.equal(buildAdminSearch("?demo=1&role=admin&stale=x", "users"), "?demo=1&role=admin&tab=users")
  assert.equal(buildAdminSearch("", "grants"), "?tab=grants")
  assert.equal(buildAdminSearch("?tab=users&demo=1", DEFAULT_ADMIN_TAB), "?demo=1")
  assert.equal(parseAdminTab(buildAdminSearch("?demo=1", "tokens")), "tokens")
  assert.equal(
    buildAdminSearch("?demo=1&from=%2Fconsole%3Fview%3Dobservability%26area%3Dboard", "users"),
    "?demo=1&from=%2Fconsole%3Fview%3Dobservability%26area%3Dboard&tab=users",
  )
  assert.equal(
    buildAdminSearch("?demo=1&from=https%3A%2F%2Fevil.example", "users"),
    "?demo=1&tab=users",
  )
})

test("Given ?view=admin deep links, When parsed and redirected, Then view=admin is preserved instead of falling back to home", () => {
  const basic = parseConsoleSearch("?view=admin")
  assert.equal(basic.view, "admin")
  assert.equal(basic.adminTab, undefined)
  assert.equal(buildConsoleSearch("", basic), "?view=admin")
  assert.equal(buildAdminRedirectUrl("?view=admin", basic.adminTab), "/console/admin")

  const withTab = parseConsoleSearch("?demo=1&role=admin&view=admin&tab=users")
  assert.equal(withTab.view, "admin")
  assert.equal(withTab.adminTab, "users")
  assert.equal(buildConsoleSearch("?demo=1&role=admin", withTab), "?demo=1&role=admin&view=admin&tab=users")
  assert.equal(buildAdminRedirectUrl("?demo=1&role=admin&view=admin&tab=users", withTab.adminTab), "/console/admin?demo=1&role=admin&tab=users")

  const invalidTab = parseConsoleSearch("?view=admin&tab=hacked")
  assert.equal(invalidTab.view, "admin")
  assert.equal(invalidTab.adminTab, undefined)
  assert.equal(buildAdminRedirectUrl("?view=admin&tab=hacked", invalidTab.adminTab), "/console/admin")

  // Database compare, image ledger, situation topology, and monitor panel sub-tabs omit defaults and validate scopes.
  assert.equal(parseConsoleSearch("?view=catalog&kind=database&sub=catalog").catalogSub, undefined)
  // Legacy ?view=catalog&kind=website normalizes directly to the converged 业务系统 ledger.
  const retiredWeb = parseConsoleSearch("?view=catalog&kind=website&sub=compare")
  assert.equal(retiredWeb.view, "assets")
  assert.deepEqual(retiredWeb.assetPage, { section: "systems" })
  assert.equal(retiredWeb.catalogSub, undefined)
  assert.equal(parseConsoleSearch("?view=catalog&kind=image&sub=projects").imageCatalogSub, undefined)
  assert.equal(parseConsoleSearch("?view=catalog&kind=image&sub=invalid").imageCatalogSub, undefined)
  assert.deepEqual(parseConsoleSearch("?view=observability&area=situation&sub=dashboard").observabilityPage, { section: "situation" })
  assert.deepEqual(parseConsoleSearch("?view=observability&area=monitor&sub=fleet").observabilityPage, { section: "monitor", sub: "fleet" })
  assert.deepEqual(parseConsoleSearch("?view=observability&area=monitor&sub=target").observabilityPage, { section: "monitor", sub: "target" })

  // Return-to-origin URL propagation for /console/admin (including legacy ?view=assets&area=monitor normalization).
  const withReturn = buildAdminRedirectUrl("?demo=1&role=admin", undefined, "?demo=1&role=admin&view=assets&area=monitor&sub=target&target=prod-cn%2Fweb-01")
  assert.match(withReturn, /^\/console\/admin\?/)
  const fromParam = new URLSearchParams(withReturn.split("?")[1]).get("from")
  assert.equal(fromParam, "/console?demo=1&role=admin&view=observability&area=monitor&sub=target&target=prod-cn%2Fweb-01")
  assert.equal(parseAdminReturnHref(withReturn.split("?")[1]), fromParam)
  assert.equal(parseAdminReturnHref("demo=1&from=https://evil.example"), "/console?demo=1")
  assert.equal(parseAdminReturnHref("demo=1&from=//evil.example"), "/console?demo=1")
  assert.equal(parseAdminReturnHref("demo=1&from=/console/admin?tab=users"), "/console?demo=1")
})
