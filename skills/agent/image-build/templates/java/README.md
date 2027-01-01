# Spring Boot 单模块服务

适合以 `pom.xml` 和 `src/` 为输入的 Maven 项目。需配置 Spring Boot Maven 插件的 `repackage`，运行 `mvn verify` 后只生成一个 `target/*.jar`，支持 `jarmode=tools` 和默认四层布局。带启动脚本的可执行 JAR、自定义分层和多模块工程需要按原构建流程调整。

1. 将本目录的 `Dockerfile` 和 `.dockerignore` 放到项目根。核对 POM、BOM、插件锁定版本及 CI 工具链，确认测试在隔离环境可执行。不要把私服凭据或生产配置放进资源目录。
2. 以下示例用 Maven 3.10 和 Java 21。将两个版本参数改为项目实际版本，两阶段共用同一 Java 版本，需确认对应的 Temurin 镜像标签存在。
3. 运行镜像以 UID 10001 启动 `java -jar application.jar`。默认 `SERVER_PORT=8080`，可以用 `JAVA_TOOL_OPTIONS` 调整 JVM 参数。

```sh
docker build --build-arg MAVEN_VERSION=3.10 --build-arg JAVA_VERSION=21 -t local/spring:check .
docker run --rm -p 127.0.0.1:18080:8080 local/spring:check
```

从另一终端访问项目定义的健康路径，核对应用版本和依赖状态。若项目已启用 Actuator，可请求 `curl -fsS http://127.0.0.1:18080/actuator/health` 并检查 `status` 为 `UP`。多个 JAR 或缺少默认分层时构建应失败。

官方说明见 [Spring Boot 分层容器](https://docs.spring.io/spring-boot/3.5/reference/packaging/container-images/dockerfiles.html)、[Maven 构建生命周期](https://maven.apache.org/guides/introduction/introduction-to-the-lifecycle.html) 和 [Maven 官方镜像标签](https://github.com/docker-library/official-images/blob/master/library/maven)。
