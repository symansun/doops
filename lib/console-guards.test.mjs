import assert from "node:assert/strict"
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs"
import { join } from "node:path"
import test from "node:test"
import { fileURLToPath } from "node:url"

// 这些行为只在浏览器里出现，源码级断言防止改动回退：
// 1. 资产台账/平台监控被 AI 助手面板盖住——面板只能在自己是当前标签时占用内容区。
// 2. 没有可用目标时点了需要目标的功能——必须给出可见提示，不能静默无响应。
// 3. 文件浏览器不能把内部会话 ID 当路径展示。
const shell = readFileSync(new URL("../components/console-shell.tsx", import.meta.url), "utf8")
const switcher = readFileSync(new URL("../components/target-switcher.tsx", import.meta.url), "utf8")
const files = readFileSync(new URL("../components/files-panel.tsx", import.meta.url), "utf8")

test("the AI assistant panel only occupies the content area on its own tab or terminal AI split with an online target", () => {
  const panel = shell.match(/hidden=\{view !== "console" \|\| \(tab !== "ask" && !\(tab === "terminal" && terminalAiOpen\)\) \|\| !onlineSelected\}/)
  assert.ok(panel, "assistant panel wrapper keeps its hidden condition")
})

test("online-only deploy actions without an online target are refused with a visible reason while platform views stay reachable", () => {
  assert.match(shell, /function blockMissingOnlineTarget\(destination: ConsoleNavEntry\["destination"\]\): boolean/)
  assert.match(shell, /destination\.view === "deploy"/)
  assert.match(shell, /destination\.section === "workload" \|\| destination\.section === "upgrade"/)
  assert.match(shell, /setNeedsTarget\(true\)/)
  assert.match(shell, /if \(blockMissingOnlineTarget\(destination\)\) return/)
  // 平台级台账、态势感知、资源监控、智能巡检、Agent 运行监控与插件中心均读取 Gateway 持久化数据，无在线目标时不得被拦截。
  assert.doesNotMatch(shell, /if \(next !== "assets" \|\| onlineSelected\) return false/)
  // 提示必须渲染在目标选择器里，用户在首页也能看见。
  assert.match(shell, /needsTarget=\{needsTarget\}/)
  assert.match(switcher, /role="alert"[^>]*>[\s\S]{0,40}当前没有可用的 Agent 目标/)
})

test("selecting a target clears the missing-target hint", () => {
  assert.match(shell, /function selectTarget\(t: Target\) \{[\s\S]{0,1200}setNeedsTarget\(false\)/)
})

test("the file browser shows the workspace path instead of the raw session id", () => {
  assert.doesNotMatch(files, /\/root\/ws\/\{sessionId\}/)
  assert.match(files, /workspaceRootPath\(sessionId\)/)
})

test("the target switcher dropdown renders above the AI workspace and keeps outside-click guards on the portaled menu", () => {
  // 顶栏带 backdrop-blur 会形成层叠上下文，必须显式抬高 z-index，避免被下方工作区盖住。
  const header = shell.match(/<header\s+className="([^"]+)"/)
  assert.ok(header, "console shell renders a top header")
  assert.match(header[1], /\brelative\b/)
  assert.match(header[1], /\bz-(?:[3-9]0|\[[0-9]+\])\b/)

  // 目标选择器下拉菜单通过 Portal 挂到 document.body 并使用不透明 bg-popover，
  // 且 mousedown 监听同时排除触发器与菜单自身，避免点击选项时直接被外部点击逻辑关掉导致无法切换。
  assert.match(switcher, /createPortal\(/)
  assert.match(switcher, /document\.body/)
  assert.match(switcher, /role="listbox"[\s\S]{0,300}bg-popover/)
  assert.match(switcher, /ref\.current\?\.contains\(target\)\s*\|\|\s*menuRef\.current\?\.contains\(target\)/)
})

test("ConsoleShell never calls React hooks after early auth/session returns", () => {
  const earlyReturnAt = shell.indexOf("if (authLoading || disconnecting)")
  assert.ok(earlyReturnAt > 0, "ConsoleShell keeps early auth loading return")
  const afterEarlyReturn = shell.slice(earlyReturnAt)
  assert.doesNotMatch(
    afterEarlyReturn,
    /\buse(?:State|Effect|Memo|Callback|Ref|SyncExternalStore|LayoutEffect|Reducer|Context)\s*\(/,
    "all React hooks in ConsoleShell must run before early auth/session returns (prevents React #310)",
  )
})

test("?view=admin deep links redirect platform admins to /console/admin and show an explicit warning for non-admins", () => {
  assert.match(shell, /view === "admin"/)
  assert.match(shell, /window\.location\.replace\(buildAdminRedirectUrl\(window\.location\.search, adminTab\)\)/)
  assert.match(shell, /当前账号不是平台管理员，无法访问「平台管理」页面。/)
})

test("public portal routes share the unified PortalContainer width contract without drifting wider or narrower than header/footer", () => {
  const portalShell = readFileSync(new URL("../components/ui/portal-shell.tsx", import.meta.url), "utf8")
  const chrome = readFileSync(new URL("../components/site-chrome.tsx", import.meta.url), "utf8")
  const landing = readFileSync(new URL("../components/landing-page.tsx", import.meta.url), "utf8")
  const workbench = readFileSync(new URL("../components/landing-workbench.tsx", import.meta.url), "utf8")
  const cases = readFileSync(new URL("../components/cases-page.tsx", import.meta.url), "utf8")
  const docsShell = readFileSync(new URL("../components/docs-shell.tsx", import.meta.url), "utf8")
  const blogLayout = readFileSync(new URL("../app/blog/layout.tsx", import.meta.url), "utf8")

  assert.match(portalShell, /max-w-7xl/)
  assert.match(chrome, /<PortalContainer\b/)
  assert.match(docsShell, /<PortalContainer\b/)
  assert.match(blogLayout, /<PortalContainer\b/)
  assert.doesNotMatch(docsShell, /max-w-\[90rem\]/, "DocsShell must not exceed the header/footer portal width")
  assert.doesNotMatch(workbench, /max-w-5xl/, "LandingWorkbench must align flush with the portal rail")
  assert.doesNotMatch(landing, /mx-auto max-w-(?:3xl|5xl|7xl) px-4/, "Landing sections must use PortalContainer instead of mixed ad-hoc max-w widths")
  assert.doesNotMatch(cases, /mx-auto max-w-(?:3xl|4xl|5xl|7xl) px-4/, "Cases sections must use PortalContainer instead of mixed ad-hoc max-w widths")
})

test("whole-site frontend enforces shadcn/ui framework tokens: zero arbitrary px classes, zero bare/hex Tailwind colors, zero legacy CSS primitives, and zero raw tables or form tags", () => {
  const repoRoot = fileURLToPath(new URL("..", import.meta.url))
  assert.ok(existsSync(join(repoRoot, "components.json")), "shadcn/ui components.json must exist")
  assert.ok(!existsSync(join(repoRoot, "components/ui/modal.tsx")), "duplicate legacy modal.tsx must remain removed")

  const globalsCss = readFileSync(join(repoRoot, "app/globals.css"), "utf8")
  const consoleCss = readFileSync(join(repoRoot, "app/console/console.css"), "utf8")
  assert.doesNotMatch(globalsCss, /--text-(?:xs|sm|base|lg|xl):/, "app/globals.css must preserve Tailwind v4 standard rem typography scale")
  assert.match(globalsCss, /--sidebar-primary:/, "app/globals.css must define OKLCH shadcn sidebar tokens")
  assert.doesNotMatch(consoleCss, /#[0-9a-fA-F]{3,8}\b/, "app/console/console.css must not hardcode hex colors")
  assert.doesNotMatch(consoleCss, /\.console-sidebar\b/, "sidebar styling belongs to shadcn Sidebar component, not console.css")

  function walkTsx(dir) {
    const out = []
    for (const entry of readdirSync(dir)) {
      const full = join(dir, entry)
      if (statSync(full).isDirectory()) out.push(...walkTsx(full))
      else if (entry.endsWith(".tsx")) out.push(full)
    }
    return out
  }

  const files = [...walkTsx(join(repoRoot, "app")), ...walkTsx(join(repoRoot, "components"))]
  assert.ok(files.length > 100, `expected >100 tsx files, got ${files.length}`)

  const pxRe = /(?:^|[\s"'`])((?:[a-z0-9-]+:)*[a-z-]+-\[[^\]]*px[^\]]*\])/g
  const bareColorRe = /\b(?:bg|text|border|ring|accent|from|to|via)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}(?:\/\d+)?\b|(?:bg|text|border|ring|accent)-\[#[0-9a-fA-F]{3,8}\]/g
  const legacyCssRe = /\b(?:btn-primary|btn-danger|btn-ghost|btn-sm|btn-md|btn-lg|btn-icon|btn-file|status-error|status-warning|status-success|status-info|console-sidebar|console-nav-item|console-login)\b/g
  const rawTableRe = /<(?:table|tr)\b/g
  const rawSelectRe = /<select\b/g
  const rawTextareaRe = /<textarea\b/g
  const rawInputRe = /<input\b[^>]*>/g
  const rawSwitchRe = /role="switch"/g

  const violations = []
  for (const file of files) {
    const rel = file.slice(repoRoot.length)
    const content = readFileSync(file, "utf8")
    const isUiPrimitive = rel.startsWith("components/ui/")
    const pxHits = [...content.matchAll(pxRe)].map((m) => m[1])
    if (pxHits.length) violations.push(`${rel}: arbitrary px ${pxHits.slice(0, 3).join(", ")}`)
    const colorHits = [...content.matchAll(bareColorRe)].map((m) => m[0])
    if (colorHits.length) violations.push(`${rel}: bare/hex color ${colorHits.slice(0, 3).join(", ")}`)
    const legacyHits = [...content.matchAll(legacyCssRe)].map((m) => m[0])
    if (legacyHits.length) violations.push(`${rel}: legacy CSS ${legacyHits.slice(0, 3).join(", ")}`)
    if (!isUiPrimitive) {
      if (rel !== "components/docs-markdown.tsx" && rawTableRe.test(content)) {
        violations.push(`${rel}: raw <table>/<tr> instead of @/components/ui Table/TableRow`)
      }
      if (rawSelectRe.test(content)) violations.push(`${rel}: raw <select> instead of @/components/ui Select`)
      if (rawTextareaRe.test(content)) violations.push(`${rel}: raw <textarea> instead of @/components/ui Textarea`)
      for (const m of content.matchAll(rawInputRe)) {
        if (!/type=["']file["']/.test(m[0])) {
          violations.push(`${rel}: raw <input> instead of @/components/ui Input/Checkbox`)
          break
        }
      }
      if (rawSwitchRe.test(content)) violations.push(`${rel}: hand-rolled role="switch" instead of @/components/ui Switch`)
    }
  }
  assert.deepEqual(violations, [], `frontend framework guard violations:\n${violations.join("\n")}`)
})

test("AgentUiPanel keeps workspaceRuntime identity strictly keyed on [runtime] to prevent 503 open/close loops", () => {
  const source = readFileSync(new URL("../components/agent-ui-panel.tsx", import.meta.url), "utf8")
  const match = source.match(/const workspaceRuntime = useMemo<AgentSessionRuntime>\([\s\S]*?,\s*\[([^\]]+)\]\s*,?\s*\)/)
  assert.ok(match, "expected workspaceRuntime useMemo in components/agent-ui-panel.tsx")
  assert.equal(
    match[1].trim(),
    "runtime",
    `workspaceRuntime must depend only on [runtime] (not error/snapshot state), got [${match[1].trim()}]`,
  )
})

test("SkillPluginHost freezes domain-specific workbenches and view branches per ARCHITECTURE_CONVERGENCE_RFC", () => {
  const host = readFileSync(new URL("../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  const allowedPluginImports = new Set([
    "GpuGovernanceWorkbench",
    "AssetInventoryWorkbench",
    "MachineTagSyncCard",
    "InlineCatalogManager",
  ])
  for (const m of host.matchAll(/import\s*\{([^}]+)\}\s*from\s*["']@\/components\/plugins\/([^"']+)["']/g)) {
    if (m[2] === "registry") continue
    const symbols = m[1]
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean)
    for (const sym of symbols) {
      assert.ok(
        allowedPluginImports.has(sym),
        `SkillPluginHost imported unapproved domain component ${sym} from @/components/plugins/${m[2]}; use generic primitives or L3 sandbox plugins`,
      )
    }
  }

  const allowedViewTypes = new Set([
    "kpi_grid",
    "checks_table",
    "charts",
    "trend_series",
    "artifact_viewer",
    "resource_table",
    "findings_list",
    "gpu_workbench",
    "asset_inventory",
  ])
  for (const m of host.matchAll(/view\.type\s*===\s*"([^"]+)"/g)) {
    assert.ok(
      allowedViewTypes.has(m[1]),
      `SkillPluginHost added unapproved view.type branch ${m[1]}; keep host declarative and generic`,
    )
  }
})

test("DEMO_L2_MANIFESTS uses generated builtin-l2-manifests.json as single source of truth with zero hand-copied skill manifests", () => {
  const clientSrc = readFileSync(new URL("./plugins/client.ts", import.meta.url), "utf8")
  assert.match(clientSrc, /from\s*["']\.\/builtin-l2-manifests\.json["']/)
  assert.doesNotMatch(
    clientSrc,
    /id:\s*["']skill\./,
    "lib/plugins/client.ts must not inline hand-copied L2 SkillPluginManifest definitions; edit skills_builtin/*/plugin.yaml and regenerate builtin-l2-manifests.json",
  )

  const manifests = JSON.parse(readFileSync(new URL("./plugins/builtin-l2-manifests.json", import.meta.url), "utf8"))
  assert.ok(Array.isArray(manifests) && manifests.length >= 14, "expected generated builtin-l2-manifests.json to list all builtin L2+ plugins")

  const k8s = manifests.find((m) => m.plugin?.id === "skill.inspect-k8s-cluster")
  assert.ok(k8s, "missing skill.inspect-k8s-cluster in builtin-l2-manifests.json")
  const nsTable = k8s.ui?.views?.find((v) => v.type === "resource_table" && v.source_key === "namespace_usage")
  assert.ok(nsTable, "missing namespace_usage resource_table in builtin-l2-manifests.json")
  const colKeys = nsTable.columns.map((c) => c.key)
  for (const want of ["namespace", "pod_count", "abnormal_pod_count", "restart_count"]) {
    assert.ok(colKeys.includes(want), `namespace_usage missing column ${want}`)
  }
  assert.ok(!colKeys.includes("pod_bad"), "namespace_usage must not carry wrong column pod_bad")
})

// ---------------------------------------------------------------------------
// Batch-1 frontend guardrails (ARCHITECTURE_CONVERGENCE_RFC). Baselines are
// shrink-only: existing violations are 待第 2/3 批收敛, new ones fail, and a
// baseline entry the code no longer needs also fails so the list only shrinks.
// ---------------------------------------------------------------------------

const repoRoot = fileURLToPath(new URL("..", import.meta.url))

function assertShrinkOnly(label, actual, baseline) {
  const added = [...actual].filter((k) => !baseline.has(k)).sort()
  const stale = [...baseline].filter((k) => !actual.has(k)).sort()
  assert.deepEqual(added, [], `${label}: new violation(s) ${added.join(", ")}; keep domain logic in Skill/Plugin packages (baselines only shrink)`)
  assert.deepEqual(stale, [], `${label}: baseline entries ${stale.join(", ")} no longer match the code; remove them from the baseline`)
}

test("G5 SkillPluginHost freeze extends to lib/plugin-workbench.ts and the evidence renderer dispatch", () => {
  const helper = readFileSync(new URL("./plugin-workbench.ts", import.meta.url), "utf8")
  const host = readFileSync(new URL("../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")

  // Exported helper surface; parseGpuArtifact is a domain parser 待第 2/3 批收敛.
  const exportBaseline = new Set([
    "resolveSkillPluginEvidenceRenderer",
    "parseGpuArtifact",
    "formatMibCompact",
    "shouldAutoLiveProbe",
    "splitPluginViewsForTabs",
    "formatPluginOriginLabel",
  ])
  const exports = new Set([...helper.matchAll(/^export (?:async )?function\s+(\w+)/gm)].map((m) => m[1]))
  assertShrinkOnly("lib/plugin-workbench.ts exported helpers", exports, exportBaseline)

  // Dedicated evidence renderers: only the GPU workbench (待第 2/3 批收敛).
  const unionMatch = helper.match(/export type SkillPluginEvidenceRenderer\s*=\s*([^\n]+)/)
  assert.ok(unionMatch, "SkillPluginEvidenceRenderer union must stay declared in lib/plugin-workbench.ts")
  const renderers = new Set([...unionMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("SkillPluginEvidenceRenderer kinds", renderers, new Set(["structured", "gpu_workbench"]))

  const helperViewTypes = new Set([...helper.matchAll(/view\.type\s*===\s*"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("lib/plugin-workbench.ts view.type branches", helperViewTypes, new Set(["gpu_workbench"]))

  const hostDispatch = new Set([...host.matchAll(/resolveSkillPluginEvidenceRenderer\([^)]*\)\s*===\s*"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("SkillPluginHost evidence renderer dispatch", hostDispatch, new Set(["gpu_workbench"]))
})

test("G5 builtin Skill slugs are not hardcoded in new frontend sources", () => {
  const skillsRoot = join(repoRoot, "backend/agent/internal/server/skills_builtin")
  const slugs = readdirSync(skillsRoot).filter((name) => !name.startsWith("_") && statSync(join(skillsRoot, name)).isDirectory())
  assert.ok(slugs.length >= 10, "builtin skill discovery is broken")
  // 待第 2/3 批收敛: existing hardcoded slugs per file.
  const baseline = new Map(Object.entries({
    "components/asset-monitor-panel.tsx": ["inspect-host"],
    "components/machine-ssh-inspect-modal.tsx": ["host-security", "inspect-host", "machine-workload-discovery"],
    "components/monitor-task-workspace.tsx": ["inspect-host"],
    "components/plugins/asset-inventory-workbench.tsx": ["asset-inventory"],
    "components/situational-dashboard-panel.tsx": ["inspect-host"],
    "lib/agent-monitor.ts": ["inspect-app-web", "inspect-container-runtime", "inspect-crypto-mining", "inspect-database", "inspect-host", "inspect-k8s-cluster", "inspect-package-vuln", "inspect-proxy-evasion"],
    "lib/demo-assets.ts": ["image-registry-discovery"],
    "lib/demo.ts": ["asset-inventory", "inspect-app-web", "inspect-container-runtime", "inspect-database", "inspect-host", "inspect-k8s-cluster", "inspect-package-vuln", "inspect-proxy-evasion"],
    "lib/docs-catalog.ts": ["host-security"],
    "lib/monitor-engine.ts": ["inspect-host"],
    "lib/monitor-metrics.ts": ["attack-surface-scan", "gpu-governance", "host-security", "inspect-app-web", "inspect-container-runtime", "inspect-database", "inspect-host", "inspect-k8s-cluster"],
    "lib/plugin-workbench.ts": ["gpu-governance"],
    "lib/plugins/client.ts": ["inspect-host"],
  }))
  const actual = new Set()
  const walk = (dir) => {
    for (const entry of readdirSync(join(repoRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        if (entry.name !== "node_modules") walk(rel)
        continue
      }
      if (!/\.(ts|tsx|mjs)$/.test(entry.name) || /\.test\.(mjs|ts)$/.test(entry.name)) continue
      const content = readFileSync(join(repoRoot, rel), "utf8")
      for (const slug of slugs) {
        if (new RegExp(`["'\`]${slug}["'\`]`).test(content)) actual.add(`${rel}#${slug}`)
      }
    }
  }
  for (const root of ["app", "components", "lib"]) walk(root)
  const expected = new Set([...baseline].flatMap(([file, list]) => list.map((slug) => `${file}#${slug}`)))
  assertShrinkOnly("hardcoded builtin Skill slugs", actual, expected)
})

test("G5 BFF app/api Gateway paths and the assets whitelist match registered Gateway routes", () => {
  const hub = readFileSync(join(repoRoot, "backend/agent/internal/server/tunnel_hub.go"), "utf8")
  const routes = [...hub.matchAll(/HandleFunc\("([^"]+)"/g)].map((m) => m[1]).filter((r) => r.startsWith("/v1/"))
  assert.ok(routes.length >= 30, "Gateway route discovery is broken")
  const exact = new Set(routes)
  const prefixes = routes.filter((r) => r.endsWith("/"))
  const servesStatic = (path) => exact.has(path) || prefixes.some((p) => path.startsWith(p))
  const servesHead = (head) => servesStatic(head) || routes.some((r) => r.startsWith(head))

  const assetsRoute = readFileSync(join(repoRoot, "app/api/assets/[kind]/route.ts"), "utf8")
  const whitelistMatch = assetsRoute.match(/const endpoints = new Set\(\[([^\]]+)\]\)/)
  assert.ok(whitelistMatch, "app/api/assets/[kind]/route.ts whitelist must stay a literal Set")
  const whitelist = new Set([...whitelistMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  const orphanKinds = [...whitelist].filter((kind) => !exact.has(`/v1/assets/${kind}`)).sort()
  assert.deepEqual(orphanKinds, [], `BFF assets whitelist names kinds without a Gateway /v1/assets route: ${orphanKinds.join(", ")}`)
  const gatewayKinds = new Set(routes.filter((r) => r.startsWith("/v1/assets/")).map((r) => r.slice("/v1/assets/".length)))
  const assetsLib = readFileSync(new URL("./assets.ts", import.meta.url), "utf8")
  const typeMatch = assetsLib.match(/export type AssetEndpoint\s*=\s*([^\n]+)/)
  assert.ok(typeMatch, "lib/assets.ts AssetEndpoint union must stay declared")
  const typeKinds = new Set([...typeMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  assert.deepEqual([...typeKinds].sort(), [...whitelist].sort(), "lib/assets.ts AssetEndpoint must equal the BFF assets whitelist")
  for (const kind of whitelist) assert.ok(gatewayKinds.has(kind))

  const violations = []
  const walk = (dir) => {
    for (const entry of readdirSync(join(repoRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        walk(rel)
        continue
      }
      if (!/\.(ts|tsx)$/.test(entry.name) || /\.test\./.test(entry.name)) continue
      const content = readFileSync(join(repoRoot, rel), "utf8")
      for (const m of content.matchAll(/"(\/v1\/[^"]*)"/g)) {
        if (!servesStatic(m[1])) violations.push(`${rel}: ${m[1]}`)
      }
      for (const m of content.matchAll(/`(\/v1\/?[^`$]*)(\$\{)?/g)) {
        if (m[2] ? !servesHead(m[1]) : !servesStatic(m[1])) violations.push(`${rel}: ${m[1]}${m[2] ? "${...}" : ""}`)
      }
    }
  }
  walk("app/api")
  assert.deepEqual(violations, [], `BFF routes proxy Gateway paths that the Gateway does not register:\n${violations.join("\n")}`)
})
