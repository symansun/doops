import { apiGet, apiPost } from "../core/api-client.ts"
import type { Target } from "../core/client.ts"

type Scope = Pick<Target, "cluster" | "instance">
export type DeliveryEvidence = { auditId: number; version: string }
export type WebsiteLaunch = Scope & { domain: string; evidence?: DeliveryEvidence }
export type Origin = { originId: string; businessSystemRef: string; name: string; domain?: string; targetRef: string }
export type Pairing = { enabled: boolean; origins: Origin[] }
export const originLabels = {
  unregistered: "尚未交付",
  ready: "源站已交付，待审核",
  withdrawn: "已撤回候选",
  expired: "核验已过期",
  pending_sync: "待网关同步",
  published: "已发布，待业务验收",
  verified: "业务验收通过",
  disabled: "已停用",
}
export type Receipt = {
  originId: string
  revision: number
  rolledBack?: boolean
  updatedAt?: string
  state: keyof typeof originLabels
  sites: {
    slug: string; revision: number; state: keyof typeof originLabels; gatewaysApplied?: number; gatewaysTotal?: number
    activeVersion?: string; activeService?: string; activeNamespace?: string; activeUID?: string; activeExpiresAt?: string
  }[]
}

export const requestLabels = { pending: "待领取", claimed: "已领取", delivered: "已交付", rejected: "已拒绝" }
export type Deployment = {
  id: string
  targetRef: string
  businessSystemRef: string
  version: string
  rollbackVersion: string
  state: keyof typeof requestLabels
  originId?: string
  updatedAt: string
}
export type Delivery = {
  action: "deliver"
  revision: number
  source: { scheme: string; port: number } & (
    | { type: "kubernetes"; namespace: string; service: string; uid: string }
    | { type: "host" | "static"; host: string; hostHeader?: string; entryPath?: string }
  )
  evidenceRef: string
  reviewed: boolean
  version?: string
  rollbackVersion?: string
  requestId?: string
}
export type Mutation = Delivery | { action: "withdraw"; revision: number } | { action: "claim" | "reject"; requestId: string }

const endpoint = "/api/plugins/doapp"

export async function getPairing({ cluster, instance }: Scope, signal: AbortSignal) {
  const result = await apiGet<Pairing>(`${endpoint}?${new URLSearchParams({ cluster, instance })}`, { signal })
  if (typeof result.enabled !== "boolean" || !Array.isArray(result.origins)) throw new Error("DoApp 配对响应无效")
  return result
}

export function matchDomain(origins: Origin[], domain: string) {
  const value = domain.trim().toLowerCase().replace(/\.$/, "")
  return value ? origins.find((origin) => origin.domain?.toLowerCase() === value) : undefined
}

export function matchingDeliveryEvidence(launch: WebsiteLaunch | undefined, target: Scope, origins: Origin[], selected?: Origin) {
  if (!launch?.evidence || !selected || launch.cluster !== target.cluster || launch.instance !== target.instance) return
  if (!Number.isSafeInteger(launch.evidence.auditId) || launch.evidence.auditId <= 0) return
  const matches = origins.filter((origin) => matchDomain([origin], launch.domain))
  if (matches.length === 1 && matches[0].originId === selected.originId) return launch.evidence
}

function validReceipt(receipt: Receipt, originId: string) {
  return receipt.originId === originId && Number.isSafeInteger(receipt.revision) && receipt.revision >= 0 &&
    (receipt.rolledBack === undefined || typeof receipt.rolledBack === "boolean") &&
    Object.hasOwn(originLabels, receipt.state) && Array.isArray(receipt.sites) &&
    receipt.sites.every((site) => {
      const applied = site?.gatewaysApplied ?? 0
      const total = site?.gatewaysTotal ?? 0
      return site?.slug && Object.hasOwn(originLabels, site.state) &&
        Number.isSafeInteger(applied) && Number.isSafeInteger(total) && applied >= 0 && applied <= total
    })
}

export async function readStatus({ cluster, instance }: Scope, originId: string, signal: AbortSignal) {
  const result = await apiPost<Receipt>(endpoint, { cluster, instance, originId, action: "status" }, { signal })
  if (!validReceipt(result, originId)) throw new Error("无法核对 DoApp 源站回执")
  return result
}

export async function readRequests({ cluster, instance }: Scope, origin: Origin, signal: AbortSignal) {
  const { requests } = await apiPost<{ requests: Deployment[] }>(endpoint, { cluster, instance, originId: origin.originId, action: "requests" }, { signal })
  if (!Array.isArray(requests) || requests.some((item) =>
    item.targetRef !== origin.targetRef || item.businessSystemRef !== origin.businessSystemRef || !Object.hasOwn(requestLabels, item.state),
  )) throw new Error("部署申请与当前目标或业务系统不符")
  return requests.filter((item) => !item.originId || item.originId === origin.originId)
}

export async function submitAction({ cluster, instance }: Scope, originId: string, change: Mutation) {
  const body = { cluster, instance, originId, ...change }
  if (change.action === "deliver" || change.action === "withdraw") {
    const result = await apiPost<Receipt>(endpoint, body)
    if (validReceipt(result, originId) && result.revision === change.revision &&
      (change.action === "withdraw" ? result.state === "withdrawn" : result.state !== "withdrawn")) return
  } else {
    const result = await apiPost<Deployment>(endpoint, body)
    if (result.id === change.requestId && result.state === (change.action === "claim" ? "claimed" : "rejected")) return
  }
  throw new Error("回执未匹配本次操作，请刷新核对，勿重复提交")
}
