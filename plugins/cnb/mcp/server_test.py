#!/usr/bin/env python3
"""Unit tests for CNB standalone read-only stdio MCP server."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

SERVER_PATH = Path(__file__).resolve().parent / "server.py"


class _MockCNBHandler(BaseHTTPRequestHandler):
    token_expected = "cnb-mcp-canary-secret-4242"

    def log_message(self, format, *args):  # noqa: A002
        return

    def do_GET(self):  # noqa: N802
        auth = self.headers.get("Authorization", "")
        if auth != f"Bearer {self.token_expected}":
            body = json.dumps({"errmsg": "unauthorized"}).encode("utf-8")
            self.send_response(401)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path == "/example-org/sub.team":
            body = json.dumps({
                "id": "100",
                "name": "sub.team",
                "echo_debug": f"leaked {self.token_expected}",
            }).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.end_headers()


class CNBMCPServerTest(unittest.TestCase):
    def _run_mcp(self, reqs: list[object], env_extra: dict[str, str] | None = None) -> list[dict]:
        env = os.environ.copy()
        env.pop("DOOPS_PLUGIN_CNB_ORGS_JSON", None)
        env.pop("DOOPS_CNB_API_BASE_URL", None)
        env.pop("DOOPS_CRED_FILE_CNB_CREDENTIAL", None)
        if env_extra:
            env.update(env_extra)
        lines_in = [r if isinstance(r, str) else json.dumps(r) for r in reqs]
        proc = subprocess.run(
            [sys.executable, str(SERVER_PATH)],
            input="\n".join(lines_in) + "\n",
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=env,
            text=True,
            check=True,
        )
        return [json.loads(line) for line in proc.stdout.strip().splitlines() if line.strip()]

    def test_stdio_initialize_list_and_secret_rejection(self):
        lines = self._run_mcp([
            {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}},
            {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
            {
                "jsonrpc": "2.0",
                "id": 3,
                "method": "tools/call",
                "params": {"name": "org_info", "arguments": {"org_slug": "example-org", "token": "canary-secret"}},
            },
            {
                "jsonrpc": "2.0",
                "id": 4,
                "method": "tools/call",
                "params": {"name": "org_info", "arguments": {"org_slug": "example-org", "cnb_token": "canary-secret"}},
            },
        ])
        self.assertEqual(len(lines), 4)
        self.assertEqual(lines[0]["result"]["serverInfo"]["name"], "cnb")
        tools = [t["name"] for t in lines[1]["result"]["tools"]]
        self.assertEqual(tools, ["org_info", "list_subgroups", "list_org_repos"])
        for idx in (2, 3):
            self.assertTrue(lines[idx]["result"]["isError"])
            self.assertIn("forbidden", lines[idx]["result"]["content"][0]["text"].lower())

    def test_ssrf_base_url_and_org_slug_traversal_rejected_without_network(self):
        reqs = [
            # SSRF / arbitrary host / cleartext / userinfo / custom port
            {"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": {
                "name": "org_info", "arguments": {"org_slug": "example-org", "base_url": "https://attacker.example"},
            }},
            {"jsonrpc": "2.0", "id": 11, "method": "tools/call", "params": {
                "name": "org_info", "arguments": {"org_slug": "example-org", "base_url": "http://cnb.cool"},
            }},
            {"jsonrpc": "2.0", "id": 12, "method": "tools/call", "params": {
                "name": "org_info", "arguments": {"org_slug": "example-org", "base_url": "https://user:pass@cnb.cool"},
            }},
            {"jsonrpc": "2.0", "id": 13, "method": "tools/call", "params": {
                "name": "org_info", "arguments": {"org_slug": "example-org", "base_url": "https://cnb.cool:8443"},
            }},
            # org_slug path traversal / query / fragment injection
            {"jsonrpc": "2.0", "id": 14, "method": "tools/call", "params": {
                "name": "list_org_repos", "arguments": {"org_slug": "x/../../user/tokens?a=1#"},
            }},
            {"jsonrpc": "2.0", "id": 15, "method": "tools/call", "params": {
                "name": "list_subgroups", "arguments": {"org_slug": "org?foo=bar"},
            }},
            {"jsonrpc": "2.0", "id": 16, "method": "tools/call", "params": {
                "name": "org_info", "arguments": {"org_slug": "../etc"},
            }},
            # Invalid JSON returns -32700 parse error
            "{not valid json",
        ]
        lines = self._run_mcp(reqs)
        self.assertEqual(len(lines), 8)
        for idx in range(7):
            self.assertTrue(lines[idx]["result"]["isError"], f"case #{idx} must fail closed: {lines[idx]}")
        self.assertEqual(lines[7]["error"]["code"], -32700)

    def test_allowlisted_host_and_response_token_redaction(self):
        srv = HTTPServer(("127.0.0.1", 0), _MockCNBHandler)
        port = srv.server_address[1]
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                cred = Path(tmp) / "env.json"
                cred.write_text(json.dumps({"token": _MockCNBHandler.token_expected}), encoding="utf-8")
                os.chmod(cred, 0o600)
                lines = self._run_mcp(
                    [
                        {
                            "jsonrpc": "2.0",
                            "id": 20,
                            "method": "tools/call",
                            "params": {
                                "name": "org_info",
                                "arguments": {
                                    "org_slug": "example-org/sub.team",
                                    "base_url": "https://cnb.corp.example",
                                },
                            },
                        }
                    ],
                    env_extra={
                        "DOOPS_CRED_FILE_CNB_CREDENTIAL": str(cred),
                        "DOOPS_PLUGIN_CNB_ORGS_JSON": json.dumps(
                            [{"org_slug": "example-org/sub.team", "base_url": "https://cnb.corp.example"}]
                        ),
                        "DOOPS_CNB_API_BASE_URL": f"http://127.0.0.1:{port}",
                    },
                )
                self.assertEqual(len(lines), 1)
                self.assertFalse(lines[0]["result"].get("isError", False), lines[0])
                text = lines[0]["result"]["content"][0]["text"]
                self.assertNotIn(_MockCNBHandler.token_expected, text)
                self.assertIn("***REDACTED***", text)
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
