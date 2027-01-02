import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import test from "node:test"
import {
  DEFAULT_MONITOR_OVERVIEW_TTL_MS,
  buildMonitorOverviewCacheKey,
  createMonitorOverviewStore,
} from "./use-monitor-overview.ts"

const adminSession = {
  gateway: "https://gw.example",
  username: "admin",
  tokenId: "tok_admin_1",
  issuedAt: "2026-12-11T00:00:00Z",
  isAdmin: true,
  demo: false,
}

const userSession = {
  gateway: "https://gw.example",
  username: "alice",
  tokenId: "tok_alice_1",
  issuedAt: "2026-12-11T00:00:00Z",
  isAdmin: false,
  demo: false,
}

const otherGatewayAdmin = {
  gateway: "https://gw2.example",
  username: "admin",
  tokenId: "tok_admin_1",
  issuedAt: "2026-12-11T00:00:00Z",
  isAdmin: true,
  demo: false,
}

function makeOverview(tag) {
  return {
    range: "1h",
    from_ms: 1,
    to_ms: 2,
    summary: { total: 1, ok: 1, warning: 0, critical: 0, offline: 0 },
    resources: [{ asset_id: tag }],
    trends: [],
    recent_alerts: [],
    recent_runs: [],
  }
}

test("Given monitor overview cache keys, When session identity or query params differ, Then keys stay strictly isolated", () => {
  const kAdmin1h = buildMonitorOverviewCacheKey(adminSession, { range: "1h" })
  const kAdmin24h = buildMonitorOverviewCacheKey(adminSession, { range: "24h" })
  const kAdminCluster = buildMonitorOverviewCacheKey(adminSession, { range: "1h", cluster: "prod" })
  const kAdminKind = buildMonitorOverviewCacheKey(adminSession, { range: "1h", kind: "vm" })
  const kUser1h = buildMonitorOverviewCacheKey(userSession, { range: "1h" })
  const kOtherGw = buildMonitorOverviewCacheKey(otherGatewayAdmin, { range: "1h" })
  const kRotatedToken = buildMonitorOverviewCacheKey({ ...adminSession, tokenId: "tok_admin_2" }, { range: "1h" })

  const all = new Set([kAdmin1h, kAdmin24h, kAdminCluster, kAdminKind, kUser1h, kOtherGw, kRotatedToken])
  assert.equal(all.size, 7, "distinct sessions, tokens, gateways, and query parameters must never collide")
})

test("Given shared monitor overview store, When loading concurrently, within TTL, after TTL, and with force refresh, Then dedup and cache lifecycle hold", async () => {
  let clock = 1_000
  let calls = 0

  const store = createMonitorOverviewStore({
    now: () => clock,
    defaultTtlMs: DEFAULT_MONITOR_OVERVIEW_TTL_MS,
    fetcher: async (_session, opts) => {
      calls += 1
      const currentCall = calls
      return makeOverview(`${opts.range ?? "1h"}-call-${currentCall}`)
    },
  })

  // 1. Concurrent in-flight deduplication: two callers share one fetch, and one aborting does not cancel the other.
  let releasePending = null
  const dedupStore = createMonitorOverviewStore({
    now: () => clock,
    fetcher: async () => {
      calls += 1
      return new Promise((resolve) => {
        releasePending = resolve
      })
    },
  })

  const ctrlA = new AbortController()
  const pA = dedupStore.load(adminSession, { range: "1h" }, { signal: ctrlA.signal })
  const pB = dedupStore.load(adminSession, { range: "1h" })
  assert.equal(calls, 1, "concurrent requests for the same key must deduplicate into one fetch")

  ctrlA.abort()
  await assert.rejects(pA, (err) => err?.name === "AbortError")
  releasePending?.(makeOverview("shared-result"))
  const resB = await pB
  assert.equal(resB.resources[0].asset_id, "shared-result")

  // 2. Cache hit within TTL returns immediately without another fetch.
  clock += 5_000
  const hit = await dedupStore.load(adminSession, { range: "1h" })
  assert.equal(hit.resources[0].asset_id, "shared-result")
  assert.equal(calls, 1)

  // 3. TTL expiry triggers a fresh fetch.
  calls = 0
  const first = await store.load(adminSession, { range: "1h" })
  assert.equal(first.resources[0].asset_id, "1h-call-1")
  assert.equal(calls, 1)

  clock += DEFAULT_MONITOR_OVERVIEW_TTL_MS - 1
  const stillFresh = await store.load(adminSession, { range: "1h" })
  assert.equal(stillFresh.resources[0].asset_id, "1h-call-1")
  assert.equal(calls, 1)

  clock += 1
  assert.equal(store.peek(adminSession, { range: "1h" }), null, "expired entry must not be peeked")
  const refreshed = await store.load(adminSession, { range: "1h" })
  assert.equal(refreshed.resources[0].asset_id, "1h-call-2")
  assert.equal(calls, 2)

  // 4. Explicit force=true bypasses fresh TTL cache.
  const forced = await store.load(adminSession, { range: "1h" }, { force: true })
  assert.equal(forced.resources[0].asset_id, "1h-call-3")
  assert.equal(calls, 3)

  // 5. Session isolation: userSession never receives adminSession's cached entry; invalidate(adminSession) leaves userSession intact.
  const userData = await store.load(userSession, { range: "1h" })
  assert.equal(userData.resources[0].asset_id, "1h-call-4")
  store.invalidate(adminSession)
  assert.equal(store.peek(adminSession, { range: "1h" }), null)
  assert.equal(store.peek(userSession, { range: "1h" })?.resources[0].asset_id, "1h-call-4")
  store.invalidate()
  assert.equal(store.size(), 0)
})

test("Given a failed overview fetch, When load rejects, Then the failure is never cached and subsequent loads retry cleanly", async () => {
  let attempt = 0
  const store = createMonitorOverviewStore({
    fetcher: async () => {
      attempt += 1
      if (attempt === 1) throw new Error("upstream 503")
      return makeOverview("recovered")
    },
  })

  await assert.rejects(store.load(adminSession, { range: "1h" }), /upstream 503/)
  assert.equal(store.peek(adminSession, { range: "1h" }), null)
  assert.equal(store.size(), 0)

  const ok = await store.load(adminSession, { range: "1h" })
  assert.equal(ok.resources[0].asset_id, "recovered")
  assert.equal(attempt, 2)
})

test("Given an in-flight overview fetch, When the session cache is invalidated before it resolves, Then the late response is not stored", async () => {
  let release = null
  const store = createMonitorOverviewStore({
    fetcher: () => new Promise((resolve) => {
      release = resolve
    }),
  })
  const pending = store.load(adminSession, { range: "1h" })
  store.invalidate(adminSession)
  release(makeOverview("late"))
  const value = await pending
  assert.equal(value.resources[0].asset_id, "late")
  assert.equal(store.peek(adminSession, { range: "1h" }), null)
  assert.equal(store.size(), 0)
})

test("Given S1 shared overview wiring, When inspecting dashboard, situational, system-resource panels and ConsoleShell, Then all reuse useMonitorOverview and clear cache on session change", () => {
  for (const rel of [
    "../../components/console/dashboard-panel.tsx",
    "../../components/monitor/situational-dashboard-panel.tsx",
    "../../components/monitor/system-resource-monitor-panel.tsx",
  ]) {
    const src = readFileSync(new URL(rel, import.meta.url), "utf8")
    assert.match(src, /useMonitorOverview\(/, `${rel} must use shared useMonitorOverview hook`)
    assert.doesNotMatch(src, /fetchMonitorOverview\(/, `${rel} must not invoke bare fetchMonitorOverview directly`)
  }
  const shellSrc = readFileSync(new URL("../../components/console/console-shell.tsx", import.meta.url), "utf8")
  assert.match(shellSrc, /invalidateMonitorOverviewCache\(\)/, "ConsoleShell must clear shared monitor overview cache on session switch/logout")
})
