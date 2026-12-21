// DoSecurity Submodule Pure Aggregation Engine.
// Discovers all security-domain Skills dynamically from pluginState (category === "security")
// and PlatformSkillRecord[] (category === "security") with ZERO hardcoded builtin skill slugs.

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
import type { PluginStateResponse, PluginView } from "../plugins/types.ts"
import type { PlatformSkillRecord } from "../skills-registry.ts"

export type SecuritySkillOrigin = "builtin" | "external" | "custom"

export interface SecuritySkillDescriptor {
  slug: string
  pluginId: string | null
  name: string
  description: string
  origin: SecuritySkillOrigin
  enabled: boolean
  effective: boolean
  hasWorkbench: boolean
  targetModes: string[]
  companionAgentSkill: string
  scheduleCount: number
  activeScheduleCount: number
  latestRun: MonitorRunRecord | null
  findingCount: number
  criticalHighCount: number
  gapCount: number
}

export interface SecurityFindingRow extends InspectionFinding {
  uid: string
  skillSlug: string
  skillName: string
  runId: string
  targetKey: string
  collectedAtMs: number
}

export interface SecurityCoverageGapRow extends InspectionCoverageGap {
  uid: string
  skillSlug: string
  skillName: string
  targetKey: string
  runId: string
}

export interface SecurityPostureSummary {
  skills: SecuritySkillDescriptor[]
  findings: SecurityFindingRow[]
  coverageGaps: SecurityCoverageGapRow[]
  recentRuns: MonitorRunRecord[]
  schedules: MonitorScheduleRecord[]
  scoreSummary: InspectionScoreSummary
  scannedTargetCount: number
  activeScheduleCount: number
  enabledSkillCount: number
  lastCollectedAtMs: number
}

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

function classifyOrigin(plugin?: PluginView, skill?: PlatformSkillRecord): SecuritySkillOrigin {
  if (plugin?.builtin) return "builtin"
  if (plugin?.scope === "custom" || skill?.scope === "custom") return "custom"
  return "external"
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
      enabled: sk ? sk.enabled : plugin.skill_enabled !== false,
      effective: Boolean(plugin.effective),
      hasWorkbench: Boolean(plugin.manifest && plugin.effective),
      targetModes: [...targetModes],
      companionAgentSkill: plugin.manifest?.capabilities?.companion_agent_skill || "",
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null,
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
      enabled: sk.enabled,
      effective: sk.enabled,
      hasWorkbench: Boolean(sk.has_ui_plugin),
      targetModes: [],
      companionAgentSkill: "",
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null,
      findingCount: 0,
      criticalHighCount: 0,
      gapCount: 0,
    })
  }

  const originOrder: Record<SecuritySkillOrigin, number> = { builtin: 0, external: 1, custom: 2 }
  return [...bySlug.values()].sort(
    (a, b) => originOrder[a.origin] - originOrder[b.origin] || a.name.localeCompare(b.name, "zh-CN"),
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
  maxRuns = 8,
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

export function aggregateSecurityPosture(input: {
  skills: readonly SecuritySkillDescriptor[]
  schedules: readonly MonitorScheduleRecord[]
  runs: readonly MonitorRunRecord[]
  runDetails: readonly MonitorRunDetailData[]
  targetFilter?: string
  selectedSkillSlugs?: readonly string[]
}): SecurityPostureSummary {
  const selectedSet = input.selectedSkillSlugs?.length
    ? new Set(input.selectedSkillSlugs.map((s) => s.trim().toLowerCase()))
    : null

  const skills = input.skills
    .filter((sk) => !selectedSet || selectedSet.has(sk.slug))
    .map((sk) => ({
      ...sk,
      scheduleCount: 0,
      activeScheduleCount: 0,
      latestRun: null as MonitorRunRecord | null,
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

  const targetFilter = (input.targetFilter ?? "").trim()
  const findings: SecurityFindingRow[] = []
  const coverageGaps: SecurityCoverageGapRow[] = []
  const seenFinding = new Set<string>()
  const seenGap = new Set<string>()
  const scannedTargets = new Set<string>()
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
      if (targetKey && targetKey !== "—") scannedTargets.add(targetKey)
      const itemTime = item.finished_at_ms || runTime
      if (itemTime > lastCollectedAtMs) lastCollectedAtMs = itemTime

      const itemFindings = normalizeInspectionFindings(item.artifact_json)
      for (const f of itemFindings) {
        const dedupKey = `${skillSlug}::${targetKey}::${f.root_cause}::${f.asset}::${f.title}`
        if (seenFinding.has(dedupKey)) continue
        seenFinding.add(dedupKey)
        const row: SecurityFindingRow = {
          ...f,
          uid: `${run.id}:${item.id}:${f.id}:${findings.length + 1}`,
          skillSlug,
          skillName,
          runId: run.id,
          targetKey,
          collectedAtMs: itemTime,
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
          targetKey,
          runId: run.id,
        })
        if (sk) sk.gapCount += 1
      }
    }
  }

  findings.sort(
    (a, b) =>
      SEVERITY_RANK[b.severity] - SEVERITY_RANK[a.severity] ||
      a.priority.localeCompare(b.priority) ||
      a.asset.localeCompare(b.asset),
  )

  const scoreSummary = computeInspectionScore({
    findings,
    coverage_gaps: coverageGaps,
  })

  return {
    skills,
    findings,
    coverageGaps,
    recentRuns: matchedRuns,
    schedules: matchedSchedules,
    scoreSummary,
    scannedTargetCount: scannedTargets.size,
    activeScheduleCount: matchedSchedules.filter((s) => s.enabled).length,
    enabledSkillCount: skills.filter((s) => s.enabled).length,
    lastCollectedAtMs,
  }
}

export function buildSecurityAiAuditPrompt(opts: {
  targetLabel?: string
  posture: SecurityPostureSummary
  focusFinding?: SecurityFindingRow
}): string {
  if (opts.focusFinding) {
    const f = opts.focusFinding
    return [
      `请使用 dosecurity 技能按照五层纵深只读审计规范，针对风险「${f.title}」（级别 ${SEVERITY_LABELS[f.severity]}，根因 ${f.root_cause}，来源技能 ${f.skillName}，影响资产 ${f.asset}）进行只读复核与溯源：`,
      `1. 核对脱敏证据（${f.evidence}）确认可达性与真实影响面，排除误报；`,
      `2. 给出分优先级的加固方案、配置变更前备份与回滚步骤及复验命令；`,
      `3. 严禁自动修改线上配置，严禁输出任何敏感正文或凭据。`,
    ].join("\n")
  }
  const sev = opts.posture.scoreSummary.severity_counts
  const skillNames = opts.posture.skills.map((s) => s.name).join("、") || "已启用安全技能"
  return [
    `请使用 dosecurity 技能遵循五层纵深只读安全审计规范，对${opts.targetLabel || "当前已授权资产"}开展综合研判：`,
    `- 覆盖技能：${skillNames}`,
    `- 当前综合评分：${opts.posture.scoreSummary.score}（${opts.posture.scoreSummary.grade} 级），严重 ${sev.critical} / 高危 ${sev.high} / 中危 ${sev.medium} / 低危 ${sev.low}，覆盖盲区 ${opts.posture.coverageGaps.length} 项`,
    `请先调用资产检索核对授权范围，按 P1/P2/P3 输出根因归并整改清单，并分别提炼内部技术复核要点与对外脱敏通报建议（严禁自动修改系统或泄露凭据）。`,
  ].join("\n")
}
