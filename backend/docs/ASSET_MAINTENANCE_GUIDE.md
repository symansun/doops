# DoOps 控制面资产与监控维护指南

本文档是 DoOps 控制面资产（业务系统与网站探活入口、资源目录、机器台账）及监控巡检（告警定位、计划启停、复检验证）维护的唯一权威参考，面向操作员 CLI（`doops asset` / `doops machines` / `doops monitor`）、操作员 Skill 及 Web 控制台控制面 AI 处置闭环。

## 1. 架构与安全边界

- **控制面与执行面解耦**：维护 DoOps 自身台账与监控一律使用操作员的 Gateway 登录态（`doops login` 共享登录或 Web 控制台当前登录态），**不消费 `-session`**，**严禁将用户 Gateway Token 下发到被管目标 Agent 容器或主机**。
- **权限沿用既有口径**：不引入额外按钮级 RBAC——
  - `/v1/assets/systems`（业务系统与网站入口）、`/v1/assets/machines`（机器台账全部写操作）、`/v1/assets/cluster-profiles` 与 `/v1/assets/clusters`（集群档案与纳管写操作）、`/v1/assets/images`（镜像仓库源、扫描与计划写操作）、`/v1/monitor/schedules`（定时巡检写操作）、`/v1/assets/monitor`（告警规则写操作）要求平台管理员（`is_admin`）。
  - `/v1/assets/catalog`（`database` / `image` / `repository` / `plugin:<slug>:<key>`）对拥有该目标授权的用户及管理员开放查询与新增，非管理员仅可修改或删除本人创建的条目；`/v1/monitor/runs`（查看/触发巡检复检）与 `/v1/monitor/alert-governance`（目标级静默与认领）严格按目标授权隔离。
- **网站资产唯一事实源**：独立目录 `catalog kind=website` 已退役，所有 HTTP/HTTPS 探活站点统一维护在 **业务系统（`/v1/assets/systems` → `websites[]`）** 中；`inspect-app-web` 与 `attack-surface-scan` 的 `DOOPS_INSPECT_URLS` 及目标工作区 `target.json` 均由此派生。除手工 CLI 与 `doops apply` 外，声明 `capabilities.catalog_outputs: [website]` 的反代/入口发现插件亦可在定时巡检中按平台管理员权限幂等回写 `BusinessSystem.websites[]`（保留已有 `deployments`/`verified_at`，绝不自动删除，缺失项以 `catalog.website.stale` 告警提示人工确认，详见 `backend/docs/design/PLUGIN_ARCHITECTURE_SPEC.md`）。
- **高危红线**：凭据明文写入/读取、用户密码与管理员角色变更、Agent 注册令牌签发不属于本指南范围，不通过快捷资产删除或 AI 提案改写。

## 2. 标准 5 步作业程序（SOP）

当运维人员在监控或巡检报告中看到异常（例如 `app.http.2 · HTTP 探活 https://legacy.example.edu/ · 严重 · 失败 · HTTP Error 488`）并要求移除或清理对应 DoOps 资产时，按以下顺序执行：

1. **取证定位（只读）**：反查该告警对应的失败检查项及资产归属（业务系统 `asset_id`、当前 `revision`、绑定目标、同系统其余站点与部署数）。
2. **消歧与防误删**：
   - 同一 URL 命中多个业务系统时，CLI 自动 fail-closed 并列出全部候选 `asset_id`，必须由人工或显式 `--id` / `--bound-target` 消歧。
   - 若业务系统内还有其他站点或部署，只执行 `website-remove` 摘除单条网站，**严禁误删整套业务系统**。
   - 若摘除后业务系统变为 0 站点且 0 部署，默认仍只移除站点并给出 `empty_system_warning: true`；仅在用户明确确认后才加 `--delete-empty-system` 或执行 `asset system delete`。
3. **预演 Diff（`--dry-run`）**：先以 `--dry-run` 预览影响面、剩余资产数与 `expected_revision`，零写入副作用。
4. **乐观锁执行与写后回读**：去掉 `--dry-run` 并带 `--revision <n>` 执行；更新业务系统网站时 CLI 自动省略 `deployments` 字段，完整保留服务端记录的部署与 `verified_at`；写入成功后强制回读并确认 `"verified": true`。遇 `409 revision_conflict` 需重新读取后再次确认。
5. **复检验证（闭环）**：对原归属目标触发一次 `inspect-app-web` 巡检并 `--wait` 等终态，确认原告警项彻底消失。

## 3. 典型场景：删除废弃的 HTTP 探活站点

```bash
# 1. 可选：查看某次失败巡检中的具体失败检查项（提取 app.http.* 等）
doops monitor runs get --target <t> --id <run-id> --failed-only

# 2. 按 URL 反查归属业务系统、绑定目标与当前 revision（自动规范化大小写与尾斜杠）
doops asset system list --target <t> --url https://legacy.example.edu/

# 3. 预演移除单条网站（零写入，查看影响面）
doops asset system website-remove --target <t> --id <asset-id> --url https://legacy.example.edu/ --dry-run

# 4. 带乐观锁版本号正式摘除，自动保留同系统其余网站与部署并回读验证
doops asset system website-remove --target <t> --id <asset-id> --url https://legacy.example.edu/ --revision <n>

# 5. 触发一次 inspect-app-web 复检并等待终态，确认原告警清除
doops monitor runs trigger --target <t> --skill inspect-app-web --bound-target <cluster>/<instance> --wait
```

## 4. 命令速查

### 4.1 业务系统与网站入口（`doops asset system`）

- 列表/检索：`doops asset system list --target <t> [--url <url>] [--domain <host>] [--bound-target <cluster>/<instance>] [--q <keyword>]`
- 查看单个：`doops asset system get --target <t> --id <asset-id>`
- 新建系统：`doops asset system create --target <t> --id <asset-id> --name <name> --owner <owner> [--dry-run]`
- 新增网站：`doops asset system website-add --target <t> --id <asset-id> --name <name> --url <url> [--bound-target <cluster>/<instance>] [--dry-run]`
- 摘除网站：`doops asset system website-remove --target <t> --url <url> [--id <asset-id>] [--bound-target <cluster>/<instance>] [--revision <n>] [--delete-empty-system] [--dry-run]`
- 删除系统：`doops asset system delete --target <t> --id <asset-id> [--revision <n>] [--dry-run]`

### 4.2 资源目录（`doops asset catalog`）

支持 `--kind database|image|repository|plugin:<slug>:<key>`（`website` 已收敛至 `doops asset system`）：

- 列表：`doops asset catalog list --target <t> --kind database|image|repository [--bound-target <cluster>/<instance>] [--q <keyword>]`
- 新建：`doops asset catalog create --target <t> --kind database --name <name> --detail <k=v> [--bound-target <cluster>/<instance>] [--dry-run]`
- 更新：`doops asset catalog update --target <t> --kind database --id <id> [--name <name>] [--detail <k=v>] [--revision <n>] [--dry-run]`
- 删除：`doops asset catalog delete --target <t> --kind database --id <id> [--revision <n>] [--dry-run]`

### 4.3 机器台账（`doops machines`）

所有输出严格脱敏，仅返回非秘密元数据，不回显 SSH 账号密码：

- 列表：`doops machines --target <t> [--tag <tag>]`
- 详情：`doops machines get --target <t> --id <asset-id>`
- 更新：`doops machines update --target <t> --id <asset-id> [--name <name>] [--tag <tag>] [--revision <n>] [--dry-run]`
- 删除：`doops machines delete --target <t> --id <asset-id> [--dry-run]`
- 凭据绑定：`doops machines bind-credential --target <t> --id <asset-id> --credential-id <cid> [--dry-run]`；`doops machines unbind-credential --target <t> --id <asset-id> [--dry-run]`

### 4.4 监控与巡检（`doops monitor`）

- 监控概览：`doops monitor overview --target <t> [--range 1h|6h|24h|7d]`
- 巡检记录：`doops monitor runs list --target <t> [--status critical|warning|ok] [--bound-target <cluster>/<instance>]`
- 失败明细：`doops monitor runs get --target <t> --id <run-id> [--failed-only]`
- 触发复检：`doops monitor runs trigger --target <t> --skill <slug> --bound-target <cluster>/<instance> [--wait]`；或 `doops monitor runs trigger --target <t> --retest-run <run-id> [--wait]`
- 定时计划：`doops monitor schedule list --target <t>`；`doops monitor schedule export --target <t> [--id <id>] [--skill <slug>] [--out <file>]`；`doops monitor schedule apply --target <t> -f <file> [--dry-run]`；`doops monitor schedule toggle --target <t> --id <id> --enabled true|false [--dry-run]`；`doops monitor schedule delete --target <t> --id <id> [--dry-run]`
- 告警规则：`doops monitor rule list --target <t> --bound-target <cluster>/<instance>`；`doops monitor rule delete --target <t> --bound-target <cluster>/<instance> --type <type> --asset-id <id> --origin <origin> --metric <metric> [--dry-run]`

### 4.5 声明式定时计划 YAML（`MonitorSchedule`）

定时巡检计划支持以 Kubernetes 风格多文档 YAML（`---` 分隔）声明、导出与幂等导入，方便纳入 Git/CNB 版本库维护与环境一键部署（凭据仅引用 DoOps 凭据中心名称，严禁写入任何明文口令）：

```yaml
apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  id: sched-fw-15m                 # 可选（1-64 位字母数字及 ._-）；指定后按 ID 幂等 create/update
  name: 出口防火墙定时巡检
  description: 每 15 分钟经 DoOps 凭据中心只读采集防火墙态势
spec:
  enabled: true
  interval: 15m                    # 支持 60s..7d（如 5m / 15m / 1h / 24h / 1d），亦兼容 interval_seconds
  scope:
    mode: targets                  # all_online | targets | tags | ssh_machines
    targets:
      - ops/admin                  # 支持 cluster/instance 简写或 {cluster, instance} 对象
  skills:
    - inspect-app-web
  inputs:
    DEVICE_CREDENTIAL: ops-device-cred
    CPU_WARN: 75
```

- **导入与预览**：`doops monitor schedule apply --target <t> -f <file> [--dry-run]` 支持单文件、目录（按文件名排序读取 `*.yaml`/`*.yml`）、多个 `-f` 或 `-f -` 标准输入；按 `metadata.id`（未填时按唯一 `metadata.name`）计算 `create` / `update` / `unchanged` 差异，未变更项自动跳过，写入后执行回读确认，且绝不隐式删除未列出的计划。
- **导出与回环**：`doops monitor schedule export --target <t> [--id <id>] [--skill <slug>] [--out <file>]` 直接输出标准 `MonitorSchedule` YAML（自动省略与默认阈值一致的冗余项），可直接管道回传 `apply -f - --dry-run` 校验零漂移。

### 4.6 全量声明式 GitOps 同步（`doops export` / `doops diff` / `doops apply`）

除定时计划外，全部 DoOps 控制面配置均支持统一的 `apiVersion: doops.sh/v1alpha1` 声明式 YAML 纳管到项目私有 Git/CNB 仓库，并与线上 Gateway 双向同步：

| 依赖顺序 | `kind` | 默认导出文件 | 关键契约与安全边界 |
| :---: | :--- | :--- | :--- |
| 1 | `Credential` | `credentials.yaml` | **仅元数据与目标授权（零明文）**：声明 `metadata.name`、`spec.scope`、`spec.type`、`spec.grants[]`（含 `required_keys` 键名）；严禁任何口令/私钥/载荷字段（解析期即 fail-closed 拒收）。新环境 `apply` 创建元数据与授权后，若尚无 `active` 版本则返回 `credentials_needing_payload` 与 `doops credential configure` 引导命令，由操作员经 stdin 单独注入密文 |
| 2 | `Machine` | `machines.yaml` | 声明机器 `metadata.id`/`name`、硬件/地址/标签与 `spec.ssh`（**按凭据名 `credential` 绑定**，跨环境可移植，绝不硬编码环境专属 `cred_*` ID 或口令） |
| 3 | `BusinessSystem` | `systems.yaml` | 声明业务系统 `metadata.id`/`name`/`owner`/`active` 及 `websites[]`（含 `url`、`target`、`tags`），更新时保留服务端自动发现的 `deployments` 与 `verified_at` |
| 4 | `CatalogAsset` | `catalog.yaml` | 声明 `database`、`image`、`repository` 及已安装插件自声明的 `plugin:<slug>:<key>` 目录记录（`export` 自动从 `/v1/plugins` 发现全部插件目录 Schema） |
| 5 | `MonitorSchedule` | `schedules.yaml` | 复用 §4.5 规范，自动在凭据与机器就绪后执行幂等同步 |

常用 GitOps 同步命令（均不消费 `-session`，严格复用 Gateway 登录态，且绝不隐式删除或吊销未列出的线上资源）：

- **从线上导出整库配置到目录**：`doops export --target <t> --out-dir <dir>`（可选 `--kind credential,machine,system,catalog,schedule` 或 `--tag <tag>` 过滤，或 `--out <file>` 合并为单文件）
- **只读漂移检查（零写入）**：`doops diff --target <t> -f <dir>`
- **预览与拓扑序幂等同步**：`doops apply --target <t> -f <dir> [--dry-run]`

## 5. Web 控制台控制面 AI 处置闭环

控制台侧通过 Gateway 控制面接口 `POST /v1/control-plane/ai/plan` 与 `POST /v1/control-plane/ai/execute` 提供与上述 CLI 完全同源的闭环：

1. **Plan 阶段**：携带用户登录态与告警上下文（`FindingContext`），在 Gateway 侧使用平台或目标 `modelProvider` 解析意图，并经服务端只读反查确定精确资产、影响面、权限与最新 `expected_revision`（绝不写库）。
2. **Execute 阶段**：用户在 `<ControlPlanePlanCard>` 点击「确认执行」后，不再经过大模型，直接由 Gateway 白名单确定性执行器按当前用户登录态与 `expected_revision` 调用既有业务存储、写入 fail-closed 审计，并回读确认结果。
