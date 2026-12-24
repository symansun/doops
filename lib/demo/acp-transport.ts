"use client"

import {
  projectAcpHistoryMessages,
  type AcpHistoryMessageLike,
  type AgentAttachmentReference,
  type SimpleAgentExtensionParams,
  type SimpleAgentInterruptParams,
  type SimpleAgentSendParams,
  type SimpleAgentSessionSeed,
  type SimpleAgentTransport,
} from "@agent-cloud/agent-ui"
import type { Target } from "../core/client.ts"
import {
  extractFindingUrls,
  formatControlPlanePlanReply,
  shouldRoutePromptToControlPlaneAI,
  type ControlPlaneAIPlanResponse,
} from "../console/control-plane-ai.ts"
import { demoControlPlaneAIPlan } from "./monitor-engine.ts"
import { DEMO_AGENT_SESSIONS, demoApplyReply, demoAssistantReply, randomHex } from "./world.ts"

const DEMO_MAX_ATTACHMENT_BYTES = 25 * 1024 * 1024

const DEMO_APPLY_EXTENSION = {
  namespace: "doops.operations",
  semanticType: "apply",
  schemaVersion: "1",
  actions: ["session.apply"],
} as const

export interface DemoControlPlanePlanPayload {
  sessionId: string
  message: string
  result: ControlPlaneAIPlanResponse
}

export function createDemoDoopsAcpTransport(options: {
  target: Target
  sessionId: string
  readOnly?: boolean
  onControlPlanePlan?: (payload: DemoControlPlanePlanPayload) => void
  shouldBypassControlPlane?: (text: string) => boolean
}): SimpleAgentTransport {
  const { target, sessionId, readOnly = false } = options
  const availableModels = ["demo/ops-llm-72b", "demo/ops-coder-32b"]
  let selectedModel = availableModels[0]
  let activeAbort: AbortController | null = null
  const stagedAttachmentIds = new Set<string>()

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
      const found = DEMO_AGENT_SESSIONS.find((s) => s.session_id === sessionId)
      const items = found
        ? projectAcpHistoryMessages(found.messages as unknown as AcpHistoryMessageLike[], {
            namespace: "doagent",
            fallbackTimestamp: found.updated_at || new Date().toISOString(),
          })
        : []
      const canSwitchModel = !readOnly && availableModels.length > 1
      return {
        title: found?.title || "AI 运维助手",
        agentLabel: "AI 运维助手",
        status: "idle",
        interactionMode: "acp",
        items,
        configuration: [
          {
            id: "model",
            label: "模型",
            value: selectedModel,
            options: availableModels.map((m) => ({ value: m, label: m })),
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
          extensions: readOnly ? [] : [DEMO_APPLY_EXTENSION],
        },
      }
    },

    async updateConfiguration(_sid: string, patch: Record<string, unknown>): Promise<void> {
      if (readOnly) throw new Error("原发布回执只读，无法切换模型")
      if (!("model" in patch)) return
      const next = typeof patch.model === "string" ? patch.model.trim() : ""
      if (!next || !availableModels.includes(next)) {
        throw new Error("所选模型不在当前目标可用模型列表中")
      }
      selectedModel = next
    },

    async send(params: SimpleAgentSendParams): Promise<void> {
      if (readOnly) throw new Error("原发布回执只读，请返回当前发布会话提交")
      const text = params.input.text || ""
      const refs = params.input.attachments ?? []
      for (const ref of refs) stagedAttachmentIds.delete(ref.id)
      const instruction = params.input.promptContext
        ? `${params.input.promptContext}\n\n${text}`.trim()
        : text

      if (
        options.onControlPlanePlan &&
        refs.length === 0 &&
        !params.input.promptContext &&
        !options.shouldBypassControlPlane?.(text) &&
        shouldRoutePromptToControlPlaneAI(text)
      ) {
        const planResp = await demoControlPlaneAIPlan(text, {
          source: "ai_assistant",
          cluster: target.cluster,
          instance: target.instance,
          extracted_urls: extractFindingUrls(text),
        })
        options.onControlPlanePlan({ sessionId, message: text, result: planResp })
        const msgId = `${params.commandId}:control-plane-plan`
        params.emit({ type: "text-start", id: msgId, role: "assistant" })
        params.emit({ type: "text-delta", id: msgId, delta: formatControlPlanePlanReply(planResp) })
        params.emit({ type: "text-end", id: msgId })
        params.emit({ type: "run-finish", status: "idle" })
        return
      }

      const controller = new AbortController()
      activeAbort = controller
      const onOuterAbort = () => controller.abort()
      params.signal.addEventListener("abort", onOuterAbort, { once: true })
      try {
        await waitMs(120, controller.signal)
        const reply = demoAssistantReply(instruction || text)
        const found = DEMO_AGENT_SESSIONS.find((s) => s.session_id === sessionId)
        if (found) {
          found.messages.push({ role: "user", content: text })
          found.messages.push({ role: "assistant", content: reply })
          found.message_count = found.messages.length
          found.updated_at = new Date().toISOString()
        }
        const id = `${params.commandId}:msg`
        params.emit({ type: "text-start", id, role: "assistant" })
        params.emit({ type: "text-delta", id, delta: reply })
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
        const payload = params.command.payload as { input?: Record<string, unknown> } | undefined
        const reply = demoApplyReply(payload?.input ?? {})
        const id = `${params.commandId}:apply`
        params.emit({ type: "text-start", id, role: "assistant" })
        params.emit({ type: "text-delta", id, delta: reply })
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

    uploadAttachment: readOnly
      ? undefined
      : async (_sid: string, file: File): Promise<AgentAttachmentReference> => {
          if (file.size === 0) throw new Error("附件不能为空")
          if (file.size > DEMO_MAX_ATTACHMENT_BYTES) throw new Error("附件超过 25 MiB 限制")
          const id = `att_demo_${randomHex(12)}`
          const leaf = (file.name.replaceAll("\\", "/").split("/").pop() || "attachment.bin").slice(0, 180)
          const mediaType = file.type || "application/octet-stream"
          stagedAttachmentIds.add(id)
          return { id, name: leaf, mediaType, bytes: file.size }
        },
  }
}
