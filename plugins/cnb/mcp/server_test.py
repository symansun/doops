#!/usr/bin/env python3
"""Unit tests for CNB standalone read-only stdio MCP server."""
from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path

SERVER_PATH = Path(__file__).resolve().parent / "server.py"


class CNBMCPServerTest(unittest.TestCase):
    def test_stdio_initialize_list_and_secret_rejection(self):
        reqs = [
            {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}},
            {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
            {
                "jsonrpc": "2.0",
                "id": 3,
                "method": "tools/call",
                "params": {"name": "org_info", "arguments": {"org_slug": "example-org", "token": "canary-secret"}},
            },
        ]
        stdin_data = "\n".join(json.dumps(r) for r in reqs) + "\n"
        proc = subprocess.run(
            [sys.executable, str(SERVER_PATH)],
            input=stdin_data,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=True,
        )
        lines = [json.loads(line) for line in proc.stdout.strip().splitlines() if line.strip()]
        self.assertEqual(len(lines), 3)
        self.assertEqual(lines[0]["result"]["serverInfo"]["name"], "cnb")
        tools = [t["name"] for t in lines[1]["result"]["tools"]]
        self.assertEqual(tools, ["org_info", "list_subgroups", "list_org_repos"])
        self.assertTrue(lines[2]["result"]["isError"])
        self.assertIn("forbidden", lines[2]["result"]["content"][0]["text"].lower())


if __name__ == "__main__":
    unittest.main()
