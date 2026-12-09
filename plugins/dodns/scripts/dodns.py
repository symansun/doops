#!/usr/bin/env python3
"""DoDNS pure-Python stdlib DNS wire prober and safe BIND zone helper."""
from __future__ import annotations

import argparse
import datetime as _dt
import ipaddress
import json
import os
import random
import re
import shutil
import socket
import struct
import sys
import time
from dataclasses import dataclass

SUPPORTED_RECORD_TYPES = {"A", "AAAA", "CNAME", "MX", "TXT", "NS", "SOA"}
RPZ_ACTIONS = {"nxdomain", "nodata", "drop", "sinkhole", "passthru"}
IP_BLOCK_SCOPES = {"answer_ip", "client_ip", "acl_deny"}
ALLOWED_BIND_ROOTS = ("/etc/bind", "/var/named", "/etc/named", "/var/cache/bind")
_DOMAIN_LABEL_RE = re.compile(r"^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$")
_ACL_NAME_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_-]{0,63}$")
QTYPE = {"A": 1, "NS": 2, "CNAME": 5, "SOA": 6, "PTR": 12, "MX": 15, "TXT": 16, "AAAA": 28}
TYPE_NAME = {v: k for k, v in QTYPE.items()}


@dataclass(frozen=True)
class Record:
    name: str
    type: str
    value: str
    ttl: int | None = None

    def bind_line(self) -> str:
        rtype = self.type.upper()
        if rtype not in SUPPORTED_RECORD_TYPES:
            raise ValueError(f"unsupported record type: {rtype}")
        if not self.name or re.search(r"[\s;()]", self.name):
            raise ValueError(f"invalid record name: {self.name!r}")
        if not self.value or "\n" in self.value or "\r" in self.value:
            raise ValueError("invalid record value")
        ttl = f"{self.ttl} " if self.ttl else ""
        return f"{self.name} {ttl}IN {rtype} {self.value}".strip()


def encode_name(name: str) -> bytes:
    out = b""
    for part in name.strip().rstrip(".").split("."):
        if not part:
            continue
        raw = part.encode("ascii")
        if len(raw) > 63:
            raise ValueError(f"DNS label too long: {part}")
        out += bytes([len(raw)]) + raw
    return out + b"\0"


def read_name(data: bytes, offset: int, depth: int = 0) -> tuple[str, int]:
    if depth > 12:
        return "", offset
    labels: list[str] = []
    jumped = False
    orig_next = offset
    while offset < len(data):
        length = data[offset]
        if length == 0:
            offset += 1
            break
        if (length & 0xC0) == 0xC0:
            if offset + 1 >= len(data):
                break
            ptr = ((length & 0x3F) << 8) | data[offset + 1]
            if not jumped:
                orig_next = offset + 2
                jumped = True
            sub, _ = read_name(data, ptr, depth + 1)
            if sub:
                labels.append(sub)
            break
        offset += 1
        labels.append(data[offset : offset + length].decode("ascii", errors="replace"))
        offset += length
    return ".".join(labels), (orig_next if jumped else offset)


def decode_rdata(data: bytes, rtype: int, offset: int, rdlen: int) -> str:
    rdata = data[offset : offset + rdlen]
    if rtype == 1 and rdlen == 4:
        return ".".join(str(b) for b in rdata)
    if rtype == 28 and rdlen == 16:
        return socket.inet_ntop(socket.AF_INET6, rdata)
    if rtype in (2, 5, 12):
        val, _ = read_name(data, offset)
        return val
    if rtype == 15 and rdlen >= 3:
        pref = struct.unpack("!H", rdata[:2])[0]
        exch, _ = read_name(data, offset + 2)
        return f"{pref} {exch}"
    if rtype == 16:
        pos, chunks = 0, []
        while pos < len(rdata):
            ln = rdata[pos]
            pos += 1
            chunks.append(rdata[pos : pos + ln].decode("utf-8", errors="replace"))
            pos += ln
        return "".join(chunks)
    if rtype == 6:
        mname, nxt = read_name(data, offset)
        rname, nxt = read_name(data, nxt)
        if nxt + 20 <= len(data):
            serial = struct.unpack("!I", data[nxt : nxt + 4])[0]
            return f"{mname} {rname} serial={serial}"
        return f"{mname} {rname}"
    return rdata.hex()


def build_query(name: str, qtype: str = "A", rd: bool = True) -> bytes:
    qtype = qtype.upper()
    if qtype not in QTYPE:
        raise ValueError(f"unsupported query type: {qtype}")
    txid = random.randrange(65536)
    flags = 0x0100 if rd else 0x0000
    pkt = struct.pack("!HHHHHH", txid, flags, 1, 0, 0, 0)
    pkt += encode_name(name)
    pkt += struct.pack("!HH", QTYPE[qtype], 1)
    return pkt


def parse_response(data: bytes) -> dict:
    if len(data) < 12:
        raise ValueError("short DNS response")
    txid, flags, qdcount, ancount, nscount, arcount = struct.unpack("!HHHHHH", data[:12])
    offset = 12
    for _ in range(qdcount):
        _, offset = read_name(data, offset)
        offset += 4
    answers = []
    for _ in range(ancount):
        _, offset = read_name(data, offset)
        rtype, rclass, ttl, rdlen = struct.unpack("!HHIH", data[offset : offset + 10])
        offset += 10
        val = decode_rdata(data, rtype, offset, rdlen)
        offset += rdlen
        answers.append({"type": TYPE_NAME.get(rtype, str(rtype)), "class": rclass, "ttl": ttl, "value": val})
    return {
        "id": txid,
        "rcode": flags & 0xF,
        "aa": bool(flags & 0x0400),
        "ra": bool(flags & 0x0080),
        "answer_count": ancount,
        "authority_count": nscount,
        "additional_count": arcount,
        "answers": answers,
    }


def raw_udp_query(server: str, name: str, qtype: str = "A", port: int = 53, rd: bool = True, timeout: float = 3.0) -> dict:
    t0 = time.time()
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.settimeout(timeout)
    try:
        sock.sendto(build_query(name, qtype, rd=rd), (server, port))
        data, addr = sock.recvfrom(4096)
        parsed = parse_response(data)
        parsed["server"] = f"{addr[0]}:{addr[1]}"
        parsed["latency_ms"] = round((time.time() - t0) * 1000.0, 1)
        return parsed
    finally:
        sock.close()


def next_serial(current: str | None = None, today: _dt.date | None = None) -> str:
    today = today or _dt.date.today()
    prefix = today.strftime("%Y%m%d")
    if current and current.startswith(prefix) and current.isdigit():
        return str(int(current) + 1)
    return f"{prefix}01"


def find_soa_serial(zone_text: str) -> str | None:
    match = re.search(r"\(\s*\n?\s*(\d{10})\s*;?\s*serial", zone_text, flags=re.IGNORECASE)
    if match:
        return match.group(1)
    match = re.search(r"SOA[^\n(]*\(\s*(\d{10})", zone_text, flags=re.IGNORECASE)
    return match.group(1) if match else None


def bump_soa_serial(zone_text: str, today: _dt.date | None = None) -> tuple[str, str]:
    current = find_soa_serial(zone_text)
    if not current:
        raise ValueError("SOA serial not found")
    new_serial = next_serial(current, today)
    return zone_text.replace(current, new_serial, 1), new_serial


def append_record(zone_text: str, record: Record, today: _dt.date | None = None) -> tuple[str, str]:
    updated, serial = bump_soa_serial(zone_text, today)
    if not updated.endswith("\n"):
        updated += "\n"
    return updated + record.bind_line() + "\n", serial


def replace_record(zone_text: str, record: Record, today: _dt.date | None = None) -> tuple[str, str, int]:
    rtype = record.type.upper()
    pattern = re.compile(rf"^({re.escape(record.name)}\s+(?:\d+\s+)?IN\s+{rtype}\s+).*$", re.MULTILINE)
    updated, count = pattern.subn(record.bind_line(), zone_text)
    if count == 0:
        raise ValueError(f"record not found: {record.name} {rtype}")
    updated, serial = bump_soa_serial(updated, today)
    return updated, serial, count


def delete_record(zone_text: str, name: str, rtype: str, today: _dt.date | None = None) -> tuple[str, str, int]:
    pattern = re.compile(rf"^{re.escape(name)}\s+(?:\d+\s+)?IN\s+{re.escape(rtype.upper())}\s+.*\n?", re.MULTILINE)
    updated, count = pattern.subn("", zone_text)
    if count == 0:
        raise ValueError(f"record not found: {name} {rtype}")
    updated, serial = bump_soa_serial(updated, today)
    return updated, serial, count


def render_minimal_zone(zone: str, ns_host: str, ns_ip: str, records: list[Record] | None = None) -> str:
    serial = next_serial()
    ns_label = ns_host.rstrip(".")
    suffix = "." + zone.rstrip(".")
    if ns_label.endswith(suffix):
        ns_label = ns_label[: -len(suffix)]
    lines = [
        "$TTL 600",
        f"@   IN SOA {ns_host.rstrip('.')}. dns-admin.{zone.rstrip('.')}. (",
        f"        {serial} ; serial",
        "        3600       ; refresh",
        "        900        ; retry",
        "        1209600    ; expire",
        "        600        ; minimum",
        ")",
        f"    IN NS {ns_host.rstrip('.')}.",
        f"{ns_label} IN A {ns_ip}",
    ]
    for record in records or []:
        lines.append(record.bind_line())
    return "\n".join(lines) + "\n"


def _write_with_backup(path: str, content: str) -> str:
    stamp = _dt.datetime.now(_dt.timezone.utc).strftime("%Y%m%d-%H%M%S")
    backup = f"{path}.bak.{stamp}"
    shutil.copy2(path, backup)
    with open(path, "w", encoding="utf-8") as f:
        f.write(content)
    return backup


def normalize_block_domain(domain: str) -> str:
    raw = (domain or "").strip().lower()
    if raw.startswith("*."):
        raise ValueError("wildcards are controlled by include_subdomains; pass the base domain without '*.'")
    cleaned = raw.strip(".")
    if not cleaned or len(cleaned) > 253 or not _DOMAIN_LABEL_RE.match(cleaned):
        raise ValueError(f"invalid domain for RPZ block (require at least two valid labels): {domain!r}")
    if cleaned.split(".")[-1].isdigit():
        raise ValueError(f"IP addresses must use block-ip instead of block-domain: {domain!r}")
    return cleaned


def normalize_ip_cidr(raw: str) -> ipaddress.IPv4Network | ipaddress.IPv6Network:
    text = (raw or "").strip()
    if not text:
        raise ValueError("IP or CIDR is required")
    net = ipaddress.ip_network(text, strict=False)
    if net.prefixlen == 0:
        raise ValueError("refusing prefixlen 0 (0.0.0.0/0 or ::/0)")
    return net


def rpz_ip_trigger(raw: str, trigger_zone: str = "rpz-ip") -> tuple[str, str]:
    if trigger_zone not in ("rpz-ip", "rpz-client-ip"):
        raise ValueError(f"unsupported RPZ IP trigger zone: {trigger_zone!r}")
    net = normalize_ip_cidr(raw)
    canonical = net.with_prefixlen
    if isinstance(net, ipaddress.IPv4Network):
        octets = str(net.network_address).split(".")
        owner = f"{net.prefixlen}.{octets[3]}.{octets[2]}.{octets[1]}.{octets[0]}.{trigger_zone}"
        return owner, canonical

    groups = net.network_address.exploded.split(":")
    stripped = [f"{int(g, 16):x}" for g in groups]
    rev = list(reversed(stripped))
    best_start, best_len = -1, 0
    cur_start, cur_len = -1, 0
    for idx, grp in enumerate(rev):
        if grp == "0":
            if cur_start < 0:
                cur_start, cur_len = idx, 1
            else:
                cur_len += 1
            if cur_len > best_len:
                best_start, best_len = cur_start, cur_len
        else:
            cur_start, cur_len = -1, 0
    if best_len >= 2:
        rev = rev[:best_start] + ["zz"] + rev[best_start + best_len :]
    owner = f"{net.prefixlen}.{'.'.join(rev)}.{trigger_zone}"
    return owner, canonical


def validate_client_ip_safety(
    net: ipaddress.IPv4Network | ipaddress.IPv6Network,
    protected_ips: list[str] | None = None,
    force_protected: bool = False,
) -> None:
    loopback_v4 = ipaddress.ip_network("127.0.0.0/8")
    loopback_v6 = ipaddress.ip_network("::1/128")
    if net.is_loopback or (net.version == 4 and net.overlaps(loopback_v4)) or (net.version == 6 and net.overlaps(loopback_v6)):
        raise ValueError(f"refusing to block loopback address {net.with_prefixlen}")

    protected_items: list[str] = list(protected_ips or [])
    env_protected = os.environ.get("DODNS_PROTECTED_IPS", "").strip()
    if env_protected:
        protected_items.extend(part.strip() for part in env_protected.split(",") if part.strip())

    if not force_protected:
        for item in protected_items:
            pnet = ipaddress.ip_network(item.strip(), strict=False)
            if net.version == pnet.version and net.overlaps(pnet):
                raise ValueError(
                    f"target {net.with_prefixlen} overlaps protected infrastructure/DNS IP {pnet.with_prefixlen}; "
                    "pass force_protected=True only after verifying DNS exemption"
                )
        if net.version == 4 and net.prefixlen <= 16:
            for supernet in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"):
                if net.overlaps(ipaddress.ip_network(supernet)):
                    raise ValueError(
                        f"refusing broad private network client block {net.with_prefixlen} (overlaps {supernet}); "
                        "narrow the CIDR or pass force_protected=True"
                    )
        if net.version == 6 and net.prefixlen <= 48:
            if net.overlaps(ipaddress.ip_network("fc00::/7")):
                raise ValueError(
                    f"refusing broad private IPv6 client block {net.with_prefixlen}; narrow the CIDR or pass force_protected=True"
                )


def _sanitize_meta(val: str) -> str:
    cleaned = re.sub(r"[\r\n;]+", " ", str(val or ""))
    cleaned = re.sub(r"\s+", " ", cleaned).strip()
    return cleaned[:120]


def _format_block_comment(
    prefix: str,
    kind: str,
    target: str,
    *,
    action: str = "",
    reason: str = "",
    expires: str = "",
) -> str:
    parts = [f"{prefix} dodns-block", f"kind={kind}", f"target={target}"]
    if action:
        parts.append(f"action={action}")
    exp_clean = re.sub(r"\s+", "", _sanitize_meta(expires))
    if exp_clean:
        parts.append(f"expires={exp_clean}")
    reason_clean = _sanitize_meta(reason)
    if reason_clean:
        parts.append(f"reason={reason_clean}")
    return " ".join(parts)


def _parse_block_comment(comment: str) -> dict | None:
    idx = comment.find("dodns-block ")
    if idx < 0:
        return None
    rest = comment[idx + len("dodns-block ") :].strip()
    reason = ""
    if " reason=" in rest:
        rest, reason = rest.split(" reason=", 1)
    elif rest.startswith("reason="):
        reason = rest[len("reason=") :]
        rest = ""
    meta: dict[str, str] = {}
    for tok in rest.split():
        if "=" in tok:
            k, v = tok.split("=", 1)
            meta[k] = v
    if reason:
        meta["reason"] = reason.strip()
    return meta


def _is_expired_timestamp(expires: str, now: _dt.datetime | None = None) -> bool:
    raw = (expires or "").strip()
    if not raw:
        return False
    now_dt = now or _dt.datetime.now(_dt.timezone.utc)
    if now_dt.tzinfo is None:
        now_dt = now_dt.replace(tzinfo=_dt.timezone.utc)
    candidate = raw[:-1] + "+00:00" if raw.endswith("Z") else raw
    try:
        dt = _dt.datetime.fromisoformat(candidate)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=_dt.timezone.utc)
        return dt <= now_dt
    except ValueError:
        return False


def rpz_action_rdata(action: str, sinkhole_ip: str | None = None) -> str:
    act = (action or "").strip().lower()
    if act not in RPZ_ACTIONS:
        raise ValueError(f"unsupported RPZ action: {action!r}")
    if act == "nxdomain":
        return "IN CNAME ."
    if act == "nodata":
        return "IN CNAME *."
    if act == "drop":
        return "IN CNAME rpz-drop."
    if act == "passthru":
        return "IN CNAME rpz-passthru."
    if not sinkhole_ip or not str(sinkhole_ip).strip():
        raise ValueError("sinkhole_ip is required when action is 'sinkhole'")
    addr = ipaddress.ip_address(str(sinkhole_ip).strip())
    return f"IN A {addr}" if addr.version == 4 else f"IN AAAA {addr}"


def render_rpz_zone(rpz_zone: str = "rpz.local", ttl: int = 300, today: _dt.date | None = None) -> str:
    zone = normalize_block_domain(rpz_zone)
    if ttl < 1 or ttl > 604800:
        raise ValueError("ttl must be between 1 and 604800")
    serial = next_serial(today=today)
    lines = [
        f"$TTL {ttl}",
        f"@   IN SOA localhost. dns-admin.{zone}. (",
        f"        {serial} ; serial",
        "        3600       ; refresh",
        "        900        ; retry",
        "        1209600    ; expire",
        "        300        ; minimum",
        ")",
        "    IN NS localhost.",
    ]
    return "\n".join(lines) + "\n"


def render_rpz_named_conf_snippet(
    rpz_zone: str = "rpz.local",
    rpz_file: str = "/etc/bind/zones/db.rpz.local",
    acl_file: str | None = None,
    acl_name: str = "dodns_blocked_clients",
) -> dict:
    zone = normalize_block_domain(rpz_zone)
    options_snippet = f'response-policy {{ zone "{zone}"; }} qname-wait-recurse no;'
    zone_snippet = f'zone "{zone}" {{\n    type master;\n    file "{rpz_file}";\n    allow-query {{ none; }};\n}};'
    snippet: dict[str, str] = {
        "options_snippet": options_snippet,
        "zone_snippet": zone_snippet,
        "k8s_note": (
            "If BIND runs from a Kubernetes ConfigMap + DaemonSet, mount both the RPZ zone file "
            "(and ACL file if used) in the ConfigMap/volumeMounts, then roll Pods or run rndc reload one replica at a time."
        ),
    }
    if acl_file:
        snippet["acl_include_snippet"] = f'include "{acl_file}";'
        snippet["allow_query_snippet"] = f'allow-query {{ internal_clients; !{acl_name}; }};'
    return snippet


def _strip_rpz_owners(zone_text: str, owners: set[str]) -> tuple[str, int]:
    targets = {o.lower().rstrip(".") for o in owners}
    out_lines: list[str] = []
    removed = 0
    for line in zone_text.splitlines(keepends=True):
        m = re.match(r"^\s*([^\s;]+)\s+(?:\d+\s+)?IN\s+", line, flags=re.IGNORECASE)
        if m and m.group(1).lower().rstrip(".") in targets:
            removed += 1
            continue
        out_lines.append(line)
    return "".join(out_lines), removed


def upsert_rpz_domain_block(
    zone_text: str,
    domain: str,
    action: str = "nxdomain",
    *,
    include_subdomains: bool = True,
    sinkhole_ip: str | None = None,
    reason: str = "",
    expires: str = "",
    today: _dt.date | None = None,
) -> tuple[str, str, int]:
    clean_domain = normalize_block_domain(domain)
    rdata = rpz_action_rdata(action, sinkhole_ip=sinkhole_ip)
    act = action.strip().lower()
    owners = {clean_domain, f"*.{clean_domain}"}
    cleaned, _ = _strip_rpz_owners(zone_text, owners)
    updated, serial = bump_soa_serial(cleaned, today)
    if updated and not updated.endswith("\n"):
        updated += "\n"
    comment = _format_block_comment(";", "domain", clean_domain, action=act, reason=reason, expires=expires)
    lines = [f"{clean_domain} {rdata} {comment}\n"]
    if include_subdomains:
        lines.append(f"*.{clean_domain} {rdata} {comment}\n")
    return updated + "".join(lines), serial, len(lines)


def remove_rpz_domain_block(
    zone_text: str,
    domain: str,
    *,
    include_subdomains: bool = True,
    today: _dt.date | None = None,
) -> tuple[str, str, int]:
    clean_domain = normalize_block_domain(domain)
    owners = {clean_domain}
    if include_subdomains:
        owners.add(f"*.{clean_domain}")
    cleaned, removed = _strip_rpz_owners(zone_text, owners)
    if removed == 0:
        raise ValueError(f"domain block not found in RPZ zone: {clean_domain}")
    updated, serial = bump_soa_serial(cleaned, today)
    return updated, serial, removed


def upsert_rpz_ip_block(
    zone_text: str,
    ip_or_cidr: str,
    scope: str = "answer_ip",
    action: str = "nxdomain",
    *,
    sinkhole_ip: str | None = None,
    reason: str = "",
    expires: str = "",
    protected_ips: list[str] | None = None,
    force_protected: bool = False,
    today: _dt.date | None = None,
) -> tuple[str, str, str, int]:
    if scope not in ("answer_ip", "client_ip"):
        raise ValueError(f"RPZ IP block scope must be 'answer_ip' or 'client_ip', got {scope!r}")
    net = normalize_ip_cidr(ip_or_cidr)
    act = (action or "").strip().lower()
    if scope == "client_ip" and act != "passthru":
        validate_client_ip_safety(net, protected_ips=protected_ips, force_protected=force_protected)
    trigger_zone = "rpz-ip" if scope == "answer_ip" else "rpz-client-ip"
    owner, canonical = rpz_ip_trigger(net.with_prefixlen, trigger_zone)
    rdata = rpz_action_rdata(act, sinkhole_ip=sinkhole_ip)
    cleaned, _ = _strip_rpz_owners(zone_text, {owner})
    updated, serial = bump_soa_serial(cleaned, today)
    if updated and not updated.endswith("\n"):
        updated += "\n"
    comment = _format_block_comment(";", scope, canonical, action=act, reason=reason, expires=expires)
    return updated + f"{owner} {rdata} {comment}\n", serial, owner, 1


def remove_rpz_ip_block(
    zone_text: str,
    ip_or_cidr: str,
    scope: str = "answer_ip",
    today: _dt.date | None = None,
) -> tuple[str, str, str, int]:
    if scope not in ("answer_ip", "client_ip"):
        raise ValueError(f"RPZ IP block scope must be 'answer_ip' or 'client_ip', got {scope!r}")
    trigger_zone = "rpz-ip" if scope == "answer_ip" else "rpz-client-ip"
    owner, canonical = rpz_ip_trigger(ip_or_cidr, trigger_zone)
    cleaned, removed = _strip_rpz_owners(zone_text, {owner})
    if removed == 0:
        raise ValueError(f"IP block not found in RPZ zone ({scope}): {canonical}")
    updated, serial = bump_soa_serial(cleaned, today)
    return updated, serial, owner, removed


def _validate_acl_name(acl_name: str) -> str:
    name = (acl_name or "").strip()
    if not _ACL_NAME_RE.match(name):
        raise ValueError(f"invalid BIND ACL name: {acl_name!r}")
    return name


def render_acl_blocklist(acl_name: str, entries: list[dict]) -> str:
    name = _validate_acl_name(acl_name)
    if not entries:
        return f'acl "{name}" {{\n    none;\n}};\n'
    lines = [f'acl "{name}" {{']
    for entry in entries:
        target = entry["target"]
        comment = _format_block_comment(
            "//",
            "acl_deny",
            target,
            reason=entry.get("reason", ""),
            expires=entry.get("expires", ""),
        )
        lines.append(f"    {target}; {comment}")
    lines.append("};")
    return "\n".join(lines) + "\n"


def _has_bind_blocks(text: str) -> bool:
    return bool(re.search(r"^\s*(?:acl|options|zone|view|controls|logging)\b", text, flags=re.MULTILINE))


def _match_acl_block(acl_text: str, name: str) -> re.Match[str] | None:
    return re.search(rf'acl\s+"?{re.escape(name)}"?\s*\{{(.*?)\}}\s*;', acl_text, flags=re.DOTALL)


def parse_acl_blocklist(acl_text: str, acl_name: str = "dodns_blocked_clients", source_file: str = "", now: _dt.datetime | None = None) -> list[dict]:
    name = _validate_acl_name(acl_name)
    m = _match_acl_block(acl_text, name)
    if m is None:
        if _has_bind_blocks(acl_text):
            return []
        body = acl_text
    else:
        body = m.group(1)
    entries: list[dict] = []
    for raw_line in body.splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#") or line.startswith("//") or line.startswith(";"):
            continue
        comment = ""
        if "//" in line:
            code_part, comment = line.split("//", 1)
        elif ";" in line:
            idx = line.find(";")
            code_part = line[:idx]
            comment = line[idx + 1 :]
        else:
            code_part = line
        token = code_part.strip().rstrip(";").strip()
        if not token or token == "none":
            continue
        try:
            canonical = normalize_ip_cidr(token).with_prefixlen
        except ValueError:
            continue
        meta = _parse_block_comment(comment) or {}
        expires = meta.get("expires", "")
        entry: dict = {
            "kind": "acl_deny",
            "target": canonical,
            "action": "deny_query",
            "acl_name": name,
            "expired": _is_expired_timestamp(expires, now=now),
        }
        if meta.get("reason"):
            entry["reason"] = meta["reason"]
        if expires:
            entry["expires"] = expires
        if source_file:
            entry["source_file"] = source_file
        entries.append(entry)
    return entries


def _render_or_splice_acl_block(acl_text: str, name: str, entries: list[dict]) -> str:
    rendered = render_acl_blocklist(name, entries)
    if not acl_text.strip():
        return rendered
    m = _match_acl_block(acl_text, name)
    if m is not None:
        return acl_text[: m.start()] + rendered.rstrip("\n") + acl_text[m.end() :]
    if _has_bind_blocks(acl_text):
        raise ValueError(
            f"ACL {name!r} block not found in multi-statement BIND file; "
            f"use a dedicated ACL file or declare acl {name} first"
        )
    return rendered


def upsert_acl_ip_block(
    acl_text: str,
    ip_or_cidr: str,
    *,
    acl_name: str = "dodns_blocked_clients",
    reason: str = "",
    expires: str = "",
    protected_ips: list[str] | None = None,
    force_protected: bool = False,
) -> tuple[str, str, int]:
    name = _validate_acl_name(acl_name)
    net = normalize_ip_cidr(ip_or_cidr)
    validate_client_ip_safety(net, protected_ips=protected_ips, force_protected=force_protected)
    canonical = net.with_prefixlen
    entries = parse_acl_blocklist(acl_text, acl_name=name) if acl_text.strip() else []
    kept = [e for e in entries if e["target"] != canonical]
    kept.append({
        "kind": "acl_deny",
        "target": canonical,
        "reason": _sanitize_meta(reason),
        "expires": re.sub(r"\s+", "", _sanitize_meta(expires)),
    })
    return _render_or_splice_acl_block(acl_text, name, kept), canonical, 1


def remove_acl_ip_block(
    acl_text: str,
    ip_or_cidr: str,
    *,
    acl_name: str = "dodns_blocked_clients",
) -> tuple[str, str, int]:
    name = _validate_acl_name(acl_name)
    canonical = normalize_ip_cidr(ip_or_cidr).with_prefixlen
    entries = parse_acl_blocklist(acl_text, acl_name=name)
    kept = [e for e in entries if e["target"] != canonical]
    removed = len(entries) - len(kept)
    if removed == 0:
        raise ValueError(f"IP block not found in ACL {name!r}: {canonical}")
    return _render_or_splice_acl_block(acl_text, name, kept), canonical, removed


def _decode_rpz_ip_owner(owner: str, trigger_zone: str) -> str:
    suffix = "." + trigger_zone
    body = owner[:-len(suffix)]
    parts = body.split(".")
    if len(parts) < 2 or not parts[0].isdigit():
        return owner
    prefix = int(parts[0])
    addr_parts = parts[1:]
    if len(addr_parts) == 4 and all(p.isdigit() for p in addr_parts):
        try:
            return ipaddress.ip_network(f"{'.'.join(reversed(addr_parts))}/{prefix}", strict=False).with_prefixlen
        except ValueError:
            return owner
    if "zz" in addr_parts or len(addr_parts) == 8:
        try:
            if "zz" in addr_parts:
                zz_idx = addr_parts.index("zz")
                missing = 8 - (len(addr_parts) - 1)
                if missing >= 1:
                    addr_parts = addr_parts[:zz_idx] + ["0"] * missing + addr_parts[zz_idx + 1 :]
            if len(addr_parts) == 8:
                ip_str = ":".join(reversed(addr_parts))
                return ipaddress.ip_network(f"{ip_str}/{prefix}", strict=False).with_prefixlen
        except ValueError:
            return owner
    return owner


def parse_rpz_rules(zone_text: str, source_file: str = "", now: _dt.datetime | None = None) -> list[dict]:
    rules: list[dict] = []
    rr_re = re.compile(r"^\s*([^\s;]+)\s+(?:\d+\s+)?IN\s+(CNAME|A|AAAA)\s+([^\s;]+)(?:\s*(;.*))?$", flags=re.IGNORECASE)
    for raw_line in zone_text.splitlines():
        stripped = raw_line.strip()
        if not stripped or stripped.startswith(";") or stripped.startswith("$"):
            continue
        m = rr_re.match(raw_line)
        if not m:
            continue
        owner = m.group(1).strip().lower().rstrip(".")
        rtype = m.group(2).upper()
        rdata = m.group(3).strip()
        comment = m.group(4) or ""
        if owner in ("@", "localhost") or rtype in ("SOA", "NS"):
            continue

        meta = _parse_block_comment(comment) or {}
        if meta.get("kind") in ("domain", "answer_ip", "client_ip"):
            kind = meta["kind"]
            target = meta.get("target") or owner
        elif owner.endswith(".rpz-client-ip"):
            kind = "client_ip"
            target = _decode_rpz_ip_owner(owner, "rpz-client-ip")
        elif owner.endswith(".rpz-ip"):
            kind = "answer_ip"
            target = _decode_rpz_ip_owner(owner, "rpz-ip")
        else:
            kind = "domain"
            target = owner

        action = meta.get("action") or ""
        if not action:
            rl = rdata.lower()
            if rl == ".":
                action = "nxdomain"
            elif rl == "*.":
                action = "nodata"
            elif rl == "rpz-drop.":
                action = "drop"
            elif rl == "rpz-passthru.":
                action = "passthru"
            elif rtype in ("A", "AAAA"):
                action = "sinkhole"
            else:
                action = rdata

        expires = meta.get("expires", "")
        rule: dict = {
            "kind": kind,
            "owner": owner,
            "target": target,
            "action": action,
            "rdata": f"{rtype} {rdata}",
            "expired": _is_expired_timestamp(expires, now=now),
        }
        if meta.get("reason"):
            rule["reason"] = meta["reason"]
        if expires:
            rule["expires"] = expires
        if source_file:
            rule["source_file"] = source_file
        rules.append(rule)
    return rules


def _is_allowed_bind_read_path(cand: str, base_dir: str = "") -> bool:
    if not cand or "\x00" in cand:
        return False
    resolved = os.path.realpath(cand)
    roots = list(ALLOWED_BIND_ROOTS)
    extra = os.environ.get("DODNS_ALLOWED_ZONE_ROOT", "").strip()
    if extra and os.path.isabs(extra):
        roots.append(extra)
    if base_dir:
        roots.append(base_dir)
    for root in roots:
        root_real = os.path.realpath(root)
        if resolved == root_real or resolved.startswith(root_real + os.sep):
            return True
    return False


def _read_bind_conf_tree(path: str, visited: set[str] | None = None, base_dir: str = "") -> tuple[str, list[str]]:
    seen = visited if visited is not None else set()
    real = os.path.realpath(path)
    anchor = base_dir or os.path.dirname(real)
    if real in seen or not os.path.isfile(real) or not _is_allowed_bind_read_path(real, anchor):
        return "", []
    seen.add(real)
    with open(real, "r", encoding="utf-8", errors="replace") as fh:
        text = fh.read()
    files = [real]
    conf_dir = os.path.dirname(real)
    chunks = [text]
    for m in re.finditer(r'^\s*include\s+"([^"]+)"\s*;', text, flags=re.MULTILINE):
        inc = m.group(1).strip()
        inc_path = inc if os.path.isabs(inc) else os.path.join(conf_dir, inc)
        if not _is_allowed_bind_read_path(inc_path, anchor):
            continue
        sub_text, sub_files = _read_bind_conf_tree(inc_path, seen, anchor)
        if sub_text:
            chunks.append(sub_text)
            files.extend(sub_files)
    return "\n".join(chunks), files


def inspect_bind_blocking_policy(
    named_conf: str = "/etc/bind/named.conf",
    rpz_file: str = "",
    acl_file: str = "",
    acl_name: str = "dodns_blocked_clients",
) -> dict:
    base_dir = os.path.dirname(os.path.realpath(named_conf)) if named_conf else ""
    conf_text, conf_files = _read_bind_conf_tree(named_conf, base_dir=base_dir) if named_conf else ("", [])
    rpz_zones: list[str] = []
    for m in re.finditer(r"response-policy\s*\{([^}]*)\}", conf_text, flags=re.DOTALL):
        for zm in re.finditer(r'zone\s+"([^"]+)"', m.group(1)):
            z = zm.group(1).strip().rstrip(".")
            if z and z not in rpz_zones:
                rpz_zones.append(z)

    zone_files_map: dict[str, str] = {}
    for m in re.finditer(r'zone\s+"([A-Za-z0-9.-]+)"\s*(?:IN\s*)?\{([^}]*)\}', conf_text, flags=re.DOTALL):
        zname = m.group(1).strip().rstrip(".")
        fm = re.search(r'file\s+"([^"]+)"', m.group(2))
        if fm:
            zone_files_map[zname] = fm.group(1).strip()

    acl_names: list[str] = []
    for m in re.finditer(r'^\s*acl\s+"?([A-Za-z0-9_-]+)"?\s*\{', conf_text, flags=re.MULTILINE):
        aname = m.group(1).strip()
        if aname not in acl_names:
            acl_names.append(aname)

    allow_query_denies: list[str] = []
    for m in re.finditer(r"allow-query\s*\{([^}]*)\}", conf_text, flags=re.DOTALL):
        for tok in m.group(1).split(";"):
            t = tok.strip()
            if t.startswith("!"):
                allow_query_denies.append(t[1:].strip())

    rpz_candidates: list[str] = []
    if rpz_file and os.path.isfile(rpz_file):
        rpz_candidates.append(os.path.realpath(rpz_file))
    for rz in rpz_zones:
        zf = zone_files_map.get(rz, "")
        if not zf:
            continue
        zf_cand = zf if os.path.isabs(zf) else (os.path.join(base_dir, zf) if base_dir else zf)
        if os.path.isfile(zf_cand) and _is_allowed_bind_read_path(zf_cand, base_dir):
            zf_real = os.path.realpath(zf_cand)
            if zf_real not in rpz_candidates:
                rpz_candidates.append(zf_real)

    acl_candidates: list[str] = []
    if acl_file and os.path.isfile(acl_file):
        acl_candidates.append(os.path.realpath(acl_file))
    for cf in conf_files:
        if cf.endswith(".acl") and cf not in acl_candidates:
            acl_candidates.append(cf)
    if named_conf:
        default_acl = os.path.join(base_dir, "dodns-blocked-clients.acl")
        if os.path.isfile(default_acl) and os.path.realpath(default_acl) not in acl_candidates:
            acl_candidates.append(os.path.realpath(default_acl))

    rules: list[dict] = []
    for rf in rpz_candidates:
        with open(rf, "r", encoding="utf-8", errors="replace") as fh:
            rules.extend(parse_rpz_rules(fh.read(), source_file=rf))
    for af in acl_candidates:
        with open(af, "r", encoding="utf-8", errors="replace") as fh:
            rules.extend(parse_acl_blocklist(fh.read(), acl_name=acl_name, source_file=af))

    counts = {
        "total": len(rules),
        "domain": sum(1 for r in rules if r["kind"] == "domain"),
        "answer_ip": sum(1 for r in rules if r["kind"] == "answer_ip"),
        "client_ip": sum(1 for r in rules if r["kind"] == "client_ip"),
        "acl_deny": sum(1 for r in rules if r["kind"] == "acl_deny"),
        "expired": sum(1 for r in rules if r.get("expired")),
    }
    rpz_enabled = bool(rpz_zones)
    blackhole_enabled = bool(re.search(r"\bblackhole\s*\{", conf_text))
    rrl_enabled = bool(re.search(r"\brate-limit\s*\{", conf_text))
    deny_answer_addresses_enabled = bool(re.search(r"\bdeny-answer-addresses\s*\{", conf_text))
    blocking_active = bool(rpz_enabled or blackhole_enabled or deny_answer_addresses_enabled or allow_query_denies or counts["acl_deny"] > 0)

    return {
        "named_conf": os.path.abspath(named_conf) if named_conf else "",
        "named_conf_found": bool(conf_files),
        "config_files": conf_files,
        "rpz_enabled": rpz_enabled,
        "rpz_zones": rpz_zones,
        "rpz_files": rpz_candidates,
        "acl_files": acl_candidates,
        "acl_names": acl_names,
        "allow_query_denies": allow_query_denies,
        "blackhole_enabled": blackhole_enabled,
        "rrl_enabled": rrl_enabled,
        "deny_answer_addresses_enabled": deny_answer_addresses_enabled,
        "blocking_active": blocking_active,
        "counts": counts,
        "scope_boundary": {
            "domain_blocking": "BIND 9 RPZ qname (nxdomain/nodata/drop/sinkhole/passthru)",
            "client_query_blocking": "BIND 9 RPZ rpz-client-ip or allow-query/ACL deny-list",
            "answer_ip_blocking": "BIND 9 RPZ rpz-ip trigger",
            "direct_ip_traffic": "DNS cannot block direct TCP/UDP IP connections (e.g. mining pool ports); enforce on firewall/iptables/NetworkPolicy.",
        },
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="DoDNS pure-Python DNS query & BIND zone tool")
    sub = parser.add_subparsers(dest="command", required=True)

    p_q = sub.add_parser("query", help="Send a raw UDP DNS query")
    p_q.add_argument("--server", required=True)
    p_q.add_argument("--port", type=int, default=53)
    p_q.add_argument("--name", required=True)
    p_q.add_argument("--type", default="A", choices=sorted(QTYPE))
    p_q.add_argument("--norecurse", action="store_true")
    p_q.add_argument("--timeout", type=float, default=3.0)

    p_rec = sub.add_parser("check-recursion", help="Check whether a DNS server answers recursive queries")
    p_rec.add_argument("--server", required=True)
    p_rec.add_argument("--port", type=int, default=53)
    p_rec.add_argument("--probe-name", default="example.com")
    p_rec.add_argument("--timeout", type=float, default=2.5)

    p_ren = sub.add_parser("zone-render", help="Render a minimal BIND zone file")
    p_ren.add_argument("--zone", required=True)
    p_ren.add_argument("--ns-host", required=True)
    p_ren.add_argument("--ns-ip", required=True)

    for cmd in ("record-add", "record-replace"):
        p = sub.add_parser(cmd, help=f"{cmd} in a BIND zone file (dry-run by default)")
        p.add_argument("--zone-file", required=True)
        p.add_argument("--name", required=True)
        p.add_argument("--type", required=True, choices=sorted(SUPPORTED_RECORD_TYPES))
        p.add_argument("--value", required=True)
        p.add_argument("--ttl", type=int, default=None)
        p.add_argument("--write", action="store_true")

    p_del = sub.add_parser("record-delete", help="Delete a record from a BIND zone file (dry-run by default)")
    p_del.add_argument("--zone-file", required=True)
    p_del.add_argument("--name", required=True)
    p_del.add_argument("--type", required=True, choices=sorted(SUPPORTED_RECORD_TYPES))
    p_del.add_argument("--write", action="store_true")

    p_rpz_init = sub.add_parser("rpz-init", help="Initialize a BIND 9 RPZ zone file (dry-run by default)")
    p_rpz_init.add_argument("--rpz-file", required=True)
    p_rpz_init.add_argument("--rpz-zone", default="rpz.local")
    p_rpz_init.add_argument("--ttl", type=int, default=300)
    p_rpz_init.add_argument("--overwrite", action="store_true")
    p_rpz_init.add_argument("--write", action="store_true")

    p_bdom = sub.add_parser("block-domain", help="Block or passthru a domain in a BIND 9 RPZ zone file (dry-run by default)")
    p_bdom.add_argument("--rpz-file", required=True)
    p_bdom.add_argument("--domain", required=True)
    p_bdom.add_argument("--action", default="nxdomain", choices=sorted(RPZ_ACTIONS))
    p_bdom.add_argument("--sinkhole-ip", default="")
    p_bdom.add_argument("--no-subdomains", action="store_true")
    p_bdom.add_argument("--reason", default="")
    p_bdom.add_argument("--expires", default="")
    p_bdom.add_argument("--write", action="store_true")

    p_udom = sub.add_parser("unblock-domain", help="Remove a domain block from a BIND 9 RPZ zone file (dry-run by default)")
    p_udom.add_argument("--rpz-file", required=True)
    p_udom.add_argument("--domain", required=True)
    p_udom.add_argument("--no-subdomains", action="store_true")
    p_udom.add_argument("--write", action="store_true")

    p_bip = sub.add_parser("block-ip", help="Block an IP/CIDR via RPZ or BIND ACL deny-list (dry-run by default)")
    p_bip.add_argument("--scope", default="answer_ip", choices=sorted(IP_BLOCK_SCOPES))
    p_bip.add_argument("--ip", required=True)
    p_bip.add_argument("--rpz-file", default="")
    p_bip.add_argument("--acl-file", default="")
    p_bip.add_argument("--acl-name", default="dodns_blocked_clients")
    p_bip.add_argument("--action", default="nxdomain", choices=sorted(RPZ_ACTIONS))
    p_bip.add_argument("--sinkhole-ip", default="")
    p_bip.add_argument("--reason", default="")
    p_bip.add_argument("--expires", default="")
    p_bip.add_argument("--protected-ip", action="append", default=[])
    p_bip.add_argument("--force-protected", action="store_true")
    p_bip.add_argument("--write", action="store_true")

    p_uip = sub.add_parser("unblock-ip", help="Remove an IP/CIDR block from RPZ or BIND ACL deny-list (dry-run by default)")
    p_uip.add_argument("--scope", default="answer_ip", choices=sorted(IP_BLOCK_SCOPES))
    p_uip.add_argument("--ip", required=True)
    p_uip.add_argument("--rpz-file", default="")
    p_uip.add_argument("--acl-file", default="")
    p_uip.add_argument("--acl-name", default="dodns_blocked_clients")
    p_uip.add_argument("--write", action="store_true")

    p_blist = sub.add_parser("blocklist-list", help="List RPZ and/or ACL blocking rules")
    p_blist.add_argument("--rpz-file", default="")
    p_blist.add_argument("--acl-file", default="")
    p_blist.add_argument("--acl-name", default="dodns_blocked_clients")
    p_blist.add_argument("--kind", default="all", choices=["all", "domain", "answer_ip", "client_ip", "acl_deny"])

    p_pstat = sub.add_parser("policy-status", help="Inspect BIND named.conf RPZ/ACL blocking policy status")
    p_pstat.add_argument("--named-conf", default="/etc/bind/named.conf")
    p_pstat.add_argument("--rpz-file", default="")
    p_pstat.add_argument("--acl-file", default="")
    p_pstat.add_argument("--acl-name", default="dodns_blocked_clients")

    args = parser.parse_args(argv)
    if args.command == "query":
        res = raw_udp_query(args.server, args.name, args.type, args.port, rd=not args.norecurse, timeout=args.timeout)
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 0 if res["rcode"] == 0 else 1
    if args.command == "check-recursion":
        res = raw_udp_query(args.server, args.probe_name, "A", args.port, rd=True, timeout=args.timeout)
        out = {"server": res["server"], "open_recursion": bool(res["ra"] and res["rcode"] == 0), "ra": res["ra"], "rcode": res["rcode"], "answers": res["answer_count"]}
        print(json.dumps(out, ensure_ascii=False, indent=2))
        return 0
    if args.command == "zone-render":
        print(render_minimal_zone(args.zone, args.ns_host, args.ns_ip), end="")
        return 0
    if args.command in ("record-add", "record-replace", "record-delete"):
        text = open(args.zone_file, "r", encoding="utf-8").read()
        if args.command == "record-add":
            updated, serial = append_record(text, Record(args.name, args.type, args.value, args.ttl))
            changed = 1
        elif args.command == "record-replace":
            updated, serial, changed = replace_record(text, Record(args.name, args.type, args.value, args.ttl))
        else:
            updated, serial, changed = delete_record(text, args.name, args.type)
        backup = _write_with_backup(args.zone_file, updated) if args.write else ""
        print(json.dumps({"zone_file": os.path.abspath(args.zone_file), "written": bool(args.write), "backup": backup, "serial": serial, "changed": changed}, ensure_ascii=False, indent=2))
        return 0
    if args.command == "rpz-init":
        content = render_rpz_zone(args.rpz_zone, ttl=args.ttl)
        exists = os.path.exists(args.rpz_file)
        if exists and not args.overwrite and args.write:
            raise FileExistsError(f"RPZ file already exists (pass --overwrite to replace): {args.rpz_file}")
        backup = ""
        if args.write:
            os.makedirs(os.path.dirname(os.path.abspath(args.rpz_file)), exist_ok=True)
            if exists:
                backup = _write_with_backup(args.rpz_file, content)
            else:
                with open(args.rpz_file, "w", encoding="utf-8") as f:
                    f.write(content)
        print(json.dumps({
            "rpz_file": os.path.abspath(args.rpz_file),
            "rpz_zone": normalize_block_domain(args.rpz_zone),
            "written": bool(args.write),
            "backup": backup,
            "named_conf_snippet": render_rpz_named_conf_snippet(args.rpz_zone, os.path.abspath(args.rpz_file)),
        }, ensure_ascii=False, indent=2))
        return 0
    if args.command in ("block-domain", "unblock-domain"):
        text = open(args.rpz_file, "r", encoding="utf-8").read()
        if args.command == "block-domain":
            updated, serial, changed = upsert_rpz_domain_block(
                text,
                args.domain,
                args.action,
                include_subdomains=not args.no_subdomains,
                sinkhole_ip=args.sinkhole_ip or None,
                reason=args.reason,
                expires=args.expires,
            )
        else:
            updated, serial, changed = remove_rpz_domain_block(
                text, args.domain, include_subdomains=not args.no_subdomains,
            )
        backup = _write_with_backup(args.rpz_file, updated) if args.write else ""
        print(json.dumps({"rpz_file": os.path.abspath(args.rpz_file), "written": bool(args.write), "backup": backup, "serial": serial, "changed": changed}, ensure_ascii=False, indent=2))
        return 0
    if args.command in ("block-ip", "unblock-ip"):
        if args.scope == "acl_deny":
            if not args.acl_file:
                raise ValueError("--acl-file is required when --scope acl_deny")
            exists = os.path.isfile(args.acl_file)
            text = open(args.acl_file, "r", encoding="utf-8").read() if exists else ""
            if args.command == "block-ip":
                updated, target, changed = upsert_acl_ip_block(
                    text,
                    args.ip,
                    acl_name=args.acl_name,
                    reason=args.reason,
                    expires=args.expires,
                    protected_ips=args.protected_ip,
                    force_protected=args.force_protected,
                )
            else:
                updated, target, changed = remove_acl_ip_block(text, args.ip, acl_name=args.acl_name)
            backup = ""
            if args.write:
                os.makedirs(os.path.dirname(os.path.abspath(args.acl_file)), exist_ok=True)
                if exists:
                    backup = _write_with_backup(args.acl_file, updated)
                else:
                    with open(args.acl_file, "w", encoding="utf-8") as f:
                        f.write(updated)
            print(json.dumps({"scope": args.scope, "acl_file": os.path.abspath(args.acl_file), "target": target, "written": bool(args.write), "backup": backup, "changed": changed}, ensure_ascii=False, indent=2))
            return 0
        if not args.rpz_file:
            raise ValueError("--rpz-file is required for RPZ IP scopes")
        text = open(args.rpz_file, "r", encoding="utf-8").read()
        if args.command == "block-ip":
            updated, serial, owner, changed = upsert_rpz_ip_block(
                text,
                args.ip,
                scope=args.scope,
                action=args.action,
                sinkhole_ip=args.sinkhole_ip or None,
                reason=args.reason,
                expires=args.expires,
                protected_ips=args.protected_ip,
                force_protected=args.force_protected,
            )
        else:
            updated, serial, owner, changed = remove_rpz_ip_block(text, args.ip, scope=args.scope)
        backup = _write_with_backup(args.rpz_file, updated) if args.write else ""
        print(json.dumps({"scope": args.scope, "rpz_file": os.path.abspath(args.rpz_file), "owner": owner, "written": bool(args.write), "backup": backup, "serial": serial, "changed": changed}, ensure_ascii=False, indent=2))
        return 0
    if args.command == "blocklist-list":
        rules: list[dict] = []
        if args.rpz_file and os.path.isfile(args.rpz_file):
            with open(args.rpz_file, "r", encoding="utf-8", errors="replace") as fh:
                rules.extend(parse_rpz_rules(fh.read(), source_file=os.path.abspath(args.rpz_file)))
        if args.acl_file and os.path.isfile(args.acl_file):
            with open(args.acl_file, "r", encoding="utf-8", errors="replace") as fh:
                rules.extend(parse_acl_blocklist(fh.read(), acl_name=args.acl_name, source_file=os.path.abspath(args.acl_file)))
        if args.kind != "all":
            rules = [r for r in rules if r["kind"] == args.kind]
        print(json.dumps({"count": len(rules), "rules": rules}, ensure_ascii=False, indent=2))
        return 0
    if args.command == "policy-status":
        status = inspect_bind_blocking_policy(args.named_conf, args.rpz_file, args.acl_file, acl_name=args.acl_name)
        print(json.dumps(status, ensure_ascii=False, indent=2))
        return 0
    return 1


if __name__ == "__main__":
    sys.exit(main())
