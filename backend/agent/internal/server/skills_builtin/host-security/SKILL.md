---
name: 主机安全与合规治理 Skill
description: 只读巡检挖矿与临时目录可疑进程、违规代理/内网穿透、SSH 加固基线与待更新安全补丁，支持灵敏度与分项开关
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 主机安全与合规治理 Skill（L2 声明式插件）

## 执行方式
- **包内脚本**：由目标 Agent 的 doagent 按本 Skill 契约加载并执行 `scripts/inspect.sh`，严格只读扫描本机进程表、监听端口、`/etc/ssh/sshd_config` 与系统包管理器待更新安全补丁，产出 Markdown + JSON 结构化安全报告。
- **AI 安全研判**：触发「AI 安全事件研判」预设时，`do-agent` 结合本 Skill 结果核查可疑进程属主、计划任务与登录记录并形成处置清单。
- **四阶段事件闭环联动（发现 → 溯源 → 应急止血/清理 → 根因加固）**：
  1. 检出挖矿或 CPU/内存/GPU 异常算力指纹时，立即联动 `inspect-crypto-mining`（`scripts/trace.sh`）执行攻击链路只读溯源：按最早失陷时间线（T0）核查公网 IP/防火墙、NFS `/etc/exports`（重点排查 `no_root_squash` 暴露 `/data/kube`）、公网 `6443/10250/2379` 与 NodePort、越权 `cluster-admin` ServiceAccount、敏感挂载与业务审计日志；
  2. 确认活跃恶意算力时，交由伴生清理 Skill `remediate-crypto-mining` 按 `MODE=contain`（P0 缩容止血保现场）→ `MODE=dry_run`（全节点并行预检）→ 人工确认后 `MODE=apply`（全节点并行清理与容器 `/tmp` 滚动重建）→ 复跑归零验收执行受控处置；
  3. 清理完成后按溯源结果执行根因修复：封堵暴露端口与 NFS 共享、修改后台弱口令、轮换已暴露 kubeconfig/DB/Redis/SA 凭据、回收非必要 `cluster-admin` 与特权 `hostPath` 权限，并保持定时监测。
- 本 Skill 由目标 Agent 的 doagent 加载后执行包内脚本或声明的工具调用。Gateway 只负责同步包、提供输入并记录证据。

## 支持的参数（`DOOPS_INPUT_*`）
- `DOOPS_INPUT_CHECK_PROXY`：是否开启违规代理/穿透进程与常见代理端口检测（默认 `true`）。
- `DOOPS_INPUT_CHECK_UPDATES`：是否只读探测系统待更新软件包数量（默认 `true`）。
- `DOOPS_INPUT_SENSITIVITY`：检测灵敏度（`standard` 或 `strict`，默认 `standard`；`strict` 模式下额外标记 `/tmp` 与 `/dev/shm` 下的可执行进程与 SSH 口令登录）。

## 约束
严格只读，不终止任何进程，不修改任何系统配置文件，绝不读取或输出任何凭据与环境变量密钥。
