# 意图驱动 @资源联动派发与巡检反哺资产设计规范

> 本文档整理并落地两项关联能力的设计基线与现状核验：
> 1. **从“人填表单”升级为“意图驱动 + Agent 帮人圈资源 + 三出口闭环”**（覆盖 `components/agent-task-dispatch-dialog.tsx` 与 `lib/agent-resource-mentions.ts`）；
> 2. **巡检结果反哺机器资产与状态可见性闭环**（打通 `monitor_run_items` / `asset_monitor_samples` 与 `inventory_machines` / 机器详情页）。

---

## 一、背景与现存痛点

### 1.1 任务派发侧（`@资源联动` 弹窗）
当前 [agent-task-dispatch-dialog.tsx](../../../components/agent-task-dispatch-dialog.tsx) 与 [agent-resource-mentions.ts](../../../lib/agent-resource-mentions.ts) 已聚合 10 类非秘密资源并支持 `@` 引用，但交互仍偏“表单驱动”：
- **先找资源再写需求**：人需要在 10 个分类、数十条记录中逐条勾选资源，再手动核对目标 Agent，最后在被资源列表挤压到视口底部的输入框里写指令；
- **资源与能力包割裂**：例如勾选了若干「对外公开访问」的网站或某套业务系统后，系统不会主动推荐 `inspect-app-web`（可用性与 TLS 证书）、`attack-surface-scan`（攻击面与安全头）或下游关联的集群/数据库；
- **派发完即散，未沉淀重复劳动**：当前仅支持「派发至任务引擎（单次执行）」和「AI 助手流式对话」，无法将一次验证有效的资源范围与核查意图**一键转为定时巡检计划**或**可复用运维剧本**。

### 1.2 资产与巡检反哺侧（机器资产详情）
当前 [machine-assets-panel.tsx](../../../components/machine-assets-panel.tsx)、[machine_inventory_store.go](../../agent/internal/server/machine_inventory_store.go) 与 [asset_monitor_bridge.go](../../agent/internal/server/asset_monitor_bridge.go) 存在两处断层：
- **硬件规格不自动回填**：`inventory_machines` 的 `cpu_count`、`memory_gib`、`disk_gib` 目前仅支持手工新增/编辑或 CSV 导入写入；无论是 Agent 宿主机采样还是受管 SSH 巡检采回的 `cpu_total_cores`、`memory_total_bytes`、`disk_total_bytes`、`os_info`、`kernel_info`（保存在 `monitor_run_items` 与 `asset_monitor_samples`），都不会自动补全台账中的「未登记」规格。
- **机器详情缺少“巡检状态与报告”**：详情页 `MachineDiagnosticPanel` 仅查询已绑定 Agent 目标的宿主样本；当机器未绑定本地 Agent（仅登记 IP）或通过「受管 SSH 巡检」扫描时，详情页只显示「机器尚未绑定 Agent 目标」，用户无法直接看出**这台机器到底有没有巡检过、最近一次是成功还是失败、失败原因是什么**。

---

## 二、核心产品架构：意图驱动派发 + 巡检反哺飞轮

```mermaid
flowchart LR
    U["用户自然语言需求 / 场景意图<br/>（如：核查所有对外公开访问站点证书与安全头）"] --> P["P1 规划与推荐层（Agent 帮人选资源）<br/>读取非秘密资产目录 + 环境标签 + 当前告警"]
    P --> C["执行计划确认卡<br/>命中资源 · 推荐能力包 · 目标 Agent · 核查提示词"]
    C --> E1["出口 1：AI 助手流式排查"]
    C --> E2["出口 2：任务引擎单次执行<br/>POST /v1/monitor/runs"]
    C --> E3["出口 3：一键沉淀为定时巡检<br/>POST /v1/monitor/schedules"]
    E2 --> R["巡检与监控证据落地<br/>monitor_run_items / asset_monitor_samples"]
    E3 --> R
    R --> B1["P0-A 自动安全回填未登记硬件规格<br/>inventory_machines (cpu/mem/disk)"]
    R --> B2["P0-A 机器详情展示最近巡检状态与原因<br/>从未巡检 / 成功 / 警告 / 失败"]
    R --> B3["P2 客户专属运维剧本 & 知识库沉淀<br/>dispatch_playbooks + kb"]
    B3 --> P
```

核心原则：**让人表达业务目标，让 Agent 承担“圈选资源、匹配能力包、执行重复巡检、回填台账与沉淀行业经验”的重复劳动**。

---

## 三、现有系统能力核验（能否正常支撑）

对照当前仓库实现，系统底座与已识别的 5 处边界/缺口如下：

| 维度 | 当前系统实际能力 | 能否直接支撑 | 已核验的边界 / 缺口 |
|---|---|---|---|
| **非秘密资产聚合** | `loadAgentResourceCatalog` 聚合 10 类资源，含环境、目标坐标、标签、业务系统部署关系 | ✅ 可直接复用 | `BusinessSystemLike.deployments` 关联了集群/命名空间/数据库，但尚未显式绑定 `website` / `repository`，当前需辅以环境/关键词关联 |
| **目标归属路由** | `resolveDispatchTargets` 自动按选中资源映射在线/离线 Agent，支持人工改选 | ✅ 可直接复用 | 暂无缺口 |
| **单次多目标任务引擎** | `POST /v1/monitor/runs` 支持 `scope_mode=targets`、多 Agent 并发、`skills`/`prompt`/`command` | ✅ 可直接复用 | 暂无缺口 |
| **定时巡检调度器** | `POST /v1/monitor/schedules`（`StartMonitorRunner`）已支持 `targets`/`tags`/`ssh_machines`/`skills`/`prompt`（8 KiB）/`command`（4 KiB）/`inputs`/`interval_seconds`（60s–7d）/`thresholds` | ⚠️ 基本可用 | 1. 写操作当前仅限平台管理员；<br>2. 传入 `inputs` 时后端校验要求 `len(skills) == 1`（`inputs_require_single_skill`） |
| **系统 Skill 与目录注入** | `plugin_catalog_inputs.go` 为 `inspect-app-web`/`attack-surface-scan` 注入 `website_urls`，为 `inspect-database` 注入 `database_refs` | ⚠️ 需小幅增强 | 脚本型 Skill 目前按目标注入**全量**站点/数据库目录；在弹窗里仅勾选子集站点跑脚本时，需新增可选子集过滤参数，否则脚本仍会扫描目标下全部站点（`prompt` 仅约束 LLM 型任务） |
| **受管 SSH 巡检** | `scope_mode=ssh_machines` + `machine_ids` 支持无本地 Agent 机器批量 SSH 巡检 | ✅ 可直接复用 | 未绑定受管 SSH 凭据的机器无法直连采样，需在详情页明确提示「缺凭据/缺中转 Agent」 |
| **巡检反哺机器台账** | `monitor_run_items.metrics` 已采集 `cpu_total_cores`/`memory_total_bytes`/`disk_total_bytes`/`os_info`/`kernel_info` | ❌ 需在 P0-A 补齐 | 当前**不会回写** `inventory_machines`，且详情页未展示按 `asset_id` 聚合的最近巡检状态与报告链接 |
| **意图规划与行业剧本** | 已有知识库（`mcp_doops_kb_read`）与监控告警汇总 | ❌ 需在 P1/P2 新建 | 尚无只读自然语言规划接口 `POST /v1/dispatch/plan`（P1）与零凭据 `dispatch_playbooks` 表（P2） |

---

## 四、分阶段落地设计

### 4.1 P0-A：机器巡检状态可见性与硬件规格安全回填

1. **安全回填规则（Backend）**：
   - 当宿主机巡检或受管 SSH 巡检成功采回硬件指标（`cpu_total_cores > 0`、`memory_total_bytes > 0`、`disk_total_bytes > 0`）并落库时，触发 `backfillMachineObservedSpecs(tx, assetID, metrics)`：
   - **只补空、不静默覆盖人工值**：仅当 `inventory_machines` 对应字段为 `NULL` 时自动写入（`cpu_count = int64(cpu_total_cores)`、`memory_gib = round2(memory_total_bytes / 1024^3)`、`disk_gib = round2(disk_total_bytes / 1024^3)`），并在审计/响应中标明来源为巡检实测；
   - **差异提示**：若台账已有人工登记值且与实测偏差超过阈值（例如 CPU 核数不同或内存/磁盘偏差 > 5%），保留原值并在详情页展示「实测规格与登记不一致，一键同步实测值」操作；
   - **边界校验**：只接收正整数 `cpu_count` 与有限正数 `memory_gib`/`disk_gib`，满足数据库 `CHECK (> 0)` 约束。

2. **机器详情巡检状态区（Backend + Frontend）**：
   - 详情接口补充按 `asset_id` 聚合的 `latest_inspection` 摘要（不要求机器已绑定本地 Agent）：
     - `status`：`never`（从未巡检）/ `pass` / `warning` / `critical` / `error` / `skipped`
     - `run_id`、`strategy`、`collector_method`、`finished_at_ms`、`reason`
     - 最新实采摘要：`os_info`、`kernel_info`、`cpu_percent`、`memory_percent`、`disk_percent`、`cpu_total_cores`、`memory_total_bytes`、`disk_total_bytes`
   - 在 [machine-assets-panel.tsx](../../../components/machine-assets-panel.tsx) 详情页新增「巡检状态与最近采样」卡片：
     - **从未巡检且无 Agent/无凭据**：显式标出「尚未巡检（请先绑定中转 Agent 与受管 SSH 凭据后点击受管 SSH 巡检）」；
     - **最近失败/跳过**：红色/警告态展示具体 `reason` 与直达 `/console?view=console&tab=tasks&sub=runs&run=<id>` 报告链接；
     - **最近成功/告警**：展示最新采样时间、OS/内核、CPU/内存/磁盘水位与实测规格。

### 4.2 P0-B：`@资源联动` 派发弹窗重构（消除表单繁琐）

1. **双栏紧凑布局**：
   - 左侧：环境/标签快捷芯片（如一键全选「对外公开访问」「仅校内访问」「生产环境」）、资源分类与多选列表（默认置顶当前存在告警/异常的资源）；
   - 右侧：已选 `@资源` 摘要、自动匹配目标 Agent、**智能推荐能力包卡片**、任务指令输入框与三出口操作区（任务说明不再被挤出首屏）。
2. **资源 → 能力包自动联动推荐映射**：
   - 选中 `website` → 推荐 `inspect-app-web`、`attack-surface-scan`，并自动填入可编辑核查重点（TLS 有效期、状态码、敏感路径暴露）；
   - 选中 `cluster` → 推荐 `inspect-k8s-cluster`；
   - 选中 `database` → 推荐 `inspect-database`；
   - 选中 `machine` → 推荐 `inspect-host`、`host-security`、`inspect-package-vuln`（无本地 Agent 机器提示走 `scope_mode=ssh_machines`）；
   - 选中 `system` → 自动展开并一键带出其关联集群命名空间与数据库资源。
3. **第三出口「一键转为定时巡检」**：
   - 在底部操作区新增「沉淀为定时巡检」（对有调度创建权限的用户可用），填写计划名称与周期（复用 `INTERVAL_PRESETS`），直接提交 `POST /v1/monitor/schedules`；
   - 若同时选中多个 Skill 或自定义子集，弹窗需遵循后端单 Skill `inputs` 校验规则（多 Skill 时不传 `inputs`，或拆分为独立定时任务），并为脚本型 Skill 补充可选子集过滤参数（如 `inputs.selected_urls` / `inputs.selected_database_ids`），在 [plugin_catalog_inputs.go](../../agent/internal/server/plugin_catalog_inputs.go) 按白名单过滤后再注入环境变量。

### 4.3 P1：Agent 帮 Agent —— 意图驱动智能圈选

1. **交互反转**：弹窗顶部（或 AI 助手内 `@派发` 快捷入口）优先提供一句话需求输入框，例如：
   - *“把所有对外公开访问的站点做一次 TLS 证书和敏感路径风险排查”*
   - *“核查示例业务系统关联集群的异常 Pod 和数据库连通性”*
2. **只读无副作用规划接口 `POST /v1/dispatch/plan`**：
   - 输入：`intent`（自然语言意图）、可选 `context_target`；
   - 执行：仅读取当前调用者授权范围内的非秘密资产目录、环境标签、当前活跃告警与内置 Skill 清单，通过受管模型或确定性规则生成结构化草案；
   - 输出「执行计划确认卡」：
     - `matched_resources`（含每项命中原因，如 `environment=对外公开访问`）
     - `recommended_skills`（含推荐理由）
     - `target_agents`（归属在线 Agent 列表）
     - `suggested_prompt` 与 `suggested_interval_seconds`
   - **强约束**：`POST /v1/dispatch/plan` 只做规划建议，**绝不直接触发任何变更或执行**，必须经用户在确认卡点击「AI 对话 / 单次执行 / 转定时计划」后才走已有审计通道落地。

### 4.4 P2：行业运维剧本与客户知识复利飞轮

1. **零凭据运维剧本（`dispatch_playbooks`）**：
   - 支持将验证有效的派发方案保存为团队可复用剧本（例如「对外站点合规巡检」「K8s 集群日常基线」「业务系统发布前检查」）；
   - 剧本保存**动态筛选条件**（如 `kind=website & environment=对外公开访问`）而非写死静态资源 ID，新登记的网站或集群会自动纳入既有剧本；
   - 剧本中禁止存储任何凭据字段、Token 或私钥。
2. **知识库与历史异常联动**：
   - 将客户高频核查口径、行业合规基线（如对外站点安全头/证书阈值、数据库只读核查规范）沉淀至 DoOps 知识库；
   - 派发单次/AI 任务时可一键附带相关知识条目引用，长期监控发现的典型异常与处置结论可回写知识库，形成“资产越完整 → 规划越精准 → 巡检越省心”的复利循环。

---

## 五、契约与安全红线（对齐 `AGENTS.md`）

1. **零凭据泄漏**：资源目录、`@资源` 上下文、规划请求与剧本元数据中只允许出现非秘密坐标（名称、地址、环境、标签、集群/实例、凭据名称与用途），严禁传递或保存任何凭据载荷。
2. **唯一调度引擎**：所有周期性巡检必须统一落库到 `monitor_schedules` 并由 `StartMonitorRunner` 调度，禁止新增第二套 Gateway 定时循环。
3. **严格多租户隔离**：规划接口、资源目录、硬件回填、机器详情巡检摘要与剧本查询均严格受 `(user, cluster, instance)` 目标授权与多租户可见性过滤约束。
4. **可审计与人机确认**：AI 圈选与建议必须经过确认卡由用户显式触发；硬件回填仅写入经验证的实采正数指标，不静默覆盖人工登记校准值。
