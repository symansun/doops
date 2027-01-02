# DoOps 独立插件包（Plugins）

本目录存放**与 DoOps 控制面内核解耦**的标准可安装插件包（不编译进 `doops-gateway` / `doops-agent` Go 主逻辑）。插件按分发方式分为两类：

- **镜像预置参考插件（当前仅 `plugins/dosql/`）**：为开箱支持高频数据库协议能力，`backend/Dockerfile` 随 Agent 镜像将 `plugins/dosql/` 预置至 `/app/skills/dosql/`（配套静态二进制 `/usr/local/bin/dosql-engine`），同时仍遵循标准 `plugin.yaml` 规范，可通过插件中心同步与治理；
- **纯按需安装外部插件（其余全部插件）**：不内置进 Agent 镜像，通过控制台「插件中心 → 安装插件包（`.zip`）」或 `POST /v1/skills` 按需安装、启停、升级与卸载，**无需修改一行 DoOps 内核代码**。

## 内含标准插件包

| 插件目录 | 插件 ID | 分发方式 | 自声明资产目录（零 DDL） | 自带独立 MCP Server | 默认状态 |
|---|---|---|---|---|---|
| `plugins/dosql/` | `skill.dosql` | 镜像预置（`/app/skills/dosql`）+ 可热更新 | 无（复用目标 `database`/`opaque` 受管凭据） | `python3 ${SKILL_DIR}/mcp/server.py`（零凭据薄外壳，经 `/skill-exec` 调 `dosql-engine`） | 随 Agent 镜像预置 |
| `plugins/cnb/` | `skill.cnb` | 按需安装（`.zip`） | `plugin:cnb:org`（`DOOPS_PLUGIN_CNB_ORGS`） | `python3 ${SKILL_DIR}/mcp/server.py`（只读同步 CNB 组织仓库） | 按需安装 |
| `plugins/harbor/` | `skill.image-registry-discovery` | 按需安装（`.zip`） | 复用 `image_registry_sources` 与镜像台账 | 无（只读零 Token 采集脚本） | 按需安装 |
| `plugins/docodesec/` | `skill.docodesec` | 按需安装（`.zip`） | [独占目标的只读脱敏报告](docodesec/references/review-policy.md)，无新增目录 | `mcp/server.py`（仅详情和核销预览） | 按需启用 |
| `plugins/dodns/` | `skill.dodns` | 按需安装（`.zip`） | `plugin:dodns:zone`（`DOOPS_PLUGIN_DNS_ZONES`） | `python3 ${SKILL_DIR}/mcp/server.py`（自动备份/校验/回滚） | 按需安装 |
| `plugins/doemail/` | `skill.doemail` | 按需安装（`.zip`） | `plugin:doemail:domain`（`DOOPS_PLUGIN_MAIL_DOMAINS`） | `node ${SKILL_DIR}/mcp/server.mjs`（零明文密码/Secret URI） | 按需安装 |
| `plugins/agent-activity-audit/` | `skill.agent-activity-audit` | 按需安装（`.zip`） | `plugin:agent-activity-audit:risk_rules` / `allowlist` + `target_audit_sessions` | 无（人员操作监控：双源日志关联与非法操作定时审计脚本） | 按需安装 |
| `plugins/system-health-digest/` | `skill.system-health-digest` | 按需安装（`.zip`） | `plugin:system-health-digest:ignore_assets` + `fleet_health_digest` | 无（系统运维监控：集群离线 Agent、高水位资源与运维巡检异常汇总脚本） | 按需安装 |
| `plugins/security-posture-digest/` | `skill.security-posture-digest` | 按需安装（`.zip`） | `plugin:security-posture-digest:ignore_findings` + `security_posture_digest` | 无（安全态势监控：DoSecurity 四大安全支柱与认证拦截定时汇总脚本） | 按需安装 |

## 打包与安装方式

```bash
# 1. 将任意插件目录打包为标准 .zip（自动排除测试文件）
bash plugins/package-plugin.sh plugins/dodns /tmp/dodns-plugin.zip
bash plugins/package-plugin.sh plugins/docodesec /tmp/docodesec.zip
bash plugins/package-plugin.sh plugins/doemail /tmp/doemail-plugin.zip
bash plugins/package-plugin.sh plugins/agent-activity-audit /tmp/agent-activity-audit-plugin.zip
bash plugins/package-plugin.sh plugins/system-health-digest /tmp/system-health-digest-plugin.zip
bash plugins/package-plugin.sh plugins/security-posture-digest /tmp/security-posture-digest-plugin.zip

# 2. 在控制台「插件中心」点击「安装插件包 (.zip)」上传，即自动完成：
#    - 严格校验 plugin.yaml（声明式 UI + catalog_schemas + mcp_server）
#    - 激活插件专属动态资产目录（无需数据库迁移）
#    - 自动注册配套 MCP Server（卸载插件时同步清理）
```

`python3 -B plugins/docodesec/report_test.py` 在临时目录使用合成报告执行 R10 至 R13、缺证据、越权、摘要异常、只读查询和全量明细检查。`report_test.py` 的 `fixture` 提供交接样例，打包时排除。正式使用前按[交接契约](docodesec/references/review-policy.md)独立确认授权域和只读挂载，禁止投放验收样例。

如需将插件迁移至独立仓库（例如 `DoDNS` / `DoEmail` 各自独立发版），只需直接保持目录内的 `SKILL.md`、`plugin.yaml`、`scripts/`、`mcp/` 结构即可零改动接入任意 DoOps 集群。
