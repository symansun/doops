#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## DNS 基础设施治理巡检

- **综合结论**：info — 缺少 python3，未能采集 DNS 基线（覆盖缺口）

```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"info","summary":"缺少 python3，未采集 DNS 指标","metrics":[],"checks":[{"id":"dns.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"目标环境未检测到 python3"}],"coverage_gaps":[{"module":"dns-wire","reason":"python3 不可用","impact":"未执行任何 DNS 检查"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

DODNS_SCRIPT_DIR=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
export DOOPS_DODNS_LIB="$DODNS_SCRIPT_DIR"
python3 - <<'PY'
import glob
import json
import os
import random
import re
import shutil
import socket
import struct
import subprocess
import sys
import time
from datetime import datetime, timezone

_lib = os.environ.get("DOOPS_DODNS_LIB", "")
if _lib and _lib not in sys.path:
    sys.path.insert(0, _lib)
classify_bind_recursion_detail = None
effective_allow_query_denies = None
_dodns_import_error = ""
try:
    from dodns import classify_bind_recursion_detail as classify_bind_recursion_detail
    from dodns import effective_allow_query_denies as effective_allow_query_denies
except Exception as exc:
    classify_bind_recursion_detail = None
    effective_allow_query_denies = None
    _dodns_import_error = str(exc)

BIND_INCLUDE_MAX_DEPTH = 8
bind_dir_default = os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind")
_conf_blob = ""
_conf_seen = set()
_conf_loaded = False

def load_bind_conf_once():
    global _conf_blob, _conf_seen, _conf_loaded
    if _conf_loaded:
        return _conf_blob
    _conf_loaded = True
    bind_dir = os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind")

    def read_one(path, depth):
        if depth > BIND_INCLUDE_MAX_DEPTH:
            return ""
        if not path or not os.path.isfile(path):
            return ""
        real = os.path.realpath(path)
        if real in _conf_seen:
            return ""
        _conf_seen.add(real)
        try:
            text = open(real, "r", encoding="utf-8", errors="replace").read()
        except OSError:
            return ""
        parts = [text]
        conf_dir = os.path.dirname(real)
        for inc_m in re.finditer(r'^\s*include\s+"([^"]+)"\s*;', text, flags=re.MULTILINE):
            inc_raw = inc_m.group(1).strip()
            if not inc_raw:
                continue
            inc_p = inc_raw if os.path.isabs(inc_raw) else os.path.join(conf_dir, inc_raw)
            parts.append(read_one(inc_p, depth + 1))
        return "\n".join(parts)

    chunks = []
    for base_name in ("named.conf", "named.conf.options", "named.conf.local"):
        chunks.append(read_one(os.path.join(bind_dir, base_name), 0))
    _conf_blob = "\n".join(part for part in chunks if part)
    return _conf_blob

def local_effective_allow_query_denies(conf_text):
    denies = []
    for match in re.finditer(r"(?i)\ballow-query\s*\{([^{}]*)\}", conf_text or ""):
        seen_positive = False
        for raw in match.group(1).split(";"):
            item = raw.strip()
            if not item:
                continue
            if item.startswith("!"):
                if not seen_positive:
                    name = item[1:].strip().strip('"')
                    if name and name not in denies:
                        denies.append(name)
            else:
                seen_positive = True
    return denies

COMPACT_JSON_THRESHOLD_BYTES = 12 * 1024  # 超过 12 KiB 切换紧凑单行 JSON，兼顾 AI 工具 16 KiB 缓冲；不丢字段

QTYPE = {"A": 1, "NS": 2, "CNAME": 5, "SOA": 6, "PTR": 12, "MX": 15, "TXT": 16, "AAAA": 28, "AXFR": 252}
TYPE_NAME = {v: k for k, v in QTYPE.items()}

def _env_bool(name, default):
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")

def _env_float(name, default, lo, hi):
    try:
        v = float(os.environ.get(name, "").strip() or default)
        return max(lo, min(hi, v))
    except Exception:
        return default

CHECK_OPEN_RECURSION = _env_bool("DOOPS_INPUT_CHECK_OPEN_RECURSION", True)
CHECK_AXFR = _env_bool("DOOPS_INPUT_CHECK_AXFR", True)
LATENCY_WARN_MS = _env_float("DOOPS_INPUT_LATENCY_WARN_MS", 200.0, 20.0, 5000.0)
QUERY_SCOPE = os.environ.get("DOOPS_INPUT_QUERY_SCOPE", "local_and_catalog").strip().lower()
if QUERY_SCOPE not in ("local_and_catalog", "local_only", "catalog_only"):
    QUERY_SCOPE = "local_and_catalog"

def target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }

def run_rc(cmd, timeout=6):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        return r.returncode, (r.stdout or "").strip()
    except Exception as e:
        return 1, str(e)

def encode_name(name):
    out = b""
    for part in name.strip().rstrip(".").split("."):
        if not part:
            continue
        raw = part.encode("ascii", errors="strict")
        if len(raw) > 63:
            raise ValueError("label too long")
        out += bytes([len(raw)]) + raw
    return out + b"\0"

def read_name(data, offset, depth=0):
    if depth > 12:
        return "", offset
    labels = []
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

def decode_rdata(data, rtype, rdata_offset, rdlen):
    rdata = data[rdata_offset : rdata_offset + rdlen]
    if rtype == 1 and rdlen == 4:
        return ".".join(str(b) for b in rdata)
    if rtype == 28 and rdlen == 16:
        return socket.inet_ntop(socket.AF_INET6, rdata)
    if rtype in (2, 5, 12):
        name, _ = read_name(data, rdata_offset)
        return name
    if rtype == 15 and rdlen >= 3:
        pref = struct.unpack("!H", rdata[:2])[0]
        exch, _ = read_name(data, rdata_offset + 2)
        return f"{pref} {exch}"
    if rtype == 16:
        pos = 0
        chunks = []
        while pos < len(rdata):
            ln = rdata[pos]
            pos += 1
            chunks.append(rdata[pos : pos + ln].decode("utf-8", errors="replace"))
            pos += ln
        return "".join(chunks)
    if rtype == 6:
        mname, next_off = read_name(data, rdata_offset)
        rname, next_off = read_name(data, next_off)
        if next_off + 20 <= len(data):
            serial = struct.unpack("!I", data[next_off : next_off + 4])[0]
            return f"{mname} {rname} serial={serial}"
        return f"{mname} {rname}"
    return rdata.hex()

def build_dns_query(name, qtype="A", rd=True):
    txid = random.randrange(65536)
    flags = 0x0100 if rd else 0x0000
    pkt = struct.pack("!HHHHHH", txid, flags, 1, 0, 0, 0)
    pkt += encode_name(name)
    pkt += struct.pack("!HH", QTYPE[qtype], 1)
    return txid, pkt

def parse_dns_response(data):
    if len(data) < 12:
        raise ValueError("short response")
    txid, flags, qdcount, ancount, nscount, arcount = struct.unpack("!HHHHHH", data[:12])
    rcode = flags & 0xF
    ra = bool(flags & 0x0080)
    aa = bool(flags & 0x0400)
    offset = 12
    for _ in range(qdcount):
        _, offset = read_name(data, offset)
        offset += 4
    answers = []
    for _ in range(ancount):
        _, offset = read_name(data, offset)
        if offset + 10 > len(data):
            break
        rtype, rclass, ttl, rdlen = struct.unpack("!HHIH", data[offset : offset + 10])
        offset += 10
        val = decode_rdata(data, rtype, offset, rdlen)
        offset += rdlen
        answers.append({"type": TYPE_NAME.get(rtype, str(rtype)), "ttl": ttl, "value": val})
    return {"id": txid, "rcode": rcode, "ra": ra, "aa": aa, "answers": answers, "ancount": ancount}

def udp_dns_query(server, name, qtype="A", port=53, rd=True, timeout=2.5):
    t0 = time.time()
    _, pkt = build_dns_query(name, qtype=qtype, rd=rd)
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.settimeout(timeout)
    try:
        sock.sendto(pkt, (server, port))
        data, _ = sock.recvfrom(4096)
        parsed = parse_dns_response(data)
        parsed["latency_ms"] = round((time.time() - t0) * 1000.0, 1)
        return parsed, ""
    except Exception as e:
        return None, str(e)
    finally:
        sock.close()

def tcp_axfr_probe(server, zone, port=53, timeout=2.5):
    _, pkt = build_dns_query(zone, qtype="AXFR", rd=False)
    frame = struct.pack("!H", len(pkt)) + pkt
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.settimeout(timeout)
    try:
        sock.connect((server, port))
        sock.sendall(frame)
        hdr = sock.recv(2)
        if len(hdr) < 2:
            return False, "closed"
        length = struct.unpack("!H", hdr)[0]
        buf = b""
        while len(buf) < min(length, 4096):
            chunk = sock.recv(min(length, 4096) - len(buf))
            if not chunk:
                break
            buf += chunk
        parsed = parse_dns_response(buf)
        exposed = parsed["rcode"] == 0 and parsed["ancount"] > 0
        return exposed, f"rcode={parsed['rcode']} answers={parsed['ancount']}"
    except Exception as e:
        return False, str(e)
    finally:
        sock.close()

def discover_system_resolvers():
    resolvers = []
    override = os.environ.get("DOOPS_DNS_TEST_SERVER", "").strip()
    if override:
        parts = override.split(":")
        host = parts[0]
        port = int(parts[1]) if len(parts) > 1 and parts[1].isdigit() else 53
        return [(host, port)]
    if os.path.isfile("/etc/resolv.conf"):
        try:
            with open("/etc/resolv.conf", "r", encoding="utf-8", errors="replace") as f:
                for line in f:
                    line = line.strip()
                    if line.startswith("nameserver"):
                        toks = line.split()
                        if len(toks) >= 2 and re.match(r"^\d+\.\d+\.\d+\.\d+$", toks[1]):
                            resolvers.append((toks[1], 53))
        except Exception:
            pass
    return resolvers

def discover_local_bind_zones():
    zones = []
    seen = set()
    rpz_names = set()
    conf_dir = os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind")
    for pattern in (os.path.join(conf_dir, "named.conf.local"), os.path.join(conf_dir, "named.conf"), os.path.join(conf_dir, "named.conf.options")):
        if not os.path.isfile(pattern):
            continue
        try:
            text = open(pattern, "r", encoding="utf-8", errors="replace").read()
            for rm in re.finditer(r"response-policy\s*\{([^}]*)\}", text, re.S):
                for zm in re.finditer(r'zone\s+"([^"]+)"', rm.group(1)):
                    rpz_names.add(zm.group(1).strip().rstrip(".").lower())
        except Exception:
            pass
    for pattern in (os.path.join(conf_dir, "named.conf.local"), os.path.join(conf_dir, "named.conf")):
        if not os.path.isfile(pattern):
            continue
        try:
            text = open(pattern, "r", encoding="utf-8", errors="replace").read()
            for m in re.finditer(r'zone\s+"([A-Za-z0-9.-]+)"\s*(?:IN\s*)?\{([^}]*)\}', text, re.S):
                zname = m.group(1).strip().rstrip(".").lower()
                if not zname or zname in ("localhost", "127.in-addr.arpa", "0.in-addr.arpa", "255.in-addr.arpa", "."):
                    continue
                if zname in seen:
                    continue
                fm = re.search(r'file\s+"([^"]+)"', m.group(2))
                zfile = fm.group(1) if fm else ""
                seen.add(zname)
                zones.append({"zone": zname, "file": zfile, "is_rpz": zname in rpz_names or os.path.basename(zfile).startswith("db.rpz")})
        except Exception:
            pass
    for zpath in sorted(glob.glob(os.path.join(conf_dir, "zones", "db.*"))):
        bname = os.path.basename(zpath)
        if ".bak." in bname or bname.endswith(".bak"):
            continue
        base = bname[3:].strip().lower()
        if base and base not in seen:
            seen.add(base)
            zones.append({"zone": base, "file": zpath, "is_rpz": base in rpz_names or bname.startswith("db.rpz")})
    return zones

def emit(intro, payload):
    """打印 Markdown 正文与完整 JSON 产物；超长载荷由存储层分片，不在此截断。"""
    compact_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    if len(compact_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES:
        text = compact_text
    else:
        pretty_text = json.dumps(payload, ensure_ascii=False, indent=2)
        text = compact_text if len(pretty_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES else pretty_text
    print("\n".join(intro) + "\n\n```json\n" + text + "\n```")

checks = []
findings = []
coverage_gaps = []
resources = []
latencies = []

open_recursion_hits = 0
axfr_exposed_hits = 0
query_failed_hits = 0
config_error_hits = 0
blocklist_rules_count = 0

# 1. Local BIND / Unbound listeners & services
dns_ports = []
listener_tool = "ss" if shutil.which("ss") else ("netstat" if shutil.which("netstat") else None)
if listener_tool == "ss":
    rc, out = run_rc(["ss", "-lntup"])
    if rc == 0:
        for line in out.splitlines():
            if re.search(r":(53|5353)\b", line):
                dns_ports.append(line.strip())
elif listener_tool == "netstat":
    rc, out = run_rc(["netstat", "-lnup"])
    if rc == 0:
        for line in out.splitlines():
            if re.search(r":(53|5353)\b", line):
                dns_ports.append(line.strip())

local_bind_zones = discover_local_bind_zones() if QUERY_SCOPE != "catalog_only" else []
has_bind_conf = os.path.isfile(os.path.join(os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind"), "named.conf"))
has_local_dns_daemon = bool(dns_ports or local_bind_zones or has_bind_conf)

if QUERY_SCOPE != "catalog_only":
    if has_local_dns_daemon:
        checks.append({
            "id": "dns.local.listeners",
            "name": "本机 DNS 服务与 53/5353 监听",
            "category": "availability",
            "status": "pass",
            "value": f"{len(dns_ports)} 监听 / {len(local_bind_zones)} Zone",
            "detail": "; ".join(dns_ports) if dns_ports else f"发现 {len(local_bind_zones)} 个本机 BIND Zone 定义",
        })
    else:
        checks.append({
            "id": "dns.local.listeners",
            "name": "本机 DNS 服务探测",
            "category": "availability",
            "status": "pass",
            "value": "非 DNS 服务端节点",
            "detail": "本机未监听 53/5353 且未发现 /etc/bind 配置，跳过 BIND/Unbound 服务检查",
        })

    if has_bind_conf:
        if shutil.which("named-checkconf"):
            rc, out = run_rc(["named-checkconf", os.path.join(os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind"), "named.conf")])
            st = "pass" if rc == 0 else "critical"
            if rc != 0:
                config_error_hits += 1
                findings.append({
                    "id": "DNS-CFG-001",
                    "severity": "critical",
                    "root_cause": "bind-config-invalid",
                    "title": "BIND 主配置语法校验失败",
                    "asset": "named.conf",
                    "evidence": out or f"named-checkconf rc={rc}",
                    "recommendation": "执行 named-checkconf 定位语法错误并先修复后再 reload。",
                    "priority": "P1",
                })
            checks.append({"id": "dns.bind.checkconf", "name": "BIND 主配置语法", "category": "config", "status": st, **({"signal_class": "incident"} if st == "critical" else {}), "value": "valid" if rc == 0 else "invalid", "detail": out or "named-checkconf 通过"})
        else:
            coverage_gaps.append({"module": "named-checkconf", "reason": "目标未安装 bind9utils (named-checkconf)", "impact": "未对本机 named.conf 执行静态语法校验"})

    for z in local_bind_zones:
        zname, zfile = z["zone"], z["file"]
        if zfile and os.path.isfile(zfile) and shutil.which("named-checkzone"):
            rc, out = run_rc(["named-checkzone", zname, zfile])
            if rc != 0:
                config_error_hits += 1
                findings.append({
                    "id": f"DNS-ZONE-{len(findings)+1:03d}",
                    "severity": "high",
                    "root_cause": "bind-zone-invalid",
                    "title": f"Zone {zname} 语法校验失败",
                    "asset": zname,
                    "evidence": out or f"named-checkzone rc={rc}",
                    "recommendation": "核对 SOA/记录格式并在重载前通过 named-checkzone 校验。",
                    "priority": "P1",
                })

    if os.path.isfile("/etc/unbound/unbound.conf"):
        if shutil.which("unbound-checkconf"):
            rc, out = run_rc(["unbound-checkconf"])
            st = "pass" if rc == 0 else "critical"
            if rc != 0:
                config_error_hits += 1
                findings.append({
                    "id": "DNS-UNBOUND-001",
                    "severity": "high",
                    "root_cause": "unbound-config-invalid",
                    "title": "Unbound 递归器配置语法校验失败",
                    "asset": "/etc/unbound/unbound.conf",
                    "evidence": out,
                    "recommendation": "运行 unbound-checkconf 修复配置并确保仅监听私有地址。",
                    "priority": "P1",
                })
            checks.append({"id": "dns.unbound.checkconf", "name": "Unbound 配置语法", "category": "config", "status": st, **({"signal_class": "incident"} if st == "critical" else {}), "value": "valid" if rc == 0 else "invalid", "detail": out or "unbound-checkconf 通过"})
        else:
            coverage_gaps.append({"module": "unbound-checkconf", "reason": "目标未安装 unbound-checkconf", "impact": "未校验 /etc/unbound/unbound.conf"})

# 2. Open recursion & AXFR security checks (pure Python DNS wire)
local_test_override = os.environ.get("DOOPS_DNS_TEST_SERVER", "").strip()
local_dns_target = None
if local_test_override:
    parts = local_test_override.split(":")
    local_dns_target = (parts[0], int(parts[1]) if len(parts) > 1 and parts[1].isdigit() else 53)
elif any(":53 " in p or p.endswith(":53") for p in dns_ports):
    local_dns_target = ("127.0.0.1", 53)

bind_conf_path = os.path.join(os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind"), "named.conf")
recursion_policy = "unknown"
recursion_conf_evidence = "未找到 named.conf，无法判断递归策略"
shared_conf = ""
try:
    shared_conf = load_bind_conf_once()
except Exception as exc:
    shared_conf = ""
    recursion_conf_evidence = f"读取 BIND 配置失败：{exc}"
if classify_bind_recursion_detail is None:
    recursion_policy = "unknown"
    recursion_conf_evidence = f"dodns 模块不可用，递归策略记为 unknown：{_dodns_import_error}"
    coverage_gaps.append({
        "module": "open-recursion-policy",
        "reason": recursion_conf_evidence,
        "impact": "未能导入 dodns.classify_bind_recursion，递归策略记为 unknown，其余巡检继续",
    })
elif os.path.isfile(bind_conf_path) or shared_conf.strip():
    try:
        detail = classify_bind_recursion_detail(shared_conf, base_dir=os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind"))
        recursion_policy = detail["policy"]
        recursion_conf_evidence = detail["evidence"] or f"policy={recursion_policy}"
    except Exception as exc:
        recursion_policy = "unknown"
        recursion_conf_evidence = f"递归策略判定失败：{exc}"
        coverage_gaps.append({
            "module": "open-recursion-policy",
            "reason": recursion_conf_evidence,
            "impact": "递归策略记为 unknown，其余巡检继续",
        })

if CHECK_OPEN_RECURSION and QUERY_SCOPE != "catalog_only" and (local_dns_target or os.path.isfile(bind_conf_path)):
    probe_detail = "未探测"
    ra_open = False
    if local_dns_target:
        resp, err = udp_dns_query(local_dns_target[0], "example.com", qtype="A", port=local_dns_target[1], rd=True, timeout=2.0)
        if resp is not None:
            ra_open = bool(resp["ra"] and resp["rcode"] == 0)
            probe_detail = f"RA={resp['ra']} rcode={resp['rcode']} answers={resp['ancount']}"
        else:
            probe_detail = f"探测失败：{err}"
            coverage_gaps.append({"module": "open-recursion-probe", "reason": f"本机 DNS 探测超时或不可达：{err}", "impact": "递归探测未完成，结论仅依据 named.conf（若存在）"})
    if recursion_policy == "open":
        open_recursion_hits += 1
        findings.append({
            "id": "DNS-SEC-001",
            "severity": "high",
            "root_cause": "dns-open-recursion",
            "title": "DNS 服务对任意客户端开放递归",
            "asset": bind_conf_path if os.path.isfile(bind_conf_path) else (f"{local_dns_target[0]}:{local_dns_target[1]}" if local_dns_target else "named.conf"),
            "evidence": f"{recursion_conf_evidence}; probe {probe_detail}",
            "recommendation": "将 allow-recursion 收紧到明确的内网 ACL（例如 internal_clients），或在纯权威节点设置 recursion no。",
            "priority": "P1",
        })
        checks.append({"id": "dns.security.open_recursion", "name": "开放递归安全检查", "category": "security", "status": "critical", "signal_class": "incident", "value": "allow-recursion any", "detail": recursion_conf_evidence})
    elif recursion_policy == "restricted":
        checks.append({
            "id": "dns.security.open_recursion",
            "name": "开放递归安全检查",
            "category": "security",
            "status": "pass",
            "value": "受限内网递归",
            "detail": f"{recursion_conf_evidence}; probe {probe_detail}。allow-recursion 指向明确非 any 的 ACL 且 recursion yes，RA=1 不记为开放递归。",
        })
    elif recursion_policy == "disabled":
        checks.append({"id": "dns.security.open_recursion", "name": "开放递归安全检查", "category": "security", "status": "pass", "value": "已关闭递归", "detail": f"{recursion_conf_evidence}; probe {probe_detail}"})
    else:
        checks.append({
            "id": "dns.security.open_recursion",
            "name": "开放递归安全检查",
            "category": "security",
            "status": "warning" if ra_open else "pass",
            **({"signal_class": "candidate"} if ra_open else {}),
            "value": "证据不足",
            "detail": f"{recursion_conf_evidence}; probe {probe_detail}。仅有 RA=1 不能升级为 DNS-SEC-001 高危开放递归。",
        })
        if ra_open or not os.path.isfile(bind_conf_path):
            coverage_gaps.append({
                "module": "open-recursion-policy",
                "reason": recursion_conf_evidence,
                "impact": "没有可判定的 allow-recursion 策略，未将 RA=1 单独升级为高危开放递归",
            })

auth_zones = [z for z in local_bind_zones if not z.get("is_rpz")]
if CHECK_AXFR and local_dns_target and auth_zones:
    for z in auth_zones:
        exposed, detail = tcp_axfr_probe(local_dns_target[0], z["zone"], port=local_dns_target[1])
        if exposed:
            axfr_exposed_hits += 1
            findings.append({
                "id": f"DNS-AXFR-{axfr_exposed_hits:03d}",
                "severity": "high",
                "root_cause": "dns-axfr-exposed",
                "title": f"Zone {z['zone']} 允许未受限 AXFR 区域传送",
                "asset": z["zone"],
                "evidence": f"{local_dns_target[0]}:{local_dns_target[1]} AXFR {detail}",
                "recommendation": "在 named.conf 中配置 allow-transfer { none; } 或限定受 TSIG 保护的辅节点 IP。",
                "priority": "P1",
            })
    checks.append({
        "id": "dns.security.axfr",
        "name": "AXFR 区域传送暴露检查",
        "category": "security",
        "status": "critical" if axfr_exposed_hits else "pass",
        "value": f"{axfr_exposed_hits} 个暴露" if axfr_exposed_hits else "无暴露",
        "detail": f"已探测 {min(len(auth_zones), 8)} 个本机 Zone",
    })

if QUERY_SCOPE != "catalog_only":
    bind_dir = os.environ.get("DOOPS_DNS_BIND_DIR", "/etc/bind")
    conf_blob = shared_conf if shared_conf else load_bind_conf_once()
    conf_seen = set(_conf_seen)

    rpz_zones_found = []
    for rpz_m in re.finditer(r"response-policy\s*\{([^}]*)\}", conf_blob, flags=re.S):
        for zm in re.finditer(r'zone\s+"([^"]+)"', rpz_m.group(1)):
            zn = zm.group(1).strip().rstrip(".")
            if zn and zn not in rpz_zones_found:
                rpz_zones_found.append(zn)
    rpz_enabled = bool(rpz_zones_found)
    blackhole_enabled = bool(re.search(r"\bblackhole\s*\{", conf_blob))
    rrl_enabled = bool(re.search(r"\brate-limit\s*\{", conf_blob))
    if effective_allow_query_denies is not None:
        allow_query_denies = effective_allow_query_denies(conf_blob)
    else:
        allow_query_denies = local_effective_allow_query_denies(conf_blob)

    rpz_files_seen = set()
    rpz_files_list = []
    zone_file_lookup = {}
    for zm in re.finditer(r'zone\s+"([A-Za-z0-9.-]+)"\s*(?:IN\s*)?\{([^}]*)\}', conf_blob, flags=re.S):
        zn = zm.group(1).strip().rstrip(".")
        fm = re.search(r'file\s+"([^"]+)"', zm.group(2))
        if fm:
            zone_file_lookup[zn] = fm.group(1).strip()
    for zn in rpz_zones_found:
        zf = zone_file_lookup.get(zn, "")
        if zf and os.path.isfile(zf) and os.path.abspath(zf) not in rpz_files_seen:
            rpz_files_seen.add(os.path.abspath(zf))
            rpz_files_list.append(os.path.abspath(zf))
    for pattern in (os.path.join(bind_dir, "zones", "db.rpz*"), os.path.join(bind_dir, "db.rpz*")):
        for zp in sorted(glob.glob(pattern)):
            if ".bak." in os.path.basename(zp) or zp.endswith(".bak"):
                continue
            ap = os.path.abspath(zp)
            if os.path.isfile(ap) and ap not in rpz_files_seen:
                rpz_files_seen.add(ap)
                rpz_files_list.append(ap)

    rpz_domain_count = 0
    rpz_answer_ip_count = 0
    rpz_client_ip_count = 0
    rpz_rr_re = re.compile(r"^\s*([^\s;]+)\s+(?:\d+\s+)?IN\s+(CNAME|A|AAAA)\s+([^\s;]+)", flags=re.I)
    for rf in rpz_files_list:
        for line in open(rf, "r", encoding="utf-8", errors="replace"):
            st_line = line.strip()
            if not st_line or st_line.startswith(";") or st_line.startswith("$"):
                continue
            rm = rpz_rr_re.match(line)
            if not rm:
                continue
            owner = rm.group(1).strip().lower().rstrip(".")
            if owner in ("@", "localhost"):
                continue
            if owner.endswith(".rpz-client-ip"):
                rpz_client_ip_count += 1
            elif owner.endswith(".rpz-ip"):
                rpz_answer_ip_count += 1
            else:
                rpz_domain_count += 1

    acl_blocklist_count = 0
    denied_acl_names = {"dodns_blocked_clients"} | {n.strip().strip('"') for n in allow_query_denies if n.strip()}
    acl_search_blobs = [conf_blob]
    default_acl_path = os.path.join(bind_dir, "dodns-blocked-clients.acl")
    if os.path.isfile(default_acl_path) and os.path.abspath(default_acl_path) not in conf_seen:
        acl_search_blobs.append(open(default_acl_path, "r", encoding="utf-8", errors="replace").read())
    acl_files = [p for p in conf_seen if p.endswith(".acl")]
    if os.path.isfile(default_acl_path) and os.path.abspath(default_acl_path) not in acl_files:
        acl_files.append(os.path.abspath(default_acl_path))
    for blob in acl_search_blobs:
        for acl_m in re.finditer(r'acl\s+"?([A-Za-z0-9_-]+)"?\s*\{(.*?)\}\s*;', blob, flags=re.S):
            if acl_m.group(1).strip() not in denied_acl_names:
                continue
            for raw_l in acl_m.group(2).splitlines():
                cl = raw_l.split("//", 1)[0].strip().rstrip(";").strip()
                if not cl or cl == "none" or cl.startswith("#"):
                    continue
                if re.match(r"^[0-9a-fA-F:.]+(?:/\d{1,3})?$", cl):
                    acl_blocklist_count += 1

    blocklist_rules_count = rpz_domain_count + rpz_answer_ip_count + rpz_client_ip_count + acl_blocklist_count
    if has_bind_conf or rpz_files_list or acl_files:
        blocking_active = bool(rpz_enabled or blackhole_enabled or allow_query_denies or blocklist_rules_count > 0)
        checks.append({
            "id": "dns.security.blocking_policy",
            "name": "域名与 IP 封控策略",
            "category": "security",
            "status": "pass",
            "value": f"已启用（{blocklist_rules_count} 条规则）" if blocking_active else "未配置 RPZ/ACL 封控",
            "detail": (
                f"RPZ={'启用' if rpz_enabled else '未启用'}（域名 {rpz_domain_count} 条 / 应答IP {rpz_answer_ip_count} 条 / 客户端IP {rpz_client_ip_count} 条），"
                f"ACL封禁={acl_blocklist_count} 条，blackhole={'启用' if blackhole_enabled else '未启用'}，RRL={'启用' if rrl_enabled else '未启用'}；"
                "注：DNS 仅管控域名解析与客户端查询，直连 IP 流量需在防火墙/NetworkPolicy 侧封禁。"
            ),
        })

# 3. Domain resolution & latency probes (local zones + DOOPS_PLUGIN_DNS_ZONES_JSON/CSV + DOOPS_INSPECT_DOMAINS)
def parse_server_endpoint(raw_srv):
    s = (raw_srv or "").strip()
    if not s:
        return "", 0
    if ":" in s and not s.startswith("["):
        h, p = s.rsplit(":", 1)
        if p.isdigit():
            return h.strip(), max(1, min(65535, int(p)))
    return s, 53

def parse_catalog_dns_zones():
    entries = []
    raw_json = os.environ.get("DOOPS_PLUGIN_DNS_ZONES_JSON", "").strip()
    if raw_json:
        try:
            decoded = json.loads(raw_json)
            if isinstance(decoded, list):
                for item in decoded:
                    if not isinstance(item, dict):
                        continue
                    z = str(item.get("zone") or "").strip().lower().rstrip(".")
                    if not z:
                        continue
                    srv = str(item.get("server") or "").strip()
                    view = str(item.get("view") or "default").strip() or "default"
                    entries.append({"zone": z, "server": srv, "view": view})
        except Exception:
            entries = []
    if entries:
        return entries
    raw_csv = os.environ.get("DOOPS_PLUGIN_DNS_ZONES", "") or os.environ.get("DOOPS_CATALOG_DNS_ZONES", "")
    for d in raw_csv.split(","):
        z = d.strip().lower().rstrip(".")
        if z:
            entries.append({"zone": z, "server": "", "view": "default"})
    return entries

catalog_zone_entries = parse_catalog_dns_zones()
catalog_domains = [d.strip().lower().rstrip(".") for d in os.environ.get("DOOPS_INSPECT_DOMAINS", "").split(",") if d.strip()]
probe_targets = []
seen_keys = set()
seen_local_doms = set()
if QUERY_SCOPE != "catalog_only":
    for z in local_bind_zones:
        if not z.get("is_rpz"):
            key = (z["zone"], "", "default")
            if key not in seen_keys:
                seen_keys.add(key)
                seen_local_doms.add(z["zone"])
                probe_targets.append({"zone": z["zone"], "kind": "zone", "server": "", "view": "default"})
if QUERY_SCOPE != "local_only":
    for item in catalog_zone_entries:
        d = item["zone"]
        srv = item["server"]
        view = item["view"]
        if not (re.match(r"^[a-z0-9.-]+$", d) and not re.match(r"^\d+\.\d+\.\d+\.\d+$", d)):
            continue
        if not srv and view == "default" and d in seen_local_doms:
            continue
        key = (d, srv.lower(), view.lower())
        if key not in seen_keys:
            seen_keys.add(key)
            probe_targets.append({"zone": d, "kind": "catalog_zone", "server": srv, "view": view})
    for d in catalog_domains:
        if re.match(r"^[a-z0-9.-]+$", d) and not re.match(r"^\d+\.\d+\.\d+\.\d+$", d):
            key = (d, "", "default")
            if key not in seen_keys and d not in seen_local_doms:
                seen_keys.add(key)
                probe_targets.append({"zone": d, "kind": "catalog", "server": "", "view": "default"})

resolvers = discover_system_resolvers()
if not probe_targets:
    coverage_gaps.append({
        "module": "dns-resolution",
        "reason": "未发现本机 BIND Zone，且当前目标网站资产目录为空（DOOPS_INSPECT_DOMAINS 为空）",
        "impact": "尚未对具体业务域名执行解析延迟与一致性巡检；请在资产目录登记网站或切换到 DNS 节点执行",
    })
    checks.append({
        "id": "dns.resolution.scope",
        "name": "域名解析覆盖范围",
        "category": "availability",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": "0 个域名",
        "detail": "无本机 Zone 且无目录网站域名，待补充巡检范围",
    })
else:
    default_srv_host, default_srv_port = local_dns_target if local_dns_target else (resolvers[0] if resolvers else ("", 0))
    for target in probe_targets:
        dom = target["zone"]
        kind = target["kind"]
        cfg_server = target["server"]
        view = target["view"]
        lat_ms = 0.0
        ans_text = ""
        err = ""
        st = "pass"
        if cfg_server:
            srv_host, srv_port = parse_server_endpoint(cfg_server)
        else:
            srv_host, srv_port = default_srv_host, default_srv_port
        used_srv = f"{srv_host}:{srv_port}" if srv_host else "system"
        view_suffix = f" [view={view}]" if view and view != "default" else ""
        if srv_host:
            query_host = srv_host
            if not re.match(r"^\d+\.\d+\.\d+\.\d+$", query_host):
                try:
                    query_host = socket.gethostbyname(query_host)
                except Exception as resolve_exc:
                    query_host = ""
                    err = f"server_resolve_failed: {resolve_exc}"
            if query_host:
                resp, err = udp_dns_query(query_host, dom, qtype="A", port=srv_port, rd=(kind != "zone" or local_dns_target is None), timeout=2.5)
            else:
                resp = None
            if resp is not None:
                lat_ms = resp["latency_ms"]
                latencies.append(lat_ms)
                vals = [a["value"] for a in resp["answers"]]
                ans_text = ", ".join(vals) if vals else f"RCODE={resp['rcode']} (无 A 记录)"
                if resp["rcode"] != 0:
                    st = "critical"
                    query_failed_hits += 1
                    findings.append({
                        "id": f"DNS-QRY-{query_failed_hits:03d}",
                        "severity": "high",
                        "root_cause": "dns-resolution-failed",
                        "title": f"域名 {dom}{view_suffix} 解析返回异常 RCODE={resp['rcode']}",
                        "asset": dom,
                        "evidence": f"server={used_srv} view={view} rcode={resp['rcode']} latency={lat_ms}ms",
                        "recommendation": "核查该域名的权威 NS 委派、A/CNAME 记录与上级解析器可达性。",
                        "priority": "P1",
                    })
                elif lat_ms >= LATENCY_WARN_MS:
                    st = "warning"
                    findings.append({
                        "id": f"DNS-LAT-{len(findings)+1:03d}",
                        "severity": "medium",
                        "root_cause": "dns-high-latency",
                        "title": f"域名 {dom}{view_suffix} 解析延迟偏高（{lat_ms} ms）",
                        "asset": dom,
                        "evidence": f"server={used_srv} view={view} latency={lat_ms}ms threshold={LATENCY_WARN_MS}ms",
                        "recommendation": "核查上游转发链路、本地 Unbound 缓存命中率或网络丢包。",
                        "priority": "P2",
                    })
            else:
                st = "critical"
                ans_text = f"超时/失败: {err}"
                query_failed_hits += 1
                findings.append({
                    "id": f"DNS-QRY-{query_failed_hits:03d}",
                    "severity": "high",
                    "root_cause": "dns-resolution-failed",
                    "title": f"域名 {dom}{view_suffix} DNS 探测超时或失败",
                    "asset": dom,
                    "evidence": f"server={used_srv} view={view} error={err}",
                    "recommendation": "确认目标网络 53/udp 与 53/tcp 出向/入向安全组策略以及解析器存活。",
                    "priority": "P1",
                })
        else:
            t0 = time.time()
            try:
                infos = socket.getaddrinfo(dom, None, proto=socket.IPPROTO_TCP)
                lat_ms = round((time.time() - t0) * 1000.0, 1)
                latencies.append(lat_ms)
                ips = sorted({i[4][0] for i in infos})
                ans_text = ", ".join(ips)
                if lat_ms >= LATENCY_WARN_MS:
                    st = "warning"
            except Exception as e:
                lat_ms = round((time.time() - t0) * 1000.0, 1)
                st = "critical"
                ans_text = str(e)
                query_failed_hits += 1
        kind_label = "Zone" if kind == "zone" else (f"目录域名 ({view})" if view and view != "default" else "目录域名")
        resources.append({
            "name": dom,
            "kind": kind_label,
            "view": view,
            "server": used_srv,
            "answer": ans_text,
            "latency_ms": lat_ms,
            "status": st,
        })
        checks.append({
            "id": f"dns.resolve.{len(resources)}",
            "name": f"解析校验 {dom}{view_suffix}",
            "category": "availability",
            "status": st,
            "value": f"{lat_ms}ms" if st != "critical" else "失败",
            "threshold": f"< {int(LATENCY_WARN_MS)}ms",
            "detail": f"{ans_text} (server={used_srv}, view={view})",
        })

# 4. Optional managed AliDNS runtime opaque credential readiness check (zero secret echo)
alidns_cred_file = os.environ.get("DOOPS_CRED_FILE_ALIDNS_CREDENTIAL", "").strip()
if alidns_cred_file:
    try:
        with open(alidns_cred_file, "r", encoding="utf-8") as cf:
            cred_obj = json.load(cf)
        if isinstance(cred_obj, dict):
            has_id = bool(str(cred_obj.get("ALIYUN_ACCESS_KEY_ID", "")).strip())
            has_sec = bool(str(cred_obj.get("ALIYUN_ACCESS_KEY_SECRET", "")).strip())
            key_names = sorted(k for k in cred_obj.keys() if isinstance(k, str))
            checks.append({
                "id": "dns.alidns.credential",
                "name": "AliDNS 运行时托管凭据就绪度",
                "category": "security",
                "status": "pass" if (has_id and has_sec) else "warning",
                "value": "已就绪" if (has_id and has_sec) else "缺少必要键",
                "detail": f"运行时 0600 凭据文件已物化，键名：{', '.join(key_names) or '空'}（值不回显）",
            })
        else:
            checks.append({
                "id": "dns.alidns.credential",
                "name": "AliDNS 运行时托管凭据就绪度",
                "category": "security",
                "status": "warning",
                "value": "格式异常",
                "detail": "托管凭据内容不是键值 JSON 对象",
            })
    except Exception:
        checks.append({
            "id": "dns.alidns.credential",
            "name": "AliDNS 运行时托管凭据就绪度",
            "category": "security",
            "status": "warning",
            "value": "不可读",
            "detail": "无法读取运行时凭据文件",
        })

risk_total = open_recursion_hits + axfr_exposed_hits + query_failed_hits + config_error_hits
max_latency = round(max(latencies), 1) if latencies else 0.0

metrics = [
    {"key": "dns_risk_total", "label": "DNS 风险项合计", "value": risk_total, "unit": "项", "status": "critical" if risk_total >= 3 else ("warning" if risk_total >= 1 else "pass")},
    {"key": "dns_zones_total", "label": "核验域名/Zone", "value": len(resources), "unit": "个", "status": "pass"},
    {"key": "dns_latency_max_ms", "label": "最高解析延迟", "value": max_latency, "unit": "ms", "status": "critical" if max_latency >= 1000 else ("warning" if max_latency >= LATENCY_WARN_MS else "pass")},
    {"key": "dns_open_recursion", "label": "开放递归告警", "value": open_recursion_hits, "unit": "项", "status": "critical" if open_recursion_hits else "pass"},
    {"key": "dns_axfr_exposed", "label": "AXFR 暴露数", "value": axfr_exposed_hits, "unit": "个", "status": "critical" if axfr_exposed_hits else "pass"},
    {"key": "dns_query_failed", "label": "解析失败数", "value": query_failed_hits, "unit": "个", "status": "critical" if query_failed_hits >= 2 else ("warning" if query_failed_hits == 1 else "pass")},
    {"key": "dns_blocklist_rules", "label": "生效封禁规则", "value": blocklist_rules_count, "unit": "条", "status": "pass"},
]

charts = [
    {
        "title": "DNS 风险分类分布",
        "type": "bar",
        "unit": "项",
        "series": [
            {"label": "开放递归", "value": open_recursion_hits, "status": "critical" if open_recursion_hits else "pass"},
            {"label": "AXFR 暴露", "value": axfr_exposed_hits, "status": "critical" if axfr_exposed_hits else "pass"},
            {"label": "配置语法错", "value": config_error_hits, "status": "critical" if config_error_hits else "pass"},
            {"label": "解析失败", "value": query_failed_hits, "status": "warning" if query_failed_hits else "pass"},
        ],
    }
]

overall = "critical" if any(c["status"] == "critical" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else ("warning" if any(c["status"] == "warning" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else "pass")
summary = f"核验 {len(resources)} 个域名/Zone，检出 {risk_total} 项 DNS 风险，最高延迟 {max_latency}ms" + (f"（含 {len(coverage_gaps)} 项覆盖说明）" if coverage_gaps else "")

payload = {
    "target": target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "metrics": metrics,
    "checks": checks,
    "charts": charts,
    "resources": resources,
    "findings": findings,
    "coverage_gaps": coverage_gaps,
    "scoring_rules": {
        "dns-open-recursion": {"label": "DNS 开放递归放大风险", "base": 28, "increment": 6, "cap": 45},
        "dns-axfr-exposed": {"label": "DNS AXFR 区域传送暴露", "base": 26, "increment": 6, "cap": 42},
        "dns-resolution-failed": {"label": "域名 DNS 解析失败", "base": 20, "increment": 5, "cap": 38},
        "dns-high-latency": {"label": "DNS 解析高延迟", "base": 8, "increment": 3, "cap": 18},
        "bind-config-invalid": {"label": "BIND 主配置语法错误", "base": 30, "increment": 0, "cap": 30},
        "bind-zone-invalid": {"label": "BIND Zone 文件语法错误", "base": 22, "increment": 5, "cap": 36},
        "unbound-config-invalid": {"label": "Unbound 配置语法错误", "base": 22, "increment": 0, "cap": 22},
    },
}
emit(["## DNS 基础设施治理巡检", "", f"- **综合结论**：{overall} — {summary}"], payload)
PY
