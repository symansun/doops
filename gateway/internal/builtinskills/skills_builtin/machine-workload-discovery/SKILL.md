---
name: 机器部署分析与自动打标 Skill
description: 零 Token 只读挖掘机器上实际部署的数据库与版本、语言运行时（Java/Python/PHP/Node/Go 等）、Web/中间件与业务系统及版本，自动生成符合机器台账规范的 key=value 标签建议
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 机器部署分析与自动打标 Skill

## 目的与边界
- 查什么：这台机器上实际部署了什么——操作系统、数据库与数据存储、语言运行时、Web 服务器与中间件、业务系统与应用——并给出符合台账规范的标签建议（`suggested_tags[]`）。
- 不做什么：绝对只读、零凭据泄露。禁止读取 `.env`、`application.yml`、`wp-config.php`、`settings.py`、`config.php`、私钥或凭据文件；进程命令行与镜像地址中的敏感参数必须先脱敏。**不静默修改台账**：标签建议需管理员在控制台预览差异并确认后，经受审计的 `POST /v1/assets/machines`（`expected_revision` 乐观锁）写入。
- 版本无法确认时写 `unknown`，不得编造。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`（纯 Python 3 标准库）。附加提示词时可做「AI 深度业务系统语义识别」，只补充业务名、版本与角色标签。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_SCAN_CONTAINERS` | 布尔 | `true` | 扫描运行中容器 |
| `DOOPS_INPUT_SCAN_WEBROOTS` | 布尔 | `true` | 扫描站点与应用构建清单（`package.json` 只取 `name` / `version` 与顶层框架名，`composer.json`、`pyproject.toml`、Java `MANIFEST.MF` 同理） |
| `DOOPS_INPUT_INCLUDE_INSTALLED_RUNTIMES` | 布尔 | `false` | 额外盘点已安装但未常驻的运行时 |

标签规范（必须 100% 符合 Gateway `inventory_machine_tags` 校验）：小写、单条 ≤ 32 字符、最多 20 条、仅文字 / 数字 / `.` / `-` / `_` 与单个 `key=value`，不含凭据类敏感词。可用键：`role=<database|web|app|cache|mq|ai-gpu|k8s-node|monitor>`、`os=<发行版>-<版本>`、`db=<引擎>-<major.minor>`、`runtime=<语言>-<major.minor>`、`web=<服务器>-<major.minor>`、`mq=<broker>-<major.minor>`、`app=<名称>-<major.minor>`。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `discovery.python3` | 采集依赖 | 不出现 | — | — | 缺少 `python3` 记 `info`（`signal_class=coverage_gap`），`metrics[]` 为空 |
| `discovery.os` | 操作系统识别 | 恒为通过（读取 `/etc/os-release`） | — | — | 识别不到时 `detail` 回落 `platform.platform()` |
| `discovery.databases` | 数据库与数据存储识别 | 恒为通过，`detail` 列出名称与版本；0 个时写「未发现运行中数据库服务」 | — | — | — |
| `discovery.runtimes` | 语言运行时识别 | 恒为通过；0 个时提示可开启 `INCLUDE_INSTALLED_RUNTIMES` | — | — | — |
| `discovery.apps` | 业务系统与应用指纹 | 恒为通过；0 个时提示可用 AI 语义识别 | — | — | — |
| `discovery.tags_compliance` | 机器台账标签合规校验 | 全部推荐标签通过校验，可预览并同步 | — | — | — |
| `discovery.coverage_gaps` | 采集覆盖缺口 | 不出现 | — | — | 存在采集缺口时记 `info`（`signal_class=coverage_gap`），逐条写入 `detail` 与 `coverage_gaps[]`，整体 `status` 保持 `pass` |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `workloads_total` | 项 | 已识别部署项总数 | KPI、趋势 |
| `databases_detected` | 个 | 数据库与存储 | KPI、趋势 |
| `runtimes_detected` | 种 | 语言运行时 | KPI、趋势 |
| `apps_detected` | 个 | 业务系统 / 应用 | KPI、趋势 |
| `suggested_tags_count` | 个 | 推荐标签数 | KPI |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`charts[]`（部署组件分类分布）、`workloads[]`（`category`、`name`、`version`、`runtime_stack`、`run_mode`、`ports`、`evidence`、`status`）、`suggested_tags[]`、`sites[]`、`coverage_gaps[]`（对象数组：`module`、`reason`、`impact`）。

## 失败与降级
缺 `python3` 只输出 `discovery.python3`（`info/coverage_gap`）；任一来源读不到时写入 `coverage_gaps[]` 并让 `discovery.coverage_gaps` 为 `info/coverage_gap`（整体 `status=pass`），不把缺失当作「没有部署」也不产生误告警。

## 页面呈现
「部署与标签挖掘概览」KPI；「已部署数据库、运行时与业务系统清单」`workloads[]`；「挖掘标签建议（可直接同步台账）」`suggested_tags[]`；「部署组件分类分布」`charts[]`；「挖掘覆盖度与合规检查」`checks[]`；「部署组件数量变化趋势」（30 天）；「完整部署挖掘产物」。

## AI 分析规则
只在脚本已识别的 `workloads[]` 基础上补充语义；新增标签必须符合上述规范；不读取配置文件，不写台账。
