---
name: 镜像与 Harbor 资产自动发现 Skill
description: 零 Token 只读自动发现集群与机群中的 Harbor 镜像仓库及容器运行镜像，按项目/镜像/版本采集 Tag、Digest、容量与 Trivy 漏洞摘要，并自动同步至镜像台账
entrypoint: scripts/inspect.sh
---

# 镜像与 Harbor 资产自动发现 Skill

## 执行形态与能力定位
- **脚本直跑（默认，零 Token）**：`scripts/inspect.sh` 基于纯 Python 3 标准库，自动探测目标可访问的 Harbor 实例（K8s 集群内 Harbor Service/Ingress、机器台账中的 Harbor 主机线索、以及台账已登记的 Harbor 源）和运行中工作负载镜像（Kubernetes Pod / Docker / nerdctl / Podman），并行采集 Harbor v2.0 API 的项目、镜像仓库、版本（Tag/Digest）、体积、推送时间与 Trivy 漏洞扫描摘要。
- **自动入账闭环**：每次手动执行或由 `monitor_schedules` 定时调度完成后，Gateway 自动将发现的 Harbor 仓库源、项目与镜像（含全部版本详情与运行工作负载关联）收敛写入平台「镜像台账」，并标记已下线的历史镜像。

## 发现与采集范围
1. **Harbor 实例自动发现**：
   - Kubernetes 集群内 `harbor-core` / `harbor` Service、Ingress（如 `registry.example.com`）与 `EXT_ENDPOINT` 配置；
   - DoOps 机器台账中命名或标签包含 `harbor` / `registry` 的独立主机（经 Gateway 只读元数据线索注入，探测 `/api/v2.0/systeminfo`）；
   - 已在镜像台账中登记的自定义 Harbor / OCI 仓库源。
2. **项目、镜像与版本采集（Harbor v2.0 API）**：
   - 遍历全部可见项目（公开项目及凭据授权的私有项目），按 `project` 汇总仓库数、公开属性与风险概览；
   - 遍历项目下全部镜像仓库，采集最新 Tag、Tag 总数、Artifact 数、拉取次数、总体积、推送时间、Trivy 漏洞统计（Critical / High / Medium / Low）及各版本明细（`tags[]`）。
3. **运行态镜像关联**：
   - 扫描 K8s Pod 及单机容器运行时正在使用的镜像与版本，自动与 Harbor 镜像台账交叉关联，直观标识每个镜像当前在集群中的运行工作负载及运行版本；同时收录集群引用的外部镜像仓库。

## 凭据与安全红线（严格遵守）
1. **绝对只读、零明文凭据**：严禁在参数、日志、输出、产物或台账中打印任何密码、Token、Basic Auth 头或 authfile 原文。
2. **统一复用 DoOps 托管凭据**：
   - 自动复用 Gateway 经私有通道下发至目标 Agent 的受管 `registry` 凭据（`/root/.docker/config.json`），按仓库主机匹配认证；
   - 可选绑定一个 DoOps 受管 `opaqueSecret` 凭据（经 `DOOPS_CRED_FILE_HARBOR_CREDENTIAL` 一次性 `0600` 临时文件读取，任务结束后立即覆零销毁）。

## 输出格式
输出简明 Markdown 总结并附结构化 JSON 代码块，包含 `target`、`status`、`summary`、`metrics`、`checks`、`charts`、`registries`、`projects`、`repositories`、`coverage_gaps`。
