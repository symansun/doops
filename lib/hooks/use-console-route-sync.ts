"use client"

import { useCallback, useEffect, useRef, useState, type Dispatch, type MutableRefObject, type SetStateAction } from "react"
import { assetGet } from "../assets/assets.ts"
import {
  clearServerSession,
  fetchTargets,
  restoreServerSession,
  sessionIsAdmin,
  type Session,
  type Target,
} from "../core/client.ts"
import {
  browserSessionStorage,
  commandJournal,
  consoleScopeKey,
  loadSelection,
  restoreSelection,
  saveSelection,
} from "../console/console-persistence.ts"
import {
  errorAfterRefresh,
  reconcileSelected,
  reconcileTargets,
  workspaceTargets,
  type RefreshTrigger,
  type TargetRef,
} from "../console/console-refresh.ts"
import { buildConsoleSearch, parseConsoleSearch, type ConsoleRouteState } from "../console/console-url.ts"
import type {
  AdminTab,
  AutomationSubTab,
  CatalogKind,
  ConsoleView,
  DeploySection,
  ExtensionPage,
  ImageCatalogSubTab,
  ObservabilityPage,
  SecurityPage,
  TargetTab as Tab,
} from "@/lib/console/console-views"
import { DEMO_TOKEN } from "../demo/demo.ts"
import { resolveDefaultGateway } from "../core/gateway.ts"
import { isLostGatewaySession } from "../core/gateway-auth.ts"
import { interruptedBannerNotices } from "../console/console-persistence.ts"
import { isNetworkError, subscribeNetworkStatus } from "../core/network-error.ts"
import { pageNavigationBlocker } from "../agent/shell-blocks.ts"
import { installJournalUnloadHandlers } from "../console/unload-journal.ts"
import type { AssetPage } from "@/components/assets/asset-inventory-panel"
import {
  DEMO_ENABLED,
  GW_KEY,
  LEGACY_DEMO_KEY,
  ONBOARD_KEY,
  readLocal,
  removeLocal,
  writeLocal,
} from "./use-console-shell.ts"

export function useConsoleSessionTargets({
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
}: {
  session: Session | null
  setSession: (s: Session | null) => void
  selected: Target | null
  setSelected: Dispatch<SetStateAction<Target | null>>
  sessionId: string
  setSessionId: (id: string) => void
  setTab: Dispatch<SetStateAction<Tab>>
  setShowGuide: (open: boolean) => void
  setError: Dispatch<SetStateAction<string>>
  setOffline: (offline: boolean) => void
  terminalRunning: MutableRefObject<boolean>
  refreshPlugins: (opts?: { force?: boolean }) => Promise<void>
}) {
  const [defaultGateway, setDefaultGateway] = useState("")
  const [targets, setTargets] = useState<Target[]>([])
  const [registered, setRegistered] = useState<TargetRef[]>([])
  const [directoryError, setDirectoryError] = useState("")
  const [authLoading, setAuthLoading] = useState(true)
  const [loading, setLoading] = useState(false)
  const [targetsError, setTargetsError] = useState("")
  const [targetsNetworkError, setTargetsNetworkError] = useState(false)
  const [restoreNotice, setRestoreNotice] = useState("")
  const [interruptedNotices, setInterruptedNotices] = useState<string[]>([])
  const latestRefresh = useRef(0)
  const refreshing = useRef(false)
  const restoredScope = useRef("")

  useEffect(() => {
    if (typeof window === "undefined") return
    const saved = readLocal(GW_KEY)
    setDefaultGateway(resolveDefaultGateway(saved, window.location.origin))
    if (!DEMO_ENABLED) {
      removeLocal(LEGACY_DEMO_KEY)
    }
    const params = new URLSearchParams(window.location.search)
    const wantsDemo = DEMO_ENABLED && params.get("demo") === "1"
    if (wantsDemo) {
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
  }, [setError, setSession, setShowGuide])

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
        session.demo
          ? Promise.resolve({ targets: [], error: "" })
          : assetGet<{ targets: TargetRef[] }>("workspace", new URLSearchParams({ view: "directory" })).then(
              ({ targets: list }) => ({ targets: list, error: "" }),
              (err: Error) => ({ targets: [], error: err.message }),
            ),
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
        setSelected((cur) => reconcileSelected(cur, terminalRunning.current ? t : available, terminalRunning.current))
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
  }, [session, setError, setOffline, setSelected, setSession, setSessionId, setTab, terminalRunning])

  useEffect(() => {
    if (!session) return
    void refresh("user")
    const id = setInterval(() => {
      void refresh("background")
    }, 10000)
    return () => {
      clearInterval(id)
      latestRefresh.current++
    }
  }, [session, refresh])

  useEffect(() => {
    setOffline(typeof navigator !== "undefined" && navigator.onLine === false)
    return subscribeNetworkStatus(window, (online) => {
      setOffline(!online)
      if (online) {
        void refresh("background")
        void refreshPlugins()
      }
    })
  }, [refresh, refreshPlugins, setOffline])

  useEffect(() => installJournalUnloadHandlers(window, commandJournal), [])

  useEffect(() => {
    if (!session || !selected || restoredScope.current !== consoleScopeKey(session)) return
    saveSelection(browserSessionStorage(), session, { targetKey: selected.key, sessionId })
  }, [session, selected, sessionId])

  const clearInterruptedNotices = useCallback(() => setInterruptedNotices([]), [])

  const resetSessionTargets = useCallback(() => {
    restoredScope.current = ""
    setRestoreNotice("")
    setInterruptedNotices([])
    setTargets([])
    setRegistered([])
    setDirectoryError("")
    setTargetsError("")
    setTargetsNetworkError(false)
  }, [])

  return {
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
  }
}

export function useConsoleRouteHistory({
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
}: {
  session: Session | null
  selected: Target | null
  view: ConsoleView
  setView: (v: ConsoleView) => void
  tab: Tab
  setTab: (t: Tab) => void
  tasksSub: AutomationSubTab
  setTasksSub: (s: AutomationSubTab) => void
  tasksRunId: string
  setTasksRunId: (id: string) => void
  adminTab: AdminTab | undefined
  setAdminTab: (t: AdminTab | undefined) => void
  assetPage: AssetPage
  setAssetPage: (p: AssetPage) => void
  observabilityPage: ObservabilityPage
  setObservabilityPage: (p: ObservabilityPage) => void
  securityPage: SecurityPage
  setSecurityPage: (p: SecurityPage) => void
  extensionPage: ExtensionPage
  setExtensionPage: (p: ExtensionPage) => void
  deploySection: DeploySection
  setDeploySection: (s: DeploySection) => void
  catalogKind: CatalogKind
  setCatalogKind: (k: CatalogKind) => void
  imageCatalogSub: ImageCatalogSubTab
  setImageCatalogSub: (s: ImageCatalogSubTab) => void
  activePluginId: string
  setActivePluginId: (id: string) => void
  pendingHomeTab: MutableRefObject<Tab | null>
  skillRunning: boolean
  navLockMessage: MutableRefObject<string>
  setError: (msg: string) => void
}) {
  const urlInitializedRef = useRef(false)
  const poppingHistoryRef = useRef(false)
  const navLock = useRef({ skillRunning, execRunning: false })
  navLock.current = { skillRunning, execRunning: false }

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
    imageCatalogSub: catalogKind === "image" && imageCatalogSub !== "projects" ? imageCatalogSub : undefined,
    pluginId: activePluginId || undefined,
  }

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

    setView(parsed.view)
    setTab(parsed.tab)
    setTasksSub(nextTasksSub)
    setTasksRunId(parsed.tasksRunId ?? "")
    setAdminTab(parsed.adminTab)
    setAssetPage(parsed.assetPage)
    setObservabilityPage(nextObservabilityPage)
    setSecurityPage(parsed.securityPage ?? { section: "overview" })
    setExtensionPage(parsed.extensionPage)
    setDeploySection(parsed.deploySection)
    setCatalogKind(parsed.catalogKind)
    setImageCatalogSub(
      parsed.catalogKind === "image"
        ? (!actorAdmin && (parsed.imageCatalogSub === "registries" || parsed.imageCatalogSub === "schedules")
            ? "projects"
            : (parsed.imageCatalogSub ?? "projects"))
        : "projects",
    )
    setActivePluginId(parsed.pluginId ?? "")
  }, [
    selected,
    session,
    setActivePluginId,
    setAdminTab,
    setAssetPage,
    setCatalogKind,
    setDeploySection,
    setExtensionPage,
    setImageCatalogSub,
    setObservabilityPage,
    setSecurityPage,
    setTab,
    setTasksRunId,
    setTasksSub,
    setView,
  ])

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
      imageCatalogSub: catalogKind === "image" && imageCatalogSub !== "projects" ? imageCatalogSub : undefined,
      pluginId: activePluginId || undefined,
    })
    if (nextSearch !== window.location.search) {
      window.history.pushState(null, "", `${window.location.pathname}${nextSearch}`)
    }
  }, [
    session,
    view,
    tab,
    tasksSub,
    tasksRunId,
    adminTab,
    assetPage,
    observabilityPage,
    securityPage,
    extensionPage,
    deploySection,
    catalogKind,
    imageCatalogSub,
    activePluginId,
    applyParsedRoute,
    pendingHomeTab,
    selected,
  ])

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
  }, [session, applyParsedRoute, navLockMessage, setError])

  return {
    urlInitializedRef,
  }
}
