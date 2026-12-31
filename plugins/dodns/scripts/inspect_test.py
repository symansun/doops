#!/usr/bin/env python3
"""Offline behavioral tests for DoDNS inspect.sh (DOOPS_PLUGIN_DNS_ZONES_JSON server/view,
CSV fallback, and missing-python3 degradation)."""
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


class _MockUDPServer:
    def __init__(self, a_records: dict[str, str]):
        self.a_records = {k.lower().rstrip("."): v for k, v in a_records.items()}
        self.queries: list[str] = []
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
            question = data[12 : off + 4]
            self.queries.append(qname)
            ip = self.a_records.get(qname)
            if ip:
                flags = 0x8180  # QR=1, RD=1, RA=1, NOERROR
                header = struct.pack("!HHHHHH", txid, flags, 1, 1, 0, 0)
                rdata = bytes(int(p) for p in ip.split("."))
                answer = _encode_dns_name(qname) + struct.pack("!HHIH", 1, 1, 60, 4) + rdata
                self.sock.sendto(header + question + answer, addr)
            else:
                flags = 0x8183  # NXDOMAIN
                header = struct.pack("!HHHHHH", txid, flags, 1, 0, 0, 0)
                self.sock.sendto(header + question, addr)


def _parse_fenced_json(stdout: str) -> dict:
    m = re.search(r"```json\s*(\{.*\})\s*```", stdout, re.S)
    assert m is not None, f"missing fenced json in stdout:\n{stdout}"
    return json.loads(m.group(1))


class DoDNSInspectTest(unittest.TestCase):
    def test_consumes_dns_zones_json_server_and_view_fields(self):
        internal_srv = _MockUDPServer({"corp.example.org": "10.10.0.5"})
        public_srv = _MockUDPServer({"corp.example.org": "198.51.100.5"})
        internal_srv.start()
        public_srv.start()
        try:
            env = os.environ.copy()
            env["DOOPS_INPUT_QUERY_SCOPE"] = "catalog_only"
            env["DOOPS_INPUT_CHECK_OPEN_RECURSION"] = "false"
            env["DOOPS_INPUT_CHECK_AXFR"] = "false"
            env["DOOPS_DNS_BIND_DIR"] = "/nonexistent/bind"
            env["DOOPS_PLUGIN_DNS_ZONES"] = "corp.example.org"
            env["DOOPS_PLUGIN_DNS_ZONES_JSON"] = json.dumps([
                {"zone": "corp.example.org", "server": f"127.0.0.1:{internal_srv.port}", "view": "internal"},
                {"zone": "corp.example.org", "server": f"127.0.0.1:{public_srv.port}", "view": "public"},
            ])
            proc = subprocess.run(["sh", str(INSPECT_SH)], env=env, capture_output=True, text=True, timeout=15, check=True)
            art = _parse_fenced_json(proc.stdout)
            self.assertEqual(art["status"], "pass")
            self.assertEqual(internal_srv.queries, ["corp.example.org"])
            self.assertEqual(public_srv.queries, ["corp.example.org"])
            by_view = {r["view"]: r for r in art["resources"]}
            self.assertEqual(by_view["internal"]["answer"], "10.10.0.5")
            self.assertEqual(by_view["internal"]["server"], f"127.0.0.1:{internal_srv.port}")
            self.assertEqual(by_view["public"]["answer"], "198.51.100.5")
            self.assertEqual(by_view["public"]["server"], f"127.0.0.1:{public_srv.port}")
        finally:
            internal_srv.stop()
            public_srv.stop()

    def test_csv_fallback_still_works(self):
        srv = _MockUDPServer({"fallback.example.org": "203.0.113.8"})
        srv.start()
        try:
            env = os.environ.copy()
            env.pop("DOOPS_PLUGIN_DNS_ZONES_JSON", None)
            env["DOOPS_INPUT_QUERY_SCOPE"] = "catalog_only"
            env["DOOPS_INPUT_CHECK_OPEN_RECURSION"] = "false"
            env["DOOPS_INPUT_CHECK_AXFR"] = "false"
            env["DOOPS_DNS_BIND_DIR"] = "/nonexistent/bind"
            env["DOOPS_DNS_TEST_SERVER"] = f"127.0.0.1:{srv.port}"
            env["DOOPS_PLUGIN_DNS_ZONES"] = "fallback.example.org"
            proc = subprocess.run(["sh", str(INSPECT_SH)], env=env, capture_output=True, text=True, timeout=15, check=True)
            art = _parse_fenced_json(proc.stdout)
            self.assertEqual(art["status"], "pass")
            self.assertEqual(art["resources"][0]["answer"], "203.0.113.8")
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
