import {
  allowedGatewayBase,
  gatewayPolicyResponse,
  setGatewaySession,
} from "@/lib/core/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { readGatewayIdentity } from "@/lib/server/gateway-identity"
import { gatewayErrorResponse } from "@/lib/server/gateway-errors"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

export async function POST(req: Request) {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected

  let body: {
    gateway?: string
    username?: string
    password?: string
    session_token?: string
    name?: string
  }
  try {
    body = await req.json()
  } catch {
    return Response.json({ error: "请求体不是合法 JSON" }, { status: 400 })
  }

  const gateway = (body.gateway || "").trim()
  const username = (body.username || "").trim()
  const password = body.password || ""
  const sessionToken = (body.session_token || "").trim()
  if (!gateway) {
    return Response.json({ error: "缺少 gateway 地址" }, { status: 400 })
  }
  if (!sessionToken && (!username || !password)) {
    return Response.json({ error: "请填写 AMP 用户名和密码，或提供 AMP 会话令牌" }, { status: 400 })
  }

  try {
    const gatewayBase = allowedGatewayBase(gateway)
    const loginUrl = new URL("/v1/auth/amp/login", gatewayBase).href
    const upstreamPayload: Record<string, string> = {
      name: (body.name || "").trim() || "doops-console-amp",
    }
    if (sessionToken) {
      upstreamPayload.session_token = sessionToken
    } else {
      upstreamPayload.username = username
      upstreamPayload.password = password
    }
    const res = await fetch(loginUrl, {
      method: "POST",
      headers: { ...forwardClientHeaders(req), "Content-Type": "application/json" },
      body: JSON.stringify(upstreamPayload),
      cache: "no-store",
      redirect: "manual",
    })
    if (!res.ok) return await gatewayErrorResponse(res)
    const parsed = await res.json().catch(() => null)
    if (typeof parsed?.token !== "string" || !parsed.token) {
      return Response.json({ error: "AMP 登录响应缺少 token" }, { status: 502 })
    }
    const identity = await readGatewayIdentity(gatewayBase, parsed.token, req)
    if (identity.error) return identity.error
    const headers = new Headers({
      "Content-Type": "application/json",
      "Cache-Control": "no-store",
    })
    setGatewaySession(headers, { ...identity.session, token: parsed.token })
    return new Response(JSON.stringify({ authenticated: true, ...identity.session }), {
      status: 200,
      headers,
    })
  } catch (err) {
    const policyResponse = gatewayPolicyResponse(err)
    if (policyResponse) return policyResponse
    return Response.json({ error: "无法连接 Gateway，请检查地址或网络" }, { status: 502 })
  }
}
