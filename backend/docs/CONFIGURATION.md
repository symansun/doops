# DoOps 配置文件与环境变量权威参考

本文件是 DoOps 全栈（**Gateway 控制面 / Agent 节点 / Web 控制台 / CLI 工具**）配置文件与环境变量的**单一权威参考**。仓库源码中所有面向运维与开发的环境变量必须在本文件写明**默认值、合法取值、生效方式与安全边界**，并由 `backend/test/test_env_config_contract.py` 与生产源码自动逐项核对（代码新增变量未同步本文件会阻断 CI）。

超时与时间保留窗口的精确合法范围与启动顺序不等式由 [运行时超时与限额](RUNTIME_LIMITS.md) 持有并由 Go 单测直接比对；本文完整索引全部超时变量并链接至该表。

---

## 1. 配置文件清单与生效原则

| 组件 | 推荐配置文件路径 | 仓库模板 | 生效机制 |
| --- | --- | --- | --- |
| **Gateway 控制面** | `/etc/doops-gateway.env`（`chmod 0600`）+ `/etc/systemd/system/doops-gateway.service` | `backend/deploy/config/doops-gateway.env.example`、`backend/deploy/systemd/doops-gateway.service.example` | 经 systemd `EnvironmentFile` 注入，修改后须 `systemctl restart doops-gateway` |
| **Agent（Kubernetes）** | 集群 GitOps 仓库的 Helm `values.yaml` + Kubernetes Secret | 注册和预览令牌由 Secret 只读卷提供，values 只保存引用。禁止把令牌明文写入 Git。 |
| **Agent（独立 Docker / 宿主机）** | `/opt/doops-agent/enrollment.env` / `/etc/doops-agent.env`（`chmod 0600`） | `backend/deploy/config/doops-agent.env.example` | 经 Docker Compose `env_file` 或 systemd `EnvironmentFile` 注入，修改后重启容器/服务 |
| **Web 控制台（Next.js）** | 本地 `.env.local` 或容器运行环境 | `.env.example` | 启动 Node/Next.js 进程时读取（`NEXT_PUBLIC_*` 在构建期注入） |
| **`doops` CLI** | `~/.agent/skills/doops/config.json` 与相邻 `auth.json` | 首次登录自动生成 | 每次执行命令行读取；仅 `DOOPS_CONFIG` 等少数环境变量可覆盖 |

### 通用规则

1. **优先级**：同时支持命令行参数（flag）与环境变量的项，**显式命令行参数优先于环境变量，环境变量优先于内置默认值**；显式传入互相冲突的开关组合会直接启动失败（fail-closed）。
2. **禁止热加载**：Gateway 与 Agent 的环境变量仅在进程启动时读取或按启动快照定型，修改配置后必须重启对应服务才能生效。
3. **凭据与权限红线**：含密钥、DSN、Token 的环境文件必须设置 `0600` 权限且**绝不提交到 Git 仓库**（`.gitignore` 已默认忽略 `.env` 与 `.env.local`，仅跟踪 `*.env.example` 模板）。
4. **执行宿主机离线命令前加载环境文件**：Gateway 统一使用 MongoDB 副本集作为唯一控制面存储引擎。在宿主机手工执行 `doops-gateway enroll`、`user`、`token`、`grant`、`audit`、`store`、`secret-key` 等子命令前，**必须先加载 `/etc/doops-gateway.env`**（例如 `set -a; source /etc/doops-gateway.env; set +a`），确保命令连接到线上 MongoDB 副本集。

---

## 2. Gateway 控制面环境变量（`doops-gateway`）

对应配置文件模板：`backend/deploy/config/doops-gateway.env.example` 与 `backend/deploy/systemd/doops-gateway.service.example`。

### 2.1 存储后端、数据目录与审计存储

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_GATEWAY_STORE` | 否 | `mongodb` | `mongodb` | 选择 Gateway 控制面存储引擎（唯一受支持引擎为 `mongodb`，留空默认 `mongodb`）。填写已退役的 `sqlite`、`mysql` 或其它未支持值时启动直接报错 `gateway_store_invalid`，绝不静默回退。 |
| `DOOPS_GATEWAY_DATA_DIR` | 否 | `/var/lib/doops-gateway` | 绝对路径目录（启动会自动创建 `skills/` 与 `artifacts/`，`0700`） | Gateway 宿主机文件根目录，保存落盘的 Skill 包、File-First 巡检产物及文件化审计目录。相对路径报 `gateway_data_dir_invalid`，目录不可写报 `gateway_data_dir_unwritable` 并拒绝启动。 |
| `DOOPS_GATEWAY_MONGODB_URI` | 必填 | 空 | MongoDB 副本集连接 URI（必须启用 TLS 与 `replicaSet`） | Gateway 启动以及执行维护子命令与 `store mongo-preflight` 时必填。URI 不进入命令参数或输出，缺失、未启用 TLS、格式错误或副本集/事务能力不可用时 fail-closed。 |
| `DOOPS_GATEWAY_MONGODB_DATABASE` | 必填 | 空 | MongoDB 数据库名 | Gateway 控制面目标库（11 个规范集合由启动引导幂等建索引）；执行 `store mongo-preflight -confirm-database` 时必须与之完全一致且目标库为空。 |
| `DOOPS_AUDIT_STORAGE` | 否 | `db` | `db` \| `file` | 控制审计大正文存储方式：`db` 全量内联存在数据库；`file` 开启 File-First 审计文档存储（普通操作 `tail` 写入 `<dataDir>/audit/docs/YYYY-MM-DD/`、终态记录追加到 `<dataDir>/audit/records/YYYY-MM-DD.jsonl`，热库仅存轻量指针，支持热库清理后无缝回读）。非法值报 `gateway_audit_storage_invalid`、目录不可写报 `gateway_audit_doc_dir_unwritable` 并拒绝启动。 |

### 2.2 受管凭据加密主密钥与轮换

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_GATEWAY_SECRET_KEY` | 启用凭据时必填 | 空 | 至少 32 字节的高熵随机密钥（建议 `python3 -c 'import secrets; print(secrets.token_hex(32))'` 生成的 64 位十六进制串） | 用于 AEAD 加密受管凭据载荷、自定义 MCP 敏感头/环境变量与 Git 密码。未配置时凭据写入与解密功能 fail-closed 不可用；若库中已存在密文且密钥缺失或不匹配，Gateway 启动直接失败并退出。请独立备份，详见 [受管凭据资源](CREDENTIAL_RESOURCES.md)。 |
| `DOOPS_GATEWAY_SECRET_KEY_PREVIOUS` | 仅主密钥轮换期 | 空 | 旧的 32+ 字节主密钥（不能与 `DOOPS_GATEWAY_SECRET_KEY` 相同） | 仅用于 `doops-gateway secret-key rotate` 原地重加密与过渡回读；轮换全部密文完成后应从 `/etc/doops-gateway.env` 删除并重启。 |

### 2.3 Agent 注册认证与凭据下发策略

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_REQUIRE_AGENT_ENROLLMENT` | 否 | `1`（默认严格注册） | `1`/`true`/`yes`/`on` 或 `0`/`false`/`no`/`off` | **主开关（对应 `-require-agent-enrollment`）**。默认要求所有 Agent 预先通过 `doops-gateway enroll create` 获取目标专属密钥，未携带密钥或密钥错配一律返回 `401 agent_enrollment_auth_failed`。显式设为 `0` 才进入迁移期开放注册。 |
| `DOOPS_REQUIRE_ENROLLED_CREDENTIAL_DELIVERY` | 否 | `0`（跟随主开关） | `1`/`true`/`yes`/`on` 或 `0`/`false`/`no`/`off` | **细粒度凭据门禁（对应 `-require-enrolled-credential-delivery`）**。仅在显式开放注册模式下有意义：设为 `1` 时仍允许无密钥新 Agent 连入执行命令，但拒绝向其自动投递或物化/导入任何模型与受管凭据（显式用凭据报 `409 credential_target_unenrolled`）。非法值或与 `-allow-unenrolled-credential-delivery` 冲突时拒绝启动。 |
| `DOOPS_ALLOW_OPEN_AGENT_REGISTRATION` | 否（兼容旧变量） | `0` | `1`/`true`/`yes`/`on` 或 `0`/`false`/`no`/`off` | 历史兼容开关（对应 `-allow-open-agent-registration`）。仅用于迁移期显式开启开放注册。 |
| `DOOPS_ALLOW_UNENROLLED_CREDENTIAL_DELIVERY` | 否（兼容旧变量） | `0` | `1`/`true`/`yes`/`on` 或 `0`/`false`/`no`/`off` | 历史兼容开关。严格注册模式下始终禁止向未登记会话下发凭据。 |
| `DOOPS_SSH_SCRIPT_TRANSPORT` | 否 | `auto` | `auto` \| `sftp` \| `stdin` \| `legacy` | 控制 Gateway 受管 SSH 巡检脚本的下发方式：`auto`（默认）在目标中继 Agent 具备 `sshSftpExec` 时优先通过纯 Go SFTP 上传到具名目录后执行 `exec sh <path>`，若远端禁用 SFTP 或目录只读则无缝回退 `ssh_stdin`（加密信道 `stdin` 直传），老 Agent 自动回退旧编码模式；`sftp` 强制仅用 SFTP 落地（不可用时直接报错）；`stdin` 跳过 SFTP 直接走加密 `stdin`；`legacy` 强制旧编码通道。 |
| `DOOPS_SSH_STAGE_DIR` | 否 | 空（自动解析远端 `$HOME/.doops/skills`） | 干净绝对路径（如 `/var/lib/doops/skills`） | SFTP 落地执行模式下指定远端脚本落盘基础目录，便于按固定路径与 SHA256 在目标机 EDR 中统一加白。 |
| `DOOPS_SSH_STAGE_CLEANUP` | 否 | `true` | `true`/`1` \| `false`/`0` | SFTP 落地执行结束后是否自动删除本次落盘文件与运行子目录；设为 `false` 时按内容哈希目录（`<slug>/<sha12>`）保留脚本以便 EDR 按固定路径 + 哈希复用白名单。 |

### 2.4 对象存储（COS / S3 兼容，用于工作区快照与审计/库归档）

工作区 `push`/`pull` 默认走 COS 快照，以及 `doops-gateway audit export` / `store backup` 的远程分片归档均读取以下 5 项；五项须成套配置，缺失时对应 COS 路径返回明确配置错误，不静默泄露或回退：

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_COS_ENDPOINT` | 启用 COS 时必填 | 空 | HTTPS S3/COS 端点 URL，如 `https://cos.ap-shanghai.myqcloud.com` | S3 兼容对象存储接入点；生产环境须使用 HTTPS。 |
| `DOOPS_COS_REGION` | 启用 COS 时必填 | 空 | 区域标识，如 `ap-shanghai` | 对象存储签名区域。 |
| `DOOPS_COS_BUCKET` | 启用 COS 时必填 | 空 | 存储桶名称，如 `doops-artifacts-example` | 工作区快照、审计归档与库备份写入的目标桶。 |
| `DOOPS_COS_ACCESS_KEY_ID` | 启用 COS 时必填 | 空 | 最小权限访问密钥 ID | 仅授予目标桶读写/分片上传权限，禁止使用主账号根密钥。 |
| `DOOPS_COS_SECRET_ACCESS_KEY` | 启用 COS 时必填 | 空 | 对应访问密钥 Secret | 仅留存在 `/etc/doops-gateway.env`（`0600`），严禁写入日志、代码或 Agent 环境。 |
| `DOOPS_COS_FORCE_PATH_STYLE` | 否 | `false` | `true` \| `false`（或 `1` / `0`） | 读自 `backend/agent/internal/server/cos_rpc.go`。默认 `false`（Virtual-Host 模式，兼容腾讯云 COS / AWS S3）；对接自建 MinIO 等未配置 `MINIO_DOMAIN` 的 S3 兼容存储时设为 `true` 启用 Path-Style 寻址。 |
| `DOOPS_COS_ALLOW_INSECURE_HTTP` | 否 | `false` | `true` \| `false`（或 `1` / `0`） | 读自 `backend/agent/internal/server/cos_rpc.go`。默认 `false` 强制 `https://`；仅当对接同集群内部 MinIO（`.svc` / `.svc.cluster.local` / 私网 IP / `localhost`）时可显式设为 `true`，公网明文 `http://` 端点始终拒绝。开启私网 `http://` 时，Gateway 会自动通过 `/v1/cos/object` HMAC 签名流式代理对外提供下载与大文件上传，无需单独暴露 MinIO Ingress。 |
| `DOOPS_COS_RELAY_ALWAYS` | 否 | `false` | `true` \| `false`（或 `1` / `0`） | 读自 `backend/agent/internal/server/cos_relay_http.go`。默认仅在 `DOOPS_COS_ENDPOINT` 为私网 `http://` 时自动走 `/v1/cos/object` 代理；设为 `true` 时对 `https://` 对象存储也强制经 Gateway 流式代理（适用于外层 WAF 或内网隔离环境）。 |
| `DOOPS_COS_RELAY_BASE_URL` | 否 | 自动从客户端请求头推导 | `https://<gateway-host>` | 读自 `backend/agent/internal/server/cos_relay_http.go`。显式覆盖 `/v1/cos/object` 签名代理 URL 的外部基础地址；省略时自动从客户端请求的 `X-Forwarded-Proto` / `X-Forwarded-Host`（或 `DOOPS_PUBLIC_URL`）推导。 |

### 2.5 Web 控制台联动与 WebSocket 安全

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_CONSOLE_FORWARD_SECRET` | Web 反代登录限流时必填 | 空 | 高熵共享随机串（须与 Web 控制台侧完全一致，不可作为 CLI flag 传入） | 校验 Web 控制台代理附带的 `X-DoOps-Client-IP` / `X-DoOps-Client-IP-Signature` HMAC 签名（Web 侧在签名前会将 IPv4 映射 IPv6 `::ffff:` 与完整 IPv6 规范化为 RFC 5952 形式），确保审计与限流记录真实浏览器来源 IP。未配置时忽略转发头、回退代理头或直接对端 IP。 |
| `DOOPS_GATEWAY_TRUSTED_PROXY_CIDRS` | 否（生产建议显式收敛） | 空（默认信任回环与 RFC1918/ULA 私网对端） | 逗号分隔的 CIDR 或精确 IP，如 `10.42.0.0/16,127.0.0.1/32` | 读自 `gateway/internal/server/login_limit.go`。限定哪些上游反向代理/Ingress 对端 IP 允许提供 `X-Forwarded-For` / `X-Real-IP`。显式配置后，不在白名单内的同网段 Pod 或私网主机无法伪造来源 IP。 |
| `DOOPS_GATEWAY_TRUSTED_PROXY_HOPS` | 否 | `1`（配合可信代理使用） | 整数 `0..16`（`0` 忽略代理头，`1` 单层 Nginx/Ingress，`2` CDN + Ingress） | 读自 `gateway/internal/server/login_limit.go`。指定 Gateway 前方的可信代理层数，从 `X-Forwarded-For` 右侧剥离第 N 跳作为真实客户端 IP（仅当 `X-Forwarded-For` 缺失且为 `1` 跳时回退 `X-Real-IP`）。设为 `0` 时始终使用直接对端 `RemoteAddr`。 |
| `DOOPS_ALLOWED_WS_ORIGINS` | 反向代理跨端口/多域名时配置 | 空（仅允许与请求 `Host` 同主机同端口） | 逗号分隔的来源列表，如 `https://console.example.com,https://doops.example.com:8443` | 浏览器访问 Gateway WebSocket（含 `/v1/rpc` 与 `/v1/terminal/ws`）时的 `Origin` 白名单（非浏览器客户端不带 `Origin` 默认放行；直连 TLS 拒绝明文 `http://` 降级来源）。 |
| `DOOPS_ALLOW_ALL_WS_ORIGINS` | 仅本地开发 | `0` | `1`（放开所有 `Origin`） | **仅限本地调试**，生产环境禁止开启。 |
| `DOOPS_TERMINAL_AI_REDACTION` | 否 | `redact` | `redact` \| `audit` \| `off` | 控制 `POST /v1/terminal/ai` 发往上游模型的终端上下文与提问正文自动脱敏策略。默认 `redact`（对 PEM 私钥、Authorization/Bearer、JWT、云厂商密钥、凭据 URL 等替换为 `[REDACTED]`，绝不阻断正常 AI 使用）；设为 `audit` 或 `off` 时跳过出站正文替换（受管 `modelProvider` 凭据本身始终严格隔离不回传）。 |
| `DOOPS_PROMPT_REDACTION` | 否 | 空（回退 `DOOPS_TERMINAL_AI_REDACTION`，再默认 `redact`） | `redact` \| `audit` \| `off` | 读自 `backend/agent/internal/server/redaction.go`。优先于 `DOOPS_TERMINAL_AI_REDACTION`，决定发往 doagent 的用户提示词是否做同样的秘密替换。未设置时沿用终端 AI 脱敏变量；两者都空则为 `redact`。`audit` 与 `off` 都不改写正文。 |
| `DOOPS_TERMINAL_AI_MAX_TOKENS` | 否 | 空（普通模型 `2048`，reasoning/thinking 模型 `4096`） | 正整数 | 读自 `backend/agent/internal/server/terminal_ai_http.go`。覆盖终端 AI 出站请求的输出 token 预算。非法或非正数时忽略并使用按模型区分的默认值。reasoning 模型写入 `max_completion_tokens` 且不传 `temperature`。 |
| `DOOPS_TERMINAL_AI_RATE_PER_MINUTE` | 否 | `30` | 非负整数；`0` 关闭 | 读自 `backend/agent/internal/server/terminal_ai_http.go`。按用户做进程内 HTTP 突发限流，超限返回 `429` 与 `Retry-After`。非法值回退默认 `30`。这不是已退役的执行配额控制面。 |
| `DOOPS_MODEL_ALLOWED_CIDRS` | 否 | 空 | 逗号分隔的 CIDR 或单个 IP | 读自 `backend/agent/internal/server/terminal_ai_ssrf.go`。允许终端 AI 出站访问解析到私网、ULA 或回环的模型地址。公网地址默认可达。云元数据地址只有写明单主机（`/32` 或 `/128` 或精确 IP）才放行，宽网段不能放开它们。 |
| `DOOPS_MODEL_ALLOWED_HOSTS` | 否 | 空 | 逗号分隔的主机名或 `*.后缀` | 读自 `backend/agent/internal/server/terminal_ai_ssrf.go`。允许列出的自建模型域名解析到私网、ULA 或回环。不放行 link-local、未指定地址和组播，也不替代云元数据的单主机限制。`*` 与 `*.` 被忽略。 |
| `DOOPS_SYSTEM_PROMPT_PATH` | 否 | 空（依次尝试 `/app/skills/system_prompt.md`、技能根目录下的 `system_prompt.md`、`/app/self-docs/agent/skills/system_prompt.md`） | 可读的 Markdown 文件路径 | 读自 `backend/agent/internal/server/doagent_prompt.go`。指定 doagent 系统提示词文件。设置后优先读取该路径；读不到再按内置候选路径查找，都不存在时使用空提示词。 |
| `DOOPS_MONITOR_AI_MODEL` | 否 | 空（沿用目标 Agent 默认模型） | 模型标识字符串 | 读自 `backend/agent/internal/server/monitor_ai_analysis.go`。可选指定自动巡检 Stage-2 批次研判调用的模型名，并将该值回填至 `ai_analysis.model`。未设置时由目标 Agent 当前默认模型决定。 |

### 2.6 巡检留存、目标资源同步与宿主机诊断

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_MONITOR_ARTIFACT_RETENTION_DAYS` | 否 | `30` | 正整数（天） | File-First 巡检产物目录与记录保留天数；非法/非正整数记日志告警并回退默认值 `30`。 |
| `DOOPS_MONITOR_METRIC_RETENTION_DAYS` | 否 | `90` | 正整数（天） | `inspection_metric_points` 趋势指标保留天数（通常大于产物保留期，保证曲线连续）。 |
| `DOOPS_MONITOR_ARTIFACT_KEEP_RUNS` | 否 | `50` | 正整数（条） | 每个定时巡检计划至少保留最近 N 次运行产物，不受过期天数影响。 |
| `DOOPS_AGENT_RESOURCE_MISS_THRESHOLD` | 否 | `3` | 整数 `1..10000` | 目标资源同步连续缺失多少次完整观测后标记为失联/清理。非法值导致同步事务报错 `invalid DOOPS_AGENT_RESOURCE_MISS_THRESHOLD`。 |

### 2.7 Edge 隧道限额与缓冲（仅启用 `-edge-listen` 时生效）

默认 `-edge-listen` 为空（Edge 隧道关闭），详见 [Edge 隧道设计](design/DOOPS_EDGE_TUNNEL.md)：

| 变量 | 默认值 | 合法取值 | 说明 |
| --- | --- | --- | --- |
| `DOOPS_EDGE_FRAME_BYTES` | `32768`（32 KiB） | 正整数（字节） | 单个 Edge 二进制帧最大载荷字节数。 |
| `DOOPS_EDGE_HELLO_BYTES` | `4096`（4 KiB） | 正整数（字节） | TLS ClientHello SNI 嗅探最大缓存字节数。 |
| `DOOPS_EDGE_CONN_QUEUE` | `8` | 正整数 | 单条 Edge 连接发送队列深度。 |
| `DOOPS_EDGE_QUANTUM` | `2` | 正整数 | Edge 调度器轮询配额（每轮连续发送帧数）。 |
| `DOOPS_EDGE_MEM_BUDGET` | `536870912`（512 MiB） | 正整数（字节） | Edge 缓冲全局内存上限（75% 暂停、40% 恢复背压）。 |
| `DOOPS_EDGE_MAX_CONNS` | `4096` | 正整数 | Edge 监听器全局最大并发连接数。 |
| `DOOPS_EDGE_MAX_CONNS_PER_IP` | `64` | 正整数 | 单客户端 IP 最大并发 Edge 连接数。 |

### 2.8 Gateway 侧运行时超时与保留窗口（启动即校验，非法值 fatal）

以下全部变量均为 Go duration 字符串（如 `90s`、`15m`、`24h`、`336h`），仅在进程启动时读取一次并做范围与不等式校验；精确范围与不等式以 [运行时超时与限额](RUNTIME_LIMITS.md) 为唯一权威源：

| 变量 | 默认值 | 简要说明 |
| --- | --- | --- |
| `DOOPS_AGENT_LEASE` | `90s` | Agent 租约上限（心跳 ping 周期 = 租约 / 3） |
| `DOOPS_AGENT_HEARTBEAT_FLUSH` | `30s` | Agent 心跳批量写库周期（须 `≤ DOOPS_AGENT_LEASE / 3`） |
| `DOOPS_OPERATION_TIMEOUT` | `60m` | 单个转发操作上限（`-operation-timeout` 默认值） |
| `DOOPS_DETACHED_TASK_TIMEOUT` | `24h` | 分离式后台任务生存期（`-detached-task-timeout` 默认值） |
| `DOOPS_TARGET_QUEUE_TIMEOUT` | `10m` | 忙目标排队等待上限（`-target-queue-timeout` 默认值） |
| `DOOPS_TARGET_RECONNECT_GRACE` | `10s` | RPC/内部调用等待 Agent 重连宽限（`-target-reconnect-grace` 默认值） |
| `DOOPS_SHUTDOWN_DRAIN_TIMEOUT` | `2m` | 收到 `SIGTERM`/`SIGINT` 后等待在途操作排空上限（`-shutdown-drain-timeout` 默认值） |
| `DOOPS_HTTP_SHUTDOWN_TIMEOUT` | `10s` | 排空完成后关闭 HTTP 连接的超时预算 |
| `DOOPS_HTTP_READ_HEADER_TIMEOUT` | `10s` | Gateway HTTP 请求头读取超时 |
| `DOOPS_HTTP_IDLE_TIMEOUT` | `2m` | Gateway HTTP keep-alive 空闲连接超时 |
| `DOOPS_EXECUTION_RESUME_GRACE` | `60s` | 断线续接记录未落定时等待 Agent 恢复的宽限 |
| `DOOPS_EXECUTION_RESUME_WAIT_MAX` | `5s` | 单次 `GET /v1/executions/<id>?wait_ms=N` 长轮询阻塞硬顶 |
| `DOOPS_EXECUTION_RESUME_TTL` | `30m` | Gateway 侧终态执行记录可寻址保留时长 |
| `DOOPS_CREDENTIAL_DELIVERY_TIMEOUT` | `3m` | Agent 连入后模型与镜像仓库凭据投递等待上限 |
| `DOOPS_MONITOR_TICK` | `15s` | 定时巡检计划扫描周期（`-monitor-tick` 默认值；flag 传 `0` 禁用） |
| `DOOPS_MONITOR_RETENTION_MIN_INTERVAL` | `15m` | 巡检产物自动清理触发节流间隔 |
| `DOOPS_AUDIT_RETENTION_INTERVAL` | `6h` | 审计保留清理巡检周期（保留天数由 `-audit-retention` 决定） |
| `DOOPS_EXPIRED_TOKEN_SWEEP_INTERVAL` | `6h` | 过期登录 Token 定期清理周期 |
| `DOOPS_OFFLINE_REAPER_INTERVAL` | `1h` | 离线实例清理巡检周期 |
| `DOOPS_OFFLINE_INSTANCE_RETENTION` | `336h`（14 天） | 离线实例在 `agent_status` 中的保留窗口 |
| `DOOPS_PLATFORM_LOAD_SAMPLE_RETENTION` | `720h`（30 天） | `platform_load_samples` 平台负载采样保留窗口 |
| `DOOPS_AUDIT_PURGE_BATCH_PAUSE` | `100ms` | 审计分批清理批间暂停，降低数据库写锁竞争 |
| `DOOPS_EDGE_WRITE_STALL` | `30s` | Edge 隧道单连接无写进展挂起阈值（兼容裸秒） |
| `DOOPS_EDGE_CONN_ID_QUARANTINE` | `30s` | Edge 已释放 `conn_id` 隔离冷却期（兼容裸秒） |
| `DOOPS_EDGE_HELLO_TIMEOUT` | `5s` | Edge TLS ClientHello 握手读取死线（兼容裸秒） |

### AMP Web 统一登录与角色权限同步（可选插件）

Gateway 的 `DOOPS_AMP_AUTH_CONFIG` 指向只读 JSON 配置文件（模板见 `backend/deploy/amp/doops/amp-auth.example.json`，AMP 侧权限声明模板见 `backend/deploy/amp/doops/authz/`）。未配置时 AMP 登录插件默认关闭，现有本地账号密码登录与访问令牌完全不变。

部署时可按需组合以下 3 组模式：

- **`local_login_mode`（本地密码登录共存策略）**：
  - `admin_only`（默认推荐）：Web 主入口切换为 AMP 统一登录，本地密码登录仅保留应急平台管理员账号；
  - `all`：AMP 登录与本地账号密码登录并行开放；
  - `disabled`：完全关闭本地密码登录（CLI/CI PAT 令牌不受影响）。
- **`target_grant_mode`（目标授权同步模式）**：
  - `local`（默认）：AMP 负责准入与 `is_admin` 实时同步，目标授权 `(cluster, instance)` 由 DoOps 管理员本地分配；
  - `amp_sync`：每次 AMP 登录时，将 AMP `RESOURCE` Scope（`operator=IN`，值格式 `cluster/instance`、`cluster/*` 或 `*/*`）幂等对账同步到 DoOps 目标授权（新增缺失授权、回收已撤销授权）。
- **`user_provisioning_mode`（用户建档模式）**：
  - `jit`（默认）：按 AMP 裸 `unionId`（加可选 `username_prefix`，默认 `amp:`）首次登录自动创建无密码本地映射账号；
  - `existing_only`：仅允许匹配 DoOps 已预建的本地账号，未建档返回 `403 amp_user_not_provisioned`。

### DoApp 私网接入

Gateway 的 `DOOPS_DOAPP_CONFIG` 指向只读 JSON 配置文件。未配置时交付功能关闭，存量 Nginx 运维与临时预览仍可独立运行。Gateway 启动时读取配对和证书，轮换后须重启。配置错误或证书校验失败会中止交付。网站插件的控制台显示开关只影响入口可见性，停止交付需停用私网连接配置。

```json
{
  "url": "https://portal-plugin.internal.example:9443",
  "connection": "campus",
  "caFile": "/run/secrets/doapp/server-ca.pem",
  "certFile": "/run/secrets/doapp/client.crt",
  "keyFile": "/run/secrets/doapp/client.key",
  "origins": [
    {
      "cluster": "dev",
      "instance": "local",
      "targetRef": "campus-test",
      "businessSystemRef": "teaching",
      "originId": "course-web",
      "domain": "course.example.test"
    }
  ]
}
```

- 每个 Gateway 配置一个 DoApp 私网 HTTPS 入口，只填协议、主机、可选端口。使用独立的客户端证书和私钥文件，在 DoApp 侧登记对应证书指纹与 `connection`。不得复用隧道预览密钥、用户令牌或管理员凭据。服务端证书必须由 `caFile` 的信任根签发并覆盖请求主机。
- `targetRef` 只映射一个实际的 `cluster`、`instance` 组合。两端配置相同的 `targetRef` 和 `businessSystemRef`，后者必须是当前在役业务系统的资产编号。系统须在该目标有已核验的部署或明确绑定的站点。Kubernetes 还要求交付的命名空间与部署记录相符。
- `originId` 在连接内唯一，历史编号不得分配给其他系统。可选的 `domain` 必须为小写、唯一且已登记到该目标与系统，供控制台识别已接管的网站。交付时仍须单独核对真实源站。
- Gateway 不主动轮询。停用配对或归档业务系统前，先在 [DoApp 接入接口](DOOPS_API_GUIDE.md#doapp-接入) 读取回执、撤回候选，并在 DoApp 处理仍在运行的站点。断开连接不会关闭在用站点，也无法即时撤销已发送的候选。

---

## 3. Agent 节点环境变量（`doops-agent`）

对应模板：`backend/deploy/config/doops-agent.env.example` 与 Helm Chart `backend/deploy/helm/doops-agent/values.yaml`。

### 3.1 隧道身份、注册密钥与集群连接

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_GATEWAY_URL` | Helm/容器模板使用 | 空 | `https://gateway.example.com`（本地回环可 `http://127.0.0.1:42222`） | Helm `templates/deployment.yaml` 将其传给 `-gateway-url`。**注意**：直接运行裸二进制 `doops-agent` 时须显式传 `-gateway-url` 参数。 |
| `DOOPS_GATEWAY_CLUSTER` | Helm/容器模板必填 | 空 | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` | 目标所属集群标识；同时被自升级预检与 DoSql 资产上下文读取。直接运行裸二进制须显式传 `-cluster`。 |
| `DOOPS_GATEWAY_INSTANCE` | Helm/容器模板必填 | 空 | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` | 集群内唯一实例标识；同一 `cluster/instance` 不可被两台机器同时复用。直接运行裸二进制须显式传 `-instance`。 |
| `DOOPS_CLUSTER` | 否（兼容别名） | 空（回退 `DOOPS_GATEWAY_CLUSTER`） | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` | Agent 所属集群标识的兼容环境变量名（供 SSH 连接池池键隔离等运行时上下文回退读取）。 |
| `DOOPS_INSTANCE` | 否（兼容别名） | 空（回退 `DOOPS_GATEWAY_INSTANCE`） | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` | Agent 实例标识的兼容环境变量名（供 SSH 连接池池键隔离等运行时上下文回退读取）。 |
| `DOOPS_AGENT_ENROLL_TOKEN_FILE` | 否 | 空 | 只读文件路径 | `-enroll-token-file` 优先于该变量。两者都未指定时读取约定路径 `/run/secrets/doops-enrollment/token`。Helm 通过 `gateway.enrollmentTokenSecret` 将文件挂载为 `0400`。显式指定的文件缺失、已选文件不可读或内容为空时，Agent 启动失败。 |
| `DOOPS_AGENT_ENROLL_TOKEN` | 否 | 空 | 由 `doops-gateway enroll create` 签发 | 只用于未配置文件且约定路径不存在的独立部署。严格模式或已确认注册的目标必须提供有效注册令牌。禁止将令牌写入命令行参数或日志。 |
| `DOOPS_ALLOW_INSECURE_GATEWAY` | 否（仅开发） | `0` | `1`（放开非回环明文 `http://`/`ws://` Gateway） | 默认仅允许 `https://`/`wss://` 及回环地址 `127.0.0.1`/`localhost`；生产环境严禁设为 `1`。 |
| `DOOPS_KUBECONFIG_SOURCE` | 否（容器入口） | `mounted` | `mounted` \| `serviceAccount` | 由 `sandbox-entrypoint.sh` 读取（对应 Helm `kubeconfig.source`）：`mounted` 使用挂载的 `/root/.kube/config`；`serviceAccount` 使用 Pod 专用 ServiceAccount 短期投射 Token（拒绝 `default` SA）。 |

### 3.2 反向代理与命令安全过滤

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_PROXY_ALLOW_HOSTS` | 使用公网代理时必填 | 空（拒绝所有上游） | 逗号分隔的精确上游主机名，如 `127.0.0.1,internal.example.com` | Agent 侧公网网站代理出站主机名白名单（对应 Helm `proxy.allowedHosts`）；默认空值拒绝全部代理出站，且不跟随重定向。 |
| `DOOPS_COMMAND_POLICY_FILE` | 否 | 空（仅内置结构化规则） | JSON 策略文件绝对路径（上限 1 MiB） | 加载额外的结构化 argv AST 拒绝策略，详见 [双层命令过滤](design/COMMAND_FILTER.md)。**Fail-closed**：文件不存在、超大、语法错误或规则名冲突时拒绝执行命令，绝不静默降级。 |
| `DOOPS_K8S_READONLY` | 否 | 空（关闭） | `1` 启用 | 显式启用 `dispatcher` 层的 `kubectl`/`helm` 严格只读动词白名单（接入 Gateway 并完成 `guardPolicySync` 同步后以 Gateway 统一策略为准；离线/单机模式生效）。 |
| `DOOPS_ENABLED_GUARDS` | 否（连入 Gateway 后已弃用，由 Gateway 统一策略接管） | 空（默认开放，仅开启 `deny_rm_root_filesystem`） | 逗号分隔的内置规则 ID：`deny_rm_root_filesystem`、`deny_k8s_secret_read`、`deny_credential_file_read`、`agent_self_install_confirm`、`deny_k8s_mutation_in_readonly` | 读自 `agent/pkg/dispatcher/guard_policy.go`。未接入 Gateway 或单机测试时的默认基线覆盖；一旦 Agent 连入 Gateway 并收到 `agent/guard_policy/apply` 策略快照，统一由 Gateway 控制台「内置安全拦截策略」作为唯一配置源接管（同时打印一次弃用提示）。 |
| `DOOPS_DISABLED_GUARDS` | 否（连入 Gateway 后已弃用，由 Gateway 统一策略接管） | 空 | 逗号分隔的内置规则 ID（同上，或 `all`） | 读自 `agent/pkg/dispatcher/guard_policy.go`。未接入 Gateway 时显式关闭内置命令拦截规则；接入 Gateway 后以 Gateway 下发的统一策略快照为准。 |
| `DOOPS_GUARD_SOCKET_REQUIRED` | 否（受管 `do-agent` 自动注入 `1`） | `0`（单机兼容） | `1` 强制经由 `guard.sock` 校验 | 读自 `agent/pkg/dispatcher/policy_sync.go`。设为 `1` 时，`/app/doops-shell` 必须通过 `doops-agent` 内存中的 `0600` `guard.sock` 完成统一策略校验，socket 不可达时 fail-closed 拒绝执行，避免回退至未同步的环境变量策略。 |
| `DOOPS_REQUIRE_READONLY_ASK_GUARD` | 否 | `0`（向后兼容旧 Agent） | `1` 强制要求 | 读自 `agent/pkg/agentserver/readonly_exec_broker.go`。Gateway 侧设为 `1` 时，若目标 Agent 未上报 `readonlyAskGuard v1` 能力则 fail-closed 拒绝只读 `doops ask` 会话，避免降级到不支持服务端只读门禁的旧版 Agent。 |
| `DOOPS_REQUIRE_SKILL_APPLY_FLAG` | 否 | `0`（向后兼容旧客户端） | `1` 强制要求 | 读自 `agent/pkg/agentserver/skill_exec_broker.go`。设为 `1` 时，调用声明为 apply-only 的云上 Skill 脚本必须显式携带 `--apply`（`apply=true`），缺省调用以 `403 skill_exec_apply_required` 拒绝。 |
| `DOOPS_SSH_HOSTKEY_DEFAULT` | 否 | 空（`legacy_unset`，仅记录指纹诊断日志不阻断） | `tofu-warn` \| `accept-new` | 读自 `agent/pkg/agentserver/ssh_hostkey.go`。控制未显式指定 SSH `StrictHostKeyChecking` 时的默认主机密钥策略：`tofu-warn` 首次信任并在指纹变更时告警，`accept-new` 首次信任并在变更时严格拒绝。 |
| `DOOPS_AGENT_SELF_INSTALL_GUARD` | 否 | `0`（关闭） | `1` 启用 | 读自 `agent/pkg/dispatcher/self_install_guard.go`。按需在 `/app/doops-shell` 执行前按 Shell AST 拦截未获临时测试确认的容器本地包安装（`apt`/`apk`/`yum`/`dnf`/`pip`/`npm`/`go install`/`cargo install` 与 `curl\|wget ... \| sh`）；默认关闭，可通过控制面「内置安全拦截策略」开关或显式设 `1` 启用。 |
| `DOOPS_AGENT_SELF_INSTALL_STATE_DIR` | 否 | `/tmp/.doops-agent-self-install-confirm` | 目录路径 | 读自 `agent/pkg/dispatcher/self_install_guard.go`。存放 `doops-agent` 暴露的只读 Unix Domain Socket（`guard.sock`，`0600`），供 `/app/doops-shell` 查询当前会话是否已在内存中获得用户明确的临时测试确认（无写入接口、不依赖环境变量密钥）。 |
| `DOOPS_K8S_MCP_BIN` | 否 | `/usr/local/bin/kubernetes-mcp-server` | 二进制绝对路径 | 覆盖内嵌开源 Red Hat `containers/kubernetes-mcp-server` 只读 MCP 二进制路径（与 `DOOPS_K8S_MCP_CONFIG` 同时存在时自动挂载至 `doagent`）。 |
| `DOOPS_K8S_MCP_CONFIG` | 否 | `/app/config/kubernetes-mcp-server.toml` | TOML 配置文件路径 | 覆盖开源 `kubernetes-mcp-server` 只读配置文件路径（`read_only = true`，默认遵循集群 RBAC 控制资源读取，需要禁用特定资源时可通过自定义 TOML 覆盖）。 |
| `DOOPS_COMMAND_DENY_RULES` | 否 | 空（仅内置正则规则） | JSON 数组：`[{"name":"...","match":"...","hint":"..."}]` | 追加正则兜底命令拦截规则（对应 Helm `commandDenyRules`）；格式错误、正则非法或规则名冲突时 fail-closed 报错。 |

### 3.3 工作区、知识库、Skill、DoSql 与宿主诊断目录

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_WORKSPACE_ROOT` | 否 | `/root/ws` | 目录路径 | Agent 会话工作区根目录（每个 session 对应 `<root>/<session>`）。 |
| `DOOPS_DATA_DIR` | 否（生产建议配 PVC） | `/data/doops` | 非根绝对路径 | Agent 统一持久化数据根目录（对应 Helm `persistence.mountPath`）；相对路径或 `/` 将被拒绝。 |
| `DOOPS_FILE_LIBRARY_ROOT` | 否 | `<DOOPS_DATA_DIR>/files`（默认 `/data/doops/files`） | 非根绝对路径 | Agent 跨会话持久化文件库根目录（存放 `knowledge/`、`security-reports/{host,code,web}/`、`exports/`、`shared/` 等真实文件，不入库）；相对路径或 `/` 将被拒绝。 |
| `DOOPS_INVENTORY_SEARCH_SOCK` | 否 | `<DOOPS_WORKSPACE_ROOT>/.inventory-search.sock`（路径超 95 字节自动回退 `/tmp/doops-inv-<hash>.sock`） | Unix Domain Socket 路径 | Agent 本地 `0600` 权限全局资产只读检索代理 Socket，仅转发会话绑定临时令牌至 Gateway `gateway/inventory/search`。 |
| `DOOPS_AGENT_SKILLS_ROOT` | 否 | `/root/.agent/skills` | 目录路径 | Gateway 同步下发的平台/自定义 Skill 在 Agent 内的落盘根目录。 |

### 3.4 传输体积与消息上限

| 变量 | 默认值 | 合法取值 | 说明 |
| --- | --- | --- | --- |
| `DOOPS_MAX_WORKSPACE_UPLOAD_BYTES` | `536870912`（512 MiB） | 正整数（字节） | 单次工作区上传/同步体积上限。 |
| `DOOPS_MAX_FILE_READ_BYTES` | `1048576`（1 MiB） | 正整数（字节） | `doops read` 单文件读取上限。 |
| `DOOPS_MAX_FILE_WRITE_BYTES` | `16777216`（16 MiB） | 正整数（字节） | `doops write` 单文件写入上限。 |
| `DOOPS_WORKSPACE_PULL_CHUNK_BYTES` | `524288`（512 KiB） | 正整数（字节） | `doops pull --storage gateway` 分块拉取单块字节数。 |
| `DOOPS_MAX_WS_MESSAGE_BYTES` | `67108864`（64 MiB） | 正整数（字节） | Gateway ↔ Agent 与 Client RPC WebSocket 单条消息字节上限（两侧须匹配，可容纳单轮最高 40 MiB 原始附件 Base64 编码帧）。 |
| `DOOPS_MEMORY_LIMIT_MIB` | 自动（cgroup v2/v1 × 80%，钳制于 `128 MiB..8 GiB`） | 正整数 `≥ 64`（MiB） | Agent 进程软内存上限（`GOMEMLIMIT` 未显式设置时生效）；设为 `< 64` 或非法值记告警并回退 cgroup 自动探测，绝不阻断启动。 |
| `DOOPS_SSH_KEEPALIVE` | `tcp` | `off` \| `tcp` \| `ssh` | Agent 纯 Go SSH 拨号保活模式：默认 `tcp` 开启 OS 级 TCP KeepAlive（Idle 20s / Interval 10s / Count 3，不向堡垒机发额外 SSH 全局请求）；`ssh` 叠加 Single-Flight `keepalive@openssh.com` 并支持不支持心跳的堡垒机自动降级；`off` 关闭保活。 |
| `DOOPS_SSH_POOL` | `off` | `off` \| `on`（兼容 `1`/`true`） | 单会话内空闲 SSH 连接池（默认关闭）；开启后按 9 元组 SHA-256 池键隔离复用非交互 SSH 连接，内存零明文缓存，凭据吊销或提升时由 Gateway 触发 `doops_ssh_pool_evict` 立即驱逐。 |
| `DOOPS_IMAGE_SCAN_BUDGET_SECONDS` | `58` | 正数（秒） | `image-registry-discovery` 镜像与 Harbor 自动发现脚本软时间预算上限。 |
| `DOOPS_IMAGE_MAX_REPOS_PER_REGISTRY` | `2000` | 正整数 | `image-registry-discovery` 单个 Harbor / Registry 最多拉取的仓库条数上限。 |

### 3.5 AI 引擎（`doagent`）与工具集成覆盖

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DO_AGENT_PORT` | `9000` | 容器内 `do-agent acp-http` 监听端口（仅监听回环，勿暴露公网）。 |
| `DO_AGENT_URL` | `http://127.0.0.1:<DO_AGENT_PORT>` | Agent 访问内部 `doagent` ACP HTTP 服务的完整地址；自定义时须与 `DO_AGENT_PORT` 一致。 |
| `DO_AGENT_BASH_METADATA_HEADER` | 容器入口默认 `1`（裸跑默认 `0`） | 设为 `1`/`true` 时，为 `Bash` 工具返回统一前置 `[exit_code=N \| utc=... \| cst=+08:00]` 结构化元数据头，防止模型误读非零退出码或混算 UTC/东八区时间。 |
| `DO_AGENT_LONG_SESSION_CHECKPOINT_TURNS` | `20` | 顶层工具循环每隔多少轮（或在一次中段上下文压缩后）自动刷新单条非堆叠反确认偏误检查点（`0` 关闭）。 |
| `DO_AGENT_MAX_SUBAGENTS_PER_RUN` | `12` | 单次顶层会话允许派生的只读子 Agent 总次数上限（`0` 关闭），防止异常循环反复派生子助手。 |
| `DO_AGENT_ROLE_MODEL_OPS_EXPLORER` | 空（沿用主会话模型） | 可选只读子 Agent `ops-explorer` 的模型路由覆盖（模型中立，支持 `settings.json` 中已配置的模型别名或 `provider/model`；配置不可用时安全回退主会话模型，详见 [MODEL_STANDARDS.md](MODEL_STANDARDS.md)）。 |
| `DO_AGENT_ROLE_MODEL_OPS_VERIFIER` | 空（沿用主会话模型） | 可选只读独立核验子 Agent `ops-verifier` 的模型路由覆盖（行为同上，不可用时安全回退主会话模型）。 |
| `KUBECTL` | `kubectl` | 覆盖 Agent 调用 `kubectl` 的二进制路径。 |
| `DOOPS_TUNNEL_GATEWAY_URL` | 空 | 统一 `tunnel-gateway` 控制面地址（如 `http://tunnel-gateway.doops.svc.cluster.local:8095`），启用后支持 L7 在线端口预览与 L4 SNI 边缘路由管理。 |
| `DOOPS_TUNNEL_GATEWAY_SECRET` | 空 | DoOps Gateway 访问 `tunnel-gateway` 控制面的共享密钥（仅服务端使用，绝不返回客户端）。 |
| `DOOPS_TUNNEL_AGENT_TOKEN_FILE` | 空 | 预览令牌文件路径，未指定时使用 `/run/secrets/doops-tunnel/token`。Helm 须同时设置 `tunnelPreview.gatewayUrl` 和 `tunnelPreview.agentTokenSecret`，或同时省略。Secret 只读挂载为 `0400`。显式路径缺失、文件不可读或为空均导致启动失败。 |
| `DOOPS_TUNNEL_AGENT_TOKEN` | 空 | 独立部署只有未配置文件且约定路径不存在时才读取。Agent 通过标准输入向托管的 `tunnel-agent` 交付令牌。地址、令牌缺一时启动失败。 |
| `DOOPS_TUNNEL_AGENT_BIN` | `/usr/local/bin/tunnel-agent` | 自定义预览程序必须支持 `-token-stdin`，与 Agent 同步升级。配置启用后找不到程序、程序报告配置错误（退出码 2）都会导致 Agent 退出。 |
| `DOOPS_TUNNEL_BACKEND_ALLOW` | 空 | 可选 `host:port` / `CIDR:port` 白名单；设置后 `tunnel-agent` 以 allowlist/edge 模式运行，否则默认 loopback-only 模式。 |
| `DOOPS_TUNNEL_STATIC_PORTS` | 空 | 可选逗号分隔的静态端口列表，随自动发现端口一并上报给 `tunnel-gateway`。 |
| `DOOPS_TUNNEL_RESERVE_PORTS` | 空 | 可选额外封禁的环回保留端口列表（默认始终封禁 `42222`）。 |

### 3.6 容器入口与旧版可选开关（`sandbox-entrypoint.sh` / `agent-entrypoint.sh`）

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DOOPS_ENABLE_WEBIDE` | `0`（关闭） | 仅旧版 `agent-entrypoint.sh` 识别；设为 `1` 才拉起容器内 WebIDE，默认关闭以收敛暴露面。 |
| `DOOPS_ENABLE_SSHD` | `0`（关闭） | 仅旧版 `agent-entrypoint.sh` 识别；设为 `1` 才拉起 `sshd`（现行正式镜像已彻底移除 `sshd`）。 |
| `PUBLIC_PORT` | `8080` | `sandbox-entrypoint.sh` 透传给底层沙箱服务的公共端口。 |
| `CODE_SERVER_PORT` | `8200` | `sandbox-entrypoint.sh` 透传给底层 code-server 的端口（若存在）。 |
| `WORKSPACE` | `/root/ws` | `sandbox-entrypoint.sh` 透传给底层沙箱服务的工作区路径。 |
| `WAIT_PORTS` | 空 | `sandbox-entrypoint.sh` 透传给底层沙箱服务的等待端口列表。 |

### 3.7 Agent 侧运行时超时覆盖（启动即校验，非法值 fatal）

精确合法范围与不等式（I1、I2、I10 等）见 [运行时超时与限额](RUNTIME_LIMITS.md)：

| 变量 | 默认值 | 简要说明 |
| --- | --- | --- |
| `DOOPS_TOOL_TIMEOUT` | `30m` | 单次工具执行上限（对应 Helm `toolTimeout`，兼容裸秒如 `1800`）；显式设置时硬顶 Gateway 广告超时 |
| `DOOPS_COMPLETED_TASK_MAX_AGE` | `24h` | 已完成后台任务记录的惰性淘汰窗口（兼容裸秒） |
| `DOOPS_TOOL_DEADLINE_MARGIN` | `5s` | Agent 提前于 Gateway 截止的余量 |
| `DOOPS_HELM_SETTLE_RESERVE` | `90s` | `doops_helm` 尾部预留给 SIGTERM 宽限与 settle 的余量 |
| `DOOPS_HELM_SETTLE_TIMEOUT` | `45s` | 读 Helm history / 解锁 pending release 的上限 |
| `DOOPS_HELM_MAX_WAIT` | `25m` | 单次 `doops_helm` `--wait` 上限 |
| `DOOPS_TUNNEL_READ_TIMEOUT` | `90s` | Agent 侧隧道 socket 空闲读死线（兼容裸秒，须 `≥ DOOPS_AGENT_LEASE / 3`） |
| `DOOPS_AGENT_EXECUTION_TTL` | `30m` | Agent 侧断线续接执行记录保留时间 |
| `DOOPS_MCP_PROBE_TIMEOUT` | `12s` | 自定义 MCP Server 连通探测超时 |
| `DOOPS_EDGE_DIAL_TIMEOUT` | `5s` | Edge 代理拨号上游超时预算 |
| `DOOPS_EDGE_WS_READ_TIMEOUT` | `20s` | Edge WebSocket 空闲读死线 |

---

## 4. Web 控制台环境变量（Next.js BFF）

控制面 Helm Chart 的 `consoleForward.trustedProxyHops` 接受 0 到 16 的整数。省略时，启用内置 Ingress 默认信任一层，关闭时默认不信任代理。使用外部代理或 CDN 时按实际链路显式设定，并核对审计记录中的来源地址。

直接使用 Helm 安装时，Chart 自动创建并复用 `<release>-console-forward`。离线 GitOps 渲染无法读取集群中已有的密钥，每次都会重新生成随机值。离线部署请先在同一命名空间准备独立名称的 Secret，包含非空的 `DOOPS_CONSOLE_FORWARD_SECRET`，然后通过 `consoleForward.existingSecret` 引用它。此时 Chart 不生成密钥。迁移时不要复用 Helm 原来管理的资源名，轮换后同步重启 Web 和 Gateway。

对应配置文件模板：仓库根目录 `.env.example`（生产部署脚本：`backend/scripts/deploy-web-console.sh`）。

| 变量 | 必填 | 默认值 | 合法取值 / 格式 | 说明与失败行为 |
| --- | --- | --- | --- | --- |
| `DOOPS_CONSOLE_ALLOWED_GATEWAYS` | **生产必填** | 空（开发仅放行本机回环；生产 fail-closed 拒绝所有请求） | 逗号分隔的 Gateway origin，如 `https://gateway.example.com`（不得含路径、查询串或认证信息） | 控制台服务端代理允许访问的 Gateway 白名单（防止 SSRF）。`NODE_ENV=production` 下未配置时所有请求返回 `403 控制台未配置 gateway allowlist`，且非回环目标必须为 `https://`。 |
| `DOOPS_CONSOLE_ORIGIN` | 反向代理改变对外来源时必填 | 空（从请求 URL 与 `Host` 推导） | 小写 HTTPS origin，如 `https://doops.example.com`（不含路径） | 控制台变更接口的同源 CSRF 校验基准；当 Nginx/Ingress/CDN 终止 TLS 且改变上游 `Host` 或协议时必须显式配置。 |
| `DOOPS_CONSOLE_TRUSTED_PROXY_HOPS` | 反代登录限流时配置 | `0`（禁用转发） | 整数 `1..16`（如 Nginx 单层反代填 `1`，CDN + Nginx 填 `2`） | 指定浏览器到 Next.js 之间的可信反向代理层数，从 `X-Forwarded-For` 右侧取第 N 个合法 IP 供登录限流使用；非法值或 `0` 关闭转发。 |
| `DOOPS_CONSOLE_FORWARD_SECRET` | 反代登录限流时配置 | 空 | 与 Gateway 侧 `DOOPS_CONSOLE_FORWARD_SECRET` 完全一致的高熵随机串 | 对 `X-DoOps-Client-IP` 做 HMAC-SHA256 签名后传给 Gateway；与 `DOOPS_CONSOLE_TRUSTED_PROXY_HOPS` 成对配置。 |
| `DOOPS_SHOW_GITHUB_LINKS` | 否 | `true`（显示） | `true` / `false`（亦接受 `1`/`0`、`on`/`off`、`yes`/`no`；别名 `DOOPS_CONSOLE_SHOW_GITHUB_LINKS`） | **运行期开关**：控制门户页头、页脚、落地页与文档详情页是否显示 GitHub 仓库链接与源码入口。私有化部署设为 `false` 即可在复用同一不可变 Web 镜像的前提下隐藏全部 GitHub 外部链接，无需重新构建镜像。 |
| `NEXT_PUBLIC_DOOPS_DEMO` | 否 | 未设置（生产关闭；开发模式默认允许） | `1`（在生产构建中显式开放只读演示模式） | 决定浏览器端是否允许进入无后端的演示模式；**构建期变量**，需在 `pnpm build` 时传入才会在静态包中生效。 |
| `NODE_ENV` | 容器镜像已置为 `production` | 开发 `development` / 生产镜像 `production` | `development` \| `production` | 控制 Cookie `Secure` 属性、严格 CSP（生产禁用 `'unsafe-eval'`）、HTTPS 强校验与 Gateway 白名单 fail-closed 开关。 |
| `HOSTNAME` / `PORT` | 容器镜像默认 `0.0.0.0` / `3000` | `0.0.0.0` / `3000` | 绑定地址 / 端口号 | Next.js standalone 服务监听地址与端口。 |

---

## 5. `doops` CLI 与运维脚本环境变量

| 变量 | 适用入口 | 默认值 | 说明与注意事项 |
| --- | --- | --- | --- |
| `DOOPS_CONFIG` | `doops` CLI | `~/.agent/skills/doops/config.json` | 覆盖 CLI 配置文件路径（同时改变相邻 `auth.json` 登录态位置）；仅用于隔离测试，日常使用请保留默认路径。 |
| `DOOPS_CLI_CALL_TIMEOUT` | `doops` CLI | `60m` | 单次 CLI 工具调用超时（Go duration，如 `15m`、`2h`）；非法值回退 `60m`。 |
| `DOOPS_ALLOW_INSECURE_GATEWAY` | `doops` CLI | `0` | 设为 `1` 允许连接非回环明文 `http://`/`ws://` Gateway；仅限内网调试，生产禁开。 |
| `DOOPS_UNTRUSTED_OUTPUT_ENVELOPE` | `doops` CLI | `0` | 设为 `1`/`true`/`yes` 时，对远端回传的非受信任标准输出包裹防提示词注入边界信封（等价于显式开启输出信封护栏）。 |
| `DOOPS_RELEASE_ASSET_BASE` | `backend/scripts/install.sh`、`fetch-gateway-release.sh` | `https://github.com/symansun/doops/releases/download` | 将发布制品下载源指向私有镜像站；sha256、提交身份与契约校验不变。 |
| `DOOPS_RELEASE_REPO` | `backend/scripts/fetch-gateway-release.sh` | `symansun/doops` | 覆盖 GitHub Release 仓库标识（`<owner>/<repo>`）。 |
| `DOOPS_AGENT_IMAGE_REPOSITORY` | `backend/scripts/bootstrap-host-agent.sh` | 无（必填） | 空服务器首次 Docker 安装时显式指定的 Agent 镜像仓库（如 `registry.example.com/doops-agent`）。 |
| `DO_AGENT_IMAGE` / `DOOPS_AGENT_BASE_IMAGE` | 镜像构建脚本（见 `backend/runtime-versions.env`） | 无（构建时必填） | 不可变 digest 形式的 `doagent` 与 `base-light` 源镜像地址；缺失或与 `DO_AGENT_INDEX_DIGEST` 不匹配时构建脚本 fail-closed 失败。 |

---

## 6. 系统内部自动注入变量（禁止手工写入配置文件）

以下变量由 Gateway、Agent 或 CLI 在单次任务执行、容器启动或升级 Job 期间**动态生成并仅注入到对应子进程**，严禁运维手动硬编码到 `/etc/doops-gateway.env`、Helm `values.yaml` 或 Git 中：

| 变量 / 前缀 | 注入方 | 作用与安全边界 |
| --- | --- | --- |
| `DO_AGENT_MUTATION_AUTHORITY_SECRET`、`DO_AGENT_MUTATION_AUTHORITY_TOKEN`、`DO_AGENT_SHELL`、`DO_AGENT_BASH_WAIT_FOR_EXIT` | `sandbox-entrypoint.sh` / Agent | Agent 进程与 `doops-shell` 之间的本地变更鉴权密钥、短期令牌与受控 Shell 包装参数；容器启动自动生成 64 位随机十六进制密钥并从通用环境清除导出。 |
| `DOOPS_UPGRADE_*`（含 `DOOPS_UPGRADE_OPERATION_ID`、`DOOPS_UPGRADE_IMAGE`、`DOOPS_UPGRADE_DIGEST`、`DOOPS_UPGRADE_REPOSITORY`、`DOOPS_UPGRADE_TAG`、`DOOPS_UPGRADE_RELEASE`、`DOOPS_UPGRADE_NAMESPACE`、`DOOPS_UPGRADE_WORKLOAD`、`DOOPS_UPGRADE_REVISION`、`DOOPS_UPGRADE_BASELINE`、`DOOPS_UPGRADE_KUBECONFIG_SOURCE`、`DOOPS_UPGRADE_EXPECTED_RELEASE_COMMIT`、`DOOPS_UPGRADE_VERIFICATION_STAGE`、`DOOPS_UPGRADE_ALLOW_MISSING_ROLLBACK_BASELINE`、`DOOPS_UPGRADE_ROLLBACK_OUTCOME`） | `doops upgrade` 控制器 Job | 独立 Kubernetes 升级/预检/回滚 Job 的只读执行上下文，由升级控制器自动拼装。 |
| `DOOPS_SKILL_DIR`、`DOOPS_SKILL_SLUG`、`DOOPS_TARGET_CLUSTER`、`DOOPS_TARGET_INSTANCE`、`DOOPS_MACHINE_ID`、`DOOPS_RUN_ID`、`DOOPS_CATALOG_DATABASES`、`DOOPS_CATALOG_IMAGES`、`DOOPS_INSPECT_URLS`、`DOOPS_INSPECT_DOMAINS`、`DOOPS_IMAGE_REGISTRY_SOURCES`、`DOOPS_IMAGE_MACHINE_HINTS`、`DOOPS_REGISTRY_AUTHFILE`、`DOOPS_PLUGIN_*`、`DOOPS_INPUT_*`、`DOOPS_SEC_PROC_ROOT`、`DOOPS_SEC_ETC_ROOT`、`DOOPS_SEC_VAR_ROOT`、`DOOPS_SEC_ROOT_HOME`、`DOOPS_SEC_OPT_ROOT`、`DOOPS_SEC_SYSTEMD_ROOTS`、`DOOPS_SEC_CHECK_DOCKER`、`DOOPS_HOST_PROC_ROOT`、`DOOPS_DISCOVERY_NGINX_DIRS` | Gateway 巡检调度器 / Skill 沙箱测试 | 运行系统 Skill 或插件巡检脚本时，由 Gateway 按当前目标授权目录、SSH 机器上下文（`DOOPS_MACHINE_ID`）、运行上下文与受控输入自动单引号安全注入（其中 `DOOPS_IMAGE_REGISTRY_SOURCES`/`DOOPS_IMAGE_MACHINE_HINTS`/`DOOPS_REGISTRY_AUTHFILE` 仅在 `image-registry-discovery` 执行期间按授权上下文注入，绝不落库明文凭据；`DOOPS_SEC_*_ROOT` / `DOOPS_SEC_ROOT_HOME`、`DOOPS_HOST_PROC_ROOT` 与 `DOOPS_DISCOVERY_NGINX_DIRS` 仅用于内置巡检包离线契约测试覆盖只读扫描路径，生产默认读取宿主标准路径）。 |
| `DOOPS_CRED_FILE_*` | Agent `runtime-opaque` / `skill_exec` 物化器 | 指向一次性 `0600` 运行时凭据文件的临时路径（如 DoSql 的 `DOOPS_CRED_FILE_DB`），任务结束后自动覆写粉碎。 |
| `DOOPS_GIT_TOKEN_FILE`、`DOOPS_GIT_USERNAME`、`DOOPS_GIT_SECRET` | `doops push` / `doops pull` 与 Agent 凭据探测 | CLI 同步工作区或 Agent 探活 Git 凭据时传递给临时 `GIT_ASKPASS` helper 的一次性令牌路径/内存变量，退出即清理，不落盘、不进日志。 |
| `DOOPS_SESSION` | Agent Shell 审计钩子 | 标识当前 bash 会话审计日志文件（`/root/.doops/audit/<session>.log`）。 |
| `DOOPS_UPLOAD_OK` | Web 控制台文件上传脚本 | 控制台大文件上传流式回执的内部状态标记字面量，非配置项。 |
