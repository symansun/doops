import { createHash, randomUUID } from "node:crypto"
import { create } from "@bufbuild/protobuf"
import { AgentWorkbenchSessionSource, type AgentWorkbenchEventInput } from "@agent-cloud/agent-ui/server"
import {
  CommandReceiptSchema, CommandReceiptState, ContentBlockSchema, MessageRole, SessionSnapshotSchema,
  SessionStatus, TimelineItemStatus, TimelineItemContentSchema, AgentEventSchema, type CommandEnvelope, type CommandReceipt,
} from "@agent-cloud/agent-ui/protocol"
import { classifyAgentAdmission } from "../agent-error"
import { deploymentRequest, type DeploymentInput } from "../deployment"
import { consumeAgentAttachment } from "./agent-attachments"
import { AgentGatewayError, agentGatewayCall, type AgentGatewayContext, type AgentGatewayPublicReceipt } from "./agent-gateway-rpc"
import { DoopsAgentEventProjection } from "./agent-event-projection"
import {
  AGENT_HISTORY_SCHEMA,
  parseAgentSessionsList,
  projectAgentHistoryToSnapshotItems,
  type AgentHistorySession,
} from "./agent-history-projection"

type ActiveOperation = { command: CommandEnvelope; controller: AbortController; done: Promise<void>; uncertain: boolean }
type HostedSession = {
  source: AgentWorkbenchSessionSource
  touchedAt: number
  subscribers: number
  active?: ActiveOperation
  uncertainCommandIds: Set<string>
}
const sessions = new Map<string, HostedSession>()

// Authoritative session status after a hosted command settles:
// - Interactive multi-turn chat (sendPrompt) must return to IDLE once a turn settles
//   (on success, clean user cancel, or recoverable/known failure) so @agent-cloud/agent-ui's
//   task queue can auto-drain follow-up prompts and keep the send-now arrow enabled. Only an
//   uncertain remote failure stays FAILED (fail-closed: never auto-drain into unconfirmed state).
// - One-shot release extensions (doops.operations:apply) settle to COMPLETED or FAILED so
//   deploymentOutcome distinguishes a finished release from an unsubmitted idle form.
export function resolveSettledSessionStatus(input: {
  commandCase: CommandEnvelope["command"]["case"]
  failed: boolean
  canceledCleanly: boolean
  uncertain: boolean
}): SessionStatus {
  if (input.commandCase === "extension") {
    return input.failed && !input.canceledCleanly ? SessionStatus.FAILED : SessionStatus.COMPLETED
  }
  if (input.failed && input.uncertain) {
    return SessionStatus.FAILED
  }
  return SessionStatus.IDLE
}
const gatewayBusy = /^(?:target busy|target queue (?:full|timeout)|session has an active operation)/

// Only a real busy answer proves the hosted operation is still running. A refused admission
// (doagent_prompt_queued and friends) creates no turn, so the page must never reattach to it as if
// it were an active operation.
function gatewayBusyAnswer(message: string): boolean {
  return gatewayBusy.test(message) && classifyAgentAdmission(message).kind === "other"
}

export async function authorizedAgentSession(context: AgentGatewayContext, signal: AbortSignal): Promise<HostedSession> {
  const key = createHash("sha256").update(JSON.stringify([context.gateway, context.token, context.cluster, context.instance, context.sessionId])).digest("hex")
  let raw: string
  try { raw = (await agentGatewayCall(context, { mode: "metadata" }, signal)).text } catch (error) {
    // The metadata read is an ask on this session, so the Gateway answers "busy" while this session's release runs.
    // That answer already proves the token and grant; reattach the caller to the release it hosts here. Only a
    // running command counts: once it ends, a busy answer comes from other work on the session (a write, a push)
    // and the cached snapshot would skip the protocol and model checks below.
    const hosted = sessions.get(key)
    if (hosted?.active && error instanceof AgentGatewayError && gatewayBusyAnswer(error.message)) {
      hosted.touchedAt = Date.now()
      return hosted
    }
    if (error instanceof AgentGatewayError && error.status === 502 && error.message === "credential_operation_failed") {
      // Older gateways also use this category for unclassified prompt errors.
      throw new AgentGatewayError("无法读取 AI 会话状态。请在「目标运维 → 审计记录」查看该目标的请求记录，再重新检查连接。", error.status, error.outcome)
    }
    throw error
  }
  let metadata: Record<string, unknown>
  try { metadata = JSON.parse(raw) } catch { throw new AgentGatewayError("DoAgent metadata 不是合法 JSON") }
  if (!metadata || typeof metadata !== "object" || Array.isArray(metadata)) throw new AgentGatewayError("DoAgent metadata 无效")
  if (metadata.event_schema !== "doops.sh/acp-events/v1" || !Array.isArray(metadata.event_formats) || !metadata.event_formats.includes("acp")) {
    throw new AgentGatewayError("目标 Agent 不支持结构化 ACP 事件协议，必须升级 Agent", 412)
  }
  // v0.3.19 can qualify ACP's startup sentinel as <provider>/unconfigured
  // even after modelProvider delivery. Its models list is read from live settings.
  if (metadata.status === "connected" && typeof metadata.provider === "string" && metadata.provider &&
      metadata.model === metadata.provider + "/unconfigured" &&
      (metadata.metadata as { model?: unknown } | null)?.model === "unconfigured") {
    const channels = metadata.channel_status as Record<string, { status?: string }> | undefined
    const ready = ["settings", "api_key", "acp"].every(name => channels?.[name]?.status === "ok")
    const [candidate] = Array.isArray(metadata.models) && metadata.models.length === 1 ? metadata.models : []
    if (!ready || typeof candidate !== "string" || !candidate.trim() || candidate === "unconfigured" || candidate === metadata.model) {
      throw new AgentGatewayError("无法确认该 Agent 当前使用的模型，请检查目标的模型凭据", 503)
    }
    metadata.model = candidate
  }
  if (metadata.status === "awaiting_model_provider" || metadata.status === "unconfigured" || metadata.model === "unconfigured") {
    throw new AgentGatewayError("Gateway 还没有可下发到该节点的模型", 503)
  }
  if (metadata.status !== "connected" || typeof metadata.model !== "string" || !metadata.model.trim()) {
    throw new AgentGatewayError("DoAgent 模型连接不可用", 503)
  }
  const now = Date.now()
  for (const [key, value] of sessions) {
    if (!value.active && !value.subscribers && now - value.touchedAt > 30 * 60_000) sessions.delete(key)
  }
  let hosted = sessions.get(key)
  if (!hosted) {
    if (sessions.size >= 100) throw new AgentGatewayError("控制台会话容量已满", 429)
    const streamEpoch = randomUUID()
    const fallbackTimestamp = new Date(now).toISOString()
    let history: ReturnType<typeof projectAgentHistoryToSnapshotItems> = []
    if (metadata.history_schema === AGENT_HISTORY_SCHEMA) {
      let historyRaw: string
      try {
        historyRaw = (await agentGatewayCall(context, { mode: "history" }, signal)).text
      } catch (error) {
        if (error instanceof AgentGatewayError) {
          if (error.status === 401 || error.status === 403) throw error
          throw new AgentGatewayError(`无法加载该会话的历史记录：${error.message}`, error.status, error.outcome)
        }
        throw new AgentGatewayError("无法加载该会话的历史记录", 502)
      }
      try {
        history = projectAgentHistoryToSnapshotItems(historyRaw, {
          sessionId: context.sessionId,
          streamEpoch,
          fallbackTimestamp,
        })
      } catch (error) {
        throw new AgentGatewayError(error instanceof Error ? error.message : "Agent 历史会话协议无效", 502)
      }
      // Re-check in case a concurrent cold open populated this session while history was loading.
      const concurrent = sessions.get(key)
      if (concurrent) {
        concurrent.touchedAt = Date.now()
        return concurrent
      }
    }
    const revision = history.length > 0 ? 1n : 0n
    const latestSequence = BigInt(history.length)
    hosted = { touchedAt: now, subscribers: 0, uncertainCommandIds: new Set(), source: new AgentWorkbenchSessionSource({ snapshot: create(SessionSnapshotSchema, {
      sessionId: context.sessionId, streamEpoch, status: SessionStatus.IDLE,
      revision, latestSequence, history,
      configuration: { model: metadata.model },
      // Metadata was authorized by Gateway for this caller; interruption is limited to this hosted operation.
      grants: [{ grantId: randomUUID(), issuer: context.gateway, subject: key, sessionId: context.sessionId,
        issuedAt: fallbackTimestamp, actions: ["session.send_prompt", "session.interrupt"] }],
      capabilities: {
        protocolVersion: "2", history: false, models: [metadata.model],
        commandSchemas: ["send_prompt", "interrupt"].map((semanticKey) => ({ namespace: "agentcloud", semanticKey, schemaVersion: "1", actions: [`session.${semanticKey}`] })),
        extensions: [{ namespace: "doops.operations", semanticKey: "apply", schemaVersion: "1" }],
      },
    }) }) }
    sessions.set(key, hosted)
  }
  const previous = hosted.source.getSnapshot()
  if (previous.configuration?.model !== metadata.model) {
    const capabilities = previous.capabilities
    if (!capabilities) throw new AgentGatewayError("会话缺少协议能力", 500)
    capabilities.models = [metadata.model]
    await hosted.source.emit([
      { itemId: "configuration", event: create(AgentEventSchema, { event: { case: "configurationChanged", value: { configuration: { model: metadata.model } } } }).event },
      { itemId: "capabilities", event: create(AgentEventSchema, { event: { case: "capabilitiesChanged", value: { capabilities } } }).event },
    ], previous.streamEpoch)
  }
  hosted.touchedAt = now
  return hosted
}

const LEGACY_SESSIONS_MODE_UNSUPPORTED = /(?:doagent_prompt_no_prompt|unsupported agent prompt mode|instruction is required)/i

export async function listAgentSessions(
  context: Omit<AgentGatewayContext, "sessionId">,
  signal: AbortSignal,
): Promise<{ supported: boolean; sessions: AgentHistorySession[] }> {
  let raw: string
  try {
    raw = (await agentGatewayCall({ ...context, sessionId: "console-sessions-list" }, { mode: "sessions" }, signal)).text
  } catch (error) {
    if (error instanceof AgentGatewayError && LEGACY_SESSIONS_MODE_UNSUPPORTED.test(error.message)) {
      return { supported: false, sessions: [] }
    }
    throw error
  }
  try {
    return { supported: true, sessions: parseAgentSessionsList(raw) }
  } catch (error) {
    throw new AgentGatewayError(error instanceof Error ? error.message : "Agent 历史会话列表协议无效", 502)
  }
}

export async function executeAgentCommand(hosted: HostedSession, context: AgentGatewayContext, command: CommandEnvelope): Promise<CommandReceipt> {
  return hosted.source.execute(command, async (owned) => {
    if (hosted.uncertainCommandIds.has(owned.commandId)) {
      throw new AgentGatewayError("该命令结果未确认，禁止重放", 409)
    }
    if (owned.command.case === "interrupt") {
      const active = hosted.active
      if (!active) throw new AgentGatewayError("当前没有运行中的任务", 409)
      if (active.uncertain) throw new AgentGatewayError("远端结果未确认，不能复用此会话；请先核对远端状态", 409)
      if (owned.command.value.turnId && owned.command.value.turnId !== active.command.commandId) {
        throw new AgentGatewayError("中断目标不是当前任务", 409)
      }
      active.controller.abort()
      await active.done
      const canceled = hosted.source.getSnapshot().commandReceipts.find((receipt) => receipt.commandId === active.command.commandId)?.state === CommandReceiptState.CANCELLED
      const receipt = commandReceipt(owned, canceled ? CommandReceiptState.SUCCEEDED : CommandReceiptState.FAILED,
        canceled ? undefined : active.uncertain ? "已请求停止，远端终态未确认" : "任务已结束，取消未生效")
      await hosted.source.emit([receiptEvent(receipt)], owned.streamEpoch)
      return receipt
    }
    if (hosted.active) throw new AgentGatewayError(hosted.active.uncertain ? "远端结果未确认，不能复用此会话；请先核对远端状态" : "当前会话仍有运行中的任务", 409)
    const controller = new AbortController()
    let complete!: () => void
    const done = new Promise<void>((resolve) => { complete = resolve })
    hosted.active = { command: owned, controller, done, uncertain: false }
    let args: Record<string, unknown>
    try {
      args = await promptArguments(context, owned, controller.signal)
      if (controller.signal.aborted) {
        throw new AgentGatewayError("请求派发前已停止", 499, "not_dispatched", true)
      }
    } catch (error) {
      if (error instanceof AgentGatewayError && error.canceled) {
        const canceled = commandReceipt(owned, CommandReceiptState.CANCELLED, error.message)
        try {
          await hosted.source.emit([receiptEvent(canceled)], owned.streamEpoch)
          return canceled
        } finally {
          if (hosted.active?.command.commandId === owned.commandId) hosted.active = undefined
          complete()
        }
      }
      if (hosted.active?.command.commandId === owned.commandId) hosted.active = undefined
      complete()
      throw error
    }
    const receipt = commandReceipt(owned, CommandReceiptState.ACCEPTED)
    try {
      await hosted.source.emit([
        receiptEvent(receipt),
        { itemId: `status:${owned.commandId}`, turnId: owned.commandId, causationCommandId: owned.commandId,
          event: create(AgentEventSchema, { event: { case: "sessionStatusChanged", value: { status: SessionStatus.RUNNING } } }).event },
        { itemId: `user:${owned.commandId}`, turnId: owned.commandId, causationCommandId: owned.commandId,
          event: create(AgentEventSchema, { event: { case: "timelineItemAppended", value: { content: { content: { case: "message", value: {
            role: MessageRole.USER, status: TimelineItemStatus.COMPLETED,
            content: userMessageContent(owned, args.instruction as string),
          } } } } } }).event },
      ], owned.streamEpoch)
    } catch (error) { hosted.active = undefined; complete(); throw error }
    void runOperation(hosted, context, owned, args, controller.signal).catch(async () => {
      controller.abort()
      if (hosted.active?.command.commandId === owned.commandId) {
        hosted.active.uncertain = true
        hosted.uncertainCommandIds.add(owned.commandId)
      }
      const failed = commandReceipt(owned, CommandReceiptState.FAILED, "会话状态发布失败，远端结果未确认", true)
      await hosted.source.emit([receiptEvent(failed), { itemId: `status:${owned.commandId}`, turnId: owned.commandId,
        event: create(AgentEventSchema, { event: { case: "sessionStatusChanged", value: { status: SessionStatus.FAILED, error: failed.error } } }).event }], owned.streamEpoch)
    }).finally(() => {
      if (hosted.active?.command.commandId === owned.commandId) hosted.active = undefined
      hosted.touchedAt = Date.now()
      complete()
    }).catch(() => {
      // A retired epoch must never receive a replacement failure event.
      controller.abort()
      console.error("doops_session_state_publication_failed")
    })
    return receipt
  })
}

async function runOperation(hosted: HostedSession, context: AgentGatewayContext, command: CommandEnvelope, args: Record<string, unknown>, signal: AbortSignal) {
  const projection = new DoopsAgentEventProjection(command.commandId)
  let updates: Promise<void> = Promise.resolve()
  let failure: string | undefined
  let uncertain = false
  let canceled = false
  let gatewayReceipt: AgentGatewayPublicReceipt | undefined
  let manifestWarning: string | undefined
  let terminalEvents: AgentWorkbenchEventInput[] = []
  try {
    const result = await agentGatewayCall(context, { ...args, event_format: "acp" }, signal, (update) => {
      updates = updates.then(async () => {
        if (update.kind === "error") throw new AgentGatewayError(update.data)
        if (update.kind !== "acp_update") throw new AgentGatewayError("Agent 返回了非结构化事件，协议不匹配")
        const data: unknown = JSON.parse(update.data)
        if (!data || typeof data !== "object" || Array.isArray(data)) throw new AgentGatewayError("ACP 事件无效")
        const events = projection.project(data as Record<string, unknown>)
        if (events.length) await hosted.source.emit(events, command.streamEpoch)
      })
      // Abort on a broken projection; never let a rejected update become a successful task.
      void updates.catch(() => hosted.active?.controller.abort())
    })
    gatewayReceipt = result.structuredContent
    manifestWarning = result.manifestWarning
    await updates
    if (!projection.finished) throw new AgentGatewayError("缺少 DoAgent turn_finished 终态，执行结果未确认")
    terminalEvents = projection.finishMessage(TimelineItemStatus.COMPLETED)
  } catch (error) {
    if (error instanceof AgentGatewayError) {
      gatewayReceipt = error.structuredContent || gatewayReceipt
      manifestWarning = error.manifestWarning || manifestWarning
    }
    failure = error instanceof Error ? error.message : "智能体执行失败"
    // A queued admission provably created no turn, so it is not an active/uncertain operation and
    // may be retried in a new session. An unknown outcome or an unconfirmed queue cleanup may still
    // have run, so those keep the replay guard and the apply's doops_apply_outcome_unknown code.
    const admission = classifyAgentAdmission(failure)
    uncertain = admission.needsMutationRecheck ||
      (admission.kind === "other" && (!(error instanceof AgentGatewayError) || error.outcome === "unknown"))
    canceled = error instanceof AgentGatewayError && error.canceled
    try { await updates } catch (updateError) { failure = updateError instanceof Error ? updateError.message : "ACP 事件无效" }
    terminalEvents = projection.finishMessage(canceled ? TimelineItemStatus.CANCELLED : TimelineItemStatus.FAILED)
  }
  if (hosted.active?.command.commandId === command.commandId) hosted.active.uncertain = uncertain
  // A user-requested stop that the Gateway confirmed is a normal ending, not a failure: the
  // protocol has no CANCELLED session status, so it must not leave a red FAILED banner and a
  // duplicate error timeline item behind. An unconfirmed stop stays FAILED + uncertain.
  const canceledCleanly = canceled && !uncertain
  const status = resolveSettledSessionStatus({
    commandCase: command.command.case,
    failed: Boolean(failure),
    canceledCleanly,
    uncertain,
  })
  const receipt = commandReceipt(command, canceled ? CommandReceiptState.CANCELLED : failure ? CommandReceiptState.FAILED : CommandReceiptState.SUCCEEDED,
    canceledCleanly ? undefined : failure, uncertain)
  if (uncertain) hosted.uncertainCommandIds.add(command.commandId)
  await hosted.source.emit([
    ...terminalEvents,
    ...(manifestWarning ? [projection.notice(manifestWarning)] : []),
    ...(command.command.case === "extension" && gatewayReceipt ? [gatewayReceiptEvent(command, gatewayReceipt)] : []),
    receiptEvent(receipt),
    { itemId: `status:${command.commandId}`, turnId: command.commandId, causationCommandId: command.commandId,
      event: create(AgentEventSchema, { event: { case: "sessionStatusChanged", value: { status, ...(receipt.error ? { error: receipt.error } : {}) } } }).event },
    ...(receipt.error ? [{ itemId: `error:${command.commandId}`, turnId: command.commandId,
      event: create(AgentEventSchema, { event: { case: "timelineItemAppended", value: { content: { content: { case: "error", value: { error: receipt.error } } } } } }).event }] : []),
  ], command.streamEpoch)
}

function gatewayReceiptEvent(command: CommandEnvelope, report: AgentGatewayPublicReceipt): AgentWorkbenchEventInput {
  const itemId = `gateway-receipt:${command.commandId}`
  const { summary: _summary, ...displayReport } = report
  const text = `Gateway verified mutation receipt\n${JSON.stringify(displayReport, null, 2)}`
  const content = create(TimelineItemContentSchema, {
    content: { case: "system", value: { content: [create(ContentBlockSchema, {
      contentId: `${itemId}:text`,
      identity: { namespace: "doops.gateway", semanticKey: "verified-mutation-receipt", schemaVersion: "1" },
      content: { case: "text", value: { text } },
    })] } },
  })
  return {
    itemId, turnId: command.commandId, causationCommandId: command.commandId,
    event: create(AgentEventSchema, { event: { case: "timelineItemAppended", value: { content } } }).event,
  }
}

async function promptArguments(context: AgentGatewayContext, command: CommandEnvelope, signal: AbortSignal): Promise<Record<string, unknown>> {
  const payload = command.command
  if (payload.case === "sendPrompt") {
    if (signal.aborted) throw new AgentGatewayError("请求派发前已停止", 499, "not_dispatched", true)
    if (payload.value.text.length > 64_000) {
      throw new AgentGatewayError("对话文本不能超过 64 KiB", 400)
    }
    if (!payload.value.text.trim() && payload.value.attachments.length === 0) {
      throw new AgentGatewayError("需要文本或附件", 400)
    }
    if (payload.value.attachments.length > 4) {
      throw new AgentGatewayError("一次最多上传 4 个附件", 400)
    }
    const attachments = []
    for (const attachment of payload.value.attachments) {
      if (signal.aborted) throw new AgentGatewayError("请求派发前已停止", 499, "not_dispatched", true)
      if (attachment.content.case !== "file" || !attachment.content.value.artifactId) {
        throw new AgentGatewayError("对话附件协议无效", 400)
      }
      const uploaded = await consumeAgentAttachment(
        { gateway: context.gateway, token: context.token, cluster: context.cluster, instance: context.instance, sessionId: context.sessionId },
        attachment.content.value.artifactId,
      ).catch((error) => {
        throw new AgentGatewayError(error instanceof Error ? error.message : "附件不存在或已过期", 410)
      })
      if (signal.aborted) throw new AgentGatewayError("请求派发前已停止", 499, "not_dispatched", true)
      attachments.push({
        filename: uploaded.name,
        media_type: uploaded.mediaType,
        base64_data: uploaded.base64Data,
      })
    }
    return { instruction: payload.value.text, operation: "ask", attachments }
  }
  if (payload.case !== "extension" || payload.value.namespace !== "doops.operations" || payload.value.semanticType !== "apply" || payload.value.schemaVersion !== "1") {
    throw new AgentGatewayError("不支持该会话命令", 400)
  }
  if (payload.value.payload?.mediaType !== "application/json" || payload.value.payload.data.length > 64_000) {
    throw new AgentGatewayError("部署命令必须使用受控 JSON 表单", 400)
  }
  let input: unknown
  try { input = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(payload.value.payload.data)) } catch {
    throw new AgentGatewayError("部署表单不是合法 JSON", 400)
  }
  if (!input || typeof input !== "object" || Array.isArray(input)) throw new AgentGatewayError("部署表单无效", 400)
  const envelope = input as Record<string, unknown>
  if (Object.keys(envelope).some((key) => key !== "input") ||
      !envelope.input || typeof envelope.input !== "object" || Array.isArray(envelope.input)) {
    throw new AgentGatewayError("部署表单必须只包含 input", 400)
  }
  const record = envelope.input as Record<string, unknown>
  const fields = ["release", "namespace", "chart", "values", "message", "credentials"]
  if (Object.keys(record).some((key) => !fields.includes(key)) || fields.some((key) => typeof record[key] !== "string")) {
    throw new AgentGatewayError("部署表单字段无效", 400)
  }
  try {
    return deploymentRequest({ cluster: context.cluster, instance: context.instance, key: `${context.cluster}/${context.instance}` }, record as unknown as DeploymentInput)
  } catch (error) { throw new AgentGatewayError(error instanceof Error ? error.message : "部署表单无效", 400) }
}

function userMessageContent(command: CommandEnvelope, instruction: string) {
  const content = instruction ? [{ contentId: "text", content: { case: "text" as const, value: { text: instruction } } }] : []
  return command.command.case === "sendPrompt" ? [...content, ...command.command.value.attachments] : content
}

// An apply whose outcome is unconfirmed may already have changed the target, so it carries its own code.
function commandReceipt(command: CommandEnvelope, state: CommandReceiptState, failure?: string, uncertain = false) {
  const code = uncertain && command.command.case === "extension" ? "doops_apply_outcome_unknown" : "doops_operation_failed"
  return create(CommandReceiptSchema, {
    sessionId: command.sessionId, commandId: command.commandId, payloadDigest: command.payloadDigest, state,
    receivedAt: command.issuedAt, updatedAt: new Date().toISOString(),
    ...(command.command.case === "extension" ? { interactionKind: "extension" } : {}),
    ...(failure ? { error: { code, message: failure } } : {}),
  })
}

function receiptEvent(receipt: CommandReceipt): AgentWorkbenchEventInput {
  return { itemId: `receipt:${receipt.commandId}`, causationCommandId: receipt.commandId,
    event: create(AgentEventSchema, { event: { case: "commandReceiptChanged", value: { receipt } } }).event }
}
