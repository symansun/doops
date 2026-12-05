import { assetRequest } from "./assets.ts"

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
  return assetRequest<ImageLedgerResponse>("images", undefined, undefined, signal)
}

export async function fetchImageRepositoryDetail(repoId: string, signal?: AbortSignal): Promise<ImageRepositoryRecord> {
  const res = await assetRequest<{ repository: ImageRepositoryRecord }>("images", undefined, new URLSearchParams({ repo_id: repoId }), signal)
  return res.repository
}

export async function mutateImageLedger<T = Record<string, unknown>>(body: Record<string, unknown>): Promise<T> {
  return assetRequest<T>("images", body)
}
