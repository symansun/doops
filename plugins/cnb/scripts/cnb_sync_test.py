#!/usr/bin/env python3
"""Unit tests for CNB plugin discovery & sync payload emitter."""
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

sys.path.insert(0, str(Path(__file__).resolve().parent))
import cnb_sync  # noqa: E402


class MockCNBHandler(BaseHTTPRequestHandler):
    token_expected = "cnb-canary-secret-token-9999"

    def log_message(self, format, *args):  # noqa: A002
        return

    def _send_json(self, code: int, body: object, headers: dict[str, str] | None = None):
        raw = json.dumps(body).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        if headers:
            for k, v in headers.items():
                self.send_header(k, v)
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):  # noqa: N802
        auth = self.headers.get("Authorization", "")
        if auth != f"Bearer {self.token_expected}":
            self._send_json(401, {"errmsg": "unauthorized"})
            return

        path, _, qs = self.path.partition("?")
        params = {}
        for part in qs.split("&"):
            if "=" in part:
                k, v = part.split("=", 1)
                params[k] = v

        if path == "/example-org":
            self._send_json(
                200,
                {
                    "id": "2110661102459105280",
                    "name": "example-org",
                    "path": "example-org",
                    "sub_group_count": 2,
                    "all_sub_repo_count": 4,
                    "sub_repo_count": 1,
                    "access_role": "Owner",
                },
            )
            return

        if path == "/example-org/-/sub-groups":
            self._send_json(
                200,
                [
                    {"id": "101", "name": "qsdz", "path": "example-org/qsdz"},
                    {"id": "102", "name": "security", "path": "example-org/security"},
                ],
                {"x-cnb-total": "2"},
            )
            return

        if path == "/example-org/-/repos":
            status = params.get("status", "active")
            page = int(params.get("page", "1"))
            if status == "active":
                if page == 1:
                    self._send_json(
                        200,
                        [
                            {
                                "id": "2001",
                                "name": "skill",
                                "path": "example-org/security/skill",
                                "web_url": "https://cnb.cool/example-org/security/skill",
                                "visibility_level": "Private",
                                "freeze": False,
                                "languages": {"language": "Shell"},
                                "description": "Security skill repo",
                            },
                            {
                                "id": "2002",
                                "name": "skill",
                                "path": "example-org/qsdz/skill",
                                "web_url": "https://cnb.cool/example-org/qsdz/skill",
                                "visibility_level": "Private",
                                "freeze": False,
                                "languages": {"language": "Go"},
                                "description": "QSDZ skill repo",
                            },
                        ],
                        {"x-cnb-total": "3"},
                    )
                elif page == 2:
                    self._send_json(
                        200,
                        [
                            {
                                "id": "2003",
                                "name": "portal",
                                "path": "example-org/portal",
                                "web_url": "https://cnb.cool/example-org/portal",
                                "visibility_level": "Public",
                                "freeze": False,
                                "languages": {"language": "TypeScript"},
                            }
                        ],
                        {"x-cnb-total": "3"},
                    )
                else:
                    self._send_json(200, [], {"x-cnb-total": "3"})
                return
            if status == "archived":
                self._send_json(
                    200,
                    [
                        {
                            "id": "2004",
                            "name": "legacy-app",
                            "path": "example-org/qsdz/legacy-app",
                            "web_url": "https://cnb.cool/example-org/qsdz/legacy-app",
                            "visibility_level": "Private",
                            "freeze": True,
                            "status": "archived",
                        }
                    ],
                    {"x-cnb-total": "1"},
                )
                return

        if path == "/restricted-org":
            self._send_json(403, {"errmsg": f"forbidden token={self.token_expected}"})
            return

        self._send_json(404, {"errmsg": "not found"})


class CNBSyncTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = HTTPServer(("127.0.0.1", 0), MockCNBHandler)
        cls.port = cls.server.server_address[1]
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def test_paginated_discovery_suborgs_archived_and_same_name_dedupe(self):
        api_url = f"http://127.0.0.1:{self.port}"
        res = cnb_sync.discover_cnb_orgs(
            org_configs=[
                {
                    "org_slug": "example-org",
                    "base_url": "cnb.cool",
                    "include_sub_orgs": "true",
                    "include_archived": "true",
                    "enabled": "true",
                },
                {
                    "org_slug": "disabled-org",
                    "base_url": "cnb.cool",
                    "include_sub_orgs": "true",
                    "include_archived": "true",
                    "enabled": "false",
                },
            ],
            token=MockCNBHandler.token_expected,
            global_include_archived=True,
            page_size=2,
            git_cred_ref="git-cnb",
            dry_run=False,
            api_override=api_url,
        )
        art = res["artifact"]
        payload = res["sync_payload"]
        self.assertEqual(art["status"], "pass")
        self.assertEqual(len(payload["items"]), 4)
        by_ext = {it["external_id"]: it for it in payload["items"]}
        self.assertIn("cnb:cnb.cool:2001", by_ext)
        self.assertIn("cnb:cnb.cool:2002", by_ext)
        self.assertEqual(by_ext["cnb:cnb.cool:2001"]["repo_path"], "example-org/security/skill")
        self.assertEqual(by_ext["cnb:cnb.cool:2002"]["repo_path"], "example-org/qsdz/skill")
        self.assertEqual(by_ext["cnb:cnb.cool:2004"]["repo_status"], "archived")
        self.assertEqual(by_ext["cnb:cnb.cool:2001"]["credential_ref"], "git-cnb")
        metrics = {m["key"]: m["value"] for m in art["metrics"]}
        self.assertEqual(metrics["cnb_orgs_total"], 1)
        self.assertEqual(metrics["cnb_subgroups_total"], 2)
        self.assertEqual(metrics["cnb_repos_discovered"], 4)
        self.assertEqual(metrics["cnb_repos_active"], 3)
        self.assertEqual(metrics["cnb_repos_archived"], 1)

    def test_restricted_org_and_token_redaction(self):
        api_url = f"http://127.0.0.1:{self.port}"
        res = cnb_sync.discover_cnb_orgs(
            org_configs=[
                {
                    "org_slug": "restricted-org",
                    "base_url": "cnb.cool",
                    "include_sub_orgs": "true",
                    "include_archived": "true",
                    "enabled": "true",
                }
            ],
            token=MockCNBHandler.token_expected,
            global_include_archived=True,
            page_size=50,
            git_cred_ref="",
            dry_run=False,
            api_override=api_url,
        )
        art = res["artifact"]
        payload = res["sync_payload"]
        self.assertEqual(art["status"], "critical")
        self.assertEqual(payload["restricted_orgs"], ["restricted-org"])
        raw = json.dumps(res, ensure_ascii=False)
        self.assertNotIn(MockCNBHandler.token_expected, raw)

    def test_empty_orgs_config_is_coverage_gap_without_false_warning(self):
        api_url = f"http://127.0.0.1:{self.port}"
        res = cnb_sync.discover_cnb_orgs(
            org_configs=[],
            token=MockCNBHandler.token_expected,
            global_include_archived=True,
            page_size=50,
            git_cred_ref="",
            dry_run=False,
            api_override=api_url,
        )
        art = res["artifact"]
        self.assertEqual(art["status"], "pass")
        self.assertEqual(art["checks"][0]["status"], "info")
        self.assertEqual(art["checks"][0]["signal_class"], "coverage_gap")
        self.assertGreaterEqual(len(art["coverage_gaps"]), 1)

    def test_cli_entrypoint_reads_cred_file_and_emits_trailer(self):
        with tempfile.TemporaryDirectory() as tmp:
            cred_path = os.path.join(tmp, "env.json")
            with open(cred_path, "w", encoding="utf-8") as fh:
                json.dump({"token": MockCNBHandler.token_expected}, fh)
            env = os.environ.copy()
            env["DOOPS_CRED_FILE_CNB_CREDENTIAL"] = cred_path
            env["DOOPS_CNB_API_BASE_URL"] = f"http://127.0.0.1:{self.port}"
            env["DOOPS_PLUGIN_CNB_ORGS_JSON"] = json.dumps(
                [{"org_slug": "example-org", "base_url": "cnb.cool", "include_sub_orgs": "true", "include_archived": "true", "enabled": "true"}]
            )
            env["DOOPS_INPUT_PAGE_SIZE"] = "2"
            env["DOOPS_TARGET_CLUSTER"] = "prod-east"
            env["DOOPS_TARGET_INSTANCE"] = "admin"
            proc = subprocess.run(
                ["sh", str(Path(__file__).resolve().parent / "inspect.sh")],
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=True,
            )
            self.assertNotIn(MockCNBHandler.token_expected, proc.stdout)
            self.assertIn("<!--DOOPS_CATALOG_SYNC_GZ:", proc.stdout)
            self.assertIn('"key":"cnb_repos_discovered"', proc.stdout)
            self.assertIn('"value":4', proc.stdout)


if __name__ == "__main__":
    unittest.main()
