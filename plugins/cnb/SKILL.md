---
name: cnb
description: CNB 平台通用可安装插件：支持按组织（含子组织）只读分页发现活跃与归档仓库，基于稳定仓库 ID 幂等同步元数据与受控凭据引用至 DoOps 代码仓库目录，并提供只读发现 MCP 工具。
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# CNB 组织仓库资产同步插件

本插件包为完全自包含的 DoOps 外部可安装插件（不耦合 DoOps 内核二进制或基础镜像），集成 CNB 组织/子组织只读发现脚本、组织配置目录 Schema（`plugin:cnb:org`）、`repository` 资产目录幂等同步输出与独立 stdio MCP Server（`mcp/server.py`）。

## 核心安全红线

1. **只读发现、源码留 CNB**：所有 CNB OpenAPI 调用仅执行只读 GET 请求；仅将仓库元数据与受控凭据引用登记到 DoOps `repository` 资产目录，绝不拉取或复制源码。
2. **零明文凭据**：严禁在参数、提示词、组织目录、环境变量明文或输出中携带 CNB Token；访问私有组织/仓库仅通过 DoOps 托管 `opaqueSecret` 运行时 `0600` 文件（`DOOPS_CRED_FILE_CNB_CREDENTIAL`）注入，并在输出前对意外回显执行脱敏。
3. **不扩大可见范围、不用缺失推断删除**：仅同步当前配置组织与已授权 Token 可见的仓库；权限不足或接口失败时明确记入 `findings[]`、`coverage_gaps[]` 与受限统计，绝不因缺席或失败删除已有资产目录项。
4. **人工配置字段受保护**：自动同步基于稳定仓库标识（`external_id = cnb:<host>:<repo_id>`）去重与跟踪重命名/迁移，绝不覆盖人工修改过的名称、环境、默认分支、关联 Git 凭据名（`credential_ref`）及自定义属性。

## 自带只读 MCP 工具（`mcp/server.py`）

- `org_info`：查询 CNB 组织元数据（ID、备注、子组织数、可见仓库总数、当前角色）。
- `list_subgroups`：分页列出指定 CNB 组织下的子组织。
- `list_org_repos`：分页列出指定 CNB 组织（含/不含子组织）下的活跃或归档仓库元数据。

## 执行方式与输入

- 通道 `script`：`scripts/inspect.sh`（纯 Python 3 零第三方依赖）。
- 组织配置：通过插件工作台「CNB 同步组织配置」（`plugin:cnb:org`）登记 `org_slug`、`base_url`（默认 `cnb.cool`）、`include_sub_orgs`、`include_archived`、`enabled`，运行时自动注入 `DOOPS_PLUGIN_CNB_ORGS_JSON`。
- 定时同步：支持通过 `schedule_template` 创建 `monitor_schedules` 定时计划自动触发同步。

## 指标

| key | 单位 | 含义 |
|---|---|---|
| `cnb_orgs_total` | 个 | 已启用的 CNB 组织配置数 |
| `cnb_subgroups_total` | 个 | 发现的子组织数 |
| `cnb_repos_discovered` | 个 | 发现的唯一仓库总数 |
| `cnb_repos_active` | 个 | 活跃仓库数 |
| `cnb_repos_archived` | 个 | 已归档仓库数 |
| `cnb_sync_failed` | 项 | 同步失败或受限组织/仓库数 |

## 输出契约

先 Markdown 摘要，再**一个** `json` 代码块（含 `target`、`status`、`summary`、`collected_at`、`metrics[]`、`series[]`、`checks[]`、`findings[]`、`resources[]`、`coverage_gaps[]`），以及可选的 lossless `<!--DOOPS_CATALOG_SYNC_GZ:...-->` 同步载荷供 Gateway 幂等更新 `repository` 资产目录。
