import assert from "node:assert/strict"
import test from "node:test"
import {
  findAlertAck,
  formatSilenceRemaining,
  formatSilenceScope,
  matchAlertSilence,
  parseTargetKeyScope,
} from "./alert-governance.ts"

test("matchAlertSilence matches scoped and global active silences and ignores expired ones", () => {
  const now = 1_700_000_000_000
  const silences = [
    {
      id: "sil_expired",
      cluster: "prod-east",
      instance: "admin",
      reason: "已过期",
      created_by: "admin",
      created_at_ms: now - 3600_000,
      ends_at_ms: now - 1000,
    },
    {
      id: "sil_target",
      cluster: "prod-east",
      instance: "admin",
      reason: "演出现场重保",
      created_by: "admin",
      created_at_ms: now - 1000,
      ends_at_ms: now + 7200_000,
    },
  ]

  const matched = matchAlertSilence(silences, { cluster: "prod-east", instance: "admin", asset_id: "host-1" }, now)
  assert.equal(matched?.id, "sil_target")

  const unmatched = matchAlertSilence(silences, { cluster: "hdu", instance: "node-121" }, now)
  assert.equal(unmatched, undefined)
})

test("findAlertAck matches unexpired ack and ignores expired ones", () => {
  const now = 1_700_000_000_000
  const acks = [
    { alert_key: "run:1", note: "排查中", acked_by: "ops", acked_at_ms: now - 1000, expires_at_ms: now + 60_000 },
    { alert_key: "run:2", note: "过期", acked_by: "ops", acked_at_ms: now - 60_000, expires_at_ms: now - 1000 },
    {
      alert_key: "run:shared",
      cluster: "prod-east",
      instance: "branch-node-02",
      note: "分节点认领",
      acked_by: "user-a",
      acked_at_ms: now - 1000,
      expires_at_ms: now + 60_000,
    },
  ]
  assert.equal(findAlertAck(acks, "run:1", now)?.acked_by, "ops")
  assert.equal(findAlertAck(acks, "run:2", now), undefined)
  // Target-scoped ack must only match the exact same target scope and never mask platform-wide or other-target alerts.
  assert.equal(findAlertAck(acks, "run:shared", now), undefined)
  assert.equal(findAlertAck(acks, "run:shared", now, { cluster: "prod-east", instance: "admin" }), undefined)
  assert.equal(
    findAlertAck(acks, "run:shared", now, { cluster: "prod-east", instance: "branch-node-02" })?.acked_by,
    "user-a",
  )
})

test("formatSilenceScope, formatSilenceRemaining and parseTargetKeyScope format accurately", () => {
  const now = 1_700_000_000_000
  assert.equal(
    formatSilenceScope({ id: "1", reason: "r", created_by: "a", created_at_ms: now, ends_at_ms: now + 60_000 }),
    "全局维护窗口",
  )
  assert.equal(
    formatSilenceScope({
      id: "2",
      cluster: "prod-east",
      instance: "admin",
      reason: "r",
      created_by: "a",
      created_at_ms: now,
      ends_at_ms: now + 60_000,
    }),
    "prod-east/admin",
  )
  assert.equal(formatSilenceRemaining(now + 125 * 60_000, now), "剩余 2 小时 5 分")
  assert.deepEqual(parseTargetKeyScope("prod-east/admin"), { cluster: "prod-east", instance: "admin" })
})
