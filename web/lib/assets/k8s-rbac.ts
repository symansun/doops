import type { Session } from "../core/client.ts"
import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "../core/network-error.ts"

export type K8sRBACPreset = "readonly" | "app_ops" | "namespace_admin" | "custom"
export type K8sRBACAccessLevel = "none" | "read" | "write"
export type K8sRBACResourceGroupId =
  | "workloads"
  | "pods_logs"
  | "pod_exec"
  | "network"
  | "configmaps"
  | "secrets"
  | "storage"
  | "jobs"

export interface K8sRBACBindingRef {
  kind: "ClusterRoleBinding" | "RoleBinding"
  namespace?: string
  name: string
  role_kind?: string
  role_name?: string
  managed_by_doops: boolean
}

export interface K8sRBACAuthorizedUser {
  user_id: string
  username: string
  is_admin: boolean
  grant_scope: string
}

export interface K8sRBACRiskItem {
  severity: "high" | "medium" | "info"
  code: string
  title: string
  detail: string
}

export interface K8sRBACTargetInfo {
  cluster: string
  instance: string
  online: boolean
  mode?: string
}

export interface K8sRBACControllerInfo {
  cluster: string
  instance: string
  self: boolean
  can_manage_rbac: boolean
}

export interface K8sRBACIdentity {
  service_account: string
  namespace: string
  pod_name?: string
  whoami?: string
}

export interface K8sRBACScopeSummary {
  level: "cluster_admin" | "cluster_scoped" | "namespace_scoped" | "restricted"
  is_cluster_admin: boolean
  namespaces: string[]
  can_read_secrets: boolean
  can_exec_pods: boolean
  can_write_workloads: boolean
  can_manage_rbac: boolean
  can_read_nodes: boolean
}

export interface K8sRBACInspectResponse {
  target: K8sRBACTargetInfo
  controller?: K8sRBACControllerInfo
  identity: K8sRBACIdentity
  scope_summary: K8sRBACScopeSummary
  cluster_role_bindings: K8sRBACBindingRef[]
  role_bindings: K8sRBACBindingRef[]
  available_namespaces: string[]
  authorized_users: K8sRBACAuthorizedUser[]
  risks: K8sRBACRiskItem[]
  controller_options: K8sRBACTargetInfo[]
  warnings?: string[]
}

export interface K8sRBACCustomRule {
  resource_group: K8sRBACResourceGroupId
  access: K8sRBACAccessLevel
}

export interface K8sRBACSpec {
  preset: K8sRBACPreset
  namespaces: string[]
  custom_rules?: K8sRBACCustomRule[]
  allow_secrets?: boolean
  allow_pod_exec?: boolean
  allow_node_metrics: boolean
  prune_managed_bindings: boolean
  remove_bindings?: K8sRBACBindingRef[]
}

export interface K8sRBACDiffSummary {
  added_namespaces: string[]
  removed_namespaces: string[]
  kept_namespaces: string[]
  rule_matrix: K8sRBACCustomRule[]
  managed_objects: string[]
  bindings_to_remove: K8sRBACBindingRef[]
  broad_legacy_bindings: K8sRBACBindingRef[]
  affected_users: string[]
}

export interface K8sRBACPlanResponse {
  ok: boolean
  intent: "mutate" | "audit_only"
  planner: "structured" | "llm" | "deterministic"
  model?: string
  explanation: string
  target: K8sRBACTargetInfo
  controller: K8sRBACControllerInfo
  identity: K8sRBACIdentity
  spec?: K8sRBACSpec
  diff?: K8sRBACDiffSummary
  manifest_yaml?: string
  plan_digest?: string
  dry_run_ok: boolean
  dry_run_output?: string
  warnings?: string[]
  inspect_before: K8sRBACInspectResponse
}

export interface K8sRBACVerifyCheck {
  namespace: string
  resource: string
  verb: string
  expected: boolean
  actual: boolean
  passed: boolean
}

export interface K8sRBACApplyResponse {
  ok: boolean
  applied: boolean
  verified: boolean
  apply_output: string
  deleted_bindings?: string[]
  verification: K8sRBACVerifyCheck[]
  refreshed_inspect?: K8sRBACInspectResponse
}

export const K8S_RBAC_PRESETS: ReadonlyArray<{
  id: K8sRBACPreset
  label: string
  summary: string
}> = [
  {
    id: "app_ops",
    label: "应用运维（推荐）",
    summary: "支持工作负载部署/重启/扩缩容、Pod 日志、Service/Ingress 与 ConfigMap；默认禁止读取 Secret 与 Pod Exec。",
  },
  {
    id: "readonly",
    label: "只读排障",
    summary: "仅允许查看 Pod、日志、事件、Deployment、Service、Ingress、ConfigMap 与 PVC，禁止一切写操作与 Secret。",
  },
  {
    id: "namespace_admin",
    label: "命名空间管理",
    summary: "所选命名空间内全部常规资源可读写（含 Secret 与 Pod Exec），严格隔离在指定命名空间内。",
  },
  {
    id: "custom",
    label: "自定义资源矩阵",
    summary: "逐项精细配置 8 类 Kubernetes 资源的无权限 / 只读 / 读写级别。",
  },
]

export const K8S_RBAC_RESOURCE_GROUPS: ReadonlyArray<{
  id: K8sRBACResourceGroupId
  label: string
  description: string
  supportsRead: boolean
}> = [
  { id: "workloads", label: "工作负载", description: "Deployment / StatefulSet / DaemonSet / 扩缩容", supportsRead: true },
  { id: "pods_logs", label: "Pod 与日志", description: "Pod、容器日志与事件", supportsRead: true },
  { id: "pod_exec", label: "容器终端 (Exec)", description: "pods/exec 与端口转发（高敏）", supportsRead: false },
  { id: "network", label: "服务与路由", description: "Service / Endpoints / Ingress / NetworkPolicy", supportsRead: true },
  { id: "configmaps", label: "配置字典", description: "ConfigMap 非敏感配置", supportsRead: true },
  { id: "secrets", label: "密钥 (Secret)", description: "Kubernetes Secret（默认禁读）", supportsRead: true },
  { id: "storage", label: "持久化存储", description: "PersistentVolumeClaim (PVC)", supportsRead: true },
  { id: "jobs", label: "批处理任务", description: "Job / CronJob", supportsRead: true },
]

export const K8S_RBAC_NL_EXAMPLES: readonly string[] = [
  "查一下这个 Agent 和对应用户目前能访问哪些 K8s 资源，有没有越权风险？",
  "收窄为仅当前命名空间的应用运维权限，允许重启和部署工作负载、看日志，禁止查看 Secret",
  "改为只读排障权限，仅允许查看当前命名空间的 Pod、日志、Deployment 和 Service",
  "开启只读节点水位监控（nodes/stats），并保留当前命名空间的应用运维权限（无 Secret）",
]

export function describeK8sRBACScopeLevel(level: K8sRBACScopeSummary["level"]): {
  label: string
  variant: "danger" | "warning" | "success" | "outline"
} {
  switch (level) {
    case "cluster_admin":
      return { label: "全集群 cluster-admin", variant: "danger" }
    case "cluster_scoped":
      return { label: "跨命名空间集群权限", variant: "warning" }
    case "namespace_scoped":
      return { label: "命名空间隔离", variant: "success" }
    default:
      return { label: "最小受限", variant: "outline" }
  }
}

export function buildDefaultRuleMatrix(preset: K8sRBACPreset): K8sRBACCustomRule[] {
  return K8S_RBAC_RESOURCE_GROUPS.map((g) => {
    if (preset === "readonly") {
      return {
        resource_group: g.id,
        access: g.id === "secrets" || g.id === "pod_exec" ? "none" : "read",
      }
    }
    if (preset === "namespace_admin") {
      return { resource_group: g.id, access: "write" }
    }
    // app_ops / custom initial baseline
    if (g.id === "secrets" || g.id === "pod_exec") {
      return { resource_group: g.id, access: "none" }
    }
    if (g.id === "storage") {
      return { resource_group: g.id, access: "read" }
    }
    return { resource_group: g.id, access: "write" }
  })
}

const DNS_LABEL_RE = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/

export function isValidK8sDNSLabel(raw: string): boolean {
  return DNS_LABEL_RE.test(raw.trim())
}

export interface RestrictedHelmConfigInput {
  releaseNamespace: string
  cluster: string
  instance: string
  gatewayUrl: string
  serviceAccount: string
  scopeMode: "namespaces" | "cluster_admin"
  namespaces: string[]
  clusterRole: "view" | "edit" | "admin" | "cluster-admin"
  disablePrivileged: boolean
}

export function buildRestrictedAgentHelmSnippet(input: RestrictedHelmConfigInput): {
  valuesYaml: string
  helmCommand: string
  valid: boolean
  error?: string
} {
  const relNs = input.releaseNamespace.trim() || "doops"
  const cluster = input.cluster.trim() || "prod"
  const instance = input.instance.trim() || "app-a"
  const sa = input.serviceAccount.trim() || "doops-agent"
  const gw = input.gatewayUrl.trim() || "wss://gateway.acme.example/v1/agent/connect"

  if (!isValidK8sDNSLabel(relNs)) {
    return { valuesYaml: "", helmCommand: "", valid: false, error: `安装命名空间「${relNs}」不符合 DNS-1123 规范` }
  }
  if (!isValidK8sDNSLabel(sa) || sa === "default") {
    return { valuesYaml: "", helmCommand: "", valid: false, error: "ServiceAccount 须为专用小写标识，不能使用 default" }
  }

  const cleanNS = Array.from(
    new Set(
      input.namespaces
        .map((n) => n.trim())
        .filter(Boolean),
    ),
  )
  if (input.scopeMode === "namespaces") {
    if (cleanNS.length === 0) {
      return { valuesYaml: "", helmCommand: "", valid: false, error: "受限命名空间模式至少填写 1 个命名空间" }
    }
    const invalid = cleanNS.find((n) => !isValidK8sDNSLabel(n))
    if (invalid) {
      return { valuesYaml: "", helmCommand: "", valid: false, error: `目标命名空间「${invalid}」不符合 DNS-1123 规范` }
    }
  }

  const role = input.scopeMode === "cluster_admin" ? "cluster-admin" : input.clusterRole
  const lines = [
    "gateway:",
    `  url: ${JSON.stringify(gw)}`,
    `  cluster: ${JSON.stringify(cluster)}`,
    `  instance: ${JSON.stringify(instance)}`,
    "  enrollmentTokenSecret: doops-agent-enroll",
    "kubeconfig:",
    "  source: serviceAccount",
    "serviceAccount:",
    `  name: ${JSON.stringify(sa)}`,
    "rbac:",
    "  create: true",
    `  clusterRole: ${JSON.stringify(role)}`,
  ]
  if (input.scopeMode === "namespaces") {
    lines.push("  namespaces:")
    for (const ns of cleanNS) {
      lines.push(`    - ${JSON.stringify(ns)}`)
    }
  }
  if (input.disablePrivileged) {
    lines.push(
      "hostAccess:",
      "  enabled: false",
      "securityContext:",
      "  privileged: false",
    )
  }
  const valuesYaml = lines.join("\n") + "\n"
  const helmCommand = [
    `helm upgrade --install doops-agent-${instance} ./backend/deploy/helm/doops-agent \\`,
    `  --namespace ${relNs} --create-namespace \\`,
    `  -f values-${instance}.yaml \\`,
    `  --set image.repository=<IMAGE_REPOSITORY> \\`,
    `  --set image.digest=sha256:<VERIFIED_DIGEST>`,
  ].join("\n")
  return { valuesYaml, helmCommand, valid: true }
}

async function rbacRequest<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await consoleFetch(`/api/admin/k8s-rbac/${path}`, {
    ...init,
    headers: {
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...(init?.headers ?? {}),
    },
  })
  const parsed = await readJsonObject(res)
  if (!res.ok) {
    const serverMsg =
      (typeof parsed?.message === "string" && parsed.message.trim()) ||
      (typeof parsed?.error === "string" && parsed.error.trim()) ||
      ""
    throw new Error(serverMsg || httpGatewayErrorMessage(res.status, "K8s 权限治理请求失败"))
  }
  return parsed as unknown as T
}

const demoRbacSpecs = new Map<string, K8sRBACSpec>()

function buildDemoK8sRBACInspect(cluster: string, instance: string): K8sRBACInspectResponse {
  const applied = demoRbacSpecs.get(`${cluster}/${instance}`)
  const defaultNs = instance === "web-02" ? ["apps", "auth"] : instance === "db-01" ? ["staging-apps", "data-ops"] : ["apps"]
  const namespaces = applied?.namespaces?.length ? applied.namespaces : defaultNs
  const rules = applied?.custom_rules ?? buildDefaultRuleMatrix(applied?.preset ?? "app_ops")
  const ruleMap = Object.fromEntries(rules.map((r) => [r.resource_group, r.access]))
  return {
    target: { cluster, instance, online: true, mode: "kubernetes" },
    controller: { cluster, instance: "web-02", self: instance === "web-02", can_manage_rbac: true },
    identity: { service_account: "doops-agent", namespace: "doops-system", pod_name: `doops-agent-${instance}-0` },
    scope_summary: {
      level: "namespace_scoped",
      is_cluster_admin: false,
      namespaces,
      can_read_secrets: applied?.allow_secrets ?? (ruleMap.secrets !== "none"),
      can_exec_pods: applied?.allow_pod_exec ?? (ruleMap.pod_exec !== "none"),
      can_write_workloads: ruleMap.workloads === "write",
      can_manage_rbac: instance === "web-02",
      can_read_nodes: applied?.allow_node_metrics ?? true,
    },
    cluster_role_bindings: [],
    role_bindings: namespaces.map((ns) => ({
      kind: "RoleBinding" as const,
      namespace: ns,
      name: `doops-managed-${instance}-${ns}`,
      role_kind: "Role",
      role_name: `doops-managed-${instance}-role`,
      managed_by_doops: true,
    })),
    available_namespaces: ["apps", "auth", "batch", "monitoring", "staging-apps", "data-ops"],
    authorized_users: [
      { user_id: "usr_ops01", username: "ops-zhang", is_admin: false, grant_scope: `${cluster}/${instance}` },
    ],
    risks: [],
    controller_options: [{ cluster, instance: "web-02", online: true, mode: "kubernetes" }],
  }
}

export async function inspectK8sRBAC(
  session: Session,
  params: { cluster: string; instance: string; controllerCluster?: string; controllerInstance?: string },
): Promise<K8sRBACInspectResponse> {
  if (session.demo) {
    return buildDemoK8sRBACInspect(params.cluster, params.instance)
  }
  const qs = new URLSearchParams({ cluster: params.cluster, instance: params.instance })
  if (params.controllerCluster) qs.set("controller_cluster", params.controllerCluster)
  if (params.controllerInstance) qs.set("controller_instance", params.controllerInstance)
  return rbacRequest<K8sRBACInspectResponse>(`inspect?${qs.toString()}`)
}

export async function planK8sRBAC(
  session: Session,
  body: {
    mode: "structured" | "natural_language"
    cluster: string
    instance: string
    controller_cluster?: string
    controller_instance?: string
    message?: string
    spec?: K8sRBACSpec
  },
): Promise<K8sRBACPlanResponse> {
  if (session.demo) {
    const before = buildDemoK8sRBACInspect(body.cluster, body.instance)
    const preset: K8sRBACPreset =
      body.spec?.preset ??
      (body.message?.includes("只读") ? "readonly" : body.message?.includes("管理") ? "namespace_admin" : "app_ops")
    const nextNs = body.spec?.namespaces?.length ? body.spec.namespaces : before.scope_summary.namespaces
    const rules = body.spec?.custom_rules?.length ? body.spec.custom_rules : buildDefaultRuleMatrix(preset)
    const spec: K8sRBACSpec = {
      preset,
      namespaces: nextNs,
      custom_rules: rules,
      allow_secrets: body.spec?.allow_secrets ?? false,
      allow_pod_exec: body.spec?.allow_pod_exec ?? false,
      allow_node_metrics: body.spec?.allow_node_metrics ?? true,
      prune_managed_bindings: body.spec?.prune_managed_bindings ?? true,
    }
    const prevSet = new Set(before.scope_summary.namespaces)
    const nextSet = new Set(nextNs)
    const manifestYaml = nextNs
      .map(
        (ns) =>
          `apiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata:\n  name: doops-managed-${body.instance}-${ns}\n  namespace: ${ns}\n  labels:\n    app.kubernetes.io/managed-by: doops-gateway\nsubjects:\n  - kind: ServiceAccount\n    name: doops-agent\n    namespace: doops-system\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: Role\n  name: doops-managed-${body.instance}-role`,
      )
      .join("\n---\n")
    return {
      ok: true,
      intent: "mutate",
      planner: body.mode === "natural_language" ? "llm" : "structured",
      model: body.mode === "natural_language" ? "demo/ops-llm-72b" : undefined,
      explanation: `已按最小权限原则为 ${body.cluster}/${body.instance} 生成命名空间级 RBAC 预演清单（预设：${preset}，覆盖命名空间：${nextNs.join(", ")}）。`,
      target: before.target,
      controller: before.controller!,
      identity: before.identity,
      spec,
      diff: {
        added_namespaces: nextNs.filter((n) => !prevSet.has(n)),
        removed_namespaces: before.scope_summary.namespaces.filter((n) => !nextSet.has(n)),
        kept_namespaces: nextNs.filter((n) => prevSet.has(n)),
        rule_matrix: rules,
        managed_objects: nextNs.map((ns) => `RoleBinding/${ns}/doops-managed-${body.instance}-${ns}`),
        bindings_to_remove: [],
        broad_legacy_bindings: [],
        affected_users: ["ops-zhang"],
      },
      manifest_yaml: manifestYaml,
      plan_digest: `sha256:demo-rbac-${body.cluster}-${body.instance}-${nextNs.join("-")}-${preset}`,
      dry_run_ok: true,
      dry_run_output: nextNs.map((ns) => `rolebinding.rbac.authorization.k8s.io/doops-managed-${body.instance}-${ns} configured (server dry run)`).join("\n"),
      inspect_before: before,
    }
  }
  return rbacRequest<K8sRBACPlanResponse>("plan", {
    method: "POST",
    body: JSON.stringify(body),
  })
}

export async function applyK8sRBAC(
  session: Session,
  body: {
    cluster: string
    instance: string
    controller_cluster: string
    controller_instance: string
    spec: K8sRBACSpec
    plan_digest: string
    confirm: boolean
  },
): Promise<K8sRBACApplyResponse> {
  if (session.demo) {
    demoRbacSpecs.set(`${body.cluster}/${body.instance}`, body.spec)
    const refreshed = buildDemoK8sRBACInspect(body.cluster, body.instance)
    const ns = refreshed.scope_summary.namespaces[0] || "apps"
    return {
      ok: true,
      applied: true,
      verified: true,
      apply_output: refreshed.scope_summary.namespaces
        .map((n) => `role.rbac.authorization.k8s.io/doops-managed-${body.instance}-role configured in ${n}\nrolebinding.rbac.authorization.k8s.io/doops-managed-${body.instance}-${n} configured`)
        .join("\n"),
      verification: [
        {
          namespace: ns,
          resource: "deployments",
          verb: "patch",
          expected: refreshed.scope_summary.can_write_workloads,
          actual: refreshed.scope_summary.can_write_workloads,
          passed: true,
        },
        {
          namespace: ns,
          resource: "secrets",
          verb: "get",
          expected: refreshed.scope_summary.can_read_secrets,
          actual: refreshed.scope_summary.can_read_secrets,
          passed: true,
        },
      ],
      refreshed_inspect: refreshed,
    }
  }
  return rbacRequest<K8sRBACApplyResponse>("apply", {
    method: "POST",
    body: JSON.stringify(body),
  })
}
