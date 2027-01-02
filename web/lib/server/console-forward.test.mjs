import assert from "node:assert/strict"
import test from "node:test"
import {
  browserAddress,
  CLIENT_IP_HEADER,
  CLIENT_IP_SIGNATURE_HEADER,
  forwardClientHeaders,
  forwardedUserAgent,
  forwardHeaders,
  trustedProxyHops,
} from "./console-forward.ts"

const SECRET = "test-only-forward-secret"

function loginRequest(forwardedFor) {
  const headers = forwardedFor === undefined ? {} : { "X-Forwarded-For": forwardedFor }
  return new Request("http://console.test/api/login", { method: "POST", headers })
}

test("hop count 0 or invalid disables forwarding", () => {
  const req = loginRequest("198.51.100.7")
  for (const raw of [undefined, "", "0", "-1", "1.5", "x", "17"]) {
    assert.equal(trustedProxyHops(raw), 0, String(raw))
    assert.equal(browserAddress(req, { DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: raw }), null, String(raw))
  }
})

test("one trusted proxy uses the rightmost hop", () => {
  const env = { DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1" }
  // The browser-supplied left entries are ignored.
  assert.equal(browserAddress(loginRequest("203.0.113.1, 198.51.100.7"), env), "198.51.100.7")
  assert.equal(browserAddress(loginRequest("198.51.100.7"), env), "198.51.100.7")
  assert.equal(browserAddress(loginRequest("2001:db8::7"), env), "2001:db8::7")
  assert.equal(browserAddress(loginRequest("[2001:db8::7]"), env), "2001:db8::7")
  assert.equal(browserAddress(loginRequest("not-an-ip"), env), null)
  assert.equal(browserAddress(loginRequest(""), env), null)
  assert.equal(browserAddress(loginRequest(undefined), env), null)
})

test("CDN plus Ingress reads the hop in front of the Ingress", () => {
  const env = { DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "2" }
  assert.equal(browserAddress(loginRequest("10.9.9.9, 198.51.100.7, 10.0.0.2"), env), "198.51.100.7")
  assert.equal(browserAddress(loginRequest("198.51.100.7, 10.0.0.2"), env), "198.51.100.7")
  assert.equal(browserAddress(loginRequest("10.0.0.2"), env), null)
})

test("no secret or no address sends no forwarding headers", () => {
  const req = loginRequest("198.51.100.7")
  assert.deepEqual(forwardHeaders(req, { DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1" }), {})
  assert.deepEqual(forwardHeaders(req, { DOOPS_CONSOLE_FORWARD_SECRET: SECRET }), {})
  assert.deepEqual(forwardHeaders(req, { DOOPS_CONSOLE_FORWARD_SECRET: "  ", DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1" }), {})
})

test("forwarding sends the address and a timestamped HMAC of it", async () => {
  const headers = forwardHeaders(loginRequest("198.51.100.7, 10.0.0.2"), {
    DOOPS_CONSOLE_FORWARD_SECRET: SECRET,
    DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1",
  }, 1_700_000_000_500)
  assert.equal(headers[CLIENT_IP_HEADER], "10.0.0.2")
  const match = /^t=(\d+),v1=([0-9a-f]{64})$/.exec(headers[CLIENT_IP_SIGNATURE_HEADER])
  assert.ok(match, headers[CLIENT_IP_SIGNATURE_HEADER])
  assert.equal(match[1], "1700000000")
  const { createHmac } = await import("node:crypto")
  assert.equal(match[2], createHmac("sha256", SECRET).update("1700000000\n10.0.0.2").digest("hex"))
})

test("forwardClientHeaders combines signed browser IP with sanitized bounded User-Agent", () => {
  const dirtyUA = `  Mozilla/5.0\x00\r\n\t ${"A".repeat(300)}  `
  const mockReq = { headers: { get: (k) => (k.toLowerCase() === "user-agent" ? dirtyUA : null) } }
  const cleanFromDirty = forwardedUserAgent(mockReq)
  assert.equal(cleanFromDirty.length, 256)
  assert.ok(!/[\x00-\x1f\x7f]/.test(cleanFromDirty))
  assert.ok(cleanFromDirty.startsWith("Mozilla/5.0 "))

  const longUA = `Mozilla/5.0\t${"B".repeat(300)}`
  const req = new Request("http://console.test/api/audit", {
    method: "GET",
    headers: {
      "X-Forwarded-For": "203.0.113.1, 198.51.100.77",
      "User-Agent": longUA,
    },
  })
  const clean = forwardedUserAgent(req)
  assert.equal(clean.length, 256)
  assert.ok(!/[\x00-\x1f\x7f]/.test(clean))

  const headers = forwardClientHeaders(req, {
    DOOPS_CONSOLE_FORWARD_SECRET: SECRET,
    DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1",
  }, 1_700_000_000_000)
  assert.equal(headers[CLIENT_IP_HEADER], "198.51.100.77")
  assert.ok(headers[CLIENT_IP_SIGNATURE_HEADER]?.startsWith("t=1700000000,v1="))
  assert.equal(headers["User-Agent"], clean)

  const uaOnly = forwardClientHeaders(req, {})
  assert.deepEqual(uaOnly, { "User-Agent": clean })
})

test("browserAddress and forwardHeaders canonicalize IPv4-mapped IPv6 and uncompressed IPv6 before HMAC signing", async () => {
  const env = {
    DOOPS_CONSOLE_FORWARD_SECRET: SECRET,
    DOOPS_CONSOLE_TRUSTED_PROXY_HOPS: "1",
  }
  // IPv4-mapped IPv6 (common on dual-stack Node/Nginx) unmaps to canonical IPv4 matching Go netip.Addr.Unmap().
  assert.equal(browserAddress(loginRequest("::ffff:198.51.100.7"), env), "198.51.100.7")
  assert.equal(browserAddress(loginRequest("[::FFFF:198.51.100.7]"), env), "198.51.100.7")
  // Uppercase uncompressed IPv6 compresses per RFC 5952.
  assert.equal(browserAddress(loginRequest("2001:0DB8:0000:0000:0000:0000:0000:0001"), env), "2001:db8::1")
  assert.equal(browserAddress(loginRequest("[2001:0DB8:0:0::0007]"), env), "2001:db8::7")

  const headers = forwardHeaders(loginRequest("::ffff:198.51.100.7"), env, 1_700_000_000_000)
  assert.equal(headers[CLIENT_IP_HEADER], "198.51.100.7")
  const { createHmac } = await import("node:crypto")
  const expectedMac = createHmac("sha256", SECRET).update("1700000000\n198.51.100.7").digest("hex")
  assert.equal(headers[CLIENT_IP_SIGNATURE_HEADER], `t=1700000000,v1=${expectedMac}`)
})
