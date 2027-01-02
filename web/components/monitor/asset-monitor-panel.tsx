"use client"

import { useEffect, useId, useMemo, useState, type FormEvent } from "react"
import { assetGet, type TargetManifestResponse } from "@/lib/assets/assets"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { formatDateTime } from "@/lib/core/format"
import {
  buildSparklineGeometry,
  formatAssetMonitorError,
  humanBytesHint,
  matchMonitorAssetFocus,
  MONITOR_KINDS,
  MONITOR_METRICS,
  MONITOR_RANGE_MS,
  MONITOR_STATES,
  MONITOR_UNITS,
  monitorAssetKey,
  monitorDeviceLabel,
  monitorSourceName,
  resolveModeInspectionSkill,
  resolveTargetInspectionSkills,
  resolveTrendSkillOptions,
  SKILL_CATEGORY_LABELS,
  SKILL_TREND_RANGES,
  visibleMetricsForAsset,
  type AgentMonitorRange,
  type MonitorAssetFocus,
  type MonitorAssetRef,
  type SkillTrendRange,
  type SparklinePointInput,
  type TargetMonitorCollectMode,
} from "@/lib/agent/agent-monitor"
import { fetchMonitorMetrics, triggerMonitorRun, type MonitorMetricSeriesResponse } from "@/lib/monitor/monitor-engine"
import { consoleFetch } from "@/lib/core/network-error"
import { fetchPlatformSkills, type PlatformSkillRecord } from "@/lib/extensions/skill-registry"
import { extractManifestNamespaces } from "@/lib/assets/target-manifest"
import { Badge, Button, EmptyState, Input, Select } from "../ui"

type Asset = MonitorAssetRef
type Point = { at_ms: number; status: string; value: number | null }
type Rule = { threshold: number; duration_seconds: number }
type Alert = Rule & { opened_ms: number; ended_ms: number | null; state: string }
type Series = {
  device_id?: string
  metric: string
  unit: string
  latest: Point
  stale: boolean
  points: Point[]
  rule: Rule | null
  alerts: Alert[]
  /** Server caps one page at 25k samples; follow next_after_ms to read the rest. */
  has_more?: boolean
  next_after_ms?: number
}
type Detail = { from_ms: number; to_ms: number; max_gap_ms: number; series: Series[] }
type MonitorRange = AgentMonitorRange

const stamp = (at: number) => formatDateTime(at, { unit: "ms" })

async function request<T>(url: string, signal?: AbortSignal, body?: Record<string, unknown>, demo?: boolean): Promise<T> {
  if (demo) {
    const { demoAssetMonitorRead, demoAssetMonitorWrite } = await import("@/lib/demo/demo")
    return (body ? demoAssetMonitorWrite(body as Record<string, unknown>) : demoAssetMonitorRead(url)) as Promise<T>
  }
  const r = await consoleFetch(
    url,
    body
      ? { method: "POST", signal, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }
      : { cache: "no-store", signal },
  )
  const data = await r.json().catch(() => ({}))
  if (!r.ok) {
    throw new Error(formatAssetMonitorError(r.status, data))
  }
  return data as T
}

/**
 * A dense window is returned one 25k-point page per series. Follow
 * next_after_ms for every series that advertises more data and merge the pages
 * so the chart still receives the complete series instead of dropping points.
 */
async function completeMonitorSeriesPages<T>(url: string, data: T, signal: AbortSignal, demo?: boolean): Promise<T> {
  const detail = data as unknown as Detail
  if (!detail || !Array.isArray(detail.series)) return data
  for (const s of detail.series) {
    if (!s.has_more || !s.next_after_ms) continue
    const base = new URL(url, "http://local")
    let points = [...s.points]
    let after = s.next_after_ms
    while (after > 0) {
      const pageURL = new URL(base.pathname + base.search, "http://local")
      pageURL.searchParams.set("metric", s.metric)
      pageURL.searchParams.set("device_id", s.device_id ?? "")
      pageURL.searchParams.set("after_ms", String(after))
      const page = await request<Detail>(pageURL.pathname + pageURL.search, signal, undefined, demo)
      const next = page.series?.find((x) => x.metric === s.metric && (x.device_id ?? "") === (s.device_id ?? ""))
      if (!next || next.points.length === 0) break
      points = points.concat(next.points)
      if (!next.has_more || !next.next_after_ms || next.next_after_ms <= after) break
      after = next.next_after_ms
    }
    s.points = points
    s.has_more = false
    s.next_after_ms = 0
  }
  return data
}

function useMonitorRead<T>(url: string, revision = 0, demo?: boolean) {
  const [state, setState] = useState<{ url: string; data?: T; error: string }>({ url: "", error: "" })
  useEffect(() => {
    if (!url) return
    const c = new AbortController()
    request<T>(url, c.signal, undefined, demo)
      .then((data) => completeMonitorSeriesPages(url, data, c.signal, demo))
      .then((data) => { if (!c.signal.aborted) setState({ url, data, error: "" }) })
      .catch((e) => { if (!c.signal.aborted) setState({ url, error: (e as Error).message }) })
    return () => c.abort()
  }, [url, revision, demo])
  return state.url === url ? state : { data: undefined, error: "" }
}

function Sparkline({
  points,
  fromMs,
  toMs,
  maxGapMs,
  ariaLabel,
  sampleCount,
}: {
  points: readonly SparklinePointInput[]
  fromMs: number
  toMs: number
  maxGapMs?: number
  ariaLabel: string
  sampleCount: number
}) {
  const geom = useMemo(
    () => buildSparklineGeometry(points, fromMs, toMs, maxGapMs),
    [points, fromMs, toMs, maxGapMs],
  )
  if (!geom.hasData) return null
  return (
    <div className="mt-2">
      <svg viewBox="0 0 400 80" className="h-20 w-full text-primary" role="img" aria-label={ariaLabel}>
        <path d="M4 73 H396" stroke="currentColor" opacity=".2" />
        {geom.polylines.map((pts, i) => (
          <polyline key={i} points={pts} fill="none" stroke="currentColor" strokeWidth="1.5" />
        ))}
        {geom.dots.map((p, idx) => (
          <circle key={`${p.x}-${p.y}-${idx}`} cx={p.x} cy={p.y} r="2" fill="currentColor" />
        ))}
      </svg>
      <small className="text-muted-foreground">
        {stamp(fromMs)} — {stamp(toMs)} · {sampleCount} 个样本
      </small>
    </div>
  )
}

function MetricCard({
  metric,
  series: s,
  detail,
  extraBadge,
  highlighted = false,
  admin,
  save,
  removeRule,
}: {
  metric: string
  series?: Series
  detail: Detail
  extraBadge?: string
  highlighted?: boolean
  admin: boolean
  save: (metric: string, device: string | undefined, rule: Rule) => Promise<void>
  removeRule: (metric: string, device: string | undefined) => Promise<void>
}) {
  const [busy, setBusy] = useState(false)
  const [feedback, setFeedback] = useState("")

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const fields = new FormData(e.currentTarget)
    setBusy(true)
    setFeedback("")
    try {
      await save(metric, s?.device_id, {
        threshold: Number(fields.get("threshold")),
        duration_seconds: Number(fields.get("seconds")),
      })
      setFeedback("规则已保存")
    } catch (e) {
      setFeedback((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function onDelete() {
    setBusy(true)
    setFeedback("")
    try {
      await removeRule(metric, s?.device_id)
      setFeedback("规则已删除")
    } catch (e) {
      setFeedback((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <article className={`min-w-0 rounded-lg border bg-card p-3${highlighted ? " ring-2 ring-primary/60" : ""}`}>
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <h4 className="text-sm font-semibold">
          {MONITOR_METRICS[metric] ?? metric}{" "}
          <small className="text-muted-foreground">{s?.unit ?? MONITOR_UNITS[metric]}</small>
        </h4>
        <div className="flex flex-wrap items-center gap-1">
          {highlighted && <Badge variant="primary">当前定位</Badge>}
          {extraBadge && <Badge variant="outline">{extraBadge}</Badge>}
        </div>
      </div>
      {s && monitorDeviceLabel(metric, s.device_id) && (
        <p className="break-all font-mono text-xs text-muted-foreground">
          {monitorDeviceLabel(metric, s.device_id)}
        </p>
      )}
      {!s ? (
        <p className="mt-2 text-sm text-muted-foreground">尚无采集样本</p>
      ) : (
        <>
          <p className="mt-1 font-mono text-sm">
            {s.latest.status === "ok"
              ? `${s.latest.value?.toLocaleString(undefined, { maximumSignificantDigits: 7 })} ${s.unit}`
              : MONITOR_STATES[s.latest.status]}
            {s.latest.status === "ok" && humanBytesHint(s.unit, s.latest.value) && (
              <span className="ml-1.5 text-xs text-muted-foreground">
                ({humanBytesHint(s.unit, s.latest.value)})
              </span>
            )}
            {s.stale && " · 采样已过期"}
          </p>
          <small className="text-muted-foreground">最近观测 {stamp(s.latest.at_ms)}</small>
          <Sparkline
            points={s.points}
            fromMs={detail.from_ms}
            toMs={detail.to_ms}
            maxGapMs={detail.max_gap_ms}
            ariaLabel={`${MONITOR_METRICS[s.metric] ?? s.metric} 历史曲线`}
            sampleCount={s.points.length}
          />
          {s.rule && (
            <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-xs">
              <span>
                规则 · 高于 {s.rule.threshold} {s.unit}，持续 {s.rule.duration_seconds} 秒
              </span>
              {admin && (
                <Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => void onDelete()}>
                  删除规则
                </Button>
              )}
            </div>
          )}
          {s.alerts.length > 0 && (
            <ul className="mt-2 space-y-1 text-xs" aria-label="告警记录">
              {s.alerts.map((a) => (
                <li key={a.opened_ms}>
                  {MONITOR_STATES[a.state]} · {stamp(a.opened_ms)}
                  {a.ended_ms && ` 至 ${stamp(a.ended_ms)}`} · &gt; {a.threshold} {s.unit} /{" "}
                  {a.duration_seconds}s
                </li>
              ))}
            </ul>
          )}
          {admin && (
            <details className="mt-2 text-sm">
              <summary className="cursor-pointer">{s.rule ? "调整告警规则" : "设置告警规则"}</summary>
              <form className="mt-2 flex flex-wrap items-end gap-2" onSubmit={submit}>
                <label>
                  阈值（{s.unit}）
                  <Input
                    name="threshold"
                    type="number"
                    className="mt-1 block w-28"
                    min="0"
                    max={metric === "gpu" || metric === "error_rate" ? 100 : undefined}
                    step="any"
                    required
                    defaultValue={s.rule?.threshold}
                  />
                </label>
                <label>
                  持续秒数
                  <Input
                    name="seconds"
                    type="number"
                    className="mt-1 block w-28"
                    min="1"
                    max="604800"
                    step="1"
                    required
                    defaultValue={s.rule?.duration_seconds}
                  />
                </label>
                <Button disabled={busy} type="submit">
                  {busy ? "保存中" : "保存规则"}
                </Button>
              </form>
            </details>
          )}
          {feedback && <p role="status" className="mt-1 text-xs text-muted-foreground">{feedback}</p>}
        </>
      )}
    </article>
  )
}

export function SkillTrendsPanel({
  session,
  targets,
  selectedTarget,
  onOpenSkills,
}: {
  session: Session
  targets: Target[]
  selectedTarget?: Target | null
  onOpenSkills?: () => void
}) {
  const [targetKey, setTargetKey] = useState(selectedTarget?.key ?? "")
  const activeTarget = useMemo(() => {
    if (targetKey) {
      const matched = targets.find((t) => t.key === targetKey)
      if (matched) return matched
    }
    if (selectedTarget) {
      return targets.find((t) => t.key === selectedTarget.key) ?? selectedTarget
    }
    return targets.find((t) => t.status !== "offline") ?? targets[0] ?? null
  }, [targetKey, targets, selectedTarget])

  const [skills, setSkills] = useState<PlatformSkillRecord[]>([])
  const [revision, setRevision] = useState(0)
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState("")

  useEffect(() => {
    const c = new AbortController()
    fetchPlatformSkills(session, {}, c.signal)
      .then((res) => { if (!c.signal.aborted) setSkills(res.skills || []) })
      .catch(() => {})
    return () => c.abort()
  }, [session])

  const skillOptions = useMemo(
    () => (activeTarget ? resolveTrendSkillOptions(activeTarget, skills) : []),
    [activeTarget, skills],
  )

  const [selectedSkill, setSelectedSkill] = useState("")
  const [range, setRange] = useState<SkillTrendRange>("24h")
  const [data, setData] = useState<MonitorMetricSeriesResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")

  const activeSkill = skillOptions.some((o) => o.slug === selectedSkill)
    ? selectedSkill
    : (skillOptions[0]?.slug ?? "")

  useEffect(() => {
    if (!activeTarget || !activeSkill) {
      setData(null)
      setLoading(false)
      return
    }
    const c = new AbortController()
    setLoading(true)
    setError("")
    fetchMonitorMetrics(
      session,
      { skill: activeSkill, target: `${activeTarget.cluster}/${activeTarget.instance}`, range },
      c.signal,
    )
      .then((res) => { if (!c.signal.aborted) setData(res) })
      .catch((e) => { if (!c.signal.aborted) setError((e as Error).message) })
      .finally(() => { if (!c.signal.aborted) setLoading(false) })
    return () => c.abort()
  }, [session, activeTarget?.cluster, activeTarget?.instance, activeSkill, range, revision])

  async function runSingleSkill(slug: string) {
    if (!activeTarget || !slug) return
    setBusy(true)
    setNotice("")
    try {
      const res = await triggerMonitorRun(session, {
        scope_mode: "targets",
        targets: [{ cluster: activeTarget.cluster, instance: activeTarget.instance }],
        skills: [slug],
      })
      setNotice(
        `能力包 ${slug} 执行完成（#${res.run.id}）：${res.run.summary || `写入 ${res.run.metrics_written} 条指标`}`,
      )
      setRevision((x) => x + 1)
    } catch (e) {
      setNotice((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  if (!activeTarget) {
    return (
      <EmptyState
        title="当前账号暂无可见的巡检目标"
        description="接入 Agent 或获得目标授权后，即可按能力包查看历史巡检指标趋势并按需触发采样。"
      />
    )
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3 border-b pb-3 text-sm">
        <div className="flex flex-wrap items-end gap-3">
          <label>
            目标来源
            <Select
              aria-label="选择巡检趋势目标"
              className="w-56 font-mono"
              value={activeTarget.key}
              onChange={(e) => setTargetKey(e.target.value)}
            >
              {targets.map((t) => (
                <option key={t.key} value={t.key}>
                  {t.cluster}/{t.instance}
                  {t.status === "offline" ? " · 离线" : ""}
                </option>
              ))}
            </Select>
          </label>
          <label>
            巡检能力包
            <Select value={activeSkill} disabled={skillOptions.length === 0} onChange={(e) => setSelectedSkill(e.target.value)}>
              {skillOptions.length === 0 ? (
                <option value="">暂无已启用能力包</option>
              ) : (
                skillOptions.map((o) => {
                  const cat = SKILL_CATEGORY_LABELS[o.category]
                  const prefix = cat && o.category !== "inspection" ? `[${cat}] ` : ""
                  return (
                    <option key={o.slug} value={o.slug}>
                      {prefix}{o.label} ({o.slug})
                    </option>
                  )
                })
              )}
            </Select>
          </label>
          <label>
            时间范围
            <Select value={range} onChange={(e) => setRange(e.target.value as SkillTrendRange)}>
              {SKILL_TREND_RANGES.map((r) => (
                <option key={r} value={r}>{r}</option>
              ))}
            </Select>
          </label>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            size="sm"
            variant="primary"
            disabled={busy || !activeSkill || activeTarget.status === "offline"}
            onClick={() => void runSingleSkill(activeSkill)}
          >
            {busy ? "执行中…" : "执行当前能力包"}
          </Button>
          <Button type="button" size="sm" onClick={() => setRevision((x) => x + 1)}>
            刷新趋势
          </Button>
          {onOpenSkills && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenSkills}>
              管理能力包
            </Button>
          )}
        </div>
      </div>

      {notice && <p role="status" className="text-sm text-muted-foreground">{notice}</p>}

      {error ? (
        <p role="alert" className="text-sm text-destructive">{error}</p>
      ) : loading && !data ? (
        <p role="status" className="text-sm text-muted-foreground">正在读取能力包巡检趋势…</p>
      ) : !activeSkill ? (
        <p className="text-sm text-muted-foreground">
          当前目标尚未启用任何巡检能力包，可在「插件中心 → 技能包」启用后采样。
        </p>
      ) : !data?.series?.length ? (
        <p className="text-sm text-muted-foreground">
          所选时间范围内尚无 <code className="font-mono">{activeSkill}</code> 的巡检指标样本，可点击「执行当前能力包」立即采样。
        </p>
      ) : (
        <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
          {data.series.map((s) => {
            const latest = s.points[s.points.length - 1]
            const hint = latest ? humanBytesHint(s.unit || "", latest.value) : ""
            return (
              <article key={s.key} className="min-w-0 rounded-lg border bg-card p-3">
                <div className="flex flex-wrap items-center justify-between gap-1.5">
                  <h4 className="text-sm font-semibold">
                    {s.label || s.key}{" "}
                    {s.unit && <small className="text-muted-foreground">{s.unit}</small>}
                  </h4>
                  <Badge variant="outline" className="font-mono text-2xs">{s.key}</Badge>
                </div>
                {latest && (
                  <>
                    <p className="mt-1 font-mono text-sm">
                      {latest.value.toLocaleString(undefined, { maximumSignificantDigits: 7 })}
                      {s.unit ? ` ${s.unit}` : ""}
                      {hint && <span className="ml-1.5 text-xs text-muted-foreground">({hint})</span>}
                    </p>
                    <small className="text-muted-foreground">最近巡检 {stamp(latest.at_ms)}</small>
                  </>
                )}
                <Sparkline
                  points={s.points.map((p) => ({ at_ms: p.at_ms, value: p.value, status: p.status }))}
                  fromMs={data.from_ms}
                  toMs={data.to_ms}
                  ariaLabel={`${s.label || s.key} 巡检趋势`}
                  sampleCount={s.points.length}
                />
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}

export function AgentMonitor({
  session,
  target,
  clusterId,
  initialFocus,
  onOpenInspection,
  onOpenSkillCenter,
}: {
  session: Session
  target: Target
  clusterId?: string
  initialFocus?: MonitorAssetFocus | null
  onOpenInspection?: () => void
  onOpenSkillCenter?: () => void
}) {
  const [kind, setKind] = useState(initialFocus?.type ?? "")
  const [selected, setSelected] = useState("")
  const [focusMetric, setFocusMetric] = useState(initialFocus?.metric ?? "")
  const [range, setRange] = useState<MonitorRange>("1h")
  const [revision, refresh] = useState(0)
  const [ns, setNs] = useState("")
  const [busyMode, setBusyMode] = useState<"" | "host" | "containers" | "apps" | "k8s_pods" | "inspect">("")
  const [notice, setNotice] = useState("")
  const [missingSkillsHint, setMissingSkillsHint] = useState(false)
  const [skills, setSkills] = useState<PlatformSkillRecord[]>([])
  const [namespaces, setNamespaces] = useState<string[]>([])
  const nsDatalistId = useId()

  const demo = Boolean(session.demo)
  const busy = busyMode !== ""
  const route = {
    cluster: target.cluster,
    instance: target.instance,
    ...(clusterId ? { cluster_id: clusterId } : {}),
  }

  useEffect(() => {
    const c = new AbortController()
    fetchPlatformSkills(session, {}, c.signal)
      .then((res) => { if (!c.signal.aborted) setSkills(res.skills || []) })
      .catch(() => {})
    if (target.kubernetes_available !== false) {
      assetGet<TargetManifestResponse>(
        "target-manifest", new URLSearchParams({ cluster: target.cluster, instance: target.instance }),
        c.signal,
      )
        .then((res) => {
          if (!c.signal.aborted) {
            setNamespaces(extractManifestNamespaces(res.manifest?.resources ?? []))
          }
        })
        .catch(() => {})
    }
    return () => c.abort()
  }, [session, demo, target.cluster, target.instance, target.kubernetes_available])

  const endpoint = "/api/assets/monitor"
  const listQuery = new URLSearchParams({ ...route, ...(kind ? { type: kind } : {}) })
  const catalog = useMonitorRead<{ assets: Asset[] }>(`${endpoint}?${listQuery}`, revision, demo)
  const assets = catalog.data?.assets

  useEffect(() => {
    if (!initialFocus) return
    setKind(initialFocus.type ?? "")
    setSelected("")
    setFocusMetric(initialFocus.metric ?? "")
  }, [initialFocus])

  useEffect(() => {
    if (!initialFocus || !assets?.length || selected) return
    const matched = matchMonitorAssetFocus(assets, initialFocus)
    if (matched) setSelected(monitorAssetKey(matched))
  }, [initialFocus, assets, selected])

  const asset = assets?.find((a) => monitorAssetKey(a) === selected) ?? assets?.[0]
  const detailUrl = asset ? `${endpoint}?${new URLSearchParams({ ...route, ...asset, range })}` : ""
  const detail = useMonitorRead<Detail>(detailUrl, revision, demo)

  async function collectByMode(mode: TargetMonitorCollectMode) {
    setBusyMode(mode)
    setNotice("")
    setMissingSkillsHint(false)
    try {
      const slug = resolveModeInspectionSkill(mode)
      const trimmedNs = ns.trim()
      const res = await triggerMonitorRun(session, {
        scope_mode: "targets",
        targets: [{ cluster: target.cluster, instance: target.instance }],
        skills: [slug],
        // 复用面板既有的命名空间作用域输入：交给 Skill 的声明输入 NAMESPACE，
        // 只把 kubectl top pods 收窄到该命名空间（CPU 前 100 个 Pod）。
        ...(mode === "k8s_pods" && trimmedNs ? { inputs: { NAMESPACE: trimmedNs } } : {}),
      })
      const label =
        mode === "host"
          ? "虚拟机/主机指标"
          : mode === "containers"
            ? "容器运行时指标"
            : mode === "apps"
              ? "应用响应/连接/错误率指标"
              : "K8s 集群与 Pod 指标"
      setNotice(
        `已通过能力包 ${slug} 完成 ${label} 采集（#${res.run.id}${trimmedNs ? `，命名空间 ${trimmedNs} 取 CPU 前 100 个 Pod` : ""}）：${res.run.summary || `写入 ${res.run.metrics_written} 条指标`}`,
      )
      if (mode === "containers" && kind && kind !== "container") setKind("container")
      if (mode === "apps" && kind && kind !== "app") setKind("app")
      if (mode === "host" && kind && kind !== "machine" && kind !== "kernel") setKind("machine")
      if (mode === "k8s_pods") {
        if (trimmedNs) setKind("namespace")
        else if (kind && kind !== "app" && kind !== "namespace") setKind("app")
        setSelected("")
      }
      refresh((x) => x + 1)
    } catch (e) {
      setNotice((e as Error).message)
    } finally {
      setBusyMode("")
    }
  }

  async function runTargetSkillInspect() {
    setBusyMode("inspect")
    setNotice("")
    setMissingSkillsHint(false)
    try {
      const targetSkills = resolveTargetInspectionSkills(target, skills)
      if (!targetSkills.length) {
        setMissingSkillsHint(true)
        setNotice("当前目标没有已启用的系统巡检技能，请先在「插件中心 → 技能包 (Skills)」启用。")
        return
      }
      const res = await triggerMonitorRun(session, {
        scope_mode: "targets",
        targets: [{ cluster: target.cluster, instance: target.instance }],
        skills: targetSkills,
      })
      setNotice(
        `一键巡检采集完成（#${res.run.id}，能力包：${targetSkills.join("、")}）：${res.run.summary || `写入 ${res.run.metrics_written} 条指标`}`,
      )
      refresh((x) => x + 1)
    } catch (e) {
      setNotice((e as Error).message)
    } finally {
      setBusyMode("")
    }
  }

  async function collect(e: FormEvent) {
    e.preventDefault()
    await collectByMode("k8s_pods")
  }

  async function save(metric: string, device_id: string | undefined, rule: Rule) {
    await request(endpoint, undefined, { ...route, ...asset, action: "rule", metric, device_id, ...rule }, demo)
    refresh((x) => x + 1)
    setNotice("规则已保存，从后续样本开始判定。")
  }

  async function removeRule(metric: string, device_id: string | undefined) {
    await request(endpoint, undefined, { ...route, ...asset, action: "delete_rule", metric, device_id }, demo)
    refresh((x) => x + 1)
    setNotice("告警规则已删除。")
  }

  return (
    <div className="space-y-4">
      <div className="card-surface space-y-2.5 p-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="primary"
              size="sm"
              disabled={busy || target.status === "offline"}
              onClick={() => void runTargetSkillInspect()}
            >
              {busyMode === "inspect" ? "巡检采集中…" : "立即巡检"}
            </Button>
            <span className="text-xs text-muted-foreground">
              仅采集当前来源下的主机 / 容器 / 站点{target.kubernetes_available !== false ? " / K8s 节点与 Pod" : ""} 指标，结果直接更新下方时序与告警；批量与能力包巡检趋势见「自动化」。
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {onOpenInspection && (
              <Button type="button" size="sm" variant="ghost" onClick={onOpenInspection}>
                前往自动化
              </Button>
            )}
            <Button type="button" size="sm" onClick={() => refresh((x) => x + 1)}>
              刷新观测
            </Button>
          </div>
        </div>

        <details className="border-t border-border/60 pt-2 text-sm">
          <summary className="cursor-pointer select-none text-xs text-muted-foreground hover:text-foreground">
            {sessionIsAdmin(session)
              ? "按项专项能力包采集（单项主机 / 容器 / 应用 / K8s Pod 采样，自动同步至全网资源总览）"
              : "按项专项能力包采集（单项主机 / 容器 / 应用 / K8s Pod 采样，同步更新当前目标监控视图）"}
          </summary>
          <div className="mt-2.5 flex flex-wrap items-end justify-between gap-3">
            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                size="sm"
                disabled={busy || target.status === "offline"}
                onClick={() => void collectByMode("host")}
              >
                {busyMode === "host" ? "采集中…" : "采集虚拟机 / 主机"}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={busy || target.status === "offline"}
                onClick={() => void collectByMode("containers")}
              >
                {busyMode === "containers" ? "采集中…" : "采集运行中容器"}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={busy || target.status === "offline"}
                onClick={() => void collectByMode("apps")}
              >
                {busyMode === "apps" ? "采集中…" : "采集应用指标"}
              </Button>
            </div>

            {target.kubernetes_available !== false && (
              <form onSubmit={collect} className="flex flex-wrap items-end gap-2">
                <label className="text-xs text-muted-foreground">
                  K8s 命名空间（可选作用域）
                  <Input
                    scale="sm"
                    list={namespaces.length ? nsDatalistId : undefined}
                    value={ns}
                    maxLength={63}
                    placeholder={namespaces[0] ? `例如 ${namespaces[0]}（留空全集群）` : "留空采集全集群"}
                    pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
                    onChange={(e) => setNs(e.target.value)}
                    className="mt-1 w-44 font-mono"
                  />
                  {namespaces.length > 0 && (
                    <datalist id={nsDatalistId}>
                      {namespaces.map((name) => (
                        <option key={name} value={name} />
                      ))}
                    </datalist>
                  )}
                </label>
                <Button type="submit" size="sm" disabled={busy || target.status === "offline"}>
                  {busyMode === "k8s_pods" ? "采集中…" : "采集 K8s Pod"}
                </Button>
              </form>
            )}
          </div>
        </details>
      </div>

      {notice && (
        <div role="status" className="flex flex-wrap items-center gap-2 text-sm">
          <span>{notice}</span>
          {missingSkillsHint && onOpenSkillCenter && (
            <Button type="button" size="sm" variant="ghost" onClick={onOpenSkillCenter}>
              前往技能包 (Skills)
            </Button>
          )}
        </div>
      )}

      <div className="flex flex-wrap items-end gap-2 text-sm">
        <label>
          资产类型
          <Select
            value={kind}
            onChange={(e) => {
              setKind(e.target.value)
              setSelected("")
            }}
          >
            <option value="">全部类型</option>
            {Object.entries(MONITOR_KINDS).map(([k, l]) => (
              <option key={k} value={k}>
                {l}
              </option>
            ))}
          </Select>
        </label>
        {asset && (
          <label>
            资产与来源
            <Select value={monitorAssetKey(asset)} onChange={(e) => setSelected(e.target.value)}>
              {assets?.map((a) => (
                <option value={monitorAssetKey(a)} key={monitorAssetKey(a)}>
                  {MONITOR_KINDS[a.type] ?? a.type} · {a.namespace && a.namespace + "/"}
                  {a.asset_id} · {monitorSourceName(a.origin)}
                </option>
              ))}
            </Select>
          </label>
        )}
        <label>
          时间范围
          <Select value={range} onChange={(e) => setRange(e.target.value as MonitorRange)}>
            {(Object.keys(MONITOR_RANGE_MS) as MonitorRange[]).map((r) => (
              <option key={r} value={r}>{r}</option>
            ))}
          </Select>
        </label>
      </div>
      {catalog.error || detail.error ? (
        <p role="alert">{catalog.error || detail.error}</p>
      ) : !assets ? (
        <p role="status">正在读取授权来源…</p>
      ) : !asset ? (
        <p className="text-sm text-muted-foreground">
          当前来源和类型尚无监控样本。若来源在线，可点击上方「立即巡检」或展开「按项专项能力包采集」即时采样。
        </p>
      ) : !detail.data ? (
        <p role="status">正在读取时间序列…</p>
      ) : (
        <>
          <p className="text-xs text-muted-foreground">
            {monitorSourceName(asset.origin)} · <span className="font-mono">{target.cluster}/{target.instance}</span> ·{" "}
            {asset.origin === "exporter" ? "采集器观测时间" : "Agent 隧道 / 巡检采样时间"} · 缺样或间隔超过 5 分钟时曲线断开
          </p>
          <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
            {(() => {
              const memVal = detail.data!.series.find((s) => s.metric === "memory" && s.latest.status === "ok")?.latest.value
              const limVal = detail.data!.series.find((s) => s.metric === "memory_limit" && s.latest.status === "ok")?.latest.value
              const memRatio =
                asset.type === "container" && memVal != null && limVal != null && limVal > 0
                  ? `占上限 ${((memVal / limVal) * 100).toFixed(1)}%`
                  : undefined
              return visibleMetricsForAsset(asset, detail.data!.series.map((s) => s.metric)).flatMap((metric) => {
                const matches = detail.data!.series.filter((series) => series.metric === metric)
                const cards: Array<Series | undefined> = matches.length ? matches : [undefined]
                return cards.map((series) => (
                  <MetricCard
                    key={JSON.stringify([monitorAssetKey(asset), metric, series?.device_id])}
                    metric={metric}
                    series={series}
                    detail={detail.data!}
                    extraBadge={metric === "memory" ? memRatio : undefined}
                    highlighted={Boolean(focusMetric) && metric === focusMetric}
                    admin={sessionIsAdmin(session)}
                    save={save}
                    removeRule={removeRule}
                  />
                ))
              })
            })()}
          </div>
        </>
      )}
    </div>
  )
}
