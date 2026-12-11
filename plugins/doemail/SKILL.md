---
name: doemail
description: DoEmail 独立可安装插件包：按需核查邮件域 A/MX/SPF/DKIM/DMARC/rDNS、SMTP/IMAPS 探活与 K8s 邮件运行时健康，并自带独立 stdio MCP Server 执行零明文密码的账号规划与清单校验。
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# DoEmail 邮件服务治理插件

本插件包为完全自包含的 DoOps 外部可安装插件（不耦合 DoOps 内核二进制或基础镜像），集成邮件域/运行时观测脚本、资产目录 Schema（`plugin:doemail:domain`）与独立 stdio MCP Server（`mcp/server.mjs`）。

## 核心安全红线

1. **零明文密码**：任何账号清单、工具入参、变更计划、审计记录或输出中严禁包含明文密码或令牌；所有账号操作强制使用 `passwordSecretRef`（例如 `k8s://mail/secret/ops/password`）。
2. **双层验证**：宣称域名接入完成前须同时核验 `A` / `MX` / `SPF` / `DKIM` / `DMARC` / `rDNS` 与 SMTP/IMAPS/Pod/PVC 运行态。
3. **有界监听**：事件监听严格限定 `run-once` 模式，涉及发信、删信、建账号或改 DNS 均须显式审批。

## 自带 MCP 工具（`mcp/server.mjs`）

- 只读工具：`dns_plan`、`dns_evaluate`、`integration_guide`、`k8s_inspect_plan`
- 受控变更工具：`account_create_plan`、`listener_plan`、`validate_manifest`

## 目的与边界
- 查什么：邮件域 `A` / `MX` / `SPF` / `DKIM` / `DMARC` / `rDNS` 解析合规性、SMTP / IMAPS 端点探活、TLS 证书剩余天数，以及 K8s 邮件运行时 Pod / PVC 健康状态。
- 不做什么：巡检脚本严格只读；严禁输出或接收明文密码与令牌，不自动发信、删信或改 DNS。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`；账号规划与清单校验经自带 MCP `mcp/server.mjs` 执行。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `mail.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `mail.scope` | 邮件巡检范围 | 已配置待测邮件域 | 未配置待测域名（0 个域，记入覆盖缺口） | — | 不输出伪造指标 |
| `mail.dns.<域>` / `mail.endpoint.<端点>` | 邮件域解析与端点探活 | DNS 合规且端点可达、证书 ≥ 14 天 | 记录缺失或证书 < 14 天 | 端点不可达或关键记录失败 | 按域 / 端点派生稳定 id |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `mail_risk_total` | 项 | 合规与运行风险合计 | KPI、趋势 |
| `mail_domains_checked` | 个 | 已巡检邮件域数 | KPI |
| `mail_dns_pass_pct` | % | DNS 记录（A/MX/SPF/DKIM/DMARC/rDNS）通过率 | KPI、趋势 |
| `mail_endpoints_up` | 个 | 可达 SMTP / IMAPS 端点数 | KPI |
| `mail_cert_min_days` | 天 | 邮件 TLS 证书最短剩余天数 | KPI、趋势 |
| `mail_k8s_unready` | 个 | K8s 邮件运行时未就绪工作负载数 | KPI |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块，顶层包含 `target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`findings[]`、`resources[]`、`charts[]`、`coverage_gaps[]`。

## 失败与降级
缺 `python3` 只输出 `mail.python3`（`warning`）；未配置邮件域时输出 `mail.scope`（`warning`）并写入 `coverage_gaps[]`，不补 0。

## 页面呈现
「邮件服务态势」KPI；「邮件合规风险与覆盖缺口」；「邮件域与运行时端点明细」；「邮件巡检检查明细」；「邮件链路健康分布」；「邮件服务历史趋势」；「完整邮件巡检产物」。
