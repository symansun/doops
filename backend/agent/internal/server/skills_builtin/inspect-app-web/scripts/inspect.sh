#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 应用服务与 Web 巡检

- **综合结论**：warning — 缺少 python3，未能采集

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"warning","summary":"缺少 python3，未采集应用与 Web 指标","metrics":[],"checks":[{"id":"app.python3","name":"采集依赖","category":"runtime","status":"warning","value":"missing","detail":"未检测到 python3，监听端口与 HTTP 探活均未执行"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import json
import os
import re
import shutil
import socket
import ssl
import subprocess
import time
import urllib.request
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from urllib.parse import urlparse

MAX_PAYLOAD_BYTES = 200 * 1024  # spec L28 单条产物硬上限 256 KiB，预留保护余量
HARD_CAP_BYTES = 256 * 1024  # spec L28 单条产物硬上限（整条 stdout，含 Markdown 正文）
APP_CLOCK_WARN_SEC = 30.0
APP_CLOCK_CRIT_SEC = 60.0
TRIM_LIST_KEYS = ("listeners", "endpoints", "checks", "series")

def _target_identity():
    """消费平台注入的目标身份（monitor_engine_runner.go:938-953）；缺失时保持 null，不编造。"""
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }

def _nbytes(obj):
    return len(json.dumps(obj, ensure_ascii=False).encode("utf-8"))

def finish(payload):
    """保证单条产物 <= MAX_PAYLOAD_BYTES；发生裁剪时追加 output.size 检查项（真实反映）。"""
    for c in payload.get("checks") or []:
        if isinstance(c.get("detail"), str) and len(c["detail"]) > 600:
            c["detail"] = c["detail"][:600] + "...(已截断)"
    original = _nbytes(payload)
    if original <= MAX_PAYLOAD_BYTES:
        payload["output_bytes"] = _nbytes(payload)
        return payload
    for limit in (50, 10, 5):
        for k in TRIM_LIST_KEYS:
            v = payload.get(k)
            if isinstance(v, list) and len(v) > limit:
                payload[k] = v[:limit]
        if _nbytes(payload) <= MAX_PAYLOAD_BYTES:
            break
    if _nbytes(payload) > MAX_PAYLOAD_BYTES:
        for k in TRIM_LIST_KEYS:
            if isinstance(payload.get(k), list) and k != "charts":
                payload[k] = []
        if _nbytes(payload) > MAX_PAYLOAD_BYTES:
            payload["charts"] = []
            payload["checks"] = (payload.get("checks") or [])[:20]
            for c in payload["checks"]:
                c["detail"] = (c.get("detail") or "")[:120]
            payload["metrics"] = (payload.get("metrics") or [])[:20]
    payload.setdefault("checks", []).append({
        "id": "output.size",
        "name": "输出体积保护",
        "category": "runtime",
        "status": "warning",
        "value": "%dB" % original,
        "detail": "载荷超过 %d 字节保护阈值，非必需列表已裁剪；原始 %d 字节" % (MAX_PAYLOAD_BYTES, original),
    })
    payload["output_bytes"] = _nbytes(payload)
    return payload


def emit(intro, payload):
    """打印 Markdown 正文与 JSON 代码块；整条产物受 HARD_CAP_BYTES 约束（正文超长时截断，JSON 始终完整合法）。"""
    json_text = json.dumps(payload, ensure_ascii=False, indent=2)
    if len(json_text.encode("utf-8")) > HARD_CAP_BYTES:
        json_text = json.dumps(payload, ensure_ascii=False)
    marker = "...(正文超长已截断)"
    budget = HARD_CAP_BYTES - len(json_text.encode("utf-8")) - 14
    kept, used = [], 0
    for line in intro:
        cost = len(line.encode("utf-8")) + (1 if kept else 0)
        if used + cost > budget:
            break
        kept.append(line)
        used += cost
    if len(kept) < len(intro):
        if used + len(marker.encode("utf-8")) + 1 <= budget:
            kept.append(marker)
        elif len(marker.encode("utf-8")) <= budget:
            kept = [marker]
        else:
            kept = []
    body = "\n".join(kept)
    print(body + ("\n\n" if body else "") + "```json\n" + json_text + "\n```")

def run(cmd, timeout=8):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        return r.returncode, r.stdout.strip()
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
        listener_note = "ss 执行失败：%s" % out[:160]
elif listener_tool == "netstat":
    rc, out = run(["netstat", "-tln"])
    if rc == 0:
        for line in out.splitlines():
            if "LISTEN" in line:
                cols = line.split()
                if len(cols) >= 4:
                    listeners.append({"state": "LISTEN", "local_address": cols[3]})
    else:
        listener_note = "netstat 执行失败：%s" % out[:160]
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
    checks.append({"id": "app.nginx_config", "name": "Nginx 配置语法", "category": "config", "status": nst, "value": "valid" if rc == 0 else "invalid", "detail": out[:200] or "nginx -t 完成"})

URL_CRED = re.compile(r"://[^/@]*@")

def redact_url(value):
    return URL_CRED.sub("://", str(value or ""))

urls = [u.strip() for u in os.environ.get("DOOPS_INSPECT_URLS", "").split(",") if u.strip()]
endpoints = []
for u in urls[:12]:
    safe_u = redact_url(u)
    t0 = time.time()
    code, lat, err, cert_days = 0, 0.0, "", None
    clock_skew_sec = None
    sec_headers = []
    try:
        req = urllib.request.Request(u, headers={"User-Agent": "DoOps-Inspect/1.0"})
        with urllib.request.urlopen(req, timeout=8) as resp:
            code = resp.status
            lat = round((time.time() - t0) * 1000.0, 1)
            for h in ("Strict-Transport-Security", "X-Content-Type-Options"):
                if resp.headers.get(h):
                    sec_headers.append(h)
            date_hdr = resp.headers.get("Date")
            if date_hdr:
                try:
                    srv_dt = parsedate_to_datetime(date_hdr)
                    if srv_dt.tzinfo is None:
                        srv_dt = srv_dt.replace(tzinfo=timezone.utc)
                    clock_skew_sec = round((srv_dt.astimezone(timezone.utc) - datetime.now(timezone.utc)).total_seconds(), 1)
                except Exception:
                    clock_skew_sec = None
        parsed = urlparse(u)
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
        err = redact_url(str(e))[:160]
    st = "critical" if (err or code >= 500) else ("warning" if (code >= 400 or (cert_days is not None and cert_days < 14)) else "pass")
    endpoints.append({"url": safe_u, "status_code": code, "latency_ms": lat, "cert_days_left": cert_days, "clock_skew_sec": clock_skew_sec, "security_headers": sec_headers, "status": st, "error": err})
    checks.append({"id": f"app.http.{len(endpoints)}", "name": f"HTTP 探活 {safe_u}", "category": "availability", "status": st, "value": f"HTTP {code} · {lat}ms" if code else "失败", "detail": err or f"安全头：{', '.join(sec_headers) or '未配置'}"})

clock_eps = [e for e in endpoints if e.get("clock_skew_sec") is not None]
if clock_eps:
    max_clock_skew = round(max(abs(e["clock_skew_sec"]) for e in clock_eps), 1)
    clk_st = "critical" if max_clock_skew >= APP_CLOCK_CRIT_SEC else ("warning" if max_clock_skew >= APP_CLOCK_WARN_SEC else "pass")
    drifted_eps = [e for e in clock_eps if abs(e["clock_skew_sec"]) >= APP_CLOCK_WARN_SEC]
    clk_detail = (
        "检测到 %d 个服务端 HTTP Date 时钟偏差：%s" % (len(drifted_eps), ", ".join("%s(%+.1fs)" % (e["url"], e["clock_skew_sec"]) for e in drifted_eps[:6]))
        if drifted_eps else "已探测 %d 个端点的 HTTP Date 响应头，与本机 UTC 最大偏差 %.1fs" % (len(clock_eps), max_clock_skew)
    )
    checks.append({"id": "app.clock_sync", "name": "应用/HTTP 服务端时钟偏差", "category": "availability", "status": clk_st, "value": "%.1fs" % max_clock_skew, "detail": clk_detail})
    metrics.append({"key": "app_clock_skew_max_sec", "label": "HTTP 服务端最大时钟偏差", "value": max_clock_skew, "unit": "s", "status": clk_st})

overall = "critical" if any(c["status"] == "critical" for c in checks) else ("warning" if any(c["status"] == "warning" for c in checks) else "pass")
summary = f"监听 {len(listeners)} 个 TCP 端口" + (f"，探测 {len(endpoints)} 个 HTTP 端点" if endpoints else "")

series = []
seen_apps = set()
for ep in endpoints:
    host = urlparse(ep.get("url") or "").netloc
    aid = re.sub(r"[^A-Za-z0-9._-]", "-", host.strip())[:64].strip("-._")
    if not aid or aid in seen_apps:
        continue
    seen_apps.add(aid)
    err_txt = (ep.get("error") or "").strip()
    code = int(ep.get("status_code") or 0)
    err_rate = 100.0 if (err_txt or code >= 400 or code == 0) else 0.0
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
    "series": series[:200],
    "checks": checks,
    "listeners": listeners[:40],
    "endpoints": endpoints,
}
finish(payload)
emit(["## 应用服务与 Web 巡检", "", "- %s" % summary], payload)
PY
