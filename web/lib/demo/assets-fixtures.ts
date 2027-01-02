"use client"

import type {
  AssetEndpoint,
  MachineSSHCredentialRef,
  ManifestResource,
  TargetManifestResponse,
} from "../assets/assets.ts"

const now = () => Date.now()
const isoAgo = (minutes: number) => new Date(now() - minutes * 60_000).toISOString()

export type DemoMachine = {
  asset_id: string
  name: string
  kind: "physical" | "vm"
  address: string
  os?: string
  environment?: string
  owner?: string
  active?: boolean
  cpu_count: number
  memory_gib: number
  disk_gib: number
  host_asset_id?: string
  cluster?: string
  instance?: string
  target_status?: string
  ssh_credential?: MachineSSHCredentialRef | null
  created_at?: string
  last_seen?: string
  last_sample_ms?: number
  tags: string[]
  revision: number
}

const DEFAULT_DEMO_SSH_CRED: MachineSSHCredentialRef = {
  credential_id: "cred_demo_ssh_prod",
  credential_name: "ssh-prod-ops",
  credential_state: "active",
  username: "ops",
  ssh_port: 22,
}

export const demoMachines: DemoMachine[] = [
  {
    asset_id: "phy-host-01",
    name: "核心虚拟化宿主机 A01",
    kind: "physical",
    address: "10.0.0.10",
    os: "Ubuntu 24.04.1 LTS",
    environment: "生产",
    owner: "张敏",
    active: true,
    cpu_count: 64,
    memory_gib: 256,
    disk_gib: 4000,
    cluster: "prod-cn",
    instance: "web-01",
    target_status: "online",
    last_seen: isoAgo(1),
    last_sample_ms: now() - 45_000,
    tags: ["env=prod", "rack=A01", "role=hypervisor"],
    revision: 3,
  },
  {
    asset_id: "phy-gpu-01",
    name: "AI 推理算力 GPU 物理机 G01",
    kind: "physical",
    address: "10.0.0.20",
    os: "Ubuntu 24.04.1 LTS",
    environment: "生产",
    owner: "王磊",
    active: true,
    cpu_count: 64,
    memory_gib: 512,
    disk_gib: 8000,
    cluster: "prod-cn",
    instance: "web-02",
    target_status: "online",
    last_seen: isoAgo(1),
    last_sample_ms: now() - 35_000,
    tags: ["env=prod", "rack=G01", "gpu=a100", "dept=ai"],
    revision: 2,
  },
  {
    asset_id: "vm-web-01",
    name: "统一网关与门户节点 01",
    kind: "vm",
    address: "10.0.1.11",
    os: "Ubuntu 24.04.1 LTS",
    environment: "生产",
    owner: "张敏",
    active: true,
    cpu_count: 8,
    memory_gib: 16,
    disk_gib: 100,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    target_status: "online",
    ssh_credential: { ...DEFAULT_DEMO_SSH_CRED },
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 25_000,
    tags: ["env=prod", "dept=platform", "role=web"],
    revision: 4,
  },
  {
    asset_id: "vm-web-02",
    name: "核心容器工作负载节点 02",
    kind: "vm",
    address: "10.0.1.12",
    os: "Ubuntu 24.04.1 LTS",
    environment: "生产",
    owner: "张敏",
    active: true,
    cpu_count: 16,
    memory_gib: 32,
    disk_gib: 200,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-02",
    target_status: "online",
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 30_000,
    tags: ["env=prod", "dept=platform", "role=k8s-node"],
    revision: 5,
  },
  {
    asset_id: "vm-db-01",
    name: "关系型数据库主节点 01",
    kind: "vm",
    address: "10.0.2.21",
    os: "Rocky Linux 9.4",
    environment: "预发",
    owner: "赵雪",
    active: true,
    cpu_count: 16,
    memory_gib: 64,
    disk_gib: 1000,
    host_asset_id: "phy-host-01",
    cluster: "staging",
    instance: "db-01",
    target_status: "online",
    ssh_credential: { ...DEFAULT_DEMO_SSH_CRED },
    last_seen: isoAgo(1),
    last_sample_ms: now() - 40_000,
    tags: ["env=staging", "dept=finance", "role=db"],
    revision: 3,
  },
  {
    asset_id: "ssh-legacy-01",
    name: "无 Agent 存量业务主机 (SSH 纳管)",
    kind: "vm",
    address: "10.0.3.41",
    os: "Rocky Linux 9.3",
    environment: "生产",
    owner: "李强",
    active: true,
    cpu_count: 4,
    memory_gib: 8,
    disk_gib: 100,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    target_status: "online",
    ssh_credential: { ...DEFAULT_DEMO_SSH_CRED },
    last_seen: isoAgo(2),
    last_sample_ms: now() - 90_000,
    tags: ["env=prod", "dept=core", "via=ssh"],
    revision: 2,
  },
  {
    asset_id: "ssh-archive-02",
    name: "账务归档服务器 (SSH 纳管)",
    kind: "vm",
    address: "10.0.3.42",
    os: "Rocky Linux 9.3",
    environment: "生产",
    owner: "赵雪",
    active: true,
    cpu_count: 8,
    memory_gib: 16,
    disk_gib: 500,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    target_status: "online",
    ssh_credential: { ...DEFAULT_DEMO_SSH_CRED },
    last_seen: isoAgo(2),
    last_sample_ms: now() - 110_000,
    tags: ["env=prod", "dept=finance", "via=ssh"],
    revision: 1,
  },
  {
    asset_id: "vm-ai-01",
    name: "企业 AI 推理与知识网关节点 01",
    kind: "vm",
    address: "10.0.1.18",
    os: "Ubuntu 24.04.1 LTS",
    environment: "生产",
    owner: "王磊",
    active: true,
    cpu_count: 16,
    memory_gib: 32,
    disk_gib: 500,
    host_asset_id: "phy-host-01",
    cluster: "prod-cn",
    instance: "web-01",
    target_status: "online",
    ssh_credential: { ...DEFAULT_DEMO_SSH_CRED },
    last_seen: isoAgo(0.5),
    last_sample_ms: now() - 20_000,
    tags: ["env=prod", "dept=ai", "role=inference"],
    revision: 2,
  },
]

export const demoClusters = [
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
    name: "预发集成验证集群",
    cluster: "staging",
    instance: "db-01",
    verified_at: isoAgo(25),
    namespaces: [
      { name: "staging-apps", verified_at: isoAgo(25), scope: "list_namespaces" as const },
      { name: "data-ops", verified_at: isoAgo(25), scope: "list_namespaces" as const },
    ],
  },
]

export const demoClusterProfiles = [
  { id: "k8s-prod-cn", name: "核心业务生产集群", environment: "生产", contact: "张敏 (平台 SRE 组)", revision: 2 },
  { id: "k8s-staging", name: "预发集成验证集群", environment: "预发", contact: "李强 (质量保障组)", revision: 1 },
]

export const demoNodeLinks = [
  { asset_id: "k8s-prod-cn", cluster: "prod-cn", instance: "web-02", node_name: "node-web-02", machine_id: "vm-web-02", source: "manual" as const },
  { asset_id: "k8s-prod-cn", cluster: "prod-cn", instance: "web-02", node_name: "node-gpu-01", machine_id: "phy-gpu-01", source: "manual" as const },
  { asset_id: "k8s-staging", cluster: "staging", instance: "db-01", node_name: "stg-node-01", machine_id: "vm-db-01", source: "manual" as const },
]

export type DemoWebsite = {
  name: string
  environment?: string
  scheme: "https" | "http"
  domain: string
  path: string
  cluster?: string
  instance?: string
}

export type DemoSystem = {
  asset_id: string
  name: string
  owner: string
  active: boolean
  revision: number
  deployments: { cluster: string; instance: string; namespace: string; application: string; database: string; verified_at: string }[]
  websites: DemoWebsite[]
}

export const demoSystems: DemoSystem[] = [
  {
    asset_id: "sys-cloud-portal",
    name: "统一云控制台与开放网关",
    owner: "张敏",
    active: true,
    revision: 3,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "apps", application: "cloud-portal", database: "pg-main-01", verified_at: isoAgo(20) },
      { cluster: "prod-cn", instance: "web-01", namespace: "apps", application: "nginx-gateway", database: "", verified_at: isoAgo(20) },
    ],
    websites: [
      { name: "统一云控制台官网", environment: "对外公开", scheme: "https", domain: "portal.acme.example", path: "/", cluster: "prod-cn", instance: "web-01" },
      { name: "开放 API 网关", environment: "对外公开", scheme: "https", domain: "api.acme.example", path: "/healthz", cluster: "prod-cn", instance: "web-01" },
    ],
  },
  {
    asset_id: "sys-sso-auth",
    name: "零信任统一身份认证中心 (SSO)",
    owner: "李强",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "auth", application: "sso-gateway", database: "pg-main-01", verified_at: isoAgo(45) },
    ],
    websites: [
      { name: "统一身份认证登录入口", environment: "对外公开", scheme: "https", domain: "auth.acme.example", path: "/login", cluster: "prod-cn", instance: "web-02" },
    ],
  },
  {
    asset_id: "sys-settlement",
    name: "交易与清结算核心平台",
    owner: "陈晨",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-01", namespace: "apps", application: "settlement-engine", database: "mysql-core-01", verified_at: isoAgo(18) },
    ],
    websites: [
      { name: "清结算内网管理台", environment: "仅内网", scheme: "https", domain: "settle-internal.acme.example", path: "/", cluster: "prod-cn", instance: "web-01" },
    ],
  },
  {
    asset_id: "sys-ai-gateway",
    name: "企业 AI 推理与知识网关",
    owner: "王磊",
    active: true,
    revision: 2,
    deployments: [
      { cluster: "prod-cn", instance: "web-02", namespace: "batch", application: "ai-inference-worker", database: "pg-main-01", verified_at: isoAgo(15) },
    ],
    websites: [],
  },
  {
    asset_id: "sys-fin-staging",
    name: "财务核算与集成验收系统",
    owner: "赵雪",
    active: true,
    revision: 1,
    deployments: [
      { cluster: "staging", instance: "db-01", namespace: "staging-apps", application: "fin-api", database: "pg-fin-01", verified_at: isoAgo(60) },
    ],
    websites: [
      { name: "财务核算预发入口", environment: "仅内网", scheme: "https", domain: "fin-stg.acme.example", path: "/", cluster: "staging", instance: "db-01" },
    ],
  },
]

export type DemoCatalogRecord = {
  id: string
  kind: string
  name: string
  environment: string
  cluster: string
  instance: string
  details: Record<string, string>
  attributes?: Record<string, unknown>
  revision: number
}

export const demoCatalogRows: DemoCatalogRecord[] = [
  {
    id: "db-pg-main",
    kind: "database",
    name: "PostgreSQL 核心主库",
    environment: "生产",
    cluster: "staging",
    instance: "db-01",
    details: { engine: "PostgreSQL", host: "10.0.2.21", port: "5432", database: "acme_core" },
    revision: 2,
  },
  {
    id: "db-mysql-core",
    kind: "database",
    name: "MySQL 交易清结算库",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: { engine: "MySQL", host: "10.0.2.25", port: "3306", database: "settlement_prod" },
    revision: 1,
  },
  {
    id: "db-pg-fin",
    kind: "database",
    name: "PostgreSQL 财务核算预发库",
    environment: "预发",
    cluster: "staging",
    instance: "db-01",
    details: { engine: "PostgreSQL", host: "10.0.2.21", port: "5432", database: "finance_stg" },
    revision: 1,
  },
  {
    id: "img-cloud-portal",
    kind: "image",
    name: "统一云控制台镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.acme.example", repository: "apps/cloud-portal", version: "2.4.1" },
    revision: 2,
  },
  {
    id: "img-sso-gateway",
    kind: "image",
    name: "零信任认证网关镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.acme.example", repository: "auth/sso-gateway", version: "1.9.0" },
    revision: 1,
  },
  {
    id: "img-ai-worker",
    kind: "image",
    name: "AI 推理调度镜像",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-02",
    details: { registry: "harbor.acme.example", repository: "ai/ai-inference-worker", version: "3.1.0" },
    revision: 1,
  },
  {
    id: "repo-cloud-portal",
    kind: "repository",
    name: "统一云控制台源码仓库",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      provider: "GitLab",
      url: "https://git.acme.example/platform/cloud-portal",
      default_branch: "main",
      credential_ref: "git-platform-deploy",
    },
    revision: 1,
  },
  {
    id: "repo-cluster-manifests",
    kind: "repository",
    name: "集群 GitOps Helm 编排仓库",
    environment: "共享",
    cluster: "prod-cn",
    instance: "web-02",
    details: {
      provider: "GitLab",
      url: "https://git.acme.example/platform/cluster-manifests",
      default_branch: "main",
      credential_ref: "git-platform-deploy",
    },
    revision: 1,
  },
  // 预置多阶段安全漏洞台账记录（支持状态流转、AI 报告一键导入与巡检复检闭环）
  {
    id: "vuln_demo_nginx_http2",
    kind: "vulnerability",
    name: "Nginx 网关 HTTP/2 CONTINUATION 帧资源耗尽风险",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      fingerprint: "fp_cve_2024_7347_vm_web_01",
      severity: "high",
      status: "in_progress",
      asset_name: "统一网关与门户节点 01 (10.0.1.11)",
      asset_kind: "machine",
      source_type: "internal_scan",
      cve_id: "CVE-2024-7347",
      owner: "张敏",
      due_date: "2026-12-31",
    },
    attributes: {
      business_system: "统一云控制台与开放网关",
      business_system_id: "sys-cloud-portal",
      endpoint_path: "",
      machine_id: "vm-web-01",
      machine_name: "统一网关与门户节点 01",
      summary: "边缘接入节点 Nginx 版本 1.24.0-2ubuntu7.1 低于安全基线，构造畸形 HTTP/2 帧可导致 worker 进程异常重启。",
      remediation: "执行无人值守安全更新升级至 nginx >= 1.24.0-2ubuntu7.3 并执行 nginx -s reload 平滑重载。",
      source_report: "2026-Q4-web-gateway-vuln-scan.md",
      workspace_path: "/data/doops/files/security-reports/2026-Q4-web-gateway-vuln-scan.md",
      import_session_id: "console-a1b2c3d4",
      verified_run_id: "run_demo04",
      waive_reason: "",
      first_seen_at: isoAgo(1440),
      updated_at: isoAgo(30),
      timeline: [
        { at: isoAgo(1440), actor: "system", action: "created", note: "巡检 Skill vuln-baseline 自动检出并建档" },
        { at: isoAgo(30), actor: "ops-zhang", action: "status_changed", note: "已排入今晚变更窗口灰度升级" },
      ],
    },
    revision: 2,
  },
  {
    id: "vuln_demo_cors_reflect",
    kind: "vulnerability",
    name: "开放网关 /api/v1/export Origin 反射配置过宽",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      fingerprint: "fp_web_cors_api_acme_export",
      severity: "medium",
      status: "pending_verify",
      asset_name: "https://api.acme.example/api/v1/export",
      asset_kind: "website",
      source_type: "external_report",
      cve_id: "CWE-942",
      owner: "张敏",
      due_date: "2026-12-28",
    },
    attributes: {
      business_system: "统一云控制台与开放网关",
      business_system_id: "sys-cloud-portal",
      endpoint_path: "/api/v1/export",
      machine_id: "vm-web-01",
      machine_name: "统一网关与门户节点 01",
      summary: "第三方渗透测试报告指出导出接口对白名单子域正则未严格锚定，存在跨域携带凭据读取风险。",
      remediation: "收敛 Nginx CORS map 正则至精确白名单域名，并在 Ingress 层增加 Origin 严格校验。",
      source_report: "2026-Q4-web-gateway-vuln-scan.md",
      workspace_path: "/data/doops/files/security-reports/2026-Q4-web-gateway-vuln-scan.md",
      import_session_id: "console-a1b2c3d4",
      verified_run_id: "",
      waive_reason: "",
      first_seen_at: isoAgo(2880),
      updated_at: isoAgo(90),
      timeline: [
        { at: isoAgo(2880), actor: "admin", action: "imported", note: "从文件库扫描报告通过 AI 一键解析入库" },
        { at: isoAgo(90), actor: "ops-zhang", action: "status_changed", note: "已完成配置热更新，等待网站拨测 Skill 复检关闭" },
      ],
    },
    revision: 3,
  },
  {
    id: "vuln_demo_golang_net",
    kind: "vulnerability",
    name: "golang.org/x/net HTML 解析器栈耗尽漏洞",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      fingerprint: "fp_cve_2024_45338_repo_cloud_portal",
      severity: "high",
      status: "open",
      asset_name: "https://git.acme.example/platform/cloud-portal",
      asset_kind: "repository",
      source_type: "internal_scan",
      cve_id: "CVE-2024-45338",
      owner: "李强",
      due_date: "2027-01-05",
    },
    attributes: {
      business_system: "统一云控制台与开放网关",
      business_system_id: "sys-cloud-portal",
      endpoint_path: "",
      machine_id: "",
      machine_name: "",
      summary: "源码仓库依赖扫描发现间接依赖 golang.org/x/net v0.29.0 低于安全版本 v0.33.0。",
      remediation: "升级 go.mod 中 golang.org/x/net 至 v0.33.0+ 并触发 Harbor 镜像重新构建发布。",
      source_report: "SBOM 依赖周期扫描",
      workspace_path: "",
      import_session_id: "",
      verified_run_id: "",
      waive_reason: "",
      first_seen_at: isoAgo(360),
      updated_at: isoAgo(360),
      timeline: [
        { at: isoAgo(360), actor: "system", action: "created", note: "代码仓库依赖基线扫描自动建档" },
      ],
    },
    revision: 1,
  },
  {
    id: "vuln_demo_openssh_closed",
    kind: "vulnerability",
    name: "OpenSSH sshd 信号处理竞态条件漏洞 (regreSSHion)",
    environment: "生产",
    cluster: "prod-cn",
    instance: "web-01",
    details: {
      fingerprint: "fp_cve_2024_6387_ssh_legacy_01",
      severity: "critical",
      status: "closed",
      asset_name: "无 Agent 存量业务主机 (10.0.3.41)",
      asset_kind: "machine",
      source_type: "internal_scan",
      cve_id: "CVE-2024-6387",
      owner: "李强",
      due_date: "2026-12-15",
    },
    attributes: {
      business_system: "交易与清结算核心平台",
      business_system_id: "sys-settlement",
      endpoint_path: "",
      machine_id: "ssh-legacy-01",
      machine_name: "无 Agent 存量业务主机 (SSH 纳管)",
      summary: "存量 Linux 主机 OpenSSH 版本受 CVE-2024-6387 影响，已通过 DoOps SSH 跳板巡检通道完成补丁升级与基线复核。",
      remediation: "升级 openssh-server 至厂商修复补丁版并将 LoginGraceTime 收紧至 30s。",
      source_report: "存量主机 SSH 基线巡检",
      workspace_path: "",
      import_session_id: "",
      verified_run_id: "run_demo03",
      waive_reason: "",
      first_seen_at: isoAgo(10080),
      updated_at: isoAgo(1440),
      timeline: [
        { at: isoAgo(10080), actor: "system", action: "created", note: "SSH 无侵入基线巡检检出高危漏洞" },
        { at: isoAgo(1440), actor: "admin", action: "verified_closed", note: "复检任务 run_demo03 验证补丁生效，自动闭环关闭" },
      ],
    },
    revision: 3,
  },
]

// 每个执行目标的现场资源清单种子（支持「重新同步」与「登记为资产」）
const demoTargetManifestState = new Map<
  string,
  { revision: number; applied_revision: number; last_observed_at: string; resources: ManifestResource[] }
>()

export function ensureTargetManifest(cluster: string, instance: string) {
  const key = `${cluster}/${instance}`
  const existing = demoTargetManifestState.get(key)
  if (existing) return existing

  const observedAt = isoAgo(2)
  const resources: ManifestResource[] =
    key === "prod-cn/web-02"
      ? [
          {
            ref: "cluster:k8s-prod-cn",
            kind: "cluster",
            name: "核心业务生产集群 (v1.30.4)",
            state: "verified",
            source: ["declared", "observed"],
            observed_at: observedAt,
            attributes: { version: "v1.30.4", nodes: "2" },
          },
          {
            ref: "namespace:apps",
            kind: "namespace",
            name: "apps",
            state: "verified",
            source: ["declared", "observed"],
            observed_at: observedAt,
            attributes: { pods_running: "18" },
          },
          {
            ref: "namespace:auth",
            kind: "namespace",
            name: "auth",
            state: "verified",
            source: ["declared", "observed"],
            observed_at: observedAt,
            attributes: { pods_running: "6" },
          },
          {
            ref: "image:harbor.acme.example/apps/cloud-portal:2.4.1",
            kind: "image",
            name: "harbor.acme.example/apps/cloud-portal:2.4.1",
            state: "verified",
            source: ["declared", "observed"],
            observed_at: observedAt,
            attributes: { registry: "harbor.acme.example", tag: "2.4.1" },
          },
          {
            ref: "credential:registry-production",
            kind: "credential",
            name: "registry-production (Harbor 生产拉取凭据)",
            state: "verified",
            source: ["declared", "observed"],
            credential_type: "docker_registry",
            observed_at: observedAt,
          },
          {
            ref: "namespace:observability-canary",
            kind: "namespace",
            name: "observability-canary",
            state: "discovered",
            source: ["observed"],
            can_register: true,
            observed_at: observedAt,
            reason: "Agent 在集群中新观测到该命名空间，尚未纳入 CMDB 集群资产台账。",
            attributes: { pods_running: "4" },
          },
        ]
      : key === "staging/db-01"
        ? [
            {
              ref: "machine:vm-db-01",
              kind: "machine",
              name: "关系型数据库主节点 01 (10.0.2.21)",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { os: "Rocky Linux 9.4", cpu: "16C", memory: "64GiB" },
            },
            {
              ref: "database:db-pg-main",
              kind: "database",
              name: "PostgreSQL 核心主库 (10.0.2.21:5432/acme_core)",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { engine: "PostgreSQL 16.4", role: "primary" },
            },
            {
              ref: "database:redis-staging-cache",
              kind: "database",
              name: "Redis 7.2 预发会话缓存 (127.0.0.1:6379)",
              state: "discovered",
              source: ["observed"],
              can_register: true,
              observed_at: observedAt,
              reason: "Agent 端口与进程探针新发现本地 Redis 实例，可一键登记至资源目录。",
              attributes: { engine: "Redis 7.2", port: "6379" },
            },
          ]
        : [
            {
              ref: "machine:vm-web-01",
              kind: "machine",
              name: "统一网关与门户节点 01 (10.0.1.11)",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { os: "Ubuntu 24.04.1 LTS", cpu: "8C", memory: "16GiB" },
            },
            {
              ref: "system:sys-cloud-portal",
              kind: "system",
              name: "统一云控制台与开放网关",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { owner: "张敏", deployments: "2" },
            },
            {
              ref: "site:https://portal.acme.example/",
              kind: "site",
              name: "https://portal.acme.example/",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { tls: "TLS 1.3", status: "200 OK" },
            },
            {
              ref: "site:https://api.acme.example/healthz",
              kind: "site",
              name: "https://api.acme.example/healthz",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { tls: "TLS 1.3", latency_ms: "42ms" },
            },
            {
              ref: "repository:repo-cloud-portal",
              kind: "repository",
              name: "https://git.acme.example/platform/cloud-portal",
              state: "verified",
              source: ["declared", "observed"],
              observed_at: observedAt,
              attributes: { branch: "main" },
            },
            {
              ref: "credential:ssh-prod-ops",
              kind: "credential",
              name: "ssh-prod-ops (受管主机运维凭据)",
              state: "verified",
              source: ["declared", "observed"],
              credential_type: "ssh_key",
              observed_at: observedAt,
            },
            {
              ref: "container:nginx-edge-proxy",
              kind: "container",
              name: "nginx-edge-proxy (1.26-alpine)",
              state: "discovered",
              source: ["observed"],
              can_register: true,
              observed_at: observedAt,
              reason: "Agent 容器运行时探针发现边缘代理实例，可一键登记纳入台账监管。",
              attributes: { runtime: "containerd", ports: "80,443" },
            },
          ]

  const state = {
    revision: 12,
    applied_revision: 12,
    last_observed_at: observedAt,
    resources,
  }
  demoTargetManifestState.set(key, state)
  return state
}

export function buildTargetManifestResponse(cluster: string, instance: string): TargetManifestResponse {
  const isOffline = instance === "worker-legacy"
  const state = ensureTargetManifest(cluster, instance)
  const counts: Record<string, number> = {}
  for (const r of state.resources) {
    counts[r.kind] = (counts[r.kind] ?? 0) + 1
  }
  const isK8s = instance === "web-02" || instance === "db-01"
  return {
    online: !isOffline,
    supported: true,
    applied_revision: state.applied_revision,
    last_observed_at: state.last_observed_at,
    manifest: {
      target: {
        cluster,
        instance,
        mode: isK8s ? "kubernetes" : "linux",
        kubernetes_available: isK8s,
      },
      revision: state.revision,
      digest: `sha256:de00${state.revision.toString(16).padStart(4, "0")}9b7a4c2e1f8d3056a1c2b3d4`,
      generated_at: state.last_observed_at,
      resources: state.resources.map((r) => ({ ...r, source: [...r.source] })),
      counts,
      truncated: false,
    },
  }
}

export function buildDemoTopology() {
  const verified = isoAgo(15)
  const nodes = [
    { id: "sys:sys-cloud-portal", kind: "system", ref: "sys-cloud-portal", name: "统一云控制台与开放网关" },
    { id: "sys:sys-sso-auth", kind: "system", ref: "sys-sso-auth", name: "零信任统一身份认证中心 (SSO)" },
    { id: "sys:sys-settlement", kind: "system", ref: "sys-settlement", name: "交易与清结算核心平台" },
    { id: "sys:sys-ai-gateway", kind: "system", ref: "sys-ai-gateway", name: "企业 AI 推理与知识网关" },
    { id: "sys:sys-fin-staging", kind: "system", ref: "sys-fin-staging", name: "财务核算与集成验收系统" },
    { id: "app:cloud-portal", kind: "application", ref: "cloud-portal", name: "cloud-portal", namespace: "apps" },
    { id: "app:sso-gateway", kind: "application", ref: "sso-gateway", name: "sso-gateway", namespace: "auth" },
    { id: "app:settlement-engine", kind: "application", ref: "settlement-engine", name: "settlement-engine", namespace: "apps" },
    { id: "app:ai-inference-worker", kind: "application", ref: "ai-inference-worker", name: "ai-inference-worker", namespace: "batch" },
    { id: "app:fin-api", kind: "application", ref: "fin-api", name: "fin-api", namespace: "staging-apps" },
    { id: "db:pg-main-01", kind: "database", ref: "pg-main-01", name: "PostgreSQL 核心主库" },
    { id: "db:mysql-core-01", kind: "database", ref: "mysql-core-01", name: "MySQL 交易清结算库" },
    { id: "wl:cloud-portal", kind: "workload", ref: "Deployment/cloud-portal", name: "Deployment/cloud-portal", namespace: "apps" },
    { id: "wl:ai-inference-worker", kind: "workload", ref: "StatefulSet/ai-inference-worker", name: "StatefulSet/ai-inference-worker", namespace: "batch" },
    { id: "pod:cloud-portal-7c9d", kind: "pod", ref: "cloud-portal-7c9d8f-2kp1x", name: "cloud-portal-7c9d8f-2kp1x", namespace: "apps" },
    { id: "pod:ai-inference-worker-0", kind: "pod", ref: "ai-inference-worker-0", name: "ai-inference-worker-0", namespace: "batch" },
    { id: "node:node-web-02", kind: "node", ref: "node-web-02", name: "node-web-02" },
    { id: "node:node-gpu-01", kind: "node", ref: "node-gpu-01", name: "node-gpu-01" },
    { id: "mach:vm-web-02", kind: "machine", ref: "vm-web-02", name: "核心容器工作负载节点 02" },
    { id: "mach:vm-ai-01", kind: "machine", ref: "vm-ai-01", name: "企业 AI 推理与知识网关节点 01" },
    { id: "mach:phy-host-01", kind: "machine", ref: "phy-host-01", name: "核心虚拟化宿主机 A01" },
    { id: "mach:phy-gpu-01", kind: "machine", ref: "phy-gpu-01", name: "AI 推理算力 GPU 物理机 G01" },
    { id: "cluster:k8s-prod-cn", kind: "cluster", ref: "k8s-prod-cn", name: "核心业务生产集群" },
  ]
  const edges = [
    { from: "sys:sys-cloud-portal", to: "app:cloud-portal", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "sys:sys-sso-auth", to: "app:sso-gateway", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "auth", verified_at: verified }] },
    { from: "sys:sys-settlement", to: "app:settlement-engine", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-01", namespace: "apps", verified_at: verified }] },
    { from: "sys:sys-ai-gateway", to: "app:ai-inference-worker", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "sys:sys-fin-staging", to: "app:fin-api", kind: "contains", layer: "business", evidence: [{ record: "business_deployment", cluster: "staging", instance: "db-01", namespace: "staging-apps", verified_at: verified }] },
    { from: "app:cloud-portal", to: "db:pg-main-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "app:sso-gateway", to: "db:pg-main-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-02", namespace: "auth", verified_at: verified }] },
    { from: "app:settlement-engine", to: "db:mysql-core-01", kind: "uses", layer: "business", evidence: [{ record: "business_deployment", cluster: "prod-cn", instance: "web-01", namespace: "apps", verified_at: verified }] },
    { from: "app:cloud-portal", to: "wl:cloud-portal", kind: "bound_workload", layer: "deployment", evidence: [{ record: "runtime_binding", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "app:ai-inference-worker", to: "wl:ai-inference-worker", kind: "bound_workload", layer: "deployment", evidence: [{ record: "runtime_binding", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "wl:cloud-portal", to: "pod:cloud-portal-7c9d", kind: "controls", layer: "deployment", evidence: [{ record: "controller_uid", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "wl:ai-inference-worker", to: "pod:ai-inference-worker-0", kind: "controls", layer: "deployment", evidence: [{ record: "controller_uid", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "pod:cloud-portal-7c9d", to: "node:node-web-02", kind: "scheduled_on", layer: "deployment", evidence: [{ record: "pod_node_name", cluster: "prod-cn", instance: "web-02", namespace: "apps", verified_at: verified }] },
    { from: "pod:ai-inference-worker-0", to: "node:node-gpu-01", kind: "scheduled_on", layer: "deployment", evidence: [{ record: "pod_node_name", cluster: "prod-cn", instance: "web-02", namespace: "batch", verified_at: verified }] },
    { from: "node:node-web-02", to: "cluster:k8s-prod-cn", kind: "member_of", layer: "deployment", evidence: [{ record: "cluster_inventory_sources", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "node:node-gpu-01", to: "cluster:k8s-prod-cn", kind: "member_of", layer: "deployment", evidence: [{ record: "cluster_inventory_sources", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "node:node-web-02", to: "mach:vm-web-02", kind: "maps_to", layer: "physical", evidence: [{ record: "inventory_node_links", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "node:node-gpu-01", to: "mach:phy-gpu-01", kind: "maps_to", layer: "physical", evidence: [{ record: "inventory_node_links", cluster: "prod-cn", instance: "web-02", verified_at: verified }] },
    { from: "mach:vm-web-02", to: "mach:phy-host-01", kind: "hosted_on", layer: "physical", evidence: [{ record: "inventory_machines.host_asset_id", verified_at: verified }] },
    { from: "mach:vm-ai-01", to: "mach:phy-host-01", kind: "hosted_on", layer: "physical", evidence: [{ record: "inventory_machines.host_asset_id", verified_at: verified }] },
  ]
  const runtime = [
    {
      cluster_id: "k8s-prod-cn",
      cluster: "prod-cn",
      instance: "web-02",
      namespace: "apps",
      status: "ok",
      revision: "rev-20261224-01",
      observed_at: verified,
      applications: ["cloud-portal"],
      workloads: [{ uid: "uid-wl-cloud-portal", kind: "Deployment", name: "cloud-portal" }],
      bindings: [{ application: "cloud-portal", uid: "uid-wl-cloud-portal", at: verified }],
    },
  ]
  return { nodes, edges, runtime, can_bind: true }
}

export function buildDemoCoverage(query?: URLSearchParams) {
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
    document_ref: "ACME-ASSET-INV-2026-Q4",
    register_revision: 4,
    accepted: isLive ? null : true,
    metrics: {
      machines: { total: demoMachines.length, covered: demoMachines.length, shortfall: 0, percent: 100, passed: true },
      systems: { total: demoSystems.length, covered: demoSystems.length, shortfall: 0, percent: 100, passed: true },
    },
    machine_lifecycle: demoMachines.map((m) => ({
      asset_id: m.asset_id,
      name: m.name,
      active: m.active !== false,
      revision: m.revision,
    })),
    rows,
  }
}
