import {
  allowedGatewayBase,
  gatewayPolicyResponse,
  readGatewaySession,
} from "@/lib/core/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

function resolveGatewayForAMP(req: Request): string {
  const stored = readGatewaySession(req)
  if (stored?.gateway) {
    return allowedGatewayBase(stored.gateway)
  }
  const allowlist = (process.env.DOOPS_CONSOLE_ALLOWED_GATEWAYS || process.env.DOOPS_ALLOWED_GATEWAYS || "")
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean)
  if (allowlist.length > 0) {
    return allowedGatewayBase(allowlist[0])
  }
  const url = new URL(req.url)
  return allowedGatewayBase(url.origin)
}

async function forwardAMP(req: Request, context: { params: Promise<{ path?: string[] }> }) {
  if (req.method !== "GET" && req.method !== "HEAD") {
    const rejected = rejectCrossOriginMutation(req)
    if (rejected) return rejected
  }

  const { path = [] } = await context.params
  if (!Array.isArray(path) || path.length === 0) {
    return Response.json({ error: "缺少 AMP 接口路径" }, { status: 400, headers: { "Cache-Control": "no-store" } })
  }
  for (const seg of path) {
    if (!seg || seg === "." || seg === ".." || seg.includes("/") || seg.includes("\\")) {
      return Response.json({ error: "非法路径段" }, { status: 400, headers: { "Cache-Control": "no-store" } })
    }
  }

  try {
    const gatewayBase = resolveGatewayForAMP(req)
    const incomingUrl = new URL(req.url)
    const upstreamPath = `/v1/auth/amp/upstream/${path.map(encodeURIComponent).join("/")}${incomingUrl.search}`
    const targetUrl = new URL(upstreamPath, gatewayBase).href

    const headers = new Headers(forwardClientHeaders(req))
    for (const key of ["authorization", "content-type", "accept", "accept-language"]) {
      const value = req.headers.get(key)
      if (value) headers.set(key, value)
    }
    req.headers.forEach((value, key) => {
      const lower = key.toLowerCase()
      if (lower.startsWith("x-amp-") || lower.startsWith("x-authz-")) {
        headers.set(key, value)
      }
    })

    const init: RequestInit = {
      method: req.method,
      headers,
      cache: "no-store",
      redirect: "manual",
    }
    if (req.method !== "GET" && req.method !== "HEAD") {
      init.body = await req.arrayBuffer()
    }

    const upstream = await fetch(targetUrl, init)
    const respHeaders = new Headers({
      "Cache-Control": "no-store",
      "X-Content-Type-Options": "nosniff",
    })
    const ct = upstream.headers.get("content-type")
    if (ct) respHeaders.set("Content-Type", ct)
    return new Response(await upstream.arrayBuffer(), {
      status: upstream.status,
      headers: respHeaders,
    })
  } catch (err) {
    const policyResponse = gatewayPolicyResponse(err)
    if (policyResponse) return policyResponse
    return Response.json(
      { error: "无法连接 AMP 认证代理" },
      { status: 502, headers: { "Cache-Control": "no-store" } },
    )
  }
}

export async function GET(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  return forwardAMP(req, ctx)
}
export async function POST(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  return forwardAMP(req, ctx)
}
export async function PUT(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  return forwardAMP(req, ctx)
}
export async function PATCH(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  return forwardAMP(req, ctx)
}
export async function DELETE(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  return forwardAMP(req, ctx)
}
