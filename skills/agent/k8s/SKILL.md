---
name: k8s
description: 面向系统管理员只读审查 Kubernetes/Helm 状态、发布证据和安全基线，并通过 DoOps 受控入口管理 Helm release
triggers:
  keywords: [k8s, kubernetes, kubectl, pod, deployment, namespace, daemonset, ingress, helm, rollout]
  regex: "kubectl\\s+|k8s|kubernetes|helm\\s+|rollout"
phase: [analyze, translate, cleanup]
priority: 10
max_tokens: 800
requires: []
conflicts: []
---

只在上下文已明确 Kubernetes 时使用；“重启服务”不自动指向集群。安全基线、镜像供应链和
策略对象审查由 `security-baseline` Skill 补充，本 Skill 负责把结果映射到工作负载和 Helm
发布上下文。
沿用本次 Gateway target 对应的集群和运行时配置，资源名、namespace、release 从任务
或指定资产核对，不从示例补默认值。只读/方案任务到证据或方案结束，不进入发布。

## 前台 Bash 只读诊断（首选：原生只读 `kubectl`/`helm` + 聚合脚本）

```bash
/app/skills/k8s/scripts/cluster-overview [-n <ns>]
/app/skills/k8s/scripts/pod-logs -n <ns> <pod|deployment/name> [--grep <regex>] [--previous] [--tail 200]
/app/skills/k8s/scripts/workload-status -n <ns> deployment/<name>
/app/skills/k8s/scripts/release-status -n <ns> <release>
```

- **集群/GPU/工作负载全景首选 `cluster-overview`**：1 次调用即可返回节点（含 `nvidia.com/gpu` 容量与可分配数）、所有占卡 GPU Pod（含 Owner 与镜像）、异常 Pod 与 Helm release 索引，避免 30+ 轮盲查。
- **日常排查与运维优先使用原生 `kubectl` / `helm`**：`kubectl get/describe/logs/top/events/rollout/scale/delete` 与 `helm list/history/status/get values` 均可经 `Bash` + 管道高效执行；仅禁止导出 Secret 原始数据（`kubectl get secret -o yaml/json`）、`config view --raw` 与 `create token`，绝不输出明文密钥。
- `workload-status` **必须**传入 `-n <ns>` 且位置参数只接受 `deployment/<name>`、`statefulset/<name>`、`daemonset/<name>`（不支持单个 `pod/<name>`，也不要省略 `-n`）。返回期望、就绪和已更新副本数、模板镜像、所属 Pod 已报告的镜像及 imageID（去重后最多 20 项）。Deployment 按控制器 UID 经 ReplicaSet 找 Pod，其余两类按直接控制器 UID 归属。`pods` 单列终止中和已完成的 Pod，列出异常总数及最多 20 个样本。
- `warningEvents` 是同 namespace 当前工作负载、所属 ReplicaSet 和 Pod 的最近 10 条 Warning，按最近发生时间倒序，仅含对象名及类型、reason、次数和时间。需要读取工作负载并列出该 namespace 的 Pod、Event，Deployment 还需要列出 ReplicaSet。多次读取之间集群可能变化。
- `release-status` 调用 `helm history --max 5`，返回最新修订 `current` 与最多四条 `previous`，字段为 revision、status、chart、updated。输出省略 values、manifest、notes 和可能回显模板内容的 description。
- 每步通过固定的 `/app/doops-shell --argv` 执行。退出 0 表示读取完成，结合 JSON 判断运行状态。任一步读取失败即停止，stdout 无部分结果，stderr 保留脱敏原因并返回非零状态。遇到 `blocked_command` 时向上层报告规则和提示，结束本次诊断。

## 读状态：开源只读 K8s MCP（`mcp_k8s_*`，首选结构化入口）与兼容 `mcp_doops_k8s_read`

当目标会话提供 `mcp_k8s_*`（由开源 Red Hat `containers/kubernetes-mcp-server` 以 `read_only=true` + 禁读 `Secret`/`ServiceAccount` 提供）时，优先直接调用其专用只读工具：
- Pod 与日志：`mcp_k8s_pods_list`、`mcp_k8s_pods_list_in_namespace`、`mcp_k8s_pods_get`、`mcp_k8s_pods_log`、`mcp_k8s_pods_top`
- 节点、事件与任意资源/CRD：`mcp_k8s_nodes_top`、`mcp_k8s_nodes_stats_summary`、`mcp_k8s_events_list`、`mcp_k8s_namespaces_list`、`mcp_k8s_resources_list`、`mcp_k8s_resources_get`
- Helm 列表：`mcp_k8s_helm_list`

如需 `configmap-keys`、`helm-values`（仅键路径）或在旧版 Agent 上兼容只读，可使用 `mcp_doops_k8s_read`：

| 操作 | 必填 | 例子 |
|---|---|---|
| `get` | `kind` | `kind=pods namespace=apps output=wide`；单个对象加 `name`；`selector=app=api`；`all_namespaces=true`；`output=json`；简单字段提取才用 `output=jsonpath={.items[*].metadata.name}` |
| `describe` | `kind`、`name` | `kind=deployment name=api namespace=apps` |
| `logs` | `resource` | `resource=deployment/api namespace=apps tail=200`；崩溃前日志加 `previous=true`；`since=10m` |
| `events` | — | 整个 namespace 省略 `resource`；只看一个对象用 `resource=pod/<name>` |
| `top` | `kind` | `kind=pods namespace=apps` |
| `rollout-status` | `resource` | `resource=deployment/api namespace=apps` |
| `helm-history` / `helm-status` | `name`、`namespace` | `name=<release>`；可读 history 记录回滚目标。status 只给修订、状态和时间，不给 values/manifest/notes |
| `helm-list` | — | `namespace=<ns>` 或 `all_namespaces=true` |
| `helm-values` | `name`、`namespace` | 只返回 key 路径，看 chart 支持哪些配置 |
| `configmap-keys` | — | `namespace=apps` 或 `all_namespaces=true`；可加 `name`、`selector`。只返回 ConfigMap 的键名，不返回值；不要对 ConfigMap 用 `describe` 或 `output=json` |

namespaced 资源显式带 `namespace`，授权的跨 namespace 查询用 `all_namespaces=true`（与 `namespace` 互斥，不要同时传）；
`nodes` 这类集群级资源不带虚假 namespace。kind 用 kubectl 小写名。
**`output` 规范**：筛选异常 Pod/状态列表时优先用 `output=wide` 或 `output=json`（避免在 `output=jsonpath=...` 中手写 `[?(!=...)]`、`range` 嵌套引号等易报错表达式，`jsonpath` 仅用于提取简单确定字段路径）。
Secret、ServiceAccount 不开放读取。

## 常见故障只读排查顺序

| 现象 | 标准排查顺序（只读） | 常见根因 |
|---|---|---|
| `CrashLoopBackOff` / 频繁重启 | 1. `logs` 加 `previous=true tail=200` 看崩溃前日志 → 2. `describe` 核对 `Last State`、`Exit Code` 与探针配置 | 进程异常退出、启动依赖不通、Liveness 探针过短或失败 |
| `OOMKilled` (`Exit 137`) | 1. `describe` 核对 `limits.memory` → 2. `top kind=pods` 查当前内存 → 3. Java 应用转 `java-ops` 核对 JVM 堆占比 | 容器内存 limit 偏小、应用内存泄漏或堆上限未留出堆外余量 |
| `Pending` | 1. `describe` 看 `Events`（`FailedScheduling`）→ 2. 查 `nodes`、`pvc` 状态 | CPU/内存/GPU 不足、污点/亲和性不匹配、PVC 未绑定 |
| `ImagePullBackOff` | 1. `describe` 看 `Events` 具体拉取报错 → 2. 核对镜像名/tag 与 `imagePullSecrets` 引用名（不读 Secret 值） | 镜像 tag 不存在、私有仓库凭据未绑定或过期、节点网络不通 |
| Service / Ingress 502/503/超时 | 1. `get kind=endpoints` / `endpointslices` 核对后端是否为空 → 2. 核对 Service `selector`/`targetPort` 与 Pod 标签/监听端口 → 3. 查 Ingress Controller 日志 | Pod 未 Ready 被摘流、selector/端口不匹配、上游超时 |

## 发布：`mcp_doops_helm`

- `ask --apply` 已传递变更授权，沿用目标和范围，不增加 Helm 字段或逐对象重复确认。
  用户明确给出的原生 Helm 命令也可由上层经 `doops exec` 执行，保留其独立终态和审计。
- `upgrade-install`：`release`、`namespace`、`chart`（HTTPS `.tgz`，或 `asset_source=workspace`
  时的 session 相对路径）；可选 `value_files`、`set_strings`、`timeout`、`atomic`、
  `take_ownership`。values 合并沿用 Helm 原生语义；`set_strings` 的字符串使用
  `--set-string`，数字和布尔保留原生类型并使用 `--set-json` 传给 Helm。
- `rollback`：`release`、`namespace`、`revision`；`uninstall`：`release`、`namespace`。
- upgrade-install 直接执行原生 Helm `--wait`，随后核对 release status=deployed，
  且 revision/description 属于本次执行。没有额外 server dry-run、manifest 类型白名单、
  镜像策略或工作负载/Ingress 二次验收。
- 仅含 NetworkPolicy、ConfigMap、Ingress 或其它合法资源的 Chart 照常发布，
  不要求存在 workload、镜像、CI 成功记录或业务健康证明。
- `atomic=true` 和 `take_ownership=true` 按任务明确的回滚与接管要求选用，默认不启用；Helm 的 ownership、
  schema、Kubernetes API、等待超时和下载/认证错误如实返回，不通过改标签或关闭校验掩盖。
- 失败返回 `错误码: 原因`：
  - `helm_mutation_failed`：原生 Helm 执行失败，保留脱敏后的实际原因。
  - `helm_mutation_invalid_result`：缺少可归属本次执行的结果。
  - `helm_verification_failed`：release 状态、revision 或 description 不符合本次执行。
  - `helm_interrupted`：调用预算耗尽，保留实际 release 状态和中断原因。
- 按任务另行做适用的 rollout、日志、健康与功能检查；分别报告 Helm 发布和业务验收结果，
  不把 release 成功说成全业务健康，也不把额外验收作为所有 Chart 的发布门禁。
- 保留错误回执和可信证明；RPC 断连、取消 ACK 或缺少终态按 `outcome_unknown` 处理，
  不自动重放变更，不吞退出码，不借用其它调用的成功。
- 失败后先读相关状态和配置，在已有授权内修复根因并继续验证；同一目标的明确失败可
  由后续同意图成功纠正，保留两次回执并反馈修复过程。不能只报告错误或要求用户重做检查。

## 日常运维变更

当已授权用户在对话中明确要求执行 K8s 运维操作（如重启工作负载 `kubectl rollout restart`、扩缩容 `kubectl scale`、清理卡死 Pod `kubectl delete pod`、节点 `cordon/uncordon` 等）时，先核对目标对象与影响范围，直接执行并回读验证结果，不推诿让用户手工执行；纯排查提问时只读不改。Helm Chart 正式发布/回滚/卸载走 `mcp_doops_helm`。

## Helm 与发布前审查

发布前读取 Chart 的 `Chart.yaml`、`values.yaml`、schema、依赖和模板渲染结果。使用精确
release、namespace、chart 来源和镜像 digest，不从示例推断环境。检查：

- `helm lint`、`helm template` 和 schema 校验是否成功。
- Deployment、StatefulSet、DaemonSet、Service、Ingress、PVC、RBAC 和 NetworkPolicy
  是否符合任务范围。
- Pod 安全上下文、资源 requests/limits、探针、滚动策略和 Service selector 是否完整。
- 镜像是否为精确 digest，是否存在 `:latest`、未绑定 registry 或隐式仓库。
- 变更前是否能读到当前 Helm revision，失败后是否有明确 rollback revision。

模板渲染失败、schema 缺失或依赖无法解析时保留根因，不通过删除校验、改用旧 chart、
关闭 TLS 或模糊匹配来继续发布。
