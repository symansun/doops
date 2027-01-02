import test from "node:test"
import { buildConsoleLaunchers } from "./console-shell-launchers.ts"
import { buildDefaultPluginState } from "../plugins/resolver.ts"
import assert from "node:assert/strict"

import {
  buildMonitorRunFollowUpPrompt,
  buildMonitorRunQuickPrompts,
  resolveMonitorRunFollowUpTarget,
  resolveMonitorRunSessionId,
  returnOriginLabel,
} from "./console-navigation.ts"

test("returnOriginLabel formats task run, security, plugin, and overview origins", () => {
  assert.equal(
    returnOriginLabel({ view: "tasks", sub: "runs", runId: "run_abc123" }),
    "返回执行报告 #run_abc123",
  )
  assert.equal(
    returnOriginLabel({ view: "security", page: { section: "overview" } }),
    "返回安全中心",
  )
  assert.equal(
    returnOriginLabel({ view: "security", page: { section: "overview" }, vulnId: "VULN-2026-001" }),
    "返回漏洞 #VULN-2026-001",
  )
  assert.equal(
    returnOriginLabel({ view: "plugin", pluginId: "harbor", label: "Harbor 镜像治理" }),
    "返回 Harbor 镜像治理",
  )
  assert.equal(returnOriginLabel({ view: "overview" }), "返回 Agent 概览")
})

test("resolveMonitorRunSessionId prefers recorded session_id and falls back deterministically", () => {
  assert.equal(
    resolveMonitorRunSessionId({ id: "run_1", ai_analysis: { status: "completed", session_id: "run-ai-custom" } }),
    "run-ai-custom",
  )
  assert.equal(
    resolveMonitorRunSessionId({ id: "run_2" }),
    "run-ai-run_2",
  )
})

test("resolveMonitorRunFollowUpTarget prefers ai_analysis target then online item target", () => {
  const targets = [
    { key: "prod/admin", cluster: "prod", instance: "admin", status: "online" },
    { key: "prod/worker", cluster: "prod", instance: "worker", status: "offline" },
  ]
  const picked = resolveMonitorRunFollowUpTarget(
    { ai_analysis: { status: "completed", target_cluster: "prod", target_instance: "admin" } },
    [{ cluster: "prod", instance: "worker" }],
    targets,
    null,
  )
  assert.equal(picked?.key, "prod/admin")

  const fallback = resolveMonitorRunFollowUpTarget(
    {},
    [{ cluster: "prod", instance: "worker" }, { cluster: "prod", instance: "admin" }],
    targets,
    null,
  )
  assert.equal(fallback?.key, "prod/admin")
})

test("buildMonitorRunQuickPrompts adapts to abnormal vs healthy runs", () => {
  const abnormal = buildMonitorRunQuickPrompts(
    { id: "run_err", failed_checks: 3, warning_checks: 1, offline_targets: 0, skills: ["demo-website-inspect"] },
    ["校园网站巡检"],
  )
  assert.equal(abnormal.length, 3)
  assert.match(abnormal[0].prompt, /run_err/)
  assert.match(abnormal[0].prompt, /校园网站巡检/)

  const healthy = buildMonitorRunQuickPrompts({
    id: "run_ok",
    failed_checks: 0,
    warning_checks: 0,
    offline_targets: 0,
  })
  assert.equal(healthy.length, 2)
  assert.equal(healthy[0].id, "trend")
})

test("buildMonitorRunFollowUpPrompt includes ai_analysis summary or fallback anomalies and skills", () => {
  const withAnalysis = buildMonitorRunFollowUpPrompt({
    run: {
      id: "run_10",
      summary: "发现 2 项严重异常",
      failed_checks: 2,
      warning_checks: 0,
      passed_checks: 5,
      skills: ["demo-website-inspect"],
      ai_analysis: { status: "completed", summary: "1. 总体定性：网关层 503" },
    },
    items: [],
    question: "排查 jwapp 503 根因",
    runTitle: "全量网站巡检",
  })
  assert.match(withAnalysis, /排查 jwapp 503 根因/)
  assert.match(withAnalysis, /demo-website-inspect/)
  assert.match(withAnalysis, /网关层 503/)

  const degraded = buildMonitorRunFollowUpPrompt({
    run: {
      id: "run_11",
      failed_checks: 1,
      warning_checks: 0,
      passed_checks: 0,
      ai_analysis: { status: "degraded", error: "ai_analysis_timeout" },
    },
    items: [
      {
        cluster: "prod",
        instance: "admin",
        asset_name: "jwapp.example.edu",
        status: "critical",
        reason: "HTTP 503",
        checks: [{ name: "可用性", status: "critical", detail: "503 Service Unavailable" }],
      },
    ],
    question: "帮我查一下",
  })
  assert.match(degraded, /jwapp\.example\.edu/)
  assert.match(degraded, /503 Service Unavailable/)
})

test("A same-target report draft waits for the dedicated session before populating the composer", () => {
  const target = { cluster: "test", instance: "a", key: "test/a", status: "online" }
  const pendingAskPrefill = { current: null }
  const launch = buildConsoleLaunchers({
    selected: target, sessionId: "other-session", pendingAskPrefill, blockTerminalSwitch: () => false,
    setPluginAskSessionId: id => assert.equal(id, "run-ai-r01"),
    setAiComposerPrefill: () => assert.fail("draft would be cleared by the session switch"),
    setError: msg => assert.equal(msg, ""),
    selectTab: tab => assert.equal(tab, "ask"),
    openView: view => assert.equal(view, "console"),
  })
  launch.openAiFollowUp({ prompt: "目标 test/a", target, dedicatedSessionId: "run-ai-r01", autoSend: false })
  assert.deepEqual(pendingAskPrefill.current, {
    targetKey: "test/a", sessionId: "run-ai-r01", text: "目标 test/a", autoSend: false,
  })
  assert.equal(returnOriginLabel({ view: "home" }), "返回首页")
})

test("A business focus opens the exact system and site only when the website plugin is active", () => {
  const focus = { systemId: "sys02", siteUrl: "https://test.example/mobile" }
  for (const enabled of [true, false]) {
    let opened, error
    const launcher = buildConsoleLaunchers({
      view: "observability", blockTerminalSwitch: () => false, session: { isAdmin: false },
      pluginState: buildDefaultPluginState({ overrides: { "doops.website": enabled } }),
      lastLedger: { current: { section: "systems", focusSystem: { systemId: "stale" } } },
      setError: msg => { error = msg },
      setAssetOrigin() {}, setNeedsTarget() {}, setView() {},
      openAssetPage: page => { opened = page },
    })
    launcher.openAssetArea("systems", focus)
    if (enabled) {
      assert.deepEqual(opened, { section: "systems", focusSystem: focus })
      assert.equal(error, "")
    } else {
      assert.ok(error)
      assert.equal(opened, undefined)
    }
  }
})

test("A pending AI interaction prevents switching to a different investigation session", () => {
  const target = { key: "test/a", status: "online" }
  let error
  const launcher = buildConsoleLaunchers({
    selected: target, sessionId: "console-123", pluginAskSessionId: "run-ai-current",
    blockTerminalSwitch: () => false,
    agentRuntime: { getSnapshot: id => {
      assert.equal(id, "run-ai-current")
      return { interactions: [{ status: "pending" }] }
    } },
    setError: msg => { error = msg },
    setPluginAskSessionId: () => assert.fail("would abandon an active AI interaction"),
  })
  launcher.openAiFollowUp({ prompt: "新报告", target, dedicatedSessionId: "run-ai-next", autoSend: false })
  assert.match(error, /请先停止当前 AI 任务/)
})
