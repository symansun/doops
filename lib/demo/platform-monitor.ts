"use client"

import type { AlertGovernanceSnapshot } from "../monitor/alert-governance.ts"
import type { PlatformConnectionEvent, PlatformMonitorAgent, PlatformMonitorData } from "../monitor/platform-monitor.ts"
import { demoListAllBgTasks } from "./admin-fleet.ts"
import { ago, nowISO, randomHex, sleep } from "./world.ts"

const COMMIT_NEW = "a6f7f3e2910bc4d8812ef01928374655aa112233"
const COMMIT_OLD = "531feb0788ab12cd34ef5678901234567890abcd"

export async function demoPlatformMonitor(
  isAdmin: boolean,
  range: "1h" | "24h" | "7d" | "30d",
  cluster?: string,
): Promise<PlatformMonitorData> {
  await sleep(70)
  const now = Date.now()
  const windowMap = {
    "1h": { ms: 3600_000, buckets: 12, scale: 1 },
    "24h": { ms: 86_400_000, buckets: 24, scale: 8 },
    "7d": { ms: 7 * 86_400_000, buckets: 14, scale: 34 },
    "30d": { ms: 30 * 86_400_000, buckets: 30, scale: 110 },
  } as const
  const spec = windowMap[range]
  const from_ms = now - spec.ms

  const allAgents: PlatformMonitorAgent[] = [
    {
      cluster: "prod-cn",
      instance: "web-02",
      key: "prod-cn/web-02",
      activity: "online",
      status: "busy",
      busy: true,
      busy_reason: "exclusive_operation",
      enrolled: true,
      release_commit: COMMIT_NEW,
      remote: "10.20.1.12:51820",
      connected_at: ago(6),
      last_seen: nowISO(),
      heartbeat_age_ms: 2400,
      active_ops: 2,
      queued_ops: 1,
      sessions: ["console-aa11bb22", "deploy-zz99"],
      resources: ["target:prod-cn/web-02", "helm:apps/cloud-portal"],
      window_connects: 2,
      window_disconnects: 1,
      window_calls: 18 * spec.scale,
      window_failed: 1 * Math.max(1, Math.floor(spec.scale / 4)),
      window_bytes_in: 48_200 * spec.scale,
      window_bytes_out: 612_400 * spec.scale,
      window_tokens: 46_800 * spec.scale,
    },
    {
      cluster: "prod-cn",
      instance: "web-01",
      key: "prod-cn/web-01",
      activity: "online",
      status: "active",
      busy: false,
      enrolled: true,
      release_commit: COMMIT_NEW,
      remote: "10.20.1.11:51820",
      connected_at: ago(18),
      last_seen: nowISO(),
      heartbeat_age_ms: 4100,
      active_ops: 1,
      queued_ops: 0,
      sessions: ["console-a1b2c3d4", "deploy-quickstart"],
      resources: ["workspace:console-a1b2c3d4"],
      window_connects: 0,
      window_disconnects: 0,
      window_calls: 24 * spec.scale,
      window_failed: 0,
      window_bytes_in: 31_000 * spec.scale,
      window_bytes_out: 498_000 * spec.scale,
      window_tokens: 62_400 * spec.scale,
    },
    {
      cluster: "staging",
      instance: "db-01",
      key: "staging/db-01",
      activity: "online",
      status: "idle",
      busy: false,
      enrolled: false,
      release_commit: COMMIT_OLD,
      remote: "10.20.2.21:51820",
      connected_at: ago(24),
      last_seen: new Date(now - 14_000).toISOString(),
      heartbeat_age_ms: 14_000,
      active_ops: 0,
      queued_ops: 0,
      sessions: [],
      resources: [],
      window_connects: 1,
      window_disconnects: 0,
      window_calls: 9 * spec.scale,
      window_failed: 1,
      window_bytes_in: 19_400 * spec.scale,
      window_bytes_out: 184_000 * spec.scale,
      window_tokens: 18_200 * spec.scale,
    },
    ...(isAdmin
      ? [
          {
            cluster: "staging",
            instance: "worker-legacy",
            key: "staging/worker-legacy",
            activity: "recent_offline" as const,
            status: "offline",
            busy: false,
            enrolled: true,
            release_commit: COMMIT_OLD,
            remote: "10.20.2.45:49100",
            connected_at: ago(72),
            last_seen: ago(5),
            heartbeat_age_ms: 5 * 3600_000,
            active_ops: 0,
            queued_ops: 0,
            sessions: [],
            resources: [],
            window_connects: 0,
            window_disconnects: 1,
            window_calls: 2,
            window_failed: 1,
            window_bytes_in: 1200,
            window_bytes_out: 480,
            window_tokens: 3400,
          },
        ]
      : []),
  ]

  const clusters = [
    { name: "prod-cn", online: 2, total: 2 },
    { name: "staging", online: 1, total: isAdmin ? 2 : 1 },
  ]
  const agents = cluster ? allAgents.filter((a) => a.cluster === cluster) : allAgents
  const onlineAgents = agents.filter((a) => a.activity === "online")
  const versionMap = new Map<string, number>()
  for (const a of onlineAgents) {
    const k = a.release_commit || ""
    versionMap.set(k, (versionMap.get(k) || 0) + 1)
  }

  const totalCalls = agents.reduce((s, a) => s + a.window_calls, 0)
  const totalFailed = agents.reduce((s, a) => s + a.window_failed, 0)
  const runningCount = onlineAgents.reduce((s, a) => s + a.active_ops, 0)
  const successCount = Math.max(0, totalCalls - totalFailed - runningCount)
  const bytesIn = agents.reduce((s, a) => s + a.window_bytes_in, 0)
  const bytesOut = agents.reduce((s, a) => s + a.window_bytes_out, 0)
  const totalTokens = agents.reduce((s, a) => s + a.window_tokens, 0)
  const inputTokens = Math.round(totalTokens * 0.68)
  const outputTokens = Math.max(0, totalTokens - inputTokens)

  const trend = Array.from({ length: spec.buckets }, (_, idx) => {
    const start_ms = Math.round(from_ms + (spec.ms * idx) / spec.buckets)
    const end_ms = Math.round(from_ms + (spec.ms * (idx + 1)) / spec.buckets)
    const wave = 0.55 + 0.45 * Math.sin(idx * 0.65 + 0.8)
    const total = Math.max(1, Math.round((totalCalls / spec.buckets) * wave))
    const failed = idx === spec.buckets - 3 && totalFailed > 0 ? Math.min(total, Math.ceil(totalFailed / 2)) : 0
    return {
      start_ms,
      end_ms,
      total,
      failed,
      success: Math.max(0, total - failed),
      bytes_in: Math.round(bytesIn / spec.buckets),
      bytes_out: Math.round(bytesOut / spec.buckets),
      total_tokens: Math.round((totalTokens / spec.buckets) * wave),
    }
  })

  const load_trend =
    isAdmin && !cluster
      ? Array.from({ length: spec.buckets }, (_, idx) => {
          const start_ms = Math.round(from_ms + (spec.ms * idx) / spec.buckets)
          const end_ms = Math.round(from_ms + (spec.ms * (idx + 1)) / spec.buckets)
          const peak = idx >= spec.buckets - 5
          return {
            start_ms,
            end_ms,
            samples: 5,
            max_online_agents: idx < 3 ? 4 : 3,
            max_busy_agents: peak ? 1 : 0,
            max_active_ops: peak ? 4 : 2,
            max_queued_ops: idx === spec.buckets - 2 ? 2 : peak ? 1 : 0,
            max_active_sessions: peak ? 3 : 2,
          }
        })
      : []

  const connection_events: PlatformConnectionEvent[] = [
    ...(!cluster || cluster === "prod-cn"
      ? [
          { id: 41, cluster: "prod-cn", instance: "web-02", key: "prod-cn/web-02", generation: 4, event: "online", release_commit: COMMIT_NEW, remote: "10.20.1.12:51820", enrolled: true, occurred_at: ago(6) },
          { id: 40, cluster: "prod-cn", instance: "web-02", key: "prod-cn/web-02", generation: 3, event: "offline", release_commit: COMMIT_NEW, remote: "10.20.1.12:51814", enrolled: true, occurred_at: ago(6.05) },
        ]
      : []),
    ...(isAdmin && (!cluster || cluster === "staging")
      ? [
          { id: 38, cluster: "staging", instance: "worker-legacy", key: "staging/worker-legacy", generation: 2, event: "offline", release_commit: COMMIT_OLD, remote: "10.20.2.45:49100", enrolled: true, occurred_at: ago(5) },
        ]
      : []),
  ]

  return {
    scope: isAdmin ? "global" : "self",
    range,
    ...(cluster ? { cluster } : {}),
    from_ms,
    to_ms: now,
    clusters,
    agent_summary: {
      online: onlineAgents.length,
      active: onlineAgents.filter((a) => a.active_ops > 0 || a.queued_ops > 0).length,
      busy: onlineAgents.filter((a) => a.busy).length,
      recent_offline: agents.filter((a) => a.activity === "recent_offline").length,
      history: 0,
      archived: 0,
      enrolled_online: onlineAgents.filter((a) => a.enrolled).length,
      unenrolled_online: onlineAgents.filter((a) => !a.enrolled).length,
      flapping_agents: agents.filter((a) => a.window_connects >= 2 || (a.window_connects >= 1 && a.window_disconnects >= 1)).length,
      active_ops: runningCount,
      queued_ops: onlineAgents.reduce((s, a) => s + a.queued_ops, 0),
      active_sessions: onlineAgents.reduce((s, a) => s + a.sessions.length, 0),
      resource_locks: onlineAgents.reduce((s, a) => s + a.resources.length, 0),
      versions: [...versionMap.entries()].map(([release_commit, count]) => ({ release_commit, count })),
    },
    agents,
    connection_events,
    load_trend,
    usage_summary: {
      total: totalCalls,
      running: runningCount,
      success: successCount,
      failed: totalFailed,
      outcome_unknown: !cluster || cluster === "staging" ? 1 : 0,
      avg_duration_ms: 1840,
      bytes_in: bytesIn,
      bytes_out: bytesOut,
      input_tokens: inputTokens,
      output_tokens: outputTokens,
      total_tokens: totalTokens,
      active_users: isAdmin ? (cluster === "staging" ? 2 : 3) : 1,
      active_targets: agents.filter((a) => a.window_calls > 0).length,
      active_models: 2,
    },
    trend,
    by_action: [
      { action: "ask", total: Math.round(totalCalls * 0.42), success: Math.round(totalCalls * 0.4), failed: Math.min(1, totalFailed), running: 1, avg_duration_ms: 3420, bytes_in: Math.round(bytesIn * 0.45), bytes_out: Math.round(bytesOut * 0.52), total_tokens: totalTokens },
      { action: "exec", total: Math.round(totalCalls * 0.31), success: Math.round(totalCalls * 0.3), failed: Math.max(0, totalFailed - 1), running: Math.max(0, runningCount - 1), avg_duration_ms: 920, bytes_in: Math.round(bytesIn * 0.25), bytes_out: Math.round(bytesOut * 0.28), total_tokens: 0 },
      { action: "apply", total: Math.round(totalCalls * 0.15), success: Math.round(totalCalls * 0.15), failed: 0, running: 0, avg_duration_ms: 2480, bytes_in: Math.round(bytesIn * 0.12), bytes_out: Math.round(bytesOut * 0.1), total_tokens: 0 },
      { action: "write", total: Math.max(1, totalCalls - Math.round(totalCalls * 0.88)), success: Math.max(1, totalCalls - Math.round(totalCalls * 0.88)), failed: 0, running: 0, avg_duration_ms: 610, bytes_in: Math.round(bytesIn * 0.18), bytes_out: Math.round(bytesOut * 0.1), total_tokens: 0 },
    ],
    by_model: [
      { model: "demo/ops-llm-72b", total: Math.max(1, Math.round(totalCalls * 0.28)), input_tokens: Math.round(inputTokens * 0.72), output_tokens: Math.round(outputTokens * 0.74), total_tokens: Math.round(totalTokens * 0.73) },
      { model: "demo/ops-coder-32b", total: Math.max(1, Math.round(totalCalls * 0.14)), input_tokens: Math.round(inputTokens * 0.28), output_tokens: Math.round(outputTokens * 0.26), total_tokens: Math.max(0, totalTokens - Math.round(totalTokens * 0.73)) },
    ],
    by_target: agents.map((a) => ({
      cluster: a.cluster,
      instance: a.instance,
      key: a.key,
      online: a.activity === "online",
      status: a.status,
      total: a.window_calls,
      success: Math.max(0, a.window_calls - a.window_failed - a.active_ops),
      failed: a.window_failed,
      outcome_unknown: a.key === "staging/db-01" ? 1 : 0,
      running: a.active_ops,
      avg_duration_ms: a.busy ? 2850 : 1120,
      bytes_in: a.window_bytes_in,
      bytes_out: a.window_bytes_out,
      total_tokens: a.window_tokens,
      last_used_at: a.last_seen,
    })),
    by_user: isAdmin
      ? [
          { user_id: "usr_ops01", user_name: "ops-zhang", is_admin: false, total: Math.round(totalCalls * 0.54), success: Math.round(totalCalls * 0.52), failed: Math.min(1, totalFailed), active_targets: 2, token_count: 2, bytes_in: Math.round(bytesIn * 0.55), bytes_out: Math.round(bytesOut * 0.56), input_tokens: Math.round(inputTokens * 0.58), output_tokens: Math.round(outputTokens * 0.58), total_tokens: Math.round(totalTokens * 0.58), last_active_at: nowISO() },
          { user_id: "usr_admin01", user_name: "admin", is_admin: true, total: Math.round(totalCalls * 0.3), success: Math.round(totalCalls * 0.3), failed: 0, active_targets: agents.length, token_count: 1, bytes_in: Math.round(bytesIn * 0.3), bytes_out: Math.round(bytesOut * 0.29), input_tokens: Math.round(inputTokens * 0.27), output_tokens: Math.round(outputTokens * 0.27), total_tokens: Math.round(totalTokens * 0.27), last_active_at: ago(1) },
          { user_id: "usr_dev01", user_name: "dev-li", is_admin: false, total: Math.max(1, totalCalls - Math.round(totalCalls * 0.84)), success: Math.max(0, totalCalls - Math.round(totalCalls * 0.84) - 1), failed: 1, active_targets: 1, token_count: 1, bytes_in: Math.round(bytesIn * 0.15), bytes_out: Math.round(bytesOut * 0.15), input_tokens: Math.round(inputTokens * 0.15), output_tokens: Math.round(outputTokens * 0.15), total_tokens: Math.max(0, totalTokens - Math.round(totalTokens * 0.85)), last_active_at: ago(2) },
        ]
      : [
          { user_id: "usr_demo_self", user_name: "演示用户", is_admin: false, total: totalCalls, success: successCount, failed: totalFailed, active_targets: agents.length, token_count: 1, bytes_in: bytesIn, bytes_out: bytesOut, input_tokens: inputTokens, output_tokens: outputTokens, total_tokens: totalTokens, last_active_at: nowISO() },
        ],
    running_ops:
      !cluster || cluster === "prod-cn"
        ? [
            { id: 1098, user_id: "usr_ops01", user_name: "ops-zhang", cluster: "prod-cn", instance: "web-02", action: "ask", session: "deploy-zz99", command_summary: "关联分析全集群巡检产物与工作负载内存水位", status: "executing", correlation_id: "op-helm-prod-1098", model: "demo/ops-llm-72b", total_tokens: 8420, bytes_in: 512, bytes_out: 4096, started_at: new Date(now - 42_000).toISOString(), duration_ms: 42_000 },
            { id: 1097, user_id: "usr_admin01", user_name: "admin", cluster: "prod-cn", instance: "web-01", action: "exec", session: "console-a1b2c3d4", command_summary: "kubectl top pods -n apps", status: "running", bytes_in: 48, bytes_out: 312, started_at: new Date(now - 9_000).toISOString(), duration_ms: 9_000 },
          ]
        : [],
    detached_tasks: demoListAllBgTasks()
      .filter((t) => !cluster || t.cluster === cluster)
      .map(({ output: _out, cancel_requested, ...rest }) => {
        const own = rest.instance === "web-01" || !isAdmin
        return {
          ...rest,
          user_id: own ? "usr_admin01" : "usr_ops01",
          user_name: own ? (isAdmin ? "admin" : "演示用户") : "ops-zhang",
          is_own: own,
          cancel_requested: Boolean(cancel_requested),
        }
      }),
    recent_issues: [
      ...(!cluster || cluster === "staging"
        ? [
            {
              id: 1086,
              user_id: "usr_dev01",
              user_name: isAdmin ? "dev-li" : "演示用户",
              cluster: "staging",
              instance: "db-01",
              action: "write",
              session: "console-db-check",
              command_summary: "更新 /etc/pgbouncer/pgbouncer.ini 连接池上限",
              status: "outcome_unknown",
              error: "agent tunnel reconnected before terminal receipt; verify target state before retry",
              correlation_id: "op-cfg-db01-1086",
              bytes_in: 640,
              bytes_out: 0,
              started_at: ago(1),
              ended_at: ago(1),
              duration_ms: 15_200,
            },
          ]
        : []),
      ...(!cluster || cluster === "prod-cn"
        ? [
            {
              id: 1079,
              user_id: "usr_ops01",
              user_name: isAdmin ? "ops-zhang" : "演示用户",
              cluster: "prod-cn",
              instance: "web-02",
              action: "apply",
              session: "console-aa11bb22",
              command_summary: "mcp_doops_helm upgrade-install release=cloud-portal",
              status: "busy",
              error: "target_queue_timeout: exclusive operation held by deploy-zz99",
              bytes_in: 128,
              bytes_out: 0,
              started_at: ago(3),
              ended_at: ago(3),
              duration_ms: 2000,
            },
          ]
        : []),
    ],
  }
}

const demoMonitorRules = new Map<string, { threshold: number; duration_seconds: number }>([
  ["web-02/vm-web-02/agent_host/memory/", { threshold: 24 * 1073741824, duration_seconds: 300 }],
  ["db-01/vm-db-01/agent_host/disk_write_latency_ms/vda", { threshold: 15, duration_seconds: 180 }],
])
const demoCollectedNamespaces = new Set<string>(["apps", "auth"])

export async function demoAssetMonitorRead(url: string): Promise<unknown> {
  await sleep(60)
  const parsed = new URL(url, "http://console.local")
  const q = parsed.searchParams
  const instance = q.get("instance") || "web-01"
  const typeFilter = q.get("type") || ""
  const assetId = q.get("asset_id") || ""
  const origin = q.get("origin") || ""
  const range = (q.get("range") || "1h") as "1h" | "6h" | "24h" | "7d"

  const allAssets = [
    { type: "machine", asset_id: `vm-${instance}`, namespace: "", origin: "agent_host" },
    ...(instance === "web-02" ? [{ type: "machine", asset_id: "phy-gpu-01", namespace: "", origin: "agent_host" }] : []),
    { type: "os", asset_id: `ubuntu-24.04-${instance}`, namespace: "", origin: "agent_host" },
    { type: "kernel", asset_id: `vm-${instance}`, namespace: "", origin: "agent_host" },
    { type: "process", asset_id: "nginx", namespace: "", origin: "exporter" },
    { type: "process", asset_id: "cloud-portal", namespace: "", origin: "exporter" },
    { type: "container", asset_id: "cloud-portal", namespace: "", origin: "container_stats" },
    { type: "container", asset_id: "nginx-gateway", namespace: "", origin: "container_stats" },
    { type: "container", asset_id: "redis-cache", namespace: "", origin: "container_stats" },
    { type: "app", asset_id: "portal.acme.example", namespace: "", origin: "app_probe" },
    { type: "app", asset_id: "nginx", namespace: "", origin: "app_probe" },
    { type: "database", asset_id: "pg-main-01", namespace: "", origin: "exporter" },
    ...[...demoCollectedNamespaces].map((ns) => ({ type: "app", asset_id: `${ns}-cloud-portal-7c9d8f`, namespace: ns, origin: "k8s_top" })),
  ]

  if (!assetId) {
    return {
      assets: allAssets.filter((a) => !typeFilter || a.type === typeFilter),
    }
  }

  const now = Date.now()
  const spanMap = { "1h": 3600_000, "6h": 21_600_000, "24h": 86_400_000, "7d": 604_800_000 }
  const span = spanMap[range] || 3600_000
  const from_ms = now - span
  const mkSeries = (metric: string, unit: string, base: number, device_id?: string, constant = false) => {
    const key = `${instance}/${assetId}/${origin}/${metric}/${device_id || ""}`
    const rule = demoMonitorRules.get(key) || null
    const points = Array.from({ length: 24 }, (_, idx) => {
      const at_ms = Math.round(from_ms + (span * (idx + 1)) / 24)
      const factor = constant ? 1 : 0.8 + 0.24 * Math.sin(idx * 0.55 + metric.length)
      return { at_ms, status: "ok", value: Number((base * factor).toPrecision(5)) }
    })
    const latest = points[points.length - 1]
    const alerts =
      rule && latest.value > rule.threshold
        ? [{ opened_ms: now - 420_000, ended_ms: null, state: "open", threshold: rule.threshold, duration_seconds: rule.duration_seconds }]
        : []
    return {
      ...(device_id ? { device_id } : {}),
      metric,
      unit,
      latest,
      stale: false,
      points,
      rule,
      alerts,
    }
  }

  let series: unknown[] = []
  if (q.get("type") === "container") {
    const scale = assetId === "cloud-portal" ? 1 : assetId === "nginx-gateway" ? 0.38 : 0.22
    const limit = assetId === "cloud-portal" ? 2 * 1073741824 : 536870912
    series = [
      mkSeries("cpu", "cores", 0.74 * scale),
      mkSeries("memory", "bytes", 620 * 1048576 * scale),
      mkSeries("memory_limit", "bytes", limit, undefined, true),
    ]
  } else if (q.get("type") === "os") {
    series = [
      mkSeries("cpu", "cores", instance === "web-02" ? 7.8 : 1.85),
      mkSeries("memory", "bytes", (instance === "web-02" ? 26.8 : 5.4) * 1073741824),
    ]
  } else if (q.get("type") === "kernel") {
    series = [mkSeries("cpu", "cores", 0.28), mkSeries("memory", "bytes", 518 * 1048576)]
  } else if (q.get("type") === "process") {
    series = [
      mkSeries("cpu", "cores", assetId === "cloud-portal" ? 0.52 : 0.19),
      mkSeries("memory", "bytes", (assetId === "cloud-portal" ? 840 : 218) * 1048576),
    ]
  } else if (q.get("type") === "database") {
    series = [
      mkSeries("active_connections", "connections", 64),
      mkSeries("response_time_ms", "ms", 4.2),
      mkSeries("requests", "req/s", 312),
      mkSeries("db_tps", "tx/s", 428),
      mkSeries("db_lock_waits", "waits", 1),
    ]
  } else if (origin === "app_probe") {
    series =
      assetId === "nginx"
        ? [mkSeries("active_connections", "connections", 128), mkSeries("requests", "req/s", 186)]
        : [mkSeries("response_time_ms", "ms", 42.6), mkSeries("error_rate", "%", 0.18)]
  } else if (origin === "k8s_top") {
    series = [mkSeries("cpu", "cores", 0.46), mkSeries("memory", "bytes", 384 * 1048576)]
  } else if (assetId === "phy-gpu-01") {
    series = [
      mkSeries("cpu", "cores", 37.4),
      mkSeries("memory", "bytes", 342 * 1073741824),
      mkSeries("gpu", "%", 74.2, "GPU-a1b2c3d4-1111-2222-3333-444455556666"),
      mkSeries("gpu", "%", 61.5, "GPU-e5f6a7b8-7777-8888-9999-aaaabbbbcccc"),
      mkSeries("network", "bytes/s", 48_600_000, "ens3f0"),
      mkSeries("storage_total", "bytes", 8000 * 1073741824, "/data/models", true),
      mkSeries("storage", "bytes", 4920 * 1073741824, "/data/models"),
      mkSeries("storage_available", "bytes", 3080 * 1073741824, "/data/models"),
      mkSeries("disk_read_iops", "ops/s", 1420, "nvme0n1"),
      mkSeries("disk_write_iops", "ops/s", 680, "nvme0n1"),
      mkSeries("disk_read_bytes_per_second", "bytes/s", 215_000_000, "nvme0n1"),
      mkSeries("disk_write_bytes_per_second", "bytes/s", 94_000_000, "nvme0n1"),
      mkSeries("disk_read_latency_ms", "ms", 0.4, "nvme0n1"),
      mkSeries("disk_write_latency_ms", "ms", 0.7, "nvme0n1"),
    ]
  } else {
    const isWeb02 = instance === "web-02"
    const isDb01 = instance === "db-01"
    series = [
      mkSeries("cpu", "cores", isWeb02 ? 7.8 : isDb01 ? 5.2 : 1.85),
      mkSeries("memory", "bytes", (isWeb02 ? 26.8 : isDb01 ? 41.2 : 5.4) * 1073741824),
      mkSeries("network", "bytes/s", isWeb02 ? 6_420_000 : 1_850_000, "eth0"),
      mkSeries("storage_total", "bytes", (isDb01 ? 1000 : 100) * 1073741824, "/", true),
      mkSeries("storage", "bytes", (isDb01 ? 618 : 38.8) * 1073741824, "/"),
      mkSeries("storage_available", "bytes", (isDb01 ? 382 : 61.2) * 1073741824, "/"),
      mkSeries("storage_total", "bytes", 100 * 1073741824, "/data/doops", true),
      mkSeries("storage", "bytes", 24 * 1073741824, "/data/doops"),
      mkSeries("storage_available", "bytes", 76 * 1073741824, "/data/doops"),
      mkSeries("disk_read_iops", "ops/s", isDb01 ? 820 : 145, "vda"),
      mkSeries("disk_write_iops", "ops/s", isDb01 ? 640 : 92, "vda"),
      mkSeries("disk_read_bytes_per_second", "bytes/s", isDb01 ? 28_400_000 : 3_200_000, "vda"),
      mkSeries("disk_write_bytes_per_second", "bytes/s", isDb01 ? 19_200_000 : 1_900_000, "vda"),
      mkSeries("disk_read_latency_ms", "ms", isDb01 ? 6.4 : 2.1, "vda"),
      mkSeries("disk_write_latency_ms", "ms", isDb01 ? 18.6 : 3.4, "vda"),
    ]
  }
  return { from_ms, to_ms: now, max_gap_ms: 300_000, series }
}

export async function demoAssetMonitorWrite(body: Record<string, unknown>): Promise<unknown> {
  await sleep(70)
  if (body.action === "rule") {
    const key = `${body.instance || "web-01"}/${body.asset_id}/${body.origin}/${body.metric}/${body.device_id || ""}`
    demoMonitorRules.set(key, {
      threshold: Number(body.threshold),
      duration_seconds: Number(body.duration_seconds),
    })
    return { action: "rule", accepted: 0 }
  }
  if (body.action === "delete_rule") {
    const key = `${body.instance || "web-01"}/${body.asset_id}/${body.origin}/${body.metric}/${body.device_id || ""}`
    demoMonitorRules.delete(key)
    return { action: "delete_rule", accepted: 0 }
  }
  if (body.action === "collect") {
    throw new Error("native_collect_removed")
  }
  throw new Error("invalid_monitor_action")
}

// ===================== 告警静默与认领治理 =====================

const demoAlertGovernanceState: AlertGovernanceSnapshot = {
  silences: [],
  acks: [],
  now_ms: Date.now(),
}

export function demoAlertGovernanceRequest(body?: Record<string, unknown>): unknown {
  const now = Date.now()
  demoAlertGovernanceState.now_ms = now
  demoAlertGovernanceState.silences = demoAlertGovernanceState.silences.filter((s) => s.ends_at_ms > now)
  if (!body) {
    return {
      silences: demoAlertGovernanceState.silences.map((s) => ({ ...s })),
      acks: demoAlertGovernanceState.acks.map((a) => ({ ...a })),
      now_ms: now,
    }
  }
  const action = String(body.action || "")
  if (action === "create_silence") {
    const durationMin = Math.max(5, Number(body.duration_minutes || 60))
    demoAlertGovernanceState.silences.unshift({
      id: `sil_demo_${randomHex(6)}`,
      cluster: String(body.cluster || ""),
      instance: String(body.instance || ""),
      schedule_id: String(body.schedule_id || ""),
      asset_id: String(body.asset_id || ""),
      reason: String(body.reason || "维护窗口静默"),
      freeze_changes: Boolean(body.freeze_changes),
      created_by: "admin",
      created_at_ms: now,
      ends_at_ms: now + durationMin * 60_000,
    })
  } else if (action === "delete_silence") {
    const id = String(body.id || "")
    demoAlertGovernanceState.silences = demoAlertGovernanceState.silences.filter((s) => s.id !== id)
  } else if (action === "ack") {
    const alertKey = String(body.alert_key || body.fingerprint || "")
    if (alertKey) {
      const durationMin = Math.max(5, Number(body.duration_minutes || 240))
      demoAlertGovernanceState.acks = demoAlertGovernanceState.acks.filter((a) => a.alert_key !== alertKey)
      demoAlertGovernanceState.acks.unshift({
        alert_key: alertKey,
        cluster: String(body.cluster || ""),
        instance: String(body.instance || ""),
        note: String(body.note || ""),
        acked_by: String(body.owner || "admin"),
        acked_at_ms: now,
        expires_at_ms: now + durationMin * 60_000,
      })
    }
  } else if (action === "unack") {
    const alertKey = String(body.alert_key || body.fingerprint || "")
    demoAlertGovernanceState.acks = demoAlertGovernanceState.acks.filter((a) => a.alert_key !== alertKey)
  }
  return {
    snapshot: {
      silences: demoAlertGovernanceState.silences.map((s) => ({ ...s })),
      acks: demoAlertGovernanceState.acks.map((a) => ({ ...a })),
      now_ms: now,
    },
  }
}
