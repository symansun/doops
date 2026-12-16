import assert from "node:assert/strict"
import test from "node:test"
import {
  formatShortCommit,
  isRolloutActive,
  ROLLOUT_STATUS_LABELS,
  selectDriftedOnlineTargetKeys,
  TARGET_PHASE_LABELS,
  VERSION_STATE_LABELS,
} from "./fleet-upgrade.ts"

test("formatShortCommit truncates full commits and handles empty values", () => {
  assert.equal(formatShortCommit("08c48c6327b50fbf14dc2cc2e15779f99b9e5a6d"), "08c48c63")
  assert.equal(formatShortCommit("abc123"), "abc123")
  assert.equal(formatShortCommit(""), "—")
  assert.equal(formatShortCommit(undefined), "—")
})

test("isRolloutActive identifies running and pending rollouts only", () => {
  assert.equal(isRolloutActive("running"), true)
  assert.equal(isRolloutActive("pending"), true)
  assert.equal(isRolloutActive("paused"), false)
  assert.equal(isRolloutActive("succeeded"), false)
  assert.equal(isRolloutActive("failed"), false)
  assert.equal(isRolloutActive("cancelled"), false)
})

test("selectDriftedOnlineTargetKeys returns only online drifted or unknown agents", () => {
  const keys = selectDriftedOnlineTargetKeys([
    { cluster: "zheyin", instance: "admin", key: "zheyin/admin", status: "online", version_state: "aligned", upgrade_audit: true, delegate_upgrade: true, active_ops: 0, queued_ops: 0, busy: false, effective_strategy: "self", sync_mirror: false },
    { cluster: "zheyin", instance: "xct", key: "zheyin/xct", status: "online", version_state: "drifted", upgrade_audit: true, delegate_upgrade: false, active_ops: 0, queued_ops: 0, busy: false, effective_strategy: "delegate", sync_mirror: false },
    { cluster: "zheyin", instance: "legacy", key: "zheyin/legacy", status: "online", version_state: "unknown", upgrade_audit: false, delegate_upgrade: false, active_ops: 0, queued_ops: 0, busy: false, effective_strategy: "delegate", sync_mirror: false },
    { cluster: "zheyin", instance: "offline-node", key: "zheyin/offline-node", status: "offline", version_state: "offline", upgrade_audit: false, delegate_upgrade: false, active_ops: 0, queued_ops: 0, busy: false, effective_strategy: "delegate", sync_mirror: false },
  ])
  assert.deepEqual(keys, ["zheyin/xct", "zheyin/legacy"])
})

test("upgrade status, phase, and version labels cover core states", () => {
  assert.equal(ROLLOUT_STATUS_LABELS.paused, "已暂停")
  assert.equal(TARGET_PHASE_LABELS.waiting_reconnect, "等待重连验收")
  assert.equal(TARGET_PHASE_LABELS.rolled_back, "已自动回滚")
  assert.equal(VERSION_STATE_LABELS.drifted, "版本落后/漂移")
})
