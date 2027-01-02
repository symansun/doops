import { gatewayPolicyResponse } from "@/lib/core/gateway-policy"
import { proxyGatewayRequest } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

const SAFE_HOSTNAME = /^[a-zA-Z0-9.*_-]{1,253}$/

function resolveTunnelPath(segments: string[]): string | null {
  if (segments.length === 1 && (segments[0] === "status" || segments[0] === "preview-grant" || segments[0] === "agent-token" || segments[0] === "edge-routes")) {
    return `/v1/tunnels/${segments[0]}`
  }
  if (segments.length === 2 && segments[0] === "edge-routes" && SAFE_HOSTNAME.test(segments[1])) {
    return `/v1/tunnels/edge-routes/${encodeURIComponent(segments[1])}`
  }
  return null
}

async function handleTunnels(req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const { path: segments } = await ctx.params
  const target = resolveTunnelPath(segments || [])
  if (!target) {
    return Response.json({ error: "tunnel_route_invalid", message: "隧道接口路径无效" }, { status: 404 })
  }
  try {
    const query = req.method === "GET" ? new URL(req.url).search : ""
    return await proxyGatewayRequest(req, `${target}${query}`, { errorLabel: "隧道网关" })
  } catch (error) {
    return gatewayPolicyResponse(error) || Response.json({ error: "Gateway 策略检查失败" }, { status: 500 })
  }
}

export const GET = handleTunnels
export const POST = handleTunnels
export const DELETE = handleTunnels
