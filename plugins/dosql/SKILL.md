---
name: dosql
description: DoSql 数据库治理独立全栈插件。基于零宿主机 DB CLI 依赖的静态 Go 协议引擎 dosql-engine、按次 0600 凭据租约（DOOPS_CRED_FILE_DB）与薄 stdio MCP，对 MySQL / PostgreSQL（含 Kingbase/OpenGauss）/ MongoDB 执行只读探查、健康体检、结构比对、受控 DML/DDL 变更与版本化 SQL 迁移。
---

# DoSql 数据库治理插件

本插件采用 **「薄协议 MCP / CLI 入口 → 本地受审计 `/skill-exec` 凭据租约 Broker → 独立静态协议引擎 `dosql-engine`」** 架构，不依赖宿主机 `mysql`/`psql`/`mongosh` 客户端，也不向 DoOps 主内核引入任何数据库驱动。

1. **零明文凭据铁律**：
   - MCP 工具（`mcp_dosql_*`）与 CLI 仅接受托管凭据名称（`credential`），严禁传明文密码、Token 或带密码的 URI。
   - 常驻 MCP 进程不接触任何凭据载荷或文件路径；每次调用经 Agent 本地 `0600` UDS `/skill-exec` 向 Gateway 申请一次性 `0600` 凭据租约（`DOOPS_CRED_FILE_DB`），仅注入短生命周期 `dosql-engine` 子进程，退出立即覆零销毁并执行多编码输出脱敏。
2. **三层只读与变更隔离**：
   - **MCP 工具白名单**：普通会话（`doops ask`）仅开放 `read_tools`（`explore`、`query`、`inspect_health`、`schema_diff`、`migrate_plan`）；`--apply` 会话才开放 `apply_tools`（`execute`、`migrate_apply`）。
   - **Broker `ApplyMode` 硬门禁**：`scripts/dosql-apply` 在 `capabilities.apply_scripts` 声明，非 `--apply` 会话即便绕道 `skill_exec` 也会在拿租约前被 `403 skill_exec_apply_required` 拦截。
   - **协议引擎兜底**：`scripts/dosql-read` 固定追加 `--readonly`，叠加真 SQL 词法分句器（拦截写 CTE / 可执行注释 / 多语句 / 文件逃逸）与数据库引擎原生 `TRANSACTION READ ONLY` 事务；`migrate_plan` 遵循 SQL-08 严格零 DDL。
3. **跨库只读与写模式护栏**：
   - 绑定在实例默认库（如 `mysql`/`postgres`/`kingbase`）且未锁定单库的共享凭据，在只读模式下可自动跨库 `explore` 并通过 `--database <db>` 查询同实例业务库；写模式强制要求显式非系统业务库，默认拦截无 `WHERE` 的 `UPDATE`/`DELETE` 与 `DROP`/`TRUNCATE`。

## CLI 常用命令

```bash
# 只读探查与查询（自动走 scripts/dosql-read）
doops -session <ses> sql --target <target> --credential <credential-name> --mode explore --keywords user,order
doops -session <ses> sql --target <target> --credential <credential-name> --database <db> --mode query --sql "SELECT COUNT(*) FROM users"

# 只读迁移规划（零 DDL，校验 SHA-256 与迁移账本状态）
doops -session <ses> sql --target <target> --credential <credential-name> --mode migrate --dir /root/ws/<ses>/deploy/sql/migrations --dry-run

# 受控写入 / 执行迁移（走 scripts/dosql-apply）
doops -session <ses> sql --target <target> --credential <credential-name> --mode migrate --dir /root/ws/<ses>/deploy/sql/migrations
```
