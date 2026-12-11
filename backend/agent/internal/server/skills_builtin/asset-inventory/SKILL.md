---
name: 资产编目与变更计划 Skill
description: 将一句话资产需求解析为结构化查询或变更计划，复用 Gateway 现有 /v1/assets/* 接口并在预览确认后受审计写入
---

# 资产编目与变更计划 Skill

## 目的与边界
- 查什么：平台资产目录（machine、cluster、system、database、website、image、repository）的查询、核对与受控变更计划。把一句话需求解析成结构化目标、范围、资产类型、动作与验收条件，再调用 Gateway 已有的 `/v1/assets/*` 接口取事实。
- 事实来源：只来自现有接口及其返回的 `revision`、状态、错误码；不猜测缺失对象。调用沿用当前会话的目标、用户权限与审计上下文。
- 不做什么：读取与计划阶段**不写资产**；不能通过 SQL、数据库直连、临时脚本、Shell、凭据文件或未登记的旁路接口访问资产；不索取、读取、回显或拼接凭据载荷。任一接口失败、空结果、授权不足或目标不可用都要保留明确的 `status`、`code`、`message` 与下一步，禁止静默成功、猜测成功或把错误转成空列表。

## 执行方式与输入
- **AI 驱动、无确定性脚本**：稳定性取决于本文件，`check.id`、`metric.key` 必须严格使用下文清单。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `ASSET_SCOPE` | `target` \| `directory` \| `all` | `target` | 盘点与计划的范围：当前目标 / 全局目录 / 两者 |
| `INCLUDE_TOPOLOGY` | 布尔 | `true` | 是否读取拓扑、关联与覆盖证据 |
| `REQUIRE_PREVIEW` | 布尔 | `true` | 变更动作是否必须先生成预览计划 |

### 一句话解析
先拆成下列结构并回读确认：

```json
{
  "intent": "list|inspect|compare|plan|apply",
  "scope": "all|target|directory",
  "asset_kinds": ["machine", "cluster", "system", "database", "website", "image", "repository"],
  "target": {"cluster": "", "instance": "", "namespace": ""},
  "filters": {},
  "requested_changes": [],
  "acceptance_checks": []
}
```

缺少目标、资产类型、变更字段或范围时，列出缺口并停在只读澄清或计划阶段，不用默认范围扩大用户意图。`intent=apply` 只有在当前轮次存在相同预览结果并收到明确确认后才可执行。

### 现有资产接口
遵循各接口的 method、字段、返回 schema、鉴权与审计约束；与本说明不一致时以 Gateway 返回的错误和 schema 为准，不发明兼容分支。
- `GET /v1/assets/catalog`：database、website、image、repository 资源目录；变更使用该接口声明的 `POST` 操作并保留 `revision`。
- `GET|POST /v1/assets/machines`：机器台账；更新必须带读取到的 `expected_revision`，批量导入必须先 `preview` 再确认 `import`；删除使用 `action=delete`，需管理员权限并先展示影响范围。
- `GET|POST /v1/assets/clusters`、`GET|POST /v1/assets/systems`：集群与业务系统；更新必须使用当前 `expected_revision`。
- `GET /v1/assets/cluster-profiles`、`/workspace`、`/dashboard`、`/topology`、`/coverage`：拼接目录、目标、拓扑与覆盖事实；`/coverage` 的冻结、登记、机器状态操作先生成计划。
- `GET /v1/assets/node-links`、`/monitor`、`/machine-diagnostics`：只补充关联、监控与诊断证据，**不得**把诊断结果直接当作台账写入授权。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `inventory.scope` | 查询范围 | 已确认目标 / 目录范围 | 范围由默认值推断，等待用户确认 | — | 写明缺失的目标或资产类型 |
| `inventory.catalog` | 目录读取 | 相关接口全部返回成功 | 部分接口失败（点名 endpoint 与错误码） | 全部接口失败 | `assets` 为空时说明已查询的 endpoint、范围与原因 |
| `inventory.coverage` | 覆盖缺口 | 无缺口 | 存在未登记或冲突资产（列入 `findings[]`） | — | — |
| `inventory.plan` | 变更计划 | 无变更请求，或计划已生成且 `before` 完整 | 无法确认旧值（计划标记 `blocked`） | — | 不得用空值代替事实 |

## 指标
只有真实读取到才输出，否则不输出该 key，禁止补 0。

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `asset_total` | 项 | 本次范围内资产总数 | KPI |
| `asset_coverage_pct` | % | 资产覆盖率（来自 `/v1/assets/coverage`） | KPI |
| `asset_plan_pending` | 项 | 待确认的变更计划数 | KPI |

## 输出契约
输出简明结论，再输出**一个** ```json 代码块。查询至少含 `intent`、`scope`、`assets[]`（`asset_id`、`kind`、`name`、`environment`、`cluster`、`instance`、`status`、`revision`）、`status`、`checks[]`、`errors[]`；计划与应用结果额外含 `plan`、`before`、`changes`、`verification`、`rollback`、`audit`。结果为空时说明已查询的 endpoint、范围与空结果原因；所有失败保留稳定错误类别，不隐藏 HTTP 状态或后端错误码。

结构化变更计划字段：

```json
{
  "plan_id": "由服务端或本轮稳定摘要标识",
  "status": "draft|previewed|confirmed|applied|blocked",
  "endpoint": "/v1/assets/...",
  "method": "GET|POST",
  "scope": {"target": {}, "asset_kinds": [], "ids": []},
  "before": [],
  "changes": [],
  "expected_revision": {},
  "impact": {"count": 0, "targets": [], "fields": []},
  "verification": [],
  "rollback": [],
  "errors": []
}
```

每个 change 必须有资产标识、字段、旧值、新值与原因；涉及多个资产时逐条列出，不能只给总数。

## 失败与降级
- 预览 → 确认流程：① 只读收集当前目录与版本；② 生成计划并原样呈现差异、影响、验证与回滚；③ 请用户确认并对应 `plan_id`；④ 确认后再次校验目标、权限与 `expected_revision` 再写；⑤ 回读同一接口，与验收条件逐条比对。
- 确认缺失、内容与计划不一致、预览过期、`revision` 变化、权限变化或目标不可用时，状态保持 `blocked` 或 `previewed`，返回可操作的错误，**不写入**。

## 页面呈现
「资产概览」KPI：`asset_total`、`asset_coverage_pct`、`asset_plan_pending`；「资产目录明细」`assets[]`；「目录核查明细」`checks[]`；「覆盖缺口与冲突」`findings[]`；「结构化计划与审计结果」；「一句话资产编目」工作台。

## AI 分析规则
只引用接口返回的事实；任何写入都先展示当前值、拟变更字段、影响范围、`expected_revision`、回滚与验证步骤，等待用户对同一预览的明确确认。
