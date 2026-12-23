import test from "node:test"
import assert from "node:assert/strict"
import {
  detectMachineOsRisk,
  filterMachineAuditEvents,
  formatMachineTimestamp,
  formatUptime,
  matchRelatedBusinessSystems,
  parseMachineTags,
  parseTopProcessEntries,
} from "./machine-detail.ts"

test("parseMachineTags extracts governance metadata cleanly", () => {
  const parsed = parseMachineTags([
    "active",
    "os=linux",
    "sys=core-portal",
    "tier=core",
    "zone=hci",
    "重点资产",
    "owner=张老师",
    "custom-tag",
  ])
  assert.deepEqual(parsed.sysKeys, ["core-portal"])
  assert.equal(parsed.tier, "core")
  assert.equal(parsed.tierLabel, "核心级")
  assert.equal(parsed.zone, "hci")
  assert.equal(parsed.os, "linux")
  assert.equal(parsed.owner, "张老师")
  assert.equal(parsed.isCore, true)
  assert.deepEqual(parsed.otherTags, ["custom-tag"])
})

test("detectMachineOsRisk flags CentOS 7 EOL from machine name or os_info", () => {
  const risk = detectMachineOsRisk("核心门户（基础框架）_centos7.9", "", ["os=linux"])
  assert.ok(risk)
  assert.match(risk.label, /CentOS 7/)
  assert.equal(detectMachineOsRisk("app-server-ubuntu24", "Ubuntu 24.04 LTS", []), null)
})

test("matchRelatedBusinessSystems links sys=* tag and name matches", () => {
  const systems = [
    { asset_id: "core-portal", name: "核心门户", owner: "教务处" },
    { asset_id: "oa-portal", name: "协同办公", owner: "信息中心" },
  ]
  const matched = matchRelatedBusinessSystems(
    { asset_id: "edge-a-198-51-100-126", name: "核心门户_centos7.9", tags: ["sys=core-portal"] },
    systems,
  )
  assert.deepEqual(matched.map((s) => s.asset_id), ["core-portal"])
})

test("parseTopProcessEntries parses name and percent from snapshot details", () => {
  const entries = parseTopProcessEntries({
    cluster: "prod-east",
    instance: "admin",
    asset_id: "m1",
    asset_name: "m1",
    asset_kind: "machine",
    strategy: "ssh",
    collector_method: "ssh",
    collected_at_ms: Date.now(),
    status: "ok",
    online: true,
    stale: false,
    tags: [],
    details: { top_processes: ["java (11%)", "kubelet (5%)", "dockerd (4%)"] },
  })
  assert.deepEqual(entries, [
    { name: "java", percent: 11, raw: "java (11%)" },
    { name: "kubelet", percent: 5, raw: "kubelet (5%)" },
    { name: "dockerd", percent: 4, raw: "dockerd (4%)" },
  ])
})

test("formatUptime and formatMachineTimestamp produce readable Chinese text", () => {
  assert.equal(formatUptime(42 * 86400 + 5 * 3600), "42 天 5 小时")
  assert.notEqual(formatMachineTimestamp("2026-12-13T16:41:00.78261045Z"), "2026-12-13T16:41:00.78261045Z")
  assert.equal(formatMachineTimestamp(null), "—")
})

test("filterMachineAuditEvents matches events referencing asset_id or IP", () => {
  const events = [
    { id: 1, username: "admin", action: "ssh_terminal", command_summary: "ssh edge-a-198-51-100-126", status: "ok", started_at: "2026-12-13T10:00:00Z" },
    { id: 2, username: "alice", action: "exec", command_summary: "ls /tmp", status: "ok", started_at: "2026-12-13T10:01:00Z" },
    { id: 3, username: "bob", action: "sftp", command_summary: "download 198.51.100.126:/var/log/app.log", status: "ok", started_at: "2026-12-13T10:02:00Z" },
  ]
  const matched = filterMachineAuditEvents(events, { asset_id: "edge-a-198-51-100-126", address: "198.51.100.126" })
  assert.deepEqual(matched.map((e) => e.id), [1, 3])
})
