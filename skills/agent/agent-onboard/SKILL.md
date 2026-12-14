---
name: agent-onboard
description: 指导或配合完成新 DoOps Agent 接入（Kubernetes 集群 Helm 部署 / 独立 Docker 或 Linux 主机接入）、集群资产登记与跨主机 SSH 排查边界判断；杜绝反向拆解自身 Deployment 猜安装方式。
---

# DoOps Agent 接入与集群资产登记规范

当用户要求「在某个集群/主机上装一个 DoOps Agent」「把某个集群注册成集群资产」「接入新节点」时，严格遵循本规范。

## 一、核心边界与防越权红线（先判断，禁止盲目探索）

1. **严格区分管理员与普通用户权限**：
   - 签发 Agent 接入令牌（`DOOPS_AGENT_ENROLL_TOKEN`）、签发隧道 Agent 令牌、登记集群/机器台账均属于**仅平台管理员**的控制面操作，不在当前节点 Agent 的工具范围内。
   - 若当前会话为普通用户（无平台管理员权限），直接说明需由平台管理员在控制面操作，不得引导其尝试绕过鉴权或探测未授权目标。
2. **严禁跨集群/跨目标复用凭据与泄露令牌**：
   - 严禁将当前集群的 `kubeconfig`、`ServiceAccount` 或 `DOOPS_AGENT_ENROLL_TOKEN` 复用到另一套集群或另一个 `cluster/instance`；每个目标必须独立签发专属接入令牌。
   - 严禁在命令行参数、工单、日志或对话回复中输出任何 `enrollment_token`、隧道令牌或 SSH 凭据明文。
3. **严禁反向拆解自身容器来猜安装方式**：不要执行 `kubectl get deploy/doops-agent-*`、`kubectl get deploy/doops-web`、`kubectl get deploy/doops-gateway`、读取 `last-applied-configuration`、猜测 `*-enroll` Secret 或探测 `42222`/`3000` 端口来拼凑安装命令。
4. **先查平台已有资产（最多 1 次检索，严守授权范围）**：先调用 `mcp_doops_inventory_search` 核对当前用户可见范围内目标集群/主机是否已存在、是否已有在线 Agent 及绑定凭据名；严禁越出授权范围猜测或探测未授权主机 IP。

## 二、标准接入流程

### 场景 A：新 Kubernetes 集群接入 DoOps Agent（如 `portal-k8s`）

1. **在控制面签发接入令牌并生成安装命令**：
   - 控制台入口：**平台管理 → 首次接入**（或左侧 **扩展与交付 → 首次接入**），选择 **Kubernetes 集群** 模式。
   - 填写唯一的 `cluster` 与 `instance` 名称（例如 `cluster=portal-k8s`、`instance=admin`），由控制面签发专属 `DOOPS_AGENT_ENROLL_TOKEN` 并自动生成标准安装命令（包含平台 Gateway 地址 `wss://<gateway-host>/v1/agent/ws`、受核验的 `doops-agent` 镜像与 Helm values）。
2. **在目标集群执行 Helm 安装**（必须是目标集群的 `kubeconfig`，切勿误装到当前集群）：
   - 标准 Chart：`backend/deploy/helm/doops-agent`（或控制台「首次接入」生成的一键命令）：
     - `helm upgrade --install doops-agent-<instance> <chart> -n doops --create-namespace ...`
   - 等待 `doops-agent` Pod `1/1 Running` 并在控制台 **监控中心 → Agent 连接与用量** 看到新目标上线且状态为已注册（`ENROLLED=YES`）。
3. **登记为集群资产**：
   - 在控制台 **资产台账 → 集群资产** 点击「新增集群」，关联刚刚上线的 Agent 目标（`cluster/instance`），自动发现命名空间并补全环境/负责人信息。

### 场景 B：独立 Linux 主机 / Docker 容器接入 DoOps Agent

1. 在控制台 **平台管理 → 首次接入** 选择 **Linux 主机 / Docker 容器** 模式，填写 `cluster` / `instance` 并签发 `DOOPS_AGENT_ENROLL_TOKEN`。
2. 在目标宿主机执行控制台生成的 `docker run`（或 `bootstrap-host-agent.sh`）命令。
3. 在 **监控中心 → Agent 连接与用量** 确认上线，并在 **资产台账 → 机器资产** 关联该主机与目标 Agent。

## 三、跨主机排查边界（如查远端 NFS / 业务机磁盘）

1. 用户问某台具体 IP/主机（例如另一套集群的 NFS 节点）是否磁盘满时，先用 `mcp_doops_inventory_search` 查该机器的台账元数据（所属系统/集群、IP、标签、绑定的 SSH 凭据名与关联 Agent）。
2. 如果该机器**不是**当前 Agent 所在宿主机，且当前会话未物化对应 SSH 凭据：
   - **严禁**在容器内反复尝试 `ls /root/.ssh`、`ssh root@<ip>`、`ping` 或 `showmount`；
   - 直接告知已查清的机器归属、IP、监控最新采集水位与已绑定的受管 SSH 凭据名，并指引管理员在 **资产台账 → 机器资产** 对该机器点击「SSH 终端」或「巡检」（通过平台受管 SSH 凭据安全直连排查）。
