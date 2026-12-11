"use client"

import {
  defaultPluginCenterSubTab,
  type ExtensionPage,
  type PluginCenterSubTab,
} from "@/lib/console-views"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { canNavigateDestination } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { AppCenterPanel } from "./plugins/app-center-panel"
import { PluginCenterPanel } from "./plugins/plugin-center-panel"

export function ExtensionsHub({
  session,
  targets,
  page,
  onPage,
  pluginState,
  pluginStatus = "ready",
  onRefreshPlugins,
  onOpenPlugin,
  onOpenAutomation,
}: {
  session: Session
  targets: Target[]
  page: ExtensionPage
  onPage: (page: ExtensionPage) => void
  pluginState?: PluginStateResponse | null
  pluginStatus?: "loading" | "ready" | "unsupported" | "error"
  onRefreshPlugins?: () => Promise<void>
  onOpenPlugin?: (pluginId: string) => void
  onOpenAutomation?: (opts?: { sub?: "schedules" | "runs" | "bg"; runId?: string; scheduleId?: string }) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const automationAllowed = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin }).ok
  const pluginsAllowed = canNavigateDestination({ view: "extensions", area: "plugins" }, pluginState, { isAdmin }).ok
  const openAutomationRun = automationAllowed && onOpenAutomation
    ? (runId?: string) => {
        onOpenAutomation(runId ? { sub: "runs", runId } : { sub: "schedules" })
      }
    : undefined

  const pluginCenterSub: PluginCenterSubTab =
    page.section === "plugins"
      ? (page.sub ?? defaultPluginCenterSubTab(isAdmin))
      : defaultPluginCenterSubTab(isAdmin)

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 overflow-auto p-4">
        {page.section === "apps" ? (
          <AppCenterPanel
            session={session}
            pluginState={pluginState ?? null}
            pluginStatus={pluginStatus}
            onRefreshPlugins={onRefreshPlugins}
            onOpenPlugin={onOpenPlugin}
            onOpenPluginCenter={
              pluginsAllowed
                ? () => onPage({ section: "plugins", sub: defaultPluginCenterSubTab(isAdmin) })
                : undefined
            }
          />
        ) : (
          <PluginCenterPanel
            session={session}
            targets={targets}
            subTab={pluginCenterSub}
            initialSkillSlug={page.slug}
            pluginState={pluginState ?? null}
            pluginStatus={pluginStatus}
            onSubTabChange={(next) => onPage({ section: "plugins", sub: next })}
            onRefreshPlugins={onRefreshPlugins ?? (async () => {})}
            onOpenInspection={openAutomationRun}
          />
        )}
      </div>
    </div>
  )
}
