"use client"

import { useMemo, useState } from "react"
import type { MonitorAssetFocus } from "@/lib/agent/agent-monitor"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import type { ResourceMonitorSubTab } from "@/lib/console/console-views"
import { MachineTargetMonitor } from "../machines/machine-target-monitor-panel"
import { SystemResourceMonitor } from "./system-resource-monitor-panel"
import { Badge, PageHeader, PageTabs } from "../ui"

// 机器资源 is the single home of the resource plane (hosts / containers / K8s /
// sites collected by Skills): fleet overview plus one machine's time series,
// alert rules and on-demand inspection. Agent connection health lives in
// 「Agent 连接与用量」; the machine ledger lives in 「资产台账 → 机器资产」.
export function ResourceMonitorHub({
  session,
  targets,
  selectedTarget,
  subTab,
  targetKey,
  clusterFilter,
  onSubTabChange,
  onTargetKeyChange,
  onOpenInspection,
  onOpenSkillCenter,
  onOpenMachineLedger,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  subTab: ResourceMonitorSubTab
  targetKey?: string
  clusterFilter?: string
  onSubTabChange: (next: ResourceMonitorSubTab, nextTargetKey?: string) => void
  onTargetKeyChange?: (nextTargetKey: string) => void
  onOpenInspection?: (runId?: string) => void
  onOpenSkillCenter?: () => void
  onOpenMachineLedger?: (machineId?: string) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  // Non-admins have no fleet-wide view; they always see their own sources.
  const effectiveSubTab: "fleet" | "target" = isAdmin && subTab !== "target" ? "fleet" : "target"
  const [focus, setFocus] = useState<{ targetKey: string; focus: MonitorAssetFocus } | null>(null)

  const onlineCount = useMemo(() => targets.filter((t) => t.status !== "offline").length, [targets])

  return (
    <section aria-label="机器资源" className="space-y-4">
      <PageHeader
        title="机器资源"
        badge={
          <Badge variant="outline">
            采集来源：在线 {onlineCount} / 共 {targets.length} 个
          </Badge>
        }
        description={
          isAdmin
            ? "查看机器的 CPU、内存、磁盘、进程等资源状态，配置告警规则并按需巡检。Agent 自身的连接与用量见「Agent 连接与用量」，机器登记与 SSH 凭据绑定见「资产台账 → 机器资产」。"
            : "查看已授权节点的 CPU、内存、磁盘与进程等资源状态，并按需查看巡检详情。"
        }
      />

      {isAdmin && (
        <PageTabs
          ariaLabel="机器资源视图"
          value={effectiveSubTab}
          onChange={(next) => onSubTabChange(next as ResourceMonitorSubTab)}
          items={[
            { id: "fleet", label: "机器总览" },
            { id: "target", label: "单机监控" },
          ]}
        />
      )}

      {effectiveSubTab === "fleet" ? (
        <SystemResourceMonitor
          session={session}
          targets={targets}
          clusterFilter={clusterFilter}
          onOpenTarget={(cluster, instance, _tab, nextFocus) => {
            const nextKey = `${cluster}/${instance}`
            setFocus(nextFocus ? { targetKey: nextKey, focus: nextFocus } : null)
            onSubTabChange("target", nextKey)
          }}
          onOpenRunDetail={onOpenInspection ? (runId) => onOpenInspection(runId) : undefined}
          onOpenMachineLedger={onOpenMachineLedger ? (machineId) => onOpenMachineLedger(machineId) : undefined}
        />
      ) : (
        <MachineTargetMonitor
          key={targetKey ?? "default"}
          session={session}
          targets={targets}
          selectedTarget={selectedTarget}
          targetKey={targetKey}
          focus={focus && focus.targetKey === targetKey ? focus.focus : null}
          clusterId={clusterFilter}
          onTargetKeyChange={(nextKey) => {
            setFocus(null)
            if (onTargetKeyChange) onTargetKeyChange(nextKey)
            else onSubTabChange("target", nextKey)
          }}
          onOpenInspection={onOpenInspection ? () => onOpenInspection() : undefined}
          onOpenSkillCenter={onOpenSkillCenter}
        />
      )}
    </section>
  )
}
