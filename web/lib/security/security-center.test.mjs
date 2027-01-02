import assert from "node:assert/strict"
import { readdirSync, readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import test from "node:test"
import { fileURLToPath } from "node:url"
import { buildSecurityAssetContext } from "./asset-context.ts"
import { toSecurityNavBadge } from "./security-brief.ts"
import {
  aggregateSecurityPosture,
  buildSecurityAiAuditPrompt,
  buildSecurityAiPlaybookPrompt,
  buildSecurityExecutiveBrief,
  classifySecurityPillar,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
  sliceSecurityPosture,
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
      id: "skill.sec-surface",
      tier: "declarative",
      skill_slug: "sec-surface",
      scope: "system",
      builtin: true,
      name: "关注漏洞与暴露面扫描",
      description: "Web 暴露面与关注规则",
      category: "security",
      effective: true,
      scenario_default: true,
      override: null,
      dependencies: { skills: [], mcp: [] },
      manifest: {
        api_version: "doops.sh/v1alpha1",
        kind: "SkillPlugin",
        plugin: {
          id: "skill.sec-surface",
          name: "关注漏洞与暴露面扫描",
          category: "security",
          pillar: "surface",
          icon: "radar",
          scenarios: [],
        },
        capabilities: { target_modes: ["linux"], catalog_inputs: ["website_urls"] },
        catalog_schemas: [
          {
            key: "focus_rules",
            label: "关注 Web 漏洞规则",
            env_var: "DOOPS_PLUGIN_SURFACE_FOCUS_RULES",
            primary_field: "probe_path",
            fields: [{ key: "probe_path", label: "探测路径", type: "path" }],
          },
        ],
        ui: { slots: {}, inputs: [], presets: [], views: [] },
      },
    },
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
        plugin: {
          id: "skill.sec-alpha",
          name: "主机安全基线",
          category: "security",
          pillar: "runtime",
          icon: "shield",
          scenarios: [],
        },
        capabilities: { target_modes: ["linux"] },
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
      manifest: {
        api_version: "doops.sh/v1alpha1",
        kind: "SkillPlugin",
        plugin: {
          id: "skill.sec-beta",
          name: "外部代码安全",
          category: "security",
          pillar: "code",
          icon: "shield",
          scenarios: [],
        },
        capabilities: { target_modes: ["linux"] },
        ui: { slots: {}, inputs: [{ key: "REPOSITORY_VERSION", label: "仓库", type: "repository_version", required: true }], presets: [], views: [] },
      },
    },
    {
      id: "skill.sec-proxy",
      tier: "declarative",
      skill_slug: "sec-proxy",
      scope: "system",
      builtin: false,
      name: "应用交付反向代理",
      description: "外网暴露面与流量态势",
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

test("Given pluginState and platformSkills, When discovering DoSecurity skills dynamically, Then all 4 security pillars classify cleanly without hardcoded builtin slugs", () => {
  const skills = discoverSecuritySkills(mockPluginState, mockPlatformSkills)
  assert.deepEqual(
    skills.map((s) => `${s.slug}:${s.pillar}:${s.origin}`),
    [
      "sec-surface:surface:builtin",
      "sec-alpha:runtime:builtin",
      "sec-beta:code:external",
      "sec-proxy:defense:external",
      "sec-appliance:defense:custom",
    ],
  )
  assert.equal(skills.some((s) => s.slug === "non-sec"), false)
  assert.equal(skills[0].catalogSchemas.length, 1)
  assert.equal(classifySecurityPillar(mockPluginState.plugins[3]), "defense")
})

test("Given multi-pillar security runs and lightweight CMDB asset context, When aggregating posture, Then surfaces show only security risk objects without duplicating full CMDB machine/website ledgers", () => {
  const skills = discoverSecuritySkills(mockPluginState, mockPlatformSkills)
  const slugSet = new Set(skills.map((s) => s.slug))

  const runs = [
    {
      id: "run_surface",
      trigger_kind: "scheduled",
      status: "critical",
      skills: ["sec-surface"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 2,
      warning_checks: 1,
      failed_checks: 1,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 4,
      started_at_ms: 3000,
      finished_at_ms: 4000,
      duration_ms: 1000,
    },
    {
      id: "run_proxy",
      trigger_kind: "scheduled",
      status: "warning",
      skills: ["sec-proxy"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 2,
      warning_checks: 1,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 3,
      started_at_ms: 4500,
      finished_at_ms: 5000,
      duration_ms: 500,
    },
    {
      id: "run_host",
      trigger_kind: "scheduled",
      status: "warning",
      skills: ["sec-alpha"],
      total_targets: 1,
      total_assets: 1,
      passed_checks: 4,
      warning_checks: 1,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 3,
      started_at_ms: 5100,
      finished_at_ms: 5500,
      duration_ms: 400,
    },
  ]

  assert.deepEqual(selectLatestRunIdsPerSkill(runs, slugSet), ["run_host", "run_proxy", "run_surface"])

  const runDetails = [
    {
      run: runs[0],
      items: [
        {
          id: 1,
          run_id: "run_surface",
          cluster: "cluster-a",
          instance: "node-a",
          asset_id: "cluster-a/node-a",
          asset_name: "cluster-a/node-a",
          asset_kind: "skill",
          strategy: "skill:sec-surface",
          collector_method: "agent_skill",
          status: "critical",
          started_at_ms: 3000,
          finished_at_ms: 4000,
          duration_ms: 1000,
          metrics: {},
          checks: [],
          artifact_json: {
            metrics: [{ key: "surface_risk_total", label: "安全风险合计", value: 2, unit: "项", status: "critical" }],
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
                id: "SEC-WL-002",
                severity: "high",
                root_cause: "custom-focus-rule",
                title: "关注漏洞规则命中：调试接口暴露",
                asset: "https://portal.example.edu/api/debug",
                evidence: "GET /api/debug HTTP 200",
                recommendation: "立即下线或网关拦截",
                priority: "P1",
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
    {
      run: runs[1],
      items: [
        {
          id: 2,
          run_id: "run_proxy",
          cluster: "cluster-a",
          instance: "node-a",
          asset_id: "cluster-a/node-a",
          asset_name: "cluster-a/node-a",
          asset_kind: "skill",
          strategy: "skill:sec-proxy",
          collector_method: "agent_skill",
          status: "warning",
          started_at_ms: 4500,
          finished_at_ms: 5000,
          duration_ms: 500,
          metrics: {},
          checks: [],
          artifact_json: {
            metrics: [
              { key: "wrd_day_pv", label: "今日访问量", value: 12500, unit: "PV", status: "pass" },
              { key: "wrd_sites_external", label: "外网可见站点", value: 1, unit: "个", status: "warning" },
            ],
            checks: [
              { id: "wrd.external", name: "外网暴露面超阈值", status: "warning", value: "69个", detail: "请定期收敛外网暴露站点" },
            ],
            external_sites: [
              { name: "统一门户", domain: "portal.example.edu", exposure: "外网可见", strategy: "内外网直接访问", group: "信息中心" },
            ],
            top_sites: [
              { name: "统一门户", domain: "portal.example.edu", today_pv: 12500, today_uv: 3200 },
            ],
          },
        },
      ],
    },
    {
      run: runs[2],
      items: [
        {
          id: 3,
          run_id: "run_host",
          cluster: "cluster-a",
          instance: "node-a",
          asset_id: "host-01",
          asset_name: "门户应用机",
          asset_kind: "machine",
          strategy: "skill:sec-alpha",
          collector_method: "ssh",
          status: "warning",
          started_at_ms: 5100,
          finished_at_ms: 5500,
          duration_ms: 400,
          metrics: {},
          checks: [],
          artifact_json: {
            findings: [
              {
                id: "SEC-SSH-001",
                severity: "medium",
                root_cause: "ssh",
                title: "SSH 允许口令登录",
                asset: "10.0.0.21",
                evidence: "PasswordAuthentication yes on 10.0.0.21",
                recommendation: "关闭口令登录并改用受管密钥",
                priority: "P2",
              },
            ],
          },
        },
      ],
    },
  ]

  const assetContext = buildSecurityAssetContext({
    machines: [
      {
        asset_id: "host-01",
        name: "门户应用机",
        kind: "vm",
        address: "10.0.0.21",
        os: "linux",
        owner: "信息中心",
        active: true,
        tags: ["重点资产", "sys:portal"],
        ssh_credential: { credential_name: "ssh-host-01" },
      },
      {
        asset_id: "host-02",
        name: "未覆盖机器",
        kind: "vm",
        address: "10.0.0.22",
        os: "windows",
        owner: "教务处",
        active: true,
        tags: [],
      },
    ],
    systems: [
      {
        asset_id: "sys-portal",
        name: "统一门户",
        owner: "信息中心",
        active: true,
        revision: 1,
        deployments: [{ cluster: "cluster-a", instance: "node-a", namespace: "portal", application: "portal", database: "", verified_at: "" }],
        websites: [
          { name: "统一门户", scheme: "https", domain: "portal.example.edu", path: "/", tags: ["重点资产", "官网"] },
        ],
      },
      {
        asset_id: "sys-intranet",
        name: "纯内网健康系统",
        owner: "后勤处",
        active: true,
        revision: 1,
        deployments: [],
        websites: [
          { name: "纯内网健康站点", scheme: "https", domain: "intranet-ok.example.edu", path: "/", tags: ["仅内网"] },
        ],
      },
    ],
    repositoryCount: 3,
  })

  const posture = aggregateSecurityPosture({
    skills,
    schedules: [],
    runs,
    runDetails,
    assetContext,
  })

  // 4 pillars are always represented cleanly
  assert.equal(posture.pillars.length, 4)

  // Web exposures contain ONLY external-facing or finding-bearing websites (healthy internal sites stay in DoOps CMDB)
  assert.equal(posture.surfaces.webExposures.length, 1)
  assert.equal(posture.surfaces.webExposures[0].domain, "portal.example.edu")
  assert.equal(posture.surfaces.webExposures[0].exposure, "external")
  assert.equal(posture.surfaces.webExposures[0].todayPv, 12500)
  assert.equal(posture.surfaces.webExposures[0].isKeyAsset, true)
  assert.equal(posture.surfaces.webExposures[0].findingCount, 2)

  // At-risk hosts contain ONLY hosts with security findings — NEVER dump uncovered/healthy CMDB machines!
  assert.equal(posture.surfaces.hostRisks.length, 1)
  assert.equal(posture.surfaces.hostRisks[0].machineAssetId, "host-01")
  assert.equal(posture.surfaces.hostRisks[0].findingCount, 1)
  assert.equal(posture.surfaces.hostRisks[0].runtimeFindingCount, 1)
  assert.equal(posture.surfaces.coverage.totalHostsInCmdb, 2)
  assert.equal(posture.surfaces.coverage.scannedHosts, 1)
  assert.equal(posture.surfaces.coverage.atRiskHosts, 1)
  assert.equal(posture.surfaces.coverage.totalWebsitesInCmdb, 2)
  assert.equal(posture.surfaces.coverage.externalExposedWebsites, 1)
  assert.equal(posture.surfaces.coverage.atRiskWebsites, 1)
  assert.equal(posture.surfaces.coverage.totalSystemsInCmdb, 2)
  assert.equal(posture.surfaces.coverage.totalRepositoriesInCmdb, 3)

  // At-risk systems contain ONLY systems with security findings and merge web + host risks cleanly
  assert.equal(posture.surfaces.systemRisks.length, 1)
  assert.equal(posture.surfaces.systemRisks[0].systemName, "统一门户")
  assert.equal(posture.surfaces.systemRisks[0].webFindingCount, 2)
  assert.equal(posture.surfaces.systemRisks[0].hostFindingCount, 1)
  assert.equal(posture.surfaces.systemRisks[0].totalFindingCount, 3)

  // Defense dimension captures proxy KPI & promoted warning check
  assert.ok(posture.surfaces.defenses.some((d) => d.slug === "sec-proxy" && d.metrics.length >= 2))

  // Urgent queue ranks high + key-asset + external-exposed finding #1
  assert.equal(posture.urgentQueue[0].root_cause, "custom-focus-rule")
  assert.equal(posture.urgentQueue[0].isKeyAsset, true)
  assert.equal(posture.urgentQueue[0].externalExposed, true)

  // Owner leaderboard attributes risks to 信息中心 (risk-driven, not CMDB counts)
  assert.equal(posture.ownerLeaderboard[0].owner, "信息中心")
  assert.ok(posture.ownerLeaderboard[0].affectedObjects >= 1)
  assert.ok(posture.ownerLeaderboard[0].criticalHighCount >= 1)
  assert.ok(posture.ownerLeaderboard[0].keyAssetFindingCount >= 1)

  // Authorized owners & systems include zero-finding CMDB entries with exact per-owner scanned host denominators
  assert.equal(posture.availableOwners.includes("信息中心"), true)
  assert.equal(posture.availableOwners.includes("教务处"), true)
  assert.equal(posture.availableOwners.includes("后勤处"), true)
  assert.deepEqual(posture.availableSystems, ["纯内网健康系统", "统一门户"])
  assert.deepEqual(posture.ownerAssetCounts["信息中心"], { systems: 1, websites: 1, hosts: 1, scannedHosts: 1 })
  assert.deepEqual(posture.ownerAssetCounts["教务处"], { systems: 0, websites: 0, hosts: 1, scannedHosts: 0 })

  // Slicing posture by pillar isolates surface findings, pillars, and non-runtime denominators
  const surfaceSlice = sliceSecurityPosture(posture, { pillar: "surface" })
  assert.equal(surfaceSlice.findings.every((f) => f.pillar === "surface"), true)
  assert.equal(surfaceSlice.findings.length, 2)
  assert.deepEqual(surfaceSlice.pillars.map((p) => p.pillar), ["surface"])
  assert.equal(surfaceSlice.surfaces.coverage.totalHostsInCmdb, 0)
  assert.equal(surfaceSlice.surfaces.coverage.scannedHosts, 0)

  // Slicing by an unrun pillar clears scannedTargetCount & lastCollectedAtMs
  const codeSlice = sliceSecurityPosture(posture, { pillar: "code" })
  assert.equal(codeSlice.scannedTargetCount, 0)
  assert.equal(codeSlice.lastCollectedAtMs, 0)

  // Slicing by a department whose host was never scanned preserves 0/1 scanned host coverage (never leaks global 1/2)
  const eduDeptSlice = sliceSecurityPosture(posture, { owner: "教务处" })
  assert.equal(eduDeptSlice.findings.length, 0)
  assert.equal(eduDeptSlice.surfaces.coverage.totalHostsInCmdb, 1)
  assert.equal(eduDeptSlice.surfaces.coverage.scannedHosts, 0)
  assert.equal(eduDeptSlice.surfaces.webExposures.length, 0)

  // Slicing by a department with scanned host keeps exact 1/1 host coverage and scopes web exposures
  const infoDeptSlice = sliceSecurityPosture(posture, { owner: "信息中心" })
  assert.equal(infoDeptSlice.surfaces.coverage.totalHostsInCmdb, 1)
  assert.equal(infoDeptSlice.surfaces.coverage.scannedHosts, 1)
  assert.equal(infoDeptSlice.surfaces.webExposures.length, 1)

  // Slicing by a zero-finding CMDB system scopes webExposures & coverage cleanly
  const intranetSlice = sliceSecurityPosture(posture, { systemName: "纯内网健康系统" })
  assert.equal(intranetSlice.findings.length, 0)
  assert.equal(intranetSlice.surfaces.coverage.totalWebsitesInCmdb, 1)
  assert.equal(intranetSlice.surfaces.webExposures.length, 0)

  // AI prompts include context and flexible read-only / approval guardrails
  const auditPrompt = buildSecurityAiAuditPrompt({ posture, focusFinding: posture.urgentQueue[0] })
  assert.match(auditPrompt, /重点资产/)
  assert.match(auditPrompt, /外网可见/)
  assert.match(auditPrompt, /快速只读复核/)
  assert.match(auditPrompt, /不要机械走完整套五层审计流程/)

  const triagePrompt = buildSecurityAiPlaybookPrompt({
    kind: "report_triage",
    posture,
    reportText: "上级通报：portal.example.edu 存在 /api/debug 未授权暴露",
  })
  assert.match(triagePrompt, /mcp_doops_inventory_search/)
  assert.match(triagePrompt, /portal\.example\.edu/)

  const emgPrompt = buildSecurityAiPlaybookPrompt({
    kind: "emergency_response",
    posture,
    assetContext: "统一门户 (portal.example.edu)",
  })
  assert.match(emgPrompt, /--apply/)
  assert.match(emgPrompt, /回滚/)

  // Executive brief & sidebar nav badge surface top concrete risk without noise
  const brief = buildSecurityExecutiveBrief(posture)
  assert.equal(brief.level, "critical")
  assert.equal(brief.criticalHighCount, 1)
  assert.match(brief.headline, /统一门户/)
  assert.equal(brief.topUrgent[0].root_cause, "custom-focus-rule")

  const dangerBadge = toSecurityNavBadge({
    ...brief,
    topItems: [],
  })
  assert.deepEqual(dangerBadge, {
    count: 1,
    tone: "danger",
    label: "安全中心有 1 项严重/高危风险待处置",
  })
  assert.deepEqual(
    toSecurityNavBadge({
      ...brief,
      level: "warning",
      criticalHighCount: 0,
      totalFindings: 2,
      topItems: [],
    }),
    {
      count: 2,
      tone: "warning",
      label: "安全中心有 2 项告警或防线异常待处理",
    },
  )
  assert.equal(
    toSecurityNavBadge({
      ...brief,
      level: "healthy",
      criticalHighCount: 0,
      totalFindings: 0,
      topItems: [],
    }),
    null,
  )

  const emptyPosture = aggregateSecurityPosture({
    skills,
    schedules: [],
    runs: [],
    runDetails: [],
  })
  const uncoveredBrief = buildSecurityExecutiveBrief(emptyPosture)
  assert.equal(uncoveredBrief.level, "uncovered")
  assert.match(uncoveredBrief.headline, /尚未完成首轮安全巡检/)

  // Incomplete coverage must NEVER report fake green A-grade 100
  const lowCoveragePosture = aggregateSecurityPosture({
    skills: [skills[0], skills[1]],
    schedules: [],
    runs: [runs[2]],
    runDetails: [
      {
        run: runs[2],
        items: [
          {
            id: 99,
            run_id: runs[2].id,
            cluster: "cluster-a",
            instance: "node-a",
            asset_id: "host-01",
            asset_name: "host-01",
            asset_kind: "machine",
            strategy: "skill:sec-alpha",
            collector_method: "ssh",
            status: "pass",
            started_at_ms: 5100,
            finished_at_ms: 5500,
            duration_ms: 400,
            metrics: {},
            checks: [],
            artifact_json: { findings: [] },
          },
        ],
      },
    ],
    assetContext: buildSecurityAssetContext({
      machines: [
        { asset_id: "h1", name: "m1", kind: "vm", address: "10.0.0.1", os: "linux", active: true, tags: [] },
        { asset_id: "h2", name: "m2", kind: "vm", address: "10.0.0.2", os: "linux", active: true, tags: [] },
        { asset_id: "h3", name: "m3", kind: "vm", address: "10.0.0.3", os: "linux", active: true, tags: [] },
      ],
      systems: [],
    }),
  })
  const incompleteBrief = buildSecurityExecutiveBrief(lowCoveragePosture)
  assert.equal(incompleteBrief.level, "incomplete")
  assert.match(incompleteBrief.headline, /评估不完整/)
  assert.ok(incompleteBrief.incompleteReasons.some((r) => r.includes("1/3")))

  // Defense pillar headline metrics must filter out generic host CPU/memory noise
  const defenseNoisyPosture = aggregateSecurityPosture({
    skills: [skills[3]],
    schedules: [],
    runs: [runs[1]],
    runDetails: [
      {
        run: runs[1],
        items: [
          {
            id: 100,
            run_id: runs[1].id,
            cluster: "cluster-a",
            instance: "node-a",
            asset_id: "sec-proxy",
            asset_name: "sec-proxy",
            asset_kind: "skill",
            strategy: "skill:sec-proxy",
            collector_method: "agent_skill",
            status: "pass",
            started_at_ms: 4500,
            finished_at_ms: 5000,
            duration_ms: 500,
            metrics: {},
            checks: [],
            artifact_json: {
              metrics: [
                { key: "cpu_pct", label: "CPU 使用率", value: 4, unit: "%", status: "pass" },
                { key: "memory_pct", label: "内存使用率", value: 70, unit: "%", status: "pass" },
                { key: "ssd_pct", label: "SSD 使用率", value: 28, unit: "%", status: "pass" },
                { key: "wrd_day_pv", label: "今日访问量", value: 12500, unit: "PV", status: "pass" },
              ],
            },
          },
        ],
      },
    ],
  })
  const defensePillar = defenseNoisyPosture.pillars.find((p) => p.pillar === "defense")
  assert.equal(defensePillar?.headlineMetrics.length, 1)
  assert.equal(defensePillar?.headlineMetrics[0].key, "wrd_day_pv")

  // Failed skill runs surface failedSkillCount cleanly on their pillar so Overview never mislabels them as 0-finding "待治理"
  const failedRun = {
    ...runs[0],
    id: "run_surface_failed",
    status: "failed",
    started_at_ms: 9000,
    finished_at_ms: 9100,
  }
  const failedPillarPosture = aggregateSecurityPosture({
    skills: [skills[0]],
    schedules: [],
    runs: [failedRun],
    runDetails: [],
  })
  const failedSurfacePillar = failedPillarPosture.pillars.find((p) => p.pillar === "surface")
  assert.equal(failedSurfacePillar?.failedSkillCount, 1)
  assert.equal(failedSurfacePillar?.findingCount, 0)
  assert.equal(failedSurfacePillar?.status, "warning")
})

test("Given DoSecurity module boundary rules, When auditing security lib and components, Then only lib/security/asset-context.ts may import lib/assets", () => {
  const securityLibDir = dirname(fileURLToPath(import.meta.url))
  const repoRoot = join(securityLibDir, "..", "..")
  const securityComponentsDir = join(repoRoot, "components", "security")
  const directAssetsImport = /from\s+["'][^"']*\/assets(?:\.ts)?["']/

  for (const file of readdirSync(securityLibDir)) {
    if (!file.endsWith(".ts") || file === "asset-context.ts") continue
    const src = readFileSync(join(securityLibDir, file), "utf8")
    assert.equal(
      directAssetsImport.test(src),
      false,
      `lib/security/${file} must not import lib/assets directly; use lib/security/asset-context.ts`,
    )
  }

  for (const file of readdirSync(securityComponentsDir)) {
    if (!file.endsWith(".tsx") && !file.endsWith(".ts")) continue
    const src = readFileSync(join(securityComponentsDir, file), "utf8")
    assert.equal(
      directAssetsImport.test(src),
      false,
      `components/security/${file} must not import lib/assets directly; use fetchSecurityAssetContext and deep links`,
    )
  }
})

test("selectLatestRunIdsPerSkill retains broader multi-host scheduled run alongside a newer single-host check, and runtime pillar promotes warning checks", () => {
  const slugs = new Set(["host-security"])
  const runs = [
    {
      id: "run_single_manual",
      schedule_id: "sched_manual",
      schedule_name: "单机复测",
      skills: ["host-security"],
      trigger: "manual",
      status: "success",
      total_targets: 1,
      passed_checks: 5,
      warning_checks: 0,
      failed_checks: 0,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 1,
      started_at_ms: 9000,
      finished_at_ms: 9500,
      duration_ms: 500,
    },
    {
      id: "run_fleet_daily",
      schedule_id: "sched_daily",
      schedule_name: "全量主机安全巡检",
      skills: ["host-security"],
      trigger: "schedule",
      status: "critical",
      total_targets: 110,
      passed_checks: 400,
      warning_checks: 50,
      failed_checks: 11,
      skipped_checks: 0,
      offline_targets: 0,
      metrics_written: 110,
      started_at_ms: 4000,
      finished_at_ms: 5000,
      duration_ms: 1000,
    },
  ]

  assert.deepEqual(selectLatestRunIdsPerSkill(runs, slugs, 10), ["run_single_manual", "run_fleet_daily"])

  const runtimeSkill = {
    slug: "host-security",
    pluginId: "skill.host-security",
    name: "主机安全治理",
    description: "主机安全检查",
    origin: "builtin",
    pillar: "runtime",
    enabled: true,
    effective: true,
    hasWorkbench: true,
    targetModes: ["linux"],
    catalogSchemas: [],
    scheduleCount: 1,
    activeScheduleCount: 1,
    latestRun: null,
    latestMetrics: [],
    findingCount: 0,
    criticalHighCount: 0,
    gapCount: 0,
  }
  const posture = aggregateSecurityPosture({
    skills: [runtimeSkill],
    schedules: [],
    runs,
    runDetails: [
      {
        run: runs[1],
        items: [
          {
            id: 201,
            run_id: "run_fleet_daily",
            cluster: "ops",
            instance: "admin",
            asset_id: "host-posix-1",
            asset_name: "host-posix-1",
            asset_kind: "machine",
            strategy: "skill:host-security",
            collector_method: "ssh",
            status: "warning",
            started_at_ms: 4100,
            finished_at_ms: 4200,
            duration_ms: 100,
            metrics: {},
            checks: [],
            artifact_json: {
              metrics: [
                { key: "risk_total", label: "风险项合计", value: 0, unit: "项", status: "pass" },
                { key: "scanned_hosts", label: "已扫描主机", value: 111, unit: "台", status: "pass" },
              ],
              checks: [
                { id: "sec.ssh", name: "SSH 加固配置基线", status: "warning", value: "2 项缺口", detail: "PermitRootLogin=yes" },
              ],
              findings: [],
            },
          },
        ],
      },
    ],
  })
  assert.equal(posture.findings.length, 1)
  assert.equal(posture.findings[0].root_cause, "host-security-baseline")
  assert.equal(posture.findings[0].pillar, "runtime")
  const runtimePillar = posture.pillars.find((p) => p.pillar === "runtime")
  assert.equal(runtimePillar?.headlineMetrics.some((m) => m.key === "risk_total"), false)
  assert.equal(runtimePillar?.headlineMetrics[0]?.key, "scanned_hosts")
})

test("aggregateSecurityPosture collapses historical /opt 0o777 floods, excludes self agent container, shows host IP, and ranks real risks above hygiene", () => {
  const runtimeSkill = {
    slug: "host-security",
    pluginId: "skill.host-security",
    name: "主机安全治理",
    description: "主机安全检查",
    origin: "builtin",
    pillar: "runtime",
    enabled: true,
    effective: true,
    hasWorkbench: true,
    targetModes: ["linux"],
    catalogSchemas: [],
    scheduleCount: 1,
    activeScheduleCount: 1,
    latestRun: null,
    latestMetrics: [],
    findingCount: 0,
    criticalHighCount: 0,
    gapCount: 0,
  }
  const run = {
    id: "run_hist_fs_perm",
    schedule_id: "sched_daily",
    schedule_name: "全量主机安全巡检",
    skills: ["host-security"],
    trigger: "schedule",
    status: "critical",
    total_targets: 3,
    passed_checks: 10,
    warning_checks: 3,
    failed_checks: 5,
    skipped_checks: 0,
    offline_targets: 0,
    metrics_written: 3,
    started_at_ms: 4000,
    finished_at_ms: 5000,
    duration_ms: 1000,
  }
  const posture = aggregateSecurityPosture({
    skills: [runtimeSkill],
    schedules: [],
    runs: [run],
    runDetails: [
      {
        run,
        items: [
          {
            id: 1,
            run_id: run.id,
            cluster: "ops",
            instance: "admin",
            asset_id: "host-vendor",
            asset_name: "198.51.100.10",
            asset_kind: "machine",
            strategy: "skill:host-security",
            collector_method: "ssh",
            status: "critical",
            started_at_ms: 4100,
            finished_at_ms: 4200,
            duration_ms: 100,
            metrics: {},
            checks: [],
            artifact_json: {
              findings: [
                ...["INSTALL", "Module.symvers", "pkgbin", "pkgbin.cfg", "pkgbin.service"].map((name, i) => ({
                  id: `F-${i + 1}`,
                  category: "permissions",
                  severity: "critical",
                  confidence: "confirmed",
                  comm: "fs-perm",
                  reason: `文件存在全局可写权限（0o777）：/opt/vendorpack/${name}`,
                })),
                {
                  id: "F-SELF",
                  category: "permissions",
                  severity: "warning",
                  confidence: "confirmed",
                  comm: "k8s_agent_doops-agent-admin-abc_doops-system",
                  reason: "容器 k8s_agent_doops-agent-admin-abc_doops-system 将敏感管理/数据库端口 3000 暴露至 0.0.0.0",
                },
                {
                  id: "F-SOCK",
                  category: "permissions",
                  severity: "warning",
                  confidence: "confirmed",
                  comm: "autoheal",
                  reason: "容器 autoheal 以可写方式挂载 /var/run/docker.sock（存在容器逃逸风险）",
                },
                {
                  id: "F-DB",
                  category: "permissions",
                  severity: "warning",
                  confidence: "suspicious",
                  comm: "app-mysql",
                  reason: "容器 app-mysql 将敏感管理/数据库端口 3306 暴露至 0.0.0.0（Docker 可能绕过宿主机防火墙）",
                },
              ],
            },
          },
          {
            id: 2,
            run_id: run.id,
            cluster: "ops",
            instance: "admin",
            asset_id: "host-posix",
            asset_name: "198.51.100.20",
            asset_kind: "machine",
            strategy: "skill:host-security",
            collector_method: "ssh",
            status: "critical",
            started_at_ms: 4200,
            finished_at_ms: 4300,
            duration_ms: 100,
            metrics: {},
            checks: [],
            artifact_json: {
              checks: [
                { id: "sec.persistence", name: "持久化后门与特权账号", status: "critical", value: "1 项", detail: "非root特权账号:opsmgr;" },
                { id: "sec.updates", name: "核心组件与待更新补丁", status: "critical", value: "283 个", detail: "待更新软件包 283 个" },
              ],
              findings: [],
            },
          },
        ],
      },
    ],
  })

  // 5 individual /opt/vendorpack/* files collapse to 1 medium finding; self doops-agent container is dropped.
  assert.equal(posture.findings.length, 5)
  assert.equal(
    posture.findings.some((f) => f.asset.includes("doops-agent-") || f.evidence.includes("doops-agent-")),
    false,
  )
  const groupedFs = posture.findings.find((f) => f.root_cause === "fs-perm")
  assert.ok(groupedFs, "expected grouped fs-perm finding")
  assert.equal(groupedFs.severity, "medium")
  assert.equal(groupedFs.asset, "198.51.100.10")
  assert.match(groupedFs.title, /5 个全局可写文件/)
  assert.match(groupedFs.evidence, /chmod -R o-w \/opt\/vendorpack/)

  // Real high-impact findings rank above maintenance updates and fs-perm hygiene.
  assert.equal(posture.findings[0].root_cause, "persistence")
  assert.equal(posture.findings[0].severity, "critical")
  assert.equal(posture.findings[1].root_cause, "docker-sock")
  assert.equal(posture.findings[1].severity, "high")
  assert.equal(posture.findings[2].root_cause, "docker-port")
  assert.equal(posture.findings[2].severity, "high")
  assert.equal(posture.findings[3].root_cause, "updates")
  assert.equal(posture.findings[3].severity, "medium")
  assert.equal(posture.findings[4].root_cause, "fs-perm")

  // fs-perm deduction is capped at 6 (single grouped finding), never hitting SEVERITY_FALLBACK.critical (-45).
  const fsDeduction = posture.scoreSummary.deductions.find((d) => d.root_cause === "fs-perm")
  assert.equal(fsDeduction?.penalty, 6)
  assert.ok(posture.scoreSummary.score > 0, `expected score > 0, got ${posture.scoreSummary.score}`)
})

test("aggregateSecurityPosture attributes real SSH host, honors signal_class & AI explained_normal without homepage fire alarm", () => {
  const skills = [
    {
      slug: "host-security",
      name: "主机安全治理",
      description: "",
      pillar: "runtime",
      pluginId: "skill.host-security",
      enabled: true,
      hasWorkbench: true,
      scheduleCount: 1,
      activeScheduleCount: 1,
      latestRun: null,
      latestMetrics: [],
      findingCount: 0,
      criticalHighCount: 0,
      gapCount: 0,
    },
  ]
  const run = {
    id: "run_ai_explained_1",
    schedule_id: "sched_hs",
    schedule_name: "全校活跃 Linux 业务机每日网络安全巡检",
    trigger_kind: "scheduled",
    status: "pass",
    skills: ["host-security"],
    total_targets: 1,
    total_assets: 2,
    passed_checks: 6,
    warning_checks: 0,
    failed_checks: 0,
    skipped_checks: 0,
    offline_targets: 0,
    metrics_written: 10,
    started_at_ms: 5000,
    finished_at_ms: 6000,
    duration_ms: 1000,
    ai_analysis: {
      status: "completed",
      verdict_level: "healthy",
      headline: "全网主机未发现活跃入侵，opsmgr 为平台自带运维账号",
      actionable_items: [],
      explained_normal: [
        {
          asset: "视频网关 (198.51.100.226)",
          title: "opsmgr",
          classification: "explained_normal",
          reason: "同机运行厂商 opsMgrAgent 进程，属平台自带运维账号",
        },
      ],
    },
  }
  const posture = aggregateSecurityPosture({
    skills,
    schedules: [],
    runs: [run],
    runDetails: [
      {
        run,
        items: [
          {
            id: 1,
            run_id: run.id,
            cluster: "prod-east",
            instance: "admin",
            asset_id: "host-198-51-100-226",
            asset_name: "视频网关 (198.51.100.226) · 主机网络安全与合规治理 Skill",
            asset_kind: "vm",
            strategy: "skill:host-security",
            collector_method: "ssh",
            status: "pass",
            started_at_ms: 5100,
            finished_at_ms: 5200,
            duration_ms: 100,
            metrics: {},
            checks: [],
            evidence: { machine_name: "视频网关", machine_address: "198.51.100.226" },
            artifact_json: {
              checks: [
                { id: "sec.persistence", name: "持久化与特权账号检查", status: "info", signal_class: "candidate", value: "1 项", detail: "发现非 root 特权账号 (UID=0)：opsmgr" },
                { id: "sec.updates", name: "核心组件与待更新补丁", status: "info", signal_class: "baseline", value: "283 个", detail: "待更新软件包 283 个" },
                { id: "sec.runtime", name: "安全巡检运行环境", status: "info", signal_class: "coverage_gap", value: "POSIX sh 降级", detail: "无 python3" },
              ],
              findings: [],
            },
          },
        ],
      },
    ],
  })
  const brief = buildSecurityExecutiveBrief(posture)
  assert.equal(brief.criticalHighCount, 0)
  assert.notEqual(brief.level, "critical")
  assert.equal(posture.findings.some((f) => f.asset === "prod-east/admin"), false)
  const opsmgrRow = posture.findings.find((f) => f.title.includes("opsmgr"))
  assert.ok(opsmgrRow, "expected opsmgr finding retained with real host attribution")
  assert.equal(opsmgrRow.asset, "视频网关 (198.51.100.226)")
  assert.equal(opsmgrRow.severity, "info")
  assert.match(opsmgrRow.evidence, /opsMgrAgent/)
})
