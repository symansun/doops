import type { Target } from "../core/client.ts"
import type { AssetPage } from "../../components/assets/asset-inventory-panel"
import type {
  AutomationSubTab,
  CatalogKind,
  ObservabilityPage,
  SecurityPage,
} from "./console-views.ts"
import type { MonitorRunItemRecord, MonitorRunRecord } from "../monitor/monitor-engine.ts"

export type ReturnOrigin =
  | { view: "home"; label?: string }
  | { view: "assets"; page: AssetPage; label?: string }
  | { view: "observability"; page: ObservabilityPage; label?: string }
  | { view: "security"; page: SecurityPage; vulnId?: string; label?: string }
  | { view: "tasks"; sub: AutomationSubTab; runId?: string; label?: string }
  | { view: "plugin"; pluginId: string; label: string }
  | { view: "catalog"; kind: CatalogKind; label?: string }
  | { view: "files"; path?: string; label?: string }
  | { view: "overview"; label?: string }

export interface AiFollowUpRequest {
  prompt: string
  target?: Target | null
  dedicatedSessionId?: string
  autoSend?: boolean
  origin?: ReturnOrigin | null
}

export interface MonitorRunQuickPrompt {
  id: string
  label: string
  prompt: string
}

export function returnOriginLabel(
  origin: ReturnOrigin,
  helpers?: {
    assetLabel?: (page: AssetPage) => string
    observabilityLabel?: (page: ObservabilityPage) => string
  },
): string {
  if (origin.view === "plugin") {
    return origin.label.startsWith("返回") ? origin.label : `返回 ${origin.label}`
  }
  if (origin.label) return origin.label
  switch (origin.view) {
    case "home":
      return "返回首页"
    case "assets":
      return helpers?.assetLabel ? helpers.assetLabel(origin.page) : "返回资产台账"
    case "observability":
      return helpers?.observabilityLabel ? helpers.observabilityLabel(origin.page) : "返回监控中心"
    case "security":
      return origin.vulnId ? `返回漏洞 #${origin.vulnId}` : "返回安全中心"
    case "tasks":
      if (origin.runId) return `返回执行报告 #${origin.runId}`
      if (origin.sub === "runs") return "返回执行记录"
      if (origin.sub === "trends") return "返回巡检趋势"
      if (origin.sub === "bg") return "返回一次性后台执行"
      return "返回计划任务"
    case "catalog":
      return "返回资源目录"
    case "files":
      return "返回文件库"
    case "overview":
      return "返回 Agent 概览"
  }
}

export function resolveMonitorRunSessionId(run: Pick<MonitorRunRecord, "id" | "ai_analysis">): string {
  const recorded = run.ai_analysis?.session_id?.trim()
  return recorded || `run-ai-${run.id}`
}

export function resolveMonitorRunFollowUpTarget(
  run: Pick<MonitorRunRecord, "ai_analysis">,
  items: readonly Pick<MonitorRunItemRecord, "cluster" | "instance">[],
  targets: readonly Target[],
  fallbackTarget?: Target | null,
): Target | null {
  const byClusterInstance = (cluster?: string, instance?: string): Target | null => {
    const c = cluster?.trim()
    const i = instance?.trim()
    if (!c || !i) return null
    return targets.find((t) => t.cluster === c && t.instance === i) ?? null
  }
  const fromAnalysis = byClusterInstance(run.ai_analysis?.target_cluster, run.ai_analysis?.target_instance)
  if (fromAnalysis) return fromAnalysis

  for (const item of items) {
    const match = byClusterInstance(item.cluster, item.instance)
    if (match && match.status !== "offline") return match
  }
  if (fallbackTarget && fallbackTarget.status !== "offline") return fallbackTarget
  for (const item of items) {
    const match = byClusterInstance(item.cluster, item.instance)
    if (match) return match
  }
  return fallbackTarget ?? targets.find((t) => t.status !== "offline") ?? null
}

export function buildMonitorRunQuickPrompts(
  run: Pick<MonitorRunRecord, "id" | "failed_checks" | "warning_checks" | "offline_targets" | "skills">,
  skillLabels: readonly string[] = [],
): MonitorRunQuickPrompt[] {
  const hasProblems = run.failed_checks > 0 || run.warning_checks > 0 || run.offline_targets > 0
  const skillHint = skillLabels.length > 0 ? `（关联能力包：${skillLabels.join("、")}）` : ""
  if (!hasProblems) {
    return [
      {
        id: "trend",
        label: "对比近期趋势",
        prompt: `基于巡检报告 #${run.id}${skillHint}，对比近期巡检状态，指出潜在退化趋势或可优化项（只读分析）。`,
      },
      {
        id: "blindspot",
        label: "核查潜在盲区",
        prompt: `基于巡检报告 #${run.id}${skillHint}，检查本次探测是否还有监控盲区或未覆盖的关键指标（只读分析）。`,
      },
    ]
  }
  return [
    {
      id: "root-cause",
      label: "深挖严重异常根因",
      prompt: `基于巡检报告 #${run.id}${skillHint}，优先针对严重/高危异常做只读取证，定位共同根因并区分单点故障与上游/网络层问题。`,
    },
    {
      id: "blindspot",
      label: "核查当前盲区与日志",
      prompt: `基于巡检报告 #${run.id}${skillHint}，按报告中的「当前盲区」拉取源站、反代或主机日志，补充实证并验证推测（先只读核查，不执行变更）。`,
    },
    {
      id: "remediation",
      label: "生成修复与验证清单",
      prompt: `基于巡检报告 #${run.id}${skillHint}，按影响面给出分优先级的修复方案、变更前检查项与复检验证步骤（先给方案，不直接变更）。`,
    },
  ]
}

export function buildMonitorRunFollowUpPrompt({
  run,
  items,
  question,
  runTitle,
  skillLabels = [],
}: {
  run: Pick<MonitorRunRecord, "id" | "summary" | "failed_checks" | "warning_checks" | "passed_checks" | "skills" | "ai_analysis">
  items: readonly Pick<MonitorRunItemRecord, "cluster" | "instance" | "asset_name" | "status" | "reason" | "checks">[]
  question: string
  runTitle?: string
  skillLabels?: readonly string[]
}): string {
  const trimmed = question.trim()
  const lines: string[] = [trimmed]

  const metaParts = [`执行报告 #${run.id}`]
  if (runTitle) metaParts.push(`任务：${runTitle}`)
  if (run.skills && run.skills.length > 0) {
    metaParts.push(`关联 Skill：${run.skills.join(", ")}`)
  } else if (skillLabels.length > 0) {
    metaParts.push(`关联能力包：${skillLabels.join("、")}`)
  }

  lines.push("", "---", `背景上下文（${metaParts.join(" · ")}）：`)
  if (run.summary) lines.push(`- 巡检摘要：${run.summary}`)
  lines.push(`- 统计：严重/失败 ${run.failed_checks}，告警 ${run.warning_checks}，通过 ${run.passed_checks}`)

  const analysis = run.ai_analysis
  if (analysis?.status === "completed" && analysis.summary) {
    // 即使原 run-ai-<runId> 会话因 Pod 重建丢失，也保留精炼的研判结论兜底
    const compact = analysis.summary.length > 1600 ? `${analysis.summary.slice(0, 1600)}…` : analysis.summary
    lines.push("- AI 批次研判摘要：", compact)
  } else {
    const anomalous = items
      .filter((it) => it.status !== "pass" && it.status !== "skipped")
      .slice(0, 12)
    if (anomalous.length > 0) {
      lines.push("- 异常明细摘录：")
      for (const it of anomalous) {
        const badChecks = (it.checks ?? [])
          .filter((c) => c.status === "critical" || c.status === "warning")
          .slice(0, 3)
          .map((c) => `${c.name}(${c.status}${c.detail ? `: ${c.detail.slice(0, 80)}` : ""})`)
          .join("; ")
        lines.push(`  - [${it.status}] ${it.cluster}/${it.instance} ${it.asset_name || ""}${it.reason ? ` · ${it.reason.slice(0, 100)}` : ""}${badChecks ? ` · ${badChecks}` : ""}`)
      }
    }
  }
  if (run.skills && run.skills.length > 0) {
    lines.push(`- 提示：如需核对原始探测明细，可直接调用已安装技能（${run.skills.join(" / ")}）或目标主机只读命令取证。`)
  }
  return lines.join("\n")
}
