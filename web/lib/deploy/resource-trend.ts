import type { Session, Target } from "../core/client.ts"
import { round2 } from "../core/format.ts"
import { fetchMonitorMetricSeries, type MonitorMetricSeriesResponse } from "../monitor/monitor-metrics.ts"
import { resolveCoreTargetInspectionSkillMap } from "../plugins/types.ts"

const dayMs = 24 * 60 * 60 * 1000
const staleMs = 15 * 60 * 1000 // Same cutoff as the Gateway's direct-agent inspection snapshots.

export async function deploymentTrend(
  session: Session, target: Target, runtime: "helm" | "compose", signal: AbortSignal,
): Promise<{ lines: string[]; warnings: string[]; gaps: string[] }> {
  signal.throwIfAborted()
  const lines: string[] = [], warnings: string[] = [], gaps: string[] = []
  const unavailable = (message: string) => ({ lines, warnings, gaps: [message] })
  if (session.demo) return unavailable("演示会话没有真实资源趋势，请登录后复核。")
  if (!target?.cluster || !target.instance || target.status === "offline") return unavailable("请选择在线目标后查看资源趋势。")

  const kube = runtime === "helm"
  const skills = resolveCoreTargetInspectionSkillMap()
  const skill = kube ? skills.k8s : skills.host
  const { cluster, instance } = target
  let data: MonitorMetricSeriesResponse
  try {
    data = await fetchMonitorMetricSeries(session, { skill, cluster, instance, range: "24h", directOnly: true }, signal)
  } catch (error) {
    signal.throwIfAborted()
    if (error instanceof Error && /401|403|forbidden|unauthorized|无权|权限|未登录|管理员/i.test(error.message)) {
      return unavailable("无权查看资源趋势，请确认目标监控权限。")
    }
    return unavailable("无法读取资源趋势，请检查巡检服务和网络。")
  }
  signal.throwIfAborted()
  if (data?.skill !== skill || data.cluster !== cluster || data.instance !== instance || data.range !== "24h" ||
      !Number.isSafeInteger(data.to_ms) || !Number.isSafeInteger(data.from_ms) || data.to_ms - data.from_ms !== dayMs ||
      !Array.isArray(data.series)) return unavailable("巡检目标或时间窗不匹配，请刷新后复核。")
  if (Math.abs(Date.now() - data.to_ms) > staleMs) return unavailable("巡检时间窗已偏离当前时间，请刷新并核对时钟。")
  if (data.source !== "direct") return unavailable("网关未确认巡检来源，无法判断目标自身负载。")
  if (!data.series.length) return unavailable("近 24 小时没有资源巡检数据，请检查巡检任务。")

  const metrics = [
    [kube ? "node_cpu_pct" : "cpu_percent", "CPU ", "核对 CPU 余量并考虑错峰部署"],
    [kube ? "node_mem_pct" : "memory_percent", "内存", "核对可用内存和应用需求"],
    [kube ? "node_disk_max_pct" : "disk_percent", "磁盘", "确认拉取镜像和回滚所需空间"],
  ]
  for (const [key, name, advice] of metrics) {
    const matches = data.series.filter(series => series?.key === key)
    const series = matches[0]
    if (matches.length !== 1 || series.unit !== "%" || !Array.isArray(series.points) || !series.points.length) {
      gaps.push(`${name}使用率缺失或格式异常，请检查巡检采集。`)
      continue
    }
    const points = series.points.filter(p => Number.isSafeInteger(p?.at_ms) && p.at_ms >= data.from_ms && p.at_ms <= data.to_ms &&
      Number.isFinite(p.value) && p.value >= 0 && (p.value <= 100 || (kube && key !== "node_disk_max_pct")) &&
      !/^(error|unknown|offline|skipped)$/i.test(p.status ?? ""))
    if (!points.length) {
      gaps.push(`${name}没有有效样本，请检查巡检任务。`)
      continue
    }
    const latest = points.reduce((last, p) => p.at_ms >= last.at_ms ? p : last)
    const peak = points.reduce((max, p) => Math.max(max, p.value), 0)
    const stale = data.to_ms - latest.at_ms > staleMs
    const reduced = series.downsampled || series.point_count > series.points.length
    const partial = points.length !== series.points.length
    if (stale) gaps.push(`${name}样本已超过 15 分钟，请重新巡检。`)
    if (reduced) gaps.push(`${name}已抽样，请复核当前使用率。`)
    if (partial) gaps.push(`${name}已排除无效样本，请复核巡检结果。`)
    if (points.length === 1) gaps.push(`${name}仅有一个样本，无法判断趋势。`)
    const label = reduced ? "最近保留样本" : stale || partial ? "最近有效样本" : "最新"
    lines.push(`${name}${label} ${round2(latest.value)}%，24 小时峰值 ${round2(peak)}%`)
    if (peak >= 80) {
      const threshold = peak >= 90 ? 90 : 80
      const subject = label === "最新" && latest.value >= threshold ? "使用率" : "峰值"
      warnings.push(`${name}${subject}${threshold === 90 ? "高" : "偏高"}，建议先${advice}。`)
    }
  }
  if (lines.length) lines.unshift(kube
    ? "集群 CPU 和内存按已采集用量占可分配量计算，非 requests。磁盘取节点最高占比。"
    : "主机巡检使用率，部署前还需核对应用增量。")
  return { lines, warnings, gaps }
}
