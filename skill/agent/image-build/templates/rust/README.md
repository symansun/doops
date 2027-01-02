# Rust · Cargo HTTP 服务

适用于单包、单个要发布的二进制文件，项目根有 `Cargo.toml`、`Cargo.lock` 和源码。将 Dockerfile 和 .dockerignore 放到项目根。明确核对 `[[bin]]` 或默认包名、Rust 工具链、目标架构和服务监听地址。

- 按 [Cargo build](https://doc.rust-lang.org/cargo/commands/cargo-build.html) 以 `--locked --release --bin` 构建，缺少指定二进制名、锁文件过期均终止。示例使用 Rust 1.101，运行时与构建阶段同为 Debian Bookworm。适用于仅需系统基础库和 CA 证书的 HTTP 服务。需要额外动态库、静态目录或自定义产物路径时按实际依赖调整。
- 对名为 `course-api` 的示例执行 `docker build --build-arg BINARY=course-api -t local/rust:check .`。项目须监听 `0.0.0.0:8080`，可从 `PORT` 取端口。
- 运行 `docker run --rm -p 127.0.0.1:18080:8080 local/rust:check`，检查业务路由和 SIGTERM 退出。参见 [Docker 多阶段构建](https://docs.docker.com/build/building/multi-stage/)。
