"use client"

import { useEffect, useState } from "react"
import { Button, StatusBanner } from "@/components/ui"
import type { Session, Target } from "@/lib/core/client"
import type { ApplicationPlan } from "@/lib/deploy/application-task"
import { deploymentResources, type ResourceReport } from "@/lib/deploy/application-resources"

export function useDeploymentResources(session: Session, target: Target, plan?: ApplicationPlan) {
  const [attempt, setAttempt] = useState(0)
  const [state, setState] = useState<{ key: string; report: ResourceReport; checkedAt: string }>()
  const key = plan && JSON.stringify([session.gateway, session.userId, session.tokenId, target.cluster, target.instance, plan, attempt])
  useEffect(() => {
    setState(undefined)
    if (!key || !plan) return
    const controller = new AbortController()
    const finish = (report: ResourceReport) => setState({ key, report, checkedAt: new Date().toLocaleTimeString() })
    const fail = (message: string) => finish({ lines: [], warnings: [], gaps: [message] })
    const timer = setTimeout(() => {
      controller.abort()
      fail("评估超时，请重新评估或在确认前人工核对容量。")
    }, 10000)
    void deploymentResources(session, target, plan, controller.signal).then(report => {
      if (!controller.signal.aborted) finish(report)
    }).catch(() => {
      if (!controller.signal.aborted) fail("评估失败，请检查目标和读取权限。")
    }).finally(() => clearTimeout(timer))
    return () => { clearTimeout(timer); controller.abort() }
  }, [key])
  return { checkedAt: state?.checkedAt, report: key && state?.key === key ? state.report : undefined, refresh: () => setAttempt(n => n + 1) }
}

export function DeploymentResources({ checkedAt, report, refresh, helm }: ReturnType<typeof useDeploymentResources> & { helm: boolean }) {
  let guidance = helm
    ? "估算未覆盖新版 Chart、终止中的 Pod 和单节点调度。请核对目标版本的资源变更。"
    : "请对照目标镜像的 CPU 和内存需求核对主机余量。"
  if (report?.insufficient !== undefined) {
    guidance = report.insufficient ? "资源评估未通过，仍可核验已有候选。" : "请另行核对单节点调度和终止中的 Pod。"
  }
  return <section aria-live="polite" className="space-y-2 border-t pt-3">
    <div className="flex items-center justify-between gap-2">
      <h3 className="font-semibold">部署前资源评估</h3>
      {report && <Button size="sm" variant="ghost" onClick={refresh}>重新评估</Button>}
    </div>
    {!report ? <p className="text-muted-foreground">正在评估部署资源…</p> : <>
      {report.warnings.length > 0 && <StatusBanner tone="warning">{report.warnings.join(" ")}</StatusBanner>}
      {report.gaps.length > 0 && <p className="break-words">{report.gaps.join(" ")}</p>}
      {report.lines.map(line => <p key={line} className="text-muted-foreground">{line}</p>)}
      <p className="text-xs text-muted-foreground">{guidance} {checkedAt} 评估，仅供参考。</p>
    </>}
  </section>
}
