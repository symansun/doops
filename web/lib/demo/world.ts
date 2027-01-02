"use client"

import type { AuditEvent, Target } from "../core/gateway.ts"

export const DEMO_TOKEN = "demo-local-token"

let demoRuntimeActive = false

export function setDemoRuntimeActive(active: boolean): void {
  demoRuntimeActive = active
}

export function isDemoRuntimeActive(): boolean {
  if (demoRuntimeActive) return true
  if (typeof window !== "undefined") {
    try {
      return new URLSearchParams(window.location.search).get("demo") === "1"
    } catch {
      return false
    }
  }
  return false
}

export const nowISO = () => new Date().toISOString()
export const ago = (hours: number) => new Date(Date.now() - hours * 3600_000).toISOString()
export const isoMinutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()
export const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))

export function randomHex(length: number): string {
  const bytes = new Uint8Array(Math.ceil(length / 2))
  globalThis.crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("").slice(0, length)
}

export const DEMO_TARGETS: Target[] = [
  {
    cluster: "prod-cn",
    instance: "web-01",
    key: "prod-cn/web-01",
    mode: "linux",
    kubernetes_available: true,
    remote: "10.20.1.11:51820",
    status: "active",
    busy: false,
    active_ops: 1,
    queued_ops: 0,
    connected_at: ago(18),
    last_seen: nowISO(),
    resources: ["nginx", "cloud-portal", "redis"],
    sessions: ["console-a1b2c3d4", "deploy-quickstart"],
  },
  {
    cluster: "prod-cn",
    instance: "web-02",
    key: "prod-cn/web-02",
    mode: "kubernetes",
    kubernetes_available: true,
    remote: "10.20.1.12:51820",
    status: "busy",
    busy: true,
    active_ops: 2,
    queued_ops: 1,
    connected_at: ago(6),
    last_seen: nowISO(),
    resources: ["k8s-prod-cn", "cloud-api", "ai-gateway"],
    sessions: ["console-aa11bb22", "deploy-zz99"],
  },
  {
    cluster: "staging",
    instance: "db-01",
    key: "staging/db-01",
    mode: "docker",
    kubernetes_available: false,
    remote: "10.20.2.21:51820",
    status: "idle",
    busy: false,
    active_ops: 0,
    queued_ops: 0,
    connected_at: ago(24),
    last_seen: nowISO(),
    resources: ["postgres-16", "pgbouncer"],
    sessions: ["console-77aa"],
  },
]

export interface DemoAgentHistoryMessage {
  role: "user" | "assistant"
  text: string
  createdAt: string
  tool?: { name: string; detail?: string; output: string }
}

export interface DemoAgentHistorySession {
  cluster: string
  instance: string
  session_id: string
  title: string
  last_message_preview: string
  message_count: number
  turn_count: number
  created_at: string
  updated_at: string
  messages: DemoAgentHistoryMessage[]
}

export const DEMO_DEPLOYMENT_GUIDE_MARKDOWN = `## DoOps 三步全栈部署与接入指南（生产推荐架构）

DoOps 采用 **Gateway-First 反向隧道架构**：被管服务器或 Kubernetes 集群无需暴露任何入站端口，由 \`doops-agent\` 主动出站连接 \`doops-gateway\`，凭据在网关侧使用 \`DOOPS_GATEWAY_SECRET_KEY\` 加密存储并按需物化，零明文进入提示词或日志。

### 第一步：部署控制面（Gateway + MongoDB 副本集 + Web 控制台）

1. 在 Gateway 宿主机配置 \`/etc/doops-gateway.env\`（权限 \`0600\`，唯一控制面存储为 **MongoDB TLS 副本集**）：

\`\`\`bash
# 生成 32 字节受管凭据主密钥并独立备份
export DOOPS_GATEWAY_SECRET_KEY="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
export DOOPS_GATEWAY_STORE="mongodb"
export DOOPS_GATEWAY_MONGODB_URI="mongodb://doops_admin:<PASSWORD>@mongo-rs0.internal.example:27017/doops_gateway?replicaSet=rs0&tls=true"
export DOOPS_GATEWAY_DATA_DIR="/var/lib/doops-gateway"
export DOOPS_REQUIRE_AGENT_ENROLLMENT="1"
\`\`\`

2. 初始化首个平台管理员并启动 \`doops-gateway\`（口令仅在终端输出一次，拒绝命令行明文 \`-password\`）：

\`\`\`bash
set -a; source /etc/doops-gateway.env; set +a
doops-gateway user create -name bootstrap-admin -generate-password
doops-gateway grant -user bootstrap-admin -admin
doops-gateway serve -port 42222
\`\`\`

3. 启动 Next.js Web 控制台并配置允许代理的 Gateway HTTPS 白名单：

\`\`\`bash
DOOPS_CONSOLE_ALLOWED_GATEWAYS="https://gateway.acme.example" \\
DOOPS_CONSOLE_ORIGIN="https://console.acme.example" \\
node server.js
\`\`\`

### 第二步：零入站端口接入目标 Agent（支持 K8s / Linux 宿主机）

- **场景 A：Kubernetes 集群（Helm 最小权限接入 + 持久化文件库 \`/data/doops\`）**
  可在控制台「**交付中心 → 首次接入**」使用内置生成器一键导出 \`values.yaml\`：

\`\`\`bash
kubectl -n doops-system create secret generic doops-agent-enroll \\
  --from-literal=token='<ENROLLMENT_TOKEN_FROM_GATEWAY>'

helm upgrade --install doops-agent ./backend/deploy/helm/doops-agent \\
  -n doops-system --create-namespace -f values-prod.yaml --wait
\`\`\`

- **场景 B：Ubuntu / Debian 物理机或虚拟机（一键自举）**

\`\`\`bash
sudo DOOPS_AGENT_ENROLL_TOKEN='<ENROLLMENT_TOKEN_FROM_GATEWAY>' \\
  bash backend/scripts/bootstrap-host-agent.sh \\
  --gateway-url https://gateway.acme.example \\
  --cluster prod-cn --instance web-01 --version v0.3.320
\`\`\`

### 第三步：安装 CLI / IDE Skill 并发起零明文自然语言发布

\`\`\`bash
# 1. 安装校验过的 doops CLI 与项目 .agent/skills/doops/SKILL.md
bash scripts/install.sh --version v0.3.320 --project "$PWD" --target-gateway https://gateway.acme.example

# 2. 登录自动发现授权目标（Token 经 stdin 传入，不落历史记录）
printf '%s' "$DOOPS_TOKEN" | doops login --gateway https://gateway.acme.example --token-stdin

# 3. 引用受管凭据资源名执行 Helm 证据化发布（mcp_doops_helm 自动回读 deployed revision）
doops -session release-2026q4 ask --target prod-cn/web-02 --apply \\
  --credential registry-production \\
  --msg "在 namespace apps 升级 release cloud-portal，使用 chart https://charts.acme.example/cloud-portal-2.4.2.tgz，完成后核验 Pod 就绪状态。"
\`\`\`

> 完整配置文件模板与分场景 SOP 已预置在当前节点的「**文件库 → 运维文档（/data/doops/files/knowledge/）**」中，可随时点开查看或绑定对象存储 Bucket 跨节点共享。`

export const DEMO_AGENT_SESSIONS: DemoAgentHistorySession[] = [
  {
    cluster: "prod-cn",
    instance: "web-01",
    session_id: "console-a1b2c3d4",
    title: "排查 cloud-portal 健康检查间歇超时",
    last_message_preview: "已确认是上游 Redis 连接池短时等待，建议将探活超时上调至 5s 并观察。",
    message_count: 4,
    turn_count: 2,
    created_at: isoMinutesAgo(45),
    updated_at: isoMinutesAgo(10),
    messages: [
      {
        role: "user",
        text: "帮我只读检查 cloud-portal 健康检查为什么偶发超时",
        createdAt: isoMinutesAgo(45),
      },
      {
        role: "assistant",
        text: "已检查 `cloud-portal` 服务状态与最近 50 行日志：\n\n定位到 `10:12` 附近出现 3 次 `/healthz` 响应耗时 `2.14s`（略超当前 2s 阈值），同期上游 Redis 连接池等待约 `1.81s`，进程无重启或 OOM。",
        createdAt: isoMinutesAgo(44),
        tool: {
          name: "doops_shell",
          detail: "systemctl status cloud-portal && journalctl -u cloud-portal -n 20 --no-pager",
          output: "● cloud-portal.service - active (running)\nwarn: /healthz latency=2140ms redis_pool_wait=1810ms",
        },
      },
      {
        role: "user",
        text: "需要马上重启服务吗，还是先调整探活阈值？",
        createdAt: isoMinutesAgo(12),
      },
      {
        role: "assistant",
        text: "当前服务工作线程与内存均平稳，无需重启。建议先将探活超时调整至 `5s` 并排查慢 Key，观察 15 分钟后再决定是否扩容连接池上限。",
        createdAt: isoMinutesAgo(10),
      },
    ],
  },
  {
    cluster: "prod-cn",
    instance: "web-01",
    session_id: "deploy-quickstart",
    title: "DoOps 全栈部署、节点接入与自然语言发布实战",
    last_message_preview: "已输出控制面 MongoDB 配置、K8s/Linux Agent 接入命令与零明文 Helm 发布示例。",
    message_count: 2,
    turn_count: 1,
    created_at: isoMinutesAgo(25),
    updated_at: isoMinutesAgo(24),
    messages: [
      {
        role: "user",
        text: "我想在自己的环境部署一套 DoOps 并把 K8s 集群和 Linux 主机接进来，怎么部署最规范？",
        createdAt: isoMinutesAgo(25),
      },
      {
        role: "assistant",
        text: DEMO_DEPLOYMENT_GUIDE_MARKDOWN,
        createdAt: isoMinutesAgo(24),
        tool: {
          name: "mcp_doops_file_read",
          detail: "/data/doops/files/knowledge/01-5分钟部署控制面与网关.md",
          output: "Loaded verified runbooks: 01-5分钟部署控制面与网关.md, 02-K8s与Linux节点Agent接入指南.md",
        },
      },
    ],
  },
  {
    cluster: "prod-cn",
    instance: "web-01",
    session_id: "console-8f3e210a",
    title: "检查持久化文件库卷容量与日志轮转状态",
    last_message_preview: "/data/doops 独立 ext4 卷剩余 76.0 GiB，logrotate 每日定时任务正常。",
    message_count: 2,
    turn_count: 1,
    created_at: ago(6),
    updated_at: new Date(Date.now() - 6 * 3600_000 + 90_000).toISOString(),
    messages: [
      {
        role: "user",
        text: "检查一下本机磁盘占用、/data/doops 文件库挂载卷和 nginx 日志轮转是否正常",
        createdAt: ago(6),
      },
      {
        role: "assistant",
        text: "磁盘与持久化卷空间充裕：根分区 `/` 使用率 `37%`，持久化文件库 `/data/doops`（`ext4` 独立卷）剩余 `76.0 GiB`；`logrotate` 每日凌晨 `03:10` 自动归档正常。",
        createdAt: new Date(Date.now() - 6 * 3600_000 + 90_000).toISOString(),
        tool: {
          name: "doops_shell",
          detail: "df -PT -h / /data/doops /var/log",
          output: "/dev/vda1      ext4   80G   28G   49G  37% /\n/dev/vdb1      ext4  100G   24G   76G  24% /data/doops",
        },
      },
    ],
  },
  {
    cluster: "prod-cn",
    instance: "web-02",
    session_id: "console-aa11bb22",
    title: "核对 Kubernetes 生产集群工作负载与镜像摘要",
    last_message_preview: "apps 命名空间 cloud-portal 2/2 Ready，镜像 sha256 摘要与 Harbor 台账一致。",
    message_count: 2,
    turn_count: 1,
    created_at: isoMinutesAgo(90),
    updated_at: isoMinutesAgo(88),
    messages: [
      {
        role: "user",
        text: "核对 web-02 所在生产集群 apps 命名空间 Deployment 与 Harbor 镜像摘要一致性",
        createdAt: isoMinutesAgo(90),
      },
      {
        role: "assistant",
        text: "已通过只读 `mcp_k8s_resources_list` 核对：`apps/cloud-portal`（2/2 Ready）与 `auth/sso-gateway`（2/2 Ready）运行镜像 digest 均与 Harbor 生产台账最新已扫描版本一致，近 1 小时无 5xx 错误。",
        createdAt: isoMinutesAgo(88),
      },
    ],
  },
  {
    cluster: "staging",
    instance: "db-01",
    session_id: "console-77aa",
    title: "排查 PostgreSQL 连接池 pgbouncer 队列水位",
    last_message_preview: "default_pool_size 已核对为 40，当前 cl_waiting 为 0。",
    message_count: 2,
    turn_count: 1,
    created_at: ago(24),
    updated_at: new Date(Date.now() - 24 * 3600_000 + 120_000).toISOString(),
    messages: [
      {
        role: "user",
        text: "检查预发环境 pgbouncer 连接池是否有等待队列",
        createdAt: ago(24),
      },
      {
        role: "assistant",
        text: "已核对 `/etc/pgbouncer/pgbouncer.ini` 与连接统计：`default_pool_size=40`，当前活跃连接 `64/300`、`cl_waiting=0`，无慢事务锁等待。",
        createdAt: new Date(Date.now() - 24 * 3600_000 + 120_000).toISOString(),
      },
    ],
  },
]

export const DEMO_AUDIT: AuditEvent[] = [
  {
    id: 1046,
    user_id: "admin",
    cluster: "prod-cn",
    instance: "web-01",
    action: "monitor:run",
    session: "monitor-sched_demo01",
    command_summary: "Skill-First 全维度自动巡检 run_demo04（主机 / K8s / 容器 / 站点 / 安全基线）",
    status: "success",
    bytes_in: 1280,
    bytes_out: 18420,
    started_at: isoMinutesAgo(3),
    ended_at: new Date(Date.now() - 174_000).toISOString(),
  },
  {
    id: 1045,
    user_id: "ops-zhang",
    cluster: "prod-cn",
    instance: "web-02",
    action: "apply",
    session: "deploy-zz99",
    command_summary: "mcp_doops_helm upgrade-install release=cloud-portal namespace=apps revision=14 (deployed)",
    status: "success",
    bytes_in: 540,
    bytes_out: 6420,
    started_at: isoMinutesAgo(18),
    ended_at: isoMinutesAgo(17),
  },
  {
    id: 1042,
    user_id: "ops-zhang",
    cluster: "prod-cn",
    instance: "web-01",
    action: "exec",
    session: "console-a1b2c3d4",
    command_summary: "systemctl status cloud-portal",
    status: "success",
    bytes_in: 30,
    bytes_out: 642,
    started_at: isoMinutesAgo(28),
    ended_at: new Date(Date.now() - 28 * 60_000 + 1000).toISOString(),
  },
  {
    id: 1041,
    user_id: "admin",
    cluster: "prod-cn",
    instance: "web-02",
    action: "credential:promote",
    session: "cred-verify-01",
    command_summary: "验证并激活受管镜像凭据 registry-production (credver_demo_reg_v2)",
    status: "success",
    bytes_in: 196,
    bytes_out: 412,
    started_at: isoMinutesAgo(90),
    ended_at: isoMinutesAgo(89),
  },
  {
    id: 1039,
    user_id: "dev-li",
    cluster: "staging",
    instance: "db-01",
    action: "write",
    session: "console-77aa",
    command_summary: "更新会话工作区 values-staging.yaml",
    status: "success",
    bytes_in: 512,
    bytes_out: 48,
    started_at: ago(24),
    ended_at: new Date(Date.now() - 24 * 3600_000 + 1000).toISOString(),
  },
]

export function demoAssistantReply(prompt: string): string {
  const trimmed = prompt.trim()
  const lower = trimmed.toLowerCase()

  if (lower.includes("doops-vuln-import") || lower.includes("vuln-tracker") || /漏洞报告.*归档|解析.*漏洞报告/.test(trimmed)) {
    const importPayload = [
      {
        title: "api.acme.example · OpenAPI 调试文档未授权暴露（中危）",
        severity: "medium",
        status: "open",
        cve_id: "CWE-200",
        asset_name: "https://api.acme.example/v3/api-docs",
        endpoint_path: "/v3/api-docs",
        asset_kind: "website",
        business_system: "统一云控制台与开放网关",
        business_system_id: "sys-cloud-portal",
        owner: "张敏",
        due_date: "2027-01-15",
        summary: "开放网关外网路径 /v3/api-docs 未开启鉴权即可读取接口契约元数据，可能辅助攻击者枚举内部参数。",
        remediation: "在生产环境配置 springdoc.api-docs.enabled=false 并在网关 Ingress 层拦截 /v3/api-docs 与 /swagger-ui/*。",
        source_report: "2026-Q4-web-gateway-vuln-scan.md",
        workspace_path: "/data/doops/files/security-reports/2026-Q4-web-gateway-vuln-scan.md",
      },
      {
        title: "acme-ops/cloud-portal · 构建镜像基础层 libexpat 升级修复（高危）",
        severity: "high",
        status: "triaged",
        cve_id: "CVE-2026-25910",
        asset_name: "acme-ops/cloud-portal",
        endpoint_path: "",
        asset_kind: "repository",
        business_system: "统一云控制台与开放网关",
        business_system_id: "sys-cloud-portal",
        owner: "张敏",
        due_date: "2027-01-08",
        summary: "容器构建 Dockerfile 引用的基础层包含待升级的 libexpat 解析组件，存在畸形 XML 内存越界风险。",
        remediation: "将基础镜像固定升级至最新经扫描的 sha256 digest 并在构建阶段执行 apt-get upgrade -y libexpat1。",
        source_report: "2026-Q4-web-gateway-vuln-scan.md",
        workspace_path: "/data/doops/files/security-reports/2026-Q4-web-gateway-vuln-scan.md",
      },
    ]
    return `## 已完成漏洞报告只读解析与 CMDB 台账对齐

已调用 \`mcp_doops_inventory_search\` 对照 CMDB 业务系统、主机与代码仓库台账，识别出 **2 条待入库漏洞**（零明文凭据读取）：

| 分类 | 漏洞标题 | 等级 | 命中 CMDB 业务系统 | 关联资产 / 路径 |
| --- | --- | --- | --- | --- |
| **网站漏洞** | \`api.acme.example · OpenAPI 调试文档未授权暴露（中危）\` | 中危 | 统一云控制台与开放网关 (\`sys-cloud-portal\`) | \`https://api.acme.example/v3/api-docs\` |
| **代码漏洞** | \`acme-ops/cloud-portal · 构建镜像基础层 libexpat 升级修复（高危）\` | 高危 | 统一云控制台与开放网关 (\`sys-cloud-portal\`) | \`acme-ops/cloud-portal\` |

点击上方横幅的「**确认写入漏洞库**」即可一键归档至「安全中心 → 漏洞管理」：

\`\`\`doops-vuln-import
${JSON.stringify(importPayload, null, 2)}
\`\`\``
  }

  const refLines = trimmed
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => /^\[(?:引用资产:|引用凭据元数据|引用目标清单资源|调用 Skill)/.test(line))
  if (refLines.length > 0) {
    const taskBody = trimmed
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter((line) => line && !/^\[(?:引用资产:|引用凭据元数据|引用目标清单资源|调用 Skill)/.test(line))
      .join(" ")
    return `## 已接收 @资源 任务并完成只读核对

已按元数据引用定位以下 **${refLines.length} 项受管资源**（秘密载荷全程隔离在 Gateway/Agent 内部物化通道，不进入模型上下文）：

${refLines.map((line) => `- \`${line}\``).join("\n")}

### 核对结论（演示环境）

- **任务意图**：${taskBody || "核对资源实时状态、工作区清单与受管凭据绑定一致性"}
- **目标清单校验**：已与会话工作区 \`target.json\`（\`targetManifestV1\`）交叉验证，资源坐标与在线探针一致，关联受管凭据均处于 \`active\` 已验证状态。
- **下一步操作**：如需执行受控 Helm 发布或站点变更，可切换至发布表单或使用 \`doops ask --apply --credential <资源名>\` 提交。`
  }

  if (/怎么部署|如何部署|部署\s*doops|安装\s*doops|接入.*agent|首次接入|自建|自托管|helm.*安装|bootstrap/.test(lower)) {
    return DEMO_DEPLOYMENT_GUIDE_MARKDOWN
  }

  if (/漏洞|根因|异常诊断|大模型|态势|风险|排序|分析/.test(lower)) {
    return `## 多源 Skill-First 巡检关联分析报告

已聚合当前周期内置巡检 Skill（\`inspect-host\`、\`host-security\`、\`dosecurity-surface\`、\`inspect-app-web\`、\`inspect-package-vuln\`）的结构化产物与 CMDB 拓扑依赖：

### 风险分级与处置优先级

| 优先级 | 风险项 | 关联业务系统 | 根因定位 | 推荐处置动作 |
| --- | --- | --- | --- | --- |
| **P1 高危** | \`k8s-prod-cn\` 节点 \`node-web-02\` 内存水位偏高（\`83.8%\`）且 \`report-worker\` 重启 6 次 | 统一云控制台与开放网关 | 批处理导出峰值叠加 \`Deployment/report-worker\` 未设内存上限 | 为 \`report-worker\` 补充 \`resources.limits.memory: 1Gi\` 并错峰调度 |
| **P2 中危** | 受管 SSH 主机 \`ssh-archive-02\` 根分区占用 \`87.6%\` | 交易与结算核心服务 | 历史归档压缩包未自动迁移至对象存储冷备桶 | 启用 \`logrotate\` 并将 30 天前归档同步至统一文件库 OSS Bucket |
| **P2 中危** | Nginx HTTP/2 安全补丁待更新（\`CVE-2026-24811\`） | 零信任身份认证中心 | \`nginx 1.26.1\` 存在例行中危补丁更新；上期高危 \`CVE-2026-21409\` 已复测闭环 | 在维护窗口更新软件包并点击巡检详情「一键异常复检」验证 |
| **P3 低危** | 边界防火墙存在超期临时放行规则 \`RULE-TEMP-8443\` | 边缘接入层 | 联调期申请的 72h 临时规则到期未回收 | 回收临时策略并改用 DoOps 零入站受控在线预览隧道 |`
  }

  if (/状态|检查|巡检|status|健康|检查一下/.test(lower)) {
    return `## 全维度只读巡检摘要

已完成主机基线、Kubernetes 工作负载、容器运行时、HTTPS 站点契约与数据库连接池只读核查（演示数据，不触达外部网络）：

| 巡检维度 | 核心检查项 | 状态 | 实测指标与证据 |
| --- | --- | --- | --- |
| **主机与 GPU 算力** | 存活、负载、磁盘 I/O、双 A100 显存温度与 SSH 合规 | 正常 / 1 告警 | 8/8 台受管主机可达（覆盖率 **100%**）；\`phy-gpu-01\` 双卡利用率 \`74.2% / 61.5%\`（67°C） |
| **Kubernetes 集群** | 节点压力、控制器就绪副本、异常重启 Pod | 1 告警 | 14/14 核心控制器就绪；\`apps/report-worker-7b8d\` 存在内存压力重启 |
| **HTTPS 站点与 API** | 响应时延、TLS 1.3 证书有效期、安全响应头 | 正常 | \`portal.acme.example\` HTTP 200（\`42.6ms\`，错误率 \`0.18%\`，证书剩余 \`68\` 天） |
| **数据库与缓存** | 连接池水位、慢查询、TPS 与锁等待 | 正常 | PostgreSQL 主库连接 \`64/300\`、均耗 \`4.2ms\`、\`428 TPS\`、锁等待 \`0\` |`
  }

  if (/回滚|rollback|上一个版本|恢复/.test(lower)) {
    return `## 受控回滚演练完成

已在演示沙箱模拟 \`mcp_doops_helm\` 回滚校验流程（未操作真实生产集群）：

1. 回读 \`apps/cloud-portal\` 历史 revision：确认上一稳定版本为 \`revision=13\`（镜像 \`harbor.acme.example/apps/cloud-portal@sha256:77b2d190...\`）
2. 执行结构化回滚并等待控制器收敛：\`status=deployed\`，Pod \`2/2 Ready\`
3. 业务健康检查 \`https://portal.acme.example/healthz\` 返回 \`200 OK\`（耗时 \`39ms\`）`
  }

  return `## 自然语言受控交付演示回执

已按最新 \`ask --apply\` 证据化发布契约完成模拟验证（未改动真实集群）：

- **发布目标**：\`prod-cn/web-02\` · 命名空间 \`apps\` · Helm Release \`cloud-portal\`
- **受管凭据物化**：仅传递元数据引用 \`registry-production\`，由 Gateway 校验目标授权后在 Agent 侧按需物化拉取凭据
- **可信工具回执**：\`mcp_doops_helm upgrade-install\` 实测回读 \`status=deployed\`、\`revision=14\`（含 \`trusted_result_attestation\` 签名摘要）
- **后续指引**：可在左侧打开「**文件库**」查阅完整部署 SOP，或前往「**平台管理 → 版本升级**」体验全网 Agent 金丝雀灰度升级。`
}

export function demoApplyReply(): string {
  return "演示发布完成：已通过 mcp_doops_helm 模拟 upgrade-install 并回读 release status=deployed（revision=14，trusted_result_attestation=verified）。这是本地演示数据，未改动真实集群。"
}
