# DoOps 容器化应用入门

在 AI 助手中选定有权访问源码的目标，说“把选课服务做成容器，先给我检查结果”。提供源码目录即可，已有仓库绑定时先核对绑定。`image-build` 负责构建准备，确认发布前由 DoOps 控制台核对目标。无需为已有镜像重做源码构建。

## 选型

在**单个应用源码根目录**运行 `python3 -I "$IMAGE_BUILD_DIR/scripts/recommend.py"`，其中 `IMAGE_BUILD_DIR` 指本 Skill 的目录。工具只输出候选、已有构建文件提示或一个待确认问题。它不会执行项目代码，也不写入文件。多技术栈先确认服务目录。清单只能说明候选，需检查实际构建产物、入口和平台。

| 选择 | 本例适用范围 | 首先核对 |
|---|---|---|
| [Java](java/README.md) | Spring Boot 单模块 Maven 分层 JAR | JDK、repackage、堆外内存和启动耗时 |
| [Go](go/README.md) | 纯 Go HTTP 服务 | main 包、CGO、临时文件和 CA |
| [Python](python/README.md) | FastAPI 与 Uvicorn | 哈希锁定依赖、ASGI 入口和单进程内存 |
| [Node.js](node/README.md) | npm 服务进程 | src/server.js、生产依赖和堆内存 |
| [静态前端](static/README.md) | Vue 或 React 等 Vite SPA | dist、子路径、前端路由和资源 404 |
| [Next.js](nextjs/README.md) | standalone 服务端 | 构建输出、公开变量和多副本缓存 |
| [PHP](php/README.md) | Composer 与 FrankenPHP | public/index.php、扩展和写目录 |
| [Rust](rust/README.md) | Cargo 二进制服务 | 二进制名、锁文件和共享库 |
| [Ruby](ruby/README.md) | Rack 与 Puma | 生产 Gem、线程数和连接池 |

以上均为 Linux HTTP 容器，使用数字非 root 身份和 8080 内部端口。仅静态前端示例在容器内运行 NGINX。对照 [Docker 构建实践](https://docs.docker.com/build/building/best-practices/) 保留多阶段构建与小上下文。版本参数用于说明构建基线，进入项目后根据实际依赖和目标架构锁定受信的镜像摘要。按项目补充 .dockerignore，尤其排除现场数据、私钥和生产配置。保留项目已有的验证流程和凭据引用。

## 一份镜像，两种运行方式

只复制选中目录的 Dockerfile、.dockerignore 和指南要求的文件。通过项目 CI 构建并以非 root 身份启动，核验实际业务响应、缺失路由、停止信号和资源峰值。记录源提交、镜像摘要及上一可用版本。将同一摘要交给相应的运行配置，按项目流程评审入库。以下变量名只适用于这两份示例。

**Kubernetes**　[Helm Chart](runtime/chart/Chart.yaml) 创建与 Release 同名的 Deployment 和 ClusterIP 服务。复制 [values.yaml](runtime/chart/values.yaml) 到业务仓库，填入带版本或摘要的 image、replicas、真实 readinessPath、CPU 和内存的 requests 与 limits。先在隔离环境验证就绪接口能反映应用状态。静态站可核对 /index.html，业务服务需使用专用路径。不要用跳转到登录页的地址。

```sh
helm lint runtime/chart -f project-values.yaml
helm template course runtime/chart -f project-values.yaml
```

确认渲染结果与预期镜像一致，再由项目 CI 打包 Chart，交给 DoOps 已授权目标。CI 核对 [Pod 资源](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/)、[更新期间额外副本](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#max-surge) 和[命名空间配额](https://kubernetes.io/docs/concepts/policy/resource-quotas/)。预算还应留出冷启动、缓存、终止中的 Pod 和单节点余量。

**普通主机**　将 [compose.yaml](runtime/compose.yaml) 复制到项目目录。使用项目受管配置提供 APP_IMAGE（固定版本，优先带 sha256 摘要）、APP_CPUS（核数）、APP_MEMORY（带单位上限）和 APP_PORT（未占用端口）。使用 [Compose 资源限制](https://docs.docker.com/reference/compose-file/container-spec/) 并明确绑定回环地址。先执行 `docker compose config --quiet` 和 `docker compose config --images`，核对实际镜像，不能用浮动 latest 发布。首次上线按项目授权建立 Compose 项目，AI 部署对话仅更新已登记的服务。用宿主机从回环地址核验业务响应，若入口不在本机，先另行设计内网接入，避免默认向公网开放。

## 部署前的报告

- 对比同类负载或压测的稳定用量、峰值和冷启动成本，分开估算每副本和整个服务。示例中未预设统一内存和 CPU。JVM 堆外开销、Python 多进程、Ruby 工作进程和连接池都会影响容量。
- 控制台显示授权目标近 24 小时直采趋势。Helm 已有工作负载按当前规格估算滚动增量，示例中两个副本、maxSurge 为 25%、每副本请求 500m 时需再预留 500m。只剩 200m 时应先核对配额或策略。未渲染新 Chart 时，变更后的副本数和资源还需单独核算。主机使用率也不能代替新镜像需求。
- 比对确认后再执行。未就绪或版本不符时核查运行事件，按授权回滚 Helm 修订号或恢复 Compose 上一摘要，再复核。没有自动拉起数据库、执行迁移、开公网、改 DNS 或发布 DoApp 网站的步骤。

## 离线验收

在 Skill 目录运行 `python3 -B scripts/test_recommend.py`，需 Python 3、PyYAML、Helm 3、Docker Compose v2 或更新版本。测试用临时清单验证候选与拒绝猜测的场景，实际渲染两种部署配置，不连接集群或运行容器。各项目的镜像构建、启动、功能与压力测试仍须单独完成。
