"use client"

import { useEffect, useState } from "react"
import { Sparkles } from "lucide-react"
import {
  defaultDisposalPromptForFinding,
  executeControlPlaneAIPlan,
  requestControlPlaneAIPlan,
  triggerControlPlaneRetest,
  type ControlPlaneAIExecuteResponse,
  type ControlPlaneAIPlan,
  type ControlPlaneAIPlanResponse,
  type ControlPlaneFindingContext,
  type ControlPlaneRetestHint,
} from "@/lib/console/control-plane-ai"
import { ControlPlanePlanCard } from "./control-plane-plan-card"
import {
  Badge,
  Button,
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  StatusBanner,
  Textarea,
} from "../ui"

export function ControlPlaneAssistantSheet({
  open,
  onOpenChange,
  finding,
  initialMessage,
  initialPlanResult,
  onMutated,
  onSendToAgent,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  finding: ControlPlaneFindingContext | null
  initialMessage?: string
  initialPlanResult?: ControlPlaneAIPlanResponse | null
  onMutated?: (receipt: ControlPlaneAIExecuteResponse) => void
  onSendToAgent?: (message: string) => void
}) {
  const [message, setMessage] = useState("")
  const [planning, setPlanning] = useState(false)
  const [planResult, setPlanResult] = useState<ControlPlaneAIPlanResponse | null>(null)
  const [error, setError] = useState("")
  const [executingIdx, setExecutingIdx] = useState<number | null>(null)
  const [receipts, setReceipts] = useState<Record<number, ControlPlaneAIExecuteResponse>>({})
  const [retestingIdx, setRetestingIdx] = useState<number | null>(null)
  const [retestRuns, setRetestRuns] = useState<Record<number, string>>({})

  useEffect(() => {
    if (!open) return
    setMessage(initialMessage ?? defaultDisposalPromptForFinding(finding))
    setPlanResult(initialPlanResult ?? null)
    setError("")
    setExecutingIdx(null)
    setReceipts({})
    setRetestingIdx(null)
    setRetestRuns({})
  }, [open, finding, initialMessage, initialPlanResult])

  async function handlePlan(overrideMessage?: string) {
    const text = (overrideMessage ?? message).trim()
    if (!text) return
    setPlanning(true)
    setError("")
    setPlanResult(null)
    setReceipts({})
    try {
      const resp = await requestControlPlaneAIPlan(text, finding)
      setPlanResult(resp)
    } catch (err) {
      setError((err as Error).message || "生成控制面变更计划失败")
    } finally {
      setPlanning(false)
    }
  }

  async function handleConfirm(idx: number, plan: ControlPlaneAIPlan) {
    setExecutingIdx(idx)
    setError("")
    try {
      const receipt = await executeControlPlaneAIPlan(plan)
      setReceipts((prev) => ({ ...prev, [idx]: receipt }))
      onMutated?.(receipt)
    } catch (err) {
      setError((err as Error).message || "执行控制面变更失败")
    } finally {
      setExecutingIdx(null)
    }
  }

  async function handleRetest(idx: number, hint: ControlPlaneRetestHint) {
    setRetestingIdx(idx)
    setError("")
    try {
      const { runId } = await triggerControlPlaneRetest(hint)
      setRetestRuns((prev) => ({ ...prev, [idx]: runId || "triggered" }))
    } catch (err) {
      setError((err as Error).message || "触发复检失败")
    } finally {
      setRetestingIdx(null)
    }
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="w-full max-w-lg">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <Sparkles aria-hidden="true" className="size-4 text-primary" />
            <span>控制面 AI 助手</span>
          </SheetTitle>
          <SheetDescription>
            先按当前账号权限只读反查并生成变更计划，经人工核对确认后再执行受审计写入与回读验证。
          </SheetDescription>
        </SheetHeader>

        <SheetBody className="flex flex-col gap-4">
          {finding && (
            <div className="space-y-1.5 rounded-md bg-muted/40 p-3 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                {finding.check_id && <Badge variant="outline" className="font-mono">{finding.check_id}</Badge>}
                {finding.cluster && finding.instance && (
                  <Badge variant="outline" className="font-mono">{finding.cluster}/{finding.instance}</Badge>
                )}
                {finding.status && (
                  <Badge variant={finding.status === "critical" || finding.status === "error" ? "danger" : "warning"}>
                    {finding.status === "critical" || finding.status === "error"
                      ? "严重"
                      : finding.status === "warning"
                        ? "告警"
                        : finding.status}
                  </Badge>
                )}
              </div>
              {finding.check_name && <div className="font-medium text-foreground">{finding.check_name}</div>}
              {finding.detail && <div className="break-all text-muted-foreground">{finding.detail}</div>}
            </div>
          )}

          <div className="space-y-2">
            <div className="text-xs font-medium text-foreground">你想如何调整 DoOps 资产台账或监控规则？</div>
            <div className="flex flex-wrap gap-1.5">
              {[
                { label: "调整阈值", prompt: "请检查该对象关联的告警阈值与监控规则，并给出合理的阈值调整计划" },
                { label: "暂停探活", prompt: "请暂停该资产关联的定时探活或监控规则，保留台账记录" },
                { label: "清理下线资产", prompt: "请核对该已下线资产的台账与关联巡检计划，生成安全清理方案" },
              ].map((preset) => (
                <Button
                  key={preset.label}
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={planning}
                  onClick={() => setMessage(preset.prompt)}
                >
                  {preset.label}
                </Button>
              ))}
            </div>
            <Textarea
              rows={3}
              className="w-full"
              value={message}
              onChange={(e) => setMessage(e.target.value)}
              placeholder="例如：调整某站点的告警阈值、暂停定时探活，或下线已停用的历史资产"
              disabled={planning}
            />
            <div className="flex flex-wrap items-center justify-end gap-2">
              {onSendToAgent && message.trim() && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  disabled={planning}
                  data-testid="control-plane-ai-send-to-agent"
                  onClick={() => {
                    const text = message.trim()
                    onOpenChange(false)
                    onSendToAgent(text)
                  }}
                >
                  改为交给节点 Agent 执行
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="primary"
                disabled={planning || !message.trim()}
                data-testid="control-plane-ai-plan-submit"
                onClick={() => void handlePlan()}
              >
                {planning ? "正在反查台账并规划…" : "生成变更计划"}
              </Button>
            </div>
          </div>

          {error && <StatusBanner tone="error" compact>{error}</StatusBanner>}

          {planResult && (
            <div className="space-y-3 border-t border-border pt-3">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="text-foreground">{planResult.explanation}</span>
                <Badge variant="outline">
                  {planResult.planner === "llm" ? planResult.model || "模型规划" : "确定性定位"}
                </Badge>
              </div>
              {planResult.plans.length === 0 ? (
                <div className="text-xs text-muted-foreground">未匹配到可执行的控制面资产变更动作。</div>
              ) : (
                <div className="space-y-2.5">
                  {planResult.plans.map((plan, idx) => (
                    <ControlPlanePlanCard
                      key={`${plan.action}-${idx}`}
                      plan={plan}
                      embedded
                      executing={executingIdx === idx}
                      receipt={receipts[idx]}
                      retesting={retestingIdx === idx}
                      retestRunId={retestRuns[idx]}
                      onConfirm={(p) => void handleConfirm(idx, p)}
                      onRetest={(hint) => void handleRetest(idx, hint)}
                    />
                  ))}
                </div>
              )}
            </div>
          )}
        </SheetBody>

        <SheetFooter>
          <Button type="button" size="sm" variant="ghost" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
