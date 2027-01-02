import { gatewayPolicyResponse, readAllowedAuth } from "@/lib/core/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { gatewayProxyErrorResponse, gatewayUnreachableResponse } from "@/lib/server/gateway-errors"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

const SAFE_PROXY_SEGMENT = /^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$/
const CONTROL_OR_BACKSLASH = /[\x00-\x1f\x7f\\]/

// resolveSafeGatewaySubpath validates dynamic [...path] segments before
// forwarding to the Gateway, blocking dot-segment traversal (".", "..",
// "%2e%2e") and path/query smuggling.
export function resolveSafeGatewaySubpath(segments?: string[]): string | null {
  if (!segments || segments.length === 0) return ""
  if (segments.length > 8) return null
  const encoded: string[] = []
  for (const raw of segments) {
    if (
      typeof raw !== "string" ||
      !SAFE_PROXY_SEGMENT.test(raw) ||
      raw === "." ||
      raw === ".." ||
      raw.includes("..")
    ) {
      return null
    }
    encoded.push(encodeURIComponent(raw))
  }
  return `/${encoded.join("/")}`
}

function isSafeGatewayRequestPath(path: string): boolean {
  if (!path || CONTROL_OR_BACKSLASH.test(path)) return false
  const [pathname] = path.split("?", 1)
  if (!pathname.startsWith("/v1/") || pathname.includes("//")) return false
  for (const rawSegment of pathname.slice(1).split("/")) {
    let decoded: string
    try {
      decoded = decodeURIComponent(rawSegment)
    } catch {
      return false
    }
    if (
      !decoded ||
      decoded === "." ||
      decoded === ".." ||
      decoded.includes("/") ||
      decoded.includes("\\") ||
      CONTROL_OR_BACKSLASH.test(decoded)
    ) {
      return false
    }
  }
  return true
}

export async function proxyGatewayRequest(
  req: Request,
  path: string,
  options: { errorLabel?: string; csvDownload?: boolean } = {},
): Promise<Response> {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected
  if (!isSafeGatewayRequestPath(path)) {
    return Response.json({ error: "请求路径无效" }, { status: 400 })
  }
  const { gateway, token } = readAllowedAuth(req)
  if (!gateway || !token) {
    return Response.json({ error: "未建立 Gateway 会话", message: "未建立 Gateway 会话，请重新登录", status: 401 }, { status: 401 })
  }

  const init: RequestInit = {
    method: req.method,
    headers: {
      ...forwardClientHeaders(req),
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/json",
    },
    cache: "no-store",
    redirect: "manual",
    signal: req.signal,
  }
  if (req.method !== "GET" && req.method !== "HEAD") {
    init.body = await req.text()
  }

  const label = options.errorLabel || "Gateway 请求"
  try {
    const response = await fetch(`${gateway}${path}`, init)
    // 错误响应体可能带 Go/SQLite 错误、HTML 错误页或英文说明，只保留类别和中文说明。
    if (!response.ok) return await gatewayProxyErrorResponse(response, label)
    if (options.csvDownload) {
      if (response.headers.get("content-type")?.split(";")[0].trim().toLowerCase() !== "text/csv") {
        return Response.json({ error: "Gateway 返回了无效的 CSV 回执" }, { status: 502 })
      }
      return new Response(response.body, { status: response.status, headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": 'attachment; filename="asset-coverage.csv"',
        "Cache-Control": "no-store",
        "X-Content-Type-Options": "nosniff",
      } })
    }
    const text = await response.text()
    return new Response(response.status === 204 ? null : text || "{}", {
      status: response.status,
      headers: {
        "Content-Type": "application/json",
        "Cache-Control": "no-store",
        "X-Content-Type-Options": "nosniff",
      },
    })
  } catch {
    return gatewayUnreachableResponse()
  }
}

export async function streamBinaryGatewayRequest(
  req: Request,
  targetPath: string,
  errorLabel: string,
): Promise<Response> {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected
  if (!isSafeGatewayRequestPath(targetPath)) {
    return Response.json({ error: "请求路径无效" }, { status: 400 })
  }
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

export function createGatewaySubpathProxy(
  buildPath: (suffix: string, search: string) => string,
  options: {
    errorLabel: string
    invalidPathMessage: string
    requireNonEmptySubpath?: boolean
    allowedSubpaths?: readonly string[]
    streamBinaryWhen?: (req: Request, suffix: string) => string | null
  },
) {
  return async function proxy(
    req: Request,
    ctx: { params: Promise<{ path?: string[] }> },
  ): Promise<Response> {
    try {
      const { path } = await ctx.params
      const suffix = resolveSafeGatewaySubpath(path)
      if (
        suffix === null ||
        (options.requireNonEmptySubpath && !suffix) ||
        (options.allowedSubpaths && !options.allowedSubpaths.includes(suffix))
      ) {
        return Response.json({ error: options.invalidPathMessage }, { status: 400 })
      }
      const incoming = new URL(req.url)
      const targetPath = buildPath(suffix, incoming.search)
      const streamLabel = options.streamBinaryWhen?.(req, suffix)
      if (streamLabel) {
        return await streamBinaryGatewayRequest(req, targetPath, streamLabel)
      }
      return await proxyGatewayRequest(req, targetPath, { errorLabel: options.errorLabel })
    } catch (err) {
      return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
    }
  }
}

export function createGatewayExactProxy(
  buildPath: (search: string) => string,
  options: { errorLabel: string },
) {
  return async function proxy(req: Request): Promise<Response> {
    try {
      const incoming = new URL(req.url)
      return await proxyGatewayRequest(req, buildPath(incoming.search), { errorLabel: options.errorLabel })
    } catch (err) {
      return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
    }
  }
}

export async function readAuthenticatedJsonObject<T extends object>(
  req: Request,
): Promise<{ ok: true; gateway: string; token: string; body: T } | { ok: false; response: Response }> {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return { ok: false, response: rejected }

  let gateway: string
  let token: string
  try {
    ;({ gateway, token } = readAllowedAuth(req))
  } catch (err) {
    return {
      ok: false,
      response: gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 }),
    }
  }
  if (!gateway || !token) {
    return { ok: false, response: Response.json({ error: "缺少 gateway 地址或 token" }, { status: 401 }) }
  }

  let body: T
  try {
    body = (await req.json()) as T
  } catch {
    return { ok: false, response: Response.json({ error: "请求体不是合法 JSON" }, { status: 400 }) }
  }
  if (!body || typeof body !== "object" || Array.isArray(body)) {
    return { ok: false, response: Response.json({ error: "请求体必须为对象" }, { status: 400 }) }
  }
  return { ok: true, gateway, token, body }
}
