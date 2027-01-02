// Lightweight cross-shell Security Brief adapter (Sidebar badge + Console Home red-line strip).
// Module boundary:
//   - NEVER imports lib/assets.ts (zero CMDB coupling or extra /v1/assets traffic on Home).
//   - NEVER imports heavy Security Center UI components (preserves doops.security code-splitting).
//   - Discovers security skills dynamically from PluginStateResponse with zero hardcoded builtin slugs.

import type { Session } from "../core/client.ts"
import type { FindingSeverity } from "../monitor/inspection-scoring.ts"
import {
  fetchMonitorRunDetail,
  fetchMonitorRuns,
  type MonitorRunDetailData,
} from "../monitor/monitor-engine.ts"
import type { PluginStateResponse, SecurityPillar } from "../plugins/types.ts"
import {
  aggregateSecurityPosture,
  buildSecurityExecutiveBrief,
  discoverSecuritySkills,
  selectLatestRunIdsPerSkill,
} from "./security-center.ts"

export interface SecurityNavBadge {
  count: number
  tone: "danger" | "warning"
  label: string
}

export interface SecurityHeadlineItem {
  uid: string
  severity: FindingSeverity
  title: string
  asset: string
  businessSystem: string
  skillName: string
  pillar: SecurityPillar
  isKeyAsset: boolean
  externalExposed: boolean
  runId: string
}

export interface SecurityHeadlineBrief {
  level: "critical" | "incomplete" | "warning" | "healthy" | "uncovered"
  headline: string
  subline: string
  criticalHighCount: number
  totalFindings: number
  failedDefenseCount: number
  coverageGapCount: number
  score: number
  grade: string
  lastCollectedAtMs: number
  topItems: SecurityHeadlineItem[]
}

const BRIEF_CACHE_TTL_MS = 60_000

interface BriefCacheEntry {
  fetchedAtMs: number
  brief: SecurityHeadlineBrief | null
}

const briefCache = new Map<string, BriefCacheEntry>()

function cacheKeyOf(session: Session): string {
  return `${session.gateway}::${session.username || "anon"}::${session.demo ? "demo" : "live"}`
}

export function invalidateSecurityBriefCache(session?: Session | null): void {
  if (!session) {
    briefCache.clear()
    return
  }
  briefCache.delete(cacheKeyOf(session))
}

export function toSecurityNavBadge(
  brief: SecurityHeadlineBrief | null | undefined,
): SecurityNavBadge | null {
  if (!brief) return null
  if (brief.criticalHighCount > 0) {
    return {
      count: brief.criticalHighCount,
      tone: "danger",
      label: `安全中心有 ${brief.criticalHighCount} 项严重/高危风险待处置`,
    }
  }
  if (brief.totalFindings > 0 || brief.failedDefenseCount > 0) {
    const count = brief.totalFindings + brief.failedDefenseCount
    return {
      count,
      tone: "warning",
      label: `安全中心有 ${count} 项告警或防线异常待处理`,
    }
  }
  return null
}

export async function fetchSecurityHeadlineBrief(
  session: Session,
  pluginState: PluginStateResponse | null | undefined,
  signal?: AbortSignal,
  opts?: { force?: boolean },
): Promise<SecurityHeadlineBrief | null> {
  const skills = discoverSecuritySkills(pluginState, [])
  if (skills.length === 0) return null

  const key = cacheKeyOf(session)
  const cached = briefCache.get(key)
  if (!opts?.force && cached && Date.now() - cached.fetchedAtMs < BRIEF_CACHE_TTL_MS) {
    return cached.brief
  }

  try {
    const runsRes = await fetchMonitorRuns(session, { limit: 60 }, signal)
    const runs = runsRes.runs ?? []
    if (signal?.aborted) return null
    const slugSet = new Set(skills.map((s) => s.slug))
    const latestIds = selectLatestRunIdsPerSkill(runs, slugSet, 12)
    const detailResults = await Promise.allSettled(
      latestIds.map((id) => fetchMonitorRunDetail(session, id, signal)),
    )
    if (signal?.aborted) return null
    const runDetails: MonitorRunDetailData[] = []
    for (const r of detailResults) {
      if (r.status === "fulfilled") runDetails.push(r.value)
    }

    const posture = aggregateSecurityPosture({
      skills,
      schedules: [],
      runs,
      runDetails,
    })
    const exec = buildSecurityExecutiveBrief(posture)
    const brief: SecurityHeadlineBrief = {
      level: exec.level,
      headline: exec.headline,
      subline: exec.subline,
      criticalHighCount: exec.criticalHighCount,
      totalFindings: exec.totalFindings,
      failedDefenseCount: exec.failedDefenseCount,
      coverageGapCount: exec.coverageGapCount,
      score: exec.score,
      grade: exec.grade,
      lastCollectedAtMs: exec.lastCollectedAtMs,
      topItems: exec.topUrgent.slice(0, 3).map((f) => ({
        uid: f.uid,
        severity: f.severity,
        title: f.title,
        asset: f.asset,
        businessSystem: f.businessSystem,
        skillName: f.skillName,
        pillar: f.pillar,
        isKeyAsset: f.isKeyAsset,
        externalExposed: f.externalExposed,
        runId: f.runId,
      })),
    }
    briefCache.set(key, { fetchedAtMs: Date.now(), brief })
    return brief
  } catch {
    return null
  }
}
