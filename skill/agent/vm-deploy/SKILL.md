---
name: vm-deploy
description: 面向虚机与物理机的应用发布与回滚操作规范（Spring Boot Jar + systemd、Docker Compose、静态站点目录）；与 Kubernetes Helm 发布完全解耦
triggers:
  keywords: [虚机发布, 物理机发布, vm-deploy, systemd发布, compose发布, 虚机回滚]
  regex: "vm-deploy|(?:部署|发布|上线|回滚).*(?:systemd|jar|compose|虚机|物理机)"
phase: [analyze, deploy, cleanup]
priority: 14
max_tokens: 1400
requires: []
conflicts: []
---

# 虚机应用发布与回滚（vm-deploy）

本 Skill 仅覆盖 **Linux 虚机 / 物理机 / 独立容器宿主** 上的应用发布与回滚；Kubernetes Helm 发布走 `k8s` + `mcp_doops_helm`，Nginx 建站、虚拟主机与 TLS 配置维护走 `nginx-ops` Skill，纯只读容器/JVM 排障走 `docker-runtime` / `java-ops` Skill。操作远端纳管主机时统一通过 `mcp_doops_ssh_exec` 执行。

## 1. 适用场景与发布前核对
在执行任何变更前（仅在 `--apply` 或用户明确授权时写入；只读排查/方案请求严禁变更），先通过 `mcp_doops_inventory_search` 核对当前用户可见范围内的目标机器、业务系统、代码仓库与受管凭据名（不猜 IP 或凭据名、不索要明文密码），再只读确认 4 项事实：
1. **部署形态**：`systemd` 服务（Jar / 二进制）、`docker compose` 项目（自动识别 `compose.yaml` / `compose.yml` / `docker-compose.yml`），或静态资源目录。
2. **当前运行状态与健康入口**：服务名、运行用户（属主/权限）、工作目录、监听端口、`curl -fsS --max-time 5` 健康检查 URL；注意不要直接打印 `systemctl cat` / `systemctl show` 中含密钥的 `Environment=` 字段。
3. **产物来源与完整性**：确认新包路径存在且非空，计算并记录 `sha256sum`；有期望摘要时严格比对，不一致立即中止。
4. **磁盘余量**：`df -h <部署目录> <备份目录>`，确保剩余空间足以容纳新版本 + 至少 1 份完整备份（建议余量 ≥ 2× 产物大小且磁盘占用 < 90%）。

## 2. 标准五步发布流程（强制备份与自动回滚）

### 2.1 Spring Boot Jar / 二进制 + systemd
1. **校验产物**：`sha256sum <new.jar>`，并用可移植命令验证压缩包完整：`python3 -m zipfile -t <new.jar>`（或 `jar tf <new.jar> >/dev/null`，不假设极简主机装有 `unzip`）；确认新产物属主与权限匹配 `systemd` 服务运行用户（必要时 `chown`/`chmod`）。
2. **备份当前版本**：若当前为软链，记录 `readlink -f <current/app.jar>`；若为普通文件，复制备份为 `<app>.jar.bak.<YYYYMMDD-HHMMSS>`，保留最近 3~5 个历史版本。
3. **原子切换**：优先在同目录下使用临时软链 + `mv -Tf` 原子替换（`ln -sfn <releases/app-v2.jar> <current/app.jar.tmp> && mv -Tf <current/app.jar.tmp> <current/app.jar>`），避免 `cp` 覆盖运行中 Jar 导致 `ZipException`。
4. **重启与有界健康检查**：
   - `systemctl restart <service>`
   - 有界循环检查（最多 30~60s，例如每 3s 检查一次最多 15 次）：`systemctl is-active --quiet <service>` 且 `curl -fsS --max-time 3 http://127.0.0.1:<port><health_path>` 返回 `200`。
5. **失败自动回滚与升级止损**：健康检查超时或失败时，立即采集 `journalctl -u <service> -n 60 --no-pager` 保存现场，随后切回备份版本并 `systemctl restart <service>`，重新验证旧版恢复 `active` + HTTP `200`；若回滚本身也失败，立即停止重试并如实升级回报现场日志与状态，在结论中同时汇报「新版本失败原因 + 回滚恢复结果」。

### 2.2 Docker Compose 服务发布
1. **备份配置与固定当前镜像 `RepoDigest`**：识别实际编排文件（`compose.yaml` / `docker-compose.yml`），备份为 `<compose-file>.bak.<ts>`，并记录变更前容器实际运行的不可变 `RepoDigest`（`docker inspect --format '{{index .RepoDigests 0}}' <container>`）及 `docker compose ps` 状态，防止可变 tag 被远端覆盖后无法回滚。
2. **校验与拉取镜像**：先 `docker compose config -q` 校验语法，再 `docker compose pull <service>`（严禁在生产无摘要记录的情况下覆盖 `latest` 后无退路）。
3. **滚动/重建**：`docker compose up -d --no-deps <service>`（单服务更新，避免误重启同栈数据库/Redis）。
4. **健康验证与摘要回滚**：等待容器 `running` 且 `healthy`（或端口/HTTP 探测通过）；失败时采集 `docker compose logs --tail=80 <service>`，优先按变更前记录的不可变 `RepoDigest`（配合临时 override 文件指定 `image: <repo@sha256:...>`）或备份配置重新 `up -d --no-deps <service>` 并复核恢复；回滚失败立即止损上报。

### 2.3 静态资源目录发布（前端 dist / Web 资源）
1. **禁止原地 `rm -rf` 后再拷**：先解压到同分区新目录 `<site_root>/releases/<ts>` 并校验 `index.html` 存在（涉及 Nginx 站点配置与 TLS 时遵循 `nginx-ops` Skill）。
2. **原子切换**：`ln -sfn <site_root>/releases/<ts> <site_root>/current.tmp && mv -Tf <site_root>/current.tmp <site_root>/current`。
3. **验证与回滚**：本地 `curl -fsSI --max-time 5 -H "Host: <domain>" http://127.0.0.1:<port>/`（或 `--resolve`）校验 `200`；异常时将 `current` 符号链接原子切回上一个 release 目录。

## 3. 生产红线
- 严禁在未保留上一版本备份或 `RepoDigest` 的情况下覆盖或删除运行中二进制/Jar/配置。
- 严禁在输出中打印 `.env`、`application-prod.yml` 或 `systemctl cat`/`show` `Environment=` 中的密码、密钥或 Token。
- 禁止使用 `kill -9` 代替 `systemctl stop/restart`（除非进程已僵死且优雅停机超时），防止连接中断与数据损坏。
- 任何一次发布或回滚结束，必须输出真实证据：**旧版/新版 sha256 或 `RepoDigest`、切换动作、健康检查结果、回滚状态（如触发）**。
