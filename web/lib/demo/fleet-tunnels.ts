"use client"

import type {
  FleetClusterPolicy,
  FleetDiscoverResult,
  FleetReleaseRecord,
  FleetRollout,
  FleetRolloutCreateInput,
  FleetRolloutTargetState,
  FleetUpgradeOverview,
  FleetVersionMatrixItem,
} from "../deploy/fleet-upgrade.ts"
import type { TunnelAgentTokenResult, TunnelPreviewGrant, TunnelStatus } from "../deploy/tunnels.ts"
import { COMMIT_ALIGNED, COMMIT_CANARY, COMMIT_DRIFTED, demoInstances } from "./admin-fleet.ts"
import { ago, nowISO, randomHex, sleep } from "./world.ts"

// ===================== 自动化版本与舰队灰度升级中心 =====================

const demoFleetReleases: FleetReleaseRecord[] = [
  {
    id: "rel_demo_03320",
    version: "v0.3.320",
    commit: COMMIT_ALIGNED,
    agent_image: "registry.acme.example/doops/doops-agent@sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
    channel: "stable",
    notes: "统一 MongoDB 控制面、持久化文件库 /data/doops/files 与受管 SSH/SFTP 只读通道正式版",
    created_at: ago(24),
    created_by: "admin",
  },
  {
    id: "rel_demo_03321rc1",
    version: "v0.3.321-rc.1",
    commit: COMMIT_CANARY,
    agent_image: "registry.acme.example/doops/doops-agent@sha256:99d4f390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab04",
    channel: "canary",
    notes: "金丝雀候选版：新增多集群 Harbor 预同步并发加速与巡检趋势缓存优化",
    created_at: ago(3),
    created_by: "admin",
  },
]

const demoFleetPolicies: FleetClusterPolicy[] = [
  {
    cluster: "prod-cn",
    delegate_instance: "web-01",
    image_mirror_repository: "harbor.acme.example/doops/doops-agent",
    sync_mirror: true,
    target_overrides: {
      "worker-03": {
        namespace: "apps",
        workload: "doops-agent-worker",
        strategy: "delegate",
      },
    },
    updated_at: ago(18),
    updated_by: "admin",
  },
]

const demoFleetRollouts: FleetRollout[] = [
  {
    id: "rollout_demo_01",
    release_id: "rel_demo_03320",
    target_version: "v0.3.320",
    target_commit: COMMIT_ALIGNED,
    source_image: demoFleetReleases[0].agent_image,
    mode: "apply",
    strategy: "auto",
    canary_first: true,
    batch_size: 2,
    pause_on_failure: true,
    wait_for_drain: true,
    drain_timeout_sec: 300,
    status: "succeeded",
    current_wave: 2,
    total_waves: 2,
    created_by: "usr_admin01",
    created_by_name: "admin",
    created_at: ago(12),
    updated_at: ago(11.9),
    finished_at: ago(11.9),
    summary: { total: 2, pending: 0, running: 0, succeeded: 2, failed: 0, rolled_back: 0, cancelled: 0 },
    targets: [
      {
        cluster: "prod-cn",
        instance: "web-01",
        key: "prod-cn/web-01",
        wave: 1,
        strategy: "self",
        effective_image: "harbor.acme.example/doops/doops-agent@sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
        sync_mirror: true,
        operation_id: "upg-op-w1",
        phase: "succeeded",
        verified_version: "v0.3.320",
        verified_commit: COMMIT_ALIGNED,
        job_name: "doops-agent-upgrade-a6f7f3e2",
        job_namespace: "doops-system",
        events: [
          { time: ago(12), phase: "preflight", message: "独立升级控制器 Job 预检 RBAC、PVC 挂载与回滚快照通过" },
          { time: ago(11.95), phase: "mirror_sync", message: "skopeo copy --preserve-digests 已同步不可变镜像至内网 Harbor" },
          { time: ago(11.9), phase: "succeeded", message: "Agent 隧道重连成功，实测校验 release_commit 与 upgradeAudit v1 一致" },
        ],
      },
      {
        cluster: "prod-cn",
        instance: "web-02",
        key: "prod-cn/web-02",
        wave: 2,
        strategy: "delegate",
        delegate_instance: "web-01",
        effective_image: "harbor.acme.example/doops/doops-agent@sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
        sync_mirror: true,
        operation_id: "upg-op-w2",
        phase: "succeeded",
        verified_version: "v0.3.320",
        verified_commit: COMMIT_ALIGNED,
        job_name: "doops-agent-upgrade-web02-a6f7f3e2",
        job_namespace: "doops-system",
        events: [
          { time: ago(11.94), phase: "draining", message: "等待活跃任务排空完成" },
          { time: ago(11.9), phase: "succeeded", message: "同集群代理控制器完成滚动升级并核验 commit 通过" },
        ],
      },
    ],
  },
]

function buildFleetMatrix(): FleetVersionMatrixItem[] {
  const latestStable = demoFleetReleases.find((r) => r.channel === "stable") ?? demoFleetReleases[0]
  return demoInstances
    .filter((inst) => !inst.archived)
    .map((inst) => {
      const pol = demoFleetPolicies.find((p) => p.cluster === inst.cluster)
      const ov = pol?.target_overrides?.[inst.instance]
      const isOnline = inst.status === "online"
      const aligned = isOnline && Boolean(latestStable && inst.release_commit === latestStable.commit)
      const useDelegate = ov?.strategy === "delegate" || (Boolean(pol?.delegate_instance) && pol?.delegate_instance !== inst.instance)
      return {
        cluster: inst.cluster,
        instance: inst.instance,
        key: `${inst.cluster}/${inst.instance}`,
        status: isOnline ? "online" : "offline",
        mode: inst.mode,
        pod_namespace: ov?.namespace || inst.pod_namespace,
        release_version: inst.release_version,
        release_commit: inst.release_commit,
        upgrade_audit: Boolean(inst.upgrade_audit),
        delegate_upgrade: Boolean(inst.delegate_upgrade),
        active_ops: inst.active_ops,
        queued_ops: inst.queued_ops,
        busy: inst.busy,
        version_state: !isOnline ? "offline" : aligned ? "aligned" : "drifted",
        effective_strategy: useDelegate ? "delegate" : "self",
        delegate_instance: useDelegate ? pol?.delegate_instance : undefined,
        effective_mirror_repo: ov?.image_mirror_repository || pol?.image_mirror_repository,
        sync_mirror: Boolean(pol?.sync_mirror),
        last_seen: inst.last_seen,
      }
    })
}

export async function demoFetchFleetUpgradeOverview(): Promise<FleetUpgradeOverview> {
  await sleep(60)
  const agents = buildFleetMatrix()
  const latest = demoFleetReleases.find((r) => r.channel === "stable") ?? demoFleetReleases[0] ?? null
  return {
    gateway_version: "v0.3.320",
    gateway_commit: COMMIT_ALIGNED,
    latest_release: latest ? { ...latest } : null,
    releases: demoFleetReleases.map((r) => ({ ...r })),
    policies: demoFleetPolicies.map((p) => ({ ...p, target_overrides: { ...(p.target_overrides || {}) } })),
    agents,
    rollouts: demoFleetRollouts.map((r) => ({
      ...r,
      summary: { ...r.summary },
      targets: r.targets.map((t) => ({ ...t, events: (t.events || []).map((e) => ({ ...e })) })),
    })),
    summary: {
      total: agents.length,
      online: agents.filter((a) => a.status === "online").length,
      offline: agents.filter((a) => a.status !== "online").length,
      aligned: agents.filter((a) => a.version_state === "aligned").length,
      drifted: agents.filter((a) => a.version_state === "drifted").length,
      unknown: agents.filter((a) => a.version_state === "unknown").length,
      active_rollouts: demoFleetRollouts.filter((r) => r.status === "running" || r.status === "pending").length,
    },
  }
}

export async function demoUpsertFleetRelease(input: {
  id?: string
  version: string
  commit: string
  agent_image: string
  ci_url?: string
  channel?: string
  notes?: string
}): Promise<FleetReleaseRecord> {
  await sleep(60)
  const version = input.version.trim()
  const commit = input.commit.trim()
  const image = input.agent_image.trim()
  if (!version || !commit || !image) throw new Error("请完整填写版本号、40 位 Commit 与不可变 digest 镜像地址")
  const existing = demoFleetReleases.find((r) => r.id === input.id || r.version === version)
  const now = nowISO()
  if (existing) {
    Object.assign(existing, {
      version,
      commit,
      agent_image: image,
      channel: input.channel || existing.channel,
      ci_url: input.ci_url,
      notes: input.notes,
      updated_at: now,
    })
    return { ...existing }
  }
  const created: FleetReleaseRecord = {
    id: `rel_demo_${randomHex(6)}`,
    version,
    commit,
    agent_image: image,
    channel: input.channel || "stable",
    ci_url: input.ci_url,
    notes: input.notes,
    created_at: now,
    created_by: "admin",
  }
  demoFleetReleases.unshift(created)
  return { ...created }
}

export async function demoDeleteFleetRelease(idOrVersion: string): Promise<void> {
  await sleep(40)
  const idx = demoFleetReleases.findIndex((r) => r.id === idOrVersion || r.version === idOrVersion)
  if (idx >= 0) demoFleetReleases.splice(idx, 1)
}

export async function demoUpsertFleetClusterPolicy(policy: FleetClusterPolicy): Promise<FleetClusterPolicy> {
  await sleep(50)
  if (!policy.cluster.trim()) throw new Error("集群名称不能为空")
  const next: FleetClusterPolicy = {
    ...policy,
    cluster: policy.cluster.trim(),
    updated_at: nowISO(),
    updated_by: "admin",
  }
  const idx = demoFleetPolicies.findIndex((p) => p.cluster === next.cluster)
  if (idx >= 0) demoFleetPolicies[idx] = next
  else demoFleetPolicies.push(next)
  return { ...next }
}

export async function demoDeleteFleetClusterPolicy(cluster: string): Promise<void> {
  await sleep(40)
  const idx = demoFleetPolicies.findIndex((p) => p.cluster === cluster)
  if (idx >= 0) demoFleetPolicies.splice(idx, 1)
}

export async function demoCreateFleetRollout(input: FleetRolloutCreateInput): Promise<FleetRollout> {
  await sleep(90)
  const rel = demoFleetReleases.find((r) => r.id === input.release_id) ?? demoFleetReleases[0]
  const mode = input.mode || "apply"
  const canary = input.canary_first !== false
  const batchSize = Math.max(1, input.batch_size || 2)
  const now = nowISO()

  const targets: FleetRolloutTargetState[] = input.targets.map((t, idx) => {
    const wave = canary ? (idx === 0 ? 1 : 2 + Math.floor((idx - 1) / batchSize)) : 1 + Math.floor(idx / batchSize)
    const pol = demoFleetPolicies.find((p) => p.cluster === t.cluster)
    const useDelegate = input.strategy === "delegate" || (input.strategy !== "self" && Boolean(pol?.delegate_instance) && pol?.delegate_instance !== t.instance)
    if (mode === "apply" && rel) {
      const inst = demoInstances.find((i) => i.cluster === t.cluster && i.instance === t.instance)
      if (inst && inst.status === "online") {
        inst.release_version = rel.version
        inst.release_commit = rel.commit
      }
    }
    return {
      cluster: t.cluster,
      instance: t.instance,
      key: `${t.cluster}/${t.instance}`,
      wave,
      strategy: useDelegate ? "delegate" : "self",
      delegate_instance: useDelegate ? pol?.delegate_instance : undefined,
      source_image: rel?.agent_image,
      effective_image: rel?.agent_image,
      sync_mirror: Boolean(pol?.sync_mirror),
      operation_id: `upg-demo-${randomHex(6)}`,
      phase: "succeeded",
      verified_version: rel?.version,
      verified_commit: rel?.commit,
      job_name: `doops-upgrade-${t.instance}-${randomHex(4)}`,
      job_namespace: "doops-system",
      started_at: now,
      finished_at: now,
      events: [
        {
          time: now,
          phase: "preflight",
          message: mode === "preflight" ? "演示预检通过：RBAC、镜像摘要与独立控制器均就绪" : "预检通过并已创建回滚快照",
        },
        {
          time: now,
          phase: "succeeded",
          message:
            mode === "preflight"
              ? "预检完成（未改动运行中 Agent）"
              : `已升级至 ${rel?.version || "目标版本"} 并完成隧道重连与 commit 核验`,
        },
      ],
    }
  })

  const totalWaves = Math.max(1, ...targets.map((t) => t.wave))
  const created: FleetRollout = {
    id: `rollout_demo_${randomHex(6)}`,
    release_id: rel?.id,
    target_version: rel?.version,
    target_commit: rel?.commit,
    source_image: rel?.agent_image,
    mode,
    strategy: input.strategy || "auto",
    canary_first: canary,
    batch_size: batchSize,
    pause_on_failure: input.pause_on_failure !== false,
    wait_for_drain: input.wait_for_drain !== false,
    drain_timeout_sec: input.drain_timeout_sec || 300,
    status: "succeeded",
    current_wave: totalWaves,
    total_waves: totalWaves,
    created_by: "usr_admin01",
    created_by_name: "admin",
    created_at: now,
    updated_at: now,
    finished_at: now,
    targets,
    summary: {
      total: targets.length,
      pending: 0,
      running: 0,
      succeeded: targets.length,
      failed: 0,
      rolled_back: 0,
      cancelled: 0,
    },
  }
  demoFleetRollouts.unshift(created)
  return created
}

export async function demoResumeFleetRollout(id: string): Promise<FleetRollout> {
  await sleep(50)
  const found = demoFleetRollouts.find((r) => r.id === id)
  if (!found) throw new Error("升级任务不存在")
  found.status = "succeeded"
  found.pause_reason = undefined
  found.updated_at = nowISO()
  return { ...found }
}

export async function demoCancelFleetRollout(id: string): Promise<FleetRollout> {
  await sleep(50)
  const found = demoFleetRollouts.find((r) => r.id === id)
  if (!found) throw new Error("升级任务不存在")
  found.status = "cancelled"
  found.updated_at = nowISO()
  return { ...found }
}

export async function demoRollbackFleetRollout(
  id: string,
  targets?: { cluster: string; instance: string }[],
): Promise<FleetRollout> {
  const source = demoFleetRollouts.find((r) => r.id === id)
  const list = targets ?? source?.targets.map((t) => ({ cluster: t.cluster, instance: t.instance })) ?? []
  return demoCreateFleetRollout({
    release_id: demoFleetReleases[demoFleetReleases.length - 1]?.id,
    targets: list,
    mode: "rollback",
  })
}

export async function demoDiscoverFleetTarget(input: {
  cluster: string
  instance: string
  namespace?: string
}): Promise<FleetDiscoverResult> {
  await sleep(60)
  return {
    action: "discover",
    outcome: "ok",
    found: true,
    namespace: input.namespace || "doops-system",
    workload: `doops-agent-${input.instance}`,
    current_image: "harbor.acme.example/doops/doops-agent@sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
    helm_release: `doops-agent-${input.instance}`,
    image_pull_secrets: ["registry-production"],
  }
}

// ===================== 受控服务在线安全预览隧道 =====================

export async function demoGetTunnelStatus(cluster: string, instance: string): Promise<TunnelStatus> {
  await sleep(50)
  const isStaging = cluster === "staging"
  return {
    configured: true,
    tunnelId: `tun_${cluster}_${instance}`,
    connected: !isStaging,
    sessionCount: isStaging ? 0 : 2,
    activeStreams: isStaging ? 0 : 1,
    connectedAt: ago(6),
    publicOrigin: "https://gateway.acme.example",
    routingMode: "subdomain_l7_authenticated",
    ports: isStaging
      ? [{ port: 5432, process: "postgres", protocol: "tcp", label: "PostgreSQL (仅内网 TCP)" }]
      : [
          { port: 8080, process: "cloud-portal", protocol: "http", label: "统一云门户 Web 服务" },
          { port: 3000, process: "openapi-preview", protocol: "http", label: "内部健康与状态页" },
          { port: 9090, process: "node-exporter", protocol: "http", label: "节点指标探针" },
        ],
    ...(isStaging ? { reason: "目标隧道边车当前离线，上线后自动恢复零入站安全预览" } : {}),
  }
}

export async function demoIssueTunnelPreviewGrant(params: {
  cluster: string
  instance: string
  port: number
  path?: string
}): Promise<TunnelPreviewGrant> {
  await sleep(50)
  const path = params.path?.trim() || "/"
  const tunnelId = `tun_${params.cluster}_${params.instance}`
  return {
    tunnelId,
    port: params.port,
    path,
    routingMode: "subdomain_l7_authenticated",
    previewUrl: "http://localhost:3000",
    expiresAt: new Date(Date.now() + 30 * 60_000).toISOString(),
  }
}

export async function demoIssueTunnelAgentToken(
  cluster: string,
  instance: string,
): Promise<TunnelAgentTokenResult> {
  await sleep(50)
  return {
    tunnelId: `tun_${cluster}_${instance}`,
    token: `dtun_demo_${randomHex(24)}`,
    connectUrl: "wss://gateway.acme.example/v1/agent/connect",
    expiresAt: new Date(Date.now() + 365 * 86_400_000).toISOString(),
  }
}
