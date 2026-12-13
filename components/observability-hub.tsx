"use client"

import dynamic from "next/dynamic"
import {
  type AdminTab,
  type AssetArea,
  type ObservabilityPage,
  type TargetTab as WorkspaceTab,
} from "@/lib/console-views"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { canNavigateDestination } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"

const observabilityLoading = (label: string) => () => (
  <div role="status" className="flex min-h-48 items-center justify-center p-6 text-sm text-muted-foreground">
    正在加载{label}…
  </div>
)

const SituationalDashboardPanel = dynamic(
  () => import("./situational-dashboard-panel").then((m) => m.SituationalDashboardPanel),
  { loading: observabilityLoading("业务态势") },
)
const ResourceMonitorHub = dynamic(
  () => import("./resource-monitor-hub").then((m) => m.ResourceMonitorHub),
  { loading: observabilityLoading("机器资源") },
)
const AssetPlatformPanel = dynamic(
  () => import("./asset-platform-panel").then((m) => m.AssetPlatformPanel),
  { loading: observabilityLoading("Agent 连接与用量") },
)

export function observabilityReturnLabel(page: ObservabilityPage): string {
  if (page.section === "situation") return "返回业务态势"
  if (page.section === "monitor") return "返回机器资源"
  return "返回 Agent 连接与用量"
}

function toTargetModel(cluster: string, instance: string, liveTargets: Target[]): Target {
  const key = `${cluster}/${instance}`
  const live = liveTargets.find((item) => item.key === key)
  if (live) return live
  return { key, cluster, instance, status: "offline", sessions: [] }
}

export function ObservabilityHub({
  session,
  targets,
  directory,
  selectedTarget,
  page,
  onPage,
  pluginState,
  onOpenMonitorTarget,
  onOpenResourceMonitor,
  onOpenAssetArea,
  onOpenMachineLedger,
  onOpenSkillCenter,
  onOpenAutomation,
  onOpenAdmin,
  onDeployAgent,
  onRunningChange,
}: {
  session: Session
  targets: Target[]
  directory: Target[]
  selectedTarget?: Target | null
  page: ObservabilityPage
  onPage: (page: ObservabilityPage) => void
  pluginState?: PluginStateResponse | null
  onOpenMonitorTarget?: (target: Target, tab: WorkspaceTab, origin: ObservabilityPage, operationId?: string) => void
  onOpenResourceMonitor?: (origin: ObservabilityPage, targetKey?: string) => void
  onOpenAssetArea?: (area: AssetArea) => void
  onOpenMachineLedger?: (machineId?: string) => void
  onOpenSkillCenter?: () => void
  onOpenAutomation?: (opts?: { sub?: "schedules" | "runs" | "bg"; runId?: string; scheduleId?: string }) => void
  onOpenAdmin?: (tab?: AdminTab) => void
  onDeployAgent?: () => void
  onRunningChange?: (running: boolean) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const automationAllowed = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin }).ok
  const pluginsAllowed = canNavigateDestination({ view: "extensions", area: "plugins" }, pluginState, { isAdmin }).ok
  const resourceMonitorAllowed = canNavigateDestination({ view: "observability", area: "monitor" }, pluginState, { isAdmin }).ok

  const openAutomationRun = automationAllowed && onOpenAutomation
    ? (runId?: string) => {
        onOpenAutomation(runId ? { sub: "runs", runId } : { sub: "schedules" })
      }
    : undefined

  const openResourceMonitor = resourceMonitorAllowed
    ? (targetKey?: string) => {
        if (onOpenResourceMonitor) {
          onOpenResourceMonitor(page, targetKey)
          return
        }
        onPage(
          targetKey
            ? { section: "monitor", sub: "target", targetKey }
            : { section: "monitor", sub: "fleet" },
        )
      }
    : undefined

  const scope = isAdmin
    ? "admin"
    : JSON.stringify(
        targets
          .filter((target) => target.status !== "offline")
          .map(({ cluster, instance }) => JSON.stringify([cluster, instance]))
          .sort(),
      )

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div
        key={JSON.stringify([scope, page.section, page.section === "monitor" ? "monitor" : page.section === "board" ? "board" : page])}
        className="min-h-0 flex-1 overflow-auto p-4"
      >
        {page.section === "situation" ? (
          <SituationalDashboardPanel
            session={session}
            targets={targets}
            subTab={page.sub ?? "dashboard"}
            onSubTabChange={(nextSub) =>
              onPage({
                section: "situation",
                ...(nextSub !== "dashboard" ? { sub: nextSub } : {}),
                ...(page.clusterId ? { clusterId: page.clusterId } : {}),
              })
            }
            clusterFilter={page.clusterId}
            onOpenTarget={
              onOpenMonitorTarget
                ? (cluster, instance, tab) => onOpenMonitorTarget(toTargetModel(cluster, instance, directory), tab, page)
                : undefined
            }
            onOpenInspection={openAutomationRun}
            onOpenResourceMonitor={openResourceMonitor}
            onOpenArea={
              onOpenAssetArea
                ? (area) => {
                    const check = canNavigateDestination({ view: "assets", area }, pluginState, { isAdmin })
                    if (!check.ok) return
                    onOpenAssetArea(area)
                  }
                : undefined
            }
          />
        ) : page.section === "monitor" ? (
          <ResourceMonitorHub
            session={session}
            targets={directory}
            selectedTarget={selectedTarget}
            subTab={page.sub ?? "fleet"}
            targetKey={page.targetKey}
            clusterFilter={page.clusterId}
            onSubTabChange={(next, nextTargetKey) =>
              onPage({
                section: "monitor",
                sub: next,
                ...(next === "target" && (nextTargetKey ?? page.targetKey)
                  ? { targetKey: nextTargetKey ?? page.targetKey }
                  : {}),
                ...(page.clusterId ? { clusterId: page.clusterId } : {}),
              })
            }
            onTargetKeyChange={(nextTargetKey) =>
              onPage({
                section: "monitor",
                sub: "target",
                targetKey: nextTargetKey,
                ...(page.clusterId ? { clusterId: page.clusterId } : {}),
              })
            }
            onOpenInspection={openAutomationRun}
            onOpenSkillCenter={pluginsAllowed ? onOpenSkillCenter : undefined}
            onOpenMachineLedger={onOpenMachineLedger}
          />
        ) : (
          <AssetPlatformPanel
            session={session}
            targets={targets}
            initialClusterId={page.clusterId}
            initialTab={page.tab}
            onClusterChange={(clusterId) =>
              onPage(
                clusterId
                  ? {
                      section: "board",
                      ...(page.tab ? { tab: page.tab } : {}),
                      clusterId,
                    }
                  : {
                      section: "board",
                      ...(page.tab ? { tab: page.tab } : {}),
                    },
              )
            }
            onTabChange={(nextTab) =>
              onPage({
                section: "board",
                ...(nextTab !== "overview" ? { tab: nextTab } : {}),
                ...(page.clusterId ? { clusterId: page.clusterId } : {}),
              })
            }
            onOpenTarget={
              onOpenMonitorTarget
                ? (target, tab, operationId) => onOpenMonitorTarget(target, tab, page, operationId)
                : undefined
            }
            onOpenResourceMonitor={openResourceMonitor}
            onOpenAdminInstances={onOpenAdmin ? () => onOpenAdmin("instances") : undefined}
            onDeployAgent={onDeployAgent}
            onRunningChange={onRunningChange}
          />
        )}
      </div>
    </div>
  )
}
