import assert from "node:assert/strict"
import test from "node:test"
import { readFileSync } from "node:fs"
import {
  formatPluginOriginLabel,
  resolveSkillPluginEvidenceRenderer,
  shouldAutoLiveProbe,
  splitPluginViewsForTabs,
} from "./plugin-workbench.ts"

function makePlugin(overrides = {}) {
  return {
    id: "skill.inspect-host",
    tier: "declarative",
    skill_slug: "inspect-host",
    scope: "system",
    builtin: true,
    can_delete: false,
    owner_is_me: false,
    skill_enabled: true,
    name: "主机资源与安全基线巡检",
    description: "desc",
    category: "observability",
    effective: true,
    scenario_default: true,
    override: null,
    dependencies: { skills: [], mcp: [] },
    manifest: {
      api_version: "doops.sh/v1alpha1",
      kind: "SkillPlugin",
      plugin: { id: "skill.inspect-host", name: "主机资源与安全基线巡检", category: "observability", icon: "server", scenarios: [] },
      ui: {
        slots: {},
        inputs: [],
        presets: [{ id: "p1", title: "快速体检", mode: "script" }],
        views: [],
      },
    },
    ...overrides,
  }
}

test("Given plugin capabilities, When deciding auto live-probe, Then only zero-token script plugins without required credentials auto-probe once", () => {
  const scriptPlugin = makePlugin()
  assert.equal(shouldAutoLiveProbe({ plugin: scriptPlugin, hasCachedRun: false, hasOnlineTarget: true, alreadyProbed: false }), true)
  assert.equal(shouldAutoLiveProbe({ plugin: scriptPlugin, hasCachedRun: true, hasOnlineTarget: true, alreadyProbed: false }), false)
  assert.equal(shouldAutoLiveProbe({ plugin: scriptPlugin, hasCachedRun: false, hasOnlineTarget: false, alreadyProbed: false }), false)
  assert.equal(shouldAutoLiveProbe({ plugin: scriptPlugin, hasCachedRun: false, hasOnlineTarget: true, alreadyProbed: true }), false)

  const aiOnlyPlugin = makePlugin({
    manifest: {
      ...scriptPlugin.manifest,
      ui: { ...scriptPlugin.manifest.ui, presets: [{ id: "ai", title: "AI", mode: "agent" }] },
    },
  })
  assert.equal(shouldAutoLiveProbe({ plugin: aiOnlyPlugin, hasCachedRun: false, hasOnlineTarget: true, alreadyProbed: false }), false)

  const credRequiredPlugin = makePlugin({
    manifest: {
      ...scriptPlugin.manifest,
      ui: {
        ...scriptPlugin.manifest.ui,
        inputs: [{ key: "API_CRED", label: "凭据", type: "credential_ref", required: true }],
      },
    },
  })
  assert.equal(shouldAutoLiveProbe({ plugin: credRequiredPlugin, hasCachedRun: false, hasOnlineTarget: true, alreadyProbed: false }), false)
})

test("Given declarative plugin views, When splitting views across workbench tabs, Then live overview and historical reports separate cleanly", () => {
  const { liveViews, reportViews } = splitPluginViewsForTabs([
    { type: "kpi_grid", title: "KPI" },
    { type: "findings_list", title: "Findings" },
    { type: "resource_table", title: "Resources" },
    { type: "charts", title: "Charts" },
    { type: "trend_series", title: "Trends" },
    { type: "checks_table", title: "Checks" },
    { type: "artifact_viewer", title: "Artifact" },
  ])
  assert.deepEqual(liveViews.map((v) => v.type), ["kpi_grid", "findings_list", "resource_table", "charts"])
  assert.deepEqual(reportViews.map((v) => v.type), ["trend_series", "checks_table", "artifact_viewer"])
  assert.equal(formatPluginOriginLabel({ scope: "system", builtin: true }), "内置扩展")
  assert.equal(formatPluginOriginLabel({ scope: "system", builtin: false }), "已安装插件")
  assert.equal(formatPluginOriginLabel({ scope: "custom", builtin: false }), "个人扩展")
})

test("Given all consolidated builtin manifests, When resolving evidence renderers, Then every view renders through the generic declarative renderer", () => {
  const manifests = JSON.parse(readFileSync(new URL("../plugins/builtin-l2-manifests.json", import.meta.url), "utf8"))
  assert.equal(manifests.length, 6, "consolidated core builtin manifests must stay at 6 (including dosecurity-surface)")
  for (const manifest of manifests) {
    for (const view of manifest.ui?.views ?? []) {
      assert.equal(resolveSkillPluginEvidenceRenderer(view), "structured", `${manifest.plugin?.id} view ${view.type} must stay generic`)
    }
  }
})

test("Given the rectified plugin workbench components, When inspecting source, Then schedule linkage, failure fallback, and clean UX hold", () => {
  const hostSrc = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(hostSrc, /核心内置 L2/, "internal L2 developer badge must not appear in plugin header")
  assert.doesNotMatch(hostSrc, /系统 L2 插件/, "internal L2 developer badge must not appear in plugin header")
  assert.doesNotMatch(hostSrc, /自定义 L2 插件/, "internal L2 developer badge must not appear in plugin header")
  assert.doesNotMatch(hostSrc, /DOOPS_INPUT_\*/, "raw internal env var jargon must not clutter plugin workbench")
  assert.doesNotMatch(hostSrc, /暂无该插件的历史巡检记录/, "dead runner-style empty copy must be replaced with domain workbench UX")
  assert.ok(hostSrc.includes("<PageTabs"), "plugin workbench must organize into clean PageTabs")
  assert.ok(hostSrc.includes("fetchMonitorSchedules"), "SkillPluginHost must link with bound monitor schedules")
  assert.ok(hostSrc.includes("保存并同步到定时计划"), "SkillPluginHost must sync form edits back to bound schedules")
  assert.ok(hostSrc.includes("最近一次采集失败"), "SkillPluginHost must display failure banner directly on Tab 1")
  assert.ok(hostSrc.includes("shouldAutoLiveProbe"), "plugin workbench must auto-probe fast read-only plugins when empty")
})

test("Given the full-width console layout standard, When inspecting SkillPluginHost, Then header, PageTabs, and body align flush across the workspace without narrow mx-auto centering", () => {
  const hostSrc = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(hostSrc, /mx-auto\b[^"\n]*max-w-6xl|max-w-6xl[^"\n]*mx-auto/, "SkillPluginHost must fill the console workspace width instead of centering in max-w-6xl")
  assert.match(hostSrc, /<PageTabs[\s\S]{0,240}px-4 sm:px-6/, "PageTabs must share the exact horizontal gutter (px-4 sm:px-6) with header and body")
  assert.match(hostSrc, /lg:flex-row lg:items-center lg:justify-between/, "header must keep title and actions on a single desktop row")
  assert.match(hostSrc, /<Skeleton\b/, "loading state must render structured Skeleton placeholders")
  assert.match(hostSrc, /<EmptyState\b/, "empty state must reuse the shared EmptyState primitive")
})
