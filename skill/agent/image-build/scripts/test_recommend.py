"""Local starter check with Python 3, PyYAML, Helm 3 and Compose v2 or newer. No build or deploy."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[1]
TEMPLATES = ROOT / "templates"
CHART = TEMPLATES / "runtime/chart"
IMAGE = "registry.example.edu/teaching/course@sha256:" + "e" * 64


def detect(files):
    with tempfile.TemporaryDirectory() as temp:
        for name, contents in files.items():
            path = Path(temp) / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(contents, encoding="utf-8")
        result = subprocess.check_output([sys.executable, "-I", ROOT / "scripts/recommend.py"], cwd=temp)
        assert sorted(str(p.relative_to(temp)) for p in Path(temp).rglob("*") if p.is_file()) == sorted(files)
        return json.loads(result)


class Templates(unittest.TestCase):
    def test_candidates(self):
        npm = {"package-lock.json": "{}"}
        cases = {
            "go": {"go.mod": "module example.edu/demo", "go.sum": ""},
            "java": {"pom.xml": "<artifactId>spring-boot-maven-plugin</artifactId>", "src/main/Main.java": ""},
            "python": {"app/main.py": "", "requirements.txt": "fastapi==1 --hash=sha256:abc\nuvicorn==1 --hash=sha256:def"},
            "node": {**npm, "package.json": "{}", "src/server.js": ""},
            "nextjs": {**npm, "package.json": '{"dependencies":{"next":"16"},"scripts":{"build":"next build"}}',
                       "next.config.mjs": "export default {output:'standalone'}"},
            "static": {**npm, "package.json": '{"devDependencies":{"vite":"7"},"scripts":{"build":"vite build"}}', "index.html": ""},
            "php": {"composer.json": "{}", "composer.lock": "{}", "public/index.php": "<?php"},
            "rust": {"Cargo.toml": "[package]", "Cargo.lock": "", "src/main.rs": "fn main() {}"},
            "ruby": {"Gemfile": "gem 'puma'", "Gemfile.lock": "", "config.ru": ""},
        }
        self.assertEqual({p.parent.name for p in TEMPLATES.glob("*/Dockerfile")}, set(cases))
        for name, inputs in cases.items():
            with self.subTest(name=name):
                choice = detect(inputs)
                self.assertEqual((choice["status"], choice["template"]), ("candidate", name))
                self.assertTrue((ROOT / choice["guide"]).is_file())
                docker = (TEMPLATES / name / "Dockerfile").read_text()
                self.assertGreaterEqual(len(re.findall("^FROM ", docker, re.M)), 2)
                runtime = docker.rsplit("\nFROM ", 1)[1]
                self.assertRegex(runtime, r"(?m)^USER [1-9]\d*:[1-9]\d*$")
                self.assertIn("EXPOSE 8080", runtime)
                self.assertIn("**/.env", (TEMPLATES / name / ".dockerignore").read_text())

    def test_no_guess(self):
        for files in ({}, {"app.csproj": ""}, {"Cargo.toml": "[package]", "Cargo.lock": "", "src/lib.rs": ""},
                      {"Gemfile": "# gem 'puma'", "Gemfile.lock": "", "config.ru": ""},
                      {"package.json": '{"packageManager":"pnpm@10"}', "package-lock.json": "{}", "src/server.js": ""},
                      {"package.json": '{"dependencies":{"next":"16"},"scripts":{"build":"next build"}}',
                       "package-lock.json": "{}", "next.config.js": "// output: 'standalone'\nmodule.exports = {output: 'export'}"},
                      {"Cargo.toml": "[workspace]", "Cargo.lock": ""},
                      {"go.mod": "", "package.json": "{}"}, {"package.json": "{malformed"},
                      {"package.json": '{"workspaces":["apps/*"]}'}, {"requirements.txt": "fastapi"},
                      {"package.json": '{"dependencies":{"next":"16"}}', "package-lock.json": "{}"},
                      {"package.json": "{}", "src/server.js": "", "pnpm-lock.yaml": ""}):
            self.assertEqual(detect(files)["status"], "review")
        self.assertEqual(detect({"Dockerfile": "FROM custom", "package.json": "{}"})["status"], "existing")

    def test_compose(self):
        args = ["docker", "compose", "--env-file", os.devnull, "-p", "course", "-f",
                TEMPLATES / "runtime/compose.yaml", "config", "--format", "json"]
        env = dict(os.environ, APP_IMAGE=IMAGE, APP_PORT="18080", APP_CPUS="0.75", APP_MEMORY="384m")
        service = json.loads(subprocess.check_output(args, env=env))["services"]["app"]
        self.assertEqual((service["image"], service["cpus"], int(service["mem_limit"])), (IMAGE, 0.75, 384 * 1024 ** 2))
        self.assertEqual(service["cap_drop"], ["ALL"])
        port = service["ports"][0]
        self.assertEqual((port["host_ip"], port["target"], str(port["published"])), ("127.0.0.1", 8080, "18080"))
        for key in ("APP_IMAGE", "APP_MEMORY", "APP_CPUS", "APP_PORT"):
            result = subprocess.run(args, capture_output=True, env={**env, key: ""})
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(key.encode(), result.stderr)

    def test_helm(self):
        args = ["--set", f"image={IMAGE},replicas=2,readinessPath=/ready,resources.requests.cpu=250m,"
                "resources.requests.memory=256Mi,resources.limits.cpu=1,resources.limits.memory=512Mi"]
        subprocess.run(["helm", "lint", CHART, *args], check=True)
        render = ["helm", "template", "course", CHART, *args]
        resources = {o["kind"]: o for o in yaml.safe_load_all(subprocess.check_output(render))}
        self.assertEqual(set(resources), {"Service", "Deployment"})
        service = resources["Service"]["spec"]
        deployment = resources["Deployment"]["spec"]
        self.assertEqual(service["type"], "ClusterIP")
        self.assertEqual(service["selector"], deployment["template"]["metadata"]["labels"])
        self.assertEqual(deployment["replicas"], 2)
        pod = deployment["template"]["spec"]
        self.assertTrue(pod["securityContext"]["runAsNonRoot"])
        self.assertFalse(pod["automountServiceAccountToken"])
        container = pod["containers"][0]
        self.assertEqual(container["image"], IMAGE)
        self.assertEqual(container["resources"]["requests"], {"cpu": "250m", "memory": "256Mi"})
        self.assertEqual(container["resources"]["limits"], {"cpu": "1", "memory": "512Mi"})
        self.assertEqual(container["readinessProbe"]["httpGet"], {"path": "/ready", "port": "http"})
        self.assertEqual(container["ports"][0]["containerPort"], 8080)
        for override in ["replicas=0", "image=example/app:latest", "image=example/app", "image=example/app@sha256:bad", "readinessPath=bad", "resources.requests.cpu="]:
            result = subprocess.run([*render, "--set", override], capture_output=True)
            self.assertNotEqual(result.returncode, 0, override)


if __name__ == "__main__":
    unittest.main(verbosity=2)
