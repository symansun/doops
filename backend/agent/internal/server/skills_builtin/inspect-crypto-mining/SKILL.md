---
name: 集群与主机挖矿行为安全巡检 Skill
description: 只读扫描 Agent 主机挖矿进程、异常临时进程、代理线索、SSH 基线和待更新补丁，不依赖大模型
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# 集群与主机挖矿行为安全巡检 Skill

本 Skill 使用确定性只读脚本执行，不调用大模型。它扫描当前 Agent 主机上的挖矿特征、异常临时进程、代理与穿透线索、SSH 基线和待更新补丁，输出标准 `checks`、`metrics` 和 `charts`。

严格只读，不终止进程、不修改配置、不读取或输出凭据。
