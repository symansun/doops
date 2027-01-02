import { ApiClientError, apiRequest } from "../core/api-client.ts"
import { setDemoRuntimeActive } from "../demo/world.ts"
import type { Target } from "../core/gateway.ts"

export type AssetEndpoint = "catalog" | "images" | "cluster-profiles" | "workspace" | "machines" | "clusters" | "node-links" | "dashboard" | "systems" | "topology" | "coverage" | "monitor" | "target-manifest"
export type AssetMutationEndpoint = Extract<AssetEndpoint, "catalog" | "workspace" | "machines" | "systems">

export interface ManifestResource {
  ref: string
  kind: string
  name: string
  state: "verified" | "discovered" | "unverified" | "lost" | "conflict"
  source: string[]
  observed_at?: string
  reason?: string
  can_register?: boolean
  credential_type?: string
  uses?: string[]
  attributes?: Record<string, string>
}

export interface TargetManifestResponse {
  manifest?: {
    target: Pick<Target, "cluster" | "instance" | "mode" | "kubernetes_available">
    revision: number
    digest: string
    generated_at: string
    resources: ManifestResource[]
    counts?: Record<string, number>
    truncated?: boolean
  } | null
  last_observed_at?: string
  applied_revision?: number
  online: boolean
  supported: boolean
}

export class AssetRequestError extends Error {
  readonly status: number
  constructor(message: string, status: number) {
    super(message)
    this.name = "AssetRequestError"
    this.status = status
  }
}

let demoAssetsActive = false

export function setDemoAssetsActive(active: boolean) {
  demoAssetsActive = active
  setDemoRuntimeActive(active)
}

export function isDemoAssetsActive(): boolean {
  return demoAssetsActive
}

async function sendAssetRequest<T>(
  kind: AssetEndpoint,
  body?: Record<string, unknown>,
  query?: URLSearchParams,
  signal?: AbortSignal,
): Promise<T> {
  if (demoAssetsActive) {
    const { demoAssetRequest } = await import("../demo/assets.ts")
    return (await demoAssetRequest(kind, body, query)) as T
  }
  try {
    return await apiRequest<T>(`/api/assets/${kind}${query?.size ? `?${query}` : ""}`, {
      method: body ? "POST" : "GET",
      body,
      signal,
      fallbackError: "读取资产失败",
    })
  } catch (err) {
    if (err instanceof ApiClientError) {
      throw new AssetRequestError(err.message, err.status)
    }
    throw err
  }
}

export async function assetGet<T>(kind: AssetEndpoint, query?: URLSearchParams, signal?: AbortSignal): Promise<T> {
  return sendAssetRequest<T>(kind, undefined, query, signal)
}

export async function assetPost<T>(
  kind: AssetEndpoint,
  body: Record<string, unknown>,
  query?: URLSearchParams,
  signal?: AbortSignal,
): Promise<T> {
  return sendAssetRequest<T>(kind, body, query, signal)
}

export interface MachineSSHCredentialRef {
  credential_id?: string
  credential_name?: string
  credential_state?: string
  username?: string
  ssh_port?: number
}

export interface MachineAssetRecord {
  asset_id: string
  name: string
  kind: "physical" | "vm"
  address?: string
  os?: string
  environment?: string
  owner?: string
  notes?: string
  active?: boolean
  cpu_count?: number | null
  memory_gib?: number | null
  disk_gib?: number | null
  cluster?: string
  instance?: string
  target_status?: string
  tags?: string[]
  ssh_credential?: MachineSSHCredentialRef | null
  created_at?: string
  updated_at?: string
}

export interface BusinessDeploymentRecord {
  cluster: string
  instance: string
  namespace: string
  application: string
  database: string
  verified_at: string
}

export interface BusinessWebsiteRecord {
  name: string
  environment?: string
  scheme: "https" | "http" | string
  domain: string
  path: string
  cluster?: string
  instance?: string
  tags?: string[]
}

export interface BusinessSystemRecord {
  asset_id: string
  name: string
  owner: string
  active: boolean
  revision: number
  deployments: BusinessDeploymentRecord[]
  websites?: BusinessWebsiteRecord[]
}

export interface ClusterNamespaceRecord {
  name: string
  verified_at?: string
  scope: "list_pods" | "list_namespaces"
}

export interface ClusterAssetRecord {
  asset_id: string
  name: string
  cluster: string
  instance: string
  environment?: string
  owner?: string
  sources?: { cluster: string; instance: string; online?: boolean }[]
  namespaces: ClusterNamespaceRecord[]
}

export async function fetchMachines(signal?: AbortSignal): Promise<MachineAssetRecord[]> {
  const res = await assetGet<{ machines?: MachineAssetRecord[] }>("machines", undefined, signal)
  return Array.isArray(res.machines) ? res.machines : []
}

export async function fetchSystems(signal?: AbortSignal): Promise<BusinessSystemRecord[]> {
  const res = await assetGet<{ systems?: BusinessSystemRecord[] }>("systems", undefined, signal)
  return Array.isArray(res.systems) ? res.systems : []
}

export async function fetchClusters(signal?: AbortSignal): Promise<ClusterAssetRecord[]> {
  const res = await assetGet<{ clusters?: ClusterAssetRecord[] }>("clusters", undefined, signal)
  return Array.isArray(res.clusters) ? res.clusters : []
}

export function isPublicWebsiteEnv(env?: string): boolean {
  const s = (env || "").trim().toLowerCase()
  if (!s) return false
  if (s.includes("仅内网") || s.includes("仅校内") || s.includes("外网拒绝")) return false
  return s === "public" || s.includes("对外公开") || s.includes("外网") || s.includes("公网") || s.includes("互联网")
}

export function isClosedWebsiteEnv(env?: string): boolean {
  const s = (env || "").trim().toLowerCase()
  return s.includes("已关闭") || s.includes("已停用") || s === "closed" || s === "disabled"
}
