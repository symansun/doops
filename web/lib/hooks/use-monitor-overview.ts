"use client"

import { useCallback, useEffect, useRef, useState } from "react"
import type { Session } from "../core/client.ts"
import { consoleScopeKey } from "../console/console-persistence.ts"
import {
  fetchMonitorOverview,
  type MonitorOverviewData,
  type MonitorRange,
} from "../monitor/monitor-engine.ts"

export const DEFAULT_MONITOR_OVERVIEW_TTL_MS = 20_000

export interface MonitorOverviewQuery {
  range?: MonitorRange
  cluster?: string
  kind?: string
}

export type MonitorOverviewFetcher = (
  session: Session,
  opts: { range: MonitorRange; cluster?: string; kind?: string },
  signal?: AbortSignal,
) => Promise<MonitorOverviewData>

interface CacheEntry {
  data: MonitorOverviewData
  fetchedAt: number
}

function sessionScopePrefix(session: Session): string {
  return [
    consoleScopeKey(session),
    encodeURIComponent(session.tokenId ?? ""),
    encodeURIComponent(session.issuedAt ?? ""),
    session.isAdmin ? "1" : "0",
    session.demo ? "demo" : "live",
  ].join("|")
}

export function buildMonitorOverviewCacheKey(
  session: Session,
  query: MonitorOverviewQuery = {},
): string {
  const range = query.range ?? "1h"
  const cluster = (query.cluster ?? "").trim()
  const kind = (query.kind ?? "").trim()
  return `${sessionScopePrefix(session)}::r=${encodeURIComponent(range)}&c=${encodeURIComponent(cluster)}&k=${encodeURIComponent(kind)}`
}

function makeAbortError(): Error {
  const err = new Error("The operation was aborted.")
  err.name = "AbortError"
  return err
}

function raceWithSignal<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return promise
  if (signal.aborted) return Promise.reject(makeAbortError())
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(makeAbortError())
    signal.addEventListener("abort", onAbort, { once: true })
    promise.then(
      (value) => {
        signal.removeEventListener("abort", onAbort)
        resolve(value)
      },
      (err) => {
        signal.removeEventListener("abort", onAbort)
        reject(err)
      },
    )
  })
}

export interface MonitorOverviewStore {
  peek: (session: Session, query?: MonitorOverviewQuery, ttlMs?: number) => MonitorOverviewData | null
  load: (
    session: Session,
    query?: MonitorOverviewQuery,
    options?: { force?: boolean; ttlMs?: number; signal?: AbortSignal },
  ) => Promise<MonitorOverviewData>
  invalidate: (session?: Session) => void
  size: () => number
}

export function createMonitorOverviewStore(
  deps: {
    fetcher?: MonitorOverviewFetcher
    now?: () => number
    defaultTtlMs?: number
  } = {},
): MonitorOverviewStore {
  const fetcher: MonitorOverviewFetcher = deps.fetcher ?? fetchMonitorOverview
  const now = deps.now ?? (() => Date.now())
  const defaultTtlMs = deps.defaultTtlMs ?? DEFAULT_MONITOR_OVERVIEW_TTL_MS

  const cache = new Map<string, CacheEntry>()
  const inflight = new Map<string, Promise<MonitorOverviewData>>()

  function peek(
    session: Session,
    query: MonitorOverviewQuery = {},
    ttlMs = defaultTtlMs,
  ): MonitorOverviewData | null {
    const key = buildMonitorOverviewCacheKey(session, query)
    const entry = cache.get(key)
    if (!entry) return null
    if (now() - entry.fetchedAt >= ttlMs) {
      cache.delete(key)
      return null
    }
    return entry.data
  }

  function load(
    session: Session,
    query: MonitorOverviewQuery = {},
    options: { force?: boolean; ttlMs?: number; signal?: AbortSignal } = {},
  ): Promise<MonitorOverviewData> {
    const { force = false, ttlMs = defaultTtlMs, signal } = options
    if (signal?.aborted) {
      return Promise.reject(makeAbortError())
    }
    const key = buildMonitorOverviewCacheKey(session, query)

    if (!force) {
      const hit = peek(session, query, ttlMs)
      if (hit) return Promise.resolve(hit)

      const pending = inflight.get(key)
      if (pending) {
        return raceWithSignal(pending, signal)
      }
    }

    const normalized: { range: MonitorRange; cluster?: string; kind?: string } = {
      range: query.range ?? "1h",
      ...(query.cluster ? { cluster: query.cluster } : {}),
      ...(query.kind ? { kind: query.kind } : {}),
    }

    // Do not bind a single caller's AbortSignal to the shared fetch so one
    // component unmounting cannot cancel an in-flight request for another subscriber.
    // A logout/session invalidate that drops this promise must not repopulate the cache.
    let requestPromise!: Promise<MonitorOverviewData>
    requestPromise = fetcher(session, normalized).then((data) => {
      if (inflight.get(key) === requestPromise) {
        cache.set(key, { data, fetchedAt: now() })
      }
      return data
    })

    inflight.set(key, requestPromise)
    requestPromise.finally(() => {
      if (inflight.get(key) === requestPromise) {
        inflight.delete(key)
      }
    }).catch(() => {
      // Handled by awaiting callers; prevent unhandled rejection on background cleanup.
    })

    return raceWithSignal(requestPromise, signal)
  }

  function invalidate(session?: Session): void {
    if (!session) {
      cache.clear()
      inflight.clear()
      return
    }
    const prefix = `${sessionScopePrefix(session)}::`
    for (const key of cache.keys()) {
      if (key.startsWith(prefix)) cache.delete(key)
    }
    for (const key of inflight.keys()) {
      if (key.startsWith(prefix)) inflight.delete(key)
    }
  }

  return {
    peek,
    load,
    invalidate,
    size: () => cache.size,
  }
}

const sharedMonitorOverviewStore = createMonitorOverviewStore()

export function invalidateMonitorOverviewCache(session?: Session): void {
  sharedMonitorOverviewStore.invalidate(session)
}

export interface UseMonitorOverviewOptions {
  enabled?: boolean
  ttlMs?: number
  /** Incrementing refreshKey from a parent forces a fresh network fetch bypassing TTL cache. */
  refreshKey?: number
}

export interface UseMonitorOverviewState {
  data: MonitorOverviewData | null
  loading: boolean
  error: string
  refresh: () => void
}

export function useMonitorOverview(
  session: Session,
  query: MonitorOverviewQuery = {},
  options: UseMonitorOverviewOptions = {},
): UseMonitorOverviewState {
  const { enabled = true, ttlMs = DEFAULT_MONITOR_OVERVIEW_TTL_MS, refreshKey = 0 } = options
  const range = query.range ?? "1h"
  const cluster = query.cluster?.trim() || undefined
  const kind = query.kind?.trim() || undefined

  const [forceTick, setForceTick] = useState(0)
  const [data, setData] = useState<MonitorOverviewData | null>(() =>
    enabled ? sharedMonitorOverviewStore.peek(session, { range, cluster, kind }, ttlMs) : null,
  )
  const [loading, setLoading] = useState<boolean>(() =>
    enabled ? !sharedMonitorOverviewStore.peek(session, { range, cluster, kind }, ttlMs) : false,
  )
  const [error, setError] = useState("")

  const lastRefreshKeyRef = useRef(refreshKey)
  const lastForceTickRef = useRef(forceTick)

  useEffect(() => {
    const forceFromParent = refreshKey !== lastRefreshKeyRef.current
    const forceFromRefresh = forceTick !== lastForceTickRef.current
    lastRefreshKeyRef.current = refreshKey
    lastForceTickRef.current = forceTick
    const force = forceFromParent || forceFromRefresh

    if (!enabled) {
      setData(null)
      setError("")
      setLoading(false)
      return
    }

    const q: MonitorOverviewQuery = { range, cluster, kind }
    if (!force) {
      const hit = sharedMonitorOverviewStore.peek(session, q, ttlMs)
      if (hit) {
        setData(hit)
        setError("")
        setLoading(false)
        return
      }
    }

    const ctrl = new AbortController()
    let live = true
    setLoading(true)
    setError("")

    sharedMonitorOverviewStore
      .load(session, q, { force, ttlMs, signal: ctrl.signal })
      .then((res) => {
        if (!live || ctrl.signal.aborted) return
        setData(res)
        setError("")
        setLoading(false)
      })
      .catch((err) => {
        if (!live || ctrl.signal.aborted) return
        setError(err instanceof Error ? err.message : "读取监控概览失败")
        setLoading(false)
      })

    return () => {
      live = false
      ctrl.abort()
    }
  }, [session, range, cluster, kind, enabled, ttlMs, refreshKey, forceTick])

  const refresh = useCallback(() => {
    setForceTick((tick) => tick + 1)
  }, [])

  return { data, loading, error, refresh }
}
