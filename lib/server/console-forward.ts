import { createHmac } from "node:crypto"
import { browserAddress } from "@/lib/server/client-ip"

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
