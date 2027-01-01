# Doops API 对接指南

本文档面向需要通过 API 调用 Doops 的平台、CI 系统和内部工具。推荐的公共入口是 Doops Gateway 的 HTTP / WebSocket 服务；目标集群内的 doops-agent 主动连接 Gateway，不要求调用方能直连内网节点。

## 资产登记

资产保存在 Gateway 唯一的控制面存储引擎 MongoDB 副本集（11 个规范聚合集合）中。Gateway 启动时会自动以幂等方式初始化全部集合与索引（包含资产登记、监控、自动化、业务资产目录与目标资源同步集合），开箱即用，不需要部署前手工执行 SQL 迁移。若启用机器登录凭据保存/回读，Gateway 需配置并持续保管原有 `DOOPS_GATEWAY_SECRET_KEY`，接入页面和 Gateway 间使用受保护的连接；本机测试可使用回环地址。设备/磁盘 I/O 采集见 [设备指标说明](ASSET_MONITOR_DEVICES.md#磁盘-io)。

`GET /v1/assets/machines?tag=prod&tag=gateway` 返回同时匹配全部标签、当前账号有权查看的机器（包含 `created_at` 录入时间）。管理员可在 create/update 的 `machine.tags` 传字符串数组；不传保留旧值，`[]` 清除，更新必须携带 `expected_revision`。每台限 20 个标签，每项最多 32 个字符，可用中英文、数字、点、横线及下划线，自动去首尾空白、转小写和去重。CSV 重新导入不覆盖标签。`machine.created_at` 与 CSV 可选列 `created_at` 支持 `YYYY-MM-DD` 或 RFC3339 时间戳并归一化为 UTC RFC3339（非法值返回 `400 invalid_created_at`）；新建省略时默认写入当前 UTC 时间，更新省略或不含 `created_at` 列的 CSV 重复导入保留既有录入时间。

若数据库文件损坏或资产表在运行期被人为删除，台账接口仍会 fail-closed 返回 `503`（例如 `machine_inventory_unavailable`）；变更前建议做好数据库备份，回滚时需评估备份时点之后的资产写入。

`GET /v1/assets/catalog?kind=database|image|repository` 返回当前可见的 `records`。历史 `kind=website` 目录已彻底收敛至 `systems.websites[]`，请求 `kind=website` 返回 `400 catalog_website_retired`（启动迁移 `migrate-catalog-websites` 幂等迁移历史 `website` 目录记录至对应或新建业务系统并清理旧目录行）。POST 的 `op=create/update/delete` 分别创建、修改、移除台账元数据，更新及移除需传 `id` 与 `revision`。`details` 按类型分别为 `engine,host,port,database`、`registry,repository,version`、`provider,url,default_branch,credential_ref`，动态插件目录字段通过 `attributes` 返回。目录字段仅允许受声明 Schema 或属性键规则约束的非敏感 JSON 值，拒绝内联凭据、敏感字段名、过深嵌套和超大载荷，不接收认证材料。历史平面 `details` JSON 仍可读取，动态字符串属性为兼容旧客户端会同时出现在 `details` 和 `attributes`。未绑定目标只对创建者可见，绑定后按目标授权共享；同一范围内不可重复登记相同资源标识。

`GET /v1/assets/cluster-profiles` 返回可见集群基本资料；`POST /v1/assets/cluster-profiles`（`create/update/delete/unlink`）与 `POST /v1/assets/clusters`（`import/attach`）均要求平台管理员（`is_admin`），非管理员返回 `403 inventory_forbidden`。待接入资料确认关联仍执行现场验证；删除已纳管的资料须先解除来源关联。

其他台账的 `GET` 请求按登录身份返回可见记录。平台管理员维护平台台账。普通用户的机器、集群和 Node 关系按目标授权过滤，关系两端都可见才会展示。去掉目标授权后，后续查询立即采用新的可见范围。写入沿用 Gateway 身份和审计。

| 接口 | 请求和回执 |
| --- | --- |
| `GET /v1/search` | 按当前登录用户全局授权范围执行跨资产只读全文检索（`q` 多关键词、`kinds=credential,machine,website,system,cluster,repository,database,image,knowledge`、`cluster`、`instance`、`limit` 默认 20 上限 100）。管理员可见全平台资产及平台与本人个人凭据；普通用户仅可见已获 `target grant` 授权目标关联的资产、本人个人凭据及绑定至授权目标的活跃凭据（且抹除 `owner_id`/`created_by` 管理字段，机器反查仅限本人可见机器）。绝不返回任何凭据 payload 明文；同时供 Agent 会话内的 `mcp_doops_inventory_search` 经反向通道与会话级临时令牌复验调用身份后使用。 |
| `GET /v1/assets/workspace` | `view=directory` 的 `targets` 数组列出当前用户获授权、未归档的 Agent，包含 `cluster`、`instance` 和已上报的 `mode`、`kubernetes_available`；离线仍可查上次报告的身份。按 `cluster,instance` 查询工作区，返回台账直接关联及平台分配的资产元数据。管理员可用 `view=targets` 选择目标，再以 `view=manage` 和具体目标核对全台账分配状态。 |
| `POST /v1/assets/workspace` | 平台管理员提交具体 `cluster,instance,kind,asset_id,assigned`。类型为 `machine`、`cluster` 或 `system`。逐资产分配和撤销与成功审计在同一事务提交。凭据使用仍由目标已有绑定决定。 |
| `GET /v1/assets/machines` | `machines` 数组包含资产编号、规格、宿主、目标和版本。管理员用 `?batch_id=…` 查最近一次 CSV 确认的回执，以 `attempt_id` 指定历史回执。 |
| `POST /v1/assets/machines` | `action=create/update` 提交 `machine`，编辑还需 `expected_revision`。版本冲突返回 409。`action=preview` 提交 `csv` 字符串并取得 `preview_token`。`action=import` 提交相同内容和该标识。若确认时行的导入结果已变化，返回 409，重新预览后再确认。`scope` 省略时为 `machine_metadata`（仅机器资产元数据，本批保存的机器凭据恒为 0）；旧版 `scope=machine_and_credentials` 私有口令写入已退役并返回 `400 machine_login_import_retired`（历史已导入批次回执仍支持按 `batch_id` 只读查询），新 SSH 登录凭据统一通过凭据中心 `opaque` 凭据配合 `action=bind_credential` / `unbind_credential` / `verify_ssh` 管理（见 [凭据资源说明](CREDENTIAL_RESOURCES.md)）。 |
| `GET /v1/assets/clusters` | `clusters` 按可见来源返回集群编号、来源目标及 `namespaces`。同一资产编号可以有多个已验证来源，每个来源维护自己的观测范围。 |
| `POST /v1/assets/clusters` | `action=discover/import`，指定 `cluster`、`instance`。保存时须提供 `asset_id`、`name`。提供 `namespace` 将在该空间验证 `list pods`，省略时读取 Namespace 列表。保存由管理员执行。 |
| `GET/POST /v1/assets/node-links` | 读取可见 Node 与机器的手工映射；管理员提交 `action=bind/unbind` 和 `asset_id`、`cluster`、`instance`、`node_name`、`machine_id`。解绑只解除台账关系。 |
| `GET /v1/assets/dashboard` | 一个读取快照返回 `machines`、`systems`、`websites`（在役系统名下网站入口总数）、`clusters` 和 `unassigned`。每个集群按 `asset_id` 合并可见来源，分别去重命名空间、关联机器与在役系统。 |
| `GET/POST /v1/assets/systems` | 获取 `systems` 及其可见 `deployments` 与 `websites`（普通用户按目标授权过滤部署与关联网站）。管理员以 `action=create/update/delete` 管理业务系统，更新与删除另传 `expected_revision`；部署关系标明来源目标、命名空间、应用和可选数据库，网站入口标明名称、环境、协议、域名、路径和可选绑定目标。 |
| `GET/POST /v1/assets/topology` | GET 返回可见节点、关系及来源证据，`cluster_id` 限定到台账中的稳定集群编号。POST `collect` 在已纳管命名空间读取工作负载及 Pod 的运行关系。管理员用 `bind/unbind` 维护已登记应用与工作负载 UID 的关联，写入时核对来源与快照版本。 |
| `GET/POST /v1/assets/coverage` | `baseline_id=live` 预览当前台账，省略时读取最近冻结版本。`kind=machines/systems/all`、`status=covered/gap/all` 可筛选明细，`format=csv` 下载。`summary=1` 单独使用时仅返回看板摘要。管理员提交 `action=freeze` 与唯一 `baseline_id` 冻结，或以 `set_machine_active`、`machine_id`、`active`、`expected_revision` 调整机器服役状态。旧版本仍按读取者当前授权筛选。 |
| `GET/POST /v1/assets/monitor` | 按来源 `cluster`、`instance` 读取对象或时间序列，支持 `cluster_id`、`namespace`、`type`、`asset_id`、`metric`、`origin`、`range` 等筛选，网卡、挂载点和 GPU 可用 `metric` 与 `device_id` 精确查询。外部指标 `ingest`、阈值规则保存 `rule` 与规则删除 `delete_rule`（删除规则同步将未恢复告警收口为 `reconfigured`）需要平台管理员；历史原生 `action=collect` 已退役并返回 `400 native_collect_removed`，在线目标采集统一走 `POST /v1/monitor/runs`（Skill-First 定时与手动巡检的物理量产物会自动桥接写入该时序并参与阈值判定）。见 [宿主采样、中心提交与页面验收](ASSET_MONITOR_DEVICES.md)。 |
| `GET/POST /v1/monitor/schedules` | 读取、创建、更新、启停和删除 Skill-First 巡检计划。计划可按在线目标、指定目标或标签选择范围，绑定一个或多个 Skill，并配置输入参数、阈值、提示词或脚本命令。 |
| `GET/POST /v1/monitor/runs` | 手动触发 Skill-First 巡检并查询运行历史。仓库版本任务传 `inputs.REPOSITORY_VERSION={"repository_id":"目录ID","branch":"release/qa"}`。使用 `status=running`、`cluster` 和 `instance` 且不指定计划时，`active_version_ids` 列出该目标在当前 Gateway 进程中正在处理的手动版本任务 ID。读取 `GET /v1/monitor/runs/{run_id}` 会复核目标和仓库授权，返回 `target`、`repository_branch`、`repository_version` 和运行信息。仅在运行中提供这些交接字段。按任务下载时使用 `?version=…&branch=…` 核对绑定。 |
| `GET /v1/monitor/runs/branches` | 参数为 `cluster`、`instance`、`repository_id`。返回已授权仓库的 `branches` 和 `default_branch`。无提交时返回空列表。 |
| `GET /v1/monitor/runs/reports` | 使用相同的目标与仓库查询参数，返回已交付的报告索引，不读取实时 Git 数据。 |
| `GET /v1/monitor/metrics` | 查询 Skill 产出的结构化指标时序，支持 Skill、目标和时间范围筛选。 |
| `GET /v1/plugins` | 任意已登录用户可读，返回当前场景包、8 个内置 L1 功能插件与可见 L2 声明式 Skill 插件（系统 L2 及调用者本人拥有的自定义 L2，附 `manifest` JSON 投影与 `manifest_error`）的生效状态与 Skill/MCP 依赖就绪度（`ready`/`disabled`/`missing`），支持 `ETag` 与 `If-None-Match` 返回 `304`。非管理员的 `stale_overrides` 恒为空。详见 [插件架构规范](design/PLUGIN_ARCHITECTURE_SPEC.md)。 |
| `POST /v1/admin/plugins` | 仅平台管理员可写（挂 `auditAdminMutation`，审计落在 `action=admin`、`session=admin-plugins`）。严格 JSON 解码，必须携带 `expected_revision`（并发冲突返回 `409 plugin_revision_conflict` 及 `current_revision`），支持 `apply_scenario`、`set_plugin`（支持 L1 `doops.*` 与系统 L2 `skill.<slug>`，拒绝 Core ID 与自定义 Skill）、`clear_override`、`reset` 与 `dry_run: true` 预览差异（含受影响但继续运行的定时计划提示）。只控制控制台 UI 装配，不改写 Skill、MCP 或定时计划，也不阻断 CLI。 |
| `GET /v1/monitor/metrics/latest` | 任意已登录用户可读：支持精确按对查询 `pairs=<skill>:<key>,...`（单批上限 64 对）及兼容参数 `skills`（上限 24 个）+ `keys`（上限 96 个），按对独立有限扫描消除跨 Skill 饥饿，按调用者已授权目标聚合每台目标最新采样点（返回 `items[]` 与 `batch` 元数据），支撑首页无硬上限截断的可插拔 `<HomePluginWidgetGrid>` 分批并发刷新。 |
| `POST /v1/monitor/runs` & `/v1/monitor/schedules`（L2 `inputs`） | 新增可选 `inputs` 字段，仅允许单 Skill 执行（多 Skill 返回 `400 inputs_require_single_skill`），对照 `plugin.yaml` 强校验 `number`/`boolean`/`select`/`credential_ref`（拒绝未声明键与越界值；`credential_ref` 失败关闭校验活跃状态、已发布版本与逐目标授权，只注入凭据名绝不传递明文），经 `DOOPS_INPUT_<KEY>` 注入脚本或 `<<DOOPS_INPUTS>>` 注入 AI 提示词。 |

无 Agent 的机器可作为未接入资产登记。新集群通过已有授权 Agent 接入，配置见 [安装指南](CLUSTER_INSTALL_GUIDE.md)。控制台的操作步骤见 [资产登记](DOOPS_WEBUI.md#资产登记)。

集群看板使用 `cluster_id` 请求覆盖率，分母来自该集群的盘点底册。平台与集群概览通过统一监控接口读取未恢复异常及采集中断，并通过 `GET /v1/monitor/overview` 返回最近运行和资源趋势。

Skill-First 巡检的调度、执行、产物和指标查询统一通过 `/v1/monitor/*` 接口完成。

## DoApp 接入

按 [Gateway 配对配置](CONFIGURATION.md#doapp-私网接入) 启用后，登录用户通过 `GET /v1/plugins/doapp?cluster=dev&instance=local` 查询当前目标对应的 `enabled` 及 `origins[]`。每次调用都会重新校验用户目标授权和业务台账归属。未配置返回 `enabled=false` 及空数组，无权操作目标返回 403。

`POST /v1/plugins/doapp` 接收单个不超过 8 KiB 的 JSON 对象，公共字段为 `cluster`、`instance`、`originId`、`action`。服务端根据配对选择地址、目标和业务系统，拒绝未知字段。

| action | 附加字段 | 结果 |
| --- | --- | --- |
| `status` | 无 | 源站状态及关联站点回执。多网关可附带 `gatewaysApplied` 与 `gatewaysTotal`，已同步数小于总数时仍待同步。仅上游明确返回 `404 origin_not_found` 时显示 `unregistered`、版本 0 |
| `requests` | 无 | 同一目标与业务系统的 `requests[]` |
| `claim`、`reject` | `requestId` | 领取或拒绝后返回该条申请。领取后运维人员使用已授权的执行通道实施变更 |
| `deliver` | 人工复核声明 `reviewed=true`、递增 `revision`、`source`、`evidenceRef`，可附带 `version`、`rollbackVersion`、`requestId` | 登记候选并回读状态。关联申请须使用已领取的申请编号和一致的制品、回滚版本。静态站也要求两项版本 |
| `withdraw` | 新递增 `revision` | 撤回候选并返回受影响站点。在用站点的停用和撤权由 DoApp 管理人员执行 |

`source` 填 `type`、`scheme`（http 或 https）、整数 `port`。类型 `kubernetes` 还要填 `namespace`、`service` 和 `uid`。类型 `host` 或 `static` 还要填 `host`，可选 `hostHeader`、`entryPath`。运维人员须核实目标、制品、执行记录和回滚版本，提交人工复核声明后才可交付。十进制字符串 `evidenceRef` 指向本人在同一目标最近 15 分钟内的成功 exec 审计事件。Gateway 校验事件归属、时间和执行状态，候选有效期从该事件结束时起算。最终业务验收在 DoApp 完成。

私网请求使用独立双向 TLS，以审计事件编号作为 `X-Request-ID`。请求超时、跳转、异常响应或回执不匹配时返回 `doapp_outcome_unknown`。先查询站点或申请的当前状态，勿重复提交。审计不可用返回 503。审计写入失败、成员被撤权或相关台账移除时，交付不会自动改走其他路径。

## 受管凭据配置

运行时引用凭据只要求该 target 的 grant，不要求额外凭据权限或逐用户绑定。
目标视图也继承操作权限；返回无 payload 的目标绑定元数据。创建、轮换、吊销仍检查 owner/admin。
`skill=dosql` 请求直接用服务器保存的 database 绑定解析 namespace/version，不运行 scope 规划 prompt。
DoSql 的自动绑定、`sql_credential` 选择和字段组合以
[DoSql 参数契约](#dosql-参数契约) 为准。
缺少版本、目标绑定、格式不合法或目标离线分别返回真实错误类别，不合并为 `credential_invalid`。

CLI `credential configure` 顺序调用既有的 managed list/create、payload/import-secret、
grants、verify 和 promote；不增加另一套凭据资源或提升权限的 API。
新增 `POST /v1/credentials/<id>/import-secret` 接受 metadata-only JSON：

```json
{
  "session_id": "credential-setup",
  "cluster": "exact-cluster",
  "instance": "exact-instance",
  "namespace": "apps",
  "secret_name": "database",
  "keys": ["DB_PASSWORD"],
  "key_map": {"DB_PASSWORD": "SPRING_DATASOURCE_PASSWORD"},
  "connection_uri": "postgresql://app@database:5432/app",
  "password_key": "DB_PASSWORD"
}
```

`key_map` 可将 source Secret key 映射为运行时 key；每个 source 必须出现在 `keys` 中，
runtime key 不能重复。未映射的 key 原样保留。`connection_uri` 和 `password_key` 一起使用或一起省略。URI 不得含密码、query 或 fragment，
必须是含用户名、host、数据库路径的 postgres/postgresql/mongodb URI；组合时只允许选中密码 key。
该 endpoint 要求对应 target 的 grant 和可管理的 active opaque resource，沿用凭据资源锁、
加密主密钥和审计。它只在当前精确 target 内读取指定 Opaque Secret，不修改源 Secret。
Agent 通过内部 `doops_credential_import` 控制通道返回选中 payload，Gateway 加密为 staged
version 后只向 HTTP 返回版本元数据。公开 RPC 禁止调用该工具，流式通知不会进入导入结果。
错误只返回稳定类别；无权限、无加密主密钥或审计不可用时不读取 Secret。内部调用失败的类别与状态见
`CREDENTIAL_RESOURCES.md` 的 `--from-secret` 边界。
导入本身不建立 grant 或激活；configure 继续走既有 grant/verify/promote。

## 架构

```text
调用方 / CI / 平台
  -> doops-gateway
     -> 目标 cluster/instance 内的 doops-agent
        -> shell / kubectl / buildkit / doagent AI
```

Gateway 负责鉴权、授权、目标路由、按 target/session 作用域的并发隔离（target 级独占只用于 Agent 自升级）、审计记录、WebSocket JSON-RPC 转发和 Git HTTP 反向隧道。

## Agent 编排控制面

平台管理员可以通过下列接口维护受控 Agent 实例的期望状态和用户分配：

```text
GET  /v1/admin/agent-skill-catalog
GET  /v1/admin/agent-instances
POST /v1/admin/agent-instances
GET  /v1/admin/agent-instances/{id}
GET  /v1/admin/agent-instances/{id}/assignments
POST /v1/admin/agent-instances/{id}/assignments
DELETE /v1/admin/agent-instances/{id}/assignments?user_id=<id>
POST /v1/admin/agent-instances/{id}/delete
```

创建请求必须使用受控的 `doops-agents` namespace、完整镜像 digest、已注册 Skill
profile 和 `serviceAccount` kubeconfig 来源。请求体启用严格字段校验，不接受 enrollment
token、Secret、kubeconfig 或 registry auth。`request_id` 对相同请求幂等，对同一请求标识的
不同内容返回 `409`。Agent 只有进入 `ready` 状态后才能分配给用户。分配与精确
`cluster + instance` target grant 在同一事务中提交，回收只删除编排模块创建的 grant。

这些接口只记录编排期望状态，不让 Gateway 进程直接创建 Kubernetes Pod。Provisioner 必须
通过受审计的 Agent-side Helm/Deployment Job 落地资源，并在回写 `ready` 前核对 Pod Ready、
Gateway 重连、enrollment、镜像 digest、`release_commit` 和 Skill 挂载结果。

## 基础地址和鉴权

生产环境建议使用 HTTPS / WSS：

```text
https://gateway.example.com
wss://gateway.example.com
```

生产 Gateway 使用 HTTPS / WSS。CLI 默认仅允许 loopback HTTP / WS；受控内网测试须显式
设置 `DOOPS_ALLOW_INSECURE_GATEWAY=1`，该选项不应作为生产 TLS 故障的绕过方式。

所有用户侧请求都必须使用 Gateway user token 鉴权：

```http
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
```

Gateway 凭证校验失败返回 HTTP `401`，响应体包含稳定错误分类，避免与目标业务服务
或受管凭据的认证失败混淆：

```json
{
  "error": "unauthorized",
  "code": "gateway_auth_expired",
  "auth_domain": "gateway",
  "message": "Gateway user token has expired",
  "next_action": "Run doops login --gateway <gateway-url> for this Gateway; do not replace the Gateway token with a managed credential or business API key"
}
```

凭证无效返回 HTTP `401` 和 Bearer challenge，`code` 区分原因；鉴权存储不可用返回 HTTP `503`，
不提示凭证无效，也不发出重新认证 challenge：

- `gateway_auth_missing`：没有 Bearer token。
- `gateway_auth_invalid`：格式、token ID、hash 或归属校验失败。
- `gateway_auth_expired`：token 已过期。
- `gateway_auth_revoked`：token 已撤销。
- `gateway_auth_user_disabled`（401）：token 所属用户已停用，需要管理员启用账号。
- `gateway_auth_invalid_expiry`（401）：token 的到期字段损坏，需要管理员修复并重新签发。
- `gateway_auth_unavailable`（503）：Gateway 鉴权存储不可用，不能据此判断 token 状态。

Gateway 签发的用户 token 格式为
`dgw_user_<8 位十六进制前缀>_tok_<24 位十六进制 ID>_<64 位十六进制密钥>`。
没有可解析 token ID 的输入直接返回 `gateway_auth_invalid`，不扫描历史 token 或逐条尝试 bcrypt；
有 ID 的凭证只读取对应记录，hash 匹配后再判断撤销、过期和用户停用状态。

这些错误只描述 Gateway user token，不表示受管凭据 `credential_invalid`。如果响应只有裸
`401 Unauthorized`，调用方必须将认证域视为未确定，不得直接把错误归因于受管凭据。

`/v1/agent/connect` 默认对尚未确认过 enrollment 的 target 开放免 token 注册（该连接在
`/v1/targets` 中 `enrolled=false`，默认开放模式下可正常下发和使用受管凭据）。
携带 `Authorization: Bearer <enrollment token>` 时始终严格校验：token 无效、已撤销或属于另一个 target
均返回 `401`、`code=agent_enrollment_auth_failed` 和 `auth_domain=agent_enrollment`，不会回退为开放注册。
当该 target 已确认过 enrollment token，或 Gateway 启用了 `-require-agent-enrollment` /
`DOOPS_REQUIRE_AGENT_ENROLLMENT=1` 时，不带 token 同样返回 `401 agent_enrollment_auth_failed`。
enrollment 存储不可用时返回 `503`。已在线的 Agent 不会因为签发 enrollment 或升级而断开。
`/v1/edge/connect` 使用另一份 enrollment token。失败时返回
`code=edge_enrollment_auth_failed` 和 `auth_domain=edge_enrollment`。
两处都不能使用 Gateway user token 或受管凭据替代。

`X-Doops-Key` 不属于当前协议，Gateway 不接受该字段。

## 健康检查

```http
GET /health
```

响应：

```text
ok
```

## 用户登录换取 Token

密码登录是可选能力，返回可续期的 user token。长期自动化任务应使用 Gateway 管理员签发的长期 user token。
默认登录 token 的滑动有效期为 30 天：只要仍在使用，过期时间会延长为当前时间加 30 天，但距签发时间最长不超过 90 天。可用 `-login-token-ttl` 和 `-login-token-max-lifetime` 调整。管理员签发的 token（含不设过期时间的服务 token）不会自动续期。
每次成功登录都会创建新的 token ID；同一用户未过期的密码登录 token 超过 10 个时，最早的旧 token 会被撤销。客户端应根据 `token_id`、`issued_at` 和 `expires_at` 记录替换关系。
登录不删除过期 token 的记录；旧凭证继续返回明确的过期原因，便于审计和轮换核对。

```http
POST /v1/auth/login
Content-Type: application/json

{
  "username": "alice",
  "password": "secret",
  "name": "ci deploy token"
}
```

响应：

```json
{
  "token": "dgw_user_xxx",
  "token_id": "tok_xxx",
  "token_type": "user",
  "username": "alice",
  "name": "ci deploy token",
  "issued_at": "2026-11-08T08:39:00Z",
  "expires_at": "2026-11-09T08:39:00Z"
}
```

常见错误：

- `401 Unauthorized`：用户名或密码错误（含账号已停用；HTTP 响应统一返回 `gateway_login_invalid_credentials` 避免枚举账号）。
- `429 Too Many Requests` / `gateway_login_rate_limited` 表示触发登录失败限流。默认每个 Gateway 进程在 5 分钟内允许同一来源 IP 与账号组合失败 5 次，同一来源 IP 合计失败 25 次。任一条件达到上限后，下一次请求会收到 `429`。Gateway 和 Web 登录接口通过 `Retry-After` 返回两个条件都解除所需的剩余秒数，向上取整。
- `503 Service Unavailable` / `gateway_auth_unavailable` 或 `audit_unavailable`：无法读取账号认证数据或无法落盘登录成功审计（登录成功遵循 fail-closed，审计写入失败会自动吊销刚签发的 token）。
- `400 Bad Request`：请求体不是合法 JSON。

登录审计与客户端 IP 溯源：

- `POST /v1/auth/login` 会将每次登录结果写入审计（MongoDB 控制面与 `DOOPS_AUDIT_STORAGE=file`）：成功记 `action=auth:login`（`status=success`，含 `user_id`、`username`、`token_id`、`token_name`、`client_ip`、`user_agent`），认证失败或账号停用记 `action=auth:login_failed`（错误码区分 `gateway_login_invalid_credentials`、`gateway_login_user_disabled`、`gateway_auth_unavailable`），触发限流记 `action=auth:login_rate_limited`（`status=blocked`）。**审计记录绝不写入密码或 Token 明文。**
- Gateway 统一提取真实 `client_ip`：当请求携带通过 `DOOPS_CONSOLE_FORWARD_SECRET` 验签的 `X-DoOps-Client-IP` / `X-DoOps-Client-IP-Signature` 时采用控制台转发的浏览器 IP；否则仅当直连对端为 loopback 或私网反代时才信任 `X-Real-IP` / 最右侧 `X-Forwarded-For`，公网直连来源一律防伪造直接取 `RemoteAddr`。`user_agent` 会剥离控制字符并截断至 256 字节。

## 当前身份与 Token 元数据

```http
GET /v1/auth/me
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
```

这是 CLI token 导入、控制台 token 登录和会话恢复的统一校验入口。任何已认证用户都可调用，
不要求管理员身份或 target grant。它只返回请求中该 token 的身份与元数据；query 参数不能选择
其他用户或 token，也不会返回 token 明文。

```json
{
  "token_id": "tok_xxx",
  "user_id": "usr_xxx",
  "username": "alice",
  "is_admin": false,
  "name": "ci deploy token",
  "issued_at": "2026-11-08T08:39:00Z",
  "expires_at": "2026-11-09T08:39:00Z"
}
```

响应为 `Cache-Control: no-store`。永不过期 token 省略 `expires_at`；返回的身份、角色和
到期时间以数据库当前记录为准，客户端不得靠用户输入的用户名或管理员接口探测推断。

## 主动登出并吊销登录会话 Token

```http
POST /v1/auth/logout
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
```

用于 Web 控制台退出登录时作废当前浏览器会话令牌：

- 仅当当前 Bearer Token 是由 `POST /v1/auth/login`（账号密码登录）签发时，Gateway 会立即在存储中吊销该 Token（返回 `{"ok": true, "revoked": true, "token_id": "..."}`），后续持有该 Token 的请求将收到 `401 gateway_auth_revoked`。
- 若当前 Bearer Token 是管理员签发的长期 API / PAT 令牌，本接口保持该令牌有效（返回 `{"ok": true, "revoked": false, "token_id": "..."}`），仅由调用方清理本地浏览器会话，避免误伤 CLI 或 CI/CD 集成。
- 每次调用写入 `action=auth:logout` 审计记录，响应头带 `Cache-Control: no-store`。
认证失败保留上面的具体 401 类别，存储不可用为 503；非 GET 请求返回 405。
管理端 token list 如果遇到损坏的 expiry，会明确报错，不把它当成永不过期。

## 用户自助账户管理

以下接口只作用于 `Authorization` 头中当前 token 对应的用户。普通用户和平台管理员都可以
调用自己的账户接口，不需要 `admin` 权限或 target grant；请求体中不得指定其他用户 ID。
密码只允许出现在 HTTPS JSON request body，不得写入 URL、argv、日志或审计正文。

修改自己的密码：

```http
POST /v1/account/password
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
Content-Type: application/json

{"current_password":"<CURRENT_PASSWORD_FROM_SECURE_INPUT>","new_password":"<NEW_PASSWORD_FROM_SECURE_INPUT>"}
```

新密码必须至少包含 12 个 Unicode 字符，并同时包含小写字母、大写字母、数字和符号；
不能与当前密码相同。成功返回 `200 {"updated":true}`，Gateway 随即撤销该用户的全部
token（包括发起请求的 token）。控制台收到成功响应后清除本地会话并回到登录页；调用方
不能继续使用旧 token。当前密码错误或 token 认证失败时返回 `401`；请求字段缺失或密码策略
不满足时返回 `400`。

停用自己的账号：

```http
POST /v1/account/disable
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
Content-Type: application/json

{}
```

成功返回 `200 {"disabled":true}`，账号立即停用并撤销该用户的全部 token，因此当前会话
也会回到登录页。停用后的账号不能登录或调用任何 Gateway 接口；重新启用只能由平台管理员
通过管理员用户接口完成。停用最后一位活跃平台管理员返回 `409 Conflict`，不会改变账号状态。

永久删除自己的账号：

```http
DELETE /v1/account
Authorization: Bearer <DOOPS_GATEWAY_USER_TOKEN>
Content-Type: application/json

{}
```

成功返回 `200 {"deleted":true}`，账号、令牌和目标授权按管理员删除接口的原子规则清理，
历史审计记录保留，且当前会话立即失效。若账号仍拥有未吊销托管凭据或凭据组、仍被凭据/
巡检计划或其他平台资源引用，或删除会移除最后一位活跃平台管理员，返回
`409 Conflict` 并保留账号；应先处理关联或改用停用。请求缺失或 JSON 无效返回 `400`，
未认证或 token 已失效返回 `401`。

自助接口不会提供“恢复删除”或“替他人操作”路径。平台管理员维护其他用户仍使用下面的
`/v1/admin/users*` 接口；管理员接口继续承担自停用、自删除和最后管理员保护。

## 管理员创建和维护用户

这些接口要求调用方持有 `admin` 权限。用户密码只允许出现在 HTTPS JSON request body，
不得写入 URL、argv、日志或文档。

列出或创建用户：

```http
GET /v1/admin/users
Authorization: Bearer <ADMIN_USER_TOKEN>
```

```http
POST /v1/admin/users
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"name":"alice","password":"<PASSWORD_FROM_SECURE_INPUT>","admin":false}
```

`POST /v1/admin/users` 只创建账号，不创建任何 target grant。交付账号前必须创建精确的
`cluster/instance` grant；grant 覆盖整个 target，没有 actions 维度。创建 grant 失败时
立即停用用户。

设置密码和启用/停用用户：

```http
POST /v1/admin/users/password
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"user_id":"usr_xxx","password":"<PASSWORD_FROM_SECURE_INPUT>"}
```

```http
POST /v1/admin/users/disable
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"user_id":"usr_xxx","disabled":true}
```

`POST /v1/admin/users/disable` 也支持以 `{"user":"alice","disabled":true}` 指定用户名（包含已停用账号的重新启用）。该接口只允许平台管理员使用；普通用户应使用上面的自助账户接口，不能借此启用或停用其他账号。停用后该用户已签发的登录 Token 与个人 API Key 立即返回 `401 gateway_auth_user_disabled`，密码登录返回 `401 gateway_login_invalid_credentials`。为防止管理员误锁死平台，停用当前调用方自身（`cannot disable current user`）或停用最后一位活跃平台管理员（`cannot disable the last active admin`）会返回 `409 Conflict`。

永久删除用户（提供 `POST` 与 `DELETE` 两种等效入口，均受 `auditAdminMutation` 审计保护）：

```http
POST /v1/admin/users/delete
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"user_id":"usr_xxx"}
```

```http
DELETE /v1/admin/users?id=usr_xxx
Authorization: Bearer <ADMIN_USER_TOKEN>
```

删除用户会在单事务内原子清理该用户的 `tokens`、`grants` 与 `users` 行，并**保留全部历史 `audit_events` 审计记录**；成功返回 `200`（`{"user_id":"usr_xxx","deleted":true}`）。`POST /v1/admin/users/delete` 同样支持通过 `"user"` 指定用户名。

状态码与 fail-closed 安全不变量：

- `401`：未认证或令牌失效
- `403`：非平台管理员
- `400`：缺少 `user_id` / `user` 或请求体无效
- `404`：用户不存在
- `409`：禁止删除当前登录管理员自身（`cannot delete current user`）、禁止删除最后一位活跃平台管理员（`cannot delete the last active admin`）、目标用户仍持有未吊销托管凭据或凭据组（`user owns active credentials`），或目标用户仍被凭据、巡检计划或其他平台资源引用（`user is referenced by existing credentials or platform resources`，需先处理关联或改用停用）

## 管理员维护 Target Grants

列出用户 grant 时，使用 `user_id` 查询参数：

```http
GET /v1/admin/grants?user_id=usr_xxx
Authorization: Bearer <ADMIN_USER_TOKEN>
```

旧的 `user` 查询参数不再兼容，使用时返回 `400 Bad Request`；它不会按用户名
或用户 ID 静默解释。

创建精确 grant：

```http
POST /v1/admin/grants
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{
  "user_id": "usr_xxx",
  "cluster": "prod-east",
  "instance": "node-01"
}
```

删除 grant：

```http
DELETE /v1/admin/grants?id=<grant-id>
Authorization: Bearer <ADMIN_USER_TOKEN>
```

grant 覆盖整个 target，没有 action 维度；`actions` 可省略，只接受 `["target:use"]`，其它值返回 `400`。
平台管理员是用户的 `is_admin` 标记，创建用户时用 `"admin": true` 设置。

## 出站 Webhook 通知

> 设计、数据模型和完整的事件字段见 [design/DOOPS_WEBHOOKS.md](design/DOOPS_WEBHOOKS.md)。本段只描述已经实现的 HTTP 契约。

Webhook 是 Gateway 主动向外部地址投递平台事件的通道，支持两种渠道类型（`provider`）：`generic`（标准 JSON + `X-DoOps-Signature` HMAC）与 `dingtalk`（钉钉自定义群机器人，Markdown 卡片 + `SEC...` URL Query 动态加签 + 响应 `errcode` 校验 + 单机器人 18 条/分钟防限流）。只有平台管理员可以创建、修改、删除、轮换 secret 和发起测试；普通用户返回 `403`。端点 URL、标准 secret 与钉钉加签密钥 `sign_secret` 均使用 Gateway 主密钥加密落库（AES-GCM + AAD），列表和详情只返回 `url_host`、`url_sha256` 与 `has_sign_secret`，绝不返回 path、query 或明文。

创建端点：

```http
POST /v1/admin/webhooks
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{
  "name": "prod-ops-dingtalk",
  "description": "核心生产变更与安全审计通知群",
  "provider": "dingtalk",
  "url": "https://oapi.dingtalk.com/robot/send?access_token=<DINGTALK_ACCESS_TOKEN>",
  "sign_secret": "<DINGTALK_SIGN_SECRET>",
  "event_types": [
    "execution.finished",
    "execution.outcome_unknown",
    "background_task.finished",
    "admin.mutation",
    "credential.changed",
    "auth.event",
    "monitor.alert.opened",
    "monitor.alert.resolved"
  ],
  "scenarios": ["k8s", "ai_ops", "database", "website", "host_shell", "credential", "platform_admin", "auth_security", "observability"],
  "mutation_only": true,
  "exclude_internal": true,
  "actor_usernames": [],
  "provider_options": {
    "keyword": "DoOps",
    "at_mobiles": ["13800138000"],
    "at_all_on_risk": false,
    "console_url": "https://doops.example.com"
  },
  "scope_cluster": "prod",
  "scope_instance": ""
}
```

`scope_cluster` 为空表示所有 target；给了 `scope_cluster` 但 `scope_instance` 为空表示该集群下所有实例。`provider` 省略时默认为 `generic`。响应 `201`，对于 `generic` 端点，`endpoint.secret` 只在这里出现一次；对于 `dingtalk` 端点，不返回随机 `secret`，仅返回 `has_sign_secret: true/false`。

```json
{
  "id": "wh_0123456789abcdef01234567",
  "endpoint": {
    "id": "wh_0123456789abcdef01234567",
    "name": "cmdb-execution",
    "url_host": "cmdb.example.com",
    "url_sha256": "...",
    "enabled": true,
    "event_types": ["execution.finished", "execution.outcome_unknown"],
    "secret": "<32-byte random secret, hex encoded>"
  }
}
```

管理路由：

| 方法与路径 | 作用 |
| :--- | :--- |
| `GET /v1/admin/webhooks` | 列出端点，只返回脱敏字段 |
| `GET /v1/admin/webhooks/<id>` | 读取单个端点 |
| `PATCH /v1/admin/webhooks/<id>` | 部分更新；字段省略表示保留 |
| `DELETE /v1/admin/webhooks/<id>` | 软删除并把 pending/delivering 投递标记失败 |
| `POST /v1/admin/webhooks/<id>/rotate-secret` | 轮换 secret；旧 secret 继续有效 24h |
| `POST /v1/admin/webhooks/<id>/test` | 入队一条 `webhook.test`，body 只含 `endpoint_id` 和 `requested_by` |
| `GET /v1/admin/webhooks/<id>/deliveries?limit=N` | 查看最近投递状态（固定 `snake_case` 字段） |

`GET /v1/admin/webhooks/<id>/deliveries?limit=N` 返回 `Cache-Control: no-store`，空记录返回空数组 `[]`（绝不返回 `null`），不包含上游响应正文、完整 URL 或 Secret；每条投递记录固定使用以下 11 个 `snake_case` 字段：

```json
{
  "deliveries": [
    {
      "id": "whd_0123456789abcdef01234567",
      "endpoint_id": "wh_0123456789abcdef01234567",
      "event_id": "evt_0123456789abcdef01234567",
      "status": "delivered",
      "attempt": 1,
      "next_attempt_at_ms": 1732536000000,
      "response_status": 204,
      "error_category": "",
      "created_at_ms": 1732536000000,
      "updated_at_ms": 1732536000120,
      "delivered_at_ms": 1732536000120
    }
  ]
}
```

其中尚无 HTTP 响应时 `response_status` 为 `0`，尚未送达或已失败时 `delivered_at_ms` 为 `0`，失败时 `error_category` 仅记录稳定错误分类（如 `endpoint_disabled`、`http_5xx`、`timeout` 等）。

可订阅的事件目录（共 11 项）：
- 执行与任务：`execution.finished`、`execution.outcome_unknown`、`background_task.finished`
- 管理与安全：`admin.mutation`、`credential.changed`、`auth.event`
- 监控与节点：`monitor.alert.opened`、`monitor.alert.resolved`、`inspection.run.finished`、`agent.connected`、`agent.disconnected`

可按业务场景（`scenarios`）精准过滤：`k8s`、`ai_ops`、`database`、`website`、`host_shell`、`terminal`、`workspace`、`credential`、`platform_admin`、`auth_security`、`observability`。操作类事件均携带结构化三元组（`actor_user_id`/`actor_username`/`client_channel`、`scenario`/`cluster`/`instance`/`target_resource`、`operation`/`operation_label`/`risk_level`/`audit_id`），绝不外发凭据值、Shell 命令原文、AI Prompt 正文或命令输出 `tail`。事件 body 是不可变 JSON envelope：

```json
{
  "api_version": "1",
  "id": "evt_...",
  "type": "execution.finished",
  "occurred_at": "2026-11-25T12:00:00Z",
  "data": {"execution_id": "exec_...", "status": "succeeded"}
}
```

每次投递带固定头：`X-DoOps-Event`、`X-DoOps-Event-Id`、`X-DoOps-Delivery-Id`、`X-DoOps-Endpoint-Id`、`X-DoOps-Attempt`、`X-DoOps-Timestamp`、`X-DoOps-Signature`。接收方必须按 `X-DoOps-Event-Id` 幂等，因为投递是至少一次。

签名算法：

```text
signed_payload = X-DoOps-Timestamp + "." + raw_request_body
signature      = hex(secret_keyed_hash(secret, signed_payload))
```

比较签名时使用常量时间比较。secret 轮换后的 24 小时内，请求头里可能同时出现两个 `X-DoOps-Signature` 值；接收方任一匹配即通过。

投递规则：2xx 成功；3xx 永久失败；408、425、429、5xx 重试。重试间隔为 30s、2m、5m、15m、1h、3h、6h、12h，共 8 次。HTTPS-only，禁止重定向、代理和自动解压；DNS 解析后逐个 IP 校验并直接拨号，拒绝 loopback、RFC1918、CGNAT、link-local、ULA 和云 metadata 地址。

CLI：URL 与钉钉加签密钥均可能含敏感凭据，只从 `--url-file <path|->` 和 `--sign-secret-file <path|->` 读入（两者不可同时为 `-`），不接受直接把明文放在命令行参数里。

```bash
doops admin webhook create --target demo --name cmdb --url-file /secure/doops-hook-url \
  --event execution.finished,execution.outcome_unknown --cluster prod
doops admin webhook create --target demo --name ops-dingtalk --provider dingtalk \
  --url-file /secure/dingtalk-url --sign-secret-file /secure/dingtalk-sec \
  --event execution.finished,admin.mutation,credential.changed,auth.event,monitor.alert.opened \
  --scenario k8s,ai_ops,database,host_shell,credential,platform_admin,auth_security,observability \
  --mutation-only --exclude-internal --keyword DoOps
doops admin webhook list --target demo
doops admin webhook test --target demo --id wh_0123456789abcdef01234567
doops admin webhook deliveries --target demo --id wh_0123456789abcdef01234567 --limit 20
```

主密钥缺失时返回 `503 webhook_secret_unavailable`；URL 非法返回 `400 webhook_invalid_url`，渠道类型非法或对钉钉调用 `rotate-secret` 返回 `400 webhook_provider_invalid`，未知场景返回 `400 webhook_scenario_unknown`，附加选项非法返回 `400 webhook_options_invalid`，端点停用时测试返回 `409 webhook_endpoint_disabled`。钉钉投递错误分类包括 `dingtalk_security_rejected`、`dingtalk_invalid_token`、`dingtalk_rate_limited`、`dingtalk_api_error`、`dingtalk_server_error`、`dingtalk_invalid_response`。

## 管理员查看实例

`GET /v1/admin/instances` 列出已注册到 Gateway 的边缘节点及其连接状态。只有平台管理员可以读；普通用户返回 `403`。GET 不产生 mutation 审计。

默认只返回活跃实例。历史实例要显式包含：

```http
GET /v1/admin/instances?include=history
Authorization: Bearer <ADMIN_USER_TOKEN>
```

`include` 只接受 `history`，其它值返回 `400`。活跃窗口、清理时机，以及清理不触碰的授权、令牌、凭据、审计和路由，见 [DOOPS_GATEWAY_TUNNEL.md](DOOPS_GATEWAY_TUNNEL.md) 的 Reliability Notes。

## 管理员签发用户 Token

管理员可通过 gateway API 给指定用户签发新的 user token。调用方必须使用拥有
`admin` 权限的 gateway user token。返回的明文 token 只出现一次；gateway
数据库只保存哈希。

```http
POST /v1/admin/tokens
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{
  "user": "alice",
  "name": "ci deploy token",
  "expires": "720h"
}
```

响应：

```json
{
  "token": "dgw_user_xxx",
  "token_id": "tok_xxx",
  "token_type": "user",
  "username": "alice",
  "name": "ci deploy token",
  "issued_at": "2026-11-08T08:39:00Z",
  "expires_at": "2028-07-16T08:39:00Z"
}
```

CLI 推荐入口：

```bash
doops admin token create \
  --target demo \
  --user alice \
  --name ci-deploy \
  --expires 720h
```

`GET /v1/admin/tokens` 列出用户令牌元数据（不含明文），每条记录包含 `last_used_at` 与 `last_used_ip`（验签通过及长连接 RPC 复用期间按 60 秒轻量节流并在来源 IP 变更时立即刷盘，避免高频写放大）。

常见错误：
- `403 Forbidden`：token 有效，但没有 `admin` 权限。
- `404 Not Found`：目标用户不存在。
- `400 Bad Request`：请求体非法，或 `expires` 不是合法正数 duration。

## 查询在线目标

```http
GET /v1/targets
Authorization: Bearer <USER_TOKEN>
```

平台管理员响应包含目标的完整运行时状态：

```json
{
  "targets": [
    {
      "cluster": "prod-east",
      "instance": "node-01",
      "key": "prod-east/node-01",
      "token_id": "enrollment-token-id",
      "release_commit": "0123456789abcdef0123456789abcdef01234567",
      "mode": "kubernetes",
      "kubernetes_available": true,
      "manifest_revision": 7,
      "manifest_cluster_available": true,
      "remote": "10.0.0.12:47128",
      "connected_at": "2026-05-14T12:00:00Z",
      "last_seen": "2026-05-14T12:00:10Z",
      "busy": false,
      "status": "active",
      "active_ops": 1,
      "queued_ops": 0,
      "enrolled": true,
      "resources": ["workspace:deploy-20260519"],
      "sessions": ["deploy-20260519"]
    }
  ]
}
```

普通用户的响应仍按 grant 过滤，但只返回用于选择和展示目标的公共字段：

```json
{
  "targets": [
    {
      "cluster": "prod-east",
      "instance": "node-01",
      "key": "prod-east/node-01",
      "connected_at": "2026-05-14T12:00:00Z",
      "last_seen": "2026-05-14T12:00:10Z",
      "busy": false,
      "status": "active",
      "enrolled": true,
      "mode": "kubernetes",
      "kubernetes_available": true,
      "manifest_revision": 7,
      "manifest_cluster_available": true
    }
  ]
}
```

普通用户响应不包含 `remote`、`token_id`、`release_commit`、`busy_reason`、
`active_ops`、`queued_ops`、`resources` 或 `sessions` 等内部连接、版本和运行时
并发元数据。`token_id` 是 enrollment 会话的标识，不是 enrollment token 秘密；
它仅在平台管理员响应中返回。

常见错误：

- `401 Unauthorized`：token 缺失、无效、过期或已撤销。

列表按调用方的 grant 过滤；没有任何匹配 grant 时返回空 `targets` 数组，不返回 `403`。
`mode` 取 `kubernetes`、`docker` 或 `linux`。`kubernetes_available` 表示 Agent 以自身身份访问 Kubernetes API 的探测结果，缺失表示未上报。

本次在线连接确认清单后，`GET /v1/targets` 才返回 `manifest_revision` 和布尔字段 `manifest_cluster_available`。当该版清单的 Kubernetes API 可达，且至少有一条 `verified` 或 `discovered` 的 `cluster` 时，后者为 `true`。即使 API 可达，只有失联或冲突的集群时也会返回 `false`。首次确认前两字段均省略。控制台按这两个可用性字段筛选导航和提示词模板，详见 [WebUI 指南](DOOPS_WEBUI.md#ai-助手常用提示词)。
`enrolled` 为布尔值：`true` 表示该在线会话用本 target 的 enrollment token 认证，
`false` 表示它是未绑定 enrollment token 的开放注册连接。普通用户响应不返回
enrollment token ID；平台管理员响应可能包含 `token_id`，但不返回 enrollment token
秘密本身。
默认开放模式下未 enrollment 的 target 仍可正常接收与使用凭据，当 Gateway 启用
`-require-agent-enrollment` 或 `-require-enrolled-credential-delivery` 时，未 enrollment 目标
不会收到凭据，显式使用凭据返回 `409 credential_target_unenrolled`。

`busy` 只表示 Agent 自升级持有 target 级独占 lease；普通变更和排队 session 使用
`target + session` 作用域的共享 lease，同一 session 内的 Shell/SSH/bg/apply 也可并发，
只有该 session 的 workspace 写入要等它们结束。`status=active` 且 `busy=false` 表示有
workspace/resource 正在执行，但其他 session 仍可使用同一 Agent。`resources` 列出
`workspace:<session>` 等资源锁；session 是并发归属，不是操作系统沙箱。
取消和审计收尾复用同一冲突规则，不阻塞其它 session；普通 mutation 缺少有效 session
时直接拒绝，不回退到 target 独占。历史 `outcome_unknown` 只保留事实，不参与新任务准入。

### 平台监控汇总

```http
GET /v1/platform-monitor?range=24h&cluster=prod-east
Authorization: Bearer <USER_TOKEN>
```

- `range`：`1h`、`24h`（默认）、`7d`、`30d`；其它值返回 `400 invalid_platform_monitor_range`。
- `cluster`：可选集群名筛选；非法标识符返回 `400 invalid_platform_monitor_cluster`。
- 响应包含 `scope`（管理员为 `global`，普通用户为 `self`）、`clusters`、`agent_summary`、`agents`（含离线持久 `release_commit` 与时窗重连计数）、`connection_events`、`load_trend`（仅全局管理员返回分钟级并发/排队水位）、`usage_summary`（含大模型 `input_tokens`/`output_tokens`/`total_tokens`）、`trend`、`by_action`、`by_model`、`by_target`、`by_user`、`running_ops`、`detached_tasks` 和 `recent_issues`。常规 `agent:upgrade` 的 `observing` 轮询不计入调用统计；接口不返回 enrollment token ID、用户令牌秘钥或后台任务输出正文。
- 普通用户的 `self` 视图只包含当前仍获授权的目标，以及无目标归属的本人范围记录；撤销目标授权后，该目标的历史统计、运行任务和问题记录立即从视图中消失。

## 目标资源清单

使用 Gateway user token 对一个明确的 `cluster/instance` 调用 `GET/POST /v1/assets/target-manifest`。读取与刷新都校验 target grant。POST 接收顶层 JSON 对象，限 4096 字节，拒绝未知字段；`refresh` 应省略 `ref`，`register` 必须给出 `ref`。操作成功时直接返回同一结构的最新清单状态。

| 操作 | 请求示例 |
| :--- | :--- |
| 查看 | `GET /v1/assets/target-manifest?cluster=local&instance=local-1` |
| 请求重新观测并下发 | `POST /v1/assets/target-manifest`，正文 `{"cluster":"local","instance":"local-1","action":"refresh"}` |
| 确认登记本次发现的集群 | `POST /v1/assets/target-manifest`，正文 `{"cluster":"local","instance":"local-1","action":"register","ref":"cluster/current"}` |

以下为集群尚未登记时的响应示例，`digest` 表示清单内容的 SHA-256。

```json
{
  "manifest": {
    "target": {"cluster":"local","instance":"local-1","mode":"kubernetes","kubernetes_available":true},
    "revision": 2,
    "digest": "sha256:4ca217439b73c5806e45ef813efea9d36f7bd383c12d944fd5596c25b34d40a1",
    "generated_at": "2026-11-22T08:00:00Z",
    "resources": [{"ref":"database/observed/caas-system:caas-mysql:mysql","kind":"database","name":"caas-mysql","state":"discovered","source":["observed"],"observed_at":"2026-11-22T08:00:05Z","availability":"endpoint_available","availability_reason":"service_endpoint_connection_succeeded","can_register":true}],
    "counts": {"cluster":1}
  },
  "last_observed_at": "2026-11-22T08:00:05Z",
  "applied_revision": 2,
  "online": true,
  "supported": true
}
```

`manifest.revision` 与 `generated_at` 随清单内容变化。`supported` 取最近一次握手的持久记录，`applied_revision` 和 `last_observed_at` 只属于该次连接。新连接一经登记，`applied_revision=0` 且省略 `last_observed_at`。已协商协议时立即返回 `supported=true`，首次观测前仍可能显示历史投影，其时间与版本不能当作本连接的观测或确认。未声明协议的旧 Agent 返回 `supported=false`，只显示登记事实。离线后 `online=false`，其余字段仍反映最近一次连接；若最后连入的是旧 Agent，离线响应仍为 `supported=false`，不会带出前一个 Agent 的观测或确认版本。

数据库资源观测会自动记录 `availability`。`endpoint_available` 表示 Agent 到数据库
Service 地址和端口的 TCP 连接成功，`endpoint_unavailable` 表示地址或端口未解析或连接失败。
`availability_reason` 只记录稳定原因码。该字段只证明网络 endpoint 可达，不代表数据库凭据
验证成功。凭据和数据库登录仍以 DoSql 执行证据中的 `result.status=verified` 为准。

每类条目的总数在 `manifest.counts`，无条目时该字段可省略。清单按 256 KiB 传输预算生成，超预算时 `manifest.truncated=true`，保留完整计数和按 `ref` 排序的每类前 50 条，截断后仍超限则生成失败。可选的 `resources[].count` 是条目自身报告的数量，例如 `container/docker` 报告该引擎中的容器数。条目描述身份与来源；接口中没有 `resources[].access` 授权字段，能执行哪些操作要按目标、工具和凭据绑定判断。

| `resources[].state` | 对账依据 |
| :--- | :--- |
| `verified` 已核验 | 登记与该目标的观测身份匹配，连续缺失尚未达阈值 |
| `discovered` 已发现未登记 | 已观测到，尚无对应登记，且没有完整观测记录其缺失；`observed_at` 给出最近发现时间 |
| `unverified` 已登记未核验 | 已登记，缺少可用于核验的观测或绑定身份 |
| `lost` 失联 | 已登记且曾观测到，此类完整观测连续缺失，默认 3 次；Gateway 可用 `DOOPS_AGENT_RESOURCE_MISS_THRESHOLD` 调整。未完整探测该类时不累计次数，断线本身不计一次 |
| `conflict` 冲突 | 现场身份与登记不符（例如集群 `kube-system` UID 变化），或同一目标绑定多个同名凭据 |

| 资源引用 | 登记来源与可核验的范围 |
| :--- | :--- |
| `system/<asset_id>` | 只要业务系统部署在该 `cluster/instance`（`inventory_business_deployments`），或管理员将其分配给该目标，就进入清单；同一系统跨多个 namespace 只列一次。部署关联只说明台账归属。 |
| `machine/<asset_id>` | 目标直接关联或分配的普通机器只显示登记事实。原生 Linux 上，只有该目标已有诊断绑定且宿主指纹与现场指纹相符时，才能核验机器。 |
| `site/<id>` | 同一目标内，在役业务系统 `websites[]` 项与一个可识别的 DoWeb 受管站点按域名匹配时，使用业务系统网站派生稳定 ID，核验范围限于域名。协议、路径仍须单独核验。同域登记或观测有歧义时，登记项保持未核验，现场条目保留为发现事实。 |
| `database/<id>` | 同一目标内，用引擎、主机、端口和库名匹配唯一的目录登记与数据库候选，匹配后使用目录 ID。`PostgreSQL` 与 `postgres` 统一处理，Kubernetes Service 的 `.svc` 与 `.svc.cluster.local` 地址可匹配。任一身份字段缺失、端口不同或匹配有歧义时，目录项保持未核验。 |
| `credential/<name>` | 只展示本目标有效绑定的凭据。`name` 保留原名，`ref` 将名称编码为一个路径段，例如 `ops db` 对应 `credential/ops%20db`。结构化凭据参数传原名，命令、提示词和审计使用返回的 `ref`。同一凭据的 `uses` 去重并排序，同目标的不同凭据重名时合为一条冲突记录。 |

显式 `register` 复核管理员的台账导入权限、当前连接和最新观测身份，只写 `cluster_inventory_sources` 或 `cluster_inventory_namespaces`。先登记 `cluster/current`，再登记同一已核验集群的 `namespace/<cluster>/<name>`，以响应给出的 `ref` 为准。站点、数据库仅有观测时分别使用 `site/observed/<site_id>` 和 `database/observed/<namespace>:<service>:<engine>`；这些条目没有一键登记动作。要建台账，到「业务系统」为系统登记网站入口（填写名称、协议、域名和路径），或到数据库目录填写名称、引擎、主机、端口和库名。机器、容器、业务系统、镜像和凭据仍由各自的管理入口维护。

例如，离线时请求刷新会得到 HTTP 409，正文为 `{"error":"target_manifest_agent_offline","code":"target_manifest_agent_offline","message":"当前 Agent 无法同步资源。"}`。认证失败沿用 Gateway 认证错误结构。

| HTTP | `code` 与处理 |
| :--- | :--- |
| 400 / 405 | `invalid_target`、`invalid_target_manifest_request` 表示目标、动作、引用或正文无效。仅支持 GET、POST，其他方法返回 `method_not_allowed`。 |
| 401 / 403 | 401 检查 user token；`403 inventory_forbidden` 检查 target grant，登记还需管理员导入权限。 |
| 404 | `target_not_registered` 表示目标未登记或已归档。 |
| 409，刷新 | `target_manifest_agent_offline`、`target_manifest_agent_unsupported`。分别检查连接和协议能力。 |
| 409，登记 | `resource_requires_inventory_fields` 要求使用对应台账入口；`resource_observation_stale` 需重新观测；`resource_identity_unavailable` 缺可核验身份。`cluster_registration_required` 要先登记集群；`cluster_identity_conflict`、`namespace_identity_conflict` 要核对现场 UID 与登记。 |
| 503 | `target_manifest_migration_required` 表示缺同步或前置台账表。`target_manifest_unavailable` 表示生成或同步失败，查 Gateway 日志；登记审计写入失败可返回 `audit_unavailable`。 |

## Git 工作区同步

`push/pull --storage gateway` 通过 Git HTTP 同步所选会话的当前工作区。默认 `cos` 模式保存或读取已上传的快照。Git HTTP 端点如下。

```http
GET/POST /v1/git/<cluster>/<instance>/<session>.git/...
Authorization: Basic doops:<USER_TOKEN>
```

CLI 会自动把 user token 放到 Git Basic Auth 的密码字段。Gateway 验证 token 后，按 `<cluster>/<instance>` 找到在线 agent，并通过该 agent 已建立的 `/v1/agent/connect` WebSocket 连接反向透传 Git HTTP 请求。Agent 在本地调用自己的 `/git/<session>.git/...` handler，完成 Git push 或 fetch。

Gateway 按用户对该 `cluster/instance` 的授权检查 Git 请求。`git-receive-pack` 写入工作区，`git-upload-pack` 读取工作区。

典型 API 路径：

```text
GET  /v1/git/prod-east/node-01/deploy_20260514.git/info/refs?service=git-upload-pack
POST /v1/git/prod-east/node-01/deploy_20260514.git/git-upload-pack
GET  /v1/git/prod-east/node-01/deploy_20260514.git/info/refs?service=git-receive-pack
POST /v1/git/prod-east/node-01/deploy_20260514.git/git-receive-pack
```

外部系统通常不需要手写 Git HTTP 报文，直接调用 CLI 更安全：

```bash
doops -session deploy_20260514 push --storage gateway --target prod-east --src .
doops -session deploy_20260514 pull --storage gateway --target prod-east --dest ./deploy-output
```

## 执行操作

所有操作通过 WebSocket JSON-RPC 调用：

```text
WS /v1/rpc?cluster=<cluster>&instance=<instance>
Authorization: Bearer <USER_TOKEN>
```

连接示例：

```bash
websocat \
  -H "Authorization: Bearer ${DOOPS_GATEWAY_USER_TOKEN}" \
  "wss://gateway.example.com/v1/rpc?cluster=prod-east&instance=node-01"
```

初始化：

```json
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}
```

Gateway 和 Agent 的 `serverInfo.version` 使用同一个 DoOps 发布标签，
`serverInfo.releaseCommit` 使用该发布对应的完整 40 位源码 commit。两者是同一个发布
身份的版本与 provenance，不能把 commit 当作版本号；旧 Agent 缺少完整
`releaseCommit` 时不会被当作当前发布验收通过。`cli-contract/v3` 只表示 CLI 协议
兼容性，由 `doops --contract` 单独检查。

`executionLifecycle` 只限制 `doops_bg`，不限制普通前台 shell、SSH、prompt/apply 或查询。
Agent 在 `capabilities.protocols.executionLifecycle` 声明
`schemaVersion=doops.sh/execution-lifecycle/v1`，且 `terminalResponse`、
`backgroundLifetime`、`promptCancellation` 必须全部为布尔 `true`，不得缺字段或额外字段。
CLI 和 Gateway（包括内部调度调用）在后台任务派发前校验，不满足则拒绝且不占执行锁。
`backgroundLifetime` 表示任务受控并等待原始 RPC 终态。`doops_bg` 可加
`arguments.detach: true` 请求 Gateway 托管：Gateway 在 `gatewayProtocols.detachedBackground`
宣告 `maxDuration`（默认 `24h0m0s`），审计建立后发送
`notifications/doops/background_task`（含 `audit_id`、`operation_id`），此后发起连接断连
不再取消任务，任务运行至真实终态或 `maxDuration`。
终态、取消和未知结果仍由 Gateway 统一处理。workspace 写入等本地操作缺失终态时同样
如实保留未知结果；执行结束及连接清理后释放 lease。审计持久化失败报告
`audit_completion_failed` 并独立重试原始终态，不保留执行锁；历史未知审计不参与新任务准入。
`notifications/message` 中的工具状态通知会继续转发到 CLI；CLI 将工具开始、进展和结束状态
作为 `[tool:<name>] <status>` 进度行显示。它们只表示观察到的工具状态，不替代原始 RPC
终态或 apply 的可信结构化回执。

工具调用格式：

```json
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "tools/call",
  "params": {
    "name": "doops_shell",
    "arguments": {
      "session_id": "deploy_20260514",
      "command": "hostname && kubectl get nodes"
    }
  }
}
```

流式输出通过通知返回：

```json
{
  "jsonrpc": "2.0",
  "method": "notifications/message",
  "params": {
    "request_id": 2,
    "sessionID": "deploy_20260514",
    "data": "一行 stdout 或 stderr\n",
    "kind": "raw"
  }
}
```

最终响应会使用与请求相同的 `id`。通知的 `params.request_id` 由 Gateway 按发起请求的 `id` 填入，是调用方关联流式输出与请求的唯一依据；`params.kind` 取 `raw`、`tool`、`error`、`assistant_delta` 之一。

对使用目标清单的工具，本次连接缺少已确认版本时，客户端从同一 `id` 的终态 `tools/call` 响应读取可选字符串 `result.manifest_warning`，值为「当前目标尚无已确认的资源清单，本次执行继续，请核对现场资源。」Gateway 将提示附在工具结果中，不为此提前发送通知。调用是否成功仍以工具终态为准。

## 工具列表

### `doops_shell`

在目标 agent 上执行确定性的 Shell 命令。

参数：

```json
{
  "session_id": "deploy_20260514",
  "command": "cd /root/ws/deploy_20260514 && ./deploy.sh"
}
```

需要该 target 的 grant（审计动作记为 `exec`）。

适用于 CI/CD、固定部署脚本、健康检查、BuildKit 构建和 Kubernetes 命令。

### `doops_ssh`

通过 Agent 内置的纯 Go `golang.org/x/crypto/ssh` 统一内核执行结构化远端 argv，支持自由透传（`host`/`options`）、受管凭据（`credential_ref`）与机器资产密码（`machine_id`），**不要求目标机预配 SSH 公钥**。

Agent 在 `initialize` 响应的 `capabilities.protocols` 中声明：
- `structuredSSH`（`doops.sh/structured-ssh/v1`）：基础结构化 SSH 通道；
- `nativeSSH`（`doops.sh/native-ssh/v1`，含 `passwordAuth: true`、`terminalSSH: true`）：纯 Go 内存密码 / keyboard-interactive / 可选私钥认证，以及 `doops_terminal` 远程 SSH PTY 能力。

当调用携带 `credential_ref` 或 `machine_id`（或 `doops_terminal op=open` 携带 `ssh_host`/`ssh_port`/`ssh_user`/`ssh_options`/`jump_hops`/`strict_host_key`/`host_key_mode`/`machine_id`/`credential_ref`）时，Gateway 统一校验当前用户的目标授权与机器/凭据可见性，经私有内部通道 `doops_credential_materialize(RuntimeEnvOnly=true)` 临时下发给目标 Agent，并将句柄 `ssh_auth_handle`（禁止客户端直传）注入转发参数；Agent 握手前即从磁盘覆写清零删除临时文件，并在流式输出中对明文密码做兜底脱敏。

多跳跳板与主机指纹校验：
- 支持结构化多跳跳板机（`doops_ssh` / `doops_terminal op=open` 使用 `ssh_jump_hops[]`，`doops_ssh_sftp` 使用 `jump_hops[]`，上限 4 跳；每跳独立声明 `host`/`port`/`username`/`machine_id`/`credential_ref`/`strict_host_key`/`host_key_mode`）。Gateway 为每一跳独立校验授权并经 `RuntimeEnvOnly` 私有通道下发一次性 `auth_handle`（禁止客户端直传 `auth_handle` 或明文 `password`/`private_key_pem`/`passphrase`，违规返回 `-32602`），Agent 消费后即覆写删除并将跳板机密码同步纳入输出脱敏，逐跳通过纯 Go `ssh.Client.Dial("tcp", ...)` 建立多跳隧道，不要求各跳共享同一用户名或凭据。
- `strict_host_key` 默认为空以兼容存量自动化流程；设为 `accept-new` 时通过原子化临时文件写回（`0600`）管理 `known_hosts`，默认遵循 **Warn-First**（`host_key_mode=warn`）：首次连接记录指纹，指纹变更时输出明确诊断告警而不阻断重建虚机运维；显式传入 `host_key_mode=strict` 或 `strict_host_key=yes` 时在指纹冲突时拒绝连接。

### `doops_ssh_sftp` 与 `doops_ssh_pool_evict`

- `doops_ssh_sftp`：基于纯 Go `crypto/ssh` 子系统实现的只读 SFTP v3 工具（零额外依赖），支持 `op=list|stat|read`（拒绝任何写/删/改权操作），与 `doops_ssh` 共用 Gateway `prepareSSHRuntimeAuth` 受管取密（支持 `machine_id` / `credential_ref`、禁止客户端直传 `ssh_auth_handle`）。强制路径穿越防御与符号链接只读隔离（读取前先 `LSTAT`，遇到符号链接返回 `sftp_symlink_blocked`），目录单次上限 500 项、文件读取默认 256 KiB / 硬顶 4 MiB（合法 UTF-8 且 ≤ 512 KiB 同时回传 `text`）。
- `doops_ssh_pool_evict`：仅限 Gateway 内部控制通道调用；当 `DOOPS_SSH_POOL=on` 启用单会话空闲 SSH 连接池时，受管凭据吊销或提升触发异步驱逐以立即断开匹配连接。

### Harbor 与镜像台账自动发现（`GET/POST /v1/assets/images`）

支持基于目标权限隔离的 Harbor / Registry 实例与镜像只读查询（`GET` 按授权目标过滤），以及平台管理员专属的仓库源登记/删除、镜像仓库清理、手动扫描与定时扫描计划管理（`POST` 全部写操作要求平台管理员 `is_admin`，非管理员返回 `403 inventory_forbidden`），凭据引用仅保存受管凭据名（零明文口令入库）。

能力声明格式：

```json
{
  "structuredSSH": {
    "schemaVersion": "doops.sh/structured-ssh/v1",
    "tool": "doops_ssh",
    "structuredArgv": true
  },
  "nativeSSH": {
    "schemaVersion": "doops.sh/native-ssh/v1",
    "passwordAuth": true,
    "terminalSSH": true
  }
}
```

参数：

```json
{
  "session_id": "ops_20260927",
  "host": "ops@app.internal",
  "options": ["-o", "BatchMode=yes"],
  "command": ["bash", "-lc", "hostname && systemctl status api"]
}
```

需要该 target 的 grant（审计动作记为 `exec`）。

CLI 对应入口：

```bash
doops -session ops ssh --target demo --host ops@app.internal \
  --option=BatchMode=yes -- bash -lc 'hostname && systemctl status api'
```

CLI 的 `--option` 接受标准 OpenSSH 旗标（如 `-4`、`-6`、`-v`、`-t`、`-p`、`-i`、`-J`、`-F`、`-l`、`-o`）与 `key=value` 简写（自动编码为 `-o<key>=<value>`），仅校验 argv 边界（拒绝位置参数、空值、换行/NUL、无效端口或超时）。

`doops_ssh` 是可选的结构化入口，用于在嵌套引号场景下保留远端 argv；常规场景也可直接通过 `doops_shell` 执行已授权的原生 `ssh` 命令。当 OpenSSH 在远端命令启动前因鉴权或建连明确失败（如 `Permission denied`、`Connection refused`）退出 `255` 时，结果携带 `sshPreExecFailure: true` 并记为确定性 `error`，不再误归为 `execution_outcome_unknown`。

### `doops_bg`

提交由 agent 管理的后台任务。进度通知先返回任务 ID、PID 和日志路径，原始 RPC
在进程及其进程组终止后才返回最终结果；CLI 使用一次流式 RPC，不轮询或重试任务。
`doops_task_status` 可独立查询已有任务日志；终态无法确认时返回
`execution_outcome_unknown`，状态查询显示 `unknown`，不得把提交成功当成执行完成。

`detach: true`（仅 `doops_bg` 支持；其他工具携带返回 `-32602`）把任务交给 Gateway 托管：
审计建立后、Agent 派发前，发起连接收到
`{"jsonrpc":"2.0","method":"notifications/doops/background_task","params":{"request_id":<id>,"audit_id":<int>,"operation_id":"op-..."}}`。
Gateway 持有 Agent RPC、lease 与审计直到真实终态；`detach` 在转发前剥离，Agent 参数不变。
发起者本人可用登录 token 访问：

- `GET /v1/background-tasks?cluster=<c>&instance=<i>` → `{"tasks":[{...}]}`（无 `output` 字段，新任务在前）
- `GET /v1/background-tasks/<audit_id>` → 任务视图加 `output`（最后 64 KiB 脱敏输出）；不存在、非本人或授权失效返回 `404 {"error":"background_task_not_found"}`
- `POST /v1/background-tasks/<audit_id>/cancel` → 运行中返回 `202 {"audit_id":N,"cancel_requested":true}`（仅 ACK，等待真实终态）；已终态返回 `409 {"error":"background_task_finished"}`

### 跨环境数据库差异对比（`POST /v1/sql/compare`）

Gateway 作为无数据库直连权限的中立控制面，统一编排两个 DoOps 目标之间（支持网络完全隔离的跨集群/跨机房目标）以及离线快照文件（`dosql.bundle/v1` `SchemaBundle`）的数据库差异对比。对比方向固定为：`source` 为基准期望环境，`target` 为待核对/待补齐环境，生成的 `sync_sql` 用于把 `target` 同步到 `source`，绝不自动执行写入。

- **双目标最小权限与凭据隔离**：调用方必须同时对所有在线端点（`source` 与/或 `target`）拥有目标访问授权（`UserCanUseTarget`），任一端无权即 fail-closed 返回 `403 target_forbidden` 且不触达任一 Agent。每个在线目标的数据库凭据仅在各自节点独立解析与物化，严禁跨目标透传连接串、密码或凭据绑定；每端采集调用都携带调用方身份记入审计事件并共享同一个 `correlation_id`。
- **三层比对范围（`scopes`）**：默认执行 `["migrations", "schema"]`（传入 `options.data_tables` 时自动加入 `"data"`）：
  1. `migrations`：只读识别并比对 `dosql_schema_migrations`、`flyway_schema_history`、`databasechangelog`、`schema_migrations` 与 `alembic_version` 迁移账本（落后、超前、分叉、校验和不一致与失败记录）。
  2. `schema`：通过 `dosqlir` 对 MySQL 5.7/8.0 与 PostgreSQL 做规范化结构比对（表、列、主键、索引含前缀与部分索引、外键、视图、触发器、字符集与排序规则，自动忽略整型显示宽度与自增计数器噪音，检测类型缩窄与疑似列重命名，按 5 阶段拓扑依赖生成 DDL，默认以 `-- [DESTRUCTIVE]` 注释保护高危破坏语句）。
  3. `data`：面向配置表/字典表的分布式行级比对（仅两端均在线时可用）。Gateway 通过 `data_probe` / `data_chunk_checksums` / `data_key_digests` / `data_rows_by_keys` 只读下推至各自 Agent：≤20,000 行采用 2-RTT 主键摘要，更大表自动切换 $k$-ary Merkle 分片二分；支持单整型键、字符串键与复合自然键（`key_columns`）及 `ignore_columns`；疑似密码/令牌/密钥列自动脱敏为 `[REDACTED]`；默认仅生成幂等 `UPSERT`，仅在 `options.include_deletes=true` 时生成 `DELETE`。
- **离线快照与旧版 Agent 降级**：`source` 或 `target` 可传入 `bundle`（`doops sql --mode inspect --out <file>` 导出）实现空隙网络对比；若某侧 Agent 版本低于 `v0.3.85`，`schema` 对比自动兼容旧版 `inspect` 结构并输出中文能力降级提示，`data` 对比返回 `502 agent_datadiff_unsupported`。

### 终端单次 AI 命令生成（`POST /v1/terminal/ai`）

面向交互终端的轻量单次模型调用，直接由 Gateway 使用目标已激活的 `modelProvider` 凭据调用上游模型（支持 OpenAI 兼容 `/chat/completions` 与 Anthropic `/messages`，禁用重定向、仅允许 HTTPS、256 KiB 响应上限），不创建多轮 `do-agent` 会话，不经 Agent 转发，且不在任何响应/错误/审计中回传密钥。

- 鉴权与门禁：要求登录用户 token（未登录 `401`）且具备目标 `(cluster, instance)` 授权（无权 `403`）；解密凭据前强制落盘 `terminal:ai` 审计记录（审计不可用 `500 credential_audit_unavailable` 失败关闭）；目标未绑定或未激活 `modelProvider` 返回 `412`，绑定多个返回 `409`。
- 请求体：`{"cluster":"...","instance":"...","session_id":"...","question":"...","action":"ask|explain|fix|followup","cwd":"...","context_prompt":"..."}`（Web 控制台通过同源 BFF `POST /api/terminal/ai` 转发）。发往上游模型前默认对 `question` 与 `context_prompt` 执行秘密脱敏（PEM/Bearer/JWT/云厂商密钥/凭据 URL 替换为 `[REDACTED]`），可通过 `DOOPS_TERMINAL_AI_REDACTION=audit|off` 按需关闭。
- 响应体：`{"ok":true,"model":"<provider>/<model>","provider":"<provider>","explanation":"...","commands":[{"command":"...","description":"...","risk":{"level":"low|medium|high|critical","reasons":["..."],"requires_confirm":false}}],"usage":{"input_tokens":N,"output_tokens":N,"total_tokens":N}}`，审计行记录模型名与 Token 用量。每条建议命令经 `dispatcher.Assess` 增量风险评估（含写重定向目标识别与 4 层包装拆包）附带只读 `risk` 元数据，同时校验非空 `session_id` 格式与归属一致性。

任务视图字段：`audit_id`、`operation_id`、`cluster`、`instance`、`session`、
`command_summary`、`status`、`started_at`、`finished_at`、`task_id`、`cancel_requested`。
注册表保存在 Gateway 内存中，重启后任务记录消失；Agent 隧道断开按既有规则结束任务。

参数：

```json
{
  "session_id": "deploy_20260514",
  "command": "cd /root/ws/deploy_20260514 && buildctl build ..."
}
```

需要该 target 的 grant（审计动作记为 `exec`）。

不要把 `doops_shell` 里的命令用 `&`、`nohup` 或 `setsid` 转为后台任务。普通 shell 调用结束时，agent 会终止其子进程；长构建必须使用 `doops_bg`。

### `doops_task_status`

查询 `doops_bg` 提交任务的状态和日志尾部。

参数：

```json
{
  "session_id": "deploy_20260514",
  "task_id": "task_abc123",
  "lines": "100"
}
```

需要该 target 的 grant（审计动作记为 `exec`）。

### `doops_agent_prompt`

The unified DoWeb domain uses `skill=doweb` and the same target/session and
Gateway account. `mcp_doops_web_read` accepts only `render`, `check`,
`config-get`, `domain-list` and `site-list`. The latter returns `{ "sites": [...] }` with the site ID, domain, current/previous release and update time from each DoWeb release record. The mutating `mcp_doops_web` requires
a runtime-authorized apply, with no additional confirmation field. A read tool cannot stand in for
mutation evidence. The deterministic `doops_web` RPC maps reads to `ask` and
mutations to `exec`; website writes hold a target-wide lease because Nginx
activation/reload is shared. See `DOWEB_INTEGRATION.md` for parameters and mounts.

向目标 AI agent 下发诊断、运维或发布任务。发布任务使用
`operation=apply`，并明确 target、release、namespace 和 Chart；镜像、原因和业务验收按任务需要提供。
DoOps 不把业务信息转换成全局发布门禁。

参数：

```json
{
  "session_id": "diagnose_20260514",
  "instruction": "检查目标节点磁盘和容器运行时状态，只返回诊断结果，不修改资源。",
  "skill": "doweb",
  "model": "openai/gpt-5.4"
}
```

需要该 target 的 grant。审计动作：普通诊断或只读任务（含 `mode=metadata`）记为 `ask`，`operation=apply` 记为 `exec`，`mode=history` 与 `mode=sessions` 记为 `info`（并发只读，不占会话互斥锁）。

#### Agent 侧会话历史与列表契约（`history_schema: doops.sh/agent-history/v1`）

对话历史保存在目标 Agent 侧（`do-agent` 运行时及 `<workspaceRoot>/<session_id>/.agent/sessions/<session_id>/messages.json`），Gateway 仅作为鉴权、授权与审计通道，不建会话消息表：

- `mode=metadata`：在既有模型连接与 `event_schema` 基础上声明 `history_schema: "doops.sh/agent-history/v1"`。
- `mode=history`：按 `session_id` 读取单个会话的脱敏历史消息（按当前 `do-agent` 优先、磁盘 `messages.json` 兜底，不依赖进程内 2 小时 `sessionMap`），剥离内部 `system` 提示与 DoOps 注入的 `targetFacts`/凭据元数据上下文，返回 `{ source, history_schema, sessionId, messageCount, total_messages, truncated, messages }`；响应总大小上限 1 MiB（超出时裁剪最早消息并置 `truncated=true`，丢弃孤立的前导 `tool` 消息）。
- `mode=sessions`：扫描目标 Agent 已持久化与当前活跃的非空对话会话（跳过 `*-json-<ts>-<pid>` 机器结构化会话、空会话与符号链接），返回按最近更新时间倒序排列的最多 50 条摘要 `{ source, history_schema, total, sessions: [{ session_id, title, last_message_preview, message_count, turn_count, created_at, updated_at, source }] }`。
- 其他未识别的 `mode` 值按 `-32602` 失败关闭，不再回退为普通 prompt。
- Agent 工作区 24 小时 GC 与 `doops_clean_workspace` 清理临时工作区文件与 `.agent/uploads/` 时，会保留 `.agent/sessions/` 下的历史会话（默认 30 天保留期，到期后连同会话目录一起回收）。

适用于诊断、信息收集和用户明确要求的运维或发布任务。需要凭据时，CLI 只传递
`--credential <resource-name>` 的 metadata-only 引用；Gateway 在绑定用户、target 和
session 后按 `cluster/instance/use` 授权和物化，namespace、workload、image、Helm 和
required keys 只作为执行元数据。普通发布使用 `operation=apply`；DoSql 使用下面的
自动绑定契约。CLI 用户应优先使用 `doops sql`，它会设置正确的 DoSql skill/tool boundary。
通用 `ask` 不会自动注入 DoSql 工具，也不能附带数据库凭据。payload 永远不进入 prompt、日志或返回事件。
Helm、Kubernetes 和 DoWeb 的明确变更请求都不要求额外的 `confirm` 字段。
Gateway target grant、只读工具边界和运行时 apply 授权保持有效。Helm 的成功、失败和凭据 origin 边界见
[`NATURAL_LANGUAGE_DEPLOYMENT.md`](NATURAL_LANGUAGE_DEPLOYMENT.md)。

#### DoSql 参数契约

DoSql 请求使用 `skill=dosql`。自然语言 query、plan、discover 都是 `operation=ask`；
query 使用 `credential_mode=auto`，plan 和 discover 不连接数据库，CLI 不传凭据模式。
只读/规划会话注入 `mcp_dosql_read`（`discover / query / inspect / diff / datadiff / status / versions / history / lint`）；
`operation=apply` 会话额外注入 `mcp_dosql_exec`（`apply / migrate / backfill / lint`）。
确定性直连变更提供原样 `sql`（或 `sql_action=migrate|backfill`）并设置 `operation=apply` 和
`credential_mode=auto`，直调 Agent Go 引擎（详见 DOSQL_ENGINE_SPEC.md）。

自动模式按资源 ID 绑定当前 target 上全部 active 的 database 凭据；Agent 用
`sql_database` 匹配库名。`sql_credential`（资源名或 ID）收窄为一个已绑定凭据，
要求 `skill=dosql` + `credential_mode=auto`，否则返回 `-32602`。
未绑定返回 `dosql_credential_not_bound`，同名多 owner 返回 `credential_reference_ambiguous`。
DoSql 的非空 `credential_refs` 返回 `-32602 dosql_credential_refs_unsupported`；
`credential_bindings` 只能由 Gateway 注入。CLI 的 `--credential` 只用于 `--sql/--file`，
映射为 `sql_credential`。

以下是 `doops_agent_prompt` 的 arguments 示例。自然语言只读查询：

```json
{
  "session_id": "db-query",
  "skill": "dosql",
  "operation": "ask",
  "credential_mode": "auto",
  "instruction": "只读查询 orders 数据库中 orders 表的行数。"
}
```

已明确授权的原样 SQL 变更，选择目标上绑定的迁移账号：

```json
{
  "session_id": "db-change",
  "skill": "dosql",
  "operation": "apply",
  "credential_mode": "auto",
  "sql_credential": "orders-migrate",
  "sql_database": "orders",
  "sql": "UPDATE orders SET status = 'paid' WHERE id = 1",
  "sql_verification": "SELECT status FROM orders WHERE id = 1",
  "instruction": "原样执行本次已授权的订单状态更新，并返回验证结果。"
}
```

原样只读 SQL 使用 `operation=ask` + `sql` + `credential_mode=auto`。
`sql_dry_run=true` 仅适用于可回滚的 apply 批次；MySQL/Oracle 隐式提交 DDL 与 MongoDB
非事务操作拒绝 dry-run。事务、混批限制及回读验收见
[使用指南](DOOPS_USAGE_GUIDE.md#dosql-直接执行-sql)。已有明确授权不需要每次重复批准；
目标、数据库或变更范围不清或超出授权时才补充确认。

组件对话的结构化事件消费者先发送 `mode=metadata`。支持本协议的 Agent 返回
`event_schema=doops.sh/acp-events/v1` 和 `event_formats=["acp"]`。模型尚未下发时也返回
这两项，并用 `status=awaiting_model_provider` 表示没有可同步的模型，而不是缺少协议。
下发时机见 [CREDENTIAL_RESOURCES.md](CREDENTIAL_RESOURCES.md#model-provider)。
消费者显式发送 `event_format=acp` 时，`notifications/message` 的
`kind=acp_update`，`data` 是已投影并脱敏的原生 ACP JSON；通知保留匹配的
`sessionID` 和 Gateway 根请求 `request_id`。任意其他非空 event format 被拒绝。
显示事件不携带凭据 payload、mutation proof 或执行授权。`turn_finished` 不替代
Gateway 最终 RPC 结果及既有 Helm 证据验签；组件只在两者均满足时显示完成。
验签后的 Helm 成功若伴随模型收尾失败，桥接以 `sessionUpdate=doops_notice`
发送结构化警告，并保留 Gateway 已验签的成功结果，不把旧格式警告混入 ACP 流。
未声明该协议的 Agent 必须升级，组件不自动转回旧事件消费者。未请求此格式的
CLI 保持原有输出契约，不能以该路径绕过组件的版本检查。

### `doops_file_read`

查看小文本文件。

参数：

```json
{"session_id": "deploy_20260514", "path": "deploy.sh"}
```

需要该 target 的 grant（审计动作记为 `read`）。

`path` 必须是当前 session 工作区内的相对路径。唯一例外是控制台知识库：绝对路径必须正好是 `/root/kb/<文件名>.md`。文件名只能是单层 Markdown，不能是子目录、`..` 或符号链接。该目录不在 session 工作区内，因此不会随工作区清理删除。其它绝对路径一律拒绝。

不要用它下载大文件、二进制、压缩包、数据库导出或图片。大文件和目录下载使用 `doops pull`。

### `doops_file_write`

写入小文本文件。

参数：

```json
{
  "session_id": "deploy_20260514",
  "path": "pod.yaml",
  "content": "apiVersion: v1\nkind: Pod\n..."
}
```

需要该 target 的 grant（审计动作记为 `write`）。路径规则与 `doops_file_read` 相同：session 内相对路径，或 `/root/kb/<文件名>.md`。

### `cos` 存储模式

`read`、`write`、`push`、`pull` 默认走 `cos`。`--storage gateway` 才使用原来的文件 RPC 和 Git HTTP。COS 的 endpoint、region、bucket 和密钥只来自 Gateway 进程配置，调用方传的 `--credential` 不参与选择。Gateway 未配置密钥时失败类别是 `cos_not_configured`，停在 `cos`，不回退。

桶由 Gateway 环境变量 `DOOPS_COS_BUCKET` 显式指定（未配置时返回 `cos_not_configured`，无内置默认桶）。对象 key 只落在调用方自己的前缀：

```text
sessions/<user-id>/<session-id>/files/<path>
sessions/<user-id>/<session-id>/snapshots/<commit>/<path>
```

`..`、绝对路径，以及任何跳出该前缀的 key 都会被拒绝。16 MiB 及以下由 Gateway 用自己的 COS 配置单次 PutObject，并返回 object key 和 24 小时 presigned GET。超过 16 MiB 时 Gateway 签发短期 PresignPutObject，客户端直接 PUT 到 COS，Gateway 再用 HeadObject 核对大小，不在 Gateway 落盘拼大文件。`read --storage cos` 只返回 presigned GET，对象内容留在 COS。`push --storage cos` 仍先做本地隔离快照，再把快照文件放进 `snapshots/<commit>/`。清单是同一前缀下的小 JSON 对象 `snapshots/<commit>/.doops/manifest.json`，`snapshots/latest.json` 指向最近一次提交。`pull --storage cos` 按这份清单把对象拉回本地目录。

Gateway 配置项是 `DOOPS_COS_ACCESS_KEY_ID`、`DOOPS_COS_SECRET_ACCESS_KEY`、`DOOPS_COS_BUCKET`、`DOOPS_COS_ENDPOINT`、`DOOPS_COS_REGION`，另可选 `DOOPS_COS_FORCE_PATH_STYLE=true`（兼容未配 `MINIO_DOMAIN` 的自建 MinIO）、`DOOPS_COS_ALLOW_INSECURE_HTTP=true`（仅放行集群内 `.svc`/私网 HTTP 端点，公网 HTTP 始终拒绝）以及 `DOOPS_COS_RELAY_ALWAYS` / `DOOPS_COS_RELAY_BASE_URL`。当 `DOOPS_COS_ENDPOINT` 使用集群内私网 `http://`（或启用 `DOOPS_COS_RELAY_ALWAYS=true`）时，Gateway 自动签发短期 HMAC-SHA256 `/v1/cos/object` 流式代理 URL 给外部 CLI 与 Agent，MinIO 无需单独暴露 Ingress 也不受外层 WAF 签名头改写影响。其中 `DOOPS_COS_ACCESS_KEY_ID`、`DOOPS_COS_SECRET_ACCESS_KEY` 与 `DOOPS_COS_BUCKET` 为启用 COS 时的必填项（缺失即失败关闭为 `cos_not_configured`）；`DOOPS_COS_ENDPOINT` 与 `DOOPS_COS_REGION` 省略时分别默认为 `https://cos.ap-guangzhou.myqcloud.com` 与 `ap-guangzhou`。密钥不进入 prompt、审计、日志或仓库。HeadBucket 失败时返回 `cos_bucket_unavailable`。

清单中的每个普通文件必须携带布尔型 `executable`，写入者以快照 Git tree 的 `100755` / `100644` 为准。下载和 Agent 同步均在整份清单校验通过后才写文件，并将新建及覆盖文件的权限设为 `0755` / `0644`，不继承目的文件的旧执行位。不承诺完整 POSIX mode、UID/GID、ACL 或扩展属性保真。缺失或 null 返回 `cos_snapshot_permissions_missing` 并提示从原来源重新 push；错误类型返回 `cos_manifest_invalid`。旧对象保留，但不能伪造缺失的执行位并报告恢复成功。

COS 新快照只接受 Git tree 中的普通文件；符号链接、gitlink 等其它类型返回 `cos_snapshot_file_type_unsupported`，在任何对象上传前停止，不将它们静默展开成普通文件。Gateway 写入清单对象时也执行相同的元数据校验，旧客户端不能用缺执行位的清单覆盖已经完整的快照清单。

Gateway 在 `initialize.capabilities.gatewayProtocols.cosSnapshotExecutable` 声明自身支持；Agent 在自己的 `initialize.capabilities.protocols.cosSnapshotExecutable` 声明支持，两者都使用 `schemaVersion="doops.sh/cos-snapshot-executable/v1"` 与 `executable=true`。CLI 对每次实际连接核对 Gateway 自有能力，不能把上次连接或 Agent 的声明当作 Gateway 的证明。Gateway 对实际选中的同一个 Agent 在派发前核对能力；重连后不会把新实例默认为支持。普通 `read/write` 不受快照能力要求影响。

Agent 在线且支持该协议时，`push --storage cos` 上传完成后通知该 session 的 Agent 把对象同步到 `/root/ws/<session>`。Gateway 不支持时 CLI 在上传前返回 `cos_snapshot_executable_unsupported`；Agent 不支持时返回 `cos_agent_snapshot_executable_unsupported`，不派发同步、不报告成功。其它同步失败仍写明 `cos_workspace_not_updated`。Agent 不在线时对象仍然有效，结果写明 `cos_workspace_not_synced`。Git HTTP 仍只服务 `gateway` 模式。

### `doops_workspace_read`

为 Agent UI 代码工作台提供当前 session 工作区的只读文件树、源码、变更、Diff、搜索和 Git 信息。
该工具只需要目标 `read` 权限，不执行 shell，也不修改工作区。
结构化文件与工作区 `read` 使用并发只读通道；同一 session 的多个读取可同时执行，
也可查看正在执行的 session。写入/执行仍互斥，Agent 升级期间的维护隔离仍生效。

```json
{"session_id":"console_abc123","operation":"list","path":"src"}
```

`operation` 支持 `list`、`read`、`changes`、`diff`、`search`、`git-summary` 和 `git-log`；
`path`、`query`、`ref` 按操作使用。成果面板中的工作区产物仍通过 session-scoped `read` 边界加载。
读取以当前 session 目录为文件系统根，拒绝越界符号链接。尚未创建的会话工作区显示为空；
没有 Git 仓库时仍返回实际文件供成果查看，并明确标记 `gitStatus=no_repository`。
`read` 返回 `content`、`encoding`（`utf-8` 或 `base64`）、`contentType`、`bytes` 和 `binary`；
预览沿用 `DOOPS_MAX_FILE_READ_BYTES` 上限（默认 1 MiB），远端生成的大资产使用 `doops pull --storage gateway`；默认 COS pull 下载此前上传的快照。
搜索直接遍历当前工作区，不依赖宿主机 grep；跳过 `.git`、`node_modules`、符号链接和二进制，
遇到超过预览上限的文件返回 `truncated=true`，实际读取错误明确失败。

### Workspace 同步协议

显式选择 `--storage gateway` 的工作区同步 CLI 使用 Git HTTP（默认 COS 快照模式见上文）：

```text
doops push --storage gateway -> /v1/git/<cluster>/<instance>/<session>.git -> agent /git/<session>.git
doops pull --storage gateway <- /v1/git/<cluster>/<instance>/<session>.git <- agent /git/<session>.git
```

`doops_workspace_begin`、`doops_workspace_chunk`、`doops_workspace_commit`、`doops_workspace_pull_begin`、`doops_workspace_pull_chunk` 是低层 JSON-RPC 文件传输工具，不是声明式发布协议的一部分。
低层 pull 在当前 HEAD 创建快照提交，并保持当前分支或 detached HEAD 状态；bundle 中的 `master` 来自专用 bare 仓库的快照引用，不依赖工作区有名为 `master` 的分支。当前分支本身为 master 时，快照提交会正常推进该分支。

需要同步当前远端工作区时直接执行：

```bash
doops -session <session> push --storage gateway --target <target> --src <dir>
doops -session <session> pull --storage gateway --target <target> --dest <dir>
```

### `doops_node_info`

返回节点基础信息和通用镜像工具链状态，包括 `buildctl`、`skopeo` 和 BuildKit
socket。镜像构建使用 CLI 的通用 `image build`，高级场景仍可通过 `doops exec` 调用
明确给出的 `buildctl` 命令；OCI 镜像复制和 manifest 校验使用 `image copy` 或
`registry sync`，不依赖业务项目脚本。

参数：

```json
{"session_id": "smoke"}
```

指定 `{"session_id":"smoke","section":"admission"}` 时，只读取 do-agent
`runtime/gcStats.admission.current`，返回名额、占用 turn 和排队 session；
字段定义及失败语义见 [使用指南](DOOPS_USAGE_GUIDE.md)。该诊断不依赖模型准入。

需要该 target 的 grant（审计动作记为 `info`）。

### `doops_database_inventory`

返回当前 target 上可识别的数据库实例。它调用与 `mcp_dosql_read operation=discover`
相同的非 Secret Kubernetes 元数据扫描，不读取 Secret，不连接数据库，也不把结果存成
第二份资产库。没有 kubectl 的节点返回 `dosql_discovery_unavailable`。

参数：

```json
{"session_id": "console-1"}
```

结果是 JSON，包含 `candidates[]`：`database_asset_id`、`namespace`、`service`、
`engine`、`port`、`database_name` 和 `status`。缺少库名的候选状态为
`needs_database_name_or_credential`，调用方必须由用户补充，不能猜测。

需要该 target 的 grant（审计动作记为 `info`）。只读查询仍走 `doops_agent_prompt`
的 `skill=dosql`，变更仍走 `doops sql --mode apply`。

### `doops_check_deployment`

检查线上部署镜像是否与最新构建一致。

需要该 target 的 grant（审计动作记为 `check`）。

### `doops_clean_workspace`

删除 `/root/ws/<session>` 和相关临时 Git 仓库。

参数：

```json
{"workspace": "deploy_20260514"}
```

需要该 target 的 grant（审计动作记为 `clean`）。

### `doops_agent_upgrade`

由目标 Agent 创建集群内 Job，升级承载自己的 Helm Deployment。Agent 进程不执行 Helm mutation。

参数：

```json
{
  "image": "registry.example.com/doops-agent@sha256:<digest>",
  "mode": "k8s",
  "release": "doops-agent-live",
  "upgrade_operation_id": "upg-example-20261111",
  "session_id": "agent-upgrade",
  "expected_release_commit": "1111111111111111111111111111111111111111",
  "dry_run": false
}
```

需要该 target 的 grant；每次升级 RPC 独占 target。Agent 必须声明 `upgradeAudit` v1
（`{"version":1,"structuredResult":true}`）；Gateway 在派发前拒绝缺少该能力的目标。
`upgrade_operation_id` 使用 1–128 位字母数字、`_`、`-`，首位为字母数字。
CLI/控制台为同一次目标升级的所有阶段复用编号；直接调用省略时 Gateway 为该 RPC 生成编号。
`requester_id`、`audit_id` 由 Gateway 按认证身份覆盖，不能由调用方指定归属。

`image` 接受 `repository:tag` 或 `repository@sha256:<64 hex>`，包括 `dry_run: true` 的预演请求。
tag 使用 `Always` 拉取并校验实际 `imageID`；回滚仍只接受历史已验证的 digest 镜像。
`dry_run: true` 只返回预演。
`observe_job` 读取 Job 状态。`rollback: true` 创建回滚 Job。namespace 必须是 Agent
自己的 namespace。Job 使用目标 Agent 的 Kubernetes 身份，不接收操作机 kubeconfig。
新 Pod 未持续就绪时 Job 回滚；CLI 在成功后检查 `structuredSSH`，探针失败会再创建回滚 Job。
`preflight: true` 创建独立预检 Job，成功后才提交实际升级。正式升级必须给出
`expected_release_commit`（完整 40 位小写 SHA）；可选 `source_commit`、`ci_url`
记录调用方核验的 CI 来源。CI URL 必须为 HTTPS，禁止用户信息、查询参数和 fragment。

Agent 的控制器及共享 kubeconfig / 专用 ServiceAccount 前提统一见
[构建与部署 SOP](BUILD_DEPLOY_SOP.md#四-agent-部署与热更新机制)。
`self-upgrade-accepted` 仅表示 Job 已提交；调用方继续以精确 `job + namespace`
观察 `self-upgrade-running/failed/succeeded` 首行状态，不能从日志中的成功字样推断结果。
操作规范要求显式指定 CLI `-session`；实现未传时自动生成并打印，不应依赖它作为操作关联键。
MCP `result.structuredContent` 给出 `phase/outcome/category/job/namespace/release/image/digest`、
`expected_release_commit/upgrade_operation_id` 等适用字段；失败、busy、unknown 同时
返回 `isError=true`。Gateway 审计中受理为 `accepted`、普通轮询为 `observing`，
失败为 `error`，成功阶段为 `success`，未知为 `outcome_unknown`。预演不构成部署证据。
审计 JSON 保存请求元数据、结构化结果及脱敏输出；通过 `correlation_id` 关联整条升级链。

终态审计写入失败返回 JSON-RPC `-32603 / audit_completion_failed`；
`error.data={audit_id,upgrade_operation_id,result}` 保留原 MCP 结果供继续观察与验收。
客户端不能因此重发变更或显示成功；CLI 最终返回非零。断连不能证明独立 Job 已停止。
最终协议和版本验收通过带 `upgrade_operation_id/session_id` 及
`expected_release_commit/required_protocol` 的 `initialize` 请求进入审计，阶段为 `verify`。
Gateway 记录目标 Agent 实际报告的 commit 与协议能力，不使用 Gateway 自身版本替代。
不匹配返回明确错误并保留同一操作编号，后续回滚可关联到失败的验收记录。

Controller Job 固定在当前 Agent 节点并保留 runtime class，仍为非特权且只共享
kubeconfig。Deployment/Pod 的 spec 镜像必须精确匹配请求的不可变引用；实际 imageID
与同一 pin 的 controller 运行身份比较，不假设 CRI 返回 registry manifest digest。
自动回滚核对升级前捕获的运行身份。完整验证后持久化 revision/image/Pod UID/runtime
证据到自身 namespace 的 `doops-upgrade-verified-<release>` ConfigMap；写入失败不报告成功。
手动回滚只选有该证据且仍 superseded 的具体 revision，不推断所有 superseded 都成功。
回执必须包含已验证的实际 `release_commit`；Job 与客户端均核验恢复版本。无历史 commit
的回执明确拒绝回滚，不能跳过验证；需单独审查经 Gateway 提交的独立恢复方案。
Job 名按 operation 和 phase 确定，预检不被 apply 删除，同编号同阶段不会重新执行。
Job 留存 7 天，Gateway 已持久化的结果证据不依赖 Job TTL。

## 自然语言发布 API 对接模式

平台通过 `doops ask --apply` 发送明确的发布任务。任务明确 target、release、
namespace 和 Chart；其它参数和业务验收按任务需要提供，不由 DoOps 统一裁决。
需要凭据时，调用方显式提供一个或多个 metadata-only credential resource
name；Gateway 根据用户对该 target 的 grant 直接读取 target/use 绑定并物化，
不调用模型生成授权 scope。凭据 payload 不进入公开 prompt、doagent 上下文、CLI 输出、日志或
审计记录；Gateway 仅通过内部凭据物化调用向目标 Agent 短暂传递 payload。

内部 Helm binding 元数据增加 `credential_id`、`grant_id`、`version_id`、`helm_release`
与 `helm_chart`，由 Gateway 从运行位置元数据填写；公开调用方不得提交 binding。
Helm target binding 只绑定 target 的 cluster/instance 和 use=helmPull；namespace、workload、release
和 Chart URL 不再参与 Gateway 或 Agent 授权匹配。认证只发送给配置的 HTTPS origin，
仓库路径不作权限条件。Agent 仅在本次 prompt 存续期间建立无 payload 的绑定租约，
检查 session、凭据身份与 resourceVersion 后消费凭据。公开 MCP 不增加密码/token 参数。
受管 Helm 发布允许任务指定的 `value_files` 和非敏感 `set_strings`，不强制 bundled-only，
认证、target 权限、包校验与单次 staging 保留；失败不改走匿名或旧登录态。

`mcp_doops_helm upgrade-install` 接收运行时绑定的 `session_id`、`release`、`namespace` 和
`chart`，以及可选的 `asset_source`、有序 `value_files`、非敏感 `set_strings`、`timeout`、
`atomic` 和 `take_ownership`。Helm 发布不增加二次确认字段或全局镜像匹配字段。
`set_strings` 的值可以是字符串、数字或布尔，均按 `--set-string` 的字符串形式传给原生
Helm；对象和数组没有单一字符串形式，会被拒绝。
`asset_source` 默认是 `remote`（HTTPS `.tgz`，当前不支持 OCI），也可显式使用 `workspace`。
DoOps 按给定顺序把 values 和覆盖传给原生 Helm，不强制重置历史 values 或 server-side
dry-run，也不要求 Chart 包含 workload 或 Ingress。`upgrade-install` 使用
`helm upgrade --install --wait`；成功回执只有在本次 release 的 status 为 `deployed` 且
revision、description 都归属于本次 mutation 时才包含 `release deployed: revision <n>`。
明确的原生 Helm 命令也可通过 `doops_shell`/`exec` 执行，其退出状态和回读证据独立于
结构化 `ask --apply` 证明。完整参数、安全边界、目标授权、凭据 origin 和失败语义见
[`NATURAL_LANGUAGE_DEPLOYMENT.md`](NATURAL_LANGUAGE_DEPLOYMENT.md)。
`ask --apply` 的成功或失败以可信结构化工具回执为准；模型最后一句话、普通流式文本或
其它无关工具的成功不能替代或覆盖本次 Helm 结果。明确标记为未执行的 validation/preparation
失败后，针对同一 target、release、namespace 的修正调用可以继续成功；真实执行失败和
`outcome_unknown` 不能由无关成功清除。

业务服务的生产发布由目标 Agent 执行。`doops-agent` 自身镜像替换不走 `ask --apply`，
走 `doops upgrade`。调用方必须以同一 session 的真实健康检查和关键业务验收作为完成证据。

## 进展和可追溯性

Doops 有三层进展数据：

- WebSocket 流：实时 `notifications/message` 输出。
- Gateway 审计库：按 `user_id`、`username`（用户名快照）、`token_id`、`token_name`（令牌名快照）、`client_ip`（可信真实来源 IP）、`user_agent`、target、action、session、status、命令摘要、输出尾部和时间记录持久事件；覆盖登录认证（`auth:login` / `auth:login_failed` / `auth:login_rate_limited`）、鉴权与越权拦截（`auth:token_rejected` 覆盖携带令牌的 401 拒绝，其中已撤销/过期/停用令牌经哈希核验后关联具体 `token_id`/`username` 且绝不落盘明文；`auth:forbidden` 覆盖 `/v1/rpc`、`/v1/git/` 与定时巡检变更 403；`agent:connect_rejected` 覆盖 Agent/Edge 注册鉴权拒绝，均带反洪泛限流）、RPC 工具（`exec`/`ask`/`read`/`write`/`push`/`pull`/`info`/`check`/`clean`/`agent:upgrade` 等）、Git 隧道、管理变更（`admin`）、账号自助（`account`）、后台任务取消（`background:cancel`）、终端 AI（`terminal:ai`）、凭据生命周期（`credential:*`）与 Skill / MCP / 巡检计划变更（均 fail-closed）。Gateway 启动时在 MongoDB 副本集上幂等初始化集合索引，同时完整写入 `DOOPS_AUDIT_STORAGE=file` 的 JSONL（单行超长容错跳过、用户名筛选大小写不敏感）与 COS 归档导出。
- `GET /v1/audit` 的执行事件可带 `manifest_revision` 和 `resource_refs`。前者是本次调用固定的版本，后者是与该版相匹配的稳定引用，例如 `namespace/local/default`。Gateway 从参数、命令、指令或巡检传入的脚本文本提取引用，也按凭据名称匹配 `credential/<name>`、按凭据绑定的数据库资产匹配 `database/<ID>`。`doops_k8s` 还可记录已核验或已发现的集群。没有匹配项时可省略 `resource_refs`。
- 本连接缺少已确认版本时，公开调用的终态携带 `result.manifest_warning`，该轮执行审计可省略 `manifest_revision` 和 `resource_refs`。按 `cluster`、`instance`、`session` 回读 ask、exec 或巡检执行。巡检运行项的 `evidence` 在有版本时记录 `manifest_revision`、`resource_refs`，缺版本时记录 `manifest_warning`。若已有版本而审计关联写入失败，返回 `target_manifest_audit_unavailable`。人工刷新以 `action=target_manifest:refresh` 查询，登记以 `action=target_manifest:register`、`session=asset-catalog` 查询。凭据使用及物化另有独立审计。
- 目标工作区审计：`/root/ws/<session>/.doops-audit-log` 记录该 session 内执行过的 shell 命令。

已登录用户通过 Gateway API 查询审计：

```http
GET /v1/audit?cluster=prod-east&instance=node-01&session=deploy_20260514&limit=50
Authorization: Bearer <USER_TOKEN>
```

查询权限：

- 普通用户返回自己的全部操作，以及引用其拥有的凭据的事件。`user_id` 可省略、等于当前
  用户 ID 或 `self`；指定其他用户返回 `403`。指定与当前用户名不一致的 `username` 同样返回 `403`。
- 平台管理员可查询全部用户；`view=global` 要求平台管理员，否则 `403`。`view=global`
  不取消其他过滤条件，平台管理员也可用 `user_id=self` 只查本人。
- 支持按 `username`、`token_id`、`client_ip` 精确过滤（兼容数据库与 `DOOPS_AUDIT_STORAGE=file` 历史归档查询；含控制字符或超长参数返回 `400`），且非管理员仍严格受限于本人与自有凭据可见边界。
- 过滤和权限检查在 `limit` 截断前完成；`limit` 为 1–500，省略或超范围时为 100。
  审计存储读取失败返回 `503 audit_unavailable`，不伪装成空列表。
- `before_id` 为上一页末条 ID，返回更早记录；`correlation_id` 精确匹配操作编号；
  `since`（含）/`until`（不含）使用 RFC3339。非法游标、时间或时间范围返回 `400`。
  `hide_upgrade_observe=true` 仅隐藏 `status=observing` 的普通轮询，终态仍可见。

响应：

```json
{
  "events": [
    {
      "id": 123,
      "user_id": "usr_xxx",
      "username": "alice",
      "token_id": "tok_xxx",
      "token_name": "ci deploy token",
      "client_ip": "198.51.100.7",
      "user_agent": "doops-cli/0.3.98",
      "cluster": "prod-east",
      "instance": "node-01",
      "action": "ask",
      "session": "deploy_20260514",
      "manifest_revision": 7,
      "resource_refs": ["namespace/prod-east/default"],
      "command_summary": "检查 namespace/prod-east/default 内的工作负载",
      "status": "success",
      "tail": "已读取工作负载状态\n",
      "bytes_in": 268,
      "bytes_out": 4096,
      "started_at": "2026-05-14T12:00:00Z",
      "ended_at": "2026-05-14T12:03:21Z"
    }
  ]
}
```

过滤示例：

```http
GET /v1/audit?action=ask&status=error&limit=100
GET /v1/audit?user_id=usr_xxx
GET /v1/audit?session=deploy_20260514
GET /v1/audit?cluster=local&instance=local-1&action=target_manifest:refresh
GET /v1/audit?session=asset-catalog&action=target_manifest:register
GET /v1/audit?user_id=self
GET /v1/audit?view=global
GET /v1/audit?view=global&session=cred_xxx
GET /v1/audit?correlation_id=upg-example-20261111&limit=50&before_id=123
GET /v1/audit?action=agent:upgrade&hide_upgrade_observe=true&since=2026-11-01T00:00:00Z
GET /v1/audit?view=global&action=auth:login_failed&client_ip=198.51.100.7
GET /v1/audit?view=global&username=alice&token_id=tok_xxx
```

凭据的资源级审计（写入版本、激活、授权、验证、吊销）不带 `cluster/instance`，
`session` 字段存凭据 ID，所以按凭据查询用 `session=<credential_id>`。创建凭据时还没有
ID，这条记录的 `session` 为空。部署时使用凭据（`credential:use`）和从 Secret 导入记在
部署会话下，按 target 或该会话查询。控制台审计页的「按凭据」范围发的就是这个查询。

### 执行生命周期

Gateway 对前台、后台、SSH、prompt 和 `ask --apply` 统一维护执行生命周期。只有
后台 `doops_bg` 在派发前要求 Agent 声明精确的 `executionLifecycle` 能力；前台调用不受
该能力门禁影响。每个 `tools/call` 都必须收到对应的终态响应；
`notifications/message` 必须在 `params.request_id` 携带本次请求 ID，Gateway 和 CLI
按请求 ID 路由流式事件，不按 session 覆盖并发请求。取消 ACK 不是原始调用的终态；
调用被取消、超时或断连且没有足够终态证据时写入 `outcome_unknown`，不能把本地等待
结束当成远端 mutation 已停止。结构化 SSH 仍由 `structuredSSH` 参数协议保护。

Web Agent 会话在 Gateway `initialize` 成功后撤销 45 秒连接计时，普通 prompt/apply
从派发起采用 60 分钟总期限，不再按首输出等待时间取消；后续进展也不会重置总期限。
`mode=metadata`、`mode=history` 与 `mode=sessions` 均有独立的 45 秒请求期限。控制台 `/api/rpc` 的 `doops_agent_prompt`
同样采用 60 分钟总期限。到期后请求取消，并最多等待 15 秒接收原 RPC 的实际终态；
取消 ACK 不结束等待，仍缺少终态时报告未知结果，不自动重放变更。
CLI 继续转发工具开始、进展和结束状态通知，供调用方观察工具生命周期；这些通知是进度，
不是 apply 完成证据。Apply 的可信成功或失败回执由 Gateway/Agent 的结构化工具结果决定。

CLI/Web 可在原 `/v1/rpc` WebSocket 上取消自己的请求，不需要管理员权限：

```json
{"jsonrpc":"2.0","id":"cancel-2","method":"tools/cancel","params":{"id":2}}
```

`params.id` 必须是该连接尚未结束的原始请求 ID，不能取消另一连接的任务。
返回 `result.canceled=true` 仅表示已请求取消；原请求仍通过其原 ID 返回实际终态。
连接内重复的活动请求 ID 会被拒绝，不允许覆盖已有执行的所有权。

取消只确认请求，资源所有权保留到原始请求终态。
终态不确定时审计持久化为 `outcome_unknown`，仍报告失败，不自动重放 mutation。
`running` 包含准入等待及无需变更结果保护的只读执行，不能据此认定请求尚未派发。
Gateway 重启时遗留的 `running` 落为 `error`；已派发且需要变更结果保护的 `executing`
在失去终态证据时落为 `outcome_unknown`。终态落盘失败重试原始结果，不用推测结果替换。
历史未知审计不参与新任务准入，不改为 success，也不删除；活动任务仍受资源锁、排队和
取消机制约束，执行结束及清理完成后释放 lease。`finalizing` 仅表示审计待落盘，
不参与锁冲突；持久化失败不能把已结束任务变成永久阻塞。
已验签的 Helm 工具明确失败按失败终态处理，不封锁后续操作；同轮任何明确失败
不得被另一条成功调用掩盖。工具请求错误与执行失败保持区分，执行失败返回 MCP
`result.isError=true`，取消或缺失终态不转换成普通失败。

管理员 mutation 审计：

- 管理员 GET 接口不要求 session，也不会产生 mutation 审计；远端 RPC/CLI 仍使用显式 session。
- `/v1/admin/` 下的用户创建、密码、启停、grant 增删、token 签发/撤销、实例归档/恢复、代理路由增改删均记录调用者 `user_id + token_id`、动作和资源元数据、
  开始/结束时间与成功、拒绝或失败结果。token 签发只有一条审计，不重复记录。
- 此类事件的 `action=admin`；`command_summary` 是白名单 JSON 元数据，包含注册路由、
  HTTP method/status，以及可用的资源 ID、subject user ID、授权动作或启停值。
  请求体、密码、token 明文、配置、响应和原始错误均不进入
  summary/tail；失败只记录稳定分类（如 `http_403`、`http_502`），tail 为空。
- 全局用户创建/密码/启停、grant 增删、token 签发/撤销必须通过 `UserIsPlatformAdmin`；仅有某个 target 的 `admin`
  不得修改这些全局资源或给自己追加平台权限。此限制在 mutation 审计入口执行，
  不改变现有管理员 GET 的权限或 session 约定。
- 管理员身份不替代目标授权：代理路由检查对应目标。
  普通用户查询本人审计不会获得任何 mutation 权限。
- 配置下发使用既有 `doops_file_write` RPC 和目标 `write` 权限，不新增 admin 配置接口。
  继续使用唯一的 RPC 审计，保留 target/session/文件路径元数据，不保存文件内容、
  下游输出或原始错误；下游 tool error 记录为失败。其他 RPC/凭据沿用其既有审计。
- 管理 mutation 与配置写入在执行前检查审计 INSERT 和结果 UPDATE 可写性，失败返回
  `503 audit_unavailable`（RPC 为 `-32603`），不执行 mutation。执行后才发生的审计故障
  返回 `audit_completion_failed; mutation outcome requires verification`，不返回成功响应；
  持久的 pending 记录保留。该错误不表示远端动作已经回滚，调用方必须先核验真实状态，
  不能盲目重试。

### 实例归档

平台管理员可将已离线的实例记录从控制台的常规历史视图中归档，也可恢复归档。归档仅标记
`agent_status` 记录，绝不删除或更改该实例的用户授权、令牌、凭据绑定或审计历史。Agent 下次
成功连接时，Gateway 自动清除归档标记。

Gateway 在启动时以及之后每小时清理离线实例记录，保留期规则见
[DOOPS_GATEWAY_TUNNEL.md](DOOPS_GATEWAY_TUNNEL.md) 的 Reliability Notes。清理只作用于实例记录；
用户授权、令牌、凭据绑定和审计历史不动。Agent 再次连接会写入一条新的实例记录。
尚未删除的离线记录可按下述接口归档或恢复。

```http
POST /v1/admin/instances/archive
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"cluster":"prod-east","instance":"node-01"}
```

恢复使用相同请求体：

```http
POST /v1/admin/instances/unarchive
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"cluster":"prod-east","instance":"node-01"}
```

成功响应为实例元数据，例如：

```json
{
  "cluster":"prod-east",
  "instance":"node-01",
  "status":"offline",
  "busy":false,
  "active_ops":0,
  "queued_ops":0,
  "archived":true,
  "archived_at":"2026-11-01T06:00:00Z",
  "archived_by":"usr_xxx"
}
```

`GET /v1/admin/instances` 默认只返回活跃窗口内的记录；`include=history` 才包含保留期内的
历史和已归档记录，以便管理员发现并恢复归档实例；每条记录新增
`archived`、可选的 `archived_at` 和 `archived_by`。归档在线实例返回 `409`；未知实例返回
`404`。重复归档和对已恢复记录再次恢复都是幂等的成功操作。

审计清理也是管理员 API：

```http
DELETE /v1/audit?before=2026-01-01T00:00:00Z
Authorization: Bearer <ADMIN_USER_TOKEN>
```

清理与 `audit:purge` 回执在同一事务提交；回执含管理员身份、
截止时间和删除数量，写入失败则清理回滚并返回 `503 audit_purge_failed`。运行中、
执行中、未知结果及清理回执不删除。`accepted/observing` 只有存在同一目标、操作编号和
Job 的后续成功或失败终态证据才可删除。未知结果的保留规则见执行生命周期，不自动归档或到期。

响应：

```json
{
  "deleted": 42
}
```

## 统一资源监控与策略巡检引擎（`/v1/monitor/*`）

由 Gateway 统一调度，将 Skill 包同步给目标 Agent，再由目标 Agent 的 doagent 加载并执行，数据持久化至 `monitor_schedules`、`monitor_runs`、`monitor_run_items` 与 `monitor_resource_snapshots`，并在 `asset_monitor_series` 表存在时自动桥接写入监控时序与阈值告警。

- `GET /v1/monitor/overview?range=1h|6h|24h|7d&cluster=<c>&kind=<k>&tag=<t>`：返回授权范围内的全系统资源概览（汇总 KPI、探针覆盖率、Top 资源消耗节点、分桶趋势、各资产最新快照与近期巡检运行记录）。
- `GET /v1/monitor/resources/history?cluster=<c>&instance=<i>&asset_kind=<k>&asset_id=<a>&range=1h|6h|24h|7d`：返回单个资产的时序监控点及最新设备/K8s/容器结构化明细。
- `GET /v1/monitor/schedules` / `POST /v1/monitor/schedules`：查询或维护定时采集与巡检计划（`action`: `create` / `update` / `toggle` / `delete`，写操作仅平台管理员可用；Gateway 进程通过 `-monitor-tick` 默认每 15 秒认领到期计划并推进 `next_run_at_ms`）。
- `GET /v1/monitor/runs` / `GET /v1/monitor/runs/<run_id>` / `POST /v1/monitor/runs`：查看按目标授权过滤的定时任务与巡检执行历史与明细，或立即触发手动执行（`schedule_id`、指定 `targets`、`skills`（Skill slug 列表）或 `retest_run_id` 仅复检异常/离线项）。`GET /v1/monitor/runs` 支持可选筛选参数 `schedule_id`、`status`、`limit`（最大 200）以及成对的 `cluster` 与 `instance`（按 `monitor_run_items` 精确筛选命中该目标的运行批次并在响应附带 `"target_filtered": true`；仅传其一或格式无效返回 `400 invalid_monitor_target`，无该目标授权返回 `403 monitor_target_forbidden`）。巡检能力只由 Skill 包提供：请求中仍携带 `strategies` 时返回 400（`strategies_removed`），不再静默忽略；请求体使用严格字段校验，未知字段直接返回 `400 invalid_monitor_run_json`；`skills` 里出现未注册或已停用的 slug 时返回 400（`unknown_skill`，消息按请求顺序列出这些 slug），计划创建/更新同样校验；历史 run 的 `strategy` 字段只读展示，重测时按映射表转成 Skill 包执行。离线目标记录为 `status=offline`（`reason=target_offline`）并使整次运行标为 `partial` 或 `failed`；在线目标一个巡检项都没执行时运行标为 `failed`，`summary` 以「未执行任何巡检项」开头并说明原因。

## 外部 AI 平台与 IM 机器人集成（标准 API / ACP / Webhook）

DoOps 保持控制面开放与平台中立，不耦合特定外部 AI 平台或 IM 渠道。任何外部 AI 编排平台、多智能体系统或 IM 机器人（如 Slack、钉钉、飞书、企业微信、Dify、AgentCloud 或自研 Agent）均可通过以下三层标准接口无侵入集成：

1. **最小权限身份与目标发现（REST API）**：
   - 管理员为外部集成创建专用 DoOps 账号并仅授予所需 `cluster/instance` target grant，签发长期 API Token（`Authorization: Bearer <USER_TOKEN>`）。
   - 外部平台调用 `GET /v1/auth/me` 校验令牌身份，调用 `GET /v1/targets` 发现当前令牌已授权且在线的 Agent 实例列表；每个已授权目标天然可映射为一个独立的远端运维伙伴或执行节点。
2. **自然语言运维与流式回传（WebSocket JSON-RPC / ACP）**：
   - 连接 `wss://<gateway>/v1/rpc?cluster=<cluster>&instance=<instance>`，完成 `initialize` 后调用 `tools/call`（`name: "doops_agent_prompt"`）派发运维任务，并监听 `notifications/message` 实时消费流式文本与工具执行进展。
   - 默认以只读诊断为安全边界；涉及集群或主机变更时由上层平台明确确认后再触发，全部执行均受 Gateway 目标授权与完整审计记录约束（细节见上文 [`doops_agent_prompt`](#doops_agent_prompt) 与 [执行生命周期](#执行生命周期)）。
3. **事件与巡检主动通知（签名 Webhook）**：
   - 通过 `POST /v1/admin/webhooks` 订阅执行、巡检、凭据变更或安全告警事件，支持标准 `generic`（HMAC-SHA256 签名）与 `dingtalk`（加签）渠道，便于外部系统或值班群实时感知运维动态。

借助上述边界，外部平台负责对话路由、IM 交互与组织级 Token 配额治理（配合 [MODEL_STANDARDS.md](MODEL_STANDARDS.md) 中的外部模型网关接入），DoOps 专注安全通道、目标授权、凭据隔离与全链路审计。

## 错误码

HTTP 错误：

- `400`：查询参数或请求体缺失、非法。
- `401`：token 缺失、无效、过期或已撤销。
- `403`：token 有效，但缺少该 target 的 grant，或非平台管理员调用了管理接口。
- `404`：路由或请求的资源不存在。
- `405`：HTTP 方法不允许。
- `409`：请求与当前资源状态冲突，例如尝试归档在线实例。
- `503`：Gateway 鉴权或审计存储不可用（如 `gateway_auth_unavailable`、`audit_unavailable`），请求未被接受。

JSON-RPC 错误：

- `-32601`：未知方法或未知 Doops 工具。
- `-32602`：请求参数非法。
- `-32603`：Gateway 或目标 agent 内部执行失败。
- `-32003`：缺少该 target 的 grant、凭据控制面工具被公开调用，或代理上游不在白名单。
- `-32004`：目标离线。
- `-32005`：目标忙、目标队列满或等待超时。
- `-32007`：操作取消；不能单凭客户端取消 ACK 推断执行停止。
- `-32008`：`execution_outcome_unknown`，本次调用缺少可信终态或外部 mutation 被中断，
  不代表成功，不自动重放；历史未知审计不阻断新任务，活动任务仍受实际资源锁约束。
  message 为 `execution_outcome_unknown: <原因>` 时，原因是 Agent 无法证明的那一项
  （如 `process group did not terminate`、`command output drain timed out`），按原因核对；
  prompt 审计只保留稳定类别，自由文本原因在审计里收敛为裸错误码。

## 权限

用户有匹配 `cluster/instance` 的 grant 才能操作 target，grant 覆盖该 target 的全部操作。
管理接口要求平台管理员（用户 `is_admin`）。新建用户没有任何 grant。返回 `403` 时检查该用户的 grant。

## 操作规则

- 所有远程操作必须设置有意义的 `session_id`。
- 文件传输使用 `push/pull`，`read/write` 只用于小文本。
- 可重复部署和明确的原生 Helm 命令使用 `doops_shell`；首次适配、排障和自然语言发布使用
  `doops_agent_prompt`。Helm 发布沿用原生 values 与等待语义，具体回执和失败处理见
  [`NATURAL_LANGUAGE_DEPLOYMENT.md`](NATURAL_LANGUAGE_DEPLOYMENT.md)。
- 升级 agent 镜像前，先确认新镜像已能在目标环境拉取。
- 生成的脚本和报告放在 `/root/ws/<session>`，成为产品流程后要拉回源码仓库。


### 部署评估的直采指标

`GET /v1/monitor/metrics` 支持可选的 `source=direct`。沿用原 target 和巡检权限。按目标与 run_id 查验采集项后才做降采样，无法确定来源、SSH 代采或同一目标混合采集的运行不进入结果。成功响应回显 `source: "direct"`，未指定时沿用原查询。旧网关没有回显时，部署评估将来源标记为未知。无需迁移已有数据。
