import { createGatewayExactProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

const proxy = createGatewayExactProxy((search) => `/v1/credential-bundles${search}`, {
  errorLabel: "凭据组请求",
})

export const GET = proxy
export const POST = proxy
