---
name: image-registry-discovery
description: 零 Token 只读自动发现集群与机群中的 Harbor 镜像仓库及容器运行镜像，按项目/镜像/版本采集 Tag、Digest、容量与 Trivy 漏洞摘要，并自动同步至镜像台账
entrypoint: scripts/inspect.sh
exec_mode: script
---

# 镜像与 Harbor 资产自动发现 Skill

## 目的与边界
- 查什么：目标可访问的 Harbor 实例（K8s 内 `harbor-core` / `harbor` Service 与 Ingress、机器台账里名称或标签含 `harbor` / `registry` 的主机、镜像台账已登记的源）的项目、镜像仓库、版本（Tag / Digest / 体积 / 推送时间）与 Trivy 漏洞摘要；以及运行中容器（Kubernetes Pod / Docker / nerdctl / Podman）正在使用的镜像。
- 不做什么：绝对只读、零明文凭据——不在参数、日志、输出、产物或台账中出现密码、Token、Basic Auth 头或 authfile 原文。仅复用 Gateway 下发的受管 `registry` 凭据（`/root/.docker/config.json`，按仓库主机匹配）与可选受管 `opaqueSecret`（经一次性 `0600` 临时文件读取，任务结束后销毁）。
- 入账：每次运行完成后 Gateway 把发现的仓库源、项目与镜像收敛写入「镜像台账」，并标记已下线的历史镜像。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`，纯 Python 3 标准库，零 Token。

| 输入 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `DOOPS_INPUT_SCAN_HARBOR` | 布尔 | `true` | 扫描 Harbor 仓库 |
| `DOOPS_INPUT_SCAN_RUNTIME` | 布尔 | `true` | 扫描运行态容器镜像 |
| `DOOPS_INPUT_MAX_TAGS_PER_REPO` | 整数 | `10` | 单个镜像仓库采集的版本数上限，范围 1–50 |
| `DOOPS_INPUT_HARBOR_CREDENTIAL` | 受管凭据 | 空 | 可选 `opaqueSecret` 凭据（须包含 `username`、`password` 及绑定的 `registry`/`host`，仅对匹配主机走 HTTPS 发送 Basic Auth） |

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `image.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `harbor.<源>` | Harbor 扫描 | 项目与仓库读取成功 | 托管凭据认证返回 401 已降级为仅扫描公开项目；或单源仓库数达到上限被截断 | Harbor 端点不可达，或拉取项目列表失败 | `<源>` 为仓库源的主机标识，如 `harbor.registry.example.edu` |
| `runtime.images` | 集群/容器运行镜像发现 | 开启 `SCAN_RUNTIME` 时恒为通过，值为「N 容器引用」 | — | — | 关闭 `SCAN_RUNTIME` 时不出现 |
| `image.discovery` | 镜像源自动发现 | 不出现 | 既没发现 Harbor 也没发现运行镜像（值「未发现」，并写入 `coverage_gaps`） | — | 可在镜像台账手动登记 Harbor 源后重试 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `image_registries_total` | count | Harbor 源数量 | KPI |
| `image_projects_total` | count | 项目数量 | KPI |
| `image_repositories_total` | count | 镜像仓库数量 | KPI、趋势 |
| `image_tags_total` | count | 镜像版本数量 | KPI、趋势 |
| `image_running_repos_total` | count | 有运行实例的仓库数量 | KPI |
| `image_vuln_high_total` | count | 高危与严重漏洞总数（> 0 告警） | KPI、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`charts[]`、`registries[]`、`projects[]`、`repositories[]`（含 `tags[]` 明细与 Critical / High / Medium / Low 漏洞统计）、`coverage_gaps[]`。

## 失败与降级
缺 `python3` 只输出 `image.python3`；Harbor 认证失败降级为公开项目并在 `harbor.<源>` 说明；没有任何镜像源时输出 `image.discovery`（`warning`），不输出 0 值趋势。

## 页面呈现
「镜像与 Harbor 资产概览」KPI；「Harbor 项目概览」`projects[]`；「镜像仓库清单」`repositories[]`；「发现与扫描核查明细」`checks[]`；「镜像资产与高危漏洞趋势」（30 天）；「原始发现报告」。

## AI 分析规则
只引用 `repositories[]` 的版本与漏洞统计；按高危数量排序给出治理优先级；不拉取或推送镜像，不修改仓库。
