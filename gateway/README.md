# doops-gateway

`gateway/` 是 DoOps 控制面的独立根目录（Go module `github.com/user/doops/gateway`）：
- `main.go`：调用 `gateway/pkg/gatewaycmd`。
- `internal/server/`：Gateway 完整控制面实现（MongoDB 持久化、COS/S3 文件库、HTTP/WS 入口、RBAC、审计、巡检引擎、Webhook、插件注册中心），文件前缀索引见 [internal/server/README.md](internal/server/README.md)。
- `internal/builtinskills/`：仅 Gateway 独占嵌入的内置巡检技能包（绝不编译进 `doops-agent`）。
- `tunnel-gateway/`：Edge / Preview 共享隧道网关服务与 `tunnel-agent`。

Gateway 接收用户 CLI / API 请求，维护内网 `doops-agent` 主动连上的 WebSocket，执行 RBAC、审计、排队和 `cluster/instance` 路由。

## 构建

```bash
cd gateway
go build -o ../bin/doops-gateway .
```

## 启动

```bash
export DOOPS_GATEWAY_STORE=mongodb
export DOOPS_GATEWAY_MONGODB_URI='mongodb://user:pass@mongo.example/doops_gateway?replicaSet=rs0&tls=true'
export DOOPS_GATEWAY_MONGODB_DATABASE=doops_gateway
export DOOPS_GATEWAY_DATA_DIR=/var/lib/doops-gateway
./bin/doops-gateway serve -port 42222
```

## 发布

Gateway 是独立控制面包，必须从宿主机 SSH 上下文发布：

```bash
bash scripts/deploy-gateway.sh \
  --host <gateway-host> \
  --user <ssh-user> \
  --source-commit <verified-main-commit> \
  --verify-target <configured-doops-target> \
  --verify-session <session-name>
```

Gateway 本体不登记为 doops target，也不通过 doops target 发布。target 是
`doops-agent` 执行通道，可能处在容器/agent root 中，不能代表 gateway 服务的宿主机
root。也不要用 base64/tar/分片临时传输替代发布脚本；`doops push` 的故障排查按实际存储模式进行，见[构建与发布 SOP](../docs/BUILD_DEPLOY_SOP.md)。

`--verify-target` 只复用本机 DoOps CLI 已配置的认证来读取发布前后 target 基线，不导出
或落盘 user token。发布脚本不接受独立 token 文件。

### TLS reverse proxy

Production clients use `https://doops.l8ai.cn`. The versioned Nginx config is
`gateway/nginx/doops-proxy.conf`; it terminates the `*.l8ai.cn` certificate and
proxies HTTP, WebSocket, and Git HTTP traffic to `127.0.0.1:42222`.

Deploy from the gateway host SSH boundary:

```bash
bash scripts/deploy-gateway-tls-proxy.sh \
  --host <gateway-host> --user <ssh-user> --dry-run
bash scripts/deploy-gateway-tls-proxy.sh \
  --host <gateway-host> --user <ssh-user>
```

The script backs up `/opt/doops/nginx/default.conf`, validates the candidate
inside `doops-web-proxy`, reloads Nginx, and restores the backup if validation
or the HTTPS `401` probe fails. After deployment, verify authenticated target
listing returns `200` and run an active `exec` smoke through the TLS URL.

## 代码同步

`push/pull` 在 gateway 模式下也基于 Git HTTP：

```text
CLI Git -> /v1/git/<cluster>/<instance>/<session>.git -> gateway -> agent WS -> agent /git/<session>.git
```

Gateway 不保存源码包，也不再用 tar/base64 分块作为 `push/pull` 正式路径；它只做鉴权、审计和 Git HTTP 反向透传。

## 源码入口

构建入口是本目录；控制面实现位于 `gateway/internal/server/`（文件索引见
[internal/server/README.md](internal/server/README.md)），纯 Agent 运行时与共享零存储传输层位于 `../agent/pkg/agentserver/` 与 `../client/protocol/`。

## 文档

- 用户侧 API 对接指南：[backend/docs/DOOPS_API_GUIDE.md](../backend/docs/DOOPS_API_GUIDE.md)
- Gateway 隧道和运维指南：[backend/docs/DOOPS_GATEWAY_TUNNEL.md](../backend/docs/DOOPS_GATEWAY_TUNNEL.md)
