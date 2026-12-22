---
name: Agent 操作行为监控与异常审计
description: 定时或按需关联 Gateway 身份审计与 Agent 本地 Shell/终端/AI 执行日志，精准识别每个用户在指定 Agent 上操作了什么资源、过滤轮询噪音，并检出破坏性、越权、外传与旁路等非法操作
entrypoint: scripts/inspect.sh
---

# Agent 操作行为监控与异常审计

## 目的与边界
- **查什么**：在选定目标 Agent 上，按配置时间窗（默认 30 分钟）关联分析四类只读证据：
  1. Gateway 注入的本目标脱敏审计上下文（`DOOPS_CATALOG_TARGET_AUDIT_SESSIONS`），提供权威的用户账号（`username`，绝不以原始 `usr_xxx` 替代）、访问渠道、来源 IP 与平台侧操作记录；
  2. Agent 本地命令与交互终端审计日志（`/root/.doops/audit/*.log`），还原实际执行的 Shell、SSH、SFTP 与交互式终端命令及退出码；
  3. Agent 本地 AI 会话与工具执行轨迹（`/root/ws/<session>/.agent/sessions/*/messages.json`），还原 AI 助手会话意图、调用的工具与变更的资源；
  4. 可选的宿主机旁路认证/提权日志（`/var/log/auth.log` 或 `/var/log/secure`），发现绕过 DoOps 控制台的直接登录或提权行为。
- **不做什么**：严格只读，不修改目标系统配置、不终止进程、不读取或输出任何凭据原文（所有命令与摘要在输出前均强制脱敏）。
- **零垃圾数据**：自动过滤系统内部巡检、元数据探针、终端读轮询、Skill/MCP 同步与无害基础查看命令；当周期内无实质人工操作且无风险时输出 `has_meaningful_activity: false`，支持定时通知空闲静默。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，优先使用 Python 3 标准库，无 `python3` 时自动降级为 POSIX `sh` 基础审计并标明盲区。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_EXCLUDE_ADMINS` | 布尔 | `true` | 默认仅监控非管理员账号，排除平台管理员的日常运维操作 |
| `DOOPS_INPUT_WINDOW_MINUTES` | 整数 | `30` | 回溯分析时间窗（分钟，范围 5–1440），与 30 分钟定时计划对齐 |
| `DOOPS_INPUT_SENSITIVITY` | `standard` \| `strict` | `standard` | `strict` 模式提升敏感文件读取与非白名单变更的告警级别 |
| `DOOPS_INPUT_CHECK_HOST_SHADOW` | 布尔 | `true` | 检查宿主机 `auth.log`/`secure` 中的旁路登录与 `sudo` 提权 |
| `DOOPS_INPUT_INCLUDE_AI_SESSIONS` | 布尔 | `true` | 分析 AI Agent 会话历史与工具变更轨迹 |
| `DOOPS_INPUT_INCLUDE_BENIGN_READS` | 布尔 | `false` | 是否展开常规只读查询明细（默认折叠为计数避免刷屏） |

## 检查项
- `activity.illegal`：破坏性删库/删系统目录、清空审计日志、凭据窃取/外传、反弹 Shell、持久化后门与自定义禁止规则命中（命中即 `critical`）。
- `activity.risk`：提权（`sudo`）、生产服务重启/停止、K8s 变更/删除、越权/敏感拦截或变更命令失败（命中为 `warning`）。
- `activity.shadow`：本地审计存在未映射到 DoOps 用户的会话，或宿主机日志存在绕过平台的新增登录/提权痕迹（命中为 `warning`/`critical`）。
- `activity.user_ops`：按「用户 × Agent × 操作资源」汇总周期内人工有效操作（无有效操作时为通过且标记空闲静默）。
- `activity.coverage`：数据源可读性与降级提示（审计上下文、本地日志、AI 会话目录或宿主机日志缺失时诚实说明盲区）。

## 指标
- `activity_total`：有效人工操作数（次）
- `active_users_total`：活跃操作用户数（人）
- `risk_operations_total`：高危与敏感操作数（次）
- `illegal_suspects_total`：疑似非法操作命中数（次）
- `shadow_events_total`：旁路/未映射操作数（次）
- `ai_sessions_total`：活跃 AI 会话操作数（次）
- `shell_commands_total`：有效 Shell/终端/SSH 操作数（次）
- `filtered_noise_total`：已过滤系统噪音与常规只读查询数（次）

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`window_minutes`、`has_meaningful_activity`、`metrics[]`、`checks[]`、`findings[]`、`activities[]`、`user_summaries[]`、`coverage_gaps[]`。

## AI 分析规则
必须清晰体现「**谁（真实用户名）**」「**在哪个 Agent（cluster/instance）**」「**操作了什么资源**」「**做了什么改动及结果**」以及「**是否存在非法/越权操作**」；严禁使用原始 `usr_xxx` ID 代替用户名，严禁编造未出现的命令或输出凭据明文。
