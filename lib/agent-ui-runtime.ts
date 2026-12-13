"use client"

import {
  createSimpleAgentRuntime,
  type AgentSessionSnapshot,
  type CodeWorkspaceSource,
  type SimpleAgentRuntime,
} from "@agent-cloud/agent-ui"
import type { Session, Target } from "./client"
import { agentTurnRunning } from "./agent-busy-banner"
import { agentErrorMessage } from "./agent-error"
import { createDoopsCodeWorkspace, loadDoopsWorkspaceArtifact } from "./agent-code-workspace"
import { createDoopsAcpTransport, type ControlPlanePlanCallbackPayload } from "./doops-acp-transport"

export function isDoopsAgentSessionBusy(snapshot: AgentSessionSnapshot): boolean {
  return agentTurnRunning(snapshot)
}

export function createDoopsAgentUiRuntime(options: {
  session: Session
  target: Target
  sessionId: string
  codeWorkspace?: CodeWorkspaceSource
  readOnly?: boolean
  onControlPlanePlan?: (payload: ControlPlanePlanCallbackPayload) => void
  shouldBypassControlPlane?: (text: string) => boolean
}): SimpleAgentRuntime {
  const codeWorkspace = options.codeWorkspace || createDoopsCodeWorkspace(options)
  const transport = createDoopsAcpTransport(options)
  return createSimpleAgentRuntime({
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
}
