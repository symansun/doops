// DoSecurity Submodule Pure Security-Domain Aggregation Engine.
// Module boundary:
//   - Owns ONLY security pillars, findings, risk surfaces (web exposure, at-risk hosts,
//     at-risk systems/code, security defenses), priority queues, and AI security playbooks.
//   - NEVER imports CMDB ledger schemas directly; consumes optional read-only enrichment
//     metadata via SecurityAssetContext (lib/security/asset-context.ts).
//   - Discovers all security Skills dynamically (category === "security") with ZERO hardcoded builtin slugs.

import {
  computeInspectionScore,
  normalizeCoverageGaps,
  normalizeInspectionFindings,
  type FindingSeverity,
  type InspectionCoverageGap,
  type InspectionFinding,
  type InspectionScoreSummary,
} from "../monitor/inspection-scoring.ts"
import type {
  MonitorRunDetailData,
  MonitorRunRecord,
  MonitorScheduleRecord,
} from "../monitor/monitor-engine.ts"
import type {
  PluginStateResponse,
  PluginView,
  SecurityPillar,
  SkillPluginCatalogSchema,
} from "../plugins/types.ts"
import type { PlatformSkillRecord } from "../extensions/skill-registry.ts"
import {
  createEmptySecurityAssetContext,
  normalizeSecurityDomain,
  type SecurityAssetContext,
} from "./asset-context.ts"

export type SecuritySkillOrigin = "builtin" | "external" | "custom"
export type { SecurityAssetContext, SecurityPillar }

export interface SecurityPillarMeta {
  id: SecurityPillar
  label: string
  shortLabel: string
  description: string
}

export const SECURITY_PILLAR_ORDER: readonly SecurityPillar[] = [
  "surface",
  "runtime",
  "code",
  "defense",
] as const

export const SECURITY_PILLAR_META: Record<SecurityPillar, SecurityPillarMeta> = {
  surface: {
    id: "surface",
    label: "暴露面与关注漏洞",
    shortLabel: "暴露面漏洞",
    description: "Spring/Java、中间件控制台、源码配置泄露、Web/TLS/DNS 与自定义关注规则",
  },
  runtime: {
    id: "runtime",
    label: "主机与云原生运行态",
    shortLabel: "主机与运行态",
    description: "主机异常进程/后门/违规外联/补丁基线、K8s 安全基线与镜像运行安全",
  },
  code: {
    id: "code",
    label: "代码与供应链安全",
    shortLabel: "代码与供应链",
    description: "代码仓库安全报告、阻断级漏洞、疑似硬编码凭据与可达性复核",
  },
  defense: {
    id: "defense",
    label: "安全防线与数据安全",
    shortLabel: "防线与数据安全",
    description: "边界防火墙、上网行为审计、反代公网暴露面、数据安全平台与 WAF 联动",
  },
}

export interface SecurityMetricSample {
  key: string
  label: string
  value: number
  unit: string
  status: string
}

export interface SecuritySkillDescriptor {
  slug: string
  pluginId: string | null
  name: string
  description: string
  origin: SecuritySkillOrigin
  pillar: SecurityPillar
  enabled: boolean
  effective: boolean
  hasWorkbench: boolean
  targetModes: string[]
  catalogSchemas: SkillPluginCatalogSchema[]
  scheduleCount: number
  activeScheduleCount: number
  latestRun: MonitorRunRecord | null
  latestMetrics: SecurityMetricSample[]
  findingCount: number
  criticalHighCount: number
  gapCount: number
}

export interface SecurityFindingRow extends InspectionFinding {
  uid: string
  skillSlug: string
  skillName: string
  pillar: SecurityPillar
  runId: string
  targetKey: string
  collectedAtMs: number
  isKeyAsset: boolean
  externalExposed: boolean
  businessSystem: string
  owner: string
  machineAssetId?: string
  priorityScore: number
}

export interface SecurityCoverageGapRow extends InspectionCoverageGap {
  uid: string
  skillSlug: string
  skillName: string
  pillar: SecurityPillar
  targetKey: string
  runId: string
}

export interface SecurityPillarSummary {
  pillar: SecurityPillar
  label: string
  shortLabel: string
  description: string
  skillCount: number
  enabledSkillCount: number
  failedSkillCount: number
  activeScheduleCount: number
  findingCount: number
  criticalHighCount: number
  gapCount: number
  status: "critical" | "warning" | "pass" | "uncovered"
  headlineMetrics: SecurityMetricSample[]
  lastCollectedAtMs: number
}

// Security-only risk surface rows (NEVER duplicate full CMDB asset ledgers!)
export interface SecurityWebExposureRow {
  uid: string
  name: string
  domain: string
  url: string
  systemName: string
  owner: string
  isKeyAsset: boolean
  exposure: "external" | "internal" | "unknown"
  accessStrategy: string
  todayPv: number | null
  findingCount: number
  criticalHighCount: number
  actuatorCount: number
  exposedPathCount: number
  headerGapCount: number
  tlsIssueCount: number
  status: "critical" | "warning" | "monitored"
  priorityScore: number
  findings: SecurityFindingRow[]
}

export interface SecurityHostRiskRow {
  uid: string
  machineAssetId: string | null
  hostLabel: string
  ip: string
  owner: string
  sysTag: string
  isKeyAsset: boolean
  findingCount: number
  criticalHighCount: number
  runtimeFindingCount: number
  portExposureCount: number
  defenseAlertCount: number
  status: "critical" | "warning"
  priorityScore: number
  findings: SecurityFindingRow[]
}

export interface SecuritySystemRiskRow {
  uid: string
  systemName: string
  owner: string
  isKeyAsset: boolean
  externalExposureCount: number
  codeBlockingCount: number
  codeSecretCount: number
  codeOpenCount: number
  webFindingCount: number
  hostFindingCount: number
  totalFindingCount: number
  criticalHighCount: number
  status: "critical" | "warning"
  priorityScore: number
  findings: SecurityFindingRow[]
}

export interface SecurityDefenseRow {
  uid: string
  slug: string
  pluginId: string | null
  name: string
  description: string
  status: "critical" | "warning" | "healthy" | "uncovered"
  targetKey: string
  activeScheduleCount: number
  findingCount: number
  criticalHighCount: number
  gapCount: number
  lastCollectedAtMs: number
  metrics: SecurityMetricSample[]
  checkIssues: number
  hasWorkbench: boolean
}

export interface SecurityOwnerRiskSummary {
  owner: string
  affectedObjects: number
  findingCount: number
  criticalHighCount: number
  keyAssetFindingCount: number
}

export interface SecurityCoverageSummary {
  totalHostsInCmdb: number
  scannedHosts: number
  atRiskHosts: number
  totalWebsitesInCmdb: number
  externalExposedWebsites: number
  atRiskWebsites: number
  totalSystemsInCmdb: number
  atRiskSystems: number
  totalRepositoriesInCmdb: number
  totalDefenses: number
  activeDefenses: number
}

export interface SecurityRiskSurfaces {
  webExposures: SecurityWebExposureRow[]
  hostRisks: SecurityHostRiskRow[]
  systemRisks: SecuritySystemRiskRow[]
  defenses: SecurityDefenseRow[]
  coverage: SecurityCoverageSummary
}

export interface SecurityPostureSummary {
  skills: SecuritySkillDescriptor[]
  pillars: SecurityPillarSummary[]
  findings: SecurityFindingRow[]
  urgentQueue: SecurityFindingRow[]
  coverageGaps: SecurityCoverageGapRow[]
  recentRuns: MonitorRunRecord[]
  schedules: MonitorScheduleRecord[]
  scoreSummary: InspectionScoreSummary
  surfaces: SecurityRiskSurfaces
  ownerLeaderboard: SecurityOwnerRiskSummary[]
  availableOwners: string[]
  availableSystems: string[]
  ownerAssetCounts: Record<string, { systems: number; websites: number; hosts: number; scannedHosts: number }>
  systemAssetCounts: Record<string, { websites: number; hosts: number; scannedHosts: number }>
  scannedTargetCount: number
  activeScheduleCount: number
  enabledSkillCount: number
  lastCollectedAtMs: number
}

export interface SecurityExecutiveBrief {
  level: "critical" | "incomplete" | "warning" | "healthy" | "uncovered"
  headline: string
  subline: string
  criticalHighCount: number
  totalFindings: number
  urgentKeyExternalCount: number
  coverageGapCount: number
  incompleteReasons: string[]
  failedDefenseCount: number
  hostCoveragePct: number | null
  score: number
  grade: string
  lastCollectedAtMs: number
  topUrgent: SecurityFindingRow[]
}

export type SecurityAiPlaybookKind =
  | "vuln_hunt"
  | "report_triage"
  | "incident_diagnose"
  | "emergency_response"

export const SEVERITY_RANK: Record<FindingSeverity, number> = {
  critical: 4,
  high: 3,
  medium: 2,
  low: 1,
  info: 0,
}

export const SEVERITY_LABELS: Record<FindingSeverity, string> = {
  critical: "严重",
  high: "高危",
  medium: "中危",
  low: "低危",
  info: "信息",
}

const VALID_PILLARS = new Set<SecurityPillar>(["surface", "runtime", "code", "defense"])

function classifyOrigin(plugin?: PluginView, skill?: PlatformSkillRecord): SecuritySkillOrigin {
  if (plugin?.builtin) return "builtin"
  if (plugin?.scope === "custom" || skill?.scope === "custom") return "custom"
  return "external"
}

export function classifySecurityPillar(
  plugin?: PluginView,
  skill?: PlatformSkillRecord,
): SecurityPillar {
  const declared = plugin?.manifest?.plugin?.pillar
  if (declared && VALID_PILLARS.has(declared)) {
    return declared
  }
  const manifest = plugin?.manifest
  const inputs = manifest?.ui?.inputs ?? []
  if (inputs.some((inp) => inp.type === "repository_version")) {
    return "code"
  }
  const catalogInputs = manifest?.capabilities?.catalog_inputs ?? []
  const catalogSchemas = manifest?.catalog_schemas ?? []
  if (
    catalogInputs.includes("website_urls") ||
    catalogInputs.includes("website_domains") ||
    catalogSchemas.some((sc) => sc.fields.some((f) => f.type === "path"))
  ) {
    return "surface"
  }
  const text = `${plugin?.name ?? ""} ${plugin?.description ?? ""} ${skill?.name ?? ""} ${skill?.description ?? ""} ${plugin?.skill_slug ?? skill?.slug ?? ""}`.toLowerCase()
  if (/(代码|code|sast|sca|secret.*repo|仓库.*安全)/.test(text)) {
    return "code"
  }
  if (/(防火墙|上网行为|反向代理|反代|数据安全|防线|firewall|secgate|nbm|waf|crowdsec|proxy|dsc)/.test(text)) {
    return "defense"
  }
  if (/(暴露面|漏洞|actuator|web|敏感路径|surface|nuclei)/.test(text)) {
    return "surface"
  }
  return "runtime"
}

export function discoverSecuritySkills(
  pluginState: PluginStateResponse | null | undefined,
  platformSkills: readonly PlatformSkillRecord[] = [],
): SecuritySkillDescriptor[] {
  const bySlug = new Map<string, SecuritySkillDescriptor>()
  const skillBySlug = new Map<string, PlatformSkillRecord>()
  for (const sk of platformSkills) {
    const slug = sk.slug.trim().toLowerCase()
    if (slug) skillBySlug.set(slug, sk)
  }

  for (const plugin of pluginState?.plugins ?? []) {
    if (plugin.tier !== "declarative" || plugin.category !== "security") continue
    const slug = (plugin.skill_slug || plugin.id.replace(/^skill\./, "")).trim().toLowerCase()
    if (!slug) continue
    const sk = skillBySlug.get(slug)
    const targetModes = plugin.manifest?.capabilities?.target_modes ?? []
    bySlug.set(slug, {
      slug,
      pluginId: plugin.id,
      name: plugin.manifest?.plugin.name || plugin.name || sk?.name || slug,
      description: plugin.manifest?.plugin.description || plugin.description || sk?.description || "",
      origin: classifyOrigin(plugin, sk),
      pillar: classifySecurityPillar(plugin, sk),
      enabled: sk ? sk.enabled : plugin.skill_enabled !== false,
      effective: Boolean(plugin.effective),
      hasWorkbench: Boolean(plugin.manifest && plugin.effective),
      targetModes: [...targetModes],
      catalogSchemas: [...(plugin.manifest?.catalog_schemas ?? [])],
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null,
      latestMetrics: [],
      findingCount: 0,
      criticalHighCount: 0,
      gapCount: 0,
    })
  }

  for (const sk of platformSkills) {
    if (sk.category !== "security") continue
    const slug = sk.slug.trim().toLowerCase()
    if (!slug || bySlug.has(slug)) continue
    bySlug.set(slug, {
      slug,
      pluginId: sk.has_ui_plugin ? `skill.${slug}` : null,
      name: sk.name || slug,
      description: sk.description || "",
      origin: classifyOrigin(undefined, sk),
      pillar: classifySecurityPillar(undefined, sk),
      enabled: sk.enabled,
      effective: sk.enabled,
      hasWorkbench: Boolean(sk.has_ui_plugin),
      targetModes: [],
      catalogSchemas: [],
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null,
      latestMetrics: [],
      findingCount: 0,
      criticalHighCount: 0,
      gapCount: 0,
    })
  }

  const pillarRank: Record<SecurityPillar, number> = { surface: 0, runtime: 1, code: 2, defense: 3 }
  const originOrder: Record<SecuritySkillOrigin, number> = { builtin: 0, external: 1, custom: 2 }
  return [...bySlug.values()].sort(
    (a, b) =>
      pillarRank[a.pillar] - pillarRank[b.pillar] ||
      originOrder[a.origin] - originOrder[b.origin] ||
      a.name.localeCompare(b.name, "zh-CN"),
  )
}

export function runMatchesSecuritySkills(run: MonitorRunRecord, securitySlugs: ReadonlySet<string>): boolean {
  if (securitySlugs.size === 0) return false
  return (run.skills ?? []).some((s) => securitySlugs.has(s.trim().toLowerCase()))
}

export function scheduleMatchesSecuritySkills(
  schedule: MonitorScheduleRecord,
  securitySlugs: ReadonlySet<string>,
): boolean {
  if (securitySlugs.size === 0) return false
  return (schedule.skills ?? []).some((s) => securitySlugs.has(s.trim().toLowerCase()))
}

export function selectLatestRunIdsPerSkill(
  runs: readonly MonitorRunRecord[],
  securitySlugs: ReadonlySet<string>,
  maxRuns = 12,
): string[] {
  const sorted = [...runs]
    .filter((r) => r.status !== "running" && runMatchesSecuritySkills(r, securitySlugs))
    .sort((a, b) => (b.finished_at_ms || b.started_at_ms) - (a.finished_at_ms || a.started_at_ms))

  const chosen: string[] = []
  const seenRun = new Set<string>()
  const coveredSkill = new Set<string>()
  const maxTargetsBySkill = new Map<string, number>()

  for (const run of sorted) {
    if (chosen.length >= maxRuns) break
    if (seenRun.has(run.id)) continue
    const matched = (run.skills ?? [])
      .map((s) => s.trim().toLowerCase())
      .filter((s) => securitySlugs.has(s))
    if (matched.length === 0) continue
    const targetCount = Math.max(0, Number(run.total_targets ?? 0))
    const addsNewSkill = matched.some((slug) => !coveredSkill.has(slug))
    // Preserve broader scheduled runs (e.g. 110-host daily patrol) when a newer ad-hoc single-host check exists.
    const widensCoverage = matched.some(
      (slug) => coveredSkill.has(slug) && targetCount > (maxTargetsBySkill.get(slug) ?? 0),
    )
    if (!addsNewSkill && !widensCoverage) continue
    seenRun.add(run.id)
    chosen.push(run.id)
    for (const slug of matched) {
      coveredSkill.add(slug)
      if (targetCount > (maxTargetsBySkill.get(slug) ?? 0)) {
        maxTargetsBySkill.set(slug, targetCount)
      }
    }
  }
  return chosen
}

function resolveItemSkillSlug(
  strategy: string | undefined,
  runSkills: readonly string[] | undefined,
  securitySlugs: ReadonlySet<string>,
): string {
  const raw = String(strategy ?? "").trim().toLowerCase()
  const stripped = raw.startsWith("skill:") ? raw.slice("skill:".length) : raw
  if (stripped && securitySlugs.has(stripped)) return stripped
  for (const s of runSkills ?? []) {
    const norm = s.trim().toLowerCase()
    if (securitySlugs.has(norm)) return norm
  }
  return stripped || "security"
}

function asObject(val: unknown): Record<string, unknown> | null {
  return val && typeof val === "object" && !Array.isArray(val) ? (val as Record<string, unknown>) : null
}

function extractMetrics(artifactJson: unknown): SecurityMetricSample[] {
  const obj = asObject(artifactJson)
  const raw = obj?.metrics
  if (!Array.isArray(raw)) return []
  const out: SecurityMetricSample[] = []
  for (const entry of raw) {
    const rec = asObject(entry)
    if (!rec) continue
    const key = String(rec.key ?? "").trim()
    const num = Number(rec.value)
    if (!key || !Number.isFinite(num)) continue
    out.push({
      key,
      label: String(rec.label ?? key).trim() || key,
      value: num,
      unit: String(rec.unit ?? "").trim(),
      status: String(rec.status ?? "pass").trim().toLowerCase(),
    })
  }
  return out
}

function extractCheckIssueCount(artifactJson: unknown): number {
  const obj = asObject(artifactJson)
  const raw = obj?.checks
  if (!Array.isArray(raw)) return 0
  let issues = 0
  for (const entry of raw) {
    const rec = asObject(entry)
    if (!rec) continue
    const st = String(rec.status ?? "").trim().toLowerCase()
    if (st === "warning" || st === "critical" || st === "error" || st === "failed") {
      issues += 1
    }
  }
  return issues
}

function cleanSkillSuffixFromAsset(raw: string): string {
  const s = (raw || "").trim()
  if (!s) return ""
  const idx = s.indexOf(" · ")
  if (idx > 0) {
    const tail = s.slice(idx + " · ".length).trim()
    if (tail.endsWith("Skill") || tail.includes("巡检") || tail.includes("治理")) {
      return s.slice(0, idx).trim()
    }
  }
  return s
}

function resolveRealItemHostLabel(
  item: { asset_name?: string; asset_id?: string; evidence?: Record<string, unknown> },
  targetKey: string,
): string {
  const cleanedName = cleanSkillSuffixFromAsset(item.asset_name || "")
  const mName = typeof item.evidence?.machine_name === "string" ? item.evidence.machine_name.trim() : ""
  const mAddr = typeof item.evidence?.machine_address === "string" ? item.evidence.machine_address.trim() : ""
  if (cleanedName) {
    if (mAddr && !cleanedName.includes(mAddr)) return `${cleanedName} (${mAddr})`
    return cleanedName
  }
  if (mName && mAddr) return `${mName} (${mAddr})`
  if (mName) return mName
  if (mAddr) return mAddr
  if (item.asset_id && item.asset_id.trim()) return item.asset_id.trim()
  return targetKey
}

function synthesizeCheckFindingsIfNeeded(
  artifactJson: unknown,
  pillar: SecurityPillar,
  skillName: string,
  targetKey: string,
  preferredAsset?: string,
): InspectionFinding[] {
  const existing = normalizeInspectionFindings(artifactJson)
  if (existing.length > 0) return existing
  if (pillar !== "defense" && pillar !== "code" && pillar !== "runtime") return []
  const obj = asObject(artifactJson)
  const rawChecks = obj?.checks
  if (!Array.isArray(rawChecks)) return []
  const promoted: InspectionFinding[] = []
  const resolvedAsset = (preferredAsset || "").trim() || targetKey
  rawChecks.forEach((entry, idx) => {
    const rec = asObject(entry)
    if (!rec) return
    const st = String(rec.status ?? "").trim().toLowerCase()
    const sigClass = String(rec.signal_class ?? "").trim().toLowerCase()
    if (sigClass === "coverage_gap") return
    if (st !== "warning" && st !== "critical" && st !== "error" && sigClass !== "candidate" && sigClass !== "baseline") {
      return
    }
    const checkId = String(rec.id ?? "").trim().toLowerCase()
    const name = String(rec.name ?? rec.id ?? `${skillName} 告警`).trim()
    const value = String(rec.value ?? "").trim()
    const detail = String(rec.detail ?? "").trim()
    if (checkId === "sec.runtime") return
    let sev: FindingSeverity = st === "critical" || st === "error" ? "high" : st === "warning" ? "medium" : "low"
    let rootCause =
      pillar === "code"
        ? /secret|凭据/.test(`${name} ${detail}`.toLowerCase())
          ? "code-security-secret"
          : "code-security-blocking"
        : pillar === "runtime"
          ? "host-security-baseline"
          : /数据|库|权限|加密|模拟/.test(`${name} ${detail}`.toLowerCase())
            ? "data-security-gap"
            : "defense-threat-alert"
    if (pillar === "runtime") {
      if (checkId === "sec.mining") {
        rootCause = "mining"
        sev = st === "critical" || st === "error" ? "critical" : "medium"
      } else if (checkId === "sec.persistence") {
        rootCause = "persistence"
        sev = sigClass === "candidate" ? "medium" : (st === "critical" || st === "error" ? "critical" : "medium")
      } else if (checkId === "sec.process") {
        rootCause = "process"
        sev = st === "critical" || st === "error" ? "critical" : "medium"
      } else if (checkId === "sec.proxy") {
        rootCause = "proxy"
        sev = st === "critical" || st === "error" ? "critical" : "medium"
      } else if (checkId === "sec.auth") {
        rootCause = "auth"
      } else if (checkId === "sec.updates") {
        rootCause = "updates"
        sev = st === "critical" || st === "error" ? "medium" : "low"
      } else if (checkId === "sec.permissions") {
        rootCause = "permissions"
        if (sigClass === "baseline") sev = "low"
      }
    }
    if (sigClass === "baseline" && (sev === "critical" || sev === "high")) {
      sev = "low"
    }
    const cleanDetail = detail.replace(/;\s*$/, "").trim()
    const specificTitle =
      pillar === "runtime" && cleanDetail && cleanDetail.length <= 72 && !/未发现|已跳过/.test(cleanDetail)
        ? `${name}：${cleanDetail}`
        : `${skillName}：${name}${value ? `（${value}）` : ""}`
    promoted.push({
      id: `${pillar.toUpperCase()}-CHK-${String(idx + 1).padStart(3, "0")}`,
      severity: sev,
      signal_class:
        sigClass === "incident" || sigClass === "warning" || sigClass === "candidate" || sigClass === "baseline"
          ? sigClass
          : undefined,
      confidence: sigClass === "baseline" ? "baseline" : "confirmed",
      root_cause: rootCause,
      title: specificTitle,
      asset: resolvedAsset,
      evidence: cleanDetail || `${name}=${value || st}`,
      recommendation:
        pillar === "code"
          ? "在代码安全报告工作台复核该阻断项或疑似凭据详情，修复后重新交付验证。"
          : pillar === "runtime"
            ? "在主机安全治理工作台或 AI 安全副驾只读复核对应主机的进程、登录日志与安全基线，确认后再执行加固。"
            : "在对应安全防线工作台或 AI 安全副驾核查具体命中策略、来源 IP 与受影响对象。",
      priority: sev === "critical" || sev === "high" ? "P1" : sev === "medium" ? "P2" : "P3",
    })
  })
  return promoted
}

interface ReverseProxySiteTelemetry {
  domain: string
  name: string
  exposedExternal: boolean
  strategy: string
  group: string
  todayPv: number | null
}

function collectReverseProxyTelemetry(
  runDetails: readonly MonitorRunDetailData[],
): Map<string, ReverseProxySiteTelemetry> {
  const byDomain = new Map<string, ReverseProxySiteTelemetry>()
  for (const detail of runDetails) {
    for (const item of detail.items ?? []) {
      const obj = asObject(item.artifact_json)
      if (!obj) continue
      const extRows = Array.isArray(obj.external_sites) ? obj.external_sites : []
      for (const row of extRows) {
        const rec = asObject(row)
        if (!rec) continue
        const dom = normalizeSecurityDomain(String(rec.domain ?? rec.url ?? ""))
        if (!dom) continue
        const cur = byDomain.get(dom) ?? {
          domain: dom,
          name: String(rec.name ?? dom).trim(),
          exposedExternal: true,
          strategy: "",
          group: "",
          todayPv: null,
        }
        const expText = String(rec.exposure ?? "").toLowerCase()
        cur.exposedExternal = !expText.includes("仅内网") && !expText.includes("关闭")
        if (rec.strategy) cur.strategy = String(rec.strategy).trim()
        if (rec.group) cur.group = String(rec.group).trim()
        if (rec.name && !cur.name) cur.name = String(rec.name).trim()
        byDomain.set(dom, cur)
      }
      const topRows = Array.isArray(obj.top_sites) ? obj.top_sites : []
      for (const row of topRows) {
        const rec = asObject(row)
        if (!rec) continue
        const dom = normalizeSecurityDomain(String(rec.domain ?? rec.url ?? ""))
        if (!dom) continue
        const cur = byDomain.get(dom) ?? {
          domain: dom,
          name: String(rec.name ?? dom).trim(),
          exposedExternal: false,
          strategy: "",
          group: "",
          todayPv: null,
        }
        const pv = Number(rec.today_pv)
        if (Number.isFinite(pv)) cur.todayPv = pv
        byDomain.set(dom, cur)
      }
    }
  }
  return byDomain
}

const SELF_AGENT_CONTAINER_RE = /k8s_agent_doops-agent-|\bdoops-agent-/i
const GENERIC_RUNTIME_ASSETS = new Set([
  "fs-perm",
  "sshd",
  "selinux",
  "ld.so.preload",
  "authorized_keys",
  "listener",
  "outbound",
  "frp",
  "nps",
  "chisel",
  "cloudflared",
  "rathole",
  "docker",
  "—",
  "",
])
const ROOT_CAUSE_PRIORITY_BONUS: Record<string, number> = {
  mining: 40,
  persistence: 35,
  process: 30,
  "docker-sock": 25,
  "docker-port": 22,
  "port-exposure": 22,
  auth: 18,
  proxy: 12,
  updates: 5,
  ssh: -15,
  selinux: -20,
  permissions: -25,
  "fs-perm": -30,
}

function extractOptWorldWritableFile(text: string): { path: string; parentDir: string; baseName: string; mode: string } | null {
  if (!text.includes("文件存在全局可写权限")) return null
  const pathMatch = /：(\/opt\/[^\s（(；;]+)/.exec(text) ?? /(\/opt\/[^\s（(；;]+)/.exec(text)
  if (!pathMatch) return null
  const fullPath = pathMatch[1].replace(/\/+$/, "")
  const lastSlash = fullPath.lastIndexOf("/")
  if (lastSlash <= "/opt".length) return null
  const modeMatch = /（(0o?[0-7]{3,4})）/.exec(text)
  return {
    path: fullPath,
    parentDir: fullPath.slice(0, lastSlash),
    baseName: fullPath.slice(lastSlash + 1),
    mode: modeMatch?.[1] || "0o777",
  }
}

function isNestedOptWorldWritableDir(text: string): boolean {
  if (!text.includes("目录存在全局可写权限")) return false
  const pathMatch = /：(\/opt\/[^\s（(；;]+)/.exec(text) ?? /(\/opt\/[^\s（(；;]+)/.exec(text)
  if (!pathMatch) return false
  return pathMatch[1].replace(/\/+$/, "").length > "/opt".length
}

function normalizeRuntimeFindingForPosture(f: InspectionFinding): InspectionFinding | null {
  const combined = `${f.asset} ${f.title} ${f.evidence}`
  // Exclude DoOps's own agent container from host security risk findings.
  if (SELF_AGENT_CONTAINER_RE.test(combined)) return null

  // Respect explicit signal_class from upgraded skills: baseline and candidate signals
  // must not masquerade as active critical/high incidents before AI confirmation.
  if (f.signal_class === "coverage_gap") return null
  if (f.signal_class === "baseline") {
    const cappedSev: FindingSeverity = f.severity === "critical" || f.severity === "high" ? "low" : f.severity === "medium" ? "medium" : "low"
    return {
      ...f,
      severity: cappedSev,
      priority: cappedSev === "medium" ? "P2" : "P3",
    }
  }
  if (f.signal_class === "candidate") {
    const cappedSev: FindingSeverity = f.severity === "critical" || f.severity === "high" ? "medium" : f.severity
    return {
      ...f,
      severity: cappedSev,
      priority: "P2",
    }
  }

  if (/\/var\/run\/docker\.sock/i.test(combined)) {
    return {
      ...f,
      root_cause: "docker-sock",
      severity: f.severity === "critical" ? "critical" : "high",
      priority: "P1",
    }
  }
  if (/敏感管理\/数据库端口\s+\d+\s+暴露/.test(combined)) {
    return {
      ...f,
      root_cause: "docker-port",
      severity: f.severity === "critical" ? "critical" : "high",
      priority: "P1",
    }
  }
  if (f.root_cause === "permissions" || f.root_cause === "fs-perm" || f.asset.trim().toLowerCase() === "fs-perm") {
    const optFile = extractOptWorldWritableFile(combined)
    const nestedOptDir = isNestedOptWorldWritableDir(combined)
    const isAnyOptDir = /目录存在全局可写权限/.test(combined) && /\/opt\b/.test(combined)
    const isAggregatedOptFiles = /目录\s+\/opt\S*\s+下存在\s+\d+\s+个全局可写文件/.test(combined)
    const shouldDowngrade = Boolean(optFile || nestedOptDir || isAnyOptDir || isAggregatedOptFiles)
    return {
      ...f,
      root_cause: "fs-perm",
      severity: shouldDowngrade && (f.severity === "critical" || f.severity === "high") ? "medium" : f.severity,
      priority: shouldDowngrade ? "P2" : f.priority,
    }
  }
  return f
}

function computeFindingPriorityScore(f: {
  severity: FindingSeverity
  isKeyAsset: boolean
  externalExposed: boolean
  pillar: SecurityPillar
  root_cause?: string
}): number {
  const base = SEVERITY_RANK[f.severity] * 100
  const keyBonus = f.isKeyAsset ? 45 : 0
  const extBonus = f.externalExposed ? 35 : 0
  const defBonus = f.pillar === "defense" ? 15 : f.pillar === "code" ? 10 : 0
  const rcBonus = f.root_cause ? (ROOT_CAUSE_PRIORITY_BONUS[f.root_cause] ?? 0) : 0
  return base + keyBonus + extBonus + defBonus + rcBonus
}

export function aggregateSecurityPosture(input: {
  skills: readonly SecuritySkillDescriptor[]
  schedules: readonly MonitorScheduleRecord[]
  runs: readonly MonitorRunRecord[]
  runDetails: readonly MonitorRunDetailData[]
  assetContext?: SecurityAssetContext
  targetFilter?: string
  selectedSkillSlugs?: readonly string[]
  selectedPillars?: readonly SecurityPillar[]
}): SecurityPostureSummary {
  const ctx = input.assetContext ?? createEmptySecurityAssetContext()
  const selectedSkillSet = input.selectedSkillSlugs?.length
    ? new Set(input.selectedSkillSlugs.map((s) => s.trim().toLowerCase()))
    : null
  const selectedPillarSet = input.selectedPillars?.length
    ? new Set(input.selectedPillars)
    : null

  const skills = input.skills
    .filter(
      (sk) =>
        (!selectedSkillSet || selectedSkillSet.has(sk.slug)) &&
        (!selectedPillarSet || selectedPillarSet.has(sk.pillar)),
    )
    .map((sk) => ({
      ...sk,
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null as MonitorRunRecord | null,
      latestMetrics: [] as SecurityMetricSample[],
      findingCount: 0,
      criticalHighCount: 0,
      gapCount: 0,
    }))

  const skillMap = new Map<string, SecuritySkillDescriptor>()
  const securitySlugs = new Set<string>()
  for (const sk of skills) {
    skillMap.set(sk.slug, sk)
    securitySlugs.add(sk.slug)
  }

  const matchedSchedules = input.schedules.filter((sc) => scheduleMatchesSecuritySkills(sc, securitySlugs))
  for (const sc of matchedSchedules) {
    for (const raw of sc.skills ?? []) {
      const sk = skillMap.get(raw.trim().toLowerCase())
      if (!sk) continue
      sk.scheduleCount += 1
      if (sc.enabled) sk.activeScheduleCount += 1
    }
  }

  const matchedRuns = [...input.runs]
    .filter((r) => runMatchesSecuritySkills(r, securitySlugs))
    .sort((a, b) => (b.finished_at_ms || b.started_at_ms) - (a.finished_at_ms || a.started_at_ms))

  for (const run of matchedRuns) {
    for (const raw of run.skills ?? []) {
      const sk = skillMap.get(raw.trim().toLowerCase())
      if (sk && !sk.latestRun) {
        sk.latestRun = run
      }
    }
  }

  const proxyTelemetry = collectReverseProxyTelemetry(input.runDetails)
  const targetFilter = (input.targetFilter ?? "").trim()
  const findings: SecurityFindingRow[] = []
  const coverageGaps: SecurityCoverageGapRow[] = []
  const seenFinding = new Set<string>()
  const seenGap = new Set<string>()
  const scannedTargets = new Set<string>()
  const scannedHostKeys = new Set<string>()
  const defenseCheckIssues = new Map<string, number>()
  const defenseTargetBySlug = new Map<string, string>()
  const defenseTimeBySlug = new Map<string, number>()
  let codeBlockingTotal = 0
  let codeSecretTotal = 0
  let codeOpenTotal = 0
  let lastCollectedAtMs = 0

  for (const detail of input.runDetails) {
    const run = detail.run
    if (!run || !runMatchesSecuritySkills(run, securitySlugs)) continue
    const runTime = run.finished_at_ms || run.started_at_ms || 0
    if (runTime > lastCollectedAtMs) lastCollectedAtMs = runTime

    const runAi = run.ai_analysis
    const runAiHealthy =
      runAi?.status === "completed" &&
      String(runAi.verdict_level ?? "").trim().toLowerCase() === "healthy" &&
      (runAi.actionable_items?.length ?? 0) === 0
    const runAiExplained = runAi?.status === "completed" ? (runAi.explained_normal ?? []) : []

    for (const item of detail.items ?? []) {
      const targetKey = item.cluster && item.instance ? `${item.cluster}/${item.instance}` : item.asset_name || "—"
      if (targetFilter && targetKey !== targetFilter) continue
      const skillSlug = resolveItemSkillSlug(item.strategy, run.skills, securitySlugs)
      if (!securitySlugs.has(skillSlug)) continue
      const sk = skillMap.get(skillSlug)
      const skillName = sk?.name || skillSlug
      const pillar: SecurityPillar = sk?.pillar ?? "runtime"
      if (targetKey && targetKey !== "—") scannedTargets.add(targetKey)
      if (pillar === "runtime") {
        const hostTok = (item.asset_id || item.asset_name || "").trim().toLowerCase()
        if (hostTok) scannedHostKeys.add(hostTok)
      }

      const itemTime = item.finished_at_ms || runTime
      if (itemTime > lastCollectedAtMs) lastCollectedAtMs = itemTime

      const itemMetrics = extractMetrics(item.artifact_json)
      if (sk && sk.latestMetrics.length === 0 && itemMetrics.length > 0) {
        sk.latestMetrics = itemMetrics
      }
      if (pillar === "defense") {
        defenseCheckIssues.set(
          skillSlug,
          (defenseCheckIssues.get(skillSlug) ?? 0) + extractCheckIssueCount(item.artifact_json),
        )
        if (!defenseTargetBySlug.has(skillSlug)) defenseTargetBySlug.set(skillSlug, targetKey)
        if (itemTime > (defenseTimeBySlug.get(skillSlug) ?? 0)) {
          defenseTimeBySlug.set(skillSlug, itemTime)
        }
      }
      if (pillar === "code") {
        for (const m of itemMetrics) {
          if (m.key === "blocking_open") codeBlockingTotal = Math.max(codeBlockingTotal, m.value)
          if (m.key === "secret_open") codeSecretTotal = Math.max(codeSecretTotal, m.value)
          if (m.key === "confirmed_open" || m.key === "pending_review") {
            codeOpenTotal = Math.max(codeOpenTotal, m.value)
          }
        }
      }

      const preferredHostLabel = pillar === "runtime" ? resolveRealItemHostLabel(item, targetKey) : undefined
      const itemFindings = synthesizeCheckFindingsIfNeeded(
        item.artifact_json,
        pillar,
        skillName,
        targetKey,
        preferredHostLabel,
      )
      const optFileGroups = new Map<
        string,
        {
          parentDir: string
          files: string[]
          modes: Set<string>
          base: SecurityFindingRow
          rawSeverity: FindingSeverity
        }
      >()
      for (const rawFinding of itemFindings) {
        let f = pillar === "runtime" ? normalizeRuntimeFindingForPosture(rawFinding) : rawFinding
        if (!f) continue

        // Respect Stage-2 AI understanding: if AI judged the entire run healthy (all signals normal/baseline)
        // or explicitly explained this specific item as expected/baseline, downgrade out of red-line critical/high.
        const matchedExplained = runAiExplained.find((ex) => {
          const hay = `${preferredHostLabel || ""} ${f!.asset} ${f!.title} ${f!.evidence}`.toLowerCase()
          const exAsset = (ex.asset || "").trim().toLowerCase()
          const exTitle = (ex.title || "").trim().toLowerCase()
          return Boolean((exTitle && hay.includes(exTitle)) || (exAsset && hay.includes(exAsset) && ex.classification === "explained_normal"))
        })
        if (matchedExplained || (runAiHealthy && f.signal_class !== "incident")) {
          const nextSev: FindingSeverity = matchedExplained?.classification === "explained_normal" ? "info" : "low"
          f = {
            ...f,
            severity: nextSev,
            priority: nextSev === "info" ? "P4" : "P3",
            evidence: matchedExplained?.reason
              ? `${f.evidence}（AI 研判：${matchedExplained.reason}）`
              : f.evidence,
          }
        }

        const dedupKey = `${skillSlug}::${targetKey}::${item.asset_id || item.asset_name || ""}::${f.root_cause}::${f.asset}::${f.title}`
        if (seenFinding.has(dedupKey)) continue
        seenFinding.add(dedupKey)

        const fDom = normalizeSecurityDomain(f.asset)
        const domRef = fDom ? ctx.domains.get(fDom) : undefined
        const proxyRef = fDom ? proxyTelemetry.get(fDom) : undefined
        const ipMatch = /\b\d{1,3}(?:\.\d{1,3}){3}\b/.exec(`${f.asset} ${f.evidence} ${item.asset_name || ""}`)
        const hostRef =
          (item.asset_id ? ctx.hostsById.get(item.asset_id.trim().toLowerCase()) : undefined) ??
          (ipMatch ? ctx.hostsByIp.get(ipMatch[0]) : undefined)

        const isKeyAsset = Boolean(domRef?.isKeyAsset || hostRef?.isKeyAsset)
        const externalExposed = proxyRef
          ? proxyRef.exposedExternal
          : domRef?.tagExposure === "external"
        const businessSystem = domRef?.systemName || proxyRef?.name || hostRef?.sysTag || hostRef?.name || ""
        const owner = domRef?.owner || proxyRef?.group || hostRef?.owner || "未分配"
        const cleanedItemHost = cleanSkillSuffixFromAsset(item.asset_name || "")
        const displayAsset =
          pillar === "runtime" && GENERIC_RUNTIME_ASSETS.has(f.asset.trim().toLowerCase())
            ? hostRef?.ip || hostRef?.name || cleanedItemHost || targetKey
            : pillar === "runtime"
              ? cleanSkillSuffixFromAsset(f.asset)
              : f.asset

        const row: SecurityFindingRow = {
          ...f,
          asset: displayAsset,
          uid: `${run.id}:${item.id}:${f.id}:${findings.length + 1}`,
          skillSlug,
          skillName,
          pillar,
          runId: run.id,
          targetKey,
          collectedAtMs: itemTime,
          isKeyAsset,
          externalExposed,
          businessSystem,
          owner,
          machineAssetId: hostRef?.assetId,
          priorityScore: computeFindingPriorityScore({
            severity: f.severity,
            isKeyAsset,
            externalExposed,
            pillar,
            root_cause: f.root_cause,
          }),
        }

        // Collapse multiple historical individual /opt/<dir>/<file> world-writable findings into one row per host+dir.
        const optFile = pillar === "runtime" && f.root_cause === "fs-perm"
          ? extractOptWorldWritableFile(`${f.title} ${f.evidence}`)
          : null
        if (optFile) {
          const groupKey = `${skillSlug}::${targetKey}::${hostRef?.assetId || item.asset_id || item.asset_name || ""}::${optFile.parentDir}`
          let grp = optFileGroups.get(groupKey)
          if (!grp) {
            grp = {
              parentDir: optFile.parentDir,
              files: [],
              modes: new Set<string>(),
              base: row,
              rawSeverity: f.severity,
            }
            optFileGroups.set(groupKey, grp)
          }
          if (!grp.files.includes(optFile.baseName)) grp.files.push(optFile.baseName)
          grp.modes.add(optFile.mode)
          if (SEVERITY_RANK[f.severity] > SEVERITY_RANK[grp.rawSeverity]) grp.rawSeverity = f.severity
          continue
        }

        findings.push(row)
        if (sk) {
          sk.findingCount += 1
          if (f.severity === "critical" || f.severity === "high") {
            sk.criticalHighCount += 1
          }
        }
      }

      for (const grp of optFileGroups.values()) {
        grp.files.sort()
        const modesTxt = [...grp.modes].sort().slice(0, 3).join("/")
        const merged: SecurityFindingRow =
          grp.files.length === 1
            ? {
                ...grp.base,
                severity: grp.rawSeverity,
                recommendation: `请核查 ${grp.parentDir}/${grp.files[0]} 是否无需全局写入权限，确认后执行 chmod o-w ${grp.parentDir}/${grp.files[0]}。`,
              }
            : {
                ...grp.base,
                severity: grp.rawSeverity,
                title: `目录 ${grp.parentDir} 下存在 ${grp.files.length} 个全局可写文件（${modesTxt}）`,
                evidence: `示例：${grp.files.slice(0, 5).join("、")}${grp.files.length > 5 ? ` 等共 ${grp.files.length} 项` : ""}（建议复核后执行 chmod -R o-w ${grp.parentDir}）`,
                recommendation: `请核查该目录是否为解压安装包遗留的过宽权限，确认无需多用户写入后执行 chmod -R o-w ${grp.parentDir}。`,
              }
        findings.push(merged)
        if (sk) {
          sk.findingCount += 1
          if (merged.severity === "critical" || merged.severity === "high") {
            sk.criticalHighCount += 1
          }
        }
      }

      const itemGaps = normalizeCoverageGaps(item.artifact_json)
      for (const g of itemGaps) {
        const gapKey = `${skillSlug}::${targetKey}::${g.module}::${g.reason}`
        if (seenGap.has(gapKey)) continue
        seenGap.add(gapKey)
        coverageGaps.push({
          ...g,
          uid: `${run.id}:${item.id}:gap:${coverageGaps.length + 1}`,
          skillSlug,
          skillName,
          pillar,
          targetKey,
          runId: run.id,
        })
        if (sk) sk.gapCount += 1
      }
    }
  }

  findings.sort(
    (a, b) =>
      b.priorityScore - a.priorityScore ||
      SEVERITY_RANK[b.severity] - SEVERITY_RANK[a.severity] ||
      a.asset.localeCompare(b.asset),
  )

  const urgentQueue = findings
    .filter((f) => f.severity === "critical" || f.severity === "high" || f.isKeyAsset || f.externalExposed)
    .slice(0, 10)

  // 1. Four Security Pillars
  const pillars: SecurityPillarSummary[] = SECURITY_PILLAR_ORDER.map((pillarId) => {
    const meta = SECURITY_PILLAR_META[pillarId]
    const pSkills = skills.filter((s) => s.pillar === pillarId)
    const pFindings = findings.filter((f) => f.pillar === pillarId)
    const pGaps = coverageGaps.filter((g) => g.pillar === pillarId)
    const critHigh = pFindings.filter((f) => f.severity === "critical" || f.severity === "high").length
    const hasRun = pSkills.some((s) => s.latestRun !== null || s.latestMetrics.length > 0)
    const pLastMs = pSkills.reduce(
      (max, s) => Math.max(max, s.latestRun?.finished_at_ms || s.latestRun?.started_at_ms || 0),
      0,
    )
    const headlineMetrics: SecurityMetricSample[] = []
    const isPillarHeadlineMetric = (m: SecurityMetricSample) => {
      const text = `${m.key} ${m.label}`.toLowerCase()
      // Avoid stale single-host run risk_total=0 metrics contradicting aggregated pillar findings.
      if (/(?:^|_)risk_total$|风险项?合计/.test(text) && m.value !== pFindings.length) return false
      if (pillarId !== "defense") return true
      if (/(cpu|memory|mem_|disk|ssd|hdd|load|swap|temp|fan|power|uptime)/.test(text)) return false
      return /(threat|alert|block|attack|risk|vuln|external|site|pv|uv|user|online|device|db|database|waf|policy|威胁|告警|拦截|违规|外网|暴露|站点|访问量|用户|设备|纳管|策略|审计|风险)/.test(
        text,
      )
    }
    for (const sk of pSkills) {
      for (const m of sk.latestMetrics) {
        if (!isPillarHeadlineMetric(m)) continue
        if (headlineMetrics.length < 4) headlineMetrics.push(m)
      }
    }
    const failedSkillCount = pSkills.filter((s) => {
      const st = String(s.latestRun?.status || "").toLowerCase()
      return s.enabled && (st === "failed" || st === "error" || st === "timeout")
    }).length
    const hasFailedRun = failedSkillCount > 0
    const status: SecurityPillarSummary["status"] =
      critHigh > 0
        ? "critical"
        : pFindings.length > 0 || pGaps.length > 0 || hasFailedRun
          ? "warning"
          : hasRun
            ? "pass"
            : "uncovered"
    return {
      pillar: pillarId,
      label: meta.label,
      shortLabel: meta.shortLabel,
      description: meta.description,
      skillCount: pSkills.length,
      enabledSkillCount: pSkills.filter((s) => s.enabled).length,
      failedSkillCount,
      activeScheduleCount: pSkills.reduce((acc, s) => acc + s.activeScheduleCount, 0),
      findingCount: pFindings.length,
      criticalHighCount: critHigh,
      gapCount: pGaps.length,
      status,
      headlineMetrics,
      lastCollectedAtMs: pLastMs,
    }
  })

  // 2. Security Risk Surface A: Web & External Exposures (ONLY exposed-external or finding-bearing entries)
  const webMap = new Map<string, SecurityWebExposureRow>()
  const ensureWebExposure = (dom: string): SecurityWebExposureRow => {
    let cur = webMap.get(dom)
    if (!cur) {
      const domRef = ctx.domains.get(dom)
      const proxy = proxyTelemetry.get(dom)
      const exposure: SecurityWebExposureRow["exposure"] = proxy
        ? proxy.exposedExternal
          ? "external"
          : "internal"
        : domRef?.tagExposure ?? "unknown"
      cur = {
        uid: `web-exp:${dom}`,
        name: domRef?.name || proxy?.name || dom,
        domain: dom,
        url: domRef?.url || `https://${dom}`,
        systemName: domRef?.systemName || proxy?.name || dom,
        owner: domRef?.owner || proxy?.group || "未分配",
        isKeyAsset: Boolean(domRef?.isKeyAsset),
        exposure,
        accessStrategy: proxy?.strategy || (exposure === "external" ? "外网可见" : exposure === "internal" ? "仅内网" : "待确认"),
        todayPv: proxy?.todayPv ?? null,
        findingCount: 0,
        criticalHighCount: 0,
        actuatorCount: 0,
        exposedPathCount: 0,
        headerGapCount: 0,
        tlsIssueCount: 0,
        status: "monitored",
        priorityScore: 0,
        findings: [],
      }
      webMap.set(dom, cur)
    }
    return cur
  }

  // Include confirmed external-facing websites (attack surface!) and any website with security findings
  for (const [dom, proxy] of proxyTelemetry.entries()) {
    if (proxy.exposedExternal) ensureWebExposure(dom)
  }
  for (const [dom, domRef] of ctx.domains.entries()) {
    if (domRef.tagExposure === "external") ensureWebExposure(dom)
  }
  for (const f of findings) {
    if (f.pillar !== "surface") continue
    const dom = normalizeSecurityDomain(f.asset)
    if (!dom) continue
    const w = ensureWebExposure(dom)
    w.findings.push(f)
    w.findingCount += 1
    if (f.severity === "critical" || f.severity === "high") w.criticalHighCount += 1
    if (f.root_cause.startsWith("spring-actuator")) w.actuatorCount += 1
    else if (
      f.root_cause === "middleware-console-exposure" ||
      f.root_cause === "dotenv-exposure" ||
      f.root_cause.startsWith("git-") ||
      f.root_cause === "backup-file-exposure" ||
      f.root_cause === "custom-focus-rule" ||
      f.root_cause === "swagger-ui-exposure" ||
      f.root_cause === "openapi-docs-exposure"
    ) {
      w.exposedPathCount += 1
    } else if (f.root_cause.includes("header") || f.root_cause === "cors-misconfig" || f.root_cause === "cookie-insecure") {
      w.headerGapCount += 1
    } else if (f.root_cause.startsWith("tls-") || f.root_cause === "dns-hygiene") {
      w.tlsIssueCount += 1
    }
  }
  const webExposures = [...webMap.values()]
    .map((w) => ({
      ...w,
      status: (w.criticalHighCount > 0 ? "critical" : w.findingCount > 0 ? "warning" : "monitored") as SecurityWebExposureRow["status"],
      priorityScore:
        w.criticalHighCount * 100 +
        w.findingCount * 15 +
        (w.isKeyAsset ? 45 : 0) +
        (w.exposure === "external" ? 30 : 0),
    }))
    .sort((a, b) => b.priorityScore - a.priorityScore || (b.todayPv ?? -1) - (a.todayPv ?? -1) || a.domain.localeCompare(b.domain))

  // 3. Security Risk Surface B: At-Risk Hosts ONLY (NEVER dump all 392 CMDB machines!)
  const hostRiskMap = new Map<string, SecurityHostRiskRow>()
  for (const f of findings) {
    const isHostRelevant =
      f.pillar === "runtime" ||
      f.root_cause === "port-exposure" ||
      Boolean(f.machineAssetId) ||
      (f.pillar === "defense" && /\b\d{1,3}(?:\.\d{1,3}){3}\b/.test(`${f.asset} ${f.evidence}`))
    if (!isHostRelevant) continue
    const ipMatch = /\b\d{1,3}(?:\.\d{1,3}){3}\b/.exec(`${f.asset} ${f.evidence}`)
    const hostRef =
      (f.machineAssetId ? ctx.hostsById.get(f.machineAssetId.trim().toLowerCase()) : undefined) ??
      (ipMatch ? ctx.hostsByIp.get(ipMatch[0]) : undefined)
    const key = hostRef?.assetId || ipMatch?.[0] || f.targetKey || f.asset
    let row = hostRiskMap.get(key)
    if (!row) {
      row = {
        uid: `host-risk:${key}`,
        machineAssetId: hostRef?.assetId ?? null,
        hostLabel: hostRef?.name || f.targetKey || key,
        ip: hostRef?.ip || ipMatch?.[0] || "—",
        owner: hostRef?.owner || f.owner || "未分配",
        sysTag: hostRef?.sysTag || "",
        isKeyAsset: Boolean(hostRef?.isKeyAsset || f.isKeyAsset),
        findingCount: 0,
        criticalHighCount: 0,
        runtimeFindingCount: 0,
        portExposureCount: 0,
        defenseAlertCount: 0,
        status: "warning",
        priorityScore: 0,
        findings: [],
      }
      hostRiskMap.set(key, row)
    }
    row.findings.push(f)
    row.findingCount += 1
    if (f.severity === "critical" || f.severity === "high") row.criticalHighCount += 1
    if (f.pillar === "runtime") row.runtimeFindingCount += 1
    if (f.root_cause === "port-exposure") row.portExposureCount += 1
    if (f.pillar === "defense") row.defenseAlertCount += 1
  }
  const hostRisks = [...hostRiskMap.values()]
    .map((h) => ({
      ...h,
      status: (h.criticalHighCount > 0 ? "critical" : "warning") as SecurityHostRiskRow["status"],
      priorityScore:
        h.criticalHighCount * 100 +
        h.findingCount * 20 +
        (h.isKeyAsset ? 45 : 0) +
        (h.defenseAlertCount > 0 ? 35 : 0),
    }))
    .sort((a, b) => b.priorityScore - a.priorityScore || a.hostLabel.localeCompare(b.hostLabel, "zh-CN"))

  // 4. Security Risk Surface C: At-Risk Business Systems & Code Security (ONLY systems/repos with risks or code alerts)
  const sysRiskMap = new Map<string, SecuritySystemRiskRow>()
  const ensureSysRisk = (name: string, owner: string, isKey: boolean): SecuritySystemRiskRow => {
    let cur = sysRiskMap.get(name)
    if (!cur) {
      cur = {
        uid: `sys-risk:${name}`,
        systemName: name,
        owner: owner || "未分配",
        isKeyAsset: isKey,
        externalExposureCount: 0,
        codeBlockingCount: 0,
        codeSecretCount: 0,
        codeOpenCount: 0,
        webFindingCount: 0,
        hostFindingCount: 0,
        totalFindingCount: 0,
        criticalHighCount: 0,
        status: "warning",
        priorityScore: 0,
        findings: [],
      }
      sysRiskMap.set(name, cur)
    } else if (isKey) {
      cur.isKeyAsset = true
    }
    return cur
  }
  for (const f of findings) {
    const sysName = f.businessSystem || (f.pillar === "code" ? "已纳管代码仓库" : "")
    if (!sysName) continue
    const row = ensureSysRisk(sysName, f.owner, f.isKeyAsset)
    row.findings.push(f)
    row.totalFindingCount += 1
    if (f.severity === "critical" || f.severity === "high") row.criticalHighCount += 1
    if (f.externalExposed) row.externalExposureCount += 1
    if (f.pillar === "surface") row.webFindingCount += 1
    if (f.pillar === "runtime") row.hostFindingCount += 1
    if (f.pillar === "code") {
      row.codeOpenCount += 1
      if (f.root_cause === "code-security-blocking" || f.severity === "critical") row.codeBlockingCount += 1
      if (f.root_cause === "code-security-secret") row.codeSecretCount += 1
    }
  }
  if (sysRiskMap.size === 0 && (codeBlockingTotal > 0 || codeSecretTotal > 0 || codeOpenTotal > 0)) {
    const row = ensureSysRisk("已纳管代码仓库安全报告", "研发安全", codeBlockingTotal > 0 || codeSecretTotal > 0)
    row.codeBlockingCount = codeBlockingTotal
    row.codeSecretCount = codeSecretTotal
    row.codeOpenCount = codeOpenTotal
    row.totalFindingCount = codeOpenTotal
    row.criticalHighCount = codeBlockingTotal + codeSecretTotal
  }
  const systemRisks = [...sysRiskMap.values()]
    .map((s) => ({
      ...s,
      status: (s.criticalHighCount > 0 || s.codeBlockingCount > 0 || s.codeSecretCount > 0 ? "critical" : "warning") as SecuritySystemRiskRow["status"],
      priorityScore:
        s.criticalHighCount * 100 +
        s.codeBlockingCount * 110 +
        s.codeSecretCount * 120 +
        s.totalFindingCount * 15 +
        (s.isKeyAsset ? 45 : 0),
    }))
    .sort((a, b) => b.priorityScore - a.priorityScore || a.systemName.localeCompare(b.systemName, "zh-CN"))

  // 5. Security Risk Surface D: Native Security Defenses & Data Security Appliances
  const defenses: SecurityDefenseRow[] = skills
    .filter((sk) => sk.pillar === "defense")
    .map((sk) => {
      const checkIssues = defenseCheckIssues.get(sk.slug) ?? 0
      const hasData = sk.latestRun !== null || sk.latestMetrics.length > 0
      const status: SecurityDefenseRow["status"] =
        sk.criticalHighCount > 0 || sk.latestRun?.status === "critical"
          ? "critical"
          : sk.findingCount > 0 ||
              checkIssues > 0 ||
              sk.latestRun?.status === "warning" ||
              sk.latestRun?.status === "failed" ||
              sk.latestRun?.status === "error"
            ? "warning"
            : hasData
              ? "healthy"
              : "uncovered"
      return {
        uid: `def:${sk.slug}`,
        slug: sk.slug,
        pluginId: sk.pluginId,
        name: sk.name,
        description: sk.description,
        status,
        targetKey: defenseTargetBySlug.get(sk.slug) || "—",
        activeScheduleCount: sk.activeScheduleCount,
        findingCount: sk.findingCount,
        criticalHighCount: sk.criticalHighCount,
        gapCount: sk.gapCount,
        lastCollectedAtMs:
          defenseTimeBySlug.get(sk.slug) ||
          sk.latestRun?.finished_at_ms ||
          sk.latestRun?.started_at_ms ||
          0,
        metrics: sk.latestMetrics,
        checkIssues,
        hasWorkbench: sk.hasWorkbench,
      }
    })

  // Owner / Department risk leaderboard (risk-driven, not CMDB counts)
  const ownerMap = new Map<string, { summary: SecurityOwnerRiskSummary; objects: Set<string> }>()
  for (const f of findings) {
    const key = (f.owner || "未分配").trim() || "未分配"
    let entry = ownerMap.get(key)
    if (!entry) {
      entry = {
        summary: {
          owner: key,
          affectedObjects: 0,
          findingCount: 0,
          criticalHighCount: 0,
          keyAssetFindingCount: 0,
        },
        objects: new Set(),
      }
      ownerMap.set(key, entry)
    }
    entry.summary.findingCount += 1
    if (f.severity === "critical" || f.severity === "high") entry.summary.criticalHighCount += 1
    if (f.isKeyAsset) entry.summary.keyAssetFindingCount += 1
    entry.objects.add(f.businessSystem || f.asset)
    entry.summary.affectedObjects = entry.objects.size
  }
  const ownerLeaderboard = [...ownerMap.values()]
    .map((e) => e.summary)
    .sort(
      (a, b) =>
        b.criticalHighCount - a.criticalHighCount ||
        b.keyAssetFindingCount - a.keyAssetFindingCount ||
        b.findingCount - a.findingCount ||
        a.owner.localeCompare(b.owner, "zh-CN"),
    )
    .slice(0, 12)

  // Authorized department / owner list from CMDB context unioned with risk owners.
  // Ensures departments with zero findings (or unassessed departments) stay selectable for reports.
  const ownerSet = new Set<string>()
  const systemSet = new Set<string>()
  const ownerAssetCounts: Record<string, { systems: number; websites: number; hosts: number; scannedHosts: number }> = {}
  const systemAssetCounts: Record<string, { websites: number; hosts: number; scannedHosts: number }> = {}
  const ensureOwnerBucket = (ownerName: string) => {
    let b = ownerAssetCounts[ownerName]
    if (!b) {
      b = { systems: 0, websites: 0, hosts: 0, scannedHosts: 0 }
      ownerAssetCounts[ownerName] = b
    }
    return b
  }
  const ensureSystemBucket = (sysName: string) => {
    let b = systemAssetCounts[sysName]
    if (!b) {
      b = { websites: 0, hosts: 0, scannedHosts: 0 }
      systemAssetCounts[sysName] = b
    }
    return b
  }
  for (const sys of ctx.systems) {
    const o = (sys.owner || "").trim()
    if (o) {
      ownerSet.add(o)
      ensureOwnerBucket(o).systems += 1
    }
    const sn = (sys.name || "").trim()
    if (sn) {
      systemSet.add(sn)
      ensureSystemBucket(sn)
    }
  }
  for (const dom of ctx.domains.values()) {
    const o = (dom.owner || "").trim()
    if (o) {
      ownerSet.add(o)
      ensureOwnerBucket(o).websites += 1
    }
    const sn = (dom.systemName || "").trim()
    if (sn) {
      systemSet.add(sn)
      ensureSystemBucket(sn).websites += 1
    }
  }
  for (const host of ctx.hostsById.values()) {
    const hostKeys = [host.assetId, host.name, host.ip].map((k) => k.trim().toLowerCase()).filter(Boolean)
    const hostScanned = hostKeys.some((k) => scannedHostKeys.has(k))
    const o = (host.owner || "").trim()
    if (o) {
      ownerSet.add(o)
      const bucket = ensureOwnerBucket(o)
      bucket.hosts += 1
      if (hostScanned) bucket.scannedHosts += 1
    }
    const sn = (host.sysTag || "").trim()
    if (sn) {
      systemSet.add(sn)
      const sysBucket = ensureSystemBucket(sn)
      sysBucket.hosts += 1
      if (hostScanned) sysBucket.scannedHosts += 1
    }
  }
  for (const key of ownerMap.keys()) {
    if (key) ownerSet.add(key)
  }
  for (const sr of systemRisks) {
    if (sr.systemName) systemSet.add(sr.systemName)
  }
  const availableOwners = [...ownerSet].sort((a, b) => a.localeCompare(b, "zh-CN"))
  const availableSystems = [...systemSet].sort((a, b) => a.localeCompare(b, "zh-CN"))

  const coverage: SecurityCoverageSummary = {
    totalHostsInCmdb: ctx.totals.machines,
    scannedHosts: scannedHostKeys.size,
    atRiskHosts: hostRisks.length,
    totalWebsitesInCmdb: ctx.totals.websites,
    externalExposedWebsites: webExposures.filter((w) => w.exposure === "external").length,
    atRiskWebsites: webExposures.filter((w) => w.findingCount > 0).length,
    totalSystemsInCmdb: ctx.totals.systems,
    atRiskSystems: systemRisks.length,
    totalRepositoriesInCmdb: ctx.totals.repositories,
    totalDefenses: defenses.length,
    activeDefenses: defenses.filter((d) => d.status !== "uncovered").length,
  }

  const scoreSummary = computeInspectionScore({
    findings,
    coverage_gaps: coverageGaps,
  })

  return {
    skills,
    pillars,
    findings,
    urgentQueue,
    coverageGaps,
    recentRuns: matchedRuns,
    schedules: matchedSchedules,
    scoreSummary,
    surfaces: {
      webExposures,
      hostRisks,
      systemRisks,
      defenses,
      coverage,
    },
    ownerLeaderboard,
    availableOwners,
    availableSystems,
    ownerAssetCounts,
    systemAssetCounts,
    scannedTargetCount: scannedTargets.size,
    activeScheduleCount: matchedSchedules.filter((s) => s.enabled).length,
    enabledSkillCount: skills.filter((s) => s.enabled).length,
    lastCollectedAtMs,
  }
}

export function sliceSecurityPosture(
  posture: SecurityPostureSummary,
  slice: {
    pillar?: SecurityPillar
    skillSlug?: string
    owner?: string
    systemName?: string
  },
): SecurityPostureSummary {
  const skills = posture.skills.filter(
    (s) =>
      (!slice.pillar || s.pillar === slice.pillar) &&
      (!slice.skillSlug || s.slug === slice.skillSlug),
  )
  const allowedSlugs = new Set(skills.map((s) => s.slug))
  const findings = posture.findings.filter(
    (f) =>
      allowedSlugs.has(f.skillSlug) &&
      (!slice.owner || f.owner === slice.owner) &&
      (!slice.systemName || f.businessSystem === slice.systemName),
  )
  const coverageGaps = posture.coverageGaps.filter((g) => allowedSlugs.has(g.skillSlug))
  const scoreSummary = computeInspectionScore({ findings, coverage_gaps: coverageGaps })

  // Recompute pillars strictly within the sliced scope so non-selected pillars never leak into the report.
  const activePillars = slice.pillar
    ? [slice.pillar]
    : slice.skillSlug
      ? [...new Set(skills.map((s) => s.pillar))]
      : SECURITY_PILLAR_ORDER
  const pillars: SecurityPillarSummary[] = activePillars.map((pillarId) => {
    const prev = posture.pillars.find((p) => p.pillar === pillarId)
    const meta = SECURITY_PILLAR_META[pillarId]
    const pSkills = skills.filter((s) => s.pillar === pillarId)
    const pFindings = findings.filter((f) => f.pillar === pillarId)
    const pGaps = coverageGaps.filter((g) => g.pillar === pillarId)
    const critHigh = pFindings.filter((f) => f.severity === "critical" || f.severity === "high").length
    const failedSkillCount = pSkills.filter((s) => {
      const st = String(s.latestRun?.status || "").toLowerCase()
      return s.enabled && (st === "failed" || st === "error" || st === "timeout")
    }).length
    const hasRun = pSkills.some((s) => s.latestRun !== null || s.latestMetrics.length > 0)
    const status: SecurityPillarSummary["status"] =
      critHigh > 0
        ? "critical"
        : pFindings.length > 0 || pGaps.length > 0 || failedSkillCount > 0
          ? "warning"
          : hasRun
            ? "pass"
            : "uncovered"
    return {
      pillar: pillarId,
      label: prev?.label ?? meta.label,
      shortLabel: prev?.shortLabel ?? meta.shortLabel,
      description: prev?.description ?? meta.description,
      skillCount: pSkills.length,
      enabledSkillCount: pSkills.filter((s) => s.enabled).length,
      failedSkillCount,
      activeScheduleCount: pSkills.reduce((acc, s) => acc + s.activeScheduleCount, 0),
      findingCount: pFindings.length,
      criticalHighCount: critHigh,
      gapCount: pGaps.length,
      status,
      headlineMetrics: prev?.headlineMetrics ?? [],
      lastCollectedAtMs: pSkills.reduce(
        (max, s) => Math.max(max, s.latestRun?.finished_at_ms || s.latestRun?.started_at_ms || 0),
        0,
      ),
    }
  })

  // Scope surfaces & coverage denominators when slicing by owner / system / pillar / skill.
  const webExposures = posture.surfaces.webExposures.filter(
    (w) =>
      (!slice.owner || w.owner === slice.owner) &&
      (!slice.systemName || w.systemName === slice.systemName),
  )
  const hostRisks = posture.surfaces.hostRisks.filter(
    (h) =>
      (!slice.owner || h.owner === slice.owner) &&
      (!slice.systemName || h.sysTag === slice.systemName),
  )
  const systemRisks = posture.surfaces.systemRisks.filter(
    (sr) =>
      (!slice.owner || sr.owner === slice.owner) &&
      (!slice.systemName || sr.systemName === slice.systemName),
  )
  const defenses = posture.surfaces.defenses.filter((d) => allowedSlugs.has(d.slug))

  const baseCov = posture.surfaces.coverage
  const ownerCounts = slice.owner ? posture.ownerAssetCounts?.[slice.owner] : undefined
  const sysCounts = slice.systemName ? posture.systemAssetCounts?.[slice.systemName] : undefined
  const includesRuntime = skills.some((s) => s.pillar === "runtime")
  const includesSurface = skills.some((s) => s.pillar === "surface")
  const coverage: SecurityCoverageSummary = slice.owner
    ? {
        totalHostsInCmdb: ownerCounts?.hosts ?? hostRisks.length,
        scannedHosts: ownerCounts?.scannedHosts ?? hostRisks.length,
        atRiskHosts: hostRisks.length,
        totalWebsitesInCmdb: ownerCounts?.websites ?? webExposures.length,
        externalExposedWebsites: webExposures.filter((w) => w.exposure === "external").length,
        atRiskWebsites: webExposures.filter((w) => w.findingCount > 0).length,
        totalSystemsInCmdb: ownerCounts?.systems ?? systemRisks.length,
        atRiskSystems: systemRisks.length,
        totalRepositoriesInCmdb: baseCov.totalRepositoriesInCmdb,
        totalDefenses: defenses.length,
        activeDefenses: defenses.filter((d) => d.status !== "uncovered").length,
      }
    : slice.systemName
      ? {
          totalHostsInCmdb: sysCounts?.hosts ?? hostRisks.length,
          scannedHosts: sysCounts?.scannedHosts ?? hostRisks.length,
          atRiskHosts: hostRisks.length,
          totalWebsitesInCmdb: sysCounts?.websites ?? webExposures.length,
          externalExposedWebsites: webExposures.filter((w) => w.exposure === "external").length,
          atRiskWebsites: webExposures.filter((w) => w.findingCount > 0).length,
          totalSystemsInCmdb: 1,
          atRiskSystems: systemRisks.length,
          totalRepositoriesInCmdb: baseCov.totalRepositoriesInCmdb,
          totalDefenses: defenses.length,
          activeDefenses: defenses.filter((d) => d.status !== "uncovered").length,
        }
      : {
          ...baseCov,
          totalHostsInCmdb: includesRuntime ? baseCov.totalHostsInCmdb : 0,
          scannedHosts: includesRuntime ? baseCov.scannedHosts : 0,
          atRiskHosts: includesRuntime ? hostRisks.length : 0,
          totalWebsitesInCmdb: includesSurface ? baseCov.totalWebsitesInCmdb : 0,
          externalExposedWebsites: includesSurface ? baseCov.externalExposedWebsites : 0,
          atRiskWebsites: includesSurface ? baseCov.atRiskWebsites : 0,
          totalDefenses: defenses.length,
          activeDefenses: defenses.filter((d) => d.status !== "uncovered").length,
        }

  const anySkillRan = skills.some((s) => s.latestRun !== null)
  const findingTargets = new Set(findings.map((f) => f.targetKey).filter((t) => t && t !== "—"))
  const maxSkillTargets = skills.reduce((m, s) => Math.max(m, s.latestRun?.total_targets ?? 0), 0)
  const scannedTargetCount = !anySkillRan
    ? 0
    : findingTargets.size > 0
      ? findingTargets.size
      : maxSkillTargets > 0
        ? Math.min(posture.scannedTargetCount || maxSkillTargets, maxSkillTargets)
        : posture.scannedTargetCount

  const lastCollectedAtMs = skills.reduce(
    (max, s) => Math.max(max, s.latestRun?.finished_at_ms || s.latestRun?.started_at_ms || 0),
    0,
  )

  return {
    ...posture,
    skills,
    pillars,
    findings,
    urgentQueue: findings.slice(0, 10),
    coverageGaps,
    scoreSummary,
    surfaces: {
      webExposures,
      hostRisks,
      systemRisks,
      defenses,
      coverage,
    },
    scannedTargetCount,
    lastCollectedAtMs,
  }
}

function summarizeTopSubjects(rows: readonly SecurityFindingRow[], limit = 2): { names: string[]; hasMore: boolean } {
  const seen = new Set<string>()
  const names: string[] = []
  let overflow = false
  for (const r of rows) {
    const cleanedAsset = cleanSkillSuffixFromAsset(r.asset)
    const dom = cleanedAsset.includes("/") && !cleanedAsset.includes("://") ? "" : normalizeSecurityDomain(cleanedAsset)
    const label = cleanSkillSuffixFromAsset(r.businessSystem || dom || cleanedAsset || "")
    if (!label || seen.has(label)) continue
    seen.add(label)
    if (names.length < limit) {
      names.push(label)
    } else {
      overflow = true
      break
    }
  }
  return { names, hasMore: overflow }
}

export function buildSecurityExecutiveBrief(posture: SecurityPostureSummary): SecurityExecutiveBrief {
  const sev = posture.scoreSummary.severity_counts
  const criticalHighCount = sev.critical + sev.high
  const totalFindings = posture.findings.length
  const urgentKeyExternalCount = posture.findings.filter((f) => f.isKeyAsset || f.externalExposed).length
  const coverageGapCount = posture.coverageGaps.length
  const cov = posture.surfaces.coverage
  const topUrgent = (posture.urgentQueue.length > 0 ? posture.urgentQueue : posture.findings).slice(0, 5)

  const criticalRows = posture.findings.filter((f) => f.severity === "critical" || f.severity === "high")
  const primaryPool = criticalRows.length > 0 ? criticalRows : topUrgent
  const subjects = summarizeTopSubjects(primaryPool, 2)
  const subjectText = subjects.names.length > 0 ? `（涉及 ${subjects.names.join("、")}${subjects.hasMore ? " 等" : ""}）` : ""

  const failedDefenseCount = posture.surfaces.defenses.filter((d) => {
    const sk = posture.skills.find((s) => s.slug === d.slug)
    return sk?.latestRun?.status === "failed" || sk?.latestRun?.status === "error"
  }).length
  const hostCoveragePct =
    cov.totalHostsInCmdb > 0 ? Math.round((cov.scannedHosts / cov.totalHostsInCmdb) * 1000) / 10 : null

  const incompleteReasons: string[] = []
  for (const p of posture.pillars) {
    if ((p.pillar === "surface" || p.pillar === "runtime") && p.enabledSkillCount > 0 && p.status === "uncovered") {
      incompleteReasons.push(`${p.shortLabel}尚未完成首次有效采集`)
    }
  }
  if (hostCoveragePct !== null && hostCoveragePct < 50) {
    incompleteReasons.push(`主机安全覆盖仅 ${cov.scannedHosts}/${cov.totalHostsInCmdb}（${hostCoveragePct}%）`)
  }
  if (failedDefenseCount > 0) {
    incompleteReasons.push(`${failedDefenseCount} 项安全防线执行失败`)
  }
  if (coverageGapCount > 0) {
    incompleteReasons.push(`存在 ${coverageGapCount} 项检测盲区`)
  }

  let level: SecurityExecutiveBrief["level"]
  let headline: string

  if (criticalHighCount > 0) {
    level = "critical"
    const aiIncidentHeadline = posture.recentRuns
      .find((r) => r.ai_analysis?.status === "completed" && r.ai_analysis.verdict_level === "incident" && r.ai_analysis.headline)
      ?.ai_analysis?.headline?.trim()
    headline = aiIncidentHeadline || `发现 ${criticalHighCount} 项高危安全风险${subjectText}，建议尽快核查处置`
  } else if (posture.lastCollectedAtMs === 0) {
    level = "uncovered"
    headline = `尚未完成首轮安全巡检，可在「能力与规则」一键发起暴露面与主机安全扫描`
  } else if (incompleteReasons.length > 0) {
    level = "incomplete"
    headline = `评估不完整：${incompleteReasons.slice(0, 3).join("、")}，暂不给出安全 A 级结论`
  } else if (totalFindings > 0) {
    level = "warning"
    headline = `暂未发现 P0/P1 高危，但有 ${totalFindings} 项中低危告警${subjectText}待排期治理`
  } else {
    level = "healthy"
    headline = `当前安全态势平稳：已覆盖范围内无待处置风险（${posture.scoreSummary.score} 分 · ${posture.scoreSummary.grade} 级）`
  }

  const subParts: string[] = []
  if (urgentKeyExternalCount > 0) subParts.push(`重点/外网关联 ${urgentKeyExternalCount} 项`)
  if (sev.medium + sev.low > 0) subParts.push(`中危 ${sev.medium} / 低危 ${sev.low}`)
  if (failedDefenseCount > 0) subParts.push(`防线异常 ${failedDefenseCount} 项`)
  if (coverageGapCount > 0) subParts.push(`检测盲区 ${coverageGapCount} 项`)

  return {
    level,
    headline,
    subline: subParts.join(" · ") || "基于最近一次已授权安全巡检聚合",
    criticalHighCount,
    totalFindings,
    urgentKeyExternalCount,
    coverageGapCount,
    incompleteReasons,
    failedDefenseCount,
    hostCoveragePct,
    score: posture.scoreSummary.score,
    grade: posture.scoreSummary.grade,
    lastCollectedAtMs: posture.lastCollectedAtMs,
    topUrgent,
  }
}

export function buildSecurityAiAuditPrompt(opts: {
  targetLabel?: string
  posture: SecurityPostureSummary
  focusFinding?: SecurityFindingRow
}): string {
  if (opts.focusFinding) {
    const f = opts.focusFinding
    const tags = [
      f.isKeyAsset ? "重点资产" : "",
      f.externalExposed ? "外网可见" : "",
      f.businessSystem ? `系统:${f.businessSystem}` : "",
    ]
      .filter(Boolean)
      .join(" / ")
    return [
      `请针对安全风险「${f.title}」（级别 ${SEVERITY_LABELS[f.severity]}，支柱 ${SECURITY_PILLAR_META[f.pillar].label}，根因 ${f.root_cause}，来源 ${f.skillName}，对象 ${f.asset}${tags ? `，标签 ${tags}` : ""}）做快速只读复核：`,
      `已知脱敏证据：${f.evidence}`,
      `请按以下灵活方式推进（不要机械走完整套五层审计流程，优先快出结论）：`,
      `1. 若已知证据已足够判定，请直接给出定性（真风险 / 疑似误报 / 待补证）、真实影响面与简明加固建议；`,
      `2. 仅当证据不足或需要确认现状时，再按需执行 1 次针对性只读核验；`,
      `3. 若我需要进一步深挖、关联日志或生成应急止血/回滚方案，我们再在当前会话继续展开。默认只读，严禁输出敏感正文或凭据。`,
    ].join("\n")
  }
  const sev = opts.posture.scoreSummary.severity_counts
  const skillNames = opts.posture.skills.map((s) => s.name).join("、") || "已启用安全技能"
  return [
    `请使用 dosecurity 技能遵循五层纵深只读安全审计规范，对${opts.targetLabel || "当前已授权范围"}开展综合安全研判：`,
    `- 覆盖能力：${skillNames}`,
    `- 当前综合评分：${opts.posture.scoreSummary.score}（${opts.posture.scoreSummary.grade} 级），严重 ${sev.critical} / 高危 ${sev.high} / 中危 ${sev.medium} / 低危 ${sev.low}，覆盖盲区 ${opts.posture.coverageGaps.length} 项`,
    `请先调用资产检索核对授权范围，优先聚焦「重点资产 × 外网可见」风险，按 P1/P2/P3 输出根因归并整改清单，并分别提炼内部技术复核要点与对外脱敏通报建议（严禁自动修改系统或泄露凭据）。`,
  ].join("\n")
}

export function buildSecurityAiPlaybookPrompt(opts: {
  kind: SecurityAiPlaybookKind
  targetLabel?: string
  posture: SecurityPostureSummary
  reportText?: string
  assetContext?: string
}): string {
  const scope = opts.targetLabel || "当前已授权范围"
  const sev = opts.posture.scoreSummary.severity_counts
  switch (opts.kind) {
    case "vuln_hunt":
      return [
        `请进入「漏洞挖掘与暴露面深度核验」模式，使用 dosecurity 技能对 ${scope} 开展只读专项排查：`,
        `1. 先调用 mcp_doops_inventory_search 筛选标记为「重点资产」且外网可见的站点与主机；`,
        `2. 结合当前安全中心暴露面与关注规则发现（严重 ${sev.critical} / 高危 ${sev.high} / 中危 ${sev.medium}），重点排查 SpringBoot Actuator、中间件管理台（Nacos/Druid/Grafana/ES/Jenkins）、源码配置泄露与自定义关注规则；`,
        `3. 严格区分 SPA 误报与真实可访问风险，输出可验证的只读证据与分系统加固清单（严禁自动修改线上配置或回显敏感正文）。`,
      ].join("\n")
    case "report_triage":
      return [
        `请进入「安全通报与外部漏洞报告解析处置」模式，使用 dosecurity 技能协助我将以下安全报告/漏洞通报落地核验现状：`,
        opts.reportText?.trim()
          ? `【待解析通报/报告摘录】\n${opts.reportText.trim().slice(0, 1800)}`
          : `（请在会话中等待我粘贴或补充具体漏洞通报内容）`,
        `请按以下四步执行（默认只读）：`,
        `1. 结构化提取涉事域名、IP、漏洞类型、受影响组件与严重级别；`,
        `2. 调用 mcp_doops_inventory_search 关联对应业务系统、归属部门、承载主机及公网暴露面状态；`,
        `3. 发起只读核验确认漏洞当前是否仍可复现，避免误报；`,
        `4. 分别生成「内部技术处置工单」与「对外/分部门脱敏整改通知」。`,
      ].join("\n")
    case "incident_diagnose":
      return [
        `请进入「安全故障与入侵跨源联合诊断」模式，针对 ${opts.assetContext || scope} 执行跨源只读取证：`,
        `1. 主机侧：核查异常进程/(deleted)隐匿进程、持久化后门（cron/systemd/SSH 公钥）、高危外联连接与近期 SSH 爆破日志；`,
        `2. 防线侧：如有防火墙、上网行为审计或反向代理插件，联合核对近 24h 安全告警、策略命中与异常来源 IP 流量尖峰；`,
        `3. 输出时间线、根因结论（真实入侵 / 配置误报 / 业务异常）、影响面评估与下一步隔离建议（严禁未经确认直接终止进程或修改策略）。`,
      ].join("\n")
    case "emergency_response":
      return [
        `请进入「应急响应与受控止血」模式，针对 ${opts.assetContext || scope} 制定分步应急处置方案：`,
        `1. 第一步（止血方案预览）：评估是否需要通过反向代理网关将受影响站点临时切为仅内网可见，或在出口防火墙新增攻击源 IP 阻断策略（务必先 dry-run 展示影响面与精确回滚命令）；`,
        `2. 第二步（根治加固）：给出应用/Nginx/主机侧最小化修补步骤与受影响凭据轮换清单；`,
        `3. 严格执行审批红线：在获得我显式确认 --apply 前，绝不执行任何封禁、关站、杀进程或配置写入操作；执行后必须自动复验并回读状态。`,
      ].join("\n")
  }
}
