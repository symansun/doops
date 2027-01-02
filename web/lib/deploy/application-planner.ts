import { ApiClientError, apiPost } from "../core/api-client.ts"
import type { Session, Target } from "../core/client.ts"
import { containsCredentialMaterial } from "./deployment.ts"
import type { ApplicationPlan } from "./application-task.ts"

const fields = new Set<keyof ApplicationPlan>([
  "runtime", "action", "release", "namespace", "chart", "values", "credentials",
  "version", "workload", "directory", "revision", "domain",
])

function sensitive(text: string) {
  return containsCredentialMaterial(text) ||
    /(?:密码|口令|私钥|密钥|令牌|password|passwd|token|secret|api[_-]?key|authorization|cookie)\s*["']?\s*(?:[:：=]|\s+|是|为)\s*\S|:\/\/[^/?#\s]*@/i.test(text)
}

// Only the Gateway's no-tool planner may supply draft fields. Never dispatch a chat or an operation.
export async function planApplication(
  session: Session, target: Target, intent: string, signal: AbortSignal,
): Promise<Partial<ApplicationPlan>> {
  signal.throwIfAborted()
  if (session.demo) throw new Error("演示会话未接入部署模型，请登录已配置模型的环境后继续。")
  if (!target?.cluster || !target.instance || target.status === "offline") throw new Error("请先选择在线部署目标。")
  // The caller joins this user’s turns in chronological order. Preserve corrections and line breaks.
  const question = intent.trim()
  if (!question || question.length > 4000) throw new Error("请补充部署需求，多轮输入合计不超过 4000 字。")
  if (sensitive(question)) throw new Error("请移除敏感内容，只提供已登记的凭据资源名。")
  const data = await apiPost<{ ok: boolean; plan?: Record<string, unknown> }>("/api/terminal/ai", {
    cluster: target.cluster, instance: target.instance, session_id: "app-deploy-" + crypto.randomUUID(),
    action: "application-plan", question,
  }, { signal }).catch(error => {
    if (error instanceof ApiClientError) {
      if (error.code === "model_provider_not_configured") throw new Error("当前目标未配置可用模型，请配置模型后继续。")
      if (error.code === "invalid_application_plan") throw new Error("模型返回的部署信息无法核实，请补充具体需求。")
      if (error.code === "terminal_ai_gateway_unsupported") throw new Error("当前网关不支持部署计划，请升级网关。")
    }
    throw error
  })
  signal.throwIfAborted()
  // An explicit empty object is a valid first turn. An absent plan is a protocol error.
  const { plan } = data
  if (data.ok !== true || !plan || typeof plan !== "object" || Array.isArray(plan) ||
    Object.keys(data).some(key => key !== "ok" && key !== "plan") || Object.entries(plan).some(([key, value]) =>
      !fields.has(key as keyof ApplicationPlan) || typeof value !== "string" || !value.trim() || sensitive(value) ||
      (key === "runtime" ? !["helm", "compose"].includes(value) : key === "action" ? !["deploy", "rollback"].includes(value) : !question.includes(value)))) {
    throw new Error("模型返回的部署信息无法核实，请补充具体需求。")
  }
  return plan as Partial<ApplicationPlan>
}
