import assert from "node:assert/strict"
import test from "node:test"
import { buildIncidentPostmortemDraft, sanitizePostmortemText } from "./incident-postmortem.ts"

test("sanitizePostmortemText redacts tokens, passwords and private keys", () => {
  const raw = [
    "Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
    "mysql -u root password=SuperSecret123",
    "OPENAI_API_KEY=sk-1234567890abcdefghij",
    "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQE\n-----END RSA PRIVATE KEY-----",
  ].join("\n")

  const clean = sanitizePostmortemText(raw)
  assert.doesNotMatch(clean, /SuperSecret123/)
  assert.doesNotMatch(clean, /eyJhbGciOi/)
  assert.doesNotMatch(clean, /sk-1234567890abcdefghij/)
  assert.doesNotMatch(clean, /MIIEowIBAAKCAQE/)
  assert.match(clean, /\[REDACTED\]/)
  assert.match(clean, /\[REDACTED_PRIVATE_KEY\]/)
})

test("buildIncidentPostmortemDraft generates structured markdown under postmortems/", () => {
  const draft = buildIncidentPostmortemDraft({
    cluster: "prod-east",
    instance: "admin",
    sessionId: "sess_abc123",
    now: new Date("2026-12-12T08:00:00Z"),
    items: [
      { role: "user", text: "排查 apiserver 节点时钟漂移 161s" },
      { kind: "tool", input: { command: "chronyc tracking && token=secret123456" } },
      { role: "assistant", text: "根因：3 台 master 时钟偏差 161.9s，已执行 chronyc makestep 恢复。" },
    ],
  })

  assert.equal(draft.name, "postmortems/2026-12-12-prod-east-admin-abc123.md")
  assert.match(draft.content, /故障复盘：排查 apiserver 节点时钟漂移/)
  assert.match(draft.content, /chronyc tracking/)
  assert.doesNotMatch(draft.content, /secret123456/)
  assert.match(draft.content, /根因：3 台 master 时钟偏差/)
})
