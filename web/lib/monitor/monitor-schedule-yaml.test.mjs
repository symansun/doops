import assert from "node:assert/strict"
import test from "node:test"
import {
  formatMonitorSchedulesYaml,
  parseAndPlanScheduleYaml,
  parseIntervalSeconds,
} from "./monitor-schedule-yaml.ts"

test("parseIntervalSeconds parses day/hour/minute/second formats strictly", () => {
  assert.equal(parseIntervalSeconds("15m"), 900)
  assert.equal(parseIntervalSeconds("1h30m"), 5400)
  assert.equal(parseIntervalSeconds("1d"), 86400)
  assert.equal(parseIntervalSeconds("bad"), null)
})

test("formatMonitorSchedulesYaml round-trips cleanly and plans create/update/errors", () => {
  const existing = [
    {
      id: "sched-1",
      name: "主机基线巡检",
      enabled: true,
      interval_seconds: 3600,
      scope_mode: "targets",
      targets: [{ cluster: "c1", instance: "a1" }],
      skills: ["inspect-host"],
      inputs: { CREDS_REF: "demo-cred" },
    },
  ]
  const yaml = formatMonitorSchedulesYaml(existing)
  assert.match(yaml, /apiVersion: doops\.sh\/v1alpha1/)
  assert.match(yaml, /kind: MonitorSchedule/)

  const roundTrip = parseAndPlanScheduleYaml(yaml, existing)
  assert.equal(roundTrip.issues.length, 0)
  assert.equal(roundTrip.items.length, 1)
  assert.equal(roundTrip.items[0].op, "update")
  assert.equal(roundTrip.items[0].existingId, "sched-1")
  assert.deepEqual(roundTrip.items[0].spec.targets, [{ cluster: "c1", instance: "a1" }])

  const mixed = `${yaml}
---
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  name: 新建网站探活
spec:
  interval: 15m
  skills:
    - web-probe
---
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  name: 含明文口令被拒
spec:
  interval: 15m
  inputs:
    password: secret-value
`
  const plan = parseAndPlanScheduleYaml(mixed, existing)
  assert.equal(plan.items.length, 2)
  assert.equal(plan.items[0].op, "update")
  assert.equal(plan.items[1].op, "create")
  assert.equal(plan.issues.length, 1)
  assert.match(plan.issues[0].message, /明文口令/)
})
