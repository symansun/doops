# PHP · Composer 与 FrankenPHP

适用于以 `public/index.php` 为入口的 HTTP 项目。核对 `composer.json`、`composer.lock` 和 PHP 扩展，再把本目录的 Dockerfile 与 .dockerignore 复制到项目根。

- 构建和运行共用 PHP 8.4，使用生产 php.ini。按 [Composer install](https://getcomposer.org/doc/03-cli.md#install-i) 安装锁定的生产依赖，禁用插件和安装脚本，检查平台要求。需要额外扩展、框架安装脚本、可写缓存或上传目录的项目需逐项适配后再构建。不要把私服认证文件、用户文件或环境配置复制进镜像。
- 采用 [FrankenPHP 的非 root 配置](https://frankenphp.dev/docs/docker/)，使用镜像默认站点目录 `/app/public`，移除低端口能力，`SERVER_NAME=:8080` 提供内部 HTTP。无需再在同一个容器中维护 PHP-FPM 和 NGINX。
- 运行 `docker build -t local/php:check .` 和 `docker run --rm -p 127.0.0.1:18080:8080 local/php:check`。从宿主机检查真实业务路由、静态文件、只读运行目录和错误页。
