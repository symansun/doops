# Doops Agent 集群接入指南

本文档介绍如何将 `doops-agent` 接入 Gateway。Gateway 保存登记和授权，Agent 探测本机、缓存目标清单，并在目标上建立 session 工作区。

---

## 先选部署对象

本文是 Agent 安装与升级的入口。不要把 CLI 安装、Agent 注册、操作员登录和
Agent 镜像升级当作同一件事。下列脚本都在 `backend/scripts/` 下：在仓库根目录执行时
写 `bash backend/scripts/...`，在 `backend/` 目录内执行时写 `bash scripts/...`；
根目录的 `scripts/install.sh` 是转发入口，两种写法等价。

接入已有 Gateway 时，先确认其版本及 MongoDB 控制面连接正常；Gateway 启动时会自动幂等初始化全部规范集合与索引（含 `targets` 中的 `mode`/`kubernetes_available` 元数据），安装或升级 Agent 不会修改控制面数据库。详见 [Gateway 隧道与执行生命周期](DOOPS_GATEWAY_TUNNEL.md)。

| 当前状态 | 使用入口 | 前提 |
| :--- | :--- | :--- |
| 只安装客户端和 Skill | `bash scripts/install.sh --version <tag> --project <项目绝对路径>` | 不部署 Agent；不修改线上 Helm |
| 空 Ubuntu/Debian 服务器首次 Docker 接入 | `bash scripts/bootstrap-host-agent.sh ...` | root、唯一 cluster/instance、指定发布版本；模型由 Gateway 下发 |
| 已有标准 Helm / 独立 Docker Agent，支持新控制器和 `upgradeAudit v1` | `doops -session <s> upgrade --target <t> [--mode auto\|k8s\|docker] --image <已核验镜像>` | 已登录且获授权 Gateway；K8S 需共享 kubeconfig 或专用 ServiceAccount，独立 Docker 需宿主 Docker socket 或 `hostAccess` |
| 旧协议 Agent 首升、命令通道损坏或已有对象恢复 | 经 Gateway `doops -session <s> exec --target <管理target>` 提交经审查的独立 Job | 需在线授权管理通道；没有通用自动首升/恢复入口，不能用本机脚本替换自身 |
| 尚无同身份 Agent、release 或恢复对象的首次安装，或清理旧非 Helm 形态后重装 | `bash backend/scripts/install-k8s-agent.sh --gateway <url> --cluster <c> --instance <i> [--cleanup-legacy]`，见下文“安装” | 开放注册 Gateway 默认免 token；严格模式加 `--enroll-token-file` |
| 旧版/外网 SSH/离线恢复的独立 Docker Agent | `release-host-agent.sh` | 见下文 DockerHost 流程 |

标准 Helm Agent 的日常镜像升级是一条命令。镜像由操作方以显式 registry/repository/tag 构建并推送，
本仓库不含镜像发布流水线；`latest` 只表示最近一次推送的构建，不能证明来源：

```bash
docker pull registry.example.com/doops-agent

doops -session agent-upgrade upgrade \
  --target <configured-target> \
  --image registry.example.com/doops-agent@sha256:<verified-digest>
```

`--image` 也接受其它发布 tag 或 `repository@sha256:<verified-digest>`。tag 不是不可变版本证据。`--dry-run` 只预览参数，
不能证明控制器、挂载或权限可用。没有命令通道的旧 Agent 不能用这条命令自恢复。
当前 CLI 会将升级后的 Agent commit 与自身 commit 比较，因此先安装候选镜像
同版 CLI；升级前旧 Agent 不需要与 CLI 同版。
新 Gateway 在派发前检查 `upgradeAudit v1`，旧协议目标会被 blocked 并报
`upgrade_audit_protocol_required`，不会先创建 Job 再检查响应格式。
版本不同不等于协议兼容；旧协议的文本成功不能替代升级审计能力。

操作员在一台管理机上登录一次，同一 Gateway 的 targets 共用登录态。尚无本地路由时按 Gateway 首次登录，
CLI 会自动发现并写回可见 target 路由：

```bash
doops login --gateway <gateway-url>
doops -session preflight list
doops -session preflight targets --target <自动发现的 target>
doops -session preflight exec --target <自动发现的 target> --cmd hostname
```

登录支持账号密码交互，不必另外找管理员签发 token。已有登录不要重建隔离配置：
`DOOPS_CONFIG` 会改变配置及相邻 `auth.json` 的位置，单独 `doops add` 只添加路由，
不会复制登录态。Agent 接入认证与操作员登录认证相互独立。

### 操作员客户端安装（git、CLI、Skill）

新操作员机器按下面顺序执行。`install.sh` 从下载的 CLI 内嵌的发布提交读取 Skill 和文档，
所以必须先有 git 和一份包含该提交的仓库克隆：

1. 安装 git：macOS 用 `brew install git`，Debian/Ubuntu 用 `apt install git`。
2. 先确定要安装的发布 tag。唯一发布与安装源是 GitHub Releases
   （`https://github.com/symansun/doops/releases/download`）；默认分支是 `main`，
   克隆时**固定到该 tag**：

   ```bash
   git clone --branch <tag> --depth 1 https://github.com/symansun/doops.git
   cd doops
   ```

   已经克隆了 main 时，先 `git fetch --tags && git checkout <tag>` 再继续。
3. 安装 CLI 和 Skill。默认资产来源即 GitHub Releases；只给 `--target-gateway`，
   由首次登录发现 target：

   ```bash
   bash scripts/install.sh \
     --version <tag> \
     --project <项目绝对路径> \
     --target-gateway <gateway-url>
   ```

   `DOOPS_RELEASE_ASSET_BASE` 只用于把资产来源指向镜像；sha256、`release=... commit=...`
   身份和 CLI contract 校验不变。
4. 确认 `~/.local/bin` 在 `PATH` 中。两条登录命令二选一，不要连续执行：

   ```bash
   doops login --gateway <gateway-url> --username <user>
   ```

   ```bash
   printf '%s' "$TOKEN" | doops login --gateway <gateway-url> --token-stdin
   ```

   然后用 `doops list` 里实际出现的名字验证，不要另写一个示例名：

   ```bash
   doops list
   doops targets --target <configured-target>
   ```

   首次登录会调用 `GET /v1/targets`，把该账号可见的在线 target 写回
   `~/.agent/skills/doops/config.json`；已有路由的名称、别名和描述不会被改写。
   因此操作员不需要事先知道 Agent 的 `cluster/instance`。
   `doops targets` 的 `ENROLLED` 列显示该 target 是否用专属 enrollment token
   连接：`NO (not enrolled)` 表示该 Agent 通过显式开启的开放注册以 `cluster/instance` 连入；
   若需锁定该 target 身份或 Gateway 开启了 `DOOPS_REQUIRE_AGENT_ENROLLMENT=1`，可为其签发
   enrollment token 并重启该 Agent，步骤见
   [DOOPS_GATEWAY_TUNNEL.md](DOOPS_GATEWAY_TUNNEL.md)。

Windows 操作员机器走 Git Bash：发布资产含 `doops-windows-amd64`，Git for Windows
自带的 Git Bash 已具备安装器全部依赖（bash、curl、sha256sum、tar、install、git）。
在该终端里按上面第 1–4 步原样执行即可；安装器把 `mingw*`/`msys*`/`cygwin*` 识别为
`windows`，下载 `doops-windows-amd64` 并装到规范路径 `~/.local/bin/doops`
（Git Bash 按 PE 文件头执行，不需要扩展名），同时落一份 `~/.local/bin/doops.exe`
供 PowerShell/CMD 使用——后者需把 `%USERPROFILE%\.local\bin` 加入用户 `PATH`，
`doops` 经 PATHEXT 解析到 `.exe`。两条边界：`doops push`/`pull` 复用 Git for Windows
自带的 git 与 sh，不需要额外组件；中断清理在 Windows 上只终止 git 主进程，不杀整棵
进程组树，与 POSIX 行为存在合理差异。原生 PowerShell/CMD 不支持运行安装器。

约束：

- 安装前确认 `<tag>` 已在 GitHub Release 发布 CLI 二进制和 `checksums.txt`，
  不要凭 tag 列表假定可用。
- 本地缺少发布提交时脚本报 `Release commit ... is unavailable in local git objects` 并退出，
  不会自动 fetch，也不会混装其它版本。先 `git fetch --tags` 或 `git pull` 再重试。
- 安装结果：CLI 在 `~/.local/bin/doops`；同一发布提交的 Skill/docs 写入
  `<项目>/.agent/skills/doops/` 和 `~/.agent/skills/doops/`，同时更新用户目录和
  当前项目中已有的 `.codex/skills/doops/`、`.agents/skills/doops/`。
  不创建未启用客户端的目录，也不扫描其它项目。
  `~/.local/share/doops/install.txt` 记录 `skill_commit` 和全部 `skill_path`；
  每个路径的 `SKILL.md` 与 `docs/*.md` 均来自该提交，不保留旧版 docs。
- 更新只替换 Skill/docs，保留各目录的 config、auth 和历史记录。
  开发链接的 `SKILL.md`/`docs` 会被正式发布内容替换，链接指向的源码保持不变。
  整个 `doops` 目录是符号链接或文件类型异常时，在替换 CLI 前明确失败；
  先确认该入口的归属，再修正为独立安装目录，不沿未知链接写入。
  检查 `doops` 目录归属后，按物理父路径规范化并去重；HOME 尾斜杠或父目录别名不会
  导致同一份 Skill 重复替换，回执中的 `skill_path` 使用去重后的物理路径。
  配置仍在 `~/.agent/skills/doops/config.json`。不要先改已安装的副本。
- CLI、全部 Skill/docs 和回执在替换前暂存新内容并保存原版本。任一替换、回执写入或
  回执替换失败，安装器按逆序恢复原版本并非零退出；首次安装则移除本次新增的文件。
  这是失败恢复，不会继续使用旧版执行安装任务。回执成功落盘后才完成这一批制品更新；
  显式 `--target-*` 的配置变更仍在其后独立执行，制品恢复不修改 config/auth。
  恢复失败时保留 `.doops-install.*` 备份目录，stderr 给出失败目标及原版本备份位置；
  先按该位置核对并恢复，未恢复前不要清理备份。全部恢复成功或安装成功后才清理暂存。
- 管理员创建账号后交付给操作员的密码和 API key 只显示一次，不写入文档、issue 或提交。
  `doops admin user create` 只创建非管理员；管理员账号需调用 `POST /v1/admin/users` 并带
  `"admin": true`，见 [DOOPS_API_GUIDE.md](DOOPS_API_GUIDE.md)。

### 脚本入口与协议边界

- `install.sh` 只更新 CLI/Skill，成功不代表 Agent 已升级。
- target 显示 idle 但 `RELEASE_COMMIT` 为 `<unknown>`、只读命令返回
  `execution_outcome_unknown` 时，不是完整健康状态，不能据此执行 `doops upgrade`。
- `release-managed-agent.sh` 只委托 Gateway `doops upgrade --mode k8s`，依赖同一
  target 授权、`upgradeAudit v1`、预检、独立 Job、备份、验收和自动回滚。
  `KUBECONFIG` 不读取也不转发；`--kubeconfig`、`--values`、`--version`、
  `--cluster`、`--instance` 和旧 Helm 配置变更参数均直接拒绝。
- 脚本只接受发布者已经核验的不可变 `--image` digest，不在本机用 Docker 解析 tag。
  CLI 须与候选 Agent 制品同 commit，完整镜像与实际功能验收见
  [BUILD_DEPLOY_SOP.md](BUILD_DEPLOY_SOP.md)。

具备协议能力的在线 Agent，可使用以下升级委托入口：

```bash
bash scripts/release-managed-agent.sh \
  --target <target> --session <session> \
  --release <helm-release> --namespace <namespace> \
  --image <repository>@sha256:<verified-ci-digest> \
  --dry-run
```

这里的 `--dry-run` 仅预览参数，不是 server-side Helm dry-run，也不验证 live release、
挂载、权限或可恢复基线。正式升级使用相同参数去掉 `--dry-run`，由 CLI 和独立 Job
完成真实预检、备份、验收及失败自动回滚。旧协议首升必须另行审查完整独立 Job，
通过仍可用的授权 Gateway `exec` 通道提交；本仓库尚无通用提交配方。
没有在线授权管理通道时停止已有 Agent 的变更，不能切换本机 kubeconfig 或重跑初装。

## Kubernetes / K3s

### Agent、Gateway target 与集群身份

Gateway 的 `cluster/instance` 是路由及授权身份，不是 Kubernetes context 或 namespace。
一个 Agent 在哪个 namespace 运行，不决定它能管理哪些 namespace。Kubernetes API
按 Agent 实际使用的凭据和 RBAC 判断权限；给 Gateway 用户增加 target grant 不会创建 RBAC。

| `mode` | Agent 的判断依据 | 安装入口 |
| :--- | :--- | :--- |
| `kubernetes` | 环境中有 `KUBERNETES_SERVICE_HOST`，优先按 Pod 识别 | 本节的 Helm 安装 |
| `docker` | 未识别为 Pod，且有 `/.dockerenv` 或 `/run/.containerenv` | 下文的独立 Docker 安装或升级 |
| `linux` | 上述两种运行标志均未检出 | 可识别、展示；本指南只提供 Helm 和 Docker 安装入口 |

另看 `kubernetes_available`。Agent 用自己的身份运行 `kubectl --request-timeout=4s auth whoami --output=json`，仅当返回具名的已认证用户时报告 `true`。探测结果缓存 30 秒。Pod 可以报告 `false`，挂载有效 kubeconfig 的独立容器也可以报告 `true`。能列哪些资源仍取决于 RBAC。旧 Agent 缺字段时按「未上报」处理。

标准集群管理 Agent 使用专用 ServiceAccount。完整 values 显式包含：

```yaml
kubeconfig:
  source: serviceAccount
serviceAccount:
  name: doops-agent
rbac:
  create: true
```

`rbac.create=true` 由同一 Helm release 管理 ServiceAccount 和名为
`<namespace>-<serviceAccount.name>-cluster-admin` 的 ClusterRoleBinding；绑定只指向该
namespace 的这一个 SA。SA 和绑定都会出现在 `helm get manifest`，不使用 `keep`，
卸载 release 时一并删除。已有同名资源必须先核对主体和 owner，再显式收编；
只贴 Helm 标签不算完成收编。迁移和回滚见 [BUILD_DEPLOY_SOP.md](BUILD_DEPLOY_SOP.md#agent-rbac-纳管与回滚)。

这项设置赋予整个集群的管理权限，包括所有 namespace 的 Secret；获准操作该 target 的用户
通过 Agent 获得同一能力。Gateway 负责用户、target 授权及操作审计，Kubernetes 审计仍显示
`system:serviceaccount:<namespace>:<name>`，不用共享 `kubernetes-admin` 证书。
入口通过 `tokenFile` 引用 Pod 的短期投射 token，让 kubelet 轮换凭据；不复制 token 到 Git
或长期 kubeconfig。`serviceAccount` 模式拒绝空名称和 `default`。

`rbac.create` 默认 `false`，升级不会自动提升已有 Agent 权限。选择外部管理的 SA 时，
用 `kubeconfig.source=serviceAccount` 和其专用名称，RBAC 由外部声明负责；选择现有挂载
kubeconfig 时继续显式使用 `kubeconfig.source=mounted`，权限来自该 kubeconfig。
这两种既有输入不会在认证或授权失败后相互切换。新建集群管理 Agent 优先使用上述
Helm 管理的 SA 模式，保留可区分的身份和完整生命周期。

`hostAccess.enabled` 与 Kubernetes RBAC 是两组独立的部署开关，各自边界明确：
- **`hostAccess.enabled=true`（标准全功能运维默认）**：显式开放经受审计 `doops exec` + `nsenter` 进入 Pod 所在节点的操作系统入口，允许获该 target 授权的操作者执行节点排查与明确授权的宿主侧运维（含控制面节点本地运维，严禁打印或外泄密文）。它管的是宿主 OS 入口，不会自动给 Pod 的 `ServiceAccount` 创建 K8s `ClusterRoleBinding`。
- **`hostAccess.enabled=false`（`securityContext.privileged=false` / `values-least-privilege.yaml`）**：显式关闭宿主机入口，只保留 Pod 自身 `ServiceAccount` 的 Kubernetes RBAC 边界。若集群不希望开放宿主机访问，应在部署时直接关闭 `hostAccess.enabled=false`，而不是在开启 `hostAccess` 后再层层加码禁止进入宿主机。
- **Kubernetes `cluster-admin`** 同样只覆盖集群 API，不等于已取得其他节点或 hypervisor 的操作系统权限。

### 安装

标准 K8s Agent 首次安装与清理旧非 Helm 形态重装统一使用 `backend/scripts/install-k8s-agent.sh`
（底层调用仓库官方 `backend/deploy/helm/doops-agent` Helm Chart 并固定不可变镜像 digest；
开放注册模式下无需 enrollment token）：

```bash
curl -fsSL https://raw.githubusercontent.com/symansun/doops/main/backend/scripts/install-k8s-agent.sh | \
  bash -s -- --gateway https://<gateway-url> --cluster <cluster> --instance <instance> [--cleanup-legacy]
```

也可以在仓库内直接执行 `bash backend/scripts/install-k8s-agent.sh ...`（支持 `--dry-run` 预演、
`--enroll-token-file` 严格模式密钥文件、`--image-pull-secret`、`--no-privileged --rbac-namespaces`）。
脚本不接受明文 token 参数，也不会将密钥写入 values 或日志。

需要手工 GitOps 初装时，仍可直接使用 `backend/deploy/helm/doops-agent` 的已审查版本和完整 values，
由集群已经建立的授权管理流程实施：

1. 先核实目标集群和新 `gateway.cluster/instance`。同身份不能已有在线 Agent，
   也不能存在待升级、收编、恢复的 release、Deployment 或备份。离线不等于从未安装。
2. 将 Chart 版本、namespace/release/workload、固定镜像 digest、专用 ServiceAccount、
   受控凭据引用、完整 values 和初装清理方案放入目标集群的 GitOps 仓库，审查后实施。
   明确 `gateway.url/cluster/instance` 和集群权限；不将 token、kubeconfig payload
   或模型配置写入 values/Git。发布者保留 CI 来源、完整 commit 和 digest 证据。
3. 通过集群已有 GitOps 控制器或经审查的人工 GitOps 流程创建新资源。此步骤建立首个
   Agent 身份，不覆盖现有实例；失败按本次清理方案仅处理本次创建的资源。
4. 检查 Deployment 收敛、实际新 Pod Ready 和 imageID，登录 Gateway 并核对唯一
   `cluster/instance`、`release_commit`、`upgradeAudit v1`，再完成下文安装验收。
   若控制台经服务端代理登录 Gateway，给控制台和 Gateway 配置同一个
   `DOOPS_CONSOLE_FORWARD_SECRET`（Helm/Secret 注入），并按控制台前面的代理层数设置
   `DOOPS_CONSOLE_TRUSTED_PROXY_HOPS`；否则所有控制台用户共享同一个登录限流桶。
   Gateway 默认开启开放注册（`-require-agent-enrollment=false`，尚未确认过 enrollment token 的新 target 免密钥即可连入并接收凭据；已确认绑定过 token 的 target 继续强制校验）。仅当 Gateway 显式配置 `DOOPS_REQUIRE_AGENT_ENROLLMENT=1` 时，才须先签发该 target 专属的 enrollment token，并通过 `--enroll-token-file` / `values.gateway.enrollmentTokenSecret` 注入。
   未完成 Gateway 注册与验收前，不宣称 target 已可用。

初装完成后，Agent 生命周期切换统一通过授权、受审计的 Gateway：
在线且支持新协议的目标使用 `doops upgrade`；旧协议首升、收编、重装和恢复
按 [BUILD_DEPLOY_SOP.md](BUILD_DEPLOY_SOP.md) 审查独立 Job 后经 Gateway 提交。
不能重复套用“手工初装”来更新已有 Agent，或用其规避离线、权限、审计及协议错误。
`doops upgrade` 不修改 `proxy.allowedHosts` 或 `hostAliases`；
这类配置变更进入仓库 Chart/values，再由符合备份、验收和自动回滚要求的受审计独立 Job 收敛，
当前脚本不提供配置变更入口。普通业务仍通过明确 target 的 `ask --apply` 发布。

旧副本卡在 Terminating 时，先核对替代 Pod 已接管 Gateway，再检查事件、finalizer 和
节点运行时；不能仅凭一分钟超时就强制删除，也不要对同一身份再跑一次安装器。
进入 Pod 所在节点由 values `hostAccess.enabled` 控制，默认 `true`：Pod 与该节点
共享 PID namespace，并把节点根目录只读挂到 `/host`。显式 `false` 才把 Pod 留在
自己的 PID namespace。`hostNetwork` 保持关闭。进入该节点只通过 Gateway 的
`doops exec`，由 target grant 控制并写入审计，命令见
[PHYSICAL_HOST_ACCESS.md](PHYSICAL_HOST_ACCESS.md)。
这只到达 Pod 所在节点的操作系统，不跨越虚拟机的 hypervisor，也不能代替一份写明范围的 Helm values。

不需要宿主机入口和容器内镜像构建的目标可以收窄 Agent 自身权限：
`securityContext.privileged=false`（同时要求 `hostAccess.enabled=false`，否则渲染失败）
会去掉特权并设置 `allowPrivilegeEscalation=false`、丢弃全部 capabilities；此时
`nsenter` 和特权 BuildKit 不可用。`rbac.clusterRole` 可换成更小的 ClusterRole，
`rbac.create=true` 且 Agent 非特权时必须填写 `rbac.namespaces`，每个命名空间生成一个 RoleBinding。收窄 RBAC 后要单独验证
`doops upgrade` 所需权限。安装时优先固定 `image.digest`，不要依赖浮动标签。

业务目标使用 `values-least-privilege.yaml` 时，应指定专用 ServiceAccount、业务命名空间和符合实际职责的角色。模板的 `edit` 角色可访问该命名空间的 Secret，控制面和其他租户的 Secret 必须独立隔离。现有目标需通过独立配置变更迁移，单独升级镜像不会应用该模板。迁移后核对生效的身份、全部绑定、宿主访问和实际业务功能。

资源配额方面，Chart 默认设置 `resources.requests` 为 `cpu: 250m`、`memory: 512Mi`，
`resources.limits` 为 `cpu: "2"`、`memory: 2Gi`，避免 Pod 落入 `BestEffort` 在节点内存紧张时被优先驱逐。
承担高并发 AI 会话、定时巡检或容器构建的核心管理 Agent 建议在 values 中提高至
`requests: 500m / 512Mi`、`limits: "4" / 4Gi`；同命名空间的 `doops-gateway` 与 `doops-web`
建议配置 `requests: 200m / 256Mi`、`limits: "2" / 1Gi`，并配合命名空间 `LimitRange` 兜底。

## 空服务器 Docker 首装

支持使用 systemd 的 Ubuntu/Debian，amd64/arm64（所选发布镜像必须包含对应架构）。
这是首次安装入口，不用于覆盖已有容器。Gateway 默认开放注册（尚未确认过 enrollment token 的新 target 免密钥即可接入）；仅当 Gateway 显式启用 `DOOPS_REQUIRE_AGENT_ENROLLMENT=1` 时，才需要先在 Gateway 主机执行 `doops-gateway enroll create -cluster <cluster> -instance <instance>`，
把输出的明文写入仅 root 可读的 `0600` 文件（如 `/root/agent-enrollment.env`，含
`DOOPS_AGENT_ENROLL_TOKEN=<token>`），再通过 `--enroll-token-file` 传入（严禁把令牌明文直接写进命令行参数）。以下命令从仓库根执行，示例：

```bash
sudo DOOPS_AGENT_IMAGE_REPOSITORY=registry.example.com/doops-agent \
  bash backend/scripts/bootstrap-host-agent.sh \
  --version v0.3.332 \
  --gateway https://doops.example.com \
  --cluster my-cluster --instance node-1
```

`v0.3.332` 是明确示例版本，不表示动态最新版。服务器上不放模型配置：Agent 连上
Gateway 后，Gateway 把绑定到该 target 的 `modelProvider` 凭据下发给它，配置方式见
[CREDENTIAL_RESOURCES.md](CREDENTIAL_RESOURCES.md#model-provider)。没有绑定时 Agent
照常上线，只有 `ask` 会报“模型未配置”。

脚本使用 Docker 官方 apt 仓库安装 Engine/Compose，已安装 Docker 时验证并复用；
不卸载其它运行时、不迁移已有环境。拉取明确版本后锁定 registry digest，检查镜像
内版本信息，将 Compose 部署文件写入 `/opt/doops-agent`，使用 Compose 启动。
容器使用标准镜像要求的 privileged 模式；不发布宿主端口，不挂载宿主 Docker socket。
Agent 管理的是容器执行环境；此安装不会自动获得宿主文件系统或 Kubernetes 权限。

工作区和 Agent 状态用 Docker volumes 持久化。健康检查要求 Gateway 隧道已连接；
240 秒内失败则停止容器、返回失败并保留配置供排查，不输出可能含密钥的原始日志。
已有 `/opt/doops-agent` 或同名容器时拒绝覆盖。修正首装配置后可显式重试：

```bash
sudo docker compose -f /opt/doops-agent/compose.yaml up -d --wait --wait-timeout 240
```

选择未占用的 cluster/instance，安装前在管理端核对已有节点。注册不需要 operator
token；安装后的完整命令验收在已登录的管理机执行：

```bash
doops add --name gw-unicom --gateway https://doops.l8ai.cn \
  --cluster doops-unicom --instance unicom-1
doops -session unicom-install targets --target gw-unicom
doops -session unicom-install exec --target gw-unicom --cmd hostname
```

尚未登录的管理机先执行 `doops login --gateway <gateway-url>`。
本地健康仅证明隧道连接；管理端 RPC 和 AI 请求还须真实验收，不能仅凭启动完成宣称
全部功能可用。已有 Docker Agent 后续发布仍走下面的外部升级入口。

## 已有独立 Docker 节点

已有独立 Docker Agent 保持现网运行方式，不要求迁 K8S，也不允许旧 Agent 在自身进程内用 `exec` 替换自己。具备宿主 Docker socket 或 `hostAccess` 且支持新控制器的内网/NAT 节点可直接走 `doops upgrade --mode auto|docker`（通过独立兄弟容器控制器完成备份、验收与自动回滚）；尚未升级到支持该控制器的旧独立 Docker Agent、无宿主 Docker 访问权限或离线恢复场景，通过正式外部
`backend/scripts/release-host-agent.sh` 发布。脚本不是无 Agent 主机的安装配方，不自动迁 Compose/Helm。
显式 target/session、SSH 地址/用户/端口、原容器、cluster/instance 和 CI 制品参数、
真实只读预检、宿主锁、配置保留与外部回滚见
[主 SOP](BUILD_DEPLOY_SOP.md#独立-dockerhost-发布)。新接入方案须另行确认授权，不能为检查硬件擅自安装。

## 安装完成后的验收标准

CLI 不提供直连 Agent 安装入口。不要以“容器起来了”或“`ps` 里有进程”
作为安装成功标准；必须从 Gateway 和真实远程调用两侧验收：

- `doops -session install-verify targets --target <gateway-target>` 返回指定 `cluster/instance`，不是其它同
  Gateway 节点。
- 用该目标的 user token 读 `GET /v1/targets`，核对同一实例的 `mode` 和 `kubernetes_available`。再读 `GET /v1/assets/target-manifest?cluster=<cluster>&instance=<instance>`，对声明支持同步的在线实例核对 `supported`、`last_observed_at` 及 `applied_revision` 是否追上 `manifest.revision`。实机探测和清单落盘分别取证，安装后的文件位置见 [隧道协议](DOOPS_GATEWAY_TUNNEL.md#agent-资源心跳与清单下发)。
- `doops -session install-verify exec --target <gateway-target> --cmd 'do-agent --version'`
  返回当前发布版本。
- 容器运行时可见（`nerdctl` / `docker` / `podman`）。
- K8S 节点的 `kubectl` 和 Kubernetes 身份来源明确，不是查找开发机 kubeconfig；独立 Docker 不要求 K8S。
- 声明 BuildKit 能力的节点须验证 `buildctl` 与 `/run/buildkit/buildkitd.sock` 可见。
- 独立 Docker 发布还须完成主 SOP 的实际容器/镜像/版本、Gateway `release_commit`、structuredSSH 协议/argv/预期失败终态、foreground/bg RPC 流与 Root RequestID 验收；不宣称 SSH 目的地主机成功认证。

Gateway heartbeat、Agent 版本或容器运行时任一失败，安装都应直接视为失败；如果
节点所需的 `kubectl` 或 `buildkit` 为 `MISSING`，不能被当成具备相应能力的发布节点；
独立 Docker 未部署 K8S 本身不是升级失败。

---

## 连通性验证

新节点部署并启动容器后，需要确保该 agent 已主动注册到 gateway。

1. **添加 gateway 配置**:
   在 `~/.agent/skills/doops/config.json` 里追加或用 `doops add` 写入：
   ```json
   {
     "name": "new-cluster",
     "gateway": "https://gateway.example.com",
     "cluster": "doops-new",
     "instance": "master-1",
     "use": "新测试环境 via gateway"
   }
   ```

2. **登录 Gateway**:
   ```bash
   doops login --gateway <gateway-url>
   ```

3. **确认精确身份已注册**:
   ```bash
   doops -session install-verify targets --target new-cluster
   ```

4. **终端测试验证**:
   ```bash
   doops -session dev01 exec --target new-cluster --cmd "uname -a"
   ```

返回内核信息只证明远程命令通道可用；完成上节全部验收后才能宣布节点接入成功。
独立 Docker Agent 使用上述正式外部入口；非 Helm K8S 清单或 bind-mount 二进制不能
借此手工换镜像，也不能让当前 Agent 自行替换自己。

---

## 主机安全软件（EDR / CWPP / WAF）报备与双档位部署指引

DoOps Agent 是受管运维执行代理，具备真实的远程执行、SSH 通道与（默认档位下的）集群/宿主机访问能力。生产环境接入前，建议按本节清单向安全团队完成透明报备与加白，而非隐藏行为。

### 1. Helm 双档位权限选择

| 部署档位 | 适用场景 | Values 文件 | 核心权限差异 |
|---|---|---|---|
| **标准全功能运维档位（默认）** | 需要宿主机巡检（`nsenter`）、容器镜像构建（`buildkitd`）、跨命名空间集群运维 | 默认 `values.yaml`（存量升级零变更） | `securityContext.privileged: true`、`hostAccess.enabled: true`（`hostPID` + 只读挂载 `/host`）、`rbac.clusterRole: cluster-admin` |
| **最小权限合规档位** | 纯业务命名空间应用发布、日志排障、受管 SSH 跳板、强合规受限集群 | `-f backend/deploy/helm/doops-agent/values-least-privilege.yaml` | `securityContext.privileged: false`、`hostAccess.enabled: false`、`allowPrivilegeEscalation: false`、`capabilities.drop: [ALL]`、按 `rbac.namespaces` 隔离授权 |

### 2. 安全软件报备清单（加白模板）

向客户/内网安全团队提交报备时，提供以下不可变事实项：

- **不可变镜像标识**：发布流水线产出的固定 digest（`registry/doops-agent@sha256:<digest>`）。
- **容器内核心可执行文件**（可通过镜像校验输出对应版本 SHA256）：
  - `/app/doops-agent`：DoOps 执行代理（不含 Gateway 内置巡检脚本与安全特征词库）
  - `/app/doops-shell`：命令策略校验入口
  - `/usr/local/bin/tunnel-agent`：可选边缘预览隧道代理
  - `/usr/local/bin/dosql-engine`：数据库只读/受管协议引擎
  - `/usr/local/bin/kubernetes-mcp-server`、`/usr/local/bin/do-agent`
  - `/usr/bin/sshpass`：基础镜像预置的传统运维脚本兼容工具（平台受管 SSH 通道优先走纯 Go `doops_ssh`，并对 `sshpass -p` 口令做全链路脱敏）
- **合法进程链与网络边界**：
  - 主进程链：`tini -s -- /app/doops-agent`；可选子进程 `buildkitd`、`do-agent`、`tunnel-agent`；
  - 网络流向：仅主动单向出站连接配置的 Gateway 地址与端口（HTTPS / WSS），无入站管理端口暴露。
- **受管落盘路径**：
  - `/root/.agent/skills/<slug>/`：仅在显式执行巡检或管理员显式绑定目标时按需同步的 Skill 脚本目录（含 `host-security/scripts/rules/*.txt` 等纯文本检测规则）；
  - `/root/.doops/audit/`：交互会话审计日志（`*.log`）与历史文件（`.bash_history`）；
  - `/data/doops/`：可选持久化文件库目录。
- **WAF / IDS 探测报备**：
  - 若启用 `dosecurity-surface` 暴露面只读巡检，需将探测源出口 IP 与固定请求头 `User-Agent: DoOps-DoSecurity/2.0 (authorized read-only low-speed ...)` 报备至 WAF/IDS 白名单，且仅针对台账已授权资产执行。
- **受管 SSH 巡检命令形态（三层自适应传输）**：
  - **首选 SFTP 具名落地模式**（`sshSftpExec`，`doops.sh/ssh-sftp-exec/v1`）：默认 `DOOPS_SSH_SCRIPT_TRANSPORT=auto` 时，新版 Agent 通过纯 Go SFTP 将整套脚本与规则文件上传至 `<HOME>/.doops/skills/<slug>/<run_id>/`（可通过 `DOOPS_SSH_STAGE_DIR` 固定为如 `/var/lib/doops/skills`），直接执行 `exec sh <具名路径>`（无 `base64 -d`、无 `sh -s` 管道、无 `grep` 命令行特征词），执行完成后默认自动清理（`DOOPS_SSH_STAGE_CLEANUP=false` 可按 `<slug>/<sha12>` 持久留存配合 EDR 路径+哈希加白）；
  - **自动回退加密信道 `Stdin` 模式**（`sshStdin`，`doops.sh/ssh-stdin/v1`）：若目标机禁用 SFTP 子系统或目录只读，自动无缝回退至 SSH 加密信道 `stdin` 直传至 `exec python3 -`（无 `python3` 时自动回退 `exec sh -s`），同样不产生 `base64 -d | gzip -dc | sh`；
  - 每条巡检证据均记录 `transport`（`ssh_sftp_staged` / `ssh_stdin` / `ssh_legacy_encoded`）与 `script_sha256` 便于安全复核。
