"use client"

import { useEffect, useMemo, useRef, useState } from "react"
import type { Session } from "../core/client.ts"
import {
  fetchMonitorLatestMetricsForWidgets,
  type MonitorLatestMetricItem,
  type MonitorLatestMetricPair,
} from "../monitor/monitor-metrics.ts"

export const PLUGIN_METRICS_TIMEOUT_MS = 10_000

export function buildMetricPairsSignature(pairs: readonly MonitorLatestMetricPair[]): string {
  return pairs.map((pair) => `${pair.skill}:${pair.key}`).join(",")
}

export function indexMonitorMetricsBySkillKey(
  items: readonly MonitorLatestMetricItem[],
): Map<string, MonitorLatestMetricItem> {
  const map = new Map<string, MonitorLatestMetricItem>()
  for (const item of items) {
    map.set(`${item.skill}:${item.key}`, item)
  }
  return map
}

export interface UsePluginLatestMetricsOptions {
  refreshTick?: number
  timeoutMs?: number
  timeoutMessage?: string
  fallbackErrorMessage?: string
}

export interface PluginLatestMetricsState {
  items: MonitorLatestMetricItem[]
  bySkillKey: Map<string, MonitorLatestMetricItem>
  loading: boolean
  error: string
}

/**
 * Shared hook for fetching latest aggregated metrics for plugin cards/widgets
 * (used by both HomePluginWidgetGrid and AppCenterPanel).
 */
export function usePluginLatestMetrics(
  session: Session,
  metricPairs: readonly MonitorLatestMetricPair[],
  options: UsePluginLatestMetricsOptions = {},
): PluginLatestMetricsState {
  const {
    refreshTick = 0,
    timeoutMs = PLUGIN_METRICS_TIMEOUT_MS,
    timeoutMessage = "部分聚合指标查询超时（10 秒），可刷新重试",
    fallbackErrorMessage = "聚合指标加载失败",
  } = options

  const [items, setItems] = useState<MonitorLatestMetricItem[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")

  const pairsSignature = useMemo(() => buildMetricPairsSignature(metricPairs), [metricPairs])
  const pairsRef = useRef(metricPairs)
  pairsRef.current = metricPairs
  const messagesRef = useRef({ timeoutMessage, fallbackErrorMessage })
  messagesRef.current = { timeoutMessage, fallbackErrorMessage }

  useEffect(() => {
    if (!pairsSignature) {
      setItems([])
      setError("")
      setLoading(false)
      return
    }
    const ctrl = new AbortController()
    let live = true
    let timedOut = false
    const timeout = setTimeout(() => {
      timedOut = true
      ctrl.abort()
    }, timeoutMs)

    setLoading(true)
    setError("")
    fetchMonitorLatestMetricsForWidgets(session, [...pairsRef.current], ctrl.signal)
      .then((res) => {
        if (!live || ctrl.signal.aborted) return
        setItems(res.items || [])
        setError(res.partialErrors.length > 0 ? res.partialErrors[0] : "")
        setLoading(false)
      })
      .catch((err) => {
        if (!live) return
        if (timedOut) {
          setError(messagesRef.current.timeoutMessage)
        } else if (!ctrl.signal.aborted) {
          setError(err instanceof Error ? err.message : messagesRef.current.fallbackErrorMessage)
        }
        setLoading(false)
      })
      .finally(() => clearTimeout(timeout))

    return () => {
      live = false
      clearTimeout(timeout)
      ctrl.abort()
    }
  }, [session, pairsSignature, refreshTick, timeoutMs])

  const bySkillKey = useMemo(() => indexMonitorMetricsBySkillKey(items), [items])

  return { items, bySkillKey, loading, error }
}
