---
name: DoSecurity 暴露面与 Actuator 安全巡检 Skill
description: 低速只读扫描已登记网站与域名的 SpringBoot Actuator 分级未授权访问、敏感路径与中间件控制台暴露、OWASP 安全响应头、TLS 协议与 DNS 卫生基线，防 SPA 误报且零敏感正文回显
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# DoSecurity 暴露面与 Actuator 安全巡检 Skill

## 目的与边界
- 所属子模块：**DoSecurity（`doops.security`）** 的 Web 与应用暴露面确定性扫描能力，与 `host-security`（主机网络安全）和 `dosecurity`（AI 深度研判与编排）协同组成 DoSecurity 技能族。
- 查什么：
  1. **SpringBoot Actuator 分级未授权访问（覆盖 2.x/3.x `/actuator/*`、1.x 根路径以及站点子路径上下文前缀如 `/app/actuator`）**：
     - 先探测 `/actuator` 索引 `_links`（单次 GET 被动识别全部暴露端点及 `shutdown`/`restart`/`refresh` 等危险写端点，绝不发送 POST）；
     - 严重（`spring-actuator-critical`）：`/actuator/env`、`/env`、**仅 `HEAD` 验证的 `/actuator/heapdump` & `/heapdump`**（绝不下载堆转储二进制）、`/actuator/jolokia`、`/actuator/gateway/routes`、以及 `_links` 中暴露的变更型端点；
     - 高危（`spring-actuator-high`）：`/actuator/configprops`、`/actuator/beans`、`/actuator/mappings`、`/actuator/httptrace`、`/actuator/httpexchanges`、`/actuator/threaddump`、`/actuator/logfile`；
     - 中危（`spring-actuator-medium`）：`/actuator/loggers`、`/actuator/conditions`、`/actuator/scheduledtasks`；
     - 低危（`spring-actuator-low`）：`/actuator`、`/actuator/health`、`/actuator/info`、`/actuator/metrics`、`/actuator/prometheus`（及 1.x `/health`、`/info`、`/metrics`）。
  2. **常见 Web / Java / 中间件敏感路径暴露**：`/.git/config`、`/.git/HEAD`、`/.env`、Swagger/Knife4j（`/swagger-ui.html`、`/swagger-ui/index.html`、`/doc.html`、`/v2/api-docs`、`/v3/api-docs`、`/openapi.json`）、Druid（`/druid/index.html`）、Nacos（`/nacos/`）、`/server-status`、`/grafana/api/health`、`/phpinfo.php`。
  3. **OWASP 安全响应头与版本横幅**：`Content-Security-Policy`、`Strict-Transport-Security`（HTTPS）、`X-Frame-Options`、`X-Content-Type-Options`、`Referrer-Policy`、`Permissions-Policy` 及 `Server`/`X-Powered-By` 精确版本泄露。
  4. **TLS 协议与 DNS 卫生**：检测弱 TLS 协议（TLSv1/TLSv1.1）、证书过期/临期；当环境安装 `dig`/`dnsx` 时核查域名的 SPF/DMARC 记录，未安装时如实记入 `coverage_gaps[]`。
  5. **可选本机非回环高危端口暴露**：开启 `CHECK_PORT_EXPOSURE=true` 时核查本机监听在 `0.0.0.0`/`::` 上的数据库与中间件管理端口（3306、5432、6379、8848、9200、15672、27017、2375 等）。
- 不做什么：严格低速、只读、非破坏；绝不发送 POST/PUT/DELETE、绝不下载 `heapdump`、绝不执行爆破/默认口令/SQL 注入利用/Metasploit/嗅探劫持；命中敏感路径**绝不回显响应正文**；URL 中的凭据信息强制脱敏。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`（零第三方依赖 Python 3.6+ 实现；缺失 `python3` 时走 POSIX `sh` 降级分支返回 `warning` 并在 `coverage_gaps[]` 诚实声明）。
- 平台资产自动注入：`catalog_inputs: [website_urls, website_domains]`，Gateway 自动注入目标关联的 `DOOPS_INSPECT_URLS` 与 `DOOPS_INSPECT_DOMAINS`。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_CHECK_ACTUATOR` | 布尔 | `true` | 是否执行 SpringBoot Actuator 分级未授权访问检测 |
| `DOOPS_INPUT_CHECK_SENSITIVE_PATHS` | 布尔 | `true` | 是否执行 `.git`/`.env`/Swagger/Druid/Nacos 等敏感路径检测 |
| `DOOPS_INPUT_CHECK_SECURITY_HEADERS` | 布尔 | `true` | 是否执行 OWASP 安全响应头与版本号横幅检查 |
| `DOOPS_INPUT_CHECK_DNS_TLS` | 布尔 | `true` | 是否执行 TLS 协议/证书与 DNS 卫生基线检查 |
| `DOOPS_INPUT_CHECK_PORT_EXPOSURE` | 布尔 | `false` | 是否额外核查本机绑定全网地址的高危数据库/中间件端口 |
| `DOOPS_INPUT_SCAN_DEPTH` | `standard` \| `deep` | `standard` | `standard` 广度优先覆盖全站 `/actuator` 与高危路径；`deep` 扩展 Spring 1.x 与全量敏感规则 |
| `DOOPS_INPUT_REQUEST_DELAY_MS` | 数值 | `150` | 两次探针请求之间的低速限流间隔（20–3000 ms） |
| `DOOPS_INPUT_MAX_REQUESTS` | 数值 | `400` | 单次扫描最大请求预算（20–5000） |

## 检查项
- `surface.python3`：运行依赖缺失时的降级告警（仅在缺少 `python3` 时出现）。
- `surface.scope`：扫描目标范围与预算摘要（未登记网站时明确标注 `0 个站点（未扫描）`，不伪造正常结论）。
- `surface.actuator`：SpringBoot Actuator 分级未授权访问检查。
- `surface.sensitive_paths`：`.env`/`.git`/API 文档与中间件控制台暴露检查。
- `surface.headers`：OWASP 安全响应头与服务端版本横幅检查。
- `surface.dns_tls`：TLS 协议版本、证书有效期与 DNS 解析/TXT 卫生检查。
- `surface.ports`：本机全网监听高危端口检查（仅开启 `CHECK_PORT_EXPOSURE=true` 时执行）。

## 指标
- `surface_urls_scanned`：本次扫描的网站 URL 数（个）。
- `surface_risk_total`：结构化安全风险发现总数（项）。
- `surface_critical_high`：严重与高危风险发现数（项）。
- `surface_actuator_exposed`：命中的 SpringBoot Actuator 未授权端点总数（处）。
- `surface_exposed_paths`：命中的敏感路径与控制台暴露总数（处）。
- `surface_missing_headers`：缺失的 OWASP 安全响应头总数（项）。

## 失败与降级
- 目标主机缺失 `python3` 时输出 `status: "warning"`、`checks[0].id = "surface.python3"` 与 `coverage_gaps[]`，不伪造通过。
- 目标未安装 `dig`/`dnsx` 或 `nuclei` 时，保留内置零依赖扫描结果，并把外部能力缺失明确写入 `coverage_gaps[]`。
- 单个站点连接超时或自签名证书失败不阻断其他站点；达到请求预算上限时如实写入 `coverage_gaps[]`。

## 页面呈现
- 「Web 暴露面安全态势」KPI 网格展示 `surface_urls_scanned`、`surface_risk_total`、`surface_critical_high`、`surface_actuator_exposed`、`surface_exposed_paths`、`surface_missing_headers`。
- 「暴露面安全发现清单」按根因归并展示全部风险与整改建议；「命中暴露端点明细」以资源表展示 `exposed_endpoints[]`；「暴露面风险趋势」追踪 `surface_risk_total`、`surface_critical_high`、`surface_actuator_exposed` 与 `surface_exposed_paths` 7 天变化，并在「DoSecurity 安全中心」自动聚合为双轨正式安全报告。

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`series[]`、`checks[]`、`findings[]`、`coverage_gaps[]`、`exposed_endpoints[]`、`tool_capabilities[]`。所有敏感路径证据仅含状态码、方法、路径与规则名，绝不回显响应正文与凭据。

## AI 分析规则
严格基于 `findings[]`、`exposed_endpoints[]` 与 `coverage_gaps[]` 研判；区分 Actuator 低危信息暴露与高/严重敏感配置或堆转储风险；加固建议优先通过 Nginx/网关层阻断 `/actuator` 与应用侧收紧 `management.endpoints.web.exposure.include`，严禁自动执行修改。
