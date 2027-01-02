"use client"

import { useEffect, useRef, useState } from "react"
import type { Session, Target } from "@/lib/core/client"
import { formatDateTime } from "@/lib/core/format"
import type { BusinessDeploymentRecord } from "@/lib/assets/assets"
import { canReadCompose, deploymentReader, readDeployment, type RuntimeEvidence } from "@/lib/assets/deployment-evidence"
import { Badge, Button, Checkbox } from "../ui"

// Keep only the last read for this login and exact business binding. Never persist in browser storage.
const snapshots = new WeakMap<Session, Map<string, RuntimeEvidence>>()

type OpenDeployment = (d: BusinessDeploymentRecord, target: Target, tab: "k8s" | "ask") => void

export function DeploymentEvidence({ session, targets, systemId, revision, deployments, onOpen }: {
  onOpen?: OpenDeployment
  systemId: string; revision?: number
  session: Session; targets: Target[]; deployments: BusinessDeploymentRecord[]
}) {
  const groups = new Map<string, BusinessDeploymentRecord[]>()
  for (const d of deployments) {
    const key = JSON.stringify([systemId, revision, d.cluster, d.instance, d.namespace, d.application])
    const group = groups.get(key) ?? []
    group.push(d)
    groups.set(key, group)
  }
  return <section className="space-y-2">
    <h3 className="text-sm font-semibold">实际运行版本与数据库依赖</h3>
    {[...groups].map(([key, records]) => {
      const [d] = records
      const target = targets.find(t => t.cluster === d.cluster && t.instance === d.instance)
      return <Observation key={JSON.stringify([key, target?.connected_at, target?.mode, target?.status, deploymentReader(target)])}
        snapshotKey={key} records={records} session={session} target={target} onOpen={onOpen} />
    })}
  </section>
}

function Observation({ session, records, target, snapshotKey, onOpen }: {
  snapshotKey: string
  session: Session; records: BusinessDeploymentRecord[]; target?: Target; onOpen?: OpenDeployment
}) {
  const [deployment] = records
  const online = target && target.status !== "offline"
  const previous = target?.status === "offline" ? snapshots.get(session)?.get(snapshotKey) : undefined
  const [confirmed, setConfirmed] = useState(false)
  const reader = deploymentReader(target, confirmed)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [result, setResult] = useState<RuntimeEvidence>()
  const request = useRef<AbortController | null>(null)
  useEffect(() => () => request.current?.abort(), [])
  async function inspect() {
    if (request.current || !target || !reader) return
    const ctrl = new AbortController()
    request.current = ctrl
    snapshots.get(session)?.delete(snapshotKey)
    setBusy(true)
    setError("")
    setResult(undefined)
    try {
      const current = await readDeployment(session, deployment, target, ctrl.signal, confirmed)
      if (ctrl.signal.aborted) return
      const saved = snapshots.get(session) ?? new Map<string, RuntimeEvidence>()
      saved.set(snapshotKey, current)
      snapshots.set(session, saved)
      setResult(current)
    } catch (reason) {
      if (ctrl.signal.aborted) return
      const code = reason instanceof Error ? reason.message : ""
      setError(code === "binding" ? "未找到唯一、在线且 UID 一致的 Deployment 绑定，请在业务拓扑中核对。"
        : code === "changed" ? "读取期间工作负载发生变化，请重新核验。"
          : reader === "compose" ? "无法核实容器，请核对项目名、服务名和目标的 Docker 访问状态。"
            : "未能读取运行证据，请检查目标连接、访问权限和返回结果是否完整。")
    } finally {
      if (!ctrl.signal.aborted) setBusy(false)
      request.current = null
    }
  }
  return <div className="space-y-2 rounded-lg border border-border p-3 text-xs">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="min-w-0 break-all font-medium">{deployment.cluster}/{deployment.instance} · {deployment.namespace} / {deployment.application}</span>
      <Button size="sm" disabled={!reader || busy} onClick={() => void inspect()}>
        {busy ? "正在核验…" : result ? "重新核验" : "核验运行版本"}
      </Button>
    </div>
    {previous && <div role="status" className="space-y-1 break-all">
      <p className="text-warning">目标离线 · 历史快照 · {previous.observedAt}，当前版本待核实。</p>
      <p>{previous.resource}</p>
      {previous.images.map(image => <p key={image}>上次运行镜像 · {image}</p>)}
    </div>}
    {records.map(d => <p key={d.database} className="break-all text-muted-foreground">
      数据库 · {d.database || "未登记"} · 关系登记时间 {formatDateTime(d.verified_at)}
    </p>)}
    {!reader && !canReadCompose(target) && !previous && <p className="text-muted-foreground">待核实 · 目标离线、不可见或不支持当前核验方式。</p>}
    {canReadCompose(target) && <label className="flex items-start gap-2 break-all">
      <Checkbox checked={confirmed} disabled={busy} onChange={e => {
        setConfirmed(e.target.checked)
        setResult(undefined)
        setError("")
      }} />
      本次按 Compose 项目「{deployment.namespace}」和服务「{deployment.application}」精确查询
    </label>}
    {reader === "kubernetes" && !result && !error && <p className="text-muted-foreground">仅核验业务拓扑中已绑定的 Deployment 和所属 Pod。</p>}
    {error && <p role="alert" className="text-warning">待核实 · {error}</p>}
    {result && <div className="space-y-1 break-all" role="status">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant={result.consistent ? "success" : "warning"}>{result.consistent ? "运行镜像一致" : "待核实"}</Badge>
        <span>{result.resource} · 读取于 {result.observedAt}</span>
      </div>
      {result.issues.map(issue => <p key={issue} className="text-warning">{issue}</p>)}
      {result.expected.map(item => <p key={item}>配置镜像 · {item}</p>)}
      {result.images.map(item => <p key={item}>运行镜像 · {item}</p>)}
      {!result.images.length && <p>没有读到可核实的运行镜像。</p>}
      {result.instances.length > 0 && <details><summary className="cursor-pointer">运行实例（{result.instances.length}）</summary>
        {result.instances.map(item => <p key={item}>{item}</p>)}
      </details>}
      {result.warnings > 0 && <p className="text-warning">kubectl 返回 {result.warnings} 条警告，请核对执行记录。</p>}
      <p className="text-muted-foreground">{result.change}</p>
    </div>}
    {onOpen && <div className="flex flex-wrap gap-2">
      <Button size="sm" disabled={!online} onClick={() => online && onOpen(deployment, target, "ask")}>AI 排查</Button>
      {reader === "kubernetes" && <Button size="sm" onClick={() => target && onOpen(deployment, target, "k8s")}>K8s</Button>}
    </div>}
  </div>
}
