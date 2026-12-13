---
name: docker-runtime
description: 面向 Docker、Docker Compose 与 containerd/crictl 的容器运行态只读排障、日志/资源/存储诊断与安全维护规范
triggers:
  keywords: [docker, container, containerd, crictl, nerdctl, compose, 容器, 容器日志, OOMKilled, 重启]
  regex: "docker\\s+(ps|logs|inspect|stats|compose|system|exec)|crictl\\s+|nerdctl\\s+|containerd"
phase: [analyze, cleanup]
priority: 18
max_tokens: 1000
requires: []
conflicts: []
---

本 Skill 专注**容器运行态运维与排障**（Docker Engine、Docker Compose、containerd/`crictl`/`nerdctl`）。
Dockerfile 编写与镜像构建走 `image-build` Skill；Kubernetes 调度与 Helm 发布走 `k8s` Skill，各司其职、不交叉越界。

## 运行时识别与只读排查顺序

先确认目标节点实际使用的容器运行时，不要盲猜 `docker` 一定存在（K8s 节点常仅装 `containerd` + `crictl`）：

| 排查目标 | Docker CLI | containerd / K8s 节点 (`crictl`) | 说明与避坑 |
|---|---|---|---|
| 查容器状态与退出码 | `docker ps -a --format 'table {{.Names}}\t{{.Status}}\t{{.Image}}'` | `crictl ps -a` | 关注 `Exited (137)`（OOM/SIGKILL）、`Exited (143)`（SIGTERM）、`Restarting` |
| 查崩溃/OOM/挂载详情 | `docker inspect --format '{{json .State}}' <c>` | `crictl inspect <id>` | 优先看 `OOMKilled`、`ExitCode`、`Error`、`RestartCount`；**禁止直接打印完整 `.Config.Env`**（防泄漏密钥） |
| 查日志 | `docker logs --tail 200 --timestamps <c>` | `crictl logs --tail=200 <id>` | **必须带 `--tail` 或 `--since`**，严禁不加限制全量输出 GB 级日志 |
| 查实时资源 | `docker stats --no-stream` | `crictl stats` | 必须加 `--no-stream`，防止阻塞会话超时 |
| 查 Compose 服务 | `docker compose ps` / `docker compose logs --tail 100 <svc>` | — | 优先用 `docker compose`（V2），缺 V2 时再回退 `docker-compose`；先确认 `compose.yaml` 所在目录 |
| 查镜像与磁盘占用 | `docker system df -v` | `crictl images` + `du -sh /var/lib/containerd/*` | 排查磁盘爆满时优先检查 json-file 容器日志大小（`/var/lib/docker/containers/*/*-json.log`） |

## 高频问题定位清单

1. **容器反复重启（Restarting / Exit 137 / 139 / 1）**：
   - 先查 `.State.OOMKilled` 与退出码，再看 `--tail 200` 日志；`Exit 137` 且 `OOMKilled=true` 属于内存上限不足或应用内存泄漏（Java 应用转 `java-ops` Skill 排查）。
2. **容器日志撑爆宿主机磁盘**：
   - 先统计 `/var/lib/docker/containers/*/*-json.log` 大小，确认 daemon 是否配置 `log-opts: max-size / max-file`；
   - **禁止直接 `rm` 正在写入的 json-file 日志**（Docker 仍持有文件描述符，空间不会释放）；在用户明确授权清理时使用 `truncate -s 0 <log-path>` 安全截断，并建议补充 `log-opts`。
3. **容器网络/端口不通**：
   - 核对 `docker port <c>`、容器网络模式（`bridge`/`host`）与宿主机监听端口（`ss -lntp`），区分容器内未监听 `0.0.0.0` 还是宿主机防火墙拦截。
4. **授权下的常规日常运维**：
   - 当用户明确要求重启或重建服务时，按标准流程执行并在变更后复核健康态：单容器用 `docker restart <c>`，Compose 服务用 `docker compose up -d --no-deps <svc>`，随后核验 `docker ps`、`docker inspect --format '{{.State.Status}} {{.State.Health.Status}}'` 与 `--tail 50` 日志。

## 生产安全红线

- **严禁输出敏感环境变量**：排查配置时只列环境变量键名（如 `jq -r '.[0].Config.Env[] | split("=")[0]'`），绝不打印密码、Token、私钥值。
- **严禁未经授权执行破坏性清理**：不得自行运行 `docker system prune -a --volumes`、`docker rm -f`、`docker volume rm`；仅在用户明确授权变更范围内执行，且清理前先列出待删除对象与可释放空间。
- **不直接把容器内调试当持久变更**：容器内临时改文件在重建后会丢失，修复必须落回镜像/Compose 配置/挂载卷。
