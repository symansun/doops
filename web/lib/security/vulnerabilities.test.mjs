import test from "node:test"
import assert from "node:assert/strict"

import {
  buildVulnReportImportPrompt,
  buildVulnerabilityCsv,
  buildVulnerabilityFingerprint,
  buildVulnerabilitySemanticKey,
  extractLatestVulnImportDraftsFromItems,
  extractTitleSeverityHint,
  extractVulnImportDraftsFromMarkdown,
  extractVulnerabilityEndpointPath,
  inferVulnerabilityAssetKind,
  isAggregateReportSystemName,
  isVulnerabilityOverdue,
  normalizeVulnSeverity,
  parseCatalogVulnerabilityRow,
  reconcileVulnerabilitySeverity,
  resolveVulnerabilityCategory,
  resolveVulnerabilityDraftWithCMDB,
  syncTitleSeverityTag,
  trimCatalogAttrBytes,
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

test("normalizeVulnSeverity and reconcileVulnerabilitySeverity handle Chinese labels and title conflicts", () => {
  assert.equal(normalizeVulnSeverity("高危"), "high")
  assert.equal(normalizeVulnSeverity("超危"), "critical")
  assert.equal(normalizeVulnSeverity("中危"), "medium")
  assert.equal(normalizeVulnSeverity("低危"), "low")
  assert.equal(extractTitleSeverityHint("192.0.2.88:8443 · 未授权访问漏洞(高危)"), "high")
  assert.equal(extractTitleSeverityHint("192.0.2.89:30620 · Swagger未授权访问（中危）"), "medium")

  const fixed = reconcileVulnerabilitySeverity("medium", "192.0.2.88:8443 · 未授权访问漏洞(高危)")
  assert.equal(fixed.severity, "high")
  assert.deepEqual(fixed.conflict, { declared: "medium", titleHint: "high" })

  assert.equal(syncTitleSeverityTag("192.0.2.88:8443 · 未授权访问漏洞(高危)", "medium"), "192.0.2.88:8443 · 未授权访问漏洞(中危)")
  assert.equal(syncTitleSeverityTag("无后缀漏洞标题", "high"), "无后缀漏洞标题")
})

test("inferVulnerabilityAssetKind classifies IP:port HTTP web vulns as website and RDP/SSH/TLS as machine", () => {
  assert.equal(
    inferVulnerabilityAssetKind({
      asset_kind: "machine",
      asset_name: "192.0.2.88:8443",
      title: "192.0.2.88:8443 · Swagger未授权访问漏洞(中危)",
      summary: "漏洞地址：https://192.0.2.88:8443/swagger.json",
    }),
    "website",
  )
  assert.equal(
    inferVulnerabilityAssetKind({
      asset_kind: "machine",
      asset_name: "192.0.2.101:8888",
      title: "192.0.2.101:8888 · SQL注入漏洞(高危)",
      summary: "漏洞地址：http://192.0.2.101:8888/api/getUsers",
    }),
    "website",
  )
  assert.equal(
    inferVulnerabilityAssetKind({
      asset_kind: "machine",
      asset_name: "192.0.2.253",
      title: "192.0.2.253 · 存在RDP远程桌面弱口令(高危)",
      summary: "RDP（Remote Desktop Protocol）远程桌面存在弱口令。",
    }),
    "machine",
  )
  assert.equal(
    inferVulnerabilityAssetKind({
      asset_kind: "machine",
      asset_name: "org/app-server",
      title: "后端源码硬编码密钥",
      source_report: "应用代码安全审查报告.pdf",
    }),
    "repository",
  )
})

test("isAggregateReportSystemName rejects multi-system summary report titles", () => {
  assert.equal(isAggregateReportSystemName("19套业务系统"), true)
  assert.equal(isAggregateReportSystemName("智慧后勤等6套在网业务系统"), true)
  assert.equal(isAggregateReportSystemName("演练期重点系统（琴房等4系统）"), true)
  assert.equal(isAggregateReportSystemName("校园网盘及内网业务系统"), true)
  assert.equal(isAggregateReportSystemName("国际招生"), false)
  assert.equal(isAggregateReportSystemName("数智运维平台"), false)
})

test("resolveVulnerabilityDraftWithCMDB binds real CMDB system by domain/path/alias and strips aggregate report names", () => {
  const cmdb = {
    systems: [
      {
        asset_id: "site-admission.example.edu",
        name: "国际招生",
        owner: "招生办",
        active: true,
        revision: 1,
        deployments: [],
        websites: [{ name: "国际招生", scheme: "https", domain: "admission.example.edu", path: "/" }],
      },
      {
        asset_id: "site-shared-a",
        name: "财务门户",
        owner: "财务处",
        active: true,
        revision: 1,
        deployments: [],
        websites: [{ name: "财务门户", scheme: "http", domain: "192.0.2.192", path: "/cwc" }],
      },
      {
        asset_id: "site-shared-b",
        name: "工会门户",
        owner: "工会",
        active: true,
        revision: 1,
        deployments: [],
        websites: [{ name: "工会门户", scheme: "http", domain: "192.0.2.192", path: "/gh" }],
      },
      {
        asset_id: "site-cas.example.edu",
        name: "cas认证",
        owner: "信息中心",
        active: true,
        revision: 1,
        deployments: [],
        websites: [{ name: "cas认证", scheme: "https", domain: "cas.example.edu", path: "/" }],
      },
    ],
    machines: [
      {
        asset_id: "mach-jump-01",
        name: "数据对接跳板机",
        kind: "vm",
        address: "192.0.2.253",
        owner: "运维组",
      },
    ],
    repositories: [],
  }

  // Domain overrides bogus aggregate report title "19套业务系统".
  const res1 = resolveVulnerabilityDraftWithCMDB(
    {
      title: "admission.example.edu · SQL注入(高危)",
      severity: "medium",
      asset_name: "admission.example.edu",
      asset_kind: "machine",
      business_system: "19套业务系统",
      summary: "漏洞地址：https://admission.example.edu/nserver/common/getParameterList?id=1",
    },
    cmdb,
  )
  assert.equal(res1.matchStatus, "matched_exact")
  assert.equal(res1.draft.business_system, "国际招生")
  assert.equal(res1.draft.business_system_id, "site-admission.example.edu")
  assert.equal(res1.draft.asset_kind, "website")
  assert.equal(res1.draft.severity, "high")
  assert.equal(res1.draft.endpoint_path, "/nserver/common/getParameterList")
  assert.ok(res1.warnings.length >= 2)

  // Shared IP disambiguates by path prefix (/gh -> 工会门户).
  const res2 = resolveVulnerabilityDraftWithCMDB(
    {
      title: "192.0.2.192 · XSS(中危)",
      severity: "medium",
      asset_name: "192.0.2.192",
      business_system: "19套业务系统",
      summary: "漏洞地址：http://192.0.2.192/gh/search?q=1",
    },
    cmdb,
  )
  assert.equal(res2.draft.business_system_id, "site-shared-b")
  assert.equal(res2.draft.business_system, "工会门户")

  // Unmatched aggregate report title is stripped rather than polluting business_system.
  const res3 = resolveVulnerabilityDraftWithCMDB(
    {
      title: "演练期重点系统（琴房等4系统） · 垂直越权漏洞(高危)",
      severity: "high",
      asset_name: "演练期重点系统（琴房等4系统）",
      asset_kind: "machine",
      business_system: "演练期重点系统（琴房等4系统）",
      summary: "应用系统存在垂直越权访问风险。",
    },
    cmdb,
  )
  assert.equal(res3.matchStatus, "rejected_aggregate")
  assert.equal(res3.draft.business_system, "")
  assert.equal(res3.draft.business_system_id, "")
  assert.equal(res3.draft.asset_kind, "website")

  // Machine IP attaches machine_id and machine_name.
  const res4 = resolveVulnerabilityDraftWithCMDB(
    {
      title: "192.0.2.253 · 存在RDP远程桌面弱口令(高危)",
      severity: "high",
      asset_name: "192.0.2.253",
      business_system: "WebVPN系统",
      summary: "RDP远程桌面弱口令",
    },
    cmdb,
  )
  assert.equal(res4.draft.asset_kind, "machine")
  assert.equal(res4.draft.machine_id, "mach-jump-01")
  assert.equal(res4.draft.machine_name, "数据对接跳板机")
})

test("buildVulnerabilitySemanticKey deduplicates same-endpoint cross-report vulns while distinguishing different endpoints", () => {
  const k1 = buildVulnerabilitySemanticKey({
    title: "192.0.2.88:8443 · 未授权访问漏洞(高危)",
    asset_name: "192.0.2.88:8443",
    summary: "漏洞地址：https://192.0.2.88:8443/account/sign-in?globalSearch=%2F",
  })
  const k2 = buildVulnerabilitySemanticKey({
    title: "192.0.2.88:8443 · 未授权访问(中危)",
    asset_name: "192.0.2.88:8443",
    summary: "漏洞地址：https://192.0.2.88:8443/account/sign-in?globalSearch=a",
  })
  assert.equal(k1, k2)
  assert.equal(
    extractVulnerabilityEndpointPath({ summary: "漏洞地址：https://192.0.2.88:8443/account/sign-in?globalSearch=a" }),
    "/account/sign-in",
  )

  const opsA = buildVulnerabilitySemanticKey({
    title: "ops.example.edu · 垂直越权漏洞(高危)",
    asset_name: "ops.example.edu",
    summary: "漏洞地址：https://ops.example.edu/api/audit-logs?page=1",
  })
  const opsB = buildVulnerabilitySemanticKey({
    title: "ops.example.edu · 垂直越权漏洞(高危)",
    asset_name: "ops.example.edu",
    summary: "漏洞地址：https://ops.example.edu/api/machines?page=1",
  })
  assert.notEqual(opsA, opsB)
})

test("trimCatalogAttrBytes enforces strict UTF-8 byte caps and strips forbidden control chars", () => {
  const longChinese = "示例高校业务系统渗透测试报告与整改说明".repeat(20)
  const trimmed = trimCatalogAttrBytes(longChinese, 195)
  assert.ok(new TextEncoder().encode(trimmed).length <= 195)
  assert.ok(trimmed.endsWith("…"))

  const singleLine = trimCatalogAttrBytes("第一行\r\n第二行\t\x00第三行", 240)
  assert.equal(singleLine, "第一行 第二行 第三行")

  const multiLine = trimCatalogAttrBytes("第一行\r\n第二行\x00\x1b第三行", 240, { allowNewline: true })
  assert.equal(multiLine, "第一行\n第二行 第三行")
})
