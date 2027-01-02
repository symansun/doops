import {
  allowedGatewayBase,
  gatewayPolicyResponse,
} from "@/lib/core/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { gatewayErrorResponse } from "@/lib/server/gateway-errors"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

export async function GET(req: Request) {
  const url = new URL(req.url)
  const gateway = (url.searchParams.get("gateway") || "").trim()
  if (!gateway) {
    return Response.json({ enabled: false, local_login_mode: "all" }, { headers: { "Cache-Control": "no-store" } })
  }

  try {
    const gatewayBase = allowedGatewayBase(gateway)
    const configUrl = new URL("/v1/auth/amp/config", gatewayBase).href
    const res = await fetch(configUrl, {
      method: "GET",
      headers: { ...forwardClientHeaders(req), Accept: "application/json" },
      cache: "no-store",
      redirect: "manual",
      signal: AbortSignal.timeout(5000),
    })
    if (res.status === 404) {
      return Response.json(
        { enabled: false, local_login_mode: "all" },
        { status: 200, headers: { "Cache-Control": "no-store" } },
      )
    }
    if (!res.ok) return await gatewayErrorResponse(res)
    const parsed = await res.json().catch(() => null)
    if (!parsed || typeof parsed !== "object") {
      return Response.json({ error: "AMP 认证配置响应无效" }, { status: 502, headers: { "Cache-Control": "no-store" } })
    }
    return Response.json(parsed, {
      status: 200,
      headers: { "Cache-Control": "no-store" },
    })
  } catch (err) {
    const policyResponse = gatewayPolicyResponse(err)
    if (policyResponse) return policyResponse
    return Response.json(
      { enabled: false, local_login_mode: "all" },
      { status: 200, headers: { "Cache-Control": "no-store" } },
    )
  }
}
