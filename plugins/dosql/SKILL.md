---
name: dosql
description: DoSql 数据库治理独立全栈插件。通过零明文凭据文件（DOOPS_CRED_FILE_*）与独立 stdio MCP，对 MySQL / PostgreSQL / MongoDB 执行只读探查、健康体检、结构比对、受控 DML/DDL 变更与版本化 SQL 迁移。
---

# DoSql 数据库治理插件

本插件以 DoOps 最新外部全栈插件模型运行，不依赖内置 Go DoSql 内核：

1. **零明文凭据铁律**：
   - 所有连接信息（host/port/user/password/connection_uri）必须来自 Gateway 授权物化的 `0600` 临时凭据文件（`DOOPS_CRED_FILE_<KEY>`），严禁在命令行参数、SQL 文本、MCP 入参或输出中出现任何明文密码或带密码的 URI。
   - 进程退出后 Gateway 自动覆零销毁凭据文件，并对全部输出执行脱敏。
2. **只读与变更硬隔离**：
   - 普通会话（`doops ask`）仅开放 `read_tools`：`explore`、`query`、`inspect_health`、`schema_diff`、`migrate_plan`。
   - 写入会话（`doops ask --apply`）才开放 `apply_tools`：`execute`、`migrate_apply`。
3. **内置 SQL 安全护栏**：
   - `query` 模式强制只读：拒绝任何 `INSERT` / `UPDATE` / `DELETE` / `DROP` / `ALTER` / `TRUNCATE` / `GRANT` / `REVOKE` 等写入或权限语句。
   - `execute` 模式默认拦截无 `WHERE` 条件的 `UPDATE` / `DELETE` 以及高危 `DROP DATABASE` / `DROP TABLE` / `TRUNCATE`（仅当显式传入 `--allow-destructive` 且经变更审批时放行）。
   - `migrate` 模式按版本文件名排序执行，校验 SHA-256 摘要，并维护迁移账本（`_dosql_schema_migrations`）防止重复或篡改执行。

## CLI 常用命令

```bash
# 通过统一 skill 入口执行（零明文凭据注入）
doops -session <ses> skill run --target <target> --skill dosql \
  --script scripts/dosql_exec.py --credential DB=<credential-name> -- \
  --mode query --sql "SELECT COUNT(*) FROM users"

# 通过兼容语法糖执行（自动转发至目标 dosql 插件）
doops -session <ses> sql --target <target> --credential <credential-name> \
  --mode migrate --dir /root/ws/<ses>/deploy/sql/migrations
```
