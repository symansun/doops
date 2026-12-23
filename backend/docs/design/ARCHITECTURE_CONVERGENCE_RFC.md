# DoOps 架构收敛 RFC（极薄安全内核 + 统一能力包 + 证据优先作业引擎）

> 状态：生效中的架构收敛规范（Architecture Convergence RFC，控制面已 100% 纯 MongoDB 化）
> 适用范围：`backend/agent/internal/server/`、`backend/gateway/`、`backend/agent/`、`skills/`、`components/`、`lib/plugins/`
> 相关文档：[SKILL_FIRST_INSPECTION_SPEC.md](SKILL_FIRST_INSPECTION_SPEC.md)、[PLUGIN_ARCHITECTURE_SPEC.md](PLUGIN_ARCHITECTURE_SPEC.md)、[GATEWAY_MONGODB_PERSISTENCE_CONTRACT.md](GATEWAY_MONGODB_PERSISTENCE_CONTRACT.md)、[DOOPS_GATEWAY_TUNNEL.md](../DOOPS_GATEWAY_TUNNEL.md)。

## 1. 核心架构底座红线

1. **纯 MongoDB 控制面唯一存储**：Gateway 控制面唯一存储引擎为 MongoDB（`DOOPS_GATEWAY_STORE=mongodb`，任何旧版 `sqlite` / `mysql` 配置启动即 Fail-Closed 拒绝），严格冻结为 **11 个聚合集合**（由 `TestArchitectureSchemaTableBudget` 强制锁死）。
2. **极简开放授权**：唯一目标授权维度为 `(user, cluster, instance)` 与 `is_admin`，不引入按钮级 RBAC 或执行配额。
3. **零明文凭据隔离**：凭据载荷只存加密 Vault，仅通过私有物化通道交付给被授权的目标 Agent；AI、Prompt、CLI 参数、日志、Git 与巡检产物永不接触凭据明文。
4. **唯一持久化文件库**：每台 Agent 统一使用持久化文件库（`/data/doops/files` 本地 PVC 或绑定的对象存储 OSS Bucket）承载部署包、运维 Markdown 文档与巡检报告原件，文件正文不入数据库。
5. **Fail-Closed 审计与统一唯一调度器**：关键变更与凭据操作审计不可用时 fail-closed；`StartMonitorRunner` 是唯一合法定时调度器。

## 2. 冻结的 11 个 MongoDB 聚合集合边界（只减不增）

| 分层 | 集合名称 | 承载聚合职责 |
|---|---|---|
| **治理内核集合** | `users` | 用户账号、角色与认证会话令牌哈希 |
| **治理内核集合** | `targets` | 目标授权（`grants`）、Agent 实例注册、在线状态、Edge 与 HTTP 代理路由 |
| **治理内核集合** | `credentials` | 加密凭据元数据、版本密文、目标作用域绑定、物化回执与主机 SSH 凭据映射 |
| **治理内核集合** | `skills` | 平台内置/自定义 Skill、MCP 服务注册、插件启用状态与全局/目标模型策略 |
| **治理内核集合** | `executions` | 远程执行生命周期记录与后台分离任务（`detached_tasks`）状态 |
| **治理内核集合** | `audit_events` | 追加写操作审计事件与资源变更审计轨迹 |
| **治理内核集合** | `outbox` | 平台事件总线、Webhook 订阅端点与签名投递重试队列 |
| **治理内核集合** | `system_state` | 主密钥校验指纹与平台级运行状态元数据 |
| **观测与资产集合** | `assets` | 机器台账、K8s 集群、业务系统与站点入口、镜像仓库台账、资源目录与文件库 OSS 绑定 |
| **观测与资产集合** | `runs` | 定时巡检计划（`monitor_schedules`）、巡检运行记录与证据摘要索引 |
| **观测与资产集合** | `observations` | 通用 `EvidenceEnvelope.series[]` 指标采样点、平台负载采样与阈值告警状态 |

## 3. 持续演进方向

1. **物理拆包目标拓扑**：将单体 `backend/agent/internal/server` 按单向依赖拆解为 `pkg/protocol`（纯协议与脱敏）、`agent/internal/runtime`（纯 Agent 守护进程与本地 MCP 宿主，零数据库驱动依赖）与 `gateway/internal/{kernel,store,modules}`（中心控制面）。
2. **统一 Skill Package v2 与零硬编码**：指标采集统一走声明式 `series[]`；前端组件与巡检编排 100% 从自动生成的 `builtin-l2-manifests.json` 派生，严禁硬编码内置 Skill slug；`<SkillPluginHost>` 仅保留通用声明式视图原语。
3. **强制 CI 架构防腐门禁**：由 `backend/agent/internal/server/architecture_guard_test.go`、`dead_code_guard_test.go` 与 `lib/console-guards.test.mjs` 联合锁死集合预算、零裸 SQL 控制面、God Object 方法数上限、零死代码回潮与前端 shadcn/OKLCH 规范。
