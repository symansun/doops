import test from "node:test"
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
    { key: "zheyin/admin", cluster: "zheyin", instance: "admin", status: "online" },
    { key: "zheyin/worker", cluster: "zheyin", instance: "worker", status: "offline" },
  ]
  const picked = resolveMonitorRunFollowUpTarget(
    { ai_analysis: { status: "completed", target_cluster: "zheyin", target_instance: "admin" } },
    [{ cluster: "zheyin", instance: "worker" }],
    targets,
    null,
  )
  assert.equal(picked?.key, "zheyin/admin")

  const fallback = resolveMonitorRunFollowUpTarget(
    {},
    [{ cluster: "zheyin", instance: "worker" }, { cluster: "zheyin", instance: "admin" }],
    targets,
    null,
  )
  assert.equal(fallback?.key, "zheyin/admin")
})

test("buildMonitorRunQuickPrompts adapts to abnormal vs healthy runs", () => {
  const abnormal = buildMonitorRunQuickPrompts(
    { id: "run_err", failed_checks: 3, warning_checks: 1, offline_targets: 0, skills: ["zjcm-website-inspect"] },
    ["浙音网站巡检"],
  )
  assert.equal(abnormal.length, 3)
  assert.match(abnormal[0].prompt, /run_err/)
  assert.match(abnormal[0].prompt, /浙音网站巡检/)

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
      skills: ["zjcm-website-inspect"],
      ai_analysis: { status: "completed", summary: "1. 总体定性：网关层 503" },
    },
    items: [],
    question: "排查 jwapp 503 根因",
    runTitle: "浙音全量网站巡检",
  })
  assert.match(withAnalysis, /排查 jwapp 503 根因/)
  assert.match(withAnalysis, /zjcm-website-inspect/)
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
        cluster: "zheyin",
        instance: "admin",
        asset_name: "jwapp.zjcm.edu.cn",
        status: "critical",
        reason: "HTTP 503",
        checks: [{ name: "可用性", status: "critical", detail: "503 Service Unavailable" }],
      },
    ],
    question: "帮我查一下",
  })
  assert.match(degraded, /jwapp\.zjcm\.edu\.cn/)
  assert.match(degraded, /503 Service Unavailable/)
})
