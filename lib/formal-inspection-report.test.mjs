import assert from "node:assert/strict"
import test from "node:test"
import { escapeHtml, renderFormalInspectionReportHtml } from "./formal-inspection-report.ts"

test("renderFormalInspectionReportHtml produces self-contained escaped HTML with score, findings, and coverage gaps", () => {
  const html = renderFormalInspectionReportHtml({
    title: "外部暴露面扫描 <script>alert(1)</script>",
    skillSlug: "attack-surface-scan",
    targetLabel: "prod/web-01",
    runId: "run_123",
    collectedAt: "2026-11-28T10:00:00Z",
    summary: "发现 1 项安全头缺口",
    artifactJson: {
      metrics: [{ key: "surface_urls_scanned", label: "扫描站点数", value: 3, unit: "个" }],
      findings: [
        { id: "SURF-HDR-001", severity: "medium", root_cause: "missing-csp-header", title: "缺少 CSP", asset: "https://app.example.com/", evidence: "GET / HTTP 200", recommendation: "配置 CSP" },
      ],
      coverage_gaps: [
        { module: "nuclei-allowlist", reason: "nuclei 未安装", impact: "未执行 CVE 模板" },
      ],
      resources: [
        { url: "https://app.example.com/", status_code: 200, missing_headers: 1, status: "warning" },
      ],
    },
    checks: [{ name: "安全头基线", status: "warning", value: "缺 1 项", detail: "CSP 缺失" }],
  })

  assert.ok(html.startsWith("<!doctype html>"))
  assert.ok(!html.includes("<script>alert(1)</script>"), "raw script tag must be HTML-escaped")
  assert.ok(html.includes("&lt;script&gt;alert(1)&lt;/script&gt;"))
  assert.ok(html.includes("健康评级 A") || html.includes("健康评级 B"))
  assert.ok(html.includes("覆盖缺口与证据边界"))
  assert.ok(html.includes("nuclei-allowlist"))
  assert.ok(html.includes("@media print"))
  assert.equal(escapeHtml(`"a"&'b'`), "&quot;a&quot;&amp;&#39;b&#39;")
})

test("renderFormalInspectionReportHtml renders declarative resource_table source_keys and column labels from builtin L2 manifests", () => {
  const html = renderFormalInspectionReportHtml({
    title: "K8s 集群深度体检",
    skillSlug: "inspect-k8s-cluster",
    targetLabel: "prod/k8s-01",
    artifactJson: {
      pod_usage: [
        { namespace: "apps", pod: "api-7f8b9", cpu_millicores: 850, memory_bytes: 536870912 },
      ],
      namespace_usage: [
        { namespace: "apps", pod_count: 8, abnormal_pod_count: 1, restart_count: 12, cpu_millicores: 850, memory_bytes: 536870912 },
      ],
    },
  })

  assert.ok(html.includes("api-7f8b9"))
  assert.ok(html.includes("<th>Pod 名称</th>"))
  assert.ok(html.includes("apps"))
  assert.ok(html.includes("<th>命名空间</th>"))
})

test("renderFormalInspectionReportHtml renders every resource row instead of the first 60", () => {
  const podUsage = Array.from({ length: 75 }, (_, i) => ({
    namespace: "apps",
    pod: `pod-${String(i).padStart(3, "0")}`,
    cpu_millicores: i,
    memory_bytes: i * 1024,
  }))
  const html = renderFormalInspectionReportHtml({
    title: "大规模集群巡检",
    skillSlug: "inspect-k8s-cluster",
    targetLabel: "prod/k8s-01",
    artifactJson: { pod_usage: podUsage },
  })
  assert.ok(html.includes("（共 75 项）"))
  for (const pod of ["pod-000", "pod-060", "pod-074"]) {
    assert.ok(html.includes(pod), `${pod} must be present in the report`)
  }
})
