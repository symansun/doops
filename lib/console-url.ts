import {
  ADMIN_TABS,
  CONSOLE_HOME,
  DEPLOY_SECTIONS,
  PLUGIN_TAB_PATTERN,
  TARGET_TABS,
  assetKinds,
  type AdminTab,
  type AgentOverviewSubTab,
  type AssetArea,
  type AutomationSubTab,
  type CatalogKind,
  type ConsoleView,
  type DatabaseCatalogSubTab,
  type DeploySection,
  type ExtensionArea,
  type ExtensionPage,
  type ImageCatalogSubTab,
  type ObservabilityArea,
  type ObservabilityPage,
  type PluginCenterSubTab,
  type ResourceMonitorSubTab,
  type SecurityArea,
  type SecurityPage,
  type SecuritySurfaceLens,
  type SituationSubTab,
  type TargetTab,
} from "./console-views.ts"
import type { AssetPage } from "@/components/asset-inventory"

export interface ConsoleRouteState {
  view: ConsoleView
  tab: TargetTab
  overviewSub?: AgentOverviewSubTab
  tasksSub?: AutomationSubTab
  tasksRunId?: string
  adminTab?: AdminTab
  assetPage: AssetPage
  observabilityPage: ObservabilityPage
  securityPage?: SecurityPage
  extensionPage: ExtensionPage
  deploySection: DeploySection
  catalogKind: CatalogKind
  catalogSub?: DatabaseCatalogSubTab
  imageCatalogSub?: ImageCatalogSubTab
  pluginId?: string
}

const VALID_VIEWS = new Set<ConsoleView>([
  CONSOLE_HOME,
  "console",
  "assets",
  "observability",
  "security",
  "extensions",
  "deploy",
  "admin",
  "catalog",
  "plugin",
])
const VALID_TABS = new Set<string>(TARGET_TABS)
const VALID_ADMIN_TABS = new Set<string>(ADMIN_TABS.map((item) => item.id))
export const DEFAULT_ADMIN_TAB: AdminTab = "instances"
const VALID_ASSET_AREAS = new Set<AssetArea>(["machines", "clusters", "systems"])
const VALID_OBSERVABILITY_AREAS = new Set<ObservabilityArea>(["situation", "monitor", "board"])
const VALID_SECURITY_AREAS = new Set<SecurityArea>(["overview", "surfaces", "findings", "vulnerabilities", "skills", "reports"])
const VALID_SECURITY_LENSES = new Set<SecuritySurfaceLens>(["web", "hosts", "systems", "defenses"])
const VALID_EXTENSION_AREAS = new Set<string>(["apps", "plugins"])
const VALID_PLUGIN_SUBS = new Set<PluginCenterSubTab>(["apps", "scenarios", "skills", "mcp"])
const VALID_MONITOR_SUBS = new Set<ResourceMonitorSubTab>(["fleet", "target"])
const VALID_SITUATION_SUBS = new Set<SituationSubTab>(["dashboard", "topology"])
const VALID_OVERVIEW_SUBS = new Set<AgentOverviewSubTab>(["summary"])
const VALID_AUTOMATION_SUBS = new Set<AutomationSubTab>(["schedules", "runs", "trends", "bg"])
const VALID_DEPLOY = new Set<DeploySection>(DEPLOY_SECTIONS.map((item) => item.id))
const VALID_CATALOG = new Set<string>(Object.keys(assetKinds))
const VALID_DB_CATALOG_SUBS = new Set<DatabaseCatalogSubTab>(["catalog", "compare"])
const VALID_IMAGE_CATALOG_SUBS = new Set<ImageCatalogSubTab>(["projects", "registries", "schedules", "manual"])
const SAFE_ID = /^[A-Za-z0-9._:-]{1,128}$/
const SAFE_TARGET_SEG = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/
const SAFE_PLUGIN_ID = /^(doops\.[a-z][a-z0-9-]{1,30}|skill\.[a-z0-9][a-z0-9-]{0,62})$/

function isSafeTargetKey(value: string): boolean {
  const parts = value.split("/")
  return parts.length === 2 && SAFE_TARGET_SEG.test(parts[0]) && SAFE_TARGET_SEG.test(parts[1])
}

export const DEFAULT_CONSOLE_ROUTE: ConsoleRouteState = {
  view: CONSOLE_HOME,
  tab: "overview",
  assetPage: { section: "machines" },
  observabilityPage: { section: "board" },
  extensionPage: { section: "plugins" },
  deploySection: "onboard",
  catalogKind: "database",
}

function parseObservabilityPage(params: URLSearchParams, area: ObservabilityArea): ObservabilityPage {
  if (area === "situation") {
    const rawSub = params.get("sub") as SituationSubTab | null
    const sub: SituationSubTab | undefined =
      rawSub && VALID_SITUATION_SUBS.has(rawSub) && rawSub !== "dashboard" ? rawSub : undefined
    const clusterId = params.get("cluster") ?? ""
    return {
      section: "situation",
      ...(sub ? { sub } : {}),
      ...(SAFE_ID.test(clusterId) ? { clusterId } : {}),
    }
  }
  if (area === "monitor") {
    const rawSub = params.get("sub") as ResourceMonitorSubTab | null
    const sub: ResourceMonitorSubTab = rawSub && VALID_MONITOR_SUBS.has(rawSub) ? rawSub : "fleet"
    const targetKey = params.get("target") ?? ""
    const clusterId = params.get("cluster") ?? ""
    return {
      section: "monitor",
      sub,
      ...(isSafeTargetKey(targetKey) ? { targetKey } : {}),
      ...(SAFE_ID.test(clusterId) ? { clusterId } : {}),
    }
  }
  const clusterId = params.get("cluster") ?? ""
  return SAFE_ID.test(clusterId) ? { section: "board", clusterId } : { section: "board" }
}

function parseExtensionPage(params: URLSearchParams, area: string, legacyAssetsRoute = false): ExtensionPage {
  if (area === "apps") {
    return { section: "plugins" }
  }
  const rawSub = params.get("sub") as PluginCenterSubTab | null
  const sub: PluginCenterSubTab | undefined =
    rawSub && VALID_PLUGIN_SUBS.has(rawSub)
      ? (rawSub === "apps" ? undefined : rawSub)
      : legacyAssetsRoute
        ? "scenarios"
        : undefined
  const slug = params.get("skill") ?? ""
  return {
    section: "plugins",
    ...(sub ? { sub } : {}),
    ...(sub === "skills" && SAFE_ID.test(slug) ? { slug } : {}),
  }
}

function parseAssetPage(params: URLSearchParams, area: AssetArea): AssetPage {
  if (area === "machines") {
    const machineId = params.get("machine") ?? ""
    return SAFE_ID.test(machineId) ? { section: "machines", machineId } : { section: "machines" }
  }
  if (area === "clusters") {
    return { section: "clusters", query: "", expanded: [] }
  }
  return { section: "systems" }
}

// Single-entry URL parser and legacy route normalizer (S5).
// All historical bookmarks (?view=assets&area=apps|plugins|skills|mcp|situation|monitor|inspection|board,
// ?view=skills, ?view=mcp, ?view=console&tab=assets|monitor) normalize once here into canonical domain views.
export function parseConsoleSearch(search: string): ConsoleRouteState {
  const params = new URLSearchParams(search)
  const rawView = params.get("view") ?? ""
  const rawArea = params.get("area") ?? ""
  const rawTab = params.get("tab")

  const rawSection = params.get("section") ?? ""
  const deploySectionRaw = rawSection as DeploySection
  const deploySection: DeploySection =
    deploySectionRaw && VALID_DEPLOY.has(deploySectionRaw) ? deploySectionRaw : "onboard"

  const rawKind = params.get("kind")
  const catalogKind: CatalogKind =
    rawKind && VALID_CATALOG.has(rawKind) && rawKind !== "k8s" ? (rawKind as CatalogKind) : "database"

  const rawPluginId = params.get("plugin") ?? ""
  const pluginId = SAFE_PLUGIN_ID.test(rawPluginId) ? rawPluginId : undefined

  let view: ConsoleView = VALID_VIEWS.has(rawView as ConsoleView) ? (rawView as ConsoleView) : CONSOLE_HOME
  let tab: TargetTab =
    rawTab && (VALID_TABS.has(rawTab) || PLUGIN_TAB_PATTERN.test(rawTab))
      ? (rawTab as TargetTab)
      : "overview"
  if (view === "deploy" && rawSection === "workload") {
    view = "console"
    tab = "ask"
  }
  let assetPage: AssetPage = { section: "machines" }
  let observabilityPage: ObservabilityPage = { section: "board" }
  let securityPage: SecurityPage | undefined
  let extensionPage: ExtensionPage = { section: "plugins" }
  let tasksSub: AutomationSubTab | undefined
  let tasksRunId: string | undefined

  // Legacy top-level ?view=skills / ?view=mcp shortcuts
  if (rawView === "skills") {
    view = "extensions"
    const slug = params.get("skill") ?? ""
    extensionPage = SAFE_ID.test(slug)
      ? { section: "plugins", sub: "skills", slug }
      : { section: "plugins", sub: "skills" }
  } else if (rawView === "mcp") {
    view = "extensions"
    extensionPage = { section: "plugins", sub: "mcp" }
  } else if (rawView === "catalog" && rawKind === "website") {
    view = "assets"
    assetPage = { section: "systems" }
  } else if (view === "console") {
    // Normalize legacy target tabs consolidated into Agent 概览, 文件库 and 机器资源.
    if (tab === "assets") {
      tab = "overview"
    } else if (tab === "kb") {
      tab = "files"
    } else if (tab === "monitor") {
      view = "observability"
      tab = "overview"
      const targetKey = params.get("target") ?? ""
      observabilityPage = {
        section: "monitor",
        sub: "target",
        ...(isSafeTargetKey(targetKey) ? { targetKey } : {}),
      }
    }
  } else if (view === "assets") {
    // Normalize legacy ?view=assets&area=... into canonical domain views.
    if (VALID_OBSERVABILITY_AREAS.has(rawArea as ObservabilityArea)) {
      view = "observability"
      observabilityPage = parseObservabilityPage(params, rawArea as ObservabilityArea)
    } else if (VALID_EXTENSION_AREAS.has(rawArea)) {
      view = "extensions"
      extensionPage = parseExtensionPage(params, rawArea, rawArea === "plugins" && !params.get("sub"))
    } else if (rawArea === "skills") {
      view = "extensions"
      const slug = params.get("skill") ?? ""
      extensionPage = SAFE_ID.test(slug)
        ? { section: "plugins", sub: "skills", slug }
        : { section: "plugins", sub: "skills" }
    } else if (rawArea === "mcp") {
      view = "extensions"
      extensionPage = { section: "plugins", sub: "mcp" }
    } else if (rawArea === "inspection") {
      view = "console"
      tab = "tasks"
      const runId = params.get("run") ?? ""
      if (SAFE_ID.test(runId)) {
        tasksRunId = runId
        tasksSub = "runs"
      }
    } else {
      const area: AssetArea = VALID_ASSET_AREAS.has(rawArea as AssetArea)
        ? (rawArea as AssetArea)
        : "machines"
      assetPage = parseAssetPage(params, area)
    }
  } else if (view === "observability") {
    const area: ObservabilityArea = VALID_OBSERVABILITY_AREAS.has(rawArea as ObservabilityArea)
      ? (rawArea as ObservabilityArea)
      : "board"
    observabilityPage = parseObservabilityPage(params, area)
  } else if (view === "security") {
    const normalizedArea = rawArea === "assets" ? "surfaces" : rawArea
    const area: SecurityArea = VALID_SECURITY_AREAS.has(normalizedArea as SecurityArea)
      ? (normalizedArea as SecurityArea)
      : "overview"
    const rawLens = params.get("lens") as SecuritySurfaceLens | null
    const lens: SecuritySurfaceLens | undefined =
      area === "surfaces" && rawLens && VALID_SECURITY_LENSES.has(rawLens) && rawLens !== "web"
        ? rawLens
        : undefined
    securityPage = lens ? { section: area, lens } : { section: area }
  } else if (view === "extensions") {
    const area = VALID_EXTENSION_AREAS.has(rawArea) ? rawArea : "plugins"
    extensionPage = parseExtensionPage(params, area)
  }

  const adminTab: AdminTab | undefined =
    view === "admin" && rawTab && VALID_ADMIN_TABS.has(rawTab)
      ? (rawTab as AdminTab)
      : undefined
  const rawOverviewSub = params.get("sub") as AgentOverviewSubTab | null
  const overviewSub: AgentOverviewSubTab | undefined =
    view === "console" && tab === "overview"
      ? (rawOverviewSub && VALID_OVERVIEW_SUBS.has(rawOverviewSub)
          ? rawOverviewSub
          : "summary")
      : undefined

  if (view === "console" && tab === "tasks" && !tasksRunId) {
    const rawTasksSub = params.get("sub") as AutomationSubTab | null
    const rawTasksRun = params.get("run") ?? ""
    if (SAFE_ID.test(rawTasksRun)) tasksRunId = rawTasksRun
    tasksSub =
      rawTasksSub && VALID_AUTOMATION_SUBS.has(rawTasksSub)
        ? rawTasksSub
        : tasksRunId
          ? "runs"
          : undefined
  }

  const rawCatalogSub = params.get("sub")
  const catalogSub: DatabaseCatalogSubTab | undefined =
    view === "catalog" &&
    catalogKind === "database" &&
    rawCatalogSub &&
    VALID_DB_CATALOG_SUBS.has(rawCatalogSub as DatabaseCatalogSubTab) &&
    rawCatalogSub !== "catalog"
      ? (rawCatalogSub as DatabaseCatalogSubTab)
      : undefined
  const imageCatalogSub: ImageCatalogSubTab | undefined =
    view === "catalog" &&
    catalogKind === "image" &&
    rawCatalogSub &&
    VALID_IMAGE_CATALOG_SUBS.has(rawCatalogSub as ImageCatalogSubTab) &&
    rawCatalogSub !== "projects"
      ? (rawCatalogSub as ImageCatalogSubTab)
      : undefined

  if (view === "plugin" && !pluginId) {
    return {
      view: CONSOLE_HOME,
      tab,
      assetPage,
      observabilityPage,
      extensionPage,
      deploySection,
      catalogKind,
    }
  }

  return {
    view,
    tab,
    ...(overviewSub && overviewSub !== "summary" ? { overviewSub } : {}),
    ...(tasksSub && tasksSub !== "schedules" ? { tasksSub } : {}),
    ...(tasksRunId ? { tasksRunId } : {}),
    ...(adminTab && adminTab !== DEFAULT_ADMIN_TAB ? { adminTab } : {}),
    assetPage,
    observabilityPage,
    ...(securityPage ? { securityPage } : {}),
    extensionPage,
    deploySection,
    catalogKind,
    ...(catalogSub ? { catalogSub } : {}),
    ...(imageCatalogSub ? { imageCatalogSub } : {}),
    ...(pluginId ? { pluginId } : {}),
  }
}

// Preserves runtime flags (`demo`, `role`) while serializing only non-sensitive UI view state.
export function buildConsoleSearch(currentSearch: string, state: ConsoleRouteState): string {
  const current = new URLSearchParams(currentSearch)
  const next = new URLSearchParams()

  const demo = current.get("demo")
  const role = current.get("role")
  if (demo !== null) next.set("demo", demo)
  if (role !== null) next.set("role", role)

  if (state.view === "console") {
    next.set("view", "console")
    if (state.tab !== "overview") next.set("tab", state.tab)
    if (state.tab === "overview" && state.overviewSub && state.overviewSub !== "summary") {
      next.set("sub", state.overviewSub)
    }
    if (state.tab === "tasks") {
      if (state.tasksSub && state.tasksSub !== "schedules") {
        next.set("sub", state.tasksSub)
      }
      if (state.tasksRunId) {
        next.set("run", state.tasksRunId)
      }
    }
  } else if (state.view === "catalog") {
    next.set("view", "catalog")
    next.set("kind", state.catalogKind)
    if (state.catalogKind === "database" && state.catalogSub === "compare") {
      next.set("sub", "compare")
    } else if (state.catalogKind === "image" && state.imageCatalogSub && state.imageCatalogSub !== "projects") {
      next.set("sub", state.imageCatalogSub)
    }
  } else if (state.view === "deploy") {
    next.set("view", "deploy")
    next.set("section", state.deploySection)
  } else if (state.view === "admin") {
    next.set("view", "admin")
    if (state.adminTab && state.adminTab !== DEFAULT_ADMIN_TAB) {
      next.set("tab", state.adminTab)
    }
  } else if (state.view === "plugin" && state.pluginId) {
    next.set("view", "plugin")
    next.set("plugin", state.pluginId)
  } else if (state.view === "assets") {
    next.set("view", "assets")
    next.set("area", state.assetPage.section)
    if (state.assetPage.section === "machines" && "machineId" in state.assetPage && state.assetPage.machineId) {
      next.set("machine", state.assetPage.machineId)
    }
  } else if (state.view === "observability") {
    next.set("view", "observability")
    next.set("area", state.observabilityPage.section)
    if (state.observabilityPage.section === "monitor") {
      if (state.observabilityPage.sub && state.observabilityPage.sub !== "fleet") {
        next.set("sub", state.observabilityPage.sub)
      }
      if (state.observabilityPage.targetKey) {
        next.set("target", state.observabilityPage.targetKey)
      }
      if (state.observabilityPage.clusterId) {
        next.set("cluster", state.observabilityPage.clusterId)
      }
    } else if (state.observabilityPage.section === "situation") {
      if (state.observabilityPage.sub && state.observabilityPage.sub !== "dashboard") {
        next.set("sub", state.observabilityPage.sub)
      }
      if (state.observabilityPage.clusterId) {
        next.set("cluster", state.observabilityPage.clusterId)
      }
    } else if (state.observabilityPage.section === "board" && state.observabilityPage.clusterId) {
      next.set("cluster", state.observabilityPage.clusterId)
    }
  } else if (state.view === "security") {
    next.set("view", "security")
    if (state.securityPage?.section && state.securityPage.section !== "overview") {
      next.set("area", state.securityPage.section)
    }
    if (
      state.securityPage?.section === "surfaces" &&
      state.securityPage.lens &&
      state.securityPage.lens !== "web"
    ) {
      next.set("lens", state.securityPage.lens)
    }
  } else if (state.view === "extensions") {
    next.set("view", "extensions")
    if (state.extensionPage.sub && state.extensionPage.sub !== "apps") {
      next.set("sub", state.extensionPage.sub)
    }
    if (state.extensionPage.sub === "skills" && state.extensionPage.slug) {
      next.set("skill", state.extensionPage.slug)
    }
  }

  const query = next.toString()
  return query ? `?${query}` : ""
}

export function parseAdminTab(search: string): AdminTab {
  const raw = new URLSearchParams(search).get("tab")
  return raw && VALID_ADMIN_TABS.has(raw) ? (raw as AdminTab) : DEFAULT_ADMIN_TAB
}

function isSafeAdminReturnHref(raw: string): boolean {
  return (
    Boolean(raw) &&
    raw.length <= 512 &&
    raw.startsWith("/console") &&
    !raw.startsWith("/console/admin") &&
    !raw.includes("\\") &&
    (raw.length === "/console".length || raw["/console".length] === "?")
  )
}

// 只保留运行时标记（demo、role）以及安全的返回来源路径（from），序列化管理页签状态。
export function buildAdminSearch(currentSearch: string, tab: AdminTab): string {
  const current = new URLSearchParams(currentSearch)
  const next = new URLSearchParams()

  const demo = current.get("demo")
  const role = current.get("role")
  const rawFrom = (current.get("from") ?? "").trim()
  if (demo !== null) next.set("demo", demo)
  if (role !== null) next.set("role", role)
  if (isSafeAdminReturnHref(rawFrom)) next.set("from", rawFrom)

  if (tab !== DEFAULT_ADMIN_TAB) next.set("tab", tab)

  const query = next.toString()
  return query ? `?${query}` : ""
}

export function buildAdminRedirectUrl(currentSearch: string, adminTab?: AdminTab, returnSearch?: string): string {
  const resolvedTab = adminTab ?? parseAdminTab(currentSearch)
  const adminQuery = buildAdminSearch(currentSearch, resolvedTab)
  if (!returnSearch) {
    return `/console/admin${adminQuery}`
  }
  const normalized = parseConsoleSearch(returnSearch)
  if (normalized.view === "admin") {
    return `/console/admin${adminQuery}`
  }
  const canonicalFromSearch = buildConsoleSearch(returnSearch, normalized)
  const fromPath = `/console${canonicalFromSearch}`
  if (fromPath === "/console") {
    return `/console/admin${adminQuery}`
  }
  const params = new URLSearchParams(adminQuery)
  params.set("from", fromPath)
  return `/console/admin?${params.toString()}`
}

export function parseAdminReturnHref(search: string): string {
  const params = new URLSearchParams(search)
  const rawFrom = (params.get("from") ?? "").trim()
  if (isSafeAdminReturnHref(rawFrom)) {
    return rawFrom
  }
  const next = new URLSearchParams()
  const demo = params.get("demo")
  const role = params.get("role")
  if (demo !== null) next.set("demo", demo)
  if (role !== null) next.set("role", role)
  const q = next.toString()
  return q ? `/console?${q}` : "/console"
}
