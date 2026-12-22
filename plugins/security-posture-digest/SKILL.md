---
name: security-posture-digest
display_name: 安全态势监控
description: 独立安全能力监控插件：动态聚合 DoSecurity 四大安全支柱（暴露面与漏洞、主机与运行态、代码与供应链、边界防线与数据安全）及认证异常，定时输出自然中文安全简报，无风险静默。
category: security
modes: [kubernetes, docker, linux]
entrypoint: scripts/inspect.sh
exec_mode: script
---

# 安全态势监控（`security-posture-digest`）

## 职责边界

本插件作为 DoOps 通知体系的**第三独立维度**，与「人员操作监控（`agent-activity-audit`）」和「系统运维监控（`system-health-digest`）」完全解耦，专注安全能力与威胁态势：

1. **暴露面与关注漏洞（`surface`）**：汇总公网暴露面、关注组件漏洞、敏感端口与配置泄露巡检异常。
2. **主机与云原生运行态（`runtime`）**：汇总主机挖矿/后门/异常外联/暴力破解/关键漏洞与补丁权限基线。
3. **代码与供应链安全（`code`）**：汇总代码安全报告与高危阻断问题。
4. **边界防线与数据安全（`defense`）**：汇总出口防火墙、上网行为审计、反向代理安全、数据安全平台及平台认证暴破/越权拦截。

## 降噪与分级原则

- **严格只读**：消费 Gateway 通用只读聚合输入 `security_posture_digest`（`DOOPS_CATALOG_SECURITY_POSTURE_DIGEST`），不重复扫描目标机器，不输出任何凭据原文。
- **区分高危威胁与常规基线**：仅活跃入侵线索、严重漏洞、边界设备故障或高频认证暴破触发 `critical` 红标告警；纯待更新软件包与常规权限基线以 `warning` 温和提醒，避免群内告警疲劳。
- **无风险静默**：四大支柱及认证侧均无未恢复风险时声明 `has_meaningful_activity: false`，定时调度自动静默。
