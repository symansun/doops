import { gatewayPolicyResponse } from "@/lib/core/gateway-policy"
import { proxyGatewayRequest } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

async function forward(req: Request) {
  try {
    const query = req.method === "GET" ? new URL(req.url).search : ""
    return await proxyGatewayRequest(req, `/v1/plugins/doapp${query}`, { errorLabel: "DoApp 接入" })
  } catch (error) {
    return gatewayPolicyResponse(error) || Response.json({ error: "Gateway 策略检查失败" }, { status: 500 })
  }
}

export const GET = forward
export const POST = forward
