"use client"

import { useEffect, useRef, useState } from "react"
import { Button, Checkbox, Modal, StatusBanner } from "@/components/ui"
import type { Session, Target } from "@/lib/core/client"
import { deliverBlueGreen, deployBlueGreen, inspectBlueGreen, planBlueGreen, verifyBlueGreen } from "@/lib/deploy/blue-green"
import type { Delivery, Deployment, Origin } from "@/lib/deploy/doapp"
import { useLoader } from "@/lib/hooks/use-loader"
import { DeploymentResources } from "../deploy/deployment-resources"

export function DoAppBlueGreen({ session, target, origin, request, onClose }: {
  session: Session; target: Target; origin: Origin; request: Deployment; onClose: (delivered: boolean) => void
}) {
  const inspection = useLoader(async signal => {
    const inspected = await inspectBlueGreen(session, target, origin, request, signal)
    const checkedAt = new Date().toLocaleTimeString()
    const plan = await planBlueGreen(session, target, inspected, "", signal)
    return { plan, checkedAt }
  }, [session, target.key, origin.originId, request.id])
  const plan = inspection.loading ? undefined : inspection.data?.plan
  const blocked = !plan || plan.resources.insufficient !== false || !plan.resources.spec
  const [delivery, setDelivery] = useState<Delivery>()
  const [reviewed, setReviewed] = useState(false)
  const [operation, setOperation] = useState<"deploy" | "verify" | "deliver">()
  const busy = !!operation
  const canConfirm = delivery ? reviewed : !blocked
  const [error, setError] = useState("")
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])

  async function confirm(verifyOnly = false) {
    if (!plan || pending.current || error || (!verifyOnly && !canConfirm)) return
    const controller = new AbortController()
    pending.current = controller
    setOperation(delivery ? "deliver" : verifyOnly ? "verify" : "deploy")
    try {
      if (delivery) {
        await deliverBlueGreen(session, target, plan, delivery, controller.signal)
        if (!controller.signal.aborted) onClose(true)
      } else {
        const run = verifyOnly ? verifyBlueGreen : deployBlueGreen
        const receipt = await run(session, target, plan, controller.signal)
        if (!controller.signal.aborted) setDelivery(receipt)
      }
    } catch (cause) {
      if (!controller.signal.aborted) setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      pending.current = null
      if (!controller.signal.aborted) setOperation(undefined)
    }
  }

  return <Modal size="lg" title="AI 蓝绿部署" description={<span className="break-all">{origin.name} · {target.cluster} / {target.instance} · 申请 {request.id}</span>}
    onClose={() => !pending.current && onClose(false)} hideCloseButton dismissOnOutsideClick={false}
    footer={<>
      <Button disabled={busy} onClick={() => onClose(false)}>{delivery && !error ? "暂不交付" : "关闭"}</Button>
      {inspection.error && <Button onClick={inspection.reload}>重新检查</Button>}
      {plan && !delivery && !error && <Button disabled={busy} onClick={() => void confirm(true)}>仅核验已有候选</Button>}
      {plan && !error && <Button variant="primary" disabled={busy || !canConfirm} onClick={() => void confirm()}>
        {delivery ? "交给 DoApp 审核" : "确认部署候选"}
      </Button>}
    </>}>
    <div className="space-y-4 text-sm">
      {inspection.loading && <p role="status">正在核实在用版本、评估资源并生成部署计划…</p>}
      {inspection.error && <StatusBanner tone="error">{inspection.error}</StatusBanner>}
      {plan && <>
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 break-all">
          <dt className="text-muted-foreground">在用版本</dt>
          <dd><code>{plan.active.namespace}/{plan.active.workload}</code><br /><code>{plan.active.version}</code></dd>
          <dt className="text-muted-foreground">候选版本</dt>
          <dd><code>{plan.candidate.namespace}/{plan.candidate.workload}</code><br /><code>{plan.candidate.version}</code></dd>
          {delivery?.source.type === "kubernetes" && <>
            <dt className="text-muted-foreground">候选服务</dt>
            <dd><code>{delivery.source.namespace}/{delivery.source.service}:{delivery.source.port}</code></dd>
            <dt className="text-muted-foreground">服务 UID</dt><dd><code>{delivery.source.uid}</code></dd>
            <dt className="text-muted-foreground">部署审计</dt><dd><code>#{delivery.evidenceRef}</code></dd>
          </>}
        </dl>
        {!delivery && !error && !busy && <>
          <DeploymentResources helm report={plan.resources} checkedAt={inspection.data?.checkedAt} refresh={inspection.reload} />
          {!blocked && <StatusBanner compact>将沿用内置 {plan.candidate.chart} 模板（8080 端口）、副本数和资源配置。当前流量不变。</StatusBanner>}
        </>}
        {delivery && !busy && !error && <>
          <StatusBanner tone="success">候选运行版本和服务已核验。请在部署成功后 15 分钟内交付，再到 DoApp 审核切流。暂不交付会保留候选。</StatusBanner>
          <label className="flex items-start gap-2">
            <Checkbox className="mt-0.5" checked={reviewed} onChange={event => setReviewed(event.target.checked)} />
            我已核对源站、候选镜像、回滚版本和部署审计。
          </label>
        </>}
      </>}
      {operation && <p role="status">{{
        deploy: "正在部署候选并核验运行版本和服务，请勿重复操作。",
        verify: "正在核验已有候选的运行版本、服务和审计…",
        deliver: "正在复核运行版本和服务，提交部署回执…",
      }[operation]}</p>}
      {error && <StatusBanner tone="error">{error} 请关闭窗口，核对部署审计和 DoApp 回执后再操作。</StatusBanner>}
    </div>
  </Modal>
}
