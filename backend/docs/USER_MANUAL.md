# DoOps 用户手册

> 本手册面向日常使用 DoOps 的**普通用户（运维工程师 / 开发者）**与**平台管理员**，重点讲清四件事：
> 1. **概念与权限**：普通用户和平台管理员各自能做什么、边界在哪里；
> 2. **怎么用 Web 控制台**：按角色区分关键页面操作与高频工作流；
> 3. **怎么让 AI 帮你安装并接入 DoOps**：可直接发给 AI 助手的指令模板与标准接入规范；
> 4. **怎么用 CLI（`doops`）**：从安装、登录、会话到排障、发布、数据库治理与管理员命令的完整实战用法。

---

## 1. 先搞懂四个核心概念与两层权限

DoOps 以 **Gateway 为唯一控制面**：无论是 Web 控制台、命令行（`doops` CLI）还是 IDE AI 助手（Skill），都先经 Gateway 完成登录认证、目标授权和审计，再通过目标节点主动建立的**反向加密隧道**发给 `doops-agent` 执行。被管服务器与集群无需对公网暴露 SSH 或管理端口。

```mermaid
flowchart LR
  User["普通用户 / 平台管理员"] --> Web["Web 控制台 (/console)"]
  User --> CLI["doops CLI / IDE AI Skill"]
  Web --> GW["DoOps Gateway\n认证 · 目标授权 · 受管凭据 · 全量审计"]
  CLI --> GW
  Agent1["目标 Agent A\n(K8s 集群)"] -->|主动反向隧道| GW
  Agent2["目标 Agent B\n(Linux / Docker 主机)"] -->|主动反向隧道| GW
  Agent1 --> LLM["AI 引擎 (doagent)\n+ 受控 MCP 工具"]
```

### 1.1 四个核心概念

| 概念 | 通俗含义 | 日常注意点 |
| :--- | :--- | :--- |
| **Gateway（网关）** | 团队共用的控制面入口（如 `https://doops.example.com`） | Web 控制台和 CLI 登录的是同一个 Gateway，账号与权限完全一致 |
| **Target（目标节点）** | 接入网关的集群或服务器，由 `cluster/instance` 唯一标识 | **目标就是权限单元**：拿到某个目标的授权，即可使用该目标上的运维工具和已绑定凭据 |
| **Session（任务会话）** | 一次任务的上下文和远端工作区（默认 `/root/ws/<session>`） | 无需提前创建，任意合法名字即可；不同任务建议用不同名字（逻辑工作区不是安全沙箱） |
| **受管凭据（Credential）** | 模型密钥、数据库账号、镜像仓库密码、Git/Helm/TLS 密钥 | 加密存在 Gateway，运行时按需下发给目标 Agent，**密文绝不进命令参数、AI Prompt、日志或浏览器状态** |

### 1.2 普通用户 vs 平台管理员：权限边界总览

DoOps 没有繁琐的按钮级权限树，权限只分两层：**目标授权（Target Grant）** 管“能操作哪台节点”，**平台管理员（Admin）** 管“能不能改平台全局配置、公共台账、定时调度、安全策略与账号授权”。

| 能力域 | 普通用户（已获目标授权） | 平台管理员（Admin） |
| :--- | :--- | :--- |
| **登录与本人账号** | 登录控制台 / CLI；在顶栏「账号设置」修改**本人**密码、停用或删除本人账号 | 同左；并在「平台管理 → 用户/权限/令牌」维护**所有账号** |
| **目标运维（AI 助手 / 终端 / 部署包 / 知识库）** | 在本人获授权的在线目标上**完整使用** | 与普通用户一致（同样需具备对应目标授权） |
| **发布工作负载 / 升级 Agent** | **可用**（只要拥有该目标授权，全程受 Gateway 审计与独立控制器保护） | 同左（缺模型时额外可见 `modelProvider` 配置跳转入口） |
| **自动化与巡检** | 「定时任务」**只读**；可发起即时巡检、查看授权目标执行记录、管理**本人**后台任务（`exec --bg`） | 可**新建 / 编辑 / 启停 / 删除 / 立即执行**全局定时任务 |
| **资产台账（机器 / K8s / 业务系统）** | 查看授权范围资产；在 K8s 中可登记/发现待接入集群并操作授权集群工作负载 | 新增/批量导入机器与登录凭据、绑定宿主诊断、确认写入挖掘标签、导入/维护全局集群与业务系统 |
| **数据库 / 网站 / 镜像** | 授权目标上完整使用（Web 数据库严格只读，支持跨环境对比；写入走 CLI `doops sql --mode apply`） | 同左 |
| **受管凭据** | 查看目标可用凭据；创建和管理**本人 `personal` 个人凭据**与个人凭据组 | 创建管理 **`platform` 平台凭据**（含 `modelProvider` 模型服务）、平台凭据组、他人凭据及从 Secret 导入 |
| **监控与态势 / 审计** | 查看本人授权目标的态势、资源监控、Agent 运行状态与**本人审计记录** | 查看**全网**态势、全网资源、配置**持久化阈值告警规则**、查看全员调用/Token 排行与**全局审计** |
| **插件中心（场景包 / Skill / MCP）** | 场景与 MCP **只读**；可上传/编辑/删除**本人自定义 Skill** | 切换 5 套场景包、启停插件、安装/卸载 `.zip` 外部插件、管理系统 Skill 与全部外部 MCP |
| **平台管理（`/console/admin`）** | **不可见、不可访问** | **专属全量治理**（9 个页签：实例、配置中心、用户、权限、令牌、敏感词、代理路由、出站 Webhook、Agent管理） |

> **两个容易搞混的重点**：
> 1. **「发布工作负载」和「升级 Agent」不是管理员专属**：只要管理员把某个生产目标授权给普通用户，该用户就能在该目标上发起发布与升级，因此分配生产目标权限请务必谨慎。
> 2. **普通用户也能自建「个人凭据」和「自定义 Skill」**：不需要凡事找管理员，但平台级模型配置（`modelProvider`）、系统内置 Skill、MCP 服务与定时巡检计划须由管理员维护。

---

## 2. 让 AI 帮你安装与接入 DoOps（标准操作指示）

如果你使用 **Claude Code、Codex、Cursor、OpenCode、Antigravity** 等 AI 编程助手，可以直接把本节的提示词发给 AI，让它按照官方规范完成 **CLI 安装、项目 Skill 同步与接入验收**。

### 2.1 直接复制给 AI 的提示词模板

#### 场景 A：在本机和业务项目中安装 DoOps CLI + Skill（普通用户 & 管理员通用）

```text
请严格按 DoOps 官方用户手册的「AI 安装接入规范」帮我安装 DoOps CLI 并接入当前项目：
1. 发布版本（tag）：<填写如 v0.3.87，不确定请先查询 GitHub Releases 最新 tag>
2. Gateway 地址：<填写如 https://doops.example.com>
3. 业务项目绝对路径：<填写当前项目绝对路径，如 /path/to/my-app>
4. 如需使用镜像源，请使用 DOOPS_RELEASE_ASSET_BASE=<可选，默认留空走 GitHub Releases>

要求：
- 只用官方 scripts/install.sh 从 Release 资产校验安装到 ~/.local/bin/doops，不要本机编译替代。
- 不要在对话中索要或写入我的密码/Token；安装完后给出准确的登录命令由我自己在终端交互输入密码。
- 登录完成后帮我运行连通性验收命令并汇报结果。
```

#### 场景 B：让 AI 协助接入一台新的服务器 / 集群 Agent（仅管理员 / 基础设施负责人）

```text
请先阅读 backend/docs/CLUSTER_INSTALL_GUIDE.md 和 backend/docs/USER_MANUAL.md，
帮我把一台新节点接入 DoOps Gateway（地址：<gateway-url>，目标标识：<cluster>/<instance>）：
- 如果是空 Ubuntu/Debian 服务器走 Docker 首装：先核对前提与 enrollment token 要求，生成可执行的 bootstrap-host-agent.sh 命令让我确认；
- 如果是 Kubernetes 集群初装：只协助整理 GitOps Chart/values 清单与验收步骤，不要把任何密钥或 kubeconfig 写入 Git，也不要在已有在线 Agent 上重复初装。
```

### 2.2 AI 执行安装与接入的标准步骤（给 AI 的硬性指示）

当用户要求 AI 安装并接入 DoOps 时，AI **必须**严格按以下 4 步执行，不得跳步或自造路径：

1. **第一步：先核实 3 项输入，缺项直接问用户**
   - 要安装的发布版本 `<release-tag>`（确认该 tag 在 GitHub Releases 已发布对应平台二进制与 `checksums.txt`）；
   - Gateway 地址 `<gateway-url>`（生产环境必须 `https://`）；
   - 要写入 Skill 的业务项目绝对路径 `<project-abs-path>`（目录须已存在）。

2. **第二步：固定 tag 克隆仓库并运行官方安装器**
   - macOS / Linux 直接在终端执行；**Windows 必须在 Git for Windows 自带的 Git Bash 中执行**（原生 PowerShell/CMD 不支持运行安装脚本，安装器会在 Git Bash 下同时生成 `~/.local/bin/doops` 与 `~/.local/bin/doops.exe`）。
   ```bash
   git clone --branch <release-tag> --depth 1 https://github.com/symansun/doops.git /tmp/doops-release
   cd /tmp/doops-release
   bash scripts/install.sh \
     --version <release-tag> \
     --project <project-abs-path> \
     --target-gateway <gateway-url>
   ```
   - 如用户已有仓库克隆，可改为 `git fetch --tags && git checkout <release-tag>` 后执行 `bash scripts/install.sh ...`。
   - 确认 `~/.local/bin` 已在 `PATH` 中（未配置时提醒用户加入 `~/.zshrc` 或 `~/.bashrc`）。

3. **第三步：把登录命令交给用户本人执行（严禁 AI 代输明文密码）**
   - 交互式账号密码登录（推荐，密码隐藏输入）：
     ```bash
     doops login --gateway <gateway-url> --username <username>
     ```
   - CI / 已有用户 Token 登录（与上面**二选一**，禁止连续执行）：
     ```bash
     printf '%s' "$DOOPS_GATEWAY_TOKEN" | doops login --gateway <gateway-url> --token-stdin
     ```
   - 首次登录会自动拉取该账号可见的在线目标并写入 `~/.agent/skills/doops/config.json`，**无需提前知道 `cluster/instance`**。

4. **第四步：完成安装与连通性验收**
   用户登录完成后，AI 运行以下只读命令核验安装与隧道健康，并向用户汇报结果：
   ```bash
   doops version                                               # 核对 release tag 与 commit
   doops --contract                                            # 核对契约版本 (doops.sh/cli-contract/v3)
   doops list --status                                         # 核对自动发现的目标及实时在线状态
   doops -session onboard-check targets --target <target>      # 核对精确路由在线与注册状态
   doops -session onboard-check exec --target <target> --cmd 'hostname && uname -a'
   ```
   - 若项目使用受管凭据（Git / Registry / Helm / TLS / API），提醒在业务仓库提交元数据清单 `.agent/doops-credentials.yaml` 并执行预检：
     ```bash
     doops -session dev-preflight credential preflight --manifest .agent/doops-credentials.yaml
     ```

### 2.3 AI 安装与接入红线（AI 绝对不能做的事）

- **禁止用本机编译替代正式安装**：不要对普通用户执行 `go build` 或 `dev-link.sh` 代替 `install.sh`（`dev-link.sh` 仅限 DoOps 自身源码开发）。
- **禁止处理明文密码/Token**：不要要求用户把密码或 Token 发在聊天框里，也不要写入命令参数、脚本、日志或 Git。
- **禁止直接修改安装后的 Skill 副本**：项目下的 `<project>/.agent/skills/doops/` 和 `~/.agent/skills/doops/` 由 `install.sh` 统一覆盖维护，不要手动编辑副本，也不要把 `~/.agent/skills/doops/config.json`、`auth.json` 提交进 Git。
- **禁止混淆 CLI 安装与 Agent 部署**：`install.sh` 只安装本机 CLI 与 Skill，**不会**安装或升级线上服务器的 `doops-agent`。

---

## 3. Web 控制台怎么用（分角色关键页面操作指南）

### 3.1 首次进入：5 分钟跑通闭环

#### 第一步：登录与选目标（普通用户 & 管理员）
1. 浏览器打开团队控制台地址（如 `https://doops.example.com/console`；本地开发默认 `http://localhost:3000/console`）。
2. 输入 **Gateway 地址**，选择 **账号密码** 或 **Token** 登录（加 `?demo=1` 为纯本地模拟演示，不连真实节点）。
3. 登录后点右上角 **目标 Agent 选择器**，选一个 **在线** 目标（目标 ≥ 6 个时可搜索，按 `Esc` 收起）。
   - 如果列表为空：**普通用户**请联系管理员在「平台管理 → 权限」授予目标；**管理员**请确认 Agent 已上线。

#### 第二步：跑通第一条命令（普通用户 & 管理员）
1. 左侧点击 **「目标运维 → 终端」**，默认打开 **「交互终端」**。
2. 输入 `hostname && df -h` 回车，看到远端返回即证明隧道与目标权限已通。

#### 第三步：解锁「AI 助手」与终端 AI（需管理员配置模型凭据）
新接入的 Agent 默认不带大模型密钥，此时终端、K8s、部署包均可用，但「AI 助手」会提示未绑定模型。
- **普通用户**：看到顶部提示后，联系管理员为该目标配置 `modelProvider` 凭据。
- **平台管理员**（约 1 分钟完成）：
  1. 点「AI 助手」横幅的 **「配置模型凭据」**（或进 **「资产台账 → 凭据 → 我管理的」** 筛选「模型服务」）。
  2. 新建类型为 **`modelProvider`** 的平台凭据，按每行的 4 步进度依次点完：
     - **`1/4 待写内容`**：填写服务商、Endpoint、模型名与 API Key（提交即清空，永不回显）；
     - **`2/4 待绑目标`**：勾选需要启用 AI 的目标（免填 K8s 命名空间）；
     - **`3/4 待验证`**：触发目标 Agent 做一次真实模型连通测试；
     - **`4/4 待激活`**：点激活变为 **`已生效`**。
  3. 点击顶部 **「返回 AI 助手并重连」**，无需重启 Agent 即刻可用。

---

### 3.2 导航与目标运维（日常核心操作）

#### 首页（全网运行指挥台）
- **【普通用户】**：查看本人获授权目标的 KPI、在线节点工作台与「待处理异常」聚焦区；在节点列表按类型/IP/标签搜索，悬停节点一键进入 **「AI / 终端 / 监控」**；右侧「近期动态」查看本人可见巡检记录。
- **【平台管理员】**：查看全网节点与全局实例汇总；顶栏额外显示 **「接入 Agent」** 入口；右侧「近期动态」可自由切换 **「操作审计 / 巡检记录」**。

#### Agent 概览（`目标运维 → Agent 概览`）
包含三张页签：**「运行概览」**（节点信息与 `kubectl`/`buildctl`/`skopeo` 工具链状态）、**「资源对账清单」**（实时发现 vs 平台台账五态对账）、**「台账分配范围」**。
- **【普通用户】**：三张页签均可查看，「资源对账清单」与「台账分配范围」为**只读**核对。
- **【平台管理员】**：可在「资源对账清单」点 **「登记到台账」** 一键收编新发现集群/命名空间；在「台账分配范围」点 **「管理分配范围」** 就地分配或撤销。

#### 终端（`目标运维 → 终端`，普通用户 & 管理员能力一致）
1. **交互终端 vs 命令模式**：顶栏分段切换。日常排障用 **「交互终端」**（真实 PTY，支持 `cd`/`vim`/`top`/`Ctrl-C`、刷新自动续接）；确定性脚本或长耗时命令切 **「命令」**，点 **「后台运行」** 脱离页面跑（`exec --bg`），点 **「停止」** 请求远端取消。
2. **双 AI 协作模式**（顶栏一键切换）：
   - **「提示命令」（默认，快答不进 AI 助手）**：输入 `# 查看 8080 端口占用` 或 `? 如何查看大文件`，底部立即给解释与建议命令，可点 **插入 / 运行 / 复制**（高风险命令强制仅插入，由你确认后手动回车）。
   - **「派给 AI」（多轮自主排查）**：输入 `@ai 排查 502 错误` / `## 检查内存泄漏` 前缀，或按 `⌘I`（Windows/Linux 为 `Ctrl+Shift+I`）在提问框点 **「派给 AI」**，自动携带当前目录和最近输出展开右侧 **「AI 协同」** 分栏（普通自然语言自动拦截默认关闭，避免在交互程序中回车被误截胡，可在支持 OSC 133 的目标上按需开启）。
3. **拖选右键菜单**：在输出区拖选报错后右键（按 `Shift`+右键保留原生菜单），可 **复制 / AI 单次解释 / 转入 AI 协同深入排查 / 粘贴到终端**。

#### AI 助手（`目标运维 → AI 助手`）
- **【普通用户 & 管理员】**：
  - 空会话点击 **常用提示词** 快速起手（仅填入不自动发送）；
  - 点顶栏 **「历史会话」** 随时切回过往 Web 或 CLI 对话继续追问；
  - 点顶栏 **「终端」** 开关，原地展开可拖拽分栏：AI 建议命令一键 **「填入终端 / 终端运行」**，人工在终端执行完后点 **「← 发给 AI」** 回传输出，且默认开启 **「AI 回显」**（AI 执行的脱敏命令会自动同步到终端画布，人工输入或全屏程序时自动排队绝不打断）。
- **【平台管理员额外可见】**：顶栏 **「凭据」** 菜单与缺模型横幅中的 **「配置/更换模型凭据」** 直达按钮。

#### 自动化（`目标运维 → 自动化`）
- **【普通用户】**（页头标注「本人授权范围」）：
  - **定时任务**：**只读**查看已配置计划与历史报告，可点折叠区发起 **「即时执行 / 巡检」**；
  - **执行记录**：按来源/状态/目标筛选授权目标的报告，支持 **「仅复检异常/离线项」** 与导出；
  - **一次性后台执行**：管理**本人提交的** `exec --bg` 任务，支持日志查看、**「AI 解释任务」**、导出与 **「停止」**。
- **【平台管理员】**（页头标注「全局权限」）：在 **定时任务** 页签可 **新建 / 编辑 / 启停 / 删除 / 立即执行** 全局周期任务（支持系统 Skill、Shell 命令或 AI 提示词）。

#### 部署包 & 知识库 & 审计记录（`目标运维`）
- **部署包**（普通用户 & 管理员一致）：浏览 `/root/ws/<session>`，支持点击或拖拽上传文件/文件夹（单文件 ≤ **64 MiB**，中断可点「继续上传」续传）、在线新建/重命名/删除、编辑文本（≤ **1 MiB**）与 Markdown 预览。
- **知识库**（普通用户 & 管理员一致）：Markdown 分栏编辑器 + 大纲导航（单篇 ≤ 1 MiB，AI 助手默认可读）；保存前自动冲突检测，删除进 `.trash/` 回收站。
- **审计记录**：**【普通用户】** 仅查本人操作与引用本人凭据的记录；**【平台管理员】** 可查全平台全局审计。

---

### 3.3 资产台账（无在线 Agent 也可浏览历史台账）

资产录入与编辑表单内嵌 **「AI 辅助填写」**（仅填名称、规格、标签等非敏感字段，绝不填密码/私钥）。

资产台账页面同时提供内置 `asset-inventory` Skill 工作台。输入自然语言资产需求后，Agent 只读取现有资产接口并返回结构化计划，页面会展示资产类型、目标范围、拟变更字段、当前版本和验证步骤。未明确确认前不会提交写入。

确认后，控制台按计划逐项调用现有资产接口。机器台账和业务系统使用平台管理员权限及 `expected_revision` 乐观锁，业务资产目录和个人资产记录遵循各自接口的版本校验。每项结果都会显示成功、冲突、权限拒绝、目标不可用或部分失败原因。计划中出现密码、Token、私钥、Secret 或其它凭据载荷时，页面会在提交前停止处理。

该工作台由 Skill 的 `plugin.yaml` 中 `ui.views` 的 `asset_inventory` 类型声明。其它 Skill 可以复用同一视图类型而无需在前端增加 Skill 名称判断。

| 页面 | 【普通用户】怎么用 | 【平台管理员】额外怎么用 |
| :--- | :--- | :--- |
| **机器台账** | 查看授权目标关联的机器；按类型、在线态与 `key=value` 标签交集筛选；查看宿主诊断并一键进「目标运维 / 资源监控」 | **手工新增 / 编辑 / 多行文本导入 / CSV 导入（≤2000 行）/ XLSX 凭据批量导入**；绑定宿主指纹；执行 **「批量部署挖掘与打标」** 并确认合并写入标签 |
| **Kubernetes** | 登记待接入集群、点 **「从 Agent 发现」** 关联本人待接入集群；点进命名空间浏览 Pod/Deployment/Node/事件并执行日志、重启、扩缩容、`cordon`、删 Pod（目标无 K8s 时入口自动隐藏） | 点 **「从 Agent 导入」** 直接入平台台账、**「更新纳管范围」**、**「解除来源关联」** |
| **业务系统** | **只读**查看授权目标关联的业务系统与部署/数据库依赖 | **「登记系统」** 与 **「编辑系统」** |
| **数据库** | 选实例与凭据 → 预览表数据 → **「SQL / 预检」**（只读 SQL 与 `lint` 门禁）→ **「结构治理」**（Schema / 漂移 / 流水 / 迁移状态）→ **「跨环境数据库对比」**（双在线目标或离线 `.bundle.json` 对比，一键下载 `sync.sql`；Web 端严格只读） | 与普通用户一致（取决于两端目标授权） |
| **网站 / 镜像** | 浏览与维护授权目标的 DoWeb 站点（巡检 / SiteSpec 发布与自动回滚）与镜像构建/复制/同步 | 同左 |
| **凭据** | 「当前目标可用」查看生效凭据；「我管理的」按 4 步指引自建与管理 **`personal` 个人凭据**及个人凭据组 | 管理 **`platform` 平台凭据**（含 `modelProvider`）、平台凭据组、他人凭据，以及从集群 Secret 就地导入 |

---

### 3.4 监控与态势、场景与扩展、发布部署、平台管理

| 分组 / 页面 | 【普通用户】怎么用 | 【平台管理员】额外怎么用 |
| :--- | :--- | :--- |
| **态势感知** | 查看本人授权范围的四层拓扑（业务→应用→集群/库→机器），切换标准分层 / 3D /「仅看异常链路」并下钻资源监控 | 查看**全网**态势总览与全集群拓扑 |
| **资源监控** | 在「全网资源总览」与「单目标时序与告警」间切换，查看 CPU/内存/磁盘 I/O/网卡/GPU/容器/Pod/应用曲线与 Skill 趋势并触发采集 | 查看全网所有节点聚合；在单目标视图 **新建 / 保存 / 删除持久化阈值告警规则** |
| **Agent 运行监控** | 查看本人授权节点的在线态、版本漂移与本人范围调用统计 | 查看**全网**节点、离线/归档汇总、**全员**调用与 Token 排行、准入队列与「接入 Agent」入口 |
| **插件中心** | 「场景与功能插件」「MCP 工具服务」均为**只读**；在「Skill 能力包」可上传（`.md`/`.zip`）、编辑、启停、删除**本人自定义 Skill** 并试跑 | 预览切换 **5 套内置场景包**、开关 8 个内置插件、**安装/卸载 `.zip` 外部全栈插件**（如 `dodns`/`doemail`）；编辑/重置系统 Skill；增删、探测并同步外部 MCP |
| **领域插件工作台** | 应用挖掘、GPU 算力治理、主机安全治理、外部暴露面及已装外部插件统一 3 页签：**「实时工作台」**看指标与资产表 → **「运维操作」**做 `check/plan/apply` 与终端协同 → **「策略与报告」**导 HTML/PDF 报告 | 在「策略与报告」一键创建系统 Skill **推荐定时计划**；在应用挖掘中确认合并写入 CMDB 机器标签 |
| **发布部署** | 拥有目标授权即可使用 **「发布工作负载」**（结构化 Helm 交付）与 **「升级 Agent」**（独立 K8s Job 预检/升级/回滚）；查看「首次接入 / CI/CD 接入」 | 同左 |
| **平台管理**（`/console/admin`） | **侧栏不可见，禁止访问** | 9 个专属页签：**实例**（离线归档/恢复/退役）、**配置中心**、**用户**（建号/改密/启停/删除，防自锁）、**权限**（配 `cluster/instance` grant）、**令牌**、**敏感词**（全局开关默认关闭须手动开）、**代理路由**、**出站 Webhook**（7 类事件 + HMAC + SSRF 防护 + Secret 轮换）、**Agent管理**（分配台账） |

---

## 4. CLI（`doops`）完整使用指南

CLI 适合习惯终端、编写自动化脚本、CI/CD 流水线，以及配合 IDE AI 助手使用。**CLI 与 Web 控制台共用同一套 Gateway 账号与目标授权**。

### 4.1 必知的 4 个基础约定

1. **文件位置**：
   - 可执行文件：`~/.local/bin/doops`（Windows 另带 `~/.local/bin/doops.exe`）
   - 路由配置：`~/.agent/skills/doops/config.json`（仅存路由，绝不存密码或 Token；可用环境变量 `DOOPS_CONFIG` 临时切到隔离配置文件）
   - 登录态与历史：`~/.agent/skills/doops/auth.json`、`history.jsonl`、`sessions.json`（均与 `config.json` 同目录）
2. **全局参数必须在子命令之前**：
   ```bash
   doops [-verbose] [-session <会话名>] <子命令> [子命令参数...]
   ```
   > 正确：`doops -session ops exec --target prod --cmd 'hostname'`
   > 错误：`doops exec -session ops --target prod --cmd 'hostname'`
3. **`-session <会话名>` 的作用**：
   - 指定任务上下文和目标上的远端工作区 `/root/ws/<会话名>`；
   - 省略时 CLI 会自动生成 `ses_<16位hex>` 并打印到 stderr，后续复用同名即可继续在同一工作区操作；
   - 例外：`pull` 必须传入已有会话名，否则不知道拉哪个工作区；`clean` 必须显式指定 `-session` 或 `--workspace`。
4. **管道脚本加 `--raw`（或 `--quiet`）**：
   - `exec`、`ssh`、`k8s` 均支持 `--raw` / `--quiet`，可彻底关闭彩色横幅与进度心跳，让 stdout 保持字节级纯净（错误和 `-verbose` 走 stderr），方便直接接 `jq` 或 `python`。
5. **随时查内置场景命令**：忘了顺序时直接运行 `doops guide`（或指定主题：`doops guide onboard|diagnose|release|credential|database|upgrade|user|files`），CLI 会按当前安装版本打印精确命令序列。

---

### 4.2 登录、目标路由与状态检查

```bash
# 1. 交互式登录（密码隐藏输入；首次登录自动发现你有权的在线目标写入本地路由）
doops login --gateway https://gateway.example.com --username alice

# 2. CI / 自动化导入已有用户 Token（与上面二选一，不要把密码传给 --token-stdin）
printf '%s' "$DOOPS_GATEWAY_TOKEN" | doops login --gateway https://gateway.example.com --token-stdin

# 3. 查看本机已配置的路由及实时在线状态
doops list                 # 仅看本地 config.json
doops list --status        # 实时查询 Gateway 返回每个路由是否在线

# 4. 同步新上线目标到本机路由；清理长期离线路由先 --dry-run 预览
doops sync
doops sync --prune --dry-run
doops sync --prune

# 5. 检查单个目标实时状态、版本与 AI 准入队列
doops -session check targets --target <t>
doops -session check targets --target <t> --admission
doops -session check info --target <t>                # 查看 CPU/内存/磁盘及 buildctl/skopeo 就绪态
doops -session check capabilities --target <t> --require structuredSSH

# 6. 按标签查询机器台账（多个 --tag 取交集，返回纯 JSON 元数据，不含密码）
doops machines --target <t> --tag 业务=支付 --tag 环境=生产

# 7. 手工预置离线目标路由 / 清理确认已离线的单条本地路由 / 清除本地登录缓存
doops add --name staging --gateway https://gateway.example.com --cluster prod-k8s --instance node-1
doops -session ops remove --target staging
doops logout --gateway https://gateway.example.com    # 只删本机缓存，不撤销服务端 Token
```

---

### 4.3 远程执行、后台任务与安全嵌套 SSH

```bash
# 1. 执行确定性 Shell 命令（注意：起始目录是 Agent 进程目录，进工作区需显式 cd）
doops -session ops exec --target <t> --cmd 'hostname && df -h && free -h'

# 2. 纯输出模式对接 jq
doops -session ops exec --raw --target <t> --cmd 'kubectl get pods -A -o json' | jq '.items | length'

# 3. 长耗时任务走原生后台通道（禁止在普通 exec 里用 nohup / & / setsid 逃逸生命周期）
doops -session build exec --bg --target <t> --cmd 'cd /root/ws/build && bash ./scripts/build.sh'
doops task list --target <t>
doops task status --target <t> --id <audit-id> --follow
doops task stop --target <t> --id <audit-id>

# 4. 安全嵌套 SSH（不要把 ssh 拼进 exec --cmd，用结构化入口避免引号被远端二次解析）
doops -session ops ssh --target <t> --host ops@10.0.0.12 \
  --option=BatchMode=yes -- bash -lc 'hostname && systemctl is-active nginx'
```

---

### 4.4 AI 排障、Kubernetes 与受控 Helm 发布

```bash
# 1. AI 只读诊断排查（文字回复是摘要，关键状态请以 exec/k8s 回读为准）
doops -session diag ask --target <t> \
  --msg '只读检查 namespace apps 下的异常 Pod 与近期事件，禁止变更，给出证据与根因'

# 2. 受控自然语言 Helm 发布（--apply 授权本次变更，--credential 只传受管凭据名）
doops -session rel-01 ask --target <t> --apply --credential my-helm-repo \
  --msg '在 target <t> 的 namespace apps 升级 release api，使用 chart https://charts.example/api-1.2.0.tgz'

# 3. 结构化 Kubernetes 观察与常用变更（支持 --raw 纯输出）
doops -session ops k8s --target <t> get pods -n apps
doops -session ops k8s --target <t> logs deployment/api -n apps --tail 200
doops -session ops k8s --target <t> events -n apps --for deployment/api
doops -session ops k8s --target <t> helm list -A
doops -session ops k8s --target <t> rollout restart deployment/api -n apps
doops -session ops k8s --target <t> scale deployment/api --replicas 3 -n apps
```

---

### 4.5 DoSql 多引擎数据库治理与跨环境对比

支持 PostgreSQL、MySQL（含 MariaDB / TiDB）、Oracle、SQL Server 与 MongoDB。**必须使用 `doops sql` 入口**，Gateway 自动绑定目标上已激活的 `use=database` 凭据（多库用 `--database` 选，同库多账号用 `--credential` 选）。

```bash
# 1. 自然语言发现集群数据库 / 规划变更（只读，不改动数据）
doops -session db sql --target <t> --mode discover
doops -session db sql --target <t> --mode plan --database orders --request '为 orders 表新增索引并评估锁表风险'

# 2. 原样只读查询（不经过模型，直连 Go 引擎）
doops -session db sql --target <t> --mode query --database orders --sql 'SELECT count(*) FROM orders'

# 3. 门禁预检（检查 Policy-as-Code 规则与事务分段）
doops -session db sql --target <t> --mode lint --database orders --file change.sql

# 4. 事务变更：先 --dry-run 演练并验证，核对无误后去掉 --dry-run 正式提交
# （注意：SQL 内不要手写 BEGIN/COMMIT/ROLLBACK，事务由 DoSql 统一管理）
doops -session db sql --target <t> --mode apply --database orders \
  --file change.sql --verify 'SELECT count(*) FROM orders WHERE status IS NULL' --dry-run
doops -session db sql --target <t> --mode apply --database orders \
  --file change.sql --verify 'SELECT count(*) FROM orders WHERE status IS NULL'

# 5. 跨环境（哪怕网络完全隔离）数据库对比与同步 SQL 生成
doops -session db sql --mode diff \
  --from-target prod --from-db orders \
  --to-target staging --to-db orders \
  --out-sql sync.sql --fail-on-drift

# 6. 空隙网络离线快照导出与本地离线对比（零凭据）
doops -session db sql --target prod --mode inspect --database orders --out prod.bundle.json
doops sql --mode diff --from-file prod.bundle.json --to-file staging.bundle.json --out-sql sync.sql

# 7. 跨环境单表行级数据比对（敏感列自动脱敏，默认只生成 UPSERT）
doops -session db sql --mode datadiff \
  --from-target prod --source orders \
  --target staging --database orders \
  --table sys_dict --key-column id --generate-fix

# 8. 项目级迁移治理（本地初始化 .dosql/ 目录 → 打包已提交变更 → 幂等迁移）
doops sql --mode init
doops -session db sql --target dev --mode pack --database orders --desc add_status --all-sessions
doops -session db sql --target prod --mode status --database orders
doops -session db sql --target prod --mode migrate --database orders --release-tag v1.0.0
```

---

### 4.6 DoWeb 站点、文件同步、镜像与凭据

```bash
# 1. DoWeb 站点巡检 / 发布计划 / 受控发布
doops -session web web --target <t> --mode check --request '只读检查站点 example.com 的 Nginx 配置与 TLS 证书'
doops -session web web --target <t> --mode plan --request '规划 example.com 静态资源更新与回滚方案'

# 2. 代码与目录同步（小文本用 read/write 相对路径；大文件与目录用 push/pull）
doops -session work push --target <t> --src .                                  # 上传当前目录到 /root/ws/work
doops -session work pull --storage gateway --target <t> --dest ./remote-out    # 拉回远端最新生成的产物
doops -session work read --target <t> --path notes/status.txt                  # 读小文本（相对路径）
doops -session work write --target <t> --path notes/status.txt --content 'ok'  # 写小文本（相对路径）
doops -session work clean --target <t> --workspace work                        # 清理指定远端工作区

# 3. 通用 OCI 镜像构建、复制与同步（私有仓库认证自动走受管凭据）
doops -session img image build --target <t> --context /root/ws/img --output image --image registry.example.com/app:v1 --push
doops -session img registry sync --target <t> --source-registry src.example.com --target-registry dst.example.com --tag v1 --image app

# 4. 凭据查看、一键配置（payload 只走 stdin 或从目标 Secret 就地导入）与开发预检
doops credential list --target <t>                 # 查看目标可用凭据
doops credential list --target <t> --view managed  # 查看本人管理的凭据
doops -session setup credential configure --target <t> --name orders-db --type opaque \
  --scope personal --namespace apps --use database --from-secret orders-secret --keys connection_uri
doops -session dev credential preflight --manifest .agent/doops-credentials.yaml

# 5. K8s Agent 独立控制器升级与回滚（须使用经核验的不可变 digest）
doops -session upg upgrade --target <t> --image registry.example.com/doops-agent@sha256:<digest> --dry-run
doops -session upg upgrade --target <t> --image registry.example.com/doops-agent@sha256:<digest>
doops -session upg upgrade --target <t> --rollback
```

---

### 4.7 平台管理员专属 CLI 命令

以下命令要求当前 Gateway 登录账号拥有 `admin` 权限（**严禁把密码放命令行参数**，只用 `--password-stdin` 或 `--generate-password`）：

```bash
# 1. 创建普通用户、精确授予目标权限并签发初始 API Key
printf '%s' '<NEW_PASSWORD>' | doops admin user create \
  --target <gw-target> --user alice --password-stdin \
  --grant-target <allowed-target> --name initial-key --expires 720h

# 2. 用户维护：列表 / 重置密码 / 停用与恢复 / 删除
doops admin user list --target <gw-target>
printf '%s' '<NEW_PASSWORD>' | doops admin user password --target <gw-target> --user-id <uid> --password-stdin
doops admin user disable --target <gw-target> --user-id <uid> --disabled=true
doops admin user delete --target <gw-target> --user alice

# 3. 目标授权维护（grant 不支持原地修改，换范围请先 add 再 delete）
doops admin grant list --target <gw-target> --user-id <uid>
doops admin grant add --target <gw-target> --scope-target <allowed-target> --user-id <uid>
doops admin grant delete --target <gw-target> --id <grant-id>

# 4. 令牌签发、查询与撤销
doops admin token create --target <gw-target> --user alice --name ci-deploy --expires 720h
doops admin token list --target <gw-target>
doops admin token revoke --target <gw-target> --id <token-id>

# 5. 离线实例台账与网站代理路由管理
doops admin instance list --target <gw-target> --include-history
doops admin proxy list --target <gw-target>
```

---

## 5. 常见问题排错（FAQ）

| 现象 / 报错 | 原因与解决办法 |
| :--- | :--- |
| **登录成功但看不到任何节点** | ① **普通用户**：管理员尚未在「平台管理 → 权限」授予目标；② Agent 未连上 Gateway。CLI 中用 `doops list --status` 看真实在线态（`doops list` 只读本地文件）。 |
| **终端能用，但「AI 助手」/ `ask` 报“模型未配置”** | 目标未绑定已激活的 `modelProvider` 凭据。由**管理员**按 [3.1 节第三步](#第三步解锁ai-助手与终端-ai需管理员配置模型凭据) 完成 4 步配置并点击激活。 |
| **数据库报错 `dosql_database_binding_missing` / `credential_version_not_found`** | 目标缺少已激活的 `use=database` 凭据。用控制台「凭据」配置激活，或用 `doops credential configure ... --from-secret` 从集群 Secret 就地导入；多库加 `--database <库名>`，同库多账号加 `--credential <凭据名>`。 |
| **左侧菜单找不到「Kubernetes」或「发布工作负载」** | ① 选中目标无可用 K8s API 时自动隐藏；② 管理员在「插件中心」切换了精简场景包（如「主机与安全合规运维」），需由管理员在插件中心重新开启。 |
| **普通用户打不开「平台管理」或改不了定时任务 / 场景包** | 属于平台管理员专属治理范围。普通用户仍可在授权目标上使用终端、AI 助手、即时巡检、本人后台任务、个人凭据和本人自定义 Skill。 |
| **文件上传失败，或 `read`/`write` 提示路径不安全** | Web「部署包」单文件上限 **64 MiB**、在线文本编辑上限 **1 MiB**，大文件改用 CLI `doops push`；CLI `read`/`write` 必须传相对路径（如 `notes/a.txt`），不要写 `/root/ws/<session>/...` 或 `..`。 |
| **遇到 `outcome_unknown`（远端终态未确认）能直接重试吗？** | **只读操作可以重试；变更操作（发布、写库、升级）禁止直接重试！** 先用终端/K8s/审计记录核对目标实际状态，确认未生效后再决定是否重跑。 |
| **`doops pull` 拉不到远端脚本刚生成的新文件** | 默认 `pull` 拉取的是 COS 历史上传快照；拉取远端工作区当前文件请显式加 `--storage gateway`：`doops -session <s> pull --storage gateway --target <t> --dest ./out`。 |
| **普通用户如何改密码？`doops logout` 会撤销令牌吗？** | 登录控制台点右上角 **用户名 → 账号设置 → 修改密码**（至少 12 位，须含大小写字母、数字和符号；改密后全部旧令牌自动作废）。`doops logout` 只删本机缓存，彻底作废需由管理员执行 `admin token revoke`。 |

---

## 6. 进阶权威文档导航

本手册聚焦「怎么用」。需要查阅底层协议、全量参数、环境变量或自托管运维 SOP 时，请直接查阅对应权威文档：

| 主题 | 权威文档 |
| :--- | :--- |
| **客户端安装（含 Windows）与多形态 Agent 接入** | [客户端与集群接入指南](CLUSTER_INSTALL_GUIDE.md) |
| **CLI 全量参数、MongoDB 操作与元信息改法** | [CLI 日常使用指南](DOOPS_USAGE_GUIDE.md) |
| **Web 控制台详细行为与工程契约** | [Web 控制台使用与行为说明](DOOPS_WEBUI.md) |
| **受管凭据生命周期、轮换与开发预检清单** | [受管凭据资源全生命周期](CREDENTIAL_RESOURCES.md) |
| **自然语言业务发布与 Helm 契约** | [自然语言业务发布与 Helm 契约](NATURAL_LANGUAGE_DEPLOYMENT.md) |
| **DoSql 五引擎数据治理规范** | [DoSql 统一 Go 数据治理引擎规范](design/DOSQL_ENGINE_SPEC.md) |
| **插件架构、场景包与全量 Skill 矩阵** | [插件架构规范](design/PLUGIN_ARCHITECTURE_SPEC.md) · [Skill 产品设计矩阵](design/SKILL_PRODUCT_DESIGN_MATRIX.md) |
| **Skill-First 巡检与自定义 Skill 编写** | [Skill-First 智能巡检规范](design/SKILL_FIRST_INSPECTION_SPEC.md) · [业务 Skill 编写与集成](SKILL_INTEGRATION_GUIDE.md) |
| **配置文件、环境变量与运行时超时表** | [配置文件与环境变量参考](CONFIGURATION.md) · [运行时超时与限额](RUNTIME_LIMITS.md) |
| **Gateway 隧道、API 对接与 Webhook** | [Gateway 隧道与生命周期](DOOPS_GATEWAY_TUNNEL.md) · [API 对接指南](DOOPS_API_GUIDE.md) · [出站 Webhook 通知](design/DOOPS_WEBHOOKS.md) |
| **自托管构建、发布、回滚与 MySQL 运维** | [构建与部署 SOP](BUILD_DEPLOY_SOP.md) · [Gateway MySQL 运维手册](GATEWAY_MYSQL_OPERATIONS.md) |
