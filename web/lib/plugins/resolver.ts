import {
  ALL_CONSOLE_NAV_ENTRIES,
  CONSOLE_HOME,
  type AssetArea,
  type CatalogKind,
  type ConsoleNavEntry,
  type DeploySection,
  type ExtensionArea,
  type ObservabilityArea,
  type TargetTab,
} from "../console/console-views.ts"
import type { ConsoleRouteState } from "../console/console-url.ts"
import {
  BUILTIN_L2_MANIFESTS,
  BUILTIN_PLUGIN_CATALOG,
  DEFAULT_PLUGIN_SCENARIO_ID,
  resolvePluginAccess,
  type BuiltinPluginDefinition,
  type PluginOwnerRef,
  type PluginScenarioDefinition,
  type PluginStateResponse,
  type PluginView,
  type SkillPluginManifest,
  type SkillPluginTargetMode,
} from "./types.ts"

const PLUGIN_BY_ID = new Map<string, BuiltinPluginDefinition>(
  BUILTIN_PLUGIN_CATALOG.plugins.map((plugin) => [plugin.id, plugin]),
)

const BUILTIN_L2_BY_ID = new Map<string, SkillPluginManifest>(
  BUILTIN_L2_MANIFESTS.map((manifest) => [manifest.plugin.id, manifest]),
)

const PLUGIN_BY_NAV_ID = new Map<string, BuiltinPluginDefinition>()
const PLUGIN_BY_TARGET_TAB = new Map<string, BuiltinPluginDefinition>()
for (const plugin of BUILTIN_PLUGIN_CATALOG.plugins) {
  for (const navId of plugin.nav_ids) PLUGIN_BY_NAV_ID.set(navId, plugin)
  for (const tab of plugin.target_tabs) PLUGIN_BY_TARGET_TAB.set(tab, plugin)
}

const SCENARIO_BY_ID = new Map<string, PluginScenarioDefinition>(
  BUILTIN_PLUGIN_CATALOG.scenarios.map((scenario) => [scenario.id, scenario]),
)

const CORE_ID_SET = new Set<string>(BUILTIN_PLUGIN_CATALOG.core_ids)

export function findBuiltinPluginMeta(pluginId: string): BuiltinPluginDefinition | null {
  return PLUGIN_BY_ID.get(pluginId) ?? null
}

export function findScenarioMeta(scenarioId: string): PluginScenarioDefinition | null {
  return SCENARIO_BY_ID.get(scenarioId) ?? null
}

export function isCoreEntryId(id: string): boolean {
  return CORE_ID_SET.has(id)
}

export function findPluginView(
  state: PluginStateResponse | null | undefined,
  pluginId: string | undefined,
): PluginView | null {
  if (!state || !pluginId) return null
  return state.plugins.find((plugin) => plugin.id === pluginId) ?? null
}

export function formatPluginName(
  pluginId: string,
  state?: PluginStateResponse | null,
): string {
  const fromState = state?.plugins.find((p) => p.id === pluginId)
  if (fromState?.name) return fromState.name
  return PLUGIN_BY_ID.get(pluginId)?.name ?? pluginId
}

export function formatScenarioName(scenarioId: string): string {
  return SCENARIO_BY_ID.get(scenarioId)?.name ?? scenarioId
}

export function normalizeTargetMode(rawMode?: string): SkillPluginTargetMode | null {
  const value = (rawMode ?? "").trim().toLowerCase()
  if (!value) return null
  if (value === "k8s" || value === "kubernetes" || value.includes("kube")) return "kubernetes"
  if (value === "docker" || value.includes("container")) return "docker"
  if (value === "linux" || value === "host" || value === "standalone" || value === "ssh" || value === "vm") return "linux"
  return null
}

export function targetMatchesPluginModes(
  targetMode: string | undefined,
  modes?: SkillPluginTargetMode[],
): boolean {
  if (!modes || modes.length === 0) return true
  const normalized = normalizeTargetMode(targetMode)
  if (!normalized) return true
  return modes.includes(normalized)
}

// Declarative L2 plugins visible inside 「插件中心 → 应用看板」, preserving
// strict per-user isolation (system plugins + signed-in user's own custom plugins).
export function isDeclarativePluginVisibleInNav(plugin: PluginView): boolean {
  if (plugin.tier !== "declarative" || !plugin.effective || !plugin.manifest || Boolean(plugin.manifest_error)) {
    return false
  }
  return plugin.scope === "system" || plugin.owner_is_me === true
}

export function resolveAppCenterPlugins(
  state: PluginStateResponse | null | undefined,
): PluginView[] {
  if (!state) return []
  return state.plugins
    .filter((plugin) => isDeclarativePluginVisibleInNav(plugin))
    .sort((a, b) => {
      const orderA = a.manifest?.ui.slots.sidebar?.order ?? 100
      const orderB = b.manifest?.ui.slots.sidebar?.order ?? 100
      if (orderA !== orderB) return orderA - orderB
      return a.id.localeCompare(b.id)
    })
}

// Retained for backward-compatible manifest metadata inspection; declarative L2
// plugins are launched from 「插件中心」 rather than injected into the left sidebar.
export function resolveDeclarativeSidebarPlugins(
  state: PluginStateResponse | null | undefined,
): PluginView[] {
  if (!state) return []
  return state.plugins
    .filter((plugin) => isDeclarativePluginVisibleInNav(plugin) && Boolean(plugin.manifest?.ui.slots.sidebar?.enabled))
    .sort((a, b) => {
      const orderA = a.manifest?.ui.slots.sidebar?.order ?? 100
      const orderB = b.manifest?.ui.slots.sidebar?.order ?? 100
      if (orderA !== orderB) return orderA - orderB
      return a.id.localeCompare(b.id)
    })
}

export function resolveDeclarativeTargetTabPlugins(
  state: PluginStateResponse | null | undefined,
  targetMode?: string,
): PluginView[] {
  if (!state) return []
  return state.plugins
    .filter((plugin) => {
      if (!isDeclarativePluginVisibleInNav(plugin)) return false
      if (!plugin.manifest?.ui.slots.target_tab?.enabled) return false
      return targetMatchesPluginModes(targetMode, plugin.manifest.capabilities?.target_modes)
    })
    .sort((a, b) => {
      const orderA = a.manifest?.ui.slots.target_tab?.order ?? 100
      const orderB = b.manifest?.ui.slots.target_tab?.order ?? 100
      if (orderA !== orderB) return orderA - orderB
      return a.id.localeCompare(b.id)
    })
}

export function resolveHomeWidgetPlugins(
  state: PluginStateResponse | null | undefined,
): PluginView[] {
  if (!state) return []
  return state.plugins
    .filter((plugin) => isDeclarativePluginVisibleInNav(plugin) && Boolean(plugin.manifest?.ui.slots.home_widget?.enabled))
    .sort((a, b) => {
      const orderA = a.manifest?.ui.slots.sidebar?.order ?? 100
      const orderB = b.manifest?.ui.slots.sidebar?.order ?? 100
      if (orderA !== orderB) return orderA - orderB
      return a.id.localeCompare(b.id)
    })
}

export function buildDefaultPluginState(options: {
  supported?: boolean
  configured?: boolean
  scenarioId?: string
  overrides?: Record<string, boolean>
  revision?: number
  updatedBy?: string
  updatedAtMs?: number
  staleOverrides?: string[]
  extraPlugins?: PluginView[]
  isAdmin?: boolean
} = {}): PluginStateResponse {
  const scenarioId = SCENARIO_BY_ID.has(options.scenarioId ?? "")
    ? (options.scenarioId as string)
    : DEFAULT_PLUGIN_SCENARIO_ID
  const scenario = SCENARIO_BY_ID.get(scenarioId)!
  const defaultSet = new Set(scenario.defaults)
  const overrides = options.overrides ?? {}
  const includeAdminOnly = options.isAdmin !== false

  let customCount = 0
  const plugins: PluginView[] = []
  for (const plugin of BUILTIN_PLUGIN_CATALOG.plugins) {
    const scenarioDefault = defaultSet.has(plugin.id)
    const hasOverride = Object.prototype.hasOwnProperty.call(overrides, plugin.id)
    const effective = hasOverride ? Boolean(overrides[plugin.id]) : scenarioDefault
    const override = hasOverride ? Boolean(overrides[plugin.id]) : null
    if (hasOverride && effective !== scenarioDefault) customCount++
    const access = resolvePluginAccess(plugin)
    if (!includeAdminOnly && access === "platform_admin") continue
    plugins.push({
      id: plugin.id,
      tier: plugin.tier,
      name: plugin.name,
      description: plugin.description,
      category: plugin.category,
      access,
      nav_ids: [...plugin.nav_ids],
      target_tabs: [...plugin.target_tabs],
      requires_kubernetes: plugin.requires_kubernetes,
      effective,
      scenario_default: scenarioDefault,
      override,
      dependencies: {
        skills: plugin.required_skills.map((slug) => ({ slug, state: "ready" })),
        mcp: plugin.required_mcp.map((slug) => ({ slug, state: "ready" })),
      },
    })
  }

  if (options.extraPlugins?.length) {
    for (const extra of options.extraPlugins) {
      if (extra.override !== null && extra.override !== extra.scenario_default) {
        customCount++
      }
      const access = resolvePluginAccess(extra)
      if (!includeAdminOnly && access === "platform_admin") continue
      plugins.push({ ...extra, access })
    }
  }

  return {
    supported: options.supported ?? true,
    configured: options.configured ?? false,
    scenario_id: scenarioId,
    revision: options.revision ?? 0,
    customized: customCount > 0,
    updated_by: options.updatedBy ?? "",
    updated_at_ms: options.updatedAtMs ?? 0,
    scenarios: BUILTIN_PLUGIN_CATALOG.scenarios,
    plugins,
    stale_overrides: options.staleOverrides ?? [],
  }
}

export function isPluginEnabled(state: PluginStateResponse | null | undefined, pluginId: string): boolean {
  if (!state) return true
  const found = state.plugins.find((plugin) => plugin.id === pluginId)
  if (!found) {
    // Unknown declarative L2 plugin or admin-only L1 plugin omitted for non-admin callers is not enabled.
    if (pluginId.startsWith("skill.")) return false
    const builtin = PLUGIN_BY_ID.get(pluginId)
    if (builtin && resolvePluginAccess(builtin) === "platform_admin") return false
    return true
  }
  return found.effective
}

function toOwnerRef(plugin: BuiltinPluginDefinition | PluginView): PluginOwnerRef {
  return {
    id: plugin.id,
    name: plugin.name,
    description: plugin.description,
    tier: plugin.tier,
    access: resolvePluginAccess(plugin),
    scope: "scope" in plugin ? plugin.scope : undefined,
    skill_slug: "skill_slug" in plugin ? plugin.skill_slug : undefined,
    skill_enabled: "skill_enabled" in plugin ? plugin.skill_enabled : undefined,
  }
}

function resolvePluginOwnerById(
  pluginId: string,
  state?: PluginStateResponse | null,
): PluginOwnerRef | null {
  const fromState = findPluginView(state, pluginId)
  if (fromState) return toOwnerRef(fromState)
  const builtin = PLUGIN_BY_ID.get(pluginId)
  if (builtin) return toOwnerRef(builtin)
  const builtinL2 = BUILTIN_L2_BY_ID.get(pluginId)
  if (builtinL2) {
    return {
      id: builtinL2.plugin.id,
      name: builtinL2.plugin.name,
      description: builtinL2.plugin.description ?? "",
      tier: "declarative",
      access: resolvePluginAccess({ manifest: builtinL2, category: builtinL2.plugin.category }),
      scope: "system",
      skill_slug: pluginId.slice("skill.".length),
    }
  }
  if (pluginId.startsWith("skill.")) {
    return {
      id: pluginId,
      name: pluginId,
      description: "未找到该声明式 Skill 插件，或当前账号无权访问。",
      tier: "declarative",
      skill_slug: pluginId.slice("skill.".length),
    }
  }
  return null
}

export function pluginOwningNavEntry(navId: string): BuiltinPluginDefinition | null {
  return PLUGIN_BY_NAV_ID.get(navId) ?? null
}

export function pluginOwningTargetTab(
  tab: TargetTab,
  state?: PluginStateResponse | null,
): PluginOwnerRef | null {
  if (tab.startsWith("plugin:skill.")) {
    return resolvePluginOwnerById(tab.slice("plugin:".length), state)
  }
  const builtin = PLUGIN_BY_TARGET_TAB.get(tab)
  return builtin ? toOwnerRef(builtin) : null
}

export function pluginOwningAssetArea(area: AssetArea): PluginOwnerRef | null {
  switch (area) {
    case "clusters": {
      const p = PLUGIN_BY_ID.get("doops.k8s")
      return p ? toOwnerRef(p) : null
    }
    case "machines": {
      const p = PLUGIN_BY_ID.get("doops.cmdb")
      return p ? toOwnerRef(p) : null
    }
    case "systems": {
      const p = PLUGIN_BY_ID.get("doops.website")
      return p ? toOwnerRef(p) : null
    }
  }
}

export function pluginOwningObservabilityArea(area: ObservabilityArea): PluginOwnerRef | null {
  switch (area) {
    case "situation":
    case "monitor":
    case "board": {
      const p = PLUGIN_BY_ID.get("doops.inspection")
      return p ? toOwnerRef(p) : null
    }
  }
}

export function pluginOwningSecurityArea(): PluginOwnerRef | null {
  const p = PLUGIN_BY_ID.get("doops.security")
  return p ? toOwnerRef(p) : null
}

export function pluginOwningExtensionArea(_area: ExtensionArea): PluginOwnerRef | null {
  return null
}

export function pluginOwningCatalogKind(kind: CatalogKind): PluginOwnerRef | null {
  let id: string | null = null
  switch (kind) {
    case "database": id = "doops.cmdb"; break
    case "k8s": id = "doops.k8s"; break
    case "image": id = "doops.image"; break
    case "repository": id = "doops.delivery"; break
    case "credentials": return null
  }
  const p = id ? PLUGIN_BY_ID.get(id) : null
  return p ? toOwnerRef(p) : null
}

export function pluginOwningDeploySection(section: DeploySection): PluginOwnerRef | null {
  switch (section) {
    case "cicd": {
      const p = PLUGIN_BY_ID.get("doops.delivery")
      return p ? toOwnerRef(p) : null
    }
    case "onboard":
    case "upgrade":
      return null
  }
}

export function pluginOwningDestination(
  dest: ConsoleNavEntry["destination"],
  state?: PluginStateResponse | null,
): PluginOwnerRef | null {
  switch (dest.view) {
    case CONSOLE_HOME:
    case "admin":
      return null
    case "console":
      return pluginOwningTargetTab(dest.tab, state)
    case "assets":
      return pluginOwningAssetArea(dest.area)
    case "observability":
      return pluginOwningObservabilityArea(dest.area)
    case "security":
      return pluginOwningSecurityArea()
    case "extensions":
      return pluginOwningExtensionArea(dest.area)
    case "catalog":
      return pluginOwningCatalogKind(dest.kind)
    case "deploy":
      return pluginOwningDeploySection(dest.section)
    case "plugin":
      return resolvePluginOwnerById(dest.pluginId, state)
  }
}

export function pluginOwningRoute(
  route: ConsoleRouteState,
  state?: PluginStateResponse | null,
): PluginOwnerRef | null {
  switch (route.view) {
    case CONSOLE_HOME:
    case "admin":
      return null
    case "console":
      return pluginOwningTargetTab(route.tab, state)
    case "assets":
      return pluginOwningAssetArea(route.assetPage.section)
    case "observability":
      return pluginOwningObservabilityArea(route.observabilityPage.section)
    case "security":
      return pluginOwningSecurityArea()
    case "extensions":
      return pluginOwningExtensionArea(route.extensionPage.section)
    case "catalog":
      return pluginOwningCatalogKind(route.catalogKind)
    case "deploy":
      return pluginOwningDeploySection(route.deploySection)
    case "plugin":
      return route.pluginId ? resolvePluginOwnerById(route.pluginId, state) : null
  }
}

export interface ResolvedNavItem {
  entry: ConsoleNavEntry
  pluginId: string | null
  icon?: string
  disabled: boolean
  disabledReason?: string
}

export interface ResolveNavOptions {
  isAdmin: boolean
  hasTarget: boolean
  kubernetesAvailable?: boolean
  pluginState?: PluginStateResponse | null
  // When false (cold boot with no cache yet), only Core entries are returned so
  // the sidebar can show clean placeholders without flashing full-to-narrow.
  pluginsReady?: boolean
}

export function resolveConsoleNavItems({
  isAdmin,
  hasTarget,
  kubernetesAvailable,
  pluginState,
  pluginsReady = true,
}: ResolveNavOptions): ResolvedNavItem[] {
  const items: ResolvedNavItem[] = []
  for (const entry of ALL_CONSOLE_NAV_ENTRIES) {
    if (entry.admin && !isAdmin) continue
    const owner = pluginOwningNavEntry(entry.id)
    if (owner) {
      if (!isAdmin && resolvePluginAccess(owner) === "platform_admin") continue
      if (!pluginsReady) continue
      if (pluginState && !isPluginEnabled(pluginState, owner.id)) continue
    }
    let disabled = false
    let disabledReason: string | undefined
    if (entry.needsTarget && !hasTarget) {
      disabled = true
      disabledReason = "请先选择在线 Agent"
    }
    items.push({
      entry,
      pluginId: owner?.id ?? null,
      disabled,
      disabledReason,
    })
  }

  // Declarative L2 plugins are no longer injected into the fixed left sidebar;
  // users browse and launch all enabled L2 apps from Core Shell 「插件中心」 (plugin-center).
  return items
}

export type NavigationCheckResult =
  | { ok: true }
  | { ok: false; reason: string; pluginId?: string }

// Unified cross-page navigation guard used by AssetInventory, ResourceCatalog,
// AutomationPanel, and Dashboard widgets so jumps into disabled plugins fail
// gracefully with a clear disabled reason instead of landing on dead views.
export function isAdminDestination(
  dest: ConsoleNavEntry["destination"],
  pluginState?: PluginStateResponse | null,
): boolean {
  if (dest.view === "admin" || dest.view === "security") return true
  if (dest.view === "deploy" && (dest.section === "upgrade" || dest.section === "onboard")) {
    return true
  }
  const owner = pluginOwningDestination(dest, pluginState)
  if (owner?.access === "platform_admin") {
    return true
  }
  return ALL_CONSOLE_NAV_ENTRIES.some((entry) => {
    if (!entry.admin) return false
    const d = entry.destination
    if (d.view !== dest.view) return false
    switch (d.view) {
      case "assets":
        return dest.view === "assets" && d.area === dest.area
      case "observability":
        return dest.view === "observability" && d.area === dest.area
      case "extensions":
        return dest.view === "extensions" && d.area === dest.area
      case "deploy":
        return dest.view === "deploy" && d.section === dest.section
      case "console":
        return dest.view === "console" && d.tab === dest.tab
      case "catalog":
        return dest.view === "catalog" && d.kind === dest.kind
      default:
        return true
    }
  })
}

export function canNavigateDestination(
  dest: ConsoleNavEntry["destination"],
  pluginState: PluginStateResponse | null | undefined,
  options: { kubernetesAvailable?: boolean; isAdmin?: boolean; targetMode?: string } = {},
): NavigationCheckResult {
  if (options.isAdmin === false && isAdminDestination(dest, pluginState)) {
    return {
      ok: false,
      reason: dest.view === "admin" ? "仅平台管理员可访问平台管理" : "仅平台管理员可访问该页面",
    }
  }
  const owner = pluginOwningDestination(dest, pluginState)
  if (owner && pluginState && !isPluginEnabled(pluginState, owner.id)) {
    return {
      ok: false,
      reason: `「${owner.name}」插件当前已停用`,
      pluginId: owner.id,
    }
  }
  if (owner?.tier === "declarative" && pluginState && dest.view === "console") {
    const view = findPluginView(pluginState, owner.id)
    if (view?.manifest && !targetMatchesPluginModes(options.targetMode, view.manifest.capabilities?.target_modes)) {
      return {
        ok: false,
        reason: `当前目标运行模式不支持「${owner.name}」插件`,
        pluginId: owner.id,
      }
    }
  }
  if (options.kubernetesAvailable === false) {
    if (dest.view === "console" && dest.tab === "k8s") {
      return { ok: false, reason: "当前目标不支持 Kubernetes", pluginId: owner?.id }
    }
  }
  return { ok: true }
}

export function activeOverrideCount(state: PluginStateResponse | null | undefined): number {
  if (!state) return 0
  return state.plugins.filter((plugin) => plugin.override !== null && plugin.override !== plugin.scenario_default).length
}
