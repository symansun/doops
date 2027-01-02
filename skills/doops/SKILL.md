---
name: doops
description: |
  本机 DoOps CLI（~/.local/bin/doops）运维入口，经 doops-gateway 对已注册的远端集群、实例或主机执行确定性排查、受控发布、数据库与站点运维、资产监控治理及凭据/账号管理。仅用于已纳管 Gateway 目标；不用于本机开发、未纳管主机直连或 Gateway 自身部署。
---

## 分层与路由原则

- **本地层（当前）**：通过 `~/.local/bin/doops` 经 Gateway 发起操作；完整参数与默认值以各子命令 `-h` 为准。
- **远端层**：目标节点内置或平台同步的云上 Skill 与内部工具仅由远端运行时消费，客户端只能经 `doops skill run`（确定性脚本）或 `doops ask`（云上 AI 推理）触发；严禁在本机读取远端 Skill 目录或把远端内部工具名当本地命令执行。
- **确定性优先**：已知命令、状态回读、数据库与控制面维护优先走确定性 CLI；探索性多步排障、应用交付走 `doops ask`（`doops web` 同样是云上 AI 会话封装）。

## 红线

- 只用 `~/.local/bin/doops`；执行类 `-session <s>` 省略自动生成（`pull`、未传 `--workspace` 的 `clean`、`credential preflight` 必须显式传入）；控制面 HTTP 命令不消费 `-session`。
- 登录态按 Gateway URL 共享；target 不可见可能是离线或缺精确 grant，勿直接断言集群宕机。
- 凭据明文仅走 stdin 或 `--from-secret`，禁入参数、prompt、日志与提交；运行时只传 `--credential <name>`，按 target grant 生效。
- 等 RPC 实际终态；取消 ACK、超时或断连缺终态报 `outcome_unknown`，绝不自动重放 mutation，先到目标核对现状。
- `ask` 文字输出只是模型摘要，release/Deployment/Pod 状态必须经 `exec` / `k8s` 回读核实；诊断 `ask` 须写明只读，`--apply` 已传递变更授权不重复追问。
- 文件仅走 `read`/`write`/`push`/`pull`（禁 base64/tar/分片）；默认 `--storage cos`，读写当前远端工作区加 `--storage gateway`（`read`/`write --storage gateway` 仅接受工作区相对路径）；`pull` 会重置目标目录，必须使用新目录。
- 长任务用 `exec --bg`，禁在 `exec` 内用 `&`/`nohup`/`setsid`；跨主机用 `doops ssh`（禁内联凭据）。
- 禁下发 Gateway Token 至目标机；资产/监控写操作先 `--dry-run`；禁在 `exec` 内自替换 Agent（走 `doops upgrade`）；未经确认禁在 Agent 自身容器内装包或常驻业务（容器随升级清理）。

## 命令路由

场景剧本：`doops guide <onboard|diagnose|release|credential|assets|upgrade|user|files>`；遇错按 `next:` 核对前提（不扩大授权、不重放 `outcome_unknown`）。

| 场景 | 入口命令（完整参数查子命令 `-h`） |
| :--- | :--- |
| 登录与路由 | `doops login --gateway <url>`；`doops list [--status]`；`doops sync [--target <t>] [--prune] [--dry-run]`；`doops targets --target <t> [--admission]`；`doops add -h`；`doops remove -h`；`doops logout -h` |
| 执行 / K8s / SSH | `doops exec [--raw] [--sudo] --target <t> --cmd '<cmd>'`；`doops k8s [--raw] --target <t> get pods -n <ns>`；`doops ssh [--raw] [--sudo] --target <t> (--host <u@h>\|--machine <id>) -- <cmd>` |
| 长任务 / 探测 / 历史 | `doops exec --bg --target <t> --cmd '<cmd>'`；`doops task list --target <t>`；`doops task status --target <t> --id <id>`；`doops task stop --target <t> --id <id>`；`doops info --target <t>`；`doops capabilities --target <t> --require structuredSSH`；`doops history --limit 50`；`doops check -h`；`doops version` |
| 云上 AI 诊断与发布 | 只读：`doops ask --target <t> [--skill <slug>] --msg '只读检查 <对象>，禁止变更'`；发布：`doops ask --target <t> --apply [--skill <slug>] --msg '<facts>'` 或 `doops ask --target <t> --apply --application-plan <file>`（支持重复 `--credential <name>`；普通 `ask` 支持 `--database-ref`/`--repo-ref`） |
| 数据库 / 脚本 / 网站 | `doops sql --target <t> --credential <name> --mode inspect\|explore\|query\|execute\|migrate\|schema_diff`（`--file`/`--dir` 为远端路径，`inspect` 与 `migrate --dry-run` 可省 `--credential`）；`doops skill list --target <t>`；`doops skill run --target <t> --skill <slug> --script <scripts/...> [--apply]`；`doops web --target <t> --mode check\|plan\|apply --request '<req>'`（云上 AI） |
| 文件与工作区 | `doops push [--storage gateway] --target <t> --src <dir>`；`doops -session <s> pull --storage gateway --target <t> --dest <new-dir>`；`doops read [--storage gateway] --target <t> --path <file>`；`doops write [--storage gateway] --target <t> --path <file> --file <local>`；`doops -session <s> clean --target <t>` |
| 资产 / 监控 / 审计 / GitOps | `doops search --target <t> [--q <kw>]`；`doops asset system list --target <t>`；`doops asset catalog list --target <t> --kind database`；`doops machines --target <t>`；`doops monitor overview --target <t>`；`doops monitor runs list --target <t>`；`doops monitor schedule list --target <t>`；`doops monitor rule list --target <t> --bound-target <c/i>`；`doops monitor alert-governance -h`；`doops audit list --target <t>`；`doops export --target <t>`；`doops diff --target <t> -f <dir>`；`doops apply --target <t> -f <dir> [--dry-run]` |
| 凭据 / 镜像 / 隧道 / 管理 / 升级 | `doops credential list --target <t>`；`doops credential grants\|versions --target <t> --id <id>`；`doops -session <s> credential configure --target <t> --id <id>`；`doops -session <s> credential preflight --manifest .agent/doops-credentials.yaml`；`doops image -h`；`doops registry sync -h`；`doops tunnel -h`；`doops admin user\|grant\|token\|instance\|proxy\|webhook -h`；`doops upgrade --target <t> --image <ref> [--dry-run]`（批量：`doops upgrade status --target <t>`） |

## 故障快查

- **认证**：`401` 按 `gateway_auth_*` 与 `*_enrollment_auth_failed` 分类，裸 `401` 不归因受管凭据；`403` 为缺少目标 grant 或管理员权限。
- **执行与阻塞**：遇 `blocked_command(rule)` 立即停止并按 `next:` 处理；`busy=true` 表示 Agent 正在自升级占用目标，勿并发重试；`ask --apply` 缺可信回执须以 `exec`/`k8s` 回读为准。

## 按需参考（仅命中对应任务时读取；人类完整手册见 Gateway `/docs`）

| 何时读取 | 参考文件 |
| :--- | :--- |
| 业务发布（`ask --apply` / `--application-plan`）或 Agent 单机/批量升级 | [references/deploy-and-upgrade.md](references/deploy-and-upgrade.md) |
| 凭据配置（新建/轮换/`--from-secret`/preflight）、管理员建号签发与认证排障 | [references/credentials-and-admin.md](references/credentials-and-admin.md) |
| 控制面资产安全删改（`website-remove`）、GitOps 同步与监控复检闭环 | [references/assets-and-monitor.md](references/assets-and-monitor.md) |
| K8s 宿主机 `nsenter`、存储模式边界、`outcome_unknown` 与常见排障 | [references/host-and-troubleshooting.md](references/host-and-troubleshooting.md) |
