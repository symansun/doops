import assert from "node:assert/strict"
import test from "node:test"
import { computeInspectionScore, normalizeCoverageGaps, normalizeInspectionFindings } from "./inspection-scoring.ts"

test("Given repeated same-root-cause findings, When computing score, Then penalty is bounded by root-cause cap instead of collapsing to zero", () => {
  const repeatedCsp = Array.from({ length: 15 }, (_, idx) => ({
    id: `SURF-HDR-${idx + 1}`,
    severity: "medium",
    root_cause: "missing-csp-header",
    title: `缺少 CSP (${idx + 1})`,
    asset: `https://s${idx + 1}.example.com/`,
    evidence: "GET / HTTP 200; header content-security-policy absent",
  }))
  const res = computeInspectionScore({ findings: repeatedCsp, coverage_gaps: [] })
  assert.equal(res.model, "doops.root-cause-capped.v1")
  assert.equal(res.deductions.length, 1)
  assert.equal(res.deductions[0].penalty, 14, "missing-csp-header must be capped at 14")
  assert.equal(res.deductions[0].capped, true)
  assert.equal(res.score, 86)
  assert.equal(res.grade, "B")
})

test("Given coverage gaps and info login-surface findings, When computing score, Then zero false penalty is applied and quality audit flags high score with gaps", () => {
  const payload = {
    findings: [
      { id: "SURF-AUTH-01", severity: "info", root_cause: "login-surface", title: "公开登录页", asset: "https://app.example.com", evidence: "HTTP 200" },
    ],
    coverage_gaps: [
      { module: "nuclei-allowlist", reason: "nuclei not installed", impact: "CVE templates skipped" },
    ],
  }
  const gaps = normalizeCoverageGaps(payload)
  assert.equal(gaps.length, 1)
  const score = computeInspectionScore(payload)
  assert.equal(score.score, 100)
  assert.equal(score.deductions.length, 0)
  assert.equal(score.coverage_gap_count, 1)
})

test("Given confirmed outage, non-prod environment cap, and secret leak in evidence, Then caps and quality audit gate trigger accurately", () => {
  const outage = computeInspectionScore({
    findings: [{ id: "DOWN-1", severity: "high", root_cause: "confirmed-outage", title: "站点宕机", asset: "https://down.example.com", evidence: "connection refused" }],
  })
  assert.ok(outage.score <= 65, `confirmed outage must keep score <= 65, got ${outage.score}`)

  const nonProd = computeInspectionScore(
    { findings: [{ id: "EXP-1", severity: "critical", root_cause: "dotenv-exposure", title: ".env exposed", asset: "https://dev.example.com/.env", evidence: "HTTP 200" }] },
    { environment: "staging" },
  )
  assert.equal(nonProd.deductions[0].penalty, 12, "non-prod penalty must be capped at 12")

  const leaked = computeInspectionScore({
    findings: [{ id: "LEAK-1", severity: "critical", root_cause: "dotenv-exposure", title: "leak", asset: "x", evidence: "password=CANARY_LEAKED_VALUE_999" }],
  })
  assert.equal(leaked.quality_audit.status, "warning")
  assert.ok(leaked.quality_audit.warnings.some((w) => w.includes("LEAK-1")))
  assert.equal(normalizeInspectionFindings({ findings: "not-an-array" }).length, 0)
})

test("Given external plugin findings without core hardcoded rules, When computing score, Then artifact scoring_rules and severity fallback produce bounded deductions", async () => {
  const { readFileSync } = await import("node:fs")
  const src = readFileSync(new URL("./inspection-scoring.ts", import.meta.url), "utf8")
  assert.doesNotMatch(src, /dns-open-recursion|mail-pod-unready|bind-config-invalid|missing-mail-mx/)

  const withPluginRules = computeInspectionScore({
    scoring_rules: {
      "custom-zone-transfer": { label: "自定义区域传送风险", base: 24, increment: 6, cap: 36 },
    },
    findings: Array.from({ length: 5 }, (_, i) => ({
      id: `EXT-${i + 1}`,
      severity: "high",
      root_cause: "custom-zone-transfer",
      title: `Zone ${i + 1}`,
      asset: `ns${i + 1}.example.org`,
      evidence: "AXFR allowed",
    })),
  })
  assert.equal(withPluginRules.deductions.length, 1)
  assert.equal(withPluginRules.deductions[0].label, "自定义区域传送风险")
  assert.equal(withPluginRules.deductions[0].penalty, 36)
  assert.equal(withPluginRules.deductions[0].capped, true)

  const fallbackRes = computeInspectionScore({
    findings: [
      { id: "EXT-FB-1", severity: "high", root_cause: "external-svc-degraded", root_cause_label: "外部插件服务降级", title: "节点 A", asset: "svc-a", evidence: "timeout" },
      { id: "EXT-FB-2", severity: "high", root_cause: "external-svc-degraded", title: "节点 B", asset: "svc-b", evidence: "timeout" },
    ],
  })
  assert.equal(fallbackRes.deductions[0].label, "外部插件服务降级")
  assert.equal(fallbackRes.deductions[0].penalty, 22)
})
