#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 邮件服务与域治理巡检

- **综合结论**：info — 缺少 python3，未能采集邮件基线（覆盖缺口）

```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"info","summary":"缺少 python3，未采集邮件指标","metrics":[],"checks":[{"id":"mail.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"目标环境未检测到 python3"}],"coverage_gaps":[{"module":"mail-inspector","reason":"python3 不可用","impact":"未执行任何邮件巡检"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import json
import os
import random
import re
import shutil
import socket
import ssl
import struct
import subprocess
from datetime import datetime, timezone

COMPACT_JSON_THRESHOLD_BYTES = 12 * 1024  # 超过 12 KiB 切换紧凑单行 JSON，兼顾 AI 工具 16 KiB 缓冲；不丢字段
QTYPE = {"A": 1, "NS": 2, "CNAME": 5, "PTR": 12, "MX": 15, "TXT": 16}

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

CHECK_DNS_AUTH = _env_bool("DOOPS_INPUT_CHECK_DNS_AUTH", True)
CHECK_SMTP_IMAPS = _env_bool("DOOPS_INPUT_CHECK_SMTP_IMAPS", True)
CHECK_K8S = _env_bool("DOOPS_INPUT_CHECK_K8S_RUNTIME", True)
CERT_WARN_DAYS = _env_int("DOOPS_INPUT_CERT_WARN_DAYS", 14, 3, 90)

def target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }

def run_rc(cmd, timeout=8):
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
        out += bytes([len(raw)]) + raw
    return out + b"\0"

def read_name(data, offset, depth=0):
    if depth > 12:
        return "", offset
    labels = []
    jumped = False
    orig_next = offset
    while offset < len(data):
        ln = data[offset]
        if ln == 0:
            offset += 1
            break
        if (ln & 0xC0) == 0xC0:
            if offset + 1 >= len(data):
                break
            ptr = ((ln & 0x3F) << 8) | data[offset + 1]
            if not jumped:
                orig_next = offset + 2
                jumped = True
            sub, _ = read_name(data, ptr, depth + 1)
            if sub:
                labels.append(sub)
            break
        offset += 1
        labels.append(data[offset : offset + ln].decode("ascii", errors="replace"))
        offset += ln
    return ".".join(labels), (orig_next if jumped else offset)

def dns_query(server, port, name, qtype, timeout=2.0):
    pkt = struct.pack("!HHHHHH", random.randrange(65536), 0x0100, 1, 0, 0, 0)
    pkt += encode_name(name)
    pkt += struct.pack("!HH", QTYPE[qtype], 1)
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.settimeout(timeout)
    try:
        sock.sendto(pkt, (server, port))
        data, _ = sock.recvfrom(4096)
        if len(data) < 12:
            return []
        _, flags, qdc, anc, _, _ = struct.unpack("!HHHHHH", data[:12])
        if (flags & 0xF) != 0:
            return []
        off = 12
        for _ in range(qdc):
            _, off = read_name(data, off)
            off += 4
        out = []
        for _ in range(anc):
            _, off = read_name(data, off)
            if off + 10 > len(data):
                break
            rt, _, _, rdlen = struct.unpack("!HHIH", data[off : off + 10])
            off += 10
            rdata = data[off : off + rdlen]
            if rt == 1 and rdlen == 4:
                out.append(".".join(str(b) for b in rdata))
            elif rt == 15 and rdlen >= 3:
                exch, _ = read_name(data, off + 2)
                out.append(exch.rstrip("."))
            elif rt == 16:
                pos, parts = 0, []
                while pos < len(rdata):
                    l = rdata[pos]
                    pos += 1
                    parts.append(rdata[pos : pos + l].decode("utf-8", errors="replace"))
                    pos += l
                out.append("".join(parts))
            elif rt == 12:
                ptr, _ = read_name(data, off)
                out.append(ptr.rstrip("."))
            off += rdlen
        return out
    except Exception:
        return []
    finally:
        sock.close()

def get_resolver():
    override = os.environ.get("DOOPS_DNS_TEST_SERVER", "").strip()
    if override:
        parts = override.split(":")
        return parts[0], int(parts[1]) if len(parts) > 1 and parts[1].isdigit() else 53
    if os.path.isfile("/etc/resolv.conf"):
        try:
            for line in open("/etc/resolv.conf", "r", encoding="utf-8", errors="replace"):
                toks = line.strip().split()
                if len(toks) >= 2 and toks[0] == "nameserver" and re.match(r"^\d+\.\d+\.\d+\.\d+$", toks[1]):
                    return toks[1], 53
        except Exception:
            pass
    return "", 0

def extract_base_domain(host):
    parts = [p for p in host.strip().lower().rstrip(".").split(".") if p]
    if len(parts) < 2 or re.match(r"^\d+\.\d+\.\d+\.\d+$", host):
        return ""
    if len(parts) >= 3 and parts[-1] in ("cn", "uk", "jp", "au") and parts[-2] in ("com", "org", "edu", "gov", "net", "co"):
        return ".".join(parts[-3:])
    return ".".join(parts[-2:])

def probe_tcp(host, port, use_tls=False, timeout=2.5):
    try:
        with socket.create_connection((host, port), timeout=timeout) as sock:
            if not use_tls:
                return True, None, ""
            ctx = ssl.create_default_context()
            try:
                with ctx.wrap_socket(sock, server_hostname=host) as ssock:
                    cert = ssock.getpeercert()
                    not_after = cert.get("notAfter") if cert else None
                    days = None
                    if not_after:
                        exp = datetime.strptime(not_after, "%b %d %H:%M:%S %Y %Z").replace(tzinfo=timezone.utc)
                        days = round((exp - datetime.now(timezone.utc)).total_seconds() / 86400.0, 1)
                    return True, days, ""
            except ssl.SSLCertVerificationError as ve:
                if getattr(ve, "verify_code", None) == 10 or "expired" in str(ve).lower():
                    return True, -1.0, str(ve)
                return False, None, str(ve)
    except Exception as e:
        return False, None, str(e)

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

k8s_unready = 0
endpoints_up = 0
cert_days_list = []
dns_checks_total = 0
dns_checks_pass = 0
discovered_mail_hosts = []
discovered_domains = []

# 1. Kubernetes mail runtime discovery
if CHECK_K8S:
    if shutil.which("kubectl"):
        rc, out = run_rc(["kubectl", "--request-timeout=8s", "get", "pods", "-A", "-o", "json"])
        if rc == 0:
            try:
                data = json.loads(out)
                mail_pods = []
                mail_ns = set()
                for item in data.get("items", []):
                    meta = item.get("metadata", {})
                    name = meta.get("name", "")
                    ns = meta.get("namespace", "")
                    spec = item.get("spec", {})
                    imgs = " ".join(c.get("image", "") for c in spec.get("containers", []))
                    if "mailserver" in imgs.lower() or "mail" in name.lower() or "mail" in ns.lower():
                        mail_pods.append(item)
                        mail_ns.add(ns)
                        for c in spec.get("containers", []):
                            for ev in c.get("env", []) or []:
                                if ev.get("name") in ("OVERRIDE_HOSTNAME", "MAIL_HOSTNAME", "DOMAINNAME") and ev.get("value"):
                                    val = str(ev["value"]).strip().lower()
                                    if "." in val and not val.startswith("$"):
                                        discovered_mail_hosts.append(val)
                                        bd = extract_base_domain(val)
                                        if bd:
                                            discovered_domains.append(bd)
                if not mail_pods:
                    coverage_gaps.append({"module": "k8s-mail-runtime", "reason": "集群中未发现 mailserver 相关 Pod", "impact": "跳过 K8s 邮件工作负载检查"})
                else:
                    for p in mail_pods:
                        meta = p.get("metadata", {})
                        ns, name = meta.get("namespace", ""), meta.get("name", "")
                        phase = p.get("status", {}).get("phase", "Unknown")
                        ready = all(cs.get("ready") for cs in p.get("status", {}).get("containerStatuses", [])) and phase == "Running"
                        st = "pass" if ready else "critical"
                        if not ready:
                            k8s_unready += 1
                            findings.append({
                                "id": f"MAIL-K8S-{k8s_unready:03d}",
                                "severity": "critical",
                                "root_cause": "mail-pod-unready",
                                "title": f"邮件 Pod 未就绪：{ns}/{name}",
                                "asset": f"{ns}/{name}",
                                "evidence": f"phase={phase} ready={ready}",
                                "recommendation": "检查 kubectl describe pod 与容器日志，核对 PVC 挂载和证书卷。",
                                "priority": "P1",
                            })
                        resources.append({"name": f"{ns}/{name}", "kind": "K8s Pod", "detail": f"phase={phase}", "status": st})
                        checks.append({"id": f"mail.k8s.pod.{ns}.{name}", "name": f"邮件 Pod {ns}/{name}", "category": "availability", "status": st, **({"signal_class": "incident"} if st == "critical" else {}), "value": phase, "detail": "Running & Ready" if ready else "未就绪"})
                    for ns in sorted(mail_ns):
                        prc, pout = run_rc(["kubectl", "--request-timeout=8s", "-n", ns, "get", "pvc", "-o", "json"])
                        if prc == 0:
                            pdata = json.loads(pout)
                            for pvc in pdata.get("items", []):
                                pname = pvc.get("metadata", {}).get("name", "")
                                pphase = pvc.get("status", {}).get("phase", "Unknown")
                                if pphase != "Bound":
                                    k8s_unready += 1
                                    findings.append({
                                        "id": f"MAIL-PVC-{k8s_unready:03d}",
                                        "severity": "high",
                                        "root_cause": "mail-pvc-unbound",
                                        "title": f"邮件持久卷未绑定：{ns}/{pname}",
                                        "asset": f"{ns}/{pname}",
                                        "evidence": f"pvc phase={pphase}",
                                        "recommendation": "核查 StorageClass 与卷供给状态，防止邮件数据丢失。",
                                        "priority": "P1",
                                    })
                                resources.append({"name": f"{ns}/{pname}", "kind": "K8s PVC", "detail": f"phase={pphase}", "status": "pass" if pphase == "Bound" else "critical"})
            except Exception as e:
                coverage_gaps.append({"module": "k8s-mail-runtime", "reason": f"解析 kubectl 输出失败：{str(e)}", "impact": "未完成 K8s 邮件运行时解析"})
        else:
            coverage_gaps.append({"module": "k8s-mail-runtime", "reason": "目标未连通 Kubernetes API", "impact": "跳过 K8s Pod/PVC 邮件运行时检查"})
    else:
        coverage_gaps.append({"module": "k8s-mail-runtime", "reason": "目标未安装 kubectl", "impact": "跳过 K8s Pod/PVC 检查"})

# Derive unique domains with per-domain mx_host & dkim_selector from DOOPS_PLUGIN_MAIL_DOMAINS_JSON (fallback CSV) + K8s + website catalog
def parse_catalog_mail_domains():
    entries = []
    raw_json = os.environ.get("DOOPS_PLUGIN_MAIL_DOMAINS_JSON", "").strip()
    if raw_json:
        try:
            decoded = json.loads(raw_json)
            if isinstance(decoded, list):
                for item in decoded:
                    if not isinstance(item, dict):
                        continue
                    dom = str(item.get("domain") or "").strip().lower().rstrip(".")
                    if not dom:
                        continue
                    mx_host = str(item.get("mx_host") or "").strip().lower().rstrip(".")
                    sel = str(item.get("dkim_selector") or "default").strip() or "default"
                    if not re.match(r"^[A-Za-z0-9._-]+$", sel):
                        sel = "default"
                    entries.append({"domain": dom, "mx_host": mx_host, "dkim_selector": sel})
        except Exception:
            entries = []
    if entries:
        return entries
    raw_csv = os.environ.get("DOOPS_PLUGIN_MAIL_DOMAINS", "") or os.environ.get("DOOPS_CATALOG_MAIL_DOMAINS", "")
    for d in raw_csv.split(","):
        dom = d.strip().lower().rstrip(".")
        if dom:
            entries.append({"domain": dom, "mx_host": "", "dkim_selector": "default"})
    return entries

def ipv4_to_ptr(ip):
    parts = (ip or "").strip().split(".")
    if len(parts) == 4 and all(p.isdigit() and 0 <= int(p) <= 255 for p in parts):
        return ".".join(reversed(parts)) + ".in-addr.arpa"
    return ""

domain_configs = {}
for item in parse_catalog_mail_domains():
    dom = item["domain"]
    if dom not in domain_configs:
        domain_configs[dom] = item
    else:
        if item["mx_host"] and not domain_configs[dom]["mx_host"]:
            domain_configs[dom]["mx_host"] = item["mx_host"]
        if item["dkim_selector"] and domain_configs[dom]["dkim_selector"] == "default":
            domain_configs[dom]["dkim_selector"] = item["dkim_selector"]

env_domains = [d.strip().lower().rstrip(".") for d in os.environ.get("DOOPS_INSPECT_DOMAINS", "").split(",") if d.strip()]
for raw in discovered_domains + [extract_base_domain(d) for d in env_domains]:
    if raw and raw not in domain_configs:
        domain_configs[raw] = {"domain": raw, "mx_host": "", "dkim_selector": "default"}

domains = list(domain_configs.keys())

# 2. Mail domain DNS auth checks (A / MX / SPF / DKIM / DMARC / rDNS)
res_host, res_port = get_resolver()
mx_hosts = list(dict.fromkeys([cfg["mx_host"] for cfg in domain_configs.values() if cfg.get("mx_host")] + discovered_mail_hosts))
if CHECK_DNS_AUTH:
    if not domains:
        coverage_gaps.append({"module": "mail-dns-auth", "reason": "未发现待核验的邮件域名（K8s 与网站目录均为空）", "impact": "未执行 A/MX/SPF/DKIM/DMARC/rDNS 检查"})
    elif not res_host:
        coverage_gaps.append({"module": "mail-dns-auth", "reason": "未在 /etc/resolv.conf 发现 IPv4 解析器", "impact": "未执行邮件 DNS 认证记录校验"})
    else:
        for dom in domains:
            cfg = domain_configs[dom]
            cfg_mx_host = cfg.get("mx_host", "")
            selector = cfg.get("dkim_selector") or "default"

            mx = dns_query(res_host, res_port, dom, "MX")
            has_mx = len(mx) > 0
            if has_mx:
                mx_hosts.append(mx[0])

            target_mx = (mx[0] if has_mx else cfg_mx_host).strip().lower().rstrip(".")
            if target_mx:
                if re.match(r"^\d+\.\d+\.\d+\.\d+$", target_mx):
                    a_records = [target_mx]
                else:
                    a_records = dns_query(res_host, res_port, target_mx, "A")
            else:
                a_records = []
            has_a = len(a_records) > 0

            ptr_records = []
            for ip in a_records[:2]:
                ptr_name = ipv4_to_ptr(ip)
                if ptr_name:
                    ptr_records.extend(dns_query(res_host, res_port, ptr_name, "PTR"))
            has_rdns = len(ptr_records) > 0

            txts = dns_query(res_host, res_port, dom, "TXT")
            dmarc = dns_query(res_host, res_port, f"_dmarc.{dom}", "TXT")
            dkim = dns_query(res_host, res_port, f"{selector}._domainkey.{dom}", "TXT")
            has_spf = any("v=spf1" in t.lower() for t in txts)
            has_dmarc = any("v=dmarc1" in t.lower() for t in dmarc)
            has_dkim = any("v=dkim1" in t.lower() for t in dkim)

            for ok, code, label, sev, sig_cls in (
                (has_a, "missing-mail-a", f"邮件主机 {target_mx or dom} 缺少 A 记录", "high", "incident"),
                (has_mx, "missing-mail-mx", f"邮件域 {dom} 缺少 MX 记录", "high", "incident"),
                (has_spf, "missing-mail-spf", f"邮件域 {dom} 缺少 SPF 记录", "low", "baseline"),
                (has_dkim, "missing-mail-dkim", f"邮件域 {dom} 未检出 selector={selector} DKIM 记录", "low", "baseline"),
                (has_dmarc, "missing-mail-dmarc", f"邮件域 {dom} 缺少 DMARC 记录", "low", "baseline"),
                (has_rdns, "missing-mail-rdns", f"邮件主机 {target_mx or dom} 缺少 rDNS (PTR) 记录", "low", "baseline"),
            ):
                dns_checks_total += 1
                if ok:
                    dns_checks_pass += 1
                else:
                    findings.append({
                        "id": f"MAIL-DNS-{len(findings)+1:03d}",
                        "severity": sev,
                        "signal_class": sig_cls,
                        "root_cause": code,
                        "title": label,
                        "asset": dom,
                        "evidence": f"resolver={res_host}:{res_port} check={code} mx_host={target_mx or '-'} dkim_selector={selector}",
                        "recommendation": "参照 DoEmail 域名接入清单补齐 A/MX/SPF/DKIM/DMARC 及 rDNS 记录。",
                        "priority": "P1" if sev == "high" else "P3",
                    })
            score_ok = sum(1 for x in (has_a, has_mx, has_spf, has_dkim, has_dmarc, has_rdns) if x)
            st = "pass" if score_ok == 6 else ("critical" if (not has_mx or not has_a) else "info")
            dns_sig = "" if score_ok == 6 else ("incident" if (not has_mx or not has_a) else "baseline")
            detail = (
                f"A={'OK' if has_a else '缺'} · MX={'OK' if has_mx else '缺'} · "
                f"SPF={'OK' if has_spf else '缺'} · DKIM({selector})={'OK' if has_dkim else '缺'} · "
                f"DMARC={'OK' if has_dmarc else '缺'} · rDNS={'OK' if has_rdns else '缺'}"
            )
            resources.append({"name": dom, "kind": "邮件域 DNS", "detail": detail, "status": st})
            checks.append({"id": f"mail.dns.{dom}", "name": f"邮件域认证 {dom}", "category": "config", "status": st, **({"signal_class": dns_sig} if dns_sig else {}), "value": f"{score_ok}/6 通过", "detail": detail})

# 3. SMTP / Submission / IMAPS port & TLS certificate probes
test_mail_host = os.environ.get("DOOPS_MAIL_TEST_HOST", "").strip()
if test_mail_host:
    mx_hosts.insert(0, test_mail_host)
mx_hosts = list(dict.fromkeys([h for h in mx_hosts if h]))

if CHECK_SMTP_IMAPS:
    if not mx_hosts:
        coverage_gaps.append({"module": "smtp-imaps-probe", "reason": "未发现可探测的邮件主机（无 MX 且无 K8s 邮件主机）", "impact": "未执行 25/587/993 端口与 TLS 证书探活"})
    else:
        for host in mx_hosts:
            for port, label, use_tls in ((25, "SMTP", False), (587, "Submission", False), (993, "IMAPS", True)):
                ok, days, err = probe_tcp(host, port, use_tls=use_tls)
                if ok:
                    endpoints_up += 1
                    st = "pass"
                    if days is not None:
                        cert_days_list.append(days)
                        if days < 0:
                            st = "critical"
                            findings.append({"id": f"MAIL-CERT-{len(findings)+1:03d}", "severity": "critical", "root_cause": "tls-expiry", "title": f"IMAPS 证书已过期：{host}:993", "asset": f"{host}:993", "evidence": f"tls_expiry_days={days}", "recommendation": "立即更新邮件服务 TLS 证书并重载。", "priority": "P1"})
                        elif days < CERT_WARN_DAYS:
                            st = "warning"
                            findings.append({"id": f"MAIL-CERT-{len(findings)+1:03d}", "severity": "medium", "root_cause": "tls-expiry", "title": f"IMAPS 证书即将过期（剩余 {days} 天）：{host}:993", "asset": f"{host}:993", "evidence": f"tls_expiry_days={days}", "recommendation": "尽快完成证书续期与热重载。", "priority": "P2"})
                    detail = f"{label} 可达" + (f" · 证书剩余 {days} 天" if days is not None else "")
                else:
                    st = "warning"
                    detail = f"{label} 不可达：{err}"
                    findings.append({"id": f"MAIL-PORT-{len(findings)+1:03d}", "severity": "medium", "root_cause": "mail-port-unreachable", "title": f"邮件端口不可达：{host}:{port} ({label})", "asset": f"{host}:{port}", "evidence": err, "recommendation": "检查节点安全组、出口 25 封禁策略与邮件容器端口映射。", "priority": "P2"})
                resources.append({"name": f"{host}:{port}", "kind": label, "detail": detail, "status": st})
                checks.append({"id": f"mail.port.{host}.{port}", "name": f"{label} 探活 {host}:{port}", "category": "availability", "status": st, **({"signal_class": "incident"} if st == "critical" else ({"signal_class": "warning"} if st == "warning" else {})), "value": "可达" if ok else "不可达", "detail": detail})

if not checks:
    gap_summary = "；".join(f"{g['module']}: {g['reason']}" for g in coverage_gaps) or "当前目标未发现 K8s 邮件运行时或已登记邮件域"
    checks.append({
        "id": "mail.scope",
        "name": "邮件服务巡检覆盖范围",
        "category": "availability",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": f"{len(coverage_gaps)} 项缺口",
        "detail": gap_summary,
    })

dns_pass_pct = round((dns_checks_pass / dns_checks_total) * 100.0, 1) if dns_checks_total > 0 else 0.0
cert_min_days = round(min(cert_days_list), 1) if cert_days_list else 0.0
risk_total = len([f for f in findings if f.get("signal_class") != "baseline" and f["severity"] in ("critical", "high", "medium", "low")])
has_crit_finding = any(f["severity"] == "critical" or f.get("signal_class") == "incident" for f in findings)

metrics = [
    {"key": "mail_risk_total", "label": "邮件风险合计", "value": risk_total, "unit": "项", "status": "critical" if (k8s_unready or has_crit_finding) else ("warning" if risk_total >= 1 else "pass")},
    {"key": "mail_domains_checked", "label": "核验邮件域", "value": len(domains), "unit": "个", "status": "pass"},
    {"key": "mail_dns_pass_pct", "label": "DNS 认证通过率", "value": dns_pass_pct, "unit": "%", "status": "pass"},
    {"key": "mail_endpoints_up", "label": "存活邮件端口", "value": endpoints_up, "unit": "个", "status": "pass"},
    {"key": "mail_k8s_unready", "label": "异常 Pod/PVC", "value": k8s_unready, "unit": "个", "status": "critical" if k8s_unready else "pass"},
]
if cert_days_list:
    metrics.append({"key": "mail_cert_min_days", "label": "最短证书剩余", "value": cert_min_days, "unit": "天", "status": "critical" if cert_min_days < 0 else ("warning" if cert_min_days < CERT_WARN_DAYS else "pass")})

charts = [
    {
        "title": "邮件治理状态分布",
        "type": "bar",
        "unit": "项",
        "series": [
            {"label": "核验域名", "value": len(domains), "status": "pass"},
            {"label": "存活端口", "value": endpoints_up, "status": "pass"},
            {"label": "风险发现", "value": risk_total, "status": "critical" if has_crit_finding else ("warning" if risk_total >= 1 else "pass")},
            {"label": "异常 Pod/PVC", "value": k8s_unready, "status": "critical" if k8s_unready else "pass"},
        ],
    }
]

overall = "critical" if any(c["status"] == "critical" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else ("warning" if any(c["status"] == "warning" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else "pass")
summary = f"核验 {len(domains)} 个邮件域（DNS 通过率 {dns_pass_pct}%）、{endpoints_up} 个存活端口，检出 {risk_total} 项风险" + (f"（含 {len(coverage_gaps)} 项覆盖缺口）" if coverage_gaps else "")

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
        "mail-pod-unready": {"label": "邮件服务容器未就绪", "base": 32, "increment": 8, "cap": 50},
        "mail-pvc-unbound": {"label": "邮件持久卷未绑定", "base": 28, "increment": 6, "cap": 42},
        "mail-port-unreachable": {"label": "邮件端口不可达", "base": 14, "increment": 4, "cap": 26},
        "missing-mail-a": {"label": "邮件主机缺少 A 记录", "base": 20, "increment": 5, "cap": 34},
        "missing-mail-mx": {"label": "邮件域缺少 MX 记录", "base": 22, "increment": 5, "cap": 36},
        "missing-mail-spf": {"label": "邮件域缺少 SPF 认证记录", "base": 10, "increment": 3, "cap": 18},
        "missing-mail-dmarc": {"label": "邮件域缺少 DMARC 策略", "base": 8, "increment": 2, "cap": 16},
        "missing-mail-dkim": {"label": "邮件域缺少 DKIM 记录", "base": 5, "increment": 2, "cap": 10},
        "missing-mail-rdns": {"label": "邮件主机缺少 rDNS (PTR) 记录", "base": 6, "increment": 2, "cap": 12},
    },
}
emit(["## 邮件服务与域治理巡检", "", f"- **综合结论**：{overall} — {summary}"], payload)
PY
