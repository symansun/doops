import { gatewayPolicyResponse } from "@/lib/core/gateway-policy"
import { proxyGatewayRequest } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

// Gateway enforces per-user scope grants and zero-plaintext credential redaction.
export async function GET(req: Request) {
  try {
    const incoming = new URL(req.url)
    const qs = new URLSearchParams()
    for (const k of ["q", "kinds", "cluster", "instance", "limit", "include_revoked"]) {
      const v = incoming.searchParams.get(k)
      if (v !== null && v !== "") qs.set(k, v)
    }
    const suffix = qs.toString() ? `?${qs.toString()}` : ""
    return await proxyGatewayRequest(req, `/v1/search${suffix}`, { errorLabel: "全局资产检索" })
  } catch (err) {
    return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
  }
}
