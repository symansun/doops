import WebSocket from "ws"
import { TOOLS, toWsBase } from "@/lib/gateway"
import {
  gatewayPolicyResponse,
  readAllowedAuth,
} from "@/lib/gateway-policy"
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
  attachProbe?: boolean
  attachSession?: boolean
  skipReplay?: boolean
  attachRequestId?: string
}

const AGENT_PROMPT_EXECUTION_MS = 30 * 60_000
// Gateway 收到 tools/cancel 后最多等 30 秒让 Agent 交出终态
// (backend/agent/internal/server/execution_lifecycle.go)。浏览器侧必须比它宽，
// 否则一次成功的停止也会被判成「远端终态未确认」。
const CANCEL_CONFIRM_MS = 35_000
const MAX_ACTIVE_RPC_CALLS = 64
const MAX_BUFFERED_FRAMES = 4096
const MAX_BUFFERED_BYTES = 4 * 1024 * 1024
const RECENT_COMPLETED_TTL_MS = 15_000
const MAX_RECENT_COMPLETED = 8
const MAX_RECENT_COMPLETED_TOTAL_BYTES = 8 * 1024 * 1024
const MAX_STORED_INSTRUCTION_CHARS = 65_536
const RPC_REQUEST_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/
const NDJSON_STREAM_HEADERS = {
  "Content-Type": "application/x-ndjson; charset=utf-8",
  "Cache-Control": "no-store, no-cache, no-transform",
  "X-Content-Type-Options": "nosniff",
  "X-Accel-Buffering": "no",
  Connection: "keep-alive",
} as const

interface RpcSubscriber {
  enqueueChunk: (chunk: Uint8Array) => void
  close: () => void
}

interface PersistedProbeInfo {
  request_id: string
  execution_id: string
  instruction: string
  is_extension: boolean
  buffer_truncated: boolean
  has_output_events: boolean
  started_at: number
}

interface ActiveRpcCall {
  requestId: string
  gateway: string
  token: string
  cluster: string
  instance: string
  sessionId: string
  persisted: boolean
  cancel: () => void
  probeInfo?: () => PersistedProbeInfo
  attach?: (subscriber: RpcSubscriber, options?: { skipReplay?: boolean }) => () => void
}

interface RecentCompletedRun {
  requestId: string
  gateway: string
  token: string
  cluster: string
  instance: string
  sessionId: string
  info: PersistedProbeInfo
  chunks: Uint8Array[]
  totalBytes: number
  completedAt: number
}

const activeRpcCalls = new Map<string, ActiveRpcCall>()
const recentCompletedRuns = new Map<string, RecentCompletedRun>()

function matchesCallOwner(
  entry: { gateway: string; token: string; cluster: string; instance: string; sessionId: string },
  gateway: string,
  token: string,
  cluster: string,
  instance: string,
  sessionId: string,
): boolean {
  return (
    entry.gateway === gateway &&
    entry.token === token &&
    entry.cluster === cluster &&
    entry.instance === instance &&
    entry.sessionId === sessionId
  )
}

function pruneRecentCompletedRuns(now = Date.now()): void {
  let totalBytes = 0
  for (const [id, entry] of recentCompletedRuns) {
    if (now - entry.completedAt > RECENT_COMPLETED_TTL_MS) {
      recentCompletedRuns.delete(id)
    } else {
      totalBytes += entry.totalBytes
    }
  }
  while (recentCompletedRuns.size > MAX_RECENT_COMPLETED || totalBytes > MAX_RECENT_COMPLETED_TOTAL_BYTES) {
    const oldestKey = recentCompletedRuns.keys().next().value
    if (!oldestKey) break
    const oldest = recentCompletedRuns.get(oldestKey)
    recentCompletedRuns.delete(oldestKey)
    if (oldest) totalBytes -= oldest.totalBytes
  }
}

function recordRecentCompletedRun(entry: RecentCompletedRun): void {
  pruneRecentCompletedRuns(entry.completedAt)
  if (entry.totalBytes > MAX_RECENT_COMPLETED_TOTAL_BYTES) return
  recentCompletedRuns.delete(entry.requestId)
  recentCompletedRuns.set(entry.requestId, entry)
  pruneRecentCompletedRuns(entry.completedAt)
}

function clearRecentCompletedForSession(
  gateway: string,
  token: string,
  cluster: string,
  instance: string,
  sessionId: string,
): void {
  for (const [id, entry] of recentCompletedRuns) {
    if (matchesCallOwner(entry, gateway, token, cluster, instance, sessionId)) {
      recentCompletedRuns.delete(id)
    }
  }
}

function findActivePersistedCall(
  gateway: string,
  token: string,
  cluster: string,
  instance: string,
  sessionId: string,
  preferredRequestId?: string,
): ActiveRpcCall | null {
  if (preferredRequestId) {
    const exact = activeRpcCalls.get(preferredRequestId)
    if (exact?.persisted && matchesCallOwner(exact, gateway, token, cluster, instance, sessionId)) {
      return exact
    }
    return null
  }
  let latest: ActiveRpcCall | null = null
  for (const candidate of activeRpcCalls.values()) {
    if (!candidate.persisted) continue
    if (!matchesCallOwner(candidate, gateway, token, cluster, instance, sessionId)) continue
    latest = candidate
  }
  return latest
}

// 通过服务端 WS 桥接 gateway /v1/rpc。
// 浏览器 POST 工具调用，服务端注入 Bearer token，
// 并把 notifications/message 与最终结果以 NDJSON 行流式回传。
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
  if (body.attachRequestId !== undefined &&
      (typeof body.attachRequestId !== "string" || !RPC_REQUEST_ID_PATTERN.test(body.attachRequestId))) {
    return Response.json({ error: "attachRequestId 无效" }, { status: 400 })
  }
  if ((body.persistOnDisconnect !== undefined && typeof body.persistOnDisconnect !== "boolean") ||
      (body.attachProbe !== undefined && typeof body.attachProbe !== "boolean") ||
      (body.attachSession !== undefined && typeof body.attachSession !== "boolean") ||
      (body.skipReplay !== undefined && typeof body.skipReplay !== "boolean")) {
    return Response.json({ error: "布尔控制参数无效" }, { status: 400 })
  }
  if ((body.attachProbe || body.attachSession) &&
      (body.cancelRequestId !== undefined || body.requestId !== undefined || tool !== undefined || (body.attachProbe && body.attachSession))) {
    return Response.json({ error: "附加会话参数冲突" }, { status: 400 })
  }
  if (body.cancelRequestId) {
    const active = activeRpcCalls.get(body.cancelRequestId)
    if (!active || !matchesCallOwner(active, gateway, token, cluster, instance, args.session_id)) {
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
  if (body.attachProbe) {
    pruneRecentCompletedRuns()
    const active = findActivePersistedCall(
      gateway,
      token,
      cluster,
      instance,
      args.session_id,
      body.attachRequestId,
    )
    if (!active?.probeInfo) {
      return Response.json({ active: false }, { headers: { "Cache-Control": "no-store" } })
    }
    return Response.json(
      { active: true, ...active.probeInfo() },
      { headers: { "Cache-Control": "no-store" } },
    )
  }
  if (body.attachSession) {
    pruneRecentCompletedRuns()
    const encoder = new TextEncoder()
    const active = findActivePersistedCall(
      gateway,
      token,
      cluster,
      instance,
      args.session_id,
      body.attachRequestId,
    )
    if (active?.attach && active.probeInfo) {
      const probe = active.probeInfo()
      let detach = () => {}
      const attachStream = new ReadableStream({
        start(controller) {
          let closed = false
          const closeSelf = () => {
            if (closed) return
            closed = true
            req.signal.removeEventListener("abort", handleDetach)
            try { controller.close() } catch { /* noop */ }
          }
          const subscriber: RpcSubscriber = {
            enqueueChunk(chunk) {
              if (closed) return
              try {
                controller.enqueue(chunk)
              } catch {
                handleDetach()
              }
            },
            close: closeSelf,
          }
          let unsubscribe = () => {}
          const handleDetach = () => {
            unsubscribe()
            closeSelf()
          }
          detach = handleDetach
          subscriber.enqueueChunk(encoder.encode(JSON.stringify({ type: "attached", ...probe }) + "\n"))
          unsubscribe = active.attach!(subscriber, { skipReplay: body.skipReplay === true })
          if (closed || req.signal.aborted) {
            handleDetach()
            return
          }
          req.signal.addEventListener("abort", handleDetach, { once: true })
        },
        cancel() {
          detach()
        },
      })
      return new Response(attachStream, { headers: NDJSON_STREAM_HEADERS })
    }

    if (body.attachRequestId) {
      const recent = recentCompletedRuns.get(body.attachRequestId)
      if (recent && matchesCallOwner(recent, gateway, token, cluster, instance, args.session_id)) {
        recentCompletedRuns.delete(body.attachRequestId)
        const recentStream = new ReadableStream({
          start(controller) {
            try {
              controller.enqueue(encoder.encode(JSON.stringify({ type: "attached", ...recent.info }) + "\n"))
              if (body.skipReplay !== true) {
                for (const chunk of recent.chunks) {
                  controller.enqueue(chunk)
                }
              }
              controller.enqueue(encoder.encode(JSON.stringify({ type: "done" }) + "\n"))
            } catch {
              /* noop */
            } finally {
              try { controller.close() } catch { /* noop */ }
            }
          },
        })
        return new Response(recentStream, { headers: NDJSON_STREAM_HEADERS })
      }
    }

    const notActiveBody = `${JSON.stringify({ type: "not_active" })}\n${JSON.stringify({ type: "done" })}\n`
    return new Response(notActiveBody, { headers: NDJSON_STREAM_HEADERS })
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

  // A detached doops_bg is Gateway-hosted: aborting this stream closes the
  // upstream socket without tools/cancel. Explicit stop uses the
  // /api/background-tasks/<id>/cancel endpoint.
  const detached = tool === TOOLS.bg && args.detach === true
  const persistOnDisconnect =
    body.persistOnDisconnect === true &&
    tool === TOOLS.prompt &&
    args.mode !== "metadata" &&
    args.mode !== "history" &&
    args.mode !== "sessions"

  if (persistOnDisconnect) {
    clearRecentCompletedForSession(gateway, token, cluster, instance, args.session_id)
  }

  const storedInstruction =
    persistOnDisconnect && typeof args.instruction === "string"
      ? args.instruction.slice(0, MAX_STORED_INSTRUCTION_CHARS)
      : ""
  const isExtension = persistOnDisconnect && args.operation === "apply"
  const startedAt = Date.now()

  const encoder = new TextEncoder()
  const subscribers = new Set<RpcSubscriber>()
  const bufferedChunks: Uint8Array[] = []
  let bufferedBytes = 0
  let bufferTruncated = false
  let hasOutputEvents = false
  let hadSubscriberDetach = false
  let terminalChunk: Uint8Array | null = null
  let finished = false
  let requestCancellation = () => {}
  let cancellationRequested = false

  const buildProbeInfo = (): PersistedProbeInfo => ({
    request_id: requestId,
    execution_id: requestId,
    instruction: storedInstruction,
    is_extension: isExtension,
    buffer_truncated: bufferTruncated,
    has_output_events: hasOutputEvents,
    started_at: startedAt,
  })

  const activeCall: ActiveRpcCall = {
    requestId,
    gateway,
    token,
    cluster,
    instance,
    sessionId: args.session_id,
    persisted: persistOnDisconnect,
    cancel: () => {
      cancellationRequested = true
      requestCancellation()
    },
    ...(persistOnDisconnect
      ? {
          probeInfo: buildProbeInfo,
          attach: (subscriber: RpcSubscriber, options?: { skipReplay?: boolean }) => {
            if (finished) {
              if (options?.skipReplay !== true) {
                for (const chunk of bufferedChunks) {
                  subscriber.enqueueChunk(chunk)
                }
              }
              subscriber.enqueueChunk(encoder.encode(JSON.stringify({ type: "done" }) + "\n"))
              subscriber.close()
              return () => {}
            }
            if (options?.skipReplay !== true) {
              for (const chunk of bufferedChunks) {
                subscriber.enqueueChunk(chunk)
              }
            }
            subscribers.add(subscriber)
            return () => {
              if (subscribers.delete(subscriber)) {
                hadSubscriberDetach = true
              }
            }
          },
        }
      : {}),
  }
  activeRpcCalls.set(requestId, activeCall)

  let detachInitial = () => {}
  const stream = new ReadableStream({
    start(controller) {
      let initialClosed = false
      const closeInitial = () => {
        if (initialClosed) return
        initialClosed = true
        req.signal.removeEventListener("abort", handleInitialAbort)
        try {
          controller.close()
        } catch {
          /* noop */
        }
      }
      const initialSubscriber: RpcSubscriber = {
        enqueueChunk(chunk) {
          if (initialClosed) return
          try {
            controller.enqueue(chunk)
          } catch {
            // The browser may have canceled the response while the upstream RPC
            // is still being drained for terminal evidence or running detached.
            if (persistOnDisconnect) {
              handleInitialDetach()
            }
          }
        },
        close: closeInitial,
      }
      const handleInitialDetach = () => {
        if (subscribers.delete(initialSubscriber)) {
          hadSubscriberDetach = true
        }
        closeInitial()
      }
      const handleInitialAbort = () => {
        if (persistOnDisconnect) {
          handleInitialDetach()
          return
        }
        requestCancellation()
      }
      detachInitial = handleInitialDetach
      subscribers.add(initialSubscriber)

      const send = (obj: Record<string, unknown>) => {
        if (finished) return
        const chunk = encoder.encode(JSON.stringify(obj) + "\n")
        const frameType = typeof obj.type === "string" ? obj.type : ""
        if (persistOnDisconnect && frameType !== "open" && frameType !== "done") {
          if (frameType === "output") hasOutputEvents = true
          if (frameType === "result" || frameType === "error") terminalChunk = chunk
          if (!bufferTruncated) {
            if (bufferedChunks.length < MAX_BUFFERED_FRAMES && bufferedBytes + chunk.byteLength <= MAX_BUFFERED_BYTES) {
              bufferedChunks.push(chunk)
              bufferedBytes += chunk.byteLength
            } else {
              bufferTruncated = true
            }
          }
        }
        for (const sub of [...subscribers]) {
          sub.enqueueChunk(chunk)
        }
      }
      const finish = () => {
        if (finished) return
        const doneChunk = encoder.encode(JSON.stringify({ type: "done" }) + "\n")
        const subscriberCountBeforeClose = subscribers.size
        for (const sub of [...subscribers]) {
          sub.enqueueChunk(doneChunk)
          sub.close()
        }
        subscribers.clear()
        finished = true
        clearCancelTimer()
        clearExecutionTimer()
        activeRpcCalls.delete(requestId)
        req.signal.removeEventListener("abort", handleInitialAbort)
        if (persistOnDisconnect && (hadSubscriberDetach || subscriberCountBeforeClose === 0)) {
          const snapshotChunks = [...bufferedChunks]
          let snapshotBytes = bufferedBytes
          if (bufferTruncated && terminalChunk) {
            snapshotChunks.push(terminalChunk)
            snapshotBytes += terminalChunk.byteLength
          }
          recordRecentCompletedRun({
            requestId,
            gateway,
            token,
            cluster,
            instance,
            sessionId: activeCall.sessionId,
            info: buildProbeInfo(),
            chunks: snapshotChunks,
            totalBytes: snapshotBytes,
            completedAt: Date.now(),
          })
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
          if (finished || terminal) return
          requestCancellation()
        }, AGENT_PROMPT_EXECUTION_MS)
      }
      const finishUncertain = () => {
        if (terminal || finished) return
        terminal = true
        send({ type: "error", error: "execution_outcome_unknown：远端终态未确认，请核对实际状态，不要直接重放原任务", code: -32008 })
        try { ws?.close() } catch { /* noop */ }
        finish()
      }
      const sendCancel = () => {
        if (!cancellationRequested || cancelSent || terminal || finished) return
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
          send({ type: "output", data, kind: msg.params?.kind, session: msg.params?.sessionID })
          return
        }

        // 最终结果
        if (msg.id === callId) {
          terminal = true
          clearCancelTimer()
          clearExecutionTimer()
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
        if (!terminal && dispatched) finishUncertain()
        else if (!terminal) send({ type: "error", error: `连接错误: ${err.message}` })
        finish()
      })

      ws.on("close", () => {
        clearExecutionTimer()
        clearCancelTimer()
        if (!terminal && dispatched) finishUncertain()
        else if (!terminal) send({ type: "error", error: "Gateway 连接已结束，未收到执行结果" })
        finish()
      })

      // Cancellation is deliberately separate from closing the original RPC stream.
      req.signal.addEventListener("abort", handleInitialAbort, { once: true })
      if (req.signal.aborted) handleInitialAbort()
    },
    cancel() {
      if (persistOnDisconnect) {
        detachInitial()
        return
      }
      activeCall.cancel()
    },
  })

  return new Response(stream, { headers: NDJSON_STREAM_HEADERS })
}
