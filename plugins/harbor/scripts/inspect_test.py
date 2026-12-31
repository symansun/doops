#!/usr/bin/env python3
"""Offline behavioral tests for Harbor plugin auth host-matching, no-cleartext Basic Auth,
default tls_insecure=False, missing-python3 degradation, and SKILL.md slug parity."""
from __future__ import annotations

import base64
import json
import os
import re
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

PLUGIN_ROOT = Path(__file__).resolve().parent.parent
INSPECT_SH = PLUGIN_ROOT / "scripts" / "inspect.sh"
SKILL_MD = PLUGIN_ROOT / "SKILL.md"
PLUGIN_YAML = PLUGIN_ROOT / "plugin.yaml"


def _make_harbor_handler(seen_auth_headers: list[str | None]):
    class MockHarborHandler(BaseHTTPRequestHandler):
        def log_message(self, format, *args):  # noqa: A002
            return

        def _send_json(self, code: int, body: object):
            raw = json.dumps(body).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self):  # noqa: N802
            seen_auth_headers.append(self.headers.get("Authorization"))
            if self.path.startswith("/api/v2.0/systeminfo"):
                self._send_json(200, {"harbor_version": "v2.11.0", "auth_mode": "db_auth"})
                return
            if self.path.startswith("/api/v2.0/projects"):
                self._send_json(200, [{"name": "library", "metadata": {"public": "true"}, "repo_count": 0}])
                return
            self._send_json(200, [])

    return MockHarborHandler


def _parse_fenced_json(stdout: str) -> dict:
    m = re.search(r"```json\s*(\{.*\})\s*```", stdout, re.S)
    assert m is not None, f"missing fenced json in stdout:\n{stdout}"
    return json.loads(m.group(1))


class HarborInspectSecurityTest(unittest.TestCase):
    def _run_inspect(self, env_extra: dict[str, str], clean_path: str | None = None) -> subprocess.CompletedProcess:
        env = os.environ.copy()
        for k in list(env.keys()):
            if k.startswith("DOOPS_"):
                env.pop(k, None)
        env["DOOPS_INPUT_SCAN_HARBOR"] = "true"
        env["DOOPS_INPUT_SCAN_RUNTIME"] = "false"
        env["DOOPS_REGISTRY_AUTHFILE"] = "/nonexistent/doops/auth.json"
        env["DOCKER_CONFIG"] = "/nonexistent/doops/docker"
        env["HOME"] = "/nonexistent/doops/home"
        if clean_path is not None:
            env["PATH"] = clean_path
        env.update(env_extra)
        return subprocess.run(
            ["/bin/sh", str(INSPECT_SH)],
            env=env,
            capture_output=True,
            text=True,
            timeout=20,
            check=True,
        )

    def test_skill_frontmatter_name_matches_plugin_yaml_id(self):
        md_text = SKILL_MD.read_text(encoding="utf-8")
        yaml_text = PLUGIN_YAML.read_text(encoding="utf-8")
        m_name = re.search(r"^name:\s*(.+?)\s*$", md_text, re.M)
        m_id = re.search(r"^\s*id:\s*(.+?)\s*$", yaml_text, re.M)
        self.assertIsNotNone(m_name)
        self.assertIsNotNone(m_id)
        self.assertEqual(m_name.group(1), "image-registry-discovery")
        self.assertEqual(m_id.group(1), "skill." + m_name.group(1))

    def test_unscoped_credential_never_broadcast_over_cleartext_http_or_unmatched_host(self):
        seen_auth: list[str | None] = []
        srv = HTTPServer(("127.0.0.1", 0), _make_harbor_handler(seen_auth))
        port = srv.server_address[1]
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        canary_pass = "HARBOR_CANARY_SECRET_7788"
        try:
            with tempfile.TemporaryDirectory() as tmp:
                cred = Path(tmp) / "harbor-cred.json"
                # Unscoped credential (no registry/host field)
                cred.write_text(json.dumps({"username": "robot$ci", "password": canary_pass}), encoding="utf-8")
                os.chmod(cred, 0o600)
                proc = self._run_inspect({
                    "DOOPS_CRED_FILE_HARBOR_CREDENTIAL": str(cred),
                    "DOOPS_IMAGE_REGISTRY_SOURCES": json.dumps([
                        {"registry": f"127.0.0.1:{port}", "endpoint_url": f"http://127.0.0.1:{port}"}
                    ]),
                })
                self.assertNotIn(canary_pass, proc.stdout)
                self.assertTrue(all(h is None for h in seen_auth), f"Unscoped Basic Auth leaked over HTTP: {seen_auth}")
                art = _parse_fenced_json(proc.stdout)
                self.assertEqual(len(art["registries"]), 1)
                self.assertFalse(art["registries"][0]["tls_insecure"])
                self.assertFalse(art["registries"][0]["authenticated"])
                self.assertTrue(
                    any(isinstance(g, dict) and g.get("module") == "harbor-auth" for g in art["coverage_gaps"]),
                    f"expected structured harbor-auth coverage_gap: {art['coverage_gaps']}",
                )
        finally:
            srv.shutdown()
            srv.server_close()

    def test_host_matched_credential_still_blocked_on_cleartext_http_unless_explicitly_opted_in(self):
        seen_auth: list[str | None] = []
        srv = HTTPServer(("127.0.0.1", 0), _make_harbor_handler(seen_auth))
        port = srv.server_address[1]
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        canary_pass = "HARBOR_HOST_BOUND_CANARY_3344"
        expected_hdr = "Basic " + base64.b64encode(f"robot$ci:{canary_pass}".encode()).decode("ascii")
        try:
            with tempfile.TemporaryDirectory() as tmp:
                cred = Path(tmp) / "harbor-cred.json"
                cred.write_text(json.dumps({
                    "registry": f"127.0.0.1:{port}",
                    "username": "robot$ci",
                    "password": canary_pass,
                }), encoding="utf-8")
                os.chmod(cred, 0o600)

                # 1. Even with exact host match, cleartext http:// MUST NOT receive Basic Auth by default
                seen_auth.clear()
                proc = self._run_inspect({
                    "DOOPS_CRED_FILE_HARBOR_CREDENTIAL": str(cred),
                    "DOOPS_IMAGE_REGISTRY_SOURCES": json.dumps([
                        {"registry": f"127.0.0.1:{port}", "endpoint_url": f"http://127.0.0.1:{port}"}
                    ]),
                })
                self.assertNotIn(canary_pass, proc.stdout)
                self.assertTrue(all(h is None for h in seen_auth), f"Basic Auth leaked over cleartext HTTP: {seen_auth}")

                # 2. Explicit allow_http_auth=True with mismatched host MUST NOT receive Basic Auth
                cred_other = Path(tmp) / "other-cred.json"
                cred_other.write_text(json.dumps({
                    "registry": "other-harbor.example.org",
                    "username": "robot$ci",
                    "password": canary_pass,
                }), encoding="utf-8")
                os.chmod(cred_other, 0o600)
                seen_auth.clear()
                proc_mismatch = self._run_inspect({
                    "DOOPS_CRED_FILE_HARBOR_CREDENTIAL": str(cred_other),
                    "DOOPS_IMAGE_REGISTRY_SOURCES": json.dumps([
                        {"registry": f"127.0.0.1:{port}", "endpoint_url": f"http://127.0.0.1:{port}", "allow_http_auth": True}
                    ]),
                })
                self.assertNotIn(canary_pass, proc_mismatch.stdout)
                self.assertTrue(all(h is None for h in seen_auth), f"Basic Auth sent to mismatched host: {seen_auth}")

                # 3. Explicit allow_http_auth=True WITH exact host match sends Basic Auth on projects endpoint
                seen_auth.clear()
                proc_optin = self._run_inspect({
                    "DOOPS_CRED_FILE_HARBOR_CREDENTIAL": str(cred),
                    "DOOPS_IMAGE_REGISTRY_SOURCES": json.dumps([
                        {"registry": f"127.0.0.1:{port}", "endpoint_url": f"http://127.0.0.1:{port}", "allow_http_auth": True}
                    ]),
                })
                self.assertNotIn(canary_pass, proc_optin.stdout)
                self.assertIn(expected_hdr, seen_auth)
                art = _parse_fenced_json(proc_optin.stdout)
                self.assertTrue(art["registries"][0]["authenticated"])
        finally:
            srv.shutdown()
            srv.server_close()

    def test_missing_python3_emits_consistent_info_coverage_gap(self):
        with tempfile.TemporaryDirectory() as empty_bin:
            # Expose only POSIX cat/printf/sh/command without python3
            for tool in ("cat", "printf"):
                for base in ("/bin", "/usr/bin"):
                    src = Path(base) / tool
                    if src.exists():
                        (Path(empty_bin) / tool).symlink_to(src)
                        break
            proc = self._run_inspect({}, clean_path=empty_bin)
            self.assertIn("综合结论**：info", proc.stdout)
            self.assertNotIn("综合结论**：warning", proc.stdout)
            art = _parse_fenced_json(proc.stdout)
            self.assertEqual(art["status"], "info")
            self.assertEqual(art["checks"][0]["status"], "info")
            self.assertEqual(art["checks"][0]["signal_class"], "coverage_gap")


if __name__ == "__main__":
    unittest.main()
