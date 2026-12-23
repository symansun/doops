---
name: system-health-digest
display_name: 系统运维监控
description: 独立系统运维监控插件：消费 Gateway 实时集群监控快照、阈值告警与近期异常巡检，定时汇总离线 Agent、高水位主机资源与 K8s/网站/安全异常，全部健康时静默免打扰。
category: observability
modes: [kubernetes, docker, linux]
entrypoint: scripts/inspect.sh
exec_mode: script
---

# 系统运维监控（`system-health-digest`）

## 职责边界

本插件与「人员操作监控（`agent-activity-audit`）」完全独立，负责**系统运维监控**维度：

1. **Agent 在线健康**：识别集群中已注册但离线的 DoOps Agent（自动排除已归档节点）。
2. **资源高水位热点**：直接复用 Gateway 已采集的最新主机/K8s/GPU 资源快照，按管理员设定的 CPU/内存/磁盘/GPU 水位线筛选真正紧绷的机器，无需重复 SSH 扫描全量主机。
3. **实时阈值告警**：汇总当前处于打开状态的指标阈值告警。
4. **近期巡检异常**：提取近 N 小时内仍处于异常状态（已恢复的自动剔除）的 K8s、主机、网站与安全巡检关键发现，输出人话摘要而非堆砌原始计数。

## 安全与静默原则

- **严格只读**：不修改目标主机、容器、K8s 资源或数据库，不输出任何凭据原文。
- **全绿静默**：当集群 Agent 全部在线、无超阈值高水位资源、无打开告警且无近期巡检异常时，声明 `has_meaningful_activity: false`，定时调度自动静默不发空报。
- **单点汇总**：本插件通过通用只读目录输入 `fleet_health_digest` 消费集群级健康摘要，定时计划只需绑定集群内任意一个在线 Hub Agent（例如 `prod-east/hub`）即可覆盖全集群。
