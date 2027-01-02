# Go 静态 HTTP 服务

适合有 `go.mod`、`go.sum`、单个 `main` 包，且能以 `CGO_ENABLED=0` 编译的 Linux 服务。运行镜像只包含程序和 CA 证书。静态资源需嵌入程序。依赖 CGO、工作区外的本地模块、外部命令、时区文件、可写目录或其他运行文件时，先按项目实际需求调整镜像。

1. 将本目录的 `Dockerfile` 和 `.dockerignore` 放在模块根。核对 `go`、`toolchain` 和 CI 约定，按项目设置 `GO_VERSION`。模板默认 Go 1.26，使用镜像内工具链。私有模块需预先安排受管构建凭据。
2. `MAIN_PACKAGE` 默认是模块根 `.`，下例演示 `./cmd/server`。构建器检查包名、模块缓存及只读模块解析。构建平台应与目标一致。
3. 容器以 UID 65532 直接启动 `/server`。程序需读取 `PORT`，默认值为 8080，并监听所有容器网卡。只设置端口声明无法改变程序的监听地址。

```sh
docker build --build-arg GO_VERSION=1.26 --build-arg MAIN_PACKAGE=./cmd/server -t local/go:check .
docker run --rm -p 127.0.0.1:18080:8080 local/go:check
```

另开终端请求项目约定的健康接口，核对版本与响应内容。用一个库包作为 `MAIN_PACKAGE` 时应在构建阶段报错。若应用依赖 HTTPS，再验证其真实上游的证书校验。

官方说明见 [Go 工具链选择](https://go.dev/doc/toolchain)、[模块校验](https://go.dev/ref/mod#go-mod-verify)、[go build 参数](https://pkg.go.dev/cmd/go) 和 [Docker 多阶段构建](https://docs.docker.com/build/building/multi-stage/)。
