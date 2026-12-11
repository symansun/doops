---
name: 数据库运行与连通性巡检 Skill
description: 通过受管 DoSql MCP 执行只读数据库巡检，凭据不落地
required_mcp: dosql
---

# 数据库运行与连通性巡检 Skill

## 目的与边界
- 查什么：目标已绑定数据库的只读连通性、版本、活跃连接数、TPS、锁等待、慢查询概况，以及数据库服务端 UTC 时钟与本机偏差。
- 不做什么：严禁修改任何表结构或数据；严禁在输出中出现数据库密码或连接串；不得绕过 DoSql 直连数据库。

## 执行方式与输入
- **AI 驱动、无确定性脚本**：本包没有 `scripts/`，也不声明 `entrypoint`；入口是 `required_mcp: dosql` 提供的受管 `mcp_dosql_read`，由 AI 按本文件逐项执行。因此**稳定性完全取决于本文件**：`check.id`、`metric.key` 与单位必须严格使用下表，不得自创。
- 目标自述：环境提供 `DOOPS_TARGET_CLUSTER` / `DOOPS_TARGET_INSTANCE` 时，产物带 `target: {cluster, instance}`；缺失取 `null`，不得编造。
- 无输入参数。执行步骤：
  1. 调用 `mcp_dosql_read` 列出当前目标可用的受管数据库连接，逐个核查只读连通性。
  2. 对每个已绑定数据库仅执行只读健康查询（版本、活跃连接数、锁等待、慢查询概况；时钟用 MySQL `SELECT UTC_TIMESTAMP()`、PostgreSQL `SELECT NOW() AT TIME ZONE 'UTC'`、MongoDB `db.hello().localTime`）。
  3. 汇总输出。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `db.dosql` | DoSql 可用性 | 能列出受管连接 | — | DoSql 不可用 | `status=critical`，`metrics` 留空 |
| `db.binding` | 数据库绑定 | 目标至少绑定 1 个数据库 | 没有可绑定的数据库（`metrics` 留空） | — | 说明缺口与缺少的绑定 |
| `db.connectivity` | 只读连通性 | 全部数据库可连通 | 个别数据库不可连通 | 全部不可连通 | 写明失败的库名与错误类别，不含连接串 |
| `db.connections` | 活跃连接数 | < 100 | ≥ 100 | ≥ 300 | 该库不输出 `active_connections` |
| `db.locks` | 锁等待 | 0 | ≥ 1 | ≥ 5 | 该库不输出 `db_lock_waits` |
| `db.slow_queries` | 慢查询概况 | 无明显慢查询 | 存在慢查询（列出摘要，不含完整 SQL 参数） | — | 无权限读取时说明 |
| `db.clock_sync` | 数据库服务端时钟偏差 | 偏差 < 10 s | ≥ 10 s | ≥ 30 s | 读取失败时说明 |

## 指标
只有真实采到数值时才输出；采不到就**不输出该 key**，禁止补 0 或编造。

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `active_connections` | connections | 活跃连接数 | KPI（≥ 100 告警、≥ 300 严重）、趋势 |
| `db_tps` | tx/s | 事务吞吐 | KPI、趋势 |
| `db_lock_waits` | waits | 锁等待数 | KPI（≥ 1 告警、≥ 5 严重）、趋势 |
| `response_time_ms` | ms | 只读查询响应延迟 | KPI（≥ 200 告警、≥ 1000 严重） |
| `requests` | req/s | 请求速率（可选） | 时序曲线 |
| `error_rate` | % | 错误率（可选） | 时序曲线 |

## 输出契约
先输出简明 Markdown 总结，再输出**一个** ```json 代码块，包含：`target`、`status`（仅 `pass|warning|critical`）、`summary`、`collected_at`、`metrics[]`（`key/label/value/unit/status`）、`checks[]`（`id/name/category/status/value/detail`）、`findings[]`（风险与慢查询归因，每条带 `severity`、`title`、`asset`、`evidence`）。

拿到真实数值时，在同一 JSON 顶层追加 `series_points[]` 以接入「数据库」时序曲线，元素格式：

```json
{"type":"database","asset_id":"<已绑定数据库名>","origin":"exporter","metric":"db_tps","unit":"tx/s","at_ms":1732176000000,"status":"ok","value":12.3}
```

- 可用指标与固定单位：`db_tps`（`tx/s`）、`db_lock_waits`（`waits`）、`active_connections`（`connections`）、`requests`（`req/s`）、`response_time_ms`（`ms`）、`error_rate`（`%`）。
- `origin` 固定 `exporter`；`asset_id` 必须是 DoSql 已绑定且实际采集到数据的数据库名；`status` 仅 `ok|missing|not_applicable`，无数据时用 `missing` / `not_applicable` 且 `value` 置 `null`。
- `unit` 必须与上表完全一致，`at_ms` 不得晚于当前时间，否则该点位会被丢弃。

## 失败与降级
- DoSql 不可用或没有可绑定数据库：在 `checks[]` 中输出 `db.dosql` / `db.binding`，`status` 取 `warning` 或 `critical`，`metrics` 留空，**禁止编造指标或用 0 静默通过**。
- 单个数据库失败不影响其他数据库：该库在 `db.connectivity` 中点名。

## 页面呈现
「数据库运行指标」KPI：`active_connections`、`db_tps`、`db_lock_waits`、`response_time_ms`；「风险与慢查询归因」`findings[]`；「连通性与只读核查明细」`checks[]`；「数据库指标趋势」：`active_connections`、`db_tps`、`db_lock_waits`（24 小时）；「完整数据库巡检报告」。

## AI 分析规则
只引用本次 DoSql 返回的数据；慢查询只写摘要与耗时，不回显完整 SQL 参数或数据内容；索引与结构优化只给方案，不执行。
