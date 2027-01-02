# 能力包优先巡检与能力框架规范（Spec）

> 状态：权威架构规范（生效中）。
> 适用范围：Gateway 巡检调度与产物存储、Agent 能力包/工具服务运行时、Web 控制台「能力包管理 / 工具服务管理 / 自动化」。
> 相关文档：[DOOPS_WEBUI.md](../DOOPS_WEBUI.md)、[DOOPS_API_GUIDE.md](../DOOPS_API_GUIDE.md)、[CREDENTIAL_RESOURCES.md](../CREDENTIAL_RESOURCES.md)。

---

## 1. 核心架构原则（红线）

DoOps 平台层定位为 **极薄的通用运维与巡检框架**，不承载写死的业务巡检逻辑：

1. **Skill-First（一切巡检能力 100% 进 Skill 包）**
   - 严禁在平台核心保留 `builtin_strategy` / `strategy_id` 双轨后门。
   - 所有系统预置巡检（主机、容器运行时、Kubernetes、Web/应用服务、数据库、违规代理、补丁合规）与用户自定义巡检，统一以 **自包含的 Skill 目录包** 存在。
   - 在控制台修改任意 Skill 的 `SKILL.md` 或 `scripts/` 脚本后，下次执行必须立即反映修改，不允许绕开 Skill 文件走硬编码逻辑。
   - Gateway 只负责 Skill 包索引、授权、同步和执行证据。带确定性 `entrypoint` 且未显式声明 `exec_mode: agent` 的 Skill，在目标 Agent 完成同步后先通过受审计的 `doops_shell` 执行入口脚本，产出基础采集结果；提示词巡检和显式 `exec_mode: agent` 的 Skill 通过目标 Agent 的 doagent 加载 `SKILL.md`。采集阶段不依赖模型终态。
   - **巡检能力的唯一来源是 Skill 包。** 原生采集器（`vm_host` / `ssh_host` / `k8s_cluster` / `container_runtime` / `app_service` / `database_service` 六条 `builtin_strategy`）与内部工具 `doops_monitor_inspect` 已整体退役，代码中不再存在；新增巡检能力只能新增或修改 Skill 包，不得复活任何原生采集分支。
   - 请求仍携带 `strategies` 或 `ssh_hosts` 时，服务端一律返回 `400`（`strategies_removed` / `ssh_hosts_removed`）并提示改用 `skill/actions`，不得静默忽略。历史 run 记录的 `strategy` 字段只读展示，不再参与分派。
   - 请求体使用严格字段校验，未知字段返回 `400 invalid_monitor_run_json`。历史 run 记录的 `strategy` 字段只读展示，不再参与分派。
2. **MCP 为纯粹工具能力层**
   - 「工具服务管理」统一治理内置 MCP（`doops`、`dosql`）与自定义外部 MCP（`stdio` / `http` / `sse`），提供真实的 JSON-RPC 2.0 `initialize` + `tools/list` 探测与原子热同步（写入 `/root/.agent/doops-mcp-servers.json` 并合并进 `/root/.agent/settings.json` 与 `do-agent` 允许工具列表）。
   - 「AI 助手」与「自动化」共享同一套已同步 Skill 与 MCP，不存在仅归属于巡检的孤立 MCP 开关。
   - Core MCP（`doops` / `dosql`）是受控执行内核，保留在 Go Agent/Gateway 中；外部领域 MCP 必须由插件包自包含并通过 `plugin.yaml` 注册。两者都使用 MCP 协议，但不共享隐式工具注册表。
   - Core MCP 的工具声明与运行时 `tools/list` 在 Gateway 启动 seed 时做一致性校验；外部 MCP 只允许“目标形态匹配 + manifest 声明 + 现场探测”三者交集，禁止通过探测结果自动扩大权限。
3. **File-First 存储（文件落盘，数据库只做轻量索引）**
   - Skill 正文与附属脚本落盘在 Gateway `<dbDir>/skills/<slug>/`，SQLite 仅保存元数据索引。
   - 巡检产物（`artifact.md`、`artifact.json`、`raw.txt`）落盘在 Gateway `<dbDir>/artifacts/<YYYY-MM-DD>/<run_id>/<item_id>/`，SQLite 仅存轻量索引（状态、摘要、路径、大小、SHA-256），支持按日期滚动清理，避免长期运行拖垮 SQLite。
   - 产物不做 top-N、不做文本截断、不设条数上限：采集到多少事实就完整保存多少。单个载荷超过存储分片大小（512 KiB）时，磁盘按序写成 `*.partNNNN` 分片、MongoDB 写入独立分片文档，读取时按序拼回；分片只是存储形状，不丢弃任何字节。
   - 经 `doops_skill_exec` 执行的巡检脚本须在单条隧道消息内返回完整产物。Agent 按 `DOOPS_MAX_WS_MESSAGE_BYTES` 与消息队列单条有效上限的较小值检查标准输出和编码后的 JSON-RPC 响应。队列按两份消息加 1 KiB 计算占用，64 MiB 队列最多容纳 32 MiB 减 512 字节的单条消息。标准错误仍限 256 KiB。超限时返回 `inspection_skill_output_too_large`，Gateway 收到标为截断的结果时报告 `inspection_skill_output_truncated`，两者均判定巡检执行失败。普通 Skill 调用仍保留 256 KiB 的输出限制。
4. **异构零锁死 + 轻量可选协议（面向源源不断的巡检流）**
   - 任意 Skill、提示词或临时 Shell 命令可输出任何结构的 `JSON`、`Markdown + JSON`、`Markdown` 或纯文本，前端动态可视化器不得写死业务字段。
   - 同时定义轻量可选输出约定（`status` / `summary` / `metrics[]` / `checks[]` / `charts[]`）：遵守该约定时自动解锁 **通用时序趋势曲线、跨次对比 Diff、通用图表原语** 与「业务态势」指标桥接。
5. **真实可信与安全边界**
   - 沿用 `(user, cluster, instance)` 目标授权模型；离线节点必须显式报错/标缺口，不得伪造结果或静默降级为演示数据。
   - 凭据载荷严禁进入 Skill 源码、命令参数、环境变量、日志或巡检产物；所有产物在落盘前执行凭据脱敏。脱敏不截断正文，超大载荷按上一节的分片规则完整保存。

---

## 2. Skill 包规范与统一执行模型

### 2.1 目录结构

Gateway 侧目录 `<dbDir>/skills/<slug>/` 经内部工具 `doops_skill_sync` 原子镜像至目标 Agent `/root/.agent/skills/<slug>/`：

```text
<slug>/
├── SKILL.md            # 必需：YAML Frontmatter + Markdown 规范正文
├── scripts/            # 可选：可执行采集/检查脚本（自动赋予 0755 权限）
│   └── inspect.sh      # 推荐默认确定性采集入口
└── references/         # 可选：基线文档、查询模板、参考说明
```

安全约束：
- `slug` 仅允许 `^[a-z0-9][a-z0-9-]{0,62}$`。
- 所有附属路径必须为安全相对路径：每一级路径段均须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]*$`（禁止绝对路径、`..`、隐藏段、空白与 Shell 元字符，禁止覆盖 `SKILL.md`）。Gateway 同步前和 Agent 加载前都使用同一套相对路径约束。
- 单个 Skill 总大小上限 `1 MiB`，最多 `16` 个附属文件。
- 跨用户与定时调度隔离：非管理员仅可见未绑定特定目标的系统 Skill（`scope=system` 且 `target_mode=all`）、至少绑定到其已授权目标之一的系统 Skill（`scope=system` 且 `target_mode=targets` 且过滤后可见目标非空；否则列表隐藏、详情返回 `404 skill_not_found`、应用看板插件同步隐藏），以及本人上传的自定义 Skill（`owner_id == user`，即便尚未绑定目标仍对本人可见以便管理）；批量或单点同步（`action=sync`）与手动巡检（`POST /v1/monitor/runs`）仅允许下发/执行上述可见的系统 Skill 或调用者本人拥有的自定义 Skill（管理员批量同步亦不会把其他用户的自定义 Skill 推送到 Agent）；定时巡检计划（`monitor_schedules`）与 `scheduled` 调度运行支持系统 Skill，以及满足严格失败关闭条件的管理员自有自定义 Skill（必须为平台管理员本人拥有、`scope_mode=targets` 且所选每个目标均已通过 `SkillAllowedOnTarget` 挂载；否则返回 `400 custom_skill_schedule_forbidden`、`400 custom_skill_schedule_requires_targets` 或 `400 skill_target_not_bound`，运行期同样按计划创建者仍为管理员且拥有该 Skill 复检）。非管理员读取监控概览（`GET /v1/monitor/overview`）、计划列表（`GET /v1/monitor/schedules`）与巡检记录（`GET /v1/monitor/runs` 及详情）时，计划数、运行总数、多目标计划的目标清单以及跨多目标巡检记录的汇总计数、状态与摘要均严格按当前用户的已授权目标范围重算与脱敏，不透出平台全局计数或其他租户目标信息。

### 2.2 `SKILL.md` Frontmatter 约定

```yaml
---
name: 主机资源与安全基线巡检 Skill
description: 只读采集 Agent 本机或受管 SSH 主机的 CPU、内存、去重磁盘容量、运行时长、进程与内核安全基线
entrypoint: scripts/inspect.sh
required_mcp: doops
---
```

| 字段 | 必需 | 说明 |
|---|---|---|
| `name` | 否 | 显示名称，缺省回退 `slug`；内置 Skill 包必须与 `plugin.yaml` 的 `plugin.name` 各自合法并由包解析 |
| `description` | 否 | 简介说明；内置 Skill 包必须由包内 Frontmatter 提供，不能依赖 Go 注册表副本 |
| `entrypoint` | 否 | 确定性脚本入口相对路径（如 `scripts/inspect.sh`），缺省若存在 `scripts/inspect.sh` 自动识别 |
| `required_mcp` | 否 | 逗号分隔的推荐/依赖 MCP 标识（如 `dosql`、`doops`），供 UI 展示能力依赖 |

内置 Skill 的 `plugin.yaml` 是 UI、目标形态和 MCP 依赖的声明源；`SKILL.md` Frontmatter 是运行入口和 AI 说明的声明源。Go 代码只保留包 slug 索引、安全解析器和执行内核，不重复维护这些领域元数据。

### 2.3 统一执行模型

取消 `builtin_strategy`。所有巡检能力仍来自 Skill 包。确定性入口负责基础采集，提示词或显式 Agent 模式负责 AI 驱动分析，二者共享同步、授权和审计边界：

| 执行通道 | 触发条件 | Agent 实际执行方式 | 适用场景 |
|---|---|---|---|
| **脚本采集** | 有 `entrypoint` 且未显式声明 `exec_mode: agent`，没有额外提示词 | 先 `doops_skill_sync` 同步最新目录，再经受审计的 `doops_shell` 在目标 Agent 执行入口脚本并解析产物 | 确定性采集与基础巡检 |
| **Agent 分析** | 有额外提示词，或显式声明 `exec_mode: agent`，或没有可用入口脚本 | 先 `doops_skill_sync`，再经 `doops_agent_prompt` 驱动 doagent 读取 `SKILL.md`，按需调用包内脚本和 MCP 工具 | 复杂根因分析、调用 `dosql`/`doops`/自定义 MCP、多源关联诊断 |

`inputs`、资产目录和 `credential_ref` 通过结构化提示块交给 doagent。凭据只传递资源名，真实凭据仍通过受控凭据物化通道提供给目标 Agent。

### 2.4 两段式巡检流水线（确定性采集 + 批次级 AI 研判）

确定性脚本采集与 AI 语义理解采用清晰的三层分工：**脚本只抓客观事实与上下文，代码做确定性硬边界判定与分桶，全部语义理解与异常定性由 AI 完成**：
1. **Stage 1（确定性采集 + 信号分桶）**：每台主机/目标仍通过 `scripts/inspect.sh` 精确采事实（指标、检查项、关联上下文、`artifact.json` 与 `diff`），保真、零幻觉；每个检查项可附带 `signal_class` 声明其信号语义桶：
   - `incident`（对应 `status=critical`）：高确定性硬故障或直接入侵证据（如节点/服务宕机、5xx、证书过期、`/etc/ld.so.preload`、明确矿池进程等）；
   - `warning`（对应 `status=warning`）：明确运行态退化（如高负载且非预分配共享内存的高内存压力、证书临期、Pod 持续 CrashLoop 等）；
   - `candidate`（对应 `status=info`）：需要结合业务/架构/厂商上下文理解的候选线索（如附带进程/宿主信息的非 root `UID=0` 账号、附带容器镜像名的 `docker.sock` 挂载、高共享内存占比 DB/SGA 节点、活跃站点的根路径 HTTP 4xx 等）；不直接计入失败/告警计数，完整送入 Stage 2 交由 AI 理解；
   - `baseline`（对应 `status=info`）：静态合规治理欠账（如待更新补丁数、`/opt/*` 目录权限、`PermitRootLogin=yes`、纯内网主机数据库 `0.0.0.0` 端口、缺少响应头/SPF/DMARC、已停用站点残留等）；长期保留在报告明细与合规治理视图，不提升首页/汇总告警等级；
   - `coverage_gap`（对应 `status=info`）：采集盲区（如缺 `python3`、POSIX 降级、K8s 单节点或 RBAC 限制、未登记站点等）；显式上报 `coverage_gaps[]` 而不冒充业务故障。
2. **Stage 2（批次级只读 AI 结构化研判）**：非纯提示词且非复检的 `run` 在 Stage 1 完成并聚合后，先在 Go 侧生成脱敏摘要（含真实主机名与 IP、跨主机重复 IP 聚类、候选线索与镜像/进程/共享内存上下文、盲区与跨次 `diff`、以及独立归组的基线欠账，上限 `16 KiB`），再经受审计的 `doops_agent_prompt` 调用 1 次模型生成**结构化研判 JSON + 自然中文总结**并持久化至 `run.ai_analysis`：
   - `status`: `completed` | `degraded` | `skipped`；
   - `verdict_level`: `healthy` | `attention` | `incident`；
   - `headline`: 一句话客观结论；
   - `actionable_items[]`: 经 AI 核实真正需要运维介入的条目（含 `severity`、`asset`、`title`、`detail`、`recommendation`、`category`）；
   - `explained_normal[]`: 经 AI 结合上下文识别为正常架构/厂商组件/基线欠账的候选信号及理由（`classification`: `explained_normal` | `baseline`）；
   - `coverage_notes[]`: 采集盲区提示。
   - 首页待处理异常、安全中心态势、每日汇总插件（`system-health-digest` / `security-posture-digest`）与出站 Webhook 均优先消费 Stage-2 结构化 AI 研判结果：当 AI 明确判定 `verdict_level=healthy` 且 `actionable_items` 为空（且无离线/执行失败）时自动消音，不再将已解释的候选信号或基线欠账推上首页红线；模型不可用或超时时显式降级为 `degraded`，保留 Stage 1 原始证据并回退至基于 `signal_class` 的确定性规则，绝不伪造分析成功。

Skill 包根目录可选附带 `plugin.yaml`（前端 L2 声明式工作台清单，仅在 Gateway 解析并校验）；同步到目标 Agent（`doops_skill_sync`）时由 Gateway 显式排除 `plugin.yaml`，不会写入目标主机的 `/root/.agent/skills/<slug>/`。

脚本采集结果与 Agent 分析结果都按同一产物协议落盘。脚本采集成功后，即使后续分析失败，运行仍保留可用的基础巡检结果并记录分析失败状态。

#### 2.3.1 执行证据里的「声明模式」与「调度模式」（SF-18）

运行明细（`GET /v1/monitor/runs/<id>` 的 `items[]`）对每个 Skill 项同时记录两个模式，二者含义不同、不得互相覆盖：

| 位置 | 字段 | 取值域 | 含义 |
|---|---|---|---|
| `evidence.exec_mode` | 历史声明 | `auto` \| `script` \| `agent` | `SKILL.md` frontmatter 里的历史 `exec_mode`。它只用于兼容读取和展示，不改变当前执行通道。 |
| `evidence.dispatch_mode`，以及明细项顶层 `dispatch_mode` | 执行通道 | `script` / `agent` | `script` 表示目标 Agent 通过受审计 `doops_shell` 执行 Skill 入口脚本，`agent` 表示通过 `doops_agent_prompt` 驱动 doagent。 |

顶层 `dispatch_mode` 是 `evidence.dispatch_mode` 的便捷投影，两者恒等。`dispatch_mode` 为空（JSON 中省略）表示该 run 写入于本字段引入之前，读取方按「未知」处理，不得据此推断为 `agent`；旧 run 的其余字段与解析行为不受影响。

旧 run 的 `dispatch_mode`、`collector_method` 和历史 fallback 字段仍按原值读取。新 run 的脚本采集是 Skill 包声明的正式执行模式，采集阶段不依赖模型终态；提示词或显式 Agent 模式的执行失败按巡检失败记录。

### 2.4 系统预置 Skill 包（全部真实可运行、可编辑）

| Skill Slug | 默认形态 | 真实采集/能力来源 |
|---|---|---|
| `inspect-host` | `scripts/inspect.sh`（由目标 Agent 的 doagent 加载执行） | 只读读取 OS、内核、uptime、真实 `hostPID`/容器视角、load、CPU/核数、内存、**按底层文件系统/设备去重的磁盘挂载点（禁止多挂载点重复累加）**、物理块设备磁盘 I/O 与延迟、物理网卡实时吞吐（`/proc/net/dev`）、NVIDIA GPU 利用率/显存/温度（检出 GPU 时）、进程/僵尸进程及 Top CPU/内存短名进程、sysctl 基线、账户文件指纹、时钟与 NTP 同步偏差（M9） |
| `inspect-container-runtime` | `scripts/inspect.sh`（由目标 Agent 的 doagent 加载执行） | 自动探测 `docker` / `nerdctl` / `podman`，采集运行中容器状态、CPU、内存与 `memory_limit` 占比 |
| `inspect-k8s-cluster` | `scripts/inspect.sh` + `required_mcp: doops` | 只读调用 `kubectl` 检查 Node Ready/压力、异常与高重启 Pod、Deployment/StatefulSet 副本、PVC、近期 Warning 事件，以及 `kubectl top` 节点（`node_usage`）与 Pod（`pod_usage`）实时 CPU/内存；支持声明输入 `NAMESPACE`，提供时完整输出该命名空间内全部 Pod，未提供时输出全集群（RBAC 受限时为自身命名空间）全部 Pod；节点用量曲线始终输出，无 top-N |
| `inspect-app-web` | `scripts/inspect.sh` | 检查本机监听端口、Nginx 配置/状态及 HTTP/HTTPS 端点探测（Gateway 自动将该目标在资源目录已登记的 `website` 站点注入 `DOOPS_INSPECT_URLS`，最多 12 个且禁凭据/查询串） |
| `inspect-database` | `SKILL.md` + `required_mcp: dosql`（AI 驱动） | 通过受管 `dosql` MCP 只读巡检数据库连通性、慢查询/锁/表空间，凭据不落脚本 |
| `gpu-governance` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 只读探测 NVIDIA GPU 卡数、利用率、显存占比、温度、功耗、ECC 错误与占卡进程短名（支持 `DOOPS_INPUT_WARN_TEMP_C` / `WARN_MEM_PCT` / `INCLUDE_PROCESSES`） |
| `host-security` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 一站式只读扫描挖矿/临时目录异常进程、违规代理/穿透、SSH 加固基线与待更新补丁（支持 `DOOPS_INPUT_CHECK_PROXY` / `CHECK_UPDATES` / `SENSITIVITY`） |
| `attack-surface-scan` | `scripts/inspect.sh` + `plugin.yaml`（L2+ 能力插件） | 消费 `DOOPS_INSPECT_URLS` 低速只读检查 OWASP 6 项安全响应头、8 类敏感路径暴露（抗 SPA 200 误报且零正文回显）、公开登录面与可选 `nuclei` 缺口 |
| `inspect-package-vuln` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 零 Token 只读盘点 dpkg/rpm/apk 核心安全软件包版本、本地缓存待升级补丁数与重启需求 |
| `inspect-proxy-evasion` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 只读检查违规代理、内网穿透进程、常见代理端口与脱敏环境变量 |
| `inspect-crypto-mining` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 只读扫描 Agent 主机挖矿进程、异常临时进程、代理线索、SSH 基线和待更新补丁，不依赖大模型 |
| `machine-workload-discovery` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 零 Token 挖掘机器上实际部署的数据库、语言运行时、Web/中间件与业务系统及版本，生成 `key=value` 标签建议 |
| `image-registry-discovery` | `scripts/inspect.sh` + `plugin.yaml`（L2 声明式插件） | 零 Token 发现 Harbor 镜像仓库与容器运行镜像，采集 Tag、Digest、容量与 Trivy 漏洞摘要并同步镜像台账 |
| `asset-inventory` | `SKILL.md` + `plugin.yaml`（AI 驱动） | 将一句话资产需求解析为结构化查询或变更计划，复用 Gateway `/v1/assets/*` 接口并在预览确认后受审计写入 |

上表与 `backend/agent/internal/builtinskills/skills_builtin/` 包目录一一对应（共 14 个）。DNS（`dodns`）与邮件（`doemail`）治理已外置为可安装插件包（见 [PLUGIN_ARCHITECTURE_SPEC.md](PLUGIN_ARCHITECTURE_SPEC.md) §2.4），不属于系统预置 Skill。

平台管理员可在控制台编辑上述系统 Skill 的 `SKILL.md` 与 `scripts/`，也可一键 `reset_system` 恢复内置默认。

历史兼容：早期 run 记录里的 `strategy` 字段只读展示。重测必须显式提供 `skill:<slug>`，旧采集器标识不会再次参与分派。

#### 2.4.1 退役采集器的能力落点（D6：不静默删能力）

六条原生采集器在 SF-09 退役，能力必须由 Skill 包承接。逐条核对如下；包内容欠账显式标注，不靠「已退役」掩盖能力消失。

| 退役 strategy | 承接 Skill 包 | 覆盖状态 |
|---|---|---|
| `vm_host` | `inspect-host` | 已覆盖：uptime、CPU/内存、磁盘容量（按底层设备去重）、`host.disk_io`（读 `/proc/diskstats` 物理块设备的读写次数/字节/平均延迟，排除分区与 `loop`/`dm-`/`md` 等虚拟设备；延迟阈值默认 50 ms，对齐 `DiskLatencyWarnMs`）、进程/僵尸、sysctl 基线、登录安全基线 |
| `ssh_host` | `inspect-host` | 部分覆盖：包内契约已含 CPU/内存/磁盘/uptime/内核安全基线，但平台当前没有 AI 可见的受管 SSH 通道，只能如实上报 `managed_ssh_channel=unavailable`。能力缺口不在包内容，在 AI 工具白名单（另立任务，不在 SF-09/SF-13 范围） |
| `k8s_cluster` | `inspect-k8s-cluster` | 已覆盖：apiserver 连通、节点/工作负载/Pod/PVC/事件、`k8s.metrics`（`kubectl top` 取节点与 Pod 实时 CPU/内存；metrics-server 未安装或无权限时该检查记 `info/coverage_gap` 并写明原因，不改变集群健康结论） |
| `container_runtime` | `inspect-container-runtime` | 已覆盖：runtime 可用性、容器内存上限与用量 |
| `app_service` | `inspect-app-web` | 已覆盖：本机监听、Nginx 配置、HTTP 探活（状态码/延迟/证书剩余天数/安全响应头） |
| `database_service` | `inspect-database` | 已覆盖：受管数据库只读连通性、活跃连接、锁等待与慢查询概况（AI 驱动，无确定性脚本） |

`host.disk_io` 与 `k8s.metrics` 产出的 `metrics[]` 键按 §4.2 通用时序落库，不新增 `monitor_resource_snapshots` 桥接键；两者的降级路径（`/proc/diskstats` 不可读、metrics-server 不可用）都必须写进对应 `checks[].detail`，不得静默返回 0。

### 2.5 运行状态判定与未知 Skill 的请求期拒绝

Skill 是巡检能力的唯一入口，所以「这次到底跑了什么」必须能从 run 本身判断出来，不能靠摘要文案猜。两条规则同时成立：

1. **请求期 fail-closed。** `POST /v1/monitor/runs` 与 `POST /v1/monitor/schedules` 的 `action=create/update`，只要请求显式给出了 `skills`，其中任一 slug 在当前平台 Skill 注册表里查不到、已停用或属于其他用户的自定义 Skill，就直接 `400 unknown_skill`，消息按请求顺序、去重后列出不认识的 slug（保留调用方写法）；定时巡检计划若引用自定义 Skill（`scope=custom`），仅当调用者为平台管理员、本人拥有该 Skill、`scope_mode=targets` 且所有目标均已挂载时放行，否则分别返回 `400 custom_skill_schedule_forbidden`、`400 custom_skill_schedule_requires_targets` 或 `400 skill_target_not_bound`。校验走调度同一份注册表读取路径（`GetPlatformSkill`），归一化沿用既有规则（`strip` + 小写 + `skillSlugPattern`）。`skills` 为空时行为不变——由 `prompt`/`command` 或默认范围决定跑什么。
2. **运行期条件不变式。** run 结束时若 `total_targets > 0`、`offline_targets == 0` 且 `total_assets == 0`，说明一个巡检项都没执行，`status` 必须是 `failed`，`summary` 以「未执行任何巡检项」开头并带可判定原因：显式选了 Skill 但都没解析到可执行包（列出 slug）、请求本就没指定任何 Skill/提示词/命令、或目标无适用资产。这条分支排在默认分支之前，`status=success` 的「全部 N 项巡检通过」只可能来自真实执行过的检查项。
3. **调度期目标形态校验（target_modes 执行层 enforcement）。** Skill 包可在 `plugin.yaml` 的 `capabilities.target_modes` 声明支持的目标运行模式（`kubernetes` / `docker` / `linux`），与控制台解析器使用同一份契约。监控引擎在**向目标下发执行之前**逐对校验（Skill, target)：声明为空表示无限制；目标尚未上报 `mode`（旧 Agent 或未同步）时无法证明不兼容，fail-open 照常执行；仅当目标已上报的 `mode` 确定不在声明集合内时，该项在调度期被拒绝，产出 `status=skipped`、`reason=target_mode_mismatch` 的巡检项，并在 evidence 中记录 `target_mode` 与 `skill_target_modes`。跳过项**不是执行证据**：其检查项按 `skipped` 计数，不计入通过或严重。run 结束时，剔除离线项后若所有巡检项都被跳过（或没有任何一项真实执行），`status` 必须是 `failed`，`summary` 以「未执行任何巡检项」开头并点名构成（离线数量与形态不匹配跳过数量）；混合范围中只要有一个配对真实执行，run 正常聚合，跳过项不拖累终态。`kubernetes_available` 不参与调度期判定——K8s 巡检 Skill 把 API 不可达视为目标本身的异常证据（critical 检查项），与模型面 `mcp_doops_k8s_read` 的能力隐藏是两类不同语义。

`total_targets == 0` 的分支保持原样（`success` + 「当前范围无可执行的在线或已登记目标」）：那是「没有目标需要巡检」，与「有目标但没跑任何项」是两件事，前者不是缺陷证据。本规则只改判定与请求校验，不新增数据库列，`monitor_runs` 结构不变。

因为校验发生在建计划/提交运行的请求期，使用顺序固定为**先注册（或启用）Skill，再建引用它的计划**：注册表里还没有的包会被直接拒绝，而不是建完计划后在运行期空跑。运行期另有一条兜底——计划里引用的 Skill 如果在提交后被停用，运行时会解析不到可执行包，该次 run 按第 2 条判 `failed` 并点名 slug，不会退化成「全部 0 项通过」。

---

## 3. 巡检产物文件存储规范

### 3.1 目录布局

```text
<dbDir>/artifacts/
└── 2026-11-23/
    └── run_xxxxxxxxxxxx/
        └── item_<id>/
            ├── artifact.md     # Markdown 正文（若存在）
            ├── artifact.json   # 压缩后的合法 JSON（若存在）
            └── raw.txt         # 脱敏原始输出（若与上两者不同）
```

### 3.2 SQLite 索引契约

`monitor_run_items` 新增文件索引列：
- `artifact_dir TEXT NOT NULL DEFAULT ''`（相对 `<dbDir>/artifacts` 的路径，如 `2026-11-23/run_xxx/item_12`）
- `artifact_bytes INTEGER NOT NULL DEFAULT 0`
- `artifact_sha256 TEXT NOT NULL DEFAULT ''`
- `artifact_truncated INTEGER NOT NULL DEFAULT 0`（历史列；当前产物永不截断，恒为 0，保留用于读取旧行）

写入规则：
- 新产生的巡检记录一律落盘至 `artifact_dir`，SQLite 对应文本列（`artifact_markdown` / `artifact_json` / `raw_output`）置空不再重复存储大文本。
   - 读取 `GET /v1/monitor/runs/<id>` 时，优先从 `artifact_dir` 透明加载。已迁移的旧运行正文和证据均已写入统一的 `monitor_run_items` JSON 字段。

产物可用状态（`artifact_state`）：
- run 详情返回的每个 item 都带 `artifact_state`：`present` = 正文可渲染（从磁盘文件或分片读出，或 `artifact_dir` 为空时从 SQLite 文本列回退）；`missing` = `artifact_dir` 有值但该目录下读不到任何产物文件（`artifact.md` / `artifact.json` / `raw.txt` 及其分片全不可读）。`artifact_truncated` 仅为兼容旧记录保留，新记录恒为 `false`。
- `missing` 是**正常生命周期状态**，不是异常：§3.3 的保留策略按「先删文件、后删索引行」执行，两步之间天然存在「索引行指向已删目录」的窗口；目录删不掉但行已删、运维手工删目录、挂载丢失也会落到 `missing`。run 级别的 `artifact_state` 是聚合：任一 item 为 `missing` 即 `missing`，否则 `present`（无 item 的运行也是 `present`）。
- 接口仍返回 200，`run` 与 `items` 结构完整，只是正文为空；不得用 4xx——run 本身存在，只是附件没了。前端对 `missing` 的话术：「本次巡检的原始产物已被保留策略清理（默认保留 30 天），正文不可用；指标趋势仍按 90 天保留」。手工删除与挂载异常无法和保留策略区分，话术只说明产物文件已不存在/不可读，不断言具体原因。`present` 但正文为空只会来自本就没有产物的 gap 行（如 target offline）或空产物，不是丢失。
- 迁移后的历史运行按统一 `monitor_run_items` 字段读取，产物状态遵循当前 `artifact_state` 规则。
- 落盘前统一执行凭据脱敏（`redactSecretText`）。正文与 JSON 一律完整保存：不再有 `maxInspectionArtifactBytes` 字节上限，也不再有 `{"truncated":true,...}` 信封。单个载荷超过 512 KiB 分片大小时，磁盘写成 `artifact.md.partNNNN` / `artifact.json.partNNNN` / `raw.txt.partNNNN`，读取时按序拼接；MongoDB 写入 `run_item_artifacts` 分片集合（单文档 16 MiB 是真实硬约束），同样按序拼回。SHA-256 与字节数按完整原文计算。
- 超期记录由 §3.3 的保留策略清理：删除对应磁盘产物目录并回收空日期目录。

### 3.3 产物与指标的生命周期（保留策略）

巡检产物与指标点都不是只增不减。清理必须满足三条：不影响正在跑的巡检、不抹掉每个 schedule 的近期历史、指标比产物留得久。

保留窗口（环境变量在每次清理时读取）：

| 环境变量 | 默认 | 含义 |
|---|---|---|
| `DOOPS_MONITOR_ARTIFACT_RETENTION_DAYS` | 30 | 巡检 run 及其产物目录、`monitor_run_items`、`monitor_resource_snapshots` 的保留天数 |
| `DOOPS_MONITOR_ARTIFACT_KEEP_RUNS` | 50 | 每个 schedule 最近 N 次 run 无条件保留，即使已超出保留天数 |
| `DOOPS_MONITOR_METRIC_RETENTION_DAYS` | 90 | `inspection_metric_points` 的保留天数 |

- 非法值（非整数、0、负数）回落默认并记一条日志；关闭清理不受支持（要留更久就把天数调大）。
- 永不删除仍在执行的 `status='running'` run；Gateway 启动时会把已超过定时巡检执行超时（5 分钟）的遗留 `running` run 收敛为 `failed`，再按普通终态记录参与清理。每个 schedule 分组（含 `schedule_id=''` 的手动巡检分组）最近 `DOOPS_MONITOR_ARTIFACT_KEEP_RUNS` 次终态 run 无条件保留。保留次数下限存在的原因：低频 schedule 一旦停跑几个月，超出天数的历史会在它下次运行的瞬间被全部清掉；保底最近 N 次让重新启用的 schedule 仍有可对比的基线。
- 指标比产物留得久：产物是单次巡检的正文凭据，指标是 §4.2 趋势图的数据点；产物过期不影响曲线连续性，所以指标窗口默认更长（90 天）。
- 顺序是先删文件、后删索引行：反过来的话，进程在两步之间被杀会留下「索引行指向已消失目录」的状态，详情接口读到空目录只能返回 200 空正文，用户看不出是数据没了还是采集失败。先删文件后删行，最坏结果是「目录已删、行还在」，该行下一轮扫描会重新命中并补删（自愈），期间详情正文为空且 `artifact_state=missing`（见 §3.2），用户可区分于采集失败；数据库写失败不属于可本地消除的风险，只能靠重试收敛。
- 目录删不掉（只读挂载、权限不足）时记一条 warn（`run_id`、`artifact_dir`、错误），**仍然删除索引行**：否则索引永远指向删不掉的目录、每次扫描都重复失败刷日志。遗留的孤儿目录由运维回收，不阻塞清理。
- 触发点两个：巡检落库后触发一次（进程内 15 分钟节流、单飞，同一时刻只有一个清理在跑，避免并发重复删除），以及 `instance_retention` 的每小时兜底（强制全扫，不受节流影响）。
- 单次扫描有界：最多处理 50 个 run；指标按 500 行一批、最多 20 批。剩余量留给下一轮，避免一次清理长时间持有写锁。

---

## 4. 异构产物通用约定、时序趋势与跨次 Diff

### 4.1 轻量可选输出协议（Zero Lock-In）

任意 Skill/Prompt/命令输出纯文本、纯 JSON 或 Markdown+JSON 均合法。若 JSON 顶层包含以下可选字段，框架自动赋能高级观测能力：

```json
{
  "status": "pass | warning | critical",
  "summary": "一句话总结",
  "metrics": [
    { "key": "cpu_percent", "label": "CPU 使用率", "value": 12.4, "unit": "%", "status": "pass" },
    { "key": "disk_percent", "label": "最高挂载点占比", "value": 2.4, "unit": "%", "status": "pass" }
  ],
  "checks": [
    { "id": "host.disk", "name": "磁盘容量", "category": "resource", "status": "pass", "value": "/ 2.4%", "detail": "..." }
  ],
  "charts": [
    {
      "title": "关键资源水位",
      "type": "bar | gauge | line",
      "unit": "%",
      "series": [
        { "label": "CPU", "value": 12.4, "status": "pass" },
        { "label": "内存", "value": 26.4, "status": "pass" },
        { "label": "磁盘", "value": 2.4, "status": "pass" }
      ]
    }
  ],
  "series_points": [
    {
      "type": "database",
      "asset_id": "prod-mysql",
      "origin": "exporter",
      "metric": "db_tps",
      "unit": "tx/s",
      "at_ms": 1732176000000,
      "status": "ok",
      "value": 128.5
    }
  ]
}
```

- `series[]`（推荐，通用声明式物理量通道）与 `series_points[]`（可选）：内置与自定义 Skill 统一通过顶层 `series[]`（`EvidenceEnvelope.series[]`：`asset_type`、`asset_id`、`namespace`、`origin`、`metric`、`device_id`、`value`；当 `asset_type == "machine"` 且 `asset_id == ""` 时自动关联 CMDB 绑定的主机 `asset_id`）输出真实物理量指标（`inspect-host` 的 CPU 核数/内存字节/物理网卡吞吐/去重挂载点容量/GPU 利用率、`gpu-governance` 的 GPU 利用率、`inspect-container-runtime` 的容器 CPU/内存/内存上限、`inspect-k8s-cluster` 的节点/命名空间/全部 Pod CPU 与内存、`inspect-app-web` 的站点响应时间与错误率）；Gateway `deriveArtifactSeriesPoints` 仅消费通用 `series[]`（零领域专属结构体分支），显式 `series_points[]` 同键优先不覆盖。所有点位统一经 `/v1/assets/monitor` 同一套校验（指标白名单 + 固定单位 + `device_id` 形态 + `at_ms` 不晚于当前）写入 `asset_monitor_series` / `asset_monitor_samples` 并参与 `asset_monitor_rules` 阈值告警判定；不合法点位静默丢弃并计数，合法点位不设单项条数上限（`inspect-k8s-cluster` 的每个 Pod 都会输出，不再限制前 100）。

### 4.2 通用异构指标时序表（`inspection_metric_points`）

- Gateway 解析产物时，自动从 `metrics[]`（或合法数值型顶层指标字段）提取数值点，写入：
  `inspection_metric_points(id, collected_at_ms, run_id, schedule_id, cluster, instance, skill_slug, metric_key, metric_label, value, unit, status)`。
- **`items[].metrics` 不是 Skill 巡检的指标来源**（SF-09 退役原生采集器后全仓已无代码给 item 级 `metrics_json` 赋值）：Skill 运行的 `items[].metrics` 恒为 `{}`，读方不得把空对象解释为「本次没有指标」；真实指标只有两处——产物 `artifact.json` 的 `metrics[]`，以及上面这张时序表（`GET /v1/monitor/metrics`）。该列保留只为让退役前写入的历史 run 仍能如实回放。
- 当 `skill_slug` 输出标准主机/容器指标键（如 `cpu_total_cores`、`cpu_cores`、`cpu_percent`、`memory_percent`、`disk_percent`、`load_1m`、`uptime_seconds`、`memory_used_bytes`、`memory_total_bytes`、`disk_used_bytes`、`disk_total_bytes`、`net_bytes_per_sec`、`disk_io_latency_ms`/`disk_latency_ms`、`gpu_percent` 及 `host.os`/`host.kernel`）时，自动桥接写入 `monitor_resource_snapshots`，持续驱动「业务态势」真实快照。
- 对外提供只读查询接口：
  `GET /v1/monitor/metrics?skill=<slug>&target=<cluster/instance>&range=<1h|6h|24h|7d|30d>`
  按 `metric_key` 聚合返回时间序列点，任何新编写的自定义 Skill 只要输出 `metrics[]` 即自动获得历史趋势曲线。
- run 摘要里的 `metrics_written` 是本轮**真正落库的指标行数**：`inspection_metric_points` 行 + 桥接出的 `monitor_resource_snapshots` 行 + 调用方提供的策略快照 + `asset_monitor_samples` 桥接点。Skill 驱动的巡检以前只统计旧策略快照，导致指标明明可查趋势却在运行摘要里显示 0；现在一律按实际写入行数计。

### 4.3 跨次自动对比（Diff）

- `GET /v1/monitor/runs/<id>` 对每条 `item` 自动按同 `(cluster, instance, strategy/skill_slug)` 查找紧邻的前一次已完成执行记录，计算并返回 `diff`：
  - `previous_run_id`、`previous_at_ms`、`previous_status`、`status_changed`
  - `metric_deltas[]`：`{ key, label, unit, previous, current, delta, delta_pct }`
  - `added_checks[]` / `resolved_checks[]` / `changed_checks[]`（按 `check.id` 或 `check.name` 匹配，突出显示新出现的异常、已恢复项与状态退化项）
- `status_changed` 与 `previous_status` 固定为 **run 级**（实现即 run 级）：一次巡检的整体状态变化由 run 表达，item 级的差异由 `changed_checks[]` 表达，不再引入 item 级 `status_changed`，避免同一份响应里出现两套互相矛盾的状态口径。
- `metric_deltas[]` 的渲染契约：未变化的键直接省略（不输出 `delta=0`），上一次存在而本次消失的键按 `0` 计负 delta，保证前端只在有变化时渲染芯片且不会出现空涨跌。
- 图表读模型与完整数据分离：时序图按最近 `4000` 行扫描、每序列最多渲染 `720` 个点（纯视觉降采样，不删除数据）；完整点位始终保存在 `inspection_metric_points` / `asset_monitor_samples` 与巡检产物中，run 详情返回全量产物。概览趋势聚合对窗口内全部 `monitor_resource_snapshots` 计算，单资产历史接口返回窗口内全部快照（均不再以 `10000` / `1000` 行截断）。`range` 白名单为 `1h` / `6h` / `24h` / `7d` / `30d`，其中 `30d` 仅在新指标时序接口开放，run 详情与概览不接受 `30d`。资产监控单序列窗口超过 `25000` 点时返回 `422 monitor_window_too_dense`（fail-closed，拒绝部分结果），不静默截断。

### 4.4 前端动态可视化器（`InspectionArtifactViewer`）

按如下层次渲染，零业务硬编码：
1. **跨次变化条（Diff）**：存在 `diff` 时，顶部紧凑展示状态变化、指标涨跌芯片与新增/恢复异常项。
2. **历史趋势条（Trends）**：存在多点 `inspection_metric_points` 时，展示轻量 SVG 趋势折线小卡。
3. **声明式通用图表（`charts[]`）**：若产物 JSON 含 `charts[]`，用内置通用 SVG/CSS 图表原语渲染 `bar` / `gauge` / `line`（归一化与几何计算在 `lib/inspection-charts.ts`，渲染在 `InspectionArtifactViewer`）。
   - 统一字段：`{ title, type, unit?, max?, series: [{ label, value, status? }] }`。`title` 缺省显示「图表」，`unit` 缺省按无量纲显示；颜色只由 `series[].status` 决定（`pass`/`ok`/`healthy` → 绿，`warning` → 黄，`critical`/`fail`/`error` → 红，缺失或未知 → 中性），不看数值高低，避免「数值低就绿」的伪结论。
   - `max` 降级：缺省、非数值或 `<= 0` 时按 series 最大值兜底（并在图例注明「上限按最大值」）；全部为 0 时取 1，避免除零。
   - `bar`：每条 series 一根横向进度条，宽度 = `value / max`；`value > max` 时按满格 clamp 并标注「超额」，不把超额值画进下一格。
   - `gauge`：每条 series 一段 180° 圆弧（左 → 顶 → 右），弧长 = `value / max`，超额同样 clamp 到满格并标注；每个 series 独立一只表，不叠画在同一轨道上。
   - `line`：按 series 顺序等距排布折点，横向 0..100、纵向按 `value / max` 归一化（0 在底部）；横轴刻度取 `label`；单点时居中，不产生 `NaN`。
   - 降级：`type` 不属于三者、`series` 缺失/为空、或 series 内 `value` 非数值（字符串、`null`、`NaN`/`Infinity`）时，跳过该项（非数值项单独跳过，绝不按 0 补画）；归一化后无任何可渲染图表时整个图表区不出现，不留空框。
   - 与 `artifact_state` 的关系：`missing`（正文不可用）时不渲染图表区，只保留记录里的指标/检查项，避免用残缺存档画图。
   - 现状：系统 Skill 目前只产出 `bar`（`inspect-host` 的「主机核心资源水位」，三条 series = CPU/内存/磁盘水位）；`gauge` / `line` 由 `lib/testdata/inspection-charts-vm-host.json` 夹具与 `lib/inspection-charts.test.mjs` 覆盖，在真实产物出现前不宣称端到端已验证。
4. **零硬编码动态结构渲染（`DynamicJsonNode`）**：Markdown 正文 + 结论横幅 + 标量 KPI / 进度条 + 对象数组动态表格 + 嵌套分组卡片。
5. **三态切换与导出**：始终支持「可视化 / Markdown / JSON」切换、复制与 `.md`/`.json` 下载。

### 4.5 自动化与巡检统一工作台（SF-25 / AUTO-01 / AUTO-02）

「目标运维 → 自动化」（`?view=console&tab=tasks[&sub=schedules|runs|bg][&run=<id>]`，兼容旧 `?view=assets&area=inspection` 书签）统一收口定时任务、即时执行与执行记录为单一工作台，按「定时任务」「执行记录」「一次性后台执行」三张页签清晰分层，不再在侧栏或表单间维护重复配置；分组、来源过滤与聚合由纯函数模块 `lib/inspection-run-groups.ts` 基于既有 `GET /v1/monitor/runs`（上限 `limit=200`，支持按 `schedule_id` / `status` 及成对 `cluster`+`instance` 过滤）与 `GET /v1/monitor/schedules` 计算，不引入额外服务端状态或数据库列。

1. **「定时任务」页签（严格仅展示已配置定时任务）**：
   - 启用 `includeUnrunSchedules: true` 与 `onlyConfiguredSchedules: true`：仅将当前 `monitor_schedules` 中实际配置的定时任务纳入列表（含尚未运行过的任务），不再将零散手动/即时执行混入定时任务列表造成重名重复或计数冲突；
   - 每张任务卡片展示任务类型（巡检策略 / 定时命令）、启停态、周期、生效范围、下次调度时间、最新状态、已执行次数、均耗时、正常率与近期最多 10 次状态轨迹；展开即可原地查看该任务的历次执行记录（以人类可读时间戳为主列），并支持按需补拉 `schedule_id` 专属完整历史；
   - 全站唯一配置入口：管理员在此新建/编辑/启停/删除定时任务，同时提供折叠式「即时执行 / 巡检」面板发起单次 Skill / 提示词 / 命令执行。
2. **「执行记录」页签（时间倒序统一执行流水）**：
   - 取代原「按任务分组 / 全部批次」切换并彻底移除「批次」术语，统一按时间倒序呈现全部定时调度、即时执行与异常复检记录；
   - 支持「当前目标相关 / 全部记录」、按来源（`all` / `scheduled` / `adhoc` / `retest`，由 `filterInspectionRunsBySource` 计算）、按状态与关键词搜索，点击任意记录原地打开动态产物报告与复检异常项。
3. **目标精确过滤与跨页直达**：
   - `GET /v1/monitor/runs` 接收成对 `cluster` 与 `instance` 参数时，校验目标格式与调用者目标授权，经 `monitor_run_items` 精确筛选命中该目标的执行记录并返回 `"target_filtered": true`；对接未升级旧版 Gateway 时回退为基于计划范围的兼容过滤，点开多目标记录详情时支持「仅当前目标 / 全部目标」切换；
   - 业务态势、机器资源、能力配置、能力包、Agent 连接与用量、机器资产与 L2 `<SkillPluginHost>` 的「查看报告 / 巡检」跳转全部直达统一「自动化」工作台并在原地打开目标执行报告。

---

## 5. 验收红线

1. 修改系统 Skill（如 `inspect-host`）的 `scripts/inspect.sh` 后直接试跑，返回结果必须真实反映修改内容。
2. `inspect-host` 在存在同盘多挂载点（如 `/` 与 `/root/.doops` 同属一块磁盘）的 Linux 容器/主机上，`disk_total_bytes` 必须按设备/文件系统去重，不得出现翻倍累加。
3. 新巡检产物必须真实落盘在 `<dbDir>/artifacts/<date>/<run_id>/item_<id>/`，SQLite `monitor_run_items` 文本列为空而详情接口完整返回。
4. 连续两次执行同一 Skill（系统或自定义）后，`GET /v1/monitor/runs/<id>` 返回准确 `diff`，`GET /v1/monitor/metrics` 返回对应时序点并在前端展示趋势图。
5. Skill 通过真实 Gateway + Agent 的 `doops_skill_sync` 与 `doops_agent_prompt` 路径验证，全站 0 假数据、0 控制台报错、0 HTTP >= 400。

---

## 6. `SKILL.md` 编写契约（让 AI 读得懂、写得稳、产出稳定）

`SKILL.md` 是 AI 与维护者读到的唯一说明书。脚本型 Skill 的采集由 `scripts/inspect.sh` 确定性执行，`SKILL.md` 不参与采集，但它是 AI 分析阶段（附加提示词或 `exec_mode: agent`）、AI 修改脚本、以及人工核对「这个技能到底查什么」的依据。因此 `SKILL.md` 必须与脚本、`plugin.yaml` **逐项对得上**，不得凭印象描述。

### 6.1 写作规则（给 AI 与维护者）

1. **一句话一个事实**，用祈使句与「必须 / 禁止」，不写形容词和愿景。
2. **数字必须带运算符与单位**：写「内存使用率 ≥ 85% 告警、≥ 95% 严重」，不写「内存过高时告警」。
3. **枚举写全**：顶层 `status` 只能是 `pass | warning | critical`，指标和检查项还允许 `info`。信息类检查必须标出 `signal_class` 与具体原因，采集盲区须记录 `coverage_gaps` 的模块、原因与影响；输入参数写明类型、默认值与取值范围。
4. **只写脚本真实做的事**。脚本没采的不写；脚本采了但页面没展示的，在「页面呈现」写明去哪里看。
5. **禁止编造**：采不到的值不输出该指标（不补 0、不猜测），同时必须输出一条 `warning` 检查项说明原因。
6. **稳定标识**：`check.id` 与 `metric.key` 一旦发布不得随意改名；`id` 不能含序号、时间或随机片段（否则跨次 Diff 会把无关项判为「新增 / 已恢复」）。需要按对象展开时用对象自身标识，如 `app.http.<站点 host[/path]>`。
7. **只读红线单列**：写明不改配置、不杀进程、不读取或输出凭据；输出前已脱敏。

### 6.2 固定章节（顺序固定，标题原样）

| 章节 | 必须包含 |
|---|---|
| `## 目的与边界` | 一句话说明查什么；列出**不做**什么（只读、不改配置、不处置） |
| `## 执行方式与输入` | `script` / `agent` 通道；`DOOPS_INPUT_*` 输入表（名称、类型、默认值、范围）；依赖的环境变量（如 `DOOPS_INSPECT_URLS`） |
| `## 检查项` | 表：`id \| 名称 \| 通过 \| 告警 \| 严重 \| 无法采集时`。脚本输出的**每个** `check.id` 必须原样出现；动态 id 写成 `前缀.<占位>` |
| `## 指标` | 表：`key \| 单位 \| 含义 \| 页面位置`。`plugin.yaml` 中 KPI / 趋势引用的**每个** key 必须原样出现 |
| `## 输出契约` | 先 Markdown 摘要，再**一个** ```json 代码块；列出顶层字段（`target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、以及 `plugin.yaml` 中 `source_key` 指向的数组） |
| `## 失败与降级` | 依赖缺失（如无 `python3`）、权限不足、对象不存在时的固定行为：输出哪条 `check`、`status` 取何值 |
| `## 页面呈现` | 逐个列出 `plugin.yaml` 的 `views`：用户在哪个视图看到哪个维度 |
| `## AI 分析规则` | 仅 AI 分析阶段适用：只引用本次产物中的证据；结论格式；禁止执行变更 |

### 6.3 AI 驱动型 Skill（无脚本）的额外要求

`inspect-database`、`asset-inventory` 没有确定性脚本，稳定性完全取决于 `SKILL.md`：必须写出**固定的 `check.id` 与 `metric.key` 清单**、每个指标的固定单位，以及「无数据时 `metrics` 留空而非补 0」。模型自行发明的 id / key 会让趋势断线、Diff 失真。

### 6.4 自动化守卫

`TestBuiltinSkillMarkdownDocumentsContract`（`backend/agent/internal/server/skills_builtin_markdown_contract_test.go`）对全部带脚本的内置 Skill 强制：固定章节齐全；脚本输出的每个静态 `check.id` 与 `plugin.yaml` 声明的每个指标 key 都出现在 `SKILL.md` 中。新增或改名 id / key 而不更新 `SKILL.md` 会直接失败。

### 6.5 内置 Skill 核对结论（2026-12）

| Skill | 核对发现 | 处理 |
|---|---|---|
| `inspect-app-web` | 页面只有 1 个 KPI；`app.http.<序号>` 随站点增删漂移；未登记站点时 0 端点静默「通过」 | 已改：站点派生稳定 id、新增 `app.scope`（`pass` 但显式写「0 个站点（未探活）」，避免无站点主机整体变黄）、新增 `endpoints_total` / `endpoints_unhealthy` / `http_latency_max_ms` / `cert_min_days_left` 指标与 KPI / 趋势 |
| `inspect-crypto-mining` | 与 `host-security` 是同一脚本的**旧分叉**：特征库更少、无参数 / 矿池 / GPU 矿工检测；依赖缺失检查 id 误用 `sec.python3`；缺趋势 / 完整报告 / 定时模板 | 已改：id 改为 `crypto.python3`，补齐趋势、图表、报告、定时模板；`SKILL.md` 如实声明为精简版。**建议**：合并入 `host-security` 后下线（需单独评审，因会影响已有计划与权限绑定） |
| `host-security` | 与 `inspect-proxy-evasion`（代理）、`inspect-package-vuln`（补丁）检测范围重叠 | 保留；`SKILL.md` 写明分工：全面体检用本包，单项深查用专项包 |
| `gpu-governance` / `inspect-host` | `gpu-governance` 脚本文案写 `算力≥90%` 与实际常量 `85.0` 及 `inspect-host` 不一致 | 已改：统一文案与 `SKILL.md` 为 `算力 ≥ 85% 且显存 ≤ 5%（或 ≤ 512 MiB）` |
| `inspect-package-vuln` / `inspect-proxy-evasion` | 趋势图走 `metrics[]` 即可出曲线，无需 `series[]` | 无需改代码，补全 `SKILL.md` |
| `image-registry-discovery` / `machine-workload-discovery` | 无趋势视图，看不到数量 / 高危漏洞随时间变化 | 已补 `trend_series` |
| `inspect-database` / `asset-inventory` | AI 驱动，无固定 id / key | `SKILL.md` 补固定清单（见 §6.3） |
| `inspect-k8s-cluster` | 与 §2.5 不一致：API 不可达时脚本判 `warning`，且把 `k8s_nodes_total=0` 写入趋势（曲线上「采不到」被画成「节点数降为 0」） | 已改：判 `critical`，`metrics[]` 为空 |
| `inspect-host` | 内核 Slab 只作为 `series[]` 输出，页面无 KPI | 保持；在「机器资源」页查看，`SKILL.md` 写明 |
