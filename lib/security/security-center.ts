// DoSecurity Submodule v2 Multi-Dimensional Aggregation Engine.
// Dynamically discovers all security-domain Skills (category === "security")
// across four capability pillars (surface / runtime / code / defense) with
// ZERO hardcoded builtin skill slugs, and correlates CMDB assets (machines,
// business systems & websites, repositories, images) with inspection artifacts.

import type { BusinessSystemRecord, MachineAssetRecord } from "../assets.ts"
import {
  computeInspectionScore,
  normalizeCoverageGaps,
  normalizeInspectionFindings,
  type FindingSeverity,
  type InspectionCoverageGap,
  type InspectionFinding,
  type InspectionScoreSummary,
} from "../inspection-scoring.ts"
import type {
  MonitorRunDetailData,
  MonitorRunRecord,
  MonitorScheduleRecord,
} from "../monitor-engine.ts"
import type {
  PluginStateResponse,
  PluginView,
  SecurityPillar,
  SkillPluginCatalogSchema,
} from "../plugins/types.ts"
import type { PlatformSkillRecord } from "../skills-registry.ts"

export type SecuritySkillOrigin = "builtin" | "external" | "custom"
export type { SecurityPillar }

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
  companionAgentSkill: string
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
  activeScheduleCount: number
  findingCount: number
  criticalHighCount: number
  gapCount: number
  status: "critical" | "warning" | "pass" | "uncovered"
  headlineMetrics: SecurityMetricSample[]
  lastCollectedAtMs: number
}

export interface SecurityCatalogAssetSummary {
  id: string
  kind: string
  name: string
  environment?: string
  cluster?: string
  instance?: string
  details?: Record<string, string>
  attributes?: Record<string, unknown>
}

export interface SecurityWebsiteAssetRow {
  uid: string
  name: string
  domain: string
  url: string
  systemName: string
  owner: string
  tags: string[]
  isKeyAsset: boolean
  exposure: "external" | "internal" | "unknown"
  accessStrategy: string
  todayPv: number | null
  todayUv: number | null
  findingCount: number
  criticalHighCount: number
  actuatorCount: number
  exposedPathCount: number
  headerGapCount: number
  tlsIssueCount: number
  status: "critical" | "warning" | "healthy" | "uncovered"
  priorityScore: number
  findings: SecurityFindingRow[]
}

export interface SecurityMachineAssetRow {
  uid: string
  assetId: string
  name: string
  ip: string
  kind: "physical" | "vm"
  os: string
  owner: string
  active: boolean
  targetKey: string
  tags: string[]
  sysTag: string
  isKeyAsset: boolean
  hasSshCredential: boolean
  findingCount: number
  criticalHighCount: number
  runtimeFindingCount: number
  portExposureCount: number
  defenseAlertCount: number
  status: "critical" | "warning" | "healthy" | "uncovered"
  priorityScore: number
  findings: SecurityFindingRow[]
}

export interface SecuritySystemAssetRow {
  uid: string
  assetId: string
  name: string
  owner: string
  active: boolean
  isKeyAsset: boolean
  websiteCount: number
  externalWebsiteCount: number
  machineCount: number
  namespaceCount: number
  repositoryCount: number
  codeBlockingCount: number
  codeSecretCount: number
  codeOpenCount: number
  websiteFindingCount: number
  machineFindingCount: number
  totalFindingCount: number
  criticalHighCount: number
  status: "critical" | "warning" | "healthy" | "uncovered"
  priorityScore: number
  domains: string[]
  findings: SecurityFindingRow[]
}

export interface SecurityDefenseAssetRow {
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
  systemCount: number
  websiteCount: number
  machineCount: number
  findingCount: number
  criticalHighCount: number
  keyAssetFindingCount: number
}

export interface SecurityAssetCoverageStats {
  totalMachines: number
  coveredMachines: number
  keyMachines: number
  totalWebsites: number
  externalWebsites: number
  coveredWebsites: number
  totalSystems: number
  totalRepositories: number
  totalDefenses: number
  activeDefenses: number
}

export interface SecurityMultiDimAssets {
  websites: SecurityWebsiteAssetRow[]
  machines: SecurityMachineAssetRow[]
  systems: SecuritySystemAssetRow[]
  defenses: SecurityDefenseAssetRow[]
  coverage: SecurityAssetCoverageStats
}

export interface SecurityAssetInventoryInput {
  machines?: readonly MachineAssetRecord[]
  systems?: readonly BusinessSystemRecord[]
  repositories?: readonly SecurityCatalogAssetSummary[]
  images?: readonly SecurityCatalogAssetSummary[]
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
  assets: SecurityMultiDimAssets
  ownerLeaderboard: SecurityOwnerRiskSummary[]
  scannedTargetCount: number
  activeScheduleCount: number
  enabledSkillCount: number
  lastCollectedAtMs: number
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
      companionAgentSkill: plugin.manifest?.capabilities?.companion_agent_skill || "",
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
      companionAgentSkill: "",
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

  for (const run of sorted) {
    if (chosen.length >= maxRuns) break
    const matched = (run.skills ?? [])
      .map((s) => s.trim().toLowerCase())
      .filter((s) => securitySlugs.has(s))
    if (matched.length === 0) continue
    const addsNewSkill = matched.some((slug) => !coveredSkill.has(slug))
    if (!addsNewSkill || seenRun.has(run.id)) continue
    seenRun.add(run.id)
    chosen.push(run.id)
    for (const slug of matched) coveredSkill.add(slug)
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

function normalizeDomain(raw: string): string {
  const s = String(raw ?? "").trim().toLowerCase()
  if (!s) return ""
  try {
    if (s.includes("://")) {
      return new URL(s).hostname.toLowerCase()
    }
  } catch {
    // fall back to simple stripping
  }
  return s.replace(/^https?:\/\//, "").split(/[/?#:]/)[0].trim().toLowerCase()
}

function hasKeyAssetTag(tags?: readonly string[]): boolean {
  if (!tags?.length) return false
  return tags.some((raw) => {
    const t = raw.trim().toLowerCase()
    return t === "重点资产" || t === "tier:core" || t === "core" || t === "critical-asset"
  })
}

function inferTagExposure(tags?: readonly string[]): "external" | "internal" | "unknown" {
  if (!tags?.length) return "unknown"
  for (const raw of tags) {
    const t = raw.trim().toLowerCase()
    if (t.includes("外网") || t === "public" || t === "external" || t === "internet") return "external"
    if (t.includes("仅内网") || t.includes("内网") || t === "internal" || t === "intranet") return "internal"
  }
  return "unknown"
}

function extractSysTag(tags?: readonly string[]): string {
  if (!tags?.length) return ""
  const hit = tags.find((t) => t.trim().toLowerCase().startsWith("sys:"))
  return hit ? hit.trim().slice(4) : ""
}

function synthesizeCheckFindingsIfNeeded(
  artifactJson: unknown,
  pillar: SecurityPillar,
  skillName: string,
  targetKey: string,
): InspectionFinding[] {
  const existing = normalizeInspectionFindings(artifactJson)
  if (existing.length > 0) return existing
  // For defense or code plugins that emit checks[] + metrics[] without findings[],
  // promote warning/critical checks into structured findings so they participate in posture & closure.
  if (pillar !== "defense" && pillar !== "code") return []
  const obj = asObject(artifactJson)
  const rawChecks = obj?.checks
  if (!Array.isArray(rawChecks)) return []
  const promoted: InspectionFinding[] = []
  rawChecks.forEach((entry, idx) => {
    const rec = asObject(entry)
    if (!rec) return
    const st = String(rec.status ?? "").trim().toLowerCase()
    if (st !== "warning" && st !== "critical" && st !== "error") return
    const sev: FindingSeverity = st === "critical" || st === "error" ? "high" : "medium"
    const name = String(rec.name ?? rec.id ?? `${skillName} 告警`).trim()
    const value = String(rec.value ?? "").trim()
    const detail = String(rec.detail ?? "").trim()
    const rootCause =
      pillar === "code"
        ? /secret|凭据/.test(`${name} ${detail}`.toLowerCase())
          ? "code-security-secret"
          : "code-security-blocking"
        : /数据|库|权限|加密|模拟/.test(`${name} ${detail}`.toLowerCase())
          ? "data-security-gap"
          : "defense-threat-alert"
    promoted.push({
      id: `${pillar.toUpperCase()}-CHK-${String(idx + 1).padStart(3, "0")}`,
      severity: sev,
      confidence: "confirmed",
      root_cause: rootCause,
      title: `${skillName}：${name}${value ? `（${value}）` : ""}`,
      asset: targetKey,
      evidence: detail || `${name}=${value || st}`,
      recommendation:
        pillar === "code"
          ? "在代码安全报告工作台复核该阻断项或疑似凭据详情，修复后重新交付验证。"
          : "在对应安全防线工作台或 AI 安全副驾核查具体命中策略、来源 IP 与受影响资产。",
      priority: sev === "high" ? "P1" : "P2",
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
  todayUv: number | null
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
        const dom = normalizeDomain(String(rec.domain ?? rec.url ?? ""))
        if (!dom) continue
        const cur = byDomain.get(dom) ?? {
          domain: dom,
          name: String(rec.name ?? dom).trim(),
          exposedExternal: true,
          strategy: "",
          group: "",
          todayPv: null,
          todayUv: null,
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
        const dom = normalizeDomain(String(rec.domain ?? rec.url ?? ""))
        if (!dom) continue
        const cur = byDomain.get(dom) ?? {
          domain: dom,
          name: String(rec.name ?? dom).trim(),
          exposedExternal: false,
          strategy: "",
          group: "",
          todayPv: null,
          todayUv: null,
        }
        const pv = Number(rec.today_pv)
        const uv = Number(rec.today_uv)
        if (Number.isFinite(pv)) cur.todayPv = pv
        if (Number.isFinite(uv)) cur.todayUv = uv
        byDomain.set(dom, cur)
      }
    }
  }
  return byDomain
}

function computeFindingPriorityScore(f: {
  severity: FindingSeverity
  isKeyAsset: boolean
  externalExposed: boolean
  pillar: SecurityPillar
}): number {
  const base = SEVERITY_RANK[f.severity] * 100
  const keyBonus = f.isKeyAsset ? 45 : 0
  const extBonus = f.externalExposed ? 35 : 0
  const defBonus = f.pillar === "defense" ? 15 : f.pillar === "code" ? 10 : 0
  return base + keyBonus + extBonus + defBonus
}

function computeAssetStatus(
  findingCount: number,
  criticalHighCount: number,
  scanned: boolean,
): "critical" | "warning" | "healthy" | "uncovered" {
  if (criticalHighCount > 0) return "critical"
  if (findingCount > 0) return "warning"
  return scanned ? "healthy" : "uncovered"
}

export function aggregateSecurityPosture(input: {
  skills: readonly SecuritySkillDescriptor[]
  schedules: readonly MonitorScheduleRecord[]
  runs: readonly MonitorRunRecord[]
  runDetails: readonly MonitorRunDetailData[]
  inventory?: SecurityAssetInventoryInput
  targetFilter?: string
  selectedSkillSlugs?: readonly string[]
  selectedPillars?: readonly SecurityPillar[]
}): SecurityPostureSummary {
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

  // Pre-index CMDB context for finding enrichment & multi-dim correlation
  const machines = input.inventory?.machines ?? []
  const systems = input.inventory?.systems ?? []
  const repositories = input.inventory?.repositories ?? []
  const proxyTelemetry = collectReverseProxyTelemetry(input.runDetails)

  const domainMeta = new Map<
    string,
    { systemName: string; owner: string; isKeyAsset: boolean; externalExposed: boolean }
  >()
  for (const sys of systems) {
    for (const site of sys.websites ?? []) {
      const dom = normalizeDomain(site.domain)
      if (!dom) continue
      const proxy = proxyTelemetry.get(dom)
      const tagExp = inferTagExposure(site.tags)
      const externalExposed = proxy ? proxy.exposedExternal : tagExp === "external"
      domainMeta.set(dom, {
        systemName: sys.name || dom,
        owner: sys.owner || "未分配",
        isKeyAsset: hasKeyAssetTag(site.tags),
        externalExposed,
      })
    }
  }
  for (const [dom, proxy] of proxyTelemetry.entries()) {
    if (!domainMeta.has(dom)) {
      domainMeta.set(dom, {
        systemName: proxy.name || dom,
        owner: proxy.group || "未分配",
        isKeyAsset: false,
        externalExposed: proxy.exposedExternal,
      })
    }
  }

  const machineByIp = new Map<string, MachineAssetRecord>()
  const machineById = new Map<string, MachineAssetRecord>()
  for (const m of machines) {
    if (m.address) machineByIp.set(m.address.trim(), m)
    if (m.asset_id) machineById.set(m.asset_id.trim().toLowerCase(), m)
  }

  const targetFilter = (input.targetFilter ?? "").trim()
  const findings: SecurityFindingRow[] = []
  const coverageGaps: SecurityCoverageGapRow[] = []
  const seenFinding = new Set<string>()
  const seenGap = new Set<string>()
  const scannedTargets = new Set<string>()
  const scannedMachineTokens = new Set<string>()
  const scannedDomains = new Set<string>()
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

    for (const item of detail.items ?? []) {
      const targetKey = item.cluster && item.instance ? `${item.cluster}/${item.instance}` : item.asset_name || "—"
      if (targetFilter && targetKey !== targetFilter) continue
      const skillSlug = resolveItemSkillSlug(item.strategy, run.skills, securitySlugs)
      if (!securitySlugs.has(skillSlug)) continue
      const sk = skillMap.get(skillSlug)
      const skillName = sk?.name || skillSlug
      const pillar: SecurityPillar = sk?.pillar ?? "runtime"
      if (targetKey && targetKey !== "—") scannedTargets.add(targetKey)
      if (item.asset_name) scannedMachineTokens.add(item.asset_name.trim().toLowerCase())
      if (item.asset_id) scannedMachineTokens.add(item.asset_id.trim().toLowerCase())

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

      const artObj = asObject(item.artifact_json)
      if (artObj && Array.isArray(artObj.exposed_endpoints)) {
        for (const ep of artObj.exposed_endpoints) {
          const rec = asObject(ep)
          const dom = normalizeDomain(String(rec?.asset ?? ""))
          if (dom) scannedDomains.add(dom)
        }
      }

      const itemFindings = synthesizeCheckFindingsIfNeeded(item.artifact_json, pillar, skillName, targetKey)
      for (const f of itemFindings) {
        const dedupKey = `${skillSlug}::${targetKey}::${f.root_cause}::${f.asset}::${f.title}`
        if (seenFinding.has(dedupKey)) continue
        seenFinding.add(dedupKey)

        // Enrich finding with CMDB context (domain / machine IP / key asset / external exposure)
        const fDom = normalizeDomain(f.asset)
        if (fDom) scannedDomains.add(fDom)
        const dMeta = fDom ? domainMeta.get(fDom) : undefined
        const ipMatch = /\b\d{1,3}(?:\.\d{1,3}){3}\b/.exec(`${f.asset} ${f.evidence}`)
        const mMeta =
          (item.asset_id ? machineById.get(item.asset_id.trim().toLowerCase()) : undefined) ??
          (ipMatch ? machineByIp.get(ipMatch[0]) : undefined)

        const isKeyAsset = Boolean(dMeta?.isKeyAsset || hasKeyAssetTag(mMeta?.tags))
        const externalExposed = Boolean(dMeta?.externalExposed)
        const businessSystem = dMeta?.systemName || extractSysTag(mMeta?.tags) || (mMeta?.name ?? "")
        const owner = dMeta?.owner || mMeta?.owner || "未分配"

        const row: SecurityFindingRow = {
          ...f,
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
          priorityScore: computeFindingPriorityScore({
            severity: f.severity,
            isKeyAsset,
            externalExposed,
            pillar,
          }),
        }
        findings.push(row)
        if (sk) {
          sk.findingCount += 1
          if (f.severity === "critical" || f.severity === "high") {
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

  // Build Four Pillar summaries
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
    for (const sk of pSkills) {
      for (const m of sk.latestMetrics.slice(0, 2)) {
        if (headlineMetrics.length < 4) headlineMetrics.push(m)
      }
    }
    const status: SecurityPillarSummary["status"] =
      critHigh > 0 ? "critical" : pFindings.length > 0 || pGaps.length > 0 ? "warning" : hasRun ? "pass" : "uncovered"
    return {
      pillar: pillarId,
      label: meta.label,
      shortLabel: meta.shortLabel,
      description: meta.description,
      skillCount: pSkills.length,
      enabledSkillCount: pSkills.filter((s) => s.enabled).length,
      activeScheduleCount: pSkills.reduce((acc, s) => acc + s.activeScheduleCount, 0),
      findingCount: pFindings.length,
      criticalHighCount: critHigh,
      gapCount: pGaps.length,
      status,
      headlineMetrics,
      lastCollectedAtMs: pLastMs,
    }
  })

  // Build Multi-Dimensional Asset Views
  const hasSurfaceScan = skills.some((s) => s.pillar === "surface" && s.latestRun !== null)
  const websiteMap = new Map<string, SecurityWebsiteAssetRow>()
  for (const sys of systems) {
    for (const site of sys.websites ?? []) {
      const dom = normalizeDomain(site.domain)
      if (!dom) continue
      const scheme = site.scheme || "https"
      const path = site.path && site.path.startsWith("/") ? site.path : "/"
      const url = `${scheme}://${site.domain}${path === "/" ? "" : path}`
      const proxy = proxyTelemetry.get(dom)
      const tagExp = inferTagExposure(site.tags)
      const exposure: SecurityWebsiteAssetRow["exposure"] = proxy
        ? proxy.exposedExternal
          ? "external"
          : "internal"
        : tagExp
      const key = dom
      if (websiteMap.has(key)) continue
      websiteMap.set(key, {
        uid: `web:${dom}`,
        name: site.name || sys.name || dom,
        domain: dom,
        url,
        systemName: sys.name || site.name || dom,
        owner: sys.owner || proxy?.group || "未分配",
        tags: [...(site.tags ?? [])],
        isKeyAsset: hasKeyAssetTag(site.tags),
        exposure,
        accessStrategy: proxy?.strategy || (exposure === "external" ? "外网可见" : exposure === "internal" ? "仅内网" : "待确认"),
        todayPv: proxy?.todayPv ?? null,
        todayUv: proxy?.todayUv ?? null,
        findingCount: 0,
        criticalHighCount: 0,
        actuatorCount: 0,
        exposedPathCount: 0,
        headerGapCount: 0,
        tlsIssueCount: 0,
        status: hasSurfaceScan || scannedDomains.has(dom) ? "healthy" : "uncovered",
        priorityScore: 0,
        findings: [],
      })
    }
  }
  for (const [dom, proxy] of proxyTelemetry.entries()) {
    if (websiteMap.has(dom)) continue
    websiteMap.set(dom, {
      uid: `web:${dom}`,
      name: proxy.name || dom,
      domain: dom,
      url: `https://${dom}`,
      systemName: proxy.name || dom,
      owner: proxy.group || "未分配",
      tags: proxy.exposedExternal ? ["反代", "外网可见"] : ["反代", "仅内网"],
      isKeyAsset: false,
      exposure: proxy.exposedExternal ? "external" : "internal",
      accessStrategy: proxy.strategy || (proxy.exposedExternal ? "外网可见" : "仅内网"),
      todayPv: proxy.todayPv,
      todayUv: proxy.todayUv,
      findingCount: 0,
      criticalHighCount: 0,
      actuatorCount: 0,
      exposedPathCount: 0,
      headerGapCount: 0,
      tlsIssueCount: 0,
      status: hasSurfaceScan || scannedDomains.has(dom) ? "healthy" : "uncovered",
      priorityScore: 0,
      findings: [],
    })
  }
  for (const f of findings) {
    if (f.pillar !== "surface") continue
    const dom = normalizeDomain(f.asset)
    if (!dom) continue
    let w = websiteMap.get(dom)
    if (!w) {
      w = {
        uid: `web:${dom}`,
        name: dom,
        domain: dom,
        url: f.asset.startsWith("http") ? f.asset : `https://${dom}`,
        systemName: f.businessSystem || dom,
        owner: f.owner || "未分配",
        tags: [],
        isKeyAsset: f.isKeyAsset,
        exposure: f.externalExposed ? "external" : "unknown",
        accessStrategy: f.externalExposed ? "外网可见" : "待确认",
        todayPv: null,
        todayUv: null,
        findingCount: 0,
        criticalHighCount: 0,
        actuatorCount: 0,
        exposedPathCount: 0,
        headerGapCount: 0,
        tlsIssueCount: 0,
        status: "healthy",
        priorityScore: 0,
        findings: [],
      }
      websiteMap.set(dom, w)
    }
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
  const websites = [...websiteMap.values()]
    .map((w) => {
      const scanned = hasSurfaceScan || scannedDomains.has(w.domain) || w.findingCount > 0
      const priorityScore =
        w.criticalHighCount * 100 +
        w.findingCount * 15 +
        (w.isKeyAsset ? 40 : 0) +
        (w.exposure === "external" ? 30 : 0)
      return {
        ...w,
        status: computeAssetStatus(w.findingCount, w.criticalHighCount, scanned),
        priorityScore,
      }
    })
    .sort((a, b) => b.priorityScore - a.priorityScore || (b.todayPv ?? -1) - (a.todayPv ?? -1) || a.domain.localeCompare(b.domain))

  // Server / Machine dimension
  const machineRows: SecurityMachineAssetRow[] = machines.map((m) => {
    const targetKey = m.cluster && m.instance ? `${m.cluster}/${m.instance}` : ""
    const ip = (m.address ?? "").trim()
    const idLow = m.asset_id.trim().toLowerCase()
    const nameLow = m.name.trim().toLowerCase()
    const matched = findings.filter((f) => {
      const hay = `${f.asset} ${f.evidence} ${f.targetKey}`.toLowerCase()
      if (ip && hay.includes(ip.toLowerCase())) return true
      if (idLow && hay.includes(idLow)) return true
      if (f.pillar === "runtime" && targetKey && f.targetKey === targetKey && !ip) return true
      return false
    })
    const critHigh = matched.filter((f) => f.severity === "critical" || f.severity === "high").length
    const runtimeCount = matched.filter((f) => f.pillar === "runtime").length
    const portCount = matched.filter((f) => f.root_cause === "port-exposure").length
    const defenseCount = matched.filter((f) => f.pillar === "defense").length
    const hasSsh = Boolean(m.ssh_credential?.credential_name)
    const scanned =
      matched.length > 0 ||
      scannedMachineTokens.has(idLow) ||
      scannedMachineTokens.has(nameLow) ||
      (ip !== "" && scannedMachineTokens.has(ip.toLowerCase()))
    const isKey = hasKeyAssetTag(m.tags)
    const priorityScore = critHigh * 100 + matched.length * 20 + (isKey ? 45 : 0) + (defenseCount > 0 ? 35 : 0)
    return {
      uid: `mac:${m.asset_id}`,
      assetId: m.asset_id,
      name: m.name,
      ip: ip || "—",
      kind: m.kind,
      os: m.os || "unknown",
      owner: m.owner || "未分配",
      active: m.active !== false,
      targetKey: targetKey || "—",
      tags: [...(m.tags ?? [])],
      sysTag: extractSysTag(m.tags),
      isKeyAsset: isKey,
      hasSshCredential: hasSsh,
      findingCount: matched.length,
      criticalHighCount: critHigh,
      runtimeFindingCount: runtimeCount,
      portExposureCount: portCount,
      defenseAlertCount: defenseCount,
      status: computeAssetStatus(matched.length, critHigh, scanned),
      priorityScore,
      findings: matched,
    }
  })
  machineRows.sort(
    (a, b) =>
      b.priorityScore - a.priorityScore ||
      Number(b.isKeyAsset) - Number(a.isKeyAsset) ||
      a.name.localeCompare(b.name, "zh-CN"),
  )

  // Business System / Application & Code dimension
  const systemRows: SecuritySystemAssetRow[] = systems.map((sys) => {
    const sysDomains = (sys.websites ?? []).map((w) => normalizeDomain(w.domain)).filter(Boolean)
    const sysDomainSet = new Set(sysDomains)
    const relWebs = websites.filter((w) => sysDomainSet.has(w.domain))
    const sysNameLow = sys.name.trim().toLowerCase()
    const relMachines = machineRows.filter(
      (m) => (m.sysTag && sysNameLow.includes(m.sysTag.toLowerCase())) || (m.name && m.name.toLowerCase().includes(sysNameLow)),
    )
    const relRepos = repositories.filter((r) => {
      const rName = `${r.name} ${r.details?.path ?? ""}`.toLowerCase()
      return sysNameLow.length >= 2 && rName.includes(sysNameLow)
    })
    const relFindingsMap = new Map<string, SecurityFindingRow>()
    for (const w of relWebs) {
      for (const f of w.findings) relFindingsMap.set(f.uid, f)
    }
    for (const m of relMachines) {
      for (const f of m.findings) relFindingsMap.set(f.uid, f)
    }
    for (const f of findings) {
      if (f.pillar === "code" && sysNameLow.length >= 2 && `${f.asset} ${f.title}`.toLowerCase().includes(sysNameLow)) {
        relFindingsMap.set(f.uid, f)
      }
    }
    const relFindings = [...relFindingsMap.values()]
    const codeFindings = relFindings.filter((f) => f.pillar === "code")
    const webCount = relWebs.reduce((acc, w) => acc + w.findingCount, 0)
    const macCount = relMachines.reduce((acc, m) => acc + m.findingCount, 0)
    const critHigh = relFindings.filter((f) => f.severity === "critical" || f.severity === "high").length
    const isKey = relWebs.some((w) => w.isKeyAsset) || relMachines.some((m) => m.isKeyAsset)
    const extCount = relWebs.filter((w) => w.exposure === "external").length
    const scanned =
      relFindings.length > 0 ||
      relWebs.some((w) => w.status !== "uncovered") ||
      relMachines.some((m) => m.status !== "uncovered")
    const priorityScore = critHigh * 100 + relFindings.length * 15 + (isKey ? 45 : 0) + (extCount > 0 ? 25 : 0)
    return {
      uid: `sys:${sys.asset_id}`,
      assetId: sys.asset_id,
      name: sys.name,
      owner: sys.owner || "未分配",
      active: sys.active,
      isKeyAsset: isKey,
      websiteCount: relWebs.length,
      externalWebsiteCount: extCount,
      machineCount: relMachines.length,
      namespaceCount: (sys.deployments ?? []).length,
      repositoryCount: relRepos.length,
      codeBlockingCount: codeFindings.filter((f) => f.root_cause === "code-security-blocking" || f.severity === "critical").length,
      codeSecretCount: codeFindings.filter((f) => f.root_cause === "code-security-secret").length,
      codeOpenCount: codeFindings.length,
      websiteFindingCount: webCount,
      machineFindingCount: macCount,
      totalFindingCount: relFindings.length,
      criticalHighCount: critHigh,
      status: computeAssetStatus(relFindings.length, critHigh, scanned),
      priorityScore,
      domains: sysDomains,
      findings: relFindings,
    }
  })
  // If code security runs exist but did not match a named BusinessSystem, surface a synthetic summary row when systems list is non-empty or empty
  if (systems.length === 0 && (codeBlockingTotal > 0 || codeSecretTotal > 0 || codeOpenTotal > 0)) {
    const codeFindings = findings.filter((f) => f.pillar === "code")
    systemRows.push({
      uid: "sys:code-repos",
      assetId: "code-repos",
      name: "已纳管代码仓库汇总",
      owner: "研发安全",
      active: true,
      isKeyAsset: codeBlockingTotal > 0 || codeSecretTotal > 0,
      websiteCount: 0,
      externalWebsiteCount: 0,
      machineCount: 0,
      namespaceCount: 0,
      repositoryCount: repositories.length,
      codeBlockingCount: codeBlockingTotal,
      codeSecretCount: codeSecretTotal,
      codeOpenCount: codeOpenTotal,
      websiteFindingCount: 0,
      machineFindingCount: 0,
      totalFindingCount: codeFindings.length,
      criticalHighCount: codeFindings.filter((f) => f.severity === "critical" || f.severity === "high").length,
      status: codeBlockingTotal > 0 || codeSecretTotal > 0 ? "critical" : codeOpenTotal > 0 ? "warning" : "healthy",
      priorityScore: codeBlockingTotal * 120 + codeSecretTotal * 120,
      domains: [],
      findings: codeFindings,
    })
  }
  systemRows.sort((a, b) => b.priorityScore - a.priorityScore || a.name.localeCompare(b.name, "zh-CN"))

  // Security Defenses & Data Security dimension
  const defenseRows: SecurityDefenseAssetRow[] = skills
    .filter((sk) => sk.pillar === "defense")
    .map((sk) => {
      const checkIssues = defenseCheckIssues.get(sk.slug) ?? 0
      const hasData = sk.latestRun !== null || sk.latestMetrics.length > 0
      const status: SecurityDefenseAssetRow["status"] =
        sk.criticalHighCount > 0 || sk.latestRun?.status === "critical"
          ? "critical"
          : sk.findingCount > 0 || checkIssues > 0 || sk.latestRun?.status === "warning"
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

  // Owner / Department risk leaderboard
  const ownerMap = new Map<string, SecurityOwnerRiskSummary>()
  const ensureOwner = (owner: string): SecurityOwnerRiskSummary => {
    const key = owner.trim() || "未分配"
    let cur = ownerMap.get(key)
    if (!cur) {
      cur = {
        owner: key,
        systemCount: 0,
        websiteCount: 0,
        machineCount: 0,
        findingCount: 0,
        criticalHighCount: 0,
        keyAssetFindingCount: 0,
      }
      ownerMap.set(key, cur)
    }
    return cur
  }
  for (const sys of systemRows) ensureOwner(sys.owner).systemCount += 1
  for (const w of websites) ensureOwner(w.owner).websiteCount += 1
  for (const m of machineRows) ensureOwner(m.owner).machineCount += 1
  for (const f of findings) {
    const cur = ensureOwner(f.owner)
    cur.findingCount += 1
    if (f.severity === "critical" || f.severity === "high") cur.criticalHighCount += 1
    if (f.isKeyAsset) cur.keyAssetFindingCount += 1
  }
  const ownerLeaderboard = [...ownerMap.values()]
    .filter((o) => o.findingCount > 0 || o.systemCount > 0 || o.websiteCount > 0)
    .sort(
      (a, b) =>
        b.criticalHighCount - a.criticalHighCount ||
        b.keyAssetFindingCount - a.keyAssetFindingCount ||
        b.findingCount - a.findingCount ||
        a.owner.localeCompare(b.owner, "zh-CN"),
    )
    .slice(0, 12)

  const coverage: SecurityAssetCoverageStats = {
    totalMachines: machineRows.length,
    coveredMachines: machineRows.filter((m) => m.status !== "uncovered").length,
    keyMachines: machineRows.filter((m) => m.isKeyAsset).length,
    totalWebsites: websites.length,
    externalWebsites: websites.filter((w) => w.exposure === "external").length,
    coveredWebsites: websites.filter((w) => w.status !== "uncovered").length,
    totalSystems: systemRows.length,
    totalRepositories: repositories.length,
    totalDefenses: defenseRows.length,
    activeDefenses: defenseRows.filter((d) => d.status !== "uncovered").length,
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
    assets: {
      websites,
      machines: machineRows,
      systems: systemRows,
      defenses: defenseRows,
      coverage,
    },
    ownerLeaderboard,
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
  return {
    ...posture,
    skills,
    findings,
    urgentQueue: findings.slice(0, 10),
    coverageGaps,
    scoreSummary,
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
      `请使用 dosecurity 技能按照五层纵深只读审计规范，针对风险「${f.title}」（级别 ${SEVERITY_LABELS[f.severity]}，支柱 ${SECURITY_PILLAR_META[f.pillar].label}，根因 ${f.root_cause}，来源能力 ${f.skillName}，影响资产 ${f.asset}${tags ? `，标签 ${tags}` : ""}）进行只读复核与溯源：`,
      `1. 核对脱敏证据（${f.evidence}）确认可达性与真实影响面，排除误报；`,
      `2. 如涉及外网暴露或活跃攻击，同时评估反代关外网/防火墙封禁的应急止血方案（先输出方案与回滚步骤，绝不未经确认执行）；`,
      `3. 给出分优先级的加固方案、配置变更前备份与复验命令，严禁输出任何敏感正文或凭据。`,
    ].join("\n")
  }
  const sev = opts.posture.scoreSummary.severity_counts
  const skillNames = opts.posture.skills.map((s) => s.name).join("、") || "已启用安全技能"
  return [
    `请使用 dosecurity 技能遵循五层纵深只读安全审计规范，对${opts.targetLabel || "当前已授权资产"}开展综合研判：`,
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
  const scope = opts.targetLabel || "当前已授权全量资产"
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
        `请进入「安全通报与外部漏洞报告解析处置」模式，使用 dosecurity 技能协助我将以下安全报告/漏洞通报落地到平台资产并核验现状：`,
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
