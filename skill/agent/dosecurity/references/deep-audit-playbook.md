# DoSecurity 五层纵深安全审计、L3 取证 SOP 与双轨报告方法论

本参考文档是 DoSecurity 子模块在 DoOps 平台内的统一 AI 深度安全研判规范，确保所有只读安全排查、暴露面核查与合规报告具备**可验证证据、零误报放大、零凭据泄露与双轨受众隔离**。

## 1. 五层纵深只读审计清单

执行深度安全评估时按顺序覆盖 5 层，不得跳过范围确认或伪造覆盖：

| 层级 | 关注面 | 对应工具 / 技能 | 证据要求 |
|---|---|---|---|
| L1 资产与边界层 | 已登记网站、域名、机器 IP、集群与凭据元数据引用 | `mcp_doops_inventory_search`、`dosecurity_plan.mjs` | 明确授权域名、站点/机器清单、凭据绑定与盲区 |
| L2 外部暴露面与应用层 | SpringBoot Actuator 分级未授权访问、`.git`/`.env`、Swagger/Knife4j/Druid/Nacos、OWASP 安全头、TLS/DNS | `dosecurity-surface`（内置零依赖）+ 可选只读 `dnsx`/`dig`/`nuclei` | 路径、状态码、规则名、`_links` 端点清单（零正文回显） |
| L3 主机与运行时层 | 挖矿木马、反弹 Shell、`(deleted)` 隐匿进程、持久化后门、违规代理、SSH 爆破与基线、日志轮转与时钟 | `mcp_doops_monitor_read`、`mcp_doops_ssh_exec`、`host-security`、`security-baseline`、`crowdsec-admin` | 真实时间窗、PID/短进程名、脱敏路径、`Accepted` 计数、监听端口与盲区 |
| L4 代码与制品合规层 | 仓库 SAST/SCA/硬编码密钥审计报告、镜像漏洞与 SBOM | 可选插件 `docodesec`、`security-baseline`、只读 `semgrep`/`trivy`/`gitleaks` | 批次号、位置、可达性判定、核销条件 |
| L5 纵深研判与双轨交付 | 跨层根因归并、误报剔除、CVE/风险四态分类与双轨 A4 PDF/HTML | `render-html-report-pdf.py` + DoOps 安全中心报告导出 | 内部技术复核版 vs 对外脱敏通报版 + QA 门禁结果与 `ls -lh` 实查 |

## 2. 误报排除硬规则与 L3 取证 SOP

### 2.1 SPA Catch-All 拦截
对返回 HTTP 200 的路径，必须与根路径及随机不存在路径（Canary 404）的哈希/长度与 `Content-Type` 对比；凡返回通用 HTML 页面的 `.env`/`.git`/`/actuator/*` 一律判为误报丢弃。

### 2.2 Actuator 分级定级
- `低危 (P3)`：仅 `/actuator`、`/actuator/health`、`/actuator/info`、`/actuator/metrics`、`/actuator/prometheus` 暴露且不含敏感配置。
- `中危 (P2)`：`/actuator/loggers`、`/actuator/conditions`、`/actuator/scheduledtasks`、`/actuator/caches`。
- `高危 (P1)`：`/actuator/mappings`、`/actuator/beans`、`/actuator/configprops`、`/actuator/httptrace`、`/actuator/httpexchanges`、`/actuator/threaddump`、`/actuator/logfile`。
- `严重 (P1)`：`/actuator/env`、`/actuator/heapdump`（仅 `HEAD` 确认，绝不下载）、`/actuator/jolokia`、`/actuator/gateway/routes` 及 `_links` 中暴露 `shutdown`/`restart`/`refresh`。

### 2.3 CVE 与风险四态分类（绝不靠版本号或单轮告警臆测）
- `confirmed`（已验证）：有实测路径/日志/配置/组件可达证据；
- `likely`（高疑似）：版本落入漏洞区间且功能启用，待白盒或补丁核对；
- `backport_suspected`（疑似发行版回移补丁）：RHEL/Debian/Ubuntu 等发行版包版本号老旧但含安全补丁后缀，需查 `rpm -q --changelog` / `dpkg -l`；
- `unverified`（未验证）：工具缺失或无权读取时记入 `coverage_gaps[]`。

### 2.4 L3 主机日志取证 8 步 SOP（针对 SSH 爆破、外联、特权账号与巡检失真）

遇到主机安全告警或跨主机聚类线索时，先用 `mcp_doops_monitor_read`（分页 + 跨轮对比）再用 `mcp_doops_ssh_exec` 执行只读核验：

1. **双轮巡检与分页核全**：用 `monitor_read` 的 `runs` + `run_detail`（传 `offset`/`next_offset` 或 `before_ms`/`before_id`）拉全目标轮次与最新一轮同范围复跑，对比「无时间窗尾行计数」与「近 24h 时间窗计数」是否一致；不得漏看最新一轮运行结果。
2. **源主机与凭据边界**：用 `inventory_search` 核对源主机身份与是否绑定 SSH 凭据；若 `ssh_exec` 返回 `machine_login_not_found` 或目标未纳管，如实写入 `coverage_gaps[]`，**不得在无近期活动证据时建议直接封禁核心业务资产**。
3. **认证日志时间窗与成功率核实**（抽样覆盖最高频与跨网段代表主机）：
   - 统计目标源 IP 的**首/末时间戳、分布日期、总行数**，以及整份日志里的 `Accepted` / `session opened` 数量；
   - 统计**失败用户名分布**与**并发 PID/发包间隔特征**（如双 PID 同秒并发、各用户计数高度整齐），区分自动化字典/脚本与人工尝试；
   - 若为传统无年份 syslog 格式，结合文件首尾行日期序列、系统开机时间（`who -b` / `uptime -s`）与 `date` 推证年份并说明依据。
4. **日志轮转与尾窗占比**：读取 `/etc/logrotate.d/rsyslog`（或其他 syslog 配置）与 `ls -lh /var/log/secure* /var/log/auth.log*`、`wc -l`，核查是否因 `size` 阈值过高长期未轮转、计算尾部 200 行里的旧记录占比，并检查 `btmp`（`lastb`）/ `wtmp` 起始覆盖日期。
5. **现存连接与锁定状态**：只读查 `ss -tnp` 现存会话、`faillock` 记录文件大小、`last` 近期登录，确认是否存在正在进行的活动连接。
6. **主机时钟三核**：比对 `date`、`date -u`、`timedatectl`（或 `hwclock`）与平台完成时间；若偏差 ≥ 10 分钟，显式列为时间轴盲区并提醒修正 NTP/chrony，不得直接混排跨主机日志时间线。
7. **独立高危项顺手核验（不放过同批严重告警）**：
   - 非 root `UID=0` 特权账号：查 `/etc/passwd`、家目录与 `last`/`wtmp` 最近登录；
   - `127.0.0.1` 回环失败或异常外联：查本机监听端口与对应进程/代理配置残留（如隧道配置权限），不得一律当作本地无害噪声跳过；
   - 采集退化与盲区：明确统计缺失 `python3` 降级（无 `sec.auth`）、`ps rc=1` 及巡检脚本覆盖缺口；若同一批次出现大面积旧口径误报，检查平台当前生效的巡检记录与最近版本说明是否一致。
8. **边界设备交叉旁证**：若当前会话挂载防火墙、上网行为审计或反向代理只读查询能力，经 `mcp_doops_skill_exec` 查询线索时段的出向会话或封禁命中；若未挂载或无日志权限，明确记入 `coverage_gaps[]`。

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

## 4. 双轨正式报告与 A4 PDF/HTML 交付规范

### 4.1 两种受众严格隔离
1. **内部技术复核版（`technical`）**：面向运维与安全管理员，完整保留资产地址、命中端点/日志要点、根因证据、四态判定、独立高危项、P0/P1/P2 与 `coverage_gaps[]`；依然强制零明文凭据、零敏感正文回显。
2. **对外 / 跨部门脱敏通报版（`notice`）**：面向业务处室或第三方厂商整改通报，发布前强制通过脱敏 QA 门禁：
   - 脱敏所有内网 RFC1918/回环 IP 与掩码网段（如 `10.x`、`172.16.x`）；
   - 隐藏原始 CVE 编号、具体资产主机名（改用业务角色泛称）、底层技术令牌与内部脚本/源码路径行号；
   - 仅保留面向整改的风险等级、影响业务面、脱敏处置要求与 `checklist` 验证清单；
   - 若检测到疑似凭据/私钥片段，强制阻断输出并提示人工复核。

### 4.2 `render-html-report-pdf.py` JSON 结构与验收纪律
JSON 顶层支持字段：`organization`、`doc_id`、`date`、`risk_label`、`title`（支持 `\n` 显式断行防孤字）、`subtitle`、`kpis`（最多 4 张 `{value, label}`）、`meta`（`[{key, value}]`）、`notice`、`sections`（`[{title, tag, blocks}]`）。

`blocks[].type` 支持：`body`、`callout`（`tone`: `"" | "ok" | "dark"`）、`list`、`checklist`（渲染为勾选框 `☐`）、`table`（`{headers, rows, accent}`）、`chart`（`{caption, series: [{label, value, status}]}`，矢量 SVG 柱图）、`h3`、`code_note`、`excluded_grid`（`{items: [{title, detail}]}`）、`pagebreak`。

交付前必须执行 3 项校验：
1. `render-html-report-pdf.py` 返回 `"ok": true`、`"qa_status": "passed"` 且 `errors` 为空（若未安装 Chromium 降级为 `degraded_html_only`、缺少 Poppler 导致 `qa_status: "qa_skipped"`、或 `cjk_font_embedded` 为 `false`，必须如实说明并写入 `coverage_gaps`，仅可将通过预检的 HTML 交由用户浏览器打开打印，严禁冒充合格中文 PDF；无 Chromium 环境可直接加 `--html-only`）；
2. `ls -lh output/` 实查确认目标文件存在且字节数大于 0；
3. 若环境具备 `pdftoppm`，可加 `--preview-dir output/preview` 抽检分页无空白页、无截断。
