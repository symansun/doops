---
name: 备份健康与 RPO 新鲜度巡检 Skill
description: 只读核查主机本地备份目录、最近备份文件 RPO 时效、文件非空与归档完整性（及可选 Velero 集群备份状态），防范“有备份脚本但实际已失效”的静默风险
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 备份健康与 RPO 新鲜度巡检 Skill

## 目的与边界
- 查什么：主机本地常见备份目录（或用户指定目录 `DOOPS_INPUT_BACKUP_DIRS`）下的最新备份文件时间（RPO 新鲜度）、文件非空大小、压缩归档完整性（gzip/tar/zip 头校验），以及可选的 Kubernetes Velero 备份状态。
- 不做什么：严格只读；不删除、不修改、不解压写入任何备份文件；不读取备份内容中的业务数据或数据库口令；不连接外部对象存储写入数据。

## 执行方式与输入
- 通道 `script`：目标 Agent 经受审计的 `doops_shell` 执行 `scripts/inspect.sh`，采集阶段不依赖模型。
- AI 深度诊断：附加提示词时先运行脚本取真实数据，再结合备份策略给出恢复演练建议。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_BACKUP_DIRS` | 字符串（逗号分隔路径） | `/var/backups,/data/backups,/opt/backups,/backup` | 待扫描的备份根目录列表 |
| `DOOPS_INPUT_RPO_WARN_HOURS` | 数字（小时） | `26` | 最新备份超过该小时数触发 `warning` |
| `DOOPS_INPUT_RPO_CRIT_HOURS` | 数字（小时） | `72` | 最新备份超过该小时数触发 `critical` |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `backup.discovery` | 备份目录发现 | 至少发现 1 个存在且包含备份文件的目录 | 候选目录均不存在或为空（可能仅使用外部云备份） | — | 说明已检查的候选路径，不编造 0 小时 |
| `backup.rpo_freshness` | 最新备份 RPO 新鲜度 | 最新备份年龄 < 26 小时 | ≥ 26 小时且 < 72 小时 | ≥ 72 小时 | 无备份文件时不输出 `backup_age_hours` |
| `backup.size_sanity` | 最新备份体积校验 | 最新备份文件 > 0 字节 | — | 最新备份为空文件（0 字节）或 < 100 字节异常截断 | 无备份文件时跳过 |
| `backup.integrity` | 归档完整性快速校验 | `.gz`/`.tgz`/`.tar`/`.zip` 归档头与校验通过（或纯 `.sql`/`.dump` 非空） | 非归档扩展名无法校验完整头 | 归档损坏或测试失败 | 标注未覆盖类型 |
| `backup.velero` | Velero 集群备份（可选） | 检测到 Velero 且最近备份 `Completed` | 最近备份 `PartiallyFailed` | 最近备份 `Failed` | 未安装 Velero 时不出现该项 |

## 指标
只有真实采到数值时才输出；采不到就**不输出该 key**，禁止补 0 或编造。

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `backup_age_hours` | h | 最新备份距今时长（RPO 实测值） | KPI（≥ 26 告警、≥ 72 严重）、趋势 |
| `backup_file_count` | 个 | 扫描目录中有效备份文件总数 | KPI |
| `backup_latest_size_mb` | MB | 最新备份文件大小 | KPI |

## 输出契约
先输出简明 Markdown 总结，再输出**一个** ```json 代码块，包含：`target`、`status`（仅 `pass|warning|critical`）、`summary`、`collected_at`、`metrics[]`（`key/label/value/unit/status`）、`checks[]`（`id/name/category/status/value/detail`）、`findings[]`（每条带 `severity`、`title`、`asset`、`evidence`）。

## 失败与降级
- 未检测到本地备份目录或目录为空：`backup.discovery` 返回 `warning`，明确列出已检查目录与建议配置 `DOOPS_INPUT_BACKUP_DIRS`，`metrics[]` 留空，**严禁伪造 `backup_age_hours=0` 静默通过**。
- 缺少 `python3`：降级输出 `runtime.python3`（`warning`），`metrics[]` 留空。

## 页面呈现
「备份健康指标」KPI：`backup_age_hours`、`backup_file_count`、`backup_latest_size_mb`；「异常与风险归因」`findings[]`；「备份巡检明细」`checks[]`；「完整备份巡检报告」。

## AI 分析规则
仅引用脚本返回的真实文件路径、时间戳与大小；严禁输出备份正文或凭据；发现 RPO 超时或 0 字节文件时，优先建议检查定时备份任务日志与磁盘剩余空间。
