# Node.js 原生 JavaScript 服务

适用于使用 npm 和 `package-lock.json` 的单包项目，入口是 `src/server.js`，运行所需代码与资源均位于 `src/`。不执行额外编译或 `npm start` 生命周期。TypeScript、工作区、多包依赖、依赖安装时必须读取源码或编译原生模块的项目需沿用相应构建步骤。

1. 将本目录的 `Dockerfile` 和 `.dockerignore` 放到项目根。核对 `package.json` 的 `engines`、`packageManager`、启动脚本及 CI 版本。模板默认 `NODE_VERSION=24`。私有源认证使用受管的构建密钥。
2. `npm ci --omit=dev` 按锁文件安装生产依赖。仅安装阶段需要 npm 缓存，运行阶段使用官方镜像的 [`node` 用户](https://github.com/nodejs/docker-node/blob/main/24/bookworm-slim/Dockerfile)（1000:1000）直接启动 `node src/server.js`。
3. 应用需读取 `process.env.PORT` 并监听 `0.0.0.0`。运行时默认 `NODE_ENV=production`、`PORT=8080`。

```sh
docker build --build-arg NODE_VERSION=24 -t local/node:check .
docker run --rm -p 127.0.0.1:18080:8080 local/node:check
```

另开终端访问项目的健康接口，核对响应内容和构建版本。停止容器后核实进程收到终止信号并正常退出。依赖清单与锁文件不一致时，构建应失败。

官方说明见 [Node.js 容器实践](https://github.com/nodejs/docker-node/blob/main/docs/BestPractices.md)、[npm ci](https://docs.npmjs.com/cli/v11/commands/npm-ci/) 和 [Node.js 版本支持](https://nodejs.org/en/about/previous-releases)。
