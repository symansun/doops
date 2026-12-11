---
name: 主机安全与合规治理 Skill
description: 只读巡检挖矿与临时目录可疑进程、违规代理/内网穿透、SSH 加固基线与待更新安全补丁，支持灵敏度与分项开关
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 主机安全与合规治理 Skill

## 目的与边界
- 查什么：挖矿与异常临时目录进程（含 GPU 矿工）、违规代理 / 内网穿透线索、SSH 加固基线、待更新安全补丁。这是**综合体检**包。
- 与专项包的分工：只想深查代理用 `inspect-proxy-evasion`；只想盘点补丁与组件版本用 `inspect-package-vuln`；`inspect-crypto-mining` 是本包的精简旧分叉（特征库更少、无参数 / 矿池 / GPU 矿工检测），新场景优先用本包。
- 不做什么：严格只读；不终止进程、不改配置、不读取或输出凭据；进程只输出短名，不输出完整命令行。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，不依赖模型。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_CHECK_PROXY` | 布尔 | `true` | 关闭后 `sec.proxy` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_CHECK_UPDATES` | 布尔 | `true` | 关闭后 `sec.updates` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_SENSITIVITY` | `standard` \| `strict` | `standard` | `strict` 额外把从 `/tmp`、`/dev/shm` 启动的进程、以及 SSH `PasswordAuthentication yes` 记为线索；其他取值回落 `standard` |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `sec.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `sec.mining` | 挖矿与异常临时进程扫描 | 无线索 | 有线索，或 `ps` 不可用 | 任一线索严重度为 `critical` | `ps` 不可用时 `warning` 并写明原因 |
| `sec.proxy` | 违规代理与穿透检测 | 无线索，或已关闭 | 有线索 | 任一线索严重度为 `critical` | — |
| `sec.ssh` | SSH 加固配置基线 | 无缺口，或未安装 `sshd` | 有缺口（`PermitRootLogin yes`；`strict` 下含 `PasswordAuthentication yes`） | — | — |
| `sec.updates` | 待更新系统补丁 | 待更新包 < 10，或已关闭 | ≥ 10 | ≥ 50 | 包管理器不可查询时写明原因 |

挖矿判定依据：已知矿工进程名；参数含 `stratum` / 矿池域名 / `--donate-level` / `--randomx` / `--algo` 等特征；CPU 持续高占用（单核 / 双核机器 ≥ 85%，更多核 ≥ 150%）且运行时间超过下限；RandomX 锁定内存或大页异常；GPU 矿工（利用率 ≥ 85% 且显存占比 ≤ 5% 或 ≤ 512 MiB）。

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `sec_risk_total` | 项 | 风险项合计 | KPI（≥ 1 告警、≥ 3 严重）、趋势 |
| `sec_mining_suspects` | 个 | 疑似挖矿进程数 | KPI（≥ 1 严重）、趋势 |
| `sec_proxy_suspects` | 条 | 违规代理线索数 | KPI（≥ 1 告警、≥ 2 严重） |
| `sec_ssh_issues` | 项 | SSH 基线缺口数 | KPI（≥ 1 告警） |
| `sec_pending_updates` | 个 | 待更新软件包数 | KPI（≥ 10 告警、≥ 50 严重）、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`applied_inputs{CHECK_PROXY,CHECK_UPDATES,SENSITIVITY}`、`metrics[]`、`checks[]`、`charts[]`（风险分类分布）、`findings[]`（按根因归并的风险发现）。

## 失败与降级
- 缺 `python3`：只输出 `sec.python3`（`warning`）。
- `ps` / 包管理器不可用：对应检查项 `warning` 并写明原因，指标不补 0。

## 页面呈现
- 「安全态势概览」KPI；「安全风险发现清单（根因归并）」`findings[]`；「安全检查明细」`checks[]`；「安全风险分类统计」`charts[]`；「安全风险历史趋势」；「完整安全巡检报告」。

## AI 分析规则
只引用 `findings[]` 与 `checks[]` 中的进程短名、PID 与原因；区分「确认」（严重）与「线索」（告警）；处置建议只给只读溯源与人工确认步骤，禁止直接终止进程或修改配置。
