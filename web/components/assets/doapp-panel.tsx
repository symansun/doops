"use client"

import { ArrowUpRight, RefreshCw } from "lucide-react"
import { useEffect, useState } from "react"
import { Badge, Button, Modal, Select, StatusBanner } from "@/components/ui"
import { browserSessionStorage, consoleScopeKey, readStored, writeStored } from "@/lib/console/console-persistence"
import { deploymentReader } from "@/lib/assets/deployment-evidence"
import type { Session, Target } from "@/lib/core/client"
import { getPairing, matchDomain, matchingDeliveryEvidence, originLabels, readRequests, readStatus, requestLabels, submitAction, type Deployment, type Mutation, type Origin, type Receipt, type WebsiteLaunch } from "@/lib/deploy/doapp"
import { useLoader } from "@/lib/hooks/use-loader"
import { DoAppBlueGreen } from "./doapp-blue-green"
import { DoAppDelivery } from "./doapp-delivery"

export function useDoApp(session: Session, target: Target, domain: string, blueGreenEnabled: boolean, initialLaunch?: WebsiteLaunch) {
  const [launch, setLaunch] = useState(initialLaunch)
  // Persist only the selection, never the permission, ownership decision or draft.
  const key = `doops.doapp:${consoleScopeKey(session)}:${target.key}`
  const [selectedId, setSelectedId] = useState(() => readStored(browserSessionStorage(), key))
  const [delivery, setDelivery] = useState<{ port?: number; request?: Deployment }>()
  const directory = useLoader((signal) => getPairing(target, signal), [session, target.key], { enabled: !session.demo })
  const origins = directory.data?.enabled ? directory.data.origins : []
  const selected = domain ? matchDomain(origins, domain) : origins.find((o) => o.originId === selectedId)
  useEffect(() => {
    if (directory.data?.enabled && selected) writeStored(browserSessionStorage(), key, selected.originId)
  }, [key, directory.data, selected])
  const status = useLoader((signal) => readStatus(target, selected!.originId, signal), [selected?.originId], { enabled: !!selected })
  const receipt = selected && status.data?.originId === selected.originId ? status.data : null
  const managed = Boolean(receipt?.sites.length)
  return {
    session, directory, origins, selected, receipt, status, managed, delivery, setDelivery,
    blueGreen: blueGreenEnabled && !session.demo && deploymentReader(target) === "kubernetes",
    evidence: matchingDeliveryEvidence(launch, target, origins, selected),
    select(originId: string) {
      setLaunch(undefined)
      setDelivery(undefined)
      setSelectedId(originId)
      writeStored(browserSessionStorage(), key, originId || null)
    },
    pending: !session.demo && (directory.loading || !!directory.error || (!!selected && (!receipt || status.loading))),
  }
}

type Bridge = ReturnType<typeof useDoApp>

export function DoAppPanel({ bridge, target, onSelect, disabled }: {
  bridge: Bridge; target: Target; onSelect: (origin?: Origin) => void; disabled: boolean
}) {
  const { directory, origins, selected } = bridge
  if (directory.error) return <StatusBanner tone="warning">
    无法核实站点归属。{directory.error} <Button size="sm" onClick={directory.reload}>重试配对</Button>
  </StatusBanner>
  if (directory.loading) return <p role="status" className="text-sm text-muted-foreground">正在读取 DoApp 配对…</p>
  if (!directory.data?.enabled) return null
  return (
    <section aria-label="DoApp 接入" className="card-surface min-w-0 space-y-3 p-4">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2">
          <ArrowUpRight aria-hidden className="size-5 shrink-0 text-primary" />
          <h2 className="text-base font-semibold">DoApp 接入</h2>
          {bridge.managed && <Badge variant="primary">已接管入口</Badge>}
        </div>
        {!!origins.length && <Select aria-label="配对业务系统" value={selected?.originId ?? ""} disabled={disabled}
          className="w-full sm:w-80" onChange={(event) => onSelect(origins.find((item) => item.originId === event.target.value))}>
          <option value="">选择已配对的业务系统</option>
          {origins.map((item) => <option key={item.originId} value={item.originId}>{item.name} · {item.domain || item.originId}</option>)}
        </Select>}
      </header>
      {selected ? <OriginDetail key={selected.originId} target={target} origin={selected} bridge={bridge} disabled={disabled} /> :
        <p className="text-sm text-muted-foreground">{origins.length ? "选择业务系统，核对源站与部署申请。未接管的网站可继续使用 Nginx 运维。" : "当前目标没有可用的业务系统配对，请核查目标授权与 Gateway 配置。"}</p>}
    </section>
  )
}

function ActiveEvidence({ site }: { site: Receipt["sites"][number] }) {
  const expiry = Date.parse(site.activeExpiresAt ?? "")
  const [expired, setExpired] = useState(() => !(expiry > Date.now()))
  useEffect(() => {
    if (expired) return
    const timer = setTimeout(() => setExpired(true), expiry - Date.now())
    return () => clearTimeout(timer)
  }, [expiry, expired])
  if (!expired) return <span className="text-muted-foreground">在用核验有效至 <time dateTime={site.activeExpiresAt}>{new Date(expiry).toLocaleString()}</time></span>
  return <StatusBanner compact tone="warning" className="w-full break-all">
    在用核验证据已过期或缺失。请重新核验同一版本 <code>{site.activeVersion}</code>、同一 Service <code>{site.activeNamespace}/{site.activeService}</code>（UID <code>{site.activeUID}</code>），通过“交给 DoApp”提交回执，待 DoApp 审核续期后再部署。
  </StatusBanner>
}

type Confirmation = Extract<Mutation, { action: "withdraw" | "claim" | "reject" }>

function OriginDetail({ target, origin, bridge, disabled }: {
  target: Target; origin: Origin; bridge: Bridge; disabled: boolean
}) {
  const { receipt, status, delivery, setDelivery } = bridge
  const requests = useLoader((signal) => readRequests(target, origin, signal), [origin.originId])
  const [requestId, setRequestId] = useState("")
  const request = requests.data?.find((item) => item.id === requestId) ?? requests.data?.[0]
  const [confirm, setConfirm] = useState<Confirmation>()
  const [candidate, setCandidate] = useState<Deployment>()
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState("")
  const [error, setError] = useState("")
  const locked = disabled || busy || status.loading || !receipt || !!error

  function refresh() {
    setError("")
    setMessage("")
    requests.reload()
    status.reload()
  }

  async function write(change: Mutation) {
    setBusy(true)
    try {
      await submitAction(target, origin.originId, change)
      setDelivery(undefined)
      refresh()
      setMessage({ deliver: "候选已交付，请到 DoApp 审核发布。", withdraw: "已撤回候选，在用站点保持原策略。", claim: "已领取，请部署并核验候选版本，再交付回执。", reject: "已拒绝申请。" }[change.action])
    } catch (cause) {
      if (change.action === "deliver") throw cause
      setError((cause as Error).message)
    } finally {
      setConfirm(undefined)
      setBusy(false)
    }
  }

  return (
    <>
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <code className="break-all">{origin.targetRef} / {origin.originId}</code>
        {status.loading ? <span role="status">正在核对回执…</span> : receipt && <>
          <Badge variant={receipt.state === "verified" ? "success" : "outline"}>{receipt.rolledBack ? "已回滚至在用版本" : originLabels[receipt.state]}</Badge>
          {receipt.revision > 0 && <span className="text-muted-foreground">候选修订 {receipt.revision} {receipt.updatedAt && new Date(receipt.updatedAt).toLocaleString()}</span>}
        </>}
        <Button size="sm" className="sm:ml-auto" onClick={refresh} disabled={busy || status.loading || requests.loading}>
          <RefreshCw aria-hidden className="size-3.5" />刷新回执
        </Button>
        <Button size="sm" variant="primary" onClick={() => setDelivery({})} disabled={locked}>交给 DoApp</Button>
        {receipt && receipt.revision > 0 && !receipt.rolledBack && receipt.state !== "withdrawn" &&
          <Button size="sm" variant="danger-outline" onClick={() => setConfirm({ action: "withdraw", revision: receipt.revision + 1 })} disabled={locked}>撤回候选</Button>}
      </div>
      {receipt?.sites.map((site) => <div key={site.slug} className="flex flex-wrap items-center gap-2 text-xs">
        <code className="break-all">{site.slug}</code>
        {site.activeVersion && <span className="break-all">在用版本 <code>{site.activeVersion}</code></span>}
        <span>站点修订 {site.revision}</span>
        <Badge variant={site.state === "verified" ? "success" : "warning"}>{originLabels[site.state]}</Badge>
        {site.state !== "disabled" && (site.gatewaysTotal ?? 0) > 0 &&
          <span>网关已同步 {site.gatewaysApplied ?? 0}/{site.gatewaysTotal}</span>}
        {site.activeService && site.activeVersion && (receipt.state === "verified" || receipt.rolledBack) &&
          <ActiveEvidence key={site.activeExpiresAt} site={site} />}
      </div>)}
      {status.error && <StatusBanner tone="warning">无法核实站点归属。{status.error}</StatusBanner>}
      <div className="flex flex-wrap items-center gap-2 border-t pt-3 text-xs">
        <span className="font-medium">部署申请</span>
        {requests.loading ? <span role="status">正在读取申请…</span> : requests.error ? <StatusBanner tone="warning">{requests.error}</StatusBanner> :
          request ? <>
            <Select aria-label="部署申请" title={request.id} className="w-full sm:w-64" scale="sm" value={request.id} onChange={(e) => setRequestId(e.target.value)} disabled={busy}>
              {requests.data?.map((item) => <option key={item.id} value={item.id}>{requestLabels[item.state]} · {item.id}</option>)}
            </Select>
            <span className="break-all">制品 <code>{request.version}</code> · 回滚 <code>{request.rollbackVersion}</code></span>
            {request.state === "pending" && <Button size="sm" disabled={locked} onClick={() => setConfirm({ action: "claim", requestId: request.id })}>领取申请</Button>}
            {(request.state === "pending" || request.state === "claimed") && <Button size="sm" variant="danger-outline" disabled={locked} onClick={() => setConfirm({ action: "reject", requestId: request.id })}>拒绝申请</Button>}
            {request.state === "claimed" && bridge.blueGreen && <Button size="sm" variant="primary" disabled={locked} onClick={() => setCandidate(request)}>AI 蓝绿部署</Button>}
            {request.state === "claimed" && <Button size="sm" disabled={locked} onClick={() => setDelivery({ request })}>交付部署回执</Button>}
          </> : <span className="text-muted-foreground">暂无申请</span>}
      </div>
      {message && <StatusBanner compact>{message}</StatusBanner>}
      {error && <StatusBanner tone="warning">{error} 请先刷新回执，再核对操作结果。</StatusBanner>}
      {confirm && <Modal size="sm" title={confirm.action === "withdraw" ? "撤回候选" : confirm.action === "claim" ? "领取申请" : "拒绝申请"}
        onClose={() => !busy && setConfirm(undefined)} hideCloseButton={busy}
        footer={<>
          <Button disabled={busy} onClick={() => setConfirm(undefined)}>取消</Button>
          <Button disabled={busy} variant={confirm.action === "claim" ? "primary" : "danger-outline"} onClick={() => void write(confirm)}>{busy ? "提交中…" : "确认操作"}</Button>
        </>}>
        <p className="break-all text-sm">{origin.name} · <code>{origin.targetRef} / {origin.originId}</code></p>
        <p className="mt-2 break-all text-sm">{confirm.action === "withdraw" ? "撤回后无法用此候选新建或恢复站点。在用入口不会自动关闭，请在 DoApp 单独停用。" :
          <>申请 <code>{confirm.requestId}</code> · 制品 <code>{request?.version}</code> · 回滚 <code>{request?.rollbackVersion}</code>。{confirm.action === "claim" ? "领取后仍需在目标上执行部署并核验。" : "此申请将结束。"}</>}</p>
      </Modal>}
      {candidate && bridge.blueGreen && <DoAppBlueGreen session={bridge.session} target={target} origin={origin} request={candidate}
        onClose={(delivered) => {
          setCandidate(undefined)
          refresh()
          if (delivered) setMessage("候选已交付，请到 DoApp 审核切流。")
        }} />}
      {delivery && receipt && <DoAppDelivery {...delivery} evidence={delivery.request || delivery.port ? undefined : bridge.evidence} origin={origin} revision={receipt.revision + 1} onDeliver={write} onClose={() => { setDelivery(undefined); refresh() }} />}
    </>
  )
}
