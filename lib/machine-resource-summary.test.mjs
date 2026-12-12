import test from "node:test"
import assert from "node:assert/strict"
import {
  buildUnifiedMachineRows,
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

test("Given mixed snapshots and one relay Agent managing multiple CMDB machines, When summarized, Then machines stay separated from K8s/apps and unsampled SSH machines are surfaced accurately", () => {
  const resources = [
    makeSnap({ asset_id: "relay-host-1", asset_name: "relay-1", asset_kind: "skill", strategy: "skill:host-check", collector_method: "skill_script", cpu_percent: 20, memory_percent: 40, disk_percent: 30 }),
    makeSnap({ asset_id: "m-ssh-1", asset_name: "app-srv-01", asset_kind: "vm", collector_method: "ssh_skill_script", status: "warning", cpu_percent: 80, memory_percent: 60, disk_percent: 50 }),
    makeSnap({ asset_id: "k8s-main", asset_name: "prod-k8s", asset_kind: "k8s", collector_method: "k8s_api", status: "critical", cpu_percent: 95, memory_percent: 95, disk_percent: 95 }),
    makeSnap({ asset_id: "cluster-check", asset_name: "K8s 巡检", asset_kind: "skill", strategy: "skill:k8s-audit", collector_method: "skill_script", status: "critical" }),
  ]

  const registeredMachines = [
    { asset_id: "m-ssh-1", name: "app-srv-01", kind: "vm", address: "10.0.0.11", cluster: "prod", instance: "relay-1" },
    { asset_id: "m-ssh-2", name: "app-srv-02", kind: "vm", address: "10.0.0.12", cluster: "prod", instance: "relay-1" },
    { asset_id: "m-ssh-3", name: "db-srv-01", kind: "physical", address: "10.0.0.13", cluster: "prod", instance: "relay-1" },
  ]

  assert.equal(isMachineResourceSnapshot(resources[0]), true)
  assert.equal(isMachineResourceSnapshot(resources[1]), true)
  assert.equal(isSSHCollectedSnapshot(resources[1]), true)
  assert.equal(isMachineResourceSnapshot(resources[2]), false)
  assert.equal(isMachineResourceSnapshot(resources[3]), false)

  const summary = summarizeMachineResources(resources, registeredMachines)
  assert.equal(summary.machineSnapshots.length, 2)
  assert.equal(summary.otherSnapshots.length, 2)
  assert.equal(summary.agentCollectedCount, 1)
  assert.equal(summary.sshCollectedCount, 1)

  // Sharing the same relay Agent (prod/relay-1) must NOT mark m-ssh-2 and m-ssh-3 as sampled.
  assert.deepEqual(
    summary.unsampledMachines.map((m) => m.asset_id),
    ["m-ssh-2", "m-ssh-3"],
  )

  // Machine metrics must exclude the critical K8s snapshot.
  assert.equal(summary.metrics.avgCpuPercent, 50)
  assert.equal(summary.metrics.avgMemoryPercent, 50)
  assert.equal(summary.metrics.avgDiskPercent, 40)
  assert.equal(summary.metrics.healthyCount, 1)
  assert.equal(summary.metrics.warningCount, 1)
  assert.equal(summary.metrics.criticalOrOfflineCount, 0)

  const rows = buildUnifiedMachineRows(summary.machineSnapshots, summary.registeredMachines)
  assert.equal(rows.length, 4)
  // Warning sampled machine sorts before healthy sampled machine and unsampled CMDB machines.
  assert.equal(rows[0].assetId, "m-ssh-1")
  assert.equal(rows[0].sampled, true)
  assert.equal(rows[0].viaSSH, true)
  assert.equal(rows[1].assetId, "relay-host-1")
  assert.equal(rows[1].machine, null)
  assert.deepEqual(
    rows.slice(2).map((r) => ({ id: r.assetId, sampled: r.sampled, reason: r.unsampledReason })),
    [
      { id: "m-ssh-2", sampled: false, reason: "未绑定受管 SSH 凭据" },
      { id: "m-ssh-3", sampled: false, reason: "未绑定受管 SSH 凭据" },
    ],
  )
})
