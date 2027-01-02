import type { PluginView, SkillPluginView } from "../plugins/types.ts"

export type SkillPluginEvidenceRenderer = "structured"

export function resolveSkillPluginEvidenceRenderer(
  _view: Pick<SkillPluginView, "type">,
): SkillPluginEvidenceRenderer {
  return "structured"
}

/**
 * Determines whether a domain plugin workbench should automatically run a fast,
 * zero-token read-only probe when opened with no cached run yet.
 * Never auto-runs AI-only plugins or plugins with required credential inputs.
 */
export function shouldAutoLiveProbe(input: {
  plugin: PluginView
  hasCachedRun: boolean
  hasOnlineTarget: boolean
  alreadyProbed: boolean
}): boolean {
  if (input.hasCachedRun || !input.hasOnlineTarget || input.alreadyProbed) return false
  const manifest = input.plugin.manifest
  if (!manifest) return false
  const presets = manifest.ui.presets ?? []
  const hasScriptPreset = presets.some((p) => p.mode === "script")
  if (!hasScriptPreset) return false
  const hasRequiredCred = (manifest.ui.inputs ?? []).some(
    (inp) => inp.type === "credential_ref" && Boolean(inp.required),
  )
  return !hasRequiredCred
}

const REPORT_VIEW_TYPES = new Set<SkillPluginView["type"]>(["trend_series", "checks_table", "artifact_viewer"])

/**
 * Separates live domain overview views (Tab 1: 实时工作台) from historical/audit
 * views (Tab 3: 策略与报告) so plugin workbenches open directly to real resources.
 */
export function splitPluginViewsForTabs(views: SkillPluginView[]): {
  liveViews: SkillPluginView[]
  reportViews: SkillPluginView[]
} {
  const liveViews: SkillPluginView[] = []
  const reportViews: SkillPluginView[] = []
  for (const view of views) {
    if (REPORT_VIEW_TYPES.has(view.type)) reportViews.push(view)
    else liveViews.push(view)
  }
  return { liveViews, reportViews }
}

/**
 * Human-friendly plugin source badge (no internal "L2" / "L2+" jargon).
 */
export function formatPluginOriginLabel(plugin: Pick<PluginView, "scope" | "builtin">): string {
  if (plugin.scope === "system") {
    return plugin.builtin ? "内置扩展" : "已安装插件"
  }
  return "个人扩展"
}
