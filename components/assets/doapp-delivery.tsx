"use client"

import { useState, type FormEvent } from "react"
import { Button, Checkbox, Input, Modal, Select, StatusBanner } from "@/components/ui"
import type { Delivery, DeliveryEvidence, Deployment, Origin } from "@/lib/deploy/doapp"

type Props = {
  origin: Origin
  revision: number
  request?: Deployment
  evidence?: DeliveryEvidence
  port?: number
  onDeliver: (payload: Delivery) => Promise<void>
  onClose: () => void
}

export function DoAppDelivery({ origin, revision, request, evidence, port, onDeliver, onClose }: Props) {
  const [type, setType] = useState<Delivery["source"]["type"]>("host")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || error) return
    const data = new FormData(event.currentTarget)
    const field = (key: string) => String(data.get(key) ?? "").trim()
    const common = { scheme: field("scheme"), port: Number(field("port")) }
    setBusy(true)
    try {
      await onDeliver({
        action: "deliver",
        revision,
        requestId: request?.id,
        evidenceRef: field("evidenceRef"),
        reviewed: data.has("reviewed"),
        version: field("version") || undefined,
        rollbackVersion: field("rollbackVersion") || undefined,
        source: type === "kubernetes"
          ? { ...common, type, namespace: field("namespace"), service: field("service"), uid: field("uid") }
          : { ...common, type, host: field("host"), hostHeader: field("hostHeader") || undefined, entryPath: field("entryPath") || undefined },
      })
    } catch (cause) {
      setError((cause as Error).message)
      setBusy(false)
    }
  }

  return (
    <Modal
      title={request ? "交付部署回执" : "交给 DoApp"}
      description={<span className="break-all">{origin.name} · <code>{origin.targetRef}</code> · 候选版本 {revision}{request && <> · 申请 <code>{request.id}</code></>}</span>}
      size="lg"
      onClose={() => !busy && onClose()}
      hideCloseButton={busy}
      dismissOnOutsideClick={false}
      footer={<>
        <Button disabled={busy} onClick={onClose}>{error ? "关闭并刷新回执" : "取消"}</Button>
        <Button form="doapp-deliver" type="submit" variant="primary" disabled={busy || !!error}>{busy ? "交付中…" : "确认交付"}</Button>
      </>}
    >
      <form id="doapp-deliver" onSubmit={submit} className="space-y-3 text-xs">
        <p className="text-muted-foreground">仅登记源站，仍须在 DoApp 审核发布。请填写隧道能访问的实际目标，勿填公网入口、回环地址或预览链接。</p>
        <fieldset disabled={busy || !!error} className="grid min-w-0 gap-3 sm:grid-cols-2">
          <label className="grid min-w-0 gap-1">源站类型
            <Select aria-label="源站类型" value={type} disabled={busy || !!error} onChange={(e) => setType(e.target.value as typeof type)}>
              <option value="host">主机 / 容器</option>
              <option value="static">静态站 / SPA</option>
              <option value="kubernetes">Kubernetes Service</option>
            </Select>
          </label>
          <label className="grid min-w-0 gap-1">协议
            <Select name="scheme" aria-label="协议" defaultValue="https" disabled={busy || !!error}>
              <option value="https">HTTPS</option><option value="http">HTTP</option>
            </Select>
          </label>
          {type === "kubernetes" ? <>
            <Field name="namespace" label="命名空间" required />
            <Field name="service" label="Service 名称" required />
            <Field name="uid" label="Service UID" required />
          </> : <>
            <Field name="host" label="源站主机" placeholder="origin.internal" required />
            <Field name="hostHeader" label="Host 头（选填）" placeholder="app.internal" />
            <Field name="entryPath" label="入口路径（选填）" placeholder="/" />
          </>}
          <label className="grid min-w-0 gap-1">服务端口
            <Input name="port" required className="font-mono" type="number" min="1" max="65535" defaultValue={port} />
          </label>
          <Field name="version" label="制品版本" value={request?.version} suggestion={evidence?.version} required={!!request || type === "static"} />
          <Field name="rollbackVersion" label="回滚版本" value={request?.rollbackVersion} required={!!request || type === "static"} />
          <label className="grid gap-1 sm:col-span-2">运维审计编号（审计记录中 # 后的数字）
            <Input name="evidenceRef" defaultValue={evidence?.auditId} inputMode="numeric" className="font-mono" required pattern="[1-9][0-9]*" placeholder="本人在此目标近 15 分钟内的成功操作" />
          </label>
          <label className="flex items-start gap-2 leading-5 sm:col-span-2">
            <Checkbox name="reviewed" required className="mt-0.5" />
            我已逐项核对审计证据与源站、制品及回滚版本。系统仅校验执行人、目标、时间和成功状态。
          </label>
        </fieldset>
        {error && <StatusBanner tone="warning">{error} 请先核对回执，勿重复交付。</StatusBanner>}
      </form>
    </Modal>
  )
}

function Field({ name, label, required, value, suggestion, placeholder }: {
  name: string; label: string; required?: boolean; value?: string; suggestion?: string; placeholder?: string
}) {
  return <label className="grid min-w-0 gap-1">{label}
    <Input key={name} name={name} required={required} className="font-mono" defaultValue={value ?? suggestion} readOnly={value !== undefined} placeholder={placeholder} maxLength={253} pattern="\S+" />
  </label>
}
