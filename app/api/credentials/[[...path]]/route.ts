import { createGatewaySubpathProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

const proxy = createGatewaySubpathProxy((suffix, search) => `/v1/credentials${suffix}${search}`, {
  errorLabel: "凭据请求",
  invalidPathMessage: "凭据请求路径无效",
})

export const GET = proxy
export const POST = proxy
export const PUT = proxy
export const PATCH = proxy
export const DELETE = proxy
