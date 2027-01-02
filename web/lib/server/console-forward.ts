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
export function browserAddress(req: Request, env: NodeJS.ProcessEnv = process.env): string | null {
  const hops = trustedProxyHops(env.DOOPS_CONSOLE_TRUSTED_PROXY_HOPS)
  if (hops === 0) return null

  // Accept IPv6 brackets around the address the proxy recorded, never a port.
  const entries = (req.headers.get("x-forwarded-for") || "")
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean)
  if (entries.length < hops) return null
  const candidate = entries[entries.length - hops].replace(/^\[|\]$/g, "")
  return isIP(candidate) === 0 ? null : candidate
}

export function trustedProxyHops(raw: string | undefined): number {
  const value = (raw ?? "").trim()
  if (!/^\d{1,2}$/.test(value)) return 0
  const hops = Number(value)
  return hops >= 1 && hops <= 16 ? hops : 0
}
