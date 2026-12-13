---
name: 主机网络安全与合规治理 Skill
description: 只读巡检挖矿进程、反弹 Shell 与隐匿进程、持久化后门与特权账号、违规代理/高危外联、SSH 暴力破解与加固基线及待更新补丁，支持 POSIX sh 降级与基线指纹采集
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 主机网络安全与合规治理 Skill

## 目的与边界
- 查什么：面向无 Agent 受管 SSH 批量巡检的综合主机网络安全包，覆盖 **7 大维度**：
  1. `sec.mining`：挖矿木马（进程名、矿池参数、base64 ELF、CPU 高算力低内存、RandomX 大页、GPU 矿工、残留文件）；
  2. `sec.process`：异常与隐匿进程（反弹 Shell、`(deleted)` 内存驻留可执行文件、伪装内核线程名、`/tmp` & `/dev/shm` 直接执行）；
  3. `sec.persistence`：持久化后门与特权账号（非 `root` 的 `UID=0` 账号、`/etc/ld.so.preload` 劫持、`cron`/`rc.local` 含 `curl|sh` 或 `base64 -d` 执行链、`authorized_keys` 异常 `command=`）；
  4. `sec.proxy`：违规代理/内网穿透（`clash`/`v2ray`/`frpc`/`nps`/`chisel`/`gost`/`cloudflared` 等）与矿池/C2 端口异常 `ESTABLISHED` 外联；
  5. `sec.ssh`：SSH 加固基线（`PermitEmptyPasswords`、`PermitRootLogin`、`PasswordAuthentication`）；
  6. `sec.auth`：SSH 暴力破解审计（有界读取 `auth.log`/`secure` 尾部 4000 行，输出 Top 攻击源 IP）；
  7. `sec.updates`：本地包管理器待更新安全补丁数。
- 与专项包的分工：本包已合并并取代旧分叉 `inspect-crypto-mining`；只想单独深查代理可用 `inspect-proxy-evasion`，只想盘点补丁可用 `inspect-package-vuln`。
- 不做什么：严格只读、零落盘；不终止进程、不修改配置、不输出完整命令行中的凭据/环境变量。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，优先使用 `python3`，缺失 `python3` 时自动降级至 **POSIX `sh` 模式**执行核心安全检查（挖矿、反弹 Shell、`ld.so.preload`、`UID=0`、SSH 基线）。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_PROFILE` | `quick` \| `standard` | `standard` | `quick` 跳过补丁与日志审计，适合 2–3 秒高频应急摸排 |
| `DOOPS_INPUT_CHECK_PROXY` | 布尔 | `true` | 关闭后 `sec.proxy` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_CHECK_UPDATES` | 布尔 | `true` | 关闭后 `sec.updates` 值为「已跳过」，状态 `pass` |
| `DOOPS_INPUT_SENSITIVITY` | `standard` \| `strict` | `standard` | `strict` 将 `/tmp`、`/dev/shm` 直接执行升为 `critical`，并告警 SSH `PasswordAuthentication yes` |
| `DOOPS_INPUT_ALLOWLIST_PROCESSES` | 字符串 | `""` | 逗号分隔的合法业务进程短名白名单，用于降噪 |
| `DOOPS_INPUT_ALLOWLIST_PORTS` | 字符串 | `""` | 逗号分隔的允许端口白名单，排除已知合法业务端口 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`applied_inputs`、`metrics[]`、`checks[]`、`charts[]`、`findings[]`（每项含 `confidence`: `confirmed` | `suspicious` | `baseline`）、`baseline`（`listening_ports`、`uid0_accounts`、`authorized_keys_sha256`、`cron_digest` 轻量基线指纹）。

## AI 分析规则
只引用 `findings[]` 与 `checks[]` 中的进程短名、PID、脱敏路径与攻击源 IP；优先处置 `confidence=confirmed` 的严重风险；处置建议只给只读溯源与人工确认步骤，禁止直接终止进程或修改配置。
