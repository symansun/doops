"use client"

import type { AgentSessionRuntime, AgentSessionSnapshot, ComposerPrefill } from "@agent-cloud/agent-ui"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { ChangelogRelease } from "@/lib/console/changelog"
import type { Session, Target } from "@/lib/core/client"
import { browserSessionStorage, type StorageLike } from "../console/console-persistence.ts"
import type { ConsoleView, TargetTab as Tab } from "@/lib/console/console-views"
import { isDemoAllowed } from "../portal/portal-config.ts"
import {
  fetchPluginState,
  readCachedPluginState,
  writeCachedPluginState,
} from "../plugins/client.ts"
import { buildDefaultPluginState } from "../plugins/resolver.ts"
import type { PluginStateResponse } from "@/lib/plugins/types"
import {
  buildVulnerabilityFingerprint,
  buildVulnerabilitySemanticKey,
  extractLatestVulnImportDraftsFromItems,
  fetchVulnerabilities,
  fetchVulnerabilityCMDBCatalog,
  resolveVulnerabilityDraftWithCMDB,
  upsertVulnerability,
} from "../security/vulnerabilities.ts"
import {
  autoOpenDecision,
  hasUnseenVersions,
  localDay,
  readWhatsNewState,
  recordLastVersion,
  setQuietDay,
} from "../console/whats-new.ts"
import {
  dispatchTerminalAiRequest,
  dispatchTerminalPromptToAi,
  type TerminalAiActionMode,
  type TerminalModeKind,
} from "../terminal/terminal-ai.ts"
import { createDoopsAgentUiRuntime } from "../agent/agent-ui-runtime.ts"
import type { ControlPlaneAIPlanResponse } from "@/lib/console/control-plane-ai"
import {
  extractAgentExecutionEntries,
  type AgentTimelineToolItemLike,
} from "../agent/agent-execution-stream.ts"
import { createDoopsCodeWorkspace } from "../agent/agent-code-workspace.ts"
import type { AgentTerminalTab } from "@/components/agent/agent-terminal-pane"
import type { WhatsNewMode } from "@/components/console/whats-new-dialog"

export const GW_KEY = "doops.gateway"
export const LEGACY_DEMO_KEY = "doops.demo"
export const ONBOARD_KEY = "doops.onboarded"
export const SPLIT_RATIO_KEY = "doops.console.splitRightPct"
export const DEMO_ENABLED = isDemoAllowed()

export function browserLocalStorage(): StorageLike | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage
  } catch {
    return null
  }
}

export function readLocal(key: string): string | null {
  try { return browserLocalStorage()?.getItem(key) ?? null } catch { return null }
}
export function writeLocal(key: string, value: string) {
  try { browserLocalStorage()?.setItem(key, value) } catch { /* not persisted */ }
}
export function removeLocal(key: string) {
  try { browserLocalStorage()?.removeItem(key) } catch { /* nothing to remove */ }
}

export type WhatsNewOpen = {
  mode: WhatsNewMode
  sinceVersion: string | null
  hasUnseen: boolean
}

export function useWhatsNewController({
  changelog,
  session,
  showGuide,
}: {
  changelog: ChangelogRelease[]
  session: Session | null
  showGuide: boolean
}) {
  const releaseVersion = changelog[0]?.version ?? ""
  const [whatsNewOpen, setWhatsNewOpen] = useState<WhatsNewOpen | null>(null)
  const [whatsNewUnread, setWhatsNewUnread] = useState(false)
  const autoOpenChecked = useRef(false)
  const autoOpenHandled = useRef(false)
  const [autoOpenPending, setAutoOpenPending] = useState(false)

  const openWhatsNew = useCallback(
    (mode: WhatsNewMode) => {
      if (!releaseVersion) return
      // Any open (manual included) counts as having seen the current version,
      // so neither a reload nor a second open re-opens the automatic dialog.
      autoOpenHandled.current = true
      const storage = browserLocalStorage()
      const state = readWhatsNewState(storage)
      setWhatsNewOpen({
        mode,
        sinceVersion: state.lastVersion,
        hasUnseen: hasUnseenVersions(state, releaseVersion),
      })
      recordLastVersion(storage, releaseVersion)
      setWhatsNewUnread(false)
    },
    [releaseVersion],
  )

  const closeWhatsNew = useCallback(
    (options: { quietToday: boolean }) => {
      const storage = browserLocalStorage()
      if (options.quietToday) setQuietDay(storage, localDay())
      if (releaseVersion) recordLastVersion(storage, releaseVersion)
      setWhatsNewUnread(false)
      setWhatsNewOpen(null)
    },
    [releaseVersion],
  )

  // Read the remembered version once: a first visit records it silently, an
  // upgrade asks for the automatic dialog, and "today" keeps that dialog (and
  // the unread dot) out of the way while the manual entry stays available.
  useEffect(() => {
    if (autoOpenChecked.current) return
    autoOpenChecked.current = true
    if (!releaseVersion) return
    const storage = browserLocalStorage()
    const state = readWhatsNewState(storage)
    setWhatsNewUnread(hasUnseenVersions(state, releaseVersion))
    const decision = autoOpenDecision({ state, currentVersion: releaseVersion, today: localDay() })
    if (decision === "record") {
      recordLastVersion(storage, releaseVersion)
      return
    }
    if (decision === "open") setAutoOpenPending(true)
  }, [releaseVersion])

  // The automatic dialog waits for a restored session and for the onboarding
  // guide to be out of the way, and opens at most once per page load.
  useEffect(() => {
    if (!autoOpenPending || autoOpenHandled.current) return
    if (!session || showGuide) return
    setAutoOpenPending(false)
    openWhatsNew("auto")
  }, [autoOpenPending, session, showGuide, openWhatsNew])

  return {
    releaseVersion,
    whatsNewOpen,
    whatsNewUnread,
    openWhatsNew,
    closeWhatsNew,
  }
}

export function useConsolePluginController({
  session,
  setOffline,
}: {
  session: Session | null
  setOffline: (offline: boolean) => void
}) {
  const [pluginState, setPluginState] = useState<PluginStateResponse | null>(null)
  const [pluginStatus, setPluginStatus] = useState<"loading" | "ready" | "unsupported" | "error">("loading")
  const [pluginError, setPluginError] = useState("")
  const [pluginNetworkError, setPluginNetworkError] = useState(false)
  const pluginEtagRef = useRef("")
  const activeMountedPluginRef = useRef<string | null>(null)
  const pluginStateRef = useRef<PluginStateResponse | null>(null)
  pluginStateRef.current = pluginState

  const refreshPlugins = useCallback(async (options: { force?: boolean } = {}) => {
    if (!session) return
    const result = await fetchPluginState(session, {
      etag: options.force ? undefined : (pluginEtagRef.current || undefined),
    })
    if (result.kind === "ok") {
      pluginEtagRef.current = result.etag
      setPluginState(result.state)
      setPluginStatus("ready")
      setPluginError("")
      setPluginNetworkError(false)
      setOffline(false)
      writeCachedPluginState(browserSessionStorage(), session, result.state, result.etag)
    } else if (result.kind === "not_modified") {
      if (result.etag) pluginEtagRef.current = result.etag
      setPluginStatus((prev) => (prev === "loading" ? "ready" : prev))
      setPluginError("")
      setPluginNetworkError(false)
      setOffline(false)
    } else if (result.kind === "unsupported") {
      pluginEtagRef.current = ""
      setPluginState(result.state)
      setPluginStatus("unsupported")
      setPluginError("")
      setPluginNetworkError(false)
      setOffline(false)
    } else if (result.kind === "error") {
      if (!pluginStateRef.current) {
        setPluginState(buildDefaultPluginState({ supported: true }))
      }
      setPluginStatus("error")
      setPluginError(`插件配置未能刷新：${result.message}`)
      setPluginNetworkError(Boolean(result.network))
    }
  }, [session, setOffline])

  useEffect(() => {
    if (!session) return
    const cached = readCachedPluginState(browserSessionStorage(), session)
    if (cached) {
      pluginEtagRef.current = cached.etag
      setPluginState(cached.state)
      setPluginStatus(cached.state.supported ? "ready" : "unsupported")
    } else {
      pluginEtagRef.current = ""
      setPluginState(session.demo ? buildDefaultPluginState({ supported: true }) : null)
      setPluginStatus(session.demo ? "ready" : "loading")
    }
    setPluginError("")
    setPluginNetworkError(false)
    void refreshPlugins()
    const onFocus = () => { void refreshPlugins() }
    window.addEventListener("focus", onFocus)
    const poll = setInterval(() => { void refreshPlugins() }, 60_000)
    return () => {
      window.removeEventListener("focus", onFocus)
      clearInterval(poll)
    }
  }, [session, refreshPlugins])

  const resetPluginController = useCallback(() => {
    pluginEtagRef.current = ""
    activeMountedPluginRef.current = null
    setPluginState(null)
    setPluginStatus("loading")
    setPluginError("")
    setPluginNetworkError(false)
  }, [])

  return {
    pluginState,
    pluginStatus,
    pluginError,
    pluginNetworkError,
    activeMountedPluginRef,
    refreshPlugins,
    resetPluginController,
  }
}

export function useConsoleAgentWorkspace({
  session,
  selected,
  onlineSelected,
  sessionId,
  view,
  tab,
  setError,
}: {
  session: Session | null
  selected: Target | null
  onlineSelected: Target | null
  sessionId: string
  view: ConsoleView
  tab: Tab
  setError: (msg: string) => void
}) {
  const [terminalAiOpen, setTerminalAiOpen] = useState(false)
  const [askTerminalOpen, setAskTerminalOpen] = useState(false)
  const [askTerminalTab, setAskTerminalTab] = useState<AgentTerminalTab>("log")
  const [askFocusedToolId, setAskFocusedToolId] = useState<string | undefined>(undefined)
  const [aiComposerPrefill, setAiComposerPrefill] = useState<ComposerPrefill | undefined>(undefined)
  const pendingAskPrefill = useRef<{ targetKey: string; sessionId: string; text: string; autoSend?: boolean } | null>(null)
  const [terminalAiNotice, setTerminalAiNotice] = useState("")
  const toggleAskTerminal = useCallback(() => {
    setAskTerminalOpen((prev) => !prev)
  }, [])
  const focusToolInTerminal = useCallback((toolId: string) => {
    setAskFocusedToolId(toolId)
    setAskTerminalOpen(true)
    setAskTerminalTab("log")
  }, [])

  const [pendingControlPlanePlan, setPendingControlPlanePlan] = useState<{
    id: string
    message: string
    result: ControlPlaneAIPlanResponse
  } | null>(null)
  const bypassControlPlaneOnce = useRef<string | null>(null)
  const codeWorkspace = useMemo(() => {
    if (!session || !onlineSelected) return null
    return createDoopsCodeWorkspace({ session, target: onlineSelected, sessionId })
  }, [session, onlineSelected?.cluster, onlineSelected?.instance, sessionId])
  // The visible assistant subscribes only for this target and session. Hidden or replaced panels cannot open a draft.
  const deploymentIntent = useMemo<{ current: ((text: string) => void) | null }>(() => ({ current: null }), [codeWorkspace])
  const agentRuntime = useMemo(() => {
    if (!session || !onlineSelected || !codeWorkspace) return null
    return createDoopsAgentUiRuntime({
      session,
      target: onlineSelected,
      sessionId,
      codeWorkspace,
      onDeploymentIntent: (text) => {
        if (!deploymentIntent.current) throw new Error("当前会话无法打开 AI 部署，请核对已授权目标与交付插件。")
        deploymentIntent.current(text)
      },
      onControlPlanePlan: (payload) => {
        setPendingControlPlanePlan({
          id: crypto.randomUUID(),
          message: payload.message,
          result: payload.result,
        })
      },
      shouldBypassControlPlane: (text) => {
        if (bypassControlPlaneOnce.current && bypassControlPlaneOnce.current === text.trim()) {
          bypassControlPlaneOnce.current = null
          return true
        }
        return false
      },
    })
  }, [session, onlineSelected?.cluster, onlineSelected?.instance, sessionId, codeWorkspace, deploymentIntent])
  const handleControlPlanePlanConsumed = useCallback(() => {
    setPendingControlPlanePlan(null)
  }, [])
  const handleForwardPromptToAgent = useCallback((text: string) => {
    if (!agentRuntime) return
    const trimmed = text.trim()
    if (!trimmed) return
    bypassControlPlaneOnce.current = trimmed
    void agentRuntime.sendMessage(sessionId, crypto.randomUUID(), { text: trimmed }).catch(() => {
      // Errors are surfaced via the runtime snapshot.
    })
  }, [agentRuntime, sessionId])
  const [openedAgentRuntime, setOpenedAgentRuntime] = useState<AgentSessionRuntime | null>(null)
  useEffect(() => {
    if (!agentRuntime || (view === "console" && (tab === "ask" || terminalAiOpen))) {
      setOpenedAgentRuntime(agentRuntime)
    }
  }, [agentRuntime, tab, terminalAiOpen, view])
  useEffect(() => {
    const pending = pendingAskPrefill.current
    if (pending && pending.targetKey === selected?.key && pending.sessionId === sessionId) {
      if (pending.autoSend && agentRuntime) {
        pendingAskPrefill.current = null
        setOpenedAgentRuntime(agentRuntime)
        void dispatchTerminalPromptToAi({
          runtime: agentRuntime,
          sessionId,
          request: {
            id: crypto.randomUUID(),
            prompt: pending.text,
            fallbackPrefill: pending.text,
          },
          onPrefill: (payload) => setAiComposerPrefill(payload),
        })
      } else if (!pending.autoSend) {
        pendingAskPrefill.current = null
        setAiComposerPrefill({
          id: crypto.randomUUID(),
          sessionId,
          text: pending.text,
          mode: "append",
        })
      }
    } else if (!pending) {
      setAiComposerPrefill(undefined)
    }
    setTerminalAiNotice("")
    setAskFocusedToolId(undefined)
  }, [selected?.key, sessionId, agentRuntime])
  const handleComposerPrefillApplied = useCallback((id: string) => {
    setAiComposerPrefill((current) => (current?.id === id ? undefined : current))
  }, [])
  const toggleTerminalAi = useCallback(() => {
    setTerminalAiOpen((prev) => {
      const next = !prev
      if (next && agentRuntime) setOpenedAgentRuntime(agentRuntime)
      if (!next) setTerminalAiNotice("")
      return next
    })
  }, [agentRuntime])
  const askTerminalAi = useCallback(
    async ({ prompt, fallbackPrefill }: { prompt: string; fallbackPrefill: string }): Promise<"sent" | "prefilled" | "error"> => {
      if (!onlineSelected || !agentRuntime) {
        setError("当前目标离线，无法发送到 AI 助手")
        return "error"
      }
      setError("")
      setTerminalAiNotice("")
      setOpenedAgentRuntime(agentRuntime)
      if (tab !== "ask") setTerminalAiOpen(true)
      try {
        const result = await dispatchTerminalPromptToAi({
          runtime: agentRuntime,
          sessionId,
          request: {
            id: crypto.randomUUID(),
            prompt,
            fallbackPrefill,
          },
          onPrefill: (payload) => setAiComposerPrefill(payload),
        })
        if (result.outcome === "sent") return "sent"
        if (result.outcome === "prefilled_busy") {
          setTerminalAiNotice(result.notice)
          return "prefilled"
        }
        if (result.outcome === "prefilled_on_error") {
          setTerminalAiNotice(`未能直接发起执行（${result.error}），已将提问内容填入 AI 输入框`)
          return "error"
        }
        return "prefilled"
      } catch (err: unknown) {
        setError(err instanceof Error ? err.message : String(err))
        return "error"
      }
    },
    [onlineSelected, agentRuntime, sessionId, tab, setError],
  )

  const sendTerminalSelectionToAi = useCallback(
    ({
      selection,
      mode,
      cwd,
      terminalMode,
    }: {
      selection: string
      mode: TerminalAiActionMode
      cwd?: string
      terminalMode: TerminalModeKind
    }) => {
      if (!onlineSelected || !agentRuntime) {
        setError("当前目标离线，无法发送到 AI 助手")
        return
      }
      setError("")
      setTerminalAiNotice("")
      setOpenedAgentRuntime(agentRuntime)
      if (tab !== "ask") setTerminalAiOpen(true)
      void dispatchTerminalAiRequest({
        runtime: agentRuntime,
        sessionId,
        target: onlineSelected,
        request: {
          id: crypto.randomUUID(),
          mode,
          selection,
          cwd,
          terminalMode,
        },
        onPrefill: (payload) => setAiComposerPrefill(payload),
      }).then((result) => {
        if (result.outcome === "prefilled_busy") {
          setTerminalAiNotice(result.notice)
        } else if (result.outcome === "prefilled_on_error") {
          setTerminalAiNotice(`未能直接发起执行（${result.error}），已将选中内容填入 AI 输入框`)
        }
      }).catch((err: unknown) => {
        setError(err instanceof Error ? err.message : String(err))
      })
    },
    [onlineSelected, agentRuntime, sessionId, tab, setError],
  )
  // AI 助手面板切到其他标签只是 hidden，回合仍在执行。这里常驻订阅它的快照，
  // 让「停止 AI 任务」在任何标签页可用，而不是要求用户先切回「AI 助手」。
  const [agentSnapshot, setAgentSnapshot] = useState<AgentSessionSnapshot | null>(null)
  const [vulnImportBusy, setVulnImportBusy] = useState(false)
  const [vulnImportReceipt, setVulnImportReceipt] = useState<{ signature: string; message: string } | null>(null)
  useEffect(() => {
    if (!agentRuntime) { setAgentSnapshot(null); return }
    const read = () => {
      try { setAgentSnapshot(agentRuntime.getSnapshot(sessionId)) } catch { setAgentSnapshot(null) }
    }
    read()
    try { return agentRuntime.subscribe(sessionId, read) } catch { return undefined }
  }, [agentRuntime, sessionId])
  const detectedVulnImport = useMemo(
    () => extractLatestVulnImportDraftsFromItems((agentSnapshot?.items ?? []) as readonly unknown[]),
    [agentSnapshot?.items],
  )
  const commitDetectedVulnImport = useCallback(async () => {
    if (!session || detectedVulnImport.drafts.length === 0 || vulnImportBusy) return
    setVulnImportBusy(true)
    setError("")
    try {
      const [existingList, cmdb] = await Promise.all([
        fetchVulnerabilities(session),
        fetchVulnerabilityCMDBCatalog(),
      ])
      const byFp = new Map(existingList.map((r) => [r.fingerprint.toLowerCase(), r]))
      const bySemantic = new Map(
        existingList
          .map((r) => [buildVulnerabilitySemanticKey(r), r] as const)
          .filter(([k]) => Boolean(k)),
      )
      const seenBatchSemantic = new Set<string>()
      let created = 0
      let updated = 0
      let skippedDup = 0
      let cmdbMatched = 0
      let autoFixed = 0
      let rejectedAggregate = 0
      for (const rawDraft of detectedVulnImport.drafts) {
        const resolved = resolveVulnerabilityDraftWithCMDB(rawDraft, cmdb)
        const draft = resolved.draft
        if (resolved.matchStatus === "matched_exact" || resolved.matchStatus === "matched_alias" || resolved.matchStatus === "matched_machine") {
          cmdbMatched++
        } else if (resolved.matchStatus === "rejected_aggregate") {
          rejectedAggregate++
        }
        if (resolved.warnings.length > 0) autoFixed++

        const semKey = buildVulnerabilitySemanticKey(draft)
        if (semKey && seenBatchSemantic.has(semKey)) {
          skippedDup++
          continue
        }
        if (semKey) seenBatchSemantic.add(semKey)

        const fp = buildVulnerabilityFingerprint({
          title: draft.title,
          cve_id: draft.cve_id,
          asset_name: draft.asset_name,
          endpoint_path: draft.endpoint_path,
        }).toLowerCase()
        const existing = byFp.get(fp) ?? (semKey ? bySemantic.get(semKey) : undefined)
        const res = await upsertVulnerability(
          session,
          {
            ...draft,
            import_session_id: sessionId,
            cluster: draft.cluster || selected?.cluster || "",
            instance: draft.instance || selected?.instance || "",
          },
          {
            existing,
            action: existing ? "ai_import_merged" : "ai_imported",
            note: draft.source_report
              ? `由 AI 对话解析《${draft.source_report}》确认入库${resolved.matchReason ? `（${resolved.matchReason}）` : ""}`
              : "由 AI 对话解析确认入库",
          },
        )
        if (res.mode === "created") created++
        else updated++
      }
      const extras = [
        updated > 0 ? `合并更新 ${updated} 条` : "",
        skippedDup > 0 ? `跳过批内重复 ${skippedDup} 条` : "",
        cmdbMatched > 0 ? `CMDB 自动关联 ${cmdbMatched} 条` : "",
        autoFixed > 0 ? `自动校验纠偏 ${autoFixed} 条` : "",
        rejectedAggregate > 0 ? `拦截异常汇总名 ${rejectedAggregate} 条（请在漏洞管理页补充业务系统）` : "",
      ].filter(Boolean)
      setVulnImportReceipt({
        signature: detectedVulnImport.signature,
        message: `已成功写入漏洞管理库：新增 ${created} 条${extras.length > 0 ? `（${extras.join("，")}）` : ""}。`,
      })
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setVulnImportBusy(false)
    }
  }, [session, detectedVulnImport, vulnImportBusy, sessionId, selected?.cluster, selected?.instance, setError])
  const askExecutionEntries = useMemo(
    () => extractAgentExecutionEntries((agentSnapshot?.items ?? []) as readonly AgentTimelineToolItemLike[]),
    [agentSnapshot?.items],
  )
  const [stoppingAgent, setStoppingAgent] = useState(false)
  const stopAgentTurn = useCallback(async () => {
    if (!agentRuntime || stoppingAgent) return
    setStoppingAgent(true)
    setError("")
    try {
      await agentRuntime.interrupt(sessionId, crypto.randomUUID())
    } catch (err) {
      setError((err as Error).message || "中断 AI 任务失败")
    } finally {
      setStoppingAgent(false)
    }
  }, [agentRuntime, sessionId, stoppingAgent, setError])

  return {
    terminalAiOpen,
    setTerminalAiOpen,
    askTerminalOpen,
    setAskTerminalOpen,
    askTerminalTab,
    setAskTerminalTab,
    askFocusedToolId,
    setAskFocusedToolId,
    aiComposerPrefill,
    setAiComposerPrefill,
    pendingAskPrefill,
    terminalAiNotice,
    setTerminalAiNotice,
    pendingControlPlanePlan,
    deploymentIntent,
    codeWorkspace,
    agentRuntime,
    openedAgentRuntime,
    setOpenedAgentRuntime,
    agentSnapshot,
    vulnImportBusy,
    vulnImportReceipt,
    detectedVulnImport,
    commitDetectedVulnImport,
    askExecutionEntries,
    stoppingAgent,
    stopAgentTurn,
    toggleAskTerminal,
    focusToolInTerminal,
    handleControlPlanePlanConsumed,
    handleForwardPromptToAgent,
    handleComposerPrefillApplied,
    toggleTerminalAi,
    askTerminalAi,
    sendTerminalSelectionToAi,
  }
}
