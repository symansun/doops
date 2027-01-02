---
name: 主机资源与安全基线巡检 Skill
description: 统一只读采集 Agent 本机或受管 SSH 主机的 CPU、内存、去重磁盘容量、物理块设备 I/O、网卡吞吐、NVIDIA GPU、时钟与 NTP 同步、进程与内核安全基线
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 主机资源与安全基线巡检 Skill

## 目的与边界
- 查什么：一台主机的资源水位（CPU / 内存 / 磁盘 / 磁盘 I/O / 网卡 / GPU）、运行状态（uptime / 进程 / 僵尸进程）、时钟同步，以及内核与账户安全基线。
- 不做什么：严格只读；不修改任何配置，不终止进程，不读取凭据，不输出进程完整命令行参数（只输出 `comm`）。

## 执行方式与输入
- 通道 `script`：目标 Agent 经受审计的 `doops_shell` 执行 `scripts/inspect.sh`，采集阶段不依赖模型。
- 受管 SSH 主机：用 `doops_ssh` 执行同口径只读命令，输出 `transport: managed_ssh` 与 `ssh.channel_status`；本机输出 `transport: local_agent`。一次运行只选一个通道，不得把本机结果当作 SSH 目标结果。SSH 不可用时只写 `managed_ssh_channel` 检查项（`warning` 或 `critical`），`metrics[]` 保持为空。
- AI 深度诊断：附加提示词时先运行脚本取真实数据，再分析。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_REF_EPOCH_MS` | 整数（毫秒 UTC） | 空 | 可选参考时间；提供后用于计算时钟偏差 |
| `DOOPS_INPUT_CPU_WARN` / `DOOPS_INPUT_CPU_CRIT` | 数值（%） | `80` / `90` | CPU 告警 / 严重阈值 |
| `DOOPS_INPUT_MEM_WARN` / `DOOPS_INPUT_MEM_CRIT` | 数值（%） | `80` / `90` | 内存告警 / 严重阈值（共享内存 ≥50% 且 CPU 低于告警线时标 `candidate` 交 AI 识别 DB SGA） |
| `DOOPS_INPUT_DISK_WARN` / `DOOPS_INPUT_DISK_CRIT` | 数值（%） | `85` / `95` | 磁盘去重最高占比告警 / 严重阈值 |
| `DOOPS_INPUT_DISK_IO_WARN_MS` / `DOOPS_INPUT_DISK_IO_CRIT_MS` | 数值（ms） | `50` / `200` | 磁盘 I/O 平均延迟告警 / 严重阈值 |
| `DOOPS_INPUT_ZOMBIE_WARN` | 整数 | `5` | 僵尸进程告警阈值 |
| `DOOPS_INPUT_GPU_MEM_WARN` / `DOOPS_INPUT_GPU_MEM_CRIT` | 数值（%） | `92` / `98` | GPU 显存告警 / 严重阈值 |
| `DOOPS_INPUT_GPU_TEMP_WARN` / `DOOPS_INPUT_GPU_TEMP_CRIT` | 数值（°C） | `85` / `92` | GPU 温度告警 / 严重阈值 |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `runtime.python3` | 采集依赖 | 不出现 | — | — | 缺 `python3` 时走 POSIX `sh` 降级采集基础 CPU/内存/磁盘/进程并记 `info`（`signal_class=coverage_gap`），写入 `coverage_gaps[]` |
| `host.uptime` | 运行与重启 (M1) | uptime ≥ 300 秒 | uptime < 300 秒 | — | 同时标注视角：宿主机原生 / 容器（`hostPID=true`）/ 纯容器视角 |
| `host.cpu_memory` | CPU 与内存水位 (M2) | CPU < `CPU_WARN` 且内存 < `MEM_WARN` | CPU ≥ `CPU_WARN` 或非预分配内存 ≥ `MEM_WARN` | CPU ≥ `CPU_CRIT` 或非预分配内存 ≥ `MEM_CRIT` | 共享内存（Shmem）≥ 50% 且 CPU 低于告警线时记 `info`（`signal_class=candidate`）交 AI 研判 Oracle/DB SGA；缺项记 `coverage_gap` |
| `host.disk` | 磁盘容量（按卷去重） | 最高占比 < 85% | ≥ 85% | ≥ 95% | `warning`，值「未采集」，不按 0 通过 |
| `host.disk_dedup` | 磁盘去重不确定性 | 不出现 | 存在容量近似但无法证明同盘的挂载点对 | — | — |
| `host.disk_io` | 磁盘 I/O 与延迟 (M6) | 最高平均延迟 < 50 ms | ≥ 50 ms | ≥ 200 ms | `warning`，写明 `/proc/diskstats` 不可读 |
| `host.network` | 物理网卡吞吐 (M7) | 采样成功且无错包增量 | 错包 / 丢包增量 > 0 或未采集 | — | 无物理网卡时回落非 `lo` 接口并说明 |
| `host.gpu` | NVIDIA GPU (M8) | 显存 < 92% 且温度 < 85°C 且无 ECC 错 | 显存 ≥ 92% 或温度 ≥ 85°C | 显存 ≥ 98%、温度 ≥ 92°C、ECC 不可纠正错或挖矿占卡 | 无 GPU：不出现该项，不输出 0 |
| `host.containers` | 单机容器运行时 | 最高容器内存占比 < 80% | ≥ 80% | ≥ 92% | 仅非 K8s 主机检测到 Docker / nerdctl / Podman 时输出；K8s 或无运行时不出现 |
| `host.processes` | 进程健康 (M3) | 僵尸进程 ≤ 5 | 僵尸进程 > 5，或 `ps` 不可用 | — | `warning`，值 `unknown`，不按 0 通过 |
| `host.sysctl` | 内核参数合规 (M4) | 全部合规 | — | — | 偏离基线记 `info`（`signal_class=baseline`），不拉高运行态告警 |
| `host.auth_baseline` | 账户文件基线 (M5) | 恒为通过 | — | — | 只输出 `/etc/passwd`、`/etc/group` 的 SHA-256 指纹，不输出内容 |
| `host.clock_sync` | 时钟与 NTP 同步 (M9) | 偏移 < 500 ms（相对参考 UTC < 10 s） | 偏移 ≥ 500 ms（参考 ≥ 10 s） | 偏移 ≥ 5000 ms（参考 ≥ 30 s） | 读不到 `chronyc` / `timedatectl` / `ntpq` 时记 `info`（`signal_class=coverage_gap`）并说明缺口 |
| `host.k8s_single_node_scope` | K8s 单 Pod 宿主机范围 | 仅在 K8s Pod 内出现：同命名空间单节点运行记 `pass` | — | — | 同命名空间跨多台节点（> 1）时记 `info`（`signal_class=coverage_gap`）并写入 `coverage_gaps[]` |

`host.sysctl` 核验：`kernel.kptr_restrict`、`kernel.dmesg_restrict`、`kernel.randomize_va_space`、`fs.protected_hardlinks`、`fs.protected_symlinks`、`net.ipv4.tcp_syncookies`。

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `cpu_total_cores` | 核 | CPU 逻辑核数 | 完整报告 |
| `cpu_percent` | % | CPU 使用率（250 ms `/proc/stat` 差值） | KPI、水位图、趋势 |
| `memory_percent` | % | `(MemTotal - MemAvailable) / MemTotal` | KPI、水位图、趋势 |
| `disk_percent` | % | 去重后最高挂载点占比 | KPI、水位图、趋势 |
| `load_1m` | — | 1 分钟负载 | KPI、趋势 |
| `uptime_seconds` | s | 运行时长 | 完整报告 |
| `clock_offset_ms` | ms | 时钟偏差绝对值 | KPI |
| `memory_total_bytes` / `memory_used_bytes` / `memory_shared_bytes` / `memory_available_bytes` / `swap_used_bytes` | B | 内存总量 / 已用 / 共享内存（Shmem） / 可用 / Swap 已用 | 完整报告 |
| `disk_total_bytes` / `disk_used_bytes` | B | 去重后磁盘总量 / 已用 | 完整报告 |
| `process_count` | 个 | 进程总数 | KPI |
| `disk_io_reads` / `disk_io_writes` | 次 | 物理盘读 / 写次数 | 完整报告 |
| `disk_io_read_bytes` / `disk_io_write_bytes` | B | 物理盘读 / 写字节 | 完整报告 |
| `disk_io_latency_ms` | ms | 物理盘最高平均延迟 | KPI |
| `net_bytes_per_sec` / `net_rx_bytes_per_sec` / `net_tx_bytes_per_sec` | B/s | 物理网卡总 / 入 / 出吞吐 | 完整报告 |
| `gpu_count` / `gpu_percent` / `gpu_memory_percent` / `gpu_temp_max_c` | 张 / % / % / °C | 仅检出 GPU 时输出 | 完整报告 |
| `containers_running` / `container_max_mem_percent` | 个 / % | 仅非 K8s 主机检出单机容器运行时输出 | 完整报告 |

另以通用 `series[]` 输出每块物理盘的 IOPS / 吞吐 / 读写延迟速率，以及 `asset_type=kernel` 的内核 CPU 核数与 Slab 内存（250 ms 窗口两次采样；不可得不输出，不补 0）。这些曲线在「机器资源」页查看，不在本 Skill 的 KPI 里。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target{cluster,instance}`、`status`（`pass|warning|critical`）、`summary`、`collected_at`、`transport`、`metrics[]`（`key/label/value/unit/status`）、`checks[]`（`id/name/category/status/value/detail`）、`series[]`、`charts[]`、`mounts[]`、`top_cpu_processes[]`、`top_mem_processes[]`（后三者为完整列表，不做 top-N，不截断）。

## 失败与降级
- 缺 `python3`：降级 POSIX `sh` 模式采集基础 CPU/内存/磁盘/进程并输出 `runtime.python3`（`info/coverage_gap`）与 `coverage_gaps[]`，整体不误报告警。
- 任一数据源读不到：该指标不输出，同时在对应检查项写明原因并记录盲区；不得用 0 代替。
- 无 GPU 或非单机容器宿主：不输出 `host.gpu` / `host.containers` 检查项与指标，零误报。

## 页面呈现
- 「主机核心资源态势」KPI：`cpu_percent`、`memory_percent`、`disk_percent`、`load_1m`、`process_count`、`disk_io_latency_ms`、`clock_offset_ms`。
- 「主机资源水位分布」：CPU / 内存 / 磁盘柱状图。
- 「磁盘挂载点与去重容量明细」：`mounts[]`。
- 「资源与 M1–M9 安全基线核查」：全部 `checks[]`。
- 「主机性能历史趋势」：`cpu_percent`、`memory_percent`、`disk_percent`、`load_1m`（24 小时）。
- 「全部进程（按 CPU / 内存排序）」：`top_cpu_processes[]`、`top_mem_processes[]`。
- 「完整主机巡检产物」：Markdown / JSON / 原文。

## AI 分析规则
只引用本次产物中的数值与检查项，不引入产物之外的事实；结论按「现象 → 证据（引用 `check.id` 与数值）→ 建议（只读排查命令）」输出；禁止执行变更。
