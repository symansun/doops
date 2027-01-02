---
name: 应用服务与 Web 安全巡检 Skill
description: 检查本机监听服务端口、Nginx 配置基线及可选 HTTP/HTTPS 端点可用性与安全头
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 应用服务与 Web 安全巡检 Skill

## 目的与边界
- 查什么：本机 TCP 监听端口、Nginx 配置语法、资产目录已登记站点的 HTTP/HTTPS 可用性 / 延迟 / TLS 证书剩余天数 / 服务端时钟偏差、本机 Nginx `stub_status`，以及向下兼容的可选轻量安全头检查（完整 SpringBoot Actuator 分级暴露面、中间件控制台与 DNS/TLS 安全审计由 DoSecurity 子模块内置技能 `dosecurity-surface` 承接）。
- 不做什么：严格只读；探测请求不带凭据与查询串；不跟随 `stub_status` 重定向、不走代理；命中敏感路径绝不回显响应正文。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`。
- 环境变量 `DOOPS_INSPECT_URLS`：逗号分隔的站点 URL，由 Gateway 从资源目录已登记的 `website` 自动注入（不设上限、不含凭据与查询串）。为空时不探测任何站点，并输出 `app.scope` 说明。
- 可选输入 `DOOPS_INPUT_CHECK_SECURITY_SURFACE`（默认 `false`）与 `DOOPS_INPUT_REQUEST_DELAY_MS`（默认 `300` ms）：开启后执行低速安全头与敏感路径暴露基线检查。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `app.python3` | 采集依赖 | 不出现 | — | — | 缺少 `python3` 时记 `info`（`signal_class=coverage_gap`）并写入 `coverage_gaps[]`，`metrics[]` 为空 |
| `app.listeners` | 本机 TCP 监听服务 | 用 `ss` / `netstat` / `/proc/net/tcp` 成功枚举 | 三者都不可用 | — | `warning`，值「不可得」 |
| `app.nginx_config` | Nginx 配置语法 | `nginx -t` 退出 0 | — | `nginx -t` 非 0（`signal_class=incident`） | 未安装 Nginx 时不出现 |
| `app.scope` | HTTP 探活范围 | 已登记站点时不出现 | — | — | `DOOPS_INSPECT_URLS` 为空时记 `info`（`signal_class=coverage_gap`），值「0 个站点（未探活）」，写入 `coverage_gaps[]` 且不拉高整体状态 |
| `app.http.<站点>` | HTTP 探活 `<URL>` | 状态码 < 400 且证书剩余 ≥ 14 天 | 证书剩余 < 14 天（`signal_class=warning`） | 请求失败或状态码 ≥ 500 或证书过期（`signal_class=incident`） | 4xx 记 `info`（`signal_class=candidate`）交 AI 结合业务核验；`<站点>` 由 URL host（及非根 path）派生，不得使用序号 |
| `app.clock_sync` | 应用 / HTTP 服务端时钟偏差 | 最大偏差 < 30 s | ≥ 30 s | ≥ 60 s | 没有任何端点返回 `Date` 头时不出现 |
| `app.security_surface` | 站点安全头与敏感路径暴露 | 无缺头且无敏感路径暴露 | — | 命中 `.env`/`.git` 等敏感路径暴露（`signal_class=incident`） | 仅缺安全响应头记 `info`（`signal_class=baseline`）；仅在 `CHECK_SECURITY_SURFACE=true` 且有站点时出现 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `tcp_listen_ports` | 个 | 本机 TCP 监听端口数（仅 `app.listeners` 通过时输出） | KPI、趋势 |
| `endpoints_total` | 个 | 本次探测的站点数（仅有站点时输出） | KPI |
| `endpoints_unhealthy` | 个 | 状态不是 `pass` 的站点数 | KPI（≥ 1 告警、≥ 3 严重）、趋势 |
| `http_latency_max_ms` | ms | 成功响应站点的最高延迟 | KPI（≥ 1000 告警、≥ 5000 严重）、趋势 |
| `cert_min_days_left` | 天 | 所有 HTTPS 站点中证书最短剩余天数 | KPI、趋势 |
| `app_clock_skew_max_sec` | s | HTTP `Date` 头相对本机 UTC 的最大偏差 | KPI（≥ 30 告警、≥ 60 严重） |
| `surface_exposed_paths` / `surface_missing_headers` | 处 / 项 | 开启安全扫描时输出的敏感路径命中与缺头数 | 完整报告 |

另以 `series[]`（`asset_type=app`，`origin=app_probe`）输出每个站点的 `response_time_ms` 与 `error_rate`，以及本机 Nginx 的 `active_connections` 与 `requests`（`asset_id=nginx`，仅 `stub_status` 可读时输出）；这些曲线在「机器资源」页查看。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`series[]`、`checks[]`、`listeners[]`（`state`、`local_address`）、`endpoints[]`（`url`、`status_code`、`latency_ms`、`cert_days_left`、`clock_skew_sec`、`security_headers`、`status`、`signal_class`、`error`）、`findings[]`、`coverage_gaps[]`。URL 中的认证信息必须已脱敏。

## 失败与降级
- 缺 `python3`：输出 `app.python3`（`status=info`、`signal_class=coverage_gap`）并写入 `coverage_gaps[]`，整体 `status=pass`。
- 单个站点失败不影响其他站点：硬故障记 `critical`（`incident`），HTTP 4xx 记 `info`（`candidate`）交 AI 结合业务入口核验，错误文本已脱敏。
- 没有站点：输出 `app.scope`（`info/coverage_gap`，值「0 个站点（未探活）」），不输出 `endpoints_*` 指标；整体状态不因此变黄。

## 页面呈现
- 「Web 运行态势」KPI：`tcp_listen_ports`、`endpoints_total`、`endpoints_unhealthy`、`http_latency_max_ms`、`cert_min_days_left`、`app_clock_skew_max_sec`。
- 「网站目录 HTTP/TLS 探活明细」：`endpoints[]`（URL、状态码、延迟、证书剩余天数、状态）。
- 「监听、Nginx 与站点检查明细」：全部 `checks[]`。
- 「站点与端口趋势」：`endpoints_unhealthy`、`http_latency_max_ms`、`cert_min_days_left`、`tcp_listen_ports`。
- 「完整 Web 巡检报告」。

## AI 分析规则
只依据本次 `endpoints[]` 与 `checks[]` 下结论；证书临期按剩余天数从小到大排序；不猜测站点内部原因，不执行变更。
