import assert from "node:assert/strict"
import test from "node:test"
import { readdirSync, readFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { describeSkillPluginKind, describeSkillTargetBinding, effectiveSkillTargetMode } from "./skill-registry.ts"

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(here, "..", "..")
const selfPath = resolve(fileURLToPath(import.meta.url))

// SKILL_FIRST_INSPECTION_SPEC.md 第 0 节：巡检能力唯一来源是 Skill 包，
// 严禁在平台核心保留 builtin_strategy / strategy_id 双轨后门。
// 这些标识符已在 SF-21 从 lib/skill-registry.ts 删除；本守卫负责防止复活。
const RETIRED_TOKENS = ["builtin_strategy", "strategy_id", "SKILL_DRIVER_LABELS", "driver_mode"]
const SCAN_DIRS = ["lib", "components"]
const SCAN_EXT = /\.(ts|tsx|mjs|js)$/

function collectFiles(dir) {
  const out = []
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === "node_modules" || entry.name.startsWith(".")) continue
    const full = join(dir, entry.name)
    if (entry.isDirectory()) out.push(...collectFiles(full))
    else if (SCAN_EXT.test(entry.name)) out.push(full)
  }
  return out
}

test("Given frontend sources, When scanned, Then the retired builtin_strategy concept never reappears", () => {
  const hits = []
  let scanned = 0
  for (const dir of SCAN_DIRS) {
    for (const file of collectFiles(join(repoRoot, dir))) {
      // 守卫自身必须列出这些 token，扫描时跳过自己。
      if (resolve(file) === selfPath) continue
      scanned += 1
      readFileSync(file, "utf8")
        .split(/\r?\n/)
        .forEach((line, index) => {
          for (const token of RETIRED_TOKENS) {
            if (line.includes(token)) {
              hits.push(`${file.slice(repoRoot.length + 1)}:${index + 1}: ${token} -> ${line.trim()}`)
            }
          }
        })
    }
  }
  assert.ok(scanned > 100, `扫描覆盖面异常：只扫到 ${scanned} 个文件，守卫必须覆盖 lib/** 与 components/**`)
  assert.deepEqual(hits, [], "退役的 builtin_strategy / strategy_id 双轨概念不得复活：\n" + hits.join("\n"))
})

test("Given Skill records, When resolving effective target_mode and mounting badge, Then defaults and counts match Issue #44 contract", () => {
  assert.equal(effectiveSkillTargetMode({ scope: "system" }), "all")
  assert.equal(effectiveSkillTargetMode({ scope: "custom" }), "targets")
  assert.equal(effectiveSkillTargetMode({ scope: "system", target_mode: "targets" }), "targets")
  assert.equal(effectiveSkillTargetMode({ scope: "custom", target_mode: "all" }), "all")

  assert.deepEqual(describeSkillTargetBinding({ scope: "system" }), {
    label: "全部 Agent",
    variant: "primary",
  })
  assert.deepEqual(describeSkillTargetBinding({ scope: "custom", target_mode: "targets", target_bindings: [] }), {
    label: "未挂载",
    variant: "warning",
  })
  assert.deepEqual(
    describeSkillTargetBinding({
      scope: "custom",
      target_mode: "targets",
      target_bindings: [
        { cluster: "prod", instance: "agent-a" },
        { cluster: "prod", instance: "agent-b" },
      ],
    }),
    {
      label: "已挂载 2 个 Agent",
      variant: "success",
    },
  )
})

test("Given SkillRegistryPanel and skills BFF route, When inspected, Then mount-Agent dialog and PUT /targets proxy are wired via DESIGN.md primitives", () => {
  const panel = readFileSync(join(repoRoot, "components/extensions/skill-registry-panel.tsx"), "utf8")
  const route = readFileSync(join(repoRoot, "app/api/skills/[[...path]]/route.ts"), "utf8")

  assert.match(panel, /挂载 Agent/)
  assert.match(panel, /<Modal\b/)
  assert.match(panel, /<SegmentedControl\b/)
  assert.match(panel, /<Checkbox\b/)
  assert.match(panel, /describeSkillTargetBinding\(sk\)/)
  assert.match(panel, /updateSkillTargets\(/)

  assert.match(route, /segments\[1\] === "targets"/)
  assert.match(route, /export const PUT = handleSkills/)
})

test("Given Skill plugin metadata (C2), When describing plugin kind and inspecting panel consolidation, Then 含独立看板 vs 纯 AI 技能 badges and unified .zip lifecycle hold", () => {
  assert.deepEqual(describeSkillPluginKind({ has_ui_plugin: true }), {
    kind: "workbench",
    hasWorkbench: true,
    label: "含独立看板",
    variant: "primary",
  })
  assert.deepEqual(describeSkillPluginKind({ ui_manifest_json: '{"kind":"SkillPlugin"}' }), {
    kind: "workbench",
    hasWorkbench: true,
    label: "含独立看板",
    variant: "primary",
  })
  assert.deepEqual(describeSkillPluginKind({ ui_manifest_error: "invalid yaml", has_ui_plugin: false }), {
    kind: "invalid_manifest",
    hasWorkbench: false,
    label: "plugin.yaml 异常",
    variant: "warning",
  })
  assert.deepEqual(describeSkillPluginKind({ has_ui_plugin: false }), {
    kind: "ai_only",
    hasWorkbench: false,
    label: "纯 AI 技能",
    variant: "outline",
  })

  const skillPanel = readFileSync(join(repoRoot, "components/extensions/skill-registry-panel.tsx"), "utf8")
  const pluginCenter = readFileSync(join(repoRoot, "components/plugins/plugin-center-panel.tsx"), "utf8")

  assert.match(skillPanel, /describeSkillPluginKind\(sk\)/)
  assert.match(skillPanel, /安装插件包 \(\.zip\)/)
  assert.match(skillPanel, /onSkillsChanged\?\.\(\)/)

  assert.doesNotMatch(pluginCenter, /handlePluginZipSelected|handleConfirmUninstall|deletePlatformSkill|upsertPlatformSkill/)
  assert.match(pluginCenter, /onSkillsChanged=\{onRefreshPlugins\}/)
})
