---
name: nginx-ops
description: 面向 Nginx/OpenResty 与 Ingress-Nginx 的多站点发布（静态/SPA/反代/HTTPS）、安全变更、TLS 证书与 502/504/413 排障
triggers:
  keywords: [nginx, openresty, 网站, 建站, 部署网站, 发布网站, 站点, 反向代理, 反代, 证书, https, tls, ssl, 502, 504, 413, 499, upstream, server_name, proxy_pass, certbot, acme, ingress]
  regex: "nginx\\s+-[tTs]|openresty|proxy_pass|server_name|ssl_certificate|certbot|acme\\.sh|sites-enabled|conf\\.d"
phase: [analyze, deploy, cleanup]
priority: 18
max_tokens: 2400
requires: []
conflicts: []
---

本 Skill 专注**动态多站点发布与统一 Nginx/OpenResty 网关运维**：让一台独立业务主机、Docker 宿主或 K8s 集群通过**统一 80/443 入口动态热插拔多个网站**，静态站、前后端分离站、容器服务、本机进程（Node/Java/Python/Go）与内网服务安全共存。所有操作使用原生工具（`nginx` / `openresty` / `docker` / `kubectl` / `curl` / `openssl` / `certbot` / `acme.sh`）执行；远端纳管业务主机经 `mcp_doops_ssh_exec` 操作。

## 0. 权限闸门（`check`/`plan` 只读 vs `--apply` 变更）

- **`check` / `plan` 模式（默认只读）**：对应 `doops web --mode check|plan` 或普通只读排查请求，**严格只读**——仅做环境探测、台账核对、配置/站点冲突扫描与变更/回滚计划输出，严禁写入 `.conf`、切换软链、签发/修改证书、安装软件或执行 `reload`。
- **`--apply` 变更模式**：仅当调用方传入 `--apply`（如 `doops web --mode apply` / `ask --apply`）或用户在对话中明确授权具体建站、变更、回滚或下线操作时，才执行写入，并强制走第 3 节变更安全闭环。
- **严禁在 DoOps Agent 自身容器内安装 Nginx 或常驻网站**：DoOps Agent 是无状态容器，会定期升级重建并清理本地部署；Nginx 安装与建站仅允许在独立业务宿主机/虚机或目标 K8s 集群工作负载中执行。

### 核心目标：统一入口 + 多站点动态共存
- **单入口多站点共存**：80/443 由统一 Nginx（或 K8s Ingress）承接，每个站点独占独立配置 `conf.d/<site>.conf`（按 `server_name` 或同域子路径 `/app-a/` 共存）。
- **动态热插拔不中断老站**：新增、更新、回滚或下线只动该站配置与目录，经 `nginx -t && nginx -s reload` 平滑热加载，绝不重启 Nginx 或修改无关站点。
- **后端端口自动隔离**：新容器或后端进程仅监听 `127.0.0.1:<空闲端口>`（用 `ss -lnt` 挑空闲端口），统一经 Nginx 对外暴露。
- **全局共存台账核查（严禁吞错）**：部署前按已识别的运行形态扫描生效站点（宿主机直接跑 `nginx -T`、容器跑 `docker exec <c> nginx -T`、K8s 跑 `kubectl -n <ns> exec <controller-pod> -- nginx -T | grep -n -C 2 <domain>`），**禁止使用 `nginx -T 2>/dev/null` 掩盖权限不足、配置损坏或二进制缺失错误**；扫描失败必须如实停止并回报错误。
- **内网站点在线直达**：无公网 IP/DNS 且接入 `tunnel-gateway` 时，部署后告知监听端口，由用户在控制台「网站工作台 → 在线端口与内部站点直达」一键签发授权链接访问。

## 1. 环境形态探测与平台台账核对（所有操作第一步）

排查或变更前，若涉及网站名称、域名、反代网关或证书归属，**先调用 `mcp_doops_inventory_search`（在当前用户授权范围内）检索网站、机器与凭据元数据**，核实所属业务系统、归属主机与反代位置；再在目标机只读确认 Web 运行形态：

```bash
which nginx openresty 2>/dev/null || true; \
ss -lntp 2>/dev/null | grep -E ':80\b|:443\b' || true; \
systemctl is-active nginx openresty 2>/dev/null || true; \
docker ps --format '{{.Names}}\t{{.Image}}\t{{.Ports}}' 2>/dev/null | grep -iE 'nginx|openresty|caddy|traefik' || true
```

按探测结果选择执行方式：
- **宿主机 Nginx / OpenResty**：通过 `nginx -V 2>&1` 确认主配置路径（常见 `/etc/nginx/conf.d/`、`/etc/nginx/sites-available/`、`/usr/local/nginx/conf/`、`/usr/local/openresty/nginx/conf/`）。
- **Docker 容器 Nginx**：配置目录以挂载卷为准（`docker inspect --format '{{json .Mounts}}' <c>`），校验与重载走 `docker exec <c> nginx -t && docker exec <c> nginx -s reload`。
- **K8s 集群目标**：优先走标准 `Ingress` + `Service` + `Deployment`（遵循 `k8s` Skill）；排查 `ingress-nginx` 时用 `kubectl -n <ns> exec <controller-pod> -- nginx -T | grep -n -C 5 <domain>` 有界过滤，严禁整块刷出全集群配置或含鉴权头片段。
- **独立业务裸机尚未安装 Nginx（仅在 `--apply`/明确授权且确认目标为业务宿主机、而非 DoOps Agent 自身容器时）**：使用系统包管理器（`apt-get install -y nginx` / `dnf install -y nginx` / `yum install -y nginx`）安装并 `systemctl enable --now nginx`；或若业务宿主机已装 Docker 且偏好容器化，启标准 `nginx:alpine` 容器（映射 80/443 与 `/etc/nginx/conf.d`、`/var/www`、`/etc/nginx/certs`）。

## 2. 一键部署网站标准工作流（仅 `--apply` / 明确授权执行写入）

### A. 静态网站 / SPA（Vue / React / Vite / Next export）
1. **目录与真正原子发版（无停机切流）**：
   - 使用标准路径 `/var/www/<domain>/releases/<YYYYMMDD-HHMMSS>/` 存放产物，先在同一父目录下建临时软链再用 `mv -Tf` 原子替换：
     `ln -sfn /var/www/<domain>/releases/<ts> /var/www/<domain>/current.tmp && mv -Tf /var/www/<domain>/current.tmp /var/www/<domain>/current`
     （不要直接 `ln -sfn <new> <current>`，后者会先 unlink 再 symlink，存在竞态窗口）。
   - 保留最近 5 个历史 release，回滚同样通过 `current.tmp` + `mv -Tf` 原子切回。
2. **标准 `server` 块**（写入 `conf.d/<domain>.conf`，Debian/Ubuntu `sites-available` 则建软链到 `sites-enabled`）：
   - 开启 `gzip on;`、`try_files $uri $uri/ /index.html;`（SPA 必配，纯静态多页站可省去 `/index.html`）。
   - 带 hash 静态资源设 `expires 30d; add_header Cache-Control "public, immutable";`，`index.html` 设 `add_header Cache-Control "no-cache";`。
   - 需要 `/api/` 反代时在同一 `server` 块按反代规范配置 `location /api/`。

### B. 动态后端 / 容器 / 反向代理站点（Docker / Node / Java / Go / Python / 内网服务）
- **端口自动避让**：用 `ss -lnt` 挑选未占用本地端口（如 18080–18999），让容器/进程仅绑定 `127.0.0.1:<port>`，再由统一 Nginx 挂到 `conf.d/<domain>.conf`。
- **同域多站子路径挂载**：无新域名时可在既有 `server` 块通过 `include snippets/<domain>-apps/*.conf;` 挂载多个 `location /<app>/ { proxy_pass http://127.0.0.1:<port>/; ... }`。
- **独立域名反代配置**（根路径 `/` 反代时不同时配 SPA `location /`）：
  - 透传头：`proxy_set_header Host $host;`、`proxy_set_header X-Real-IP $remote_addr;`、`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`、`proxy_set_header X-Forwarded-Proto $scheme;`（注意子 `location` 若新写 `proxy_set_header` 会覆盖外层继承）。
  - 协议与长连接：`proxy_http_version 1.1;`，WebSocket 加 `Upgrade` / `Connection "upgrade"`；SSE / 流式接口加 `proxy_buffering off; proxy_cache off; proxy_read_timeout 300s;`。
  - 上传限制：显式设置 `client_max_body_size 50m;`；多实例用 `upstream <name> { server ... max_fails=3 fail_timeout=10s; keepalive 32; }`。

### C. HTTPS / TLS 配置
- **已有证书文件**：先核验证书与私钥公钥摘要匹配且未过期（同时兼容 RSA 与 ECDSA，POSIX 可移植、不使用已废弃 MD5）：
  ```bash
  openssl x509 -noout -dates -subject -ext subjectAltName -in <fullchain.pem>
  cert_fp=$(openssl x509 -pubkey -noout -in <fullchain.pem> | openssl dgst -sha256)
  key_fp=$(openssl pkey -pubout -in <privkey.pem> | openssl dgst -sha256)
  test "$cert_fp" = "$key_fp"
  ```
  再写入 443 TLS `server` 块（Nginx >= 1.25.1 用 `listen 443 ssl; http2 on;`，旧版用 `listen 443 ssl http2;`）及 80→443 301 跳转。
- **自动申请免费证书（强制先备份 + `--dry-run` 预检，禁止无备份直改 `certbot --nginx`）**：
  - 仅在公网 DNS 已解析到目标机且 80 端口可达时申请；内网/私有域名切勿强行调 Let's Encrypt HTTP-01，应提示提供证书或使用内网 CA。
  - 必须先按第 3 节完成 Nginx 配置时间戳备份，再用 `certbot certonly --webroot -w <webroot> -d <domain> --dry-run --non-interactive --agree-tos -m <email>` 预演挑战可达性；预演通过后再去掉 `--dry-run` 执行 `certbot certonly`（或 `acme.sh`）签发证书，随后受控写入 TLS `server` 块并走 `nginx -t && nginx -s reload` 闭环，避免 `certbot --nginx` 未备份直接改写并重载线上配置。

### D. 站点回滚与安全下线
- **静态产物回滚**：`ln -sfn /var/www/<domain>/releases/<prev_ts> /var/www/<domain>/current.tmp && mv -Tf /var/www/<domain>/current.tmp /var/www/<domain>/current` 并 `curl --resolve` 验证。
- **配置回滚**：从时间戳备份恢复 `.conf`，执行 `nginx -t && nginx -s reload`。
- **安全下线**：将 `conf.d/<domain>.conf` 重命名为 `conf.d/<domain>.conf.disabled`（可逆恢复），执行 `nginx -t && nginx -s reload`；禁止未经明确要求直接 `rm -rf /var/www/<domain>`。

## 3. 变更安全闭环（所有写入操作强制遵守）

每次修改 Nginx 配置必须严格按 6 步执行，**严禁跳过校验或直接 `systemctl restart nginx`**：

1. **时间戳备份**：修改前先备份目标配置到 `/var/backups/nginx/<YYYYMMDD-HHMMSS>/`（或同目录 `.bak.<ts>`，确保 `.bak` 不落入 `include *.conf;`）。
2. **语法与配置校验**：`nginx -t`（或 `docker exec <c> nginx -t`）。
3. **零中断平滑重载**：仅在 `nginx -t` 返回 0 后执行 `nginx -s reload`（或 `systemctl reload nginx`）。
4. **回源实测验收**：绕过本地 DNS 缓存直接向目标节点验证：
   ```bash
   curl -Isv --max-time 5 --resolve <domain>:80:127.0.0.1 http://<domain>/
   curl -Isv --max-time 5 --resolve <domain>:443:127.0.0.1 https://<domain>/
   ```
5. **失败自动回滚**：若 `nginx -t`、reload 或验收失败，立即恢复备份并再次 `nginx -t && nginx -s reload`，如实汇报错误与回滚证据。
6. **变更证据输出**：每次成功或失败均汇报：实际生效配置路径/diff、`nginx -t` 输出、reload 结果、`curl --resolve` 状态码、DNS 核验提示（如存在泛解析多 A 记录或 `198.18.0.0/15` Fake IP 时明确指出）以及备份/回滚路径。

## 4. 高频故障排障清单

先用 `curl -Isv --max-time 5 --resolve <domain>:443:<target-ip> https://<domain>/` 隔离 **DNS**、**Nginx 层** 与 **后端服务**，再按状态码定位：

| 现象 / 状态码 | 优先排查命令与常见根因 |
|---|---|
| **502 Bad Gateway** | 查 `tail -n 100 <error.log>`；`ss -lntp` 核对 `proxy_pass` 上游端口是否存活；检查 SELinux (`getenforce`) 或上游 keepalive 复用断开 |
| **504 Gateway Timeout** | 查 `error.log` 确认 `upstream timed out`；核对 `proxy_connect_timeout` / `proxy_read_timeout` 与后端慢接口/数据库阻塞 |
| **413 Request Entity Too Large** | `nginx -T \| grep -n client_max_body_size`（保留 stderr 以便发现权限/语法报错）；检查 `http`/`server`/`location` 哪一层未放开 |
| **499 Client Closed Request** | 客户端在后端返回前主动断开；通常是上游响应慢或前一层 LB/CDN 超时更短 |
| **403 Forbidden** | 核对 `root`/`alias` 路径权限（worker 运行用户对父目录需有 `x` 权限、`location` 与 `alias` 尾斜杠一致防路径穿越）、缺 `index.html`、`autoindex` 关闭 |
| **TLS 报错 / 证书不匹配** | `echo \| openssl s_client -servername <domain> -connect <ip>:443 2>/dev/null \| openssl x509 -noout -dates -subject -issuer`；检查 443 是否被 `stream` 块或 `default_server` 兜底 |
| **高并发连接报错** | 查 `error.log` 是否出现 `worker_connections are not enough` 或 `Too many open files`；核对 `worker_rlimit_nofile` 与 systemd `LimitNOFILE` |

## 5. 日志治理与安全红线

- **严禁直接 `rm` 正在写入的大日志文件**（句柄未释放空间不归还）：应使用 `logrotate` 或重命名后 `nginx -s reopen`（或 `kill -USR1 $(cat /run/nginx.pid)`）；紧急止血用 `truncate -s 0 <logfile>`。
- **严禁输出私钥明文**：禁止 `cat`/打印任何 `.key`、`privkey.pem`、`ssl_password_file` 或含密码的 `auth_basic`/代理鉴权文件。
- **安全基线**：新建站点默认 `server_tokens off;`、禁止暴露 `.git`/`.env` 等隐藏文件（`location ~ /\.(?!well-known) { deny all; }`）。
- **命令有界**：读取 `nginx -T` 或日志时必须配合 `grep`/`tail -n`/`head -n` 限制输出行数，禁止刷屏。
