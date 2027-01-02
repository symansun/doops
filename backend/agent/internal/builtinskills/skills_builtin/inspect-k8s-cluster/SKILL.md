---
name: Kubernetes 容器集群巡检 Skill
description: 只读检查 K8s 集群资产、Node（含各节点本地磁盘水位与时钟漂移）、异常/高重启 Pod、控制器副本、PVC 绑定、Service/Ingress、Job/CronJob 与 Warning 事件
entrypoint: scripts/inspect.sh
exec_mode: auto
required_mcp: doops
---

# Kubernetes 容器集群巡检 Skill

## 目的与边界
- 查什么：集群 API 连通、Node 就绪/压力/本地磁盘（经 kubelet `/stats/summary` 采 `rootFs` + `imageFs` + Inode，无需 DaemonSet）、Pod 异常与高重启、控制器副本、PVC 绑定、Warning 事件、节点 / Pod / 命名空间实时用量、节点间时钟漂移，以及命名空间 / Service / Ingress / Job / CronJob 数量与节点可分配容量。
- 不做什么：只读，仅调用 `kubectl get` / `kubectl get --raw /api/v1/nodes/<node>/proxy/stats/summary` / `kubectl top`；不扩缩容、不删除 Pod、不读取 Secret。无 Kubernetes API 的目标（主机或独立容器）不应运行本 Skill。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`。附加提示词时可结合开源只读 `mcp_k8s_*`（如 `mcp_k8s_pods_log`、`mcp_k8s_events_list`）或只读 `kubectl` 深入读取具体 Pod 的日志与事件。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_NAMESPACE` | DNS-1123 命名空间 | 空 | 只收窄 Pod 用量范围，输出该命名空间全部 Pod；空则全集群（RBAC 受限时为自身命名空间）。非法值忽略 |
| `DOOPS_INPUT_REF_EPOCH_MS` | 整数（毫秒 UTC） | 空 | 可选参考时间，用于判定节点时钟偏差 |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `k8s.client` | 采集依赖 | 不出现 | — | — | 缺少 `kubectl` / `python3` 时记 `info`（`signal_class=coverage_gap`），写入 `coverage_gaps[]`，其余检查不执行 |
| `k8s.apiserver` | Kubernetes API 连通性 | 可连通 | — | 不可达（值 `unreachable`，`signal_class=incident`） | 不可达时只输出本项，`metrics[]` 为空（不输出节点数 0），整体 `status` 为 `critical` |
| `k8s.scope` | 集群访问权限范围 | 仅在命名空间受限时出现：具备 `nodes` 权限时记 `pass` | — | — | 无 `nodes` 权限且跨多台节点（>1）时记 `info`（`signal_class=coverage_gap`）并列出盲区节点 |
| `k8s.asset_collection` | 资产采集完整性 | 各类资源全部读取成功 | 任一资源 API 读取失败（逐类写明原因） | — | 缺失数据不按 0 处理 |
| `k8s.nodes` | 节点就绪 | 全部 Ready | — | 存在 NotReady 节点（`signal_class=incident`） | — |
| `k8s.pressure` | 节点资源压力 | 无 Memory / Disk / PID 压力 | 存在压力节点 | — | — |
| `k8s.node_disk` | 节点本地磁盘水位 | 全部 Ready 节点 `rootFs` / `imageFs` 与 Inode < 80% | ≥ 80% | ≥ 90%（`signal_class=incident`） | 无法读取 `stats/summary` 或无 `nodes/proxy` 权限时记 `info`（`signal_class=coverage_gap`）并写入 `coverage_gaps[]`，不补 0 |
| `k8s.pods` | Pod 健康 | 全部 Running / Succeeded 且重启 < 5 | 存在异常 Pod | 存在 `CrashLoopBackOff` / `OOMKilled` 等严重原因（`signal_class=incident`） | `detail` 附带 Top 8 异常 `ns/pod(reason, restarts=N)` |
| `k8s.workloads` | 控制器副本 | Deployment / StatefulSet / DaemonSet 副本全部就绪 | 存在未就绪控制器 | — | — |
| `k8s.pvc` | PVC 绑定 | 全部 Bound | 存在未绑定 PVC | — | — |
| `k8s.events` | Warning 事件 | Warning 事件数 ≤ 20 | > 20 | — | — |
| `k8s.metrics` | 实时用量（`kubectl top`） | 采集成功 | — | — | metrics-server 不可用或无权限时记 `info`（`signal_class=coverage_gap`）并写入 `coverage_gaps[]`，不改变集群健康结论、不补 0 |
| `k8s.namespace_usage` | 命名空间资源聚合 | 聚合成功 | — | — | Pod 用量缺失时记 `info`（`signal_class=coverage_gap`），不写入伪造 0 |
| `k8s.clock_sync` | 节点时钟漂移 | 节点间 / 相对参考偏差 < 30 s | ≥ 30 s | ≥ 60 s（`signal_class=incident`） | 读不到 `kube-node-lease` 时记 `info`（`signal_class=coverage_gap`）并写入 `coverage_gaps[]` |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `k8s_nodes_total` / `node_bad` / `node_pressure` | 个 | 节点总数 / 异常 / 有压力 | KPI（`node_bad` ≥ 1 告警） |
| `k8s_pods_total` / `pod_bad` / `pod_pending` / `pod_fail` / `pod_restart` | 个 / 次 | Pod 总数 / 异常 / Pending / Failed / 累计重启 | KPI、趋势 |
| `ctl_total` / `ctl_bad` | 个 | 控制器总数 / 未就绪 | KPI |
| `event_warn` | 个 | Warning 事件数（> 20 告警） | KPI、趋势 |
| `k8s_node_cpu_millicores` / `k8s_node_memory_bytes` | m / B | 节点 CPU / 内存合计 | 完整报告 |
| `node_cpu_pct` / `node_mem_pct` | % | 节点 CPU / 内存占可分配量 | 完整报告、趋势 |
| `node_disk_max_pct` / `disk_percent` / `node_disk_max_inode_pct` | % | 全部已采节点本地磁盘（`rootFs`/`imageFs`）最高占比 / 最高 Inode 占比 | 首页卡片、KPI、趋势、概览水位 |
| `k8s_pod_cpu_millicores` / `k8s_pod_memory_bytes` / `pod_usage` | m / B / 个 | Pod 用量合计 / 有用量的 Pod 数 | 完整报告 |
| `pod_cpu_pct` / `pod_mem_pct` | % | Pod 用量占可分配量 | 完整报告 |
| `ns_total` / `ns_usage` / `ns_cpu` / `ns_mem` | 个 / m / B | 命名空间数 / 有用量命名空间数 / CPU / 内存合计 | 完整报告 |
| `svc_total` / `ing_total` | 个 | Service / Ingress 总数 | 完整报告 |
| `k8s_jobs_total` / `cron_total` | 个 | Job / CronJob 总数 | 完整报告 |
| `k8s_pvcs_total` / `pvc_bound` / `pvc_bad` | 个 | PVC 总数 / 已绑定 / 未绑定 | 完整报告 |
| `node_cpu_cap` / `node_mem_cap` / `k8s_allocatable_pods` | m / B / 个 | 节点可分配 CPU / 内存 / Pod 容量 | 完整报告 |
| `k8s_clock_skew_max_sec` | s | 节点最大时钟漂移 | 完整报告 |

KPI 色阶阈值（`pod_bad` ≥ 1 / 3、`pod_pending` ≥ 1 / 10、`pod_restart` ≥ 1 / 20、`ctl_bad` ≥ 1 / 3、`event_warn` ≥ 20 / 100）是页面计数色阶；**最终判定以 `checks[]` 的 `status` 为准**。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`series[]`（每个节点 / 命名空间 / 全部 Pod 的 CPU 与内存，不设条数上限）、`checks[]`、`coverage_gaps[]`，以及明细数组：`node_inventory[]`、`workload_inventory[]`（控制器清单）、`batch_inventory[]`（Job / CronJob）、`abnormal_pods[]`、`pod_usage` / `node_usage`、`namespace_usage[]`、`namespace_inventory[]`、`node_clock_skew[]`、`asset_inventory`（含 PVC / Service / Ingress）。

## 失败与降级
- API 不可达：`k8s.apiserver` 记 `critical`（值 `unreachable`），整体 `status` 为 `critical`，只输出这一项，`metrics[]` 为空，不输出资源检查与指标，也不输出节点数 0。
- 单类资源读取失败：只影响该类，写入 `k8s.asset_collection` 的原因里；不把缺失当作 0。
- metrics-server 缺失：`k8s.metrics` 与 `k8s.namespace_usage` 记 `info/coverage_gap` 并写入 `coverage_gaps[]`，节点 / Pod 用量指标不输出，不拉高集群整体状态。

## 页面呈现
- 「集群健康与资源态势」KPI；「节点资源与本地磁盘明细」`node_inventory[]`；「工作负载清单」`workload_inventory[]`；「全部 Pod 实时用量」；「Namespace 资源聚合」`namespace_usage[]`；「集群基线检查明细」`checks[]`；「集群异常与事件趋势」；「完整 K8s 巡检产物」。
- Job / CronJob / PVC / Service / Ingress 的明细与数量见指标与「完整 K8s 巡检产物」中的 `batch_inventory` / `asset_inventory`。

## AI 分析规则
只引用本次产物；定位异常 Pod 时给出 `namespace/pod`、原因与重启数；需要日志或事件时使用开源只读 `mcp_k8s_*` 或只读 `kubectl` 读取；禁止扩缩容、删除或重启。
