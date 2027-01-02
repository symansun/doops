"use client"

import {
  createSimpleAgentRuntime,
  type AgentSessionSnapshot,
  type CodeWorkspaceSource,
  type SimpleAgentRuntime,
} from "@agent-cloud/agent-ui"
import type { Session, Target } from "../core/client.ts"
import { agentTurnRunning } from "./agent-error.ts"
import { agentErrorMessage } from "./agent-error.ts"
import { createDoopsCodeWorkspace, loadDoopsWorkspaceArtifact } from "./agent-code-workspace.ts"
import {
  createDoopsAcpTransport,
  DOOPS_ATTACH_EXTENSION,
  type ControlPlanePlanCallbackPayload,
} from "./doops-acp-transport.ts"

export function isDoopsAgentSessionBusy(snapshot: AgentSessionSnapshot): boolean {
  return agentTurnRunning(snapshot)
}

// Route only the opening request. The planner receives its words unchanged and owns all field extraction.
export function deploymentIntentFromText(text: string) {
  const message = text.trim()
  if (message.startsWith("/deploy ")) return message.slice("/deploy ".length).trim()
  const polite = ["请帮我", "帮我", "请"].find(prefix => message.startsWith(prefix))
  const request = message.slice(polite?.length ?? 0).trimStart().toLowerCase()
  if (!request || ["?", "？", "吗", "如何", "怎么", "为什么", "什么", "是否", "能否", "不需要", "不要", "不用", "禁止",
    "取消", "暂不", "检查", "排查", "确认一下", "查看", "查询", "日志", "状态", "进度", "失败", "报错", "说明", "方案", "教程",
    "公告", "通知", "新闻", "文章", "动态", "doops", "agent 自身", "管理系统自身"].some(word => request.includes(word))) return
  const action = ["部署", "发布", "回滚"].some(verb => request.startsWith(verb))
  const directed = ["把", "将", "给"].some(prefix => request.startsWith(prefix)) &&
    ["更新到", "升级到", "部署到", "发布到", "回滚到"].some(verb => request.includes(verb))
  if (action || directed) return message
}

export function createDoopsAgentUiRuntime(options: {
  session: Session
  target: Target
  sessionId: string
  codeWorkspace?: CodeWorkspaceSource
  readOnly?: boolean
  reconnectDelaysMs?: readonly number[]
  onDeploymentIntent?: (intent: string) => void
  onControlPlanePlan?: (payload: ControlPlanePlanCallbackPayload) => void
  shouldBypassControlPlane?: (text: string) => boolean
}): SimpleAgentRuntime {
  const codeWorkspace = options.codeWorkspace || createDoopsCodeWorkspace(options)
  const transport = createDoopsAcpTransport(options)
  const baseRuntime = createSimpleAgentRuntime({
    sessionId: options.sessionId,
    defaultTitle: "AI 运维助手",
    defaultAgentLabel: "AI 运维助手",
    interactionMode: "acp",
    toolNamespace: "doagent",
    transport: {
      ...transport,
      send(params) {
        const { input } = params
        if (!options.onDeploymentIntent || options.readOnly || input.attachments?.length || input.references?.length || input.promptContext) {
          return transport.send(params)
        }
        const intent = deploymentIntentFromText(input.text)
        if (!intent) return transport.send(params)
        // Keep SDK command confirmation and timeline semantics, without dispatching an Agent operation.
        options.onDeploymentIntent(intent)
        const id = `${params.commandId}:deployment-draft`
        params.emit({ type: "text-start", id, role: "assistant" })
        params.emit({ type: "text-delta", id, delta: "已打开 AI 部署，请核对计划。尚未执行任何变更。" })
        params.emit({ type: "text-end", id })
        params.emit({ type: "run-finish", status: "idle" })
        return Promise.resolve()
      },
    },
    loadArtifact: async (sessionId, artifactId) =>
      loadDoopsWorkspaceArtifact(codeWorkspace, sessionId, artifactId),
    projectSnapshot: (snapshot) => ({
      ...snapshot,
      items: snapshot.items.filter((item) => {
        if (item.kind !== "system") return true
        const text = `${item.title ?? ""}\n${item.detail ?? ""}`
        return text.includes("Gateway verified") || item.status === "failed"
      }),
      error: agentErrorMessage(snapshot.error),
      // AgentWorkspace already renders the active model segment with id="model" from
      // snapshot.configuration; emitting a second id="model" here causes duplicate React keys.
      metadata: [
        { id: "target", label: "目标", value: `${options.target.cluster}/${options.target.instance}` },
      ],
    }),
  })
  if (!transport.consumePendingAttach) {
    return baseRuntime
  }
  const bound = new Map<PropertyKey, unknown>()
  const open = async (targetSessionId: string): Promise<void> => {
    await baseRuntime.open(targetSessionId)
    const pending = transport.consumePendingAttach?.()
    if (!pending) return
    if (baseRuntime.getSnapshot(targetSessionId).status === "running") return
    const attachPromise = baseRuntime.executeExtension?.(targetSessionId, `attach-${pending.turn_id || pending.request_id}`, {
      namespace: DOOPS_ATTACH_EXTENSION.namespace,
      semanticType: DOOPS_ATTACH_EXTENSION.semanticType,
      schemaVersion: DOOPS_ATTACH_EXTENSION.schemaVersion,
      payload: pending,
    })
    void attachPromise?.catch(() => {
      // Errors and terminal transitions are published into the session snapshot.
    })
  }
  return new Proxy(baseRuntime, {
    get(target, property) {
      if (property === "open") return open
      const value = Reflect.get(target, property, target)
      if (typeof value !== "function") return value
      if (!bound.has(property)) bound.set(property, value.bind(target))
      return bound.get(property)
    },
  })
}
