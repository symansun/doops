import type { AgentComposerReference, AgentComposerReferenceKind, AgentComposerReferenceSource } from "@agent-cloud/agent-ui"
import { callTool, extractText, type Session, type Target } from "./client.ts"
import { TOOLS } from "./gateway.ts"
import { assetRequest, type ManifestResource, type TargetManifestResponse } from "./assets.ts"
import { listCredentials, type CredentialResource, type CredentialType, type CredentialUse } from "./credentials.ts"
import { effectiveSkillTargetMode, fetchPlatformSkills, type PlatformSkillRecord } from "./skills-registry.ts"
import { formatCatalogAssetAddress, formatManifestAttributes } from "./asset-agent-link.ts"
import { resourceKindLabel as manifestKindLabel } from "./target-manifest.ts"
import type { MonitorTargetRef } from "./monitor-engine.ts"

export type AgentResourceKind =
  | "repository"
  | "database"
  | "website"
  | "image"
  | "machine"
  | "system"
  | "cluster"
  | "manifest"
  | "credential"
  | "skill"
  | "knowledge"

export interface AgentResourceOption {
  id: string
  resourceKind: AgentResourceKind
  mentionKind: AgentComposerReferenceKind
  name: string
  label: string
  description: string
  sourceLabel: string
  modelText: string
  searchText: string
  targets: MonitorTargetRef[]
  onCurrentTarget: boolean
  skillSlug?: string
}

export interface ResourceCatalogRecordLike {
  id: string
  kind: string
  name: string
  environment?: string
  cluster?: string
  instance?: string
  details?: Record<string, string>
}

export interface MachineAssetLike {
  asset_id: string
  name: string
  kind?: string
  address?: string
  cpu_count?: number
  memory_gib?: number
  cluster?: string
  instance?: string
  tags?: string[]
}

export interface BusinessSystemLike {
  asset_id: string
  name: string
  owner?: string
  active?: boolean
  deployments?: Array<{
    cluster: string
    instance: string
    namespace: string
    application?: string
    app_name?: string
    database?: string
  }>
}

export interface ClusterAssetLike {
  asset_id: string
  name: string
  environment?: string
  cluster?: string
  instance?: string
  sources?: Array<{ cluster: string; instance: string }>
  namespaces?: Array<{ name: string }>
}

const RESOURCE_KIND_LABELS: Record<AgentResourceKind, string> = {
  repository: "代码仓库",
  database: "数据库",
  website: "网站",
  image: "镜像",
  machine: "机器",
  system: "业务系统",
  cluster: "集群",
  manifest: "目标资源",
  credential: "凭据",
  skill: "Skill",
  knowledge: "知识库",
}

const RESOURCE_KIND_ALIASES: Record<AgentResourceKind, string> = {
  repository: "代码仓库 仓库 git repo repository code",
  database: "数据库 db sql mysql postgres mongo database",
  website: "网站 站点 域名 web site website http https",
  image: "镜像 容器 oci image docker registry",
  machine: "机器 主机 服务器 节点 vm physical host machine server",
  system: "业务系统 系统 应用 business system app",
  cluster: "集群 k8s kubernetes namespace cluster",
  manifest: "资源 清单 工作负载 deployment service ingress manifest",
  credential: "凭据 密钥 令牌 证书 credential secret token",
  skill: "技能 巡检 skill plugin",
  knowledge: "知识库 文档 kb knowledge doc",
}

const CREDENTIAL_TYPE_LABELS: Record<CredentialType, string> = {
  registry: "镜像仓库",
  tls: "TLS 证书",
  opaque: "通用密钥",
  helmRepository: "Helm 仓库",
  gitToken: "Git 令牌",
  modelProvider: "模型服务",
}

const CREDENTIAL_USE_LABELS: Record<CredentialUse, string> = {
  imagePull: "拉取镜像",
  gitCheckout: "读取代码",
  helmPull: "拉取 Helm 包",
  tls: "TLS 证书",
  opaqueSecret: "通用密钥",
  database: "数据库连接",
  modelProvider: "调用模型",
}

const MAX_MONITOR_PROMPT_CHARS = 7600

export function resourceKindLabel(kind: AgentResourceKind): string {
  return RESOURCE_KIND_LABELS[kind]
}

function targetRefKey(t: MonitorTargetRef): string {
  return `${t.cluster}/${t.instance}`
}

function dedupeTargets(list: readonly MonitorTargetRef[]): MonitorTargetRef[] {
  const seen = new Set<string>()
  const out: MonitorTargetRef[] = []
  for (const t of list) {
    const cluster = (t.cluster || "").trim()
    const instance = (t.instance || "").trim()
    if (!cluster || !instance) continue
    const key = `${cluster}/${instance}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({ cluster, instance })
  }
  return out
}

function matchesTarget(targets: readonly MonitorTargetRef[], current: MonitorTargetRef): boolean {
  return targets.some((t) => t.cluster === current.cluster && t.instance === current.instance)
}

function sourceLabelForTargets(targets: readonly MonitorTargetRef[], current: MonitorTargetRef): string {
  if (targets.length === 0) return "待接入"
  if (matchesTarget(targets, current)) {
    return targets.length === 1 ? "当前目标" : `当前目标 +${targets.length - 1}`
  }
  if (targets.length === 1) return targetRefKey(targets[0])
  return `${targetRefKey(targets[0])} +${targets.length - 1}`
}

function cleanField(value?: string): string {
  return (value ?? "").replace(/[\r\n\t]+/g, " ").trim()
}

export function buildResourceOptionsFromSnapshot(input: {
  currentTarget: MonitorTargetRef
  catalog?: readonly ResourceCatalogRecordLike[]
  machines?: readonly MachineAssetLike[]
  systems?: readonly BusinessSystemLike[]
  clusters?: readonly ClusterAssetLike[]
  manifest?: readonly ManifestResource[]
  credentials?: readonly CredentialResource[]
  skills?: readonly PlatformSkillRecord[]
  knowledgeDocuments?: readonly string[]
}): AgentResourceOption[] {
  const { currentTarget } = input
  const currentKey = targetRefKey(currentTarget)
  const options: AgentResourceOption[] = []
  const seenIds = new Set<string>()
  const manifestCoveredNames = new Set<string>()

  const push = (opt: AgentResourceOption) => {
    if (seenIds.has(opt.id)) return
    seenIds.add(opt.id)
    options.push(opt)
  }

  for (const row of input.catalog ?? []) {
    const kind = row.kind as AgentResourceKind
    if (kind !== "repository" && kind !== "database" && kind !== "website" && kind !== "image") continue
    const details = row.details ?? {}
    const targets = row.cluster && row.instance ? [{ cluster: row.cluster, instance: row.instance }] : []
    const onCurrentTarget = matchesTarget(targets, currentTarget)
    const name = cleanField(row.name) || row.id
    const env = cleanField(row.environment)
    const addr = formatCatalogAssetAddress({
      kind,
      name,
      details,
    })
    let description = ""
    let modelText = ""
    if (kind === "repository") {
      const provider = cleanField(details.provider)
      const url = cleanField(details.url)
      const branch = cleanField(details.default_branch)
      const credRef = cleanField(details.credential_ref)
      description = [provider, url, branch ? `分支:${branch}` : "", credRef ? `凭据:${credRef}` : ""].filter(Boolean).join(" · ")
      const parts = [
        `名称=${name}`,
        provider ? `平台=${provider}` : "",
        url ? `地址=${url}` : "",
        branch ? `分支=${branch}` : "",
        env ? `环境=${env}` : "",
        credRef ? `关联凭据=${credRef}（走受管 gitCheckout 凭据，禁止输出明文）` : "",
        targets.length ? `归属=${targetRefKey(targets[0])}` : "",
      ].filter(Boolean)
      modelText = `[引用资产:代码仓库] ${parts.join(" | ")}`
      manifestCoveredNames.add(`repository:${name}`)
    } else if (kind === "database") {
      // Deliberately omit raw host/port from AI modelText to preserve RES-01 privacy invariants.
      const engine = cleanField(details.engine)
      const dbName = cleanField(details.database)
      description = [engine, dbName, env ? `环境:${env}` : ""].filter(Boolean).join(" · ")
      const parts = [
        `名称=${name}`,
        engine ? `引擎=${engine}` : "",
        dbName ? `库名=${dbName}` : "",
        env ? `环境=${env}` : "",
        targets.length ? `归属=${targetRefKey(targets[0])}` : "",
        "连接请通过 DoSql 与工作区 target.json 解析",
      ].filter(Boolean)
      modelText = `[引用资产:数据库] ${parts.join(" | ")}`
      manifestCoveredNames.add(`database:${name}`)
    } else if (kind === "website") {
      description = [addr, env ? `环境:${env}` : ""].filter(Boolean).join(" · ")
      const parts = [
        `名称=${name}`,
        addr ? `地址=${addr}` : "",
        env ? `环境=${env}` : "",
        targets.length ? `归属=${targetRefKey(targets[0])}` : "",
      ].filter(Boolean)
      modelText = `[引用资产:网站] ${parts.join(" | ")}`
      manifestCoveredNames.add(`site:${name}`)
    } else {
      description = [addr, env ? `环境:${env}` : ""].filter(Boolean).join(" · ")
      const parts = [
        `名称=${name}`,
        addr ? `镜像=${addr}` : "",
        env ? `环境=${env}` : "",
        targets.length ? `归属=${targetRefKey(targets[0])}` : "",
      ].filter(Boolean)
      modelText = `[引用资产:镜像] ${parts.join(" | ")}`
      manifestCoveredNames.add(`image:${name}`)
    }

    push({
      id: `asset:${kind}:${row.id}`,
      resourceKind: kind,
      mentionKind: kind === "repository" || kind === "image" ? "plugin" : "knowledge",
      name,
      label: `${RESOURCE_KIND_LABELS[kind]} · ${name}`,
      description: description || addr || name,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText,
      searchText: `${RESOURCE_KIND_ALIASES[kind]} ${name} ${row.id} ${env} ${description} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
    })
  }

  for (const m of input.machines ?? []) {
    const targets = m.cluster && m.instance ? [{ cluster: m.cluster, instance: m.instance }] : []
    const onCurrentTarget = matchesTarget(targets, currentTarget)
    const name = cleanField(m.name) || m.asset_id
    const addr = cleanField(m.address)
    const tags = (m.tags ?? []).map(cleanField).filter(Boolean)
    const spec = [m.cpu_count ? `${m.cpu_count}C` : "", m.memory_gib ? `${m.memory_gib}GiB` : ""].filter(Boolean).join("/")
    const description = [m.asset_id, addr, spec, tags.slice(0, 3).join(",")].filter(Boolean).join(" · ")
    const parts = [
      `名称=${name}`,
      `编号=${m.asset_id}`,
      addr ? `地址=${addr}` : "",
      tags.length ? `标签=${tags.slice(0, 6).join(",")}` : "",
      targets.length ? `归属=${targetRefKey(targets[0])}` : "",
    ].filter(Boolean)
    manifestCoveredNames.add(`machine:${name}`)
    push({
      id: `asset:machine:${m.asset_id}`,
      resourceKind: "machine",
      mentionKind: "knowledge",
      name,
      label: `${RESOURCE_KIND_LABELS.machine} · ${name}`,
      description: description || m.asset_id,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText: `[引用资产:机器] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.machine} ${name} ${m.asset_id} ${addr} ${tags.join(" ")} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
    })
  }

  for (const sys of input.systems ?? []) {
    const deps = sys.deployments ?? []
    const targets = dedupeTargets(deps.map((d) => ({ cluster: d.cluster, instance: d.instance })))
    const onCurrentTarget = matchesTarget(targets, currentTarget)
    const name = cleanField(sys.name) || sys.asset_id
    const owner = cleanField(sys.owner)
    const depSummary = deps
      .slice(0, 4)
      .map((d) => {
        const app = cleanField(d.application || d.app_name)
        const coord = [cleanField(d.namespace), app].filter(Boolean).join("/")
        return `${d.cluster}/${d.instance}:${coord || "-"}${d.database ? `(db:${d.database})` : ""}`
      })
      .join("; ")
    const description = [sys.asset_id, owner ? `负责人:${owner}` : "", depSummary].filter(Boolean).join(" · ")
    const parts = [
      `名称=${name}`,
      `编号=${sys.asset_id}`,
      owner ? `负责人=${owner}` : "",
      depSummary ? `部署=${depSummary}` : "",
    ].filter(Boolean)
    manifestCoveredNames.add(`system:${name}`)
    push({
      id: `asset:system:${sys.asset_id}`,
      resourceKind: "system",
      mentionKind: "knowledge",
      name,
      label: `${RESOURCE_KIND_LABELS.system} · ${name}`,
      description: description || sys.asset_id,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText: `[引用资产:业务系统] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.system} ${name} ${sys.asset_id} ${owner} ${depSummary} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
    })
  }

  for (const cl of input.clusters ?? []) {
    const rawTargets: MonitorTargetRef[] = []
    if (cl.cluster && cl.instance) rawTargets.push({ cluster: cl.cluster, instance: cl.instance })
    for (const src of cl.sources ?? []) rawTargets.push({ cluster: src.cluster, instance: src.instance })
    const targets = dedupeTargets(rawTargets)
    const onCurrentTarget = matchesTarget(targets, currentTarget)
    const name = cleanField(cl.name) || cl.asset_id
    const nsNames = (cl.namespaces ?? []).map((n) => cleanField(n.name)).filter(Boolean)
    const description = [cl.asset_id, cleanField(cl.environment), nsNames.length ? `命名空间:${nsNames.slice(0, 4).join(",")}` : ""].filter(Boolean).join(" · ")
    const parts = [
      `名称=${name}`,
      `编号=${cl.asset_id}`,
      nsNames.length ? `命名空间=${nsNames.slice(0, 8).join(",")}` : "",
      targets.length ? `归属=${targets.map(targetRefKey).join(",")}` : "",
    ].filter(Boolean)
    manifestCoveredNames.add(`cluster:${name}`)
    push({
      id: `asset:cluster:${cl.asset_id}`,
      resourceKind: "cluster",
      mentionKind: "plugin",
      name,
      label: `${RESOURCE_KIND_LABELS.cluster} · ${name}`,
      description: description || cl.asset_id,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText: `[引用资产:K8s集群] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.cluster} ${name} ${cl.asset_id} ${nsNames.join(" ")} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
    })
  }

  for (const cred of input.credentials ?? []) {
    const name = cleanField(cred.name)
    if (!name) continue
    const typeLabel = CREDENTIAL_TYPE_LABELS[cred.type] ?? cred.type
    const binding = cred.bindings?.[0]
    const useLabel = binding?.scope.use ? (CREDENTIAL_USE_LABELS[binding.scope.use] ?? binding.scope.use) : ""
    const description = [typeLabel, useLabel, cred.scope === "platform" ? "平台" : "个人"].filter(Boolean).join(" · ")
    const parts = [
      `名称=${name}`,
      `类型=${cred.type}`,
      binding?.scope.use ? `用途=${binding.scope.use}` : "",
      `归属=${currentKey}`,
      "仅引用受管凭据名，禁止读取或输出明文",
    ].filter(Boolean)
    manifestCoveredNames.add(`credential:${name}`)
    push({
      id: `credential:${name}`,
      resourceKind: "credential",
      mentionKind: "session",
      name,
      label: `${RESOURCE_KIND_LABELS.credential} · ${name}`,
      description,
      sourceLabel: "当前目标",
      modelText: `[引用凭据元数据] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.credential} ${name} ${cred.type} ${typeLabel} ${useLabel} ${currentKey}`.toLowerCase(),
      targets: [currentTarget],
      onCurrentTarget: true,
    })
  }

  for (const skill of input.skills ?? []) {
    if (!skill.enabled) continue
    const mode = effectiveSkillTargetMode(skill)
    const allowed = mode === "all" || (skill.target_bindings ?? []).some((b) => b.cluster === currentTarget.cluster && b.instance === currentTarget.instance)
    if (!allowed) continue
    const name = cleanField(skill.name) || skill.slug
    const desc = cleanField(skill.description)
    push({
      id: `skill:${skill.slug}`,
      resourceKind: "skill",
      mentionKind: "skill",
      name,
      label: `${RESOURCE_KIND_LABELS.skill} · ${name}`,
      description: desc ? `${skill.slug} · ${desc}` : skill.slug,
      sourceLabel: mode === "all" ? "全部 Agent" : "已挂载",
      modelText: `[调用 Skill] slug=${skill.slug} | 名称=${name}`,
      searchText: `${RESOURCE_KIND_ALIASES.skill} ${name} ${skill.slug} ${desc} ${skill.category}`.toLowerCase(),
      targets: [currentTarget],
      onCurrentTarget: true,
      skillSlug: skill.slug,
    })
  }

  for (const rawName of input.knowledgeDocuments ?? []) {
    const name = cleanField(rawName)
    if (!name || name.includes("/") || name.includes("..")) continue
    push({
      id: `kb:${name}`,
      resourceKind: "knowledge",
      mentionKind: "knowledge",
      name,
      label: `${RESOURCE_KIND_LABELS.knowledge} · ${name}`,
      description: name,
      sourceLabel: "当前目标",
      modelText: `[引用知识库] 文档=${name} | 归属=${currentKey} | 读取请使用 doops_kb，不要臆造正文`,
      searchText: `${RESOURCE_KIND_ALIASES.knowledge} ${name} ${currentKey}`.toLowerCase(),
      targets: [currentTarget],
      onCurrentTarget: true,
    })
  }

  for (const res of input.manifest ?? []) {
    if (manifestCoveredNames.has(`${res.kind}:${res.name}`)) continue
    const attrSummary = formatManifestAttributes(res.attributes)
    const name = cleanField(res.name) || res.ref
    const kindTag = res.kind.startsWith("plugin:")
      ? res.kind.replace(/^plugin:/, "")
      : manifestKindLabel(res.kind)
    const parts = [
      `类型=${res.kind}`,
      `名称=${name}`,
      `引用=${res.ref}`,
      attrSummary ? `属性=${attrSummary}` : "",
      `归属=${currentKey}`,
    ].filter(Boolean)
    push({
      id: `manifest:${res.ref}`,
      resourceKind: "manifest",
      mentionKind: "plugin",
      name,
      label: `${kindTag} · ${name}`,
      description: attrSummary || res.ref,
      sourceLabel: "当前目标",
      modelText: `[引用目标清单资源] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.manifest} ${res.kind} ${name} ${res.ref} ${attrSummary} ${currentKey}`.toLowerCase(),
      targets: [currentTarget],
      onCurrentTarget: true,
    })
  }

  return options
}

export function rankAgentResourceOptions(
  options: readonly AgentResourceOption[],
  rawQuery: string,
  limit = 32,
): AgentResourceOption[] {
  const query = rawQuery.trim().toLowerCase()
  const tokens = query ? query.split(/\s+/).filter(Boolean) : []
  const kindWeight: Record<AgentResourceKind, number> = {
    repository: 0,
    system: 1,
    database: 2,
    website: 3,
    machine: 4,
    cluster: 5,
    image: 6,
    manifest: 7,
    credential: 8,
    skill: 9,
    knowledge: 3,
  }
  const scored: Array<{ item: AgentResourceOption; score: number; index: number }> = []
  options.forEach((item, index) => {
    if (tokens.length > 0 && !tokens.every((t) => item.searchText.includes(t))) return
    let score = 0
    if (item.onCurrentTarget) score += 100
    if (query) {
      const lowerName = item.name.toLowerCase()
      if (lowerName === query) score += 80
      else if (lowerName.startsWith(query)) score += 50
      else if (lowerName.includes(query)) score += 30
      else if (item.label.toLowerCase().includes(query)) score += 20
    }
    score -= kindWeight[item.resourceKind]
    scored.push({ item, score, index })
  })
  scored.sort((a, b) => b.score - a.score || a.index - b.index)
  return scored.slice(0, limit).map((s) => s.item)
}

export function toComposerReference(option: AgentResourceOption): AgentComposerReference {
  return {
    kind: option.mentionKind,
    id: option.id,
    label: option.label,
    description: option.description,
    sourceLabel: option.sourceLabel,
    modelText: option.modelText,
  }
}

export function resolveDispatchTargets(
  selectedResources: readonly AgentResourceOption[],
  allTargets: readonly Target[],
  fallbackTarget: Target | null,
): {
  matchedOnline: Target[]
  matchedOffline: Target[]
  unboundResources: AgentResourceOption[]
} {
  const byKey = new Map(allTargets.map((t) => [`${t.cluster}/${t.instance}`, t]))
  const onlineMap = new Map<string, Target>()
  const offlineMap = new Map<string, Target>()
  const unboundResources: AgentResourceOption[] = []

  for (const res of selectedResources) {
    if (res.targets.length === 0) {
      unboundResources.push(res)
      continue
    }
    for (const ref of res.targets) {
      const key = targetRefKey(ref)
      const target = byKey.get(key)
      if (!target) {
        offlineMap.set(key, {
          key,
          cluster: ref.cluster,
          instance: ref.instance,
          status: "offline",
        })
      } else if (target.status === "offline") {
        offlineMap.set(key, target)
      } else {
        onlineMap.set(key, target)
      }
    }
  }

  if (onlineMap.size === 0 && fallbackTarget && fallbackTarget.status !== "offline") {
    onlineMap.set(targetRefKey(fallbackTarget), fallbackTarget)
  }

  return {
    matchedOnline: Array.from(onlineMap.values()),
    matchedOffline: Array.from(offlineMap.values()),
    unboundResources,
  }
}

export function composeResourceTaskPrompt(
  selectedResources: readonly AgentResourceOption[],
  instruction: string,
  options?: { maxChars?: number },
): string {
  const maxChars = options?.maxChars ?? MAX_MONITOR_PROMPT_CHARS
  const cleanTask = instruction.trim()
  const lines = selectedResources
    .map((r) => r.modelText.trim())
    .filter(Boolean)
  const combined = lines.length > 0
    ? [lines.join("\n"), cleanTask].filter(Boolean).join("\n\n")
    : cleanTask
  if (combined.length <= maxChars) return combined
  return combined.slice(0, Math.max(0, maxChars - 1)).trimEnd() + "…"
}

export function extractReferencedSkillSlugs(selectedResources: readonly AgentResourceOption[]): string[] {
  const seen = new Set<string>()
  const slugs: string[] = []
  for (const res of selectedResources) {
    if (res.skillSlug && !seen.has(res.skillSlug)) {
      seen.add(res.skillSlug)
      slugs.push(res.skillSlug)
    }
  }
  return slugs
}

interface CacheEntry {
  at: number
  options: AgentResourceOption[]
}

const resourceCache = new Map<string, CacheEntry>()
const CACHE_TTL_MS = 30_000

async function listKnowledgeDocumentNames(session: Session, target: Target, signal?: AbortSignal): Promise<string[]> {
  let buf = ""
  await callTool(
    session,
    {
      cluster: target.cluster,
      instance: target.instance,
      tool: TOOLS.kb,
      signal,
      arguments: { session_id: "mention-kb", operation: "list" },
    },
    (event) => {
      if (event.type === "output") buf += event.data
      else if (event.type === "result") buf += extractText(event.result)
    },
  )
  const listed = JSON.parse(buf) as { documents?: { name?: string }[] }
  return (listed.documents ?? []).map((doc) => (doc.name ?? "").trim()).filter(Boolean)
}

export function clearAgentResourceCache() {
  resourceCache.clear()
}

export async function loadAgentResourceCatalog(
  session: Session,
  target: Target,
  signal?: AbortSignal,
  options?: { force?: boolean },
): Promise<AgentResourceOption[]> {
  const cacheKey = `${session.gateway}|${session.userId || session.username || (session.demo ? "demo" : "")}|${target.cluster}/${target.instance}`
  const cached = resourceCache.get(cacheKey)
  if (!options?.force && cached && Date.now() - cached.at < CACHE_TTL_MS) {
    return cached.options
  }

  const manifestQuery = new URLSearchParams({ cluster: target.cluster, instance: target.instance })
  const [
    repoRes,
    dbRes,
    webRes,
    imgRes,
    machinesRes,
    systemsRes,
    clustersRes,
    manifestRes,
    credsRes,
    skillsRes,
    knowledgeRes,
  ] = await Promise.allSettled([
    assetRequest<{ records?: ResourceCatalogRecordLike[] }>("catalog", undefined, new URLSearchParams({ kind: "repository" }), signal),
    assetRequest<{ records?: ResourceCatalogRecordLike[] }>("catalog", undefined, new URLSearchParams({ kind: "database" }), signal),
    assetRequest<{ records?: ResourceCatalogRecordLike[] }>("catalog", undefined, new URLSearchParams({ kind: "website" }), signal),
    assetRequest<{ records?: ResourceCatalogRecordLike[] }>("catalog", undefined, new URLSearchParams({ kind: "image" }), signal),
    assetRequest<{ machines?: MachineAssetLike[] }>("machines", undefined, undefined, signal),
    assetRequest<{ systems?: BusinessSystemLike[] }>("systems", undefined, undefined, signal),
    assetRequest<{ clusters?: ClusterAssetLike[] }>("clusters", undefined, undefined, signal),
    assetRequest<TargetManifestResponse>("target-manifest", undefined, manifestQuery, signal),
    listCredentials(session, target, "target"),
    fetchPlatformSkills(session, {}, signal),
    listKnowledgeDocumentNames(session, target, signal),
  ])

  const catalog: ResourceCatalogRecordLike[] = []
  for (const r of [repoRes, dbRes, webRes, imgRes]) {
    if (r.status === "fulfilled" && Array.isArray(r.value.records)) {
      catalog.push(...r.value.records)
    }
  }

  const built = buildResourceOptionsFromSnapshot({
    currentTarget: { cluster: target.cluster, instance: target.instance },
    catalog,
    machines: machinesRes.status === "fulfilled" ? (machinesRes.value.machines ?? []) : [],
    systems: systemsRes.status === "fulfilled" ? (systemsRes.value.systems ?? []) : [],
    clusters: clustersRes.status === "fulfilled" ? (clustersRes.value.clusters ?? []) : [],
    manifest: manifestRes.status === "fulfilled" ? (manifestRes.value.manifest?.resources ?? []) : [],
    credentials: credsRes.status === "fulfilled" ? credsRes.value : [],
    skills: skillsRes.status === "fulfilled" ? (skillsRes.value.skills ?? []) : [],
    knowledgeDocuments: knowledgeRes.status === "fulfilled" ? knowledgeRes.value : [],
  })

  if (!signal?.aborted) {
    resourceCache.set(cacheKey, { at: Date.now(), options: built })
  }
  return built
}

export function createAgentResourceReferenceSource(
  session: Session,
  target: Target,
): AgentComposerReferenceSource {
  return {
    async search(query: string, signal: AbortSignal): Promise<AgentComposerReference[]> {
      const options = await loadAgentResourceCatalog(session, target, signal)
      if (signal.aborted) return []
      return rankAgentResourceOptions(options, query, 24).map(toComposerReference)
    },
  }
}
