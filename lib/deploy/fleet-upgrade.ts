import type { Session } from "../core/client.ts"
import { consoleFetch } from "../core/network-error.ts"

export interface FleetReleaseRecord {
  id: string
  version: string
  commit: string
  agent_image: string
  ci_url?: string
  channel: "stable" | "canary" | string
  notes?: string
  created_at: string
  updated_at?: string
  created_by?: string
}

export interface FleetTargetOverride {
  namespace?: string
  workload?: string
  image_mirror_repository?: string
  strategy?: "auto" | "self" | "delegate" | ""
  sync_mirror?: boolean
}

export interface FleetClusterPolicy {
  cluster: string
  delegate_instance?: string
  image_mirror_repository?: string
  sync_mirror: boolean
  target_overrides?: Record<string, FleetTargetOverride>
  updated_at?: string
  updated_by?: string
}

export interface FleetRolloutEvent {
  time: string
  phase: string
  message: string
  category?: string
}

export interface FleetRolloutTargetState {
  cluster: string
  instance: string
  key: string
  wave: number
  strategy: "self" | "delegate" | string
  delegate_instance?: string
  source_image?: string
  effective_image?: string
  sync_mirror?: boolean
  operation_id: string
  phase: string
  previous_version?: string
  previous_commit?: string
  previous_boot_id?: string
  job_name?: string
  job_namespace?: string
  target_namespace?: string
  target_workload?: string
  verified_version?: string
  verified_commit?: string
  verified_boot_id?: string
  category?: string
  error?: string
  rollback_outcome?: string
  started_at?: string
  finished_at?: string
  events?: FleetRolloutEvent[]
}

export interface FleetRolloutSummary {
  total: number
  pending: number
  running: number
  succeeded: number
  failed: number
  rolled_back: number
  cancelled: number
}

export interface FleetRollout {
  id: string
  release_id?: string
  target_version?: string
  target_commit?: string
  source_image?: string
  ci_url?: string
  mode: "preflight" | "apply" | "rollback" | string
  strategy: string
  canary_first: boolean
  batch_size: number
  pause_on_failure: boolean
  wait_for_drain: boolean
  drain_timeout_sec: number
  allow_missing_rollback_baseline?: boolean
  status: "pending" | "running" | "paused" | "succeeded" | "failed" | "cancelled" | string
  pause_reason?: string
  current_wave: number
  total_waves: number
  created_by?: string
  created_by_name?: string
  created_at: string
  updated_at: string
  finished_at?: string
  targets: FleetRolloutTargetState[]
  summary: FleetRolloutSummary
}

export interface FleetVersionMatrixItem {
  cluster: string
  instance: string
  key: string
  status: "online" | "offline" | string
  mode?: string
  pod_namespace?: string
  release_version?: string
  release_commit?: string
  upgrade_audit: boolean
  delegate_upgrade: boolean
  active_ops: number
  queued_ops: number
  busy: boolean
  version_state: "aligned" | "drifted" | "unknown" | "offline" | string
  effective_strategy: "self" | "delegate" | string
  delegate_instance?: string
  effective_mirror_repo?: string
  sync_mirror: boolean
  last_seen?: string
}

export interface FleetVersionSummary {
  total: number
  online: number
  offline: number
  aligned: number
  drifted: number
  unknown: number
  active_rollouts: number
}

export interface FleetUpgradeOverview {
  gateway_version: string
  gateway_commit: string
  latest_release?: FleetReleaseRecord | null
  releases: FleetReleaseRecord[]
  policies: FleetClusterPolicy[]
  agents: FleetVersionMatrixItem[]
  rollouts: FleetRollout[]
  summary: FleetVersionSummary
}

export interface FleetRolloutCreateInput {
  release_id?: string
  target_version?: string
  target_commit?: string
  image?: string
  ci_url?: string
  targets: { cluster: string; instance: string }[]
  mode?: "preflight" | "apply" | "rollback"
  strategy?: "auto" | "self" | "delegate"
  canary_first?: boolean
  batch_size?: number
  pause_on_failure?: boolean
  wait_for_drain?: boolean
  drain_timeout_sec?: number
  allow_missing_rollback_baseline?: boolean
}

export interface FleetDiscoverResult {
  action: string
  outcome: string
  found?: boolean
  namespace?: string
  workload?: string
  current_image?: string
  helm_release?: string
  image_pull_secrets?: string[]
  message?: string
}

export const ROLLOUT_STATUS_LABELS: Record<string, string> = {
  pending: "排队中",
  running: "执行中",
  paused: "已暂停",
  succeeded: "已完成",
  failed: "存在失败",
  cancelled: "已取消",
}

export const TARGET_PHASE_LABELS: Record<string, string> = {
  pending: "待执行",
  draining: "等待排空",
  mirror_sync: "同步内网镜像",
  preflight: "预检中",
  applying: "升级滚动中",
  waiting_reconnect: "等待重连验收",
  verifying: "校验版本中",
  succeeded: "已通过",
  rolled_back: "已自动回滚",
  failed: "失败",
  cancelled: "已取消",
  skipped: "已跳过",
}

export const VERSION_STATE_LABELS: Record<string, string> = {
  aligned: "已对齐",
  drifted: "版本落后/漂移",
  unknown: "未上报版本",
  offline: "离线",
}

export function formatShortCommit(commit?: string): string {
  const c = (commit ?? "").trim()
  if (!c) return "—"
  return c.length > 8 ? c.slice(0, 8) : c
}

export function isRolloutActive(status?: string): boolean {
  return status === "running" || status === "pending"
}

export function selectDriftedOnlineTargetKeys(agents: FleetVersionMatrixItem[]): string[] {
  return agents
    .filter((a) => a.status === "online" && (a.version_state === "drifted" || a.version_state === "unknown"))
    .map((a) => a.key)
}

async function upgradeReq<T>(session: Session, subpath: string, init?: RequestInit): Promise<T> {
  void session
  const res = await consoleFetch(`/api/admin/upgrades${subpath}`, {
    ...init,
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers ?? {}),
    },
  })
  const text = await res.text()
  let parsed: Record<string, unknown> = {}
  try {
    parsed = text ? (JSON.parse(text) as Record<string, unknown>) : {}
  } catch {
    // Plain text error responses from Gateway
  }
  if (!res.ok) {
    const msg =
      (typeof parsed.message === "string" && parsed.message) ||
      (typeof parsed.error === "string" && parsed.error) ||
      text.trim() ||
      `升级控制面请求失败（HTTP ${res.status}）`
    throw new Error(msg)
  }
  return parsed as T
}

export async function fetchFleetUpgradeOverview(session: Session): Promise<FleetUpgradeOverview> {
  if (session.demo) return (await import("../demo/demo.ts")).demoFetchFleetUpgradeOverview()
  return upgradeReq<FleetUpgradeOverview>(session, "/overview")
}

export async function upsertFleetRelease(
  session: Session,
  input: {
    id?: string
    version: string
    commit: string
    agent_image: string
    ci_url?: string
    channel?: string
    notes?: string
  },
): Promise<FleetReleaseRecord> {
  if (session.demo) return (await import("../demo/demo.ts")).demoUpsertFleetRelease(input)
  const res = await upgradeReq<{ release: FleetReleaseRecord }>(session, "/releases", {
    method: "POST",
    body: JSON.stringify(input),
  })
  return res.release
}

export async function deleteFleetRelease(session: Session, idOrVersion: string): Promise<void> {
  if (session.demo) return (await import("../demo/demo.ts")).demoDeleteFleetRelease(idOrVersion)
  await upgradeReq<{ deleted: boolean }>(session, `/releases?id=${encodeURIComponent(idOrVersion)}`, {
    method: "DELETE",
  })
}

export async function upsertFleetClusterPolicy(
  session: Session,
  policy: FleetClusterPolicy,
): Promise<FleetClusterPolicy> {
  if (session.demo) return (await import("../demo/demo.ts")).demoUpsertFleetClusterPolicy(policy)
  const res = await upgradeReq<{ policy: FleetClusterPolicy }>(session, "/policies", {
    method: "PUT",
    body: JSON.stringify(policy),
  })
  return res.policy
}

export async function deleteFleetClusterPolicy(session: Session, cluster: string): Promise<void> {
  if (session.demo) return (await import("../demo/demo.ts")).demoDeleteFleetClusterPolicy(cluster)
  await upgradeReq<{ deleted: boolean }>(session, `/policies?cluster=${encodeURIComponent(cluster)}`, {
    method: "DELETE",
  })
}

export async function createFleetRollout(
  session: Session,
  input: FleetRolloutCreateInput,
): Promise<FleetRollout> {
  if (session.demo) return (await import("../demo/demo.ts")).demoCreateFleetRollout(input)
  const res = await upgradeReq<{ rollout: FleetRollout }>(session, "/rollouts", {
    method: "POST",
    body: JSON.stringify(input),
  })
  return res.rollout
}

export async function resumeFleetRollout(session: Session, id: string): Promise<FleetRollout> {
  if (session.demo) return (await import("../demo/demo.ts")).demoResumeFleetRollout(id)
  const res = await upgradeReq<{ rollout: FleetRollout }>(session, `/rollouts/${encodeURIComponent(id)}/resume`, {
    method: "POST",
  })
  return res.rollout
}

export async function cancelFleetRollout(session: Session, id: string): Promise<FleetRollout> {
  if (session.demo) return (await import("../demo/demo.ts")).demoCancelFleetRollout(id)
  const res = await upgradeReq<{ rollout: FleetRollout }>(session, `/rollouts/${encodeURIComponent(id)}/cancel`, {
    method: "POST",
  })
  return res.rollout
}

export async function rollbackFleetRollout(
  session: Session,
  id: string,
  targets?: { cluster: string; instance: string }[],
): Promise<FleetRollout> {
  if (session.demo) return (await import("../demo/demo.ts")).demoRollbackFleetRollout(id, targets)
  const res = await upgradeReq<{ rollout: FleetRollout }>(session, `/rollouts/${encodeURIComponent(id)}/rollback`, {
    method: "POST",
    body: JSON.stringify(targets ? { targets } : {}),
  })
  return res.rollout
}

export async function discoverFleetTarget(
  session: Session,
  input: { cluster: string; instance: string; delegate_instance?: string; namespace?: string },
): Promise<FleetDiscoverResult> {
  if (session.demo) return (await import("../demo/demo.ts")).demoDiscoverFleetTarget(input)
  const res = await upgradeReq<{ discovery: FleetDiscoverResult }>(session, "/discover", {
    method: "POST",
    body: JSON.stringify(input),
  })
  return res.discovery
}
