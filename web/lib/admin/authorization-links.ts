import type { Target } from "../core/client.ts"
import type { CredentialType } from "../credentials/credentials.ts"
import {
  resolvePluginAccess,
  type CapabilityAccess,
  type SkillPluginManifest,
} from "../plugins/types.ts"

export interface CapabilityAccessBadge {
  access: CapabilityAccess
  label: string
  variant: "warning" | "outline"
  title: string
}

export interface PluginCredentialRequirement {
  key: string
  label: string
  use?: string
  required?: boolean
}

export interface AdminGrantFilterContext {
  userId?: string
  cluster?: string
  instance?: string
  autoOpenCreate?: boolean
  nonce?: number
}

export function describeCapabilityAccess(
  source: {
    access?: CapabilityAccess
    category?: string
    scope?: "system" | "custom"
    manifest?: { plugin?: { access?: CapabilityAccess; category?: string } } | null
  } | null | undefined,
): CapabilityAccessBadge {
  const access = resolvePluginAccess(source)
  if (access === "platform_admin") {
    return {
      access,
      label: "仅管理员",
      variant: "warning",
      title: "仅平台管理员可见、可读与执行；可在「平台管理 → 用户」授予管理员角色",
    }
  }
  return {
    access,
    label: "目标成员",
    variant: "outline",
    title: "拥有对应 Agent 目标授权的普通用户与管理员均可使用",
  }
}

export function extractPluginCredentialRequirements(
  source: SkillPluginManifest | string | null | undefined,
): PluginCredentialRequirement[] {
  let manifest: SkillPluginManifest | null = null
  if (typeof source === "string") {
    const trimmed = source.trim()
    if (!trimmed) return []
    try {
      manifest = JSON.parse(trimmed) as SkillPluginManifest
    } catch {
      return []
    }
  } else if (source && typeof source === "object") {
    manifest = source
  }
  if (!manifest?.ui) return []

  const results: PluginCredentialRequirement[] = []
  const seen = new Set<string>()

  for (const input of manifest.ui.inputs ?? []) {
    if (input.type !== "credential_ref") continue
    const dedupeKey = `input:${input.key}`
    if (seen.has(dedupeKey)) continue
    seen.add(dedupeKey)
    results.push({
      key: input.key,
      label: input.label || input.key,
      use: input.credential_use || undefined,
      required: Boolean(input.required),
    })
  }

  for (const action of manifest.ui.actions ?? []) {
    const use = action.credential_use?.trim()
    if (!use) continue
    const dedupeKey = `use:${use}`
    if (seen.has(dedupeKey) || results.some((item) => item.use === use)) continue
    seen.add(dedupeKey)
    results.push({
      key: action.id,
      label: action.label || use,
      use,
      required: false,
    })
  }

  return results
}

export function resolveCredentialFocusTypeForUse(use?: string): CredentialType | undefined {
  switch ((use ?? "").trim()) {
    case "modelProvider":
      return "modelProvider"
    case "imagePull":
      return "registry"
    case "gitCheckout":
      return "gitToken"
    case "helmPull":
      return "helmRepository"
    case "tls":
      return "tls"
    case "database":
    case "opaqueSecret":
      return "opaque"
    default:
      return undefined
  }
}

export function parseTargetKey(raw: string): { cluster: string; instance: string } | null {
  const trimmed = (raw ?? "").trim()
  const idx = trimmed.indexOf("/")
  if (idx <= 0 || idx === trimmed.length - 1) return null
  const cluster = trimmed.slice(0, idx).trim()
  const instance = trimmed.slice(idx + 1).trim()
  if (!cluster || !instance || cluster === "*" || instance === "*") return null
  return { cluster, instance }
}

export function resolveBindableTargets(
  targets: readonly Target[] | undefined,
  currentTarget?: Target,
): Target[] {
  const map = new Map<string, Target>()
  for (const item of targets ?? []) {
    if (item?.key) map.set(item.key, item)
  }
  if (currentTarget?.key && !map.has(currentTarget.key)) {
    map.set(currentTarget.key, currentTarget)
  }
  return Array.from(map.values()).sort((a, b) => {
    const aOnline = a.status !== "offline" ? 0 : 1
    const bOnline = b.status !== "offline" ? 0 : 1
    if (aOnline !== bOnline) return aOnline - bOnline
    return a.key.localeCompare(b.key)
  })
}

export function matchesGrantFilter(
  grant: { user_id: string; cluster: string; instance: string },
  filter: { userId?: string; cluster?: string; instance?: string },
): boolean {
  if (filter.userId && grant.user_id !== filter.userId) return false
  if (filter.cluster && grant.cluster !== filter.cluster && grant.cluster !== "*") return false
  if (filter.instance && grant.instance !== filter.instance && grant.instance !== "*") return false
  return true
}

export function canJumpToTargetResources(grant: { cluster: string; instance: string }): boolean {
  return Boolean(
    grant.cluster &&
      grant.instance &&
      grant.cluster !== "*" &&
      grant.instance !== "*",
  )
}
