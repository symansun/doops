import { forwardClientHeaders } from "@/lib/server/console-forward"
import { readAuthenticatedJsonObject } from "@/lib/server/gateway-proxy"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

const ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/

interface TerminalTicketBody {
  cluster?: string
  instance?: string
  session_id?: string
  term?: string
  cursor?: number
  cols?: number
  rows?: number
  replay?: boolean
}

export async function POST(req: Request) {
  const parsed = await readAuthenticatedJsonObject<TerminalTicketBody>(req)
  if (!parsed.ok) return parsed.response
  const { gateway, token, body } = parsed

  const cluster = typeof body.cluster === "string" ? body.cluster.trim() : ""
  const instance = typeof body.instance === "string" ? body.instance.trim() : ""
  const sessionId = typeof body.session_id === "string" ? body.session_id.trim() : ""
  const term = typeof body.term === "string" ? body.term.trim() : ""
  if (!ID_PATTERN.test(cluster) || cluster.includes("..") || !ID_PATTERN.test(instance) || instance.includes("..")) {
    return Response.json({ error: "缺少或无效的 cluster / instance" }, { status: 400 })
  }
  if (!ID_PATTERN.test(sessionId) || sessionId.includes("..")) {
    return Response.json({ error: "需要有效的操作 session_id" }, { status: 400 })
  }
  if (term && (!ID_PATTERN.test(term) || term.includes(".."))) {
    return Response.json({ error: "无效的 term 句柄" }, { status: 400 })
  }

  const upstreamBase = gateway.replace(/\/+$/, "")
  const upstreamUrl = `${upstreamBase}/v1/terminal/ws-ticket`
  try {
    const upstreamRes = await fetch(upstreamUrl, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${token}`,
        ...forwardClientHeaders(req),
      },
      body: JSON.stringify({
        cluster,
        instance,
        session_id: sessionId,
        ...(term ? { term } : {}),
        ...(typeof body.cursor === "number" && Number.isFinite(body.cursor) && body.cursor >= 0
          ? { cursor: Math.floor(body.cursor) }
          : {}),
        ...(typeof body.cols === "number" && Number.isFinite(body.cols) ? { cols: Math.floor(body.cols) } : {}),
        ...(typeof body.rows === "number" && Number.isFinite(body.rows) ? { rows: Math.floor(body.rows) } : {}),
        ...(body.replay === true ? { replay: true } : {}),
      }),
      cache: "no-store",
    })
    const text = await upstreamRes.text()
    return new Response(text, {
      status: upstreamRes.status,
      headers: {
        "Content-Type": "application/json; charset=utf-8",
        "Cache-Control": "no-store",
      },
    })
  } catch (err) {
    const msg = err instanceof Error ? err.message : "无法签发终端 WebSocket 凭证"
    return Response.json({ error: msg }, { status: 502 })
  }
}
