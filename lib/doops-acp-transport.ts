"use client"

import {
  createAcpUpdateTranslator,
  parseNdjsonStream,
  projectAcpHistoryMessages,
  type AcpHistoryMessageLike,
  type AcpSessionUpdate,
  type AgentAttachmentReference,
  type AgentStreamEvent,
  type AgentTimelineItem,
  type SimpleAgentExtensionParams,
  type SimpleAgentInterruptParams,
  type SimpleAgentSendParams,
  type SimpleAgentSessionSeed,
  type SimpleAgentTransport,
} from "@agent-cloud/agent-ui"
import type { Session, Target } from "./client"
import { classifyAgentAdmission, shouldTreatCompletedAskToolFailureAsSuccess } from "./agent-error"
import { deploymentRequest, type DeploymentInput } from "./deployment"
import { TOOLS, manifestWarning } from "./gateway"
import { consoleFetch } from "./network-error.ts"
import {
  formatControlPlanePlanReply,
  requestControlPlaneAIPlan,
  shouldRoutePromptToControlPlaneAI,
  extractFindingUrls,
  type ControlPlaneAIPlanResponse,
} from "./control-plane-ai.ts"

export const AGENT_HISTORY_SCHEMA = "doops.sh/agent-history/v1"
export const AGENT_SESSIONS_SCHEMA = "doops.sh/agent-sessions/v1"
export const AGENT_LIVE_TURN_SCHEMA = "doops.sh/agent-live-turn/v1"
export const MAX_AGENT_ATTACHMENT_BYTES = 25 * 1024 * 1024
export const MAX_AGENT_ATTACHMENTS_TOTAL_BYTES = 40 * 1024 * 1024
const MAX_PENDING_ATTACHMENTS = 4
const MAX_PENDING_BYTES = MAX_AGENT_ATTACHMENTS_TOTAL_BYTES
const MAX_PROMPT_CHARS = 64_000
const GATEWAY_RPC_TARGET_OFFLINE_CODE = -32004
const GATEWAY_RPC_CANCELLED_CODE = -32007
const GATEWAY_RPC_OUTCOME_UNKNOWN_CODE = -32008
// Cover full Gateway restart + Agent WS tunnel reconnect (~25-45s) and transient
// campus/Wi-Fi drops (~75s total) without aborting live AI turns.
const DEFAULT_RECONNECT_DELAYS_MS: readonly number[] = [
  400, 800, 1500, 2000, 3000, 3500, 4000, 4500, 5000, 5000, 5000, 5000, 5000, 5000, 5000, 5000, 5000, 5000, 5000,
]
const APPLY_EXTENSION = {
  namespace: "doops.operations",
  semanticType: "apply",
  schemaVersion: "1",
  actions: ["session.apply"],
} as const

export const DOOPS_ATTACH_EXTENSION = {
  namespace: "doops.operations",
  semanticType: "attach",
  schemaVersion: "1",
} as const

export interface ActiveAttachProbe {
  request_id: string
  turn_id?: string
  execution_id: string
  instruction: string
  is_extension: boolean
  buffer_truncated: boolean
  has_output_events: boolean
  latest_seq?: number
  started_at?: number
  skipReplay?: boolean
}

export interface DoopsAcpTransport extends SimpleAgentTransport {
  consumePendingAttach?: () => ActiveAttachProbe | null
}

// Gateway maps `mode=metadata` to ActionAsk with lock key `workspace:<session_id>`,
// while Agent's metadata handler does not read any session workspace files. Using a
// derived `-meta` suffix lets a refreshed browser read model metadata concurrently
// while an interactive AI turn still holds `workspace:<session_id>`.
export function metadataSessionId(sessionId: string): string {
  const base = sessionId.trim() || "console"
  if (base.endsWith("-meta")) return base.slice(0, 128)
  return `${base.slice(0, 123)}-meta`
}

export function isRecoverableStreamDisconnect(params: {
  aborted: boolean
  canceled: boolean
  turnFinished: boolean
  receivedTerminal?: boolean
  projectionError?: string
  rpcError?: string
  rpcErrorCode?: number
  thrownError?: string
}): boolean {
  if (params.aborted || params.canceled || params.turnFinished || params.projectionError) {
    return false
  }
  if (params.thrownError) {
    if (/HTTP 40[0134]|登录已失效|无权访问|跨站请求|参数|JSON|提示词包含敏感/.test(params.thrownError)) {
      return false
    }
    return true
  }
  if (!params.rpcError) {
    return !params.receivedTerminal
  }
  if (params.rpcErrorCode === -32001 || params.rpcErrorCode === -32003 || params.rpcErrorCode === -32602) {
    return false
  }
  return (
    params.rpcErrorCode === GATEWAY_RPC_TARGET_OFFLINE_CODE ||
    params.rpcErrorCode === GATEWAY_RPC_OUTCOME_UNKNOWN_CODE ||
    params.rpcErrorCode === -32009 ||
    params.rpcErrorCode === -32010 ||
    /Gateway 连接已结束|Gateway 拒绝连接|Gateway 暂时不可用|服务暂不可用|连接错误|连接中断|Agent 离线|gateway_draining|target[_ ]offline|attach_stream_lagged|execution_outcome_unknown|502|503|504|ECONNRESET|ECONNREFUSED|EOF|network|Failed to fetch|fetch failed|Load failed/i.test(
      params.rpcError,
    )
  )
}

function isAttachNotActiveResult(text: string): boolean {
  const trimmed = text.trim()
  if (!trimmed.startsWith("{")) return false
  try {
    const parsed = JSON.parse(trimmed) as { attached?: unknown; not_active?: unknown }
    return parsed?.attached === false && parsed?.not_active === true
  } catch {
    return false
  }
}

function waitAbortable(ms: number, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false)
  return new Promise<boolean>((resolve) => {
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", onAbort)
      resolve(true)
    }, ms)
    const onAbort = () => {
      clearTimeout(timer)
      resolve(false)
    }
    signal.addEventListener("abort", onAbort, { once: true })
  })
}

export function reconcileHistoryForAttach(
  items: AgentTimelineItem[],
  probe: ActiveAttachProbe,
): { items: AgentTimelineItem[]; skipReplay: boolean } {
  const instruction = probe.instruction.trim()
  if (probe.buffer_truncated) {
    if (items.length === 0 && !probe.is_extension && instruction) {
      return {
        items: [
          {
            id: `attach-user:${probe.request_id}`,
            kind: "message",
            role: "user",
            text: instruction,
            status: "completed",
            occurredAt: new Date(probe.started_at || Date.now()).toISOString(),
          },
        ],
        skipReplay: true,
      }
    }
    return { items, skipReplay: true }
  }

  let lastUserIdx = -1
  for (let i = items.length - 1; i >= 0; i -= 1) {
    const item = items[i]
    if (item.kind === "message" && item.role === "user") {
      lastUserIdx = i
      break
    }
  }

  if (probe.is_extension) {
    return {
      items: lastUserIdx >= 0 ? items.slice(0, lastUserIdx + 1) : [],
      skipReplay: false,
    }
  }

  let lastUserMatchesActive = false
  if (lastUserIdx >= 0) {
    const lastUser = items[lastUserIdx]
    const lastUserText = lastUser.kind === "message" ? lastUser.text.trim() : ""
    const textMatches = Boolean(
      instruction &&
      lastUserText &&
      (lastUserText === instruction || instruction.endsWith(lastUserText) || lastUserText.endsWith(instruction)),
    )
    const trailing = items.slice(lastUserIdx + 1)
    const hasCompletedAssistantReply = trailing.some(
      (item) => item.kind === "message" && item.role === "assistant" && item.text.trim().length > 0,
    )
    lastUserMatchesActive = textMatches && (probe.has_output_events || !hasCompletedAssistantReply)
  }

  if (lastUserMatchesActive) {
    return { items: items.slice(0, lastUserIdx + 1), skipReplay: false }
  }
  if (!instruction) {
    return { items, skipReplay: false }
  }
  return {
    items: [
      ...items,
      {
        id: `attach-user:${probe.request_id}`,
        kind: "message",
        role: "user",
        text: instruction,
        status: "completed",
        occurredAt: new Date(probe.started_at || Date.now()).toISOString(),
      },
    ],
    skipReplay: false,
  }
}

interface StagedAttachment {
  id: string
  filename: string
  mediaType: string
  bytes: number
  base64: string
}

interface RpcMutationReceipt {
  kind: "doops.verified-mutation"
  verified: boolean
  outcome: "succeeded" | "failed" | "unknown" | "cancelled"
  mutations: unknown[]
  summary?: string
  turn?: Record<string, unknown>
}

interface RpcStreamResult {
  text: string
  structuredContent?: RpcMutationReceipt
  manifestWarning?: string
  error?: string
  errorCode?: number
  canceled: boolean
  uncertain: boolean
  receivedTerminal: boolean
}

function readRpcResultText(result: unknown): string {
  if (!result || typeof result !== "object") return ""
  const rec = result as { content?: Array<{ type?: string; text?: string }> }
  if (!Array.isArray(rec.content)) return ""
  return rec.content
    .filter((item) => item && typeof item.text === "string")
    .map((item) => item.text || "")
    .join("")
}

function readVerifiedMutationReceipt(result: unknown): RpcMutationReceipt | undefined {
  if (!result || typeof result !== "object") return undefined
  const sc = (result as { structuredContent?: unknown }).structuredContent
  if (!sc || typeof sc !== "object" || Array.isArray(sc)) return undefined
  const rec = sc as Record<string, unknown>
  if (rec.kind !== "doops.verified-mutation") return undefined
  return rec as unknown as RpcMutationReceipt
}

function randomRequestId(prefix: string): string {
  if (typeof globalThis.crypto?.randomUUID === "function") {
    return `${prefix}-${globalThis.crypto.randomUUID().replaceAll("-", "").slice(0, 24)}`
  }
  const bytes = new Uint8Array(12)
  globalThis.crypto.getRandomValues(bytes)
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")
  return `${prefix}-${hex.slice(0, 24)}`
}

function toBase64(bytes: Uint8Array): string {
  if (typeof Buffer !== "undefined") {
    return Buffer.from(bytes).toString("base64")
  }
  let binary = ""
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(binary)
}

function safeFilename(raw: string): string {
  const leaf = raw.replaceAll("\\", "/").split("/").pop() || ""
  const cleaned = leaf.replace(/[\u0000-\u001f\u007f]/g, "").trim()
  return (cleaned || "attachment.bin").slice(0, 180)
}

function emitSystemNotice(emit: (event: AgentStreamEvent) => void, id: string, text: string) {
  emit({ type: "text-start", id, role: "system" })
  emit({ type: "text-delta", id, delta: text })
  emit({ type: "text-end", id })
}

export function resolveMetadataModel(metadata: Record<string, unknown>): string {
  if (
    metadata.event_schema !== "doops.sh/acp-events/v1" ||
    !Array.isArray(metadata.event_formats) ||
    !metadata.event_formats.includes("acp")
  ) {
    throw new Error("目标 Agent 不支持结构化 ACP 事件协议，必须升级 Agent")
  }
  let model = typeof metadata.model === "string" ? metadata.model : ""
  if (
    metadata.status === "connected" &&
    typeof metadata.provider === "string" &&
    metadata.provider &&
    model === `${metadata.provider}/unconfigured` &&
    (metadata.metadata as { model?: unknown } | null)?.model === "unconfigured"
  ) {
    const channels = metadata.channel_status as Record<string, { status?: string }> | undefined
    const ready = ["settings", "api_key", "acp"].every((name) => channels?.[name]?.status === "ok")
    const [candidate] = Array.isArray(metadata.models) && metadata.models.length === 1 ? metadata.models : []
    if (!ready || typeof candidate !== "string" || !candidate.trim() || candidate === "unconfigured" || candidate === model) {
      throw new Error("无法确认该 Agent 当前使用的模型，请检查目标的模型凭据")
    }
    model = candidate
  }
  if (metadata.status === "awaiting_model_provider" || metadata.status === "unconfigured" || model === "unconfigured") {
    throw new Error("Gateway 还没有可下发到该节点的模型")
  }
  if (metadata.status !== "connected" || !model.trim()) {
    throw new Error("DoAgent 模型连接不可用")
  }
  return model.trim()
}

export function resolveMetadataModels(metadata: Record<string, unknown>, primaryModel: string): string[] {
  const provider = typeof metadata.provider === "string" ? metadata.provider.trim() : ""
  const normalize = (raw: unknown): string => {
    if (typeof raw !== "string") return ""
    const trimmed = raw.trim()
    if (!trimmed || trimmed === "unconfigured") return ""
    if (provider && trimmed === `${provider}/unconfigured`) return ""
    if (provider && !trimmed.startsWith(`${provider}/`)) {
      return `${provider}/${trimmed}`
    }
    return trimmed
  }
  const primary = primaryModel.trim()
  const out: string[] = []
  const seen = new Set<string>()
  const push = (candidate: string) => {
    if (!candidate || seen.has(candidate)) return
    seen.add(candidate)
    out.push(candidate)
  }
  push(primary)
  const rawList = Array.isArray(metadata.models)
    ? metadata.models
    : Array.isArray((metadata.metadata as { models?: unknown } | null)?.models)
      ? ((metadata.metadata as { models: unknown[] }).models)
      : []
  for (const entry of rawList) {
    push(normalize(entry))
  }
  return out
}

export interface ControlPlanePlanCallbackPayload {
  sessionId: string
  message: string
  result: ControlPlaneAIPlanResponse
}

export function createDoopsAcpTransport(options: {
  session: Session
  target: Target
  sessionId: string
  readOnly?: boolean
  reconnectDelaysMs?: readonly number[]
  onControlPlanePlan?: (payload: ControlPlanePlanCallbackPayload) => void
  shouldBypassControlPlane?: (text: string) => boolean
}): DoopsAcpTransport {
  if (options.session.demo) {
    return createDemoDoopsAcpTransport(options.sessionId, options.readOnly)
  }

  const { target, sessionId, readOnly = false } = options
  const reconnectDelaysMs = options.reconnectDelaysMs ?? DEFAULT_RECONNECT_DELAYS_MS
  const stagedAttachments = new Map<string, StagedAttachment>()
  interface ActiveTurnControl {
    requestId: string
    turnId?: string
    cancelRequested: boolean
    isReconnecting: boolean
    wakeReconnect?: () => void
  }
  const activeTurns = new Map<string, ActiveTurnControl>()
  let supportsAgentLiveTurn = false
  let pendingAttach: ActiveAttachProbe | null = null
  let defaultModel = ""
  let selectedModel = ""
  let availableModels: string[] = []

  async function consumeAskRpcStream(
    response: Response,
    opts: {
      signal?: AbortSignal
      onUpdate?: (update: { kind: string; data: string; seq?: number }) => void
    },
  ): Promise<RpcStreamResult> {
    if (!response.ok) {
      let detail: { error?: string } | null = null
      try { detail = (await response.json()) as { error?: string } } catch { /* ignore */ }
      throw new Error(detail?.error || `智能体请求失败 (HTTP ${response.status})`)
    }
    if (!response.body) {
      throw new Error("智能体流缺少响应正文")
    }

    let text = ""
    let structuredContent: RpcMutationReceipt | undefined
    let manifestNote: string | undefined
    let error: string | undefined
    let errorCode: number | undefined
    let canceled = false
    let uncertain = false
    let remoteCancelConfirmed = false
    let receivedTerminal = false

    for await (const frame of parseNdjsonStream<Record<string, unknown>>(response.body, { signal: opts.signal })) {
      const type = typeof frame.type === "string" ? frame.type : ""
      if (type === "heartbeat" || type === "open" || type === "done") {
        continue
      }
      if (type === "capabilities") {
        manifestNote = manifestWarning(frame.capabilities as Parameters<typeof manifestWarning>[0]) || manifestNote
        continue
      }
      if (type === "output") {
        const kind = typeof frame.kind === "string" ? frame.kind : ""
        const data = typeof frame.data === "string" ? frame.data : ""
        const seq = typeof frame.seq === "number" && Number.isFinite(frame.seq) && frame.seq > 0 ? frame.seq : undefined
        opts.onUpdate?.({ kind, data, seq })
        continue
      }
      if (type === "cancel") {
        if (frame.state === "remote_canceled") remoteCancelConfirmed = true
        continue
      }
      if (type === "result") {
        receivedTerminal = true
        text = readRpcResultText(frame.result)
        structuredContent = readVerifiedMutationReceipt(frame.result) || structuredContent
        continue
      }
      if (type === "error") {
        receivedTerminal = true
        error = typeof frame.error === "string" ? frame.error : "智能体执行失败"
        errorCode = typeof frame.code === "number" ? frame.code : undefined
        const dataObj = frame.data as { result?: unknown } | undefined
        if (dataObj?.result) {
          structuredContent = readVerifiedMutationReceipt(dataObj.result) || structuredContent
        }
        if (errorCode === GATEWAY_RPC_CANCELLED_CODE) canceled = true
        if (errorCode === GATEWAY_RPC_OUTCOME_UNKNOWN_CODE) uncertain = true
        continue
      }
    }

    if (remoteCancelConfirmed && error && !uncertain) {
      canceled = true
    }
    return { text, structuredContent, manifestWarning: manifestNote, error, errorCode, canceled, uncertain, receivedTerminal }
  }

  async function callAskRpc(
    args: Record<string, unknown>,
    opts: {
      requestId: string
      sessionIdOverride?: string
      persistOnDisconnect?: boolean
      signal?: AbortSignal
      onUpdate?: (update: { kind: string; data: string; seq?: number }) => void
    },
  ): Promise<RpcStreamResult> {
    const response = await consoleFetch("/api/rpc", {
      method: "POST",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        cluster: target.cluster,
        instance: target.instance,
        tool: TOOLS.prompt,
        arguments: { ...args, session_id: opts.sessionIdOverride ?? sessionId },
        requestId: opts.requestId,
        ...(opts.persistOnDisconnect ? { persistOnDisconnect: true } : {}),
      }),
      signal: opts.signal,
    })
    return consumeAskRpcStream(response, opts)
  }

  async function probeActiveTurn(): Promise<ActiveAttachProbe | null> {
    try {
      const statusRpc = await callAskRpc({ mode: "status" }, { requestId: randomRequestId("status") })
      if (statusRpc.error || !statusRpc.text) return null
      const data = JSON.parse(statusRpc.text) as {
        active?: unknown
        turn_id?: unknown
        execution_id?: unknown
        instruction?: unknown
        is_extension?: unknown
        buffer_truncated?: unknown
        has_output_events?: unknown
        latest_seq?: unknown
        started_at?: unknown
      }
      if (data?.active !== true || typeof data.turn_id !== "string" || !data.turn_id) {
        return null
      }
      return {
        request_id: data.turn_id,
        turn_id: data.turn_id,
        execution_id: typeof data.execution_id === "string" && data.execution_id ? data.execution_id : data.turn_id,
        instruction: typeof data.instruction === "string" ? data.instruction : "",
        is_extension: data.is_extension === true,
        buffer_truncated: data.buffer_truncated === true,
        has_output_events: data.has_output_events === true,
        latest_seq: typeof data.latest_seq === "number" && Number.isFinite(data.latest_seq) ? data.latest_seq : 0,
        started_at: typeof data.started_at === "number" ? data.started_at : undefined,
      }
    } catch {
      return null
    }
  }

  async function attachAgentTurn(
    params: { turnId?: string; afterSeq: number; skipReplay?: boolean },
    opts: {
      signal?: AbortSignal
      onUpdate?: (update: { kind: string; data: string; seq?: number }) => void
    },
  ): Promise<RpcStreamResult> {
    return callAskRpc(
      {
        mode: "attach",
        ...(params.turnId ? { turn_id: params.turnId } : {}),
        ...(params.afterSeq > 0 ? { after_seq: params.afterSeq } : {}),
        ...(params.skipReplay ? { skip_replay: true } : {}),
      },
      {
        requestId: randomRequestId("attach"),
        signal: opts.signal,
        onUpdate: opts.onUpdate,
      },
    )
  }

  async function cancelAgentTurn(turnId?: string): Promise<{ canceled: boolean; notActive: boolean }> {
    const res = await callAskRpc(
      {
        mode: "cancel",
        ...(turnId ? { turn_id: turnId } : {}),
      },
      { requestId: randomRequestId("cancel") },
    )
    if (res.error) {
      throw new Error(res.error)
    }
    try {
      const parsed = JSON.parse(res.text || "{}") as { canceled?: unknown; not_active?: unknown }
      return {
        canceled: parsed?.canceled === true,
        notActive: parsed?.not_active === true,
      }
    } catch {
      return { canceled: false, notActive: false }
    }
  }

  async function cancelAskRpc(cancelRequestId: string): Promise<void> {
    const response = await consoleFetch("/api/rpc", {
      method: "POST",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        cluster: target.cluster,
        instance: target.instance,
        arguments: { session_id: sessionId },
        cancelRequestId,
      }),
    })
    if (!response.ok && response.status !== 409) {
      let detail: { error?: string } | null = null
      try { detail = (await response.json()) as { error?: string } } catch { /* ignore */ }
      throw new Error(detail?.error || `停止请求失败 (${response.status})`)
    }
  }

  function createTurnEventPipeline(
    commandId: string,
    isExtension: boolean,
    emit: (event: AgentStreamEvent) => void,
    opts?: {
      onTurnAttached?: (meta: {
        turn_id?: string
        execution_id?: string
        latest_seq?: number
        buffer_truncated?: boolean
        is_extension?: boolean
      }) => void
    },
  ) {
    const translator = createAcpUpdateTranslator({
      namespace: "doagent",
      rejectReplay: true,
    })
    const scopeTurnEventId = (event: AgentStreamEvent): AgentStreamEvent => {
      if (
        (event.type === "text-start" ||
          event.type === "text-delta" ||
          event.type === "text-end" ||
          event.type === "reasoning-start" ||
          event.type === "reasoning-delta" ||
          event.type === "reasoning-end" ||
          event.type === "plan-update") &&
        "id" in event &&
        typeof event.id === "string" &&
        event.id.length > 0 &&
        !event.id.startsWith(`${commandId}:`)
      ) {
        return { ...event, id: `${commandId}:${event.id}` }
      }
      return event
    }
    let projectionError: string | undefined
    let assistantTextReceived = false
    let lastSeq = 0
    const onUpdate = (update: { kind: string; data: string; seq?: number }) => {
      if (projectionError) return
      if (update.kind === "turn_attached") {
        try {
          const meta = JSON.parse(update.data) as {
            turn_id?: string
            execution_id?: string
            latest_seq?: number
            buffer_truncated?: boolean
            is_extension?: boolean
          }
          opts?.onTurnAttached?.(meta)
        } catch {
          // Ignore optional metadata parse errors on turn_attached.
        }
        return
      }
      if (typeof update.seq === "number" && update.seq > 0) {
        if (update.seq <= lastSeq) {
          return
        }
        lastSeq = update.seq
      }
      if (update.kind === "error") {
        projectionError = update.data || "智能体执行失败"
        return
      }
      if (update.kind !== "acp_update") {
        projectionError = "Agent 返回了非结构化事件，协议不匹配"
        return
      }
      try {
        const parsed = JSON.parse(update.data) as AcpSessionUpdate
        const updateType = (parsed as { sessionUpdate?: string }).sessionUpdate
        if (!isExtension && (updateType === "doops_notice" || updateType === "system_notice")) {
          // Interactive chat must not expose internal Skill/tool progress or raw wait notices to end users.
          return
        }
        if (updateType === "agent_message" || updateType === "agent_message_chunk") {
          assistantTextReceived = true
        }
        const events = translator.translateUpdate(parsed)
        for (const event of events) {
          if (event.type === "text-delta" && event.delta.trim().length > 0) {
            assistantTextReceived = true
          }
          emit(scopeTurnEventId(event))
        }
      } catch (cause) {
        projectionError = cause instanceof Error ? cause.message : "ACP 事件无效"
      }
    }
    return {
      translator,
      onUpdate,
      getProjectionError: () => projectionError,
      hasAssistantText: () => assistantTextReceived,
      getLastSeq: () => lastSeq,
      advanceSeq: (seq: number) => {
        if (Number.isFinite(seq) && seq > lastSeq) {
          lastSeq = seq
        }
      },
    }
  }

  function settleTurnResult(params: {
    commandId: string
    isExtension: boolean
    rpcResult: RpcStreamResult
    projectionError?: string
    turnFinished: boolean
    assistantTextReceived: boolean
    allowResultWithoutTurnFinished?: boolean
    emit: (event: AgentStreamEvent) => void
  }): void {
    const {
      commandId,
      isExtension,
      rpcResult,
      projectionError,
      turnFinished,
      assistantTextReceived,
      allowResultWithoutTurnFinished = false,
      emit,
    } = params

    if (rpcResult.manifestWarning) {
      emitSystemNotice(emit, `${commandId}:manifest-warning`, rpcResult.manifestWarning)
    }
    if (isExtension && rpcResult.structuredContent) {
      const { summary: _summary, ...displayReport } = rpcResult.structuredContent
      emitSystemNotice(
        emit,
        `${commandId}:gateway-receipt`,
        `Gateway verified mutation receipt\n${JSON.stringify(displayReport, null, 2)}`,
      )
    }

    const failure = projectionError || rpcResult.error
    const canceled = rpcResult.canceled
    const admission = failure ? classifyAgentAdmission(failure) : null
    const uncertain =
      rpcResult.uncertain ||
      Boolean(admission?.needsMutationRecheck) ||
      Boolean(rpcResult.structuredContent && rpcResult.structuredContent.outcome === "unknown")

    if (canceled && !uncertain) {
      emit({ type: "run-cancelled", status: isExtension ? "completed" : "idle" })
      return
    }
    if (
      failure &&
      !shouldTreatCompletedAskToolFailureAsSuccess({
        failure,
        isExtension,
        turnFinished,
        assistantTextReceived,
        uncertain,
        canceled,
      })
    ) {
      emit({
        type: "run-error",
        message: failure,
        uncertain,
        status: isExtension || uncertain ? "failed" : "idle",
      })
      return
    }
    if (!turnFinished) {
      if (allowResultWithoutTurnFinished && !uncertain && rpcResult.text.trim()) {
        if (!assistantTextReceived) {
          const msgId = `${commandId}:recovered-reply`
          emit({ type: "text-start", id: msgId, role: "assistant" })
          emit({ type: "text-delta", id: msgId, delta: rpcResult.text })
          emit({ type: "text-end", id: msgId })
        }
        emit({ type: "run-finish", status: isExtension ? "completed" : "idle" })
        return
      }
      emit({
        type: "run-error",
        message: "缺少 DoAgent turn_finished 终态，执行结果未确认",
        uncertain: true,
        status: "failed",
      })
      return
    }
    emit({ type: "run-finish", status: isExtension ? "completed" : "idle" })
  }

  async function recoverFinishedTurnFromHistory(params: {
    commandId: string
    instruction: string
    alreadyHasAssistantText: boolean
    confirmedPreviouslyActive: boolean
    fallbackError?: string
    emit: (event: AgentStreamEvent) => void
  }): Promise<void> {
    const trimmedInstr = params.instruction.trim()
    let foundMatchingAssistant = false
    try {
      const histRpc = await callAskRpc({ mode: "history" }, { requestId: randomRequestId("hist") })
      if (!histRpc.error && histRpc.text) {
        const parsed = JSON.parse(histRpc.text) as { messages?: AcpHistoryMessageLike[] }
        if (Array.isArray(parsed?.messages)) {
          const projected = projectAcpHistoryMessages(parsed.messages, {
            namespace: "doagent",
            fallbackTimestamp: new Date().toISOString(),
          })
          let lastUserIdx = -1
          for (let i = projected.length - 1; i >= 0; i -= 1) {
            const item = projected[i]
            if (item.kind === "message" && item.role === "user") {
              lastUserIdx = i
              break
            }
          }
          const lastUserItem = lastUserIdx >= 0 ? projected[lastUserIdx] : null
          const lastUserText = lastUserItem && lastUserItem.kind === "message" ? lastUserItem.text.trim() : ""
          const userMatches =
            !trimmedInstr ||
            !lastUserText ||
            lastUserText === trimmedInstr ||
            trimmedInstr.endsWith(lastUserText) ||
            lastUserText.endsWith(trimmedInstr)
          if (userMatches) {
            const trailingAssistant = projected
              .slice(lastUserIdx + 1)
              .filter((item): item is Extract<AgentTimelineItem, { kind: "message" }> =>
                item.kind === "message" && item.role === "assistant" && item.text.trim().length > 0,
              )
              .at(-1)
            if (trailingAssistant) {
              foundMatchingAssistant = true
              if (!params.alreadyHasAssistantText) {
                const msgId = `${params.commandId}:recovered-history`
                params.emit({ type: "text-start", id: msgId, role: "assistant" })
                params.emit({ type: "text-delta", id: msgId, delta: trailingAssistant.text })
                params.emit({ type: "text-end", id: msgId })
              }
            }
          }
        }
      }
    } catch {
      // Best-effort recovery when the turn finished before attach.
    }
    if (foundMatchingAssistant || params.alreadyHasAssistantText || params.confirmedPreviouslyActive) {
      params.emit({ type: "run-finish", status: "idle" })
      return
    }
    params.emit({
      type: "run-error",
      message: params.fallbackError || "与 Agent 连接中断，后台任务状态已失效，请检查历史记录或重试",
      uncertain: true,
      status: "failed",
    })
  }

  async function streamWithAutoReconnect(params: {
    commandId: string
    isExtension: boolean
    instruction: string
    signal: AbortSignal
    emit: (event: AgentStreamEvent) => void
    initialRequestId: string
    initialTurnId?: string
    initialSkipReplay?: boolean
    initialConfirmedStarted?: boolean
    startStream: (onUpdate: (update: { kind: string; data: string; seq?: number }) => void) => Promise<RpcStreamResult>
  }): Promise<void> {
    const control: ActiveTurnControl = {
      requestId: params.initialRequestId,
      turnId: params.initialTurnId,
      cancelRequested: false,
      isReconnecting: false,
    }
    activeTurns.set(params.commandId, control)

    let currentSkipReplay = Boolean(params.initialSkipReplay)
    let allowResultWithoutTurnFinished = Boolean(params.initialSkipReplay)
    let confirmedStarted = Boolean(params.initialConfirmedStarted)
    let replayedUndeliveredAsk = false
    let rpcResult: RpcStreamResult | undefined
    let thrownError: string | undefined
    let lastDisconnectError: string | undefined

    const pipeline = createTurnEventPipeline(params.commandId, params.isExtension, params.emit, {
      onTurnAttached: (meta) => {
        confirmedStarted = true
        if (typeof meta.turn_id === "string" && meta.turn_id) {
          control.turnId = meta.turn_id
        }
        if (currentSkipReplay && typeof meta.latest_seq === "number" && meta.latest_seq > 0) {
          pipeline.advanceSeq(meta.latest_seq)
          allowResultWithoutTurnFinished = true
        }
      },
    })
    const onUpdate = (update: { kind: string; data: string; seq?: number }) => {
      if (typeof update.seq === "number" && update.seq > 0) {
        confirmedStarted = true
      }
      pipeline.onUpdate(update)
    }

    try {
      try {
        rpcResult = await params.startStream(onUpdate)
      } catch (cause) {
        thrownError = cause instanceof Error ? cause.message : "智能体执行失败"
      }

      let retryAttempt = 0
      while (supportsAgentLiveTurn && !control.cancelRequested) {
        const recoverable = isRecoverableStreamDisconnect({
          aborted: params.signal.aborted,
          canceled: Boolean(rpcResult?.canceled),
          turnFinished: pipeline.translator.getTurnState().finished,
          receivedTerminal: rpcResult?.receivedTerminal,
          projectionError: pipeline.getProjectionError(),
          rpcError: rpcResult?.error,
          rpcErrorCode: rpcResult?.errorCode,
          thrownError,
        })
        if (!recoverable || retryAttempt >= reconnectDelaysMs.length) {
          break
        }
        lastDisconnectError = thrownError || rpcResult?.error || lastDisconnectError
        const delayMs = reconnectDelaysMs[retryAttempt]
        const sleepController = new AbortController()
        const onOuterAbort = () => sleepController.abort()
        params.signal.addEventListener("abort", onOuterAbort, { once: true })
        control.isReconnecting = true
        control.wakeReconnect = () => sleepController.abort()
        let waited = false
        try {
          waited = await waitAbortable(delayMs, sleepController.signal)
        } finally {
          control.isReconnecting = false
          control.wakeReconnect = undefined
          params.signal.removeEventListener("abort", onOuterAbort)
        }
        if (!waited || params.signal.aborted || control.cancelRequested) {
          break
        }

        const seqBeforeReconnect = pipeline.getLastSeq()
        currentSkipReplay = false
        rpcResult = undefined
        thrownError = undefined
        try {
          rpcResult = await attachAgentTurn(
            {
              turnId: control.turnId || control.requestId,
              afterSeq: seqBeforeReconnect,
              skipReplay: false,
            },
            {
              signal: params.signal,
              onUpdate,
            },
          )
        } catch (cause) {
          thrownError = cause instanceof Error ? cause.message : "重连后台会话流失败"
        }

        if (pipeline.getLastSeq() > seqBeforeReconnect) {
          retryAttempt = 0
        } else if (
          rpcResult &&
          !rpcResult.error &&
          isAttachNotActiveResult(rpcResult.text) &&
          !confirmedStarted &&
          !params.isExtension &&
          !replayedUndeliveredAsk
        ) {
          // Gateway + Agent are both back online and Agent confirmed this ask turn
          // was never received before the transient 502/503/504 disconnect: safely
          // re-dispatch the original prompt once instead of surfacing a false error.
          replayedUndeliveredAsk = true
          rpcResult = undefined
          thrownError = undefined
          try {
            rpcResult = await params.startStream(onUpdate)
          } catch (cause) {
            thrownError = cause instanceof Error ? cause.message : "智能体执行失败"
          }
          retryAttempt = pipeline.getLastSeq() > seqBeforeReconnect ? 0 : retryAttempt + 1
        } else {
          retryAttempt += 1
        }
      }
    } finally {
      activeTurns.delete(params.commandId)
    }

    if (control.cancelRequested && !rpcResult?.canceled && !pipeline.translator.getTurnState().finished) {
      if (params.isExtension) {
        params.emit({
          type: "run-error",
          message: "停止请求已发送，但未收到远端终态确认，请核对集群实际状态",
          uncertain: true,
          status: "failed",
        })
      } else {
        params.emit({ type: "run-cancelled", status: "idle" })
      }
      return
    }

    if (rpcResult && !rpcResult.error && isAttachNotActiveResult(rpcResult.text)) {
      if (params.isExtension) {
        params.emit({
          type: "run-error",
          message: "后台发布任务状态已失效，无法确认最终回执，请核对集群实际状态，不要直接重放原任务",
          uncertain: true,
          status: "failed",
        })
        return
      }
      if (!confirmedStarted) {
        const message = lastDisconnectError || "智能体连接中断，请求未能送达目标 Agent"
        const admission = classifyAgentAdmission(message)
        const uncertain = admission.needsMutationRecheck || admission.kind === "other"
        params.emit({
          type: "run-error",
          message,
          uncertain,
          status: uncertain ? "failed" : "idle",
        })
        return
      }
      await recoverFinishedTurnFromHistory({
        commandId: params.commandId,
        instruction: params.instruction,
        alreadyHasAssistantText: pipeline.hasAssistantText(),
        confirmedPreviouslyActive: Boolean(params.initialConfirmedStarted),
        fallbackError: lastDisconnectError,
        emit: params.emit,
      })
      return
    }

    if (!rpcResult) {
      const message = thrownError || lastDisconnectError || "智能体执行失败"
      const admission = classifyAgentAdmission(message)
      const uncertain = admission.needsMutationRecheck || admission.kind === "other"
      params.emit({
        type: "run-error",
        message,
        uncertain,
        status: params.isExtension || uncertain ? "failed" : "idle",
      })
      return
    }

    settleTurnResult({
      commandId: params.commandId,
      isExtension: params.isExtension,
      rpcResult,
      projectionError: pipeline.getProjectionError(),
      turnFinished: pipeline.translator.getTurnState().finished,
      assistantTextReceived: pipeline.hasAssistantText(),
      allowResultWithoutTurnFinished,
      emit: params.emit,
    })
  }

  async function runTurn(
    commandId: string,
    args: Record<string, unknown>,
    isExtension: boolean,
    signal: AbortSignal,
    emit: (event: AgentStreamEvent) => void,
  ): Promise<void> {
    const requestId = randomRequestId("ask")
    const instruction = typeof args.instruction === "string" ? args.instruction : ""
    await streamWithAutoReconnect({
      commandId,
      isExtension,
      instruction,
      signal,
      emit,
      initialRequestId: requestId,
      initialTurnId: supportsAgentLiveTurn ? requestId : undefined,
      startStream: (onUpdate) =>
        callAskRpc(
          { ...args, event_format: "acp" },
          {
            requestId,
            persistOnDisconnect: supportsAgentLiveTurn,
            signal,
            onUpdate,
          },
        ),
    })
  }

  async function attachTurn(
    commandId: string,
    probe: ActiveAttachProbe,
    signal: AbortSignal,
    emit: (event: AgentStreamEvent) => void,
  ): Promise<void> {
    const turnId = probe.turn_id || probe.request_id
    await streamWithAutoReconnect({
      commandId,
      isExtension: probe.is_extension,
      instruction: probe.instruction,
      signal,
      emit,
      initialRequestId: turnId,
      initialTurnId: turnId,
      initialSkipReplay: Boolean(probe.skipReplay),
      initialConfirmedStarted: true,
      startStream: (onUpdate) =>
        attachAgentTurn(
          {
            turnId,
            afterSeq: 0,
            skipReplay: Boolean(probe.skipReplay),
          },
          {
            signal,
            onUpdate,
          },
        ),
    })
  }

  return {
    consumePendingAttach(): ActiveAttachProbe | null {
      const next = pendingAttach
      pendingAttach = null
      return next
    },

    async loadHistory(): Promise<SimpleAgentSessionSeed> {
      let metaRpc: RpcStreamResult | undefined
      let metaErr: unknown
      const metaMaxRetries = Math.min(4, reconnectDelaysMs.length)
      for (let attempt = 0; attempt <= metaMaxRetries; attempt += 1) {
        metaRpc = undefined
        metaErr = undefined
        try {
          metaRpc = await callAskRpc(
            { mode: "metadata" },
            {
              requestId: randomRequestId("meta"),
              sessionIdOverride: metadataSessionId(sessionId),
            },
          )
        } catch (cause) {
          metaErr = cause
        }
        const transient = isRecoverableStreamDisconnect({
          aborted: false,
          canceled: false,
          turnFinished: false,
          receivedTerminal: metaRpc?.receivedTerminal,
          rpcError: metaRpc?.error,
          rpcErrorCode: metaRpc?.errorCode,
          thrownError: metaErr instanceof Error ? metaErr.message : metaErr ? String(metaErr) : undefined,
        })
        if (!transient || attempt >= metaMaxRetries) {
          break
        }
        await new Promise((resolve) => setTimeout(resolve, reconnectDelaysMs[attempt]))
      }
      if (metaErr) {
        throw metaErr instanceof Error ? metaErr : new Error(String(metaErr))
      }
      if (!metaRpc || metaRpc.error) {
        throw new Error(metaRpc?.error || "获取智能体元信息失败")
      }
      let metadata: Record<string, unknown>
      try {
        metadata = JSON.parse(metaRpc.text) as Record<string, unknown>
      } catch {
        throw new Error("DoAgent metadata 不是合法 JSON")
      }
      const model = resolveMetadataModel(metadata)
      defaultModel = model
      availableModels = resolveMetadataModels(metadata, model)
      if (!selectedModel || !availableModels.includes(selectedModel)) {
        selectedModel = model
      }
      const canSwitchModel = !readOnly && availableModels.length > 1
      supportsAgentLiveTurn = metadata.live_turn_schema === AGENT_LIVE_TURN_SCHEMA
      const activeProbe = !readOnly && supportsAgentLiveTurn ? await probeActiveTurn() : null

      let items: ReturnType<typeof projectAcpHistoryMessages> = []
      if (metadata.history_schema === AGENT_HISTORY_SCHEMA) {
        try {
          const histRpc = await callAskRpc({ mode: "history" }, { requestId: randomRequestId("hist") })
          if (!histRpc.error && histRpc.text) {
            const parsed = JSON.parse(histRpc.text) as {
              schema?: string
              history_schema?: string
              messages?: AcpHistoryMessageLike[]
              truncated?: boolean
            }
            if (Array.isArray(parsed?.messages)) {
              items = projectAcpHistoryMessages(parsed.messages, {
                namespace: "doagent",
                truncated: Boolean(parsed.truncated),
                truncatedNotice: "更早的对话历史已在 Agent 侧截断，仅展示最近消息。",
                fallbackTimestamp: new Date().toISOString(),
              })
            }
          }
        } catch {
          // 历史读取失败不阻断打开会话，允许用户继续正常发消息
        }
      }

      if (activeProbe) {
        const reconciled = reconcileHistoryForAttach(items, activeProbe)
        items = reconciled.items
        pendingAttach = { ...activeProbe, skipReplay: reconciled.skipReplay }
      } else {
        pendingAttach = null
      }

      return {
        title: "AI 运维助手",
        agentLabel: "AI 运维助手",
        status: "idle",
        interactionMode: "acp",
        items,
        configuration: [
          {
            id: "model",
            label: "模型",
            value: selectedModel,
            options: availableModels.map((candidate) => ({ value: candidate, label: candidate })),
            readOnly: !canSwitchModel,
          },
        ],
        capabilities: {
          sendMessage: !readOnly,
          queueMessage: !readOnly,
          interrupt: !readOnly,
          resolvePermission: false,
          updateConfiguration: canSwitchModel,
          terminal: false,
          executeToolAction: false,
          extensions: readOnly ? [] : [APPLY_EXTENSION],
        },
      }
    },

    async updateConfiguration(_sessionId: string, patch: Record<string, unknown>): Promise<void> {
      if (readOnly) {
        throw new Error("原发布回执只读，无法切换模型")
      }
      if (!("model" in patch)) return
      const nextModel = typeof patch.model === "string" ? patch.model.trim() : ""
      if (!nextModel || !availableModels.includes(nextModel)) {
        throw new Error("所选模型不在当前目标可用模型列表中")
      }
      selectedModel = nextModel
    },

    async send(params: SimpleAgentSendParams): Promise<void> {
      if (readOnly) {
        throw new Error("原发布回执只读，请返回当前发布会话提交")
      }
      const text = params.input.text || ""
      if (text.length > MAX_PROMPT_CHARS) {
        throw new Error("对话文本不能超过 64 KiB")
      }
      const refs = params.input.attachments ?? []
      if (!text.trim() && refs.length === 0) {
        throw new Error("需要文本或附件")
      }
      if (refs.length > MAX_PENDING_ATTACHMENTS) {
        throw new Error("一次最多上传 4 个附件")
      }
      const attachments: Array<{ filename: string; media_type: string; base64_data: string }> = []
      const consumedAttachmentIds: string[] = []
      for (const ref of refs) {
        const staged = stagedAttachments.get(ref.id)
        if (!staged) {
          throw new Error("附件不存在或已过期，请重新上传")
        }
        consumedAttachmentIds.push(ref.id)
        attachments.push({
          filename: staged.filename,
          media_type: staged.mediaType,
          base64_data: staged.base64,
        })
      }
      for (const id of consumedAttachmentIds) {
        stagedAttachments.delete(id)
      }
      const instruction = params.input.promptContext
        ? `${params.input.promptContext}\n\n${text}`.trim()
        : text
      if (
        options.onControlPlanePlan &&
        attachments.length === 0 &&
        !params.input.promptContext &&
        !options.shouldBypassControlPlane?.(text) &&
        shouldRoutePromptToControlPlaneAI(text)
      ) {
        try {
          const planResp = await requestControlPlaneAIPlan(text, {
            source: "ai_assistant",
            cluster: target.cluster,
            instance: target.instance,
            extracted_urls: extractFindingUrls(text),
          })
          if (planResp.plans.length > 0 || extractFindingUrls(text).length > 0 || planResp.explanation) {
            options.onControlPlanePlan({ sessionId, message: text, result: planResp })
            const msgId = `${params.commandId}:control-plane-plan`
            params.emit({ type: "text-start", id: msgId, role: "assistant" })
            params.emit({ type: "text-delta", id: msgId, delta: formatControlPlanePlanReply(planResp) })
            params.emit({ type: "text-end", id: msgId })
            params.emit({ type: "run-finish", status: "idle" })
            return
          }
        } catch (cause) {
          const message = cause instanceof Error ? cause.message : "生成控制面资产变更计划失败"
          params.emit({
            type: "run-error",
            message,
            uncertain: false,
            status: "idle",
          })
          return
        }
      }
      await runTurn(
        params.commandId,
        {
          instruction,
          ...(selectedModel && selectedModel !== defaultModel ? { model: selectedModel } : {}),
          ...(attachments.length > 0 ? { attachments } : {}),
        },
        false,
        params.signal,
        params.emit,
      )
    },

    async executeExtension(params: SimpleAgentExtensionParams): Promise<void> {
      if (readOnly) {
        throw new Error("原发布回执只读，请返回当前发布会话提交")
      }
      if (
        params.command.namespace === DOOPS_ATTACH_EXTENSION.namespace &&
        params.command.semanticType === DOOPS_ATTACH_EXTENSION.semanticType &&
        params.command.schemaVersion === DOOPS_ATTACH_EXTENSION.schemaVersion
      ) {
        const probe = params.command.payload as ActiveAttachProbe | undefined
        if (!probe || typeof probe !== "object" || typeof probe.request_id !== "string" || !probe.request_id) {
          throw new Error("缺少恢复会话所需的请求标识")
        }
        await attachTurn(params.commandId, probe, params.signal, params.emit)
        return
      }
      if (
        params.command.namespace !== APPLY_EXTENSION.namespace ||
        params.command.semanticType !== APPLY_EXTENSION.semanticType ||
        params.command.schemaVersion !== APPLY_EXTENSION.schemaVersion
      ) {
        throw new Error("不支持的扩展命令")
      }
      const payload = params.command.payload as { input?: DeploymentInput } | undefined
      if (!payload || typeof payload !== "object" || !payload.input) {
        throw new Error("缺少发布表单输入")
      }
      const args = deploymentRequest(target, payload.input)
      await runTurn(params.commandId, args, true, params.signal, params.emit)
    },

    async interrupt(params: SimpleAgentInterruptParams): Promise<void> {
      if (readOnly) {
        throw new Error("原发布回执只读，请返回当前发布会话提交")
      }
      const control = activeTurns.get(params.activeCommandId)
      if (!control) {
        params.abortLocal()
        return
      }
      control.cancelRequested = true
      if (supportsAgentLiveTurn) {
        const result = await cancelAgentTurn(control.turnId || control.requestId)
        if (result.notActive || control.isReconnecting) {
          control.wakeReconnect?.()
          if (result.notActive) {
            params.abortLocal()
          }
        }
        await params.waitForActiveRun()
        return
      }
      await cancelAskRpc(control.requestId)
      await params.waitForActiveRun()
    },

    uploadAttachment: readOnly
      ? undefined
      : async (_sessionId: string, file: File): Promise<AgentAttachmentReference> => {
          if (file.size === 0) throw new Error("附件不能为空")
          if (file.size > MAX_AGENT_ATTACHMENT_BYTES) throw new Error("附件超过 25 MiB 限制")
          let totalBytes = 0
          for (const item of stagedAttachments.values()) totalBytes += item.bytes
          if (stagedAttachments.size >= MAX_PENDING_ATTACHMENTS || totalBytes + file.size > MAX_PENDING_BYTES) {
            throw new Error("当前会话最多保留 4 个待发送附件或 40 MiB")
          }
          const bytes = new Uint8Array(await file.arrayBuffer())
          const id = `att_${randomRequestId("f")}`
          const name = safeFilename(file.name)
          const mediaType = file.type || "application/octet-stream"
          stagedAttachments.set(id, {
            id,
            filename: name,
            mediaType,
            bytes: bytes.byteLength,
            base64: toBase64(bytes),
          })
          return { id, name, mediaType, bytes: bytes.byteLength }
        },
  }
}

function createDemoDoopsAcpTransport(sessionId: string, readOnly = false): SimpleAgentTransport {
  const demoModel = "demo/doops-preview"
  let activeAbort: AbortController | null = null

  async function waitMs(ms: number, signal: AbortSignal) {
    await new Promise<void>((resolve, reject) => {
      const timer = setTimeout(resolve, ms)
      const onAbort = () => {
        clearTimeout(timer)
        reject(new Error("演示任务已停止"))
      }
      if (signal.aborted) {
        onAbort()
        return
      }
      signal.addEventListener("abort", onAbort, { once: true })
    })
  }

  return {
    async loadHistory(): Promise<SimpleAgentSessionSeed> {
      return {
        title: "AI 运维助手",
        agentLabel: "AI 运维助手",
        status: "idle",
        interactionMode: "acp",
        items: [],
        configuration: [
          {
            id: "model",
            label: "模型",
            value: demoModel,
            options: [{ value: demoModel, label: demoModel }],
            readOnly: true,
          },
        ],
        capabilities: {
          sendMessage: !readOnly,
          queueMessage: !readOnly,
          interrupt: !readOnly,
          resolvePermission: false,
          updateConfiguration: false,
          terminal: false,
          executeToolAction: false,
          extensions: readOnly ? [] : [APPLY_EXTENSION],
        },
      }
    },

    async send(params: SimpleAgentSendParams): Promise<void> {
      if (readOnly) throw new Error("原发布回执只读，请返回当前发布会话提交")
      const controller = new AbortController()
      activeAbort = controller
      const onOuterAbort = () => controller.abort()
      params.signal.addEventListener("abort", onOuterAbort, { once: true })
      try {
        await waitMs(120, controller.signal)
        const id = `${params.commandId}:msg`
        params.emit({ type: "text-start", id, role: "assistant" })
        params.emit({
          type: "text-delta",
          id,
          delta: `演示模式回复（${sessionId}）：已收到「${params.input.text}」。`,
        })
        params.emit({ type: "text-end", id })
        params.emit({ type: "run-finish", status: "idle" })
      } catch {
        params.emit({ type: "run-cancelled", status: "idle" })
      } finally {
        params.signal.removeEventListener("abort", onOuterAbort)
        if (activeAbort === controller) activeAbort = null
      }
    },

    async executeExtension(params: SimpleAgentExtensionParams): Promise<void> {
      if (readOnly) throw new Error("原发布回执只读，请返回当前发布会话提交")
      const controller = new AbortController()
      activeAbort = controller
      try {
        await waitMs(120, controller.signal)
        const id = `${params.commandId}:apply`
        params.emit({ type: "text-start", id, role: "assistant" })
        params.emit({ type: "text-delta", id, delta: "演示模式 Helm release 已完成部署验证。" })
        params.emit({ type: "text-end", id })
        params.emit({ type: "run-finish", status: "completed" })
      } catch {
        params.emit({ type: "run-cancelled", status: "completed" })
      } finally {
        if (activeAbort === controller) activeAbort = null
      }
    },

    async interrupt(params: SimpleAgentInterruptParams): Promise<void> {
      if (readOnly) throw new Error("原发布回执只读，请返回当前发布会话提交")
      activeAbort?.abort()
      params.abortLocal()
      await params.waitForActiveRun()
    },
  }
}
