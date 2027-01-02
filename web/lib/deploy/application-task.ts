import { callTool, fetchAudit, type AuditEvent, type Session, type Target } from "../core/client.ts"
import { TOOLS } from "../core/gateway.ts"
import { canReadCompose, deploymentReader, readDeployment } from "../assets/deployment-evidence.ts"
import { containsCredentialMaterial } from "./deployment.ts"

export type ApplicationPlan = {
  runtime: "helm" | "compose"
  action: "deploy" | "rollback"
  namespace: string
  release: string
  chart: string
  values: string
  credentials: string
  workload: string
  version: string
  directory: string
  revision: string
  domain: string
}

export function newPlan(target: Target): ApplicationPlan {
  return {
    runtime: deploymentReader(target) === "kubernetes" ? "helm" : "compose",
    action: "deploy", namespace: "", release: "", chart: "", values: "", credentials: "",
    workload: "", version: "", directory: "", revision: "", domain: "",
  }
}

const label = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/
const dns = (s: string) => s.length <= 253 && s.split(".").every(part => part.length <= 63 && label.test(part))
const image = /^(?:[a-z0-9][a-z0-9.-]*(?::[0-9]+)?\/)?(?:[a-z0-9][a-z0-9_.-]*\/)*[a-z0-9][a-z0-9_.-]*(?::[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}|@sha256:[a-f0-9]{64})$/

function asset(s: string) {
  const remote = /^https:\/\/([a-z0-9.-]+)(?::\d+)?(\/[a-zA-Z0-9_./-]+)$/.exec(s)
  return !!remote && dns(remote[1]) && !remote[2].includes("..") && !remote[2].includes("//") && !/(^|\/)\.(\/|$)|\/$/.test(remote[2])
}

export function reviewApplication(target: Target, draft: ApplicationPlan) {
  const p = { ...draft }
  for (const key of Object.keys(p) as (keyof ApplicationPlan)[]) {
    const value = p[key].trim()
    if (value.length > 1024 || containsCredentialMaterial(value)) throw new Error("字段过长或包含凭据内容，请只使用已登记的凭据资源名。")
    Object.assign(p, { [key]: value })
  }
  const helm = p.runtime === "helm"
  if (helm ? deploymentReader(target) !== "kubernetes" : !canReadCompose(target)) throw new Error("该目标当前不可用或不支持所选部署方式。")
  if (helm ? p.directory || (p.action === "deploy" ? p.revision : p.chart || p.values) : p.chart || p.values || p.revision || p.release) {
    throw new Error("计划中有与部署方式或操作不符的字段，请重新生成或选择部署方式。")
  }
  if (helm) {
    if (!label.test(p.namespace) || p.namespace.length > 63 || !label.test(p.release) || p.release.length > 53) throw new Error("请填写有效的命名空间和 Helm Release。")
    if (p.action === "deploy") {
      if (!asset(p.chart) || (p.values && !asset(p.values))) throw new Error("请填写有效的 Chart 和可选 Values 地址，使用无凭据的 HTTPS 地址。")
    } else if (!/^[1-9][0-9]{0,8}$/.test(p.revision)) throw new Error("请输入要回滚到的正整数修订号。")
    if (!!p.workload !== !!p.version || (p.workload && !dns(p.workload))) throw new Error("运行核验需要同时填写有效的 Deployment 名和期望镜像。")
  } else {
    if (!/^[a-z0-9][a-z0-9_-]{0,62}$/.test(p.namespace) || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(p.workload)) throw new Error("请填写有效的 Compose 项目与服务名。")
    if (!/^\/[a-zA-Z0-9_.-]+(?:\/[a-zA-Z0-9_.-]+)*$/.test(p.directory) || p.directory.includes("..") || /\/\.(\/|$)/.test(p.directory)) throw new Error("请填写目标上已有 Compose 项目的绝对目录。")
  }
  if ((!helm || p.version) && (!image.test(p.version) || p.version.endsWith(":latest"))) throw new Error("请指定带明确版本标签或 sha256 摘要的镜像。")
  if (p.domain && (!dns(p.domain) || !p.domain.includes("."))) throw new Error("网站域名不能带协议、端口或路径。")
  const credential_refs = p.credentials.split(/[\s,]+/).filter(Boolean)
  if (new Set(credential_refs).size !== credential_refs.length || credential_refs.some(name => !/^[a-z0-9][a-z0-9-]*$/.test(name))) throw new Error("请填写不重复的凭据资源名。")
  const application_plan = Object.fromEntries(Object.entries(p).filter(([key, value]) => key !== "credentials" && value))
  return { application_plan, ...(credential_refs.length ? { credential_refs } : {}) }
}

type Receipt = {
  kind?: string; verified?: boolean; outcome?: string
  mutations?: { tool?: string; tool_call_id?: string; verified?: boolean; status?: string; exit_code?: number
    result?: { isError?: boolean; structuredContent?: { executionStarted?: boolean; phase?: string } } }[]
}

export function hasExecutionReceipt(result: unknown, runtime: ApplicationPlan["runtime"]) {
  const report = (result as { structuredContent?: Receipt } | undefined)?.structuredContent
  if (report?.kind !== "doops.verified-mutation" || report.verified !== true || report.outcome !== "succeeded" || !Array.isArray(report.mutations)) return false
  return report.mutations.some(m => {
    if (m?.status !== "completed" || m.verified !== true || !m.tool_call_id) return false
    if (runtime === "compose") return m.tool === "Bash" && m.exit_code === 0
    const facts = m.result?.structuredContent
    return m.tool === "doops_helm" && m.result?.isError !== true && facts?.executionStarted === true && facts.phase === "execution"
  })
}

export async function applyApplication(session: Session, target: Target, plan: ApplicationPlan, sessionID: string, signal: AbortSignal) {
  if (session.demo) throw new Error("演示会话不能执行部署。")
  const payload = reviewApplication(target, plan)
  let receipt = false
  await callTool(session, {
    tool: TOOLS.prompt, cluster: target.cluster, instance: target.instance, signal, persistOnDisconnect: true,
    arguments: { session_id: sessionID, operation: "apply", ...payload },
  }, event => {
    if (event.type === "result") receipt = hasExecutionReceipt(event.result, plan.runtime)
  })
  return receipt
}

export function verifyApplication(session: Session, target: Target, p: ApplicationPlan, signal: AbortSignal) {
  if (!p.workload || !p.version) throw new Error("缺少运行核验字段。")
  return readDeployment(session, {
    cluster: target.cluster, instance: target.instance, namespace: p.namespace, application: p.workload,
  }, target, signal, p.runtime === "compose", { release: p.release, version: p.version })
}

export type ApplicationEvent = { event: AuditEvent; plan: ApplicationPlan }

export async function applicationHistory(session: Session, target: Target): Promise<ApplicationEvent[]> {
  const { cluster, instance } = target
  const data = await fetchAudit(session, { cluster, instance, action: "exec", limit: "100" })
  if (data.error || !data.events) throw new Error("读取部署记录失败。")
  return data.events.flatMap(event => {
    if (event.cluster !== cluster || event.instance !== instance || event.action !== "exec") return []
    const match = /^doops_agent_prompt operation=apply skill=(k8s|vm-deploy) deployment=(helm|compose) action=(deploy|rollback) namespace=(\S+)(?: release=(\S+))?(?: workload=(\S+))?(?: version=(\S+))?(?: revision=(\d+))?$/.exec(event.command_summary ?? "")
    if (!match || (match[1] === "k8s") !== (match[2] === "helm")) return []
    const [, , runtime, action, namespace, release = "", workload = "", version = "", revision = ""] = match
    const plan: ApplicationPlan = { ...newPlan(target), runtime: runtime === "helm" ? "helm" : "compose",
      action: action === "rollback" ? "rollback" : "deploy", namespace, release, workload, version, revision }
    return [{ event, plan }]
  })
}
