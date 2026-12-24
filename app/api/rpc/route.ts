import WebSocket from "ws"
import { TOOLS, toWsBase } from "@/lib/core/gateway"
import {
  gatewayPolicyResponse,
  readAllowedAuth,
} from "@/lib/core/gateway-policy"
import { forwardClientHeaders } from "@/lib/server/console-forward"
import { readGatewayUpgradeRejection } from "@/lib/server/gateway-upgrade"
import { rejectCrossOriginMutation } from "@/lib/server/same-origin"

export const runtime = "nodejs"
export const dynamic = "force-dynamic"

interface RpcBody {
  cluster: string
  instance: string
  tool?: string
  arguments: Record<string, unknown>
  requiredProtocol?: "structuredSSH"
  expectedReleaseCommit?: string
  requestId?: string
  cancelRequestId?: string
  persistOnDisconnect?: boolean
}

const AGENT_PROMPT_EXECUTION_MS = 30 * 60_000
// Gateway 收到 tools/cancel 后最多等 30 秒让 Agent 交出终态
// (backend/agent/internal/server/execution_lifecycle.go)。浏览器侧必须比它宽，
// 否则一次成功的停止也会被判成「远端终态未确认」。
const CANCEL_CONFIRM_MS = 35_000
const RPC_HEARTBEAT_INTERVAL_MS = 15_000
const MAX_ACTIVE_RPC_CALLS = 64
const RPC_REQUEST_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/
const AGENT_PROMPT_CONTROL_MODES = new Set([
  "metadata",
  "history",
  "sessions",
  "status",
  "attach",
  "cancel",
])

interface ActiveRpcCall {
  gateway: string
  token: string
  cluster: string
  instance: string
  sessionId: string
  cancel: () => void
}

const activeRpcCalls = new Map<string, ActiveRpcCall>()

// 通过无状态服务端 WS 桥接 gateway /v1/rpc。
// 浏览器 POST 工具调用，服务端注入 Bearer token，
// 并把 notifications/message 与最终结果以 NDJSON 行流式回传。
// AI 会话运行态、事件缓冲与断线续接完全归属目标 Agent（doagent_turn_hub.go），
// 本 BFF 不持有跨请求会话缓冲，支持多副本部署与滚动重启无感续接。
export async function POST(req: Request) {
  const rejected = rejectCrossOriginMutation(req)
  if (rejected) return rejected
  let gateway: string
  let token: string
  try {
    ;({ gateway, token } = readAllowedAuth(req))
  } catch (err) {
    return gatewayPolicyResponse(err) || Response.json({ error: "gateway 策略检查失败" }, { status: 500 })
  }
  if (!gateway || !token) {
    return Response.json({ error: "缺少 gateway 地址或 token" }, { status: 400 })
  }

  let body: RpcBody
  try {
    body = (await req.json()) as RpcBody
  } catch {
    return Response.json({ error: "请求体不是合法 JSON" }, { status: 400 })
  }
  if (!body || typeof body !== "object" || Array.isArray(body)) {
    return Response.json({ error: "请求体必须为对象" }, { status: 400 })
  }

  const { cluster, instance, tool, arguments: args } = body
  if (body.expectedReleaseCommit !== undefined &&
      (typeof body.expectedReleaseCommit !== "string" || !/^[a-f0-9]{40}$/.test(body.expectedReleaseCommit))) {
    return Response.json({ error: "expectedReleaseCommit 必须是完整提交 SHA" }, { status: 400 })
  }
  if (typeof cluster !== "string" || typeof instance !== "string" ||
      !RPC_REQUEST_ID_PATTERN.test(cluster) || cluster.includes("..") ||
      !RPC_REQUEST_ID_PATTERN.test(instance) || instance.includes("..")) {
    return Response.json({ error: "缺少或无效的 cluster / instance" }, { status: 400 })
  }
  if (!args || Array.isArray(args) || typeof args !== "object" ||
      typeof args.session_id !== "string" || !/^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(args.session_id) || args.session_id.includes("..")) {
    return Response.json({ error: "需要有效的操作 session_id" }, { status: 400 })
  }
  if (body.requestId !== undefined &&
      (typeof body.requestId !== "string" || !RPC_REQUEST_ID_PATTERN.test(body.requestId) || body.cancelRequestId !== undefined)) {
    return Response.json({ error: "requestId 无效" }, { status: 400 })
  }
  if (body.cancelRequestId !== undefined &&
      (typeof body.cancelRequestId !== "string" || !RPC_REQUEST_ID_PATTERN.test(body.cancelRequestId))) {
    return Response.json({ error: "cancelRequestId 无效" }, { status: 400 })
  }
  if (body.persistOnDisconnect !== undefined && typeof body.persistOnDisconnect !== "boolean") {
    return Response.json({ error: "persistOnDisconnect 无效" }, { status: 400 })
  }
  if (body.cancelRequestId) {
    const active = activeRpcCalls.get(body.cancelRequestId)
    if (!active ||
        active.gateway !== gateway ||
        active.token !== token ||
        active.cluster !== cluster ||
        active.instance !== instance ||
        active.sessionId !== args.session_id) {
      // 调用已经不在这张表里：可能刚刚完成，也可能停在了别的 Next 实例上。
      // 用 code 区分于鉴权/参数错误，浏览器据此提示「已结束」而不是「停止失败」。
      return Response.json({ error: "RPC 不存在或已结束", code: "rpc_not_active" }, { status: 409 })
    }
    active.cancel()
    return Response.json({
      request_id: body.cancelRequestId,
      cancel_requested: true,
    }, { headers: { "Cache-Control": "no-store" } })
  }
  if (!tool) {
    return Response.json({ error: "缺少 tool" }, { status: 400 })
  }
  if (!body.requestId) {
    return Response.json({ error: "缺少 requestId" }, { status: 400 })
  }

  const requestId = body.requestId
  if (activeRpcCalls.has(requestId)) {
    return Response.json({ error: "requestId 已被占用" }, { status: 409 })
  }
  if (activeRpcCalls.size >= MAX_ACTIVE_RPC_CALLS) {
    return Response.json({ error: "并发 RPC 请求数已达上限，请稍后再试" }, { status: 429 })
  }

  const wsUrl = `${toWsBase(gateway)}/v1/rpc?cluster=${encodeURIComponent(
    cluster,
  )}&instance=${encodeURIComponent(instance)}`

  const promptMode = typeof args.mode === "string" ? args.mode.trim().toLowerCase() : ""
  // Interactive AI turns run detached on the target Agent (via execution_id):
  // closing the browser HTTP stream only closes this stateless BFF socket
  // without sending tools/cancel. Explicit stop uses Agent mode="cancel".
  const persistOnDisconnect =
    body.persistOnDisconnect === true &&
    tool === TOOLS.prompt &&
    !AGENT_PROMPT_CONTROL_MODES.has(promptMode)
  // A detached doops_bg is Gateway-hosted; a detached AI prompt is Agent-hosted.
  // An attach observer also closes cleanly on client disconnect without cancelling the live turn.
  const detached =
    (tool === TOOLS.bg && args.detach === true) ||
    persistOnDisconnect ||
    (tool === TOOLS.prompt && promptMode === "attach")
  const sendHeartbeats = tool === TOOLS.prompt && (persistOnDisconnect || promptMode === "attach")

  const encoder = new TextEncoder()
  let requestCancellation = () => {}
  let cancellationRequested = false
  const activeCall: ActiveRpcCall = {
    gateway,
    token,
    cluster,
    instance,
    sessionId: args.session_id,
    cancel: () => {
      cancellationRequested = true
      requestCancellation()
    },
  }
  activeRpcCalls.set(requestId, activeCall)

  const stream = new ReadableStream({
    start(controller) {
      let closed = false
      let heartbeatTimer: ReturnType<typeof setTimeout> | null = null
      const clearHeartbeatTimer = () => {
        if (heartbeatTimer) {
          clearTimeout(heartbeatTimer)
          heartbeatTimer = null
        }
      }
      const scheduleHeartbeat = () => {
        clearHeartbeatTimer()
        if (!sendHeartbeats || closed || terminal) return
        heartbeatTimer = setTimeout(() => {
          if (closed || terminal) return
          send({ type: "heartbeat" })
        }, RPC_HEARTBEAT_INTERVAL_MS)
      }
      const send = (obj: unknown) => {
        if (closed) return
        try {
          controller.enqueue(encoder.encode(JSON.stringify(obj) + "\n"))
          scheduleHeartbeat()
        } catch {
          // The browser may have canceled the response while the upstream RPC
          // is still being drained for terminal evidence.
        }
      }
      const finish = () => {
        if (closed) return
        clearHeartbeatTimer()
        send({ type: "done" })
        closed = true
        clearHeartbeatTimer()
        clearCancelTimer()
        clearExecutionTimer()
        activeRpcCalls.delete(requestId)
        req.signal.removeEventListener("abort", requestCancellation)
        try {
          controller.close()
        } catch {
          /* noop */
        }
      }

      let ws: WebSocket | undefined
      let dispatched = false
      let cancelSent = false
      let terminal = false
      let executionTimer: ReturnType<typeof setTimeout> | null = null
      let cancelTimer: ReturnType<typeof setTimeout> | null = null
      const clearExecutionTimer = () => {
        if (executionTimer) {
          clearTimeout(executionTimer)
          executionTimer = null
        }
      }
      const clearCancelTimer = () => {
        if (cancelTimer) {
          clearTimeout(cancelTimer)
          cancelTimer = null
        }
      }
      const armExecutionTimer = () => {
        clearExecutionTimer()
        if (tool !== TOOLS.prompt) return
        executionTimer = setTimeout(() => {
          if (closed || terminal) return
          requestCancellation()
        }, AGENT_PROMPT_EXECUTION_MS)
      }
      const finishUncertain = () => {
        if (terminal || closed) return
        terminal = true
        send({ type: "error", error: "execution_outcome_unknown：远端终态未确认，请核对实际状态，不要直接重放原任务", code: -32008 })
        try { ws?.close() } catch { /* noop */ }
        finish()
      }
      const sendCancel = () => {
        if (!cancellationRequested || cancelSent || terminal || closed) return
        if (!dispatched) {
          // 派发前停止由 requestCancellation 回 -32007；这里只补一条可见提示。
          send({ type: "cancel", state: "not_dispatched" })
          return
        }
        if (ws?.readyState !== WebSocket.OPEN) {
          // 早期版本在这里直接 return：既不通知浏览器，也不 arm 超时，
          // 用户看到「已请求停止」而远端照跑。现在必须先报告停止没有送达。
          send({ type: "cancel", state: "unavailable", error: "与 Gateway 的连接已断开，停止请求没有送达" })
          finishUncertain()
          return
        }
        cancelSent = true
        try {
          ws.send(JSON.stringify({ jsonrpc: "2.0", id: 3, method: "tools/cancel", params: { id: callId } }))
          clearCancelTimer()
          cancelTimer = setTimeout(finishUncertain, CANCEL_CONFIRM_MS)
          send({ type: "cancel", state: "requested" })
        } catch {
          send({ type: "cancel", state: "unavailable", error: "停止请求没有送达" })
          finishUncertain()
        }
      }
      requestCancellation = () => {
        if (terminal) return
        if (detached) {
          terminal = true
          try { ws?.close() } catch { /* noop */ }
          finish()
          return
        }
        cancellationRequested = true
        clearExecutionTimer()
        if (!dispatched) {
          terminal = true
          send({ type: "error", error: "请求派发前已停止", code: -32007 })
          ws?.close()
          finish()
          return
        }
        sendCancel()
      }
      try {
        ws = new WebSocket(wsUrl, {
          headers: { ...forwardClientHeaders(req), Authorization: `Bearer ${token}` },
          followRedirects: false,
        })
      } catch (err) {
        send({ type: "error", error: `无法建立连接: ${(err as Error).message}` })
        finish()
        return
      }

      const callId = 2

      ws.on("open", () => {
        if (terminal) {
          ws?.close()
          return
        }
        send({ type: "open", request_id: requestId })
        ws.send(JSON.stringify({
          jsonrpc: "2.0", id: 1, method: "initialize",
          params: body.requiredProtocol || body.expectedReleaseCommit ? {
            upgrade_operation_id: args.upgrade_operation_id,
            session_id: args.session_id,
            expected_release_commit: body.expectedReleaseCommit,
            required_protocol: body.requiredProtocol,
          } : {},
        }))
      })

      ws.on("message", (raw: WebSocket.RawData) => {
        let msg: any
        try {
          msg = JSON.parse(raw.toString())
        } catch {
          return
        }
        if (terminal) return

        // initialize 应答后发起工具调用
        if (msg.id === 1 && (msg.result !== undefined || msg.error !== undefined)) {
          if (msg.error) {
            terminal = true
            send({ type: "error", error: msg.error?.message || "initialize 失败", code: msg.error?.code, data: msg.error?.data })
            ws.close()
            return
          }
          if (body.requiredProtocol) {
            const protocol = msg.result?.capabilities?.protocols?.[body.requiredProtocol]
            if (body.requiredProtocol !== "structuredSSH" || protocol?.schemaVersion !== "doops.sh/structured-ssh/v1" || protocol?.tool !== TOOLS.ssh || protocol?.structuredArgv !== true) {
              terminal = true
              send({ type: "error", error: "目标 Agent 缺少 structuredSSH 协议能力，升级验收未通过" })
              ws.close()
              return
            }
          }
          if (body.expectedReleaseCommit !== undefined) {
            const actual = msg.result?.capabilities?.releaseCommit
            if (actual !== body.expectedReleaseCommit) {
              terminal = true
              send({ type: "error", error: `Agent release_commit 验收失败：实际 ${typeof actual === "string" ? actual : "未提供"}，预期 ${body.expectedReleaseCommit}` })
              ws.close()
              return
            }
          }
          send({ type: "capabilities", capabilities: msg.result?.capabilities })
          ws.send(
            JSON.stringify({
              jsonrpc: "2.0",
              id: callId,
              method: "tools/call",
              params: {
                name: tool,
                arguments: args || {},
                ...(persistOnDisconnect ? { execution_id: requestId } : {}),
              },
            }),
          )
          dispatched = true
          armExecutionTimer()
          sendCancel()
          return
        }

        // tools/cancel 的应答（id 恒为 3）。旧实现完全忽略它：{"canceled":false}
        // 表示 Gateway 已没有这条调用、停止根本没生效，必须让用户看见。
        if (msg.id === 3) {
          if (msg.result?.canceled === true) {
            send({ type: "cancel", state: "remote_canceled" })
            clearCancelTimer()
            cancelTimer = setTimeout(finishUncertain, CANCEL_CONFIRM_MS)
            return
          }
          send({
            type: "cancel",
            state: "rejected",
            error: msg.error?.message || "Gateway 未找到仍在运行的命令（可能已结束），停止没有生效",
          })
          return
        }

        // Gateway 托管后台任务的回执：audit_id 供「后台任务」页查询/停止。
        if (msg.method === "notifications/doops/background_task") {
          if (msg.params?.request_id !== callId) return
          send({ type: "background_task", audit_id: msg.params?.audit_id, operation_id: msg.params?.operation_id })
          return
        }

        // 流式输出通知
        if (msg.method === "notifications/message") {
          if (msg.params?.sessionID !== args.session_id || msg.params?.request_id !== callId) return
          const data = msg.params?.data ?? ""
          send({
            type: "output",
            data,
            kind: msg.params?.kind,
            session: msg.params?.sessionID,
            ...(typeof msg.params?.seq === "number" ? { seq: msg.params.seq } : {}),
          })
          return
        }

        // 最终结果
        if (msg.id === callId) {
          terminal = true
          clearCancelTimer()
          clearExecutionTimer()
          clearHeartbeatTimer()
          if (msg.error) {
            send({ type: "error", error: msg.error?.message || "执行失败", code: msg.error?.code, data: msg.error?.data })
          } else if (msg.result?.isError) {
            send({ type: "error", error: msg.result.content?.map((item: { text?: string }) => item.text || "").join("") || "工具执行失败", data: { result: msg.result } })
          } else if (msg.result !== undefined) {
            send({ type: "result", result: msg.result })
          } else {
            send({ type: "error", error: "工具返回了无效结果" })
          }
          ws.close()
        }
      })

      // Gateway refuses login or target access before the upgrade with a plain HTTP
      // status. Nothing was dispatched, so this is a terminal error, never an unknown outcome.
      ws.on("unexpected-response", async (_request, response) => {
        clearExecutionTimer()
        clearHeartbeatTimer()
        if (!terminal) {
          terminal = true
          const rejection = await readGatewayUpgradeRejection(response)
          send({ type: "error", error: rejection.message, code: rejection.code })
        }
        // With this listener ws no longer aborts the handshake on its own.
        ws?.terminate()
        finish()
      })

      ws.on("error", (err: Error) => {
        clearExecutionTimer()
        clearHeartbeatTimer()
        if (!terminal && dispatched) finishUncertain()
        else if (!terminal) send({ type: "error", error: `连接错误: ${err.message}` })
        finish()
      })

      ws.on("close", () => {
        clearExecutionTimer()
        clearCancelTimer()
        clearHeartbeatTimer()
        if (!terminal && dispatched) finishUncertain()
        else if (!terminal) send({ type: "error", error: "Gateway 连接已结束，未收到执行结果" })
        finish()
      })

      // Cancellation is deliberately separate from closing the original RPC stream.
      req.signal.addEventListener("abort", requestCancellation, { once: true })
      if (req.signal.aborted) requestCancellation()
    },
    cancel() {
      activeCall.cancel()
    },
  })

  return new Response(stream, {
    headers: {
      "Content-Type": "application/x-ndjson; charset=utf-8",
      "Cache-Control": "no-store, no-cache, no-transform",
      "X-Content-Type-Options": "nosniff",
      "X-Accel-Buffering": "no",
      Connection: "keep-alive",
    },
  })
}
