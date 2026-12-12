"use client"

import { useMemo, useRef, useState } from "react"
import { Check, CircleAlert, Loader2, ShieldCheck } from "lucide-react"
import { callTool, extractText, sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { TOOLS, randomSession } from "@/lib/gateway"
import { assetMutationEndpoint, assetRequest, type AssetMutationEndpoint } from "@/lib/assets"
import { Badge, Button, Card, CardContent, CardHeader, CardTitle, EmptyState, StatusBanner, Table, TableBody, TableCell, TableHead, TableHeader, TableRow, Textarea } from "@/components/ui"
import type { SkillPluginView } from "@/lib/plugins/types"

type InventoryChange = {
  id?: string
  endpoint?: string
  method?: string
  operation?: string
  kind?: string
  asset_id?: string
  name?: string
  environment?: string
  cluster?: string
  instance?: string
  revision?: number
  expected_revision?: number
  body?: Record<string, unknown>
  request?: Record<string, unknown>
  before?: unknown
  after?: unknown
  details?: Record<string, unknown>
}

type InventoryPlan = {
  plan_id?: string
  intent?: string
  scope?: string
  requires_confirmation?: boolean
  changes?: InventoryChange[]
  unresolved?: string[]
  errors?: string[]
  checks?: unknown[]
  before?: unknown
  verification?: unknown
  rollback?: unknown
}

type ApplyResult = {
  index: number
  change: InventoryChange
  status: "success" | "failed"
  message: string
  response?: unknown
}

function jsonCandidate(text: string): unknown {
  const trimmed = text.trim()
  const fenced = trimmed.match(/```(?:json)?\s*([\s\S]*?)```/i)?.[1]
  const candidate = fenced?.trim() || trimmed
  try {
    return JSON.parse(candidate)
  } catch {
    const start = candidate.indexOf("{")
    const end = candidate.lastIndexOf("}")
    if (start >= 0 && end > start) return JSON.parse(candidate.slice(start, end + 1))
    throw new Error("Agent 未返回可解析的结构化 JSON 计划")
  }
}

function hasCredentialMaterial(value: unknown, key = ""): boolean {
  const suspicious = /passwd|token|secret|private[_-]?key|client[_-]certificate|api[_-]?key|credential[_-]?payload/i
  if (suspicious.test(key)) return true
  if (typeof value === "string") return suspicious.test(value) || /\bsk-[A-Za-z0-9_-]{16,}\b/.test(value)
  if (Array.isArray(value)) return value.some((item) => hasCredentialMaterial(item, key))
  if (value && typeof value === "object") {
    return Object.entries(value).some(([childKey, childValue]) => hasCredentialMaterial(childValue, childKey))
  }
  return false
}

function normalizePlan(value: unknown): InventoryPlan {
  if (!value || typeof value !== "object") throw new Error("Agent 返回的计划不是 JSON 对象")
  const raw = value as Record<string, unknown>
  const changes = Array.isArray(raw.changes) ? raw.changes.filter((item): item is InventoryChange => Boolean(item && typeof item === "object")) : []
  const plan: InventoryPlan = {
    plan_id: typeof raw.plan_id === "string" ? raw.plan_id : undefined,
    intent: typeof raw.intent === "string" ? raw.intent : undefined,
    scope: typeof raw.scope === "string" ? raw.scope : undefined,
    requires_confirmation: raw.requires_confirmation !== false,
    changes,
    unresolved: Array.isArray(raw.unresolved) ? raw.unresolved.filter((item): item is string => typeof item === "string") : [],
    errors: Array.isArray(raw.errors) ? raw.errors.filter((item): item is string => typeof item === "string") : [],
    checks: Array.isArray(raw.checks) ? raw.checks : [],
    before: raw.before,
    verification: raw.verification,
    rollback: raw.rollback,
  }
  if (hasCredentialMaterial(plan)) throw new Error("计划包含凭据字段或凭据载荷，已停止处理")
  return plan
}

function displayValue(value: unknown): string {
  if (value == null || value === "") return "—"
  if (typeof value === "string" || typeof value === "number" || typeof value === "boolean") return String(value)
  try {
    return JSON.stringify(value)
  } catch {
    return "—"
  }
}

function changeLabel(change: InventoryChange): string {
  return change.name || change.asset_id || change.id || change.kind || "未命名资产"
}

function changeBody(change: InventoryChange): Record<string, unknown> {
  const endpoint = assetMutationEndpoint(change.endpoint || change.kind || "")
  const action = change.operation || (change.method || "POST").toLowerCase()
  const revision = change.expected_revision ?? change.revision
  const supplied = change.body && typeof change.body === "object"
    ? change.body
    : change.request && typeof change.request === "object"
      ? change.request
      : null
  if (supplied) {
    const body = { ...supplied }
    if (revision !== undefined) {
      const revisionKey = endpoint === "machines" || endpoint === "systems" ? "expected_revision" : "revision"
      if (body[revisionKey] === undefined) body[revisionKey] = revision
    }
    return body
  }
  if (endpoint === "machines") {
    if (action === "delete") return {}
    return {
      action: action === "update" ? "update" : "create",
      machine: {
        asset_id: change.asset_id || change.id || "",
        name: change.name || "",
        kind: change.kind === "vm" ? "vm" : "physical",
        address: typeof change.details?.address === "string" ? change.details.address : "",
        cluster: change.cluster || "",
        instance: change.instance || "",
        tags: Array.isArray(change.details?.tags) ? change.details.tags : [],
      },
      ...(revision !== undefined ? { expected_revision: revision } : {}),
    }
  }
  if (endpoint === "systems") {
    if (action === "delete") return {}
    return {
      action: action === "update" ? "update" : "create",
      system: {
        asset_id: change.asset_id || change.id || "",
        name: change.name || "",
        owner: typeof change.details?.owner === "string" ? change.details.owner : "",
        active: change.details?.active !== false,
        deployments: Array.isArray(change.details?.deployments) ? change.details.deployments : [],
      },
      ...(revision !== undefined ? { expected_revision: revision } : {}),
    }
  }
  if (endpoint === "catalog") {
    return {
      op: action === "update" || action === "delete" ? action : "create",
      id: change.id || change.asset_id || "",
      kind: change.kind || "database",
      name: change.name || "",
      environment: change.environment || "",
      cluster: change.cluster || "",
      instance: change.instance || "",
      details: change.details || {},
      ...(revision !== undefined ? { revision } : {}),
    }
  }
  if (endpoint === "workspace") {
    return {
      kind: change.kind || "machine",
      asset_id: change.asset_id || change.id || "",
      cluster: change.cluster || "",
      instance: change.instance || "",
      assigned: action !== "remove" && action !== "delete",
    }
  }
  return {}
}

function verificationQuery(endpoint: AssetMutationEndpoint, body: Record<string, unknown>): URLSearchParams | undefined {
  const query = new URLSearchParams()
  if (endpoint === "catalog") {
    const kind = typeof body.kind === "string" ? body.kind.trim() : ""
    if (!kind) return undefined
    query.set("kind", kind)
  } else if (endpoint === "workspace") {
    const cluster = typeof body.cluster === "string" ? body.cluster.trim() : ""
    const instance = typeof body.instance === "string" ? body.instance.trim() : ""
    if (!cluster || !instance) return undefined
    query.set("cluster", cluster)
    query.set("instance", instance)
  }
  if (endpoint === "machines" || endpoint === "systems") return query
  return query
}

export function planContainsAdminOnlyMutations(changes: readonly Pick<InventoryChange, "endpoint">[]): boolean {
  return changes.some((change) => {
    const endpoint = assetMutationEndpoint(change.endpoint || "")
    return endpoint === "machines" || endpoint === "systems" || endpoint === "workspace"
  })
}

export function AssetInventoryWorkbench({
  session,
  sessionId,
  target,
  view,
}: {
  session: Session
  sessionId?: string
  target?: Target | null
  view: SkillPluginView
}) {
  const isAdmin = sessionIsAdmin(session)
  const [request, setRequest] = useState("")
  const [plan, setPlan] = useState<InventoryPlan | null>(null)
  const [results, setResults] = useState<ApplyResult[]>([])
  const [phase, setPhase] = useState<"idle" | "planning" | "previewed" | "applying" | "applied" | "partial_failure" | "error">("idle")
  const [error, setError] = useState("")
  const fallbackSession = useRef(randomSession("asset-inventory"))
  const activePlanRef = useRef<string | undefined>(undefined)
  const hasChanges = Boolean(plan?.changes?.length)
  const hasAdminOnlyMutations = !isAdmin && planContainsAdminOnlyMutations(plan?.changes ?? [])
  const planHasErrors = Boolean(plan?.errors?.length || plan?.unresolved?.length)
  const busy = phase === "planning" || phase === "applying"
  const title = view.title || "一句话资产编目"

  async function createPlan() {
    const sentence = request.trim()
    if (!sentence || !target || busy) return
    setPhase("planning")
    setError("")
    setPlan(null)
    setResults([])
    activePlanRef.current = undefined
    let output = ""
    try {
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.prompt,
          arguments: {
            session_id: sessionId || fallbackSession.current,
            operation: "ask",
            skill: "asset-inventory",
            response_format: "json",
            instruction: [
              "请使用 asset-inventory Skill 处理下面的一句话。",
              "只返回 JSON 对象，不要 Markdown。查询或变更都必须先读取当前事实和 revision。",
              "变更计划必须停在 previewed，changes 中为每项提供 endpoint、operation、body 或 request、expected_revision。",
              "允许 endpoint 仅为 catalog（kind 仅 database/image/repository；网站已并入 systems.websites[]，禁止 catalog kind=website）、workspace、machines、systems。不要包含密码、Token、私钥或凭据载荷。",
              `目标节点：${target.cluster}/${target.instance}`,
              `用户需求：${sentence}`,
            ].join("\n"),
          },
        },
        (event) => {
          if (event.type === "output") output += `${event.data}\n`
          if (event.type === "result") output += extractText(event.result)
        },
      )
      const nextPlan = normalizePlan(jsonCandidate(output))
      activePlanRef.current = nextPlan.plan_id
      setPlan(nextPlan)
      setPhase("previewed")
    } catch (err) {
      setError(err instanceof Error ? err.message : "生成资产计划失败")
      setPhase("error")
    }
  }

  async function applyPlan() {
    if (!plan || !hasChanges || !target || phase === "applying") return
    if (hasAdminOnlyMutations) {
      setError("当前计划包含平台级 CMDB（machines/systems/workspace）写入，仅平台管理员可执行。")
      return
    }
    if (!activePlanRef.current || activePlanRef.current !== plan.plan_id) {
      setError("当前预览缺少有效 plan_id，已停止写入")
      return
    }
    if (!plan.requires_confirmation) {
      setError("当前计划没有明确的确认标记，已停止写入")
      return
    }
    setPhase("applying")
    setError("")
    const nextResults: ApplyResult[] = []
    for (const [index, change] of (plan.changes || []).entries()) {
      const endpoint = assetMutationEndpoint(change.endpoint || "")
      if (!endpoint) {
        nextResults.push({ index, change, status: "failed", message: "缺少受支持的资产 endpoint" })
        continue
      }
      const body = changeBody(change)
      if (Object.keys(body).length === 0) {
        nextResults.push({ index, change, status: "failed", message: "当前资产接口不支持该操作，未提交写入" })
        continue
      }
      if (endpoint === "catalog" && String(body.kind ?? "").trim().toLowerCase() === "website") {
        nextResults.push({ index, change, status: "failed", message: "网站资源已统一并入业务系统（systems.websites[]），请勿再写入 catalog(kind=website)" })
        continue
      }
      if (hasCredentialMaterial(body)) {
        nextResults.push({ index, change, status: "failed", message: "请求包含凭据字段，已拒绝提交" })
        continue
      }
      try {
        const response = await assetRequest(endpoint, body)
        const query = verificationQuery(endpoint, body)
        if (!query) {
          nextResults.push({ index, change, status: "failed", message: "写入已收到 Gateway 响应，但缺少回读范围，未标记为成功", response })
          continue
        }
        let verification: unknown
        if (endpoint === "machines" || endpoint === "systems") {
          verification = await assetRequest(endpoint)
        } else {
          verification = await assetRequest(endpoint, undefined, query)
        }
        nextResults.push({ index, change, status: "success", message: "已写入并完成资产回读", response: { write: response, verification } })
      } catch (err) {
        nextResults.push({ index, change, status: "failed", message: err instanceof Error ? err.message : "资产写入失败" })
      }
    }
    setResults(nextResults)
    const failed = nextResults.filter((item) => item.status === "failed").length
    setPhase(failed === 0 ? "applied" : failed === nextResults.length ? "error" : "partial_failure")
    if (failed > 0) setError("部分资产未写入，请根据每项错误刷新当前版本后重新生成计划")
  }

  const statusText = useMemo(() => ({
    idle: "输入一句话生成只读盘点或变更预览",
    planning: "Agent 正在读取资产事实并生成结构化计划…",
    previewed: "计划已生成，核对后再明确确认写入",
    applying: "正在逐项提交，保留每项真实响应…",
    applied: "计划已全部写入",
    partial_failure: "计划部分写入，请处理失败项",
    error: "操作未完成",
  } as const)[phase], [phase])

  return (
    <Card>
      <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
        <CardTitle className="text-sm">{title}</CardTitle>
        <Badge variant={phase === "applied" ? "success" : phase === "error" || phase === "partial_failure" ? "danger" : "outline"}>
          {statusText}
        </Badge>
      </CardHeader>
      <CardContent className="space-y-4">
        {!target && (
          <p className="py-3 text-xs text-muted-foreground">
            暂无可用目标：选择在线 Agent 后才能生成资产计划。
          </p>
        )}
        <label className="block space-y-1.5 text-xs">
          <span className="font-medium text-foreground">一句话需求</span>
          <Textarea value={request} onChange={(event) => setRequest(event.target.value)} disabled={busy || !target} placeholder="例如：登记生产订单数据库，或把 node-01 标记为 GPU 节点…" className="min-h-24" />
        </label>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-mono text-2xs text-muted-foreground">目标：{target ? `${target.cluster}/${target.instance}` : "暂无"}</span>
          <Button type="button" size="sm" variant="primary" disabled={!request.trim() || !target || busy} onClick={() => void createPlan()}>
            {phase === "planning" ? <Loader2 className="size-3.5 animate-spin" /> : <ShieldCheck className="size-3.5" />}
            生成预览
          </Button>
        </div>
        {error && <StatusBanner tone="error"><div className="flex items-start gap-2"><CircleAlert className="mt-0.5 size-4 shrink-0" />{error}</div></StatusBanner>}
        {plan && (
          <div className="space-y-3 border-t pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="text-xs"><span className="font-medium">计划 {plan.plan_id || "未命名"}</span>{plan.intent && <span className="ml-2 text-muted-foreground">{plan.intent}</span>}</div>
              <Button type="button" size="sm" variant="primary" disabled={!hasChanges || planHasErrors || hasAdminOnlyMutations || phase !== "previewed"} onClick={() => void applyPlan()}>
                <Check className="size-3.5" />确认并写入
              </Button>
            </div>
            {hasAdminOnlyMutations && (
              <StatusBanner tone="warning">
                当前计划包含平台级 CMDB（machines / systems / workspace）写入，仅平台管理员可执行；普通成员可只读盘点或写入授权目标的资源目录（catalog）。
              </StatusBanner>
            )}
            <Table>
              <TableHeader><TableRow><TableHead>资产</TableHead><TableHead>接口</TableHead><TableHead>操作</TableHead><TableHead>版本</TableHead><TableHead>请求</TableHead></TableRow></TableHeader>
              <TableBody>
                {(plan.changes || []).map((change, index) => (
                  <TableRow key={change.id || `${change.asset_id}-${index}`}>
                    <TableCell>{changeLabel(change)}</TableCell>
                    <TableCell className="font-mono text-xs">{change.endpoint || "—"}</TableCell>
                    <TableCell>{change.operation || "create"}</TableCell>
                    <TableCell className="font-mono">{displayValue(change.expected_revision ?? change.revision)}</TableCell>
                    <TableCell className="max-w-64 truncate font-mono text-xs">{displayValue(change.body || change.request || change.after)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {plan.errors && plan.errors.length > 0 && <StatusBanner tone="error">计划错误：{plan.errors.join("；")}</StatusBanner>}
            {plan.unresolved && plan.unresolved.length > 0 && <StatusBanner tone="warning">未决问题：{plan.unresolved.join("；")}</StatusBanner>}
            {results.length > 0 && (
              <div className="space-y-2">
                <p className="text-xs font-medium">写入结果</p>
                {results.map((result) => <div key={result.index} className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/25 px-2.5 py-2 text-xs"><span>{changeLabel(result.change)}</span><span className={result.status === "success" ? "text-success" : "text-destructive"}>{result.message}</span></div>)}
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}
