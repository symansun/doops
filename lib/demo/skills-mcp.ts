"use client"

import type {
  MCPInspectServerResult,
  MCPSyncTargetResult,
  PlatformMCPServerRecord,
} from "../extensions/mcp-registry.ts"
import { BUILTIN_L2_MANIFESTS, builtinSkillSlugFromManifest } from "../plugins/types.ts"
import { sleep } from "./world.ts"

// ===================== 平台 Skill 仓库演示存储 =====================

export interface DemoPlatformSkill {
  slug: string
  name: string
  description: string
  scope: "system" | "custom"
  category: "inspection" | "security" | "ops"
  enabled: boolean
  skill_md: string
  files: Array<{ path: string; content: string }>
  sha256: string
  owner_id: string
  owner_name: string
  created_at_ms: number
  updated_at_ms: number
  last_run_at_ms?: number
  run_count: number
  target_mode?: "all" | "targets"
  target_bindings?: Array<{ cluster: string; instance: string }>
}

function demoSkillDigest(skillMD: string, files: Array<{ path: string; content: string }>): string {
  let hash = 2166136261
  const feed = `${skillMD}\n${files.map((f) => `${f.path}:${f.content}`).join("\n")}`
  for (let i = 0; i < feed.length; i++) {
    hash ^= feed.charCodeAt(i)
    hash = Math.imul(hash, 16777619)
  }
  const hex = (hash >>> 0).toString(16).padStart(8, "0")
  return `${hex}${(feed.length >>> 0).toString(16).padStart(8, "0")}`.repeat(4).slice(0, 64)
}

function makeSystemSeed(
  slug: string,
  name: string,
  description: string,
  category: "inspection" | "security" | "ops",
  skill_md: string,
  run_count = 12,
): DemoPlatformSkill {
  const baseMs = Date.now() - 14 * 86400_000
  return {
    slug,
    name,
    description,
    scope: "system",
    category,
    enabled: true,
    skill_md,
    files: [],
    sha256: demoSkillDigest(skill_md, []),
    owner_id: "system",
    owner_name: "system",
    created_at_ms: baseMs,
    updated_at_ms: baseMs,
    last_run_at_ms: run_count > 0 ? Date.now() - 60_000 : undefined,
    run_count,
  }
}

const DEMO_SYSTEM_SKILL_SEEDS: DemoPlatformSkill[] = BUILTIN_L2_MANIFESTS.map((manifest, idx) => {
  const slug = builtinSkillSlugFromManifest(manifest)
  const rawName = manifest.plugin.name
  const name = rawName.endsWith("Skill") ? rawName : `${rawName} Skill`
  const description = manifest.plugin.description ?? name
  const isRegistryDelivery =
    manifest.plugin.category === "delivery" &&
    (manifest.capabilities?.catalog_inputs ?? []).includes("image_registry_sources")
  const category: "inspection" | "security" | "ops" =
    manifest.plugin.category === "security"
      ? "security"
      : manifest.plugin.category === "ops" || isRegistryDelivery
        ? "ops"
        : "inspection"
  const skillMd = `---\nname: ${slug}\ndescription: ${description}\n---\n\n# ${name}\n\n${description}\n`
  return makeSystemSeed(slug, name, description, category, skillMd, 14 + ((idx * 5) % 32))
})

export const demoSkillsStore: DemoPlatformSkill[] = []

export function ensureDemoSkillsSeeded() {
  if (demoSkillsStore.length > 0) return
  for (const s of DEMO_SYSTEM_SKILL_SEEDS) {
    demoSkillsStore.push({ ...s, files: s.files.map((f) => ({ ...f })) })
  }
}

function parseDemoFrontmatter(md: string): { name: string; description: string } {
  const trimmed = md.trim()
  if (!trimmed.startsWith("---")) return { name: "", description: "" }
  const rest = trimmed.slice(3).replace(/^\r?\n/, "")
  const endIdx = rest.indexOf("\n---")
  if (endIdx < 0) return { name: "", description: "" }
  let name = ""
  let description = ""
  for (const rawLine of rest.slice(0, endIdx).split(/\r?\n/)) {
    const colon = rawLine.indexOf(":")
    if (colon <= 0) continue
    const k = rawLine.slice(0, colon).trim().toLowerCase()
    const v = rawLine.slice(colon + 1).trim().replace(/^["']|["']$/g, "")
    if (k === "name" && !name) name = v
    else if (k === "description" && !description) description = v
  }
  return { name, description }
}

export async function demoSkillsRequest(
  session: { isAdmin?: boolean; username?: string; user?: { id?: string; name?: string; is_admin?: boolean } },
  path: string,
  body?: Record<string, unknown>,
): Promise<unknown> {
  await sleep(50)
  ensureDemoSkillsSeeded()

  const userLike = session.user
  const isAdmin = Boolean(session.isAdmin || userLike?.is_admin)
  const ownerName = session.username || userLike?.name || (isAdmin ? "admin" : "ops-zhang")
  const ownerId = userLike?.id || (isAdmin ? "usr_admin01" : `usr_${ownerName}`)

  const toView = (sk: DemoPlatformSkill, includeBody: boolean) => {
    const canEdit = isAdmin || (sk.scope === "custom" && sk.owner_id === ownerId)
    const canDelete = sk.scope === "custom" && (isAdmin || sk.owner_id === ownerId)
    return {
      slug: sk.slug,
      name: sk.name,
      description: sk.description,
      scope: sk.scope,
      category: sk.category,
      enabled: sk.enabled,
      ...(includeBody ? { skill_md: sk.skill_md, files: sk.files.map((f) => ({ ...f })) } : {}),
      file_count: sk.files.length,
      sha256: sk.sha256,
      owner_id: sk.owner_id,
      owner_name: sk.owner_name,
      created_at_ms: sk.created_at_ms,
      updated_at_ms: sk.updated_at_ms,
      ...(sk.last_run_at_ms ? { last_run_at_ms: sk.last_run_at_ms } : {}),
      run_count: sk.run_count,
      can_edit: canEdit,
      can_delete: canDelete,
      target_mode: sk.target_mode ?? (sk.scope === "system" ? "all" : "targets"),
      target_bindings: sk.target_mode === "all" || (!sk.target_mode && sk.scope === "system") ? [] : (sk.target_bindings ?? []),
    }
  }

  if (body) {
    const now = Date.now()
    if (path.endsWith("/targets")) {
      const slug = decodeURIComponent(path.slice(0, -"/targets".length))
      const found = demoSkillsStore.find((s) => s.slug === slug)
      if (!found) throw new Error(`Skill 不存在：${slug}`)
      if (found.scope === "system" && !isAdmin) throw new Error("仅平台管理员可修改系统 Skill 的挂载范围")
      if (found.scope === "custom" && !isAdmin && found.owner_id !== ownerId) throw new Error("无权修改其他用户的自定义 Skill 挂载策略")
      const mode = body.target_mode === "all" ? "all" : "targets"
      if (mode === "all" && !isAdmin) throw new Error("仅平台管理员可将 Skill 挂载范围设为全部 Agent")
      const nextTargets =
        mode === "all"
          ? []
          : Array.isArray(body.targets)
            ? (body.targets as Array<{ cluster: string; instance: string }>).map((t) => ({ cluster: t.cluster, instance: t.instance }))
            : []
      const prevMode = found.target_mode ?? (found.scope === "system" ? "all" : "targets")
      const prevTargets = found.target_bindings ?? []
      found.target_mode = mode
      found.target_bindings = nextTargets
      found.updated_at_ms = now
      const prevSet = new Set(prevTargets.map((t) => `${t.cluster}/${t.instance}`))
      const nextSet = new Set(nextTargets.map((t) => `${t.cluster}/${t.instance}`))
      const results: Array<{ cluster: string; instance: string; action: "mount" | "unmount"; synced_count: number; status: "ok" | "offline"; detail: string }> = []
      const pool =
        mode === "all"
          ? [
              { cluster: "prod-cn", instance: "web-01" },
              { cluster: "prod-cn", instance: "web-02" },
            ]
          : nextTargets
      for (const t of pool) {
        const offline = t.cluster === "staging" && t.instance === "db-01"
        results.push({
          cluster: t.cluster,
          instance: t.instance,
          action: "mount",
          synced_count: offline ? 0 : 1,
          status: offline ? "offline" : "ok",
          detail: offline ? "目标 Agent 当前离线，上线重连后将自动挂载" : `已挂载至 /root/.agent/skills/${slug}`,
        })
      }
      if (mode === "targets" && prevMode === "targets") {
        for (const t of prevTargets) {
          const k = `${t.cluster}/${t.instance}`
          if (!nextSet.has(k) && prevSet.has(k)) {
            const offline = t.cluster === "staging" && t.instance === "db-01"
            results.push({
              cluster: t.cluster,
              instance: t.instance,
              action: "unmount",
              synced_count: 0,
              status: offline ? "offline" : "ok",
              detail: offline ? "目标 Agent 当前离线，上线重连后将自动卸载" : `已从 Agent 卸载 /root/.agent/skills/${slug}`,
            })
          }
        }
      }
      return { skill: toView(found, false), target_mode: mode, targets: nextTargets, results }
    }

    const action = String(body.action || "upsert")
    if (action === "upsert") {
      const slug = String(body.slug || "").trim().toLowerCase()
      if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(slug)) {
        throw new Error("Skill 标识（slug）仅允许小写字母、数字和短横线，且需以字母或数字开头")
      }
      const skillMD = String(body.skill_md || "").trim()
      if (!skillMD) throw new Error("SKILL.md 正文不能为空")
      const files = Array.isArray(body.files)
        ? (body.files as Array<{ path?: string; content?: string }>)
            .map((f) => ({ path: String(f.path || "").trim().replace(/^\/+/, ""), content: String(f.content || "") }))
            .filter((f) => f.path && !f.path.includes("..") && f.path.toLowerCase() !== "skill.md")
        : []
      const existing = demoSkillsStore.find((s) => s.slug === slug)
      const requestedScope = body.scope === "system" ? "system" : "custom"
      if (existing) {
        if (existing.scope === "system" && !isAdmin) throw new Error("仅平台管理员可修改系统 Skill")
        if (existing.scope === "custom" && !isAdmin && existing.owner_id !== ownerId) throw new Error("仅创建人或平台管理员可编辑该自定义 Skill")
      } else if (requestedScope === "system" && !isAdmin) {
        throw new Error("仅平台管理员可创建系统 Skill")
      }
      const fm = parseDemoFrontmatter(skillMD)
      const name = String(body.name || "").trim() || fm.name || existing?.name || slug
      const description = String(body.description || "").trim() || fm.description || existing?.description || ""
      const category = (["inspection", "security", "ops"].includes(String(body.category)) ? body.category : existing?.category || "inspection") as DemoPlatformSkill["category"]
      const scope: "system" | "custom" = existing ? existing.scope : requestedScope
      const next: DemoPlatformSkill = {
        slug,
        name,
        description,
        scope,
        category,
        enabled: body.enabled !== undefined ? Boolean(body.enabled) : existing ? existing.enabled : true,
        skill_md: skillMD,
        files,
        sha256: demoSkillDigest(skillMD, files),
        owner_id: existing ? existing.owner_id : scope === "system" ? "system" : ownerId,
        owner_name: existing ? existing.owner_name : scope === "system" ? "system" : ownerName,
        created_at_ms: existing ? existing.created_at_ms : now,
        updated_at_ms: now,
        last_run_at_ms: existing?.last_run_at_ms,
        run_count: existing?.run_count ?? 0,
      }
      const idx = demoSkillsStore.findIndex((s) => s.slug === slug)
      if (idx >= 0) demoSkillsStore[idx] = next
      else demoSkillsStore.unshift(next)
      return { skill: toView(next, true) }
    }

    if (action === "toggle") {
      const slug = String(body.slug || "").trim()
      const found = demoSkillsStore.find((s) => s.slug === slug)
      if (!found) throw new Error(`Skill 不存在：${slug}`)
      if (found.scope === "system" && !isAdmin) throw new Error("仅平台管理员可启停系统 Skill")
      if (found.scope === "custom" && !isAdmin && found.owner_id !== ownerId) throw new Error("无权操作他人创建的自定义 Skill")
      found.enabled = Boolean(body.enabled)
      found.updated_at_ms = now
      return { skill: toView(found, false) }
    }

    if (action === "delete") {
      const slug = String(body.slug || "").trim()
      const idx = demoSkillsStore.findIndex((s) => s.slug === slug)
      if (idx < 0) throw new Error(`Skill 不存在：${slug}`)
      const found = demoSkillsStore[idx]
      if (found.scope === "system") throw new Error("系统内置 Skill 不允许删除，可改为禁用或编辑后恢复默认")
      if (!isAdmin && found.owner_id !== ownerId) throw new Error("仅创建人或平台管理员可删除该自定义 Skill")
      demoSkillsStore.splice(idx, 1)
      return { deleted: slug }
    }

    if (action === "reset_system") {
      if (!isAdmin) throw new Error("仅平台管理员可重置系统内置 Skill")
      const slug = String(body.slug || "").trim()
      const seed = DEMO_SYSTEM_SKILL_SEEDS.find((s) => s.slug === slug)
      if (!seed) throw new Error(`未找到系统内置 Skill 模板：${slug}`)
      const idx = demoSkillsStore.findIndex((s) => s.slug === slug)
      const restored: DemoPlatformSkill = {
        ...seed,
        files: [],
        updated_at_ms: now,
        run_count: idx >= 0 ? demoSkillsStore[idx].run_count : seed.run_count,
        last_run_at_ms: idx >= 0 ? demoSkillsStore[idx].last_run_at_ms : seed.last_run_at_ms,
      }
      if (idx >= 0) demoSkillsStore[idx] = restored
      else demoSkillsStore.push(restored)
      return { skill: toView(restored, true) }
    }

    if (action === "sync") {
      const slug = String(body.slug || "").trim()
      const count = slug ? (demoSkillsStore.some((s) => s.slug === slug) ? 1 : 0) : demoSkillsStore.filter((s) => s.enabled).length
      const reqTargets = Array.isArray(body.targets) ? (body.targets as Array<{ cluster: string; instance: string }>) : []
      const pool =
        reqTargets.length > 0
          ? reqTargets.map((t) => ({
              cluster: t.cluster,
              instance: t.instance,
              online: !(t.cluster === "staging" && t.instance === "db-01"),
            }))
          : [
              { cluster: "prod-cn", instance: "web-01", online: true },
              { cluster: "prod-cn", instance: "web-02", online: true },
              { cluster: "staging", instance: "db-01", online: false },
            ]
      return {
        results: pool.map((t) =>
          t.online
            ? { cluster: t.cluster, instance: t.instance, synced_count: count, status: "ok", detail: `已同步 ${count} 个 Skill 至 /root/.agent/skills/` }
            : { cluster: t.cluster, instance: t.instance, synced_count: 0, status: "offline", detail: "目标 Agent 当前离线" },
        ),
      }
    }

    throw new Error(`不支持的 Skill 操作：${action}`)
  }

  const [cleanPath, queryStr = ""] = path.split("?")
  const params = new URLSearchParams(queryStr)
  if (cleanPath && cleanPath !== "") {
    const slug = decodeURIComponent(cleanPath)
    const found = demoSkillsStore.find((s) => s.slug === slug)
    if (!found) throw new Error(`Skill 不存在：${slug}`)
    return { skill: toView(found, true) }
  }

  const scopeFilter = params.get("scope") || ""
  const categoryFilter = params.get("category") || ""
  const includeBody = params.get("include_body") === "1" || params.get("include_body") === "true"
  const list = demoSkillsStore
    .filter((s) => (!scopeFilter || s.scope === scopeFilter) && (!categoryFilter || s.category === categoryFilter))
    .map((s) => toView(s, includeBody))
  return { skills: list }
}

// ===================== 平台 MCP Registry 内存态交互存储 =====================

const demoMcpServers: PlatformMCPServerRecord[] = [
  {
    slug: "doops",
    name: "DoOps Core Attested MCP",
    description: "内置资产检索、巡检读取、持久化文件库与受控 Helm 签名回执工具服务",
    scope: "system",
    transport: "stdio",
    command: "/usr/local/bin/doops-mcp",
    enabled: true,
    auto_start: true,
    tool_timeout_secs: 120,
    read_tools: ["mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_file_read"],
    apply_tools: ["mcp_doops_helm"],
    last_probe_status: "ok",
    last_latency_ms: 18,
    tools: [
      { name: "mcp_doops_inventory_search", description: "授权范围内只读检索资产与凭据元数据（零明文密钥）" },
      { name: "mcp_doops_monitor_read", description: "只读查询巡检概览、历史产物与脱敏告警明细" },
      { name: "mcp_doops_file_read", description: "读取持久化文件库 /data/doops/files 运维文档" },
      { name: "mcp_doops_helm", description: "仅 --apply 模式开放的验签 Helm 发布与回读工具" },
    ],
    owner_id: "system",
    owner_name: "系统内置",
    created_at_ms: 1764000000000,
    updated_at_ms: 1764000000000,
    can_edit: false,
    can_delete: false,
  },
  {
    slug: "kubernetes-mcp-server",
    name: "Kubernetes Read-Only MCP",
    description: "开源 containers/kubernetes-mcp-server 只读集群观测（严格禁读 Secret 与 TokenRequest）",
    scope: "system",
    transport: "stdio",
    command: "/usr/local/bin/kubernetes-mcp-server",
    args: ["--read-only"],
    target_modes: ["kubernetes"],
    enabled: true,
    auto_start: true,
    tool_timeout_secs: 90,
    last_probe_status: "ok",
    last_latency_ms: 29,
    tools: [
      { name: "mcp_k8s_resources_list", description: "只读列举 Pod / Deployment / Event 等非秘密资源" },
      { name: "mcp_k8s_pods_log", description: "只读拉取容器尾部标准输出日志" },
    ],
    owner_id: "system",
    owner_name: "系统内置",
    created_at_ms: 1764000000000,
    updated_at_ms: 1764000000000,
    can_edit: false,
    can_delete: false,
  },
]

export async function demoMCPRequest(body?: Record<string, unknown>): Promise<unknown> {
  await sleep(55)
  const toProbeResults = (): MCPInspectServerResult[] =>
    demoMcpServers
      .filter((s) => s.enabled)
      .map((s) => ({
        name: s.slug,
        builtin: s.scope === "system",
        transport: s.transport,
        command: s.command,
        args: s.args,
        url: s.url,
        auto_start: s.auto_start,
        tool_timeout_secs: s.tool_timeout_secs,
        status: "ok",
        latency_ms: s.last_latency_ms ?? 24,
        server_info: { name: s.name, version: "1.0.0" },
        tools: s.tools.map((t) => ({ ...t })),
        env_keys: s.env_keys,
        header_keys: s.header_keys,
      }))

  if (!body) {
    return {
      servers: demoMcpServers.map((s) => ({ ...s, tools: s.tools.map((t) => ({ ...t })) })),
      agent_servers: toProbeResults(),
    }
  }

  const action = String(body.action || "")
  const now = Date.now()
  if (action === "upsert") {
    const slug = String(body.slug || "").trim().toLowerCase()
    if (!slug) throw new Error("MCP 标识不能为空")
    const envKeys = body.env && typeof body.env === "object" ? Object.keys(body.env as object).sort() : undefined
    const headerKeys = body.headers && typeof body.headers === "object" ? Object.keys(body.headers as object).sort() : undefined
    const existing = demoMcpServers.find((s) => s.slug === slug)
    if (existing?.scope === "system") throw new Error("系统内置 MCP 服务不允许覆盖")
    const record: PlatformMCPServerRecord = {
      slug,
      name: String(body.name || slug),
      description: String(body.description || "自定义扩展 MCP 工具服务（敏感环境变量已脱敏存储）"),
      scope: "custom",
      transport: (body.transport as "stdio" | "http" | "sse") || "http",
      command: body.command ? String(body.command) : undefined,
      args: Array.isArray(body.args) ? (body.args as string[]) : undefined,
      url: body.url ? String(body.url) : undefined,
      env_keys: envKeys,
      header_keys: headerKeys,
      enabled: body.enabled !== false,
      auto_start: body.auto_start !== false,
      tool_timeout_secs: Number(body.tool_timeout_secs || 60),
      target_modes: Array.isArray(body.target_modes) ? (body.target_modes as string[]) : undefined,
      read_tools: Array.isArray(body.read_tools) ? (body.read_tools as string[]) : undefined,
      apply_tools: Array.isArray(body.apply_tools) ? (body.apply_tools as string[]) : undefined,
      last_probe_status: "ok",
      last_latency_ms: 34,
      tools: [{ name: `${slug}_query`, description: "自定义 MCP 只读查询工具" }],
      owner_id: "usr_admin01",
      owner_name: "admin",
      created_at_ms: existing?.created_at_ms ?? now,
      updated_at_ms: now,
      can_edit: true,
      can_delete: true,
    }
    const idx = demoMcpServers.findIndex((s) => s.slug === slug)
    if (idx >= 0) demoMcpServers[idx] = record
    else demoMcpServers.push(record)
    return { server: record }
  }

  if (action === "toggle") {
    const slug = String(body.slug || "")
    const found = demoMcpServers.find((s) => s.slug === slug)
    if (!found) throw new Error(`MCP 服务不存在：${slug}`)
    found.enabled = Boolean(body.enabled)
    found.updated_at_ms = now
    return { server: { ...found } }
  }

  if (action === "delete") {
    const slug = String(body.slug || "")
    const idx = demoMcpServers.findIndex((s) => s.slug === slug)
    if (idx < 0) throw new Error(`MCP 服务不存在：${slug}`)
    if (demoMcpServers[idx].scope === "system") throw new Error("系统内置 MCP 服务不允许删除")
    demoMcpServers.splice(idx, 1)
    return { deleted: slug }
  }

  if (action === "sync") {
    const enabledCount = demoMcpServers.filter((s) => s.enabled).length
    const results: MCPSyncTargetResult[] = [
      { cluster: "prod-cn", instance: "web-01", status: "ok", synced_count: enabledCount, total_servers: demoMcpServers.length, probe_results: toProbeResults() },
      { cluster: "prod-cn", instance: "web-02", status: "ok", synced_count: enabledCount, total_servers: demoMcpServers.length, probe_results: toProbeResults() },
    ]
    return { results }
  }

  if (action === "probe") {
    const target = (body.target as { cluster: string; instance: string } | undefined) || { cluster: "prod-cn", instance: "web-01" }
    return {
      target,
      probe_results: toProbeResults(),
      servers: demoMcpServers.map((s) => ({ ...s })),
    }
  }

  return { servers: demoMcpServers.map((s) => ({ ...s })) }
}
