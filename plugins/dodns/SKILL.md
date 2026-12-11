---
name: dodns
description: DoDNS 独立可安装插件包：零 dig 依赖核查 BIND/Unbound 状态、Zone 语法、开放递归、AXFR、RPZ/ACL 封控策略与解析延迟，并自带独立 stdio MCP Server 执行带备份与失败自动回滚的受控 DNS 变更及域名/IP 封禁控制。
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# DoDNS 基础设施治理插件

本插件包为完全自包含的 DoOps 外部可安装插件（不耦合 DoOps 内核二进制或基础镜像），集成观测巡检脚本、资产目录 Schema（`plugin:dodns:zone`）与独立 stdio MCP Server（`mcp/server.py`）。

## 核心安全红线

1. **权威与递归分离**：纯权威 BIND 节点配置 `recursion no`。`recursion` 默认是 `yes`。没有 `allow-recursion` 时，BIND 依次沿用 `allow-query-cache`、`allow-query`，都没写才是 `localnets; localhost;`。因此 `allow-query { any; }` 且没有 `allow-recursion` 是开放递归。`{ !10.1.1.1; any; }` 也是开放递归，因为 BIND 取地址列表里第一个匹配。未定义的 ACL 名称不能当成受限。Unbound 递归器仅监听私有回环地址。禁止未授权 AXFR。
2. **变更四步闭环与自动回滚**：所有 Zone 与 RPZ/ACL 写变更通过独立 MCP 自动完成「时间戳备份 → SOA 序列号递增 → `named-checkzone` / `named-checkconf` 校验 → 可选 `rndc reload` / `reconfig`」，校验或重载失败自动从备份逐字节还原（新建文件校验失败自动删除）。
3. **零明文凭据**：严禁在参数、提示词、资产目录或输出中携带 TSIG 密钥、`rndc.key` 或 AliDNS AccessKey Secret；云 DNS 仅通过 DoOps 托管 `opaqueSecret` 运行时 `0600` 文件注入。
4. **域名与 IP 封控边界及基础设施保护**：
   - **能力边界**：DNS 层可封控恶意域名解析（RPZ `qname`：`nxdomain` / `nodata` / `drop` / `sinkhole` / `passthru`）、解析结果中的 IP（RPZ `rpz-ip`）以及特定客户端 IP 的递归查询权限（RPZ `rpz-client-ip` 或 BIND ACL `acl_deny`）；**无法**阻断绕过 DNS 的直连 IP/端口流量（如直连矿池 `3333`/`14444`），直连流量必须在防火墙 / `iptables` / `NetworkPolicy` 侧处置。
   - **基础设施保护**：禁止封禁回环地址（`127.0.0.0/8`、`::1/128`）与 `0.0.0.0/0`；禁止宽泛封禁整段内网网段；对客户端 IP 封禁（`client_ip` / `acl_deny`）时，须传入已知 DNS 宿主/核心节点 IP 至 `protected_ips`（或配置 `DODNS_PROTECTED_IPS`）防止误断 CoreDNS 上游或宿主机全量解析。
   - **K8s ConfigMap / DaemonSet 变更规范**：当 BIND 通过 ConfigMap 挂载 `named.conf` 与区文件时，新增 `db.rpz.local` / `dodns-blocked-clients.acl` 须同步更新 ConfigMap 与 DaemonSet `volumeMounts`，并按副本逐个滚动或 `rndc reload` 验证后再处理下一副本。

## 自带 MCP 工具（`mcp/server.py`）

- **只读工具（6 个）**：`query`、`check_recursion`、`zone_render`、`zone_check`、`policy_status`、`blocklist_list`
- **受控变更工具（9 个）**：`record_add`、`record_replace`、`record_delete`、`alidns_ensure`、`rpz_init`、`block_domain`、`unblock_domain`、`block_ip`、`unblock_ip`

`check_recursion` 返回这次探测是否获得递归（`recursion_granted`）。只看到 RA=1 不得当成开放递归。传入 `named_conf` 时，用与巡检相同的规则给出 `open`、`restricted`、`disabled` 或 `unknown`。

## GitOps 仓库闭环

真理源是 GitOps DNS 仓库，不是集群里已经跑着的 ConfigMap。禁止把线上 ConfigMap 当真理源手改。

在仓库工作区里改区文件与 BIND 配置。BIND 9 一旦启用 view，所有 zone 必须写在 view 里面。生成 RPZ 时调用 `render_rpz_named_conf_snippet(rpz_zone, rpz_file, acl_file=None, acl_name="dodns_blocked_clients", view="default")`。`view` 模式只返回要放进该 view 内部的 `response-policy` 和 `zone "rpz.local"` 语句，不带 `view "..." { };` 外壳，也不带 `options` 块。返回值里的 `placement` 说明每段放在 view 内还是顶层。ACL 的 `include` 只能放在顶层。不传 `view` 时，`response-policy` 放进已有 `options`，zone 语句放在顶层。

`rpz_file` 沿用调用方给出的路径，默认 `/etc/bind/zones/db.<zone>`。这个 `file` 路径必须和同一份 `named.conf` 里已有 zone 的写法一致，它是容器内的挂载路径，不是 Git 仓库里的相对路径。

客户端封禁的 `allow-query` 必须把否定项放在前面，例如 `allow-query { !dodns_blocked_clients; internal_clients; };`。基础放行列表用 `allow_query_clients` 传入，不要假定名字一定是 `internal_clients`。BIND 取第一个匹配，否定项写在放行列表后面时不会生效。

顺序：

1. 在 GitOps DNS 仓库工作区修改区文件与 BIND 配置。
2. 先跑该仓库自己的校验与 render。校验失败就停，不要继续发布。
3. 提交并推送到该仓库的发布分支。
4. 推送成功之后，才在目标集群执行清单应用，然后滚动重启 `ds/<bind-daemonset>`（DaemonSet 名称以该仓库清单为准）。本说明不提供集群上下文、kubeconfig 或凭据。
5. 最后对权威节点做解析验证，确认新记录与 RPZ 行为。

巡检里的 DNS-SEC-001 只在配置按上述规则判定为开放递归时记为高危。从被允许递归的内网地址探测到 RA=1，不能单独升级为高危。没有配置文件，或 ACL 名称无法展开时，记为证据不足。配置存在但什么都没写，按默认 `localnets; localhost;` 视为受限，不是开放递归。

## 目的与边界
- 查什么：BIND / Unbound 配置语法、本机 53 端口监听、权威解析延迟、开放递归（DNS-SEC-001）、AXFR 区域传输暴露、RPZ / ACL 封控策略状态与 AliDNS 托管凭据就绪态。
- 不做什么：巡检脚本严格只读；不修改区文件或 BIND 配置，不输出 TSIG / `rndc.key` / AliDNS AccessKey Secret 明文。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`（纯 Python 3 零 `dig` 依赖）；受控变更经自带 MCP `mcp/server.py` 执行。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `dns.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `dns.local.listeners` | 本机 DNS 监听 | 正常监听 | 未检测到监听或不可读 | — | — |
| `dns.bind.checkconf` | BIND 配置校验 | `named-checkconf` 退出 0 | — | 校验失败 | 未安装 BIND 时跳过 |
| `dns.unbound.checkconf` | Unbound 配置校验 | `unbound-checkconf` 退出 0 | — | 校验失败 | 未安装 Unbound 时跳过 |
| `dns.resolution.scope` | 解析范围与延迟 | 全部域名解析正常 | 未配置待测域名或延迟偏高 | 解析失败 | 未配置时说明缺口 |
| `dns.security.open_recursion` | 开放递归检测 | 受限或禁用 | 证据不足 | 配置允许开放递归 | — |
| `dns.security.axfr` | AXFR 暴露检测 | 拒绝未授权传输 | — | 允许未授权 AXFR | — |
| `dns.security.blocking_policy` | RPZ / ACL 封控策略 | 策略有效且语法合法 | 未启用或待核查 | 策略语法错误 | — |
| `dns.alidns.credential` | AliDNS 凭据就绪态 | 已注入或无需使用 | 缺少托管凭据 | — | 不回显密钥 |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `dns_risk_total` | 项 | 风险发现合计 | KPI、趋势 |
| `dns_zones_total` | 个 | 巡检域名 / Zone 数量 | KPI |
| `dns_query_failed` | 个 | 解析失败数 | KPI、趋势 |
| `dns_latency_max_ms` | ms | 最大解析延迟 | KPI、分布图、趋势 |
| `dns_open_recursion` | 处 | 开放递归风险数 | KPI |
| `dns_axfr_exposed` | 处 | AXFR 暴露数 | KPI |
| `dns_blocklist_rules` | 条 | RPZ / ACL 封控规则数 | KPI、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块，顶层包含 `target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`findings[]`、`resources[]`、`charts[]`、`coverage_gaps[]`。

## 失败与降级
缺 `python3` 只输出 `dns.python3`（`warning`）；缺少 `named.conf` 或无法展开 ACL 时记入 `coverage_gaps[]`，不误报为开放递归，也不补 0。

## 页面呈现
「DNS 运行态势」KPI；「DNS 风险发现与覆盖缺口」；「域名与 Zone 资产明细」；「DNS 巡检检查项」；「DNS 风险与延迟分布」；「DNS 指标历史趋势」；「完整 DNS 巡检产物」。
