---
name: DoSecurity 关注漏洞与暴露面扫描 Skill
description: 模块化规则包（Spring/Java、中间件控制台、源码与配置泄露、Web/CORS/Cookie/TLS/DNS、高危端口与可选白名单 Nuclei）+ 管理员自定义关注清单的低速只读安全扫描，抗 SPA 误报且零敏感正文回显
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# DoSecurity 关注漏洞与暴露面扫描 Skill

## 目的与边界
- 所属子模块：**DoSecurity（`doops.security`）** 的「关注漏洞与暴露面（`surface`）」核心扫描能力，与 `host-security`（主机运行态）、`docodesec`（代码安全）以及防火墙/NBM/反代/数据安全插件协同构成四大安全支柱。
- 查什么（6 套可独立开关的内置规则包 + 管理员自定义关注清单）：
  1. **Spring/Java 生态规则包（`CHECK_ACTUATOR`）**：覆盖 SpringBoot Actuator 1.x/2.x/3.x 及子路径前缀（`/actuator` `_links` 被动识别 `shutdown`/`restart`/`refresh`、仅 `HEAD` 验证 `heapdump`、分级输出 critical/high/medium/low）、Spring Cloud Gateway/Eureka/Jolokia。
  2. **中间件与运维控制台规则包（`CHECK_MIDDLEWARE`）**：Druid、Nacos、Grafana、Prometheus、Elasticsearch、Harbor、Jenkins、MinIO、XXL-JOB、Portainer、phpMyAdmin 等高危管理台暴露面。
  3. **源码、配置与备份泄露规则包（`CHECK_SENSITIVE_PATHS`）**：`/.git/config`、`/.git/HEAD`、`/.svn/entries`、`/.env`、Swagger/Knife4j/OpenAPI、`/server-status`、`/phpinfo.php` 以及仅 `HEAD` 验证的备份归档（`/backup.zip`、`/backup.sql`、`/db.sql`、`/www.zip`）。
  4. **Web 安全响应头、CORS 与 Cookie 基线（`CHECK_SECURITY_HEADERS`）**：6 项 OWASP 安全头、服务端版本横幅、过宽 `CORS (* + Credentials)` 以及 HTTPS 会话 Cookie 的 `HttpOnly`/`Secure` 属性。
  5. **TLS 协议与 DNS 卫生基线（`CHECK_DNS_TLS`）**：弱 TLSv1/TLSv1.1、证书过期/临期、证书链校验以及可用环境下的 DNS DMARC 治理检查。
  6. **高危监听端口规则包（`CHECK_PORT_EXPOSURE`）**：核查监听在 `0.0.0.0`/`::` 上的常见数据库、中间件、Docker (`2375`)、Kubelet (`10250`) 端口。
  7. **管理员自定义关注清单（`CHECK_FOCUS_WATCHLIST`）**：自动读取通过 `catalog_schemas`（零 DDL）登记的「关注 Web 漏洞规则（`DOOPS_PLUGIN_SURFACE_FOCUS_RULES_JSON`）」与「关注高危端口清单（`DOOPS_PLUGIN_SURFACE_FOCUS_PORTS_JSON`）」，随时响应新通报与专项排查需求。
  8. **可选白名单 Nuclei 增强（`ENABLE_NUCLEI_ALLOWLIST`）**：仅在显式开启且本机存在 `nuclei` 时低速只读执行 `exposure,misconfig,panel` 标签模板（强制排除 `dos,fuzz,brute,intrusive`）。
- 不做什么：严格低速、只读、非破坏；绝不发送 POST/PUT/DELETE、绝不下载 `heapdump` 或备份归档正文、绝不执行爆破/漏洞利用/嗅探劫持；命中敏感路径**绝不回显响应正文**；URL 中的凭据信息强制脱敏。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`（零第三方依赖 Python 3.6+ 实现；缺失 `python3` 时走 POSIX `sh` 降级分支返回 `status=pass` 与 `info/coverage_gap` 检查项并在 `coverage_gaps[]` 诚实声明）。
- 平台资产自动注入：`catalog_inputs: [website_urls, website_domains]` 与 `catalog_schemas: [focus_rules, focus_ports]`。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_CHECK_ACTUATOR` | 布尔 | `true` | Spring/Java 规则包（Actuator 分级、Gateway、Eureka、Jolokia） |
| `DOOPS_INPUT_CHECK_MIDDLEWARE` | 布尔 | `true` | 中间件与运维管理台暴露规则包 |
| `DOOPS_INPUT_CHECK_SENSITIVE_PATHS` | 布尔 | `true` | 源码、配置、API 文档与备份文件泄露规则包 |
| `DOOPS_INPUT_CHECK_SECURITY_HEADERS` | 布尔 | `true` | OWASP 安全响应头、CORS 与会话 Cookie 检查 |
| `DOOPS_INPUT_CHECK_DNS_TLS` | 布尔 | `true` | TLS 协议/证书与 DNS 卫生检查 |
| `DOOPS_INPUT_CHECK_PORT_EXPOSURE` | 布尔 | `false` | 本机全网监听高危端口检查 |
| `DOOPS_INPUT_CHECK_FOCUS_WATCHLIST` | 布尔 | `true` | 执行管理员登记的自定义关注漏洞规则与关注端口清单 |
| `DOOPS_INPUT_ENABLE_NUCLEI_ALLOWLIST` | 布尔 | `false` | 可选：本机存在 nuclei 时低速执行白名单只读模板 |
| `DOOPS_INPUT_SCAN_DEPTH` | `standard` \| `deep` | `standard` | `standard` 广度优先覆盖全站高危规则；`deep` 扩展 Spring 1.x、备份包与全量面板 |
| `DOOPS_INPUT_REQUEST_DELAY_MS` | 数值 | `150` | 两次探针请求之间的低速限流间隔（20–3000 ms） |
| `DOOPS_INPUT_MAX_REQUESTS` | 数值 | `400` | 单次扫描最大请求预算（20–5000） |
| `DOOPS_INPUT_MAX_URLS` | 数值 | `40` | 单轮最大扫描站点数（5–500，deep 档未显式传入时默认 200） |
| `DOOPS_INPUT_DEADLINE_SEC` | 数值 | `55` | 单轮扫描软截止时间（15–300 秒），避免触碰 85 秒超时丢失结果 |

## 检查项
- `surface.python3`：运行依赖缺失时的降级告警。
- `surface.scope`：扫描站点、请求预算与自定义关注规则总数摘要。
- `surface.actuator`：Spring/Java 规则包检查。
- `surface.middleware`：中间件与运维管理台规则包检查。
- `surface.sensitive_paths`：源码、配置与备份泄露规则包检查。
- `surface.watchlist`：管理员自定义关注漏洞清单检查。
- `surface.headers`：OWASP 安全头、CORS 与会话 Cookie 检查。
- `surface.dns_tls`：TLS 协议/证书与 DNS 卫生检查。
- `surface.ports`：本机高危服务与关注端口暴露检查。

## 指标
- `surface_urls_scanned`：本次扫描的网站 URL 数（个）。
- `surface_risk_total`：结构化安全风险发现总数（项）。
- `surface_critical_high`：严重与高危风险发现数（项）。
- `surface_actuator_exposed`：Spring/Java 规则命中数（处）。
- `surface_exposed_paths`：中间件控制台与敏感泄露命中数（处）。
- `surface_watchlist_hits`：管理员自定义关注清单命中数（处）。
- `surface_missing_headers`：缺失的 OWASP 安全响应头总数（项）。

## 失败与降级
- 缺失 `python3` 时输出 `status: "pass"`、`checks[0].id = "surface.python3"`（`status: "info"`, `signal_class: "coverage_gap"`）与 `coverage_gaps[]`；纯 OWASP 响应头缺失归 `signal_class: "baseline"` 不计入高危告警。
- 未安装 `dig`/`dnsx` 或 `nuclei` 时，保留内置零依赖规则包结果并将外部工具缺口写入 `coverage_gaps[]`。
- 单站点超时、自签名证书或达到 `MAX_REQUESTS` 预算上限时不阻断其他站点，`surface.scope` 记 `info/coverage_gap` 并如实写入 `coverage_gaps[]`。

## 页面呈现
- 「关注漏洞与暴露面安全态势」KPI 网格展示扫描站点数、风险合计、严重/高危、Actuator/Java 暴露、中间件与敏感路径、关注清单命中。
- 「暴露面安全发现清单」与「命中暴露端点明细」支持按规则包核验并一键生成加固方案；「关注 Web 漏洞规则 / 关注高危端口清单」内嵌零 DDL 目录管理器供管理员自助维护，并在「DoSecurity 安全中心」自动聚合进多维资产视图与双轨正式报告。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`series[]`、`checks[]`、`findings[]`、`coverage_gaps[]`、`exposed_endpoints[]`、`tool_capabilities[]`。所有敏感路径证据仅含状态码、方法、路径与规则名，绝不回显响应正文与凭据。

## AI 分析规则
严格基于 `findings[]`、`exposed_endpoints[]` 与 `coverage_gaps[]` 研判；优先处置「重点资产 × 外网暴露 × 严重/高危」与管理员自定义关注规则命中项，输出网关阻断、应用加固与复验步骤，严禁自动修改线上配置。
