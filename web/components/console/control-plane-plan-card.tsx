"use client"

import { CheckCircle2, RefreshCw, ShieldAlert } from "lucide-react"
import {
  controlPlaneRiskLabel,
  type ControlPlaneAIExecuteResponse,
  type ControlPlaneAIPlan,
  type ControlPlaneRetestHint,
} from "@/lib/console/control-plane-ai"
import { Badge, Button } from "../ui"

export function ControlPlanePlanCard({
  plan,
  embedded = false,
  executing = false,
  receipt,
  retesting = false,
  retestRunId,
  onConfirm,
  onRetest,
}: {
  plan: ControlPlaneAIPlan
  embedded?: boolean
  executing?: boolean
  receipt?: ControlPlaneAIExecuteResponse | null
  retesting?: boolean
  retestRunId?: string | null
  onConfirm: (plan: ControlPlaneAIPlan) => void
  onRetest?: (hint: ControlPlaneRetestHint) => void
}) {
  const risk = controlPlaneRiskLabel(plan.risk)
  const retestHint = receipt?.retest_hint ?? plan.retest_hint
  // Embedded mode inside Sheet/Modal uses a flat tinted block without full border to satisfy anti-nesting guardrails.
  const shellClass = embedded
    ? "flex flex-col gap-2.5 rounded-md bg-muted/40 p-3 text-xs"
    : "flex flex-col gap-2.5 rounded-md border border-border bg-muted/30 p-3 text-xs"

  return (
    <div data-testid="control-plane-plan-card" className={shellClass}>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0 space-y-0.5">
          <div className="font-medium text-foreground">{plan.title}</div>
          <div className="text-muted-foreground">{plan.summary}</div>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {typeof plan.expected_revision === "number" && (
            <Badge variant="outline">rev {plan.expected_revision}</Badge>
          )}
          <Badge variant={risk.variant}>{risk.label}</Badge>
        </div>
      </div>

      {plan.impact.length > 0 && (
        <ul className="space-y-1 pl-4 text-muted-foreground list-disc">
          {plan.impact.map((line) => (
            <li key={line}>{line}</li>
          ))}
        </ul>
      )}

      {plan.warnings && plan.warnings.length > 0 && (
        <div className="space-y-1 text-warning">
          {plan.warnings.map((w) => (
            <div key={w} className="flex items-start gap-1.5">
              <ShieldAlert aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
              <span>{w}</span>
            </div>
          ))}
        </div>
      )}

      {!plan.permitted && plan.permission_reason && (
        <div role="alert" className="flex items-start gap-1.5 text-destructive">
          <ShieldAlert aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
          <span>{plan.permission_reason}</span>
        </div>
      )}

      {receipt ? (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border pt-2">
          <div className="flex items-center gap-1.5 text-success">
            <CheckCircle2 aria-hidden="true" className="size-3.5 shrink-0" />
            <span>
              {receipt.summary}
              {receipt.verified ? " · 已回读确认" : ""}
              {typeof receipt.revision === "number" ? `（rev ${receipt.revision}）` : ""}
            </span>
          </div>
          {retestHint && onRetest && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={retesting}
              onClick={() => onRetest(retestHint)}
            >
              <RefreshCw aria-hidden="true" className={retesting ? "size-3.5 animate-spin" : "size-3.5"} />
              <span>{retestRunId ? "已触发复检" : retestHint.label}</span>
            </Button>
          )}
        </div>
      ) : (
        <div className="flex items-center justify-end gap-2 border-t border-border pt-2">
          <Button
            type="button"
            size="sm"
            variant={plan.risk === "high" ? "danger" : "primary"}
            disabled={!plan.permitted || executing}
            data-testid="control-plane-plan-confirm"
            onClick={() => onConfirm(plan)}
          >
            {executing ? "正在执行并回读…" : "确认执行"}
          </Button>
        </div>
      )}
    </div>
  )
}
