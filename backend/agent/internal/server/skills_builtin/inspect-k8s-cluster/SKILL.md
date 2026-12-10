---
name: Kubernetes 容器集群巡检 Skill
description: 只读检查 K8s 集群资产、Node（含节点时钟漂移）、异常/高重启 Pod、控制器副本、PVC 绑定、Service/Ingress、Job/CronJob 与 Warning 事件
entrypoint: scripts/inspect.sh
required_mcp: doops
---

# Kubernetes 容器集群巡检 Skill

## 核心检查项
1. **节点健康**：校验全部 Node Ready 状态、Memory/Disk/PID 压力与节点数量。
2. **Pod 异常与高重启**：识别 CrashLoopBackOff、OOMKilled、Pending、Failed 及重启次数 ≥ 5 的容器。
3. **集群基线**：统计命名空间、Pod、控制器和 PVC 数量。
4. **控制器副本**：校验 Deployment、StatefulSet 与 DaemonSet 的实际副本状态，并输出全部控制器清单 `workload_inventory`，逐项展示命名空间、名称、期望副本、就绪副本、可用副本、已更新副本和状态。
5. **PVC 与事件**：检出非 Bound 状态 PVC 与近期 Warning 事件。
6. **实时资源用量**：通过 `kubectl top nodes` 与 `kubectl top pods` 采集节点（`node_usage`）及 Pod（`pod_usage`）的 CPU/内存用量并自动桥接至 Agent 监控曲线；支持声明的可选输入 `NAMESPACE`：提供时执行 `kubectl top pods -n <ns>`，按 CPU 降序输出该命名空间前 100 个 Pod（每个 Pod CPU/内存两条序列点，合计 200 点，正好等于引擎单项序列上限），超过 100 的 Pod 没有曲线；未提供时保持既有范围（全集群，或受限 RBAC 下的自身命名空间）。metrics-server 不可用时仅记告警检查项，不掩盖集群资源状态。
7. **容器云资产画像**：采集命名空间、Service、Ingress、Job、CronJob、PVC 绑定数与节点可分配 CPU/内存/Pod 容量，写入 `asset_inventory` 和稳定指标。
8. **采集完整性**：每类资源单独记录 API 读取失败原因。缺少权限或 API 不可用时输出 warning，不把缺失数据伪装成 0。
9. **Namespace 资源聚合**：按命名空间聚合 `kubectl top pods` 的 CPU、内存、Pod 数、异常 Pod 数和累计重启数，写入 `namespace_usage`；指定 `NAMESPACE` 时只聚合该命名空间。Pod 用量接口缺失时保留命名空间状态与 warning，不写入伪造的 CPU/内存 0。
10. **批处理工作负载清单**：输出全部 Job 与 CronJob 的 `batch_inventory`，展示目标完成数、已完成数、活跃数和状态。
11. **节点时钟与 NTP 漂移**：脚本自包含采集 `kube-node-lease` 中 Ready 节点的 `renewTime` 并计算节点间时钟差与集群中位偏移（支持可选 `REF_EPOCH_MS` 参考 UTC 输入；偏差 ≥30s 告警 / ≥60s 严重，直接定位两侧漂移节点）。

## 协作方式
- 默认执行 `scripts/inspect.sh` 快速采集结构化结果。
- 可选 `NAMESPACE` 输入（`DOOPS_INPUT_NAMESPACE`）：填写合法 K8s 命名空间后只采集该命名空间的 Pod 用量（CPU 前 100）；留空保持全集群或受限 RBAC 的自身命名空间。
- 附加提示词使用 AI 驱动时，可结合 `mcp_doops_k8s_read` 深入排查具体异常 Pod 日志与事件。
