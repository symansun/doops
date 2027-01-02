"use client"

import { DEFAULT_FILE_LIBRARY_ROOT, FL_PROBE_BEGIN, FL_PROBE_END, mimeTypeForPath } from "../files/file-library.ts"
import type {
  FileLibraryBindingResponse,
  FileLibraryBucketBinding,
  FileLibraryObjectEntry,
  FileLibrarySyncResult,
  FileLibraryUploadProgress,
} from "../files/file-library-oss.ts"
import {
  MachineSSHError,
  normalizeSFTPPath,
  sortSFTPEntries,
  type SFTPEntry,
  type SFTPListResult,
  type SFTPReadResult,
} from "../machines/machine-ssh.ts"
import { nowISO, sleep } from "./world.ts"

const ONE_GIB = 1024 * 1024 * 1024

export const DEMO_SETTINGS_JSON = `{
  "provider": "openai-compatible",
  "model": "demo/ops-llm-72b",
  "base_url": "https://llm-gateway.acme.example/v1",
  "api_key": "<MATERIALIZED_BY_GATEWAY_REDACTED>",
  "temperature": 0.2,
  "max_tokens": 4096,
  "models": [
    "demo/ops-llm-72b",
    "demo/ops-coder-32b"
  ]
}
`

const RUNBOOK_01_GATEWAY = `# 01 · 5 分钟部署 DoOps 控制面与网关

> DoOps 采用 **Gateway-First 反向隧道架构**：被管服务器与 Kubernetes 集群无需暴露任何入站端口，唯一控制面数据库为 **MongoDB TLS 副本集**。

## 1. 准备 Gateway 环境配置文件 \`/etc/doops-gateway.env\`

权限须设为 \`0600\`（仅 root 可读），并妥善独立备份 \`DOOPS_GATEWAY_SECRET_KEY\`：

\`\`\`bash
sudo install -m 0600 backend/deploy/config/doops-gateway.env.example /etc/doops-gateway.env
\`\`\`

关键必填项示例（均使用脱敏占位符）：

\`\`\`ini
# 受管凭据 AEAD 加密主密钥（64 位十六进制：python3 -c 'import secrets; print(secrets.token_hex(32))'）
DOOPS_GATEWAY_SECRET_KEY=<64_HEX_MASTER_KEY>

# 唯一控制面存储：MongoDB 副本集（启用 TLS）
DOOPS_GATEWAY_STORE=mongodb
DOOPS_GATEWAY_MONGODB_URI='mongodb://doops_admin:<PASSWORD>@mongo-rs0.internal.example:27017/doops_gateway?replicaSet=rs0&tls=true'
DOOPS_GATEWAY_MONGODB_DATABASE=doops_gateway
DOOPS_GATEWAY_DATA_DIR=/var/lib/doops-gateway

# 强制所有目标 Agent 使用专属注册令牌（推荐生产开启）
DOOPS_REQUIRE_AGENT_ENROLLMENT=1
\`\`\`

## 2. 初始化首个平台管理员并启动网关

\`\`\`bash
set -a; source /etc/doops-gateway.env; set +a

# 自动生成一次性高强度密码（拒绝 -password 明文参数以防落入历史记录）
doops-gateway user create -name bootstrap-admin -generate-password
doops-gateway grant -user bootstrap-admin -admin

# 启动控制面（建议前置 HTTPS 反向代理终止 TLS）
doops-gateway serve -port 42222
\`\`\`

## 3. 启动 Web 控制台（Next.js Standalone）

\`\`\`bash
docker build -f Dockerfile.web -t doops-console:release .

docker run -d --name doops-console \\
  -p 127.0.0.1:3000:3000 \\
  -e DOOPS_CONSOLE_ALLOWED_GATEWAYS="https://gateway.acme.example" \\
  -e DOOPS_CONSOLE_ORIGIN="https://console.acme.example" \\
  doops-console:release
\`\`\`
`

const RUNBOOK_02_AGENT = `# 02 · Kubernetes 与 Linux 节点 Agent 接入指南

每个被管环境运行轻量 \`doops-agent\`，主动向 Gateway 发起 \`wss://.../v1/agent/connect\` 反向连接，以唯一 \`cluster/instance\` 标识自身。

## 方式 A：Kubernetes 集群接入（Helm 最小权限 RBAC）

1. 在 Gateway 签发该目标专属的 Enrollment Token 并写入集群 Secret：

\`\`\`bash
kubectl -n doops-system create secret generic doops-agent-enroll \\
  --from-literal=token='<TARGET_ENROLLMENT_TOKEN>'
\`\`\`

2. 准备 \`values-prod.yaml\`（也可在控制台「**交付中心 → 首次接入**」使用可视化生成器导出）：

\`\`\`yaml
image:
  repository: registry.acme.example/doops/doops-agent
  tag: ""
  digest: "sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01"

serviceAccount:
  name: doops-agent
kubeconfig:
  source: serviceAccount
rbac:
  create: true
  clusterRole: edit
  namespaces: ["apps", "auth"]

gateway:
  url: "wss://gateway.acme.example/v1/agent/connect"
  cluster: "prod-cn"
  instance: "web-02"
  enrollmentTokenSecret: "doops-agent-enroll"

persistence:
  enabled: true
  size: 20Gi
  mountPath: /data/doops
\`\`\`

3. 安装并验收：

\`\`\`bash
helm upgrade --install doops-agent ./backend/deploy/helm/doops-agent \\
  -n doops-system --create-namespace -f values-prod.yaml --wait
\`\`\`

## 方式 B：Linux 物理机 / 虚拟机一键自举

\`\`\`bash
sudo DOOPS_AGENT_ENROLL_TOKEN='<TARGET_ENROLLMENT_TOKEN>' \\
  bash backend/scripts/bootstrap-host-agent.sh \\
  --gateway-url https://gateway.acme.example \\
  --cluster prod-cn \\
  --instance web-01 \\
  --version v0.3.320
\`\`\`

## 方式 C：开发机安装 \`doops\` CLI 与编辑器 AI Skill

\`\`\`bash
bash scripts/install.sh --version v0.3.320 --project "$PWD" \\
  --target-gateway https://gateway.acme.example
export PATH="$HOME/.local/bin:$PATH"

printf '%s' "$DOOPS_USER_TOKEN" | doops login --gateway https://gateway.acme.example --token-stdin
doops targets
\`\`\`
`

const RUNBOOK_03_DELIVERY = `# 03 · 自然语言发布与零明文受管凭据实战

DoOps 严格分离「凭据元数据引用」与「加密载荷物化」：任何密码、Token、私钥或镜像拉取凭据**绝不进入 AI 提示词、命令行参数或审计输出**。

## 1. 受管凭据五步生命周期

\`创建 (create) → 写入暂存版本 (stage) → 绑定目标范围 (grant) → 目标实测验证 (verify) → 激活生效 (promote)\`

- 在左侧「**资源与凭据 → 凭据**」中新建例如 \`registry-production\`（镜像仓库）或 \`ssh-prod-ops\`（SSH 主机密钥）。
- 绑定到 \`prod-cn/web-02\` 的 \`apps\` 命名空间后，点击「**验证暂存**」确认目标物化无误，再点击「**激活版本**」。

## 2. 发起证据化自然语言 Helm 发布（\`ask --apply\`）

\`\`\`bash
doops -session release-portal-242 ask \\
  --target prod-cn/web-02 \\
  --apply \\
  --credential registry-production \\
  --msg "在 namespace apps 升级 release cloud-portal，使用 chart https://charts.acme.example/cloud-portal-2.4.2.tgz，镜像版本 2.4.2；发布后检查 Deployment 就绪副本。"
\`\`\`

- \`mcp_doops_helm\` 启用 \`trusted_result_attestation=true\`，只有实测回读 \`status=deployed\` 且 \`revision\` 归属本轮变更才记为成功。
`

const RUNBOOK_04_INSPECTION_UPGRADE = `# 04 · Skill-First 自动巡检与舰队灰度升级 SOP

## 1. Skill-First 自动化巡检与报告闭环

- 系统内置巡检与安全 Skill 包（如 \`inspect-host\`、\`host-security\`、\`dosecurity-surface\`、\`inspect-app-web\`、\`inspect-package-vuln\`）输出标准化 \`markdown+json\` 产物，自动沉淀时序趋势。
- 收到外部安全扫描报告时，直接拖入「**文件库 → 安全报告**」，点击右上角「**解析为漏洞入库**」，AI 会自动对照 CMDB 匹配业务系统与主机并生成一键入库清单。

## 2. 全网 Agent 自动化金丝雀升级

- 前往「**平台管理 → 版本升级**」，在「版本目录」登记一次不可变 \`repository@sha256:...\` 镜像与 40 位 Commit。
- 支持配置同集群代理升级节点与内网 Harbor 镜像 \`skopeo --preserve-digests\` 自动预同步，勾选待升级节点即可按「金丝雀首台验证 → 分批推进 → 失败自动熔断回滚」安全演进。
`

const SAMPLE_VULN_REPORT = `# 2026 Q4 开放网关与容器镜像安全扫描报告

- **扫描范围**：统一云控制台与开放网关（\`https://portal.acme.example\`、\`https://api.acme.example\`）及构建仓库 \`acme-ops/cloud-portal\`
- **报告性质**：演示脱敏样本（点击右上角「解析为漏洞入库」可体验 AI 自动对齐 CMDB 并写入安全中心）

## 检出问题清单

### 1. [中危] api.acme.example OpenAPI 调试接口未授权暴露（CWE-200）
- **影响位置**：\`https://api.acme.example/v3/api-docs\`
- **问题描述**：生产网关未关闭 OpenAPI JSON 文档端点，外部访客可匿名读取接口参数结构。
- **修复建议**：生产配置关闭 \`springdoc.api-docs.enabled=false\`，并在 Ingress 层限制仅内网诊断白名单访问。

### 2. [高危] acme-ops/cloud-portal 基础镜像 libexpat 组件安全更新（CVE-2026-25910）
- **影响仓库**：\`acme-ops/cloud-portal\`（\`Dockerfile\` 基础运行层）
- **问题描述**：基础层 \`libexpat1\` 版本低于安全基线，解析不可信 XML 时存在内存越界隐患。
- **修复建议**：升级至最新固定 \`sha256\` 基础镜像并在 CI 构建阶段复扫 Harbor 制品。
`

const SAMPLE_RELEASE_VALUES = `# cloud-portal 2.4.2 生产 Helm Values（脱敏示例）
replicaCount: 2

image:
  repository: harbor.acme.example/apps/cloud-portal
  tag: "2.4.2"
  pullPolicy: IfNotPresent

resources:
  requests:
    cpu: 250m
    memory: 512Mi
  limits:
    cpu: "1"
    memory: 1Gi

healthCheck:
  path: /healthz
  timeoutSeconds: 5
`

const SAMPLE_BASELINE_EXPORT = `{
  "baseline_id": "BL-2026-Q4",
  "document_ref": "ACME-CMDB-BASELINE-2026Q4",
  "scope": "platform",
  "machines_covered_pct": 100,
  "systems_covered_pct": 100,
  "notes": "演示环境资产覆盖率快照（不含任何真实客户或密钥数据）"
}
`

const SAMPLE_SHARED_CHECKLIST = `# 生产上线前安全核对清单

- [x] Gateway 已启用 MongoDB TLS 副本集并独立备份 \`DOOPS_GATEWAY_SECRET_KEY\`
- [x] Web 控制台已配置 \`DOOPS_CONSOLE_ALLOWED_GATEWAYS\` HTTPS 白名单
- [x] 所有在线 Agent 已绑定目标专属 Enrollment Token（零入站端口）
- [x] 镜像仓库、SSH 主机与模型服务均通过受管凭据按需物化
`

type VirtualDirEntry = { name: string; dir: boolean; size?: number; updatedAt?: string }

const demoDirectories = new Map<string, VirtualDirEntry[]>()
const demoFiles = new Map<string, string>()

function seedVirtualFilesystem() {
  if (demoDirectories.size > 0) return
  const now = nowISO()
  const root = DEFAULT_FILE_LIBRARY_ROOT

  const dirs: Record<string, VirtualDirEntry[]> = {
    "/root": [
      { name: "ws", dir: true },
      { name: ".agent", dir: true },
    ],
    "/root/.agent": [
      { name: "skills", dir: true },
      { name: "settings.json", dir: false, size: DEMO_SETTINGS_JSON.length, updatedAt: now },
    ],
    "/root/ws": [{ name: "console-a1b2c3d4", dir: true }],
    "/root/ws/console-a1b2c3d4": [
      { name: "releases", dir: true },
      { name: "logs", dir: true },
      { name: "deploy.sh", dir: false, size: 268, updatedAt: now },
      { name: "config.yaml", dir: false, size: 96, updatedAt: now },
      { name: "doops-report.md", dir: false, size: 164, updatedAt: now },
    ],
    "/root/ws/console-a1b2c3d4/releases": [
      { name: "2.4.1", dir: true },
      { name: "2.4.2", dir: true },
    ],
    "/root/ws/console-a1b2c3d4/logs": [
      { name: "app.log", dir: false, size: 210, updatedAt: now },
      { name: "access.log", dir: false, size: 180, updatedAt: now },
    ],
    [root]: [
      { name: "knowledge", dir: true },
      { name: "releases", dir: true },
      { name: "security-reports", dir: true },
      { name: "exports", dir: true },
      { name: "shared", dir: true },
    ],
    [`${root}/knowledge`]: [
      { name: "01-5分钟部署控制面与网关.md", dir: false, size: RUNBOOK_01_GATEWAY.length, updatedAt: now },
      { name: "02-K8s与Linux节点Agent接入指南.md", dir: false, size: RUNBOOK_02_AGENT.length, updatedAt: now },
      { name: "03-自然语言发布与零明文凭据实战.md", dir: false, size: RUNBOOK_03_DELIVERY.length, updatedAt: now },
      { name: "04-自动化巡检与舰队灰度升级SOP.md", dir: false, size: RUNBOOK_04_INSPECTION_UPGRADE.length, updatedAt: now },
    ],
    [`${root}/releases`]: [
      { name: "cloud-portal-2.4.2-values.yaml", dir: false, size: SAMPLE_RELEASE_VALUES.length, updatedAt: now },
    ],
    [`${root}/security-reports`]: [
      { name: "2026-Q4-web-gateway-vuln-scan.md", dir: false, size: SAMPLE_VULN_REPORT.length, updatedAt: now },
    ],
    [`${root}/exports`]: [
      { name: "cmdb-coverage-2026Q4.json", dir: false, size: SAMPLE_BASELINE_EXPORT.length, updatedAt: now },
    ],
    [`${root}/shared`]: [
      { name: "production-readiness-checklist.md", dir: false, size: SAMPLE_SHARED_CHECKLIST.length, updatedAt: now },
    ],
  }

  for (const [k, v] of Object.entries(dirs)) {
    demoDirectories.set(k, v.map((item) => ({ ...item })))
  }

  demoFiles.set("/root/.agent/settings.json", DEMO_SETTINGS_JSON)
  demoFiles.set(`${root}/knowledge/01-5分钟部署控制面与网关.md`, RUNBOOK_01_GATEWAY)
  demoFiles.set(`${root}/knowledge/02-K8s与Linux节点Agent接入指南.md`, RUNBOOK_02_AGENT)
  demoFiles.set(`${root}/knowledge/03-自然语言发布与零明文凭据实战.md`, RUNBOOK_03_DELIVERY)
  demoFiles.set(`${root}/knowledge/04-自动化巡检与舰队灰度升级SOP.md`, RUNBOOK_04_INSPECTION_UPGRADE)
  demoFiles.set(`${root}/releases/cloud-portal-2.4.2-values.yaml`, SAMPLE_RELEASE_VALUES)
  demoFiles.set(`${root}/security-reports/2026-Q4-web-gateway-vuln-scan.md`, SAMPLE_VULN_REPORT)
  demoFiles.set(`${root}/exports/cmdb-coverage-2026Q4.json`, SAMPLE_BASELINE_EXPORT)
  demoFiles.set(`${root}/shared/production-readiness-checklist.md`, SAMPLE_SHARED_CHECKLIST)
}

function normalizePath(raw: string): string {
  const cleaned = raw.trim().replace(/\/+$/, "")
  return cleaned || "/"
}

function splitParentAndName(fullPath: string): { parent: string; name: string } {
  const norm = normalizePath(fullPath)
  const idx = norm.lastIndexOf("/")
  return {
    parent: idx <= 0 ? "/" : norm.slice(0, idx),
    name: norm.slice(idx + 1),
  }
}

export function demoEnsureDirectory(dirPath: string): void {
  seedVirtualFilesystem()
  const norm = normalizePath(dirPath)
  if (norm === "/" || demoDirectories.has(norm)) return
  if (/^\/root\/ws\/[^/]+$/.test(norm)) {
    const tpl = demoDirectories.get("/root/ws/console-a1b2c3d4") || []
    demoDirectories.set(norm, tpl.map((e) => ({ ...e })))
    return
  }
  const parts = norm.split("/").filter(Boolean)
  let current = ""
  for (const part of parts) {
    const parent = current || "/"
    current = `${current}/${part}`
    if (!demoDirectories.has(current)) {
      demoDirectories.set(current, [])
    }
    const siblings = demoDirectories.get(parent)
    if (siblings && !siblings.some((e) => e.name === part)) {
      siblings.push({ name: part, dir: true, updatedAt: nowISO() })
    }
  }
}

export function demoWriteFile(fullPath: string, content: string): void {
  seedVirtualFilesystem()
  const norm = normalizePath(fullPath)
  const { parent, name } = splitParentAndName(norm)
  if (!name) return
  demoEnsureDirectory(parent)
  demoFiles.set(norm, content)
  const siblings = demoDirectories.get(parent) || []
  const existing = siblings.find((e) => e.name === name)
  if (existing) {
    existing.dir = false
    existing.size = content.length
    existing.updatedAt = nowISO()
  } else {
    siblings.push({ name, dir: false, size: content.length, updatedAt: nowISO() })
    demoDirectories.set(parent, siblings)
  }
}

export function demoDeletePath(fullPath: string): void {
  seedVirtualFilesystem()
  const norm = normalizePath(fullPath)
  const { parent, name } = splitParentAndName(norm)
  const siblings = demoDirectories.get(parent)
  if (siblings) {
    demoDirectories.set(parent, siblings.filter((e) => e.name !== name))
  }
  for (const key of Array.from(demoDirectories.keys())) {
    if (key === norm || key.startsWith(`${norm}/`)) demoDirectories.delete(key)
  }
  for (const key of Array.from(demoFiles.keys())) {
    if (key === norm || key.startsWith(`${norm}/`)) demoFiles.delete(key)
  }
}

export function demoRenamePath(srcPath: string, dstPath: string): boolean {
  seedVirtualFilesystem()
  const src = normalizePath(srcPath)
  const dst = normalizePath(dstPath)
  const dstMeta = splitParentAndName(dst)
  const dstSiblings = demoDirectories.get(dstMeta.parent) || []
  if (dstSiblings.some((e) => e.name === dstMeta.name)) return false

  const srcMeta = splitParentAndName(src)
  const srcSiblings = demoDirectories.get(srcMeta.parent) || []
  const entry = srcSiblings.find((e) => e.name === srcMeta.name)
  if (!entry) return false
  demoDirectories.set(srcMeta.parent, srcSiblings.filter((e) => e.name !== srcMeta.name))
  demoEnsureDirectory(dstMeta.parent)
  const nextSiblings = demoDirectories.get(dstMeta.parent) || []
  nextSiblings.push({ ...entry, name: dstMeta.name, updatedAt: nowISO() })
  demoDirectories.set(dstMeta.parent, nextSiblings)

  for (const [k, v] of Array.from(demoDirectories.entries())) {
    if (k === src || k.startsWith(`${src}/`)) {
      demoDirectories.delete(k)
      demoDirectories.set(dst + k.slice(src.length), v)
    }
  }
  for (const [k, v] of Array.from(demoFiles.entries())) {
    if (k === src || k.startsWith(`${src}/`)) {
      demoFiles.delete(k)
      demoFiles.set(dst + k.slice(src.length), v)
    }
  }
  return true
}

export function demoFileContent(path: string): string {
  seedVirtualFilesystem()
  const norm = normalizePath(path)
  const direct = demoFiles.get(norm)
  if (direct !== undefined) return direct
  if (!norm.startsWith("/")) {
    const underLib = demoFiles.get(`${DEFAULT_FILE_LIBRARY_ROOT}/${norm}`)
    if (underLib !== undefined) return underLib
  }
  if (norm.includes("settings.json")) return DEMO_SETTINGS_JSON
  if (norm.endsWith("deploy.sh")) {
    return "#!/usr/bin/env bash\nset -euo pipefail\nIMAGE=harbor.acme.example/apps/cloud-portal:${1:-2.4.2}\nkubectl -n apps set image deployment/cloud-portal app=$IMAGE\nkubectl -n apps rollout status deployment/cloud-portal\n"
  }
  if (norm.endsWith("doops-report.md")) {
    return "# 发布验收报告\n\n- 制品: harbor.acme.example/apps/cloud-portal:2.4.2\n- Helm 状态: deployed (revision 14)\n- 健康检查: /healthz 200 OK\n- 耗时: 46s\n"
  }
  if (norm.endsWith(".md")) {
    return "# 工作区文档\n\n这是浏览器内存演示内容，未连接真实生产节点。\n"
  }
  if (norm.endsWith(".yaml")) {
    return "server:\n  port: 8080\n  workers: 4\nlog:\n  level: info\n"
  }
  if (norm.endsWith(".log")) {
    return "2026-12-24T09:14:32Z INFO  server started on :8080\n2026-12-24T09:14:33Z INFO  connected to redis pool\n2026-12-24T09:15:01Z INFO  GET /healthz 200 1ms\n"
  }
  return `# ${path}\n(演示模式虚拟文件内容)\n`
}

export function demoListing(dir: string): string[] {
  seedVirtualFilesystem()
  const key = normalizePath(dir)
  let entries = demoDirectories.get(key)
  if (!entries) {
    if (/^\/root\/ws\/[^/]+$/.test(key)) entries = demoDirectories.get("/root/ws/console-a1b2c3d4")
    else if (/^\/root\/ws\/[^/]+\/releases$/.test(key)) entries = demoDirectories.get("/root/ws/console-a1b2c3d4/releases")
    else if (/^\/root\/ws\/[^/]+\/logs$/.test(key)) entries = demoDirectories.get("/root/ws/console-a1b2c3d4/logs")
  }
  if (!entries) return [`ls: 无法访问 '${dir}': 没有那个文件或目录\n`]
  return entries.map((e) => `${e.name}${e.dir ? "/" : ""}\n`)
}

export function demoFileLibraryProbeOutput(): string {
  seedVirtualFilesystem()
  return [
    FL_PROBE_BEGIN,
    `ROOT=${DEFAULT_FILE_LIBRARY_ROOT}`,
    "FSTYPE=ext4",
    "TOTAL=107374182400",
    "FREE=81604378624",
    "MOUNT=/data/doops",
    FL_PROBE_END,
    "",
  ].join("\n")
}

// ===================== 内存态 OSS 对象存储文件库演示 =====================

const demoOssBindings = new Map<string, FileLibraryBucketBinding>([
  [
    "prod-cn/web-02",
    {
      id: "flbind_demo_web02",
      cluster: "prod-cn",
      instance: "web-02",
      bucket: "doops-artifacts-prod",
      prefix: "file-library",
      credential_ref: "oss-artifacts-prod",
      endpoint: "https://s3.internal.acme.example",
      path_style: true,
      max_upload_bytes: ONE_GIB,
      auto_create_bucket: false,
      updated_at: nowISO(),
    },
  ],
])

export async function demoFetchFileLibraryBinding(
  cluster: string,
  instance: string,
): Promise<FileLibraryBindingResponse> {
  await sleep(40)
  seedVirtualFilesystem()
  const binding = demoOssBindings.get(`${cluster}/${instance}`)
  if (binding) {
    return {
      mode: "oss",
      cluster,
      instance,
      binding: { ...binding },
      max_upload_bytes: binding.max_upload_bytes || ONE_GIB,
    }
  }
  return {
    mode: "local_pvc",
    cluster,
    instance,
    max_upload_bytes: 64 * 1024 * 1024,
  }
}

export async function demoMutateFileLibraryBinding(payload: {
  op: "bind" | "unbind"
  cluster: string
  instance: string
  bucket?: string
  prefix?: string
  credential_ref?: string
  path_style?: boolean
  auto_create_bucket?: boolean
  max_upload_bytes?: number
}): Promise<FileLibraryBindingResponse> {
  await sleep(60)
  const key = `${payload.cluster}/${payload.instance}`
  if (payload.op === "unbind") {
    demoOssBindings.delete(key)
    return {
      mode: "local_pvc",
      cluster: payload.cluster,
      instance: payload.instance,
      max_upload_bytes: 64 * 1024 * 1024,
    }
  }
  const binding: FileLibraryBucketBinding = {
    id: `flbind_demo_${Date.now().toString(36)}`,
    cluster: payload.cluster,
    instance: payload.instance,
    bucket: (payload.bucket || "doops-artifacts-demo").trim(),
    prefix: (payload.prefix || "file-library").trim().replace(/^\/+|\/+$/g, ""),
    credential_ref: (payload.credential_ref || "oss-artifacts-prod").trim(),
    endpoint: "https://s3.internal.acme.example",
    path_style: payload.path_style !== false,
    max_upload_bytes: payload.max_upload_bytes || ONE_GIB,
    auto_create_bucket: Boolean(payload.auto_create_bucket),
    updated_at: nowISO(),
  }
  demoOssBindings.set(key, binding)
  return {
    mode: "oss",
    cluster: payload.cluster,
    instance: payload.instance,
    binding,
    max_upload_bytes: binding.max_upload_bytes,
  }
}

export async function demoListFileLibraryObjects(
  cluster: string,
  instance: string,
  prefix: string,
): Promise<{ bucket: string; prefix: string; entries: FileLibraryObjectEntry[] }> {
  await sleep(50)
  seedVirtualFilesystem()
  const cleanRel = prefix.trim().replace(/^\/+|\/+$/g, "")
  const dirKey = cleanRel ? `${DEFAULT_FILE_LIBRARY_ROOT}/${cleanRel}` : DEFAULT_FILE_LIBRARY_ROOT
  const raw = demoDirectories.get(dirKey) || []
  const binding = demoOssBindings.get(`${cluster}/${instance}`)
  const entries: FileLibraryObjectEntry[] = raw.map((item) => {
    const relPath = cleanRel ? `${cleanRel}/${item.name}` : item.name
    const fullPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${relPath}`
    const content = demoFiles.get(fullPath)
    return {
      name: item.name,
      path: relPath,
      is_dir: item.dir,
      size: item.dir ? undefined : (content ? content.length : item.size ?? 128),
      last_modified: item.updatedAt || nowISO(),
      etag: item.dir ? undefined : `demo-etag-${item.name.length}-${content?.length ?? 0}`,
    }
  })
  return {
    bucket: binding?.bucket || "doops-artifacts-prod",
    prefix: cleanRel,
    entries,
  }
}

export async function demoPresignFileLibraryGet(payload: {
  cluster: string
  instance: string
  path: string
  download?: boolean
  inline_text?: boolean
}): Promise<{
  url: string
  bucket: string
  key: string
  path: string
  size: number
  etag: string
  content_type: string
  text?: string
}> {
  await sleep(45)
  seedVirtualFilesystem()
  const cleanRel = payload.path.trim().replace(/^\/+/, "")
  const fullPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${cleanRel}`
  const text = demoFileContent(fullPath)
  const binding = demoOssBindings.get(`${payload.cluster}/${payload.instance}`)
  const contentType = mimeTypeForPath(cleanRel)
  const dataUrl = `data:${contentType};charset=utf-8,${encodeURIComponent(text)}`
  return {
    url: dataUrl,
    bucket: binding?.bucket || "doops-artifacts-prod",
    key: `${binding?.prefix || "file-library"}/${cleanRel}`,
    path: cleanRel,
    size: text.length,
    etag: `demo-etag-${text.length}`,
    content_type: contentType,
    ...(payload.inline_text ? { text } : {}),
  }
}

export async function demoRunFileLibraryObjectAction(payload: {
  cluster: string
  instance: string
  op: "mkdir" | "write_text" | "rename" | "delete"
  path: string
  new_path?: string
  content?: string
  is_dir?: boolean
}): Promise<{ ok: boolean; path?: string; size?: number; etag?: string }> {
  await sleep(55)
  const cleanRel = payload.path.trim().replace(/^\/+|\/+$/g, "")
  const fullPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${cleanRel}`
  if (payload.op === "mkdir") {
    demoEnsureDirectory(fullPath)
    return { ok: true, path: cleanRel }
  }
  if (payload.op === "write_text") {
    const text = payload.content ?? ""
    demoWriteFile(fullPath, text)
    return { ok: true, path: cleanRel, size: text.length, etag: `demo-etag-${text.length}` }
  }
  if (payload.op === "delete") {
    demoDeletePath(fullPath)
    return { ok: true, path: cleanRel }
  }
  if (payload.op === "rename") {
    const dstRel = (payload.new_path || "").trim().replace(/^\/+|\/+$/g, "")
    if (!dstRel) throw new Error("目标名称不能为空")
    const ok = demoRenamePath(fullPath, `${DEFAULT_FILE_LIBRARY_ROOT}/${dstRel}`)
    if (!ok) throw new Error("目标已存在或源路径不存在")
    return { ok: true, path: dstRel }
  }
  return { ok: true }
}

export async function demoSyncFileLibraryObjectToAgent(payload: {
  cluster: string
  instance: string
  path: string
}): Promise<FileLibrarySyncResult> {
  await sleep(90)
  const cleanRel = payload.path.trim().replace(/^\/+/, "")
  const fullPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${cleanRel}`
  const text = demoFileContent(fullPath)
  return {
    local_path: fullPath,
    size: text.length,
    etag: `demo-etag-${text.length}`,
    cached: false,
    elapsed_ms: 85,
  }
}

export async function demoUploadFileToOSS(params: {
  cluster: string
  instance: string
  path: string
  file: File
  onProgress?: (progress: FileLibraryUploadProgress) => void
  signal?: AbortSignal
}): Promise<{ bucket: string; key: string; path: string; etag?: string }> {
  params.signal?.throwIfAborted()
  const cleanRel = params.path.trim().replace(/^\/+/, "")
  const fullPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${cleanRel}`
  const isText = params.file.size <= 256 * 1024
  const bodyText = isText ? await params.file.text() : `[演示模式二进制对象: ${params.file.name}, ${params.file.size} bytes]`
  await sleep(80)
  params.signal?.throwIfAborted()
  demoWriteFile(fullPath, bodyText)
  params.onProgress?.({
    uploadedBytes: params.file.size,
    totalBytes: params.file.size,
    partDone: 1,
    partTotal: 1,
    speedBps: Math.max(1024 * 1024, params.file.size * 8),
  })
  const binding = demoOssBindings.get(`${params.cluster}/${params.instance}`)
  return {
    bucket: binding?.bucket || "doops-artifacts-prod",
    key: `${binding?.prefix || "file-library"}/${cleanRel}`,
    path: cleanRel,
    etag: `demo-etag-${params.file.size}`,
  }
}

// ===================== 受管 SSH 主机只读 SFTP 虚拟目录树 =====================

const DEMO_SFTP_TREE: Record<string, SFTPEntry[]> = {
  "/": [
    { name: "etc", path: "/etc", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-20T08:00:00Z", is_dir: true, is_symlink: false },
    { name: "opt", path: "/opt", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-18T10:15:00Z", is_dir: true, is_symlink: false },
    { name: "var", path: "/var", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-24T01:00:00Z", is_dir: true, is_symlink: false },
  ],
  "/etc": [
    { name: "nginx", path: "/etc/nginx", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-21T14:20:00Z", is_dir: true, is_symlink: false },
    { name: "hosts", path: "/etc/hosts", size: 214, mode: "-rw-r--r--", mod_time: "2026-11-10T06:00:00Z", is_dir: false, is_symlink: false },
    { name: "os-release", path: "/etc/os-release", size: 286, mode: "-rw-r--r--", mod_time: "2026-10-01T00:00:00Z", is_dir: false, is_symlink: false },
    { name: "mtab", path: "/etc/mtab", size: 19, mode: "lrwxrwxrwx", mod_time: "2026-10-01T00:00:00Z", is_dir: false, is_symlink: true },
  ],
  "/etc/nginx": [
    { name: "nginx.conf", path: "/etc/nginx/nginx.conf", size: 482, mode: "-rw-r--r--", mod_time: "2026-12-21T14:20:00Z", is_dir: false, is_symlink: false },
  ],
  "/opt": [
    { name: "doops-agent", path: "/opt/doops-agent", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-22T09:30:00Z", is_dir: true, is_symlink: false },
  ],
  "/opt/doops-agent": [
    { name: "agent-info.txt", path: "/opt/doops-agent/agent-info.txt", size: 245, mode: "-rw-r--r--", mod_time: "2026-12-22T09:30:00Z", is_dir: false, is_symlink: false },
  ],
  "/var": [
    { name: "log", path: "/var/log", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-24T01:00:00Z", is_dir: true, is_symlink: false },
  ],
  "/var/log": [
    { name: "syslog", path: "/var/log/syslog", size: 392, mode: "-rw-r-----", mod_time: "2026-12-24T01:12:00Z", is_dir: false, is_symlink: false },
  ],
}

const DEMO_SFTP_FILES: Record<string, string> = {
  "/etc/hosts": "127.0.0.1 localhost\n10.20.1.11 web-01.prod.internal\n10.20.1.12 web-02.prod.internal\n10.20.2.21 db-01.staging.internal\n",
  "/etc/os-release": 'PRETTY_NAME="Ubuntu 24.04.1 LTS"\nNAME="Ubuntu"\nVERSION_ID="24.04"\nID=ubuntu\n',
  "/etc/nginx/nginx.conf": "worker_processes auto;\nevents { worker_connections 4096; }\nhttp {\n  keepalive_timeout 65;\n  server_tokens off;\n  include /etc/nginx/conf.d/*.conf;\n}\n",
  "/opt/doops-agent/agent-info.txt": "mode=managed_ssh_relay\ninbound_ports=none (reverse tunnel via doops-gateway)\ncredential_materialization=ephemeral_memory_only\nsymlink_traversal=blocked\n",
  "/var/log/syslog": "2026-12-24T01:10:02Z systemd[1]: Started cloud-portal.service.\n2026-12-24T01:11:15Z sshd[4821]: Accepted publickey for ops from 10.20.1.11 port 51920 ssh2 (managed relay)\n",
}

export async function demoListMachineSFTP(rawPath = "/"): Promise<SFTPListResult> {
  await sleep(60)
  const path = normalizeSFTPPath(rawPath)
  const entries = DEMO_SFTP_TREE[path]
  if (!entries) {
    throw new MachineSSHError("目标路径不存在，请检查路径拼写或返回上一级目录。", {
      code: "sftp_not_found",
      hint: "目标路径不存在，请检查路径拼写或返回上一级目录。",
    })
  }
  return {
    path,
    entries: sortSFTPEntries(entries.map((e) => ({ ...e }))),
    truncated: false,
  }
}

export async function demoReadMachineSFTPFile(rawPath: string): Promise<SFTPReadResult> {
  await sleep(50)
  const path = normalizeSFTPPath(rawPath)
  if (path === "/etc/mtab") {
    throw new MachineSSHError("安全策略已拦截符号链接穿透：只读 SFTP 浏览不支持跟随或读取符号链接目标。", {
      code: "sftp_symlink_blocked",
      hint: "安全策略已拦截符号链接穿透：只读 SFTP 浏览不支持跟随或读取符号链接目标。",
    })
  }
  const text = DEMO_SFTP_FILES[path]
  if (text === undefined) {
    throw new MachineSSHError("目标路径不存在，请检查路径拼写或返回上一级目录。", {
      code: "sftp_not_found",
      hint: "目标路径不存在，请检查路径拼写或返回上一级目录。",
    })
  }
  return {
    path,
    size: text.length,
    truncated: false,
    is_binary: false,
    text,
    content_base64: "",
  }
}
