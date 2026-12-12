"use client"

import dynamic from "next/dynamic"
import { useMemo, useState } from "react"
import type { MonitorAssetFocus } from "@/lib/agent-monitor"
import type { Session, Target } from "@/lib/client"
import type { ResourceMonitorSubTab } from "@/lib/console-views"
import { SystemResourceMonitor } from "./system-resource-monitor"
import { Badge, Button, PageHeader, PageTabs, Skeleton } from "./ui"

const MachineAssetsPanel = dynamic(
  () => import("./machine-assets-panel").then((m) => m.MachineAssetsPanel),
  { loading: () => <Skeleton className="h-44 w-full" /> },
)

export function ResourceMonitorHub({
  session,
  targets,
  subTab,
  clusterFilter,
  onSubTabChange,
  onOpenAgentMonitor,
  onOpenInspection,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  subTab: ResourceMonitorSubTab
  panel?: string
  targetKey?: string
  clusterFilter?: string
  onSubTabChange: (next: ResourceMonitorSubTab, nextTargetKey?: string) => void
  onPanelChange?: (next: "series" | "skill") => void
  onTargetKeyChange?: (nextTargetKey: string) => void
  onOpenAgentMonitor?: (cluster: string, instance: string, focus?: MonitorAssetFocus) => void
  onOpenInspection?: (runId?: string) => void
  onOpenSkillCenter?: () => void
  onDeployAgent?: () => void
}) {
  const effectiveSubTab: "fleet" | "ledger" = subTab === "ledger" ? "ledger" : "fleet"
  const [ledgerMachineId, setLedgerMachineId] = useState<string | null>(null)

  const onlineTargets = useMemo(
    () => targets.filter((t) => t.status !== "offline"),
    [targets],
  )

  return (
    <section aria-label="机器资源" className="space-y-4">
      <PageHeader
        title="机器资源"
        badge={
          <>
            <Badge variant="outline">机器监控与资产台账</Badge>
            <Badge variant="outline">
              管理 Agent：在线 {onlineTargets.length} / 共 {targets.length} 个
            </Badge>
          </>
        }
        description="统一查看所有机器的 CPU、内存、磁盘、网络监控状态并管理机器台账与受管 SSH 采样（Agent 维度监控位于「Agent 连接与用量」）。"
      />

      <PageTabs
        ariaLabel="机器资源视图"
        value={effectiveSubTab}
        onChange={(next) => {
          if (next === "fleet") setLedgerMachineId(null)
          onSubTabChange(next as ResourceMonitorSubTab)
        }}
        items={[
          { id: "fleet", label: "机器资源监控" },
          { id: "ledger", label: "机器资产台账" },
        ]}
      />

      {effectiveSubTab === "fleet" ? (
        <SystemResourceMonitor
          session={session}
          targets={targets}
          clusterFilter={clusterFilter}
          onOpenTarget={
            onOpenAgentMonitor
              ? (cluster, instance, _tab, focus) => onOpenAgentMonitor(cluster, instance, focus)
              : undefined
          }
          onOpenRunDetail={onOpenInspection ? (runId) => onOpenInspection(runId) : undefined}
          onOpenMachineLedger={(machineId) => {
            setLedgerMachineId(machineId)
            onSubTabChange("ledger")
          }}
        />
      ) : (
        <MachineAssetsPanel
          key={ledgerMachineId || "all"}
          session={session}
          targets={onlineTargets}
          directory={targets}
          initialPage={ledgerMachineId ? { section: "machines", machineId: ledgerMachineId } : undefined}
          renderTargetAction={({ target, label }) =>
            target && onOpenAgentMonitor ? (
              <Button
                size="sm"
                onClick={() => onOpenAgentMonitor(target.cluster, target.instance)}
              >
                {label}
              </Button>
            ) : (
              <span className="font-mono text-xs text-muted-foreground">
                {target ? `${target.cluster}/${target.instance}` : label}
              </span>
            )
          }
          onOpenInspection={onOpenInspection}
        />
      )}
    </section>
  )
}
