"use client"

import { copyToClipboard } from "@/lib/core/clipboard"
import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react"
import {
  createWebhook,
  deleteWebhook,
  listWebhookDeliveries,
  listWebhooks,
  rotateWebhookSecret,
  testWebhook,
  updateWebhook,
  type AdminWebhookCreateInput,
  type AdminWebhookDelivery,
  type AdminWebhookEndpoint,
  type AdminWebhookProvider,
  type AdminWebhookProviderOptions,
  type AdminWebhookUpdateInput,
} from "@/lib/admin/admin"
import type { Session } from "@/lib/core/client"
import { formatDateTime, formatNumber } from "@/lib/core/format"
import { useAppDialog } from "../extensions/app-dialog"
import {
  BanIcon,
  CheckIcon,
  CopyIcon,
  HistoryIcon,
  KeyIcon,
  PencilIcon,
  PlusIcon,
  RefreshIcon,
  SendIcon,
  TrashIcon,
} from "../shared/icons"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Checkbox,
  DataTable,
  DataTableEllipsis,
  DataTableRowActions,
  Input,
  Modal,
  Select,
  StatusBanner,
  Textarea,
  type DataTableRowAction,
} from "../ui"

const WEBHOOK_EVENTS = [
  { value: "execution.finished", label: "操作执行完成" },
  { value: "execution.outcome_unknown", label: "执行结果未知" },
  { value: "background_task.finished", label: "后台任务完成" },
  { value: "admin.mutation", label: "平台管理变更" },
  { value: "credential.changed", label: "凭据生命周期变更" },
  { value: "auth.event", label: "登录与安全事件" },
  { value: "monitor.alert.opened", label: "监控告警打开" },
  { value: "monitor.alert.resolved", label: "监控告警恢复" },
  { value: "inspection.run.finished", label: "巡检运行完成" },
  { value: "agent.connected", label: "Agent 已连接" },
  { value: "agent.disconnected", label: "Agent 已断开" },
] as const

const WEBHOOK_SCENARIOS = [
  { value: "k8s", label: "Kubernetes 治理" },
  { value: "ai_ops", label: "AI 助手运维" },
  { value: "database", label: "数据库治理 (DoSql)" },
  { value: "website", label: "网站与边缘路由" },
  { value: "host_shell", label: "主机与 SSH 运维" },
  { value: "terminal", label: "交互式终端" },
  { value: "workspace", label: "文件与知识库" },
  { value: "credential", label: "凭据治理" },
  { value: "platform_admin", label: "平台管理" },
  { value: "auth_security", label: "认证与安全" },
  { value: "observability", label: "监控与巡检" },
] as const

const DINGTALK_ERROR_HINTS: Record<string, string> = {
  dingtalk_security_rejected: "钉钉安全校验拒绝（请核对加签密钥/关键词/IP白名单）",
  dingtalk_rate_limited: "触发钉钉限流（20条/分钟），系统将自动退避重试",
  dingtalk_invalid_token: "钉钉 access_token 无效或机器人已删除",
  dingtalk_api_error: "钉钉接口拒绝请求",
  dingtalk_server_error: "钉钉服务端异常，系统将自动重试",
  dingtalk_invalid_response: "钉钉返回了无法解析的响应",
}

type WebhookFormState = {
  name: string
  provider: AdminWebhookProvider
  url: string
  signSecret: string
  clearSignSecret: boolean
  description: string
  eventTypes: string[]
  scenarios: string[]
  mutationOnly: boolean
  excludeInternal: boolean
  actorUsernamesText: string
  keyword: string
  atMobilesText: string
  atAllOnRisk: boolean
  consoleUrl: string
  scopeCluster: string
  scopeInstance: string
  enabled: boolean
}


type SecretState = {
  endpointName: string
  secret: string
}

function errorStatus(error: unknown): number | undefined {
  if (typeof error !== "object" || error === null) return undefined
  const status = (error as { status?: unknown }).status
  return typeof status === "number" ? status : undefined
}

function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback
}

function splitCommaList(raw: string): string[] {
  return raw
    .split(/[,，\n]+/)
    .map((item) => item.trim())
    .filter(Boolean)
}

function emptyForm(): WebhookFormState {
  return {
    name: "",
    provider: "generic",
    url: "",
    signSecret: "",
    clearSignSecret: false,
    description: "",
    eventTypes: [],
    scenarios: [],
    mutationOnly: false,
    excludeInternal: false,
    actorUsernamesText: "",
    keyword: "",
    atMobilesText: "",
    atAllOnRisk: false,
    consoleUrl: "",
    scopeCluster: "",
    scopeInstance: "",
    enabled: true,
  }
}

function formFromEndpoint(endpoint: AdminWebhookEndpoint): WebhookFormState {
  const provider: AdminWebhookProvider = endpoint.provider === "dingtalk" ? "dingtalk" : "generic"
  const opts = endpoint.provider_options
  return {
    name: endpoint.name || "",
    provider,
    // The API intentionally never returns the URL or sign_secret. A blank value
    // on edit means preserve the stored secret instead of revealing it.
    url: "",
    signSecret: "",
    clearSignSecret: false,
    description: endpoint.description || "",
    eventTypes: Array.isArray(endpoint.event_types) ? endpoint.event_types : [],
    scenarios: Array.isArray(endpoint.scenarios) ? endpoint.scenarios : [],
    mutationOnly: endpoint.mutation_only === true,
    excludeInternal: endpoint.exclude_internal === true,
    actorUsernamesText: Array.isArray(endpoint.actor_usernames) ? endpoint.actor_usernames.join(", ") : "",
    keyword: opts?.keyword || "",
    atMobilesText: Array.isArray(opts?.at_mobiles) ? opts.at_mobiles.join(", ") : "",
    atAllOnRisk: opts?.at_all_on_risk === true,
    consoleUrl: opts?.console_url || "",
    scopeCluster: endpoint.scope_cluster || "",
    scopeInstance: endpoint.scope_instance || "",
    enabled: endpoint.enabled !== false,
  }
}

function endpointStatus(endpoint: AdminWebhookEndpoint): { label: string; variant: "success" | "warning" } {
  return endpoint.enabled ? { label: "已启用", variant: "success" } : { label: "已停用", variant: "warning" }
}

function providerLabel(provider?: string): string {
  return provider === "dingtalk" ? "钉钉群机器人" : "标准 Webhook"
}

function eventLabel(value: string): string {
  return WEBHOOK_EVENTS.find((event) => event.value === value)?.label || value
}

function scenarioLabel(value: string): string {
  return WEBHOOK_SCENARIOS.find((scenario) => scenario.value === value)?.label || value
}

function deliveryErrorLabel(category?: string): string {
  if (!category) return "—"
  const hint = DINGTALK_ERROR_HINTS[category]
  return hint ? `${category} · ${hint}` : category
}

function scopeLabel(endpoint: AdminWebhookEndpoint): string {
  const cluster = endpoint.scope_cluster?.trim()
  const instance = endpoint.scope_instance?.trim()
  if (!cluster && !instance) return "全局"
  if (cluster && instance) return "集群 " + cluster + " / 实例 " + instance
  if (cluster) return "集群 " + cluster
  return "实例 " + instance
}

function deliveryStatusVariant(status: string): "success" | "danger" | "warning" | "default" {
  if (status === "delivered" || status === "succeeded" || status === "success") return "success"
  if (status === "failed" || status === "dead" || status === "discarded") return "danger"
  if (status === "pending" || status === "delivering" || status === "retrying") return "warning"
  return "default"
}

function deliveryStatusLabel(status: string): string {
  const labels: Record<string, string> = {
    delivered: "已送达",
    succeeded: "成功",
    success: "成功",
    failed: "失败",
    dead: "终止重试",
    discarded: "已丢弃",
    pending: "等待中",
    delivering: "发送中",
    retrying: "等待重试",
  }
  return labels[status] || status || "未知"
}

function formatEndpointTime(value: string | number | undefined): string {
  return formatDateTime(value, { fallback: "—" })
}

function formatDeliveryTime(value: number | undefined): string {
  return formatDateTime(value, { unit: "ms", fallback: "—" })
}

function isValidUrl(value: string): boolean {
  try {
    const parsed = new URL(value)
    return parsed.protocol === "http:" || parsed.protocol === "https:"
  } catch {
    return false
  }
}

export function AdminWebhooksPanel({ session }: { session: Session }) {
  const { confirm, dialog } = useAppDialog()
  const [endpoints, setEndpoints] = useState<AdminWebhookEndpoint[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<unknown>(null)
  const [busyAction, setBusyAction] = useState<string | null>(null)
  const [editingEndpoint, setEditingEndpoint] = useState<AdminWebhookEndpoint | null>(null)
  const [formOpen, setFormOpen] = useState(false)
  const [form, setForm] = useState<WebhookFormState>(emptyForm)
  const [formError, setFormError] = useState("")
  const [secretState, setSecretState] = useState<SecretState | null>(null)
  const [copyState, setCopyState] = useState<"idle" | "copied" | "failed">("idle")
  const [deliveriesEndpoint, setDeliveriesEndpoint] = useState<AdminWebhookEndpoint | null>(null)
  const [deliveries, setDeliveries] = useState<AdminWebhookDelivery[]>([])
  const [deliveriesLoading, setDeliveriesLoading] = useState(false)
  const [deliveriesError, setDeliveriesError] = useState("")
  const [selectedEndpointIds, setSelectedEndpointIds] = useState<string[]>([])
  const [endpointStatusFilter, setEndpointStatusFilter] = useState<"all" | "enabled" | "disabled">("all")
  const [deliveryStatusFilter, setDeliveryStatusFilter] = useState<"all" | "ok" | "failed">("all")

  const readonly = session.isAdmin === false
  const isBusy = busyAction !== null
  const forbidden = errorStatus(error) === 403

  const loadEndpoints = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const result = await listWebhooks(session)
      setEndpoints(Array.isArray(result) ? result : [])
    } catch (nextError) {
      setError(nextError)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    void loadEndpoints()
  }, [loadEndpoints])

  const closeForm = useCallback(() => {
    if (busyAction === "save") return
    setFormOpen(false)
    setEditingEndpoint(null)
    setForm(emptyForm())
    setFormError("")
  }, [busyAction])

  const openCreate = useCallback(() => {
    if (readonly || isBusy) return
    setEditingEndpoint(null)
    setForm(emptyForm())
    setFormError("")
    setFormOpen(true)
  }, [isBusy, readonly])

  const openEdit = useCallback((endpoint: AdminWebhookEndpoint) => {
    if (readonly || isBusy) return
    setEditingEndpoint(endpoint)
    setForm(formFromEndpoint(endpoint))
    setFormError("")
    setFormOpen(true)
  }, [isBusy, readonly])

  const toggleEvent = useCallback((value: string) => {
    setForm((current) => ({
      ...current,
      eventTypes: current.eventTypes.includes(value)
        ? current.eventTypes.filter((event) => event !== value)
        : [...current.eventTypes, value],
    }))
  }, [])

  const toggleScenario = useCallback((value: string) => {
    setForm((current) => ({
      ...current,
      scenarios: current.scenarios.includes(value)
        ? current.scenarios.filter((item) => item !== value)
        : [...current.scenarios, value],
    }))
  }, [])

  const handleProviderChange = useCallback((nextProvider: AdminWebhookProvider) => {
    setForm((current) => {
      if (nextProvider === "dingtalk" && !editingEndpoint && current.provider !== "dingtalk") {
        return {
          ...current,
          provider: nextProvider,
          mutationOnly: true,
          excludeInternal: true,
        }
      }
      return { ...current, provider: nextProvider }
    })
  }, [editingEndpoint])

  const applyPreset = useCallback((preset: "ops_audit" | "alerts_only") => {
    if (preset === "ops_audit") {
      setForm((current) => ({
        ...current,
        eventTypes: [
          "execution.finished",
          "execution.outcome_unknown",
          "background_task.finished",
          "admin.mutation",
          "credential.changed",
          "auth.event",
          "monitor.alert.opened",
          "monitor.alert.resolved",
        ],
        scenarios: [
          "k8s",
          "ai_ops",
          "database",
          "website",
          "host_shell",
          "credential",
          "platform_admin",
          "auth_security",
          "observability",
        ],
        mutationOnly: true,
        excludeInternal: true,
      }))
      return
    }
    setForm((current) => ({
      ...current,
      eventTypes: [
        "monitor.alert.opened",
        "monitor.alert.resolved",
        "inspection.run.finished",
        "agent.connected",
        "agent.disconnected",
      ],
      scenarios: ["observability"],
      mutationOnly: false,
      excludeInternal: true,
    }))
  }, [])

  const submitForm = useCallback(async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (readonly || busyAction) return

    const name = form.name.trim()
    const url = form.url.trim()
    const signSecret = form.signSecret.trim()
    const consoleUrl = form.consoleUrl.trim()
    if (!name) {
      setFormError("请填写端点名称")
      return
    }
    if (!editingEndpoint && !url) {
      setFormError("请填写回调 URL")
      return
    }
    if (url && !isValidUrl(url)) {
      setFormError("URL 必须是有效的 HTTP 或 HTTPS 地址")
      return
    }
    if (consoleUrl && !isValidUrl(consoleUrl)) {
      setFormError("控制台地址必须是有效的 HTTP 或 HTTPS URL")
      return
    }
    if (form.eventTypes.length === 0) {
      setFormError("至少选择一个事件")
      return
    }

    const confirmed = await confirm({
      title: editingEndpoint ? "保存 Webhook 修改？" : "创建 Webhook？",
      message: editingEndpoint
        ? "将更新此端点的渠道配置、订阅事件和过滤规则；URL 与加签密钥留空时保持不变。"
        : "创建后 URL 与加签密钥将密文存储，列表仅展示主机与指纹。",
      confirmLabel: editingEndpoint ? "保存" : "创建",
    })
    if (!confirmed) return

    const actorUsernames = splitCommaList(form.actorUsernamesText)
    const atMobiles = splitCommaList(form.atMobilesText)
    const keyword = form.keyword.trim()
    const hasProviderOpts = Boolean(keyword || atMobiles.length > 0 || form.atAllOnRisk || consoleUrl)
    const providerOptions: AdminWebhookProviderOptions | undefined = hasProviderOpts
      ? {
          ...(keyword ? { keyword } : {}),
          ...(atMobiles.length > 0 ? { at_mobiles: atMobiles } : {}),
          ...(form.atAllOnRisk ? { at_all_on_risk: true } : {}),
          ...(consoleUrl ? { console_url: consoleUrl } : {}),
        }
      : undefined

    setBusyAction("save")
    setFormError("")
    try {
      if (editingEndpoint) {
        const input: AdminWebhookUpdateInput = {
          name,
          provider: form.provider,
          description: form.description.trim(),
          event_types: form.eventTypes,
          scenarios: form.scenarios,
          mutation_only: form.mutationOnly,
          exclude_internal: form.excludeInternal,
          actor_usernames: actorUsernames,
          provider_options: providerOptions ?? null,
          scope_cluster: form.scopeCluster.trim(),
          scope_instance: form.scopeInstance.trim(),
          enabled: form.enabled,
        }
        if (url) input.url = url
        if (form.clearSignSecret) input.clear_sign_secret = true
        else if (signSecret) input.sign_secret = signSecret
        await updateWebhook(session, editingEndpoint.id, input)
      } else {
        const input: AdminWebhookCreateInput = {
          name,
          provider: form.provider,
          description: form.description.trim(),
          url,
          event_types: form.eventTypes,
          scenarios: form.scenarios,
          mutation_only: form.mutationOnly,
          exclude_internal: form.excludeInternal,
          actor_usernames: actorUsernames,
          provider_options: providerOptions,
          scope_cluster: form.scopeCluster.trim() || undefined,
          scope_instance: form.scopeInstance.trim() || undefined,
          enabled: form.enabled,
        }
        if (signSecret) input.sign_secret = signSecret
        const created = await createWebhook(session, input)
        const secret = created.endpoint?.secret
        if (secret) setSecretState({ endpointName: name, secret })
      }
      closeForm()
      await loadEndpoints()
    } catch (nextError) {
      setFormError(errorMessage(nextError, "保存 Webhook 失败"))
    } finally {
      setBusyAction(null)
    }
  }, [busyAction, closeForm, confirm, editingEndpoint, form, loadEndpoints, readonly, session])

  const removeEndpoint = useCallback(async (endpoint: AdminWebhookEndpoint) => {
    if (readonly || busyAction) return
    const confirmed = await confirm({
      title: "删除 Webhook？",
      message: "删除后将停止投递并撤销此端点，操作不可撤销。",
      confirmLabel: "删除",
      danger: true,
    })
    if (!confirmed) return
    setBusyAction("delete:" + endpoint.id)
    try {
      await deleteWebhook(session, endpoint.id)
      await loadEndpoints()
    } catch (nextError) {
      setError(nextError)
    } finally {
      setBusyAction(null)
    }
  }, [busyAction, confirm, loadEndpoints, readonly, session])

  const batchToggleEndpoints = useCallback(async (ids: string[], nextEnabled: boolean) => {
    if (readonly || busyAction || ids.length === 0) return
    setBusyAction("batch-toggle")
    const map = new Map(endpoints.map((ep) => [ep.id, ep]))
    const failedIds: string[] = []
    for (const id of ids) {
      const ep = map.get(id)
      if (!ep || ep.enabled === nextEnabled) continue
      try {
        await updateWebhook(session, ep.id, { enabled: nextEnabled })
      } catch {
        failedIds.push(id)
      }
    }
    setSelectedEndpointIds(failedIds)
    setBusyAction(null)
    await loadEndpoints()
  }, [busyAction, endpoints, loadEndpoints, readonly, session])

  const filteredEndpoints = useMemo(
    () => endpoints.filter((ep) => (endpointStatusFilter === "all" ? true : endpointStatusFilter === "enabled" ? ep.enabled : !ep.enabled)),
    [endpointStatusFilter, endpoints],
  )

  const filteredDeliveries = useMemo(
    () =>
      deliveries.filter((d) => {
        if (deliveryStatusFilter === "all") return true
        const st = (d.status || "").toLowerCase()
        const isOk = st === "delivered" || st === "success" || st === "ok"
        return deliveryStatusFilter === "ok" ? isOk : !isOk
      }),
    [deliveries, deliveryStatusFilter],
  )

  const toggleEndpoint = useCallback(async (endpoint: AdminWebhookEndpoint) => {
    if (readonly || busyAction) return
    const nextEnabled = !endpoint.enabled
    const confirmed = await confirm({
      title: nextEnabled ? "启用 Webhook？" : "停用 Webhook？",
      message: nextEnabled ? "启用后会重新接收匹配事件。" : "停用后不会再创建新的投递任务。",
      confirmLabel: nextEnabled ? "启用" : "停用",
      danger: !nextEnabled,
    })
    if (!confirmed) return
    setBusyAction("toggle:" + endpoint.id)
    try {
      await updateWebhook(session, endpoint.id, { enabled: nextEnabled })
      await loadEndpoints()
    } catch (nextError) {
      setError(nextError)
    } finally {
      setBusyAction(null)
    }
  }, [busyAction, confirm, loadEndpoints, readonly, session])

  const rotateSecret = useCallback(async (endpoint: AdminWebhookEndpoint) => {
    if (readonly || busyAction) return
    const confirmed = await confirm({
      title: "轮换 Webhook Secret？",
      message: "旧 Secret 会立即失效。新 Secret 只展示一次，请确认接收方已准备好更新。",
      confirmLabel: "轮换 Secret",
      danger: true,
    })
    if (!confirmed) return
    setBusyAction("rotate:" + endpoint.id)
    try {
      const result = await rotateWebhookSecret(session, endpoint.id)
      if (result.secret) setSecretState({ endpointName: endpoint.name, secret: result.secret })
      await loadEndpoints()
    } catch (nextError) {
      setError(nextError)
    } finally {
      setBusyAction(null)
    }
  }, [busyAction, confirm, loadEndpoints, readonly, session])

  const sendTest = useCallback(async (endpoint: AdminWebhookEndpoint) => {
    if (readonly || busyAction) return
    const confirmed = await confirm({
      title: "发送测试事件？",
      message: "这会向端点发送一次 webhook.test 测试投递，不会修改订阅事件。",
      confirmLabel: "发送测试",
    })
    if (!confirmed) return
    setBusyAction("test:" + endpoint.id)
    try {
      await testWebhook(session, endpoint.id)
      await loadEndpoints()
    } catch (nextError) {
      setError(nextError)
    } finally {
      setBusyAction(null)
    }
  }, [busyAction, confirm, loadEndpoints, readonly, session])

  const openDeliveries = useCallback(async (endpoint: AdminWebhookEndpoint) => {
    if (busyAction) return
    setBusyAction("deliveries:" + endpoint.id)
    setDeliveriesEndpoint(endpoint)
    setDeliveries([])
    setDeliveriesError("")
    setDeliveriesLoading(true)
    try {
      const result = await listWebhookDeliveries(session, endpoint.id, { limit: 50 })
      setDeliveries(Array.isArray(result) ? result : [])
    } catch (nextError) {
      setDeliveriesError(errorMessage(nextError, "读取投递记录失败"))
    } finally {
      setDeliveriesLoading(false)
      setBusyAction(null)
    }
  }, [busyAction, session])

  const closeDeliveries = useCallback(() => {
    if (busyAction?.startsWith("deliveries:")) return
    setDeliveriesEndpoint(null)
    setDeliveries([])
    setDeliveriesError("")
  }, [busyAction])

  const closeSecret = useCallback(() => {
    setSecretState(null)
    setCopyState("idle")
  }, [])

  const copySecret = useCallback(async () => {
    if (!secretState) return
    const ok = await copyToClipboard(secretState.secret)
    setCopyState(ok ? "copied" : "failed")
  }, [secretState])

  const summary = useMemo(() => {
    const enabled = endpoints.filter((endpoint) => endpoint.enabled).length
    return { total: endpoints.length, enabled }
  }, [endpoints])

  return (
    <section className="space-y-4 p-4" aria-labelledby="admin-webhooks-title">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 id="admin-webhooks-title" className="text-lg font-semibold">Webhook 端点</h2>
          <p className="mt-1 text-sm text-muted-foreground">
            管理平台事件通知。列表仅显示端点主机与指纹，不回显完整 URL。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button type="button" size="sm" onClick={() => void loadEndpoints()} disabled={loading || isBusy} title="刷新">
            <RefreshIcon aria-hidden="true" />
            刷新
          </Button>
          {!readonly ? (
            <Button type="button" size="sm" variant="primary" onClick={openCreate} disabled={isBusy}>
              <PlusIcon aria-hidden="true" />
              新建端点
            </Button>
          ) : null}
        </div>
      </div>

      {readonly ? (
        <StatusBanner tone="info" compact>
          当前为 Demo 会话：Webhook 仅提供只读视图，不会创建、修改、删除、测试、轮换 Secret 或加载可用 Secret。
        </StatusBanner>
      ) : null}

      {error ? (
        <StatusBanner tone={forbidden ? "warning" : "error"}>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{forbidden ? "当前账号没有管理员权限，无法查看 Webhook 端点。" : errorMessage(error, "读取 Webhook 端点失败")}</span>
            <Button type="button" size="sm" onClick={() => void loadEndpoints()} disabled={loading || isBusy}>
              <RefreshIcon aria-hidden="true" />
              重试
            </Button>
          </div>
        </StatusBanner>
      ) : null}

      {!error && !loading ? (
        <Card>
          <CardHeader>
            <CardTitle>端点列表</CardTitle>
            <CardDescription>{summary.total} 个端点，{summary.enabled} 个已启用</CardDescription>
          </CardHeader>
          <CardContent>
            {endpoints.length === 0 ? (
              <p className="py-8 text-center text-sm text-muted-foreground">
                {readonly ? "Demo 会话没有可用的 Webhook 端点。" : "还没有 Webhook 端点，创建第一个端点开始接收事件。"}
              </p>
            ) : (
              <DataTable<AdminWebhookEndpoint, unknown>
                bordered={false}
                density="compact"
                columnToggle
                data={filteredEndpoints}
                getRowId={(endpoint) => endpoint.id}
                selectedIds={readonly ? undefined : selectedEndpointIds}
                onSelectedIdsChange={readonly ? undefined : setSelectedEndpointIds}
                selectionUnit="个端点"
                toolbarMeta={
                  <Select
                    scale="sm"
                    aria-label="按端点状态筛选"
                    value={endpointStatusFilter}
                    onChange={(e) => setEndpointStatusFilter(e.target.value as "all" | "enabled" | "disabled")}
                    className="w-32"
                  >
                    <option value="all">全部状态</option>
                    <option value="enabled">已启用</option>
                    <option value="disabled">已停用</option>
                  </Select>
                }
                batchBar={({ selectedIds: ids }) => (
                  <>
                    <Button size="sm" className="h-7 px-2 text-xs" disabled={isBusy} onClick={() => void batchToggleEndpoints(ids, true)}>批量启用</Button>
                    <Button size="sm" variant="outline" className="h-7 px-2 text-xs" disabled={isBusy} onClick={() => void batchToggleEndpoints(ids, false)}>批量停用</Button>
                  </>
                )}
                columns={[
                  {
                    id: "endpoint",
                    accessorKey: "name",
                    header: "端点",
                    cell: ({ row }) => {
                      const endpoint = row.original
                      return (
                        <div className="min-w-52 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-medium text-foreground">{endpoint.name}</span>
                            <Badge variant={endpoint.provider === "dingtalk" ? "primary" : "outline"}>
                              {providerLabel(endpoint.provider)}
                            </Badge>
                            {endpoint.has_sign_secret ? <Badge variant="outline">已加签</Badge> : null}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground" title={endpoint.url_host || undefined}>
                            {endpoint.url_host || "未知主机"}
                          </div>
                          <div className="break-all font-mono text-2xs text-muted-foreground" title={endpoint.url_sha256 || undefined}>
                            {endpoint.url_sha256 ? "sha256:" + endpoint.url_sha256 : "URL hash 不可用"}
                          </div>
                          <div className="text-xs text-muted-foreground">更新于 {formatEndpointTime(endpoint.updated_at || endpoint.created_at)}</div>
                        </div>
                      )
                    },
                  },
                  {
                    id: "events",
                    header: "事件与过滤",
                    cell: ({ row }) => {
                      const ep = row.original
                      return (
                        <div className="max-w-72 space-y-1.5">
                          <div className="flex flex-wrap gap-1">
                            {(ep.event_types || []).map((event) => (
                              <Badge key={event} variant="outline" title={event}>{eventLabel(event)}</Badge>
                            ))}
                          </div>
                          {ep.mutation_only || ep.exclude_internal || (ep.scenarios && ep.scenarios.length > 0) || (ep.actor_usernames && ep.actor_usernames.length > 0) ? (
                            <div className="flex flex-wrap gap-1 text-2xs text-muted-foreground">
                              {ep.mutation_only ? <Badge variant="outline">仅变更/异常</Badge> : null}
                              {ep.exclude_internal ? <Badge variant="outline">排除系统任务</Badge> : null}
                              {ep.scenarios && ep.scenarios.length > 0 ? (
                                <span title={ep.scenarios.map(scenarioLabel).join("、")}>
                                  场景：{ep.scenarios.slice(0, 3).map(scenarioLabel).join("、")}
                                  {ep.scenarios.length > 3 ? ` 等 ${ep.scenarios.length} 项` : ""}
                                </span>
                              ) : null}
                              {ep.actor_usernames && ep.actor_usernames.length > 0 ? (
                                <span>用户：{ep.actor_usernames.join(", ")}</span>
                              ) : null}
                            </div>
                          ) : null}
                        </div>
                      )
                    },
                  },
                  {
                    id: "scope",
                    header: "作用域",
                    meta: { cellClassName: "whitespace-nowrap" },
                    cell: ({ row }) => <span className="text-xs text-muted-foreground">{scopeLabel(row.original)}</span>,
                  },
                  {
                    id: "status",
                    header: "状态 / 投递",
                    cell: ({ row }) => {
                      const endpoint = row.original
                      const status = endpointStatus(endpoint)
                      return (
                        <div className="min-w-44 space-y-1.5">
                          <Badge variant={status.variant}>{status.label}</Badge>
                          <div className="text-xs text-muted-foreground">
                            最近成功：{formatDeliveryTime(endpoint.last_success_at_ms)}
                          </div>
                          <div className="text-xs text-muted-foreground">
                            最近失败：{formatDeliveryTime(endpoint.last_failure_at_ms)}
                          </div>
                          {endpoint.last_error_category ? (
                            <DataTableEllipsis
                              maxWidth="md"
                              title={endpoint.last_error_category}
                              className="text-xs text-destructive"
                            >
                              {endpoint.last_error_category}
                            </DataTableEllipsis>
                          ) : null}
                        </div>
                      )
                    },
                  },
                  {
                    id: "actions",
                    header: "操作",
                    enableSorting: false,
                    meta: { align: "right", sticky: "right" },
                    cell: ({ row }) => {
                      const endpoint = row.original
                      const endpointBusy = busyAction?.endsWith(endpoint.id) === true
                      const primaryActions: DataTableRowAction[] = [
                        {
                          key: "deliveries",
                          label: "投递",
                          variant: "ghost",
                          disabled: isBusy,
                          title: "查看投递记录",
                          icon: <HistoryIcon aria-hidden="true" />,
                          onClick: () => void openDeliveries(endpoint),
                        },
                      ]
                      const overflowActions: DataTableRowAction[] = []
                      if (!readonly) {
                        primaryActions.unshift({
                          key: "edit",
                          label: "编辑",
                          variant: "ghost",
                          disabled: isBusy,
                          title: "编辑",
                          icon: <PencilIcon aria-hidden="true" />,
                          onClick: () => openEdit(endpoint),
                        })
                        overflowActions.push(
                          {
                            key: "toggle",
                            label: endpoint.enabled ? "停用" : "启用",
                            disabled: isBusy,
                            title: endpoint.enabled ? "停用" : "启用",
                            icon: endpoint.enabled ? <BanIcon aria-hidden="true" /> : <CheckIcon aria-hidden="true" />,
                            onClick: () => void toggleEndpoint(endpoint),
                          },
                          ...(endpoint.provider !== "dingtalk"
                            ? [{
                                key: "rotate",
                                label: "轮换",
                                disabled: isBusy,
                                title: "轮换 Secret",
                                icon: <KeyIcon aria-hidden="true" />,
                                onClick: () => void rotateSecret(endpoint),
                              }]
                            : []),
                          {
                            key: "test",
                            label: "测试",
                            disabled: isBusy || !endpoint.enabled,
                            title: "发送测试",
                            icon: <SendIcon aria-hidden="true" />,
                            onClick: () => void sendTest(endpoint),
                          },
                          {
                            key: "delete",
                            label: "删除",
                            destructive: true,
                            separatorBefore: true,
                            disabled: isBusy,
                            title: "删除",
                            icon: <TrashIcon aria-hidden="true" />,
                            onClick: () => void removeEndpoint(endpoint),
                          },
                        )
                      }
                      return (
                        <div className="inline-flex items-center justify-end gap-1.5">
                          <DataTableRowActions primary={primaryActions} items={overflowActions} />
                          {endpointBusy ? <span className="text-xs text-muted-foreground">处理中…</span> : null}
                        </div>
                      )
                    },
                  },
                ]}
              />
            )}
          </CardContent>
        </Card>
      ) : null}

      {loading ? (
        <Card>
          <CardContent className="py-10 text-center text-sm text-muted-foreground">正在加载 Webhook 端点…</CardContent>
        </Card>
      ) : null}

      {formOpen ? (
        <Modal
          title={editingEndpoint ? "编辑 Webhook 端点" : "新建 Webhook 端点"}
          description="支持标准 Webhook（JSON + HMAC）与钉钉群机器人（Markdown 卡片 + SEC 加签），URL 与密钥均密文保存、写后不可读。"
          size="lg"
          onClose={closeForm}
          dismissOnOutsideClick={!busyAction}
        >
          <form className="space-y-5" onSubmit={(event) => void submitForm(event)}>
            {formError ? <StatusBanner tone="error" compact>{formError}</StatusBanner> : null}
            <div className="grid gap-4 sm:grid-cols-2">
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">名称</span>
                <Input value={form.name} onChange={(event) => setForm((current) => ({ ...current, name: event.target.value }))} placeholder="例如：生产操作审计钉钉群" required disabled={busyAction === "save"} />
              </label>
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">通知渠道</span>
                <Select
                  aria-label="通知渠道"
                  value={form.provider}
                  onChange={(event) => handleProviderChange(event.target.value as AdminWebhookProvider)}
                  disabled={busyAction === "save"}
                >
                  <option value="generic">标准 Webhook (JSON + X-DoOps-Signature)</option>
                  <option value="dingtalk">钉钉群机器人 (Markdown 卡片 + 加签)</option>
                </Select>
              </label>
            </div>
            <div className="grid gap-4 sm:grid-cols-2">
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">{form.provider === "dingtalk" ? "钉钉机器人 Webhook URL" : "回调 URL"}</span>
                <Input
                  type="url"
                  value={form.url}
                  onChange={(event) => setForm((current) => ({ ...current, url: event.target.value }))}
                  placeholder={editingEndpoint ? "留空以保留现有 URL" : form.provider === "dingtalk" ? "https://oapi.dingtalk.com/robot/send?access_token=..." : "https://example.com/hooks/doops"}
                  required={!editingEndpoint}
                  disabled={busyAction === "save"}
                  autoComplete="off"
                />
                <span className="block text-xs text-muted-foreground">
                  {form.provider === "dingtalk"
                    ? "含 access_token 的地址将密文保存，列表仅显示主机名。"
                    : "支持 HTTP / HTTPS URL（含内网与集群服务地址）；列表不会回显完整 URL。"}
                  {editingEndpoint ? "编辑时留空会保留现有 URL。" : ""}
                </span>
              </label>
              {form.provider === "dingtalk" ? (
                <div className="space-y-1.5 text-sm">
                  <label className="block space-y-1.5">
                    <span className="font-medium">加签密钥 Secret（推荐）</span>
                    <Input
                      type="password"
                      value={form.signSecret}
                      onChange={(event) => setForm((current) => ({ ...current, signSecret: event.target.value, clearSignSecret: false }))}
                      placeholder={editingEndpoint?.has_sign_secret ? "已配置加签密钥，留空保持不变" : "SEC..."}
                      disabled={busyAction === "save"}
                      autoComplete="new-password"
                    />
                  </label>
                  {editingEndpoint?.has_sign_secret ? (
                    <label className="flex items-center gap-2 text-xs text-muted-foreground">
                      <Checkbox
                        checked={form.clearSignSecret}
                        onChange={(event) => setForm((current) => ({ ...current, clearSignSecret: event.target.checked, signSecret: event.target.checked ? "" : current.signSecret }))}
                        disabled={busyAction === "save"}
                      />
                      清除当前已保存的加签密钥
                    </label>
                  ) : (
                    <span className="block text-xs text-muted-foreground">对应钉钉机器人「加签」安全设置中的 SEC 密钥，写后不可读。</span>
                  )}
                </div>
              ) : (
                <label className="space-y-1.5 text-sm">
                  <span className="font-medium">描述（可选）</span>
                  <Input value={form.description} onChange={(event) => setForm((current) => ({ ...current, description: event.target.value }))} placeholder="说明用途或接收方" disabled={busyAction === "save"} />
                </label>
              )}
            </div>
            {form.provider === "dingtalk" ? (
              <label className="block space-y-1.5 text-sm">
                <span className="font-medium">描述（可选）</span>
                <Textarea value={form.description} onChange={(event) => setForm((current) => ({ ...current, description: event.target.value }))} rows={2} placeholder="例如：核心生产值班群，接收变更操作、凭据与告警通知" disabled={busyAction === "save"} />
              </label>
            ) : null}
            <fieldset className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <legend className="text-sm font-medium">订阅事件</legend>
                <div className="flex flex-wrap gap-1.5">
                  <Button type="button" size="sm" variant="outline" onClick={() => applyPreset("ops_audit")} disabled={busyAction === "save"}>
                    一键预设：变更与安全审计
                  </Button>
                  <Button type="button" size="sm" variant="outline" onClick={() => applyPreset("alerts_only")} disabled={busyAction === "save"}>
                    一键预设：监控告警与巡检
                  </Button>
                </div>
              </div>
              <div className="grid gap-2 sm:grid-cols-2">
                {WEBHOOK_EVENTS.map((eventOption) => (
                  <label key={eventOption.value} className="flex items-center gap-2 rounded-md bg-muted/25 px-3 py-2 text-sm hover:bg-muted/45">
                    <Checkbox checked={form.eventTypes.includes(eventOption.value)} onChange={() => toggleEvent(eventOption.value)} disabled={busyAction === "save"} />
                    <span>{eventOption.label}</span>
                    <code className="ml-auto text-2xs text-muted-foreground">{eventOption.value}</code>
                  </label>
                ))}
              </div>
            </fieldset>
            <fieldset className="space-y-2">
              <legend className="text-sm font-medium">业务场景过滤（可选，留空表示全部场景）</legend>
              <div className="grid gap-2 sm:grid-cols-3">
                {WEBHOOK_SCENARIOS.map((sc) => (
                  <label key={sc.value} className="flex items-center gap-2 rounded-md bg-muted/20 px-2.5 py-1.5 text-xs hover:bg-muted/40">
                    <Checkbox checked={form.scenarios.includes(sc.value)} onChange={() => toggleScenario(sc.value)} disabled={busyAction === "save"} />
                    <span>{sc.label}</span>
                  </label>
                ))}
              </div>
            </fieldset>
            <div className="grid gap-3 rounded-md bg-muted/20 p-3 sm:grid-cols-2">
              <label className="flex items-center gap-2 text-sm">
                <Checkbox checked={form.mutationOnly} onChange={(event) => setForm((current) => ({ ...current, mutationOnly: event.target.checked }))} disabled={busyAction === "save"} />
                <span>仅通知变更 / 高危 / 异常操作（防刷屏）</span>
              </label>
              <label className="flex items-center gap-2 text-sm">
                <Checkbox checked={form.excludeInternal} onChange={(event) => setForm((current) => ({ ...current, excludeInternal: event.target.checked }))} disabled={busyAction === "save"} />
                <span>排除系统自动内部任务</span>
              </label>
            </div>
            <div className="grid gap-4 sm:grid-cols-3">
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">指定用户过滤（可选）</span>
                <Input value={form.actorUsernamesText} onChange={(event) => setForm((current) => ({ ...current, actorUsernamesText: event.target.value }))} placeholder="留空=全部用户，如 zhangsan, admin" disabled={busyAction === "save"} />
              </label>
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">集群作用域（可选）</span>
                <Input value={form.scopeCluster} onChange={(event) => setForm((current) => ({ ...current, scopeCluster: event.target.value }))} placeholder="留空表示全部集群" disabled={busyAction === "save"} />
              </label>
              <label className="space-y-1.5 text-sm">
                <span className="font-medium">实例作用域（可选）</span>
                <Input value={form.scopeInstance} onChange={(event) => setForm((current) => ({ ...current, scopeInstance: event.target.value }))} placeholder="留空表示全部实例" disabled={busyAction === "save"} />
              </label>
            </div>
            {form.provider === "dingtalk" ? (
              <div className="space-y-3 rounded-md bg-muted/20 p-3">
                <div className="text-sm font-medium">钉钉通知增强选项（可选）</div>
                <div className="grid gap-4 sm:grid-cols-3">
                  <label className="space-y-1 text-xs">
                    <span className="font-medium text-muted-foreground">自定义关键词</span>
                    <Input value={form.keyword} onChange={(event) => setForm((current) => ({ ...current, keyword: event.target.value }))} placeholder="如 DoOps" disabled={busyAction === "save"} />
                  </label>
                  <label className="space-y-1 text-xs">
                    <span className="font-medium text-muted-foreground">高危/异常时 @手机号</span>
                    <Input value={form.atMobilesText} onChange={(event) => setForm((current) => ({ ...current, atMobilesText: event.target.value }))} placeholder="逗号分隔，如 13800138000" disabled={busyAction === "save"} />
                  </label>
                  <label className="space-y-1 text-xs">
                    <span className="font-medium text-muted-foreground">控制台地址（审计跳转）</span>
                    <Input type="url" value={form.consoleUrl} onChange={(event) => setForm((current) => ({ ...current, consoleUrl: event.target.value }))} placeholder="https://doops.example.com" disabled={busyAction === "save"} />
                  </label>
                </div>
                <label className="flex items-center gap-2 text-xs">
                  <Checkbox checked={form.atAllOnRisk} onChange={(event) => setForm((current) => ({ ...current, atAllOnRisk: event.target.checked }))} disabled={busyAction === "save"} />
                  高危变更、执行失败或告警触发时 @所有人
                </label>
              </div>
            ) : null}
            <label className="flex items-center gap-2 text-sm">
              <Checkbox checked={form.enabled} onChange={(event) => setForm((current) => ({ ...current, enabled: event.target.checked }))} disabled={busyAction === "save"} />
              {editingEndpoint ? "启用此端点" : "创建后立即启用"}
            </label>
            <div className="flex justify-end gap-2 border-t pt-4">
              <Button type="button" onClick={closeForm} disabled={busyAction === "save"}>取消</Button>
              <Button type="submit" variant="primary" disabled={busyAction === "save"}>
                {busyAction === "save" ? "保存中…" : editingEndpoint ? "保存修改" : "创建端点"}
              </Button>
            </div>
          </form>
        </Modal>
      ) : null}

      {secretState ? (
        <Modal
          title="Webhook Secret（仅展示一次）"
          description="请立即复制并安全保存。关闭后本页面不会保留此 Secret。"
          size="md"
          onClose={closeSecret}
          dismissOnOutsideClick={false}
          footer={
            <div className="flex justify-end gap-2">
              <Button type="button" onClick={closeSecret}>清除并关闭</Button>
              <Button type="button" variant="primary" onClick={() => void copySecret()}>
                <CopyIcon aria-hidden="true" />
                {copyState === "copied" ? "已复制" : "复制 Secret"}
              </Button>
            </div>
          }
        >
          <div className="space-y-3">
            <StatusBanner tone="warning" compact>Secret 只在本次操作中返回。不要将它粘贴到 URL、日志或客户端存储中。</StatusBanner>
            <p className="text-sm text-muted-foreground">端点：{secretState.endpointName}</p>
            <code className="block max-h-40 overflow-auto break-all rounded-md border bg-muted/40 p-3 text-xs">{secretState.secret}</code>
            {copyState === "failed" ? <p className="text-xs text-destructive">复制失败，请使用受信任的密码管理器手动保存。</p> : null}
          </div>
        </Modal>
      ) : null}

      {deliveriesEndpoint ? (
        <Modal
          title={"投递记录：" + deliveriesEndpoint.name}
          description="仅展示投递状态和响应元数据，不展示 URL 或 Secret。"
          size="lg"
          onClose={closeDeliveries}
          dismissOnOutsideClick={!deliveriesLoading}
        >
          {deliveriesError ? <StatusBanner tone="error" compact>{deliveriesError}</StatusBanner> : null}
          {deliveriesLoading ? (
            <div className="py-8 text-center text-sm text-muted-foreground">正在加载投递记录…</div>
          ) : deliveries.length === 0 && !deliveriesError ? (
            <div className="py-8 text-center text-sm text-muted-foreground">暂无投递记录。</div>
          ) : !deliveriesError ? (
            <DataTable<AdminWebhookDelivery, unknown>
              bordered={false}
              density="compact"
              columnToggle
              data={filteredDeliveries}
              getRowId={(delivery) => delivery.id}
              toolbarMeta={
                <Select
                  scale="sm"
                  aria-label="按投递状态筛选"
                  value={deliveryStatusFilter}
                  onChange={(e) => setDeliveryStatusFilter(e.target.value as "all" | "ok" | "failed")}
                  className="w-32"
                >
                  <option value="all">全部状态</option>
                  <option value="ok">成功</option>
                  <option value="failed">失败 / 待重试</option>
                </Select>
              }
              exportCsv={{
                filename: "doops-webhook-deliveries.csv",
                columns: [
                  { header: "事件 ID", value: (d) => d.event_id },
                  { header: "状态", value: (d) => deliveryStatusLabel(d.status) },
                  { header: "尝试次数", value: (d) => d.attempt },
                  { header: "HTTP 状态", value: (d) => d.response_status ?? "" },
                ],
              }}
              columns={[
                {
                  id: "event_id",
                  accessorKey: "event_id",
                  header: "事件 ID",
                  cell: ({ row }) => (
                    <DataTableEllipsis maxWidth="sm" mono title={row.original.event_id} className="text-xs">
                      {row.original.event_id}
                    </DataTableEllipsis>
                  ),
                },
                {
                  id: "status",
                  accessorKey: "status",
                  header: "状态",
                  meta: { cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => (
                    <Badge variant={deliveryStatusVariant(row.original.status)}>
                      {deliveryStatusLabel(row.original.status)}
                    </Badge>
                  ),
                },
                {
                  id: "attempt",
                  accessorKey: "attempt",
                  header: "尝试",
                  meta: { cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) => formatNumber(row.original.attempt, { fallback: "—" }),
                },
                {
                  id: "response_status",
                  header: "响应",
                  meta: { cellClassName: "whitespace-nowrap" },
                  cell: ({ row }) =>
                    row.original.response_status > 0
                      ? formatNumber(row.original.response_status, { fallback: "—" })
                      : "—",
                },
                {
                  id: "time",
                  header: "时间",
                  meta: { cellClassName: "whitespace-nowrap text-xs text-muted-foreground" },
                  cell: ({ row }) =>
                    formatDeliveryTime(
                      row.original.delivered_at_ms || row.original.updated_at_ms || row.original.created_at_ms,
                    ),
                },
                {
                  id: "error_category",
                  header: "错误类别",
                  cell: ({ row }) => {
                    const label = deliveryErrorLabel(row.original.error_category)
                    return (
                      <DataTableEllipsis
                        maxWidth="sm"
                        title={label !== "—" ? label : undefined}
                        className="text-xs text-muted-foreground"
                      >
                        {label}
                      </DataTableEllipsis>
                    )
                  },
                },
              ]}
            />
          ) : null}
        </Modal>
      ) : null}

      {dialog}
    </section>
  )
}

export default AdminWebhooksPanel
