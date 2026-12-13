"use client"

import {
  createAcpUpdateTranslator,
  parseNdjsonStream,
  projectAcpHistoryMessages,
  type AcpHistoryMessageLike,
  type AcpSessionUpdate,
  type AgentAttachmentReference,
  type AgentStreamEvent,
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
export const MAX_AGENT_ATTACHMENT_BYTES = 25 * 1024 * 1024
const MAX_PENDING_ATTACHMENTS = 4
const MAX_PENDING_BYTES = 100 * 1024 * 1024
const MAX_PROMPT_CHARS = 64_000
const GATEWAY_RPC_CANCELLED_CODE = -32007
const GATEWAY_RPC_OUTCOME_UNKNOWN_CODE = -32008
const APPLY_EXTENSION = {
  namespace: "doops.operations",
  semanticType: "apply",
  schemaVersion: "1",
  actions: ["session.apply"],
} as const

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
  const raw = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID().replaceAll("-", "")
    : `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
  return `${prefix}-${raw.slice(0, 24)}`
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
  onControlPlanePlan?: (payload: ControlPlanePlanCallbackPayload) => void
  shouldBypassControlPlane?: (text: string) => boolean
}): SimpleAgentTransport {
  if (options.session.demo) {
    return createDemoDoopsAcpTransport(options.sessionId, options.readOnly)
  }

  const { target, sessionId, readOnly = false } = options
  const stagedAttachments = new Map<string, StagedAttachment>()
  const activeRequestIds = new Map<string, string>()

  async function callAskRpc(
    args: Record<string, unknown>,
    opts: {
      requestId: string
      signal?: AbortSignal
      onUpdate?: (update: { kind: string; data: string }) => void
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
        arguments: { ...args, session_id: sessionId },
        requestId: opts.requestId,
      }),
      signal: opts.signal,
    })

    if (!response.ok) {
      let detail: { error?: string } | null = null
      try { detail = (await response.json()) as { error?: string } } catch { /* ignore */ }
      throw new Error(detail?.error || `智能体请求失败 (${response.status})`)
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

    for await (const frame of parseNdjsonStream<Record<string, unknown>>(response.body, { signal: opts.signal })) {
      const type = typeof frame.type === "string" ? frame.type : ""
      if (type === "capabilities") {
        manifestNote = manifestWarning(frame.capabilities as Parameters<typeof manifestWarning>[0]) || manifestNote
        continue
      }
      if (type === "output") {
        const kind = typeof frame.kind === "string" ? frame.kind : ""
        const data = typeof frame.data === "string" ? frame.data : ""
        opts.onUpdate?.({ kind, data })
        continue
      }
      if (type === "cancel") {
        if (frame.state === "remote_canceled") remoteCancelConfirmed = true
        continue
      }
      if (type === "result") {
        text = readRpcResultText(frame.result)
        structuredContent = readVerifiedMutationReceipt(frame.result) || structuredContent
        continue
      }
      if (type === "error") {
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
    return { text, structuredContent, manifestWarning: manifestNote, error, errorCode, canceled, uncertain }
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

  async function runTurn(
    commandId: string,
    args: Record<string, unknown>,
    isExtension: boolean,
    signal: AbortSignal,
    emit: (event: AgentStreamEvent) => void,
  ): Promise<void> {
    const requestId = randomRequestId("ask")
    activeRequestIds.set(commandId, requestId)
    const translator = createAcpUpdateTranslator({
      namespace: "doagent",
      rejectReplay: true,
    })

    let projectionError: string | undefined
    let assistantTextReceived = false
    let rpcResult: RpcStreamResult | undefined
    try {
      rpcResult = await callAskRpc(
        { ...args, event_format: "acp" },
        {
          requestId,
          signal,
          onUpdate: (update) => {
            if (projectionError) return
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
                emit(event)
              }
            } catch (cause) {
              projectionError = cause instanceof Error ? cause.message : "ACP 事件无效"
            }
          },
        },
      )
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : "智能体执行失败"
      const admission = classifyAgentAdmission(message)
      const uncertain = admission.needsMutationRecheck || admission.kind === "other"
      emit({
        type: "run-error",
        message,
        uncertain,
        status: isExtension || uncertain ? "failed" : "idle",
      })
      return
    } finally {
      activeRequestIds.delete(commandId)
    }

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
    const turnFinished = translator.getTurnState().finished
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

  return {
    async loadHistory(): Promise<SimpleAgentSessionSeed> {
      const metaRpc = await callAskRpc({ mode: "metadata" }, { requestId: randomRequestId("meta") })
      if (metaRpc.error) {
        throw new Error(metaRpc.error)
      }
      let metadata: Record<string, unknown>
      try {
        metadata = JSON.parse(metaRpc.text) as Record<string, unknown>
      } catch {
        throw new Error("DoAgent metadata 不是合法 JSON")
      }
      const model = resolveMetadataModel(metadata)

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
            value: model,
            options: [{ value: model, label: model }],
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
      const attachments: Array<{ filename: string; media_type: string; content_base64: string }> = []
      for (const ref of refs) {
        const staged = stagedAttachments.get(ref.id)
        if (!staged) {
          throw new Error("附件不存在或已过期，请重新上传")
        }
        stagedAttachments.delete(ref.id)
        attachments.push({
          filename: staged.filename,
          media_type: staged.mediaType,
          content_base64: staged.base64,
        })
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
      const requestId = activeRequestIds.get(params.activeCommandId)
      if (!requestId) {
        params.abortLocal()
        return
      }
      await cancelAskRpc(requestId)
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
            throw new Error("当前会话最多保留 4 个待发送附件或 100 MiB")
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
