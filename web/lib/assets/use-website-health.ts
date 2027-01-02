"use client"

import { useEffect, useMemo, useState } from "react"
import type { Session } from "../core/client.ts"
import { fetchMonitorRunDetail, type MonitorOverviewData, type MonitorRunDetailData } from "../monitor/monitor-engine.ts"
import { buildWebsiteHealth, websiteReportIds } from "./website-health.ts"

export function useWebsiteHealth(session: Session, overview?: MonitorOverviewData | null, overviewError?: string) {
  const [result, setResult] = useState<{
    session: Session
    overview: MonitorOverviewData
    reports: MonitorRunDetailData[]
    error: string
  }>()
  useEffect(() => {
    if (!overview || overviewError) return
    const ctrl = new AbortController()
    const ids = websiteReportIds(overview)
    async function load(source: MonitorOverviewData) {
      const reports: MonitorRunDetailData[] = []
      // One report can cover many systems and URLs. Limit simultaneous detail reads.
      for (let i = 0; i < ids.length && !ctrl.signal.aborted; i += 4) {
        const batch = ids.slice(i, i + 4)
        const reads = await Promise.allSettled(batch.map(id => fetchMonitorRunDetail(session, id, ctrl.signal)))
        for (const [index, read] of reads.entries()) {
          if (read.status === "fulfilled" && read.value?.run?.id === batch[index] && Array.isArray(read.value.items) && read.value.items.length) {
            reports.push(read.value)
          }
        }
      }
      if (!ctrl.signal.aborted) {
        const missing = ids.length - reports.length
        setResult({ session, overview: source, reports, error: missing ? `${missing} 份网站巡检报告读取失败，需重新核实。` : "" })
      }
    }
    void load(overview)
    return () => ctrl.abort()
  }, [session, overview, overviewError])

  const current = result?.session === session && result.overview === overview ? result : undefined
  const error = overviewError || current?.error || ""
  const probeFor = useMemo(() => buildWebsiteHealth(current?.reports ?? [], overview, !!error), [current, overview, error])
  return { probeFor, error, loading: !!overview && !error && !current }
}
