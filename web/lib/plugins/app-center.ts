import type { MonitorLatestMetricItem, MonitorLatestMetricPair } from "../monitor/monitor-metrics.ts"
import { resolveAppCenterPlugins } from "./resolver.ts"
import type {
  PluginStateResponse,
  PluginView,
  SkillPluginTargetMode,
  SkillPluginWidgetAggregate,
} from "./types.ts"

export type AppCenterFilterId =
  | "all"
  | "security"
  | "infrastructure"
  | "observability"
  | "ops"
  | "custom"

export interface AppCenterFilterOption {
  id: AppCenterFilterId
  label: string
}

export const APP_CENTER_FILTERS: readonly AppCenterFilterOption[] = [
  { id: "all", label: "全部" },
  { id: "security", label: "安全运维" },
  { id: "infrastructure", label: "基础设施" },
  { id: "observability", label: "可观测" },
  { id: "ops", label: "运维自动化" },
  { id: "custom", label: "我的专属" },
]

export const APP_CENTER_MAX_CARD_METRICS = 3

export interface AppPreviewMetricSpec {
  key: string
  label: string
  unit?: string
  aggregate: SkillPluginWidgetAggregate
}

export interface AppOriginBadge {
  label: "系统内置" | "外部插件" | "我的专属"
  variant: "outline" | "success" | "primary"
}

const TARGET_MODE_LABELS: Record<SkillPluginTargetMode, string> = {
  kubernetes: "K8s",
  docker: "Docker",
  linux: "Linux",
}

export function listAppCenterPlugins(state: PluginStateResponse | null | undefined): PluginView[] {
  return resolveAppCenterPlugins(state)
}

export function matchesAppCenterFilter(plugin: PluginView, filter: AppCenterFilterId): boolean {
  switch (filter) {
    case "all":
      return true
    case "custom":
      return plugin.scope === "custom"
    case "security":
      return plugin.category === "security"
    case "infrastructure":
      return plugin.category === "infrastructure"
    case "observability":
      return plugin.category === "observability"
    case "ops":
      return plugin.category === "ops" || plugin.category === "delivery" || plugin.category === "data"
  }
}

export function filterAppCenterPlugins(
  plugins: readonly PluginView[],
  filter: AppCenterFilterId,
  query: string,
): PluginView[] {
  const needle = query.trim().toLowerCase()
  return plugins.filter((plugin) => {
    if (!matchesAppCenterFilter(plugin, filter)) return false
    if (!needle) return true
    const fields = [
      plugin.name,
      plugin.description,
      plugin.id,
      plugin.skill_slug ?? "",
      plugin.manifest?.plugin.name ?? "",
      plugin.manifest?.plugin.description ?? "",
    ]
    return fields.some((field) => field.toLowerCase().includes(needle))
  })
}

export function countAppCenterByFilter(plugins: readonly PluginView[]): Record<AppCenterFilterId, number> {
  const counts: Record<AppCenterFilterId, number> = {
    all: plugins.length,
    security: 0,
    infrastructure: 0,
    observability: 0,
    ops: 0,
    custom: 0,
  }
  for (const plugin of plugins) {
    if (matchesAppCenterFilter(plugin, "security")) counts.security++
    if (matchesAppCenterFilter(plugin, "infrastructure")) counts.infrastructure++
    if (matchesAppCenterFilter(plugin, "observability")) counts.observability++
    if (matchesAppCenterFilter(plugin, "ops")) counts.ops++
    if (matchesAppCenterFilter(plugin, "custom")) counts.custom++
  }
  return counts
}

export function getAppOriginBadge(plugin: PluginView): AppOriginBadge {
  if (plugin.scope === "custom") {
    return { label: "我的专属", variant: "primary" }
  }
  if (plugin.builtin) {
    return { label: "系统内置", variant: "outline" }
  }
  return { label: "外部插件", variant: "success" }
}

export function formatAppTargetCompatibility(modes?: SkillPluginTargetMode[]): string {
  if (!modes || modes.length === 0) return "全目标适用"
  const labels = modes.map((mode) => TARGET_MODE_LABELS[mode] ?? mode)
  return labels.join(" / ")
}

export function extractAppPreviewMetrics(plugin: PluginView): AppPreviewMetricSpec[] {
  const manifest = plugin.manifest
  if (!manifest) return []

  const seen = new Set<string>()
  const out: AppPreviewMetricSpec[] = []

  const homeMetrics = manifest.ui.slots.home_widget?.metrics ?? []
  if (homeMetrics.length > 0) {
    for (const metric of homeMetrics) {
      const key = metric.key?.trim()
      if (!key || seen.has(key)) continue
      seen.add(key)
      out.push({
        key,
        label: metric.label || key,
        unit: metric.unit,
        aggregate: metric.aggregate ?? "max",
      })
      if (out.length >= APP_CENTER_MAX_CARD_METRICS) return out
    }
    return out
  }

  const firstKpiView = (manifest.ui.views ?? []).find(
    (view) => view.type === "kpi_grid" && Array.isArray(view.items) && view.items.length > 0,
  )
  if (!firstKpiView?.items) return out

  for (const item of firstKpiView.items) {
    const key = item.key?.trim()
    if (!key || seen.has(key)) continue
    seen.add(key)
    out.push({
      key,
      label: item.label || key,
      unit: item.unit,
      aggregate: "latest",
    })
    if (out.length >= APP_CENTER_MAX_CARD_METRICS) return out
  }
  return out
}

export function collectAppCenterMetricPairs(plugins: readonly PluginView[]): MonitorLatestMetricPair[] {
  const seen = new Set<string>()
  const pairs: MonitorLatestMetricPair[] = []
  for (const plugin of plugins) {
    const slug = (plugin.skill_slug || "").trim().toLowerCase()
    if (!slug) continue
    for (const metric of extractAppPreviewMetrics(plugin)) {
      const id = `${slug}:${metric.key}`
      if (seen.has(id)) continue
      seen.add(id)
      pairs.push({ skill: slug, key: metric.key })
    }
  }
  return pairs
}

export function pickAppPreviewMetricValue(
  spec: AppPreviewMetricSpec,
  point: MonitorLatestMetricItem,
): number {
  if (spec.aggregate === "avg") return point.avg
  if (spec.aggregate === "latest") return point.latest
  return point.max
}
