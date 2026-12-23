import type { AgentComposerReference, AgentComposerReferenceKind, AgentComposerReferenceSource } from "@agent-cloud/agent-ui"
import type { Session, Target } from "./client.ts"
import { assetGet, type ManifestResource, type TargetManifestResponse } from "./assets.ts"
import { listCredentials, type CredentialResource, type CredentialType, type CredentialUse } from "./credentials.ts"
import { effectiveSkillTargetMode, fetchPlatformSkills, type PlatformSkillRecord } from "./skills-registry.ts"
import { formatCatalogAssetAddress, formatManifestAttributes } from "./asset-agent-link.ts"
import { formatKBScopeTag, listKnowledgeDocs, normalizeKBPathInput, type KBDocument } from "./kb-client.ts"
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
  environment?: string
  machineAssetId?: string
  scopeAllTargets?: boolean
  relatedDatabases?: string[]
  systemId?: string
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

export interface BusinessWebsiteLike {
  name: string
  environment?: string
  scheme: string
  domain: string
  path?: string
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
  websites?: BusinessWebsiteLike[]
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

export type KnowledgeDocumentMentionInput =
  | string
  | Pick<KBDocument, "id" | "path" | "scope" | "cluster" | "instance" | "title" | "category" | "summary" | "tags">

export function buildResourceOptionsFromSnapshot(input: {
  currentTarget: MonitorTargetRef
  catalog?: readonly ResourceCatalogRecordLike[]
  machines?: readonly MachineAssetLike[]
  systems?: readonly BusinessSystemLike[]
  clusters?: readonly ClusterAssetLike[]
  manifest?: readonly ManifestResource[]
  credentials?: readonly CredentialResource[]
  skills?: readonly PlatformSkillRecord[]
  knowledgeDocuments?: readonly KnowledgeDocumentMentionInput[]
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
    if (kind !== "repository" && kind !== "database" && kind !== "image") continue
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
      ...(env ? { environment: env } : {}),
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
      machineAssetId: m.asset_id,
    })
  }

  for (const sys of input.systems ?? []) {
    const deps = sys.deployments ?? []
    const websites = sys.websites ?? []
    const targets = dedupeTargets([
      ...deps.map((d) => ({ cluster: d.cluster, instance: d.instance })),
      ...websites.filter((w) => w.cluster && w.instance).map((w) => ({ cluster: w.cluster!, instance: w.instance! })),
    ])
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
    const siteSummary = websites
      .slice(0, 3)
      .map((w) => `${w.scheme === "http" ? "http" : "https"}://${cleanField(w.domain)}${cleanField(w.path) || "/"}`)
      .join(", ")
    const description = [sys.asset_id, owner ? `负责人:${owner}` : "", siteSummary, depSummary].filter(Boolean).join(" · ")
    const parts = [
      `名称=${name}`,
      `编号=${sys.asset_id}`,
      owner ? `负责人=${owner}` : "",
      siteSummary ? `网站=${siteSummary}` : "",
      depSummary ? `部署=${depSummary}` : "",
    ].filter(Boolean)
    manifestCoveredNames.add(`system:${name}`)
    const relatedDatabases = Array.from(
      new Set(deps.map((d) => cleanField(d.database)).filter(Boolean)),
    )
    push({
      id: `asset:system:${sys.asset_id}`,
      resourceKind: "system",
      mentionKind: "knowledge",
      name,
      label: `${RESOURCE_KIND_LABELS.system} · ${name}`,
      description: description || sys.asset_id,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText: `[引用资产:业务系统] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.system} ${name} ${sys.asset_id} ${owner} ${siteSummary} ${depSummary} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
      ...(relatedDatabases.length > 0 ? { relatedDatabases } : {}),
    })

    if (sys.active === false) continue
    for (const site of websites) {
      const domain = cleanField(site.domain).toLowerCase()
      if (!domain) continue
      const siteName = cleanField(site.name) || domain
      const scheme = site.scheme === "http" ? "http" : "https"
      const rawPath = cleanField(site.path) || "/"
      const path = rawPath.startsWith("/") ? rawPath : `/${rawPath}`
      const addr = `${scheme}://${domain}${path}`
      const env = cleanField(site.environment)
      const siteTargets = site.cluster && site.instance ? [{ cluster: site.cluster, instance: site.instance }] : []
      const siteOnCurrent = matchesTarget(siteTargets, currentTarget)
      const siteDesc = [addr, env ? `环境:${env}` : "", `系统:${name}`].filter(Boolean).join(" · ")
      const siteParts = [
        `名称=${siteName}`,
        `地址=${addr}`,
        env ? `环境=${env}` : "",
        `所属业务系统=${sys.asset_id}(${name})`,
        siteTargets.length ? `归属=${targetRefKey(siteTargets[0])}` : "",
      ].filter(Boolean)
      manifestCoveredNames.add(`site:${siteName}`)
      manifestCoveredNames.add(`site:${domain}`)
      push({
        id: `asset:website:${sys.asset_id}:${scheme}:${domain}:${path}:${site.cluster ?? ""}:${site.instance ?? ""}`,
        resourceKind: "website",
        mentionKind: "knowledge",
        name: siteName,
        label: `${RESOURCE_KIND_LABELS.website} · ${siteName}`,
        description: siteDesc,
        sourceLabel: sourceLabelForTargets(siteTargets, currentTarget),
        modelText: `[引用资产:网站] ${siteParts.join(" | ")}`,
        searchText: `${RESOURCE_KIND_ALIASES.website} ${siteName} ${domain} ${addr} ${env} ${sys.asset_id} ${name} ${siteTargets.map(targetRefKey).join(" ")}`.toLowerCase(),
        targets: siteTargets,
        onCurrentTarget: siteOnCurrent,
        ...(env ? { environment: env } : {}),
        systemId: sys.asset_id,
      })
    }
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
    const clEnv = cleanField(cl.environment)
    push({
      id: `asset:cluster:${cl.asset_id}`,
      resourceKind: "cluster",
      mentionKind: "plugin",
      name,
      label: `${RESOURCE_KIND_LABELS.cluster} · ${name}`,
      description: description || cl.asset_id,
      sourceLabel: sourceLabelForTargets(targets, currentTarget),
      modelText: `[引用资产:K8s集群] ${parts.join(" | ")}`,
      searchText: `${RESOURCE_KIND_ALIASES.cluster} ${name} ${cl.asset_id} ${clEnv} ${nsNames.join(" ")} ${targets.map(targetRefKey).join(" ")}`.toLowerCase(),
      targets,
      onCurrentTarget,
      ...(clEnv ? { environment: clEnv } : {}),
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
    const skillTargets = mode === "all"
      ? []
      : dedupeTargets((skill.target_bindings ?? []).map((b) => ({ cluster: b.cluster, instance: b.instance })))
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
      targets: skillTargets,
      onCurrentTarget: true,
      skillSlug: skill.slug,
      ...(mode === "all" ? { scopeAllTargets: true } : {}),
    })
  }

  for (const entry of input.knowledgeDocuments ?? []) {
    const rawPath = typeof entry === "string" ? cleanField(entry) : cleanField(entry.path)
    const checked = normalizeKBPathInput(rawPath)
    if (checked.error || !checked.path || !/\.md$/i.test(rawPath)) continue
    const docPath = checked.path
    const docId = typeof entry === "string" ? "" : cleanField(entry.id)
    const title = typeof entry === "string" ? "" : cleanField(entry.title)
    const scopeLabel = typeof entry === "string" ? "当前目标" : formatKBScopeTag(entry)
    const summary = typeof entry === "string" ? "" : cleanField(entry.summary)
    const tags = typeof entry === "string" ? "" : (entry.tags ?? []).join(" ")
    const idSegment = docId ? `ID=${docId} | ` : ""
    const scopeSegment = typeof entry === "string" ? currentKey : (entry.scope === "global" ? "global" : entry.scope === "cluster" ? (entry.cluster || currentTarget.cluster) : `${entry.cluster || currentTarget.cluster}/${entry.instance || currentTarget.instance}`)
    push({
      id: docId ? `kb:${docId}` : `kb:${docPath}`,
      resourceKind: "knowledge",
      mentionKind: "knowledge",
      name: title || docPath,
      label: `${RESOURCE_KIND_LABELS.knowledge} · ${title || docPath}`,
      description: summary ? `${docPath} · ${summary}` : docPath,
      sourceLabel: scopeLabel,
      modelText: `[引用知识库] ${idSegment}文档=${docPath} | 作用域=${scopeSegment} | 读取请使用 mcp_doops_kb_read，不要臆造正文`,
      searchText: `${RESOURCE_KIND_ALIASES.knowledge} ${title} ${docPath} ${tags} ${summary} ${scopeSegment}`.toLowerCase(),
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
  sshMachineIds: string[]
} {
  const byKey = new Map(allTargets.map((t) => [`${t.cluster}/${t.instance}`, t]))
  const onlineMap = new Map<string, Target>()
  const offlineMap = new Map<string, Target>()
  const unboundResources: AgentResourceOption[] = []
  const sshMachineIdSet = new Set<string>()

  for (const res of selectedResources) {
    if (res.scopeAllTargets) continue
    if (res.targets.length === 0) {
      if (res.resourceKind === "machine" && res.machineAssetId) {
        sshMachineIdSet.add(res.machineAssetId)
      } else {
        unboundResources.push(res)
      }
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

  if (onlineMap.size === 0 && sshMachineIdSet.size === 0 && fallbackTarget && fallbackTarget.status !== "offline") {
    onlineMap.set(targetRefKey(fallbackTarget), fallbackTarget)
  }

  return {
    matchedOnline: Array.from(onlineMap.values()),
    matchedOffline: Array.from(offlineMap.values()),
    unboundResources,
    sshMachineIds: Array.from(sshMachineIdSet),
  }
}

export interface PlannedResourceMatch {
  option: AgentResourceOption
  reason: string
}

export interface RecommendedSkillPlan {
  slug: string
  name: string
  reason: string
}

export type DispatchExecutionRoute = "single_target_chat" | "multi_target_run" | "ssh_batch" | "blocked"

export interface AgentDispatchPlan {
  route: DispatchExecutionRoute
  matchedResources: PlannedResourceMatch[]
  recommendedSkills: RecommendedSkillPlan[]
  activeSkillSlugs: string[]
  activeTargets: Target[]
  matchedOffline: Target[]
  unboundResources: AgentResourceOption[]
  sshMachineIds: string[]
  warnings: string[]
}

const INTENT_KIND_SIGNALS: Array<{ kind: AgentResourceKind; pattern: RegExp; label: string }> = [
  { kind: "website", pattern: /网站|站点|域名|证书|tls|ssl|https|安全头|门户|攻击面|web/i, label: "网站" },
  { kind: "cluster", pattern: /集群|k8s|kubernetes|pod|命名空间|namespace|工作负载|deployment|节点/i, label: "集群" },
  { kind: "database", pattern: /数据库|mysql|postgres|postgresql|mongo|redis|sql|慢查询|连通性|库表/i, label: "数据库" },
  { kind: "machine", pattern: /主机|机器|服务器|宿主机|cpu|内存|磁盘|负载|ssh|基线|漏洞|cve/i, label: "机器" },
  { kind: "repository", pattern: /仓库|代码|git|分支|源码|repo/i, label: "代码仓库" },
  { kind: "image", pattern: /镜像|容器|registry|harbor|docker|oci/i, label: "镜像" },
  { kind: "system", pattern: /业务系统|系统|应用/i, label: "业务系统" },
]

function targetSupportsCluster(t: Target): boolean {
  const mode = (t.mode || "").trim().toLowerCase()
  return mode === "" || mode === "cluster" || mode === "k8s" || mode === "kubernetes" || mode === "in-cluster"
}

export function extractCatalogEnvironments(catalog: readonly AgentResourceOption[]): string[] {
  const seen = new Set<string>()
  for (const item of catalog) {
    if (item.environment) seen.add(item.environment)
  }
  return Array.from(seen)
}

export interface IntentSuggestion {
  label: string
  intent: string
}

export function buildIntentSuggestions(catalog: readonly AgentResourceOption[]): IntentSuggestion[] {
  const kinds = new Set(catalog.map((item) => item.resourceKind))
  const out: IntentSuggestion[] = []
  if (kinds.has("website")) {
    out.push({
      label: "排查站点证书与可用性",
      intent: "核查网站的可用性、TLS 证书有效期与安全头风险，列出异常项与处理建议（只读）。",
    })
  }
  if (kinds.has("cluster")) {
    out.push({
      label: "巡检 K8s 集群异常",
      intent: "巡检集群内异常 Pod、节点健康与资源水位，输出需要关注的故障与建议（只读）。",
    })
  }
  if (kinds.has("database")) {
    out.push({
      label: "核查数据库状态",
      intent: "检查数据库连通性与运行状态，列出慢查询或连接异常风险（只读）。",
    })
  }
  if (kinds.has("machine")) {
    out.push({
      label: "巡检主机负载与磁盘",
      intent: "巡检主机 CPU、内存、磁盘水位与基础安全基线，汇总异常节点（只读）。",
    })
  }
  if (kinds.has("system")) {
    out.push({
      label: "排查业务系统全链路",
      intent: "核查业务系统及关联集群、数据库的当前运行状态，定位潜在瓶颈（只读）。",
    })
  }
  if (out.length === 0) {
    out.push({
      label: "当前目标只读体检",
      intent: "对当前目标执行一次只读健康体检，汇总核心服务状态与风险项。",
    })
  }
  return out.slice(0, 4)
}

export function planAgentIntentDispatch(input: {
  intent: string
  catalog: readonly AgentResourceOption[]
  targets: readonly Target[]
  currentTarget: Target
  environmentFilter?: string
  addedResourceIds?: readonly string[]
  removedResourceIds?: readonly string[]
  manualTargetKeys?: readonly string[] | null
  manualSkillSlugs?: readonly string[] | null
}): AgentDispatchPlan {
  const intent = input.intent.trim()
  const lowerIntent = intent.toLowerCase()
  const envFilter = (input.environmentFilter || "").trim()
  const removedSet = new Set(input.removedResourceIds ?? [])
  const addedSet = new Set(input.addedResourceIds ?? [])

  const assets = input.catalog.filter((item) => item.resourceKind !== "skill" && item.resourceKind !== "credential")
  const skillsBySlug = new Map<string, AgentResourceOption>()
  for (const item of input.catalog) {
    if (item.resourceKind === "skill" && item.skillSlug) {
      skillsBySlug.set(item.skillSlug, item)
    }
  }
  const byId = new Map(input.catalog.map((item) => [item.id, item]))

  const matchedMap = new Map<string, PlannedResourceMatch>()
  const matchedKinds = new Set<AgentResourceKind>()
  for (const sig of INTENT_KIND_SIGNALS) {
    if (intent && sig.pattern.test(intent)) matchedKinds.add(sig.kind)
  }

  // 1. Direct name / environment / keyword matching from user intent or environment filter.
  if (intent || envFilter) {
    const scored: Array<{ item: AgentResourceOption; score: number; reason: string }> = []
    for (const item of assets) {
      if (removedSet.has(item.id)) continue
      if (envFilter && item.environment !== envFilter) continue

      let score = 0
      let reason = ""
      const lowerName = item.name.toLowerCase()
      if (lowerIntent && lowerName.length >= 2 && lowerIntent.includes(lowerName)) {
        score += 100
        reason = "名称命中"
      } else if (lowerIntent && item.environment && lowerIntent.includes(item.environment.toLowerCase())) {
        score += 70
        reason = `环境命中：${item.environment}`
      } else if (envFilter && item.environment === envFilter) {
        score += 60
        reason = `环境筛选：${envFilter}`
      }

      if (matchedKinds.has(item.resourceKind)) {
        score += 40
        if (!reason) reason = `类型命中：${resourceKindLabel(item.resourceKind)}`
      }

      if (score > 0) {
        if (item.onCurrentTarget) score += 10
        scored.push({ item, score, reason })
      }
    }
    scored.sort((a, b) => b.score - a.score)
    for (const hit of scored.slice(0, 12)) {
      matchedMap.set(hit.item.id, { option: hit.item, reason: hit.reason })
    }
  }

  // 2. Apply explicit manual additions (including credentials or specific assets).
  for (const id of addedSet) {
    if (removedSet.has(id)) continue
    const item = byId.get(id)
    if (!item || item.resourceKind === "skill") continue
    if (!matchedMap.has(id)) {
      matchedMap.set(id, { option: item, reason: "已手动补充" })
    }
  }

  // 3. Expand matched business systems to surface their related clusters / databases.
  const matchedSystems = Array.from(matchedMap.values())
    .map((m) => m.option)
    .filter((o) => o.resourceKind === "system")
  if (matchedSystems.length > 0) {
    const systemIds = new Set(matchedSystems.map((s) => s.id.replace(/^asset:system:/, "")))
    const systemTargetKeys = new Set(matchedSystems.flatMap((s) => s.targets.map(targetRefKey)))
    const systemDbNames = new Set(matchedSystems.flatMap((s) => (s.relatedDatabases ?? []).map((d) => d.toLowerCase())))
    for (const item of assets) {
      if (removedSet.has(item.id) || matchedMap.has(item.id)) continue
      if (item.resourceKind === "website" && item.systemId && systemIds.has(item.systemId)) {
        matchedMap.set(item.id, { option: item, reason: "业务系统关联网站" })
      } else if (item.resourceKind === "cluster" && item.targets.some((t) => systemTargetKeys.has(targetRefKey(t)))) {
        matchedMap.set(item.id, { option: item, reason: "业务系统关联集群" })
      } else if (
        item.resourceKind === "database" &&
        (systemDbNames.has(item.name.toLowerCase()) ||
          Array.from(systemDbNames).some((db) => item.searchText.includes(db)))
      ) {
        matchedMap.set(item.id, { option: item, reason: "业务系统关联数据库" })
      }
    }
  }

  const matchedResources = Array.from(matchedMap.values())
  const selectedKinds = new Set(matchedResources.map((m) => m.option.resourceKind))

  // 4. Recommend enabled skills dynamically by skill metadata (zero hardcoded builtin slugs).
  // Never auto-select mutating / remediation / cleanup skills unless the user intent
  // explicitly asks for remediation or cleanup actions.
  const HIGH_RISK_REMEDIATION_SKILL_RE = /remediat|应急止血|止血|清理|查杀|清除|挖矿|入侵处置|封禁|强制下线|销毁|删除/i
  const EXPLICIT_REMEDIATION_INTENT_RE = /清理|止血|查杀|清除|挖矿|应急处置|封禁|修复|回滚|重启|下线/i
  const MAIL_DNS_GOVERNANCE_SKILL_RE = /邮件|mail|smtp|imap|dmarc|dkim|dns/i
  const EXPLICIT_MAIL_DNS_INTENT_RE = /邮件|邮箱|mail|smtp|imap|dmarc|dkim|dns|域名解析/i
  const allowRemediationSkill = EXPLICIT_REMEDIATION_INTENT_RE.test(intent)
  const allowMailDnsSkill = EXPLICIT_MAIL_DNS_INTENT_RE.test(intent)

  const allEnabledSkills = Array.from(skillsBySlug.values())
  const recommendedSkills: RecommendedSkillPlan[] = []
  const addMatchingSkills = (matcher: RegExp, reason: string, exclude?: RegExp) => {
    for (const skill of allEnabledSkills) {
      const slug = skill.skillSlug
      if (!slug || recommendedSkills.some((s) => s.slug === slug)) continue
      if (!allowRemediationSkill && HIGH_RISK_REMEDIATION_SKILL_RE.test(`${slug} ${skill.name} ${skill.searchText}`)) {
        continue
      }
      if (exclude && exclude.test(skill.searchText)) continue
      if (matcher.test(skill.searchText)) {
        recommendedSkills.push({ slug, name: skill.name, reason })
      }
    }
  }

  if (selectedKinds.has("website") || matchedKinds.has("website")) {
    addMatchingSkills(/app-web|网站|站点|证书|tls|http/i, "匹配网站可用性与 TLS 证书核查", /attack|攻击面/i)
    if (/安全|攻击面|敏感|风险|漏洞|安全头|暴露/i.test(intent)) {
      addMatchingSkills(/attack|surface|攻击面|安全头|暴露/i, "匹配对外暴露面与安全头扫描")
    }
  }
  if (selectedKinds.has("cluster") || matchedKinds.has("cluster")) {
    addMatchingSkills(
      /k8s|kubernetes|集群|pod/i,
      "匹配 Kubernetes 集群与工作负载巡检",
      allowMailDnsSkill ? undefined : MAIL_DNS_GOVERNANCE_SKILL_RE,
    )
  }
  if (selectedKinds.has("database") || matchedKinds.has("database")) {
    addMatchingSkills(/database|数据库|mysql|postgres|mongodb|redis|sql|dosql/i, "匹配数据库连通性与运行状态巡检")
  }
  if (selectedKinds.has("machine") || matchedKinds.has("machine")) {
    addMatchingSkills(/主机|宿主机|host/i, "匹配宿主机资源水位与基础体检", /security|vuln|安全|漏洞/i)
    if (/安全|基线|入侵|权限/i.test(intent)) {
      addMatchingSkills(/security|安全基线|基线/i, "匹配主机安全基线检查")
    }
    if (/漏洞|cve|软件包|补丁/i.test(intent)) {
      addMatchingSkills(/vuln|漏洞|cve|软件包/i, "匹配系统软件包漏洞核查")
    }
  }

  const activeSkillSlugs = input.manualSkillSlugs !== undefined && input.manualSkillSlugs !== null
    ? input.manualSkillSlugs.filter((slug) => skillsBySlug.has(slug))
    : recommendedSkills.map((s) => s.slug)

  // 5. Resolve online targets, offline warnings, and unbound SSH machines.
  const resolved = resolveDispatchTargets(
    [
      ...matchedResources.map((m) => m.option),
      ...activeSkillSlugs.flatMap((slug) => {
        const s = skillsBySlug.get(slug)
        return s ? [s] : []
      }),
    ],
    input.targets,
    input.currentTarget,
  )

  const onlineTargets = input.targets.filter((t) => t.status !== "offline")
  const activeTargets = input.manualTargetKeys !== undefined && input.manualTargetKeys !== null
    ? onlineTargets.filter((t) => input.manualTargetKeys!.includes(t.key))
    : resolved.matchedOnline

  // 6. Compute Agent-mode warnings (cross-target credentials, host-only vs k8s skill).
  const warnings: string[] = []
  const currentKey = targetRefKey(input.currentTarget)
  const hasCredential = matchedResources.some((m) => m.option.resourceKind === "credential")
  if (hasCredential && activeTargets.some((t) => t.key !== currentKey)) {
    warnings.push(`所选凭据仅绑定当前目标 ${currentKey}，不会跨目标传递至其他 Agent。`)
  }
  const requiresClusterControlPlane =
    selectedKinds.has("cluster") || activeSkillSlugs.some((slug) => /k8s|kubernetes|cluster/i.test(slug))
  if (requiresClusterControlPlane) {
    const nonClusterTargets = activeTargets.filter((t) => !targetSupportsCluster(t))
    if (nonClusterTargets.length > 0) {
      warnings.push(
        `目标 ${nonClusterTargets.map((t) => `${t.cluster}/${t.instance}`).join("、")} 为主机模式 Agent，不含 K8s 集群控制面。`,
      )
    }
  }

  // 7. Decide canonical execution route.
  let route: DispatchExecutionRoute = "blocked"
  if (resolved.sshMachineIds.length > 0 && activeTargets.length === 0) {
    route = "ssh_batch"
  } else if (activeTargets.length > 1 || (activeTargets.length >= 1 && resolved.sshMachineIds.length > 0)) {
    route = "multi_target_run"
  } else if (activeTargets.length === 1) {
    route = "single_target_chat"
  }

  return {
    route,
    matchedResources,
    recommendedSkills,
    activeSkillSlugs,
    activeTargets,
    matchedOffline: resolved.matchedOffline,
    unboundResources: resolved.unboundResources,
    sshMachineIds: resolved.sshMachineIds,
    warnings,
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

async function listKnowledgeDocumentMentions(
  target: Target,
  signal?: AbortSignal,
): Promise<KnowledgeDocumentMentionInput[]> {
  const listed = await listKnowledgeDocs(
    {
      cluster: target.cluster,
      instance: target.instance,
      status: "active",
      limit: 100,
    },
    signal,
  )
  return listed.documents ?? []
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
    imgRes,
    machinesRes,
    systemsRes,
    clustersRes,
    manifestRes,
    credsRes,
    skillsRes,
    knowledgeRes,
  ] = await Promise.allSettled([
    assetGet<{ records?: ResourceCatalogRecordLike[] }>("catalog", new URLSearchParams({ kind: "repository" }), signal),
    assetGet<{ records?: ResourceCatalogRecordLike[] }>("catalog", new URLSearchParams({ kind: "database" }), signal),
    assetGet<{ records?: ResourceCatalogRecordLike[] }>("catalog", new URLSearchParams({ kind: "image" }), signal),
    assetGet<{ machines?: MachineAssetLike[] }>("machines", undefined, signal),
    assetGet<{ systems?: BusinessSystemLike[] }>("systems", undefined, signal),
    assetGet<{ clusters?: ClusterAssetLike[] }>("clusters", undefined, signal),
    assetGet<TargetManifestResponse>("target-manifest", manifestQuery, signal),
    listCredentials(session, target, "target"),
    fetchPlatformSkills(session, {}, signal),
    listKnowledgeDocumentMentions(target, signal),
  ])

  const catalog: ResourceCatalogRecordLike[] = []
  for (const r of [repoRes, dbRes, imgRes]) {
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
