import type { Session } from "../client.ts"
import { consoleScopeKey, type StorageLike } from "../console-persistence.ts"
import { consoleFetch } from "../network-error.ts"
import {
  type PluginMutationRequest,
  type PluginMutationResponse,
  type PluginStateResponse,
} from "./types.ts"
import { buildDefaultPluginState } from "./resolver.ts"

const CACHE_PREFIX = "doops:plugins:v1:"

export interface CachedPluginEnvelope {
  etag: string
  state: PluginStateResponse
}

function cacheKey(session: Session): string {
  return `${CACHE_PREFIX}${consoleScopeKey(session)}`
}

export function readCachedPluginState(storage: StorageLike | null, session: Session): CachedPluginEnvelope | null {
  if (!storage) return null
  try {
    const raw = storage.getItem(cacheKey(session))
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<CachedPluginEnvelope>
    if (!parsed || typeof parsed !== "object" || !parsed.state || !Array.isArray(parsed.state.plugins)) {
      return null
    }
    return {
      etag: typeof parsed.etag === "string" ? parsed.etag : "",
      state: parsed.state,
    }
  } catch {
    return null
  }
}

export function writeCachedPluginState(
  storage: StorageLike | null,
  session: Session,
  state: PluginStateResponse,
  etag: string,
): void {
  if (!storage) return
  try {
    storage.setItem(cacheKey(session), JSON.stringify({ etag, state }))
  } catch {
    // Ignore storage quota or private browsing errors.
  }
}

export function clearCachedPluginState(storage: StorageLike | null, session?: Session | null): void {
  if (!storage) return
  try {
    if (session) storage.removeItem(cacheKey(session))
  } catch {
    // Ignore storage errors.
  }
}

export type PluginFetchResult =
  | { kind: "ok"; state: PluginStateResponse; etag: string }
  | { kind: "not_modified"; etag: string }
  | { kind: "unsupported"; state: PluginStateResponse }
  | { kind: "unauthorized" }
  | { kind: "error"; message: string }

export async function fetchPluginState(
  session: Session,
  options: { etag?: string; signal?: AbortSignal } = {},
): Promise<PluginFetchResult> {
  void session
  try {
    const headers: Record<string, string> = {}
    if (options.etag) headers["If-None-Match"] = options.etag
    const response = await consoleFetch("/api/plugins", {
      method: "GET",
      headers,
      cache: "no-store",
      signal: options.signal,
    })
    const etag = response.headers.get("etag") ?? options.etag ?? ""
    if (response.status === 304) {
      return { kind: "not_modified", etag }
    }
    if (response.status === 401) {
      return { kind: "unauthorized" }
    }
    if (response.status === 404) {
      return {
        kind: "unsupported",
        state: buildDefaultPluginState({ supported: false, configured: false }),
      }
    }
    if (!response.ok) {
      const errBody = await response.json().catch(() => null) as { message?: string; error?: string } | null
      return { kind: "error", message: errBody?.message || errBody?.error || `读取插件配置失败（HTTP ${response.status}）` }
    }
    const state = (await response.json()) as PluginStateResponse
    return { kind: "ok", state, etag }
  } catch (err) {
    if (err instanceof Error && err.name === "AbortError") {
      return { kind: "not_modified", etag: options.etag ?? "" }
    }
    return { kind: "error", message: err instanceof Error ? err.message : "读取插件配置失败" }
  }
}

export type PluginMutationResult =
  | { ok: true; data: PluginMutationResponse }
  | { ok: false; status: number; code?: string; message: string; conflict?: boolean }

export async function mutatePluginState(
  session: Session,
  req: PluginMutationRequest,
): Promise<PluginMutationResult> {
  void session
  try {
    const response = await consoleFetch("/api/admin/plugins", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(req),
      cache: "no-store",
    })
    if (!response.ok) {
      const body = await response.json().catch(() => null) as { code?: string; message?: string; error?: string } | null
      return {
        ok: false,
        status: response.status,
        code: body?.code,
        message: body?.message || body?.error || `保存插件配置失败（HTTP ${response.status}）`,
        conflict: response.status === 409 || body?.code === "plugin_revision_conflict",
      }
    }
    const data = (await response.json()) as PluginMutationResponse
    return { ok: true, data }
  } catch (err) {
    return {
      ok: false,
      status: 0,
      message: err instanceof Error ? err.message : "保存插件配置失败",
    }
  }
}
