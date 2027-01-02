# Ruby · Rack 与 Puma

适用于根目录有 `Gemfile`、`Gemfile.lock` 和 `config.ru`，生产依赖中包含 Puma 的 Rack 应用。复制 Dockerfile 和 .dockerignore 至项目根。确认 Ruby 3.4、锁文件中的平台和 Bundler 版本与目标一致。

- 根据 [Bundler 配置](https://bundler.io/v2.4/man/bundle-config.1.html) 冻结锁文件并排除开发、测试分组。编译器留在构建阶段。需要系统动态库、本地 Gem、Rails 资产编译或可写目录时须在项目内适配。不要把主密钥打入镜像，不在启动过程中迁移数据库。
- 使用 [Puma 加载 Rack 应用](https://puma.io/docs/reference/app/)，内部监听 8080。若存在 Puma 配置文件，请核对额外监听端口和进程数。并发与连接池按内存和数据库预算设置。
- 执行 `docker build -t local/ruby:check .` 和 `docker run --rm -p 127.0.0.1:18080:8080 local/ruby:check`。核对生产依赖可加载、业务返回正确且停机能结束请求。
