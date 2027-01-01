import assert from "node:assert/strict"
import test from "node:test"
import { buildWebsiteHealth, selectWebsites, websiteReportIds } from "./website-health.ts"

const base = "https://school.example.edu/"
const mobile = base + "Mobile"
const target = ["campus", "gateway"]
function detail(id, at, endpoints, instance = target[1]) {
  return {
    run: { id, skills: ["inspect-app-web"], finished_at_ms: at },
    items: [{
      cluster: target[0], instance, finished_at_ms: at,
      artifact_json: { endpoints, traffic_top: [{ domain: "school.example.edu", today_pv: 98 }] },
    }],
  }
}

test("A failing secondary entry is selected even if another report only covered the healthy primary", () => {
  const phone = detail("phone", 300, [{ url: mobile, status: "critical", status_code: 503 }])
  const main = detail("desktop", 400, [{ url: base, status: "pass", status_code: 200 }])
  const previous = detail("previous", 100, [{ url: mobile, status: "pass", status_code: 200 }])
  assert.deepEqual(websiteReportIds({
    recent_runs: [main.run, phone.run, { id: "still-running", status: "running", skills: ["inspect-app-web"] }],
    resources: [{ asset_kind: "app", run_id: "phone" }, { asset_kind: "app", run_id: "previous" }],
  }), ["desktop", "phone", "previous"])
  const lookup = buildWebsiteHealth([main, phone, previous])
  const sites = [base, mobile].map(url => ({ url, probe: lookup(url, ...target) }))
  assert.equal(sites[0].probe.code, 200)
  assert.equal(selectWebsites(sites, "all")[0].url, mobile)
  assert.equal(selectWebsites(sites, "ok").length, 0)
  assert.deepEqual(selectWebsites(sites, "traffic_abnormal").map(s => s.probe.runId), ["phone"])
})

test("Unknown, expired, candidate, missing or unreadable endpoint observations never count as pass", () => {
  const original = detail("old", 20, [{ url: mobile, status: "pass" }])
  for (const status of [undefined, "info", "unrecognized"]) {
    const current = detail("new", 30, [{ url: mobile, status, status_code: 200 }])
    assert.equal(buildWebsiteHealth([original, current])(mobile).status, "unknown")
  }
  assert.equal(buildWebsiteHealth([original], { from_ms: 21 })(mobile).status, "unknown")
  assert.equal(buildWebsiteHealth([original], { resources: [
    { cluster: target[0], instance: target[1], asset_kind: "app", run_id: "old", stale: true },
  ] })(mobile).status, "unknown")
  assert.equal(buildWebsiteHealth([original], undefined, true)(mobile).status, "unknown")
  assert.equal(buildWebsiteHealth([original, detail("missing", 30, [])])(mobile).status, "unknown")
})

test("A missing retest preserves a known failure until a later pass on the same exact target and path", () => {
  const current = detail("issue", 20, [{ url: mobile, status: "failed", status_code: 500 }])
  const missing = detail("unavailable", 30, [{ url: mobile }])
  const another = detail("another", 40, [{ url: mobile, status: "pass" }], "other-agent")
  const reports = [missing, another, current]
  const get = buildWebsiteHealth(reports)
  const failed = get(mobile, ...target)
  assert.equal(failed.status, "critical")
  assert.equal(failed.uncertain, true)
  assert.equal(failed.runId, "issue")
  assert.equal(get(mobile), undefined)
  assert.equal(get(mobile.toLowerCase(), ...target), undefined)
  assert.equal(get(mobile, target[0], "other-agent").status, "pass")
  assert.equal(get(mobile, target[0], "unknown-agent"), undefined)
  const recovery = detail("recovered", 50, [{ url: mobile, status: "pass", status_code: 200 }])
  assert.equal(buildWebsiteHealth([...reports, recovery])(mobile, ...target).status, "pass")
})

test("Incomplete website checks cannot confirm recovery and unrelated empty reports do not invalidate a valid reading", () => {
  const previous = detail("ok", 20, [{ url: mobile, status: "pass" }])
  const unrelated = detail("other", 25, [])
  unrelated.run.skills = ["unrelated"]
  assert.equal(buildWebsiteHealth([previous, unrelated])(mobile).status, "pass")
  const empty = detail("empty", 30, [])
  empty.items = []
  assert.equal(buildWebsiteHealth([previous, empty])(mobile).status, "unknown")
  assert.equal(buildWebsiteHealth([previous], { to_ms: 19 })(mobile).status, "unknown")
  for (const item of [{ status: "offline" }, { artifact_truncated: true }, { artifact_state: "missing" }]) {
    const retest = detail("incomplete", 40, [{ url: mobile, status: "pass" }])
    Object.assign(retest.items[0], item)
    const failed = detail("failed", 35, [{ url: mobile, status: "warning" }])
    const probe = buildWebsiteHealth([retest, failed])(mobile)
    assert.equal(probe.status, "warning")
    assert.equal(probe.uncertain, true)
    assert.equal(probe.runId, "failed")
  }
})
