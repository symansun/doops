# 控制面资产、GitOps 与监控复检卡

> 命令参数以 `doops asset -h`、`doops machines -h`、`doops monitor -h` 与 `doops guide assets` 为准。

## 1. 架构与权限边界

- **控制面与执行面解耦**：`doops search`、`asset`、`machines`、`monitor`、`export`/`diff`/`apply` 均直接走 Gateway 控制面 HTTP API，复用本机 Gateway 登录态，**不消费 `-session`**；严禁把 Gateway Token 下发到被管目标节点。
- **网站资产唯一事实源**：独立目录 `catalog kind=website` 已退役，全部 HTTP/HTTPS 探活站点统一归属 **业务系统（`doops asset system`）**。
- **权限口径**：业务系统、机器台账写操作、定时巡检计划与告警规则写操作需平台管理员；`asset catalog`（`database`/`image`/`repository`/`plugin:<slug>:<key>`）对目标授权成员开放新增，仅 owner 或管理员可改删；`monitor runs` 查看与触发复检按目标 grant 生效。

## 2. 废弃站点安全摘除 5 步 SOP（防误删整套系统）

1. **取证定位**：用 `doops monitor runs get --target <t> --id <run-id> --failed-only` 锁定失败探活 URL，再用 `doops asset system list --target <t> --url <url>` 查清归属业务系统 `asset_id`、当前 `revision` 与同系统其余站点/部署数。
2. **消歧防误删**：同一 URL 命中多系统时必须显式指定 `--id` 或 `--bound-target`；若系统下仍有其他站点或部署，**只用 `website-remove` 摘除目标站点，严禁删除整套业务系统**。即使删后为空系统，也需用户明确确认才允许 `--delete-empty-system` 或 `asset system delete`。
3. **预演 Diff**：先执行 `doops asset system website-remove --target <t> --id <asset-id> --url <url> --dry-run` 确认影响面与 `expected_revision`。
4. **乐观锁写入与回读**：去掉 `--dry-run` 并带 `--revision <n>` 正式执行，确认回读 `"verified": true`；遇 `409 revision_conflict` 必须重新读取再确认。
5. **复检闭环**：执行 `doops monitor runs trigger --target <t> --skill inspect-app-web --bound-target <cluster>/<instance> --wait` 验证告警已消除。

## 3. 声明式 GitOps 同步（`export` / `diff` / `apply`）

- 支持 `Credential`（零明文元数据与目标授权）、`Machine`（按凭据名引用 SSH 凭据）、`BusinessSystem`、`CatalogAsset`、`MonitorSchedule` 五类资源按拓扑依赖序幂等同步。
- 标准流程：`doops export --target <t> --out-dir <dir>` → 修改 YAML → `doops diff --target <t> -f <dir>` → `doops apply --target <t> -f <dir> --dry-run` → `doops apply --target <t> -f <dir>`。
- `apply` **绝不隐式删除或吊销** YAML 中未列出的线上资源；新环境创建的 `Credential` 仅建立元数据与授权，密文仍须操作员经 `credential configure` 通过 stdin 单独注入。
