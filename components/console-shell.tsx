"use client"

import Link from "next/link"
import { Maximize2, Menu, PanelRightClose } from "lucide-react"
import dynamic from "next/dynamic"
import type { AgentSessionRuntime, AgentSessionSnapshot, ComposerPrefill } from "@agent-cloud/agent-ui"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { clearServerSession, fetchTargets, restoreServerSession, sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { AccountMenu } from "@/components/account-menu"
import { isLostGatewaySession } from "@/lib/gateway-auth"
import { randomSession, resolveDefaultGateway, targetClusterAvailable } from "@/lib/gateway"
import { isDemoAllowed } from "@/lib/demo-policy"
import { DEMO_TOKEN } from "@/lib/demo"
import { errorAfterRefresh, reconcileSelected, reconcileTargets, workspaceTargets, type TargetRef, type RefreshTrigger } from "@/lib/console-refresh"
import { assetGet, setDemoAssetsActive } from "@/lib/assets"
import { buildCatalogAssetPrompt, buildManifestResourcePrompt } from "@/lib/asset-agent-link"
import { isNetworkError, resolveConsoleErrorBanners, subscribeNetworkStatus } from "@/lib/network-error"
import { invalidateMonitorOverviewCache } from "@/lib/use-monitor-overview"
import {
  fetchSecurityHeadlineBrief,
  invalidateSecurityBriefCache,
  toSecurityNavBadge,
  type SecurityHeadlineBrief,
} from "@/lib/security/security-brief"
import { CONSOLE_HOME, assetKinds, credentialsDestination, defaultPluginCenterSubTab, targetTabLabel, type AdminTab, type AutomationSubTab, type CatalogKind, type AssetArea, type ConsoleNavEntry, type ConsoleView, type DatabaseCatalogSubTab, type DeploySection, type ExtensionArea, type ExtensionPage, type ImageCatalogSubTab, type ObservabilityArea, type ObservabilityPage, type PluginCenterSubTab, type ResourceMonitorSubTab, type SecurityPage, type SituationSubTab, type TargetTab as Tab } from "@/lib/console-views"
import { returnOriginLabel, type AiFollowUpRequest, type ReturnOrigin } from "@/lib/console-navigation"
import {
  buildVulnerabilityFingerprint,
  buildVulnerabilitySemanticKey,
  extractLatestVulnImportDraftsFromItems,
  fetchVulnerabilities,
  fetchVulnerabilityCMDBCatalog,
  resolveVulnerabilityDraftWithCMDB,
  upsertVulnerability,
} from "@/lib/security/vulnerabilities"
import { buildConsoleSearch, parseConsoleSearch, type ConsoleRouteState } from "@/lib/console-url"
import {
  clearCachedPluginState,
  fetchPluginState,
  readCachedPluginState,
  writeCachedPluginState,
} from "@/lib/plugins/client"
import {
  buildDefaultPluginState,
  canNavigateDestination,
  findPluginView,
  isAdminDestination,
  isPluginEnabled,
  pluginOwningRoute,
} from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { PluginDisabledState } from "./plugins/plugin-disabled-state"
import { PluginErrorBoundary } from "./plugins/plugin-error-boundary"
import {
  browserSessionStorage,
  clearConsoleState,
  clearSelection,
  commandJournal,
  consoleScopeKey,
  loadSelection,
  restoreSelection,
  saveSelection,
} from "@/lib/console-persistence"
import type { StorageLike } from "@/lib/console-persistence"
import { interruptedBannerNotices, interruptedBannerView } from "@/lib/interrupted-banner"
import { installJournalUnloadHandlers } from "@/lib/unload-journal"
import type { ChangelogRelease } from "@/lib/changelog"
import {
  autoOpenDecision,
  hasUnseenVersions,
  localDay,
  readWhatsNewState,
  recordLastVersion,
  setQuietDay,
} from "@/lib/whats-new"
import { ConnectScreen } from "./connect-screen"
import { TargetSwitcher } from "./target-switcher"
import { TerminalPanel } from "./terminal-panel"
import { AgentTerminalPane, type AgentTerminalTab } from "./agent-terminal-pane"
import { navigationBlocker, nextTerminalPrefill, pageNavigationBlocker, prefillToApply, targetSwitchBlocker, TERMINAL_RUNNING_MESSAGE, type TerminalPrefill } from "@/lib/shell-blocks"
import { dispatchTerminalAiRequest, dispatchTerminalPromptToAi, type TerminalAiActionMode, type TerminalModeKind } from "@/lib/terminal-ai"
import { createDoopsAgentUiRuntime, isDoopsAgentSessionBusy } from "@/lib/agent-ui-runtime"
import type { ControlPlaneAIPlanResponse } from "@/lib/control-plane-ai"
import { extractAgentExecutionEntries, type AgentTimelineToolItemLike } from "@/lib/agent-execution-stream"
import { agentBusyView } from "@/lib/agent-busy-banner"
import { createDoopsCodeWorkspace } from "@/lib/agent-code-workspace"
import type { AdminGrantFilterContext } from "@/lib/authorization-links"
import type { CredentialType } from "@/lib/credentials"
import { AuditPanel } from "./audit-panel"
import { CredentialPanel } from "./credential-panel"
import { ResourceCatalogPanel, resourceAddress, type CatalogRow } from "./resource-catalog-panel"
import { AssetInventory, assetReturnLabel, type AssetPage } from "./asset-inventory"
import { PluginCenterPanel } from "./plugins/plugin-center-panel"
import { ObservabilityHub, observabilityReturnLabel } from "./observability-hub"
import { AgentDirectory } from "./agent-asset-scope"
import { AgentOverviewPanel } from "./agent-overview-panel"
import { DashboardPanel } from "./dashboard-panel"
import { DeployView } from "./deploy-view"
import { ConsoleNav } from "./console-nav"
import { SessionInput } from "./session-input"
import { OnboardingGuide } from "./onboarding-guide"
import { WhatsNewDialog, type WhatsNewMode } from "./whats-new-dialog"
import { Button, ConsolePage, ConsoleSubBar, SegmentedControl, SplitResizeHandle, StatusBanner } from "./ui"
import {
  SparkIcon,
  HistoryIcon,
  ServerIcon,
  HelpIcon,
} from "./icons"
import { BrandLockup } from "./brand"

const AgentUiPanel = dynamic(() => import("./agent-ui-panel").then((module) => module.AgentUiPanel), {
  loading: () => <div role="status" className="flex h-full items-center justify-center text-sm text-muted-foreground">正在加载 AI 助手...</div>,
})

const AdminConsole = dynamic(() => import("./admin-console").then((module) => module.AdminConsole), {
  loading: () => <div role="status" className="flex h-full items-center justify-center p-6 text-sm text-muted-foreground">正在加载平台管理…</div>,
})

const pluginPanelLoading = (label: string) => () => (
  <div role="status" className="flex min-h-48 items-center justify-center p-6 text-sm text-muted-foreground">
    正在加载{label}…
  </div>
)

// PLG-01 Q2: L1 built-in plugin views are code-split via next/dynamic so
// disabled plugins never download their panel chunks on initial /console load.
const AutomationPanel = dynamic(() => import("./automation-panel").then((m) => m.AutomationPanel), { loading: pluginPanelLoading("自动化工作台") })
const FilesPanel = dynamic(() => import("./files-panel").then((m) => m.FilesPanel), { loading: pluginPanelLoading("文件库") })
const DatabasePanel = dynamic(() => import("./database-panel").then((m) => m.DatabasePanel), { loading: pluginPanelLoading("数据库工作台") })
const DatabaseCompare = dynamic(() => import("./database-compare").then((m) => m.DatabaseCompare), { loading: pluginPanelLoading("数据库差异检查") })
const WebsitePanel = dynamic(() => import("./website-panel").then((m) => m.WebsitePanel), { loading: pluginPanelLoading("网站工作台") })
const K8sPanel = dynamic(() => import("./k8s-panel").then((m) => m.K8sPanel), { loading: pluginPanelLoading("Kubernetes 面板") })
const ImagePanel = dynamic(() => import("./image-panel").then((m) => m.ImagePanel), { loading: pluginPanelLoading("镜像工作台") })
const ImageLedgerPanel = dynamic(() => import("./image-ledger-panel").then((m) => m.ImageLedgerPanel), { loading: pluginPanelLoading("镜像台账") })
const SkillPluginHost = dynamic(() => import("./plugins/skill-plugin-host").then((m) => m.SkillPluginHost), { loading: pluginPanelLoading("声明式插件工作台") })
const SecurityCenterHub = dynamic(() => import("./security/security-center-hub").then((m) => m.SecurityCenterHub), { loading: pluginPanelLoading("DoSecurity 安全中心") })


const GW_KEY = "doops.gateway"
const LEGACY_DEMO_KEY = "doops.demo"
const ONBOARD_KEY = "doops.onboarded"
const SPLIT_RATIO_KEY = "doops.console.splitRightPct"
const DEMO_ENABLED = isDemoAllowed()

// 「更新内容」的已读版本和「今天不再弹出」只写本机 localStorage。隐私模式或禁用
// 存储时访问会抛错，按首次访问处理：手动入口仍然可用，只是每次都不弹出。
function browserLocalStorage(): StorageLike | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage
  } catch {
    return null
  }
}

// Gateway 地址和引导状态只是便利项：存储不可用时照常登录和使用，只是不记住。
function readLocal(key: string): string | null {
  try { return browserLocalStorage()?.getItem(key) ?? null } catch { return null }
}
function writeLocal(key: string, value: string) {
  try { browserLocalStorage()?.setItem(key, value) } catch { /* not persisted */ }
}
function removeLocal(key: string) {
  try { browserLocalStorage()?.removeItem(key) } catch { /* nothing to remove */ }
}

type WhatsNewOpen = {
  mode: WhatsNewMode
  /** The version seen before this open; the dialog's "since" range starts after it. */
  sinceVersion: string | null
  /** Whether newer versions existed before this open, for the default range. */
  hasUnseen: boolean
}

export function ConsoleShell({ changelog = [] }: { changelog?: ChangelogRelease[] }) {
  const [mobileNavOpen, setMobileNavOpen] = useState(false)
  const [session, setSession] = useState<Session | null>(null)
  setDemoAssetsActive(Boolean(session?.demo))
  useEffect(() => () => setDemoAssetsActive(false), [])
  const [defaultGateway, setDefaultGateway] = useState("")
  const [targets, setTargets] = useState<Target[]>([])
  const [registered, setRegistered] = useState<TargetRef[]>([])
  const [directoryError, setDirectoryError] = useState("")
  const directory = useMemo(() => workspaceTargets(targets, registered), [targets, registered])
  const latestRefresh = useRef(0)
  const refreshing = useRef(false)
  const [selected, setSelected] = useState<Target | null>(null)
  const onlineSelected = selected?.status === "offline" ? null : selected
  const clusterAvailable = targetClusterAvailable(selected)
  const [sessionId, setSessionId] = useState(randomSession())
  const [pluginAskSessionId, setPluginAskSessionId] = useState<string | null>(null)
  const askSessionId = pluginAskSessionId ?? sessionId
  const [tab, setTab] = useState<Tab>("overview")
  const [tasksSub, setTasksSub] = useState<AutomationSubTab>("schedules")
  const [tasksRunId, setTasksRunId] = useState("")
  const [filesInitialPath, setFilesInitialPath] = useState<string | null>(null)
  const [adminTab, setAdminTab] = useState<AdminTab | undefined>(undefined)
  const [adminGrantContext, setAdminGrantContext] = useState<AdminGrantFilterContext | null>(null)
  const [skillTargetFocus, setSkillTargetFocus] = useState("")
  const [terminalPrefill, setTerminalPrefill] = useState<TerminalPrefill | null>(null)
  // 终端标签按需挂载；记录已消费的 nonce，避免重新进入终端时再次预填旧命令。
  const [consumedPrefillNonce, setConsumedPrefillNonce] = useState(0)
  const [terminalAiOpen, setTerminalAiOpen] = useState(false)
  const [askTerminalOpen, setAskTerminalOpen] = useState(false)
  const [askTerminalTab, setAskTerminalTab] = useState<AgentTerminalTab>("log")
  const [askFocusedToolId, setAskFocusedToolId] = useState<string | undefined>(undefined)
  const [splitRightPct, setSplitRightPct] = useState(45)
  const splitContainerRef = useRef<HTMLDivElement | null>(null)
  const [aiComposerPrefill, setAiComposerPrefill] = useState<ComposerPrefill | undefined>(undefined)
  const pendingAskPrefill = useRef<{ targetKey: string; sessionId: string; text: string; autoSend?: boolean } | null>(null)
  const [terminalAiNotice, setTerminalAiNotice] = useState("")
  const terminalRunning = useRef(false)
  const [view, setView] = useState<ConsoleView>(CONSOLE_HOME)
  const runInTerminal = useCallback((command: string, options?: { run?: boolean }) => {
    if (terminalRunning.current) { setError(TERMINAL_RUNNING_MESSAGE); return }
    setTerminalPrefill((previous) => nextTerminalPrefill(previous, command, options))
    // 在「AI 助手」页时留在对话左侧，直接展开右侧交互终端，不再强制跳转离开对话上下文。
    if (view === "console" && tab === "ask" && onlineSelected) {
      setAskTerminalOpen(true)
      setAskTerminalTab("pty")
      return
    }
    setTab("terminal")
  }, [onlineSelected, tab, view])
  const toggleAskTerminal = useCallback(() => {
    setAskTerminalOpen((prev) => !prev)
  }, [])
  const focusToolInTerminal = useCallback((toolId: string) => {
    setAskFocusedToolId(toolId)
    setAskTerminalOpen(true)
    setAskTerminalTab("log")
  }, [])
  const handleSplitRightPctChange = useCallback((nextPct: number) => {
    setSplitRightPct(nextPct)
    writeLocal(SPLIT_RATIO_KEY, String(nextPct))
  }, [])
  useEffect(() => {
    const saved = Number(readLocal(SPLIT_RATIO_KEY))
    if (Number.isFinite(saved) && saved >= 28 && saved <= 68) {
      setSplitRightPct(Math.round(saved))
    }
  }, [])
  const pendingHomeTab = useRef<Tab | null>(null)
  const [deploySection, setDeploySection] = useState<DeploySection>("onboard")
  // 没有可用的在线目标时点了资产入口，就在目标选择器上就地说明原因。
  const [needsTarget, setNeedsTarget] = useState(false)
  const [catalogKind, setCatalogKind] = useState<CatalogKind>("database")
  const [databaseCatalogView, setDatabaseCatalogView] = useState<DatabaseCatalogSubTab>("catalog")
  const [imageCatalogSub, setImageCatalogSub] = useState<ImageCatalogSubTab>("projects")
  const [compareReturnTarget, setCompareReturnTarget] = useState(false)
  const [activePluginId, setActivePluginId] = useState<string>("")
  const [catalogContext, setCatalogContext] = useState<{row: CatalogRow; targetKey: string; sessionId: string; scope:string} | null>(null)
  const [websiteLaunchDomain, setWebsiteLaunchDomain] = useState("")
  const [assetNamespace, setAssetNamespace] = useState("")
  const [auditOperationId, setAuditOperationId] = useState("")
  const [credentialLaunch, setCredentialLaunch] = useState<{
    nonce: number
    initialView: "target" | "managed"
    focusType?: CredentialType
    returnTo?: { view: ConsoleView; tab: Tab; deploySection?: DeploySection; catalogKind?: CatalogKind; label: string; description: string }
  } | null>(null)
  const [agentReconnectNonce, setAgentReconnectNonce] = useState(0)
  const [automationFocusScheduleId, setAutomationFocusScheduleId] = useState("")
  type OriginContext = ReturnOrigin
  const [assetOrigin, setAssetOrigin] = useState<{ origin: OriginContext; targetKey: string; scope: string } | null>(null)
  const [assetPage, setAssetPage] = useState<AssetPage>({ section: "machines" })
  const [observabilityPage, setObservabilityPage] = useState<ObservabilityPage>({ section: "board" })
  const [securityPage, setSecurityPage] = useState<SecurityPage>({ section: "overview" })
  const [extensionPage, setExtensionPage] = useState<ExtensionPage>({ section: "plugins" })
  const [pluginState, setPluginState] = useState<PluginStateResponse | null>(null)
  const [pluginStatus, setPluginStatus] = useState<"loading" | "ready" | "unsupported" | "error">("loading")
  const [pluginError, setPluginError] = useState("")
  const [pluginNetworkError, setPluginNetworkError] = useState(false)
  const [securityBrief, setSecurityBrief] = useState<SecurityHeadlineBrief | null>(null)
  const [securityBriefTick, setSecurityBriefTick] = useState(0)
  const pluginEtagRef = useRef("")
  const activeMountedPluginRef = useRef<string | null>(null)
  const pluginStateRef = useRef<PluginStateResponse | null>(null)
  pluginStateRef.current = pluginState
  // 资产登记记忆上次打开的分节。
  const lastLedger = useRef<AssetPage>({ section: "machines" })
  const urlInitializedRef = useRef(false)
  const poppingHistoryRef = useRef(false)
  const routeRef = useRef({
    view,
    tab,
    tasksSub,
    tasksRunId: tasksRunId || undefined,
    adminTab,
    assetPage,
    observabilityPage,
    securityPage: view === "security" ? securityPage : undefined,
    extensionPage,
    deploySection,
    catalogKind,
    catalogSub: catalogKind === "database" && databaseCatalogView === "compare" ? ("compare" as DatabaseCatalogSubTab) : undefined,
    imageCatalogSub: catalogKind === "image" && imageCatalogSub !== "projects" ? imageCatalogSub : undefined,
    pluginId: activePluginId || undefined,
  })
  routeRef.current = {
    view,
    tab,
    tasksSub,
    tasksRunId: tasksRunId || undefined,
    adminTab,
    assetPage,
    observabilityPage,
    securityPage: view === "security" ? securityPage : undefined,
    extensionPage,
    deploySection,
    catalogKind,
    catalogSub: catalogKind === "database" && databaseCatalogView === "compare" ? ("compare" as DatabaseCatalogSubTab) : undefined,
    imageCatalogSub: catalogKind === "image" && imageCatalogSub !== "projects" ? imageCatalogSub : undefined,
    pluginId: activePluginId || undefined,
  }
  const [authLoading, setAuthLoading] = useState(true)
  const [disconnecting, setDisconnecting] = useState(false)
  const [skillRunning, setSkillRunning] = useState(false)
  const [terminalCmdRunning, setTerminalCmdRunning] = useState(false)
  const [terminalMounted, setTerminalMounted] = useState(false)
  const onTerminalRunningChange = useCallback((running: boolean) => {
    terminalRunning.current = running
    setTerminalCmdRunning(running)
    if (!running) setError((current) => current === TERMINAL_RUNNING_MESSAGE ? "" : current)
  }, [])
  useEffect(() => {
    if (!selected) {
      setTerminalMounted(false)
      return
    }
    if (view === "console" && tab === "terminal") {
      setTerminalMounted(true)
    }
  }, [selected, tab, view])
  // Read by the popstate listener, which outlives the render that registered it.
  const navLock = useRef({ skillRunning, execRunning: false })
  navLock.current = { skillRunning, execRunning: false }
  const navLockMessage = useRef("")
  useEffect(() => {
    if (!skillRunning && !terminalCmdRunning) setError((current) => current && current === navLockMessage.current ? "" : current)
  }, [skillRunning, terminalCmdRunning])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  // A failed target poll is shown apart from operation errors and clears itself
  // on the next successful poll.
  const [targetsError, setTargetsError] = useState("")
  const [targetsNetworkError, setTargetsNetworkError] = useState(false)
  // Shown once when a reload could not return to the target this tab had.
  const [restoreNotice, setRestoreNotice] = useState("")
  // The Gateway + user whose saved selection has been restored in this tab.
  const restoredScope = useRef("")
  // Commands an earlier page started and never saw end, shown once in the
  // terminal. They are reported, never replayed.
  const [interruptedNotices, setInterruptedNotices] = useState<string[]>([])
  // True while the browser reports it is offline; the banner goes away on its
  // own when the connection comes back. Nothing is retried automatically.
  const [offline, setOffline] = useState(false)
  const [showGuide, setShowGuide] = useState(false)
  // The release the built console shows. The server passes the parsed
  // CHANGELOG.md down, so the dialog has no fetch of its own.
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
  const agentRuntime = useMemo(() => {
    if (!session || !onlineSelected || !codeWorkspace) return null
    return createDoopsAgentUiRuntime({
      session,
      target: onlineSelected,
      sessionId,
      codeWorkspace,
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
  }, [session, onlineSelected?.cluster, onlineSelected?.instance, sessionId, codeWorkspace])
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
    const activeAskSession = pluginAskSessionId || sessionId
    if (pending && pending.targetKey === selected?.key && pending.sessionId === activeAskSession) {
      if (pending.autoSend && agentRuntime) {
        pendingAskPrefill.current = null
        setOpenedAgentRuntime(agentRuntime)
        void dispatchTerminalPromptToAi({
          runtime: agentRuntime,
          sessionId: activeAskSession,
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
          sessionId: activeAskSession,
          text: pending.text,
          mode: "append",
        })
      }
    } else if (!pending) {
      setAiComposerPrefill(undefined)
    }
    setTerminalAiNotice("")
    setAskFocusedToolId(undefined)
  }, [selected?.key, sessionId, pluginAskSessionId, agentRuntime])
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
    [onlineSelected, agentRuntime, sessionId, tab],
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
    [onlineSelected, agentRuntime, sessionId, tab],
  )
  // AI 助手面板切到其他标签只是 hidden，回合仍在执行。这里常驻订阅它的快照，
  // 让「停止 AI 任务」在任何标签页可用，而不是要求用户先切回「AI 助手」。
  const [agentSnapshot, setAgentSnapshot] = useState<AgentSessionSnapshot | null>(null)
  const [vulnImportBusy, setVulnImportBusy] = useState(false)
  const [vulnImportReceipt, setVulnImportReceipt] = useState<{ signature: string; message: string } | null>(null)
  const activeAgentSessionId = pluginAskSessionId || sessionId
  useEffect(() => {
    if (!agentRuntime) { setAgentSnapshot(null); return }
    const read = () => {
      try { setAgentSnapshot(agentRuntime.getSnapshot(activeAgentSessionId)) } catch { setAgentSnapshot(null) }
    }
    read()
    try { return agentRuntime.subscribe(activeAgentSessionId, read) } catch { return undefined }
  }, [agentRuntime, activeAgentSessionId])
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
            import_session_id: activeAgentSessionId,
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
  }, [session, detectedVulnImport, vulnImportBusy, activeAgentSessionId, selected?.cluster, selected?.instance])
  const askExecutionEntries = useMemo(
    () => extractAgentExecutionEntries((agentSnapshot?.items ?? []) as readonly AgentTimelineToolItemLike[]),
    [agentSnapshot?.items],
  )
  const handleAskPtyPrefillHandled = useCallback((nonce: number) => {
    setConsumedPrefillNonce((prev) => Math.max(prev, nonce))
  }, [])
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
  }, [agentRuntime, sessionId, stoppingAgent])

  useEffect(() => {
    if (typeof window === "undefined") return
    const saved = readLocal(GW_KEY)
    setDefaultGateway(resolveDefaultGateway(saved, window.location.origin))
    if (!DEMO_ENABLED) {
      removeLocal(LEGACY_DEMO_KEY)
    }
    // 演示模式只允许本地开发通过 URL 显式开启，不持久化 mock 会话。
    const params = new URLSearchParams(window.location.search)
    const wantsDemo = DEMO_ENABLED && params.get("demo") === "1"
    if (wantsDemo) {
      // ?demo=1&role=user 模拟普通用户界面，默认仍是管理员界面。
      const demoAdmin = params.get("role") !== "user"
      setSession({ gateway: "demo://local", token: DEMO_TOKEN, username: "演示用户", demo: true, isAdmin: demoAdmin })
      if (readLocal(ONBOARD_KEY) !== "1") setShowGuide(true)
      setAuthLoading(false)
      return
    }

    let active = true
    void restoreServerSession()
      .then((restored) => {
        if (!active || !restored) return
        writeLocal(GW_KEY, restored.gateway)
        setDefaultGateway(restored.gateway)
        setSession(restored)
      })
      .catch((err) => {
        if (active) setError(`登录会话恢复失败，请重新连接 Gateway：${(err as Error).message}`)
      })
      .finally(() => {
        if (active) setAuthLoading(false)
      })
    return () => {
      active = false
    }
  }, [])

  // The 10-second poll is a background refresh: it keeps unchanged target
  // objects and leaves an operation error on screen. Only a refresh the user
  // asks for clears it.
  const refresh = useCallback(async (trigger: RefreshTrigger = "user") => {
    if (!session) return
    if (refreshing.current && trigger === "background") return
    refreshing.current = true
    const request = ++latestRefresh.current
    setLoading(true)
    setError((current) => errorAfterRefresh(current, trigger))
    try {
      const [t, catalog] = await Promise.all([
        fetchTargets(session),
        session.demo ? Promise.resolve({ targets: [], error: "" }) :
          assetGet<{ targets: TargetRef[] }>("workspace", new URLSearchParams({ view: "directory" }))
            .then(({ targets }) => ({ targets, error: "" }), (err: Error) => ({ targets: [], error: err.message })),
      ])
      if (request !== latestRefresh.current) return
      setRegistered(catalog.targets)
      setDirectoryError(catalog.error)
      setTargets((previous) => reconcileTargets(previous, t))
      setTargetsError("")
      setTargetsNetworkError(false)
      setOffline(false)
      const available = workspaceTargets(t, catalog.targets)
      const scopeKey = consoleScopeKey(session)
      if (restoredScope.current !== scopeKey) {
        restoredScope.current = scopeKey
        const restored = restoreSelection(loadSelection(browserSessionStorage(), session), available)
        setSelected(restored.selected)
        if (restored.sessionId) setSessionId(restored.sessionId)
        setRestoreNotice(restored.notice)
        const interrupted = commandJournal.takeInterrupted(session)
        if (interrupted.length) {
          setInterruptedNotices(interruptedBannerNotices(interrupted, restored))
          if (restored.selected) setTab("terminal")
        }
      } else {
        setSelected(cur => reconcileSelected(cur, terminalRunning.current ? t : available, terminalRunning.current))
      }
    } catch (err) {
      if (request !== latestRefresh.current) return
      if (isLostGatewaySession(err)) {
        try {
          if (!session.demo) await clearServerSession()
        } catch {
          // Cookie clear is best-effort; the session is already unusable.
        }
        setSession(null)
        setTargets([])
        setSelected(null)
        setRegistered([])
        setDirectoryError("")
        setTargetsError("")
        setTargetsNetworkError(false)
        setError((err as Error).message || "登录已过期，请重新登录")
        return
      }
      setTargetsError((err as Error).message)
      setTargetsNetworkError(isNetworkError(err))
    } finally {
      if (request === latestRefresh.current) {
        refreshing.current = false
        setLoading(false)
      }
    }
  }, [session])

  useEffect(() => {
    if (!session) return
    refresh("user")
    const id = setInterval(() => refresh("background"), 10000)
    return () => { clearInterval(id); latestRefresh.current++ }
  }, [session, refresh])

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
  }, [session])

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

  const clearInterruptedNotices = useCallback(() => setInterruptedNotices([]), [])

  useEffect(() => {
    if (!session || !sessionIsAdmin(session) || !pluginState || !isPluginEnabled(pluginState, "doops.security")) {
      setSecurityBrief(null)
      return
    }
    const ctrl = new AbortController()
    let alive = true
    void fetchSecurityHeadlineBrief(session, pluginState, ctrl.signal, {
      force: securityBriefTick > 0,
    }).then((brief) => {
      if (alive && !ctrl.signal.aborted) {
        setSecurityBrief(brief)
      }
    })
    return () => {
      alive = false
      ctrl.abort()
    }
  }, [session, pluginState, securityBriefTick])

  const securityNavBadge = useMemo(() => toSecurityNavBadge(securityBrief), [securityBrief])

  useEffect(() => {
    setOffline(typeof navigator !== "undefined" && navigator.onLine === false)
    return subscribeNetworkStatus(window, (online) => {
      setOffline(!online)
      if (online) {
        void refresh("background")
        void refreshPlugins()
      }
    })
  }, [refresh, refreshPlugins])

  // A reload or close aborts the /api/rpc stream, which ends a running command
  // on the target. Warn while one runs; the unloading flag must be set in
  // beforeunload, because Chrome ends the aborted stream before pagehide.
  useEffect(() => installJournalUnloadHandlers(window, commandJournal), [])

  // Only the target key and session id are kept, never output or tokens.
  useEffect(() => {
    if (!session || !selected || restoredScope.current !== consoleScopeKey(session)) return
    saveSelection(browserSessionStorage(), session, { targetKey: selected.key, sessionId })
  }, [session, selected?.key, sessionId])

  const applyParsedRoute = useCallback((parsed: ConsoleRouteState) => {
    const actorAdmin = session ? sessionIsAdmin(session) : false
    const defaultTasksSub: AutomationSubTab = parsed.tasksRunId ? "runs" : actorAdmin ? "schedules" : "bg"
    const nextTasksSub =
      !actorAdmin && parsed.tasksSub === "schedules"
        ? "bg"
        : (parsed.tasksSub ?? defaultTasksSub)

    const nextObservabilityPage: ObservabilityPage =
      !actorAdmin && parsed.observabilityPage.section === "monitor" && parsed.observabilityPage.sub !== "target"
        ? {
            ...parsed.observabilityPage,
            sub: "target",
            ...(parsed.observabilityPage.targetKey || !selected ? {} : { targetKey: selected.key }),
          }
        : parsed.observabilityPage.section === "monitor" && parsed.observabilityPage.sub === "target" && !parsed.observabilityPage.targetKey && selected
          ? { ...parsed.observabilityPage, targetKey: selected.key }
          : parsed.observabilityPage

    const nextExtensionPage: ExtensionPage = parsed.extensionPage

    setView(parsed.view)
    setTab(parsed.tab)
    setTasksSub(nextTasksSub)
    setTasksRunId(parsed.tasksRunId ?? "")
    setAdminTab(parsed.adminTab)
    setAssetPage(parsed.assetPage)
    setObservabilityPage(nextObservabilityPage)
    setSecurityPage(parsed.securityPage ?? { section: "overview" })
    setExtensionPage(nextExtensionPage)
    setDeploySection(parsed.deploySection)
    setCatalogKind(parsed.catalogKind)
    setDatabaseCatalogView(parsed.catalogKind === "database" ? (parsed.catalogSub ?? "catalog") : "catalog")
    setImageCatalogSub(
      parsed.catalogKind === "image"
        ? (!actorAdmin && (parsed.imageCatalogSub === "registries" || parsed.imageCatalogSub === "schedules")
            ? "projects"
            : (parsed.imageCatalogSub ?? "projects"))
        : "projects",
    )
    setActivePluginId(parsed.pluginId ?? "")
  }, [selected, session])

  // Sync in-console route state with URL query params and browser Back/Forward history.
  useEffect(() => {
    if (!session || typeof window === "undefined") return
    if (!urlInitializedRef.current) {
      urlInitializedRef.current = true
      const initial = parseConsoleSearch(window.location.search)
      poppingHistoryRef.current = true
      applyParsedRoute(initial)
      if (!selected && initial.view === "console" && initial.tab !== "credentials") {
        pendingHomeTab.current = initial.tab
      }
      return
    }
    if (poppingHistoryRef.current) {
      poppingHistoryRef.current = false
      return
    }
    const nextSearch = buildConsoleSearch(window.location.search, {
      view,
      tab,
      tasksSub,
      tasksRunId: tasksRunId || undefined,
      adminTab,
      assetPage,
      observabilityPage,
      securityPage: view === "security" ? securityPage : undefined,
      extensionPage,
      deploySection,
      catalogKind,
      catalogSub: catalogKind === "database" && databaseCatalogView === "compare" ? "compare" : undefined,
      imageCatalogSub: catalogKind === "image" && imageCatalogSub !== "projects" ? imageCatalogSub : undefined,
      pluginId: activePluginId || undefined,
    })
    if (nextSearch !== window.location.search) {
      window.history.pushState(null, "", `${window.location.pathname}${nextSearch}`)
    }
  }, [session, view, tab, tasksSub, tasksRunId, adminTab, assetPage, observabilityPage, securityPage, extensionPage, deploySection, catalogKind, databaseCatalogView, imageCatalogSub, activePluginId, applyParsedRoute, selected])

  useEffect(() => {
    if (!session || typeof window === "undefined") return
    function onPopState() {
      const blocker = pageNavigationBlocker(navLock.current)
      if (blocker) {
        navLockMessage.current = blocker
        setError(blocker)
        const lockedSearch = buildConsoleSearch(window.location.search, routeRef.current)
        window.history.pushState(null, "", `${window.location.pathname}${lockedSearch}`)
        return
      }
      const parsed = parseConsoleSearch(window.location.search)
      poppingHistoryRef.current = true
      setError("")
      applyParsedRoute(parsed)
    }
    window.addEventListener("popstate", onPopState)
    return () => window.removeEventListener("popstate", onPopState)
  }, [session, applyParsedRoute])

  // Deep links like /console?view=admin(&tab=users) render AdminConsole inline
  // inside the unified console shell for platform admins, while non-admins see
  // an explicit permission banner instead of silently landing on Home.

  function handleConnected(s: Session) {
    urlInitializedRef.current = true
    setView(CONSOLE_HOME)
    setTab("overview")
    setTasksSub(sessionIsAdmin(s) ? "schedules" : "bg")
    pendingHomeTab.current = null
    setDatabaseCatalogView("catalog")
    setImageCatalogSub("projects")
    setCompareReturnTarget(false)
    setAssetPage({ section: "machines" })
    setObservabilityPage({ section: "board" })
    setSecurityPage({ section: "overview" })
    setExtensionPage({ section: "plugins" })
    setAssetOrigin(null)
    invalidateMonitorOverviewCache()
    if (!s.demo) {
      writeLocal(GW_KEY, s.gateway)
      removeLocal(LEGACY_DEMO_KEY)
    }
    setSession(s)
    if (readLocal(ONBOARD_KEY) !== "1") setShowGuide(true)
  }

  function closeGuide() {
    setShowGuide(false)
    writeLocal(ONBOARD_KEY, "1")
  }

  function logout(force = false) {
    if (!force && blockTerminalSwitch()) return
    if (disconnecting) return
    setDisconnecting(true)
    const current = session
    void (async () => {
      try {
        if (!current?.demo) await clearServerSession()
        setError("")
      } catch (err) {
        setError((err as Error).message)
      } finally {
        removeLocal(LEGACY_DEMO_KEY)
        if (current) {
          clearConsoleState(browserSessionStorage(), current)
          clearCachedPluginState(browserSessionStorage(), current)
        }
        invalidateMonitorOverviewCache()
        pluginEtagRef.current = ""
        activeMountedPluginRef.current = null
        setPluginState(null)
        setPluginStatus("loading")
        setPluginError("")
        setActivePluginId("")
        urlInitializedRef.current = false
        restoredScope.current = ""
        setRestoreNotice("")
        setInterruptedNotices([])
        setSession(null)
        setTargets([])
        setSelected(null)
        setRegistered([])
        setDirectoryError("")
        setCredentialLaunch(null)
        setDisconnecting(false)
      }
    })()
  }

  function openAssetPage(next: AssetPage) {
    lastLedger.current = next
    setAssetPage(next)
  }

  // 仅真正依赖在线目标执行的发布动作（工作负载发布 / 升级 Agent）拦截无在线目标导航；
  // 平台级资产登记、监控中心、自动化与扩展中心均读取 Gateway 持久化状态，无在线 Agent 也可进入。
  function blockMissingOnlineTarget(destination: ConsoleNavEntry["destination"]): boolean {
    if (
      destination.view === "deploy" &&
      destination.section === "upgrade" &&
      !onlineSelected
    ) {
      setNeedsTarget(true)
      return true
    }
    return false
  }

  // 资产登记（CMDB）记忆上次打开的分节。
  function openAssetArea(area: AssetArea): void {
    if (view !== "assets" && blockTerminalSwitch()) return
    setError("")
    setNeedsTarget(false)
    setAssetOrigin(null)
    setView("assets")
    if (area === "machines") return openAssetPage({ section: "machines" })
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

  function navigateDestination(destination: ConsoleNavEntry["destination"]) {
    const check = canNavigateDestination(destination, pluginState, {
      kubernetesAvailable: selected?.kubernetes_available,
      isAdmin: session ? sessionIsAdmin(session) : false,
      targetMode: selected?.mode,
    })
    if (!check.ok) {
      setError(check.reason)
      return
    }
    if (destination.view === CONSOLE_HOME) return openView(CONSOLE_HOME)
    if (blockMissingOnlineTarget(destination)) return
    if (destination.view === "assets") {
      openAssetArea(destination.area)
      return
    }
    if (destination.view === "observability") {
      openObservabilityArea(destination.area, {
        monitorSub: destination.monitorSub,
        situationSub: destination.situationSub,
        targetKey: destination.targetKey,
      })
      return
    }
    if (destination.view === "security") {
      if (view !== "security" && blockTerminalSwitch()) return
      setError("")
      setNeedsTarget(false)
      setAssetOrigin(null)
      setSecurityPage({ section: destination.area ?? "overview" })
      setView("security")
      return
    }
    if (destination.view === "extensions") {
      openPluginCenter({
        sub: destination.sub,
        slug: destination.slug,
      })
      return
    }
    if (destination.view === "deploy") {
      openView("deploy")
      return setDeploySection(destination.section)
    }
    if (destination.view === "admin") {
      if (session && sessionIsAdmin(session)) {
        openView("admin")
      }
      return
    }
    if (destination.view === "catalog") {
      if (blockTerminalSwitch()) return
      setCredentialLaunch(null)
      setCompareReturnTarget(false)
      setCatalogKind(destination.kind)
      setDatabaseCatalogView(destination.kind === "database" && destination.sub === "compare" ? "compare" : "catalog")
      setImageCatalogSub(
        destination.kind === "image" &&
        destination.sub &&
        destination.sub !== "catalog" &&
        destination.sub !== "compare"
          ? destination.sub
          : "projects",
      )
      return openView("catalog")
    }
    if (destination.view === "plugin") {
      if (view !== "plugin" && blockTerminalSwitch()) return
      setError("")
      setNeedsTarget(false)
      setCompareReturnTarget(false)
      setActivePluginId(destination.pluginId)
      setView("plugin")
      return
    }
    if (destination.tab === "monitor") {
      openObservabilityArea("monitor", { monitorSub: "target", targetKey: selected?.key })
      return
    }
    openView("console")
    if (selected) {
      selectTab(destination.tab)
      return
    }
    // With no target picked the workspace shows the Agent directory. Keep the
    // tool highlighted so the click visibly lands, and remember it for the
    // target the user picks next.
    pendingHomeTab.current = destination.tab
    setTab(destination.tab)
  }

  function navigateEntry(entry: ConsoleNavEntry) {
    navigateDestination(entry.destination)
  }

  // Switching views clears the operation error, like a refresh the user asked for.
  function openView(next: typeof view) {
    if (next !== view && blockPageSwitch()) return
    if (next !== view) {
      pendingHomeTab.current = null
      if (next !== "admin") setAdminTab(undefined)
      if (next !== "console") setCredentialLaunch(null)
      if (next !== "catalog") setCompareReturnTarget(false)
      if (next === "assets") {
        openAssetPage(
          session &&
            assetOrigin?.scope === consoleScopeKey(session) &&
            assetOrigin.targetKey === selected?.key &&
            assetOrigin.origin.view === "assets"
            ? assetOrigin.origin.page
            : lastLedger.current,
        )
      }
      setAssetOrigin(null)
    }
    if (next === "deploy" && view !== "deploy") {
      setDeploySection(isAdmin ? "onboard" : "cicd")
    }
    setError("")
    setNeedsTarget(false)
    setView(next)
  }

  function openAgentSetup() {
    if (session && sessionIsAdmin(session)) {
      setAdminTab("onboard")
      openView("admin")
      return
    }
    openView("deploy")
    setDeploySection("onboard")
  }

  // 普通页签/视图切换：终端面板在命令执行期间保持后台挂载不卸载，仅拦截仍按页签卸载的普通面板。
  function blockPageSwitch() {
    const blocker = pageNavigationBlocker({ skillRunning, execRunning: false })
    if (!blocker) return false
    navLockMessage.current = blocker
    setError(blocker)
    return true
  }

  // 切换目标或会话会重挂载终端面板，终端有命令仍在执行时先拦截提示。
  function blockTerminalSwitch() {
    const blocker = navigationBlocker({ terminalRunning: terminalRunning.current, skillRunning, execRunning: false })
    if (!blocker) return false
    navLockMessage.current = blocker
    setError(blocker)
    return true
  }

  function selectTab(next: Tab) {
    if (next === "monitor") {
      openObservabilityArea("monitor", { monitorSub: "target", targetKey: selected?.key })
      return
    }
    if (next !== tab && blockPageSwitch()) return
    if (next !== "k8s") setAssetNamespace("")
    if (next !== "audit") setAuditOperationId("")
    if (next !== "credentials") setCredentialLaunch(null)
    setTab(next)
  }

  function changeSession(next: string) {
    if (pluginAskSessionId) {
      if (next === pluginAskSessionId) return
      if (agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(pluginAskSessionId))) { setError("请先停止当前 AI 任务，再切换会话"); return }
      setPluginAskSessionId(next)
      return
    }
    if (next === sessionId || blockTerminalSwitch()) return
    if (agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(sessionId))) { setError("请先停止当前 AI 任务，再切换会话"); return }
    setSessionId(next)
  }

  function selectTarget(t: Target) {
    if (blockTerminalSwitch()) return false
    const blocker = targetSwitchBlocker({
      skillRunning,
      agentBusy: Boolean(agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(sessionId))),
      execRunning: false,
    })
    if (blocker) { setError(blocker); return false }
    if (selected?.key !== t.key) {
      setAssetOrigin(null)
      setTerminalAiOpen(false)
      setCredentialLaunch(null)
      setAskTerminalOpen(false)
      setAskFocusedToolId(undefined)
    }
    setError("")
    setRestoreNotice("")
    setInterruptedNotices([])
    setSelected(t)
    setAssetNamespace("")
    setAuditOperationId("")
    setPluginAskSessionId(null)
    setSessionId(randomSession())
    // A terminal is scoped to one target and session. Review the new target before opening its terminal.
    setTab((cur) => cur === "terminal" ? "overview" : cur)
    setNeedsTarget(false)
    return true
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
    const dedicated = request.dedicatedSessionId?.trim() || null
    const sameTarget = selected?.key === target.key
    let nextSessionId = dedicated || sessionId

    if (!sameTarget) {
      if (!selectTarget(target)) return
      if (dedicated) {
        setPluginAskSessionId(dedicated)
        nextSessionId = dedicated
      } else {
        setPluginAskSessionId(null)
        nextSessionId = randomSession()
        setSessionId(nextSessionId)
      }
      pendingAskPrefill.current = {
        targetKey: target.key,
        sessionId: nextSessionId,
        text: request.prompt,
        autoSend: request.autoSend,
      }
    } else {
      setPluginAskSessionId(dedicated)
      if (agentRuntime) setOpenedAgentRuntime(agentRuntime)
      if (request.autoSend && agentRuntime) {
        // 如果切换了专用会话 ID，交给 effect 在挂载/对齐后再直发；同一会话则立即直发。
        const activeAskSession = pluginAskSessionId || sessionId
        if (nextSessionId !== activeAskSession) {
          pendingAskPrefill.current = {
            targetKey: target.key,
            sessionId: nextSessionId,
            text: request.prompt,
            autoSend: true,
          }
        } else {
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
        }
      } else {
        setAiComposerPrefill({
          id: crypto.randomUUID(),
          sessionId: nextSessionId,
          text: request.prompt,
          mode: "append",
        })
      }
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

  function openTargetAskWithPrompt(target: Target, prompt: string, origin?: OriginContext | null) {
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
      origin?: OriginContext | null
      clearCatalog?: boolean
      websiteDomain?: string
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
    setWebsiteLaunchDomain(nextTab === "website" ? (opts?.websiteDomain ?? "") : "")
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
          sessionId,
          text: options.aiPrompt.trim(),
          mode: "append",
        })
      }
    }
    openView("console")
    selectTab("terminal")
  }

  function chooseWorkspaceTarget(target: Target) {
    if (!selectTarget(target)) return
    if (target.status === "offline") {
      openView("console")
      setTab("overview")
      pendingHomeTab.current = null
    } else if (!selected && view === "console") {
      setTab(pendingHomeTab.current ?? "overview")
      pendingHomeTab.current = null
    }
  }

  if (authLoading || disconnecting) {
    return (
      <main className="grid min-h-dvh place-items-center px-4">
        <p role="status" className="text-center text-lg font-medium text-foreground">
          {disconnecting ? "正在断开连接..." : "正在恢复登录会话..."}
        </p>
      </main>
    )
  }

  if (!session) {
    return <ConnectScreen defaultGateway={defaultGateway} initialError={error} onConnected={handleConnected} />
  }

  // 只控制管理入口是否显示；管理接口的权限仍由 Gateway 检查。
  const isAdmin = sessionIsAdmin(session)
  // "打开凭据" on the AI assistant and the release page: the credentials tab,
  // where a modelProvider credential is bound. Only admins get the model-configuration shortcut.
  const credentials = credentialsDestination(isAdmin)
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

  // K25：刷新后的「结果未知」提示固定在 shell 顶层渲染，不依赖终端标签页是否打开，
  // 也不依赖当次 /api/targets 是否返回目标；记录留在状态里，直到用户关闭横幅。
  const interruptedBanner = interruptedBannerView(interruptedNotices)
  const terminalSplitAi = view === "console" && tab === "terminal" && terminalAiOpen && Boolean(onlineSelected)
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
            description: options?.focusType === "modelProvider"
              ? "正在为当前目标配置 AI 模型服务（modelProvider）：按顺序完成写入内容、绑定目标、验证暂存并激活，返回后 AI 助手将自动重连。"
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
  const askSplitTerminal = view === "console" && tab === "ask" && askTerminalOpen && Boolean(onlineSelected)
  const showAgentPanel = view === "console" && (tab === "ask" || (tab === "terminal" && terminalAiOpen)) && Boolean(onlineSelected)
  const agentBusy = agentBusyView(agentSnapshot, tab, showAgentPanel)
  const errorBanners = resolveConsoleErrorBanners({
    offline,
    error,
    targetsError,
    pluginError,
    targetsNetworkError,
    pluginNetworkError,
  })

  const isCredentialsView =
    (view === "catalog" && catalogKind === "credentials") || (view === "console" && tab === "credentials")
  const isTargetScopedView =
    view === "console" ||
    (view === "deploy" && deploySection === "upgrade")
  const showHeaderSession =
    view === "console" &&
    Boolean(onlineSelected) &&
    ["database", "website", "k8s", "image", "audit"].includes(tab)

  const resource = catalogContext && catalogContext.targetKey === selected?.key && (catalogContext.row.kind as string) === tab && catalogContext.scope === consoleScopeKey(session) ? catalogContext.row : null
  const fromAsset =
    assetOrigin?.scope === consoleScopeKey(session) &&
    ((view === "console" && assetOrigin.targetKey === selected?.key && targets.some(t => t.key === selected.key && t.status !== "offline")) ||
      (view === "observability" &&
        observabilityPage.section === "monitor" &&
        !(assetOrigin.origin.view === "observability" && assetOrigin.origin.page.section === "monitor")))
  const showCompareReturn =
    view === "catalog" &&
    catalogKind === "database" &&
    databaseCatalogView === "compare" &&
    compareReturnTarget &&
    Boolean(selected)
  const showUnifiedReturnBar =
    (view === "console" && Boolean(resource)) || (fromAsset && Boolean(assetOrigin)) || showCompareReturn

  const currentOwningPlugin = pluginOwningRoute(
    {
      view,
      tab,
      assetPage,
      observabilityPage,
      securityPage: view === "security" ? securityPage : undefined,
      extensionPage,
      deploySection,
      catalogKind,
      pluginId: activePluginId || undefined,
    },
    pluginState,
  )
  const pluginsReady = pluginStatus !== "loading"
  const currentPluginEnabled = !currentOwningPlugin || !pluginState || isPluginEnabled(pluginState, currentOwningPlugin.id)
  if (!currentOwningPlugin) {
    activeMountedPluginRef.current = null
  } else if (pluginsReady && currentPluginEnabled) {
    activeMountedPluginRef.current = currentOwningPlugin.id
  } else if (activeMountedPluginRef.current && activeMountedPluginRef.current !== currentOwningPlugin.id) {
    activeMountedPluginRef.current = null
  }
  const pluginBootLoading = Boolean(currentOwningPlugin) && !pluginsReady
  const pluginDisabledBlocked = Boolean(currentOwningPlugin) && pluginsReady && !currentPluginEnabled && activeMountedPluginRef.current !== currentOwningPlugin.id
  const pluginDisabledInPage = Boolean(currentOwningPlugin) && pluginsReady && !currentPluginEnabled && activeMountedPluginRef.current === currentOwningPlugin.id

  return (
    <div className="flex h-dvh w-full flex-col overflow-hidden bg-background">
      <header className="relative z-30 flex shrink-0 items-center gap-2 border-b border-border/50 bg-card/85 px-4 py-2 backdrop-blur sm:px-6">
        <Button
          type="button"
          variant="secondary"
          size="sm"
          className="md:hidden"
          aria-label="打开主菜单"
          aria-haspopup="dialog"
          aria-expanded={mobileNavOpen}
          aria-controls={mobileNavOpen ? "console-nav-drawer" : undefined}
          onClick={() => setMobileNavOpen(true)}
        >
          <Menu className="size-4" aria-hidden="true" />
          <span className="hidden sm:inline">菜单</span>
        </Button>
        <Link
          href="/"
          aria-label="DoOps 首页"
          onClick={(event) => {
            if (!event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && blockTerminalSwitch()) event.preventDefault()
          }}
          className="shrink-0 transition-opacity hover:opacity-90"
        >
          <BrandLockup height={30} />
        </Link>
        <div className="ml-auto flex min-w-0 items-center gap-1.5 sm:gap-2">
          {showHeaderSession && (
            <label className="hidden items-center gap-1.5 text-2xs text-muted-foreground sm:flex">
              <span>工作区会话</span>
              <SessionInput value={sessionId} disabled={skillRunning} onCommit={changeSession} className="w-32 font-mono lg:w-36" />
            </label>
          )}
          <TargetSwitcher
            targets={directory}
            selected={selected}
            scopeHint={isTargetScopedView ? "active" : "workspace"}
            onSelect={chooseWorkspaceTarget}
            onViewAll={() => {
              if (blockTerminalSwitch()) return
              if (agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(sessionId))) { setError("请等待当前 Agent 操作结束。"); return }
              clearSelection(browserSessionStorage(), session)
              setSelected(null); setAssetOrigin(null); setTab("overview"); setSessionId(randomSession())
            }}
            onRefresh={() => refresh("user")}
            loading={loading}
            isAdmin={isAdmin}
            needsTarget={needsTarget}
          />
          <AccountMenu session={session} onLogout={() => logout()} onAccountClosed={() => logout(true)} />
          <Button asChild size="sm" className="hidden md:inline-flex">
            <Link
              href="/blog"
              onClick={(event) => {
                if (!event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && blockTerminalSwitch()) event.preventDefault()
              }}
              title="博客"
            >
              <SparkIcon width={14} height={14} />
              <span className="hidden lg:inline">博客</span>
            </Link>
          </Button>
          <Button
            onClick={() => openWhatsNew("manual")}
            disabled={!releaseVersion}
            data-testid="whats-new-button"
            title={releaseVersion ? "更新内容" : "当前版本没有更新内容"}
            size="sm"
            className="relative"
          >
            <HistoryIcon width={14} height={14} />
            <span className="hidden lg:inline">更新内容</span>
            {whatsNewUnread && releaseVersion && (
              <>
                <span className="sr-only">有新版本</span>
                <span
                  aria-hidden="true"
                  className="absolute -right-0.5 -top-0.5 size-1.5 rounded-full bg-primary ring-2 ring-card"
                />
              </>
            )}
          </Button>
          <Button
            onClick={() => setShowGuide(true)}
            title="新手引导"
            size="sm"
            className="hidden sm:inline-flex"
          >
            <HelpIcon width={14} height={14} /> <span className="hidden lg:inline">帮助</span>
          </Button>
        </div>
      </header>
      <div className="flex min-h-0 min-w-0 flex-1">
      <ConsoleNav mobileOpen={mobileNavOpen} onDismiss={() => setMobileNavOpen(false)}
        view={view}
        tab={tab}
        assetArea={assetPage.section}
        observabilityArea={observabilityPage.section}
        extensionArea={extensionPage.section}
        deploySection={deploySection}
        catalogKind={catalogKind}
        pluginId={activePluginId || undefined}
        isAdmin={isAdmin}
        hasTarget={Boolean(onlineSelected)}
        kubernetesAvailable={clusterAvailable}
        pluginState={pluginState}
        pluginsReady={pluginsReady}
        navBadges={securityNavBadge ? { "security-center": securityNavBadge } : undefined}
        onNavigate={navigateEntry}
      />
      <main className="console-workspace flex min-h-0 min-w-0 flex-1 flex-col">
      {showGuide && <OnboardingGuide isAdmin={isAdmin} onClose={closeGuide} />}

      {whatsNewOpen && releaseVersion && changelog.length > 0 && (
        <WhatsNewDialog
          releases={changelog}
          mode={whatsNewOpen.mode}
          sinceVersion={whatsNewOpen.sinceVersion}
          hasUnseen={whatsNewOpen.hasUnseen}
          onClose={closeWhatsNew}
        />
      )}

      {errorBanners.networkBanner && (
        <StatusBanner
          tone="warning"
          role="alert"
          data-testid="offline-banner"
          className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4"
        >
          <span>{errorBanners.networkBanner}</span>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              void refresh("user")
              void refreshPlugins({ force: true })
            }}
          >
            重试连接
          </Button>
        </StatusBanner>
      )}
      {interruptedBanner && (
        <StatusBanner tone="warning" role={interruptedBanner.role} data-testid="interrupted-commands-banner"
          className="flex shrink-0 flex-wrap items-start gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span className="min-w-0 flex-1">
            {interruptedBanner.notices.map((notice, index) => (
              <span key={index} className="block">{notice}</span>
            ))}
          </span>
          <Button size="sm" variant="ghost" onClick={clearInterruptedNotices} className="shrink-0">
            {interruptedBanner.dismissLabel}
          </Button>
        </StatusBanner>
      )}
      {view === "console" && onlineSelected && agentRuntime && agentBusy && (
        <StatusBanner
          tone="warning"
          data-testid="agent-busy-banner"
          className="flex shrink-0 flex-wrap items-center gap-2 rounded-none border-x-0 border-t-0 px-4"
        >
          <span className="min-w-0 flex-1">{agentBusy.text}</span>
          <Button size="sm" variant="ghost" onClick={() => selectTab("ask")} className="shrink-0">
            {agentBusy.openLabel}
          </Button>
          <Button
            size="sm"
            variant="danger-outline"
            disabled={stoppingAgent}
            onClick={() => { void stopAgentTurn() }}
            className="shrink-0"
          >
            {stoppingAgent ? "停止中…" : agentBusy.stopLabel}
          </Button>
        </StatusBanner>
      )}
      {errorBanners.generalError && (
        <StatusBanner tone="error" className="shrink-0 rounded-none border-x-0 border-t-0 px-4">
          {errorBanners.generalError}
        </StatusBanner>
      )}
      {isAdmin && pluginState && !pluginState.supported && (
        <StatusBanner tone="warning" data-testid="plugin-unsupported-banner" className="shrink-0 rounded-none border-x-0 border-t-0 px-4">
          当前 Gateway 版本不支持插件与场景配置（<code>/v1/plugins</code> 返回 404），控制台已按「全功能模式」兼容展示。
        </StatusBanner>
      )}
      {errorBanners.pluginError && (
        <StatusBanner tone="warning" data-testid="plugin-error-banner" className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span>{errorBanners.pluginError}</span>
          <Button size="sm" variant="ghost" onClick={() => void refreshPlugins({ force: true })}>重试</Button>
        </StatusBanner>
      )}
      {pluginDisabledInPage && currentOwningPlugin && (
        <StatusBanner tone="warning" data-testid="plugin-inpage-disabled-banner" className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span>「{currentOwningPlugin.name}」插件已被管理员停用，当前页面仍保留以便完成收尾，离开后将无法重新进入。</span>
          <Button size="sm" variant="ghost" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </StatusBanner>
      )}
      {terminalCmdRunning && selected && !(view === "console" && tab === "terminal") && (
        <StatusBanner
          tone="warning"
          data-testid="terminal-busy-banner"
          className="flex shrink-0 flex-wrap items-center gap-2 rounded-none border-x-0 border-t-0 px-4"
        >
          <span className="min-w-0 flex-1">
            终端命令正在后台执行（{selected.cluster}/{selected.instance}）；切到其他页面不会停止它。
          </span>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              openView("console")
              selectTab("terminal")
            }}
            className="shrink-0"
          >
            查看终端
          </Button>
        </StatusBanner>
      )}
      {restoreNotice && (
        <StatusBanner tone="warning" className="flex shrink-0 items-center gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span className="min-w-0 flex-1">{restoreNotice}</span>
          <Button size="sm" variant="ghost" onClick={() => setRestoreNotice("")} className="shrink-0">
            知道了
          </Button>
        </StatusBanner>
      )}
      {showUnifiedReturnBar && (
        <section aria-label="返回来源上下文" className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b bg-card/70 px-4 py-1.5 text-xs">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {view === "console" && resource && (
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    if (!blockPageSwitch()) {
                      setCatalogKind(resource.kind)
                      openView("catalog")
                    }
                  }}
                >
                  返回资源目录
                </Button>
                <span className="truncate text-muted-foreground">
                  {resource.name} · <span className="font-mono">{resourceAddress(resource)}</span>
                </span>
              </>
            )}
            {fromAsset && assetOrigin && (
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  disabled={skillRunning}
                  onClick={() => {
                    if (blockTerminalSwitch()) return
                    const origin = assetOrigin.origin
                    setAssetOrigin(null)
                    if (origin.view === "assets") {
                      setView("assets")
                      openAssetPage(origin.page)
                    } else if (origin.view === "observability") {
                      setView("observability")
                      setObservabilityPage(origin.page)
                    } else if (origin.view === "security") {
                      setView("security")
                      setSecurityPage(origin.page)
                    } else if (origin.view === "tasks") {
                      setTasksSub(origin.sub)
                      setTasksRunId(origin.runId ?? "")
                      openView("console")
                      selectTab("tasks")
                    } else if (origin.view === "plugin") {
                      openView("console")
                      selectTab(`plugin:${origin.pluginId}` as Tab)
                    } else if (origin.view === "catalog") {
                      setCatalogKind(origin.kind)
                      if (origin.dbView) setDatabaseCatalogView(origin.dbView)
                      openView("catalog")
                    } else if (origin.view === "files") {
                      if (origin.path) setFilesInitialPath(origin.path)
                      openView("console")
                      selectTab("files")
                    } else if (origin.view === "overview") {
                      openView("console")
                      selectTab("overview")
                    }
                  }}
                >
                  {returnOriginLabel(assetOrigin.origin, {
                    assetLabel: assetReturnLabel,
                    observabilityLabel: observabilityReturnLabel,
                  })}
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  aria-label="关闭返回提示栏"
                  onClick={() => setAssetOrigin(null)}
                >
                  ×
                </Button>
              </>
            )}
            {showCompareReturn && selected && (
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    if (blockTerminalSwitch()) return
                    setCompareReturnTarget(false)
                    openView("console")
                    selectTab("database")
                  }}
                >
                  返回 {selected.cluster}/{selected.instance} 数据库工作台
                </Button>
                <span className="text-muted-foreground">已切至跨环境数据库差异检查</span>
              </>
            )}
          </div>
        </section>
      )}
      {view === CONSOLE_HOME ? (
        <DashboardPanel session={session} targets={targets} directory={directory} loading={loading}
          onRefresh={() => {
            invalidateSecurityBriefCache(session)
            setSecurityBriefTick((t) => t + 1)
            refresh("user")
          }}
          onDeployAgent={openAgentSetup}
          pluginState={pluginState}
          securityBrief={securityBrief}
          onOpenDestination={navigateDestination}
          onOpenTargetTool={(target, targetTab) => openTargetConsoleTool(target, targetTab)}
          onOpenInspectionRun={(runId) => {
            const check = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin })
            if (!check.ok) { setError(check.reason); return }
            setTasksSub("runs")
            setTasksRunId(runId)
            openView("console")
            selectTab("tasks")
          }} />
      ) : pluginBootLoading ? (
        <section role="status" className="flex min-h-0 flex-1 items-center justify-center p-6 text-sm text-muted-foreground">
          正在加载插件中心…
        </section>
      ) : pluginDisabledBlocked && currentOwningPlugin && pluginState ? (
        <PluginDisabledState
          session={session}
          plugin={currentOwningPlugin}
          pluginState={pluginState}
          isAdmin={isAdmin}
          onEnabled={() => { void refreshPlugins({ force: true }) }}
          onOpenPluginCenter={() => openPluginCenter({ sub: defaultPluginCenterSubTab(isAdmin) })}
          onGoHome={() => openView(CONSOLE_HOME)}
        />
      ) : isCredentialsView ? (
        <CredentialPanel
          key={`credentials-${consoleScopeKey(session)}`}
          session={session}
          target={selected ?? undefined}
          targets={directory}
          isAdmin={isAdmin}
          initialView={credentialLaunch?.initialView ?? (view === "catalog" ? "managed" : "target")}
          initialTypeFilter={credentialLaunch?.focusType ?? "all"}
          launchNonce={credentialLaunch?.nonce}
          onOpenAdminGrants={isAdmin ? openAdminGrants : undefined}
          onOpenMachines={
            isAdmin && canNavigateDestination({ view: "assets", area: "machines" }, pluginState, { isAdmin }).ok
              ? () => navigateDestination({ view: "assets", area: "machines" })
              : undefined
          }
          returnContext={credentialLaunch?.returnTo ? {
            label: credentialLaunch.returnTo.label,
            description: credentialLaunch.returnTo.description,
            focusType: credentialLaunch.focusType,
          } : null}
          onReturn={credentialLaunch?.returnTo ? () => {
            const targetRoute = credentialLaunch.returnTo!
            setCredentialLaunch(null)
            if (targetRoute.view === "deploy") {
              openView("deploy")
              setDeploySection(targetRoute.deploySection ?? "cicd")
            } else if (targetRoute.view === "catalog") {
              openView("catalog")
              setCatalogKind(targetRoute.catalogKind ?? "repository")
            } else {
              openView("console")
              selectTab(targetRoute.tab)
            }
          } : undefined}
          onModelCredentialActivated={() => {
            setAgentReconnectNonce((current) => current + 1)
          }}
        />
      ) : view === "catalog" ? (
        catalogKind === "k8s" || catalogKind === "credentials" ? null : <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? catalogKind} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
              {catalogKind === "database" && (
                <ConsoleSubBar>
                  <SegmentedControl
                    value={databaseCatalogView}
                    ariaLabel="数据库平台视图"
                    onChange={(next) => {
                      setDatabaseCatalogView(next)
                      if (next === "catalog") setCompareReturnTarget(false)
                    }}
                    options={[
                      { value: "catalog", label: "数据库目录" },
                      { value: "compare", label: "数据库差异检查" },
                    ]}
                  />
                </ConsoleSubBar>
              )}
              {catalogKind === "database" && databaseCatalogView === "compare" ? (
                <ConsolePage>
                  <DatabaseCompare
                    key={`compare-${consoleScopeKey(session)}`}
                    session={session}
                    targets={directory}
                    defaultSourceTarget={onlineSelected}
                  />
                </ConsolePage>
              ) : catalogKind === "image" ? (
                <ImageLedgerPanel
                  key={`image-ledger-${consoleScopeKey(session)}`}
                  session={session}
                  targets={directory}
                  selectedTarget={onlineSelected}
                  activeTab={imageCatalogSub}
                  onTabChange={setImageCatalogSub}
                  onOpenTargetTool={(target) => openTargetConsoleTool(target, "image", { clearCatalog: true })}
                  onOperate={(row, target) => {
                    const check = canNavigateDestination({ view: "console", tab: "image" }, pluginState, { kubernetesAvailable: target.kubernetes_available })
                    if (!check.ok) { setError(check.reason); return }
                    if (!selectTarget(target)) return
                    const id = randomSession(); setSessionId(id); setAssetOrigin(null); setCatalogContext({ row, targetKey: target.key, sessionId: id, scope: consoleScopeKey(session) })
                    openView("console"); selectTab("image")
                  }}
                />
              ) : (
                <>
                  <ResourceCatalogPanel
                    key={JSON.stringify([consoleScopeKey(session), catalogKind])}
                    session={session}
                    kind={catalogKind}
                    targets={directory}
                    selectedTarget={onlineSelected}
                    onOpenTargetTool={catalogKind === "database" ? (target) => openTargetConsoleTool(target, "database", { clearCatalog: true }) : undefined}
                    onOperate={(row, target) => {
                      if (row.kind === "repository") {
                        openTargetAskWithPrompt(target, buildCatalogAssetPrompt(row), { view: "catalog", kind: catalogKind })
                        return
                      }
                      const check = canNavigateDestination({ view: "console", tab: row.kind }, pluginState, { kubernetesAvailable: target.kubernetes_available })
                      if (!check.ok) { setError(check.reason); return }
                      if (!selectTarget(target)) return
                      const id = randomSession(); setSessionId(id); setAssetOrigin(null); setCatalogContext({ row, targetKey: target.key, sessionId: id, scope: consoleScopeKey(session) })
                      openView("console"); selectTab(row.kind)
                    }}
                    onAsk={(row, target) => {
                      openTargetAskWithPrompt(target, buildCatalogAssetPrompt(row), { view: "catalog", kind: catalogKind })
                    }}
                    onBuildImage={catalogKind === "repository" && (!pluginState || isPluginEnabled(pluginState, "doops.image")) ? (_row, target) => openTargetConsoleTool(target, "image", { clearCatalog: true }) : undefined}
                    onOpenCredentials={catalogKind === "repository" || catalogKind === "database" ? (row, target) => {
                      if (blockTerminalSwitch()) return
                      if (target.key !== selected?.key && !selectTarget(target)) return
                      openView("console")
                      selectTab("credentials")
                      if (catalogKind === "database") {
                        setCredentialLaunch({
                          nonce: Date.now(),
                          initialView: "target",
                          focusType: "opaque",
                          returnTo: {
                            view: "catalog",
                            tab: "ask",
                            catalogKind,
                            label: "返回数据库目录",
                            description: `正在为数据库「${row.name}」（${resourceAddress(row)}）配置用途为「数据库（database）」的受管凭据；绑定并激活后可返回查看状态。`,
                          },
                        })
                        return
                      }
                      const credRef = (row.details.credential_ref ?? "").trim()
                      setCredentialLaunch({
                        nonce: Date.now(),
                        initialView: "managed",
                        focusType: "gitToken",
                        returnTo: {
                          view: "catalog",
                          tab: "ask",
                          catalogKind,
                          label: "返回代码仓库目录",
                          description: credRef
                            ? `当前仓库「${row.name}」引用受管 Git 凭据「${credRef}」；可在此核对绑定、验证并激活后返回。`
                            : `正在为仓库「${row.name}」管理 Git 令牌凭据（gitToken / gitCheckout）；私有仓库绑定并激活后，可在仓库目录填入凭据名。`,
                        },
                      })
                    } : undefined}
                  />
                </>
              )}</PluginErrorBoundary>
      ) : view === "assets" && !isAdmin && isAdminDestination({ view: "assets", area: assetPage.section }) ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问该平台级页面。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "assets" ? (
        <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? assetPage.section} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
          <AssetInventory
            key={consoleScopeKey(session)}
            page={assetPage}
            session={session}
            targets={targets}
            directory={directory}
            selectedTarget={selected}
            pluginState={pluginState}
            onOpenAutomation={(opts) => {
              const check = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin })
              if (!check.ok) { setError(check.reason); return }
              setAutomationFocusScheduleId(opts?.scheduleId ?? "")
              setTasksSub(opts?.sub ?? (opts?.runId ? "runs" : isAdmin ? "schedules" : "bg"))
              setTasksRunId(opts?.runId ?? "")
              openView("console")
              selectTab("tasks")
            }}
            onOpenDirectK8s={(target) => openTargetConsoleTool(target, "k8s", { origin: { view: "assets", page: assetPage } })}
            onOpenTarget={(target, nextTab, namespace, origin) => {
              if (nextTab === "monitor") {
                const check = canNavigateDestination({ view: "observability", area: "monitor" }, pluginState, { isAdmin })
                if (!check.ok) { setError(check.reason); return }
                setAssetOrigin({ origin: { view: "assets", page: origin }, targetKey: target.key, scope: consoleScopeKey(session) })
                openObservabilityArea("monitor", { monitorSub: "target", targetKey: target.key, preserveOrigin: true })
                return
              }
              openTargetConsoleTool(target, nextTab, { namespace, origin: { view: "assets", page: origin } })
            }}
            onAskAsset={(target, prompt, origin) => {
              openTargetAskWithPrompt(target, prompt, { view: "assets", page: origin })
            }}
            onOpenWebsite={(target, domain, origin) => {
              openTargetConsoleTool(target, "website", {
                clearCatalog: true,
                websiteDomain: domain,
                origin: { view: "assets", page: origin },
              })
            }}
          />
        </PluginErrorBoundary>
      ) : view === "observability" && !isAdmin && isAdminDestination({ view: "observability", area: observabilityPage.section }) ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问该平台级页面。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "observability" ? (
        <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? observabilityPage.section} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
          <ObservabilityHub
            key={consoleScopeKey(session)}
            page={observabilityPage}
            onPage={setObservabilityPage}
            session={session}
            targets={targets}
            directory={directory}
            selectedTarget={selected}
            pluginState={pluginState}
            onOpenAutomation={(opts) => {
              const check = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin })
              if (!check.ok) { setError(check.reason); return }
              setAutomationFocusScheduleId(opts?.scheduleId ?? "")
              setTasksSub(opts?.sub ?? (opts?.runId ? "runs" : isAdmin ? "schedules" : "bg"))
              setTasksRunId(opts?.runId ?? "")
              openView("console")
              selectTab("tasks")
            }}
            onOpenAdmin={isAdmin ? (nextTab) => {
              if (blockTerminalSwitch()) return
              setAdminTab(nextTab)
              openView("admin")
            } : undefined}
            onOpenAssetArea={(area) => openAssetArea(area)}
            onOpenMachineLedger={isAdmin ? (machineId) => {
              const check = canNavigateDestination({ view: "assets", area: "machines" }, pluginState, { isAdmin })
              if (!check.ok) { setError(check.reason); return }
              setError("")
              setNeedsTarget(false)
              setAssetOrigin(null)
              setView("assets")
              openAssetPage(machineId ? { section: "machines", machineId } : { section: "machines" })
            } : undefined}
            onOpenSkillCenter={() => openPluginCenter({ sub: "skills" })}
            onOpenResourceMonitor={(origin, targetKey) => {
              const check = canNavigateDestination({ view: "observability", area: "monitor" }, pluginState, { isAdmin })
              if (!check.ok) { setError(check.reason); return }
              setAssetOrigin({ origin: { view: "observability", page: origin }, targetKey: targetKey ?? "", scope: consoleScopeKey(session) })
              openObservabilityArea("monitor", {
                monitorSub: isAdmin && !targetKey ? "fleet" : "target",
                targetKey: targetKey ?? (!isAdmin ? selected?.key : undefined),
                preserveOrigin: true,
              })
            }}
            onOpenMonitorTarget={(target, nextTab, origin, operationId) => {
              if (nextTab === "monitor") {
                const check = canNavigateDestination({ view: "observability", area: "monitor" }, pluginState, { isAdmin })
                if (!check.ok) { setError(check.reason); return }
                setAssetOrigin({ origin: { view: "observability", page: origin }, targetKey: target.key, scope: consoleScopeKey(session) })
                openObservabilityArea("monitor", { monitorSub: "target", targetKey: target.key, preserveOrigin: true })
                return
              }
              openTargetConsoleTool(target, nextTab, { operationId, origin: { view: "observability", page: origin } })
            }}
            onDeployAgent={openAgentSetup}
            onRunningChange={setSkillRunning}
          />
        </PluginErrorBoundary>
      ) : view === "security" && !isAdmin ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问「DoSecurity 安全中心」等平台级安全治理能力。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "security" ? (
        <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? "doops.security"} pluginName={currentOwningPlugin?.name ?? "DoSecurity 安全中心"} onGoHome={() => openView(CONSOLE_HOME)}>
          <SecurityCenterHub
            key={consoleScopeKey(session)}
            session={session}
            targets={directory}
            selectedTarget={onlineSelected}
            pluginState={pluginState}
            page={securityPage}
            onPage={setSecurityPage}
            onOpenPlugin={(pluginId) => navigateDestination({ view: "plugin", pluginId })}
            onOpenInspectionRun={
              canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin }).ok
                ? (runId) => {
                    setTasksSub("runs")
                    setTasksRunId(runId)
                    openView("console")
                    selectTab("tasks")
                  }
                : undefined
            }
            onOpenAskWithPrompt={(prompt) =>
              openAskWithPrompt(prompt, undefined, { view: "security", page: securityPage })
            }
            onAskAiFollowUp={openAiFollowUp}
            onOpenFileInLibrary={openFileInLibrary}
            onOpenMachineLedger={
              canNavigateDestination({ view: "assets", area: "machines" }, pluginState, { isAdmin }).ok
                ? (machineId?: string) => {
                    openAssetPage(machineId ? { section: "machines", machineId } : { section: "machines" })
                    setAssetOrigin(null)
                    setError("")
                    setNeedsTarget(false)
                    setView("assets")
                  }
                : undefined
            }
            onOpenSystemsLedger={
              canNavigateDestination({ view: "assets", area: "systems" }, pluginState, { isAdmin }).ok
                ? () => {
                    openAssetPage({ section: "systems" })
                    setAssetOrigin(null)
                    setError("")
                    setNeedsTarget(false)
                    setView("assets")
                  }
                : undefined
            }
            onOpenRepositoryCatalog={
              canNavigateDestination({ view: "catalog", kind: "repository" }, pluginState, { isAdmin }).ok
                ? () => navigateDestination({ view: "catalog", kind: "repository" })
                : undefined
            }
          />
        </PluginErrorBoundary>
      ) : view === "extensions" ? (
        <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? extensionPage.section} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
          <ConsolePage>
            <PluginCenterPanel
              key={consoleScopeKey(session)}
              session={session}
              targets={directory}
              subTab={extensionPage.sub ?? "apps"}
              initialSkillSlug={extensionPage.slug}
              initialSkillTarget={skillTargetFocus || undefined}
              pluginState={pluginState}
              pluginStatus={pluginStatus}
              onSubTabChange={(next) => {
                if (next !== "skills") setSkillTargetFocus("")
                setExtensionPage({
                  section: "plugins",
                  ...(next === "apps" ? {} : { sub: next }),
                })
              }}
              onRefreshPlugins={() => refreshPlugins({ force: true })}
              onOpenPlugin={(pluginId) => navigateDestination({ view: "plugin", pluginId })}
              onOpenAdminGrants={isAdmin ? openAdminGrants : undefined}
              onOpenAdminUsers={isAdmin ? openAdminUsers : undefined}
              onOpenCredentials={openCredentialsForTarget}
              onOpenInspection={
                canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin }).ok
                  ? (runId?: string) => {
                      setTasksSub(runId ? "runs" : isAdmin ? "schedules" : "bg")
                      setTasksRunId(runId ?? "")
                      openView("console")
                      selectTab("tasks")
                    }
                  : undefined
              }
            />
          </ConsolePage>
        </PluginErrorBoundary>
      ) : view === "deploy" ? (
        <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? deploySection} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
          <DeployView section={deploySection} onSection={(nextSection) => navigateDestination({ view: "deploy", section: nextSection })} session={session} target={onlineSelected} kubernetesAvailable={clusterAvailable} sessionId={sessionId} onEnterConsole={() => { openView("console"); refresh("user") }}
            onOpenCredentials={openCredentials} />
        </PluginErrorBoundary>
      ) : view === "plugin" ? (
        (() => {
          const activeL2 = findPluginView(pluginState, activePluginId)
          if (!isAdmin && isAdminDestination({ view: "plugin", pluginId: activePluginId }, pluginState)) {
            return (
              <ConsolePage variant="prose" contentClassName="space-y-3">
                <StatusBanner tone="warning">
                  当前账号不是平台管理员，无法访问该平台级插件工作台。
                </StatusBanner>
                <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
              </ConsolePage>
            )
          }
          if (!activeL2) {
            return (
              <ConsolePage variant="prose" contentClassName="space-y-3">
                <StatusBanner tone="warning">
                  未找到指定的场景插件（<code>{activePluginId || "未知"}</code>），请前往插件中心确认该应用是否已启用。
                </StatusBanner>
                <div className="flex flex-wrap items-center gap-2">
                  <Button size="sm" variant="default" onClick={() => openPluginCenter()}>
                    返回插件中心
                  </Button>
                  <Button size="sm" variant="ghost" onClick={() => openPluginCenter({ sub: defaultPluginCenterSubTab(isAdmin) })}>
                    前往场景装配
                  </Button>
                </div>
              </ConsolePage>
            )
          }
          return (
            <PluginErrorBoundary pluginId={activeL2.id} pluginName={activeL2.name} onGoHome={() => openView(CONSOLE_HOME)}>
              <SkillPluginHost
                key={activeL2.id}
                session={session}
                sessionId={sessionId}
                plugin={activeL2}
                targets={directory}
                selectedTarget={onlineSelected}
                onOpenAskWithPrompt={openAskWithPrompt}
                onFillTerminal={(cmd) => openTerminalWithCommand(cmd, { openAiSplit: true })}
                onOpenTerminalSplit={(prompt) => openTerminalWithCommand(undefined, { openAiSplit: true, aiPrompt: prompt })}
                onOpenInspectionRun={(runId) => {
                  const check = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin })
                  if (!check.ok) { setError(check.reason); return }
                  setTasksSub("runs")
                  setTasksRunId(runId)
                  openView("console")
                  selectTab("tasks")
                }}
                onBackToAppCenter={() => openPluginCenter()}
                onOpenPluginCenter={() => openPluginCenter({ sub: defaultPluginCenterSubTab(isAdmin) })}
              />
            </PluginErrorBoundary>
          )
        })()
      ) : view === "admin" ? (
        <section aria-label="平台管理" className="flex min-h-0 flex-1 flex-col overflow-hidden">
          {sessionIsAdmin(session) ? (
            <AdminConsole
              session={session}
              activeTab={adminTab ?? "instances"}
              onTabChange={(next) => setAdminTab(next)}
              targets={directory}
              initialGrantContext={adminGrantContext}
              onEnterConsole={() => openView(CONSOLE_HOME)}
              onOpenCredentials={() => openCredentialsForTarget({ initialView: "managed", focusType: "modelProvider" })}
              onOpenTargetCredentials={(targetKey) => openCredentialsForTarget({ targetKey, initialView: "target" })}
              onOpenTargetSkills={(targetKey) => openPluginCenter({ sub: "skills", targetKey })}
            />
          ) : (
            <ConsolePage variant="prose" contentClassName="space-y-3">
              <StatusBanner tone="warning">
                当前账号不是平台管理员，无法访问「平台管理」页面。
              </StatusBanner>
              <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
            </ConsolePage>
          )}
        </section>
      ) : null}
      <div
        ref={splitContainerRef}
        hidden={view !== "console" || isCredentialsView || pluginBootLoading || pluginDisabledBlocked}
        style={{ "--split-right-w": `${splitRightPct}%` } as React.CSSProperties}
        className={view === "console" && !isCredentialsView && !pluginBootLoading && !pluginDisabledBlocked ? "flex min-h-0 min-w-0 flex-1 flex-col lg:flex-row" : "hidden"}
      >
      {view === "console" && !isCredentialsView && !pluginBootLoading && !pluginDisabledBlocked && (
      <div className={(tab === "ask" && onlineSelected) || (tab === "terminal" && selected) ? "hidden" : "flex min-h-0 min-w-0 flex-1 flex-col"}>
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">

          {tab === "tasks" ? (
            <ConsolePage>
              <AutomationPanel
                session={session}
                targets={directory}
                selectedTarget={selected}
                sessionId={sessionId}
                activeTab={tasksSub}
                initialRunId={tasksRunId || undefined}
                focusedScheduleId={automationFocusScheduleId || undefined}
                onTabChange={(next) => {
                  setTasksSub(next)
                  if (next === "bg") setTasksRunId("")
                }}
                onRunIdChange={(runId) => setTasksRunId(runId)}
                onSelectTarget={(t) => { selectTarget(t) }}
                onOpenSkills={() => openPluginCenter({ sub: "skills" })}
                onExplainTask={(prompt) => {
                  openAiFollowUp({
                    prompt,
                    origin: { view: "tasks", sub: "bg", label: "返回一次性后台执行" },
                  })
                }}
                onAskAiFollowUp={openAiFollowUp}
              />
            </ConsolePage>
          ) : tab === "audit" ? (
            <div className="flex min-h-0 flex-1 flex-col">
              <AuditPanel
                key={`audit-${selected?.key ?? "global"}-${sessionId}-${auditOperationId}`}
                session={session}
                target={selected}
                sessionId={sessionId}
                operationId={auditOperationId}
              />
            </div>
          ) : !selected ? (
            <AgentDirectory targets={directory} isAdmin={isAdmin} error={directoryError} loading={loading} onRefresh={() => refresh("user")} onDeploy={openAgentSetup} onEnter={chooseWorkspaceTarget} />
          ) : tab === "overview" ? (
            <AgentOverviewPanel
              key={selected.key}
              session={session}
              target={selected}
              sessionId={sessionId}
              online={Boolean(onlineSelected)}
              pluginState={pluginState}
              monitorEnabled={!pluginState || isPluginEnabled(pluginState, "doops.inspection")}
              onSelectTab={selectTab}
              onOpenResourceMonitor={() => openObservabilityArea("monitor", { monitorSub: "target", targetKey: selected.key })}
              onAskManifestResource={(manifestRes) => {
                if (!onlineSelected) return
                openTargetAskWithPrompt(onlineSelected, buildManifestResourcePrompt(manifestRes), { view: "overview" })
              }}
              onRunningChange={setSkillRunning}
            />
          ) : tab.startsWith("plugin:skill.") ? (
            (() => {
              const targetPluginId = tab.slice("plugin:".length)
              const targetPlugin = findPluginView(pluginState, targetPluginId)
              if (!targetPlugin) {
                return (
                  <ConsolePage variant="prose">
                    <StatusBanner tone="warning">未找到对应的场景插件（{targetPluginId}）。</StatusBanner>
                  </ConsolePage>
                )
              }
              return (
                <PluginErrorBoundary pluginId={targetPlugin.id} pluginName={targetPlugin.name} onGoHome={() => selectTab("overview")}>
                  <SkillPluginHost
                    key={`${targetPlugin.id}-${selected.key}`}
                    session={session}
                    sessionId={sessionId}
                    plugin={targetPlugin}
                    targets={directory}
                    selectedTarget={onlineSelected}
                    scopedTarget={selected}
                    onOpenAskWithPrompt={(prompt, dedicatedSessionId) =>
                      openAskWithPrompt(prompt, dedicatedSessionId, {
                        view: "plugin",
                        pluginId: targetPlugin.id,
                        label: targetPlugin.name,
                      })
                    }
                    onFillTerminal={(cmd) => openTerminalWithCommand(cmd, { openAiSplit: true })}
                    onOpenTerminalSplit={(prompt) => openTerminalWithCommand(undefined, { openAiSplit: true, aiPrompt: prompt })}
                    onOpenInspectionRun={(runId) => {
                      const check = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin })
                      if (!check.ok) { setError(check.reason); return }
                      setTasksSub("runs")
                      setTasksRunId(runId)
                      openView("console")
                      selectTab("tasks")
                    }}
                    onBackToAppCenter={() => selectTab("overview")}
                    backLabel="返回 Agent 概览"
                    onOpenPluginCenter={() => openPluginCenter({ sub: defaultPluginCenterSubTab(isAdmin) })}
                  />
                </PluginErrorBoundary>
              )
            })()
          ) : tab === "k8s" && clusterAvailable === false ? (
            <ConsolePage variant="prose" contentClassName="space-y-3">
              <StatusBanner tone="warning">当前目标没有可用的 Kubernetes 集群。</StatusBanner>
              <Button size="sm" onClick={() => selectTab("overview")}>返回 Agent 概览</Button>
            </ConsolePage>
          ) : !onlineSelected && tab !== "terminal" && tab !== "kb" ? (
            <ConsolePage variant="prose">
              <div className="card-surface space-y-3 p-5">
                <h2 className="font-semibold">{targetTabLabel(tab)}</h2>
                <p role="status" className="text-sm text-muted-foreground">{selected.instance} 当前离线。Agent 重新连接后即可使用此工具。</p>
                <Button size="sm" disabled={loading} onClick={() => refresh("user")}>重新检查是否在线</Button>
              </div>
            </ConsolePage>
          ) : tab === "ask" ? null : (
            <div className="min-h-0 flex-1">
              {tab === "database" && (
                <DatabasePanel
                  key={`database-${selected.key}-${sessionId}`}
                  initialHint={resource ? resourceAddress(resource) : undefined}
                  session={session}
                  target={selected}
                  sessionId={sessionId}
                  onRunningChange={setSkillRunning}
                  onOpenCompare={() => {
                    if (blockPageSwitch()) return
                    setCompareReturnTarget(true)
                    setCatalogKind("database")
                    setDatabaseCatalogView("compare")
                    openView("catalog")
                  }}
                />
              )}
                {tab === "website" && (
                  <WebsitePanel
                    key={`website-${selected.key}-${sessionId}-${websiteLaunchDomain}`}
                    initialDomain={websiteLaunchDomain || undefined}
                    session={session}
                    target={selected}
                    sessionId={sessionId}
                    onRunningChange={setSkillRunning}
                  />
                )}
                {tab === "k8s" && (
                  <K8sPanel
                    key={`k8s-${selected.key}-${sessionId}`}
                    initialNamespace={assetNamespace}
                    session={session}
                    target={selected}
                    sessionId={sessionId}
                    onRunningChange={setSkillRunning}
                  />
                )}
                {tab === "image" && (
                  <ImagePanel
                    key={`image-${selected.key}-${sessionId}`} initialImage={resource ? resourceAddress(resource) : undefined}
                    session={session}
                    target={selected}
                    sessionId={sessionId}
                    onRunningChange={setSkillRunning}
                  />
                )}
                {(tab === "files" || tab === "kb") && (
                  <FilesPanel
                    key={`files-${selected.key}`}
                    session={session}
                    target={selected}
                    sessionId={sessionId}
                    initialFilePath={filesInitialPath}
                    onInitialFileConsumed={() => setFilesInitialPath(null)}
                    onAskAiFollowUp={openAiFollowUp}
                    onSessionChange={changeSession}
                    onRunningChange={setSkillRunning}
                  />
                )}
            </div>
          )}
        </div>
      </div>
      )}
      {selected && (terminalMounted || terminalCmdRunning) && (
        <div
          hidden={view !== "console" || tab !== "terminal" || isCredentialsView || pluginBootLoading || pluginDisabledBlocked}
          data-testid="terminal-workspace-pane"
          className={
            view === "console" && tab === "terminal" && !isCredentialsView && !pluginBootLoading && !pluginDisabledBlocked
              ? "flex min-h-0 min-w-0 flex-1 flex-col"
              : "hidden"
          }
        >
          <TerminalPanel
            key={`term-${selected.key}-${sessionId}`}
            session={session}
            target={selected}
            sessionId={sessionId}
            onSessionChange={changeSession}
            sessionDisabled={skillRunning || terminalCmdRunning}
            prefill={prefillToApply(terminalPrefill, consumedPrefillNonce) === null ? null : terminalPrefill}
            onPrefillApplied={setConsumedPrefillNonce}
            onRunningChange={onTerminalRunningChange}
            onSendToAi={sendTerminalSelectionToAi}
            onAskAi={askTerminalAi}
            aiOpen={terminalAiOpen}
            aiBusy={Boolean(agentSnapshot && isDoopsAgentSessionBusy(agentSnapshot))}
            aiExecutionEntries={askExecutionEntries}
            targetOnline={Boolean(onlineSelected)}
            onToggleAi={toggleTerminalAi}
          />
        </div>
      )}
      {terminalSplitAi && (
        <SplitResizeHandle
          containerRef={splitContainerRef}
          valuePct={splitRightPct}
          onChangePct={handleSplitRightPctChange}
          label="调整终端与 AI 协同分栏宽度"
        />
      )}
      {selected && codeWorkspace && agentRuntime && openedAgentRuntime === agentRuntime && (
        <div
          hidden={view !== "console" || (tab !== "ask" && !(tab === "terminal" && terminalAiOpen)) || !onlineSelected}
          data-testid="agent-workspace-pane"
          className={
            terminalSplitAi
              ? "flex h-1/2 min-h-0 w-full shrink-0 flex-col border-t bg-card lg:h-full lg:w-[var(--split-right-w)] lg:min-w-88 lg:border-l-0 lg:border-t-0"
              : "flex min-h-0 min-w-0 flex-1 flex-col"
          }
        >
          {terminalSplitAi && (
            <div className="flex h-9 shrink-0 items-center justify-between gap-2 border-b bg-card px-3 text-xs">
              <div className="flex min-w-0 items-center gap-1.5">
                <SparkIcon width={13} height={13} aria-hidden="true" className="shrink-0 text-primary" />
                <span className="shrink-0 font-medium text-foreground">AI 协同</span>
              </div>
              <div className="flex shrink-0 items-center gap-1">
                <Button
                  aria-label="独立打开 AI 助手"
                  variant="ghost"
                  size="sm"
                  disabled={Boolean(pageNavigationBlocker({ skillRunning, execRunning: false }))}
                  onClick={() => selectTab("ask")}
                  title={pageNavigationBlocker({ skillRunning, execRunning: false }) ?? "切换到 AI 助手页签"}
                  type="button"
                >
                  <Maximize2 aria-hidden="true" className="size-3.5" />
                  <span>完整视图</span>
                </Button>
                <Button
                  aria-label="收起 AI 协同"
                  variant="ghost"
                  size="sm"
                  onClick={() => setTerminalAiOpen(false)}
                  title="收起 AI 协同侧栏（运行中的任务不会中断）"
                  type="button"
                >
                  <PanelRightClose aria-hidden="true" className="size-3.5" />
                </Button>
              </div>
            </div>
          )}
          {terminalSplitAi && terminalAiNotice && (
            <StatusBanner tone="warning" compact className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-3 py-1.5">
              <span className="min-w-0 flex-1 text-xs">{terminalAiNotice}</span>
              <Button size="sm" variant="ghost" onClick={() => setTerminalAiNotice("")}>知道了</Button>
            </StatusBanner>
          )}
          {detectedVulnImport.drafts.length > 0 && (
            <StatusBanner
              tone={vulnImportReceipt?.signature === detectedVulnImport.signature ? "success" : "info"}
              compact
              className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-3 py-1.5"
            >
              <span className="min-w-0 flex-1 text-xs">
                {vulnImportReceipt?.signature === detectedVulnImport.signature
                  ? vulnImportReceipt.message
                  : `AI 已解析出 ${detectedVulnImport.drafts.length} 条结构化漏洞记录，核对无误后可一键写入漏洞管理库（如需调整可继续对话让 AI 修改后重新输出）。`}
              </span>
              <div className="flex shrink-0 items-center gap-1.5">
                {vulnImportReceipt?.signature !== detectedVulnImport.signature ? (
                  <Button
                    size="sm"
                    variant="primary"
                    disabled={vulnImportBusy}
                    onClick={() => void commitDetectedVulnImport()}
                  >
                    {vulnImportBusy ? "写入中…" : `确认写入漏洞库（${detectedVulnImport.drafts.length} 条）`}
                  </Button>
                ) : (
                  <Button
                    size="sm"
                    variant="primary"
                    onClick={() => {
                      setAssetOrigin(null)
                      setSecurityPage({ section: "vulnerabilities" })
                      openView("security")
                    }}
                  >
                    前往漏洞管理查看
                  </Button>
                )}
              </div>
            </StatusBanner>
          )}
          <AgentUiPanel
            key={`ask-${selected.key}-${askSessionId}`}
            session={session}
            target={selected}
            targets={directory}
            onRunInTerminal={runInTerminal}
            runtime={agentRuntime}
            sessionId={askSessionId}
            codeWorkspace={codeWorkspace}
            active={showAgentPanel}
            composerPrefill={aiComposerPrefill}
            onComposerPrefillApplied={handleComposerPrefillApplied}
            splitMode={terminalSplitAi}
            terminalOpen={askSplitTerminal}
            onToggleTerminal={toggleAskTerminal}
            onFocusToolInTerminal={focusToolInTerminal}
            onConfigureModel={openCredentialsFromAssistant}
            onOpenCredentials={openTargetCredentialsFromAssistant}
            onDispatchToTargetChat={(nextTarget, prompt) => {
              openTargetAskWithPrompt(nextTarget, prompt)
            }}
            onOpenAutomationRun={!pluginState || isPluginEnabled(pluginState, "doops.automation") ? (runId) => {
              setTasksSub("runs")
              setTasksRunId(runId)
              openView("console")
              selectTab("tasks")
            } : undefined}
            onOpenKBDoc={(docPath) => {
              if (docPath) setFilesInitialPath(docPath)
              openView("console")
              selectTab("files")
            }}
            reconnectNonce={agentReconnectNonce}
            onSessionChange={changeSession}
            controlPlanePlan={pendingControlPlanePlan}
            onControlPlanePlanConsumed={handleControlPlanePlanConsumed}
            onForwardPromptToAgent={handleForwardPromptToAgent}
          />
        </div>
      )}
      {askSplitTerminal && selected && (
        <>
          <SplitResizeHandle
            containerRef={splitContainerRef}
            valuePct={splitRightPct}
            onChangePct={handleSplitRightPctChange}
            label="调整 AI 对话与右侧终端分栏宽度"
          />
          <div className="flex h-1/2 min-h-0 w-full shrink-0 flex-col border-t lg:h-full lg:w-[var(--split-right-w)] lg:min-w-88 lg:border-t-0">
            <AgentTerminalPane
              session={session}
              target={selected}
              sessionId={sessionId}
              targetOnline={Boolean(onlineSelected)}
              activeTab={askTerminalTab}
              onTabChange={setAskTerminalTab}
              entries={askExecutionEntries}
              focusedEntryId={askFocusedToolId}
              onFocusEntry={setAskFocusedToolId}
              ptyPrefill={prefillToApply(terminalPrefill, consumedPrefillNonce) === null ? null : terminalPrefill}
              onPtyPrefillHandled={handleAskPtyPrefillHandled}
              onReplayCommand={runInTerminal}
              onSendToAi={sendTerminalSelectionToAi}
              onAskAi={askTerminalAi}
              onClose={() => setAskTerminalOpen(false)}
            />
          </div>
        </>
      )}
      </div>
      </main>
      </div>
    </div>
  )
}
