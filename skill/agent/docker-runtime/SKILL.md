---
name: docker-runtime
description: 面向 Docker、Docker Compose 与 containerd/crictl 的容器运行态只读排障、日志/资源/存储诊断与安全维护规范
triggers:
  keywords: [docker, container, containerd, crictl, compose, 容器, 容器日志, 容器运行态]
  regex: "docker\\s+(ps|logs|inspect|stats|compose|system|exec)|crictl\\s+|containerd"
phase: [analyze, cleanup]
priority: 18
max_tokens: 1000
requires: []
conflicts: []
---

本 Skill 专注**容器运行态运维与排障**（Docker Engine、Docker Compose、containerd/`crictl`）。
Dockerfile 编写与镜像构建走 `image-build` Skill；Kubernetes 调度与 Helm 发布走 `k8s` Skill；虚机应用发布与回滚走 `vm-deploy` Skill，各司其职、不交叉越界。操作远端纳管宿主走 `mcp_doops_ssh_exec`，排查 K8s 节点本地 `crictl` 按 `shell` Skill 经宿主机只读通道执行。

## 运行时识别与只读排查顺序

先确认目标节点实际使用的容器运行时，不要盲猜 `docker` 一定存在（K8s 节点常仅装 `containerd` + `crictl`）：

| 排查目标 | Docker CLI | containerd / K8s 节点 (`crictl`) | 说明与避坑 |
|---|---|---|---|
| 查容器状态与退出码 | `docker ps -a --format 'table {{.Names}}\t{{.Status}}\t{{.Image}}'` | `crictl ps -a` | 关注 `Exited (137)`（OOM/SIGKILL）、`Exited (143)`（SIGTERM）、`Restarting` |
| 查崩溃/OOM/挂载详情 | `docker inspect --format '{{json .State}}' <c>` | `crictl inspect -o go-template --template '{{.status.state}} exit={{.status.exitCode}} reason={{.status.reason}}' <id>` | 优先看 `OOMKilled`、`ExitCode`、`Error`、`RestartCount`；**禁止裸跑未过滤的 `crictl inspect <id>` 或打印 `.Config.Env` / `.info.config.envs` / `.info.runtimeSpec.process.env`**（防泄漏密钥）；需看更多 CRI 字段时经 `python3` 剔除 `envs`/`env` 后再输出 |
| 查日志 | `docker logs --tail 200 --timestamps <c>` | `crictl logs --tail=200 <id>` | **必须带 `--tail` 或 `--since`**，严禁不加限制全量输出 GB 级日志 |
| 查实时资源 | `docker stats --no-stream` | `crictl stats` | 必须加 `--no-stream`，防止阻塞会话超时 |
| 查 Compose 服务 | `docker compose ps` / `docker compose logs --tail 100 <svc>` | — | 优先用 `docker compose`（V2），缺 V2 时再回退 `docker-compose`；先确认 `compose.yaml` / `docker-compose.yml` 所在目录 |
| 查镜像与磁盘占用 | `docker system df -v` | `crictl images` + `timeout 15 du -xh --max-depth=1 /var/lib/containerd` | `du` 必须带 `timeout` 与 `--max-depth=1` 防 overlayfs 阻塞；排查磁盘爆满时优先检查 `/var/lib/docker/containers/*/*-json.log` 与 `/var/log/pods/*/*/*.log` |

## 高频问题定位清单

1. **容器反复重启（Restarting / Exit 137 / 139 / 1）**：
   - 先查 `.State.OOMKilled` 与退出码，再看 `--tail 200` 日志；`Exit 137` 且 `OOMKilled=true` 属于内存上限不足或应用内存泄漏（Java 应用转 `java-ops` Skill 排查）。
2. **容器日志撑爆宿主机磁盘**：
   - 先统计 `/var/lib/docker/containers/*/*-json.log` 或 `/var/log/pods/` 大小，确认 daemon 是否配置 `log-opts: max-size / max-file`；
   - **禁止直接 `rm` 正在写入的 json-file 日志**（Docker 仍持有文件描述符，空间不会释放）；在 `--apply` 或用户明确授权清理时使用 `truncate -s 0 <log-path>` 安全截断，并建议补充 `log-opts`。
3. **容器网络/端口不通**：
   - 核对 `docker port <c>`、容器网络模式（`bridge`/`host`）与宿主机监听端口（`ss -lntp`），区分容器内未监听 `0.0.0.0` 还是宿主机防火墙拦截。
4. **授权下的常规日常运维（仅 `--apply` 或明确授权）**：
   - 变更前记录当前容器镜像 `RepoDigest` 便于回滚；单容器重启 `docker restart <c>`，Compose 服务重建 `docker compose up -d --no-deps <svc>`，随后核验 `docker ps`、`docker inspect --format '{{.State.Status}}{{if .State.Health}} {{.State.Health.Status}}{{end}}' <c>` 与 `--tail 50` 日志（用 `if .State.Health` 避免无 `HEALTHCHECK` 容器模板报错）。

## 生产安全红线

- **严禁输出敏感环境变量**：排查配置时仅列环境变量键名（如 `docker inspect --format '{{range .Config.Env}}{{index (split . "=") 0}}{{"\n"}}{{end}}' <c>`，或用 `python3` 解析仅打印键名，不依赖镜像未预装的 `jq`），绝不打印密码、Token、私钥值。
- **严禁未经授权执行破坏性清理**：不得自行运行 `docker system prune -a --volumes`、`docker rm -f`、`docker volume rm`；仅在 `--apply` 或用户明确授权范围内执行，且清理前先列出待删除对象与可释放空间。
- **不直接把容器内调试当持久变更**：容器内临时改文件在重建后会丢失，修复必须落回镜像/Compose 配置/挂载卷。
