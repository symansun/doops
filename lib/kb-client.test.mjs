import assert from "node:assert/strict"
import test from "node:test"
import {
  formatKBScopeTag,
  normalizeKBPathInput,
  parseTagsInput,
} from "./kb-client.ts"

test("normalizeKBPathInput accepts flat and 2-segment Markdown paths and auto-appends .md", () => {
  assert.deepEqual(normalizeKBPathInput("运行手册"), { path: "运行手册.md" })
  assert.deepEqual(normalizeKBPathInput("postmortems/2026-12-23-redis-oom.md"), {
    path: "postmortems/2026-12-23-redis-oom.md",
  })
  assert.deepEqual(normalizeKBPathInput("runbooks/nginx-reload"), {
    path: "runbooks/nginx-reload.md",
  })
})

test("normalizeKBPathInput rejects traversal, deep nesting, hidden segments, and backslashes", () => {
  for (const bad of [
    "",
    "   ",
    "../secret.md",
    "a/b/c.md",
    "/leading.md",
    ".hidden.md",
    "dir/.hidden.md",
    "dir\\win.md",
    "postmortems/..md",
  ]) {
    const res = normalizeKBPathInput(bad)
    assert.ok(res.error, `expected error for ${bad}`)
  }
})

test("parseTagsInput splits Chinese/English commas and spaces, deduplicates case-insensitively", () => {
  assert.deepEqual(parseTagsInput("redis, Redis，OOM  安全基线"), ["redis", "OOM", "安全基线"])
})

test("formatKBScopeTag renders global, cluster, and target scopes cleanly", () => {
  assert.equal(formatKBScopeTag({ scope: "global" }), "全局")
  assert.equal(formatKBScopeTag({ scope: "cluster", cluster: "prod" }), "集群 · prod")
  assert.equal(formatKBScopeTag({ scope: "target", cluster: "prod", instance: "web-01" }), "prod/web-01")
})
