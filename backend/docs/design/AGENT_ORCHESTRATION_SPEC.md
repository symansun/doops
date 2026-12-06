# Agent 编排控制面 P0

## 目标

P0 记录平台管理员对 Agent 实例的期望状态、Skill 编排和用户分配。P0 不直接创建
Kubernetes Pod。后续 Provisioner 只消费这些记录，并通过受审计的 Helm/Deployment
流程实现资源落地。

## 资源模型

`agent_instances` 是 Agent 实例的期望状态记录，核心字段包括：

- `cluster` 和 `instance`，组成 Gateway target 的唯一身份。
- `namespace`，当前固定由平台策略校验为受控命名空间。
- `image_repository` 和 `image_digest`，digest 必须是完整的 `sha256:<64 hex>`。
- `skill_profile` 和 `skill_slugs`，只能使用注册的系统 Skill。
- `host_access` 固定为 false，宿主机访问需要后续审批型 profile。
- `kubeconfig_source` 固定为 `serviceAccount`。
- `status`，包括 `pending`、`provisioning`、`waiting_for_agent`、`verifying`、`ready`、
  `degraded`、`deleting`、`deleted` 和 `failed`。

请求通过 `request_id` 幂等。相同请求重试返回原记录，目标身份和名称冲突返回 409。

## 管理员 API

所有接口都要求平台管理员身份。

JSON 请求启用严格字段校验，未知字段直接返回 `400`。这样凭据字段不会被接口静默
吞掉，也不会进入后续编排记录。

```text
POST /v1/admin/agent-instances
GET  /v1/admin/agent-instances
GET  /v1/admin/agent-instances/{id}
POST /v1/admin/agent-instances/{id}/assignments
GET  /v1/admin/agent-instances/{id}/assignments
DELETE /v1/admin/agent-instances/{id}/assignments?user_id=<id>
POST /v1/admin/agent-instances/{id}/delete
GET  /v1/admin/agent-skill-catalog
```

`agent-skill-catalog` 返回当前代码注册的 profile 和 Skill allowlist，供控制台在创建
前展示可选项。它不是动态安装入口，Skill 变更必须经过代码审查、镜像构建和发布。

创建请求至少包含：

```json
{
  "request_id": "req-unique",
  "name": "tenant-a-agent-1",
  "tenant_id": "tenant-a",
  "cluster": "tenant-a",
  "instance": "agent-1",
  "namespace": "doops-agents",
  "gateway_url": "https://gateway.example.com",
  "image_repository": "registry.example.com/doops-agent",
  "image_digest": "sha256:<64-hex>",
  "skill_profile": "system-admin",
  "skill_slugs": ["k8s", "image-build", "security-baseline"],
  "kubeconfig_source": "serviceAccount"
}
```

禁止提交：

- 明文 enrollment token、Secret、kubeconfig、registry auth 或任何凭据字段。
- `host_access: true`。
- `cluster-admin` 或任意 RBAC 绑定。
- 浮动镜像 tag、`latest` 或缺少 digest 的镜像。
- 未注册的 Skill slug。

## 分配和回收

Agent 必须先进入 `ready` 才能分配给用户。分配接口写入编排记录，并复用现有
`user_id + cluster + instance` target grant。用户不获得 namespace 或 Kubernetes API 权限。

回收顺序是：

```text
撤销 assignment
-> 删除对应 target grant
-> status=deleting
-> 后续 Provisioner 撤销 enrollment 并删除 workload
```

P0 的 `delete` API 只撤销分配并将实例标记为 `deleting`。它不会假装已经删除 Pod，
也不会在 Gateway 内直接调用 Kubernetes API。Provisioner 失败后的实例允许进入清理流程
`failed -> deleting -> deleted`，已完成的 `deleted` 删除请求保持幂等。实例状态没有公开
管理员写接口，后续只由经过认证的 Provisioner 内部回写，避免人工把未验收的实例标成
`ready`。

## 后续 Provisioner 验收条件

Provisioner 将实例置为 `ready` 前必须回读：

- Agent Deployment/Pod Ready。
- Gateway WebSocket online。
- enrollment 已确认。
- `release_commit` 与镜像构建来源一致。
- 运行中的镜像 digest 等于期望 digest。
- Skill profile 中的 Skill 已成功挂载。

任何条件缺失都必须保留失败原因，不能切换到开放注册、旧 CLI、浮动镜像或其他
未授权执行路径。

## 禁止条件的闭环边界

编排和管理员 Skill 的禁止条件只限制未授权的直接动作，不把正常流程锁死。创建失败
必须允许 `failed -> deleting -> deleted` 清理，已删除实例的重复删除必须幂等。安全基线
和 CrowdSec Skill 默认只读，但用户明确要求变更并通过 `--apply` 授权时，实际修复、
回滚、重启和清理交回已有 DoOps 审计入口，变更后回读健康证据。禁止条件不能被用来
跳过已授权的发布、回滚或清理，也不能把 Skill 缺失工具解释为业务流程失败。
