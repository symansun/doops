import { createGatewaySubpathProxy } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

const proxy = createGatewaySubpathProxy((suffix, search) => `/v1/file-library${suffix}${search}`, {
  errorLabel: "文件库对象存储请求",
  invalidPathMessage: "文件库请求路径无效",
  requireNonEmptySubpath: true,
  streamBinaryWhen: (req, suffix) =>
    (suffix === "/upload/part" && req.method === "POST") || (suffix === "/download" && req.method === "GET")
      ? "文件库对象传输"
      : null,
})

export const GET = proxy
export const POST = proxy
export const PUT = proxy
export const DELETE = proxy
