import type { Session } from "./client.ts"
import { consoleFetch } from "./network-error.ts"

export interface AlertSilenceRecord {
  id: string
  cluster?: string
  instance?: string
  schedule_id?: string
  asset_id?: string
  reason: string
  freeze_changes?: boolean
  created_by: string
  created_at_ms: number
  ends_at_ms: number
}

export interface AlertAckRecord {
  alert_key: string
  note?: string
  acked_by: string
  acked_at_ms: number
  expires_at_ms: number
}

export interface AlertGovernanceSnapshot {
  silences: AlertSilenceRecord[]
  acks: AlertAckRecord[]
  now_ms: number
}

export interface AlertSilenceScope {
  cluster?: string
  instance?: string
  schedule_id?: string
  asset_id?: string
}

export const SILENCE_DURATION_PRESETS: { value: number; label: string }[] = [
  { value: 30, label: "30 分钟" },
  { value: 120, label: "2 小时" },
  { value: 480, label: "8 小时" },
  { value: 1440, label: "24 小时" },
]

export function matchAlertSilence(
  silences: AlertSilenceRecord[],
  scope: AlertSilenceScope,
  nowMs: number = Date.now(),
): AlertSilenceRecord | undefined {
  for (const s of silences) {
    if (s.ends_at_ms <= nowMs) continue
    if (s.cluster && s.cluster !== (scope.cluster || "")) continue
    if (s.instance && s.instance !== (scope.instance || "")) continue
    if (s.schedule_id && s.schedule_id !== (scope.schedule_id || "")) continue
    if (s.asset_id && s.asset_id !== (scope.asset_id || "")) continue
    return s
  }
  return undefined
}

export function findAlertAck(
  acks: AlertAckRecord[],
  alertKey: string,
  nowMs: number = Date.now(),
): AlertAckRecord | undefined {
  if (!alertKey) return undefined
  return acks.find((a) => a.alert_key === alertKey && a.expires_at_ms > nowMs)
}

export function formatSilenceScope(rec: AlertSilenceRecord): string {
  const parts: string[] = []
  if (rec.cluster && rec.instance) {
    parts.push(`${rec.cluster}/${rec.instance}`)
  } else if (rec.cluster) {
    parts.push(`集群 ${rec.cluster}`)
  } else if (rec.instance) {
    parts.push(`实例 ${rec.instance}`)
  }
  if (rec.schedule_id) {
    parts.push(`计划 ${rec.schedule_id}`)
  }
  if (rec.asset_id) {
    parts.push(`资产 ${rec.asset_id}`)
  }
  return parts.length > 0 ? parts.join(" · ") : "全局维护窗口"
}

export function formatSilenceRemaining(endsAtMs: number, nowMs: number = Date.now()): string {
  const diffMin = Math.ceil((endsAtMs - nowMs) / 60000)
  if (diffMin <= 0) return "已到期"
  if (diffMin < 60) return `剩余 ${diffMin} 分钟`
  const hours = Math.floor(diffMin / 60)
  const mins = diffMin % 60
  if (hours < 24) {
    return mins > 0 ? `剩余 ${hours} 小时 ${mins} 分` : `剩余 ${hours} 小时`
  }
  const days = Math.floor(hours / 24)
  const remHours = hours % 24
  return remHours > 0 ? `剩余 ${days} 天 ${remHours} 小时` : `剩余 ${days} 天`
}

export function parseTargetKeyScope(targetKey?: string): { cluster?: string; instance?: string } {
  if (!targetKey) return {}
  const idx = targetKey.indexOf("/")
  if (idx <= 0) return { cluster: targetKey }
  return {
    cluster: targetKey.slice(0, idx),
    instance: targetKey.slice(idx + 1),
  }
}

async function governanceRequest<T>(session: Session, body?: object, signal?: AbortSignal): Promise<T> {
  if (session.demo) {
    const empty: AlertGovernanceSnapshot = { silences: [], acks: [], now_ms: Date.now() }
    return (body ? { snapshot: empty } : empty) as T
  }
  const res = await consoleFetch("/api/monitor/alert-governance", {
    method: body ? "POST" : "GET",
    cache: "no-store",
    signal,
    ...(body ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    throw new Error(data.message || data.error || `告警治理接口返回 HTTP ${res.status}`)
  }
  return data as T
}

export function fetchAlertGovernance(session: Session, signal?: AbortSignal): Promise<AlertGovernanceSnapshot> {
  return governanceRequest<AlertGovernanceSnapshot>(session, undefined, signal)
}

export async function createAlertSilence(
  session: Session,
  payload: AlertSilenceScope & { reason: string; duration_mins: number; freeze_changes?: boolean },
): Promise<AlertGovernanceSnapshot> {
  const res = await governanceRequest<{ snapshot: AlertGovernanceSnapshot }>(session, {
    action: "create_silence",
    ...payload,
  })
  return res.snapshot
}

export async function deleteAlertSilence(session: Session, id: string): Promise<AlertGovernanceSnapshot> {
  const res = await governanceRequest<{ snapshot: AlertGovernanceSnapshot }>(session, {
    action: "delete_silence",
    id,
  })
  return res.snapshot
}

export async function acknowledgeAlert(
  session: Session,
  alertKey: string,
  note?: string,
  durationMins = 1440,
): Promise<AlertGovernanceSnapshot> {
  const res = await governanceRequest<{ snapshot: AlertGovernanceSnapshot }>(session, {
    action: "ack_alert",
    alert_key: alertKey,
    note: note || "",
    duration_mins: durationMins,
  })
  return res.snapshot
}

export async function unacknowledgeAlert(session: Session, alertKey: string): Promise<AlertGovernanceSnapshot> {
  const res = await governanceRequest<{ snapshot: AlertGovernanceSnapshot }>(session, {
    action: "unack_alert",
    alert_key: alertKey,
  })
  return res.snapshot
}
