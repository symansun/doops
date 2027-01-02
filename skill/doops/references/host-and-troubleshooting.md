# 宿主机访问、文件存储与执行故障处置卡

> 完整参数见 `doops exec -h`、`doops ssh -h`、`doops push -h`、`doops pull -h`。

## 1. K8s 宿主机与跨主机访问

- **进入 K8s Agent 所在节点**：目标启用 `hostAccess.enabled=true` 即显式开放经受审计 `doops exec` 内的 `nsenter` 进入所在宿主机，允许执行排查及用户明确授权的宿主/控制面本地运维（严禁打印/外泄密文）；若目标需隔离宿主机访问，应在部署时关闭 `hostAccess.enabled=false`，不对已开放的 `hostAccess` 二次加码禁止。禁 `kubectl exec`、`docker exec` 或直连 `42222` 绕过审计；标准 Agent 保持 `hostNetwork=false`、`/host` 只读。
- **单次生效**：`nsenter` 不持久化会话；每次宿主命令均带 `nsenter -t 1 -m -u -i -n -- ...`，进入前校验 `/host` 与 PID 1 mount namespace，不拿容器 hostname 当宿主证据。
- **访问其他纳管主机**：用 `doops ssh --target <t> (--host <u@h> [--credential <name>] | --machine <asset-id>) [--sudo] -- <cmd>`，禁内联密码或私钥。

## 2. 文件传输与 `--storage` 默认陷阱

| 命令 | 默认 `--storage` | 关键规则 |
| :--- | :---: | :--- |
| `push` | `cos` | 默认经 COS 同步到 `/root/ws/<session>`；无 COS 或走 Git 隧道加 `--storage gateway` |
| `pull` | `cos` | 默认拉 COS 历史快照；**拉远端刚生成文件必加 `--storage gateway`**；会硬重置目标目录，必用全新空目录且显式传已有 `-session` |
| `read` / `write` | `cos` | 默认返回 COS 预签名链接；**直接读写远端 session 工作区小文本必加 `--storage gateway`**，`--path` 仅接受相对路径（禁绝对路径与 `..`） |
| `clean` | — | 清理 `/root/ws/<workspace>`；省略 `--workspace` 必显式传 `-session` |

## 3. 执行故障与终态判定

- **`execution_outcome_unknown`**：取消 ACK、断连、超时或输出排空超时致终态未知。**只读可重试；任何变更操作禁止自动重放**，先只读核对目标实际状态。
- **`blocked_command(rule)`**：命中安全拦截策略。立即停止，保留规则与 `next:` 提示，禁止编码/换壳绕过。
- **`busy=true` / `doagent_prompt_busy`**：`busy=true` 为 Agent 自升级占用；`doagent_prompt_busy` 为远端 AI 队满，用 `doops targets --target <t> --admission` 查队头占用，勿盲目重试。
- **脚本管道解析**：`exec`/`ssh`/`k8s` 加 `--raw`（或 `--quiet`）抑制横幅与心跳，保持 stdout 纯净；错误与 `-verbose` 走 stderr。
- **SQL 远端路径**：`doops sql` 的 `--file`/`--dir` 指向**目标 Agent 路径**（如先 `push` 后传 `/root/ws/<session>/...`），非本机路径。
- **标准化退出码**：`0` 成功、`1` 远端/运行时失败、`2` 参数错误、`3` 未登录或令牌失效（`401`）、`4` 权限/策略拒绝（`403`）、`5` 目标离线（`503`）、`130` 信号分离/中断。
- **退出码处置**：`3` 重新 `doops login --gateway <url>`，`5` 用 `doops list --status` 核查目标状态，`130` 视同 `execution_outcome_unknown` 禁止自动重放写操作。
