# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 与语义化版本。

本文件是控制台「更新内容」的数据源：Web 镜像构建时从仓库根打包 `CHANGELOG.md`，控制台读取其中最新带版本号的条目作为当前版本。`[Unreleased]` 收敛尚未发布的变更，发布时整段改成 `## [版本号] — YYYY-MM-DD`，已发布条目不再改写；版本条目按版本号从新到旧排列（控制台按版本号排序读取，文件顺序只影响阅读）；0.1.0–0.2.2 为回填的历史记录。

分类标题只使用 `### Added` / `### Changed` / `### Deprecated` / `### Removed` / `### Fixed` / `### Security`（可选 `### Performance`）；条目以 `- ` 开头，续行缩进；允许行内 `code`、**粗体** 与 Markdown 链接，不要使用表格或 HTML。

## [0.3.334] — 2027-01-02

### Added

- **统一拦截策略单一配置源（Gateway SSOT + 内存 `guard.sock` 实时同步）**：
  - Gateway 将 `system_state/_id="sensitive_filter"` 升级为带单调 `revision` 与 SHA-256 `digest` 的内存编译缓存策略源，在 Agent 注册前通过 `agent/guard_policy/apply` 零竞态同步下发，并在策略变更时以有界并发即时广播至全部在线 Agent（仅投影该目标相关白名单，不泄露其它集群名）。
  - Agent 内存态保存编译策略并升级 `0600` `guard.sock` JSON 校验协议，受管 `do-agent` 默认注入 `DOOPS_GUARD_SOCKET_REQUIRED=1` fail-closed，统一拦截 `doops_shell`/`doops_bg`/`doops_ssh`/`doops_k8s`/`doops_agent_prompt`/`skill_exec`/终端 `ai_suggestion`，并确保所有拒绝路径均落盘 `status="blocked"` 审计且永不回显敏感词原文。
- **全通道操作审计与安全 PTY/AI 子命令追溯**：
  - 新增认证反向 RPC `gateway/audit/subcommand`（仅以 Gateway 不可变 `TokenAuth` 盖章 `user_id`/`username`/`token_id`/`client_ip`，单次 `InsertOne` 写入 + `tool_call_id` 幂等去重 + `audit_event_seq` 千号批量分配消除写冲突热点）。
  - 交互终端 `/v1/terminal/ws` 停止对 8s `op=read` 轮询与单键帧刷写 `internal doops_terminal` 噪声审计，改为记录 `terminal:open` / `terminal:exec` / `terminal:close`（关联 `term_<id>`）；本地 Bash >= 4.4 采用 `OSC 133` + `PS0` 私有 `633;E`（自动剥离不泄露给前端）与 Linux `/proc/<fg_pid>/ns/mnt` 宿主机命名空间检测，SSH 与非 OSC133 PTY 采用内核 `ECHO`/回显校验 + `alt-screen` + 密码提示抑制，确保密码永不落盘。
  - 覆盖 CLI 与 Web 两侧 AI 回合子命令（`ai:exec` / `skill:exec` / `guard:blocked`，关联父 `audit-<id>`），并将 `shellCommandSummary`、`sshCommandSummary`、`k8sCommandSummary` 与输出尾缓冲升级为 UTF-8 安全 Head+Tail 摘要与 `[host:nsenter]`/`[host:chroot_host]`/`[host:host_mount]` 宿主机行为标签。
- **端到端真实 `client_ip` 链路加固与多端取证检索**：
  - Gateway 新增 `DOOPS_GATEWAY_TRUSTED_PROXY_CIDRS` 与 `DOOPS_GATEWAY_TRUSTED_PROXY_HOPS` 防止非信任私网对端伪造代理头并支持多层反代右侧剥离；修复 Web BFF `console-forward.ts` 在 HMAC 签名前未对 `::ffff:` IPv4 映射地址与完整 IPv6 做 RFC 5952 规范化导致签名被拒的问题。
  - `/v1/terminal/ws` 对齐 `DOOPS_ALLOWED_WS_ORIGINS` 白名单、在票据 IP 为空或内网地址时自动提升真实 WS 客户端 IP 并对异源公网 IP 落盘告警审计、并在长连接输入期间定期复核令牌与目标授权撤销。
  - 为 `audit_events` 增加 `client_ip`/`user_id`/`action`/`correlation_id` 复合索引，扩展 `GET /v1/audit` 支持 `q` 关键词检索、规范化 `client_ip` 筛选与 `audit-<id>`/`term_<id>` 关联查询；同步更新 `doops audit list`（新增 `--client-ip`/`--q`、`CLIENT_IP` 列、JSON 保留 `client_ip`/`user_agent` 及 UTF-8 安全截断）、`doops-gateway audit list`（新增 `-client-ip`/`-q` 与 `ip=` 输出）及 Web 控制台审计面板服务端历史搜索与新动作标签。

### Fixed

- **消除 `hostAccess.enabled`、K8s RBAC、宿主机 `nsenter` 与受管 SSH 文档/Skill/控制台口径脑裂**：
  - 在 `backend/docs/CLUSTER_INSTALL_GUIDE.md`、`backend/docs/PHYSICAL_HOST_ACCESS.md`、`skill/doops/references/host-and-troubleshooting.md`、`skill/agent/shell/SKILL.md` 与 `skill/agent/system_prompt.md` 中统一明确：`hostAccess.enabled=true` 即显式开放经受审计 `doops exec` + `nsenter` 进入所在宿主节点执行排查及用户明确授权的宿主/控制面本地运维（严禁打印或外泄密文）；若目标需要隔离宿主机入口，应在部署时显式关闭 `hostAccess.enabled=false`，不对已开放的 `hostAccess` 层层加码拒绝。
  - 更新 `web/components/admin/admin-k8s-rbac-panel.tsx` 副标题说明，准确区分 K8s ServiceAccount RBAC 与 `hostAccess.enabled=false` 宿主机隔离的各自职责。
  - 修正 `backend/docs/PHYSICAL_HOST_ACCESS.md` 中过时的“CLI `ssh` 不支持 `--credential`”表述，与实际纯 Go SSH 受管凭据注入（`--machine` / `--credential` / `--sudo`）对齐；同步修正 `backend/docs/CONFIGURATION.md` 4 处旧目录路径引用。
- **全面治理部署脚本、Helm Chart 与 Agent 升级控制器历史债**：
  - `backend/scripts/install-k8s-agent.sh`：`--no-privileged` 默认 `rbac.clusterRole` 改为 `edit`（支持 `--cluster-role` 覆盖），enrollment Secret 与 `--cleanup-legacy` 清理范围按 `$RELEASE` 严格隔离，修复 `--help` 截断并统一对 YAML 值加引号与字符校验。
  - `backend/deploy/helm/doops-agent`：`values.schema.json` 允许 `image.tag: ""`、补齐 `tunnelPreview` 与 `pullPolicy` 枚举；`deployment.yaml` 在指定 `image.digest` 且未显式覆盖时默认 `IfNotPresent`。
  - `backend/deploy/helm/doops-control-plane` 与 `backend/deploy/systemd/doops-gateway.service.example`：移除已退役的 `mysql` / `-db` SQLite 残留配置，将 Gateway `terminationGracePeriodSeconds` 由 `30s` 提升至 `150s`（对齐默认 `2m` 优雅排空），并为 Gateway 与 Web 补充 `livenessProbe`。
  - `backend/scripts/deploy-gateway.sh`、`release-host-agent.py`、`bootstrap-host-agent.sh`：清理 SQLite/`git_repos` 旧检查与遗留 env 键写入，修复 `sudo -n` 与 SSH ControlMaster 回收；`release-host-agent.py` 自动匹配宿主机架构（`amd64`/`arm64`）并保留额外 Docker 网络与别名；`bootstrap-host-agent.sh` 补齐 `DOOPS_AGENT_IMAGE_REPOSITORY` 文档并按仓库前缀匹配 `RepoDigests`。
  - Agent 升级控制器（`agent/pkg/agentserver/`、`agent/adopt_agent.py`）：移除 `self_upgrade_scripts.go` 中以字符串匹配 `@sha256:` 绕过回滚基线校验及静默 `x509:` `--tls-verify=false` 回退的逻辑（保留纯 HTTP 内网仓库兼容）；将升级 Job `ttlSecondsAfterFinished` 由 `24h` 收敛为 `1h`；补齐 `doops-self-upgrade` 与 `doops-delegate-upgrade` 双向互斥及 `ImagePullBackOff`/`ErrImagePull` 快速失败；记录收据落盘失败与脱敏分类错误原因；为 `doops-delegate-receipt-*`、`doops-adopt-backup-*` 及 `revisions` 增加保留上限清理。
  - Gateway（`gateway/internal/server/internal_call.go`）：`prepareUpgradeAuditArguments` 失败时改为 fail-closed 拒绝透传未归属升级调用。
  - 同步对齐 `CLUSTER_INSTALL_GUIDE.md` 与 `BUILD_DEPLOY_SOP.md` 中的默认开放注册口径、MongoDB 校验、`agent/`/`gateway/`/`client/` 目录及 `v0.3.x` 示例。
  - 第二波清理：`deploy-web-console.sh` 自动无回显保留旧容器 `DOOPS_CONSOLE_FORWARD_SECRET` 与 `DOOPS_CONSOLE_TRUSTED_PROXY_HOPS`（新增 `--trusted-proxy-hops`）；`deploy-gateway-tls-proxy.sh` 新增必填 `--domain` 参数取代硬编码域名；`fleet_upgrade_store.go` 同步清理 MongoDB 中的过期 `fleet_rollout:*` 记录；`fleet_upgrade_engine.go` 删除冗余死分支；`gatewaycmd.go` 对 `DOOPS_ALLOW_*` 布尔环境变量执行严格 fail-closed 校验。

## [0.3.333] — 2027-01-02

### Fixed

- **修复 `v0.3.332` `TestHandleToolSSH` 护栏测试断言并正式发布默认开放执行基线**：将 `gateway/internal/server/client_security_hardening_test.go` 中的 `HandleToolSSH` 测试对齐为默认开放（放行可选护栏、拦截 `rm -rf /`）+ 显式开启 `DOOPS_ENABLED_GUARDS` 后拦截，通过全部 Go / Web / 契约门禁并正式发布。

## [0.3.332] — 2027-01-02

### Changed

- **恢复默认开放（Open Mode）执行基线，所有可选安全护栏统一通过部署环境变量或控制台系统开关按需启用**：
  - `agent/pkg/dispatcher/guard_policy.go` 仅保留 `deny_rm_root_filesystem` 默认开启，将 `deny_k8s_secret_read` 与 `deny_credential_file_read` 恢复为默认关闭（`DefaultEnabled: false`），可通过部署环境变量 `DOOPS_ENABLED_GUARDS` 或控制台「内置安全拦截策略」系统开关随时启用，不增加额外配置复杂度。
  - `readonly_guard.go`、`ssh_exec_broker.go` 与 `k8s_tool.go` 均统一收敛到上述单一策略开关（`deny_credential_file_read` / `deny_k8s_secret_read`），默认开放放行；`agent/config/kubernetes-mcp-server.toml` 移除硬编码 `Secret` 拒绝项，回归集群 Kubernetes RBAC 控制。
- **恢复 Gateway 默认开放注册并新增标准 K8s Agent 一键部署脚本**：
  - 将 `gateway/pkg/gatewaycmd/gatewaycmd.go` 中的 `-require-agent-enrollment` 默认值恢复为 `false`（`allow-open-agent-registration=true`、`allow-unenrolled-credential-delivery=true`），尚未确认过 enrollment token 的新 target 可免密钥直接接入，已确认绑定过 token 的 target 继续强制校验；严格模式仍可通过 `DOOPS_REQUIRE_AGENT_ENROLLMENT=1` 显式开启。
  - 新增 `backend/scripts/install-k8s-agent.sh`，基于官方 Helm Chart（`backend/deploy/helm/doops-agent`）与动态 `v0.3.*` 版本标签提供标准一条命令部署，支持 `--cleanup-legacy` 清理旧非 Helm 资源与卡死 `Terminating` Pod、`--enroll-token-file`（仅严格模式需要）、`--no-privileged` 与 `--dry-run`。

### Fixed

- **修复控制面 Helm `--reuse-values` 升级在 `gateway.ampAuth` 为空时的模板渲染报错**：在 `amp-auth-configmap.yaml` 与 `gateway-deployment.yaml` 中补齐 nil 安全守卫。

## [0.3.331] — 2027-01-02

### Fixed

- **修复 `v0.3.330` 环境变量契约门禁并正式发布官方 AMP SDK 接入**：移除 `web/app/api/v1/[...path]/route.ts` 中未在 `CONFIGURATION.md` 登记的 `DOOPS_ALLOWED_GATEWAYS` 别名引用，统一使用规范变量 `DOOPS_CONSOLE_ALLOWED_GATEWAYS`，通过全部安全与环境变量契约门禁并正式发布。

## [0.3.330] — 2027-01-02

### Changed

- **按 AMP 官方规范重构 Web 端 AMP 登录与授权工作区接入**：
  - 安装同版本官方 AMP SDK（`@cn.l8ai/amp-auth-react@0.2.4`、`@cn.l8ai/amp-auth@0.2.4`、`@cn.l8ai/amp-auth-vue@0.2.4`、`@cn.l8ai/amp-core@0.2.4`），并在 `web/authz/` 落盘标准 5 件套授权声明文件。
  - Gateway 新增同源上游代理 `/v1/auth/amp/upstream/*`（未启用 AMP 时 fail-closed 返回 404，拒绝路径穿越与重定向），Web 新增同源 BFF `/api/v1/[...path]`，使官方 AMP SDK 直接运行在标准 `baseUrl: '/api/v1'` 同源契约下且不降级 CSP。
  - 开启 AMP 插件时由官方 `<AuthzLoginView>` 接管登录页（支持账号密码及飞书/钉钉/CAS 等全部 AMP 登录方式），新增 `/login/callback/[provider]`、`/no-permission` 与 `/workspace`（挂载官方 `<authz-workspace-body>` 授权工作区），登录后自动以 AMP 会话令牌换取 DoOps Gateway HttpOnly 会话并同步 `is_admin` 与目标授权。

## [0.3.329] — 2027-01-02

### Fixed

- **补齐 GPU/混合架构/独立 Docker 节点自升级边界**：
  - `doops-agent` Helm Chart 的 `values.schema.json` 放行 `resources.requests` / `resources.limits` 下的 Kubernetes 扩展资源键（如 `nvidia.com/gpu`，仍强校验值类型为字符串或数字），解除带 GPU 限额节点的自升级预检阻塞。
  - `SelfUpgradeJobManifest` 在 `serviceAccount` 模式下保留原 Agent Pod 的 `nodeSelector`、`tolerations`、`affinity` 并默认补齐 `kubernetes.io/arch`（当前运行架构），避免混合架构集群将自升级 Job 误调度至异构节点。
  - `doops-agent` 启动时将命令行 `-cluster` / `-instance` 参数回填至未设置的 `DOOPS_GATEWAY_CLUSTER` / `DOOPS_GATEWAY_INSTANCE` 环境变量，使按启动参数注册的独立 Docker Agent 支持 `doops upgrade --mode docker`。
  - `backend/scripts/release-host-agent.sh` 兼容纯 Go 原生 SSH 引擎的确定性连接拒绝/主机密钥预检错误输出，确保独立宿主机外部升级验收与回滚逻辑正常通过。

## [0.3.328] — 2027-01-02

### Added

- **控制面 Helm Chart 支持声明式 `gateway.ampAuth` 配置**：`backend/deploy/helm/doops-control-plane` 新增 `gateway.ampAuth` 配置块与 `amp-auth-configmap.yaml` 模板，开启后自动生成只读 ConfigMap 并注入 `DOOPS_AMP_AUTH_CONFIG=/etc/doops/amp-auth/amp-auth.json`，配置变更自动触发 Gateway 滚动更新。

### Fixed

- **清理 `v0.3.327` 发布说明中的私有域名引用并对齐 AMP 生产接口契约**：移除 `v0.3.327` 变更日志中的私有域名以通过 `test_public_repo_does_not_leak_private_deploy_endpoints` 门禁，正式发布生产 AMP 登录与扁平 `grants[]` 契约对齐修复。

## [0.3.327] — 2027-01-02

### Fixed

- **对齐 AMP 生产接口契约（`amp_auth_plugin.go`）**：将 `/public/login/apps/{appCode}/sessions` 登录请求体对齐为 AMP 生产字段（`loginMethod: "EMAIL_PASSWORD"`、`account`、`loginVariant: "INNER"`），兼容 `/public/session` 嵌套 `tenant.authzTenantId` 以及 `/public/permissions` 扁平顶层 `grants[].roleKey`/`grants[].permissionCodes` 结构，并已完成对真实 AMP 控制面 `DOOPS` 应用的端到端登录与权限回读联调。

## [0.3.326] — 2027-01-02

### Fixed

- **修复 `v0.3.325` CI 门禁阻塞项并正式发布**：格式化 `gateway/internal/server/amp_auth_plugin.go` 并将 `lib/server/amp-auth-route.test.mjs` 纳入 `web/package.json` 的 `test:console` 入口；同时在受管 SSH `Stdin` 流式执行中改用 `session.StdinPipe()` 异步写入，避免远端命令提前退出（如缺 `python3` 返回 exit 127）被 `io.EOF` 掩盖为 `execution_outcome_unknown`（`v0.3.325` 因 `gofmt` 与测试入口契约未通过被 CI 门禁拦截，本次由 `v0.3.326` 正式发布）。

## [0.3.325] — 2027-01-02

### Added

- **可选 AMP Web 统一登录与角色/目标权限同步插件（`DOOPS_AMP_AUTH_CONFIG`）**：
  - Gateway 新增可选内置认证连接器（`/v1/auth/amp/config`、`/v1/auth/amp/login`），默认关闭、零新增 MongoDB 集合；开启后通过 AMP 公开会话与权限接口（`/api/v1/public/session`、`/api/v1/public/permissions`）校验身份与 `Grant = Subject + Scope + Role`，按裸 `unionId` 绑定本地用户、实时同步 `is_admin` 角色，支持部署期灵活配置 `local_login_mode`（`admin_only` / `all` / `disabled`）、`target_grant_mode`（`local` / `amp_sync`）与 `user_provisioning_mode`（`jit` / `existing_only`），并复用标准 Gateway User Token、严格登录审计与登出吊销。
  - Web 控制台新增同源 BFF 路由 `/api/auth/amp/config` 与 `/api/auth/amp/login`，登录页在检测到 AMP 启用后自动展示 AMP 统一登录（支持账号密码与 AMP 会话令牌换取）并按 `local_login_mode` 控制应急管理员本地登录入口；附带标准 AMP `authz/*.yaml` 声明模板（`backend/deploy/amp/doops/authz/`）。

### Changed

- **六域物理边界拆分（`gateway/`、`agent/`、`client/`、`web/`、`plugins/`、`skill/`）**：
  - 将原耦合在 `backend/agent/internal/server` 的控制面与执行面彻底物理拆分：`gateway/` 独立持有控制面（`internal/server`、`pkg/gatewaycmd`、`internal/builtinskills`、`tunnel-gateway`、MongoDB 与 COS/S3 依赖），`agent/` 独立持有内网执行面（`cmd/agent`、`cmd/doops-shell`、`pkg/agentserver`、`pkg/dispatcher`、`dosql-engine`、`Dockerfile*`）并从 `agent/go.mod` 与 `doops-agent` 彻底清零 `mongo-driver`、`aws-sdk-go-v2` 与 `builtinskills` 依赖（由 `TestAgentBinaryExcludesGatewayBuiltinSkills` 强制锁死）。
  - 将 CLI 与零第三方依赖的共享协议层独立为 `client/`（`client/cmd/doops` + `client/protocol`），Next.js 控制台与门户独立为 `web/`（含 `web/Dockerfile`），Skill 资产独立为 `skill/`（`skill/doops/` + `skill/agent/`），外部可安装插件保持 `plugins/`，`backend/` 仅保留运维共享资产（`deploy/`、`docs/`、`scripts/`、`test/`）。

### Security

- **主机安全软件（EDR / CWPP / WAF）兼容性分层加固（零存量功能回退，完整保留 `sshpass` 与默认 Helm 行为）**：
  - **剥离 `doops-agent` 中的 Gateway 内置巡检脚本嵌入**：将 `skills_builtin` 拆出至仅由 Gateway 引用的独立包 `gateway/internal/builtinskills`，`pkg/gatewaycmd` 启动注册（未注册 fail-closed 并回填编排白名单），`cmd/agent` 依赖图 0 耦合，新增编译产物门禁 `TestAgentBinaryExcludesGatewayBuiltinSkills`。
  - **受管 SSH 巡检三层自适应传输（SFTP 具名落地首选 + `Stdin` 自动回退）与 RBAC `kubectl apply` 直传**：新增协议能力 `sshSftpExec`（`doops.sh/ssh-sftp-exec/v1`）、`sshStdin`（`doops.sh/ssh-stdin/v1`）与 `shellStdin`（`doops.sh/shell-stdin/v1`）。受管 SSH 巡检默认（`DOOPS_SSH_SCRIPT_TRANSPORT=auto`）优先通过纯 Go SFTP 将整套脚本与规则上传至具名路径（默认 `$HOME/.doops/skills/<slug>/<run_id>`，可通过 `DOOPS_SSH_STAGE_DIR` / `DOOPS_SSH_STAGE_CLEANUP` 定制）并执行 `exec sh <path>`，完成后自动清理；远端禁用 SFTP 或目录只读时自动回退至 `SSHParams.Stdin` 加密信道直传；旧版 Agent 自动协商回退旧编码通道，灰度升级零中断。RBAC `kubectl apply` 同步切换至 `ShellParams.Stdin`，全程消除 `base64 -d | gzip -dc | sh` 与 `base64 -d | kubectl apply`。
  - **内置巡检脚本拆分与无 `grep` 命令行特征暴露**：6 个内置包拆为轻量入口 `scripts/inspect.sh` + 独立 `scripts/collect.py` + `scripts/fallback.sh`（彻底消除 >64 KiB heredoc 落盘 `/tmp/sh-thd.*`），`host-security` 降级路径改用 `scripts/rules/*.txt`（本地）与 POSIX shell 内建 `case`（SSH 无文件降级），进程命令行不再出现检测特征词；受管 SSH 巡检遇无 `python3` 主机（exit 127）自动无缝回退 `fallback.sh`。
  - **规范容器审计历史并补充安全报备文档**：`agent-entrypoint.sh` 不再写 `unset HISTFILE` / `HISTFILE=/dev/null`，改为幂等收敛至 `/root/.doops/audit/.bash_history`；`Dockerfile.base.light` 完整保留 `sshpass`；在 `backend/docs/CLUSTER_INSTALL_GUIDE.md` 补充双档位 Helm 指引与主机安全报备清单。

## [0.3.324] — 2027-01-02

### Fixed

- **对齐 6 处既有 Agent/Gateway 集成测试与新安全/CLI 契约并完成正式发布**：更新 `TestManifestCLIAskAndExec`（CLI 错误走 `stderr`）、`TestCommandPolicyFunctional`（`blocked_command` 返回 `-32003`）、`TestSensitiveFilterBlocksGatewayToolCalls`（避开默认开启的 `delete_root_filesystem` 守卫）、`TestCOSCLIThroughGatewayAndRealAgent`（非空目录复写传 `--force`）及 `credential_target_permission_test.go`（`operation=ask` 传 `credential_refs` 强制拒绝，`apply` 覆盖权限重检闭环）；保持 `StreamSecretRedactor` 对显式字面量脱敏输出 `[REDACTED]` 兼容原 SSH 契约（`v0.3.323` 因上述 6 处旧集成测试未同步新契约被 CI 拦截，本次由 `v0.3.324` 正式发布）。

## [0.3.323] — 2027-01-02

### Fixed

- **修复 `v0.3.322` CI 门禁阻塞项并正式发布客户端 Skill / CLI / 安全护栏改造**：补全 5 项新增环境变量（`DOOPS_DISABLED_GUARDS`、`DOOPS_REQUIRE_READONLY_ASK_GUARD`、`DOOPS_REQUIRE_SKILL_APPLY_FLAG`、`DOOPS_SSH_HOSTKEY_DEFAULT`、`DOOPS_UNTRUSTED_OUTPUT_ENVELOPE`）至 `CONFIGURATION.md`、更新 `test_native_bash.py` 对齐默认 Opt-Out 安全基线、格式化 `readonly_exec_broker.go` 并改为运行期拼接测试合成 Canary 消除 gitleaks 误报（`v0.3.322` 因上述 CI 门禁未发布资产，本次由 `v0.3.323` 正式发布）。

## [0.3.322] — 2027-01-02

### Added

- **客户端 CLI 确定性命令与契约增强**：新增 `doops history`（有界倒序回看本地历史）、`doops skill list`（目标端云上 Skill/脚本发现）与 `doops skill run --apply`、`doops ask --skill <slug>`、`doops audit list`、`doops credential grants|versions`、`doops monitor alert-governance` 及 `doops tunnel`（`status`/`preview-grant`/`routes`）；统一 CLI 退出码（`0/1/2/3/4/5/130`）、扩展 `--json` 结构化输出并新增默认输出大小护栏与脱敏保护。
- **目标 Skill 发现与只读 `ask` 强制门禁**：Gateway/Agent 新增目标 Skill 聚合视图（`target_skills`）与按次只读命令 broker，在只读 `doops ask` 会话下于协议与执行层双端拦截变更命令及 apply-only 脚本；支持 `doops logout` 默认调用 `POST /v1/auth/logout` 吊销密码登录令牌（`--local-only` 仅清本地）。
- **模块化客户端 Operator Skill 与无 Git 自包含安装分发**：重构 `skills/doops/SKILL.md` 为精简入口并拆出 4 张按需参考卡（`skills/doops/references/`）与 `agents/openai.yaml`；升级 `doops-skill.tar.gz` 与 `backend/scripts/install.sh` 为零 Git 依赖的自包含校验安装链路，并自动同步 IDE Skill 目录。

### Changed

- **CLI 参数、帮助与输出契约收敛**：修复 `doops k8s` 对 `--flag=val` 与子命令后 `--session` 的解析，将 `doops k8s --raw` 接入高置信流式脱敏（`StreamRedactionHighConfidence`），统一各子命令 `-h` 退出码 `0` 与 `--out-file`/`--allow-stdout-secret` 私密交付约束，精简 Agent 镜像不再打包本地文档目录 `/app/self-docs/docs`，收敛陈旧文档链接与跨层 Skill 隔离测试。

### Security

- **Gateway/Agent 执行与凭据边界加固**：新增流式密文脱敏（`StreamRedactor`）、凭据临时文件防读取护栏（`cred_file_guard`）、只读执行策略校验与默认 SSH host key/opt-out 护栏；通过架构测试强制隔离本地 Operator Skill 与云上 Agent/Builtin/Plugin Skill 边界。

## [0.3.321] — 2027-01-02

### Fixed

- **对齐 GitHub Release 契约测试与 `backend/dosql-engine` CI 门禁**：将 `backend/dosql-engine` 纳入 `test_github_release_contract.py` 预期 Go 模块测试集合，完成 `v0.3.321` 正式 Release（CLI / Gateway / Skill 资产与正式镜像）交付（`v0.3.320` GitHub Release 因该契约集合未同步被 CI 门禁拦截，本次由 `v0.3.321` 正式发布）。

## [0.3.320] — 2027-01-02

### Added

- **DoSql 独立静态协议引擎（`dosql-engine`）与插件 MCP 按次凭据租约闭环**：
  - 新增零内核耦合的独立静态 Go 协议引擎 `backend/dosql-engine`（纯 Go 驱动 MySQL/MariaDB、PostgreSQL/Kingbase/OpenGauss 与 MongoDB），随 `backend/Dockerfile` 预置 `/usr/local/bin/dosql-engine` 及默认同步技能 `/app/skills/dosql`，彻底消除宿主机 `mysql`/`psql`/`mongosh` CLI 缺失阻塞；内置真 SQL 词法门禁（拦截写 CTE、可执行注释、多语句与文件逃逸）、数据库会话级 `READ ONLY` 事务、跨库只读 `explore` 与 SQL-08 零 DDL `migrate --dry-run`。
  - 平台通用 `skill_exec` 本地 UDS Broker 补齐 `ApplyMode` 与 `capabilities.apply_scripts` 强门禁（只读 `ask` 会话在申请凭据租约前即以 `403 skill_exec_apply_required` 拦截写脚本），并向插件 stdio MCP 注入非敏感 `DOOPS_BROKER_SOCKET` / `DOOPS_WORKSPACE_ROOT_BASE` 路径；`plugins/dosql/mcp/server.py` 升级为零凭据薄转发壳，按次接收受管 `credential` 名经 `/skill-exec` 申请一次性 `0600` 凭据租约并在单会话内自由切库。
  - `doops sql` 按读写模式自动分流至 `scripts/dosql-read` / `scripts/dosql-apply`（保留 `scripts/dosql_exec.py` 兼容垫片），新增 `--database`、`--keywords`、`--allow-unsafe-dml`，并对旧版 Agent 触发 `use=database` 凭据 `runtime_opaque_context_invalid` 时输出明确升级提示。

- **AI 蓝绿部署**。已领取的 DoApp 申请可从业务台账生成 Kubernetes 候选计划，按完整副本评估配额。确认后用内置 HTTP 模板独立部署，复查运行版本、Service UID 和审计记录，操作人勾选确认后再交由 DoApp 审核切流。支持只读核验已部署候选和识别已完成的回滚。

- **容器化模板与部署前评估**。构建 Skill 按项目清单推荐 Java、Go、Python、Node.js、静态前端、Next.js、PHP、Rust 或 Ruby 示例，共用 Helm 和 Compose 配置。AI 部署确认前展示授权目标直采趋势、缺失项和已有 Deployment 的滚动配额风险。

- **AI 部署与回滚**。在 AI 助手说出需求或选择已有业务，按目标核对运行版本和镜像台账，补齐缺项后确认。支持 Helm 和已有 Compose 服务，反馈运行差异与审计编号，可转入 DoApp 人工交付。流水线可用 `ask --apply --application-plan` 提交同一格式的计划。

- **业务异常定位与复检**。首页可以从已授权的异常定位到具体网站入口，按目标预填 AI 排查草稿，返回原报告手动复检。业务台账按全部在用入口筛选，保留待复核的异常，缺失结果不计为通过。
- **运行版本核验**。从业务详情或 Agent 概览查看部署关系，按已绑定的 Kubernetes Deployment 或确认过的 Compose 服务核对运行实例、镜像和读取时间。离线时明确标记本次登录保留的历史快照。
- **网站工作台可选接入 DoApp**。运维人员在已授权目标上交付主机、静态站和 Kubernetes 源站，领取部署申请，回传运维凭证并查询站点验收状态。已接管站点的对外发布入口统一移交 DoApp，独立 Nginx 站点保留原维护路径。

## [0.3.319] — 2026-12-31

### Fixed

- **同步内置 L2 插件前端清单并修复 CI 测试环境隔离**：
  - 重新生成 `lib/plugins/builtin-l2-manifests.json` 与已加固的 `skills_builtin/*/plugin.yaml` 保持一致；
  - 将 `TestImageDiscoveryScriptAgainstMockHarborAndCanaryRedaction` 切换至 HTTPS TLS Mock 服务器以对齐 `harbor` 禁止向明文 HTTP 发送 Basic Auth 的安全基线；
  - 在 `TestSkillsBuiltinAuditFixes` 中隔离 `nginx` 桩，避免 CI 宿主机非 root `nginx -t` 权限错误污染 HTTP/TLS 探活断言（`v0.3.318` 已在发布前由 CI 拦截取消，本次由 `v0.3.319` 正式交付）。

## [0.3.318] — 2026-12-31

### Added

- **插件动态网站资产双向同步（`capabilities.catalog_outputs: [website]`）**：
  - 扩展插件能力声明与通用回流引擎，新增 `website_catalog_sync` 处理巡检脚本输出的 `DOOPS_CATALOG_SYNC_GZ` `websites[]` 载荷，按平台管理员权限与乐观锁幂等同步至唯一网站真源 `BusinessSystem.websites[]`（支持新增归属、策略/内网地址元数据更新、停用解绑与消失站点 `catalog.website.stale` 告警，绝不静默删除资产），写库后实时触发 `notifyResourceCatalogChange()` 刷新在线 Agent `target.json`。
  - 同步补充 `PLUGIN_ARCHITECTURE_SPEC.md` 与 `ASSET_MAINTENANCE_GUIDE.md` 契约文档及零 Docker 单元测试。

### Security

- **全量 30 个 Skill、内置巡检包与外部插件安全与契约加固**：
  - **零明文凭据与防注入加固**：`runtime_opaque_context` 扩展允许 `database` 用途托管凭据注入；`dosql` 消除 MongoDB `argv` 密码传递、补齐 SQL/NoSQL 5 类绕过拦截并强化 MCP 工作区 `realpath` 隔离；`host-security` 剥离 `UID=0` 进程 `args=` 防命令行密钥泄露；`machine-workload-discovery` 剥离 Nginx `proxy_pass` URL 凭据；`agent-activity-audit` 调整为提取资源前先递归脱敏且 `ILLEGAL_RULES` 免疫白名单；`harbor` 禁止向 HTTP 目标广播 Basic Auth 并默认开启 TLS 校验；`cnb` 强化 HTTPS 主机白名单防 SSRF 与 `org_slug` 路径校验；`dosecurity` 拦截元数据 IP/裸 TLD、报告渲染转义前查秘并校验 `accent` 色值阻断无头浏览器 SSRF。
  - **Agent 运行时脚本与 CLI 契约修复**：`k8s` 诊断脚本改用 `go-template` 仅输出 ConfigMap 键名、修复 `pod-logs` 参数注入与非零退出语义并强制走 `/app/doops-shell`；`docodesec` 显式声明 `access: target_member`；`doops skill run` 与 `doops sql` 支持省略 `-session` 自动生成会话 ID；清理孤儿目录 `skills/system/run-workflow/` 并修正 `skills/doops/SKILL.md` 与 `skills/agent/system_prompt.md` 过期命令与契约测试。

### Fixed

- **内置巡检与治理插件诚实状态与信号分层修复**：
  - 修复 `inspect-host` POSIX 降级路径恒定报 `pass` 的假绿问题并对齐 `memory_percent`/`mem_pct` 与阈值环境变量；修复 `inspect-app-web` 4xx 归类与 TLS 证书有效期检测；修复 `inspect-k8s-cluster` 全量检查项汇总与 `coverage_gaps`；修复 `dosecurity-surface` 合规项 `baseline` 归类；修复 `dodns`/`doemail` 多区/多域 `DOOPS_PLUGIN_*_JSON` 解析、超时下限与只读 MCP 工具归类；修复 `security-posture-digest`/`system-health-digest` 全部 11 项阈值输入透传与缺失快照 `info/coverage_gap` 诚实上报。

## [0.3.317] — 2026-12-31

### Added

- **按最新外部全栈插件模型重新引入 DoSql 数据库治理插件（`plugins/dosql/`）**：
  - 提供独立自包含插件包 `plugins/dosql/`（`plugin.yaml`、`SKILL.md`、确定性执行器 `scripts/dosql_exec.py` / `scripts/inspect.sh` 与零依赖 stdio MCP Server `mcp/server.py`），支持 MySQL / PostgreSQL / MongoDB 的只读探查（`explore`）、只读查询（`query`）、健康体检（`inspect`）、结构比对（`schema_diff`）、受控变更（`execute`）与带 SHA-256 账本的版本迁移（`migrate`），严格分离 `read_tools` 与 `apply_tools` 并内置 SQL 安全策略护栏。
  - `skill_exec_broker` 与 `runtime_opaque_context` 扩展支持将 `database` 用途托管凭据以一次性 `0600` 文件（`DOOPS_CRED_FILE_<KEY>`）注入插件脚本，退出即覆零销毁并脱敏输出；CLI 新增极薄兼容命令 `doops sql` 转发至已安装的 `dosql` 插件。

## [0.3.317-rc.2] — 2026-12-30

### Security

- **修复多目标巡检 `ai_analysis` 跨目标越权泄露**：非管理员查看仅部分目标有权限的巡检记录（`GET /v1/monitor/runs`、`/v1/monitor/runs/{id}` 及 `/v1/monitor/overview`）时自动清空全集群共享的 `ai_analysis`，并在单目标记录中剥离未授权执行目标的 `target_cluster` / `target_instance` / `session_id`；平台管理员仍保留完整全局研判视图。
- **收紧 Agent 令牌交付与审计**。Helm 用只读 `0400` Secret 卷挂载注册及预览令牌。指定文件无效时停止启动，托管 `tunnel-agent` 通过标准输入接收令牌，须随 Agent 同步升级。补充 `dga_*` 脱敏、连接升级失败审计、管理只读接口限频日志和异地接替会话的 Webhook 入队。
- **限制业务 Agent 的授权范围**。非特权 Agent 由 Chart 创建 RBAC 时，必须填写 `rbac.namespaces`。管理员默认配置保持不变。
- **收紧登录限流**。默认 5 分钟内同一 IP 与账号组合失败 5 次后限制登录，Gateway 和 Web 登录接口均返回实际剩余等待秒数。控制面 Chart 支持配置可信代理层数及引用外部转发 Secret。

### Added

- **只读子 Agent 运维角色协作与长会话防确认偏误护栏**：
  - 在 `doops_agent_prompt` 工具白名单中开放原生 `Agent` 工具，配套 `doagent` 内置只读子角色 `ops-explorer`（大范围日志/多节点取证上下文防火墙，上限 20 轮）与 `ops-verifier`（零上下文因果反证与变更后现场核验，上限 15 轮）；只读子角色强制与父会话白名单取只读交集、禁止嵌套派生并剥离 `runtime_mutation_authorized`，绝不越权执行变更；运行时自动为子助手工具输出打 `[receipt=rN]` 收据并在返回时校验引用真实性，同时受 `DO_AGENT_MAX_SUBAGENTS_PER_RUN`（默认 `12`）上限约束。
  - 支持模型中立的角色级模型覆盖环境变量 `DO_AGENT_ROLE_MODEL_OPS_EXPLORER` / `DO_AGENT_ROLE_MODEL_OPS_VERIFIER`（缺省或不可用时自动安全回退主会话模型），并在容器入口默认启用 `DO_AGENT_BASH_METADATA_HEADER=1` 为每次 `Bash` 输出前置 `[exit_code=N | utc=... | cst=+08:00]` 结构化元数据头。
  - 在 `doagent` 顶层工具循环新增非堆叠长会话/压缩后反确认偏误检查点（可由 `DO_AGENT_LONG_SESSION_CHECKPOINT_TURNS` 配置，默认每 20 轮或每次中段压缩后触发一次），以及 `[SKILL_PRUNED]` 压缩重读提示、流式头尾日志缓冲、管道假绿 `masked_success` 与退出码语义解码、周期环/流中复读急停、侧效应感知孤儿恢复、LLM 故障精准分类与断流/文本工具调用兜底恢复。
- **强化 CMDB 资产关联可信度与反代理空闲连接稳定性**：
  - `inventory_search` 的 `related_machines` / `related_databases` 优先排序已核验的 CMDB 拓扑边并显式标注 `link_kind`（`verified_edge` vs `heuristic_match`）与 `relation`，命中多类同名资产时返回 `resolution_status=ambiguous` 与 `ambiguity_hint`，降低连错机器风险。
  - `model_vault_proxy` 新增 `replayableModelVaultTransport` 与 HTTP/2 Ping 保活，透明重放命中 NAT/上游已关闭空闲连接的 POST 请求，减少长排障过程中的偶发 502。

### Changed

- **全面升级巡检信号分层（`signal_class`）与 Stage-2 结构化 AI 研判闭环，大幅消除静态基线与上下文误报**：
  - **Gateway 两段式结构化研判引擎**：为检查项新增 `signal_class`（`incident` / `warning` / `candidate` / `baseline` / `coverage_gap`）五桶语义与 `status=info` 非告警归一化；升级 `monitor_ai_analysis` 输出结构化研判字段（`verdict_level`、`headline`、`actionable_items[]`、`explained_normal[]`、`coverage_notes[]`），并在聚合存储、每日汇总输入与出站 Webhook 全面透传，AI 判定 `healthy` 且无实质处置项时自动消音。
  - **内置核心巡检与官方插件全面对齐**：`host-security` 补齐 POSIX 降级结构化 `findings[]`、宿主私网判定、容器镜像名与 `UID=0` 进程上下文，将待更新补丁、`/opt/*` 权限、纯内网端口暴露与 `PermitRootLogin=yes` 归入 `baseline`，将需业务语境判断的 `UID=0` 与 `docker.sock` 归入 `candidate` 交由 AI 理解；`inspect-host` 支持阈值环境变量覆盖并采集共享内存（`shared_bytes`/`shared_pct`）以识别 Oracle/DB SGA 场景；`inspect-k8s-cluster`、`inspect-app-web`、`dosecurity-surface`、`machine-workload-discovery` 与官方插件 `dodns`/`doemail`/`harbor`/`cnb`/`docodesec` 统一将缺依赖与采样盲区归入 `coverage_gap`、合规治理欠账归入 `baseline`；`system-health-digest` 与 `security-posture-digest` 优先消费上游 AI 结构化研判并清理资产名后缀。
  - **Web 控制台首页、安全中心与报告详情**：首页「待处理异常」去重跳过汇总元巡检、优先展示 AI 研判结论与可处置项；安全中心按真实 SSH 目标主机名/IP 归属（不再错归中转 Agent、移除 ` · xxx Skill` 后缀）、结合 AI `explained_normal` 自动降噪并优化提示文案；巡检详情页新增结构化 AI 研判视图。

- **重构 Agent 系统提示词动态拼装与结构平衡，补强排障取证硬纪律**：
  - 将 `skills/agent/system_prompt.md` 瘦身去重并将「诊断与取证硬纪律」前置为首要章节，新增「陌生目录/对象必须下钻看内容并抽样对照正常样本」「错节点/空返回/非零 `exit_code` 属采样失败严禁脑补」「因果归因必须统一换算东八区 `+08:00` 核对时间先序并即时证伪旧假说」「路径深度/数量/容量禁止心算」等硬约束。
  - 将系统提示词构建升级为按场景动态装配（`assembleDoagentSystemPrompt`）：只读 `ask` 自动裁剪 `# 发布` 段落，从当前 `skillsRoot` 动态注入已安装技能目录（含同步插件技能，并在非 Kubernetes 目标自动过滤 K8s 技能），仅在交互且允许 `Agent` 时注入只读子 Agent 协作指南，同时消除 `system_prompt.md` 与 `doagentInteractiveOutputPolicy` 的规则重复。

### Fixed

- **保留完整巡检结果**。巡检报告超过普通脚本输出上限时仍完整传输，超出通道容量时明确报错。缺少采集依赖或指标时记录原因和影响。
- **补齐升级前磁盘检查**。创建升级任务前校验 Kubernetes 节点状态，查询失败或磁盘压力阻止调度时停止升级。
- **修正控制台显示与设置保存**。移动端顶栏和安全中心文案按屏宽换行，管理员修改过滤开关及命令策略时一并保存。
- **保留凭据访问保护**。SSH 执行代理继续拦截凭据文件读取，Kubernetes 只读工具继续限制凭据类资源访问。保留管理员配置的命令策略。
- **修复托管清单模式下 `Kubernetes 可用集群：false` 与 `k8s` MCP 工具缺失的平台注入 Bug**：
  - 统一 `targetManifest.effectiveKubernetesAvailable` 作为 `promptFacts()` 与 `resolveDoagentTargetContext()` 的单一判定口径，修复命名空间级 RBAC / 未登记 CMDB 集群目标在 `kubernetes=true` 时仍向系统提示词写入 `Kubernetes 可用集群：false` 的口径分裂。
  - 修复 `target_runtime.go` 在 `kubectl auth whoami` 返回 `Forbidden` 时未回退探测、`probeAgentCluster` 单次瞬时抖动即失败、以及 `runAgentResourceSync` 仅建连探测一次无冷启动重试的问题；并对 `Mode=kubernetes` 且无冲突集群声明的冷启动失真目标允许由实时 `currentTargetRuntime` 自愈，同时修正 `# 诊断` 中与托管清单格式自相矛盾的跳过条件。

## [0.3.316] — 2026-12-24

### Fixed

- **回退 `doagent` 基准至 `0.4.1` 并支持从已固定摘要的 `base-light` 校验复用运行时**：
  - `doagent 0.5.7`（`>= 0.5.0`）切换至 ACP v2 并移除了 `rejectWhenBusy` 准入能力（同会话并发改为自动 `steer_turn`），与当前 `doops-agent` 契约不兼容，`v0.3.315` 已在发布前取消；现将 `backend/runtime-versions.env` 与 `test_doagent_runtime_lock.py` 回退至 `doagent 0.4.1`。
  - 在 `build-agent-image.sh` 与 `backend/Dockerfile` 中新增 `DO_AGENT_RUNTIME_IMAGE` 回退机制：当上游仓库已清理 `DO_AGENT_IMAGE` 时，严格核验 `base-light` 不可变镜像上的 `version` / `revision` / `index.digest` / `platform.digest` 标签、`do-agent --version` 与 `rejectWhenBusy=true` 后复用，避免上游镜像保留策略阻断 `doops-agent` 发布。

## [0.3.315] — 2026-12-24

### Changed

- **更新内置 `doagent` 运行时基线至 `0.5.7`**：因上游 CNB 镜像仓库已清理 `doagent 0.4.1`（`sha256:4989d9f9...`），将 `backend/runtime-versions.env` 与 `test_doagent_runtime_lock.py` 同步更新至不可变 `doagent 0.5.7` 摘要（index `sha256:32feae1c...`、`linux/amd64` `sha256:71db07e2...`、revision `fb82f490af3646895685c75c09a37cfbffe33433`），恢复 `doops-agent` 镜像构建以交付 `v0.3.314` 默认放行命令拦截策略。

## [0.3.314] — 2026-12-24

### Changed

- **内置命令安全拦截规则改为默认全部放行，交由平台管理员按需开关**：
  - 将 `deny_rm_root_filesystem`、`deny_k8s_secret_read`、`agent_self_install_confirm`、`deny_k8s_mutation_in_readonly` 四条内置拦截规则统一收敛至 [guard_policy.go](backend/agent/internal/dispatcher/guard_policy.go)，默认状态全部为关闭（放行），仅保留建议等级（强烈建议开启 / 建议开启 / 按需开启）与风险提示。
  - 复用现有 MongoDB `system_state.sensitive_filter` 文档与 `PATCH /v1/admin/sensitive-filter` 接口保存开关状态，无需新增集合或路由，并在 Gateway `client_tool_call` 执行前即时生效。
  - Agent 侧新增 `DOOPS_ENABLED_GUARDS` 环境变量（默认空）用于显式开启对应规则；`DOOPS_AGENT_SELF_INSTALL_GUARD` 默认值由 `1` 改为 `0`；同步更新管理后台「敏感词过滤」策略开关面板与 `CONFIGURATION.md`。

## [0.3.313] — 2026-12-23

### Fixed

- **对齐 WebSocket 单帧上限与 `doops_agent_prompt` 内联附件总大小限制，消除大附件传输出错断链**：
  - 将 `DOOPS_MAX_WS_MESSAGE_BYTES` 默认值由 `32 MiB` 提升至 `64 MiB`（与 `gatewayMessageQueueMaxBytes = 64 MiB` 一致），并在 Gateway 的 Client RPC（`/v1/rpc`）与 Agent 注册隧道连接统一应用 `SetReadLimit(maxWebSocketMessageBytes())`，彻底解决单个 `25 MiB` 附件经 Base64 编码膨胀至 `33.3 MiB` 触发 WS 帧超限断链的问题。
  - 在 `validateAgentPromptAttachments` 与 Web 控制台 `doops-acp-transport` 统一增加单轮内联附件累计原始大小 `40 MiB` 上限（Base64 编码后约 `53.3 MiB`，稳定低于 `64 MiB` 单帧与队列上限），避免多附件组合触发静默传输失败。

## [0.3.312] — 2026-12-23

### Fixed

- **聚合 `host-security` `/opt` 全局可写文件并修复评分失真与自研容器误报**：
  - `host-security` 扫描脚本按父目录归并 `/opt/*` 全局可写文件（不再因单个解压目录命中 5 个文件提前终止），保留 `/opt` 根目录本身为严重风险，将子目录与解压包内文件降级为 `warning` 并附 `chmod` 建议；排除 DoOps 自身 `doops-agent-*` 容器；将 `docker.sock` 可写挂载与敏感数据库端口 `0.0.0.0` 暴露提升为独立高危根因（`docker-sock` / `docker-port`）。
  - 在 `inspection-scoring` 中补齐 `persistence` / `process` / `docker-sock` / `docker-port` / `auth` / `updates` / `permissions` / `fs-perm` / `host-security-baseline` / `selinux` 根因封顶扣分规则，消除 `fs-perm` 命中 `SEVERITY_FALLBACK.critical`（-45）导致的整站满分清零。
  - 在 DoSecurity 聚合引擎中兼容归并历史缓存巡检记录中的同主机同目录 `/opt/*` 全局可写文件、过滤自身 Agent 容器告警、准确提升 POSIX sh 降级模式下的 `sec.persistence` / `sec.mining` / `sec.process` 级别，并按真实风险优先级排序（将 `UID=0` 特权账号、`docker.sock` 逃逸挂载、敏感端口暴露置顶，不再被权限基线条目淹没）；展示卡片中的受影响对象改为显示主机 IP/名称而非通用 `fs-perm` 标识。
  - 安全中心概览将「查看全部漏洞」更正为「查看全部风险发现」，隐藏与标题完全重复的证据行，并在主机覆盖率低于 50% 时在评分徽章上同步标注覆盖率。

## [0.3.311] — 2026-12-23

### Fixed

- **修复巡检 AI 研判 `verdict` 被临时 SSE 等待提示污染**：在 `monitor_ai_analysis` 清洗逻辑中过滤 `[waiting]` / `[progress]` / `[tool:...]` / `[error] ` 等临时流式状态行，确保最终摘要与结论卡片始终显示真实研判内容。
- **修复脱敏正则 `reSpaceSecret` 误伤中文正文**：将空格分隔凭据匹配值域收敛为 ASCII 可打印字符 `[\x21-\x7E]{8,}`，保留对真实口令与令牌的脱敏拦截，同时避免将「非 Secret 对象来源」「Token 过期提醒」等正常中文描述误替换为 `...REDACTED`。
- **补齐 CLI 列表命令凭据状态字段透传**：`doops asset catalog list` 的 `cliCatalogRow` 保留 `credential_status` / `credential_name`，`doops machines` 的 `cliMachineSummary` 保留非敏感 `ssh_credential` 元数据，与控制面和 Web 控制台保持一致。
- **压缩 MCP `dosql discover` 返回体避免截断**：将 `bound_credentials` 前置并在 MCP 路径省略冗长的 `related_asset_ids` 数组（保留 `related_count`），避免单次返回在第 4 个候选处被截断（Web 控制台仍完整保留 `related_asset_ids` 用于关联凭据匹配）。
- **清理控制台与公开门户提示文案及报告本地化细节**：
  - 移除「文件库」「敏感词过滤」「控制台返回条」「数据库操作面板」中面向用户的 `opaqueSecret` / `modelProvider` / `gitToken` / `gitCheckout` / `mcp_dosql_exec` / `sql_dry_run=true` / `doagent` 等内部标识，统一改为清晰中文描述。
  - 在关闭演示模式的生产环境下，`/` 首页与 `/cases` 案例页不再文案提示用户点击不存在的“在线演示”入口。
  - `/docs` 交互式部署卡片路径文案改为「交互式部署向导」；`security-report` 技能表状态枚举完整映射为中文（正常 / 告警 / 严重 / 执行失败 / 离线 / 已跳过）。

## [0.3.310] — 2026-12-23

### Added

- **全链路显式标记并筛选「缺凭据」资产（机器、数据库目录、K8s 数据库实例、代码仓库与 AI 检索）**：
  - **控制面与 `inventory_search`**：`GET /v1/assets/catalog`（`database`/`repository`）与 `inventory_search` 统一返回只读 `credential_status`（`bound`/`ambiguous`/`public_no_credential`/`missing_credential`）与 `missing_credential` 标识；外部/显式主机数据库不再误挂无关的集群共享凭据；未绑定 SSH 凭据的机器显式输出 `ssh_reason=missing_ssh_credential`，并支持通过 `inventory_search(query="缺凭据")` 一键查出所有缺凭据资产；同时修复 MongoDB `bson.A` 开放端口切片解析以准确展示 `tcp_non_ssh_ports=...`。
  - **Web 控制台**：
    - 「资产台账 → 机器资产」在连通性列与 SSH 凭据列直接展示 `缺凭据` 告警徽章，筛选选项同步标注 `缺凭据`。
    - 「资源与凭据 → 数据库」的 K8s 数据库实例表与「数据库目录」「代码仓库目录」新增常显「凭据状态」列与「缺凭据」筛选器（带缺凭据计数），并在数据库目录行操作提供「配置凭据」直达入口。

## [0.3.309] — 2026-12-23

### Fixed

- **修复机器资产 `ssh_status` 在 SSH 探测失败与 Windows/非 SSH 主机上的假阳性误报**：
  - `inventory_search` 的 `deriveMachineSSHStatus` 改为优先依据 `monitorSnapshotOnline`、`details.reachability` 与 `error_rate` 判定连通状态，并将 `tcp_reachability_probe` 仅开放非 SSH 端口（如 Windows 3389/445/5985/80）的主机精准归类为 `non_ssh`（`ssh_reachable=true` 自动剔除，同时在 `related_machines` 与机器明细中透出 `ssh_reason`、`ssh_credential_name` 与 `last_probe_ms`），消除 AI 反复对不可达主机和 Windows 主机发起无效 SSH 的耗时。
  - 修复机器台账 `populateMongoMachineSampleTimestamps` 将 `reachability=unreachable/auth_failed` 或 `error_rate>=100` 的失败探测计入 `last_sample_ms` 的问题。

### Added

- **打通共享实例数据库凭据的跨业务库只读探索与查询**：
  - 针对绑定在实例默认库（如 MySQL `mysql`、PostgreSQL/Kingbase `postgres`/`kingbase`）且未锁定单一库名的共享数据库凭据，`mcp_dosql_read` 的 `operation=explore` 自动扫描实例下非系统业务库（MySQL 单条 `information_schema` 聚合扫全库，PG/Kingbase 自动探测同实例业务库），并在严格只读模式（`explore`/`inspect`/`query`）下支持直接传入 `database_name=<业务库名>` 查询同实例任意可见业务库；写入操作（`apply`/`migrate`/`backfill`）、单应用库凭据与显式锁定 `database_name` 的授权仍严格保持 fail-closed。

## [0.3.308] — 2026-12-23

### Fixed

- **修复 MySQL `connection_uri` 数据库凭据在 `mcp_dosql_read`/`mcp_dosql_exec` 误报 `dosql_credential_keys_invalid` 并增强 `explore` / `discover` 易用性**：
  - `validDatabaseCredentialKeys("mysql", ...)` 同时兼容标准 `connection_uri` 与传统 `SPRING_DATASOURCE_*` 键集合，解除在线 MySQL 受管凭据的只读与变更阻断。
  - `mcp_dosql_read` 的 `operation=explore` 支持省略 `engine`/`database_name`（自动按凭据 URI 推导，无需猜测 `information_schema`），`keywords` 同时兼容数组与逗号/空格分隔字符串，并在误传 `unknown field "sql"` 时直接提示改用 `statement` 字段；`operation=discover` 优先压缩冗余 K8s 候选行避免结果超限截断。

## [0.3.306] — 2026-12-23

### Fixed

- **修复中文长文本漏洞摘要、整改建议与文件库路径保存触发 `400 invalid_asset_details` 的字节上限缺陷**：
  - Gateway `asset_catalog.go` 为 `kind=vulnerability` 的扩展属性在读写两端放宽单字段 UTF-8 字节上限至 `2048` 字节并允许安全换行符（总记录仍严格受 `8192` 字节上限、凭据明文拦截与非法控制字符校验约束；其他资产类型保持原有 `253` 字节单行契约）。
  - 控制台 `upsertVulnerability` 全面改用 UTF-8 字节感知截断与控制字符清理（`trimCatalogAttrBytes`），防止长中文标题、路径或时间线备注写入失败。

## [0.3.305] — 2026-12-23

### Fixed

- **增强 AI 运维助手断连自动恢复能力（覆盖 Gateway 重启与 Agent 闪断重连窗口）**：
  - 修复 `isRecoverableStreamDisconnect` 未将 Gateway `-32004`（`target offline` 空格格式）与 `Gateway 拒绝连接` 判为可恢复错误导致重连提前中止的问题，并将默认自动重连窗口从 `22.2s` 扩展至约 `75s`（完整覆盖 Gateway 重启 + Agent 隧道重连周期）。
  - 普通问答消息若在送达 Agent 前撞上瞬时 `502/503/504`，重连后经 `attach` 确认 `not_active` 时自动无感重发一次（`apply` 变更操作仍严格 fail-closed 不重放）；会话打开阶段 `metadata` 同步增加瞬时 503 自动退避重试。

## [0.3.304] — 2026-12-23

### Fixed

- **彻底修复漏洞导入与 CMDB 业务系统关联、分类、等级与去重准确性**：
  - 新增确定性 CMDB 资产解析引擎（`resolveVulnerabilityDraftWithCMDB`）：AI 导入与批量对齐时自动对照业务系统（域名 / 端口 / 路径前缀 / 规范别名）、机器台账（IP 与 `sys:` 标签）及代码仓库自动绑定规范 `business_system` 与 `business_system_id`，并主动拦截多系统汇总报告文件名（如「XX套业务系统」「XX等N系统」「及内网业务系统」）误入系统字段。
  - 修复中英文严重等级解析与「标题括号等级 ≠ `severity`」静默冲突，编辑严重等级时自动同步标题中的风险标签，杜绝标题与等级徽章打架。
  - 升级三分类判定逻辑（`inferVulnerabilityAssetKind`）：按漏洞本质与 HTTP/HTTPS 漏洞地址将内网 IP:Port 上的 SQL 注入、XSS、Swagger、Actuator、越权、文件上传等 Web 漏洞正确归入「网站漏洞（`website`）」，不再因目标是 IP 而错归「主机漏洞（`machine`）」。
  - 引入接口路径提取（`endpoint_path`）与跨报告语义去重键（`buildVulnerabilitySemanticKey`），同主机同接口跨报告自动合并去重、同主机不同接口清晰区分。
  - 控制台「安全中心 → 漏洞管理」新增按业务系统与「未对齐 CMDB」筛选、「一键对齐 CMDB 资产」按钮、列表接口路径与未对齐告警徽章，并在漏洞详情抽屉支持直接修改严重等级、关联资产及从 CMDB 台账下拉重新绑定业务系统；同步升级 `vuln-tracker` Skill 规范。

## [0.3.303] — 2026-12-23

### Added

- **网站详情与台账显式标注内网地址数据来源（反代回源 / 内网 DNS / 直连内网）**：
  - 「资产台账 → 业务系统与网站」详情弹窗新增独立「内网地址与来源」列，完整展示每个站点的内网源站地址、数据来源徽章（读取 `internal_source` / `backend_source`，并兼容通用巡检自动推导）及差异化的内网 DNS 记录；主表「内网地址」列、搜索框与 CSV 导出同步透出来源标识。

## [0.3.302] — 2026-12-23

### Performance

- **AI 资产检索、跨主机 SSH 与数据库只读查询效率大幅优化**：
  - **`inventory_search` 升级为带连通态与 1 跳关联图谱检索**：机器资产透出最新监控推导的 `ssh_status`（`ok`/`unreachable`/`no_credential`/`inactive`/`unverified`）与 `has_ssh_credential`，新增 `active_only`、`has_ssh_credential`、`ssh_reachable`、`include_related`（系统/网站一步展开关联机器与数据库）及 `match_mode`（多关键词严格 AND 为 0 时自动回退相关性排序 OR），`kb_read` 同步支持多词 OR 回退。
  - **普通 AI 助手会话开放只读 `mcp_dosql_read`、Kingbase/OpenGauss 兼容与一键结构探索 `explore`**：经新增 `gateway/credential/dosql_read_acquire` 按次签发临时 `0600` 运行时凭据（不触碰 K8s Secret、零密码明文进模型），`operation=explore` 单次调用即可返回实例库列表、按中英文关键词排序的命中表/注释/字段与脱敏样例行，将多轮串行 `ssh_exec` + 手工 SQL 探测压缩为 1–2 轮。
  - **`ssh_exec` 同会话失败主机负缓存短路**：同会话内已确认 `ssh_connection_reset`/`refused`/`no_route`/`machine_login_not_found` 的主机重复调用即刻短路返回（支持 `force_retry=true` 显式覆盖），消除反复撞死机耗时。

### Security

- **4 层纵深 Shell AST 密码脱敏与远端凭据文件防窃取护栏**：
  - 基于仓库已有 `mvdan.cc/sh/v3` 新增 **Layer-0 远端凭据文件读取阻断**（`inspectShellCredentialFileRead`），在 `ssh_exec` 侧拦截对 `.kbpass`、`.pgpass`、`.my.cnf`、`.netrc`、`id_rsa`、`/etc/shadow` 等本地密码/私钥文件及编码绕过管道（如 `cat .kbpass | od -c` / `base64` / `xxd`）的读取，同时放行 `ls`/`stat` 等纯元数据诊断。
  - 新增 **Layer-1 Shell AST 语义脱敏器**（`redactShellCommandSecrets`，支持递归解析 `sh -c`/`su -c` 嵌套命令）并增强 `redactSecretText`（Layer-2）：完整覆盖 `ksql`/`psql -W`、`sqlcmd -P`、`mysql -p`、`redis-cli -a`、`mongosh -p`、`sshpass -p`、`curl -u`、`docker login -p`、带引号 `--password`、`.pgpass`/`.kbpass` 五段冒号凭据行及主流云与模型厂商令牌前缀（`sk-ant-*`、`hf_*`、`nvapi-*`、`gsk_*`、`xai-*`、`AKLT*`）。

## [0.3.301] — 2026-12-23

### Added

- **网站巡检全链路透出内网地址（源站/回源/解析 IP）并支持按内网地址检索**：
  - 「资产台账 → 业务系统与网站」新增「内网地址」列（自动解析巡检结果中的 `internal_url` / `backend_url` / `upstream_url` / `resolved_ip` 与 `dns_internal`），支持直接按内网 IP/端口搜索，并在站点详情弹窗与 CSV 导出同步展示。
  - 「监控中心 → 业务态势」异常网站列表同步展示对应内网地址；「自动化 → 巡检记录」通用表格中文字段映射补齐 `internal_url` / `backend_url` / `upstream_url` / `resolved_ip` / `dns_internal` 等列标题。
  - 内置 `inspect-app-web` 巡检脚本为每个探活站点补充 `resolved_ip` 解析 IP 字段。

## [0.3.300] — 2026-12-23

### Security

- **Agent 本机回环内存模型密钥代理（真实 API Key 零落盘）**：新增进程内 `modelVaultProxy`（仅绑定 `127.0.0.1` 临时端口），`modelProvider`（含平台默认与个人 BYOK `u_<hash>_*` 槽位）物化后真实上游 `apiKey` 仅驻留于 `doops-agent` 进程内存，`/root/.agent/settings.json` 仅写入回环代理地址与按槽位隔离的随机不透明令牌（`dvp_*`）；透明支持 OpenAI（`Bearer`）、Anthropic（`x-api-key`）、Gemini（`x-goog-api-key`/`?key=`）鉴权替换与 SSE 流式透传，支持跨槽位隔离、吊销即时失效、进程重启自动清理失效端口与旧版明文配置启动即迁入内存清除，运行期脱敏器同步覆盖内存真实密钥与落盘代理令牌。
- **移除硬编码对象存储默认桶**：移除代码与文档中残留的特定账号默认 COS 桶名，`DOOPS_COS_BUCKET` 改为启用 COS 时的显式必填项（未配置即以 `cos_not_configured` 失败关闭），并在 `backend/test/test_stale_contracts.py` 新增防回归守卫。

### Fixed

- **对齐 `dispatcher` 命令策略契约**：移除 `blockRules` 中新增的 `read_agent_model_settings` 静态拦截（遵循 `doops exec` 仅拦截根目录删除的开放契约），继续由运行期无锁 `activeModelSecretScrubber` 在 `doops_shell`、`doops_bg`、交互式终端 PTY 与全局 `redactSecretText` 链路实时清洗平台与个人 BYOK 模型密钥（含明文、3 偏移 Base64 与 Hex 编码）。

## [0.3.299] — 2026-12-23

### Added

- **Gateway 内置 `/v1/cos/object` HMAC 签名流式对象代理与统一控制面 Helm Chart**：
  - 当 `DOOPS_COS_ENDPOINT` 指向集群内私网 `http://` MinIO（或显式开启 `DOOPS_COS_RELAY_ALWAYS=true`）时，`doops_cos` 自动通过现有 `/v1/cos/object` 路由以短期 HMAC-SHA256 签名流式透传 `GET`/`PUT` 对象（绑定方法、key、精确长度与过期时间），无需再为 MinIO 单独暴露跨命名空间 Ingress 或配置 `hostAliases` 绕过外层 WAF；现有 CLI 与在线 Agent 零改造开箱即用。
  - 新增平台中立的统一控制面 Helm Chart（`backend/deploy/helm/doops-control-plane/`），将 `doops-gateway`、`doops-web` 与 `Ingress` 收口为单份 `values.yaml` 声明式管理（全量凭据仅通过 `existingSecret` 引用）。

### Security

- **强化全局密钥脱敏、共享 Agent 模型密钥隔离与文件库对象存储防泄露边界**：
  - **共享 Agent 模型密钥防窃取**：在 `backend/agent/internal/dispatcher` 新增内置规则 `read_agent_model_settings`，拒绝经 Shell 直接读取 `/root/.agent/settings.json` 与 `model-providers*.json`；新增无锁运行期 `activeModelSecretScrubber`（同步已下发平台与个人 BYOK 模型 `apiKey` 的明文、3 偏移 Base64 与 Hex 编码），在 `doops_shell`、`doops_bg`、交互式终端 PTY 与全局 `redactSecretText` 链路实时清洗输出。
  - **补齐全局脱敏引擎盲区**：`redactSecretText` 新增对 JSON/YAML 引号包裹键值（如 `{"password": "...", "apiKey": "..."}`）、DoOps/钉钉/国产云/模型网关令牌前缀（`dgw_user_*`、`doops_*`、`SEC*`、`LTAI*`、`AKID*`、`cap_*`）以及 `mysql -p` / `redis-cli -a` 紧贴口令的自动脱敏。
  - **加固文件库 OSS/S3 与隧道网关错误边界**：禁止 `endpoint`/`internal_endpoint` 与 `doops_file_library_pull` 访问云元数据与链路本地地址（`169.254.0.0/16`、`fe80::/10`、`100.100.100.200` 等），阻断拉取跨主机 302 重定向 SSRF；对 `sanitizeS3Error`、文件库与 `tunnel_gateway_bridge` 错误返回统一脱敏；为 `/v1/file-library/download` 增加 `Content-Security-Policy: default-src 'none'; sandbox`、HTML/SVG 强制 `attachment` 防存储型 XSS 与文件名头注入清理，并为 `presign-get` / `download` 补齐只读审计。
  - **清理残留内网示例 IP 与资产名**：将代码注释与测试夹具中残留的特定内网段 IP（`172.16.50.*`、`172.16.99.*`、`10.80.1.1`）及真实业务主机名统一替换为 RFC 5737 示例地址，并在 `backend/test/test_stale_contracts.py` 新增防回归守卫。

## [0.3.298] — 2026-12-23

### Fixed

- **对象存储文件库支持内网/受限反代场景下的同源流式分片上传与下载兜底**：新增 `/v1/file-library/upload/part` 与 `/v1/file-library/download` 及 BFF 原始二进制流透传；当外部浏览器无法直连 S3/MinIO 域名或被 WAF/CORS 拦截（如返回 403/483）时，1 GiB 并发分片上传、在线预览与下载自动无感切换为同源流式经 Gateway 内网直达对象存储，内网与外网访问 100% 畅通。

## [0.3.297] — 2026-12-23

### Added

- **文件库支持按 Agent 关联 OSS / S3 Bucket 与 1 GiB 并发分片直传**：
  - **一 Agent 一 Bucket（零新增表、凭据零明文）**：新增 `/v1/file-library/*` 控制面接口与 BFF `/api/file-library/[[...path]]`，支持平台管理员将任意 Agent 绑定至独立 S3/OSS/MinIO/RustFS Bucket（或共享桶前缀），连接凭据复用加密托管 `opaqueSecret`（前端与 Agent 均仅持短时预签名 URL，绝不接触 AK/SK），绑定元数据存入既有 `inventory_resource_catalog`（`kind=file_library_bucket`）。
  - **1 GiB～5 GiB 浏览器并发分片直传**：单文件 >16 MiB 自动启用 S3 Multipart 16 MiB × 4 路并发直传（支持实时进度、MB/s 速率显示、中止自动 `AbortMultipartUpload` 回收碎片，并内置反代 CORS 未暴露 `ETag` 时的服务端 `ListParts` 自动兜底）。
  - **Agent 内网高速流式拉取与 ETag 缓存**：新增内部工具 `doops_file_library_pull`，支持「同步到 Agent」及「问 AI / AI 解析漏洞」前自动从内网对象存储流式原子落盘至 `/data/doops/files/`（ETag+大小命中免重复拉取）；文件库快捷目录新增 **部署包 (`releases/`)**，未绑定 OSS 的 Agent 自动保持本地 PVC 模式。

## [0.3.296] — 2026-12-23

### Added

- **对象存储客户端支持自建 MinIO Path-Style 与集群内私网 HTTP 端点**：新增 `DOOPS_COS_FORCE_PATH_STYLE`（默认 `false` 保持腾讯云 COS Virtual-Host 兼容；设为 `true` 启用 Path-Style）与 `DOOPS_COS_ALLOW_INSECURE_HTTP`（默认 `false` 强制 HTTPS；显式开启时仅放行 `.svc` / `.svc.cluster.local` / 私网 IP / `localhost` 集群内部端点，公网明文 HTTP 仍严格拒绝）。

### Changed

- **开源卫生清理与平台中立文档完善**：
  - 移除交付验收专用的 `backend/docs/DOOPS_ACCEPTANCE_USER_MANUAL.md`，全面清理代码注释、控制台文案、演示数据、插件默认配置、文档与测试夹具中的特定客户机构名、内部域名及厂商命名，并在 `backend/test/test_stale_contracts.py` 扩展扫描范围（含 `backend/tunnel-gateway` 与 `backend/dosqlir`）及客户品牌防回归守卫。
  - 在 `backend/docs/MODEL_STANDARDS.md` 补充通过外部模型网关（如 LiteLLM / OneAPI / AgentCloud ModelGateway 等 OpenAI/Anthropic 兼容网关）实现统一 Token 计量与配额治理的标准说明；在 `backend/docs/DOOPS_API_GUIDE.md` 补充外部 AI 平台与 IM 机器人通过标准 REST API、WebSocket JSON-RPC（`doops_agent_prompt`）与签名 Webhook 集成的平台中立指南。

## [0.3.295] — 2026-12-23

### Changed

- **统一持久化「文件库」替代双轨知识库与文件工作区**：
  - **架构收口（文件只存文件系统、不入库）**：每台 Agent 通过 `DOOPS_DATA_DIR`（默认 `/data/doops`）与 `DOOPS_FILE_LIBRARY_ROOT`（默认 `/data/doops/files`）拥有独立持久化文件库目录，自动初始化 `knowledge/`、`security-reports/{host,code,web}/`、`exports/`、`shared/`，支持任意目录嵌套读写与路径穿越防护；`mcp_doops_kb_read` 优先直读本地持久化文件库。
  - **Helm Chart 持久化卷支持**：`backend/deploy/helm/doops-agent` 新增 `persistence` 配置（`enabled`/`existingClaim`/`storageClass`/`size`/`mountPath`）与 PVC 模板；启用 `ReadWriteOnce` 块存储时 Deployment 自动切换 `Recreate` 策略，防止升级抢盘卡死。
  - **控制台合并为唯一「文件库」入口**：移除侧边栏独立「知识库」，合并为 Core 核心「文件库」（保留 `?view=console&tab=kb` 兼容跳转），提供「持久化文件库 / 当前会话沙箱」双视角、诚实持久卷状态与剩余空间指示、快捷目录、Markdown 预览/编辑/分屏、PDF 与图片在线预览、一键「问 AI」/「AI 解析漏洞」及旧版数据库文档一次性迁出按钮。
  - **漏洞管理与文件库双向打通**：安全中心漏洞报告上传落盘至持久化文件库 `security-reports/{host,code,web}/`，漏洞详情抽屉新增「在文件库中打开」直达原始报告原件；同步更新 `skills/agent/vuln-tracker/SKILL.md` 与配置文档。

## [0.3.294] — 2026-12-23

### Changed

- **漏洞管理升级为持久化知识库归档与「主机漏洞 / 代码漏洞 / 网站漏洞」三大分类视图**：
  - 报告上传目标改为持久化知识库目录 `/root/kb/security-reports/`（不再随临时会话工作区清理丢失），上传后自动唤起 AI 从知识库解析并按三大分类输出 `doops-vuln-import` 清单。
  - 安全中心「漏洞管理」新增 **全部 / 主机漏洞 / 代码漏洞 / 网站漏洞** 分段筛选栏（带实时计数）、表格分类徽章、详情抽屉分类调整及 CSV 分类/知识库路径导出。
  - 同步更新 `skills/agent/vuln-tracker/SKILL.md` 契约规范。

## [0.3.293] — 2026-12-23

### Fixed

- **修复 Gateway 反向通道未放行 `gateway/kb/read` 导致 `mcp_doops_kb_read` 调用超时**：在 `GatewayAgent` 反向 RPC 分发白名单 `isGatewayReverseRPCMethod` 中注册 `gateway/kb/read`，使线上 Agent 会话调用 `mcp_doops_kb_read`（`list`/`search`/`read`）即时直连控制面 MongoDB 知识库。

## [0.3.292] — 2026-12-23

### Changed

- **更新内置 `doagent` 运行时基线至 `0.4.1` 并修复 CI 回归用例**：同步 `backend/runtime-versions.env` 不可变摘要至 `doagent 0.4.1`（`429` 退避重试、SSE 异常容错与 MCP 工具增强），补录 `vuln-tracker` 至 `agentRuntimeImageSkills` 并对齐巡检摘要与代理 Webhook 静默测试断言。

## [0.3.291] — 2026-12-23

### Added

- **控制面持久化运维知识库全链路闭环**：
  - **控制面持久化与三级作用域（零新增集合）**：知识库文档从 Agent 容器临时本地目录 `/root/kb` 升级为 Gateway MongoDB `assets` 集合（`kind=knowledge_document`）持久化存储，支持 `global`（全局共享：全员可读、平台管理员可写）、`cluster`（集群共享）与 `target`（当前目标）三级作用域鉴权，跨 Agent 升级与容器重建不丢失，且在目标 Agent 离线时控制台与 CLI 仍可正常浏览、检索与编辑。
  - **完整 REST API、CLI 与回收站恢复**：新增 Gateway `/v1/kb`、`/{id}`、`/{id}/restore` 与 BFF `/api/kb` 接口及 `doops kb`（`list`/`get`/`write`/`delete`/`restore`）子命令，支持安全一级目录路径（如 `postmortems/...`、`runbooks/...`）、分类（运行手册/故障复盘/架构说明/基线白名单/通用）、标签、服务端多关键词全文检索（含命中摘要）、乐观锁并发冲突校验（`expected_revision` / `409 kb_revision_conflict`）与回收站一键恢复。
  - **AI 助手、全局搜索与巡检研判全面打通**：通过反向通道 `gateway/kb/read` 将 `mcp_doops_kb_read` 升级为控制面 `list`/`search`/`read`（保留离线单机本地回退），将 `knowledge` 纳入 `mcp_doops_inventory_search` 全局检索，修复对话「沉淀复盘」嵌套路径写入失败并支持写入后一键「在知识库中打开」、修复 `@` 引用工具名与目录路径校验，并在自动化巡检 Stage-2 AI 批次研判自动召回同作用域相关基线/复盘摘要作为辅助参考。

## [0.3.290] — 2026-12-23

### Added

- **安全中心新增「漏洞管理」与 AI 对话驱动的漏洞报告上传解析入库（Phase 2）**：
  - 零新增 SQL 表，复用 `inventory_resource_catalog` 新增标准 `vulnerability` 资源类型（按规范化 `fingerprint` 幂等去重、保留状态/等级/来源校验与处置时间线），并新增 `skills/agent/vuln-tracker/SKILL.md` 规范漏洞解析与资产对齐。
  - 安全中心新增「漏洞管理」分区，提供待处理高危/超期/待复测/已关闭 4 项 KPI、筛选主表、详情与生命周期流转抽屉（`待确认 → 待修复 → 修复中 → 待复测 → 已关闭 / 已豁免`）、CSV 导出及一键让 AI 核实与协助修复。
  - 支持「上传报告（AI 解析入库）」：将 PDF/Word/Excel/HTML/Markdown/截图分片上传至在线 Agent 工作区 `.doops/vuln-reports/`，自动唤起 AI 对话解析报告、关联现有资产台账并输出 `doops-vuln-import` 清单，用户在对话中微调确认后可一键写入系统漏洞库；同时支持将「巡检风险发现」及「巡检执行报告」异常项一键转入漏洞管理台账。
  - 定时安全态势简报（`plugins/security-posture-digest`）自动聚合超期未关闭漏洞与高危超期统计，并在钉钉简报中分级预警。
- **全站统一 AI 追问调度与无损回程闭环（Phase 1）**：
  - 巡检执行报告（`MonitorRunDetail`）新增「AI 批次研判」卡片内置追问输入框、按本轮结果动态生成的快捷追问胶囊及异常行「追问 AI」按钮；后端 `monitorRunAIAnalysis` 落盘 `session_id`、`target_cluster`、`target_instance`，支持一键直发并续聊原 `run-ai-<runId>` 研判会话，同时为会话过期或研判降级场景自动补齐精炼巡检事实与关联 Skill 提示。
  - 控制台收口全站通用的 `ReturnOrigin` 统一返回栏与 `openAiFollowUp` 调度入口，支持跨目标保留专用会话与直发/预填双模式，并打通执行报告、安全中心、场景插件、资源目录、概览页跳入 AI 助手后一键无损返回原现场（保留子 Tab 与报告 ID）。

### Changed

- **`doops-agent` Helm Chart 默认启用容器资源配额并支持按节点规模覆写**：`backend/deploy/helm/doops-agent` 新增 `resources` 配置项（默认 `requests: 250m / 512Mi`、`limits: 2 / 2Gi`）及 JSON Schema 校验，避免新装 Agent 落入 `BestEffort` 驱逐风险；`adopt_agent.py` 收编存量 Deployment 时自动保留已有 `resources` 配额，并补充 `CLUSTER_INSTALL_GUIDE.md` 分级规格建议。

## [0.3.289] — 2026-12-22

### Added

- **新增独立插件 `plugins/security-posture-digest/`（安全态势监控），正式形成「人员操作 × 系统运维 × 安全态势」三维度通知体系**：
  - 新增通用只读安全聚合输入 `security_posture_digest`（`DOOPS_CATALOG_SECURITY_POSTURE_DIGEST`），按平台动态启用的 `category=security` 技能实时汇聚 DoSecurity 四大安全支柱（暴露面与漏洞、主机与云原生运行态、代码与供应链、边界防线与数据安全）未恢复异常及 Gateway 登录暴破/越权拦截，零硬编码 Skill 名称、零新增数据库集合。
  - 区分高危活跃威胁与常规补丁/权限基线（仅活跃入侵、高危漏洞、边界设备故障或高频暴破触发红标 `@所有人`，常规待更新软件包与权限整改以温和提醒播报），全部安全支柱无异常时自动静默。
  - `plugins/system-health-digest/` 默认关闭 `INCLUDE_SECURITY_RUNS`，并按 Skill 真实分类精准剥离安全类巡检，避免安全补丁混入系统运维告警，同时自动清理资产名中冗余的 `· ... Skill` 后缀。

### Changed

- **全面优化控制台插件图标配置与钉钉三维度卡片视觉识别**：
  - 将声明式插件静态 Lucide 图标白名单（`pluginIconAllowlist` / `CONSOLE_NAV_ICONS`）扩展至 26 个，新增 `user-check`、`heart-pulse`、`shield-alert`、`bell`、`file-code`、`mail`，消除侧边栏与应用中心中 `eye` / `activity` / `shield` / `layers` 撞车问题（人员操作监控 `user-check`、系统运维监控 `heart-pulse`、安全态势监控 `shield-alert`、代码安全报告 `file-code`、邮件服务 `mail`、镜像发现 `box`）。
  - 钉钉群通知卡片为三个监控维度与实时治理事件分配互斥主图标：`👤` 人员操作监控、`🖥️` 系统运维监控、`🛡️` 安全态势监控、`🔑` 凭据安全、`⚙️` 平台管理、`🔒` 认证安全、`🚨` 仅用于严重告警，同一群内一眼分辨通知维度。

## [0.3.288] — 2026-12-22

### Added

- **新增独立插件 `plugins/system-health-digest/`（系统运维监控），与「人员操作监控」形成双维度推送体系**：
  - 新增通用只读目录输入 `fleet_health_digest`（`DOOPS_CATALOG_FLEET_HEALTH_DIGEST`），直接复用 Gateway 实时监控快照、Agent 在线状态、打开阈值告警与近 24 小时未恢复异常巡检（自动剔除已恢复计划与汇总类插件自身），无需重复扫描全量主机，零新增数据库集合。
  - `plugins/system-health-digest/` 按管理员设定的 CPU/内存/磁盘/GPU 水位线与回溯窗口定时汇总离线 Agent、高水位热点机器与 K8s/主机/网站/安全异常，全部健康时自动静默不打扰。
  - 钉钉简报与 Stage-2 AI 研判全面区分「**人员操作监控**（`digest_kind=activity`）」与「**系统运维监控**（`digest_kind=health`）」两个维度：均采用自然、平实、非模板化的中文口头同步风格，常规提醒不 `@所有人`，仅真实严重异常才触发红标预警；同时在 MongoDB 审计查询层补充排除 `ssh-mon-*`/`ssh-cmd-*`/`tcp-mon-*` 等主机监控自动会话，彻底杜绝批量探活误报旁路操作。

## [0.3.287] — 2026-12-22

### Changed

- **消除行为监控“僵化套模板”与误报拔高风险**：
  - 修正 `rm -rf` 规则边界：仅对真实顶层系统目录（`/`、`/*`、`/etc`、`/usr`、`/var`、`/bin`、`/boot`、`/root`、`/home`）触发高危告警，不再把清理 `/tmp/...`、`/root/ws/...`、`/opt/<app>/dist` 误判为「破坏性删除系统/根目录」；日常工作区文件编辑、常用工具包安装（如 `apt-get install dmidecode`）与环境排查回归常态记录，不再强行拔高为告警或高危。
  - 保留 AI 会话与命令的真实业务意图（不再用固定风险标签覆盖原始上下文），并将多行粘贴的常规只读探测（`hostname`/`java -version`/`command -v`）与控制台工作区列举彻底滤净。
  - 重写 Stage-2 AI 简报指令与钉钉卡片基调：去掉机械的三段式表单（“操作资源/做了什么/风险判断”），以自然、平实的运维口头同步风格按人汇报；常规操作发平静简报且不 `@所有人`，仅真实确认高危/非法行为才触发红标预警。

## [0.3.286] — 2026-12-22

### Changed

- **行为监控通知全面“说人话”改造与默认仅监控非管理员账号**：
  - `target_audit_sessions` 审计上下文新增 `is_admin` 角色标记；`plugins/agent-activity-audit` 新增 `EXCLUDE_ADMINS`（默认 `true`），默认排除平台管理员的日常运维操作，聚焦普通成员与业务账号行为。
  - 深化系统正常行为理解与去噪：过滤裸 `doops_terminal op=open`、`kubectl rollout history/status`、只读 HTTP 健康探测、常规硬件/环境只读查询与纯只读 AI 咨询，合并同类重复命令并转换为通俗中文资源与动作描述。
  - 重构 Stage-2 AI 简报指令与钉钉 `auth_security` 卡片排版：移除「平台自动化巡检」「核查统计」「巡检批次」与原始 Shell 命令流水，直接以清晰可读的中文简报展示 **谁（非管理员）× 使用哪个 Agent × 操作什么资源 × 做了什么事 × 风险判断** 及报告直达链接；修正高速脚本误报 `fast_item` 盲区问题。

## [0.3.285] — 2026-12-22

### Fixed

- **高频巡检节点身份审计防挤占与终端转义噪音清理**：
  - `queryMongoTargetAuditSessionsForTarget` 在 MongoDB 查询层直接排除 `skill-inspect-*`、`run-ai-*`、`monitor-*`、`internal`/`system`/`proxy` 及终端/元数据轮询记录，确保在挂载多条高频巡检计划的中心 Agent（如 `admin`）上人工会话不会被巡检流水挤出回溯上限。
  - `plugins/agent-activity-audit` 自动剥离交互终端粘贴转义符（`[200~`/`[201~`）并折叠控制台文件浏览器工作区列举探针（`mkdir -p '/root/ws/...'; ls -1Ap`）。

## [0.3.284] — 2026-12-22

### Changed

- **行为审计简报与基础设施巡检场景隔离**：带有 `has_meaningful_activity` 声明的行为审计类 `inspection.run.finished` 自动归类为 `auth_security` 场景，常规基础设施巡检保持 `observability` 场景；钉钉端点仅订阅 `auth_security` 等业务安全场景即可精准接收行为简报，不被集群/主机/防火墙等高频基础巡检刷屏。

## [0.3.283] — 2026-12-22

### Added

- **新增独立插件 `plugins/agent-activity-audit/`（Agent 操作行为监控与异常审计）**：
  - 遵循 DoOps 外部解耦插件规范，支持按需打包安装并在「应用看板 / 自动化定时计划」中自选监控的 Agent 与执行周期（默认每 30 分钟一次），支持管理员在线维护自定义违规规则与白名单（零 DDL）。
  - 新增通用系统目录输入 `target_audit_sessions`（`DOOPS_CATALOG_TARGET_AUDIT_SESSIONS`），由 Gateway 按目标下发脱敏且去噪的用户会话身份映射，与 Agent 本地 `/root/.doops/audit/*.log`、AI 会话轨迹及可选宿主机 `auth.log`/`secure` 关联分析，明确呈现「谁（真实用户名）在哪个 Agent 操作了什么资源」，检出破坏性删库/删系统目录、审计篡改、凭据窃取/外传、反弹 Shell、持久化后门与旁路登录等非法行为。
- **定时巡检行为简报与空闲静默**：
  - `inspection.run.finished` 事件透传受检 Agent 列表、脱敏操作行为明细与 Stage-2 AI 行为研判摘要，并在钉钉卡片中结构化排版展示（高危/疑似非法行为支持触发 `@所有人`）。
  - 定时巡检在周期内无人工实质操作且无告警/离线时自动进入空闲静默（`quiet_idle`），记录事件台账但不再向钉钉推送空报垃圾消息。

### Fixed

- **修复钉钉通知展示原始 `usr_xxx` 用户 ID 与内部通道刷屏问题**：
  - 补齐 `internal_call`、`git_tunnel`、`proxy_tunnel`、`upgrade_audit` 的用户名与业务活动语义；在控制面事件入队处统一回填缺失的 `actor_username`，杜绝向钉钉输出原始 `usr_xxx` ID。
  - 彻底抑制 `doops_skill_sync`、`doops_mcp_sync`、`doops_skill_exec`、`doops_cos_sync`、`doops_credential_*`、`doops_agent_prompt mode=metadata`、`doops_agent_upgrade phase=observe/verify` 及代理流量等内部噪音。
  - 钉钉操作通知卡片显式拆行展示 **目标 Agent（`cluster / instance`）** 与 **操作资源**，便于管理员一目了然掌握操作影响面。

## [0.3.282] — 2026-12-22

### Added

- **出站通知支持钉钉群机器人渠道与「用户 × 场景 × 操作」结构化通知**：
  - 在既有 `outbox` 聚合集合与 `webhookDispatcher` 底座上新增渠道适配层（`webhook_provider.go`、`webhook_dingtalk.go`、`webhook_activity.go`），支持 `provider=dingtalk` 自定义机器人：自动计算 `timestamp + sign`（HMAC-SHA256 + Base64 + URL 编码）动态加签，将平台事件渲染为可读中文 Markdown 卡片（含操作用户与来源渠道、业务场景与目标作用域、安全白名单操作摘要、执行结果/耗时与控制台审计链接），精确解析 HTTP 200 下的钉钉 `errcode`（区分安全拒签 `310000`、无效 Token `300001` 与限流 `130101`），并内置单端点 18 条/分钟防限流保护。
  - 扩展事件目录与活动语义：为 `execution.finished` / `execution.outcome_unknown` 补齐用户名、来源渠道、11 类业务场景与脱敏操作摘要（屏蔽终端轮询与分片上传噪音，严禁外发命令原文、AI Prompt 与凭据值）；补齐 MongoDB 路径下 `agent.connected`/`agent.disconnected` 触发；新增 `admin.mutation`、`credential.changed`、`auth.event` 与 `background_task.finished` 四类平台事件。
  - 端点新增场景白名单（`scenarios`）、仅变更/高危/异常过滤（`mutation_only`）、排除系统内部任务（`exclude_internal`）、指定用户过滤（`actor_usernames`）及钉钉加签密钥加密存储（`sign_secret_ciphertext`，写后不可读）与 `@手机号`/`@所有人`/关键词选项，并同步更新 Web 控制台「出站 Webhook」表单（含一键场景预设）与 `doops admin webhook` CLI 参数。

### Fixed

- **修复 Webhook 永久失败状态误判为已送达**：修正 `webhookDispatcher.deliver` 对不可重试错误（如 HTTP 4xx、TLS 校验失败、钉钉 `310000`/`300001` 拒绝）的终态写回逻辑，确保正确标记为 `failed` 并记录 `error_category`。

## [0.3.281] — 2026-12-22

### Fixed

- **改用只读 Unix Domain Socket（`guard.sock`）查询临时测试会话确认状态**：`do-agent` 启动 `/app/doops-shell` 子进程前会擦除 `DO_AGENT_MUTATION_AUTHORITY_SECRET`，因此将临时测试会话确认状态统一收敛到 `doops-agent` 进程内只读 Unix Socket（`0600`，无写接口、不依赖环境变量密钥），确保“未确认前确定性拦截、用户明确确认临时测试后仅放行当前会话、其他未确认会话持续拦截”全链路生效。

## [0.3.280] — 2026-12-22

### Fixed

- **加固 K8s RBAC 治理控制节点并发重试与自然语言规划降级**：
  - 为 `k8s_rbac_governance` 的探测、预演（`--dry-run=server`）、应用、旧绑定清理与 `auth can-i` 核验补齐面向控制节点并发 `target busy` 的退避重试，并将内部执行审计归属至真实管理员身份；
  - 修复同集群控制节点临时繁忙或探测异常时被误回退为 `self=true` 进而误报 `rbac_self_mutation_blocked` 的缺陷，持久繁忙时清晰返回 `503 controller_target_busy`；
  - 在自然语言规划层对模型输出做规范化预校验，遇到非规范 JSON 字段时自动无缝降级至确定性规则解析器。

## [0.3.279] — 2026-12-22

### Fixed

- **修复已确认临时测试会话的 HMAC 放行签名读取**：`doops-agent` 在启动时将 `DO_AGENT_MUTATION_AUTHORITY_SECRET` 读入内存变量后即从进程环境擦除，改为通过 `ConfirmAgentSelfInstallForSessionWithSecret` 显式传入进程内存密钥签发会话确认标记，并在按需重启 `do-agent` 时同步注入 `DOOPS_AGENT_SELF_INSTALL_GUARD=1`，实现“未确认硬拦截、用户明确确认临时测试后仅放行当前会话”的完整闭环。

## [0.3.278] — 2026-12-22

### Fixed

- **清理 `lib/k8s-rbac.test.mjs` 中的示例域名为合成占位域（`doops.example.com`）**：确保公开仓库零私有部署域名泄漏契约测试（`test_public_repo_does_not_leak_private_deploy_endpoints`）全线通过。

## [0.3.277] — 2026-12-22

### Fixed

- **补齐配置文档与前端单测入口契约**：在 `backend/docs/CONFIGURATION.md` 登记 `DOOPS_AGENT_SELF_INSTALL_GUARD` 与 `DOOPS_AGENT_SELF_INSTALL_STATE_DIR`，并在 `package.json` 的 `test:console` 登记 `lib/terminal-ws.test.mjs`，使发布 CI 契约全线通过。

## [0.3.276] — 2026-12-22

### Added

- **上线 Kubernetes 原生 RBAC 权限治理闭环（界面可视化 + 自然语言双模式控制）**：
  - **Gateway 独立治理控制器（`k8s_rbac_governance.go`，零新增数据库表与 God Object 方法）**：新增管理员专属审计接口 `GET /v1/admin/k8s-rbac/inspect`、`POST /v1/admin/k8s-rbac/plan` 与 `POST /v1/admin/k8s-rbac/apply`，实时探测目标 Agent 的 `ServiceAccount` 身份、全部 `ClusterRoleBinding`/`RoleBinding`、命名空间覆盖范围与关联用户，自动识别并告警「`cluster-admin` 或 Secret 权限暴露给普通用户」的高危配置；
  - **界面可视化矩阵 + 自然语言受控编排**：在「平台管理 → K8s 权限」（及「Agent 实例」「权限」行内快捷入口）支持按预设（`应用运维（推荐，默认禁 Secret）`/`只读排障`/`命名空间管理`/`自定义 8 类资源矩阵`）勾选集群真实命名空间，或直接用自然语言查询/收窄/扩容 K8s 资源权限；全部变更均先经同集群高权限控制 Agent 执行 `kubectl apply --dry-run=server` 预演、生成带 `plan_digest` 防篡改校验的 Diff 与 YAML、阻断控制节点自锁（`rbac_self_mutation_blocked`），确认应用后自动执行 `kubectl auth can-i` 实时核验；
  - **首次接入可视化受限 RBAC 生成器**：「平台管理 → 首次接入」新增交互式 Helm `values.yaml` 与安装命令生成器，支持一键输出按 `rbac.namespaces` 命名空间隔离且关闭特权容器的 GitOps 配置。

## [0.3.275] — 2026-12-22

### Security

- **为 DoOps Agent 自身安装软件限制补齐运行时硬门禁与防伪造会话确认（`doops-shell` AST 校验 + HMAC 会话令牌）**：
  - 在 `do-agent` 容器入口启用 `DOOPS_AGENT_SELF_INSTALL_GUARD=1`，由 `/app/doops-shell` 基于 Shell AST 在执行前确定性拦截未获确认的容器本地包安装（`apt`/`apt-get`/`dpkg`/`apk`/`yum`/`dnf`/`pip`/`npm`/`go install`/`cargo install` 及 `curl|wget ... | sh`），即使小模型忽略系统提示词也绝不落地执行，同时放行 `kubectl`/`helm`/`ssh`/`docker`/`nsenter` 等规范远端或集群部署与只读/卸载命令；
  - 仅当用户在对话中明确确认「仅用于临时测试且知晓定期升级与清理风险」后，才由 `doops-agent` 使用进程独享的 `DO_AGENT_MUTATION_AUTHORITY_SECRET` 签发该会话专属的 HMAC 临时测试放行标记（子进程无法读取密钥或伪造），并对未确认的同类请求在当前轮自动叠加行内停步确认提示。

## [0.3.274] — 2026-12-22

### Added

- **Web 终端升级为原生二进制 WebSocket 全双工架构（对齐 Teleport / JumpServer / ttyd 最佳实践）**：
  - **Gateway 原生二进制 WSS 终端通道（`POST /v1/terminal/ws-ticket` + `GET /v1/terminal/ws`）**：采用 30 秒一次性短期 Ticket 鉴权（防重放、同源校验、不在 URL 暴露长效 Token）与 1 字节帧头二进制协议（`0x00` 原始 UTF-8 字节流、`0x01` 窗口缩放、`0x02` 心跳、`0x03` 游标与 512 KiB 高水位流控背压、`0x04` 生命周期控制帧），彻底绕过企业反代对 `application/x-ndjson` 的攒包缓冲与 Next.js BFF 中转开销；禁 WS 防火墙或旧版 Gateway 下自动静默降级回 HTTP 通道；
  - **终端渲染与宽字符升级**：`TerminalPty` 接入 `@xterm/addon-webgl`（60fps GPU 渲染，`onContextLoss` 自动无缝回退 DOM）与 `@xterm/addon-unicode11`（`activeVersion = "11"`，根治中文全角标点与宽字符光标错位）；Web SSH 弹窗同步启用 `Unicode11Addon`。

## [0.3.273] — 2026-12-22

### Security

- **新增 DoOps Agent 自身直接安装软件的强制确认与最佳实践引导**：当用户通过 AI 助手或 `ask` 要求直接在 DoOps Agent 自身容器/运行环境内安装软件或部署服务时（即使携带 `--apply`），Agent 必须先停步向用户确认用途仅为临时测试、明确告知 DoOps Agent 会定期升级重建并清理容器内本地部署与数据，并给出独立部署最佳实践（K8s 集群使用独立镜像 + Helm Chart / Deployment + PVC 部署到独立业务命名空间，虚机/宿主使用独立业务服务器 + Docker Compose 或 systemd，长期运维工具固化进自定义镜像）；正式或长期服务拒绝在 Agent 内直接部署，部署到目标 K8s 集群工作负载或远端业务主机不受影响。

## [0.3.272] — 2026-12-22

### Changed

- **打通插件、凭据与目标/用户授权的前端全链路闭环**：
  - **凭据绑定目标解绑顶栏限制并打通用户权限联动**：`CredentialPanel` 接入全部可用目标列表，「绑定目标」弹窗支持直接下拉选择任意已授权目标 Agent（标明在线态与已绑定态），未绑定凭据主操作直接展示「绑定目标」；每条目标绑定行及凭据激活完成后提供一键跳转「管理目标授权用户」（精确按 `cluster/instance` 筛选）与 `opaque` 凭据「去机器资产绑定 SSH 主机」。
  - **插件中心与技能包可视化访问分级并补齐晋升/挂载/凭据闭环**：「场景装配」L1/L2 卡片与「技能包 (Skills)」卡片统一展示 `仅管理员` / `目标成员` 访问分级徽章；新增管理员一键「晋升为系统」弹窗（原位调用 `scope=system` 保留挂载与计数）；插件卡片新增一键直达「挂载 Agent」、声明 `credential_ref` 输入的插件提供「配置凭据」直达入口；挂载保存结果区及「节点运行时」工具栏补齐「管理目标授权用户 / 核对平台管理员 / 该节点凭据」闭环按钮。
  - **平台管理「实例 / 用户 / 权限」三级联动打通**：「实例」行操作新增「授权用户」（保留精确 `cluster/instance`）、「已挂插件」（直达该 Agent 节点运行时视图）、「已绑凭据」；「用户」新建完成后弹出「立即授予目标权限」一键衔接并在行操作提供「目标授权」；「权限」新增按「实例」精确筛选（同时保留 `*` 通配覆盖记录），具体目标授权行可直跳「已绑凭据」与「已挂插件」。

## [0.3.271] — 2026-12-22

### Fixed

- **修复 Microsoft Edge 交互式终端「全角可见、切回半角无显示、刷新后才出现」的严重缺陷**：
  - **IME 半角守卫与自愈（`lib/terminal-ime.ts`）**：捕获 `textarea` 的 `keydown(keyCode=229 / Process)` 状态窗口，当 Windows Edge 中文输入法切回半角英文模式仍发 `229 + insertText` 且被 xterm 吞字时自动补发（保留单次去重零重复），并在 Edge 漏发 `compositionend` 导致 `composing` 卡死时根据 `isComposing === false` 自动复位；提交后触发 `requestAnimationFrame(() => term.refresh(0, term.rows - 1))` 防止 Edge DOM 漏刷；
  - **下行流缓冲自动降级看门狗（`components/terminal-pty.tsx`）**：在 `op:input` 发出后 400ms 内若 `/api/terminal-stream` 长连接因浏览器或反向代理缓冲未收到回显分片，主动以 `op:read` 探针拉取回显并无缝自动降级为 250ms 短轮询，彻底消除「敲键无回显、刷新后文字才出现」的现象（正常非缓冲链路零额外开销）。

## [0.3.270] — 2026-12-22

### Fixed

- **同步存量 Skill 巡检分发与目录单测到通用能力访问分级契约**：更新 `TestAllBuiltinSkillsProduceRunnableItems` 与 `TestPlatformSkillsCRUDPermissionsSyncAndInspectionDriver`，同时验证普通用户按 `target_member` 视角过滤且越权执行 `platform_admin` 能力被拒绝、平台管理员可执行并可见全部内置 Skill。

## [0.3.269] — 2026-12-22

### Fixed

- **补齐通用能力访问分级模型的 `gofmt` 与侧栏权限单测断言**：修正 `plugin_catalog.go` 格式化并更新 `lib/console-views.test.mjs`，将「安全中心」从普通用户侧栏列表移入管理员专属列表，使发布 CI 全线通过。

## [0.3.268] — 2026-12-22

### Security

- **引入通用能力访问分级模型（`access: target_member | platform_admin`），前后端全链路收口平台级与安全能力权限**：
  - **声明式访问分级单一事实源（零 DDL、保持双维授权底座）**：在内置 L1 插件目录（`plugin_catalog.go` → `lib/plugins/builtin-catalog.json`）与 L2 声明式 `plugin.yaml`（`plugin.access` → `lib/plugins/builtin-l2-manifests.json`）中统一支持 `target_member | platform_admin`；未显式声明时，`category: security` 系统能力默认归属 `platform_admin`（存量已安装外部安全插件零改造立即生效），`doops.security`、`doops.cmdb`、`skill.host-security`、`skill.dosecurity-surface` 显式声明 `platform_admin`，任意其他领域插件（如计费/合规/平台治理）亦可通过 `plugin.access: platform_admin` 通用接入。
  - **Gateway 全路径统一强拦截（`capability_access.go`）**：在不读取插件 UI 开关表、不增加 God Object 方法的前提下，统一在 `GET /v1/plugins`、`GET /v1/skills`、`POST /v1/skills`（`action=run`）、`POST /v1/targets/{c}/{i}/skills/{slug}/run`、`GET/POST /v1/monitor/runs`（含复检与计划触发）、`GET /v1/monitor/schedules`、`GET /v1/monitor/metrics`、`GET /v1/monitor/metrics/latest`、`GET/POST /v1/assets/catalog`（插件自定义目录）及 `mcp_doops_monitor_read` 落实 `platform_admin` 门禁，普通用户列表自动隔离且直接越权调用返回 `403 capability_admin_required`。
  - **Web 控制台统一消费 `access` 元数据**：为 `security-center` 标记 `admin: true`，`isAdminDestination` / `canNavigateDestination` / `resolveConsoleNavItems` 统一识别并阻断普通用户访问「DoSecurity 安全中心」及任意 `platform_admin` L2 插件工作台，且普通用户不再触发 `fetchSecurityHeadlineBrief` 后台拉取或显示安全红点。

## [0.3.267] — 2026-12-22

### Fixed

- **修复 `installPdfWorkerUrlNormalizer` 对 ES6 `class GlobalWorkerOptions` 的类型判断**：`pdfjs-dist` 导出的 `GlobalWorkerOptions` 为 ES6 `class`（`typeof === "function"`），放宽判断为 `object || function` 并补齐真实导入单测，彻底修复 AI 助手右侧 PDF 成果内嵌画布预览。

## [0.3.266] — 2026-12-22

### Fixed

- **控制台全宽对齐、切页防抖与报告预览样式整改**：
  - **统一控制台全宽对齐与稳定滚动条槽**：`<ConsolePage>` 的 `standard` 模式改为全宽流式铺满（取消 `max-w-screen-2xl mx-auto` 宽屏大留白），并补充 `[scrollbar-gutter:stable]` 消除切页 `5px` 横向抖动；顶栏水平内距同步对齐为 `px-4 sm:px-6`，全站左右边线与侧边栏、顶栏严丝合缝。
  - **规整安全报告中心筛选项布局**：修复「出具单位」输入框在宽屏下单独折行拉满的问题，与标题栏保持单行均衡排布。
  - **修复 AI 助手右侧 PDF 成果内嵌画布预览**：新增 `lib/pdf-worker-url.ts` 在挂载时将 Next.js 16 打包改写的 `file:///_next/static/media/pdf.worker.min-*.mjs` 自动归一化为当前同源 URL，解决 `Setting up fake worker failed` 导致的「成果加载失败」。
  - **优化 HTML 报告窄屏预览与默认 TrueType 字体**：`render-html-report-pdf.py` 优先使用内置 `WenQuanYi Micro Hei` 字体，并新增 `@media screen` 窄视口自适应样式，防止右侧「成果」预览框横向裁切。

## [0.3.265] — 2026-12-22

### Fixed

- **DoSecurity 报告中心与自动化执行详情 4 项真机体验细节修复**：
  - **报告文件名改用本地日历日期**：`renderSecurityReport` 的 `dayStamp` 按本地时区日期生成，与封面「生成时间」保持一致，消除凌晨 0–8 点导出文件名慢一天的问题。
  - **未选定部门/系统时隐藏全网摘要数字**：报告中心处于「待选定部门 / 待选定系统」状态时，文件名与下方风险数、覆盖率、脱敏替换数统一展示「待选定对象后生成」与 `—`，不再误露全网数字。
  - **过滤矛盾的单机零风险副指标**：安全支柱卡片 `headlineMetrics` 跳过与聚合 `findingCount` 冲突的 `risk_total` / `风险项合计` 指标，消除「风险 23」下方紧跟「风险项合计：0项」的矛盾展示。
  - **优化封面评级框换行与自动化 AI 批次研判渲染**：加宽报告封面 `.score-box` 并禁止 `.score-grade` 单字折行；自动化执行详情页「AI 批次研判」改为 `<Markdown variant="compact">` 渲染，不再以原始 `**...**` 星号纯文本展示。

## [0.3.264] — 2026-12-22

### Fixed

- **修复 AI 输出噪声、历史会话污染与单点复核过慢问题**：
  - **过滤工具状态前缀并消除报告重复**：`runInternalToolCall` 不再将 `kind="tool"` 进度事件（如 `[tool:Skill] in_progress`）拼入输出，且在 `doops_agent_prompt` 已有流式 `assistant_delta` 时不再重复追加终态 `result` 文本；同时增强 `dedupeRepeatedAIOutput` 兼容旧版 Agent 前导工具标记的重复去重。
  - **清理历史会话标题与内部自动会话**：`doagent_history` 与前端历史会话列表剥离运行时注入的 `<system-reminder>` 记忆块，并默认隐藏后台自动研判产生的 `run-ai-*` 会话。
  - **优化单条风险「AI 复核」提示词灵活性**：不再对单点风险强行套用完整五层审计与多轮 shell 探测流程，改为优先基于已知脱敏证据快速给出结论、仅按需执行 1 次只读核验，并可在同一会话灵活展开深挖。

## [0.3.263] — 2026-12-22

### Fixed

- **DoSecurity 自查返工与第 3 批体验整改（R01/R03/R06/R07 漏洞补齐 + R09–R11）**：
  - **R07 真正打通 `?lens=` URL 同步与前进/后退切换**：将 `lens`（`web`/`hosts`/`systems`/`defenses`）正式纳入 `SecurityPage`、`parseConsoleSearch` 与 `buildConsoleSearch`，并同步 `SecurityRiskSurfacesView` 受控状态；修复此前 `v0.3.261` 用 `history.replaceState` 写 `?lens=` 立即被 `ConsoleShell` 路由同步抹掉的缺陷。
  - **R01 堵死低主机覆盖与部分失败场景下的报告 `100 / A` 漏网**：在 `renderSecurityReport` 中统一纳入主机覆盖 `< 50%` 与存在部分检查失败（`failedSkills`）的 `incomplete` 判定；评估无效且 0 发现时明确展示“暂无法得出‘无风险’结论”，并将报告摘要卡统一为切片范围结论。
  - **R03 真正隔离部门/系统/支柱切片数据与分母**：`sliceSecurityPosture` 同步按归属部门、业务系统与安全支柱切片 `pillars`、`surfaces`、`scannedTargetCount`、`lastCollectedAtMs` 与按归属统计的 `scannedHosts` 分母；「按业务系统」与「按归属部门」均从授权 CMDB 聚合零发现候选并强制显式选择，禁止静默回退全网报告。
  - **R06 / R09 首页信息层级与异常状态诚实化**：取消混合单位的 `安全风险面 (58)` 合计数字，改名为「按对象查看」；移除总览副标题重复计数；存在执行失败或评估不完整时，首页「此刻最需优先处置」不再展示“暂无紧急风险”，四大支柱卡片对检查失败显式标注「检查失败 · 查看原因」并直达对应能力状态页；风险筛选空态补齐「清空筛选」与代码安全直达入口。
  - **R10 能力与规则页重排降噪**：将「四大支柱安全能力目录」提升至页面顶部，按失败/未执行/高危优先排序，移除 `(category: security)` 等内部字段术语，自定义规则与折叠设备台账顺次下置。
  - **R11 报告时间戳可读化与预览体验改善**：标题区统一为「报告中心」，封面补充「数据截止」并将生成时间格式化为本地可读时间与时区（告别裸 ISO `...Z`），修正摘要区失效按钮文案并放大报告预览窗口高度。

## [0.3.262] — 2026-12-22

### Fixed

- **AI 助手报告预览、模型切换与安全中心覆盖闭环修复**：
  - **补齐 `pdfjs-dist` 依赖与 PDF MIME 声明**：安装 `@agent-cloud/agent-ui` 所需的 `pdfjs-dist@6.5.438` 并在 `lib/agent-code-workspace.ts` 补齐 `pdf` 及常见图片 MIME 映射，修复 AI 助手右侧「成果」面板在线预览 PDF 报 `成果加载失败，请重试` 的问题。
  - **打通 Web AI 助手按会话切换模型**：Agent 元数据接口支持缓存式发现当前模型服务可用的 OpenAI 兼容模型列表（不暴露底层 `baseURL` 或凭据），`lib/doops-acp-transport.ts` 解除单模型只读锁定并实现 `updateConfiguration` 透传所选 `model` 至后端 `session/setModel`。
  - **修复定时巡检后台 AI 研判 `monitor_read` 401**：`runInternalToolCall` 在调用 `doops_agent_prompt` 时按调度授权主体签发并回收 `searchToken`，消除后台研判日志中的 `monitor_read_unavailable: no active authorized session`。
  - **修复安全中心主机覆盖坍塌与 `runtime` 告警漏提**：`selectLatestRunIdsPerSkill` 在存在更新的单机手测时保留更大范围的周期巡检，`security-center-hub` 扩大拉取窗口至 200 条，`synthesizeCheckFindingsIfNeeded` 同步覆盖 `runtime` 支柱的降级告警。
  - **固化 TrueType 中文字体**：在 `backend/Dockerfile.base.light` 增装 `fonts-wqy-microhei`，避免 Chromium 无头导出 PDF 退化为 Type 3 字体。

## [0.3.261] — 2026-12-21

### Fixed

- **DoSecurity 跨页跳转、覆盖说明、子视图刷新与空态分流修复（R04–R08）**：
  - **R04 资产台账显式跳转不再被上次浏览覆盖**：从安全中心跳转「机器资产」或「业务系统」时直接打开目标分类并清除旧 `assetOrigin`，避免 `openView("assets")` 用 `lastLedger` 覆盖本次选择。
  - **R05 主机覆盖差额诚实表述**：未计入覆盖的机器不再统一归因于“缺少 SSH 凭据”，改为明确提示需在「机器资产」核实原因（停用、未纳入、执行失败或尚未绑定凭据）。
  - **R06 风险空态按状态分流**：代码安全支柱、筛选无匹配、存在覆盖盲区分别给出对应原因与入口，不再误提示“触发新一轮暴露面扫描”。
  - **R07 安全风险面子视图同步 URL**：将 `lens`（`web` / `hosts` / `systems` / `defenses`）写入 `?lens=` 查询参数，刷新与分享链接可准确恢复当前对象视图。
  - **R08 搜索/筛选无匹配不再误报“无异常”**：站点、主机、业务系统三个子页在激活筛选且结果为 0 时，统一显示 `0 个匹配项`、保留关键词并提供「清空筛选」按钮。

## [0.3.260] — 2026-12-21

### Fixed

- **DoSecurity 安全报告可信度、自动化执行详情与部门通报范围修复（R01–R03、R11）**：
  - **R01 报告评分与门禁诚实化**：按当前切片 `posture` 显式区分 `未接入，无法评估`、`待首次检查`、`检查失败，结果不可用`、`评估不完整，暂无法评级` 与有效评级；无有效评价依据时封面与摘要一律显示 `—`，不再出现 `100 分 / A 级`。将「脱敏检查」与「评估结论」分列展示，预览、摘要与导出 HTML 共用同一判断口径。
  - **R02 执行记录详情崩溃（React #300）**：将 `MonitorTaskWorkspace` 中 `selectedRunId` 的提前返回下移至全部 `useMemo` 之后，恢复从列表打开任意正常/失败执行详情及返回的双向导航。
  - **R03 按归属部门报告范围严格隔离**：部门候选项改为聚合授权 CMDB 的 `systems`、`domains`、`hostsById` 与风险归属（零发现部门同样可选）；切换「按归属部门」时默认未选定部门，未选定时禁用预览、导出 HTML 与打印，禁止静默回退全网报告。
  - **R11 报告文件名区分切片维度**：导出文件名改为 `dosecurity-${track}-${scopeSlug}-${dayStamp}.html`，避免同日多份不同专项报告重名。

## [0.3.259] — 2026-12-21

### Fixed

- **修复安全中心扫描轮询反馈、不完整态误导分值与防线指标/分类遗留问题**：
  - `handleRunSkillNow` 新增自动状态轮询（最多 ~90s），完成后自动刷新结果，执行失败时直接弹出精确原因（如超时详情），告别无反馈干等；
  - 「评估不完整」状态不再显示令人误解的 `100 分`，统一展示 **`评估不完整 · 主机覆盖 X%`**；
  - 「防线与数据安全」卡片改用安全业务指标白名单，彻底过滤 `CPU / 内存 / SSD 使用率` 等通用硬件指标；
  - 「能力与规则」排除含 `host/ip` 字段的设备台账 schema，使 `数据安全集群节点` 等台账真正收进默认折叠区。

## [0.3.258] — 2026-12-21

### Changed

- **统一控制台全站页面边距与宽度标尺（`<ConsolePage>` + `<ConsoleSubBar>`，Single Padding Owner）**：
  - 在 `components/ui/layout.tsx`（由 `@/components/ui` 导出）新增唯一控制台页面外壳 `<ConsolePage>`（支持 `standard` / `wide` / `prose` / `immersive` 四种标准模式及 `embedded` 嵌套免双层内距模式）与吸顶二级栏 `<ConsoleSubBar>`，全站标准视图统一 `px-4 py-4 sm:px-6 sm:py-5` 响应内距与 `max-w-screen-2xl` 居中内容轨；
  - 收口 `ConsoleShell` 全部 9 处散落 `overflow-auto p-4/p-6` 分支及 15 个核心控制台顶层面板（运行总览、Agent 概览、资产台账、监控中心、凭据、镜像、目录、数据库、K8s、网站、场景插件、DoSecurity 安全中心与错误/停用态）；
  - 同步更新 `DESIGN.md` 并在 `lib/console-guards.test.mjs` 新增静态门禁，防止后续页面再次出现内距与宽度漂移。

## [0.3.257] — 2026-12-21

### Fixed

- **修复线上端到端实测发现的 DoSecurity 可信度、超时与体验问题**：
  - **根治 `dosecurity-surface` 85 秒超时强杀**：新增 `DOOPS_INPUT_DEADLINE_SEC`（默认 55 秒）软截止时间保护与 `DOOPS_INPUT_MAX_URLS`（standard 默认前 40 站、deep 200 站）分级快扫上限，收紧单次根探活超时至 3s 与默认低速间隔至 50ms；触及预算时优雅结束并保留已完成站点的全部真实 findings/metrics，将未扫完站点如实写入 `coverage_gaps`；
  - **终结低覆盖率虚假「A 级 · 100 分」**：`buildSecurityExecutiveBrief` 新增 `incomplete`（评估不完整）状态，当任一核心支柱未完成首次有效采集、主机安全覆盖率 `< 50%`、安全防线执行失败或存在检测盲区时，严禁展示绿色 `A 级 100 分` 并直接点名缺口；同步收紧报告中心 QA 门禁与默认内联摘要预览卡；
  - **过滤「防线与数据安全」卡片中的通用主机噪声指标**：剔除 `CPU / 内存 / 磁盘 / 负载` 指标，只突出安全与业务指标；
  - **拆分 Watchlist 与设备节点台账并清理技术黑话**：安全中心「能力与规则」仅置顶规则类目录（`path`/`port`），将设备节点类目录收进默认折叠区；移除 `InlineCatalogManager` 中裸露的 `DOOPS_PLUGIN_*` 环境变量名；
  - **发版滚动更新 `ChunkLoadError` 友好兜底与交互对齐**：`PluginErrorBoundary` 识别 `ChunkLoadError / Failed to load chunk` 并提示「控制台已更新至新版本 · 立即刷新页面」；将首页红线中的瞬态 `gateway_draining` 重启提示降噪分离；AI 安全副驾按钮文案明确为「预填并打开 AI 安全会话」。

## [0.3.256] — 2026-12-21

### Changed

- **重构 DoSecurity 与控制台首页「重要信息三层透出」首屏体验（倒金字塔降噪）**：
  - **安全中心首屏倒金字塔重构**：删去页头两行静态说明、重复的页内 AI 按钮区块及冗余架构介绍卡，将首屏黄金位置彻底让位给顶部**「一句话态势研判 Hero 条」**（直接点明涉及的具体系统与评级，内嵌 5 枚可点击下钻的紧凑指标胶囊，支持 `P0/P1` 联合筛选与一键导出脱敏通报）与紧随其后的首屏 C 位**「此刻最需优先处置」** Top 5 行动清单（每条直接带 `AI 复核`、`应急止血`、`复测` 与 `机器资产` 直达动作），并将四大支柱压缩为紧凑状态条、根因扣分细则默认折叠；
  - **全站被动感知与首页红线透出**：新增零 CMDB 耦合的轻量安全摘要桥 `lib/security/security-brief.ts`（60 秒会话隔离缓存），左侧菜单「安全中心」实时展示高危红/告警黄数字角标（平稳时自动隐藏零噪音）；控制台首页「运行总览」在存在安全 P0/P1 或基础设施严重异常时置顶弹出**「今日必看红线」**横幅并将高危安全摘要并入「待处理异常」，一键直达安全中心闭环处置。

## [0.3.255] — 2026-12-21

### Added

- **Agent 基础镜像补齐中文 PDF 排版与校验依赖**：`backend/Dockerfile.base.light` 新增 `fonts-noto-cjk` 与 `poppler-utils`（`pdfinfo`/`pdftotext`/`pdffonts`/`pdftoppm`），复用镜像内已有 Chromium 支持服务端直出不缺字（零方框）的中文 A4 PDF 报告与自动化 QA 校验。
- **`dosecurity` Skill 内置双轨 A4 PDF/HTML 渲染器 `scripts/render-html-report-pdf.py`**：纯 Python 标准库 + Chromium headless，支持 `technical` / `notice` 双轨模板、SVG 柱图、KPI 卡片、勾选清单、封面标题平衡换行、预渲染脱敏拦截（拦截内网 IP/掩码网段/CVE/源码行号/疑似密钥）与 `pdffonts` 中文字体嵌入校验。

### Changed

- **全面升级 `dosecurity` Skill 与 `references/deep-audit-playbook.md`**：扩展排障触发词（覆盖 SSH 爆破、登录失败、巡检告警、误报复核、日志取证），补齐平台工具链路由（`mcp_doops_inventory_search`、`mcp_doops_monitor_read` 分页与双轮对比、`mcp_doops_ssh_exec`、`mcp_doops_skill_exec`），新增 L3 主机日志取证 8 步 SOP（认证时间窗与 `Accepted`、`logrotate` 阈值与尾窗占比、`btmp` 起点、并发特征、时钟三核、`UID=0` `wtmp`、回环监听进程、边界设备旁证）与报告落盘 `ls -lh` 验收纪律。

## [0.3.254] — 2026-12-21

### Changed

- **厘清 DoOps CMDB 资产台账与 DoSecurity 安全中心的模块边界（零重复资产表）**：
  - 抽取只读上下文桥 `lib/security/asset-context.ts` 作为 `doops.security` 读取 DoOps CMDB 元数据（归属部门、重点资产标记、暴露面标签与总量基数）的唯一适配层，`lib/security/security-center.ts` 与 `components/security/*` 彻底解除对 `lib/assets.ts` 的直接耦合（新增单测守卫禁止回退）；
  - 移除安全中心内复制 CMDB 全量机器/网站台账的「多维资产」视图，重构为纯安全维度的 **「安全风险面」**（`?view=security&area=surfaces`，兼容旧书签 `?area=assets`），仅聚焦 **对外暴露面**、**涉险主机**（附如实覆盖率横幅而非平铺未巡检全量机器）、**应用与代码风险**与 **安全防线** 4 个安全风险视角；
  - 打通 `ConsoleShell` 跨模块深链回调（受 `canNavigateDestination` 权限与插件状态门控），管理员可从安全风险面及单对象侧滑档案一键跳转至 DoOps 原生「机器资产」「业务系统」或「代码仓库」处理主机、SSH 凭据与台账治理。

## [0.3.253] — 2026-12-21

### Fixed

- **修复 `doops_skill_exec` 统一执行器在全量 CI 回归中暴露的 3 处边界问题**：
  - `redactSkillExecOutput` 改用不截断的 `redactSecretText`（修复 `sanitizeSecretText` 误将超过 1200 字节的巡检 stdout 截断导致 JSON 产物不完整），且 `collectOpaqueSecretValues` 跳过非机密连接元数据字段（如 `host`、`base_url`、`username`），继续对 `password`/`token`/`secret` 等密文字段做值级脱敏；
  - 将 `doops_skill_exec` 纳入 `usesExecutionManifest` 清单钉选与审计范围；
  - 允许已持有目标锁的内部调用（如 SSH/SFTP 受管凭据链路）复用并发 `query:runtime-opaque:*` 物化，修复 `credential_target_lock_changed` 冲突。

## [0.3.252] — 2026-12-21

### Added

- **AI 助手与 `doops ask` 开放受管跨主机 SSH 执行工具 `mcp_doops_ssh_exec`**：沿用 Gateway 目标授权与受管 SSH 凭据隔离链路，支持按 `asset_id` / IP / 精确名称在授权机器上执行 `command` 或 `argv`（可选 `sudo`），不在代码里硬编码命令白名单，同时确保零明文凭据进入模型、提示词、日志或输出并保留审计。
- **`monitor_ai_analysis` 支持可选 `DOOPS_MONITOR_AI_MODEL` 环境变量**：用户可显式指定自动批次研判模型，并将该模型名回填至 `ai_analysis.model`。

### Fixed

- **解除 `monitor_read` 过度受限的分页截断**：`runs` 与 `run_detail` 补齐 `offset`/`next_offset`（`runs` 同步支持 `before_ms`/`before_id` 游标），默认上限调至 50、单页上限放宽至 500，`artifact_markdown` 摘要放宽至 16 KB，本地 broker 读取缓冲放宽至 4 MB，避免全量排查时漏主机或靠关键字拼接。
- **修复自动巡检研判（`monitor_ai_analysis.go`）多项缺陷**：
  - `extractNetworkIPv4s` 排除镶嵌在主机名/资产标识中的 IPv4 片段，消除类似 `cluster-node0013.x.x.x.x` 被误聚为跨主机攻击源的假阳性；
  - `extractMonitorAIVerdict` 跳过 `巡检研判*`、`本轮巡检总结*` 与粗体标题行；
  - `detectHostClockSkewBlindSpot` 自动比对目标 `collected_at` 与 Gateway 完成时间，偏差 ≥ 10 分钟时显式列入盲区；
  - 强化证据纪律提示，在缺少日志时间窗、成功登录记录或源主机取证数据时禁止直接定性为“已确认活跃攻击/爆破”或排除“历史未轮转日志”。

## [0.3.250] — 2026-12-21

### Added

- **升级 DoSecurity 安全中心为四大支柱多维资产安全产品模块（`doops.security` v2）**：
  - **声明式安全支柱与安全路径目录扩展**：在 L2 `plugin.yaml` 新增可选 `plugin.pillar` 字段（白名单 `surface | runtime | code | defense`）与 `catalog_schemas` 安全相对路径类型 `path`（严格拒绝 `..`、`//`、`://` 与内联密钥），零新增数据库集合与 God Object 方法，支持内置、官方外部（如 `docodesec`）与厂商安全插件（防火墙、上网行为审计、反向代理、数据安全平台）热插拔自动归位。
  - **升级 `dosecurity-surface` 为「关注漏洞与暴露面扫描」技能**：拆分为 6 套可独立开关的只读规则包（Spring/Java 生态、中间件与运维管理台、源码/配置/备份归档 `HEAD` 验证泄露、OWASP/CORS/Cookie 基线、TLS/DNS 卫生、高危监听端口与可选白名单只读 Nuclei），并内置零 DDL 管理员自定义关注清单（`focus_rules` Web 探测路径与 `focus_ports` 高危端口），无需改代码即可按新通报随时增删专项检查项。
  - **重构「安全中心」前端为 5 大产品级视图与多维资产聚合**：新增**「多维资产」**视角（`?view=security&area=assets`），跨源关联网站与暴露面（融合反代外网策略与实时 PV）、服务器与主机、业务系统与代码（融合 `docodesec` 阻断/凭据与全栈风险）以及安全防线与数据安全，并提供单资产侧滑安全档案抽屉；升级**「全局态势」**增加四大支柱健康矩阵、按「重点资产 × 外网暴露 × 严重度」加权排序的 Top 10 优先火情队列与部门风险排行；内置 **AI 安全副驾 4 大交互剧本**（漏洞挖掘核验、外部安全通报粘贴解析、跨源故障入侵诊断与须人工确认 `--apply` 的应急止血方案）；升级**「报告中心」**支持按全网、支柱、业务系统、归属部门或单项能力切片导出双轨正式 HTML / A4 PDF 报告。

## [0.3.249] — 2026-12-21

### Changed

- **统一巡检脚本执行器至 `doops_skill_exec`（彻底消除巡检与聊天/CLI 双轨封装）**：
  - `monitor_engine_runner.go` 的 `script` 巡检模式改为直接通过受控内部工具 `doops_skill_exec` 执行，与交互式 AI 助手（`mcp_doops_skill_exec`）和 CLI（`doops skill run`）共享无 `sh -c` 直接执行、值级+规则双层强脱敏与一次性 0600 临时凭据粉碎底座（对尚未升级的旧版 Agent 保留过渡期回退）；
  - 清理前端 `landing-ai-tools.tsx` 与 `/docs` 中已退役的 `mcp_doops_k8s_read` 残留文案，同步展示 `mcp_doops_inventory_search`、`mcp_doops_monitor_read` 与 `mcp_doops_skill_exec`，并在 `lib/agent-execution-stream.ts` 与 `lib/humanize-messages.ts` 补齐 `mcp_doops_skill_exec` 时间线摘要（Skill/脚本/参数/凭据名与退出码）。

## [0.3.248] — 2026-12-21

### Fixed

- **修复交互式 AI 会话调用 `mcp_doops_skill_exec` 时的同会话锁自死锁**：`runtime_env_only=true` 的一次性 `/tmp/doops-runtime-opaque-*` 凭据物化与清理仅读写隔离临时文件、不修改共享集群状态，将其资源锁键收敛为并发 `query:runtime-opaque:*`（仍服从 Agent 升级排空），避免与外层 `doops_agent_prompt` 互斥死锁。

## [0.3.244] — 2026-12-21

### Added

- **重构 DoSecurity 为 DoOps 第一方内置安全子模块（统一技能族 + 专属安全中心前端）**：
  - **新增内置核心 L2+ 安全巡检技能 `dosecurity-surface`**：零第三方依赖 Python 3（缺失时 POSIX `sh` 降级）广度优先低速只读扫描，自动联动目标已登记网站与域名（`website_urls`/`website_domains`），覆盖 **SpringBoot Actuator 1.x/2.x/3.x 及站点子路径前缀分级未授权访问**（先读 `/actuator` `_links` 被动识别 `shutdown`/`restart`/`refresh` 等高危端点，`/actuator/heapdump` 仅 `HEAD` 探活绝不下载正文，区分 `low`/`medium`/`high`/`critical` 四级风险）、`.git`/`.env`/Swagger/Knife4j/OpenAPI/Druid/Nacos/`server-status`/`phpinfo` 暴露（抗 SPA Catch-All 误报、严格零正文回显）、OWASP 安全响应头、弱 TLS 协议/证书有效期、DNS 卫生及可选本机全网监听高危端口检查，并如实上报外部工具缺失与预算上限等 `coverage_gaps[]`。
  - **升级 Agent 侧 `dosecurity` 交互技能**：引入五层纵深只读审计规范（`references/deep-audit-playbook.md`）、7 类安全工具分级边界矩阵（内置零依赖只读 vs 可选授权只读 vs 默认禁止的利用/嗅探/破坏能力）与分级 Actuator 评估规则。
  - **新增第一方 L1 插件 `doops.security`（「DoSecurity 安全中心」，`?view=security`）**：零新增数据库集合与 God Object 方法，前端零硬编码内置技能 slug，动态聚合全部 `category=security` 的内置/外部/自定义安全技能，提供**安全态势（根因封顶评分与盲区）**、**跨技能风险与暴露面清单**、**安全技能族一键扫描与定时联动**、以及**双轨正式安全报告导出**（内部技术复核版 vs 对外脱敏通报版，内置内网 IP/CVE/源码行号/凭据自动脱敏与 QA 防泄露拦截，支持沙箱预览、HTML 下载与 A4 打印 PDF）。

### Changed

- **细化根因封顶评分规则**：在 `lib/inspection-scoring.ts` 中新增 `spring-actuator-critical/high/medium/low`、`middleware-console-exposure`、`tls-protocol-weak`、`port-exposure`、`dns-hygiene` 等独立根因扣分规则，精准区分低危信息暴露与高危配置/堆转储风险。
- **理清 Web 可用性与安全暴露面职责边界**：`inspect-app-web` 聚焦站点可用性、响应延迟、TLS 证书与 Nginx 配置，完整 Web 暴露面与 Actuator 审计由 DoSecurity 子模块 `dosecurity-surface` 承接。

## [0.3.243] — 2026-12-21

### Fixed

- **清理 `skill_exec` 工具描述与单测中的非占位示例域名**，全部替换为标准 RFC 占位符（`app.example.com` / `203.0.113.10` / `cluster-a/node-a`）以满足公开仓库防私网泄漏门禁。

## [0.3.242] — 2026-12-21

### Added

- **统一受管 `opaqueSecret` 凭据 Skill 执行底座（Web 控制台 AI 助手 / CLI / 巡检三端一致）**：
  - 新增内置 MCP 工具 `mcp_doops_skill_exec` 与 Agent `0600` 本地 UDS 路由 `/skill-exec`、Gateway 反向控制通道 `gateway/credential/opaque_acquire` / `opaque_release`：交互式 AI 会话（Web 控制台与 CLI `doops ask`）按当前登录用户身份向 Gateway 实时申请目标已绑定的 `active` `opaqueSecret` 凭据，经私有通道物化为一次性 `0600` 文件 `DOOPS_CRED_FILE_<KEY>`，无 `sh -c` 直接执行目标 Skill `scripts/` 下脚本，退出瞬间覆写清零粉碎并对 stdout/stderr 实施「凭据精确值 + 规则」双层强脱敏与完整 `ActionCredentialUse` 审计；
  - 新增确定性直调接口 `POST /v1/targets/{cluster}/{instance}/skills/{slug}/run` 与 CLI 命令 `doops -session <s> skill run --target <t> --skill <slug> --script scripts/... --credential KEY=credName -- <args...>`，复用同一安全执行底座；
  - 在 `skills/agent/system_prompt.md` 明确 `opaqueSecret` Skill 必须走 `mcp_doops_skill_exec`，且遇到凭据缺失或拒绝时 fail-fast 立即回报、严禁通过 `kubectl get secrets`/翻 `/tmp`/查审计日志绕行。

## [0.3.241] — 2026-12-21

### Changed

- **升级内置 DoAgent 运行时锁定至 `0.3.8`（`919d4169`）**：将默认 `max_tokens` 回退由 `4096` 提高至 `16384`、OpenAI 兼容请求在 `max_tokens == 0` 时不再强塞该字段，并补录 `deepseek-v4`/`deepseek-v4.1` 与 `qwen4` 模型目录行（`32,768` 输出上限）。

### Fixed

- **补齐受管 SSH 批量巡检的 Stage 2 批次级 AI 研判**：在 `monitor_ssh_machines.go` 接通 `runBatchMonitorAIAnalysis`，使百台级 SSH 巡检与 Agent 巡检统一产出 `run.ai_analysis`。
- **修复 Stage 2 并发 `target busy` 降级与重复文本输出**：遇 `rejectWhenBusy` 自动退避重试（最多 4 次）并返回精确错误码 `ai_analysis_target_busy`；增加 `dedupeRepeatedAIOutput` 去重重复输出，并优化 `extractMonitorAIVerdict` 跳过报告标题行。
- **进一步瘦身 `monitor_read(overview)` 返回体**：复用 `compactMonitorRunRecords` 省略 `recent_runs[].ai_analysis.summary`，限制 `top_*` 为 5 条、`attention_sample` 为 8 条、单条 `issues` 为 3 项并截断 `detail`，消除快照截断。

## [0.3.240] — 2026-12-21

### Added

- **巡检升级为「确定性采集 + 批次级 AI 研判」两段式流水线**：
  - 在 `monitor_engine_runner.go` 与新增 `monitor_ai_analysis.go` 中为每轮非纯提示词巡检接入 Stage 2 批次级只读 AI 研判：在 Stage 1 脚本采完后，先由确定性聚合器生成脱敏证据摘要（含跨主机重复 IP 关联、回环 `127.0.0.1` 信号、`ps rc=1`/耗时过短/离线盲区标记，上限 16 KiB），再通过既有受审计 `doops_agent_prompt` 通道调用 1 次模型生成结构化结论（`总体定性 / 已确认事实 / 合理推测 / 当前盲区 / 分级建议`），持久化至 `run.ai_analysis` 并在运行详情页展示；模型不可用时显式标记 `degraded` 而不丢弃原始采集证据。
- **`modelProvider` 凭据支持透传 `max_tokens`**：`model_provider.go` 支持可选 `max_tokens`（0–262144）写入 `settings.json` 的 `api.max_tokens` 并在更新时保留，无需再为模型输出上限重建引擎镜像。

### Fixed

- **精简 `monitor_read(runs)` 列表返回字段**：在 `runs` 列表中对 `summary`/`prompt`/`command` 与 `ai_analysis.verdict` 做安全截断并省略列表态的 `ai_analysis.summary` 正文，避免列表查询触发返回体截断。
- **修复 `monitor_read_broker_test.go` 触发 `gitleaks` 误报**：改为运行时动态构造合成测试 canary 字符串。

## [0.3.239] — 2026-12-21

### Fixed

- **`monitor_read(overview)` 默认精简返回并消除状态口径歧义**：
  - 默认省略庞大的全量 `resources` 明细与 `details` 载荷，改为返回 `summary`、`by_kind`、`status_breakdown`（明确区分在线严重 `online_critical`、离线资产 `offline_assets` 及离线快照原始 `critical` 计数 `offline_with_raw_critical_status` 与 `stale_assets`）、`top_cpu`/`top_memory`/`top_disk` 精简条目、`trends`、`threshold_alerts`、`recent_runs`（脱敏）与按严重度排序的 `attention_sample`，避免触发 260 KB 级工具输出截断。
  - 新增可选 `include_resources` 与 `offset` 分页参数（支持 `status` 含 `online_critical`/`online_warning`/`offline` 与 `query` 关键字/标签过滤）。

## [0.3.238] — 2026-12-21

### Changed

- **升级内置 DoAgent 运行时锁定至 `0.3.7`（`e7574fa3`）**：
  - 将 `backend/runtime-versions.env` 中的 `DO_AGENT_VERSION` 从 `0.3.4` 升级至 `0.3.7`（固定不可变 OCI index/platform digest），纳入上游 `0.3.5`–`0.3.7` 修复与加固：流式 `ThinkingDelta` 与签名思考块透传、修复 OpenAI/Anthropic 流式 `finish_reason` 硬编码导致的工具参数截断恢复失效、补齐 Gemini SSE 流式客户端、统一 4 桶互斥 Token 缓存计量、收紧 `command_safety` 4 级权限与 `ExecuteCode`/`WebFetch` 安全边界（含 DNS 重绑定 SSRF 防护与响应体大小上限）、修复 `413` PTL 重试与压缩回滚死锁、消除 Prefix Cache 每轮击穿、增加优雅排空与多副本 Turn 所有权/`approve_once` 保护。

## [0.3.237] — 2026-12-21

### Fixed

- **同步内置插件清单与 MCP 契约测试**：从更新后的 `host-security/plugin.yaml` 重新生成 `lib/plugins/builtin-l2-manifests.json`，并对齐 `k8s_mcp_stdio_test.go` 中 `monitor_read` 工具列表断言。

## [0.3.236] — 2026-12-21

### Fixed

- **补齐 `host-security` 测试覆盖环境变量文档**：在 `backend/docs/CONFIGURATION.md` 中登记 `DOOPS_SEC_OPT_ROOT`、`DOOPS_SEC_SYSTEMD_ROOTS`、`DOOPS_SEC_CHECK_DOCKER` 并同步更新 `mcp_doops_monitor_read` 工具说明，修复 `test_env_config_contract.py` 发布契约门禁。

## [0.3.235] — 2026-12-21

### Added

- **对话侧新增只读巡检与告警读取能力（`monitor_read`）**：
  - 在 `doops` Core MCP 中新增只读工具 `monitor_read`（复用既有临时 `search_token` 与反向 RPC 通道，零新增数据表），支持 `runs`、`run_detail`（含按主机/关键字过滤与敏感文本脱敏）和 `overview`，使 AI 排查时能直接调取真实巡检告警证据而不再因缺乏告警原文陷入黑盒猜测。
  - 在交互式系统提示词中加入不确定性分析纪律（严格区分确定事实/合理推测/盲区、先排 SPA 兜底假阳性）、精简防截断提示以及 GMT/UTC 转东八区（`+08:00`）时间标注规范。
- **`host-security` 内置安全巡检增强（8 大维度）**：
  - 新增 `sec.permissions`（`sec_perm_issues`）文件与容器安全基线检查：有界扫描 `/opt` 全局可写目录/可执行文件、隧道配置全局可读权限元数据（不读取文件内容/令牌）、容器可写挂载 `/var/run/docker.sock` 与敏感数据库/管理端口暴露至 `0.0.0.0`/`::`，并记录 `SELinux` 模式。
  - `sec.proxy` 新增残留或未启用隧道配置及 `systemd` 单元元数据检测（`frp`/`nps`/`chisel`/`cloudflared`/`rathole`，不读取内容）。
  - `sec.auth` 新增回环地址高频 SSH 失败告警（近 24h `>= 20` 次），识别疑似反向穿透隧道掩盖公网攻击源 IP 的情形。
  - `sec.updates` 核心组件清单补齐 `containerd.io`、`docker-ce`、`systemd`、`glibc`/`libc6`、`polkit`/`policykit-1`、`python3`、`redis`、`grafana`。

### Fixed

- **修复全部 5 个内置巡检 Skill 在 Python 3.6 主机上子命令静默失败（`rc=1`）**：移除 `host-security`、`inspect-host`、`inspect-k8s-cluster`、`inspect-app-web` 与 `machine-workload-discovery` 中 `subprocess.run` 的 Python 3.7+ 字符串模式参数，改为字节输出 + UTF-8 容错解码，恢复老旧发行版上的进程、端口、容器、GPU 与补丁检测覆盖。
- **修复 `host-security` 两项常见误报**：`sec.proxy` 排除纯回环地址本地 IPC 外联（避免本地 RPC/消息队列误报为矿池/C2）；`sec.auth` 增加兼容 Python 3.6 的近 24h 时间窗过滤，避免未轮转历史旧日志反复触发告警。

## [0.3.234] — 2026-12-20

### Fixed

- **Agent 单测断言与 DoSql 整改行为对齐**：
  - `TestApplyCorrectionRequiresLaterTrustedSuccessForSameHelmTarget/different_tool` 改用 `mcp_dosql_query` 作为非变更工具样例（因 `mcp_dosql_exec` 已正式纳入结构化变更证据校验）。
  - `TestDoSQLRejectsDatabaseAssetMismatchAtAgentBoundary` 更新断言以匹配更精确的 `dosql_database_asset_scope_mismatch` 错误码。

## [0.3.233] — 2026-12-20

### Fixed

- **CI `gofmt` 格式检查修复**：格式化 `backend/dosqlir/datadiff.go`、`backend/agent/api/mcp.go`、`backend/agent/internal/server/dosql_direct_prompt.go`、`dosql_remediation_test.go` 与 `dosql_tool.go`。

## [0.3.232] — 2026-12-20

### Added

- **DoSql 预演回滚独立模式、结构化结果导出与完整核验状态**：
  - Web 控制台「数据库 → 数据库操作」新增独立 **`预演回滚`** 模式（传递 `sql_dry_run=true` 并由 Agent 服务端强制回滚），并为正式 **`执行变更`** 增加目标/库/凭据确认开关与预演意图冲突拦截；支持自然语言查询结果直接导出 Excel（`.xlsx`，零漏洞原生 OOXML）与 CSV，多结果表支持导出前选择目标表，表预览导出明确标注当前页范围与行数。
  - CLI `doops sql` 新增 `--mode migrate --dry-run` 预演透传、`--mode datadiff --include-deletes` 显式删除开关，以及 `--require-checksum` / `--allow-missing-checksum` 发布校验控制（带 `--release-tag` 缺失 `dosql.sum` 时默认阻断）。
  - `doops_inventory_search` 新增 `partial`、`source_statuses`、`source_errors` 来源状态区分，并为目录 `database` 资产解析真实授权的 `use=database` 凭据绑定状态（`bound` / `ambiguous` / `unbound`）。

### Fixed

- **DoSql 核心执行链路、事务续跑与执行回执修复（P0）**：
  - 修复 CLI `--mode migrate --dry-run` 丢弃 `sql_dry_run` 参数以及服务端预演回滚后仍写入 `_dosql_schema_history` 成功版本的问题，确保预演不污染正式账本。
  - 修复原子事务段中途失败回滚时语句历史与 `applied` 提前记为成功导致 `--resume` 跳过未提交语句的问题，改为仅在 `tx.Commit()` 成功后推进进度并区分 `committed: true/false`。
  - 修复 `doagent_tools.go` 遗漏登记 `mcp_dosql_exec` 导致已完成数据库变更被误判为 `doagent_apply_tool_evidence_missing` 的问题，并在 `structuredContent` 中剥离敏感键名、证据不足时提示按原 `operation_id` 查证。
  - 修复 `--verify` 核验查询仅执行成功即宣称通过的问题，新增 `verification_status` 与 `business_verified` 字段区分查询执行与业务断言。
  - 修复浏览器切换逻辑库/凭据/目标节点后下方 DoSql 助手未同步或未携带 `sql_credential` / `sql_database` / `sql_database_asset_id` 的问题，以及 CLI 自然语言 `query`/`plan` 未发送结构化 `sql_database` 且解析失败未阻断的问题。
- **SQL 语法翻译、类型保真、动作记录与资产/页面联动修复**：
  - 修复 `dosqlir` 中 `DECIMAL` 整数位缩小被判安全、MySQL 生成列丢失 `GENERATION_EXPRESSION`、MySQL `ENUM` 大小写差异被抹平、MySQL `MODIFY COLUMN` 遗漏 `COLLATE`、PostgreSQL 仅改注释却生成 `ALTER COLUMN TYPE`、以及数据对比同步 SQL 将前导零字符串（如 `00001`）生成为无引号数字的问题。
  - 修复 `pack` 合并不同 `operation_id` 相同增量语句、重复打包生成重复版本、忽略历史 2000 条截断标记、回填中途失败丢失已提交游标、历史/日志写入异常静默吞错、迁移账本读表名 `_dosql_schema_history` 不一致，以及无迁移账本时仍报告版本完全一致的问题。
  - 修复数据同步截断超过 200 行未明确阻断当作全量同步、同目标 `datadiff` 默认生成 `DELETE`、查询结果与导出无法区分 SQL `NULL` / 空字符串 / 文本 `"NULL"`、Markdown 转义竖线 `\|` 导出错列丢值，以及关联成员资产（`related_asset_ids`）绑定凭据不可见、跨环境对比页库名读取错字段、凭据候选混入非数据库用途、切换节点残留旧库与旧凭据的问题。
  - 统一 DoSql Skill（`skills/agent/dosql/SKILL.md`）与 `backend/docs/DOOPS_USAGE_GUIDE.md` 对各入口写边界、MCP `migrations` 目录/JSON 传参、`summary_only` 透传、`mongo_operation` 单对象/数组格式及 `dosql.sum` 校验状态的说明。

## [0.3.231] — 2026-12-20

### Fixed

- **AI 助手误路由定位排查类问题与报错文案收敛**：
  - `lib/control-plane-ai.ts` 识别 `来自哪里 / 部署在哪 / 哪个节点 / 怎么 / 为什么 / 查一下 / 排查 / 定位` 等发现类问句，当未显式指定 URL 或强控制面资产名词时不再误拦截给控制面资产规划器，保留由节点 Agent 排查回答。
  - `lib/server/gateway-errors.ts` 补齐 `terminal_ai_blocked_destination`、`terminal_ai_timeout`、`terminal_ai_upstream_failed`、`terminal_ai_rate_limited`、`control_plane_ai_rate_limited`、`sensitive_prompt_blocked` 等中文错误映射，避免内网模型域名被 Gateway SSRF 策略拦截（HTTP 403）时误显示为「没有访问该 Gateway 的权限」，且面向用户绝不回显模型上游地址或内部环境变量名。
- **平台管理「令牌」与「自动化 · 计划任务」表格宽度收敛**：令牌表「创建时间」「过期时间」改用日期展示（悬停显示完整时间），计划任务表「能力包」列改用 `DataTableEllipsis` 截断（悬停显示完整名称），消除 `1440×900` 视口横向溢出。
- **CI 测试入口契约修复**：在 `package.json` 的 `test:console` 中补齐遗漏的 `lib/csv-export.test.mjs`，修复 `test_test_entrypoints_contract.py` 门禁失败。

## [0.3.230] — 2026-12-20

### Added

- **镜像台账跨 Agent 去重聚合与批量扫描**：默认按 `registry + project + image` 归一化合并多 Agent 上报的 Harbor / 运行镜像（展示多来源徽标、去重负载计数与最新扫描来源），保留「按 Agent 明细」切换视角、多来源复制目标选择框、列设置、CSV 导出与批量触发扫描。
- **平台管理 · 令牌增强**：默认「全部平铺」并保留「按用户分组」切换，补齐状态筛选（可用 / 即将过期 / 已过期 / 已撤销）、用户筛选、跨用户批量撤销（强制跳过当前登录令牌与已撤销令牌）与脱敏 CSV 导出。
- **自动化 · 计划任务列表视图、批量运维与 YAML 声明式导入导出**：默认切为紧凑列表视图（保留「卡片视图」切换），补齐启停/能力包筛选、多选批量启用/暂停/立即执行/删除，以及复用 `doops.sh/v1alpha1` `MonitorSchedule` CLI 契约的 YAML 导出与 Dry-Run 校验导入（拒绝明文口令/私钥字段）。
- **平台管理 · Agent 资产范围全局分配总览**：默认展示全部 Agent 的机器/集群/业务系统分配计数及未分配资产列表；编辑器升级为 `DataTable`，支持按分配状态筛选、批量分配/撤销与 CSV 导出。
- **集群资产、敏感词、模型策略、出站 Webhook 批量与导出增强**：集群资产三表（项目/节点/异常清单）补齐吸顶表头、列设置与 CSV 导出；敏感词与白名单迁移至紧凑 `DataTable` 并支持批量启停/删除；模型策略支持按策略筛选与批量切换公共/专属模型；出站 Webhook 端点表支持批量启停，投递记录支持状态筛选与 CSV 导出。

### Changed

- **代码仓库与数据库目录操作收敛**：单行 4–6 个平铺按钮统一收敛为 `DataTableRowActions`（主按钮 + `···` 菜单），补齐托管平台/引擎、环境、归属 Agent、归档状态筛选、批量移除确认对话框与脱敏 CSV 导出。
- **机器资源首屏降噪与单行紧凑化**：趋势图与高负载 Top 4 默认折叠为单行摘要条（可展开），明细表改为单行紧凑 `UsageBar`，将标签、类型/采集方式、网络/负载、归属 Agent 与采集时间移入「列设置」。
- **平台管理 · Agent 实例列宽收敛**：合并「集群 / 实例」列、缩短「最后心跳」为紧凑相对时间（悬停展示完整时间），并将命名空间、Commit SHA 与活动/排队移入「列设置」，消除 `1440×900` 横向溢出。

### Fixed

- **业务态势网站异常口径与安全防线归类**：统一 KPI 卡与明细表的网站状态徽标为 `严重 X · 告警 Y` 并增加严重度筛选；安全防线卡片改为严格按能力包 `category === "security"` 元数据匹配（零硬编码 Skill 名称，支持多设备并存，读取失败时诚实报错不回退），不再误展示非安全类同步任务。
- **审计记录去重导出按钮**：移除顶栏重复的「导出 CSV」按钮，仅保留表格工具栏内唯一的「导出已加载 (N)」入口并明确提示导出范围与「加载更早记录」。
- **`DataTable` 同 tick 连续勾选竞态**：通过 ref 同步维护最新选中 ID 集合，防止快速连续勾选丢选；批量操作栏提示位于当前筛选外的选中项数量。

## [0.3.229] — 2026-12-20

### Added

- **数据库面板支持自然语言执行变更（`apply`）**：在「数据库 → 数据库操作」中新增 **`执行变更`** 模式（向 Agent 传递 `operation: "apply"` 与 `credential_mode: "auto"`，同步注入受审计的 `mcp_dosql_exec`），支持通过自然语言直接执行建表、增删改、DDL、迁移与回填（可在需求中要求 `dry-run` 预演回滚），并附风险提示横幅与独立按钮区分。

### Fixed

- **数据库面板中文错误提示与防裁切**：将 `dosql_database_binding_missing`、`dosql_connection_uri_invalid`、`dosql_database_not_bound` 映射为清晰中文操作指引，避免直接展示内部错误码；补齐容器 `w-full min-w-0 overflow-x-hidden` 修复右侧 `带入 DoSql` / `运行 DoSql` 按钮被截断的问题。

## [0.3.228] — 2026-12-20

### Added

- **统一 `DataTable` 表格组件批量操作、筛选密度与导出能力，并补齐机器下线与全站表格改造**：
  - 增强通用 `DataTable`（`components/ui/data-table.tsx`）：内置可选行勾选与跨页全选（`allFilteredIds`）、扁平化批量操作栏（`batchBar`）、列显隐切换菜单（`columnToggle`）、吸顶表头与内部纵向滚动（`stickyHeader` / `maxHeightClassName`）、安全 CSV 导出（`lib/csv-export.ts`，含 UTF-8 BOM 与公式注入转义），并收紧 `compact` 密度行高以提升一屏可视行数。
  - 后端 `/v1/assets/machines` 新增事务化且受审计的批量动作 `set_lifecycle`（`active` / `inactive`）与 `set_tags`（`add_tags` / `remove_tags`）；`/v1/assets/systems` 新增 `batch_set_active`；复用现有 `active`/`inactive` 标签契约且不增加 `MongoGatewayStore` 方法数。
  - **机器资产**：在列表行操作菜单、详情页菜单及批量栏新增 **标记下线 / 恢复在用**，批量栏新增 **打标签**、**删除**（强二次确认，支持超过 100 台自动分批）；筛选栏补齐 **未标注** 状态、**SSH 凭据绑定** 与 **关联 Agent** 筛选；顶部合并 **导入** 下拉菜单（CSV / 文本），默认展示 7 个核心数据列 + 固定右侧操作列并收紧为单行紧凑布局（次要列收进「列设置」按需展开），解决一屏显示不全与右侧截断。
  - **业务系统、凭据资源、平台管理（实例/用户/授权）、边缘代理路由**：统一接入分页、吸顶表头、列设置、CSV 导出与批量操作（业务系统批量启停；凭据增加状态筛选与批量吊销确认；平台管理增加用户搜索/状态筛选及实例批量归档恢复、用户批量启停、授权批量撤销；边缘代理增加搜索/状态筛选与批量启停）。
  - **审计记录、机器资源监控、资源目录、自动升级中心**：统一接入吸顶表头、列设置与筛选结果 CSV 导出。

## [0.3.227] — 2026-12-20

### Changed

- **更新固定 DoAgent 运行时至 `0.3.4` 并调整发布镜像构建顺序**：
  - 将 `backend/runtime-versions.env` 中已从制品库淘汰的 `doagent 0.2.47` 升级锁定至 `0.3.4`（`65f08a4f`），同步带来多租户符号链接逃逸防护、命令安全策略加固、多字节 UTF-8 截断修复与子进程管道回收改进。
  - 调整 `.cnb.yml` 中 `api_trigger_release` 的阶段顺序，与 `push` 流水线保持一致先构建发布 `web` 镜像再构建 `agent` 镜像，避免 Agent 基础镜像拉取或重建异常连带跳过控制台镜像发布。

## [0.3.226] — 2026-12-20

### Fixed

- **修复「Agent 连接与用量」运行与异常列表难以理解、陈旧升级回执误占「正在执行」的问题**：
  - 后端 `LoadPlatformMonitorData` 过滤 `agent:upgrade` 不可变的 `accepted` 受理回执（与 `observing` 一致，原始审计记录仍保留在「审计记录」中），消除数天前的升级预检/执行回执长期占据「正在执行 30」并掩盖真实异常的问题。
  - 后端内部 `doops_ssh` 调用在 `CommandSummary` 中补记脱敏后的目标 `host[:port]`，并将 `isError` 返回由笼统的 `tool returned an error` 升级为结构化安全错误分类（`ssh_auth_failed`、`ssh_connection_refused`、`ssh_connect_timeout`、`ssh_no_route`、`ssh_connection_reset`、`ssh_host_key_mismatch`、`ssh_command_failed (exit=N)` 等），避免将远端原始输出写入审计错误。
  - `platform-monitor` 接口在版本聚合中补齐 `release_version`；前端「Agent 运行与版本状态」优先展示语义化版本号（如 `v0.3.225 (f7e7b36e)`），并将低频重连（如升级/重启）与高频 `频繁闪断` 区分展示；「近期异常与运行追踪」拆分「近期异常」（置顶 + 分类摘要 + 时窗累计提示）与「正在执行 / 待收口」，补充时间、耗时与中文可读原因，同时将完整原始诊断文本收纳于可展开详情中不丢失。

## [0.3.225] — 2026-12-19

### Fixed

- **延迟初始化 `run_item_artifacts` 分片索引**：避免 Gateway 控制面 MongoDB 首次启动建库时提前物化第 12 个集合，仅在超大巡检产物（>16 MiB）实际分片落库时按需创建索引，并在运行时集合校验中兼容既有分片集合。

## [0.3.224] — 2026-12-19

### Security

- **补齐控制台登出令牌吊销闭环（`POST /v1/auth/logout`）**：Gateway 新增 `POST /v1/auth/logout`，退出登录时服务端自动吊销当前密码登录签发的会话令牌并记录 `auth:logout` 审计事件，同时保留通过访问令牌模式导入的长期 PAT/API 令牌不被误删；登录页表单补充 `<form onSubmit>` 与动态当前域名占位提示，支持在地址与用户名框直接回车登录。

### Performance

- **优化巡检报告详情查询性能（消除 41×3 次历史全表扫描）**：MongoDB 控制面为 `monitor_run_item` 序列查询、`monitor_run` 时间序、`monitor_resource_snapshot` 时间窗及 `run_item_artifacts` 分片表补齐复合索引；`attachMongoMonitorRunItemDiffs` 改为有界轻量投影查询并合并批查 `monitor_run` 元数据与分片产物，大幅降低单次报告打开耗时。

### Fixed

- **修复业务态势大屏与监控趋势漏数及节点口径分裂**：业务态势大屏改为 24h 共享监控缓存、接入首页同一套 `buildAttentionItems` 风险口径与离线节点列表，空台账时回退展示实采主机数，无采样或异常时严禁亮绿牌显示「全网运行平稳」；后端统一 `ReadMonitorTrendBuckets` 与 `BuildMonitorOverview` 主机/集群快照过滤谓词以纳入 SSH 与 Skill 主机样本；首页与平台管理统一按部署形态展示 K8s/Docker/Linux 并显式注明历史离线实例数。
- **修复 AI 助手多轮对话错序与附件上传失败**：在 ACP 流式管道中为每轮 `text-*` / `reasoning-*` / `plan-update` 事件统一加 `${commandId}:` 前缀，彻底消除多轮消息 ID 冲突与覆盖错序；修复附件载荷字段名 `content_base64` → `base64_data`，恢复日志与文本附件上传。
- **修复全站弹窗排版坍缩、高危派单推荐与假断网横幅**：基础 `Input`/`Textarea` 补齐默认 `w-full`（并修正 4 处紧凑行内输入宽度），`Modal` 标题栏补 `flex-1`，复盘弹窗去重关闭按钮并按词边界截断标题；派任务意图匹配默认拦截未显式提及的高危清理/止血与邮件治理 Skill；任意控制台接口或重试连接成功后自动清零假断网横幅；DoSql 数据库工作台补充可见扫描加载态与空态引导、单凭据自动选中。
- **统一全站导航文案、地标语义与交互细节**：补齐新手引导第 1 步正文并按角色区分指引；全站清理「部署 → 升级 Agent」「凭据中心」「定时任务」「机器与集群资源」等废弃菜单名与 `modelProvider`/`opaque`/`operation_canceled` 内部代码词；控制面 AI 抽屉更名为「控制面 AI 助手」并移除默认删除预填与父重渲染清空状态缺陷；固定终端内联 AI 快捷键避免 `⌘↵ / Ctrl+Enter` 语义反转；控制台提升单一顶层 `<main>` 地标；修复 Agent 实例表最后心跳列被吸右操作列遮挡/透字与升级策略下拉框文字截断，并为终端工作区会话框补充可见标签。

## [0.3.223] — 2026-12-16

### Added

- **K8s 全节点本地磁盘直采与多租户节点只读模式（零 DaemonSet）**：`inspect-k8s-cluster` 新增并发调用 kubelet `/api/v1/nodes/<node>/proxy/stats/summary`，按 `capacityBytes - availableBytes` 真实核算全部 Ready 节点的 `rootFs`、`imageFs` 与 Inode 水位；新增 `k8s.node_disk` 基线检查（≥80% 告警、≥90% 严重，早于 kubelet `DiskPressure` 触发）、`node_disk_max_pct` / `disk_percent` 指标、`node_inventory` 磁盘明细表与单节点 `storage` 时序曲线；解耦节点只读与工作负载命名空间隔离，授予最小只读 `nodes` + `nodes/proxy` ClusterRole 的命名空间 Agent 将自动收窄并精确覆盖本命名空间驻留的全部宿主节点；在集群资产「节点明细」新增「本地磁盘」列。
- **单 Pod 宿主机覆盖盲区显式告警**：当命名空间工作负载跨多台独立宿主节点但无 `nodes` 只读权限时，`inspect-k8s-cluster` 将 `k8s.scope` 与 `k8s.node_disk` 标记为 `warning` 并列出未覆盖节点清单；`inspect-host` 在 Kubernetes Pod 内自动识别同命名空间跨节点分布并输出 `host.k8s_single_node_scope` 盲区告警与 `k8s_pod_scope` 元数据。

### Fixed

- **修复监控概览与首页卡片以均值掩盖单节点高磁盘及单 Pod 误导覆盖率缺陷**：后端 `BuildMonitorOverview` 与趋势桶新增峰值指标（`max_cpu_percent` / `max_memory_percent` / `max_disk_percent` / `peak_disk_asset`）与采样视角计数（`host_coverage_samples` / `k8s_pod_only_samples` / `k8s_node_disk_samples`），避免多台低水位主机平均后掩盖即将写满的节点；首页 KPI 将「在线节点」更正为「在线 Agent」，「资源峰值水位」优先展示峰值与最热节点，当仅含 K8s 单 Pod 本机样本时显式标注「单 Pod 宿主视角」而不再误导显示「覆盖 1/1」。

## [0.3.222] — 2026-12-16

### 修复

- **升级控制器版本探测兼容多行启动日志**：修复 `doops-agent upgrade-run` 校验新 Pod `/app/doops-agent -version` 输出时未按行匹配的问题，兼容容器 cgroup 内存软限等 stderr 日志与 `release=... commit=...` 同屏输出。

## [0.3.221] — 2026-12-16

### 修复

- **代理升级 Job 调度继承与镜像同步修复**：同集群代理升级 Job 现自动继承代理 Agent Pod 的 `nodeSelector`、`tolerations` 与 `affinity`（兼容带污点节点池），且控制器容器优先拉取代理命名空间可达的源镜像；`mirror_sync` 改为 `skopeo copy --all --preserve-digests` 推送至不可变 Tag 后二次校验目标 Digest，并完整透传脱敏后的真实工具错误与 Job 失败原因。

## [0.3.220] — 2026-12-16

### Added

- **建立云原生自动化版本与升级中心（对标 Rancher / OpenTelemetry OpAMP / Teleport / KubeEdge 最佳实践）**：
  - **全链路语义化版本与运行态可视化**：Agent 握手 `initialize` 上报的 `release_version`、`pod_namespace` 与 `delegateUpgrade` 能力已贯通 Gateway、MongoDB 持久化、`GET /v1/admin/instances`、`GET /v1/platform-monitor`、控制台实例列表与升级中心，直观展示 Gateway 与全量 Agent 的版本号、短 commit 与版本漂移状态。
  - **新镜像自驱 Go 升级控制器（`doops-agent upgrade-run`）与同集群代理升级（`doops_agent_delegate_upgrade`）**：控制器编译进候选新镜像，摆脱旧 Agent 内嵌脚本限制；支持按 `DOOPS_GATEWAY_CLUSTER` / `DOOPS_GATEWAY_INSTANCE` 自动探测目标 Deployment，执行「写入运行态备份 ConfigMap → `RollingUpdate (maxUnavailable=0, maxSurge=1)` 安全滚动 → 过滤 `Evicted`/`Failed` 僵尸 Pod 核验 Ready、digest、`/app/doops-agent -version` 与 `/health/ready` → 失败自动回滚」四步硬约束，同时无缝兼容无 Helm 纳管或历史 Helm 存在 `failed` revision 的 Deployment。
  - **Gateway 服务端自动化编排与内网 Harbor 镜像映射**：新增管理员接口 `/v1/admin/upgrades/{overview,releases,policies,rollouts,discover}`（持久化在规范 `system_state` 集合，不增新表、不增后台定时器），提供 **版本目录（Release Catalog）**、**集群代理与内网仓库前缀映射（保留不可变 `sha256` digest 并支持升级前 `skopeo copy --preserve-digests` 自动预同步）**、**金丝雀先行与分批灰度**、**活跃任务排空等待（Drain）**、**事件驱动重连验收（`boot_id` + `release_commit`）** 以及**单批失败自动熔断暂停、一键继续与一键回滚**，刷新或关闭浏览器不中断执行。
  - **控制台「自动化版本与升级中心」与 CLI 编排子命令**：平台管理「Agent 版本升级」重构为包含「版本矩阵与批量升级」「服务端升级任务」「版本目录」「集群代理与内网镜像」与「单机手工模式」的一站式自动化升级中心；CLI 新增 `doops upgrade status|release|policy|rollout|discover` 子命令，完整兼容原有 `doops upgrade --target ... --image ...` 单机用法。

### Fixed

- **修复 K8s 自升级校验未过滤 `Evicted` / `Failed` 僵尸 Pod 的缺陷**：在 `self_upgrade_scripts.go` 的基线采集与滚动校验逻辑中过滤 `status.phase in ("Failed", "Succeeded")` 及 `status.reason == "Evicted"` 的终止态 Pod，消除低磁盘节点驱逐残留 Pod 导致健康新 Pod 验收死等超时的问题。

## [0.3.218] — 2026-12-15

### Security

- **系统性修复 GitHub CodeQL 与 Trivy 扫描发现的全部高危与严重安全告警**：
  - **容器镜像与依赖 CVE 清零（Trivy）**：升级 `github.com/jackc/pgx/v5`（`v5.7.6` → `v5.13.0`，修复 2 个 Critical CVE 并同步适配 `pgx` v5.13 多主机端口解析）、`golang.org/x/crypto`（`v0.48.0` → `v0.61.0`）、`golang.org/x/text`（`v0.34.0` → `v0.45.0`）与 `github.com/klauspost/compress`（`v1.16.7` → `v1.21.0`）；`Dockerfile.web` 切换至 `node:24-alpine` 并在构建期执行 `apk upgrade`、移除运行期无用的内置 `npm`/`corepack`，消除全部 Debian 基础镜像与 `tar` 高危 CVE。
  - **后端 Go 安全加固（CodeQL）**：将 DoSql `datadiff` 的 `WHERE` 过滤改为结构化参数化语法编译（支持 `=`/`!=`/`<>`/`<`/`<=`/`>`/`>=`/`LIKE`/`IN`/`BETWEEN`/`IS [NOT] NULL` 及 `AND`/`OR`/括号，拒绝子查询与函数注入），并对表名/列名按静态字符白名单重建；强化工作区 `extractTarGz` 路径边界、实际解压字节上限并安全跳过符号/硬链接（防 ZipSlip 同时兼容含软链的项目归档）；为 `git_http` 与 `skills_registry` 补充绝对根目录前缀约束（防路径穿越并兼容 `_` 开头 session 仓库名）；为 `asset_coverage` 与 JSON 响应统一补充 `X-Content-Type-Options: nosniff` 并隔离 GET/POST 响应流；规范化 `requestClientIP`/`sanitizeAuditClientIP` 至 `netip.Addr` 并在 `git_tunnel` 解耦 `r.BasicAuth` 与 API Token 摘要；为 `edge_*` 环境整数与切片/Map 分配消除越界转换与溢出风险。
  - **彻底清理已退役 Gateway SQLite/SQL 控制面遗留资产与防回流护栏**：物理移除零引用的 `gateway_sqlite_asset_schema.sql`、`gateway_sqlite_asset_monitor_upgrade.sql`、`gateway_store_schema.go`、`audit_indexes.sql`、`audit_indexes.go`、`credential_store_scan.go`、`monitor_snapshot_store.go`、`gateway-sqlite-snapshot.py`、历史静态清单 `skills/agent/dosql/config/`，以及控制面文件中残留的全部零调用 SQL 语句、`WHERE ... = ?` 片段、列名常量、行扫描器与 SQLite/MySQL 时代死代码和过期注释；升级 `TestArchitectureControlPlaneNoRawSQL` 与前端 `lib/console-guards.test.mjs` 护栏，严格区分「MongoDB 控制面零手写 SQL」与「DoSql 面向目标数据库的受控原生 SQL 执行」边界；为 DoSql `backfill` 补齐 `SET`/`WHERE` 动态子句词法安全校验（拦截分号、注释、括号逃逸、子查询与 `SET` 注入 `WHERE`）。
  - **前端 Web BFF 与 Python 插件加固（CodeQL）**：`allowedGatewayBase` 与 `readGatewayIdentity` 严格返回服务端配置白名单或规范化 loopback origin（消除 Critical SSRF 告警）；`GatewayWsPool` 钳位调用超时上限（防定时器资源耗尽）；全量移除前端 `Math.random()` 并替换为 Web Crypto `crypto.getRandomValues`；以迭代扫描替代单次 HTML 注释/标签正则清理并收紧终端 CSI 字符区间；加固 `docodesec` 与 `k8s` 脚本的协议输出与标签/URL 校验。

## [0.3.217] — 2026-12-15

### Security

- **收敛普通用户 RBAC 权限边界与跨目标越权防线**：
  - **告警认领目标隔离与防覆盖**（`POST /v1/monitor/alert-governance`）：`alertAckRecord` 补充 `cluster` / `instance` 范围字段；非平台管理员认领告警必须提供已授权的具体目标且与 `alert_key` 内嵌目标或巡检运行明细一致，禁止跨目标认领或覆盖其他成员/管理员认领记录；同时兼容前端 `duration_mins` 与 `duration_minutes` 参数并按目标范围隔离前端认领匹配。
  - **平台级 CMDB 写操作统一收口至平台管理员**：`POST /v1/assets/cluster-profiles`（`create`/`update`/`delete`/`unlink`）、`POST /v1/assets/clusters`（`attach`）、`POST /v1/assets/images`（仓库源增删改、删除仓库、触发扫描与扫描计划）及 `POST /v1/assets/machines`（`update`）均统一校验 `active && isAdmin`（非管理员返回 `403 inventory_forbidden`），与控制台管理员页面口径完全一致；只读查询继续按目标授权过滤。
  - **资源目录跨创建者写保护**（`POST /v1/assets/catalog`）：补充账号活跃态前置校验，并限制非平台管理员仅可编辑或删除本人创建的目录条目，禁止覆盖或删除管理员及其他成员在共享目标上登记的数据库或代码仓库记录。
  - **脱敏非管理员非必要全局元数据**：`GET /v1/platform-monitor` 在 `ConnectionEvents[]` 中对非管理员清空内网源 IP `remote`；`GET /v1/skills` / `GET /v1/skills/<slug>` 对非管理员隐去系统内置 Skill 的全平台 `run_count` 与 `last_run_at_ms`；`GET /v1/plugins` 对非管理员省略管理员 `updated_by` 用户 ID。

### Fixed

- **对齐普通用户控制台展示口径**：首页「任务与调度」卡片对普通用户不再展示隐藏的「定时任务 N」计数；AI 助手顶栏「资产处置」快捷入口仅向平台管理员展示；技能包列表对普通用户不再在系统技能卡片展示冗余的 0 次执行计数。

## [0.3.215] — 2026-12-14

### Changed

- **全面统一控制台核心列表页至框架级 TanStack `<DataTable>` + Radix UI 表格体系**：
  - 升级 `@/components/ui` 表格框架原语：`<TableHead>` 默认强制 `whitespace-nowrap` 防止中文表头断行；`<DataTable>` 支持 `meta.sticky = "right"` 右侧固定操作列（不透明 OKLCH 表面防止底字透出）、`density="compact"`、`bordered={false}`（消除 Modal/Sheet/Card 内嵌套娃边框）、`onRowClick` 与可展开子行 `renderSubRow`；新增有界单行省略原语 `<DataTableEllipsis>` 与「主操作内联 + Radix `DropdownMenu` 收纳」原语 `<DataTableRowActions>`；
  - 将 **凭据资源**、**审计记录**、**业务系统与网站**、**集群资产**、**机器资产**、**机器资源**、**镜像台账** 与 **平台管理**（实例、用户、授权、令牌、模型策略、Webhook 与代理路由）共 11 个核心页面组件全量收口至 `<DataTable>`，统一列头排序、有界省略、右侧固定操作列与溢出菜单体验；
  - 在 `lib/console-guards.test.mjs` 新增全站表格框架防线与 `lib/data-table.test.mjs` 单元测试，自动阻断退回手写 `<Table>` 或在表格内使用无界 `truncate`，并同步更新 `DESIGN.md`。

## [0.3.214] — 2026-12-14

### Performance

- **消除「凭据资源 → 我管理的」N+1 请求风暴，将 135+ 凭据首屏加载从 271 次请求收敛为 1 次批量请求**：
  - Gateway `GET /v1/credentials?view=managed` 支持 `include_details=1` 参数，通过两次 MongoDB `$in` 索引批量查询一次性返回已授权凭据的元数据、版本列表与目标绑定（并在投影阶段排除 `version.payload_ciphertext`，零明文或密文泄露）；
  - 控制台 `CredentialPanel` 默认启用单次 `include_details=1` 批量读取；即使对接旧版 Gateway 也会先立即渲染全部凭据列表再后台渐进补齐版本与绑定，单个详情请求波动不再清空整表。

### Fixed

- **修复「凭据资源」加载期间显示 `全部 (0)` 与空白黑表、以及目标就绪触发整组件重复挂载的问题**：
  - `CredentialPanel` 加载且列表为空时显式呈现「正在加载凭据列表...」占位行，消除无提示空白表体验；
  - `ConsoleShell` 移除 `CredentialPanel` 上依赖 `selected?.key` 的 `key` 后缀，且 `managed` 视图加载不再因目标心跳或初始水合被中止重拉。

## [0.3.213] — 2026-12-14

### Fixed

- **全面收敛控制台表格在 `1280px` 笔记本屏宽下的列宽溢出与右侧按钮裁切问题**：
  - **审计记录**（`AuditPanel`）：为「执行主体 / IP」「目标 / 会话」内的 `truncate` 容器补充 `max-w-*` 上界，消除长会话 ID 撑宽 `408px` 导致右侧「目标」与「耗时」列溢出的问题；
  - **业务系统与网站**（`BusinessAssetsPanel`）：收紧「站点与域名」「DNS 解析」「归属部门」列宽上界与单元格横向留白，确保 9 列完整呈现且最右侧「操作」列不再被挤出视口；
  - **镜像台账**（`ImageLedgerPanel`）：调整分栏比例（`lg:col-span-3 / lg:col-span-9`），收敛项目/镜像/标签列宽与紧凑操作按钮，消除右侧「漏洞风险」与「操作」按钮裁切；
  - **机器资产**（`MachineAssetsPanel`）与 **机器资源**（`SystemResourceMonitor`）：统一为表头与紧凑列补充 `whitespace-nowrap`、收紧 `UsageBar` 与辅助摘要宽度，消除「网络 / 负载」表头被挤成 4 行竖排及「操作」按钮半裁问题；
  - **集群资产**（`ClusterAssetsPanel`）与通用 `DataTableColumnHeader` 补充表头 `whitespace-nowrap`，杜绝短中文表头断行。

## [0.3.212] — 2026-12-14

### Fixed

- **确保 MongoDB 审计清理回执与删除在同一多文档事务内原子提交或回滚**：
  - 修复 `purgeMongoAuditBefore` 在事务外调用 `StartAudit` 创建 `audit:purge` 回执的问题；现将回执序列号分配、写入与最终状态完成全部纳入同一个 MongoDB 多文档事务内，回执校验或写入失败时与审计删除一并原子回滚，不再遗留孤立的 `running` 状态回执。

## [0.3.211] — 2026-12-14

### Fixed

- **修复「凭据资源」表格在关联多台机器时长摘要撑爆列宽导致样式错乱的问题**：
  - `CredentialPanel` 关联机器摘要由无界 `truncate` 收敛为带 `max-w-56 truncate` 与 `title` 悬停提示的有界单行省略，避免多机长名称撑宽「目标与关联资产」列并将「操作」列挤出右侧视口；
  - 为「类型」「归属」「状态」表头与单元格补充 `whitespace-nowrap` 防止中文列被压成单字竖排换行，并为「名称 / 备注」「目标与关联资产」「操作」设置合理最小/最大宽度约束，笔记本常见宽度（1280px/1440px）下整表无横向溢出错位。

## [0.3.210] — 2026-12-14

### Fixed

- **修复原生 SSH / Sudo 临时运行时凭据清理与 RPC 返回的竞态窗口**：
  - `handleGatewayToolCall` 在释放资源租约并向客户端写回最终 JSON-RPC 响应之前，同步逆序执行 `preparedSSH`、跳板机与 `preparedSudo` 临时运行时凭据清理（`runAuthCleanups`），避免客户端收到返回后立即吊销凭据时撞上尚未落库的 `credential cleanup pending`；
  - `MongoGatewayStore` 审计读写（`StartAudit`、`nextAuditEventID`、`finishAuditInContext`）统一先快照本地 `db := s.database`，同时测试句柄 `testMongoStore.Close` 切换至真实已断开的 `*mongo.Client`，消除连接退场竞态下的空指针 panic 并与生产 `ErrClientDisconnected` 行为对齐。

## [0.3.209] — 2026-12-14

### Changed

- **Gateway 控制面彻底收敛为单一 MongoDB 存储引擎**：
  - `DOOPS_GATEWAY_STORE` 默认并仅支持 `mongodb`（要求启用 TLS 与多文档事务的 MongoDB 副本集，11 个规范聚合集合）；传入已退役的 `sqlite`、`mysql` 或其它未支持值一律在启动阶段 fail-closed 报错 `gateway_store_invalid`，绝不静默回退；
  - `doops-gateway` 子命令（`serve`、`secret-key rotate`、`audit export`、`store backup`、`user`、`token`、`grant`、`enroll`）统一直连配置中的 MongoDB 副本集，历史 `-db` 参数保留为废弃兼容忽略项；
  - 升级架构收敛护栏 `TestArchitectureSchemaTableBudget`、`TestArchitectureGodObjectMethodCeiling` 与 `TestArchitectureGatewayHubSQLStoreBoundary`：冻结 11 个规范 MongoDB 集合（含超大巡检产物分片集合 `run_item_artifacts`），强约束 `GatewayStore` 方法数为 `0`、生产 `internal/server` 零 `modernc.org/sqlite` 导入且除目标库引擎 `dosql_*.go` 外零 `*sql.DB/*sql.Tx` 引用，同时彻底清空 Tier C 遗留写入基线；
  - 同步更新 `CONFIGURATION.md`、`doops-gateway.env.example`、`DOOPS_GATEWAY_TUNNEL.md`、`DOOPS_API_GUIDE.md`、`CREDENTIAL_RESOURCES.md`、`README.md` 与落地页文案。

### Removed

- **彻底移除历史 Gateway SQLite 控制面存储与迁移产物（净删逾 20,000 行代码）**：
  - 删除 `GatewayStore`、`OpenGatewayStore`、`GatewayHub.store`、全部 `sql*Store` 适配器、SQLite 进程锁（`db_lock.go`）、`testdata/gateway-sqlite-schema.sql` 与全部 `backend/docs/migrations/*.sql`（DoSql 目标数据库引擎驱动与单测不受影响）；
  - `doops-skill.tar.gz` 发布包与契约测试不再携带已退役的 SQLite 迁移脚本；
  - 全部 `backend/agent/internal/server`、`backend/agent/pkg/gatewaycmd`、`backend/gateway` 与 `backend/test` 端到端测试全面迁移至真实 TLS MongoDB 8.0 副本集执行，并纳入 GitHub Actions CI。

### Fixed

- **在真实 MongoDB 8.0 全量回归中发现并修复多项控制面等价性缺陷与安全缺口**：
  - 修复 `resolveMongoInventoryActor` 未在事务内复验调用方 `TokenID` 是否被吊销或过期的安全缺口（补齐与 `classifyTokenRecord` 一致的实时令牌状态校验）；
  - 修复 `TargetHasActiveAgentEnrollment` 遗漏 `enrollment.confirmed_at != ""` 条件导致未确认注册令牌被误判为已激活的问题；
  - 修复 `GetMonitorRunDetail` 补齐跨次巡检 `item.Diff`（含分片产物重组与指标/检查项增量对比）；
  - 修复 `ListPlatformSkills` 在 `includeBody=false` 时误被磁盘状态覆盖持久化分类索引、`UpsertPlatformSkill` 磁盘化后仍内联大文本，以及 `reconcilePluginDeclaredMCPServer` 遗漏 `TargetModes`/`ReadTools`/`ApplyTools`；
  - 修复 `RecoverInterruptedExecutions`、`purgeMongoAuditBefore`（事务化并保护 `outcome_unknown`、`audit:purge` 回执与在途 `agent:upgrade`）、`exportMongoAuditEventsGzip`（补齐 `_resource_audit.resource_refs_json`）、`SetUserDisabledByAdmin`（保留既有 Token 以便正确返回禁用态并在解禁后恢复）、`diagnosticMongoAppSeries`（归一化序列回读）、机器删除/重绑清理以及 `audit_events` 的 `audit_started_ms_idx` 索引。

## [0.3.208] — 2026-12-14

### Fixed

- **对齐 `TestPlatformSkillsCRUDPermissionsSyncAndInspectionDriver` 内置 Skill 数量断言至收敛后的 5 个核心内置包**：
  - 修复 `v0.3.206` 内置 Skill 收敛（14 → 5）后遗留的旧数量基线测试断言（`>= 8` → `5`），打通全量 Go / MongoDB / Web / Skill 实跑发布门禁。

## [0.3.207] — 2026-12-14

### Changed

- **放开管理员出站 Webhook 目标地址限制（配了就能用）**：
  - 移除 `validateWebhookURL` 与 `webhookDialContext` 对私网 IP（`10.x`、`172.16.x`、`192.168.x` 等）及仅限 HTTPS 的硬拦截，支持管理员直接配置公网、校内私网及 K8s 集群内 HTTP/HTTPS 外部系统回调地址；同步放宽前端「平台管理 → 出站 Webhook」URL 校验与提示。

## [0.3.206] — 2026-12-14

### Changed

- **内置 Skill 插件彻底收敛（14 → 5 核心内置 + 可选外部插件）**：
  - `inspect-host` 统一吸收 GPU 算力/ECC 监控与非 K8s 宿主机单机容器运行时采集（无 GPU 或纯 K8s 节点静默零噪音）；
  - `host-security` 统一吸收核心软件包版本基线（`packages[]`）与违规代理/异常进程明细（`suspect_processes[]`）；
  - `inspect-app-web` 升级为「网站可用性与安全巡检」，新增可选开关 `CHECK_SECURITY_SURFACE` 吸收 OWASP 安全头与敏感路径低速暴露扫描；
  - 将 `image-registry-discovery` 迁出内置核心至可选外部插件包 `plugins/harbor/`（与 `plugins/cnb/`、`plugins/dodns/`、`plugins/doemail/`、`plugins/docodesec/` 对齐）；
  - 正式淘汰冗余/空壳内置插件（`gpu-governance`、`inspect-container-runtime`、`inspect-package-vuln`、`inspect-proxy-evasion`、`attack-surface-scan`、`inspect-backup-health`、`inspect-database`、`asset-inventory`），并在 Gateway 启动时自动清理旧版本由 `system` 预置的退役记录（保留管理员手动安装的外部插件）；
  - 移除 `SkillPluginHost` 内历史残留的两个定制工作台组件（`GpuGovernanceWorkbench` 与 `AssetInventoryWorkbench`），全面收敛为纯通用声明式渲染引擎。

### Fixed

- **打通插件中心工作台、定时巡检计划与运行记录的完整联动**：
  - 后端 `GET /v1/monitor/runs` 新增 `?skill=<slug>` 精确过滤（SQLite 与 MongoDB 双后端），彻底解决高频定时任务把低频每日插件记录挤出 40 条窗口的问题；
  - `POST /v1/monitor/runs` 在指定 `schedule_id` 时支持携带单个 `skills` 与 `inputs` 参数覆盖，同时完整保留计划的 `scope_mode=ssh_machines`、`machine_ids`、`targets` 与 `tags`；
  - `SkillPluginHost` 打开即自动加载关联定时计划，自动回填已选凭据、阈值与目标节点，已存在定时计划时切换为「保存并同步到定时计划」与「暂停/恢复定时」，顶部「刷新实时状态」直接复用关联定时计划模式与参数；
  - 插件运行出现执行失败（如 `skill_sync_failed: target busy`）时，在「实时工作台」顶部直接展示真实失败原因与「立即重试」按钮，并自动回退呈现最近一次成功采集的有效指标与资产明细，不再刷空工作台；
  - Gateway 下发 Skill 同步（`syncOneSkillToAgent`）遇到短暂 `target busy` 时增加有界退避重试，避免偶发并发锁冲突直接打红工作台。

## [0.3.205] — 2026-12-14

### Security

- **收紧 `POST /v1/tunnels/agent-token` 隧道 Agent 接入令牌签发权限至仅平台管理员**：
  - 修复普通用户凭借共享目标 `target grant` 即可签发 `tunnel-agent` 接入令牌的横向冒充越权风险，后端强制校验 `UserIsPlatformAdmin`（非管理员返回 `403 admin_required`），前端 `ServicePreviewDialog` 同步按管理员身份隐藏签发按钮；
  - 强化 `skills/agent/agent-onboard/SKILL.md` 的管理员/普通用户权限边界、严禁跨集群复用 `kubeconfig`/`DOOPS_AGENT_ENROLL_TOKEN` 与严禁回显令牌明文红线。

## [0.3.204] — 2026-12-14

### Added

- **CI 接入真实单节点 TLS MongoDB 8.0 副本集测试基座**：
  - 新增 `backend/scripts/start-test-mongodb-rs.sh`（自动签发本地 CA 与服务端证书、拉起单节点 TLS `rs0` 副本集并等待 `PRIMARY` 就绪），并接入 `.github/workflows/ci.yml` 的 Go 测试任务，使全部 Gateway MongoDB 集成与 E2E 测试在每次 CI 中真实执行而不再跳过；
  - 新增 `TestGatewayMongoMaintenanceOperations` 端到端集成测试，覆盖 MongoDB 下的告警治理持久化、审计清理/归档、主密钥轮换与全量 11 集合备份。
- **补齐 MongoDB 控制面运维与 CLI 维护命令能力闭环**：
  - `doops-gateway audit purge`、`doops-gateway audit export`（含 `-include-platform-events` 与 `-purge`）、`doops-gateway store backup`（全量 11 个控制面集合 Extended JSONL + `dataDir` 归档与 SHA-256 校验）以及 `doops-gateway secret-key rotate`（含 `-dry-run`、凭据版本与主机登录保险库事务重加密及 `secret_key_marker` 校验）全部原生支持 `DOOPS_GATEWAY_STORE=mongodb`，且零新增 `*MongoGatewayStore` 巨型对象方法。

### Fixed

- **修复 MongoDB 控制面下告警治理规则无法落盘的问题**：
  - `ops_alert_governance.go` 改为基于 `GatewayRuntimeStore.StoreDataDir()` 持久化 `ops_alert_governance.json`，修复生产 MongoDB 模式下告警静默与治理规则未持久化的问题。
- **修复长期在 CI 中被跳过导致漂移的 3 处 MongoDB 集成测试**：
  - 修正 `TestGatewayMongoAssetMonitorAndOverviewExtrasIntegration` 的规则生效时间竞态、`TestGatewayMongoImageLedgerBulkIngestIntegration` 的 `IncludeStale` 断言，以及 `TestGatewayMongoMonitorLifecycleIntegration` 在 G3 指标收敛后的标准指标键名。

## [0.3.203] — 2026-12-14

### Added

- **新增 Agent 侧 `agent-onboard` 运维技能与系统提示词边界强化**：
  - 新增 `skills/agent/agent-onboard/SKILL.md` 并注册至 `agentRuntimeImageSkills`，明确新 DoOps Agent 接入（Kubernetes 集群 Helm 部署 / 独立 Docker 主机接入）与集群资产登记的标准控制面路径（「平台管理 → 首次接入」+「资产台账 → 集群资产」）；
  - 在 `skills/agent/system_prompt.md` 明确禁止节点 Agent 反向拆解自身 Deployment / `doops-web` / `doops-gateway` 猜测安装命令，以及禁止在未物化 SSH 凭据的容器内反复试探 `ls /root/.ssh` / `ssh` / `showmount`，大幅减少无效探索轮次与上下文膨胀。

### Fixed

- **修复凭据列表关联机器/IP 映射失效的同款 `assetRequest` 误传 `session` Bug**：
  - `components/credential-panel.tsx` 原先调用 `assetRequest("machines", session)` 将 `session` 误作 `POST` body 导致读取关联机器静默失败，已随全站 `assetGet` / `assetPost` 读写分离一并修复。

### Changed

- **全站前端数据访问与格式化收敛**：
  - 新增统一底层 JSON 客户端 `lib/api-client.ts`（`apiRequest` / `apiGet` / `apiPost` / `apiPatch` / `apiDelete`），将 `lib/assets.ts`、`lib/tunnels.ts`、`lib/monitor-engine.ts`、`lib/alert-governance.ts` 全部收敛至统一 `consoleFetch` + `readJsonObject` 错误规范化通道；
  - 将 `lib/assets.ts` 彻底拆分为强类型只读 `assetGet` 与写入 `assetPost`，并沉淀权威 CMDB 台账类型与加载函数 `fetchMachines` / `fetchSystems` / `fetchClusters`，消除跨组件自造临时类型与 `body?: object` 编译期盲区；
  - `SituationalDashboardPanel` 与 `SystemResourceMonitor` 消除台账加载静默吞错（失败时显式展示警告条而非伪装为 0 台/0 站）；
  - 将分散在 6 个面板中的时间/耗时格式化与重复的 `toTargetModel` 收敛至 `lib/format.ts` 与 `lib/gateway.ts`。

## [0.3.202] — 2026-12-14

### Fixed

- **同步内置插件目录 `plugin_catalog.go` 与 `builtin-catalog.json`**：
  - 从 `doops.delivery` 后端插件目录中同步移除已退役的 `deploy-workload` 导航项与描述，打通 `v0.3.202` 全量 Go / Web / Skill / 安全契约发布门禁。

## [0.3.201] — 2026-12-14

### Added

- **信息中心视角重构「机器资产 → 机器详情」页（`<MachineDetailView>`）**：
  - 顶栏收敛身份徽章（运行状态、虚拟机/物理机、核心资产、区域、OS 停服 EOL 风险提示）、一键复制管理 IP、统一中文化采集/在线时间，并将「SSH 终端 / 文件浏览 / AI 排查 / 立即巡检」置顶为高频主动作，低频配置收进「更多」菜单；
  - 新增 4 列实时水位 KPI 卡（CPU + 负载 / 内存 / 存储进度条 + 活跃异常与 SSH 状态），并重组为 4 个主题页签：「概览与业务归属」（反向关联业务系统台账与网站入口、提升 K8s Node 与宿主机/虚拟机拓扑、结构化基础档案与标签芯片）、「监控与进程」（页内 6h/24h/7d 单机资源趋势图、Top 进程占比条、异常清单）、「连接与凭据」（受管 SSH 凭据与连通测试）、「巡检与审计」（近期巡检记录与单机操作审计）。
- **AI 助手与终端统一「在线预览」能力（`<ServicePreviewDialog>`）**：
  - 在「AI 助手」（`AgentUiPanel`）、「终端」（`TerminalPanel`）与 AI 分屏终端（`AgentTerminalPane`）顶栏新增统一的「在线预览」入口，复用 DoOps 授权隧道接口（`/api/tunnels/status`、`/api/tunnels/preview-grant`、`/api/tunnels/agent-token`），普通用户严格按 `UserCanUseTarget` 仅预览自身获授权 Agent 上的服务；
  - 自动合并 `tunnel-agent` 实时发现的监听端口与 AI 对话、命令输出及交互终端（PTY 实时流，自动剥离 ANSI 颜色码并支持跨分片嗅探）中识别到的本地服务地址，支持一键「内嵌预览（iframe）」、内嵌地址栏路径跳转/刷新与「新窗口打开」，并在隧道未接入时提供单次展示的 Agent 接入令牌签发指引；
  - `doops-agent` Helm Chart 新增可选 `tunnelPreview`（`gatewayUrl` / `agentTokenSecret` `secretKeyRef` / `backendAllow`）配置，零明文对接托管 `tunnel-agent`；AI 助手常用提示词新增「部署服务并在线预览」模板。
- **代码安全只读工作台（`docodesec`）与仓库分支/版本报告交付**：
  - 新增按需安装的 `docodesec` 只读工作台，支持查看目标绑定的脱敏报告、七项已知风险指标、整改组、问题明细与核销候选，支持下载 Markdown 与 JSON；
  - 支持在应用看板选择授权仓库与分支发起固定版本报告核验，代码仓库列表新增「扫描报告」按分支/时间查看概览与漏洞清单；任务清单新增必填 `delivery_id` 与进行中版本任务查询能力。

### Changed

- **清理旧版静态「发布应用」表单入口（`WorkloadDeployPanel` / `DeploymentForm`）**：
  - 从侧边栏与交付视图移除旧版表单式发布页面，统一收敛至「AI 助手」自然语言发布与「CI/CD 接入」。
- **升级 Go 1.26.12 运行时与 Web 依赖安全基线**：
  - 统一升级 Go 模块、CI/Release 流水线及基础构建镜像至 `Go 1.26.12`（`golang:1.26-alpine`），并将随机数生成切换为 `crypto/rand`；升级 Web 核心依赖（`next ^16.5.1`、`katex ^0.18.2`、`ws ^8.23.0`、`postcss ^8.5.23` 及传递依赖安全覆盖）。

### Security

- **收紧普通用户多处权限与隔离边界**：
  - 后端 `/v1/monitor/alert-governance` 补齐按管理员/目标授权/创建人维度的读写隔离与防越权删除校验；
  - 后端 `GET /v1/assets/images`（`listImageDiscoverySchedules`）按授权目标裁剪 `Targets`、校验零授权用户并脱敏 `CreatedBy`；
  - 后端 `POST /v1/monitor/runs` 传 `schedule_id` 前校验计划可见性，防止普通用户探测隐藏定时任务的提示词与命令；
  - 后端 `POST /v1/assets/machines`（非管理员 `update`）不再回显 `login_accounts` 且校验 `host_asset_id` 宿主机授权；`GET /v1/platform-monitor` 对非管理员脱敏连接事件 `Remote` 地址。

## [0.3.200] — 2026-12-14

### Changed

- **AI 助手运行态与事件回放彻底收口至目标 Agent，Gateway 保持纯透传，Web 控制台彻底无状态化**：
  - 在目标 Agent 侧新增进程内实时轮次中心（`doagent_turn_hub.go`，由 `mode=metadata` 声明 `live_turn_schema: "doops.sh/agent-live-turn/v1"`）：为每轮交互式 AI 执行维护单调递增事件序列 `seq`、有界环形回放缓冲（4096 帧 / 4 MiB）与 30 秒完成态短缓存，并通过 `doops_agent_prompt` 的 `mode=status` / `mode=attach`（支持 `turn_id`、`after_seq`、`skip_replay`）/ `mode=cancel` 暴露只读探测、增量续接与显式停止；观察者断连仅解绑订阅，绝不取消正在目标 Agent 上运行的 `doagent` 轮次；
  - Gateway 严格保持纯透传（鉴权、目标授权、审计与隧道路由），仅将 `status` / `attach` / `cancel` 映射为并发无锁 `ActionInfo`（且 `attach` 旁路订阅不重复累计 LLM Token 用量），不在 Gateway 增表或缓存对话事件；
  - Web 控制台 BFF `/api/rpc` 移除跨请求内存会话缓冲与 `attachProbe`/`attachSession` 私有协议，回归完全无状态的 WS↔NDJSON 桥接并新增 15 秒 `heartbeat` 保活帧，天然支持多副本与滚动重启；

### Fixed

- **修复 AI 助手执行长任务期间因网络抖动、反代超时、Web 控制台滚动重启或 Gateway 暂断导致的对话中途报错中断**：
  - 前端 ACP 传输层新增基于 `seq` 游标的运行中断线自动指数退避重连（通过 Agent `mode=attach` + `after_seq` 无缝续传剩余事件并按 `seq` 自动去重），用户刷新页面或经历后台 Web/Gateway 重启均无需重新提问即可自动续接实时输出并继续支持「停止」按钮；`apply` 发布扩展在状态失效时保持 fail-closed 强校验，未升级旧版 Agent 自动兼容回退。

## [0.3.199] — 2026-12-14

### Removed

- **彻底移除 Gateway 控制面 MySQL 存储引擎（Phase 1 存储引擎收敛，净删 3 万余行遗留代码）**：
  - 下线 `DOOPS_GATEWAY_STORE=mysql`、`DOOPS_GATEWAY_MYSQL_DSN`、`DOOPS_MYSQL_CONNECT_TIMEOUT` 及配套 MySQL 离线/运维子命令（`store mysql-copy`、`store mongo-migrate`、`store audit-scrub`），Gateway 仅保留生产 `mongodb` 与本地/测试 `sqlite` 双路径，配置 `mysql` 时启动 fail-closed 报错 `gateway_store_invalid`；
  - 移除 MySQL 控制面 schema、方言分支、行受影响守卫、割接脚本及旧文档，保留 DoSql 面向业务 MySQL 目标库的治理能力不受影响；同步更新配置模板、部署脚本、文档中心与架构守卫测试。

## [0.3.198] — 2026-12-14

### Fixed

- **修复「监控中心 → 业务态势」网站可用性、在用机器台账与集群数量显示为 0 的问题**：
  - 修复 `SituationalDashboardPanel` 调用 `assetRequest("systems" | "clusters" | "machines")` 时误将 `session` 作为第二个 `body` 参数传入导致错误发送 `POST` 请求并被吞错返回空数组的问题，恢复全校网站探活统计、异常网站与证书告警、在用/重点机器台账与集群数量展示。

## [0.3.197] — 2026-12-14

### Fixed

- **修复 AI 助手执行期间刷新页面直接中断后台会话的问题，支持刷新后无损续接实时执行流**：
  - BFF `/api/rpc` 对交互式 `doops_agent_prompt` 启用 `persistOnDisconnect` 后台持久桥接并携带 Gateway `execution_id` 断线续接标识：浏览器刷新或关闭流仅解绑当前 HTTP 订阅者，不再误发 `tools/cancel` 杀掉运行中的 Agent 任务，同时维护单会话有界回放缓冲（4096 帧 / 4 MiB）与短时断线完成态缓存；
  - 新增严格按 `(gateway, token, cluster, instance, session_id)` 五元组与同源校验隔离的 `attachProbe` / `attachSession` 续接协议；前端在刷新恢复会话时自动通过独立锁域 `<session>-meta` 读取模型元信息（避免与运行中任务的 `workspace:<session>` 锁冲突），自动去重历史水合与回放事件，立即恢复「运行中」状态、实时工具与文本流以及可用的「停止」按钮。

## [0.3.196] — 2026-12-14

### Added

- **前端运行期隐藏时间字段开关（`DOOPS_HIDE_TIME_FIELDS`）**：
  - 在 `PortalPublicConfig` 中新增运行期环境变量开关 `DOOPS_HIDE_TIME_FIELDS`（默认 `false`，支持别名 `DOOPS_CONSOLE_HIDE_TIME_FIELDS`），设为 `true` 时自动隐藏前端表格时间列、详情时间键值对、`<time>` 元素、行内时间戳/相对时间及图表时间刻度（豁免终端 PTY、输入框与代码块），改回 `false` 或移除环境变量即可即时恢复，无需重新构建镜像。

### Fixed

- **补全 `DOOPS_INVENTORY_SEARCH_SOCK` 配置文档并通过全量环境变量契约校验**：
  - 在 `backend/docs/CONFIGURATION.md` 登记 Agent 本地只读检索代理 Socket 环境变量 `DOOPS_INVENTORY_SEARCH_SOCK`，打通 GitHub Release `v0.3.196` 正式制品发布流水线。

## [0.3.195] — 2026-12-14

### Changed

- **监控中心三平面职责解耦（控制面 / 资源面 / 巡检编排彻底分离）**：
  - **控制面（「Agent 连接与用量」）**：收口为纯 Agent 隧道与控制面视图（运行总览、Agent 节点、使用排行、运行与异常），删除混杂其中的「单 Agent 监控与告警」页签；节点列表支持点击打开「单 Agent 详情抽屉」查看连接时间线、版本漂移、会话排队与近期异常，并可直达「机器监控」；
  - **资源面（「机器资源」）**：收口为「机器总览 + 单机监控」统一资源主页，承载宿主机/容器/K8s/站点时序曲线、告警规则与单机「立即巡检」，删除重复的「机器资产台账」页签；
  - **编排面（「自动化」）**：新增「巡检趋势」页签，统一承接按能力包查看历史指标趋势与单能力包执行，彻底移除监控页内的 `panel=skill` 双入口与旧路由兼容分支。

## [0.3.194] — 2026-12-14

### Added

- **AI 主动检索平台全局资产与凭据元数据（严格按登录用户全局权限隔离）**：
  - 新增 Gateway 统一只读全文检索接口 `GET /v1/search`（跨 SQLite、MySQL 与 MongoDB 引擎），支持多关键词与 `kinds=credential,machine,website,system,cluster,repository,database,image` 过滤，严格复用当前登录用户的全局权限边界（管理员可见全平台资产及平台/本人个人凭据；普通用户仅可见已获 `target grant` 授权目标的资产、本人个人凭据及绑定至授权目标的活跃凭据元数据且抹除 `owner_id`/`created_by`，机器反查仅限本人可见机器），全链路不触碰密文表、零明文返回；
  - 新增 Gateway↔Agent 反向控制通道（`gateway/inventory/search`）与 Agent 本地 `0600` Unix Domain Socket 会话绑定代理及 MCP 工具 `mcp_doops_inventory_search`：在多人共享同一 Agent 场景下，Gateway 为单次 AI 请求签发绑定 `(user_id, token_id, agent_key, TTL)` 的临时会话令牌并在每次检索时实时复验用户身份，请求结束立即注销，使 AI 在任何形态目标上都能安全、主动检索当前用户可见的凭据（含备注与关联机器）、网站、主机、代码仓库、数据库与镜像；
  - 工作区 `target.json` 资产投影同步写入绑定凭据的非敏感 `description` 备注（冲突条目自动清除）；控制面 AI 资产规划（`/v1/control-plane/ai/plan`）纳入当前用户可见凭据元数据并按用户问题关键词相关性排序，彻底消除此前仅截取前 40 条业务系统与机器导致的漏查盲区。

### Changed

- **彻底退役旧版 `mcp_doops_k8s_read` 工具，收口清晰三层 Kubernetes 运维能力**：
  - 从 `coreMCPContracts`、Agent 运行时白名单与内置 `doops` stdio MCP 移除已冗余的 `mcp_doops_k8s_read`，统一由开源只读 `containers/kubernetes-mcp-server`（`k8s` MCP，强制 `read_only=true` 且禁读 `Secret`/`TokenRequest`）承担结构化只读排查，受审计 `Bash`（`/app/skills/k8s/scripts/cluster-overview` 等聚合脚本与原生 `kubectl`/`helm`）承担灵活排查与授权内日常运维，`mcp_doops_helm` 承担带可信存证的 Helm 正式发布/回滚/卸载；
  - 保留底层 `doops_k8s` RPC 供控制面集群发现与 `doops k8s` CLI 兼容使用；同步更新内置 `inspect-k8s-cluster` Skill、`plugin.yaml` 及 `lib/plugins/builtin-l2-manifests.json`。
- **全面升级 Agent 系统提示词与核心运维 Skills**：
  - 在 `skills/agent/system_prompt.md` 顶部建立清晰的「平台资源能力与禁区总表」，明确告知 AI 哪些平台资源能用、哪些绝对禁止、哪些需交回上层受审计入口，并要求遇到系统、网站、主机、凭据用途/备注查询时优先主动检索；
  - 同步升级 `k8s`、`security-baseline`、`dosecurity`、`nginx-ops`、`vm-deploy`、`dosql`、`shell` 等核心 Skill 与权威技术文档（`DOOPS_API_GUIDE.md`、`CREDENTIAL_RESOURCES.md`、`NATURAL_LANGUAGE_DEPLOYMENT.md`、`SKILL_PRODUCT_DESIGN_MATRIX.md`）。

## [0.3.193] — 2026-12-14

### Fixed

- **修复终端「命令」页在 AI 助手运行时同会话排队卡死以及切换页面被锁死问题**：
  - 「终端 → 命令」模式在当前会话正被 AI 助手占用（`aiBusy`）时自动使用同源隔离会话后缀（`<session>-cmd`）执行单条命令，不再与 AI 助手的 `workspace:<session>` 租约互斥静默排队；
  - 将 `TerminalPanel` 升级为跨页签/跨视图持久化后台挂载（与 `AgentUiPanel` 一致），运行终端命令期间不再锁死侧边栏与浏览器前进/后退导航，离开「终端」页后顶部展示非阻塞状态条并可一键返回查看输出（仅在切换目标或会话前保留安全拦截）。

## [0.3.190] — 2026-12-13

### Added

- **凭据备注（`description`）持久化与全文检索**：
  - 在 Gateway 后端（SQLite、MySQL 与 MongoDB 全引擎及平滑列升级）为凭据资源新增非敏感单行备注字段 `description`（最长 256 字，拒绝换行与控制字符）；支持在 `POST /v1/credentials` 创建时填写，以及通过 `PATCH /v1/credentials/<id>` 在线维护（沿用 owner/平台管理员权限并强制落盘 `credential:metadata` 审计，绝不触碰或回显密钥明文）；
  - 控制台「资源与凭据 → 凭据」新增多关键词实时检索框，支持同时按凭据名称、备注、类型、归属、目标 Agent、关联机器名称与 IP 地址快速过滤，并支持在新建凭据、列表行内与详情弹窗一键编辑备注。

### Changed

- **精简凭据列表视觉噪音、弱化版本号展示**：
  - 移除正常已生效凭据行内的版本号下拉框（`第 N 版 · 使用中`）与重复的「已生效 / 可随时写入新版本轮换」提示，仅在待录入、待绑定、待验证或待激活阶段展示清晰下一步指引，并将「写入版本」更名为更直观的「录入内容 / 更新密钥」；
  - 将完整版本记录、内容摘要（digest）与安全轮换版本切换收敛至「详情」弹窗内，并附通俗轮换用途说明，保留完整零中断安全轮换能力的同时显著提升百级凭据列表的可读性。

## [0.3.189] — 2026-12-13

### Fixed

- **升级 `@agent-cloud/agent-ui` 至 `0.7.1`，修复 AI 运维助手模型不可见、执行过程黑屏与控制面资产清理死循环问题**：
  - 移除 `AgentUiPanel` 中屏蔽模型控件的 `renderModelControl={() => null}` 覆盖并将时间线证据模式恢复为 `evidence: "full"`，重新在输入框栏展示当前目标已绑定模型，在对话流实时呈现工具执行进度并在顶栏「终端」按钮恢复命令计数与运行中状态指示；
  - 打通主「AI 助手」与控制面资产维护闭环：新增顶栏「资产处置」抽屉入口，并对清理/删除/停用网站、业务系统、机器台账、目录资产与定时巡检计划等控制面资产变更请求自动路由至 `POST /api/control-plane/ai/plan`，即时弹出受审计确认计划卡片（保留「改为交给节点 Agent 执行」兜底按钮）；
  - 在 Agent 系统提示词（`skills/agent/system_prompt.md`）中明确 DoOps 控制面资产台账变更边界，防止目标节点 Agent 在无控制面凭证时反复尝试调用 `doops` CLI、Gateway HTTP 接口或本地数据库造成长时间空转。

## [0.3.188] — 2026-12-13

### Added

- **新增运行期 GitHub 链接显示开关（`DOOPS_SHOW_GITHUB_LINKS`）**：
  - 支持在复用同一不可变 Web 镜像的前提下，通过容器运行期环境变量 `DOOPS_SHOW_GITHUB_LINKS=false`（默认 `true`，亦兼容 `DOOPS_CONSOLE_SHOW_GITHUB_LINKS` 及 `deploy-web-console.sh --show-github-links true|false`）一键隐藏门户页头、移动端菜单、页脚、落地页与文档详情页中的全部 GitHub 外部链接与源码跳转，便于私有化与校内环境按需关闭。

## [0.3.187] — 2026-12-13

### Added

- **Kubernetes 集群与「命名空间 = 项目」全景台账与实时资源总览**：
  - 升级内置 `inspect-k8s-cluster` 巡检 Skill，补全集群级 `node_inventory`（含节点内网 IP、角色、Ready/不可调度状态、版本、系统、运行 Pod 数与实时 CPU/内存占用）及全量 `namespace_inventory`（覆盖业务项目、系统底座与空置命名空间，按项目维度汇总 Deployment/StatefulSet/DaemonSet/Job/CronJob、Pod 就绪与异常重启、CPU/内存用量、Service 数、Ingress 域名列表、PVC 绑定状态与专属 Agent 标记）；
  - 重构「资产台账 → 集群资产」页面，展示集群 5 项核心 KPI、按「业务项目 / 存在异常 / 系统底座 / 空置」分组的项目总览表、自动通过 Ingress 域名匹配业务系统名称、自动通过节点 IP 关联机器台账、自动收敛同集群项目级 Agent，并提供一键「立即巡检刷新」、直达项目明细与 AI 排查入口；
  - 升级「Kubernetes 实时资源」页，补齐 `Service`、`Ingress`、`PVC` 三类实时资源查询，并将全集群默认首屏升级为按命名空间聚合的「项目总览」视图与下拉项目切换器。

- **通用可安装 `cnb` 插件与 CNB 组织仓库资产自动同步**：
  - 新增独立可安装插件包 `plugins/cnb/`（含 `plugin.yaml`、`SKILL.md`、纯 Python 3 只读发现脚本 `scripts/cnb_sync.py` 与只读 stdio MCP `mcp/server.py`），支持按组织路径（`org_slug`）、CNB Host（默认 `cnb.cool`）、是否含子组织、是否含归档仓库及启停状态配置（`plugin:cnb:org`），通过受管 `opaqueSecret` 凭据（`DOOPS_CRED_FILE_CNB_CREDENTIAL`）零明文分页发现活跃与归档仓库，并支持手动触发与 `monitor_schedules` 定时计划自动触发；
  - 新增声明式 `capabilities.catalog_outputs: [repository]` 与 Gateway 侧通用 `repository` 资产目录幂等同步引擎（`repository_catalog_sync.go`），以稳定外部标识（`external_id = cnb:<host>:<repo_id>`）去重并跟踪重命名/迁移、区分不同子组织同名仓库、同步归档状态、保护人工配置字段（名称、环境、默认分支、关联凭据及自定义属性），并在访问受限或失败时保留原有目录项不做缺失推断删除；
  - 代码仓库目录面板（`ResourceCatalogPanel`）支持展示同步仓库的归档（`已归档`）与可见性徽标。

## [0.3.186] — 2026-12-13

### Added

- **全量控制面配置声明式 YAML 与双向同步（`doops export` / `doops diff` / `doops apply`）**：
  - 统一支持 `Credential`（零明文元数据与目标授权）、`Machine`（含按凭据名跨环境绑定的受管 SSH 信息）、`BusinessSystem`（含网站入口与标签，保留服务端部署记录）、`CatalogAsset`（含 `database`/`image`/`repository` 及自动发现的 `plugin:<slug>:<key>`）与 `MonitorSchedule` 共 5 类资源的多文档/目录 YAML 导出、只读漂移对比与按拓扑依赖顺序幂等同步；
  - `Credential` YAML 严格禁止口令/私钥/载荷字段（解析期 fail-closed 拒收），并在目标环境缺少已激活版本时返回 `credentials_needing_payload` 与 `doops credential configure` stdin 录入引导；同步补齐 `cliBusinessWebsite.Tags` 读写支持。

## [0.3.185] — 2026-12-13

### Fixed

- **校准「监控中心 → 机器资源」资源水位与 SSH 失败原因分类**：
  - 对无 Python3 走 POSIX sh 降级采集但已获取真实 CPU/内存/磁盘指标的主机：资源使用率均 `< 80%` 时不再因运行环境提示误报黄色「告警」；使用率 `>= 90%`（如磁盘/内存告急）自动提升为红色「严重」并置顶显示真实资源水位（不再被“缺少 Python3”提示掩盖）；
  - 准确识别 SSH `unexpected message type 51` 等握手鉴权拒绝错误为「SSH 认证失败」，并区分「SSH 采集异常」（如带外管理口非标准 Shell）与网络层「SSH 不通」。

## [0.3.184] — 2026-12-13

### Fixed

- **修复「监控中心 → 机器资源」状态误报、重复机器与采集方式错误**：
  - 修复 `buildUnifiedMachineRows` 仅将 `status === "ok"` 视作健康导致全部 `status === "pass"` 机器被计入「异常 / 告警」的问题；
  - 前后端（`dedupeMonitorOverviewHostSnapshots` 与 `dedupeMachineSnapshots`）统一按基础机器 ID 去重历史 `<machine_id>:<skill>` 遗留快照，消除重复幽灵行；
  - 将「已停用」机器与在用机器解耦（默认展示在用机器，已停用机器沉底且不计入在用健康/告警统计）；
  - 准确区分 `TCP 端口探活` 与 `SSH 资源采集`，状态列按真实探活结果展示「正常 / 告警 / 严重 / TCP 连通（含开放端口与耗时）/ SSH 认证失败 / SSH 不通 / 网络不通 / 已停用」，不再把认证失败与停用主机笼统标为「离线」。

## [0.3.183] — 2026-12-13

### Fixed

- 修正 `monitor_schedule_yaml.go` 与单测文件的 `gofmt` 格式对齐以通过正式发布门禁并发布 `v0.3.183` CLI/Gateway 资产。

## [0.3.182] — 2026-12-13

### Added

- **声明式定时巡检计划 YAML（`MonitorSchedule`）与 CLI 导入导出**：
  - 新增 `doops monitor schedule apply --target <t> -f <file|dir|-> [--dry-run]` 与 `doops monitor schedule export --target <t> [--id <id>] [--skill <slug>] [--out <file>]`，采用 `apiVersion: doops.sh/v1alpha1` / `kind: MonitorSchedule` 多文档 YAML 声明，支持人类可读周期（`15m` / `1h` / `24h` / `1d`）、`cluster/instance` 目标简写、`inputs` 托管凭据引用、`--dry-run` 变更差异预览、幂等 `create`/`update`/`unchanged` 与写后回读校验；
  - Gateway `POST /v1/monitor/schedules` 对新建计划的自定义 `id` 增加严格格式校验（`400 invalid_schedule_id`）与重复 ID 冲突返回（`409 schedule_already_exists`），原生支持确定性 GitOps 计划标识。

## [0.3.181] — 2026-12-13

### Changed

- **AI 运维助手对话界面全面隐藏底层技术细节**：
  - 交互对话默认以简洁模式呈现（`evidence: "hidden"`），不再向用户展示内部「执行过程 / 运行命令次数 / 执行轨迹 / 推理过程」、底层框架名（`DoAgent`）及原始模型路径（如 `openai/ollama/...`）；
  - 屏蔽对话流中的内部进度播报（如「发现某 Skill，加载其说明」「Still waiting for the terminal result」等）与终端按钮后台命令计数；
  - 精简资产一键「AI 排查」自动生成的提问文案（移除 `target.json`、`gitCheckout`、内部资产编号等技术词），并在 Agent 交互输出提示词中禁止向最终用户泄露 Skill、`SKILL.md`、MCP 工具名与脚本路径等内部实现细节。

## [0.3.180] — 2026-12-13

### Security

- **接通插件脚本 `credential_ref`（`opaqueSecret`）运行时安全物化与自动销毁**：
  - `runAgentDrivenSkillInspection` 执行声明了 `type: credential_ref`（`credential_use: opaqueSecret`）的确定性脚本插件前，自动调用 `prepareSkillRuntimeOpaqueCredentials` 经内部私有通道在目标 Agent 上生成工作区外 `0600` 临时 JSON 文件并注入 `DOOPS_CRED_FILE_<KEY>` 路径变量，脚本退出后立即覆零销毁并将凭据物化记录标记为已清理；
  - 定时巡检（`RunDueMonitorSchedules`）按计划创建者身份（`ScheduleCreatedBy`）完成凭据授权校验与物化，权限缺失、用途不匹配、目标不匹配或吊销后一律失败关闭，不执行脚本；外部插件与设备巡检脚本不再保存或手写任何明文口令。

## [0.3.179] — 2026-12-13

### Added

- **网站资产支持自定义标签（`websites[].tags`）与标签筛选**：
  - `POST /v1/assets/systems` 与台账存储为网站入口新增 `tags` 字段（复用主机标签校验与去重规范，支持中文标签与 `key=value` 格式，无需新增数据库表结构）；
  - 「业务系统与网站」控制台列表展示站点标签徽标，支持顶部标签快捷筛选、下拉筛选、搜索命中以及在登记/编辑表单中维护网站标签；同时修复带部署关系的系统一键切换在用状态时透传只读 `verified_at` 的问题。

## [0.3.178] — 2026-12-13

### Added

- **「业务系统与网站」支持维护在用状态与 DNS 解析核对**：
  - 列表新增「在用状态（在用 / 已停用）」与「DNS 解析（正常 / CNAME 正常 / 解析漂移 / 悬空 CNAME / NXDOMAIN / 仅 IP）」两列；
  - 顶部筛选栏新增在用状态分段切换（全部 / 在用 / 已停用）与「DNS 异常/漂移」过滤，管理员可在列表与详情页一键切换网站在用/停用状态，并查看内外网 DNS 解析与 CNAME 明细。

## [0.3.177] — 2026-12-13

### Fixed

- **补全无 `python3` Linux 主机资源采集与 SSH 失败通断快照落盘**：
  - `inspect-host/scripts/inspect.sh` 在目标主机缺少 `python3` 时降级为 POSIX `sh` 模式，直接从 `/proc/stat`、`/proc/meminfo`、`/proc/loadavg`、`/proc/uptime`、`df -Pk /`、`ps` 采集真实 CPU/内存/磁盘/负载与 Top 3 进程（同时保留 `status=warning` 与 `runtime.python3` 降级提示）；
  - `buildRemoteMachineResourceSnapshots` 识别 `skill:inspect-host`（`category=inspection`）的失败/超时/认证失败/降级可达结果并落盘通断快照，同时提取真实 SSH 报错文本分类 `auth_failed` 与 `ssh_unreachable`，消除「列表仍有未探测或通用报错」问题。

### Added

- **外部插件资产台账结构化注入与受管 SSH 巡检对齐**：
  - `catalog_schemas[]` 在保持 `DOOPS_PLUGIN_*`（主字段逗号列表）兼容的同时，新增 `DOOPS_PLUGIN_*_JSON` 非密结构化数组注入（逐字段校验、按主字段排序、单变量上限 16 KiB），支持外部插件零硬编码消费完整地址/端口/角色等非密台账字段；
  - `scope_mode=ssh_machines` 受管 SSH 巡检路径补齐 `resolveSkillCatalogInputs` 注入，与目标 Agent 模式保持一致的 `DOOPS_PLUGIN_*` / `DOOPS_CATALOG_*` 上下文；
  - `plugin.yaml` 的 `schedule_template.scope_mode` 新增支持 `ssh_machines`；
  - 平台管理员通过 `POST /v1/skills`（`scope: "system"`）支持将已有 `custom` 插件原位晋升为系统插件（保留历史计数与目标绑定，非管理员仍返回 `403`）。

## [0.3.173] — 2026-12-13

### Fixed

- 将 `lib/tunnels.test.mjs` 登记到 `package.json` 的 `test:console` 入口，修复 `test_test_entrypoints_contract.py` 发布门禁校验。

## [0.3.172] — 2026-12-13

### Fixed

- **修复发布门禁中的 `host-security` 契约与回归测试**：
  - 补全 `host-security/SKILL.md` 的必填章节与指标清单，并在 `inspect.sh` 无 `python3` POSIX `sh` 降级路径显式返回 `sec.runtime` 降级提示（`warning`）；
  - 在 `backend/docs/CONFIGURATION.md` 补齐 `DOOPS_SEC_*_ROOT` / `DOOPS_SEC_ROOT_HOME` 测试路径覆盖变量文档；
  - 补全 `CredentialPanel` 单测的 `@/lib/assets` stub、「机器资产」列表 `formatMachineCreatedDate` 悬浮提示，以及下线旧 `doweb` MCP 后的 3 处 Go 测试断言。

## [0.3.171] — 2026-12-13

### Fixed

- **修复远程机器快照被中转 Agent 自检去重误删及未落盘问题**：
  - `dedupeMonitorOverviewHostSnapshots` 不再将经中转 Agent 采集的远程主机（`ssh_*` / `tcp_reachability_probe`）与中转 Agent 本地 `skill:inspect-host` 合并去重，彻底消除 15 分钟周期把全量 SSH/TCP 主机快照清零的问题；
  - `buildRemoteMachineResourceSnapshots` 统一落盘可达 Linux 的 CPU/内存/磁盘与主要进程、不可达/认证失败主机的通断原因、以及 Windows/网络设备/未绑凭据 Linux 主机的 TCP 探活端口与耗时快照，并将远程主机保鲜窗口设为 26 小时以适配按日巡检。

### Changed

- **「机器资产」列表直显资产类型、在用状态与连通性**：
  - 列表新增「资产类型（Linux / Windows / 网络设备 / Solaris / 未知 + 物理机/虚拟机 + 重点徽章）」「在用状态（在用 / 已停用）」「连通性（SSH 连通 / TCP 连通 / 认证失败 / 不通 / 未探测）」与「进程 / 开放端口」列；
  - 顶部筛选栏支持按在用状态、连通性、系统类型、形态、重点资产快速过滤，支持对非 SSH 主机一键「探活」，并将自定义标签折叠收口。

## [0.3.169] — 2026-12-13

### Fixed

- **修复 SSH 终端错误误报与机器详情页非 Linux / 停用机入口门禁**：
  - `lib/machine-ssh.ts` 将 `machine_login_not_found`（未绑定凭据）与网络连接超时（`timed out` / `context deadline exceeded` / `connection reset`）独立分类，不再把未绑凭据或网络不通误报为「SSH 认证失败」；
  - `components/machine-assets-panel.tsx` 详情页「SSH 终端 / 文件浏览」统一收口到 `canShowMachineSSHActions` 门禁（对 `os=windows` / `os=network-device` / `inactive` 及未绑凭据机器置灰并展示原因），列表默认将活跃且已实采机器排在停用机之前。

## [0.3.176] — 2026-12-13

### Fixed

- 补齐 `Dockerfile.web` `go-builder` 阶段的 `backend/dosqlir` 依赖拷贝，确保 `doops-gateway` 与 `tunnel-gateway` 随统一控制面镜像正常编译。

## [0.3.175] — 2026-12-13

### Changed

- **统一控制面一体镜像（`Dockerfile.web` 直接内置 `doops-gateway` 与 `tunnel-gateway`）**：
  - 在 `Dockerfile.web` 新增 `go-builder` 构建阶段，编译内嵌版本与 commit 的 `/usr/local/bin/doops-gateway` 及 `/usr/local/bin/tunnel-gateway` 打入 `doops.sh/web` 镜像，`build-web-image.sh` 启动冒烟自动校验版本一致性；
  - `deploy/doops-gateway` 可直接以不可变镜像启动 `/usr/local/bin/doops-gateway serve`，彻底告别 `start-gateway.js` 运行时外网下载二进制。

## [0.3.174] — 2026-12-13

### Added

- **收编 `backend/tunnel-gateway` 独立模块并开放上游平台（AgentCloud）集成接口**：
  - 将 `tunnel-gateway` 迁入 `backend/tunnel-gateway/` 作为独立 Go Module，并在 Agent 镜像（`backend/Dockerfile`）中默认编译内置 `/usr/local/bin/tunnel-agent`；
  - Gateway `/v1/tunnels/` 新增上游集成标准端点（`GET /v1/tunnels/activity`、`GET /v1/tunnels/{tunnelId}/status`、`POST /v1/tunnels/{tunnelId}/preview-grant`、`DELETE /v1/tunnels/{tunnelId}` 与自定义 `tunnelId` 模式的 `POST /v1/tunnels/agent-token`），统一由 DoOps 服务账号鉴权并屏蔽底层密钥。

## [0.3.170] — 2026-12-13

### Added

- **集成统一 `tunnel-gateway` 端口映射与内部站点在线访问能力**：
  - Gateway 新增独立 `tunnelGatewayBridge`（`/v1/tunnels/status`、`preview-grant`、`agent-token`、`edge-routes`），严格复用 `(user, cluster, instance)` 目标授权签发一次性 L7 Bootstrap 在线预览链接，零新增数据库表；
  - Agent 新增受管 `tunnel-agent` 后台进程看护（支持自动端口发现、loopback/allowlist 双安全模式与父进程令牌环境擦除）；
  - 控制台网站工作台新增「在线端口与内部站点直达」面板，支持自动列出监听端口、一键在线打开内部站点、指定端口直达与一键挂到 Nginx 域名。

## [0.3.168] — 2026-12-13

### Changed

- **下线重型 DoWeb MCP 封装层，升级为原生 `nginx-ops` 动态多站网关 Skill 与一键建站工作台**：
  - 新增原生 `skills/agent/nginx-ops/SKILL.md`，围绕统一 80/443 入口动态热插拔多站点共存（静态/SPA 原子软链、反向代理/WebSocket/SSE、后端端口自动避让、同域名子路径挂载、HTTPS 证书核验与 ACME 申请）、配置备份/`nginx -t`/平滑 reload/回源验收闭环及 502/504/413 排障链路；
  - 移除私有 `doweb.mjs` 脚本、`web_tool.go`、`doops_web` RPC 及 `mcp_doops_web` / `mcp_doops_web_read` 工具注册，彻底消除存量 Nginx 目标上的 `mcp_doops_web_read: mcp_tool_error`；
  - 升级 `doops web` CLI（新增 `--upstream`、`--https` 与 `--runtime auto|host|docker|k8s`）和控制台「动态建站与 Nginx 多站网关」工作台及 `inspect-app-web` 内建插件，统一由 `nginx-ops` Skill 驱动。

## [0.3.167] — 2026-12-13

### Added

- **「业务系统与网站」新增网站实时访问流量展示、丰富多维筛选与排序**：
  - 优先关联含站点流量数据的最新网站巡检结果，KPI 卡片展示今日全校总访问量（PV）、活跃站点数与本月累计，列表新增「今日流量 / 本月」列，详情弹窗展示今日 PV/UV、本周 PV 与本月 PV；
  - 筛选栏扩展为 5 维组合筛选（健康状态含「有流量且异常」「慢响应」「证书异常」「已关闭」、暴露面、流量活跃度、按站点数排序的归属部门）+ 5 种排序方式（异常优先 / 今日流量降序 / 耗时降序 / 证书剩余升序 / 名称），并屏蔽裸 `usr_*` 内部账号 ID 展示。

## [0.3.166] — 2026-12-13

### Changed

- **全面增强 `host-security` 网络安全巡检能力并下线旧分叉 `inspect-crypto-mining`**：
  - `host-security` 新增 **异常与隐匿进程**（反弹 Shell、`(deleted)` 内存驻留程序、伪装内核线程名、`/tmp`/`/dev/shm` 执行）、**持久化后门与特权账号**（非 `root` `UID=0`、`/etc/ld.so.preload` 劫持、恶意 `cron` 下载执行链、`authorized_keys` 强制命令）、**矿池/C2 异常外联**、**SSH 暴力破解审计**（尾部 4000 行有界统计）、**基线指纹 `baseline`** 与 **无 `python3` 时的 POSIX `sh` 降级模式**，支持 `PROFILE`（`quick`/`standard`）与进程/端口白名单降噪；
  - 移除重复旧分叉 `skills_builtin/inspect-crypto-mining`，同步更新 `lib/plugins/builtin-l2-manifests.json` 与全量 Go/前端单测。

## [0.3.165] — 2026-12-13

### Changed

- **重构「机器资产」主表为机器状态与核心资源主线并闭合单机巡检与 SSH 操作门禁**：
  - 主表移除刷屏的 `Agent / SSH 凭据`、`录入时间` 与 `主机巡检 / 采样时间` 列（全部收进详情页），聚焦展示机器真实 **状态**（正常 / 告警 / 异常 / 离线 / 待采集）、**CPU**、**内存**、**存储** 与 **主要进程**，筛选器由 `Agent 在线/离线` 改为按机器运行状态筛选；
  - 行内「巡检」按钮接入真实单机受管 SSH 巡检并刷新监控快照，不再对远端托管机器空跑宿主机诊断报「待核验宿主」；
  - 收紧列表行「SSH 终端 / 文件浏览」显隐门禁（`canShowMachineSSHActions`），仅对已绑定有效 SSH 凭据且非 Windows / 网络设备 / 停用的活跃 Linux 主机展示。

## [0.3.164] — 2026-12-13

### Added

- **凭据与机器双向关联**：在「凭据」列表中实时反向索引并展示每条受管凭据关联的机器数量与预览，点击「关联 N 台机器」可按名称/IP/用户名筛选查看完整机器明细（名称、IP、SSH 用户/端口、管理 Agent），并在吊销凭据确认弹窗中明确提示受影响机器范围。

## [0.3.163] — 2026-12-13

### Fixed

- **升级 `@agent-cloud/agent-ui` 至 `0.5.1` 修复 `agent_prompt_not_delivered` 误报**：补全 `createSimpleAgentRuntime` 发消息时的 `execution.causationCommandId` 与 `confirmedCommandIds`，消除发消息后输入框不清空及 15 秒送达超时红条。

## [0.3.162] — 2026-12-13

### Changed

- **精简「业务系统与网站」操作列**：移除跳转到空 DoWeb 发布表单的冗余「运维 / 站点运维」按钮，列表与详情统一聚焦站点可用性、证书状态、详情查看与一键「AI 排查」。

## [0.3.161] — 2026-12-13

### Changed

- **从信息中心管理员值守视角重构「业务态势」与清理「机器资源」中的 Agent 自检脏行**：
  - `lib/machine-resource-summary.ts` 将 `asset_kind=skill` / `collector_method=agent_skill` 及未登记为机器的 `agent_host` 移出「机器资源」，Agent 节点不再以「主机资源与安全基线巡检 Skill」身份混入机器列表。
  - `components/situational-dashboard-panel.tsx` 重构为实时值守驾驶舱：直接呈现全校网站可用率与异常/证书告警表、网络安全防线与专项设备实时指标（通用提取最新专项巡检 `metrics[]` 与 `summary`）、今日待处置故障清单（P0/P1/P2 具体指标与报错）、真实机器高水位排行（磁盘/内存/CPU Top）与定时值守任务状态。

## [0.3.160] — 2026-12-13

### Fixed

- **修复「业务态势」网站服务显示 0 站与中文暴露面环境标签识别**：`situational-dashboard-panel.tsx` 改为按 `scheme + domain + path` 拼接真实站点 URL 并过滤已关闭站点；`situational-dashboard-panel.tsx` 与 `business-assets-panel.tsx` 统一识别「对外公开访问」「外网部分IP访问」「公网」等中文暴露面标签。

## [0.3.159] — 2026-12-13

### Changed

- **全面优化 DoSql / DoWeb 工具层与 Linux / Docker / Nginx / 数据库 Skill**：
  - `dosql_tool.go` 业务/参数错误改走标准 MCP `isError: true` 结构化结果（不再返回裸 JSON-RPC `-32003`），透出缺失/未知字段明细并补全 MCP Schema 核心字段说明；`dosql_statements.go` 只读校验拦截 `EXPLAIN ANALYZE <DML>`；
  - `k8s_mcp_stdio.go` 新增 `classifyWebReadExpectedMiss`，在未安装 DoWeb 或查询非托管站点时返回结构化提示而非 `mcp_tool_error`；`web_tool.go` 对只读操作放宽 session workspace 目录依赖；
  - 升级 `doweb`（解除“禁止 Bash”限制，明确 DoWeb 托管 vs 存量 Nginx 原生排障分层）、`dosql`（补齐 MySQL/PG DBA 只读诊断速查）、`shell`（补内核 OOM/FD/连接跟踪速查）与 `docker-runtime`（补授权日常运维与 json-file 日志安全截断指南）四大 Skill。

## [0.3.158] — 2026-12-13

### Fixed

- **修正 `system_prompt.md` 工具名正则契约**：将提示词中的通配写法 `mcp_k8s_*` 调整为自然描述，消除 `TestAgentSystemPromptNamesOnlyOfferedTools` 误匹配，恢复 Release CI 全绿。

## [0.3.157] — 2026-12-13

### Fixed

- **补齐 Gateway 模块依赖与环境变量文档契约**：同步执行 `backend/gateway` `go mod tidy` 对齐 `mvdan.cc/sh/v3` 依赖，并在 `backend/docs/CONFIGURATION.md` 登记 `DOOPS_K8S_READONLY`、`DOOPS_K8S_MCP_BIN`、`DOOPS_K8S_MCP_CONFIG`，恢复 Release CI 全绿构建。

## [0.3.156] — 2026-12-13

### Changed

- **吸收开源标杆实现优化 DoOps K8s 工具层**：
  - **参考 Google `gke-labs/kubectl-ai`**：引入标准 POSIX Shell AST 解析器 `mvdan.cc/sh/v3/syntax`（`v3.11.0`，兼容 Go 1.24/1.25）升级 `dispatcher/k8s_guard.go`，精准识别 `$(...)` 命令替换、子 shell `(...)` 及 `command`/`env`/`sudo` 包装壳中的凭据导出命令。
  - **参考 CNCF `HolmesGPT`**：新增 `/app/skills/k8s/scripts/pod-logs` 智能日志读取脚本，支持 `--grep` 上下文过滤、连续重复日志折叠（`[... repeated N times]`）以及当前容器日志为空时自动回溯 `--previous`。
  - **参考 Red Hat `containers/kubernetes-mcp-server`**：为 `k8s_mcp_stdio.go` 的 K8s JSON 响应增加 `stripK8SJSONNoise`，自动剥离 `metadata.managedFields` 与 `kubectl.kubernetes.io/last-applied-configuration` 以大幅降低上下文噪声与截断风险。

## [0.3.155] — 2026-12-13

### Changed

- **收口 K8s 护栏与提示词，确保日常运维默认开放不被阻塞**：
  - 移除 `doagent_prompt.go` 对普通交互式 `ask` 自动加只读锁（`.doops_readonly_turn`）的限制，恢复已授权目标用户在 AI 助手中执行 `kubectl rollout restart` / `scale` / `delete pod` / `exec` 等日常运维操作的能力；`DOOPS_K8S_READONLY=1` 仅作显式只读自动化任务按需启用。
  - `k8s_guard.go` 放行正常的 `kubectl get secrets`、`kubectl describe secret/<name>`、`kubectl get sa` 与 `helm get values`，仅拦截原始 Secret 数据导出（`kubectl get secret -o yaml/json/jsonpath`）、`kubectl config view --raw` 与 `kubectl create token`；`kubernetes-mcp-server.toml` 同步放开 `ServiceAccount` 排障只读，仅拒绝 `Secret` 与 `TokenRequest`。
  - 彻底清理 `skills/agent/system_prompt.md` 与 `skills/agent/k8s/SKILL.md` 中残留的“ask 里只读不改 / 禁止用 Bash 跑 kubectl”矛盾指令，统一引导为“纯排查只读不改、用户明确要求运维操作时直接执行并回传证据、Helm 正式发布走 `mcp_doops_helm`”。

## [0.3.154] — 2026-12-13

### Fixed

- **修复 MongoDB 后端机器台账删除与非管理员更新查询错误集合**：`gateway_mongo_machine_inventory_store.go` 将机器删除与权限校验改为查询 `assets` 集合（`kind: inventory_machine` / `inventory_machine_credential` / `inventory_node_link` / `machine_diagnostic_binding`），解决 `doops machines delete` 在 MongoDB 模式下回读校验失败的问题；同步修正 `deploy-gateway.sh` 支持 `DOOPS_GATEWAY_STORE=mongodb` 预检。

## [0.3.153] — 2026-12-13

### Added

- **K8s 只读工具层全面开源化与安全护栏重构**：
  - **集成开源 Red Hat `containers/kubernetes-mcp-server v0.2.0`（Apache-2.0）**：在 `backend/Dockerfile` 固定版本与双架构 SHA-256 校验打包至 `/usr/local/bin/kubernetes-mcp-server`，配套只读不可变配置 `/app/config/kubernetes-mcp-server.toml`（`read_only = true`、`disable_destructive = true`、拒绝 `Secret`/`ServiceAccount`/`TokenRequest`/`CertificateSigningRequest`），并自动挂载至 `doagent` 暴露 `mcp_k8s_*` 原生 `client-go` 结构化只读工具（`pods_list`/`pods_get`/`pods_log`/`pods_top`/`nodes_top`/`events_list`/`resources_list`/`resources_get`/`helm_list`）。
  - **确定性 `dispatcher` argv 级 K8s/Helm 护栏**：新增 `backend/agent/internal/dispatcher/k8s_guard.go`，全时段拦截 `Secret`/`ServiceAccount`/Token/`helm get values|manifest` 明文读取，并在非 `--apply` 只读会话自动启用 `.doops_readonly_turn` 严格动词白名单；新增 1 步只读聚合脚本 `/app/skills/k8s/scripts/cluster-overview`（节点/GPU/占卡 Pod/异常 Pod/Helm release 紧凑 JSON），同时保留 `mcp_doops_helm` 权威变更存证与 `mcp_doops_k8s_read` 旧版兼容。

## [0.3.152] — 2026-12-13

### Fixed

- **同步内置 L2 插件目录清单与计数测试**：重新生成 `lib/plugins/builtin-l2-manifests.json` 并更新 Go 与前端插件计数用例以对齐 `inspect-backup-health` 内置技能，修复 Release CI 门禁。

## [0.3.151] — 2026-12-13

### Fixed

- **彻底整改 AI 助手 `doagent_tool_failed` 误报与 `mcp_doops_k8s_read` 错误分类**：
  - `k8s_mcp_stdio.go` 区分只读 K8s/Helm 正常业务边界（`NotFound`、无资源、未安装 CRD / `metrics-server`、容器启动中暂无日志、只读 RBAC 限制）与系统故障，前者返回结构化 `isError: false`（`found: false` + 脱敏原因），不再触发无意义的 `mcp_tool_error`。
  - `doagent_ask_failure.go` 在交互式 `ask` 对话中，只要本轮存在成功工具调用且轮次正常结束，探索性工具错误仅留轨迹与审计、不再失败整轮；真正全失败时按 `(×N)` 去重聚合（`--apply`、超时、取消、策略拦截严格保持失败）。
  - `doops-acp-transport.ts` 在交互式对话已收正文且 `turn_finished` 到达时不再因 `doagent_tool_failed` 弹出「消息发送失败」或阻塞排队任务；`mode: "history"` 读取失败时安全降级为空历史，不阻断会话打开。
- **修复「历史会话」新旧 Agent 契约断裂与裸协议码展示**：`fetchAgentSessions` 捕获 `callTool` 抛出的 `RpcError` 以恢复旧版 Agent 审计回退，并同时对齐后端真实返回的 `history_schema: "doops.sh/agent-history/v1"`；`agentErrorMessage()` 统一将裸协议码转为可读中文并去重计数，保留 `execution_outcome_unknown` 与取消分类不偏移。

## [0.3.150] — 2026-12-13

### Fixed

- **代码格式收口**：对 `backend/agent` 执行 `gofmt` 格式化，满足 Release CI 门禁。

## [0.3.149] — 2026-12-13

### Fixed

- **修正测试合成域名与按钮文案契约**：将测试样例中的内部域名替换为合成域名并保留「前往机器资源」钻取入口，确保全量 CI 与 Release 资产构建通过。

## [0.3.148] — 2026-12-13

### Fixed

- **修复 `inspect-backup-health` shellcheck SC2016 告警**：为单引号 Markdown 模板添加 `shellcheck disable=SC2016`，恢复 GitHub Release 流水线构建。

## [0.3.147] — 2026-12-13

### Changed

- **业务态势页面基于真实资产与巡检数据重构**：移除首屏纯装饰 3D 态势球与 0 链路空分层图（拓扑专归二级 Tab），改以全量机器台账、重点资产（`重点资产` / `tier=core`）、网站可用性与暴露面、未闭环风险清单与覆盖缺口呈现真实业务态势，消除状态计数自相矛盾与未拨测站点假绿问题。
- **业务系统与网站列表页表格化重构**：将 114 行手风琴折叠列表替换为高密度 `<Table>` 与 4 张核心汇总卡（总站点、探活状态、访问暴露面、TLS 证书预警），支持按异常/外网/内网/待探活及归属部门筛选，列表直显 HTTP 状态、响应耗时、证书剩余天数，点击「详情」在弹窗中查看完整配置、部署与编辑删除。

### Added

- **非 SSH 主机（Windows / 网络设备 / Solaris）IP 端口连通性探测**：`monitor_ssh_machines` 在执行 `inspect-host` 时，针对非 Linux SSH 主机自动走中转 Agent 零凭据 TCP/IP 端口探测（`3389`/`445`/`5985`/`80`/`443`/`3306`/`1433`/`1521` 等），结果按标准 `EvidenceEnvelope` 落库 `monitor_run_items` 与 `monitor_metric_snapshots`，使 Windows 与网络设备原生进入控制台监控列表。

## [0.3.146] — 2026-12-12

### Added

- **告警治理（维护静默窗口 / 告警认领 / 恢复通知）**：Gateway 新增独立控制器 `GET/POST /v1/monitor/alert-governance`（原子 JSON 持久化，零新增表）与外发 Webhook 静默抑制器（仅抑制异常事件，永不抑制 `monitor.alert.resolved` 恢复通知），并在定时巡检恢复为 `success` 时自动派发恢复事件；控制台首页「待处理异常」支持一键认领/取消认领、维护静默窗口配置与生效静默横幅。
- **排障一键复盘沉淀知识库 & 资产影响面分析**：AI 助手新增「沉淀复盘」弹窗，自动将当前对话脱敏提炼为 `postmortems/YYYY-MM-DD-<slug>.md` 并经 `TOOLS.kb` 写入目标知识库；机器资源详情抽屉新增「业务影响面」摘要，直接反查受影响的业务系统、网站与数据库。
- **虚机应用发布 Skill（`vm-deploy`）与备份健康巡检 Skill（`inspect-backup-health`）**：新增与 K8s Helm 完全解耦的虚机/物理机应用发布与自动回滚 Skill（覆盖 Jar+systemd、Docker Compose、静态站点目录）；新增内置备份健康与 RPO 新鲜度巡检 Skill，只读核查备份目录时效、文件非空、压缩归档头完整性及可选 Velero 集群备份状态。

## [0.3.139] — 2026-12-12

### Fixed

- **后端守卫契约与站点巡检排序收口**：登记 `machine_inventory.go` 两处 `RowsAffected()` 至 `affected_rows_manifest.json`、在 `gateway_runtime_seed_test.go` 登记 `inventory_business_systems` 迁移表，并在 `plugin_catalog_inputs.go` 对目标关联网站 URL 排序确保巡检输入注入顺序确定。
- **控制台交互与样式收口**：同步收口数据库差异对比、代理路由与技能注册面板的展示与交互细节。

## [0.3.138] — 2026-12-12

### Added

- **DoOps 控制面资产与监控维护全链路（CLI + 操作员 Skill + Gateway 控制面 AI Plan/Execute + 巡检页「AI 处置」）**：
  - CLI 新增 `doops asset`（`system list/get/create/delete/website-add/website-remove` 与 `catalog list/create/update/delete`）、`doops monitor`（`overview`、`runs list/get/trigger --wait`、`schedule list/toggle/delete`、`rule list/set/delete`）及 `doops machines` 写子命令（`get/update/delete/bind-credential/unbind-credential`），全部支持 `--dry-run`、乐观锁 `expected_revision`（更新网站时自动省略 `deployments` 保留服务端 `verified_at`）与写后回读验证，并同步沉淀 [ASSET_MAINTENANCE_GUIDE.md](backend/docs/ASSET_MAINTENANCE_GUIDE.md) 与操作员 [SKILL.md](skills/doops/SKILL.md) 契约。
  - Gateway 新增独立控制面 AI 控制器 `POST /v1/control-plane/ai/plan`（只读反查 + 复用模型代理 + 确定性校验/兜底）与 `POST /v1/control-plane/ai/execute`（白名单确定性执行 + fail-closed 审计 + 回读验证，零新增表、零膨胀 `*GatewayHub`、零向目标机下发控制面 Token）；控制台巡检报告异常行新增「AI 处置」入口与 `<ControlPlanePlanCard>` 确认卡，支持删完异常网站后一键复检。
- **「AI 助手」建议命令栏支持收起与关闭**：`AgentExecBar`（`助手建议的命令 · <cluster>/<instance>`）新增顶栏「收起 / 展开」与「关闭」操作，并显示命令条数与固定顶栏滚动；收起后折叠为单行摘要栏，关闭仅隐藏当前这轮回复的建议命令，在切换目标或助手产生新一轮含命令的回复时自动重新展示。

## [0.3.137] — 2026-12-12

### Changed

- **「业务系统」与「网站」前后端彻底收敛**：
  - **单一数据源模型**：`inventory_business_systems` 一等字段 `websites[]`（`websites_json`）吸收网站入口，`GET/POST /v1/assets/systems` 支持 `websites` 校验/返回与管理员 `action=delete`（带 `expected_revision`），`GET /v1/assets/dashboard` 返回 `websites` 计数，巡检输入（`website_urls` / `website_domains`）、`target.json` 清单投影（`site/<id>`）与 `@网站` AI 提及统一从在役业务系统的 `websites[]` 派生。
  - **幂等启动迁移与旧目录退役**：网关启动阶段新增 `migrate-catalog-websites` 幂等迁移（SQL + MongoDB），将存量 `inventory_resource_catalog(kind='website')` 自动合并至匹配或新建的业务系统并清理旧目录行；`/v1/assets/catalog?kind=website` 直接退役并返回 `400 catalog_website_retired`。
  - **权限与前端工作台收敛**：移除侧栏独立「网站」入口与页面，`?view=catalog&kind=website` 书签自动归并至「业务系统与网站」（`?view=assets&area=systems`）；平台管理员可统一在弹窗表单维护系统、网站入口（含绑定 Agent 与数据库目录候选补全）与部署依赖或删除系统，普通用户按授权目标只读查看名下系统与网站并可直接发起「站点运维」（自动带入域名进入 DoWeb）、「AI 排查」「K8s」与「终端」。
- **整合「应用看板 / 能力配置 / 插件与能力」为统一「插件中心」**：
  - 移除侧栏「扩展中心 / 应用看板 / 插件配置」分栏与「平台管理 → 插件与能力」重复页签，侧栏在「扩展与交付」组下统一保留唯一 Core Shell 入口 **「插件中心」**（`?view=extensions`，删除 `app-center` 与冗余 `ExtensionsHub` 包装组件），页内以 **「应用看板 / 场景装配 / 技能包 (Skills) / MCP 工具服务」** 4 页签收口消费与治理；历史 `?view=extensions&area=apps`、`?view=assets&area=apps|plugins|skills|mcp`、`?view=skills`、`?view=mcp` 书签全部平滑归一化。

### Fixed

- **修复 AI 助手「排队中」追加任务无法自动执行且点击箭头按钮无效的问题，并收敛会话终态状态机**：新增 `resolveSettledSessionStatus` 统一管理回合终态——多轮对话（`sendPrompt`）在正常结束、主动停止或可恢复失败（非 `uncertain`）后统一回到 `SessionStatus.IDLE`（仅远端结果未确认时 fail-closed 保留 `FAILED`），一次性发布扩展（`doops.operations:apply`）保留 `COMPLETED`/`FAILED`；同时 `agentTurnRunning` 对齐 `waiting` 状态，使 `@agent-cloud/agent-ui` 的任务队列自动派发与「立即发送」箭头按钮全部正常工作。

## [0.3.136] — 2026-12-12

### Changed

- **重组「平台管理」信息架构并补齐缺失能力**：
  - **内嵌控制台主壳体 + 4 域分组导航**：点击侧栏「平台管理」（`?view=admin`）不再整页跳离控制台主框架（`/console/admin` 仍作为独立书签兼容）；内部按「Agent 与节点（Agent 实例 / Agent 资产范围 / 首次接入 / 版本升级）」「成员与访问（用户 / 权限 / 令牌）」「策略与能力（模型策略 / 插件与能力 / 敏感词 / 文件下发）」「集成与合规（代理路由 / 出站 Webhook / 全局审计）」4 组收口，并将侧栏「首次接入」「升级 Agent」收归平台管理。
  - **补齐核心管理能力**：后端新增受审计的 `PATCH /v1/admin/users` 支持对已有用户授予/撤销平台管理员角色（保留防降级本人与防降级最后一位活跃管理员保护）；令牌签发新增有效期选择（`24h` / `7 天` / `30 天` / `90 天` / 永不过期）与关键词检索；新增「模型策略」独立面板收口平台公共模型选择与各 Agent 继承开关；权限页新增按用户/集群筛选并与用户页授权数联动；实例页新增形态展示、搜索与跨页跳转。
  - **清理半成品与解绑限制**：移除原「配置中心」中无法发布的失效大模型模板入口，明确为「文件下发」；解绑「审计记录」对已选中 Agent 的强依赖，平台管理员在无目标或未接 Agent 时也可直接查询全局审计日志。
- **重写「机器资源」与「Agent 连接与用量」的信息架构边界**：
  - **「机器资源」聚焦纯机器维度并与机器资产台账整合**：主视图改为「机器资源监控 + 机器资产台账」双标签页；「机器资源监控」通过 `buildUnifiedMachineRows` 将台账中每一台机器与实时资源快照（Agent 本机直采 + 受管 SSH 采集）一对一合并到同一张明细表，提供「全部机器 / 已采集 / 异常告警 / 待采集」筛选、高负载机器 Top 4、行内「SSH 采样」与批量「SSH 采集待采机器」以及直达对应机器台账的入口，不再混入非机器对象或 Agent 宿主机 tab。
  - **Agent 维度监控归入「Agent 连接与用量 · 隧道与控制面」**：在 `AssetPlatformPanel` 新增「单 Agent 监控与告警」标签页承载 `<AgentMonitor>`（含目标 Agent 切换、时序曲线、阈值告警规则及告警跳转聚焦），并在 Agent 节点列表行操作中直接切到该 Agent 的时序与告警视图。
- **受管 SSH 采样自动补全机器台账硬件规格**（SQL + MongoDB 双后端）：通过受管 SSH 巡检采集到 `cpu_total_cores` / `memory_total_bytes` / `disk_total_bytes` 后，自动向 `inventory_machines`（MongoDB `assets` 集合）回填尚未填写的 `cpu_count`、`memory_gib`、`disk_gib`，永不覆盖人工已维护的规格、名称或标签。

### Fixed

- **全站二级 / 三级子页面深度治理与质量修复**：
  - 修复 `SkillPluginHost` 在 `manifest` 缺失分支后的 React Hooks 顺序违例、移除「出站 Webhook」查看只读投递记录时的多余确认弹窗并修正编辑态开关文案、修复「拓扑图」点击节点/切换方向清空画布重拉接口的问题、联动「业务态势」报告周期与数据查询、补齐「集群资产」编辑/移除/关联来源的管理员守卫、修复「交付中心」K8s 回退判断与嵌入式审计缺失刷新按钮、补齐巡检详情无匹配项空态与知识库删除工具报错回显。
  - 将「技能包（编辑 / 试跑验证）」「MCP 工具服务」「代理路由」的页顶内联编辑表单统一升级为居中 `<Modal>` 弹窗，解决长列表下方点击编辑无感知的问题；「数据库差异检查」联动已登记数据库目录与目标已绑定凭据，提供库名与凭据名智能下拉候选。
  - 退役「机器资产」顶栏旧版「快捷主机采样」按钮并将详情页旧宿主诊断折叠为高级项；隐藏半成品「凭据组」入口并将「凭据」页公共模型改为只读徽标（写操作统一归口「平台管理 → 模型策略」）；精简「业务态势」页内重复异常块与 `L1–L4` 层级前缀、移除「技能包」卡片「全量巡检」按钮、仅在「镜像 → 项目与镜像」展示顶部 KPI 卡片。
  - 清理镜像仓库与数据库对比表单中的历史示例占位符及「文件下发」残留模型分支与未捕获异常。
  - 统一清理「插件配置 / MCP / 技能包 / AI 助手 / 文件工作区 / 审计 / 监控 / 敏感词 / 终端」中的工程黑话（`L1/L2`、`slug`、`modelProvider`、`file_write`、`stdout`、`M5 基线`、`零 Token` 等）、冗余重复提示与终端分栏硬编码暗色透明类以适配浅色模式。
- **修复管理端授权查询客户端参数不匹配**：`lib/admin.ts` 的 `listGrants(session, userId)` 由旧参数 `?user=` 修正为 Gateway 要求的 `?user_id=`。
- **首页「待处理异常」直接展示具体异常内容**：对失败/严重定时巡检批次按需加载运行明细，通过 `summarizeRunAnomalies` 按严重度提取前 3 条具体异常（目标节点、具体出问题的网站/Pod/检查项及实测原因）直接内联展示在「待处理异常」对应行下方，不再只显示“巡检发现 N 项严重异常”的抽象计数。

## [0.3.135] — 2026-12-11

### Added

- **内置巡检 Skill 的 `SKILL.md` 统一为「可稳定执行、可稳定产出」的编写契约**：新增 [SKILL_FIRST_INSPECTION_SPEC.md](backend/docs/design/SKILL_FIRST_INSPECTION_SPEC.md) §6，规定固定章节（目的与边界 / 执行方式与输入 / 检查项 / 指标 / 输出契约 / 失败与降级 / 页面呈现 / AI 分析规则）、阈值必须带运算符与单位、`check.id` 与 `metric.key` 稳定不可含序号；14 个内置 Skill 及 `dodns` / `doemail` 插件的 `SKILL.md` 全部按脚本与 `plugin.yaml` 的真实 id、key、阈值对齐，并新增守卫测试 `TestBuiltinSkillMarkdownDocumentsContract`（脚本输出的每个静态 `check.id`、`plugin.yaml` 声明的每个指标 key 必须出现在 `SKILL.md`，改坏即失败）。
- **补齐巡检页面维度**：`inspect-app-web` 新增 `endpoints_total` / `endpoints_unhealthy` / `http_latency_max_ms` / `cert_min_days_left` 指标与 KPI、趋势（此前整页只有 1 个 KPI）；`inspect-crypto-mining` 补齐图表、趋势、完整报告与定时模板；`image-registry-discovery` 与 `machine-workload-discovery` 补齐历史趋势。
- **机器资产删除能力（`POST /v1/assets/machines` `action=delete`）**：后端 SQLite/MySQL 与 MongoDB 存储同步支持平台管理员受审计删除机器资产（级联清理标签、受管 SSH 凭据绑定与节点关联），前端机器详情页新增带二次确认的「删除机器」入口；同步修复 `doops machines` CLI 在未按 `--tag` 筛选时因存量机器 `tags` 为空触发的误报。
- **业务系统与网站入口双向联动**：`website` 资源目录新增可选 `system_id`（所属业务系统）字段（零新增表/列），网站台账支持直接关联所属业务系统，业务系统详情页聚合展示名下「关联网站入口」，Agent 意图派发在命中业务系统时同步自动展开其关联网站与推荐巡检能力包。

### Fixed

- **修复巡检页面 KPI 色阶与检查项判定不一致，以及 check id 随站点序号漂移**：`inspect-host` 的 CPU / 内存 / 磁盘 KPI 阈值与脚本判定不同（页面 80/95、85/95、80/92，脚本 80/90、80/90、85/95）、`inspect-container-runtime` 内存阈值（页面 85/95，脚本 80/92）已对齐脚本，并去掉脚本从不判 `critical` 的 `inspect-package-vuln` / `host-security` / `inspect-proxy-evasion` / `image-registry-discovery` 的严重阈值；`gpu-governance` 的「高算力低显存」文案与实际常量 `85%` 及 `inspect-host` 统一；`inspect-app-web` 与 `attack-surface-scan` 的站点检查项 id 由 `app.http.<序号>` / `surface.site.<序号>` 改为按站点地址派生（站点增删不再让跨次 Diff 误报「新增 / 已恢复」），`inspect-app-web` 未登记站点时新增 `app.scope` 说明「0 个站点（未探活）」而不再静默；`inspect-crypto-mining` 的依赖缺失检查 id 由误用的 `sec.python3` 改为 `crypto.python3`；`inspect-k8s-cluster` 在 Kubernetes API 不可达时按规范改判 `critical`，并不再把 `k8s_nodes_total=0` 写入趋势。
- **修复运维分析中 `Read: path_denied` 一票否决整轮对话的过度限制**：在 `doagent_ask_failure.go` 中，普通只读 `ask` 会话里 `Read`/`glob`/`grep` 触发 `path_denied` 或 `not_found` 后若同轮后续通过 `Bash`、`Read` 或只读 MCP 成功取证，视为模型已自愈而不再把整轮判死（未恢复时仍按失败上报并保留完整审计）；同步在 `skills/agent/system_prompt.md` 明确 `Read` 仅限工作区相对路径、宿主机系统路径使用只读 `Bash`，并在前端将 `doagent_tool_failed` 语义化展示而非误报为「消息发送失败」。
- **放宽目标授权用户编辑机器与查看受管 SSH 凭据元数据权限**：后端允许对机器绑定目标 `(cluster, instance)` 持有授权的普通用户编辑该机器属性（禁止越权改绑至未授权目标），前端机器详情页同步向目标授权用户开放「编辑机器」与「机器受管 SSH 凭据」元数据区（名称、状态、端口、覆盖用户与 SSH 终端/文件浏览，严守密码/私钥永不回显明文红线）。
- **修复多目标巡检报告页「能看到严重/告警计数却看不到具体问题」的交互缺陷**：在执行报告详情（`components/monitor-run-detail.tsx`）顶部新增「异常问题速览」卡片，直接汇总全批次全部严重/失败、告警与离线检查项（展示目标节点、具体检查项、实测值/阈值、原因与「定位产物」一键跳转）；当整批执行存在异常而当前选中目标本身正常时，自动展开「全部目标」并按严重度置顶排序（严重/失败 → 告警 → 离线 → 正常），同时将顶部 KPI 统计卡升级为可点击筛选器并新增「仅看异常目标」一键过滤。

### Changed

- **重构「审计记录」展示与呈现方式（`components/audit-panel.tsx`）**：由原先每条占满半屏的平铺大卡片改为高密度紧凑审计表格（单屏可扫 15+ 条核心事件：时间/ID、状态、动作、操作摘要与行内错误、执行主体/IP、目标/会话、耗时），点击任意行滑出右侧「审计取证详情」抽屉查看完整元数据（令牌、流量、客户端 UA、关联操作链一键追踪、完整命令摘要、错误与尾日志，并支持一键复制取证 JSON）；筛选区收敛为单行常用筛选项 + 关键词即时过滤 + 默认收起的「高级筛选」（用户名、来源 IP、令牌 ID、起止时间、升级轮询），并补充本页成功/异常计数条（「仅看异常」一键过滤）与 CSV 导出。
- **重构「向 Agent 派发任务」为 Agent 模式意图驱动体验**：移除「AI 助手」输入框工具栏里与顶栏重复的「派任务」按钮；弹窗从“先填 3 步表单再派发”改为“首屏输入自然语言意图 + 快捷场景与环境筛选 → 自动生成 Agent 执行计划确认卡（自动圈选命中资产与业务系统关联资源、按元数据动态推荐 Skill、展示 Agent 运行模式与兼容提示）”，默认收起资源/目标手工微调区，移除原生 Shell 命令框与易误导的多目标截断切换；单目标默认直达 AI 助手流式执行，多目标与无本地 Agent 机器自动分别路由至并发任务与受管 SSH 巡检（`ssh_machines`），并支持平台管理员一键沉淀为定时巡检计划；同步修复全局 Skill 误将当前目标拉入跨目标派发的归属缺陷。

## [0.3.134] — 2026-12-11

### Fixed

- **`doops write --file` 按原始字节写入工作区**：二进制内容经 JSON 字符串时会被替换成 UTF-8，块大小因此变大。非法 UTF-8 改为 base64 传输，NUL 与原文本文本仍按原字节写回。

## [0.3.133] — 2026-12-11

### Fixed

- **能力包趋势图不再把失败样本画成连续健康曲线**：巡检趋势把真实采样状态传给折线，非成功样本会断开线段。
- **数据库对比在连接中断时显示统一的网络错误**：对比请求改走控制台共享请求，不再把浏览器的 `Failed to fetch` 直接显示出来。
- **MongoDB 诊断绑定与监控告警的唯一约束与 MySQL 对齐**：同一主机指纹或同一资产只能有一条诊断绑定；同一监控序列同时只能有一条未关闭告警。
- **COS 推送在工作区未同步或未更新时改为失败**：命令不再在工作区未写入时打印成功并返回提交。

### Changed

- **收紧控制台重复说明**：登录、首页、审计、交付和接入说明去掉复述菜单的句子，并改用主机用量、在线状态、发布应用等可见名称。没有目标时首页只保留空状态里的一个接入入口。

## [0.3.130] — 2026-12-11

### Fixed

- **修复 `store mongo-migrate` 在凭据运行时灌入阶段因 `credential_name_unique` 误报 E11000 的问题**：MongoDB `credentials` 集合的唯一索引改为与 MySQL `UNIQUE(scope, owner_id, name)` 一致，凭据 `name` 不再要求全局唯一，因此不同所有者（含已吊销与生效中的个人凭据）可以共用同一个凭据名；同名解析仍按 `credential_reference_ambiguous` 要求调用方改用凭据 ID。`credential_bundles` 的唯一索引同步改为 `(owner_id, name)`。网关启动时若发现同名索引的键与当前定义冲突，会删除后按新定义重建。其余集合的唯一索引对照 MySQL 约束核对后未再收紧。

## [0.3.129] — 2026-12-11

### Fixed

- **修复 MongoDB 迁移代码的 `gofmt` 格式问题并从 `v0.3.128` 重新切出发布版本**：对齐 `backend/agent/internal/server/gateway_mongo_migration.go` 与 `backend/agent/internal/server/gateway_mongo_migration_retired_test.go` 的 Go 代码格式，以通过 CI `Check gofmt` 与 Release 流水线门禁。

## [0.3.128] — 2026-12-11

### Fixed

- **修复升级后的 MySQL 库执行 `doops-gateway store mongo-migrate` 时在历史退役表上 fail-closed 报错的问题**：将 `v0.3.x` 巡检存储统一后退役的 5 张空表（`inspection_items`、`inspection_plans`、`inspection_receipts`、`inspection_runs`、`inspection_scope`）纳入空退役表白名单（非空仍 fail-closed 拒绝），并将仍可能存留历史升级流水行（非零行）的退役台账表 `upgrade_operations` 显式归档为 `audit_events` 集合中的 `source_row` 文档并纳入行数与 SHA-256 一致性校验，同时保持未知未映射表及非空退役特征表的 fail-closed 拦截。

## [0.3.127] — 2026-12-10

### Added

- **支持内网独立 Docker Agent 通过 `doops upgrade` 经独立兄弟容器控制器完成受审计自升级与自动回滚（`--mode auto|docker`）**：修复此前独立 Docker Agent 在校内/企业内网 NAT 后缺少外部入站 SSH 时无法升级的缺陷；Agent 自动识别 Docker 运行态（含 `/.dockerenv`、`/var/run/docker.sock`、只读 `/host/var/run/docker.sock` 与 `hostPID` `/proc/1/root`），经宿主 Docker Engine API 启动独立短生命周期兄弟容器（纯 Python 3 标准库通信，无特权模式、不泄露任何环境变量或令牌），完成候选镜像拉取与无网 `-version` commit 预检、原容器重命名备份、保留挂载/网络/环境变量（自动清理旧短 ID `Hostname`）替换、两轮连续存活与 `/health/ready` 隧道就绪校验、持久化 `0600` `schemaVersion=1` 回执与 `verified.json` 修订记录、失败自动回滚以及 `--rollback` 显式回退（优先重启备份容器、缺失时按钉住历史镜像重建）；对 Compose 容器、`AutoRemove` 容器、`/app` 挂载覆盖及缺少宿主 Docker 访问的隔离容器保持 fail-closed，并补齐 Gateway 升级审计 `mode`/`container` 字段与 CLI `--rollback --container` 参数透传。
- **K8s 巡检按命名空间采集且不再限制 Pod 数量**：`inspect-k8s-cluster` 新增声明输入 `NAMESPACE`（DNS-1123 校验；控制台单目标监控面板既有的命名空间作用域直接复用并传入该输入），提供时执行 `kubectl top pods -n <ns>` 并完整输出该命名空间内全部 Pod（每个 Pod 的 CPU/内存两条序列点），未提供时输出全集群（RBAC 受限时为自身命名空间）全部 Pod；节点用量曲线在命名空间模式下也始终输出。集群级汇总与节点用量保持不变，`plugin.yaml` 输入类型同时新增结构化 `namespace`（仍严禁自由文本 `text`）。
- **巡检结果完整保存，不再有 top-N 与字节截断**：`inspect-k8s-cluster`、`inspect-host`、`inspect-container-runtime`、`inspect-app-web` 移除检查项/指标/明细/进程/网卡/磁盘/序列点的条数与字符截断（如 Pod 前 100、检查项前 20、detail 600 字符、并发探针前 12 个 URL）；引擎移除单项 200 条指标/序列点上限与 256 KiB 产物上限，超大产物在磁盘按序分片、在 MongoDB 写入分片文档并在读取时完整拼回，`artifact_truncated` 对新记录恒为 0。
- **其余内置巡检 Skill 与插件巡检同样不再裁剪**：`gpu-governance`、`attack-surface-scan`、`host-security`、`inspect-crypto-mining`、`inspect-package-vuln`、`inspect-proxy-evasion`、`machine-workload-discovery` 移除载荷体积上限、列表 top-N、证据文本截断与目录/结果数量上限；`attack-surface-scan` 不再丢弃第 12 个之后的已登记站点（低速只读请求预算保留并记入覆盖缺口），`dodns` / `doemail` 插件的巡检脚本同步去上限。巡检运行证据与资源快照详情完整保存，不再在 32 KiB 处替换为 `{truncated, preview}`；MySQL 对应列扩为 `MEDIUMTEXT` 并在启动时幂等补宽存量库。
- **巡检读路径不再静默截断聚合数据**：资源概览趋势对时间窗口内的全部快照计算（移除 SQLite 与 MongoDB 的 `LIMIT 10000`），单资产资源历史返回窗口内全部快照（移除 `LIMIT 1000`，此前会丢掉最新点）；资产监控单序列窗口超过 25000 点时改为分页返回（`has_more` / `next_after_ms`），控制台自动逐页合并取全，不再以 `422` 拒绝。趋势折线图按时间桶保留每桶最小/最大值（最多 720 桶/序列，短时尖峰一定可见），并显示原始采样点数与完整 JSON 入口。导出的正式巡检报告资源明细不再只渲染前 60 行，完整包含全部资产行。
- **补齐内置巡检 Skill 的磁盘 IO 速率、内核与 Nginx 曲线**：`inspect-host` 以通用 `series[]` 输出每块物理盘的 IOPS、吞吐与读写延迟速率，以及 `kernel` 的 CPU 核数与 Slab 内存；`inspect-app-web` 在本机回环 nginx `stub_status` 可得时输出 `active_connections` 与 `requests`。`deriveArtifactSeriesPoints` 将 `kernel` 类型的空 `asset_id` 与 `machine` 一样回落到目标绑定的主机资产。

### Changed

- **收口普通用户（非平台管理员）控制台权限边界**：将全平台「资产登记」（机器资产 / 集群资产 / 业务系统）与「能力中心」（应用看板及 `?view=plugin` 平台级应用页面）收归管理员（同步补齐路由守卫与直连 URL 拦截）；普通用户在「首页」仅保留自身授权目标运行态势与目录计数（隐藏全网扩展小部件与全局 CMDB 规模卡），「机器资源」仅展示单目标时序与告警（隐藏全网资源总览），「镜像」隐藏 Harbor 仓库源/自动扫描策略管理与全局扫描按钮，「自动化」仅展示并默认停留在「一次性后台执行」与目标「执行记录」（隐藏全局定时计划配置）。
- **精简 operator Skill**：`skills/doops/SKILL.md` 只保留红线、命令选择与文档导航（11993 → 7864 字节）；被移除的 CLI 可校验命令模板、MongoDB 无用户管理说明与 Agent 首升约束迁入 `docs/DOOPS_USAGE_GUIDE.md`，SQL Skill 契约测试同时校验这两个文件里的 `doops` 命令。

## [0.3.126] — 2026-12-09

### Added

- **在内置巡检 Skill 中补齐分层 NTP / 时钟漂移检查（Skill-First，无 Go 硬编码采集逻辑）**：`inspect-host`（M9）脚本自包含探测 `chronyc`、`timedatectl` / `timesync-status`、`ntpq` / `ntpstat` 与服务存活状态（支持可选 `REF_EPOCH_MS` 参考输入），输出 `host.clock_sync` 与 `clock_offset_ms`（NTP ≥500ms/5000ms 或参考偏差 ≥10s/30s 告警/严重）；`inspect-k8s-cluster` 脚本自包含读取 `kube-node-lease` Ready 节点 `renewTime` 并检测集群节点间时钟漂移与分裂（偏差/最大差值 ≥30s/60s 告警/严重，同时点名偏离侧与另一侧节点），输出 `k8s.clock_sync`、`k8s_clock_skew_max_sec` 与 `node_clock_skew[]`；`inspect-app-web` 复用 HTTP `Date` 响应头检测服务端时钟偏差（`app.clock_sync` / `app_clock_skew_max_sec`），`inspect-database` 同步规范数据库服务端 UTC 时间偏差核对。
- **支持 `doops ssh` 与 `doops exec` 受管 `sudo` 安全提权（`--sudo` / `--sudo-user` / `--sudo-credential`）**：在不将明文密码写入 CLI 参数、远端进程命令行、提示词或 Gateway 审计的前提下，由 Gateway 按目标权限将受管 `opaque` 凭据（`sudo_password` / `SUDO_PASS` / `password`）经私有 `RuntimeEnvOnly` 通道单次物化并随调用销毁，Agent 仅在流式输出检测到每调用随机 nonce 的 `sudo -S -p` 提示后写入一次 `stdin` 并立即关闭输入流（避免误喂给 `NOPASSWD` 后续命令或触发 PAM 锁号），自动对输出脱敏并兼容远端 `Defaults requiretty` 非回显 PTY 回退；新增 `managedSudo` 协议能力门禁与老 Agent 清晰降级报错。
- **完善 `dodns` 插件的域名与 IP 封控控制能力（BIND 9 RPZ / ACL）**：在 `plugins/dodns/scripts/dodns.py` 与独立 stdio MCP（`plugins/dodns/mcp/server.py`）中新增只读工具 `policy_status`、`blocklist_list` 与受控变更工具 `rpz_init`、`block_domain`、`unblock_domain`、`block_ip`、`unblock_ip`，支持 RPZ `qname` 域名封控（`nxdomain` / `nodata` / `drop` / `sinkhole` / `passthru`）、`rpz-ip` 应答 IP 封控、`rpz-client-ip` 客户端 IP 封控以及多语句文件无损拼接的 BIND ACL `acl_deny` 封禁清单；全部写操作均执行目录限域、时间戳备份、SOA 递增、`named-checkzone`/`named-checkconf` 校验、可选 `rndc reload/reconfig` 及失败自动回滚，内置回环/基础设施 IP（`protected_ips` / `DODNS_PROTECTED_IPS`）与过宽内网网段防误封保护，并在 `plugins/dodns/scripts/inspect.sh` 与 `plugins/dodns/plugin.yaml` 补齐 `dns.security.blocking_policy` 巡检项、`dns_blocklist_rules` 指标、`dns-block-plan`/`dns-block-apply` 动作及产物级 `scoring_rules`。

### Changed

- **架构治理第三批（`EvidenceEnvelope.series[]` 全面收敛与前端/报告去硬编码）**：5 个物理指标型内置巡检 Skill（`inspect-host`、`inspect-container-runtime`、`inspect-k8s-cluster`、`inspect-app-web`、`gpu-governance`）统一产出标准声明式 `EvidenceEnvelope.series[]`，`deriveArtifactSeriesPoints` 清退全部领域专属结构体分支并将 `TestArchitectureMetricEngineNoNewDomainExtractors` 收敛至仅允许 `Series` 字段；前端演示最新指标目录（`lib/monitor-metrics.ts`）、受管 SSH 巡检弹窗可选 Skill（`components/machine-ssh-inspect-modal.tsx`）、巡检趋势显示标签与 K8s 模式判定（`lib/agent-monitor.ts`）及演示内置 Skill 种子（`lib/demo.ts`）统一从自动生成的 `lib/plugins/builtin-l2-manifests.json` 动态派生（`G5` 前端硬编码内置 Skill slug 基线削减 21 项）；评分引擎（`lib/inspection-scoring.ts`）支持产物级 `scoring_rules` 与 `root_cause_label` 声明并移除外迁插件硬编码规则，正式评估报告渲染器（`lib/formal-inspection-report.ts`）泛化为按 L2 `plugin.yaml` 的 `resource_table` 自动渲染多张领域资源明细表，同步补齐 `doops.cmdb` / `doops.image` 的 `RequiredSkills` 依赖声明与启动时未修改内置 Skill 磁盘包自动升级刷新（保留管理员自定义修改）。
- **架构治理第二批（后端核心去双轨与护栏基线收敛）**：单目标监控面板按项采集（主机 / 容器 / 应用 / K8s Pod）统一走 Skill-First `POST /v1/monitor/runs` 触发对应内置能力包并自动桥接至时序、阈值告警与全网资源总览；目标资源清单同步（`runAgentResourceSync`）改为纯事件驱动（Agent 上线/重连、资源目录变更、显式 `POST /v1/assets/target-manifest action=refresh` 触发）；巡检调度内核（`monitor_engine_runner.go`）移除全部 `image-registry-discovery` 与 `inspect-host` 具体 Skill slug 特判，改由声明式 `catalog_inputs: [image_registry_sources]`、统一脚本入口与产物边车钩子驱动，新增 `TestArchitectureMonitorRunnerNoHardcodedSkillSlugs` 守卫并将 `*GatewayHub` / `*GatewayStore` 方法上限收紧至 `240` / `388`。
- **全站前端页面元素套娃专项整改与 AST 守卫固化**：为 `ResourceCatalogPanel`、`CicdGuide`、`AuditPanel` 与 `InspectionArtifactViewer` 增加 `embedded` 模式并拍平 `ResourceMonitorHub` 与 `AgentMonitor` 的双层工具栏；将 `MachineAssetsPanel`、`BusinessAssetsPanel`、`DatabaseInventory`、`WebsiteInventory`、`K8sResourceOverview`、`DatabaseExplorer` 及首页 `HomePluginWidgetGrid` 改为画布直出布局，精简首页磁贴、表单、趋势图、后台任务、3D 拓扑画布、弹窗/抽屉内嵌套卡片及公开门户 `.portal-frame`/`.code-surface` 至单层容器（深度 ≤ 1）并移除 8 处冗余的 `<div className="overflow-x-auto"><Table>` 包裹；在 `lib/console-guards.test.mjs` 与 `DESIGN.md` 固化零例外的 TypeScript AST 防套娃守卫。
- **控制台功能交互逻辑收敛与路由统一**：`assets/inspection` 统一收口至 `console&tab=tasks`、`console&tab=monitor` 统一收口至 `assets&area=monitor&sub=target`、`catalog&kind=credentials` 与 `console&tab=credentials` 合并为单一 `CredentialPanel` 挂载并将「数据库差异检查」收敛至 `?view=catalog&kind=database&sub=compare` URL 持久化路由；合并目录/资产/差异返程为单一顶部上下文返程条，将 `session` 输入框并入顶部主 `<header>`，`TargetSwitcher` 在平台级视图显示「工作区」作用域提示且切目标不再强制打断全网资源总览，「文件工作区」归回「运维工作台」，`/console/admin` 支持通过校验后的 `from` 参数返回进入前页面。
- **升级 `@agent-cloud/agent-ui` 至 `0.4.0`（原 `0.3.66`）**：同步将 `@bufbuild/protobuf` 对齐至 `2.12.0`，更新 `package.json`、`pnpm-lock.yaml`、SDK 版本契约测试、Node 测试 CSS stub loader 与 Web 控制台文档。

### Fixed

- **修复 Agent UI 事件脱敏误伤正常 K8s / YAML / Python 输出并导致整轮会话以 `doops_outcome_unconfirmed` 中止的缺陷**：在 `backend/agent/internal/server/doagent_ui_events.go` 中为敏感字段正则补充词边界（避免将 `metadata:` 等后缀词误判为 `data:`），采用 `O(N)` 迭代式分段脱敏支持「JSON 对象/数组前缀 + 尾部状态文本」与多行 NDJSON 流，工具调用无法完成安全脱敏时保留 `toolCallId`/`status`/`exitCode` 并将片段降级为静态占位提示（fail-closed 且不强杀会话），同时在 `mcp_doops_k8s_read` 等工具摘要白名单补充 `resource`、`output`、`selector`、`container` 字段。
- **恢复 GPU 算力治理插件的可视化工作台**：`gpu_workbench` 视图此前被误归入「策略与报告」页签，而该页签的通用渲染器没有 GPU 分支，导致 `GpuGovernanceWorkbench` 永远不可达；现归入实时工作台并由证据渲染器分发。

### Removed

- **退役 Go 原生指标采集双轨与 Tier C 旧机器凭据库运行时写入**：物理删除 `asset_monitor_collect.go`、`asset_monitor_bridge.go` 与 `doops_node_info` 的 `vm_metrics`/`container_metrics`/`app_metrics` 采集分支，`POST /v1/assets/monitor` 的 `action=collect` 明确返回 `400 native_collect_removed`（`G3` 原生采集/桥接基线清零）；退役 `POST /v1/assets/machines` 的 `scope=machine_and_credentials` 旧私有口令 CSV 写入路径（返回 `400 machine_login_import_retired`）并收起前端旧导入入口，保留存量 `machine_login` 历史回执只读查询、SSH 回退与主密钥轮换，新 SSH 登录凭据统一走凭据中心 `opaque` 凭据与 `action=bind_credential`（`G4` 运行时写入入口清零）。
- **清理「AI 助手」顶部提示条与底部手动命令输入框**：移除 `AgentUiPanel` 顶部的 `提出完整运维目标并追踪执行过程。` 横幅与 `AgentExecBar` 内的「执行命令」折叠按钮、手动命令输入框及「收起」控件；AI 回复中的建议命令仍通过「填入终端」/「终端运行」交接至交互终端执行。
- **移除零调用的 Gateway 内部工具 `doops_ssh_inspect`**：该确定性 SSH 巡检通道从未被任何生产路径调用；受管 SSH 主机巡检统一走 `inspect-host` Skill 与 `doops_ssh`，`DOOPS_API_GUIDE.md` 与 `inspect-host` Skill 说明同步删除该工具。

## [0.3.125] — 2026-12-08

### Fixed

- **修正全网概览（`BuildMonitorOverview`）历史无指标 Skill 僵尸快照导致的覆盖度失真**：过滤无任何资源/时序指标字段的历史 `skill` 类离线/空快照，并停止为非主机采集型 Skill 生成离线僵尸快照，恢复「全网资源水位」在线覆盖数与离线资产数的真实统计（例如 `4/4` 全在线时不再虚报 `4/11` 与 `offline_assets: 6`）。
- **补齐无 `ss`/`netstat` 环境下的 `/proc/net/tcp` 端口与进程回退采集**：在 `inspect-app-web`、`inspect-proxy-evasion` 与 `machine-workload-discovery` 脚本中加入纯 Python `/proc/net/tcp` + `/proc/net/tcp6`（含 `/proc/<pid>/fd` socket inode 关联）回退逻辑，消除精简容器镜像缺少 `ss`/`netstat` 时的监听端口采集缺口；同步在 `backend/Dockerfile.base.light` 补齐 `iproute2`。
- **支持 `inspect-k8s-cluster` 在命名空间级受限 RBAC 下的平滑降级巡检**：当 `kubectl get nodes` 返回 `Forbidden` 时自动探测自身 Pod 所在命名空间并降级执行 `-n <namespace>` 范围内的 Pod、Deployment/StatefulSet/DaemonSet、PVC、Service、Ingress、Warning 事件与 `kubectl top pods` 巡检，显式报告 `k8s.scope` 权限范围而非整体报错中止。

## [0.3.124] — 2026-12-08

### Fixed

- **补齐 MongoDB 模式下巡检结果向资源快照、时序曲线与事件出箱的完整桥接**：`MongoGatewayStore.PersistMonitorRunResults` 现与 SQL 链路一致，当策略未显式上报 `monitor_resource_snapshot` 时自动从 Skill 提取指标派生资源快照（刷新首页「最近采样」水位线与 `/v1/monitor/resources/history` 曲线），并将 `seriesPoints` 及产物派生指标通过 `storeMongoMonitorPoint` 写入 `asset_monitor_series` / `asset_monitor_sample`，同时在事务内写入 `inspection.run.finished` 等 `outbox` 平台事件并触发 `webhookWake`。
- **优化 MongoDB 镜像台账大批量入库与持久化超时隔离**：`MongoGatewayStore.IngestImageDiscoveryResult` 改为单次预加载已有仓库并按 `200` 条分块执行无序 `BulkWrite`，消除数百次串行 `FindOne`/`ReplaceOne` 导致的事务超时；`monitor_engine_runner` 同步使用独立有界 `context.WithoutCancel`（60 秒）执行镜像台账落库，避免上游请求取消中断已采回仓库数据的写入。
- **修正目标过滤后巡检摘要的覆盖计数表述**：当 Skill 绑定范围或 `target_modes` 过滤导致实际执行目标数少于计划目标数时，巡检通过摘要改为明确展示 `覆盖 M/N 个目标（其余目标受 Skill 适用范围或模式过滤）`。

## [0.3.123] — 2026-12-08

### Fixed

- **修复 MongoDB 模式下磁盘托管 Skill 包加载与同步**：在 `MongoGatewayStore` 读取（`ListPlatformSkills`、`GetPlatformSkill`、`ListAgentReconcileSkills`）与写入/删除（`UpsertPlatformSkill`、`DeletePlatformSkill`）链路接入与 `GatewayStore` 一致的 `<dataDir>/skills/<slug>/` 磁盘包水合与同步逻辑，修复 MongoDB 迁移或内置系统 Skill 启动向在线 Agent 自动挂载时出现 `invalid skill_md length` 的问题。

## [0.3.122] — 2026-12-08

### Fixed

- **修复 MongoDB 模式下 Agent 注册令牌校验参数顺序与未授权状态码**：将 `MongoGatewayStore.VerifyAgentEnrollment` 参数顺序与接口及 SQL 实现对齐为 `(token, cluster, instance)`，并在令牌缺失、无效、吊销或目标不匹配时统一返回 `ErrUnauthorized`，解决开启 `-require-agent-enrollment` 时已注册 Agent 重连触发 HTTP `503` 的问题。

## [0.3.121] — 2026-12-08

### Added

- **完成 Gateway 控制面全量 MongoDB 持久化对等与原生 MySQL → MongoDB 文档迁移**：将资源目录与 Agent 资源同步（`asset_catalog.go`、`plugin_catalog_inputs.go`、`agent_resource_sync.go`）、主机台账与工作区（`machine_inventory.go`、`machine_credential_bridge.go`、`monitor_ssh_machines.go`、`agent_asset_scope.go`、`plugin_skill_ui.go`）、集群画像/业务系统/节点关联与诊断（`cluster_inventory.go`、`cluster_profiles.go`、`business_inventory.go`、`inventory_node_links.go`、`machine_diagnostic.go`）、资产看板/拓扑/覆盖度（`asset_dashboard.go`、`asset_topology.go`、`asset_topology_runtime.go`、`asset_coverage.go`）以及资产实时监控与概览扩展（`asset_monitor.go`、`asset_monitor_collect.go`、`monitor_engine_http.go`、`monitor_engine_store.go`）全部接入 `MongoGatewayStore`，移除 `tunnel_hub.go` 中全部 `requireSQLStoreRoute` 门控并使 `TestArchitectureGatewayHubSQLStoreBoundary` 零豁免通过；同步升级 `doops-gateway store mongo-migrate` 在同一 MySQL `REPEATABLE READ` 快照内同步生成全部 11 个集合的原生运行时文档及 `system_state` 序列计数器与运行时数量对账校验。

### Fixed

- **修复 MongoDB 运行时 `kind` 与 `_id` 解码一致性问题**：修正 `gateway_mongo_asset_monitor_store.go`（`inventory_resource_catalog` 及监控文档 `_id` 编解码）、`gateway_mongo_agent_resource_store.go`（`ObjectID` `_id` 兼容）、`gateway_mongo_runtime_store.go` 与 `gateway_mongo_credential_lifecycle_store.go`（`inventory_machine_credential`、`inventory_machine_login_account`），并补齐 `audit_events` 相关更新/查询的 `kind: "audit_event"` 过滤条件。
- **修复非管理员监控计划可见性过滤与守卫清单漂移**：恢复 `filterVisibleMonitorSchedulesWithTargetStore` 对租户目标授权与 `LastStatus` 运行投影的完整语义，并同步 `affected_rows_manifest.json` 及 `TestPluginTablesOnlyReadByPluginFiles` 离线迁移白名单。

## [0.3.120] — 2026-12-08

### Added

- **发布架构收敛 RFC（[ARCHITECTURE_CONVERGENCE_RFC.md](backend/docs/design/ARCHITECTURE_CONVERGENCE_RFC.md)）与 CI 架构防腐门禁**：明确 74 张表按 Governance / Observation / To-Retire 三层分类预算、Go 物理拆包目标拓扑、统一 Skill v2 与一等公民 `Operation` 闭环，并在 Go（`TestArchitectureSchemaTableBudget`、`TestArchitectureMetricEngineNoNewDomainExtractors`、`TestArchitectureBuiltinSkillPackagesIntegrity`、`TestArchitectureGodObjectMethodCeiling`、`TestArchitectureGatewayHubSQLStoreBoundary`、`TestBuiltinL2ManifestsJSONInSync`）与 Web（`lib/console-guards.test.mjs`）落地自动门禁测试。
- **巡检指标引擎接入通用声明式 `EvidenceEnvelope.series[]` 通道**：`deriveArtifactSeriesPoints` 支持 Skill 产物直接上报标准化时序测量点并经既有资产、命名空间、指标单位、设备与数值范围白名单校验后入库，省略 `origin` 时默认以既有 `exporter` origin 桥接至 `asset_monitor_series`（零 DDL 变更兼容存量 SQLite/MySQL），冻结领域专属硬编码结构扩展。

### Fixed

- **补齐 MongoDB 运行时平台监控与资源执行审计接口迁移**：完成 `MongoGatewayStore` 平台监控指标/审计查询与资源执行清单审计写入接口，将 Edge 注册核验、离线实例清理与监控保留期裁剪统一接入 `GatewayRuntimeStore`。
- **修复控制台 `agent-sessions` 事件流 504 与 `PageHeader` 标题挤压问题**。
- **在路由注册单点收口 MongoDB 非 SQL 边界并重接核心控制面接口**：将 `webhook_dispatcher.go`、`ssh_pool.go`、`platform_monitor_http.go`、`asset_catalog.go`、`edge_registry.go`、`instance_retention.go` 与监控概览/计划过滤重接至 `GatewayRuntimeStore` 接口或启动入口收敛；在 [tunnel_hub.go](backend/agent/internal/server/tunnel_hub.go) 通过 `requireSQLStoreRoute` 单点门控 13 条尚未迁移的历史 SQL 资产/观测路由（非 SQL 后端统一返回 `501`，不在业务函数内堆砌重复 `nil` 防御）并补充 `TestGatewayHubNonSQLRuntimeStoreNoPanic` 回归测试。
- **对齐 `inspect-k8s-cluster` Namespace 资源聚合表列键**：在 `plugin.yaml` 补齐 `pod_count` 列并将错键 `pod_bad` 修正为 `abnormal_pod_count`，同步新增 `TestBuiltinPluginResourceTableKeysMatchScripts` 防止视图列键与采集脚本漂移。
- **修复 `agent_resource_store` 声明属性合并与非字符串目录属性兼容**：`mergeAgentResources` 合并观测属性时保留已声明属性（不篡改原 map）；`enrichDeclaredResourceAttributes` 读取 `inventory_resource_catalog.details` 时容忍共存的非字符串动态属性并继续仅提取白名单字符串坐标（保持 `RES-01` 隐私边界）。

### Removed

- **彻底清理前端 633 行手抄 `DEMO_L2_MANIFESTS` 副本**：改为由 `skills_builtin/*/plugin.yaml` 自动生成并通过 `TestBuiltinL2ManifestsJSONInSync` 守卫的单一事实源 [builtin-l2-manifests.json](lib/plugins/builtin-l2-manifests.json)。
- **物理清理 7 张零引用历史死表及专属迁移脚手架**：从 SQL Schema、SQLite 冻结导出、Mongo 源映射与 MySQL copier 移除 `git_repos`、`release_events`、`release_tickets`、`scheduler_issues`、`scheduler_job_leases`、`scheduler_jobs`、`upgrade_operations`（Schema 总表数由 81 张收敛为 74 张）以及 `gatewayCopyLegacyTables`/`LegacyTablesMissing`/`legacy_destination_only` 死代码分支。

## [0.3.119] — 2026-12-08

### Added

- **完成 Gateway MongoDB 控制面运行时支持（`DOOPS_GATEWAY_STORE=mongodb`）**：`MongoGatewayStore` 全面覆盖全部 10 项持久化契约（审计、认证与令牌、Webhook Outbox、目标与登记、受管凭据生命周期、Skills/MCP/模型策略、镜像台账、监控调度与指标、运行时/代理/敏感词配置、管理后台/编排）及执行恢复、后台任务、Edge 路由快照与密钥校验，并接入 `GatewayRuntimeStore` 与 `doops-gateway` 启动入口（强制要求 TLS 副本集 URI、主密钥校验和可写 `DOOPS_GATEWAY_DATA_DIR`，未就绪时 fail-closed 拒绝启动）。

## [0.3.118] — 2026-12-07

### Added

- **新增 Gateway MySQL → MongoDB 离线迁移底座**：按 11 个 MongoDB 聚合 collection 覆盖全部 81 张 SQL 源表，增加 replica-set/TLS/事务门禁、空目标校验、逐表计数与稳定摘要回读、`store mongo-migrate` 命令，以及监控、认证、凭据、审计与 Webhook 持久化契约抽离。该命令不会自动修改 `DOOPS_GATEWAY_STORE` 或切换运行中的 Gateway。

### Security

- **Agent 注册默认策略改为严格 enrollment token 模式**：Gateway 默认要求每个 Agent 出示目标专属 enrollment token，并关闭开放注册及未登记会话凭据下发。存量 Agent 迁移期间必须显式设置 `DOOPS_REQUIRE_AGENT_ENROLLMENT=0` 或 `--allow-open-agent-registration`，完成 token 签发后再恢复严格模式。

### Fixed

- **修复 K8s 集群巡检的资源与工作负载状态误报**：CPU 统一按毫核计算，`0/N` Deployment、StatefulSet 和 DaemonSet 在状态字段省略时按实际未就绪处理，巡检载荷裁剪覆盖工作负载与批处理清单，并移除重复资源指标。
- **修复动态资产与 Agent 资源清单的数据边界**：目录属性经过键名、嵌套深度、条目数、载荷大小和敏感内容校验，读写保持 `details`/`attributes` 往返一致；观测为空时保留已声明资产属性，Manifest 不再输出敏感字段名或空值占位。
- **修复监控调度与 Agent 编排并发窗口**：同一 Gateway 的监控 Runner 不再重叠执行，单轮计划采用有界批量并发且保持稳定返回顺序，MySQL 创建 Agent 时按名称和目标使用连接级锁串行化活跃实例检查。
- **修复控制台插件指标映射**：恢复 GPU、安全、K8s KPI 和 Namespace 资源表的真实指标键，避免重复卡片键和错误趋势数据。
- **修复测试脚本腐化与巡检协议漂移**：CI 恢复内置 Skill 的真实执行校验，动态覆盖全部 14 个内置包和 12 个脚本入口；补齐遗漏的 Web 测试入口、严格 enrollment E2E 注册路径与镜像台账指标字段。

## [0.3.117] — 2026-12-07

### Fixed

- **修复自动巡检被 AI 分析阻断的问题**：带确定性入口的 Skill 现在先由目标 Agent 通过受审计脚本通道完成基础采集，巡检产物不再依赖模型终态；巡检项执行失败会使运行和顶层 `monitor:run` 审计进入失败语义，内部巡检审计同步记录稳定超时类别与输入输出字节。

- **加固 Agent 编排 P0 控制面重建、原子删除与用户外键保护**（注：P0 仅记录期望状态与目标分配，Provisioner 落地工作负载将在后续阶段接入）：
  - 移除 `agent_instances.name` 与 `(cluster, instance)` 的无条件数据库唯一约束（同步补齐 MySQL 启动时平滑迁移），使 `failed`/`deleted` 实例可同名称/目标重建，并发创建冲突统一返回 `409 Conflict`。
  - 将 `POST /v1/admin/agent-instances/{id}/delete` 收敛为单事务原子撤销授权与更新状态，并将非法状态迁移映射为 `409 Conflict`；`DeleteUserByAdmin` / 自助删号新增 `agent_instance_assignments` 引用保护，防止外键冲突返回 500。
  - 同步 `agentOrchestrationKnownSkills` 至现行 `inspect-host`、`inspect-crypto-mining`、`image-registry-discovery` 与 `asset-inventory`（移除已合并下线的 `inspect-vm-host` / `inspect-ssh-host`），并补充漂移守卫测试。
- **优化数据库 Endpoint 可达性探测与 DoSql 别名匹配边界**：`probeAgentDatabases` 改为最多 6 路有界并发探测以降低多库集群阻塞耗时；DoSql 单 token 别名匹配过滤常见环境与通用占位词，避免误匹配无关凭据。
- **独立隔离定时巡检计划执行超时**：`RunDueMonitorSchedules` 为每条到期定时巡检计划分配独立的 5 分钟执行超时（`monitorScheduleRunTimeout`），不再共享单次 tick 的 2 分钟总超时，避免单条慢任务连带取消同批后续计划。
- **修复定时巡检超时后的僵尸运行记录**：终态落库改用独立的 30 秒持久化超时上下文，避免复用已过期的执行上下文；Gateway 启动时将超过 5 分钟仍为 `running` 的遗留 run 收敛为 `failed`，并同步对应计划状态。
- **修复 Kubernetes 集群体检趋势图始终为空的问题**：`inspect-k8s-cluster` 的 `trend_series.metric_keys` 仍使用旧长键名（`k8s_pods_abnormal` 等），而脚本与首页卡片已改用短键名（`pod_bad`、`node_bad`、`pod_pending`、`ctl_bad`、`event_warn`、`ns_usage`、`ns_cpu`、`ns_mem`），键名对不上导致趋势无数据。现已对齐，并新增 `TestBuiltinPluginMetricKeysAreEmittedByTheirScripts` 契约测试，强制所有内置插件在 `plugin.yaml` 中声明的趋势、KPI 与首页指标键必须由其脚本产出。注意：该趋势图在升级前的历史点沿用旧键名，升级后曲线从新键重新开始。
- **为凭据「吊销」与目标「解除绑定」增加二次确认**：两个危险操作此前单击即执行，现统一先弹出确认框说明影响范围，确认后才调用接口。
- **收敛 AI 助手普通对话输出边界并修复命名空间级 K8s 工具暴露**：
  - 在 [system_prompt.md](skills/agent/system_prompt.md) 与 [doagent_prompt.go](backend/agent/internal/server/doagent_prompt.go) 中明确普通交互对话使用中文 Markdown 回答、禁止附带冗余 ` ```json ` 汇总块（仅 `response_format=json`、`skill-inspect-*` 自动巡检与用户显式要求时保留）；同时将系统提示词加载日志收敛为仅首次创建会话输出并对缺失文件打印告警。
  - 修复 `resolveDoagentTargetContext` 对仅有命名空间级 RBAC、尚未登记 CMDB 集群资产但 `kubernetes_available=true` 的目标（如 `zheyin/yingong`）误判 `kubernetes=false` 导致 `mcp_doops_k8s_read` 工具不可用的问题。

### Security

- **收口普通用户的平台级信息暴露与控制台菜单边界**：
  - 后端收紧普通用户权限隔离：`GET /v1/monitor/schedules` 隐藏管理员或未包含其授权主机的巡检计划、清空 `created_by` 并按本人授权目标重算 `last_status`；`GET /v1/mcp-servers`（及 `GET /v1/mcp-servers/<slug>`）对普通用户仅返回 `system` 或本人创建的自定义 MCP；`GET /v1/platform-monitor` 对普通用户剥离 `gateway_release_commit`、`drifted_online`、`version_drifted` 与节点内网 `remote` 地址；`GET /v1/model-policy` 对普通用户不再返回内部共享凭据名称 `shared_credential_name`。
  - 控制台收敛普通用户视图与导航守卫：将「业务态势」「Agent 连接与用量」「能力配置」「升级 Agent」「首次接入」收口为平台管理员专属并同步路由守卫；审计范围选择器隐藏「全局（管理员）」；首页卡片按管理员与普通用户区分全网/节点视角文案。

## [0.3.115] — 2026-12-06

### Fixed

- **修复 Agent 编排表在 MySQL 启动迁移时触发 `Error 1170` / `Error 1101` 的问题**：
  - 将 `agent_instances` 与 `agent_instance_assignments` 中参与索引或带默认空串的时间字段（`created_at`、`updated_at`、`revoked_at`）由 `TEXT` 调整为 `VARCHAR(64)`，同步更新嵌入式 DDL 与运行时建表脚本，并补充 `TestGatewayMySQLNoTextDefaultOrUnprefixedKey` 静态回归门禁防止再次引入。

## [0.3.114] — 2026-12-06

### Added

- 新增平台管理员 Agent 编排 P0 控制面，可记录 Agent 实例、镜像 digest、Skill profile、生命周期状态并复用 target grant 分配用户。
- 新增系统管理员侧 `security-baseline` 与 `crowdsec-admin` Skill，并加强 Kubernetes/Helm、Dockerfile/OCI 构建和供应链证据审查。

### Changed

- **收口资源清单入口并重整导航语义**：Agent 概览只保留运行状态与资源同步摘要，现场发现资源可在目标清单中登记为资产；移除没有处理闭环的独立同步入口，资产登记、资源目录、凭据管理、监控中心、能力中心和交付中心按用户任务分组。
- Agent 编排创建接口增加严格未知字段拒绝、请求幂等校验和管理员 Skill 目录查询，assignment 与 target grant 使用同一事务。
- 修正编排失败后的清理闭环，允许 `failed -> deleting -> deleted`，重复删除保持幂等；安全基线和 CrowdSec 的只读限制不再阻塞已授权的 DoOps 修复、回滚和清理路径。

### Fixed

- **修复旧版 Kubernetes 集群（无 `SelfSubjectReview`）能力探测误报与全局「集群资产」侧栏误禁用问题**：
  - Agent 运行时探针 `authenticatedKubernetesAPI` 在 `kubectl auth whoami` 因集群缺少 `SelfSubjectReview` 或命令不受支持而失败时，自动降级为 `kubectl auth can-i create selfsubjectaccessreviews.authorization.k8s.io` 与 `kubectl get namespace kube-system` 认证探测；对未认证（`Unauthorized` / `system:anonymous` / `system:unauthenticated`）及 API 不可达仍保持 fail-closed。
  - 将左侧栏全局「集群资产」台账入口与当前选中单个目标的 `kubernetes_available` 状态解耦，仅对目标绑定的 K8s 实时资源工作台与「发布工作负载」保留 `kubernetes_available === false` 门控。
- 修复 DoSql 已存在 active database credentialRef 时，用户使用 workload、Service 或 credentialRef 名称作为数据库标识仍被 `dosql_database_not_bound` 阻塞的问题。现在会在唯一匹配时复用受管凭据并执行其真实数据库名，多个匹配则明确返回候选。
- 数据库资源观测自动记录 endpoint TCP 可达状态和稳定原因码，并与 DoSql 的凭据 `verified` 结果分开，避免把 Service 存在误报成数据库可用。

### Removed

- 移除机器台账中的「批量部署挖掘与打标」入口及其批量写入实现。部署发现继续作为单台智能巡检结果使用，标签必须逐台确认并通过现有审计乐观锁写入。

## [0.3.112] — 2026-12-06

### Fixed

- **修复 Web 镜像缺少系统根证书导致 Gateway 出站 HTTPS（Terminal AI）失败问题**：
  - 在 `Dockerfile.web` 的 `runner` 阶段安装 `ca-certificates`，确保复用 Web 镜像运行的 `doops-gateway` 调用外部 HTTPS 模型与 Webhook 接口时具备完整根证书链；同时在 `POST /v1/terminal/ai` 上游网络异常时记录脱敏传输错误日志便于排障。
- **修复「SSH 终端」弹窗首次打开因 Portal 挂载竞态停留在「未连接」的问题**：
  - 将 `MachineSSHTerminalModal` 的终端容器引用由被动 `useRef` 改为回调 ref 状态（`hostEl`），确保 Radix `<Dialog>` Portal 挂载后立即初始化 xterm.js 并自动发起受管 SSH 会话，无需手动点击「重连」。
- **优化 Harbor 镜像台账自动发现（`image-registry-discovery`）执行链路与超时韧性**：
  - 针对无自定义提示词的镜像台账自动发现改由 Gateway 直接经 `doops_shell` 执行已同步的零 Token 采集脚本 `scripts/inspect.sh`（默认 42s 预算，完整保留无损 gzip 台账 trailer），避免 LLM 多轮探索拖垮大集群扫描并触碰 Ingress 60s 504；同时将 `POST /v1/assets/images`（`action=scan`）的落库执行上下文与客户端断连解耦，防止遗留孤儿 `running` 记录。

## [0.3.111] — 2026-12-05

### Fixed

- **修复 Agent 自升级门禁在 mounted kubeconfig 集群上的误阻塞**：不再依赖集群未启用的 SelfSubjectReview API，并正确识别本地 immutable digest 回滚基线，恢复预检、apply、Ready、Gateway 重连和 release commit 的完整验证链路。

## [0.3.108] — 2026-12-05

### Fixed

- **补齐多跳 SSH 跳板机（`ssh_jump_hops` / `jump_hops`）的 Gateway 逐跳受管凭据物化**：
  - 为 `api.SSHJumpHop` 补齐 `machine_id` 与 `credential_ref` 字段，并在 Gateway `tools/call` 全量 SSH 工具路径（`doops_ssh`、`doops_ssh_inspect`、`doops_ssh_sftp`、`doops_terminal op=open`）为每一跳跳板机独立执行目标授权校验与 `RuntimeEnvOnly` 私有通道取密（按 `<session>-hop<i>` 隔离临时句柄，支持跳板机与目标机复用同一凭据或各用独立凭据，失败时自动回滚清理已物化句柄）。
  - Gateway 入口显式拒绝客户端在跳板机参数中直传 `auth_handle` 或明文 `password` / `private_key_pem` / `passphrase`（返回 `-32602`），并限制单次最多 4 跳；Agent 侧在入池与拨号前统一消费销毁每跳 `auth_handle`，同步写入连接池链路摘要与输出脱敏集合。

## [0.3.107] — 2026-12-05

### Added

- **无 Agent 机器一键 Web SSH 交互终端与跳板机直连**：
  - 在「机器台账」为已配置中转 Agent 与受管 SSH 凭据的机器新增「SSH 终端」入口（`MachineSSHTerminalModal`），直接通过 `doops_terminal op=open` 打开 xterm.js 实时交互终端，支持同中转 Agent 下可视化选择跳板机（`ssh_jump_hops`）、切换 `Warn-First / Strict` HostKey 校验模式与内联单次终端 AI 建议。
- **纯 Go 受管 SSH 只读 SFTP 文件浏览器（`doops_ssh_sftp`）**：
  - Agent 新增零外部依赖的 RFC draft-02 纯 Go SFTP v3 只读后端（支持 `list`/`stat`/`read`，复用 Gateway `prepareSSHRuntimeAuth` 受管取密），强制路径穿越拦截与 `LSTAT` 符号链接阻断（`sftp_symlink_blocked`），目录单次上限 500 项、文件读取上限 4 MiB；前端新增「文件浏览」弹窗（`MachineSFTPBrowserModal`），支持面包屑导航、权限/体积展示、UTF-8 文本预览与文件下载。
- **SSH 保活与单会话空闲连接复用（`DOOPS_SSH_KEEPALIVE` / `DOOPS_SSH_POOL`）**：
  - 默认启用 OS 级 TCP KeepAlive（`DOOPS_SSH_KEEPALIVE=tcp`，Idle 20s / Interval 10s / Count 3），并支持可选 `ssh` 模式下的 Single-Flight `keepalive@openssh.com`（遇到不支持心跳的受限堡垒机自动无感降级）。
  - 新增默认关闭的按会话空闲 SSH 连接池（`DOOPS_SSH_POOL=on`），以 9 元组 SHA-256 严格隔离、内存中零明文凭据缓存、断链透明回退重连，并在凭据吊销/提升时通过内部工具 `doops_ssh_pool_evict` 立即驱逐。
- **Harbor 镜像台账自动发现工作台（`image-registry-discovery`）**：
  - 新增内置 `image-registry-discovery` Skill 及 SQLite / MySQL 镜像台账持久化表与 HTTP 接口（`/v1/assets/images`），支持 Harbor v2 API 与运行态容器镜像自动发现、受管凭据绑定、周期定时扫描计划及控制台「镜像仓库」多维检索与反查。
- **内置 `asset-inventory` 资产编目 Skill 工作台**：
  - 新增内置 `asset-inventory` Skill 及由插件 manifest 驱动的 `asset_inventory` 视图类型，支持在目标 Skill 工作台通过一句话生成结构化资产查询或变更预览，确认后复用既有资产接口逐项写入并回读验证。

### Security

- **Agent 容器自动 `GOMEMLIMIT` 软限护栏**：
  - 新增 `ApplyAgentMemoryLimit()`，在未显式设置 `GOMEMLIMIT` 时优先读取 `DOOPS_MEMORY_LIMIT_MIB`（`≥ 64 MiB`），否则自动探测 cgroup v2/v1 内存上限 × 80% 并钳制在 `[128 MiB, 8 GiB]`，降低多终端或大日志巡检触发 K8s OOMKill 的风险。
- **增量命令风险评估（`dispatcher.Assess`）与终端 AI 风险徽章及 `session_id` 归属校验**：
  - 在保持现有硬拒策略零破坏的前提下，新增写重定向目标识别（`/dev/sd*`、`/proc/sysrq-trigger`、`/etc/shadow`、`authorized_keys`）与最多 4 层包装拆包（`sudo`/`env`/`command`/`xargs`/`sh -c`/`bash -c`），为 `POST /v1/terminal/ai` 返回的每条建议命令附加只读 `risk` 评估与语义徽章（默认仅提醒不拦阻），并增加 `session_id` 格式与归属一致性校验。

### Removed

- 清理未再使用的个人资产登记迁移入口、Schema 排除分支和现行文档说明，当前资产目录与目标绑定保持唯一登记链路；当前 Skill 巡检记录统一标识为 `agent_skill`。

## [0.3.106] — 2026-12-04

### Fixed

- **修复 Web 控制台 CI 中 `agent-attachments.test.mjs` 冷构建 Gateway 超时问题**：为 `.github/workflows/ci.yml` 的 `Web console checks` 任务补充固定版本 Go 工具链与模块缓存，并将测试内 `go build` 超时由 60s 提升至 180s，消除冷缓存下载依赖触发 `ETIMEDOUT` 阻断发布门禁的问题。

## [0.3.105] — 2026-12-04

### Security

- **秘密脱敏引擎性能优化、PEM 断行安全闭环与终端 AI 出站脱敏**：
  - 将 `redactSecretText` 正则编译由热路径迁移至包初始化预编译，新增 ASCII 大小写无关快速路径（纯净日志零额外内存分配、`~1.2 µs/op`），新增基于行状态机的 PEM 私钥区块 fail-closed 脱敏（即使私钥块被截断丢失 `END` 行也会遮盖尾部载荷），并补充 JWT、云厂商密钥、凭据 URL 与 CLI 敏感旗标规则。
  - `POST /v1/terminal/ai` 发往上游模型前默认对提问正文与终端上下文执行脱敏（`DOOPS_TERMINAL_AI_REDACTION` 默认 `redact`，不阻断正常提问，可按需设为 `audit` 或 `off` 关闭）。
- **SSH 主机指纹 Warn-First `accept-new` 校验与原子 `known_hosts` 写回**：
  - 新增 `ssh_hostkey.go` 主机密钥回调：`strict_host_key` 留空时保持存量兼容透传；设为 `accept-new` 时通过 `0600` 临时文件原子替换写入 `known_hosts`，并默认采用 **Warn-First**（`host_key_mode=warn`）在指纹变更时记录明确告警而不阻断重建虚机运维，显式指定 `host_key_mode=strict` 或 `strict_host_key=yes` 时严格拒绝变更。

### Added

- **多跳 SSH 跳板独立凭据（`JumpHops`）与远程 SSH PTY 参数完整透传**：
  - `doops_terminal op=open` 补齐 `ssh_host`、`ssh_port`、`ssh_user`、`ssh_options`、`jump_hops`、`strict_host_key`、`host_key_mode` 参数定义与转发，不再在 JSON 解码阶段静默丢弃。
  - 纯 Go SSH 引擎支持 `JumpHops` 每跳独立用户名与受管 `AuthHandle` 凭据（含真实双跳内存 SSH 服务端端到端测试）。
- **确定性只读受管 SSH 主机巡检通道（`doops_ssh_inspect`）**：
  - 新增 `doops_ssh_inspect` 内部工具并接入 Gateway `prepareSSHRuntimeAuth` 受管取密链路（支持 `machine_id` 与 `credential_ref`），拒绝任意自定义命令，通过固定只读 Linux/容器基线探针与独立超时输出与 `inspect-host` 同口径的 `metrics[]`、`checks[]`、`charts[]` 及细粒度建连错误分类。

### Fixed

- **交互终端超长输入显式报错与有序分片、并发开启容量原子预占**：
  - Agent 侧 `doops_terminal op=input` 对超过 64 KiB 的单次输入改为返回显式 JSON-RPC `-32602` 错误且零字节写入后端，消除静默截断造成命令被腰斩执行的安全隐患；Web 控制台发送队列自动按 32 KiB UTF-8 字符安全边界有序分片发送大段粘贴内容。
  - `terminalManager` 为本地 PTY 与远程 SSH 终端开启增加原子 `pending` 容量预占与失败自动释放机制，消除并发开启绕过单会话 4 终端 / 全局 32 终端上限的竞态窗口。

## [0.3.104] — 2026-12-04

### Security

- **补全鉴权拒绝、越权访问与节点接入拒绝审计，并消除文件审计单行超长盲区**：
  - 新增三类安全审计动作并内置按来源 IP / 路由 / 错误码限流防洪泛，严禁记录任何令牌或密码明文：
    - `auth:token_rejected`：记录所有携带 Bearer / Git Token 的认证拒绝（`401`，未携带令牌的匿名探测仅限流记录服务端日志避免污染审计库）；当已撤销、过期或已停用账号的真实令牌通过哈希核验后被拒时，自动关联 `user_id`/`username`/`token_id`/`token_name` 与真实 `client_ip`/`user_agent`，第一时间暴露失窃旧令牌重放，同时对未知/伪造令牌零枚举暴露。
    - `auth:forbidden`：补全 `/v1/rpc`、`/v1/git/` 与 `POST /v1/monitor/schedules` 越权访问（`403`）审计留痕（只读管理查询与审计范围越权 `403` 同步输出限流服务端安全日志，保持只读请求不写审计库的既有契约）。
    - `agent:connect_rejected`：记录 `/v1/agent/connect` 与 `/v1/edge/connect` 的无效/缺失 Enrollment Token 拒绝，并将 Agent/Edge 会话的 `remote` 地址统一解析为可信真实来源 IP（替代反代后的 `127.0.0.1`）。
  - Skill（`upsert`/`delete`/`set_targets`）、MCP Server 与定时巡检计划变更统一改为审计写入 fail-closed（`503 audit_unavailable`），消除静默忽略 `StartAudit` 错误的审计漏记缺陷；同步为无 Agent SSH 批量巡检（`monitor:run`）补齐完整操作者/令牌/来源 IP 审计透传与启动错误日志。
  - 修复 `DOOPS_AUDIT_STORAGE=file` 文件审计读取器在遇到单行超过 `1 MiB` 记录时整天历史日志被静默丢弃的问题（改为单行有界跳过并告警），并将文件侧 `username` 筛选统一为大小写不敏感匹配；控制台审计面板同步增加新安全事件的中文标签与筛选项。

## [0.3.103] — 2026-12-04

### Added

- **无 Agent 主机经受管 SSH 自动定时与批量巡检（`scope_mode: "ssh_machines"`）**：
  - Gateway 调度引擎与执行接口（`POST /v1/monitor/schedules`、`POST /v1/monitor/runs`）新增 `scope_mode: "ssh_machines"` 与 `machine_ids`（由 `monitor_schedule_machines` 持久化，SQLite / MySQL 双引擎同步建表及运行时自动升级），支持按指定机器、按机器标签或自动覆盖全部已绑定受管 SSH 凭据的主机并发（6 路）执行零 Token 脚本 Skill（`inspect-host` / `host-security` / `machine-workload-discovery`）及只读 Shell 命令。
  - 脚本经 gzip+base64 无落盘管道下发至远端主机内存执行，认证全程走 Gateway→Agent 私有控制通道 `RuntimeEnvOnly`（按 `SessionID` 隔离，用毕即刻粉碎并标记 `cleaned`，绝不泄露明文）；非管理员与定时调度严格执行目标授权、用户启用状态与 Skill 挂载范围校验，所有检查项、指标与可视化产物统一落入标准 `monitor_runs` / `monitor_run_items` 看板与报告体系。
  - Web 控制台「机器台账」新增批量工具栏「批量 SSH 巡检」与单机详情「受管 SSH 巡检」弹窗（支持多选内置零 Token Skill、立即执行并一键跳转查看完整报告，或直接保存为周期定时巡检计划）；「自动化 → 定时任务」编辑器新增「托管 SSH 主机（无 Agent）」生效目标选项及可选标签筛选。

## [0.3.102] — 2026-12-04

### Security

- **登录与全链路操作审计增强（来源 IP / UA / 操作者快照 / 令牌溯源）**：
  - 补全 `POST /v1/auth/login` 审计事件：`auth:login`（成功，fail-closed，审计失败自动吊销刚签发令牌）、`auth:login_failed`（认证失败与停用账号，对外仍统一返回 `401 gateway_login_invalid_credentials` 防枚举）、`auth:login_rate_limited`（触发 429 限流），严禁记录密码或 Token 明文。
  - 扩展 `audit_events` 与 `GET /v1/audit`（兼容 SQLite、MySQL 5.7/8.x 自动平滑迁移、`DOOPS_AUDIT_STORAGE=file` JSONL 与 COS 归档导出）：新增 `username`、`token_name`、`client_ip`、`user_agent` 并在 RPC（`exec`/`ask`/`read`/`write`/`push`/`pull`/`agent:upgrade` 等）、Git 隧道、管理变更、账号自助、凭据、后台任务取消（`background:cancel`）、终端 AI 与巡检/资产全链路透传；`GET /v1/audit` 新增 `client_ip`、`username`、`token_id` 精确筛选并保持非管理员隔离边界。
  - 统一可信真实客户端 IP 解析：仅当请求携带 `DOOPS_CONSOLE_FORWARD_SECRET` 合法 HMAC 签名头或来自 loopback/私网反代时采信转发 IP，公网直连忽略伪造转发头直接取 `RemoteAddr`；Web 控制台所有 BFF 路由与 WebSocket 桥接统一透传签名客户端 IP 与清理后的 `User-Agent`（终端 WS 连接池按 IP/UA 隔离防跨源误归因）。
  - `tokens` 表新增 `last_used_at` / `last_used_ip`（60 秒轻量节流 + 来源 IP 变化即时刷盘，避免热路径写放大），通过 `GET /v1/admin/tokens` 返回并在控制台「平台管理 → 令牌」与「审计记录」页面展示与筛选。
- **内置挖矿检测与主机安全巡检加固**：强化内置 `gpu-governance`、`host-security` 与 `inspect-host` Skill，扩展 `/root/prl*`、`/opt/prl*`、`/tmp/prl*`、`/var/tmp/prl*`、`keeper-*.sh` 与常见 GPU/CPU 挖矿进程、矿池外联及持久化痕迹扫描，并补齐自动化回归测试。

## [0.3.101] — 2026-12-03

### Fixed

- **修复多主机并发共享同一受管 SSH 凭据时的物化上下文键竞态**：`credentialMaterializationContextKey` 现针对临时单次会话（`RuntimeEnvOnly=true`）将 `SessionID` 纳入唯一上下文键，避免多台主机并发 `verify_ssh` 或受管 SSH 巡检时相互覆写 `credential_materializations` 记录导致 `sql.ErrNoRows`（`credential_not_found`），并在句柄销毁后即时标记对应记录为 `cleaned`。

## [0.3.100] — 2026-12-03

### Fixed

- **修复机器台账受管 SSH 凭据按 ID 鉴权误报 `credential_grant_denied` 的问题**：`prepareMachineVaultSSHAuth` 现通过 `CredentialID` 字段向 `AuthorizeCredentialUse` 精确传递已绑定凭据的稳定 ID（同时兼容 `cred_*` 引用），避免将凭据 ID 误按名称匹配导致 `verify_ssh` 与受管 `doops_ssh` 鉴权失败，并补齐真实本地 SSH 服务端端到端回归测试。

## [0.3.99] — 2026-12-03

### Added

- **机器台账与受管凭据中心打通（1 对 N 受管 SSH 凭据绑定 + 实时只读连通性校验）**：
  - Gateway 新增 `inventory_machine_credentials` 映射表（SQLite 与 MySQL 双引擎同步建表及运行时自动升级），支持 `POST /v1/assets/machines` 的 `bind_credential`（单台/批量最多 200 台绑定同一份受管 `opaque` 凭据，并可同事务绑定中转 Agent 节点、自定义 SSH 端口与可选登录用户名覆写）、`unbind_credential`（批量解绑）与 `verify_ssh`（批量最多 50 台并发只读 SSH 探测 `hostname && uname -sr`，全程经 Gateway 私有控制通道 `RuntimeEnvOnly` 下发密文句柄并在执行后立即粉碎，零明文泄露）；`GET /v1/assets/machines` 支持 `?credential_id=` 反查并回传 `ssh_credential` 状态（含 `active_version` 与 `grant_ready`）。
  - 既有机器 SSH 认证解析链路（`prepareMachineVaultSSHAuth`）自动优先解析机器绑定的受管 `opaque` 凭据并平滑兼容历史登录保管域；吊销受管凭据时所有吊销路径自动级联清理关联的 `inventory_machine_credentials` 绑定记录。
  - Web 控制台「凭据管理」在通用密钥（`opaque`）表单中新增「主机 SSH（密码）」与「主机 SSH（私钥）」快捷预设（私钥自动切换多行输入，提交或关闭立即清空敏感态）；「机器台账」新增多选勾选与批量工具栏（批量绑定受管 SSH 凭据、批量验证 SSH 连通、批量解绑凭据）、行内受管凭据徽章、内联 SSH 校验结果表及单机详情绑定/测试/解绑入口。

## [0.3.98] — 2026-12-03

### Security

- **多租户系统 Skill 目标绑定可见性收口**：非管理员查询 `GET /v1/skills`、`GET /v1/skills/<slug>` 与 `GET /v1/plugins`（应用中心）时，若某系统 Skill 已配置 `target_mode=targets` 且绑定的目标集合与当前用户已授权目标无交集，则自动从列表与应用中心隐藏，直接访问详情返回 `404 skill_not_found`；普通用户本人上传的 `custom` Skill 即使尚未绑定目标仍对其本人可见以便管理。
- **监控概览、定时计划与巡检记录多租户汇总隔离**：修复非管理员调用 `GET /v1/monitor/overview` 时 `active_schedules` 与 `total_runs` 返回平台全局计数的问题；修复多目标巡检记录在 `GET /v1/monitor/runs` 与详情接口中沿用全平台 `total_targets`、`status`、`summary` 及状态筛选旁路的问题（按用户可见 `items` 严格重算）；非管理员查看多目标定时计划时自动剔除非本人授权的目标名称，无任何目标授权的账号不返回 `all_online`/`tags` 计划。

### Removed

- 巡检实现收敛为唯一的 Skill-First monitor 链路，移除旧资产巡检 API、独立执行器、旧表和旧控制台入口。
- Gateway 启动时将既有旧巡检计划、运行、检查项和证据迁入 `monitor_schedules`、`monitor_runs`、`monitor_run_items`，完成后删除旧表。无法直接表达的人工代次、整改和回执信息保存在迁移后的 `checks_json` 与 `evidence_json` 中。
- 合并 `inspect-vm-host` 与 `inspect-ssh-host` 为唯一的 `inspect-host` Skill。主机本机脚本采集和受管 SSH 按需核查共用一套结果契约与工作台，删除独立 SSH 主机看板。Top CPU 与 Top 内存进程现在作为主机工作台资源表展示。
- 删除监控请求中的旧主机列表兼容字段和专用错误分支。旧客户端发送未知字段时统一返回 `invalid_monitor_run_json`，不会再保留独立旧入口。
## [0.3.97] — 2026-12-02

### Added

- **新增「代码仓库」纯元数据资产台账（`repository`）**：在侧栏「资产台账」下新增由 `doops.delivery` 插件承载的「代码仓库」目录，复用 `inventory_resource_catalog` 登记托管平台（GitHub / GitLab / CNB / Gitea / 自建 Git）、HTTPS 仓库地址（拒绝内嵌账号密码、查询参数与敏感片段，按规范化主机/路径去重）、默认分支与可选受管 Git 凭据名（`credential_ref`，零密文存储），并支持一键跳转「AI 操作仓库」「构建镜像」与「Git 凭据」（自动筛选 `gitToken` 并提供返回路径）。
- **全资产与 Agent 深度联动（`target.json` 非秘密坐标投影 + 一键 AI 排查）**：Gateway 向目标 Agent 同步的只读清单 `target.json` 现为 `repository`、`site`、`database`（严格省略 `host`/`port` 保持脱敏边界）、`image`、`machine`、`system`（仅当前目标部署摘要）及外部插件 `plugin:<slug>:<key>` 资源投影白名单非秘密 `attributes` 并在执行关联时匹配仓库 URL；前端「代码仓库 / 数据库 / 网站 / 镜像 / 机器台账 / 业务系统（按部署行）/ Agent 概览资源对账清单」全面打通「AI 排查 / AI 操作」与部署快捷跳转，点击自动切至对应在线目标并在 AI 助手预填结构化只读排查上下文。
- **AI 助手原生 `@资源` 引用与「派任务」闭环**：在「AI 助手」与「终端 AI 协同」输入框接入 `@` 资源检索与芯片引用（覆盖代码仓库、数据库、网站、镜像、机器、业务系统、K8s 集群、目标实时清单、受管凭据元数据与已挂载 Skill，当前目标优先且全程零明文凭据），发送时自动注入结构化非秘密坐标；同步提供「派任务」弹窗，支持按 `@资源` 自动匹配单/多台在线 Agent 并经 AI 对话流式执行或 `POST /api/monitor/runs` 并行派发，留存可追踪的自动化执行报告。

## [0.3.96] — 2026-12-02

### Added

- **应用中心（`app-center`）画廊视图**：新增平台内核固定导航入口「应用中心」（`?view=assets&area=apps`），集中展示全部已启用且对当前账号可见的系统内置、外部插件与本人专属自定义看板应用；支持按分类（全部 / 安全运维 / 基础设施 / 可观测 / 运维自动化 / 我的专属）与关键词检索，卡片内嵌实时 KPI 指标预览（按 32 对/批复用 `GET /v1/monitor/metrics/latest`，无样本时诚实展示「暂无采样」）并支持一键打开对应看板。
- **管理员自有绑定目标的自定义 Skill 定时巡检**：允许平台管理员为本人拥有且已通过 `SkillAllowedOnTarget` 挂载到显式指定目标（`scope_mode=targets`）的自定义 Skill 创建并执行定时巡检计划；全网/标签范围（`all_online`/`tags`）、未挂载目标、非管理员或他人自定义 Skill 均保持严格 fail-closed 拒绝（`custom_skill_schedule_requires_targets` / `skill_target_not_bound` / `custom_skill_schedule_forbidden`），定时调度执行期同样复检创建者管理员身份、所有权与目标挂载。

### Changed

- **固定左侧导航栏结构**：停止将声明式 L2 插件逐一追加到左侧导航栏，全部 L2 看板统一收口至「应用中心」（保留 `plugin.yaml` `ui.slots.sidebar` 解析兼容与 `?view=plugin&plugin=skill.<slug>` 直达链接）；查看任一插件看板时左侧栏自动高亮「应用中心」，`<SkillPluginHost>` 顶栏新增「← 返回应用中心」与「插件中心」快捷返回。
- 机器台账和态势感知不再把未配置采集目标的机器标记为“未接入 Agent”，统一显示为“待采样”，并移除对应筛选项。

## [0.3.95] — 2026-12-02

### Changed

- **插件巡检明细表优化**：将通用资源表操作列文案由「协同 / 带入操作台」优化为「操作 / 详情 + 排查（或对应动作简称）」，新增行级「详情」弹窗以展示单条完整字段与可点击 URL 链接，并在超过 80 条记录时提供「展开全部」切换。

## [0.3.94] — 2026-12-02

### Fixed

- **修复 AI 助手未绑定模型时 `/api/agent-sessions?view=snapshot` 503 循环刷新**：`AgentUiPanel` 的 `workspaceRuntime` 改为仅按 `[runtime]` 稳定缓存 Proxy 实例（不再依赖 `modelError.isModelConfigError`），彻底避免 503 切换错误态时反复触发 `AgentWorkspace` 重连循环，并新增静态守卫测试防止回归。

## [0.3.93] — 2026-12-02

### Fixed

- **修复 AI 助手未绑定模型时的页面崩溃**：`AgentUiPanel` 屏蔽重复模型配置报错条时改用 Proxy 封装（`createErrorMaskedRuntime`）替代对象浅拷贝（`{ ...runtime }`），避免丢失 `AgentSessionRuntime` 原型方法导致 `TypeError: runtime.open is not a function` 崩溃。

## [0.3.92] — 2026-12-02

### Added

- **Skill 按 Agent 持久化挂载与可用范围控制**：Gateway 新增 SQLite / MySQL 对齐的持久化策略与绑定表（`platform_skill_policies`、`platform_skill_target_bindings`）及管理接口（`PUT/GET /v1/skills/<slug>/targets` 与 `POST /v1/skills` `action: "set_targets"`）。内置系统 Skill 默认为 `all`（全部 Agent），自定义 Skill 默认为 `targets`（仅指定 Agent，初始为空白名单），避免全量同步误将私密或专有 Skill 推送至无关租户 Agent。
- **实时挂载/卸载、重连自动恢复与执行面统一拦截**：保存挂载策略时对新增在线 Agent 立即下发挂载、对移出在线 Agent 立即下发 `doops_skill_sync(remove=true)` 卸载并写入审计；Agent 上线/重连时自动按持久化清单恢复已绑定 Skill 并清理离线期间解绑的残留 Skill；全量/单 Skill 同步、在线试跑（`POST /v1/skills` `action: "run"` / `POST /v1/monitor/runs`）及定时巡检调度（`monitor_schedules`）统一走 `SkillAllowedOnTarget` 校验，未挂载目标返回稳定错误码 `skill_target_not_bound`。
- **插件中心 Skill 挂载管理界面**：在「插件中心 → Skill 能力包」每张 Skill 卡片展示挂载状态徽标（`全部 Agent` / `已挂载 N 个 Agent` / `未挂载`），并为有权限编辑的 Skill 提供「挂载 Agent」弹窗，支持模式切换、目标勾选与逐节点即时挂载/卸载回执展示。

## [0.3.91] — 2026-12-01

### Added

- **平台公共模型与 Agent 级开关**：平台管理员可在「凭据」中将任意已激活的平台级 `modelProvider` 凭据设为「平台公共模型」（`PUT /v1/admin/model-policy`），并在「平台管理 → 实例」中为每个 Agent 独立开关「使用平台公共模型」（`use_platform_model`，默认开启，`PUT /v1/admin/targets/model-policy`）；开启的 Agent 上线即自动继承公共模型，关闭后立即清理该 Agent 的公共模型槽位。
- **用户自带模型（BYOK）与多用户隔离**：普通用户可直接在 AI 助手或「凭据」页创建并绑定个人级（`personal`）`modelProvider` 凭据，与平台公共模型、其他用户的个人模型共存且互不冲突；Agent 侧以用户隔离命名空间（`u_<ownerHash>_*`）写入 `/root/.agent/settings.json`，Gateway 对 `doops_agent_prompt` 与终端 AI 按 `个人模型 > 目标专属平台模型 > 平台公共模型` 统一解析，禁止跨用户引用他人模型槽位。

### Changed

- **默认自动选中首个在线 Agent**：控制台首次登录、无历史记录或上次目标失效时，自动选中第一个在线目标（全离线时选第一个可用目标），单 Agent 账号无需再手动选择一次。
- **AI 助手未绑定模型提示去重**：合并顶部警告横幅与会话内重复的红色报错条，并向普通用户开放直达「配置模型凭据」入口。

## [0.3.90] — 2026-11-30

### Added

- 收敛全链路 SSH 与凭据执行架构：Agent 新增基于纯 Go `golang.org/x/crypto/ssh` 的统一内核（`nativeSSH` 能力协议），Gateway 新增统一取密解析器，支持通过 `doops ssh --credential <name>`（受管 `opaqueSecret`）或 `doops ssh --machine <asset-id>`（直接复用机器台账 `inventory_machine_login_accounts` 加密密码）进行无公钥密码 / keyboard-interactive / 可选私钥登录；凭据仅经内部私有 `doops_credential_materialize(RuntimeEnvOnly=true)` 通道临时下发，Agent 握手前即清零销毁，明文绝不落 CLI 参数、日志或审计。
- `doops_terminal` 抽离统一 `terminalBackend` 接口，`op=open` 现支持传入远端 SSH 目标（`ssh_host` / `machine_id` / `credential_ref`）直接复用同一套 Gateway 取密与纯 Go SSH 交互 PTY 内核。
- 基础 Agent 镜像（`backend/Dockerfile.base.light`）在 Debian 与 Alpine 分支同步补装 `sshpass`，方便原生 `doops exec` 场景使用。

### Changed

- `doops_ssh` 切换至纯 Go `crypto/ssh` 内核，原生区分拨号/鉴权阶段失败（`sshPreExecFailure=true`）与远端命令退出码（`1..255`）及中途断连（`execution_outcome_unknown`），移除脆弱的 OpenSSH 子进程封装与英文 stderr 正则猜测。
- 清理 `inspect-ssh-host` 内置 Skill 与 CLI 提示中残留的“仅允许 `BatchMode=yes` / 必须预配公钥”过时限制。

## [0.3.89] — 2026-11-30

### Added

- 新增统一面向终端用户（普通用户与平台管理员）的 [DoOps 用户手册](backend/docs/USER_MANUAL.md)，系统覆盖核心概念与角色权限边界、让 AI 助手安装与接入 DoOps 的标准提示词与红线指示、按普通用户与管理员区分的 Web 控制台关键页面操作指南、CLI（`doops`）完整实战用法及排错 FAQ，并设为在线文档中心 `/docs` 首推入口（`/docs/user-manual`）。
- 在线文档中心 `/docs` 补齐插件架构规范（`/docs/plugin-architecture`）与全量 Skill 产品矩阵（`/docs/skill-matrix`）目录收录，并将侧栏搜索升级为支持文档标题、H2/H3 章节标题与正文关键词检索；控制台首次引导弹窗新增直达「查看用户手册」入口。

### Changed

- 解除 `doops exec` 对 `ssh` 命令的前端硬拦截：`doops ssh` 回归与 `doops k8s` 一致的可选结构化入口定位，不再拒绝通过 `doops exec` 执行原生 `ssh` 命令。
- 放宽 `doops ssh`（CLI 与 Agent `doops_ssh`）选项校验：改为仅校验 argv 边界与格式（拒绝位置参数、空值、控制换行及非法端口/超时），放行 `-v`、`-t`、`-J`、`-F`、`-l` 及标准 `-o Key=Value` 选项，不再对已获目标完整操作权限的运维人员做多余的窄白名单拦截。
- 为 [DOOPS_WEBUI.md](backend/docs/DOOPS_WEBUI.md) 补充面向用户手册的顶部指引与章节标题，明确其作为控制台详细行为与工程契约参考的职责边界；为历史项目验收参考稿 [DOOPS_ACCEPTANCE_USER_MANUAL.md](backend/docs/DOOPS_ACCEPTANCE_USER_MANUAL.md) 添加范围与版本演进说明。

### Fixed

- 修复 `doops ssh` 在 OpenSSH 鉴权失败（`Permission denied`）或建连失败（`Connection refused` / `Host key verification failed` 等）退出码 `255` 时被误判为 `execution_outcome_unknown` 的问题：远端命令未启动前的确定性客户端错误现在标记 `sshPreExecFailure: true` 并按确定性 `error` 返回与审计，仅在会话中途断连或无法确认远端结果时保留 `execution_outcome_unknown`。
- 修正 `README.md`、`README.en.md` 与 `README.ru.md` 中关于根目录 `.env.example` 不存在的自相矛盾描述，统一指向仓库根目录 `.env.example` 与 `backend/docs/CONFIGURATION.md`。

## [0.3.88] — 2026-11-30

### Fixed

- 修复 `lib/terminal-ime.ts` 在 Chromium 可信事件（`insertText` / 语音直出）下因 capture 与 bubble 监听器之间触发 microtask checkpoint 导致的重复上屏问题，改用短时间窗单次消费标记精确去重。

## [0.3.87] — 2026-11-30

### Fixed

- 修复交互终端中文输入法守卫（`lib/terminal-ime.ts`）在 `@xterm/xterm@6.0.0` 捕获阶段同步上屏同一 `insertText` 事件时的重复发送问题，确保所有拼音、标点、语音及粘贴上屏路径均做到零丢字且零重复。

## [0.3.86] — 2026-11-30

### Fixed

- 修复 Web 交互终端与 Agent 终端中文输入/输出异常：
  - 新增 `lib/terminal-ime.ts` 输入法与语音输入兜底守卫，修复 `@xterm/xterm@6.0.0` 下中文输入法（拼音/标点/搜狗/豆包等 `keyCode=229` 路径）及语音听写（`insertFromComposition` / `insertReplacementText`）静默丢字或连续上屏错位问题；在快捷键拦截前放行全部 IME 组合按键并补充中文字体回退链。
  - 将交互终端「自然语言自动识别（`autoDetect`）」改为默认关闭（且仅在具备 OSC 133 提示符锚点时允许按需开启），彻底避免在终端或 `ssh`/`mysql`/AI CLI 等交互程序中输入中文回车被截胡改写为 `# ...` 发给 AI（仍完整保留 `#` / `?` / `@ai` / `##` 显式前缀与 `⌘I` 提问入口）。
  - 修复 Agent 侧 PTY 与 `doops_shell` 子进程中文编码问题：PTY 创建后自动开启 termios `IUTF8`（解决规范模式下 Backspace 删中文截断单字节乱码）；`agentSanitizedChildEnv` 与 `backend/Dockerfile` 统一兜底 `LANG=C.UTF-8` 并清除 `C`/`POSIX` 覆盖，避免 `ls` 等命令将中文转义为八进制。

### Changed

- 精简清理 CI / CNB 流水线中过度防御（保护性编程）产生的冗余门禁与脚手架：
  - 移除 `.github/workflows/ci.yml` 中每次推送和发版都重复拉起多容器与日志反跳过守卫的慢任务（`mysql-backend`、`mysql57-backend`、`dosql-realdb`、`skills-packages`）以及 Go 任务内的重复子进程 E2E，`contract-tests` 聚焦于防私网泄漏、发布契约、安装器与 Skill 模板核心校验；同步删除对应的 `check-mysql-test-log.py`、`test_mysql_job_log_guard.py`、`test_ci_workflow_contract.py`、`changelog-cut-checklist.py` 等元守卫脚本。
  - 精简 `.cnb.yml`，使 CNB 流水线专注不可变 Web/Agent 容器镜像构建与推送，不再重复执行 GitHub CI 已覆盖的 Go / Python / Web 全量测试套。

## [0.3.85] — 2026-11-30

### Added

- 新增**跨环境与离线（空隙网络）数据库差异对比**完整闭环，覆盖无外部依赖共享引擎 `backend/dosqlir`、Agent DoSql 采集与分布式数据比对引擎、Gateway 控制面编排接口、CLI 与 Web 控制台：
  - **三层权威对比模型（`backend/dosqlir`）**：统一支持迁移账本对账（自动识别 DoSql / Flyway / Liquibase / golang-migrate / Alembic 的落后、超前、分叉与校验和篡改）、MySQL 5.7/8.0 与 PostgreSQL 规范化表结构对比（含表、列、主键、前缀/部分索引、外键、视图、触发器与字符集排序规则，自动忽略整型显示宽度与自增计数噪音，检测类型缩窄与疑似列重命名，按 5 阶段依赖序生成 DDL 并默认以 `-- [DESTRUCTIVE]` 注释保护破坏性变更）以及配置/字典表分布式行级对比。
  - **跨目标安全编排与网络隔离支持（Gateway `POST /v1/sql/compare`）**：两个环境数据库无需网络互通，凭据严格留在各自节点独立物化且绝不跨目标传递；调用前对两端目标执行 fail-closed 双目标授权校验（`UserCanUseTarget`），全链路共享 `correlation_id` 审计；分布式数据对比自动在 ≤20,000 行 2-RTT 主键摘要与 $k$-ary Merkle 分片二分之间切换，支持复合自然键、`ignore_columns` 忽略列与敏感列自动脱敏（`[REDACTED]`），默认仅生成幂等 `UPSERT`（`DELETE` 需显式开启）；兼容旧版 Agent 透明降级并提示升级。
  - **CLI 离线与跨环境命令扩展**：支持 `doops sql --mode inspect --out <bundle.json>` 导出无凭据 `dosql.bundle/v1` 快照，支持 `doops sql --mode diff --from-target/--to-target`、`--from-file/--to-file`、`--data-manifest`、`--out-sql`、`--fail-on-drift`（漂移返回退出码 `2`）及跨目标 `doops sql --mode datadiff --from-target ...`。
  - **Web 控制台跨环境数据库对比工作台**：在侧栏「数据库」台账与单目标「数据库」工作台新增「跨环境数据库对比」页签（通过 Next.js BFF `POST /api/sql/compare` 安全代理），支持双端在线节点或上传离线 `.bundle.json` 快照比对、一键互换基准方向、配置表行级对比、通俗中文结论卡与高危风险筛选，以及一键复制/下载 `sync.sql`。

## [0.3.84] — 2026-11-30

### Changed

- 优化声明式场景插件工作台（`SkillPluginHost`，含「应用挖掘与自动打标」「GPU 算力治理」「主机安全治理」等）及全站控制台页面布局与排版一致性：
  - 移除 `SkillPluginHost` 页头与内容区多余的 `mx-auto max-w-6xl` 窄栏居中限制，使页头、功能页签（`PageTabs`）与主工作区在全宽工作台内严格左右齐平，消除宽屏大面积留白与页签错位；统一页头与页签浅卡底色，桌面端标题说明与操作区单行左右分布，采集态升级为实时状态卡 + `<Skeleton>` 骨架屏预览，空态复用 `<EmptyState>`，并按项数自适应网格列数（`kpi_grid` / 采集参数 / 趋势图 / 内联资产目录）。
  - 完善 `<PageHeader>` 左侧标题区 `flex-1` 伸缩布局并消除 `<PageTabs>` 的 1px 纵向微滚动条；为「发布部署（`DeployView`）」页头补齐内距、底边框、浅卡表面与 `<Badge>` 徽标；将「Agent 运行监控（`AssetPlatformPanel`）」的集群筛选与时间范围控件收口至独立 `<FilterBar>`，避免宽屏下页头按钮整排折行。
  - 统一整改控制台多页视觉与容器规范：「Agent 概览（`AgentOverviewPanel`）」顶部页签由缩窄小块升级为全宽通栏页签条并消除多余滚动条；「凭据资源（`CredentialPanel`）」与「平台管理（`AdminConsole`）」表格统一套用 `rounded-lg border bg-card` 外框并移除悬空右侧分割线；「审计记录（`AuditPanel`）」补齐独立页头与 `monitor:run` / `asset_monitor:collect` 中文动作转译；「镜像工作台（`ImagePanel`）」与「升级现有 Agent（`AgentUpgradePanel`）」表单统一收口至 `<Card>` 与语义横幅；「插件中心」内嵌 Skill / MCP 页签消除双层 `<h1>` 标题堆叠与冗余跨页签按钮；隐藏凭据页冗余的顶部 `session` 栏。

### Fixed

- 修复 AI 助手（`AgentUiPanel` / `lib/agent-ui-runtime.ts`）在绑定模型后向 `snapshot.metadata` 重复注入 `id="model"` 导致 React 报错 `Encountered two children with the same key, 'model'` 且顶栏模型名显示两次的问题。
- 修复演示模式下「知识库（`doops_kb`）」未模拟结构化列表/读写导致 JSON 解析报错，以及「插件中心 → MCP 工具服务」首屏显示红色错误横幅的问题；修复 `lib/console-guards.test.mjs` 在含非 ASCII 字符的工作目录路径下无法定位 `components.json` 的缺陷。

## [0.3.83] — 2026-11-30

### Removed

- 控制台不再对 `@agent-cloud/agent-ui@0.3.66` 应用本地 pnpm patch，安装和镜像构建直接使用已发布的包。

## [0.3.82] — 2026-11-29

### Added

- 补齐 Gateway 账号自助闭环：普通用户和平台管理员可在控制台顶栏用户名菜单进入「账号设置」，自行修改密码、停用账号或永久删除账号；对应 `POST /v1/account/password`、`POST /v1/account/disable` 与 `DELETE /v1/account` 均只作用于当前登录用户。
- 新增账号设置会话收口：改密或停用成功后撤销该用户全部 token 并回到登录页，删除成功后清理账号并立即结束当前会话；删除继续执行活动凭据、平台资源引用和最后活跃管理员保护。

### Changed

- 收紧用户管理职责边界：普通用户不再需要管理员代改自己的密码，也不能调用 `/v1/admin/users*`；平台管理员继续负责创建账号、维护其他用户密码、停用/启用和永久删除。
- `GET /v1/admin/grants` 现在使用明确的 `user_id` 查询参数；旧的 `user` 参数返回 `400`，避免把用户名和用户 ID 静默混用。
- 普通用户的 `/v1/targets` 只返回已授权目标及公共状态字段；管理员保留完整运行时元数据。平台监控的历史统计、运行任务和问题记录也会随 target grant 撤销立即收敛。

## [0.3.81] — 2026-11-28

### Changed

- 全面优化控制台首页、资源监控、巡检报告与操作审计的提示文案，消除内部编号、裸内核参数名与底层工具标识，让每一条提示都面向普通用户清晰易懂（同时在悬停与展开明细中完整保留原始技术证据供运维排查）：
  - **巡检告警通俗中文转译（`lib/humanize-messages.ts`）**：自动去除 `(M1)`–`(M8)` / `（按卷去重）` 等内部编号与实现说明，将常见 `host.sysctl` 内核基线偏离（如 `kernel.dmesg_restrict`、`kernel.kptr_restrict` 等）转译为「普通用户可查看系统内核日志，建议开启日志访问限制」等直观建议；按实际磁盘水位区分「磁盘空间告急 / 紧张」与容器重复挂载统计提示，并将同源的 `host.disk` + `host.disk_dedup` 合并为单条清晰提示，不再在 71% 健康水位下误报多项磁盘告警。
  - **操作审计与近期动态可读化**：首页「近期动态」与「审计记录」页自动将 `internal doops_shell`、`internal doops_skill_sync`、`internal` 执行主体及英文动作/状态代码转译为「系统自动巡检采集」「同步巡检工具包到节点」「系统自动」「成功 / 结果未知 / 已拦截」等易懂中文标签（悬停或详情保留原始调用标识）。
  - **全站微文案一致性**：资源监控明细行与展开抽屉内联展示中文巡检提醒、中文阈值指标名与单位（`%` / `ms` / `°C`）并将 `MEM` / `已过期` 统一为 `内存` / `数据较旧`；巡检报告产物表头、状态徽标与差异对比全面中文化并转译检查项说明；节点运行形态缺省显示「常规主机」而非「未上报」，终端与快捷执行栏移除底层 `doops_shell` / `RPC 会话` 术语；Gateway `issue_summary` 为资源类告警补齐具体挂载点与使用率值。

## [0.3.80] — 2026-11-28

### Fixed

- 修复首页「待处理异常」与「实时节点工作台」将非资源类巡检告警误标为「资源异常」以及「全网资源水位」在样本过期时误显「尚未采样 0/N」的缺陷：
  - **Gateway `/v1/monitor/overview` 透传具体异常检查项（零 Schema 变更）**：`resources[]` 快照新增只读派生字段 `issues`（含检查项 `id`/`name`/`category`/`status`/`value`/`detail`）与 `issue_summary`，直接关联 `monitor_run_items` 异常检查明细（存量历史快照与新巡检同步生效）。
  - **首页按真实异常类别展示并直达巡检报告**：「待处理异常」按 `合规偏离` / `安全告警` / `资源告警` / `运行异常` 展示真实触发原因（如内核参数 `host.sysctl` 偏离或磁盘容量 `/host/raid5 94.98%`）并附带「查看报告」入口，不再将正常 CPU/内存/磁盘拼成「资源异常」；「实时节点工作台」的 CPU/内存文案仅按实际负载着橙/红色，并在旁以语义徽标呈现真实告警类型（如 `合规偏离`、`磁盘 95%`）。
  - **全网资源水位口径一致化**：存在历史采样但 `stale=true` 时继续渲染最近一次全网 CPU/内存/磁盘均值并标注「样本已过期」，消除与下方节点表实时水位自相矛盾的「尚未采样 0/N」显示。

## [0.3.79] — 2026-11-28

### Added

- 补齐平台管理员永久删除用户闭环（Gateway + CLI + Web 控制台，零数据库 Schema 变更）：
  - **Gateway Store 与 HTTP 契约**：新增受 `auditAdminMutation` 审计保护的 `POST /v1/admin/users/delete` 与 `DELETE /v1/admin/users?id=<user_id>` 端点（支持 `user_id` 与 `user` 用户名），在单事务内原子清理该用户的 `tokens`、`grants` 与 `users` 行并严格保留全部历史 `audit_events`；对自删、删除最后一位活跃平台管理员、持有未吊销托管凭据/凭据组或存在外键引用的历史凭据与平台资源执行 fail-closed `409 Conflict` 保护，并同步登记 `affected_rows_manifest.json`。
  - **CLI 与 Web 控制台**：新增 `doops admin user delete --target <t> (--user-id <id>|--user <username>)`；平台管理「用户」页签补齐「删除」按钮（Radix 二次确认弹窗、同步单飞行防双击锁与清晰中文冲突提示）及演示模式 `demoDeleteUser`。

### Fixed

- 强化管理员用户停用/启用安全边界与会话错配诊断：为 `POST /v1/admin/users/disable` 补齐自停用与最后一位活跃管理员 `409 Conflict` 保护（保持普通用户可随时停用、停用后立即失效全部 Token 并拒绝重新登录、以及 MySQL `RowsAffected` 幂等复验），支持按用户名重新启用已停用账号；控制台 `Session` 补充 `userId` 透传并在「用户」页签标注「当前账号」、为停用/启用增加单飞行锁并在 `403` 时提示核对当前浏览器会话是否已切换非管理员账号。

### Changed

- 统一 Skill 执行边界：Gateway 只负责 Skill 索引、授权、同步和证据，所有新巡检都通过 `doops_skill_sync` 下发到目标 Agent，再由 doagent 加载 `SKILL.md` 执行。移除 Gateway 侧脚本直跑、AI 失败后的脚本降级和读取 Skill 列表时的磁盘回写。
- 移除旧版个人资产登记的运行 API、控制台入口和新安装 schema。共享资产目录继续作为当前资产登记入口，存量数据库中的历史表不由新版本自动删除。
- 修复存量系统 Skill 包升级时缺少新增 `plugin.yaml` 导致 Gateway 无法启动的问题：仅补写嵌入包的声明文件并保留管理员编辑内容，已有非法声明仍 fail-closed。
- 修复历史系统 Skill 记录阻断 `/v1/skills` 列表的问题：已退出当前内置目录的旧 Skill 按自身 `SKILL.md` 保持可读，当前内置包仍执行严格声明校验。
- 兼容旧 Gateway 数据库中系统 Skill 的可空声明与存储路径列，读取时按空值处理，避免 `/v1/skills` 与 Skill 详情因历史 NULL 数据返回 503。
- 兼容历史插件已退役的资产目录声明，保留 Skill 读取能力并记录结构化 `ui_manifest_error`，当前内置插件仍严格阻断非法声明。

- 收紧目标能力边界：Kubernetes API 不可用时，`mcp_doops_k8s_read` 与 `mcp_doops_helm` 均不再暴露；MCP 运行时对旧会话或直接调用返回结构化的 `kubernetes_unavailable` 校验错误，保留真实原因并阻止执行。

- 巡检调度补齐目标形态执行层校验：Skill 包 `plugin.yaml` 的 `capabilities.target_modes` 现在由监控引擎在向下发执行前逐对强制校验（此前仅前端导航过滤）。目标已上报的运行模式确定不在 Skill 声明集合内时，该项以 `status=skipped`、`reason=target_mode_mismatch` 记录并拒绝下发；目标尚未上报模式时保持 fail-open。全部配对被跳过的 run 以「未执行任何巡检项」的明确构成原因判 `failed`，混合范围中真实执行的配对正常聚合，跳过项不计入通过或严重证据。

- 修复外部插件 MCP 的能力与授权声明断链：`plugin.yaml` 中的 `target_modes`、`read_tools`/`apply_tools` 现在持久化到 Gateway、同步到 Agent，并分别约束目标形态、普通会话与 `--apply` 会话。Agent 只暴露目标形态匹配且同时出现在声明工具集合与现场 `tools/list` 结果中的工具，探测到但未声明的工具不再自动获得调用权限。

- 收敛 AI 原生 Skill 元数据事实源：内置 Skill 的名称、描述、分类与入口不再在 Go 注册表重复维护，改由包内 `SKILL.md` 与 `plugin.yaml` 解析；启动 seed、磁盘重载和系统 Skill 重置遇到非法包声明直接失败，避免元数据漂移后继续执行。

- 建立 Core MCP 注册合约：`doops` / `dosql` 的工具清单由统一 Core contract 驱动，并在 Gateway 启动 seed 时校验声明与实际运行时工具定义；Core MCP 继续承担授权、审计与确定性执行，外部插件 MCP 继续通过自身 `plugin.yaml` 独立注册和白名单治理。

- 全站前端彻底框架化重构（标准 **shadcn/ui + Radix UI + Tailwind CSS v4 + TanStack Table v8**），消除手写 CSS 组件、任意 `px` 布局与硬编码色值：
  - **框架底座与标准设计令牌**：新增标准 `components.json`，引入 `@radix-ui/react-{slot,select,label,checkbox,switch}` 与 `@tanstack/react-table`；`app/globals.css` 恢复 Tailwind v4 标准 `rem` 字号标尺（仅保留语义 `text-2xs`）并补齐 OKLCH `--sidebar-*` 令牌，移除 250+ 行手写 `.btn`/`.input`/`.segmented`/`.page-tab`/`.checkbox`/`.status-*` CSS 类；`app/console/console.css` 清除全部硬编码 hex 色值与手写侧栏样式，仅保留 `@agent-cloud/agent-ui` 作用域适配；
  - **统一组件原语体系**：全面补齐 `Button`（CVA + `asChild`）、`Input`/`Textarea`/`Label`、`Checkbox`/`RadixCheckbox`/`Switch`、Radix `Select`（替代手算 `getBoundingClientRect` 像素定位并保持 `FormData` / AI 表单辅助兼容）、`Sheet`、`Sidebar`、`DataTable`、`PageHeader`/`PageSection`/`StatCard`/`FilterBar`/`EmptyState`、`Skeleton`、`PortalContainer`，并删除重复的 `components/ui/modal.tsx`；
  - **官网公开门户全页重构（`/`、`/cases`、`/docs`、`/blog`）**：全站统一接入 `<PortalContainer>`、`<Button asChild>` 与 Radix `<Sheet>` 移动端抽屉，统一页头、首页、案例、文档侧栏+正文+目录、博客与页脚左右对齐基准，博客文章页补齐右侧吸顶目录，修复 `/blog` 与 `/docs` 在 `1024px` / `390px` 视口下的换行与横向溢出；
  - **控制台与管理后台全页统一（`/console`、`/console/admin`）**：侧栏与移动端菜单升级为 `<Sidebar>` + Radix `<Sheet>`，修复控制台移动端顶栏折行与溢出；控制台终端/AI 分栏抽离为可键盘调节的 `<SplitResizeHandle>`；全站裸 `<table>`/`<select>`/`<textarea>`/非文件 `<input>` 与手写 `role="switch"` 全部清零，迁移至 `@/components/ui` 原语；核心台账、插件中心、资源监控与平台监控页面全面接入 `<PageHeader>`、`<FilterBar>`、`<EmptyState>`、`<Skeleton>`、Radix `<Switch>` 与 TanStack `<DataTable>`（支持列排序与分页），彻底清除全站任意 `[...px]`/`[...rem|em|%]` 与裸色阶/硬编码 hex，并收紧全站框架契约守卫测试防止回退。

## [0.3.78] — 2026-11-28

### Changed

- 优化 Gateway 公网 Proxy 终态审计落库路径并补齐断链重连与真实 MySQL 并发回归门禁（`GW-01`，零数据库 Schema 变更）：
  - **单次原子终态审计**：Proxy 请求改为通过 `recordProxyFinish` 记录去敏终态并统一交由 `finishActiveOperation` → `FinishExecutionAudit` 在单次数据库事务内完成 `audit_events` 更新、`DOOPS_AUDIT_STORAGE=file` File-First 日志写入与 `execution.finished` Webhook 入队，消除每请求的重复终态写库（保留同步落盘、去敏与终态一致性语义）。
  - **断链重连与真实 MySQL 并发覆盖**：新增 Proxy `-target-reconnect-grace` 重连恢复/超时、在途断链写方法 `outcome_unknown`/读方法 `error`、File-First 单次写入去重以及真实 MySQL 8.4 并发写/读与断链重连集成测试（自动纳入 CI MySQL 8.4 门禁）。

### Fixed

- 修复 Gateway `WebhookDelivery` 结构体缺少 JSON tag 导致 `GET /v1/admin/webhooks/<id>/deliveries` 与 `doops admin webhook deliveries` 返回 PascalCase 字段的后端 API 契约缺陷（`GW-01`）：为 11 个投递字段统一补充稳定 `snake_case` JSON tag，新增 HTTP 契约测试（覆盖 401/403、空列表 `[]`、成功/失败字段集合与脱敏约束）并更新 [DOOPS_API_GUIDE.md](backend/docs/DOOPS_API_GUIDE.md)。
- 修复 Agent 断线重连后旧代际在途 Proxy 写操作与新代际同路由 Proxy 写操作在 `operationsConflict` 触发误判 `409 Conflict (target busy)` 的并发缺陷（`GW-01`），同时严格保留 `ActionAgentUpgrade` / `target:` 升级隔离围栏。

## [0.3.77] — 2026-11-28

### Added

- 新增跨模块零 Mock「真实 CLI ↔ 真实 Gateway ↔ 真实 Agent」三进程 Loopback 端到端契约门禁（`REM-01`）：新增 `backend/test/test_cli_gateway_agent_e2e.py` 并接入 `.github/workflows/ci.yml` `Go tests`（Go 1.25.14），真实编译并启动三端进程覆盖 `doops push --storage gateway`（`--dry-run`、首次推送与增量同步）、`doops exec --raw`/`--quiet` 纯 JSON、`doops pull --storage gateway` 往返、`doops clean` 复用 `-session` 与缺省 fail-closed、以及本地反代注入 `502`/`503` 握手重试与 `401` 零重试校验。
- 舰队版本漂移与离线目标观测治理（`REM-04`，零数据库 Schema 变更）：
  - **Gateway `/v1/platform-monitor`**：`agent_summary` 新增 `gateway_release_commit`、`drifted_online` 与 `offline_total`，节点明细新增 `version_drifted` 派生标记；
  - **CLI `doops targets`**：多目标列表检测到存在不同 `RELEASE_COMMIT` 或 `<unknown>` 时在末尾输出 `VERSION DRIFT:` 汇总提示（单目标输出逐行保持不变以兼容 `deploy-gateway.sh`）；
  - **Web「Agent 运行监控」**：版本一致性卡片展示相对 Gateway 基线 commit 的漂移台数与离线总数，节点列表新增「全部 / 版本漂移 / 离线」快捷筛选与漂移徽标（向后兼容旧 Gateway）。

### Changed

- 协议层分离命令数据流与控制面进度并统一 CLI 纯输出契约（`REM-02`，新旧 Agent/CLI 双向向后兼容）：
  - **控制面进度与流式终态分离**：Agent 心跳改发独立 `kind: "progress"` 通知（`progressNotification`），`doops_shell`/`doops_ssh`/`doops_node_info` 成功终态携带 `structuredContent: {"kind": "doops.command-result", "exitCode": 0, "streamed": true}`（保留 `content[0].text = "Operation complete."` 兼容旧客户端）；Gateway `RunInternalToolCall` 与 CLI `CallAndCapture`/`Call` 优先识别 `kind: "progress"` 与 `structuredContent.streamed` 避免终态文案与心跳污染命令 stdout，同时保留对旧 Agent 的兼容降级。
  - **统一纯输出模式**：为 `doops ssh` 与 `doops k8s` 补齐 `--raw` / `--quiet` 纯输出选项（与 `doops exec` 对齐，抑制 `[TARGETING]` Banner、心跳与壳层结束文案并将错误/调试日志导向 `stderr`）。

### Fixed

- 修复 Git 传输路径（`gateway.go`、`push.go`、`pull.go`）硬编码 `/root/ws` 忽略 `DOOPS_WORKSPACE_ROOT` 以及 `init.defaultBranch=main` 主机上 bare 仓库 `HEAD` 未出生导致 `post-receive` `git checkout -f HEAD` 静默失败的缺陷（`REM-01`）。
- 透明化 `helmPull` 及同名凭据多匹配歧义诊断（`REM-03`）：`authorizedHelmCredential` 完整遍历全部同源匹配项并以确定性顺序列出公开非敏感候选 `name [cred_id]`（严禁回显口令、Token、URL 或 socket 路径），同步补齐 `credential_resolve.go` 授权可见候选清单与 CLI `askCredentialNext` 对 `helm_credential_binding_ambiguous` 的可执行 `--credential` 指引。

### Security

- 公开仓库合规收口与防回流守卫：移除仓库中误留存的内部开发过程台账（`docs/operations/`）、阶段审查与设计草稿（`docs/reviews/`、`backend/docs/reviews/`、`docs/design/`、`HELM_GATE_CLEANUP.md`）以及具体集群割接记录（`backend/deploy/instances/`、`backend/deploy/fleet-20261116/`），清洗保留规范中的本机绝对路径，并在 `.gitignore` 与 `backend/test/test_stale_contracts.py` 中新增防回流 CI 门禁。

## [0.3.76] — 2026-11-28

### Added

- 新增管理员「出站 Webhook」控制台（`WEB-07`）：在「平台管理」接入现有 `/api/admin/*` → `/v1/admin/*` 合同，支持端点列表、创建、编辑启停、删除、Secret 轮换、测试投递与投递记录查询；创建和轮换后的 Secret 仅在弹窗中展示一次，关闭即清除，列表只展示主机与 URL hash。
  - **状态与错误呈现**：投递记录归一化 Gateway 返回的字段并展示等待中、发送中、已送达、失败；尚无 HTTP 响应时响应列显示 `—`，不虚构状态码。失败按稳定错误类别映射为中文提示，同时保留 HTTP 状态，不把上游原始响应正文、完整 URL 或 Secret 写入错误消息。
  - **只读与权限边界**：演示会话仅提供空列表并禁用变更；非管理员由 Gateway 拒绝，页面展示明确的权限提示。见 [Web 控制台说明](backend/docs/DOOPS_WEBUI.md#管理员出站-webhook-页签web-07)。

### Changed

- 重构插件工作台产品形态，从「巡检脚本跑批器」升级为 **内容优先的 3 页签领域工作台（`PLG-04`）**：
  - **去除跑批壳子与内部开发术语**：清理插件页头部的 `系统 L2 插件` / `核心内置 L2+ 插件` / `skill.*` 等内部术语及前置「3 张脚本直跑预设卡 + 执行范围与控制参数 + 暂无历史巡检记录」结构；统一采用 `实时工作台` / `运维操作` / `策略与报告` 三页签布局，顶栏提供节点切换、实时采集、AI 分析与报告导出。
  - **领域专属实时工作台与首次进入自动采集**：为「GPU 算力治理」新增专属 `<GpuGovernanceWorkbench>`（4 列算力 KPI、单卡算力/显存进度条/温度/功耗/ECC 状态卡、活跃占卡进程表与疑似空闲占卡自动标注，点击卡或进程直达运维操作台）；带自声明资产目录的外部插件（如 DNS Zone / 邮件域）在「实时工作台」首屏置顶呈现受管资产目录；零 Token 且无必填凭据的只读插件在首次进入时自动执行一次实时采集，不再呈现空白历史记录框。
  - **收口侧栏冗余巡检脚本**：将 8 个与内置模块重叠的 `inspect-*` 巡检脚本调整为 `sidebar.enabled: false`（保留在自动化、目标页签与首页专项监测中），侧栏「场景与扩展」只呈现真正独立的领域工作台（GPU 算力治理、主机安全治理、外部暴露面扫描、应用挖掘与打标）及管理员按需安装的外部 `.zip` 插件（如 DNS / 邮件）。
- 清理控制台首页冗余文字提示并围绕「全网运行指挥台」重构首页工作台（`WEB-07` / `WEB-08`）：
  - **清理冗余提示与重复入口**：彻底移除首页「按使用场景精简你的工作台 / 默认兼容态 / 选择场景包」引导横幅、与左侧导航重复的「当前场景 · 已启用插件」快捷按钮条及右栏重复纯文字链接，场景与插件管理统一收口至「插件中心」。
  - **单行指挥页头、一键全网体检与均衡 4 列 KPI**：顶栏收敛为 `运行总览` + 实时状态胶囊与 **「一键全网体检」** 快捷触发（直接调度已启用的系统巡检 Skill 并自动刷新指标）；4 列 KPI 清晰区分在线节点运行形态分布（`K8s / Linux / Docker`，不再与「K8s 集群台账」口径打架）、健康与告警、全网资源水位（3 条 CPU / 内存 / 磁盘微进度条，未采样时提供「立即体检」闭环且极简模式自动回退活跃会话）与任务调度；存在异常时按需浮现可折叠的「待处理异常」聚焦区（同目标阈值告警合并实时 CPU/内存快照防重复，默认展前 3 项，健康时零占位）。
  - **高密度「实时节点工作台」与业务上下文融合**：默认提供紧凑高密度节点表并支持「列表 / 分组」视图切换（持久化），融合机器台账业务/技术栈标签与实采 CPU/内存水位，支持按类型与节点/标签/IP 搜索，行内悬停显露「AI / 终端 / 监控」快捷动作；右侧「核心资产规模」按启用模块自适应展示机器台账（含打标覆盖率与待归属提醒）、K8s 集群与命名空间、业务系统及受管网站/数据库数量；「近期动态」支持「操作审计 / 巡检记录」双视图，补齐操作人、`cluster/instance` 与全部记录直达（普通用户全局审计 403 自动默认展示可见巡检记录）。
  - **数据优先的「专项能力监测」**：`<HomePluginWidgetGrid>` 保留无硬上限分批查询与自定义显隐，全未采集时压为紧凑单行快捷进入条，已有实采数据时按严重度排序渲染实时指标卡，彻底消除大片「尚未采集巡检数据 / 暂无数据」空卡片占位。

## [0.3.75] — 2026-11-28

### Fixed

- 修复 `backend/Dockerfile` 在 `PLG-03` 剥离 `dodns`/`doemail` 为外部插件包后仍残留构建期脚本校验（`/app/skills/dodns/...`、`/app/skills/doemail/...`）导致 `doops-agent` 镜像构建失败的缺陷，并在 `backend/test/test_ci_workflow_contract.py` 增加 `backend/Dockerfile` 与 `skills/agent/` 文件存在性自动对账契约守卫，彻底杜绝构建脚本与内置 Skill 目录漂移。

## [0.3.74] — 2026-11-28

### Changed

- 升级 GitHub Actions 与 CNB 双轨 CI/CD 质量门禁、缓存加速与发布预检流程：
  - **三模块 Go 门禁与跨平台编检前置**：`.github/workflows/ci.yml` 的 `gofmt -l .` 与新增 `go vet ./...` 覆盖全部 3 个 Go 模块（`backend/agent`、`backend/gateway`、`backend/cli`），并补齐 `darwin/arm64` 与 `windows/amd64` CLI 交叉编译冒烟及全部 7 个 CI job 的 `timeout-minutes` 保护；顺手修正 `backend/cli/cli/doops/detached_test.go` 未排序 import。
  - **全链路依赖与镜像构建缓存**：Web job 接入 `pnpm store`（通过 `pnpm store path` 权威解析）与 `.next/cache` 缓存，Contract tests 接入 pip 缓存，Skill packages 接入 Docker Buildx GHA 缓存。
  - **CNB 流水线版本对齐与去重**：`.cnb.yml` 移除废弃 `master` 分支冗余流水线，消除硬编码 `pnpm@11.7.0` 漂移并改为统一读取 `package.json` `packageManager`（兼容 Alpine 无 `corepack` 回退），补齐三模块 `gofmt`、`pnpm test:dosql` 与阶段超时。
  - **只读发布预检与契约守卫**：新增 `backend/scripts/release-preflight.sh` 与 `backend/test/test_ci_workflow_contract.py`，同步更新 [backend/docs/BUILD_DEPLOY_SOP.md](backend/docs/BUILD_DEPLOY_SOP.md)。

## [0.3.73] — 2026-11-28

### Added

- 交互终端实时回显 AI 执行命令与会话工作目录对齐（`TERM-09`）：
  - **交互终端实时可见 AI 执行命令与输出**：在「AI 助手」右侧交互终端分栏与「终端 + AI 协同」双入口中默认开启「AI 回显」（支持顶栏一键开关并持久化），AI 执行的脱敏 Shell 命令在运行中于终端顶部显示实时执行状态条（支持一键跳回「执行过程」查看完整轨迹），完成后自动以边框块无损回显到 `xterm.js` 画布并保留/重建提示符与 OSC 133 锚点；严格剥离 OSC/清屏/备用屏等危险控制序列，并在用户正在打字或处于全屏程序（`vim`/`top`）时自动排队待提示符空闲后刷入，不打断人工输入。
  - **Agent PTY 会话工作目录对齐**：`doops_terminal` `open` 在当前会话的 AI 工作区目录（如 `/root/ws/<session>`）已存在时优先直接落在该目录并返回真实初始 `cwd`，使人工接管终端与 AI 会话保持同一工作目录，目录不存在或会话 ID 非法时安全回退默认 `/workspace`。

## [0.3.72] — 2026-11-28

### Added

- 完善全栈配置文件模板与环境变量权威说明（`CONF-01`）：
  - **单一权威环境变量参考与文档中心接入**：新增 [backend/docs/CONFIGURATION.md](backend/docs/CONFIGURATION.md) 并在 Web 文档中心（`/docs/configuration`）、`AGENTS.md`、`README.md` 与 `backend/docs/README.md` 建立索引，逐项写明 Gateway、Agent、Web 控制台、CLI 与内部自动注入变量的默认值、合法取值、生效机制与 fail-closed 安全边界。
  - **开箱即用配置模板与 `.gitignore` 防护**：新增 `backend/deploy/config/doops-gateway.env.example`、`backend/deploy/systemd/doops-gateway.service.example`、`backend/deploy/config/doops-agent.env.example` 与根目录 `.env.example`，补齐 `.gitignore` 对 `.env` / `.env.local` 的防误提交忽略规则（保留 `*.env.example` 模板），并优化 `backend/deploy/helm/doops-agent/values.yaml` 环境变量映射注释。
  - **源码-文档-模板自动化契约守卫**：新增 `backend/test/test_env_config_contract.py`，在 CI 中自动核对所有生产源码读取的环境变量均已收录于 `CONFIGURATION.md`、模板语法与变量名全部有据可查且零私有地址/密钥泄露。
- 增强 CLI 自动化可用性（`CLI-01`）：
  - **`doops exec --raw` / `--quiet` 纯输出模式**：默认关闭以保持交互输出兼容；开启时抑制彩色 `[TARGETING]` Banner、`[agent] ⏳ 命令后台执行中... (耗时 Xs)` 心跳进度及壳层结束文案并将 CLI 错误/调试日志导向 `stderr`，使 `stdout` 仅保留远端命令原始输出，可直接供 `jq` / `json.loads` 消费。
  - **`doops clean` 默认复用显式 `-session`**：未传 `--workspace` 时自动复用显式传入的 `-session`（显式 `--workspace` 仍优先）；既未传 `-session` 也未传 `--workspace` 时继续 fail-closed 报错拒绝，防止误删工作区。

### Fixed

- 修复 `doops push --storage gateway` 推送落盘成功后仍返回非零退出码的缺陷（`CLI-01`）：`waitForWorkspaceReady` 探测 `.doops-ready` 时原先未输出尾随换行，导致 `CallAndCapture` 追加的 `doops_shell` 终态文本 `Operation complete.` 与提交哈希拼接为 `<commit>Operation complete.` 触发提交不匹配；同步修复 `validateWorkspaceCheckoutProof` 对单个尾随 `Operation complete.` 终态行的严格剥离，并将 `doops push` 错误输出统一写入 `stderr`，在保持全部提交哈希与 manifest 校验不削弱的前提下恢复正常退出码。
- 修复 `Gateway /v1/rpc` WebSocket 建连握手遇到反代/重启瞬断返回 `502`/`503`/`504` 或连接重置时零重试直接中断流水线的问题（`CLI-01`）：仅在任何 RPC/tool 尚未发出的幂等握手阶段对 `502`/`503`/`504`（每次重试显式关闭 `resp.Body`）与瞬态 EOF/连接重置执行有界指数退避重试（5 次尝试、总退避窗口约 4.5s）；`400`/`401`/`403`/`404`/`409`/`500` 等非瞬态错误保持零重试直接返回真实状态码，且绝不重放已发出的远端调用。

## [0.3.71] — 2026-11-28

### Changed

- 完成 **真插件化架构解耦与外部全栈插件底座升级（`PLG-03`）**，将 DNS（`dodns`）与 Email（`doemail`）彻底剥离出 DoOps 核心二进制、Agent 基础镜像与核心前端，升级 DoOps Core 通用零 DDL 插件原语使任意外部领域插件免改内核代码即装即用、卸载即清：
  - **零 DDL 声明式插件资产目录（`catalog_schemas[]`）**：`plugin.yaml` 新增 `catalog_schemas[]`（支持 `domain`/`host`/`ip`/`port`/`label`/`enum` 字段强校验，严禁含 `secret`/`password`/`token`/`key` 等敏感命名键），复用 `inventory_resource_catalog` 以 `kind = "plugin:<slug>:<key>"` 动态读写；核心资产目录彻底移除硬编码的 `dns_zone` / `mail_domain`，系统插件执行时自动注入 `DOOPS_PLUGIN_*` 环境变量，前端 `<InlineCatalogManager>` 完全按 `manifest.catalog_schemas` 动态渲染表单与卡片。
  - **插件自带独立 MCP Server（`mcp_server`）与按插件工具隔离**：`plugin.yaml` 新增 `mcp_server` 声明（支持 `${SKILL_DIR}/<rel>` 相对脚本路径，强阻断内核 `doops`/`dosql` 抢占、`sh`/`bash` 命令与路径逃逸），管理员安装、启停或卸载系统插件时由 Gateway 自动在 `platform_mcp_servers` 完成注册、开关同步与清理；Agent 侧安全展开 `${SKILL_DIR}` 并经 `customSyncedMCPToolsForServer(skill)` 将外部插件 `apply` 会话严格隔离至「自身 MCP + 受审计 `Bash`」，`doagent_tool_evidence.go` 同步支持外部插件 MCP 完成与失败证据判定。
  - **插件中心 `.zip` 一键安装/卸载与 `plugins/dodns/`、`plugins/doemail/` 独立插件包**：后端 `GET /v1/plugins` 新增 `builtin` 与 `can_delete` 标记（核心 12 个内置 L2 Skill 受 `isBuiltinSystemSkill` 保护不可删，外部安装的平台插件可由管理员完整卸载并自动清理 `platform_plugin_overrides` 与伴生 MCP）；「插件中心」新增 **「安装插件包 (.zip)」** 与 **「卸载」** 交互；删除内核中的 `dns_mcp*.go`、`mail_mcp*.go`、`skills_builtin/{dns,mail}-governance` 与 `skills/agent/{dodns,doemail}`，改为自包含独立插件包 `plugins/dodns/`（Python stdio MCP）、`plugins/doemail/`（Node stdio MCP）与打包脚本 `plugins/package-plugin.sh`。

## [0.3.70] — 2026-11-28

### Fixed

- 修复 MySQL 后端下资产监控时序详情接口 `GET /v1/assets/monitor`（含 K8s Pod `origin=k8s_top` 等多序列资产）系统性返回 `503 asset_monitor_unavailable` 及前端误报 Agent 离线的问题：
  - **Gateway 时序读取游标冲突修复与诊断日志**：`readAssetMonitor` 在读取 `asset_monitor_series` 后先完整收集序列元数据并显式关闭游标，再逐条执行 `readMonitorSeries`（同时在 `readMonitorSeries` 内先关闭样本游标再查询规则与告警），消除 `go-sql-driver/mysql` 同事务嵌套游标导致的 `driver: bad connection`；`HandleAssetMonitor` 对未归类内部错误补齐服务端错误日志，不再静默吞掉根因；
  - **前端 503 错误精准分流**：`/api/assets/monitor` 代理与 `AgentMonitor` 按错误码区分 `target_offline`、`container_runtime_unavailable` 与 `asset_monitor_unavailable`，不再把 Gateway 监控存储异常笼统提示为「目标 Agent 离线」。
- 修复控制台 `?view=admin` 深链静默回落首页的问题：`lib/console-url.ts` `VALID_VIEWS` 补齐 `"admin"` 并支持 `?view=admin&tab=<adminTab>` 解析，`ConsoleShell` 对平台管理员自动以 `replace` 跳转至 `/console/admin`（保留运行时参数与页签），对非管理员展示明确无权限提示与「返回首页」入口。
- 修复「机器台账」大列表一次全量渲染无分页的问题：新增客户端分页控件（默认每页 50 条，支持切换 20 / 50 / 100 / 200 条、页码跳转与详情返回恢复页码），并改为按当前可见页懒加载主机诊断样本，避免数百至上千台机器时 DOM 与并发请求过载。
- 优化「审计记录」分页状态提示与精确翻页判定：改为每次按 `PAGE_SIZE + 1` 探测下一页，在列表顶部与底部明确区分「已加载全部 N 条匹配记录（无更多数据）」与「还有更早记录（含加载入口）」，消除「每页 50 条，已加载 20 条」时的歧义。

## [0.3.69] — 2026-11-28

### Changed

- 调整 Gateway Agent 注册默认策略为**默认开放注册并允许未登记目标下发模型与受管凭据**（`AUTH-01`），打通新节点与本地开发 Agent 免预签发密钥的接入链路，同时保留可按需开启的严格密钥开关：
  - **默认开放与已登记目标保护**：不传开关时，`doops-gateway serve` 默认允许尚未确认过 enrollment token 的新 target 直接以 `cluster/instance` 接入并正常使用模型与受管凭据；已确认过 enrollment token 的存量 target 仍强制校验其专属密钥（无密钥或错误/跨目标密钥继续返回 `401 agent_enrollment_auth_failed`），防止生产节点被顶替。
  - **显式严格开关与部署脚本对齐**：新增 `DOOPS_REQUIRE_AGENT_ENROLLMENT=1` / `-require-agent-enrollment` 开启全量强制注册密钥校验，以及 `DOOPS_REQUIRE_ENROLLED_CREDENTIAL_DELIVERY=1` / `-require-enrolled-credential-delivery` 单独收紧凭据下发门禁（同时兼容旧开关 `DOOPS_ALLOW_OPEN_AGENT_REGISTRATION` / `DOOPS_ALLOW_UNENROLLED_CREDENTIAL_DELIVERY`，冲突参数或非法开关值 fail-closed 启动拒绝）；同步更新 `backend/scripts/deploy-gateway.sh`、`doops targets` 提示文案及全部权威文档。

## [0.3.68] — 2026-11-28

### Added

- Gateway 审计记录支持 **File-First 文档化存储**（`DOOPS_AUDIT_STORAGE=file`，零数据库 Schema 变更，兼容 SQLite 与 MySQL 5.7/8.0/8.4）：
  - **正文外置 + 每日文档落盘**：开启后自动将普通操作的大体积 `tail` 输出原子写入 `<DOOPS_GATEWAY_DATA_DIR>/audit/docs/YYYY-MM-DD/audit_<id>.txt`（`0600`），数据库 `audit_events.tail` 仅存约 100 字节的 `$audit_doc` 指针（保留 `agent:upgrade` 与维护回执内联）；同时每条终态审计记录实时追加为完整结构化 JSONL 文档至 `<DOOPS_GATEWAY_DATA_DIR>/audit/records/YYYY-MM-DD.jsonl`（启动与写入均 fail-closed）。
  - **透明回读与热冷无缝衔接**：`ListAuditFiltered`（Web 控制台「审计记录」、`GET /v1/audit` 与 CLI `audit list`）自动从本地文档还原 `tail` 正文，并在热库仅保留 24 小时轻量索引并清理后无缝回退读取本地历史 JSONL 文档（完整支持全部筛选与分页条件）。
  - **归档与分级回收增强**：`doops-gateway audit export` 导出时自动还原 `$audit_doc` 正文、在清理前幂等补齐事务内提交的审计行到本地文档层，清理后自动删除已归档单条 `tail` 文件，并新增 `-keep-doc-days` 自动清理过期本地审计文档。
- 升级全栈声明式能力插件底座（L2+，`CAP-01`）并内置整合三大 DoSuite 核心能力插件（`CAP-03`/`CAP-04`/`CAP-06`）、平台级根因评分与正式报告导出（`CAP-08`）、全量 24 Skill 产品设计矩阵与「机器部署分析与自动打标」（`CAP-10`/`CAP-11`）：
  - **L2+ 声明式插件底座与终端联动升级**：扩展 `plugin.yaml`（向后兼容 `doops.sh/v1alpha1`，继续严禁 Q3 自由文本 `text` 输入）建立通用声明式资产目录注入注册表（`plugin_catalog_inputs.go`，`inventory_resource_catalog` 零 DDL 扩展 `dns_zone` / `mail_domain` 并统一支持 `website_urls` / `website_domains` / `dns_zones` / `mail_domains` / `database_refs` / `image_refs` 仅向系统 Skill 单次批量注入，彻底消除按 Skill 硬编码胶水）、`capabilities.companion_agent_skill`、`ui.views` 新增 `resource_table` 与 `findings_list`、`ui.actions` 就地操作台支持「终端分栏协同」与 `<AgentRunOutput>` 命令块「填入终端」联动；`ask --apply` 同步开放受审计与策略约束的 `Bash` 工具并与交互终端共享工作区（Helm/网站/数据库仍严格保留结构化 MCP 变更证明，伴生运维 Skill 如 `dodns`/`doemail` 支持受审计 Bash 变更证据）；重设计首页 L2+ 卡片架构为无硬上限截断的可插拔 `<HomePluginWidgetGrid>`（后端 `/v1/monitor/metrics/latest` 支持 `?pairs=<skill>:<key>` 按对无饥饿查询，单批上限 64 对 / 24 Skill / 96 Key，前端自动分批并发拉取并支持分类筛选、自定义显示隐藏与展开收起）。
  - **受管 Opaque 凭据私有运行时物化与内置三大能力插件**：复用既有 `doops_credential_materialize`/`doops_credential_cleanup` 私有通道新增 `RuntimeEnvOnly`（`runtime-opaque`）一次性 `0600` 运行时凭据文件物化与退出覆写粉碎机制，使 AliDNS 等 API 类 `opaqueSecret` 凭据可直接通过 L2 `credential_ref` 安全注入（零明文入参/提示词/审计/工作区，兼容 Linux/Docker/K8s）；内置「DNS 基础设施治理（`dns-governance` + `skills/agent/dodns/`，零 `dig` 依赖纯 Python DNS Wire 协议 + 受管 AliDNS 运行时文件读取）」、「外部暴露面扫描（`attack-surface-scan` + `skills/agent/dosecurity/`，含 `.git/HEAD`、严格 `2xx` 与抗 HTML/SPA 误报守卫、零正文回显与脱敏版 DoSecurity 契约校验器 `dosecurity_contract.mjs`）」与「邮件服务治理（`mail-governance` + `skills/agent/doemail/`，仅从主干安全抽取、零明文密码、`passwordSecretRef` 强制校验）」；同步清理 `skills/agent/dosql/config/` 历史私有示例元数据并修复 `dosql-agent.test.mjs` 在非 ASCII 路径下的 URL 解码缺陷。
  - **平台级根因归并封顶评分与管理级正式报告导出**：新增纯函数评分引擎（`lib/inspection-scoring.ts`）与单文件自包含中文 HTML / 打印 PDF 报告渲染器（`lib/formal-inspection-report.ts`），支持同根因扣分封顶、非生产封顶、覆盖缺口诚实标注与敏感字段导出前质量审计，挂载至全部 `<SkillPluginHost>` 插件工作台与「自动化」产物报告工具栏。
  - **全量 24 个 Skill 产品设计体系、内置「机器部署分析与自动打标」与 14/14 系统 Skill 全面 L2+ 插件化（`CAP-10`/`CAP-11`）**：新增权威产品设计矩阵 `backend/docs/design/SKILL_PRODUCT_DESIGN_MATRIX.md`（覆盖 14 个平台内置巡检/发现/治理 Skill、9 个 Agent 侧运维 Skill 与 1 个操作员 CLI Skill 的信息架构、页面视图、资源表、交互动作、凭据与终端联动规范）；`plugin.yaml` 新增 `plugin.opt_in: true` 按需启用语义（「插件中心」展示「按需启用 / 按需未启用」标记，各场景默认关闭、管理员一键按需挂载且不阻断 AI 助手与 CLI）；新增内置 L2+ Skill `machine-workload-discovery`（零 Token 纯 Python + `/proc` 兜底交叉核验操作系统、MySQL/PostgreSQL/Redis/MongoDB/ES 等数据库及版本、Java/Python/PHP/Node/Go/.NET/Ruby 运行时及版本、Nginx/中间件及 JAR/`package.json`/`composer.json`/`wp-includes/version.php`/`pyproject.toml` 业务应用指纹，严禁读取 `.env` 等敏感配置并自动产出符合 `inventory_machine_tags` 校验规范的 `suggested_tags[]`，并在 `<SkillPluginHost>` 内置 `<MachineTagSyncCard>` 支持平台管理员预览差异后经受审计 `POST /api/assets/machines` 一键合并同步至机器台账）；同步为其余 8 个基础/专项系统 Skill 补齐 `plugin.yaml`、升级 `gpu-governance` 与 `host-security` 至 L2+，并将 `mail-governance` 设为按需插件（`opt_in: true`、不上首页、不预推每小时定时计划）。
  - **前后端资产目录闭环、批量主机部署挖掘打标与 DoDNS / DoEmail 原生结构化 MCP 通道（`CAP-02`/`CAP-05`/`CAP-07`）**：
    - 前端在 `<SkillPluginHost>` 内嵌声明式 `<InlineCatalogManager>`（当插件声明 `dns_zones` / `mail_domains` 时自动呈现，复用 `inventory_resource_catalog` 零新增侧栏菜单，支持就地登记/编辑/移除 DNS Zone 与邮件域并绑定目标 Agent，实时馈入 `DOOPS_CATALOG_DNS_ZONES` / `DOOPS_CATALOG_MAIL_DOMAINS`，同步覆盖 Demo 模式）；「机器台账」新增「批量部署挖掘与打标」（`<MachineBatchTagPanel>`），对当前筛选的在线机器一次执行 `machine-workload-discovery` 并按机预览标签差异与 20 标签上限门禁，由平台管理员经受审计乐观锁接口批量合并写入 CMDB 标签。
    - 后端将 `doagent_tools.go`、`doagent_tool_binding.go`、`doagent_tool_attestation.go`、`doagent_tool_evidence.go` 收口至统一声明式能力规格表（`builtinCapabilityToolSpecs` 与 `structuredDoopsMutationSpecs`，未声明或含空白的 Skill 严格 fail-closed 零写工具）；在 `doops` MCP 域新增原生结构化工具 `mcp_doops_dns_read` / `mcp_doops_dns`（支持纯 Python Wire 查询、开放递归检测、Zone 渲染/校验、记录增改删带时间戳备份 + SOA 递增 + `named-checkzone` + `rndc reload` + **校验或重载失败自动还原备份**、AliDNS `runtime-opaque` 同步，严禁路径逃逸与内联密钥）与 `mcp_doops_mail_read` / `mcp_doops_mail`（支持 DNS 规划评估、多语言开发者接入指南、K8s 巡检规划、账号/监听计划与工作区清单校验，严格拒收任何明文密码/令牌并强制 `password_secret_ref` Secret URI），接入统一运行时 attestation 签证与 `dns-governance`/`mail-governance` 插件。

### Changed

- 彻底合并控制台「自动化」与「智能巡检」为单一三页签工作台（`AUTO-02`，零数据库 Schema 变更）：
  - **消除跨页面与列表内重复配置**：侧栏移除重复的「智能巡检」入口（同步更新 `plugin_catalog.go` 与 `lib/plugins/builtin-catalog.json`，将 `doops.inspection` 聚焦为「态势感知与监控」、`doops.automation` 升级为「自动化与巡检」并纳入 `app-delivery-web` 预设，同时 100% 兼容旧 `?view=assets&area=inspection` 书签与跨页跳转）；删除冗余包装组件，全站只保留一套定时任务配置表单与即时执行入口，并在「定时任务」页签严格只展示已配置的定时任务（不再混入零散手动即时巡检卡片，解决 `(2)` 与 `5 个任务` 重复冲突）。
  - **清晰三页签与去内部黑话**：「自动化」（`?view=console&tab=tasks[&sub=schedules|runs|bg][&run=<id>]`）收口为「定时任务」「执行记录」「一次性后台执行」三张页签——移除晦涩的「按任务分组 / 全部批次」切换与「批次」术语，「执行记录」按时间倒序展示全部定时调度、即时执行与异常复检记录并支持按来源/状态/目标筛选及原地查看动态产物报告。
  - **修正一次性后台执行徽标语义**：页签更名为「一次性后台执行」并补充 `doops exec --bg` 场景说明，仅在当前目标确实存在运行中命令（`running > 0`）时高亮显示「运行中 N」，消除已结束历史记录在页签上显示 `(1)` 带来的误解。

## [0.3.67] — 2026-11-28

### Fixed

- 补齐 `audit export` 清理路径的 `affected_rows_manifest.json` 登记并完成正式发布。

## [0.3.66] — 2026-11-28

### Fixed

- 还原非改动文件的 Go 1.25 `gofmt` 对齐以完成发布。

## [0.3.65] — 2026-11-28

### Fixed

- 补齐 `audit export` 与 `store backup` Go 源码格式（`gofmt`）以发布完整制品。

## [0.3.64] — 2026-11-28

### Added

- Gateway 新增 `doops-gateway audit export` 与 `doops-gateway store backup` 一体化导出、归档备份与存储空间回收能力（原生兼容 SQLite 与 MySQL 5.7/8.0/8.4，配合宿主 `systemd` timer 可零外部依赖实现定时导出与空间释放）：
  - **`doops-gateway audit export`**：按主键游标恒定内存流式导出 `audit_events`（附带 `agent_resource_audit` 关联元数据）及可选终态 `platform_events` 为 `0600` `.jsonl.gz` 与 `.sha256`；支持通过现有 `DOOPS_COS_*` 自动 S3 Multipart 分片上传并强制 `HeadObject` 字节数校验；`-purge` 严格 fail-closed（仅在本地与 COS 校验全部通过后按 `id <= max_id` 5,000 行/批清理并写入含归档摘要与 COS 键的 `audit:purge` 回执，MySQL 侧强制 `-confirm-database` 防误删）；`-reclaim` 执行 `OPTIMIZE TABLE`（MySQL）或 `VACUUM`（SQLite）将释放页真正归还磁盘，支持 `-keep-local` 与 `-keep-cos-days` 自动轮转；
  - **`doops-gateway store backup`**：在单次 `REPEATABLE READ` 只读快照事务内导出全部基表（自动跳过 MySQL 5.7 虚拟生成列）并与 `DOOPS_GATEWAY_DATA_DIR/{skills,artifacts}` 成对打包校验，支持 COS 分片上传校验与本地/远程过期副本自动轮转；
  - **`doops-gateway audit purge -reclaim`**：支持在清理完成后即时回收表空间。

### Fixed

- 修复 `audit_purge.go` 的 `drainAuditTx` 在批量清理中每轮先调用无界 `deleteCompletedAuditSQLFor` 导致百万级 `audit_events` 表在单事务内全表删除与锁争用的问题，改为优先按 `AuditPurgeBatchSize`（5,000 行）分批清理普通审计行、排空后再清理符合证据保护条件的 `agent:upgrade` 记录。
- 修复 `backend/scripts/deploy-gateway.sh` 在 `DOOPS_GATEWAY_STORE=mysql` 部署模式下仍强校验旧 SQLite 文件存在且非空的问题（MySQL 模式改为校验 `DOOPS_GATEWAY_DATA_DIR`），并在发布成功后自动保留最近 5 个回滚二进制以防止 `/usr/local/bin` 持续膨胀。

## [0.3.63] — 2026-11-28

### Changed

- 整合控制台「资产台账」「资源监控」「Agent 概览」与侧栏导航分组，消除「Agent 资产 / Agent 监控 / 台账与监控」功能重叠与监控数据双轨漂移（`MON-03`）：
  - **统一「资源监控」中心（`?view=assets&area=monitor`）**：将原隐藏在态势感知第三页签的全网「系统资源监控」与原「Agent 监控」整合为双页签中心（「全网资源总览」+「单目标时序与告警」），修复全网「立即全量采集」未传 Skill 列表导致空运行失败的问题并新增「仅看异常 / 离线」筛选与告警/详情抽屉精准下钻定位；支持离线机器详情直达历史监控且不中断当前工作区会话、顶栏切换目标与监控页联动不踢出离线目标、统一态势/运行监控/机器台账返回面包屑；态势感知回归「全局态势总览」「业务→集群→机器拓扑」两张纯态势页签；清理 `AssetMonitorPanel` 死代码并补齐原生采集方式中文标签；保留 `?view=console&tab=monitor` 旧书签兼容。
  - **「Agent 资产」收口进「Agent 概览」**：目标工作区的「Agent 概览」改为三页签（「运行概览」「资源对账清单」「台账分配范围」，支持 `?view=console&sub=manifest|workspace` URL 持久化），原「Agent 资产」不再单独占用一级菜单，保留 `?view=console&tab=assets` 旧书签兼容（即使 `doops.cmdb` 停用仍可访问 Core Shell 的「资源对账清单」），并移除未使用的旧 `?view=assets&area=scope` 路由；平台管理「Agent管理」聚焦跨 Agent 分配范围维护。
  - **正交侧栏分组与「Agent 运行监控」命名**：左侧导航重组为「导航 / 目标运维 / 资产台账 / 监控与巡检 / 场景与扩展 / 发布部署 / 平台管理」，将原「平台监控」更名为「Agent 运行监控」（保留 `?view=assets&area=board` 路由与隧道/并发/调用/Token 定位），将「插件中心」归入「场景与扩展」并与 L2 声明式插件同组；同步 `plugin_catalog.go` 与 `lib/plugins/builtin-catalog.json`（保持 11 项 Core Shell 与 8 个 L1 插件 ID 不变）。
  - **补齐原生采样双向同步、主机快照去重与零在线目标可访问性**：Gateway `POST /v1/assets/monitor` `action=collect` 在落盘 `asset_monitor_samples` 的同一事务内自动将 `host`（附带 CMDB 标签、容量回退与高水位状态）/ `apps` / `containers` / `k8s_pods`（归类至 `app` 避免虚增 K8s 集群数）采样点桥接写入 `monitor_resource_snapshots`，并在 `BuildMonitorOverview` 对同目标 Skill-First 与原生主机快照按时间去重杜绝容量双倍计数；解除控制台在无在线 Agent 时对平台级台账、态势感知、资源监控、智能巡检、Agent 运行监控与插件中心的误拦截（仅「发布工作负载」与「升级 Agent」依赖在线目标）。

## [0.3.62] — 2026-11-28

### Added

- 控制台上线**终端双模式联动与 AI 助手「左对话 + 右执行终端」人机协作工作台**（`TERM-08`）：
  - **Agent 与 BFF 命令白盒化投影**：`publicDoagentUINotification` 在严守 `rawInput`/`rawOutput` 与凭据隔离的前提下，安全提取经 `redactDoagentUIText` 脱敏的 `displayCommand`、`displaySummary`、`cwd` 与 `exitCode`，BFF 实时流与历史水合统一映射为 `shell.execute` / `filesystem.*` 语义键及耗时 `timing`，在对话与历史会话中直接呈现 Agent 执行过的命令与退出状态；
  - **AI 助手可拖拽双栏人机协作**：顶栏新增「终端」开关，原地展开右侧分栏并提供「执行过程」（平铺终端风格实时镜像 Agent 命令与输出、支持「在终端重跑」）与「交互终端」（共享同一会话 PTY、支持 AI 命令原地填入/安全运行及一键「← 发给 AI」将手工操作结果回传左侧对话）；
  - **终端页双模式与极简顶栏**：合并冗余顶栏为单行控件并隐藏空终端占位条；新增「提示命令 | 派给 AI」模式切换及 `@ai` / `##` 速通前缀与 `⌘I` 双出口提交，支持直接拍给右侧 AI 助手自主排查执行，分栏支持拖拽调节宽度。

## [0.3.61] — 2026-11-28

### Changed

- 收敛「目标运维 → 自动化」与「台账与监控 → 智能巡检」功能定位并打通定时任务历史执行记录（`AUTO-01`，零数据库 Schema 变更，兼容 SQLite 与 MySQL 5.7/8.4）：
  - **Gateway 运行记录按目标精确过滤**：`GET /v1/monitor/runs` 新增成对可选参数 `cluster` 与 `instance`（校验目标标识与目标授权，非授权返回 `403 monitor_target_forbidden`，非法/缺项返回 `400 invalid_monitor_target`），基于 `monitor_run_items` 精确筛选命中目标的执行批次并返回 `target_filtered: true`；
  - **自动化升级为统一任务执行器**：默认进入「定时任务与记录」页签（消除默认落入空「后台任务」看不到定时执行记录的问题），在同一视图内融合定时任务配置（支持仅当前目标、多目标勾选与全部在线目标）与按任务分组的历史执行记录、近期状态轨及原地产物详情（多目标批次支持聚焦当前目标，停用巡检插件仍完全可用）；第二页签「后台命令」聚焦一次性 `exec --bg` 长时命令并补充空态引导；
  - **智能巡检收敛为单页巡检策略工作台**：移除冗余的独立「定时计划」页签，与「自动化」共用同一套任务/策略编辑器、执行历史列表与动态产物详情组件，巡检策略底层统一交由自动化执行器按周期调度并支持一键跳转「自动化」执行器展开对应任务历史。
- 优化 Web 控制台「AI 助手」与「凭据」使用逻辑并移除 AI 助手代码模式（`WEB-06`，纯前端改动，完整保留 Gateway 加密与四步安全生命周期）：
  - **AI 助手与发布工作负载移除代码模式**：向 `<AgentWorkspace>` 传入 `allowedModes={["work"]}` 且不再暴露 `codeWorkspace`，消除空态与对话顶栏的「工作 / 代码」切换与代码工作台入口，保留对话时间线及工作区成果列表与下载能力；
  - **AI 助手 ↔ 凭据双向闭环**：顶栏新增懒加载「凭据」状态下拉菜单（仅展示当前目标可用凭据元数据并置顶 `modelProvider` 绑定状态），缺模型或模型连接不可用时顶部展示内联提醒与「配置模型凭据 / 重新检查连接」快捷操作；从 AI 助手跳转凭据页自动预筛选并带返回横幅，激活 `modelProvider` 后点击「返回 AI 助手并重连」自动重连载入新模型；
  - **凭据管理结构化表单与四步阶段引导**：新增 6 类凭据类型筛选条、每行四步阶段徽章与推荐动作高亮（创建 → 自动打开写入 → 自动引导绑定 → 自动打开验证 → 激活）、6 类结构化写入表单（含模型服务商预设、密码掩码与提交/关闭即清空，保留「切换到高级 JSON」入口），且 `modelProvider` 绑定自动隐藏无关的 Kubernetes RBAC `Secret namespace` 输入项。
- 移除交互终端单次 AI 链路的前端与服务端文本自动脱敏（`TERM-07`）：用户提问、右键选中片段、有界历史命令上下文及 `terminal:ai` 审计摘要均原样透传（移除 `lib/terminal-redact.ts` 及 `scrubTerminalAIAuditSummary`），如需文本脱敏后续独立立项设计；Gateway 托管 `modelProvider` 凭据本身的内存清零与上游错误隔离保持不变。
- 目标清单按当前连接确认版本（`RES-01`）：Agent 首次写盘失败后可重试相同版本，离线目标保留上次运行模式和 Kubernetes 可达性；机器、业务部署、网站、数据库与凭据按实际绑定对账，执行审计使用 `credential/<name>` 等资源引用；旧库升级前可用 `backend/docs/migrations/agent_status_capabilities.*.sql` 检查所需能力字段。

### Performance

- 深度优化 Gateway MySQL 后端公网 RDS 运行态性能与连接稳定性：
  - **消除 3× 公网往返并加固连接池**：在 `utf8mb4` 且服务端未开启 `NO_BACKSLASH_ESCAPES` 时自动启用驱动 `InterpolateParams=true`（支持通过 DSN `interpolateParams=false` 显式关闭），将每次单条 SQL 由 `PREPARE+EXECUTE+CLOSE` 3 次公网 RTT 降至 1 次；新增 `CheckConnLiveness=true`、`ConnMaxLifetime=30m` 与默认 `readTimeout/writeTimeout=60s`，消除长连接被云 NAT 静默断开导致的假死超时。
  - **消除高频热路径 N+1 写放大与行锁争用**：新增双引擎通用 `gatewayUpsertBatchSQL`，将 `storeObservationEpoch`（每轮数百个观测资源由 N 次串行 UPSERT 合并为 150 行/批，显著缩短 `agent_status FOR UPDATE` 持锁时间并根治大集群 `target resource sync` 超时）、`TouchAgentsContext`（MySQL 侧按 `(cluster, instance)` 确定性排序后单条 `UPDATE ... CASE` 批量刷写所有在线节点心跳）、`inspection_metric_points`（200 行/批多行 `INSERT`）与 `cluster_inventory_namespaces`（100 行/批）全部批量化；缓存已就绪的 `agentResourceSyncReady`，避免每 30 秒重复扫描 `information_schema.tables`。

### Fixed

- 修复 MySQL 后端下 `enqueuePlatformEventTx` 在 `SELECT webhook_endpoints` 游标未关闭时同事务并发 `INSERT webhook_deliveries` 触发 `commands out of sync` / `driver: bad connection` 的隐患（改为先收敛关闭游标再批量入队）。
- 统一补齐全链路按 UTF-8 rune 边界安全截断与 `U+FFFD` 归一化（`truncateUTF8Bytes` / `normalizeUTF8ForStore`），覆盖 `execution_records`、巡检产物与证据预览、交互终端 `cwd` 与 DoSql 日志/错误截断，根除历史按字节截断中文导致 MySQL `utf8mb4` 报 `Error 1366` 的风险。
- 修复交互终端两处线上复测捕获的交互边界问题（`TERM-06`）：
  - 修正分栏右侧 `AgentExecBar` 空态早退分支顺序，经纯函数 `agentExecBarDisplayMode` 保证在无建议命令且未展开手动执行区时彻底隐藏冗余「执行命令」按钮；
  - 对齐中文提问引导词规则（`hasZhLead && cjkCount >= 4 && shellScore === 0`），使夹带长 URL / 连接串 / 路径的中文自然语言提问（如 `为什么连不上 mysql://... 查一下端口`）在自动识别模式下无需手动加 `#` 也能直走单次 AI。

## [0.3.60] — 2026-11-27

### Fixed

- 修复 `TestGatewayMySQLCopyCommandMovesDataDirs` 在内置 Skill 数量扩展至 10 个后硬编码 `skill_rows=8` 及 `TestMySQL57GatewayEndToEnd` 管理员令牌 ID 遗漏导致的 CI 门禁失败。

## [0.3.59] — 2026-11-27

### Fixed

- 修复 Gateway 在 MySQL 5.7 后端运行期查询机器资产列表、资产拓扑与资产看板返回 `503` 及远程云 RDS 突发心跳超时的问题（`INT-110`）：
  - `gatewayJSONOrderedArraySQL` 改为 `COALESCE(CAST(JSON_ARRAYAGG(...) AS CHAR), '[]')`，规避 MySQL 5.7 相关标量子查询在 0 匹配行时 `COALESCE(JSON_ARRAYAGG(...), JSON_ARRAY())` 误返回 `NULL` 导致 `listInventoryMachines` 扫描报错的引擎缺陷，彻底恢复 `/v1/assets/machines`、`/v1/assets/topology`、`/v1/assets/dashboard` 与 `/v1/assets/coverage`；
  - 将 MySQL 连接池上限由 `8/4` 调整为 `24/8` 并将批量心跳落库超时由 `2s` 调整为 `5s`，消除多 Agent 并发巡检与资源同步高峰期的远程 RDS 连接池排队超时。

### Added

- 控制台与 Gateway 上线**L2 声明式 `plugin.yaml` 全栈热插拔与首批场景插件（Phase 2，`PLG-02`）**：
  - **Gateway `plugin.yaml` 严格解析与隔离**：在 `platform_skills` 新增 `ui_manifest_json`/`ui_manifest_error` 并在 `monitor_schedules` 新增 `inputs_json`（SQLite/MySQL 双库一致 + 运行期幂等补列）；使用 `gopkg.in/yaml.v3` `KnownFields(true)` 强校验 `doops.sh/v1alpha1` 清单（严禁自由文本 `text` 输入、原子拒绝非法上传、磁盘改动按 SHA-256 自动重解析），并在 `syncOneSkillToAgent` 下发前显式剥离 `plugin.yaml`；系统 L2 纳入场景默认集与平台级开关，个人自定义 L2 仅对所有者本人（`owner_is_me`）挂载至侧栏。
  - **L2 受控输入与全集群指标聚合**：`POST /v1/monitor/runs` 与定时计划支持单 Skill 强校验 `inputs`（`number`/`boolean`/`select`/`credential_ref`），经受审计 `DOOPS_INPUT_<KEY>`（`shellSingleQuote` + 脱敏）注入脚本或 `<<DOOPS_INPUTS>>` 注入 AI 提示词；`credential_ref` 失败关闭校验活跃状态、已发布版本与逐目标授权，绝不传递凭据明文；新增 `GET /v1/monitor/metrics/latest`（及 Web BFF `/api/monitor/metrics/latest`）按授权目标单次批量聚合最新指标。
  - **首批 2 个内置 L2 场景插件与 `<SkillPluginHost>`**：内置「GPU 算力治理（`gpu-governance`）」与「主机安全治理（`host-security`）」两个真实可运行 L2 Skill 插件；前端新增 `next/dynamic` 懒加载 `<SkillPluginHost>`，支持左侧「场景扩展」（`?view=plugin&plugin=skill.<slug>`）、目标场景页签（`plugin:skill.<slug>`）、首页 L2 聚合指标卡（上限 6 张，8s 超时独立降级）、一键创建推荐定时计划，以及缺失指标诚实提示「本次运行未输出」绝不伪造 `0`。

## [0.3.58] — 2026-11-27

### Fixed

- 修复 Gateway SQLite → MySQL 割接与运行期审计写入遇到非合法 UTF-8 字节（如历史按字节截断的多字节中文或远端非 UTF-8 命令输出）在 MySQL `STRICT_ALL_TABLES` + `utf8mb4` 下触发 `Error 1366` 失败的问题（`INT-109`）：
  - `store mysql-copy` 会话显式开启 `STRICT_ALL_TABLES` 与 `NO_AUTO_VALUE_ON_ZERO`，对非主键 SQLite `TEXT` 列中的非法 UTF-8 字节按 Unicode `U+FFFD` 规范化后写入与回读校验，并在标准输出显式打印 `utf8-normalized: cells=<N> tables=<...>`；主键 `TEXT` 含非法 UTF-8 仍以 `mysql_copy_invalid_utf8_primary_key` 失败关闭，`BLOB` 列保持逐字节无损；
  - 运行期 `auditTailBuffer.String()`、`StartAudit` 与 `FinishAudit` 同步对 `command_summary`/`error`/`tail` 执行 `U+FFFD` UTF-8 规范化，防止 MySQL 后端运行期因命令二进制或非 UTF-8 输出导致审计落盘失败。
- 修复「AI 助手」历史会话无法列出、切换为空白、刷新/重启/重新登录后丢失以及 24 小时工作区 GC 误删持久化对话记录的问题（`HIST-01`），严格遵循「会话存在 Agent、Gateway 仅做鉴权与转发通道」架构边界：
  - **Agent 侧历史读取与会话列表**（`doops_agent_prompt` `mode=history` / `mode=sessions`，协议版本 `doops.sh/agent-history/v1`）：移除 `handleAgentHistoryWS` 对 2 小时进程内 `sessionMap` 的前置门槛与双重包装、改用脱敏不截断（单字段 128 KiB 前缀上限 + 响应总大小 1 MiB 尾部窗口）并自动剥离内部 `system` 提示与 DoOps 注入上下文；当 `do-agent` SQLite 缺失记录时自动回退读取 `<workspaceRoot>/<sid>/.agent/sessions/<sid>/messages.json`；新增 `mode=sessions` 扫描持久化和活跃会话生成脱敏标题、预览、轮次与时间戳，并将 `mode=history`/`mode=sessions` 映射为并发只读 `info` 审计动作、未识别 `mode` 失败关闭；`session/new` 为非 JSON 对话显式传 `hidden=false`，且 24 小时工作区 GC 与 `doops_clean_workspace` 清理工作区文件时保留 `.agent/sessions/` 30 天。
  - **Web BFF 冷启动历史水合与控制台「历史会话」**：`authorizedAgentSession` 首次打开声明 `history_schema` 的目标会话时（含 30 分钟缓存淘汰、Web 重启或重新登录换令牌）自动拉取 `mode=history` 并投影为合法 `@agent-cloud/agent-ui` 时间线快照，支持直接续聊且历史读取失败时失败关闭；新增 `GET /api/agent-sessions?view=list` 并在「历史会话」下拉展示真实问题摘要、会话 ID、轮次与时间（兼容旧版 Agent 自动回退 `action=ask` 审计并提示升级），同时在工作区「成果」面板过滤 `.agent/` 内部文件。

## [0.3.57] — 2026-11-27

### Fixed

- 修复 Web 控制台在「AI 助手」与网关/控制台短暂重启时的两处异常体验：
  - 工作区成果读取改为仅在会话处于 `connected` 状态时触发，抑制执行中与中断态瞬时失败，并在连接恢复、点击「重新检查连接」或点击「成果读取失败」按钮时自动重试，避免红色「成果读取失败」长期残留；
  - `lib/client.ts` 与 `lib/assets.ts` 的响应解析改用安全 JSON 读取，面对反代或服务滚动重启返回的 HTML `502/503/504` 页面时统一提示中文可用性说明，不再弹出原始 `Unexpected token '<', "<html>..." is not valid JSON`。

## [0.3.56] — 2026-11-27

### Added

- Web 控制台「数据库」浏览器新增直连 Go DoSql 引擎的只读 **「结构治理」** 与 **「SQL 门禁预检」** 视图（`SQL-08`，零 Gateway/Agent 新接口、零 Token 消耗）：选中数据库与凭据后可一键切换 **数据表 / SQL 预检 / 结构治理**，支持查看表/列/索引/外键与 `schema_hash`（`inspect`）、变更版本日志与任意快照/线上库结构漂移对比及建议 DDL（`versions` + `diff`）、全会话/当前会话 SQL 变更流水检索（`history`）、迁移台账与脏版本告警（`status`），以及在 SQL 编辑器中直接执行分段计划与 Policy-as-Code **门禁预检**（`lint`）。

### Fixed

- 补齐交互终端单次 AI 全链路安全与交互收口（`TERM-05`）：
  - **双层提问脱敏**：前端 `submitSingleShotQuestion` 发送 `question` 前同步经 `redactTerminalOutput` 脱敏，Gateway `POST /v1/terminal/ai` 落盘 `audit_events.command_summary` 前增加服务端二次密钥清洗（含 URL 密码 / Bearer / JWT / `sk-` / 私钥 / 敏感键值），并补齐多余尾随 JSON 拒绝（400）及模型返回字符串数组 `commands: ["..."]` 兼容解析。
  - **右键菜单、粘贴缓冲与非 bash 兼容**：交互终端选中文本右键首选「AI 单次解释 / 排查」（直走 `/api/terminal-ai` 不弹右侧栏，保留「转入 AI 协同深入排查」）；右键「粘贴到终端」统一经 `queueInput` 同步乐观行缓冲；无 OSC 133 的 `/bin/sh`/`ash`/`dash` 自动改用 POSIX `Ctrl-U` 清行提交注释，且离线/断连态不再误拦截回车。
  - **审计筛选与残留清理**：「审计记录」动作下拉新增 `terminal:ai` 筛选项；分栏右侧 `AgentExecBar` 隐藏冗余手动输入框并主推「填入终端」；清理 `TerminalPanel` / `console-shell` 无用旧 props 并同步门户与案例文案。
- 修复 DoSql 只读 `status`（`doops sql --mode status`、`mcp_dosql_read(operation=status)` 与控制台「迁移状态」）及策略拒绝的 `migrate` 预检会静默执行 `CREATE TABLE IF NOT EXISTS _dosql_schema_history` 的生产副作用（`SQL-08`）：`migrate.SQLHistoryStore.ListRevisions` 改为只读目录表存在性探测（零 DDL），`sql_action=status` 改用只读数据库连接打开，在只读凭据与从库上可直接返回 `current_version=0` 而不再误建表或权限报错。

## [0.3.55] — 2026-11-27

### Added

- 控制台与 Gateway 上线**场景化插件架构（Phase 1，`PLG-01`）**：
  - **统一内核与 8 个内置 L1 功能插件**：收敛 11 项不可关闭的核心底座（首页、Agent 概览、AI 助手、终端、知识库、凭据、审计、插件中心、首次接入、升级 Agent、平台管理），将智能巡检与态势、Kubernetes、应用发布与交付、数据库、网站、镜像、资产台账与自动化拆分为 8 个可按需装配的 L1 插件；单一事实源 `plugin_catalog.go` 导出 `lib/plugins/builtin-catalog.json` 并受双向一致性测试守卫。
  - **5 套内置场景包与插件中心**：整合原「Skill 管理」与「MCP 管理」为三页签「插件中心」（场景与功能插件 / Skill 能力包 / MCP 工具服务，100% 兼容旧 `?area=skills` 与 `?area=mcp` 书签，且无在线 Agent 时也可访问）；支持 `all-in-one`（升级默认）、`ai-compute-cluster`、`app-delivery-web`、`host-security-ops` 与 `minimal-workbench` 场景一键预览差异（`dry_run`）并切换，以及单项开关覆盖、禁用路由守卫、页内被停用不踢出横幅、跨页跳转守卫与首次场景引导；只控制界面装配，绝不改写 Skill/MCP/定时计划或阻断 CLI。
  - **Gateway 控制面与 SQLite/MySQL 双库持久化**：新增 `platform_plugin_config` / `platform_plugin_overrides` 表及 MySQL 运行期幂等建表，提供 `GET /v1/plugins`（ETag/304 + 依赖就绪度）与 `POST /v1/admin/plugins`（乐观锁 `expected_revision` 409 + 管理员审计摘要 + fail-closed），并新增 Web BFF `GET /api/plugins` 与旧版 Gateway 404 显式兼容提示。

### Changed

- 深度对齐系统/安全/自定义 Skill 与「Agent 资产」「Agent 监控」（`MON-02`）：
  - **`inspect-app-web` 自动接通站点资源目录**：Gateway 调度 `inspect-app-web` 脚本时自动查询该目标在 `inventory_resource_catalog` 中已登记的 `website` 条目（按同套 `http`/`https` 域名路径严格校验、拒绝凭据与查询串、最多 12 个），注入 `DOOPS_INSPECT_URLS` 环境变量，使 HTTP/HTTPS 探活结果无缝桥接至 Agent 监控曲线与告警。
  - **`inspect-k8s-cluster` 补齐按 Pod 实时用量采集与桥接**：`scripts/inspect.sh` 保留 `kubectl top pods -A` 的 Top 40 Pod 实时用量（`pod_usage`，纳入载荷体积裁剪白名单），Gateway 自动将其按命名空间桥接为 `type="app"`、`origin="k8s_top"` 的 CPU/内存时序曲线。
  - **「Agent 监控 → Skill 巡检趋势」开放全类别 Skill 并收敛旧采集器**：不再局限于 `category=inspection`，同步开放安全巡检（如 `inspect-crypto-mining`、`inspect-package-vuln`、`inspect-proxy-evasion`）与自定义 Skill 历史趋势，新增「执行当前 Skill」单 Skill 即时触发按钮；将 4 个旧原生采集按钮收纳至「按需原生采样」折叠区，突出「一键巡检采集」主路径；「Agent 资产」顶部新增一键「前往 Agent 监控」直达入口，并同步操作员 `skills/doops/SKILL.md` 中的 `doops machines` 录入时间说明。

### Performance

- 控制台 8 个 L1 内置功能插件面板（数据库、网站、Kubernetes、镜像、部署包、自动化、台账、巡检与态势、工作负载发布）全面改用 `next/dynamic` 按需懒加载，`/console` 首屏初始脚本体积实测减少 **521.6 KiB**（4927.3 KiB → 4405.7 KiB），停用插件不再下载对应 chunk。

## [0.3.54] — 2026-11-27

### Fixed

- 适配 MySQL 5.7 `innodb_large_prefix=OFF`（767 字节单列索引上限，免改云 RDS 全局参数）：MySQL 5.7 建表自动将 `proxy_routes.host` 与 `edge_routes.hostname` 唯一索引映射为冻结白名单 `VIRTUAL GENERATED` SHA-256 唯一键（完整保留 253 字符无损唯一性），并为 `inventory_node_links` 主键 `node_name` 使用 191 字符索引前缀；MySQL 8.0/8.4 与 SQLite 保持不变，CI 的 `mysql57-backend` 已启用 `--innodb-large-prefix=OFF` 实测覆盖。

## [0.3.53] — 2026-11-27

### Changed

- 重构控制台交互终端 AI 交互为**独立单次模型调用（不走多轮 AI 助手）**（`TERM-04`）：
  - Gateway 新增 `POST /v1/terminal/ai`（Web BFF `POST /api/terminal-ai`）：鉴权并校验目标授权与审计可用性后，直接由 Gateway 使用该目标已激活的 `modelProvider` 凭据发起单次 LLM 调用（兼容 OpenAI 与 Anthropic 协议，禁用重定向、严格脱敏并落盘 `terminal:ai` 审计与 Token 用量），不再拉起 `do-agent` 多轮会话、不污染「AI 助手」历史、不强行弹开右侧「AI 协同」侧栏。
  - **默认开启自然语言自动识别**并扩充中文口语意图规则（在提示符直接输入「我想查一下系统的cpu」等自然语言并回车即可安全转为单次 AI 生成命令，不再误入 bash 报 `command not found`，对合法 Shell 命令/路径/管道/赋值保持零误判，且保留手动关闭开关与 `exit 127`「转 AI 提问」兜底）。
  - **消除同屏重复建议框与窄屏状态栏挤压**：终端底部单次建议卡片与右侧「AI 协同」助手完全解耦（不再同步渲染 `AI 助手` 消息里的命令，杜绝左右两套按钮互相打架），支持流中「取消」、点击「插入 / 运行」后自动收起并归还焦点，仅在主动点击「深入排查 →」时升级进入右侧多轮「AI 协同」；状态栏移除冗长常驻提示语并全项防折行（`shrink-0 whitespace-nowrap`），分栏下不再出现双行竖排错位。

## [0.3.52] — 2026-11-27

### Changed

- 收敛并打通「Agent 资产」与「Agent 监控」前后端能力（`MON-01`）：
  - **Skill-First → Agent 监控自动桥接**：Gateway 持久化巡检结果时自动将 `inspect-vm-host`（CPU 核数、内存字节、物理网卡吞吐、去重挂载点容量及带 UUID 的 NVIDIA GPU 利用率）、`inspect-container-runtime`（容器 CPU/内存/上限）、`inspect-k8s-cluster`（节点 CPU/内存）与 `inspect-app-web`（端点响应时间/错误率）投影写入 `asset_monitor_series`/`asset_monitor_samples` 并参与阈值告警判定（显式 `series_points` 同键优先），彻底消除定时巡检与「Agent 监控」双轨割裂；`inspect-vm-host` 补充采集可选 `nvidia-smi` GPU UUID。
  - **Agent 监控收敛与规则闭环**：新增 `POST /v1/assets/monitor` `action=delete_rule`（管理员可删除告警规则并自动收口关联告警）、在 BFF 开放 `/api/monitor/metrics` 代理，将「Agent 监控」整合为「资产时序与告警」+「Skill 巡检趋势（`1h–30d`）」双视图并复用统一 SVG 折线图与纯函数模块 `lib/agent-monitor.ts`；K8s Pod 采集输入框接入资源清单命名空间自动补全。
  - **Agent 资产收敛**：将实时探测资源清单（`/v1/assets/target-manifest`，含类型/状态筛选、搜索、重新同步与一键登记）与台账分配范围（`/v1/assets/workspace`，含搜索筛选与管理员就地分配）整合进「Agent 资产」双视图；「Agent 概览」改为紧凑摘要卡片并一键跳转，避免数百条资源撑长概览页。

### Fixed

- 修复「Agent 监控」顶栏主按钮（「全策略巡检采集」→「一键巡检采集」）在 Skill-First 退役旧策略后未传 `skills` 导致点击空跑 0 指标写入的缺陷，改为按目标能力显式下发已启用的系统巡检 Skill 并同步刷新双视图。

## [0.3.51] — 2026-11-27

### Added

- 机器台账新增「资产录入时间（`created_at`）」字段：Gateway SQLite/MySQL schema 与启动自动迁移无缝补齐 `inventory_machines.created_at`；`POST /v1/assets/machines`（`create`/`update` 与 CSV 可选 `created_at` 列）支持 `YYYY-MM-DD` 与 RFC3339 时间戳归一化（新建留空默认当前 UTC 时间，更新与不含该列的 CSV 重复导入保留既有值，非法格式返回 `400 invalid_created_at`）；`GET /v1/assets/machines`、`doops machines` 与控制台「机器台账」列表、详情及新增/编辑表单同步支持录入时间展示与维护。
- 升级系统预置主机巡检 Skill `inspect-vm-host`、指标快照桥接与「态势感知」汇总统计（`SF-26`）：在保持零 Token 百毫秒脚本直跑与全量既有契约前提下，补齐物理网卡实时吞吐（`host.network`，与 CPU 同窗 250ms 采样 `/proc/net/dev` 或 `hostPID` 宿主机 `/proc/1/net/dev`）、NVIDIA GPU 算力/显存/温度采集与柱状图展示（`host.gpu`，`hostPID` 容器经只读 `nsenter` 读取宿主 `nvidia-smi`，无 GPU 节点零误报）、真实 `hostPID` 与容器视角识别（`host.view_scope`）、Top 5 CPU/内存短名进程（仅 `comm`）、排除 Snap 只读 `squashfs`（消除 100% 磁盘满误报）与冗余 containerd/kubelet overlay 挂载、以及 >12 KiB 自动紧凑 JSON；同步零 Schema 变更桥接 `cpu_total_cores`/`net_bytes_per_sec`/`disk_io_latency_ms`/`gpu_percent`/`host.os`/`host.kernel` 到 `monitor_resource_snapshots`，并修复 `BuildMonitorOverview` 与 `readMonitorTrendBuckets` 在 Skill-First 退役原生采集器后忽略 `asset_kind=skill` 主机快照导致概览平均水位与总容量归零的缺陷。

### Fixed

- 修复 Gateway SQLite → MySQL 完整数据迁移（`store mysql-copy`、`store audit-scrub` 与 MySQL schema）多项生产割接阻塞（INT-108）：
  - 扩宽 `audit_events.{session,digest,correlation_id}`、`detached_tasks.session`、`release_tickets.plan_digest`、`inspection_receipts.digest` 至 `VARCHAR(191)`，以及 `inventory_import_attempts.receipt` 至 `MEDIUMTEXT`，并在 MySQL 启动路径补齐幂等扩容（消除长 session ID 与 71 字符 `sha256:` 摘要触发的 MySQL `Error 1406`）。
  - 修正源库 `PRAGMA foreign_key_check` 语义：豁免 MySQL DDL 已刻意移除的平台凭据 `credentials.owner_id=''` 历史 SQLite 外键，对其余真实违约（含历史 `tokens.user_id=''`）统一返回退出码 2 并点名违约表；空库 `--dry-run` 同步执行外键校验与排序规则校验，不再误报退出码 0；SQLite 启动迁移自动规范化历史 `kind='agent'` 空串 `user_id` 为 `NULL`。
  - 修复旧绝对路径 `artifact_dir`/`storage_dir` 改写在 MySQL 单事务游标未关闭时执行 `UPDATE` 导致的连接冲突，并统一 `--dry-run` 与正式搬运的路径归属/摘要/缺失表判定；将 `store audit-scrub` SQL 正则由 `(?i)` 改为 MySQL 5.7/8.0/8.4 双兼容写法，同步修正运维手册 §7/§7.1 过时与矛盾条目。
- 修复 DoSql 迁移与数据同步工具缺陷：`migrate.ComputeStatus` 在 `--baseline` 之后执行新版本迁移不再将旧版脚本重新判为 `Pending`；`datadiff` 修复 MySQL FixSQL 反斜杠转义、`[]byte` 整型键解析与未列主键列时的 `INSERT` 拼接；`backfill` 改为键集 `LIMIT` 分批，避免雪花 ID 或稀疏主键空转。

### Performance

- `doops-gateway store mysql-copy` 由逐行单条 `INSERT` 升级为多行批量 `INSERT`（每批上限 500 行 / 60,000 参数 / 2 MiB 封包预算），大幅缩短百万行级审计表的生产割接耗时并保持 MySQL 5.7 `max_allowed_packet` 安全边界。

## [0.3.50] — 2026-11-27

### Added

- 控制台交互终端新增**断线无感自动重连与原地「重新连接」**：网络闪断、Gateway 滚动重启、目标短暂离线（`-32004`）或休眠唤醒（监听 `online`/`visibilitychange` 及目标恢复在线事件）时保持终端不卸载、不丢屏，自动按 `1s → 2s → 4s → 8s → 15s`（最多 8 次）指数退避续接原远端 `term` 与当前 `cursor`（保留原 shell 环境变量与运行态；仅当 Agent 明确确认 PTY 已关闭/回收时自动建立新会话），`401`/`403` 鉴权与权限拒绝保持 fail-closed 不盲重试；断连/失败/退出态顶栏提供一键「重新连接 / 立即重连」按钮免刷新整页；BFF `GatewayWsPool` 5 分钟最大复用周期改为优雅排空轮换（新请求切新 WS、在途长轮询自然结束不报 503，登出与 `-32001` 吊销仍同步即时驱逐排空连接）。

## [0.3.49] — 2026-11-27

### Changed

- 精简控制台冗余且易误导的覆盖率指标：移除「机器台账」内的「探针覆盖率 (100%)」与「纳管覆盖率 (80%)」子页签，改为直接呈现机器清单并新增 **Agent 状态筛选（全部 / Agent 在线 / Agent 离线 / 未接入）**；移除「系统资源监控」资产卡片上的失真 `probe_coverage_pct` 百分比，改为直接展示已采集资产数与在线/离线 Agent 数；移除「态势感知」卡片角标与自定义巡检报告中的覆盖率行（后端 `/v1/assets/coverage` 保持兼容不变）。

### Added

- 控制台「智能巡检 → 执行与记录」支持**按任务分组聚合**（默认「按任务分组」，支持一键切换「全部批次」）：自动按定时计划（`schedule_id`，计划改名不断裂、已删计划显式标注）、关联 Skill、直接命令或提示词首行归组，卡片聚合展示最新状态、最新检查汇总、平均耗时、已完结正常率、状态分布、触发构成与最多最近 10 次可点击状态轨，并支持快捷查看最新产物/复检/立即执行、关键词与状态联动筛选、高频任务挤出全局窗口时按 `schedule_id` 自动/按需补拉该计划专属历史，以及在「定时计划」页签点击「执行记录」一键直达并展开对应任务分组。
- 门户首页与配套文档全面升级为「面向开发者的智能运维中心」：重构 `/` 首页为首屏内完整呈现的交互式工作台（AI 交互终端、K8s & Helm 证据化交付、DoSql 数据治理、Skill-First 智能巡检）、新增「提供给 AI 智能体的受控运维工具箱」专属三层交互区块（IDE Agent Skill + CLI、读写隔离 MCP 矩阵 `mcp_doops_*`/`mcp_dosql_*`、Gateway JSON-RPC 原语与 `gatewayInternal` 分层）、对称式反向隧道交互拓扑、不对称 Bento 能力矩阵与 4+3 安全门栅格；新增内置开源文档中心（`/docs` 与 23 篇 SSG 静态预渲染 `/docs/[slug]`），直接以仓库 `backend/docs/` 为单一权威源并自动重写文档间相对链接、提供 `⌘K` 侧栏检索与滚动联动目录；同步统一 `/cases`、`/blog` 与 `/docs/deploy` 顶栏/页脚及移动抽屉导航，升级 [README.md](README.md) 与 [backend/docs/README.md](backend/docs/README.md)，并在 `Dockerfile.web` 中打包 `backend/docs/` 支持生产独立镜像渲染。

## [0.3.48] — 2026-11-27

### Changed

- 控制台左侧「目标运维 → 后台任务」升级为「自动化」（保留 `tab=tasks` 路由），整合「后台任务」与「定时计划」两张页签：「后台任务」新增命令语义解析器（自动提取中文可读标题、分类、工作目录、执行步骤、跨任务差异参数芯片与时间戳可读提示，支持按需切换原始命令及一键「AI 解释任务」）、结构化新建任务（支持任务名称与工作目录）、状态筛选与关键词搜索、实时耗时、失败报错摘录/退出码展示、左右分栏输出查看（复制/导出/换行/跟随/拆解回填）与行内快捷停止；「定时计划」支持查看命中当前目标的周期计划、立即执行并跳转产物视图，平台管理员可直接为当前目标新建、编辑、启停与删除定时计划。

### Fixed

- 修复「自动化 → 后台任务」列表与详情未映射 Gateway 实际落库状态 `error`、导致失败任务显示为灰色英文 `error` 徽章的问题：统一按语义色渲染为红色「失败」，并将「运行中」对齐为蓝色、「结果未知（`outcome_unknown`）」标为琥珀色警告并提示核对远端状态后再决定是否重新执行。

## [0.3.47] — 2026-11-26

### Added

- Gateway MySQL 存储后端与离线搬运工具（`store mysql-copy`）新增 **MySQL 5.7.22+** 支持（兼容阿里云 RDS MySQL 5.7）：自动检测服务端版本并在 MySQL 5.7 下将 7 个函数唯一索引映射为冻结白名单 `VIRTUAL GENERATED` 唯一索引列、移除运行期 `WITH` CTE / `JSON_TABLE` 依赖与 `utf8mb4_0900_bin` 硬编码，同时保持 MySQL 8.0/8.4 与 SQLite 行为不变；低于 5.7.22 启动 fail-closed。

### Fixed

- DoSql MySQL / PostgreSQL 方言与 `inspect`/`diff` 缺陷修复（SQL-07）：PostgreSQL 建表改用 `CONSTRAINT ... UNIQUE` 并补齐独立普通二级索引与 `ALTER COLUMN` `SET/DROP DEFAULT`/`NOT NULL`、跳过 `*_pkey` 伪差异、`inspect` 修复 `confupdtype`/`confdeltype::text` 并保留外键 `ON UPDATE/DELETE`；MySQL 字符串 `DEFAULT` 自动加引号与建表二级索引补齐；CI 新增真实 MySQL 8.4 + PostgreSQL 16 闭环门禁。

### Security

- 安全纵深加固（SEC-02）：
  - **Web 控制台 CSP 与 BFF 边界**：`next.config.mjs` 升级为完整 `Content-Security-Policy`（收紧 `default-src`/`connect-src`/`base-uri`/`form-action`/`object-src`/`frame-ancestors`，生产态禁用 `'unsafe-eval'`），补齐 `X-DNS-Prefetch-Control`、`Cross-Origin-Opener-Policy` 及 `/api/*` `Cross-Origin-Resource-Policy: same-origin`；封堵 `/api/admin`、`/api/credentials`、`/api/background-tasks` 通配代理的点段路径穿越；为 `/api/terminal-stream` 与 `/api/agent-sessions` 补齐跨站读取拦截与流式 `no-store`/`nosniff`/`X-Accel-Buffering: no` 响应头；统一 `/api/login`、`/api/session` 的 `Cache-Control: no-store` 并限制 `/api/rpc` 并发上限与目标标识校验。
  - **Gateway / Agent 边界加固**：`doops_credential_import` 接入未 enrollment 目标拒绝门禁（`409 credential_target_unenrolled`）与 60s 调用超时；`doagent` SSE 订阅与 HTTP/SSE MCP 探测禁用 HTTP 重定向并封顶多行 SSE `data:` 累计缓冲；MCP URL 校验改用严格 `url.Parse` 拒绝内嵌凭据/空主机/fragment；`POST /v1/skills` 全量变更补齐 `skill:*` 审计事件；直连 TLS 的 WebSocket `CheckOrigin` 拒绝明文 `http://` 降级来源；Agent 健康检查 HTTP 服务补充读写/头超时与最大头体积上限。

## [0.3.46] — 2026-11-26

### Fixed

- 修复 `TestTerminalShellIntegrationEmitsOSC133AndOSC7OnBash44Plus` 在 Linux CI runner 上因输入回显提前匹配导致的竞态失败，并将 `lib/terminal-redact.test.mjs` 中的合成测试金丝雀改为运行时拼接以消除 `gitleaks` 扫描误报。
- DoSql 持久化与治理链路加固（SQL-06）：防止 `dry_run`/`backfill`/`migrate` 污染 `pack`、统一规范库地址与原子落盘、在 `migrate`/`backfill` 接入策略门禁与版本流水、补齐 PostgreSQL 索引/外键探测与运维工作流文档。

## [0.3.45] — 2026-11-26

### Added

- 控制台交互式终端升级为类 Warp AI 终端：Agent 为 bash ≥ 4.4 独立注入 OSC 133/7（自动清理且保留 `_doops_audit`），前端新增命令分块与悬浮操作条（`⌘/Ctrl+Shift+↑↓` 跳转、复制、解释/修复/追问）、`#`/`？` 前缀与 `⌘I`/`Ctrl+Shift+I` 行内自然语言提问（附带上下文预览、三层凭据脱敏与默认关闭的自动意图识别开关），以及终端内 AI 建议卡片（bracketed paste 插入 PTY；安全命令一键运行携带 `source=ai_suggestion` 并强制经过 Gateway 敏感词过滤、Agent `commandDenyRules` 与来源审计，高风险命令仅允许插入后手动回车）。

### Performance

- 控制台交互式终端（`doops_terminal`）新增 BFF 侧 Gateway WebSocket 连接池复用（`/api/terminal-input` + `/api/terminal-stream`）与 Agent 侧有界长轮询（`read` 支持 `wait_ms`，上限 10s，由 `features.long_poll` 声明），大幅降低键入回显延迟与空闲轮询频率；旧版 Agent 自动降级回 250ms 短轮询。

## [0.3.44] — 2026-11-26

### Added

- DoSql 新增统一状态目录 `DOOPS_DOSQL_STATE_DIR`（支持 Helm `dosql.stateDir`，非法相对路径 fail-closed）以及离线幂等项目脚手架 `doops sql --mode init`（自动初始化 `.dosql/{policy.yaml,README.md,schema/,migrations/}` 并在后续命令中自动发现）。

### Fixed

- 补齐 DoSql MCP 参数绑定、`datadiff`、CLI 命令集与文档/Skill 对齐，并同步更新 `web_tool_test.go` 在顶层 `skills/agent/doweb/` 目录迁移后的脚本路径。

## [0.3.43] — 2026-11-26

### Changed

- 运维 Skill 与 Agent 内置 Skill 收敛至顶层 `skills/` 目录（`skills/doops/SKILL.md`、`skills/agent/`），构建脚本与安装器保持向后兼容。

### Fixed

- 修复 `affected_rows_manifest.json` 与 DoSql `runDoSQLStatementOn` 的函数名对齐，并同步更新顶层 `skills/` 目录收敛后的契约测试与 `test:dosql` 路径，恢复完整发布门禁。

## [0.3.42] — 2026-11-26

### Added

- DoSql 升级为统一的 Go 写优先数据治理引擎（`backend/agent/internal/dosql/{lexer,policy,recorder,inspect,diff,datadiff,migrate,backfill}`），修复 P0 阻塞并新增结构对比（`diff`）、分块表内容校验（`datadiff`）、幂等迁移（`migrate`）、主键游标回填（`backfill`）与完整 MCP 读写工具。
- Gateway 新增平台管理员显式退役删除离线实例接口 `POST /v1/admin/instances/delete` 及配套 CLI `doops admin instance <list|archive|unarchive|delete>`、控制台实例页「退役删除」操作：拒绝在线实例（`409`），仅移除 `agent_status` 记录，并返回仍指向该目标的 `active_credential_grants`、`revoking_credential_grants`、`proxy_routes`、`user_grants` 剩余引用计数提示运维按需清理。
- 凭据吊销新增平台管理员显式离线强制终结能力：`doops credential grant-revoke` 与 `doops credential revoke`（及对应 HTTP 接口）支持 `--force-offline --reason <reason>`，仅平台管理员可用、强制单行非空审计原因且拒绝任何在线未清理目标（`409 credential_force_offline_target_online`）；全部待清理目标均离线时在单事务内将未清理物化标为 `abandoned_offline`、推进至 `revoked` 并强制审计落盘（审计失败仍 fail-closed），解决已销毁集群导致凭据永久卡死在 `revoking` 的问题。常规吊销的强清理契约保持不变。
- CLI 新增 `doops sync --prune [--dry-run]` 清理或预览已同步 Gateway 上未在线的本地失效路由（默认 `sync` 保持不删除并提示失效路由，查询失败的 Gateway 绝不清理），以及 `doops list --status` 查询并展示各本地路由的实时在线状态（`online` / `online(busy)` / `offline/unavailable` / `unknown`）。

### Changed

- 离线实例自动淘汰默认窗口 `DOOPS_OFFLINE_INSTANCE_RETENTION` 从 90 天（`2160h`）收紧为 14 天（`336h`），仍支持通过环境变量在 `1s..8760h` 内覆盖。

### Fixed

- 修复 `GET /v1/admin/instances` 默认活跃列表未过滤已归档（`archived=true`）离线实例的问题，使其与文档口径一致：默认只返回在线及 7 天内未归档的离线实例，已归档记录仅在 `include=history` 返回。
- 修复 Agent 凭据清理（`doops_credential_cleanup`）在绑定的 Kubernetes workload 已被删除（`NotFound`）时仍报错 `credential_workload_get_failed` 阻断后续 Secret 删除与凭据吊销的问题：清理阶段改用 `--ignore-not-found` 区分已不存在的 workload（跳过解绑并继续按 UID/resourceVersion 安全删除托管 Secret）与真实权限/接口故障（仍保持 fail-closed）。

## [0.3.41] — 2026-11-26

### Fixed

- 修复「AI 助手」在空会话尚未开始对话时自动弹出右侧「成果 1（`target.json`）」分栏且代码预览显示异常的问题：从工作模式「成果」列表中排除 DoOps 内部自动写入的目标清单文件（`target.json` 及原子写临时文件 `.target-*.tmp`，在「代码」模式下仍可浏览），空会话在产生对话记录前不再拉取或展开成果栏；同时为 `@agent-cloud/agent-ui@0.3.66` 内置的只读 CodeMirror 代码与 Diff 预览补齐深色主题与高对比度深色语法高亮（修复深色模式下左侧行号栏呈刺眼纯白及浅色语法配色发暗的问题）。

## [0.3.40] — 2026-11-26

### Fixed

- 修复 SQLite Gateway 启动未自动初始化资产台账与目标资源同步表，导致全新或升级部署访问 `/v1/assets/machines` 返回 `503 machine_inventory_unavailable`（以及 `target-manifest` 返回 `target_manifest_migration_required`、机器录入/导入与监控巡检全断）的问题。现于 `GatewayStore.migrate()` 内嵌幂等 SQLite 资产 DDL（单事务原子覆盖 `backend/docs/migrations/` 全部 14 份资产、监控、巡检、目录与目标资源同步的 33 张表、索引与触发器），并在启动时自动为老库补齐 `inventory_machines.active` 列及平滑升级早期 `asset_monitor_series` 约束（保留全部历史序列、样本、规则与告警），同时同步补齐 MySQL 建表脚本 `asset_monitor_series` 的设备/磁盘 IO/容器/数据库指标约束；运行期缺失或损坏表时仍保持 fail-closed `503`。

## [0.3.39] — 2026-11-26

### Security

- **破坏性**：自定义 MCP Server（`/v1/mcp-servers`）的创建/修改（`upsert`）、启停（`toggle`）、删除（`delete`）、全量同步（`sync`）与自定义 MCP 探测（`probe`）收紧为**仅平台管理员**可执行（非管理员返回 `403 mcp_admin_required`，且不再允许非管理员探测结果写回平台 `platform_mcp_servers` 全局工具清单）；普通用户保留只读查看已启用 MCP 元数据与探测内置 MCP 的能力。同时，`platform_mcp_servers` 中的 `env` 与 `headers` 改为使用 `DOOPS_GATEWAY_SECRET_KEY`（`v2:` AEAD + AAD）加密落库（未配置主密钥时保存含敏感字段的 MCP 直接返回 `503 mcp_secret_key_unavailable`），HTTP 列表与详情响应不再返回明文值、仅返回 `env_keys` / `header_keys` 键名，编辑省略时保留既有密文。
- 收紧 Skill 仓库的跨用户与定时调度隔离：非管理员查询列表与详情（`GET /v1/skills`）不再暴露其他用户已启用的自定义 Skill；`sync` 批量/单点同步与手动巡检只允许下发/执行系统 Skill 或本人拥有的自定义 Skill（防止管理员批量同步将非管理员自定义脚本推送至全网 Agent）；定时巡检计划（`monitor_schedules`）与 `scheduled` 调度运行仅允许绑定和执行系统 Skill（`scope=system`），引用自定义 Skill 时请求期返回 `400 custom_skill_schedule_forbidden`。同步收紧 Skill 附属文件相对路径校验（逐段强制 `^[A-Za-z0-9][A-Za-z0-9._-]*$`，拒绝 Shell 元字符与隐藏段）并在 `skillScriptCommand` 中对 `slug` 与 `entrypoint` 执行单引号转义与运行前复检。
- Agent 启动读取 `DOOPS_AGENT_ENROLL_TOKEN` 后立即执行 `os.Unsetenv` 清理进程环境变量，同时在 `doops_shell`/`doops_bg`、交互终端 `doops_terminal` 与 `stdio` MCP 探测等全部子进程入口统一剔除 `DOOPS_AGENT_ENROLL_TOKEN` 与 `DO_AGENT_MUTATION_AUTHORITY_SECRET`，防止子进程读取控制面令牌。

### Added
- 新增出站 Webhook 通知（P0）：Gateway 内置 `platform_events` outbox 与 `webhook_endpoints`/`webhook_subscriptions`/`webhook_deliveries` 四张表，事件驱动 worker 按 30s/2m/5m/15m/1h/3h/6h/12h 重试，2xx 视为成功；投递带 `X-DoOps-*` 固定头与 HMAC-SHA256 的 `X-DoOps-Signature`，secret 轮换后旧 secret 保留 24h。HTTPS-only，禁止重定向、代理和自动解压，DNS 解析后逐 IP 校验并直接拨号，拒绝 loopback、RFC1918、CGNAT、link-local、ULA 和云 metadata 地址；端点 URL 与 secret 加密落库，列表只返回 host 与摘要。管理面为仅平台管理员可用的 `/v1/admin/webhooks` 与 `doops admin webhook create|list|show|update|delete|rotate-secret|test|deliveries`，secret 只在创建/轮换时返回一次。已接入 `execution.finished`、`execution.outcome_unknown`、`agent.connected`、`agent.disconnected`、`monitor.alert.opened`、`monitor.alert.resolved`、`inspection.run.finished`。终态投递与事件默认保留 30 天，由 `-webhook-retention` 控制（`0` 永久保留），清理只在 worker 启动或被唤醒时按小时节流执行。完整设计见 `backend/docs/design/DOOPS_WEBHOOKS.md`。

- 控制台「终端」（「交互终端」PTY 与「命令」输出区）新增右键快捷菜单与同屏 **「AI 协同」** 分栏：拖选终端输出或命令后右键支持 **「复制选中内容」**、**「发送到 AI 执行」**（自动复制并在终端右侧展开同屏 AI 助手直接发起排查分析，PTY 自动随分栏宽度重排尺寸且不断连；若当前会话忙碌或模型未就绪则自动保底填入输入框）、**「填入 AI 输入框」** 以及交互终端 **「粘贴到终端」**（按住 `Shift` 右键保留浏览器原生菜单）；同时修复从 AI 助手点击「填入终端」在默认交互终端页签下未自动切至「命令」输入框的问题。
- 新增 `DOOPS_HTTP_SHUTDOWN_TIMEOUT`（默认 10s）：SIGTERM/SIGINT 之后关闭 HTTP server 的预算，与 `DOOPS_SHUTDOWN_DRAIN_TIMEOUT`（默认 2m，等的是在途操作）分开命名。以前这一段时间是代码里的字面量，运维看不到、也调不动。
- 三个「恢复窗口」从私有读取函数并进超时表，可按环境配置并在 `RUNTIME_LIMITS.md` 查到取值范围：`DOOPS_EXECUTION_RESUME_GRACE`（默认 60s，1s..10m，客户端等待重连 Agent 回传终态的宽限）、`DOOPS_EXECUTION_RESUME_TTL`（默认 30m，执行记录在 Gateway 侧的保留期）、`DOOPS_AGENT_EXECUTION_TTL`（默认 30m，Agent 侧执行认领的保留期）。
- 新增 `DOOPS_EXECUTION_RESUME_WAIT_MAX`（默认 5s，100ms..10m）：`GET /v1/executions/<id>?wait_ms=N` 一次请求最多阻塞多久。以前这是代码里的 5s 硬顶，运维把 `DOOPS_EXECUTION_RESUME_GRACE` 调到 10m 也照样在 5s 被截断，看起来像「调了没反应」。现在两者分开命名、分开可调，并且 `RUNTIME_LIMITS.md` 与隧道文档写清三件事的区别：一次请求能阻塞多久（wait_max）、记录为等重连 Agent 保持等待多久（grace）、记录可读多久（TTL）。

### Changed

- 控制台 AI 助手底座 `@agent-cloud/agent-ui` 从 `0.3.52` 升级至 `0.3.66`，移除 SDK 已下线的 `presentation="developer"` 属性，迁移至 `pnpm-workspace.yaml` 维护 `patchedDependencies`（兼容 pnpm 10/11），并在新补丁中延续「工具卡片文本进度展示」与「活动时间线激活后保持展开直至手动折叠」行为。
- 上述三项的超时值现在与其余超时项同一套规则：非法值（拼错的单位、负数、超出范围）**启动即失败**并打印 `gateway_timeout_config_invalid:` 前缀、点名变量与允许范围，不再静默回退默认值——以前写 `DOOPS_EXECUTION_RESUME_GRACE=60x` 会让 Gateway 照常启动、按 60s 跑，与配置写的内容完全相反。同时新增一条顺序约束：`DOOPS_EXECUTION_RESUME_GRACE` 不得大于 `DOOPS_EXECUTION_RESUME_TTL`（否则 Gateway 在它等待的那条记录到期之前就停止等待）。
- `DOOPS_TUNNEL_READ_TIMEOUT`（Agent 侧隧道读死线，默认 90s）与其余超时项同一套规则：非法值**启动即失败**并点名变量与范围，不再静默回落到 90s。同时新增一条顺序约束：读死线不得短于 Agent 租约的三分之一（也就是心跳周期），否则健康的隧道会在两次心跳之间被自己的读死线切断。
- 新增顺序约束：`DOOPS_EXECUTION_RESUME_WAIT_MAX` 不得大于 `DOOPS_EXECUTION_RESUME_GRACE`（一次请求的阻塞上限长于记录本身的等待窗口，客户端就会干等一个早已有答案的请求）。
- 新增 `DOOPS_EDGE_WS_READ_TIMEOUT`（默认 20s，1s..5m）：单条 Edge websocket 的空闲读死线，以前是代码里的 20s 常量、运维调不动。它与 Agent 侧隧道的 `DOOPS_TUNNEL_READ_TIMEOUT`（90s，绑 `DOOPS_AGENT_LEASE`）**不是一个旋钮**：合并会把 Edge 侧的失联检测从 20s 拉到租约量级，`RUNTIME_LIMITS.md` 的 I13 已写明这一条。
- 三个 Edge 预算从「每次调用读环境变量、非法值静默回落」改为启动时解析一次并列入 `RUNTIME_LIMITS.md`：`DOOPS_EDGE_WRITE_STALL`（默认 30s，100ms..10m）、`DOOPS_EDGE_CONN_ID_QUARANTINE`（默认 30s，1s..10m，新增约束：不得短于 `DOOPS_EDGE_DIAL_TIMEOUT` + 1s 的建链余量，否则旧握手的连接 id 会被提前复用）、`DOOPS_EDGE_HELLO_TIMEOUT`（默认 5s，100ms..1m）。非法值现在启动即失败，不再静默用默认值。
- `DOOPS_TOOL_TIMEOUT` 与 `DOOPS_COMPLETED_TASK_MAX_AGE` 改为只从启动快照取值：以前这两个变量每次取值都重新读环境，进程运行中改环境会让两者的生效时机不一致；现在启动后改环境不再影响已运行的流程（要改就重启）。

### Fixed

- 修复控制台顶栏目标切换器（`TargetSwitcher`）在「AI 助手」页面展开时被工作区内容盖住且点击无法切换的问题：`<header>` 的 `backdrop-blur` 形成了无 `z-index` 的层叠上下文，导致 `AI 助手` 命令列表既透字又拦截点击事件。现抬高顶栏层级（`relative z-30`），将目标选择器下拉面板改为 `createPortal` 挂载至 `document.body` 并使用不透明浮层与右对齐防溢出定位，同时优化实例/集群字号层级、支持 `Esc` 关闭与多目标（≥ 6 个）快捷搜索。

## [0.3.38] — 2026-11-24

### Added

- Agent 的命令过滤从「纯文本正则」升级为两层：结构化策略（argv 层）加正则兜底。新增可选策略文件 `DOOPS_COMMAND_POLICY_FILE`（JSON，含 `version` 与 `rules`，每条规则有 `name`、`tool`、`hint` 和 `operand`/`operandAt`/`argument`/`pathUnder` 四种 argv 条件），按解析后的 argv 判定：剥引号、展开 `-rf` 这类合并短选项、识别 `--` 终止符、丢弃重定向，并词法归一 `//`、`/./`、`/..`。内置 argv 规则 `deny_rm_root_filesystem` 让 `rm -rf //`、`rm -rf /*`、`rm -rf /./`、`rm -rf /../`、`rm -rf "/"`、`/bin/rm -rf /`、`/usr/bin/rm -r -f /`、`rm --recursive --force /`、`rm -rf / --no-preserve-root` 都报同一条规则名，`rm -rf /` 也从正则规则名 `delete_root_filesystem` 变为该结构化规则名；两层都命中时结构化 `name` 优先。`DOOPS_COMMAND_DENY_RULES` 与内置正则语义不变，继续兜底 `command rm -rf /` 这类不经 argv 层的 shell 形态。策略文件缺失、损坏、规则重名或超过 1 MiB 时 Agent 启动即失败，不会静默退回只剩正则层。格式与边界见 `backend/docs/design/COMMAND_FILTER.md`。
- Gateway 主密钥（`DOOPS_GATEWAY_SECRET_KEY`）支持原地轮换：同时给出 `DOOPS_GATEWAY_SECRET_KEY_PREVIOUS` 时进入两把钥匙的窗口，加密只用新钥匙、解密先新后旧；`RotateSecretKey` 每 200 行一批、每批一个事务地把凭据版本与机器登录口令库的密文重写为各行的原始 AAD（历史 `v1:` 行保持无 AAD），逐行 CAS 以免覆盖并发写入；全部换完后先自证「没有行仍只能用旧钥匙解开」，再在最后一个事务里把密钥标记（含机器登录库标记）翻到新钥匙。窗口期启动会打印一行 pending 提示（只报待重写载荷数），可在任意批次中断后重跑续做；两把钥匙相同时启动直接失败。运维步骤见 `backend/docs/CREDENTIAL_RESOURCES.md` 的「主密钥轮换」。
- `doops-gateway user create` 与 `user passwd` 新增 `-generate-password`：生成 24 位强随机口令（含大小写字母、数字与符号，排除 `0`/`O`/`1`/`l`/`I` 等易混字符），只向 stdout 打印一次 `password=<value>` 并提示「此口令不会再次显示」；同时新增 `-password-stdin`，从 stdin 读取一行（去掉行尾 CR/LF）作为口令。三个口令入参互斥，同时给出多个会 exit 2 并点名冲突的两个 flag。
- `doops-gateway secret-key rotate` 让主密钥轮换可以在命令行执行：钥匙只从 `DOOPS_GATEWAY_SECRET_KEY`（新的）与 `DOOPS_GATEWAY_SECRET_KEY_PREVIOUS`（旧的）读取，出现 `-key` 一类参数直接拒绝并以 2 退出（argv 会出现在 `ps` 与 shell history 里）；`-dry-run` 只读预览、零写入，输出只有计数与 marker 状态，不打印钥匙与密文。
- `doops-gateway store audit-scrub` 让历史审计行的 URL 清洗可以离线执行：DSN 只从 `DOOPS_GATEWAY_MYSQL_DSN` 读且永不回显，`-confirm-database` 必须与 DSN 库名逐字相同，`-backup` 写 0600 前镜像且先写后改，`-dry-run` 只读事务连 UPDATE 都不发（`CHECKSUM TABLE` 前后一致）；只把 `audit_events.command_summary` 里的 query 换成 `?<redacted>`、把 `error` 里 URL 的 userinfo/query/fragment 删掉，不清空整列不删行，无法解析的行整批拒绝并点名 id 与列，成功写一条 `action='audit:scrub'` 回执。
- 执行断线续接：新增 `GET /v1/executions/<id>?wait_ms=N`（N ≤ 5000）回读在途执行的终态，客户端带 `execution_id` 时重连后仍能取回结果，不再只能收到 `-32008 execution_outcome_unknown`。默认宽限 60s（`DOOPS_EXECUTION_RESUME_GRACE` 可配），超过宽限返回 `410 execution_expired`，未知 ID 返回 `404 execution_not_found`，同一 ID 重复查询从记录回放、不会重跑命令；Agent 侧执行与隧道连接解耦（`context.WithoutCancel`，上界 `maxToolExecutionDuration`，终态保留 30 分钟）。不带 `execution_id` 的调用语义完全不变。

- Gateway 的执行记录现在落库（SQLite 与 MySQL 同一张 `execution_records`）：Gateway 重启后仍能用 `GET /v1/executions/<execution_id>` 读回终态；重启瞬间仍在运行的执行收敛为 `failed`（`execution_result_unavailable`），不谎报成功也不凭空消失。
- 新增 `POST /v1/executions/<execution_id>/cancel`：按执行 ID 取消在途执行；已终态幂等返回当前状态、不改写历史；Agent 离线但记录仍在保留期时返回 `409 execution_agent_offline`（`retryable: true`）；与客户端 `tools/cancel` 共用同一个执行认领，重复取消幂等。

- 运行时超时与限额有了唯一一张表：新增 `backend/docs/RUNTIME_LIMITS.md` 记录 13 个可覆盖项（`DOOPS_TOOL_TIMEOUT`、`DOOPS_TOOL_DEADLINE_MARGIN`、`DOOPS_HELM_SETTLE_RESERVE`、`DOOPS_HELM_SETTLE_TIMEOUT`、`DOOPS_HELM_MAX_WAIT`、`DOOPS_AGENT_LEASE`、`DOOPS_AGENT_HEARTBEAT_FLUSH`、`DOOPS_EDGE_DIAL_TIMEOUT`、`DOOPS_MYSQL_CONNECT_TIMEOUT`、`DOOPS_MCP_PROBE_TIMEOUT`、`DOOPS_CREDENTIAL_DELIVERY_TIMEOUT`、`DOOPS_MONITOR_RETENTION_MIN_INTERVAL`、`DOOPS_COMPLETED_TASK_MAX_AGE`）与它们之间的顺序约束。进程启动即校验每个取值及其顺序（SIGTERM 宽限加结算不超过预留、Helm 预算不超过 MCP 预算不超过工具超时、心跳不超过租约的三分之一），非法值或断链直接启动失败并逐项点名变量、给到的值与允许范围（此前是静默沿用默认值）。默认值与既有行为不变；`DOOPS_TOOL_TIMEOUT` 继续接受裸数字并按秒解释。

- 超时与预算现在真的按环境变量生效。此前 13 个 `DOOPS_*` 超时变量只在启动时被校验，调用点仍各读自己的私有常量，把变量设成非默认值等于什么都没发生；现在 Helm 预留/结算/终止宽限/最大等待、MCP 探测与工具预算、edge 拨号、MySQL 连接、凭据投递、巡检保留最小间隔、工具截止余量都读同一张表，改一个值会同时改动派生的预算（如 Helm 调用截止、向 doagent 公布的 MCP 工具预算）。默认值与报错文案一字未变，非法值仍在启动时直接报错退出。
### Changed
- Gateway 的时间预算再收口 10 项：`-operation-timeout`、`-detached-task-timeout`、`-target-reconnect-grace`、`-shutdown-drain-timeout`、`-monitor-tick` 五个命令行默认值，HTTP 服务器的 `ReadHeaderTimeout`/`IdleTimeout`，离线实例回收周期（`DOOPS_OFFLINE_REAPER_INTERVAL`，默认 1h），离线实例保留窗口（`DOOPS_OFFLINE_INSTANCE_RETENTION`，默认仍是 90 天，此前是常量）与审计清理批间暂停（`DOOPS_AUDIT_PURGE_BATCH_PAUSE`，默认 100ms，此前是常量）都改读同一张超时表。默认值与报错文案一字未变；`DOOPS_TUNNEL_READ_TIMEOUT`（Agent 进程的读死线）与 `DOOPS_AGENT_LEASE`（Gateway 进程的租约，还驱动判活、心跳落库与实例回收）语义不同，保持两个独立变量，差异与后果写在 `backend/docs/RUNTIME_LIMITS.md`。
（`DOOPS_AGENT_LEASE`、`DOOPS_AGENT_HEARTBEAT_FLUSH`、`DOOPS_TARGET_QUEUE_TIMEOUT`，默认仍是 90s / 30s / 10m）。目标排队超时此前的 2 分钟兜底默认值永远不可能生效，现与命令行默认值统一。
- 代理（Proxy）写请求不再排在同一 route 的独占租约上：同一 route 的并发 POST 与读请求一样并行，实测 16 并发同 route 吞吐 43 → 480 rps、p95 360 → 42ms。**行为变化**：proxy 写请求不再有 per-route 排队上限，`-max-queued-per-target` 触发的 `target queue is full`（502）不会再落在代理写请求上；审计仍逐请求同步写入，顺序不受影响；Agent 升级栅栏语义不变（升级前仍须等在途代理请求排空）。
- **破坏性**：`doops-gateway user create` / `user passwd` 不再接受 `-password <value>`，带上它直接 exit 2，并说明 argv 会进入 shell history 与 `ps`。迁移：把 `-password "$PASSWORD"` 改成 `-password-stdin`，例如 `printf '%s\n' "$PASSWORD" | doops-gateway user passwd -db <db> -name <name> -password-stdin`，或改用 `-generate-password` 让 Gateway 生成；README 三种语言的自托管示例已同步为 `-generate-password`。同一批收紧 `doops-gateway user create`：现在必须恰好给一个凭据输入（`-password-stdin` 或 `-generate-password`），缺失时 exit 2 并说明两种合法做法，检查发生在打开数据库之前，不再创建无凭据、永远无法登录的账号。

### Fixed
- `POST /v1/executions/<id>/cancel` 不再泄露某个执行 ID 是否存在：此前对「记录存在但不是你的」返回 `403 execution_forbidden`、对不存在返回 `404`，客户端可以拿它当存在性预言机（同一条 ID 用 GET 问是 404，用 cancel 问就能分辨）。现在「不存在」「不是 owner」「对该 target 的授权已失效」三种情况一律 `404 execution_not_found`，与 GET 逐字节相同。
- Gateway 重启时收敛成 `failed` 的执行记录，用原 `execution_id` 重投不再谎称「终态不可读」：这类记录本来只有 `error_text` 没有 `terminal` 字节，旧实现照样去反序列化空字节、失败后返回 `-32009 the stored terminal state is unreadable`，而同一个 ID 用 `GET /v1/executions/<id>` 明明能读到真实原因。现在没有 terminal 字节时直接回放 `error_text`，只有真的反序列化失败才报不可读。
- 同一 `execution_id` 重投不再重复执行命令：Agent 进程重启后，Gateway 拒绝把在途执行重投给新进程，返回 `409` 与 JSON-RPC 错误码 `-32011 execution_agent_restarted`（`retryable=false`，文案说明命令可能已执行、需人工确认）；Agent 未上报 boot id（旧版本）时保持原有重投行为，并在响应与审计里标注 `agent_boot_unknown`。Gateway 自身重启后的记录恢复仍只回放终态。新错误码的正确性由结构性守卫守着：同一个码或同一个「前缀:」挂两个语义会直接测试失败。
- 凭据重连补投失败现在留下审计事件 `credential:redeliver`（含目标、投递类别与稳定错误分类，不含载荷、摘要或凭据 ID），此前只有一行 Gateway 日志，操作员无法回答「Agent 回来了但凭据为什么没到」。
- 运行期清理失败不再静默：`platform_load_samples` 与 `agent_connection_events` 的过期删除失败改为告警日志；`platform_load_samples` 的保留窗口从硬编码 30 天改为可配 `DOOPS_PLATFORM_LOAD_SAMPLE_RETENTION`（默认仍是 30 天）。
- 审计保留与过期令牌清理拆成两个独立周期（`DOOPS_AUDIT_RETENTION_INTERVAL` 与 `DOOPS_EXPIRED_TOKEN_SWEEP_INTERVAL`，默认都是 6 小时），此前一个 6 小时常量同时驱动两件事，改一个会连带改另一个。
- 有历史 `v1:` 凭据密文的库此前无法用当前主密钥启动：启动自检把旧格式密文按带 AAD 的新格式去解，直接报密钥不匹配；现在按密文前缀选择信封形态，这类库可以正常启动并被轮换覆盖。
- MySQL 后端审计保留回执不再把「值未变」误判为「回执丢失」：连续无过期行的保留周期都成功并各留一条 success 回执；提交过批次后失败时回执改为 `status=error` / `error=audit_purge_failed`，tail 保留真实已删行数，不再出现 success 回执掩盖失败。
- `store mysql-copy` 的 dry-run 与正式运行现在共用同一套「目标端多出的表」分桶：dry-run 打印 `destination_only=40 (native_schema_only=33 legacy_destination_only=7)` 并逐表标注 `reason=native_schema_only` / `reason=legacy_destination_only`，正式运行给出相同的逐表清单与 `destination_only: total=40 (native_schema_only=33 legacy_destination_only=7)` 汇总，不再出现预览报 40、实跑报 33+7 两套数字。

- `doops-gateway store audit-scrub` 重跑或二次回滚不再误报 `audit row <id> column <col> is no longer present`：MySQL 对「写入值已存在」的 UPDATE 返回 0 affected rows，现在受影响行为 0 时在同一事务里复读该列，值相同视为已完成，只有行确实丢失或值不同才失败。

- 工具调用失败时写进审计的错误文本不再带 URL 的 query 与 userinfo：此前只过命名键脱敏，`?customer=<值>` 这类键名不敏感的查询参数会原样留在审计里；现在先按 URL 规则去敏再截断，保留 `scheme://host:port/path` 与错误正文。

- 已安装的 MySQL 库在启动时自动补上 `execution_records` 的 `terminal_truncated` / `terminal_bytes` 两列（缺列才 `ALTER TABLE ... ADD COLUMN`，表不存在时交给首次安装路径，重复启动不重复加列）。此前这类库重启后不会补列，截断的终态在回读时没有标记，长结果看起来像完整结果。
- 后台任务（`doops_bg` 加 `detach`）的输出不再丢开头、也不再漏脱敏：此前每个流式块都被按错误文本口径裁到最后 1200 字节（超过 1200 字节的块只剩尾部），跨越两块的凭据因为两半都不匹配模式而原样留下，64 KiB 上限又按字节下标切可能切断多字节字符，落库时还会再裁到 1200 字节。现在累积原始输出，只在读取与落库边界对整段文本脱敏，上限仍为 64 KiB，裁剪落在字符边界。
### Security

- Gateway 用户 token 的校验不再每个请求跑一次 bcrypt。新签发的 token 以 `sha256:<64 hex>` 存 `tokens.hash`（对完整明文求 SHA-256，常时比较），口令段本身是 128 位随机值，强度不变而单次校验从 62 ms 降到 15 µs；存量 `$2a$/$2b$/$2y$` 行在首次成功校验的同一请求内以 CAS 就地升级为 `sha256:` 形态，无需迁移脚本、不会让已发出的 token 失效，校验失败绝不升级。撤销、过期、禁用、不存在四条判定仍每个请求读库，未引入任何缓存（缓存会推迟撤销生效）。
- Agent 与 Edge 的 **enrollment token** 校验也不再每个请求跑一次 bcrypt：新签发的 token 存 `sha256:<64 hex>` 走常时比较，存量 `$2a$/$2b$/$2y$` 行在首次成功校验的同一请求内 CAS 就地升级，失败绝不升级；校验仍是每请求读库，没有缓存窗口，撤销与失效判定未改。MySQL 后端上 `tokens.hash`、`agent_enrollments.hash`、`edge_enrollments.hash` 三列同步由 `VARCHAR(64)` 扩到 `VARCHAR(191)`，已装旧库在启动时幂等扩容（否则严格模式下写入 71 字符的 `sha256:` 哈希会报 1406 数据过长）。
- 写进 `audit_events` 的 URL 与凭据在做审计落库前统一去敏：识别范围从「只认 http(s)」扩到任意符合 RFC 3986 的 `scheme://`（历史行里的 `postgres://user:secret@host/db`、`redis://:secret@host/0`、`mysql://...` 同样清洗），保留 `scheme://host:port/path` 与错误正文，删除 userinfo、query（对所有 scheme 统一删除，不判断哪个 key 无害）与 fragment，无法解析的 URL 整段替换成 `<unparsable-url>`；代理终态行（`finishProxyAudit`）、内部工具调用（`internal_call.go`）、Git 隧道（`git_tunnel.go`）与升级审计（`upgrade_audit.go`）都在落库前走这一步。不带 scheme 的形态（`user:pass@host:5432`、`git@host:repo`）与 `Authorization` 头回显如实列为已知缺口。

## [0.3.37] — 2026-11-24

### Added

- Gateway 新增 `store mysql-copy` 割接命令：只读快照（`mode=ro` + `query_only`，先跑 `PRAGMA integrity_check`）、DSN 只从 `DOOPS_GATEWAY_MYSQL_DSN` 读取且永不回显、`--confirm-database` 必须与 DSN 库名逐字相同、`--dry-run` 零写入评审（在空库上还会预告正式运行会先装哪份 schema、以及会得到什么判定，不再笼统报「目标为空」）、目标库已有任何数据行即拒绝、单事务搬运失败整体回滚并点名表、成功后逐表行数比对与基线行校验。空库可由命令自行装入与 Gateway 首启相同的 70 表 schema。
- `store mysql-copy` 现在把 **数据目录与库一起搬**，并自动处理自引用外键：`inventory_machines.host_asset_id` 这类父子环先以 NULL 写入、同一事务内回填，外键约束全程保留、搬完约束集合不变，真环则 `mysql_copy_parent_cycle` 点名行失败；`-source-data-dir`/`-target-data-dir` 搬运 `artifacts/` 与 `skills/` 两棵树，逐文件比对 sha256 与字节数，缺文件（点名 `run_id`/`item_id`/`slug`）整笔回滚并清掉已落盘的目标文件；旧库记录绝对路径时改写为相对路径并计数。
- CLI 支持 Windows：发布资产新增 `doops-windows-amd64`（与 darwin/linux 同一校验链进 `checksums.txt` 与发布验证）；`git_transport` 的平台相关部分拆成按 OS 编译的辅助层，Windows 侧用 `LockFileEx` 替代 `flock`、`CREATE_NEW_PROCESS_GROUP` 替代 `Setpgid`、`TerminateProcess`/`GetExitCodeProcess` 替代按进程组的 `kill`，`GIT_CONFIG_GLOBAL` 用 `NUL`。`install.sh` 把 `mingw*`/`msys*`/`cygwin*`（Git Bash）识别为 `windows`，CLI 仍装到规范路径 `~/.local/bin/doops`，另附 `doops.exe` 供 PowerShell/CMD 经 PATHEXT 解析；Windows 上中断清理只终止 git 主进程，不杀整棵进程组树（已写入安装手册边界说明）。`build-cli.sh --all`、`build-cli-release.sh`、`verify-published-cli-release.sh` 与发布契约测试的产物清单同步收录该资产；`x/crypto` 空引用从 go.mod 移除，`x/sys` 提为直接依赖。

### Fixed

- `store mysql-copy` 不再对全新/未迁移的 SQLite 快照误报 schema 不匹配：本版本原生 schema 有、该部署从未创建的表只在目标端为空时逐表记为 `native_schema_only` 并跳过，目标端有行即 `mysql_copy_destination_stale` 点名表与行数；`--dry-run` 与正式运行共用同一判定和退出码，31 表的全新活库可以直接割接到空库。

## [0.3.36] — 2026-11-24

### Added

- Gateway 支持 **MySQL 存储后端**（可选，默认仍为 SQLite）：设 `DOOPS_GATEWAY_STORE=mysql` 与 `DOOPS_GATEWAY_MYSQL_DSN` 后，空库启动时自动建 70 张表并写入 schema 基线台账，Skill 包与巡检产物改由 `DOOPS_GATEWAY_DATA_DIR` 存放；启动期校验数据库字符集与会话排序规则，DSN 覆盖排序规则或库内存在异构排序规则的表时启动即失败并点名。Skill 巡检、指标时序与对比、凭据全生命周期、目标资源清单同步均已在真机 MySQL 8.4 上验证；既有 SQLite 数据可经 copier 搬运，生产割接前仍需从活库重新抓快照并先在空库演练。

### Fixed

- Skill 驱动的巡检不再把「写入 N 条指标」显示成 0：这些运行的指标实际写进了趋势表并能查历史曲线，但运行摘要只统计旧策略快照，控制台在缺少摘要时就会报 0。现在按本轮真正落库的指标行数统计（指标点、桥接快照与策略快照）。
- 巡检保留策略被节流跳过时不再静默：每个 15 分钟窗口的第一次跳过会打一行 `monitor retention deferred`，说明上次扫描距今多久、产物与指标两个窗口各保留多少天，强制扫描后重新计算窗口。此前设置保留天数后，启动后的头一次巡检必然被跳过且不留任何日志，运维只能误判成「保留策略没生效」。
- MySQL 后端下巡检与目标资源同步此前报 `Error 1267 Illegal mix of collations`、控制台目标清单一直停在第 1 版：现按数据库默认排序规则协商会话（JSON_TABLE 派生列取会话排序规则），并在启动期校验会话、每张表、每个文本列的排序规则都等于数据库默认；DSN 覆盖、表级或列级不一致都会启动即失败并点名，驱动不认识的排序规则（如 `utf8mb4_0900_bin`）也会被直接拒绝而不是留到运行期报错。

## [0.3.35] — 2026-11-24

### Fixed

- 交互终端的 **Ctrl-C 恢复真正中断**：Agent 被 systemd/Kubernetes 以忽略 SIGINT 的方式拉起时，PTY 里的 `bash -l` 会继承 `SIG_IGN`，此前按 Ctrl-C 只回显 `^`C、前台 `sleep` 不结束、提示符也不回来。现在 Agent 在启动终端 shell 前把 SIGINT 从「忽略」改成「由 Agent 接管」（被接管的信号在 exec 时会恢复默认处置），子 shell 与嵌套进程都拿回默认 SIGINT；Agent 自身的优雅退出行为不变。

## [0.3.34] — 2026-11-24

### Fixed

- 控制台不再把「未执行任何巡检项」的巡检运行显示为通过：请求了不存在的 Skill 会在提交时直接报 `unknown_skill` 并列出不认识的 slug；在线目标一个巡检项都没执行时，运行结果记为失败并说明原因（请求的 Skill 未解析到可执行包、未指定任何可执行内容或目标无适用资产）。
- 旧 Agent 打开交互终端时不再显示英文 RPC 错误：0.3.33 只识别 Agent 自拒（`unknown doops action for tool: doops_terminal`），现在 Gateway 转发层的 `Unknown tool over WS: doops_terminal` 也归到同一句「该 Agent 版本不支持交互终端（需 Agent ≥ v0.3.32）」提示。

## [0.3.33] — 2026-11-24

### Fixed

- 交互终端不再把「连接交互式终端…」占位提示留在终端首行：连接状态仍在页签标题行显示，终端区只输出真实 PTY 内容。
- 目标 Agent 版本低于 v0.3.32（没有 `doops_terminal`）时，交互终端明确提示「该 Agent 版本不支持交互终端（需 Agent ≥ v0.3.32），请先用「命令」页签或升级该 Agent」，不再原样抛出 RPC 错误文本。

## [0.3.32] — 2026-11-24

### Added

- 控制台「终端」新增 **交互终端**（默认页签，另一页签为保留的「命令」）：直连 Agent 上的真实 PTY（`doops_terminal`），`cd`、`export`、`top`/`vim` 等全屏程序和 Ctrl-C 都按正常终端行为工作，刷新页面后可以用原 `term` 续接同一 shell，不再需要为每条命令启动新进程。终端绑定当前控制台会话，其他会话无法读取、写入或关闭它；Agent 每个会话最多 4 个、全局最多 32 个，空闲 30 分钟自动回收，「断开」会 `close` 掉 shell。旧版 Agent 没有该工具时给出明确失败提示，「命令」页签仍可用单条 `doops_shell` 执行。

## [0.3.31] — 2026-11-24

### Added

- 智能巡检改为由内置 **Skill 包** 驱动：内置 8 个巡检 Skill（虚拟机、容器运行时、Kubernetes 集群、应用站点、软件包漏洞、代理与暴露面、数据库、SSH 主机），每个包含 `SKILL.md` 与 `scripts/inspect.sh`，随镜像以真实目录嵌入并在首次运行时落盘到 `<dbDir>/skills/`，控制台可直接查看脚本内容并在线试跑。
- 「巡检详情」新增 **「与上次对比」** 与 **「历史趋势」** 两个面板：前者展示指标增减与检查项的新增、消失、变化，后者按 Skill 与节点展示时间序列；后端新增 `/v1/monitor/metrics` 时序接口，指标点写入 `inspection_metric_points`。
- 巡检产物改为 **File-First** 落盘：产物写入 `<dbDir>/artifacts/<日期>/<run_id>/<item_id>/`，数据库只保留路径、sha256、字节数与截断标记；单个产物文件超过 256 KiB 会被截断并注明原始字节数。
- 巡检详情在产物已被保留策略清理时不再空白或报错：接口显式返回 `artifact_state=missing`，页面正文区给出「产物缺失」与保留策略说明，可通过调整保留天数或重跑巡检恢复。
- 巡检产物详情新增 **图表可视化**：按产物 `charts[]` 渲染水位条（`bar`）、半圆仪表（`gauge`）与折线（`line`），颜色取该序列 `status` 的最差色调，超过 `max` 的条目标注「超额」；`max` 缺失或非正数时按序列最大值归一化，指标值非数值时跳过不画，未知类型或空数据整块不显示；产物已被清理时只保留指标与检查项记录，不画图表。演示模式（`/console?demo=1`）的机器巡检产物带一份图表，便于直接查看效果。
- 巡检产物与指标点开始按生命周期清理：产物默认保留 30 天、指标点默认保留 90 天（趋势图因此连续），每个巡检计划最近 50 次运行无条件保留，正在运行的巡检不会被清理；清理先删磁盘产物再删索引记录，目录删不掉时记告警并放弃该索引行，不影响下一轮。可用 `DOOPS_MONITOR_ARTIFACT_RETENTION_DAYS`、`DOOPS_MONITOR_ARTIFACT_KEEP_RUNS`、`DOOPS_MONITOR_METRIC_RETENTION_DAYS` 调整。
- 巡检产物顶层 `series_points` 数组现在会桥接进「Agent 监控」时序（`asset_monitor_series` / `asset_monitor_samples`）：Skill 产物按 `MonitorInspectSeriesPoint` 契约声明的点位经与手工上报相同的校验后入库，数据库巡检 Skill 已声明输出 `db_tps`（`tx/s`）与 `db_lock_waits`（`waits`）两项数据库指标，控制台「数据库」类型资产可直接渲染对应曲线。
- 平台管理新增 **「敏感词」** 页签与 Gateway 侧统一过滤器：同一规则表按「全部 / 提示词 / 命令」作用域过滤用户提交的提示词（含 dosql 直接执行的 SQL 正文）及 `doops_shell`、`doops_bg`、`doops_ssh` 原始命令，忽略大小写与连续空白；命中时以 `sensitive_prompt_blocked` / `sensitive_command_blocked` 拒绝并向审计写入 `blocked` 记录，不向终端回显命中词。支持按用户或 Agent 目标（集群 + 可选实例，空实例表示整个集群）配置白名单，规则与白名单持久化于 `<dbDir>/sensitive-filter.json`；过滤器带全局总开关且**默认关闭**（升级后同样保持关闭），管理员可在页签顶部显式启用，关闭时规则与白名单保留但不拦截任何请求（`PATCH /v1/admin/sensitive-filter`）。Agent 侧静态 `commandDenyRules` 继续负责 AI 自发 Bash 与结构化 K8s 命令。

- 「部署包」面板的新建/未保存内容以草稿行显示在列表顶部（带「未保存」标记），可直接打开继续编辑，也可丢弃而不触碰 Agent 上的文件。
- 「部署包」上传新增 **停止** 与 **继续上传**：停止会中断当前分片，未完成的文件单独收集，点「继续上传 N 个」只重试这些文件，不再需要整批重来。

### Changed

- 「部署包」的删除文件/目录、清理工作区改为先弹确认框（清理影响整个工作区与 Git 裸仓库），按钮按危险操作样式呈现；上传、保存、新建、清理互斥，执行中的操作不会再被并发点击打断。
- 「部署包」的文件错误改为中文说明（超出大小限制、二进制/非文本文件、路径越界、文件不存在、权限不足、磁盘已满、shell 退出码），不再直接抛出 Agent 原始报错。

### Fixed

- 修复「部署包」读取失败仍进入编辑态、可能用空内容覆盖原文件的问题：读取报错时保持浏览态并给出原因；切换文件前把未保存内容转成草稿，不再静默丢失。
- 修复没有在线 Agent 目标时点击「资产台账」没有反应、也没有提示的问题：导航被拒绝，并在目标选择器就地显示「当前没有可用的 Agent 目标，请选择在线目标」；部署向导与工作台目录在无目标时仍可正常打开。
- 修复拖拽上传时遮罩偶发不消失的问题（按拖入/拖出计数判断，不再依赖 `dataTransfer.types`）。

- 修复真实链路上点「停止」后终端与 AI 执行栏把取消报成执行失败（`execution_outcome_unknown`）的问题：Gateway 确认取消（`remote_canceled`）后不再显示红色「远端终态未确认」，改为黄色「已停止：Gateway 已确认取消，但没有回传最终输出；命令可能已经执行了一部分，请先核对实际状态」，并立即解锁输入；Gateway 对被打断命令「结果未知」的语义没有改动。

- 手动巡检请求只接受 `skills`，`strategies` 与 `ssh_hosts` 字段已移除并返回明确错误提示，前端同步停止发送这两个字段。

### Removed

- 移除内置原生策略采集器（`vm_host`、`ssh_host`、`k8s_cluster`、`container_runtime`、`app_service`、`database_service`）与 `doops_monitor_inspect` 工具，巡检能力改由对应 Skill 包提供（磁盘 I/O 与 Kubernetes 资源用量两项指标已随 Skill 包补齐，采集口径与降级行为见巡检设计文档）。

### Fixed

- 修复控制台终端「停止」等于没点的问题：`tools/cancel` 的应答（`canceled:true/false`）此前被整条丢弃，停止既不确认也不报错；现在终端依次给出「已请求停止」「远端已确认取消」或「停止没有生效：…」，并保持命令锁定直到真实终态，浏览器侧等待时间由 15 秒放宽到 35 秒（Gateway 侧确认窗口为 30 秒），不再把成功的停止误报成「远端终态未确认」。连接建立前后点停止都不会再被静默丢弃。
- 修复终端成功后硬编码「✓ 完成，退出码 0」而 `doops_shell` 成功并不返回退出码的问题：只有 Agent 真的给出退出码时才显示「✓ 完成，退出码 N」，否则显示「✓ 完成」；流式输出按行缓冲后再追加，不再在分片边界插入假换行，单次命令输出超过 20 万字符会截断并提示。
- 修复「AI 助手」主动停止被记成红色失败的问题：Gateway 确认取消的回合现在以 CANCELLED 结束，不再把会话标成 FAILED 或追加一条重复的错误时间线；未能确认的停止仍如实标为失败并保留「远端终态未确认」。
- 修复「后台运行任务」对已结束任务点「停止」报红的问题：Gateway 返回 404/409 时显示「任务已结束」，演示模式同样返回真实结果；提交后台任务后的提示改为指向「后台任务」页查看或停止。
- 修复「AI 助手」回合在其他标签页无法中断的问题：回合在后台运行时，控制台顶部常驻「AI 助手正在执行任务」提示条，可直接「停止 AI 任务」或「查看」，不再需要在被锁住的切换操作上先切回「AI 助手」才能找到停止按钮。
- 修复 Gateway MySQL 迁移中 `agent_status` 等表在真机导入时报 `Error 1364` / `Error 1048` 的问题：补齐缺失列与默认值，并对 TEXT 列按运行时方言显式赋值。
- MySQL 后端下重复写入的冲突处理此前完全不可执行（SQLite 的 `ON CONFLICT` 语法在 MySQL 上直接报错）：31 处全部改为按原语义生成 `ON DUPLICATE KEY UPDATE`，冲突键沿用原语句目标，`DO NOTHING`、条件更新与 `max()/min()` 各自保持等价语义；SQLite 路径行为不变。
- 修复 MySQL 后端下两处会**静默改坏数据**的写法：审计错误拼接 `error || '; ' || ?` 在 MySQL 默认 `sql_mode` 下是逻辑 OR，会把错误文本记成 0/1，现由方言层按后端生成 `CONCAT()`（NULL 语义与 `||` 一致，不用会跳过 NULL 的 `CONCAT_WS`）；四处 `INSERT OR IGNORE` 改为自赋值 `ON DUPLICATE KEY UPDATE col = col`，已存在的行不再被覆盖（SQLite 路径行为不变）。
- 目标清单卡片的资源类型补齐「容器」中文标签（后端观测到的 `container` 此前回退成英文 `container · Agent 观测`），「最后同步时间」更正为「最后观测时间」（展示的确实是 Agent 观测时间），并去掉「Agent 不支持同步」下与徽章矛盾的「已应用版本」一行。
- Gateway 的 MySQL 离线迁移补齐 JSON 展开与聚合的方言渲染：`json_each` 与 `json_group_array` 语句不再以 SQLite 语法进入运行时审计清单，数组聚合顺序改由读取端统一排序，坏 JSON 仍在解析处被两种数据库拒绝。

## [0.3.30] — 2026-11-24

### Fixed

- 修复 v0.3.29 升级到该版本的 Agent 上 `exec`/`ask`/shell/k8s/helm 等远程操作全部返回 `target_manifest_unavailable` 的问题：数据库观测项的 Key 采用 `命名空间/服务/引擎` 层级格式，但快照校验的元数据令牌规则不允许 `/`，Agent 端 `invalid_agent_observations` 被 Gateway 折叠成统一错误。校验改为按 `/` 分段逐项校验层级 Key；名称与身份的校验规则不变。
- 执行清单钉选降级：资源同步失败（迁移缺失、快照不可用等）不再否决 `exec`/`ask` 等执行调用——目标资源清单只用于审计引用与提示词事实，不是授权门控；同步失败时本次调用不带清单继续执行并在 Gateway 日志记录原因。

## [0.3.29] — 2026-11-24

### Fixed

- 修复审计清理（`audit purge` / 保留期任务）按文本 `started_at` 比较截止时间会把截止点之后近 1 秒内的审计行误删的问题：RFC3339Nano 在整秒处省略小数部分，`.5Z` 字典序小于 `Z`；改为按毫秒整数列 `started_at_ms` 比较，与列表筛选口径一致。
- 修复审计清理回执无法写入终态时可能残留一条 `running` 回执的问题：丢弃回执改为带重试并在失败时把错误一并返回，不再静默留下「看起来仍在执行」的清理记录。

## [0.3.28] — 2026-11-23

### Added

- 新增真正的 **「MCP 管理」**（`?view=assets&area=mcp`、Gateway `/v1/mcp-servers` 与 Agent 内部工具 `doops_mcp_sync` / `doops_mcp_inspect`）：统一管理内置 MCP（`doops`、`dosql`）与用户接入的自定义 `stdio` / `http` / `sse` MCP 服务；支持在在线 Agent 上执行真实 MCP JSON-RPC 2.0 `initialize` + `tools/list` 探测（返回实测延迟、服务端版本与完整工具 Schema），并将自定义 MCP 原子同步至 `/root/.agent/doops-mcp-servers.json` 并合并写入 `/root/.agent/settings.json` 与 `do-agent` 允许工具列表（保留模型配置不变），供「AI 助手」与「智能巡检」直接调用。
- **「Skill 管理」** 升级为共享能力中心：Gateway 侧将 Skill 正文与附属脚本迁移至本地文件目录存储（`<dbDir>/skills/<slug>/`）并在 SQLite 仅保留轻量元数据索引（兼容旧库记录回读）；新增「Agent 运行态 Skill」页签（通过 `doops_skills_inspect` 实时扫描目标 Agent `/root/.agent/skills/`，区分平台托管与镜像内置 Skill）以及卡片内 **「在线试跑验证」**（选节点与可选提示词原地触发真实执行并内联展示动态 Markdown + JSON 产物）。
- 巡检引擎（Gateway `monitor_schedules` / `monitor_runs` / `monitor_run_items`）新增通用的 **Skill + 提示词（`prompt`） + 任意直接命令（`command`）** 执行与产物持久化能力：支持在目标 Agent 上通过 `doops_agent_prompt`、Skill 内置脚本或经审计的 `doops_shell` 执行任意巡检命令，并自动解析与持久化 `artifact_format`（`json` / `markdown+json` / `markdown` / `text`）、`artifact_markdown`、`artifact_json` 与脱敏 `raw_output`。
- 控制台新增无硬编码字段的 **动态巡检产物可视化器**（`InspectionArtifactViewer`）：可对任意结构的 JSON 与 Markdown+JSON 巡检产物自动生成 KPI 指标卡、百分比水位条、状态徽章与动态推断列表格，支持在「可视化 / Markdown / JSON」间切换及一键复制下载。
- 「部署包」页的 Markdown 文件支持 **编辑 / 预览** 切换：预览复用控制台同一套 Markdown 渲染（禁用图片），源文件仍按原文保存。
### Changed

- 一级导航「文件」更名为 **「部署包」**（`?tab=files` 不变），并移除该页没有实际作用的「检查部署」按钮；部署检查仍通过 CLI `doops check` 与 Agent 工具完成。
- 精简 **「智能巡检」** 与 **「态势感知」** 页面并彻底清理冗余配置与演示残留：
  - 删除无后端支撑的 `inspection-mcp-panel`、`inspection-mcp-store` 与 `asset-inspection-panel` 文件；「智能巡检」仅保留「执行与记录」与「定时计划」两张纯巡检页签，移除临时 SSH 表单、硬编码告警阈值、按标签筛选、旧策略复选框及演示 HTML 报表入口，统一聚焦 **目标 + 关联 Skill + 巡检提示词 + 可选直接执行命令**。
  - 登录页移除「进入演示模式」按钮，默认直连真实 Gateway；`HolographicCore3D` 移除硬编码演示默认节点，无在线节点时如实展示空态；「态势感知」与报告生成器全部改为基于 Gateway 真实采样、实时阈值告警与巡检产物输出。

### Fixed

- 修复「部署包」页「上传文件 / 上传文件夹」在部分浏览器与内嵌 WebView 中点击无反应的问题：入口改为原生 `label` + `<input type="file">`，由浏览器直接唤起选择器，不再依赖脚本 `input.click()`；同时支持把文件或文件夹直接拖入页面，执行中拖入会提示原因而不是静默忽略。
- 修复「AI 助手」会话里执行轨迹的工具分组在长链路调用中反复自动展开／收起的闪烁问题：分组一旦开始执行就保持展开，直到用户手动收起（`@agent-cloud/agent-ui` 0.3.52 仓库内 patch），桌面端用户面与本页开发者面行为一致。
- 修复非演示（真实后端）模式下巡检与态势感知错误套用演示规则模板（如硬编码 `83.8%` 内存压力与演示模型文案）的问题；真实模式下仅呈现来自 Gateway 与 Agent 的真实巡检结果与产物。
- 只读 `ask` 不再因一次被恢复的调用而整轮报 `doagent_tool_failed`：`mcp_doops_k8s_read`、`mcp_doops_web_read`、`mcp_doops_kb_read`、`mcp_dosql_read` 因参数无效在协议层被拒绝（`mcp_error`，工具未执行），以及 `Bash` 命令非零退出（`command_failed`），在同名工具的后续成功调用后视为已修正，与 Helm 部署对未执行校验失败的修正规则一致。超时、取消、工具执行失败（`mcp_tool_error`）、被策略拒绝的命令、没有后续成功的失败，以及不同工具的失败仍按失败上报。
- Agent 的 `mcp_doops_k8s_read`、`mcp_doops_web(_read)`、`mcp_doops_kb_read`、`doops_helm` 与 DoSql 工具在拒绝非法 `operation` 时，错误信息现在列出全部合法取值，模型一次重试即可自纠，不再因反复猜测操作名耗尽调用。

## [0.3.27] — 2026-11-23

### Fixed

- 机器台账的「探针覆盖率」在读取失败时显示原因并支持重试。台账读取成功且有可见机器时才显示覆盖率。

### Added

- 控制台新增独立一级入口 **「Skill 管理」**（`?view=assets&area=skills`）及 Gateway `/v1/skills`、Agent 内部控制面同步工具 `doops_skill_sync`：支持同时管理 **系统 Skill**（预置 8 项主机/SSH/K8s/容器/Web/数据库及违规代理与补丁安全巡检 Skill，管理员可在线编辑、启停及一键恢复默认）与 **自定义 Skill**（支持用户上传 `.md` 或包含 `scripts/`、`references/` 的 `.zip` Skill 包，或在线创建编辑，原子同步至在线 Agent 的 `/root/.agent/skills/<slug>/`）；**巡检引擎全面升级为系统驱动 Skill**，定时巡检计划与即时巡检可直接选择系统或自定义 Skill 驱动执行并回传结构化巡检报告。
- 控制台新增独立一级入口 **「态势感知」**（`?view=assets&area=situation`），以 **业务系统 → 应用/数据库 → Kubernetes 集群 → 机器资源** 为整体架构，提供「全局态势大屏」（含可拖拽 3D 态势核心、3D 四层悬浮架构、3D 等轴测资源柱阵及多维度安全报表）、「业务→集群→机器拓扑」（3D 立体分层拓扑）与「机器与集群资源」视图；非演示模式下仅呈现真实 Gateway 接口数据。
- 控制台新增独立一级入口 **「智能巡检」**（`?view=assets&area=inspection`），统一收口「Skill 驱动巡检与记录」「安全巡检 MCP 服务」（支持独立开/关、单项与联合巡检、自定义接入，并区分 DoOps 原生直采与外部安全 MCP）和「周度合规与修复台账」。
- 新增项目验收与功能覆盖操作手册 [DOOPS_ACCEPTANCE_USER_MANUAL.md](backend/docs/DOOPS_ACCEPTANCE_USER_MANUAL.md)。

### Changed

- 精简 **「智能巡检」** 页面结构：移除重复二级标题与重复按钮，将原堆叠视图拆分为「执行与记录」「定时计划」「安全巡检 MCP」「合规台账」四张聚焦页签；默认页收敛为单行发起工具栏（Skill 勾选面板与临时 SSH 按需展开）+ 首屏巡检记录表，定时计划的高级阈值折叠收口。
- 优化 **「态势感知」** 呈现逻辑：重构为「态势定性与风险聚焦 → 业务/应用/集群/机器四层联动影响追踪 → 立体资源水位与根因处置」三段式布局；默认采用高清标准分层（支持一键切换 3D 立体/俯瞰与「仅看异常链路」），点击或悬停节点实时高亮上下游影响链；3D 态势核心新增标签碰撞避让与点击联动，统一真实口径消除集群/探针数字矛盾，空层折叠为紧凑引导条，并去除重复的巡检历史轨迹表。
- **「AI 辅助填写」**收口为仅在资产录入与编辑表单（机器、集群、业务系统、数据库、网站、镜像及个人资产登记）出现，不再挂载于登录、巡检、Skill 管理、平台管理与通用弹窗表单。
- **「平台监控」**回归纯粹的 Agent 维度（保留「平台总览」「Agent 节点」「使用排行」「运行与异常」四项页签）；「机器台账」移除重复的巡检页签、「业务系统」移除重复的拓扑页签、「目标运维 → 后台任务」回归当前目标 `exec --bg` 托管任务视图，彻底消除跨菜单功能重复。

## [0.3.24] — 2026-11-23

### Security

- Gateway 公网 Proxy 和 Git 隧道的审计摘要及活动操作不再记录请求 URL；公网 Proxy 不再回显底层错误。已有审计不变。

### Added

- Gateway 新增优雅停机排空与活动操作观测：支持 `-shutdown-drain-timeout`（默认 `2m`）在收到 `SIGTERM`/`SIGINT` 时等待在途操作结束，排空期间 `/health` 返回 `503`、新操作快速拒绝（RPC `-32010 gateway_draining`，HTTP `503` + `Retry-After: 5`）；`deploy-gateway.sh` 同步配置 systemd `KillSignal=SIGTERM` 与 `TimeoutStopSec=150`。
- Agent 反向隧道在普通断线或拨号失败时启用指数退避与 `[0.5x, 1.5x)` 随机抖动（上限 `30s`，稳定在线超 1 分钟重置），避免 Gateway 重启后所有 Agent 同秒重连冲击。
- 统一监控与策略巡检闭环引擎：Gateway 新增 `monitor_schedules`、`monitor_runs`、`monitor_run_items` 与 `monitor_resource_snapshots` 持久化结构、`-monitor-tick` 定时调度循环与 `/v1/monitor/{overview,resources/history,schedules,runs}` 接口；通过内部工具 `doops_monitor_inspect` 按目标下发资产清单至 Agent，Agent 依据资产类型自动执行 `vm_host`、`ssh_host`、`k8s_cluster`、`container_runtime`、`app_service` 与 `database_service` 六类只读策略，离线目标计入缺口而非通过，采集指标同步桥接至 `/v1/assets/monitor` 触发规则告警；控制台原左侧「后台任务」入口升级为「自动化」，统一承接「定时巡检与记录」与「后台运行任务（`exec --bg`）」，「平台监控」同步提供「系统资源监控」与「巡检任务与记录」页签，「Agent 监控」支持一键全策略巡检采集。
- 控制台表单提供「AI 辅助填写」：本地模型生成建议，可逐项确认；凭据载荷不参与，填入不提交。

- 机器台账标签支持 `key=value` 键值格式与分组交集筛选；「机器台账」新增「探针覆盖率（100%）」视图（含未绑定/离线/超时缺口分类、批量隧道补采与 CSV 导出），并整合「纳管覆盖率 (80%)」「智能巡检」及「业务系统 → 分层拓扑图」入口。
- 应用级监控新增响应时间（`response_time_ms`）、并发连接数（`active_connections`）与错误率（`error_rate`）指标：支持在线 Agent 原生探测已登记站点及回环 nginx `stub_status`（`mode=apps`），宿主采集器同步补齐 `--http-probe` 与 `stub_status` 活跃连接采集。
- Linux 宿主采集器支持按块设备采集读写 IOPS、吞吐和平均延迟；新增 Agent 隧道原生虚拟机/主机（`mode=host`，含 CPU、内存、内核、网卡、挂载点与整盘 I/O）与运行中容器（`mode=containers`，支持 Docker / nerdctl / Podman 的 CPU、内存与 `memory_limit`）监控采集，控制台「Agent 监控」与「机器台账」可直接触发观测、查看内存上限占比并设置阈值。
- 知识库新增 `doops_kb` 工具（`list`/`read`/`write`/`delete`）和只读的 `mcp_doops_kb_read`：普通 ask 会话可以直接查目标上由操作者维护的运维文档，写回仍走控制台或授权路径。删除改为移动到 `.trash/` 并按会话区同一过期时间清理；新增每库 500 篇、256 MiB 和单篇 1 MiB 的配额。

### Changed

- Gateway 消除全局锁内访问单连接 SQLite 的阻塞路径：`AgentRegistry.Register` 改为按目标串行并在锁外写库，`beginExecution` 将 `MarkExecutionDispatched` 移出双锁后复核，`AgentRegistry.Wait` 快路径改用读锁；WAL 模式下新增独立只读 SQLite 连接池承接鉴权/授权/登记/审计/目标查询，心跳落库合并为每 30 秒单事务批量写入。
- 重做控制台「平台监控」并补齐 Gateway 持久化与 `/v1/platform-monitor` 汇总接口：持久化离线 Agent 版本（`release_commit`）、上下线连接事件、分钟级并发排队水位、脱离后台任务（重启未完成任务恢复为 `outcome_unknown`）、`doagent` 大模型 Token/模型消耗与 `audit_events` 毫秒时间窗索引，支持按 `1h`/`24h`/`7d`/`30d` 查看调用与并发趋势、动作/模型分布、目标与账号排行及运行异常追踪。
- 调大控制台和公开页的正文、导航、表单及小字，知识库编辑器和 AI 助手沿用同一字号层级。恢复登录会话时，居中提示改用醒目的状态标题。
- 控制台知识库改用 `doops_kb` 读写，根目录由 Agent 返回而不是写死 `/root/kb`；预览不再加载远程图片，镜像不再下发 `docs/reviews`。
- 凭据列表用中文展示状态、版本和目标；编号与内容摘要收进详情。

### Fixed

- 共享 Gateway 部署可重复指定 `--verify-target`，按路由检查基线和重连身份，避免单个在线 Agent 掩盖其他已列出目标的掉线。
- DoSQL 批次出错时，版本日志保留已确认的 DDL 部分提交；旧日志的版本摘要可回读隐式提交数，无需改写历史。

## [0.3.23] — 2026-11-22

### Fixed

- 修复 `deploy-gateway.sh` 在 `--allow-unenrolled-credential-delivery` 校验中引用未展开变量、导致部署中止的问题；该开关仍要求同时使用 `--allow-open-agent-registration`。

## [0.3.22] — 2026-11-22

### Added

- 管理员可给机器打标签；机器台账与 DoOps Skill 支持按多个标签取交集，仅搜索当前账号可见的机器，不返回机器登录密码。
- 机器台账支持按筛选范围或单台机器发起主机巡检。列表显示采样时间、CPU 和内存状态，可从同一行打开该机器的监控详情。

- AI 助手空会话提供 DoOps 常用提示词：运行巡检、发布与交付、网站与数据库。点击填入草稿，编辑后再发送。
- `/console` 的视图、页签、资产台账范围、目录筛选和发布小节写入 URL：刷新后保留、浏览器前进/后退可恢复、链接可分享，不包含 token 或会话凭据。「平台管理」页签同步到 `?tab=`。
- 数据库、网站和镜像台账页与 Kubernetes 集群台账在已选在线 Agent 时可「直接操作当前目标」进入实时运维面板，演示模式可直达这些面板。
- 「Agent 概览」新增节点信息卡片：读取 uname、负载、内存、磁盘和 kubectl、容器运行时等工具链可用性，以徽标汇总展示。
- AI 助手头部新增「历史会话」菜单：从本人审计记录汇总当前目标的 `console-` 会话，显示最近活跃时间和记录数，点击即切换。
- 文件面板支持 64 MiB 内的任意文件上传（3 MiB base64 分片 + 远端 SHA-256 校验原子落盘）和单文件分块下载；行内提供删除、重命名、新建目录操作，均直接提交。
- `exec --bg` 现在把 `doops_bg` 交给 Gateway 托管（`detach`）：CLI 或浏览器断开后任务仍运行到真实终态；新增 `doops task list|status|stop` 查看和停止本人后台任务，Ctrl-C 只释放本地流并提示查询命令。
- 控制台新增目标页签「后台任务」：列出本人在该目标上的托管任务、运行中自动刷新、可查看输出并直接停止；终端新增「后台运行」按钮，Gateway 不支持 `detachedBackground` 或目标离线时禁用。

### Changed

- 「资产」集中数据库、网站、Kubernetes、镜像和凭据。Kubernetes 复用集群台账；物理机和虚拟机统一从「机器台账」进入，按类型筛选。数据库、网站和镜像用专属字段登记，按管理目标共享，旧个人登记不自动公开。平台管理移至独立页面，统一提供管理员功能和 Agent管理。

- AI 助手空会话页：输入框只保留一层圆角聚焦边框，去掉装饰吉祥物和空白占位；提示词分类改为低调的选中样式，模板卡片两行显示，模板开头直接写检查内容，不再重复标题。会话视图拉开层级：消息正文 15 px，用户消息带浅蓝底；工具行标签改为正文色，命令改用等宽字体，运行中、等待和失败状态用对应的状态色；超宽屏会话列放宽到 1024 px；弹出菜单搜索框不再出现方形聚焦框。
- 控制台把 `@agent-cloud/agent-ui` 从 0.1.4 升级到 0.3.52：AI 助手改用工作区模式（轻量、工作、代码、目标、终端）、统一输入框与「Execution trace」抽屉，工具行继续显示文本进度，执行证据不再在会话中重复渲染。
- 修复模型在 Agent 启动后下发时，AI 助手仍把模型显示为 `unconfigured` 的问题。
- 离线 Agent 保留完整工作区入口，支持查看审计和历史指标，重新连接后自动恢复当前工具。
- 主导航移到左侧，菜单使用深色背景和高对比度文字。桌面常驻侧栏，窄屏从左上角「菜单」打开抽屉。在线与离线 Agent 共用工作区的资产和监控页面。
- 首页集中展示运行统计、集群概览和近期活动，不再重复左侧菜单的五个工具与接入入口。单台机器状态保留在「Agent 概览」。控制面监控支持按目标浏览指标。
- 控制台先选择 Agent，再进入该目标的运维、资产和监控。平台控制面展示汇总监控，并支持管理员按机器、集群或业务系统为多个 Agent 分配资产。
- 放大控制台顶栏的 DoOps 标志。监控页缺少采集目标时显示范围内的机器数，并提供机器台账入口。
- 控制台统一使用主题下拉菜单，看板只有一个可选范围时直接显示范围名称。
- 平台和集群共用资产看板，切换范围时保留当前页签。机器、集群和业务系统归入资产台账。目标运维合并重复快捷入口，AI 助手和终端归入操作台。
- 机器台账支持粘贴带分组的服务器清单，核对管理 IP、内网 IP、SSH 端口与账号后批量导入，可选保存机器登录凭据。
- 本机 3000 端口的控制台登录页默认连接 `http://127.0.0.1:42222`。
- 提高深色登录页的文字对比度，调亮输入提示、错误信息和博客链接。
- 引入 shadcn/ui 风格组件层（Radix Primitives + Tailwind v4，样式沿用现有主题）：布局原语 `Stack`/`Inline`/`Grid`/`Container`/`Spacer`、`Card`、`Badge`、`Separator`、`Tabs`、`Tooltip`、`ScrollArea`、基于 `react-resizable-panels` 的 `ResizablePanelGroup`，以及统一的 `cn()` 类名合并。首页统计卡片、两栏布局和状态标签改用这些组件。
- 控制台导航、目标选择器和 AI 助手的状态与模型标签统一使用 14 px 字号。
- 知识库与文件页切换菜单、目标或会话后保留未保存草稿；文件与知识库操作执行中锁定目标、会话和导航切换。
- 升级控制台知识库与 Markdown 组件：渲染层引入 `Streamdown`（内置 Shiki 多语言高亮、交互式 Mermaid 图表、KaTeX 数学公式、CJK 中文排版、表格导出与提示块），数据库和网站结果继续以纯文本展示外链图片；「知识库」编辑器引入 `CodeMirror 6`，提供快捷格式与运维块插入工具栏、快捷键（`⌘S` 保存等）、可拖拽分栏预览、文档筛选与目录大纲导航。

### Fixed

- 控制台「知识库」保存改为先写同目录临时文件再替换，单篇上限与读取上限对齐为 1 MiB：超限时提示拆分，而不是写入后在会话里读不回来；保存前比对节点上的最新版本，被其他会话改过时可选择覆盖或重新加载；有未保存修改时关页给出提示；预览不再加载远程图片。
- 文件、知识库、数据库、网站、Kubernetes、镜像、节点信息或 AI 助手执行栏有操作在运行时，菜单、页签、会话切换和浏览器后退现在一并锁定，不再只对终端生效；操作结束后提示自动消失。
- session 输入框改为按 Enter 或移开焦点后才切换会话，输入过程中不再逐字重建面板，也不会在目标上按半截名称创建工作区；文件页有操作在运行时该输入框禁用。
- 文件页保存期间继续输入的内容保持为未保存草稿；上传失败时显示失败文件和原因；上传与删除、重命名、下载、新建目录不再同时进行；快速切换目录时不再显示较早请求的结果。
- 「Agent 概览」切换目标后不再显示上一个目标的节点信息；AI 助手「历史会话」最多汇总最近 1000 条审计记录，超出时给出提示。
- 浏览器禁用本地存储时控制台仍可登录和使用，只是不记住 Gateway 地址和引导状态。
- AI 助手在独立 Docker 或 Linux 原生目标上巡检不再因 `mcp_doops_k8s_read` 失败而整轮报错：Agent 先探测目标运行时，Kubernetes API 不可达时不提供 K8s 读取工具，改按主机与容器方式巡检。
- 修复 Agent 升级在排队时仍准入新操作、被持续读流量或 shell/apply 负载拖到 `target queue timeout` 的问题；升级等待期间 target 返回 `target busy`，等待结束后恢复准入。
- 修复终端在输入法选词时按 Enter 误执行、按方向键误切历史的问题；非空命令保留原始空白和引号。
- 修复已选在线 Agent 后打开概览或工具仍提示「当前没有可用的 Agent 目标」的问题。
- 固定 DoAgent 0.2.47：命令执行与回放之间保留原始结果和产物路径，重连、重放或续跑后工具证据不再丢失或被截断。
- Helm 直接回滚或卸载中断后尝试观察 release 状态，原操作结果仍为未知。
- 控制台区分目标 Agent 在线状态与 AI 助手会话连接状态。平台资产看板或业务系统台账读取失败时，提示检查对应的数据库和迁移记录。
### Security

- Agent 注册默认要求 enrollment token，并新增 `DOOPS_ALLOW_OPEN_AGENT_REGISTRATION=1`
  环境开关（等价于 `-allow-open-agent-registration`）供没有 enrollment 的私有部署临时开放连接；
  完全没有 enrollment 的私有 Gateway 可再加 `DOOPS_ALLOW_UNENROLLED_CREDENTIAL_DELIVERY=1`
  恢复旧凭据投递（不安全，仅迁移窗口）；未登记的会话默认不再接收模型密钥或镜像仓库凭据，
  `doops targets` 标出未登记目标。升级前先用 `doops-gateway enroll create` 登记现有
  Agent；确有迁移需要时可临时使用 `-allow-open-agent-registration`。
- Gateway 启动时校验 `DOOPS_GATEWAY_SECRET_KEY` 与数据库中凭据密文匹配；不匹配时拒绝
  启动并给出明确错误，运行期解密失败归类为 `credential_key_mismatch` 或
  `credential_ciphertext_invalid`，不再落入通用凭据错误。
- 控制台登录限流使用带 HMAC 签名的浏览器地址，单个用户输错口令不再锁住其他控制台用户；
  登录成功后清除该（地址，用户名）的失败计数。WebSocket 来源校验同时比较主机和端口，
  控制台增加 `frame-ancestors`、`X-Frame-Options`、`nosniff`、`Referrer-Policy` 和
  `Permissions-Policy`，博客 SVG 响应带沙箱 CSP。

### Changed

- 工具时限改为跟随 Gateway `-operation-timeout`（默认 60 分钟），Agent 的
  `DOOPS_TOOL_TIMEOUT` 作为保险上限；Agent 侧超时返回 `agent_tool_timeout` 并记为审计
  状态 `timeout`，不再误报为取消或 `outcome_unknown`。Helm 新增 `toolTimeout`。
- Agent 输出改为分块转发，取消 1 MiB 单行上限；命令已成功退出但仍有进程持有输出管道时，
  只提示输出不完整，不再把结果改成未知。同一进程组残留的后台进程仍会在宽限期后停止，
  但结果按已知退出码返回。
- RPC、Git 和内部调用在目标重连时最多等待 10 秒（`-target-reconnect-grace`），探测类
  调用保持立即返回；Agent 隧道读超时从 20 秒调整为可配置的 90 秒，并在断线时记录被结束
  的执行数量。
- CI 与构建镜像固定 pnpm 10.18.0（`packageManager` + corepack），Go 测试与发布统一使用
  1.25.14（`toolchain`）。

## [0.3.21] — 2026-11-21

### Fixed

- Web 控制台部署支持显式配置公开 HTTPS origin，并验证登录请求的同源校验。

## [0.3.20] — 2026-11-21

### Fixed

- Helm 直接回滚或卸载中断后尝试观察 release 状态，原操作结果仍为未知。

## [0.3.19] — 2026-11-21

### Fixed

- Git 隧道取消测试为取消请求使用独立 RPC ID，避免把原请求的终态误认成取消回执。

## [0.3.18] — 2026-11-21

### Fixed

- 修正 Linux 上会话文件的相对路径解析，并按凭证类型路由清理，避免普通凭证操作受模型配置目录权限影响。

## [0.3.17] — 2026-11-21

### Removed

- 移除 DoSql 内置的 CockroachDB 镜像识别和专用连接协议别名。

### Fixed

- Edge 注册持久化成功后才调度连接，并在注册时复查会话上限。HTTP 与 Git 隧道在响应提交后的转发错误会中止响应流。
- 工作区文本工具以会话目录限定文件访问。已有工作区采用原子目录替换。DoWeb 的 Docker 安装将自定义目录作为完整挂载参数传递。
- CLI 历史记录省略 ask 和 exec 正文，流式调用拒绝缺失的终态。控制台升级可按操作编号恢复观察。
- 绑定变更或撤销后，受管凭证需要重新验证。模型凭证写入中断后清除待确认配置。Registry 授权文件写入失败时尝试恢复物化前状态。
- DoSql 直接查询和验证拒绝有明显副作用的语句形态，MongoDB 校验解码后的文档键。

## [0.3.16] — 2026-11-21

### Fixed

- DoSql 目标发现支持省略 `--request`，识别常见 Oracle Database 和 CockroachDB 镜像，并从 MySQL、PostgreSQL 的 JDBC URL 提取库名。

- `registry sync` 逐端读取并校验非空 manifest，读取失败或 digest 不一致时返回失败。修正发布 Skill 中的工作区路径和 Kubernetes 参数示例。

- CLI、Skill 与中英俄文档统一了 Gateway 登录、路由发现和 Agent enrollment 的说明。
- 修正工作区文件同步、镜像构建和 Agent 升级示例，区分 COS 快照与远端会话当前文件。

## [0.3.15] — 2026-11-20

### Added

- 数据库页可逐层打开实例、数据库和表，查看表数据，并在当前库运行只读 SQL。

- 机器支持单个账号录入、CSV 批量保存登录凭据，以及从 XLSX 给已有资产补录。管理员可从机器详情查看已保存的账号；预览和回执分别列出待写、实际写入和已有凭据数。

- 数据库详情新增「只读 SQL」，可明确选择受管凭据并在操作区查看实际行、列和执行 ID。

- 资产入口增加平台和集群看板、业务系统及依赖拓扑、双 80% 盘点对账、监控趋势与周检报告。对应迁移、采集源及独立周检执行器的配置入口见 `backend/docs/DOOPS_API_GUIDE.md`。

- 控制台「网站」默认列出当前目标通过 DoWeb 发布的站点，可筛选域名、查看当前及上一发布版本并进入巡检。站点列表需要支持 `doops_web site-list` 的 Agent。

- K8s Skill 提供 `workload-status` 和 `release-status`，可一次读取工作负载及异常 Pod、相关 Warning 事件或 Helm 修订历史。

- 控制台新增「资产」入口，支持物理机和虚拟机手工登记、CSV 预览与批量导入、规格编辑、宿主及 Node 关联。管理员可通过在线 Agent 验证并保存集群或指定命名空间，离线时仍可查看台账。启用前需执行资产表迁移，顺序见 `backend/docs/DOOPS_API_GUIDE.md`。

- 控制台「数据库」标签默认展示当前目标发现的实例，支持筛选、查看发现详情，并将选中资产带入 DoSql 只读查询。

- Kubernetes 资源列表可直接查询指定命名空间的 Pod 和 Deployment。节点列表可查看 Kubernetes 上报的 CPU 与内存容量。

- 控制台的「Kubernetes」标签默认显示 Pod 列表，可切换 Deployment、节点和命名空间，按名称或命名空间筛选，点击资源名称查看详情。

- DoSQL agent 脚本支持 `--help`，按 discover/read、change、journal、timeline、rollback/restore 分组列出全部命令；测试保证清单与实现不会漂移

### Changed

- 主导航按工作范围整理为「目标运维、资产、发布部署、平台管理」。CI/CD 指南并入发布部署。平台及集群统计集中在资产看板，目标运维展示所选 Agent；从资产进入运维后可返回原来的机器详情或集群命名空间。

- 结构化 kubectl 写操作返回非零时，Gateway 回执包含命令退出原因与脱敏后的错误输出。

- CLI 帮助和运维指南明确了 `exec` 可在目标授权范围内执行已确定的原生 `kubectl` 或 `helm` 命令。`doops k8s` 是可选的结构化入口，已有脚本可沿用原调用。

- exec、后台任务、ask 的 Bash 及 K8s/Helm 工具在 Agent 启动命令前执行同一组拒绝规则。可通过 Agent chart 的 `commandDenyRules` 追加规则；拒绝携带规则名和下一步提示。

- Operator Skill 补充 `capabilities` 与 `version` 命令入口，并写明 `upgrade` 在缺少 `upgradeAudit v1` 的旧 Agent 上必然失败、`--dry-run` 只预览参数而不校验活体 release、挂载或权限
- Operator Skill 按渐进引导收敛：红线不再重述命令表中的操作细节，同一主题只留一处入口与文档指针
- Operator Skill 命令表按实际 CLI 校正：补 `uncordon`、`admin user password|disable`、`info`、`history` 与 `-contract`，说明 `k8s` 不开放读取 Secret/ServiceAccount，并写明 `sql --dry-run` 会先执行再回滚

### Fixed

- DoSql 安装说明改为当前登录命令 `doops login --gateway <gateway-url>`。旧文仍要求先 `doops add` 再 `login --target`，那是首次登录尚不能发现 target 时的写法。
- 公众号草稿的上手步骤不再把 user token 写入 `doops add --token`，安装命令补上必需的 `--version`。API 鉴权示例的 `next_action` 与 Gateway 一致，改为 `doops login --gateway`。
- 数据库发现按 StatefulSet 控制者 UID 归并所属 Pod，根据实际 Service 与 selector 展示地址，保留成员资产引用。
- DoSql 只读查询使用当前 Agent 二进制启动数据库 runner，支持从本机目录运行 Agent。

- 新会话首次打开「网站」即可读取目标的站点发布记录，无需预先创建会话工作目录。

- 同一会话的普通 `ask` 和 `exec` 发生冲突时，后到的请求按队列配置等待、超时或取消。
- 普通 `ask` 返回本轮工具失败与 Bash 实际退出码。受管 Bash 等待后台请求的执行终态，保留标准输出和标准错误。Gateway 审计分别记录失败、超时和取消。

- CLI 顶层 help 补上 `guide` 与 `history` 两个实际可用但未列出的命令，并修正 `credential`、`registry` 两行的 tab 缩进
- DoSQL 文档不再声称支持 Oracle：实现只支持 MySQL、PostgreSQL 和 MongoDB

## [0.3.14] — 2026-11-18

### Fixed

- DoSQL 版本日志改为按磁盘上的原始字节校验哈希，并在写入与计算前统一做 UTF-8 规范化：含非法 UTF-8 的语句不再因为写入与读回序列化结果不同而被判为损坏，执行 `begin` 后未正常结束也不再被当成损坏条目，后续 `apply` 可以继续按已用最大版本号递增

## [0.3.13] — 2026-11-17

### Fixed

- Kubernetes 执行按钮保持固定位置，运行时停止按钮独立显示，避免双击执行误触取消或在快速返回后重复提交；窄屏错误提示不再挤压按钮文字
- Web 镜像包含 `public` 静态资源，修复线上品牌图片 404

## [0.3.12] — 2026-11-17

### Fixed

- 受管 Helm 支持 session 工作区根目录的 Chart（`chart="."` 或 `"./"`），避免合法路径被误拒后反复猜测；values 仍须为文件，路径不能逃逸 session

## [0.3.11] — 2026-11-16

### Changed

- Kubernetes 与 DoWeb 明确操作直接执行，移除重复的 `confirm` 参数和 Kubernetes CLI `--confirm`；旧调用须删除这些字段
- 控制台执行与管理按钮直接提交操作，去掉二次确认弹窗和确认框；skill 沿用已有任务继续修复，不逐次索要批准
- 保留 Gateway target 身份认证、凭据隔离、只读工具边界、并发互斥与真实终态；缺失回执不会被改报成功或自动重放
- 将 DoAgent 运行时锁定到已在线验证的 `af62d438` 和对应镜像摘要，保留截止阶段继续修复与进度通知，避免后续构建降回旧运行时

### Fixed

- COS 源码快照支持 `[...path]`、`[[...path]]` 等合法文件名，不再把连续点号误判为父目录穿越

## [0.3.10] — 2026-11-16

### Changed

- 固定 DoAgent `af62d438` 与已验证镜像摘要；构建逐项校验已提交源码，并从该运行时重建匹配的 base-light 和 Agent 镜像
- 增加全部 13 个 Agent 的发布进度与逐目标验收记录；旧协议首升沿用独立控制器、配置备份及失败自动恢复

## [0.3.9] — 2026-11-16

### Fixed

- 缺少 Helm 原始回执时继续保留未知终态；后续同意图成功只能关联历史回执，不能把未知变更改报为已验证成功
- 浏览器 apply watchdog 延长到 Gateway 60 分钟执行期限之后，截止阶段继续暴露已授权的修复工具并发送进度

## [0.3.8] — 2026-11-15

### Fixed

- 延长普通 prompt/apply、Gateway operation 和 CLI 等待窗口，允许 Helm 等长时间工具在同一授权任务内继续执行并持续发送进度
- 受管 Helm 的 `--wait` 上限提高到 25 分钟，完成复核最多允许六次有界修正；仍保留未知终态保护、完整工具回执和明确终态

## [0.3.7] — 2026-11-15

### Fixed

- 发布请求因预算耗尽、取消、复核确认无法完成或复核失败而提前结束时，保留已成功的 Helm 回执与本轮停止原因，整体返回未完成；不再把部分工具成功误报为整个请求成功
- 固定 DoAgent 0.2.46：串行 MCP 调用按真实执行边界依次返回开始与结果事件，避免同一请求内的失败修复被误判为并发执行；保留原始回执和可信证明

## [0.3.6] — 2026-11-15

### Fixed

- Helm 数字和布尔覆盖使用原生 `--set-json`，字符串继续使用 `--set-string`；小数与指数数字不再被 Helm 当成字符串，schema 与模板可读取正确类型
- MCP 注入 session 时保留原始数字 JSON，避免在交给 Helm 前经由 `float64` 舍入

## [0.3.5] — 2026-11-15

### Fixed

- Helm `set_strings` 保留字符串、数字和布尔的原生类型；字符串使用 `--set-string`，数字和布尔使用 `--set`，避免 Chart schema 或模板把 `false` 当成非空字符串

## [0.3.4] — 2026-11-15

### Fixed

- 受管 Helm 的 `set_strings` 接受字符串、数字与布尔值，统一按 `--set-string` 的字符串形式传给原生 Helm。`loki.useTestSchema: true` 这类 Chart 原生写法不再因参数类型在请求校验阶段被拒绝；对象与数组仍会被拒绝

## [0.3.3] — 2026-11-15

### Fixed

- 固定新版 DoAgent 运行时：完成复核的修正建议会进入后续执行，诊断工具调用不再消耗最终答复的修正次数；取消、时间与 token 预算覆盖复核调用
- Helm 的普通 `data` values 不再仅因键名被拒绝；内容中的凭据仍执行原有隔离检查
- Helm 错误保留多行诊断，避免丢失 schema 报错中的缺失配置项；失败与修复后的回执继续完整保留
- 发布诊断使用独立的进度通知，模型说明不会替代最终工具证据；将剩余执行期限传入 doagent 的本轮运行配置
- `ask --apply` 显式启用 doagent 的完成复核；模型过早给出结论时在原授权和同一轮次内继续处理未完成事项，工具失败回执与未知终态仍完整保留
- 工作区同步遵循 `.gitignore` 的有序反向规则，提交中明确放行的无密钥构建契约不会被快照阶段误删
- `pull` 捕获命令输出时排除独立的进度心跳，避免大型工作区已成功生成快照却报缺失 commit
- 清理 skill 与运维文档中遇错立即停止、重复要求用户操作及历史未知结果永久阻塞 target 的旧指导
- 开发 Skill 备份迁出加载目录，避免 `docs.release` 等历史副本继续向 Agent 提供已删除的 Helm 门禁

## [0.3.2] — 2026-11-15

### Changed

- 密码登录 token 的默认有效期从 24 小时改为 30 天，并在使用过程中自动顺延，但距签发时间最长不超过 90 天。可用 `-login-token-ttl` 和 `-login-token-max-lifetime` 调整。管理员签发的服务 token 不受影响
- `doops login` 以 `--gateway <name|url>` 指定 Gateway（登录属于 Gateway，不是 target）；`--target` 仍可作为别名解析到对应 Gateway
- Helm 发布直接执行原生 `upgrade --install --wait`，以实际 release 的 deployed 状态及本次 revision/description 判定成功；取消自设 server dry-run、manifest 类型白名单和工作负载/Ingress 二次验收，无 workload 的 NetworkPolicy 等 Chart 可正常发布
- Helm 调用移除 `expected_image` 与重复 `confirm` 参数，授权沿用 `--apply`；不再强制 `--reset-values`，values 使用 Helm 原生语义，`atomic` 与 `take_ownership` 仍由用户选择。迁移时删除旧参数并复核 values 合并结果，详见 `backend/docs/NATURAL_LANGUAGE_DEPLOYMENT.md`
- Helm 文档与 skill 不再要求唯一发布入口、CI 或镜像证明；明确授权的原生 Helm 命令也可经 `doops exec` 执行。保留身份与受管凭据隔离、可信结果及失败/未知终态，Helm 发布成功与业务健康验收分别报告
- 发布规则统一归入业务发布契约，清除重复的 Helm 工作区文档、未使用的固定 target 配置和已退役的安装参数示例；DoOps 自身升级要求不再混入普通业务发布说明

### Security

- 可为单个 target 签发 enrollment token。已在线 Agent 保持连接；该 Agent 用 token 连上一次之后，这个 target 的后续注册才需要它。未签发的 target 仍按原来的 cluster/instance 注册。不要使用 user token
- 控制台的变更请求要求 `Origin` 与控制台自身来源一致
- 密码登录对连续失败限速；未知用户名和错误密码走同一条口令校验
- 登录限速按客户端地址和「地址 + 用户名」分别计数，不会单凭用户名把别人锁在外面；经本机或内网反向代理时按代理传来的客户端地址计数；计数表有上限，被限速的请求不再做口令校验
- 某个 target 确认 enrollment 之后，未带 token 的连接即使已经通过握手，也不能顶替已在线的 Agent
- Agent 注册被 Gateway 以 401/403 拒绝时按指数退避重试（最长约 60 秒），连上后复位，并在日志里提示检查 `DOOPS_AGENT_ENROLL_TOKEN`
- 控制台同源校验在 TLS 反向代理后按 `X-Forwarded-Proto`/`X-Forwarded-Host` 推断来源，也可用 `DOOPS_CONSOLE_ORIGIN` 显式指定
- `adopt` 接管 Agent 时保留通过 Secret 注入的 enrollment token，无法保留的注入方式会直接拒绝接管

### Fixed

- 已绑定私有 Helm 仓库的 target 可以直接下载其他来源的公共 Chart；GitHub Release 的 HTTPS CDN 跳转经过逐跳校验，私有凭据不会发送到公共下载地址
- Helm 参数拒绝保留结构化失败回执和可信证明，避免一次空参数调用把整轮错误误记为 `raw_output_missing`；真正缺失证明的结果仍保持未知
- Helm 失败后可在原任务内定位、修复并继续验证；同一意图的后续可信成功关联原失败，完整保留每次工具回执。模型摘要不再替代执行结果，未知变更不自动重放
- target 绑定多个 Helm 仓库时按 Chart 的实际来源选择唯一凭据，不再因存在无关仓库而阻断公共 Chart 或要求用户重复选择
- Helm 的 `compat` 等普通 values 键不再因结尾包含 `pat` 被误判为凭据字段；实际 PAT 字段与凭据内容仍保持隔离
- 控制台连接成功后不再因 45 秒无输出中断任务；执行采用总期限，取消后继续等待原调用终态，进度通知不会取消总期限
- `k8s` 和 `image-build` 的 apply 会话可以调用 Helm，避免因选择 skill 而丢失已授权的发布工具
- 密码登录会话在持续使用时不再于 24 小时后被强制退出；控制台会刷新登录 Cookie，过期后直接回到登录页
- 同一用户未过期的密码登录 token 超过 10 个时，新登录会撤销最早的旧 token
- Gateway HTTP 服务设置请求头读取超时和空闲连接超时
- CLI 访问 COS 预签名地址时，连接、TLS、响应头以及读写停滞都有时限
- CI 运行 DoSql 的 Node 测试，并在 Go 测试前安装 PyYAML；Go 测试超时放宽到 20 分钟

## [0.3.1] — 2026-11-12

### Added

- 新 DoOps 标识：透明底 mark、横向与竖版 lockup、favicon、应用图标与 Apple 触控图标全部由同一份标识导出；README 提供亮/暗两套 lockup
- 落地页、案例页、博客、部署文档与登录页统一品牌视觉：氛围光主视觉、品牌渐变标题、卡片化内容、手风琴 FAQ 与两行式页脚

### Changed

- 主题色对齐标识：品牌蓝作为主色（填充一律使用浅色文字，禁止蓝底黑字），标识青作为选中与强调色，深色表面改为标识藏青；补充焦点环、选区色与减少动效支持
- 控制台表面统一：仪表盘指标卡、集群与活动面板、Kubernetes 操作胶囊、输入框与进度条改用共享的高架表面与品牌渐变
- 产品名统一写作 DoOps；预览构建可用 `NEXT_PUBLIC_DOOPS_DEMO=1` 打开演示模式，便于无 Gateway 的界面验收
- 控制台复用按钮、表单、分段选择与页面标签，统一主题和键盘/触摸反馈；工作区使用完整宽度与 16px 边距，保留运行中导航保护、权限判断和升级审计恢复
- 固定版本 Agent UI 使用可复现展示补丁，工具记录只显示一份，独立交互回执保持可见

### Fixed

- COS 快照从 Git tree 保存执行位，下载及 Agent 同步在新建和覆盖时恢复 `0755/0644`；缺失元数据的旧快照在写入前明确拒绝并提示重新 push，旧对象保留；按实际连接和选定 Agent 校验协议能力，避免混用旧端静默丢失执行位
- CLI 总帮助明确默认 `pull` 下载已上传的 COS 快照；获取远端当前工作区及生成产物需使用 `pull --storage gateway`
- Agent 最终验收审计写入失败保留实际结果与操作关联，CLI 不再因此回滚健康版本；控制台在业务验收完成后释放操作控件，保留审计告警和恢复记录
- 控制台最终协议或 commit 验收明确失败时自动回滚并核验历史版本；断连、审计故障和停止观察不触发推测性回滚
- 本机 Gateway 审计清理与操作者回执原子提交，回执失败保留原记录；HTTP 管理员权限与未知结果保护规则保持生效

### Removed

- 删除 Gateway 未参与实际准入或公开状态计算的旧 Busy 副本，以及 CLI 无生产调用的会话缓存写入方法；历史会话读取和目标状态接口保持原有行为

## [0.3.0] — 2026-11-11

### Changed

- 构建、发布与安装统一收敛到 GitHub：GitHub Actions 承担 CI 与 tag Release 发布，仓库不再携带镜像发布流水线配置；生产镜像由操作方以显式 registry/repository/tag 和完整 40 位源提交构建推送，安装只有 GitHub Releases 一条路径

### Fixed

- 终端命令执行期间保留输出和停止入口，锁定目标、会话及控制台切换；停止请求失败继续等待终态，退出中禁止启动新命令
- COS push 在创建传输连接前统一解析自动或目的路径推导的 session；低层工作区导出始终打包当前快照，支持 main、旧 master 并存和 detached HEAD
- Edge 隧道正确保留双向半关闭连接，终态释放 socket 与配额；全局连接上限的检查与占位改为同一临界区
- 手工发布历史 tag 时 CI 门禁和产物构建使用同一完整提交 SHA；文档明确远端生成产物需使用 `pull --storage gateway`
- Agent 升级失败不再记为成功：Gateway 持久化结构化结果、失败类别与脱敏证据，区分 Job 受理、运行和阶段终态；操作编号贯通 CLI、控制台、预检、升级与回滚
- 升级或回滚断连后保留未知结果；审计收尾失败保留 Job 信息，客户端继续验收并报告审计失败，不重复变更；手动和自动回滚核对历史回执中的实际 release commit
- 控制台审计支持操作编号、时间范围、游标分页和轮询隐藏；升级来源信息进入审计，最近一次操作可恢复观察
- 审计清理与清理回执原子提交；删除没有写入者的升级孤儿表创建及维护代码，保留现有库历史数据

### Removed

- 删除已退役的 ConfigPanel 及 16 个无调用的内部辅助函数、导出和脚本函数，保留现行配置中心及共享模块

### Security

- CLI 升级历史与调试输出脱敏，并在记录前拒绝带凭据的来源 URL；审计清理保留尚未取得 Job 终态的恢复证据
- K8s 升级脚本统一经 Gateway，不再接受本地 kubeconfig 变更入口；升级派发前检查 `upgradeAudit` v1，缺少结构化审计协议时明确拒绝

## [0.2.6] — 2026-11-11

### Changed

- 安装引导收口：公开线示例更新到当前发布；明确 CNB 默认分支是公开线分发器、CNB `v1.3.x` 必须固定 tag 并使用 `backend/scripts/install.sh`；新机器统一用 `doops login --gateway` 首次发现 target

## [0.2.5] — 2026-11-11

### Changed

- 公开仓库历史清理后重建发布资产：重新生成 CLI、Gateway、Skill 包与 build provenance，恢复 tag/commit 绑定和安装校验链；本次不包含运行时行为变更

## [0.2.4] — 2026-11-11

### Added

- 公开博客 `/blog`：中文 / English / Русский 三语言文章预渲染，含「DoOps 能做什么（业务功能、管理底座与 AI 原生）」与「再见 SSH 之后」两篇长文及 18 张配图；控制台顶栏与落地页可直达
- GitHub Release 现在同时发布 `doops-skill.tar.gz`：按 CNB 资产布局打包 `skills/SKILL.md`、`scripts/install.sh` 与 `docs/*.md`，校验和一并写入 `checksums.txt`，发布后复验包内条目
- DoSQL 在模型运行前于服务端解析唯一数据库：把解析结果作为提示并覆盖模型给出的 credential/database 参数，避免发现循环与超时
- 控制台新增「更新内容」对话框：按 `Added` / `Changed` / `Performance` / `Fixed` / `Security` / `Deprecated` / `Removed` 顺序分组（未知分类归「其他」）聚合多个历史版本，条目带版本徽标与展示范围，手动打开时可切换「自上次查看以来 / 最近 10/20/50/100 个版本」范围，支持行内 `code`、**粗体** 与 http(s) 链接
- 控制台顶栏新增「更新内容」入口与升级后自动弹出：首次访问静默记录当前版本、不弹窗；「今天不再弹出」只抑制当天自动弹出，手动入口始终可用；无数据时入口禁用，有未读版本时显示小圆点。内容来自仓库根 `CHANGELOG.md`，随 Web 镜像构建打包

### Changed

- 公开仓库结构收口：内部设计归档与评审草稿不再随仓库发布，产品文档统一由 `backend/docs/README.md` 索引，对外文章移入 `blog/`；三个 README 的文档入口同步更新
- 离线实例记录不再按 24 小时定时删除：Gateway 在启动时清理一次、之后每小时按 90 天保留窗口清理；7 天活跃窗口只决定默认列表
- 安装文档固定到发布 tag，并区分两条发布线的资产来源：公开发布线（`v0.2.x`，GitHub Releases）支持 `doops login --gateway` 首登发现，CNB 生产线（`v1.3.x`，`install.sh` 默认的 CNB Release Assets）不支持，需四项显式路由；CNB 仓库默认分支 `master` 仍是旧扁平布局，克隆时必须 checkout tag

### Fixed

- 配套文档纠正与实现不符的描述：普通 Agent 反向注册只声明 `cluster/instance`（不存在通用 enrollment token，只有 Edge 隧道使用 `-edge-enroll-token`）；非回环 Gateway 强制 https/wss；`read`/`write`/`push`/`pull` 的 COS 与 workspace 路径限制；`check`、`k8s`、凭据与审计接口的实际参数、过滤维度和错误类别

## [0.2.3] — 2026-11-11

### Added

- 统一 CLI：`login --gateway` 首次登录并自动发现 target，`sync` 补路由、`targets --admission` 回读 do-agent 名额与队列、`check` 比对线上镜像
- `credential` 命令组（create / configure / put / grant / grant-revoke / verify / promote / revoke / preflight / bundle）：凭据元数据存 Gateway，payload 只经 stdin 与私有通道，grant 在 target 上验证通过后才激活
- `sql`、`web` 命令组：经 Gateway/Agent 调用 DoSql、DoWeb skill；`image build|copy` 与 `registry sync` 承接镜像构建与复制
- `k8s` 受限运维入口：get / describe / logs / top / events / rollout status / helm 只读视图，restart / scale / cordon / delete 必须带 `--confirm`，Secret 与 ServiceAccount 不开放
- `ask --apply` 成为业务发布入口，任务内声明 target、范围、原因、Chart 与镜像资产及验收条件；支持 `--credential`、`--repo-ref`、`--database-ref`
- Web 控制台（/console）：Gateway 登录与目标切换，概览 / AI 助手 / 数据库 / 网站 / Kubernetes / 镜像 / 文件 / 知识库 / 凭据 / 审计 / 终端视图，另有部署、CI/CD、管理三个顶栏入口
- Helm Agent 自升级：`upgrade` 由目标集群内 Job 执行，升级前备份、升级后校验并在失败时自动回滚；`--dry-run` 只预览参数
- 发布与安装链：GitHub Actions 由 tag 触发构建不可变 CLI/Gateway 资产，`scripts/install.sh` 校验 sha256、release/commit 与 CLI contract 后安装，并在 receipt 记录 release、commit、skill_commit、contract 与每个 skill 路径
- Agent 镜像内置 shell / k8s / image-build / dosql / doweb 等 skill；`backend/skills/SKILL.md` 与 `backend/docs/*.md` 是项目 Skill 的唯一下发源

### Changed

- 授权单位收敛为 (user, cluster, instance)：一条 target grant 覆盖该 target 上的全部操作与已绑定凭据，旧的 per-action grant 迁移为 target grant
- `exec --bg` 承接原 `bg` 后台任务；`read` / `write` / `push` / `pull` 默认使用 Gateway COS 存储，`--storage gateway` 走本地中继
- 源码树重组为 `backend/`（gateway / agent / cli / docs / deploy / scripts / skills / test），Web 控制台位于仓库根 `app/`、`components/`、`lib/`
- 文档重组到 `backend/docs/` 并按主题单一归属，Skill 只保留红线、命令选择与链接

### Removed

- `doops audit` 命令：审计查询由 Gateway 审计记录与控制台审计视图提供
- Gateway `/metrics` 端点与 `doops-gateway token list|revoke`：token 管理改为 `doops admin token create|list|revoke`
- 命令护栏及 `DOOPS_BLOCK_EXTRA` / `DOOPS_BLOCK_DISABLE` / `DOOPS_BLOCK_OFF` 配置
- `examples/skills/` 示例库与 `install.sh --from-source`：安装只使用校验过的 Release 资产
- 顶层 `doops install`、`doops bg`、`doops build`：分别由 Helm/托管脚本接入、`exec --bg`、`image build` 取代

## [0.2.2] — 2026-11-08

### Added

- gateway `/metrics` Prometheus 端点：在线 agent 数、WS 客户端连接数、活跃操作数、工具调用计数（按 action/status）、护栏拦截计数；回环地址直接放行，非回环需 `Authorization: Bearer $DOOPS_METRICS_TOKEN`
- token 轮换管理：`doops-gateway token list` / `token revoke -id <tok_...>`，吊销后立即失效
- `examples/skills/` 示例库：nginx 巡检、证书到期巡检、日志收集打包（各含 README + 测试说明）

### Changed

- `scripts/install.sh` 默认从 GitHub Release 下载 CLI 二进制与 Skill 包（`doops-skill.tar.gz`），sha256 校验；`--version` 锁定版本，`--from-source` 保留仓库内预构建包路径
- E2E 冒烟新增 `/metrics` 断言（agents_online、exec/success 工具调用计数）

## [0.2.1] — 2026-11-08

### Added

- `doops audit`：审计查询命令，支持 `--blocked`/`--bypassed` 过滤、`--session` 聚合与 `--json` JSONL 导出；agent 侧新增 `doops_audit_query` 工具（只读授权）
- 演示站健康检查 workflow（`/health` + 登录拨测，每 30 分钟）

## [0.2.0] — 2026-11-08

### Added

- agent 命令护栏：`exec` 前拦截 10 类高危命令（递归删根/系统目录、写块设备、mkfs、关机重启、fork 炸弹、远程脚本管道执行等），命中即拒绝并写入审计（`blocked=1 rule=<id>`）；支持 `DOOPS_BLOCK_EXTRA` / `DOOPS_BLOCK_DISABLE` / `DOOPS_BLOCK_OFF` 配置
- CLI 错误分层可操作化：每类失败附下一步建议（401→重新登录、403→授权路径、护栏→规则 ID 与豁免、agent 离线→targets 核查、超时→bg 异步）
- 英文与俄文 README，三语言互链
- 微信公众号图文指南（单文件 standalone HTML）
- 护栏 scope 豁免通道：gateway 转发 exec 时注入调用方 scope（`caller_scopes`，覆盖防伪造），持 `admin`/`exec:privileged` scope 的调用命中护栏规则可放行，审计标记 `bypassed_by_scope=1`；旧 gateway/新 agent 向后兼容
- 本 Release 工作流：tag 触发自动构建 CLI（4 平台）+ agent/gateway（linux amd64/arm64）并发布附件

### Fixed

- gateway-only 校验错位：`exec`/`ask`/`write`/`read`/`info` 对 gateway target 被误拒，已将该校验移回 `bash` 子命令
- 旧 dispatcher 的误伤与混淆绕过：空白/大小写规范化，`rm -rf /tmp/x` 不再被 `rm -rf /` 规则误拦

### Security

- 护栏拦截事件纳入审计（`blocked=1`），可检索、可导出

## [0.1.0] — 2026-11-07

首个公开版本（MIT）：

### Added

- 公网 gateway + 内网 agent 反向注册架构，无需 SSH
- CLI 统一入口：exec / ask / write / read / bg / push / pull / build / upgrade / admin
- token 鉴权与 cluster/instance/action 粒度授权
- 会话工作区隔离与 `.doops-audit-log` 审计
- BuildKit 远端构建、Skills 沙盒、doagent ACP 接入
