# DoOps 全栈场景化插件架构规范（Spec）

> 状态：权威架构规范（Phase 1 与 Phase 2 均已实施生效。Phase 3 的 S1 已落地：首页、业务态势与机器资源共享 `useMonitorOverview`，按 session 与查询参数去重 `GET /v1/monitor/overview`。业务态势只保留拓扑、影响面与安全报表；主机水位、曲线、阈值和基线采集只在机器资源。Agent 连接与用量保留隧道、版本、并发、吞吐、Token 与运行异常，任务台账和审计明细通过上下文跳转。）
> 适用范围：Gateway 插件目录与配置存储（MongoDB / SQLite）、`/v1/plugins` 与 `/v1/admin/plugins` 控制面、L2 声明式 `plugin.yaml` 热插拔全链路、`GET /v1/monitor/metrics/latest` 聚合接口、Web 控制台「扩展中心（应用看板 / 插件配置）」与 L1/L2 插件运行时。
> 相关文档：[SKILL_FIRST_INSPECTION_SPEC.md](SKILL_FIRST_INSPECTION_SPEC.md)、[SKILL_PRODUCT_DESIGN_MATRIX.md](SKILL_PRODUCT_DESIGN_MATRIX.md)、[DOOPS_WEBUI.md](../DOOPS_WEBUI.md)、[DOOPS_API_GUIDE.md](../DOOPS_API_GUIDE.md)。

---

## 1. 核心定位与架构红线

外部只读报告工作台示例见 [docodesec 交接与复核契约](../../../plugins/docodesec/references/review-policy.md)。系统包按需装配，授权边界沿用独占目标。批次、根因组和问题详情均使用通用 `resource_table`，预览不经过写操作或模型会话。

DoOps 采用 **极薄平台内核（Core Shell）+ 场景化全栈插件（Plugins）** 架构，使不同运维场景按需装配控制台能力而不破坏平台安全与开放边界：

1. **授权模型不变与统一能力访问分级**：目标授权仍是 `(user, cluster, instance)` 与平台管理员标记 `is_admin`，绝不引入按钮级 RBAC 或按操作授权。插件开关只控制控制台 UI 装配与路由可见性，**绝不**演化为权限开关；`TestPluginTablesOnlyReadByPluginFiles` 强制阻止授权、RPC、执行和巡检调度路径引用 `platform_plugin_*` 表。与双主体模型对应，所有内置 L1 插件、L2 声明式 `plugin.yaml` 插件与系统 Skill 统一声明两级访问契约 **`access: target_member | platform_admin`**（零 DDL）：
   - `target_member`（默认）：面向拥有对应目标授权的普通成员与管理员（如数据库、网站、镜像、K8s 工作负载、单目标监控、常规巡检及用户自有自定义 Skill）；
   - `platform_admin`：仅平台管理员可见、可读、可触发与可维护（如 `doops.security`、`doops.cmdb`、全部 `category: security` 安全技能/外部安全设备插件，以及任意其他分类中显式声明 `plugin.access: platform_admin` 的平台治理能力）；
   - 未显式填写 `plugin.access` 时，`category: security` 系统能力默认归属 `platform_admin`（存量已安装外部安全插件零改造立即生效），其余分类及自定义 Skill（`scope: custom`）默认 `target_member`；
   - Gateway 单一策略模块 `capability_access.go` 统一在 `GET /v1/plugins`、`GET /v1/skills`、`POST /v1/skills`（`action=run`）、`POST /v1/targets/{c}/{i}/skills/{slug}/run`、`GET/POST /v1/monitor/runs`、`GET /v1/monitor/schedules`、`GET /v1/monitor/metrics(/latest)`、`GET/POST /v1/assets/catalog`（`plugin:<slug>:<key>`）与 `mcp_doops_monitor_read` 强门禁拦截（直接越权访问返回 `403 capability_admin_required`），前端则通过单一事实源 `access` 字段驱动导航隐藏与路由守卫。
2. **绝不触碰后端运行态与 CLI**：切换场景包或隐藏插件**绝不**修改 `platform_skills.enabled`、`platform_mcp_servers.enabled` 或 `monitor_schedules.enabled`，不删除任何台账/巡检/凭据历史数据，也不阻断 CLI（`doops`）与自动化脚本。
3. **单一事实源**：内置 L1 插件与 5 套场景预设只在 `backend/agent/internal/server/plugin_catalog.go` 定义一次，导出为 `lib/plugins/builtin-catalog.json` 入库；Go 侧 `TestPluginCatalogJSONInSync` 与前端 `lib/plugins/plugins.test.mjs` 双向守卫零漂移。
4. **严格 CSP 不降级**：遵守 `next.config.mjs` 的生产安全响应头（无 `'unsafe-eval'`、`frame-ancestors 'none'`、`connect-src 'self'`），绝不支持在主窗口执行未受信任的第三方 JS。
5. **双库一致与显式兼容**：SQLite 与 MySQL（8.4 / 8.0 / 5.7.22+）共享完全一致的表结构与迁移保障；新版控制台对接旧版 Gateway（`/v1/plugins` 返回 404）时显式按 `all-in-one` 兼容渲染并向管理员展示升级提示，不做静默降级。

6. **包声明单一事实源**：核心内置 Skill 的 slug 索引只保留在运行时注册表中；名称、描述、分类、入口、目标形态和 MCP 依赖从 `skills_builtin/<slug>/SKILL.md` 与 `plugin.yaml` 解析。当前内置包首次升级仅缺少当前版本新增的 `plugin.yaml` 时，启动 seed 会补写嵌入包声明并保留管理员编辑内容；历史持久化系统 Skill 即使已退出当前内置目录，也按自身 `SKILL.md` 保持可读，存在声明时继续校验分类，旧数据库中声明与存储路径列为 `NULL` 时按空值读取；当前内置包的已有声明非法时直接失败，历史包的退役声明保留 `ui_manifest_error` 并保持 Skill 可读，不再依赖 Go 侧重复字段继续运行。

---

## 2. 内核与内置插件归属

### 2.1 平台内核 Core Shell（12 项，不可关闭）

`home`（首页，顶置独立入口，不挂孤岛分组标题）、`overview`（Agent 概览）、`ask`（AI 助手）、`terminal`（终端）、`kb`（知识库，AI 助手默认启用 `mcp_doops_kb_read`）、`credentials`（凭据，归入「资源与凭据」分组）、`audit`（审计记录）、`app-center`（应用看板，`?view=extensions&area=apps`，面向全体已登录用户的消费态聚合画廊，统一承载全部已启用的声明式 L2 看板应用，保持左侧栏固定结构）、`plugin-center`（插件配置，`?view=extensions&area=plugins`，整合「场景装配」「技能包 (Skills)」「MCP 工具服务」3 个页签；管理员默认落「场景装配」，普通成员默认落「技能包 (Skills)」）、`deploy-onboard`（首次接入）、`deploy-upgrade`（升级 Agent，[AGENTS.md](../../../AGENTS.md) 强制保留的安全升级通道）、`platform-admin`（平台管理，仅管理员，归入「交付与管理」分组）。

### 2.2 9 个 L1 第一方内置插件（`next/dynamic` 懒加载）

| 插件 ID | 名称 | 接管入口 | 目标页签 | 依赖能力（仅展示就绪态） | 能力过滤 |
|---|---|---|---|---|---|
| `doops.inspection` | 业务态势与监控 | 业务态势、机器资源、Agent 连接与用量 | `monitor` | Skill `inspect-host` | — |
| `doops.security` | DoSecurity 安全中心 | 安全中心（`?view=security[&area=overview\|surfaces\|findings\|skills\|reports]`，涵盖全局态势、纯安全风险面、漏洞处置、能力与关注规则清单、AI 安全副驾与多维双轨报告；不复制 DoOps CMDB 机器/网站全量台账，仅通过只读上下文桥消费归属与重点资产标签并深链跳转至 `doops.cmdb` / `doops.delivery`） | — | Skill `host-security`、`dosecurity-surface` | 按四大支柱（`surface/runtime/code/defense`）动态聚合全部 `category=security` 内置/外部/厂商/自定义技能（零硬编码 slug） |
| `doops.k8s` | Kubernetes 治理 | 集群资产（全局台账） | `k8s` | Skill `inspect-k8s-cluster`、MCP `doops` | 仅目标级 K8s 实时工作台与「发布工作负载」受 `kubernetes_available !== false` 门控，全局集群资产台账不受单目标状态禁用 |
| `doops.delivery` | 应用发布与交付 | 代码仓库、发布工作负载、文件工作区、CI/CD 接入 | `files` | MCP `doops` | 发布工作负载需 K8s |
| `doops.database` | 数据库治理 | 数据库 | `database` | Skill `inspect-database`、MCP `dosql` | — |
| `doops.website` | 网站与服务 | 网站 | `website` | Skill `inspect-app-web`、MCP `doops` | — |
| `doops.image` | 镜像构建与仓库 | 镜像 | `image` | Skill `inspect-container-runtime` | — |
| `doops.cmdb` | 资产登记（CMDB） | 机器资产、业务系统（并向 Agent 概览提供「Agent 可管理范围」页签） | — | Skill `inspect-host`、`asset-inventory` | — |
| `doops.automation` | 自动化与巡检 | 自动化（含兼容旧 `?area=inspection` 书签） | `tasks` | — | — |

### 2.3 核心内置 L2+ 声明式能力插件（14 个 Core Builtin System Skills + `plugin.yaml`）

全部 14 个平台核心内置系统 Skill（以 `backend/agent/internal/builtinskills/skills_builtin/` 包目录为唯一事实源） 均具备完整 L2+ `plugin.yaml` 产品清单（逐 Skill 详细页面与交互设计见 [SKILL_PRODUCT_DESIGN_MATRIX.md](SKILL_PRODUCT_DESIGN_MATRIX.md)）。全部已启用的声明式 L2 插件统一从 Core Shell 入口 **「应用看板」**（`app-center`，`?view=extensions&area=apps`）浏览与进入，不再逐一追加到左侧导航栏；`plugin.yaml` 的 `ui.slots.sidebar` 字段继续保持解析兼容（用于排序权重等元数据，不再改写左侧栏菜单）。其中 **5 个独立领域工作台**（`asset-inventory`、`machine-workload-discovery`、`gpu-governance`、`host-security`、`attack-surface-scan`）开启侧栏挂载（`sidebar.enabled: true`），其余 9 个与 L1 内置模块职责重叠或专项巡检类 Skill（`inspect-*`）收口为 `sidebar.enabled: false`（继续通过「自动化」、目标页签与首页「专项应用监测」提供服务，避免侧栏被纯巡检脚本刷屏）；全部核心内置 Skill 受 `isBuiltinSystemSkill` 保护（`builtin: true`、`can_delete: false`，不可删除仅可覆盖或重置）：

| 插件 ID | 关联 Skill（伴生 Agent Skill） | 默认所属场景 | 首页卡 | 核心视图与交互能力 |
|---|---|---|---|---|
| `skill.inspect-host` | `inspect-host`（`shell`） | `host-security-ops`、`ai-compute-cluster`、`all-in-one` | ✓ | 主机 CPU/内存/去重磁盘/I/O/M1–M8 基线、`mounts` 资源表、`vm-diag`/`vm-sysctl-plan` 操作台 |
| `skill.machine-workload-discovery` | `machine-workload-discovery`（`shell`） | `all-in-one`、`app-delivery-web`、`host-security-ops`、`ai-compute-cluster` | — | 零 Token 挖掘数据库/运行时（Java/Python/PHP/Node/Go）/业务系统及版本、`workloads` + `suggested_tags` 双表、一键合并同步至机器资产 |
| `skill.gpu-governance` | `gpu-governance`（`shell`） | `ai-compute-cluster`、`all-in-one` | ✓ | NVIDIA GPU 利用率/显存/温度/ECC、阈值表单、`gpus` 单卡资源表、`gpu-zombie-check`/`gpu-thermal-plan` |
| `skill.inspect-k8s-cluster` | `inspect-k8s-cluster`（`k8s`） | `ai-compute-cluster`、`app-delivery-web`、`all-in-one` | ✓ | 仅 K8s 目标可见；Node/Pod/PVC/事件、可选 `NAMESPACE` 的 `pod_usage` Top100 资源表、`k8s-triage`/`k8s-remediate-plan` |
| `skill.host-security` | `host-security`（`shell`） | `ai-compute-cluster`、`host-security-ops`、`all-in-one` | ✓ | 挖矿/代理/SSH/补丁综合治理、灵敏度枚举、`findings_list` 根因归并、`sec-triage/harden/contain` |
| `skill.dosecurity-surface` | `dosecurity-surface`（`dosecurity`） | `ai-compute-cluster`、`app-delivery-web`、`host-security-ops`、`all-in-one` | ✓ | 关注漏洞与暴露面扫描（`pillar: surface`）：联动 `website_urls`/`website_domains` 与零 DDL `catalog_schemas`（`focus_rules`、`focus_ports`），6 套模块化只读规则包（Spring/Java、中间件控制台、源码配置与备份泄露、OWASP/CORS/Cookie、TLS/DNS、高危端口与可选白名单 Nuclei）+ 管理员自定义关注清单 |
| `skill.inspect-container-runtime` | `inspect-container-runtime`（`shell`） | `app-delivery-web`、`host-security-ops`、`all-in-one` | ✓ | 仅 Docker/Linux 目标；`containers` 资源表、Top8 内存图、`container-inspect/ops-plan/ops-apply` |
| `skill.inspect-app-web` | `inspect-app-web`（`doweb`） | `app-delivery-web`、`all-in-one` | ✓ | 联动 `website_urls` 探活 HTTP/TLS 证书与 `nginx -t`、`endpoints` 资源表、`web-avail-check`/`web-cert-plan` |
| `skill.attack-surface-scan` | `attack-surface-scan`（`dosecurity`） | `host-security-ops`、`app-delivery-web`、`all-in-one` | ✓ | 联动 `website_urls` 低速只读扫描 OWASP 安全头、8 类敏感路径（抗 SPA 误报零回显）、根因评分与报告导出 |
| `skill.inspect-database` | `inspect-database`（`dosql`） | `app-delivery-web`、`all-in-one` | ✓ | AI 驱动 + `required_mcp: dosql` + `database_refs`、零明文凭据只读体检、`db-health-check`/`db-schema-plan` |
| `skill.inspect-package-vuln` | `inspect-package-vuln`（`shell`） | `host-security-ops`、`all-in-one` | — | 零 Token 盘点 dpkg/rpm/apk 核心组件与待升级补丁、`packages` 资源表、`pkg-audit-plan`/`pkg-upgrade-apply` |
| `skill.inspect-proxy-evasion` | `inspect-proxy-evasion`（`shell`） | `host-security-ops`、`all-in-one` | — | 零 Token 扫描代理进程/端口/脱敏环境变量、`suspect_processes` 资源表、`proxy-trace-check`/`proxy-contain-apply` |
| `skill.asset-inventory` | `asset-inventory`（—） | `all-in-one`、`app-delivery-web`、`host-security-ops`、`ai-compute-cluster` | ✓ | 一句话资产需求解析为结构化查询或变更计划，复用 Gateway `/v1/assets/*` 接口，预览确认后受审计写入 |
| `skill.image-registry-discovery` | `image-registry-discovery`（`image-build`） | `all-in-one`、`app-delivery-web`、`ai-compute-cluster` | — | 零 Token 发现 Harbor 仓库与运行镜像，采集 Tag/Digest/容量与 Trivy 漏洞摘要并同步镜像台账 |
| `skill.inspect-crypto-mining` | `inspect-crypto-mining`（`shell`） | `host-security-ops`、`all-in-one` | — | 零 Token 只读扫描挖矿进程、异常临时进程、代理线索、SSH 基线与待更新补丁 |

### 2.4 外部可安装全栈插件（零内核代码耦合，`PLG-03`）

DNS（`plugins/dodns/`）与 Email（`plugins/doemail/`）等可选运维领域能力已彻底解耦为**外部自包含可安装插件包**，不编译进 `doops-gateway`/`doops-agent` Go 二进制、不打入 Agent 基础镜像、不在核心前端硬编码字段或菜单；管理员可通过「插件配置 → 技能包 (Skills) → 安装插件包 (.zip)」或 `POST /v1/skills`（`scope: "system"`）统一完成安装与彻底卸载（`builtin: false`、`can_delete: true`），并在「插件配置 → 场景装配」按需控制 L2 界面显隐：

- **自声明资产目录（`catalog_schemas[]`）**：复用 `inventory_resource_catalog`（零 DDL），以 `kind = "plugin:<slug>:<key>"` 动态存储并校验（字段类型仅限 `domain | host | ip | port | label | enum`，严格拒收含 `secret`/`token`/`password`/`key` 等敏感命名键）；巡检执行时自动批量注入 `DOOPS_PLUGIN_*` 环境变量，前端 `<InlineCatalogManager>` 完全按 `manifest.catalog_schemas` 动态渲染表单与列表。
- **插件自带独立 MCP Server（`mcp_server`）**：插件包内可随附独立 stdio MCP 脚本（如 `${SKILL_DIR}/mcp/server.py` / `server.mjs`），管理员安装/启停/卸载系统插件时由 Gateway 自动向 `platform_mcp_servers` 完成注册、同步开关与清理（严禁覆盖内核 `doops`/`dosql`、严禁 `sh`/`bash` 命令与 `${SKILL_DIR}` 路径逃逸）；Agent 侧 `mcp_agent.go` 安全展开 `${SKILL_DIR}`，按 `target_modes`、`read_tools` 与 `apply_tools` 计算目标形态和会话级工具边界，将外部插件的 `ask --apply` 隔离在「自身声明 MCP + 受审计 `Bash`」，不泄漏任何核心写 MCP 或其他插件工具。

Core MCP 与外部插件 MCP 使用同一工具协议，但拥有不同的注册边界：`doops`/`dosql` 的工具由 Go Core contract 驱动并在启动 seed 校验；插件 MCP 的工具只能来自自身 `plugin.yaml` 的 `read_tools`/`apply_tools` 与现场 `tools/list` 的交集。

### 2.5 Core MCP 与外部插件 MCP 的边界

- **Core MCP**：`doops` 与 `dosql` 是平台执行内核的一部分，负责目标授权、凭据边界、审计、变更前校验、变更后验证与回滚证据。它们使用 MCP 协议提供工具，但工具处理器、参数 schema、目标形态门禁和运行时 attestation 必须由 Go 确定性代码实现。
- **外部插件 MCP**：`plugins/<slug>/plugin.yaml` 声明独立 MCP Server、`target_modes`、`read_tools` 与 `apply_tools`；Gateway 持久化声明，Agent 只暴露目标形态匹配、声明允许且现场 `tools/list` 已探测到的工具。外部插件不能通过返回额外工具扩大权限，也不能注册 `doops`/`dosql` Core 域。
- **AI 原生分工**：AI 读取 Skill 包、规划步骤、选择已授权工具、关联结果并生成解释；内核代码只决定“能否执行、对哪个目标执行、使用哪些凭据、留下什么证据”。把领域知识写进 Skill 包，把安全边界留在确定性内核，避免把授权逻辑交给提示词或模型。
- **注册期一致性**：Gateway 启动 seed 会校验 Core MCP 声明与实际 `tools/list` 定义集合；不一致直接阻断启动。存量系统 Skill 包首次升级时若仅缺少当前版本新增的 `plugin.yaml`，启动会补写嵌入包中的声明并保留管理员编辑的 `SKILL.md` 与附件；已有声明非法时仍直接阻断启动。插件 MCP 的探测结果只用于收窄到声明白名单，不会把探测结果反向提升为授权。

---

## 3. 场景包与生效规则

### 3.1 内置 5 套场景预设

| 场景 ID | 名称 | 默认启用的 L1 插件 | 默认启用的核心内置 L2+ 插件 |
|---|---|---|---|
| `all-in-one` | 全功能模式（存量升级默认） | 全部 8 个 L1 插件 | 全部 14 个核心内置 L2+ 插件（含 9 个首页卡片）；已安装的外部 `opt_in: true` 插件默认关闭、按需启用 |
| `ai-compute-cluster` | AI 算力 / 高校集群 | `doops.inspection`、`doops.k8s`、`doops.cmdb`、`doops.automation` | `skill.inspect-host`、`skill.machine-workload-discovery`、`skill.gpu-governance`、`skill.inspect-k8s-cluster`、`skill.host-security`（5 个） |
| `app-delivery-web` | 应用交付与 Web 运维 | `doops.inspection`、`doops.k8s`、`doops.delivery`、`doops.database`、`doops.website`、`doops.image`、`doops.automation` | `skill.machine-workload-discovery`、`skill.inspect-k8s-cluster`、`skill.inspect-container-runtime`、`skill.inspect-app-web`、`skill.attack-surface-scan`、`skill.inspect-database`（6 个） |
| `host-security-ops` | 主机与安全合规运维 | `doops.inspection`、`doops.cmdb`、`doops.automation` | `skill.inspect-host`、`skill.machine-workload-discovery`、`skill.host-security`、`skill.inspect-container-runtime`、`skill.attack-surface-scan`、`skill.inspect-package-vuln`、`skill.inspect-proxy-evasion`（7 个） |
| `minimal-workbench` | 极简 AI + 终端工作台 | 无（仅保留 Core Shell） | — |

### 3.2 生效公式与写入语义

- **L1 内置插件 `P`**：`effective(P) = (P ∈ overrides) ? overrides[P].enabled : (P ∈ scenario(active).defaults)`。
- **系统 L2 插件 `skill.S`（`scope == "system"`）**：`effective(skill.S) = skill(S).enabled ∧ ui_manifest_valid(S) ∧ ((skill.S ∈ overrides) ? overrides[skill.S].enabled : (!manifest.plugin.opt_in ∧ (manifest.scenarios 为空 ∨ active ∈ manifest.scenarios)))`。当 `plugin.opt_in: true` 时不允许同时声明 `scenarios[]`，默认在所有场景下 `scenario_default = false`，仅当管理员通过「插件配置 → 场景装配」显式打开开关（写入覆盖）后挂载。
- **自定义 L2 插件 `skill.S`（`scope == "custom"`）**：`effective(skill.S) = skill(S).enabled ∧ ui_manifest_valid(S)`，不进入 `platform_plugin_overrides`，且仅向所有者本人（`owner_is_me === true`）返回并在「应用看板」展示（绝不污染管理员或其他用户的导航；管理员与用户均在「插件配置 → 技能包 (Skills)」统一管理 `.md`/`.zip` 上传、启停与删除）。对于定时巡检（`POST /v1/monitor/schedules` 与 `scheduled` 调度器），自定义 Skill 严格失败关闭：仅当创建者为平台管理员、本人拥有该自定义 Skill、`scope_mode == "targets"` 且所选目标均已通过 `SkillAllowedOnTarget` 持久化绑定时才允许创建与执行；非管理员、他人自定义 Skill、非 `targets` 范围（`all_online`/`tags`）或未绑定目标一律拒绝（`custom_skill_schedule_forbidden` / `custom_skill_schedule_requires_targets` / `skill_target_not_bound`）。
- **`apply_scenario`**：更新 `scenario_id`，清空全部 `platform_plugin_overrides`，`revision + 1`。
- **`set_plugin`**：接受内置 L1 `doops.*` 或已存在且具备有效 `plugin.yaml` 的系统 L2 `skill.<slug>`（拒绝 Core ID 与自定义 L2 Skill）。若目标值等于当前场景默认值则删除覆盖行，否则写入覆盖行，`revision + 1`。
- **`clear_override`**：管理员清理 `stale_overrides` 中的陈旧 ID，`revision + 1`。
- **`reset`**：重置为 `all-in-one` 并清空全部覆盖行，`revision + 1`。

---

## 4. L2 声明式 `plugin.yaml` 热插拔规范（Phase 2 生效）

### 4.1 唯一解析端与同步过滤

- Gateway 使用 `gopkg.in/yaml.v3`（`KnownFields(true)` 严格模式 + 单文档检查）解析 Skill 包根目录可选 `plugin.yaml`，校验通过后将规范 JSON 写入 `platform_skills.ui_manifest_json`（错误写入 `ui_manifest_error`）；**浏览器只消费 JSON，不引入 YAML 解析器**。
- `POST /v1/skills` `action=upsert` 遇到非法 `plugin.yaml` 时直接返回 `400 invalid_plugin_manifest`（含字段路径）并原子拒绝落盘。
- 手工修改磁盘 `plugin.yaml` 时，读取路径比对包 `sha256` 漂移自动触发重解析并刷新数据库索引。
- `syncOneSkillToAgent` 下发 `doops_skill_sync` 前通过 `filterAgentSyncSkillFiles` **显式剥离 `plugin.yaml`**，避免前端 UI 声明进入 `/root/.agent/skills/<slug>/`。

### 4.2 `plugin.yaml` 校验红线

- 文件大小 `<= 32 KiB`；`apiVersion: doops.sh/v1alpha1`、`kind: SkillPlugin`；`plugin.id` 省略或严格等于 `skill.<slug>`；文本字段纯文本无控制字符（`name/label/title <= 24` rune、`description <= 200` rune）；图标归一化至 20 项白名单 Lucide 图标（越界回退 `layers`）；`scenarios[]` 必须命中 5 套内置场景 ID。
- **`ui.inputs[]`（上限 16 项）**：键匹配 `^[A-Z][A-Z0-9_]{0,31}$`；类型严格限定 `number | boolean | select | credential_ref | namespace | repository_version`，**严禁自由文本 `text` 类型**（直接 `400 invalid_plugin_manifest`）；`namespace` 是结构化标识符（DNS-1123 label，最长 63 字符），只用于收窄 K8s 命名空间，不是自由文本通道。
- **`repository_version`** 仅作单目标、单技能手动任务的唯一必填输入 `REPOSITORY_VERSION`。调用方传入 `{repository_id,branch}`。Gateway 核对目标与目录归属，由目标 Agent 核对 CNB 仓库身份、分页读取分支，在提交时按分支名精确匹配最新提交。仅使用已登记的公开仓库或显式绑定的目标 Git 凭据。受理返回 HTTP 202 和巡检 ID，同进程同目标、技能、分支和版本在执行中重复请求返回 409。脚本通过 `DOOPS_RUN_ID`、`DOOPS_INPUT_REPOSITORY_BRANCH` 和 `DOOPS_INPUT_REPOSITORY_VERSION`（目录 ID 加 `@` 和固定提交）取得绑定。交付须提供 Markdown 与包含 `run_id`、`repository_branch`、`repository_version`、`target`、`delivery_complete: true` 和检查项的 JSON。下载时在详情请求中传 `branch` 和 `version`，失败、错批、截断或摘要失配返回 409。控制台停用自动采集和跨任务最近结果填充。
- **`ui.presets[]`（上限 8 项）**：`mode` 仅限 `script | agent`；`inputs` 键必须全部已在 `ui.inputs` 声明且值合法；`agent` 模式必须提供非空 `prompt`（`<= 2000` rune）。
- **`ui.views[]`（上限 8 项）**：支持 `kpi_grid | checks_table | charts | trend_series | artifact_viewer | resource_table | findings_list`；指标键匹配 `^[a-z0-9_.-]{1,96}$`。`resource_table` 须声明合法 `source_key` 与 1..8 列（`text | badge | code | number`），可选绑定已声明的 `row_action_id`；`findings_list` 自动接入平台根因封顶评分引擎与覆盖缺口提示。
- **`ui.actions[]`（上限 6 项）**：声明就地受控操作面板动作（`mode: check | plan | apply`，绑定 `skill`、可选 `credential_use` 与 `prompt_template`），通过既有受审计 `doops_agent_prompt` 流式返回真实执行证据，绝不绕过 `doagentAllowedTools` 变更白名单。
- **`capabilities.catalog_inputs[]`（仅系统 Skill 生效）**：由 Gateway 通用声明式注册表（`plugin_catalog_inputs.go`）统一校验并单次批量查询核心 `inventory_resource_catalog`（`website`/`database`/`image`）或目标/集群级只读聚合上下文，白名单支持 `website_urls`（`DOOPS_INSPECT_URLS`）、`website_domains`（`DOOPS_INSPECT_DOMAINS`）、`database_refs`（`DOOPS_CATALOG_DATABASES`）、`image_refs`（`DOOPS_CATALOG_IMAGES`）、`image_registry_sources`（`DOOPS_IMAGE_REGISTRY_SOURCES`）、`target_audit_sessions`（`DOOPS_CATALOG_TARGET_AUDIT_SESSIONS`，按单目标下发脱敏去噪后的近 24 小时用户身份与会话审计索引）、`fleet_health_digest`（`DOOPS_CATALOG_FLEET_HEALTH_DIGEST`，按集群下发脱敏后的 Agent 在线态、高水位资源热点、活跃阈值告警与未恢复异常巡检摘要）与 `security_posture_digest`（`DOOPS_CATALOG_SECURITY_POSTURE_DIGEST`，动态汇总 DoSecurity 四大安全支柱异常与近期认证暴破/越权拦截摘要），自定义 Skill 绝不触发目录自动注入。
- **`capabilities.catalog_outputs[]`（零 DDL 动态资产同步回写）**：白名单支持 `repository`（幂等同步至 `inventory_resource_catalog` 代码仓库目录）与 `website`（经既有 `businessInventoryStore` 乐观锁与平台管理员鉴权幂等同步至 `BusinessSystem.websites[]`）。插件脚本在巡检输出尾部附带 gzip+base64 压缩的 `<!--DOOPS_CATALOG_SYNC_GZ:...-->` 载荷（展示前由 Gateway 剥离，支持单次携带多段不同 `kind` 载荷）。`website` 同步按规范化 URL 优先匹配已有业务系统防重复建档，更新时传 `Deployments: nil` 完整保留既有部署与 `verified_at`、保护人工 `owner` 与跨目标归属、对变更站点即时触发 `notifyResourceCatalogChange` 刷新在线 Agent `target.json`；当声明 `authoritative_scope: true` 时仅对缺失站点生成 `catalog.website.stale` 告警供人工审阅，绝不自动删除已有资产。
- **`catalog_schemas[]`（上限 4 组，每组 1..6 字段）**：允许任意插件自声明领域资产或只读规则目录 Schema，零 DDL 存储于 `inventory_resource_catalog`（`kind = "plugin:<slug>:<key>"`），`env_var` 须匹配 `^DOOPS_PLUGIN_[A-Z0-9_]{1,40}$`，字段类型仅限 `domain | host | ip | port | label | enum | path`（`path` 严格限定 `/` 开头的安全相对探针路径，禁止 `..`/`//`/`://`）且强制拒收含 `secret`/`password`/`token`/`key`/`credential` 等敏感命名键，安装后由 `<InlineCatalogManager>` 动态渲染表单并在系统插件执行（包括目标 Agent 与 `scope_mode: ssh_machines` 受管 SSH 主机巡检）时自动注入 `DOOPS_PLUGIN_*`（逗号分隔主字段，向后兼容）与 `DOOPS_PLUGIN_*_JSON`（全量已校验非密结构化数组，上限 16 KiB）。`plugin.pillar` 可选声明所属安全能力支柱（`surface | runtime | code | defense`），供安全中心零硬编码动态分组。
- **`schedule_template`（可选）**：`scope_mode` 支持 `all_online | targets | tags | ssh_machines`，允许受管 SSH 采集类外部插件原生声明主机巡检默认模板。
- **管理员原位晋升**：平台管理员通过 `POST /v1/skills`（`action: "upsert"`, `scope: "system"`）可将已有自定义插件原位晋升为系统插件，保留执行计数与目标绑定；非管理员尝试跨 `scope` 晋升固定返回 `403 system_skill_admin_required`。
- **`mcp_server`（可选，单插件最多 1 个）**：允许外部插件声明随包附带的独立 stdio MCP（如 `command: python3` / `node`，`args: ["${SKILL_DIR}/mcp/server.py"]`）或受控 HTTP/SSE MCP；严格禁止使用内核保留标识 `doops`/`dosql`、禁止 `sh`/`bash` 等 shell 解释器命令、禁止 `${SKILL_DIR}` 路径逃逸与内联密钥参数。`target_modes` 约束 MCP 允许运行的目标形态，`read_tools` 与 `apply_tools` 是该 MCP 的授权声明，分别约束普通会话和 `--apply` 会话。Gateway 将三组声明同步到 `platform_mcp_servers`，Agent 只把目标形态匹配且同时出现在声明集合与现场 `tools/list` 探测结果中的工具加入白名单，未声明工具即使被探测到也不会获得调用权限。管理员安装、启停或卸载系统插件时由 Gateway 自动同步至 `platform_mcp_servers`。

### 4.3 `inputs` 全链路执行与 `credential_ref` 安全边界（T2）

- `POST /v1/monitor/runs` 与 `POST /v1/monitor/schedules`（`create`/`update`，持久化至 `monitor_schedules.inputs_json`）均支持可选 `inputs`：
  - **单 Skill 硬约束**：传入非空 `inputs` 但 `len(skills) != 1` 时返回 `400 inputs_require_single_skill`。
  - **强校验与防泄露**：未声明键返回 `400 unknown_plugin_input`；类型/范围/枚举违规或疑似内联凭据明文返回 `400 invalid_plugin_input`。
  - **`credential_ref` 失败关闭与脚本运行时物化**：名称须为合法小写资源名（否则 `400 plugin_credential_ref_invalid`），必须已激活、有已发布 active 版本且已授权绑定到本次运行范围内的每一个目标（否则 `400 plugin_credential_ref_unbound` 或 `403 monitor_target_forbidden`）；定时计划在运行期以计划创建者身份（`ScheduleCreatedBy`）按目标复检绑定状态。提示词/命令行参数/审计与证据字段中**只传递凭据资源名，绝不携带载荷**；当确定性脚本（`exec_mode: script` / `entrypoint`）声明 `type: credential_ref` 且用途为 `opaqueSecret` 时，Gateway 仅通过内部受审计私有通道 `doops_credential_materialize`（`RuntimeEnvOnly=true`）在目标 Agent 的工作区外临时目录（`0700`）生成 `0600` JSON 文件并向脚本注入文件路径变量 `DOOPS_CRED_FILE_<KEY>`，脚本结束后立即覆零销毁并标记物化记录为已清理。
- **注入方式**：Gateway 将通过校验的输入以结构化定界块 `<<DOOPS_INPUTS>>...<<END_DOOPS_INPUTS>>` 附加至 doagent 提示词，并在 `evidence.inputs` 中记录脱敏值。

---

## 5. 数据存储与控制面 API

### 5.1 双库 Schema（SQLite & MySQL）

- `platform_plugin_config`：单行表（`id='default'`），保存 `scenario_id`、`revision`、`updated_by`、`updated_at_ms`。
- `platform_plugin_overrides`：保存偏离当前场景默认值的覆盖行（`plugin_id`、`enabled`、`updated_by`、`updated_at_ms`）；删除自定义 Skill 时自动清理残留覆盖行。
- Phase 2 扩展列：`platform_skills.{ui_manifest_json, ui_manifest_error}` 与 `monitor_schedules.inputs_json`（SQLite `TEXT NOT NULL DEFAULT ''/'{}'`，MongoDB 文档字段默认空值，全部写入显式传值）。

### 5.2 HTTP 接口与审计

- **`GET /v1/plugins`**（任意已登录用户；BFF `GET /api/plugins`）：返回 `supported`、`configured`、`scenario_id`、`revision`、`customized`、`scenarios[]`、`plugins[]`（含 8 个 L1 与可见 L2 声明式插件及 `manifest` / `manifest_error` / `owner_is_me`）与 `stale_overrides[]`，支持 `ETag` / `If-None-Match` `304`。
- **`POST /v1/admin/plugins`**（仅平台管理员；挂 `auditAdminMutation`；BFF 复用 `/api/admin/plugins`）：严格 `DisallowUnknownFields`、`expected_revision` 409 乐观锁、`dry_run` 差异预览、审计不可用 503 fail-closed。
- **`GET /v1/monitor/metrics/latest`**（任意已登录用户；BFF `GET /api/monitor/metrics/latest`）：支持精确按对查询 `?pairs=<skill>:<key>,...`（单批上限 64 对）与向后兼容 `?skills=<csv>&keys=<csv>`（单批上限 24 Skill / 96 Key），按 `(skill_slug, metric_key)` 独立有限扫描彻底消除高频 Skill 饥饿效应，并按调用者已授权目标聚合每台目标最新采样点；前端 `<HomePluginWidgetGrid>` 无硬上限截断，自动按 32 对/批并发拉取并支持分类筛选、自定义显隐与渐进展开。

---

## 6. 前端运行时契约

- **防闪烁启动与同步**：登录态就绪后优先读取 `sessionStorage` 缓存渲染侧栏，携带 `If-None-Match` 增量刷新（window focus + 60s 轮询），登出清缓存。
- **顶层视图域拆分与侧栏 6 分组**：
  - 顶层 `ConsoleView` 严格按领域拆分，彻底消除原 `AssetInventory` 多域杂烩：`assets`（CMDB 资产台账：`machines | clusters | systems`，由 `<AssetInventory>` 独立承接）、`observability`（监控中心：`situation | monitor | board`，由 `<ObservabilityHub>` 独立承接）、`extensions`（扩展中心：`apps | plugins`，由 `<ExtensionsHub>` 独立承接）。
  - 左侧栏由 `lib/console-views.ts` 统一声明 `CONSOLE_NAV_GROUPS`：顶置无标题 `首页`，下方收敛为 **6 个均衡分组**（`运维工作台`、`监控中心`、`资产台账`、`资源与凭据`、`扩展中心`、`交付与管理`），消除全部单条目孤岛分组，且任一角色下均不渲染空分组标题。
- **统一旧 URL 归一化（单入口契约）**：所有历史书签与别名统一在 `lib/console-url.ts` 的 `parseConsoleSearch` 入口一次性归一化为规范顶层视图，组件层不散落重复兼容分支：
  - `?view=assets&area=situation|monitor|board` → `?view=observability&area=situation|monitor|board`
  - `?view=assets&area=apps|plugins` → `?view=extensions&area=apps|plugins`
  - `?view=assets&area=skills` / `?view=skills` → `?view=extensions&area=plugins&sub=skills`
  - `?view=assets&area=mcp` / `?view=mcp` → `?view=extensions&area=plugins&sub=mcp`
  - `?view=assets&area=inspection[&run=...]` → `?view=console&tab=tasks[&sub=runs&run=...]`
  - `?view=console&tab=assets` → `?view=console`（`overview`）；`?view=console&tab=monitor` → `?view=observability&area=monitor&sub=target`
- **消费态与治理态分工及非管理员权限矩阵**：左侧栏结构固定，不再把声明式 L2 插件逐项追加进侧栏；**「扩展中心」**分组固定展示 Core Shell 入口 **「应用看板」**（`app-center`，`?view=extensions&area=apps`，消费态）与 **「插件配置」**（`plugin-center`，`?view=extensions&area=plugins`，管理态，内置 **「场景装配」「技能包 (Skills)」「MCP 工具服务」** 3 个页签）：
  - **「应用看板」与 `view === "plugin"`（全员按授权开放）**：作为全部已启用且可见 L2 声明式看板应用的唯一聚合画廊，对平台管理员与普通成员共同开放；后端 `GET /v1/plugins`（过滤 `owner_is_me` 与已绑定授权目标的系统 Skill）与 `GET /v1/monitor/metrics/latest`（按 `UserCanUseTarget` 过滤聚合指标）确保零越权。进入任一 L2 看板（`?view=plugin&plugin=skill.<slug>`）时侧栏自动高亮「应用看板」，`<SkillPluginHost>` 顶栏提供「← 返回应用看板」与「插件配置」。
  - **「插件配置」角色默认落点与只读边界**：平台管理员默认进入 **「场景装配」**（专注 5 套场景预设切换与 L1/L2 界面显隐开关，不充当应用启动器、不重复承担 `.zip` 上传卸载）；普通成员默认落入 **「技能包 (Skills)」**管理本人自定义 `.md`/`.zip` 技能包与只读查看系统技能包；普通成员切换到「场景装配」或「MCP 工具服务」时呈现明确只读提示且隐藏全部管理员写操作（不产生 403 死按钮）。
  - **「插件配置 → 技能包 (Skills)」**统一收口 `.md`/`.zip` 技能包与含 `plugin.yaml` 外部插件包的上传/安装、启停、Agent 挂载与卸载生命周期，列表通过元数据徽标明确区分「含独立看板」「纯 AI 技能」与「plugin.yaml 异常」，变更后自动刷新 `pluginState`。
  - **L2 工作台非管理员门控**：`<SkillPluginHost>` 中调用 `POST /v1/monitor/schedules` 的「开启定时巡检」按钮严格按 `isAdmin` 门控（非管理员展示「定时巡检计划由平台管理员创建」只读徽标）；`<AssetInventoryWorkbench>`（`skill.asset-inventory`）对平台级 CMDB（`machines` / `systems` / `workspace`）写入严格按 `isAdmin` 门控并提示，普通成员仍可只读盘点或写入授权目标的 `catalog` 目录；`<InlineCatalogManager>` 走 `/v1/assets/catalog` 后端自身 per-user / per-target 授权过滤。
  - **「首页专项应用监测」**（`<HomePluginWidgetGrid>`）与 **「应用看板」**（`<AppCenterPanel>`）共享 `usePluginLatestMetrics` Hook，按 32 对/批并发拉取 `/api/monitor/metrics/latest?pairs=...`（10s 超时独立降级，无硬上限截断）；首页卡片仅作轻量指标预览，目标概览仅作按 `capabilities.target_modes` 过滤的单目标级上下文页签（`plugin:skill.<slug>`）。
- **全局网络错误横幅归一化**：`ConsoleShell` 顶层通过 `resolveConsoleErrorBanners` 统一检测浏览器断网（`offline`）与 `NetworkError`：当断网或服务不可达时，全局仅展示唯一一条连接中断横幅及统一的「重试连接」按钮（同时触发 `refresh` 与 `refreshPlugins`），不再叠加渲染 `targetsError` 与 `plugin-error-banner`；`AppCenterPanel` 与 `PluginCenterPanel` 内部不重复渲染 `pluginError` 横幅。网络正常但单个接口返回 4xx/5xx 业务报错时，保留明确的单条业务错误提示，绝不吞错。
- **`<SkillPluginHost>` 渲染与诚实空态**：由 `next/dynamic` 懒加载并包裹 `<PluginErrorBoundary>`；当 `kpi_grid` 声明的指标键在本次运行中未产出时，明确显示「本次运行未输出 `<key>`」，绝不伪造 `0`。
- **停用态与跨页守卫**：访问已停用 L1/L2 URL 时拦截渲染 `<PluginDisabledState>`；页内中途被停用保留当前页并顶部提醒；所有跨视图跳转经 `canNavigateDestination` 统一守卫。

---

## 7. 后续规划边界（Phase 3，尚未实现）

- **Phase 3（按需规划）**：若确有第三方复杂大屏/自定义交互视图需求，再引入 L3 `sandbox="allow-scripts"` 受控 `iframe` 协议（`doops.plugin.v1`）。
