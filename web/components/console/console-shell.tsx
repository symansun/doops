"use client"

import Link from "next/link"
import { Menu, Search } from "lucide-react"
import dynamic from "next/dynamic"
import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from "react"
import type { WebsiteLaunch } from "@/lib/deploy/doapp"
import { clearServerSession, sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { AccountMenu } from "@/components/console/account-menu"
import { randomSession, targetClusterAvailable } from "@/lib/core/gateway"
import { workspaceTargets } from "@/lib/console/console-refresh"
import { setDemoAssetsActive } from "@/lib/assets/assets"
import { resolveConsoleErrorBanners } from "@/lib/core/network-error"
import { invalidateMonitorOverviewCache } from "@/lib/hooks/use-monitor-overview"
import {
  fetchSecurityHeadlineBrief,
  invalidateSecurityBriefCache,
  toSecurityNavBadge,
  type SecurityHeadlineBrief,
} from "@/lib/security/security-brief"
import { CONSOLE_HOME, defaultPluginCenterSubTab, type AdminTab, type AutomationSubTab, type CatalogKind, type ConsoleNavEntry, type ConsoleView, type DeploySection, type ExtensionPage, type ImageCatalogSubTab, type ObservabilityPage, type SecurityPage, type TargetTab as Tab } from "@/lib/console/console-views"
import type { ReturnOrigin } from "@/lib/console/console-navigation"
import { clearCachedPluginState } from "@/lib/plugins/client"
import {
  canNavigateDestination,
  findPluginView,
  isAdminDestination,
  isPluginEnabled,
  pluginOwningRoute,
} from "@/lib/plugins/resolver"
import { PluginDisabledState } from "../plugins/plugin-disabled-state"
import { PluginErrorBoundary } from "../plugins/plugin-error-boundary"
import {
  browserSessionStorage,
  clearConsoleState,
  clearSelection,
  consoleScopeKey,
} from "@/lib/console/console-persistence"
import { interruptedBannerView } from "@/lib/console/console-persistence"
import type { ChangelogRelease } from "@/lib/console/changelog"
import { ConnectScreen } from "./connect-screen"
import { TargetSwitcher } from "./target-switcher"
import { TerminalPanel } from "../terminal/terminal-panel"
import { AgentTerminalPane } from "../agent/agent-terminal-pane"
import { navigationBlocker, nextTerminalPrefill, pageNavigationBlocker, prefillToApply, targetSwitchBlocker, TERMINAL_RUNNING_MESSAGE, type TerminalPrefill } from "@/lib/agent/shell-blocks"
import { isDoopsAgentSessionBusy } from "@/lib/agent/agent-ui-runtime"
import { agentBusyView } from "@/lib/agent/agent-error"
import type { AdminGrantFilterContext } from "@/lib/admin/authorization-links"
import { AuditPanel } from "../admin/audit-panel"
import { CredentialPanel } from "../credentials/credential-panel"
import type { CatalogRow } from "../assets/resource-catalog-panel"
import type { AssetPage } from "../assets/asset-inventory-panel"
import { AgentDirectory } from "../agent/agent-asset-scope"
import { DashboardPanel } from "./dashboard-panel"
import { ConsoleNav } from "./console-nav"
import { SessionInput } from "./session-input"
import { Button, ConsolePage, SplitResizeHandle, StatusBanner } from "../ui"
import { SparkIcon, HistoryIcon, HelpIcon } from "../shared/icons"
import { BrandLockup } from "../shared/brand"
import {
  GW_KEY,
  LEGACY_DEMO_KEY,
  ONBOARD_KEY,
  readLocal,
  removeLocal,
  SPLIT_RATIO_KEY,
  useConsoleAgentWorkspace,
  useConsolePluginController,
  useWhatsNewController,
  writeLocal,
} from "@/lib/hooks/use-console-shell"
import { buildConsoleLaunchers } from "@/lib/console/console-shell-launchers"
import {
  useConsoleRouteHistory,
  useConsoleSessionTargets,
} from "@/lib/hooks/use-console-route-sync"
import {
  ConsoleAgentSplitBanners,
  ConsoleSecondaryStatusBanners,
  ConsoleCatalogSection,
  ConsoleGlobalModals,
  ConsolePlatformHubView,
  ConsoleReturnContextBar,
  ConsoleTargetToolSection,
  pluginPanelLoading,
  SkillPluginHost,
  type CredentialLaunchContext,
} from "./console-shell-views"

const AgentUiPanel = dynamic(() => import("../agent/agent-ui-panel").then((module) => module.AgentUiPanel), {
  loading: () => <div role="status" className="flex h-full items-center justify-center text-sm text-muted-foreground">正在加载 AI 助手...</div>,
})

const AdminConsole = dynamic(() => import("../admin/admin-console-panel").then((module) => module.AdminConsole), {
  loading: () => <div role="status" className="flex h-full items-center justify-center p-6 text-sm text-muted-foreground">正在加载平台管理…</div>,
})

const AutomationPanel = dynamic(() => import("../monitor/automation-panel").then((m) => m.AutomationPanel), { loading: pluginPanelLoading("自动化工作台") })

export function ConsoleShell({ changelog = [] }: { changelog?: ChangelogRelease[] }) {
  const [mobileNavOpen, setMobileNavOpen] = useState(false)
  const [session, setSession] = useState<Session | null>(null)
  setDemoAssetsActive(Boolean(session?.demo))
  useEffect(() => () => setDemoAssetsActive(false), [])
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
  const [splitRightPct, setSplitRightPct] = useState(45)
  const splitContainerRef = useRef<HTMLDivElement | null>(null)
  const terminalRunning = useRef(false)
  const [view, setView] = useState<ConsoleView>(CONSOLE_HOME)
  const [error, setError] = useState("")
  const [offline, setOffline] = useState(false)
  const {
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
  } = useConsoleAgentWorkspace({
    session,
    selected,
    onlineSelected,
    sessionId: askSessionId,
    view,
    tab,
    setError,
  })
  const runInTerminal = useCallback((command: string, options?: { run?: boolean }) => {
    if (terminalRunning.current) { setError(TERMINAL_RUNNING_MESSAGE); return }
    setTerminalPrefill((previous) => nextTerminalPrefill(previous, command, options))
    if (view === "console" && tab === "ask" && onlineSelected) {
      setAskTerminalOpen(true)
      setAskTerminalTab("pty")
      return
    }
    setTab("terminal")
  }, [onlineSelected, setAskTerminalOpen, setAskTerminalTab, tab, view])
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
  const [imageCatalogSub, setImageCatalogSub] = useState<ImageCatalogSubTab>("projects")
  const [activePluginId, setActivePluginId] = useState<string>("")
  const [catalogContext, setCatalogContext] = useState<{row: CatalogRow; targetKey: string; sessionId: string; scope:string} | null>(null)
  const [websiteLaunch, setWebsiteLaunch] = useState<WebsiteLaunch>()
  useEffect(() => {
    if (websiteLaunch && (!session || view !== "console" || tab !== "website" ||
      onlineSelected?.cluster !== websiteLaunch.cluster || onlineSelected?.instance !== websiteLaunch.instance)) {
      setWebsiteLaunch(undefined)
    }
  }, [websiteLaunch, session, view, tab, onlineSelected?.cluster, onlineSelected?.instance])
  const [assetNamespace, setAssetNamespace] = useState("")
  const [auditOperationId, setAuditOperationId] = useState("")
  const [credentialLaunch, setCredentialLaunch] = useState<CredentialLaunchContext | null>(null)
  const [agentReconnectNonce, setAgentReconnectNonce] = useState(0)
  const [automationFocusScheduleId, setAutomationFocusScheduleId] = useState("")
  type OriginContext = ReturnOrigin
  const [assetOrigin, setAssetOrigin] = useState<{ origin: OriginContext; targetKey: string; scope: string } | null>(null)
  const [assetPage, setAssetPage] = useState<AssetPage>({ section: "machines" })
  const [observabilityPage, setObservabilityPage] = useState<ObservabilityPage>({ section: "board" })
  const [securityPage, setSecurityPage] = useState<SecurityPage>({ section: "overview" })
  const [extensionPage, setExtensionPage] = useState<ExtensionPage>({ section: "plugins" })
  const {
    pluginState,
    pluginStatus,
    pluginError,
    pluginNetworkError,
    activeMountedPluginRef,
    refreshPlugins,
    resetPluginController,
  } = useConsolePluginController({ session, setOffline })
  const [securityBrief, setSecurityBrief] = useState<SecurityHeadlineBrief | null>(null)
  const [securityBriefTick, setSecurityBriefTick] = useState(0)
  // 资产登记记忆上次打开的分节。
  const lastLedger = useRef<AssetPage>({ section: "machines" })
  const [disconnecting, setDisconnecting] = useState(false)
  const [skillRunning, setSkillRunning] = useState(false)
  const [terminalCmdRunning, setTerminalCmdRunning] = useState(false)
  const [terminalMounted, setTerminalMounted] = useState(false)
  const [showGuide, setShowGuide] = useState(false)
  const [globalSearchOpen, setGlobalSearchOpen] = useState(false)
  const navLockMessage = useRef("")

  const {
    defaultGateway,
    targets,
    registered,
    directoryError,
    authLoading,
    loading,
    targetsError,
    targetsNetworkError,
    restoreNotice,
    setRestoreNotice,
    interruptedNotices,
    setInterruptedNotices,
    clearInterruptedNotices,
    refresh,
    resetSessionTargets,
  } = useConsoleSessionTargets({
    session,
    setSession,
    selected,
    setSelected,
    sessionId,
    setSessionId,
    setTab,
    setShowGuide,
    setError,
    setOffline,
    terminalRunning,
    refreshPlugins,
  })
  const directory = useMemo(() => workspaceTargets(targets, registered), [targets, registered])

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

  useEffect(() => {
    if (!skillRunning && !terminalCmdRunning) setError((current) => current && current === navLockMessage.current ? "" : current)
  }, [skillRunning, terminalCmdRunning])

  useEffect(() => {
    if (!session || typeof window === "undefined") return
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        const tag = (e.target as HTMLElement | null)?.tagName
        const inCodeMirror = Boolean((e.target as HTMLElement | null)?.closest?.(".cm-editor"))
        if (inCodeMirror || tag === "TEXTAREA") return
        e.preventDefault()
        setGlobalSearchOpen((prev) => !prev)
      }
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [session])

  const {
    releaseVersion,
    whatsNewOpen,
    whatsNewUnread,
    openWhatsNew,
    closeWhatsNew,
  } = useWhatsNewController({ changelog, session, showGuide })

  const handleAskPtyPrefillHandled = useCallback((nonce: number) => {
    setConsumedPrefillNonce((prev) => Math.max(prev, nonce))
  }, [])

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

  const { urlInitializedRef } = useConsoleRouteHistory({
    session,
    selected,
    view,
    setView,
    tab,
    setTab,
    tasksSub,
    setTasksSub,
    tasksRunId,
    setTasksRunId,
    adminTab,
    setAdminTab,
    assetPage,
    setAssetPage,
    observabilityPage,
    setObservabilityPage,
    securityPage,
    setSecurityPage,
    extensionPage,
    setExtensionPage,
    deploySection,
    setDeploySection,
    catalogKind,
    setCatalogKind,
    imageCatalogSub,
    setImageCatalogSub,
    activePluginId,
    setActivePluginId,
    pendingHomeTab,
    skillRunning,
    navLockMessage,
    setError,
  })

  function handleConnected(s: Session) {
    urlInitializedRef.current = true
    setView(CONSOLE_HOME)
    setTab("overview")
    setTasksSub(sessionIsAdmin(s) ? "schedules" : "bg")
    pendingHomeTab.current = null
    setImageCatalogSub("projects")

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
        resetPluginController()
        setActivePluginId("")
        urlInitializedRef.current = false
        resetSessionTargets()
        setSession(null)
        setSelected(null)
        setCredentialLaunch(null)
        setDisconnecting(false)
      }
    })()
  }

  function openAssetPage(next: AssetPage) {
    lastLedger.current = "focusSystem" in next ? { section: "systems" } : next
    setAssetPage(next)
  }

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

  // Switching views clears the operation error, like a refresh the user asked for.
  function openView(next: typeof view) {
    if (next !== view && blockPageSwitch()) return
    if (next !== view) {
      pendingHomeTab.current = null
      if (next !== "admin") setAdminTab(undefined)
      if (next !== "console") setCredentialLaunch(null)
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

  function blockPageSwitch() {
    const blocker = pageNavigationBlocker({ skillRunning, execRunning: false })
    if (!blocker) return false
    navLockMessage.current = blocker
    setError(blocker)
    return true
  }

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
      agentBusy: Boolean(agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(askSessionId))),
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

  const terminalSplitAi = view === "console" && tab === "terminal" && terminalAiOpen && Boolean(onlineSelected)
  const {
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
  } = buildConsoleLaunchers({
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
  })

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

      setCatalogKind(destination.kind)
      setImageCatalogSub(
        destination.kind === "image" && destination.sub
          ? destination.sub
          : "projects",
      )
      return openView("catalog")
    }
    if (destination.view === "plugin") {
      if (view !== "plugin" && blockTerminalSwitch()) return
      setError("")
      setNeedsTarget(false)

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
    pendingHomeTab.current = destination.tab
    setTab(destination.tab)
  }

  function navigateEntry(entry: ConsoleNavEntry) {
    navigateDestination(entry.destination)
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
  const interruptedBanner = interruptedBannerView(interruptedNotices)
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
    ["website", "k8s", "image", "audit"].includes(tab)

  const resource = catalogContext && catalogContext.targetKey === selected?.key && (catalogContext.row.kind as string) === tab && catalogContext.scope === consoleScopeKey(session) ? catalogContext.row : null
  const fromAsset =
    assetOrigin?.scope === consoleScopeKey(session) &&
    ((view === "console" && assetOrigin.targetKey === selected?.key && targets.some(t => t.key === selected.key && t.status !== "offline")) ||
      (view === "observability" &&
        observabilityPage.section === "monitor" &&
        !(assetOrigin.origin.view === "observability" && assetOrigin.origin.page.section === "monitor")))
  const showCompareReturn =
    view === "catalog" &&
    false && Boolean(selected)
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
  const deploymentReady = pluginStatus === "ready" && findPluginView(pluginState, "doops.delivery")?.effective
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
      <header className="relative z-30 flex shrink-0 items-center gap-1 border-b border-border/50 bg-card/85 px-2 py-2 backdrop-blur sm:gap-2 sm:px-6">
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
        <div className="ml-auto flex min-w-0 items-center gap-1 sm:gap-2">
          {showHeaderSession && (
            <label className="hidden items-center gap-1.5 text-2xs text-muted-foreground sm:flex">
              <span>工作区会话</span>
              <SessionInput value={sessionId} disabled={skillRunning} onCommit={changeSession} className="w-32 font-mono lg:w-36" />
            </label>
          )}
          <Button
            type="button"
            size="sm"
            variant="secondary"
            data-testid="global-search-button"
            title="全局资产与凭据检索 (⌘K)"
            aria-label="全局资产与凭据检索"
            onClick={() => setGlobalSearchOpen(true)}
          >
            <Search className="size-3.5" aria-hidden="true" />
            <span className="hidden md:inline">搜索</span>
            <kbd className="hidden rounded bg-muted px-1 py-0.5 font-mono text-2xs text-muted-foreground lg:inline">⌘K</kbd>
          </Button>
          <TargetSwitcher
            targets={directory}
            selected={selected}
            scopeHint={isTargetScopedView ? "active" : "workspace"}
            onSelect={chooseWorkspaceTarget}
            onViewAll={() => {
              if (blockTerminalSwitch()) return
              if (agentRuntime && isDoopsAgentSessionBusy(agentRuntime.getSnapshot(askSessionId))) { setError("请等待当前 Agent 操作结束。"); return }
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
      <ConsoleGlobalModals
        showGuide={showGuide}
        isAdmin={isAdmin}
        closeGuide={closeGuide}
        globalSearchOpen={globalSearchOpen}
        setGlobalSearchOpen={setGlobalSearchOpen}
        session={session}
        view={view}
        blockTerminalSwitch={blockTerminalSwitch}
        setError={setError}
        setNeedsTarget={setNeedsTarget}
        setAssetOrigin={setAssetOrigin}
        setView={setView}
        openAssetPage={openAssetPage}
        openAssetArea={openAssetArea}
        navigateDestination={navigateDestination}
        openCredentialsForTarget={openCredentialsForTarget}
        whatsNewOpen={whatsNewOpen}
        releaseVersion={releaseVersion}
        changelog={changelog}
        closeWhatsNew={closeWhatsNew}
      />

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
      <ConsoleSecondaryStatusBanners
        view={view}
        tab={tab}
        selected={selected}
        onlineSelected={onlineSelected}
        hasAgentRuntime={Boolean(agentRuntime)}
        agentBusy={agentBusy}
        stoppingAgent={stoppingAgent}
        onSelectAskTab={() => selectTab("ask")}
        onStopAgentTurn={() => { void stopAgentTurn() }}
        generalError={errorBanners.generalError}
        isAdmin={isAdmin}
        pluginState={pluginState}
        pluginError={errorBanners.pluginError}
        onRetryPlugins={() => void refreshPlugins({ force: true })}
        pluginDisabledInPage={pluginDisabledInPage}
        currentOwningPlugin={currentOwningPlugin}
        onGoHome={() => openView(CONSOLE_HOME)}
        terminalCmdRunning={terminalCmdRunning}
        onViewTerminal={() => {
          openView("console")
          selectTab("terminal")
        }}
        restoreNotice={restoreNotice}
        onDismissRestoreNotice={() => setRestoreNotice("")}
      />
      {showUnifiedReturnBar && (
        <ConsoleReturnContextBar
          view={view}
          resource={resource}
          fromAsset={fromAsset}
          assetOrigin={assetOrigin}
          showCompareReturn={showCompareReturn}
          selected={selected}
          skillRunning={skillRunning}
          blockPageSwitch={blockPageSwitch}
          blockTerminalSwitch={blockTerminalSwitch}
          setCatalogKind={setCatalogKind}
          openView={openView}
          setAssetOrigin={setAssetOrigin}
          setView={setView}
          openAssetPage={openAssetPage}
          setObservabilityPage={setObservabilityPage}
          setSecurityPage={setSecurityPage}
          setTasksSub={setTasksSub}
          setTasksRunId={setTasksRunId}
          selectTab={selectTab}
          setFilesInitialPath={setFilesInitialPath}
        />
      )}
      {view === CONSOLE_HOME ? (
        <DashboardPanel session={session} targets={targets} directory={directory} loading={loading}
          onOpenSystem={canNavigateDestination({ view: "assets", area: "systems" }, pluginState, { isAdmin }).ok
            ? focus => openAssetArea("systems", focus) : undefined}
          onRefresh={() => {
            invalidateSecurityBriefCache(session)
            setSecurityBriefTick((t) => t + 1)
            refresh("user")
          }}
          onDeployAgent={openAgentSetup}
          pluginState={pluginState}
          securityBrief={securityBrief}
          onOpenDestination={navigateDestination}
          onAskAiFollowUp={openAiFollowUp}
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
        <ConsoleCatalogSection
          session={session}
          catalogKind={catalogKind}
          imageCatalogSub={imageCatalogSub}
          setImageCatalogSub={setImageCatalogSub}
          directory={directory}
          selected={selected}
          onlineSelected={onlineSelected}
          pluginState={pluginState}
          currentOwningPlugin={currentOwningPlugin}
          blockTerminalSwitch={blockTerminalSwitch}
          selectTarget={selectTarget}
          setSessionId={setSessionId}
          setAssetOrigin={setAssetOrigin}
          setCatalogContext={setCatalogContext}
          setCredentialLaunch={setCredentialLaunch}
          setError={setError}
          openView={openView}
          selectTab={selectTab}
          openTargetConsoleTool={openTargetConsoleTool}
          openTargetAskWithPrompt={openTargetAskWithPrompt}
        />
      ) : view === "assets" && !isAdmin && isAdminDestination({ view: "assets", area: assetPage.section }) ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问该平台级页面。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "observability" && !isAdmin && isAdminDestination({ view: "observability", area: observabilityPage.section }) ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问该平台级页面。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "security" && !isAdmin ? (
        <ConsolePage variant="prose" contentClassName="space-y-3">
          <StatusBanner tone="warning">
            当前账号不是平台管理员，无法访问「DoSecurity 安全中心」等平台级安全治理能力。
          </StatusBanner>
          <Button size="sm" onClick={() => openView(CONSOLE_HOME)}>返回首页</Button>
        </ConsolePage>
      ) : view === "assets" || view === "observability" || view === "security" || view === "extensions" || view === "deploy" ? (
        <ConsolePlatformHubView
          view={view}
          session={session}
          isAdmin={isAdmin}
          targets={targets}
          directory={directory}
          selected={selected}
          onlineSelected={onlineSelected}
          sessionId={sessionId}
          clusterAvailable={clusterAvailable}
          pluginState={pluginState}
          pluginStatus={pluginStatus}
          currentOwningPlugin={currentOwningPlugin}
          assetPage={assetPage}
          observabilityPage={observabilityPage}
          setObservabilityPage={setObservabilityPage}
          securityPage={securityPage}
          setSecurityPage={setSecurityPage}
          extensionPage={extensionPage}
          setExtensionPage={setExtensionPage}
          skillTargetFocus={skillTargetFocus}
          setSkillTargetFocus={setSkillTargetFocus}
          deploySection={deploySection}
          blockTerminalSwitch={blockTerminalSwitch}
          setError={setError}
          setNeedsTarget={setNeedsTarget}
          setAssetOrigin={setAssetOrigin}
          setView={setView}
          openView={openView}
          selectTab={selectTab}
          openAssetPage={openAssetPage}
          openAssetArea={openAssetArea}
          openObservabilityArea={openObservabilityArea}
          openPluginCenter={openPluginCenter}
          openAdminGrants={openAdminGrants}
          openAdminUsers={openAdminUsers}
          openCredentialsForTarget={openCredentialsForTarget}
          openCredentials={openCredentials}
          openAgentSetup={openAgentSetup}
          setAdminTab={setAdminTab}
          setAutomationFocusScheduleId={setAutomationFocusScheduleId}
          setTasksSub={setTasksSub}
          setTasksRunId={setTasksRunId}
          navigateDestination={navigateDestination}
          refresh={refresh}
          refreshPlugins={refreshPlugins}
          openTargetConsoleTool={openTargetConsoleTool}
          openTargetAskWithPrompt={openTargetAskWithPrompt}
          openAskWithPrompt={openAskWithPrompt}
          openAiFollowUp={openAiFollowUp}
          openFileInLibrary={openFileInLibrary}
          setSkillRunning={setSkillRunning}
        />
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
        style={{ "--split-right-w": `${splitRightPct}%` } as CSSProperties}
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
          ) : (
            <ConsoleTargetToolSection
              blueGreenEnabled={Boolean(deploymentReady && findPluginView(pluginState, "doops.k8s")?.effective)}
              tab={tab}
              session={session}
              selected={selected}
              onlineSelected={onlineSelected}
              directory={directory}
              sessionId={sessionId}
              clusterAvailable={clusterAvailable}
              isAdmin={isAdmin}
              loading={loading}
              pluginState={pluginState}
              resource={resource}
              websiteLaunch={websiteLaunch}
              assetNamespace={assetNamespace}
              filesInitialPath={filesInitialPath}
              setFilesInitialPath={setFilesInitialPath}
              selectTab={selectTab}
              openView={openView}
              onOpenSystems={canNavigateDestination({ view: "assets", area: "systems" }, pluginState, { isAdmin }).ok
                ? () => openAssetArea("systems", { target: { cluster: selected.cluster, instance: selected.instance } }) : undefined}
              openObservabilityArea={openObservabilityArea}
              openTargetAskWithPrompt={openTargetAskWithPrompt}
              openAskWithPrompt={openAskWithPrompt}
              openTerminalWithCommand={openTerminalWithCommand}
              openPluginCenter={openPluginCenter}
              openAiFollowUp={openAiFollowUp}
              changeSession={changeSession}
              refresh={refresh}
              setTasksSub={setTasksSub}
              setTasksRunId={setTasksRunId}
              setError={setError}
              setSkillRunning={setSkillRunning}
            />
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
          <ConsoleAgentSplitBanners
            terminalSplitAi={terminalSplitAi}
            skillRunning={skillRunning}
            selectTab={selectTab}
            setTerminalAiOpen={setTerminalAiOpen}
            terminalAiNotice={terminalAiNotice}
            setTerminalAiNotice={setTerminalAiNotice}
            detectedVulnImport={detectedVulnImport}
            vulnImportReceipt={vulnImportReceipt}
            vulnImportBusy={vulnImportBusy}
            commitDetectedVulnImport={commitDetectedVulnImport}
            setAssetOrigin={setAssetOrigin}
            setSecurityPage={setSecurityPage}
            openView={openView}
          />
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
            deploymentIntent={deploymentReady ? deploymentIntent : undefined}
            onOpenWebsite={deploymentReady && findPluginView(pluginState, "doops.website")?.effective
              ? (target, domain, evidence) => openTargetConsoleTool(target, "website", { clearCatalog: true, websiteDomain: domain, websiteEvidence: evidence })
              : undefined}
            onOpenAutomationRun={!pluginState || isPluginEnabled(pluginState, "doops.automation") ? (runId) => {
              setTasksSub("runs")
              setTasksRunId(runId)
              openView("console")
              selectTab("tasks")
            } : undefined}
            onOpenInFiles={(docPath) => {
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
