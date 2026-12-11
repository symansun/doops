import { createHash, randomUUID } from "node:crypto"
import { mkdir, readdir, readFile, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { basename, join } from "node:path"
import { AgentGatewayError } from "./agent-gateway-rpc"

export const MAX_AGENT_ATTACHMENT_BYTES = 25 * 1024 * 1024
const ATTACHMENT_TTL_MS = 30 * 60 * 1000
const MAX_PENDING_ATTACHMENTS_PER_SCOPE = 4
const MAX_PENDING_BYTES_PER_SCOPE = 100 * 1024 * 1024
const ATTACHMENT_DIR = join(tmpdir(), "doops-agent-attachments")

export interface AgentAttachmentScope {
  gateway: string
  token: string
  cluster: string
  instance: string
  sessionId: string
  clientHeaders?: Record<string, string>
}

export interface AgentAttachmentReference {
  id: string
  name: string
  mediaType: string
  bytes: number
}

interface StoredAgentAttachment extends AgentAttachmentReference {
  scopeKey: string
  path: string
  createdAt: number
}

const attachments = new Map<string, StoredAgentAttachment>()
const attachmentMetrics = {
  stored: 0,
  consumed: 0,
  expired: 0,
  orphansRemoved: 0,
  removeFailures: 0,
  readFailures: 0,
}
let attachmentNow = () => Date.now()

export function agentAttachmentMetricsSnapshot(): Readonly<typeof attachmentMetrics> {
  return { ...attachmentMetrics }
}

export function setAgentAttachmentClockForTest(clock: (() => number) | null): void {
  attachmentNow = clock ?? (() => Date.now())
}

export async function requireVisibleAgentAttachmentTarget(scope: AgentAttachmentScope, signal: AbortSignal): Promise<void> {
  if (!scope.gateway || !scope.token) throw new AgentGatewayError("未建立 Gateway 会话", 401)
  let response: Response
  try {
    response = await fetch(`${scope.gateway}/v1/targets`, {
      headers: { ...(scope.clientHeaders || {}), Authorization: `Bearer ${scope.token}` },
      cache: "no-store", redirect: "manual", signal,
    })
  } catch {
    throw new AgentGatewayError("无法验证 Gateway 目标访问权限", 502)
  }
  if (!response.ok) {
    throw new AgentGatewayError("Gateway 拒绝附件上传", response.status === 401 || response.status === 403 ? response.status : 502)
  }
  let data: unknown
  try { data = await response.json() } catch { throw new AgentGatewayError("Gateway 目标列表无效", 502) }
  if (!data || typeof data !== "object" || !("targets" in data) || !Array.isArray(data.targets)) {
    throw new AgentGatewayError("Gateway 目标列表无效", 502)
  }
  if (!data.targets.some((target) => target?.cluster === scope.cluster && target?.instance === scope.instance)) {
    throw new AgentGatewayError("无权访问该附件目标", 403)
  }
}

export function agentAttachmentScopeKey(scope: AgentAttachmentScope): string {
  const tokenDigest = createHash("sha256").update(scope.token).digest("hex")
  return JSON.stringify([scope.gateway, tokenDigest, scope.cluster, scope.instance, scope.sessionId])
}

export async function storeAgentAttachment(
  scope: AgentAttachmentScope,
  input: { name: string; mediaType: string; bytes: Uint8Array },
): Promise<AgentAttachmentReference> {
  await pruneExpiredAgentAttachments()
  if (input.bytes.byteLength === 0) throw new Error("附件不能为空")
  if (input.bytes.byteLength > MAX_AGENT_ATTACHMENT_BYTES) throw new Error("附件超过 25 MiB 限制")

  const scopeKey = agentAttachmentScopeKey(scope)
  const pending = [...attachments.values()].filter((record) => record.scopeKey === scopeKey)
  if (pending.length >= MAX_PENDING_ATTACHMENTS_PER_SCOPE || pending.reduce((total, record) => total + record.bytes, 0) + input.bytes.byteLength > MAX_PENDING_BYTES_PER_SCOPE) {
    throw new Error("当前会话最多保留 4 个待发送附件或 100 MiB")
  }

  const id = `att_${randomUUID().replaceAll("-", "")}`
  const name = safeFilename(input.name)
  const mediaType = safeMediaType(input.mediaType)
  const path = join(ATTACHMENT_DIR, id)
  await mkdir(ATTACHMENT_DIR, { recursive: true, mode: 0o700 })
  await writeFile(path, input.bytes, { mode: 0o600 })
  attachments.set(id, {
    id,
    name,
    mediaType,
    bytes: input.bytes.byteLength,
    scopeKey,
    path,
    createdAt: attachmentNow(),
  })
  attachmentMetrics.stored += 1
  return { id, name, mediaType, bytes: input.bytes.byteLength }
}

export async function consumeAgentAttachment(
  scope: AgentAttachmentScope,
  id: string,
): Promise<AgentAttachmentReference & { base64Data: string }> {
  await pruneExpiredAgentAttachments()
  const record = attachments.get(id)
  if (!record || record.scopeKey !== agentAttachmentScopeKey(scope)) {
    throw new Error("附件不存在或已过期")
  }
  let bytes: Buffer
  try {
    bytes = await readFile(record.path)
  } catch (error) {
    attachmentMetrics.readFailures += 1
    throw error
  }
  await removeStoredAttachment(record, "consumed")
  attachmentMetrics.consumed += 1
  return { id: record.id, name: record.name, mediaType: record.mediaType, bytes: record.bytes, base64Data: bytes.toString("base64") }
}

async function pruneExpiredAgentAttachments(): Promise<void> {
  const cutoff = attachmentNow() - ATTACHMENT_TTL_MS
  for (const record of [...attachments.values()]) {
    if (record.createdAt < cutoff) await removeStoredAttachment(record, "expired")
  }
  await removeOrphanAttachmentFiles(cutoff)
}

async function removeOrphanAttachmentFiles(cutoff: number): Promise<void> {
  let names: string[]
  try {
    names = await readdir(ATTACHMENT_DIR)
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return
    throw error
  }
  const live = new Set([...attachments.values()].map((record) => basename(record.path)))
  for (const name of names) {
    if (!name.startsWith("att_") || live.has(name)) continue
    const path = join(ATTACHMENT_DIR, name)
    try {
      const info = await stat(path)
      if (info.mtimeMs >= cutoff) continue
      await rm(path, { force: true })
      attachmentMetrics.orphansRemoved += 1
    } catch {
      attachmentMetrics.removeFailures += 1
    }
  }
}

async function removeStoredAttachment(record: StoredAgentAttachment, reason: "consumed" | "expired"): Promise<void> {
  try {
    await rm(record.path, { force: true })
  } catch {
    attachmentMetrics.removeFailures += 1
    throw new Error("附件清理失败，请重试")
  }
  attachments.delete(record.id)
  if (reason === "expired") attachmentMetrics.expired += 1
}

function safeFilename(value: string): string {
  const name = basename(value || "attachment").replace(/[\u0000-\u001f\u007f]/g, "_").trim()
  return (name || "attachment").slice(0, 255)
}

function safeMediaType(value: string): string {
  const mediaType = (value || "application/octet-stream").trim()
  if (!mediaType || mediaType.length > 255 || /[\u0000-\u001f\u007f]/.test(mediaType)) return "application/octet-stream"
  return mediaType
}
