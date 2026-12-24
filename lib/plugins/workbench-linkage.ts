import type { MonitorRunItemRecord, MonitorRunRecord, MonitorScheduleRecord } from "../monitor/monitor-engine.ts"
import type { SkillPluginInput } from "./types.ts"

export type PluginInputValueMap = Record<string, string | number | boolean>

export interface BoundScheduleSelection {
  primary: MonitorScheduleRecord | null
  all: MonitorScheduleRecord[]
}

function isSingleSkillSchedule(sched: MonitorScheduleRecord, skillSlug: string): boolean {
  return Array.isArray(sched.skills) && sched.skills.length === 1 && sched.skills[0] === skillSlug
}

function scheduleMatchesTarget(
  sched: MonitorScheduleRecord,
  scopedTarget?: { cluster: string; instance: string } | null,
): boolean {
  if (!scopedTarget) return true
  if (sched.scope_mode === "targets") {
    return (sched.targets ?? []).some(
      (t) => t.cluster === scopedTarget.cluster && t.instance === scopedTarget.instance,
    )
  }
  return true
}

/**
 * Picks the primary monitor schedule linked to a declarative plugin Skill so
 * the workbench form, target selector, refresh button, and schedule actions stay
 * synchronized with existing automation instead of creating duplicates.
 */
export function selectBoundPluginSchedule(
  schedules: readonly MonitorScheduleRecord[],
  skillSlug: string,
  scopedTarget?: { cluster: string; instance: string } | null,
): BoundScheduleSelection {
  const matching = schedules.filter(
    (s) => Array.isArray(s.skills) && s.skills.includes(skillSlug),
  )
  if (matching.length === 0) {
    return { primary: null, all: [] }
  }
  const scored = [...matching].sort((a, b) => {
    const score = (s: MonitorScheduleRecord): number => {
      let pts = 0
      if (isSingleSkillSchedule(s, skillSlug)) pts += 8
      if (s.enabled) pts += 4
      if (scheduleMatchesTarget(s, scopedTarget)) pts += 2
      if (s.inputs && Object.keys(s.inputs).length > 0) pts += 1
      return pts
    }
    const diff = score(b) - score(a)
    if (diff !== 0) return diff
    return (b.last_run_at_ms ?? 0) - (a.last_run_at_ms ?? 0)
  })
  return { primary: scored[0] ?? null, all: scored }
}

function coerceInputValue(
  spec: SkillPluginInput,
  raw: unknown,
): string | number | boolean | undefined {
  if (raw === undefined || raw === null || raw === "") return undefined
  if (spec.type === "boolean") {
    if (typeof raw === "boolean") return raw
    const s = String(raw).trim().toLowerCase()
    if (s === "true" || s === "1" || s === "yes") return true
    if (s === "false" || s === "0" || s === "no") return false
    return undefined
  }
  if (spec.type === "number") {
    const n = typeof raw === "number" ? raw : Number(raw)
    return Number.isFinite(n) ? n : undefined
  }
  const str = String(raw).trim()
  if (!str) return undefined
  if (spec.type === "select" && spec.options && !spec.options.some((opt) => opt.value === str)) {
    return undefined
  }
  return str
}

function extractEvidenceInputs(item?: MonitorRunItemRecord | null): Record<string, unknown> {
  if (!item) return {}
  const ev = item.evidence
  if (ev && typeof ev === "object" && !Array.isArray(ev)) {
    const evInputs = (ev as Record<string, unknown>).inputs
    if (evInputs && typeof evInputs === "object" && !Array.isArray(evInputs)) {
      return evInputs as Record<string, unknown>
    }
  }
  const aj = item.artifact_json
  if (aj && typeof aj === "object" && !Array.isArray(aj)) {
    const applied = (aj as Record<string, unknown>).applied_inputs
    if (applied && typeof applied === "object" && !Array.isArray(applied)) {
      return applied as Record<string, unknown>
    }
  }
  return {}
}

/**
 * Hydrates declared plugin inputs in strict precedence order:
 * 1) bound schedule inputs, 2) latest run evidence inputs, 3) manifest default.
 */
export function hydratePluginInputs(
  specs: readonly SkillPluginInput[] | undefined,
  opts: {
    schedule?: MonitorScheduleRecord | null
    latestItem?: MonitorRunItemRecord | null
  } = {},
): PluginInputValueMap {
  const out: PluginInputValueMap = {}
  const schedInputs = opts.schedule?.inputs ?? {}
  const evInputs = extractEvidenceInputs(opts.latestItem)
  for (const spec of specs ?? []) {
    const fromSchedule = coerceInputValue(spec, schedInputs[spec.key])
    if (fromSchedule !== undefined) {
      out[spec.key] = fromSchedule
      continue
    }
    const fromEvidence = coerceInputValue(spec, evInputs[spec.key])
    if (fromEvidence !== undefined) {
      out[spec.key] = fromEvidence
      continue
    }
    if (spec.default !== undefined) {
      out[spec.key] = spec.default
    } else if (spec.type === "boolean") {
      out[spec.key] = false
    } else {
      out[spec.key] = ""
    }
  }
  return out
}

/**
 * Resolves the initial target selector value from a bound schedule so single-target
 * appliance plugins (e.g. prod/edge-gw) pre-select their configured target.
 */
export function resolveBoundTargetScope(
  schedule: MonitorScheduleRecord | null,
  onlineTargetKeys: readonly string[],
): string | null {
  if (!schedule) return null
  if (schedule.scope_mode === "targets" && schedule.targets?.length === 1) {
    const key = `${schedule.targets[0].cluster}/${schedule.targets[0].instance}`
    if (onlineTargetKeys.includes(key)) return key
  }
  return null
}

/**
 * Determines whether a manual refresh / parameter run should execute through the
 * linked schedule (preserving ssh_machines / tags / machine_ids / targets).
 */
export function shouldExecuteViaBoundSchedule(opts: {
  schedule: MonitorScheduleRecord | null
  skillSlug: string
  scopedTarget?: { cluster: string; instance: string } | null
  targetScope: string
}): boolean {
  const { schedule, skillSlug, scopedTarget, targetScope } = opts
  if (!schedule || !isSingleSkillSchedule(schedule, skillSlug)) return false
  if (scopedTarget) {
    if (schedule.scope_mode === "targets" && schedule.targets?.length === 1) {
      return (
        schedule.targets[0].cluster === scopedTarget.cluster &&
        schedule.targets[0].instance === scopedTarget.instance
      )
    }
    return false
  }
  if (schedule.scope_mode === "ssh_machines" || schedule.scope_mode === "tags") {
    return true
  }
  if (schedule.scope_mode === "all_online") {
    return targetScope === "all_online"
  }
  if (schedule.scope_mode === "targets" && schedule.targets?.length === 1) {
    const boundKey = `${schedule.targets[0].cluster}/${schedule.targets[0].instance}`
    return targetScope === boundKey || targetScope === "all_online"
  }
  return false
}

export function formatScheduleScopeSummary(sched: MonitorScheduleRecord): string {
  if (sched.scope_mode === "ssh_machines") {
    const count = sched.machine_ids?.length ?? 0
    return count > 0 ? `受管 SSH 主机 (${count} 台)` : "受管 SSH 主机"
  }
  if (sched.scope_mode === "targets") {
    const list = sched.targets ?? []
    if (list.length === 1) return `${list[0].cluster}/${list[0].instance}`
    if (list.length > 1) return `指定目标 (${list.length} 个)`
    return "指定目标"
  }
  if (sched.scope_mode === "tags") {
    const tags = sched.tags ?? []
    return tags.length > 0 ? `标签 ${tags.join(", ")}` : "按标签筛选"
  }
  return "全部在线节点"
}

const EXECUTION_FAILURE_REASONS = new Set([
  "skill_sync_failed",
  "skill_execution_failed",
  "command_failed",
  "prompt_failed",
  "ssh_skill_script_failed",
  "target_offline",
  "skill_target_not_bound",
])

/**
 * Returns true when a run item represents an execution/transport failure rather
 * than a completed inspection with business-level critical findings.
 */
export function isExecutionFailureItem(item?: MonitorRunItemRecord | null): boolean {
  if (!item) return false
  if (item.status === "error" || item.status === "offline") return true
  if (item.reason && EXECUTION_FAILURE_REASONS.has(item.reason)) return true
  return false
}

export function isRunUsableForFallback(run?: MonitorRunRecord | null): boolean {
  if (!run) return false
  return run.status !== "failed" && run.status !== "error" && run.status !== "running"
}

/**
 * Extracts a concise, human-readable failure reason from an execution-failed item
 * so Tab 1 (实时工作台) immediately explains what went wrong instead of showing
 * raw missing-metric placeholders.
 */
export function extractItemFailureMessage(
  item?: MonitorRunItemRecord | null,
  run?: MonitorRunRecord | null,
): string {
  if (!item) return run?.summary || "本次插件采集执行失败"
  const badCheck = (item.checks ?? []).find(
    (c) => c.status === "critical" || c.status === "error" || c.status === "warning",
  )
  if (badCheck) {
    const head = badCheck.name ? `${badCheck.name}：` : ""
    const detail = badCheck.detail || badCheck.value || ""
    if (detail) return `${head}${detail}`
  }
  if (item.artifact_markdown) {
    const firstContentLine = item.artifact_markdown
      .split("\n")
      .map((l) => l.trim())
      .find((l) => l && !l.startsWith("#") && !l.startsWith("```"))
    if (firstContentLine) return firstContentLine
  }
  if (item.reason) return `执行失败（${item.reason}）`
  return run?.summary || "本次插件采集执行失败"
}
