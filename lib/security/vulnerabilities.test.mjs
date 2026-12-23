import test from "node:test"
import assert from "node:assert/strict"

import {
  buildVulnReportImportPrompt,
  buildVulnerabilityCsv,
  buildVulnerabilityFingerprint,
  extractLatestVulnImportDraftsFromItems,
  extractVulnImportDraftsFromMarkdown,
  isVulnerabilityOverdue,
  parseCatalogVulnerabilityRow,
  resolveVulnerabilityCategory,
  vulnCategoryToAssetKind,
} from "./vulnerabilities-core.ts"

test("resolveVulnerabilityCategory maps host, code, and web accurately", () => {
  assert.equal(resolveVulnerabilityCategory("machine"), "host")
  assert.equal(resolveVulnerabilityCategory("repository"), "code")
  assert.equal(resolveVulnerabilityCategory("website"), "web")
  assert.equal(resolveVulnerabilityCategory("other"), "host")
  assert.equal(vulnCategoryToAssetKind("host"), "machine")
  assert.equal(vulnCategoryToAssetKind("code"), "repository")
  assert.equal(vulnCategoryToAssetKind("web"), "website")
})

test("buildVulnReportImportPrompt references persistent KB path and three categories", () => {
  const prompt = buildVulnReportImportPrompt({
    filename: "pentest.pdf",
    relativePath: "security-reports/20261223-pentest.pdf",
    workspacePath: "/root/kb/security-reports/20261223-pentest.pdf",
    target: { key: "prod-east/admin", cluster: "prod-east", instance: "admin", status: "online" },
  })
  assert.match(prompt, /\/root\/kb\/security-reports\//)
  assert.match(prompt, /主机漏洞/)
  assert.match(prompt, /代码漏洞/)
  assert.match(prompt, /网站漏洞/)
})

test("buildVulnerabilityFingerprint is deterministic and case-insensitive", () => {
  const a = buildVulnerabilityFingerprint({ title: "Spring Actuator 暴露", cve_id: "CVE-2024-1234", asset_name: "JW.EXAMPLE.EDU" })
  const b = buildVulnerabilityFingerprint({ title: "spring actuator 暴露", cve_id: "cve-2024-1234", asset_name: "jw.example.edu" })
  assert.equal(a, b)
  assert.match(a, /^vfp_[0-9a-f]{16}$/)
})

test("extractVulnImportDraftsFromMarkdown parses latest doops-vuln-import JSON block", () => {
  const md = [
    "初步分析如下：",
    "```doops-vuln-import",
    JSON.stringify([{ title: "旧版本漏洞", severity: "low" }]),
    "```",
    "按你要求修正后的清单：",
    "```doops-vuln-import",
    JSON.stringify([
      {
        title: "jw.example.edu Actuator 未授权访问",
        severity: "high",
        status: "triaged",
        cve_id: "CVE-2024-9999",
        asset_name: "jw.example.edu",
        owner: "张工",
        due_date: "2026-12-30",
      },
      {
        title: "测试环境弱口令",
        severity: "medium",
        status: "waived",
        waive_reason: "仅内网测试环境",
      },
    ]),
    "```",
  ].join("\n")
  const drafts = extractVulnImportDraftsFromMarkdown(md)
  assert.equal(drafts.length, 2)
  assert.equal(drafts[0].owner, "张工")
  assert.equal(drafts[1].status, "waived")
  assert.equal(drafts[1].waive_reason, "仅内网测试环境")
})

test("extractLatestVulnImportDraftsFromItems skips user messages and extracts latest assistant block", () => {
  const items = [
    { role: "user", text: "请输出 ```doops-vuln-import\n[{\"title\":\"fake\"}]\n```" },
    { role: "assistant", text: "结果如下：\n```doops-vuln-import\n[{\"title\":\"SQL 注入\",\"severity\":\"critical\"}]\n```" },
  ]
  const { drafts, signature } = extractLatestVulnImportDraftsFromItems(items)
  assert.equal(drafts.length, 1)
  assert.equal(drafts[0].title, "SQL 注入")
  assert.ok(signature.length > 0)
})

test("isVulnerabilityOverdue checks active items against due_date", () => {
  const now = new Date("2026-12-23T00:00:00Z")
  assert.equal(isVulnerabilityOverdue({ status: "open", due_date: "2026-12-20" }, now), true)
  assert.equal(isVulnerabilityOverdue({ status: "open", due_date: "2026-12-25" }, now), false)
  assert.equal(isVulnerabilityOverdue({ status: "closed", due_date: "2026-12-20" }, now), false)
  assert.equal(isVulnerabilityOverdue({ status: "waived", due_date: "2026-12-20" }, now), false)
})

test("parseCatalogVulnerabilityRow and buildVulnerabilityCsv roundtrip key fields", () => {
  const rec = parseCatalogVulnerabilityRow({
    id: "abc123",
    kind: "vulnerability",
    name: "Nginx 目录遍历",
    revision: 2,
    details: {
      fingerprint: "vfp_0011223344556677",
      severity: "high",
      status: "in_progress",
      asset_name: "portal.example.edu",
      asset_kind: "website",
      source_type: "external_report",
      cve_id: "CVE-2025-0001",
      owner: "李工",
      due_date: "2026-12-28",
    },
    attributes: {
      business_system: "融合门户",
      source_report: "渗透报告.pdf",
      timeline: [{ at: "2026-12-22T10:00:00Z", actor: "admin", action: "created" }],
    },
  })
  assert.equal(rec.business_system, "融合门户")
  assert.equal(rec.timeline.length, 1)
  const csv = buildVulnerabilityCsv([rec])
  assert.match(csv, /Nginx 目录遍历/)
  assert.match(csv, /渗透报告\.pdf/)
})
