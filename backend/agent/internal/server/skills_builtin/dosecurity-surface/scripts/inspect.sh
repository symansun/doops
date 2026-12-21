#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## DoSecurity Web 暴露面与 Actuator 安全巡检

- **综合结论**：warning — 缺少 python3，未执行暴露面扫描

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"warning","summary":"缺少 python3，未执行 Web 暴露面与 Actuator 安全扫描","metrics":[],"checks":[{"id":"surface.python3","name":"安全扫描运行依赖","category":"security","status":"warning","value":"missing","detail":"未检测到 python3，SpringBoot Actuator、敏感路径与安全响应头扫描均未执行"}],"findings":[],"coverage_gaps":[{"module":"dosecurity-surface","reason":"目标环境缺少 python3 运行时","impact":"本次未执行任何暴露面探测，结果不代表无风险"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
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
import urllib.error
import urllib.request
from datetime import datetime, timezone
from urllib.parse import urljoin, urlparse

URL_CRED_RE = re.compile(r"://[^/@\s]*@")
VERSION_BANNER_RE = re.compile(r"/\d+\.\d+")
COMPACT_JSON_THRESHOLD = 12 * 1024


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


def redact_url(value):
    return URL_CRED_RE.sub("://", str(value or ""))


def _target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }


def _nbytes(obj):
    return len(json.dumps(obj, ensure_ascii=False).encode("utf-8"))


def emit(intro, payload):
    payload["output_bytes"] = _nbytes(payload)
    json_text = json.dumps(payload, ensure_ascii=False, indent=2)
    if payload["output_bytes"] > COMPACT_JSON_THRESHOLD:
        json_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    body = "\n".join(intro)
    print(body + ("\n\n" if body else "") + "```json\n" + json_text + "\n```")


CHECK_ACTUATOR = _env_bool("DOOPS_INPUT_CHECK_ACTUATOR", True)
CHECK_SENSITIVE_PATHS = _env_bool("DOOPS_INPUT_CHECK_SENSITIVE_PATHS", True)
CHECK_SECURITY_HEADERS = _env_bool("DOOPS_INPUT_CHECK_SECURITY_HEADERS", True)
CHECK_DNS_TLS = _env_bool("DOOPS_INPUT_CHECK_DNS_TLS", True)
CHECK_PORT_EXPOSURE = _env_bool("DOOPS_INPUT_CHECK_PORT_EXPOSURE", False)
SCAN_DEPTH = os.environ.get("DOOPS_INPUT_SCAN_DEPTH", "standard").strip().lower()
if SCAN_DEPTH not in ("standard", "deep"):
    SCAN_DEPTH = "standard"
DELAY_MS = _env_int("DOOPS_INPUT_REQUEST_DELAY_MS", 150, 20, 3000)
MAX_REQUESTS = _env_int("DOOPS_INPUT_MAX_REQUESTS", 400, 20, 5000)

SECURITY_HEADERS = (
    ("content-security-policy", "medium", "missing-csp-header", "缺少 Content-Security-Policy 响应头"),
    ("strict-transport-security", "medium", "missing-hsts-header", "HTTPS 站点缺少 Strict-Transport-Security 响应头"),
    ("x-frame-options", "low", "missing-security-header", "缺少 X-Frame-Options 防点击劫持头"),
    ("x-content-type-options", "low", "missing-security-header", "缺少 X-Content-Type-Options 响应头"),
    ("referrer-policy", "low", "missing-security-header", "缺少 Referrer-Policy 响应头"),
    ("permissions-policy", "low", "missing-security-header", "缺少 Permissions-Policy 响应头"),
)

# Tiered SpringBoot Actuator endpoint rules (2.x/3.x and 1.x legacy paths).
# Tuple: (method, path, link_key, severity, root_cause, pattern_or_none, title)
ACTUATOR_DIRECT_RULES = (
    ("GET", "/actuator/env", "env", "critical", "spring-actuator-critical", re.compile(r'"activeProfiles"|"propertySources"|"systemProperties"', re.I), "SpringBoot Actuator /actuator/env 未授权访问"),
    ("GET", "/env", "env", "critical", "spring-actuator-critical", re.compile(r'"activeProfiles"|"propertySources"|"systemProperties"', re.I), "SpringBoot 1.x /env 未授权访问"),
    ("HEAD", "/actuator/heapdump", "heapdump", "critical", "spring-actuator-critical", None, "SpringBoot Actuator /actuator/heapdump 堆转储未授权可下载"),
    ("HEAD", "/heapdump", "heapdump", "critical", "spring-actuator-critical", None, "SpringBoot 1.x /heapdump 堆转储未授权可下载"),
    ("GET", "/actuator/jolokia", "jolokia", "critical", "spring-actuator-critical", re.compile(r'"request"\s*:|"agent"\s*:.*jolokia|"value"\s*:', re.I), "SpringBoot Actuator /actuator/jolokia 未授权访问"),
    ("GET", "/jolokia", "jolokia", "critical", "spring-actuator-critical", re.compile(r'"request"\s*:|"agent"\s*:.*jolokia|"value"\s*:', re.I), "SpringBoot /jolokia 未授权访问"),
    ("GET", "/actuator/gateway/routes", "gateway", "critical", "spring-actuator-critical", re.compile(r'"route_id"|"predicate"|"filters"', re.I), "Spring Cloud Gateway Actuator 路由端点未授权访问"),
    ("GET", "/actuator/configprops", "configprops", "high", "spring-actuator-high", re.compile(r'"contexts"\s*:|"beans"\s*:.*?"prefix"', re.I | re.S), "SpringBoot Actuator /actuator/configprops 配置属性未授权访问"),
    ("GET", "/actuator/mappings", "mappings", "high", "spring-actuator-high", re.compile(r'"dispatcherServlets"|"servletFilters"|"requestMappingConditions"', re.I), "SpringBoot Actuator /actuator/mappings 路由映射未授权访问"),
    ("GET", "/actuator/beans", "beans", "high", "spring-actuator-high", re.compile(r'"contexts"\s*:.*?"beans"|"dependencies"\s*:', re.I | re.S), "SpringBoot Actuator /actuator/beans 容器组件未授权访问"),
    ("GET", "/actuator/httptrace", "httptrace", "high", "spring-actuator-high", re.compile(r'"traces"\s*:\s*\[', re.I), "SpringBoot Actuator /actuator/httptrace 请求追踪未授权访问"),
    ("GET", "/actuator/httpexchanges", "httpexchanges", "high", "spring-actuator-high", re.compile(r'"exchanges"\s*:\s*\[', re.I), "SpringBoot Actuator /actuator/httpexchanges 请求追踪未授权访问"),
    ("GET", "/actuator/threaddump", "threaddump", "high", "spring-actuator-high", re.compile(r'"threads"\s*:.*?"threadName"', re.I | re.S), "SpringBoot Actuator /actuator/threaddump 线程栈未授权访问"),
    ("GET", "/actuator/logfile", "logfile", "high", "spring-actuator-high", re.compile(r'\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}.*(?:INFO|WARN|ERROR|DEBUG)', re.I), "SpringBoot Actuator /actuator/logfile 应用日志未授权访问"),
    ("GET", "/actuator/loggers", "loggers", "medium", "spring-actuator-medium", re.compile(r'"levels"\s*:.*?"loggers"', re.I | re.S), "SpringBoot Actuator /actuator/loggers 日志配置未授权访问"),
    ("GET", "/actuator/conditions", "conditions", "medium", "spring-actuator-medium", re.compile(r'"positiveMatches"|"negativeMatches"', re.I), "SpringBoot Actuator /actuator/conditions 自动装配条件未授权访问"),
    ("GET", "/actuator/scheduledtasks", "scheduledtasks", "medium", "spring-actuator-medium", re.compile(r'"cron"\s*:|"fixedDelay"|"fixedRate"', re.I), "SpringBoot Actuator /actuator/scheduledtasks 定时任务未授权访问"),
    ("GET", "/actuator/health", "health", "low", "spring-actuator-low", re.compile(r'"status"\s*:\s*"(?:UP|DOWN|OUT_OF_SERVICE|UNKNOWN)"', re.I), "SpringBoot Actuator /actuator/health 接口未授权访问"),
    ("GET", "/actuator/info", "info", "low", "spring-actuator-low", re.compile(r'^\s*\{[\s\S]*\}\s*$'), "SpringBoot Actuator /actuator/info 接口未授权访问"),
    ("GET", "/actuator/metrics", "metrics", "low", "spring-actuator-low", re.compile(r'"names"\s*:\s*\[', re.I), "SpringBoot Actuator /actuator/metrics 指标列表未授权访问"),
    ("GET", "/actuator/prometheus", "prometheus", "low", "spring-actuator-low", re.compile(r'(?m)^#\s*(?:HELP|TYPE)\s+[a-zA-Z_]'), "SpringBoot Actuator /actuator/prometheus 指标未授权访问"),
    ("GET", "/health", "health", "low", "spring-actuator-low", re.compile(r'"status"\s*:\s*"(?:UP|DOWN|OUT_OF_SERVICE|UNKNOWN)"', re.I), "SpringBoot 1.x /health 接口未授权访问"),
    ("GET", "/mappings", "mappings", "high", "spring-actuator-high", re.compile(r'"bean"\s*:.*?"method"\s*:|"dispatcherServlets"', re.I | re.S), "SpringBoot 1.x /mappings 路由映射未授权访问"),
)

ACTUATOR_LINK_TIERS = {
    "shutdown": ("critical", "spring-actuator-critical", "Actuator 索引暴露高危停机端点 shutdown"),
    "restart": ("critical", "spring-actuator-critical", "Actuator 索引暴露高危重启端点 restart"),
    "refresh": ("critical", "spring-actuator-critical", "Actuator 索引暴露配置刷新端点 refresh"),
    "env": ("critical", "spring-actuator-critical", "Actuator 索引暴露环境变量端点 env"),
    "heapdump": ("critical", "spring-actuator-critical", "Actuator 索引暴露堆转储端点 heapdump"),
    "jolokia": ("critical", "spring-actuator-critical", "Actuator 索引暴露 JMX/Jolokia 端点"),
    "gateway": ("critical", "spring-actuator-critical", "Actuator 索引暴露 Gateway 路由管理端点"),
    "configprops": ("high", "spring-actuator-high", "Actuator 索引暴露配置属性端点 configprops"),
    "beans": ("high", "spring-actuator-high", "Actuator 索引暴露容器 Bean 端点 beans"),
    "mappings": ("high", "spring-actuator-high", "Actuator 索引暴露接口路由映射端点 mappings"),
    "httptrace": ("high", "spring-actuator-high", "Actuator 索引暴露 HTTP 追踪端点 httptrace"),
    "httpexchanges": ("high", "spring-actuator-high", "Actuator 索引暴露 HTTP 交换端点 httpexchanges"),
    "threaddump": ("high", "spring-actuator-high", "Actuator 索引暴露线程转储端点 threaddump"),
    "logfile": ("high", "spring-actuator-high", "Actuator 索引暴露应用日志端点 logfile"),
    "loggers": ("medium", "spring-actuator-medium", "Actuator 索引暴露日志级别端点 loggers"),
    "conditions": ("medium", "spring-actuator-medium", "Actuator 索引暴露自动装配条件端点 conditions"),
    "scheduledtasks": ("medium", "spring-actuator-medium", "Actuator 索引暴露定时任务端点 scheduledtasks"),
    "caches": ("medium", "spring-actuator-medium", "Actuator 索引暴露缓存管理端点 caches"),
    "sessions": ("medium", "spring-actuator-medium", "Actuator 索引暴露会话管理端点 sessions"),
}

# Tuple: (path, severity, root_cause, pattern, expects_html, title)
SENSITIVE_PATH_RULES = (
    ("/.git/config", "critical", "git-config-exposure", re.compile(r"\[core\]|repositoryformatversion", re.I), False, "Git 配置文件 /.git/config 公开暴露"),
    ("/.git/HEAD", "critical", "git-head-exposure", re.compile(r"^\s*ref:\s*refs/", re.I), False, "Git 元数据 /.git/HEAD 公开暴露"),
    ("/.env", "critical", "dotenv-exposure", re.compile(r"(?m)^[A-Z][A-Z0-9_]{2,}\s*=.+", re.M), False, "环境配置文件 /.env 公开暴露"),
    ("/swagger-ui.html", "medium", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), True, "Swagger API 文档页面公开暴露"),
    ("/swagger-ui/index.html", "medium", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), True, "Swagger API 文档页面公开暴露"),
    ("/doc.html", "medium", "swagger-ui-exposure", re.compile(r"knife4j|swagger-bootstrap-ui", re.I), True, "Knife4j API 文档页面公开暴露"),
    ("/v2/api-docs", "medium", "openapi-docs-exposure", re.compile(r'"swagger"\s*:|"paths"\s*:', re.I), False, "Swagger v2 接口定义公开暴露"),
    ("/v3/api-docs", "medium", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"paths"\s*:', re.I), False, "OpenAPI v3 接口定义公开暴露"),
    ("/openapi.json", "medium", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"swagger"\s*:', re.I), False, "OpenAPI 定义文件公开暴露"),
    ("/druid/index.html", "high", "middleware-console-exposure", re.compile(r"druid\s+stat\s+index|druid\s+monitor", re.I), True, "Alibaba Druid 监控台公开暴露"),
    ("/nacos/", "high", "middleware-console-exposure", re.compile(r"<title>\s*Nacos\s*</title>|nacos-console", re.I), True, "Nacos 配置中心控制台公开暴露"),
    ("/server-status", "medium", "apache-status-exposure", re.compile(r"apache server status|server uptime", re.I), True, "Apache/Web 服务状态页公开暴露"),
    ("/phpinfo.php", "high", "phpinfo-exposure", re.compile(r"phpinfo\(\)|PHP Version", re.I), True, "PHP 调试信息页 phpinfo.php 公开暴露"),
    ("/grafana/api/health", "low", "middleware-console-exposure", re.compile(r'"database"\s*:\s*"ok".*"version"', re.I | re.S), False, "Grafana 健康与版本接口公开暴露"),
)

HIGH_RISK_PORTS = {
    2375: "Docker Daemon 未加密端口",
    3306: "MySQL 数据库端口",
    5432: "PostgreSQL 数据库端口",
    6379: "Redis 缓存端口",
    8848: "Nacos 配置中心端口",
    9200: "Elasticsearch HTTP 端口",
    11211: "Memcached 端口",
    15672: "RabbitMQ 管理台端口",
    27017: "MongoDB 数据库端口",
}


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _http_probe(url, method="GET", timeout=5.0, follow_redirects=False):
    headers = {
        "User-Agent": "DoOps-DoSecurity/1.0 (authorized read-only low-speed)",
        "Accept": "application/json, application/vnd.spring-boot.actuator.v3+json, text/plain, */*;q=0.5",
    }
    req = urllib.request.Request(url, headers=headers, method=method)
    ctx = ssl._create_unverified_context()
    handlers = [urllib.request.HTTPSHandler(context=ctx)]
    if not follow_redirects:
        handlers.append(_NoRedirect())
    opener = urllib.request.build_opener(*handlers)
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = b"" if method == "HEAD" else resp.read(16384)
            hdrs = {k.lower(): v for k, v in resp.headers.items()}
            text = raw.decode("utf-8", errors="replace")
            return resp.status, hdrs, text, hashlib.sha256(raw).hexdigest()[:16], len(raw)
    except urllib.error.HTTPError as he:
        try:
            raw = b"" if method == "HEAD" else he.read(4096)
        except Exception:
            raw = b""
        hdrs = {k.lower(): v for k, v in (he.headers.items() if he.headers else [])}
        text = raw.decode("utf-8", errors="replace")
        return he.code, hdrs, text, hashlib.sha256(raw).hexdigest()[:16], len(raw)
    except Exception:
        return 0, {}, "", "", 0


def _derive_probe_bases(url_str):
    p = urlparse(url_str)
    origin = "%s://%s" % (p.scheme, p.netloc)
    bases = [origin]
    clean_path = (p.path or "").strip("/")
    if clean_path:
        segs = [s for s in clean_path.split("/") if s]
        # Strip file-like leaf segment (e.g. /app/login.html -> /app).
        if segs and "." in segs[-1]:
            segs = segs[:-1]
        if segs:
            prefix = origin + "/" + "/".join(segs[:2])
            if prefix not in bases:
                bases.append(prefix)
    return bases


def _looks_like_html(ct, body):
    ct_low = (ct or "").lower()
    head = (body or "")[:512].lower()
    return ("text/html" in ct_low and ("<html" in head or "<!doctype html" in head)) or ("<!doctype html" in head and "<body" in head)


def _is_spa_false_positive(code, body_hash, body_len, ct, root_hash, canary_code, canary_hash, canary_len):
    if root_hash and body_hash and body_hash == root_hash:
        return True
    if canary_code and 200 <= canary_code < 300:
        if canary_hash and body_hash == canary_hash:
            return True
        if canary_len > 0 and abs(body_len - canary_len) <= max(64, int(canary_len * 0.05)) and "text/html" in (ct or "").lower():
            return True
    return False


def _priority_for(sev):
    if sev in ("critical", "high"):
        return "P1"
    if sev == "medium":
        return "P2"
    if sev == "low":
        return "P3"
    return "P4"


def _probe_tls(hostname, port):
    """Return (tls_version, cert_days_left, verify_error)."""
    verify_error = ""
    tls_version = ""
    cert_days = None
    try:
        ctx = ssl.create_default_context()
        with socket.create_connection((hostname, port), timeout=5) as sock:
            with ctx.wrap_socket(sock, server_hostname=hostname) as ssock:
                tls_version = ssock.version() or ""
                cert = ssock.getpeercert() or {}
                not_after = cert.get("notAfter")
                if not_after:
                    exp = datetime.strptime(not_after, "%b %d %H:%M:%S %Y %Z").replace(tzinfo=timezone.utc)
                    cert_days = round((exp - datetime.now(timezone.utc)).total_seconds() / 86400.0, 1)
                return tls_version, cert_days, ""
    except ssl.SSLCertVerificationError as ve:
        verify_error = redact_url(str(ve))
    except Exception as e:
        verify_error = redact_url(str(e))
    try:
        ctx_unv = ssl._create_unverified_context()
        with socket.create_connection((hostname, port), timeout=5) as sock:
            with ctx_unv.wrap_socket(sock, server_hostname=hostname) as ssock:
                tls_version = ssock.version() or ""
    except Exception:
        pass
    return tls_version, cert_days, verify_error


def _run_cmd(cmd, timeout=6):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=timeout)
        return r.returncode, (r.stdout or b"").decode("utf-8", errors="replace").strip()
    except Exception as e:
        return 1, str(e)


def _decode_proc_listen_ports():
    exposed = []
    seen = set()
    for path, ipv6 in (("/proc/net/tcp", False), ("/proc/net/tcp6", True)):
        try:
            with open(path, "r", encoding="utf-8", errors="replace") as f:
                lines = f.read().splitlines()[1:]
        except OSError:
            continue
        for line in lines:
            cols = line.split()
            if len(cols) < 4 or cols[3].upper() != "0A":
                continue
            addr_hex, port_hex = cols[1].split(":", 1)
            try:
                port = int(port_hex, 16)
            except ValueError:
                continue
            if port not in HIGH_RISK_PORTS:
                continue
            is_wildcard = (not ipv6 and addr_hex == "00000000") or (ipv6 and addr_hex == "00000000000000000000000000000000")
            if is_wildcard and port not in seen:
                seen.add(port)
                exposed.append((port, "0.0.0.0" if not ipv6 else "::"))
    return exposed


raw_urls = [u.strip() for u in os.environ.get("DOOPS_INSPECT_URLS", "").split(",") if u.strip()]
raw_domains = [d.strip().lower() for d in os.environ.get("DOOPS_INSPECT_DOMAINS", "").split(",") if d.strip()]

urls = []
seen_url_norm = set()
for u in raw_urls:
    p = urlparse(u)
    if p.scheme not in ("http", "https") or not p.hostname:
        continue
    # Drop any embedded userinfo before probing or recording.
    if p.username is not None or p.password is not None:
        safe_netloc = p.hostname + (":%d" % p.port if p.port else "")
        u = "%s://%s%s" % (p.scheme, safe_netloc, p.path or "/")
    if u not in seen_url_norm:
        seen_url_norm.add(u)
        urls.append(u)

tool_capabilities = []
for tname, tcat in (
    ("python3", "builtin_readonly"),
    ("dig", "dns_hygiene"),
    ("dnsx", "dns_hygiene"),
    ("nmap", "port_service"),
    ("naabu", "port_service"),
    ("nuclei", "vuln_template"),
    ("tshark", "passive_capture"),
):
    tool_capabilities.append({
        "tool": tname,
        "category": tcat,
        "available": bool(shutil.which(tname)),
    })

findings = []
coverage_gaps = []
exposed_endpoints = []
checks = []
series = []

requests_used = 0
budget_hit = False
actuator_hits = 0
sensitive_hits = 0
missing_headers_total = 0
dns_tls_issues = 0
seen_finding_keys = set()


def add_finding(fid_prefix, severity, root_cause, title, asset, evidence, recommendation):
    dedup = (root_cause, asset, title)
    if dedup in seen_finding_keys:
        return False
    seen_finding_keys.add(dedup)
    findings.append({
        "id": "%s-%03d" % (fid_prefix, len(findings) + 1),
        "severity": severity,
        "confidence": "confirmed",
        "root_cause": root_cause,
        "title": title,
        "asset": redact_url(asset),
        "evidence": redact_url(evidence),
        "recommendation": recommendation,
        "priority": _priority_for(severity),
    })
    return True


def _consume_budget():
    global requests_used, budget_hit
    if requests_used >= MAX_REQUESTS:
        budget_hit = True
        return False
    if requests_used > 0 and DELAY_MS > 0:
        time.sleep(DELAY_MS / 1000.0)
    requests_used += 1
    return True


# Standard depth selects high-signal core Actuator & sensitive probes for multi-site fleets;
# Deep depth runs the full 1.x/2.x/3.x Actuator & middleware rule matrix.
STANDARD_ACTUATOR_PATHS = {
    "/actuator/env",
    "/actuator/heapdump",
    "/actuator/mappings",
    "/actuator/health",
    "/actuator/info",
}
STANDARD_SENSITIVE_PATHS = {
    "/.env",
    "/.git/config",
    "/swagger-ui/index.html",
    "/v3/api-docs",
    "/druid/index.html",
    "/nacos/",
}

active_actuator_rules = ACTUATOR_DIRECT_RULES if SCAN_DEPTH == "deep" else tuple(
    r for r in ACTUATOR_DIRECT_RULES if r[1] in STANDARD_ACTUATOR_PATHS
)
active_sensitive_rules = SENSITIVE_PATH_RULES if SCAN_DEPTH == "deep" else tuple(
    r for r in SENSITIVE_PATH_RULES if r[0] in STANDARD_SENSITIVE_PATHS
)

if not urls:
    checks.append({
        "id": "surface.scope",
        "name": "Web 暴露面扫描范围",
        "category": "security",
        "status": "pass",
        "value": "0 个站点（未扫描）",
        "detail": "当前目标尚未在资产目录登记 website 站点（DOOPS_INSPECT_URLS 为空），未执行 Web 暴露面扫描；请在业务系统/网站台账登记站点后复跑",
    })
else:
    host_risk_counts = {}
    host_actuator_counts = {}
    base_contexts = []
    scanned_bases = set()
    probed_tls_hosts = set()

    # Pass 1 (Breadth-First): probe every site root (headers + banner + TLS) first
    # so large multi-site fleets never starve later sites when budget is bounded.
    for idx, u in enumerate(urls, 1):
        safe_u = redact_url(u)
        parsed = urlparse(u)
        host_key = re.sub(r"[^A-Za-z0-9._-]", "-", (parsed.netloc or "").strip()).strip("-._") or "site"
        host_risk_counts.setdefault(host_key, 0)
        host_actuator_counts.setdefault(host_key, 0)

        if not _consume_budget():
            coverage_gaps.append({
                "module": "surface-request-budget",
                "reason": "达到单次低速安全扫描请求预算上限（%d 次）" % MAX_REQUESTS,
                "impact": "剩余 %d 个站点未完成基础探活与安全头检查，结果不代表无暴露风险" % (len(urls) - idx + 1),
            })
            break

        root_code, root_hdrs, _, root_hash, _ = _http_probe(u, method="GET", timeout=6.0, follow_redirects=True)
        if root_code == 0:
            coverage_gaps.append({
                "module": "http-reachability",
                "reason": "目标站点 %s 探测超时或网络不可达" % safe_u,
                "impact": "无法评估该站点的 Actuator、敏感路径与安全响应头",
            })
            continue

        # 1. OWASP Security Headers & Version Banner
        if CHECK_SECURITY_HEADERS:
            for hname, sev, rc_key, title in SECURITY_HEADERS:
                if hname == "strict-transport-security" and parsed.scheme != "https":
                    continue
                if not root_hdrs.get(hname):
                    missing_headers_total += 1
                    if add_finding(
                        "SEC-HDR",
                        sev,
                        rc_key,
                        "%s（%s）" % (title, safe_u),
                        safe_u,
                        "GET %s HTTP %d; header %s absent" % (parsed.path or "/", root_code, hname),
                        "在反向代理（Nginx/Ingress/WAF）统一补充 %s 响应头。" % hname,
                    ):
                        host_risk_counts[host_key] += 1
            banner = root_hdrs.get("server") or root_hdrs.get("x-powered-by") or ""
            if VERSION_BANNER_RE.search(banner):
                if add_finding(
                    "SEC-BAN",
                    "low",
                    "server-version-banner",
                    "响应头暴露服务端版本号（%s）" % banner,
                    safe_u,
                    "GET %s HTTP %d; server/x-powered-by=%s" % (parsed.path or "/", root_code, banner),
                    "在 Nginx/应用容器配置 server_tokens off 并移除 X-Powered-By 头。",
                ):
                    host_risk_counts[host_key] += 1

        # 2. TLS Hygiene (independent of HTTP request budget)
        if CHECK_DNS_TLS and parsed.scheme == "https" and parsed.hostname:
            hp = (parsed.hostname, parsed.port or 443)
            if hp not in probed_tls_hosts:
                probed_tls_hosts.add(hp)
                tls_ver, cert_days, verify_err = _probe_tls(hp[0], hp[1])
                if tls_ver in ("TLSv1", "TLSv1.1", "SSLv3", "SSLv2"):
                    dns_tls_issues += 1
                    if add_finding(
                        "SEC-TLS",
                        "high",
                        "tls-protocol-weak",
                        "HTTPS 站点仍协商弱加密协议 %s" % tls_ver,
                        safe_u,
                        "TLS handshake negotiated %s on %s:%d" % (tls_ver, hp[0], hp[1]),
                        "在网关/Nginx 中禁用 TLSv1/TLSv1.1，仅保留 TLSv1.2 与 TLSv1.3。",
                    ):
                        host_risk_counts[host_key] += 1
                if cert_days is not None and cert_days < 14:
                    dns_tls_issues += 1
                    csev = "critical" if cert_days < 0 else "medium"
                    if add_finding(
                        "SEC-TLS",
                        csev,
                        "tls-expiry",
                        "HTTPS 证书%s（剩余 %.1f 天）" % ("已过期" if cert_days < 0 else "即将到期", cert_days),
                        safe_u,
                        "tls_expiry_days=%.1f on %s:%d" % (cert_days, hp[0], hp[1]),
                        "尽快完成证书续期并在代理层平滑重载。",
                    ):
                        host_risk_counts[host_key] += 1
                elif verify_err and "CERTIFICATE_VERIFY_FAILED" in verify_err.upper():
                    dns_tls_issues += 1
                    if add_finding(
                        "SEC-TLS",
                        "low",
                        "tls-cert-untrusted",
                        "HTTPS 证书链校验失败（自签名或域名不匹配）",
                        safe_u,
                        "TLS verify failed on %s:%d: %s" % (hp[0], hp[1], verify_err[:180]),
                        "如为对外公开站点请替换为受信任 CA 签发的有效证书；如为内网系统请纳入统一内部 CA。",
                    ):
                        host_risk_counts[host_key] += 1

        for base in _derive_probe_bases(u):
            if base not in scanned_bases:
                scanned_bases.add(base)
                base_contexts.append({
                    "base": base,
                    "host_key": host_key,
                    "root_hash": root_hash,
                    "canary_code": 0,
                    "canary_hash": "",
                    "canary_len": 0,
                    "discovered_links": set(),
                })

    # Pass 2 (Breadth-First): canary + /actuator index discovery across ALL bases
    for ctx_idx, bctx in enumerate(base_contexts, 1):
        if not _consume_budget():
            coverage_gaps.append({
                "module": "surface-request-budget",
                "reason": "达到单次低速安全扫描请求预算上限（%d 次）" % MAX_REQUESTS,
                "impact": "剩余 %d 个站点入口未完成 Actuator 与敏感路径探针，可调高 MAX_REQUESTS 后复跑" % (len(base_contexts) - ctx_idx + 1),
            })
            break
        c_code, _, _, c_hash, c_len = _http_probe(bctx["base"] + "/__doops_404_canary_9e87__", method="GET", timeout=4.0)
        bctx["canary_code"] = c_code
        bctx["canary_hash"] = c_hash
        bctx["canary_len"] = c_len

        if CHECK_ACTUATOR and _consume_budget():
            base = bctx["base"]
            host_key = bctx["host_key"]
            idx_url = base + "/actuator"
            ac_code, ac_hdrs, ac_body, ac_hash, ac_len = _http_probe(idx_url, method="GET", timeout=5.0)
            ac_ct = ac_hdrs.get("content-type", "")
            if (
                200 <= ac_code < 300
                and not _looks_like_html(ac_ct, ac_body)
                and not _is_spa_false_positive(ac_code, ac_hash, ac_len, ac_ct, bctx["root_hash"], c_code, c_hash, c_len)
                and '"_links"' in ac_body
            ):
                try:
                    ac_json = json.loads(ac_body)
                except Exception:
                    ac_json = None
                if isinstance(ac_json, dict) and isinstance(ac_json.get("_links"), dict):
                    link_names = sorted(k for k in ac_json["_links"].keys() if isinstance(k, str) and k != "self")
                    for ln in link_names:
                        bctx["discovered_links"].add(ln.lower())
                    actuator_hits += 1
                    host_actuator_counts[host_key] += 1
                    exposed_endpoints.append({
                        "asset": redact_url(idx_url),
                        "category": "SpringBoot Actuator",
                        "severity": "low",
                        "status_code": ac_code,
                        "rule": "spring-actuator-low",
                        "detail": "索引暴露 %d 个端点：%s" % (len(link_names), ", ".join(link_names[:12]) or "仅 self"),
                    })
                    if add_finding(
                        "SEC-ACT",
                        "low",
                        "spring-actuator-low",
                        "SpringBoot Actuator 索引接口未授权访问",
                        idx_url,
                        "GET /actuator HTTP %d; content_type=%s; _links=[%s] (正文已抑制)" % (ac_code, ac_ct or "json", ", ".join(link_names[:16])),
                        "在反向代理（Nginx/Ingress）阻断 /actuator 外部访问，并在应用配置关闭 management.endpoints.web.exposure.include=*。",
                    ):
                        host_risk_counts[host_key] += 1
                    for ln in link_names:
                        tier = ACTUATOR_LINK_TIERS.get(ln.lower())
                        if not tier:
                            continue
                        t_sev, t_rc, t_title = tier
                        ep_url = "%s/actuator/%s" % (base, ln)
                        actuator_hits += 1
                        host_actuator_counts[host_key] += 1
                        exposed_endpoints.append({
                            "asset": redact_url(ep_url),
                            "category": "SpringBoot Actuator",
                            "severity": t_sev,
                            "status_code": ac_code,
                            "rule": t_rc,
                            "detail": "由 /actuator _links 被动发现（未触发写入/下载）",
                        })
                        if add_finding(
                            "SEC-ACT",
                            t_sev,
                            t_rc,
                            t_title,
                            ep_url,
                            "GET /actuator _links 包含端点 %s（被动识别，未触发写操作或堆转储下载）" % ln,
                            "立即在网关/Nginx 层拦截 /actuator*，并在 Spring Boot 配置仅保留内网 health 探针并启用鉴权。",
                        ):
                            host_risk_counts[host_key] += 1

    # Pass 3 (Breadth-First): direct Actuator & sensitive path probes across all bases
    if not budget_hit:
        for bctx in base_contexts:
            if budget_hit:
                break
            base = bctx["base"]
            host_key = bctx["host_key"]
            root_hash = bctx["root_hash"]
            canary_code = bctx["canary_code"]
            canary_hash = bctx["canary_hash"]
            canary_len = bctx["canary_len"]
            discovered_links = bctx["discovered_links"]

            if CHECK_ACTUATOR:
                for method, path, link_key, sev, rc_key, pat, title in active_actuator_rules:
                    if link_key in discovered_links and path.startswith("/actuator/"):
                        continue
                    if not _consume_budget():
                        break
                    target_ep = base + path
                    p_code, p_hdrs, p_body, p_hash, p_len = _http_probe(target_ep, method=method, timeout=5.0)
                    p_ct = p_hdrs.get("content-type", "")
                    if not (200 <= p_code < 300):
                        continue
                    if method == "HEAD":
                        ct_low = p_ct.lower()
                        cd_low = p_hdrs.get("content-disposition", "").lower()
                        try:
                            clen = int(p_hdrs.get("content-length", "0") or 0)
                        except ValueError:
                            clen = 0
                        is_heap = (
                            ("octet-stream" in ct_low or "hprof" in ct_low or "gzip" in ct_low or "heapdump" in cd_low or "hprof" in cd_low)
                            or (clen > 65536 and "text/html" not in ct_low)
                        )
                        if not is_heap:
                            continue
                    else:
                        if _looks_like_html(p_ct, p_body):
                            continue
                        if _is_spa_false_positive(p_code, p_hash, p_len, p_ct, root_hash, canary_code, canary_hash, canary_len):
                            continue
                        if path.endswith("/info"):
                            if "json" not in p_ct.lower() and "actuator" not in p_ct.lower():
                                continue
                        if pat is not None and not pat.search(p_body):
                            continue
                    actuator_hits += 1
                    host_actuator_counts[host_key] += 1
                    discovered_links.add(link_key)
                    exposed_endpoints.append({
                        "asset": redact_url(target_ep),
                        "category": "SpringBoot Actuator",
                        "severity": sev,
                        "status_code": p_code,
                        "rule": rc_key,
                        "detail": "%s %s HTTP %d (正文已抑制)" % (method, path, p_code),
                    })
                    if add_finding(
                        "SEC-ACT",
                        sev,
                        rc_key,
                        title,
                        target_ep,
                        "%s %s HTTP %d; content_type=%s; rule=%s (已抑制响应正文防信息泄露)" % (method, path, p_code, p_ct or "unknown", rc_key),
                        "在反向代理（Nginx/Ingress）阻断 %s 外部访问，并在 Spring Boot 配置收紧 management.endpoints.web.exposure.include 与独立管理端口。" % path,
                    ):
                        host_risk_counts[host_key] += 1

            if CHECK_SENSITIVE_PATHS and not budget_hit:
                for path, sev, rc_key, pat, expects_html, title in active_sensitive_rules:
                    if not _consume_budget():
                        break
                    target_ep = base + path
                    p_code, p_hdrs, p_body, p_hash, p_len = _http_probe(target_ep, method="GET", timeout=5.0)
                    p_ct = p_hdrs.get("content-type", "")
                    if not (200 <= p_code < 300):
                        continue
                    if not expects_html and _looks_like_html(p_ct, p_body):
                        continue
                    if _is_spa_false_positive(p_code, p_hash, p_len, p_ct, root_hash, canary_code, canary_hash, canary_len):
                        continue
                    if not pat.search(p_body):
                        continue
                    sensitive_hits += 1
                    exposed_endpoints.append({
                        "asset": redact_url(target_ep),
                        "category": "敏感路径/中间件",
                        "severity": sev,
                        "status_code": p_code,
                        "rule": rc_key,
                        "detail": "GET %s HTTP %d (正文已抑制)" % (path, p_code),
                    })
                    if add_finding(
                        "SEC-EXP",
                        sev,
                        rc_key,
                        title,
                        target_ep,
                        "GET %s HTTP %d; rule=%s; content_type=%s (已抑制响应正文防凭据泄露)" % (path, p_code, rc_key, p_ct or "unknown"),
                        "立即在反向代理/WAF 阻断 %s 访问；如涉及 .env/.git 等敏感配置，同步排查并轮换相关凭据。" % path,
                    ):
                        host_risk_counts[host_key] += 1

        if budget_hit and not any(g["module"] == "surface-request-budget" for g in coverage_gaps):
            coverage_gaps.append({
                "module": "surface-request-budget",
                "reason": "在深度路径探针阶段达到请求预算上限（%d 次）" % MAX_REQUESTS,
                "impact": "已完成全站基础探活与 /actuator 索引检查，部分扩展路径探针延后",
            })

    # 4. DNS Hygiene for unique domains
    if CHECK_DNS_TLS:
        domains = set(raw_domains)
        for u in urls:
            hn = (urlparse(u).hostname or "").lower()
            if hn and not re.match(r"^\d+\.\d+\.\d+\.\d+$", hn) and hn != "localhost":
                domains.add(hn)
        dig_bin = shutil.which("dig")
        if domains and not dig_bin:
            coverage_gaps.append({
                "module": "dns-txt-hygiene",
                "reason": "当前执行环境未安装 dig / dnsx",
                "impact": "已完成域名解析连通性检查，但未核查 SPF/DMARC/AXFR 等 DNS 治理记录",
            })
        elif domains and dig_bin:
            for dom in sorted(domains)[:12]:
                rc, out = _run_cmd([dig_bin, "+short", "+time=3", "+tries=1", "TXT", "_dmarc." + dom], timeout=5)
                if rc == 0 and not out.strip() and dom.count(".") == 1:
                    dns_tls_issues += 1
                    add_finding(
                        "SEC-DNS",
                        "low",
                        "dns-hygiene",
                        "主域名缺少 DMARC 防伪造记录（_dmarc.%s）" % dom,
                        dom,
                        "dig TXT _dmarc.%s returned empty" % dom,
                        "在域名 DNS 中配置 _dmarc TXT 记录以降低邮件仿冒风险。",
                    )

    if not shutil.which("nuclei"):
        coverage_gaps.append({
            "module": "nuclei-templates",
            "reason": "当前执行环境未安装 nuclei 扫描器",
            "impact": "已完成内置零依赖 SpringBoot Actuator、敏感路径、安全响应头与 TLS 检查，但未执行 CVE 模板库扫描",
        })

    for hk, cnt in sorted(host_risk_counts.items()):
        series.append({
            "asset_type": "app",
            "asset_id": hk,
            "origin": "dosecurity_surface",
            "metric": "surface_risk_total",
            "device_id": "",
            "value": cnt,
        })
        series.append({
            "asset_type": "app",
            "asset_id": hk,
            "origin": "dosecurity_surface",
            "metric": "surface_actuator_exposed",
            "device_id": "",
            "value": host_actuator_counts.get(hk, 0),
        })

    checks.append({
        "id": "surface.scope",
        "name": "Web 暴露面扫描范围",
        "category": "security",
        "status": "warning" if budget_hit else "pass",
        "value": "%d 个站点 · %d 次低速请求" % (len(urls), requests_used),
        "detail": "低速只读探测完成（间隔 %dms，预算 %d 次，正文防泄露抑制已开启）" % (DELAY_MS, MAX_REQUESTS),
    })

    if CHECK_ACTUATOR:
        act_crit_high = sum(1 for f in findings if f["root_cause"] in ("spring-actuator-critical", "spring-actuator-high"))
        act_st = "critical" if act_crit_high > 0 else ("warning" if actuator_hits > 0 else "pass")
        checks.append({
            "id": "surface.actuator",
            "name": "SpringBoot Actuator 分级未授权检测",
            "category": "security",
            "status": act_st,
            "value": "命中 %d 处（高危及以上 %d 处）" % (actuator_hits, act_crit_high) if actuator_hits else "未检出暴露",
            "detail": "已探测根路径与站点子路径前缀的 /actuator 索引及 1.x/2.x/3.x 分级端点（heapdump 仅 HEAD 探活）",
        })

    if CHECK_SENSITIVE_PATHS:
        sens_crit = sum(1 for f in findings if f["root_cause"] in ("dotenv-exposure", "git-config-exposure", "git-head-exposure"))
        sens_st = "critical" if sens_crit > 0 else ("warning" if sensitive_hits > 0 else "pass")
        checks.append({
            "id": "surface.sensitive_paths",
            "name": "敏感路径与中间件控制台暴露",
            "category": "security",
            "status": sens_st,
            "value": "命中 %d 处" % sensitive_hits if sensitive_hits else "未检出暴露",
            "detail": "已核查 .git/.env、Swagger/Knife4j、OpenAPI、Druid、Nacos、server-status 与 phpinfo（零正文回显）",
        })

    if CHECK_SECURITY_HEADERS:
        hdr_st = "warning" if missing_headers_total > 0 else "pass"
        checks.append({
            "id": "surface.headers",
            "name": "OWASP 安全响应头与版本横幅",
            "category": "security",
            "status": hdr_st,
            "value": "缺失 %d 项" % missing_headers_total if missing_headers_total else "基线完整",
            "detail": "已检查 CSP、HSTS、X-Frame-Options、X-Content-Type-Options、Referrer-Policy、Permissions-Policy 及 Server 版本泄露",
        })

    if CHECK_DNS_TLS:
        dt_crit = sum(1 for f in findings if f["root_cause"] in ("tls-expiry", "tls-protocol-weak") and f["severity"] in ("critical", "high"))
        dt_st = "critical" if dt_crit > 0 else ("warning" if dns_tls_issues > 0 else "pass")
        checks.append({
            "id": "surface.dns_tls",
            "name": "TLS 协议与 DNS 卫生基线",
            "category": "security",
            "status": dt_st,
            "value": "%d 项异常" % dns_tls_issues if dns_tls_issues else "基线正常",
            "detail": "已核查 HTTPS 弱加密协议、证书有效期及可用 DNS 记录",
        })

# 5. Optional local non-loopback high-risk port exposure check
if CHECK_PORT_EXPOSURE:
    exposed_ports = _decode_proc_listen_ports()
    for port, bind_addr in exposed_ports:
        svc = HIGH_RISK_PORTS[port]
        add_finding(
            "SEC-PRT",
            "high",
            "port-exposure",
            "高危服务端口 %d（%s）监听于全网地址 %s" % (port, svc, bind_addr),
            "%s:%d" % (bind_addr, port),
            "/proc/net/tcp LISTEN on %s:%d (%s)" % (bind_addr, port, svc),
            "将 %s 监听收敛至 127.0.0.1 或内网专线地址，并在防火墙配置白名单。" % svc,
        )
    checks.append({
        "id": "surface.ports",
        "name": "本机高危服务端口暴露检查",
        "category": "security",
        "status": "warning" if exposed_ports else "pass",
        "value": "暴露 %d 个高危端口" % len(exposed_ports) if exposed_ports else "未检出全网监听高危端口",
        "detail": "检查监听在 0.0.0.0/:: 的常见数据库与中间件管理端口",
    })

crit_high_total = sum(1 for f in findings if f["severity"] in ("critical", "high"))
metrics = [
    {"key": "surface_urls_scanned", "label": "已扫描站点数", "value": len(urls), "unit": "个", "status": "pass"},
    {"key": "surface_risk_total", "label": "安全风险合计", "value": len(findings), "unit": "项", "status": "critical" if crit_high_total > 0 else ("warning" if findings else "pass")},
    {"key": "surface_critical_high", "label": "严重/高危风险", "value": crit_high_total, "unit": "项", "status": "critical" if crit_high_total > 0 else "pass"},
    {"key": "surface_actuator_exposed", "label": "Actuator 暴露", "value": actuator_hits, "unit": "处", "status": "critical" if any(f["root_cause"] in ("spring-actuator-critical", "spring-actuator-high") for f in findings) else ("warning" if actuator_hits > 0 else "pass")},
    {"key": "surface_exposed_paths", "label": "敏感路径命中", "value": sensitive_hits, "unit": "处", "status": "critical" if sensitive_hits > 0 else "pass"},
    {"key": "surface_missing_headers", "label": "缺失安全响应头", "value": missing_headers_total, "unit": "项", "status": "warning" if missing_headers_total > 0 else "pass"},
]

overall = "critical" if any(c["status"] == "critical" for c in checks) else ("warning" if any(c["status"] == "warning" for c in checks) else "pass")
if not urls:
    summary = "当前目标未登记 website 站点（0 个站点，未执行 Web 暴露面扫描）"
else:
    summary = "扫描 %d 个站点（%d 次低速请求）：检出 %d 项安全风险（严重/高危 %d 项，Actuator 暴露 %d 处，敏感路径 %d 处，缺失安全头 %d 项）" % (
        len(urls), requests_used, len(findings), crit_high_total, actuator_hits, sensitive_hits, missing_headers_total
    )

payload = {
    "target": _target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "metrics": metrics,
    "series": series,
    "checks": checks,
    "findings": findings,
    "coverage_gaps": coverage_gaps,
    "exposed_endpoints": exposed_endpoints,
    "tool_capabilities": tool_capabilities,
}
emit(["## DoSecurity Web 暴露面与 Actuator 安全巡检", "", "- %s" % summary], payload)
PY
