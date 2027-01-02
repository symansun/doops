"use client"

import { useCallback, useEffect, useState } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import type { AutomationSubTab } from "@/lib/console/console-views"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
import {
  backgroundTaskTabBadge,
  summarizeBackgroundTasks,
  type TaskStatusSummary,
} from "@/lib/monitor/automation"
import { listBackgroundTasks } from "@/lib/monitor/background-tasks"
import { SkillTrendsPanel } from "./asset-monitor-panel"
import { BackgroundTasksPanel } from "./background-tasks-panel"
import { MonitorTaskWorkspace } from "./monitor-task-workspace"
import { Badge, Button, Card, CardContent, Inline, PageHeader, PageTabs, Stack } from "../ui"

export type AutomationTab = AutomationSubTab

export function AutomationPanel({
  session,
  targets,
  selectedTarget,
  sessionId,
  activeTab,
  initialRunId,
  focusedScheduleId,
  onTabChange,
  onRunIdChange,
  onSelectTarget,
  onOpenSkills,
  onExplainTask,
  onAskAiFollowUp,
}: {
  session: Session
  targets: Target[]
  selectedTarget: Target | null
  sessionId?: string
  activeTab?: AutomationTab
  initialRunId?: string
  focusedScheduleId?: string
  onTabChange?: (tab: AutomationTab) => void
  onRunIdChange?: (runId: string) => void
  onSelectTarget?: (target: Target) => void
  onOpenSkills?: () => void
  onExplainTask?: (prompt: string) => void
  onAskAiFollowUp?: (request: AiFollowUpRequest) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const onlineTargets = targets.filter((t) => t.status !== "offline")
  const [internalTab, setInternalTab] = useState<AutomationTab>(
    activeTab ?? (initialRunId ? "runs" : isAdmin ? "schedules" : "bg"),
  )
  const [taskSummary, setTaskSummary] = useState<TaskStatusSummary | null>(null)

  const rawTab: AutomationTab = activeTab ?? internalTab
  const currentTab: AutomationTab = !isAdmin && rawTab === "schedules" ? "bg" : rawTab
  const selectSubTab = useCallback(
    (next: AutomationTab) => {
      if (!isAdmin && next === "schedules") return
      if (activeTab === undefined) setInternalTab(next)
      onTabChange?.(next)
      if (next === "bg" || next === "trends") onRunIdChange?.("")
    },
    [activeTab, isAdmin, onTabChange, onRunIdChange],
  )

  useEffect(() => {
    if (isAdmin && focusedScheduleId) {
      if (activeTab === undefined) setInternalTab("schedules")
      onTabChange?.("schedules")
    }
  }, [focusedScheduleId, activeTab, isAdmin, onTabChange])

  // Preload lightweight background task summary for the selected target so Tab 3
  // shows a highlighted 「运行中 N」 badge immediately when active commands exist,
  // and stays clean (no misleading historical count) when idle.
  useEffect(() => {
    setTaskSummary(null)
    if (!selectedTarget) return
    let cancelled = false
    listBackgroundTasks(session, selectedTarget)
      .then((list) => {
        if (!cancelled) setTaskSummary(summarizeBackgroundTasks(list))
      })
      .catch(() => {
        if (!cancelled) setTaskSummary(null)
      })
    return () => {
      cancelled = true
    }
  }, [session, selectedTarget?.key])

  const bgBadge = backgroundTaskTabBadge(taskSummary)
  const bgTabLabel = (
    <span className="inline-flex items-center gap-1.5">
      <span>一次性后台执行</span>
      {bgBadge && <Badge variant={bgBadge.variant}>{bgBadge.label}</Badge>}
    </span>
  )

  return (
    <section aria-label="自动化" className="space-y-4">
      <PageHeader
        title="自动化"
        badge={
          <>
            <Badge variant={isAdmin ? "primary" : "outline"}>
              {isAdmin ? "全局权限" : "本人授权范围"}
            </Badge>
            {selectedTarget && (
              <Badge variant={selectedTarget.status === "offline" ? "warning" : "outline"} className="font-mono">
                当前目标：{selectedTarget.cluster}/{selectedTarget.instance}
                {selectedTarget.status === "offline" ? " · 离线" : ""}
              </Badge>
            )}
          </>
        }
        description={
          isAdmin ? (
            <>
              统一管理计划任务与巡检、查看执行记录与报告，并托管当前目标的一次性后台命令（<code className="font-mono text-xs">exec --bg</code>）。
            </>
          ) : (
            <>
              托管当前授权目标的一次性后台命令（<code className="font-mono text-xs">exec --bg</code>），并查看该目标的巡检执行记录与报告。
            </>
          )
        }
      />

      <PageTabs
        ariaLabel="自动化视图"
        value={currentTab}
        onChange={(next) => selectSubTab(next as AutomationTab)}
        items={[
          ...(isAdmin ? [{ id: "schedules" as AutomationTab, label: "计划任务" }] : []),
          { id: "runs", label: "执行记录" },
          { id: "trends", label: "巡检趋势" },
          { id: "bg", label: bgTabLabel },
        ]}
      />

      {currentTab === "schedules" || currentTab === "runs" ? (
        <MonitorTaskWorkspace
          session={session}
          targets={targets}
          selectedTarget={selectedTarget}
          activeTab={currentTab}
          initialRunId={initialRunId}
          focusedScheduleId={focusedScheduleId}
          onSelectRun={onRunIdChange}
          onClearInitialRun={() => onRunIdChange?.("")}
          onOpenSkills={onOpenSkills}
          onAskAiFollowUp={onAskAiFollowUp}
        />
      ) : currentTab === "trends" ? (
        <SkillTrendsPanel
          session={session}
          targets={targets}
          selectedTarget={selectedTarget}
          onOpenSkills={onOpenSkills}
        />
      ) : selectedTarget ? (
        <BackgroundTasksPanel
          session={session}
          target={selectedTarget}
          sessionId={sessionId}
          embedded
          onSummaryChange={setTaskSummary}
          onExplainTask={onExplainTask}
          onOpenSchedules={isAdmin ? () => selectSubTab("schedules") : undefined}
        />
      ) : (
        <Stack gap={3}>
          <Card>
            <CardContent className="space-y-3 p-5">
              <div className="space-y-1">
                <h2 className="text-base font-semibold text-foreground">选择一个 Agent 管理一次性后台执行</h2>
                <p className="text-sm text-muted-foreground">
                  一次性后台执行承接当前目标上通过 CLI <code className="font-mono text-xs">doops exec --bg</code> 或控制台提交的长耗时命令（如压测、备份、迁移），按目标 Agent 隔离展示。请选择一个目标：
                </p>
              </div>
              {targets.length === 0 ? (
                <p className="text-sm text-muted-foreground">当前没有可用的 Agent 目标。</p>
              ) : (
                <Inline gap={2} className="flex-wrap">
                  {(onlineTargets.length ? onlineTargets : targets).map((t) => (
                    <Button
                      key={t.key}
                      size="sm"
                      variant={t.status !== "offline" ? "primary" : "default"}
                      onClick={() => onSelectTarget?.(t)}
                    >
                      <span className="font-mono">{t.cluster}/{t.instance}</span>
                      {t.status === "offline" ? "（离线）" : ""}
                    </Button>
                  ))}
                </Inline>
              )}
            </CardContent>
          </Card>
        </Stack>
      )}
    </section>
  )
}
