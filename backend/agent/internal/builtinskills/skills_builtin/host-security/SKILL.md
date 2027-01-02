---
name: 主机网络安全与合规治理 Skill
description: 只读巡检挖矿进程、反弹 Shell 与隐匿进程、持久化后门与特权账号、违规代理/高危外联、SSH 暴力破解与加固基线及待更新补丁，支持 POSIX sh 降级与基线指纹采集
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 主机网络安全与合规治理 Skill

## 目的与边界
- 查什么：面向无 Agent 受管 SSH 批量巡检的综合主机网络安全包，覆盖 **8 大维度**：
  1. `sec.mining`：挖矿木马（进程名、矿池参数、base64 ELF、CPU 高算力低内存、RandomX 大页、GPU 矿工、残留文件）；
  2. `sec.process`：异常与隐匿进程（反弹 Shell、`(deleted)` 内存驻留可执行文件、伪装内核线程名、`/tmp` & `/dev/shm` 直接执行）；
  3. `sec.persistence`：持久化后门与特权账号（非 `root` 的 `UID=0` 账号、`/etc/ld.so.preload` 劫持、`cron`/`rc.local` 含 `curl|sh` 或 `base64 -d` 执行链、`authorized_keys` 异常 `command=`）；
  4. `sec.proxy`：违规代理/内网穿透（`clash`/`v2ray`/`frpc`/`nps`/`chisel`/`gost`/`cloudflared` 等活跃进程、残留配置与 systemd 单元元数据）及矿池/C2 端口异常 `ESTABLISHED` 外联（排除纯回环本地 IPC）；
  5. `sec.ssh`：SSH 加固基线（`PermitEmptyPasswords`、`PermitRootLogin`、`PasswordAuthentication`）；
  6. `sec.auth`：SSH 暴力破解审计（有界读取 `auth.log`/`secure` 尾部 4000 行，仅统计近 24h，输出 Top 攻击源 IP，并单独告警回环地址高频失败疑似反向隧道掩盖）；
  7. `sec.permissions`：文件与容器安全基线（`/opt` 全局可写目录/文件、隧道配置全局可读元数据、`docker.sock` 可写挂载及敏感管理/数据库端口绑定 `0.0.0.0`/`::`）；
  8. `sec.updates`：核心运行时/容器/数据库组件版本基线与本地包管理器待更新安全补丁数。
- 与专项包的分工：本包已统一合并并取代旧分叉 `inspect-crypto-mining`、`inspect-proxy-evasion` 与 `inspect-package-vuln`，一站式覆盖异常进程、代理/穿透外联、核心软件包版本基线与待更新补丁。
- 不做什么：严格只读、零落盘；不终止进程、不修改配置、不输出完整命令行中的凭据/环境变量。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，优先使用 `python3`，缺失 `python3` 时自动降级至 **POSIX `sh` 模式**执行核心安全检查（挖矿、反弹 Shell、`ld.so.preload`、`UID=0`、SSH 基线）。
- 平台资产自动注入：`catalog_schemas: [allowlist_processes, allowlist_ports]`（环境变量 `DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS(_JSON)` 与 `DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS(_JSON)`；兼容历史 `DOOPS_INPUT_ALLOWLIST_PROCESSES` / `DOOPS_INPUT_ALLOWLIST_PORTS` 环境变量）。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_PROFILE` | `quick` \| `standard` | `standard` | `quick` 跳过补丁与日志审计，适合 2–3 秒高频应急摸排 |
| `DOOPS_INPUT_CHECK_PROXY` | 布尔 | `true` | 关闭后 `sec.proxy` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_CHECK_UPDATES` | 布尔 | `true` | 关闭后 `sec.updates` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_SENSITIVITY` | `standard` \| `strict` | `standard` | `strict` 将 `/tmp`、`/dev/shm` 直接执行升为 `critical`，并告警 SSH `PasswordAuthentication yes` |
| `DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS(_JSON)` | 目录 Schema (`allowlist_processes`) | 空 | 管理员维护的合法业务进程短名白名单，用于降噪（兼容 `DOOPS_INPUT_ALLOWLIST_PROCESSES`） |
| `DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS(_JSON)` | 目录 Schema (`allowlist_ports`) | 空 | 管理员维护的合法端口白名单，排除已知合法业务端口（兼容 `DOOPS_INPUT_ALLOWLIST_PORTS`） |

## 检查项
- `sec.mining`：挖矿木马进程、矿池参数、base64 ELF、高算力低内存异常进程、RandomX 大页、GPU 矿工与残留文件。
- `sec.process`：反弹 Shell（`/dev/tcp`、`bash -i`、`nc -e`、`socat`）、`(deleted)` 内存驻留进程、伪装内核线程与 `/tmp`、`/dev/shm` 直接执行。
- `sec.persistence`：非 `root` 的 `UID=0` 特权账号、`/etc/ld.so.preload` 劫持、恶意 `cron`/`rc.local` 持久化与异常 `authorized_keys`。
- `sec.proxy`：违规代理/内网穿透进程、残留隧道配置/systemd 单元元数据与矿池/C2 端口异常 `ESTABLISHED` 外联（排除纯回环 IPC）。
- `sec.ssh`：SSH 加固配置基线（`PermitEmptyPasswords`、`PermitRootLogin`、`PasswordAuthentication`）。
- `sec.auth`：近 24h SSH 暴力破解日志尾部审计、Top 攻击源 IP 统计及回环地址隧道掩盖检测。
- `sec.permissions`：`/opt` 全局可写、隧道配置全局可读元数据、`docker.sock` 可写挂载及敏感端口暴露检测。
- `sec.updates`：核心运行时/容器组件版本盘点与包管理器待更新安全补丁统计。
- `sec.runtime`：运行环境降级提示（目标主机缺失 `python3` 时以 POSIX `sh` 模式降级执行）。

## 指标
- `sec_risk_total`：综合安全风险项合计（项）。
- `sec_confirmed_risks`：已确认高危风险数（项）。
- `sec_process_anomalies`：异常与隐匿进程命中数（个）。
- `sec_persistence_hits`：持久化后门与特权账号命中数（项）。
- `sec_mining_suspects`：疑似挖矿进程与矿池外联线索数（个）。
- `sec_proxy_suspects`：违规代理/隧道与高危外联命中数（个）。
- `sec_ssh_bruteforce`：近 24h SSH 暴力破解失败次数（次）。
- `sec_perm_issues`：文件权限与容器暴露/逃逸风险项（项）。
- `sec_pending_updates`：待更新安全补丁包数（个）。

## 失败与降级
- 遵守「脚本只抓事实与上下文 → 代码做确定性硬底线分桶 → 理解全交 AI」三层契约：
  - 仅已确认活跃入侵线索（挖矿进程、反弹 Shell、`(deleted)` 内存马、`/etc/ld.so.preload` 劫持、恶意 `cron`、矿池/C2 外联、`PermitEmptyPasswords=yes`、高频/回环 SSH 暴破）由代码直接标 `critical`（`signal_class=incident`）；
  - 非 root `UID=0` 账号与容器挂载 `docker.sock` 携带关联进程、目录与容器镜像名作为 `signal_class=candidate` 交由 Stage 2 AI 结合上下文理解裁决（区分厂商运维组件/自愈容器与真实入侵）；
  - 待更新软件包、`/opt` 全局可写权限、纯内网容器端口映射与 `PermitRootLogin=yes` 归入 `signal_class=baseline`（不标红、不上首页）；
  - 缺失 `python3` 降级 POSIX `sh` 模式时仍输出带关联进程上下文的结构化 `findings[]`，并将运行环境降级记入 `coverage_gaps[]`（`signal_class=coverage_gap`），不再把降级本身标为告警。
- 当 `ps`、`/var/log/auth.log`、`/var/log/secure` 或包管理器不可读时，仅对该维度输出只读降级提示，不静默按 0 误报通过，也不阻断其余维度检查。

## 页面呈现
- 概览卡片与 KPI 网格展示 `sec_risk_total`、`sec_confirmed_risks`、`sec_process_anomalies`、`sec_persistence_hits`、`sec_mining_suspects`、`sec_proxy_suspects`、`sec_ssh_bruteforce`、`sec_pending_updates`。
- 趋势曲线追踪 `sec_risk_total`、`sec_confirmed_risks`、`sec_process_anomalies`、`sec_persistence_hits` 的变化；明细页按 `checks[]` 与 `findings[]` 展示证据与只读处置建议。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`applied_inputs`、`package_manager`、`reboot_required`、`metrics[]`、`checks[]`、`charts[]`、`findings[]`（每项含 `confidence`: `confirmed` | `suspicious` | `baseline`）、`packages[]`（核心组件版本基线）、`suspect_processes[]`（命中的挖矿/异常/代理进程明细）、`baseline`（`listening_ports`、`uid0_accounts`、`authorized_keys_sha256`、`cron_digest` 轻量基线指纹）。

## AI 分析规则
只引用 `findings[]` 与 `checks[]` 中的进程短名、PID、脱敏路径与攻击源 IP；优先处置 `confidence=confirmed` 的严重风险；处置建议只给只读溯源与人工确认步骤，禁止直接终止进程或修改配置。
