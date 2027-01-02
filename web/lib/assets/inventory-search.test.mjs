import assert from "node:assert/strict"
import test from "node:test"
import {
  INVENTORY_SEARCH_KIND_OPTIONS,
  fetchInventorySearch,
  formatInventoryItemSubtitle,
  inventoryKindLabel,
  resolveInventorySearchNavigation,
} from "./inventory-search.ts"

test("inventory search kinds exclude retired knowledge base kind and cover 8 core asset kinds", () => {
  const kinds = INVENTORY_SEARCH_KIND_OPTIONS.map((opt) => opt.value).filter(Boolean)
  assert.ok(!kinds.includes("knowledge"), "retired knowledge kind must not appear in global search")
  assert.deepEqual(
    kinds.sort(),
    ["cluster", "credential", "database", "image", "machine", "repository", "system", "website"],
  )
})

test("resolveInventorySearchNavigation maps each asset kind to its authoritative console destination", () => {
  assert.deepEqual(
    resolveInventorySearchNavigation({ kind: "machine", id: "m-1", name: "host-1" }),
    { type: "assets", area: "machines", machineId: "m-1" },
  )
  assert.deepEqual(
    resolveInventorySearchNavigation({ kind: "cluster", id: "c-1", name: "prod" }),
    { type: "assets", area: "clusters" },
  )
  assert.deepEqual(
    resolveInventorySearchNavigation({ kind: "website", id: "w-1", name: "portal.example.com" }),
    { type: "assets", area: "systems" },
  )
  assert.deepEqual(
    resolveInventorySearchNavigation({ kind: "database", id: "db-1", name: "pg" }),
    { type: "catalog", kind: "database" },
  )
  assert.deepEqual(
    resolveInventorySearchNavigation({ kind: "credential", id: "cred-1", name: "ssh-prod", target: "prod/node-1" }),
    { type: "credentials", targetKey: "prod/node-1" },
  )
})

test("demo-mode fetchInventorySearch filters by query and kind without network calls", async () => {
  const demoSession = { gateway: "demo://local", token: "demo", username: "demo", demo: true, isAdmin: true }
  const all = await fetchInventorySearch(demoSession, { q: "" })
  assert.ok(all.total >= 4)
  const onlyCred = await fetchInventorySearch(demoSession, { q: "oss", kind: "credential" })
  assert.equal(onlyCred.total, 1)
  assert.equal(onlyCred.items[0].name, "cluster-oss-s3")
  assert.equal(inventoryKindLabel("credential"), "托管凭据")
  assert.match(formatInventoryItemSubtitle(onlyCred.items[0]), /opaque/)
})
