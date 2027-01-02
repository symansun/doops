# Doops Usage Guide

This guide holds command-level usage details. The skill file is only the entry point.

`-session <s>` names the operation context and its `/root/ws/<s>` workspace. Any valid name
works and nothing has to be created first. When it is omitted, the CLI generates `ses_<16 hex>`,
prints it to stderr, and proceeds; pass that name again to continue in the same workspace.
`pull` is the exception: it needs the existing session whose workspace it downloads.

## Command Choice

| Need | Command | Notes |
| :--- | :--- | :--- |
| Find inventory machines | `doops machines --target <gateway-target> [--tag <tag>]` | Repeat `--tag` for exact AND matching. The route selects the Gateway login, not a destination host. JSON output is machine metadata only: asset metadata visible to the current login plus its `created_at`; login passwords are never fetched. |
| List configured targets | `doops list` | Local config only; not live gateway state. |
| Review local operation history | `doops history` | Reads only the local `history.jsonl`; it holds no ask or exec body text. |
| Copy newly online targets into local routes | `doops sync [--target <gateway-target>]` | Adds live targets this login can use and that are missing locally. Does not rename existing routes or remove offline ones. |
| List live gateway agents | `doops -session <s> targets --target <gateway-target>` | Checks only that configured route. It does not list or save the Gateway's other agents. |
| Inspect prompt admission | `doops -session <s> targets --target <gateway-target> --admission` | Reads live do-agent permits, owning turns and queued sessions without a model. |
| Retire an offline target | `doops -session <s> remove --target <gateway-target>` | Removes only the local route after a successful Gateway query confirms the exact route is not currently visible; online, unreachable, or unauthorized targets are refused. |
| Check Agent protocol capability | `doops -session <s> capabilities --target <t> --require structuredSSH` | Fails closed when the online Agent is too old for `structuredSSH`, `nativeSSH`, `executionLifecycle`, or `managedSudo`. |
| Add a Gateway target | `doops add --name <n> --gateway <url> --cluster <c> --instance <i>` | Stores routing only; never stores a target token. |
| Run deterministic shell | `doops -session <s> exec [--raw\|--quiet] [--sudo] [--sudo-user <user>] [--sudo-credential <name>] --target <t> --cmd '<cmd>'` | Runs explicitly requested commands, including native Helm releases; `--raw` (`--quiet`) suppresses the `[TARGETING]` banner and agent progress heartbeats so stdout stays pure for `jq`/`json.loads`. `--sudo` elevates via managed `--sudo-credential` (or `sudo -n`). See [delivery contract](NATURAL_LANGUAGE_DEPLOYMENT.md). |
| Sync OCI images | `doops -session <s> registry sync --target <t> --source-registry <src> --target-registry <dst> --tag <release> --image <name>` | Generic target-side `skopeo copy --all`, bounded timeout/retry, and manifest digest verification; auth payloads never enter CLI arguments. `--source-authfile` / `--target-authfile` are optional overrides for the authfile the Gateway delivered to the target. |
| Build an OCI image | `doops -session <s> image build --target <t> --context <remote-dir> --output oci --output-path <remote-file>` | Generic BuildKit build; supports `--platform` and `--output image --image <ref> --push` for a registry push. |
| Copy an OCI image | `doops -session <s> image copy --target <t> --source <ref> --destination <ref>` | Generic Skopeo transport-to-transport copy with optional authfiles and raw manifest digest verification. |
| Run nested SSH safely | `doops -session <s> ssh [--raw\|--quiet] [--sudo] [--sudo-user <user>] [--sudo-credential <name>] --target <t> (--host <user@host> [--credential <name>]\|--machine <asset-id>) -- <command> [args...]` | Uses Agent's pure-Go `crypto/ssh` engine; supports password/keyboard-interactive/key auth via managed `--credential` or inventory `--machine`, plus prompt-driven `sudo` elevation (reusing `--credential`/`--machine` password or separate `--sudo-credential` for SSH-key hosts) with zero plaintext in CLI args/audit. |
| Nested SSH with managed sudo | `doops -session <s> ssh --target <t> (--host <user@host> [--credential <name>]\|--machine <asset-id>) [--sudo] [--sudo-credential <name>] -- <cmd>` | Same engine as above; `--sudo-credential` names a managed sudo password and requires `managedSudo`. |
| Run a long build | `doops -session <s> exec --bg --target <t> --cmd '<cmd>'` | Submits a Gateway-hosted detached task (requires `detachedBackground`); Ctrl-C releases the stream without stopping the task; the Gateway enforces the maximum task lifetime. |
| List own background tasks | `doops task list --target <t>` | Owner-scoped detached tasks on the target; no admin override. |
| Inspect a background task | `doops task status --target <t> --id <audit-id> [--follow]` | Shows status and captured output; `--follow` polls until terminal. |
| Stop a background task | `doops task stop --target <t> --id <audit-id>` | Acknowledged stop; run `task status` for the terminal result. |
| Read Kubernetes state | `doops -session <s> k8s --target <t> logs <resource> -n <ns> --tail 100`; `doops -session <s> k8s --target <t> helm list -n <ns>` | Structured read path; other operations and flags are listed by `doops k8s -h`. |
| Restart or scale a workload | `doops -session <s> k8s --target <t> rollout restart deployment/<name> -n <ns>`; `doops -session <s> k8s --target <t> scale deployment/<name> --replicas <n> -n <ns>` | Mutations on the selected target; read the result back with `k8s get` or `rollout status`. |
| Ask the edge agent to reason | `doops -session <s> ask --target <t> --msg '<task>'` | Best for diagnostics and multi-step investigation. |
| Run a release | `doops -session <s> ask --target <t> --apply [--credential <name>...] --msg '<facts>'` | Natural-language release with mutation authorization. |
| Global authorized metadata search | `doops search --target <t> [--kinds <comma-list>] [--q <query>] [--cluster <c>] [--instance <i>] [--limit <1..50>] [--include-revoked]` | Searches machines, clusters, business systems, websites, databases, images, repositories, and credential metadata via `GET /v1/search` across the caller's authorized scope; never returns secret payloads. |
| Query audit events | `doops audit list --target <t> [--bound-target <c/i>] [--user <u>] [--client-ip <ip>] [--q <keyword>] [--action <a>] [--status <s>] [--correlation-id <id>] [--limit 1..500] [--global] [--json]` | Queries durable Gateway audit records including operator account, real `CLIENT_IP`, host-access tags (`[host:nsenter]`/`[host:host_ns]`), and correlated PTY/AI sub-commands (`audit-<id>` / `term_<id>`). |
| Run a synced Skill script | `doops -session <s> skill run --target <t> --skill <slug> --script <scripts/...> [--credential KEY=<name>] [--env KEY=VAL] [--timeout <sec>] [--json] [-- <args...>]` | Runs a synced Skill script deterministically on the target Agent with one-shot `0600` `DOOPS_CRED_FILE_<KEY>` credential injection (shredded on exit, no shell interpolation). |
| DoSql health inspection | `doops -session <s> sql --target <t> [--credential <name>] --mode inspect [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--timeout <sec>] [--json]` | Thin wrapper over `doops skill run --skill dosql --script scripts/dosql-read` backed by standalone static Go protocol engine `dosql-engine` (zero `mysql`/`psql`/`mongosh` CLI dependency) with `0600` `DOOPS_CRED_FILE_DB` injection. `--credential` is optional for `inspect`. |
| DoSql schema exploration | `doops -session <s> sql --target <t> --credential <name> --mode explore [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--keywords <csv>] [--max-rows <n>] [--timeout <sec>]` | Lists databases and tables/collections read-only via `scripts/dosql-read` (supports cross-database exploration on shared-instance credentials and keyword filtering). |
| DoSql read-only query | `doops -session <s> sql --target <t> --credential <name> --mode query (--sql '<sql>'\|--file <remote-path>) [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--max-rows <n>] [--timeout <sec>]` | Runs read-only statements directly via `scripts/dosql-read` with SQL lexical guardrails and database-enforced `READ ONLY` transactions; write and DDL statements are refused. |
| DoSql controlled execution | `doops -session <s> sql --target <t> --credential <name> --mode execute (--sql '<sql>'\|--file <remote-path>) [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--dry-run] [--allow-destructive] [--allow-unsafe-dml] [--timeout <sec>]` | Executes DML/DDL via `scripts/dosql-apply`. Blocks `UPDATE`/`DELETE` without `WHERE` (including inside CTEs) unless `--allow-unsafe-dml` is passed, and `DROP`/`TRUNCATE` unless `--allow-destructive` is passed; `--dry-run` plans without mutating. |
| DoSql versioned migration | `doops -session <s> sql --target <t> --credential <name> --mode migrate --dir <remote-dir> [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--dry-run] [--allow-destructive] [--timeout <sec>]` | Dry-run routes to `scripts/dosql-read` with zero DDL (SQL-08); apply routes to `scripts/dosql-apply`, verifies SHA-256 checksums, and records `_dosql_schema_migrations`. |
| DoSql schema diff | `doops -session <s> sql --target <t> --credential <name> --mode schema_diff --file <remote-path> [--engine auto\|mysql\|postgres\|mongodb] [--database <db>] [--timeout <sec>]` | Compares target live schema against `<remote-path>` read-only via `scripts/dosql-read`. |
| Web / Nginx read-only inspection (AI) | `doops -session <s> web --target <t> --mode check --request '<site/Nginx/TLS/health request>'` | Cloud AI session wrapper (`doops_agent_prompt`, `skill=nginx-ops`) on the read-only path; not a local deterministic script. |
| Web / Nginx site plan (AI) | `doops -session <s> web --target <t> --mode plan --request '<site publish request>'` | Cloud AI session (`skill=nginx-ops`) producing Nginx/site plan, checks, and rollback steps without mutation. |
| Web / Nginx controlled publish (AI) | `doops -session <s> web --target <t> --mode apply [--credential <web-resource>] --request '<site, dist, domain, proxy, acceptance>'` | Cloud AI session (`skill=nginx-ops`, `operation=apply`); requires target grant and timestamp backup + `nginx -t`/reload/health evidence. |
| Push a local directory | `doops -session <s> push [--storage gateway] --target <t> --src <dir>` | Default `--storage cos` uploads snapshot and syncs into `/root/ws/<session>`; add `--storage gateway` to use the Git HTTP tunnel directly. |
| Download the current remote workspace | `doops -session <s> pull --storage gateway --target <t> --dest <dir>` | Default `--storage cos` downloads the uploaded COS snapshot; add `--storage gateway` to fetch files generated on the target in that session. Always pass a new directory. |
| Read small text | `doops -session <s> read [--storage gateway] --target <t> --path <file>` | Small text only. Default `--storage cos` prints a presigned GET; add `--storage gateway` to print current session workspace content directly. Paths must be relative to the session workspace. |
| Write small text | `doops -session <s> write [--storage gateway] --target <t> --path <file> --file <local>` | Also supports `--content` and stdin. Default `--storage cos` stores the object and prints a presigned GET; add `--storage gateway` for a direct session-workspace write. Paths must be relative. |
| Read system information | `doops -session <s> info --target <t>` | CPU, memory and disk metadata. |
| Use structured Kubernetes operations | `doops -session <s> k8s [--raw\|--quiet] --target <t> ...` | Structured reads and operational changes; `--raw` (`--quiet`) keeps stdout pure for pipelines (`jq`/`json.loads`) and routes errors/`-verbose` diagnostics to stderr. Helm delivery entries are in the [delivery contract](NATURAL_LANGUAGE_DEPLOYMENT.md). |
| Clean workspace | `doops -session <s> clean --target <t> [--workspace <w>]` | Cleans `/root/ws/<workspace>`; defaults to explicit `-session` when `--workspace` is omitted, and fails closed when neither is given. |
| Check an image deployment | `doops check --target <t> --deployment <d> --namespace <ns> --image <repo/image>` | Compares the Deployment's main container image with the exact image you pass; `--namespace` defaults to `default`. |
| Upgrade a managed Helm or standalone Docker Agent | `doops -session <s> upgrade --target <t> [--mode auto\|k8s\|docker] --image <repository:tag 或 repository@sha256:<digest>` | Separate controller (in-cluster Job for K8s or sibling Docker container for standalone Docker). `--dry-run` previews parameters. |
| Inspect fleet versions & upgrade status | `doops upgrade status --target <t> [--json]` | Platform admin only. Shows Gateway version, catalog latest release, fleet version matrix, and effective delegate/mirror policy. |
| Register a published release in catalog | `doops upgrade release add --target <t> --version <v> --commit <sha> --image <repo@sha256:digest> [--channel stable\|canary]` | Stores immutable release metadata once on Gateway (`doops upgrade release list\|delete` to inspect or remove). |
| Configure cluster delegate & mirror policy | `doops upgrade policy set --target <t> --cluster <c> [--delegate <inst>] [--mirror-repo <repo>] [--sync-mirror]` | Sets same-cluster delegate Agent and internal Harbor mirror repository (`doops upgrade policy list\|delete` to inspect or remove). |
| Run server-side automated fleet rollout | `doops upgrade rollout create --target <t> --release <v> --targets <c/i> [--mode apply\|preflight\|rollback] [--canary-first] [--batch-size <n>] [--wait]` | Server-side progressive rollout with active-op drain, optional Harbor mirror pre-sync, reconnect commit verification, auto-rollback, and circuit breaker (`status\|resume\|cancel\|rollback` also supported). |
| Release a legacy/external-SSH standalone Docker Agent | External `scripts/release-host-agent.sh` | Explicit external SSH DockerHost controller for legacy Agents or offline recovery; real read-only `--dry-run`. See [SOP](BUILD_DEPLOY_SOP.md#独立-dockerhost-发布). |
| Cache token | `doops login ...` | Gateway login can exchange username/password for user token. |
| List target credentials | `doops credential list --target <t>` | Uses the cached gateway login and returns only metadata granted to that user on the selected cluster/instance. |
| Preflight development credentials | `doops -session <s> credential preflight --manifest .agent/doops-credentials.yaml` | Fails closed unless every declared credentialRef is active and bound to the selected target. The manifest `use` describes the requested operation and does not create a second permission. |
| Configure a credential once | `doops -session <s> credential configure --target <t> --id <id> [--namespace <ns>] [--use <use>] <source-and-scope-flags>` | Reuses managed storage, stages, binds to the target, verifies and promotes. See `CREDENTIAL_RESOURCES.md`. |
| Manage credential lifecycle | `doops credential <create|put|grant|verify|promote|grant-revoke|revoke>` | See `CREDENTIAL_RESOURCES.md`. |
| Create or read a credential bundle | `doops credential bundle-create --target <t>` (JSON from stdin) / `doops credential bundle-get --target <t> --name <n>` | A static set of credential IDs, no payload. The Web console `凭据` page has the same actions under `凭据组`. See `CREDENTIAL_RESOURCES.md`. |
| Create Gateway user and API key | `doops admin user create --target <t> --user <u> (--password-stdin\|--generate-password)` | Removes bootstrap wildcard access and applies only explicit `--grant-target` scopes. |
| List Gateway users | `doops admin user list --target <t>` | Returns metadata only. |
| Manage target grants | `doops admin grant <list\|add\|delete> ...` | Grants use exact configured `cluster/instance` routes. |
| Issue token as admin | `doops admin token create ...` | Requires a gateway token with `admin` permission. |
| Remove cached token | `doops logout --target <t>` | Removes local token cache. |

### DoSql 数据库插件入口（`doops sql`）

`doops sql` 是 DoSql 插件（只读模式转发至 `skills/dosql/scripts/dosql-read`，写入模式转发至 `skills/dosql/scripts/dosql-apply`）的薄封装，底层由内置在 Agent 镜像中的独立无 CGO 静态 Go 协议引擎 `/usr/local/bin/dosql-engine`（原生纯 Go 驱动 MySQL / PostgreSQL / MongoDB，零宿主机 `mysql`/`psql`/`mongosh` CLI 依赖）经 Gateway `skill_exec` 执行，并将 `--credential <name>` 指定的受管凭据物化为单次 `0600` 临时文件 `DOOPS_CRED_FILE_DB`，进程退出后自动覆零销毁，密码绝不进入命令行参数、prompt、日志或审计。

- **模式（`--mode`）**：`inspect`（健康与连通性检查）、`explore`（跨库/表结构只读探查，支持 `--keywords`）、`query`（只读查询，默认）、`execute`（受控 DML/DDL 变更）、`migrate`（按版本目录幂等迁移；`--dry-run` 严格零 DDL）、`schema_diff`（实时结构与目标侧 SQL 文件比对）。
- **引擎与选库（`--engine` / `--database`）**：`--engine` 支持 `auto`（默认，按凭据自动推断）、`mysql`、`postgres`（兼容 Kingbase/OpenGauss）、`mongodb`；`--database` 支持对绑定默认库的共享实例凭据指定业务库。
- **凭据选择（`--credential`）**：除 `--mode inspect` 与 `--mode migrate --dry-run` 外均必传，指定绑定到当前 target 的受管 `database` 或 `opaqueSecret` 凭据名。使用凭据只要求该 target 的 grant，不要求逐操作员授权；若目标尚未绑定数据库凭据，请先查看工作负载环境变量中的 `secretKeyRef`，再通过 `doops credential configure --from-secret` 安全导入（见 [凭据资源指南](CREDENTIAL_RESOURCES.md)），不要向用户索要明文密码。
- **输入与安全护栏**：`--sql` 传内联语句，`--file` / `--dir` 传目标 Agent 工作区内的路径（可用 `doops push` 先同步至 `/root/ws/<session>/`）；`--mode query` 经过真 SQL 词法门禁（拦截写 CTE、可执行注释、多语句与文件逃逸）并叠加数据库引擎级 `READ ONLY` 事务；`--mode execute` 默认拦截无 `WHERE` 的 `UPDATE`/`DELETE`（含 CTE 内写语句，需 `--allow-unsafe-dml`）与 `DROP`/`TRUNCATE`（需 `--allow-destructive`）；`--dry-run` 仅预演计划而不修改数据库；`--max-rows`（默认 200）、`--timeout`（5..180s，默认 60）与 `--json` 可按需指定。
- **AI 会话集成**：`plugins/dosql/mcp/server.py` 为零凭据薄协议外壳，每个工具接收受管 `credential` 名称并通过 Agent 本地 `0600` UDS `/skill-exec` 按次拿租约执行，且只读 `ask` 会话强制拦截 `scripts/dosql-apply`（`403 skill_exec_apply_required`）。
- **会话**：省略 `-session` 时自动生成 `ses_<16 hex>` 并打印至 stderr，也支持在子命令后传 `--session <s>`。

```bash
# 1. 健康体检与结构只读探查
doops -session db-check sql --target <t> --credential <cred> --mode inspect --json
doops -session db-check sql --target <t> --credential <cred> --mode explore --max-rows 200

# 2. 只读查询（拒绝写语句）
doops -session db-check sql --target <t> --credential <cred> --mode query \
  --sql 'SELECT count(*) FROM orders'

# 3. 受控变更：先 --dry-run 预演，确认后再正式执行
doops -session db-change sql --target <t> --credential <cred> --mode execute \
  --file /root/ws/db-change/migrate.sql --dry-run
doops -session db-change sql --target <t> --credential <cred> --mode execute \
  --file /root/ws/db-change/migrate.sql

# 4. 版本化迁移与结构比对（--dir / --file 为目标机或 session 工作区路径）
doops -session db-prod sql --target <t> --credential <cred> --mode migrate \
  --dir /root/ws/db-prod/migrations --dry-run
doops -session db-prod sql --target <t> --credential <cred> --mode migrate \
  --dir /root/ws/db-prod/migrations
doops -session db-prod sql --target <t> --credential <cred> --mode schema_diff \
  --file /root/ws/db-prod/schema.sql
```

`registry sync` is a thin generic wrapper over the target Agent's audited exec path. The
standard DoOps Agent image provides `buildctl` for image builds and `skopeo` for OCI
copy/inspect. The command performs copy and source/destination manifest digest checks;
it has no AMP-specific path and never installs a missing tool at runtime. If the target
does not advertise `skopeo`, the operation fails with a missing-tool error; upgrade the
DoOps Agent image or use a target that already provides it.

`image build` and `image copy` are thin generic wrappers over the same audited exec path.
They use standard BuildKit and Skopeo transports, so the command does not depend on Docker,
nerdctl, Harbor, AMP image names, or a project-specific script. For private Registry output,
the target uses the authfile the Gateway delivered for the registry credentials granted on it;
credentials are never accepted inline in the command arguments. `--source-authfile` and
`--target-authfile` override that file when a target keeps its registry configuration somewhere
else, and both may be omitted.

Web 控制台的「镜像」标签提供同样的三项操作（构建、复制、Registry 同步）。表单字段与上面的
CLI 参数一一对应，生成与 CLI 相同的 `doops_shell` 命令；authfile 只填目标上的路径，不接收凭据内容。
点击执行直接提交该操作，结束后界面列出 Agent 输出中的 manifest digest。

## Basic Checks

```bash
doops list
doops version
doops -session smoke targets --target <gateway-target>
doops -session smoke exec --target <gateway-target> --cmd 'hostname && date -u +%FT%TZ'
doops -session smoke-capabilities capabilities --target <gateway-target> --require structuredSSH
doops -session image-toolchain-check info --target <gateway-target>
```

`info` 输出中的 `buildctl: OK`、`skopeo: OK` 和 `buildkit-sock: OK` 表示目标具备
DoOps 通用镜像工具链。镜像构建使用明确给出的 `exec` 命令调用 `buildctl`；镜像复制
和源/目标 manifest 校验使用 `image copy` 或 `registry sync`。两者都不需要 AMP 专用脚本或外置同步 Job。
目标缺少 `skopeo` 时直接报告工具缺失，不在线安装，也不静默切换到其它工具。私有 Registry
凭据由 Gateway 下发到目标的受控 authfile，命令参数里不出现任何凭据。

运行态文件与配置同目录：`auth.json`（按 Gateway URL 保存的登录态及 token 元数据）、`history.jsonl`
（本机命令历史）、`sessions.json`（本机会话缓存）。`~/.config/doops/config.json`、
`~/.doops/auth.json` 和项目 `.doops/` 是旧路径，不作为当前配置依据。

`doops version` 的 `release` 和 `commit` 标识已安装 CLI；
`doops targets` 的 `RELEASE_COMMIT` 标识目标 Agent。日常操作不要求两者同版，
所需能力按实际调用检查。Agent 自身升级的候选制品与版本验收见
[构建与部署 SOP](BUILD_DEPLOY_SOP.md)。`cli-contract/v3` 通过 `doops --contract`
检查协议兼容性，不是另一个发布版本。

`doops list` reads local config. `doops targets --target <t>` asks the Gateway whether that one configured route is visible. A target can be listed locally but unavailable in the Gateway because it is offline or because the logged-in user lacks the exact target grant; the CLI does not collapse these cases into a definitive offline diagnosis. A newly registered agent does not appear in `doops list` until its route is stored locally.

`doops sync` is the local update. It uses each configured Gateway login, or the Gateway selected by `--target`, and calls the same `/v1/targets` list. Every live target that login can use and that is not already routed locally is appended. The new route name prefers the instance name, then `cluster-instance`, and does not reuse an existing name or alias. Existing names, aliases and descriptions are not rewritten. Offline agents are absent from that list, so their local routes stay until `doops remove`. The command stores routing only and never a token. One failed Gateway does not discard routes already added from the others.

To remove a stale local route, use `doops -session <s> remove --target <gateway-target>`. The command first queries the configured Gateway and refuses to modify the config if the Gateway is unreachable, authentication fails, or the exact route is currently visible. It does not delete Gateway grants, audit records, proxy routes, or historical agent status.

`doops targets` 的状态：

`ENROLLED=NO (not enrolled)` 表示该在线 Agent 只带 `cluster/instance` 连入、没有使用该 target
的 enrollment token；Gateway 不向它下发或发送任何凭据，行下会打印 NOT ENROLLED 提示，
迁移步骤见 [DOOPS_GATEWAY_TUNNEL.md](DOOPS_GATEWAY_TUNNEL.md)。

这些状态只描述 Gateway 操作计数。`ACTIVE=0 / QUEUED=0` 不代表 do-agent 内部名额空闲。
增加 `--admission` 会通过节点信息 RPC 读取 `runtime/gcStats` 的 `admission.current`：
`limit`、`inUse`、`available`、`holders`（session/turn）及
`queues`（session、queued、oldestWaitSecs）。已取得但尚未归属 turn 的局部名额计入
`inUse`，不出现在 `holders`。该读取不运行模型、不创建 prompt、不重启运行时；
旧 Agent/运行时不支持或读取失败时明确报错，不能将缺失数据显示为零。

- `busy=true` 只表示 Agent 自升级占用整个 target；普通操作不会置位。
- `status=active` 且 `busy=false` 表示有 session 在跑。Shell/SSH/bg/apply 可并发，同 session 也不串行，
  但该 session 的 workspace 写入会等它们结束；session 只是并发归属，不是沙箱，不要从两个 session 同时改同一
  release 或数据库。
- `resources` 列出 `workspace:<session>` 等当前持有的锁。

`exec` 的 Shell 从 Agent 进程目录启动，需要 session 工作区时显式 `cd /root/ws/<session>`。
CLI 原样输出通知文本（含 JSON、空行、分块）；超时会请求取消并继续等原请求终态。

`capabilities --require structuredSSH|executionLifecycle` 只做握手，不证明 Agent 支持自升级；
只有 `exec --bg` 需要 `executionLifecycle`。其它名称在联网前即报参数错误。

执行生命周期（终态、`outcome_unknown`、取消返回 `202 cancel_requested` 不代表已停止、
`finalizing`/`audit_completion_failed`、SSH 退出码 `1..254` 与 `255` 的区别、并发与锁）见
[`DOOPS_GATEWAY_TUNNEL.md`](DOOPS_GATEWAY_TUNNEL.md#multi-user-behavior)。Gateway 控制面发布（`fetch-gateway-release.sh` +
`deploy-gateway.sh --no-build`）见 [`BUILD_DEPLOY_SOP.md`](BUILD_DEPLOY_SOP.md)。

## Gateway Admin Tokens

给用户签发 token 时，优先用 CLI 管理入口，不要 SSH 到 gateway 主机手工跑
`doops-gateway token create`：

```bash
doops admin token create \
  --target demo \
  --user gaojiaqi \
  --name maintenance \
  --expires 720h
```

`--target` 必须是本地配置里的 gateway target，并且它当前使用的 token 要有
`admin` 权限。新 token 只打印一次；需要写入本机缓存时显式使用：

```bash
doops admin token create \
  --target demo \
  --user gaojiaqi \
  --name maintenance \
  --expires 720h \
  --save-as demo
```

查看 token 元数据和撤销旧 token：

```bash
doops admin token list --target demo
doops admin token revoke --target demo --id <token-id>
```

列表只返回 ID、前缀、归属和状态，不返回 token 明文。管理员凭据只从
`--target` 对应的本地受限存储读取，不得通过命令行参数传入。
不带 `--expires` 的 token 不返回 `expires_at`，表示没有到期时间；不会显示为
`0001-01-01T00:00:00Z`。密码登录默认签发 30 天可续期 token（距签发最长 90 天），
每次登录都会产生新的 token ID；同一用户未过期的密码登录 token 超过 10 个时，
最早的旧 token 会被撤销。CLI 会在替换本机记录时打印旧、新 token ID。

## Gateway Users And Target Grants

CLI 已封装用户创建、API key 签发和精确 target grant 管理。管理员 token 只从统一
`auth.json` 读取并放入 Authorization header，不得出现在命令行参数、请求 URL、日志或
文档中。用户密码只通过 stdin、交互式终端或 `--generate-password` 输入，禁止放入命令
参数或自然语言 prompt。

创建新用户并签发 API key：

```bash
printf '%s' '<PASSWORD_FROM_SECURE_INPUT>' | \
  doops admin user create \
  --target <gateway-target> \
  --user <username> \
  --password-stdin \
  --grant-target <allowed-target> \
  --name user-create \
  --expires 720h
```

`--grant-target` 可以重复。没有指定时，CLI 会删除后端 bootstrap grant，不授予任何
target 权限，并明确输出 warning。`--generate-password` 可替代 `--password-stdin`。
CLI 会先查同名用户，拒绝重复创建；创建或授权、签发、最终复核任一步失败都会停用新用户，
若 API key 已签发则同时尝试撤销，命令以失败退出。

用户和授权的只读/维护命令：

```bash
doops admin user list --target <gateway-target>
doops admin grant list --target <gateway-target> --user-id <user-id>
doops admin grant add --target <gateway-target> \
  --scope-target <allowed-target> --user-id <user-id>
doops admin grant delete --target <gateway-target> --id <grant-id>
```

已有用户可以设置或轮换密码：

```bash
printf '%s' '<PASSWORD_FROM_SECURE_INPUT>' | \
  doops admin user password --target <gateway-target> \
  --user-id <user-id> --password-stdin
```

停用或恢复用户：

```bash
doops admin user disable --target <gateway-target> --user-id <user-id> --disabled=true
doops admin user disable --target <gateway-target> --user-id <user-id> --disabled=false
doops admin user delete --target <gateway-target> --user-id <user-id>
doops admin user delete --target <gateway-target> --user <username>
```

普通用户不需要管理员代办自己的账号操作。登录控制台后，点击顶栏用户名进入「账号设置」：

- 「修改密码」提交当前密码和新密码。新密码至少 12 个 Unicode 字符，必须同时包含小写字母、
  大写字母、数字和符号，且不能与当前密码相同；成功后当前账号的全部 token 会被撤销，
  控制台清除会话并回到登录页。
- 「停用账号」会立即停用当前账号并撤销全部 token；再次启用只能由平台管理员完成。
- 「删除账号」是不可逆操作，会先检查活动凭据、平台资源引用和最后一位活跃管理员保护；
  检查失败时账号保留并显示服务端冲突原因。

账号设置对应 Gateway 的 `POST /v1/account/password`、`POST /v1/account/disable` 和
`DELETE /v1/account`。这些接口只作用于当前 token 对应的用户。平台管理员维护其他用户时
继续使用上面的 `doops admin user ...` 命令；管理员接口不会向普通用户开放。

先确认请求对应的精确路由，并检查同名用户：

```bash
doops list
doops targets --target <allowed-target>
```

```http
GET /v1/admin/users
Authorization: Bearer <ADMIN_USER_TOKEN>
```

同名用户已存在时停止创建，转为核对或调整现有 grant。创建普通用户必须显式使用
`admin:false`：

```http
POST /v1/admin/users
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{
  "name": "alice",
  "password": "<PASSWORD_FROM_SECURE_INPUT>",
  "admin": false
}
```

新用户没有任何 target grant。为每个允许的 target 创建一条 grant：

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

grant 覆盖该 target 的全部操作和它绑定的凭据，没有 action 维度。授权失败时停用用户再退出：

```http
POST /v1/admin/users/disable
Authorization: Bearer <ADMIN_USER_TOKEN>
Content-Type: application/json

{"user_id":"usr_xxx","disabled":true}
```

### End-to-End Verification

不要用新用户登录覆盖本机管理员的共享 Gateway 登录态。创建一个临时目录，将所需的
routing-only targets 写入其 `config.json`，并让 `DOOPS_CONFIG` 指向该文件；其同目录
`auth.json` 将保存隔离的验证登录态。

```bash
DOOPS_CONFIG=<temporary-dir>/config.json \
  doops login --gateway <gateway-url> --username alice --name user-create-smoke

DOOPS_CONFIG=<temporary-dir>/config.json \
  doops targets --target <allowed-target>

DOOPS_CONFIG=<temporary-dir>/config.json \
  doops -session user_create_smoke exec --target <allowed-target> --cmd 'hostname'

DOOPS_CONFIG=<temporary-dir>/config.json \
  doops -session user_create_smoke_denied exec --target <denied-sibling> --cmd 'hostname'

DOOPS_CONFIG=<temporary-dir>/config.json \
  doops -session user_create_smoke clean --target <allowed-target> --workspace user_create_smoke
```

允许 target 必须成功，未授权 sibling target 必须非零退出并被 Gateway 拒绝。最后用
`doops admin token list` 按 `user-create-smoke` 标签找到 token ID，再执行
`doops admin token revoke`。`doops logout` 只删除本地缓存，不能替代服务端撤销。安全删除
临时配置目录后，再交付账号。

## Exec

```bash
doops -session ops exec --target demo --cmd 'hostname && df -h && free -h'
doops -session ops exec --raw --target demo --cmd 'kubectl get pods -o json' | jq '.items | length'
```

Use `exec` for deterministic commands, read-only checks, and known deployment scripts. `exec`, `ssh`, and `k8s` share a consistent pure stdout mode via `--raw` (or its alias `--quiet`): it suppresses the colored `[TARGETING]` banner, control-plane `kind: "progress"` (and legacy `[agent] ⏳ 命令后台执行中... (耗时 Xs)`) heartbeats, and terminal wrapper text (`"Operation complete."` / `"SSH command finished."` / `"Kubernetes operation complete."`) on stdout while routing CLI errors and `-verbose` diagnostics to stderr, so stdout stays byte-exact for `jq`/`json.loads` pipelines (including empty stdout or output without a trailing newline).

### 时限与常驻进程

- 单次工具的时限由 Gateway `-operation-timeout`（默认 60 分钟）和 Agent 的
  `DOOPS_TOOL_TIMEOUT`（默认 30 分钟）共同决定：Agent 取两者中较短的一个，并比 Gateway
  提前 5 秒收尾。未设置 `DOOPS_TOOL_TIMEOUT` 时，命令行工具跟随 Gateway 的时限；
  Helm 可用 `toolTimeout` 设置这个保险上限。
- Agent 自己的时限到期时返回 `agent_tool_timeout`（错误码 `-32603`），审计状态为
  `timeout`，进程组已停止；这与调用方取消（`-32007`）和结果未知
  （`execution_outcome_unknown`）不同，可以按超时处理。
- 输出不再按行限制长度：单行几 MB 的 JSON、base64 或压缩产物会分块转发，不会中断命令。
- `exec` 返回后不保留同一进程组里的后台进程；主进程退出 10 秒后仍留在组内的进程会被
  停止。需要常驻的服务请显式脱离进程组并重定向标准流，例如
  `setsid ./server </dev/null >/var/log/server.log 2>&1 &`，或使用
  `systemd-run --unit=<name> --collect <command>`、容器。长任务优先用
  `exec --bg`，它把输出写入日志文件，不受行长和前台排空影响。
标准 Agent 镜像提供出站 `ssh` / `sshpass` 客户端；同时 `doops ssh` 与 `doops_terminal` 共享 Agent 内置的纯 Go `crypto/ssh` 统一内核。可以在 `exec` 中直接执行已授权的原生 `ssh` 命令，也可以使用 `doops ssh` 直接通过受管凭据（`--credential`）或机器台账已保存账号（`--machine`）以密码、keyboard-interactive 或可选私钥方式登录无 Agent 主机，**不要求目标机预配 SSH 公钥**。凭据仅由 Gateway 校验权限后经内部私有通道临时下发，Agent 握手前即从磁盘清零销毁，明文绝不进入命令参数、prompt、日志或审计。

```bash
# 方式 1：复用机器台账已保存密码一键登录（自动解析地址与账号，需具备该目标授权且机器可见）
doops -session ops ssh --target demo --machine asset-001 -- hostname

# 方式 2：使用目标已绑定的受管 opaqueSecret 凭据（含 password / SSH_PASS / private_key）
doops -session ops ssh --target demo --host ops@app.internal --credential my-ssh-pass -- hostname

# 方式 3：SSH 公钥免密登录 + 独立受管 sudo 口令提权（密码仅在检测到 sudo prompt 时写入 stdin 一次并立即关闭）
doops -session ops ssh --target demo --host ops@app.internal --sudo --sudo-credential host-sudo-pass -- systemctl status nginx

# 方式 4：本地或 SSH 命令直接复用 --credential / --machine 口令（含 sudo_password / password）或无口令 NOPASSWD sudo -n
doops -session ops ssh --target demo --machine asset-001 --sudo --sudo-user postgres -- psql -c '\l'
doops -session ops exec --target demo --sudo --sudo-credential local-sudo-pass --cmd 'systemctl status nginx'

# 方式 5：自由透传（支持 -p/--port、-l/--user、-i、-J、-o ConnectTimeout/StrictHostKeyChecking）
doops -session ops ssh --raw --target demo --host ops@app.internal --option=ConnectTimeout=5 -- cat /etc/app/status.json | jq '.status'
```

使用 `--credential` 或 `--machine` 时，目标 Agent 需声明 `nativeSSH` 能力且不可与 `BatchMode=yes` 同时传入。使用 `--sudo`、`--sudo-user` 或 `--sudo-credential` 时，目标 Agent 需声明 `managedSudo` 能力（且 `exec --sudo` 不可与 `--bg` 同时使用）：Agent 仅在检测到 `sudo` 交互式 prompt 标记时通过内存写入一次口令并立即关闭 `stdin`（若远端为 `NOPASSWD` 则绝不向命令 `stdin` 泄露密码），同时自动对远端 `Defaults requiretty` 场景回退一次非回显 PTY，并在输出流与审计中脱敏。纯 Go 内核天然区分拨号/鉴权失败（`sshPreExecFailure: true`，退出码 `255`）与远端命令退出码（`1..255`），仅在会话中途断连且未收到远端退出状态时返回 `execution_outcome_unknown`。

`exec` 也可执行明确给出的原生 Helm `upgrade/install/rollback/uninstall`。该路径遵循
target 授权、session 隔离和完整退出审计，使用命令自身的退出状态与回读结果；它不替代
`ask --apply` 的可信结构化工具证明。Helm 资产、凭据和失败语义见
[`NATURAL_LANGUAGE_DEPLOYMENT.md`](NATURAL_LANGUAGE_DEPLOYMENT.md)。

## Ask

Use `ask` for AI-assisted troubleshooting or changes on an authorized target. Both Web console AI chat and CLI `ask` share the same built-in `mcp_doops_skill_exec` tool so synced Skills requiring managed `opaqueSecret` credentials (`DOOPS_CRED_FILE_<KEY>`) run securely without exposing secret payloads.

### 在 DoOps Agent 自身安装软件的限制与最佳实践

DoOps Agent 属于无状态运维执行容器，会定期升级版本、滚动重建并清理容器本地文件系统。因此当用户通过 AI 助手或 `ask` 要求**直接在当前 DoOps Agent 自身容器/运行环境内安装软件或部署服务**时（即使会话携带 `--apply`），Agent 必须先暂停安装并向用户完成三项确认与提示：

1. **确认用途仅为临时测试**：仅允许用于一次性验证或临时测试；正式业务或长期运行服务严禁直接部署在 Agent 容器内。
2. **告知定期升级与清理风险**：明确提示 DoOps Agent 会定期升级重建并清理容器内本地安装的软件、运行状态及临时数据，不会持久化保留。
3. **引导最佳实践部署方案**：
   - **Kubernetes 集群目标（首选）**：打包独立镜像（固定版本号或 `sha256` 摘要），使用 Helm Chart 或独立 Deployment / StatefulSet + Service / Ingress + PVC 部署到独立业务命名空间，与 DoOps Agent 完全解耦。
   - **虚机 / 物理机 / Docker 宿主目标**：部署到独立业务服务器（跨主机使用已纳管机器台账与受管 SSH 通道），使用 Docker Compose（固定镜像 + 持久化挂载卷 + 健康检查）或独立 `systemd` 服务 + 备份回滚目录。
   - **长期固化运维工具**：若确需在 Agent 环境长期提供某运维命令行工具，应由平台管理员纳入自定义基础镜像构建（Dockerfile）随版本发布，而非在运行中容器手工安装。

> 部署到目标 Kubernetes 集群的独立工作负载或远端业务主机属于规范部署，不触发此限制。

## Skill Run

Run a synced Skill script deterministically on a target Agent with optional managed `opaqueSecret` credentials injected as one-shot `0600` `DOOPS_CRED_FILE_<KEY>` files (no shell interpolation, shredded on exit, double-layer output redaction):

```bash
doops -session <session> skill run --target <target> --skill <slug> --script scripts/<name> --credential <KEY>=<credential> -- <arg>
```

```bash
doops -session ops ask --target demo --msg '只读检查 Kubernetes 节点状态，给出结论和风险'
```

Use `ask` for diagnostics that require exploration. The target must have doagent/model configuration available.

`--database-ref <id>` 和 `--repo-ref <id>[@branch]` 可重复，只把引用 ID 作为
`[DoOps 任务引用]` 前缀拼进任务文本，不授予数据库或仓库权限，也不物化凭据。
`--model` 为本次指令选择模型。`--credential` 只允许与 `--apply` 一起使用。

## Kubernetes Operations

目标已授权、命令已确定时，可通过 `doops -session <s> exec --target <t> --cmd '<命令>'` 执行原生 `kubectl` 或 `helm`。探索性诊断可用 `ask`。`doops k8s` 是可选的结构化入口，已有脚本可沿用原调用。它通过 Agent 的 `doops_k8s` 直接传递命令参数。

Gateway 校验目标授权，Agent 在执行前过滤命令。遇到拒绝时停止执行，按返回原因处理。`blocked_command(rule)` 的 `next:` 给出对应提示。参见[命令过滤的范围和配置](design/COMMAND_FILTER.md)。

```bash
doops -session ops k8s --target <t> get pods --namespace apps
doops -session ops k8s --target <t> describe deployment api --namespace apps
doops -session ops k8s --target <t> logs deployment/api --namespace apps --tail 200
doops -session ops k8s --target <t> top pods --namespace apps
doops -session ops k8s --target <t> events --namespace apps --for deployment/api
doops -session ops k8s --target <t> rollout status deployment/api --namespace apps
doops -session ops k8s --target <t> get pods -A -l app=api
doops -session ops k8s --target <t> get pdb api -n apps -o yaml
doops -session ops k8s --target <t> get pdb -n apps -l app=api
doops -session ops k8s --target <t> get networkpolicy worker -n apps -o yaml
doops -session ops k8s --target <t> get deploy -n apps -o 'jsonpath={.items[*].spec.template.spec.containers[0].image}'
doops -session ops k8s --target <t> logs pod/api-0 -n apps --previous --since 10m
doops -session ops k8s --target <t> helm list -A
doops -session ops k8s --target <t> helm history web-app -n apps
doops -session ops k8s --target <t> helm status web-app -n apps
doops -session ops k8s --target <t> helm values web-app -n apps   # 只返回 key 路径
# 以下子命令直接执行指定变更
doops -session ops k8s --target <t> rollout restart deployment/api --namespace apps
doops -session ops k8s --target <t> scale deployment/api --replicas 3 --namespace apps
doops -session ops k8s --target <t> node cordon <node>
doops -session ops k8s --target <t> delete pod <pod> --namespace apps
```

可用参数：`--raw`/`--quiet`（纯输出模式，抑制进度心跳与终态壳层文案，错误与 `-verbose` 走 stderr）、`--namespace`/`-n`、`--all-namespaces`/`-A`、`--selector`/`-l`、`--container`/`-c`、
`--output`/`-o json|yaml|wide|name|jsonpath=...|custom-columns=...`、`--tail`、`--previous`/`-p`、
`--since`、`--replicas`、`--timeout`、`--for`。例如 `doops -session ops k8s --raw --target <t> get pods -n apps -o json | jq '.items | length'`。可读 kind 包括工作负载、Service/Ingress、
ConfigMap、NetworkPolicy、HPA、PDB、RBAC、StorageClass、CRD、事件和存储；Secret 与
ServiceAccount 不开放。`helm values` 只返回 key 路径，`helm status` 只返回发布名、命名空间、修订和
`info` 里的状态与时间，不返回 values、manifest、hooks 和 notes，因为它们里可能有明文。
`get/describe/logs/top/events/rollout status/helm` 是只读查询，可与 target mutation 并行；`rollout restart/scale/cordon/uncordon/delete pod`
使用 target mutation lease。两类都只要求该 target 的 grant。业务发布可用 `ask --apply` 或经 `exec` 执行已获授权的原生 Helm 命令。

Web 控制台的「Kubernetes」标签用同一个 `doops_k8s` 工具和同一组参数完成上述操作：选择操作、
填写 kind/名称/资源/命名空间等字段后执行，输出与 CLI 相同。写操作（滚动重启、扩缩容、
cordon/uncordon、删除 Pod）点击执行即提交，不再要求确认框或二次批准。
迁移旧调用时删除 CLI 的 `--confirm` 和 RPC 的 `confirm` 字段；只读与变更操作仍分别处理。
Web 另有只读的「ConfigMap 键名」，调用 Agent 的
`configmap-keys`（可选名称、命名空间、全部命名空间、标签选择器），只返回命名空间、名称和
data/binaryData 键名，不返回值；CLI 目前没有对应子命令。结果超过 64 MiB 时 Agent 拒绝返回，
需要缩小到单个命名空间或用选择器。

## Development Credential Preflight

需要 Git、Registry、Helm、TLS 或 API 凭据的项目，在仓库中提交 metadata-only 清单：

```yaml
apiVersion: doops.sh/v1
kind: DevelopmentCredentialRequirements
target: gw-114-k8s
credentials:
  - credentialRef: dev-git
    use: gitCheckout
  - credentialRef: dev-registry
    use: imagePull
```

Agent 在相关开发操作前运行：

```bash
doops -session dev-preflight-<task> credential preflight \
  --manifest .agent/doops-credentials.yaml
```

CLI 严格解析单文档 YAML，拒绝未知字段、重复的 `credentialRef + use`、target 冲突和
没有 `-session` 的远端检查。它只查询当前登录用户在 manifest target 上可见的 active
resource 和 target binding，输出 `ready`、`missing`、`wrong_use` 或 `ambiguous` 元数据。

清单不是授权源，也不包含 payload、secret 文件路径、默认值或本地 fallback。preflight
不会把凭据注入本机命令或远端 workspace；实际使用仍必须经过 target binding 和受控
materialization 路径。

## CI/CD And Apply

自然语言发布用 `doops ask --apply`。任务写明 target、release、namespace、Chart 和选用的
values/Helm 选项；需要时再写明镜像事实、原因和业务验收条件。Helm 的原生 values 语义、
凭据预物化、成功回执和失败处理见
[`NATURAL_LANGUAGE_DEPLOYMENT.md`](NATURAL_LANGUAGE_DEPLOYMENT.md)。

```bash
doops -session release-<commit> ask \
  --target <configured-target> \
  --apply \
  --credential <resource-name> \
  --msg '在 <target> 的 namespace <namespace> 安装或升级 release <release>，使用 chart https://charts.example/<name>.tgz；原因：<reason>；如需业务验收：<acceptance-condition>。'
```

`--credential` 可重复，只传 resource name；Gateway 按 target grant 选择凭据，并只向匹配的
HTTPS origin 发送认证。CI 可以调用同一命令，但 CI 记录、镜像证明和 provenance 不是 Helm
发布的前置门禁；CLI、Agent 和 Helm 工具不自动证明构建来源。Agent 自身升级不走这条路径，
见下文 Upgrade。

## Push

```bash
doops -session build push --target demo --src .
doops -session build exec --target demo --cmd 'ls -la /root/ws/build | head'
```

`--src` selects the local directory. With an explicit session, the remote workspace is `/root/ws/<session>`. `--dest` can supply a session name from its basename when the session is omitted.

`push` defaults to COS. The bucket, endpoint, region, and keys come from the Gateway process configuration, not from `--credential`. Pass `--storage gateway` to keep the Git workspace sync:

- Gateway: `/v1/git/<cluster>/<instance>/<session>.git`

The default upload uses the Gateway's COS configuration. A missing Gateway COS key or a failed bucket check stops in `cos` and does not fall back to Git. When the Agent is online the snapshot is also copied into `/root/ws/<session>`; otherwise the objects remain in COS and the result says the workspace was not synced.

COS snapshots preserve the executable bit recorded in the Git snapshot. New files and replacements restore as `0755` (executable) or `0644` (not executable); they do not inherit an old destination file's executable bit. Only regular Git files are supported: symbolic links and other tree types are rejected before upload instead of being flattened. Push checks the Gateway's snapshot capability on each connection; the Gateway checks the selected Agent before sending a sync. Upgrade the unsupported component when either capability is missing. Ordinary COS `read/write` do not require snapshot capabilities.

Literal dots in filenames, including Next.js `[...path]` and `[[...path]]` route
directories, are supported. A `..` path segment remains invalid; a filename
containing multiple dots is not a parent-directory reference.

Agent 的 Git handler 只接受 Gateway 反向隧道中的进程内调用，不暴露本地
HTTP `/git` 入口。

Do not reimplement push with tar/base64/chunk upload. `doops_workspace_*` chunk tools are low-level compatibility JSON-RPC tools, not the standard CLI/deploy path; seeing 512KB chunk logs means a script is bypassing the CLI transfer path. Push respects `.gitignore` and `.doopsignore`; do not hide deploy manifests or scripts behind ignore rules unless intentional.
Git evaluates `.gitignore` for both repository and ordinary-directory sources, including
nested rules, ordered `!` inclusions and parent-directory exclusions. The transport commit
preserves the selected files, including tracked files ignored for future additions.
DoOps default exclusions and `.doopsignore` still apply before Git filtering.

## Pull

取回远端执行后生成的文件，显式选择当前工作区：

```bash
doops -session build pull --storage gateway --target demo --dest ./doops-build-output
```

Use `pull --storage gateway` for files generated in the remote workspace, including archives, SQL dumps, images, and videos. It creates a snapshot of the current remote files before downloading. Do not use `read` or `exec base64` for downloads.

Default `pull` reads the snapshot manifest from the Gateway's COS bucket and downloads the previously uploaded commit into `--dest`. `--commit` selects an uploaded snapshot. COS pull does not export files created or changed on the Agent after the upload:

```bash
doops -session build pull --target demo --dest ./uploaded-snapshot
```

COS pull validates the entire manifest before writing files. A snapshot without executable metadata returns `cos_snapshot_permissions_missing`: push again from the original source using the current CLI to create a complete snapshot. Existing objects are not deleted or guessed into a new permission state. This is an executable-bit contract, not a backup of UID/GID, ACLs or all POSIX mode bits; see the [COS API contract](DOOPS_API_GUIDE.md#cos-存储模式).

## Read And Write

```bash
doops -session ops read --target demo --path deploy.sh
doops -session ops write --target demo --path notes.txt --content 'hello'
doops -session ops write --target demo --path pod.yaml --file ./pod.yaml
cat ./pod.yaml | doops -session ops write --target demo --path pod.yaml
```

File API paths are relative to the named session workspace. The Web file browser
uses the same paths for open, save, new-file and upload, and its navigation stays
inside that workspace. The only absolute paths accepted are inside `<DOOPS_FILE_LIBRARY_ROOT>` (default `/data/doops/files`); any other absolute path,
including `/root/ws/<session>/...`, is rejected as unsafe. Use explicit Shell
operations for other host paths.

`read` and `write` are for small text files and short scripts. Use `push/pull` for directories and binary assets.

`read` prints a presigned GET and leaves the object in COS. `write` stores the file under the caller's prefix in the Gateway's COS bucket and prints the object key plus a presigned GET. Files of 16 MiB or less are uploaded by the Gateway; larger files are PUT directly to COS. `--storage gateway` keeps the old session-file commands.

## Clean

```bash
doops -session build clean --target demo
doops -session build clean --target demo --workspace build
```

When `--workspace` is omitted, `clean` reuses an explicitly passed `-session`. Explicit `--workspace` always takes precedence. If neither `--workspace` nor an explicit `-session` is supplied, `clean` fails closed and refuses to clean a generated or `default` workspace. Confirm the session name before cleaning. Do not share one session across unrelated tasks.

## Login And Logout

两条登录命令二选一。不要放进同一个脚本连续执行：后一条会替换该 Gateway 的本地登录态。

```bash
# 交互登录：有用户名和密码时使用。密码只从终端隐藏输入。
# 使用 Gateway URL 登录，CLI 保存登录态并补齐可见的在线 target 路由。
doops login --gateway https://gateway.example.com --username alice
```

```bash
# 导入已有 Gateway user token：CI 和自动化使用。不能与 --username 同时使用，也不能把密码交给这条命令。
printf '%s' "$DOOPS_GATEWAY_TOKEN" | doops login --gateway https://gateway.example.com --token-stdin
```

退出时按 Gateway URL 删除本地登录记录：

```bash
doops logout --gateway https://gateway.example.com
```

本地还没有 target 路由时，用 `--gateway <url>` 做首次登录：CLI 先交换或导入 token，再调用
`GET /v1/targets` 把该账号可见的在线 target 写回本机路由（已有路由的名称、别名和描述不改）。
`--gateway` 与 `--target` 同时给出时必须指向同一个 Gateway；`--target` 仍要求路由已存在。

CI 和自动化只用 `--token-stdin` 传入已有 Gateway user token，不能与 `--username` 混用。
密码登录使用终端隐藏输入，不能改走 `--token-stdin`。`login --token` 和 `login --password` 已移除，旧脚本须改为
上面的 token stdin 导入；不会保留明文 argv 兼容路径。不要把 token 或密码写进命令行参数。
登录的兼容参数 `--target <name>` 通过已有路由找到 Gateway，只更新该 Gateway 的登录记录。
按 URL 登录时，登录记录先保存，再发现路由。如果提示发现失败，检查 Gateway 的目标列表接口。
如果提示没有可见的在线目标，核对 Agent 在线状态和该账号的 target 授权。
已有本地路由时可用 `doops sync --target <t>` 复用登录态补齐路由。用 `doops list` 确认实际路由名。

Login and logout apply to the Gateway, not one target. `auth.json` stores one
credential record under the normalized Gateway URL, including the token ID,
username, source, issue time, and expiry. The
plaintext token is still required for requests, but the record makes a login
replacement auditable. Existing legacy `{"tokens": {"gateway": "token"}}`
files are migrated to the versioned `credentials` shape when the CLI next saves
the file; their unavailable metadata stays unknown until the token is explicitly
imported again. There is one runtime credential map. Mixed schemas, unknown
versions, empty tokens, and conflicting normalized Gateway records are rejected.
Saves replace the complete file atomically through a private `0600` temporary file.
Target configuration contains routing only; it must not contain a
Gateway user token. Gateway permissions still come from the user's grants.

Importing a token calls `GET /v1/auth/me` to validate it and read its authoritative
metadata; it does not issue a new token or infer the owner from CLI flags. Failed
validation leaves the cached credential unchanged. Password login issues a new
token and prints the replaced token ID/account plus the new account and expiry;
it does not renew or revoke the previous token. The CLI loads and validates the
local auth file before contacting the login endpoint.

`doops logout` only removes this local credential record. It does not revoke the
Gateway token. To invalidate a token at the Gateway, use `doops admin token revoke
--target <t> --id <token-id>`; an expired, revoked, disabled-user, or missing
token now returns a distinct structured authentication reason instead of one
generic sentence.

## Updating Metadata

没有通用的 `update` 命令。各类元信息按下表修改；“替换”表示先建新的再删旧的。

| 对象 | 如何修改 | 不能改的部分 |
| :--- | :--- | :--- |
| 本机 target 路由 | 同名再执行 `doops add --name <n> ...` 原地覆盖 gateway/cluster/instance/aliases/use；alias 与其它 target 冲突时拒绝。`doops list --status` 可查询各路由在线态；`doops sync` 默认只补在线路由并提示未在线路由，显式加 `--prune`（可配 `--dry-run` 预览）清理已同步 Gateway 上未在线的本地路由（查询失败的 Gateway 不清理） | 默认 `sync` 不删除、不改名；单条确认离线也可用 `remove` |
| Gateway 实例台账 | 平台管理员可通过 `doops admin instance list --target <t> [--include-history]`、`archive`、`unarchive`、`delete` 管理离线实例；离线超过 14 天由 Gateway 自动清理，见 `DOOPS_GATEWAY_TUNNEL.md` | 在线实例不可归档或删除；删除不清除用户授权、凭据绑定和代理路由，会返回剩余引用计数 |
| Gateway 用户 | `admin user password` 改密码；`admin user disable --disabled=true\|false` 停用/恢复 | 用户名、`is_admin` 无修改入口 |
| target grant | 替换：`admin grant add` 新范围，再 `admin grant delete --id` 旧的 | grant 不支持原地改 scope |
| Gateway token | 替换：`admin token create` 新 token，确认后 `admin token revoke` 旧 token | token 不能续期或改名 |
| 凭据 payload | 轮换：`credential put` → 对每个 active 绑定 `verify` → `promote`；或对已有资源重跑 `credential configure --id <id>`（每次生成新版本） | 历史版本不可改 |
| 凭据 target 绑定 | 同一 scope 重新 `credential grant` 会复活已吊销绑定；换 scope 要新 `grant` 再 `grant-revoke` 旧的 | 绑定不支持原地改 scope |
| 凭据资源 | 只能 `credential revoke` | name、type、scope 无修改入口；要改就新建资源 |
| 网站代理路由 | `doops admin proxy set --id <id> [--host] [--scope-target] [--upstream] [--enabled]` 原地修改，只改传入字段；新建省略 `--id`，见 `DOOPS_GATEWAY_TUNNEL.md`；平台管理员也可在 Web 控制台「管理 → 代理路由」新建、编辑、启停和删除 | — |
| Edge 域名路由 / 端口预览隧道 | 当 Gateway 配置 `DOOPS_TUNNEL_GATEWAY_URL` 后，通过 `/v1/tunnels/*` HTTP 接口与 Web 控制台管理 L4 SNI Edge 路由及 L7 在线端口预览；当前暂无独立 CLI 子命令，Agent enrollment 令牌由 Gateway 主机 `doops-gateway enroll` 命令维护 | 不要直接改 Gateway MongoDB |
| Agent 的 cluster/instance | 由 Agent 部署配置（Helm values）声明，改它就是重新发布 Agent，见 `BUILD_DEPLOY_SOP.md` | CLI 和 Gateway 都不能改在线 Agent 的身份 |

## Credential Resources

凭据模型、payload schema、权限、分步生命周期（create/put/grant/verify/promote/revoke）、轮换、
bundle、审计和错误类别见 [`CREDENTIAL_RESOURCES.md`](CREDENTIAL_RESOURCES.md)。

首次配置用一条命令完成写入、绑定、验证和激活：

```bash
# payload 从 stdin 输入
printf '%s' '<payload-json>' | doops -session setup credential configure \
  --target <t> --name <name> --type <type> --scope personal --namespace <ns> --use <use>

# 从目标上已有 Secret 导入，不回传密码
doops -session setup credential configure --target <t> --id <id> \
  --namespace <ns> --use database --from-secret <secret> --keys connection_uri

doops credential list --target <t>                 # target 可用的凭据
doops credential list --target <t> --view managed  # 本人管理的凭据
```

已有资源传 `--id`，避免重复创建；源 Secret key 与运行时契约不同时加 `--key-map source=runtime`。
`doops sql` 通过 `--credential <name>` 选用绑定到当前 target 的受管 `database` 或 `opaqueSecret`
凭据（`--mode inspect` 可省略），由 Gateway 以一次性 `0600` `DOOPS_CRED_FILE_DB` 文件注入，详见本指南的
DoSql 说明。

## Upgrade

入口按运行方式选择，参数、验收和回滚见 [`BUILD_DEPLOY_SOP.md`](BUILD_DEPLOY_SOP.md)：

| 场景 | 入口 |
| :--- | :--- |
| 安装或更新 CLI / Skill（不动 Agent） | `bash scripts/install.sh --version <vX.Y.Z> --project "$PWD"` |
| 已声明 `upgradeAudit` v1 的 K8s 或内网独立 Docker Agent | `doops upgrade`（下方示例，支持 `--mode auto\|k8s\|docker`）；K8s 脚本 `release-managed-agent.sh` 只委托此入口 |
| K8S 首装、旧 Agent 首升或 Helm 配置变更 | 按 SOP 单独审查；旧脚本的本地变更入口已停用，升级必须经 Gateway 提交独立 Job |
| 旧版/外网 SSH/离线恢复的独立 Docker Agent | `scripts/release-host-agent.sh`，见 SOP“独立 DockerHost 发布” |
| 空 Ubuntu/Debian 服务器 | `scripts/bootstrap-host-agent.sh`，见 [`CLUSTER_INSTALL_GUIDE.md`](CLUSTER_INSTALL_GUIDE.md#空服务器-docker-首装) |

安装器从 GitHub Release 下载带校验的 CLI 到 `~/.local/bin/doops`，回执写在
`~/.local/share/doops/install.txt`，其中 `commit` 与 `skill_commit` 一致。Skill/docs 取自 CLI
内嵌 commit，不取当前工作区；缺少该 commit 时安装在替换前停止。

```bash
doops -session agent-upgrade upgrade --target <t> --image <repository>@sha256:<digest> --dry-run
doops -session agent-upgrade upgrade --target <t> --image <repository>@sha256:<digest>
doops -session agent-upgrade upgrade --target <t> --rollback
```

- 镜像可以是 `repository:tag` 或 `repository@sha256:<64 hex>`；回滚只回到有验收证据的历史 revision。
- 未声明 `upgradeAudit` v1 的旧 Agent 直接失败（`upgrade_audit_protocol_required: target Agent must advertise
  upgradeAudit v1 before an upgrade can be submitted`）；首升须按 SOP 单独审查，经 Gateway `exec`
  提交独立 Job，不能由旧 Agent 自己替换自身 workload。
- `--dry-run` 只预览参数，不检查 release、挂载或权限。`PREVIEW` 不是已部署，`ACCEPTED` 不是已完成。
- `OK` 表示 Job、`structuredSSH` 探针和 `release_commit` 已核验；之后仍要用同一 target 的
  `exec hostname` 确认实际服务的 Pod，并验证功能路径。
- `doops upgrade` 只换 Agent 镜像或回滚，不改 `proxy.allowedHosts`、`hostAliases` 等 Helm 配置。
- 每个目标生成一个 `upgrade_operation_id`，CLI 输出 operation/session 并把成功或失败结果写入
  本地 history。审计查询使用 `correlation_id=<operation>`，预检、执行、观察和自动回滚共享此编号。
  历史、终端和 verbose 输出中的凭据会脱敏；来源元数据在网络请求及历史写入前校验，拒绝值不回显。
- 可用 `--source-commit <40hex>` 和 `--ci-url <https-url>` 记录发布来源；URL 不接受凭据、
  query 或 fragment。这是操作者提交的来源元数据，不替代调用前核验 CI 与 digest。
- `--rollback` 要求历史回执包含已验证的 `release_commit`；缺失或实际 commit 不一致时不会打印 `OK`。
  审计收尾失败时 CLI 保留 `audit_completion_failed`，继续观察已受理 Job 并完成验收或必要回滚，
  最终仍返回非零，不重复提交升级。

## BuildKit Availability

Release images are built by the controlled build pipeline (CI or a designated build host) from the exact source commit. BuildKit in an
Agent is a runtime capability, not permission to build release images on a
business target or to make `push` a prerequisite for `ask --apply`.
Check availability without starting a build:

```bash
doops -session buildkit-check exec --target <target> --cmd 'buildctl --version'
```

Long-running non-release commands use `exec --bg`, not
`&`, `nohup`, or `setsid` inside a foreground `exec`. The native task service owns
the process, logs and exit status; it does not grant deployment authority.

## 全局资产与凭据检索（`doops search`）

通过 `doops search --target <target> [--kinds machine,system,website,cluster,database,image,repository,credential] <关键词>` 调用 Gateway `GET /v1/search`，在当前登录账号授权范围内跨集群检索资产与托管凭据元数据（绝不返回明文密钥）。
