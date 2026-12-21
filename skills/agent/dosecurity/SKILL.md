---
name: dosecurity
description: DoSecurity 子模块总控与授权只读安全评估技能。统一编排主机安全（host-security）、Web/Actuator 暴露面巡检（dosecurity-surface）、K8s/CrowdSec 与代码安全插件，执行五层纵深只读研判、分级工具治理与双轨合规报告。
triggers:
  keywords: [安全扫描, 漏洞扫描, 安全评估, 安全响应头, 敏感路径, 暴露面, actuator, springboot, dosecurity, nuclei, 安全报告]
  regex: "dosecurity|安全扫描|漏洞扫描|安全评估|暴露面|actuator|nuclei|安全报告"
phase: [analyze]
priority: 12
max_tokens: 1800
requires: []
conflicts: []
---

# DoSecurity 子模块 · 授权只读安全评估技能

DoSecurity 是 DoOps 平台内置的**第一方安全子模块（`doops.security` 安全中心）**，由多个职责清晰的 Skill 与统一安全中心前端共同构成：

| 组成 | 标识 | 职责边界 |
|---|---|---|
| **Web 暴露面与 Actuator 巡检** | `dosecurity-surface`（内置 L2+） | 低速只读扫描已登记站点的 SpringBoot Actuator 1.x/2.x/3.x 分级未授权访问、`.git`/`.env`/Swagger/Knife4j/Druid/Nacos、OWASP 安全响应头、TLS 协议与 DNS 卫生 |
| **主机网络安全治理** | `host-security`（内置 L2+） | 只读巡检挖矿木马、异常与隐匿进程、持久化后门、违规代理/外联、SSH 爆破与加固基线、高危端口与待更新补丁 |
| **容器/K8s/防御基线** | `security-baseline`、`crowdsec-admin`（Agent Skill） | Kubernetes 安全基线、镜像漏洞/SBOM/SLSA、OPA/Kyverno 与 CrowdSec 运营只读巡检 |
| **代码安全报告插件** | `docodesec`（可选外部 L2+） | 仓库分支已有授权 SAST/SCA/密钥报告核验与核销条件只读查询 |
| **AI 纵深研判与编排** | `dosecurity`（本 Skill） | 范围确认、五层纵深关联分析、误报排除、整改方案与双轨报告（内部技术版 / 对外脱敏通报版） |

完整五层审计方法论、7 类安全工具分级边界与双轨报告规则见 `references/deep-audit-playbook.md`。

## 安全红线

0. **先查平台台账再定范围**：开始扫描或评估前，先通过 `mcp_doops_inventory_search`（在当前登录用户全局授权范围内）检索相关网站、业务系统、机器 IP 与凭据元数据引用，确认授权边界；不凭记忆猜测域名或 IP。
1. **禁止高危破坏能力**：严禁爆破、默认口令尝试、SQL 注入脱库利用、Metasploit、Ettercap/Dsniff 中间人嗅探、DoS/压测与无界 fuzzing；`heapdump` 仅允许 `HEAD` 确认响应头，严禁下载堆转储文件；`shutdown`/`restart`/`refresh` 等 Actuator 端点仅允许被动读 `_links`，严禁发送 POST。
2. **凭据零落盘**：资产记录仅允许保留 `secretRef` 引用名，任何明文 `password`、`token`、`cookie`、`privateKey`、`apiKey` 字段必须直接丢弃，绝不落盘或进入报告。
3. **敏感路径零正文回显**：探测到 `/.env`、`/.git/config`、`/actuator/env`、`/actuator/logfile` 等敏感路径暴露时，只记录方法、路径、HTTP 状态码、规则名与脱敏说明，绝不输出响应正文内容。
4. **覆盖缺口诚实上报**：外部工具缺失（如未安装 `nuclei`/`nmap`/`dig`）或请求预算达到上限时必须明确写入 `coverage_gaps`，不得将空结果解释为“无漏洞”。
5. **变更经由受审计受控通道**：任何封禁、Nginx/Ingress 阻断规则下发、Spring 配置变更、策略发布或服务重启，先输出影响范围、证据、备份和回滚方案，经人工确认后交给 DoOps 受审计入口执行。

## 内置脚本

```bash
# 生成低速只读授权扫描计划（自动校验范围边界、请求预算与禁用能力）
node /root/.agent/skills/dosecurity/scripts/dosecurity_plan.mjs plan \
  --root-url https://app.example.com \
  --root-domain example.com \
  --authorized-by "ops-lead"
```
