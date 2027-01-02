---
name: middleware-ops
description: 面向 Redis、Kafka、Elasticsearch 等常见中间件的只读健康检查、积压/慢查/认证排查与生产防阻塞红线
triggers:
  keywords: [redis, kafka, elasticsearch, consumer, lag, slowlog, jaas, sasl, 中间件, 消费积压]
  regex: "redis-cli|kafka-topics|kafka-consumer-groups|elasticsearch|_cluster/health|slowlog|jaas"
phase: [analyze]
priority: 17
max_tokens: 1000
requires: []
conflicts: []
---

本 Skill 专注 **Redis / Kafka / Elasticsearch 运行态只读诊断与生产防阻塞红线**。
关系型与文档型数据库查询与迁移走可选 `dosql` 插件，Nginx/站点部署与维护走 `nginx-ops` Skill，K8s 编排走 `k8s` Skill。排查前用 `mcp_doops_inventory_search` 核实实例地址、所属主机与受管凭据名；跨主机排查经 `mcp_doops_ssh_exec` 执行；目标缺少客户端工具或未绑定鉴权凭据时如实写入 `coverage_gaps`，绝不假绿或暴力试密码。

## Redis 只读诊断与禁区

- **健康与内存**：使用有界命令 `timeout 10 redis-cli --no-auth-warning -h <host> -p <port> INFO server`（以及 `memory`、`clients`、`replication`、`stats`），关注 `used_memory_human`、`maxmemory_human`、`evicted_keys`、`connected_clients`、`rejected_connections`。
- **慢查询与大 Key（防阻塞红线）**：
  - `timeout 10 redis-cli --no-auth-warning -h <host> -p <port> SLOWLOG GET 20`：注意慢查询参数可能包含业务 Token/会话值，输出前必须截断或脱敏敏感参数。
  - 排查 Key 分布优先用小批量 `SCAN 0 COUNT 100`；**仅在从库（replica）或明确评估低峰影响时使用 `--bigkeys`，且必须加 `timeout 30` 与节流间隔**（`timeout 30 redis-cli --no-auth-warning -h <replica-host> -p <port> --bigkeys -i 0.1`），严禁对主库运行无界 `--bigkeys` 导致长时阻塞或会话挂死。
- **生产与凭据红线**：
  - **严禁在生产 Redis 执行 `KEYS *`**（单线程阻塞整个实例导致全站雪崩）。
  - **严禁未经授权执行 `FLUSHDB` / `FLUSHALL` / `CONFIG SET` / `SHUTDOWN`**。
  - **严禁通过命令行 `redis-cli -a <password>` 传入明文密码**（会暴露于 `ps` 与审计日志）；统一通过受管凭据通道（`mcp_doops_skill_exec` / `DOOPS_CRED_FILE_*` 或环境注入 `REDISCLI_AUTH`）鉴权，绝不打印明文密码。

## Kafka 只读诊断与禁区

- **Broker / Topic / 消费积压**：
  - 先确认 `kafka-*.sh` 实际位置（可能在 `/opt/kafka/bin/` 或需通过 `kubectl exec` / `docker exec` 进入 Kafka 容器执行），缺失时记入 `coverage_gaps`。
  - 用 `timeout 15` 包裹所有 `kafka-*.sh` 命令，防止网络或 SASL 认证挂起卡死会话。
  - 列 Topic：`timeout 15 kafka-topics.sh --bootstrap-server <addr> --list`（有 SASL/SSL 时通过 `--command-config <client.properties>` 引用配置文件）。
  - 查消费积压：`timeout 15 kafka-consumer-groups.sh --bootstrap-server <addr> --describe --group <group>`，重点看 `LAG` 与 `CURRENT-OFFSET`。
- **SASL / JAAS 认证排障**：
  - 先核对 Broker 配置中 `listeners`、`advertised.listeners`、`sasl.enabled.mechanisms` 与 JAAS 配置文件路径是否存在；
  - **严禁读取或打印 JAAS / `client.properties` 中的明文密码**，也不要循环用不同账号试探口令。

## Elasticsearch 只读诊断与禁区

- **集群健康与分片（兼容 `set -o pipefail`）**：
  - `curl -fsS --connect-timeout 3 -m 5 <es>/_cluster/health?pretty`
  - `curl -fsS --connect-timeout 3 -m 5 <es>/_cat/nodes?v`
  - `curl -fsS --connect-timeout 3 -m 5 <es>/_cat/allocation?v`
  - 未分配分片筛选（用 `awk` 替代 `grep`，确保健康集群 0 异常分片时在 `pipefail` 下正常返回 0）：
    `curl -fsS --connect-timeout 3 -m 5 <es>/_cat/shards?v | awk 'NR==1 || $4=="UNASSIGNED" || $4=="INITIALIZING"' | head -n 30`
- **红黄灯排查顺序**：先看磁盘水位（默认 85%/90%/95% 触发只读块 `read_only_allow_delete`），再查 `/_cluster/allocation/explain` 获取未分配分片的精确原因。
- **生产与凭据红线**：所有 HTTP 探测必须带 `--connect-timeout 3 -m 5` 与返回行数上限；严禁在命令行 `curl -u user:pass` 明文传密（认证凭据走受管 `0600` 凭据文件 `-K` 或 `mcp_doops_skill_exec`）；未获授权不执行 `DELETE` 索引或修改集群持久配置。
