import assert from "node:assert/strict"
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs"
import { join } from "node:path"
import test from "node:test"
import { fileURLToPath } from "node:url"
import ts from "typescript"

// 这些行为只在浏览器里出现，源码级断言防止改动回退：
// 1. 资产台账/平台监控被 AI 助手面板盖住——面板只能在自己是当前标签时占用内容区。
// 2. 没有可用目标时点了需要目标的功能——必须给出可见提示，不能静默无响应。
// 3. 文件浏览器不能把内部会话 ID 当路径展示。
const shell = readFileSync(new URL("../../components/console/console-shell.tsx", import.meta.url), "utf8")
const switcher = readFileSync(new URL("../../components/console/target-switcher.tsx", import.meta.url), "utf8")
const files = readFileSync(new URL("../../components/files/files-panel.tsx", import.meta.url), "utf8")

test("the AI assistant panel only occupies the content area on its own tab or terminal AI split with an online target", () => {
  const panel = shell.match(/hidden=\{view !== "console" \|\| \(tab !== "ask" && !\(tab === "terminal" && terminalAiOpen\)\) \|\| !onlineSelected\}/)
  assert.ok(panel, "assistant panel wrapper keeps its hidden condition")
})

test("online-only deploy actions without an online target are refused with a visible reason while platform views stay reachable", () => {
  assert.match(shell, /function blockMissingOnlineTarget\(destination: ConsoleNavEntry\["destination"\]\): boolean/)
  assert.match(shell, /destination\.view === "deploy"/)
  assert.match(shell, /destination\.section === "upgrade"/)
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

test("?view=admin deep links render AdminConsole inline for platform admins and show an explicit warning for non-admins", () => {
  assert.match(shell, /view === "admin"/)
  assert.match(shell, /<AdminConsole\b/)
  assert.match(shell, /当前账号不是平台管理员，无法访问「平台管理」页面。/)
})

test("public portal routes share the unified PortalContainer width contract without drifting wider or narrower than header/footer", () => {
  const portalShell = readFileSync(new URL("../../components/ui/portal-shell.tsx", import.meta.url), "utf8")
  const chrome = readFileSync(new URL("../../components/portal/site-chrome.tsx", import.meta.url), "utf8")
  const landing = readFileSync(new URL("../../components/portal/landing-page.tsx", import.meta.url), "utf8")
  const workbench = readFileSync(new URL("../../components/portal/landing-workbench.tsx", import.meta.url), "utf8")
  const cases = readFileSync(new URL("../../components/portal/cases-page.tsx", import.meta.url), "utf8")
  const docsShell = readFileSync(new URL("../../components/portal/docs-shell.tsx", import.meta.url), "utf8")
  const blogLayout = readFileSync(new URL("../../app/blog/layout.tsx", import.meta.url), "utf8")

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
  const webRoot = fileURLToPath(new URL("../..", import.meta.url))
  assert.ok(existsSync(join(webRoot, "components.json")), "shadcn/ui components.json must exist")
  assert.ok(!existsSync(join(webRoot, "components/ui/modal.tsx")), "duplicate legacy modal.tsx must remain removed")

  const globalsCss = readFileSync(join(webRoot, "app/globals.css"), "utf8")
  const consoleCss = readFileSync(join(webRoot, "app/console/console.css"), "utf8")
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

  const files = [...walkTsx(join(webRoot, "app")), ...walkTsx(join(webRoot, "components"))]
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
    const rel = file.slice(webRoot.length)
    const content = readFileSync(file, "utf8")
    const isUiPrimitive = rel.startsWith("components/ui/")
    const pxHits = [...content.matchAll(pxRe)].map((m) => m[1])
    if (pxHits.length) violations.push(`${rel}: arbitrary px ${pxHits.slice(0, 3).join(", ")}`)
    const colorHits = [...content.matchAll(bareColorRe)].map((m) => m[0])
    if (colorHits.length) violations.push(`${rel}: bare/hex color ${colorHits.slice(0, 3).join(", ")}`)
    const legacyHits = [...content.matchAll(legacyCssRe)].map((m) => m[0])
    if (legacyHits.length) violations.push(`${rel}: legacy CSS ${legacyHits.slice(0, 3).join(", ")}`)
    if (!isUiPrimitive) {
      if (rel !== "components/portal/docs-markdown.tsx" && rawTableRe.test(content)) {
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
  const source = readFileSync(new URL("../../components/agent/agent-ui-panel.tsx", import.meta.url), "utf8")
  const match = source.match(/const workspaceRuntime = useMemo<AgentSessionRuntime>\([\s\S]*?,\s*\[([^\]]+)\]\s*,?\s*\)/)
  assert.ok(match, "expected workspaceRuntime useMemo in components/agent-ui-panel.tsx")
  assert.equal(
    match[1].trim(),
    "runtime",
    `workspaceRuntime must depend only on [runtime] (not error/snapshot state), got [${match[1].trim()}]`,
  )
})

test("SkillPluginHost freezes domain-specific workbenches and view branches per ARCHITECTURE_CONVERGENCE_RFC", () => {
  const host = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")
  const allowedPluginImports = new Set([])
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
  ])
  for (const m of host.matchAll(/view\.type\s*===\s*"([^"]+)"/g)) {
    assert.ok(
      allowedViewTypes.has(m[1]),
      `SkillPluginHost added unapproved view.type branch ${m[1]}; keep host declarative and generic`,
    )
  }
})

test("DEMO_L2_MANIFESTS uses generated builtin-l2-manifests.json as single source of truth with zero hand-copied skill manifests", () => {
  const clientSrc = readFileSync(new URL("../plugins/client.ts", import.meta.url), "utf8")
  assert.match(clientSrc, /from\s*["']\.\/builtin-l2-manifests\.json["']/)
  assert.doesNotMatch(
    clientSrc,
    /id:\s*["']skill\./,
    "lib/plugins/client.ts must not inline hand-copied L2 SkillPluginManifest definitions; edit skills_builtin/*/plugin.yaml and regenerate builtin-l2-manifests.json",
  )

  const manifests = JSON.parse(readFileSync(new URL("../plugins/builtin-l2-manifests.json", import.meta.url), "utf8"))
  assert.ok(Array.isArray(manifests) && manifests.length >= 5, "expected generated builtin-l2-manifests.json to list all builtin L2+ plugins")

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

const webRoot = fileURLToPath(new URL("../..", import.meta.url))
const repoRoot = fileURLToPath(new URL("../../..", import.meta.url))

function assertShrinkOnly(label, actual, baseline) {
  const added = [...actual].filter((k) => !baseline.has(k)).sort()
  const stale = [...baseline].filter((k) => !actual.has(k)).sort()
  assert.deepEqual(added, [], `${label}: new violation(s) ${added.join(", ")}; keep domain logic in Skill/Plugin packages (baselines only shrink)`)
  assert.deepEqual(stale, [], `${label}: baseline entries ${stale.join(", ")} no longer match the code; remove them from the baseline`)
}

test("G5 SkillPluginHost freeze extends to lib/plugin-workbench.ts and the evidence renderer dispatch", () => {
  const helper = readFileSync(new URL("../extensions/plugin-workbench.ts", import.meta.url), "utf8")
  const host = readFileSync(new URL("../../components/plugins/skill-plugin-host.tsx", import.meta.url), "utf8")

  const exportBaseline = new Set([
    "resolveSkillPluginEvidenceRenderer",
    "shouldAutoLiveProbe",
    "splitPluginViewsForTabs",
    "formatPluginOriginLabel",
  ])
  const exports = new Set([...helper.matchAll(/^export (?:async )?function\s+(\w+)/gm)].map((m) => m[1]))
  assertShrinkOnly("lib/plugin-workbench.ts exported helpers", exports, exportBaseline)

  const unionMatch = helper.match(/export type SkillPluginEvidenceRenderer\s*=\s*([^\n]+)/)
  assert.ok(unionMatch, "SkillPluginEvidenceRenderer union must stay declared in lib/plugin-workbench.ts")
  const renderers = new Set([...unionMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("SkillPluginEvidenceRenderer kinds", renderers, new Set(["structured"]))

  const helperViewTypes = new Set([...helper.matchAll(/view\.type\s*===\s*"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("lib/plugin-workbench.ts view.type branches", helperViewTypes, new Set([]))

  const hostDispatch = new Set([...host.matchAll(/resolveSkillPluginEvidenceRenderer\([^)]*\)\s*===\s*"([^"]+)"/g)].map((m) => m[1]))
  assertShrinkOnly("SkillPluginHost evidence renderer dispatch", hostDispatch, new Set([]))
})

test("G5 builtin Skill slugs are not hardcoded in new frontend sources", () => {
  const skillsRoot = join(repoRoot, "backend/agent/internal/builtinskills/skills_builtin")
  const slugs = readdirSync(skillsRoot).filter((name) => !name.startsWith("_") && statSync(join(skillsRoot, name)).isDirectory())
  assert.ok(slugs.length >= 5, "builtin skill discovery is broken")
  // ARCHITECTURE_CONVERGENCE_RFC 第 2 批已清零：前端源码统一由 BUILTIN_L2_MANIFESTS 声明式元数据派生，零硬编码内置 Skill slug。
  const baseline = new Map()
  const actual = new Set()
  const walk = (dir) => {
    for (const entry of readdirSync(join(webRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        if (entry.name !== "node_modules") walk(rel)
        continue
      }
      if (!/\.(ts|tsx|mjs)$/.test(entry.name) || /\.test\.(mjs|ts)$/.test(entry.name)) continue
      const content = readFileSync(join(webRoot, rel), "utf8")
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
  const hub = readFileSync(join(repoRoot, "backend/agent/internal/server/gateway_hub.go"), "utf8")
  const routes = [...hub.matchAll(/HandleFunc\("([^"]+)"/g)].map((m) => m[1]).filter((r) => r.startsWith("/v1/"))
  assert.ok(routes.length >= 30, "Gateway route discovery is broken")
  const exact = new Set(routes)
  const prefixes = routes.filter((r) => r.endsWith("/"))
  const servesStatic = (path) => exact.has(path) || prefixes.some((p) => path.startsWith(p))
  const servesHead = (head) => servesStatic(head) || routes.some((r) => r.startsWith(head))

  const assetsRoute = readFileSync(join(webRoot, "app/api/assets/[kind]/route.ts"), "utf8")
  const whitelistMatch = assetsRoute.match(/const endpoints = new Set\(\[([^\]]+)\]\)/)
  assert.ok(whitelistMatch, "app/api/assets/[kind]/route.ts whitelist must stay a literal Set")
  const whitelist = new Set([...whitelistMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  const orphanKinds = [...whitelist].filter((kind) => !exact.has(`/v1/assets/${kind}`)).sort()
  assert.deepEqual(orphanKinds, [], `BFF assets whitelist names kinds without a Gateway /v1/assets route: ${orphanKinds.join(", ")}`)
  const gatewayKinds = new Set(routes.filter((r) => r.startsWith("/v1/assets/")).map((r) => r.slice("/v1/assets/".length)))
  const assetsLib = readFileSync(new URL("../assets/assets.ts", import.meta.url), "utf8")
  const typeMatch = assetsLib.match(/export type AssetEndpoint\s*=\s*([^\n]+)/)
  assert.ok(typeMatch, "lib/assets.ts AssetEndpoint union must stay declared")
  const typeKinds = new Set([...typeMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]))
  assert.deepEqual([...typeKinds].sort(), [...whitelist].sort(), "lib/assets.ts AssetEndpoint must equal the BFF assets whitelist")
  for (const kind of whitelist) assert.ok(gatewayKinds.has(kind))

  const violations = []
  const walk = (dir) => {
    for (const entry of readdirSync(join(webRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        walk(rel)
        continue
      }
      if (!/\.(ts|tsx)$/.test(entry.name) || /\.test\./.test(entry.name)) continue
      const content = readFileSync(join(webRoot, rel), "utf8")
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

test("whole-site frontend prevents page-element matryoshka nesting (zero double-wrapped tables, zero card-in-card/filterbar/emptystate, and depth <= 1)", () => {
  const walkTsx = (dir) => {
    const out = []
    for (const entry of readdirSync(join(webRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        if (entry.name !== "node_modules") out.push(...walkTsx(rel))
        continue
      }
      if (entry.name.endsWith(".tsx")) out.push(rel)
    }
    return out
  }

  const files = [...walkTsx("app"), ...walkTsx("components")].filter((rel) => !rel.startsWith("components/ui/"))
  assert.ok(files.length > 100, `expected >100 tsx files, got ${files.length}`)

  const getTag = (node) => {
    if (ts.isJsxElement(node)) return node.openingElement.tagName.getText()
    if (ts.isJsxSelfClosingElement(node)) return node.tagName.getText()
    return ""
  }
  const getAttr = (node, name) => {
    const attrs = ts.isJsxElement(node)
      ? node.openingElement.attributes.properties
      : ts.isJsxSelfClosingElement(node)
        ? node.attributes.properties
        : []
    for (const attr of attrs) {
      if (ts.isJsxAttribute(attr) && attr.name.getText() === name && attr.initializer) {
        return attr.initializer.getText()
      }
    }
    return ""
  }
  const hasProp = (node, name) => {
    const attrs = ts.isJsxElement(node)
      ? node.openingElement.attributes.properties
      : ts.isJsxSelfClosingElement(node)
        ? node.attributes.properties
        : []
    return attrs.some((attr) => ts.isJsxAttribute(attr) && attr.name.getText() === name)
  }
  const isCardLike = (tag, cls) => tag === "Card" || /\b(?:card-surface|portal-frame|code-surface)\b/.test(cls)
  const isBorderlessDataTable = (tag, node) => tag === "DataTable" && /\bfalse\b/.test(getAttr(node, "bordered"))
  const isFullBox = (tag, cls, node) => {
    if (tag === "DataTable") return !isBorderlessDataTable(tag, node)
    if (["Card", "StatCard", "FilterBar", "EmptyState"].includes(tag)) return true
    if (/\b(?:card-surface|portal-frame|code-surface)\b/.test(cls)) return true
    const fullBorder = /(?:^|[\s"'`])border(?=[\s"'`]|$)/.test(cls)
    const rounded = /\brounded(?:-(?:sm|md|lg|xl|2xl))?\b/.test(cls)
    if (!fullBorder || !rounded) return false
    if (["button", "a", "Link"].includes(tag)) {
      return /\bp-(?:[3-9]|1\d)\b/.test(cls)
    }
    return !["Button", "Badge", "Input", "Select", "Textarea", "code", "span"].includes(tag)
  }
  const isExcludedOverlayBox = (tag, cls) =>
    tag === "EmptyState" || /\bborder-input\b/.test(cls) || /\bborder-dashed\b/.test(cls)

  const violations = []

  for (const rel of files) {
    const src = readFileSync(join(webRoot, rel), "utf8")
    const sf = ts.createSourceFile(rel, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

    // Collect local helper components/functions that render a non-excluded full box
    const helperBoxes = new Map()
    const collectHelperBoxes = (fnNode, name) => {
      const found = []
      const scan = (n) => {
        if (ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n)) {
          const tag = getTag(n)
          const cls = getAttr(n, "className")
          if (["Modal", "DialogContent", "SheetContent"].includes(tag)) return
          if (isFullBox(tag, cls, n) && !isExcludedOverlayBox(tag, cls)) {
            found.push(tag)
          }
        }
        ts.forEachChild(n, scan)
      }
      if (fnNode.body) scan(fnNode.body)
      if (found.length > 0) helperBoxes.set(name, found)
    }

    sf.forEachChild((node) => {
      if (ts.isFunctionDeclaration(node) && node.name) {
        collectHelperBoxes(node, node.name.text)
      } else if (ts.isVariableStatement(node)) {
        for (const decl of node.declarationList.declarations) {
          if (
            ts.isIdentifier(decl.name) &&
            decl.initializer &&
            (ts.isArrowFunction(decl.initializer) || ts.isFunctionExpression(decl.initializer))
          ) {
            collectHelperBoxes(decl.initializer, decl.name.text)
          }
        }
      }
    })

    const visit = (node, stack, inOverlay) => {
      let nextStack = stack
      let nextOverlay = inOverlay
      if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
        const tag = getTag(node)
        const cls = getAttr(node, "className")
        const wrapCls = getAttr(node, "wrapperClassName")
        const bare = getAttr(node, "bare")
        const line = sf.getLineAndCharacterOfPosition(node.getStart()).line + 1
        const entersOverlay = ["Modal", "DialogContent", "SheetContent"].includes(tag)
        const effectiveStack = entersOverlay ? [] : stack
        nextOverlay = entersOverlay ? true : inOverlay

        const inCard = effectiveStack.some((item) => item.card)
        const boxDepth = effectiveStack.filter((item) => item.box).length
        const parentOverflowX =
          effectiveStack.length > 0 && /\boverflow-x-auto\b/.test(effectiveStack[effectiveStack.length - 1].cls)

        if (tag === "Table" && !bare && parentOverflowX) {
          violations.push(`${rel}:${line} redundant overflow-x-auto wrapper around <Table>`)
        }
        if (tag === "Table" && inCard && /\bborder\b/.test(wrapCls)) {
          violations.push(`${rel}:${line} bordered <Table wrapperClassName> inside Card/.card-surface`)
        }
        if (tag === "DataTable" && !isBorderlessDataTable(tag, node) && boxDepth >= 1) {
          violations.push(`${rel}:${line} <DataTable> nested inside outer bordered/card container`)
        }
        if (tag === "FilterBar" && inCard) {
          violations.push(`${rel}:${line} <FilterBar> nested inside Card/.card-surface`)
        }
        if (tag === "EmptyState" && inCard) {
          violations.push(`${rel}:${line} <EmptyState> nested inside Card/.card-surface`)
        }

        if ((inCard || nextOverlay) && !hasProp(node, "embedded") && helperBoxes.has(tag)) {
          violations.push(
            `${rel}:${line} <${tag}> renders nested box(es) [${helperBoxes.get(tag).join(", ")}] inside ${inCard ? "card/surface" : "modal/sheet overlay"}`,
          )
        }

        const card = isCardLike(tag, cls)
        const box = isFullBox(tag, cls, node)
        if (card && inCard) {
          violations.push(`${rel}:${line} card/portal/code surface nested inside outer surface`)
        } else if (card && nextOverlay) {
          violations.push(`${rel}:${line} card/portal/code surface (${tag}) nested inside modal/sheet overlay`)
        } else if (box && nextOverlay && !isExcludedOverlayBox(tag, cls)) {
          violations.push(`${rel}:${line} bordered container (${tag}) nested inside modal/sheet overlay`)
        } else if (box && boxDepth >= 1 && tag !== "EmptyState" && tag !== "FilterBar") {
          violations.push(`${rel}:${line} nested container box depth=${boxDepth + 1} (${tag})`)
        }
        nextStack = [...effectiveStack, { tag, cls, card, box }]
      } else if (ts.isCallExpression(node) && (stack.some((item) => item.card) || inOverlay) && ts.isIdentifier(node.expression)) {
        const fnName = node.expression.text
        if (helperBoxes.has(fnName)) {
          const line = sf.getLineAndCharacterOfPosition(node.getStart()).line + 1
          violations.push(
            `${rel}:${line} ${fnName}() renders nested box(es) [${helperBoxes.get(fnName).join(", ")}] inside ${inOverlay ? "modal/sheet overlay" : "card/surface"}`,
          )
        }
      }
      ts.forEachChild(node, (child) => visit(child, nextStack, nextOverlay))
    }

    visit(sf, [], false)
  }

  assert.deepEqual(violations, [], `frontend page-element matryoshka nesting violations:\n${violations.join("\n")}`)

  // Cross-component anti-nesting contracts
  const imageLedger = readFileSync(new URL("../../components/assets/image-ledger-panel.tsx", import.meta.url), "utf8")
  assert.match(imageLedger, /<ResourceCatalogPanel\b[^>]*\bembedded\b/, "ImageLedgerPanel must render ResourceCatalogPanel in embedded mode")

  const deployView = readFileSync(new URL("../../components/deploy/deploy-view.tsx", import.meta.url), "utf8")
  assert.match(deployView, /<CicdGuide\b[^>]*\bembedded\b/, "DeployView must render CicdGuide in embedded mode")

  const deployGuide = readFileSync(new URL("../../components/deploy/deploy-guide.tsx", import.meta.url), "utf8")
  assert.match(deployGuide, /onEnterConsole\s*\?\s*\(\s*<h2\b/, "DeployGuideBody must downgrade h1 to h2 when embedded inside DeployView")

  const agentUpgrade = readFileSync(new URL("../../components/agent/agent-upgrade-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(
    agentUpgrade,
    /rounded-lg border[^"\n]*>\s*<AuditPanel\b/,
    "AgentUpgradePanel must not wrap AuditPanel in an extra bordered card",
  )
  assert.match(agentUpgrade, /<AuditPanel\b[^>]*\bembedded\b/, "AgentUpgradePanel must render AuditPanel in embedded mode")

  const runDetail = readFileSync(new URL("../../components/monitor/monitor-run-detail.tsx", import.meta.url), "utf8")
  assert.match(runDetail, /<InspectionArtifactViewer\b[^>]*\bembedded\b/, "MonitorRunDetail must render InspectionArtifactViewer in embedded mode")

  const skillRegistry = readFileSync(new URL("../../components/extensions/skill-registry-panel.tsx", import.meta.url), "utf8")
  assert.match(skillRegistry, /<InspectionArtifactViewer\b[^>]*\bembedded\b/, "SkillRegistryPanel must render InspectionArtifactViewer in embedded mode")

  const inspectionViewer = readFileSync(new URL("../../components/monitor/inspection-artifact-viewer.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(
    inspectionViewer,
    /<pre\b[^>]*\brounded-md border\b/,
    "InspectionArtifactViewer must not render bordered <pre> blocks inside parent containers",
  )

  const homeWidgetGrid = readFileSync(new URL("../../components/plugins/home-widget-grid.tsx", import.meta.url), "utf8")
  assert.match(
    homeWidgetGrid,
    /return\s*\(\s*<section aria-label="专项巡检监测" className="space-y-3">/,
    "HomePluginWidgetGrid main section must use flat space-y-3 instead of wrapping metric <Card> tiles in card-surface",
  )

  const resourceMonitorHub = readFileSync(new URL("../../components/monitor/resource-monitor-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(
    resourceMonitorHub,
    /className="card-surface[^"]*"[^>]*>[\s\S]*?aria-label="选择监控目标 Agent"/,
    "ResourceMonitorHub target selector bar must not use card-surface directly above AgentMonitor",
  )

  const agentRunOutput = readFileSync(new URL("../../components/agent/agent-run-output.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(
    agentRunOutput,
    /\brounded(?:-(?:md|lg))?\s+border\b/,
    "AgentRunOutput is embedded inside parent cards and must not add bordered boxes",
  )

  const landingPage = readFileSync(new URL("../../components/portal/landing-page.tsx", import.meta.url), "utf8")
  assert.match(landingPage, /<CopyBlock\b[^>]*\bembedded\b/, "LandingPage must pass embedded to CopyBlock inside portal-frame")
})

test("console interaction architecture keeps unified routes, header session, workspace files group, and safe admin return", () => {
  const nav = readFileSync(new URL("../../components/console/console-nav.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(nav, /if\s*\(entry\.id\s*===\s*"files"\)\s*return\s*"deploy"/, "files workspace belongs in 运维工作台, not 交付中心")

  const credMatches = shell.match(/<CredentialPanel\b/g) ?? []
  assert.equal(credMatches.length, 1, "ConsoleShell must render a single unified CredentialPanel mount")
  assert.doesNotMatch(
    shell,
    /className="flex shrink-0 flex-wrap items-center justify-end gap-2 border-b bg-card px-4 py-1\.5"/,
    "ConsoleShell must integrate session input into the main header instead of a standalone horizontal bar",
  )

  const adminPage = readFileSync(new URL("../../app/console/admin/page.tsx", import.meta.url), "utf8")
  assert.match(adminPage, /\bparseAdminReturnHref\b/, "/console/admin must safely restore the caller console view via parseAdminReturnHref")

  // Pass 5 regression locks: zero raw /console <a> tags, admin-gated plugin center links, dead inspection route removed, no duplicate monitor automation button.
  const platformPanel = readFileSync(new URL("../../components/assets/asset-platform-panel.tsx", import.meta.url), "utf8")
  const machinePanel = readFileSync(new URL("../../components/machines/machine-assets-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(platformPanel, /<a\s+href="\/console/, "AssetPlatformPanel must navigate via console callbacks rather than raw <a> tags")
  assert.doesNotMatch(machinePanel, /<a[\s\S]{0,120}href=\{`\/console/, "MachineAssetsPanel must open inspection runs via SPA callbacks rather than raw <a> tags")

  assert.match(shell, /onOpenSkills=\{\(\) => openPluginCenter\(\{ sub: "skills" \}\)\}/, "AutomationPanel onOpenSkills navigates directly to 插件中心 → 技能包 (Skills)")
  assert.match(shell, /onOpenPluginCenter=\{\(\) => openPluginCenter\(\{ sub: defaultPluginCenterSubTab\(isAdmin\) \}\)\}/, "SkillPluginHost onOpenPluginCenter routes via defaultPluginCenterSubTab(isAdmin)")
  const adminSrc = readFileSync(new URL("../../components/admin/admin-console-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(adminSrc, /PluginCenterPanel/, "AdminConsole must not duplicate PluginCenterPanel")

  const assetInventory = readFileSync(new URL("../../components/assets/asset-inventory-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(assetInventory, /<AutomationPanel\b/, "AssetInventory must not mount duplicate AutomationPanel")
  assert.doesNotMatch(
    assetInventory,
    /<(?:AppCenterPanel|PluginCenterPanel|SituationalDashboardPanel|ResourceMonitorHub|AssetPlatformPanel)\b/,
    "AssetInventory (S2) must remain a pure CMDB ledger without observability or extension panels",
  )
  assert.doesNotMatch(
    shell,
    /\b(?:legacyInspection|legacyTargetMonitor|legacyAssetsRoute)\b/,
    "ConsoleShell (S5) must delegate all legacy URL normalization to parseConsoleSearch",
  )

  const monitorHub = readFileSync(new URL("../../components/monitor/resource-monitor-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(monitorHub, /<AgentMonitor[\s\S]*?onOpenInspection=/, "ResourceMonitorHub must not duplicate PageHeader's 自动化 button inside AgentMonitor")

  // S4 regression lock: top-level PageHeader action bars must not duplicate sidebar cross-module navigation buttons.
  const situationPanel = readFileSync(new URL("../../components/monitor/situational-dashboard-panel.tsx", import.meta.url), "utf8")
  const skillPanel = readFileSync(new URL("../../components/extensions/skill-registry-panel.tsx", import.meta.url), "utf8")
  const mcpPanel = readFileSync(new URL("../../components/extensions/mcp-registry-panel.tsx", import.meta.url), "utf8")
  const businessPanel = readFileSync(new URL("../../components/assets/business-assets-panel.tsx", import.meta.url), "utf8")
  const automationPanel = readFileSync(new URL("../../components/monitor/automation-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(situationPanel, /onOpenPlatformMonitor/, "SituationalDashboardPanel must not render cross-module Agent 连接与用量 header button")
  assert.doesNotMatch(monitorHub, /onOpenSituation|onOpenPlatformMonitor/, "ResourceMonitorHub PageHeader must not duplicate sidebar links")
  assert.doesNotMatch(platformPanel, /onOpenSituation/, "AssetPlatformPanel PageHeader must not duplicate 业务态势 link")
  assert.doesNotMatch(skillPanel, /onOpenMcp/, "SkillRegistryPanel headerActions must not duplicate MCP 工具服务 link")
  assert.doesNotMatch(mcpPanel, /onOpenSkills|onOpenInspection/, "MCPRegistryPanel headerActions must not duplicate 技能包/自动化 links")
  assert.doesNotMatch(businessPanel, /onOpenSituation/, "BusinessAssetsPanel PageHeader must not duplicate 业务态势 link")
  assert.doesNotMatch(machinePanel, /前往自动化/, "MachineAssetsPanel PageHeader must not duplicate 自动化 link")
  assert.doesNotMatch(automationPanel, /巡检能力/, "AutomationPanel PageHeader must not duplicate 技能包 link")
})

test("core console panels unify on TanStack <DataTable> with sticky right actions, non-wrapping TableHead, and zero unbounded truncate spans", () => {
  const tableSrc = readFileSync(new URL("../../components/ui/table.tsx", import.meta.url), "utf8")
  assert.match(tableSrc, /TableHead[\s\S]*?whitespace-nowrap/, "components/ui/table.tsx TableHead must enforce whitespace-nowrap by default")

  const dataTableSrc = readFileSync(new URL("../../components/ui/data-table.tsx", import.meta.url), "utf8")
  assert.match(dataTableSrc, /export function DataTableEllipsis\b/, "DataTableEllipsis primitive must stay exported")
  assert.match(dataTableSrc, /export function DataTableRowActions\b/, "DataTableRowActions primitive must stay exported")
  assert.match(dataTableSrc, /sticky right-0 z-10 border-l border-border\/60 bg-card/, "DataTable sticky right header must use opaque bg-card surface")
  assert.match(dataTableSrc, /sticky right-0 z-10 border-l border-border\/60 bg-card group-hover:bg-muted/, "DataTable sticky right cell must use opaque bg-card + group-hover:bg-muted surface")

  const unifiedPanels = [
    "components/credentials/credential-panel.tsx",
    "components/admin/audit-panel.tsx",
    "components/assets/business-assets-panel.tsx",
    "components/assets/cluster-assets-panel.tsx",
    "components/machines/machine-assets-panel.tsx",
    "components/monitor/system-resource-monitor-panel.tsx",
    "components/assets/image-ledger-panel.tsx",
    "components/admin/admin-instances-view.tsx",
    "components/admin/admin-users-view.tsx",
    "components/admin/admin-grants-view.tsx",
    "components/admin/admin-tokens-view.tsx",
    "components/admin/admin-model-policy-panel.tsx",
    "components/admin/admin-webhooks-panel.tsx",
    "components/deploy/proxy-routes-panel.tsx",
  ]
  const rawTableViolations = []
  for (const rel of unifiedPanels) {
    const src = readFileSync(join(webRoot, rel), "utf8")
    if (!/<DataTable\b/.test(src)) rawTableViolations.push(`${rel}: missing <DataTable>`)
    if (/<Table\b/.test(src)) rawTableViolations.push(`${rel}: fell back to raw <Table> instead of <DataTable>`)
  }
  assert.deepEqual(rawTableViolations, [], `core console panels must stay unified on <DataTable>:\n${rawTableViolations.join("\n")}`)

  const unboundedTruncateViolations = []
  for (const rel of unifiedPanels) {
    const src = readFileSync(join(webRoot, rel), "utf8")
    const sf = ts.createSourceFile(rel, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
    const visitNode = (node, inTable) => {
      let nextInTable = inTable
      if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
        const tag = ts.isJsxElement(node) ? node.openingElement.tagName.getText() : node.tagName.getText()
        if (tag === "DataTable" || tag === "Table" || tag === "TableCell") nextInTable = true
        if (nextInTable && ["span", "div", "a", "code", "p"].includes(tag)) {
          const attrs = ts.isJsxElement(node) ? node.openingElement.attributes.properties : node.attributes.properties
          for (const attr of attrs) {
            if (ts.isJsxAttribute(attr) && attr.name.getText() === "className" && attr.initializer) {
              const cls = attr.initializer.getText()
              if (/\btruncate\b/.test(cls) && !/\b(?:max-w-|w-|flex-1|min-w-0)\b/.test(cls)) {
                const line = sf.getLineAndCharacterOfPosition(node.getStart()).line + 1
                unboundedTruncateViolations.push(`${rel}:${line} unbounded truncate inside table without max-w-*/w-*/flex-1: ${cls}`)
              }
            }
          }
        }
      }
      ts.forEachChild(node, (child) => visitNode(child, nextInTable))
    }
    visitNode(sf, false)
  }
  assert.deepEqual(
    unboundedTruncateViolations,
    [],
    `unbounded truncate elements can expand table-auto columns; use <DataTableEllipsis> or add max-w-*:\n${unboundedTruncateViolations.join("\n")}`,
  )
})

test("raw SQL literals are completely absent across Web sources (zero exemptions)", () => {
  const allowedSqlModules = new Set([])
  const dmlDdlRe = /\b(?:INSERT\s+INTO|DELETE\s+FROM|ALTER\s+TABLE|DROP\s+(?:TABLE|DATABASE)|CREATE\s+TABLE)\b/i
  const updateSetRe = /\bUPDATE\s+[A-Za-z_`"][A-Za-z0-9_.$`"]{0,64}\s+SET\b/i
  const selectRe = /\bSELECT\b/i
  const fromRe = /\bFROM\b/i
  const isRawSql = (text) => dmlDdlRe.test(text) || updateSetRe.test(text) || (selectRe.test(text) && fromRe.test(text))

  const violations = []
  let scanned = 0
  const walk = (dir) => {
    for (const entry of readdirSync(join(webRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        if (entry.name !== "node_modules") walk(rel)
        continue
      }
      if (!/\.(ts|tsx)$/.test(entry.name) || /\.test\./.test(entry.name)) continue
      scanned++
      if (allowedSqlModules.has(rel)) continue
      const src = readFileSync(join(webRoot, rel), "utf8")
      const sf = ts.createSourceFile(rel, src, ts.ScriptTarget.Latest, true, rel.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS)
      const checkText = (node, text) => {
        if (isRawSql(text)) {
          const line = sf.getLineAndCharacterOfPosition(node.getStart()).line + 1
          violations.push(`${rel}:${line}: ${text.replace(/\s+/g, " ").trim().slice(0, 96)}`)
        }
      }
      const visit = (node) => {
        if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
          checkText(node, node.text)
        } else if (ts.isTemplateExpression(node)) {
          const combined = [node.head.text, ...node.templateSpans.map((span) => span.literal.text)].join(" ")
          checkText(node, combined)
        }
        ts.forEachChild(node, visit)
      }
      visit(sf)
    }
  }
  walk("app")
  walk("components")
  walk("lib")
  assert.ok(scanned > 100, `expected >100 Web TS/TSX files scanned, got ${scanned}`)
  assert.deepEqual(
    violations,
    [],
    `raw SQL literals must stay isolated to demo fixtures (lib/demo.ts):\n${violations.join("\n")}`,
  )
})

test("console top-level views unify padding and max-width through <ConsolePage> (Single Padding Owner)", () => {
  const layoutSrc = readFileSync(new URL("../../components/ui/layout.tsx", import.meta.url), "utf8")
  assert.match(layoutSrc, /export const ConsolePage\b/, "components/ui/layout.tsx must export ConsolePage")
  assert.match(layoutSrc, /export const ConsoleSubBar\b/, "components/ui/layout.tsx must export ConsoleSubBar")

  const uiBarrel = readFileSync(new URL("../../components/ui/index.tsx", import.meta.url), "utf8")
  assert.match(uiBarrel, /\bConsolePage\b/, "components/ui.tsx must re-export ConsolePage")
  assert.match(uiBarrel, /\bConsoleSubBar\b/, "components/ui.tsx must re-export ConsoleSubBar")

  const shellSrc = readFileSync(new URL("../../components/console/console-shell.tsx", import.meta.url), "utf8")
  const shellAdhoc = shellSrc.match(/className="min-h-0 flex-1[^"]*overflow-(?:y-)?auto[^"]*\bp-[456]\b/g) ?? []
  assert.deepEqual(
    shellAdhoc,
    [],
    `ConsoleShell view branches must use <ConsolePage> instead of ad-hoc overflow-auto p-4/p-6:\n${shellAdhoc.join("\n")}`,
  )

  const unifiedViews = [
    "components/console/dashboard-panel.tsx",
    "components/agent/agent-overview-panel.tsx",
    "components/assets/asset-inventory-panel.tsx",
    "components/monitor/observability-panel.tsx",
    "components/credentials/credential-panel.tsx",
    "components/assets/image-ledger-panel.tsx",
    "components/assets/image-panel.tsx",
    "components/assets/resource-catalog-panel.tsx",
    "components/assets/k8s-panel.tsx",
    "components/assets/website-panel.tsx",
    "components/plugins/skill-plugin-host.tsx",
    "components/plugins/plugin-disabled-state.tsx",
    "components/plugins/plugin-error-boundary.tsx",
    "components/security/security-center-panel.tsx",
  ]
  const pageViolations = []
  for (const rel of unifiedViews) {
    const src = readFileSync(join(webRoot, rel), "utf8")
    if (!/<ConsolePage\b/.test(src)) {
      pageViolations.push(`${rel}: missing <ConsolePage> root wrapper`)
    }
    if (/className="(?:min-h-0 flex-1|h-full)[^"]*overflow-(?:y-)?auto[^"]*\b(?:p-4|p-6|px-4 py-4)\b/.test(src)) {
      pageViolations.push(`${rel}: ad-hoc outer scroll padding found alongside <ConsolePage>`)
    }
  }
  assert.deepEqual(
    pageViolations,
    [],
    `top-level console views must stay unified on <ConsolePage>:\n${pageViolations.join("\n")}`,
  )
})

test("frontend components, lib, and BFF terminal routes stay organized in domain subdirectories with unified suffixes", () => {
  const flatComponents = readdirSync(join(webRoot, "components"), { withFileTypes: true }).filter((e) => !e.isDirectory())
  assert.deepEqual(
    flatComponents.map((e) => e.name),
    [],
    "components/ root must contain only domain subdirectories (zero flat files)",
  )

  const flatLib = readdirSync(join(webRoot, "lib"), { withFileTypes: true }).filter((e) => !e.isDirectory())
  assert.deepEqual(
    flatLib.map((e) => e.name),
    [],
    "lib/ root must contain only domain subdirectories (zero flat files)",
  )

  const apiEntries = readdirSync(join(webRoot, "app/api")).filter((name) => name.startsWith("terminal-"))
  assert.deepEqual(apiEntries, [], "terminal BFF routes must nest under app/api/terminal/* instead of flat app/api/terminal-*")

  const nonTsxComponents = []
  const legacySuffixComponents = []
  const walkComponents = (dir) => {
    for (const entry of readdirSync(join(webRoot, dir), { withFileTypes: true })) {
      const rel = `${dir}/${entry.name}`
      if (entry.isDirectory()) {
        walkComponents(rel)
        continue
      }
      if (!entry.name.endsWith(".tsx")) nonTsxComponents.push(rel)
      if (/-(?:modal|hub|center|console|inventory|overview|monitor)\.tsx$/.test(entry.name)) {
        legacySuffixComponents.push(rel)
      }
    }
  }
  walkComponents("components")
  assert.deepEqual(nonTsxComponents, [], "components/ must contain only .tsx React component files")
  assert.deepEqual(
    legacySuffixComponents,
    [],
    "components/ must use unified -panel/-view and -dialog/-sheet suffixes instead of -modal/-hub/-center/-console/-inventory/-overview",
  )
})

test("backend CLI package layout and internal/server filenames stay free of legacy cli/cli nesting and storage-engine prefixes", () => {
  assert.ok(!existsSync(join(repoRoot, "backend/cli/cli")), "legacy double-nested backend/cli/cli directory must not reappear")
  assert.ok(existsSync(join(repoRoot, "backend/cli/cmd/doops/main.go")), "CLI entrypoint must live at backend/cli/cmd/doops/main.go")

  const serverFiles = readdirSync(join(repoRoot, "backend/agent/internal/server"))
  const legacyServerFiles = serverFiles.filter(
    (name) =>
      name.startsWith("gateway_mongo_") ||
      name.startsWith("gateway_store_") ||
      name === "gateway.go" ||
      name === "tunnel_hub.go" ||
      name === "tunnel_hub_test.go",
  )
  assert.deepEqual(
    legacyServerFiles,
    [],
    `backend/agent/internal/server must not contain storage-prefixed or inverted legacy filenames: ${legacyServerFiles.join(", ")}`,
  )
})
