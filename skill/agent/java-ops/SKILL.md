---
name: java-ops
description: 面向 Java/JVM 应用的容器化内存规范、CPU 飙高/线程死锁/GC/OOM 线上只读排障与生产安全红线
triggers:
  keywords: [java, jvm, jdk, jre, jstack, jstat, jcmd, jmap, gc, oom, OutOfMemoryError, FullGC, heap, 堆内存, 死锁, tomcat]
  regex: "java\\s+|jstack|jstat|jcmd|jmap|OutOfMemory|Full\\s*GC|MaxRAMPercentage|Metaspace"
phase: [analyze]
priority: 16
max_tokens: 1200
requires: []
conflicts: []
---

本 Skill 专注 **Java / JVM 应用运行态诊断与容器化参数审查**。
镜像打包走 `image-build` Skill，K8s 资源与探针管理走 `k8s` Skill，数据库慢查询走可选 `dosql` 插件；远端业务主机经 `mcp_doops_inventory_search` 与 `mcp_doops_ssh_exec` 只读排查。

## 容器化 JVM 内存与启动参数核查

查进程启动参数或 JVM 属性时，**必须在 Shell 管道内先脱敏再输出**（避免明文 `-D*password*`/`*secret*`/`*token*`/`*key*` 进入 stdout 与审计日志）：

```bash
ps -eo pid,user,args | awk '/[j]ava/' | \
  sed -E 's/([A-Za-z0-9_.-]*(password|passwd|secret|token|api[_-]?key|access[_-]?key)[=:])[^[:space:]]+/\1[REDACTED]/gi'
timeout 15 jcmd <pid> VM.flags | \
  sed -E 's/([A-Za-z0-9_.-]*(password|passwd|secret|token|api[_-]?key|access[_-]?key)[=:])[^[:space:]]+/\1[REDACTED]/gi'
```

重点核对以下容器化参数：

| 核查项 | 推荐实践 | 常见隐患 |
|---|---|---|
| 堆内存上限 | 容器环境优先 `-XX:MaxRAMPercentage=70.0`（或显式 `-Xmx` 留出 25%–30% 给 Metaspace / DirectMemory / 线程栈 / OS） | 堆上限设到 90%+ 或不设上限导致被 cgroup OOMKill（Pod 出现 `OOMKilled` 但无 `OutOfMemoryError`） |
| 堆外与元空间 | 显式设置 `-XX:MaxMetaspaceSize`、`-XX:MaxDirectMemorySize` | 元空间或 Netty 堆外内存无限增长引发容器 OOM |
| OOM 现场保留 | `-XX:+HeapDumpOnOutOfMemoryError -XX:HeapDumpPath=<独立持久卷/PVC 路径>/heapdump.hprof` + `-XX:+ExitOnOutOfMemoryError` | 写到容器 `/tmp`（常为 `tmpfs` 占 RAM 或受限于 `ephemeral-storage`）易触发驱逐或重启丢失现场 |
| JDK 版本兼容 | JDK 8u191+ / JDK 11+ / JDK 17+ / JDK 21+ 才原生感知 cgroup 内存限制 | 老版本 JDK 8 读取宿主机总内存导致容器秒 OOM |

## 线上只读排查标准流程（低开销优先）

在容器或宿主机排查前先确认 `jcmd` / `jstack` / `jstat` 是否存在（精简 JRE 镜像可能仅含 `java`，缺失时说明 `coverage_gaps` 并优先查日志、GC 日志与 `/actuator/health` 指标，不擅自在线安装 JDK）。注意 `jcmd`/`jstack` 必须在目标 JVM 所在 PID 命名空间内（`kubectl exec` / `docker exec` / 宿主机 `nsenter`）并以 **JVM 进程相同 UID** 执行（否则 Attach socket 报权限错），且一律加 `timeout 15` 防止 JVM 处于 safepoint / Full GC 时挂起：

1. **CPU 飙高 / 线程死锁定位**：
   - 第一步找实时最耗 CPU 的线程：`top -H -b -n 2 -d 1 -p <pid> | tail -n 30`（取第二帧瞬时 CPU，避免 `-n 1` 仅反映开机累计值，记录高占用 `TID`）。
   - 第二步将十进制 `TID` 转为小写十六进制：`printf '%x\n' <TID>`。
   - 第三步有界抓线程栈并定位：`timeout 15 jcmd <pid> Thread.print | grep -A 30 -E "nid=0x<hex>|Found one Java-level deadlock"`（或同等有界 `jstack <pid>`），避免全量刷屏数千行。
   - 对比间隔 3–5 秒抓两次栈，区分瞬时抖动与持续热点/死锁。
2. **GC 抖动 / 内存持续上涨**：
   - 采样 GC 统计：`timeout 15 jstat -gcutil <pid> 1000 5`（必须限定采样次数与超时，严禁无限循环阻塞）。
   - 重点看 `O`（老年代使用率）、`M`（元空间）、`FGC`（Full GC 次数）与 `FGCT`（Full GC 耗时）；`O` 接近 100% 且 `FGC` 频发即为堆内存压力。
   - 查看堆概要：`timeout 15 jcmd <pid> GC.heap_info` 或 `timeout 15 jcmd <pid> VM.native_memory summary`（若开启 NMT）。
3. **Spring Boot / 应用健康检查**：
   - 若应用开放了本机 Actuator，可只读探测 `curl -fsS --max-time 5 http://127.0.0.1:<port>/actuator/health` 与 `/actuator/metrics/jvm.memory.used`（**严禁读取或打印 `/actuator/env`、`/actuator/configprops` 明文配置，严禁下载 `/actuator/heapdump`**）。

## 生产安全红线

- **严禁随意执行 `jmap -dump:live` 或 `jcmd <pid> GC.heap_dump`**：会触发 Full GC 与长时间 STW（大堆可能卡死数秒至数十秒，导致线上探针超时摘流）；仅在用户明确授权、确认持久卷空间大于堆大小且摘流或可接受停顿时执行。
- **严禁对生产进程执行不带次数与超时的 `jstat` / `top` / `jcmd`**：必须加采样次数与 `timeout`，防止命令挂起超时。
- **严禁裸输出进程参数或属性中的凭据**：查看 `ps`、`VM.flags`、`VM.system_properties` 或 `application.yml` 时必须在命令管道内过滤脱敏 `-D*password*`、`*secret*`、`*token*`、`*key*`，绝不原样输出明文秘密。
