import { callTool, extractText, fetchAudit, type Session, type Target } from "../core/client.ts"
import { targetClusterAvailable, TOOLS } from "../core/gateway.ts"
import { assetGet, type BusinessDeploymentRecord } from "./assets.ts"

type Scope = {
  cluster: string; instance: string; namespace: string; status: string
  bindings: { application: string; uid: string }[]
  workloads: { kind: string; name: string; uid: string }[]
}

export type RuntimeEvidence = {
  resource: string
  release?: string
  workload?: string
  directory?: string
  observedAt: string
  instances: string[]
  images: string[]
  imageRefs: string[]
  expected: string[]
  consistent: boolean
  issues: string[]
  change: string
  warnings: number
}

export function canReadCompose(target?: Target) {
  return target?.status !== "offline" && (target?.mode === "linux" || target?.mode === "docker")
}

export function deploymentReader(target?: Target, composeConfirmed = false) {
  if (!target || target.status === "offline") return
  if (composeConfirmed) return canReadCompose(target) ? "compose" : undefined
  const available = targetClusterAvailable(target)
  if (available === true || (target.mode === "kubernetes" && available !== false)) return "kubernetes"
}

// Request only version/ownership fields. Never send a Pod spec or environment back to the browser.
const owner = '{.metadata.ownerReferences[?(@.controller==true)].uid}'
const desired = String.raw`{.metadata.uid}{"\t"}{.metadata.generation}{"\t"}{.status.observedGeneration}{"\t"}{.spec.replicas}{"\t"}{.status.updatedReplicas}{"\t"}{.status.readyReplicas}{"\t"}{range .spec.template.spec.containers[*]}{.name}{"="}{.image}{";"}{end}`
const replicaSets = String.raw`{range .items[*]}{.metadata.uid}{"\t"}${owner}{"\n"}{end}`
const pods = String.raw`{range .items[*]}{.metadata.name}{"\t"}${owner}{"\t"}{.metadata.deletionTimestamp}{"\t"}{.status.phase}{"\t"}{.status.conditions[?(@.type=="Ready")].status}{"\t"}{range .status.containerStatuses[*]}{.name}{"="}{.image}{"="}{.imageID}{"="}{.ready}{"="}{.state.running.startedAt}{";"}{end}{"\n"}{end}`
const imageID = /^(?:[^\s;=]*[@/])?sha256:[a-f0-9]{64}$/

function unpack(output: string) {
  const result = /^version-begin\n([\s\S]*)\nversion-end\n?$/.exec(output)
  if (!result) throw new Error("incomplete")
  return result[1].trimEnd().split("\n").filter(Boolean).map(line => line.split("\t"))
}

function composeCommand(project: string, service: string, discover: boolean) {
  if (!/^[a-z0-9][a-z0-9_-]{0,62}$/.test(project) || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(service)) {
    throw new Error("invalid compose reference")
  }
  // Do not read Config.Env, mount contents, or unfiltered inspect output.
  const format = ['{{.Name}}', '{{index .Config.Labels "com.docker.compose.project"}}',
    '{{index .Config.Labels "com.docker.compose.service"}}', '{{.State.Status}}', '{{.Config.Image}}',
    '{{.Image}}', '{{.State.StartedAt}}', '{{if .State.Health}}{{.State.Health.Status}}{{end}}',
    ...(discover ? ['{{index .Config.Labels "com.docker.compose.project.working_dir"}}'] : [])].join("\t")
  return `set -e
ids=$(docker container ls -aq --no-trunc --filter 'label=com.docker.compose.project=${project}' --filter 'label=com.docker.compose.service=${service}')
echo version-begin
for id in $ids; do docker container inspect --format '${format}' "$id"; done
echo
echo version-end`
}

async function boundWorkload(cluster: string, instance: string, namespace: string, application: string, signal: AbortSignal) {
  const graph = await assetGet<{runtime: Scope[]}>("topology", undefined, signal)
  const scopes = graph.runtime.filter(s => s.cluster === cluster && s.instance === instance && s.namespace === namespace)
  if (scopes.length !== 1 || scopes[0].status !== "online") throw new Error("binding")
  const bindings = scopes[0].bindings.filter(b => b.application === application)
  if (bindings.length !== 1) throw new Error("binding")
  const workload = scopes[0].workloads.find(w => w.uid === bindings[0].uid)
  if (!workload || workload.kind !== "Deployment") throw new Error("binding")
  return workload
}

export async function readDeployment(
  session: Session, d: Pick<BusinessDeploymentRecord, "cluster" | "instance" | "namespace" | "application">,
  target: Target, signal: AbortSignal, composeConfirmed = false, check?: "discover" | { release: string; version: string } | { release: string; tag: string },
): Promise<RuntimeEvidence> {
  const { cluster, instance, namespace, application } = d
  const discover = check === "discover"
  const plan = check === "discover" ? undefined : check
  const reader = deploymentReader(target, composeConfirmed)
  let warnings = 0
  if (!reader || cluster !== target.cluster || instance !== target.instance) throw new Error("target unavailable")
  const session_id = "version-" + crypto.randomUUID()
  async function read(tool: typeof TOOLS.k8s | typeof TOOLS.shell, args: Record<string, string>) {
    let output = "", result = ""
    await callTool(session, { cluster, instance, tool, signal, arguments: { session_id, ...args } }, event => {
      if (event.type === "output" && event.kind !== "progress") output += event.data
      if (event.type === "result") result = extractText(event.result).trim()
    })
    if (result !== (tool === TOOLS.k8s ? "Kubernetes operation complete." : "Operation complete.")) throw new Error("not complete")
    // kubectl appends sanitized stderr after stdout. Recognize only complete trailing Warning lines.
    if (tool === TOOLS.k8s) {
      output = output.replace(/(\nversion-end\n)((?:Warning: [^\r\n]+\n)+)$/, (_, end, lines: string) => {
        warnings += lines.trimEnd().split("\n").length
        return end
      })
    }
    return unpack(output)
  }
  const images = new Set<string>()
  const imageRefs = new Set<string>()
  const instances: string[] = []
  const expected: string[] = []
  if (reader === "compose") {
    const rows = await read(TOOLS.shell, { command: composeCommand(namespace, application, discover) })
    let ready = rows.length > 0
    for (const [name, project, service, status, image, id, start, health] of rows) {
      if (namespace !== project || application !== service || !name || !image || !imageID.test(id)) throw new Error("unmatched")
      const running = status === "running" && !!Date.parse(start)
      instances.push(`${name.replace(/^\//, "")} · ${status}${health ? " / " + health : ""}${running ? " · 启动于 " + new Date(start).toLocaleString() : ""}`)
      if (!running || (health && health !== "healthy")) ready = false
      if (running) { imageRefs.add(image); images.add(image + " · " + id) }
    }
    const issues: string[] = []
    if (plan && (!("version" in plan) || rows.some(row => row[4] !== plan.version))) issues.push("容器镜像与计划版本不符")
    if (!ready) issues.push("缺少运行中的容器，或容器状态未就绪")
    if (images.size > 1) issues.push("不同实例的镜像标识不一致")
    const directory = discover && rows[0]?.[8]?.startsWith("/") && rows.every(row => row[8] === rows[0][8]) ? rows[0][8] : undefined
    return { warnings, issues, directory, resource: `Compose · ${namespace} / ${application}`, instances, expected, images: [...images], imageRefs: [...imageRefs],
      consistent: issues.length === 0 && images.size === 1, observedAt: new Date().toLocaleString(), change: "容器启动时间仅供对照，未关联部署记录。" }
  }

  const workload = plan ? { name: application, uid: undefined } : await boundWorkload(cluster, instance, namespace, application, signal)
  const fields = check ? desired + String.raw`{"\t"}{.metadata.annotations.meta\.helm\.sh/release-name}{"\t"}{.metadata.annotations.meta\.helm\.sh/release-namespace}` : desired
  const get = (kind: string, fields: string, name?: string) => read(TOOLS.k8s, {
    operation: "get", namespace, kind, ...(name ? { name } : {}),
    output: String.raw`jsonpath={"version-begin\n"}${fields}{"\nversion-end\n"}`,
  })
  const first = await get("deployments", fields, workload.name)
  if (first.length !== 1 || !first[0][0] || (!plan && first[0][0] !== workload.uid)) throw new Error("binding")
  const release = check && first[0][8] === namespace ? first[0][7] : undefined
  if (check ? !release || (plan && release !== plan.release) : first[0].length !== 7) throw new Error("binding")
  const [uid, generation, observed, want, updated, ready, containers] = first[0]
  const spec = new Map(containers.split(";").filter(Boolean).map(s => {
    const [name, image] = s.split("=")
    expected.push(name + " · " + image)
    return [name, image]
  }))
  const rs = await get("replicasets", replicaSets)
  const owned = new Set(rs.filter(([id, parent]) => id && parent === uid).map(([id]) => id))
  const live = await get("pods", pods)
  const last = await get("deployments", fields, workload.name)
  if (JSON.stringify(first) !== JSON.stringify(last)) throw new Error("changed")
  const issues = new Set<string>()
  if (plan && ![...spec.values()].some(ref => "tag" in plan ? ref.endsWith(":" + plan.tag) : ref === plan.version)) issues.add("Deployment 镜像与计划版本不符")
  if (!generation || generation !== observed || !Number(want) || want !== updated || want !== ready || !spec.size) {
    issues.add("尚未确认当前配置和全部期望副本已就绪")
  }
  const byName = new Map<string, string>()
  for (const [name, parent, deleting, phase, condition, statuses] of live) {
    if (!owned.has(parent) || deleting) continue
    const running = phase === "Running" && condition === "True"
    instances.push(`${name} · ${running ? "就绪" : "未就绪"}`)
    const seen = new Set<string>()
    for (const entry of (statuses || "").split(";").filter(Boolean)) {
      const [container, image, id, isReady, start] = entry.split("=")
      if (!spec.has(container)) continue
      if (!image || !id || !imageID.test(id) || !Date.parse(start)) { issues.add(`${name} 的镜像或启动时间缺失`); continue }
      seen.add(container)
      imageRefs.add(image)
      images.add(`${container} · ${image} · ${id}`)
      const ref = spec.get(container)!
      const digest = ref.split("@")[1]
      if (isReady !== "true") issues.add(`${name} 的 ${container} 尚未就绪`)
      if (digest ? id.split("@").at(-1) !== digest : image !== ref) issues.add(`${name} 的 ${container} 与配置镜像不符`)
      if (byName.has(container) && byName.get(container) !== id) issues.add(`不同副本的 ${container} 镜像标识不一致`)
      byName.set(container, id)
    }
    if (!running || seen.size !== spec.size) issues.add(`${name} 未就绪或缺少容器运行证据`)
  }
  if (instances.length !== Number(want)) issues.add(`期望 ${want} 个副本，实际找到 ${instances.length} 个`)
  // The audit contains names, not UIDs. Only label these as same-name operations.
  const observedAt = new Date().toLocaleString()
  let change = "未能读取近期审计"
  try {
    const { events, error } = await fetchAudit(session, { cluster, instance, limit: "100" })
    if (!error && events) {
      const hit = events.find(e => {
        const match = /^doops_k8s (rollout-restart|scale) namespace=(\S+) resource=(?:deployment|deployments|deploy)\/(\S+)(?: |$)/i.exec(e.command_summary ?? "")
        return e.status === "success" && e.cluster === cluster && e.instance === instance && match && match[2] === namespace && match[3] === workload.name
      })
      change = hit ? `同名资源操作 #${hit.id} · ${hit.command_summary?.split(" ")[1]} · ${hit.username || hit.user_id || "未标注"} · ${hit.ended_at || "时间未知"}`
        : "最近 100 条可见目标审计中没有同名资源的扩缩容或重启记录。"
    }
  } catch { /* Missing audit is shown independently from the runtime observation. */ }
  return { warnings, release, workload: workload.name, resource: "Deployment · " + workload.name, expected, images: [...images], imageRefs: [...imageRefs], instances, observedAt,
    consistent: issues.size === 0, issues: [...issues], change }
}
