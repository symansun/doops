import assert from "node:assert/strict"
import test from "node:test"
import { getPairing, matchDomain, matchingDeliveryEvidence, readRequests, readStatus, submitAction } from "./doapp.ts"

const target = { cluster: "campus", instance: "demo", gateway: "https://ignored.invalid" }
const origin = { originId: "course", businessSystemRef: "classes", domain: "courses.example.test", targetRef: "campus-test" }
const signal = new AbortController().signal

test("matches only the exact site domain, never an empty domain, suffix or another site", () => {
  const list = [origin, { ...origin, domain: "" }]
  assert.equal(matchDomain(list, " Courses.Example.Test. "), origin)
  for (const name of ["", "courses.example.test:8080", "courses.example.test.evil", "evil.courses.example.test"]) {
    assert.equal(matchDomain(list, name), undefined)
  }
})

test("manual delivery only suggests evidence for one exact site on the launch target", () => {
  const evidence = { auditId: 801, version: "2.4.1" }
  const launch = { ...target, domain: "Courses.Example.Test.", evidence }
  const other = { ...origin, originId: "library", domain: "library.example.test" }
  const list = [origin, other]
  assert.equal(matchingDeliveryEvidence(launch, target, list, origin), evidence)
  assert.equal(matchingDeliveryEvidence(launch, target, list, other), undefined)
  assert.equal(matchingDeliveryEvidence(launch, { ...target, cluster: "another" }, list, origin), undefined)
  assert.equal(matchingDeliveryEvidence(launch, { ...target, instance: "other" }, list, origin), undefined)
  assert.equal(matchingDeliveryEvidence(launch, target, [origin, { ...other, domain: origin.domain }], origin), undefined)
  assert.equal(matchingDeliveryEvidence({ ...launch, domain: "" }, target, list, origin), undefined)
  assert.equal(matchingDeliveryEvidence({ ...launch, evidence: { ...evidence, auditId: 0 } }, target, list, origin), undefined)
  assert.equal(matchingDeliveryEvidence(undefined, target, list, origin), undefined)
})

test("the plugin checks target and origin before trusting responses and fails on malformed receipt", async (t) => {
  let response
  const calls = []
  t.mock.method(globalThis, "fetch", async (url, options) => {
    calls.push({ url, body: options.body && JSON.parse(options.body) })
    return Response.json(response)
  })
  response = { enabled: true, origins: [origin] }
  assert.deepEqual(await getPairing(target, signal), response)
  assert.equal(calls.at(-1).url, "/api/plugins/doapp?cluster=campus&instance=demo")
  response = { originId: origin.originId, state: "ready", revision: 3, sites: [] }
  assert.deepEqual(await readStatus(target, origin.originId, signal), response)
  assert.deepEqual(calls.at(-1).body, { action: "status", cluster: "campus", instance: "demo", originId: "course" })
  response = { ...response, sites: [{ slug: "course", state: "pending_sync", revision: 1, gatewaysApplied: 3, gatewaysTotal: 2 }] }
  await assert.rejects(readStatus(target, origin.originId, signal), /源站回执/)
  response = { ...response, originId: "other", sites: [] }
  await assert.rejects(readStatus(target, origin.originId, signal), /源站回执/)
  response = { requests: [{ ...origin, state: "pending", targetRef: "unpaired" }] }
  await assert.rejects(readRequests(target, origin, signal), /不符/)
  response = { originId: origin.originId, state: "withdrawn", revision: 2, sites: [] }
  await assert.rejects(submitAction(target, origin.originId, { action: "withdraw", revision: 4 }), /回执未匹配/)
  assert.equal(calls.filter((c) => c.body?.action === "withdraw").length, 1)
})
