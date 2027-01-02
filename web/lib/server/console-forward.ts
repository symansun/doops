import { createHmac } from "node:crypto"
import { isIP } from "node:net"

// Headers that carry the console's view of the browser address to the Gateway.
// The Gateway accepts them only with a valid signature made with the shared
// DOOPS_CONSOLE_FORWARD_SECRET, so a direct client cannot choose its own login
// bucket through them.
export const CLIENT_IP_HEADER = "X-DoOps-Client-IP"
export const CLIENT_IP_SIGNATURE_HEADER = "X-DoOps-Client-IP-Signature"

const MAX_FORWARDED_USER_AGENT_LENGTH = 256
const CONTROL_CHARS = /[\x00-\x1f\x7f]/g

// forwardHeaders returns the signed client-address headers for a login request,
// or an empty object when forwarding is not configured or no address is known.
// The signature is `t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "\n" + ip)>`.
export function forwardHeaders(req: Request, env: NodeJS.ProcessEnv = process.env, now: number = Date.now()): Record<string, string> {
  const secret = (env.DOOPS_CONSOLE_FORWARD_SECRET || "").trim()
  if (!secret) return {}
  const ip = browserAddress(req, env)
  if (!ip) return {}
  const timestamp = String(Math.floor(now / 1000))
  const mac = createHmac("sha256", secret).update(`${timestamp}\n${ip}`).digest("hex")
  return {
    [CLIENT_IP_HEADER]: ip,
    [CLIENT_IP_SIGNATURE_HEADER]: `t=${timestamp},v1=${mac}`,
  }
}

// forwardedUserAgent sanitizes and bounds the browser User-Agent so the
// Gateway can record the originating client in audit logs without accepting
// control characters or oversized headers.
export function forwardedUserAgent(req: Request): string {
  const raw = req.headers.get("user-agent") || ""
  if (!raw) return ""
  return raw.replace(CONTROL_CHARS, "").trim().slice(0, MAX_FORWARDED_USER_AGENT_LENGTH)
}

// forwardClientHeaders combines the signed browser address headers with the
// sanitized browser User-Agent for Gateway API and WebSocket requests.
export function forwardClientHeaders(
  req: Request,
  env: NodeJS.ProcessEnv = process.env,
  now: number = Date.now(),
): Record<string, string> {
  const headers = forwardHeaders(req, env, now)
  const ua = forwardedUserAgent(req)
  if (ua) headers["User-Agent"] = ua
  return headers
}

// browserAddress returns the browser address the Gateway should use for a
// console request, or null when no trustworthy address is available.
//
// The Next.js server sits behind a reverse proxy (an Ingress, optionally a
// CDN). Both append their peer to `X-Forwarded-For`, and the leftmost entries
// are whatever the browser chose to send, so the address is read from the
// right: with DOOPS_CONSOLE_TRUSTED_PROXY_HOPS=N, the Nth entry from the right
// is the address the outermost trusted proxy saw.
//
// DOOPS_CONSOLE_TRUSTED_PROXY_HOPS counts the proxies between the browser and
// this process (0 = direct, 1 = Ingress, 2 = CDN + Ingress). The default 0
// disables forwarding, as does any value that is not an integer in 1..16.
// The result must pass node:net `isIP`; anything else yields null.
// canonicalizeIp converts IPv4, IPv4-mapped IPv6 (::ffff:a.b.c.d), and
// uncompressed/uppercase IPv6 strings into RFC 5952 canonical form matching Go's
// netip.Addr.Unmap().String() so Gateway HMAC verification never rejects valid
// dual-stack or IPv6 addresses.
export function canonicalizeIp(raw: string): string | null {
  const cleaned = raw.trim().replace(/^\[|\]$/g, "")
  const family = isIP(cleaned)
  if (family === 0) return null
  if (family === 4) {
    return cleaned
      .split(".")
      .map((octet) => String(Number(octet)))
      .join(".")
  }

  // Parse IPv6 (handling :: compression and optional embedded IPv4 tail).
  let addr = cleaned.toLowerCase()
  const zoneIdx = addr.indexOf("%")
  if (zoneIdx >= 0) addr = addr.slice(0, zoneIdx)

  const halves = addr.split("::")
  if (halves.length > 2) return null

  const parsePart = (part: string): number[] | null => {
    if (!part) return []
    const tokens = part.split(":")
    const groups: number[] = []
    for (let i = 0; i < tokens.length; i++) {
      const tok = tokens[i]
      if (tok.includes(".")) {
        if (i !== tokens.length - 1 || isIP(tok) !== 4) return null
        const octets = tok.split(".").map((o) => Number(o))
        groups.push((octets[0] << 8) | octets[1], (octets[2] << 8) | octets[3])
      } else {
        const val = Number.parseInt(tok, 16)
        if (!Number.isFinite(val) || val < 0 || val > 0xffff) return null
        groups.push(val)
      }
    }
    return groups
  }

  const left = parsePart(halves[0])
  if (!left) return null
  let groups: number[]
  if (halves.length === 1) {
    if (left.length !== 8) return null
    groups = left
  } else {
    const right = parsePart(halves[1])
    if (!right) return null
    const missing = 8 - (left.length + right.length)
    if (missing < 1) return null
    groups = [...left, ...new Array<number>(missing).fill(0), ...right]
  }

  // Unmap IPv4-mapped IPv6 (::ffff:a.b.c.d) to canonical IPv4 to match Go netip.Addr.Unmap().
  if (
    groups[0] === 0 &&
    groups[1] === 0 &&
    groups[2] === 0 &&
    groups[3] === 0 &&
    groups[4] === 0 &&
    groups[5] === 0xffff
  ) {
    return `${groups[6] >> 8}.${groups[6] & 0xff}.${groups[7] >> 8}.${groups[7] & 0xff}`
  }

  // RFC 5952: compress the longest run of >= 2 consecutive zero groups (leftmost wins ties).
  let bestStart = -1
  let bestLen = 0
  let curStart = -1
  let curLen = 0
  for (let i = 0; i < 8; i++) {
    if (groups[i] === 0) {
      if (curStart < 0) curStart = i
      curLen++
      if (curLen > bestLen) {
        bestStart = curStart
        bestLen = curLen
      }
    } else {
      curStart = -1
      curLen = 0
    }
  }
  if (bestLen < 2) {
    return groups.map((g) => g.toString(16)).join(":")
  }
  const head = groups.slice(0, bestStart).map((g) => g.toString(16)).join(":")
  const tail = groups.slice(bestStart + bestLen).map((g) => g.toString(16)).join(":")
  return `${head}::${tail}`
}

export function browserAddress(req: Request, env: NodeJS.ProcessEnv = process.env): string | null {
  const hops = trustedProxyHops(env.DOOPS_CONSOLE_TRUSTED_PROXY_HOPS)
  if (hops === 0) return null

  // Accept IPv6 brackets around the address the proxy recorded, never a port.
  const entries = (req.headers.get("x-forwarded-for") || "")
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean)
  if (entries.length < hops) return null
  return canonicalizeIp(entries[entries.length - hops])
}

export function trustedProxyHops(raw: string | undefined): number {
  const value = (raw ?? "").trim()
  if (!/^\d{1,2}$/.test(value)) return 0
  const hops = Number(value)
  return hops >= 1 && hops <= 16 ? hops : 0
}
