---
name: docodesec
description: 代码安全报告，读取当前目标已授权的脱敏证据，核对覆盖、复核状态并预览核销条件。
entrypoint: scripts/inspect.sh
exec_mode: script
---

# 代码安全报告

## 目的与边界

只读查看一个授权目标的一个仓库和发布线。禁止获取代码、扫描、访问凭据、审批、写入、豁免或实际核销。在线复核未开通。

## 执行方式与输入

在「插件中心 → 应用看板 → 代码安全报告」选择目标、仓库和分支，点击「发起任务」。宿主默认选中来源的实际默认分支，并在发起时固定该分支的提交。交付成功后下载 MD 或 JSON。查看已交付报告时，从「代码仓库 → 扫描报告」按分支和时间查看概览或漏洞清单，无需新建任务。

依赖 Python 3 和宿主提供的 `DOOPS_SKILL_DIR`、`DOOPS_TARGET_CLUSTER`、`DOOPS_TARGET_INSTANCE`、`DOOPS_RUN_ID`、`DOOPS_INPUT_REPOSITORY_BRANCH` 与 `DOOPS_INPUT_REPOSITORY_VERSION`。仅核验本次交接，缺少正式来源或批次不符时拒绝交付。固定交接契约见 [报告与复核规则](references/review-policy.md)。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| report | 授权报告 | 完整有效且无问题 | 已知问题或证据不足 | 阻断、疑似凭据或输入错误 | 严重 |
| coverage | 覆盖与判定 | 完整空报告 | 缺口或有问题 | 同报告 | 不生成 |
| baseline | 历史基线 | 完整批次 | — | — | 不生成 |
| blocking_open | 阻断 | 同报告 | 同报告 | 同报告 | 不生成 |
| pending_review | 待复核 | 同报告 | 同报告 | 同报告 | 不生成 |
| confirmed_open | 确认待修 | 同报告 | 同报告 | 同报告 | 不生成 |
| excluded_active | 有效排除 | 同报告 | 同报告 | 同报告 | 不生成 |
| verified_closed | 本轮已核销 | 同报告 | 同报告 | 同报告 | 不生成 |
| secret_open | 疑似凭据 | 同报告 | 同报告 | 同报告 | 不生成 |
| repo_count | 授权仓库 | 同报告 | 同报告 | 同报告 | 不生成 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| blocking_open | 项 | 未排除的严重问题 | KPI、趋势、首页、应用卡 |
| pending_review | 项 | 待判定及过期排除 | KPI、趋势、首页、应用卡 |
| confirmed_open | 项 | 确认待修或待验证 | KPI、趋势、首页、应用卡 |
| excluded_active | 项 | 有效误报和风险接受 | KPI、趋势 |
| verified_closed | 项 | 本轮生效的核销数，候选不计入 | KPI、趋势 |
| secret_open | 项 | 未排除的疑似凭据问题 | KPI、趋势、首页 |
| repo_count | 个 | 本次绑定的授权仓库 | KPI、趋势 |

## 输出契约

Markdown 管理摘要后跟唯一的 `json` 代码块。`target`、`collected_at`、`status`、`summary`、`metrics[]`、`series[]`、`checks[]`、`coverage_gaps[]`、`charts[]`、`evidence[]`、`findings[]`、`resources[]` 分别承载目标、采样时间、状态、摘要、指标、序列、检查、缺口、分布、批次、整改组和独立问题。`observed_count` 为 null 表示未知。交付时 `run_id` 与平台巡检 ID 一致。风险计数通过 `metrics[]` 采样，物理指标通道 `series[]` 留空。

## 失败与降级

缺少 Python、绑定、目标、文件、权限或校验失败时 `report` 和 `status` 为 `critical`，不生成指标。部分覆盖、过期、规则不可比或身份不清时不判定通过或核销，保留同范围历史问题和原因。无可证实明细时不报零。不补造报告或重试其它入口。

## 页面呈现

在工作台核对任务 ID、目标、仓库和提交。`kpi_grid` 汇总已知问题，`resource_table` 分别列出批次、整改建议和独立问题，`charts` 对照状态。交付成功后按任务下载 MD 和 JSON。首页值为授权目标最近采样的最大值，使用前核对目标和时间。

## AI 分析规则

仅解释本次授权证据，依次给出受影响对象、影响、整改建议、验证条件和证据引用。注明未知范围、批次、提交和采样时间。不得把未见、过期或候选当成修复，不执行变更。
