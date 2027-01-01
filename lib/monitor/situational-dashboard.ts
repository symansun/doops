import type { MonitorRunDetailData, MonitorRunRecord } from "./monitor-engine.ts"

export interface WebsiteHealthStats {
  totalSites: number
  probedCount: number
  okCount: number
  warnCount: number
  critCount: number
  unprobedCount: number
  certIssueCount: number
}

export interface WebsiteBadgeSummary {
  label: string
  variant: "danger" | "warning" | "success" | "outline"
}

export interface SecurityTelemetryCard {
  id: string
  skillSlug: string
  title: string
  status: "pass" | "warning" | "critical"
  summary: string
  metrics: { label: string; value: string; unit: string; status: string }[]
  runId: string
  scheduleName: string
  finishedAtMs?: number
  targetLabel: string
}

function fmtCompactNum(val: unknown): string {
  if (typeof val === "number" && Number.isFinite(val)) {
    if (Math.abs(val) >= 10000) return `${(val / 10000).toFixed(1)}万`
    return val.toLocaleString("zh-CN")
  }
  return String(val ?? "—")
}

export function formatWebsiteKpiBadge(stats: Pick<WebsiteHealthStats, "probedCount" | "warnCount" | "critCount"> & { unprobedCount?: number }): WebsiteBadgeSummary {
  if (stats.probedCount <= 0) {
    return { label: "待探活", variant: "outline" }
  }
  if (stats.critCount > 0 || stats.warnCount > 0) {
    const parts: string[] = []
    if (stats.critCount > 0) parts.push(`严重 ${stats.critCount}`)
    if (stats.warnCount > 0) parts.push(`告警 ${stats.warnCount}`)
    return {
      label: parts.join(" · "),
      variant: stats.critCount > 0 ? "danger" : "warning",
    }
  }
  if (stats.unprobedCount) return { label: `待核实 ${stats.unprobedCount}`, variant: "outline" }
  return { label: "全部正常", variant: "success" }
}

export function formatWebsitePanelBadge(stats: Pick<WebsiteHealthStats, "probedCount" | "warnCount" | "critCount"> & { unprobedCount?: number }): WebsiteBadgeSummary {
  const base = formatWebsiteKpiBadge(stats)
  if (stats.probedCount <= 0 || base.variant === "outline") return base
  if (stats.critCount === 0 && stats.warnCount === 0) {
    return { label: `全部正常 / 已测 ${stats.probedCount}`, variant: "success" }
  }
  return {
    label: `${base.label} / 已测 ${stats.probedCount}`,
    variant: base.variant,
  }
}

type MonitorRunWithOptionalTargets = MonitorRunRecord & {
  targets?: { cluster: string; instance: string }[]
}

/**
 * Selects the latest metric-producing run per (securitySkillSlug, schedule/target) pair.
 * Strictly requires membership in securitySkillSlugs derived from skill metadata
 * (`category === "security"`); never falls back to inverse slug exclusion.
 */
export function selectLatestSecurityRuns(
  runs: readonly MonitorRunWithOptionalTargets[],
  securitySkillSlugs: ReadonlySet<string>,
): MonitorRunWithOptionalTargets[] {
  if (securitySkillSlugs.size === 0) return []
  const sorted = [...runs].sort((a, b) => (b.finished_at_ms || b.started_at_ms || 0) - (a.finished_at_ms || a.started_at_ms || 0))
  const seenKeys = new Set<string>()
  const pickedRunIds = new Set<string>()
  const selected: MonitorRunWithOptionalTargets[] = []

  for (const r of sorted) {
    if ((r.metrics_written ?? 0) <= 0) continue
    const matchedSkills = (r.skills ?? [])
      .map((sk) => sk.trim().toLowerCase())
      .filter((sk) => sk && securitySkillSlugs.has(sk))
    if (matchedSkills.length === 0) continue

    const targetKey = Array.isArray(r.targets) && r.targets.length > 0
      ? r.targets.map((t) => `${t.cluster}/${t.instance}`).sort().join(",")
      : (r.schedule_id || r.schedule_name || "")
    let addsNewKey = false
    for (const sk of matchedSkills) {
      const k = `${sk}|${targetKey}`
      if (!seenKeys.has(k)) {
        seenKeys.add(k)
        addsNewKey = true
      }
    }
    if (addsNewKey && !pickedRunIds.has(r.id)) {
      pickedRunIds.add(r.id)
      selected.push(r)
    }
  }
  return selected
}

/**
 * Builds deduplicated security device telemetry cards across the selected security runs.
 * Items inside mixed-skill runs are retained only when their skill_slug belongs to
 * securitySkillSlugs (or when the run itself contains solely security skills).
 */
export function extractSecurityDeviceCards(
  details: readonly MonitorRunDetailData[],
  securitySkillSlugs: ReadonlySet<string>,
): SecurityTelemetryCard[] {
  if (securitySkillSlugs.size === 0) return []
  const sortedDetails = [...details].sort(
    (a, b) => (b.run.finished_at_ms || b.run.started_at_ms || 0) - (a.run.finished_at_ms || a.run.started_at_ms || 0),
  )
  const seenCardKeys = new Set<string>()
  const cards: SecurityTelemetryCard[] = []

  for (const detail of sortedDetails) {
    const runSkills = (detail.run.skills ?? []).map((sk) => sk.trim().toLowerCase()).filter(Boolean)
    const matchedRunSkills = runSkills.filter((sk) => securitySkillSlugs.has(sk))
    if (matchedRunSkills.length === 0) continue
    const singleMatchedSkill = matchedRunSkills.length === 1 && runSkills.length === 1 ? matchedRunSkills[0] : ""

    for (const it of detail.items ?? []) {
      const evidenceSlug = String((it.evidence as Record<string, unknown> | undefined)?.skill_slug || "").trim().toLowerCase()
      const effectiveSlug = evidenceSlug || singleMatchedSkill
      if (!effectiveSlug || !securitySkillSlugs.has(effectiveSlug)) continue

      const aj = it.artifact_json as Record<string, unknown> | undefined
      if (!aj) continue
      const summary = String(aj.summary || "").trim()
      const rawMetrics = Array.isArray(aj.metrics) ? (aj.metrics as Record<string, unknown>[]) : []
      if (!summary && rawMetrics.length === 0) continue

      const title = (it.asset_name || "").split("·")[0].trim() || effectiveSlug || it.asset_id || "安全设备"
      const targetLabel = `${it.cluster}/${it.instance}`
      const dedupKey = `${effectiveSlug}|${targetLabel}|${it.asset_id || title}`
      if (seenCardKeys.has(dedupKey)) continue
      seenCardKeys.add(dedupKey)

      const metrics = rawMetrics.slice(0, 6).map((m) => ({
        label: String(m.label || m.key || ""),
        value: fmtCompactNum(m.value),
        unit: String(m.unit || ""),
        status: String(m.status || "pass"),
      }))
      const stRaw = String(it.status || aj.status || "pass")
      const status: "pass" | "warning" | "critical" =
        stRaw === "critical" || stRaw === "failed" ? "critical" : stRaw === "warning" ? "warning" : "pass"

      cards.push({
        id: `${it.run_id}:${effectiveSlug}:${it.asset_id}:${title}`,
        skillSlug: effectiveSlug,
        title,
        status,
        summary,
        metrics,
        runId: it.run_id,
        scheduleName: detail.run.schedule_name || "安全专项巡检",
        finishedAtMs: detail.run.finished_at_ms || detail.run.started_at_ms,
        targetLabel,
      })
    }
  }
  return cards
}
