---
name: 应用服务与 Web 安全巡检 Skill
description: 检查本机监听服务端口、Nginx 配置基线及可选 HTTP/HTTPS 端点可用性与安全头
entrypoint: scripts/inspect.sh
---

# 应用服务与 Web 安全巡检 Skill

## 核心检查项
1. **监听端口盘点**：只读列出本机 TCP 监听端口与服务进程。
2. **Nginx 配置基线**：若节点安装 Nginx，执行只读 `nginx -t` 语法检查。
3. **HTTP/HTTPS 探测**：消费 `DOOPS_INSPECT_URLS`（逗号分隔；由 Gateway 自动注入该目标在资源目录已登记的全部 `website` 端点，不设前 N 个上限且不含凭据或查询参数），并发探测全部端点的状态码、延迟、TLS 证书剩余天数、`Strict-Transport-Security` / `X-Content-Type-Options` 响应头，以及响应头 `Date` 相对本机 UTC 的服务端时钟偏差（`app.clock_sync`，偏差 ≥30s 告警 / ≥60s 严重），并自动桥接响应时间与错误率至 Agent 监控曲线。
4. **本机 Nginx stub_status**：只读探测回环 `http://127.0.0.1/nginx_status`、`http://127.0.0.1:8080/nginx_status` 与 `http://127.0.0.1/stub_status`（不跟随重定向、不走代理），可得时以通用 `series[]` 输出 `active_connections` 与 `requests`（`asset_id=nginx`）。