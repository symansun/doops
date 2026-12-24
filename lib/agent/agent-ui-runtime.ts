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

export function createDoopsAgentUiRuntime(options: {
  session: Session
  target: Target
  sessionId: string
  codeWorkspace?: CodeWorkspaceSource
  readOnly?: boolean
  reconnectDelaysMs?: readonly number[]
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
    transport,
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
