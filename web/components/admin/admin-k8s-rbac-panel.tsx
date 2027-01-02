"use client"

import { useCallback, useEffect, useMemo, useState } from "react"
import { Check, RefreshCw, ShieldAlert, ShieldCheck, Sparkles, SlidersHorizontal } from "lucide-react"
import type { Session, Target } from "@/lib/core/client"
import type { AdminGrantFilterContext } from "@/lib/admin/authorization-links"
import {
  K8S_RBAC_NL_EXAMPLES,
  K8S_RBAC_PRESETS,
  K8S_RBAC_RESOURCE_GROUPS,
  applyK8sRBAC,
  buildDefaultRuleMatrix,
  describeK8sRBACScopeLevel,
  inspectK8sRBAC,
  isValidK8sDNSLabel,
  planK8sRBAC,
  type K8sRBACAccessLevel,
  type K8sRBACApplyResponse,
  type K8sRBACBindingRef,
  type K8sRBACCustomRule,
  type K8sRBACInspectResponse,
  type K8sRBACPlanResponse,
  type K8sRBACPreset,
  type K8sRBACResourceGroupId,
  type K8sRBACSpec,
} from "@/lib/assets/k8s-rbac"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  Checkbox,
  ConsolePage,
  DataTable,
  EmptyState,
  Input,
  PageSection,
  SegmentedControl,
  Select,
  Skeleton,
  StatusBanner,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
  type ColumnDef,
} from "../ui"

function bindingId(b: K8sRBACBindingRef): string {
  return `${b.kind}:${b.namespace ?? ""}:${b.name}`
}

export function AdminK8sRBACPanel({
  session,
  targets,
  initialTargetKey = "",
  onOpenGrants,
}: {
  session: Session
  targets: Target[]
  initialTargetKey?: string
  onOpenGrants?: (ctx: AdminGrantFilterContext) => void
}) {
  const k8sTargets = useMemo(
    () =>
      targets
        .filter((t) => t.status !== "offline" && (t.mode === "kubernetes" || t.kubernetes_available))
        .sort((a, b) => a.key.localeCompare(b.key)),
    [targets],
  )

  const [selectedKey, setSelectedKey] = useState<string>(() => {
    if (initialTargetKey && k8sTargets.some((t) => t.key === initialTargetKey)) return initialTargetKey
    return k8sTargets.find((t) => t.instance !== "admin")?.key ?? k8sTargets[0]?.key ?? ""
  })
  const [controllerKey, setControllerKey] = useState<string>("")

  useEffect(() => {
    if (initialTargetKey && k8sTargets.some((t) => t.key === initialTargetKey)) {
      setSelectedKey(initialTargetKey)
      setControllerKey("")
    }
  }, [initialTargetKey, k8sTargets])

  useEffect(() => {
    if (!selectedKey && k8sTargets.length > 0) {
      setSelectedKey(k8sTargets.find((t) => t.instance !== "admin")?.key ?? k8sTargets[0].key)
    }
  }, [selectedKey, k8sTargets])

  const selectedTarget = useMemo(
    () => k8sTargets.find((t) => t.key === selectedKey) ?? null,
    [k8sTargets, selectedKey],
  )

  const [inspectData, setInspectData] = useState<K8sRBACInspectResponse | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")

  // Dual control mode: visual vs natural language
  const [controlTab, setControlTab] = useState<"visual" | "nl">("visual")
  const [preset, setPreset] = useState<K8sRBACPreset>("app_ops")
  const [selectedNamespaces, setSelectedNamespaces] = useState<string[]>([])
  const [extraNamespaceInput, setExtraNamespaceInput] = useState("")
  const [customRules, setCustomRules] = useState<K8sRBACCustomRule[]>(() => buildDefaultRuleMatrix("app_ops"))
  const [allowSecrets, setAllowSecrets] = useState(false)
  const [allowPodExec, setAllowPodExec] = useState(false)
  const [allowNodeMetrics, setAllowNodeMetrics] = useState(false)
  const [pruneManaged, setPruneManaged] = useState(true)
  const [removeBindingIds, setRemoveBindingIds] = useState<string[]>([])

  // Natural language state
  const [nlMessage, setNlMessage] = useState("")

  // Plan & Apply state
  const [planBusy, setPlanBusy] = useState(false)
  const [planResult, setPlanResult] = useState<K8sRBACPlanResponse | null>(null)
  const [applyBusy, setApplyBusy] = useState(false)
  const [applyResult, setApplyResult] = useState<K8sRBACApplyResponse | null>(null)
  const [showYaml, setShowYaml] = useState(false)

  const loadInspect = useCallback(async () => {
    if (!selectedTarget) return
    setLoading(true)
    setError("")
    setPlanResult(null)
    setApplyResult(null)
    try {
      const [ctrlCluster, ctrlInstance] = controllerKey ? controllerKey.split("/") : ["", ""]
      const res = await inspectK8sRBAC(session, {
        cluster: selectedTarget.cluster,
        instance: selectedTarget.instance,
        controllerCluster: ctrlCluster || undefined,
        controllerInstance: ctrlInstance || undefined,
      })
      setInspectData(res)
      if (!controllerKey && res.controller) {
        setControllerKey(`${res.controller.cluster}/${res.controller.instance}`)
      }
      const initialNS =
        res.scope_summary.namespaces.length > 0
          ? res.scope_summary.namespaces
          : res.identity.namespace
            ? [res.identity.namespace]
            : []
      setSelectedNamespaces(initialNS)
      setAllowNodeMetrics(res.scope_summary.can_read_nodes && !res.scope_summary.is_cluster_admin)
      setRemoveBindingIds([])
    } catch (err) {
      setError((err as Error).message)
      setInspectData(null)
    } finally {
      setLoading(false)
    }
  }, [session, selectedTarget, controllerKey])

  useEffect(() => {
    void loadInspect()
  }, [loadInspect])

  const allBindings = useMemo<K8sRBACBindingRef[]>(() => {
    if (!inspectData) return []
    return [...inspectData.cluster_role_bindings, ...inspectData.role_bindings]
  }, [inspectData])

  const legacyBindings = useMemo(
    () =>
      allBindings.filter(
        (b) => !b.managed_by_doops && !(b.kind === "ClusterRoleBinding" && b.role_name === "doops-agent-node-stats-readonly"),
      ),
    [allBindings],
  )

  const namespaceChoices = useMemo(() => {
    const set = new Set<string>(inspectData?.available_namespaces ?? [])
    for (const ns of selectedNamespaces) set.add(ns)
    return Array.from(set).sort()
  }, [inspectData, selectedNamespaces])

  function handlePresetChange(next: K8sRBACPreset) {
    setPreset(next)
    setCustomRules(buildDefaultRuleMatrix(next))
    setAllowSecrets(next === "namespace_admin")
    setAllowPodExec(next === "namespace_admin")
    setPlanResult(null)
  }

  function toggleNamespace(ns: string) {
    setSelectedNamespaces((prev) =>
      prev.includes(ns) ? prev.filter((item) => item !== ns) : [...prev, ns].sort(),
    )
    setPlanResult(null)
  }

  function addExtraNamespace() {
    const clean = extraNamespaceInput.trim()
    if (!clean) return
    if (!isValidK8sDNSLabel(clean)) {
      setError(`命名空间「${clean}」不符合 Kubernetes DNS-1123 规范（仅支持小写字母、数字和连字符）`)
      return
    }
    setError("")
    if (!selectedNamespaces.includes(clean)) {
      setSelectedNamespaces((prev) => [...prev, clean].sort())
    }
    setExtraNamespaceInput("")
    setPlanResult(null)
  }

  function updateCustomRule(groupId: K8sRBACResourceGroupId, access: K8sRBACAccessLevel) {
    setCustomRules((prev) =>
      prev.map((r) => (r.resource_group === groupId ? { ...r, access } : r)),
    )
    setPlanResult(null)
  }

  function toggleRemoveBinding(b: K8sRBACBindingRef) {
    const id = bindingId(b)
    setRemoveBindingIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
    setPlanResult(null)
  }

  async function runStructuredPlan() {
    if (!selectedTarget || planBusy) return
    if (selectedNamespaces.length === 0) {
      setError("请至少勾选 1 个允许访问的 Kubernetes 命名空间")
      return
    }
    setPlanBusy(true)
    setError("")
    setApplyResult(null)
    try {
      const [ctrlCluster, ctrlInstance] = (controllerKey || "").split("/")
      const removeBindings = legacyBindings.filter((b) => removeBindingIds.includes(bindingId(b)))
      const spec: K8sRBACSpec = {
        preset,
        namespaces: selectedNamespaces,
        ...(preset === "custom" ? { custom_rules: customRules } : {}),
        ...(preset !== "custom" ? { allow_secrets: allowSecrets, allow_pod_exec: allowPodExec } : {}),
        allow_node_metrics: allowNodeMetrics,
        prune_managed_bindings: pruneManaged,
        ...(removeBindings.length > 0 ? { remove_bindings: removeBindings } : {}),
      }
      const res = await planK8sRBAC(session, {
        mode: "structured",
        cluster: selectedTarget.cluster,
        instance: selectedTarget.instance,
        controller_cluster: ctrlCluster || undefined,
        controller_instance: ctrlInstance || undefined,
        spec,
      })
      setPlanResult(res)
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setPlanBusy(false)
    }
  }

  async function runNaturalLanguagePlan() {
    if (!selectedTarget || planBusy) return
    if (!nlMessage.trim()) {
      setError("请输入自然语言指令，例如“收窄为只读排障权限，禁止查看 Secret”")
      return
    }
    setPlanBusy(true)
    setError("")
    setApplyResult(null)
    try {
      const [ctrlCluster, ctrlInstance] = (controllerKey || "").split("/")
      const res = await planK8sRBAC(session, {
        mode: "natural_language",
        cluster: selectedTarget.cluster,
        instance: selectedTarget.instance,
        controller_cluster: ctrlCluster || undefined,
        controller_instance: ctrlInstance || undefined,
        message: nlMessage.trim(),
      })
      setPlanResult(res)
      if (res.spec) {
        setPreset(res.spec.preset)
        setSelectedNamespaces(res.spec.namespaces)
        if (res.diff?.rule_matrix) setCustomRules(res.diff.rule_matrix)
      }
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setPlanBusy(false)
    }
  }

  async function executeApply() {
    if (!planResult?.spec || !planResult.plan_digest || applyBusy) return
    setApplyBusy(true)
    setError("")
    try {
      const res = await applyK8sRBAC(session, {
        cluster: planResult.target.cluster,
        instance: planResult.target.instance,
        controller_cluster: planResult.controller.cluster,
        controller_instance: planResult.controller.instance,
        spec: planResult.spec,
        plan_digest: planResult.plan_digest,
        confirm: true,
      })
      setApplyResult(res)
      setPlanResult(null)
      if (res.refreshed_inspect) {
        setInspectData(res.refreshed_inspect)
        setSelectedNamespaces(res.refreshed_inspect.scope_summary.namespaces)
        setRemoveBindingIds([])
      } else {
        await loadInspect()
      }
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setApplyBusy(false)
    }
  }

  const bindingColumns = useMemo<ColumnDef<K8sRBACBindingRef, unknown>[]>(
    () => [
      {
        id: "kind",
        accessorKey: "kind",
        header: "绑定类型",
        meta: { cellClassName: "whitespace-nowrap" },
        cell: ({ row }) => (
          <Badge variant={row.original.kind === "ClusterRoleBinding" ? "warning" : "outline"}>
            {row.original.kind}
          </Badge>
        ),
      },
      {
        id: "namespace",
        accessorFn: (b) => b.namespace || "全集群",
        header: "作用命名空间",
        meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
      },
      {
        id: "name",
        accessorKey: "name",
        header: "绑定对象名",
        meta: { cellClassName: "font-mono text-xs text-foreground" },
      },
      {
        id: "role",
        accessorFn: (b) => `${b.role_kind || ""}/${b.role_name || ""}`,
        header: "引用角色",
        meta: { cellClassName: "font-mono text-xs text-muted-foreground" },
      },
      {
        id: "origin",
        accessorFn: (b) => (b.managed_by_doops ? "DoOps 纳管" : "历史/外部"),
        header: "管理来源",
        meta: { cellClassName: "whitespace-nowrap" },
        cell: ({ row }) => (
          <Badge variant={row.original.managed_by_doops ? "primary" : "outline"}>
            {row.original.managed_by_doops ? "DoOps 纳管" : "历史/外部"}
          </Badge>
        ),
      },
    ],
    [],
  )

  const sameClusterControllers = useMemo(() => {
    if (!selectedTarget) return []
    return k8sTargets.filter((t) => t.cluster === selectedTarget.cluster)
  }, [k8sTargets, selectedTarget])

  return (
    <ConsolePage className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b pb-3">
        <div className="min-w-0 flex-1 space-y-0.5">
          <h2 className="text-base font-semibold tracking-tight text-foreground">K8s 权限治理（原生 RBAC）</h2>
          <p className="text-xs text-muted-foreground">
            直接透视与编排目标 Agent ServiceAccount 的 Kubernetes RBAC（由 K8s API Server 强制生效）；若需同时隔离宿主机入口，请配合关闭 hostAccess.enabled=false（非特权模式）。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Select
            aria-label="选择被治理的 K8s Agent"
            scale="sm"
            className="w-48 font-mono"
            value={selectedKey}
            onChange={(e) => {
              setSelectedKey(e.target.value)
              setControllerKey("")
            }}
          >
            {k8sTargets.length === 0 ? (
              <option value="">暂无在线 K8s Agent</option>
            ) : (
              k8sTargets.map((t) => (
                <option key={t.key} value={t.key}>
                  {t.key}
                </option>
              ))
            )}
          </Select>
          {sameClusterControllers.length > 0 && (
            <Select
              aria-label="选择执行变更的控制 Agent"
              scale="sm"
              className="w-48 font-mono"
              value={controllerKey}
              onChange={(e) => setControllerKey(e.target.value)}
            >
              {sameClusterControllers.map((t) => (
                <option key={t.key} value={t.key}>
                  控制节点: {t.instance}
                </option>
              ))}
            </Select>
          )}
          <Button type="button" size="sm" disabled={loading || !selectedTarget} onClick={() => void loadInspect()}>
            <RefreshCw className={`size-3.5 ${loading ? "animate-spin" : ""}`} />
            刷新探测
          </Button>
        </div>
      </div>

      {error && <StatusBanner tone="error" compact>{error}</StatusBanner>}

      {applyResult && (
        <StatusBanner tone={applyResult.verified ? "success" : "warning"} className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">
              {applyResult.verified
                ? "K8s RBAC 已生效并通过 kubectl auth can-i 实时核验。"
                : "K8s RBAC 已写入集群，但部分 auth can-i 核验未达预期（可能存在未移除的宽泛旧绑定）。"}
            </span>
            <Button type="button" size="sm" variant="ghost" onClick={() => setApplyResult(null)}>
              关闭
            </Button>
          </div>
          {applyResult.verification.length > 0 && (
            <div className="flex flex-wrap gap-1.5 text-2xs">
              {applyResult.verification.map((chk, idx) => (
                <Badge key={`${chk.namespace}-${chk.resource}-${idx}`} variant={chk.passed ? "success" : "danger"}>
                  {chk.namespace} · {chk.verb} {chk.resource}: {chk.actual ? "允许" : "拒绝"}
                  {chk.passed ? " ✓" : ` (期望${chk.expected ? "允许" : "拒绝"})`}
                </Badge>
              ))}
            </div>
          )}
        </StatusBanner>
      )}

      {k8sTargets.length === 0 ? (
        <EmptyState
          title="暂无在线 Kubernetes Agent"
          description="请先在「首次接入」部署并连接至少一个 Kubernetes 集群 Agent 后再进行 K8s RBAC 治理。"
        />
      ) : loading && !inspectData ? (
        <div className="grid gap-3 md:grid-cols-3">
          <Skeleton className="h-28" />
          <Skeleton className="h-28" />
          <Skeleton className="h-28" />
        </div>
      ) : inspectData ? (
        <div className="space-y-4">
          {/* Risk banners */}
          {inspectData.risks.map((risk) => (
            <StatusBanner
              key={risk.code}
              tone={risk.severity === "high" ? "error" : risk.severity === "medium" ? "warning" : "info"}
              compact
            >
              <strong className="font-medium">{risk.title}：</strong>
              {risk.detail}
            </StatusBanner>
          ))}

          {/* Current live K8s RBAC overview */}
          <div className="grid gap-3 md:grid-cols-3">
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="text-xs font-medium text-muted-foreground">Agent K8s 身份与隔离级别</CardTitle>
              </CardHeader>
              <CardContent className="space-y-2 text-xs">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge variant={describeK8sRBACScopeLevel(inspectData.scope_summary.level).variant}>
                    {describeK8sRBACScopeLevel(inspectData.scope_summary.level).label}
                  </Badge>
                  {inspectData.controller && (
                    <Badge variant={inspectData.controller.can_manage_rbac ? "outline" : "warning"}>
                      控制节点: {inspectData.controller.instance}
                      {inspectData.controller.can_manage_rbac ? "" : " (无 RBAC 写权)"}
                    </Badge>
                  )}
                </div>
                <div className="font-mono text-2xs text-muted-foreground">
                  SA: <span className="text-foreground">{inspectData.identity.namespace}/{inspectData.identity.service_account}</span>
                </div>
                <div className="flex flex-wrap gap-1">
                  <Badge variant={inspectData.scope_summary.can_write_workloads ? "primary" : "outline"}>
                    工作负载: {inspectData.scope_summary.can_write_workloads ? "可写" : "只读"}
                  </Badge>
                  <Badge variant={inspectData.scope_summary.can_read_secrets ? "warning" : "success"}>
                    Secret: {inspectData.scope_summary.can_read_secrets ? "可读" : "已禁用"}
                  </Badge>
                  <Badge variant={inspectData.scope_summary.can_exec_pods ? "warning" : "success"}>
                    Exec: {inspectData.scope_summary.can_exec_pods ? "允许" : "已禁用"}
                  </Badge>
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="text-xs font-medium text-muted-foreground">已授权命名空间范围</CardTitle>
              </CardHeader>
              <CardContent className="space-y-2 text-xs">
                {inspectData.scope_summary.is_cluster_admin ? (
                  <p className="text-destructive">全部命名空间（cluster-admin，共发现 {inspectData.available_namespaces.length} 个）</p>
                ) : inspectData.scope_summary.namespaces.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5">
                    {inspectData.scope_summary.namespaces.map((ns) => (
                      <Badge key={ns} variant="primary" className="font-mono">
                        {ns}
                      </Badge>
                    ))}
                  </div>
                ) : (
                  <p className="text-muted-foreground">暂无命名空间级绑定</p>
                )}
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="flex flex-row items-center justify-between pb-2">
                <CardTitle className="text-xs font-medium text-muted-foreground">
                  可访问此 Agent 的用户（{inspectData.authorized_users.length}）
                </CardTitle>
                {onOpenGrants && (
                  <Button
                    type="button"
                    size="sm"
                    variant="link"
                    className="h-auto p-0 text-2xs"
                    onClick={() =>
                      onOpenGrants({
                        cluster: inspectData.target.cluster,
                        instance: inspectData.target.instance,
                        nonce: Date.now(),
                      })
                    }
                  >
                    管理目标授权 →
                  </Button>
                )}
              </CardHeader>
              <CardContent className="space-y-1.5 text-xs">
                {inspectData.authorized_users.length === 0 ? (
                  <p className="text-muted-foreground">暂无普通用户授权（仅管理员可见）</p>
                ) : (
                  <div className="flex flex-wrap gap-1.5">
                    {inspectData.authorized_users.map((u) => (
                      <Badge key={u.user_id} variant={u.is_admin ? "outline" : "warning"}>
                        {u.username} {u.is_admin ? "(管理员)" : `(${u.grant_scope})`}
                      </Badge>
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>
          </div>

          {/* Dual control mode: Visual Matrix OR Natural Language */}
          <PageSection title="调整 K8s 资源访问边界（预演 Diff → 确认应用 → auth can-i 核验）">
            <div className="space-y-4">
              <Tabs value={controlTab} onValueChange={(v) => setControlTab(v as "visual" | "nl")}>
                <TabsList>
                  <TabsTrigger value="visual">
                    <SlidersHorizontal className="mr-1.5 size-3.5" />
                    界面可视化控制
                  </TabsTrigger>
                  <TabsTrigger value="nl">
                    <Sparkles className="mr-1.5 size-3.5" />
                    自然语言控制
                  </TabsTrigger>
                </TabsList>

                <TabsContent value="visual" className="mt-4 space-y-4">
                  {/* Preset selector */}
                  <div className="space-y-2">
                    <div className="text-xs font-medium text-foreground">1. 选择权限预设</div>
                    <div className="grid gap-2 md:grid-cols-2 xl:grid-cols-4">
                      {K8S_RBAC_PRESETS.map((item) => {
                        const active = preset === item.id
                        return (
                          <button
                            key={item.id}
                            type="button"
                            onClick={() => handlePresetChange(item.id)}
                            className={`rounded-lg border p-3 text-left transition-colors ${
                              active
                                ? "border-primary bg-primary/5"
                                : "border-border bg-card hover:bg-muted/40"
                            }`}
                          >
                            <div className="flex items-center justify-between gap-2">
                              <span className="text-xs font-semibold text-foreground">{item.label}</span>
                              {active && <Check className="size-3.5 text-primary" />}
                            </div>
                            <p className="mt-1 text-2xs leading-relaxed text-muted-foreground">{item.summary}</p>
                          </button>
                        )
                      })}
                    </div>
                  </div>

                  {/* Namespaces */}
                  <div className="space-y-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-xs font-medium text-foreground">
                        2. 勾选允许访问的命名空间（已选 {selectedNamespaces.length} 个）
                      </span>
                      <div className="flex items-center gap-1.5">
                        <Input
                          scale="sm"
                          className="w-44 font-mono"
                          placeholder="手工添加命名空间名"
                          value={extraNamespaceInput}
                          onChange={(e) => setExtraNamespaceInput(e.target.value)}
                          onKeyDown={(e) => {
                            if (e.key === "Enter") {
                              e.preventDefault()
                              addExtraNamespace()
                            }
                          }}
                        />
                        <Button type="button" size="sm" variant="outline" onClick={addExtraNamespace}>
                          添加
                        </Button>
                      </div>
                    </div>
                    <div className="flex flex-wrap gap-2 rounded-lg bg-muted/20 p-3">
                      {namespaceChoices.map((ns) => (
                        <label
                          key={ns}
                          className="inline-flex cursor-pointer items-center gap-1.5 rounded-md border bg-card px-2.5 py-1 font-mono text-xs"
                        >
                          <Checkbox
                            checked={selectedNamespaces.includes(ns)}
                            onChange={() => toggleNamespace(ns)}
                          />
                          <span>{ns}</span>
                        </label>
                      ))}
                    </div>
                  </div>

                  {/* Custom resource matrix OR preset safety switches */}
                  {preset === "custom" ? (
                    <div className="space-y-2">
                      <div className="text-xs font-medium text-foreground">3. 资源 × 权限矩阵</div>
                      <div className="grid gap-2 md:grid-cols-2">
                        {K8S_RBAC_RESOURCE_GROUPS.map((grp) => {
                          const current = customRules.find((r) => r.resource_group === grp.id)?.access ?? "none"
                          const options: Array<{ value: K8sRBACAccessLevel; label: string }> = grp.supportsRead
                            ? [
                                { value: "none", label: "禁止" },
                                { value: "read", label: "只读" },
                                { value: "write", label: "读写" },
                              ]
                            : [
                                { value: "none", label: "禁止" },
                                { value: "write", label: "允许" },
                              ]
                          return (
                            <div
                              key={grp.id}
                              className="flex items-center justify-between gap-3 rounded-lg border bg-card px-3 py-2"
                            >
                              <div className="min-w-0">
                                <div className="text-xs font-medium text-foreground">{grp.label}</div>
                                <div className="text-2xs text-muted-foreground">{grp.description}</div>
                              </div>
                              <SegmentedControl
                                ariaLabel={`${grp.label} 权限级别`}
                                value={current}
                                onChange={(val) => updateCustomRule(grp.id, val)}
                                options={options}
                              />
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  ) : (
                    <div className="flex flex-wrap items-center gap-6 rounded-lg bg-muted/20 px-3 py-2.5 text-xs">
                      <label className="flex items-center gap-2">
                        <Switch checked={allowSecrets} onCheckedChange={setAllowSecrets} />
                        <span>允许读取 Secret</span>
                      </label>
                      <label className="flex items-center gap-2">
                        <Switch checked={allowPodExec} onCheckedChange={setAllowPodExec} />
                        <span>允许进入容器 (pods/exec)</span>
                      </label>
                      <label className="flex items-center gap-2">
                        <Switch checked={allowNodeMetrics} onCheckedChange={setAllowNodeMetrics} />
                        <span>允许只读节点水位 (nodes/stats)</span>
                      </label>
                      <label className="flex items-center gap-2">
                        <Switch checked={pruneManaged} onCheckedChange={setPruneManaged} />
                        <span>自动清理未勾选命名空间的旧 DoOps 绑定</span>
                      </label>
                    </div>
                  )}

                  {/* Legacy bindings explicit shrink checkboxes */}
                  {legacyBindings.length > 0 && (
                    <div className="space-y-2 rounded-lg bg-muted/20 p-3">
                      <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                        <ShieldAlert className="size-3.5 text-warning" />
                        检测到 {legacyBindings.length} 条历史/外部 K8s 绑定（如需真正收窄权限，请勾选移除）
                      </div>
                      <div className="flex flex-wrap gap-2">
                        {legacyBindings.map((b) => {
                          const id = bindingId(b)
                          return (
                            <label
                              key={id}
                              className="inline-flex cursor-pointer items-center gap-1.5 rounded-md border bg-card px-2.5 py-1 font-mono text-2xs"
                            >
                              <Checkbox
                                checked={removeBindingIds.includes(id)}
                                onChange={() => toggleRemoveBinding(b)}
                              />
                              <span>
                                移除 {b.kind === "RoleBinding" ? `${b.namespace}/${b.name}` : b.name} ({b.role_name})
                              </span>
                            </label>
                          )
                        })}
                      </div>
                    </div>
                  )}

                  <div className="flex justify-end">
                    <Button type="button" variant="primary" size="sm" disabled={planBusy} onClick={() => void runStructuredPlan()}>
                      <ShieldCheck className="size-3.5" />
                      {planBusy ? "正在 Server Dry-Run 预演…" : "预演方案（Server Dry-Run）"}
                    </Button>
                  </div>
                </TabsContent>

                <TabsContent value="nl" className="mt-4 space-y-3">
                  <div className="flex flex-wrap gap-1.5">
                    {K8S_RBAC_NL_EXAMPLES.map((example) => (
                      <Button
                        key={example}
                        type="button"
                        size="sm"
                        variant="outline"
                        className="h-auto whitespace-normal py-1 text-left text-2xs"
                        onClick={() => setNlMessage(example)}
                      >
                        {example}
                      </Button>
                    ))}
                  </div>
                  <Textarea
                    rows={3}
                    value={nlMessage}
                    onChange={(e) => setNlMessage(e.target.value)}
                    placeholder="用自然语言描述你想查询或调整的 K8s 资源权限，例如：把 xct 权限收窄为只允许管理 xct 和 xct-test 的 Deployment 与日志，禁止查看 Secret"
                  />
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-2xs text-muted-foreground">
                      自然语言仅生成结构化方案并经 K8s Server-Side Dry-Run 预演，必须由管理员审查后点击确认才会写入集群。
                    </span>
                    <Button type="button" variant="primary" size="sm" disabled={planBusy || !nlMessage.trim()} onClick={() => void runNaturalLanguagePlan()}>
                      <Sparkles className="size-3.5" />
                      {planBusy ? "正在规划并预演…" : "生成 RBAC 方案并预演"}
                    </Button>
                  </div>
                </TabsContent>
              </Tabs>

              {/* Plan preview & confirmation */}
              {planResult && (
                <div className="space-y-3 border-t pt-4">
                  <StatusBanner tone={planResult.dry_run_ok ? "info" : "warning"}>
                    <div className="space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge variant="primary">
                          {planResult.intent === "audit_only" ? "只读权限评估" : "变更预演方案"}
                        </Badge>
                        <Badge variant="outline">
                          规划引擎：{planResult.planner === "llm" ? `AI (${planResult.model || "model"})` : planResult.planner === "deterministic" ? "确定性解析" : "可视化配置"}
                        </Badge>
                        {planResult.intent === "mutate" && (
                          <Badge variant={planResult.dry_run_ok ? "success" : "danger"}>
                            Server Dry-Run: {planResult.dry_run_ok ? "通过" : "未通过"}
                          </Badge>
                        )}
                      </div>
                      <p className="text-xs leading-relaxed text-foreground">{planResult.explanation}</p>
                    </div>
                  </StatusBanner>

                  {planResult.warnings && planResult.warnings.length > 0 && (
                    <StatusBanner tone="warning" compact>
                      {planResult.warnings.join("；")}
                    </StatusBanner>
                  )}

                  {planResult.intent === "mutate" && planResult.diff && (
                    <div className="space-y-3 rounded-lg bg-muted/20 p-3 text-xs">
                      <div className="grid gap-3 md:grid-cols-2">
                        <div className="space-y-1">
                          <div className="font-medium text-foreground">命名空间变更 Diff</div>
                          <div className="flex flex-wrap gap-1.5 font-mono text-2xs">
                            {planResult.diff.added_namespaces.map((ns) => (
                              <Badge key={`add-${ns}`} variant="success">+ {ns}</Badge>
                            ))}
                            {planResult.diff.kept_namespaces.map((ns) => (
                              <Badge key={`keep-${ns}`} variant="outline">= {ns}</Badge>
                            ))}
                            {planResult.diff.removed_namespaces.map((ns) => (
                              <Badge key={`rm-${ns}`} variant="danger">- {ns}</Badge>
                            ))}
                          </div>
                        </div>
                        <div className="space-y-1">
                          <div className="font-medium text-foreground">受影响用户与待移除绑定</div>
                          <div className="text-2xs text-muted-foreground">
                            受影响用户：{planResult.diff.affected_users.length > 0 ? planResult.diff.affected_users.join("、") : "仅平台管理员"}
                          </div>
                          {planResult.diff.bindings_to_remove.length > 0 && (
                            <div className="text-2xs text-destructive">
                              将移除旧绑定：{planResult.diff.bindings_to_remove.map((b) => (b.namespace ? `${b.namespace}/${b.name}` : b.name)).join("、")}
                            </div>
                          )}
                        </div>
                      </div>

                      <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-2.5">
                        <Button type="button" size="sm" variant="ghost" onClick={() => setShowYaml((v) => !v)}>
                          {showYaml ? "收起完整 RBAC YAML" : `查看完整 RBAC YAML（${planResult.diff.managed_objects.length} 个对象）`}
                        </Button>
                        <div className="flex items-center gap-2">
                          <Button type="button" size="sm" variant="ghost" onClick={() => setPlanResult(null)}>
                            取消
                          </Button>
                          <Button
                            type="button"
                            size="sm"
                            variant="primary"
                            disabled={applyBusy || !planResult.dry_run_ok}
                            onClick={() => void executeApply()}
                          >
                            {applyBusy ? "正在应用并核验…" : "确认应用并实时核验"}
                          </Button>
                        </div>
                      </div>

                      {showYaml && planResult.manifest_yaml && (
                        <pre className="max-h-72 overflow-auto rounded-md bg-background p-3 font-mono text-2xs leading-relaxed text-foreground">
                          {planResult.manifest_yaml}
                        </pre>
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          </PageSection>

          {/* Current bindings table */}
          <PageSection title={`当前 K8s 绑定明细（共 ${allBindings.length} 条）`}>
            <DataTable<K8sRBACBindingRef, unknown>
              density="compact"
              data={allBindings}
              getRowId={(b) => bindingId(b)}
              empty="暂未检测到关联该 ServiceAccount 的 RoleBinding 或 ClusterRoleBinding"
              columns={bindingColumns}
            />
          </PageSection>
        </div>
      ) : null}
    </ConsolePage>
  )
}
