# 业务发布与 Agent 升级决策卡

> 完整参数见 `doops ask -h`、`doops upgrade -h` 与 `doops guide release|upgrade`。

## 1. 业务发布（`ask --apply` 与 `--application-plan`）

- **入口选择**：
  - 明确的原生 `kubectl`/`helm` 命令 → 走 `doops exec`（保留原生退出码与审计）。
  - 自然语言发布/首次适配 → `doops -session <s> ask --target <t> --apply [--credential <name>] --msg '<facts>'`（`--msg` 写明 target、release、namespace、Chart 与验收标准；多凭据重复传 `--credential`）。
  - 已审核 JSON 计划 → `doops -session <s> ask --target <t> --apply --application-plan plan.json [--credential <name>]`（UTF-8 JSON 对象，≤64000 B，仅含受管凭据名，与 `--msg`/位置参数/`--model`/`--database-ref`/`--repo-ref` 互斥）。
- **前置与回读**：
  - 发布前可用 `doops k8s --target <t> helm history <release> -n <ns>` 记录回滚基线（非门禁）。
  - 收到回执后必须用 `doops k8s`/`exec` 回读 release 修订号、Pod 就绪态与镜像；模型摘要不构成证据，Helm 成功不等于全业务健康。
- **出错处理**：先回读回执、事件与 release 状态，在既有授权内修根因并复验原目标；不偷换 release/Chart，不原样重试同一错误；遇 `execution_outcome_unknown` 立即停重放并核对现状。
- **容器内自装红线**：未经用户确认禁在 Agent 容器内装包或起常驻业务；临时测试须先确认用途、告知 Agent 升级会清空容器本地数据，并引导正式业务采用 K8s 独立命名空间 Helm/Deployment + PVC 或独立主机 Docker Compose / systemd。

## 2. Agent 自身升级（单机与舰队批量）

- **核心不变量**：Agent 不能自替换承载它的 workload；升级由独立控制器（K8s Job 或 Docker 兄弟容器）执行，自动完成「备份 → 新实例就绪与 `release_commit` 核验 → 失败自动回滚」。
- **单目标升级**：先 `--dry-run` 预览（不验证远端挂载/权限），确认后正式执行；优先不可变 `repo@sha256:<digest>`；回滚用 `--rollback`。缺 `upgradeAudit v1` 的旧 Agent 会被拒绝，须经独立控制器或外部宿主机脚本处理。
- **舰队批量（管理员）**：`upgrade status` → `upgrade release add` → `upgrade policy set` → `upgrade rollout create --wait`；异常用 `upgrade rollout rollback`。
- **Gateway 自身**：不经 `doops upgrade` 或 target 通道发布自身。
