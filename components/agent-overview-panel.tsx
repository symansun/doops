"use client"

import type { ManifestResource } from "@/lib/assets"
import type { Session, Target } from "@/lib/client"
import type { TargetTab } from "@/lib/console-views"
import { resolveDeclarativeTargetTabPlugins } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { CurrentMachineSection } from "./dashboard-panel"
import { NodeInfoCard } from "./node-info-card"
import { TargetManifestCard } from "./target-manifest-card"
import { Button } from "./ui"

export function AgentOverviewPanel({
  session,
  target,
  sessionId,
  online,
  pluginState,
  monitorEnabled,
  onSelectTab,
  onOpenResourceMonitor,
  onAskManifestResource,
  onRunningChange,
}: {
  session: Session
  target: Target
  sessionId: string
  online: boolean
  pluginState: PluginStateResponse | null
  monitorEnabled: boolean
  onSelectTab: (tab: TargetTab) => void
  onOpenResourceMonitor?: () => void
  onAskManifestResource?: (resource: ManifestResource) => void
  onRunningChange: (running: boolean) => void
}) {
  const targetPlugins = resolveDeclarativeTargetTabPlugins(pluginState, target.mode)

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border bg-card/60 px-4 py-3 sm:px-6">
        <div>
          <h2 className="text-base font-semibold text-foreground">Agent 运行概览</h2>
          <p className="text-xs text-muted-foreground">查看当前 Agent 的连接、运行状态和最近同步摘要。</p>
        </div>
        {monitorEnabled && onOpenResourceMonitor && (
          <Button type="button" size="sm" variant="ghost" className="shrink-0" onClick={onOpenResourceMonitor}>
            查看机器资源
          </Button>
        )}
      </div>

      <div className="min-h-0 flex-1 space-y-4 overflow-auto p-4 sm:p-6">
        <CurrentMachineSection selected={target} />

        {targetPlugins.length > 0 && (
          <section aria-label="目标场景扩展" className="card-surface flex flex-wrap items-center justify-between gap-2 p-4">
            <span className="text-xs font-medium text-muted-foreground">目标场景扩展页签</span>
            <div className="flex flex-wrap gap-1.5">
              {targetPlugins.map((plugin) => (
                <Button
                  key={plugin.id}
                  size="sm"
                  variant="default"
                  onClick={() => onSelectTab(`plugin:${plugin.id}` as TargetTab)}
                >
                  {plugin.manifest?.ui.slots.target_tab?.label || plugin.name}
                </Button>
              ))}
            </div>
          </section>
        )}

        {!session.demo && (
          <TargetManifestCard
            key={target.key}
            target={target}
            mode="summary"
            onAskResource={onAskManifestResource}
          />
        )}

        <NodeInfoCard
          key={`node-info-${target.key}`}
          session={session}
          target={target}
          sessionId={sessionId}
          online={online}
          onRunningChange={onRunningChange}
        />
      </div>
    </div>
  )
}
