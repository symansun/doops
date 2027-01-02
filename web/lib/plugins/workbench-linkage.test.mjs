import assert from "node:assert/strict"
import test from "node:test"
import {
  extractItemFailureMessage,
  formatScheduleScopeSummary,
  hydratePluginInputs,
  isExecutionFailureItem,
  isRunUsableForFallback,
  resolveBoundTargetScope,
  selectBoundPluginSchedule,
  shouldExecuteViaBoundSchedule,
} from "./workbench-linkage.ts"

const sampleInputs = [
  { key: "PROXY_CREDENTIAL", label: "网关凭据", type: "credential_ref", required: true },
  { key: "EXTERNAL_SITE_WARN", label: "外网可见站点告警阈值", type: "number", default: 60 },
  { key: "CHECK_PORTS", label: "端口探活", type: "boolean", default: true },
]

test("Given bound plugin schedules, When selecting primary schedule and hydrating form inputs, Then single-skill enabled schedule credentials and target pre-fill automatically", () => {
  const schedules = [
    {
      id: "sched_multi",
      name: "综合巡检",
      enabled: true,
      scope_mode: "all_online",
      targets: [],
      tags: [],
      skills: ["inspect-host", "edge-reverse-proxy"],
      interval_seconds: 3600,
    },
    {
      id: "sched_proxy",
      name: "边缘反向代理定时巡检",
      enabled: true,
      scope_mode: "targets",
      targets: [{ cluster: "prod", instance: "gw-1" }],
      tags: [],
      skills: ["edge-reverse-proxy"],
      interval_seconds: 900,
      inputs: { PROXY_CREDENTIAL: "edge-proxy-cred", EXTERNAL_SITE_WARN: 80, CHECK_PORTS: false },
    },
  ]

  const picked = selectBoundPluginSchedule(schedules, "edge-reverse-proxy")
  assert.equal(picked.primary?.id, "sched_proxy")
  assert.equal(picked.all.length, 2)

  const hydrated = hydratePluginInputs(sampleInputs, { schedule: picked.primary })
  assert.deepEqual(hydrated, {
    PROXY_CREDENTIAL: "edge-proxy-cred",
    EXTERNAL_SITE_WARN: 80,
    CHECK_PORTS: false,
  })

  assert.equal(
    resolveBoundTargetScope(picked.primary, ["prod/gw-1", "prod/gw-2"]),
    "prod/gw-1",
  )
  assert.equal(
    shouldExecuteViaBoundSchedule({
      schedule: picked.primary,
      skillSlug: "edge-reverse-proxy",
      targetScope: "prod/gw-1",
    }),
    true,
  )
  assert.equal(
    shouldExecuteViaBoundSchedule({
      schedule: picked.primary,
      skillSlug: "edge-reverse-proxy",
      targetScope: "prod/gw-2",
    }),
    false,
  )
})

test("Given an ssh_machines bound schedule (e.g. data-security-platform), When refreshing from plugin workbench, Then manual refresh preserves ssh_machines schedule mode", () => {
  const sched = {
    id: "sched_dsc",
    name: "数据安全平台每日采集",
    enabled: true,
    scope_mode: "ssh_machines",
    targets: [],
    tags: [],
    machine_ids: ["host-app-01"],
    skills: ["data-security-platform"],
    interval_seconds: 86400,
    inputs: { CHECK_PORTS: true },
  }
  assert.equal(
    shouldExecuteViaBoundSchedule({
      schedule: sched,
      skillSlug: "data-security-platform",
      targetScope: "prod/gw-1",
    }),
    true,
  )
  assert.equal(formatScheduleScopeSummary(sched), "受管 SSH 主机 (1 台)")
})

test("Given no bound schedule but a previous run with evidence.inputs, When hydrating inputs, Then evidence inputs pre-fill before manifest defaults", () => {
  const hydrated = hydratePluginInputs(sampleInputs, {
    schedule: null,
    latestItem: {
      id: 1,
      run_id: "run_1",
      cluster: "prod",
      instance: "gw-1",
      asset_id: "edge-reverse-proxy",
      asset_name: "edge-reverse-proxy",
      asset_kind: "skill",
      strategy: "skill:edge-reverse-proxy",
      status: "error",
      reason: "skill_sync_failed",
      started_at_ms: 1,
      finished_at_ms: 2,
      duration_ms: 1,
      metrics: {},
      checks: [],
      evidence: { inputs: { PROXY_CREDENTIAL: "edge-proxy-cred" } },
    },
  })
  assert.equal(hydrated.PROXY_CREDENTIAL, "edge-proxy-cred")
  assert.equal(hydrated.EXTERNAL_SITE_WARN, 60)
  assert.equal(hydrated.CHECK_PORTS, true)
})

test("Given an execution-failed item like skill_sync_failed target busy, When evaluating failure banner and fallback eligibility, Then exact check detail is surfaced and previous good run qualifies", () => {
  const failedItem = {
    id: 1,
    run_id: "run_fail",
    cluster: "prod",
    instance: "gw-1",
    asset_id: "edge-firewall",
    asset_name: "edge-firewall",
    asset_kind: "skill",
    strategy: "skill:edge-firewall",
    status: "error",
    reason: "skill_sync_failed",
    started_at_ms: 1,
    finished_at_ms: 28,
    duration_ms: 27,
    metrics: {},
    checks: [
      {
        id: "skill.sync",
        name: "edge-firewall · 同步下发",
        category: "security",
        status: "critical",
        value: "同步失败",
        detail: "无法将 Skill 同步至目标 Agent：target busy",
      },
    ],
  }
  assert.equal(isExecutionFailureItem(failedItem), true)
  assert.equal(
    extractItemFailureMessage(failedItem),
    "edge-firewall · 同步下发：无法将 Skill 同步至目标 Agent：target busy",
  )

  const businessCriticalItem = { ...failedItem, status: "critical", reason: undefined }
  assert.equal(isExecutionFailureItem(businessCriticalItem), false)

  assert.equal(isRunUsableForFallback({ status: "failed" }), false)
  assert.equal(isRunUsableForFallback({ status: "error" }), false)
  assert.equal(isRunUsableForFallback({ status: "running" }), false)
  assert.equal(isRunUsableForFallback({ status: "success" }), true)
  assert.equal(isRunUsableForFallback({ status: "warning" }), true)
  assert.equal(isRunUsableForFallback({ status: "critical" }), true)
})
