import { isDemoRuntimeActive } from "../demo/world.ts"
import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "../core/network-error.ts"

export interface ControlPlaneFindingContext {
  source?: string
  run_id?: string
  skill_slug?: string
  cluster?: string
  instance?: string
  check_id?: string
  check_name?: string
  status?: string
  detail?: string
  extracted_urls?: string[]
}

export interface ControlPlaneRetestHint {
  skill: string
  cluster: string
  instance: string
  label: string
}

export interface ControlPlaneAIPlan {
  action: string
  title: string
  summary: string
  risk: "low" | "medium" | "high"
  permitted: boolean
  permission_reason?: string
  expected_revision?: number
  params: Record<string, unknown>
  diff?: Record<string, unknown>
  impact: string[]
  warnings?: string[]
  retest_hint?: ControlPlaneRetestHint
}

export interface ControlPlaneAIPlanResponse {
  ok: boolean
  planner: "llm" | "deterministic"
  model?: string
  explanation: string
  plans: ControlPlaneAIPlan[]
}

export interface ControlPlaneAIExecuteResponse {
  ok: boolean
  action: string
  summary: string
  previous_revision?: number
  revision?: number
  verified: boolean
  details?: Record<string, unknown>
  retest_hint?: ControlPlaneRetestHint
}

const HTTP_URL_RE = /https?:\/\/[^\s<>"'()（）\],;，。；]+/gi

export function extractFindingUrls(...texts: Array<string | undefined | null>): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const text of texts) {
    if (!text) continue
    for (const match of text.matchAll(HTTP_URL_RE)) {
      const cleaned = match[0].replace(/[.,;:!?）)\]。，；]+$/, "")
      try {
        const parsed = new URL(cleaned)
        if (parsed.protocol !== "http:" && parsed.protocol !== "https:") continue
        if (parsed.username || parsed.password || parsed.search || parsed.hash) continue
        const path = parsed.pathname || "/"
        const canonical = `${parsed.protocol}//${parsed.hostname.toLowerCase()}${path}`
        if (!seen.has(canonical)) {
          seen.add(canonical)
          out.push(canonical)
        }
      } catch {
        continue
      }
    }
  }
  return out
}

export function buildFindingContextFromCheck(input: {
  source?: string
  runId?: string
  skillSlug?: string
  cluster?: string
  instance?: string
  checkId?: string
  checkName?: string
  status?: string
  detail?: string
}): ControlPlaneFindingContext {
  const urls = extractFindingUrls(input.checkName, input.detail)
  return {
    ...(input.source ? { source: input.source } : {}),
    ...(input.runId ? { run_id: input.runId } : {}),
    ...(input.skillSlug ? { skill_slug: input.skillSlug } : {}),
    ...(input.cluster ? { cluster: input.cluster } : {}),
    ...(input.instance ? { instance: input.instance } : {}),
    ...(input.checkId ? { check_id: input.checkId } : {}),
    ...(input.checkName ? { check_name: input.checkName } : {}),
    ...(input.status ? { status: input.status } : {}),
    ...(input.detail ? { detail: input.detail } : {}),
    ...(urls.length > 0 ? { extracted_urls: urls } : {}),
  }
}

export function defaultDisposalPromptForFinding(finding?: ControlPlaneFindingContext | null): string {
  if (!finding) return ""
  const url = finding.extracted_urls?.[0] ?? extractFindingUrls(finding.check_name, finding.detail)[0]
  if (url) {
    return `请分析告警关联的站点 ${url} 在台账与监控规则中的配置，给出调整阈值、暂停探活或下线清理方案`
  }
  if (finding.check_name) {
    return `请分析告警「${finding.check_name}」关联的台账与监控规则，给出调整或处置方案`
  }
  return ""
}

export function controlPlaneRiskLabel(risk: ControlPlaneAIPlan["risk"]): {
  label: string
  variant: "default" | "warning" | "danger"
} {
  if (risk === "high") return { label: "高风险", variant: "danger" }
  if (risk === "medium") return { label: "需确认", variant: "warning" }
  return { label: "低风险", variant: "default" }
}

const CONTROL_PLANE_MUTATION_RE =
  /(删除|删掉|清理|移除|去掉|不要了|下线|停用|禁用|暂停|启用|恢复|新增|添加|\bdelete\b|\bremove\b|\bdrop\b|\bdisable\b|\benable\b)/i
const CONTROL_PLANE_ASSET_NOUN_RE =
  /(资产|台账|业务系统|网站入口|站点入口|网站探活|探活|机器资产|主机资产|目录资产|定时巡检|巡检计划|告警规则|监控规则|这个站点|该站点|这个网站|该网站|此站点|此网站)/i
const CONTROL_PLANE_STRONG_NOUN_RE =
  /(资产台账|业务系统|机器资产|目录资产|定时巡检|巡检计划|告警规则|监控规则)/i
const RUNTIME_WORKLOAD_NOUN_RE =
  /(\bpod\b|\bpods\b|\bdeployment\b|\bcontainer\b|\bdocker\b|\bhelm\b|容器|镜像缓存|磁盘|日志|缓存|进程|临时文件|\/tmp|\/var\/|nginx|systemd|k8s|kubectl)/i
const DISCOVERY_QUESTION_RE =
  /(来自哪里|来自哪|部署在哪|跑在哪|在哪台|哪个节点|哪个集群|哪个命名空间|哪台机器|是什么|怎么|为什么|查一下|排查|定位|来源)/i

export function shouldRoutePromptToControlPlaneAI(raw: string): boolean {
  const text = raw.trim()
  if (!text) return false
  if (!CONTROL_PLANE_MUTATION_RE.test(text)) return false
  const hasUrl = extractFindingUrls(text).length > 0
  if (CONTROL_PLANE_STRONG_NOUN_RE.test(text)) return true
  if (CONTROL_PLANE_ASSET_NOUN_RE.test(text)) {
    if (DISCOVERY_QUESTION_RE.test(text) && !hasUrl) return false
    if (hasUrl) return true
    if (!RUNTIME_WORKLOAD_NOUN_RE.test(text)) return true
  }
  return false
}

export function formatControlPlanePlanReply(result: ControlPlaneAIPlanResponse): string {
  if (!result.plans || result.plans.length === 0) {
    return (
      result.explanation ||
      "未在当前账号可见的控制面资产台账中匹配到可执行变更；如需在目标节点上执行命令，可在右侧「控制面 AI 助手」抽屉中点击「改为交给节点 Agent 执行」。"
    )
  }
  const lines: string[] = [
    `已根据 DoOps 控制面资产台账生成 **${result.plans.length}** 项受控变更计划，并已在右侧「**控制面 AI 助手**」抽屉中展开，请核对影响面后点击「**确认执行**」：`,
    "",
  ]
  result.plans.forEach((plan, index) => {
    const risk = controlPlaneRiskLabel(plan.risk).label
    const perm = plan.permitted ? "" : "（当前账号无执行权限）"
    lines.push(`${index + 1}. **${plan.title}**（${risk}）${perm} — ${plan.summary}`)
  })
  lines.push(
    "",
    "> 控制面资产写入均经人工确认、乐观锁校验与审计回读；若您实际希望在目标节点上排查或执行运维命令，可在右侧抽屉中点击「改为交给节点 Agent 执行」。",
  )
  return lines.join("\n")
}

export async function requestControlPlaneAIPlan(
  message: string,
  finding?: ControlPlaneFindingContext | null,
): Promise<ControlPlaneAIPlanResponse> {
  if (isDemoRuntimeActive()) {
    const { demoControlPlaneAIPlan } = await import("../demo/demo.ts")
    return demoControlPlaneAIPlan(message, finding)
  }
  const res = await consoleFetch("/api/control-plane/ai/plan", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      message: message.trim(),
      ...(finding ? { finding } : {}),
    }),
  })
  const data = await readJsonObject(res)
  if (!res.ok) {
    const msg =
      typeof data?.message === "string"
        ? data.message
        : typeof data?.error === "string"
          ? data.error
          : ""
    throw new Error(msg || httpGatewayErrorMessage(res.status, "生成控制面变更计划失败"))
  }
  return {
    ok: Boolean(data?.ok),
    planner: data?.planner === "llm" ? "llm" : "deterministic",
    model: typeof data?.model === "string" ? data.model : undefined,
    explanation: typeof data?.explanation === "string" ? data.explanation : "",
    plans: Array.isArray(data?.plans) ? (data.plans as ControlPlaneAIPlan[]) : [],
  }
}

export async function executeControlPlaneAIPlan(
  plan: Pick<ControlPlaneAIPlan, "action" | "expected_revision" | "params">,
): Promise<ControlPlaneAIExecuteResponse> {
  if (isDemoRuntimeActive()) {
    const { demoControlPlaneAIExecute } = await import("../demo/demo.ts")
    return demoControlPlaneAIExecute(plan)
  }
  const res = await consoleFetch("/api/control-plane/ai/execute", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      action: plan.action,
      ...(typeof plan.expected_revision === "number" ? { expected_revision: plan.expected_revision } : {}),
      params: plan.params,
    }),
  })
  const data = await readJsonObject(res)
  if (!res.ok) {
    const msg =
      typeof data?.message === "string"
        ? data.message
        : typeof data?.error === "string"
          ? data.error
          : ""
    throw new Error(msg || httpGatewayErrorMessage(res.status, "执行控制面变更失败"))
  }
  return {
    ok: Boolean(data?.ok),
    action: typeof data?.action === "string" ? data.action : plan.action,
    summary: typeof data?.summary === "string" ? data.summary : "变更已执行",
    previous_revision: typeof data?.previous_revision === "number" ? data.previous_revision : undefined,
    revision: typeof data?.revision === "number" ? data.revision : undefined,
    verified: Boolean(data?.verified),
    details: data?.details && typeof data.details === "object" ? (data.details as Record<string, unknown>) : undefined,
    retest_hint:
      data?.retest_hint && typeof data.retest_hint === "object"
        ? (data.retest_hint as ControlPlaneRetestHint)
        : undefined,
  }
}

export async function triggerControlPlaneRetest(hint: ControlPlaneRetestHint): Promise<{ runId?: string }> {
  if (isDemoRuntimeActive()) {
    const { demoControlPlaneRetest } = await import("../demo/demo.ts")
    return demoControlPlaneRetest(hint)
  }
  const res = await consoleFetch("/api/monitor/runs", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      scope_mode: "targets",
      targets: [{ cluster: hint.cluster, instance: hint.instance }],
      skills: [hint.skill],
    }),
  })
  const data = await readJsonObject(res)
  if (!res.ok) {
    const msg =
      typeof data?.message === "string"
        ? data.message
        : typeof data?.error === "string"
          ? data.error
          : ""
    throw new Error(msg || httpGatewayErrorMessage(res.status, "触发复检失败"))
  }
  const run = data?.run as Record<string, unknown> | undefined
  return { runId: typeof run?.id === "string" ? run.id : undefined }
}
