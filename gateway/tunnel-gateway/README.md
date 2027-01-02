# `services/tunnel-gateway` — 统一 L4/L7 反向隧道组件服务

独立 Go 1.25 Module（零反向依赖 `agentcloud/engine`、`platform-api` 或 `doops.sh`），融合 `doops-edge` 的生产级二进制多路复用传输内核与 L7 鉴权预览代理，同时服务 **AgentCloud 云端沙箱 Web 预览** 与 **DoOps 内网站点公网穿透**。

## 核心能力

- **共享传输内核（`pkg/mux`）**：6 字节二进制帧头、TCP 双向半关闭（`SHUTDOWN`/`CloseWrite`）、WRR 加权轮转公平调度 + 控制帧优先队列、全局内存预算背压（`PAUSE`/`RESUME`）、多并行 WS 最空闲选路。
- **Agent 安全与端口发现（`pkg/guard` + `pkg/tunnelclient` + `cmd/tunnel-agent`）**：
  - Loopback-only 模式（AgentCloud 默认）：仅允许拨号 `127.0.0.1`/`::1`，动态封禁内部保留端口（Workbench `8900`、MCP `19000`、Pod 内环回模型代理端口等），零外部依赖扫描 Linux `/proc/net/tcp{,6}` 自动上报监听端口。
  - Allowlist 模式（DoOps Edge）：支持精确 `host:port` 与 `CIDR:port` 硬白名单。
- **双数据面入口**：
  - **Mode A · L4 TLS-Passthrough（`internal/l4edge`）**：PROXY protocol v1/v2 + ClientHello SNI 提取 + 精确/通配/Deny 原子路由快照。
  - **Mode B · L7 鉴权 HTTP/WS 预览（`internal/l7preview`）**：Go 标准库 `httputil.ReverseProxy` 直连 `mux.Stream`（原生支持 HTTP/1.1、SSE、WebSocket、大文件），支持 `path`（`/p/{tunnelId}/{port}/...`，单独立预览域名开箱即用）与 `subdomain`（`{tunnelId}-{port}.{host}`）双路由模式，一次性 Bootstrap 票据防重放 + HttpOnly 会话 Cookie。

## 快速验证

```bash
cd services/tunnel-gateway
go test -race ./...
```
