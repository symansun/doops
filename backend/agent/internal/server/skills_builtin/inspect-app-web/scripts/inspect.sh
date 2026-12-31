#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 应用服务与 Web 巡检

- **采集盲区**：缺少 python3，未能采集

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少 python3，未采集应用与 Web 指标","metrics":[],"checks":[{"id":"app.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，监听端口与 HTTP 探活均未执行"}],"coverage_gaps":[{"module":"runtime","reason":"缺少 python3","impact":"监听端口与 HTTP 探活均未执行"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import hashlib
import json
import os
import re
import shutil
import socket
import ssl
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor
import urllib.error
import urllib.request
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from urllib.parse import urljoin, urlparse

APP_CLOCK_WARN_SEC = 30.0
APP_CLOCK_CRIT_SEC = 60.0
MAX_SURFACE_BUDGET = 120
SURFACE_DEADLINE_SEC = 55
SCRIPT_START_MONOTONIC = time.monotonic()

def _env_bool(name, default):
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")

def _env_int(name, default, lo, hi):
    try:
        v = int(float(os.environ.get(name, "").strip() or default))
        return max(lo, min(hi, v))
    except Exception:
        return default

CHECK_SECURITY_SURFACE = _env_bool("DOOPS_INPUT_CHECK_SECURITY_SURFACE", False)
SURFACE_DELAY_MS = _env_int("DOOPS_INPUT_REQUEST_DELAY_MS", 300, 50, 3000)

SURFACE_SECURITY_HEADERS = (
    ("content-security-policy", "medium", "missing-csp-header", "缺少 Content-Security-Policy 响应头"),
    ("strict-transport-security", "medium", "missing-hsts-header", "HTTPS 站点缺少 Strict-Transport-Security 响应头"),
    ("x-frame-options", "low", "missing-security-header", "缺少 X-Frame-Options 防点击劫持头"),
    ("x-content-type-options", "low", "missing-security-header", "缺少 X-Content-Type-Options 响应头"),
    ("referrer-policy", "low", "missing-security-header", "缺少 Referrer-Policy 响应头"),
    ("permissions-policy", "low", "missing-security-header", "缺少 Permissions-Policy 响应头"),
)
SURFACE_SENSITIVE_PATHS = (
    ("/.git/config", "git-config-exposure", re.compile(r"\[core\]|repositoryformatversion", re.I), True, False),
    ("/.git/HEAD", "git-head-exposure", re.compile(r"^\s*ref:\s*refs/", re.I), True, False),
    ("/.env", "dotenv-exposure", re.compile(r"(?m)^[A-Z][A-Z0-9_]{2,}\s*=.+", re.M), True, False),
    ("/swagger-ui.html", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), False, True),
    ("/swagger-ui/index.html", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), False, True),
    ("/v3/api-docs", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"paths"\s*:', re.I), False, False),
    ("/openapi.json", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"swagger"\s*:', re.I), False, False),
    ("/server-status", "apache-status-exposure", re.compile(r"apache server status|server uptime", re.I), False, True),
    ("/actuator/env", "spring-actuator-exposure", re.compile(r'"activeProfiles"|"propertySources"', re.I), True, False),
)
VERSION_BANNER_RE = re.compile(r"/\d+\.\d+")

def _target_identity():
    """消费平台注入的目标身份（monitor_engine_runner.go:938-953）；缺失时保持 null，不编造。"""
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }

def _nbytes(obj):
    return len(json.dumps(obj, ensure_ascii=False).encode("utf-8"))

def finish(payload):
    """完整返回采集结果：不做 top-N、不截断正文、不按体积裁剪列表。"""
    payload["output_bytes"] = _nbytes(payload)
    return payload


def emit(intro, payload):
    """打印 Markdown 正文与完整 JSON 产物；超长载荷由存储层分片，不在此截断。"""
    json_text = json.dumps(payload, ensure_ascii=False, indent=2)
    if _nbytes(payload) > 12 * 1024:
        json_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    body = "\n".join(intro)
    print(body + ("\n\n" if body else "") + "```json\n" + json_text + "\n```")

def run(cmd, timeout=8):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=timeout)
        return r.returncode, (r.stdout or b"").decode("utf-8", errors="replace").strip()
    except Exception as e:
        return 1, str(e)

def _decode_proc_addr(hex_addr_port, ipv6=False):
    if ":" not in hex_addr_port:
        return None
    addr_hex, port_hex = hex_addr_port.split(":", 1)
    try:
        port = int(port_hex, 16)
    except ValueError:
        return None
    try:
        raw = bytes.fromhex(addr_hex)
        if not ipv6 and len(raw) == 4:
            ip = socket.inet_ntop(socket.AF_INET, raw[::-1])
            return f"{ip}:{port}"
        if ipv6 and len(raw) == 16:
            reordered = b"".join(raw[i:i+4][::-1] for i in range(0, 16, 4))
            ip = socket.inet_ntop(socket.AF_INET6, reordered)
            return f"[{ip}]:{port}"
    except Exception:
        return f":{port}"
    return f":{port}"

def _read_proc_listen_addrs():
    addrs = []
    seen = set()
    readable = False
    for path, ipv6 in (("/proc/net/tcp", False), ("/proc/net/tcp6", True)):
        try:
            with open(path, "r", encoding="utf-8", errors="replace") as f:
                readable = True
                lines = f.read().splitlines()[1:]
        except OSError:
            continue
        for line in lines:
            cols = line.split()
            if len(cols) < 4 or cols[3].upper() != "0A":
                continue
            addr = _decode_proc_addr(cols[1], ipv6=ipv6)
            if addr and addr not in seen:
                seen.add(addr)
                addrs.append({"state": "LISTEN", "local_address": addr})
    return readable, addrs

listeners = []
listener_tool = "ss" if shutil.which("ss") else ("netstat" if shutil.which("netstat") else None)
listener_note = ""
if listener_tool == "ss":
    rc, out = run(["ss", "-tlnH"])
    if rc == 0:
        for line in out.splitlines():
            cols = line.split()
            if len(cols) >= 4:
                listeners.append({"state": cols[0], "local_address": cols[3]})
    else:
        listener_note = "ss 执行失败：%s" % out
elif listener_tool == "netstat":
    rc, out = run(["netstat", "-tln"])
    if rc == 0:
        for line in out.splitlines():
            if "LISTEN" in line:
                cols = line.split()
                if len(cols) >= 4:
                    listeners.append({"state": "LISTEN", "local_address": cols[3]})
    else:
        listener_note = "netstat 执行失败：%s" % out
else:
    proc_ok, proc_listeners = _read_proc_listen_addrs()
    if proc_ok:
        listener_tool = "procfs"
        listeners = proc_listeners
    else:
        listener_note = "未找到 ss 或 netstat，且无法读取 /proc/net/tcp，无法枚举本机 TCP 监听端口"

listener_st = "pass" if (listener_tool and not listener_note) else "warning"
checks = [
    {"id": "app.listeners", "name": "本机 TCP 监听服务", "category": "availability", "status": listener_st,
     "value": ("%d 个端口" % len(listeners)) if listener_st == "pass" else "不可得",
     "detail": ("共发现 %d 个监听地址（工具 %s）" % (len(listeners), listener_tool)) if not listener_note else listener_note}
]
metrics = []
if listener_st == "pass":
    metrics.append({"key": "tcp_listen_ports", "label": "TCP 监听端口数", "value": len(listeners), "unit": "", "status": "pass"})

if shutil.which("nginx"):
    rc, out = run(["nginx", "-t"])
    nst = "pass" if rc == 0 else "critical"
    checks.append({"id": "app.nginx_config", "name": "Nginx 配置语法", "category": "config", "status": nst, **({"signal_class": "incident"} if nst == "critical" else {}), "value": "valid" if rc == 0 else "invalid", "detail": out or "nginx -t 完成"})

URL_CRED = re.compile(r"://[^/@]*@")

def redact_url(value):
    return URL_CRED.sub("://", str(value or ""))

urls = [u.strip() for u in os.environ.get("DOOPS_INSPECT_URLS", "").split(",") if u.strip()]
endpoints = []

def probe_endpoint(u):
    safe_u = redact_url(u)
    t0 = time.time()
    code, lat, err, cert_days = 0, 0.0, "", None
    clock_skew_sec = None
    sec_headers = []
    resolved_ip = ""
    parsed_init = urlparse(u)
    probe_u = u
    if parsed_init.username is not None or parsed_init.password is not None:
        safe_netloc = (parsed_init.hostname or "") + (":%d" % parsed_init.port if parsed_init.port else "")
        probe_u = parsed_init._replace(netloc=safe_netloc).geturl()
    if parsed_init.hostname:
        try:
            infos = socket.getaddrinfo(parsed_init.hostname, parsed_init.port or (443 if parsed_init.scheme == "https" else 80), 0, socket.SOCK_STREAM)
            if infos:
                resolved_ip = infos[0][4][0]
        except Exception:
            resolved_ip = ""

    def _extract_headers(hdrs):
        nonlocal clock_skew_sec
        if not hdrs:
            return
        for h in ("Strict-Transport-Security", "X-Content-Type-Options"):
            if hdrs.get(h):
                sec_headers.append(h)
        date_hdr = hdrs.get("Date")
        if date_hdr:
            try:
                srv_dt = parsedate_to_datetime(date_hdr)
                if srv_dt.tzinfo is None:
                    srv_dt = srv_dt.replace(tzinfo=timezone.utc)
                clock_skew_sec = round((srv_dt.astimezone(timezone.utc) - datetime.now(timezone.utc)).total_seconds(), 1)
            except Exception:
                clock_skew_sec = None

    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        req = urllib.request.Request(probe_u, headers={"User-Agent": "DoOps-Inspect/1.0"})
        try:
            with opener.open(req, timeout=8) as resp:
                code = resp.status
                lat = round((time.time() - t0) * 1000.0, 1)
                _extract_headers(resp.headers)
        except urllib.error.HTTPError as he:
            code = he.code
            lat = round((time.time() - t0) * 1000.0, 1)
            _extract_headers(he.headers)
            try:
                he.close()
            except Exception:
                pass
        parsed = urlparse(probe_u)
        if parsed.scheme == "https" and parsed.hostname:
            ctx = ssl.create_default_context()
            with socket.create_connection((parsed.hostname, parsed.port or 443), timeout=5) as sock:
                with ctx.wrap_socket(sock, server_hostname=parsed.hostname) as ssock:
                    cert = ssock.getpeercert()
                    not_after = cert.get("notAfter")
                    if not_after:
                        exp = datetime.strptime(not_after, "%b %d %H:%M:%S %Y %Z").replace(tzinfo=timezone.utc)
                        cert_days = round((exp - datetime.now(timezone.utc)).total_seconds() / 86400.0, 1)
    except Exception as e:
        lat = round((time.time() - t0) * 1000.0, 1)
        err = redact_url(str(e))
    is_4xx = (not err) and (400 <= code < 500)
    if err or code >= 500 or (cert_days is not None and cert_days <= 0):
        st, sig = "critical", "incident"
    elif cert_days is not None and cert_days < 14:
        st, sig = "warning", "warning"
    elif is_4xx:
        st, sig = "info", "candidate"
    else:
        st, sig = "pass", ""
    return {"url": safe_u, "resolved_ip": resolved_ip, "status_code": code, "latency_ms": lat, "cert_days_left": cert_days, "clock_skew_sec": clock_skew_sec, "security_headers": sec_headers, "status": st, "signal_class": sig, "error": err}

# 探测全部声明 URL（不设前 N 个上限）；并发执行避免长列表串行超时，结果顺序保持不变。
if urls:
    with ThreadPoolExecutor(max_workers=min(16, len(urls))) as pool:
        probed = list(pool.map(probe_endpoint, urls))
else:
    probed = []
def stable_endpoint_id(url, taken):
    """check.id 由站点地址派生而非序号：站点增删不会让跨次 Diff 把无关站点判成「新增/恢复」。"""
    p = urlparse(url or "")
    base = re.sub(r"[^A-Za-z0-9._-]", "-", (p.netloc + (p.path if p.path not in ("", "/") else "")).strip()).strip("-._") or "endpoint"
    cid, n = "app.http." + base, 2
    while cid in taken:
        cid, n = "app.http.%s-%d" % (base, n), n + 1
    taken.add(cid)
    return cid

taken_ids = set()
for ep in probed:
    endpoints.append(ep)
    checks.append({
        "id": stable_endpoint_id(ep["url"], taken_ids),
        "name": f"HTTP 探活 {ep['url']}",
        "category": "availability",
        "status": ep["status"],
        **({"signal_class": ep["signal_class"]} if ep.get("signal_class") else {}),
        "value": f"HTTP {ep['status_code']} · {ep['latency_ms']}ms" if ep["status_code"] else "失败",
        "detail": ep["error"] or f"安全头：{', '.join(ep['security_headers']) or '未配置'}",
    })

if not urls:
    # 未登记站点不是故障（定时巡检覆盖全部在线目标，不能让无站点的主机整体变黄），显式记为 coverage_gap。
    checks.append({"id": "app.scope", "name": "HTTP 探活范围", "category": "availability", "status": "info", "signal_class": "coverage_gap", "value": "0 个站点（未探活）", "detail": "当前目标尚未在资产目录登记 website 站点（DOOPS_INSPECT_URLS 为空），未执行任何 HTTP/TLS 探活；请在「网站」台账登记后重试"})
else:
    healthy = [e for e in endpoints if e["status"] in ("pass", "info")]
    metrics.append({"key": "endpoints_total", "label": "探测站点数", "value": len(endpoints), "unit": "个", "status": "pass"})
    metrics.append({"key": "endpoints_unhealthy", "label": "异常站点数", "value": len(endpoints) - len(healthy), "unit": "个", "status": "pass" if len(healthy) == len(endpoints) else "warning"})
    ok_lat = [e["latency_ms"] for e in endpoints if e["status_code"] and not e["error"]]
    if ok_lat:
        metrics.append({"key": "http_latency_max_ms", "label": "站点最高响应延迟", "value": max(ok_lat), "unit": "ms", "status": "pass"})
    cert_days = [e["cert_days_left"] for e in endpoints if e.get("cert_days_left") is not None]
    if cert_days:
        min_cert = min(cert_days)
        metrics.append({"key": "cert_min_days_left", "label": "证书最短剩余天数", "value": min_cert, "unit": "天", "status": "critical" if min_cert < 0 else ("warning" if min_cert < 14 else "pass")})

clock_eps = [e for e in endpoints if e.get("clock_skew_sec") is not None]
if clock_eps:
    max_clock_skew = round(max(abs(e["clock_skew_sec"]) for e in clock_eps), 1)
    clk_st = "critical" if max_clock_skew >= APP_CLOCK_CRIT_SEC else ("warning" if max_clock_skew >= APP_CLOCK_WARN_SEC else "pass")
    drifted_eps = [e for e in clock_eps if abs(e["clock_skew_sec"]) >= APP_CLOCK_WARN_SEC]
    clk_detail = (
        "检测到 %d 个服务端 HTTP Date 时钟偏差：%s" % (len(drifted_eps), ", ".join("%s(%+.1fs)" % (e["url"], e["clock_skew_sec"]) for e in drifted_eps))
        if drifted_eps else "已探测 %d 个端点的 HTTP Date 响应头，与本机 UTC 最大偏差 %.1fs" % (len(clock_eps), max_clock_skew)
    )
    checks.append({"id": "app.clock_sync", "name": "应用/HTTP 服务端时钟偏差", "category": "availability", "status": clk_st, **({"signal_class": "incident"} if clk_st == "critical" else ({"signal_class": "warning"} if clk_st == "warning" else {})), "value": "%.1fs" % max_clock_skew, "detail": clk_detail})
    metrics.append({"key": "app_clock_skew_max_sec", "label": "HTTP 服务端最大时钟偏差", "value": max_clock_skew, "unit": "s", "status": clk_st})

findings = []
coverage_gaps = []
if not urls:
    coverage_gaps.append({"module": "http_probe", "reason": "未登记 website 站点（DOOPS_INSPECT_URLS 为空）", "impact": "未执行任何 HTTP/TLS 探活"})
if CHECK_SECURITY_SURFACE and urls:
    surface_requests = 0
    exposed_paths_total = 0
    missing_headers_total = 0
    for idx, u in enumerate(urls, 1):
        if (time.monotonic() - SCRIPT_START_MONOTONIC) >= SURFACE_DEADLINE_SEC:
            coverage_gaps.append({
                "module": "surface-deadline",
                "reason": "达到安全扫描软截止时间（%d 秒）" % SURFACE_DEADLINE_SEC,
                "impact": "剩余 %d 个站点延后扫描" % (len(urls) - idx + 1),
            })
            break
        if surface_requests >= MAX_SURFACE_BUDGET:
            coverage_gaps.append({
                "module": "surface-budget",
                "reason": "达到单次低速安全探测预算上限（%d）" % MAX_SURFACE_BUDGET,
                "impact": "剩余 %d 个站点延后扫描" % (len(urls) - idx + 1),
            })
            break
        safe_u = redact_url(u)
        parsed_u = urlparse(u)
        if parsed_u.scheme not in ("http", "https") or not parsed_u.hostname or parsed_u.username is not None or parsed_u.password is not None:
            continue
        def _fetch_surface(target_url, timeout=5.0):
            req = urllib.request.Request(target_url, headers={"User-Agent": "DoOps-Inspect/1.0 (read-only low-speed)"})
            ctx = ssl.create_default_context()
            try:
                with urllib.request.urlopen(req, timeout=timeout, context=ctx) as r:
                    raw = r.read(16384)
                    hdrs = {k.lower(): v for k, v in r.headers.items()}
                    return r.status, hdrs, raw.decode("utf-8", errors="replace"), hashlib.sha256(raw).hexdigest()[:16], hdrs.get("content-type", "")
            except urllib.error.HTTPError as he:
                try:
                    raw = he.read(4096)
                except Exception:
                    raw = b""
                hdrs = {k.lower(): v for k, v in (he.headers.items() if he.headers else [])}
                return he.code, hdrs, raw.decode("utf-8", errors="replace"), hashlib.sha256(raw).hexdigest()[:16], hdrs.get("content-type", "")
            except Exception:
                return 0, {}, "", "", ""
        st_code, hdrs, _, root_hash, _ = _fetch_surface(u, timeout=6.0)
        surface_requests += 1
        if st_code == 0:
            continue
        for hname, sev, rc_key, title in SURFACE_SECURITY_HEADERS:
            if hname == "strict-transport-security" and parsed_u.scheme != "https":
                continue
            if not hdrs.get(hname):
                missing_headers_total += 1
                findings.append({
                    "id": "WEB-HDR-%03d" % (len(findings) + 1),
                    "severity": sev,
                    "root_cause": rc_key,
                    "title": "%s（%s）" % (title, safe_u),
                    "asset": safe_u,
                    "evidence": "GET / HTTP %d; header %s absent" % (st_code, hname),
                    "recommendation": "在反向代理（Nginx/Ingress）中为兼容路径补充 %s 响应头。" % hname,
                    "priority": "P2" if sev == "medium" else "P3",
                })
        banner = hdrs.get("server") or hdrs.get("x-powered-by") or ""
        if VERSION_BANNER_RE.search(banner):
            findings.append({
                "id": "WEB-VER-%03d" % (len(findings) + 1),
                "severity": "low",
                "root_cause": "server-version-banner",
                "title": "响应头暴露服务端精确版本号（%s）" % banner,
                "asset": safe_u,
                "evidence": "server/x-powered-by=%s" % banner,
                "recommendation": "在 Nginx 配置 server_tokens off 并移除 X-Powered-By 头。",
                "priority": "P3",
            })
        origin = "%s://%s/" % (parsed_u.scheme, parsed_u.netloc)
        for spath, rule_name, pattern, is_secret_path, expects_html in SURFACE_SENSITIVE_PATHS:
            if surface_requests >= MAX_SURFACE_BUDGET or (time.monotonic() - SCRIPT_START_MONOTONIC) >= SURFACE_DEADLINE_SEC:
                break
            time.sleep(SURFACE_DELAY_MS / 1000.0)
            p_url = urljoin(origin, spath)
            p_code, _, p_body, p_hash, p_ct = _fetch_surface(p_url, timeout=5.0)
            surface_requests += 1
            if not (200 <= p_code < 300):
                continue
            if root_hash and p_hash == root_hash:
                continue
            if not expects_html and "text/html" in p_ct.lower() and "<html" in p_body[:512].lower():
                continue
            if pattern.search(p_body):
                exposed_paths_total += 1
                findings.append({
                    "id": "WEB-EXP-%03d" % exposed_paths_total,
                    "severity": "critical" if is_secret_path else "high",
                    "root_cause": rule_name,
                    "title": "疑似敏感路径公开暴露：%s" % spath,
                    "asset": redact_url(p_url),
                    "evidence": "HTTP %d; rule=%s; content_type=%s (已抑制响应正文防凭据泄露)" % (p_code, rule_name, p_ct or "unknown"),
                    "recommendation": "立即在网关/Nginx 层阻断 %s 访问，并核查是否需要轮换可能泄露的凭据。" % spath,
                    "priority": "P1",
                })
    surf_st = "critical" if exposed_paths_total > 0 else ("info" if missing_headers_total > 0 else "pass")
    checks.append({
        "id": "app.security_surface",
        "name": "站点安全头与敏感路径暴露",
        "category": "security",
        "status": surf_st,
        **({"signal_class": "incident"} if exposed_paths_total > 0 else ({"signal_class": "baseline"} if missing_headers_total > 0 else {})),
        "value": "暴露 %d 处 · 缺头 %d 项" % (exposed_paths_total, missing_headers_total),
        "detail": "低速只读安全扫描 %d 次请求（已抑制敏感正文回显）" % surface_requests,
    })
    metrics.append({"key": "surface_exposed_paths", "label": "敏感路径命中", "value": exposed_paths_total, "unit": "处", "status": "critical" if exposed_paths_total else "pass"})
    metrics.append({"key": "surface_missing_headers", "label": "安全头缺失总数", "value": missing_headers_total, "unit": "项", "status": "info" if missing_headers_total else "pass"})

overall = "critical" if any(c["status"] == "critical" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else ("warning" if any(c["status"] == "warning" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else "pass")
summary = f"监听 {len(listeners)} 个 TCP 端口" + (f"，探测 {len(endpoints)} 个 HTTP 端点" if endpoints else "")

series = []
seen_apps = set()
for ep in endpoints:
    host = urlparse(ep.get("url") or "").netloc
    aid = re.sub(r"[^A-Za-z0-9._-]", "-", host.strip()).strip("-._")
    if not aid or aid in seen_apps:
        continue
    seen_apps.add(aid)
    err_txt = (ep.get("error") or "").strip()
    code = int(ep.get("status_code") or 0)
    err_rate = 100.0 if (err_txt or code >= 500 or code == 0) else 0.0
    series.append({"asset_type": "app", "asset_id": aid, "origin": "app_probe", "metric": "error_rate", "device_id": "", "value": err_rate})
    lat = ep.get("latency_ms")
    if lat is not None and lat >= 0 and not err_txt and code > 0:
        series.append({"asset_type": "app", "asset_id": aid, "origin": "app_probe", "metric": "response_time_ms", "device_id": "", "value": lat})

STUB_RE = re.compile(rb"Active connections:\s*(\d+).*?\n\s*(\d+)\s+(\d+)\s+(\d+)", re.S)

class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None

def read_nginx_stub_status():
    """本机回环 nginx stub_status：返回 (active_connections, total_requests)，不可得时 None。"""
    opener = urllib.request.build_opener(_NoRedirect, urllib.request.ProxyHandler({}))
    for stub in ("http://127.0.0.1/nginx_status", "http://127.0.0.1:8080/nginx_status", "http://127.0.0.1/stub_status"):
        try:
            with opener.open(stub, timeout=1.5) as resp:
                if resp.status != 200:
                    continue
                m = STUB_RE.search(resp.read(4096))
                if m:
                    return int(m.group(1)), int(m.group(4))
        except Exception:
            continue
    return None

# 通用 series[]：本机 nginx 活跃连接数与请求速率（asset_id=nginx，origin=app_probe）。
stub0 = read_nginx_stub_status()
if stub0 is not None:
    t_stub = time.monotonic()
    time.sleep(0.25)
    stub1 = read_nginx_stub_status()
    dt_stub = max(0.05, time.monotonic() - t_stub)
    active = (stub1 or stub0)[0]
    series.append({"asset_type": "app", "asset_id": "nginx", "origin": "app_probe", "metric": "active_connections", "device_id": "", "value": active})
    if stub1 is not None and stub1[1] >= stub0[1]:
        series.append({"asset_type": "app", "asset_id": "nginx", "origin": "app_probe", "metric": "requests", "device_id": "", "value": round((stub1[1] - stub0[1]) / dt_stub, 3)})

payload = {
    "target": _target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "metrics": metrics,
    "series": series,
    "checks": checks,
    "listeners": listeners,
    "endpoints": endpoints,
    "findings": findings,
    "coverage_gaps": coverage_gaps,
}
finish(payload)
emit(["## 应用服务与 Web 巡检", "", "- %s" % summary], payload)
PY
