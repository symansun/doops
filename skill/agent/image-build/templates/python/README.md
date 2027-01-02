# FastAPI 与 Uvicorn

适合 `app/main.py` 导出 ASGI 对象 `app` 的单服务工程。根目录 `requirements.txt` 须包含 FastAPI、Uvicorn 及所有传递依赖的精确版本与 SHA-256 哈希，目标平台应有可用的二进制 wheel。依赖源码编译、额外系统库或其他锁文件的项目需沿用自身构建流程。

1. 将本目录的 `Dockerfile` 和 `.dockerignore` 放到项目根。按项目 Python 声明调整 `PYTHON_VERSION`，默认 3.13。两阶段使用同一个解释器镜像和虚拟环境绝对路径，避免路径或 ABI 改变。
2. 构建会执行哈希校验及 `pip check`。不要将带认证信息的软件源 URL 写入依赖文件。
3. 运行时以 UID 10001 启动一个 Uvicorn 进程，监听 `0.0.0.0:8080`。可通过容器启动参数覆盖整条 `CMD`，多副本交给编排器。

```sh
docker build --build-arg PYTHON_VERSION=3.13 -t local/fastapi:check .
docker run --rm -p 127.0.0.1:18080:8080 local/fastapi:check
```

另开终端请求项目的健康接口。若启用了 OpenAPI，运行 `curl -fsS http://127.0.0.1:18080/openapi.json`，核对服务名称和已知业务路径。缺少任一传递依赖的哈希时安装应失败。

官方说明见 [FastAPI 容器部署](https://fastapi.tiangolo.com/deployment/docker/)、[pip 哈希校验](https://pip.pypa.io/en/stable/topics/secure-installs/) 和 [Uvicorn 监听参数](https://uvicorn.dev/settings/)。
