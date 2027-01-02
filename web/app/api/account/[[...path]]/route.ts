import { createGatewaySubpathProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

export const POST = createGatewaySubpathProxy((suffix, search) => `/v1/account${suffix}${search}`, {
  errorLabel: "账号请求",
  invalidPathMessage: "账号请求路径无效",
  allowedSubpaths: ["/password", "/disable"],
})

export const DELETE = createGatewaySubpathProxy((suffix, search) => `/v1/account${suffix}${search}`, {
  errorLabel: "账号请求",
  invalidPathMessage: "账号请求路径无效",
  allowedSubpaths: [""],
})
