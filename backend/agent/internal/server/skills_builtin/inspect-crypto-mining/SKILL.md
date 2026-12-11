---
name: 集群与主机挖矿行为安全巡检 Skill
description: 只读扫描 Agent 主机挖矿进程、异常临时进程、代理线索、SSH 基线和待更新补丁，不依赖大模型
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 集群与主机挖矿行为安全巡检 Skill

## 目的与边界
- 查什么：挖矿进程与异常临时进程、代理与穿透线索、SSH 基线、待更新补丁。
- **本包是 `host-security` 的精简旧分叉**：矿工特征库更少，不含参数 / 矿池域名 / RandomX / GPU 矿工检测。需要全面检测时使用 `host-security`；本包仅为兼容已有计划而保留。
- 不做什么：严格只读；不终止进程、不改配置、不读取或输出凭据。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，不调用大模型。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_CHECK_PROXY` | 布尔 | `true` | 关闭后 `crypto.proxy` 值为「已跳过」 |
| `DOOPS_INPUT_CHECK_UPDATES` | 布尔 | `true` | 关闭后 `crypto.updates` 值为「已跳过」 |
| `DOOPS_INPUT_SENSITIVITY` | `standard` \| `strict` | `standard` | `strict` 额外记录从 `/tmp`、`/dev/shm` 启动的进程与 SSH 密码登录 |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `crypto.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `crypto.mining` | 挖矿与异常临时进程扫描 | 无线索 | 有线索，或 `ps` 不可用 | 任一线索严重度为 `critical` | `warning` 并写明原因 |
| `crypto.proxy` | 违规代理与穿透检测 | 无线索，或已关闭 | 有线索 | 任一线索严重度为 `critical` | — |
| `crypto.ssh` | SSH 加固配置基线 | 无缺口 | 有缺口 | — | — |
| `crypto.updates` | 待更新系统补丁 | 待更新包 < 10，或已关闭 | ≥ 10 | ≥ 50 | 写明原因 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `crypto_risk_total` | 项 | 风险项合计 | KPI、趋势 |
| `crypto_mining_suspects` | 个 | 疑似挖矿进程数 | KPI、趋势 |
| `crypto_proxy_suspects` | 条 | 违规代理线索数 | 趋势 |
| `crypto_ssh_issues` | 项 | SSH 基线缺口数 | 完整报告 |
| `crypto_pending_updates` | 个 | 待更新软件包数 | KPI、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`applied_inputs`、`metrics[]`、`checks[]`、`charts[]`、`findings[]`。

## 失败与降级
缺 `python3` 只输出 `crypto.python3`（`warning`）；`ps` 或包管理器不可用时对应检查项 `warning` 并写明原因，不补 0。

## 页面呈现
「挖矿与主机安全指标」KPI；「风险明细」`findings[]`；「只读扫描明细」`checks[]`；「风险分类分布」`charts[]`；「挖矿与主机安全风险趋势」；「完整挖矿安全巡检报告」。

## AI 分析规则
只引用本次 `findings[]` 与 `checks[]`；不确定时说明「线索，需人工确认」；禁止执行终止进程或修改配置。
