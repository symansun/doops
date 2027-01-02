import { createGatewaySubpathProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

// Owner-scoped detached background tasks. The Gateway enforces ownership and
// target authorization; the proxy only forwards list/detail/cancel.
const proxy = createGatewaySubpathProxy((suffix, search) => `/v1/background-tasks${suffix}${search}`, {
  errorLabel: "后台任务请求",
  invalidPathMessage: "后台任务路径无效",
})

export const GET = proxy
export const POST = proxy
