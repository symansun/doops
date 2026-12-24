"use client"

import type { Session, Target } from "../client.ts"
import type {
  CredentialBinding,
  CredentialBindingScope,
  CredentialBundle,
  CredentialBundleCreateInput,
  CredentialResource,
  CredentialScope,
  CredentialType,
  CredentialVerificationResponse,
  CredentialVersion,
  SecretImportRequest,
} from "../credentials.ts"
import { ago, nowISO, randomHex } from "./world.ts"

function syntheticDigest(seed: string): string {
  let h1 = 0x811c9dc5
  let h2 = 0x9e3779b9
  for (let i = 0; i < seed.length; i++) {
    const c = seed.charCodeAt(i)
    h1 = Math.imul(h1 ^ c, 0x01000193) >>> 0
    h2 = Math.imul(h2 ^ (c + i), 0x85ebca6b) >>> 0
  }
  const chunk = `${h1.toString(16).padStart(8, "0")}${h2.toString(16).padStart(8, "0")}`
  return `sha256:${chunk.repeat(4).slice(0, 64)}`
}

function isEffectiveAdmin(s: Session): boolean {
  return s.isAdmin === true || (s.demo === true && s.isAdmin !== false)
}

const demoCredentials: CredentialResource[] = [
  {
    id: "cred_demo_registry",
    name: "registry-production",
    description: "生产 Harbor 镜像仓库拉取与同步受管凭据",
    scope: "personal",
    type: "registry",
    state: "active",
    created_at: ago(360),
    updated_at: ago(12),
  },
  {
    id: "cred_demo_model",
    name: "llm-gateway-shared",
    description: "平台公共 AI 运维模型网关凭据（自动物化至 Agent settings.json）",
    scope: "platform",
    type: "modelProvider",
    state: "active",
    created_at: ago(480),
    updated_at: ago(24),
  },
  {
    id: "cred_demo_ssh_prod",
    name: "ssh-prod-ops",
    description: "存量 Linux 主机受管 SSH 运维密钥（经中转 Agent 零明文物化）",
    scope: "platform",
    type: "opaque",
    state: "active",
    created_at: ago(300),
    updated_at: ago(18),
  },
  {
    id: "cred_demo_git",
    name: "git-platform-ro",
    description: "业务源码与集群编排 Git 仓库只读访问令牌",
    scope: "platform",
    type: "gitToken",
    state: "active",
    created_at: ago(240),
    updated_at: ago(48),
  },
  {
    id: "cred_demo_oss",
    name: "oss-artifacts-prod",
    description: "统一文件库 S3 兼容对象存储读写凭据",
    scope: "platform",
    type: "opaque",
    state: "active",
    created_at: ago(200),
    updated_at: ago(36),
  },
  {
    id: "cred_demo_tls",
    name: "gateway-tls",
    description: "开放网关入口 HTTPS 泛域名证书",
    scope: "platform",
    type: "tls",
    state: "active",
    created_at: ago(180),
    updated_at: ago(72),
  },
  {
    id: "cred_demo_database",
    name: "database-app",
    description: "核心业务 PostgreSQL 数据库应用连接密钥（含待验证轮换暂存版）",
    scope: "personal",
    type: "opaque",
    state: "active",
    created_at: ago(160),
    updated_at: ago(4),
  },
]

const demoVersions = new Map<string, CredentialVersion[]>([
  [
    "cred_demo_registry",
    [
      {
        id: "credver_demo_reg_v2",
        credential_id: "cred_demo_registry",
        payload_digest: syntheticDigest("registry-production:v2"),
        state: "active",
        created_at: ago(14),
        promoted_at: ago(12),
      },
      {
        id: "credver_demo_reg_v1",
        credential_id: "cred_demo_registry",
        payload_digest: syntheticDigest("registry-production:v1"),
        state: "superseded",
        created_at: ago(360),
        promoted_at: ago(359),
      },
    ],
  ],
  [
    "cred_demo_model",
    [
      {
        id: "credver_demo_model_v1",
        credential_id: "cred_demo_model",
        payload_digest: syntheticDigest("llm-gateway-shared:v1"),
        state: "active",
        created_at: ago(480),
        promoted_at: ago(479),
      },
    ],
  ],
  [
    "cred_demo_ssh_prod",
    [
      {
        id: "credver_demo_ssh_v1",
        credential_id: "cred_demo_ssh_prod",
        payload_digest: syntheticDigest("ssh-prod-ops:v1"),
        state: "active",
        created_at: ago(300),
        promoted_at: ago(299),
      },
    ],
  ],
  [
    "cred_demo_git",
    [
      {
        id: "credver_demo_git_v1",
        credential_id: "cred_demo_git",
        payload_digest: syntheticDigest("git-platform-ro:v1"),
        state: "active",
        created_at: ago(240),
        promoted_at: ago(239),
      },
    ],
  ],
  [
    "cred_demo_oss",
    [
      {
        id: "credver_demo_oss_v1",
        credential_id: "cred_demo_oss",
        payload_digest: syntheticDigest("oss-artifacts-prod:v1"),
        state: "active",
        created_at: ago(200),
        promoted_at: ago(199),
      },
    ],
  ],
  [
    "cred_demo_tls",
    [
      {
        id: "credver_demo_tls_v1",
        credential_id: "cred_demo_tls",
        payload_digest: syntheticDigest("gateway-tls:v1"),
        state: "active",
        created_at: ago(180),
        promoted_at: ago(179),
      },
    ],
  ],
  [
    "cred_demo_database",
    [
      {
        id: "credver_demo_db_v2_staged",
        credential_id: "cred_demo_database",
        payload_digest: syntheticDigest("database-app:v2-staged"),
        state: "staged",
        created_at: ago(4),
      },
      {
        id: "credver_demo_db_v1",
        credential_id: "cred_demo_database",
        payload_digest: syntheticDigest("database-app:v1"),
        state: "active",
        created_at: ago(160),
        promoted_at: ago(159),
      },
    ],
  ],
])

const demoBindings = new Map<string, CredentialBinding[]>([
  [
    "cred_demo_registry",
    [
      {
        id: "credgrant_demo_registry_w2",
        credential_id: "cred_demo_registry",
        state: "active",
        created_at: ago(120),
        scope: {
          cluster: "prod-cn",
          instance: "web-02",
          namespace: "apps",
          use: "imagePull",
          workload: { kind: "deployment", name: "cloud-portal" },
          image_repository: "harbor.acme.example/apps/cloud-portal",
          image_digest: `sha256:${"88a1c390".repeat(8)}`,
        },
      },
      {
        id: "credgrant_demo_registry_w1",
        credential_id: "cred_demo_registry",
        state: "active",
        created_at: ago(120),
        scope: {
          cluster: "prod-cn",
          instance: "web-01",
          namespace: "apps",
          use: "imagePull",
          workload: { kind: "deployment", name: "nginx-gateway" },
          image_repository: "harbor.acme.example/apps/nginx-gateway",
        },
      },
    ],
  ],
  [
    "cred_demo_model",
    [
      {
        id: "credgrant_demo_model_w1",
        credential_id: "cred_demo_model",
        state: "active",
        created_at: ago(240),
        scope: {
          cluster: "prod-cn",
          instance: "web-01",
          namespace: "doops-system",
          use: "modelProvider",
          workload: { kind: "", name: "" },
        },
      },
      {
        id: "credgrant_demo_model_w2",
        credential_id: "cred_demo_model",
        state: "active",
        created_at: ago(240),
        scope: {
          cluster: "prod-cn",
          instance: "web-02",
          namespace: "doops-system",
          use: "modelProvider",
          workload: { kind: "", name: "" },
        },
      },
    ],
  ],
  [
    "cred_demo_ssh_prod",
    [
      {
        id: "credgrant_demo_ssh_w1",
        credential_id: "cred_demo_ssh_prod",
        state: "active",
        created_at: ago(200),
        scope: {
          cluster: "prod-cn",
          instance: "web-01",
          namespace: "doops-system",
          use: "opaqueSecret",
          workload: { kind: "", name: "" },
          required_keys: ["private_key_pem", "username"],
        },
      },
    ],
  ],
  [
    "cred_demo_git",
    [
      {
        id: "credgrant_demo_git_w1",
        credential_id: "cred_demo_git",
        state: "active",
        created_at: ago(200),
        scope: {
          cluster: "prod-cn",
          instance: "web-01",
          namespace: "apps",
          use: "gitCheckout",
          workload: { kind: "", name: "" },
        },
      },
    ],
  ],
  [
    "cred_demo_tls",
    [
      {
        id: "credgrant_demo_tls_w1",
        credential_id: "cred_demo_tls",
        state: "active",
        created_at: ago(180),
        scope: {
          cluster: "prod-cn",
          instance: "web-01",
          namespace: "ingress-nginx",
          use: "tls",
          workload: { kind: "deployment", name: "ingress-controller" },
        },
      },
    ],
  ],
  [
    "cred_demo_database",
    [
      {
        id: "credgrant_demo_db_stg",
        credential_id: "cred_demo_database",
        state: "active",
        created_at: ago(150),
        scope: {
          cluster: "staging",
          instance: "db-01",
          namespace: "staging-apps",
          use: "database",
          workload: { kind: "deployment", name: "settlement-api" },
          database_engine: "postgres",
          database_name: "cloud_core",
        },
      },
    ],
  ],
])

const demoBundles = new Map<string, CredentialBundle>([
  [
    "release-demo",
    {
      id: "credbundle_demo_release",
      name: "release-demo",
      scope: "personal",
      state: "active",
      created_at: "2026-07-18T03:30:00Z",
      updated_at: "2026-07-18T03:30:00Z",
      items: [{ credential_id: "cred_demo_registry" }],
    },
  ],
  [
    "prod-fullstack-release",
    {
      id: "credbundle_demo_fullstack",
      name: "prod-fullstack-release",
      scope: "platform",
      state: "active",
      created_at: ago(96),
      updated_at: ago(24),
      items: [
        { credential_id: "cred_demo_registry" },
        { credential_id: "cred_demo_tls" },
        { credential_id: "cred_demo_git" },
      ],
    },
  ],
])

export function demoListCredentials(
  s: Session,
  target: Target | undefined,
  view: "target" | "managed",
  includeDetails?: boolean,
): CredentialResource[] {
  const isAdmin = isEffectiveAdmin(s)
  const visible = demoCredentials.filter((c) => c.scope === "personal" || isAdmin)

  if (view === "managed") {
    return visible.map((c) => ({
      ...c,
      ...(includeDetails
        ? {
            bindings: (demoBindings.get(c.id) || []).map((b) => ({ ...b, scope: { ...b.scope } })),
            versions: (demoVersions.get(c.id) || []).map((v) => ({ ...v })),
          }
        : {}),
    }))
  }

  if (!target) throw new Error("请选择目标 Agent")
  const matched: CredentialResource[] = []
  for (const cred of visible) {
    const bindings = (demoBindings.get(cred.id) || []).filter(
      (b) => b.scope.cluster === target.cluster && b.scope.instance === target.instance,
    )
    if (bindings.length > 0) {
      matched.push({
        ...cred,
        bindings: bindings.map((b) => ({ ...b, scope: { ...b.scope } })),
        versions: (demoVersions.get(cred.id) || []).map((v) => ({ ...v })),
      })
    }
  }
  return matched
}

export function demoListCredentialVersions(credentialID: string): CredentialVersion[] {
  return (demoVersions.get(credentialID) || []).map((v) => ({ ...v }))
}

export function demoListCredentialBindings(credentialID: string): CredentialBinding[] {
  return (demoBindings.get(credentialID) || []).map((b) => ({ ...b, scope: { ...b.scope } }))
}

export function demoCreateCredential(
  s: Session,
  body: { name: string; description?: string; scope: CredentialScope; type: CredentialType },
): CredentialResource {
  const name = body.name.trim()
  if (!name) throw new Error("凭据名称不能为空")
  if (body.scope === "platform" && !isEffectiveAdmin(s)) {
    throw new Error("无权管理该凭据。请确认你是凭据 owner 或平台管理员")
  }
  if (demoCredentials.some((c) => c.name === name && c.scope === body.scope && c.state !== "revoked")) {
    throw new Error("该归属下已存在同名有效凭据，请更换名称")
  }
  const now = nowISO()
  const created: CredentialResource = {
    id: `cred_demo_${randomHex(8)}`,
    name,
    description: body.description?.trim() || "",
    scope: body.scope,
    type: body.type,
    state: "active",
    created_at: now,
    updated_at: now,
  }
  demoCredentials.unshift(created)
  demoVersions.set(created.id, [])
  demoBindings.set(created.id, [])
  return { ...created }
}

export function demoUpdateCredentialDescription(credentialID: string, description: string): CredentialResource {
  const found = demoCredentials.find((c) => c.id === credentialID)
  if (!found) throw new Error("凭据不存在或已删除。请刷新凭据列表")
  found.description = description.trim()
  found.updated_at = nowISO()
  return { ...found }
}

export function demoPutCredentialPayload(credentialID: string, payload: string): CredentialVersion {
  const found = demoCredentials.find((c) => c.id === credentialID)
  if (!found) throw new Error("凭据不存在或已删除。请刷新凭据列表")
  if (found.state === "revoked") throw new Error("凭据已吊销或正在吊销，不能再写入、绑定或激活")
  let parsedKeys: string[] = []
  try {
    const parsed = JSON.parse(payload) as unknown
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      throw new Error("invalid")
    }
    parsedKeys = Object.keys(parsed as Record<string, unknown>).sort()
  } catch {
    throw new Error("凭据内容必须是合法 JSON。请检查后重新提交")
  }
  // 绝不在内存中保存用户输入的原始秘密值，仅基于键集合和长度生成脱敏摘要。
  const version: CredentialVersion = {
    id: `credver_demo_${randomHex(8)}`,
    credential_id: credentialID,
    payload_digest: syntheticDigest(`${credentialID}:${parsedKeys.join(",")}:${payload.length}:${Date.now()}`),
    state: "staged",
    created_at: nowISO(),
  }
  const list = demoVersions.get(credentialID) || []
  list.unshift(version)
  demoVersions.set(credentialID, list)
  found.updated_at = version.created_at
  return { ...version }
}

export function demoBindCredentialToTarget(
  credentialID: string,
  scope: CredentialBindingScope,
): CredentialBinding {
  const found = demoCredentials.find((c) => c.id === credentialID)
  if (!found) throw new Error("凭据不存在或已删除。请刷新凭据列表")
  if (found.state === "revoked") throw new Error("凭据已吊销或正在吊销，不能再写入、绑定或激活")
  const list = demoBindings.get(credentialID) || []
  const binding: CredentialBinding = {
    id: `credgrant_demo_${randomHex(8)}`,
    credential_id: credentialID,
    state: "active",
    created_at: nowISO(),
    scope: { ...scope, workload: { ...scope.workload } },
  }
  list.unshift(binding)
  demoBindings.set(credentialID, list)
  found.updated_at = binding.created_at
  return { ...binding, scope: { ...binding.scope } }
}

export function demoVerifyCredentialVersion(
  credentialID: string,
  body: { version_id: string; session_id: string; scope: CredentialBindingScope },
): CredentialVerificationResponse {
  const versions = demoVersions.get(credentialID) || []
  const version = versions.find((v) => v.id === body.version_id)
  if (!version) throw new Error("该凭据版本不存在，或凭据还没有 active 版本")
  return {
    status: "verified",
    evidence: [
      {
        status: "verified",
        resourceVersion: `rv-${Date.now().toString().slice(-6)}`,
        digest: version.payload_digest,
      },
    ],
  }
}

export function demoPromoteCredentialVersion(
  credentialID: string,
  versionID: string,
): { credential_id: string; version_id: string; promoted: boolean } {
  const found = demoCredentials.find((c) => c.id === credentialID)
  if (!found) throw new Error("凭据不存在或已删除。请刷新凭据列表")
  const versions = demoVersions.get(credentialID) || []
  const targetVer = versions.find((v) => v.id === versionID)
  if (!targetVer) throw new Error("该凭据版本不存在")
  const now = nowISO()
  for (const v of versions) {
    if (v.id === versionID) {
      v.state = "active"
      v.promoted_at = now
    } else if (v.state === "active") {
      v.state = "superseded"
    }
  }
  found.state = "active"
  found.updated_at = now
  return { credential_id: credentialID, version_id: versionID, promoted: true }
}

export function demoRevokeCredentialBinding(credentialID: string, bindingID: string): CredentialBinding {
  const list = demoBindings.get(credentialID) || []
  const idx = list.findIndex((b) => b.id === bindingID)
  if (idx < 0) throw new Error("该绑定不存在或已解除。请刷新后查看当前绑定")
  const [removed] = list.splice(idx, 1)
  return { ...removed, state: "revoked" }
}

export function demoRevokeCredential(credentialID: string): void {
  const found = demoCredentials.find((c) => c.id === credentialID)
  if (!found) throw new Error("凭据不存在或已删除。请刷新凭据列表")
  const now = nowISO()
  found.state = "revoked"
  found.updated_at = now
  for (const v of demoVersions.get(credentialID) || []) {
    v.state = "revoked"
    v.revoked_at = now
  }
  demoBindings.set(credentialID, [])
}

export function demoImportCredentialFromSecret(
  credentialID: string,
  body: SecretImportRequest,
): CredentialVersion {
  const version: CredentialVersion = {
    id: `credver_demo_${body.secret_name.replace(/[^a-z0-9]/g, "") || randomHex(6)}`,
    credential_id: credentialID,
    payload_digest: `sha256:${"0".repeat(64)}`,
    state: "staged",
    created_at: nowISO(),
  }
  const list = demoVersions.get(credentialID) || []
  list.unshift(version)
  demoVersions.set(credentialID, list)
  return { ...version }
}

export function demoCreateCredentialBundle(
  s: Session,
  input: CredentialBundleCreateInput,
): CredentialBundle {
  const name = input.name.trim()
  if (!name) throw new Error("请填写凭据组名称")
  if (input.scope === "platform" && !isEffectiveAdmin(s)) {
    throw new Error("无权限：平台凭据组仅平台管理员可创建（Forbidden）")
  }
  if (demoBundles.has(name)) {
    throw new Error("凭据组名称可能已在该归属下使用。请更换同名凭据组或刷新后核验（credential_operation_failed）")
  }
  const now = nowISO()
  const created: CredentialBundle = {
    id: `credbundle_demo_${randomHex(8)}`,
    name,
    scope: input.scope,
    state: "active",
    created_at: now,
    updated_at: now,
    items: input.credentialIDs.map((id) => ({ credential_id: id.trim() })),
  }
  demoBundles.set(name, created)
  return { ...created, items: created.items.map((it) => ({ ...it })) }
}

export function demoGetCredentialBundle(name: string): CredentialBundle | null {
  const found = demoBundles.get(name.trim())
  if (!found) return null
  return { ...found, items: found.items.map((it) => ({ ...it })) }
}
