import http.server
import json
import os
import re
import socketserver
import subprocess
import threading
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPT_PATH = (
    REPO_ROOT
    / "backend"
    / "agent"
    / "internal"
    / "builtinskills"
    / "skills_builtin"
    / "dosecurity-surface"
    / "scripts"
    / "inspect.sh"
)
FENCE_RE = re.compile(r"```json[ \t\r\n]*(.*?)[ \t\r\n]*```", re.DOTALL)


def _extract_payload(stdout: str) -> dict:
    blocks = FENCE_RE.findall(stdout)
    assert blocks, f"missing json fence in output:\n{stdout}"
    return json.loads(blocks[-1])


class _MockSurfaceHandler(http.server.BaseHTTPRequestHandler):
    heapdump_get_seen = False

    def log_message(self, format, *args):
        return

    def do_HEAD(self):
        if self.path in ("/app/actuator/heapdump", "/actuator/heapdump"):
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Disposition", 'attachment; filename="heapdump"')
            self.send_header("Content-Length", "1048576")
            self.end_headers()
            return
        if self.path == "/backup.zip":
            self.send_response(200)
            self.send_header("Content-Type", "application/zip")
            self.send_header("Content-Length", "8192")
            self.end_headers()
            return
        self.send_response(404)
        self.end_headers()

    def do_GET(self):
        if self.path in ("/app/actuator/heapdump", "/actuator/heapdump"):
            _MockSurfaceHandler.heapdump_get_seen = True
            self.send_response(200)
            self.end_headers()
            return

        # Context-path Spring Boot app under /app
        if self.path == "/app/":
            body = b"<!doctype html><html><body>Campus Portal</body></html>"
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Server", "nginx/1.24.0")
            self.send_header("Access-Control-Allow-Origin", "*")
            self.send_header("Access-Control-Allow-Credentials", "true")
            self.end_headers()
            self.wfile.write(body)
            return

        if self.path == "/nacos/":
            body = b"<!doctype html><html><head><title>Nacos</title></head><body>nacos-console</body></html>"
            self.send_response(200)
            self.send_header("Content-Type", "text/html")
            self.end_headers()
            self.wfile.write(body)
            return

        if self.path == "/app/api/debug/vars":
            body = b'{"status":"debug-exposed","internal_secret":"CANARY_WATCHLIST_SECRET_555"}'
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(body)
            return

        if self.path == "/app/actuator":
            body = json.dumps(
                {
                    "_links": {
                        "self": {"href": "http://127.0.0.1/app/actuator"},
                        "health": {"href": "http://127.0.0.1/app/actuator/health"},
                        "mappings": {"href": "http://127.0.0.1/app/actuator/mappings"},
                        "shutdown": {"href": "http://127.0.0.1/app/actuator/shutdown"},
                    }
                }
            ).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/vnd.spring-boot.actuator.v3+json")
            self.end_headers()
            self.wfile.write(body)
            return

        if self.path == "/app/actuator/env":
            body = json.dumps(
                {
                    "activeProfiles": ["prod"],
                    "propertySources": [
                        {"name": "app", "properties": {"DB_PASSWORD": {"value": "CANARY_SUPER_SECRET_999"}}}
                    ],
                }
            ).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(body)
            return

        if self.path == "/.env":
            body = b"DB_PASSWORD=CANARY_DOTENV_SECRET_888\nAPP_ENV=prod\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.end_headers()
            self.wfile.write(body)
            return

        # SPA catch-all returning 200 HTML for unrelated paths under root
        if self.path in ("/", "/__doops_404_canary_9e87__", "/.git/config", "/actuator/health"):
            body = b"<!doctype html><html><body>SPA Shell [core] status UP</body></html>"
            self.send_response(200)
            self.send_header("Content-Type", "text/html")
            self.end_headers()
            self.wfile.write(body)
            return

        self.send_response(404)
        self.end_headers()


def test_dosecurity_surface_empty_scope_passes_cleanly():
    env = os.environ.copy()
    env.pop("DOOPS_INSPECT_URLS", None)
    env.pop("DOOPS_INSPECT_DOMAINS", None)
    env["DOOPS_TARGET_CLUSTER"] = "dev"
    env["DOOPS_TARGET_INSTANCE"] = "local"
    res = subprocess.run(["sh", str(SCRIPT_PATH)], env=env, capture_output=True, text=True, check=True)
    payload = _extract_payload(res.stdout)
    assert payload["status"] == "pass"
    assert payload["target"] == {"cluster": "dev", "instance": "local"}
    assert "skipped" not in json.dumps(payload, ensure_ascii=False)
    assert any(c["id"] == "surface.scope" for c in payload["checks"])


def test_dosecurity_surface_detects_tiered_actuator_blocks_spa_fp_and_redacts_secrets():
    _MockSurfaceHandler.heapdump_get_seen = False
    with socketserver.TCPServer(("127.0.0.1", 0), _MockSurfaceHandler) as httpd:
        port = httpd.server_address[1]
        thread = threading.Thread(target=httpd.serve_forever, daemon=True)
        thread.start()
        try:
            env = os.environ.copy()
            # Embed synthetic userinfo to verify redaction too.
            env["DOOPS_INSPECT_URLS"] = f"http://probeuser:CANARY_URL_PASS_777@127.0.0.1:{port}/app/"
            env["DOOPS_INPUT_REQUEST_DELAY_MS"] = "50"
            env["DOOPS_INPUT_MAX_REQUESTS"] = "120"
            env["DOOPS_INPUT_CHECK_DNS_TLS"] = "false"
            res = subprocess.run(["sh", str(SCRIPT_PATH)], env=env, capture_output=True, text=True, check=True)
        finally:
            httpd.shutdown()

    assert "CANARY_SUPER_SECRET_999" not in res.stdout, "Actuator /env secret body leaked"
    assert "CANARY_DOTENV_SECRET_888" not in res.stdout, ".env secret body leaked"
    assert "CANARY_URL_PASS_777" not in res.stdout, "URL userinfo password leaked"
    assert _MockSurfaceHandler.heapdump_get_seen is False, "heapdump must only be probed with HEAD, never GET"

    payload = _extract_payload(res.stdout)
    assert payload["status"] == "critical"
    assert "skipped" not in json.dumps(payload, ensure_ascii=False)

    root_causes = {f["root_cause"] for f in payload["findings"]}
    assert "spring-actuator-low" in root_causes
    assert "spring-actuator-high" in root_causes
    assert "spring-actuator-critical" in root_causes
    assert "dotenv-exposure" in root_causes
    assert "missing-csp-header" in root_causes
    assert "server-version-banner" in root_causes
    # Root SPA catch-all HTML for /.git/config and /actuator/health must NOT trigger false positives!
    assert "git-config-exposure" not in root_causes

    # Ensure exposed_endpoints resource_table is populated cleanly.
    assert len(payload["exposed_endpoints"]) >= 4
    # Ensure heapdump was caught via HEAD-only check.
    assert any("/actuator/heapdump" in e["asset"] for e in payload["exposed_endpoints"])
    assert "middleware-console-exposure" in root_causes
    assert "cors-misconfig" in root_causes


def test_dosecurity_surface_runs_custom_watchlist_and_deep_backup_probes():
    with socketserver.TCPServer(("127.0.0.1", 0), _MockSurfaceHandler) as httpd:
        port = httpd.server_address[1]
        thread = threading.Thread(target=httpd.serve_forever, daemon=True)
        thread.start()
        try:
            env = os.environ.copy()
            env["DOOPS_INSPECT_URLS"] = f"http://127.0.0.1:{port}/app/"
            env["DOOPS_INPUT_SCAN_DEPTH"] = "deep"
            env["DOOPS_INPUT_CHECK_ACTUATOR"] = "false"
            env["DOOPS_INPUT_CHECK_MIDDLEWARE"] = "false"
            env["DOOPS_INPUT_CHECK_SENSITIVE_PATHS"] = "true"
            env["DOOPS_INPUT_CHECK_SECURITY_HEADERS"] = "false"
            env["DOOPS_INPUT_CHECK_DNS_TLS"] = "false"
            env["DOOPS_INPUT_CHECK_FOCUS_WATCHLIST"] = "true"
            env["DOOPS_INPUT_REQUEST_DELAY_MS"] = "20"
            env["DOOPS_INPUT_MAX_REQUESTS"] = "120"
            env["DOOPS_PLUGIN_SURFACE_FOCUS_RULES_JSON"] = json.dumps(
                [
                    {
                        "name": "内部调试接口未授权",
                        "probe_path": "/api/debug/vars",
                        "probe_method": "GET",
                        "match_hint": "debug-exposed",
                        "severity": "critical",
                    },
                    {
                        "name": "非法路径应被忽略",
                        "probe_path": "/../etc/passwd",
                        "probe_method": "GET",
                        "match_hint": "root",
                        "severity": "critical",
                    },
                ],
                ensure_ascii=False,
            )
            res = subprocess.run(["sh", str(SCRIPT_PATH)], env=env, capture_output=True, text=True, check=True)
        finally:
            httpd.shutdown()

    assert "CANARY_WATCHLIST_SECRET_555" not in res.stdout, "Watchlist secret body must never be echoed"
    payload = _extract_payload(res.stdout)
    assert payload["status"] == "critical"
    root_causes = {f["root_cause"] for f in payload["findings"]}
    assert "custom-focus-rule" in root_causes
    assert "backup-file-exposure" in root_causes
    assert any(e["category"] == "自定义关注规则" and "/api/debug/vars" in e["asset"] for e in payload["exposed_endpoints"])
    assert not any("etc/passwd" in e["asset"] for e in payload["exposed_endpoints"])
    wl_metric = next(m for m in payload["metrics"] if m["key"] == "surface_watchlist_hits")
    assert wl_metric["value"] >= 1
