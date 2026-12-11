---
name: 外部暴露面与安全基线扫描 Skill
description: L2+ 声明式能力插件：低速只读核查已登记站点的 OWASP 安全响应头、敏感路径暴露（抗 SPA 误报且零正文回显）、登录面暴露与可选 Nuclei 覆盖缺口
entrypoint: scripts/inspect.sh
---

# 外部暴露面与安全基线扫描 Skill

## 目的与边界
- 查什么：资产目录已登记站点的 6 项安全响应头、9 个敏感路径是否可访问、公开登录入口、版本横幅泄露，以及站点是否可达。
- 不做什么：只读、低速；不做爆破、不提交表单、不发利用载荷；敏感路径命中时**只记录路径与规则名，不回显响应正文**；总请求数不超过 140，超出的站点记入 `coverage_gaps`。深度可用性与证书请用 `inspect-app-web`。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`。站点来自环境变量 `DOOPS_INSPECT_URLS`（Gateway 从资源目录 `website` 自动注入）。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_CHECK_SECURITY_HEADERS` | 布尔 | `true` | 核查安全响应头 |
| `DOOPS_INPUT_CHECK_SENSITIVE_PATHS` | 布尔 | `true` | 探测敏感路径 |
| `DOOPS_INPUT_DETECT_LOGIN_SURFACES` | 布尔 | `true` | 识别公开登录入口 |
| `DOOPS_INPUT_REQUEST_DELAY_MS` | 整数 | `400` | 请求间隔，范围 50–3000 |
| `DOOPS_INPUT_RUN_OPTIONAL_NUCLEI` | 布尔 | `false` | 检测 `nuclei` 模板是否就绪（仅记录覆盖缺口，不执行扫描） |

核查的安全头：`Content-Security-Policy`（缺失为中危）、`Strict-Transport-Security`（HTTPS 缺失为中危）、`X-Frame-Options`、`X-Content-Type-Options`、`Referrer-Policy`、`Permissions-Policy`（缺失为低危）。
敏感路径：`/.git/config`、`/.git/HEAD`、`/.env`、`/actuator/env`（命中为严重）；`/swagger-ui.html`、`/swagger-ui/index.html`、`/v3/api-docs`、`/openapi.json`、`/server-status`（命中为高危）。命中必须同时满足响应内容特征，避免单页应用对任意路径返回 200 造成误报。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `surface.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `surface.scope` | 暴露面扫描资产范围 | 不出现 | 没有登记任何站点（0 个站点，未做任何扫描） | — | — |
| `surface.site.<站点>` | 暴露面基线 `<URL>` | 站点可达且已完成扫描 | — | 站点不可达 | `<站点>` 由 URL 的 host（及非根 path）派生，例如 `surface.site.portal.example.edu`；重名追加 `-2`；**不得使用序号** |

具体风险（缺失安全头、敏感路径、登录入口、版本横幅）以 `findings[]` 输出，每条含 `id`（`SURF-HDR-` / `SURF-EXP-` / `SURF-AUTH-` / `SURF-VER-` / `SURF-DOWN-` 前缀）、`severity`、`root_cause`、`title`、`asset`。

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `surface_risk_total` | 项 | 可行动风险合计（严重 / 高 / 中 / 低） | KPI（≥ 1 告警、≥ 5 严重）、趋势 |
| `surface_urls_scanned` | 个 | 已扫描站点数 | KPI |
| `surface_exposed_paths` | 处 | 敏感路径命中数（≥ 1 严重） | KPI、趋势 |
| `surface_missing_csp` | 个 | 缺少 CSP 的站点数 | KPI（≥ 1 告警、≥ 3 严重） |
| `surface_missing_headers` | 项 | 安全头缺失总数 | KPI（≥ 2 告警、≥ 8 严重） |
| `surface_login_surfaces` | 个 | 公开登录入口数（仅提示，不计风险） | KPI |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`findings[]`、`resources[]`（逐站点暴露面矩阵）、`coverage_gaps[]`（`module`、`reason`、`impact`）、`charts[]`。

## 失败与降级
- 缺 `python3`：只输出 `surface.python3`。
- 未登记站点：`surface.scope` 为 `warning` 且 `coverage_gaps[]` 说明，不输出风险指标。
- 达到 140 次请求预算：剩余站点延后，记入 `coverage_gaps[]`，不静默丢弃。

## 页面呈现
「暴露面安全概览」KPI；「风险发现、根因评分与覆盖缺口」`findings[]` 与 `coverage_gaps[]`；「扫描站点暴露面矩阵」`resources[]`；「暴露面风险分类分布」`charts[]`；「逐站点基线检查明细」`checks[]`；「暴露面风险历史趋势」；「完整暴露面扫描产物」。

## AI 分析规则
只依据 `findings[]`；按 `severity` 从高到低排序；不重放探测请求、不回显敏感路径响应内容；加固建议只给配置方案，不执行变更。
