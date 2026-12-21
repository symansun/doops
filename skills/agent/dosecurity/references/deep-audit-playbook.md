# DoSecurity 五层纵深安全审计与双轨报告方法论

本参考文档是 DoSecurity 子模块在 DoOps 平台内的统一 AI 深度安全研判规范，确保所有只读安全排查、暴露面核查与合规报告具备**可验证证据、零误报放大、零凭据泄露与双轨受众隔离**。

## 1. 五层纵深只读审计清单

执行深度安全评估时按顺序覆盖 5 层，不得跳过范围确认或伪造覆盖：

| 层级 | 关注面 | 对应 DoSecurity 技能 / 手段 | 证据要求 |
|---|---|---|---|
| L1 资产与边界层 | 已登记网站、域名、机器 IP、集群与凭据元数据引用 | `mcp_doops_inventory_search`、`dosecurity_plan.mjs` | 明确授权域名、站点清单与盲区 |
| L2 外部暴露面与应用层 | SpringBoot Actuator 分级未授权访问、`.git`/`.env`、Swagger/Knife4j/Druid/Nacos、OWASP 安全头、TLS/DNS | `dosecurity-surface`（内置零依赖）+ 可选只读 `dnsx`/`dig`/`nuclei` | 路径、状态码、规则名、`_links` 端点清单（零正文回显） |
| L3 主机与运行时层 | 挖矿木马、反弹 Shell、`(deleted)` 隐匿进程、持久化后门、违规代理、SSH 爆破与基线、非回环高危端口 | `host-security`、`security-baseline`、`crowdsec-admin` | PID、短进程名、脱敏路径、攻击源 IP 与端口监听 |
| L4 代码与制品合规层 | 仓库 SAST/SCA/硬编码密钥审计报告、镜像漏洞与 SBOM | 可选插件 `docodesec`、`security-baseline`、只读 `semgrep`/`trivy`/`gitleaks` | 批次号、位置、可达性判定、核销条件 |
| L5 纵深研判与双轨交付 | 跨层根因归并、误报剔除、CVE 四态分类与双轨正式报告 | DoOps「安全中心 (`doops.security`)」双轨报告导出 | 内部技术复核版 vs 对外脱敏通报版 + QA 泄露门禁 |

## 2. 误报排除硬规则

1. **SPA Catch-All 拦截**：对返回 HTTP 200 的路径，必须与根路径及随机不存在路径（Canary 404）的哈希/长度与 `Content-Type` 对比；凡返回通用 HTML 页面的 `.env`/`.git`/`/actuator/*` 一律判为误报丢弃。
2. **Actuator 分级定级**：
   - `低危 (P3)`：仅 `/actuator`、`/actuator/health`、`/actuator/info`、`/actuator/metrics`、`/actuator/prometheus` 暴露且不含敏感配置。
   - `中危 (P2)`：`/actuator/loggers`、`/actuator/conditions`、`/actuator/scheduledtasks`、`/actuator/caches`。
   - `高危 (P1)`：`/actuator/mappings`、`/actuator/beans`、`/actuator/configprops`、`/actuator/httptrace`、`/actuator/httpexchanges`、`/actuator/threaddump`、`/actuator/logfile`。
   - `严重 (P1)`：`/actuator/env`、`/actuator/heapdump`（仅 `HEAD` 确认，绝不下载）、`/actuator/jolokia`、`/actuator/gateway/routes` 及 `_links` 中暴露 `shutdown`/`restart`/`refresh`。
3. **CVE 四态分类（绝不靠版本号臆测）**：
   - `confirmed`（已验证）：有实测路径/配置/组件可达证据；
   - `likely`（高疑似）：版本落入漏洞区间且功能启用，待白盒或补丁核对；
   - `backport_suspected`（疑似发行版回移补丁）：RHEL/Debian/Ubuntu 等发行版包版本号老旧但含安全补丁后缀，需查 `rpm -q --changelog` / `dpkg -l`；
   - `unverified`（未验证）：工具缺失或无权读取时记入 `coverage_gaps[]`。

## 3. 安全工具能力分级边界（7 大类工具治理）

- **内置零依赖只读（默认开启）**：SpringBoot Actuator 分级探针、敏感路径与中间件控制台检测、OWASP 安全头、TLS/DNS 检查、主机异常进程/后门/代理/SSH/端口基线。
- **可选授权只读增强（环境已安装时按需启用，缺失时写入 `coverage_gaps[]`）**：
  - 拓扑与 DNS 分析：`dig`、`nslookup`、`dnsx`（低速解析与 SPF/DMARC/AXFR 只读核查）；
  - 端口与服务识别：`nmap`、`naabu`（仅限授权网段、低速版本/端口差异比对）；
  - 漏洞模板扫描：`nuclei`（仅限 allowlist 只读模板）；
  - 静态代码与移动安全：`semgrep`、`trivy`、`gitleaks`、`mobsf`（仅对授权仓库/制品只读静态分析）；
  - 被动流量取证：`tshark`、`tcpdump`（有界时长/包数只读采样，禁止明文抓取凭据）。
- **默认巡检严禁能力（安全红线）**：
  - 漏洞利用与后渗透：`Metasploit Framework`、任意 exploit payload；
  - 中间人嗅探与欺骗：`Ettercap`、`Dsniff`、ARP/DNS 投毒；
  - 破坏性主动攻击：`SQLMap` 脱库/写 Shell、`AWVS`/`Gatling` 高并发压测与 DoS、弱口令爆破与 fuzzing。

## 4. 双轨正式报告规范

1. **内部技术复核版（`technical`）**：面向信息中心与安全管理员，完整保留资产地址、命中端点、根因封顶扣分明细、技术检查证据与覆盖盲区；依然强制零明文凭据、零敏感正文回显。
2. **对外 / 跨部门脱敏通报版（`notice`）**：面向业务处室或第三方厂商整改通报，发布前强制通过脱敏 QA 门禁：
   - 脱敏内网 RFC1918/回环 IP 地址；
   - 隐藏原始 CVE 编号与内部源码路径/行号；
   - 仅保留面向整改的风险等级、影响业务面、脱敏处置要求与验证清单；
   - 若检测到疑似凭据/私钥片段，强制标黄阻断直发并提示人工复核。
