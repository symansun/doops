#!/usr/bin/env node

import { createHash } from "node:crypto"
import { realpathSync } from "node:fs"
import { isIP } from "node:net"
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

const SECRET_META_RE = /password|passwd|secret|token|cookie|private[_-]?key|api[_-]?key|access[_-]?key|authorization/i

const BARE_PUBLIC_SUFFIXES = new Set([
  "co.uk",
  "org.uk",
  "ac.uk",
  "gov.uk",
  "com.cn",
  "edu.cn",
  "gov.cn",
  "org.cn",
  "net.cn",
  "ac.cn",
  "com.au",
  "co.jp",
  "com.hk",
  "com.tw",
])

const FORBIDDEN_HOSTNAMES = new Set([
  "localhost",
  "metadata.google.internal",
  "metadata.goog",
  "instance-data",
])

const DOMAIN_LABEL_RE = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/

export function normalizeHost(host) {
  let value = String(host || "").trim().toLowerCase()
  if (value.startsWith("[") && value.endsWith("]")) {
    value = value.slice(1, -1)
  }
  return value.replace(/\.$/, "")
}

function parseIPv4Octets(ip) {
  const parts = ip.split(".")
  if (parts.length !== 4) return null
  const octets = parts.map((p) => (/^\d+$/.test(p) ? Number(p) : -1))
  if (octets.some((n) => n < 0 || n > 255)) return null
  return octets
}

function isForbiddenIPv4(octets) {
  const [a, b, c, d] = octets
  if (a === 0) return "unspecified IPv4 address (0.0.0.0/8) is forbidden"
  if (a === 127) return "loopback IPv4 address (127.0.0.0/8) is forbidden"
  if (a === 169 && b === 254) return "link-local/metadata IPv4 address (169.254.0.0/16) is forbidden"
  if (a === 100 && b === 100 && c === 100 && d === 200) return "cloud metadata IPv4 address (100.100.100.200) is forbidden"
  return null
}

function expandIPv6Groups(rawIp) {
  const ip = rawIp.split("%", 1)[0].toLowerCase()
  let work = ip
  // Convert trailing dotted-quad IPv4 suffix (e.g. ::ffff:127.0.0.1) into two hex groups.
  const lastColon = work.lastIndexOf(":")
  if (lastColon !== -1 && work.slice(lastColon + 1).includes(".")) {
    const octets = parseIPv4Octets(work.slice(lastColon + 1))
    if (!octets) return null
    const hi = ((octets[0] << 8) | octets[1]).toString(16)
    const lo = ((octets[2] << 8) | octets[3]).toString(16)
    work = `${work.slice(0, lastColon + 1)}${hi}:${lo}`
  }
  const halves = work.split("::")
  if (halves.length > 2) return null
  const left = halves[0] ? halves[0].split(":") : []
  const right = halves.length === 2 && halves[1] ? halves[1].split(":") : []
  const missing = halves.length === 2 ? 8 - (left.length + right.length) : 0
  if (missing < 0 || (halves.length === 1 && left.length !== 8)) return null
  const full = [...left, ...Array(missing).fill("0"), ...right]
  if (full.length !== 8) return null
  const nums = full.map((g) => (/^[0-9a-f]{1,4}$/.test(g) ? parseInt(g, 16) : -1))
  if (nums.some((n) => n < 0)) return null
  return nums
}

export function getForbiddenHostReason(rawHost) {
  const host = normalizeHost(rawHost)
  if (!host) return "host is required"
  if (FORBIDDEN_HOSTNAMES.has(host) || host.endsWith(".localhost")) {
    return `loopback/metadata hostname "${host}" is forbidden`
  }

  const bareIp = host.split("%", 1)[0]
  const ipVer = isIP(bareIp)
  if (ipVer === 4) {
    const octets = parseIPv4Octets(bareIp)
    return octets ? isForbiddenIPv4(octets) : "invalid IPv4 host"
  }
  if (ipVer === 6) {
    const groups = expandIPv6Groups(bareIp)
    if (!groups) return "invalid IPv6 host"
    const allZero = groups.every((g) => g === 0)
    if (allZero) return "unspecified IPv6 address (::) is forbidden"
    const isLoopback = groups.slice(0, 7).every((g) => g === 0) && groups[7] === 1
    if (isLoopback) return "loopback IPv6 address (::1) is forbidden"
    // fe80::/10 => 0xfe80 .. 0xfebf
    if ((groups[0] & 0xffc0) === 0xfe80) {
      return "link-local IPv6 address (fe80::/10) is forbidden"
    }
    // AWS IMDSv2 IPv6 endpoint fd00:ec2::254
    if (
      groups[0] === 0xfd00 &&
      groups[1] === 0x0ec2 &&
      groups[2] === 0 &&
      groups[3] === 0 &&
      groups[4] === 0 &&
      groups[5] === 0 &&
      groups[6] === 0 &&
      groups[7] === 0x0254
    ) {
      return "cloud metadata IPv6 address (fd00:ec2::254) is forbidden"
    }
    // IPv4-mapped IPv6 ::ffff:a.b.c.d
    if (groups.slice(0, 5).every((g) => g === 0) && groups[5] === 0xffff) {
      const octets = [groups[6] >> 8, groups[6] & 0xff, groups[7] >> 8, groups[7] & 0xff]
      return isForbiddenIPv4(octets)
    }
    return null
  }
  return null
}

function validateRootDomain(normalizedDomain) {
  const forbidden = getForbiddenHostReason(normalizedDomain)
  if (forbidden) {
    throw new Error(`rootDomain rejected: ${forbidden}`)
  }
  const bare = normalizedDomain.split("%", 1)[0]
  if (isIP(bare)) {
    return { isIp: true }
  }
  const labels = normalizedDomain.split(".")
  if (labels.length < 2) {
    throw new Error(`rootDomain "${normalizedDomain}" must not be a bare TLD or single-label host`)
  }
  if (labels.some((label) => !DOMAIN_LABEL_RE.test(label))) {
    throw new Error(`rootDomain "${normalizedDomain}" contains invalid DNS label`)
  }
  if (BARE_PUBLIC_SUFFIXES.has(normalizedDomain)) {
    throw new Error(`rootDomain "${normalizedDomain}" is a bare public suffix and cannot be used as a scan root`)
  }
  return { isIp: false }
}

function requireFiniteNumber(value, name) {
  const n = Number(value)
  if (!Number.isFinite(n)) {
    throw new Error(`${name} must be a finite number`)
  }
  return n
}

export function isHostInScope(host, rootDomain, includeSubdomains = true) {
  const normalizedHost = normalizeHost(host)
  const normalizedRoot = normalizeHost(rootDomain)
  if (!normalizedHost || !normalizedRoot) return false
  if (isIP(normalizedRoot.split("%", 1)[0])) {
    return normalizedHost === normalizedRoot
  }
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
  const { isIp: domainIsIp } = validateRootDomain(normalizedDomain)

  const host = normalizeHost(url.hostname)
  const hostForbidden = getForbiddenHostReason(host)
  if (hostForbidden) {
    throw new Error(`rootUrl host rejected: ${hostForbidden}`)
  }
  if (!isHostInScope(host, normalizedDomain, includeSubdomains)) {
    throw new Error(`${host} is outside authorized root domain ${normalizedDomain}`)
  }

  const rps = requireFiniteNumber(rateLimit.requestsPerSecond ?? DEFAULT_RATE_LIMIT.requestsPerSecond, "rateLimit.requestsPerSecond")
  const delayMs = requireFiniteNumber(rateLimit.delayMs ?? DEFAULT_RATE_LIMIT.delayMs, "rateLimit.delayMs")
  const maxRequests = requireFiniteNumber(requestBudget.maxRequests ?? DEFAULT_REQUEST_BUDGET.maxRequests, "requestBudget.maxRequests")
  const maxHosts = requireFiniteNumber(requestBudget.maxHosts ?? DEFAULT_REQUEST_BUDGET.maxHosts, "requestBudget.maxHosts")
  const maxDepth = requireFiniteNumber(requestBudget.maxDepth ?? DEFAULT_REQUEST_BUDGET.maxDepth, "requestBudget.maxDepth")

  const allowSubs = Boolean(includeSubdomains) && !domainIsIp

  return {
    schema: "dosecurity.scan-plan.v1",
    createdAt: new Date().toISOString(),
    mode: "low-speed-readonly",
    authorizedBy: String(authorizedBy).trim(),
    scope: {
      rootUrl: url.toString(),
      rootDomain: normalizedDomain,
      includeSubdomains: allowSubs,
      allowedHosts: allowSubs ? [`*.${normalizedDomain}`, normalizedDomain] : [host],
    },
    rateLimit: {
      requestsPerSecond: Math.min(2, Math.max(1, rps)),
      concurrency: 1,
      delayMs: Math.max(200, delayMs),
    },
    requestBudget: {
      maxRequests: Math.min(DEFAULT_REQUEST_BUDGET.maxRequests, Math.max(1, maxRequests)),
      maxHosts: Math.min(DEFAULT_REQUEST_BUDGET.maxHosts, Math.max(1, maxHosts)),
      maxDepth: Math.min(DEFAULT_REQUEST_BUDGET.maxDepth, Math.max(1, maxDepth)),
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

const CRITICAL_ACTUATOR_LINKS_RE = /"(?:shutdown|restart|refresh)"\s*:/i

function hasDangerousActuatorLinks(body) {
  try {
    const parsed = JSON.parse(body)
    if (parsed && typeof parsed === "object" && parsed._links && typeof parsed._links === "object") {
      return Object.keys(parsed._links).some((k) => /^(?:shutdown|restart|refresh)$/i.test(k))
    }
  } catch {
    // Fallback for truncated JSON samples.
  }
  return /"_links"\s*:[\s\S]*"(?:shutdown|restart|refresh)"\s*:/i.test(body) || CRITICAL_ACTUATOR_LINKS_RE.test(body)
}

const EXPOSURE_RULES = [
  // Critical sensitive files & critical Actuator endpoints
  { pathRe: /(?:^|\/)\.git\/config$/i, rule: "git-config-exposure", severity: "critical", re: /\[core\]|repositoryformatversion/i, allowsHtml: false },
  { pathRe: /(?:^|\/)\.git\/HEAD$/i, rule: "git-head-exposure", severity: "critical", re: /^\s*ref:\s*refs\//i, allowsHtml: false },
  { pathRe: /(?:^|\/)\.git(?:\/|$)/i, rule: "git-config-exposure", severity: "critical", re: /\[core\]|repositoryformatversion/i, allowsHtml: false },
  {
    pathRe: /(?:^|\/)\.env(?:\.(?:local|prod|production|dev|development|staging|test|bak|backup|example|dist))?\/?$/i,
    rule: "dotenv-exposure",
    severity: "critical",
    re: /^[A-Z][A-Z0-9_]{2,}\s*=.+/m,
    allowsHtml: false,
  },
  { pathRe: /(?:^|\/)actuator\/env\/?$/i, rule: "spring-actuator-critical", severity: "critical", re: /"activeProfiles"|"propertySources"|"systemProperties"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/heapdump\/?$/i, rule: "spring-actuator-critical", severity: "critical", headOnly: true, allowsHtml: false },
  { pathRe: /(?:^|\/)heapdump\/?$/i, rule: "spring-actuator-critical", severity: "critical", headOnly: true, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/jolokia(?:\/|$)/i, rule: "spring-actuator-critical", severity: "critical", re: /"request"\s*:|"value"\s*:|jolokia/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/gateway\/routes(?:\/|$)/i, rule: "spring-actuator-critical", severity: "critical", re: /"route_id"|"predicate"|"filters"/i, allowsHtml: false },
  // High Actuator & middleware consoles
  { pathRe: /(?:^|\/)actuator\/configprops\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"contexts"\s*:|"beans"\s*:/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/mappings\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"dispatcherServlets"|"servletFilters"|"requestMappingConditions"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/beans\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"contexts"\s*:|"dependencies"\s*:/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/httptrace\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"traces"\s*:\s*\[/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/httpexchanges\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"exchanges"\s*:\s*\[/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/threaddump\/?$/i, rule: "spring-actuator-high", severity: "high", re: /"threads"\s*:|"threadName"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/logfile\/?$/i, rule: "spring-actuator-high", severity: "high", re: /\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}.*(?:INFO|WARN|ERROR|DEBUG)/i, allowsHtml: false },
  { pathRe: /(?:^|\/)druid(?:\/|$)/i, rule: "middleware-console-exposure", severity: "high", re: /druid\s+stat\s+index|druid\s+monitor/i, allowsHtml: true },
  { pathRe: /(?:^|\/)nacos(?:\/|$)/i, rule: "middleware-console-exposure", severity: "high", re: /<title>\s*Nacos\s*<\/title>|nacos-console/i, allowsHtml: true },
  // Medium Actuator & API docs (aligned with references/deep-audit-playbook.md)
  { pathRe: /(?:^|\/)actuator\/loggers(?:\/|$)/i, rule: "spring-actuator-medium", severity: "medium", re: /"levels"\s*:|"loggers"\s*:/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/conditions\/?$/i, rule: "spring-actuator-medium", severity: "medium", re: /"positiveMatches"|"negativeMatches"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/scheduledtasks\/?$/i, rule: "spring-actuator-medium", severity: "medium", re: /"cron"\s*:|"fixedDelay"|"fixedRate"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/caches(?:\/|$)/i, rule: "spring-actuator-medium", severity: "medium", re: /"cacheManagers"\s*:|"caches"\s*:/i, allowsHtml: false },
  { pathRe: /(?:^|\/)(?:swagger(?:-ui(?:\.html)?|-resources)?|v\d+\/swagger[^/]*)(?:\/|$)/i, rule: "swagger-ui-exposure", severity: "medium", re: /swagger-ui|swaggerui/i, allowsHtml: true },
  { pathRe: /(?:^|\/)doc\.html$/i, rule: "swagger-ui-exposure", severity: "medium", re: /knife4j|swagger-bootstrap-ui/i, allowsHtml: true },
  { pathRe: /(?:^|\/)(?:v\d+\/)?api-docs(?:\/|$|\.(?:json|ya?ml)$)/i, rule: "openapi-docs-exposure", severity: "medium", re: /"openapi"\s*:|"swagger"\s*:|"paths"\s*:/i, allowsHtml: false },
  { pathRe: /(?:^|\/)openapi(?:\.(?:json|ya?ml))?$/i, rule: "openapi-docs-exposure", severity: "medium", re: /"openapi"\s*:|"swagger"\s*:/i, allowsHtml: false },
  // Low Actuator discovery & metrics (escalates to critical if _links exposes shutdown/restart/refresh)
  { pathRe: /(?:^|\/)actuator\/health(?:\/|$)/i, rule: "spring-actuator-low", severity: "low", re: /"status"\s*:\s*"(?:UP|DOWN|OUT_OF_SERVICE|UNKNOWN)"/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/info\/?$/i, rule: "spring-actuator-low", severity: "low", re: /^\s*\{[\s\S]*\}\s*$/, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/metrics(?:\/|$)/i, rule: "spring-actuator-low", severity: "low", re: /"names"\s*:\s*\[/i, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/prometheus\/?$/i, rule: "spring-actuator-low", severity: "low", re: /^#\s*(?:HELP|TYPE)\s+[a-zA-Z_]/m, allowsHtml: false },
  { pathRe: /(?:^|\/)actuator\/?$/i, rule: "spring-actuator-low", severity: "low", re: /"_links"\s*:/i, allowsHtml: false, checkDangerousLinks: true },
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
  const pathOnly = normalizedPath.split(/[?#]/, 1)[0]
  const normalizedMethod = String(method || "GET").toUpperCase()
  const body = String(bodySample || "")
  const bodyHash = createHash("sha256").update(body).digest("hex").slice(0, 16)
  if (normalizedMethod !== "HEAD" && rootBodyHash && bodyHash === rootBodyHash) return null

  const isHtml = /text\/html/i.test(contentType) && /<html|<!doctype html/i.test(body.slice(0, 512))

  for (const item of EXPOSURE_RULES) {
    if (!item.pathRe.test(pathOnly)) continue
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
      let severity = item.severity
      let rule = item.rule
      if (item.checkDangerousLinks && hasDangerousActuatorLinks(body)) {
        severity = "critical"
        rule = "spring-actuator-critical"
      }
      return {
        severity,
        root_cause: rule,
        path: normalizedPath,
        evidence: `${normalizedMethod} ${normalizedPath} HTTP ${status}; rule=${rule} (body redacted)`,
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

const USAGE =
  "Usage: dosecurity_plan.mjs plan --root-url <url> --root-domain <domain> --authorized-by <actor> [--include-subdomains true|false]\n"

function resolveIsCliEntry() {
  if (!process.argv[1]) return false
  try {
    return realpathSync(fileURLToPath(import.meta.url)) === realpathSync(process.argv[1])
  } catch {
    return fileURLToPath(import.meta.url) === process.argv[1]
  }
}

if (resolveIsCliEntry()) {
  const [, , cmd, ...rest] = process.argv
  if (cmd === "--help" || cmd === "-h" || rest.includes("--help") || rest.includes("-h")) {
    process.stdout.write(USAGE)
    process.exitCode = 0
  } else if (cmd === "plan") {
    const flags = parseFlags(rest)
    try {
      const plan = buildScanPlan({
        rootUrl: flags["root-url"],
        rootDomain: flags["root-domain"],
        includeSubdomains: flags["include-subdomains"] !== "false",
        authorizedBy: flags["authorized-by"],
      })
      process.stdout.write(`${JSON.stringify(plan, null, 2)}\n`)
    } catch (err) {
      process.stderr.write(`error: ${err instanceof Error ? err.message : String(err)}\n`)
      process.exitCode = 1
    }
  } else {
    process.stderr.write(USAGE)
    process.exitCode = 1
  }
}
