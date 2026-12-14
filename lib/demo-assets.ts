"use client"

import type { AssetEndpoint } from "./assets"

const now = () => Date.now()
const isoAgo = (minutes: number) => new Date(now() - minutes * 60_000).toISOString()

type DemoMachine = {
  asset_id: string
  name: string
  kind: "physical" | "vm"
  address: string
  cpu_count: number
  memory_gib: number
  disk_gib: number
  host_asset_id?: string
  cluster?: string
  instance?: string
  created_at?: string
  last_seen?: string
  last_sample_ms?: number
  tags: string[]
  revision: number
  login_accounts: { username: string; credential_id: string }[]
}

const demoMachines: DemoMachine[] = [
  {
    asset_id: "phy-host-01",
    name: "核心虚拟化宿主机 A01",
    kind: "physical",
    address: "10.0.0.10",
    cpu_count: 64,
    memory_gib: 256,
    disk_gib: 4000,
    cluster: "prod-cn",
    instance: "web-01",
    last_seen: isoAgo(1),
    last_sample_ms: now() - 45_000,
    tags: ["env=prod", "rack=A01", "role=hypervisor"],
    revision: 3,
    login_accounts: [{ username: "ops", credential_id: "cred_ssh_ops01" }],
  },
  {
    asset_id: "phy-gpu-01",
    name: "科研算力 GPU 物理机 G01",
    kind: "physical",
    address: "10.0.0.20",
    cpu_count: 64,
    memory_gib: 512,
    disk_gib: 8000,
    cluster: "prod-cn",
    instance: "web-02",
    last_seen: isoAgo(1),
    last_sample_ms: now() - 35_000,
    tags: ["env=prod", "rack=G01", "gpu=a100", "dept=research"],
    revision: 2,
    login_accounts: [{ username: "ops", credential_id: "cred_ssh_gpu01" }],
  },
  {
    asset_id: "vm-web-01",
    name: "教务门户节点 01",
    kind: "vm",
    address: "10.0.1.11",
    cpu_count: 8,
    memory_gib: 16,
    disk_gib: 100,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 25_000,
    tags: ["env=prod", "dept=edu", "role=web"],
    revision: 4,
    login_accounts: [],
  },
  {
    asset_id: "vm-web-02",
    name: "核心应用与容器节点 02",
    kind: "vm",
    address: "10.0.1.12",
    cpu_count: 16,
    memory_gib: 32,
    disk_gib: 200,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-02",
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 30_000,
    tags: ["env=prod", "dept=edu", "role=k8s-node"],
    revision: 5,
    login_accounts: [],
  },
  {
    asset_id: "vm-db-01",
    name: "数据库主节点 01",
    kind: "vm",
    address: "10.0.2.21",
    cpu_count: 16,
    memory_gib: 64,
    disk_gib: 1000,
    host_asset_id: "phy-host-01",
    cluster: "staging",
    instance: "db-01",
    last_seen: isoAgo(1),
    last_sample_ms: now() - 40_000,
    tags: ["env=staging", "dept=finance", "role=db"],
    revision: 3,
    login_accounts: [],
  },
  {
    asset_id: "ssh-legacy-01",
    name: "教务老旧业务机 (SSH)",
    kind: "vm",
    address: "10.0.3.41",
    cpu_count: 4,
    memory_gib: 8,
    disk_gib: 100,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    last_seen: isoAgo(2),
    last_sample_ms: now() - 90_000,
    tags: ["env=prod", "dept=edu", "via=ssh"],
    revision: 2,
    login_accounts: [{ username: "monitor", credential_id: "cred_ssh_legacy" }],
  },
  {
    asset_id: "ssh-archive-02",
    name: "财务归档服务器 (SSH)",
    kind: "vm",
    address: "10.0.3.42",
    cpu_count: 8,
    memory_gib: 16,
    disk_gib: 500,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    last_seen: isoAgo(2),
    last_sample_ms: now() - 110_000,
    tags: ["env=prod", "dept=finance", "via=ssh"],
    revision: 1,
    login_accounts: [{ username: "monitor", credential_id: "cred_ssh_archive" }],
  },
  {
    asset_id: "vm-music-01",
    name: "智慧琴房与音视频节点 01",
    kind: "vm",
    address: "10.0.1.18",
    cpu_count: 16,
    memory_gib: 32,
    disk_gib: 500,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 20_000,
    tags: ["env=prod", "dept=music", "role=media"],
    revision: 2,
    login_accounts: [],
  },
]

const demoClusters = [
  {
    asset_id: "k8s-prod-cn",
    name: "核心业务生产集群",
    cluster: "prod-cn",
    instance: "web-02",
    verified_at: isoAgo(12),
    namespaces: [
      { name: "apps", verified_at: isoAgo(12), scope: "list_namespaces" as const },
      { name: "auth", verified_at: isoAgo(12), scope: "list_namespaces" as const },
      { name: "batch", verified_at: isoAgo(12), scope: "list_namespaces" as const },
      { name: "monitoring", verified_at: isoAgo(12), scope: "list_namespaces" as const },
    ],
  },
  {
    asset_id: "k8s-staging",
    name: "预发验证集群",
    cluster: "staging",
    instance: "db-01",
    verified_at: isoAgo(25),
    namespaces: [
      { name: "staging-apps", verified_at: isoAgo(25), scope: "list_namespaces" as const },
      { name: "data-ops", verified_at: isoAgo(25), scope: "list_namespaces" as const },
    ],
  },
]

const demoClusterProfiles = [
  { id: "k8s-prod-cn", name: "核心业务生产集群", environment: "生产", contact: "张敏 (平台运维组)", revision: 2 },
  { id: "k8s-staging", name: "预发验证集群", environment: "预发", contact: "李强 (测试保障组)", revision: 1 },
]

const demoNodeLinks = [
  { asset_id: "k8s-prod-cn", cluster: "prod-cn", instance: "web-02", node_name: "node-web-02", machine_id: "vm-web-02", source: "manual" as const },
  { asset_id: "k8s-prod-cn", cluster: "prod-cn", instance: "web-02", node_name: "node-gpu-01", machine_id: "phy-gpu-01", source: "manual" as const },
  { asset_id: "k8s-staging", cluster: "staging", instance: "db-01", node_name: "stg-node-01", machine_id: "vm-db-01", source: "manual" as const },
]

type DemoWebsite = {
  name: string
  environment?: string
  scheme: "https" | "http"
  domain: string
  path: string
  cluster?: string
  instance?: string
}

type DemoSystem = {
  asset_id: string
  name: string
  owner: string
  active: boolean
  revision: number
  deployments: { cluster: string; instance: string; namespace: string; application: string; database: string; verified_at: string }[]
  websites: DemoWebsite[]
}

const demoSystems: DemoSystem[] = [
  {
    asset_id: "sys-edu-portal",
    name: "全校教务管理系统",
    owner: "张敏",
    active: true,
    revision: 3,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "apps", application: "edu-portal", database: "pg-main-01", verified_at: isoAgo(20) },
      { cluster: "prod-cn", instance: "web-01", namespace: "apps", application: "nginx-gateway", database: "", verified_at: isoAgo(20) },
    ],
    websites: [
      { name: "教务门户官网", environment: "生产", scheme: "https", domain: "portal.edu.example", path: "/", cluster: "prod-cn", instance: "web-01" },
      { name: "统一数据开放网关", environment: "生产", scheme: "https", domain: "api.edu.example", path: "/healthz", cluster: "prod-cn", instance: "web-01" },
    ],
  },
  {
    asset_id: "sys-sso-auth",
    name: "统一身份认证平台 (SSO)",
    owner: "李强",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "auth", application: "sso-gateway", database: "pg-main-01", verified_at: isoAgo(45) },
    ],
    websites: [
      { name: "统一身份认证入口", environment: "生产", scheme: "https", domain: "auth.edu.example", path: "/login", cluster: "prod-cn", instance: "web-02" },
    ],
  },
  {
    asset_id: "sys-music-room",
    name: "智慧琴房与音视频平台",
    owner: "陈晨",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-01", namespace: "apps", application: "music-room-media", database: "mysql-edu-01", verified_at: isoAgo(18) },
    ],
    websites: [],
  },
  {
    asset_id: "sys-ai-compute",
    name: "科研算力与 AI 作曲平台",
    owner: "王磊",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "batch", application: "gpu-trainer", database: "pg-main-01", verified_at: isoAgo(15) },
    ],
    websites: [],
  },
  {
    asset_id: "sys-fin-reimburse",
    name: "财务网上报销系统",
    owner: "赵雪",
    active: true,
    revision: 1,
    deployments: [
      { cluster: "staging", instance: "db-01", namespace: "staging-apps", application: "fin-api", database: "pg-fin-01", verified_at: isoAgo(60) },
    ],
    websites: [
      { name: "财务报销内网入口", environment: "预发", scheme: "https", domain: "fin-stg.edu.example", path: "/" },
    ],
  },
]

const demoCatalogRows = [
  {
    id: "db-pg-main",
    kind: "database" as const,
    name: "PostgreSQL 核心主库",
    environment: "生产",
    cluster: "staging",
    instance: "db-01",
    details: { engine: "PostgreSQL", host: "10.0.2.21", port: "5432", database: "campus_core" },
    revision: 2,
  },
  {
    id: "db-mysql-edu",
    kind: "database" as const,
    name: "MySQL 教务选课库",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: { engine: "MySQL", host: "10.0.2.25", port: "3306", database: "edu_courses" },
    revision: 1,
  },
  {
    id: "db-pg-fin",
    kind: "database" as const,
    name: "PostgreSQL 财务报销库",
    environment: "预发",
    cluster: "staging",
    instance: "db-01",
    details: { engine: "PostgreSQL", host: "10.0.2.21", port: "5432", database: "finance_stg" },
    revision: 1,
  },
  {
    id: "img-doops-app",
    kind: "image" as const,
    name: "教务核心服务镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.edu.example", repository: "apps/edu-portal", version: "2.4.1" },
    revision: 2,
  },
  {
    id: "img-sso-gateway",
    kind: "image" as const,
    name: "统一认证网关镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.edu.example", repository: "auth/sso-gateway", version: "1.9.0" },
    revision: 1,
  },
  {
    id: "img-gpu-trainer",
    kind: "image" as const,
    name: "科研算力调度镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.edu.example", repository: "ai/gpu-trainer", version: "3.1.0" },
    revision: 1,
  },
  {
    id: "repo-edu-portal",
    kind: "repository" as const,
    name: "教务门户源码仓库",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      provider: "CNB",
      url: "https://cnb.cool/edu/edu-portal",
      default_branch: "main",
      credential_ref: "git-cnb-edu",
    },
    revision: 1,
  },
  {
    id: "repo-doops-ops",
    kind: "repository" as const,
    name: "集群运维编排仓库",
    environment: "共享",
    cluster: "prod-cn",
    instance: "web-02",
    details: {
      provider: "GitHub",
      url: "https://github.com/edu-ops/cluster-manifests",
      default_branch: "main",
      credential_ref: "",
    },
    revision: 1,
  },
] as {
  id: string
  kind: string
  name: string
  environment: string
  cluster: string
  instance: string
  details: Record<string, string>
  revision: number
}[]

function buildDemoTopology() {
  const verified = isoAgo(15)
  const nodes = [
    { id: "sys:sys-edu-portal", kind: "system", ref: "sys-edu-portal", name: "全校教务管理系统" },
    { id: "sys:sys-sso-auth", kind: "system", ref: "sys-sso-auth", name: "统一身份认证平台 (SSO)" },
    { id: "sys:sys-music-room", kind: "system", ref: "sys-music-room", name: "智慧琴房与音视频平台" },
    { id: "sys:sys-ai-compute", kind: "system", ref: "sys-ai-compute", name: "科研算力与 AI 作曲平台" },
    { id: "sys:sys-fin-reimburse", kind: "system", ref: "sys-fin-reimburse", name: "财务网上报销系统" },
    { id: "app:edu-portal", kind: "application", ref: "edu-portal", name: "edu-portal", namespace: "apps" },
    { id: "app:sso-gateway", kind: "application", ref: "sso-gateway", name: "sso-gateway", namespace: "auth" },
    { id: "app:music-room-media", kind: "application", ref: "music-room-media", name: "music-room-media", namespace: "apps" },
    { id: "app:gpu-trainer", kind: "application", ref: "gpu-trainer", name: "gpu-trainer", namespace: "batch" },
    { id: "app:fin-api", kind: "application", ref: "fin-api", name: "fin-api", namespace: "staging-apps" },
    { id: "db:pg-main-01", kind: "database", ref: "pg-main-01", name: "PostgreSQL 核心主库" },
    { id: "db:mysql-edu-01", kind: "database", ref: "mysql-edu-01", name: "MySQL 教务选课库" },
    { id: "wl:edu-portal", kind: "workload", ref: "Deployment/edu-portal", name: "Deployment/edu-portal", namespace: "apps" },
    { id: "wl:gpu-trainer", kind: "workload", ref: "StatefulSet/gpu-trainer", name: "StatefulSet/gpu-trainer", namespace: "batch" },
    { id: "pod:edu-portal-7c9d", kind: "pod", ref: "edu-portal-7c9d8f-2kp1x", name: "edu-portal-7c9d8f-2kp1x", namespace: "apps" },
    { id: "pod:gpu-trainer-0", kind: "pod", ref: "gpu-trainer-0", name: "gpu-trainer-0", namespace: "batch" },
    { id: "node:node-web-02", kind: "node", ref: "node-web-02", name: "node-web-02" },
    { id: "node:node-gpu-01", kind: "node", ref: "node-gpu-01", name: "node-gpu-01" },
    { id: "mach:vm-web-02", kind: "machine", ref: "vm-web-02", name: "核心应用与容器节点 02" },
    { id: "mach:vm-music-01", kind: "machine", ref: "vm-music-01", name: "智慧琴房与音视频节点 01" },
    { id: "mach:phy-host-01", kind: "machine", ref: "phy-host-01", name: "核心虚拟化宿主机 A01" },
    { id: "mach:phy-gpu-01", kind: "machine", ref: "phy-gpu-01", name: "科研算力 GPU 物理机 G01" },
    { id: "cluster:k8s-prod-cn", kind: "cluster", ref: "k8s-prod-cn", name: "核心业务生产集群" },
  ]
  const edges = [
    // Business layer
    { from: "sys:sys-edu-portal", to: "app:edu-portal", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "sys:sys-sso-auth", to: "app:sso-gateway", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "auth", verified_at: verified }] },
    { from: "sys:sys-music-room", to: "app:music-room-media", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-01", namespace: "apps", verified_at: verified }] },
    { from: "sys:sys-ai-compute", to: "app:gpu-trainer", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "sys:sys-fin-reimburse", to: "app:fin-api", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "staging", instance: "db-01", namespace: "staging-apps", verified_at: verified }] },
    { from: "app:edu-portal", to: "db:pg-main-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "app:sso-gateway", to: "db:pg-main-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "auth", verified_at: verified }] },
    { from: "app:music-room-media", to: "db:mysql-edu-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-01", namespace: "apps", verified_at: verified }] },
    // Deployment layer
    { from: "app:edu-portal", to: "wl:edu-portal", kind: "bound_workload", layer: "deployment", evidence: [{ record: "runtime_binding", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "app:gpu-trainer", to: "wl:gpu-trainer", kind: "bound_workload", layer: "deployment", evidence: [{ record: "runtime_binding", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "wl:edu-portal", to: "pod:edu-portal-7c9d", kind: "controls", layer: "deployment", evidence: [{ record: "controller_uid", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "wl:gpu-trainer", to: "pod:gpu-trainer-0", kind: "controls", layer: "deployment", evidence: [{ record: "controller_uid", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "pod:edu-portal-7c9d", to: "node:node-web-02", kind: "scheduled_on", layer: "deployment", evidence: [{ record: "pod_node_name", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "pod:gpu-trainer-0", to: "node:node-gpu-01", kind: "scheduled_on", layer: "deployment", evidence: [{ record: "pod_node_name", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "node:node-web-02", to: "cluster:k8s-prod-cn", kind: "member_of", layer: "deployment", evidence: [{ record: "cluster_inventory_sources", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "node:node-gpu-01", to: "cluster:k8s-prod-cn", kind: "member_of", layer: "deployment", evidence: [{ record: "cluster_inventory_sources", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    // Physical layer
    { from: "node:node-web-02", to: "mach:vm-web-02", kind: "maps_to", layer: "physical", evidence: [{ record: "inventory_node_links", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "node:node-gpu-01", to: "mach:phy-gpu-01", kind: "maps_to", layer: "physical", evidence: [{ record: "inventory_node_links", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "mach:vm-web-02", to: "mach:phy-host-01", kind: "hosted_on", layer: "physical", evidence: [{ record: "inventory_machines.host_asset_id", verified_at: verified }] },
    { from: "mach:vm-music-01", to: "mach:phy-host-01", kind: "hosted_on", layer: "physical", evidence: [{ record: "inventory_machines.host_asset_id", verified_at: verified }] },
  ]
  const runtime = [
    {
      cluster_id: "k8s-prod-cn",
      cluster: "prod-cn",
      instance: "web-02",
      namespace: "apps",
      status: "ok",
      revision: "rev-20261122-01",
      observed_at: verified,
      applications: ["edu-portal"],
      workloads: [{ uid: "uid-wl-edu-portal", kind: "Deployment", name: "edu-portal" }],
      bindings: [{ application: "edu-portal", uid: "uid-wl-edu-portal", at: verified }],
    },
  ]
  return { nodes, edges, runtime, can_bind: true }
}

function buildDemoCoverage(query?: URLSearchParams) {
  const baselineId = query?.get("baseline_id") || "BL-2026-Q4"
  const kindFilter = query?.get("kind") || "all"
  const statusFilter = query?.get("status") || "all"
  const isLive = baselineId === "live"
  const frozenAt = isoAgo(180)
  const verifiedAt = isoAgo(20)

  const allRows = [
    ...demoMachines.map((m) => ({
      asset_id: m.asset_id,
      name: m.name,
      kind: "machines" as const,
      covered: true,
      evidence: [{
        type: m.kind === "physical" ? ("hosts_vm" as const) : ("host" as const),
        reference: m.host_asset_id || m.address,
        source: { cluster: m.cluster || "prod-cn", instance: m.instance || "web-01" },
        verified: true,
        verified_at: verifiedAt,
        revision: m.revision,
      }],
    })),
    ...demoSystems.map((s) => ({
      asset_id: s.asset_id,
      name: s.name,
      kind: "systems" as const,
      covered: true,
      evidence: s.deployments.map((d) => ({
        type: "deployment" as const,
        reference: `${d.namespace}/${d.application}`,
        source: { cluster: d.cluster, instance: d.instance },
        verified: true,
        verified_at: d.verified_at,
      })),
    })),
  ]

  const rows = allRows.filter((row) => {
    if (kindFilter !== "all" && row.kind !== kindFilter) return false
    if (statusFilter === "covered" && !row.covered) return false
    if (statusFilter === "gap" && row.covered) return false
    return true
  })

  return {
    scope: "platform" as const,
    state: isLive ? ("live" as const) : ("frozen" as const),
    baselines: [{ id: "BL-2026-Q4", frozen_at: frozenAt }],
    baseline: isLive ? null : { id: "BL-2026-Q4", frozen_at: frozenAt },
    document_ref: "ZYCM-ASSET-INV-2026-Q4",
    register_revision: 4,
    accepted: isLive ? null : true,
    metrics: {
      machines: { total: demoMachines.length, covered: demoMachines.length, shortfall: 0, percent: 100, passed: true },
      systems: { total: demoSystems.length, covered: demoSystems.length, shortfall: 0, percent: 100, passed: true },
    },
    machine_lifecycle: demoMachines.map((m) => ({
      asset_id: m.asset_id,
      name: m.name,
      active: true,
      revision: m.revision,
    })),
    rows,
  }
}

function buildDemoDiagnostics(query?: URLSearchParams) {
  const ts = now()
  const assetId = query?.get("asset_id") || "vm-web-01"
  const m = demoMachines.find((x) => x.asset_id === assetId) || demoMachines[2]
  const memTotal = m.memory_gib * 1073741824
  const memUsed = Math.round(memTotal * 0.42)
  return {
    from_ms: ts - 3600_000,
    to_ms: ts,
    evidence_mode: "tunnel" as const,
    generation: 4,
    sample: {
      at_ms: ts - 25_000,
      cpu_total_ticks: 48_200_000,
      cpu_idle_ticks: 36_400_000,
      memory_total_bytes: memTotal,
      memory_used_bytes: memUsed,
      source: "agent_tunnel",
      os: m.asset_id.startsWith("ssh-") ? "Rocky Linux" : "Ubuntu",
      version: m.asset_id.startsWith("ssh-") ? "9.4" : "24.04 LTS",
      kernel: "Linux 6.8.0-49-generic",
      boot_id: `boot-${m.asset_id}-01`,
      boot_at: ts - 10 * 86_400_000,
      oom_kills: 0,
      exited: 0,
      processes: [
        { pid: 1124, start_ticks: 420, name: "doops-agent", rss_bytes: 94 * 1048576 },
        { pid: 1842, start_ticks: 680, name: "nginx", rss_bytes: 218 * 1048576, deployment: { system_id: "sys-edu-portal", namespace: "apps", application: "edu-portal" } },
        { pid: 2109, start_ticks: 710, name: "java (edu-portal)", rss_bytes: 1840 * 1048576, deployment: { system_id: "sys-edu-portal", namespace: "apps", application: "edu-portal" } },
      ],
    },
    comparison: {
      status: "ok",
      cpu_percent: m.asset_id === "phy-gpu-01" ? 58.4 : 23.6,
      previous: {
        at_ms: ts - 85_000,
        cpu_total_ticks: 48_140_000,
        cpu_idle_ticks: 36_354_000,
        memory_total_bytes: memTotal,
        memory_used_bytes: Math.round(memUsed * 0.98),
      },
    },
    application: {
      system_id: "sys-edu-portal",
      system_name: "全校教务门户系统",
      namespace: "apps",
      application: "edu-portal",
      verified_at: isoAgo(15),
      databases: ["pg-main-01"],
      series: [
        { metric: "requests", device: "", at_ms: ts - 25_000, status: "ok", unit: "req/s", value: 186.4 },
        { metric: "response_time_ms", device: "", at_ms: ts - 25_000, status: "ok", unit: "ms", value: 42.6 },
      ],
    },
  }
}

export async function demoAssetRequest(kind: AssetEndpoint, body?: Record<string, unknown>, query?: URLSearchParams): Promise<unknown> {
  await new Promise((r) => setTimeout(r, 60))
  switch (kind) {
    case "machines": {
      const b = body as Record<string, unknown> | undefined
      if (b?.action === "create" && b.machine && typeof b.machine === "object") {
        const m = b.machine as Partial<DemoMachine>
        const created: DemoMachine = {
          asset_id: String(m.asset_id || `vm-demo-${Date.now()}`),
          name: String(m.name || "新建演示主机"),
          kind: m.kind === "physical" ? "physical" : "vm",
          address: String(m.address || "10.0.9.99"),
          cpu_count: Number(m.cpu_count || 8),
          memory_gib: Number(m.memory_gib || 16),
          disk_gib: Number(m.disk_gib || 100),
          cluster: m.cluster ? String(m.cluster) : undefined,
          instance: m.instance ? String(m.instance) : undefined,
          created_at: m.created_at ? String(m.created_at) : new Date().toISOString(),
          tags: Array.isArray(m.tags) ? m.tags.map(String) : ["env=demo"],
          revision: 1,
          login_accounts: [],
        }
        demoMachines.push(created)
        return { machine: created }
      }
      if (b?.action === "update" && b.machine && typeof b.machine === "object") {
        const m = b.machine as Partial<DemoMachine>
        const idx = demoMachines.findIndex((x) => x.asset_id === m.asset_id)
        if (idx >= 0) {
          demoMachines[idx] = {
            ...demoMachines[idx],
            ...m,
            created_at: m.created_at ? String(m.created_at) : demoMachines[idx].created_at,
            revision: demoMachines[idx].revision + 1,
          }
          return { machine: demoMachines[idx] }
        }
      }
      return { machines: demoMachines.map((m) => ({ ...m, created_at: m.created_at || "2025-10-20T00:00:00Z", tags: [...m.tags] })) }
    }
    case "clusters":
      return { clusters: demoClusters }
    case "cluster-profiles":
      return { profiles: demoClusterProfiles }
    case "node-links":
      return { links: demoNodeLinks }
    case "systems": {
      const b = body as Record<string, unknown> | undefined
      const isUserRole =
        typeof window !== "undefined" &&
        new URLSearchParams(window.location.search).get("role") === "user"
      if (b?.action) {
        if (isUserRole) {
          throw new Error("仅平台管理员可编辑或删除业务系统")
        }
        if (b.action === "delete") {
          const assetId = String(b.asset_id || "")
          const idx = demoSystems.findIndex((s) => s.asset_id === assetId)
          if (idx < 0) throw new Error("未找到对应业务系统")
          demoSystems.splice(idx, 1)
          return { asset_id: assetId, deleted: true }
        }
        const sysInput = (b.system ?? {}) as Partial<DemoSystem>
        const nextWebsites: DemoWebsite[] = Array.isArray(sysInput.websites)
          ? sysInput.websites.map((w) => ({
              name: String(w.name || ""),
              environment: w.environment ? String(w.environment) : "",
              scheme: w.scheme === "http" ? "http" : "https",
              domain: String(w.domain || ""),
              path: String(w.path || "/"),
              cluster: w.cluster ? String(w.cluster) : "",
              instance: w.instance ? String(w.instance) : "",
            }))
          : []
        const nextDeployments = Array.isArray(sysInput.deployments)
          ? sysInput.deployments.map((d) => ({
              cluster: String(d.cluster || ""),
              instance: String(d.instance || ""),
              namespace: String(d.namespace || ""),
              application: String(d.application || ""),
              database: String(d.database || ""),
              verified_at: isoAgo(0),
            }))
          : []
        if (b.action === "create") {
          const created: DemoSystem = {
            asset_id: String(sysInput.asset_id || `sys-demo-${Date.now()}`),
            name: String(sysInput.name || "新建业务系统"),
            owner: String(sysInput.owner || "演示负责人"),
            active: sysInput.active !== false,
            revision: 1,
            deployments: nextDeployments,
            websites: nextWebsites,
          }
          demoSystems.push(created)
          return { asset_id: created.asset_id, revision: created.revision }
        }
        if (b.action === "update") {
          const idx = demoSystems.findIndex((s) => s.asset_id === sysInput.asset_id)
          if (idx >= 0) {
            demoSystems[idx] = {
              ...demoSystems[idx],
              name: String(sysInput.name ?? demoSystems[idx].name),
              owner: String(sysInput.owner ?? demoSystems[idx].owner),
              active: sysInput.active ?? demoSystems[idx].active,
              deployments: nextDeployments,
              websites: nextWebsites,
              revision: demoSystems[idx].revision + 1,
            }
            return { asset_id: demoSystems[idx].asset_id, revision: demoSystems[idx].revision }
          }
        }
      }
      if (isUserRole) {
        const permitted = (cluster?: string, instance?: string) =>
          Boolean(cluster && instance && !(cluster === "staging" && instance === "db-01"))
        return {
          systems: demoSystems
            .map((s) => ({
              ...s,
              deployments: s.deployments.filter((d) => permitted(d.cluster, d.instance)),
              websites: s.websites.filter((w) => permitted(w.cluster, w.instance)),
            }))
            .filter((s) => s.deployments.length > 0 || s.websites.length > 0),
        }
      }
      return { systems: demoSystems }
    }
    case "dashboard":
      return {
        machines: demoMachines.length,
        systems: demoSystems.filter((s) => s.active).length,
        websites: demoSystems
          .filter((s) => s.active)
          .reduce((sum, s) => sum + s.websites.length, 0),
        clusters: demoClusters.map((c) => ({
          asset_id: c.asset_id,
          name: c.name,
          sources: 1,
          online: 1,
          namespaces: c.namespaces.length,
          machines: demoMachines.filter((m) => m.cluster === c.cluster && m.instance === c.instance).length,
          systems: demoSystems.filter((s) => s.active && s.deployments.some((d) => d.cluster === c.cluster && d.instance === c.instance)).length,
          verified_at: c.verified_at,
        })),
        unassigned: demoMachines.filter((m) => !m.cluster).map((m) => ({ asset_id: m.asset_id, name: m.name })),
      }
    case "topology":
      return buildDemoTopology()
    case "coverage":
      return buildDemoCoverage(query)
    case "machine-diagnostics":
      if (body && (body as Record<string, unknown>).action === "refresh") {
        return { at_ms: now(), new_sample: true }
      }
      return buildDemoDiagnostics(query)
    case "catalog": {
      const b = body as Record<string, unknown> | undefined
      const reqKind = String((b?.kind ?? query?.get("kind")) || "")
      if (reqKind === "website") {
        throw new Error("catalog_website_retired: 网站资产已并入业务系统，请前往业务系统管理")
      }
      if (b?.op === "create") {
        const created = {
          id: String(b.id || `cat-demo-${Date.now()}`),
          kind: String(b.kind || "database"),
          name: String(b.name || "新建资产"),
          environment: String(b.environment || ""),
          cluster: String(b.cluster || ""),
          instance: String(b.instance || ""),
          details: (b.details && typeof b.details === "object" ? { ...(b.details as Record<string, string>) } : {}),
          revision: 1,
        }
        demoCatalogRows.push(created)
        return { record: created }
      }
      if (b?.op === "update" && b.id) {
        const idx = demoCatalogRows.findIndex((r) => r.id === String(b.id))
        if (idx >= 0) {
          demoCatalogRows[idx] = {
            ...demoCatalogRows[idx],
            name: String(b.name ?? demoCatalogRows[idx].name),
            environment: String(b.environment ?? demoCatalogRows[idx].environment),
            cluster: String(b.cluster ?? demoCatalogRows[idx].cluster),
            instance: String(b.instance ?? demoCatalogRows[idx].instance),
            details:
              b.details && typeof b.details === "object"
                ? { ...(b.details as Record<string, string>) }
                : demoCatalogRows[idx].details,
            revision: demoCatalogRows[idx].revision + 1,
          }
          return { record: demoCatalogRows[idx] }
        }
      }
      if (b?.op === "delete" && b.id) {
        const idx = demoCatalogRows.findIndex((r) => r.id === String(b.id))
        if (idx >= 0) demoCatalogRows.splice(idx, 1)
        return { ok: true }
      }
      const k = query?.get("kind") || ""
      return { records: demoCatalogRows.filter((r) => !k || r.kind === k).map((r) => ({ ...r, details: { ...r.details } })) }
    }
    case "workspace": {
      const view = query?.get("view") || ""
      if (view === "directory" || view === "targets") {
        return {
          targets: [
            { cluster: "prod-cn", instance: "web-01" },
            { cluster: "prod-cn", instance: "web-02" },
            { cluster: "staging", instance: "db-01" },
          ],
        }
      }
      const cluster = query?.get("cluster") || ""
      const instance = query?.get("instance") || ""
      const rows = [
        ...demoMachines
          .filter((m) => (!cluster || m.cluster === cluster) && (!instance || m.instance === instance))
          .map((m) => ({ kind: "machine" as const, asset_id: m.asset_id, name: m.name, address: m.address, linked: true, assigned: true })),
        ...demoClusters
          .filter((c) => (!cluster || c.cluster === cluster) && (!instance || c.instance === instance))
          .map((c) => ({ kind: "cluster" as const, asset_id: c.asset_id, name: c.name, address: `${c.cluster}/${c.instance}`, linked: true, assigned: true })),
        ...demoSystems
          .filter((s) => s.deployments.some((d) => (!cluster || d.cluster === cluster) && (!instance || d.instance === instance)))
          .map((s) => ({ kind: "system" as const, asset_id: s.asset_id, name: s.name, address: s.owner, linked: true, assigned: true })),
      ]
      return { assets: rows }
    }
    case "images": {
      const b = body as Record<string, unknown> | undefined
      const demoImageRepos = [
        {
          id: "imgp_demo_edu",
          cluster: "prod-cn",
          instance: "web-02",
          registry_id: "imgr_demo_harbor",
          registry: "harbor.edu.example",
          project: "apps",
          repository: "apps/edu-portal",
          image_name: "edu-portal",
          project_public: true,
          source_kind: "harbor",
          latest_tag: "2.4.1",
          latest_digest: "sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
          latest_pushed_at: isoAgo(120),
          tag_count: 3,
          artifact_count: 3,
          pull_count: 428,
          total_size_bytes: 184 * 1024 * 1024,
          running_count: 1,
          vuln_critical: 0,
          vuln_high: 1,
          vuln_medium: 4,
          vuln_low: 9,
          vuln_status: "scanned",
          tags: [
            { name: "2.4.1", digest: "sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01", size_bytes: 64 * 1024 * 1024, pushed_at: isoAgo(120), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 1, vuln_medium: 4, vuln_low: 9, scan_status: "scanned" },
            { name: "2.4.0", digest: "sha256:77b2d190f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab02", size_bytes: 62 * 1024 * 1024, pushed_at: isoAgo(1440), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 2, vuln_medium: 5, vuln_low: 11, scan_status: "scanned" },
            { name: "2.3.9", digest: "sha256:66c3e290f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab03", size_bytes: 58 * 1024 * 1024, pushed_at: isoAgo(4320), arch: "amd64", os: "linux", vuln_critical: 1, vuln_high: 4, vuln_medium: 7, vuln_low: 14, scan_status: "scanned" },
          ],
          workloads: [{ namespace: "apps", kind: "Deployment", name: "edu-portal", tag: "2.4.1" }],
          first_seen_at: isoAgo(10080),
          last_seen_at: isoAgo(15),
          stale: false,
          updated_at: isoAgo(15),
        },
        {
          id: "imgp_demo_sso",
          cluster: "prod-cn",
          instance: "web-02",
          registry_id: "imgr_demo_harbor",
          registry: "harbor.edu.example",
          project: "auth",
          repository: "auth/sso-gateway",
          image_name: "sso-gateway",
          project_public: false,
          source_kind: "harbor",
          latest_tag: "1.9.0",
          latest_digest: "sha256:99d4f390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab04",
          latest_pushed_at: isoAgo(360),
          tag_count: 2,
          artifact_count: 2,
          pull_count: 312,
          total_size_bytes: 96 * 1024 * 1024,
          running_count: 1,
          vuln_critical: 0,
          vuln_high: 0,
          vuln_medium: 2,
          vuln_low: 5,
          vuln_status: "scanned",
          tags: [
            { name: "1.9.0", digest: "sha256:99d4f390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab04", size_bytes: 49 * 1024 * 1024, pushed_at: isoAgo(360), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 0, vuln_medium: 2, vuln_low: 5, scan_status: "scanned" },
            { name: "1.8.8", digest: "sha256:55e5a490f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab05", size_bytes: 47 * 1024 * 1024, pushed_at: isoAgo(2880), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 0, vuln_medium: 3, vuln_low: 6, scan_status: "scanned" },
          ],
          workloads: [{ namespace: "auth", kind: "Deployment", name: "sso-gateway", tag: "1.8.8" }],
          first_seen_at: isoAgo(10080),
          last_seen_at: isoAgo(15),
          stale: false,
          updated_at: isoAgo(15),
        },
      ]
      const repoId = query?.get("repo_id")
      if (repoId) {
        const found = demoImageRepos.find((r) => r.id === repoId) ?? demoImageRepos[0]
        return { repository: found }
      }
      if (b?.action === "scan") {
        return {
          run: { id: "run_demo_img", status: "pass", summary: "演示模式：同步 1 个 Harbor 源、2 个镜像仓库" },
          synced_registries: 1,
          synced_repositories: 2,
        }
      }
      if (b?.action) return { ok: true }
      return {
        registries: [
          {
            id: "imgr_demo_harbor",
            cluster: "prod-cn",
            instance: "web-02",
            registry: "harbor.edu.example",
            name: "集群 Harbor (harbor.edu.example)",
            endpoint_url: "http://harbor-core.harbor-system.svc",
            provider: "harbor",
            harbor_version: "v2.11.1",
            credential_name: "registry-production",
            tls_insecure: true,
            auto_discovered: true,
            enabled: true,
            scan_status: "ok",
            last_scanned_at: isoAgo(15),
            last_scan_run_id: "run_demo_img",
            last_scan_error: "",
            project_count: 2,
            repository_count: 2,
            tag_count: 5,
            created_by: "system",
            created_at: isoAgo(10080),
            updated_at: isoAgo(15),
            revision: 1,
          },
        ],
        projects: [
          { cluster: "prod-cn", instance: "web-02", registry: "harbor.edu.example", project: "apps", public: true, source_kind: "harbor", repository_count: 1, tag_count: 3, running_count: 1, vuln_critical: 0, vuln_high: 1, latest_pushed_at: isoAgo(120) },
          { cluster: "prod-cn", instance: "web-02", registry: "harbor.edu.example", project: "auth", public: false, source_kind: "harbor", repository_count: 1, tag_count: 2, running_count: 1, vuln_critical: 0, vuln_high: 0, latest_pushed_at: isoAgo(360) },
        ],
        repositories: demoImageRepos.map(({ tags: _t, workloads: _w, ...rest }) => rest),
        summary: {
          registries_total: 1,
          projects_total: 2,
          repositories_total: 2,
          tags_total: 5,
          running_repos_total: 2,
          vuln_critical_total: 0,
          vuln_high_total: 1,
          stale_repos_total: 0,
          total_size_bytes: 280 * 1024 * 1024,
        },
        schedules: [
          {
            id: "sched_demo_harbor",
            name: "Harbor 镜像台账自动扫描",
            enabled: true,
            scope_mode: "all_online",
            skills: ["image-registry-discovery"],
            interval_seconds: 21600,
            last_run_at_ms: Date.now() - 15 * 60_000,
            last_run_status: "pass",
            last_run_summary: "同步 1 个 Harbor 源、2 个镜像仓库",
          },
        ],
      }
    }
    default:
      return {}
  }
}
