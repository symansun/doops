"use client"

import { useEffect, useRef, useState } from "react"
import { History, Send, Sparkles } from "lucide-react"
import { Badge, Button, Modal, StatusBanner, Textarea } from "@/components/ui"
import { RpcError, type Session, type Target } from "@/lib/core/client"
import { canReadCompose, deploymentReader, type RuntimeEvidence } from "@/lib/assets/deployment-evidence"
import { DeploymentResources, useDeploymentResources } from "./deployment-resources"
import { planApplication } from "@/lib/deploy/application-planner"
import {
  applicationHistory, applyApplication, verifyApplication, type ApplicationEvent, type ApplicationPlan,
} from "@/lib/deploy/application-task"
import {
  deploymentCandidates, deploymentReply, inspectCandidate, matchCandidate, nextQuestion, runtimeFor, versionChoices, type Candidate,
} from "@/lib/deploy/application-dialogue"

type Props = {
  session: Session
  target: Target
  initialIntent?: string
  onClose: () => void
  onOpenWebsite?: (target: Target, domain: string, evidence?: { auditId: number; version: string }) => void
}

type Facts = Partial<ApplicationPlan>
const actionName = { deploy: "部署", rollback: "回滚" }
const statuses: Record<string, string> = { running: "执行中", success: "工具已返回", error: "执行失败", timeout: "超时", canceled: "已取消" }

function PlanSummary({ facts }: { facts: Facts }) {
  const helm = facts.runtime === "helm"
  const details = [
    [helm ? "命名空间" : "项目", facts.namespace], ["Release", facts.release], ["修订号", facts.revision],
    [helm ? "Deployment" : "服务", facts.workload], ["目录", facts.directory], ["目标镜像", facts.version],
    ["Chart", facts.chart], ["Values", facts.values], ["凭据名", facts.credentials], ["待交付域名", facts.domain],
  ]
  return <div className="space-y-2 border-t pt-3">
    <div className="flex flex-wrap items-center gap-2 font-medium">
      {facts.runtime && <Badge variant="outline">{helm ? "Helm" : "Compose"}</Badge>}
      {facts.action ? actionName[facts.action] + "范围" : "已识别的信息"}
    </div>
    {details.map(([name, value]) => value && <div key={name} className="flex gap-3 text-sm">
      <span className="w-16 shrink-0 text-muted-foreground sm:w-24">{name}</span>
      <span className="min-w-0 break-all font-mono">{value}</span>
    </div>)}
  </div>
}

export function ApplicationDeployment({ session, target, initialIntent, onClose, onOpenWebsite }: Props) {
  const [intent, setIntent] = useState("")
  const [conversation, setConversation] = useState("")
  const [candidates, setCandidates] = useState<Candidate[]>([])
  const [selection, setSelection] = useState<Candidate>()
  const [current, setCurrent] = useState<RuntimeEvidence>()
  const [versions, setVersions] = useState<{ tag: string; version: string }[]>([])
  const [versionError, setVersionError] = useState(false)
  const [facts, setFacts] = useState<Facts>({})
  const [progress, setProgress] = useState("正在核对当前目标的业务与部署记录…")
  const [error, setError] = useState("")
  const [history, setHistory] = useState<ApplicationEvent[]>([])
  const [historyError, setHistoryError] = useState(false)
  const [assetError, setAssetError] = useState(false)
  const [showHistory, setShowHistory] = useState(false)
  const [task, setTask] = useState("")
  const [receipt, setReceipt] = useState(false)
  const [evidence, setEvidence] = useState<RuntimeEvidence>()
  const controller = useRef<AbortController | null>(null)
  const submitting = useRef(false)
  const { cluster, instance } = target
  const { plan, question } = nextQuestion(target, facts)
  const record = history.find(item => item.event.session === task)?.event
  const disabled = !!progress || session.demo || (!canReadCompose(target) && !deploymentReader(target))
  const selectedRuntime = runtimeFor(target)
  const busy = !!task && !!progress
  const needsApp = !facts.namespace || (facts.runtime === "helm" ? !facts.release : !facts.workload)
  const canConfirm = !!plan && !disabled && !error && !intent.trim() && !task
  const resources = useDeploymentResources(session, target, canConfirm ? plan : undefined)
  const action = facts.action && actionName[facts.action]

  async function refresh() {
    try { setHistory(await applicationHistory(session, target)); setHistoryError(false) }
    catch { setHistory([]); setHistoryError(true) }
  }

  useEffect(() => {
    const c = controller.current = new AbortController()
    if (session.demo || (!canReadCompose(target) && !deploymentReader(target))) {
      setError("需要在线且已授权的目标才能规划部署。"); setProgress("")
      return
    }
    async function open() {
      const catalog = await deploymentCandidates(target, c.signal).catch(() => { if (!c.signal.aborted) setAssetError(true); return [] })
      if (c.signal.aborted) return
      setCandidates(catalog)
      if (initialIntent) await analyze(initialIntent, catalog)
      else setProgress("")
    }
    void refresh()
    void open()
    return () => c.abort()
  }, [cluster, instance, initialIntent])

  useEffect(() => {
    setVersions([]); setVersionError(false)
    if (!current?.consistent) return
    const c = new AbortController()
    void versionChoices(target, current.imageRefs, c.signal).then(choices => {
      if (!c.signal.aborted) setVersions(choices)
    }).catch(() => { if (!c.signal.aborted) setVersionError(true) })
    return () => c.abort()
  }, [current, cluster, instance])

  async function analyze(text: string, catalog = candidates, chosen?: Candidate, extra: Facts = {}) {
    const signal = controller.current?.signal
    if (!signal || signal.aborted || submitting.current) return
    submitting.current = true
    setError(""); setProgress("正在分析需求和目标环境…")
    try {
      const prompt = [conversation, deploymentReply(facts, text)].filter(Boolean).join("\n")
      const parsed = text.trim() ? await planApplication(session, target, prompt, signal) : {}
      if (plan && text.trim() && !Object.entries(parsed).some(([key, value]) => facts[key as keyof ApplicationPlan] !== value)) {
        throw new Error("未识别到新的变更信息。请说明要修改的内容，或重新开始。")
      }
      const next = { ...facts, ...parsed, ...extra }
      if (facts.action && next.action !== facts.action) {
        if (next.action === "rollback") { delete next.chart; delete next.values }
        else delete next.revision
        if (!parsed.version) delete next.version
      }
      if (!next.runtime && selectedRuntime) next.runtime = selectedRuntime

      const matched = chosen ?? selection ?? matchCandidate(catalog, prompt, next)
      let observed = current
      if (matched && next.runtime && !current) {
        setProgress("正在核对业务绑定、实际镜像和运行实例…")
        const inspected = await inspectCandidate(session, target, matched, next.runtime, signal)
          .catch(() => { throw new Error("未能核实该业务的部署归属和运行状态。请先检查台账绑定及目标读取权限。") })
        if (signal.aborted) return
        observed = inspected.current
        Object.assign(next, { ...inspected.facts, ...next })
      }
      if (matched && observed) {
        const source = matched.deployment
        const workload = observed.workload ?? (next.runtime === "compose" ? source.application : undefined)
        if (next.namespace !== source.namespace || (observed.release && next.release !== observed.release) ||
          (workload && next.workload !== workload) || (observed.directory && next.directory !== observed.directory) ||
          (selection && facts.runtime && facts.runtime !== next.runtime)) {
          throw new Error("补充的信息与所选业务不一致。如要改动其他业务，请重新开始。")
        }
      }
      if (text.trim()) { setIntent(""); setConversation(prompt) }
      setSelection(matched); setCurrent(observed); setFacts(next)
    } catch (cause) {
      if (!signal.aborted) setError((cause as Error).message)
    } finally { submitting.current = false; if (!signal.aborted) setProgress("") }
  }

  function reset(next: Facts = {}) {
    setError(""); setTask(""); setReceipt(false); setEvidence(undefined); setShowHistory(false)
    setSelection(undefined); setCurrent(undefined); setFacts(next); setConversation(""); setIntent("")
  }

  async function execute(checkOnly = false) {
    const signal = controller.current?.signal
    if (!plan || !signal || signal.aborted || submitting.current || (checkOnly ? !receipt : !canConfirm || !resources.report)) return
    submitting.current = true
    setError(""); setEvidence(undefined)
    let checking = checkOnly
    try {
      if (!checkOnly) {
        const id = "deploy-" + crypto.randomUUID()
        setTask(id); setProgress("正在等待目标 Agent 的执行回执…")
        const confirmed = await applyApplication(session, target, plan, id, signal)
        if (!confirmed) { setError("执行结果未确认，请核对审计和现场状态，勿重复提交。"); return }
        setReceipt(true)
      }
      if (!plan.workload || !plan.version) return
      checking = true
      setProgress("已收到执行回执，正在核对实际镜像和实例状态…")
      setEvidence(await verifyApplication(session, target, plan, signal))
    } catch (cause) {
      if (!signal.aborted) setError(checking ? "无法核实运行状态，请检查资源归属、版本和读取权限。"
        : cause instanceof RpcError && cause.code === -32602 ? "网关拒绝了计划，请核对参数及网关版本。"
        : cause instanceof RpcError && cause.code === -32003 ? "执行请求被拒绝，请核对目标和凭据授权。"
        : "执行结果未确认，请核对审计和现场状态，勿重复提交。")
    } finally {
      submitting.current = false
      if (!signal.aborted) { await refresh(); setProgress("") }
    }
  }

  return <Modal title="AI 部署" description={`当前目标 · ${cluster}/${instance}`} size="lg"
    onClose={() => !busy && onClose()} dismissOnOutsideClick={false} hideCloseButton={busy}
    headerExtra={<Button variant="ghost" size="sm" disabled={busy} onClick={() => { if (!showHistory) void refresh(); setShowHistory(!showHistory) }}>
      <History className="size-4" />{showHistory ? "返回对话" : "部署记录"}
    </Button>}>
    <div className="space-y-4 break-words text-sm">
      {showHistory ? <>
        <p className="text-muted-foreground">当前目标最近 100 条可见操作中的部署记录。执行回执和实际运行版本分别核对。</p>
        {historyError ? <StatusBanner tone="warning">读取部署记录失败</StatusBanner>
          : !history.length ? <p>暂无部署记录</p> : history.map(({ event, plan: past }) =>
            <article key={event.id} className="space-y-2 border-t pt-3">
              <div className="flex flex-wrap items-center gap-2"><strong>{"#"}{event.id} · {actionName[past.action]} · {past.namespace}/{past.release || past.workload}</strong>
                <Badge>{statuses[event.status ?? ""] || "结果待确认"}</Badge></div>
              {past.version && <p className="break-all font-mono">{past.version}</p>}
              <p className="break-all text-xs text-muted-foreground">{event.username || event.user_id} · {event.started_at && new Date(event.started_at).toLocaleString()} · {event.session}</p>
              <Button size="sm" disabled={disabled || event.status !== "success"} onClick={() => reset({
                runtime: past.runtime, action: "rollback", namespace: past.namespace, release: past.release, workload: past.workload,
              })}>准备回滚</Button>
            </article>)}
      </> : <>
        {conversation && !task && <p className="ml-auto w-fit max-w-full whitespace-pre-wrap break-all rounded-lg bg-muted px-3 py-2">{conversation}</p>}
        {assetError && <StatusBanner tone="warning">业务台账读取失败，暂时无法匹配业务。</StatusBanner>}
        {historyError && <StatusBanner tone="warning">未能读取部署记录，请核对审计权限。</StatusBanner>}
        {selection && current && <div className="space-y-1">
          <h3 className="font-semibold">{selection.name} · {task ? "变更前" : "当前运行情况"}</h3>
          <p className="break-all">{current.instances.length} 个实例 · {current.imageRefs.join("，")}</p>
          {!current.consistent && <StatusBanner tone="warning">{current.issues.join("。")}</StatusBanner>}
        </div>}
        {!task && !progress && <>
          {(facts.namespace || facts.release || facts.version || facts.chart) && <PlanSummary facts={facts} />}
          {canConfirm && <DeploymentResources {...resources} helm={plan.runtime === "helm"} />}
          <div className="flex items-start gap-2 leading-relaxed">
            <Sparkles className="mt-0.5 size-4 shrink-0 text-primary" />
            <p>{plan ? (plan.runtime === "helm" ? "请核对变更。Helm 将按指定制品或修订号更新，镜像名仅用于核验。" : "将备份当前配置并重建这个服务，期间访问可能短暂中断。")
              : !conversation && !facts.action && !selection ? "想更新哪个应用？选一个业务，或直接告诉我你想做什么。" : question}</p>
          </div>
          {needsApp && !selection && candidates.length > 0 && <div className="flex max-h-40 flex-wrap gap-2 overflow-y-auto">
            {candidates.map(({ name, deployment: d }, i) => <Button key={i} size="sm" className="h-auto max-w-full whitespace-normal break-all"
              disabled={disabled} onClick={() => analyze("", candidates, candidates[i])}>{name} · {d.namespace}/{d.application}</Button>)}
          </div>}
          {!facts.action && <div className="flex flex-wrap gap-2">
            {(["deploy", "rollback"] as const).map(action => <Button key={action} size="sm" disabled={disabled}
              onClick={() => analyze("", candidates, selection, { action })}>{actionName[action]}</Button>)}
          </div>}
          {!facts.runtime && !selectedRuntime && !disabled && <div className="flex flex-wrap gap-2">
            {(["helm", "compose"] as const).map(runtime => <Button key={runtime} onClick={() => analyze("", candidates, selection, { runtime })}>{runtime === "helm" ? "Helm" : "Compose"}</Button>)}
          </div>}
          {versionError && !facts.version && <StatusBanner tone="warning">无法读取镜像台账，请核对仓库授权。</StatusBanner>}
          {versions.length > 0 && facts.action && !facts.version && <div className="flex flex-wrap items-center gap-2">
            <span className="text-muted-foreground">{facts.runtime === "helm" ? "选择期望镜像" : "选择目标版本"}</span>
            {versions.map(({ tag, version }) => <Button key={tag} size="sm" className="h-auto max-w-full whitespace-normal break-all"
              title={version} onClick={() => { setError(""); setFacts({ ...facts, version }) }}>{tag}</Button>)}
          </div>}
          {plan && !plan.version && <StatusBanner tone="warning">未指定 Deployment 和镜像，只能检查执行回执，无法确认运行版本。</StatusBanner>}
          {plan?.domain && <p className="text-xs text-muted-foreground">网站由 DoApp 单独审核，本次不会开放访问。</p>}
        </>}
        {progress && <StatusBanner role="status">{progress}</StatusBanner>}
        {error && <StatusBanner tone="error">{error}</StatusBanner>}
        {!task ? <>
          <div className="space-y-2 border-t pt-3">
            <Textarea aria-label="部署需求" rows={2} value={intent} disabled={disabled} maxLength={4000}
              placeholder={plan ? "还有要修改的地方？可以直接告诉我" : selection || conversation ? "直接回答上面的问题即可" : "例如，帮我部署教学选课"}
              onChange={e => setIntent(e.target.value)} onKeyDown={e => {
                if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                  e.preventDefault()
                  if (intent.trim()) void analyze(intent)
                }
              }} />
            <div className="flex flex-wrap items-center gap-2">
              {(conversation || selection || facts.action || error) && <Button size="sm" variant="ghost" disabled={!!progress} onClick={() => reset()}>重新开始</Button>}
              <span className="flex-1" />
              {canConfirm ? <Button disabled={!resources.report} variant={facts.action === "rollback" ? "danger" : "primary"} onClick={() => execute()}>确认{action}</Button>
                : <Button variant="primary" disabled={disabled || !intent.trim()} onClick={() => analyze(intent)}><Send className="size-4" />发送</Button>}
            </div>
          </div>
        </> : <>
          {evidence && <div className="space-y-2">
            <StatusBanner tone={evidence.consistent ? "success" : "warning"}>
              <strong>{evidence.consistent ? "运行核验通过" : "运行核验未通过"}</strong>
              {evidence.issues.map(issue => <p key={issue}>{issue}</p>)}
            </StatusBanner>
            <p>{evidence.resource} · {evidence.instances.length} 个实例 · {evidence.observedAt}</p>
            {!evidence.consistent && <p className="break-all">期望镜像 · {facts.version}</p>}
            <p className="break-all">实际镜像 · {evidence.imageRefs.join("，") || "未读取到运行镜像"}</p>
            <details className="text-xs text-muted-foreground">
              <summary className="cursor-pointer">查看镜像摘要</summary>
              {evidence.images.map(line => <p key={line} className="break-all font-mono">{line}</p>)}
            </details>
            {evidence.instances.map(line => <p key={line}>{line}</p>)}
            {evidence.warnings > 0 && <p>工具返回 {evidence.warnings} 条警告，请复核目标日志。</p>}
            {!evidence.consistent && <p>请先核对实际制品和未就绪实例。本次未交付网站，可重新核验。</p>}
          </div>}
          {receipt && !facts.version && <StatusBanner tone="warning">已收到执行回执，未核验实际运行版本。</StatusBanner>}
          <p className="break-all text-xs text-muted-foreground">{action} · {facts.namespace}/{facts.release || facts.workload} · {record && "审计 #" + record.id + " · "}{task}</p>
          {!busy && <div className="flex flex-wrap gap-2">
            <Button onClick={() => reset()}>新建计划</Button>
            {receipt && facts.version && <Button onClick={() => execute(true)}>重新核验</Button>}
            {evidence?.consistent && facts.domain && onOpenWebsite && <Button variant="primary" disabled={record?.status !== "success"}
              onClick={() => {
                if (!record || !facts.domain || !facts.version) return
                onClose()
                onOpenWebsite(target, facts.domain, { auditId: record.id, version: facts.version })
              }}>交给 DoApp</Button>}
          </div>}
          {evidence?.consistent && facts.domain && <p className="text-xs text-muted-foreground">{!onOpenWebsite ? "网站插件不可用，未交付 DoApp。" : record?.status === "success" ?
            "核验仅覆盖运行实例。网站来源和访问范围需单独审核。" : "尚未查到成功审计，请打开部署记录刷新。"}</p>}
        </>}
      </>}
    </div>
  </Modal>
}
