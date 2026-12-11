---
name: GPU 算力治理 Skill
description: 只读巡检 NVIDIA GPU 卡数、利用率、显存占比、温度、功耗、ECC 错误与占卡进程，支持自定义温度与显存阈值
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# GPU 算力治理 Skill

## 目的与边界
- 查什么：NVIDIA GPU 的卡数、利用率、显存占比、温度、功耗、ECC 未纠正错误，以及占卡进程与矿工特征。
- 不做什么：只读；不终止占卡进程、不调整频率或功耗。没有 NVIDIA GPU 的节点不算故障，输出 `gpu.presence`（`pass`）并跳过阈值检查，不输出伪造的 0 值。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，依赖 `nvidia-smi`。

| 输入 | 类型 | 默认 | 范围 | 说明 |
|---|---|---|---|---|
| `DOOPS_INPUT_WARN_TEMP_C` | 数值 | `85` | 50–105 | 温度告警阈值；严重阈值 = 告警 + 7（上限 112） |
| `DOOPS_INPUT_WARN_MEM_PCT` | 数值 | `90` | 50–99 | 显存告警阈值；严重阈值 = max(告警 + 2, 98) |
| `DOOPS_INPUT_INCLUDE_PROCESSES` | 布尔 | `true` | — | 是否采集占卡进程短名 |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `gpu.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `gpu.probe` | GPU 驱动与工具探测 | 不出现 | `nvidia-smi` 执行异常 | — | 写明异常原因 |
| `gpu.presence` | GPU 设备检测 | 检出 0 张卡：跳过阈值检查 | — | — | `gpu_count` 输出 0，其余指标不输出 |
| `gpu.memory` | GPU 显存水位 | 最高显存占比 < 告警阈值 | ≥ 90%（默认） | ≥ 98% | — |
| `gpu.temperature` | GPU 温度监控 | 最高温度 < 告警阈值 | ≥ 85°C（默认） | ≥ 92°C | — |
| `gpu.ecc` | GPU ECC 硬件健康 | 未纠正 ECC 错误 = 0 | — | 未纠正 ECC 错误 > 0 | — |
| `gpu.anomaly` | GPU 算力异常与挖矿特征 | 无异常 | 单卡利用率 ≥ 85% 且显存占比 ≤ 5%（或显存 ≤ 512 MiB） | 命中已知矿工进程名 | — |

（与 `inspect-host` 的 `host.gpu` 保持同一口径：算力 ≥ 85% 且显存 ≤ 5% 或 ≤ 512 MiB 告警，命中矿工进程名升级严重。）

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `gpu_count` | 张 | GPU 卡数 | KPI |
| `gpu_util_avg_pct` / `gpu_util_max_pct` | % | 平均 / 最高利用率 | KPI、趋势 |
| `gpu_mem_max_pct` | % | 最高显存占比 | KPI（≥ 90 告警、≥ 98 严重）、趋势 |
| `gpu_temp_max_c` | °C | 最高温度 | KPI（≥ 85 告警、≥ 92 严重）、趋势 |
| `gpu_ecc_uncorrected` | 次 | ECC 未纠正错误 | KPI（≥ 1 严重） |
| `gpu_process_count` | 个 | 活跃占卡进程数 | KPI |
| `gpu_anomaly_count` | 项 | 算力异常 / 矿工线索数 | KPI |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`applied_inputs`、`metrics[]`、`checks[]`、`charts[]`（单卡利用率与显存）、`gpus[]`（逐卡明细）、`processes[]`（占卡进程短名）、`series[]`（逐卡利用率，仅当 UUID 与读数合法时输出）。

## 失败与降级
缺 `python3` 只输出 `gpu.python3`；`nvidia-smi` 异常输出 `gpu.probe`；无 GPU 时输出 `gpu.presence`，不输出温度 / 显存 / 利用率指标。

## 页面呈现
「GPU 算力与占卡进程」工作台；「算力关键指标」KPI；「GPU 单卡明细与健康状态」`gpus[]`；「单卡利用率与显存分布」`charts[]`；「健康与阈值核查项」`checks[]`；「GPU 指标趋势」；「原始巡检报告与明细」。

## AI 分析规则
只引用 `gpus[]`、`processes[]` 与 `checks[]`；占卡进程是否合法需人工确认，不据此断言；降载与散热只给方案，不执行。
