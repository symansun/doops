"use client"

import { Maximize2, PanelRightClose } from "lucide-react"
import dynamic from "next/dynamic"
import { buildCatalogAssetPrompt, buildManifestResourcePrompt } from "@/lib/assets/asset-agent-link"
import type { AdminGrantFilterContext } from "@/lib/admin/authorization-links"
import type { ChangelogRelease } from "@/lib/console/changelog"
import type { WebsiteLaunch } from "@/lib/deploy/doapp"
import type { Session, Target } from "@/lib/core/client"
import { returnOriginLabel, type AiFollowUpRequest, type ReturnOrigin } from "@/lib/console/console-navigation"
import { consoleScopeKey } from "@/lib/console/console-persistence"
import type { RefreshTrigger } from "@/lib/console/console-refresh"
import {
  CONSOLE_HOME,
  defaultPluginCenterSubTab,
  targetTabLabel,
  type AdminTab,
  type AssetArea,
  type AutomationSubTab,
  type CatalogKind,
  type ConsoleNavEntry,
  type ConsoleView,
  type DeploySection,
  type ExtensionPage,
  type ImageCatalogSubTab,
  type ObservabilityArea,
  type ObservabilityPage,
  type PluginCenterSubTab,
  type ResourceMonitorSubTab,
  type SecurityPage,
  type TargetTab as Tab,
} from "@/lib/console/console-views"
import type { CredentialType } from "@/lib/credentials/credentials"
import { randomSession } from "@/lib/core/gateway"
import {
  canNavigateDestination,
  findPluginView,
  isPluginEnabled,
} from "@/lib/plugins/resolver"
import type { PluginStateResponse, PluginOwnerRef } from "@/lib/plugins/types"
import type { VulnerabilityDraftInput } from "@/lib/security/vulnerabilities"
import { pageNavigationBlocker } from "@/lib/agent/shell-blocks"
import { AgentOverviewPanel } from "../agent/agent-overview-panel"
import { AssetInventory, assetReturnLabel, type AssetPage, type SystemFocus } from "../assets/asset-inventory-panel"
import type { WhatsNewOpen } from "@/lib/hooks/use-console-shell"
import { DeployView } from "../deploy/deploy-view"
import { GlobalSearchDialog } from "./global-search-dialog"
import { SparkIcon } from "../shared/icons"
import { ObservabilityHub, observabilityReturnLabel } from "../monitor/observability-panel"
import { OnboardingGuide } from "./onboarding-guide"
import { PluginCenterPanel } from "../plugins/plugin-center-panel"
import { PluginErrorBoundary } from "../plugins/plugin-error-boundary"
import { ResourceCatalogPanel, resourceAddress, type CatalogRow } from "../assets/resource-catalog-panel"
import { Button, ConsolePage, StatusBanner } from "../ui"
import { WhatsNewDialog } from "./whats-new-dialog"

export const pluginPanelLoading = (label: string) => () => (
  <div role="status" className="flex min-h-48 items-center justify-center p-6 text-sm text-muted-foreground">
    正在加载{label}…
  </div>
)

export const FilesPanel = dynamic(() => import("../files/files-panel").then((m) => m.FilesPanel), { loading: pluginPanelLoading("文件库") })
export const WebsitePanel = dynamic(() => import("../assets/website-panel").then((m) => m.WebsitePanel), { loading: pluginPanelLoading("网站工作台") })
export const K8sPanel = dynamic(() => import("../assets/k8s-panel").then((m) => m.K8sPanel), { loading: pluginPanelLoading("Kubernetes 面板") })
export const ImagePanel = dynamic(() => import("../assets/image-panel").then((m) => m.ImagePanel), { loading: pluginPanelLoading("镜像工作台") })
export const ImageLedgerPanel = dynamic(() => import("../assets/image-ledger-panel").then((m) => m.ImageLedgerPanel), { loading: pluginPanelLoading("镜像台账") })
export const SkillPluginHost = dynamic(() => import("../plugins/skill-plugin-host").then((m) => m.SkillPluginHost), { loading: pluginPanelLoading("声明式插件工作台") })
export const SecurityCenterHub = dynamic(() => import("../security/security-center-panel").then((m) => m.SecurityCenterHub), { loading: pluginPanelLoading("DoSecurity 安全中心") })

export type CredentialLaunchContext = {
  nonce: number
  initialView: "target" | "managed"
  focusType?: CredentialType
  returnTo?: {
    view: ConsoleView
    tab: Tab
    deploySection?: DeploySection
    catalogKind?: CatalogKind
    label: string
    description: string
  }
}

export function ConsoleGlobalModals({
  showGuide,
  isAdmin,
  closeGuide,
  globalSearchOpen,
  setGlobalSearchOpen,
  session,
  view,
  blockTerminalSwitch,
  setError,
  setNeedsTarget,
  setAssetOrigin,
  setView,
  openAssetPage,
  openAssetArea,
  navigateDestination,
  openCredentialsForTarget,
  whatsNewOpen,
  releaseVersion,
  changelog,
  closeWhatsNew,
}: {
  showGuide: boolean
  isAdmin: boolean
  closeGuide: () => void
  globalSearchOpen: boolean
  setGlobalSearchOpen: (open: boolean) => void
  session: Session
  view: ConsoleView
  blockTerminalSwitch: () => boolean
  setError: (msg: string) => void
  setNeedsTarget: (val: boolean) => void
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setView: (next: ConsoleView) => void
  openAssetPage: (next: AssetPage) => void
  openAssetArea: (area: AssetArea, focusSystem?: SystemFocus) => void
  navigateDestination: (dest: ConsoleNavEntry["destination"]) => void
  openCredentialsForTarget: (opts?: {
    targetKey?: string
    focusType?: CredentialType
    initialView?: "target" | "managed"
  }) => void
  whatsNewOpen: WhatsNewOpen | null
  releaseVersion: string
  changelog: ChangelogRelease[]
  closeWhatsNew: (opts: { quietToday: boolean }) => void
}) {
  return (
    <>
      {showGuide && <OnboardingGuide isAdmin={isAdmin} onClose={closeGuide} />}
      <GlobalSearchDialog
        open={globalSearchOpen}
        onOpenChange={setGlobalSearchOpen}
        session={session}
        onNavigate={(nav, item) => {
          if (nav.type === "assets") {
            if (nav.area === "machines" && nav.machineId) {
              if (view !== "assets" && blockTerminalSwitch()) return
              setError("")
              setNeedsTarget(false)
              setAssetOrigin(null)
              setView("assets")
              openAssetPage({ section: "machines", machineId: nav.machineId })
              return
            }
            if (nav.area === "systems") {
              const systemId = item.kind === "system" ? item.id : item.attributes?.system_id
              const siteUrl = item.kind === "website" ? item.attributes?.url : undefined
              if (typeof systemId !== "string" || !systemId) { setError("此条搜索结果缺少业务系统编号，请刷新搜索。"); return }
              openAssetArea("systems", { systemId, siteUrl: typeof siteUrl === "string" ? siteUrl : undefined })
              return
            }
            openAssetArea(nav.area)
            return
          }
          if (nav.type === "catalog") {
            navigateDestination({ view: "catalog", kind: nav.kind })
            return
          }
          openCredentialsForTarget({
            targetKey: nav.targetKey,
            initialView: nav.targetKey ? "target" : "managed",
          })
        }}
      />
      {whatsNewOpen && releaseVersion && changelog.length > 0 && (
        <WhatsNewDialog
          releases={changelog}
          mode={whatsNewOpen.mode}
          sinceVersion={whatsNewOpen.sinceVersion}
          hasUnseen={whatsNewOpen.hasUnseen}
          onClose={closeWhatsNew}
        />
      )}
    </>
  )
}

export function ConsoleReturnContextBar({
  view,
  resource,
  fromAsset,
  assetOrigin,
  showCompareReturn,
  selected,
  skillRunning,
  blockPageSwitch,
  blockTerminalSwitch,
  setCatalogKind,
  openView,
  setAssetOrigin,
  setView,
  openAssetPage,
  setObservabilityPage,
  setSecurityPage,
  setTasksSub,
  setTasksRunId,
  selectTab,
  setFilesInitialPath,
}: {
  view: ConsoleView
  resource: CatalogRow | null
  fromAsset: boolean | undefined
  assetOrigin: { origin: ReturnOrigin; targetKey: string; scope: string } | null
  showCompareReturn: boolean
  selected: Target | null
  skillRunning: boolean
  blockPageSwitch: () => boolean
  blockTerminalSwitch: () => boolean
  setCatalogKind: (kind: CatalogKind) => void
  openView: (next: ConsoleView) => void
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setView: (next: ConsoleView) => void
  openAssetPage: (next: AssetPage) => void
  setObservabilityPage: (next: ObservabilityPage) => void
  setSecurityPage: (next: SecurityPage) => void
  setTasksSub: (next: AutomationSubTab) => void
  setTasksRunId: (id: string) => void
  selectTab: (next: Tab) => void
  setFilesInitialPath: (path: string | null) => void
}) {
  return (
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
                if (origin.view === "home") {
                  openView(CONSOLE_HOME)
                } else if (origin.view === "assets") {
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

                openView("console")
                selectTab("ask")
              }}
            >
              返回 {selected.cluster}/{selected.instance} 数据库工作台
            </Button>
            <span className="text-muted-foreground">已切至跨环境数据库差异检查</span>
          </>
        )}
      </div>
    </section>
  )
}

export function ConsoleCatalogSection({
  session,
  catalogKind,
  imageCatalogSub,
  setImageCatalogSub,
  directory,
  selected,
  onlineSelected,
  pluginState,
  currentOwningPlugin,
  blockTerminalSwitch,
  selectTarget,
  setSessionId,
  setAssetOrigin,
  setCatalogContext,
  setCredentialLaunch,
  setError,
  openView,
  selectTab,
  openTargetConsoleTool,
  openTargetAskWithPrompt,
}: {
  session: Session
  catalogKind: CatalogKind
  imageCatalogSub: ImageCatalogSubTab
  setImageCatalogSub: (sub: ImageCatalogSubTab) => void
  directory: Target[]
  selected: Target | null
  onlineSelected: Target | null
  pluginState: PluginStateResponse | null
  currentOwningPlugin: PluginOwnerRef | null
  blockTerminalSwitch: () => boolean
  selectTarget: (target: Target) => boolean
  setSessionId: (id: string) => void
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setCatalogContext: (val: { row: CatalogRow; targetKey: string; sessionId: string; scope: string } | null) => void
  setCredentialLaunch: (val: CredentialLaunchContext | null) => void
  setError: (msg: string) => void
  openView: (next: ConsoleView) => void
  selectTab: (next: Tab) => void
  openTargetConsoleTool: (
    target: Target,
    nextTab: Tab,
    opts?: {
      namespace?: string
      operationId?: string
      origin?: ReturnOrigin | null
      clearCatalog?: boolean
      websiteDomain?: string
    },
  ) => void
  openTargetAskWithPrompt: (target: Target, prompt: string, origin?: ReturnOrigin | null) => void
}) {
  return (
    catalogKind === "k8s" || catalogKind === "credentials" ? null : <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? catalogKind} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
          {catalogKind === "image" ? (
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

                onOperate={(row, target) => {
                  if (row.kind === "repository" || row.kind === "database") {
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
                        : `正在为仓库「${row.name}」管理 Git 令牌凭据（用于读取代码）；私有仓库绑定并激活后，可在仓库目录填入凭据名。`,
                    },
                  })
                } : undefined}
              />
            </>
          )}</PluginErrorBoundary>
  )
}

export function ConsolePlatformHubView({
  view,
  session,
  isAdmin,
  targets,
  directory,
  selected,
  onlineSelected,
  sessionId,
  clusterAvailable,
  pluginState,
  pluginStatus,
  currentOwningPlugin,
  assetPage,
  observabilityPage,
  setObservabilityPage,
  securityPage,
  setSecurityPage,
  extensionPage,
  setExtensionPage,
  skillTargetFocus,
  setSkillTargetFocus,
  deploySection,
  blockTerminalSwitch,
  setError,
  setNeedsTarget,
  setAssetOrigin,
  setView,
  openView,
  selectTab,
  openAssetPage,
  openAssetArea,
  openObservabilityArea,
  openPluginCenter,
  openAdminGrants,
  openAdminUsers,
  openCredentialsForTarget,
  openCredentials,
  openAgentSetup,
  setAdminTab,
  setAutomationFocusScheduleId,
  setTasksSub,
  setTasksRunId,
  navigateDestination,
  refresh,
  refreshPlugins,
  openTargetConsoleTool,
  openTargetAskWithPrompt,
  openAskWithPrompt,
  openAiFollowUp,
  openFileInLibrary,
  setSkillRunning,
}: {
  view: "assets" | "observability" | "security" | "extensions" | "deploy"
  session: Session
  isAdmin: boolean
  targets: Target[]
  directory: Target[]
  selected: Target | null
  onlineSelected: Target | null
  sessionId: string
  clusterAvailable: boolean | undefined
  pluginState: PluginStateResponse | null
  pluginStatus: "loading" | "ready" | "unsupported" | "error"
  currentOwningPlugin: PluginOwnerRef | null
  assetPage: AssetPage
  observabilityPage: ObservabilityPage
  setObservabilityPage: (page: ObservabilityPage) => void
  securityPage: SecurityPage
  setSecurityPage: (page: SecurityPage) => void
  extensionPage: ExtensionPage
  setExtensionPage: (page: ExtensionPage) => void
  skillTargetFocus: string
  setSkillTargetFocus: (key: string) => void
  deploySection: DeploySection
  blockTerminalSwitch: () => boolean
  setError: (msg: string) => void
  setNeedsTarget: (val: boolean) => void
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setView: (next: ConsoleView) => void
  openView: (next: ConsoleView) => void
  selectTab: (next: Tab) => void
  openAssetPage: (next: AssetPage) => void
  openAssetArea: (area: AssetArea, focusSystem?: SystemFocus) => void
  openObservabilityArea: (
    area: ObservabilityArea,
    opts?: {
      monitorSub?: ResourceMonitorSubTab
      targetKey?: string
      preserveOrigin?: boolean
    },
  ) => void
  openPluginCenter: (opts?: { sub?: PluginCenterSubTab; slug?: string; targetKey?: string }) => void
  openAdminGrants: (ctx: AdminGrantFilterContext) => void
  openAdminUsers: () => void
  openCredentialsForTarget: (opts?: {
    targetKey?: string
    focusType?: CredentialType
    initialView?: "target" | "managed"
  }) => void
  openCredentials?: () => void
  openAgentSetup: () => void
  setAdminTab: (tab: AdminTab | undefined) => void
  setAutomationFocusScheduleId: (id: string) => void
  setTasksSub: (sub: AutomationSubTab) => void
  setTasksRunId: (id: string) => void
  navigateDestination: (dest: ConsoleNavEntry["destination"]) => void
  refresh: (trigger?: RefreshTrigger) => Promise<void>
  refreshPlugins: (opts?: { force?: boolean }) => Promise<void>
  openTargetConsoleTool: (
    target: Target,
    nextTab: Tab,
    opts?: {
      namespace?: string
      operationId?: string
      origin?: ReturnOrigin | null
      clearCatalog?: boolean
      websiteDomain?: string
    },
  ) => void
  openTargetAskWithPrompt: (target: Target, prompt: string, origin?: ReturnOrigin | null) => void
  openAskWithPrompt: (prompt: string, dedicatedSessionId?: string, origin?: ReturnOrigin | null) => void
  openAiFollowUp: (req: AiFollowUpRequest) => void
  openFileInLibrary: (filePath: string, target?: Target | null) => void
  setSkillRunning: (running: boolean) => void
}) {
  if (view === "assets") return (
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
  )
  if (view === "observability") return (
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
        onOpenAssetArea={openAssetArea}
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
  )
  if (view === "security") return (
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
  )
  if (view === "extensions") return (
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
  )
  return (
    <PluginErrorBoundary pluginId={currentOwningPlugin?.id ?? deploySection} pluginName={currentOwningPlugin?.name} onGoHome={() => openView(CONSOLE_HOME)}>
      <DeployView section={deploySection} onSection={(nextSection) => navigateDestination({ view: "deploy", section: nextSection })} session={session} target={onlineSelected} kubernetesAvailable={clusterAvailable} sessionId={sessionId} onEnterConsole={() => { openView("console"); refresh("user") }}
        onOpenCredentials={openCredentials} />
    </PluginErrorBoundary>
  )
}

export function ConsoleTargetToolSection({
  blueGreenEnabled,
  tab,
  session,
  selected,
  onlineSelected,
  directory,
  sessionId,
  clusterAvailable,
  isAdmin,
  loading,
  pluginState,
  resource,
  websiteLaunch,
  assetNamespace,
  filesInitialPath,
  setFilesInitialPath,
  selectTab,
  openView,
  onOpenSystems,
  openObservabilityArea,
  openTargetAskWithPrompt,
  openAskWithPrompt,
  openTerminalWithCommand,
  openPluginCenter,
  openAiFollowUp,
  changeSession,
  refresh,
  setTasksSub,
  setTasksRunId,
  setError,
  setSkillRunning,
}: {
  tab: Tab
  session: Session
  selected: Target
  onlineSelected: Target | null
  directory: Target[]
  onOpenSystems?: () => void
  sessionId: string
  clusterAvailable: boolean | undefined
  isAdmin: boolean
  loading: boolean
  pluginState: PluginStateResponse | null
  resource: CatalogRow | null
  websiteLaunch?: WebsiteLaunch
  blueGreenEnabled: boolean
  assetNamespace: string
  filesInitialPath: string | null
  setFilesInitialPath: (path: string | null) => void
  selectTab: (next: Tab) => void
  openView: (next: ConsoleView) => void
  openObservabilityArea: (
    area: ObservabilityArea,
    opts?: {
      monitorSub?: ResourceMonitorSubTab
      targetKey?: string
    },
  ) => void
  openTargetAskWithPrompt: (target: Target, prompt: string, origin?: ReturnOrigin | null) => void
  openAskWithPrompt: (prompt: string, dedicatedSessionId?: string, origin?: ReturnOrigin | null) => void
  openTerminalWithCommand: (command?: string, options?: { openAiSplit?: boolean; aiPrompt?: string }) => void
  openPluginCenter: (opts?: { sub?: PluginCenterSubTab }) => void
  openAiFollowUp: (req: AiFollowUpRequest) => void
  changeSession: (next: string) => void
  refresh: (trigger?: RefreshTrigger) => Promise<void>
  setTasksSub: (sub: AutomationSubTab) => void
  setTasksRunId: (id: string) => void
  setError: (msg: string) => void
  setSkillRunning: (running: boolean) => void
}) {
  return tab === "overview" ? (
    <AgentOverviewPanel
      key={selected.key}
      session={session}
      target={selected}
      sessionId={sessionId}
      online={Boolean(onlineSelected)}
      pluginState={pluginState}
      monitorEnabled={!pluginState || isPluginEnabled(pluginState, "doops.inspection")}
      onSelectTab={selectTab}
      onOpenSystems={onOpenSystems}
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
        {tab === "website" && (
          <WebsitePanel
            key={`website-${selected.key}-${sessionId}-${websiteLaunch?.domain}-${websiteLaunch?.evidence?.auditId}`}
            initialLaunch={websiteLaunch}
            blueGreenEnabled={blueGreenEnabled}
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
  )
}

export function ConsoleAgentSplitBanners({
  terminalSplitAi,
  skillRunning,
  selectTab,
  setTerminalAiOpen,
  terminalAiNotice,
  setTerminalAiNotice,
  detectedVulnImport,
  vulnImportReceipt,
  vulnImportBusy,
  commitDetectedVulnImport,
  setAssetOrigin,
  setSecurityPage,
  openView,
}: {
  terminalSplitAi: boolean
  skillRunning: boolean
  selectTab: (tab: Tab) => void
  setTerminalAiOpen: (open: boolean) => void
  terminalAiNotice: string
  setTerminalAiNotice: (msg: string) => void
  detectedVulnImport: { signature: string; drafts: readonly VulnerabilityDraftInput[] }
  vulnImportReceipt: { signature: string; message: string } | null
  vulnImportBusy: boolean
  commitDetectedVulnImport: () => Promise<void>
  setAssetOrigin: (val: { origin: ReturnOrigin; targetKey: string; scope: string } | null) => void
  setSecurityPage: (page: SecurityPage) => void
  openView: (view: ConsoleView) => void
}) {
  return (
    <>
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
    </>
  )
}

export function ConsoleSecondaryStatusBanners({
  view,
  tab,
  selected,
  onlineSelected,
  hasAgentRuntime,
  agentBusy,
  stoppingAgent,
  onSelectAskTab,
  onStopAgentTurn,
  generalError,
  isAdmin,
  pluginState,
  pluginError,
  onRetryPlugins,
  pluginDisabledInPage,
  currentOwningPlugin,
  onGoHome,
  terminalCmdRunning,
  onViewTerminal,
  restoreNotice,
  onDismissRestoreNotice,
}: {
  view: ConsoleView
  tab: Tab
  selected: Target | null
  onlineSelected: Target | null
  hasAgentRuntime: boolean
  agentBusy: { text: string; openLabel: string; stopLabel: string } | null
  stoppingAgent: boolean
  onSelectAskTab: () => void
  onStopAgentTurn: () => void
  generalError: string | null
  isAdmin: boolean
  pluginState: PluginStateResponse | null
  pluginError: string | null
  onRetryPlugins: () => void
  pluginDisabledInPage: boolean
  currentOwningPlugin: PluginOwnerRef | null
  onGoHome: () => void
  terminalCmdRunning: boolean
  onViewTerminal: () => void
  restoreNotice: string
  onDismissRestoreNotice: () => void
}) {
  return (
    <>
      {view === "console" && onlineSelected && hasAgentRuntime && agentBusy && (
        <StatusBanner
          tone="warning"
          data-testid="agent-busy-banner"
          className="flex shrink-0 flex-wrap items-center gap-2 rounded-none border-x-0 border-t-0 px-4"
        >
          <span className="min-w-0 flex-1">{agentBusy.text}</span>
          <Button size="sm" variant="ghost" onClick={onSelectAskTab} className="shrink-0">
            {agentBusy.openLabel}
          </Button>
          <Button
            size="sm"
            variant="danger-outline"
            disabled={stoppingAgent}
            onClick={onStopAgentTurn}
            className="shrink-0"
          >
            {stoppingAgent ? "停止中…" : agentBusy.stopLabel}
          </Button>
        </StatusBanner>
      )}
      {generalError && (
        <StatusBanner tone="error" className="shrink-0 rounded-none border-x-0 border-t-0 px-4">
          {generalError}
        </StatusBanner>
      )}
      {isAdmin && pluginState && !pluginState.supported && (
        <StatusBanner tone="warning" data-testid="plugin-unsupported-banner" className="shrink-0 rounded-none border-x-0 border-t-0 px-4">
          当前 Gateway 版本不支持插件与场景配置（<code>/v1/plugins</code> 返回 404），控制台已按「全功能模式」兼容展示。
        </StatusBanner>
      )}
      {pluginError && (
        <StatusBanner tone="warning" data-testid="plugin-error-banner" className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span>{pluginError}</span>
          <Button size="sm" variant="ghost" onClick={onRetryPlugins}>重试</Button>
        </StatusBanner>
      )}
      {pluginDisabledInPage && currentOwningPlugin && (
        <StatusBanner tone="warning" data-testid="plugin-inpage-disabled-banner" className="flex shrink-0 items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span>「{currentOwningPlugin.name}」插件已被管理员停用，当前页面仍保留以便完成收尾，离开后将无法重新进入。</span>
          <Button size="sm" variant="ghost" onClick={onGoHome}>返回首页</Button>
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
            onClick={onViewTerminal}
            className="shrink-0"
          >
            查看终端
          </Button>
        </StatusBanner>
      )}
      {restoreNotice && (
        <StatusBanner tone="warning" className="flex shrink-0 items-center gap-2 rounded-none border-x-0 border-t-0 px-4">
          <span className="min-w-0 flex-1">{restoreNotice}</span>
          <Button size="sm" variant="ghost" onClick={onDismissRestoreNotice} className="shrink-0">
            知道了
          </Button>
        </StatusBanner>
      )}
    </>
  )
}
