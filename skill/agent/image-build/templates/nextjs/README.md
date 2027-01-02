# Next.js standalone 服务

适合使用 npm、`package-lock.json` 的单一 Next.js 项目。已有 `next.config.*` 需明确配置 `output: 'standalone'`，`npm run build` 应生成 `.next/standalone/server.js` 和 `.next/static/`。静态导出、跨目录文件追踪、工作区和自定义服务器有不同的产物路径。

1. 将 `Dockerfile` 和 `.dockerignore` 放到项目根，核对 `engines`、包管理器、Next.js 和 CI 的 Node.js 版本。模板默认 `NODE_VERSION=24`。构建时只提供已审核的公开配置，凭据按项目约定在运行时注入。
2. 镜像分别复制精简服务端、静态资源和可选的 `public/`。以 [`node` 用户](https://github.com/nodejs/docker-node/blob/main/24/bookworm-slim/Dockerfile)（1000:1000）运行 `node server.js`，默认 `PORT=8080`、`HOSTNAME=0.0.0.0`。使用图片优化或增量再生成时须核对运行目录与缓存写入权限，多副本需要规划缓存一致性。

```sh
docker build --build-arg NODE_VERSION=24 -t local/next:check .
docker run --rm -p 127.0.0.1:18080:8080 local/next:check
```

浏览器打开真实动态路由，刷新后核对服务端内容、交互和 `/_next/static/` 资源。项目有公开图片时验证原图及优化结果。缺少 standalone 入口时构建应失败。

官方说明见 [Next.js standalone 产物](https://nextjs.org/docs/app/api-reference/config/next-config-js/output)、[Next.js 自托管](https://nextjs.org/docs/app/guides/self-hosting) 和 [npm ci](https://docs.npmjs.com/cli/v11/commands/npm-ci/)。
