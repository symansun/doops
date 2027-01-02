---
name: crowdsec-admin
description: 面向系统管理员的 CrowdSec 配置一致性与健康检查
triggers:
  keywords: [CrowdSec, crowdsec, cscli, LAPI, bouncer, acquisition, AppSec, WAF]
  regex: "crowdsec|cscli|LAPI|bouncer"
phase: [analyze, translate, cleanup]
priority: 7
max_tokens: 1200
requires: []
conflicts: []
---

本 Skill 从 CrowdSec 官方运维 Skill 的配置与 health-check 部分吸收内容，只执行只读检查。
这些限制只约束本 Skill 的直接动作。用户明确要求变更且上层已授予 `--apply` 时，配置
修复、清理和重启通过 DoOps 受审计入口执行，并在变更后重新运行本 Skill 的健康检查。

## 只读检查顺序

1. 判断 systemd、Docker 或 Kubernetes 运行形态。
2. 读取 `cscli version`、`cscli config show`、`cscli metrics`、`cscli alerts list -l 50`、`cscli hub list`、`cscli bouncers list`、`cscli lapi status` 和 `cscli capi status` 的结果。
3. 配置变更前只检查 `crowdsec -t` 的可用性和配置来源，不读取或输出 token、API key、注册密钥和 Secret 值。
4. Kubernetes/Helm 场景只读检查 Pod、Service、DaemonSet、ConfigMap 键名、事件和 rollout 状态。

## 强约束

- 本 Skill 不直接执行 `decisions delete`、allowlist 修改、hub upgrade、bouncer 安装、
  firewall/ipset/iptables/nftables 操作、systemctl restart/reload、Helm upgrade 或 uninstall。
  这些操作不构成本 Skill 对已授权正常流程的阻塞，需交回 DoOps 受审计入口。
- 不使用 `curl` 拉取远端版本并据此自动升级。版本差异只作为报告事实。
- 不读取 `/var/lib/crowdsec` 数据库内容、LAPI 凭据、Console enrollment key 或环境变量。
- `crowdsec -t` 失败时保留实际错误，不继续假设配置有效。
- 发现“没有告警”或“没有决策”时，必须结合采集源、解析器、bouncer 和时间范围说明覆盖范围，不能直接判断为健康。

## 输出

报告包含运行形态、版本、LAPI/CAPI、采集源、解析器/hub、bouncer、AppSec、告警和覆盖缺口。任何缺失命令、权限不足或未安装组件都写入 `coverage_gaps`。
