#!/usr/bin/env python3
"""Behavioral tests for the standalone DoSql plugin (dosql-read, dosql-apply,
dosql_exec.py compat shim, inspect.sh, and broker-backed stdio MCP server).

Compiles the real standalone `backend/dosql-engine` binary once per test run
and exercises real subprocess boundaries + real Unix Domain Socket `/skill-exec`.
"""
from __future__ import annotations

import http.server
import json
import os
import socketserver
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path

PLUGIN_ROOT = Path(__file__).resolve().parent
REPO_ROOT = PLUGIN_ROOT.parent.parent
ENGINE_DIR = REPO_ROOT / "backend" / "dosql-engine"
SCRIPTS_DIR = PLUGIN_ROOT / "scripts"
MCP_SERVER = PLUGIN_ROOT / "mcp" / "server.py"
DOSQL_READ = SCRIPTS_DIR / "dosql-read"
DOSQL_APPLY = SCRIPTS_DIR / "dosql-apply"
INSPECT_SH = SCRIPTS_DIR / "inspect.sh"
SHIM_PY = SCRIPTS_DIR / "dosql_exec.py"


class _UnixHTTPServer(socketserver.UnixStreamServer):
    allow_reuse_address = True


class DoSqlPluginBehavioralTest(unittest.TestCase):
    _engine_tmp: tempfile.TemporaryDirectory[str]
    _engine_bin: Path

    @classmethod
    def setUpClass(cls) -> None:
        cls._engine_tmp = tempfile.TemporaryDirectory(prefix="dosql-engine-test-")
        cls._engine_bin = Path(cls._engine_tmp.name) / "dosql-engine"
        proc = subprocess.run(
            ["go", "build", "-o", str(cls._engine_bin), "./cmd/dosql-engine"],
            cwd=str(ENGINE_DIR),
            capture_output=True,
            text=True,
            timeout=120,
        )
        if proc.returncode != 0:
            raise RuntimeError(f"failed to build dosql-engine: {proc.stderr}")

    @classmethod
    def tearDownClass(cls) -> None:
        cls._engine_tmp.cleanup()

    def _base_env(self, **extra: str) -> dict[str, str]:
        env = os.environ.copy()
        for k in list(env.keys()):
            if k.startswith("DOOPS_CRED_FILE_") or k in ("DOOPS_BROKER_SOCKET", "DOOPS_SESSION_APPLY"):
                env.pop(k, None)
        env["DOOPS_DOSQL_ENGINE"] = str(self._engine_bin)
        env.update(extra)
        return env

    def test_dosql_read_hard_blocks_write_modes_and_inspect_emits_series(self) -> None:
        proc = subprocess.run(
            [str(DOSQL_READ), "--mode", "execute", "--sql", "DELETE FROM t WHERE id=1"],
            capture_output=True,
            text=True,
            env=self._base_env(),
        )
        self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
        payload = json.loads(proc.stdout)
        self.assertFalse(payload["ok"])
        self.assertIn("readonly_entrypoint_violation", payload["error"])

        insp = subprocess.run(
            [str(INSPECT_SH)],
            capture_output=True,
            text=True,
            env=self._base_env(),
        )
        self.assertEqual(insp.returncode, 0, insp.stdout + insp.stderr)
        env_json = json.loads(insp.stdout)
        self.assertEqual(env_json["status"], "pass")
        self.assertEqual(len(env_json["series"]), 4)
        self.assertEqual(len(env_json["coverage_gaps"]), 1)

    def test_dosql_apply_and_compat_shim_enforce_session_apply_flag(self) -> None:
        proc = subprocess.run(
            [str(DOSQL_APPLY), "--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"],
            capture_output=True,
            text=True,
            env=self._base_env(DOOPS_SESSION_APPLY="0"),
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn("skill_exec_apply_required", proc.stdout)

        shim_write = subprocess.run(
            [sys.executable, str(SHIM_PY), "--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"],
            capture_output=True,
            text=True,
            env=self._base_env(DOOPS_SESSION_APPLY="0"),
        )
        self.assertEqual(shim_write.returncode, 2)
        self.assertIn("skill_exec_apply_required", shim_write.stdout)

        shim_inspect = subprocess.run(
            [sys.executable, str(SHIM_PY), "--mode", "inspect"],
            capture_output=True,
            text=True,
            env=self._base_env(DOOPS_SESSION_APPLY="0"),
        )
        self.assertEqual(shim_inspect.returncode, 0, shim_inspect.stdout + shim_inspect.stderr)
        self.assertEqual(json.loads(shim_inspect.stdout)["status"], "pass")

    def test_mcp_server_delegates_per_call_credentials_via_uds_broker(self) -> None:
        received: list[dict] = []

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                length = int(self.headers.get("Content-Length", "0"))
                body = json.loads(self.rfile.read(length).decode("utf-8"))
                received.append(body)
                if body.get("script") == "scripts/dosql-apply":
                    self.send_response(403)
                    self.end_headers()
                    self.wfile.write(b"skill_exec_apply_required: script requires an --apply session")
                    return
                resp = {
                    "ok": True,
                    "skill": "dosql",
                    "script": body["script"],
                    "exit_code": 0,
                    "stdout": json.dumps({"ok": True, "mode": "query", "rows": [[1]], "row_count": 1}),
                }
                raw = json.dumps(resp).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def log_message(self, format: str, *args: object) -> None:
                return

        with tempfile.TemporaryDirectory(prefix="dosql-mcp-") as tmp:
            ws_base = Path(tmp) / "ws"
            sess_dir = ws_base / "ses_demo_01"
            sess_dir.mkdir(parents=True)
            sock_path = Path(tmp) / "broker.sock"

            srv = _UnixHTTPServer(str(sock_path), Handler)
            t = threading.Thread(target=srv.serve_forever, daemon=True)
            t.start()
            try:
                requests_payload = "\n".join([
                    json.dumps({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}}),
                    json.dumps({"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}}),
                    json.dumps({
                        "jsonrpc": "2.0", "id": 3, "method": "tools/call",
                        "params": {
                            "name": "query",
                            "arguments": {
                                "credential": "agentcloud-mysql-dosql",
                                "database": "app_orders",
                                "sql": "SELECT 1",
                            },
                        },
                    }),
                    json.dumps({
                        "jsonrpc": "2.0", "id": 4, "method": "tools/call",
                        "params": {
                            "name": "query",
                            "arguments": {"credential": "db-ro", "password": "leak", "sql": "SELECT 1"},
                        },
                    }),
                    json.dumps({
                        "jsonrpc": "2.0", "id": 5, "method": "tools/call",
                        "params": {
                            "name": "execute",
                            "arguments": {"credential": "agentcloud-mysql-dosql", "sql": "UPDATE t SET a=1 WHERE id=1"},
                        },
                    }),
                ]) + "\n"

                env = self._base_env(
                    DOOPS_BROKER_SOCKET=str(sock_path),
                    DOOPS_WORKSPACE_ROOT_BASE=str(ws_base),
                )
                proc = subprocess.run(
                    [sys.executable, str(MCP_SERVER)],
                    input=requests_payload,
                    capture_output=True,
                    text=True,
                    cwd=str(sess_dir),
                    env=env,
                    timeout=30,
                )
                self.assertEqual(proc.returncode, 0, proc.stderr)
                responses = [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]
                self.assertEqual(len(responses), 5)

                # tools/list exposes all 7 tools with credential parameter
                tools = responses[1]["result"]["tools"]
                self.assertEqual(len(tools), 7)

                # id=3 query delegated to scripts/dosql-read with DB credential lease
                self.assertFalse(responses[2]["result"]["isError"])
                self.assertEqual(received[0]["session_id"], "ses_demo_01")
                self.assertEqual(received[0]["script"], "scripts/dosql-read")
                self.assertEqual(received[0]["credentials"], {"DB": "agentcloud-mysql-dosql"})
                self.assertIn("--database", received[0]["args"])

                # id=4 plaintext password arg rejected before touching broker
                self.assertTrue(responses[3]["result"]["isError"])
                self.assertIn("plaintext_secret_forbidden", responses[3]["result"]["content"][0]["text"])

                # id=5 execute routed to scripts/dosql-apply and denied by read-only broker
                self.assertTrue(responses[4]["result"]["isError"])
                self.assertIn("skill_exec_apply_required", responses[4]["result"]["content"][0]["text"])
                self.assertEqual(received[1]["script"], "scripts/dosql-apply")
            finally:
                srv.shutdown()
                srv.server_close()


if __name__ == "__main__":
    unittest.main()
