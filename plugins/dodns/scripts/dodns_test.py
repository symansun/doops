#!/usr/bin/env python3
import datetime as dt
import json
import os
import shutil
import socket
import struct
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import dodns


class DoDNSTest(unittest.TestCase):
    def test_zone_serial_and_record_lifecycle(self):
        today = dt.date(2026, 11, 28)
        zone = dodns.render_minimal_zone("example.com", "ns1.example.com", "203.0.113.10")
        self.assertIn("ns1 IN A 203.0.113.10", zone)

        updated, s1 = dodns.append_record(zone, dodns.Record("app", "A", "203.0.113.20", 300), today=today)
        self.assertIn("app 300 IN A 203.0.113.20", updated)
        self.assertTrue(s1.startswith("20261128"))

        replaced, s2, count = dodns.replace_record(updated, dodns.Record("app", "A", "203.0.113.21", 600), today=today)
        self.assertEqual(count, 1)
        self.assertEqual(int(s2), int(s1) + 1)
        self.assertIn("app 600 IN A 203.0.113.21", replaced)

        deleted, s3, dcount = dodns.delete_record(replaced, "app", "A", today=today)
        self.assertEqual(dcount, 1)
        self.assertEqual(int(s3), int(s2) + 1)
        self.assertNotIn("203.0.113.21", deleted)

    def test_invalid_record_rejected(self):
        with self.assertRaises(ValueError):
            dodns.Record("app", "BADTYPE", "203.0.113.1").bind_line()
        with self.assertRaises(ValueError):
            dodns.Record("bad name", "A", "203.0.113.1").bind_line()

    def test_wire_query_and_parse_a_and_txt(self):
        q = dodns.build_query("app.example.com", "A", rd=True)
        txid = struct.unpack("!H", q[:2])[0]
        # Craft minimal response: QR=1, RD=1, RA=1 (0x8180), 1 question, 1 A answer
        question = q[12:]
        ans = b"\xc0\x0c" + struct.pack("!HHIH", 1, 1, 300, 4) + bytes([203, 0, 113, 42])
        resp = struct.pack("!HHHHHH", txid, 0x8180, 1, 1, 0, 0) + question + ans
        parsed = dodns.parse_response(resp)
        self.assertEqual(parsed["rcode"], 0)
        self.assertTrue(parsed["ra"])
        self.assertEqual(parsed["answers"][0]["value"], "203.0.113.42")

    def test_rpz_domain_blocking_actions_idempotency_and_validation(self):
        today = dt.date(2026, 12, 9)
        rpz = dodns.render_rpz_zone("rpz.local", ttl=300, today=today)
        self.assertIn("IN SOA localhost. dns-admin.rpz.local.", rpz)

        # nxdomain + subdomains
        rpz1, s1, cnt1 = dodns.upsert_rpz_domain_block(
            rpz, "c3pool.com", "nxdomain", include_subdomains=True, reason="mining pool", expires="2025-01-01T00:00:00Z", today=today
        )
        self.assertEqual(cnt1, 2)
        self.assertIn("c3pool.com IN CNAME . ; dodns-block kind=domain target=c3pool.com action=nxdomain expires=2025-01-01T00:00:00Z reason=mining pool", rpz1)
        self.assertIn("*.c3pool.com IN CNAME . ;", rpz1)

        # idempotent update to sinkhole replaces prior entries without duplicates
        rpz2, s2, cnt2 = dodns.upsert_rpz_domain_block(
            rpz1, "C3POOL.COM.", "sinkhole", include_subdomains=False, sinkhole_ip="10.255.0.1", reason="sinkhole", today=today
        )
        self.assertEqual(cnt2, 1)
        self.assertEqual(int(s2), int(s1) + 1)
        self.assertNotIn("*.c3pool.com", rpz2)
        self.assertIn("c3pool.com IN A 10.255.0.1", rpz2)

        # nodata, drop, passthru
        for act, expected in (("nodata", "IN CNAME *."), ("drop", "IN CNAME rpz-drop."), ("passthru", "IN CNAME rpz-passthru.")):
            z, _, _ = dodns.upsert_rpz_domain_block(rpz, "supportxmr.com", act, include_subdomains=False, today=today)
            self.assertIn(f"supportxmr.com {expected}", z)

        # invalid domains rejected (bare TLD, wildcard, IP literal)
        for bad in ("com", "*.c3pool.com", "203.0.113.5", "bad domain"):
            with self.assertRaises(ValueError):
                dodns.normalize_block_domain(bad)

        # remove & missing domain raises ValueError
        rpz3, _, removed = dodns.remove_rpz_domain_block(rpz2, "c3pool.com", include_subdomains=True, today=today)
        self.assertEqual(removed, 1)
        self.assertNotIn("c3pool.com", rpz3)
        with self.assertRaises(ValueError):
            dodns.remove_rpz_domain_block(rpz3, "c3pool.com")

    def test_rpz_ip_trigger_encoding_ipv4_and_ipv6(self):
        owner4, cidr4 = dodns.rpz_ip_trigger("198.51.100.42", "rpz-ip")
        self.assertEqual(owner4, "32.42.100.51.198.rpz-ip")
        self.assertEqual(cidr4, "198.51.100.42/32")

        owner4_net, cidr4_net = dodns.rpz_ip_trigger("172.16.55.12/24", "rpz-client-ip")
        self.assertEqual(owner4_net, "24.0.55.16.172.rpz-client-ip")
        self.assertEqual(cidr4_net, "172.16.55.0/24")

        owner6, cidr6 = dodns.rpz_ip_trigger("2001:db8::1", "rpz-ip")
        self.assertEqual(owner6, "128.1.zz.db8.2001.rpz-ip")
        self.assertEqual(cidr6, "2001:db8::1/128")

        owner6_lo, _ = dodns.rpz_ip_trigger("::1/128", "rpz-ip")
        self.assertEqual(owner6_lo, "128.1.zz.rpz-ip")

        with self.assertRaises(ValueError):
            dodns.rpz_ip_trigger("0.0.0.0/0", "rpz-ip")

    def test_rpz_ip_and_acl_blocking_with_safety_guards(self):
        today = dt.date(2026, 12, 9)
        rpz = dodns.render_rpz_zone("rpz.local", today=today)

        # answer_ip & client_ip
        rpz1, _, owner_ans, _ = dodns.upsert_rpz_ip_block(rpz, "198.51.100.7", scope="answer_ip", action="drop", reason="c2 ip", today=today)
        self.assertEqual(owner_ans, "32.7.100.51.198.rpz-ip")
        rpz2, _, owner_cli, _ = dodns.upsert_rpz_ip_block(
            rpz1, "172.16.55.99", scope="client_ip", action="nxdomain", protected_ips=["172.16.55.4"], today=today
        )
        self.assertEqual(owner_cli, "32.99.55.16.172.rpz-client-ip")

        # Loopback and protected DNS host IP refused; force_protected overrides protected_ips (never loopback)
        with self.assertRaises(ValueError):
            dodns.upsert_rpz_ip_block(rpz2, "127.0.0.1", scope="client_ip", action="nxdomain")
        with self.assertRaises(ValueError):
            dodns.upsert_rpz_ip_block(rpz2, "172.16.55.4", scope="client_ip", action="nxdomain", protected_ips=["172.16.55.4"])
        with self.assertRaises(ValueError):
            dodns.upsert_rpz_ip_block(rpz2, "10.0.0.0/8", scope="client_ip", action="nxdomain")

        # passthru exemption for a DNS host IP is allowed without force_protected
        rpz3, _, _, _ = dodns.upsert_rpz_ip_block(
            rpz2, "172.16.55.4", scope="client_ip", action="passthru", protected_ips=["172.16.55.4"], today=today
        )
        self.assertIn("32.4.55.16.172.rpz-client-ip IN CNAME rpz-passthru.", rpz3)

        # parse_rpz_rules & expired detection
        rules = dodns.parse_rpz_rules(rpz3, now=dt.datetime(2026, 12, 9, tzinfo=dt.timezone.utc))
        self.assertEqual(len(rules), 3)
        self.assertEqual({r["kind"] for r in rules}, {"answer_ip", "client_ip"})
        rpz_exp, _, _, _ = dodns.upsert_rpz_ip_block(
            rpz3, "203.0.113.55", scope="answer_ip", action="nxdomain", expires="2020-01-01T00:00:00Z", today=today
        )
        parsed_exp = dodns.parse_rpz_rules(rpz_exp, now=dt.datetime(2026, 12, 9, tzinfo=dt.timezone.utc))
        exp_rule = [r for r in parsed_exp if r["target"] == "203.0.113.55/32"][0]
        self.assertTrue(exp_rule["expired"])

        # remove ip from rpz
        rpz4, _, _, rem = dodns.remove_rpz_ip_block(rpz3, "198.51.100.7", scope="answer_ip", today=today)
        self.assertEqual(rem, 1)

        # ACL deny list lifecycle (empty renders `none;`)
        acl1, cidr1, _ = dodns.upsert_acl_ip_block("", "172.16.55.88", reason="scanner", protected_ips=["172.16.55.4"])
        self.assertIn("172.16.55.88/32; // dodns-block kind=acl_deny", acl1)
        self.assertEqual(cidr1, "172.16.55.88/32")
        with self.assertRaises(ValueError):
            dodns.upsert_acl_ip_block(acl1, "172.16.55.4", protected_ips=["172.16.55.4"])
        acl2, _, rem_acl = dodns.remove_acl_ip_block(acl1, "172.16.55.88")
        self.assertEqual(rem_acl, 1)
        self.assertIn("none;", acl2)

        # Multi-statement BIND file preservation & allow-list isolation
        multi_conf = (
            'acl "internal_clients" {\n'
            '    10.10.0.0/16;\n'
            '};\n\n'
            'acl "dodns_blocked_clients" {\n'
            '    none;\n'
            '};\n\n'
            'options {\n'
            '    allow-query { internal_clients; !dodns_blocked_clients; };\n'
            '};\n'
        )
        self.assertEqual(dodns.parse_acl_blocklist('acl "internal_clients" { 10.10.0.0/16; };'), [])
        with self.assertRaises(ValueError):
            dodns.upsert_acl_ip_block('acl "internal_clients" { 10.10.0.0/16; };', "198.51.100.44")
        spliced, _, _ = dodns.upsert_acl_ip_block(multi_conf, "198.51.100.44", reason="c2")
        self.assertIn('acl "internal_clients"', spliced)
        self.assertIn("10.10.0.0/16;", spliced)
        self.assertIn("198.51.100.44/32;", spliced)
        self.assertIn("options {", spliced)
        spliced_after, _, _ = dodns.remove_acl_ip_block(spliced, "198.51.100.44")
        self.assertIn('acl "internal_clients"', spliced_after)
        self.assertIn("options {", spliced_after)
        self.assertIn("none;", spliced_after)

    def test_inspect_bind_blocking_policy(self):
        with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory() as outside_tmp:
            t = Path(tmp)
            outside = Path(outside_tmp) / "outside.acl"
            outside.write_text('acl "dodns_blocked_clients" { 203.0.113.9/32; };\n', encoding="utf-8")
            allow_acl_path = t / "internal-clients.acl"
            allow_acl_path.write_text('acl "internal_clients" {\n    10.20.0.0/16;\n};\n', encoding="utf-8")
            rpz_path = t / "db.rpz.local"
            acl_path = t / "dodns-blocked-clients.acl"
            conf_path = t / "named.conf"

            rpz_text = dodns.render_rpz_zone("rpz.local")
            rpz_text, _, _ = dodns.upsert_rpz_domain_block(rpz_text, "c3pool.com", "nxdomain")
            rpz_text, _, _, _ = dodns.upsert_rpz_ip_block(rpz_text, "198.51.100.7", scope="answer_ip", action="drop")
            rpz_path.write_text(rpz_text, encoding="utf-8")

            acl_text, _, _ = dodns.upsert_acl_ip_block("", "172.16.55.88")
            acl_path.write_text(acl_text, encoding="utf-8")

            conf_path.write_text(
                f'include "{allow_acl_path}";\n'
                f'include "{acl_path}";\n'
                f'include "{outside}";\n'
                'options {\n'
                '    response-policy { zone "rpz.local"; } qname-wait-recurse no;\n'
                '    allow-query { internal_clients; !dodns_blocked_clients; };\n'
                '};\n'
                f'zone "rpz.local" {{ type master; file "{rpz_path}"; }};\n',
                encoding="utf-8",
            )
            status = dodns.inspect_bind_blocking_policy(str(conf_path))
            self.assertTrue(status["named_conf_found"])
            self.assertTrue(status["rpz_enabled"])
            self.assertTrue(status["blocking_active"])
            self.assertEqual(status["counts"]["domain"], 2)
            self.assertEqual(status["counts"]["answer_ip"], 1)
            self.assertEqual(status["counts"]["acl_deny"], 1)
            self.assertEqual(status["counts"]["total"], 4)
            self.assertNotIn(str(outside.resolve()), status["config_files"])
            self.assertEqual(status["allow_query_denies"], [])

            ordered = t / "ordered.conf"
            ordered.write_text(
                'options { allow-query { !dodns_blocked_clients; internal_clients; }; };\n',
                encoding="utf-8",
            )
            ordered_status = dodns.inspect_bind_blocking_policy(str(ordered))
            self.assertEqual(ordered_status["allow_query_denies"], ["dodns_blocked_clients"])


class RpzSnippetTest(unittest.TestCase):
    def test_without_view_is_toplevel_options_and_zone(self):
        snippet = dodns.render_rpz_named_conf_snippet()
        self.assertIn('response-policy {', snippet["options_snippet"])
        self.assertIn('zone "rpz.local";', snippet["options_snippet"])
        self.assertIn("qname-wait-recurse no;", snippet["options_snippet"])
        self.assertIn('file "/etc/bind/zones/db.rpz.local"', snippet["zone_snippet"])
        self.assertNotIn("view ", snippet["zone_snippet"])
        self.assertNotIn("options", snippet["zone_snippet"])
        self.assertEqual(snippet["placement"]["response_policy"], "inside options")
        self.assertEqual(snippet["placement"]["zone"], "top-level")
        self.assertNotIn("view_statements", snippet)

    def test_with_view_has_no_view_wrapper_or_options(self):
        snippet = dodns.render_rpz_named_conf_snippet(view="default", rpz_file="/etc/bind/zones/db.rpz.local")
        text = snippet["view_statements"]
        self.assertNotIn('view "', text)
        self.assertNotIn("options {", text)
        self.assertIn('response-policy {', text)
        self.assertIn('zone "rpz.local" {', text)
        self.assertIn("qname-wait-recurse no;", text)
        self.assertEqual(snippet["placement"]["response_policy"], 'inside view "default"')
        self.assertEqual(snippet["placement"]["zone"], 'inside view "default"')
        self.assertEqual(snippet["placement"]["acl"], "top-level")
        self.assertNotIn("options_snippet", snippet)

    def test_allow_query_negation_is_first_and_clients_are_a_parameter(self):
        snippet = dodns.render_rpz_named_conf_snippet(
            acl_file="/etc/bind/blocked.acl",
            allow_query_clients="corp_nets",
        )
        self.assertEqual(snippet["acl_placement"], "top-level")
        self.assertEqual(
            snippet["allow_query_snippet"],
            "allow-query { !dodns_blocked_clients; corp_nets; };",
        )

    def test_injected_names_are_rejected(self):
        with self.assertRaises(ValueError):
            dodns.render_rpz_named_conf_snippet(view='bad"; recursion yes;')
        with self.assertRaises(ValueError):
            dodns.render_rpz_named_conf_snippet(rpz_file='/tmp/x"; };\n')
        with self.assertRaises(ValueError):
            dodns.render_rpz_named_conf_snippet(acl_file="/etc/bind/a.acl", acl_name="bad;name")

    def test_view_snippet_passes_named_checkconf_when_docker_available(self):
        if shutil.which("docker") is None:
            self.skipTest("docker is not available; named-checkconf was not run")
        snippet = dodns.render_rpz_named_conf_snippet(view="default", rpz_file="/etc/bind/zones/db.rpz.local")
        conf = (
            'options {\n    directory "/var/cache/bind";\n    recursion no;\n};\n'
            'view "default" {\n    match-clients { any; };\n    '
            + snippet["response_policy_snippet"]
            + "\n    "
            + snippet["zone_snippet"]
            + "\n};\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "named.conf"
            path.write_text(conf, encoding="utf-8")
            proc = subprocess.run(
                [
                    "docker", "run", "--rm", "--entrypoint", "named-checkconf",
                    "-v", f"{path}:/etc/bind/named.conf:ro",
                    "internetsystemsconsortium/bind9:9.18",
                    "/etc/bind/named.conf",
                ],
                capture_output=True, text=True, timeout=180,
            )
        combined_lower = (proc.stderr + proc.stdout).lower()
        if proc.returncode != 0 and "named-checkconf" not in combined_lower and any(
            marker in combined_lower
            for marker in ("pull", "cannot connect to the docker daemon", "is the docker daemon running", "docker daemon")
        ):
            self.skipTest(proc.stderr[-400:] or proc.stdout[-400:])
        self.assertEqual(proc.returncode, 0, proc.stderr or proc.stdout)


class RecursionPolicyTest(unittest.TestCase):
    def test_allow_recursion_any_is_open(self):
        conf = "options {\n    recursion yes;\n    allow-recursion { any; };\n};\n"
        self.assertEqual(dodns.classify_bind_recursion(conf), "open")
        wide = "options {\n    recursion yes;\n    allow-recursion { 0.0.0.0/0; ::/0; };\n};\n"
        self.assertEqual(dodns.classify_bind_recursion(wide), "open")

    def test_no_recursion_statement_with_allow_recursion_any_is_open(self):
        conf = "options { allow-recursion { any; }; };\n"
        self.assertEqual(dodns.classify_bind_recursion(conf), "open")

    def test_allow_query_any_without_allow_recursion_is_open(self):
        conf = "options { allow-query { any; }; };\n"
        self.assertEqual(dodns.classify_bind_recursion(conf), "open")

    def test_query_cache_restricts_before_allow_query(self):
        conf = (
            "options {\n"
            "    allow-query-cache { localhost; };\n"
            "    allow-query { any; };\n"
            "};\n"
        )
        self.assertEqual(dodns.classify_bind_recursion(conf), "restricted")

    def test_nothing_written_is_restricted(self):
        self.assertEqual(dodns.classify_bind_recursion(""), "restricted")
        self.assertEqual(dodns.classify_bind_recursion("options { };\n"), "restricted")

    def test_acl_expanding_to_any_is_open(self):
        conf = (
            'acl "wide" { any; };\n'
            "options { allow-recursion { wide; }; };\n"
        )
        self.assertEqual(dodns.classify_bind_recursion(conf), "open")

    def test_acl_defined_in_include_is_expanded(self):
        with tempfile.TemporaryDirectory() as tmp:
            acl = Path(tmp) / "nets.acl"
            acl.write_text('acl "wide" { 0.0.0.0/0; };\n', encoding="utf-8")
            conf = f'include "{acl}";\noptions {{ allow-recursion {{ wide; }}; }};\n'
            self.assertEqual(dodns.classify_bind_recursion(conf, base_dir=tmp), "open")

    def test_undefined_acl_is_unknown(self):
        conf = "options { allow-recursion { missing_acl; }; };\n"
        self.assertEqual(dodns.classify_bind_recursion(conf), "unknown")

    def test_negated_host_before_any_is_open(self):
        conf = "options { allow-recursion { !10.1.1.1; any; }; };\n"
        self.assertEqual(dodns.classify_bind_recursion(conf), "open")

    def test_match_clients_specific_is_restricted_even_with_allow_recursion_any(self):
        conf = (
            'view "inside" {\n'
            "    match-clients { 10.0.0.0/8; };\n"
            "    allow-recursion { any; };\n"
            "};\n"
        )
        self.assertEqual(dodns.classify_bind_recursion(conf), "restricted")

    def test_one_open_view_makes_the_server_open(self):
        conf = (
            'view "closed" { recursion no; };\n'
            'view "open" { allow-recursion { any; }; };\n'
        )
        detail = dodns.classify_bind_recursion_detail(conf)
        self.assertEqual(detail["policy"], "open")
        self.assertIn("open", detail["evidence"])

    def test_recursion_no_is_disabled(self):
        self.assertEqual(dodns.classify_bind_recursion("options { recursion no; };\n"), "disabled")

    def test_defined_internal_clients_is_restricted(self):
        conf = (
            'acl "internal_clients" { 10.0.0.0/8; };\n'
            'view "default" {\n'
            "    recursion yes;\n"
            "    allow-recursion { internal_clients; };\n"
            "};\n"
        )
        self.assertEqual(dodns.classify_bind_recursion(conf), "restricted")

    def test_missing_named_conf_is_unknown(self):
        self.assertEqual(dodns.classify_bind_recursion(None), "unknown")


def _run_inspect(bind_dir: str | None, port: int) -> dict:
    env = os.environ.copy()
    env["DOOPS_DNS_TEST_SERVER"] = f"127.0.0.1:{port}"
    env["DOOPS_INPUT_CHECK_AXFR"] = "false"
    env["DOOPS_INPUT_QUERY_SCOPE"] = "local_only"
    if bind_dir:
        env["DOOPS_DNS_BIND_DIR"] = bind_dir
    else:
        env.pop("DOOPS_DNS_BIND_DIR", None)
    script = Path(__file__).resolve().parent / "inspect.sh"
    proc = subprocess.run(["sh", str(script)], capture_output=True, text=True, env=env, timeout=20)
    text = proc.stdout
    start = text.find("```json")
    end = text.find("```", start + 7)
    payload = text[start + len("```json") : end].strip()
    return json.loads(payload)


class InspectRecursionScriptTest(unittest.TestCase):
    def test_three_inputs_via_inspect_sh(self):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
        stop = threading.Event()

        def serve():
            while not stop.is_set():
                sock.settimeout(0.2)
                try:
                    data, addr = sock.recvfrom(4096)
                except socket.timeout:
                    continue
                if len(data) < 12:
                    continue
                txid = data[:2]
                flags = struct.pack("!H", 0x8180)
                header = txid + flags + data[4:6] + b"\x00\x00\x00\x00\x00\x00"
                sock.sendto(header + data[12:], addr)

        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                open_dir = Path(tmp) / "open"
                restricted_dir = Path(tmp) / "restricted"
                open_dir.mkdir()
                restricted_dir.mkdir()
                (open_dir / "named.conf").write_text(
                    "options { recursion yes; allow-recursion { any; }; };\n", encoding="utf-8"
                )
                (restricted_dir / "named.conf").write_text(
                    'acl "internal_clients" { 10.0.0.0/8; };\n'
                    'view "default" { recursion yes; allow-recursion { internal_clients; }; };\n',
                    encoding="utf-8",
                )
                query_dir = Path(tmp) / "queryany"
                query_dir.mkdir()
                (query_dir / "named.conf").write_text(
                    "options { allow-query { any; }; };\n",
                    encoding="utf-8",
                )
                empty_dir = Path(tmp) / "empty"
                empty_dir.mkdir()
                opened = _run_inspect(str(open_dir), port)
                restricted = _run_inspect(str(restricted_dir), port)
                query_any = _run_inspect(str(query_dir), port)
                unknown = _run_inspect(str(empty_dir), port)
            open_ids = [item["id"] for item in opened["findings"]]
            restricted_ids = [item["id"] for item in restricted["findings"]]
            query_ids = [item["id"] for item in query_any["findings"]]
            unknown_ids = [item["id"] for item in unknown["findings"]]
            self.assertIn("DNS-SEC-001", open_ids)
            self.assertIn("DNS-SEC-001", query_ids)
            self.assertNotIn("DNS-SEC-001", restricted_ids)
            self.assertNotIn("DNS-SEC-001", unknown_ids)
            restricted_check = next(c for c in restricted["checks"] if c["id"] == "dns.security.open_recursion")
            unknown_check = next(c for c in unknown["checks"] if c["id"] == "dns.security.open_recursion")
            self.assertEqual(restricted_check["value"], "受限内网递归")
            self.assertIn("view default", restricted_check["detail"])
            self.assertEqual(unknown_check["value"], "证据不足")
        finally:
            stop.set()
            sock.close()


if __name__ == "__main__":
    unittest.main()
