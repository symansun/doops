"use client"

import type { ManifestResource } from "@/lib/assets/assets"
import type { Session, Target } from "@/lib/core/client"
import type { TargetTab } from "@/lib/console/console-views"
import { resolveDeclarativeTargetTabPlugins } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { CurrentMachineSection } from "../console/dashboard-panel"
import { NodeInfoCard } from "../machines/node-info-card"
import { TargetManifestCard } from "../assets/target-manifest-card"
import { Button, ConsolePage } from "../ui"

export function AgentOverviewPanel({
  session,
  target,
  sessionId,
  online,
  pluginState,
  monitorEnabled,
  onSelectTab,
  onOpenSystems,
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
  onOpenSystems?: () => void
  onOpenResourceMonitor?: () => void
  onAskManifestResource?: (resource: ManifestResource) => void
  onRunningChange: (running: boolean) => void
}) {
  const targetPlugins = resolveDeclarativeTargetTabPlugins(pluginState, target.mode)

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border bg-card/60 px-4 py-3 sm:px-6">
        <div>
          <h2 className="text-base font-semibold text-foreground">Agent 运行概览</h2>
        </div>
        <div className="flex flex-wrap gap-2">
          {onOpenSystems && <Button size="sm" onClick={onOpenSystems}>关联业务与版本</Button>}
          {monitorEnabled && onOpenResourceMonitor && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenResourceMonitor}>
              查看机器资源
            </Button>
          )}
        </div>
      </div>

      <ConsolePage contentClassName="space-y-4">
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

        <TargetManifestCard
          key={target.key}
          target={target}
          mode="summary"
          onAskResource={onAskManifestResource}
        />

        <NodeInfoCard
          key={`node-info-${target.key}`}
          session={session}
          target={target}
          sessionId={sessionId}
          online={online}
          onRunningChange={onRunningChange}
        />
      </ConsolePage>
    </div>
  )
}
