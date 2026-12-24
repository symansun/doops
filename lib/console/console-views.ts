// Single source of sidebar entries: tools open directly; the header selects the target.

export const CONSOLE_HOME = "home"
export type ConsoleView = typeof CONSOLE_HOME | "console" | "assets" | "observability" | "security" | "extensions" | "deploy" | "admin" | "catalog" | "plugin"

// Per-target tools. The list is the single source for their order and labels.
export const TARGET_TABS = [
  "overview",
  "ask",
  "terminal",
  "tasks",
  "website",
  "k8s",
  "image",
  "files",
  "assets",
  "monitor",
  "credentials",
  "audit",
  "kb",
] as const
export type StaticTargetTab = (typeof TARGET_TABS)[number]
export type DeclarativePluginTab = `plugin:skill.${string}`
export type TargetTab = StaticTargetTab | DeclarativePluginTab

export const PLUGIN_TAB_PATTERN = /^plugin:skill\.[a-z0-9][a-z0-9-]{0,62}$/

export type PluginCenterSubTab = "apps" | "scenarios" | "skills" | "mcp"

export function defaultPluginCenterSubTab(isAdmin: boolean): PluginCenterSubTab {
  return isAdmin ? "scenarios" : "skills"
}
export type ResourceMonitorSubTab = "fleet" | "target"
export type PlatformMonitorTab = "overview" | "agents" | "usage" | "operations"
export type SituationSubTab = "dashboard" | "topology"
export type AgentOverviewSubTab = "summary"
export type AutomationSubTab = "schedules" | "runs" | "trends" | "bg"
export type ImageCatalogSubTab = "projects" | "registries" | "schedules" | "manual"

// Top-level domain areas (S2 split):
// - AssetArea ("assets" view): CMDB asset registration ledger ONLY (machines | clusters | systems)
// - ObservabilityArea ("observability" view): 业务态势 (situation), 机器资源 (monitor), Agent 连接与用量 (board)
// - ExtensionArea ("extensions" view): 统一插件中心 (plugins -> apps | scenarios | skills | mcp)
export type AssetArea = "machines" | "clusters" | "systems"
export type ObservabilityArea = "situation" | "monitor" | "board"
export type SecurityArea = "overview" | "surfaces" | "findings" | "vulnerabilities" | "skills" | "reports"
export type SecuritySurfaceLens = "web" | "hosts" | "systems" | "defenses"
export type ExtensionArea = "plugins"

export interface SecurityPage {
  section: SecurityArea
  lens?: SecuritySurfaceLens
}

export type ObservabilityPage =
  | { section: "situation"; sub?: SituationSubTab; clusterId?: string }
  | { section: "monitor"; sub?: ResourceMonitorSubTab; targetKey?: string; clusterId?: string }
  | { section: "board"; tab?: PlatformMonitorTab; clusterId?: string }

export type ExtensionPage =
  | { section: "plugins"; sub?: PluginCenterSubTab; slug?: string }

export const ASSET_LEDGER_SECTIONS: { id: AssetArea; label: string }[] = [
  { id: "machines", label: "机器资产" },
  { id: "clusters", label: "集群资产" },
  { id: "systems", label: "业务系统" },
]
export type DeploySection = "upgrade" | "onboard" | "cicd"

// needsTarget entries stay disabled until a target is selected.
export const DEPLOY_SECTIONS: { id: DeploySection; label: string; needsTarget: boolean }[] = [
  { id: "upgrade", label: "升级 Agent", needsTarget: true },
  { id: "onboard", label: "首次接入", needsTarget: false },
  { id: "cicd", label: "CI/CD 接入", needsTarget: false },
]

// Machines are not here on purpose: the machine ledger is their only entry, so a
// machine is registered once instead of in a personal list and a platform table.
export const assetKinds = { database: "数据库", k8s: "Kubernetes", image: "镜像", repository: "代码仓库", credentials: "凭据" } as const
export type CatalogKind = keyof typeof assetKinds

export type AdminTab =
  | "instances"
  | "scope"
  | "onboard"
  | "upgrade"
  | "users"
  | "grants"
  | "k8s-rbac"
  | "tokens"
  | "model-policy"
  | "sensitive"
  | "config"
  | "proxy"
  | "webhooks"
  | "audit"

export type AdminTabGroupId = "agents" | "access" | "policy" | "integrations"

export interface AdminTabDefinition {
  id: AdminTab
  label: string
  group: AdminTabGroupId
}

export const ADMIN_TAB_GROUPS: readonly (readonly [AdminTabGroupId, string])[] = [
  ["agents", "Agent 与节点"],
  ["access", "成员与访问"],
  ["policy", "策略与能力"],
  ["integrations", "集成与合规"],
] as const

export const ADMIN_TABS: AdminTabDefinition[] = [
  { id: "instances", label: "Agent 实例", group: "agents" },
  { id: "scope", label: "Agent 资产范围", group: "agents" },
  { id: "onboard", label: "首次接入", group: "agents" },
  { id: "upgrade", label: "版本升级", group: "agents" },
  { id: "users", label: "用户", group: "access" },
  { id: "grants", label: "权限", group: "access" },
  { id: "k8s-rbac", label: "K8s 权限", group: "access" },
  { id: "tokens", label: "令牌", group: "access" },
  { id: "model-policy", label: "模型策略", group: "policy" },
  { id: "sensitive", label: "敏感词", group: "policy" },
  { id: "config", label: "文件下发", group: "policy" },
  { id: "proxy", label: "代理路由", group: "integrations" },
  { id: "webhooks", label: "出站 Webhook", group: "integrations" },
  { id: "audit", label: "全局审计", group: "integrations" },
]

export interface ConsoleNavEntry {
  id: string
  label: string
  admin?: boolean
  needsTarget?: boolean
  destination:
    | { view: typeof CONSOLE_HOME }
    | { view: "console"; tab: TargetTab }
    | { view: "assets"; area: AssetArea }
    | { view: "observability"; area: ObservabilityArea; monitorSub?: ResourceMonitorSubTab; situationSub?: SituationSubTab; targetKey?: string }
    | { view: "security"; area?: SecurityArea }
    | { view: "extensions"; area: ExtensionArea; sub?: PluginCenterSubTab; slug?: string }
    | { view: "deploy"; section: DeploySection }
    | { view: "catalog"; kind: CatalogKind; sub?: ImageCatalogSubTab }
    | { view: "plugin"; pluginId: string }
    | { view: "admin" }
}

const NAV: ConsoleNavEntry[] = [
  { id: "home", label: "首页", destination: { view: CONSOLE_HOME } },
  { id: "overview", label: "Agent 概览", destination: { view: "console", tab: "overview" } },
  { id: "ask", label: "AI 助手", destination: { view: "console", tab: "ask" } },
  { id: "terminal", label: "终端", destination: { view: "console", tab: "terminal" } },
  { id: "tasks", label: "自动化", destination: { view: "console", tab: "tasks" } },
  { id: "files", label: "文件库", destination: { view: "console", tab: "files" } },
  { id: "audit", label: "审计记录", destination: { view: "console", tab: "audit" } },

  // Unified CMDB asset registration (资产登记).
  { id: "ledger-machines", label: "机器资产", admin: true, destination: { view: "assets", area: "machines" } },
  { id: "k8s", label: "集群资产", admin: true, destination: { view: "assets", area: "clusters" } },
  { id: "ledger-systems", label: "业务系统", destination: { view: "assets", area: "systems" } },
  ...Object.entries(assetKinds)
    .filter(([kind]) => kind !== "k8s")
    .map(([kind, label]): ConsoleNavEntry => ({
      id: kind, label, destination: { view: "catalog", kind: kind as CatalogKind },
    })),

  // Unified observability & DoSecurity center (监控中心).
  { id: "situational-awareness", label: "业务态势", admin: true, destination: { view: "observability", area: "situation" } },
  { id: "resource-monitor", label: "机器资源", destination: { view: "observability", area: "monitor" } },
  { id: "security-center", label: "安全中心", admin: true, destination: { view: "security", area: "overview" } },
  { id: "platform-monitor", label: "Agent 连接与用量", admin: true, destination: { view: "observability", area: "board" } },

  // Unified plugin center + CI/CD & platform governance (扩展与交付).
  { id: "plugin-center", label: "插件中心", destination: { view: "extensions", area: "plugins" } },
  { id: "deploy-cicd", label: "CI/CD 接入", destination: { view: "deploy", section: "cicd" } },
  { id: "platform-admin", label: "平台管理", admin: true, destination: { view: "admin" } },
]

// Labels for legacy target tabs that were consolidated into Agent 概览 and 机器资源.
const LEGACY_TARGET_TAB_LABELS: Partial<Record<StaticTargetTab, string>> = {
  assets: "资源清单",
  monitor: "机器资源",
  website: "站点运维",
  kb: "文件库",
}

export type ConsoleNavGroupId = "console" | "observability" | "ledger" | "catalog" | "platform"

// 5 balanced sidebar groups; "home" is pinned above groups with no orphan heading.
export const CONSOLE_NAV_GROUPS: readonly (readonly [ConsoleNavGroupId, string])[] = [
  ["console", "运维工作台"],
  ["observability", "监控中心"],
  ["ledger", "资产台账"],
  ["catalog", "资源与凭据"],
  ["platform", "扩展与交付"],
] as const

export function consoleNavGroupOf(entry: ConsoleNavEntry): ConsoleNavGroupId | null {
  switch (entry.destination.view) {
    case CONSOLE_HOME:
      return null
    case "console":
      return "console"
    case "observability":
    case "security":
      return "observability"
    case "assets":
      return "ledger"
    case "catalog":
      return "catalog"
    case "extensions":
    case "plugin":
    case "deploy":
    case "admin":
      return "platform"
  }
}

// Complete unfiltered list exposed to lib/plugins/resolver.ts and label lookups.
export const ALL_CONSOLE_NAV_ENTRIES: readonly ConsoleNavEntry[] = NAV

// Backward-compatible all-in-one entry filter. Plugin-aware callers should use
// resolveConsoleNavItems from lib/plugins/resolver.ts.
// The admin entries only decide what is shown; the Gateway still checks every
// admin request.
export function consoleNavEntries(isAdmin: boolean, _kubernetesAvailable?: boolean): ConsoleNavEntry[] {
  return NAV.filter(entry => !entry.admin || isAdmin)
}

// Always looks up labels against the complete catalog (never a plugin-filtered
// subset) and falls back cleanly for declarative plugin tabs.
export function targetTabLabel(tab: TargetTab): string {
  if (Object.prototype.hasOwnProperty.call(assetKinds, tab)) return assetKinds[tab as CatalogKind]
  const found = NAV.find(entry => entry.destination.view === "console" && entry.destination.tab === tab)
  if (found) return found.label
  const legacy = LEGACY_TARGET_TAB_LABELS[tab as StaticTargetTab]
  if (legacy) return legacy
  if (tab.startsWith("plugin:")) return tab.slice("plugin:".length)
  return tab
}

// Where "打开凭据" leads from the AI assistant and the release page. DoAgent
// models come from modelProvider credentials (platform shared/dedicated or
// user-provided personal BYOK), so both admins and ordinary users land on the
// console's credentials tab, never the admin config center.
export function credentialsDestination(_isAdmin: boolean): { view: "console"; tab: "credentials" } {
  return { view: "console", tab: "credentials" }
}

// 没有可用目标时的空状态文案。
// /v1/targets 对普通用户已按授权过滤，Web 分不清「没有授权」和「已授权但 Agent 都不在线」，
// 所以普通用户的文案同时说明两种可能；部署 Agent 的引导只对管理员有意义。
export interface EmptyTargetsCopy {
  title: string
  description: string
  showDeployAgent: boolean
  contactTitle: string
  contactHint: string
}

const ADMIN_COPY: EmptyTargetsCopy = {
  title: "暂无在线 Agent 目标",
  description: "首次接入时，请按部署指南将 Agent 连接到网关。已有 Agent 的话，请确认连接状态后刷新。",
  showDeployAgent: true,
  contactTitle: "联系管理员",
  contactHint: "把要接入的机器名称发给平台管理员。",
}

const USER_COPY: EmptyTargetsCopy = {
  title: "暂无可用 Agent 目标",
  description: "可能尚未获得目标授权，也可能已授权的 Agent 目前都不在线。",
  showDeployAgent: false,
  contactTitle: "联系平台管理员",
  contactHint: "请将用户名和目标实例名告诉平台管理员。授权生效且 Agent 上线后，点击「刷新」即可选择。",
}

export function emptyTargetsCopy(isAdmin: boolean): EmptyTargetsCopy {
  return isAdmin ? ADMIN_COPY : USER_COPY
}

export interface TargetSwitcherEmptyCopy {
  label: string
  hint: string
}

// isAdmin 未传入时（调用方没有会话信息）用对两种角色都成立的说法，不给部署引导。
export function targetSwitcherEmptyCopy(isAdmin?: boolean): TargetSwitcherEmptyCopy {
  if (isAdmin === true) return { label: "暂无在线 Agent 目标", hint: "还没有在线的 Agent，部署或接入后点刷新" }
  if (isAdmin === false) return { label: "暂无可用 Agent 目标", hint: `${USER_COPY.description}请联系平台管理员确认授权。` }
  return { label: "暂无可用 Agent 目标", hint: "没有在线且你有权使用的 Agent 目标，点刷新重新查询" }
}
