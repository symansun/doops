---
name: doops-server
description: |
  用 doops CLI 通过 doops-gateway 操作已注册的 doops-agent 目标：exec / k8s / ssh 执行、ask 诊断与
  --apply 发布、doops sql、doops skill run、doops web、search / asset / machines / monitor、文件、
  凭据、admin 与 Agent 升级。当用户要在已注册的集群、实例或主机上查看状态、排查故障、发布或变更时
  使用；不用于本机开发、未纳管主机直连或 Gateway 自身部署（scripts/deploy-gateway.sh）。
---

## 适用场景

doops 是 AI Agent 的运维执行通道：Gateway 负责身份、target 授权和审计，目标 Agent 执行实际的
Kubernetes / Helm / Shell / 数据库操作并返回实时证据。本文件只放红线、命令选择和文档导航。

| 主题 | 文档 |
| :--- | :--- |
| 安装与接入 | `docs/CLUSTER_INSTALL_GUIDE.md` |
| 日常命令、用户与凭据 | `docs/DOOPS_USAGE_GUIDE.md` |
| 业务发布（`ask --apply`、Helm 资产） | `docs/NATURAL_LANGUAGE_DEPLOYMENT.md` |
| 凭据生命周期与错误类别 | `docs/CREDENTIAL_RESOURCES.md` |
| Agent / Gateway 发布与回滚 | `docs/BUILD_DEPLOY_SOP.md` |
| 执行生命周期、并发、取消 | `docs/DOOPS_GATEWAY_TUNNEL.md` |
| HTTP / WebSocket API | `docs/DOOPS_API_GUIDE.md` |
| 模型与 ask 配置 | `docs/MODEL_STANDARDS.md` |
| 物理机 / 宿主机检查 | `docs/PHYSICAL_HOST_ACCESS.md` |
| 控制面资产与监控维护 | `docs/ASSET_MAINTENANCE_GUIDE.md` |
| Web 控制台 | `docs/DOOPS_WEBUI.md` |

安装脚本把本文件与 `backend/docs/*.md` 装进项目与全局 `.agent/skills/doops/`，勿直改副本，范围见
[集群安装指南](docs/CLUSTER_INSTALL_GUIDE.md)。

## 红线

- 只用 `~/.local/bin/doops`，访问 Gateway 或 Agent 都带 `-session <name>`（自取合法名字，无需预创建，同
  工作区复用原名，`pull` 必须用已有 session，省略时自动生成）；控制面 HTTP 不消费它。
- 只接受 Gateway target：无直连、SSH target 或按 target 保存的 token；登录态按 Gateway URL 共享，
  target 配置只存路由；不可见可能是离线或缺精确 grant，不能断言集群宕机。
- 凭据 payload 只走 stdin，不进入参数、prompt、日志、文档、提交或工作区；运行时只传
  `--credential <resource-name>`，只要求该 target 的 grant；已有 Secret 用
  `credential configure --from-secret` 导入，不让 `exec` 输出密码；签发 token、建用户输出的秘密存
  `0600` 文件且不读回对话，无私密交付位置就不签发，不 SSH 改 Gateway DB。
- 等 RPC 实际终态；取消 ACK、超时或断连缺终态时报 `outcome_unknown`，不自动重放 mutation，不宣称成功。
- `ask` 的文字回答是模型摘要，不是状态证据：release、Deployment、Pod 状态以 `exec` / `k8s` 回读为准。
- 诊断 `ask` 写明只读；用户明确要求的操作直接执行，`--apply` 传递变更意图，不重复索要确认；出错后
  回读回执与目标状态，在既有授权内修正（见 `docs/NATURAL_LANGUAGE_DEPLOYMENT.md`）。
- 进 K8s Agent 节点只走 `exec` 里的 `nsenter`（`hostAccess.enabled=true`），不用 `kubectl exec`、
  `docker exec` 或直连 `42222`，`hostNetwork` 关闭、`/host` 只读（见 `docs/PHYSICAL_HOST_ACCESS.md`）；
  嵌套 SSH 用 `doops ssh` 或原生 `exec`，禁止内联凭据。
- 文件只走 `read` / `write` / `push` / `pull`，不用 base64、tar 或分片；`pull` 会 `reset --hard` Git
  目标，必须用新目录。
- 长任务用 `exec --bg`，不在 `exec` 里用 `&`、`nohup`、`setsid`。
- 维护 DoOps 控制面资产与监控走 `doops asset` / `doops search` / `doops machines` / `doops monitor`（复用 Gateway 登录态、不消费 `-session`，严禁将 Gateway Token 下发至目标机）；删改站点先定位归属业务系统并 `--dry-run` 预演，仅摘除目标网站而不误删整套系统，写后核对回读并按需触发复检（见 `docs/ASSET_MAINTENANCE_GUIDE.md`）。
- Agent 不能从自身进程替换承载它的 workload，升级由独立控制器完成；镜像构建与 Agent / Gateway 发布
  见 `docs/BUILD_DEPLOY_SOP.md`，不是业务 Helm 发布的准入条件。
- 禁止未经用户确认直接在 DoOps Agent 自身容器/运行环境内安装软件或部署业务服务：动手前必须先向用户确认用途仅为临时测试、告知 DoOps Agent 会定期升级并清理容器内本地部署与数据，并引导采用最佳实践部署（K8s 独立命名空间 Helm/Deployment + PVC，或独立业务服务器 Docker Compose / systemd，见 `docs/DOOPS_USAGE_GUIDE.md`）。

## 核心流程

1. 接入登录：`doops login --gateway <gateway-url>`（密码终端隐藏输入，或 `--token-stdin` 导入 token），
   再 `doops list` 选实际路由名。
2. 只读诊断：先 `exec` / `k8s` 取确定性证据，再用写明只读的 `ask` 归纳。
3. 发布并回读：`ask --apply` 的 `--msg` 写明 target、release、namespace、chart 与验收条件；收到回执后
   回读实际状态。
4. 凭据配置与预检：`credential configure` 版本输入走 stdin；依赖受管凭据的开发任务先跑
   `credential preflight --manifest .agent/doops-credentials.yaml`。

`doops guide <onboard|diagnose|release|credential|assets|upgrade|user|files>` 打印顺序命令；失败时核对
`next:` 的前提与授权，它不扩大授权，也不允许重放结果未知的变更。

## 命令选择

| 需求 | 命令 |
| :--- | :--- |
| 路由 / 准入 | `doops list [--status]`；`doops sync --target <t> [--prune]`；`doops targets --target <t>` |
| 能力与身份 | `doops capabilities --target <t> --require structuredSSH\|nativeSSH\|executionLifecycle\|managedSudo`；`doops version` |
| 全局检索 | `doops search --target <t> [--kinds <kinds>] [--q <query>]`（全局授权范围内检索机器/系统/网站/集群/数据库/镜像/仓库/凭据元数据） |
| 确定性命令 | `doops -session <s> exec [--raw] [--sudo] --target <t> --cmd '<cmd>'`（含授权内原生 `kubectl` / `helm`） |
| 结构化 K8s | `doops -session <s> k8s --target <t> get pods -n <ns> -l <selector>`；`doops -session <s> k8s --target <t> helm status <release> -n <ns>` |
| 节点与机器 | `doops -session <s> info --target <t>`；`doops machines --target <t> [--tag <tag>]`；`doops machines delete --target <t> --id <asset-id> [--dry-run]` |
| 控制面资产 | `doops asset system list --target <t> [--url <url>]`；`doops asset system website-remove --target <t> --url <url> [--id <asset-id>] [--dry-run]`；`doops asset catalog list --target <t> --kind database\|image\|repository` |
| 声明式同步 | `doops export --target <t> [--out-dir <dir>]`；`doops diff --target <t> -f <dir>`；`doops apply --target <t> -f <dir> [--dry-run]`（含零明文 `Credential` 元数据、机器、业务系统、资源目录与定时计划） |
| 监控与复检 | `doops monitor overview --target <t>`；`doops monitor runs get --target <t> --id <run-id> [--failed-only]`；`doops monitor runs trigger --target <t> --skill <slug> --bound-target <cluster>/<instance> [--wait]`；`doops monitor schedule export --target <t> [--out <file>]`；`doops monitor schedule apply --target <t> -f <file> [--dry-run]`；`doops monitor schedule toggle --target <t> --id <id> --enabled true\|false [--dry-run]` |
| 嵌套 SSH | `doops -session <s> ssh --target <t> (--host <user@host> [--credential <name>]\|--machine <asset-id>) [--sudo] -- <cmd>` |
| 诊断分析 | `doops -session <s> ask --target <t> --msg '只读检查 <对象与问题>，禁止变更'` |
| 已审核的应用计划 | `doops -session <s> ask --target <t> --apply --application-plan plan.json [--credential <name>...]`，字段见 `docs/NATURAL_LANGUAGE_DEPLOYMENT.md`。与 `--msg` 互斥，核对执行回执和运行版本。 |
| 业务发布 | `doops -session <s> ask --target <t> --apply [--credential <name>...] --msg '<facts>'` |
| DoSql 数据库 | `doops -session <s> sql --target <t> --credential <name> --mode inspect\|explore\|query\|execute\|migrate\|schema_diff [--engine auto\|mysql\|postgres\|mongodb] [--sql '<sql>'] [--file <path>] [--dir <path>] [--dry-run]`（`--mode inspect` 可省略 `--credential`） |
| Skill 脚本 | `doops -session <s> skill run --target <t> --skill <slug> --script <scripts/...> [--credential KEY=<name>] [--env KEY=VAL] [--timeout <sec>] [--json] [-- <args...>]` |
| 网站 / Nginx | `doops -session <s> web --target <t> --mode check\|plan\|apply --request '<req>'` |
| 文件 | `doops -session <s> read [--storage gateway] --target <t> --path <file>`；`doops -session <s> write [--storage gateway] --target <t> --path <file> --file <local>`；`doops -session <s> push --target <t> --src <dir>`；`doops -session <existing-session> pull --storage gateway --target <t> --dest <new-dir>`（`read`/`write` 默认 COS，加 `--storage gateway` 直接读写 session 工作区） |
| 长任务 | `doops -session <s> exec --bg --target <t> --cmd '<cmd>'`；`doops task list --target <t>`；`doops task status --target <t> --id <audit-id>`；`doops task stop --target <t> --id <audit-id>` |
| OCI 镜像 | `doops image -h`；`doops registry sync -h` |
| 凭据 | `doops credential list --target <t>`；`doops -session <s> credential configure --target <t> --id <id>`；`doops -session <s> credential preflight --manifest .agent/doops-credentials.yaml` |
| 管理 | `doops admin user list --target <t>`；`doops admin token list --target <t>` |
| Agent 升级 | `doops -session <s> upgrade --target <t> --image <ref> [--dry-run]`；`doops -session <s> upgrade --target <t> --rollback` |

## 故障入口

- 认证：`401` 且 `code=gateway_auth_*` 按 `docs/DOOPS_API_GUIDE.md` 分类，`*_enrollment_auth_failed`
  是 enrollment token 问题，裸 `401` 不归因于受管凭据；`403` 是权限不足。
- 报错都是 `错误码: 原因`：Helm 发布类见 `docs/NATURAL_LANGUAGE_DEPLOYMENT.md`，`credential_*` 与
  preflight 失败见 `docs/CREDENTIAL_RESOURCES.md`，`doagent_apply_tool_failed` 是工具自身失败；遇
  `blocked_command(rule)` 停止并按 `next:` 处理。
- `ask --apply` 无可信 mutation 证据：查 Agent 是否注册 `mcp_doops_helm` 及 attestation；
  `execution_outcome_unknown` 不重放 mutation，先去 target 核对。
- target 不可见、`busy=true` 或 `push` / `pull` 失败：先核对 target 在线、session 工作区与 grant；
  `busy=true` 是 Agent 自升级占用该 target。
