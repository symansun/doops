"use client"

import type {
  AdminGrant,
  AdminInstance,
  AdminToken,
  AdminUser,
  AdminWebhookCreateInput,
  AdminWebhookCreateResult,
  AdminWebhookDelivery,
  AdminWebhookDeliveryOptions,
  AdminWebhookEndpoint,
  AdminWebhookSecretResult,
  AdminWebhookTestResult,
  AdminWebhookUpdateInput,
  PlatformModelPolicy,
  ProxyRoute,
  ProxyRouteBody,
  SensitiveFilterView,
  SensitiveRule,
  SensitiveRuleInput,
  SensitiveWhitelistEntry,
  SensitiveWhitelistInput,
} from "../admin/admin.ts"
import type { Target } from "../core/gateway.ts"
import { ago, nowISO, randomHex, sleep } from "./world.ts"

export const COMMIT_ALIGNED = "a6f7f3e2910bc4d8812ef01928374655aa112233"
export const COMMIT_CANARY = "c9e4b8a1726354d0f1e2c3b4a5968778695a4b3c"
export const COMMIT_DRIFTED = "531feb0788ab12cd34ef5678901234567890abcd"

// ===================== 用户、授权、令牌、实例 =====================

const demoUsers: AdminUser[] = [
  { id: "usr_admin01", name: "admin", disabled: false, has_password: true, grant_count: 1, is_admin: true, created_at: ago(720) },
  { id: "usr_ops01", name: "ops-zhang", disabled: false, has_password: true, grant_count: 2, is_admin: false, created_at: ago(240) },
  { id: "usr_dev01", name: "dev-li", disabled: false, has_password: true, grant_count: 1, is_admin: false, created_at: ago(72) },
  { id: "usr_bot01", name: "ci-bot", disabled: true, has_password: false, grant_count: 1, is_admin: false, created_at: ago(48) },
]

const demoGrants: AdminGrant[] = [
  { id: 1, user_id: "usr_admin01", user_name: "admin", cluster: "*", instance: "*", created_at: ago(720) },
  { id: 2, user_id: "usr_ops01", user_name: "ops-zhang", cluster: "prod-cn", instance: "*", created_at: ago(240) },
  { id: 3, user_id: "usr_ops01", user_name: "ops-zhang", cluster: "staging", instance: "*", created_at: ago(120) },
  { id: 4, user_id: "usr_dev01", user_name: "dev-li", cluster: "staging", instance: "db-01", created_at: ago(72) },
  { id: 5, user_id: "usr_bot01", user_name: "ci-bot", cluster: "prod-cn", instance: "*", created_at: ago(48) },
]

const demoTokens: AdminToken[] = [
  { id: "tok_a1", kind: "user", user_id: "usr_ops01", user_name: "ops-zhang", name: "运维工作站 CLI", prefix: "dgw_user_3f2a", revoked: false, created_at: ago(240), expires_at: ago(-480) },
  { id: "tok_a2", kind: "user", user_id: "usr_dev01", user_name: "dev-li", name: "CI/CD 发布令牌", prefix: "dgw_user_88c1", revoked: false, created_at: ago(72) },
]

export const demoInstances: AdminInstance[] = [
  {
    cluster: "prod-cn",
    instance: "web-01",
    status: "online",
    mode: "linux",
    kubernetes_available: true,
    release_version: "v0.3.320",
    release_commit: COMMIT_ALIGNED,
    upgrade_audit: true,
    delegate_upgrade: true,
    remote: "10.20.1.11:51820",
    busy: false,
    active_ops: 1,
    queued_ops: 0,
    connected_at: ago(18),
    last_seen: nowISO(),
  },
  {
    cluster: "prod-cn",
    instance: "web-02",
    status: "online",
    mode: "kubernetes",
    kubernetes_available: true,
    pod_namespace: "doops-system",
    release_version: "v0.3.320",
    release_commit: COMMIT_ALIGNED,
    upgrade_audit: true,
    delegate_upgrade: true,
    remote: "10.20.1.12:51820",
    busy: true,
    active_ops: 2,
    queued_ops: 1,
    connected_at: ago(6),
    last_seen: nowISO(),
  },
  {
    cluster: "prod-cn",
    instance: "worker-03",
    status: "online",
    mode: "kubernetes",
    kubernetes_available: true,
    pod_namespace: "apps",
    release_version: "v0.3.318",
    release_commit: COMMIT_DRIFTED,
    upgrade_audit: true,
    delegate_upgrade: false,
    remote: "10.20.1.15:51820",
    busy: false,
    active_ops: 0,
    queued_ops: 0,
    connected_at: ago(96),
    last_seen: nowISO(),
  },
  {
    cluster: "staging",
    instance: "db-01",
    status: "offline",
    mode: "docker",
    kubernetes_available: false,
    release_version: "v0.3.318",
    release_commit: COMMIT_DRIFTED,
    upgrade_audit: false,
    delegate_upgrade: false,
    remote: "10.20.2.21:51820",
    busy: false,
    active_ops: 0,
    queued_ops: 0,
    connected_at: ago(48),
    last_seen: ago(2),
  },
]

let grantSeq = 100
let userSeq = 100

export function demoListUsers(): AdminUser[] {
  return demoUsers.map((u) => ({ ...u }))
}

export function demoCreateUser(body: { name: string; admin?: boolean }): void {
  demoUsers.push({
    id: `usr_demo${userSeq++}`,
    name: body.name,
    disabled: false,
    has_password: true,
    grant_count: 1,
    is_admin: Boolean(body.admin),
    created_at: nowISO(),
  })
}

export function demoSetUserDisabled(body: { user_id: string; disabled: boolean }): void {
  const u = demoUsers.find((x) => x.id === body.user_id)
  if (!u) throw new Error("用户不存在，请刷新用户列表")
  if (body.disabled && u.is_admin && !u.disabled) {
    const otherActiveAdmins = demoUsers.filter((x) => x.id !== u.id && x.is_admin && !x.disabled).length
    if (otherActiveAdmins === 0) throw new Error("不能停用最后一位活跃的平台管理员")
  }
  u.disabled = body.disabled
}

export function demoSetUserAdmin(body: { user_id: string; is_admin: boolean }): { user_id: string; is_admin: boolean } {
  const u = demoUsers.find((x) => x.id === body.user_id)
  if (!u) throw new Error("用户不存在，请刷新用户列表")
  if (!body.is_admin) {
    if (u.id === "usr_admin01") throw new Error("不能取消当前登录账号的管理员角色")
    if (u.is_admin && !u.disabled) {
      const otherActiveAdmins = demoUsers.filter((x) => x.id !== u.id && x.is_admin && !x.disabled).length
      if (otherActiveAdmins === 0) throw new Error("不能取消最后一位活跃平台管理员的角色")
    }
  }
  u.is_admin = body.is_admin
  return { user_id: u.id, is_admin: u.is_admin }
}

export function demoDeleteUser(body: { user_id: string }): { user_id: string; deleted: boolean } {
  const idx = demoUsers.findIndex((x) => x.id === body.user_id)
  if (idx < 0) throw new Error("用户不存在，请刷新用户列表")
  const target = demoUsers[idx]
  if (target.id === "usr_admin01") throw new Error("不能删除当前登录的管理员账号")
  if (target.is_admin && !target.disabled) {
    const otherActiveAdmins = demoUsers.filter((x) => x.id !== target.id && x.is_admin && !x.disabled).length
    if (otherActiveAdmins === 0) throw new Error("不能删除最后一位活跃的平台管理员")
  }
  demoUsers.splice(idx, 1)
  for (let i = demoGrants.length - 1; i >= 0; i -= 1) {
    if (demoGrants[i].user_id === target.id) demoGrants.splice(i, 1)
  }
  for (let i = demoTokens.length - 1; i >= 0; i -= 1) {
    if (demoTokens[i].user_id === target.id) demoTokens.splice(i, 1)
  }
  return { user_id: target.id, deleted: true }
}

export function demoListGrants(user?: string): AdminGrant[] {
  const list = user ? demoGrants.filter((g) => g.user_id === user) : demoGrants
  return list.map((g) => ({ ...g }))
}

export function demoCreateGrant(body: { user_id: string; cluster: string; instance: string }): void {
  const u = demoUsers.find((x) => x.id === body.user_id)
  demoGrants.push({
    id: grantSeq++,
    user_id: body.user_id,
    user_name: u?.name,
    cluster: body.cluster || "*",
    instance: body.instance || "*",
    created_at: nowISO(),
  })
  if (u) u.grant_count += 1
}

export function demoDeleteGrant(id: number): void {
  const idx = demoGrants.findIndex((g) => g.id === id)
  if (idx >= 0) {
    const [g] = demoGrants.splice(idx, 1)
    const u = demoUsers.find((x) => x.id === g.user_id)
    if (u && u.grant_count > 0) u.grant_count -= 1
  }
}

export function demoListTokens(): AdminToken[] {
  return demoTokens.map((t) => ({ ...t }))
}

export function demoCreateToken(body: { user: string; name?: string; expires?: string }): {
  token: string
  token_id: string
} {
  const id = `tok_demo${randomHex(4)}`
  const user = demoUsers.find((item) => item.name === body.user)
  let expiresAt: string | undefined
  if (body.expires) {
    const match = /^(\d+)([smhd])$/.exec(body.expires.trim())
    if (match) {
      const unitMs = match[2] === "s" ? 1000 : match[2] === "m" ? 60_000 : match[2] === "h" ? 3_600_000 : 86_400_000
      expiresAt = new Date(Date.now() + Number(match[1]) * unitMs).toISOString()
    }
  }
  demoTokens.unshift({
    id,
    kind: "user",
    user_id: user?.id,
    user_name: user?.name || body.user,
    name: body.name || "新签发令牌",
    prefix: `dgw_user_${randomHex(4)}`,
    revoked: false,
    expires_at: expiresAt,
    created_at: nowISO(),
  })
  return { token: `dgw_user_demo_${id}_${randomHex(32)}`, token_id: id }
}

export function demoRevokeToken(id: string): void {
  const t = demoTokens.find((x) => x.id === id)
  if (t) t.revoked = true
}

export function demoListInstances(): AdminInstance[] {
  return demoInstances.map((i) => ({ ...i }))
}

export function demoArchiveInstance(body: { cluster: string; instance: string }): AdminInstance {
  const instance = demoInstances.find((item) => item.cluster === body.cluster && item.instance === body.instance)
  if (!instance) throw new Error("实例不存在")
  if (instance.status === "online") throw new Error("在线实例不能归档")
  instance.archived = true
  instance.archived_at = nowISO()
  instance.archived_by = "usr_admin01"
  return { ...instance }
}

export function demoUnarchiveInstance(body: { cluster: string; instance: string }): AdminInstance {
  const instance = demoInstances.find((item) => item.cluster === body.cluster && item.instance === body.instance)
  if (!instance) throw new Error("实例不存在")
  instance.archived = false
  delete instance.archived_at
  delete instance.archived_by
  return { ...instance }
}

export function demoDeleteInstance(body: { cluster: string; instance: string }) {
  const idx = demoInstances.findIndex((item) => item.cluster === body.cluster && item.instance === body.instance)
  if (idx < 0) throw new Error("实例不存在")
  if (demoInstances[idx].status === "online") throw new Error("在线实例不能删除")
  demoInstances.splice(idx, 1)
  return {
    cluster: body.cluster,
    instance: body.instance,
    deleted: true,
    remaining: {
      active_credential_grants: 0,
      revoking_credential_grants: 0,
      proxy_routes: 0,
      user_grants: 0,
    },
  }
}

// ===================== 平台公共模型策略 =====================

const demoModelPolicyState: PlatformModelPolicy = {
  shared_credential_id: "cred_demo_model",
  shared_credential_name: "llm-gateway-shared",
  shared_model_configured: true,
  updated_by: "admin",
  updated_at: ago(24),
  target_overrides: {
    "prod-cn/web-01": true,
    "prod-cn/web-02": true,
    "prod-cn/worker-03": true,
    "staging/db-01": false,
  },
}

export function demoFetchModelPolicy(): PlatformModelPolicy {
  return {
    ...demoModelPolicyState,
    target_overrides: { ...(demoModelPolicyState.target_overrides || {}) },
  }
}

export function demoSetPlatformSharedModel(sharedCredentialId: string): PlatformModelPolicy {
  const trimmed = sharedCredentialId.trim()
  demoModelPolicyState.shared_credential_id = trimmed
  demoModelPolicyState.shared_credential_name = trimmed === "cred_demo_model" ? "llm-gateway-shared" : trimmed || undefined
  demoModelPolicyState.shared_model_configured = Boolean(trimmed)
  demoModelPolicyState.updated_at = nowISO()
  demoModelPolicyState.updated_by = "admin"
  return demoFetchModelPolicy()
}

export function demoSetTargetModelPolicy(body: {
  cluster: string
  instance: string
  use_platform_model: boolean
}): { cluster: string; instance: string; use_platform_model: boolean } {
  const key = `${body.cluster}/${body.instance}`
  demoModelPolicyState.target_overrides = {
    ...(demoModelPolicyState.target_overrides || {}),
    [key]: body.use_platform_model,
  }
  demoModelPolicyState.updated_at = nowISO()
  return { ...body }
}

// ===================== 代理路由与敏感词过滤（零原生 SQL 字面量） =====================

const demoProxyRoutes: ProxyRoute[] = [
  { id: "route_demo01", host: "portal.acme.example", cluster: "prod-cn", instance: "web-01", upstream: "http://127.0.0.1:8080", enabled: true, created_at: ago(96), updated_at: ago(24) },
  { id: "route_demo02", host: "metrics.acme.example", cluster: "staging", instance: "db-01", upstream: "http://127.0.0.1:9090", enabled: false, created_at: ago(48), updated_at: ago(48) },
]

export function demoListProxyRoutes(): ProxyRoute[] {
  return demoProxyRoutes.map((r) => ({ ...r })).sort((a, b) => a.host.localeCompare(b.host))
}

export function demoSetProxyRoute(body: ProxyRouteBody): ProxyRoute {
  const clash = demoProxyRoutes.find((r) => r.host === body.host && r.id !== body.id)
  if (clash) throw new Error(`域名 ${body.host} 已被路由 ${clash.id} 使用`)
  const now = nowISO()
  const existing = body.id ? demoProxyRoutes.find((r) => r.id === body.id) : undefined
  if (existing) {
    Object.assign(existing, { ...body, id: existing.id, updated_at: now })
    return { ...existing }
  }
  const route: ProxyRoute = { ...body, id: body.id || `route_demo${randomHex(6)}`, created_at: now, updated_at: now }
  demoProxyRoutes.push(route)
  return { ...route }
}

export function demoDeleteProxyRoute(id: string): void {
  const idx = demoProxyRoutes.findIndex((r) => r.id === id)
  if (idx < 0) throw new Error("proxy route not found")
  demoProxyRoutes.splice(idx, 1)
}

function demoSensitiveError(category: string, message: string): Error {
  return Object.assign(new Error(message), { category })
}

const demoSensitiveRules: SensitiveRule[] = [
  { id: "sw_demo0000000000000001", text: "rm -rf /", scope: "command", enabled: true, created_at: ago(120), updated_at: ago(120) },
  { id: "sw_demo0000000000000002", text: "mkfs.ext4 /dev/", scope: "command", enabled: true, created_at: ago(96), updated_at: ago(96) },
  { id: "sw_demo0000000000000003", text: "内部机密", scope: "prompt", enabled: true, created_at: ago(72), updated_at: ago(72) },
  { id: "sw_demo0000000000000004", text: "canary_example", scope: "all", enabled: false, created_at: ago(48), updated_at: ago(24) },
]

const demoSensitiveWhitelist: SensitiveWhitelistEntry[] = [
  { kind: "user", user_id: "usr_admin01", created_at: ago(72) },
  { kind: "target", cluster: "prod-cn", instance: "web-02", created_at: ago(48) },
  { kind: "target", cluster: "staging", created_at: ago(24) },
]

let demoSensitiveEnabled = false

const demoGuardToggles: Record<string, boolean> = {
  deny_rm_root_filesystem: false,
  deny_k8s_secret_read: false,
  agent_self_install_confirm: false,
  deny_k8s_mutation_in_readonly: false,
}
export function demoListSensitiveFilter(): SensitiveFilterView {
  return {
    enabled: demoSensitiveEnabled,
    rules: demoSensitiveRules.map((rule) => ({ ...rule })),
    whitelist: demoSensitiveWhitelist.map((entry) => ({ ...entry })),
    guard_toggles: { ...demoGuardToggles },
    guard_rules: [
      { id: "deny_rm_root_filesystem", label: "拦截删除根目录（rm -rf /）", description: "拦截针对根目录 / 或 /* 的递归强制删除命令。", recommendation: "strongly_recommended" },
      { id: "deny_k8s_secret_read", label: "拦截导出 K8s Secret 明文与 Token", description: "拦截导出 Secret 明文与签发 SA Token。", recommendation: "recommended" },
      { id: "agent_self_install_confirm", label: "拦截 Agent 容器内未确认软件安装", description: "拦截未确认的容器本地包安装命令。", recommendation: "recommended" },
      { id: "deny_k8s_mutation_in_readonly", label: "全局 K8s / Helm 只读模式", description: "仅放行只读 kubectl/helm 动词。", recommendation: "optional" },
    ],
  }
}
export function demoSetGuardToggles(patch: Record<string, boolean>): Record<string, boolean> {
  for (const [k, v] of Object.entries(patch)) {
    demoGuardToggles[k] = Boolean(v)
  }
  return { ...demoGuardToggles }
}

export function demoSetSensitiveFilterEnabled(enabled: boolean): boolean {
  demoSensitiveEnabled = enabled
  return demoSensitiveEnabled
}

export function demoAddSensitiveRules(inputs: SensitiveRuleInput[]): { rules: SensitiveRule[]; skipped: string[] } {
  const skipped: string[] = []
  const created: SensitiveRule[] = []
  for (const input of inputs) {
    const key = `${input.text.trim().replace(/\s+/g, " ").toLowerCase()}\u0000${input.scope}`
    const exists = demoSensitiveRules.some((rule) => `${rule.text.toLowerCase()}\u0000${rule.scope}` === key)
    if (exists) {
      skipped.push(input.text)
      continue
    }
    const now = nowISO()
    const rule: SensitiveRule = {
      id: `sw_demo${randomHex(16)}`,
      text: input.text.trim().replace(/\s+/g, " "),
      scope: input.scope,
      enabled: true,
      created_at: now,
      updated_at: now,
    }
    demoSensitiveRules.push(rule)
    created.push({ ...rule })
  }
  return { rules: created, skipped }
}

export function demoSetSensitiveRuleEnabled(id: string, enabled: boolean): SensitiveRule {
  const rule = demoSensitiveRules.find((item) => item.id === id)
  if (!rule) throw demoSensitiveError("sensitive_rule_not_found", "敏感词规则不存在，可能已被其他管理员删除")
  rule.enabled = enabled
  rule.updated_at = nowISO()
  return { ...rule }
}

export function demoDeleteSensitiveRule(id: string): void {
  const idx = demoSensitiveRules.findIndex((rule) => rule.id === id)
  if (idx < 0) throw new Error("sensitive rule not found")
  demoSensitiveRules.splice(idx, 1)
}

export function demoAddSensitiveWhitelist(input: SensitiveWhitelistInput): SensitiveWhitelistEntry {
  const key = [input.kind, input.user_id || "", input.cluster || "", input.instance || ""].join("\u0000")
  const exists = demoSensitiveWhitelist.some(
    (entry) => [entry.kind, entry.user_id || "", entry.cluster || "", entry.instance || ""].join("\u0000") === key,
  )
  if (exists) throw demoSensitiveError("sensitive_whitelist_exists", "该白名单条目已存在")
  const entry: SensitiveWhitelistEntry = { ...input, created_at: nowISO() }
  demoSensitiveWhitelist.push(entry)
  return { ...entry }
}

export function demoDeleteSensitiveWhitelist(input: SensitiveWhitelistInput): void {
  const key = [input.kind, input.user_id || "", input.cluster || "", input.instance || ""].join("\u0000")
  const idx = demoSensitiveWhitelist.findIndex(
    (entry) => [entry.kind, entry.user_id || "", entry.cluster || "", entry.instance || ""].join("\u0000") === key,
  )
  if (idx < 0) throw demoSensitiveError("sensitive_whitelist_not_found", "白名单条目不存在，可能已被其他管理员删除")
  demoSensitiveWhitelist.splice(idx, 1)
}

// ===================== 出站 Webhooks（仅脱敏元数据，支持内存态完整交互） =====================

const demoWebhooks: AdminWebhookEndpoint[] = [
  {
    id: "wh_demo_siem",
    name: "安全运营中心 SIEM 审计订阅",
    description: "订阅控制面高风险变更与执行完成回执（HMAC-SHA256 签名验真）",
    provider: "generic",
    url_host: "siem-hook.acme.example",
    url_sha256: "9b74c9897bac770ffc029102a200c5de9b74c9897bac770ffc029102a200c5de",
    enabled: true,
    scope_cluster: "",
    scope_instance: "",
    event_types: ["execution.finished", "admin.mutation"],
    created_by: "admin",
    created_at: ago(240),
    updated_at: ago(12),
    last_success_at_ms: Date.now() - 180_000,
    last_failure_at_ms: 0,
    last_error_category: "",
  },
  {
    id: "wh_demo_dingtalk",
    name: "生产变更值班群机器人",
    description: "仅推送生产集群 Kubernetes 与受管凭据变更通知（排除定时内部巡检）",
    provider: "dingtalk",
    has_sign_secret: true,
    url_host: "im-hook.acme.example",
    url_sha256: "4e1243bd22c66e76c2ba9eddc1f913944e1243bd22c66e76c2ba9eddc1f91394",
    enabled: true,
    scope_cluster: "prod-cn",
    scope_instance: "",
    event_types: ["execution.finished", "admin.mutation"],
    scenarios: ["k8s", "credential"],
    mutation_only: true,
    exclude_internal: true,
    provider_options: { keyword: "DoOps" },
    created_by: "admin",
    created_at: ago(160),
    updated_at: ago(24),
    last_success_at_ms: Date.now() - 900_000,
    last_failure_at_ms: 0,
    last_error_category: "",
  },
]

const demoWebhookDeliveriesMap = new Map<string, AdminWebhookDelivery[]>([
  [
    "wh_demo_siem",
    [
      {
        id: "dlv-demo-101",
        endpoint_id: "wh_demo_siem",
        event_id: "evt-apply-1045",
        status: "delivered",
        attempt: 1,
        next_attempt_at_ms: 0,
        response_status: 200,
        error_category: "",
        created_at_ms: Date.now() - 182_000,
        updated_at_ms: Date.now() - 180_000,
        delivered_at_ms: Date.now() - 180_000,
      },
    ],
  ],
  [
    "wh_demo_dingtalk",
    [
      {
        id: "dlv-demo-201",
        endpoint_id: "wh_demo_dingtalk",
        event_id: "evt-cred-1041",
        status: "delivered",
        attempt: 1,
        next_attempt_at_ms: 0,
        response_status: 200,
        error_category: "",
        created_at_ms: Date.now() - 902_000,
        updated_at_ms: Date.now() - 900_000,
        delivered_at_ms: Date.now() - 900_000,
      },
    ],
  ],
])

function extractRedactedHost(rawUrl: string): string {
  try {
    const parsed = new URL(rawUrl)
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      throw new Error("invalid")
    }
    return parsed.host.toLowerCase()
  } catch {
    throw Object.assign(new Error("Webhook URL 必须是合法的 HTTP 或 HTTPS 地址"), {
      status: 400,
      category: "webhook_invalid_url",
    })
  }
}

export function demoListWebhooks(): AdminWebhookEndpoint[] {
  return demoWebhooks.map((w) => ({ ...w }))
}

export function demoCreateWebhook(input: AdminWebhookCreateInput): AdminWebhookCreateResult {
  const host = extractRedactedHost(input.url)
  const now = nowISO()
  const id = `wh_demo_${randomHex(6)}`
  const isDingtalk = input.provider === "dingtalk"
  const endpoint: AdminWebhookEndpoint = {
    id,
    name: input.name.trim() || "新建 Webhook",
    description: input.description?.trim() || "",
    provider: input.provider || "generic",
    ...(isDingtalk ? { has_sign_secret: Boolean(input.sign_secret) } : {}),
    url_host: host,
    url_sha256: randomHex(64),
    enabled: input.enabled !== false,
    scope_cluster: input.scope_cluster || "",
    scope_instance: input.scope_instance || "",
    event_types: [...input.event_types],
    ...(input.scenarios ? { scenarios: [...input.scenarios] } : {}),
    ...(input.mutation_only !== undefined ? { mutation_only: input.mutation_only } : {}),
    ...(input.exclude_internal !== undefined ? { exclude_internal: input.exclude_internal } : {}),
    ...(input.actor_usernames ? { actor_usernames: [...input.actor_usernames] } : {}),
    ...(input.provider_options ? { provider_options: { ...input.provider_options } } : {}),
    created_by: "admin",
    created_at: now,
    updated_at: now,
    last_success_at_ms: 0,
    last_failure_at_ms: 0,
    last_error_category: "",
  }
  demoWebhooks.unshift(endpoint)
  demoWebhookDeliveriesMap.set(id, [])
  return {
    id,
    endpoint: {
      ...endpoint,
      ...(isDingtalk ? {} : { secret: `whsec_demo_${randomHex(24)}` }),
    },
  }
}

export function demoUpdateWebhook(id: string, input: AdminWebhookUpdateInput): AdminWebhookEndpoint {
  const found = demoWebhooks.find((w) => w.id === id)
  if (!found) {
    throw Object.assign(new Error("Webhook 不存在或已被删除"), { status: 404, category: "webhook_not_found" })
  }
  if (input.url) found.url_host = extractRedactedHost(input.url)
  if (input.name !== undefined) found.name = input.name.trim() || found.name
  if (input.description !== undefined) found.description = input.description.trim()
  if (input.enabled !== undefined) found.enabled = input.enabled
  if (input.event_types !== undefined) found.event_types = [...input.event_types]
  if (input.scope_cluster !== undefined) found.scope_cluster = input.scope_cluster
  if (input.scope_instance !== undefined) found.scope_instance = input.scope_instance
  if (input.scenarios !== undefined) found.scenarios = [...input.scenarios]
  if (input.mutation_only !== undefined) found.mutation_only = input.mutation_only
  if (input.exclude_internal !== undefined) found.exclude_internal = input.exclude_internal
  if (input.clear_sign_secret) found.has_sign_secret = false
  else if (input.sign_secret) found.has_sign_secret = true
  found.updated_at = nowISO()
  return { ...found }
}

export function demoDeleteWebhook(id: string): void {
  const idx = demoWebhooks.findIndex((w) => w.id === id)
  if (idx < 0) {
    throw Object.assign(new Error("Webhook 不存在或已被删除"), { status: 404, category: "webhook_not_found" })
  }
  demoWebhooks.splice(idx, 1)
  demoWebhookDeliveriesMap.delete(id)
}

export function demoRotateWebhookSecret(id: string): AdminWebhookSecretResult {
  const found = demoWebhooks.find((w) => w.id === id)
  if (!found) {
    throw Object.assign(new Error("Webhook 不存在或已被删除"), { status: 404, category: "webhook_not_found" })
  }
  found.updated_at = nowISO()
  return { id, secret: `whsec_demo_${randomHex(24)}` }
}

export function demoTestWebhook(id: string): AdminWebhookTestResult {
  const found = demoWebhooks.find((w) => w.id === id)
  if (!found) {
    throw Object.assign(new Error("Webhook 不存在或已被删除"), { status: 404, category: "webhook_not_found" })
  }
  if (!found.enabled) {
    throw Object.assign(new Error("Webhook 端点已停用，无法执行该操作"), {
      status: 409,
      category: "webhook_endpoint_disabled",
    })
  }
  const now = Date.now()
  const eventId = `evt-test-${randomHex(6)}`
  found.last_success_at_ms = now
  found.updated_at = new Date(now).toISOString()
  const list = demoWebhookDeliveriesMap.get(id) || []
  list.unshift({
    id: `dlv-demo-${randomHex(6)}`,
    endpoint_id: id,
    event_id: eventId,
    status: "delivered",
    attempt: 1,
    next_attempt_at_ms: 0,
    response_status: 200,
    error_category: "",
    created_at_ms: now - 40,
    updated_at_ms: now,
    delivered_at_ms: now,
  })
  demoWebhookDeliveriesMap.set(id, list)
  return { ok: true, event_id: eventId }
}

export function demoListWebhookDeliveries(
  id: string,
  options?: AdminWebhookDeliveryOptions,
): AdminWebhookDelivery[] {
  let list = (demoWebhookDeliveriesMap.get(id) || []).map((d) => ({ ...d }))
  if (options?.status) list = list.filter((d) => d.status === options.status)
  if (options?.limit && options.limit > 0) list = list.slice(0, options.limit)
  return list
}

// ===================== 后台分离任务 =====================

export interface DemoBackgroundTask {
  audit_id: number
  operation_id: string
  cluster: string
  instance: string
  session: string
  command_summary: string
  status: string
  started_at: string
  finished_at?: string
  task_id?: string
  cancel_requested?: boolean
  output: string
}

let demoNextBgAuditId = 1292

const demoBgTasks: DemoBackgroundTask[] = [
  {
    audit_id: 1291,
    operation_id: "op-demo-1291",
    cluster: "prod-cn",
    instance: "web-01",
    session: "console-a1b2c3d4",
    command_summary: "tar -czf /var/backups/nginx-access-2026Q4.tgz /var/log/nginx/access.log*",
    status: "running",
    started_at: ago(0.3),
    task_id: "task-a18f",
    output: "Task submitted.\nTaskID: task-a18f\nPID: 18421\nArchiving /var/log/nginx/access.log (312 MiB)...\n",
  },
  {
    audit_id: 1290,
    operation_id: "op-demo-1290",
    cluster: "prod-cn",
    instance: "web-01",
    session: "console-a1b2c3d4",
    command_summary: "k6 run --vus 50 --duration 90s /root/ws/loadtest/gateway-health-smoke.js",
    status: "success",
    started_at: ago(4),
    finished_at: ago(3.95),
    task_id: "task-k605",
    output: "Task submitted.\nTaskID: task-k605\nPID: 18110\n[k6] scenarios: 50 VUs, duration=90s, p95=41.8ms, errors=0.00%\nTask complete.\nExitCode: 0\n",
  },
  {
    audit_id: 1288,
    operation_id: "op-demo-1288",
    cluster: "prod-cn",
    instance: "web-01",
    session: "console-a1b2c3d4",
    command_summary: "certbot renew --dry-run --quiet && nginx -t",
    status: "success",
    started_at: ago(16),
    finished_at: ago(15.98),
    task_id: "task-b71d",
    output: "Task submitted.\nTaskID: task-b71d\nCongratulations, all simulated renewals succeeded.\nnginx: configuration file /etc/nginx/nginx.conf test is successful\nTask complete.\nExitCode: 0\n",
  },
  {
    audit_id: 1286,
    operation_id: "op-demo-1286",
    cluster: "prod-cn",
    instance: "web-02",
    session: "deploy-zz99",
    command_summary: "nerdctl -n k8s.io image pull harbor.acme.example/apps/cloud-portal:2.4.2",
    status: "running",
    started_at: ago(0.2),
    task_id: "task-c40e",
    output: "Task submitted.\nTaskID: task-c40e\nPulling harbor.acme.example/apps/cloud-portal:2.4.2...\nsha256:88a1c3... downloading 74%\n",
  },
  {
    audit_id: 1284,
    operation_id: "op-demo-1284",
    cluster: "staging",
    instance: "db-01",
    session: "console-demo",
    command_summary: "pg_dump cloud_core -Fc -f /tmp/cloud_core_schema.dump",
    status: "running",
    started_at: ago(0.5),
    task_id: "task-9f2c",
    output: "Task submitted.\nTaskID: task-9f2c\nPID: 4213\npg_dump: dumping table orders (41238 rows)\n",
  },
  {
    audit_id: 1277,
    operation_id: "op-demo-1277",
    cluster: "staging",
    instance: "db-01",
    session: "console-demo",
    command_summary: "tar czf /tmp/logs.tgz /var/log/audit",
    status: "failed",
    started_at: ago(36),
    finished_at: ago(35.98),
    task_id: "task-52be",
    output: "Task submitted.\nTaskID: task-52be\ntar: /var/log/audit: Cannot read: Permission denied\nTask failed.\nTaskID: task-52be\nExitCode: 2\n",
  },
]

export function demoListAllBgTasks(): DemoBackgroundTask[] {
  return demoBgTasks
}

export function demoCreateBackgroundTask(input: {
  cluster: string
  instance: string
  session: string
  command: string
}): DemoBackgroundTask {
  const audit_id = demoNextBgAuditId++
  const task_id = `task-${audit_id.toString(16)}`
  const created: DemoBackgroundTask = {
    audit_id,
    operation_id: `op-demo-${audit_id}`,
    cluster: input.cluster,
    instance: input.instance,
    session: input.session,
    command_summary: input.command,
    status: "running",
    started_at: nowISO(),
    task_id,
    output: `Task submitted.\nTaskID: ${task_id}\nPID: ${20000 + (audit_id % 9000)}\n$ ${input.command}\nRunning in background...\n`,
  }
  demoBgTasks.unshift(created)
  return created
}

export async function demoBackgroundTasks(target: Target) {
  await sleep(90)
  return demoBgTasks
    .filter((task) => task.cluster === target.cluster && task.instance === target.instance)
    .map(({ output: _output, ...view }) => ({ ...view }))
}

export async function demoBackgroundTask(id: number) {
  await sleep(90)
  const task = demoBgTasks.find((t) => t.audit_id === id)
  if (!task) {
    const err = new Error("后台任务不存在") as Error & { status?: number }
    err.status = 404
    throw err
  }
  return { ...task }
}

export async function demoStopBackgroundTask(id: number): Promise<"requested" | "already_finished"> {
  await sleep(90)
  const task = demoBgTasks.find((t) => t.audit_id === id)
  if (!task || task.status !== "running") return "already_finished"
  task.cancel_requested = true
  task.status = "canceled"
  task.finished_at = nowISO()
  task.output += "Task canceled.\n"
  return "requested"
}
