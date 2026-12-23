export type KBScope = "global" | "cluster" | "target"
export type KBCategory = "runbook" | "postmortem" | "architecture" | "baseline" | "general"
export type KBStatus = "active" | "trashed"

export interface KBDocument {
  id: string
  scope: KBScope
  cluster?: string
  instance?: string
  path: string
  title: string
  category: KBCategory
  tags: string[]
  content?: string
  summary: string
  size_bytes: number
  status: KBStatus
  revision: number
  created_by: string
  created_by_name?: string
  updated_by: string
  updated_by_name?: string
  created_at: string
  updated_at: string
  trashed_at?: string
  trashed_by?: string
  source_session_id?: string
  snippet?: string
  score?: number
}

export interface KBUsageSummary {
  documents: number
  trashed: number
  bytes: number
  max_document: number
}

export interface KBListResponse {
  storage: string
  persistent: boolean
  can_write_global: boolean
  total: number
  usage: KBUsageSummary
  documents: KBDocument[]
}

export interface KBListQuery {
  scope?: "all" | KBScope
  cluster?: string
  instance?: string
  category?: "" | KBCategory
  tag?: string
  q?: string
  status?: "active" | "trashed" | "all"
  limit?: number
}

export interface KBCreateInput {
  scope: KBScope
  cluster?: string
  instance?: string
  path: string
  title?: string
  category?: KBCategory
  tags?: string[]
  content: string
  source_session_id?: string
  upsert?: boolean
}

export interface KBUpdateInput {
  path?: string
  title?: string
  category?: KBCategory
  tags?: string[]
  content?: string
  expected_revision?: number
}

export const KB_MAX_BYTES = 1 << 20

export const KB_SCOPE_LABELS: Record<KBScope, string> = {
  global: "全局共享",
  cluster: "当前集群",
  target: "当前目标",
}

export const KB_CATEGORY_LABELS: Record<KBCategory, string> = {
  runbook: "运行手册",
  postmortem: "故障复盘",
  architecture: "架构说明",
  baseline: "基线白名单",
  general: "通用文档",
}

export class KBAPIError extends Error {
  status: number
  code: string
  currentRevision?: number

  constructor(message: string, status: number, code = "kb_request_failed", currentRevision?: number) {
    super(message)
    this.name = "KBAPIError"
    this.status = status
    this.code = code
    this.currentRevision = currentRevision
  }
}

export function normalizeKBPathInput(raw: string): { path?: string; error?: string } {
  let value = raw.trim()
  if (!value) {
    return { error: "请填写文档路径或名称" }
  }
  if (!/\.md$/i.test(value)) {
    value += ".md"
  }
  if (value.length > 240) {
    return { error: "文档路径过长（最多 240 字符）" }
  }
  if (value.includes("\\") || value.includes("\u0000")) {
    return { error: "文档路径包含非法字符" }
  }
  if (value.startsWith("/") || value.endsWith("/")) {
    return { error: "文档路径不能以 / 开头或结尾" }
  }
  const segments = value.split("/")
  if (segments.length > 2) {
    return { error: "文档路径最多支持一层目录（例如 postmortems/2026-12-23.md）" }
  }
  for (const seg of segments) {
    if (!seg || seg === "." || seg === ".." || seg !== seg.trim() || seg.startsWith(".")) {
      return { error: `文档路径分段不合法：${seg || "空分段"}` }
    }
  }
  const fileName = segments[segments.length - 1]
  const stem = fileName.replace(/\.md$/i, "")
  if (!stem || stem === "." || stem === ".." || stem !== stem.trim()) {
    return { error: "文档文件名不能为空" }
  }
  return { path: segments.join("/") }
}

export function parseTagsInput(raw: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of raw.split(/[,，\s]+/)) {
    const tag = part.trim()
    if (!tag) continue
    const key = tag.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    out.push(tag)
    if (out.length >= 16) break
  }
  return out
}

export function formatKBScopeTag(doc: Pick<KBDocument, "scope" | "cluster" | "instance">): string {
  if (doc.scope === "global") return "全局"
  if (doc.scope === "cluster") return doc.cluster ? `集群 · ${doc.cluster}` : "集群"
  if (doc.cluster && doc.instance) return `${doc.cluster}/${doc.instance}`
  return "当前目标"
}

async function parseKBResponse<T>(res: Response): Promise<T> {
  const text = await res.text()
  let parsed: Record<string, unknown> | null = null
  if (text.trim()) {
    try {
      parsed = JSON.parse(text) as Record<string, unknown>
    } catch {
      parsed = null
    }
  }
  if (!res.ok) {
    const msg =
      (parsed && typeof parsed.message === "string" && parsed.message) ||
      (parsed && typeof parsed.error === "string" && parsed.error) ||
      text.trim() ||
      `知识库请求失败（HTTP ${res.status}）`
    const code = (parsed && typeof parsed.code === "string" && parsed.code) || (parsed && typeof parsed.error === "string" && parsed.error) || "kb_request_failed"
    const currentRevision =
      parsed && typeof parsed.current_revision === "number" ? parsed.current_revision : undefined
    throw new KBAPIError(msg, res.status, code, currentRevision)
  }
  return (parsed ?? {}) as T
}

export async function listKnowledgeDocs(query: KBListQuery = {}, signal?: AbortSignal): Promise<KBListResponse> {
  const params = new URLSearchParams()
  if (query.scope && query.scope !== "all") params.set("scope", query.scope)
  if (query.cluster) params.set("cluster", query.cluster)
  if (query.instance) params.set("instance", query.instance)
  if (query.category) params.set("category", query.category)
  if (query.tag) params.set("tag", query.tag)
  if (query.q?.trim()) params.set("q", query.q.trim())
  if (query.status) params.set("status", query.status)
  if (query.limit && query.limit > 0) params.set("limit", String(query.limit))
  const qs = params.toString()
  const res = await fetch(`/api/kb${qs ? `?${qs}` : ""}`, {
    method: "GET",
    cache: "no-store",
    signal,
  })
  return parseKBResponse<KBListResponse>(res)
}

export async function getKnowledgeDoc(id: string, signal?: AbortSignal): Promise<KBDocument> {
  const res = await fetch(`/api/kb/${encodeURIComponent(id)}`, {
    method: "GET",
    cache: "no-store",
    signal,
  })
  return parseKBResponse<KBDocument>(res)
}

export async function createKnowledgeDoc(input: KBCreateInput): Promise<KBDocument> {
  const res = await fetch("/api/kb", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  })
  return parseKBResponse<KBDocument>(res)
}

export async function updateKnowledgeDoc(id: string, input: KBUpdateInput): Promise<KBDocument> {
  const res = await fetch(`/api/kb/${encodeURIComponent(id)}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  })
  return parseKBResponse<KBDocument>(res)
}

export async function deleteKnowledgeDoc(id: string, permanent = false): Promise<{ ok: boolean; permanent: boolean; document: KBDocument }> {
  const suffix = permanent ? "?permanent=true" : ""
  const res = await fetch(`/api/kb/${encodeURIComponent(id)}${suffix}`, {
    method: "DELETE",
  })
  return parseKBResponse<{ ok: boolean; permanent: boolean; document: KBDocument }>(res)
}

export async function restoreKnowledgeDoc(id: string, newPath?: string): Promise<KBDocument> {
  const res = await fetch(`/api/kb/${encodeURIComponent(id)}/restore`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(newPath ? { path: newPath } : {}),
  })
  return parseKBResponse<KBDocument>(res)
}
