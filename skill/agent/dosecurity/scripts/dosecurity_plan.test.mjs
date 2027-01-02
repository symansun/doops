import assert from "node:assert/strict"
import test from "node:test"
import { createHash } from "node:crypto"
import { execFileSync } from "node:child_process"
import { fileURLToPath } from "node:url"
import {
  DOSECURITY_TOOL_MATRIX,
  buildScanPlan,
  evaluateSensitiveExposure,
  normalizeAssets,
} from "./dosecurity_plan.mjs"
import { collectSensitiveLeakIssues, validateScanArtifactContract } from "./dosecurity_contract.mjs"

const PLAN_SCRIPT = fileURLToPath(new URL("./dosecurity_plan.mjs", import.meta.url))

test("buildScanPlan enforces domain scope, caps budget, and rejects embedded credentials", () => {
  const plan = buildScanPlan({
    rootUrl: "https://app.example.com",
    rootDomain: "example.com",
    authorizedBy: "sec-lead",
    requestBudget: { maxRequests: 9999 },
  })
  assert.equal(plan.mode, "low-speed-readonly")
  assert.equal(plan.requestBudget.maxRequests, 200)
  assert.ok(plan.forbiddenCapabilities.includes("bruteforce"))
  assert.ok(plan.forbiddenCapabilities.includes("metasploit"))
  assert.ok(plan.forbiddenCapabilities.includes("ettercap"))
  assert.ok(DOSECURITY_TOOL_MATRIX.builtin_readonly.length >= 3)
  assert.ok(DOSECURITY_TOOL_MATRIX.forbidden_in_default_inspection.length >= 3)

  assert.throws(() => buildScanPlan({ rootUrl: "https://other.invalid", rootDomain: "example.com", authorizedBy: "sec" }), /outside authorized/)
  assert.throws(() => buildScanPlan({ rootUrl: "https://user:canary@app.example.com", rootDomain: "example.com", authorizedBy: "sec" }), /embedded credentials/)
  assert.throws(
    () => buildScanPlan({ rootUrl: "https://app.example.com", rootDomain: "example.com", authorizedBy: "sec", rateLimit: { requestsPerSecond: "abc" } }),
    /finite number/,
  )
})

test("buildScanPlan rejects loopback, link-local, metadata IPs, and bare TLDs / public suffixes", () => {
  const forbiddenCases = [
    { rootUrl: "http://169.254.169.254/latest/meta-data", rootDomain: "169.254.169.254" },
    { rootUrl: "http://127.0.0.1:8080/health", rootDomain: "127.0.0.1" },
    { rootUrl: "http://127.5.6.7/", rootDomain: "127.5.6.7" },
    { rootUrl: "http://[::1]:8080/", rootDomain: "::1" },
    { rootUrl: "http://[fe80::1]/", rootDomain: "fe80::1" },
    { rootUrl: "http://[::ffff:169.254.169.254]/", rootDomain: "::ffff:169.254.169.254" },
    { rootUrl: "http://[::ffff:127.0.0.1]/", rootDomain: "::ffff:127.0.0.1" },
    { rootUrl: "http://localhost:3000/", rootDomain: "localhost" },
    { rootUrl: "http://100.100.100.200/latest/", rootDomain: "100.100.100.200" },
    { rootUrl: "https://app.com", rootDomain: "com" },
    { rootUrl: "https://app.com.cn", rootDomain: "com.cn" },
  ]
  for (const tc of forbiddenCases) {
    assert.throws(
      () => buildScanPlan({ ...tc, authorizedBy: "sec-lead" }),
      /forbidden|bare TLD|bare public suffix/i,
      `expected rejection for ${tc.rootUrl} (${tc.rootDomain})`,
    )
  }

  // Authorized intranet IP remains allowed without wildcard prefix.
  const intranet = buildScanPlan({
    rootUrl: "https://10.20.30.40/admin",
    rootDomain: "10.20.30.40",
    authorizedBy: "sec-lead",
  })
  assert.deepEqual(intranet.scope.allowedHosts, ["10.20.30.40"])
  assert.equal(intranet.scope.includeSubdomains, false)
})

test("dosecurity_plan CLI supports --help with exit 0", () => {
  const out = execFileSync(process.execPath, [PLAN_SCRIPT, "--help"], { encoding: "utf-8" })
  assert.match(out, /Usage: dosecurity_plan\.mjs plan/)
})

test("normalizeAssets drops plaintext passwords and secret metadata keys including snake_case", () => {
  const normalized = normalizeAssets([
    {
      name: "portal",
      kind: "website",
      endpoint: "https://app.example.com",
      credential: { username: "auditor", password: "CANARY_PASSWORD_NEVER_STORE", secretRef: "k8s://sec/auditor" },
      metadata: {
        env: "prod",
        apiKey: "CANARY_API_KEY",
        api_key: "CANARY_SNAKE_API_KEY",
        access_token: "CANARY_ACCESS_TOKEN",
        private_key: "CANARY_PRIVATE_KEY",
        token: "CANARY_TOKEN",
      },
    },
  ])
  const serialized = JSON.stringify(normalized)
  assert.ok(!serialized.includes("CANARY_"))
  assert.equal(normalized[0].credentialRefs[0].secretRef, "k8s://sec/auditor")
})

test("evaluateSensitiveExposure blocks non-2xx, SPA fallback, path substring false positives, and never echoes .env secrets", () => {
  assert.equal(evaluateSensitiveExposure({ status: 404, path: "/.env", bodySample: "DB_PASS=CANARY_SECRET" }), null)

  // Path-segment matching: /api/user.envelope must NOT trigger dotenv-exposure.
  assert.equal(
    evaluateSensitiveExposure({
      status: 200,
      path: "/api/user.envelope",
      bodySample: "USER_ID=12345\n",
      contentType: "text/plain",
    }),
    null,
  )

  const spaHtml = "<!doctype html><html><body>APP_ENV=1</body></html>"
  const spaHash = createHash("sha256").update(spaHtml).digest("hex").slice(0, 16)
  assert.equal(evaluateSensitiveExposure({ status: 200, path: "/.env", bodySample: spaHtml, contentType: "text/html", rootBodyHash: spaHash }), null)

  const hit = evaluateSensitiveExposure({ status: 200, path: "/.env", bodySample: "DB_PASSWORD=CANARY_DOTENV_SECRET\n", contentType: "text/plain" })
  assert.ok(hit)
  assert.equal(hit.severity, "critical")
  assert.ok(!JSON.stringify(hit).includes("CANARY_DOTENV_SECRET"), "secret body must never appear in finding evidence")
})

test("evaluateSensitiveExposure aligns Actuator tiers with deep-audit-playbook (/actuator/caches & dangerous _links)", () => {
  const lowIndex = evaluateSensitiveExposure({
    status: 200,
    path: "/api/actuator",
    bodySample: '{"_links":{"self":{"href":"https://app/api/actuator"},"health":{"href":"https://app/api/actuator/health"}}}',
    contentType: "application/vnd.spring-boot.actuator.v3+json",
  })
  assert.equal(lowIndex?.severity, "low")
  assert.equal(lowIndex?.root_cause, "spring-actuator-low")

  // _links exposing shutdown/restart/refresh must be critical.
  for (const dangerous of ["shutdown", "restart", "refresh"]) {
    const critLinks = evaluateSensitiveExposure({
      status: 200,
      path: "/actuator",
      bodySample: JSON.stringify({ _links: { self: { href: "https://app/actuator" }, [dangerous]: { href: `https://app/actuator/${dangerous}` } } }),
      contentType: "application/vnd.spring-boot.actuator.v3+json",
    })
    assert.equal(critLinks?.severity, "critical", `expected critical for _links.${dangerous}`)
    assert.equal(critLinks?.root_cause, "spring-actuator-critical")
  }

  // /actuator/caches must be medium.
  const medCaches = evaluateSensitiveExposure({
    status: 200,
    path: "/actuator/caches",
    bodySample: '{"cacheManagers":{"cacheManager":{"caches":{"users":{"target":"..."}}}}}',
    contentType: "application/json",
  })
  assert.equal(medCaches?.severity, "medium")
  assert.equal(medCaches?.root_cause, "spring-actuator-medium")

  const lowHealth = evaluateSensitiveExposure({
    status: 200,
    path: "/actuator/health",
    bodySample: '{"status":"UP"}',
    contentType: "application/json",
  })
  assert.equal(lowHealth?.severity, "low")
  assert.equal(lowHealth?.root_cause, "spring-actuator-low")

  const highMappings = evaluateSensitiveExposure({
    status: 200,
    path: "/actuator/mappings",
    bodySample: '{"contexts":{"application":{"mappings":{"dispatcherServlets":{}}}}}',
    contentType: "application/json",
  })
  assert.equal(highMappings?.severity, "high")
  assert.equal(highMappings?.root_cause, "spring-actuator-high")

  const critEnv = evaluateSensitiveExposure({
    status: 200,
    path: "/actuator/env",
    bodySample: '{"activeProfiles":["prod"],"propertySources":[{"properties":{"DB_PASS":{"value":"CANARY_ACT_SECRET"}}}]}',
    contentType: "application/json",
  })
  assert.equal(critEnv?.severity, "critical")
  assert.equal(critEnv?.root_cause, "spring-actuator-critical")
  assert.ok(!JSON.stringify(critEnv).includes("CANARY_ACT_SECRET"))

  // Heapdump must only match HEAD probes and never GET body downloads.
  assert.equal(
    evaluateSensitiveExposure({ status: 200, method: "GET", path: "/actuator/heapdump", contentType: "application/octet-stream" }),
    null,
  )
  const critHeap = evaluateSensitiveExposure({
    status: 200,
    method: "HEAD",
    path: "/actuator/heapdump",
    contentType: "application/octet-stream",
    contentDisposition: 'attachment; filename="heapdump"',
  })
  assert.equal(critHeap?.severity, "critical")
  assert.equal(critHeap?.root_cause, "spring-actuator-critical")
})

test("validateScanArtifactContract enforces finding schema and blocks snake_case keys and inline secrets", () => {
  const good = validateScanArtifactContract({
    status: "warning",
    summary: "scanned 1 site with Basic authentication checked",
    checks: [{ id: "surface.1", status: "warning" }],
    findings: [
      {
        id: "SURF-001",
        severity: "medium",
        priority: "P2",
        root_cause: "missing-csp-header",
        title: "缺少 CSP 响应头",
        evidence: "GET / HTTP 200; header content-security-policy absent; password=[REDACTED]",
      },
    ],
    coverage_gaps: [
      { module: "nuclei-allowlist", reason: "nuclei 未安装", impact: "仅执行轻量暴露面基线" },
    ],
  })
  assert.equal(good.valid, true, good.errors.join("; "))

  // Snake-case & plain sensitive keys must all be caught.
  const snakeIssues = collectSensitiveLeakIssues({
    api_key: "safe",
    access_token: "safe",
    private_key: "safe",
    db_password: "safe",
    secret: "safe",
  })
  assert.equal(snakeIssues.length, 5, snakeIssues.join("; "))

  // Generic inline secrets (password=, Bearer, JWT, quoted JSON, URL creds) must all be caught.
  const inlineSamples = [
    "DB_PASSWORD=SYNTHETIC_LEAK_CANARY_123",
    "password=MySuperSecret123",
    'api_key="SuperSecretApiKey999999"',
    "Authorization: Bearer synthetic-bearer-token-98765",
    "Bearer synthetic.token.canary123",
    "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig1234567890",
    "https://admin:SyntheticPass123@db.example.com/app",
    "-----BEGIN PKCS8 PRIVATE KEY-----",
  ]
  for (const sample of inlineSamples) {
    const res = validateScanArtifactContract({
      status: "critical",
      summary: "test leak",
      checks: [],
      findings: [
        {
          id: "SURF-LEAK",
          severity: "critical",
          priority: "P1",
          root_cause: "dotenv-exposure",
          title: "leak test",
          evidence: sample,
        },
      ],
    })
    assert.equal(res.valid, false, `expected secret rejection for: ${sample}`)
    assert.ok(res.errors.some((e) => e.includes("forbidden inline secret")))
  }
})
