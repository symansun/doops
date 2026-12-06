# 系统管理员 Skill 安全审查记录

本文记录进入 DoOps 系统管理员 Skill 集合前的外部来源审查结果。外部 Skill 不原样覆盖 DoOps 运行时约束，代码和命令必须经过本地审查后才可进入 `skills/agent` 或 `backend/agent/internal/server/skills_builtin`。

## 纳入规则

- 固定来源仓库和完整 commit，优先 Apache-2.0、MIT 或项目明确兼容的许可证。
- 读取边界必须排除 Secret、token、cookie、private key、kubeconfig、环境变量密钥和数据库凭据。
- 只读检查必须允许能力缺失并如实记录 `coverage_gaps`，不能用空结果或 fallback 冒充通过。
- 写操作只能生成计划，或进入 DoOps 已有的 Gateway、Helm、Kubernetes、Web、DoSql 受审计入口。
- 镜像、Registry、策略和主机防护操作必须使用精确对象或 digest，禁止 `latest`、模糊 selector 和未授权远程下载。
- 每个 Skill 必须有成功、缺权限、缺工具、目标错误和输出脱敏验证。

## 已审查来源

| 来源 | 审查 commit | 许可证 | 吸收范围 | 拒绝范围 |
|---|---|---|---|---|
| `k8s-servant/k8s-skills` | `3cdf09eff620fc763b6c7851039e40a254fd7af9` | Apache-2.0 | Kubernetes/Helm 诊断顺序、事件和回滚证据、网络与 RBAC 检查思路 | 上游自由执行 `kubectl`、自动修复和未绑定 DoOps target 的变更 |
| `crowdsecurity/crowdsec-skill` | `148208883e895a5bfd8d78070516e7e1e114f1b3` | MIT | 环境识别、`cscli` 健康检查、配置测试、LAPI/CAPI/bouncer 状态检查 | 决策删除、Hub 升级、防火墙改写、bouncer 安装、凭据读取和自动重启 |
| `grafana/skills` | `8fb72a527961f05e708f53d2a0500709e12d7970` | Apache-2.0 | 作为后续观测 Skill 的查询模型参考 | 直接使用 Grafana API key、写入 metrics/logs/traces、绕过 DoOps 凭据 |
| `LukasNiessen/kubernetes-skill` | `34f93c1e409156958cc7c410ab1aa88ab512f10f` | MIT | manifest、Helm、RBAC、NetworkPolicy 审查清单 | 将知识型建议当作现场事实或直接取得集群权限 |

## 本次落地

- `skills/agent/k8s/SKILL.md` 继续作为 Kubernetes/Helm 运维入口。
- `skills/agent/image-build/SKILL.md` 继续作为 Dockerfile/OCI 构建入口。
- `skills/agent/security-baseline/SKILL.md` 作为系统管理员安全基线入口。
- `skills/agent/crowdsec-admin/SKILL.md` 作为系统管理员 CrowdSec 配置与健康检查入口。
- 当前落地先提供 Agent 侧审查约束和路由说明，不新增未经验证的巡检脚本或外部插件。后续若实现结构化巡检，再单独增加脚本、插件清单和契约测试。
