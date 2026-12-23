import { gatewayPolicyResponse, readAllowedAuth } from "@/lib/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { gatewayProxyErrorResponse, gatewayUnreachableResponse } from "@/lib/server/gateway-errors"
import { proxyGatewayRequest, resolveSafeGatewaySubpath } from "@/lib/server/gateway-proxy"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

async function streamBinaryGatewayRequest(req: Request, targetPath: string, errorLabel: string): Promise<Response> {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected
  const { gateway, token } = readAllowedAuth(req)
  if (!gateway || !token) {
    return Response.json({ error: "未建立 Gateway 会话", message: "未建立 Gateway 会话，请重新登录" }, { status: 401 })
  }
  const headers: Record<string, string> = {
    ...forwardClientHeaders(req),
    Authorization: `Bearer ${token}`,
  }
  const ct = req.headers.get("content-type")
  if (ct) headers["Content-Type"] = ct
  const cl = req.headers.get("content-length")
  if (cl) headers["Content-Length"] = cl

  try {
    const init: RequestInit & { duplex?: "half" } = {
      method: req.method,
      headers,
      cache: "no-store",
      redirect: "manual",
      signal: req.signal,
    }
    if (req.method !== "GET" && req.method !== "HEAD" && req.body) {
      init.body = req.body
      init.duplex = "half"
    }
    const resp = await fetch(`${gateway}${targetPath}`, init)
    if (!resp.ok) return await gatewayProxyErrorResponse(resp, errorLabel)

    const outHeaders = new Headers()
    for (const name of ["content-type", "content-length", "content-disposition", "etag"]) {
      const val = resp.headers.get(name)
      if (val) outHeaders.set(name, val)
    }
    outHeaders.set("Cache-Control", "no-store")
    outHeaders.set("X-Content-Type-Options", "nosniff")
    return new Response(resp.body, { status: resp.status, headers: outHeaders })
  } catch {
    return gatewayUnreachableResponse()
  }
}

async function proxy(req: Request, ctx: { params: Promise<{ path?: string[] }> }) {
  try {
    const { path } = await ctx.params
    const suffix = resolveSafeGatewaySubpath(path)
    if (suffix === null || !suffix) {
      return Response.json({ error: "文件库请求路径无效" }, { status: 400 })
    }
    const incoming = new URL(req.url)
    const targetPath = `/v1/file-library${suffix}${incoming.search}`
    if ((suffix === "/upload/part" && req.method === "POST") || (suffix === "/download" && req.method === "GET")) {
      return await streamBinaryGatewayRequest(req, targetPath, "文件库对象传输")
    }
    return await proxyGatewayRequest(req, targetPath, {
      errorLabel: "文件库对象存储请求",
    })
  } catch (err) {
    return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
  }
}

export const GET = proxy
export const POST = proxy
export const PUT = proxy
export const DELETE = proxy
