import assert from "node:assert/strict"
import test from "node:test"
import { aggregateSecurityPosture } from "./security-center.ts"
import {
  auditSecurityReportOutput,
  renderSecurityReport,
  sanitizeTextForTrack,
} from "./security-report.ts"

function samplePosture() {
  return aggregateSecurityPosture({
    skills: [
      {
        slug: "sec-surface",
        pluginId: "skill.sec-surface",
        name: "Web 暴露面巡检",
        description: "暴露面",
        origin: "builtin",
        pillar: "surface",
        enabled: true,
        effective: true,
        hasWorkbench: true,
        targetModes: ["linux"],
        companionAgentSkill: "dosecurity",
        catalogSchemas: [],
        scheduleCount: 1,
        activeScheduleCount: 1,
        latestRun: null,
        latestMetrics: [],
        findingCount: 0,
        criticalHighCount: 0,
        gapCount: 0,
      },
    ],
    schedules: [],
    runs: [
      {
        id: "run_sec_1",
        trigger_kind: "manual",
        status: "warning",
        skills: ["sec-surface"],
        total_targets: 1,
        total_assets: 1,
        passed_checks: 2,
        warning_checks: 1,
        failed_checks: 0,
        skipped_checks: 0,
        offline_targets: 0,
        metrics_written: 3,
        started_at_ms: 1000,
        finished_at_ms: 2000,
        duration_ms: 1000,
      },
    ],
    runDetails: [
      {
        run: {
          id: "run_sec_1",
          trigger_kind: "manual",
          status: "warning",
          skills: ["sec-surface"],
          total_targets: 1,
          total_assets: 1,
          passed_checks: 2,
          warning_checks: 1,
          failed_checks: 0,
          skipped_checks: 0,
          offline_targets: 0,
          metrics_written: 3,
          started_at_ms: 1000,
          finished_at_ms: 2000,
          duration_ms: 1000,
        },
        items: [
          {
            id: 1,
            run_id: "run_sec_1",
            cluster: "cluster-a",
            instance: "node-a",
            asset_id: "cluster-a/node-a",
            asset_name: "cluster-a/node-a",
            asset_kind: "skill",
            strategy: "skill:sec-surface",
            collector_method: "agent_skill",
            status: "warning",
            started_at_ms: 1000,
            finished_at_ms: 2000,
            duration_ms: 1000,
            metrics: {},
            checks: [],
            artifact_json: {
              findings: [
                {
                  id: "SEC-ACT-001",
                  severity: "low",
                  root_cause: "spring-actuator-low",
                  title: "SpringBoot Actuator 未授权访问（CVE-2024-99999）",
                  asset: "http://172.16.0.10:8080/actuator/health",
                  evidence: "GET /actuator/health HTTP 200 at src/app/ActuatorController.java:42; password=SYNTHETIC_SECRET_VALUE_99",
                  recommendation: "通过反向代理拦截 /actuator 路径",
                  priority: "P3",
                },
              ],
              coverage_gaps: [
                {
                  module: "nuclei-templates",
                  reason: "未安装 nuclei",
                  impact: "仅完成内置零依赖暴露面检测",
                },
              ],
            },
          },
        ],
      },
    ],
  })
}

test("Given a technical track report, When rendered, Then secrets are redacted while internal asset metadata stays visible for operators", () => {
  const posture = samplePosture()
  const report = renderSecurityReport(posture, {
    track: "technical",
    organization: "示例信息中心",
    scopeLabel: "业务系统",
    generatedAt: "2026-12-21T10:00:00Z",
  })

  assert.equal(report.filename, "dosecurity-technical-global-20261221.html")
  assert.ok(report.html.includes("172.16.0.10"))
  assert.ok(!report.html.includes("SYNTHETIC_SECRET_VALUE_99"), "plaintext secrets must always be redacted")
  assert.ok(report.html.includes("[凭据已脱敏]"))
  assert.equal(report.qa.leakedPatterns.length, 0)
  assert.equal(report.qa.status, "warning", "coverage gap triggers explicit warning without blocking")
})

test("Given an external notice track report, When rendered, Then internal IPs, CVE IDs, code lines, and secrets are completely sanitized and QA gate passes", () => {
  const posture = samplePosture()
  const report = renderSecurityReport(posture, {
    track: "notice",
    organization: "示例信息中心",
    scopeLabel: "外发整改通报",
    generatedAt: "2026-12-21T10:00:00Z",
  })

  assert.equal(report.filename, "dosecurity-notice-global-20261221.html")
  assert.ok(!report.html.includes("172.16.0.10"), "notice track must redact private RFC1918 IP")
  assert.ok(!report.html.includes("CVE-2024-99999"), "notice track must redact raw CVE IDs")
  assert.ok(!report.html.includes("ActuatorController.java:42"), "notice track must not leak source file:line")
  assert.ok(!report.html.includes("SYNTHETIC_SECRET_VALUE_99"), "notice track must redact inline secrets")
  assert.ok(report.html.includes("[内部地址已脱敏]"))
  assert.ok(report.html.includes("[漏洞编号内部留档]"))
  assert.equal(report.qa.leakedPatterns.length, 0)
  assert.ok(report.qa.redactionCount >= 3)
  assert.ok(report.qa.checks.includes("zero_private_ip_or_cve_in_notice"))
})

test("Given raw leaked content in auditSecurityReportOutput, When audited, Then QA gate blocks release", () => {
  const syntheticKey = ["AKIA", "IOSFODNN7", "EXAMPLE"].join("")
  const blocked = auditSecurityReportOutput(`<main>host 10.20.30.40 CVE-2025-12345 ${syntheticKey}</main>`, "notice", 0, 0)
  assert.equal(blocked.status, "blocked")
  assert.ok(blocked.leakedPatterns.includes("cloud_access_key"))
  assert.ok(blocked.leakedPatterns.includes("private_ip_in_notice"))
  assert.ok(blocked.leakedPatterns.includes("cve_id_in_notice"))

  const sanitized = sanitizeTextForTrack("192.168.1.5 CVE-2025-1234 app/main.go:88", "notice")
  assert.equal(sanitized.replacements, 3)
  assert.ok(!sanitized.text.includes("192.168.1.5"))
})

test("Given zero-skill, unrun, failed, or incomplete postures, When rendered, Then reports never show 100/A and separate redaction from evaluation validity", () => {
  const base = samplePosture()
  const cases = [
    {
      name: "unconfigured",
      posture: { ...base, skills: [], findings: [], coverageGaps: [] },
      wantState: "unconfigured",
      wantLabel: "未接入，无法评估",
      slug: "pillar-code",
    },
    {
      name: "unrun",
      posture: {
        ...base,
        skills: [{ ...base.skills[0], enabled: true, latestRun: null }],
        findings: [],
        coverageGaps: [],
      },
      wantState: "unrun",
      wantLabel: "待首次检查",
      slug: "skill-data-security",
    },
    {
      name: "failed",
      posture: {
        ...base,
        skills: [{ ...base.skills[0], enabled: true, latestRun: { ...base.skills[0].latestRun, status: "failed" } }],
        findings: [],
        coverageGaps: [],
      },
      wantState: "failed",
      wantLabel: "检查失败，结果不可用",
      slug: "skill-exposure",
    },
    {
      name: "incomplete",
      posture: { ...base, findings: [] },
      wantState: "incomplete",
      wantLabel: "评估不完整，暂无法评级",
      slug: "owner-信息中心",
    },
  ]

  const filenames = new Set()
  for (const tc of cases) {
    const report = renderSecurityReport(tc.posture, {
      track: "notice",
      scopeSlug: tc.slug,
      generatedAt: "2026-12-21T10:00:00Z",
    })
    assert.equal(report.qa.evaluationState, tc.wantState, tc.name)
    assert.equal(report.qa.evaluationValid, false, tc.name)
    assert.equal(report.qa.status, "warning", tc.name)
    assert.ok(report.html.includes(tc.wantLabel), `${tc.name}: expected label ${tc.wantLabel}`)
    assert.ok(report.html.includes("脱敏检查：通过"), `${tc.name}: redaction check must be shown separately`)
    assert.ok(!report.html.includes("安全评级 A 级"), `${tc.name}: must never show grade A`)
    assert.ok(!report.html.includes('<div class="score-num">100</div>'), `${tc.name}: must never show score 100`)
    assert.ok(!report.html.includes("本次有效检查范围内未发现安全风险"), `${tc.name}: invalid evaluation must never claim zero-risk conclusion`)
    assert.ok(report.html.includes("暂无法得出“无风险”结论"), `${tc.name}: invalid evaluation must state insufficient evidence`)
    assert.ok(report.html.includes("数据截止："), `${tc.name}: cover must include data cutoff timestamp`)
    assert.ok(!report.html.includes("生成时间：2026-12-21T10:00:00Z"), `${tc.name}: cover must render human-readable timestamp instead of raw ISO Z`)
    filenames.add(report.filename)
  }
  assert.equal(filenames.size, cases.length, "distinct scopeSlugs must produce distinct filenames on the same day")
})

test("Given low host coverage (1/392) or partial skill failures with zero findings, When rendered, Then report forces incomplete evaluation instead of 100/A", () => {
  const base = samplePosture()
  const runtimeSkill = {
    ...base.skills[0],
    slug: "sec-host",
    pluginId: "skill.sec-host",
    name: "主机安全基线",
    pillar: "runtime",
    enabled: true,
    latestRun: { ...base.skills[0].latestRun, status: "success" },
  }
  const lowHostPosture = {
    ...base,
    skills: [runtimeSkill],
    findings: [],
    coverageGaps: [],
    surfaces: {
      ...base.surfaces,
      coverage: {
        ...base.surfaces.coverage,
        totalHostsInCmdb: 392,
        scannedHosts: 1,
      },
    },
  }
  const lowHostReport = renderSecurityReport(lowHostPosture, {
    track: "notice",
    scopeSlug: "global",
    generatedAt: "2026-12-21T10:00:00Z",
  })
  assert.equal(lowHostReport.qa.evaluationState, "incomplete")
  assert.equal(lowHostReport.qa.evaluationValid, false)
  assert.ok(lowHostReport.html.includes("1/392"))
  assert.ok(!lowHostReport.html.includes("安全评级 A 级"))

  const partialFailedPosture = {
    ...base,
    skills: [
      { ...base.skills[0], enabled: true, latestRun: { ...base.skills[0].latestRun, status: "success" } },
      { ...runtimeSkill, latestRun: { ...runtimeSkill.latestRun, status: "failed" } },
    ],
    findings: [],
    coverageGaps: [],
  }
  const partialFailedReport = renderSecurityReport(partialFailedPosture, {
    track: "technical",
    scopeSlug: "global",
    generatedAt: "2026-12-21T10:00:00Z",
  })
  assert.equal(partialFailedReport.qa.evaluationState, "incomplete")
  assert.equal(partialFailedReport.qa.evaluationValid, false)
  assert.ok(partialFailedReport.html.includes("1 项安全能力检查失败"))
  assert.ok(!partialFailedReport.html.includes("安全评级 A 级"))

  // Filename day stamp matches local calendar date of generatedAt and score-grade keeps nowrap styling
  const sampleTs = "2026-12-21T16:43:19Z"
  const localDate = new Date(sampleTs)
  const expectedLocalDay = `${localDate.getFullYear()}${String(localDate.getMonth() + 1).padStart(2, "0")}${String(localDate.getDate()).padStart(2, "0")}`
  const midnightReport = renderSecurityReport(lowHostPosture, {
    track: "notice",
    scopeSlug: "pillar-code",
    generatedAt: sampleTs,
  })
  assert.equal(midnightReport.filename, `dosecurity-notice-pillar-code-${expectedLocalDay}.html`)
  assert.ok(midnightReport.html.includes("white-space: nowrap"))
})
