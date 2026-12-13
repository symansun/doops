---
name: nginx-ops
description: 面向 Nginx、OpenResty 与 K8s Ingress-Nginx 的一键建站发布（静态/SPA/反代/HTTPS）、配置安全变更、TLS 证书管理、日志治理与 502/504/413 排障规范
triggers:
  keywords: [nginx, openresty, 网站, 建站, 部署网站, 发布网站, 站点, 反向代理, 反代, 证书, https, tls, ssl, 502, 504, 413, 499, upstream, server_name, proxy_pass, certbot, acme, ingress]
  regex: "nginx\\s+-[tTs]|openresty|proxy_pass|server_name|ssl_certificate|certbot|acme\\.sh|sites-enabled|conf\\.d"
phase: [analyze, deploy, cleanup]
priority: 18
max_tokens: 1800
requires: []
conflicts: []
---

本 Skill 专注**动态多站点发布与统一 Nginx/OpenResty 网关运维**：让一台主机、Docker 宿主或 K8s 集群通过**统一 80/443 入口动态热插拔任意数量的网站**，静态站、前后端分离站、容器服务、本机进程（Node/Java/Python/Go）与内网服务全部安全共存、互不干扰。所有操作直接使用原生工具（`nginx` / `openresty` / `docker` / `kubectl` / `curl` / `openssl` / `certbot` / `acme.sh`）通过 `Bash` 执行，同时兼容存量 Nginx 与新部署站点。

### 核心目标：统一入口 + 各种网站动态共存
- **单入口多站点共存**：80/443 永远由统一 Nginx（或 K8s Ingress）承接，每个站点独占一个独立配置文件 `conf.d/<site>.conf`（按 `server_name` 虚拟主机路由；无独立域名时也可按同一域名下的子路径 `/app-a/`、`/app-b/` 共存）。
- **动态热插拔不中断老站**：新增、更新、回滚或下线任意一个网站，只动该站自己的 `.conf` 与目录，通过 `nginx -t && nginx -s reload` 平滑热加载，**绝不重启 Nginx、绝不修改无关站点**。
- **后端端口自动隔离**：容器或本机后端服务（Node/Python/Java/Go/Docker）只监听 `127.0.0.1:<空闲端口>`（部署前用 `ss -lnt` 自动挑选未占用端口，不暴露裸端口、不抢 80/443），统一经 Nginx 按域名/路径对外提供 HTTP/HTTPS。
- **支持基础域名快速出站**：若目标已有基础域名（如 `example.com` 或泛解析 `*.example.com`），用户只需给项目名即可动态挂载 `<project>.example.com` 立即访问。
- **全局共存台账随时可查**：部署前先扫描当前生效的全部站点（`nginx -T 2>/dev/null | grep -E 'server_name|listen|proxy_pass|root'`），自动规避域名/路径/端口冲突；失败时自动回滚，绝不静默换端口或破坏已有站点。
- **内网站点在线直达**：当目标机没有公网 IP 或尚未配公网 DNS 时，若环境已接入 `tunnel-gateway`，部署完后直接告知用户监听端口（如 `:80` / `:8080`），用户在 DoOps 控制台「网站工作台 → 在线端口与内部站点直达」点击对应端口即可一键签发授权链接在线访问。

## 1. 环境形态探测与平台台账核对（所有操作第一步）

排查或变更前，若用户提到网站名称、域名、反代网关或证书归属，**先调用 `mcp_doops_inventory_search`（在当前登录用户授权范围内）检索网站、机器与凭据元数据**，核实所属业务系统、归属主机与反代位置；再在目标机用一条只读命令确认 Web 运行形态与配置目录：

```bash
which nginx openresty 2>/dev/null; \
ss -lntp 2>/dev/null | grep -E ':80\b|:443\b' || true; \
systemctl is-active nginx openresty 2>/dev/null || true; \
docker ps --format '{{.Names}}\t{{.Image}}\t{{.Ports}}' 2>/dev/null | grep -iE 'nginx|openresty|caddy|traefik' || true
```

按探测结果选择执行方式：
- **宿主机 Nginx / OpenResty**：通过 `nginx -V 2>&1` 确认主配置路径（常见 `/etc/nginx/conf.d/`、`/etc/nginx/sites-available/`、`/usr/local/nginx/conf/`、`/usr/local/openresty/nginx/conf/`）。
- **Docker 容器 Nginx**：配置目录以挂载卷为准（`docker inspect --format '{{json .Mounts}}' <c>`），校验与重载走 `docker exec <c> nginx -t && docker exec <c> nginx -s reload`。
- **K8s 集群目标**：若用户要在 K8s 集群发布网站，优先走标准 `Ingress` + `Service` + `Deployment`（遵循 `k8s` Skill），排查 `ingress-nginx` 配置时用 `kubectl -n <ns> exec <controller-pod> -- nginx -T`。
- **全新裸机尚未安装 Nginx（仅在用户明确要求部署网站时）**：优先用系统包管理器（`apt-get install -y nginx` / `dnf install -y nginx` / `yum install -y nginx`）安装并 `systemctl enable --now nginx`；若宿主机已装 Docker 且用户偏好容器化，则起标准 `nginx:alpine` 容器（映射 80/443 与 `/etc/nginx/conf.d`、`/var/www`、`/etc/nginx/certs`）。

## 2. 一键部署网站标准工作流

### A. 静态网站 / SPA（Vue / React / Vite / Next export）
1. **目录与原子发版（无停机切流）**：
   - 使用标准路径 `/var/www/<domain>/releases/<YYYYMMDD-HHMMSS>/` 存放产物（支持从当前 session 工作区上传的 `dist` 目录、tar/zip 包或指定目录拷贝），再用 `ln -sfn /var/www/<domain>/releases/<ts> /var/www/<domain>/current` 原子切换软链。
   - 保留最近 5 个历史 release，回滚只需把 `current` 软链指回上一版本目录即可，无需改配置。
2. **标准 `server` 块**（写入 `conf.d/<domain>.conf`，若用 Debian/Ubuntu `sites-available` 则建软链到 `sites-enabled`）：
   - 开启 `gzip on;`、`try_files $uri $uri/ /index.html;`（SPA 必配，纯静态多页站可省去 `/index.html`）。
   - 对 `/assets/` 或带 hash 的静态资源设 `expires 30d; add_header Cache-Control "public, immutable";`，对 `index.html` 设 `add_header Cache-Control "no-cache";` 防止前端发版后浏览器缓存旧入口。
   - 如同时需要把 `/api/` 反代到后端，在同一 `server` 块中按下方反代规范增加 `location /api/`。

### B. 动态后端 / 容器 / 反向代理站点（Docker / Node / Java / Go / Python / 内网服务）
- **端口自动避让**：若同时需要拉起新的容器或后端进程，先用 `ss -lnt` 查出未被占用的本地端口（如 18080–18999 区间），让容器/进程仅绑定 `127.0.0.1:<port>`，再由统一 Nginx 挂到 `conf.d/<domain>.conf`。
- **同域多站子路径挂载**：若用户没有新域名，可在既有 `server` 块通过 `include snippets/<domain>-apps/*.conf;` 动态挂载多个 `location /<app>/ { proxy_pass http://127.0.0.1:<port>/; ... }`，多个应用共享同一域名与 HTTPS 证书。
- **独立域名反代配置**（当根路径 `/` 已做反代时，不要同时渲染静态 SPA `location /`，避免冲突）：
  - 透传头：`proxy_set_header Host $host;`、`proxy_set_header X-Real-IP $remote_addr;`、`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`、`proxy_set_header X-Forwarded-Proto $scheme;`。
  - 协议与长连接：`proxy_http_version 1.1;`，WebSocket 加 `proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection "upgrade";`；SSE / 流式接口务必加 `proxy_buffering off; proxy_cache off; proxy_read_timeout 300s;`。
  - 上传限制：按业务需要显式设置 `client_max_body_size 50m;`（避免默认 1m 导致 413）；站点级细粒度扩展可拆到独立 `snippets/<domain>-*.conf` 并在 `server` 块中 `include`。
  - 多实例负载均衡：使用 `upstream <name> { server ... max_fails=3 fail_timeout=10s; keepalive 32; }`。

### C. HTTPS / TLS 配置
- **已有证书文件**：先核验证书与私钥是否匹配、未过期，再写入 `443 ssl http2;` server 块，并配 80→443 301 跳转：
  ```bash
  openssl x509 -noout -dates -subject -ext subjectAltName -in <fullchain.pem>
  diff <(openssl x509 -noout -modulus -in <fullchain.pem> | openssl md5) <(openssl rsa -noout -modulus -in <privkey.pem> | openssl md5)
  ```
  （ECDSA 证书改用 `openssl x509 -pubkey -noout -in <cert> | openssl md5` 与 `openssl pkey -pubout -in <key> | openssl md5` 对比。）
- **自动申请免费证书**：若域名公网 DNS 已解析到本机且 80 端口可达，优先用 `certbot --nginx -d <domain> --non-interactive --agree-tos -m <email>` 或 `acme.sh` 签发并确认自动续期定时器已启用；内网/私有域名切勿强行调 Let's Encrypt HTTP-01，应提示用户提供证书或使用内网 CA。

### D. 站点回滚与安全下线
- **静态产物回滚**：`ln -sfn /var/www/<domain>/releases/<prev_ts> /var/www/<domain>/current` 并 `curl --resolve` 验证。
- **配置回滚**：从时间戳备份恢复 `.conf`，执行 `nginx -t && nginx -s reload`。
- **安全下线**：将 `conf.d/<domain>.conf` 重命名为 `conf.d/<domain>.conf.disabled`（保留文件可逆恢复），执行 `nginx -t && nginx -s reload`；禁止未经明确要求直接 `rm -rf /var/www/<domain>`。

## 3. 变更安全闭环（所有写入操作强制遵守）

每次修改 Nginx 配置必须严格按 5 步执行，**严禁跳过校验或直接 `systemctl restart nginx`**：

1. **时间戳备份**：修改前先备份目标配置到 `/var/backups/nginx/<YYYYMMDD-HHMMSS>/`（或同目录 `.bak.<ts>`，注意 `.bak` 后缀不要落入 `include *.conf;`）。
2. **语法与配置校验**：`nginx -t`（或 `docker exec <c> nginx -t`）。
3. **零中断平滑重载**：仅在 `nginx -t` 返回 0 后执行 `nginx -s reload`（或 `systemctl reload nginx`）。
4. **回源实测验收**：绕过本地 DNS 缓存直接向目标节点验证：
   ```bash
   curl -Isv --max-time 5 --resolve <domain>:80:127.0.0.1 http://<domain>/
   curl -Isv --max-time 5 --resolve <domain>:443:127.0.0.1 https://<domain>/
   ```
5. **失败自动回滚**：若 `nginx -t`、reload 或验收失败，立即恢复备份并再次 `nginx -t && nginx -s reload`，如实汇报错误与回滚证据。
6. **变更证据输出**：每次成功或失败都汇报：实际生效配置路径/diff、`nginx -t` 输出、reload 结果、`curl --resolve` 状态码、DNS 核验提示（如存在泛解析多 A 记录或 `198.18.0.0/15` 代理 Fake IP 时明确指出）以及备份/回滚路径。

## 4. 高频故障排障清单

先用 `curl -Isv --max-time 5 --resolve <domain>:443:<target-ip> https://<domain>/` 隔离是 **DNS 解析问题**、**Nginx 层问题** 还是 **后端服务问题**，再按状态码精准定位：

| 现象 / 状态码 | 优先排查命令与常见根因 |
|---|---|
| **502 Bad Gateway** | 查 `tail -n 100 <error.log>`；`ss -lntp` 核对 `proxy_pass` 上游端口是否存活；检查 SELinux (`getenforce`) 或上游连接数/keepalive 复用断开 |
| **504 Gateway Timeout** | 查 `error.log` 确认 `upstream timed out`；核对 `proxy_connect_timeout` / `proxy_read_timeout` 与后端慢接口/数据库阻塞 |
| **413 Request Entity Too Large** | `nginx -T 2>/dev/null \| grep -n client_max_body_size`；检查 `http`/`server`/`location` 哪一层未放开 |
| **499 Client Closed Request** | 客户端在后端返回前主动断开；通常是上游响应慢或前面还有一层 LB/CDN 超时更短 |
| **403 Forbidden** | 核对 `root`/`alias` 路径权限（worker 运行用户对父目录需有 `x` 权限）、缺 `index.html`、`autoindex` 关闭 |
| **TLS 报错 / 证书不匹配** | `echo \| openssl s_client -servername <domain> -connect <ip>:443 2>/dev/null \| openssl x509 -noout -dates -subject -issuer`；检查 443 是否被 `stream` 块劫持或 `default_server` 兜底 |
| **高并发连接报错** | 查 `error.log` 是否出现 `worker_connections are not enough` 或 `Too many open files`；核对 `worker_rlimit_nofile` 与 systemd `LimitNOFILE` |

## 5. 日志治理与安全红线

- **严禁直接 `rm` 正在写入的大日志文件**（句柄未释放磁盘空间不会归还）：应使用 `logrotate` 或重命名后发 `kill -USR1 $(cat /run/nginx.pid)`（或 `nginx -s reopen`）让 Nginx 重开日志句柄；紧急止血可用 `truncate -s 0 <logfile>`。
- **严禁输出私钥明文**：禁止 `cat` / 打印任何 `.key`、`privkey.pem`、`ssl_password_file` 或含密码的 `auth_basic` / 代理鉴权文件。
- **安全基线**：新建站点默认关闭版本暴露（`server_tokens off;`）、禁止暴露 `.git` / `.env` 等隐藏文件（`location ~ /\.(?!well-known) { deny all; }`）。
- **命令有界**：读取 `nginx -T` 或 `access.log`/`error.log` 时务必配合 `grep`/`tail -n`/`head -n` 限制输出行数，禁止刷屏。
