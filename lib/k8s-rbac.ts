import type { Session } from "./client.ts"
import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "./network-error.ts"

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
  const gw = input.gatewayUrl.trim() || "wss://doops.example.com/v1/agent/connect"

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

export async function inspectK8sRBAC(
  session: Session,
  params: { cluster: string; instance: string; controllerCluster?: string; controllerInstance?: string },
): Promise<K8sRBACInspectResponse> {
  if (session.demo) {
    return {
      target: { cluster: params.cluster, instance: params.instance, online: true, mode: "kubernetes" },
      controller: { cluster: params.cluster, instance: "admin", self: params.instance === "admin", can_manage_rbac: true },
      identity: { service_account: "doops-agent", namespace: params.instance, pod_name: "doops-agent-demo-0" },
      scope_summary: {
        level: params.instance === "admin" ? "cluster_admin" : "namespace_scoped",
        is_cluster_admin: params.instance === "admin",
        namespaces: [params.instance],
        can_read_secrets: true,
        can_exec_pods: true,
        can_write_workloads: true,
        can_manage_rbac: params.instance === "admin",
        can_read_nodes: true,
      },
      cluster_role_bindings: params.instance === "admin"
        ? [{ kind: "ClusterRoleBinding", name: "doops-agent-admin-cluster-admin", role_kind: "ClusterRole", role_name: "cluster-admin", managed_by_doops: false }]
        : [],
      role_bindings: params.instance === "admin"
        ? []
        : [{ kind: "RoleBinding", namespace: params.instance, name: `${params.instance}-doops-agent-edit`, role_kind: "ClusterRole", role_name: "edit", managed_by_doops: false }],
      available_namespaces: ["default", "doops", params.instance, `${params.instance}-test`],
      authorized_users: [{ user_id: "demo-u1", username: "ops-demo", is_admin: false, grant_scope: `${params.cluster}/${params.instance}` }],
      risks: [],
      controller_options: [{ cluster: params.cluster, instance: "admin", online: true, mode: "kubernetes" }],
    }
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
    throw new Error("演示模式不执行 K8s RBAC 预演与变更，请连接真实 Gateway 后操作")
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
    throw new Error("演示模式不执行 K8s RBAC 写入，请连接真实 Gateway 后操作")
  }
  return rbacRequest<K8sRBACApplyResponse>("apply", {
    method: "POST",
    body: JSON.stringify(body),
  })
}
