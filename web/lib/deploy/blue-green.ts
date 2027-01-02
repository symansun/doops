import { fetchSystems } from "../assets/assets.ts"
import { deploymentReader, readDeployment } from "../assets/deployment-evidence.ts"
import { callTool, extractText, fetchAudit, type Session, type Target } from "../core/client.ts"
import { TOOLS } from "../core/gateway.ts"
import { versionChoices } from "./application-dialogue.ts"
import { planApplication } from "./application-planner.ts"
import { deploymentResources, type ResourceReport } from "./application-resources.ts"
import { newPlan, verifyApplication, type ApplicationPlan } from "./application-task.ts"
import { getPairing, readRequests, readStatus, submitAction, type Delivery, type Deployment, type Origin, type Receipt } from "./doapp.ts"

export type BlueGreenPlan = {
  active: ApplicationPlan
  candidate: ApplicationPlan
  resources: ResourceReport
  origin: Origin
  request: Deployment
  activeUID?: string
  activeExpiresAt?: string
  revision: number
  planned: boolean
}

async function checkRequest(target: Target, origin: Origin, request: Deployment, signal: AbortSignal) {
  const [requests, receipt, pairing] = await Promise.all([
    readRequests(target, origin, signal), readStatus(target, origin.originId, signal), getPairing(target, signal),
  ])
  const origins = pairing.origins.filter(o => o.targetRef === origin.targetRef && o.businessSystemRef === origin.businessSystemRef)
  if (!pairing.enabled || origins.length !== 1 || origins[0].originId !== origin.originId) {
    throw new Error("请核实 DoApp 业务系统与当前目标唯一的源站配对。")
  }
  const matches = requests.filter(row => row.id === request.id)
  const current = matches[0]
  if (matches.length !== 1 || !request.id || request.state !== "claimed" || (request.originId && request.originId !== origin.originId) ||
    current.state !== "claimed" || current.version !== request.version ||
    current.rollbackVersion !== request.rollbackVersion || request.targetRef !== origin.targetRef ||
    request.businessSystemRef !== origin.businessSystemRef) throw new Error("申请已变更或不属于当前源站，请重新领取或核对。")
  verifyBlueGreenBaseline(receipt, request.rollbackVersion)
  return receipt
}

function checkActiveExpiry(revision: number, expiresAt?: string) {
  if (revision === 0) return
  if (!expiresAt || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/.test(expiresAt) || !(Date.parse(expiresAt) > Date.now())) {
    throw new Error("在用源站核验证据已过期或缺失。请在 DoOps 人工重新核验并交付同一版本、同一 Service，待 DoApp 审核续期后再开始。")
  }
}

export function verifyBlueGreenBaseline(receipt: Receipt, rollbackVersion: string) {
  if (receipt.state === "unregistered" && receipt.revision === 0 && !receipt.rolledBack && !receipt.sites.length) return
  const [site] = receipt.sites
  const ready = receipt.rolledBack === true
    ? (receipt.state === "ready" || receipt.state === "expired") && site?.revision < receipt.revision
    : receipt.state === "verified" && site?.revision === receipt.revision
  if (!ready || receipt.revision < 1 || receipt.sites.length !== 1 || site.state !== "verified" ||
      !site.activeService || !site.activeUID || !site.activeNamespace || !site.activeVersion ||
      site.activeVersion !== rollbackVersion || !site.gatewaysTotal || site.gatewaysApplied !== site.gatewaysTotal) {
    throw new Error("在用源站未完成审核、同步或业务验收，或版本与申请不符。请先核对 DoApp 回执。")
  }
  checkActiveExpiry(receipt.revision, site.activeExpiresAt)
}

async function inspectVersions(session: Session, target: Target, origin: Origin, request: Deployment, receipt: Receipt, signal: AbortSignal) {
  if (session.demo || !session.userId || deploymentReader(target) !== "kubernetes") throw new Error("蓝绿部署需要已登录的在线 Kubernetes 目标。")
  const systems = await fetchSystems(signal)
  const records = systems.filter(s => s.active && s.asset_id === origin.businessSystemRef)
    .flatMap(s => s.deployments ?? []).filter(d => d.cluster === target.cluster && d.instance === target.instance)
  if (records.length !== 1 || !Date.parse(records[0].verified_at)) throw new Error("请先在业务台账核实当前目标唯一的部署关系。")
  // Bootstrap only an unregistered origin from the UID-bound ledger. A previous cutover or rollback owns the live identity.
  const [site] = receipt.sites
  const service = site?.activeService
  const live = service && { ...newPlan(target), namespace: records[0].namespace, release: service, workload: service }
  if (live && (live.namespace !== site.activeNamespace || await serviceUID(session, target, live, signal) !== site.activeUID)) {
    throw new Error("在用 Service 与 DoApp 回执或台账命名空间不符。")
  }
  const current = live
    ? await readDeployment(session, { ...records[0], application: live.workload }, target, signal, false, { release: live.release, tag: request.rollbackVersion })
    : await readDeployment(session, records[0], target, signal, false, "discover")
  if (live && await serviceUID(session, target, live, signal) !== site.activeUID) throw new Error("在用 Service 在核验期间发生变化。")
  if (!current.consistent || current.warnings || current.expected.length !== 1 || current.imageRefs.length !== 1 ||
      !current.release || !current.workload || !request.rollbackVersion || request.rollbackVersion === "latest" ||
      !current.imageRefs[0].endsWith(":" + request.rollbackVersion)) throw new Error("在用工作负载、单容器镜像或回滚版本未核实。")
  if (current.release !== current.workload || current.expected[0] !== "app · " + current.imageRefs[0]) {
    throw new Error("蓝绿部署要求在用 doops-http 模板的 Release 与 Deployment 同名，且仅包含 app 容器。")
  }
  const [image] = await versionChoices(target, current.imageRefs, signal, request.version)
  if (!image || image.tag !== request.version || image.version.length > 320 || current.imageRefs[0].length > 320) throw new Error("目标镜像台账没有同仓库的指定新版本，请核对镜像同步和申请。")
  const hash = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(request.id))
  const name = "bg-" + Array.from(new Uint8Array(hash, 0, 10), b => b.toString(16).padStart(2, "0")).join("")
  if (name === current.workload || name === current.release) throw new Error("候选与在用资源重名，已停止。")
  const active = { ...newPlan(target), namespace: records[0].namespace, release: current.release, workload: current.workload, version: current.imageRefs[0] }
  const candidate = { ...active, release: name, workload: name, chart: "doops-http", version: image.version }
  return { active, candidate }
}

export async function inspectBlueGreen(session: Session, target: Target, origin: Origin, request: Deployment, signal: AbortSignal): Promise<BlueGreenPlan> {
  const receipt = await checkRequest(target, origin, request, signal)
  const { active, candidate } = await inspectVersions(session, target, origin, request, receipt, signal)
  const resources = await deploymentResources(session, target, active, signal, true)
  return { active, candidate, resources, origin, request, revision: receipt.revision + 1, activeUID: receipt.sites[0]?.activeUID,
    activeExpiresAt: receipt.sites[0]?.activeExpiresAt, planned: false }
}

// The no-tool planner must agree with the ledger. It cannot select another chart, target or execution path.
export async function planBlueGreen(session: Session, target: Target, plan: BlueGreenPlan, intent: string, signal: AbortSignal) {
  checkActiveExpiry(plan.revision - 1, plan.activeExpiresAt)
  const p = plan.candidate
  const question = `部署 Helm 应用。命名空间 ${p.namespace}，Release ${p.release}，Deployment ${p.workload}，镜像 ${p.version}。${intent}`
  const facts = await planApplication(session, target, question, signal)
  if (facts.runtime !== "helm" || facts.action !== "deploy" || !facts.namespace || !facts.release || !facts.workload || !facts.version ||
      Object.entries(facts).some(([key, value]) => p[key as keyof ApplicationPlan] !== value)) {
    throw new Error("AI 计划不完整或与已核实的申请不一致，未执行部署。")
  }
  return { ...plan, planned: true }
}

async function recheck(session: Session, target: Target, plan: BlueGreenPlan, signal: AbortSignal) {
  const { origin, request } = plan
  const receipt = await checkRequest(target, origin, request, signal)
  if (!plan.planned || receipt.revision + 1 !== plan.revision || plan.activeUID !== receipt.sites[0]?.activeUID) throw new Error("申请或源站修订已变化，请重新检查。")
  const { active, candidate } = await inspectVersions(session, target, origin, request, receipt, signal)
  if (JSON.stringify([active, candidate]) !== JSON.stringify([plan.active, plan.candidate])) throw new Error("在用部署或候选镜像已变化，请重新检查。")
}

async function kubernetes(session: Session, { cluster, instance }: Target, args: Record<string, string>, signal: AbortSignal) {
  let output = "", result = ""
  await callTool(session, { cluster, instance, tool: TOOLS.k8s, signal, arguments: args, persistOnDisconnect: args.operation === "blue-green-install" }, event => {
    if (event.type === "output" && event.kind !== "progress") output += event.data
    if (event.type === "result") result = extractText(event.result).trim()
  })
  if (result !== "Kubernetes operation complete.") throw new Error("未收到完整执行回执，请核对审计，勿重复部署。")
  return output
}

export async function deployBlueGreen(session: Session, target: Target, plan: BlueGreenPlan, signal: AbortSignal): Promise<Delivery> {
  const { active, candidate, resources } = plan
  if (resources.insufficient !== false || !resources.spec) throw new Error("候选配额不足或规格未核实，已停止。")
  await recheck(session, target, plan, signal)
  const fresh = await deploymentResources(session, target, active, signal, true)
  if (fresh.insufficient !== false || fresh.spec !== resources.spec) throw new Error("候选规格或配额检查未通过，请重新评估。")
  checkActiveExpiry(plan.revision - 1, plan.activeExpiresAt)
  await kubernetes(session, target, {
    operation: "blue-green-install", session_id: candidate.release, kind: "deployment", namespace: candidate.namespace,
    name: candidate.workload, image: candidate.version, request_id: plan.request.id, active_release: active.release,
    active_workload: active.workload, active_image: active.version, active_spec: resources.spec,
  }, signal)
  return verifyBlueGreen(session, target, plan, signal)
}

async function serviceUID(session: Session, target: Target, p: ApplicationPlan, signal: AbortSignal) {
  const output = await kubernetes(session, target, {
    operation: "get", session_id: "service-" + crypto.randomUUID(), namespace: p.namespace, kind: "services", name: p.workload,
    output: String.raw`jsonpath={"service-begin\n"}{.metadata.uid}{"\t"}{.metadata.annotations.meta\.helm\.sh/release-name}{"\t"}{.metadata.annotations.meta\.helm\.sh/release-namespace}{"\t"}{.spec.type}{"\t"}{.spec.selector.app\.kubernetes\.io/instance}{"\t"}{range .spec.ports[*]}{.port}{":"}{.targetPort}{":"}{.protocol}{";"}{end}{"\nservice-end\n"}`,
  }, signal)
  const match = /^service-begin\n([a-zA-Z0-9-]+)\t([^\n]+)\nservice-end\n?$/.exec(output)
  if (!match || match[2] !== [p.release, p.namespace, "ClusterIP", p.release, "8080:http:TCP;"].join("\t")) {
    throw new Error("候选 Service 的 UID、Helm 归属、选择器或端口与计划不符。")
  }
  return match[1]
}

export async function verifyBlueGreen(session: Session, target: Target, plan: BlueGreenPlan, signal: AbortSignal): Promise<Delivery> {
  await recheck(session, target, plan, signal)
  const { candidate: p, request } = plan
  const { cluster, instance } = target
  const audit = await fetchAudit(session, { cluster, instance, session: p.release, action: "exec", status: "success", limit: "100" })
  const summary = `doops_k8s blue-green-install namespace=${p.namespace} resource=deployment/${p.workload} image=${p.version}`
  const now = Date.now()
  const hits = audit.events?.filter(e => e.action === "exec" && e.session === p.release && e.status === "success" && !e.error &&
    e.user_id === session.userId && e.cluster === cluster && e.instance === instance && e.command_summary === summary &&
    Number.isSafeInteger(e.id) && e.id > 0 && Date.parse(e.ended_at ?? "") <= now && now - Date.parse(e.ended_at ?? "") < 900_000)
  if (audit.error || hits?.length !== 1) throw new Error("未找到本人在该目标近 15 分钟内唯一匹配的成功部署审计，请核对执行结果。")
  const uid = await serviceUID(session, target, p, signal)
  const evidence = await verifyApplication(session, target, p, signal)
  if (!evidence.consistent || evidence.warnings || evidence.expected.length !== 1 || evidence.expected[0] !== "app · " + p.version || evidence.imageRefs[0] !== p.version ||
      uid !== await serviceUID(session, target, p, signal)) throw new Error("候选镜像、就绪副本或服务身份未通过核验，未交付。")
  return {
    action: "deliver", revision: plan.revision, reviewed: true, requestId: request.id,
    evidenceRef: String(hits[0].id), version: request.version, rollbackVersion: request.rollbackVersion,
    source: { type: "kubernetes", scheme: "http", namespace: p.namespace, service: p.workload, port: 8080, uid },
  }
}

export async function deliverBlueGreen(session: Session, target: Target, plan: BlueGreenPlan, delivery: Delivery, signal: AbortSignal) {
  const verified = await verifyBlueGreen(session, target, plan, signal)
  if (JSON.stringify(verified) !== JSON.stringify(delivery)) throw new Error("交付证据已变化，请重新核验候选。")
  signal.throwIfAborted()
  checkActiveExpiry(plan.revision - 1, plan.activeExpiresAt)
  await submitAction(target, plan.origin.originId, verified)
}
