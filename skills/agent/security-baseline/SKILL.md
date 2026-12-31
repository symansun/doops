---
name: security-baseline
description: 面向系统管理员的 Kubernetes 安全基线、镜像供应链与策略引擎只读审查（仅 K8s；Linux 主机安全走 host-security，Web 暴露面走 dosecurity）
triggers:
  keywords: [安全基线, Kubernetes 安全, Pod Security, Trivy, SBOM, SLSA, OPA, Gatekeeper, Kyverno, 镜像签名]
  regex: "Pod\\s+Security|Trivy|SBOM|SLSA|OPA|Gatekeeper|Kyverno|K8s.*安全基线"
phase: [analyze, translate, cleanup]
priority: 8
max_tokens: 1400
requires: []
conflicts: []
---

本 Skill 只服务系统管理员的 **Kubernetes 安全基线与镜像供应链** 只读审查，结论必须来自实际工具输出。
这些限制只约束本 Skill 的直接动作，不把正常发布、回滚、配置修复或实例清理变成额外门禁。用户明确要求变更且上层已授予 `--apply` 时，按实际领域入口交回 `mcp_doops_helm` 或 DoOps 受审计执行路径，并继续回读结果。

## 适用边界与非 K8s 降级

- **仅覆盖 Kubernetes 集群安全基线**（Pod Security、工作负载安全上下文、镜像供应链、OPA/Gatekeeper/Kyverno）。
  - Linux 主机安全基线（SSH、进程、后门、补丁）走 `host-security`；
  - 网站/Actuator 暴露面与跨主机纵深审计走 `dosecurity` / `dosecurity-surface`；
  - CrowdSec 防御运营走 `crowdsec-admin`；容器镜像构建配置走 `image-build`。
- **非 Kubernetes 目标降级**：当目标接入模式为 `linux` / `docker`（`kubernetes_available=false`）时，不得伪造 K8s 检查通过——将 K8s 基线项写入 `coverage_gaps`（说明当前目标非 Kubernetes 集群），并按需转由 `host-security` 完成宿主机安全核查。

## 检查边界

- Kubernetes 查询统一使用开源只读 `mcp_k8s_*`、`/app/skills/k8s/scripts/*`（如 `cluster-overview`、`workload-status`、`release-status`）或带 `--request-timeout=10s` 的只读 `kubectl`；查找当前用户授权范围内的集群、镜像、业务系统或凭据元数据时先调用 `mcp_doops_inventory_search`。
- 读取 Pod / Deployment / StatefulSet / DaemonSet 配置时，**仅投影** `metadata`、`spec.securityContext`、`hostNetwork`/`hostPID`/`hostIPC`、`volumes[].hostPath` 与 `containers[].{name,image,securityContext}`，**严禁整对象 `-o yaml/json` 导出或打印 `containers[].env[].value`、`args[]`、Secret、ServiceAccount token、ConfigMap 值、kubeconfig 或本地凭据**。
- 本 Skill 不直接执行 `kubectl apply/delete/patch/exec`、Helm 变更、镜像推送、签名、证明生成或策略发布。授权变更交回已有 DoOps 入口，不因此阻塞同一任务的正常流程。
- Trivy、Syft、Cosign、SLSA、OPA、Gatekeeper 和 Kyverno 缺失时必须写入 `coverage_gaps`（Agent 默认基础镜像含 `skopeo` 但不含上述第三方扫描器），不得把缺失解释成通过。

## Kubernetes 基线

至少检查以下项目，并保留 namespace、kind、name、container、image digest 等非秘密证据：

1. Namespace 是否声明 Pod Security Admission 的 `enforce`、`audit` 和 `warn` 标签。
2. Pod 是否启用 `privileged`、`hostNetwork`、`hostPID`、`hostIPC` 或 `hostPath`。
3. 容器是否声明 `runAsNonRoot`、`allowPrivilegeEscalation: false`、`readOnlyRootFilesystem` 和 `capabilities.drop`。
4. 镜像是否使用不可变 digest，是否出现 `:latest` 或未固定 tag（需要检查远端镜像元数据时，优先使用已安装且受控凭据授权的只读 `skopeo inspect`）。
5. Kyverno `ClusterPolicy`、Gatekeeper `ConstraintTemplate`/`Constraint` 是否存在且状态可读。

缺少某项 API、CRD、metrics-server 或权限时单独记录缺口，不能用空列表代替证据。

## 镜像与供应链

- Trivy 负责漏洞、配置和 Secret 检查；执行扫描前必须有明确镜像引用和扫描范围，缺失工具时记录 `coverage_gaps`。
- SBOM 只接受可验证的 SPDX 或 CycloneDX 产物，并记录生成工具版本、源镜像 digest 和产物摘要。
- SLSA 只接受可验证的 provenance 及其 builder、source commit、subject digest，不以 tag 或 CI 日志尾部代替。
- Cosign 或等效签名验证必须绑定精确 digest，失败时报告失败原因。
- 不从公开 Registry 拉取未授权镜像，不把 registry 凭据写入参数、日志或报告。

## OPA / Gatekeeper / Kyverno

只读检查策略对象、状态、审计结果和 admission 事件。策略变更必须交给受审计的 Helm/Kubernetes 入口，并先生成计划、影响范围和回滚步骤。

## 输出要求

- 普通交互对话输出清晰中文 Markdown；仅在自动化巡检或显式 `response_format=json` 时输出结构化 JSON。
- 结构化契约字段为 `status`、`checks`、`coverage_gaps`、`evidence`、`recommended_actions`：
  - `status` 仅允许标准枚举值 `pass` | `warning` | `critical` | `error`（禁止使用非契约值 `unknown`）；
  - 无法检查或工具/权限缺失的项目一律写入结构化 `coverage_gaps`（`{"module", "reason", "impact"}`），并将对应检查项或整体状态降级为 `warning`（若全部检查不可执行则报 `error`），绝不使用「安全」「通过」作为缺少证据时的结论；
  - 每条发现标明证据时间（`+08:00`）和对象范围。
