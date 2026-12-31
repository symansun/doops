#!/usr/bin/env python3
"""Tests for the standalone DoDNS plugin stdio MCP server."""
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SERVER_PY = Path(__file__).resolve().parent / "server.py"


def call_mcp(requests: list[dict], cwd: str, env_extra: dict | None = None) -> list[dict]:
    env = os.environ.copy()
    if env_extra:
        env.update(env_extra)
    payload = "\n".join(json.dumps(r) for r in requests) + "\n"
    proc = subprocess.run(
        [sys.executable, str(SERVER_PY)],
        input=payload,
        text=True,
        capture_output=True,
        cwd=cwd,
        env=env,
        timeout=30,
        check=True,
    )
    return [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]


class DoDNSPluginMCPTest(unittest.TestCase):
    def test_initialize_list_and_zone_render(self):
        with tempfile.TemporaryDirectory() as tmp:
            resps = call_mcp([
                {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}},
                {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
                {"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {
                    "name": "zone_render",
                    "arguments": {"zone": "example.org", "ns_host": "ns1.example.org", "ns_ip": "198.51.100.10"},
                }},
            ], cwd=tmp)
            self.assertEqual(resps[0]["result"]["serverInfo"]["name"], "dodns-plugin-mcp")
            tool_names = [t["name"] for t in resps[1]["result"]["tools"]]
            for expected in (
                "query", "check_recursion", "zone_render", "zone_check",
                "policy_status", "blocklist_list",
                "record_add", "record_replace", "record_delete", "alidns_ensure",
                "rpz_init", "block_domain", "unblock_domain", "block_ip", "unblock_ip",
            ):
                self.assertIn(expected, tool_names)
            self.assertFalse(resps[2]["result"]["isError"])
            self.assertIn("IN SOA ns1.example.org.", resps[2]["result"]["content"][0]["text"])

    def test_blocking_tools_lifecycle_rollback_and_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            ok_bin = Path(tmp) / "ok.sh"
            ok_bin.write_text("#!/bin/sh\necho ok\nexit 0\n", encoding="utf-8")
            ok_bin.chmod(ok_bin.stat().st_mode | stat.S_IXUSR)

            fail_bin = Path(tmp) / "fail.sh"
            fail_bin.write_text("#!/bin/sh\necho check failed >&2\nexit 1\n", encoding="utf-8")
            fail_bin.chmod(fail_bin.stat().st_mode | stat.S_IXUSR)

            env_ok = {
                "DODNS_CHECKZONE_BIN": str(ok_bin),
                "DODNS_CHECKCONF_BIN": str(ok_bin),
                "DODNS_RNDC_BIN": str(ok_bin),
            }

            # 1. rpz_init + block_domain + block_ip (answer_ip, client_ip, acl_deny) + blocklist_list + policy_status
            conf = Path(tmp) / "named.conf"
            conf.write_text(
                'include "dodns-blocked-clients.acl";\n'
                'options { response-policy { zone "rpz.local"; } qname-wait-recurse no; };\n'
                'zone "rpz.local" { type master; file "' + str(Path(tmp) / "db.rpz.local") + '"; };\n',
                encoding="utf-8",
            )
            resps = call_mcp([
                {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {
                    "name": "rpz_init", "arguments": {"rpz_file": "db.rpz.local", "rpz_zone": "rpz.local"},
                }},
                {"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {
                    "name": "block_domain", "arguments": {"rpz_file": "db.rpz.local", "domain": "c3pool.com", "action": "nxdomain", "reason": "mining", "reload": True},
                }},
                {"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {
                    "name": "block_ip", "arguments": {"scope": "answer_ip", "rpz_file": "db.rpz.local", "ip": "198.51.100.7", "action": "drop"},
                }},
                {"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": {
                    "name": "block_ip", "arguments": {"scope": "client_ip", "rpz_file": "db.rpz.local", "ip": "172.16.55.99", "protected_ips": ["172.16.55.4"]},
                }},
                {"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": {
                    "name": "block_ip", "arguments": {"scope": "acl_deny", "acl_file": "dodns-blocked-clients.acl", "named_conf": "named.conf", "ip": "172.16.55.88", "reload": True},
                }},
                {"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": {
                    "name": "blocklist_list", "arguments": {"rpz_file": "db.rpz.local", "acl_file": "dodns-blocked-clients.acl"},
                }},
                {"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": {
                    "name": "policy_status", "arguments": {"named_conf": "named.conf"},
                }},
            ], cwd=tmp, env_extra=env_ok)
            for r in resps:
                self.assertFalse(r["result"]["isError"], r)
            listed = json.loads(resps[5]["result"]["content"][0]["text"])
            self.assertEqual(listed["counts"]["domain"], 2)
            self.assertEqual(listed["counts"]["answer_ip"], 1)
            self.assertEqual(listed["counts"]["client_ip"], 1)
            self.assertEqual(listed["counts"]["acl_deny"], 1)
            pol = json.loads(resps[6]["result"]["content"][0]["text"])
            self.assertTrue(pol["rpz_enabled"])
            self.assertTrue(pol["blocking_active"])

            # 2. Protected infrastructure IP, path traversal, and secret args MUST fail closed
            guards = call_mcp([
                {"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": {
                    "name": "block_ip", "arguments": {"scope": "client_ip", "rpz_file": "db.rpz.local", "ip": "172.16.55.4", "protected_ips": ["172.16.55.4"]},
                }},
                {"jsonrpc": "2.0", "id": 11, "method": "tools/call", "params": {
                    "name": "block_domain", "arguments": {"rpz_file": "../escape.rpz", "domain": "c3pool.com"},
                }},
                {"jsonrpc": "2.0", "id": 12, "method": "tools/call", "params": {
                    "name": "block_domain", "arguments": {"rpz_file": "db.rpz.local", "domain": "x.example.com", "secret": "canary"},
                }},
            ], cwd=tmp, env_extra=env_ok)
            for r in guards:
                self.assertTrue(r["result"]["isError"], r)

            # 3. Failing named-checkzone restores db.rpz.local; failing named-checkconf restores ACL;
            #    failing checkzone on brand-new rpz_init unlinks the new file.
            before_rpz = (Path(tmp) / "db.rpz.local").read_text(encoding="utf-8")
            before_acl = (Path(tmp) / "dodns-blocked-clients.acl").read_text(encoding="utf-8")
            rb = call_mcp([
                {"jsonrpc": "2.0", "id": 20, "method": "tools/call", "params": {
                    "name": "block_domain", "arguments": {"rpz_file": "db.rpz.local", "domain": "badzone.example.com"},
                }},
                {"jsonrpc": "2.0", "id": 21, "method": "tools/call", "params": {
                    "name": "block_ip", "arguments": {"scope": "acl_deny", "acl_file": "dodns-blocked-clients.acl", "named_conf": "named.conf", "ip": "198.51.100.99"},
                }},
                {"jsonrpc": "2.0", "id": 22, "method": "tools/call", "params": {
                    "name": "rpz_init", "arguments": {"rpz_file": "db.rpz.broken"},
                }},
            ], cwd=tmp, env_extra={"DODNS_CHECKZONE_BIN": str(fail_bin), "DODNS_CHECKCONF_BIN": str(fail_bin)})
            for r in rb:
                self.assertTrue(r["result"]["isError"], r)
            self.assertEqual((Path(tmp) / "db.rpz.local").read_text(encoding="utf-8"), before_rpz)
            self.assertEqual((Path(tmp) / "dodns-blocked-clients.acl").read_text(encoding="utf-8"), before_acl)
            self.assertFalse((Path(tmp) / "db.rpz.broken").exists())

            # 4. Unblock domain & IP cleanly
            unblock = call_mcp([
                {"jsonrpc": "2.0", "id": 30, "method": "tools/call", "params": {
                    "name": "unblock_domain", "arguments": {"rpz_file": "db.rpz.local", "domain": "c3pool.com"},
                }},
                {"jsonrpc": "2.0", "id": 31, "method": "tools/call", "params": {
                    "name": "unblock_ip", "arguments": {"scope": "acl_deny", "acl_file": "dodns-blocked-clients.acl", "ip": "172.16.55.88"},
                }},
            ], cwd=tmp, env_extra=env_ok)
            for r in unblock:
                self.assertFalse(r["result"]["isError"], r)
            self.assertIn("none;", (Path(tmp) / "dodns-blocked-clients.acl").read_text(encoding="utf-8"))

    def test_zone_mutation_auto_rollback_and_path_secret_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            zone_content = (
                "$TTL 600\n"
                "@   IN SOA ns1.example.org. dns-admin.example.org. (\n"
                "        2026010101 ; serial\n"
                "        3600       ; refresh\n"
                "        900        ; retry\n"
                "        1209600    ; expire\n"
                "        600        ; minimum\n"
                ")\n"
                "    IN NS ns1.example.org.\n"
                "ns1 IN A 198.51.100.10\n"
            )
            zone_file = Path(tmp) / "db.example.org"
            zone_file.write_text(zone_content, encoding="utf-8")

            fail_check = Path(tmp) / "checkzone-fail.sh"
            fail_check.write_text("#!/bin/sh\necho syntax broken >&2\nexit 1\n", encoding="utf-8")
            fail_check.chmod(fail_check.stat().st_mode | stat.S_IXUSR)

            # 1. Failing checkzone MUST restore original zone bytes!
            r1 = call_mcp([{"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": {
                "name": "record_add",
                "arguments": {"zone": "example.org", "zone_file": "db.example.org", "name": "bad", "type": "A", "value": "203.0.113.9"},
            }}], cwd=tmp, env_extra={"DODNS_CHECKZONE_BIN": str(fail_check)})[0]
            self.assertTrue(r1["result"]["isError"])
            self.assertIn("automatically restored from backup", r1["result"]["content"][0]["text"])
            self.assertEqual(zone_file.read_text(encoding="utf-8"), zone_content)

            # 2. Path escape & secret argument MUST fail closed!
            r2 = call_mcp([
                {"jsonrpc": "2.0", "id": 11, "method": "tools/call", "params": {
                    "name": "record_add",
                    "arguments": {"zone_file": "../escape", "name": "a", "type": "A", "value": "203.0.113.9"},
                }},
                {"jsonrpc": "2.0", "id": 12, "method": "tools/call", "params": {
                    "name": "alidns_ensure",
                    "arguments": {"domain": "example.org", "rr": "app", "value": "203.0.113.9", "api_key": "canary"},
                }},
                {"jsonrpc": "2.0", "id": 13, "method": "tools/call", "params": {
                    "name": "alidns_ensure",
                    "arguments": {"domain": "example.org", "rr": "app", "type": "A", "value": "203.0.113.9", "dry_run": True},
                }},
            ], cwd=tmp)
            self.assertTrue(r2[0]["result"]["isError"])
            self.assertTrue(r2[1]["result"]["isError"])
            self.assertFalse(r2[2]["result"]["isError"])
            self.assertIn('"dryRun": true', r2[2]["result"]["content"][0]["text"])


class CheckRecursionToolTest(unittest.TestCase):
    def test_ra_does_not_assert_open_and_named_conf_classifies(self):
        sys.path.insert(0, str(SERVER_PY.parent))
        import server

        original = server.dodns.raw_udp_query
        server.dodns.raw_udp_query = lambda *args, **kwargs: {"server": "127.0.0.1:53", "ra": True, "rcode": 0}
        previous_root = os.environ.get("DODNS_ALLOWED_ZONE_ROOT")
        try:
            granted = json.loads(server.dispatch_tool("check_recursion", {"server": "127.0.0.1"}))
            self.assertTrue(granted["recursion_granted"])
            self.assertNotIn("open_recursion", granted)
            with tempfile.TemporaryDirectory() as tmp:
                os.environ["DODNS_ALLOWED_ZONE_ROOT"] = tmp
                conf = Path(tmp) / "named.conf"
                conf.write_text("options { allow-query { any; }; };\n", encoding="utf-8")
                classified = json.loads(server.dispatch_tool(
                    "check_recursion",
                    {"server": "127.0.0.1", "named_conf": str(conf)},
                ))
                self.assertEqual(classified["recursion_policy"], "open")
                self.assertTrue(classified["open_recursion"])
                self.assertTrue(classified["recursion_granted"])
                dry = call_mcp([
                    {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {
                        "name": "rpz_init",
                        "arguments": {"rpz_file": "db.rpz.local", "dry_run": True, "view": "default"},
                    }},
                ], cwd=tmp)
                self.assertFalse(dry[0]["result"]["isError"], dry[0])
                snippet = json.loads(dry[0]["result"]["content"][0]["text"])["named_conf_snippet"]
                self.assertIn("view_statements", snippet)
                self.assertNotIn('view "', snippet["view_statements"])
                self.assertNotIn("options {", snippet["view_statements"])
        finally:
            server.dodns.raw_udp_query = original
            if previous_root is None:
                os.environ.pop("DODNS_ALLOWED_ZONE_ROOT", None)
            else:
                os.environ["DODNS_ALLOWED_ZONE_ROOT"] = previous_root

    def test_alidns_ensure_timeout_budget_aligned_with_wait_public_seconds(self):
        sys.path.insert(0, str(SERVER_PY.parent))
        import server

        self.assertGreaterEqual(server._alidns_timeout_seconds({}), 180)
        self.assertEqual(server._alidns_timeout_seconds({"wait_public_seconds": 0}), 210)
        self.assertEqual(server._alidns_timeout_seconds({"wait_public_seconds": 180}), 210)
        self.assertEqual(server._alidns_timeout_seconds({"wait_public_seconds": 300}), 330)


if __name__ == "__main__":
    unittest.main()
