#!/usr/bin/env python3
"""Recommend a container starter from the current project only. Never execute project code."""
import json
import re
from pathlib import Path


def file(name):
    path = Path(name)
    return not any(p.is_symlink() for p in (path, *path.parents)) and path.is_file()


def read(name):
    if not file(name) or Path(name).stat().st_size > 1024 * 1024:
        raise ValueError("manifest")
    return Path(name).read_text(encoding="utf-8")


def ask(message):
    return {"status": "review", "question": message}


def recommend():
    if any(p.is_file() and not p.name.endswith(".dockerignore")
           for pattern in ("Dockerfile", "Dockerfile.*", "Containerfile", "Containerfile.*") for p in Path(".").glob(pattern)):
        return {"status": "existing", "message": "已有容器构建文件，请沿用并核对构建上下文、运行用户、端口与资源预算。"}
    markers = {
        "java": ("pom.xml", "build.gradle", "build.gradle.kts"),
        "go": ("go.mod", "go.work"),
        "python": ("requirements.txt", "pyproject.toml"),
        "node": ("package.json",),
        "php": ("composer.json",),
        "rust": ("Cargo.toml",),
        "ruby": ("Gemfile",),
    }
    found = [stack for stack, names in markers.items() if any(file(name) for name in names)]
    if not found:
        return ask("没有匹配的项目清单。要构建的应用目录和入口是什么？")
    if len(found) > 1 or any(file(name) for name in ("go.work", "pnpm-workspace.yaml")):
        return ask("检测到多种构建输入。请确认本次构建的单个服务目录。")
    stack = found[0]
    if stack == "node":
        package = json.loads(read("package.json"))
        if not isinstance(package, dict) or "workspaces" in package:
            return ask("请核对 package.json，并指定单个应用的构建上下文。")
        if (not file("package-lock.json") or any(file(n) for n in ("yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb"))
                or ("packageManager" in package and not package["packageManager"].startswith("npm@"))):
            return ask("模板使用 npm ci，请确认项目的包管理器和唯一锁文件。")
        deps = {**package.get("dependencies", {}), **package.get("devDependencies", {})}
        build = package.get("scripts", {}).get("build", "")
        if ("next" in deps and "vite" in deps) or (file("src/server.js") and ("next" in deps or "vite" in deps)):
            return ask("同时发现多种前端或服务端入口，需要发布静态文件还是服务端进程？")
        if "next" in deps:
            configs = [name for name in ("next.config.mjs", "next.config.js", "next.config.ts") if file(name)]
            config = re.sub(r"/\*.*?\*/|//[^\n]*", "", read(configs[0]), flags=re.S) if len(configs) == 1 else ""
            if not build or re.findall(r"""\boutput\s*:\s*['"]([^'"]+)['"]""", config) != ["standalone"]:
                return ask("请确认 Next.js 的 build 命令与 standalone 输出。静态导出需单独核对。")
            stack = "nextjs"
        elif "vite" in deps:
            if not build or "--ssr" in build or not file("index.html"):
                return ask("请确认 Vite 是否生成客户端 dist/index.html，以及是否需要 SSR。")
            stack = "static"
        elif not file("src/server.js"):
            return ask("Node.js 的生产入口是什么？此模板直接运行 src/server.js。")
    elif stack == "java":
        if not file("pom.xml") or not Path("src").is_dir():
            return ask("请确认 Maven 单模块目录。Gradle 项目沿用原构建任务。")
        pom = read("pom.xml")
        if "spring-boot-maven-plugin" not in pom or "<modules>" in pom:
            return ask("请核对可独立运行的 Spring Boot Maven 模块与分层 JAR。")
    elif stack == "go" and not file("go.sum"):
        return ask("请核对 go.sum、main 所在包和是否需要 CGO。")
    elif stack == "python":
        if not file("requirements.txt") or not file("app/main.py"):
            return ask("请确认 Python 的依赖锁文件与 ASGI 入口。")
        deps = read("requirements.txt").lower()
        if not all(word in deps for word in ("fastapi", "uvicorn", "--hash=sha256:")):
            return ask("请核对 FastAPI、Uvicorn 和带哈希的依赖锁定文件。")
    elif stack == "php":
        if not (file("composer.lock") and file("public/index.php") and Path("public/index.php").stat().st_size
                and isinstance(json.loads(read("composer.json")), dict) and Path("composer.lock").stat().st_size):
            return ask("请确认 Composer 锁文件和 PHP 公开入口。")
    elif stack == "rust":
        if not file("Cargo.lock") or "[workspace]" in read("Cargo.toml") or not (
                file("src/main.rs") or "[[bin]]" in read("Cargo.toml") or any(Path("src/bin").glob("*.rs"))):
            return ask("请核对 Cargo.lock 和单个服务的构建目录。")
    elif stack == "ruby" and not (file("Gemfile.lock") and file("config.ru") and re.search(r"""(?m)^\s*gem\s+['"]puma['"]""", read("Gemfile"))):
        return ask("请核对 Rack 入口 config.ru、Gemfile.lock 与生产依赖 Puma。")
    return {"status": "candidate", "template": stack, "guide": f"templates/{stack}/README.md"}


if __name__ == "__main__":
    try:
        result = recommend()
    except (OSError, ValueError, TypeError, AttributeError):
        result = ask("项目清单无法安全读取或格式错误，请核对目录、文件大小与内容。")
    print(json.dumps(result, ensure_ascii=False))
