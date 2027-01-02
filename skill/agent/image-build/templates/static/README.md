# Vite 单页应用

适合 Vue、React 等客户端渲染项目，使用 npm、`package-lock.json` 和 `npm run build`，构建结果为 `dist/index.html` 及同目录静态资源。站点发布在域名根路径。SSR、子路径部署、服务端 API 和自定义输出目录需要单独核对。

1. 将 `Dockerfile`、`.dockerignore`、`nginx.conf` 一起放到项目根。按项目 `engines`、包管理器和 Vite 要求选择 `NODE_VERSION`，默认 24。前端构建变量会进入用户浏览器，禁止放密钥。
2. NGINX 以 [`nginx` 用户](https://github.com/nginx/docker-nginx/blob/master/stable/alpine-slim/Dockerfile)（101:101）监听 8080，临时文件和 PID 位于 `/tmp`。只读根文件系统需给 `/tmp` 单独提供可写空间。
3. 为支持前端 History 路由，刷新未对应文件的无扩展名路径时返回首页。缺失的 `/assets/` 资源和有扩展名的文件返回 404，避免把 HTML 当作脚本或样式。

```sh
docker build --build-arg NODE_VERSION=24 -t local/spa:check .
docker run --rm local/spa:check -t
docker run --rm -p 127.0.0.1:18080:8080 local/spa:check
```

用浏览器打开首页和已知业务深链接，刷新后核对页面内容和实际加载的脚本、样式。另开终端运行 `curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/assets/missing.js`，应输出 `404`。

官方说明见 [Vite 静态发布](https://vite.dev/guide/static-deploy.html)、[NGINX 的 try_files](https://nginx.org/en/docs/http/ngx_http_core_module.html#try_files) 和 [NGINX 非特权运行约定](https://github.com/nginx/docker-nginx-unprivileged)。
