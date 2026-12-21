#!/usr/bin/env node

import { createHash } from "node:crypto"
import { fileURLToPath } from "node:url"

export const DEFAULT_RATE_LIMIT = Object.freeze({
  requestsPerSecond: 1,
  concurrency: 1,
  delayMs: 800,
})

export const DEFAULT_REQUEST_BUDGET = Object.freeze({
  maxRequests: 200,
  maxHosts: 50,
  maxDepth: 1,
})

export const FORBIDDEN_CAPABILITIES = Object.freeze([
  "bruteforce",
  "default-login",
  "exploit",
  "fuzzing",
  "metasploit",
  "ettercap",
  "dsniff",
  "sqlmap-dump",
  "dos",
])

export const DOSECURITY_TOOL_MATRIX = Object.freeze({
  builtin_readonly: Object.freeze([
    { category: "web-surface", tools: ["dosecurity-surface"], description: "零依赖 SpringBoot Actuator 分级探针、敏感路径、OWASP 安全头与 TLS/DNS 基线" },
    { category: "host-security", tools: ["host-security"], description: "挖矿、异常/隐匿进程、持久化后门、违规代理、SSH 爆破与补丁基线" },
    { category: "k8s-baseline", tools: ["security-baseline", "crowdsec-admin"], description: "K8s 安全基线、镜像漏洞/SBOM 与 CrowdSec 只读运营检查" },
  ]),
  optional_authorized_readonly: Object.freeze([
    { category: "topology-dns", tools: ["dig", "nslookup", "dnsx"], description: "授权域名解析、SPF/DMARC/AXFR 低速只读核查" },
    { category: "port-service", tools: ["nmap", "naabu"], description: "授权网段低速端口与服务指纹差异比对" },
    { category: "template-scan", tools: ["nuclei"], description: "allowlist 只读漏洞模板扫描" },
    { category: "static-analysis", tools: ["docodesec", "semgrep", "trivy", "gitleaks", "mobsf"], description: "授权代码仓库、容器镜像与移动应用只读静态分析" },
    { category: "passive-capture", tools: ["tshark", "tcpdump"], description: "有界时长只读抓包诊断（禁止抽取明文凭据）" },
  ]),
  forbidden_in_default_inspection: Object.freeze([
    { category: "exploitation", tools: ["metasploit"], reason: "禁止漏洞利用与后渗透" },
    { category: "mitm-sniffing", tools: ["ettercap", "dsniff"], reason: "禁止中间人欺骗与主动嗅探劫持" },
    { category: "destructive-active", tools: ["sqlmap-dump", "awvs-active", "gatling-load"], reason: "禁止脱库利用、高并发压测与破坏性扫描" },
  ]),
})

const SECRET_META_RE = /password|secret|token|cookie|privatekey|apikey|authorization/i

export function normalizeHost(host) {
  return String(host || "").trim().toLowerCase().replace(/\.$/, "")
}

export function isHostInScope(host, rootDomain, includeSubdomains = true) {
  const normalizedHost = normalizeHost(host)
  const normalizedRoot = normalizeHost(rootDomain)
  if (!normalizedHost || !normalizedRoot) return false
  return normalizedHost === normalizedRoot || (includeSubdomains && normalizedHost.endsWith(`.${normalizedRoot}`))
}

export function buildScanPlan({
  rootUrl,
  rootDomain,
  includeSubdomains = true,
  authorizedBy,
  rateLimit = DEFAULT_RATE_LIMIT,
  requestBudget = DEFAULT_REQUEST_BUDGET,
} = {}) {
  if (!rootUrl) throw new Error("rootUrl is required")
  if (!rootDomain) throw new Error("rootDomain is required")
  if (!authorizedBy) throw new Error("authorizedBy is required")

  const url = new URL(rootUrl)
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error("rootUrl must use http or https")
  }
  if (url.username || url.password) {
    throw new Error("rootUrl must not contain embedded credentials")
  }
  const normalizedDomain = normalizeHost(rootDomain)
  const host = normalizeHost(url.hostname)
  if (!isHostInScope(host, normalizedDomain, includeSubdomains)) {
    throw new Error(`${host} is outside authorized root domain ${normalizedDomain}`)
  }

  return {
    schema: "dosecurity.scan-plan.v1",
    createdAt: new Date().toISOString(),
    mode: "low-speed-readonly",
    authorizedBy: String(authorizedBy).trim(),
    scope: {
      rootUrl: url.toString(),
      rootDomain: normalizedDomain,
      includeSubdomains: Boolean(includeSubdomains),
      allowedHosts: includeSubdomains ? [`*.${normalizedDomain}`, normalizedDomain] : [host],
    },
    rateLimit: {
      requestsPerSecond: Math.min(2, Math.max(1, Number(rateLimit.requestsPerSecond ?? DEFAULT_RATE_LIMIT.requestsPerSecond))),
      concurrency: 1,
      delayMs: Math.max(200, Number(rateLimit.delayMs ?? DEFAULT_RATE_LIMIT.delayMs)),
    },
    requestBudget: {
      maxRequests: Math.min(DEFAULT_REQUEST_BUDGET.maxRequests, Math.max(1, Number(requestBudget.maxRequests ?? DEFAULT_REQUEST_BUDGET.maxRequests))),
      maxHosts: Math.min(DEFAULT_REQUEST_BUDGET.maxHosts, Math.max(1, Number(requestBudget.maxHosts ?? DEFAULT_REQUEST_BUDGET.maxHosts))),
      maxDepth: Math.min(DEFAULT_REQUEST_BUDGET.maxDepth, Math.max(1, Number(requestBudget.maxDepth ?? DEFAULT_REQUEST_BUDGET.maxDepth))),
    },
    forbiddenCapabilities: [...FORBIDDEN_CAPABILITIES],
  }
}

export function normalizeAssets(input = []) {
  if (!Array.isArray(input)) throw new Error("assets must be an array")
  return input.map((asset) => {
    const credentialInputs = [
      ...(Array.isArray(asset.credentials) ? asset.credentials : []),
      ...(asset.credential ? [asset.credential] : []),
    ]
    return {
      id: String(asset.id || `asset-${createHash("sha256").update(`${asset.kind || "website"}:${asset.endpoint || asset.name || ""}`).digest("hex").slice(0, 10)}`),
      name: String(asset.name || asset.endpoint || asset.id || "Unnamed asset"),
      kind: ["website", "server", "ip", "machine"].includes(asset.kind) ? asset.kind : "website",
      endpoint: String(asset.endpoint || ""),
      owner: String(asset.owner || "unassigned"),
      tags: Array.isArray(asset.tags) ? asset.tags.map(String) : [],
      credentialRefs: credentialInputs.map((c = {}) => ({
        username: c.username ? String(c.username) : undefined,
        secretRef: c.secretRef ? String(c.secretRef) : undefined,
        hasPassword: Boolean(c.secretRef),
      })),
      metadata: sanitizeMetadata(asset.metadata),
    }
  })
}

export function sanitizeMetadata(metadata) {
  if (!metadata || typeof metadata !== "object" || Array.isArray(metadata)) return {}
  const clean = {}
  for (const [key, value] of Object.entries(metadata)) {
    if (SECRET_META_RE.test(key)) continue
    if (["string", "number", "boolean"].includes(typeof value)) clean[key] = value
  }
  return clean
}

const EXPOSURE_RULES = [
  // Critical sensitive files & critical Actuator endpoints
  { match: ".git/config", rule: "git-config-exposure", severity: "critical", re: /\[core\]|repositoryformatversion/i, allowsHtml: false },
  { match: ".git/HEAD", rule: "git-head-exposure", severity: "critical", re: /^\s*ref:\s*refs\//i, allowsHtml: false },
  { match: ".git", rule: "git-config-exposure", severity: "critical", re: /\[core\]|repositoryformatversion/i, allowsHtml: false },
  { match: ".env", rule: "dotenv-exposure", severity: "critical", re: /^[A-Z][A-Z0-9_]{2,}\s*=.+/m, allowsHtml: false },
  { match: "/actuator/env", rule: "spring-actuator-critical", severity: "critical", re: /"activeProfiles"|"propertySources"|"systemProperties"/i, allowsHtml: false },
  { match: "/actuator/heapdump", rule: "spring-actuator-critical", severity: "critical", headOnly: true, allowsHtml: false },
  { match: "/heapdump", rule: "spring-actuator-critical", severity: "critical", headOnly: true, allowsHtml: false },
  { match: "/actuator/jolokia", rule: "spring-actuator-critical", severity: "critical", re: /"request"\s*:|"value"\s*:|jolokia/i, allowsHtml: false },
  { match: "/actuator/gateway/routes", rule: "spring-actuator-critical", severity: "critical", re: /"route_id"|"predicate"|"filters"/i, allowsHtml: false },
  // High Actuator & middleware consoles
  { match: "/actuator/configprops", rule: "spring-actuator-high", severity: "high", re: /"contexts"\s*:|"beans"\s*:/i, allowsHtml: false },
  { match: "/actuator/mappings", rule: "spring-actuator-high", severity: "high", re: /"dispatcherServlets"|"servletFilters"|"requestMappingConditions"/i, allowsHtml: false },
  { match: "/actuator/beans", rule: "spring-actuator-high", severity: "high", re: /"contexts"\s*:|"dependencies"\s*:/i, allowsHtml: false },
  { match: "/actuator/httptrace", rule: "spring-actuator-high", severity: "high", re: /"traces"\s*:\s*\[/i, allowsHtml: false },
  { match: "/actuator/httpexchanges", rule: "spring-actuator-high", severity: "high", re: /"exchanges"\s*:\s*\[/i, allowsHtml: false },
  { match: "/actuator/threaddump", rule: "spring-actuator-high", severity: "high", re: /"threads"\s*:|"threadName"/i, allowsHtml: false },
  { match: "/actuator/logfile", rule: "spring-actuator-high", severity: "high", re: /\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}.*(?:INFO|WARN|ERROR|DEBUG)/i, allowsHtml: false },
  { match: "/druid/", rule: "middleware-console-exposure", severity: "high", re: /druid\s+stat\s+index|druid\s+monitor/i, allowsHtml: true },
  { match: "/nacos", rule: "middleware-console-exposure", severity: "high", re: /<title>\s*Nacos\s*<\/title>|nacos-console/i, allowsHtml: true },
  // Medium Actuator & API docs
  { match: "/actuator/loggers", rule: "spring-actuator-medium", severity: "medium", re: /"levels"\s*:|"loggers"\s*:/i, allowsHtml: false },
  { match: "/actuator/conditions", rule: "spring-actuator-medium", severity: "medium", re: /"positiveMatches"|"negativeMatches"/i, allowsHtml: false },
  { match: "/actuator/scheduledtasks", rule: "spring-actuator-medium", severity: "medium", re: /"cron"\s*:|"fixedDelay"|"fixedRate"/i, allowsHtml: false },
  { match: "swagger", rule: "swagger-ui-exposure", severity: "medium", re: /swagger-ui|swaggerui/i, allowsHtml: true },
  { match: "/doc.html", rule: "swagger-ui-exposure", severity: "medium", re: /knife4j|swagger-bootstrap-ui/i, allowsHtml: true },
  { match: "api-docs", rule: "openapi-docs-exposure", severity: "medium", re: /"openapi"\s*:|"swagger"\s*:|"paths"\s*:/i, allowsHtml: false },
  { match: "openapi", rule: "openapi-docs-exposure", severity: "medium", re: /"openapi"\s*:|"swagger"\s*:/i, allowsHtml: false },
  // Low Actuator discovery & metrics
  { match: "/actuator/health", rule: "spring-actuator-low", severity: "low", re: /"status"\s*:\s*"(?:UP|DOWN|OUT_OF_SERVICE|UNKNOWN)"/i, allowsHtml: false },
  { match: "/actuator/info", rule: "spring-actuator-low", severity: "low", re: /^\s*\{[\s\S]*\}\s*$/, allowsHtml: false },
  { match: "/actuator/metrics", rule: "spring-actuator-low", severity: "low", re: /"names"\s*:\s*\[/i, allowsHtml: false },
  { match: "/actuator/prometheus", rule: "spring-actuator-low", severity: "low", re: /^#\s*(?:HELP|TYPE)\s+[a-zA-Z_]/m, allowsHtml: false },
  { match: "/actuator", rule: "spring-actuator-low", severity: "low", re: /"_links"\s*:/i, allowsHtml: false },
]

export function evaluateSensitiveExposure({
  status,
  path,
  method = "GET",
  bodySample = "",
  contentType = "",
  contentDisposition = "",
  contentLength = 0,
  rootBodyHash = "",
}) {
  if (!(status >= 200 && status < 300)) return null
  const normalizedPath = String(path || "")
  const normalizedMethod = String(method || "GET").toUpperCase()
  const body = String(bodySample || "")
  const bodyHash = createHash("sha256").update(body).digest("hex").slice(0, 16)
  if (normalizedMethod !== "HEAD" && rootBodyHash && bodyHash === rootBodyHash) return null

  const isHtml = /text\/html/i.test(contentType) && /<html|<!doctype html/i.test(body.slice(0, 512))

  for (const item of EXPOSURE_RULES) {
    if (!normalizedPath.includes(item.match)) continue
    if (item.headOnly) {
      if (normalizedMethod !== "HEAD") return null
      const ct = String(contentType || "").toLowerCase()
      const cd = String(contentDisposition || "").toLowerCase()
      const ok =
        ct.includes("octet-stream") ||
        ct.includes("hprof") ||
        ct.includes("gzip") ||
        cd.includes("heapdump") ||
        cd.includes("hprof") ||
        (Number(contentLength) > 65536 && !ct.includes("text/html"))
      if (!ok) continue
      return {
        severity: item.severity,
        root_cause: item.rule,
        path: normalizedPath,
        evidence: `HEAD ${normalizedPath} HTTP ${status}; rule=${item.rule} (body not downloaded)`,
      }
    }
    if (!item.allowsHtml && isHtml) return null
    if (item.re && item.re.test(body)) {
      return {
        severity: item.severity,
        root_cause: item.rule,
        path: normalizedPath,
        evidence: `${normalizedMethod} ${normalizedPath} HTTP ${status}; rule=${item.rule} (body redacted)`,
      }
    }
  }
  return null
}

function parseFlags(argv) {
  const out = {}
  for (let i = 0; i < argv.length; i += 1) {
    const k = argv[i]
    if (!k.startsWith("--")) continue
    const next = argv[i + 1]
    if (next == null || next.startsWith("--")) {
      out[k.slice(2)] = true
    } else {
      out[k.slice(2)] = next
      i += 1
    }
  }
  return out
}

const isCliEntry = process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]
if (isCliEntry) {
  const [, , cmd, ...rest] = process.argv
  const flags = parseFlags(rest)
  if (cmd === "plan") {
    const plan = buildScanPlan({
      rootUrl: flags["root-url"],
      rootDomain: flags["root-domain"],
      includeSubdomains: flags["include-subdomains"] !== "false",
      authorizedBy: flags["authorized-by"],
    })
    process.stdout.write(`${JSON.stringify(plan, null, 2)}\n`)
  } else {
    process.stderr.write("Usage: dosecurity_plan.mjs plan --root-url <url> --root-domain <domain> --authorized-by <actor>\n")
    process.exitCode = 1
  }
}
