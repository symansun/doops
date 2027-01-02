"use client"

import type { Dispatch, MutableRefObject, SetStateAction } from "react"
import type { AgentSessionRuntime, ComposerPrefill } from "@agent-cloud/agent-ui"
import type { AdminGrantFilterContext } from "@/lib/admin/authorization-links"
import type { DeliveryEvidence, WebsiteLaunch } from "../deploy/doapp.ts"
import { sessionIsAdmin, type Session, type Target } from "../core/client.ts"
import type { AiFollowUpRequest, ReturnOrigin } from "@/lib/console/console-navigation"
import { consoleScopeKey } from "./console-persistence.ts"
import {
  credentialsDestination,
  type AdminTab,
  type AssetArea,
  type ConsoleView,
  type ExtensionPage,
  type ObservabilityArea,
  type ObservabilityPage,
  type PluginCenterSubTab,
  type ResourceMonitorSubTab,
  type SituationSubTab,
  type TargetTab as Tab,
} from "./console-views.ts"
import type { CredentialType } from "@/lib/credentials/credentials"
import { randomSession } from "../core/gateway.ts"
import { canNavigateDestination } from "../plugins/resolver.ts"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { agentTurnRunning } from "../agent/agent-error.ts"
import { nextTerminalPrefill, type TerminalPrefill } from "../agent/shell-blocks.ts"
import { dispatchTerminalPromptToAi } from "../terminal/terminal-ai.ts"
import type { AssetPage, SystemFocus } from "@/components/assets/asset-inventory-panel"
import type { CredentialLaunchContext } from "@/components/console/console-shell-views"
import type { CatalogRow } from "@/components/assets/resource-catalog-panel"

export function buildConsoleLaunchers({
  session,
  view,
  setView,
  selected,
  onlineSelected,
  directory,
  sessionId,
  setSessionId,
  pluginAskSessionId,
  setPluginAskSessionId,
  pluginState,
  lastLedger,
  pendingHomeTab,
  pendingAskPrefill,
  agentRuntime,
  setOpenedAgentRuntime,
  setAiComposerPrefill,
  setTerminalPrefill,
  setTerminalAiOpen,
  terminalSplitAi,
  blockPageSwitch,
  blockTerminalSwitch,
  selectTarget,
  openView,
  selectTab,
  openAssetPage,
  setObservabilityPage,
  setExtensionPage,
  setSkillTargetFocus,
  setAdminGrantContext,
  setAdminTab,
  setCredentialLaunch,
  setCatalogContext,
  setWebsiteLaunch,
  setAssetNamespace,
  setAuditOperationId,
  setAssetOrigin,
  setFilesInitialPath,
  setNeedsTarget,
  setError,
}: {
  session: Session | null
  view: ConsoleView
  setView: (v: ConsoleView) => void
  selected: Target | null
  onlineSelected: Target | null
  directory: Target[]
  sessionId: string
  setSessionId: (id: string) => void
  pluginAskSessionId: string | null
  setPluginAskSessionId: (id: string | null) => void
  pluginState: PluginStateResponse | null
  lastLedger: MutableRefObject<AssetPage>
  pendingHomeTab: MutableRefObject<Tab | null>
  pendingAskPrefill: MutableRefObject<{
    targetKey: string
    sessionId: string
    text: string
    autoSend?: boolean
  } | null>
  agentRuntime: AgentSessionRuntime | null
  setOpenedAgentRuntime: (rt: AgentSessionRuntime | null) => void
  setAiComposerPrefill: (p: ComposerPrefill | undefined) => void
  setTerminalPrefill: Dispatch<SetStateAction<TerminalPrefill | null>>
  setTerminalAiOpen: (open: boolean) => void
  terminalSplitAi: boolean
  blockPageSwitch: () => boolean
  blockTerminalSwitch: () => boolean
  selectTarget: (t: Target) => boolean
  openView: (v: ConsoleView) => void
  selectTab: (t: Tab) => void
  openAssetPage: (p: AssetPage) => void
  setObservabilityPage: (p: ObservabilityPage) => void
  setExtensionPage: (p: ExtensionPage) => void
  setSkillTargetFocus: (k: string) => void
  setAdminGrantContext: (ctx: AdminGrantFilterContext | null) => void
  setAdminTab: (t: AdminTab | undefined) => void
  setCredentialLaunch: (ctx: CredentialLaunchContext | null) => void
  setCatalogContext: (ctx: { row: CatalogRow; targetKey: string; sessionId: string; scope: string } | null) => void
  setWebsiteLaunch: (launch?: WebsiteLaunch) => void
  setAssetNamespace: (ns: string) => void
  setAuditOperationId: (id: string) => void
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setFilesInitialPath: (p: string | null) => void
  setNeedsTarget: (val: boolean) => void
  setError: (msg: string) => void
}) {
  function openAssetArea(area: AssetArea, focusSystem?: SystemFocus): void {
    if (area === "systems") {
      const check = canNavigateDestination({ view: "assets", area }, pluginState, { isAdmin: session ? sessionIsAdmin(session) : false })
      if (!check.ok) { setError(check.reason); return }
    }
    if (view !== "assets" && blockTerminalSwitch()) return
    setError("")
    setNeedsTarget(false)
    setAssetOrigin(null)
    setView("assets")
    if (area === "machines") return openAssetPage({ section: "machines" })
    if (area === "systems" && focusSystem) return openAssetPage({ section: area, focusSystem })
    if (lastLedger.current.section === area) return openAssetPage(lastLedger.current)
    if (area === "clusters") return openAssetPage({ section: "clusters", query: "", expanded: [] })
    return openAssetPage({ section: "systems" })
  }

  function openObservabilityArea(
    area: ObservabilityArea,
    opts?: {
      monitorSub?: ResourceMonitorSubTab
      situationSub?: SituationSubTab
      targetKey?: string
      preserveOrigin?: boolean
    },
  ): void {
    if (view !== "observability" && blockTerminalSwitch()) return
    setError("")
    setNeedsTarget(false)
    if (!opts?.preserveOrigin) setAssetOrigin(null)
    setView("observability")
    if (area === "situation") {
      setObservabilityPage({
        section: "situation",
        ...(opts?.situationSub && opts.situationSub !== "dashboard" ? { sub: opts.situationSub } : {}),
      })
      return
    }
    if (area === "monitor") {
      const actorAdmin = session ? sessionIsAdmin(session) : false
      const resolvedSub: ResourceMonitorSubTab = !actorAdmin
        ? "target"
        : (opts?.monitorSub ?? (opts?.targetKey ? "target" : "fleet"))
      const resolvedTargetKey = opts?.targetKey ?? (!actorAdmin ? selected?.key : undefined)
      setObservabilityPage({
        section: "monitor",
        sub: resolvedSub,
        ...(resolvedTargetKey ? { targetKey: resolvedTargetKey } : {}),
      })
      return
    }
    setObservabilityPage({ section: "board" })
  }

  function openPluginCenter(opts?: { sub?: PluginCenterSubTab; slug?: string; targetKey?: string }): void {
    if (view !== "extensions" && blockTerminalSwitch()) return
    setError("")
    setNeedsTarget(false)
    setAssetOrigin(null)
    setView("extensions")
    const sub = opts?.sub
    setSkillTargetFocus(sub === "skills" && opts?.targetKey ? opts.targetKey : "")
    setExtensionPage({
      section: "plugins",
      ...(sub && sub !== "apps" ? { sub } : {}),
      ...(sub === "skills" && opts?.slug ? { slug: opts.slug } : {}),
    })
  }

  function openAdminGrants(ctx: AdminGrantFilterContext): void {
    if (!session || !sessionIsAdmin(session)) return
    if (view !== "admin" && blockTerminalSwitch()) return
    setAdminGrantContext({ ...ctx, nonce: ctx.nonce ?? Date.now() })
    setAdminTab("grants")
    openView("admin")
  }

  function openAdminUsers(): void {
    if (!session || !sessionIsAdmin(session)) return
    if (view !== "admin" && blockTerminalSwitch()) return
    setAdminTab("users")
    openView("admin")
  }

  function openCredentialsForTarget(opts?: {
    targetKey?: string
    focusType?: CredentialType
    initialView?: "target" | "managed"
  }): void {
    if (blockTerminalSwitch()) return
    if (opts?.targetKey) {
      const matched = directory.find((t) => t.key === opts.targetKey)
      if (matched) selectTarget(matched)
    }
    setCredentialLaunch({
      nonce: Date.now(),
      initialView: opts?.initialView ?? (opts?.targetKey ? "target" : "managed"),
      focusType: opts?.focusType,
    })
    openView("console")
    selectTab("credentials")
  }

  function openHomeTool(next: Tab) {
    if (blockPageSwitch()) return
    openView("console")
    selectTab(next)
    if (!selected) pendingHomeTab.current = next
  }

  function openAiFollowUp(request: AiFollowUpRequest) {
    const target = request.target ?? onlineSelected
    if (!target) {
      setError("请先在顶部选择一台在线 Agent，再使用 AI 助手执行分析")
      return
    }
    if (blockTerminalSwitch()) return
    if (target.status === "offline") {
      setError(`目标 ${target.cluster}/${target.instance} 当前离线，无法发送到 AI 助手`)
      return
    }
    const check = canNavigateDestination({ view: "console", tab: "ask" }, pluginState, {
      isAdmin: session ? sessionIsAdmin(session) : false,
      targetMode: target.mode,
    })
    if (!check.ok) { setError(check.reason); return }
    const activeSessionId = pluginAskSessionId || sessionId
    const dedicated = request.dedicatedSessionId?.trim() || null
    const sameTarget = selected?.key === target.key
    let nextSessionId = dedicated || sessionId

    if (!sameTarget) {
      if (!selectTarget(target)) return
      if (!dedicated) {
        nextSessionId = randomSession()
        setSessionId(nextSessionId)
      }
    } else if (agentRuntime) {
      if (nextSessionId !== activeSessionId && agentTurnRunning(agentRuntime.getSnapshot(activeSessionId))) {
        setError("请先停止当前 AI 任务，再切换会话")
        return
      }
      setOpenedAgentRuntime(agentRuntime)
    }
    setPluginAskSessionId(dedicated)
    // The runtime clears the old composer when its target or session changes.
    if (!sameTarget || nextSessionId !== activeSessionId) {
      pendingAskPrefill.current = {
        targetKey: target.key,
        sessionId: nextSessionId,
        text: request.prompt,
        autoSend: request.autoSend,
      }
    } else if (request.autoSend && agentRuntime) {
      void dispatchTerminalPromptToAi({
        runtime: agentRuntime,
        sessionId: nextSessionId,
        request: {
          id: crypto.randomUUID(),
          prompt: request.prompt,
          fallbackPrefill: request.prompt,
        },
        onPrefill: (payload) => setAiComposerPrefill(payload),
      })
    } else {
      setAiComposerPrefill({
        id: crypto.randomUUID(),
        sessionId: nextSessionId,
        text: request.prompt,
        mode: "append",
      })
    }
    setError("")
    openView("console")
    if (request.origin && session) {
      setAssetOrigin({ origin: request.origin, targetKey: target.key, scope: consoleScopeKey(session) })
    }
    selectTab("ask")
  }

  function openFileInLibrary(filePath: string, target?: Target | null) {
    if (blockTerminalSwitch()) return
    const nextTarget =
      (target && target.status !== "offline" ? target : null) ??
      onlineSelected ??
      directory.find((t) => t.status !== "offline") ??
      null
    if (nextTarget && nextTarget.key !== selected?.key) {
      if (!selectTarget(nextTarget)) return
    }
    setFilesInitialPath(filePath)
    setError("")
    openView("console")
    selectTab("files")
  }

  function openAskWithPrompt(prompt: string, dedicatedSessionId?: string, origin?: ReturnOrigin | null) {
    openAiFollowUp({
      prompt,
      dedicatedSessionId,
      origin,
      autoSend: false,
    })
  }

  function openTargetAskWithPrompt(target: Target, prompt: string, origin?: ReturnOrigin | null) {
    openAiFollowUp({
      target,
      prompt,
      origin,
      autoSend: false,
    })
  }

  function openTargetConsoleTool(
    target: Target,
    nextTab: Tab,
    opts?: {
      namespace?: string
      operationId?: string
      origin?: ReturnOrigin | null
      clearCatalog?: boolean
      websiteDomain?: string
      websiteEvidence?: DeliveryEvidence
    },
  ) {
    if (blockTerminalSwitch()) return
    const check = canNavigateDestination({ view: "console", tab: nextTab }, pluginState, {
      kubernetesAvailable: target.kubernetes_available,
      isAdmin: session ? sessionIsAdmin(session) : false,
      targetMode: target.mode,
    })
    if (!check.ok) {
      setError(check.reason)
      return
    }
    if (target.key !== selected?.key && !selectTarget(target)) return
    if (opts?.clearCatalog) setCatalogContext(null)
    setWebsiteLaunch(nextTab === "website" && opts?.websiteDomain
      ? { cluster: target.cluster, instance: target.instance, domain: opts.websiteDomain, evidence: opts.websiteEvidence }
      : undefined)
    setAssetNamespace(opts?.namespace ?? "")
    setAuditOperationId(opts?.operationId ?? "")
    openView("console")
    if (opts?.origin && session) {
      setAssetOrigin({ origin: opts.origin, targetKey: target.key, scope: consoleScopeKey(session) })
    }
    selectTab(nextTab)
  }

  function openTerminalWithCommand(command?: string, options?: { openAiSplit?: boolean; aiPrompt?: string }) {
    if (!selected) {
      setError("请先选择目标节点，再打开交互终端")
      return
    }
    setError("")
    if (command && command.trim()) {
      setTerminalPrefill((cur) => nextTerminalPrefill(cur, command))
    }
    if (options?.openAiSplit && onlineSelected && agentRuntime) {
      setOpenedAgentRuntime(agentRuntime)
      setTerminalAiOpen(true)
      if (options.aiPrompt && options.aiPrompt.trim()) {
        setAiComposerPrefill({
          id: crypto.randomUUID(),
          sessionId: pluginAskSessionId || sessionId,
          text: options.aiPrompt.trim(),
          mode: "append",
        })
      }
    }
    openView("console")
    selectTab("terminal")
  }

  const actorAdmin = session ? sessionIsAdmin(session) : false
  const credentials = credentialsDestination(actorAdmin)

  const openCredentials = credentials
    ? () => {
        if (blockTerminalSwitch()) return
        openHomeTool(credentials.tab)
        setCredentialLaunch({
          nonce: Date.now(),
          initialView: "managed",
          focusType: "modelProvider",
          returnTo: {
            view: "console",
            tab: "ask",
            label: "返回 AI 助手",
            description: "完成模型或仓库凭据绑定并激活后，可返回 AI 助手继续操作。",
          },
        })
      }
    : undefined

  const openCredentialsFromAssistant = credentials
    ? (options?: { focusType?: CredentialType }) => {
        if (blockTerminalSwitch()) return
        const fromTab: Tab = terminalSplitAi ? "terminal" : "ask"
        openHomeTool(credentials.tab)
        setCredentialLaunch({
          nonce: Date.now(),
          initialView: "managed",
          focusType: options?.focusType,
          returnTo: {
            view: "console",
            tab: fromTab,
            label: fromTab === "terminal" ? "返回终端 AI 协同" : "返回 AI 助手",
            description:
              options?.focusType === "modelProvider"
                ? "正在为当前目标配置 AI 模型服务：按顺序完成写入内容、绑定目标、验证暂存并激活，返回后 AI 助手将自动重连。"
                : "正在管理当前目标的凭据，完成后可一键返回 AI 助手。",
          },
        })
      }
    : undefined

  const openTargetCredentialsFromAssistant = () => {
    if (blockTerminalSwitch()) return
    const fromTab: Tab = terminalSplitAi ? "terminal" : "ask"
    openHomeTool("credentials")
    setCredentialLaunch({
      nonce: Date.now(),
      initialView: "target",
      returnTo: {
        view: "console",
        tab: fromTab,
        label: fromTab === "terminal" ? "返回终端 AI 协同" : "返回 AI 助手",
        description: "当前展示目标可用凭据与个人凭据，完成后可一键返回 AI 助手。",
      },
    })
  }

  return {
    openAssetArea,
    openObservabilityArea,
    openPluginCenter,
    openAdminGrants,
    openAdminUsers,
    openCredentialsForTarget,
    openAiFollowUp,
    openFileInLibrary,
    openAskWithPrompt,
    openTargetAskWithPrompt,
    openTargetConsoleTool,
    openTerminalWithCommand,
    openCredentials,
    openCredentialsFromAssistant,
    openTargetCredentialsFromAssistant,
  }
}
