import { consoleFetch } from "../core/network-error.ts"
import type { TerminalFeatures, TerminalTargetRef } from "./terminal-transport.ts"

// 1-byte binary frame headers matching backend/agent/internal/server/terminal_ws_http.go
export const TERMINAL_WS_FRAME_DATA = 0x00
export const TERMINAL_WS_FRAME_RESIZE = 0x01
export const TERMINAL_WS_FRAME_PING = 0x02
export const TERMINAL_WS_FRAME_ACK = 0x03
export const TERMINAL_WS_FRAME_CONTROL = 0x04

const FLOW_ACK_THRESHOLD_BYTES = 32 * 1024
const WS_CONNECT_TIMEOUT_MS = 5000

const textEncoder = new TextEncoder()
const textDecoder = new TextDecoder("utf-8", { fatal: false })

export class TerminalWsUnavailableError extends Error {
  status?: number
  constructor(message: string, status?: number) {
    super(message)
    this.name = "TerminalWsUnavailableError"
    this.status = status
  }
}

export interface TerminalWsTicket {
  ticket: string
  expires_in_seconds: number
  ws_path: string
}

export type TerminalWsControlEvent =
  | { type: "ready"; term: string; cursor: number; cwd?: string; features?: TerminalFeatures }
  | { type: "exit"; exit: number; cursor: number }
  | { type: "error"; error: string }
  | { type: "truncated" }

export interface DecodedTerminalWsFrame {
  type: number
  payload: Uint8Array
}

export function encodeTerminalWsFrame(type: number, payload?: Uint8Array | string): Uint8Array<ArrayBuffer> {
  const body =
    payload === undefined
      ? new Uint8Array(0)
      : typeof payload === "string"
        ? textEncoder.encode(payload)
        : payload
  const out = new Uint8Array(new ArrayBuffer(1 + body.length))
  out[0] = type & 0xff
  out.set(body, 1)
  return out
}

export function decodeTerminalWsFrame(raw: ArrayBuffer | Uint8Array): DecodedTerminalWsFrame | null {
  const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw)
  if (bytes.length === 0) return null
  return {
    type: bytes[0],
    payload: bytes.subarray(1),
  }
}

export function buildTerminalWsUrl(origin: string, wsPath: string, ticket: string): string {
  const url = new URL(wsPath || "/v1/terminal/ws", origin)
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:"
  url.searchParams.set("ticket", ticket)
  return url.toString()
}

export async function requestTerminalWsTicket(opts: {
  target: TerminalTargetRef
  sessionId: string
  term?: string
  cursor?: number
  cols?: number
  rows?: number
  replay?: boolean
  signal?: AbortSignal
}): Promise<TerminalWsTicket> {
  const res = await consoleFetch("/api/terminal/ticket", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      cluster: opts.target.cluster,
      instance: opts.target.instance,
      session_id: opts.sessionId,
      ...(opts.term ? { term: opts.term } : {}),
      ...(opts.cursor !== undefined ? { cursor: opts.cursor } : {}),
      ...(opts.cols !== undefined ? { cols: opts.cols } : {}),
      ...(opts.rows !== undefined ? { rows: opts.rows } : {}),
      ...(opts.replay ? { replay: true } : {}),
    }),
    signal: opts.signal,
  })
  let payload: (Partial<TerminalWsTicket> & { error?: string; message?: string }) | null = null
  try {
    payload = (await res.json()) as Partial<TerminalWsTicket> & { error?: string; message?: string }
  } catch {
    payload = null
  }
  if (!res.ok || !payload?.ticket) {
    throw new TerminalWsUnavailableError(
      payload?.message || payload?.error || `终端 WebSocket 凭证签发失败 (${res.status})`,
      res.status,
    )
  }
  return {
    ticket: payload.ticket,
    expires_in_seconds: payload.expires_in_seconds ?? 30,
    ws_path: payload.ws_path || "/v1/terminal/ws",
  }
}

export interface TerminalWsConnection {
  readonly term: string
  readonly cursor: number
  readonly cwd: string
  readonly features?: TerminalFeatures
  sendInput: (data: string) => void
  sendResize: (cols: number, rows: number) => void
  close: () => void
}

export interface TerminalWsCallbacks {
  onData: (bytes: Uint8Array) => void
  onCursor: (cursor: number) => void
  onTruncated: () => void
  onExit: (exitCode: number, cursor: number) => void
  onError: (message: string) => void
  onClose: (reason: string) => void
}

export async function connectTerminalWebSocket(
  opts: {
    target: TerminalTargetRef
    sessionId: string
    term?: string
    cursor?: number
    cols?: number
    rows?: number
    replay?: boolean
    signal?: AbortSignal
  },
  callbacks: TerminalWsCallbacks,
): Promise<TerminalWsConnection> {
  if (typeof window === "undefined" || typeof WebSocket === "undefined") {
    throw new TerminalWsUnavailableError("当前环境不支持 WebSocket")
  }
  const ticketInfo = await requestTerminalWsTicket(opts)
  const wsUrl = buildTerminalWsUrl(window.location.origin, ticketInfo.ws_path, ticketInfo.ticket)

  return new Promise<TerminalWsConnection>((resolve, reject) => {
    let settled = false
    let closedByCaller = false
    let unackedBytes = 0
    const ws = new WebSocket(wsUrl)
    ws.binaryType = "arraybuffer"

    const connectTimer = setTimeout(() => {
      if (!settled) {
        settled = true
        try { ws.close() } catch { /* noop */ }
        reject(new TerminalWsUnavailableError("终端 WebSocket 握手超时"))
      }
    }, WS_CONNECT_TIMEOUT_MS)

    const onAbort = () => {
      closedByCaller = true
      clearTimeout(connectTimer)
      try { ws.close() } catch { /* noop */ }
      if (!settled) {
        settled = true
        reject(new TerminalWsUnavailableError("终端 WebSocket 连接已取消"))
      }
    }
    if (opts.signal) {
      if (opts.signal.aborted) {
        onAbort()
        return
      }
      opts.signal.addEventListener("abort", onAbort, { once: true })
    }

    const sendFrame = (type: number, payload?: Uint8Array | string) => {
      if (ws.readyState !== WebSocket.OPEN) return
      try {
        ws.send(encodeTerminalWsFrame(type, payload))
      } catch {
        /* noop */
      }
    }

    const flushAckIfNeeded = (added: number) => {
      unackedBytes += added
      if (unackedBytes >= FLOW_ACK_THRESHOLD_BYTES) {
        const ack = unackedBytes
        unackedBytes = 0
        sendFrame(TERMINAL_WS_FRAME_ACK, JSON.stringify({ ack }))
      }
    }

    ws.onmessage = (event) => {
      if (!(event.data instanceof ArrayBuffer)) return
      const frame = decodeTerminalWsFrame(event.data)
      if (!frame) return
      switch (frame.type) {
        case TERMINAL_WS_FRAME_DATA: {
          if (frame.payload.length > 0) {
            callbacks.onData(frame.payload)
            flushAckIfNeeded(frame.payload.length)
          }
          break
        }
        case TERMINAL_WS_FRAME_PING: {
          sendFrame(TERMINAL_WS_FRAME_PING, frame.payload)
          break
        }
        case TERMINAL_WS_FRAME_ACK: {
          try {
            const parsed = JSON.parse(textDecoder.decode(frame.payload)) as { cursor?: number }
            if (typeof parsed.cursor === "number") callbacks.onCursor(parsed.cursor)
          } catch {
            /* noop */
          }
          break
        }
        case TERMINAL_WS_FRAME_CONTROL: {
          let ctrl: TerminalWsControlEvent | null = null
          try {
            ctrl = JSON.parse(textDecoder.decode(frame.payload)) as TerminalWsControlEvent
          } catch {
            ctrl = null
          }
          if (!ctrl) return
          if (ctrl.type === "ready" && !settled) {
            settled = true
            clearTimeout(connectTimer)
            resolve({
              term: ctrl.term,
              cursor: ctrl.cursor ?? 0,
              cwd: ctrl.cwd ?? "",
              features: ctrl.features,
              sendInput: (data: string) => {
                if (data) sendFrame(TERMINAL_WS_FRAME_DATA, data)
              },
              sendResize: (cols: number, rows: number) => {
                sendFrame(TERMINAL_WS_FRAME_RESIZE, JSON.stringify({ cols, rows }))
              },
              close: () => {
                closedByCaller = true
                opts.signal?.removeEventListener("abort", onAbort)
                try { ws.close(1000, "client_close") } catch { /* noop */ }
              },
            })
            return
          }
          if (ctrl.type === "truncated") {
            callbacks.onTruncated()
          } else if (ctrl.type === "exit") {
            callbacks.onExit(ctrl.exit ?? 0, ctrl.cursor ?? 0)
          } else if (ctrl.type === "error") {
            if (!settled) {
              settled = true
              clearTimeout(connectTimer)
              reject(new Error(ctrl.error || "终端会话初始化失败"))
            } else {
              callbacks.onError(ctrl.error || "终端流发生错误")
            }
          }
          break
        }
      }
    }

    ws.onerror = () => {
      if (!settled) {
        settled = true
        clearTimeout(connectTimer)
        opts.signal?.removeEventListener("abort", onAbort)
        reject(new TerminalWsUnavailableError("终端 WebSocket 握手失败，自动回退 HTTP 模式"))
      }
    }

    ws.onclose = (ev) => {
      clearTimeout(connectTimer)
      opts.signal?.removeEventListener("abort", onAbort)
      if (!settled) {
        settled = true
        reject(new TerminalWsUnavailableError(ev.reason || `终端 WebSocket 连接关闭 (${ev.code})`))
        return
      }
      if (!closedByCaller) {
        callbacks.onClose(ev.reason || `连接已关闭 (${ev.code})`)
      }
    }
  })
}
