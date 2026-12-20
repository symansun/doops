import { sessionIsAdmin, type Session } from "./client.ts"
import { consoleFetch } from "./network-error.ts"

export type PlatformMonitorRange = "1h" | "24h" | "7d" | "30d"

export const PLATFORM_MONITOR_RANGES: { value: PlatformMonitorRange; label: string }[] = [
  { value: "1h", label: "近 1 小时" },
  { value: "24h", label: "近 24 小时" },
  { value: "7d", label: "近 7 天" },
  { value: "30d", label: "近 30 天" },
]

export interface PlatformClusterOption {
  name: string
  online: number
  total: number
}

export interface PlatformVersionCount {
  release_commit: string
  release_version?: string
  count: number
}

export interface PlatformAgentSummary {
  online: number
  active: number
  busy: number
  recent_offline: number
  history: number
  archived: number
  offline_total?: number
  enrolled_online: number
  unenrolled_online: number
  flapping_agents: number
  gateway_release_version?: string
  gateway_release_commit?: string
  drifted_online?: number
  active_ops: number
  queued_ops: number
  active_sessions: number
  resource_locks: number
  versions: PlatformVersionCount[]
}

export type PlatformAgentActivity = "online" | "recent_offline" | "history" | "archived"

export interface PlatformMonitorAgent {
  cluster: string
  instance: string
  key: string
  activity: PlatformAgentActivity
  status: string
  busy: boolean
  busy_reason?: string
  enrolled: boolean
  release_version?: string
  release_commit?: string
  version_drifted?: boolean
  remote?: string
  connected_at?: string
  last_seen?: string
  heartbeat_age_ms?: number
  active_ops: number
  queued_ops: number
  sessions: string[]
  resources: string[]
  window_connects: number
  window_disconnects: number
  window_calls: number
  window_failed: number
  window_bytes_in: number
  window_bytes_out: number
  window_tokens: number
}

export interface PlatformConnectionEvent {
  id: number
  cluster: string
  instance: string
  key: string
  generation: number
  event: "online" | "offline" | string
  release_commit?: string
  remote?: string
  enrolled: boolean
  occurred_at: string
}

export interface PlatformLoadBucket {
  start_ms: number
  end_ms: number
  samples: number
  max_online_agents: number
  max_busy_agents: number
  max_active_ops: number
  max_queued_ops: number
  max_active_sessions: number
}

export interface PlatformUsageSummary {
  total: number
  running: number
  success: number
  failed: number
  outcome_unknown: number
  avg_duration_ms: number
  bytes_in: number
  bytes_out: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  active_users: number
  active_targets: number
  active_models: number
}

export interface PlatformUsageBucket {
  start_ms: number
  end_ms: number
  total: number
  success: number
  failed: number
  bytes_in: number
  bytes_out: number
  total_tokens: number
}

export interface PlatformActionUsage {
  action: string
  total: number
  success: number
  failed: number
  running: number
  avg_duration_ms: number
  bytes_in: number
  bytes_out: number
  total_tokens: number
}

export interface PlatformModelUsage {
  model: string
  total: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
}

export interface PlatformTargetUsage {
  cluster: string
  instance: string
  key: string
  online: boolean
  status: string
  total: number
  success: number
  failed: number
  outcome_unknown: number
  running: number
  avg_duration_ms: number
  bytes_in: number
  bytes_out: number
  total_tokens: number
  last_used_at?: string
}

export interface PlatformUserUsage {
  user_id: string
  user_name: string
  is_admin: boolean
  total: number
  success: number
  failed: number
  active_targets: number
  token_count: number
  bytes_in: number
  bytes_out: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  last_active_at?: string
}

export interface PlatformAuditItem {
  id: number
  user_id?: string
  user_name?: string
  cluster?: string
  instance?: string
  action: string
  session?: string
  command_summary?: string
  status: string
  error?: string
  correlation_id?: string
  model?: string
  total_tokens?: number
  bytes_in: number
  bytes_out: number
  started_at: string
  ended_at?: string
  duration_ms?: number
}

export interface PlatformDetachedTaskItem {
  audit_id: number
  operation_id: string
  user_id?: string
  user_name?: string
  is_own?: boolean
  cluster: string
  instance: string
  session: string
  command_summary: string
  status: string
  started_at: string
  finished_at?: string
  task_id?: string
  cancel_requested: boolean
}

export interface PlatformMonitorData {
  scope: "global" | "self"
  range: PlatformMonitorRange
  cluster?: string
  from_ms: number
  to_ms: number
  clusters: PlatformClusterOption[]
  agent_summary: PlatformAgentSummary
  agents: PlatformMonitorAgent[]
  connection_events: PlatformConnectionEvent[]
  load_trend: PlatformLoadBucket[]
  usage_summary: PlatformUsageSummary
  trend: PlatformUsageBucket[]
  by_action: PlatformActionUsage[]
  by_model: PlatformModelUsage[]
  by_target: PlatformTargetUsage[]
  by_user: PlatformUserUsage[]
  running_ops: PlatformAuditItem[]
  detached_tasks: PlatformDetachedTaskItem[]
  recent_issues: PlatformAuditItem[]
}

export type AgentVisibilityScope = "active" | "with_history" | "all"
export type AgentQuickFilter = "all" | "drifted" | "offline"

export interface VersionConsistencyOptions {
  gatewayReleaseCommit?: string
  gatewayReleaseVersion?: string
  driftedOnline?: number
}

export interface VersionConsistencySummary {
  consistent: boolean
  hasUnreported: boolean
  headline: string
  baselineCommit?: string
  driftedOnline: number
}

export interface FilterPlatformAgentsOptions {
  quickFilter?: AgentQuickFilter
  summary?: Pick<PlatformAgentSummary, "versions" | "gateway_release_commit"> | null
}

export interface AdmissionSnapshot {
  limit: number
  inUse: number
  available: number
  holders: number
  queues: number
  raw: string
}

const ACTION_LABELS: Record<string, string> = {
  ask: "AI 助手",
  agent_prompt: "AI 助手",
  exec: "终端命令",
  shell: "终端命令",
  read: "文件读取",
  file_read: "文件读取",
  write: "文件写入",
  file_write: "文件写入",
  push: "工作区上传",
  pull: "工作区拉取",
  info: "节点信息",
  node_info: "节点信息",
  check: "部署核查",
  check_deployment: "部署核查",
  clean: "工作区清理",
  clean_workspace: "工作区清理",
  proxy: "HTTP 代理",
  "agent:upgrade": "Agent 升级",
  "audit:purge": "审计清理",
  "targets:list": "目标查询",
  "credential:create": "创建凭据",
  "credential:metadata": "凭据元数据",
  "credential:grant": "凭据授权",
  "credential:use": "使用凭据",
  "credential:verify": "验证凭据",
  "credential:rotate": "轮换凭据",
  "credential:revoke": "吊销凭据",
  "credential:audit": "凭据审计",
  "inventory:asset:assign": "资产范围分配",
  "monitor:run": "策略巡检采集",
  "monitor:schedule:create": "新建定时巡检",
  "monitor:schedule:update": "更新定时巡检",
  "monitor:schedule:toggle": "启停定时巡检",
  "monitor:schedule:delete": "删除定时巡检",
  "asset_monitor:collect": "监控隧道采集",
  "asset_monitor:ingest": "监控指标上报",
  "asset_monitor:rule": "监控告警规则",
  admin: "平台管理",
  "edge:admin": "边缘路由管理",
  "edge:view": "边缘路由查看",
}

const STATUS_META: Record<string, { label: string; variant: "success" | "warning" | "danger" | "primary" | "default" | "outline" }> = {
  success: { label: "成功", variant: "success" },
  running: { label: "执行中", variant: "warning" },
  executing: { label: "执行中", variant: "warning" },
  accepted: { label: "已受理", variant: "warning" },
  observing: { label: "观测中", variant: "warning" },
  outcome_unknown: { label: "结果未知", variant: "warning" },
  canceled: { label: "已取消", variant: "default" },
  busy: { label: "目标忙碌", variant: "warning" },
  offline: { label: "目标离线", variant: "warning" },
  rate_limited: { label: "触发限流", variant: "warning" },
  forbidden: { label: "权限拒绝", variant: "danger" },
  blocked: { label: "安全阻断", variant: "danger" },
  error: { label: "执行失败", variant: "danger" },
  failed: { label: "执行失败", variant: "danger" },
  timeout: { label: "执行超时", variant: "danger" },
}

export interface AgentConnectionChurn {
  severity: "none" | "info" | "warning"
  label: string
  detail: string
}

export interface PlatformAuditItemDescription {
  headline: string
  reason: string
  technicalDetail: string
  isUpgradeAdmission: boolean
  categoryLabel: string
  reasonShort: string
}

export function formatVersionLabel(commit?: string | null, version?: string | null): string {
  const cleanVer = (version || "").trim()
  const cleanCommit = (commit || "").trim()
  const shortCommit = cleanCommit ? cleanCommit.slice(0, 8) : ""
  const hasRealVer = Boolean(cleanVer && cleanVer.toLowerCase() !== "dev" && cleanVer.toLowerCase() !== "unknown")
  if (hasRealVer && shortCommit) return `${cleanVer} (${shortCommit})`
  if (hasRealVer) return cleanVer
  if (shortCommit) return shortCommit
  return "未上报版本"
}

/**
 * Separates low-frequency reconnects (normal rolling upgrades / Gateway restarts)
 * from genuine tunnel flapping so operators are not alarmed by 1 normal restart.
 */
export function classifyAgentConnectionChurn(
  agent: Pick<PlatformMonitorAgent, "window_connects" | "window_disconnects">,
): AgentConnectionChurn {
  const connects = Number.isFinite(agent.window_connects) ? Math.max(0, agent.window_connects) : 0
  const disconnects = Number.isFinite(agent.window_disconnects) ? Math.max(0, agent.window_disconnects) : 0
  if (disconnects >= 2 || connects >= 5) {
    return {
      severity: "warning",
      label: disconnects > 0 ? `频繁闪断 (${connects}连/${disconnects}断)` : `频繁重连 (${connects}次)`,
      detail: `所选时窗内重连 ${connects} 次、断开 ${disconnects} 次，可能存在网络抖动、Pod 反复重启或隧道异常。`,
    }
  }
  if (connects >= 2 || (connects >= 1 && disconnects >= 1)) {
    return {
      severity: "info",
      label: disconnects > 0 ? `重连 ${connects} / 断 ${disconnects}` : `重连 ${connects} 次`,
      detail: `所选时窗内重连 ${connects} 次、断开 ${disconnects} 次（低频重连常见于正常版本升级或控制面重启）。`,
    }
  }
  return { severity: "none", label: "", detail: "" }
}

const UPGRADE_PHASE_LABELS: Record<string, string> = {
  preflight: "升级预检",
  apply: "执行升级",
  rollback: "升级回滚",
  verify: "升级验收",
  observe: "观察升级进度",
}

function parseKVSummary(raw: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const part of raw.trim().split(/\s+/)) {
    const eq = part.indexOf("=")
    if (eq <= 0) continue
    out[part.slice(0, eq)] = part.slice(eq + 1)
  }
  return out
}

function humanizeAuditError(errorText?: string, status?: string): { full: string; short: string } {
  const raw = (errorText || "").trim()
  const lower = raw.toLowerCase()
  if (!raw) {
    if (status === "outcome_unknown") {
      return {
        full: "终态回执丢失（网络或隧道中断），请先核对目标实际状态再决定是否重试。",
        short: "结果未知",
      }
    }
    if (status === "accepted") {
      return {
        full: "已提交异步受理回执（非实时失败，实际执行状态请查看「自动化升级中心」或「审计回执」）。",
        short: "异步已受理",
      }
    }
    return { full: "", short: "" }
  }
  if (lower === "tool returned an error") {
    return {
      full: "目标工具执行失败（旧记录未透传具体原因，常见于 SSH 不可达、鉴权失败或命令非零退出；请点击「审计回执」核查）。",
      short: "目标工具执行失败",
    }
  }
  if (lower.includes("ssh_host_key_mismatch") || lower.includes("host key")) {
    return { full: "SSH 主机指纹不匹配（可能主机重装或密钥变更），请核验 known_hosts。", short: "SSH 主机指纹不匹配" }
  }
  if (lower.includes("ssh_auth_failed") || lower === "auth_failed" || lower.includes("unable to authenticate") || lower.includes("permission denied")) {
    return { full: "SSH 鉴权失败，请检查受管凭据用户名/口令/密钥及主机授权。", short: "SSH 鉴权失败" }
  }
  if (lower.includes("ssh_connection_refused") || lower.includes("connection refused")) {
    return { full: "SSH 端口连接被拒绝，请检查目标主机 sshd 服务与端口配置。", short: "SSH 连接被拒" }
  }
  if (lower.includes("ssh_no_route") || lower.includes("no route to host") || lower.includes("network is unreachable")) {
    return { full: "网络不可达（无路由到目标主机），请检查网络路由与防火墙策略。", short: "网络不可达" }
  }
  if (lower.includes("ssh_connect_timeout") || lower.includes("operation_timeout") || lower.includes("timed out") || lower.includes("i/o timeout")) {
    return { full: "连接或执行超时，请检查网络连通性、防火墙或目标节点负载。", short: "连接/执行超时" }
  }
  if (lower.includes("ssh_connection_reset") || lower.includes("connection reset")) {
    return { full: "SSH 连接被对端重置，可能被防火墙拦截或并发连接受限。", short: "SSH 连接重置" }
  }
  if (lower.includes("ssh_unreachable") || lower.includes("dial tcp")) {
    return { full: "目标 SSH 不可达，请检查主机地址、端口与网络策略。", short: "SSH 不可达" }
  }
  const exitMatch = raw.match(/ssh_(command|connect)_failed\s*\(exit=(\d+)\)/i)
  if (exitMatch) {
    const kind = exitMatch[1].toLowerCase() === "connect" ? "SSH 连接失败" : "远端 SSH 命令失败"
    return { full: `${kind}（退出码 ${exitMatch[2]}），请点击「审计回执」查看详情。`, short: `${kind} (exit=${exitMatch[2]})` }
  }
  if (lower === "ssh_connect_failed") {
    return { full: "SSH 连接建立失败，请检查网络与目标主机状态。", short: "SSH 连接失败" }
  }
  if (lower === "ssh_tool_error") {
    return { full: "内部 SSH 调用失败，请点击「审计回执」查看详情。", short: "SSH 调用失败" }
  }
  if (lower === "operation_canceled") {
    return { full: "操作已被取消。", short: "操作已取消" }
  }
  if (lower.includes("target busy") || lower.includes("target_busy")) {
    return { full: "目标节点正被其他独占操作占用，请稍后重试。", short: "目标忙碌占用" }
  }
  if (lower.includes("outcome_unknown") || status === "outcome_unknown") {
    return { full: `终态回执丢失，请先核对目标实际状态再重试（原始原因：${raw}）。`, short: "结果未知" }
  }
  return { full: raw, short: raw.length > 40 ? `${raw.slice(0, 40)}…` : raw }
}

/**
 * Translates raw audit action/command/error records into plain-Chinese headlines
 * and reasons while preserving the full original diagnostic text verbatim.
 */
export function describePlatformAuditItem(item: PlatformAuditItem): PlatformAuditItemDescription {
  const cmd = (item.command_summary || "").trim()
  const err = (item.error || "").trim()
  const technicalParts: string[] = []
  if (cmd) technicalParts.push(cmd)
  if (err && err !== cmd) technicalParts.push(`error=${err}`)
  const technicalDetail = technicalParts.join(" · ") || item.action || ""

  const errInfo = humanizeAuditError(err, item.status)

  if (item.action === "agent:upgrade" || cmd.startsWith("doops_agent_upgrade")) {
    const kv = parseKVSummary(cmd)
    const phaseLabel = UPGRADE_PHASE_LABELS[kv.phase || ""] || "升级操作"
    const bits = [kv.release ? `实例 ${kv.release}` : "", kv.expected_release_commit ? `目标 ${kv.expected_release_commit.slice(0, 8)}` : ""].filter(Boolean)
    return {
      headline: bits.length > 0 ? `Agent ${phaseLabel}（${bits.join(" · ")}）` : `Agent ${phaseLabel}`,
      reason: errInfo.full,
      reasonShort: errInfo.short || phaseLabel,
      technicalDetail,
      isUpgradeAdmission: item.status === "accepted",
      categoryLabel: `Agent ${phaseLabel}`,
    }
  }

  if (cmd.startsWith("internal doops_ssh")) {
    const kv = parseKVSummary(cmd)
    const isMonitorSSH = Boolean(item.session && item.session.startsWith("ssh-mon-"))
    const base = isMonitorSSH ? "SSH 主机巡检" : "内部 SSH 调用"
    const hostSuffix = kv.host ? ` · ${kv.host}` : "（旧记录未含主机）"
    return {
      headline: `${base}${hostSuffix}`,
      reason: errInfo.full,
      reasonShort: errInfo.short || "SSH 失败",
      technicalDetail,
      isUpgradeAdmission: false,
      categoryLabel: base,
    }
  }

  const actionLabel = formatActionLabel(item.action)
  return {
    headline: actionLabel,
    reason: errInfo.full || (cmd ? "" : "无附加错误信息"),
    reasonShort: errInfo.short || actionLabel,
    technicalDetail,
    isUpgradeAdmission: false,
    categoryLabel: actionLabel,
  }
}

/**
 * Produces a concise plain-Chinese overview of recent issues without dropping any row.
 */
export function summarizePlatformIssues(issues: PlatformAuditItem[], totalWindowFailed?: number): string {
  if (!issues.length) return ""
  const groups = new Map<string, { label: string; count: number; targets: Set<string> }>()
  for (const item of issues) {
    const desc = describePlatformAuditItem(item)
    const label = `${desc.categoryLabel} · ${desc.reasonShort || describeAuditStatus(item.status).label}`
    const g = groups.get(label) || { label, count: 0, targets: new Set<string>() }
    g.count++
    if (item.cluster && item.instance) g.targets.add(`${item.cluster}/${item.instance}`)
    groups.set(label, g)
  }
  const top = [...groups.values()].sort((a, b) => b.count - a.count)
  const parts = top.slice(0, 2).map((g) => {
    const targetList = [...g.targets]
    const targetHint =
      targetList.length === 1 ? `（${targetList[0]}）` : targetList.length > 1 ? `（${targetList.length} 个目标）` : ""
    return `${g.label} ${g.count} 条${targetHint}`
  })
  const extra = top.length > 2 ? `，另有 ${top.length - 2} 类异常` : ""
  const windowHint =
    typeof totalWindowFailed === "number" && totalWindowFailed > issues.length
      ? `（展示最近 ${issues.length} 条，时窗累计失败 ${totalWindowFailed} 次）`
      : ""
  return `异常摘要${windowHint}：${parts.join("；")}${extra}`
}

export function formatActionLabel(action: string): string {
  const normalized = action.replace(/^doops_/, "")
  return ACTION_LABELS[normalized] || ACTION_LABELS[action] || action || "未分类"
}

export function describeAuditStatus(status: string): { label: string; variant: "success" | "warning" | "danger" | "primary" | "default" | "outline" } {
  return STATUS_META[status] || { label: status || "未知", variant: "default" }
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B"
  const units = ["B", "KiB", "MiB", "GiB", "TiB"]
  let value = bytes
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  const digits = index === 0 ? 0 : value >= 100 ? 0 : value >= 10 ? 1 : 2
  return `${value.toFixed(digits)} ${units[index]}`
}

export function formatTokens(tokens?: number | null): string {
  if (tokens === undefined || tokens === null || !Number.isFinite(tokens) || tokens <= 0) return "0"
  if (tokens < 1000) return String(Math.round(tokens))
  if (tokens < 1_000_000) {
    const k = tokens / 1000
    return `${k.toFixed(k >= 100 ? 0 : k >= 10 ? 1 : 2)}K`
  }
  const m = tokens / 1_000_000
  return `${m.toFixed(m >= 100 ? 0 : m >= 10 ? 1 : 2)}M`
}

export function formatDurationMs(ms?: number | null): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms) || ms < 0) return "—"
  if (ms < 1000) return `${Math.round(ms)} ms`
  const sec = ms / 1000
  if (sec < 60) return `${sec.toFixed(sec >= 10 ? 1 : 2)} s`
  const min = Math.floor(sec / 60)
  const remSec = Math.round(sec % 60)
  if (min < 60) return remSec > 0 ? `${min}m ${remSec}s` : `${min}m`
  const hr = Math.floor(min / 60)
  const remMin = min % 60
  return remMin > 0 ? `${hr}h ${remMin}m` : `${hr}h`
}

export function formatSuccessRate(summary: Pick<PlatformUsageSummary, "success" | "failed">): string {
  const completed = summary.success + summary.failed
  if (completed <= 0) return "—"
  return `${((summary.success / completed) * 100).toFixed(1)}%`
}

const RELEASE_COMMIT_RE = /^[0-9a-f]{40}$/

export function isValidReleaseCommit(value?: string | null): boolean {
  return Boolean(value && RELEASE_COMMIT_RE.test(value.trim()))
}

export function resolveOfflineTotal(
  summary?: Pick<PlatformAgentSummary, "recent_offline" | "history" | "offline_total"> | null,
): number {
  if (!summary) return 0
  if (typeof summary.offline_total === "number" && Number.isFinite(summary.offline_total) && summary.offline_total >= 0) {
    return summary.offline_total
  }
  return Math.max(0, (summary.recent_offline || 0) + (summary.history || 0))
}

function resolvePrimaryReportedVersion(versions: PlatformVersionCount[]): string {
  let bestCommit = ""
  let bestCount = -1
  for (const item of versions) {
    const commit = (item.release_commit || "").trim()
    if (!commit || item.count <= 0) continue
    if (item.count > bestCount || (item.count === bestCount && commit < bestCommit)) {
      bestCommit = commit
      bestCount = item.count
    }
  }
  return bestCommit
}

export function resolveDriftedOnlineCount(
  summary?: Pick<PlatformAgentSummary, "versions" | "gateway_release_commit" | "drifted_online"> | null,
): number {
  if (!summary) return 0
  if (typeof summary.drifted_online === "number" && Number.isFinite(summary.drifted_online) && summary.drifted_online >= 0) {
    return summary.drifted_online
  }
  const versions = summary.versions ?? []
  if (!versions.length) return 0
  const baseline = isValidReleaseCommit(summary.gateway_release_commit)
    ? summary.gateway_release_commit!.trim()
    : ""
  if (baseline) {
    return versions.reduce((acc, v) => {
      const commit = (v.release_commit || "").trim()
      return commit !== baseline ? acc + v.count : acc
    }, 0)
  }
  const primary = resolvePrimaryReportedVersion(versions)
  if (!primary) {
    return versions.reduce((acc, v) => acc + v.count, 0)
  }
  return versions.reduce((acc, v) => {
    const commit = (v.release_commit || "").trim()
    return !commit || commit !== primary ? acc + v.count : acc
  }, 0)
}

export function isAgentVersionDrifted(
  agent: Pick<PlatformMonitorAgent, "activity" | "release_commit" | "version_drifted">,
  summary?: Pick<PlatformAgentSummary, "versions" | "gateway_release_commit"> | null,
): boolean {
  if (agent.activity !== "online") return false
  if (typeof agent.version_drifted === "boolean") return agent.version_drifted
  const commit = (agent.release_commit || "").trim()
  const baseline = isValidReleaseCommit(summary?.gateway_release_commit)
    ? summary!.gateway_release_commit!.trim()
    : ""
  if (baseline) {
    return !commit || commit !== baseline
  }
  const versions = summary?.versions ?? []
  if (!versions.length) return false
  const primary = resolvePrimaryReportedVersion(versions)
  if (!primary) return true
  const hasUnreported = versions.some((v) => !(v.release_commit || "").trim())
  const reportedKinds = new Set(versions.map((v) => (v.release_commit || "").trim()).filter(Boolean)).size
  if (reportedKinds <= 1 && !hasUnreported) return false
  return !commit || commit !== primary
}

export function summarizeVersionConsistency(
  versions: PlatformVersionCount[],
  options?: VersionConsistencyOptions,
): VersionConsistencySummary {
  const baseline = isValidReleaseCommit(options?.gatewayReleaseCommit)
    ? options!.gatewayReleaseCommit!.trim()
    : undefined
  const driftedOnline = resolveDriftedOnlineCount({
    versions,
    gateway_release_commit: baseline,
    drifted_online: options?.driftedOnline,
  })
  if (!versions.length) {
    return {
      consistent: true,
      hasUnreported: false,
      headline: baseline ? `基线 ${baseline.slice(0, 8)} · 当前无在线 Agent` : "当前无在线 Agent",
      ...(baseline ? { baselineCommit: baseline } : {}),
      driftedOnline: 0,
    }
  }
  const hasUnreported = versions.some((v) => !(v.release_commit || "").trim())
  if (baseline) {
    const baselineLabel = formatVersionLabel(baseline, options?.gatewayReleaseVersion)
    if (driftedOnline > 0) {
      return {
        consistent: false,
        hasUnreported,
        headline: `基线 ${baselineLabel} · ${driftedOnline} 台在线 Agent 版本漂移`,
        baselineCommit: baseline,
        driftedOnline,
      }
    }
    return {
      consistent: true,
      hasUnreported: false,
      headline: `基线 ${baselineLabel} · 版本一致`,
      baselineCommit: baseline,
      driftedOnline: 0,
    }
  }
  if (versions.length === 1 && !hasUnreported) {
    return {
      consistent: true,
      hasUnreported: false,
      headline: `版本一致 · ${versions[0].release_commit.slice(0, 8)}`,
      driftedOnline: 0,
    }
  }
  if (versions.length === 1 && hasUnreported) {
    return {
      consistent: false,
      hasUnreported: true,
      headline: `${versions[0].count} 台在线 Agent 未上报发布提交`,
      driftedOnline,
    }
  }
  return {
    consistent: false,
    hasUnreported,
    headline: `存在 ${versions.length} 个不同运行版本${hasUnreported ? "（含未上报）" : ""}`,
    driftedOnline,
  }
}

export function filterPlatformAgents(
  agents: PlatformMonitorAgent[],
  visibility: AgentVisibilityScope,
  query: string,
  options?: FilterPlatformAgentsOptions,
): PlatformMonitorAgent[] {
  const quickFilter = options?.quickFilter ?? "all"
  const needle = query.trim().toLowerCase()
  return agents.filter((agent) => {
    if (quickFilter === "drifted") {
      if (!isAgentVersionDrifted(agent, options?.summary)) {
        return false
      }
    } else if (quickFilter === "offline") {
      if (agent.activity !== "recent_offline" && agent.activity !== "history") {
        return false
      }
    } else {
      if (visibility === "active" && (agent.activity === "history" || agent.activity === "archived")) {
        return false
      }
      if (visibility === "with_history" && agent.activity === "archived") {
        return false
      }
    }
    if (!needle) return true
    return (
      agent.key.toLowerCase().includes(needle) ||
      (agent.remote || "").toLowerCase().includes(needle) ||
      (agent.release_commit || "").toLowerCase().includes(needle) ||
      agent.sessions.some((s) => s.toLowerCase().includes(needle))
    )
  })
}

export function parseAdmissionSnapshot(raw: string): AdmissionSnapshot | null {
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>
    const limit = Number(parsed.limit)
    const inUse = Number(parsed.inUse)
    const available = Number(parsed.available)
    const holders = Array.isArray(parsed.holders) ? parsed.holders.length : -1
    const queues = Array.isArray(parsed.queues) ? parsed.queues.length : -1
    if (!Number.isFinite(limit) || !Number.isFinite(inUse) || !Number.isFinite(available) || holders < 0 || queues < 0) {
      return null
    }
    return { limit, inUse, available, holders, queues, raw: JSON.stringify(parsed, null, 2) }
  } catch {
    return null
  }
}

export async function fetchPlatformMonitor(
  session: Session,
  options: { range: PlatformMonitorRange; cluster?: string },
  signal?: AbortSignal,
): Promise<PlatformMonitorData> {
  if (session.demo) {
    const { demoPlatformMonitor } = await import("./demo.ts")
    return demoPlatformMonitor(sessionIsAdmin(session), options.range, options.cluster)
  }
  const qs = new URLSearchParams({ range: options.range })
  if (options.cluster) qs.set("cluster", options.cluster)
  const res = await consoleFetch(`/api/platform-monitor?${qs.toString()}`, {
    cache: "no-store",
    signal,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    throw new Error(data.message || data.error || `读取平台监控失败 (${res.status})`)
  }
  return data as PlatformMonitorData
}
