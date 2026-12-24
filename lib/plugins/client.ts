import { sessionIsAdmin, type Session } from "../core/client.ts"
import { consoleScopeKey, type StorageLike } from "../console/console-persistence.ts"
import { consoleFetch, isNetworkError } from "../core/network-error.ts"
import {
  BUILTIN_PLUGIN_CATALOG,
  DEFAULT_PLUGIN_SCENARIO_ID,
  resolvePluginAccess,
  type PluginMutationRequest,
  type PluginMutationResponse,
  type PluginStateResponse,
  type PluginView,
  type SkillPluginManifest,
} from "./types.ts"
import { buildDefaultPluginState, findBuiltinPluginMeta, findScenarioMeta } from "./resolver.ts"
import rawBuiltinL2Manifests from "./builtin-l2-manifests.json" with { type: "json" }

const DEMO_L2_MANIFESTS = rawBuiltinL2Manifests as unknown as SkillPluginManifest[]

function buildDemoL2Plugins(scenarioId: string, overrides: Record<string, boolean>): PluginView[] {
  return DEMO_L2_MANIFESTS.map((manifest) => {
    const id = manifest.plugin.id
    const slug = id.slice("skill.".length)
    const scenarios = manifest.plugin.scenarios ?? []
    const def = manifest.plugin.opt_in
      ? false
      : (scenarios.length === 0 || scenarios.includes(scenarioId))
    const hasOv = Object.prototype.hasOwnProperty.call(overrides, id)
    const effective = hasOv ? Boolean(overrides[id]) : def
    return {
      id,
      tier: "declarative",
      skill_slug: slug,
      scope: "system",
      builtin: true,
      can_delete: false,
      owner_is_me: false,
      skill_enabled: true,
      name: manifest.plugin.name,
      description: manifest.plugin.description ?? "",
      category: manifest.plugin.category,
      access: resolvePluginAccess({ manifest, category: manifest.plugin.category }),
      effective,
      scenario_default: def,
      override: hasOv ? Boolean(overrides[id]) : null,
      dependencies: {
        skills: [{ slug, state: "ready" }],
        mcp: (manifest.capabilities?.requires_mcp ?? []).map((m) => ({ slug: m, state: "ready" })),
      },
      manifest,
      manifest_error: "",
    }
  })
}

const CACHE_PREFIX = "doops:plugins:v1:"

export interface CachedPluginEnvelope {
  etag: string
  state: PluginStateResponse
}

function cacheKey(session: Session): string {
  return `${CACHE_PREFIX}${consoleScopeKey(session)}`
}

export function readCachedPluginState(storage: StorageLike | null, session: Session): CachedPluginEnvelope | null {
  if (!storage || session.demo) return null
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
  if (!storage || session.demo) return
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

// In-memory plugin state for Demo mode (session-scoped, resets on page reload).
interface DemoPluginStore {
  configured: boolean
  scenarioId: string
  revision: number
  overrides: Record<string, boolean>
  updatedBy: string
  updatedAtMs: number
}

let demoStore: DemoPluginStore = {
  configured: false,
  scenarioId: DEFAULT_PLUGIN_SCENARIO_ID,
  revision: 0,
  overrides: {},
  updatedBy: "",
  updatedAtMs: 0,
}

export function resetDemoPluginStore(): void {
  demoStore = {
    configured: false,
    scenarioId: DEFAULT_PLUGIN_SCENARIO_ID,
    revision: 0,
    overrides: {},
    updatedBy: "",
    updatedAtMs: 0,
  }
}

function demoPluginStateSnapshot(isAdmin = true): PluginStateResponse {
  return buildDefaultPluginState({
    supported: true,
    configured: demoStore.configured,
    scenarioId: demoStore.scenarioId,
    overrides: demoStore.overrides,
    revision: demoStore.revision,
    updatedBy: demoStore.updatedBy,
    updatedAtMs: demoStore.updatedAtMs,
    extraPlugins: buildDemoL2Plugins(demoStore.scenarioId, demoStore.overrides),
    isAdmin,
  })
}

export type PluginFetchResult =
  | { kind: "ok"; state: PluginStateResponse; etag: string }
  | { kind: "not_modified"; etag: string }
  | { kind: "unsupported"; state: PluginStateResponse }
  | { kind: "unauthorized" }
  | { kind: "error"; message: string; network?: boolean }

export async function fetchPluginState(
  session: Session,
  options: { etag?: string; signal?: AbortSignal } = {},
): Promise<PluginFetchResult> {
  if (session.demo) {
    const isAdmin = sessionIsAdmin(session)
    return {
      kind: "ok",
      state: demoPluginStateSnapshot(isAdmin),
      etag: `"demo-${isAdmin ? "admin" : "user"}-r${demoStore.revision}"`,
    }
  }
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
    return {
      kind: "error",
      message: err instanceof Error ? err.message : "读取插件配置失败",
      network: isNetworkError(err),
    }
  }
}

export type PluginMutationResult =
  | { ok: true; data: PluginMutationResponse }
  | { ok: false; status: number; code?: string; message: string; conflict?: boolean }

function computeDemoDiff(
  beforeScenario: string,
  beforeOverrides: Record<string, boolean>,
  afterScenario: string,
  afterOverrides: Record<string, boolean>,
) {
  const before = buildDefaultPluginState({
    scenarioId: beforeScenario,
    overrides: beforeOverrides,
    extraPlugins: buildDemoL2Plugins(beforeScenario, beforeOverrides),
  })
  const after = buildDefaultPluginState({
    scenarioId: afterScenario,
    overrides: afterOverrides,
    extraPlugins: buildDemoL2Plugins(afterScenario, afterOverrides),
  })
  const beforeMap = new Map(before.plugins.map((p) => [p.id, p.effective]))
  const show: string[] = []
  const hide: string[] = []
  for (const p of after.plugins) {
    const prev = beforeMap.get(p.id) ?? false
    if (!prev && p.effective) show.push(p.id)
    if (prev && !p.effective) hide.push(p.id)
  }
  const dropped_overrides = Object.keys(beforeOverrides)
    .filter((id) => !Object.prototype.hasOwnProperty.call(afterOverrides, id))
    .sort()
  const defaultScheduleSkills = DEMO_L2_MANIFESTS
    .filter((m) => m.plugin.category === "observability")
    .slice(0, 1)
    .map((m) => m.plugin.id.slice("skill.".length))
  const affected_schedules = hide.includes("doops.inspection") || hide.includes("doops.automation")
    ? [{ id: "sched_demo01", name: "全策略定时巡检", skills: defaultScheduleSkills, note: "定时计划将继续按原周期运行，不会被自动停用或删除" }]
    : []
  return { show, hide, dropped_overrides, affected_schedules }
}

export async function mutatePluginState(
  session: Session,
  req: PluginMutationRequest,
): Promise<PluginMutationResult> {
  if (session.demo) {
    if (!sessionIsAdmin(session)) {
      return { ok: false, status: 403, code: "forbidden", message: "仅平台管理员可修改插件与场景配置" }
    }
    if (req.expected_revision !== demoStore.revision) {
      return {
        ok: false,
        status: 409,
        code: "plugin_revision_conflict",
        message: "插件配置已被其他管理员修改，请刷新后重试",
        conflict: true,
      }
    }
    let nextScenario = demoStore.scenarioId
    let nextOverrides: Record<string, boolean> = { ...demoStore.overrides }
    if (req.action === "apply_scenario") {
      if (!findScenarioMeta(req.scenario_id)) {
        return { ok: false, status: 400, code: "unknown_scenario", message: "未找到指定的场景包" }
      }
      nextScenario = req.scenario_id
      nextOverrides = {}
    } else if (req.action === "reset") {
      nextScenario = DEFAULT_PLUGIN_SCENARIO_ID
      nextOverrides = {}
    } else if (req.action === "set_plugin") {
      const demoL2 = DEMO_L2_MANIFESTS.find((m) => m.plugin.id === req.plugin_id)
      if (!findBuiltinPluginMeta(req.plugin_id) && !demoL2) {
        return { ok: false, status: 400, code: "invalid_plugin_id", message: "插件标识无效或不可关闭" }
      }
      const def = demoL2
        ? (demoL2.plugin.opt_in
            ? false
            : (demoL2.plugin.scenarios.length === 0 || demoL2.plugin.scenarios.includes(nextScenario)))
        : BUILTIN_PLUGIN_CATALOG.scenarios.find((s) => s.id === nextScenario)!.defaults.includes(req.plugin_id)
      if (req.enabled === def) delete nextOverrides[req.plugin_id]
      else nextOverrides[req.plugin_id] = req.enabled
    } else if (req.action === "clear_override") {
      delete nextOverrides[req.plugin_id]
    }
    const diff = computeDemoDiff(demoStore.scenarioId, demoStore.overrides, nextScenario, nextOverrides)
    const dryRun = "dry_run" in req && Boolean(req.dry_run)
    const customized = Object.keys(nextOverrides).length > 0
    if (dryRun) {
      return {
        ok: true,
        data: { dry_run: true, revision: demoStore.revision, scenario_id: nextScenario, customized, diff },
      }
    }
    demoStore = {
      configured: true,
      scenarioId: nextScenario,
      revision: demoStore.revision + 1,
      overrides: nextOverrides,
      updatedBy: session.username || "demo-admin",
      updatedAtMs: Date.now(),
    }
    return {
      ok: true,
      data: { dry_run: false, revision: demoStore.revision, scenario_id: nextScenario, customized, diff },
    }
  }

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
