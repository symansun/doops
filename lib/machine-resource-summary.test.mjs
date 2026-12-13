import test from "node:test"
import assert from "node:assert/strict"
import {
  buildUnifiedMachineRows,
  classifyMachineHealth,
  extractTopProcesses,
  formatGiBUsage,
  isMachineResourceSnapshot,
  isSSHCollectedSnapshot,
  summarizeMachineResources,
} from "./machine-resource-summary.ts"

function makeSnap(overrides = {}) {
  return {
    cluster: "prod",
    instance: "relay-1",
    asset_id: "m-1",
    asset_name: "node-1",
    asset_kind: "vm",
    strategy: "host_probe",
    collector_method: "agent_native",
    collected_at_ms: 1700000000000,
    status: "ok",
    online: true,
    stale: false,
    cpu_percent: 25,
    cpu_cores: 2,
    cpu_total_cores: 8,
    memory_percent: 50,
    memory_used_bytes: 4 * 1024 ** 3,
    memory_total_bytes: 8 * 1024 ** 3,
    disk_percent: 40,
    disk_used_bytes: 40 * 1024 ** 3,
    disk_total_bytes: 100 * 1024 ** 3,
    tags: [],
    ...overrides,
  }
}

test("Given mixed snapshots and one relay Agent managing multiple CMDB machines, When summarized, Then Agent self-skill rows and K8s/apps stay excluded from Machine Resources and unsampled SSH machines are surfaced accurately", () => {
  const resources = [
    makeSnap({ asset_id: "inspect-host", asset_name: "主机资源与安全基线巡检 Skill", asset_kind: "skill", strategy: "skill:host-check", collector_method: "agent_skill", cpu_percent: 20, memory_percent: 40, disk_percent: 30 }),
    makeSnap({ asset_id: "m-ssh-1", asset_name: "app-srv-01", asset_kind: "vm", collector_method: "ssh_skill_script", status: "warning", cpu_percent: 80, memory_percent: 60, disk_percent: 50 }),
    makeSnap({ asset_id: "k8s-main", asset_name: "prod-k8s", asset_kind: "k8s", collector_method: "k8s_api", status: "critical", cpu_percent: 95, memory_percent: 95, disk_percent: 95 }),
    makeSnap({ asset_id: "cluster-check", asset_name: "K8s 巡检", asset_kind: "skill", strategy: "skill:k8s-audit", collector_method: "skill_script", status: "critical" }),
  ]

  const registeredMachines = [
    { asset_id: "m-ssh-1", name: "app-srv-01", kind: "vm", address: "10.0.0.11", cluster: "prod", instance: "relay-1" },
    { asset_id: "m-ssh-2", name: "app-srv-02", kind: "vm", address: "10.0.0.12", cluster: "prod", instance: "relay-1" },
    { asset_id: "m-ssh-3", name: "db-srv-01", kind: "physical", address: "10.0.0.13", cluster: "prod", instance: "relay-1" },
  ]

  // Agent self-inspection skill snapshots are NOT machines.
  assert.equal(isMachineResourceSnapshot(resources[0]), false)
  assert.equal(isMachineResourceSnapshot(resources[1]), true)
  assert.equal(isSSHCollectedSnapshot(resources[1]), true)
  assert.equal(isMachineResourceSnapshot(resources[2]), false)
  assert.equal(isMachineResourceSnapshot(resources[3]), false)

  const summary = summarizeMachineResources(resources, registeredMachines)
  assert.equal(summary.machineSnapshots.length, 1)
  assert.equal(summary.otherSnapshots.length, 3)
  assert.equal(summary.agentCollectedCount, 0)
  assert.equal(summary.sshCollectedCount, 1)

  // Sharing the same relay Agent (prod/relay-1) must NOT mark m-ssh-2 and m-ssh-3 as sampled.
  assert.deepEqual(
    summary.unsampledMachines.map((m) => m.asset_id),
    ["m-ssh-2", "m-ssh-3"],
  )

  // Machine metrics must exclude Agent self-skill and K8s snapshots.
  assert.equal(summary.metrics.avgCpuPercent, 80)
  assert.equal(summary.metrics.avgMemoryPercent, 60)
  assert.equal(summary.metrics.avgDiskPercent, 50)
  assert.equal(summary.metrics.healthyCount, 0)
  assert.equal(summary.metrics.warningCount, 1)
  assert.equal(summary.metrics.criticalOrOfflineCount, 0)

  const rows = buildUnifiedMachineRows(summary.machineSnapshots, summary.registeredMachines)
  assert.equal(rows.length, 3)
  assert.equal(rows[0].assetId, "m-ssh-1")
  assert.equal(rows[0].sampled, true)
  assert.equal(rows[0].viaSSH, true)
  assert.deepEqual(
    rows.slice(1).map((r) => ({ id: r.assetId, sampled: r.sampled, reason: r.unsampledReason })),
    [
      { id: "m-ssh-2", sampled: false, reason: "未绑定受管 SSH 凭据" },
      { id: "m-ssh-3", sampled: false, reason: "未绑定受管 SSH 凭据" },
    ],
  )
})

test("classifyMachineHealth, extractTopProcesses, and formatGiBUsage derive machine-first status and resource copy", () => {
  assert.equal(classifyMachineHealth(null).bucket, "unsampled")
  assert.equal(classifyMachineHealth({ online: false, status: "offline" }).bucket, "critical")
  assert.equal(classifyMachineHealth({ online: true, status: "ok", cpu_percent: 92 }).bucket, "critical")
  assert.equal(classifyMachineHealth({ online: true, status: "ok", disk_percent: 84 }).bucket, "warning")
  assert.equal(classifyMachineHealth({ online: true, status: "ok", cpu_percent: 24, memory_percent: 45, disk_percent: 38 }).bucket, "healthy")

  const procs = extractTopProcesses({
    details: {
      top_cpu_processes: [
        { name: "java", cpu_percent: 42.3 },
        { comm: "mysqld", mem_percent: 18.1 },
        "nginx",
        "redis-server",
      ],
    },
  }, 3)
  assert.deepEqual(procs, ["java (42%)", "mysqld (18%)", "nginx"])
  assert.equal(formatGiBUsage(16 * 1024 ** 3, 64 * 1024 ** 3), "16.0/64G")
})
