---
name: agent-onboard
description: 指导新 DoOps Agent 接入（K8s Helm / 独立 Linux 宿主机）与集群资产登记；禁反拆自身容器，已有 Agent 升级走 doops upgrade
---

# DoOps Agent 接入与集群资产登记规范

当用户要求「在全新集群/主机上初装 DoOps Agent」「把新集群注册成集群资产」「接入新节点」时，严格遵循本规范。
**反触发边界**：已有 Agent 升级或故障恢复走上层 `doops upgrade`（独立控制器 Job，见 `BUILD_DEPLOY_SOP.md`，严禁重跑初装覆盖或从 Agent 自身进程替换自身）；运维侧 CLI/Skill 安装走 `backend/scripts/install.sh`；普通业务应用部署走 `k8s` / `vm-deploy`。

## 一、核心边界与防越权红线（先判断，禁止盲目探索）

1. **严格区分管理员与普通用户权限**：
   - 签发 Agent 接入令牌（`DOOPS_AGENT_ENROLL_TOKEN`）、签发隧道 Agent 令牌、登记集群/机器台账均属于**仅平台管理员**的控制面操作，不在当前节点 Agent 的工具范围内。
   - 若当前会话为普通用户（无平台管理员权限），直接说明需由平台管理员在控制面操作，不得引导其尝试绕过鉴权或探测未授权目标。
2. **严禁跨集群/跨目标复用凭据与泄露令牌**：
   - 严禁将当前集群的 `kubeconfig`、`ServiceAccount` 或 `DOOPS_AGENT_ENROLL_TOKEN` 复用到另一套集群或另一个 `cluster/instance`；每个目标必须独立签发专属接入令牌。
   - 严禁在命令行参数（如 `-enroll-token` 或 Helm `--set`）、工单、日志或对话回复中输出任何 `enrollment_token`、隧道令牌或 SSH 凭据明文；一律通过 K8s Secret（`gateway.enrollmentTokenSecret`）或 `0600` 令牌文件注入。
3. **严禁反向拆解自身容器来猜安装方式**：不要执行 `kubectl get deploy/doops-agent-*`、`kubectl get deploy/doops-web`、`kubectl get deploy/doops-gateway`、读取 `last-applied-configuration`、猜测 `*-enroll` Secret 或探测 `42222`/`3000` 端口来拼凑安装命令。
4. **先查平台已有资产（最多 1 次检索，严守授权范围）**：先调用 `mcp_doops_inventory_search` 核对当前用户可见范围内目标集群/主机是否已存在、是否已有在线 Agent 及绑定凭据名；严禁越出授权范围猜测或探测未授权主机 IP。

## 二、标准初装接入流程（仅限全新目标，严禁覆盖已有 Agent）

### 场景 A：新 Kubernetes 集群接入 DoOps Agent

1. **准备接入标识、Enrollment Token 与受限权限 Helm Values**：
   - 确定全局唯一的 `cluster` 与 `instance` 名称（例如 `cluster=portal-k8s`、`instance=admin`），以及经核验的不可变镜像 digest（`image.digest`）。
   - Gateway 接入地址使用根地址 `https://<gateway-host>` 或 WebSocket 路径 **`wss://<gateway-host>/v1/agent/connect`**（Agent 仅接受根路径或 `/v1/agent/connect`，其它路径会被直接拒绝）。
   - 控制台 **平台管理 → 首次接入** 提供接入步骤说明与 **「K8s 受限权限 Helm Values 生成器」**（生成按命名空间 RBAC 隔离的 `values.yaml` 片段）；**控制台页面不会直接签发或显示明文接入令牌**。生产环境由平台管理员经控制面签发目标专属 `DOOPS_AGENT_ENROLL_TOKEN`，在目标集群创建 K8s Secret 并通过 `gateway.enrollmentTokenSecret` 挂载至 `/run/secrets/doops-enrollment/token`。
2. **在目标集群按审查后的 GitOps / Helm 流程初装**（确认切换至目标集群 `kubeconfig`，切勿误装到当前集群）：
   - 标准 Chart：`backend/deploy/helm/doops-agent`，配合审查后的 `-f values.yaml`（设置 `kubeconfig.source=serviceAccount`、`gateway.enrollmentTokenSecret` 与固定 `image.digest`）执行 `helm upgrade --install`。
   - **安装验收**：确认目标 Pod `1/1 Running` 与实际 `imageID`，在控制台 **监控中心 → Agent 连接与用量** 确认目标在线且状态显示「已注册」，并由上层 CLI 核验 `doops targets --target <t>`（`ENROLLED=YES`）与 `doops capabilities --target <t>`。
3. **登记为集群资产**：
   - 在控制台 **资产台账 → 集群资产** 点击 **「登记待接入集群」** 预登记，或点击 **「从 Agent 导入」**（普通用户为「从 Agent 发现」）关联刚刚上线的 Agent 目标（`cluster/instance`）并自动发现命名空间。

### 场景 B：独立 Linux 宿主机接入 DoOps Agent（Ubuntu / Debian）

1. **无控制台自动 `docker run` 向导**：独立宿主机初装使用仓库标准脚本 `backend/scripts/bootstrap-host-agent.sh`（会在目标机生成 `/opt/doops-agent/compose.yaml` 与 mode `0600` 的 `/opt/doops-agent/enrollment.env`，不暴露宿主机端口或 Docker socket，且遇到已有 `/opt/doops-agent` 会拒绝覆盖）。
2. 在目标宿主机以 root 执行（先将管理员签发的 `DOOPS_AGENT_ENROLL_TOKEN=...` 写入本地 `0600` 文件，严禁通过 CLI 参数传明文）：
   - 设置环境变量 `DOOPS_AGENT_IMAGE_REPOSITORY=<已发布镜像仓库>`；
   - 运行 `bash backend/scripts/bootstrap-host-agent.sh --version vX.Y.Z --gateway https://<gateway-host> --cluster <cluster> --instance <instance> --enroll-token-file /root/agent-enrollment.env`。
3. 在 **监控中心 → Agent 连接与用量** 确认上线（「已注册」），并在 **资产台账 → 机器资产** 关联该主机与目标 Agent。

## 三、跨主机排查边界（如查远端 NFS / 业务机磁盘）

1. 用户问某台具体 IP/主机是否异常时，先用 `mcp_doops_inventory_search` 查该机器的台账元数据（所属系统/集群、IP、标签、绑定的 SSH 凭据名与关联 Agent）。
2. 如果该机器**不是**当前 Agent 所在宿主机：
   - 若已绑定受管 SSH 凭据且当前会话提供 `mcp_doops_ssh_exec`，直接经受审计的 `mcp_doops_ssh_exec` 只读排查；
   - 若未绑定 SSH 凭据或无 `mcp_doops_ssh_exec` 能力，**严禁**在容器内反复尝试 `ls /root/.ssh`、`ssh root@<ip>`、`ping` 或 `showmount`；直接告知已查清的机器归属、IP、监控最新采集水位与凭据状态，并指引管理员在 **资产台账 → 机器资产** 绑定凭据后通过「SSH 终端」或「巡检」排查。
