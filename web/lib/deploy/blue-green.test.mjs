import assert from "node:assert/strict"
import test from "node:test"
import { planBlueGreen, verifyBlueGreenBaseline } from "./blue-green.ts"

test("a new plan uses the verified live release after a completed rollback, never an outstanding candidate", () => {
  const site = { slug: "courses", revision: 1, state: "verified", gatewaysApplied: 2, gatewaysTotal: 2,
    activeNamespace: "teaching", activeService: "courses", activeUID: "uid-1", activeVersion: "v1", activeExpiresAt: new Date(Date.now() + 600_000).toISOString() }
  const receipt = { originId: "courses", revision: 2, state: "ready", rolledBack: true, sites: [site] }
  const verify = (changes = {}, live = {}) => verifyBlueGreenBaseline({ ...receipt, sites: [{ ...site, ...live }], ...changes }, "v1")
  verify()
  verify({ state: "expired" })
  verify({ state: "verified", revision: 1, rolledBack: undefined })
  verify({ state: "unregistered", revision: 0, rolledBack: undefined, sites: [] })
  for (const activeExpiresAt of [undefined, "invalid", new Date(Date.now() - 1).toISOString()]) {
    assert.throws(() => verify({}, { activeExpiresAt }), /人工重新核验.*同一版本、同一 Service.*审核续期/)
  }
  for (const changes of [
    { rolledBack: undefined }, { rolledBack: false }, { state: "pending_sync" }, { revision: 1 }, { sites: [] }, { sites: [site, site] },
  ]) assert.throws(() => verify(changes), /在用源站/)
  for (const live of [
    { activeUID: "" }, { activeVersion: "v2" }, { activeNamespace: "" }, { activeService: "" }, { gatewaysApplied: 1 }, { state: "published" },
  ]) assert.throws(() => verify({}, live), /在用源站/)
})

test("a baseline that expires during inspection stops the model call", async t => {
  const network = t.mock.method(globalThis, "fetch", async () => { throw new Error("unexpected request") })
  const plan = { revision: 2, activeExpiresAt: new Date(Date.now() - 1).toISOString() }
  await assert.rejects(planBlueGreen({}, {}, plan, "", new AbortController().signal), /审核续期/)
  assert.equal(network.mock.callCount(), 0)
})
