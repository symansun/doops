"use client"

import { useEffect, useMemo, useState } from "react"
import { ChevronRight, Layers, LayoutGrid, Puzzle, RefreshCw, Search } from "lucide-react"
import { CONSOLE_NAV_ICONS } from "@/components/plugins/registry"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardFooter,
  EmptyState,
  FilterBar,
  Input,
  PageHeader,
  Skeleton,
  StatusBanner,
} from "@/components/ui"
import type { Session } from "@/lib/client"
import {
  fetchMonitorLatestMetricsForWidgets,
  formatMetricValue,
  type MonitorLatestMetricItem,
} from "@/lib/monitor-metrics"
import {
  APP_CENTER_FILTERS,
  collectAppCenterMetricPairs,
  countAppCenterByFilter,
  extractAppPreviewMetrics,
  filterAppCenterPlugins,
  formatAppTargetCompatibility,
  getAppOriginBadge,
  listAppCenterPlugins,
  pickAppPreviewMetricValue,
  type AppCenterFilterId,
} from "@/lib/plugins/app-center"
import {
  PLUGIN_CATEGORY_LABELS,
  type PluginStateResponse,
  type PluginView,
} from "@/lib/plugins/types"

export function AppCenterPanel({
  session,
  pluginState,
  pluginStatus = "ready",
  pluginError = "",
  onRefreshPlugins,
  onOpenPlugin,
  onOpenPluginCenter,
}: {
  session: Session
  pluginState: PluginStateResponse | null
  pluginStatus?: "loading" | "ready" | "unsupported" | "error"
  pluginError?: string
  onRefreshPlugins?: () => Promise<void>
  onOpenPlugin?: (pluginId: string) => void
  onOpenPluginCenter?: () => void
}) {
  const [filter, setFilter] = useState<AppCenterFilterId>("all")
  const [query, setQuery] = useState("")
  const [refreshing, setRefreshing] = useState(false)
  const [metricsRefreshTick, setMetricsRefreshTick] = useState(0)
  const [metricItems, setMetricItems] = useState<MonitorLatestMetricItem[]>([])
  const [metricsLoading, setMetricsLoading] = useState(false)
  const [metricsError, setMetricsError] = useState("")

  const allApps = useMemo(() => listAppCenterPlugins(pluginState), [pluginState])
  const filterCounts = useMemo(() => countAppCenterByFilter(allApps), [allApps])
  const filteredApps = useMemo(
    () => filterAppCenterPlugins(allApps, filter, query),
    [allApps, filter, query],
  )

  const metricPairs = useMemo(() => collectAppCenterMetricPairs(allApps), [allApps])
  const pairsSignature = useMemo(
    () => metricPairs.map((pair) => `${pair.skill}:${pair.key}`).join(","),
    [metricPairs],
  )

  useEffect(() => {
    if (metricPairs.length === 0) {
      setMetricItems([])
      setMetricsError("")
      setMetricsLoading(false)
      return
    }
    const ctrl = new AbortController()
    const timeout = setTimeout(() => ctrl.abort(), 10_000)
    setMetricsLoading(true)
    setMetricsError("")
    fetchMonitorLatestMetricsForWidgets(session, metricPairs, ctrl.signal)
      .then((res) => {
        if (ctrl.signal.aborted) return
        setMetricItems(res.items || [])
        setMetricsError(res.partialErrors.length > 0 ? res.partialErrors[0] : "")
        setMetricsLoading(false)
      })
      .catch((err) => {
        if (ctrl.signal.aborted) {
          setMetricsError("部分应用指标摘要加载超时（10 秒），可点击刷新重试")
        } else {
          setMetricsError(err instanceof Error ? err.message : "应用指标摘要加载失败")
        }
        setMetricsLoading(false)
      })
      .finally(() => clearTimeout(timeout))
    return () => {
      clearTimeout(timeout)
      ctrl.abort()
    }
  }, [session, pairsSignature, metricsRefreshTick])

  const bySkillKey = useMemo(() => {
    const map = new Map<string, MonitorLatestMetricItem>()
    for (const item of metricItems) {
      map.set(`${item.skill}:${item.key}`, item)
    }
    return map
  }, [metricItems])

  async function handleRefresh() {
    setRefreshing(true)
    try {
      if (onRefreshPlugins) {
        await onRefreshPlugins()
      }
      setMetricsRefreshTick((tick) => tick + 1)
    } finally {
      setRefreshing(false)
    }
  }

  function openApp(plugin: PluginView) {
    onOpenPlugin?.(plugin.id)
  }

  return (
    <section aria-label="应用看板" className="min-w-0 space-y-4">
      <PageHeader
        title="应用看板"
        badge={
          <Badge variant="outline" className="font-mono">
            共 {allApps.length} 个可用应用
          </Badge>
        }
        description="集中查看并进入全部已启用的运维、安全与自定义看板应用"
        actions={
          <>
            <Button
              type="button"
              size="sm"
              variant="default"
              disabled={refreshing}
              onClick={() => void handleRefresh()}
            >
              <RefreshCw
                className={`size-3.5 ${refreshing || metricsLoading ? "animate-spin" : ""}`}
                aria-hidden="true"
              />
              {refreshing ? "刷新中…" : "刷新"}
            </Button>
            {onOpenPluginCenter && (
              <Button type="button" size="sm" variant="primary" onClick={onOpenPluginCenter}>
                <Puzzle className="size-3.5" aria-hidden="true" />
                管理插件与能力包
              </Button>
            )}
          </>
        }
      />

      {pluginStatus === "error" && pluginError && (
        <StatusBanner tone="error">{pluginError}</StatusBanner>
      )}
      {metricsError && (
        <StatusBanner tone="warning" compact>
          {metricsError}
        </StatusBanner>
      )}

      <FilterBar className="justify-between">
        <div className="flex flex-wrap items-center gap-1" role="group" aria-label="按分类筛选应用">
          {APP_CENTER_FILTERS.map((item) => {
            const active = filter === item.id
            const count = filterCounts[item.id]
            return (
              <Button
                key={item.id}
                type="button"
                size="sm"
                variant={active ? "primary" : "ghost"}
                aria-pressed={active}
                onClick={() => setFilter(item.id)}
              >
                <span>{item.label}</span>
                <span className="ml-1 font-mono text-2xs opacity-80">{count}</span>
              </Button>
            )
          })}
        </div>
        <div className="relative w-full sm:w-64">
          <Search
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
            aria-hidden="true"
          />
          <Input
            scale="sm"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="搜索应用名称、说明或标识…"
            aria-label="搜索应用"
            className="pl-8"
          />
        </div>
      </FilterBar>

      {pluginStatus === "loading" && allApps.length === 0 ? (
        <div role="status" aria-label="正在加载应用看板" className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {Array.from({ length: 6 }).map((_, index) => (
            <Card key={index}>
              <CardContent className="space-y-3 p-4">
                <div className="flex items-center gap-3">
                  <Skeleton className="size-9 rounded-lg" />
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <Skeleton className="h-4 w-32" />
                    <Skeleton className="h-3 w-20" />
                  </div>
                </div>
                <Skeleton className="h-8 w-full" />
                <div className="grid grid-cols-3 gap-2">
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      ) : allApps.length === 0 ? (
        <EmptyState
          icon={<LayoutGrid className="size-8" aria-hidden="true" />}
          title="当前暂无已启用的看板应用"
          description={onOpenPluginCenter ? "前往能力配置切换场景包、启用内置运维/安全插件，或安装自定义与外部插件包。" : "当前暂无已启用的看板应用，可联系平台管理员启用场景与插件。"}
          action={
            onOpenPluginCenter ? (
              <Button type="button" size="sm" variant="primary" onClick={onOpenPluginCenter}>
                <Puzzle className="size-3.5" aria-hidden="true" />
                管理插件与能力包
              </Button>
            ) : undefined
          }
        />
      ) : filteredApps.length === 0 ? (
        <EmptyState
          icon={<Search className="size-8" aria-hidden="true" />}
          title="没有找到匹配的应用"
          description="请尝试切换分类筛选或清空搜索关键词。"
          action={
            <Button
              type="button"
              size="sm"
              variant="default"
              onClick={() => {
                setFilter("all")
                setQuery("")
              }}
            >
              重置筛选条件
            </Button>
          }
        />
      ) : (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {filteredApps.map((plugin) => {
            const iconKey = plugin.manifest?.plugin.icon || "layers"
            const Icon = CONSOLE_NAV_ICONS[iconKey] || Layers
            const title = plugin.manifest?.plugin.name || plugin.name
            const description = plugin.manifest?.plugin.description || plugin.description
            const origin = getAppOriginBadge(plugin)
            const categoryLabel = PLUGIN_CATEGORY_LABELS[plugin.category] ?? plugin.category
            const targetCompat = formatAppTargetCompatibility(plugin.manifest?.capabilities?.target_modes)
            const previewSpecs = extractAppPreviewMetrics(plugin)
            const slug = (plugin.skill_slug || "").trim().toLowerCase()
            const matchedMetrics = previewSpecs.map((spec) => ({
              spec,
              point: slug ? bySkillKey.get(`${slug}:${spec.key}`) : undefined,
            }))
            const hasAnyMetricSample = matchedMetrics.some((entry) => Boolean(entry.point))
            const reportingTargets = Math.max(
              0,
              ...matchedMetrics.map((entry) => entry.point?.reporting_targets ?? 0),
            )
            const hasCritical = matchedMetrics.some((entry) => entry.point?.status === "critical")
            const hasWarning = matchedMetrics.some((entry) => entry.point?.status === "warning")

            return (
              <Card
                key={plugin.id}
                onClick={() => openApp(plugin)}
                className="flex cursor-pointer flex-col justify-between transition-colors hover:border-primary/50"
              >
                <CardContent className="flex flex-1 flex-col gap-3 p-4">
                  <div className="flex items-start gap-3">
                    <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">
                      <Icon width={18} height={18} aria-hidden="true" />
                    </span>
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex items-center justify-between gap-2">
                        <h2 className="truncate text-sm font-semibold text-foreground">{title}</h2>
                        {hasCritical ? (
                          <Badge variant="danger" className="shrink-0">
                            严重
                          </Badge>
                        ) : hasWarning ? (
                          <Badge variant="warning" className="shrink-0">
                            告警
                          </Badge>
                        ) : null}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge variant={origin.variant}>{origin.label}</Badge>
                        <Badge variant="default">{categoryLabel}</Badge>
                      </div>
                    </div>
                  </div>

                  <p className="line-clamp-2 text-xs leading-relaxed text-muted-foreground">
                    {description || "提供专项运维监测、基线分析与受控操作能力。"}
                  </p>

                  <div className="mt-auto">
                    {metricsLoading && metricItems.length === 0 && previewSpecs.length > 0 ? (
                      <div className="grid grid-cols-3 gap-2">
                        {previewSpecs.map((spec) => (
                          <Skeleton key={spec.key} className="h-12 w-full rounded-md" />
                        ))}
                      </div>
                    ) : previewSpecs.length > 0 && hasAnyMetricSample ? (
                      <div
                        className={
                          previewSpecs.length === 1
                            ? "grid grid-cols-1 gap-2"
                            : previewSpecs.length === 2
                              ? "grid grid-cols-2 gap-2"
                              : "grid grid-cols-3 gap-2"
                        }
                      >
                        {matchedMetrics.map(({ spec, point }) => {
                          const toneClass =
                            point?.status === "critical"
                              ? "text-destructive"
                              : point?.status === "warning"
                                ? "text-warning"
                                : "text-foreground"
                          return (
                            <div
                              key={spec.key}
                              className="min-w-0 rounded-md border border-border/70 bg-muted/25 px-2 py-1.5"
                            >
                              <div className="truncate text-2xs text-muted-foreground" title={spec.label}>
                                {spec.label}
                              </div>
                              {point ? (
                                <div className={`mt-0.5 truncate font-mono text-xs font-semibold tabular-nums ${toneClass}`}>
                                  {formatMetricValue(
                                    pickAppPreviewMetricValue(spec, point),
                                    spec.unit || point.unit,
                                  )}
                                </div>
                              ) : (
                                <div className="mt-0.5 truncate text-2xs text-muted-foreground">暂无采样</div>
                              )}
                            </div>
                          )
                        })}
                      </div>
                    ) : (
                      <div className="flex items-center justify-between rounded-md border border-dashed border-border/70 bg-muted/15 px-2.5 py-2 text-xs text-muted-foreground">
                        <span>暂无采样</span>
                        <span className="truncate font-mono text-2xs">进入看板发起采集</span>
                      </div>
                    )}
                  </div>
                </CardContent>

                <CardFooter className="flex items-center justify-between gap-2 border-t border-border/60 px-4 py-2.5">
                  <div className="min-w-0 truncate font-mono text-2xs text-muted-foreground">
                    <span>{targetCompat}</span>
                    {reportingTargets > 0 ? <span> · 覆盖 {reportingTargets} 节点</span> : null}
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="shrink-0"
                    onClick={(event) => {
                      event.stopPropagation()
                      openApp(plugin)
                    }}
                  >
                    打开看板
                    <ChevronRight className="size-3.5" aria-hidden="true" />
                  </Button>
                </CardFooter>
              </Card>
            )
          })}
        </div>
      )}
    </section>
  )
}
