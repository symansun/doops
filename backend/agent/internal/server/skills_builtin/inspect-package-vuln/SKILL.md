---
name: 主机软件包与补丁基线巡检 Skill
description: 只读盘点核心安全软件包版本、本地缓存待升级补丁数与重启需求
entrypoint: scripts/inspect.sh
---

# 主机软件包与补丁基线巡检 Skill

## 目的与边界
- 查什么：核心组件（`openssl`、`openssh-server`、`openssh-client`、`curl`、`sudo`、`nginx`、`ca-certificates`、`bash`）的已装版本、本地缓存里可升级的包数量、是否存在等待重启生效的补丁。
- 不做什么：严格只读；**不执行 `apt update`**，不安装、不升级；不联网刷新索引，不做 CVE 比对（待升级数只反映本地缓存，可能滞后）。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，自动识别 `dpkg-query` / `rpm` / `apk`。无输入参数。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `pkg.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `pkg.inventory` | 核心组件盘点 | 识别到包管理器 | 包管理器未知 | — | 不输出 `packages[]` |
| `pkg.upgradable` | 待升级包 | 本地缓存待升级数 = 0 | 待升级数 > 0，或包管理器无法查询待升级数 | — | `rpm` / `apk` 无查询能力时 `warning`，指标 `upgradable_packages` 不输出 |
| `pkg.reboot` | 补丁重启需求 | `/var/run/reboot-required` 不存在 | 存在 | — | — |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `key_packages_tracked` | 个 | 已盘点的核心组件数 | KPI、趋势 |
| `upgradable_packages` | 个 | 本地待升级包数（≥ 1 告警） | KPI、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`kernel`、`package_manager`、`reboot_required`、`metrics[]`、`checks[]`、`packages[]`（`package`、`version`、`manager`）。

## 失败与降级
缺 `python3` 只输出 `pkg.python3`；无法查询待升级数时不输出 `upgradable_packages`，不补 0。

## 页面呈现
「软件包与补丁指标」KPI；「核心组件版本清单」`packages[]`；「包清单与重启检查」`checks[]`；「待升级包趋势」；「完整补丁基线报告」。

## AI 分析规则
只依据 `packages[]` 与待升级数评估优先级；强调数据来自本地缓存；分批升级建议只给计划，禁止直接执行升级或重启。
