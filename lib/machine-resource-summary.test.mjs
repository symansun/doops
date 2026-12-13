import test from "node:test"
import assert from "node:assert/strict"
import {
  buildUnifiedMachineRows,
  classifyMachineAssetType,
  classifyMachineConnectivity,
  classifyMachineHealth,
  classifyMachineLifecycle,
  extractOpenPorts,
  extractTopProcesses,
  filterDisplayMachineTags,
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
      { id: "m-ssh-2", sampled: false, reason: "未绑定 SSH 凭据" },
      { id: "m-ssh-3", sampled: false, reason: "未绑定 SSH 凭据" },
    ],
  )
})

test("buildUnifiedMachineRows treats status=pass as healthy, deduplicates legacy :skill snapshots, separates TCP probes, and excludes inactive machines from alarms", () => {
  const resources = [
    makeSnap({ asset_id: "m-pass", asset_name: "ok-node", asset_kind: "vm", collector_method: "ssh_skill_script", status: "pass", online: true, collected_at_ms: 2000 }),
    makeSnap({ asset_id: "m-pass:inspect-host", asset_name: "ok-node legacy", asset_kind: "vm", collector_method: "ssh_skill_script", status: "warning", online: true, collected_at_ms: 1000 }),
    makeSnap({ asset_id: "m-win", asset_name: "win-node", asset_kind: "physical", collector_method: "tcp_reachability_probe", status: "pass", online: true, response_time_ms: 1.5, details: { reachability: "reachable", open_ports: [3389, 80] }, collected_at_ms: 2000 }),
    makeSnap({ asset_id: "m-retired", asset_name: "retired-node", asset_kind: "physical", collector_method: "tcp_reachability_probe", status: "critical", online: false, error_rate: 100, details: { reachability: "unreachable", open_ports: [] }, collected_at_ms: 2000 }),
  ]
  const registered = [
    { asset_id: "m-pass", name: "ok-node", kind: "vm", address: "10.0.0.1", tags: ["active", "os=linux"] },
    { asset_id: "m-win", name: "win-node", kind: "physical", address: "10.0.0.2", tags: ["active", "os=windows"] },
    { asset_id: "m-retired", name: "retired-node", kind: "physical", address: "10.0.0.3", tags: ["inactive", "os=unknown"] },
  ]
  const summary = summarizeMachineResources(resources, registered)
  assert.equal(summary.machineSnapshots.length, 3)
  assert.equal(summary.sshCollectedCount, 1)
  assert.equal(summary.tcpCollectedCount, 2)
  assert.equal(summary.metrics.healthyCount, 2)
  assert.equal(summary.metrics.criticalOrOfflineCount, 0)
  assert.equal(summary.metrics.inactiveCount, 1)

  const rows = buildUnifiedMachineRows(summary.machineSnapshots, summary.registeredMachines)
  assert.equal(rows.length, 3)
  assert.equal(rows.filter((r) => r.attention).length, 0)
  const winRow = rows.find((r) => r.assetId === "m-win")
  assert.equal(winRow?.viaTCP, true)
  assert.equal(winRow?.viaSSH, false)
  assert.equal(winRow?.connectivity.label, "TCP 连通")
  assert.equal(rows[rows.length - 1].assetId, "m-retired")
  assert.equal(rows[rows.length - 1].lifecycle.label, "已停用")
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

test("classifyMachineLifecycle, classifyMachineAssetType, and classifyMachineConnectivity expose active/inactive, OS/core type, and SSH/TCP reachability", () => {
  assert.equal(classifyMachineLifecycle(["active", "os=linux"]).label, "在用")
  assert.equal(classifyMachineLifecycle(["inactive", "os=windows"]).label, "已停用")
  assert.equal(classifyMachineLifecycle([]).label, "未标注")

  const winCore = classifyMachineAssetType({ kind: "physical", tags: ["active", "os=windows", "tier=core", "sys=misc"] })
  assert.deepEqual(winCore, { osBucket: "windows", osLabel: "Windows", kindLabel: "物理机", isCore: true })
  assert.deepEqual(filterDisplayMachineTags(["active", "os=windows", "tier=core", "sys=misc", "zone=dc-center"]), ["sys=misc", "zone=dc-center"])

  assert.equal(classifyMachineConnectivity(null, null).bucket, "unprobed")

  const tcpOk = classifyMachineConnectivity(
    { tags: ["active", "os=windows"] },
    {
      collector_method: "tcp_reachability_probe",
      status: "pass",
      online: true,
      response_time_ms: 2.3,
      error_rate: 0,
      details: { reachability: "reachable", open_ports: [3389, 445, 5985] },
    },
  )
  assert.equal(tcpOk.bucket, "reachable")
  assert.equal(tcpOk.label, "TCP 连通")
  assert.deepEqual(tcpOk.openPorts, [3389, 445, 5985])
  assert.deepEqual(extractOpenPorts({ details: { open_ports: [3389, 445] } }), [3389, 445])

  const tcpDown = classifyMachineConnectivity(
    { tags: ["inactive", "os=windows"] },
    {
      collector_method: "tcp_reachability_probe",
      status: "critical",
      online: false,
      error_rate: 100,
      details: { reachability: "unreachable", open_ports: [] },
    },
  )
  assert.equal(tcpDown.bucket, "unreachable")
  assert.equal(tcpDown.label, "不通")

  const sshAuthFail = classifyMachineConnectivity(
    { tags: ["active", "os=linux"] },
    {
      collector_method: "ssh_skill_script",
      status: "critical",
      online: false,
      error_rate: 100,
      details: { reachability: "auth_failed", reason: "auth_failed" },
    },
  )
  assert.equal(sshAuthFail.bucket, "unreachable")
  assert.equal(sshAuthFail.label, "认证失败")

  const sshOk = classifyMachineConnectivity(
    { tags: ["active", "os=linux"], ssh_credential: { username: "root" } },
    {
      collector_method: "ssh_skill_script",
      status: "pass",
      online: true,
      cpu_percent: 15,
      memory_percent: 40,
      disk_percent: 30,
      details: { reachability: "reachable" },
    },
  )
  assert.equal(sshOk.bucket, "reachable")
  assert.equal(sshOk.label, "SSH 连通")
})

test("classifyMachineHealth treats POSIX sh fallback with normal metrics as healthy, promotes >=90% fallback hosts to critical, and classifies SSH type 51 rejections as auth_failed", () => {
  const healthyCentos = makeSnap({
    asset_id: "m-c7-ok",
    collector_method: "ssh_skill_script",
    status: "warning",
    online: true,
    cpu_percent: 12,
    memory_percent: 35,
    disk_percent: 22,
    issues: [{ id: "runtime.python3", status: "warning", value: "posix_fallback", detail: "未检测到 python3" }],
  })
  assert.equal(classifyMachineHealth(healthyCentos).bucket, "healthy")

  const burningNfs = makeSnap({
    asset_id: "m-c7-disk",
    collector_method: "ssh_skill_script",
    status: "warning",
    online: true,
    cpu_percent: 1,
    memory_percent: 10,
    disk_percent: 98.5,
    issues: [{ id: "runtime.python3", status: "warning", value: "posix_fallback", detail: "未检测到 python3" }],
  })
  assert.equal(classifyMachineHealth(burningNfs).bucket, "critical")

  const type51AuthFail = classifyMachineConnectivity(
    { tags: ["active", "os=linux"] },
    {
      collector_method: "ssh_skill_script",
      status: "critical",
      online: false,
      error_rate: 100,
      details: { reachability: "unreachable", reason: "ssh_skill_script_failed" },
      issue_summary: "ssh handshake 10.0.0.9:22: ssh: handshake failed: ssh: unexpected message type 51 (expected 60)",
    },
  )
  assert.equal(type51AuthFail.label, "认证失败")

  const bmcSegv = classifyMachineConnectivity(
    { tags: ["active", "os=linux"] },
    {
      collector_method: "ssh_skill_script",
      status: "critical",
      online: false,
      error_rate: 100,
      details: { reachability: "unreachable", reason: "ssh_skill_script_failed" },
      issue_summary: "SSH command failed: Process exited with status 139 from signal SEGV",
    },
  )
  assert.equal(bmcSegv.label, "采集异常")

  const summary = summarizeMachineResources(
    [healthyCentos, burningNfs],
    [
      { asset_id: "m-c7-ok", name: "c7-ok", kind: "vm", tags: ["active", "os=linux"] },
      { asset_id: "m-c7-disk", name: "c7-nfs", kind: "vm", tags: ["active", "os=linux"] },
    ],
  )
  assert.equal(summary.metrics.healthyCount, 1)
  assert.equal(summary.metrics.warningCount, 0)
  assert.equal(summary.metrics.criticalOrOfflineCount, 1)
  const rows = buildUnifiedMachineRows(summary.machineSnapshots, summary.registeredMachines)
  assert.equal(rows[0].assetId, "m-c7-disk")
  assert.equal(rows[0].attention, true)
  assert.equal(rows[1].assetId, "m-c7-ok")
  assert.equal(rows[1].attention, false)
})
