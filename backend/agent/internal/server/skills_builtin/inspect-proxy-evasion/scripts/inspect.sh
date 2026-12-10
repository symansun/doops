#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 主机违规代理与内网穿透巡检

- **综合结论**：warning — 缺少 python3，未能采集

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"warning","summary":"缺少 python3，未采集代理与穿透线索","metrics":[],"checks":[{"id":"proxy.python3","name":"采集依赖","category":"runtime","status":"warning","value":"missing","detail":"未检测到 python3，进程与端口线索均未采集"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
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
import subprocess
from datetime import datetime, timezone

COMPACT_JSON_THRESHOLD_BYTES = 12 * 1024  # 超过 12 KiB 切换紧凑单行 JSON，兼顾 AI 工具 16 KiB 缓冲；不丢字段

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
    compact_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    if len(compact_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES:
        json_text = compact_text
    else:
        pretty_text = json.dumps(payload, ensure_ascii=False, indent=2)
        json_text = compact_text if len(pretty_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES else pretty_text
    body = "\n".join(intro)
    print(body + ("\n\n" if body else "") + "```json\n" + json_text + "\n```")

SUSPECT_NAMES = ("clash", "mihomo", "v2ray", "xray", "sing-box", "frpc", "frps", "nps", "npc", "trojan", "ss-local", "shadowsocks", "ngrok")
# 端口集合与 spec 2.4 严格一致（1080/7890/7891/8118/10808/20170/3128）
PROXY_PORTS = {"1080", "3128", "7890", "7891", "8118", "10808", "20170"}

def run(cmd):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, encoding="utf-8", errors="replace", timeout=6)
        return r.stdout if r.returncode == 0 else ""
    except Exception:
        return ""

def run_rc(cmd):
    """返回 (returncode, stdout)；失败时 rc != 0，调用方必须显式报缺口而非静默当 0。"""
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, encoding="utf-8", errors="replace", timeout=6)
        return r.returncode, r.stdout or ""
    except Exception:
        return 1, ""

suspect_procs = []
my_pid = str(os.getpid())
ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,comm=,args="])
ps_note = "" if ps_rc == 0 else ("ps 执行失败（rc=%d），进程线索未采集" % ps_rc)
for line in ps_out.splitlines():
    parts = line.strip().split(None, 2)
    if len(parts) < 2:
        continue
    pid, comm = parts[0], parts[1]
    args = parts[2] if len(parts) > 2 else comm
    if pid == my_pid or "inspect.sh" in args:
        continue
    low = (comm + " " + args).lower()
    for kw in SUSPECT_NAMES:
        if re.search(rf"(^|[/\s_-]){re.escape(kw)}($|[/\s_.-])", low):
            suspect_procs.append({"pid": pid, "comm": comm, "matched": kw, "status": "critical"})
            break

def _read_proc_listen_ports():
    ports = []
    readable = False
    for path in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            with open(path, "r", encoding="utf-8", errors="replace") as f:
                readable = True
                lines = f.read().splitlines()[1:]
        except OSError:
            continue
        for line in lines:
            cols = line.split()
            if len(cols) < 4 or cols[3].upper() != "0A" or ":" not in cols[1]:
                continue
            try:
                ports.append(str(int(cols[1].split(":", 1)[1], 16)))
            except ValueError:
                continue
    return readable, ports

open_proxy_ports = []
if shutil.which("ss"):
    port_tool = "ss"
    port_rc, port_out = run_rc(["ss", "-tlnH"])
elif shutil.which("netstat"):
    port_tool = "netstat"
    port_rc, port_out = run_rc(["netstat", "-tln"])
else:
    port_tool = None
    port_rc, port_out = 1, ""
if port_tool:
    if port_rc != 0:
        port_note = "%s 执行失败（rc=%d），监听端口线索未采集" % (port_tool, port_rc)
    else:
        port_note = ""
        for line in port_out.splitlines():
            for m in re.findall(r":(\d+)\b", line):
                if m in PROXY_PORTS and m not in [x["port"] for x in open_proxy_ports]:
                    open_proxy_ports.append({"port": m, "status": "warning"})
else:
    proc_ok, proc_ports = _read_proc_listen_ports()
    if proc_ok:
        port_note = ""
        for m in proc_ports:
            if m in PROXY_PORTS and m not in [x["port"] for x in open_proxy_ports]:
                open_proxy_ports.append({"port": m, "status": "warning"})
    else:
        port_note = "未找到 ss 或 netstat 且无法读取 /proc/net/tcp，监听端口线索未采集"

proxy_envs = []
for k in ("http_proxy", "https_proxy", "all_proxy", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"):
    v = os.environ.get(k, "").strip()
    if v:
        redacted = re.sub(r"://[^/@]+@", "://***@", v)
        proxy_envs.append({"env": k, "value": redacted})

proc_st = "critical" if suspect_procs else ("warning" if ps_note else "pass")
port_st = "warning" if (open_proxy_ports or port_note) else "pass"
env_st = "warning" if proxy_envs else "pass"
overall = "critical" if proc_st == "critical" else ("warning" if "warning" in (proc_st, port_st, env_st) else "pass")
summary = (
    f"发现 {len(suspect_procs)} 个疑似代理进程、{len(open_proxy_ports)} 个常见代理监听端口、{len(proxy_envs)} 个代理环境变量"
    if (suspect_procs or open_proxy_ports or proxy_envs)
    else "未发现违规代理进程、代理端口监听或代理环境变量"
)
_gaps = [x for x in (ps_note, port_note) if x]
if _gaps:
    summary += "；采集缺口：" + "；".join(_gaps)

payload = {
    "target": _target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "metrics": [
        {"key": "proxy_suspect_procs", "label": "疑似代理进程数", "value": len(suspect_procs), "unit": "", "status": proc_st},
        {"key": "proxy_open_ports", "label": "常见代理监听端口数", "value": len(open_proxy_ports), "unit": "", "status": port_st},
        {"key": "proxy_env_count", "label": "代理环境变量数", "value": len(proxy_envs), "unit": "", "status": env_st},
    ],
    "checks": [
        {"id": "proxy.processes", "name": "疑似代理/穿透进程", "category": "security", "status": proc_st, "value": f"{len(suspect_procs)} 个" if not ps_note else "不可得", "detail": ps_note or ("无命中" if not suspect_procs else ", ".join(f"{x['comm']}(pid={x['pid']})" for x in suspect_procs))},
        {"id": "proxy.ports", "name": "常见代理监听端口", "category": "security", "status": port_st, "value": f"{len(open_proxy_ports)} 个" if not port_note else "不可得", "detail": port_note or ("无监听" if not open_proxy_ports else "开放端口：" + ", ".join(x["port"] for x in open_proxy_ports))},
        {"id": "proxy.env", "name": "代理环境变量", "category": "security", "status": env_st, "value": f"{len(proxy_envs)} 个", "detail": "未设置" if not proxy_envs else ", ".join(x["env"] for x in proxy_envs)},
    ],
    "suspect_processes": suspect_procs,
    "proxy_ports": open_proxy_ports,
    "proxy_envs": proxy_envs,
}
finish(payload)
emit(["## 主机违规代理与内网穿透巡检", "", "- %s" % summary], payload)
PY
