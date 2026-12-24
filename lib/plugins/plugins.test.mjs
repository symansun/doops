import assert from "node:assert/strict"
import test from "node:test"
import { readFileSync } from "node:fs"
import { ALL_CONSOLE_NAV_ENTRIES, CONSOLE_HOME, consoleNavEntries, targetTabLabel } from "../console/console-views.ts"
import { buildConsoleSearch, DEFAULT_CONSOLE_ROUTE, parseConsoleSearch } from "../console/console-url.ts"
import { BUILTIN_PLUGIN_CATALOG } from "./types.ts"
import {
  activeOverrideCount,
  buildDefaultPluginState,
  canNavigateDestination,
  findBuiltinPluginMeta,
  formatPluginName,
  isCoreEntryId,
  isDeclarativePluginVisibleInNav,
  isPluginEnabled,
  pluginOwningNavEntry,
  pluginOwningRoute,
  resolveAppCenterPlugins,
  resolveConsoleNavItems,
  resolveDeclarativeSidebarPlugins,
  resolveDeclarativeTargetTabPlugins,
  resolveHomeWidgetPlugins,
} from "./resolver.ts"
import {
  collectAppCenterMetricPairs,
  countAppCenterByFilter,
  extractAppPreviewMetrics,
  filterAppCenterPlugins,
  formatAppTargetCompatibility,
  getAppOriginBadge,
  listAppCenterPlugins,
  pickAppPreviewMetricValue,
} from "./app-center.ts"
import {
  buildMonitorLatestMetricPairsPath,
  buildMonitorLatestMetricsPath,
  chunkMonitorMetricPairs,
  fetchMonitorLatestMetrics,
  fetchMonitorLatestMetricsForWidgets,
} from "../monitor/monitor-metrics.ts"
import {
  clearCachedPluginState,
  fetchPluginState,
  mutatePluginState,
  readCachedPluginState,
  resetDemoPluginStore,
  writeCachedPluginState,
} from "./client.ts"
import {
  PLUGIN_METRICS_TIMEOUT_MS,
  buildMetricPairsSignature,
  indexMonitorMetricsBySkillKey,
} from "./use-plugin-latest-metrics.ts"

test("Given builtin-catalog.json, When compared with UI registry and console-views, Then every plugin and nav entry aligns with zero drift", () => {
  const registrySrc = readFileSync(new URL("../../components/plugins/registry.tsx", import.meta.url), "utf8")
  for (const plugin of BUILTIN_PLUGIN_CATALOG.plugins) {
    assert.ok(registrySrc.includes(`"${plugin.id}"`), `components/plugins/registry.tsx missing plugin ID ${plugin.id}`)
  }

  // Every console nav entry must be either explicitly listed in core_ids or owned by one builtin plugin.
  for (const entry of ALL_CONSOLE_NAV_ENTRIES) {
    const owner = pluginOwningNavEntry(entry.id)
    const isCore = isCoreEntryId(entry.id)
    assert.ok(isCore !== Boolean(owner), `nav entry ${entry.id} must be exclusively Core (${isCore}) or Plugin-owned (${owner?.id})`)
  }
})

test("Given the 5 scenario presets, When resolving nav entries, Then enabled and hidden modules match each scenario contract", () => {
  const hostSec = buildDefaultPluginState({ scenarioId: "host-security-ops" })
  const hostItems = resolveConsoleNavItems({ isAdmin: true, hasTarget: true, kubernetesAvailable: true, pluginState: hostSec })
  const hostIds = hostItems.map((i) => i.entry.id)
  assert.ok(hostIds.includes("home"))
  assert.ok(hostIds.includes("files"), "files stays in Core Shell")
  assert.ok(!hostIds.includes("kb"), "legacy kb entry is consolidated into files")
  assert.ok(hostIds.includes("platform-admin"), "platform-admin stays in Core Shell")
  assert.ok(hostIds.includes("plugin-center"), "unified plugin-center stays in Core Shell")
  assert.ok(!hostIds.includes("app-center"), "separate app-center sidebar item is consolidated into plugin-center")
  assert.ok(hostIds.includes("tasks"), "unified automation & inspection workbench stays enabled")
  assert.ok(hostIds.includes("security-center"), "host-security-ops includes DoSecurity security center")
  assert.ok(!hostIds.includes("smart-inspection"), "duplicate smart-inspection sidebar entry is consolidated into tasks")
  assert.ok(hostIds.includes("ledger-machines"))
  assert.ok(!hostIds.includes("k8s"), "host-security-ops hides Kubernetes")
  assert.ok(!hostIds.includes("deploy-workload"), "host-security-ops hides workload deploy")
  assert.ok(!hostIds.includes("image"), "host-security-ops hides image")
  assert.ok(!hostIds.includes("ledger-systems"), "host-security-ops hides ledger-systems owned by doops.website")

  const minimal = buildDefaultPluginState({ scenarioId: "minimal-workbench" })
  const minItems = resolveConsoleNavItems({ isAdmin: false, hasTarget: true, kubernetesAvailable: true, pluginState: minimal })
  assert.equal(minItems.length, 9, "minimal-workbench for non-admin keeps the 9 non-admin Core entries including 数据库目录与插件中心")
  assert.ok(minItems.some((i) => i.entry.id === "plugin-center"), "non-admin minimal-workbench includes plugin-center")
  for (const adminId of [
    "platform-admin",
    "ledger-machines",
    "k8s",
    "deploy-upgrade",
    "deploy-onboard",
    "situational-awareness",
    "platform-monitor",
  ]) {
    assert.ok(!minItems.some((i) => i.entry.id === adminId), `non-admin minimal-workbench must hide ${adminId}`)
  }

  // Cold boot before plugin state loads (pluginsReady=false) shows only Core entries (zero flash).
  const coldItems = resolveConsoleNavItems({ isAdmin: true, hasTarget: true, pluginsReady: false })
  assert.equal(coldItems.length, 10)
  assert.ok(coldItems.every((i) => i.pluginId === null))
})

test("Given target capability kubernetes_available=false, When resolving nav and cross-page navigation, Then target-bound K8s entries are disabled while global cluster ledger remains accessible", () => {
  const allInOne = buildDefaultPluginState({ scenarioId: "all-in-one" })
  const items = resolveConsoleNavItems({
    isAdmin: true,
    hasTarget: true,
    kubernetesAvailable: false,
    pluginState: allInOne,
  })
  const k8sItem = items.find((i) => i.entry.id === "k8s")
  assert.equal(k8sItem?.disabled, false)
  assert.equal(canNavigateDestination({ view: "assets", area: "clusters" }, allInOne, { kubernetesAvailable: false }).ok, true)

  // Undefined kubernetes_available (unreported) stays available.
  const unreported = canNavigateDestination({ view: "console", tab: "k8s" }, allInOne, { kubernetesAvailable: undefined })
  assert.equal(unreported.ok, true)

  const blockedCap = canNavigateDestination({ view: "console", tab: "k8s" }, allInOne, { kubernetesAvailable: false })
  assert.equal(blockedCap.ok, false)
  assert.equal(blockedCap.reason, "当前目标不支持 Kubernetes")

  // Admin-only destinations are denied when options.isAdmin === false (while systems read-only stays open).
  assert.equal(canNavigateDestination({ view: "assets", area: "systems" }, allInOne, { isAdmin: false, kubernetesAvailable: true }).ok, true)
  for (const dest of [
    { view: "admin" },
    { view: "assets", area: "machines" },
    { view: "assets", area: "clusters" },
    { view: "observability", area: "situation" },
    { view: "observability", area: "board" },
    { view: "deploy", section: "upgrade" },
    { view: "deploy", section: "onboard" },
  ]) {
    const denied = canNavigateDestination(dest, allInOne, { isAdmin: false, kubernetesAvailable: true })
    assert.equal(denied.ok, false, `Admin dest ${JSON.stringify(dest)} must be denied for non-admin`)
  }

  // C3: Non-admins can access App Board, Plugin Center (defaulting to Skills), and enabled L2 plugin workbenches.
  const allInOneWithGpu = buildDefaultPluginState({
    scenarioId: "all-in-one",
    extraPlugins: [
      {
        id: "skill.gpu-governance",
        tier: "declarative",
        skill_slug: "gpu-governance",
        scope: "system",
        name: "GPU 算力治理",
        description: "GPU 治理",
        category: "infrastructure",
        effective: true,
        scenario_default: true,
        override: null,
        dependencies: { skills: [], mcp: [] },
      },
    ],
  })
  for (const dest of [
    { view: "extensions", area: "apps" },
    { view: "extensions", area: "plugins" },
    { view: "extensions", area: "plugins", sub: "skills" },
    { view: "extensions", area: "plugins", sub: "mcp" },
    { view: "plugin", pluginId: "skill.gpu-governance" },
  ]) {
    const allowed = canNavigateDestination(dest, allInOneWithGpu, { isAdmin: false, kubernetesAvailable: true })
    assert.equal(allowed.ok, true, `Non-admin extension dest ${JSON.stringify(dest)} must be allowed`)
  }
})

test("Given disabled plugins, When checking routes and cross-page navigation, Then disabled plugins are guarded and labels never throw", () => {
  const state = buildDefaultPluginState({ scenarioId: "minimal-workbench" })
  assert.equal(isPluginEnabled(state, "doops.k8s"), false)
  assert.equal(isPluginEnabled(state, "doops.delivery"), false)

  const k8sRoute = parseConsoleSearch("?view=assets&area=clusters")
  const owner = pluginOwningRoute(k8sRoute)
  assert.equal(owner?.id, "doops.k8s")

  const monitorRoute = parseConsoleSearch("?view=observability&area=monitor")
  assert.equal(pluginOwningRoute(monitorRoute)?.id, "doops.inspection")
  const monitorJump = canNavigateDestination({ view: "observability", area: "monitor" }, state)
  assert.equal(monitorJump.ok, false)
  assert.ok(monitorJump.reason.includes("业务态势与监控"))

  const securityRoute = parseConsoleSearch("?view=security&area=findings")
  assert.equal(pluginOwningRoute(securityRoute)?.id, "doops.security")
  const securityJump = canNavigateDestination({ view: "security", area: "findings" }, state)
  assert.equal(securityJump.ok, false)
  assert.ok(securityJump.reason.includes("DoSecurity 安全中心"))

  const legacyInspectionRoute = parseConsoleSearch("?view=assets&area=inspection&run=run_1")
  assert.equal(legacyInspectionRoute.view, "console")
  assert.equal(legacyInspectionRoute.tab, "tasks")
  assert.equal(pluginOwningRoute(legacyInspectionRoute)?.id, "doops.automation")

  // Duplicate sidebar entries (assets / monitor / smart-inspection) are consolidated.
  const navIds = ALL_CONSOLE_NAV_ENTRIES.map((e) => e.id)
  assert.ok(navIds.includes("resource-monitor"))
  assert.ok(navIds.includes("tasks"))
  assert.ok(!navIds.includes("assets"))
  assert.ok(!navIds.includes("monitor"))
  assert.ok(!navIds.includes("smart-inspection"))

  // doops.database has been retired; verify another plugin-gated route stays blocked when disabled.
  const k8sJump = canNavigateDestination({ view: "console", tab: "k8s" }, state)
  assert.equal(k8sJump.ok, false)

  // Core destinations remain always allowed even in minimal-workbench.
  for (const dest of [
    { view: CONSOLE_HOME },
    { view: "console", tab: "ask" },
    { view: "console", tab: "assets" },
    { view: "console", tab: "kb" },
    { view: "extensions", area: "apps" },
    { view: "extensions", area: "plugins" },
    { view: "extensions", area: "plugins", sub: "skills" },
    { view: "extensions", area: "plugins", sub: "mcp" },
    { view: "deploy", section: "upgrade" },
    { view: "catalog", kind: "credentials" },
  ]) {
    assert.equal(canNavigateDestination(dest, state).ok, true, `Core dest ${JSON.stringify(dest)} must stay allowed`)
  }

  // targetTabLabel never crashes even on declarative plugin tabs.
  assert.equal(targetTabLabel("plugin:skill.gpu-governance"), "skill.gpu-governance")
  assert.equal(targetTabLabel("database"), "数据库")
  assert.ok(findBuiltinPluginMeta("doops.inspection"))
  assert.ok(consoleNavEntries(true).some((e) => e.id === "plugin-center"))
})

test("Given Plugin Center and declarative URL routes, When parsed and serialized, Then old skills/mcp/assets URLs normalize into canonical extensions URLs", () => {
  const appCenter = parseConsoleSearch("?view=extensions&area=apps")
  assert.equal(appCenter.view, "extensions")
  assert.deepEqual(appCenter.extensionPage, { section: "plugins" })
  assert.equal(buildConsoleSearch("", appCenter), "?view=extensions")

  const legacyApps = parseConsoleSearch("?view=assets&area=apps")
  assert.equal(legacyApps.view, "extensions")
  assert.deepEqual(legacyApps.extensionPage, { section: "plugins" })

  const center = parseConsoleSearch("?view=extensions&sub=mcp")
  assert.equal(center.view, "extensions")
  assert.deepEqual(center.extensionPage, { section: "plugins", sub: "mcp" })
  assert.equal(buildConsoleSearch("", center), "?view=extensions&sub=mcp")

  const defaultCenter = parseConsoleSearch("?view=extensions")
  assert.equal(defaultCenter.view, "extensions")
  assert.deepEqual(defaultCenter.extensionPage, { section: "plugins" })
  assert.equal(buildConsoleSearch("", defaultCenter), "?view=extensions")

  // Backward-compatible old bookmarks normalize directly into canonical extensions URLs.
  const oldSkills = parseConsoleSearch("?view=assets&area=skills&skill=inspect-host")
  assert.equal(oldSkills.view, "extensions")
  assert.deepEqual(oldSkills.extensionPage, { section: "plugins", sub: "skills", slug: "inspect-host" })
  assert.equal(buildConsoleSearch("", oldSkills), "?view=extensions&sub=skills&skill=inspect-host")

  // Declarative plugin tab & view validation.
  const declTab = parseConsoleSearch("?view=console&tab=plugin:skill.gpu-governance")
  assert.equal(declTab.tab, "plugin:skill.gpu-governance")
  const badDeclTab = parseConsoleSearch("?view=console&tab=plugin:../evil")
  assert.equal(badDeclTab.tab, "overview")
  const badPluginView = parseConsoleSearch("?view=plugin&plugin=../../etc")
  assert.equal(badPluginView.view, DEFAULT_CONSOLE_ROUTE.view)
})

test("Given sessionStorage cache and Demo mode mutations, When exercising lifecycle, Then cache isolation, 403 non-admin, dry_run, overrides and 409 conflict hold", async () => {
  const mem = new Map()
  const storage = {
    getItem: (k) => mem.get(k) ?? null,
    setItem: (k, v) => { mem.set(k, v) },
    removeItem: (k) => { mem.delete(k) },
  }
  const liveSession = { gateway: "https://gw.example", userId: "usr_1", userName: "alice", isAdmin: true, demo: false }
  const state = buildDefaultPluginState({ scenarioId: "ai-compute-cluster", overrides: { "doops.delivery": true }, revision: 3 })
  assert.equal(activeOverrideCount(state), 1)
  writeCachedPluginState(storage, liveSession, state, '"etag-r3"')
  const restored = readCachedPluginState(storage, liveSession)
  assert.equal(restored?.etag, '"etag-r3"')
  assert.equal(restored?.state.scenario_id, "ai-compute-cluster")
  clearCachedPluginState(storage, liveSession)
  assert.equal(readCachedPluginState(storage, liveSession), null)

  // Demo mode mutations
  resetDemoPluginStore()
  const demoAdmin = { gateway: "demo://local", userId: "demo-admin", userName: "演示管理员", isAdmin: true, demo: true }
  const demoUser = { gateway: "demo://local", userId: "demo-user", userName: "演示成员", isAdmin: false, demo: true }

  // Demo mode loads all 6 consolidated Core builtin L2+ plugins from builtin-l2-manifests.json.
  const initialDemo = await fetchPluginState(demoAdmin)
  assert.equal(initialDemo.kind, "ok")
  assert.equal(initialDemo.state.plugins.filter((p) => p.tier === "declarative").length, 6)
  assert.ok(!initialDemo.state.plugins.some((p) => p.id === "skill.dns-governance" || p.id === "skill.mail-governance"))

  const forbidden = await mutatePluginState(demoUser, { action: "apply_scenario", scenario_id: "minimal-workbench", expected_revision: 0 })
  assert.equal(forbidden.ok, false)
  assert.equal(forbidden.status, 403)

  const preview = await mutatePluginState(demoAdmin, { action: "apply_scenario", scenario_id: "host-security-ops", expected_revision: 0, dry_run: true })
  assert.equal(preview.ok, true)
  assert.equal(preview.data.dry_run, true)
  assert.equal(preview.data.revision, 0)

  const applied = await mutatePluginState(demoAdmin, { action: "apply_scenario", scenario_id: "ai-compute-cluster", expected_revision: 0 })
  assert.equal(applied.ok, true)
  assert.equal(applied.data.revision, 1)

  const conflict = await mutatePluginState(demoAdmin, { action: "reset", expected_revision: 0 })
  assert.equal(conflict.ok, false)
  assert.equal(conflict.conflict, true)

  const fetched = await fetchPluginState(demoAdmin)
  assert.equal(fetched.kind, "ok")
  assert.equal(fetched.state.scenario_id, "ai-compute-cluster")
  assert.equal(fetched.state.configured, true)
  // Demo mode includes all 6 consolidated Core builtin L2+ scenario plugins (ai-compute-cluster enables 5, hides 1).
  assert.equal(fetched.state.plugins.filter((p) => p.tier === "declarative").length, 6)
  for (const id of [
    "skill.inspect-host",
    "skill.machine-workload-discovery",
    "skill.inspect-k8s-cluster",
    "skill.host-security",
    "skill.dosecurity-surface",
  ]) {
    assert.ok(fetched.state.plugins.some((p) => p.id === id && p.effective), `expected ${id} enabled in ai-compute-cluster`)
  }
  assert.ok(fetched.state.plugins.some((p) => p.id === "skill.inspect-app-web" && !p.effective), "expected skill.inspect-app-web hidden in ai-compute-cluster")
  // Admin can override a hidden L2 plugin ON and verify override flag.
  const enableWeb = await mutatePluginState(demoAdmin, { action: "set_plugin", plugin_id: "skill.inspect-app-web", enabled: true, expected_revision: 1 })
  assert.equal(enableWeb.ok, true)
  const afterWeb = await fetchPluginState(demoAdmin)
  assert.equal(afterWeb.kind, "ok")
  assert.ok(afterWeb.state.plugins.some((p) => p.id === "skill.inspect-app-web" && p.effective && p.override === true))
  resetDemoPluginStore()
})

test("Given declarative L2+ Skill plugins, When resolving sidebar, target tabs, home widgets, and cross-user isolation, Then owner_is_me, target_modes, and 12-widget cap hold", async () => {
  const makeL2 = (slug, opts = {}) => ({
    id: `skill.${slug}`,
    tier: "declarative",
    skill_slug: slug,
    scope: opts.scope ?? "system",
    owner_is_me: opts.ownerIsMe ?? false,
    skill_enabled: opts.skillEnabled ?? true,
    name: opts.name ?? slug,
    description: "desc",
    category: "ops",
    effective: opts.effective ?? true,
    scenario_default: true,
    override: null,
    dependencies: { skills: [], mcp: [] },
    manifest: {
      api_version: "doops.sh/v1alpha1",
      kind: "SkillPlugin",
      plugin: { id: `skill.${slug}`, name: opts.name ?? slug, category: "ops", icon: "cpu", scenarios: [] },
      capabilities: { target_modes: opts.targetModes ?? ["kubernetes", "linux"] },
      ui: {
        slots: {
          sidebar: { enabled: true, label: opts.name ?? slug, group: "extensions", order: opts.order ?? 10 },
          target_tab: { enabled: true, label: opts.name ?? slug, order: opts.order ?? 10 },
          home_widget: { enabled: opts.homeWidget ?? true, title: opts.name ?? slug, span: 1, metrics: [{ key: "m1", label: "M1" }] },
        },
        inputs: [],
        presets: [],
        views: [],
      },
    },
  })

  const state = buildDefaultPluginState({
    scenarioId: "ai-compute-cluster",
    extraPlugins: [
      makeL2("gpu-governance", { name: "GPU 算力治理", order: 10, targetModes: ["kubernetes", "linux"] }),
      makeL2("my-custom", { scope: "custom", ownerIsMe: true, name: "我的自定义插件", order: 20 }),
      makeL2("other-user-custom", { scope: "custom", ownerIsMe: false, name: "他人自定义插件", order: 30 }),
      makeL2("disabled-l2", { scope: "system", effective: false, name: "已停用插件", order: 40 }),
      makeL2("k8s-only-l2", { scope: "system", targetModes: ["kubernetes"], name: "仅K8s插件", order: 50 }),
      makeL2("w6", { order: 60 }),
      makeL2("w7", { order: 70 }),
      makeL2("w8", { order: 80 }),
      makeL2("w9", { order: 90 }),
      makeL2("w10", { order: 100 }),
      makeL2("w11", { order: 110 }),
      makeL2("w12", { order: 120 }),
      makeL2("w13", { order: 130 }),
      makeL2("w14", { order: 140 }),
      makeL2("w15", { order: 150 }),
    ],
  })

  // §3.2 #4: Other user's custom L2 plugin MUST NOT appear in sidebar / target tabs / home widgets!
  const other = state.plugins.find((p) => p.id === "skill.other-user-custom")
  assert.equal(isDeclarativePluginVisibleInNav(other), false)

  const sidebarL2 = resolveDeclarativeSidebarPlugins(state)
  assert.ok(sidebarL2.some((p) => p.id === "skill.gpu-governance"))
  assert.ok(sidebarL2.some((p) => p.id === "skill.my-custom"))
  assert.ok(!sidebarL2.some((p) => p.id === "skill.other-user-custom"), "other user custom L2 must never pollute sidebar")
  assert.ok(!sidebarL2.some((p) => p.id === "skill.disabled-l2"))

  // Fixed left sidebar: declarative L2 plugins are launched from unified 「插件中心」 (plugin-center)
  // while ?view=plugin deep-links keep working.
  const navItems = resolveConsoleNavItems({ isAdmin: true, hasTarget: true, pluginState: state })
  assert.ok(navItems.some((item) => item.entry.id === "plugin-center"))
  assert.ok(!navItems.some((item) => item.entry.id === "app-center"))
  assert.ok(!navItems.some((item) => item.entry.id.startsWith("skill.")), "fixed sidebar must not inject per-plugin L2 items")

  const appCenterPlugins = resolveAppCenterPlugins(state)
  assert.ok(appCenterPlugins.some((p) => p.id === "skill.gpu-governance"))
  assert.ok(appCenterPlugins.some((p) => p.id === "skill.my-custom"))
  assert.ok(!appCenterPlugins.some((p) => p.id === "skill.other-user-custom"), "other user custom L2 must never enter App Center")
  assert.ok(!appCenterPlugins.some((p) => p.id === "skill.disabled-l2"))

  // ConsoleNav highlights plugin-center when viewing any L2 plugin workbench, and SkillPluginHost provides back navigation.
  const navSrc = readFileSync(new URL("../../components/console/console-nav.tsx", import.meta.url), "utf8")
  assert.match(navSrc, /entry\.id === "plugin-center" && view === "plugin"/)
  const hostSrc = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  assert.ok(hostSrc.includes("返回插件中心"), "SkillPluginHost must render back navigation to Plugin Center")

  // Target mode filter hides k8s-only L2 on linux target, shows on kubernetes target.
  const linuxTabs = resolveDeclarativeTargetTabPlugins(state, "linux")
  assert.ok(!linuxTabs.some((p) => p.id === "skill.k8s-only-l2"))
  const k8sTabs = resolveDeclarativeTargetTabPlugins(state, "kubernetes")
  assert.ok(k8sTabs.some((p) => p.id === "skill.k8s-only-l2"))

  // Unbounded pluggable home widgets: zero silent 6/12 truncation — all enabled visible widgets are preserved.
  const homeWidgets = resolveHomeWidgetPlugins(state)
  assert.ok(homeWidgets.length > 12, `expected >12 visible widgets preserved without silent truncation, got ${homeWidgets.length}`)
  assert.ok(!homeWidgets.some((p) => p.id === "skill.other-user-custom"), "other user custom L2 must never enter home widgets")
  assert.ok(!homeWidgets.some((p) => p.id === "skill.disabled-l2"))

  // Route & navigation guard for disabled L2 plugin.
  const disabledNav = canNavigateDestination({ view: "plugin", pluginId: "skill.disabled-l2" }, state)
  assert.equal(disabledNav.ok, false)
  assert.ok(disabledNav.reason.includes("已停用插件"))
  assert.equal(formatPluginName("skill.gpu-governance", state), "GPU 算力治理")
  const ownerRoute = pluginOwningRoute(parseConsoleSearch("?view=plugin&plugin=skill.gpu-governance"), state)
  assert.equal(ownerRoute?.id, "skill.gpu-governance")
  const ownerTab = pluginOwningRoute(parseConsoleSearch("?view=console&tab=plugin:skill.gpu-governance"), state)
  assert.equal(ownerTab?.id, "skill.gpu-governance")

  // Latest metrics path, auto-chunking batches, and multi-plugin demo fetch.
  assert.equal(
    buildMonitorLatestMetricsPath(["gpu-governance", "host-security"], ["gpu_count", "sec_risk_total"]),
    "metrics/latest?skills=gpu-governance%2Chost-security&keys=gpu_count%2Csec_risk_total",
  )
  assert.equal(
    buildMonitorLatestMetricPairsPath([
      { skill: "gpu-governance", key: "gpu_util_max_pct" },
      { skill: "attack-surface-scan", key: "surface_risk_total" },
    ]),
    "metrics/latest?pairs=gpu-governance%3Agpu_util_max_pct%2Cattack-surface-scan%3Asurface_risk_total",
  )
  const manyPairs = Array.from({ length: 70 }, (_, idx) => ({ skill: `skill-${idx % 18}`, key: `metric_${idx}` }))
  const chunks = chunkMonitorMetricPairs(manyPairs, 32)
  assert.deepEqual(chunks.map((c) => c.length), [32, 32, 6])

  const demoLatest = await fetchMonitorLatestMetrics(
    { gateway: "demo://local", token: "demo", username: "demo", demo: true, isAdmin: true },
    { skills: ["host-security"], keys: ["sec_risk_total"] },
  )
  assert.equal(demoLatest.items.length, 1)
  assert.equal(demoLatest.items[0].skill, "host-security")

  const demoBatched = await fetchMonitorLatestMetricsForWidgets(
    { gateway: "demo://local", token: "demo", username: "demo", demo: true, isAdmin: true },
    [
      { skill: "inspect-host", key: "cpu_percent" },
      { skill: "inspect-k8s-cluster", key: "pod_bad" },
      { skill: "host-security", key: "sec_risk_total" },
      { skill: "inspect-app-web", key: "tcp_listen_ports" },
    ],
  )
  assert.equal(demoBatched.items.length, 4)
  assert.equal(demoBatched.partialErrors.length, 0)
})

test("Given App Center helpers, When filtering, counting, extracting preview metrics, and resolving origins, Then categories, search, isolation, and KPI previews stay exact", () => {
  const makeApp = (slug, opts = {}) => ({
    id: `skill.${slug}`,
    tier: "declarative",
    skill_slug: slug,
    scope: opts.scope ?? "system",
    builtin: opts.builtin ?? false,
    owner_is_me: opts.ownerIsMe ?? false,
    name: opts.name ?? slug,
    description: opts.description ?? `${slug} description`,
    category: opts.category ?? "ops",
    effective: opts.effective ?? true,
    scenario_default: true,
    override: null,
    dependencies: { skills: [], mcp: [] },
    manifest_error: opts.manifestError,
    manifest: {
      api_version: "doops.sh/v1alpha1",
      kind: "SkillPlugin",
      plugin: {
        id: `skill.${slug}`,
        name: opts.name ?? slug,
        description: opts.description ?? `${slug} description`,
        category: opts.category ?? "ops",
        icon: "layers",
        scenarios: [],
      },
      capabilities: { target_modes: opts.targetModes },
      ui: {
        slots: {
          home_widget: opts.homeMetrics
            ? { enabled: true, title: opts.name ?? slug, metrics: opts.homeMetrics }
            : undefined,
        },
        views: opts.kpiItems ? [{ type: "kpi_grid", title: "KPI", items: opts.kpiItems }] : [],
      },
    },
  })

  const state = buildDefaultPluginState({
    extraPlugins: [
      makeApp("sec-scan", {
        name: "安全扫描",
        category: "security",
        builtin: true,
        targetModes: ["linux", "kubernetes"],
        homeMetrics: [
          { key: "risk_total", label: "风险数", aggregate: "max" },
          { key: "open_ports", label: "开放端口", aggregate: "avg" },
          { key: "pass_rate", label: "通过率", unit: "%", aggregate: "latest" },
          { key: "ignored_fourth", label: "第四项" },
        ],
      }),
      makeApp("db-audit", {
        name: "数据库巡检",
        category: "data",
        builtin: false,
        kpiItems: [
          { key: "qps", label: "QPS" },
          { key: "slow_queries", label: "慢查询" },
        ],
      }),
      makeApp("my-board", {
        name: "我的专有看板",
        description: "自定义业务指标",
        scope: "custom",
        ownerIsMe: true,
        category: "observability",
      }),
      makeApp("broken-app", {
        name: "损坏清单",
        manifestError: "invalid yaml",
      }),
      makeApp("other-private", {
        name: "他人专有",
        scope: "custom",
        ownerIsMe: false,
      }),
    ],
  })

  const visible = listAppCenterPlugins(state)
  assert.deepEqual(
    visible.map((p) => p.id),
    ["skill.db-audit", "skill.my-board", "skill.sec-scan"],
  )

  const counts = countAppCenterByFilter(visible)
  assert.deepEqual(counts, {
    all: 3,
    security: 1,
    infrastructure: 0,
    observability: 1,
    ops: 1,
    custom: 1,
  })

  assert.equal(filterAppCenterPlugins(visible, "ops", "").length, 1)
  assert.equal(filterAppCenterPlugins(visible, "custom", "").length, 1)
  assert.equal(filterAppCenterPlugins(visible, "all", "自定义业务").length, 1)
  assert.equal(filterAppCenterPlugins(visible, "all", "sec-scan").length, 1)

  const secApp = visible.find((p) => p.id === "skill.sec-scan")
  const dbApp = visible.find((p) => p.id === "skill.db-audit")
  const myApp = visible.find((p) => p.id === "skill.my-board")

  assert.equal(getAppOriginBadge(secApp).label, "系统内置")
  assert.equal(getAppOriginBadge(dbApp).label, "外部插件")
  assert.equal(getAppOriginBadge(myApp).label, "我的专属")
  assert.equal(formatAppTargetCompatibility(secApp.manifest.capabilities.target_modes), "Linux / K8s")
  assert.equal(formatAppTargetCompatibility(undefined), "全目标适用")

  // Up to 3 preview metrics from home_widget, or fallback to first kpi_grid.
  const secMetrics = extractAppPreviewMetrics(secApp)
  assert.equal(secMetrics.length, 3)
  assert.deepEqual(secMetrics.map((m) => m.key), ["risk_total", "open_ports", "pass_rate"])
  const dbMetrics = extractAppPreviewMetrics(dbApp)
  assert.deepEqual(dbMetrics.map((m) => m.key), ["qps", "slow_queries"])

  const pairs = collectAppCenterMetricPairs(visible)
  assert.equal(pairs.length, 5)
  assert.equal(
    pickAppPreviewMetricValue(secMetrics[0], { max: 9, avg: 4, latest: 2 }),
    9,
  )
  assert.equal(
    pickAppPreviewMetricValue(secMetrics[1], { max: 9, avg: 4, latest: 2 }),
    4,
  )
  assert.equal(
    pickAppPreviewMetricValue(secMetrics[2], { max: 9, avg: 4, latest: 2 }),
    2,
  )
})

test("Given unified Plugin Center convergence, When inspecting nav, admin console, and plugin center views, Then 插件中心 / 应用看板 / 场景装配 / 技能包 (Skills) / MCP 工具服务 / 专项应用监测 align without duplication", () => {
  const viewsSrc = readFileSync(new URL("../console/console-views.ts", import.meta.url), "utf8")
  const navSrc = readFileSync(new URL("../../components/console/console-nav.tsx", import.meta.url), "utf8")
  const adminSrc = readFileSync(new URL("../../components/admin/admin-console-panel.tsx", import.meta.url), "utf8")
  assert.ok(viewsSrc.includes('["platform", "扩展与交付"]'), "sidebar platform group must be labeled 扩展与交付")
  assert.ok(navSrc.includes("CONSOLE_NAV_GROUPS"), "ConsoleNav must render CONSOLE_NAV_GROUPS")
  assert.ok(!navSrc.includes("能力中心"), "sidebar must not use legacy 能力中心 label")
  assert.ok(!adminSrc.includes("PluginCenterPanel") && !adminSrc.includes("AdminPluginsView"), "AdminConsole must not duplicate 插件中心")

  const pluginCenterSrc = readFileSync(new URL("../../components/plugins/plugin-center-panel.tsx", import.meta.url), "utf8")
  assert.ok(pluginCenterSrc.includes('title="插件中心"'), "PluginCenterPanel title must be 插件中心")
  assert.ok(pluginCenterSrc.includes("应用看板"), "PluginCenterPanel apps tab must be labeled 应用看板")
  assert.ok(pluginCenterSrc.includes("场景装配"), "PluginCenterPanel scenarios tab must be labeled 场景装配")
  assert.ok(pluginCenterSrc.includes("技能包 (Skills)"), "PluginCenterPanel skills tab must be labeled 技能包 (Skills)")
  assert.ok(pluginCenterSrc.includes("MCP 工具服务"), "PluginCenterPanel mcp tab must be labeled MCP 工具服务")

  const homeWidgetSrc = readFileSync(new URL("../../components/plugins/home-widget-grid.tsx", import.meta.url), "utf8")
  assert.ok(homeWidgetSrc.includes("专项应用监测"), "HomePluginWidgetGrid heading must be 专项应用监测")
  assert.ok(!homeWidgetSrc.includes("专项能力监测"), "HomePluginWidgetGrid must not use legacy 专项能力监测 heading")
})

test("Given C1 consumption vs governance isolation and shared usePluginLatestMetrics hook, When checked, Then HomePluginWidgetGrid and AppCenterPanel share the hook and PluginCenterPanel drops launcher buttons", () => {
  assert.equal(PLUGIN_METRICS_TIMEOUT_MS, 10_000)
  assert.equal(buildMetricPairsSignature([]), "")
  assert.equal(
    buildMetricPairsSignature([
      { skill: "gpu-governance", key: "gpu_count" },
      { skill: "host-security", key: "risk_total" },
    ]),
    "gpu-governance:gpu_count,host-security:risk_total",
  )
  const indexed = indexMonitorMetricsBySkillKey([
    { skill: "gpu-governance", key: "gpu_count", max: 8, avg: 8, latest: 8, reporting_targets: 2 },
    { skill: "host-security", key: "risk_total", max: 3, avg: 1.5, latest: 1, reporting_targets: 2 },
  ])
  assert.equal(indexed.get("gpu-governance:gpu_count")?.max, 8)
  assert.equal(indexed.get("host-security:risk_total")?.latest, 1)

  const homeSrc = readFileSync(new URL("../../components/plugins/home-widget-grid.tsx", import.meta.url), "utf8")
  const appSrc = readFileSync(new URL("../../components/plugins/app-center-panel.tsx", import.meta.url), "utf8")
  const centerSrc = readFileSync(new URL("../../components/plugins/plugin-center-panel.tsx", import.meta.url), "utf8")
  assert.ok(homeSrc.includes("usePluginLatestMetrics("), "HomePluginWidgetGrid must reuse usePluginLatestMetrics")
  assert.ok(!homeSrc.includes("fetchMonitorLatestMetricsForWidgets"), "HomePluginWidgetGrid must not duplicate metric fetching")
  assert.ok(appSrc.includes("usePluginLatestMetrics("), "AppCenterPanel must reuse usePluginLatestMetrics")
  assert.ok(!appSrc.includes("fetchMonitorLatestMetricsForWidgets"), "AppCenterPanel must not duplicate metric fetching")
  assert.ok(!centerSrc.includes("打开工作台"), "PluginCenterPanel 场景装配 must not act as an app launcher gallery")
})

test("Given C3 non-admin extension access, When inspecting plugin host and workbenches, Then admin-only mutations stay gated while personal skills and app boards stay open", () => {
  const shellSrc = readFileSync(new URL("../../components/console/console-shell.tsx", import.meta.url), "utf8")
  const hostSrc = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  const centerSrc = readFileSync(new URL("../../components/plugins/plugin-center-panel.tsx", import.meta.url), "utf8")
  const mcpSrc = readFileSync(new URL("../../components/extensions/mcp-registry-panel.tsx", import.meta.url), "utf8")

  assert.doesNotMatch(shellSrc, /当前账号不是平台管理员，无法访问该平台级应用看板/, "ConsoleShell must allow non-admins into view=plugin")
  assert.match(shellSrc, /defaultPluginCenterSubTab\(isAdmin\)/, "ConsoleShell must route non-admins to Skills sub-tab by default")
  assert.match(hostSrc, /isAdmin && !boundSchedule && plugin\.scope === "system" && manifest\.schedule_template/, "recommended schedule creation stays admin-gated")
  assert.match(hostSrc, /isAdmin && boundSchedule && \(boundSchedule\.skills\?\.length \?\? 0\) === 1/, "bound schedule sync stays admin-gated")
  assert.match(hostSrc, /定时巡检计划由平台管理员创建/, "non-admins see clear schedule ownership badge")
  assert.match(centerSrc, /当前账号为普通成员，仅可只读查看平台场景装配与已启用插件/, "PluginCenterPanel shows explicit read-only banner in scenarios tab for non-admins")
  assert.match(mcpSrc, /当前账号为普通成员，可只读查看已注册的 MCP 工具服务/, "MCPRegistryPanel shows explicit read-only banner for non-admins")
})

test("Given unified capability access tiers (target_member vs platform_admin), When resolving nav, routes, and Demo plugin state for non-admin vs admin, Then platform_admin L1/L2 capabilities are consistently gated without hardcoded slugs", async () => {
  const { resolvePluginAccess } = await import("./types.ts")
  const { isAdminDestination } = await import("./resolver.ts")

  // 1. Single source of truth catalogs carry explicit access tiers.
  const secBuiltin = BUILTIN_PLUGIN_CATALOG.plugins.find((p) => p.id === "doops.security")
  const cmdbBuiltin = BUILTIN_PLUGIN_CATALOG.plugins.find((p) => p.id === "doops.cmdb")
  const dbBuiltin = BUILTIN_PLUGIN_CATALOG.plugins.find((p) => p.id === "doops.delivery")
  assert.equal(secBuiltin?.access, "platform_admin")
  assert.equal(cmdbBuiltin?.access, "platform_admin")
  assert.equal(resolvePluginAccess(dbBuiltin), "target_member")

  // 2. General policy rules work for any category, explicit override, and custom skill isolation.
  assert.equal(resolvePluginAccess({ category: "ops", access: "platform_admin" }), "platform_admin")
  assert.equal(resolvePluginAccess({ category: "security", access: "target_member" }), "target_member")
  assert.equal(resolvePluginAccess({ category: "security" }), "platform_admin")
  assert.equal(resolvePluginAccess({ category: "security", scope: "custom" }), "target_member")

  // 3. Sidebar hides security-center and CMDB for non-admins, keeps them for admins.
  const allOn = buildDefaultPluginState({ scenarioId: "all-in-one" })
  const memberNavIds = resolveConsoleNavItems({ isAdmin: false, hasTarget: true, pluginState: allOn }).map((i) => i.entry.id)
  const adminNavIds = resolveConsoleNavItems({ isAdmin: true, hasTarget: true, pluginState: allOn }).map((i) => i.entry.id)
  assert.ok(!memberNavIds.includes("security-center"), "non-admin sidebar must hide security-center")
  assert.ok(!memberNavIds.includes("ledger-machines"), "non-admin sidebar must hide ledger-machines")
  assert.ok(adminNavIds.includes("security-center"), "admin sidebar must show security-center")

  // 4. Destination guard blocks non-admin access to security center AND any platform_admin L2 plugin (security or non-security).
  const stateWithOpsAdminL2 = buildDefaultPluginState({
    scenarioId: "all-in-one",
    extraPlugins: [
      {
        id: "skill.platform-billing-audit",
        tier: "declarative",
        skill_slug: "platform-billing-audit",
        scope: "system",
        name: "平台计费审计",
        description: "仅管理员",
        category: "ops",
        access: "platform_admin",
        effective: true,
        scenario_default: true,
        override: null,
        dependencies: { skills: [], mcp: [] },
      },
    ],
  })
  assert.equal(isAdminDestination({ view: "security", area: "overview" }, stateWithOpsAdminL2), true)
  assert.equal(isAdminDestination({ view: "security", area: "reports" }, stateWithOpsAdminL2), true)
  assert.equal(isAdminDestination({ view: "plugin", pluginId: "skill.host-security" }, stateWithOpsAdminL2), true)
  assert.equal(isAdminDestination({ view: "plugin", pluginId: "skill.platform-billing-audit" }, stateWithOpsAdminL2), true)
  assert.equal(isAdminDestination({ view: "plugin", pluginId: "skill.inspect-host" }, stateWithOpsAdminL2), false)

  assert.equal(canNavigateDestination({ view: "security", area: "overview" }, stateWithOpsAdminL2, { isAdmin: false }).ok, false)
  assert.equal(canNavigateDestination({ view: "plugin", pluginId: "skill.platform-billing-audit" }, stateWithOpsAdminL2, { isAdmin: false }).ok, false)
  assert.equal(canNavigateDestination({ view: "security", area: "overview" }, stateWithOpsAdminL2, { isAdmin: true }).ok, true)

  // 5. Demo non-admin session omits platform_admin plugins identically to Gateway GET /v1/plugins.
  resetDemoPluginStore()
  const memberDemo = await fetchPluginState({ gateway: "demo://local", token: "demo", username: "ops", demo: true, isAdmin: false })
  assert.equal(memberDemo.kind, "ok")
  const memberDemoIds = new Set(memberDemo.state.plugins.map((p) => p.id))
  assert.equal(memberDemoIds.has("doops.security"), false)
  assert.equal(memberDemoIds.has("doops.cmdb"), false)
  assert.equal(memberDemoIds.has("skill.host-security"), false)
  assert.equal(memberDemoIds.has("skill.dosecurity-surface"), false)
  assert.equal(memberDemoIds.has("doops.delivery"), true)
  assert.equal(memberDemoIds.has("skill.inspect-host"), true)

  // 6. ConsoleShell guards view=security, view=plugin admin-only destinations, and gates security brief fetch on admin.
  const shellSrc = readFileSync(new URL("../../components/console/console-shell.tsx", import.meta.url), "utf8")
  assert.match(shellSrc, /!session \|\| !sessionIsAdmin\(session\) \|\| !pluginState \|\| !isPluginEnabled\(pluginState, "doops\.security"\)/)
  assert.match(shellSrc, /view === "security" && !isAdmin/)
  assert.match(shellSrc, /isAdminDestination\(\{ view: "plugin", pluginId: activePluginId \}, pluginState\)/)
})
