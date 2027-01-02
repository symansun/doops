import { gatewayPolicyResponse } from "@/lib/core/gateway-policy"
import { proxyGatewayRequest } from "@/lib/server/gateway-proxy"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

export async function POST(req: Request) {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected
  try {
    return await proxyGatewayRequest(req, "/v1/control-plane/ai/execute", {
      errorLabel: "控制面 AI 确定性执行",
    })
  } catch (error) {
    return gatewayPolicyResponse(error) || Response.json({ error: "Gateway 策略检查失败" }, { status: 500 })
  }
}
