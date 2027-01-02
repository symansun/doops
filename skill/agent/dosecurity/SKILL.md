---
name: dosecurity
description: DoSecurity 授权只读安全评估总控：编排主机安全、Web/Actuator 暴露面、跨主机 SSH 日志取证、误报复核与双轨 A4 PDF/HTML 报告交付。
triggers:
  keywords: [安全扫描, 漏洞扫描, 安全评估, 安全分析, 安全排查, 安全响应头, 敏感路径, 暴露面, actuator, springboot, dosecurity, nuclei, 安全报告, 双轨报告, SSH 爆破, 暴力破解, 登录失败, 巡检告警, 巡检线索, 误报复核, 日志取证, 异常外联]
  regex: "dosecurity|安全扫描|漏洞扫描|安全评估|安全分析|安全排查|暴露面|actuator|nuclei|安全报告|双轨报告|SSH\\s*爆破|暴力破解|登录失败|巡检告警|巡检线索|误报复核|日志取证|异常外联"
phase: [analyze]
priority: 12
max_tokens: 2400
requires: []
conflicts: []
---

# DoSecurity 子模块 · 授权只读安全评估技能

DoSecurity 是 DoOps 平台内置的**第一方安全子模块（`doops.security` 安全中心）**，由职责清晰的 Skill 与统一安全中心前端共同构成：

| 组成 | 标识 | 职责边界 |
|---|---|---|
| **Web 暴露面与 Actuator 巡检** | `dosecurity-surface`（内置 L2+） | 低速只读扫描已登记站点的 SpringBoot Actuator 1.x/2.x/3.x 分级未授权访问、`.git`/`.env`/Swagger/Knife4j/Druid/Nacos、OWASP 安全响应头、TLS 协议与 DNS 卫生 |
| **主机网络安全治理** | `host-security`（内置 L2+） | 只读巡检挖矿木马、异常与隐匿进程、持久化后门、违规代理/外联、SSH 爆破与加固基线、文件权限/容器与待更新补丁 |
| **容器/K8s/防御基线** | `security-baseline`、`crowdsec-admin`（Agent Skill） | Kubernetes 安全基线、镜像漏洞/SBOM/SLSA、OPA/Kyverno 与 CrowdSec 运营只读巡检 |
| **代码安全报告插件** | `docodesec`（可选外部 L2+） | 仓库分支已有授权 SAST/SCA/密钥报告核验与核销条件只读查询 |
| **AI 纵深研判与双轨交付** | `dosecurity`（本 Skill） | 范围确认、跨轮次巡检关联、跨主机只读 SSH 日志取证、误报排除、风险四态分类与双轨 A4 PDF/HTML 报告交付 |

完整五层审计方法论、L3 主机日志取证 8 步 SOP、7 类安全工具分级边界与双轨报告 JSON 规范见 `references/deep-audit-playbook.md`。

## 平台工具链路由

| 分析阶段 | 首选工具 | 用法与要求 |
|---|---|---|
| **1. 范围与资产边界** | `mcp_doops_inventory_search` | 先查相关机器 IP、业务系统、网站、绑定的 SSH 凭据名（零明文）；若源主机未绑定 SSH 凭据，显式记入 `coverage_gaps` |
| **2. 巡检历史与跨轮对比** | `mcp_doops_monitor_read` | `runs` 与 `run_detail` 均支持 `offset`/`next_offset` 分页（`runs` 支持 `before_ms`/`before_id` 游标，单页最大 `500`）；排查告警时必查最新轮次与历史轮次对比，区分「24h 窗口」与「无时间窗历史累计」 |
| **3. 跨主机只读 SSH 取证** | `mcp_doops_ssh_exec` | 传入 `machine`（`asset_id`/IP/精确名称）与只读 `command`/`argv`；核验真实日志时间戳、`Accepted` 成功登录、`logrotate` 阈值、尾窗旧行占比、`btmp` 起点、并发 PID 规律、时钟三核（`CST+UTC+RTC`）、`UID=0` `wtmp` 与回环监听进程 |
| **4. 边界设备/安全插件联动** | `mcp_doops_skill_exec` | 若当前会话挂载防火墙、上网行为审计或反代等只读查询脚本，按其受管凭据名做历史出向会话旁证；缺失时写入 `coverage_gaps` |
| **5. 知识库对照** | `mcp_doops_kb_read` | `search`/`list`/`read` 核对节点持久化文件库（/data/doops/files）中的既往复盘、处置口径、白名单基线与运维自动化清单 |
| **6. 双轨 PDF/HTML 交付** | `render-html-report-pdf.py` | 见下方内置脚本；产出后必须用 `ls -lh` 验证文件真实存在，禁止未验证就声称已落盘 |

## 安全红线

0. **先查平台台账再定范围**：绝不凭记忆猜测域名、IP、凭据名或资产归属。
1. **禁止高危破坏能力**：严禁爆破、默认口令尝试、SQL 注入脱库利用、Metasploit、Ettercap/Dsniff 中间人嗅探、DoS/压测与无界 fuzzing；`heapdump` 仅允许 `HEAD` 确认响应头，严禁下载堆转储文件；`shutdown`/`restart`/`refresh` 等 Actuator 端点仅允许被动读 `_links`，严禁发送 POST。
2. **凭据零落盘**：仅允许引用受管凭据名，任何明文 `password`、`token`、`cookie`、`privateKey`、`apiKey` 字段必须直接丢弃，绝不落盘或进入报告。
3. **敏感路径零正文回显**：探测到 `/.env`、`/.git/config`、`/actuator/env`、`/actuator/logfile` 等敏感路径暴露时，只记录方法、路径、HTTP 状态码、规则名与脱敏说明，绝不输出响应正文内容。
4. **证据不足不硬定性**：缺少日志时间窗、成功登录记录或源主机取证数据时，严禁定性为“已确认活跃攻击/爆破”，也严禁建议无证据封禁核心业务资产。
5. **变更经由受审计受控通道**：封禁、阻断规则、配置加固或补丁升级均先给出影响范围、证据、备份和回滚方案，经人工确认后再执行。

## 内置脚本

```bash
SKILLS_ROOT="${DOOPS_AGENT_SKILLS_ROOT:-/root/.agent/skills}"

# 1) 生成低速只读授权 Web 扫描计划（自动校验范围边界、禁回环/元数据 IP 与裸 TLD、请求预算与禁用能力）
node "$SKILLS_ROOT/dosecurity/scripts/dosecurity_plan.mjs" plan \
  --root-url https://app.example.com \
  --root-domain example.com \
  --authorized-by "ops-lead"

# 2) 将结构化 JSON 渲染为双轨 A4 PDF/HTML（内置 pre-render 原始脱敏拦截、#RRGGBB 主题色校验、pdffonts 中文字体检查与 QA 门禁）
# 若当前容器未安装 Chromium，脚本会优雅降级输出脱敏 HTML 与 coverage_gaps；也可显式传入 --html-only 仅产出 HTML
python3 "$SKILLS_ROOT/dosecurity/scripts/render-html-report-pdf.py" \
  --input output/report-tech.json --mode technical \
  --html-out output/report-tech.html \
  --output output/report-tech.pdf

python3 "$SKILLS_ROOT/dosecurity/scripts/render-html-report-pdf.py" \
  --input output/report-notice.json --mode notice \
  --html-out output/report-notice.html \
  --output output/report-notice.pdf
```

> 落盘校验纪律：向用户汇报生成了哪些报告文件前，必须执行 `ls -lh output/` 确认文件真实存在且非空，并如实报告 `render-html-report-pdf.py` 返回的 `pdf_generated`、`qa_status`、`pages`、`cjk_font_embedded`、`coverage_gaps` 与 `errors`（缺 Chromium 或 Poppler 导致 `qa_status` 非 `passed` 时，严禁宣称已产出合格 PDF）。
