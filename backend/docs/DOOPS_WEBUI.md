# Doops WebUI

> **阅读指引**：如果你是第一次使用 DoOps 或希望快速查找日常操作步骤，请先阅读面向终端用户的 **[DoOps 用户手册](USER_MANUAL.md)**。本文档作为 Web 控制台的**详细行为与工程契约参考**，记录各模块的完整交互规则、会话/安全边界、部署要求与自建链路验收步骤。

## 登录、顶栏与首页指挥台

从本机 3000 端口打开控制台时，登录页默认填写 Gateway 地址 `http://127.0.0.1:42222`。手动连接其他 Gateway 后，登录页会记住该地址。

登录页使用标准正文字号，表单标签和输入提示采用浅色，博客链接使用浅蓝色并带下划线。恢复会话和断开连接时，居中的主状态使用区分于辅助说明的大字。

登录后的顶栏以 34 px 高显示 DoOps 标志与字标，右上角依次提供当前用户名菜单和目标 Agent 选择器。用户名菜单显示当前账号与「账号设置」「退出登录」入口；「账号设置」对普通用户和平台管理员都可用，不能通过用户名菜单查看或操作其他账号。目标 Agent 选择器显示当前目标的集群/实例和在线状态，展开为挂在顶层的不透明面板（支持 `Esc` 关闭，目标数 ≥ 6 时提供实例/集群快捷搜索），可随时在任意页面切换目标或返回全部 Agent。登录后默认进入「首页」，首页以「全网运行指挥台」为定位（不展示冗余场景提示横幅、重复插件按钮条或与左栏重复的纯文字导航）：顶栏为单行紧凑指挥条（`运行总览`、实时态势胶囊与「一键全网体检 / 接入 Agent / 刷新」动作）；下方一行 4 列均衡 KPI 卡片分别展示在线节点与运行形态分布（`K8s / Linux / Docker`，与 K8s 集群资产口径解耦）、健康与告警、全网资源水位（3 条 CPU / 内存/磁盘微进度条，未采样时显式标明「尚未采样」并提供「立即体检」一键触发，极简模式回退为活跃会话）与任务调度；存在阈值告警（自动合并同目标实时 CPU/内存快照防重复行）、异常资源、失败巡检或离线目标时，在主区上方按需浮现「待处理异常」聚焦区（默认展前 3 项可展开，全网健康时零占位）：该聚焦区自动跳过汇总类元巡检（`system-health-digest` / `security-posture-digest`）防重复展示，优先消费巡检 Stage-2 结构化 AI 研判结果（`verdict_level` / `headline` / `actionable_items`），当 AI 研判 `verdict_level=healthy` 且无可处置项时自动消音，未产生 AI 研判时自动过滤 `baseline`（静态基线欠账）与 `coverage_gap`（采集盲区）并按真实目标主机名/IP 归属（而非中转 Agent 节点名）；安全中心概览同步消费 AI 研判与 `signal_class`，按真实涉险主机归属（去除 ` · xxx Skill` 冗余后缀），将 AI 识别为正常/基线的候选信号降级并附解释理由，同时在巡检报告详情页内联呈现结构化「AI 研判结论 / 需介入事项 / 已解释的正常项与基线 / 采集盲区提示」；主区采用左右双栏——左侧承载默认高密度「实时节点工作台」（支持「列表 / 分组」视图切换、按类型与关键词搜索节点/IP/业务标签、内联展示机器资产业务/技术栈标签与实时水位，悬停呈现「AI / 终端 / 监控」快捷操作），以及数据优先的「专项能力监测」（全未采集时压为紧凑单行快速进入条，已有实采数据时按严重度展开实时指标卡）；右侧聚合按启用模块自适应的「核心资产规模」（机器资产含打标覆盖率与待归属提醒、K8s 集群与命名空间、业务系统含关联网站入口数、数据库受管目录；非管理员首页同样按授权范围展示「业务系统」与「数据库目录」）与支持切换「操作审计 / 巡检记录」的「近期动态」（展示操作人、目标、相对时间与全部记录入口；普通用户在全局审计 403 时自动默认展示本人可见的巡检记录）。未连接 Agent 时仍可查看首页；单台机器的完整状态在「目标运维 → Agent 概览」，工具和 CI/CD 接入从左侧菜单打开。

## 导航结构与核心模块

主导航位于左侧。桌面侧栏可独立滚动，窄屏点左上角「菜单」打开左侧抽屉，选择入口或按 Esc 收起。运维工作台、监控中心、资产台账、资源与凭据以及扩展与交付按 5 组排列；当前页用蓝底、亮边和粗体标识。普通用户仅展示自身已授权目标及其下资源：隐藏「机器资产」「集群资产」、「业务态势」「Agent 连接与用量」「升级 Agent」「首次接入」与「平台管理」（直连 URL 均校验并拦截），保留「插件中心」（应用看板与个人技能包全功能开放，平台级场景装配与 MCP 服务只读提示），开放只读「业务系统」（仅返回本人获授权目标关联的部署与网站，可直接发起站点运维 / AI 排查 / K8s / 终端），首页隐藏管理员全局 CMDB 规模卡（保留已授权范围的「业务系统」与「数据库目录」），「机器资源」仅展示单目标时序与告警，「自动化」默认与仅展示「一次性后台执行 / 执行记录」，「镜像」仅展示「项目与镜像 / 手工登记目录」（隐藏 Harbor 仓库源与自动扫描策略管理）。目标相关入口共享右上角选择的目标；首次登录、无历史选中记录或上次目标失效时，控制台自动选中第一个在线目标（全离线时选第一个可用目标），仅在当前已选目标中途被吊销/移除时清空选择防误操作。「资产登记」「资源目录」「凭据管理」「监控中心」「插件中心」等平台级视图读取 Gateway 持久化数据，无在线 Agent 目标时也可直接进入；运行版本核验和升级 Agent 需要对应目标在线。刷新或断线后，仍获授权的目标会保留。离线时导航仍可使用，可查看登记资产、历史指标、凭据和审计记录；需要 Agent 执行的工具会提示等待连接，当前目标重新上线后自动恢复。平台管理员可在「凭据」中指定一条已激活的平台级 `modelProvider` 为「平台公共模型」，并在「平台管理 → 实例」中为每个 Agent 开关「公共模型」；普通用户亦可在 AI 助手与「凭据」中直接配置个人级（`personal`）`modelProvider` 模型，按 `个人模型 > 目标专属平台模型 > 平台公共模型` 生效。

「监控中心」「资产登记」「资源目录」「凭据管理」与「插件中心」采用职责正交的独立入口（原单目标「Agent 资产」已整合进「目标运维 → Agent 概览」，原全网「系统资源」与单目标「Agent 监控」已统一整合进「机器资源」，原独立「自动化」入口已彻底合并进「目标运维 → 自动化」，原「应用看板」「能力配置」「技能包」「工具服务」及管理端重复页签已彻底收口为单一「插件中心」）：
- **「业务态势」**（`?view=assets&area=situation`）：聚焦「全局态势总览」与「业务→集群→机器拓扑」两张纯态势页签，采用「先定性总览与异常聚焦 → 再业务/应用/集群/机器四层联动影响追踪」呈现逻辑，默认高清标准分层并支持按需切换 3D 立体/俯瞰与「仅看异常链路」，点击或悬停任一节点自动高亮上下游影响面；同时提供防标签重叠的可交互 3D 态势核心与 3D 立体拓扑。本页不再重复渲染全网主机水位图或「采集主机基线」，从顶部或任一节点跳转至「机器资源」查看水位、曲线、阈值与基线采集；非演示模式下仅呈现真实台账与实采快照，空层自动折叠为单行引导条。
- **「机器资源」**（`?view=observability&area=monitor`）：统一承载**「机器总览」**（跨 Agent 机器/集群/容器/应用/数据库资源快照聚合、趋势对比、Top 排行与全量一键巡检）与**「单机监控」**（面向选定在线或离线采集来源的设备/挂载点/网卡/GPU/容器/Pod/应用时序曲线、管理员阈值告警规则保存与删除及单机「立即巡检」）；Gateway 在持久化巡检指标（`EvidenceEnvelope.series[]`）时同事务桥接同步至全网快照表与单目标时序，消除两套监控口径漂移。
- **「安全中心」**（`?view=security[&area=overview|surfaces|findings|skills|reports]`，兼容旧书签 `?view=security&area=assets`，由第一方 L1 子模块插件 `doops.security` 接管，支持在「插件中心 → 场景装配」启停与代码分割懒加载）：统一承接 DoSecurity 子模块前端工作台，并与 DoOps 原生 CMDB 资产台账保持严格模块边界——全量机器资产（OS/凭据/启停）、业务系统网站台账与代码仓库归属 DoOps 核心管理，DoSecurity 仅通过只读上下文桥（`lib/security/asset-context.ts`）读取轻量归属/重点资产/暴露面标签元数据，不在安全中心复制全量资产表，并在对应位置提供一键跳转至 DoOps「机器资产」「业务系统」「代码仓库」的深链。同时支持全站三层透出：左侧导航「安全中心」按严重/告警实时显示红/黄数字角标（平稳时零噪音隐藏），控制台首页「运行总览」在存在安全 P0/P1 或基础设施严重异常时置顶显示「今日必看红线」并将高危安全摘要并入「待处理异常」深链回跳。安全中心按四大安全能力支柱（**暴露面与关注漏洞 `surface`**、**主机与云原生运行态 `runtime`**、**代码与供应链 `code`**、**安全防线与数据安全 `defense`**）动态发现并热插拔聚合全部 `category=security` 的内置核心、官方外部（如 `docodesec`）与厂商/自定义安全技能（前端零硬编码内置技能 slug），提供 5 张产品级视图：**「全局态势」**（倒金字塔首屏：顶部「一句话态势研判 Hero 条」+ 5 枚可点击下钻指标胶囊 + 首屏 C 位「此刻最需优先处置」Top 5 行动清单 + 精简四大支柱状态条、部门风险排行与默认折叠的根因扣分细则）、**「安全风险面」**（聚焦对外暴露面、涉险主机、应用与代码风险、安全防线 4 个纯安全视角，仅展示存在暴露面或安全风险的对象并如实汇报主机巡检覆盖率，点击展开风险对象档案抽屉并支持一键前往 DoOps 机器/业务系统台账）、**「漏洞处置」**（跨技能去重风险台账，支持按级别含 `P0/P1` 联合筛选、支柱、外网暴露、重点资产与来源能力筛选、定向复测与 AI 复核）、**「能力与规则」**（内嵌管理员自定义「关注 Web 漏洞规则 / 关注高危端口清单」零 DDL 规则库与四大支柱安全能力目录）及**「报告中心」**（支持按全网/支柱/业务系统/归属部门/单项能力切片导出**内部技术复核版**与**对外脱敏通报版**，内置内网 IP/CVE/源码行号/凭据自动脱敏与 QA 防泄露门禁、沙箱预览、HTML 下载与 A4 打印 PDF），并在顶部与各风险行内嵌 **AI 安全副驾**（漏洞挖掘核验、外部安全通报解析、跨源入侵诊断与受控应急止血方案）。
- **「插件中心」**（`?view=extensions`，属于 Core Shell 固定唯一入口，完整兼容旧书签 `?view=extensions&area=apps`、`?view=assets&area=apps|plugins|skills|mcp`、`?view=skills` 与 `?view=mcp`，无在线 Agent 目标时也可直接访问），页内通过 4 张页签收口所有插件消费与治理流程：
  - **「应用看板」**（默认页签）：统一承接全部已启用且对当前账号可见的声明式 L2 场景/领域看板应用（系统内置、外部安装插件与本人专属自定义应用，严格保持跨用户隔离）。左侧导航栏固定结构，不再将声明式 L2 插件逐一追加到侧栏；进入任一应用看板（`?view=plugin&plugin=skill.<slug>`）时侧栏自动高亮「插件中心」，看板页头固定提供「← 返回插件中心」与「插件管理」快捷返回。应用看板支持按分类（`全部`、`安全运维`、`基础设施`、`可观测`、`运维自动化`、`我的专属`）与关键词检索，每张卡片展示来源与分类徽标、适用目标形态、实时 KPI 指标摘要（复用 `GET /v1/monitor/metrics/latest` 按 32 对/批拉取，无采样时如实展示「暂无采样」绝不伪造 `0`）与「打开看板」入口。
  - **「场景装配」**：平台管理员可点击顶栏 **「安装插件包 (.zip)」** 上传并安装含 `plugin.yaml` 的外部自包含全栈插件包（如 `dodns` / `doemail`）、自动注册其声明的独立 MCP 服务与动态资产目录 Schema、卸载非核心内置外部插件并自动清理覆盖项与伴生 MCP，同时可先预览差异再一键切换 5 套内置场景包、对内置 L1 功能插件及核心/外部 L2 声明式插件做单项启停，并查看 Skill/MCP 依赖就绪度与清理陈旧覆盖；普通用户只读展示当前场景与启用列表；完整规则见 [插件架构规范](design/PLUGIN_ARCHITECTURE_SPEC.md)。
  - **「技能包 (Skills)」**：文件目录化存储 `<dbDir>/skills/<slug>/` + 轻量索引，支持系统 Skill 与自定义 `.md`/`.zip` 编辑、启停、按 Agent 持久化挂载控制、热同步、在线试跑、L2 `plugin.yaml` 状态/错误提示及 Agent 运行态扫描；内置系统 Skill 默认 `全部 Agent (all)`，自定义 Skill 默认 `仅指定 Agent (targets)` 未挂载，点击卡片上的「挂载 Agent」可切换范围并勾选已授权 Agent，保存即触发在线节点的即时挂载或 `remove=true` 卸载，Agent 重连后自动按持久化清单恢复已挂载 Skill 并清理不再允许的 Skill，同步、在线试跑与定时巡检均统一校验挂载范围，未挂载目标直接拒绝并返回 `skill_target_not_bound`。
  - **「MCP 工具服务」**：统一管理内置 `doops`/`dosql` 与外部/插件自带 `stdio`/`http`/`sse` MCP，写/同步/探测限管理员，敏感 `env`/`headers` 走 `DOOPS_GATEWAY_SECRET_KEY` AEAD+AAD 加密落库永不回显明文，支持真实 JSON-RPC 2.0 探测与热同步。
- **领域插件工作台（`<SkillPluginHost>`）**：全部已启用的核心内置 L2+ 声明式插件、管理员通过 `.zip` 安装并启用的外部全栈插件（如 `plugins/dodns/`、`plugins/doemail/`）与本人上传的自定义插件统一从「插件中心 → 应用看板」进入（直连书签 `?view=plugin&plugin=skill.<slug>` 继续完整兼容），不再逐项平铺占满左侧栏，同时也保留在「自动化」、目标页签与首页「专项应用监测」中按需使用。所有插件工作台统一采用**内容优先的 3 页签领域工作台形态**（不再展示内部 `L2`/`skill.*` 术语或前置脚本跑批表单）：顶栏提供「← 返回插件中心」与「插件管理」导航、节点切换、实时状态刷新、AI 分析与报告导出；**「实时工作台」**页签直接呈现插件专属实时视图——例如「GPU 算力治理」内置 `<GpuGovernanceWorkbench>` 展示单卡算力/显存/温度/功耗/ECC 进度卡及活跃占卡进程（自动标出疑似空闲占卡），带 `catalog_schemas` 的外部插件（如 DNS Zone / 邮件域）将受管资产目录 `<InlineCatalogManager>` 置顶展示，且对零 Token 无必填凭据的只读插件在首次进入时自动执行一次实时采集；**「运维操作」**页签常驻开放 AI 协同排查快捷入口与受控操作台（支持 `check`/`plan`/`apply`、终端分栏协同与命令填入终端，点击任一 GPU/进程/域名行直接带入）；**「策略与报告」**页签收口采集阈值参数、快捷预设、推荐定时计划、历史趋势曲线、检查明细、原始产物与单文件中文 HTML/打印 PDF 正式报告导出。完整设计见 [Skill 产品设计矩阵](design/SKILL_PRODUCT_DESIGN_MATRIX.md)。
  - 首页不再弹出「选择场景包」引导条或重复展示插件快捷按钮条；场景包切换、单项插件启停与外部 `.zip` 插件包安装统一收口在「插件中心」。
  - 直接访问已停用插件的 URL 或书签时会展示停用提示页（管理员可一键启用，不下载已停用插件的 JS chunk）；正在某插件页操作时被管理员中途停用不会强制踢出，仅在顶部提醒「离开后不可再进入」；对接旧版 Gateway（`/v1/plugins` 返回 404）时显式按全功能模式兼容展示并向管理员提示升级。
- **「Agent 连接与用量」**（`?view=observability&area=board`）：纯粹面向 **Agent 隧道与控制面维度**，按「运行总览」「Agent 节点」「使用排行」「运行与异常」切换同一时间窗（`1h` / `24h` / `7d` / `30d`）与集群筛选下的连接、版本漂移与离线聚合、并发水位、调用与大模型 Token 统计；点击节点可打开「单 Agent 详情抽屉」查看连接时间线与近期异常，并一键跳转至「机器资源」。
- **「机器资产」**（`?view=assets&area=machines`）：负责机器登记、自定义标签、Agent 在线/离线状态筛选、快捷主机采样，以及与「凭据管理」「自动化」打通的 **1 对 N 受管 SSH 凭据托管与无 Agent 巡检**：管理员可在「凭据管理」用「主机 SSH（密码）」或「主机 SSH（私钥）」预设录入通用密钥（`opaque`）并完成授权、验证与激活，再在「机器资产」勾选单台或多台主机执行「批量绑定受管 SSH 凭据」（支持同步指定中转 Agent 节点、SSH 端口与可选用户名覆写）、「批量验证 SSH 连通」（经中转 Agent 只读探测并内联展示每台主机的连通状态、主机名与内核信息）、「批量 SSH 巡检」（选择内置零 Token Skill 立即并发采集并一键查看完整可视化报告，或直接保存为周期定时巡检计划）及「批量解绑凭据」，单机详情面板同样支持绑定/更换凭据、实时测试 SSH 连通、受管 SSH 巡检与解绑；「自动化 → 定时任务」编辑器亦支持选择「托管 SSH 主机（无 Agent）」按全量或标签动态调度。
- **「业务系统」**（`?view=assets&area=systems`，兼容旧书签 `?view=catalog&kind=website`）：统一收敛业务系统与网站资产台账（原独立「网站」资源目录已并入并退役），在同一系统下管理关联网站入口（名称、环境、协议、域名、访问路径、可选标签 `tags`、可选绑定 Agent）、集群部署与数据库依赖（支持从数据库目录候选补全）。列表展示在用状态（支持管理员一键停用/启用）、探活健康状态、DNS 解析状态（含悬空 CNAME / NXDOMAIN / 解析漂移明细）、今日/本月流量、响应耗时与证书剩余天数，并支持按在用状态、健康/DNS、暴露面、网站标签、流量与归属部门多维筛选。管理员拥有增删改（`create`/`update`/`delete`）完整权限；普通用户按自身获授权目标只读查看授权范围内的业务系统与网站，支持按系统/域名/标签/DNS/数据库检索，并可直接点击「详情」「AI 排查」「K8s」与「终端」。

### 从异常定位业务和复检

1. 在首页「待处理异常」查看失败项。多目标报告先选分析目标。只有当前可见的在用站点能按协议、域名、路径和 Agent 唯一对应异常时，首页才显示「定位业务」。在「业务态势」也能按异常入口查看来源报告。全局搜索选择业务或网站后直接打开对应详情。
2. 在「资产台账 → 业务系统」选「全部异常」。例如电脑入口正常、移动入口返回 HTTP 500，该系统会出现在结果里，详情显示两个入口各自的报告编号、观测时间和响应。关闭的入口不参与在用统计。同一域名的流量不因多路径重复累计。离开台账再回来，同一登录页面保留列表筛选。
3. 「全部在用入口通过」要求每个在用入口都有通过记录。台账使用最近 24 小时概览可见的巡检报告，按完整网址和目标合并。缺少状态、结果过期、部分报告不可读时，无法确认的通过项归为待核实。已知异常后续缺少结果时保留异常，标注待复核。监控概览未返回的历史不在本次计算范围内。
4. 在首页认领后刷新，核对认领人和目标。认领表示有人跟进。进入 AI 排查会预填所选目标的摘要、观测时间和原报告号，检查草稿后自行发送。返回原报告，手动发起复检，以新报告中的同一入口结果确认恢复。只有阈值告警时，可从 AI 返回首页。未获授权、目标离线或报告编号不一致时不能从该异常进入对应分析会话。

### 只读核验运行版本

从「业务系统 → 详情」查看关联网站、数据库和运行版本。也可从「Agent 概览 → 关联业务与版本」仅查看登记在该目标上的系统。每条部署关系的登记时间只表示台账更新。点击「核验运行版本」才会发起目标读取，沿用当前登录的目标授权、工具权限与审计，不会安装、升级、重启或发布网站。

- **Kubernetes**　管理员在「业务态势 → 业务→集群→机器拓扑」采集运行快照并确认应用与 Deployment 的 UID 绑定。核验会比对读取前后的 Deployment，沿控制器 UID 查找所属 ReplicaSet 和存活 Pod。核对配置镜像、实际镜像标识、期望副本和就绪情况。未绑定、归属不唯一、读到进行中的切换或版本不一致时，保持待核实。同名资源操作只在该目标最近 100 条可见审计中匹配命名空间、资源名、成功的扩缩容或重启，不能据此推断发布人和故障原因。
- **Docker Compose**　仅当登记的命名空间、应用名分别等于实际 Compose 项目名、服务名时，勾选本次确认后再读。核对容器标签、镜像 ID、启动时间、运行与健康状态。Linux 或 Docker Agent 同时具备 Kubernetes 能力时，默认读已绑定的 Deployment，勾选后改查 Compose。两种查询不会在失败时自动互换。
- **离线与时效**　当前页面内，同一登录和同一业务修订有成功读回且目标仍在可见目录时，离线展示带时间的历史快照。刷新浏览器或重新登录后需再次核验。运行镜像一致只反映读取时实例的状态，网站可用性仍以独立巡检为准。

### AI 助手里的部署与回滚

选中目标后，打开「AI 助手」，说“帮我部署教学选课”。也可以直接点「AI 部署」选择业务和操作，无需写提示词。对话沿用当前目标，换目标要重新核对。询问部署原理、查看状态等普通消息不自动提交部署计划。

1. **认出应用**。助手读取当前目标下在用业务与近期部署审计。名称和部署关系唯一时，按已绑定的 Deployment UID 或 Compose 项目及服务标签读取当前实例。遇到重名或多个部署关系，先点选对应业务。未绑定的系统可以从明确提供的完整发布需求开始。
2. **补齐缺项**。助手根据上一步的回答继续提问。Kubernetes 从已绑定的工作负载读取 Helm 归属，发布需要明确的新 Chart 下载地址，回滚需要指定修订号。Compose 读取已有服务配置的项目目录和镜像。镜像仓库唯一、台账有效且只有一个运行镜像时，提供当前目标下其他可选版本，最多五项。点击标签只准备草稿。Helm 的目标镜像用于核验，实际镜像由发布包和 Values 决定。
3. **确认影响**。在对话中核对目标、应用、版本和部署方式。修改时继续说需求，切换业务请点「重新开始」。确认前只执行规划和读取。只提供已登记的凭据名，请勿粘贴密码、令牌或带凭据的链接。
4. **查看报告**。确认后由目标 Agent 执行。对话会核对运行实例、镜像和就绪状态。缺少核验对象时只显示执行回执。实际版本不符时先检查制品和实例，「重新核验」只读现场。执行结果未确认时检查审计和现场状态，禁止直接重发。运行核验不包含业务登录和接口验收。
5. **交付网站**。提供了网站域名、运行核验通过且成功审计可查时，可进入 DoApp 人工交付。仅在同一目标和域名唯一匹配时预填制品版本与审计编号。开放范围由 DoApp 独立审核。
6. **查历史**。「部署记录」展示该目标最近 100 条可见执行审计中的结构化部署任务。可根据成功记录准备回滚，仍须明确给出目标修订号或旧镜像并重新确认。关闭对话后不保存草稿和模型原文，历史状态不能替代当前运行核验。

确认部署或回滚前，控制台只读获取目标最近 24 小时的 CPU、内存和磁盘指标。80% 和 90% 为两档提醒。只采用能核实为目标直采的样本，超过 15 分钟、经过抽样、缺数据或权限不足会明确提示。可点「重新评估」。主机还需对照新镜像内存需求核算。

已有 Helm Deployment 会按当前副本、所有普通容器的 requests 和 limits、maxSurge 与命名空间配额估算额外需求。只读必要资源字段。初始化容器、Pod 级开销、带范围配额或归属不符时显示待复核项。此估算未渲染新 Chart，无法判断单节点调度或终止期资源。评估期间确认按钮禁用，超时或数据不完整会给出提示，由用户核对后决定是否继续，不会替用户调整资源或提交变更。

控制台入口依赖交付插件和在线目标，部署草稿需要已配置的可用模型。Gateway 编译时嵌入 `backend/agent/internal/server/app-deploy/SKILL.md`，Agent 镜像从同一文件打包，独立 systemd 服务无需另设工作目录。模型、台账或工作负载读取失败时页面会说明具体环节。原有 CI/CD 接入指南保持独立。

### 从站点运维交付给 DoApp

选择已授权的在线目标，在「资产台账 → 业务系统」右上角打开「站点运维」，也可从单个系统的「详情 → 关联网站」按域名进入。Gateway 已启用接入并配置业务系统配对时，工作台顶部显示「DoApp 接入」。选择配对的业务系统，核对当前目标。首次未交付时，工作台会显示「尚未交付」。工作台按当前账户和目标在本标签页保留所选配对编号，重载后重新查询授权和归属。

1. 核对目标、源站和最近的成功运维记录。如有部署申请，先查看制品与回滚版本，选择「领取申请」或「拒绝申请」。领取后核对部署方式和运行版本。操作结果未知时先查实际状态，不重复执行。
2. 已启用应用部署插件的 Kubernetes 目标可点「AI 蓝绿部署」。核对版本、候选名和配额后点「确认部署候选」。部署已执行或暂不交付时，重新打开可选「仅核验已有候选」。确认服务 UID 和审计编号、勾选复核后，点「交给 DoApp 审核」。适用模板和回滚后再发布见[蓝绿部署说明](NATURAL_LANGUAGE_DEPLOYMENT.md#doapp-申请的蓝绿部署)。
3. 手工交付时，已有源站点「交给 DoApp」，已领取的申请点「交付部署回执」。主机或静态站填写隧道可达的真实地址，按需指定 Host 头和入口路径。Kubernetes 服务填写命名空间、Service、UID 与端口。在线预览端口只预填端口号，不能把预览链接、回环地址或公网入口作为源站。
4. 手工交付从「审计记录」找到本人最近 15 分钟在该目标成功执行的操作，填入记录的数字编号，省略 `#`。系统校验执行人、目标、时间与成功状态，仍需人工核对记录中的源站、版本和回滚证据。确认后，点「刷新回执」核实候选版本、申请和站点状态。
5. 已交付的候选还需 DoApp 管理员审核。请分别核对网关同步状态和业务验收状态。配置了多网关且站点正在使用时，可查看已同步数量和总数。显示「网关已同步 1/2」表示仍有一台未确认。撤回候选会阻止后续使用，已有站点和会话须在 DoApp 单独停用或撤销。

当回执已关联站点，端口行「挂到域名」改为「交给 DoApp」，工作台移除对外反代与 HTTPS 入口，保留在线预览、源站巡检、静态部署与回滚。独立站点保留原有 Nginx 路径。核对归属期间或无法取得可信回执时，对外发布入口暂时隐藏，仍可只读巡检。请先排查连接或权限并刷新。

## 自动化与资产登记

### 代码仓库与已授权报告

- **查看已交付报告**。在「资源与凭据 → 代码仓库」找到对应路径，点击该行的「扫描报告」。按分支和报告时间选择批次，从「报告概览」切换到「漏洞清单」，展开明细或下载同一批次的 MD、JSON。关闭后保留原列表条件。此入口不发起任务，不需要实时 Git 凭据。暂无报告表示没有可交付结果，不能据此判断问题数量。
- **接收报告**。安装并启用代码安全报告插件后，在「插件中心 → 应用看板 → 代码安全报告」选择单个授权目标和已同步的 CNB 仓库。系统从仓库实际分支中预选默认分支，用户可改选其他分支并点击「发起任务」。服务端再次读取分支并固定当时的提交。任务交付成功后可下载。分支为空、已删除或无权读取时，请先处理提示并刷新分支。
- **接入要求**。组织同步凭据不授权私有仓库的分支读取。管理员须将已按 [凭据生命周期](CREDENTIAL_RESOURCES.md) 激活的同仓库 `gitToken` 以 `gitCheckout` 授予对应目标，并在该仓库的「编辑」中填写凭据名称。仅公开仓库可不绑定凭据。目标 Agent 还须接入按任务交付的可信报告来源。此插件不读取源码或执行扫描，缺少授权报告时交付失败。

「目标运维 → 自动化」（`?view=console&tab=tasks[&sub=schedules|runs|bg][&run=<id>]`，并完整兼容旧书签 `?view=assets&area=inspection[&run=<id>]`）彻底合并原「自动化」与「自动化」为单一工作台，提供三张清晰页签：
- **「定时任务」**（默认页签）：全站唯一的周期任务与巡检策略配置入口，严格只展示已配置的定时任务（消除与零散即时巡检混排造成的重复卡片），页签计数与卡片数量 1:1 对应；支持按「当前目标 / 全部目标」筛选（经 `GET /v1/monitor/runs?cluster=...&instance=...` 精确过滤），平台管理员可直接新建、编辑、启停、删除与立即执行（支持仅当前目标、多目标勾选与全部在线目标、系统 Skill / Shell 命令 / AI 提示词），同时提供可折叠的「即时执行 / 巡检」入口（支持系统与自定义 Skill、提示词或命令）。展开任意任务即可查看其历次执行记录（以人类可读时间戳为主列）与近期状态轨迹，点击原地打开动态产物详情（多目标默认聚焦当前目标，支持「可视化 / Markdown / JSON」切换、导出与复检异常项），分组与过滤规则见 [Skill-First 巡检规范](design/SKILL_FIRST_INSPECTION_SPEC.md#45-自动化与巡检统一工作台sf-25--auto-01--auto-02)。
- **「执行记录」**：按时间倒序展示全部定时调度、即时执行与异常复检历史记录，支持「当前目标相关 / 全部记录」、按来源（定时任务 / 即时执行 / 异常复检）、按状态及关键词筛选，点击任意记录原地查看动态产物报告与复检异常项。
- **「一次性后台执行」**：承接当前选中目标上通过 CLI `doops exec --bg` 或本页发起的一次性长耗时命令（如压测、备份、迁移，关闭页面不中断，终态保留 24 小时）；页签仅在存在运行中命令（`running > 0`）时高亮显示「运行中 N」（不以已结束历史条数误导），页内自动将原始 Shell 命令解析为中文可读标题、任务分类、工作目录与跨任务差异参数芯片（支持按需切换原始命令预览），支持结构化新建、状态筛选、关键词搜索、实时耗时、分栏执行内容解析（步骤清单、环境变量键值表、失败报错摘录与退出码、一键「AI 解释任务」、复制/导出、跟随底部、自动换行、拆解回填）及一键停止。面向用户的日常上手与场景指引见 [DoOps 用户手册](USER_MANUAL.md)。

「资产 → Kubernetes」是集群资产的唯一菜单入口。可登记待接入集群（自动编号、名称、环境、负责人）；创建者可选择自己获授权的在线 Agent 做只读发现、预览并确认关联。未接入时只对创建者可见；关联后按实际来源授权展示。同一集群有多个来源时，修改整份资料需要有权访问所有来源。工作负载操作使用选中行的来源和命名空间。解除来源关联和移出待接入登记不会销毁真实集群；存在 Node、部署或分配关系时须先处理依赖。

数据库按引擎、主机、端口、库名登记；镜像按仓库地址、镜像路径和 Tag 或 Digest 登记；代码仓库按托管平台（GitHub / GitLab / CNB / Gitea / 自建 Git）、HTTPS 仓库地址、默认分支与可选受管 Git 凭据名（`credential_ref`，仅存凭据名称，绝不保存令牌或口令）登记；网站入口直接随所属业务系统（`?view=assets&area=systems`）按协议、域名、访问路径和可选绑定 Agent 登记。未绑定目标时是个人待接入资料；显式选择目标后，获授权用户共同维护，操作入口绑定该条记录的 Agent。登记不是连通性验证。凭据沿用原管理和授权流程。

### 资产登记与 Agent 联动

所有已关联到目标 Agent 的资产通过两条链路与 Agent 深度联动（全程零明文凭据）：

- **自动下发非秘密资产上下文（`target.json`）**：Gateway 在下发目标资源清单（`targetManifest`）时，为当前目标已登记的 `repository`（`provider`/`url`/`default_branch`/`credential_ref`）、`site`（`scheme`/`domain`/`path`）、`database`（仅 `engine`/`database`，不下发 `host`/`port`）、`image`（`registry`/`repository`/`reference`）、`machine`（`address`）、`system`（`owner` 与本目标 `deployments` 摘要）及已安装外部插件的 `plugin:<slug>:<key>` 资产投影白名单非秘密 `attributes`；`Agent 概览 → 资源清单` 原地展示各资产坐标摘要，Agent 在 `ask` / `ask --apply` 会话中可直接读取 `target.json` 获取准确坐标并按 `credential_ref` 沿用已绑定凭据，不再反复询问地址或分支。
- **全资产一键进入 AI 助手**：代码仓库台账每行提供「AI 操作仓库」「构建镜像」「Git 凭据」，数据库、网站、镜像、机器资产、业务系统与「Agent 概览 → 资源清单」提供「AI 排查」入口。入口自动切换至关联目标并预填结构化非秘密排查上下文，不自动执行变更。

「平台管理」内嵌在控制台主壳体（`/console?view=admin&tab=<adminTab>`，同时兼容独立书签 `/console/admin?tab=<adminTab>`），采用 4 组左侧二级导航收口全部平台级管理能力：
- **Agent 与节点**：`Agent 实例`（在线/离线/归档/退役删除、运行形态、语义化版本号与命名空间、关键词检索、跨模块快捷跳转至资产范围/授权用户/已挂插件/已绑凭据/升级）、`Agent 资产范围`（原「Agent 管理」）、`首次接入`、`版本升级`（「自动化版本与升级中心」：一屏展示 Gateway 与全量 Agent 版本对齐/漂移矩阵，支持版本目录登记、集群代理节点与内网 Harbor 镜像映射、金丝雀+分批服务端编排、任务排空等待、断线/刷新不中断的进度监控、自动熔断暂停、一键恢复与一键回滚，并保留单机手工模式）；
- **成员与访问**：`用户`（新建后一键衔接目标授权、改密、设/撤平台管理员 `PATCH /v1/admin/users`、启停、删除与目标授权快捷入口）、`权限`（支持按用户/集群/实例三级筛选并保留通配覆盖展示，精确目标行可直达该目标的「已绑凭据」「已挂插件」与「K8s 权限」）、`K8s 权限`（直接透视与编排目标 Agent 的 Kubernetes 原生 ServiceAccount RBAC：实时探测权限等级、已覆盖命名空间、关联授权用户与高危 `cluster-admin`/Secret 风险，支持「界面可视化控制」与「自然语言控制」双模式预演 Server-Side Dry-Run Diff、确认应用与 `kubectl auth can-i` 写后核验，且内置防自锁保护禁止控制节点移除自身权限）、`令牌`（支持选择有效期签发、搜索与撤销）；
- **插件、凭据与权限跨页闭环**：`插件中心`（「场景装配」L1/L2 卡片与「技能包 (Skills)」卡片统一标注 `仅管理员` / `目标成员` 访问分级，支持管理员原位将自定义技能晋升为系统技能、一键从插件卡片打开「挂载 Agent」弹窗、按需直达「配置凭据」与「用户目标权限 / 管理员角色」）；`凭据资源` 的「绑定目标」支持在弹窗内自由切换任意授权目标 Agent（不再锁死顶栏当前目标），每条目标绑定与激活完成横幅均提供直达「管理目标授权用户」与 `opaque` 主机绑定入口。
- **策略与能力**：`模型策略`（统一指定平台公共 `modelProvider` 凭据并按 Agent 开关继承）、`敏感词`、`文件下发`（纯节点配置文件模板下发，不再展示失效的模型配置表单）；场景包、外部 `.zip` 插件、Skill 与 MCP 治理统一收口在左侧「插件中心」。
- **集成与合规**：`代理路由`、`出站 Webhook`、`全局审计`（解绑单目标依赖，无在线 Agent 时也可直接查看全站与管理操作审计）。

仅平台管理员可见；非管理员直连 `/console?view=admin` 时展示明确的权限提示与「返回首页」入口，不再静默回落首页。

### 管理员「出站 Webhook」页签（WEB-07）

平台管理员在「平台管理 → 出站 Webhook」页签（`/console/admin?tab=webhooks`；从 `/console?view=admin&tab=webhooks` 进入时会保留页签并跳转）管理 Gateway 的出站通知端点。页签请求经控制台同源 BFF `/api/admin/*` 代理到 Gateway 的 `/v1/admin/*`；非管理员请求由 Gateway 拒绝，演示会话只提供空的只读列表，不执行变更。

页签对应的已实现管理操作如下：

- **查看端点**：读取 `GET /v1/admin/webhooks`（列表）或 `GET /v1/admin/webhooks/<id>`（详情）。返回字段包括端点 ID、名称、渠道类型（`generic` / `dingtalk`）、是否已配置加签密钥（`has_sign_secret`）、描述、启用状态、集群/实例作用域、订阅事件、业务场景与降噪过滤策略（`scenarios`、`mutation_only`、`exclude_internal`、`actor_usernames`）、创建/更新时间，以及最近成功/失败时间和错误类别；URL 与加签密钥均写后不可读，列表仅展示 `url_host` 与 `url_sha256`。
- **创建端点**：提交 `POST /v1/admin/webhooks`，支持切换「标准 Webhook」与「钉钉群机器人」渠道，提供「变更与安全审计」及「监控告警与巡检」一键预设、场景多选、防刷屏过滤（仅变更/高危/异常、排除系统内部任务）、按用户过滤及钉钉增强选项（`SEC...` 加签密钥、自定义关键词、高危/异常 `@手机号` / `@所有人`、控制台审计跳转地址）。成功返回 HTTP 201；标准 Webhook 的随机 secret 仅在创建响应中展示一次，钉钉端点不展示随机 secret 弹窗。
- **编辑、启停和删除**：通过 `PATCH /v1/admin/webhooks/<id>` 更新名称、渠道、URL、加签密钥（留空保留原密钥，支持勾选清除）、事件、场景与过滤策略、作用域或启用状态；通过 `DELETE /v1/admin/webhooks/<id>` 删除端点。
- **轮换 secret（仅标准 Webhook）**：通过 `POST /v1/admin/webhooks/<id>/rotate-secret` 取得新 secret；钉钉端点隐藏轮换按钮，改由编辑表单更新钉钉加签密钥。
- **发送测试事件与查看投递**：通过 `POST /v1/admin/webhooks/<id>/test` 排队一个 `webhook.test` 事件并返回 `event_id`（钉钉端点直接发送测试 Markdown 卡片）；通过 `GET /v1/admin/webhooks/<id>/deliveries?limit=N` 查看投递元数据并对钉钉错误分类（如 `dingtalk_security_rejected`、`dingtalk_rate_limited`、`dingtalk_invalid_token`）提供中文排障提示。

订阅事件涵盖后端闭合目录中的 11 类事件：`execution.finished`、`execution.outcome_unknown`、`background_task.finished`、`admin.mutation`、`credential.changed`、`auth.event`、`monitor.alert.opened`、`monitor.alert.resolved`、`inspection.run.finished`、`agent.connected` 和 `agent.disconnected`；`webhook.test` 只用于测试接口。端点数上限为 32，每个端点订阅数上限为 32。

创建或更新失败时，界面按 Gateway 返回的稳定错误类别映射为中文提示并保留 HTTP 状态；不会把上游原始响应正文、完整 URL 或密钥写入错误消息或日志。常见类别包括 `webhook_invalid_url`、`webhook_provider_invalid`、`webhook_scenario_unknown`、`webhook_options_invalid`、`webhook_blocked_destination`、`webhook_event_unknown`、`webhook_scope_invalid`、`webhook_endpoint_disabled`、`webhook_secret_unavailable` 和 `webhook_limit_exceeded`。完整请求/响应与 CLI 对照见 [API 对接指南](DOOPS_API_GUIDE.md#出站-webhook-通知)。

在「机器资产 → 编辑机器」维护标签（支持平面标签及 `key=value` 键值标签，如 `院系=计算机`）与「录入时间」（可选填写日期，新建留空默认当前时间，编辑不改则保留原值），机器资产清单与详情页均展示「录入时间」，列表支持按机器类型、Agent 状态（在线 / 离线）与标签键分组筛选（多选求交集），未配置采集目标的机器显示为「待采样」，并内置分页控件（默认每页 50 条，支持切换 20 / 50 / 100 / 200 条、页码跳转与按当前可见页按需拉取主机诊断样本，避免大台账全量渲染卡顿）；全局拓扑位于「业务态势 → 业务→集群→机器拓扑」，即时与定时巡检统一位于「自动化」。标签是可见元数据，不要输入密码、密钥或连接串。

台账读取失败时，点「重新读取台账」重试。读取成功且没有可见机器时，页面显示空态提示。

## 表单辅助填写

仅在资产录入与编辑表单（机器资产新增/编辑、集群资产登记/编辑/导入、业务系统登记/编辑、数据库/网站/镜像资产登记）内提供「AI 辅助填写」，只描述非敏感字段；登录、巡检调度、能力包管理、平台管理与常规操作弹窗不显示该入口。选择「使用本地模型生成」才会在浏览器下载模型并通过 WebGPU 推理；网络或设备不支持时仍可手填，或按「字段名：值」使用无模型的键值解析。建议先预览，已有值默认不勾选。填入后仍须自行保存或执行。密码、令牌、私钥、凭据载荷和任意命令不作为填写目标。

## 前端组件层

控制台的界面由 shadcn/ui 风格的基础组件组成，底层是 Radix Primitives，样式仍用 Tailwind v4 与仓库既有主题令牌，不引入自带设计语言的整套 UI 框架。完整视觉与组件规范见 [DESIGN.md](../../DESIGN.md)，页面统一从 `@/components/ui`（`components/ui.tsx`）导入原语与控件：

- 布局：`components/ui/layout.tsx` 提供 `Stack`、`Inline`、`Grid`、`Container`、`Spacer`，页面用它们表达纵向节奏、工具行和卡片墙，不再手写 `grid-cols-*` 字符串
- 表单与操作：`Button`、`Input`、`Textarea`、`Select`、`Checkbox`、`SegmentedControl`、`PageTabs`
- 容器与数据：`Card` 系列（`components/ui/card.tsx`）、`Badge`、`Table` 系列、`StatusBanner`、`Separator`
- 浮层与交互：`Dialog` / `Modal`、`DropdownMenu`、`Tabs`、`Tooltip`、`ScrollArea`，以及基于 `react-resizable-panels` 的 `ResizablePanelGroup` 分栏
- 富文本与知识库：`components/markdown.tsx` 与 `components/blog-markdown.tsx` 基于 `Streamdown`（集成 Shiki 代码语法高亮、交互式 Mermaid 图表、KaTeX 公式、CJK 排版及 GFM 提示块），数据库和网站结果区保持 `allowImages={false}`；「知识库」（`components/knowledge-base.tsx` + `components/kb-markdown-editor.tsx`）采用 `CodeMirror 6` 编辑器、快捷格式/块插入工具栏、可拖拽分栏预览与目录大纲导航
- 类名合并统一走 `lib/cn.ts` 的 `cn()`，变体矩阵用 `class-variance-authority`

新增页面应优先复用这些组件；需要新原语时在同一目录按同样方式封装 Radix 并从 `components/ui.tsx` 导出，不另起一套样式体系。

### 知识库

控制台统一使用「文件库」（`/data/doops/files` 本地持久卷或绑定的对象存储 OSS Bucket）承载部署包、运维 Markdown 文档（预案、事故复盘、基线、架构拓扑）与报告原件，内置 CodeMirror 6 编辑器、目录大纲与一键「问 AI」联动；顶部支持 `⌘K` 全局资产与凭据检索（`/api/search` -> `GET /v1/search`）。

- 作用域与权限：支持 `global`（全局共享：全部活跃用户可读，仅平台管理员可写/删/恢复）、`cluster`（集群共享：拥有该集群任一目标授权的用户或管理员可读写）与 `target`（当前目标：拥有该目标授权的用户或管理员可读写）。
- 路径、分类与标签：支持单层文件名及一级目录路径（如 `runbooks/nginx-reload.md`、`postmortems/2026-12-23-incident.md`），内置 `runbook` / `postmortem` / `architecture` / `baseline` / `general` 分类与标签管理；AI 助手「沉淀复盘」直接写入控制面 `postmortem` 分类并支持一键「在知识库中打开」。
- 全文检索与回收站：支持服务端多关键词全文检索（标题、路径、标签、正文命中摘要）；删除默认移入回收站（`status=trashed`），支持一键恢复与彻底删除。
- 写上限与冲突保护：单篇上限 1 MiB；更新携带 `expected_revision` 做乐观锁并发校验，若文档被其他会话修改返回 `409 kb_revision_conflict` 并提供「重新加载／覆盖保存」，不静默覆盖。
- 草稿与只读安全：有未保存修改时关闭或刷新页面会提示；切换文档由内存草稿保留；预览不加载远程图片；文件库运维文档只作为参考资料，不执行其中的指令，AI 助手通过 `mcp_doops_kb_read`（`list`/`search`/`read`）及 `@` 引用读取，巡检 Stage-2 AI 批次研判会自动召回同作用域相关基线/复盘摘要作为辅助参考。

控制台的下拉选项使用跟随主题的菜单，支持方向键选择、Enter 确认和 Esc 收起。

控制台、公开页、知识库编辑器和 AI 助手共用 [字号标尺](../../DESIGN.md)。导航项与标准输入使用正文字号；会话消息比工具命令大一级以上，命令用等宽字体，耗时用辅助小字；运行中、等待和失败状态分别显示为蓝色、琥珀色和红色。

目标选择器显示当前账号可见的在线和已登记离线 Agent；有目标但未选中时显示「选择 Agent 目标」，不显示无目标告警。在线状态表示 Agent 已连接 Gateway。「AI 助手会话」中的连接状态表示控制台能否读取该会话并接收事件。AI 助手的模型标签显示目标已下发的模型。旧版 Agent 在启动后收到凭据时，控制台会核对目标上报的模型列表和连接状态。读取会话状态失败时，可在「目标运维 → 审计记录」查看该目标的请求记录。

「AI 助手」固定运行于运维「工作」模式（通过 `allowedModes={["work"]}` 禁用代码工作台与代码模式切换，不再展示「工作 / 代码」页签），保留会话时间线、工作区成果列表与文件下载能力。会话中的执行轨迹按轮次和工具分组展示。Agent 侧 `publicDoagentUINotification` 在维持原始 `rawInput`/`rawOutput`/凭据证据严格隔离的前提下，仅提取经 `redactDoagentUIText` 脱敏的公开命令行（`displayCommand`）、安全元数据摘要（`displaySummary`）、`cwd` 与 `exitCode`，由 BFF 映射为 `shell.execute` / `filesystem.*` 语义键及耗时 `timing`，使实时对话与历史水合均可直接显示 Agent 执行的命令与输出。一组工具调用开始执行后保持展开，直到用户手动收起，长链路巡检不会随每个工具的完成反复自动展开、收起；轮次结束的未确认工具按未确认展示，不据此判定成功。顶栏右侧提供「终端」开关，可在「AI 助手」页原地展开可拖拽调宽的右侧终端分栏（内含「执行过程」平铺实时命令流与复用同一会话 PTY 句柄的「交互终端」两张页签）：点击左侧命令可在右侧高亮完整输出或填入交互终端重跑，AI 建议命令在「AI 助手」页点击「填入终端」/「终端运行」直接落地右侧交互终端而不再跳离对话页（高风险命令仍强制仅填入不回车），建议命令栏顶部支持一键「收起 / 展开」或「关闭」当前回复的建议命令（切目标或收到新一轮含命令的助手回复时自动重新显示），在右侧交互终端操作完成后可一键「← 发给 AI」将最近命令块或终端缓冲输出回传左侧继续人机协作。此外，「交互终端」在「AI 助手」右侧分栏与「终端 + AI 协同」双入口下均默认开启 **「AI 回显」**（可一键开关，状态持久化至 `doops.terminal.aiMirror`）：AI 执行的脱敏 Shell 命令在运行中会于终端顶部展示实时状态条（支持一键跳转「执行过程」），完成后自动将命令与有界安全输出（剥离 OSC/清屏/备用屏等控制序列）无损回显到交互终端画布并重建当前提示符锚点（OSC 133 终端保留 `133;A/B` 锚点，普通 shell 保留原样提示符），当用户正在输入或处于 `vim`/`top` 等备用屏时自动排队等待提示符空闲后刷入，绝不打断人工操作；Agent 侧 `doops_terminal` 打开新 PTY 时若当前会话工作区目录（如 `/root/ws/<session>`）已存在则优先落在该目录，与 AI 会话保持同一工作现场，否则回退至 `/workspace`。工作区成果列表仅在会话已建立连接后刷新，并在重连成功或点击「重新检查连接」/「成果读取失败」时自动重试，不因执行中或短暂重启残留过期失败告警；控制台在反代或服务重启返回非 JSON 的 HTTP 502/503/504 页面时，统一展示中文可用性提示，不暴露原始 `Unexpected token '<'` 解析异常。

### AI 助手 `@资源` 引用与派任务

- **「AI 助手」**（`?view=console&tab=ask`）：基于 `@agent-cloud/agent-ui` 的运维交互式排查与处置界面，输入框工具栏展示当前目标已绑定的 AI 模型，对话流实时展示脱敏工具执行进度与耗时，右上角「终端」按钮同步显示执行命令计数与运行中指示；平台管理员顶栏额外提供「资产处置」快捷入口，控制面资产变更意图路由调用 `POST /api/control-plane/ai/plan` 生成受审计变更计划卡片并在右侧抽屉等待人工确认执行（支持一键改交节点 Agent 执行，所有写操作均由 Gateway 复核权限）。
- **原生 `@` 资源引用（`composer.references`）**：在「AI 助手」与「终端 AI 协同」输入框中键入 `@` 或点击输入框工具栏的 `@` 按钮，即可模糊检索并多选当前账号可见的**代码仓库、数据库、网站、镜像、机器、业务系统、Kubernetes 集群、当前目标清单资源、受管凭据（仅元数据名与用途）与已挂载 Skill**（当前目标资源置顶展示）；选中后以芯片展示，发送时自动将结构化非秘密坐标（严格省略数据库原始 `host`/`port` 与任何凭据明文）附带给 Agent。
- **Agent 模式意图派发（`<AgentTaskDispatchDialog>`）**：点击「AI 助手」顶栏的「派任务」，先用自然语言描述运维目标（或点击按当前目录生成的快捷场景与环境筛选芯片），前端规划器自动圈选命中的非秘密 `@资源`（含业务系统关联的集群/数据库）、按能力元数据动态推荐已启用 Skill，并识别归属在线 Agent（展示 K8s / 主机运行模式及兼容提示）与无本地 Agent 的受管 SSH 机器；单目标默认直接进入「AI 助手流式执行」（亦可选后台留存报告），多目标或受管 SSH 机器自动经 `POST /api/monitor/runs` 并行派发并展示回执，平台管理员还可一键将当前计划沉淀为定时巡检（`POST /api/monitor/schedules`）；如需精确增删资源或目标，可展开「微调资源与目标」区调整。

### AI 助手与凭据联动

- **顶栏「凭据」摘要菜单**：「AI 助手」顶栏提供面向当前目标的「凭据」下拉菜单，点击时懒加载目标可用凭据元数据（不回显密钥，优先置顶展示 `modelProvider` 绑定状态「已绑定 / 未配置」及业务凭据清单），平台管理员可一键直达「配置/更换模型凭据」或「打开凭据管理」，普通用户也可直接查看目标凭据与管理个人凭据。
- **缺模型内联引导与自动重连**：当目标尚未绑定 `modelProvider` 或模型连接不可用时，「AI 助手」顶部展示内联提醒横幅，提供「配置模型凭据」（管理员可见）与「重新检查连接」操作；跳转至凭据页时自动切至「我管理的」并预筛选「模型服务」，激活模型凭据后顶部展示「返回 AI 助手并重连」，点击返回后自动触发一次会话重连以立即载入新下发的模型。

### AI 助手与终端在线预览

- **统一「在线预览」入口（`<ServicePreviewDialog>`）**：「AI 助手」（`?view=console&tab=ask`）、「终端」（`?view=console&tab=terminal`）及 AI 右侧分屏终端（`AgentTerminalPane`）顶栏均提供「在线预览」按钮。
- **自动端口发现与输出识别**：打开后实时读取当前目标 Agent 的隧道状态与 `tunnel-agent` 扫描到的监听端口（`GET /api/tunnels/status`），并自动合并 AI 对话回复/工具输出、命令输出及交互终端 PTY 实时流（自动剥离 ANSI 颜色转义序列并跨分片嗅探）中识别到的本地服务地址（如 `http://127.0.0.1:<port>`、`http://localhost:<port>`，自动排除控制面端口 `42222`），当检测到候选端口时按钮显示数量角标与端口提示。
- **鉴权内嵌与新窗口预览**：点击任意端口或手动输入端口号与路径后，通过 `POST /api/tunnels/preview-grant` 签发绑定当前账号与目标授权边界（`UserCanUseTarget`）的短时预览票据，支持在弹窗内直接「内嵌预览（iframe）」、在预览地址栏直接修改路径并回车跳转、刷新或「新窗口打开」。
- **未接入引导**：Gateway 未配置 `DOOPS_TUNNEL_GATEWAY_URL`/`DOOPS_TUNNEL_GATEWAY_SECRET` 时给出明确只读说明；Gateway 已就绪但目标 Agent 尚未连接 `tunnel-agent` 时，支持调用 `POST /api/tunnels/agent-token` 单次签发并复制接入令牌（绝不自动写入终端命令或 AI 对话历史）。

### AI 助手历史会话与刷新无损续接

对话记录持久化在目标 Agent 上（Gateway 仅作为鉴权、授权与审计通道）。点击「AI 助手」顶栏的「历史会话」时，控制台经 `GET /api/agent-sessions?view=list` 向目标 Agent 读取按最近对话时间排序的会话清单，展示首条问题摘要、会话 ID、轮次与更新时间（同时覆盖控制台与 CLI 会话）。切换任意历史会话、刷新页面、重新登录（新令牌）或控制台重启后，BFF 在首次打开该会话时若目标 Agent 声明 `history_schema: "doops.sh/agent-history/v1"`，会通过 `mode=history` 将 Agent 持久化的用户消息、思考过程、工具调用/结果与助手回复完整水合到会话时间线，并支持在原上下文中继续追问；Agent 侧 24 小时工作区清理保留 `.agent/sessions/` 30 天，且工作区「成果」面板自动过滤 `.agent/` 内部文件。若目标 Agent 尚未升级至支持 `mode=sessions` 的版本，「历史会话」自动回退至本人 `action=ask` 审计记录列表并提示升级。

在 AI 助手执行长耗时任务期间，运行态、单调递增事件序列（`seq`）与有界回放环形缓冲（4096 帧 / 4 MiB + 30 秒完成态缓存）完全归属目标 Agent 进程（`doagent_turn_hub.go`，由 `mode=metadata` 声明 `live_turn_schema: "doops.sh/agent-live-turn/v1"`）；Gateway 保持纯透传（鉴权、目标授权、审计与并发路由 `mode=status|attach|cancel`），Web 控制台 BFF `/api/rpc` 保持完全无状态（仅桥接 WS↔NDJSON 并每 15 秒发送 `heartbeat` 保活帧，天然支持多副本与滚动重启）。浏览器刷新、标签页关闭、反代超时、Web 重启或 Gateway 重启均不会向正在运行的 Agent 任务误发 `tools/cancel`：
- **刷新恢复**：页面重新加载后，前端先经独立锁域 `<session>-meta` 读取模型元信息并确认 `live_turn_schema`，再通过 Agent `mode=status` 探测在跑轮次，自动去重历史水合后经 `mode=attach` 无损续接实时 ACP 事件流，恢复「运行中」状态与可用的「停止」按钮（显式停止经 Agent `mode=cancel` 直接中止远端执行）；
- **运行中断线自动重连**：对话进行中如遇网络抖动、Web 控制台滚动重启或 Gateway 暂断，前端保留已消费的 `seq` 游标并自动指数退避调用 `mode=attach`（携带 `turn_id` 与 `after_seq`）无感续接剩余事件与最终结果，不中断界面也不重复渲染事件；`apply` 发布扩展若在重连后确认任务状态已失效，严格 fail-closed 提示核对实际状态，绝不伪造成功。尚未升级至 `live_turn_schema` 的旧版 Agent 自动降级回原有交互语义。

## AI 助手常用提示词

在「AI 助手」的空会话中，「工作」模式提供 DoOps 自带的运行巡检、发布与交付、网站与数据库模板。点击模板只会把文字填入输入框（已有草稿会保留），可补充信息、编辑后再发送。模板默认用于只读检查或拟定发布方案，不会自动执行。模板卡片最多两行，显示标题和正文的开头。

目标选择器和 Agent 概览按 `mode` 显示 K8s、Docker、Linux 或「常规主机」。菜单和模板先看 `kubernetes_available`：探测为 `false` 就按无可用集群处理。其余情况下，有已确认清单时使用在线目标的 `manifest_cluster_available`；首次确认前该字段缺省，使用 `kubernetes_available`。两者都未上报时，保留入口和模板。

判断结果为 `false` 时，隐藏或禁用绑定当前目标的实时 K8s 视图，并移除 Kubernetes 排障模板和「发布与交付」组；全局「集群资产」台账仍保持可访问，以便用户浏览已登记集群或切换至其他在线 Agent。直接进入目标绑定页面会提示该目标没有可用的 Kubernetes 集群。例如，API 可达但已确认清单中只有冲突集群时，也会隐藏这些目标级入口。

维护者可在 [DoOps 提示词配置](../../lib/agent/doops-start-prompts.ts) 调整分组、标题和正文；控制台通过 Agent UI 的 `startPromptGroups` 注入，不修改 Agent 的系统提示词。

## 资产登记

在「机器资产」点「发起巡检」检查当前筛选的机器，或点某行的「巡检」只查该机。Agent 在线不等于宿主健康：巡检按资产编号和已配置的目标读取已核验的宿主样本；隧道模式主动拉取，挂载模式只读已有样本。CPU 或内存使用率达到 90% 时提示偏高，样本超过 5 分钟、指标不完整或无权限时不会判为正常。「详情与诊断」可查看该机 CPU、内存、进程与采样时间。未配置采集目标的机器显示为待采样，完成目标配置并核验宿主指纹后才会启用采集；仅登记 SSH 账号不会启用采集。此入口不创建每周巡检计划。

机器的唯一入口是侧栏「资产登记 → 机器资产」，默认显示全部机器。「物理机」和「虚拟机」仅为类型筛选；筛选为虚拟机时，手工新增也默认选择虚拟机。即使机器尚未配置采集目标，管理员也可以先登记配置。普通用户看到自己获授权目标关联的资产。

- **机器**支持手工新增、搜索和编辑。物理机登记物理核心数，虚拟机登记 vCPU 数，内存与磁盘容量单位为 GiB。虚拟机可引用已登记的宿主。详情页可反查虚拟机、宿主和手工关联的 K8s Node。修改规格会更新资产记录。
- **文本导入**支持在机器资产或手工新增页粘贴多行清单（仅导入机器资产元数据）。机器行格式为 `管理IPv4 [内网IPv4] [SSH端口]`（也支持 `-p 端口`）。分组名单独占一行（有空格的名称可用方括号包围），作用到下一分组。新机器以管理 IP 生成编号，可选物理机或虚拟机，分组、内网地址和显式端口保存在显示名称中。已有机器按唯一管理 IP 匹配。核对右侧字段后点「预览导入」，再确认写入。
- **CSV 导入**使用 UTF-8 模板填写 `asset_id,name,kind,address,cpu_count,memory_gib,disk_gib,host_asset_id`（仅导入机器资产元数据），上传后点「预览 CSV」。必填列为编号、名称和类型。`physical` 表示物理机，`vm` 表示虚拟机。宿主可以出现在同一批次的任意位置。确认前核对可新增、重复和错误行数，只导入可新增记录。每批最多 2,000 行、1 MiB。按批次号回查可查看台账写入结果（存量历史批次仍兼容只读回执查询）。
- **机器 SSH 登录凭据**统一走受管凭据中心（旧版 `scope=machine_and_credentials` 单机私有口令导入已退役，存量历史记录仅保留只读回退）：在「凭据」页创建并激活受管 `opaque` 凭据（支持密码或私钥预设），再在「机器资产」单机详情或批量工具栏点击「绑定受管凭据」完成 1 对 N 安全绑定、连通性验证与无 Agent 巡检。
- **集群资产**中点「从 Agent 导入」，填写资产编号、名称和来源 Agent。指定命名空间时仅验证该空间的 Pod 列举权限；留空时读取 Namespace 对象。先预览再确认，Gateway 在确认时重新读取。集群列表保存来源、验证时间和命名空间，断线后仍可查询。展开命名空间可进入对应范围的实时工作负载。
- **凭据**沿用 Gateway 受管凭据。在已关联在线目标的资产详情点凭据按钮，进入「当前目标可用」；具备管理权限的用户可在「我管理的」中按类型筛选（全部 / 模型服务 / 镜像仓库 / 通用密钥 / Helm 仓库 / Git 令牌 / TLS 证书），并按每行展示的四步阶段指引（`1/4 待写内容 → 2/4 待绑目标 → 3/4 待验证 → 4/4 待激活 → 已生效`）顺畅完成创建、结构化表单写入（支持按需切换高级 JSON，提交或关闭即清空敏感字段）、绑定目标（`modelProvider` 直接下发至 Agent `settings.json`，免填 K8s Secret namespace）、验证暂存、激活与吊销。列表只显示名称、状态、阶段、版本和目标等日常信息；排查时可点「详情」查看凭据编号、所选版本的编号与校验值、目标绑定编号。适用类型、从已有 Secret 导入的操作见 [凭据说明](CREDENTIAL_RESOURCES.md)。资产文件只填写元数据。

迁移顺序、接口和权限见 [API 指南](DOOPS_API_GUIDE.md#资产登记)。

打开「平台管理 → Agent 管理」，选择已登记的 Agent，按机器、集群或业务系统逐项分配。每项资产可以供多个 Agent 查看。撤销仅影响所选目标的显式分配，台账直接关联由对应资产详情维护。登录凭据及目标授权沿用各自的管理流程。

### Agent 运行监控、机器资源与目标联动

「Agent 运行监控」（原「平台监控」，`?view=assets&area=board`）读取 Gateway `/v1/platform-monitor`，展示 Agent 连接状态、注册凭证绑定、离线保留的运行版本（`release_commit`）与上下线闪断事件、分钟级并发/排队水位峰值，以及所选时间窗内的调用趋势、动作分布、大模型 Token 消耗排行、目标与账号使用排行、正在执行的操作、MongoDB 持久化的脱离后台任务和近期异常（`outcome_unknown` 以警告态单独标识，提示核对状态后再决定是否重试）。Gateway 同步返回派生字段 `gateway_release_commit`（当 Gateway 构建包含合法 40 位 hex commit 时）、`drifted_online`（在线 Agent 中与基线不一致或未上报提交的台数；开发构建缺省合法 commit 时按非主版本/未上报统计）、`offline_total`（`recent_offline + history`，全部已知离线未归档目标数）与节点级 `version_drifted`（对接旧版 Gateway 缺省这些字段时由控制台前端自动回退推导）。当存在相对 Gateway 基线的在线漂移时，顶栏与「Agent 运行与版本状态」卡片明确展示当前基线 commit（前 8 位）与漂移台数（如 `基线 b5689222 · 10 台在线 Agent 版本漂移`）；「Agent 节点」列表过滤区提供「全部 / 版本漂移 / 离线」快捷筛选芯片，并在漂移在线节点的 `release_commit` 旁显示 `warning` 态「版本漂移」徽标，方便管理员一键筛出待升级节点与未归档离线目标清单。平台管理员查看全局实例、并发水位与账号统计，普通账号仅查看本人授权目标与本人/自有凭据范围内的调用记录。

在线 Agent 行内可点击「准入队列」实时拉取 `do-agent` 名额与排队会话，也可一键进入该目标的工作区、「机器资源」单目标视图、自动化或审计记录（带 `correlation_id` 的异常自动定位到该操作的审计回执）；顶栏旁的「返回 Agent 运行监控」可回到原筛选状态。

从机器详情点「进入目标运维」，或从集群命名空间点工作负载入口，页面会切换到该 Agent 的操作区；点「查看机器资源与告警」（离线机器显示「查看历史监控与告警」）可直接进入该目标的统一「机器资源」单目标视图且不中断或重置当前工作区会话。目标选择器旁的返回按钮回到原资产/态势/运行监控页面，恢复筛选和展开位置；从侧栏主动切换入口会自动清除历史返回上下文。

在「业务系统」登记系统编号、负责人和服役状态，再添加来源目标、命名空间、应用与可选数据库。保存表示操作员已核对所填关系。管理员维护记录，其他用户仅能查询自己目标内的部署。

在机器详情中可通过已领取的 Agent 核验主机指纹、获取宿主采样。主机侧按分钟生成带身份的 JSON；页面按采样时间展示系统、内核、进程和资源使用情况。

从侧栏「监控中心 → 机器资源」（`?view=assets&area=monitor`）或旧书签 `?view=console&tab=monitor` 进入统一监控中心，可在「全网资源总览」（跨 Agent 机器/K8s/容器/应用/数据库快照总览、Top 排行、趋势、「仅看异常 / 离线」筛选及按已启用系统巡检 Skill 显式触发的「立即全量采集」）与「单目标时序与告警」两张页签间自由切换；点击全网超阈值告警或资源详情抽屉会直接定位至对应资产与指标卡片，在「机器资源」内切换右上角目标（含离线目标）会就地切换单目标曲线而不离开监控页。单目标页签支持选定任意在线或离线 Agent，收敛展示「资产时序与告警」（`/api/assets/monitor`，自动接收 Skill-First 定时/手动巡检 `EvidenceEnvelope.series[]` 桥接样本与外部采集器 `action=ingest` 样本，支持管理员保存或删除阈值告警规则）与「能力包巡检趋势」（`/api/monitor/metrics`，覆盖全部已启用的基础巡检、安全巡检与自定义 Skill，按 `1h–30d` 窗口展示全量巡检数值曲线，并支持直接点击「执行当前能力包」立即采样）。在线目标默认以顶栏「一键巡检采集」（按目标能力显式下发已启用的系统巡检 Skill）为主路径，折叠区「按项专项能力包采集」提供「采集虚拟机 / 主机」「采集运行中容器」「采集应用指标」「采集 K8s Pod」（经 `POST /v1/monitor/runs` 触发对应内置能力包；「采集 K8s Pod」可选填写 K8s 命名空间，作为 `NAMESPACE` 输入完整采集该命名空间内全部 Pod，留空则采集全集群或自身命名空间内的全部 Pod），所有巡检指标在同事务内统一写入时序样本与全网资源快照。[设备与容器指标说明](ASSET_MONITOR_DEVICES.md)

在「目标运维 → Agent 概览」（支持 `?view=console&sub=manifest|workspace` 持久化子页签并兼容旧书签 `?view=console&tab=assets`）内置「运行概览」「资源清单」「Agent 可管理范围」三张页签：「运行概览」展示目标机器状态、紧凑摘要版资源清单与节点运行时能力；「资源清单」属于 Core Shell 能力，展示全量实时发现资源（复用 `/v1/assets/target-manifest`，支持按类型/核验状态筛选、关键词搜索、重新同步，平台管理员可一键登记待登记资源，普通用户只读核对差异）；「Agent 可管理范围」（由 `doops.cmdb` 插件提供）展示该 Agent 获分配的机器/集群/业务系统台账（`/v1/assets/workspace`，支持搜索筛选，平台管理员可就地切换「管理分配范围」完成分配与撤销）；概览顶栏亦提供「查看机器资源」直达入口。

## Current Gateway Console

The production application is the Next.js console at `/console`. Users sign in
with their existing Gateway account or user token, select an explicit target,
and execute operations under that identity. The console stores the Gateway
session in an HttpOnly cookie, restores and clears it through `/api/session`,
and does not expose the token to React state, localStorage or copied examples.
When the Gateway returns a token expiry, the cookie lifetime is capped at that
expiry and never outlives the token. A token with no expiry keeps the console's
local 90-day session cap; that cap is only browser storage policy, not token
validity. `GET /api/session` refreshes the cookie `Max-Age` after a successful
identity check, so a long-lived or sliding token stays in the browser. An
authentication 401 (expired, revoked, invalid) clears the cookie and returns
HTTP 200 with `session: null`, so the console returns to the login page instead
of showing a restore failure. A temporary Gateway 5xx keeps the local session
cookie so a transient outage does not force a new login. A 403 means permission
denial and keeps the login cookie.

Password login, token import and session restore all validate against
`GET /v1/auth/me`. The Gateway supplies the real username, platform-admin flag,
current token ID, issue time and optional expiry. The console does not infer
identity from target visibility or probe an admin-only endpoint. An absent or
malformed identity endpoint is an explicit error and does not create a cookie.
Token login therefore displays the real username and restores only that user's
target/session selection. The token page marks the current login token; revoking
it removes access for the console, CLI and any other clients using that same
token. Logging out via `DELETE /api/session` calls Gateway `POST /v1/auth/logout`
before evicting pooled WebSocket connections and clearing the browser cookie:
Gateway revokes password-login session tokens on the server while keeping
imported administrator-issued API/PAT tokens intact (explicit revocation for
service tokens remains on the token management page). Password-login tokens are renewed
by the Gateway on authenticated use, and the console cookie is refreshed when
`GET /api/session` succeeds; administrator-issued service tokens are not renewed.

- AI conversation uses the shared Agent Cloud `AgentWorkspace`, v2 runtime,
  queue and store. The host supplies only Gateway transport, target/session
  routing and the AI deployment dialog. The session API requires the Agent's
  explicit structured ACP event capability and never downgrades to the old chat
  engine. This source change needs a new shared package publication and matching
  Agent/Web rollout; local fixture evidence is not production acceptance.
- AI diagnostics run on the Agent and query runtime metadata instead of reading
  settings or API keys. The console sends them, and the database and website pages
  use the same prompt RPC with `operation=ask` (the website page sends
  `operation=apply` when the user submits a change). The AI deployment dialog submits `operation=apply` with a reviewed
  `application_plan` and optional managed credential names. It never forwards draft chat text to the executor.
- After Gateway initialization succeeds, the console clears the 45-second
  connection timer. Gateway owns the normal prompt/apply execution deadline
  (currently 60 minutes); the console keeps a 65-minute watchdog margin so it
  does not cancel an authorized repair before Gateway returns its terminal receipt;
  waiting for its first output or a quiet tool does not cause an earlier timeout,
  and progress events do not reset the deadline. Metadata requests retain their
  separate 45-second limit. At the execution deadline, the console requests
  cancellation and waits up to 15 seconds for the original RPC's terminal result.
  A cancellation ACK is not completion; if no terminal result arrives, the outcome
  remains unknown and the mutation is not automatically replayed. See the
  [execution lifecycle](DOOPS_API_GUIDE.md#执行生命周期).
- Tool start/end status is progress only. Apply success or failure comes from the
  trusted structured tool receipt, not the model's final wording or an unrelated
  successful tool call. An explicitly unexecuted Helm validation/preparation
  failure can be followed by a corrected call for the same target, release and
  namespace; a real execution failure or unknown outcome remains unresolved.
- Helm success is the actual release terminal state: the release must be
  `deployed` and the revision and description must belong to that mutation.
  Business health and functional acceptance remain task-level checks. Native MCP
  `isError`, protocol errors and interrupted streams remain failures. Helm
  parameters, values behavior, credential origin selection and failure handling
  are defined in [NATURAL_LANGUAGE_DEPLOYMENT.md](NATURAL_LANGUAGE_DEPLOYMENT.md).
- In the terminal, Enter submits and Shift+Enter inserts a newline. While composing text
  with an IME, Enter and the arrow keys select candidates instead of running commands or
  browsing history. Nonblank commands are submitted as typed; the console does not repair shell quoting.
- While a terminal command is running, target/session and in-console navigation
  remain locked so the original output and Stop control stay available. A failed
  stop request keeps the lock until a remote terminal result arrives. Background
  target refreshes do not replace a running terminal's target. Disconnecting an
  idle session displays a pending screen so a new command cannot start mid-logout.
- Open **Kubernetes** in the console to browse Pods, Deployments, nodes and namespaces on the selected target. The initial view lists Pods across namespaces. Select a kind or filter by name or namespace to find a resource. Click its name to run a read-only `describe` in the operations panel. Refresh reloads the lists through `doops_k8s` and shows read errors for the affected kind.
- To query workloads in a single namespace, type its name in **查询命名空间** and select **应用范围**, or select **查看工作负载** on a namespace row. In this scope the console requests Pods and Deployments directly in that namespace. Use **返回整个集群** to restore the cluster view. The node list shows CPU and memory as reported by the Kubernetes Node capacity fields.
- Kubernetes Execute stays in the same position and is disabled during a call.
  Stop is a separate control, so a double-click cannot cancel the submitted
  operation. Later clicks in the same double-click gesture cannot resubmit even
  after a fast result. Errors wrap below the controls without compressing their labels.
- Agents advertising `upgradeAudit` v1 have an image-reference upgrade/rollback form.
  The console runs preflight before apply, sends the source commit and CI URL, and
  joins all stages with one operation ID. Accepted is not completed: the page
  observes that Job, verifies the Gateway protocol and the expected release commit.
  A rollback uses the commit recorded in its historical receipt. Audit completion
  errors retain the accepted Job for verification and remain visible failures,
  including failures from the final initialize probe. Completed version verification
  releases the execution controls while the audit warning stays visible; the page
  does not wait for audit storage to recover. An unresolved Job still requires
  observation before another mutation. A definite final protocol or commit rejection
  starts one rollback and verifies the historical commit. Audit-only failures,
  network uncertainty and stopped observation do not start a rollback.
  The latest operation is kept in sessionStorage, scoped to Gateway, user and
  target, for resuming observation without resubmitting a mutation. The operation's
  audit records are available from the upgrade panel. First-upgrade and installation
  limits are defined in [BUILD_DEPLOY_SOP.md](BUILD_DEPLOY_SOP.md).
- Credential pages manage create, staged payload, target bindings, persisted version
  metadata, verify, promote, grant revocation and resource revocation. Payload
  input uses the credential endpoint only and never enters an AI task.
  The `凭据组` button creates a credential bundle and looks one up by name; a
  bundle holds credential IDs only. Steps and limits are in
  [CREDENTIAL_RESOURCES.md](CREDENTIAL_RESOURCES.md#bundle).
- The audit page exposes target/session/self/global scopes, action/status, operation
  ID and time filters, and cursor pagination (querying `PAGE_SIZE + 1` rows per page so
  the top summary and footer explicitly distinguish "all N matching records loaded" from
  "older records available" with a load-more control). Routine `observing` upgrade polls are
  hidden by default; terminal observations remain visible. Each row shows its audit
  ID, operation ID, elapsed time, byte counts and available evidence.
  Users can read their own history; global audit requires platform admin.
  Credential owners also see events that reference their credentials. Audit
  query indexes are created when the Gateway starts.
- Open **数据库** and select an instance. Choose its managed connection to read the database directory. Open a database for its tables and schemas, then select a table to preview rows. The breadcrumb returns to the previous level. Access to each database uses the binding for the selected credential.
- Inventory groups a StatefulSet with Pods whose controller reference matches its UID, kind, name and namespace. Its governing Service supplies the address only when the selector matches its Pods exclusively. Other candidates remain separate. A missing service endpoint is shown as **未确认服务地址**. Previously discovered member IDs can still be used with their existing credential bindings.
- Database assets are managed strictly as lightweight CMDB metadata records (**资源目录 → 数据库** `?view=catalog&kind=database`) and read-only Kubernetes Service/StatefulSet discovery; DoSql query/migration execution and SQL drivers have been retired.
- 从「业务系统」台账进入「站点运维」，可按关联域名预填只读巡检。Nginx 工作台通过 `doops_agent_prompt` 调用 `nginx-ops`，沿用当前目标、授权与执行审计。[交给 DoApp](#从站点运维交付给-doapp) 通过可选配对接口单独提交，运维提示词不会直接发布站点。
- Administrator mutations are audited with actor/token IDs, resource metadata,
  HTTP result and stable errors. Credential/configuration bodies are excluded.
  Unavailable audit storage blocks a mutation.
- 平台管理的「敏感词」页签维护一 Gateway-side filter shared by prompts and raw
  commands: one rule table applies to `doops_agent_prompt` instructions (including
  the SQL body of a direct dosql prompt) and to `doops_shell` / `doops_bg` /
  `doops_ssh` commands (and `doops_terminal` inputs marked `source=ai_suggestion`,
  decoded after stripping bracketed-paste framing). Each rule targets all text,
  prompts only, or commands only; matching ignores letter case and collapses
  consecutive whitespace. A hit rejects the call with
  `sensitive_prompt_blocked` or `sensitive_command_blocked` and records a
  `blocked` audit entry without echoing the matched word to the terminal. A
  whitelist entry exempts one user or one Agent target (cluster plus optional
  instance; an empty instance means the whole cluster). A global switch controls
  the whole filter and is **off by default**, including after an upgrade: rules
  and whitelist entries persist and stay editable, but nothing is intercepted
  until an administrator turns the switch on. The page shows the current state
  and warns while it is off. Toggling it uses a PATCH request to
  `/v1/admin/sensitive-filter` with an `enabled` boolean; the change applies to
  new requests immediately. Rules and whitelist
  entries are stored in `<dbDir>/sensitive-filter.json` with an atomic 0600
  write; each rule is at most 128 characters and each list holds at most 500
  entries. The filter only sees text users submit directly. The Agent-side static
  `commandDenyRules` still covers Bash and structured Kubernetes commands that
  the AI starts itself, so the two layers complement each other; see
  [design/COMMAND_FILTER.md](design/COMMAND_FILTER.md). A damaged filter file is
  logged and treated as empty so a moderation setting cannot take the Gateway's
  AI and terminal paths offline.
- 平台管理「用户」页签支持创建账号、重置密码、停用/启用与永久删除，并与 Gateway fail-closed 不变量保持一致：当前登录管理员账号在列表中标注「当前账号」并禁用自停用与自删除，仅剩一位活跃平台管理员时同样禁用停用与删除；普通用户可随时停用或经二次确认弹窗永久删除（原子清理其令牌与目标授权、保留历史审计记录，若仍持有未吊销凭据或关联资源则返回 `409` 并给出明确中文提示）；行内停用/启用与删除按钮采用同步单飞行并发锁防双击，遇到 `403` 时会提示核对当前浏览器会话是否已切换账号。
- 管理员实例页将在线、近期离线、历史和已归档记录分开计数。历史和已归档记录默认折叠；
  只有离线记录可归档、恢复或退役删除，点击对应操作直接提交。归档和退役删除都不会自动删除 target 授权、令牌、凭据绑定或审计历史，
  退役删除后会提示仍指向该目标的关联引用数量，Agent 重新连接时会自动恢复记录。离线超过 14 天的实例记录由 Gateway 自动删除，授权仍保留。
- The console mirrors its `/console` view state (view, tab, asset area, catalog
  kind, deploy section) in the URL query and the `/console/admin` page syncs its
  active tab to `?tab=`; reloads and Back/Forward restore the state and links are
  shareable. Tokens and session IDs are never serialized into the URL.
- The database and image catalog ledgers and the Kubernetes cluster
  ledger can jump straight into the selected online Agent's live panels via
  直接操作当前目标；「业务系统」可一键带着域名进入「站点运维」或 AI 排查. Demo mode reaches the same panels.
- The Agent overview shows a node info card that streams `doops_node_info`
  output (uname, uptime, memory, disk and tool capability lines), rendered in a
  scrollable block with capability badges for OK/runtime and MISSING tools.
- The Files panel uploads text files up to 256 KiB with one `doops_file_write`;
  any other file up to 64 MiB uploads as 3 MiB base64 chunks written under
  `.doops-upload/` and assembled by one `doops_shell` command that verifies the
  SHA-256, renames atomically and cleans staged parts. Single-file download reads
  size + SHA-256 first, then fetches 3 MiB base64 ranges via `doops_shell` and
  verifies the assembled bytes before saving. 新建目录 and 重命名 read the new name in
  an input dialog; 删除 (file or directory) and 清理工作区 (wipe the whole workspace
  and its bare repo) always ask for confirmation first and are rendered as
  destructive. Editing is capped by the Agent's `doops read` limit (1 MiB by default),
  so an oversized or binary file opens as a read error instead of an empty editor;
  single-file upload is capped at 64 MiB and points at `doops push` beyond that.
- The Files section is labeled 文件工作区 in the sidebar (the tab id stays `files`).
  Its 「上传文件」/「上传文件夹」 entries are native `label` + `<input type="file">`
  pairs, so the browser opens the chooser itself instead of a scripted
  `input.click()` that mobile browsers and some WebViews ignore. The picker's
  selection is copied to a plain array before the inputs are cleared, because
  Chromium empties the live `FileList` as soon as `input.value` is reset — without
  the copy a pick uploads as "0/0" with no error. While another
  operation runs the labels lose hover, the input is disabled, and a skipped drop
  says why. Files and folders can also be dropped anywhere on the panel and land
  in the current directory with the same progress block. 停止 aborts the in-flight
  chunk through an AbortController, and every file that did not finish is offered
  again as 继续上传 N 个, which retries only those. Failures are translated into
  Chinese (size limit, binary file, missing path, permission, disk full, shell exit
  code) instead of showing the raw Agent error.
- New files and unsaved edits are kept in an in-memory draft map. A draft with no
  remote counterpart shows as a 未保存 row above the listing, opens directly into
  the editor, and can be discarded without touching the Agent.
- Markdown files (`.md`, `.markdown`, `.mdx`) open with an 编辑/预览 switch; the
  preview renders through the shared Markdown component with images disabled, and
  the editor keeps the plain-text source for saving.
- The console-side 「检查部署」 action is removed from the Files panel; deployment
  checks stay in the CLI (`doops check`) and the Agent tool.
- Knowledge-base and Files panels keep unsaved drafts across tab, target and
  session switches, and lock target/session/navigation while an operation runs.
- While a panel operation (Files, Knowledge base, Database, Website, Kubernetes,
  Image, node info) runs, menu navigation,
  tab and session switches and browser Back/Forward are locked, the same as for
  a running terminal command. A running AI task additionally blocks a session
  switch; its panel stays mounted, so other tabs remain reachable.
- The session field switches the session on Enter or blur, not per keystroke;
  Escape restores the current session and an invalid name is not applied.
- The AI assistant header lists recent `console-` sessions for the selected
  target, derived from the user's latest 1000 audit records, and switches to
  one on selection.
- The sidebar's 「自动化」 entry (`tab=tasks`, accessible even before selecting a
  target, and also backing legacy `?view=assets&area=inspection` links) provides
  three tabs: 「定时任务」 (configured `monitor_schedules` only — no mixed-in
  ad-hoc duplicate cards — with target/all scope toggle, immediate execution
  drawer, inline per-schedule history, timeline dots, in-place artifact detail,
  and platform-admin create/edit/toggle/delete), 「执行记录」 (chronological log
  of all scheduled, ad-hoc, and retest executions with source/status/target
  filtering and in-place report detail), and 「一次性后台执行」 (readable Chinese
  command parsing with working directory, step breakdown, cross-task diff
  parameter chips, optional raw command toggle, structured creation with
  optional title/workdir, status filtering, search, live duration, failure
  excerpt & exit code, split-pane redacted output viewer with AI explain
  handoff, copy/export/refill, and one-click cancel for the current user's
  Gateway-hosted detached `doops_bg` tasks — `running`, `success`,
  `error`/`failed`, `canceled`, `timeout`, `outcome_unknown` — for the selected
  target, even while the Agent is offline; the tab badge shows `运行中 N` only
  when `running > 0`). Detail output polls every 3s while a background task runs;
  停止 submits directly without a confirmation dialog and only acknowledges the
  request — the terminal state still arrives through the task record. A finished
  task reports 「任务已结束」; `outcome_unknown` is marked with a warning banner
  prompting verification before refilling and retrying.
- The terminal's 「后台运行」 button submits `doops_bg` with `detach: true` and
  does not take the terminal running lock: leaving the page only ends the
  browser stream. It is disabled with 「Gateway 未启用后台任务」 when the
  Gateway lacks the `detachedBackground` capability or the target is offline.
- The terminal's 「停止」 submits `tools/cancel` for the running `doops_shell`
  call and never assumes it worked: the panel reports 「已请求停止」, then
  「远端已确认取消」 when the Gateway acknowledges, or
  「停止没有生效：…」 when the Gateway has no such call. The command stays
  locked until real terminal evidence arrives — the Gateway gets 30 seconds to
  confirm and the browser waits 35 — so an unconfirmed stop ends as
  「远端终态未确认」 instead of a silent success. 「✓ 完成，退出码 N」 is printed
  only when the Agent actually returned an exit code; a plain `doops_shell`
  success reports 「✓ 完成」.
- The terminal has two tabs: 「交互终端」 (default) and 「命令」. 交互终端 drives a real
  PTY on the Agent through the `doops_terminal` tool, so `cd`, exported environment,
  full-screen programs such as `top` and Ctrl-C behave normally, and a page refresh
  reattaches to the same shell by `term` id. Console requests reuse a pooled Gateway
  WebSocket per `(gateway, token, cluster, instance)` via `/api/terminal/input` and
  `/api/terminal/stream` (up to 200 pooled connections per BFF instance, 60s idle close,
  5m max lifetime graceful rotation so in-flight long-poll reads settle cleanly while new calls open a fresh WS; immediately evicted—including draining connections—on logout or Gateway `-32001` token revocation).
  When the Agent advertises `features.long_poll=true`, `/api/terminal/stream` pushes
  NDJSON output chunks using bounded `read` long-polling (`wait_ms` up to 10s); older
  Agents without `features.long_poll` automatically fall back to 250ms polling. A dropped
  browser still never kills the remote shell. On recoverable disconnects (network drops,
  502/503/504, Gateway restarts, target temporary offline `-32004`, or laptop sleep wake via
  `online`/`visibilitychange` and `targetOnline` recovery), the terminal stays mounted,
  enters 「重连中…」 and retries with bounded exponential backoff (`1s → 2s → 4s → 8s → 15s`,
  up to 8 attempts), resuming the same remote `term` at the current `cursor` without
  duplicating rendered history or automatically opening a new shell only when the Agent
  explicitly reports the PTY gone; auth/permission errors (`401`/`403`) fail closed without
  retrying. In disconnected, error, or reconnecting states, the status bar exposes
  「重新连接」/「立即重连」 to restore in place without reloading the page. The terminal belongs to the console session that opened it: another session cannot read,
  write, resize or close it. Before starting a shell the Agent normalizes SIGINT: if it
  inherited `SIG_IGN` from systemd/Kubernetes, it takes SIGINT over itself so the PTY
  shell and its foreground jobs get the default disposition back — otherwise an
  interactive bash keeps ignoring it and Ctrl-C only echoes `^`C. The Agent keeps at most 4 terminals per session and 32
  overall (atomically reserving capacity before spawning local PTY or remote SSH handshakes so concurrent opens cannot overshoot limits) and reaps an idle one after 30 minutes; terminal inputs larger than 64 KiB are rejected with an explicit JSON-RPC `-32602` error instead of silent truncation, and the web console automatically chunks large pastes in ordered 32 KiB UTF-8-safe segments. 「断开」 sends `close`, which hangs up
  the process group. 「命令」 keeps the single `doops_shell` execution with exit code,
  「后台运行」 and 「停止」 for deterministic one-shot commands, and is the fallback when
  an Agent predates `doops_terminal`. 当当前会话的 AI 助手正在执行任务时，「命令」页自动以
  `<session>-cmd` 同源隔离会话提交单条命令，避免与 AI 助手的 `workspace:<session>` 租约互斥排队；
  终端面板在首次打开或命令执行期间保持后台持久化挂载，切到其他页签或视图不会中断命令也不会锁死侧边栏导航（离开「终端」页后顶部展示非阻塞状态条并支持一键返回查看，仅切换目标或会话时先提示等待或停止）。
- 在终端的「交互终端」或「命令」输出区拖选文本后点击鼠标右键（按住 `Shift` 右键保留浏览器原生菜单），弹出跟随主题的终端右键菜单：
  - **「复制选中内容」**：将选中文本写入剪贴板（兼容非 HTTPS 内网控制台环境）。
  - **「AI 单次解释 / 排查」**（交互终端首选）：将选中文本直走 `POST /api/terminal/ai` 单次模型调用，快速在终端底部返回中文解释与只读排查命令，不弹开右侧「AI 协同」侧栏。
  - **「转入 AI 协同深入排查 / 发送到 AI 执行」**：复制选中文本的同时，在终端右侧自动展开同屏 **「AI 协同」** 分栏（窄屏下为上下分栏），携带当前目标、终端类型与工作目录上下文直接向当前会话的 DoAgent 发起多轮分析排查；交互终端通过 `ResizeObserver` 自动随分栏宽度调整行列尺寸，保持当前 PTY 会话不中断、不丢屏。若当前会话已有运行中的 AI 回合或目标模型尚未就绪，选中内容会自动保底填入 AI 输入框，不会丢失或触发并发报错。
  - **「填入 AI 协同输入框 / 填入 AI 输入框」**：展开右侧同屏「AI 协同」分栏并将选中终端片段追加到输入框，便于补充说明后再回车提交。
  - **「粘贴到终端」**（仅「交互终端」）：在浏览器允许读取剪贴板时将文本经统一输入队列写入当前 PTY 并同步更新乐观行缓冲。
  终端采用合并后的单行极简顶栏（整合「交互终端 / 命令」切换、连接状态与当前目录、**「提示命令 | 派给 AI」双模式切换**、`AI 提问`、**「AI 协同」** 可拖拽分栏开关、重连/断开与会话选择；空终端隐藏静态引导条，仅在有命令记录或全屏程序时按需展示最近命令块）：
  - **模式 1 · 「提示命令」（单次快答，不污染 AI 助手）**：默认模式或输入 `# <问题>` / `? <问题>` / `？<问题>` 固定触发单次模型调用，经 BFF `POST /api/terminal/ai` 直调 Gateway `POST /v1/terminal/ai`，复用该目标已激活的 `modelProvider` 凭据并记录 `terminal:ai` 审计与 Token 用量（默认对发往上游模型的提问正文与终端上下文执行秘密脱敏，PEM/Bearer/JWT/云厂商密钥/凭据 URL 等自动替换为 `[REDACTED]`，可通过 `DOOPS_TERMINAL_AI_REDACTION=audit|off` 按需关闭；Gateway 托管 `modelProvider` 凭据本身始终严格隔离不回传），在终端底部紧凑展示建议命令与来自 `dispatcher.Assess` 的语义风险徽章（默认仅提醒不拦阻常规操作），支持「插入」「运行」（安全命令携带 `source=ai_suggestion` + `suggestion_id` 经敏感词与 `commandDenyRules` 校验，高风险命令或旧版 Agent 仅允许「插入」）「复制」及「派给 AI →」。
  - **无 Agent 机器一键 Web SSH 终端与只读 SFTP 文件浏览**：在「资产登记 → 机器资产」中，已绑定中转 Agent 与受管 SSH 凭据的无 Agent 主机可直接点击「SSH 终端」（复用 `doops_terminal op=open` 打开交互式 xterm.js PTY，支持同中转节点下选择另一台机器作为跳板机、`Warn-First / Strict` HostKey 模式切换与内联单次 AI 建议）及「文件浏览」（调用只读 `doops_ssh_sftp` 浏览目录、预览 ≤ 512 KiB UTF-8 文本与下载文件，符号链接标记只读禁止穿透）。
  - **Harbor 镜像台账与自动发现**：在「资产登记 → 镜像仓库」提供 Harbor / Registry 实例登记、受管凭据绑定、一键自动发现扫描、周期定时计划管理及项目/仓库/Tag/运行态多维检索。
  - **模式 2 · 「派给 AI」（直接拍给 AI 助手自主执行）**：使用 `@ai <任务>` / `## <任务>` 前缀，或在 `⌘I` / `Ctrl+Shift+I` 提问框点击「派给 AI」（`⌘+Enter` / `Ctrl+Enter`），自动附带当前目标、目录与最近命令块上下文并展开右侧「AI 协同」分栏直接交由 DoAgent 多轮排查执行。自然语言自动拦截默认关闭（避免在终端或交互程序中输入中文回车被误改写为 `# ...`），可在行内提问栏按需手动开启（仅在支持 OSC 133 提示符锚点的目标上生效）。
  - **中文输入法 / 语音输入与 UTF-8 支持**：交互终端接入 `lib/terminal-ime.ts` 输入法守卫（覆盖中文拼音、中文标点、搜狗/豆包/系统听写等 `insertFromComposition` / `insertReplacementText` / `keyCode=229` 上屏路径，零丢字零重复并在非组合态清理残余缓冲），补充中文字体回退链；Agent 侧 PTY 与子进程统一确保 UTF-8 locale（兜底 `LANG=C.UTF-8` 并移除 `C`/`POSIX` 覆盖）并开启 termios `IUTF8`，保证中文回显与退格删除正常。
  - 交互终端在 bash ≥ 4.4 目标上由 Agent 为每个终端生成独立 rcfile 注入 **OSC 133（A/B/C/D）与 OSC 7（动态 cwd）**（不改全局 `/root/.bashrc`，保留 `_doops_audit`，终端关闭时自动清理；`/bin/sh` 或旧版 bash/Agent 自动降级，无 OSC 133 时用 POSIX `Ctrl-U` 清行提交注释并支持 `⌘+↑↓` / `Ctrl+Shift+↑↓` 块跳转、`exit 127` 兜底「转 AI 提问」与备用屏放行）；侧栏头部支持一键切换到独立「AI 助手」完整视图，分栏宽度可通过中间拖拽分隔线自由调节；在分栏态下 AI 助手底部隐藏冗余手动命令输入框，建议命令优先「填入终端」/「终端运行」（安全命令经 `source=ai_suggestion` 过滤，高风险命令仅填入等待人工回车确认）。

Explicit execution and management buttons submit their operation directly,
without an extra confirmation dialog or checkbox. Invalid inputs, unavailable
targets and operations still running retain their actual state restrictions.
Creating a new session does not replay a previous command or resolve an unknown
outcome. The original receipt stays visible.

The complete Web/CLI/skill boundary and authorization matrix is documented in
`UNIFIED_OPERATIONS_WORKBENCH.md`.

Deploy Gateway and Web from matching published artifacts — GitHub Release assets for
Gateway and explicit operator-built image digests for Web — with the canonical host
scripts. Record the binary source commit, Web digest, health, reconnects and
rollback artifact. Local fixtures do not establish live Helm or production-user acceptance.

## What's New in the Console

The console answers "what changed in this release" from the repository's
`CHANGELOG.md`, not from a Gateway feed. `Dockerfile.web` copies that file into
the Web image; `lib/server/changelog.ts` reads it while the page is rendered and
`lib/changelog.ts` parses it, so `app/console/page.tsx` hands plain release
data to the shell. The dialog needs no Gateway RPC and no runtime HTTP request,
so it keeps working with an air-gapped Gateway.

- The current version is the newest versioned entry in `CHANGELOG.md`.
  `[Unreleased]` is parsed but never shown: it belongs to a release that does
  not exist yet. Empty releases, repeated version sections and headings without
  a version are ignored. A pending change becomes visible by renaming the
  heading to `## [<version>] — YYYY-MM-DD`; the date stays optional.
- Content is merged across the releases in range: sections are ordered as
  Added, Changed, Performance, Fixed, Security, Deprecated and Removed, and an
  unknown `###` heading falls into 其他. Every item keeps the version it
  arrived in, and an item repeated across releases is shown once.
- Inline formatting is limited to `code`, **bold** and http(s) links. Other
  Markdown, including raw HTML, is rendered as text; a non-http(s) link target
  stays plain text.
- The header entry is always available when releases exist, and disabled when
  the image carries no changelog. It shows a dot while the browser's last seen
  version is older than the current one; a first visit has no remembered
  version and therefore no dot.
- The dialog shows one merged view: a "v<current> 更新内容" title, a subtitle with
  the version count and range, one heading per non-empty category with an item
  count, and every item tagged with the version it arrived in. The automatic
  popup shows the releases since the browser's last visit. The manual entry can
  switch between "since last visit" and the latest 10, 20, 50 or 100 releases;
  when nothing is new since the recorded version it falls back to the latest 10
  releases and says so. It closes through the Close button, Escape or the
  overlay.
- After an upgrade the dialog opens once by itself, unless the browser asked not
  to be popped up again today ("今天不再弹出"). A first visit only records the
  current version, so a new user is not shown history. The automatic popup waits
  until the session is restored and the onboarding guide is closed, and opens at
  most once per page load. Opening the dialog, automatic or manual, records the
  current version and clears the dot, so a reload does not open it again. The
  quiet choice suppresses automatic popups for the current local day only; it
  never disables the header entry.
- State lives in browser localStorage only, under `LAST_VERSION_KEY` and
  `QUIET_DAY_KEY` (defined in `lib/whats-new.ts`). It stores version strings and
  a local day, never a token or identity, and nothing is reported to the
  Gateway. A browser that blocks storage behaves like a first visit and can
  still open the dialog manually.
- A missing, unreadable or empty `CHANGELOG.md` is not an error: the console
  renders, the dialog has no notes and its entry is disabled.
- A user-visible change updates `CHANGELOG.md` in the same change and moves its
  `[Unreleased]` entries under the release heading when the version is cut.

## 部署

- 生产控制台是仓库根目录的 Next.js 应用，由 `Dockerfile.web` 构建，由操作方以显式
  registry/repository/tag 推送，例如 `registry.example.com/doops-web:<tag>`。
- Gateway 主机上的正式发布使用 `backend/scripts/deploy-web-console.sh`，只接受
  immutable image digest，先在 `127.0.0.1:3001` 启动候选容器并验证，再替换
  `doops-web`；旧容器保留为 rollback。随后用
  `backend/scripts/deploy-gateway-tls-proxy.sh` 发布版本化 Nginx 配置。
- 生产容器必须设置 `DOOPS_CONSOLE_ALLOWED_GATEWAYS`，值为允许代理的 Gateway
  origin，多个值用英文逗号分隔，例如
  `DOOPS_CONSOLE_ALLOWED_GATEWAYS=https://doops.example.com`。控制台只接受精确
  origin，未配置时生产代理接口拒绝请求；除本机 loopback 外，生产 Gateway 必须使用
  HTTPS。
- 控制台的变更请求（POST/PUT/PATCH/DELETE）要求浏览器 `Origin` 与控制台同源，并拒绝
  `Sec-Fetch-Site` 为跨站的请求。同一可注册域下的兄弟站点也会被拒绝。
  默认根据 Next.js 接收到的 URL 和 Host 校验来源。TLS 在反向代理终止、公开地址与服务地址不同或有多个公开地址时，
  设置 `DOOPS_CONSOLE_ORIGIN=https://doops.example.com`（多个用英文逗号分隔）。设置后只接受这些 origin。使用正式部署脚本发布单一 HTTPS 入口时，传入 `--console-origin https://doops.example.com`。脚本会验证候选容器及切换后的容器接受该来源并拒绝跨源登录请求。
- 控制台 BFF 向 Gateway 转发的所有请求（包括 `/api/login`、`/api/session`、`/api/rpc`、`/api/admin/*`、`/api/account/*`、`/api/credentials/*`、`/api/audit`、`/api/terminal/*`、`/api/agent-sessions` 等）统一透传经清理截断的浏览器 `User-Agent` 及签名后的真实浏览器地址：控制台从 `X-Forwarded-For` 取地址
  （`DOOPS_CONSOLE_TRUSTED_PROXY_HOPS=0` 关闭转发，一层 Ingress 用 `1`，CDN + Ingress 用 `2`），
  再用 `DOOPS_CONSOLE_FORWARD_SECRET` 对 `时间戳\n地址` 做 HMAC-SHA256，通过
  `X-DoOps-Client-IP` / `X-DoOps-Client-IP-Signature` 转发；终端 WebSocket 连接池同步按来源 IP 与 UA 隔离池键避免跨客户端误归因。Gateway 用同一密钥验证签名
  （误差不超过 2 分钟）后才采用该地址，同时用于登录限流、全链路操作审计与令牌最近使用 IP 追踪。两端都配置才生效；未配置时仅对登录与操作采用直连反代地址。密钥只从环境变量注入，不写命令行参数。
- 审计记录面板（「目标运维 → 审计记录」）现支持查看与筛选登录与安全事件（`auth:login` / `auth:login_failed` / `auth:login_rate_limited` / `auth:token_rejected` / `auth:forbidden` / `agent:connect_rejected`）、操作者用户名与 ID、令牌名称与 ID、来源 IP 与客户端 UA，并提供按 `username`、`client_ip`、`token_id` 的组合筛选；「平台管理 → 令牌」列表新增「最近使用」列展示令牌的最近使用时间与来源 IP。
- 控制台通过 `next.config.mjs` 为所有路由设置纵深防御安全响应头：完整 `Content-Security-Policy`
  （`default-src 'self'`、`base-uri 'self'`、`form-action 'self'`、`frame-ancestors 'none'`、
  `object-src 'none'`、`connect-src 'self'`、`worker-src 'self' blob:`、`img-src 'self' data: blob:`、
  `font-src 'self' data:`、`style-src 'self' 'unsafe-inline'`，生产态 `script-src 'self' 'unsafe-inline'`
  且不含 `'unsafe-eval'`）、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`、
  `Referrer-Policy: same-origin`、`X-DNS-Prefetch-Control: off`、`Cross-Origin-Opener-Policy: same-origin`
  与限制摄像头/麦克风/定位的 `Permissions-Policy`，并对 `/api/*` 附加
  `Cross-Origin-Resource-Policy: same-origin`。`/blog/images/` 返回的 SVG 额外带
  `sandbox` 与 `default-src 'none'` 的 CSP；其他图片类型不受影响。HSTS 由终止 TLS 的
  Nginx 或入口网关设置，不在 Next.js 应用内设置（避免开发或内网 HTTP 访问被锁定）。
- 控制台 BFF 对所有通配代理路由（`/api/admin/*`、`/api/credentials/*`、`/api/background-tasks/*`）强制校验路径段，
  拒绝 `.`/`..`/百分比编码点段、斜杠/反斜杠、控制字符与超深路径穿越；登录/会话与流式响应（`/api/login`、
  `/api/session`、`/api/rpc`、`/api/terminal/stream`、`/api/agent-sessions`）统一携带 `Cache-Control: no-store`
  与 `X-Content-Type-Options: nosniff`，流式读端点同时拒绝跨站 `Sec-Fetch-Site` 与外源 `Origin` 请求，
  `/api/rpc` 对并发活动连接施加有界上限。
- 模型密钥在凭证管理中录入、验证并启用。配置中心记录模型配置与凭证引用，打开时会清除旧浏览器配置里的 API 密钥字段。
- **L2+ 能力插件工作台与机器部署打标**：当内置或自定义 L2+ 插件声明 `capabilities.catalog_inputs` 包含 `dns_zones` / `mail_domains` 时，`<SkillPluginHost>` 自动在工作台内嵌「DNS Zone / 邮件域资产目录」管理器（支持就地登记、编辑、移除并关联目标 Agent，零侧栏膨胀、零敏感字段），保存后自动注入下次巡检环境变量；机器资产只在单台目标的巡检结果页内嵌 `<MachineTagSyncCard>`，由管理员确认后经受审计乐观锁接口合并写入标签，不提供跨机器批量挖掘和批量写入入口。
- 「监控中心」由职责清晰的三项独立入口组成：「业务态势」（全局态势与四层影响拓扑）、「机器资源」（整合跨 Agent 机器总览与单机细粒度时序、阈值告警规则及单机立即巡检）与「Agent 连接与用量」（隧道状态、节点详情抽屉、并发水位、调用与大模型 Token 消耗）；定时任务、执行记录、`/api/monitor/metrics` 能力包「巡检趋势」与一次性后台执行统一收口在「运维工作台 → 自动化」。

## Console layout and shared controls

[`DESIGN.md`](../../DESIGN.md) defines console spacing, semantic tokens and control states.
Console views fill the available width with a 16px gutter; only public pages, dialogs
and document previews use bounded reading widths. Desktop and mobile share the same
components. Use `components/ui.tsx` for buttons, inputs, selects, textareas, segmented
controls and page tabs; keep business behavior and permission checks in the host panel.

The console uses the published `@agent-cloud/agent-ui@0.4.0` package without a
local pnpm patch. Tool activity remains in the conversation list, and 0.3 keeps
execution evidence in the "Execution trace" drawer whose trigger counts interactions
and runs, so tool rows are not rendered a second time inline. Titles that repeat the
workspace path or translated tool label are omitted by the SDK. Dark editor surfaces
come from `app/globals.css`. Internal session metadata files written by the Agent
(`target.json` and `.target-*.tmp`) are excluded from work-mode deliverables, and
empty sessions do not load or open the deliverables pane before a conversation starts.

## Agent 概览中的资源清单

选择具体目标后，在「目标运维 → Agent 概览」（「运行概览」摘要卡或「资源清单」全量页签，兼容旧书签 `?view=console&tab=assets`）查看 Gateway 清单版本、Agent 已应用版本和最后观测时间。最后观测时间来自 `last_observed_at`。卡片按以下顺序显示同步状态。

| 显示 | 判断 | 操作员可以做什么 |
| :--- | :--- | :--- |
| Agent 离线 | `online=false` | 查看登记信息；上次握手支持同步时还可查看历史观测。旧 Agent 离线后仍只显示登记事实。重连后再刷新 |
| Agent 不支持同步 | 在线且 `supported=false` | 查看已登记的条目，卡片提示升级并隐藏已应用版本 |
| 等待首次观测 | 握手已记录 `supported=true`，本连接还没有 `last_observed_at` | 此时已应用版本为零，即使列表里有历史条目，也要等首次观测，或点「重新同步」 |
| 等待同步 | 已有观测，但尚无清单或 `applied_revision < manifest.revision` | 查看两端版本，等待确认或点「重新同步」 |
| 已同步 | 在线、支持且已应用版本追上清单 | 对照最后观测时间查看资源和差异 |

每行显示资源名称、类型、来源和核验状态。五态为「已核验」「已发现未登记」「已登记未核验」「失联」「冲突」。后两项用红色标记并显示原因，可核对资源身份和最近的完整观测。清单超出 256 KiB 预算时，卡片用 `manifest.counts` 显示总数、已显示条数及各类总数。每类最多保留前 50 条。

在线且支持同步时可点「重新同步」。「已发现未登记」行的 `can_register=true` 时，点「登记为资产」即明确确认该条目。Gateway 校验管理员导入权限和当前观测，只接收集群来源，以及已确认集群下的命名空间。发现的站点、数据库须到资产目录补齐字段登记。业务部署或机器分配出现在清单中只表示已关联，不能据此认定已核验。登记失败时卡片显示服务端错误。首次读取显示加载状态，空结果显示「此目标暂无资源记录」，读失败可重试，403 显示权限提示。字段和状态定义见 [API 对接指南](DOOPS_API_GUIDE.md#目标资源清单)。

## 本机自建链路验收（Gateway + Agent + Console）

1. 从待验源码构建。工作目录为 `backend/gateway` 时执行 `env -u GOROOT go build -o /tmp/webui-gw .`，工作目录为 `backend/agent` 时执行 `env -u GOROOT go build -o /tmp/webui-agent ./cmd/agent`。
2. 建立独立的测试目录 `/tmp/webui`，为本次 Gateway 设置 `DOOPS_GATEWAY_SECRET_KEY`，启动 `/tmp/webui-gw serve -port 42322 -db /tmp/webui/gw.db -monitor-tick 0`。在同一测试库中为 `local/local-1` 签发 enrollment token，创建测试用户并授权。登记场景另外需要管理员账号。账号、grant 和 enrollment 命令见 [Gateway 隧道指南](DOOPS_GATEWAY_TUNNEL.md)。
3. 在 Agent 进程环境设置该目标的 `DOOPS_AGENT_ENROLL_TOKEN`，使用可写的 `DOOPS_WORKSPACE_ROOT`，启动 `/tmp/webui-agent -port 42323 -listen 127.0.0.1 -gateway-url ws://127.0.0.1:42322 -cluster local -instance local-1`。
4. 在仓库根目录运行 `pnpm dev --port 3014`，打开 `http://localhost:3014` 并登录 `http://127.0.0.1:42322`。在资源清单卡触发刷新，将画面、网络响应中的两端版本与 Agent 的 `current.json` 对照。断开测试 Agent 可核对离线显示；旧版本协商、K8s 身份及登记权限须用相应版本、目标及账号分别核对。

本地调试若停在「正在恢复登录会话...」，检查 `/_next/webpack-hmr` 请求。历史验收环境从 `127.0.0.1:3014` 访问时遇到 Next dev 跨源拒绝，改用 `localhost:3014` 可继续。
