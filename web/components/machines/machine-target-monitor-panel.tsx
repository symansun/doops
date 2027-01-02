"use client"

import { useEffect, useMemo, useState } from "react"
import type { MonitorAssetFocus } from "@/lib/agent/agent-monitor"
import type { Session, Target } from "@/lib/core/client"
import { targetModeLabel } from "@/lib/core/gateway"
import { AgentMonitor } from "../monitor/asset-monitor-panel"
import { Badge, EmptyState, Select, Stack } from "../ui"

// resolveMonitorSource picks the monitoring source (the Agent that collects the
// machine's samples). Offline sources stay selectable so history remains readable.
export function resolveMonitorSource(
  key: string | undefined,
  targets: Target[],
  selectedTarget?: Target | null,
): Target | null {
  if (key) {
    const matched = targets.find((t) => t.key === key)
    if (matched) return matched
    const slash = key.indexOf("/")
    if (slash > 0 && slash < key.length - 1) {
      return { key, cluster: key.slice(0, slash), instance: key.slice(slash + 1), status: "offline", sessions: [] }
    }
  }
  if (selectedTarget) {
    return targets.find((t) => t.key === selectedTarget.key) ?? selectedTarget
  }
  return targets.find((t) => t.status !== "offline") ?? targets[0] ?? null
}

// MachineTargetMonitor is the single-machine view of 机器资源: time series,
// alert records, threshold rules and on-demand inspection for one source.
// Agent connection health lives in 「Agent 连接与用量」, not here.
export function MachineTargetMonitor({
  session,
  targets,
  selectedTarget,
  targetKey,
  focus,
  clusterId,
  onTargetKeyChange,
  onOpenInspection,
  onOpenSkillCenter,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  targetKey?: string
  focus?: MonitorAssetFocus | null
  clusterId?: string
  onTargetKeyChange?: (nextTargetKey: string) => void
  onOpenInspection?: () => void
  onOpenSkillCenter?: () => void
}) {
  const [localKey, setLocalKey] = useState(targetKey ?? "")
  const [localFocus, setLocalFocus] = useState<MonitorAssetFocus | null>(focus ?? null)

  useEffect(() => {
    setLocalFocus(focus ?? null)
  }, [focus])
  const effectiveKey = targetKey ?? localKey
  const active = useMemo(
    () => resolveMonitorSource(effectiveKey || undefined, targets, selectedTarget),
    [effectiveKey, targets, selectedTarget],
  )
  const options = useMemo(() => {
    if (!active || targets.some((t) => t.key === active.key)) return targets
    return [active, ...targets]
  }, [active, targets])

  return (
    <Stack gap={4}>
      <div className="flex flex-wrap items-center justify-between gap-3 border-b pb-3">
        <div className="flex flex-wrap items-center gap-2">
          <label className="flex items-center gap-2 text-xs text-muted-foreground">
            <span>采集来源</span>
            <Select
              aria-label="选择机器监控采集来源"
              scale="sm"
              className="w-64 font-mono"
              value={active?.key ?? ""}
              disabled={options.length === 0}
              onChange={(e) => {
                setLocalFocus(null)
                setLocalKey(e.target.value)
                onTargetKeyChange?.(e.target.value)
              }}
            >
              {options.length === 0 ? (
                <option value="">暂无可见采集来源</option>
              ) : (
                options.map((t) => (
                  <option key={t.key} value={t.key}>
                    {t.cluster}/{t.instance}
                    {t.status === "offline" ? " · 离线（历史曲线）" : ""}
                  </option>
                ))
              )}
            </Select>
          </label>
          {active && (
            <>
              <Badge variant={active.status === "offline" ? "warning" : "success"}>
                {active.status === "offline" ? "来源离线" : "来源在线"}
              </Badge>
              <Badge variant="outline">{targetModeLabel(active.mode)}</Badge>
            </>
          )}
        </div>
        <span className="text-xs text-muted-foreground">
          查看该来源下主机、容器、K8s 与站点的时序曲线、告警记录与阈值规则；来源离线时仍可查阅历史。
        </span>
      </div>

      {active ? (
        <AgentMonitor
          key={active.key}
          session={session}
          target={active}
          clusterId={clusterId}
          initialFocus={localFocus}
          onOpenInspection={onOpenInspection}
          onOpenSkillCenter={onOpenSkillCenter}
        />
      ) : (
        <EmptyState
          title="当前账号暂无可见的采集来源"
          description="接入 Agent 或获得目标授权后，即可查看机器时序曲线并配置阈值告警规则。"
        />
      )}
    </Stack>
  )
}
