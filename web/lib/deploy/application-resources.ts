import { callTool, extractText, type Session, type Target } from "../core/client.ts"
import { TOOLS } from "../core/gateway.ts"
import type { ApplicationPlan } from "./application-task.ts"
import { deploymentTrend } from "./resource-trend.ts"

export type ResourceReport = Awaited<ReturnType<typeof deploymentTrend>> & { insufficient?: boolean; spec?: string }
type Scope = Pick<ApplicationPlan, "runtime" | "namespace" | "release" | "workload">
const fields = ["requests.cpu", "requests.memory", "limits.cpu", "limits.memory", "pods", "cpu", "memory"]
const names = ["CPU 请求", "内存请求", "CPU 上限", "内存上限", "Pod 数", "CPU 请求", "内存请求"]
const gap = (message: string): ResourceReport => ({ lines: [], warnings: [], gaps: [message] })

// Read only ownership, strategy, resource quantities and signs of unsupported Pod accounting.
const deployment = String.raw`{.metadata.annotations.meta\.helm\.sh/release-name}{"\t"}{.metadata.annotations.meta\.helm\.sh/release-namespace}{"\t"}{.spec.replicas}{"\t"}{.spec.strategy.type}{"\t"}{.spec.strategy.rollingUpdate.maxSurge}{"\t"}{.spec.template.spec.initContainers[*].name}{"\t"}{.spec.template.spec.overhead.cpu}{.spec.template.spec.overhead.memory}{.spec.template.spec.resources.requests.cpu}{.spec.template.spec.resources.requests.memory}{.spec.template.spec.resources.limits.cpu}{.spec.template.spec.resources.limits.memory}{"\t"}{range .spec.template.spec.containers[*]}{.resources.requests.cpu}{"|"}{.resources.requests.memory}{"|"}{.resources.limits.cpu}{"|"}{.resources.limits.memory}{";"}{end}`
const quotas = String.raw`{range .items[*]}{.metadata.name}{"\t"}{.spec.scopes[*]}{.spec.scopeSelector.matchExpressions[*].scopeName}` +
  fields.map(key => {
    const path = key.replace(".", "\\.")
    return String.raw`{"\t"}{.status.hard.${path}}{"\t"}{.status.used.${path}}`
  }).join("") + String.raw`{"\n"}{end}`

function quantity(raw: string, index: number) {
  const match = /^(\d+(?:\.\d+)?)([a-zA-Z]*)$/.exec(raw)
  if (!match) return NaN
  const scales: Record<string, number> = index === 4 ? { "": 1 } : fields[index].endsWith("cpu") ?
    { "": 1000, m: 1 } : { "": 1, Ki: 1024, Mi: 2 ** 20, Gi: 2 ** 30, Ti: 2 ** 40, k: 1e3, M: 1e6, G: 1e9, T: 1e12 }
  const value = Number(match[1]) * scales[match[2]]
  return Number.isSafeInteger(value) ? value : NaN
}

function display(value: number, index: number) {
  if (index === 4) return String(value)
  if (fields[index].endsWith("cpu")) return value + "m"
  return value % (2 ** 20) === 0 ? value / (2 ** 20) + "Mi" : value + "B"
}

export function rollingCapacity(plan: Scope, workload: string, quota: string, blueGreen = false): ResourceReport {
  const parts = workload.split("\t")
  const [release, namespace, count, strategy, max, init, overhead, containers] = parts
  if (parts.length !== 8 || release !== plan.release || namespace !== plan.namespace || !release || !namespace) {
    return gap("无法核实 Deployment 属于本次 Helm 发布，请核对资源归属。")
  }
  if (init || overhead) return gap("存在初始化容器、Pod 开销或 Pod 级资源，请按实际 Pod 规格核算。")
  if (!/^[1-9]\d*$/.test(count) || (!blueGreen && (strategy !== "RollingUpdate" || !/^\d+%?$/.test(max)))) {
    return gap("当前副本数或发布策略不适用滚动增量估算，请核对变更期间容量。")
  }
  const maxSurge = blueGreen ? Number(count) : max.endsWith("%") ? Math.ceil(Number(count) * parseInt(max) / 100) : Number(max)
  if (!Number.isSafeInteger(maxSurge) || !maxSurge) return gap("未配置额外滚动副本，请核对可用副本及终止中的 Pod。")
  const surge = Math.min(Number(count), maxSurge)
  const rows = containers.slice(0, -1).split(";").map(item => item.split("|"))
  if (!containers.endsWith(";") || rows.some(row => row.length !== 4)) return gap("容器资源数据不完整，请核对 Deployment。")

  const lines = [blueGreen ? `保留全部在用副本，候选将额外创建 ${surge} 个相同规格的 Pod。` : `沿用现有规格，${count} 个副本按 maxSurge ${max} 估算，滚动时最多新增 ${surge} 个 Pod。`]
  const warnings: string[] = [], gaps: string[] = []
  const need = fields.slice(0, 4).map((_, i) => {
    const values = rows.map(row => quantity(row[i], i))
    const total = values.reduce((sum, value) => sum + value, 0) * surge
    if (values.some(value => !value) || !Number.isSafeInteger(total)) {
      gaps.push(`有容器的${names[i]}缺失、为零或单位无法核算。`)
      return NaN
    }
    return total
  })
  need.push(surge, need[0], need[1])
  let compared = 0
  for (const line of quota.split("\n").filter(Boolean)) {
    const [name, scope, ...pairs] = line.split("\t")
    if (!name || pairs.length !== fields.length * 2) return gap("配额明细不完整，请重新读取。")
    if (scope) { gaps.push(`配额 ${name} 有生效范围，请单独复核。`); continue }
    fields.forEach((_, i) => {
      const [hard, used] = pairs.slice(i * 2, i * 2 + 2)
      if (!hard && !used) return
      const available = quantity(hard, i) - quantity(used, i)
      if (!Number.isFinite(available)) { gaps.push(`配额 ${name} 的${names[i]}余量未知。`); return }
      if (!Number.isFinite(need[i])) return
      compared++
      const detail = `${name} · ${names[i]}需增加 ${display(need[i], i)}，配额余量 ${display(available, i)}`
      if (need[i] > available) warnings.push(detail + (blueGreen ? "。请先增加可用配额。" : "。请先释放配额或复核滚动策略。"))
      else lines.push(detail + "。")
    })
  }
  const insufficient = warnings.length > 0 || gaps.length > 0
  if (!compared) gaps.push("没有可比较的命名空间配额，请复核实际可调度容量。")
  return blueGreen ? { lines, warnings, gaps, insufficient, spec: count + "|" + containers } : { lines, warnings, gaps }
}

export async function readCapacity(session: Session, target: Target, plan: Scope, signal: AbortSignal, blueGreen = false) {
  if (!plan.workload) return gap("未指定 Deployment，无法估算滚动增量。")
  async function read(kind: string, template: string, name?: string) {
    let output = "", result = ""
    await callTool(session, { cluster: target.cluster, instance: target.instance, tool: TOOLS.k8s, signal,
      arguments: { operation: "get", session_id: "capacity-" + crypto.randomUUID(), namespace: plan.namespace,
        kind, ...(name && { name }), output: String.raw`jsonpath={"capacity-begin\n"}${template}{"\ncapacity-end\n"}` } },
    event => {
      if (event.type === "output" && event.kind !== "progress") output += event.data
      if (event.type === "result") result = extractText(event.result).trim()
    })
    const body = /^capacity-begin\n([\s\S]*)\ncapacity-end(?:\n((?:Warning: [^\r\n]+\n)*))?$/.exec(output)
    if (!body || result !== "Kubernetes operation complete.") throw new Error("incomplete")
    return { text: body[1], warning: !!body[2] }
  }
  try {
    const [spec, quota] = await Promise.all([read("deployments", deployment, plan.workload), read("resourcequotas", quotas)])
    const report = rollingCapacity(plan, spec.text, quota.text, blueGreen)
    if (spec.warning || quota.warning) {
      report.gaps.push("Kubernetes 返回了警告，请复核读取结果。")
      if (blueGreen) report.insufficient = true
    }
    return report
  } catch {
    return gap("无法读取完整的 Deployment 和配额，请检查目标、权限及资源状态。")
  }
}

export async function deploymentResources(session: Session, target: Target, plan: Scope, signal: AbortSignal, blueGreen = false): Promise<ResourceReport> {
  const [report, capacity] = await Promise.all([
    deploymentTrend(session, target, plan.runtime, signal),
    plan.runtime === "helm" ? readCapacity(session, target, plan, signal, blueGreen) : undefined,
  ])
  if (capacity) {
    report.lines.push(...capacity.lines)
    report.warnings.push(...capacity.warnings)
    report.gaps.push(...capacity.gaps)
  }
  return blueGreen ? { ...report, insufficient: capacity?.insufficient !== false, spec: capacity?.spec } : report
}
