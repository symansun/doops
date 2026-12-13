---
name: vm-deploy
description: 面向虚机与物理机的应用发布与回滚操作规范（Spring Boot Jar + systemd、Docker Compose、静态站点目录）；与 Kubernetes Helm 发布完全解耦
triggers:
  keywords: [虚机发布, 物理机发布, systemd, jar, docker compose, 回滚, vm-deploy]
  regex: "vm-deploy|systemd|docker\\s+compose|\\.jar"
phase: [analyze, deploy, cleanup]
priority: 14
max_tokens: 1400
requires: []
conflicts: []
---

# 虚机应用发布与回滚（vm-deploy）

本 Skill 仅覆盖 **Linux 虚机 / 物理机 / 独立容器宿主** 上的应用发布与回滚；Kubernetes Helm 发布走 `k8s` + `mcp_doops_helm`，Nginx 建站、虚拟主机与 TLS 配置维护走 `nginx-ops` Skill（原生 `Bash`）。

## 1. 适用场景与发布前核对
在执行任何变更前（需 `--apply` 或用户明确授权），先通过 `mcp_doops_inventory_search` 核对当前用户可见范围内的目标机器、业务系统、代码仓库与受管凭据名（不猜 IP 或凭据名、不索要明文密码），再只读确认 4 项事实：
1. **部署形态**：`systemd` 服务（Jar / 二进制）、`docker compose` 项目，或静态资源目录。
2. **当前运行状态与健康入口**：服务名、工作目录、监听端口、`curl -fsS` 健康检查 URL。
3. **产物来源与完整性**：确认新包路径存在且非空，计算并记录 `sha256sum`；有期望摘要时严格比对，不一致立即中止。
4. **磁盘余量**：`df -h <部署目录> <备份目录>`，确保剩余空间足以容纳新版本 + 至少 1 份完整备份（建议余量 ≥ 2× 产物大小且磁盘占用 < 90%）。

## 2. 标准五步发布流程（强制备份与自动回滚）

### 2.1 Spring Boot Jar / 二进制 + systemd
1. **校验产物**：`sha256sum <new.jar>`，`unzip -t <new.jar> >/dev/null`（验证压缩包完整）。
2. **备份当前版本**：记录当前 symlink 指向或将当前运行包复制为 `<app>.jar.bak.<YYYYMMDD-HHMMSS>`，保留最近 3~5 个历史版本。
3. **原子切换**：优先使用符号链接原子替换（`ln -sfn <releases/app-v2.jar> <current/app.jar.tmp> && mv -Tf <current/app.jar.tmp> <current/app.jar>`），避免 `cp` 覆盖运行中 Jar 导致 `ZipException`。
4. **重启与健康检查**：
   - `systemctl restart <service>`
   - 循环检查（最多 30~60s）：`systemctl is-active --quiet <service>` 且 `curl -fsS --max-time 3 http://127.0.0.1:<port><health_path>` 返回 `200`。
5. **失败自动回滚**：健康检查超时或失败时，立即采集 `journalctl -u <service> -n 60 --no-pager` 保存现场，随后切回备份版本并 `systemctl restart <service>`，重新验证旧版恢复 `active` + HTTP `200`，在结论中同时如实报告「新版本失败原因 + 回滚恢复结果」。

### 2.2 Docker Compose 服务发布
1. **备份配置与当前镜像摘要**：`cp docker-compose.yml docker-compose.yml.bak.<ts>`，并记录 `docker compose ps --format json` 与当前镜像 `RepoDigests`。
2. **拉取/验证镜像**：先 `docker compose config -q` 校验语法，再 `docker compose pull <service>`（严禁在生产无摘要校验地覆盖 `latest` 后无退路）。
3. **滚动/重建**：`docker compose up -d --no-deps <service>`（单服务更新，避免误重启同栈数据库/Redis）。
4. **健康验证**：等待容器 `running` 且 `healthy`（或端口/HTTP 探测通过），失败时读取 `docker compose logs --tail=80 <service>` 并切回备份配置/旧镜像标签重新 `up -d`。

### 2.3 静态资源目录发布（前端 dist / Web 资源）
1. **禁止原地 `rm -rf` 后再拷**：先解压到同分区新目录 `<site_root>/releases/<ts>` 并校验 `index.html` 存在。
2. **原子切换**：`ln -sfn <site_root>/releases/<ts> <site_root>/current.tmp && mv -Tf <site_root>/current.tmp <site_root>/current`。
3. **验证与回滚**：本地 `curl -fsSI http://127.0.0.1:<port>/` 校验 `200`；异常时将 `current` 符号链接原子切回上一个 release 目录。

## 3. 生产红线
- 严禁在未保留上一版本备份的情况下覆盖或删除运行中二进制/Jar/配置。
- 严禁在输出中打印 `.env`、application-prod.yml、systemd `Environment=` 中的密码、密钥或 Token。
- 禁止使用 `kill -9` 代替 `systemctl stop/restart`（除非进程已僵死且优雅停机超时），防止连接中断与数据损坏。
- 任何一次发布或回滚结束，必须输出真实证据：**旧版/新版 sha256 或镜像摘要、切换动作、健康检查结果、回滚状态（如触发）**。
