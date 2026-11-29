import { gatewayPolicyResponse } from "@/lib/gateway-policy"
import { proxyGatewayRequest } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

// Cross-environment database comparison (migration ledger + canonical schema + distributed row diff).
// Gateway enforces dual-target authorization and per-target credential isolation.
export async function POST(req: Request) {
  try {
    return await proxyGatewayRequest(req, "/v1/sql/compare", { errorLabel: "跨环境数据库对比" })
  } catch (err) {
    return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
  }
}
