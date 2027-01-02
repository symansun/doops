import { isDemoRuntimeActive } from "../demo/world.ts"
import { consoleFetch } from "../core/network-error.ts"
import type { TerminalFetch, TerminalPayload } from "../terminal/terminal-transport.ts"

export const DEFAULT_SFTP_MAX_BYTES = 512 * 1024
export const DEFAULT_SSH_PORT = 22
export const DEFAULT_TERMINAL_COLS = 100
export const DEFAULT_TERMINAL_ROWS = 30

export type MachineHostKeyMode = "warn" | "strict"

export interface MachineRelayTarget {
  cluster: string
  instance: string
}

export interface MachineSSHCredentialInfo {
  credential_id: string
  credential_name?: string
  credential_state?: string
  ssh_port?: number
  username?: string
  grant_ready?: boolean
}

export interface MachineSSHRecord {
  asset_id?: string
  id?: string
  name?: string
  address?: string
  ip?: string
  hostname?: string
  cluster?: string
  instance?: string
  relay_target?: MachineRelayTarget | null
  ssh_port?: number
  ssh_user?: string
  ssh_credential?: MachineSSHCredentialInfo | null
  tags?: string[]
}

export interface MachineSSHAvailability {
  ok: boolean
  reason?: string
}

export interface MachineSSHJumpHop {
  host: string
  port: number
  username?: string
  machine_id?: string
  credential_ref?: string
  strict_host_key: "accept-new"
  host_key_mode: MachineHostKeyMode
}

export interface MachineSSHTerminalOpenArgs {
  session_id: string
  op: "open"
  cols: number
  rows: number
  machine_id?: string
  ssh_host?: string
  ssh_port: number
  ssh_username?: string
  ssh_strict_host_key: "accept-new"
  ssh_host_key_mode: MachineHostKeyMode
  ssh_jump_hops?: MachineSSHJumpHop[]
}

export interface SFTPEntry {
  name: string
  path: string
  size: number
  mode: string
  mod_time: string
  is_dir: boolean
  is_symlink: boolean
}

export interface SFTPListResult {
  path: string
  entries: SFTPEntry[]
  truncated: boolean
}

export interface SFTPReadResult {
  path: string
  size: number
  truncated: boolean
  is_binary: boolean
  text: string
  content_base64: string
}

export interface MachineSSHErrorInfo {
  code?: string
  message: string
  hint: string
}

export class MachineSSHError extends Error {
  code?: string
  status?: number
  hint: string

  constructor(message: string, opts: { code?: string; status?: number; hint?: string } = {}) {
    super(message)
    this.name = "MachineSSHError"
    this.code = opts.code
    this.status = opts.status
    this.hint = opts.hint ?? message
  }
}

export function resolveMachineId(machine: MachineSSHRecord | null | undefined): string {
  if (!machine) return ""
  const id = (machine.asset_id ?? machine.id ?? "").trim()
  return id
}

export function resolveMachineRelayTarget(machine: MachineSSHRecord | null | undefined): MachineRelayTarget | null {
  if (!machine) return null
  const cluster = (machine.relay_target?.cluster ?? machine.cluster ?? "").trim()
  const instance = (machine.relay_target?.instance ?? machine.instance ?? "").trim()
  if (!cluster || !instance) return null
  return { cluster, instance }
}

export function resolveMachineSSHHost(machine: MachineSSHRecord | null | undefined): string {
  if (!machine) return ""
  return (machine.address ?? machine.ip ?? machine.hostname ?? "").trim()
}

export function resolveMachineSSHPort(machine: MachineSSHRecord | null | undefined): number {
  const raw = machine?.ssh_credential?.ssh_port ?? machine?.ssh_port ?? DEFAULT_SSH_PORT
  if (typeof raw === "number" && Number.isInteger(raw) && raw >= 1 && raw <= 65535) {
    return raw
  }
  return DEFAULT_SSH_PORT
}

export function resolveMachineSSHUser(machine: MachineSSHRecord | null | undefined): string {
  if (!machine) return ""
  const fromManaged = machine.ssh_credential?.username?.trim()
  if (fromManaged) return fromManaged
  const fromField = machine.ssh_user?.trim()
  return fromField || ""
}

export function formatMachineSSHEndpoint(
  machine: MachineSSHRecord | null | undefined,
  fallbackHost = "",
): string {
  const user = resolveMachineSSHUser(machine)
  const host = resolveMachineSSHHost(machine) || fallbackHost
  const port = resolveMachineSSHPort(machine)
  return `${user ? `${user}@` : ""}${host}:${port}`
}

export function canOpenMachineSSH(machine: MachineSSHRecord | null | undefined): MachineSSHAvailability {
  if (!machine) {
    return { ok: false, reason: "未选择目标机器" }
  }
  const relay = resolveMachineRelayTarget(machine)
  if (!relay) {
    return { ok: false, reason: "该机器尚未绑定中转 Agent（cluster/instance），无法发起 SSH 会话" }
  }

  const cred = machine.ssh_credential
  if (cred?.credential_id) {
    if (cred.credential_state && cred.credential_state !== "active") {
      return {
        ok: false,
        reason: `绑定的受管 SSH 凭据状态异常（${cred.credential_state}），请先在左侧「凭据」中恢复或重新绑定`,
      }
    }
    if (cred.grant_ready === false) {
      return {
        ok: false,
        reason: "绑定的受管 SSH 凭据尚未对当前中转 Agent 完成授权",
      }
    }
    return { ok: true }
  }

  const host = resolveMachineSSHHost(machine)
  if (host) {
    return { ok: true }
  }

  return {
    ok: false,
    reason: "该机器未绑定受管 SSH 凭据，且未配置管理地址（IP 或主机名）",
  }
}

const NON_SSH_MACHINE_TAGS = new Set(["os=windows", "os=network-device", "inactive"])

/**
 * Stricter UI gate for showing list-row SSH/SFTP/SSH-inspect actions:
 * requires an active managed SSH credential AND excludes
 * Windows, network devices, and inactive assets so operators never click dead buttons.
 */
export function canShowMachineSSHActions(machine: MachineSSHRecord | null | undefined): MachineSSHAvailability {
  const base = canOpenMachineSSH(machine)
  if (!base.ok || !machine) return base
  const tags = (machine.tags ?? []).map((t) => t.trim().toLowerCase())
  if (tags.includes("inactive")) {
    return { ok: false, reason: "该机器已标记为停用（inactive）" }
  }
  if (tags.includes("os=windows")) {
    return { ok: false, reason: "Windows 主机不支持 Linux SSH 终端与巡检" }
  }
  if (tags.includes("os=network-device")) {
    return { ok: false, reason: "网络设备不支持标准 SSH 终端与文件浏览" }
  }
  const hasCred = Boolean(machine.ssh_credential?.credential_id)
  if (!hasCred) {
    return { ok: false, reason: "尚未绑定受管 SSH 凭据，请先在详情中绑定" }
  }
  if (tags.some((t) => NON_SSH_MACHINE_TAGS.has(t))) {
    return { ok: false, reason: "当前资产类型不支持 SSH 操作" }
  }
  return { ok: true }
}

export function listJumpHostCandidates(
  machine: MachineSSHRecord,
  machines: readonly MachineSSHRecord[],
): MachineSSHRecord[] {
  const relay = resolveMachineRelayTarget(machine)
  if (!relay) return []
  const selfId = resolveMachineId(machine)
  return machines.filter((candidate) => {
    const candidateId = resolveMachineId(candidate)
    if (selfId && candidateId && candidateId === selfId) return false
    const candRelay = resolveMachineRelayTarget(candidate)
    if (!candRelay || candRelay.cluster !== relay.cluster || candRelay.instance !== relay.instance) {
      return false
    }
    if (!resolveMachineSSHHost(candidate)) return false
    return canOpenMachineSSH(candidate).ok
  })
}

function clampDim(value: number | undefined, fallback: number, min: number, max: number): number {
  if (typeof value !== "number" || !Number.isFinite(value)) return fallback
  return Math.max(min, Math.min(max, Math.floor(value)))
}

export function buildMachineSSHTerminalOpenArgs(input: {
  sessionId: string
  machine: MachineSSHRecord
  cols?: number
  rows?: number
  jumpMachine?: MachineSSHRecord | null
  hostKeyMode?: MachineHostKeyMode
}): MachineSSHTerminalOpenArgs {
  const sessionId = input.sessionId.trim()
  if (!sessionId) {
    throw new Error("缺少有效的 sessionId")
  }
  const hostKeyMode: MachineHostKeyMode = input.hostKeyMode === "strict" ? "strict" : "warn"
  const machineId = resolveMachineId(input.machine)
  const sshHost = resolveMachineSSHHost(input.machine)
  const sshPort = resolveMachineSSHPort(input.machine)
  const sshUser = resolveMachineSSHUser(input.machine)

  const args: MachineSSHTerminalOpenArgs = {
    session_id: sessionId,
    op: "open",
    cols: clampDim(input.cols, DEFAULT_TERMINAL_COLS, 20, 400),
    rows: clampDim(input.rows, DEFAULT_TERMINAL_ROWS, 5, 200),
    ...(machineId ? { machine_id: machineId } : {}),
    ...(sshHost ? { ssh_host: sshHost } : {}),
    ssh_port: sshPort,
    ...(sshUser ? { ssh_username: sshUser } : {}),
    ssh_strict_host_key: "accept-new",
    ssh_host_key_mode: hostKeyMode,
  }

  if (input.jumpMachine) {
    const jumpId = resolveMachineId(input.jumpMachine)
    if (!machineId || !jumpId || jumpId !== machineId) {
      const jumpHost = resolveMachineSSHHost(input.jumpMachine)
      if (jumpHost) {
        const jumpPort = resolveMachineSSHPort(input.jumpMachine)
        const jumpUser = resolveMachineSSHUser(input.jumpMachine)
        const jumpCredRef =
          input.jumpMachine.ssh_credential?.credential_name?.trim() ||
          input.jumpMachine.ssh_credential?.credential_id?.trim() ||
          ""
        const hop: MachineSSHJumpHop = {
          host: jumpHost,
          port: jumpPort,
          ...(jumpUser ? { username: jumpUser } : {}),
          ...(jumpCredRef ? { credential_ref: jumpCredRef } : jumpId ? { machine_id: jumpId } : {}),
          strict_host_key: "accept-new",
          host_key_mode: hostKeyMode,
        }
        args.ssh_jump_hops = [hop]
      }
    }
  }

  return args
}

function assertNoNullByte(value: string, label: string): void {
  if (value.includes("\0")) {
    throw new Error(`${label}包含非法 NUL 字符`)
  }
}

export function normalizeSFTPPath(rawPath: string): string {
  assertNoNullByte(rawPath, "路径")
  const trimmed = rawPath.trim()
  if (!trimmed || trimmed === "/") return "/"
  const segments = trimmed.split("/")
  const resolved: string[] = []
  for (const segment of segments) {
    if (!segment || segment === ".") continue
    if (segment === "..") {
      resolved.pop()
      continue
    }
    resolved.push(segment)
  }
  return resolved.length === 0 ? "/" : "/" + resolved.join("/")
}

export function joinSFTPPath(base: string, name: string): string {
  assertNoNullByte(base, "基础路径")
  assertNoNullByte(name, "文件名")
  const trimmedName = name.trim()
  if (!trimmedName) return normalizeSFTPPath(base)
  if (trimmedName.startsWith("/")) {
    return normalizeSFTPPath(trimmedName)
  }
  const cleanBase = normalizeSFTPPath(base)
  return normalizeSFTPPath(cleanBase === "/" ? `/${trimmedName}` : `${cleanBase}/${trimmedName}`)
}

export function parentSFTPPath(path: string): string {
  const normalized = normalizeSFTPPath(path)
  if (normalized === "/") return "/"
  const idx = normalized.lastIndexOf("/")
  return idx <= 0 ? "/" : normalized.slice(0, idx)
}

export function splitSFTPBreadcrumbs(path: string): { label: string; path: string }[] {
  const normalized = normalizeSFTPPath(path)
  const crumbs: { label: string; path: string }[] = [{ label: "/", path: "/" }]
  if (normalized === "/") return crumbs
  const parts = normalized.slice(1).split("/")
  let current = ""
  for (const part of parts) {
    current += `/${part}`
    crumbs.push({ label: part, path: current })
  }
  return crumbs
}

export function formatFileSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B"
  if (bytes < 1024) return `${Math.round(bytes)} B`
  const units = ["KiB", "MiB", "GiB", "TiB"] as const
  let value = bytes / 1024
  let unitIndex = 0
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024
    unitIndex += 1
  }
  const formatted = value < 10 ? String(Number(value.toFixed(1))) : String(Math.round(value))
  return `${formatted} ${units[unitIndex]}`
}

export function sortSFTPEntries(entries: readonly SFTPEntry[]): SFTPEntry[] {
  return [...entries].sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1
    return a.name.localeCompare(b.name, undefined, { sensitivity: "base" })
  })
}

export function mapMachineSSHError(err: unknown, context: "ssh" | "sftp" = "ssh"): MachineSSHErrorInfo {
  const rawMessage =
    err instanceof Error
      ? err.message
      : typeof err === "string"
        ? err
        : err && typeof err === "object" && "message" in err && typeof (err as { message?: unknown }).message === "string"
          ? (err as { message: string }).message
          : "操作失败"
  const rawCode =
    err && typeof err === "object" && "code" in err && (typeof (err as { code?: unknown }).code === "string" || typeof (err as { code?: unknown }).code === "number")
      ? String((err as { code: string | number }).code)
      : undefined
  const text = `${rawCode ?? ""} ${rawMessage}`.toLowerCase()

  if (text.includes("sftp_symlink_blocked") || (context === "sftp" && text.includes("symlink"))) {
    return {
      code: "sftp_symlink_blocked",
      message: rawMessage,
      hint: "安全策略已拦截符号链接穿透：只读 SFTP 浏览不支持跟随或读取符号链接目标。",
    }
  }
  if (
    text.includes("target_offline") ||
    text.includes("target offline") ||
    text.includes("agent offline") ||
    rawCode === "-32004"
  ) {
    return {
      code: "target_offline",
      message: rawMessage,
      hint: "中转 Agent 当前离线，请先确认对应 Agent 恢复在线后再重试。",
    }
  }
  if (text.includes("machine_login_not_found")) {
    return {
      code: "machine_login_not_found",
      message: rawMessage,
      hint: "该机器尚未绑定受管 SSH 凭据（未配置登录账号与密码/私钥），请先在详情页绑定受管凭据后再连接。",
    }
  }
  if (
    text.includes("unreachable") ||
    text.includes("connection refused") ||
    text.includes("no route to host") ||
    text.includes("network is unreachable") ||
    text.includes("i/o timeout") ||
    text.includes("timed out") ||
    text.includes("context deadline exceeded") ||
    text.includes("connection reset") ||
    text.includes("dial tcp")
  ) {
    return {
      code: "unreachable",
      message: rawMessage,
      hint: "目标主机网络不可达或 SSH 端口连接超时（请确认机器已开机、已开放 SSH 端口，且不是 Windows 或已停用主机）。",
    }
  }
  if (
    text.includes("auth_failed") ||
    text.includes("jump_auth_failed") ||
    text.includes("unable to authenticate") ||
    (context === "ssh" && text.includes("permission denied"))
  ) {
    return {
      code: text.includes("jump_auth_failed") ? "jump_auth_failed" : "auth_failed",
      message: rawMessage,
      hint: text.includes("jump_auth_failed")
        ? "跳板机 SSH 认证失败，请核对跳板机绑定的受管凭据或更换跳板机后重试。"
        : "SSH 认证失败，请检查该机器绑定的受管 SSH 凭据（用户名/密码或私钥）并在详情页测试连通性。",
    }
  }
  if (text.includes("host_key") || text.includes("host key") || text.includes("knownhosts")) {
    return {
      code: "host_key_mismatch",
      message: rawMessage,
      hint: "目标主机 SSH HostKey 校验未通过。如确认主机密钥变更可信，可切换为「Warn-First 默认」模式重试。",
    }
  }
  if (text.includes("native_ssh_unsupported")) {
    return {
      code: "native_ssh_unsupported",
      message: rawMessage,
      hint: "当前中转 Agent 版本不支持原生 SSH 终端能力，请先升级该 Agent。",
    }
  }
  if (
    text.includes("unknown doops action") ||
    text.includes("unknown tool") ||
    text.includes("doops_ssh_sftp") && text.includes("not found")
  ) {
    return {
      code: "tool_unsupported",
      message: rawMessage,
      hint: context === "sftp"
        ? "当前中转 Agent 尚未支持只读 SFTP（doops_ssh_sftp）工具，请升级 Agent 后重试。"
        : "当前中转 Agent 版本不支持该终端能力，请升级 Agent 后重试。",
    }
  }
  if (text.includes("machine_not_found")) {
    return {
      code: "machine_not_found",
      message: rawMessage,
      hint: "台账中未找到该机器或当前账号无权访问该机器。",
    }
  }
  if (text.includes("machine_address_missing")) {
    return {
      code: "machine_address_missing",
      message: rawMessage,
      hint: "该机器尚未配置管理地址（IP 或主机名），请先在机器详情页补充地址。",
    }
  }
  if (context === "sftp" && (text.includes("no such file") || text.includes("not exist") || text.includes("sftp_not_found") || text.includes("sftp_no_such_file"))) {
    return {
      code: "sftp_not_found",
      message: rawMessage,
      hint: "目标路径不存在，请检查路径拼写或返回上一级目录。",
    }
  }
  if (context === "sftp" && (text.includes("permission denied") || text.includes("sftp_permission_denied"))) {
    return {
      code: "sftp_permission_denied",
      message: rawMessage,
      hint: "当前 SSH 账号无权读取该目录或文件。",
    }
  }
  if (text.includes("forbidden") || rawCode === "-32003" || text.includes("credential_")) {
    return {
      code: rawCode || "forbidden",
      message: rawMessage,
      hint: "当前账号无权访问该中转目标或受管 SSH 凭据，请联系管理员核查授权。",
    }
  }

  return {
    code: rawCode,
    message: rawMessage,
    hint: rawMessage || "SSH 操作失败，请稍后重试。",
  }
}

function extractRpcResultObject(result: unknown): Record<string, unknown> {
  if (!result || typeof result !== "object") {
    throw new Error("远端工具返回了空结果")
  }
  const rec = result as Record<string, unknown>
  if (rec.structuredContent && typeof rec.structuredContent === "object" && !Array.isArray(rec.structuredContent)) {
    return rec.structuredContent as Record<string, unknown>
  }
  if (Array.isArray(rec.content)) {
    const text = rec.content
      .map((item) => {
        if (typeof item === "string") return item
        if (item && typeof item === "object" && typeof (item as { text?: unknown }).text === "string") {
          return (item as { text: string }).text
        }
        return ""
      })
      .join("")
      .trim()
    if (!text) {
      throw new Error("远端工具返回了空文本内容")
    }
    try {
      const parsed = JSON.parse(text) as unknown
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>
      }
    } catch {
      throw new Error(text)
    }
  }
  return rec
}

export function parseSFTPListPayload(raw: unknown, fallbackPath = "/"): SFTPListResult {
  const obj = extractRpcResultObject(raw)
  const path = typeof obj.path === "string" && obj.path.trim() ? normalizeSFTPPath(obj.path) : normalizeSFTPPath(fallbackPath)
  const rawEntries = Array.isArray(obj.entries) ? obj.entries : []
  const entries: SFTPEntry[] = []
  for (const item of rawEntries) {
    if (!item || typeof item !== "object") continue
    const rec = item as Record<string, unknown>
    const name = typeof rec.name === "string" ? rec.name : ""
    if (!name) continue
    const entryPath =
      typeof rec.path === "string" && rec.path.trim()
        ? normalizeSFTPPath(rec.path)
        : joinSFTPPath(path, name)
    entries.push({
      name,
      path: entryPath,
      size: typeof rec.size === "number" && Number.isFinite(rec.size) ? Math.max(0, rec.size) : 0,
      mode: typeof rec.mode === "string" ? rec.mode : "",
      mod_time: typeof rec.mod_time === "string" ? rec.mod_time : "",
      is_dir: rec.is_dir === true,
      is_symlink: rec.is_symlink === true,
    })
  }
  return {
    path,
    entries: sortSFTPEntries(entries),
    truncated: obj.truncated === true,
  }
}

export function parseSFTPReadPayload(raw: unknown, fallbackPath = "/"): SFTPReadResult {
  const obj = extractRpcResultObject(raw)
  const path = typeof obj.path === "string" && obj.path.trim() ? normalizeSFTPPath(obj.path) : normalizeSFTPPath(fallbackPath)
  const size = typeof obj.size === "number" && Number.isFinite(obj.size) ? Math.max(0, obj.size) : 0
  const is_binary = obj.is_binary === true || obj.is_utf8 === false
  const text = typeof obj.text === "string" ? obj.text : ""
  const content_base64 = typeof obj.content_base64 === "string" ? obj.content_base64 : ""
  return {
    path,
    size,
    truncated: obj.truncated === true,
    is_binary,
    text,
    content_base64,
  }
}

export function parseTerminalOpenPayload(raw: unknown): TerminalPayload {
  const obj = extractRpcResultObject(raw)
  return obj as TerminalPayload
}

function makeRpcRequestId(): string {
  if (typeof globalThis.crypto?.randomUUID === "function") {
    return globalThis.crypto.randomUUID()
  }
  const bytes = new Uint8Array(6)
  globalThis.crypto.getRandomValues(bytes)
  const suffix = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")
  return `ssh-${Date.now().toString(36)}-${suffix}`
}

async function callMachineRpcTool(opts: {
  cluster: string
  instance: string
  tool: string
  arguments: Record<string, unknown>
  context: "ssh" | "sftp"
  signal?: AbortSignal
  fetchImpl?: TerminalFetch
}): Promise<unknown> {
  if (!opts.fetchImpl && isDemoRuntimeActive()) {
    try {
      const { demoCallTool } = await import("../demo/demo.ts")
      let finalResult: unknown = null
      let chunks = ""
      await demoCallTool(
        {
          cluster: opts.cluster,
          instance: opts.instance,
          tool: opts.tool,
          arguments: opts.arguments,
          signal: opts.signal,
        },
        (ev) => {
          if (ev.type === "output" && typeof ev.data === "string") chunks += ev.data
          if (ev.type === "result") finalResult = ev.result
        },
      )
      return finalResult ?? { content: [{ type: "text", text: chunks }] }
    } catch (err) {
      if (err instanceof MachineSSHError) throw err
      const mapped = mapMachineSSHError(err, opts.context)
      throw new MachineSSHError(mapped.hint, { code: mapped.code, hint: mapped.hint })
    }
  }
  const fetcher = opts.fetchImpl ?? consoleFetch
  const res = await fetcher("/api/rpc", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      cluster: opts.cluster,
      instance: opts.instance,
      tool: opts.tool,
      arguments: opts.arguments,
      requestId: makeRpcRequestId(),
    }),
    cache: "no-store",
    signal: opts.signal,
  })

  if (!res.ok) {
    let rawError = `请求失败 (${res.status})`
    let rawCode: string | undefined
    try {
      const data = (await res.json()) as { error?: string; message?: string; code?: string | number }
      rawError = data?.message || data?.error || rawError
      if (data?.code !== undefined) rawCode = String(data.code)
    } catch {
      /* noop */
    }
    const mapped = mapMachineSSHError({ message: rawError, code: rawCode }, opts.context)
    throw new MachineSSHError(mapped.hint, { code: mapped.code, status: res.status, hint: mapped.hint })
  }

  const contentType = res.headers.get("content-type") || ""
  if (contentType.includes("application/json") && !contentType.includes("ndjson")) {
    const json = (await res.json()) as Record<string, unknown>
    if (json && typeof json.error === "string") {
      const mapped = mapMachineSSHError(json, opts.context)
      throw new MachineSSHError(mapped.hint, { code: mapped.code, status: res.status, hint: mapped.hint })
    }
    return json
  }

  const bodyText = await res.text()
  const lines = bodyText.split("\n")
  let finalResult: unknown = undefined
  let hasResult = false
  for (const rawLine of lines) {
    const line = rawLine.trim()
    if (!line) continue
    let event: Record<string, unknown>
    try {
      event = JSON.parse(line) as Record<string, unknown>
    } catch {
      continue
    }
    if (event.type === "error") {
      const mapped = mapMachineSSHError(
        {
          message: typeof event.error === "string" ? event.error : "工具执行失败",
          code: typeof event.code === "string" || typeof event.code === "number" ? event.code : undefined,
        },
        opts.context,
      )
      throw new MachineSSHError(mapped.hint, { code: mapped.code, hint: mapped.hint })
    }
    if (event.type === "result") {
      const resultObj = event.result as { isError?: boolean } | undefined
      if (resultObj?.isError) {
        let msg = "工具执行失败"
        try {
          const obj = extractRpcResultObject(event.result)
          if (typeof obj.error === "string") msg = obj.error
          else if (typeof obj.message === "string") msg = obj.message
        } catch (extractErr) {
          if (extractErr instanceof Error && extractErr.message) msg = extractErr.message
        }
        const mapped = mapMachineSSHError({ message: msg }, opts.context)
        throw new MachineSSHError(mapped.hint, { code: mapped.code, hint: mapped.hint })
      }
      finalResult = event.result
      hasResult = true
    }
  }

  if (!hasResult) {
    const mapped = mapMachineSSHError({ message: "远端连接已结束，未收到执行结果" }, opts.context)
    throw new MachineSSHError(mapped.hint, { code: mapped.code, hint: mapped.hint })
  }
  return finalResult
}

export async function openMachineSSHTerminal(opts: {
  cluster?: string
  instance?: string
  sessionId: string
  machine: MachineSSHRecord
  cols?: number
  rows?: number
  jumpMachine?: MachineSSHRecord | null
  hostKeyMode?: MachineHostKeyMode
  signal?: AbortSignal
  fetchImpl?: TerminalFetch
}): Promise<TerminalPayload> {
  const relay =
    opts.cluster && opts.instance
      ? { cluster: opts.cluster.trim(), instance: opts.instance.trim() }
      : resolveMachineRelayTarget(opts.machine)
  if (!relay) {
    throw new MachineSSHError("该机器尚未绑定中转 Agent（cluster/instance）", { code: "relay_missing" })
  }
  const args = buildMachineSSHTerminalOpenArgs({
    sessionId: opts.sessionId,
    machine: opts.machine,
    cols: opts.cols,
    rows: opts.rows,
    jumpMachine: opts.jumpMachine,
    hostKeyMode: opts.hostKeyMode,
  })
  const raw = await callMachineRpcTool({
    cluster: relay.cluster,
    instance: relay.instance,
    tool: "doops_terminal",
    arguments: args as unknown as Record<string, unknown>,
    context: "ssh",
    signal: opts.signal,
    fetchImpl: opts.fetchImpl,
  })
  return parseTerminalOpenPayload(raw)
}

export async function listMachineSFTP(opts: {
  cluster?: string
  instance?: string
  sessionId: string
  machine: MachineSSHRecord
  path?: string
  hostKeyMode?: MachineHostKeyMode
  signal?: AbortSignal
  fetchImpl?: TerminalFetch
}): Promise<SFTPListResult> {
  const relay =
    opts.cluster && opts.instance
      ? { cluster: opts.cluster.trim(), instance: opts.instance.trim() }
      : resolveMachineRelayTarget(opts.machine)
  if (!relay) {
    throw new MachineSSHError("该机器尚未绑定中转 Agent（cluster/instance）", { code: "relay_missing" })
  }
  const normalizedPath = normalizeSFTPPath(opts.path ?? "/")
  const machineId = resolveMachineId(opts.machine)
  const host = resolveMachineSSHHost(opts.machine)
  const port = resolveMachineSSHPort(opts.machine)
  const username = resolveMachineSSHUser(opts.machine)
  const hostKeyMode: MachineHostKeyMode = opts.hostKeyMode === "strict" ? "strict" : "warn"

  const raw = await callMachineRpcTool({
    cluster: relay.cluster,
    instance: relay.instance,
    tool: "doops_ssh_sftp",
    arguments: {
      session_id: opts.sessionId.trim(),
      ...(machineId ? { machine_id: machineId } : {}),
      ...(host ? { host } : {}),
      port,
      ...(username ? { username } : {}),
      op: "list",
      path: normalizedPath,
      strict_host_key: "accept-new",
      host_key_mode: hostKeyMode,
    },
    context: "sftp",
    signal: opts.signal,
    fetchImpl: opts.fetchImpl,
  })
  return parseSFTPListPayload(raw, normalizedPath)
}

export async function readMachineSFTPFile(opts: {
  cluster?: string
  instance?: string
  sessionId: string
  machine: MachineSSHRecord
  path: string
  maxBytes?: number
  hostKeyMode?: MachineHostKeyMode
  signal?: AbortSignal
  fetchImpl?: TerminalFetch
}): Promise<SFTPReadResult> {
  const relay =
    opts.cluster && opts.instance
      ? { cluster: opts.cluster.trim(), instance: opts.instance.trim() }
      : resolveMachineRelayTarget(opts.machine)
  if (!relay) {
    throw new MachineSSHError("该机器尚未绑定中转 Agent（cluster/instance）", { code: "relay_missing" })
  }
  const normalizedPath = normalizeSFTPPath(opts.path)
  const machineId = resolveMachineId(opts.machine)
  const host = resolveMachineSSHHost(opts.machine)
  const port = resolveMachineSSHPort(opts.machine)
  const username = resolveMachineSSHUser(opts.machine)
  const hostKeyMode: MachineHostKeyMode = opts.hostKeyMode === "strict" ? "strict" : "warn"
  const maxBytes =
    typeof opts.maxBytes === "number" && Number.isFinite(opts.maxBytes) && opts.maxBytes > 0
      ? Math.floor(opts.maxBytes)
      : DEFAULT_SFTP_MAX_BYTES

  const raw = await callMachineRpcTool({
    cluster: relay.cluster,
    instance: relay.instance,
    tool: "doops_ssh_sftp",
    arguments: {
      session_id: opts.sessionId.trim(),
      ...(machineId ? { machine_id: machineId } : {}),
      ...(host ? { host } : {}),
      port,
      ...(username ? { username } : {}),
      op: "read",
      path: normalizedPath,
      max_bytes: maxBytes,
      strict_host_key: "accept-new",
      host_key_mode: hostKeyMode,
    },
    context: "sftp",
    signal: opts.signal,
    fetchImpl: opts.fetchImpl,
  })
  return parseSFTPReadPayload(raw, normalizedPath)
}

export function encodeTerminalBytesBase64(text: string): string {
  const bytes = new TextEncoder().encode(text)
  let binary = ""
  const step = 0x8000
  for (let i = 0; i < bytes.length; i += step) {
    binary += String.fromCharCode(...bytes.subarray(i, i + step))
  }
  return btoa(binary)
}

export function decodeBase64ToUint8Array(encoded: string): Uint8Array {
  if (!encoded) return new Uint8Array(0)
  const binary = atob(encoded)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i)
  }
  return bytes
}
