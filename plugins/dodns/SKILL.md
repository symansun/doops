---
name: dodns
description: DoDNS 独立可安装插件包：零 dig 依赖核查 BIND/Unbound 状态、Zone 语法、开放递归、AXFR、RPZ/ACL 封控策略与解析延迟，并自带独立 stdio MCP Server 执行带备份与失败自动回滚的受控 DNS 变更及域名/IP 封禁控制。
entrypoint: scripts/inspect.sh
exec_mode: auto
---

# DoDNS 基础设施治理插件

本插件包为完全自包含的 DoOps 外部可安装插件（不耦合 DoOps 内核二进制或基础镜像），集成观测巡检脚本、资产目录 Schema（`plugin:dodns:zone`）与独立 stdio MCP Server（`mcp/server.py`）。

## 核心安全红线

1. **权威与递归分离**：BIND 权威节点须配置 `recursion no`；Unbound 递归器仅监听私有回环地址，禁止公网开放递归与未授权 AXFR。
2. **变更四步闭环与自动回滚**：所有 Zone 与 RPZ/ACL 写变更通过独立 MCP 自动完成「时间戳备份 → SOA 序列号递增 → `named-checkzone` / `named-checkconf` 校验 → 可选 `rndc reload` / `reconfig`」，校验或重载失败自动从备份逐字节还原（新建文件校验失败自动删除）。
3. **零明文凭据**：严禁在参数、提示词、资产目录或输出中携带 TSIG 密钥、`rndc.key` 或 AliDNS AccessKey Secret；云 DNS 仅通过 DoOps 托管 `opaqueSecret` 运行时 `0600` 文件注入。
4. **域名与 IP 封控边界及基础设施保护**：
   - **能力边界**：DNS 层可封控恶意域名解析（RPZ `qname`：`nxdomain` / `nodata` / `drop` / `sinkhole` / `passthru`）、解析结果中的 IP（RPZ `rpz-ip`）以及特定客户端 IP 的递归查询权限（RPZ `rpz-client-ip` 或 BIND ACL `acl_deny`）；**无法**阻断绕过 DNS 的直连 IP/端口流量（如直连矿池 `3333`/`14444`），直连流量必须在防火墙 / `iptables` / `NetworkPolicy` 侧处置。
   - **基础设施保护**：禁止封禁回环地址（`127.0.0.0/8`、`::1/128`）与 `0.0.0.0/0`；禁止宽泛封禁整段内网网段；对客户端 IP 封禁（`client_ip` / `acl_deny`）时，须传入已知 DNS 宿主/核心节点 IP 至 `protected_ips`（或配置 `DODNS_PROTECTED_IPS`）防止误断 CoreDNS 上游或宿主机全量解析。
   - **K8s ConfigMap / DaemonSet 变更规范**：当 BIND 通过 ConfigMap 挂载 `named.conf` 与区文件时，新增 `db.rpz.local` / `dodns-blocked-clients.acl` 须同步更新 ConfigMap 与 DaemonSet `volumeMounts`，并按副本逐个滚动或 `rndc reload` 验证后再处理下一副本。

## 自带 MCP 工具（`mcp/server.py`）

- **只读工具（6 个）**：`query`、`check_recursion`、`zone_render`、`zone_check`、`policy_status`、`blocklist_list`
- **受控变更工具（9 个）**：`record_add`、`record_replace`、`record_delete`、`alidns_ensure`、`rpz_init`、`block_domain`、`unblock_domain`、`block_ip`、`unblock_ip`
