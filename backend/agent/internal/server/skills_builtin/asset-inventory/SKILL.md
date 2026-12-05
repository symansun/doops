---
name: 资产编目与变更计划 Skill
description: 将一句话资产需求解析为结构化查询或变更计划，复用 Gateway 现有 /v1/assets/* 接口并在预览确认后受审计写入
---

# 资产编目与变更计划 Skill

## 能力边界

本 Skill 面向平台资产目录的查询、核对和受控变更计划。它把用户的一句话需求解析为结构化目标、范围、资产类型、动作和验收条件，再调用 Gateway 已有的 `/v1/assets/*` 接口取得事实。调用始终沿用当前会话的目标、用户权限和审计上下文。

- 资产事实只来自现有接口与其返回的 `revision`、状态和错误码，不猜测缺失对象。
- 读取与计划阶段不写资产。任何写入都必须先展示当前值、拟变更字段、影响范围、`expected_revision`、回滚步骤和验证步骤。
- 只有用户明确确认同一个预览结果后，才能提交对应的受审计写接口。预览过期、`revision` 变化、权限变化或目标不可用时必须停止并重新读取。
- 不能通过 SQL、数据库直连、临时脚本、Shell、凭据文件或未登记的旁路接口访问资产。
- 不能索取、读取、回显或拼接凭据载荷。凭据字段只能使用已有资源名或后端返回的脱敏元数据。
- 任一接口失败、返回空结果、授权不足或目标不可用都要保留明确的 `status`、`code`、`message` 和下一步，禁止静默成功、猜测成功或把错误转成空列表。

## 一句话解析

把一句话拆成以下结构并先回读确认：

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

缺少目标、资产类型、变更字段或范围时，把缺口列出来并停在只读澄清或计划阶段。不要用默认范围扩大用户意图。`intent=apply` 只有在当前轮次存在相同预览结果并收到明确确认后才可执行。

## 现有资产接口

按资产类型选择已有 Gateway 路径，遵循各接口的 method、请求字段、返回 schema、鉴权和审计约束：

- `GET /v1/assets/catalog` 查询 database、website、image、repository 等资源目录。变更使用该接口声明的 `POST` 操作，并保留返回的 `revision`。
- `GET|POST /v1/assets/machines` 查询、预览或受控写入机器台账。更新必须带读取到的 `expected_revision`，批量导入必须先 `preview` 再确认 `import`。
- `GET|POST /v1/assets/clusters` 读取或发现、导入、挂接集群资产。发现结果先展示范围和状态，再由用户决定是否继续。
- `GET|POST /v1/assets/systems` 查询或创建、更新业务系统台账。更新必须使用当前 `expected_revision`。
- `GET /v1/assets/cluster-profiles`、`GET /v1/assets/workspace`、`GET /v1/assets/dashboard`、`GET /v1/assets/topology` 和 `GET /v1/assets/coverage` 用于拼接目录、目标、拓扑和覆盖事实。
- `GET|POST /v1/assets/coverage` 的冻结、登记和机器状态操作需要先生成计划，计划中写明动作、范围、当前版本和验证方式。
- `GET /v1/assets/node-links`、`GET /v1/assets/monitor` 和 `GET /v1/assets/machine-diagnostics` 只用于补充关联、监控和诊断证据，不得把诊断结果直接当作台账写入授权。

如果接口路径、字段或动作与本说明不一致，以当前 Gateway 返回的接口错误和 schema 为准并如实报告，不发明兼容分支。

## 结构化变更计划

计划必须包含以下字段：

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

计划中的每个 change 都要有资产标识、字段、旧值、新值和原因。无法从接口确认旧值时，标记为 `blocked`，不能用空值代替事实。涉及多个资产时逐条列出，不能只给总数。

## 预览与确认

1. 先用只读 `GET` 或接口规定的预览动作收集当前目录和版本。
2. 生成计划并原样呈现差异、影响、验证和回滚步骤。
3. 询问用户是否确认该计划。确认必须明确对应 `plan_id` 或预览摘要。
4. 确认后再次校验目标、权限和 `expected_revision`，再提交接口规定的写动作。
5. 回读同一资产接口，确认新 revision、字段和状态，与计划中的验收条件逐条比对。

确认缺失、确认内容与计划不一致、预览已过期或任一验收项失败时，状态保持 `blocked` 或 `previewed`，并返回可操作的错误，不执行写入。

## 输出约定

输出简明结论和完整 JSON。查询至少包含 `intent`、`scope`、`assets`、`status`、`checks`、`errors`。计划和应用结果额外包含 `plan`、`before`、`changes`、`verification`、`rollback`、`audit`。结果为空时说明已查询的 endpoint、范围和空结果原因。所有失败都保留稳定错误类别，不隐藏 HTTP 状态或后端错误码。
