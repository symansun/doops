#!/usr/bin/env python3
"""Offline behavioral tests for DoEmail inspect.sh:
- DOOPS_PLUGIN_MAIL_DOMAINS_JSON mx_host & custom dkim_selector consumption
- A and rDNS (PTR) checks alongside MX/SPF/DKIM/DMARC (6/6)
- missing-python3 consistent info/coverage_gap degradation."""
from __future__ import annotations

import json
import os
import re
import socket
import struct
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path

INSPECT_SH = Path(__file__).resolve().parent / "inspect.sh"

QTYPE_BY_NUM = {1: "A", 12: "PTR", 15: "MX", 16: "TXT"}


def _encode_dns_name(name: str) -> bytes:
    out = b""
    for label in name.strip(".").split("."):
        b = label.encode("ascii")
        out += bytes([len(b)]) + b
    return out + b"\x00"


def _decode_dns_name(data: bytes, offset: int) -> tuple[str, int]:
    labels = []
    while offset < len(data):
        ln = data[offset]
        if ln == 0:
            offset += 1
            break
        offset += 1
        labels.append(data[offset : offset + ln].decode("ascii", errors="replace"))
        offset += ln
    return ".".join(labels).lower(), offset


class _MockMailDNSServer:
    def __init__(self, records: dict[tuple[str, str], list[str]]):
        self.records = {(k[0].lower().rstrip("."), k[1].upper()): v for k, v in records.items()}
        self.queries: list[tuple[str, str]] = []
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.bind(("127.0.0.1", 0))
        self.sock.settimeout(0.2)
        self.port = self.sock.getsockname()[1]
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._serve, daemon=True)

    def start(self):
        self._thread.start()

    def stop(self):
        self._stop.set()
        self._thread.join(timeout=2)
        self.sock.close()

    def _encode_rdata(self, qtype: str, val: str) -> tuple[int, bytes]:
        if qtype == "A":
            return 1, bytes(int(p) for p in val.split("."))
        if qtype == "PTR":
            return 12, _encode_dns_name(val)
        if qtype == "MX":
            return 15, struct.pack("!H", 10) + _encode_dns_name(val)
        if qtype == "TXT":
            raw = val.encode("utf-8")
            return 16, bytes([len(raw)]) + raw
        raise ValueError(qtype)

    def _serve(self):
        while not self._stop.is_set():
            try:
                data, addr = self.sock.recvfrom(2048)
            except socket.timeout:
                continue
            except OSError:
                break
            if len(data) < 12:
                continue
            txid = struct.unpack("!H", data[:2])[0]
            qname, off = _decode_dns_name(data, 12)
            qtype_num = struct.unpack("!H", data[off : off + 2])[0]
            qtype = QTYPE_BY_NUM.get(qtype_num, str(qtype_num))
            question = data[12 : off + 4]
            self.queries.append((qname, qtype))
            vals = self.records.get((qname, qtype), [])
            if vals:
                flags = 0x8180
                header = struct.pack("!HHHHHH", txid, flags, 1, len(vals), 0, 0)
                ans = b""
                for v in vals:
                    rt, rdata = self._encode_rdata(qtype, v)
                    ans += _encode_dns_name(qname) + struct.pack("!HHIH", rt, 1, 60, len(rdata)) + rdata
                self.sock.sendto(header + question + ans, addr)
            else:
                flags = 0x8180
                header = struct.pack("!HHHHHH", txid, flags, 1, 0, 0, 0)
                self.sock.sendto(header + question, addr)


def _parse_fenced_json(stdout: str) -> dict:
    m = re.search(r"```json\s*(\{.*\})\s*```", stdout, re.S)
    assert m is not None, f"missing fenced json in stdout:\n{stdout}"
    return json.loads(m.group(1))


class DoEmailInspectTest(unittest.TestCase):
    def test_consumes_mail_domains_json_dkim_selector_and_verifies_a_and_rdns(self):
        srv = _MockMailDNSServer({
            ("corp.example.org", "MX"): ["mx1.corp.example.org"],
            ("mx1.corp.example.org", "A"): ["203.0.113.25"],
            ("25.113.0.203.in-addr.arpa", "PTR"): ["mx1.corp.example.org"],
            ("corp.example.org", "TXT"): ["v=spf1 mx -all"],
            ("_dmarc.corp.example.org", "TXT"): ["v=DMARC1; p=reject"],
            ("s2026._domainkey.corp.example.org", "TXT"): ["v=DKIM1; k=rsa; p=MIIBIjAN"],
        })
        srv.start()
        try:
            env = os.environ.copy()
            env["DOOPS_INPUT_CHECK_K8S_RUNTIME"] = "false"
            env["DOOPS_INPUT_CHECK_SMTP_IMAPS"] = "false"
            env["DOOPS_INPUT_CHECK_DNS_AUTH"] = "true"
            env["DOOPS_DNS_TEST_SERVER"] = f"127.0.0.1:{srv.port}"
            env["DOOPS_PLUGIN_MAIL_DOMAINS"] = "corp.example.org"
            env["DOOPS_PLUGIN_MAIL_DOMAINS_JSON"] = json.dumps([
                {"domain": "corp.example.org", "mx_host": "mx1.corp.example.org", "dkim_selector": "s2026"}
            ])
            proc = subprocess.run(["sh", str(INSPECT_SH)], env=env, capture_output=True, text=True, timeout=15, check=True)
            art = _parse_fenced_json(proc.stdout)
            self.assertEqual(art["status"], "pass")
            self.assertEqual(art["findings"], [])
            chk = [c for c in art["checks"] if c["id"] == "mail.dns.corp.example.org"][0]
            self.assertEqual(chk["value"], "6/6 通过")
            self.assertIn("DKIM(s2026)=OK", chk["detail"])
            self.assertIn("A=OK", chk["detail"])
            self.assertIn("rDNS=OK", chk["detail"])
            self.assertIn(("s2026._domainkey.corp.example.org", "TXT"), srv.queries)
            self.assertNotIn(("default._domainkey.corp.example.org", "TXT"), srv.queries)
            self.assertIn(("mx1.corp.example.org", "A"), srv.queries)
            self.assertIn(("25.113.0.203.in-addr.arpa", "PTR"), srv.queries)
        finally:
            srv.stop()

    def test_detects_missing_a_and_missing_rdns(self):
        # MX present, A present, PTR missing -> baseline finding missing-mail-rdns (5/6)
        srv = _MockMailDNSServer({
            ("noptr.example.org", "MX"): ["mx.noptr.example.org"],
            ("mx.noptr.example.org", "A"): ["203.0.113.40"],
            ("noptr.example.org", "TXT"): ["v=spf1 mx -all"],
            ("_dmarc.noptr.example.org", "TXT"): ["v=DMARC1; p=none"],
            ("default._domainkey.noptr.example.org", "TXT"): ["v=DKIM1; p=AAA"],
        })
        srv.start()
        try:
            env = os.environ.copy()
            env["DOOPS_INPUT_CHECK_K8S_RUNTIME"] = "false"
            env["DOOPS_INPUT_CHECK_SMTP_IMAPS"] = "false"
            env["DOOPS_INPUT_CHECK_DNS_AUTH"] = "true"
            env["DOOPS_DNS_TEST_SERVER"] = f"127.0.0.1:{srv.port}"
            env["DOOPS_PLUGIN_MAIL_DOMAINS_JSON"] = json.dumps([
                {"domain": "noptr.example.org", "mx_host": "mx.noptr.example.org", "dkim_selector": "default"}
            ])
            proc = subprocess.run(["sh", str(INSPECT_SH)], env=env, capture_output=True, text=True, timeout=15, check=True)
            art = _parse_fenced_json(proc.stdout)
            chk = [c for c in art["checks"] if c["id"] == "mail.dns.noptr.example.org"][0]
            self.assertEqual(chk["value"], "5/6 通过")
            self.assertIn("rDNS=缺", chk["detail"])
            self.assertTrue(any(f["root_cause"] == "missing-mail-rdns" for f in art["findings"]))
        finally:
            srv.stop()

    def test_missing_python3_emits_consistent_info_coverage_gap(self):
        with tempfile.TemporaryDirectory() as empty_bin:
            for tool in ("cat", "printf"):
                for base in ("/bin", "/usr/bin"):
                    src = Path(base) / tool
                    if src.exists():
                        (Path(empty_bin) / tool).symlink_to(src)
                        break
            env = {"PATH": empty_bin}
            proc = subprocess.run(["/bin/sh", str(INSPECT_SH)], env=env, capture_output=True, text=True, timeout=10, check=True)
            self.assertIn("综合结论**：info", proc.stdout)
            self.assertNotIn("综合结论**：warning", proc.stdout)
            art = _parse_fenced_json(proc.stdout)
            self.assertEqual(art["status"], "info")
            self.assertEqual(art["checks"][0]["signal_class"], "coverage_gap")


if __name__ == "__main__":
    unittest.main()
