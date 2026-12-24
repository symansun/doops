import { assetGet, assetPost } from "./assets.ts"

export interface ImageRegistryRecord {
  id: string
  cluster: string
  instance: string
  registry: string
  name: string
  endpoint_url: string
  provider: "harbor" | "oci" | "runtime" | string
  harbor_version: string
  credential_name: string
  tls_insecure: boolean
  auto_discovered: boolean
  enabled: boolean
  scan_status: string
  last_scanned_at: string
  last_scan_run_id: string
  last_scan_error: string
  project_count: number
  repository_count: number
  tag_count: number
  created_by: string
  created_at: string
  updated_at: string
  revision: number
}

export interface ImageTagEntry {
  name: string
  digest?: string
  size_bytes?: number
  pushed_at?: string
  pulled_at?: string
  arch?: string
  os?: string
  vuln_critical?: number
  vuln_high?: number
  vuln_medium?: number
  vuln_low?: number
  scan_status?: string
}

export interface ImageWorkloadRef {
  namespace: string
  kind: string
  name: string
  tag: string
}

export interface ImageRepositoryRecord {
  id: string
  cluster: string
  instance: string
  registry_id?: string
  registry: string
  project: string
  repository: string
  image_name: string
  project_public: boolean
  source_kind: "harbor" | "runtime" | "manual" | string
  latest_tag: string
  latest_digest: string
  latest_pushed_at: string
  tag_count: number
  artifact_count: number
  pull_count: number
  total_size_bytes: number
  running_count: number
  vuln_critical: number
  vuln_high: number
  vuln_medium: number
  vuln_low: number
  vuln_status: string
  tags?: ImageTagEntry[]
  workloads?: ImageWorkloadRef[]
  first_seen_at: string
  last_seen_at: string
  last_scan_run_id?: string
  stale: boolean
  updated_at: string
}

export interface ImageProjectSummary {
  cluster: string
  instance: string
  registry: string
  project: string
  public: boolean
  source_kind: string
  repository_count: number
  tag_count: number
  running_count: number
  vuln_critical: number
  vuln_high: number
  latest_pushed_at: string
}

export interface ImageLedgerSummary {
  registries_total: number
  projects_total: number
  repositories_total: number
  tags_total: number
  running_repos_total: number
  vuln_critical_total: number
  vuln_high_total: number
  stale_repos_total: number
  total_size_bytes: number
}

export interface ImageScanSchedule {
  id: string
  name: string
  enabled: boolean
  scope_mode: string
  targets?: { cluster: string; instance: string }[]
  skills?: string[]
  interval_seconds: number
  next_run_at_ms?: number
  last_run_at_ms?: number
  last_run_status?: string
  last_run_summary?: string
}

export interface ImageLedgerResponse {
  registries: ImageRegistryRecord[]
  projects: ImageProjectSummary[]
  repositories: ImageRepositoryRecord[]
  summary: ImageLedgerSummary
  schedules: ImageScanSchedule[]
}

export interface ImageRegistryDraft {
  id: string
  cluster: string
  instance: string
  registry: string
  name: string
  endpoint_url: string
  provider: "harbor" | "oci"
  credential_name: string
  tls_insecure: boolean
  enabled: boolean
  expected_revision: number
}

export interface ImageLedgerFilterState {
  targetKey: string
  registry: string
  projectKey: string
  sourceKind: string
  onlyRunning: boolean
  onlyVulnerable: boolean
  query: string
}

const REGISTRY_HOST_PATTERN = /^[a-z0-9][a-z0-9._-]{0,240}(?::[0-9]{1,5})?$/i
const CREDENTIAL_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/

export function imageProjectKey(p: Pick<ImageProjectSummary, "cluster" | "instance" | "registry" | "project">): string {
  return `${p.cluster}/${p.instance}|${p.registry}|${p.project}`
}

export function canonicalImageProjectKey(p: Pick<ImageProjectSummary, "registry" | "project">): string {
  return `${p.registry.trim().toLowerCase()}|${p.project}`
}

export function canonicalImageRepoKey(r: Pick<ImageRepositoryRecord, "registry" | "project" | "repository" | "image_name">): string {
  const repoPath = r.repository || (r.project ? `${r.project}/${r.image_name}` : r.image_name)
  return `${r.registry.trim().toLowerCase()}|${repoPath}`
}

export interface ImageSourceRef {
  repoId: string
  cluster: string
  instance: string
  targetKey: string
  source_kind: string
  latest_pushed_at: string
  vuln_status: string
  vuln_critical: number
  vuln_high: number
  running_count: number
  tag_count: number
  registry_id?: string
}

export interface AggregatedImageProject extends ImageProjectSummary {
  canonicalKey: string
  sources: { cluster: string; instance: string; targetKey: string }[]
}

export interface AggregatedImageRepository extends ImageRepositoryRecord {
  canonicalKey: string
  sources: ImageSourceRef[]
  scanned_by?: string
}

function parseTimestampMs(raw?: string): number {
  if (!raw) return 0
  const ms = Date.parse(raw)
  return Number.isFinite(ms) ? ms : 0
}

export function aggregateImageProjects(
  projects: readonly ImageProjectSummary[],
  repositories?: readonly ImageRepositoryRecord[],
): AggregatedImageProject[] {
  const repoCountByProject = new Map<string, Set<string>>()
  if (repositories) {
    for (const r of repositories) {
      const pk = canonicalImageProjectKey(r)
      let set = repoCountByProject.get(pk)
      if (!set) {
        set = new Set<string>()
        repoCountByProject.set(pk, set)
      }
      set.add(canonicalImageRepoKey(r))
    }
  }

  const byKey = new Map<string, AggregatedImageProject>()
  const sourceSetByKey = new Map<string, Set<string>>()
  const runningByTarget = new Map<string, Map<string, number>>()

  for (const p of projects) {
    const key = canonicalImageProjectKey(p)
    const targetKey = `${p.cluster}/${p.instance}`
    let existing = byKey.get(key)
    if (!existing) {
      existing = {
        ...p,
        registry: p.registry.trim().toLowerCase(),
        canonicalKey: key,
        sources: [{ cluster: p.cluster, instance: p.instance, targetKey }],
      }
      byKey.set(key, existing)
      sourceSetByKey.set(key, new Set([targetKey]))
      runningByTarget.set(key, new Map([[targetKey, p.running_count]]))
      continue
    }

    const srcSet = sourceSetByKey.get(key)!
    if (!srcSet.has(targetKey)) {
      srcSet.add(targetKey)
      existing.sources.push({ cluster: p.cluster, instance: p.instance, targetKey })
    }
    const rMap = runningByTarget.get(key)!
    rMap.set(targetKey, Math.max(rMap.get(targetKey) ?? 0, p.running_count))
    existing.running_count = [...rMap.values()].reduce((acc, n) => acc + n, 0)
    existing.public = existing.public && p.public
    if (p.source_kind === "harbor") existing.source_kind = "harbor"
    existing.tag_count = Math.max(existing.tag_count, p.tag_count)
    existing.repository_count = Math.max(existing.repository_count, p.repository_count)
    if (parseTimestampMs(p.latest_pushed_at) > parseTimestampMs(existing.latest_pushed_at)) {
      existing.latest_pushed_at = p.latest_pushed_at
    }
    existing.vuln_critical = Math.max(existing.vuln_critical, p.vuln_critical)
    existing.vuln_high = Math.max(existing.vuln_high, p.vuln_high)
  }

  for (const [key, proj] of byKey) {
    const uniqueRepos = repoCountByProject.get(key)
    if (uniqueRepos && uniqueRepos.size > 0) {
      proj.repository_count = uniqueRepos.size
    }
  }

  return [...byKey.values()]
}

export function aggregateImageRepositories(
  repositories: readonly ImageRepositoryRecord[],
): AggregatedImageRepository[] {
  const byKey = new Map<string, AggregatedImageRepository>()
  const workloadDedupByKey = new Map<string, Set<string>>()
  const runningByTarget = new Map<string, Map<string, number>>()

  for (const r of repositories) {
    const canonicalKey = canonicalImageRepoKey(r)
    const targetKey = `${r.cluster}/${r.instance}`
    const sourceEntry: ImageSourceRef = {
      repoId: r.id,
      cluster: r.cluster,
      instance: r.instance,
      targetKey,
      source_kind: r.source_kind,
      latest_pushed_at: r.latest_pushed_at,
      vuln_status: r.vuln_status,
      vuln_critical: r.vuln_critical,
      vuln_high: r.vuln_high,
      running_count: r.running_count,
      tag_count: r.tag_count,
      registry_id: r.registry_id,
    }

    let existing = byKey.get(canonicalKey)
    if (!existing) {
      const wkSet = new Set<string>()
      for (const wk of r.workloads ?? []) {
        wkSet.add(`${targetKey}|${wk.namespace}/${wk.kind}/${wk.name}:${wk.tag}`)
      }
      workloadDedupByKey.set(canonicalKey, wkSet)
      runningByTarget.set(canonicalKey, new Map([[targetKey, r.running_count]]))
      existing = {
        ...r,
        registry: r.registry.trim().toLowerCase(),
        canonicalKey,
        sources: [sourceEntry],
        scanned_by: r.vuln_status === "scanned" ? targetKey : undefined,
      }
      byKey.set(canonicalKey, existing)
      continue
    }

    existing.sources.push(sourceEntry)
    existing.project_public = existing.project_public && r.project_public
    if (r.source_kind === "harbor") existing.source_kind = "harbor"
    existing.stale = existing.stale && r.stale

    // Prefer newest pushed metadata (or higher tag_count when timestamps tie)
    const curMs = parseTimestampMs(existing.latest_pushed_at)
    const nextMs = parseTimestampMs(r.latest_pushed_at)
    if (nextMs > curMs || (nextMs === curMs && r.tag_count > existing.tag_count)) {
      existing.id = r.id
      existing.cluster = r.cluster
      existing.instance = r.instance
      existing.latest_tag = r.latest_tag
      existing.latest_digest = r.latest_digest
      existing.latest_pushed_at = r.latest_pushed_at
      existing.tag_count = r.tag_count
      existing.artifact_count = Math.max(existing.artifact_count, r.artifact_count)
    }

    // Deduplicate running counts across Agents cleanly
    const wkSet = workloadDedupByKey.get(canonicalKey)!
    if (Array.isArray(r.workloads) && r.workloads.length > 0) {
      for (const wk of r.workloads) {
        wkSet.add(`${targetKey}|${wk.namespace}/${wk.kind}/${wk.name}:${wk.tag}`)
      }
    }
    const rMap = runningByTarget.get(canonicalKey)!
    rMap.set(targetKey, Math.max(rMap.get(targetKey) ?? 0, r.running_count))
    existing.running_count = wkSet.size > 0
      ? wkSet.size
      : [...rMap.values()].reduce((acc, n) => acc + n, 0)

    // Keep the most recent scanned vulnerability result, never let unscanned overwrite scanned
    if (r.vuln_status === "scanned") {
      const existingScanned = existing.vuln_status === "scanned"
      const curUpdated = parseTimestampMs(existing.updated_at || existing.last_seen_at)
      const nextUpdated = parseTimestampMs(r.updated_at || r.last_seen_at)
      if (!existingScanned || nextUpdated >= curUpdated) {
        existing.vuln_status = "scanned"
        existing.vuln_critical = r.vuln_critical
        existing.vuln_high = r.vuln_high
        existing.vuln_medium = r.vuln_medium
        existing.vuln_low = r.vuln_low
        existing.scanned_by = targetKey
      }
    }
  }

  return [...byKey.values()]
}

export function formatImageRef(registry: string, repository: string, tag?: string): string {
  const base = `${registry}/${repository}`
  if (!tag) return base
  return tag.startsWith("sha256:") ? `${base}@${tag}` : `${base}:${tag}`
}

export function formatImageBytes(bytes?: number): string {
  if (!bytes || !Number.isFinite(bytes) || bytes <= 0) return "—"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let value = bytes
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx++
  }
  return `${value >= 100 || idx === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[idx]}`
}

export function formatScanInterval(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "—"
  if (seconds % 86400 === 0) return `每 ${seconds / 86400} 天`
  if (seconds % 3600 === 0) return `每 ${seconds / 3600} 小时`
  if (seconds % 60 === 0) return `每 ${seconds / 60} 分钟`
  return `每 ${seconds} 秒`
}

export function shortDigest(digest?: string): string {
  if (!digest) return "—"
  if (digest.startsWith("sha256:") && digest.length > 19) {
    return `${digest.slice(0, 19)}…`
  }
  return digest
}

export function validateImageRegistryDraft(draft: ImageRegistryDraft): string | null {
  if (!draft.cluster.trim() || !draft.instance.trim()) {
    return "请选择归属 Agent 目标"
  }
  const rawRegistry = draft.registry.trim()
  if (!rawRegistry) {
    return "请填写镜像仓库地址（例如 registry.example.com 或 198.51.100.10）"
  }
  if (rawRegistry.includes("@") || rawRegistry.includes("://") || !REGISTRY_HOST_PATTERN.test(rawRegistry)) {
    return "镜像仓库地址格式无效，请只填写主机名或 主机:端口（严禁包含凭据或协议前缀）"
  }
  const ep = draft.endpoint_url.trim()
  if (ep) {
    try {
      const parsed = new URL(ep)
      if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || !parsed.host || parsed.username || parsed.password || parsed.search || parsed.hash) {
        return "API 端点地址必须是干净的 http:// 或 https:// 地址，不能包含用户名、密码或查询参数"
      }
    } catch {
      return "API 端点地址格式无效（示例 http://harbor-core.harbor-system.svc 或 https://registry.example.com）"
    }
  }
  const cred = draft.credential_name.trim()
  if (cred && !CREDENTIAL_NAME_PATTERN.test(cred)) {
    return "凭据引用只能填写 DoOps 托管凭据名称，不能填写明文密码或 Token"
  }
  return null
}

export function filterImageProjects(
  projects: ImageProjectSummary[],
  filter: Pick<ImageLedgerFilterState, "targetKey" | "registry" | "sourceKind" | "onlyRunning" | "onlyVulnerable">,
): ImageProjectSummary[] {
  return projects.filter((p) => {
    if (filter.targetKey && `${p.cluster}/${p.instance}` !== filter.targetKey) return false
    if (filter.registry && p.registry.toLowerCase() !== filter.registry.toLowerCase()) return false
    if (filter.sourceKind && p.source_kind !== filter.sourceKind) return false
    if (filter.onlyRunning && p.running_count <= 0) return false
    if (filter.onlyVulnerable && p.vuln_critical + p.vuln_high <= 0) return false
    return true
  })
}

export function filterImageRepositories(
  repositories: ImageRepositoryRecord[],
  filter: ImageLedgerFilterState,
): ImageRepositoryRecord[] {
  const term = filter.query.trim().toLowerCase()
  return repositories.filter((r) => {
    if (filter.targetKey && `${r.cluster}/${r.instance}` !== filter.targetKey) return false
    if (filter.registry && r.registry.toLowerCase() !== filter.registry.toLowerCase()) return false
    if (filter.projectKey && imageProjectKey(r) !== filter.projectKey) return false
    if (filter.sourceKind && r.source_kind !== filter.sourceKind) return false
    if (filter.onlyRunning && r.running_count <= 0) return false
    if (filter.onlyVulnerable && r.vuln_critical + r.vuln_high <= 0) return false
    if (term) {
      const hay = `${r.registry} ${r.project} ${r.repository} ${r.image_name} ${r.latest_tag} ${r.cluster}/${r.instance}`.toLowerCase()
      if (!hay.includes(term)) return false
    }
    return true
  })
}

export async function fetchImageLedger(signal?: AbortSignal): Promise<ImageLedgerResponse> {
  return assetGet<ImageLedgerResponse>("images", undefined, signal)
}

export async function fetchImageRepositoryDetail(repoId: string, signal?: AbortSignal): Promise<ImageRepositoryRecord> {
  const res = await assetGet<{ repository: ImageRepositoryRecord }>("images", new URLSearchParams({ repo_id: repoId }), signal)
  return res.repository
}

export async function mutateImageLedger<T = Record<string, unknown>>(body: Record<string, unknown>): Promise<T> {
  return assetPost<T>("images", body)
}
