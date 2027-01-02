import type { Target, Session } from "../core/client.ts"
import { canonicalImageRepoKey, fetchImageLedger, fetchImageRepositoryDetail } from "../assets/image-ledger.ts"
import { fetchSystems, type BusinessDeploymentRecord } from "../assets/assets.ts"
import { deploymentReader, canReadCompose, readDeployment } from "../assets/deployment-evidence.ts"
import { newPlan, reviewApplication, type ApplicationPlan } from "./application-task.ts"

export type Candidate = { name: string; deployment: BusinessDeploymentRecord }

export async function deploymentCandidates(target: Target, signal: AbortSignal): Promise<Candidate[]> {
  const systems = await fetchSystems(signal)
  return systems.flatMap(s => s.active ? (s.deployments ?? []).filter(d =>
    d.cluster === target.cluster && d.instance === target.instance && d.application && d.namespace,
  ).map(deployment => ({ name: s.name, deployment })) : [])
}

export function matchCandidate(candidates: Candidate[], text: string, facts: Partial<ApplicationPlan>) {
  // Never use the first result or infer the target from an application name.
  const matches = candidates.filter(({ name, deployment: d }) =>
    (!facts.namespace || d.namespace === facts.namespace) && name && text.includes(name))
  return matches.length === 1 ? matches[0] : undefined
}

export function runtimeFor(target: Target) {
  const helm = deploymentReader(target) === "kubernetes"
  const compose = canReadCompose(target)
  if (helm !== compose) return helm ? "helm" : "compose"
}

// Suggest only tags of a unique, currently observed repository on this target.
export async function versionChoices(target: Target, refs: string[], signal: AbortSignal, requestedTag?: string) {
  if (refs.length !== 1) return []
  const ref = refs[0]
  const repository = ref.replace(/@sha256:[0-9a-f]{64}$/, "").replace(/:[^/:]+$/, "")
  if (!repository.includes("/")) return []
  const ledger = await fetchImageLedger(signal)
  const same = (r: typeof ledger.repositories[number]) => r.cluster === target.cluster && r.instance === target.instance &&
    r.stale === false && canonicalImageRepoKey(r).replace("|", "/") === repository
  const matches = ledger.repositories.filter(same)
  if (matches.length !== 1) return []
  const repo = matches[0]
  const detail = repo.tags?.length ? repo : await fetchImageRepositoryDetail(repo.id, signal)
  if (detail.id !== repo.id || !same(detail)) return []
  return [...new Set((detail.tags ?? []).map(t => t.name)
    .filter(tag => (!requestedTag || tag === requestedTag) && /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/.test(tag) && tag !== "latest" && repository + ":" + tag !== ref))]
    .slice(0, 5).map(tag => ({ tag, version: repository + ":" + tag }))
}

export async function inspectCandidate(session: Session, target: Target, candidate: Candidate,
  runtime: ApplicationPlan["runtime"], signal: AbortSignal) {
  const { deployment: d } = candidate
  const current = await readDeployment(session, d, target, signal, runtime === "compose", "discover")
  const facts: Partial<ApplicationPlan> = { runtime, namespace: d.namespace }
  if (runtime === "compose") {
    facts.workload = d.application
    if (current.directory) facts.directory = current.directory
  } else {
    facts.release = current.release
    facts.workload = current.workload
  }
  return { current, facts }
}

// Carry the specific question forward for short replies. The user supplies the value.
export function deploymentReply(facts: Partial<ApplicationPlan>, answer: string) {
  const value = answer.trim()
  if (!facts.action || !facts.runtime || !value) return value
  const helm = facts.runtime === "helm"
  if (/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(value)) {
    if (!facts.namespace) return (helm ? "命名空间 " : "Compose 项目 ") + value
    if (helm && !facts.release) return "Release " + value
    if (!helm && !facts.workload) return "服务名 " + value
    if (helm && facts.action === "rollback" && !facts.revision && /^[1-9]\d*$/.test(value)) return "修订号 " + value
    if (helm && facts.version && !facts.workload) return "Deployment " + value
  }
  if (helm && facts.action === "deploy" && !facts.chart && /^https:\/\/\S+$/.test(value)) return "Chart " + value
  return value
}

export function nextQuestion(target: Target, facts: Partial<ApplicationPlan>): { question: string; plan?: ApplicationPlan } {
  const { runtime, action, release, namespace, revision, chart, workload, version, directory } = facts
  if (!action) return { question: "你想部署新版本，还是回滚到之前的版本？" }
  if (!runtime) return { question: "这个应用通过 Helm 还是 Compose 运行？" }
  if (runtime === "helm") {
    if (!namespace) return { question: "要操作哪个应用？可直接点选业务，或告诉我命名空间。" }
    if (!release) return { question: "这个应用在 Helm 中的 Release 名是什么？" }
    if (action === "deploy" && !chart) return { question: "请发新版 Chart 的 HTTPS 下载地址，也就是这次要安装的发布包链接。" }
    if (action === "rollback" && !revision) return { question: "要回到哪个 Helm 修订号？请提供历史记录里的修订号。" }
    if (version && !workload) return { question: "要用哪个 Deployment 核对新镜像？" }
    if (workload && !version) return { question: "要核对的目标镜像是什么？请发带标签或摘要的完整镜像名。" }
  } else {
    if (!namespace) return { question: "可以点选已有业务，或告诉我 Compose 项目名。" }
    if (!workload) return { question: "要更新该项目里的哪个服务？" }
    if (!directory) return { question: "项目在哪个目录？请给出目标上的绝对路径。" }
    if (!version) return { question: action === "rollback" ? "要恢复哪个旧镜像？请提供明确的旧版本。" : "要部署哪个镜像？请发带版本或摘要的完整镜像名。" }
  }
  const plan = { ...newPlan(target), ...facts }
  try {
    reviewApplication(target, plan)
    return { question: "", plan }
  } catch (cause) { return { question: (cause as Error).message } }
}
