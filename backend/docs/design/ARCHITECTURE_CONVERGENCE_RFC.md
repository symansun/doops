# DoOps 架构收敛 RFC（极薄安全内核 + 统一能力包 + 证据优先作业引擎）

> 状态：生效中的架构收敛规范（Architecture Convergence RFC，基准提交 `v0.3.119` / `20aef06e4`）
> 适用范围：`backend/agent/internal/server/`、`backend/gateway/`、`backend/agent/`、`skills/`、`components/`、`lib/plugins/`
> 相关文档：[SKILL_FIRST_INSPECTION_SPEC.md](SKILL_FIRST_INSPECTION_SPEC.md)、[PLUGIN_ARCHITECTURE_SPEC.md](PLUGIN_ARCHITECTURE_SPEC.md)、[GATEWAY_MONGODB_MIGRATION_PLAN.md](../GATEWAY_MONGODB_MIGRATION_PLAN.md)、[DOOPS_GATEWAY_TUNNEL.md](../DOOPS_GATEWAY_TUNNEL.md)。

---

## 1. 背景与现状诊断（截至 `v0.3.119`）

截至 `v0.3.119`，DoOps 已完成 `DOOPS_GATEWAY_STORE=mongodb` 全量控制面运行时与 10 项持久化契约（`authPersistence`、`targetPersistence`、`auditPersistence`、`credentialPersistence`、`webhookPersistence`、`skillsPersistence`、`monitorPersistence`、`imageLedgerPersistence`、`runtimePersistence`、`adminPersistence`、`edgeRoutePersistence`、`executionPersistence`、`detachedTaskPersistence`），并建立了极简 `(user, cluster, instance)` 授权与 `RuntimeEnvOnly` 凭据隔离护城河。

然而在主设计层面仍存在六项结构性负债，如果不加冻结与收敛，会持续放大回归半径并削弱 AI 原生执行效率：

1. **三层物理边界坍塌**：Gateway 控制面与 Agent 运行时仍混编在单一 `backend/agent/internal/server` 包内（303 个非测试 Go 文件、20.7 万+ 行代码），`*GatewayHub`（245 个方法）与 `*GatewayStore`（393 个方法）承载了全部业务领域，任意小改动均有内核级爆炸半径。
2. **81 张表治理事实与瞬态投影混杂**：`gateway_mysql_schema.sql` 含 81 张表，把强一致治理事实（认证/授权/凭据/审计）、外部现场瞬态投影（影子 CMDB/镜像台账/诊断绑定/巡检时序）以及历史遗留并行表（`git_repos`、`scheduler_*`、`release_*`、并行 SSH 凭据表）捆绑在同一关系 Schema 中，导致双 SQL 方言层与迁移脚本持续膨胀。
3. **Skill 体系双轨割裂与内核硬编码渗透**：AI 对话用 `skills/agent/` 与巡检看板用 `skills_builtin/` 双套并行；元数据存在重复清单风险（如 `lib/plugins/client.ts` 中的 `DEMO_L2_MANIFESTS`）；`monitor_metric_store.go` 按具体领域结构体抽取指标；前端 `<SkillPluginHost>` 混入领域专用工作台（`GpuGovernanceWorkbench`、`AssetInventoryWorkbench`、`MachineTagSyncCard`）。
4. **资产建模三轨并存**：强 Schema 专用表、`inventory_resource_catalog` 动态 `Attributes` 桶、Agent 观测融合层 `target.json` 并行演化，容易产生属性覆盖与元数据一致性问题。
5. **观测发现与受控变更断裂**：巡检/告警发现链路与 `ask --apply`/`exec` 执行链路缺少统一的一等公民 `Operation`（`Intent → Live Probe → Plan → Deterministic Gate → Execute → Post-Verify`）闭环。
6. **重型表单交互挤压“意图与证据”主工作流**：控制台堆叠过多独立传统 CRUD 面板，人类运维成本被消耗在操作多套简化软件而非审查 Plan 与 Evidence。

---

## 2. 不可动摇的底座红线（必须保留）

1. **极简开放授权**：唯一目标授权维度仍是 `(user, cluster, instance)` 与 `is_admin`，绝不引入按钮级 RBAC、按操作权限门禁或执行配额。
2. **零明文凭据隔离**：凭据载荷只存加密 Vault，仅通过私有物化通道交付给被授权的目标 Agent；AI、Prompt、CLI 参数、日志、Git 与巡检产物永不接触凭据明文。
3. **确定性执行 + 真实回读 + 独立 Job 自升级**：底层突变由 Go 确定性代码或受审计入口执行；Agent 自升级必须通过独立 Job 控制器完成备份、回读校验与自动回滚。
4. **Fail-Closed 审计与统一唯一调度器**：关键变更与凭据操作审计不可用时 fail-closed；`monitor_schedules`（`StartMonitorRunner`）是唯一合法调度器。

---

## 3. 目标架构与六大收敛设计

### 3.1 74 张 Schema 三层分类清单（已清除 7 张历史死表，只减不增）

以 `backend/agent/internal/server/gateway_mysql_schema.sql` 当前 **74 张表** 为基准冻结（已物理移除 7 张零引用历史死表：`upgrade_operations`、`git_repos`、`scheduler_jobs`、`scheduler_job_leases`、`scheduler_issues`、`release_tickets`、`release_events`），划分为三层：

| 分层 | 定位 | 包含表（当前共 74 张） | 演进策略 |
|---|---|---|---|
| **Tier A：治理内核库**（`GovernanceStore`） | 强一致、低频、不可丢失的治理与策略事实 | `users`, `tokens`, `grants`, `agent_enrollments`, `agent_instances`, `agent_instance_assignments`, `credentials`, `credential_versions`, `credential_grants`, `credential_bundles`, `credential_bundle_items`, `credential_materializations`, `credential_verifications`, `inventory_machine_credentials`, `gateway_secret_key_check`, `proxy_routes`, `edge_routes`, `edge_route_revision`, `edge_enrollments`, `audit_events`, `execution_records`, `detached_tasks`, `platform_skills`, `platform_skill_policies`, `platform_skill_target_bindings`, `platform_mcp_servers`, `platform_model_policy`, `target_model_policies`, `platform_plugin_config`, `platform_plugin_overrides`, `webhook_endpoints`, `webhook_subscriptions`, `webhook_deliveries`, `gateway_schema_migrations` | 保留强一致持久化（`inventory_machine_credentials` 仅保存零密文 1:N 主机到托管 `credentials` 绑定映射，见 [CREDENTIAL_RESOURCES.md](../CREDENTIAL_RESOURCES.md)），后续可收敛冗余策略副表至 <= 25 张；严禁向此层塞入现场资产或监控采样 |
| **Tier B：现场观测与证据库**（`ObservationStore`） | 外部集群/节点的瞬态投影、监控时序、健康采样与事件流 | `monitor_runs`, `monitor_schedules`, `monitor_schedule_machines`, `monitor_run_items`, `monitor_resource_snapshots`, `platform_load_samples`, `agent_status`, `edge_agent_status`, `agent_connection_events`, `platform_events`, `inspection_metric_points`, `machine_diagnostic_bindings`, `machine_diagnostic_samples`, `asset_monitor_series`, `asset_monitor_rules`, `asset_monitor_samples`, `asset_monitor_alerts`, `asset_coverage_registers`, `asset_coverage_baselines`, `asset_coverage_cluster_versions`, `asset_runtime_snapshots`, `asset_runtime_bindings`, `cluster_inventory_sources`, `cluster_inventory_namespaces`, `inventory_business_systems`, `inventory_business_deployments`, `inventory_machines`, `inventory_node_links`, `inventory_import_attempts`, `inventory_image_registries`, `inventory_image_repositories`, `inventory_cluster_profiles`, `inventory_resource_catalog`, `inventory_agent_assets`, `inventory_machine_tags`, `agent_resource_state`, `agent_observations`, `agent_resource_audit` | 收敛为 `ObservationStore` 四原语（`PutSnapshot/QuerySnapshots`、`PutEvidence`、`AppendMetrics/QueryMetrics`、`AppendEvent`），可原生映射 SQLite JSON/TTL 或 MongoDB 文档集合，逐步淘汰重复影子表 |
| **Tier C：待迁退役表**（To Retire） | 违背唯一凭据库红线的并行 SSH 凭据残余（运行时写入已冻结，其余 7 张调度/仓库/发布死表已物理清除） | `inventory_machine_login_accounts`, `inventory_machine_login_key` | 列入明确退役清单：CSV `scope=machine_and_credentials` 运行时写入已退役（`400 machine_login_import_retired`），仅保留存量只读回退与主密钥轮换，存量迁入托管 `credentials` 后物理删除 |

### 3.2 物理拆包目标拓扑（Phase 2）

将单体 `backend/agent/internal/server` 按**单向依赖**拆解为四组边界清晰的包：

```text
backend/
├── pkg/protocol/                     # 纯协议契约（Wire / SkillManifest / EvidenceEnvelope / OperationPlan / Redaction）
├── agent/internal/runtime/           # 纯 Agent 运行时（tunnel_client / core_mcp / materializer / skill_runner / self_upgrade，零 DB 依赖）
└── gateway/internal/
    ├── kernel/                       # 极薄内核（auth / vault / relay / audit / webhook）
    ├── store/{governance,observation}/
    └── modules/{skillhub,operation,scheduler,evidence,legacy_compat}/
```

- `gateway/internal/kernel` 不得依赖任何 `modules/*` 或直接引用 Tier B/C 表；
- `agent/internal/runtime` 不得传递依赖 SQLite/MySQL/MongoDB 驱动。

### 3.3 统一 Skill Package v2 与通用 `EvidenceEnvelope.series[]`（Phase 1）

1. **指标通用通道**：`deriveArtifactSeriesPoints` 已收敛为**仅接受通用声明式 `series[]` 入口**（4 段历史领域专属结构提取代码已物理退役）：
   - 所有内置与自定义 Skill 直接产出标准 `series[]`（`asset_type`, `asset_id`, `namespace`, `origin`, `metric`, `device_id`, `value`），经统一白名单与数值校验入库；
   - `TestArchitectureMetricEngineNoNewDomainExtractors` 将解析结构体字段锁定为仅 `Series`，严禁在 `monitor_metric_store.go` 新增任何针对特定 Skill 或领域结构体的字段与分支。
2. **目录与清单单一事实源**：
   - 分期将 `skills/agent/` 与 `skills_builtin/` 合并为单一自包含包格式，淘汰 `companion_agent_skill` 桥接字段；
   - 运行时注册由目录自动发现 + 启动期强校验驱动，严禁空壳目录、未注册包或跨端手写重复 manifest。

### 3.4 一等公民 `Operation` 闭环（Phase 3）

将 `ask --apply`、`exec`、巡检异常处置与数据库受控变更收敛为统一状态机：

`Trigger（意图/Finding） → Live Probe（实时只读取证） → Plan（范围/影响面/干跑预览/回滚方案） → Deterministic Gate（授权+凭据+人工确认） → Execute（受审计执行） → Verify（自动只读回读 Diff 封存）`

### 3.5 前端收敛：意图与证据优先

1. `<SkillPluginHost>` 仅保留通用声明式原语（`kpi_grid`, `checks_table`, `charts`, `trend_series`, `artifact_viewer`, `resource_table`, `findings_list`），冻结既有的特化工作台注入（`GpuGovernanceWorkbench`、`AssetInventoryWorkbench`、`MachineTagSyncCard`），复杂自定义大屏统一迁入 L3 `sandbox="allow-scripts"` iframe 插件协议；
2. 现有 L1 重型面板逐步下沉为基于真实观测投影的只读 Inspector 与应急逃生舱，写操作全部汇聚至统一 Plan 审批与回读画布。

---

## 4. 强制 CI 架构防腐门禁（Phase 0 即刻生效）

本规范由以下仓库自动化测试强制执行，不得通过放宽或删除守卫绕过：

| 门禁名称 | 位置 | 强制约束 |
|---|---|---|
| `TestArchitectureSchemaTableBudget` | `backend/agent/internal/server/architecture_guard_test.go` | 锁定 `gateway_mysql_schema.sql` 74 张表预算，禁止未经 RFC 更新新增任何表 |
| `TestArchitectureMetricEngineNoNewDomainExtractors` | `backend/agent/internal/server/architecture_guard_test.go` | AST 锁定 `deriveArtifactSeriesPoints` 解析结构体仅允许 `Series` 字段，禁止任何领域专属抽取结构体回潮 |
| `TestArchitectureBuiltinSkillPackagesIntegrity` | `backend/agent/internal/server/architecture_guard_test.go` | 强制 `skills_builtin/` 零空壳、零孤儿目录，与内置发现清单 1:1 严格校验 |
| `TestArchitectureGodObjectMethodCeiling` | `backend/agent/internal/server/architecture_guard_test.go` | AST 锁定 `*GatewayHub`（<= 240）与 `*GatewayStore`（<= 388）方法数量上限，倒逼新能力拆包 |
| `TestArchitectureGatewayHubSQLStoreBoundary` | `backend/agent/internal/server/architecture_guard_test.go` | AST 锁定 `*GatewayHub` 方法内允许触达 `h.store` 的遗留 SQL 文件只减不增，强制已迁移链路走接口字段防 MongoDB `nil` 指针崩溃 |
| `TestPluginTablesOnlyReadByPluginFiles` | `backend/agent/internal/server/plugin_test.go` | 禁止插件表渗透到授权、RPC、执行和调度路径 |
| 前端宿主冻结与单一事实源守卫 | `lib/console-guards.test.mjs` | 冻结 `SkillPluginHost` 新增领域专用组件/分支；强制 `lib/plugins/client.ts` 从自动生成的 `builtin-l2-manifests.json` 读取，禁止手抄 manifest |

---

## 5. 分期推进与验收指标

| 阶段 | 重点交付 | 核心验收指标 |
|---|---|---|
| **Phase 0（止血、清理与门禁，当前落地）** | 发布本 RFC 与 `AGENTS.md` 红线；修复 `inspect-k8s-cluster` 列键与 `agent_resource_store` 属性隐患；收敛路由层单点 SQL 门控（`requireSQLStoreRoute`）；物理清除 7 张零引用历史死表与 633 行手抄 `DEMO_L2_MANIFESTS`；落地 `EvidenceEnvelope.series[]` 通用入口；上线全部 Go/Web 架构防腐门禁 | `TestArchitecture*`、`TestBuiltinPlugin*`、`TestBuiltinL2ManifestsJSONInSync`、`console-guards.test.mjs` 全绿；Schema 降至 74 张；前端零手抄清单副本 |
| **Phase 1（Skill v2 与零硬编码）** | 合并双轨 Skill 目录与 `manifest.yaml`；内置探针迁移到 `series[]` 与标准 `findings[]`；移除 `<SkillPluginHost>` 内嵌特化工作台 | 指标入库与前端插件宿主零特定 slug 分支 |
| **Phase 2（物理拆包与存储分层）** | 拆出 `pkg/protocol`、`agent/internal/runtime`、`gateway/internal/{kernel,store,modules}`；`ObservationStore` 与 `GovernanceStore` 物理分离；退役剩余 3 张并行 SSH 凭据表 | `kernel` 单包单测 < 30s；Agent 二进制零 DB 驱动依赖；核心治理表 <= 25 张 |
| **Phase 3（Operation 闭环与极简控制台）** | 统一 `Operation` 闭环上线；Finding 一键生成结构化 Plan 并强制回读 Verify；重型 L1 面板收敛为只读 Inspector | 问题发现到受控修复一步闭环；前端组件代码量显著收敛 |
