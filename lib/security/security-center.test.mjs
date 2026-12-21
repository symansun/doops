import assert from "node:assert/strict"
import test from "node:test"
import {
  aggregateSecurityPosture,
  buildSecurityAiAuditPrompt,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
} from "./security-center.ts"

const mockPluginState = {
  supported: true,
  configured: true,
  scenario_id: "all-in-one",
  revision: 1,
  customized: false,
  updated_by: "admin",
  updated_at_ms: 0,
  scenarios: [],
  stale_overrides: [],
  plugins: [
    {
      id: "skill.sec-alpha",
      tier: "declarative",
      skill_slug: "sec-alpha",
      scope: "system",
      builtin: true,
      name: "主机安全基线",
      description: "主机安全",
      category: "security",
      effective: true,
      scenario_default: true,
      override: null,
      dependencies: { skills: [], mcp: [] },
      manifest: {
        api_version: "doops.sh/v1alpha1",
        kind: "SkillPlugin",
        plugin: { id: "skill.sec-alpha", name: "主机安全基线", category: "security", icon: "shield", scenarios: [] },
        capabilities: { target_modes: ["linux"], companion_agent_skill: "dosecurity" },
        ui: { slots: {}, inputs: [], presets: [], views: [] },
      },
    },
    {
      id: "skill.sec-beta",
      tier: "declarative",
      skill_slug: "sec-beta",
      scope: "system",
      builtin: false,
      name: "外部代码安全",
      description: "代码安全报告",
      category: "security",
      effective: true,
      scenario_default: false,
      override: true,
      dependencies: { skills: [], mcp: [] },
    },
    {
      id: "skill.non-sec",
      tier: "declarative",
      skill_slug: "non-sec",
      scope: "system",
      builtin: true,
      name: "通用资源巡检",
      description: "非安全技能",
      category: "observability",
      effective: true,
      scenario_default: true,
      override: null,
      dependencies: { skills: [], mcp: [] },
    },
  ],
}

const mockPlatformSkills = [
  {
    slug: "sec-alpha",
    name: "主机安全基线",
    description: "主机安全",
    scope: "system",
    category: "security",
    enabled: true,
    file_count: 2,
    sha256: "abc",
    owner_id: "system",
    owner_name: "system",
    created_at_ms: 1,
    updated_at_ms: 1,
    run_count: 3,
    can_edit: false,
    can_delete: false,
  },
  {
    slug: "sec-appliance",
    name: "边界防火墙巡检",
    description: "自定义安全设备巡检",
    scope: "custom",
    category: "security",
    enabled: true,
    file_count: 1,
    sha256: "def",
    owner_id: "usr_1",
    owner_name: "admin",
    created_at_ms: 1,
    updated_at_ms: 1,
    run_count: 1,
    can_edit: true,
    can_delete: true,
  },
]

test("Given pluginState and platformSkills, When discovering DoSecurity skills dynamically, Then only category=security skills are returned across builtin, external, and custom origins", () => {
  const skills = discoverSecuritySkills(mockPluginState, mockPlatformSkills)
  assert.deepEqual(
    skills.map((s) => `${s.slug}:${s.origin}`),
    ["sec-alpha:builtin", "sec-beta:external", "sec-appliance:custom"],
  )
  assert.equal(skills.some((s) => s.slug === "non-sec"), false)
})

test("Given multi-skill security runs and details, When aggregating posture, Then findings deduplicate, coverage gaps stay explicit, and root-cause capped score reflects tiered Actuator severity", () => {
  const skills = discoverSecuritySkills(mockPluginState, mockPlatformSkills)
  const slugSet = new Set(skills.map((s) => s.slug))

  const runs = [
    {
      id: "run_old",
      trigger_kind: "scheduled",
      status: "warning",
      skills: ["sec-alpha"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 2,
      warning_checks: 1,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 2,
      started_at_ms: 1000,
      finished_at_ms: 2000,
      duration_ms: 1000,
    },
    {
      id: "run_new",
      trigger_kind: "scheduled",
      status: "warning",
      skills: ["sec-alpha"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 2,
      warning_checks: 1,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 2,
      started_at_ms: 3000,
      finished_at_ms: 4000,
      duration_ms: 1000,
    },
    {
      id: "run_other",
      trigger_kind: "manual",
      status: "success",
      skills: ["non-sec"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 1,
      warning_checks: 0,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 1,
      started_at_ms: 5000,
      finished_at_ms: 6000,
      duration_ms: 1000,
    },
  ]

  assert.deepEqual(selectLatestRunIdsPerSkill(runs, slugSet), ["run_new"])

  const runDetails = [
    {
      run: runs[1],
      items: [
        {
          id: 1,
          run_id: "run_new",
          cluster: "cluster-a",
          instance: "node-a",
          asset_id: "cluster-a/node-a",
          asset_name: "cluster-a/node-a",
          asset_kind: "skill",
          strategy: "skill:sec-alpha",
          collector_method: "agent_skill",
          status: "warning",
          started_at_ms: 3000,
          finished_at_ms: 4000,
          duration_ms: 1000,
          metrics: {},
          checks: [],
          artifact_json: {
            findings: [
              {
                id: "SEC-ACT-001",
                severity: "low",
                root_cause: "spring-actuator-low",
                title: "SpringBoot Actuator /actuator/health 接口未授权访问",
                asset: "https://portal.example.edu/actuator/health",
                evidence: "GET /actuator/health HTTP 200; rule=spring-actuator-low",
                recommendation: "在 Nginx 阻断 /actuator 访问",
                priority: "P3",
              },
              {
                id: "SEC-ACT-001-DUP",
                severity: "low",
                root_cause: "spring-actuator-low",
                title: "SpringBoot Actuator /actuator/health 接口未授权访问",
                asset: "https://portal.example.edu/actuator/health",
                evidence: "duplicate item",
                recommendation: "在 Nginx 阻断 /actuator 访问",
                priority: "P3",
              },
            ],
            coverage_gaps: [
              {
                module: "nuclei-templates",
                reason: "未安装 nuclei",
                impact: "仅完成内置零依赖暴露面检查",
              },
            ],
          },
        },
      ],
    },
  ]

  const posture = aggregateSecurityPosture({
    skills,
    schedules: [
      {
        id: "sched_1",
        name: "每日暴露面巡检",
        description: "",
        enabled: true,
        scope_mode: "all_online",
        targets: [],
        tags: [],
        skills: ["sec-alpha"],
        thresholds: {},
        interval_seconds: 86400,
        next_run_at_ms: 0,
        last_run_at_ms: 4000,
        created_at: "",
        updated_at: "",
      },
    ],
    runs,
    runDetails,
  })

  assert.equal(posture.findings.length, 1, "duplicate finding on same asset/title/root_cause should merge")
  assert.equal(posture.coverageGaps.length, 1)
  assert.equal(posture.scoreSummary.score, 95, "single spring-actuator-low deducts 5 points cleanly")
  assert.equal(posture.scoreSummary.grade, "A")
  assert.equal(posture.activeScheduleCount, 1)
  assert.equal(posture.scannedTargetCount, 1)

  const prompt = buildSecurityAiAuditPrompt({ targetLabel: "cluster-a/node-a", posture })
  assert.match(prompt, /dosecurity/)
  assert.match(prompt, /五层纵深/)
})
