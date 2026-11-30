---
name: 远程主机只读 SSH 巡检 Skill
description: 对指定远程 Linux 主机执行只读资源与安全基线巡检（通过统一纯 Go SSH 内核与受管密码/台账凭据）
---

# 远程主机只读 SSH 巡检 Skill

## 执行形态（如实声明，不伪造采集结果）
- **AI 驱动、无确定性脚本**：本包不提供 `scripts/`，也不声明 `entrypoint`；由 AI 按下面的契约组织只读检查序列。
- **能力依赖说明**：平台受管 SSH 通道为 `doops_ssh`（纯 Go `crypto/ssh` 内核，支持通过受管凭据 `credential_ref` 或机器台账 `machine_id` 直接进行密码、keyboard-interactive 或可选私钥认证，**不要求目标机预配 SSH 公钥**）。当前 `doops_ssh` 属于 clientCallable 通道，默认不在只读 AI 工具白名单（白名单当前仅 `mcp_doops_k8s_read`、`mcp_dosql_read`）。
- 结论：在父会话或平台向当前 AI 会话授予 `doops_ssh` 通道前，应如实上报能力缺口，而不是伪造采集结果。

## 受管 SSH 通道怎么走（唯一合法路径）
1. 平台唯一受管 SSH 通道是 `doops_ssh`（支持 `machine_id` 台账密码或 `credential_ref` 受管凭据，无需公钥）；由父会话或平台显式授权后调用。
2. 授权生效后严格走受管通道：禁止把明文密码或私钥写进命令行参数、提示词、日志或巡检产物。

## 通道不可用时的退化分支（不伪造）
- 通道未授权或目标不可达时，`status` 取 `warning`（无法采集/依赖缺失）或 `critical`（确知目标异常），并在 `checks` 中写入显式缺口：`id=managed_ssh_channel`、`name=受管 SSH 通道`、`category=capability`、`status=warning`、`value=unavailable`；`detail` 说明缺哪一步（例如「`doops_ssh` 未加入当前会话 AI 可见白名单，或目标未绑定台账/受管凭据」）以及如何授予。
- 此时 `metrics` 留空，不做任何估算。
- **为什么不用 `status=skipped`**：spec §4.1 的 `status` 枚举只有 `pass|warning|critical`，`skipped` 已被取消；缺口统一用 `warning` 加 `checks[].detail` 表达。

## 目标自述
- 若环境提供 `DOOPS_TARGET_CLUSTER` / `DOOPS_TARGET_INSTANCE`，产物应带 `target: {cluster, instance}`；缺失取 `null`，不得编造。

## 只读约束
1. 通过 `doops_ssh` 受管通道（支持受管密码、台账密码或已有免密通道，不要求公钥、不强制 `BatchMode=yes`）只读检查目标的 CPU、内存、磁盘、运行时间与内核安全基线。
2. 禁止写入远程文件、禁止在提示词或产物中输出任何明文密码或私钥。
3. 目标不可达或认证失败时必须显式报错并给出原因（`status` 取 `warning`/`critical` 并在 `checks` 说明），禁止伪造数据或静默返回空结果。

## 输出格式要求
输出简明 Markdown 报告，并附一个 JSON 代码块，含 `status`（仅 `pass|warning|critical`）、`summary`、`metrics`（数组：`key/label/value/unit/status`）与 `checks`（数组：`id/name/category/status/value/detail`）。
