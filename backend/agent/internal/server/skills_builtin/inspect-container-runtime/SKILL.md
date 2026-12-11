---
name: 容器运行时巡检 Skill
description: 自动探测 Docker / nerdctl / Podman 容器状态、CPU 与内存上限占比
entrypoint: scripts/inspect.sh
---

# 容器运行时巡检 Skill

## 目的与边界
- 查什么：本机容器运行时（`docker` / `nerdctl` / `podman`）是否可用，运行中容器的 CPU、内存用量与内存上限占比，以及 OOM 风险。
- 不做什么：只读；不重启、不停止、不清理容器；不进入容器内部。Kubernetes 集群巡检属于 `inspect-k8s-cluster`。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，按 `docker` → `nerdctl` → `podman` 顺序探测第一个可用运行时。
- 无输入参数。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `runtime.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `container.runtime` | 运行时守护进程 | 运行时 `info` 探测成功 | 未发现可用运行时（值 `unavailable`） | — | 此时不输出后两项 |
| `container.stats` | 容器统计采集 | `stats --no-stream` 成功 | 统计失败 | — | 写明失败原因 |
| `container.memory_limit` | 容器内存上限水位 | 所有容器内存占比 < 80% | 任一容器 ≥ 80%，或占比无法解析 | 任一容器 ≥ 92% | 占比口径：优先运行时 `MemPerc`，缺失时按 `MemUsage` 的 used / limit 计算 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `containers_running` | 个 | 运行中容器数 | KPI |
| `container_max_mem_percent` | % | 最高容器内存占比 | KPI（≥ 80 告警、≥ 92 严重）、趋势 |

另以 `series[]` 输出每个容器的 CPU、内存与内存上限，用于容器资源历史趋势。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`runtime`、`metrics[]`、`series[]`、`checks[]`、`containers[]`（名称、CPU、内存用量、内存上限、占比、状态，完整列表不截断）、`charts[]`（内存占比 Top 8 柱状图）。

## 失败与降级
- 缺 `python3`：只输出 `runtime.python3`。
- 无运行时：`container.runtime` 为 `warning`，`metrics[]` 与 `containers[]` 为空，不输出 0。
- 个别容器占比无法解析：该容器记 `warning` 并计入 `container.memory_limit` 说明。

## 页面呈现
- 「容器运行时态势」KPI：`containers_running`、`container_max_mem_percent`。
- 「容器内存占比 Top 8」柱状图；「运行中容器资源明细」表：`containers[]`。
- 「运行时与水位核查明细」：全部 `checks[]`；「容器资源历史趋势」；「完整容器运行时报告」。

## AI 分析规则
只引用本次 `containers[]` 与 `checks[]`；指出占比最高的容器与是否接近 OOM；不执行任何变更命令。
