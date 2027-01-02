import type { Target } from "../core/client.ts"
import type { FindingSeverity } from "../monitor/inspection-scoring.ts"
import type {
  VulnerabilityCMDBCatalog,
  VulnerabilityCMDBMachineRef,
  VulnerabilityCMDBRepoRef,
  VulnerabilityCMDBSystemRef,
} from "./asset-context.ts"

export type {
  VulnerabilityCMDBCatalog,
  VulnerabilityCMDBMachineRef,
  VulnerabilityCMDBRepoRef,
  VulnerabilityCMDBSystemRef,
}

export type VulnerabilityStatus =
  | "open"
  | "triaged"
  | "in_progress"
  | "pending_verify"
  | "closed"
  | "waived"

export type VulnerabilityCategory = "host" | "code" | "web"

export type VulnerabilitySourceType = "external_report" | "internal_scan" | "manual"

export interface VulnerabilityTimelineEntry {
  at: string
  actor: string
  action: string
  note?: string
}

export interface VulnerabilityRecord {
  id: string
  revision: number
  title: string
  fingerprint: string
  severity: FindingSeverity
  status: VulnerabilityStatus
  asset_name: string
  asset_kind: string
  source_type: VulnerabilitySourceType
  cve_id: string
  owner: string
  due_date: string
  cluster: string
  instance: string
  business_system: string
  business_system_id: string
  endpoint_path: string
  machine_id: string
  machine_name: string
  summary: string
  remediation: string
  source_report: string
  workspace_path: string
  import_session_id: string
  verified_run_id: string
  waive_reason: string
  first_seen_at: string
  updated_at: string
  timeline: VulnerabilityTimelineEntry[]
}

export interface VulnerabilityDraftInput {
  title: string
  severity?: string
  status?: string
  cve_id?: string
  asset_name?: string
  asset_kind?: string
  business_system?: string
  business_system_id?: string
  endpoint_path?: string
  machine_id?: string
  machine_name?: string
  owner?: string
  due_date?: string
  summary?: string
  remediation?: string
  source_type?: VulnerabilitySourceType
  source_report?: string
  workspace_path?: string
  import_session_id?: string
  verified_run_id?: string
  waive_reason?: string
  cluster?: string
  instance?: string
}

export interface RawCatalogVulnerabilityRow {
  id: string
  kind: string
  name: string
  environment?: string
  cluster?: string
  instance?: string
  details?: Record<string, string>
  attributes?: Record<string, unknown>
  revision: number
}

export const VULN_STATUS_META: Record<
  VulnerabilityStatus,
  { label: string; variant: "danger" | "warning" | "primary" | "success" | "outline" }
> = {
  open: { label: "待确认", variant: "danger" },
  triaged: { label: "待修复", variant: "warning" },
  in_progress: { label: "修复中", variant: "primary" },
  pending_verify: { label: "待复测", variant: "primary" },
  closed: { label: "已关闭", variant: "success" },
  waived: { label: "已豁免", variant: "outline" },
}

export const VULN_CATEGORY_META: Record<
  VulnerabilityCategory,
  { label: string; assetKind: string; variant: "primary" | "warning" | "outline" }
> = {
  host: { label: "主机漏洞", assetKind: "machine", variant: "warning" },
  code: { label: "代码漏洞", assetKind: "repository", variant: "primary" },
  web: { label: "网站漏洞", assetKind: "website", variant: "outline" },
}

export function resolveVulnerabilityCategory(assetKind?: string): VulnerabilityCategory {
  const k = (assetKind || "").trim().toLowerCase()
  if (k === "repository" || k === "code" || k === "repo" || k === "source") return "code"
  if (k === "website" || k === "web" || k === "domain" || k === "url") return "web"
  return "host"
}

export function vulnCategoryToAssetKind(category: VulnerabilityCategory): string {
  return VULN_CATEGORY_META[category].assetKind
}

export const VULN_SOURCE_LABELS: Record<VulnerabilitySourceType, string> = {
  external_report: "外部报告（AI 导入）",
  internal_scan: "平台巡检转入",
  manual: "手工登记",
}

const VALID_SEVERITIES = new Set<FindingSeverity>(["critical", "high", "medium", "low", "info"])
const VALID_STATUSES = new Set<VulnerabilityStatus>([
  "open",
  "triaged",
  "in_progress",
  "pending_verify",
  "closed",
  "waived",
])

export function parseVulnSeverityToken(raw?: string): FindingSeverity | null {
  const v = (raw || "").trim().toLowerCase()
  if (!v) return null
  if (VALID_SEVERITIES.has(v as FindingSeverity)) return v as FindingSeverity
  if (v === "severe" || v === "urgent" || v === "p0" || v.includes("超危") || v.includes("严重") || v.includes("危急") || v.includes("紧急")) {
    return "critical"
  }
  if (v === "p1" || v.includes("高危") || v === "高") return "high"
  if (v === "warn" || v === "warning" || v === "moderate" || v === "p2" || v.includes("中危") || v === "中") return "medium"
  if (v === "p3" || v.includes("低危") || v === "低") return "low"
  if (v === "informational" || v === "note" || v.includes("信息") || v.includes("提示")) return "info"
  return null
}

export function normalizeVulnSeverity(raw?: string): FindingSeverity {
  return parseVulnSeverityToken(raw) ?? "medium"
}

export function extractTitleSeverityHint(title?: string): FindingSeverity | null {
  const t = (title || "").trim()
  if (!t) return null
  const matches = [...t.matchAll(/[（(\[【]\s*(超危|严重|危急|高危|中危|低危|信息|critical|high|medium|low|info)\s*[）)\]】]/gi)]
  if (matches.length === 0) return null
  const last = matches[matches.length - 1][1]
  return parseVulnSeverityToken(last)
}

export function reconcileVulnerabilitySeverity(
  rawSeverity?: string,
  title?: string,
): {
  severity: FindingSeverity
  conflict?: { declared: FindingSeverity; titleHint: FindingSeverity }
} {
  const declared = parseVulnSeverityToken(rawSeverity)
  const titleHint = extractTitleSeverityHint(title)
  if (titleHint && declared && declared !== titleHint) {
    return { severity: titleHint, conflict: { declared, titleHint } }
  }
  if (declared) return { severity: declared }
  if (titleHint) return { severity: titleHint }
  return { severity: "medium" }
}

const SEVERITY_ZH_TAG: Record<FindingSeverity, string> = {
  critical: "严重",
  high: "高危",
  medium: "中危",
  low: "低危",
  info: "信息",
}

export function syncTitleSeverityTag(title: string, severity: FindingSeverity): string {
  const trimmed = title.trim()
  if (!trimmed) return trimmed
  const tagRe = /([（(\[【])\s*(?:超危|严重|危急|高危|中危|低危|信息|critical|high|medium|low|info)\s*([）)\]】])\s*$/i
  if (!tagRe.test(trimmed)) return trimmed
  return trimmed.replace(tagRe, `$1${SEVERITY_ZH_TAG[severity]}$2`)
}

const AGGREGATE_REPORT_NAME_PATTERNS: readonly RegExp[] = [
  /\d+\s*套(?:在网)?(?:业务)?系统/,
  /等\s*\d+\s*(?:个|套)?(?:在网)?(?:业务)?系统/,
  /(?:渗透测试|漏洞扫描|安全评估|安全审查|专项检查)(?:汇总)?报告/,
  /(?:演练期|暑期|年度|季度|专项)重点系统/,
  /及内网(?:业务)?系统$/,
  /(?:汇总|批量)报告/,
]

export function isAggregateReportSystemName(name?: string): boolean {
  const s = (name || "").trim()
  if (!s) return false
  return AGGREGATE_REPORT_NAME_PATTERNS.some((re) => re.test(s))
}

const CODE_AUDIT_REPORT_RE = /(?:代码安全审查|代码审计|源码审计|静态扫描|SAST|SCA)/i
const CODE_VULN_SIGNAL_RE =
  /(?:代码审查|源码(?:仓|中|硬编码)|硬编码(?:口令|密钥|凭据|超级口令|AccessKey)|Dockerfile|CI\s*流水线|依赖树|构建链依赖|node-sass|axios\s+\d|\.NET\s*\d|Program\.cs|Consts\.cs|WebSocketHandler|v-html|localStorage|mybatis|Gitleaks)/i
const HOST_INFRA_VULN_RE =
  /(?:\bRDP\b|远程桌面|OpenSSH|SSH\s*(?:弱口令|漏洞|协议)|已弃用\s*TLS|TLS\s*1\.[01]|SSLv[23]|DNS\s*递归|53\s*端口|\bSNMP\b|\bSMB\b|NetBIOS|主机漏洞扫描|内核漏洞|操作系统补丁)/i
const WEB_VULN_SIGNAL_RE =
  /(?:SQL\s*注入|SQLi|XSS|跨站脚本|CSRF|SSRF|SSTI|Swagger|Actuator|api-docs|openapi|未授权访问|垂直越权|水平越权|越权漏洞|文件上传|web\s*弱口令|验证码|短信轰炸|URL\s*重定向|目录遍历|webpack|jQuery|接口信息泄露|报错信息泄露|配置信息泄露|敏感信息泄露|备份文件泄露|提示词注入|JeecgBoot|命令注入|代码执行|逻辑漏洞|用户枚举|CORS)/i

function extractUrlsFromText(text?: string): string[] {
  if (!text) return []
  const matches = text.match(/https?:\/\/[^\s"'<>，。；、）)】\]]+/gi) ?? []
  return matches.map((u) => u.replace(/[.,;:!?。，；：！？]+$/, ""))
}

export function extractVulnerabilityEndpointPath(input: {
  endpoint_path?: string
  asset_name?: string
  summary?: string
}): string {
  const explicit = (input.endpoint_path || "").trim()
  if (explicit) {
    return normalizeEndpointPath(explicit)
  }
  const urls = [...extractUrlsFromText(input.asset_name), ...extractUrlsFromText(input.summary)]
  for (const raw of urls) {
    try {
      const parsed = new URL(raw)
      const path = normalizeEndpointPath(parsed.pathname)
      if (path && path !== "/") return path
    } catch {
      // ignore malformed url
    }
  }
  return ""
}

function normalizeEndpointPath(raw: string): string {
  const trimmed = raw.trim().split(/[?#]/)[0] || ""
  if (!trimmed) return ""
  const withSlash = trimmed.startsWith("/") ? trimmed : `/${trimmed}`
  if (withSlash.length > 1 && withSlash.endsWith("/")) {
    return withSlash.slice(0, -1)
  }
  return withSlash
}

function looksLikeRepoSlug(raw: string): boolean {
  const s = raw.trim()
  if (!s || s.includes("://") || /\s/.test(s)) return false
  if (/^\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?$/.test(s)) return false
  if (s.includes(":")) return false
  return /^[a-z0-9._-]+\/[a-z0-9._-]+(?:\/[a-z0-9._-]+)*$/i.test(s)
}

function looksLikeDomainOrHostPort(raw: string): boolean {
  const s = raw.trim().replace(/^https?:\/\//i, "").split(/[/?#]/)[0]
  if (!s) return false
  return /^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?$/i.test(s)
}

export function inferVulnerabilityAssetKind(input: {
  asset_kind?: string
  asset_name?: string
  title?: string
  summary?: string
  source_report?: string
  matchedRepo?: boolean
}): "machine" | "repository" | "website" {
  const explicitKind = (input.asset_kind || "").trim().toLowerCase()
  const asset = (input.asset_name || "").trim()
  const title = (input.title || "").trim()
  const summary = (input.summary || "").trim()
  const report = (input.source_report || "").trim()
  const combined = `${title} ${summary}`

  if (
    explicitKind === "repository" ||
    explicitKind === "code" ||
    explicitKind === "repo" ||
    explicitKind === "source" ||
    input.matchedRepo ||
    CODE_AUDIT_REPORT_RE.test(report) ||
    (looksLikeRepoSlug(asset) && !looksLikeDomainOrHostPort(asset)) ||
    CODE_VULN_SIGNAL_RE.test(combined)
  ) {
    return "repository"
  }

  if (HOST_INFRA_VULN_RE.test(combined)) {
    return "machine"
  }

  const hasHttpUrl = extractUrlsFromText(`${asset} ${summary}`).length > 0
  if (WEB_VULN_SIGNAL_RE.test(combined)) {
    return "website"
  }
  if (hasHttpUrl) {
    return "website"
  }

  if (explicitKind === "website" || explicitKind === "web" || explicitKind === "domain" || explicitKind === "url") {
    return "website"
  }
  if (explicitKind === "machine" || explicitKind === "host" || explicitKind === "server" || explicitKind === "ip") {
    return "machine"
  }
  if (looksLikeDomainOrHostPort(asset) && !/^\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?$/.test(asset)) {
    return "website"
  }
  return "machine"
}

export function normalizeVulnStatus(raw?: string): VulnerabilityStatus {
  const v = (raw || "").trim().toLowerCase() as VulnerabilityStatus
  return VALID_STATUSES.has(v) ? v : "open"
}

export function normalizeVulnSource(raw?: string): VulnerabilitySourceType {
  if (raw === "external_report" || raw === "internal_scan" || raw === "manual") return raw
  return "external_report"
}

export function buildVulnerabilityFingerprint(input: {
  title: string
  cve_id?: string
  asset_name?: string
  endpoint_path?: string
}): string {
  const key = [
    (input.cve_id || "").trim().toLowerCase(),
    (input.asset_name || "").trim().toLowerCase(),
    (input.endpoint_path || "").trim().toLowerCase(),
    input.title.trim().toLowerCase().replace(/\s+/g, " "),
  ]
    .filter(Boolean)
    .join("|")
  let h1 = 0x811c9dc5
  let h2 = 0x9e3779b9
  for (let i = 0; i < key.length; i++) {
    const ch = key.charCodeAt(i)
    h1 = Math.imul(h1 ^ ch, 0x01000193) >>> 0
    h2 = Math.imul(h2 ^ (ch + i), 0x85ebca6b) >>> 0
  }
  return `vfp_${h1.toString(16).padStart(8, "0")}${h2.toString(16).padStart(8, "0")}`
}

function normalizeVulnTitleCore(title: string, assetName?: string): string {
  let s = title.trim().toLowerCase()
  const asset = (assetName || "").trim().toLowerCase()
  if (asset && s.startsWith(asset)) {
    s = s.slice(asset.length).replace(/^[\s·•:：-]+/, "")
  } else if (s.includes("·")) {
    const parts = s.split("·")
    if (parts.length >= 2) {
      s = parts.slice(1).join("·").trim()
    }
  }
  // Remove trailing severity markers and generic "漏洞" suffix for cross-report dedup.
  s = s.replace(/[（(\[【]\s*(?:超危|严重|危急|高危|中危|低危|信息|critical|high|medium|low|info)\s*[）)\]】]/gi, "")
  s = s.replace(/\s+/g, "").replace(/漏洞$/g, "")
  return s
}

export function buildVulnerabilitySemanticKey(input: {
  title: string
  cve_id?: string
  asset_name?: string
  endpoint_path?: string
  summary?: string
}): string {
  const asset = (input.asset_name || "")
    .trim()
    .toLowerCase()
    .replace(/^https?:\/\//, "")
    .split(/[/?#]/)[0]
  const endpoint = extractVulnerabilityEndpointPath({
    endpoint_path: input.endpoint_path,
    asset_name: input.asset_name,
    summary: input.summary,
  }).toLowerCase()
  const cve = (input.cve_id || "").trim().toLowerCase()
  const core = normalizeVulnTitleCore(input.title, input.asset_name)
  return [asset, endpoint, cve || core].filter(Boolean).join("|")
}

export type VulnerabilityCMDBMatchStatus =
  | "matched_exact"
  | "matched_alias"
  | "matched_machine"
  | "unmatched"
  | "rejected_aggregate"

export interface ResolvedVulnerabilityDraft {
  draft: VulnerabilityDraftInput
  matchStatus: VulnerabilityCMDBMatchStatus
  matchReason: string
  warnings: string[]
}

function normalizeSystemAlias(name: string): string {
  return name
    .trim()
    .toLowerCase()
    .replace(/[（(][^）)]*[）)]/g, "")
    .replace(/[\s\-_/·•]+/g, "")
    .replace(/(?:管理|应用|业务)?(?:系统|平台|网站)$/g, "")
}

function parseHostCandidates(assetName: string, summary: string): Array<{ host: string; hostPort: string; path: string }> {
  const out: Array<{ host: string; hostPort: string; path: string }> = []
  const seen = new Set<string>()
  const add = (host: string, hostPort: string, path: string) => {
    const h = host.trim().toLowerCase()
    const hp = hostPort.trim().toLowerCase()
    const p = normalizeEndpointPath(path) || "/"
    if (!h) return
    const key = `${hp}|${p}`
    if (seen.has(key)) return
    seen.add(key)
    out.push({ host: h, hostPort: hp || h, path: p })
  }

  for (const rawUrl of [...extractUrlsFromText(assetName), ...extractUrlsFromText(summary)]) {
    try {
      const u = new URL(rawUrl)
      add(u.hostname, u.host, u.pathname)
    } catch {
      // ignore
    }
  }

  // Also extract domain or IP(:port) tokens embedded inside asset_name (e.g. "pan.example.edu (document)").
  const hostTokens = assetName.match(/[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?/gi) ?? []
  for (const tok of hostTokens) {
    const clean = tok.toLowerCase()
    const hostOnly = clean.split(":")[0]
    add(hostOnly, clean, "/")
  }
  return out
}

function matchBusinessSystemByHost(
  candidates: readonly { host: string; hostPort: string; path: string }[],
  systems: readonly VulnerabilityCMDBSystemRef[],
): { system: VulnerabilityCMDBSystemRef; matchedBy: string } | null {
  let best: { system: VulnerabilityCMDBSystemRef; score: number; matchedBy: string } | null = null
  for (const cand of candidates) {
    for (const sys of systems) {
      for (const site of sys.websites ?? []) {
        const siteDomain = (site.domain || "").trim().toLowerCase().replace(/^https?:\/\//, "").split(/[/?#]/)[0]
        if (!siteDomain) continue
        const siteHostOnly = siteDomain.split(":")[0]
        const exactHostPort = siteDomain === cand.hostPort
        const exactHost = siteHostOnly === cand.host
        if (!exactHostPort && !exactHost) continue

        const sitePath = normalizeEndpointPath(site.path || "/") || "/"
        if (sitePath !== "/" && !cand.path.toLowerCase().startsWith(sitePath.toLowerCase())) {
          // Multi-tenant shared host (e.g. 192.0.2.10/app-a vs 192.0.2.10/app-b) requires path prefix alignment.
          continue
        }
        let score = exactHostPort ? 100 : 80
        score += sitePath === "/" ? 5 : 20 + sitePath.length
        if (sys.active !== false) score += 10
        if (!best || score > best.score) {
          best = {
            system: sys,
            score,
            matchedBy: sitePath !== "/" ? `${siteDomain}${sitePath}` : siteDomain,
          }
        }
      }
    }
  }
  return best ? { system: best.system, matchedBy: best.matchedBy } : null
}

function matchBusinessSystemByName(
  rawName: string,
  systems: readonly VulnerabilityCMDBSystemRef[],
): { system: VulnerabilityCMDBSystemRef; exact: boolean } | null {
  const trimmed = rawName.trim()
  if (!trimmed || isAggregateReportSystemName(trimmed)) return null
  const lower = trimmed.toLowerCase()
  const exact = systems.find((s) => s.name.trim().toLowerCase() === lower && s.active !== false) ??
    systems.find((s) => s.name.trim().toLowerCase() === lower)
  if (exact) return { system: exact, exact: true }

  const norm = normalizeSystemAlias(trimmed)
  if (norm.length < 2) return null
  const aliasMatches = systems.filter((s) => {
    const sNorm = normalizeSystemAlias(s.name)
    return sNorm.length >= 2 && sNorm === norm
  })
  if (aliasMatches.length === 1) {
    return { system: aliasMatches[0], exact: false }
  }
  const activeAlias = aliasMatches.filter((s) => s.active !== false)
  if (activeAlias.length === 1) {
    return { system: activeAlias[0], exact: false }
  }
  return null
}

export function resolveVulnerabilityDraftWithCMDB(
  input: VulnerabilityDraftInput,
  cmdb?: VulnerabilityCMDBCatalog | null,
): ResolvedVulnerabilityDraft {
  const warnings: string[] = []
  const systems = cmdb?.systems ?? []
  const machines = cmdb?.machines ?? []
  const repositories = cmdb?.repositories ?? []

  // 1. Reconcile severity against explicit title risk tag.
  const sevRes = reconcileVulnerabilitySeverity(input.severity, input.title)
  if (sevRes.conflict) {
    warnings.push(
      `等级与标题不一致（申报 ${sevRes.conflict.declared}，标题标注 ${sevRes.conflict.titleHint}），已自动按标题对齐`,
    )
  }

  // 2. Clean asset_name and extract endpoint_path.
  let assetName = (input.asset_name || "").trim()
  const summary = (input.summary || "").trim()
  const hostCandidates = parseHostCandidates(assetName, summary)
  if (isAggregateReportSystemName(assetName) && hostCandidates.length > 0) {
    warnings.push(`关联资产原为汇总报告名「${assetName}」，已自动提取真实主机 ${hostCandidates[0].hostPort}`)
    assetName = hostCandidates[0].hostPort
  }
  const endpointPath = extractVulnerabilityEndpointPath({
    endpoint_path: input.endpoint_path,
    asset_name: assetName,
    summary,
  })

  // 3. Match repository (for code vulnerabilities).
  const lowerAsset = assetName.toLowerCase()
  const matchedRepo = repositories.find((r) => {
    const rName = (r.name || "").trim().toLowerCase()
    const rPath = (r.details?.repo_path || "").trim().toLowerCase()
    const rUrl = (r.details?.url || "").trim().toLowerCase()
    return (
      (rName && (lowerAsset === rName || lowerAsset.includes(rName))) ||
      (rPath && (lowerAsset === rPath || lowerAsset.includes(rPath))) ||
      (rUrl && lowerAsset === rUrl)
    )
  })

  // 4. Smart 3-category classification.
  const inferredKind = inferVulnerabilityAssetKind({
    asset_kind: input.asset_kind,
    asset_name: assetName,
    title: input.title,
    summary,
    source_report: input.source_report,
    matchedRepo: Boolean(matchedRepo),
  })
  const origKind = (input.asset_kind || "").trim().toLowerCase()
  if (origKind && origKind !== "other" && resolveVulnerabilityCategory(origKind) !== resolveVulnerabilityCategory(inferredKind)) {
    warnings.push(
      `分类已自动校正：${VULN_CATEGORY_META[resolveVulnerabilityCategory(origKind)].label} → ${VULN_CATEGORY_META[resolveVulnerabilityCategory(inferredKind)].label}`,
    )
  }

  // 5. Match CMDB Machine by IPv4.
  let machineId = (input.machine_id || "").trim()
  let machineName = (input.machine_name || "").trim()
  let matchedMachine: VulnerabilityCMDBMachineRef | undefined
  if (machines.length > 0) {
    const ipCandidates = new Set<string>()
    for (const c of hostCandidates) {
      if (/^\d{1,3}(?:\.\d{1,3}){3}$/.test(c.host)) ipCandidates.add(c.host)
    }
    for (const m of machines) {
      const addr = (m.address || "").trim()
      if (addr && ipCandidates.has(addr)) {
        matchedMachine = m
        break
      }
    }
    if (matchedMachine) {
      machineId = matchedMachine.asset_id
      machineName = matchedMachine.name
    }
  }

  // 6. Deterministic CMDB Business System matching.
  const rawSystemId = (input.business_system_id || "").trim()
  const rawSystemName = (input.business_system || "").trim()
  let businessSystemId = ""
  let businessSystem = rawSystemName
  let matchStatus: VulnerabilityCMDBMatchStatus = "unmatched"
  let matchReason = ""

  const byId = rawSystemId ? systems.find((s) => s.asset_id === rawSystemId) : undefined
  if (byId) {
    businessSystemId = byId.asset_id
    businessSystem = byId.name
    matchStatus = "matched_exact"
    matchReason = `按 CMDB 系统 ID 关联「${byId.name}」`
  }

  if (!businessSystemId && hostCandidates.length > 0 && systems.length > 0) {
    const hostHit = matchBusinessSystemByHost(hostCandidates, systems)
    if (hostHit) {
      businessSystemId = hostHit.system.asset_id
      businessSystem = hostHit.system.name
      matchStatus = "matched_exact"
      matchReason = `按站点 ${hostHit.matchedBy} 匹配 CMDB「${hostHit.system.name}」`
    }
  }

  if (!businessSystemId && matchedMachine && systems.length > 0) {
    const sysTag = (matchedMachine.tags ?? []).find((t) => t.trim().toLowerCase().startsWith("sys:"))
    if (sysTag) {
      const tagName = sysTag.trim().slice(4)
      const hit = matchBusinessSystemByName(tagName, systems)
      if (hit) {
        businessSystemId = hit.system.asset_id
        businessSystem = hit.system.name
        matchStatus = "matched_machine"
        matchReason = `按主机 ${matchedMachine.name} 标签匹配 CMDB「${hit.system.name}」`
      }
    }
  }

  if (!businessSystemId && rawSystemName && systems.length > 0) {
    const nameHit = matchBusinessSystemByName(rawSystemName, systems)
    if (nameHit) {
      businessSystemId = nameHit.system.asset_id
      businessSystem = nameHit.system.name
      matchStatus = nameHit.exact ? "matched_exact" : "matched_alias"
      matchReason = nameHit.exact
        ? `按系统名精确匹配 CMDB「${nameHit.system.name}」`
        : `按别名「${rawSystemName}」规范化为 CMDB「${nameHit.system.name}」`
    }
  }

  if (!businessSystemId && isAggregateReportSystemName(rawSystemName)) {
    warnings.push(`已拦截非业务系统汇总报告名「${rawSystemName}」，请在入库前手动选择真实业务系统`)
    businessSystem = ""
    matchStatus = "rejected_aggregate"
    matchReason = `已拒绝汇总报告名「${rawSystemName}」`
  } else if (!businessSystemId && matchedMachine && !rawSystemName) {
    matchStatus = "matched_machine"
    matchReason = `已关联 CMDB 主机「${matchedMachine.name}」（尚未归属业务系统）`
  } else if (!businessSystemId && systems.length > 0) {
    matchStatus = "unmatched"
    matchReason = rawSystemName
      ? `「${rawSystemName}」未命中 CMDB 业务系统台账`
      : "未关联 CMDB 业务系统"
  }

  return {
    draft: {
      ...input,
      severity: sevRes.severity,
      asset_name: assetName,
      asset_kind: inferredKind,
      endpoint_path: endpointPath,
      business_system: businessSystem,
      business_system_id: businessSystemId,
      machine_id: machineId,
      machine_name: machineName,
    },
    matchStatus,
    matchReason,
    warnings,
  }
}

export function isVulnerabilityOverdue(v: Pick<VulnerabilityRecord, "status" | "due_date">, now = new Date()): boolean {
  if (!v.due_date || v.status === "closed" || v.status === "waived") return false
  const today = now.toISOString().slice(0, 10)
  return v.due_date < today
}

function str(v: unknown): string {
  return typeof v === "string" ? v : ""
}

export function parseCatalogVulnerabilityRow(row: RawCatalogVulnerabilityRow): VulnerabilityRecord {
  const d = row.details ?? {}
  const a = row.attributes ?? {}
  const rawTimeline = Array.isArray(a.timeline) ? a.timeline : []
  const timeline: VulnerabilityTimelineEntry[] = rawTimeline
    .filter((x): x is Record<string, unknown> => Boolean(x) && typeof x === "object")
    .map((x) => ({
      at: str(x.at),
      actor: str(x.actor),
      action: str(x.action),
      note: str(x.note) || undefined,
    }))
    .filter((x) => x.at || x.action)

  return {
    id: row.id,
    revision: row.revision,
    title: row.name,
    fingerprint:
      d.fingerprint ||
      buildVulnerabilityFingerprint({
        title: row.name,
        cve_id: d.cve_id,
        asset_name: d.asset_name,
        endpoint_path: str(a.endpoint_path),
      }),
    severity: normalizeVulnSeverity(d.severity),
    status: normalizeVulnStatus(d.status),
    asset_name: d.asset_name || "",
    asset_kind: d.asset_kind || "other",
    source_type: normalizeVulnSource(d.source_type),
    cve_id: d.cve_id || "",
    owner: d.owner || "",
    due_date: d.due_date || "",
    cluster: row.cluster || "",
    instance: row.instance || "",
    business_system: str(a.business_system),
    business_system_id: str(a.business_system_id),
    endpoint_path: str(a.endpoint_path) || extractVulnerabilityEndpointPath({ asset_name: d.asset_name, summary: str(a.summary) }),
    machine_id: str(a.machine_id),
    machine_name: str(a.machine_name),
    summary: str(a.summary),
    remediation: str(a.remediation),
    source_report: str(a.source_report),
    workspace_path: str(a.workspace_path),
    import_session_id: str(a.import_session_id),
    verified_run_id: str(a.verified_run_id),
    waive_reason: str(a.waive_reason),
    first_seen_at: str(a.first_seen_at),
    updated_at: str(a.updated_at),
    timeline,
  }
}

export function extractVulnImportDraftsFromMarkdown(markdown: string): VulnerabilityDraftInput[] {
  const regex = /```doops-vuln-import\s*([\s\S]*?)```/g
  let lastBlock = ""
  let m: RegExpExecArray | null
  while ((m = regex.exec(markdown)) !== null) {
    lastBlock = m[1].trim()
  }
  if (!lastBlock) return []
  try {
    const parsed = JSON.parse(lastBlock) as unknown
    const arr = Array.isArray(parsed) ? parsed : [parsed]
    return arr
      .filter((x): x is Record<string, unknown> => Boolean(x) && typeof x === "object" && typeof (x as Record<string, unknown>).title === "string")
      .map((x) => ({
        title: String(x.title).trim(),
        severity: typeof x.severity === "string" ? x.severity : "medium",
        status: typeof x.status === "string" ? x.status : "open",
        cve_id: typeof x.cve_id === "string" ? x.cve_id : "",
        asset_name: typeof x.asset_name === "string" ? x.asset_name : "",
        asset_kind: typeof x.asset_kind === "string" ? x.asset_kind : "other",
        business_system: typeof x.business_system === "string" ? x.business_system : "",
        business_system_id: typeof x.business_system_id === "string" ? x.business_system_id : "",
        endpoint_path: typeof x.endpoint_path === "string" ? x.endpoint_path : "",
        owner: typeof x.owner === "string" ? x.owner : "",
        due_date: typeof x.due_date === "string" ? x.due_date : "",
        summary: typeof x.summary === "string" ? x.summary : "",
        remediation: typeof x.remediation === "string" ? x.remediation : "",
        source_type: "external_report" as const,
        source_report: typeof x.source_report === "string" ? x.source_report : "",
        workspace_path: typeof x.workspace_path === "string" ? x.workspace_path : "",
        waive_reason: typeof x.waive_reason === "string" ? x.waive_reason : "",
      }))
      .filter((x) => x.title.length > 0)
  } catch {
    return []
  }
}

export function extractLatestVulnImportDraftsFromItems(items: readonly unknown[]): {
  drafts: VulnerabilityDraftInput[]
  signature: string
} {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i]
    if (!item || typeof item !== "object") continue
    const rec = item as Record<string, unknown>
    const role = typeof rec.role === "string" ? rec.role : typeof rec.kind === "string" ? rec.kind : ""
    if (role === "user") continue
    const texts: string[] = []
    if (typeof rec.text === "string") texts.push(rec.text)
    if (typeof rec.content === "string") texts.push(rec.content)
    if (typeof rec.markdown === "string") texts.push(rec.markdown)
    if (Array.isArray(rec.parts)) {
      for (const p of rec.parts) {
        if (p && typeof p === "object" && typeof (p as Record<string, unknown>).text === "string") {
          texts.push(String((p as Record<string, unknown>).text))
        }
      }
    }
    const combined = texts.join("\n")
    if (!combined.includes("doops-vuln-import")) continue
    const drafts = extractVulnImportDraftsFromMarkdown(combined)
    if (drafts.length > 0) {
      const sig = `${i}:${drafts.map((d) => `${d.title}|${d.status || ""}|${d.owner || ""}|${d.due_date || ""}`).join(";")}`
      return { drafts, signature: sig }
    }
  }
  return { drafts: [], signature: "" }
}

export function buildVulnReportImportPrompt({
  filename,
  relativePath,
  workspacePath,
  userNote,
  target,
}: {
  filename: string
  relativePath: string
  workspacePath: string
  userNote?: string
  target: Target
}): string {
  const isFileLibrary = workspacePath.includes("/files/") || workspacePath.startsWith("/root/kb/")
  const locationLabel = isFileLibrary ? "持久化文件库路径" : "会话沙箱路径"
  const lines = [
    `我刚刚将漏洞报告《${filename}》上传到${locationLabel}：\`${workspacePath}\`（相对路径 \`${relativePath}\`，目标 ${target.cluster}/${target.instance}）。`,
    "",
    "请按 `vuln-tracker` 规范帮我完成分析、分类并准备归档至「安全中心 → 漏洞管理」（严禁执行变更或输出任何凭据明文）：",
    "1. 读取并完整解析该报告中的每一条漏洞（标题、严重等级、CVE/编号、影响资产/具体接口路径/仓库/主机、漏洞简述与整改建议）；严重等级必须与报告原文严格一致，同资产多条同类漏洞须在标题中附简短接口路径以作区分。",
    "2. 将每一条漏洞按漏洞本质严格归入以下三大分类之一，并正确填写 `asset_kind`（严禁仅凭目标写成 IP:Port 就把 Web 应用漏洞错归为主机漏洞）：",
    "   - **主机漏洞**：`asset_kind = \"machine\"`（操作系统、SSH/RDP/DNS/TLS/数据库等基础设施与系统层漏洞）",
    "   - **代码漏洞**：`asset_kind = \"repository\"`（源码静态审计、依赖漏洞、硬编码凭据、Dockerfile/CI 脚本风险）",
    "   - **网站漏洞**：`asset_kind = \"website\"`（所有 HTTP/HTTPS Web 应用与接口漏洞，含域名及 IP:Port 上的 SQL 注入、XSS、越权、文件上传、Swagger/Actuator/Web 弱口令等）",
    "3. 必须调用 `mcp_doops_inventory_search` 逐条对照 DoOps 现有业务系统/机器/代码仓库台账，填入规范 `business_system` 与 `business_system_id`；**严禁将多系统汇总报告文件名（如「XX套业务系统」「XX等N系统」「汇总报告」）填入 `business_system` 或 `asset_name`**，台账中查无精确匹配时留空并说明。",
    "4. 用清晰表格列出待入库预览清单（含漏洞分类、真实业务系统、接口路径与严重等级）供我核对与微调。",
    "5. 在回复末尾输出标准 ` ```doops-vuln-import ` JSON 代码块（含 `title`, `severity`, `status`, `cve_id`, `asset_name`, `endpoint_path`, `asset_kind`, `business_system`, `business_system_id`, `owner`, `due_date`, `summary`, `remediation`, `source_report`, `workspace_path`），方便我确认后一键写入系统漏洞管理库。",
  ]
  if (userNote?.trim()) {
    lines.push("", `补充说明：${userNote.trim()}`)
  }
  return lines.join("\n")
}

const UTF8_ENCODER = new TextEncoder()

/**
 * Sanitize and truncate a catalog string strictly by UTF-8 byte length so Chinese/multibyte
 * values never exceed Gateway `asset_catalog.go` byte caps or trip control-character guards.
 */
export function trimCatalogAttrBytes(
  value: string,
  maxBytes: number,
  opts?: { allowNewline?: boolean },
): string {
  const allowNewline = Boolean(opts?.allowNewline)
  let cleaned = (value || "").replace(/\r\n?/g, allowNewline ? "\n" : " ")
  cleaned = allowNewline
    ? cleaned.replace(/[\x00-\x09\x0b-\x1f\x7f]+/g, " ")
    : cleaned.replace(/[\x00-\x1f\x7f]+/g, " ")
  cleaned = cleaned.trim()
  if (!cleaned || maxBytes <= 0) return ""
  if (UTF8_ENCODER.encode(cleaned).length <= maxBytes) return cleaned

  const ellipsis = "…"
  const ellipsisBytes = UTF8_ENCODER.encode(ellipsis).length
  const budget = Math.max(0, maxBytes - ellipsisBytes)
  let out = ""
  let used = 0
  for (const ch of cleaned) {
    const chBytes = UTF8_ENCODER.encode(ch).length
    if (used + chBytes > budget) break
    out += ch
    used += chBytes
  }
  return budget > 0 ? `${out.trimEnd()}${ellipsis}` : ""
}

export function buildVulnerabilityCsv(rows: readonly VulnerabilityRecord[]): string {
  const esc = (v: string) => `"${(v || "").replace(/"/g, '""')}"`
  const header = ["编号", "分类", "标题", "等级", "状态", "CVE/通报号", "关联资产", "业务系统", "负责人", "截止日期", "来源", "来源报告", "文件库路径", "复测RunID", "更新时间"]
  const body = rows.map((r) => [
    r.id,
    VULN_CATEGORY_META[resolveVulnerabilityCategory(r.asset_kind)].label,
    r.title,
    r.severity,
    VULN_STATUS_META[r.status]?.label || r.status,
    r.cve_id,
    r.asset_name,
    r.business_system,
    r.owner,
    r.due_date,
    VULN_SOURCE_LABELS[r.source_type] || r.source_type,
    r.source_report,
    r.workspace_path,
    r.verified_run_id,
    r.updated_at,
  ].map(esc).join(","))
  return `\uFEFF${header.map(esc).join(",")}\n${body.join("\n")}`
}
