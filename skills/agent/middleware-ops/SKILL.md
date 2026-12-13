---
name: middleware-ops
description: 面向 Redis、Kafka、Elasticsearch 等常见中间件的只读健康检查、积压/慢查/认证排查与生产防阻塞红线
triggers:
  keywords: [redis, kafka, elasticsearch, es, rabbitmq, mq, nacos, consumer, lag, slowlog, jaas, sasl, 中间件, 消费积压]
  regex: "redis-cli|kafka-topics|kafka-consumer-groups|elasticsearch|_cluster/health|slowlog|jaas"
phase: [analyze]
priority: 17
max_tokens: 1000
requires: []
conflicts: []
---

本 Skill 专注**常见中间件（Redis / Kafka / Elasticsearch）运行态只读诊断与安全红线**。
关系型与文档型数据库查询与迁移走 `dosql` Skill，Nginx/站点部署与维护走 `nginx-ops` Skill，K8s 编排走 `k8s` Skill。

## Redis 只读诊断与禁区

- **健康与内存**：`INFO server`、`INFO memory`、`INFO clients`、`INFO replication`、`INFO stats`（关注 `used_memory_human`、`maxmemory_human`、`evicted_keys`、`connected_clients`、`rejected_connections`）。
- **慢查询与大 Key**：`SLOWLOG GET 20`；排查 Key 分布时用 `SCAN 0 COUNT 100` 或带节流的 `--bigkeys -i 0.1`。
- **生产红线**：
  - **严禁在生产 Redis 执行 `KEYS *`**（单线程阻塞整个实例导致全站雪崩）。
  - **严禁未经授权执行 `FLUSHDB` / `FLUSHALL` / `CONFIG SET` / `SHUTDOWN`**。
  - 连接认证时不得在命令行或输出中打印明文密码。

## Kafka 只读诊断与禁区

- **Broker / Topic / 消费积压**：
  - 先用带超时的 `timeout 15` 包裹所有 `kafka-*.sh` 命令，防止网络或 SASL 认证挂起卡死会话。
  - 列 Topic：`timeout 15 kafka-topics.sh --bootstrap-server <addr> --list`（有 SASL/SSL 时通过 `--command-config <client.properties>` 引用配置文件）。
  - 查消费积压：`timeout 15 kafka-consumer-groups.sh --bootstrap-server <addr> --describe --group <group>`，重点看 `LAG` 与 `CURRENT-OFFSET`。
- **SASL / JAAS 认证排障**：
  - 先核对 Broker 配置中 `listeners`、`advertised.listeners`、`sasl.enabled.mechanisms` 与 JAAS 配置路径是否存在；
  - **严禁读取或打印 JAAS/client.properties 中的明文密码**，也不要循环用不同账号暴力试密码。

## Elasticsearch 只读诊断与禁区

- **集群健康与分片**：`curl -fsS -m 5 <es>/_cluster/health?pretty`、`/_cat/nodes?v`、`/_cat/allocation?v`、`/_cat/shards?v | grep -E 'UNASSIGNED|INITIALIZING' | head -n 30`。
- **红黄灯排查顺序**：先看磁盘水位（默认 85%/90%/95% 触发只读块 `read_only_allow_delete`），再查 `/_cluster/allocation/explain` 获取未分配分片的精确原因。
- **生产红线**：所有 HTTP 探测必须带 `-m 5` 超时与返回行数上限；未获授权不执行 `DELETE` 索引或修改集群持久配置。
