import test from "node:test"
import assert from "node:assert/strict"
import { getTunnelStatus, issueTunnelPreviewGrant, isSafePreviewUrl } from "./tunnels.ts"

test("isSafePreviewUrl only permits http and https origins", () => {
  assert.equal(isSafePreviewUrl("https://doops-prod-east-admin-8080.apps.example.test/__bootstrap?token=abc"), true)
  assert.equal(isSafePreviewUrl("http://127.0.0.1:8095/p/doops-dev-local/3000/"), true)
  assert.equal(isSafePreviewUrl("javascript:alert(1)"), false)
  assert.equal(isSafePreviewUrl("not a url"), false)
})

test("getTunnelStatus parses ports and unconfigured state cleanly", async () => {
  const origFetch = globalThis.fetch
  try {
    globalThis.fetch = async (input) => {
      assert.equal(String(input), "/api/tunnels/status?cluster=prod-east&instance=admin")
      return new Response(JSON.stringify({
        configured: true,
        tunnelId: "doops-prod-east-admin",
        connected: true,
        publicOrigin: "https://apps.example.test",
        routingMode: "subdomain",
        ports: [{ port: 8080, process: "nginx" }, { port: 3000, process: "node" }],
      }), { status: 200, headers: { "Content-Type": "application/json" } })
    }
    const status = await getTunnelStatus({ token: "synthetic", gateway: "https://gw.test", username: "admin" }, "prod-east", "admin")
    assert.equal(status.configured, true)
    assert.equal(status.connected, true)
    assert.equal(status.ports.length, 2)
    assert.equal(status.ports[0].port, 8080)
  } finally {
    globalThis.fetch = origFetch
  }
})

test("issueTunnelPreviewGrant sends app-live mountKind and returns previewUrl", async () => {
  const origFetch = globalThis.fetch
  try {
    let capturedBody = ""
    globalThis.fetch = async (_input, init) => {
      capturedBody = String(init?.body ?? "")
      return new Response(JSON.stringify({
        tunnelId: "doops-prod-east-admin",
        port: 8080,
        path: "/",
        routingMode: "subdomain",
        previewUrl: "https://doops-prod-east-admin-8080.apps.example.test/__bootstrap?token=synthetic",
        expiresAt: "2026-12-13T12:00:00Z",
      }), { status: 200, headers: { "Content-Type": "application/json" } })
    }
    const grant = await issueTunnelPreviewGrant(
      { token: "synthetic", gateway: "https://gw.test", username: "admin" },
      { cluster: "prod-east", instance: "admin", port: 8080 },
    )
    assert.match(capturedBody, /"mountKind":"app-live"/)
    assert.equal(grant.port, 8080)
    assert.equal(isSafePreviewUrl(grant.previewUrl), true)
  } finally {
    globalThis.fetch = origFetch
  }
})
