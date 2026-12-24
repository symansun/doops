import { createGatewaySubpathProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

// 通用代理：把 /api/admin/<path> 透传到 gateway /v1/admin/<path>
// 覆盖 users / grants / tokens / instances 等 admin 接口。
const proxy = createGatewaySubpathProxy((suffix, search) => `/v1/admin${suffix}${search}`, {
  errorLabel: "管理请求",
  invalidPathMessage: "管理请求路径无效",
  requireNonEmptySubpath: true,
})

export const GET = proxy
export const POST = proxy
export const DELETE = proxy
export const PUT = proxy
export const PATCH = proxy
