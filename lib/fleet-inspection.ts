import { resolveFleetInspectionSkills } from "./agent-monitor.ts"
import type { Session, Target } from "./client.ts"
import { triggerMonitorRun, type MonitorRunRecord } from "./monitor-engine.ts"
import { fetchPlatformSkills, type PlatformSkillRecord } from "./skills-registry.ts"

export interface FleetHealthInspectionResult {
  run: MonitorRunRecord
  skills: string[]
  fetchedSkills: PlatformSkillRecord[]
}

/** Runs fleet-wide Skill-First health inspection across online targets or an optional cluster subset. */
export async function runFleetHealthInspection(
  session: Session,
  targets: Target[],
  options: {
    cachedSkills?: PlatformSkillRecord[]
    clusterFilter?: string
    emptySkillsMessage?: string
  } = {},
): Promise<FleetHealthInspectionResult> {
  const onlineTargets = targets.filter((t) => t.status !== "offline")
  let activeSkills = options.cachedSkills ?? []
  if (activeSkills.length === 0) {
    try {
      const fetched = await fetchPlatformSkills(session, {})
      activeSkills = fetched.skills || []
    } catch {
      // Fall back to default core skill slugs inside resolveFleetInspectionSkills.
    }
  }
  const fleetSkills = resolveFleetInspectionSkills(onlineTargets, activeSkills)
  if (fleetSkills.length === 0) {
    throw new Error(
      options.emptySkillsMessage ?? "当前没有已启用的系统巡检技能，请先在「插件配置 → 技能包 (Skills)」启用。",
    )
  }
  const res = await triggerMonitorRun(session, {
    scope_mode: options.clusterFilter ? "targets" : "all_online",
    targets: options.clusterFilter
      ? onlineTargets.map((t) => ({ cluster: t.cluster, instance: t.instance }))
      : undefined,
    skills: fleetSkills,
  })
  return {
    run: res.run,
    skills: fleetSkills,
    fetchedSkills: activeSkills,
  }
}
