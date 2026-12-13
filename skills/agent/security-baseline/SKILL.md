---
name: security-baseline
description: 面向系统管理员的 Kubernetes 安全基线、镜像供应链工具和策略引擎只读审查
triggers:
  keywords: [安全基线, Kubernetes 安全, Pod Security, Trivy, SBOM, SLSA, OPA, Gatekeeper, Kyverno, 镜像签名]
  regex: "Pod\\s+Security|Trivy|SBOM|SLSA|OPA|Gatekeeper|Kyverno|安全基线"
phase: [analyze, translate, cleanup]
priority: 8
max_tokens: 1400
requires: []
conflicts: []
---

本 Skill 只服务系统管理员的安全审查。默认只读，结论必须来自实际工具输出。
这些限制只约束本 Skill 的直接动作，不把正常发布、回滚、配置修复或实例清理变成
额外门禁。用户明确要求变更且上层已授予 `--apply` 时，按实际领域入口交回
`mcp_doops_helm` 或 DoOps 受审计执行路径，并继续回读结果。

## 检查边界

- Kubernetes 查询统一使用开源只读 `mcp_k8s_*`、本 Skill 的只读巡检脚本或只读 `kubectl`（禁止导出 Secret 明文）；查找当前用户授权范围内的集群、镜像、业务系统或凭据元数据时先调用 `mcp_doops_inventory_search`。
- 边界分工：本 Skill 专注 Kubernetes 集群安全基线、Pod Security、镜像供应链（Trivy/SBOM/SLSA）与策略引擎（OPA/Gatekeeper/Kyverno）；网站外部暴露面与低速授权安全评估走 `dosecurity` Skill。
- 只读取 Namespace 标签、Pod/工作负载安全上下文、策略对象和工具版本。
- 不读取 Secret、ServiceAccount token、ConfigMap 值、环境变量值、kubeconfig 或本地凭据。
- 本 Skill 不直接执行 `kubectl apply/delete/patch/exec`、Helm 变更、镜像推送、签名、
  证明生成或策略发布。授权变更交回已有 DoOps 入口，不因此阻塞同一任务的正常流程。
- Trivy、Syft、Cosign、SLSA、OPA 和 Kyverno 缺失时记录 `coverage_gaps`，不得把缺失解释成通过。

## Kubernetes 基线

至少检查以下项目，并保留 namespace、kind、name、container、image digest 等非秘密证据：

1. Namespace 是否声明 Pod Security Admission 的 `enforce`、`audit` 和 `warn` 标签。
2. Pod 是否启用 privileged、hostNetwork、hostPID、hostIPC 或 hostPath。
3. 容器是否声明 `runAsNonRoot`、`allowPrivilegeEscalation: false`、`readOnlyRootFilesystem` 和 capabilities drop。
4. 镜像是否使用不可变 digest，是否出现 `:latest` 或未固定 tag。
5. Kyverno ClusterPolicy、Gatekeeper ConstraintTemplate/Constraint 是否存在且状态可读。

缺少某项 API、CRD、metrics-server 或权限时单独记录缺口，不能用空列表代替证据。

## 镜像与供应链

- Trivy 负责漏洞、配置和 Secret 检查。执行扫描前必须有明确镜像引用和扫描范围。
- SBOM 只接受可验证的 SPDX 或 CycloneDX 产物，并记录生成工具版本、源镜像 digest 和产物摘要。
- SLSA 只接受可验证的 provenance 及其 builder、source commit、subject digest，不以 tag 或 CI 日志尾部代替。
- Cosign 或等效签名验证必须绑定精确 digest，失败时报告失败原因。
- 不从公开 Registry 拉取未授权镜像，不把 registry 凭据写入参数、日志或报告。

## OPA / Gatekeeper / Kyverno

只读检查策略对象、状态、审计结果和 admission 事件。策略变更必须交给受审计的 Helm/Kubernetes 入口，并先生成计划、影响范围和回滚步骤。

## 输出要求

报告必须包含 `status`、`checks`、`coverage_gaps`、`evidence`、`recommended_actions`。每条发现标明证据时间和对象范围。无法检查的项目使用 `unknown` 或 `warning`，不使用“安全”“通过”作为缺少证据时的结论。
