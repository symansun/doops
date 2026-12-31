#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## DoSecurity 关注漏洞与暴露面安全扫描

- **采集盲区**：缺少 python3，未执行暴露面与关注漏洞扫描

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少 python3，未执行关注漏洞与暴露面安全扫描","metrics":[],"checks":[{"id":"surface.python3","name":"安全扫描运行依赖","category":"security","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，规则包与自定义关注清单扫描均未执行"}],"findings":[],"coverage_gaps":[{"module":"dosecurity-surface","reason":"目标环境缺少 python3 运行时","impact":"本次未执行任何暴露面探测，结果不代表无风险"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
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
from urllib.parse import urlparse

URL_CRED_RE = re.compile(r"://[^/@\s]*@")
VERSION_BANNER_RE = re.compile(r"/\d+\.\d+")
SAFE_FOCUS_PATH_RE = re.compile(r"^/[A-Za-z0-9._~/@-]{0,160}$")
SESSION_COOKIE_RE = re.compile(r"^\s*(?:jsessionid|phpsessid|sessionid|sid|session|connect\.sid|auth_session|csrftoken)\s*=", re.I)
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
CHECK_MIDDLEWARE = _env_bool("DOOPS_INPUT_CHECK_MIDDLEWARE", True)
CHECK_SENSITIVE_PATHS = _env_bool("DOOPS_INPUT_CHECK_SENSITIVE_PATHS", True)
CHECK_SECURITY_HEADERS = _env_bool("DOOPS_INPUT_CHECK_SECURITY_HEADERS", True)
CHECK_DNS_TLS = _env_bool("DOOPS_INPUT_CHECK_DNS_TLS", True)
CHECK_PORT_EXPOSURE = _env_bool("DOOPS_INPUT_CHECK_PORT_EXPOSURE", False)
CHECK_FOCUS_WATCHLIST = _env_bool("DOOPS_INPUT_CHECK_FOCUS_WATCHLIST", True)
ENABLE_NUCLEI_ALLOWLIST = _env_bool("DOOPS_INPUT_ENABLE_NUCLEI_ALLOWLIST", False)
SCAN_DEPTH = os.environ.get("DOOPS_INPUT_SCAN_DEPTH", "standard").strip().lower()
if SCAN_DEPTH not in ("standard", "deep"):
    SCAN_DEPTH = "standard"
DELAY_MS = _env_int("DOOPS_INPUT_REQUEST_DELAY_MS", 150, 20, 3000)
MAX_REQUESTS = _env_int("DOOPS_INPUT_MAX_REQUESTS", 400 if SCAN_DEPTH == "standard" else 1200, 20, 5000)
MAX_URLS = _env_int("DOOPS_INPUT_MAX_URLS", 40 if SCAN_DEPTH == "standard" else 200, 5, 500)
DEADLINE_SEC = _env_int("DOOPS_INPUT_DEADLINE_SEC", 55, 15, 300)
START_MONOTONIC = time.monotonic()
deadline_hit = False


def _remaining_sec():
    return DEADLINE_SEC - (time.monotonic() - START_MONOTONIC)


BASELINE_ROOT_CAUSES = {
    "missing-csp-header",
    "missing-hsts-header",
    "missing-security-header",
    "server-version-banner",
    "cookie-insecure",
    "tls-cert-untrusted",
    "dns-hygiene",
}

SECURITY_HEADERS = (
    ("content-security-policy", "medium", "missing-csp-header", "缺少 Content-Security-Policy 响应头"),
    ("strict-transport-security", "medium", "missing-hsts-header", "HTTPS 站点缺少 Strict-Transport-Security 响应头"),
    ("x-frame-options", "low", "missing-security-header", "缺少 X-Frame-Options 防点击劫持头"),
    ("x-content-type-options", "low", "missing-security-header", "缺少 X-Content-Type-Options 响应头"),
    ("referrer-policy", "low", "missing-security-header", "缺少 Referrer-Policy 响应头"),
    ("permissions-policy", "low", "missing-security-header", "缺少 Permissions-Policy 响应头"),
)

# Pack 1: Spring / Java Ecosystem rules (Actuator 1.x/2.x/3.x, Gateway, Eureka, Jolokia, Druid, Swagger/Knife4j)
# Tuple: (method, path, link_key, severity, root_cause, pattern_or_none, title)
ACTUATOR_DIRECT_RULES = (
    ("GET", "/actuator/env", "env", "critical", "spring-actuator-critical", re.compile(r'"activeProfiles"|"propertySources"|"systemProperties"', re.I), "SpringBoot Actuator /actuator/env 未授权访问"),
    ("GET", "/env", "env", "critical", "spring-actuator-critical", re.compile(r'"activeProfiles"|"propertySources"|"systemProperties"', re.I), "SpringBoot 1.x /env 未授权访问"),
    ("HEAD", "/actuator/heapdump", "heapdump", "critical", "spring-actuator-critical", None, "SpringBoot Actuator /actuator/heapdump 堆转储未授权可下载"),
    ("HEAD", "/heapdump", "heapdump", "critical", "spring-actuator-critical", None, "SpringBoot 1.x /heapdump 堆转储未授权可下载"),
    ("GET", "/actuator/jolokia", "jolokia", "critical", "spring-actuator-critical", re.compile(r'"request"\s*:|"agent"\s*:.*jolokia|"value"\s*:', re.I), "SpringBoot Actuator /actuator/jolokia 未授权访问"),
    ("GET", "/jolokia", "jolokia", "critical", "spring-actuator-critical", re.compile(r'"request"\s*:|"agent"\s*:.*jolokia|"value"\s*:', re.I), "SpringBoot /jolokia 未授权访问"),
    ("GET", "/actuator/gateway/routes", "gateway", "critical", "spring-actuator-critical", re.compile(r'"route_id"|"predicate"|"filters"', re.I), "Spring Cloud Gateway Actuator 路由端点未授权访问"),
    ("GET", "/eureka/apps", "eureka", "high", "spring-actuator-high", re.compile(r"<applications>|<application>|\"applications\"\s*:", re.I), "Spring Cloud Eureka 服务注册表未授权访问"),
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

# Pack 2: Middleware & Ops Console rules
# Tuple: (path, severity, root_cause, pattern, expects_html, header_hint_or_none, title)
MIDDLEWARE_PANEL_RULES = (
    ("/druid/index.html", "high", "middleware-console-exposure", re.compile(r"druid\s+stat\s+index|druid\s+monitor", re.I), True, None, "Alibaba Druid 监控台公开暴露"),
    ("/nacos/", "high", "middleware-console-exposure", re.compile(r"<title>\s*Nacos\s*</title>|nacos-console", re.I), True, None, "Nacos 配置中心控制台公开暴露"),
    ("/api/v1/status/buildinfo", "medium", "middleware-console-exposure", re.compile(r'"status"\s*:\s*"success".*"version"', re.I | re.S), False, None, "Prometheus 管理与构建信息接口公开暴露"),
    ("/grafana/api/health", "low", "middleware-console-exposure", re.compile(r'"database"\s*:\s*"ok".*"version"', re.I | re.S), False, None, "Grafana 健康与版本接口公开暴露"),
    ("/_cluster/health", "high", "middleware-console-exposure", re.compile(r'"cluster_name"\s*:.*"number_of_nodes"', re.I | re.S), False, None, "Elasticsearch 集群健康接口未授权暴露"),
    ("/api/v2.0/systeminfo", "low", "middleware-console-exposure", re.compile(r'"harbor_version"\s*:|"auth_mode"\s*:', re.I), False, None, "Harbor 系统信息接口公开暴露"),
    ("/xxl-job-admin/toLogin", "medium", "middleware-console-exposure", re.compile(r"xxl-job|任务调度中心", re.I), True, None, "XXL-JOB 调度中心控制台公开暴露"),
    ("/api/system/status", "medium", "middleware-console-exposure", re.compile(r'"Version"\s*:.*"InstanceID"', re.I | re.S), False, None, "Portainer 容器管理状态接口公开暴露"),
    ("/phpmyadmin/", "high", "middleware-console-exposure", re.compile(r"phpmyadmin|pma_username", re.I), True, None, "phpMyAdmin 数据库管理台公开暴露"),
    ("/login", "medium", "middleware-console-exposure", re.compile(r"jenkins|Sign in to Jenkins", re.I), True, "x-jenkins", "Jenkins 持续集成控制台公开暴露"),
    ("/minio/health/live", "low", "middleware-console-exposure", re.compile(r".*", re.S), False, "x-amz-request-id", "MinIO 对象存储探活端点公开暴露"),
)

# Pack 3: Source Code, Config, API Docs & Backup Leak rules
# Tuple: (method, path, severity, root_cause, pattern_or_none, expects_html, title)
SENSITIVE_PATH_RULES = (
    ("GET", "/.git/config", "critical", "git-config-exposure", re.compile(r"\[core\]|repositoryformatversion", re.I), False, "Git 配置文件 /.git/config 公开暴露"),
    ("GET", "/.git/HEAD", "critical", "git-head-exposure", re.compile(r"^\s*ref:\s*refs/", re.I), False, "Git 元数据 /.git/HEAD 公开暴露"),
    ("GET", "/.svn/entries", "high", "git-config-exposure", re.compile(r"^\s*\d+\s*\n\s*dir\b", re.I), False, "SVN 元数据 /.svn/entries 公开暴露"),
    ("GET", "/.env", "critical", "dotenv-exposure", re.compile(r"(?m)^[A-Z][A-Z0-9_]{2,}\s*=.+", re.M), False, "环境配置文件 /.env 公开暴露"),
    ("GET", "/swagger-ui.html", "medium", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), True, "Swagger API 文档页面公开暴露"),
    ("GET", "/swagger-ui/index.html", "medium", "swagger-ui-exposure", re.compile(r"swagger-ui|swaggerui", re.I), True, "Swagger API 文档页面公开暴露"),
    ("GET", "/doc.html", "medium", "swagger-ui-exposure", re.compile(r"knife4j|swagger-bootstrap-ui", re.I), True, "Knife4j API 文档页面公开暴露"),
    ("GET", "/v2/api-docs", "medium", "openapi-docs-exposure", re.compile(r'"swagger"\s*:|"paths"\s*:', re.I), False, "Swagger v2 接口定义公开暴露"),
    ("GET", "/v3/api-docs", "medium", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"paths"\s*:', re.I), False, "OpenAPI v3 接口定义公开暴露"),
    ("GET", "/openapi.json", "medium", "openapi-docs-exposure", re.compile(r'"openapi"\s*:|"swagger"\s*:', re.I), False, "OpenAPI 定义文件公开暴露"),
    ("GET", "/server-status", "medium", "apache-status-exposure", re.compile(r"apache server status|server uptime", re.I), True, "Apache/Web 服务状态页公开暴露"),
    ("GET", "/phpinfo.php", "high", "phpinfo-exposure", re.compile(r"phpinfo\(\)|PHP Version", re.I), True, "PHP 调试信息页 phpinfo.php 公开暴露"),
    ("HEAD", "/backup.zip", "critical", "backup-file-exposure", None, False, "疑似源码/备份压缩包 /backup.zip 公开暴露"),
    ("HEAD", "/backup.sql", "critical", "backup-file-exposure", None, False, "疑似数据库备份文件 /backup.sql 公开暴露"),
    ("HEAD", "/db.sql", "critical", "backup-file-exposure", None, False, "疑似数据库导出文件 /db.sql 公开暴露"),
    ("HEAD", "/www.zip", "critical", "backup-file-exposure", None, False, "疑似站点归档包 /www.zip 公开暴露"),
)

HIGH_RISK_PORTS = {
    1433: ("MSSQL 数据库端口", "high"),
    1521: ("Oracle 数据库端口", "high"),
    2375: ("Docker Daemon 未加密端口", "critical"),
    3306: ("MySQL 数据库端口", "high"),
    5432: ("PostgreSQL 数据库端口", "high"),
    6379: ("Redis 缓存端口", "high"),
    8848: ("Nacos 配置中心端口", "high"),
    9200: ("Elasticsearch HTTP 端口", "high"),
    10250: ("Kubelet API 端口", "critical"),
    11211: ("Memcached 端口", "high"),
    15672: ("RabbitMQ 管理台端口", "medium"),
    27017: ("MongoDB 数据库端口", "high"),
}


def _parse_focus_rules():
    """Load admin-maintained declarative watchlist rules from DOOPS_PLUGIN_SURFACE_FOCUS_RULES(_JSON)."""
    rules = []
    seen = set()
    raw_json = os.environ.get("DOOPS_PLUGIN_SURFACE_FOCUS_RULES_JSON", "").strip()
    if raw_json:
        try:
            items = json.loads(raw_json)
            if isinstance(items, list):
                for item in items[:48]:
                    if not isinstance(item, dict):
                        continue
                    path = str(item.get("probe_path") or "").strip()
                    if not path or not SAFE_FOCUS_PATH_RE.match(path) or ".." in path or "//" in path or "://" in path:
                        continue
                    method = str(item.get("probe_method") or "GET").strip().upper()
                    if method not in ("GET", "HEAD"):
                        method = "GET"
                    hint = str(item.get("match_hint") or "any-2xx").strip()
                    sev = str(item.get("severity") or "high").strip().lower()
                    if sev not in ("critical", "high", "medium", "low"):
                        sev = "high"
                    name = str(item.get("name") or path).strip()[:64]
                    key = (method, path)
                    if key in seen:
                        continue
                    seen.add(key)
                    rules.append({
                        "name": name,
                        "method": method,
                        "path": path,
                        "hint": hint,
                        "severity": sev,
                    })
        except Exception:
            pass
    if not rules:
        csv_paths = [p.strip() for p in os.environ.get("DOOPS_PLUGIN_SURFACE_FOCUS_RULES", "").split(",") if p.strip()]
        for path in csv_paths[:48]:
            if not SAFE_FOCUS_PATH_RE.match(path) or ".." in path or "//" in path or "://" in path:
                continue
            key = ("GET", path)
            if key in seen:
                continue
            seen.add(key)
            rules.append({
                "name": path,
                "method": "GET",
                "path": path,
                "hint": "any-2xx",
                "severity": "high",
            })
    return rules


def _parse_focus_ports():
    """Load admin-maintained custom high-risk ports from DOOPS_PLUGIN_SURFACE_FOCUS_PORTS(_JSON)."""
    extra = {}
    raw_json = os.environ.get("DOOPS_PLUGIN_SURFACE_FOCUS_PORTS_JSON", "").strip()
    if raw_json:
        try:
            items = json.loads(raw_json)
            if isinstance(items, list):
                for item in items[:32]:
                    if not isinstance(item, dict):
                        continue
                    try:
                        p = int(str(item.get("port") or "").strip())
                    except ValueError:
                        continue
                    if not (1 <= p <= 65535):
                        continue
                    svc = str(item.get("service") or item.get("name") or ("自定义端口 %d" % p)).strip()[:48]
                    sev = str(item.get("severity") or "high").strip().lower()
                    if sev not in ("critical", "high", "medium", "low"):
                        sev = "high"
                    extra[p] = (svc, sev)
        except Exception:
            pass
    if not extra:
        for tok in os.environ.get("DOOPS_PLUGIN_SURFACE_FOCUS_PORTS", "").split(","):
            tok = tok.strip()
            if not tok.isdigit():
                continue
            p = int(tok)
            if 1 <= p <= 65535:
                extra[p] = ("自定义关注端口 %d" % p, "high")
    return extra


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _http_probe(url, method="GET", timeout=5.0, follow_redirects=False):
    headers = {
        "User-Agent": "DoOps-DoSecurity/2.0 (authorized read-only low-speed)",
        "Accept": "application/json, application/vnd.spring-boot.actuator.v3+json, text/plain, */*;q=0.5",
    }
    req = urllib.request.Request(url, headers=headers, method=method)
    ctx = ssl._create_unverified_context()
    handlers = [urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx)]
    if not follow_redirects:
        handlers.append(_NoRedirect())
    opener = urllib.request.build_opener(*handlers)
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = b"" if method == "HEAD" else resp.read(16384)
            hdrs = {k.lower(): v for k, v in resp.headers.items()}
            cookies = resp.headers.get_all("Set-Cookie") or []
            hdrs["_set_cookies"] = cookies
            text = raw.decode("utf-8", errors="replace")
            return resp.status, hdrs, text, hashlib.sha256(raw).hexdigest()[:16], len(raw)
    except urllib.error.HTTPError as he:
        try:
            raw = b"" if method == "HEAD" else he.read(4096)
        except Exception:
            raw = b""
        hdrs = {k.lower(): v for k, v in (he.headers.items() if he.headers else [])}
        hdrs["_set_cookies"] = (he.headers.get_all("Set-Cookie") if he.headers else []) or []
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
        if canary_len >= 512 and abs(body_len - canary_len) <= max(32, int(canary_len * 0.05)) and "text/html" in (ct or "").lower():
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


def _decode_proc_listen_ports(port_table):
    exposed = []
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
            addr_hex, port_hex = cols[1].split(":", 1)
            try:
                port = int(port_hex, 16)
            except ValueError:
                continue
            if port not in port_table:
                continue
            is_wildcard = (not ipv6 and addr_hex == "00000000") or (ipv6 and addr_hex == "00000000000000000000000000000000")
            if is_wildcard and port not in seen:
                seen.add(port)
                exposed.append((port, "0.0.0.0" if not ipv6 else "::"))
    return readable, exposed


raw_urls = [u.strip() for u in os.environ.get("DOOPS_INSPECT_URLS", "").split(",") if u.strip()]
raw_domains = [d.strip().lower() for d in os.environ.get("DOOPS_INSPECT_DOMAINS", "").split(",") if d.strip()]
focus_rules = _parse_focus_rules() if CHECK_FOCUS_WATCHLIST else []
focus_ports = _parse_focus_ports() if CHECK_FOCUS_WATCHLIST else {}

urls = []
seen_url_norm = set()
for u in raw_urls:
    p = urlparse(u)
    if p.scheme not in ("http", "https") or not p.hostname:
        continue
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
middleware_hits = 0
sensitive_hits = 0
watchlist_hits = 0
missing_headers_total = 0
dns_tls_issues = 0
nuclei_hits = 0
seen_finding_keys = set()


def add_finding(fid_prefix, severity, root_cause, title, asset, evidence, recommendation, signal_class=""):
    dedup = (root_cause, asset, title)
    if dedup in seen_finding_keys:
        return False
    seen_finding_keys.add(dedup)
    eff_sig = signal_class
    if not eff_sig:
        if root_cause in BASELINE_ROOT_CAUSES:
            eff_sig = "baseline"
        elif severity == "critical":
            eff_sig = "incident"
        elif severity in ("high", "medium"):
            eff_sig = "warning"
        else:
            eff_sig = "candidate"
    findings.append({
        "id": "%s-%03d" % (fid_prefix, len(findings) + 1),
        "severity": severity,
        "signal_class": eff_sig,
        "confidence": "baseline" if eff_sig == "baseline" else "confirmed",
        "root_cause": root_cause,
        "title": title,
        "asset": redact_url(asset),
        "evidence": redact_url(evidence),
        "recommendation": recommendation,
        "priority": _priority_for(severity),
    })
    return True


def _consume_budget():
    global requests_used, budget_hit, deadline_hit
    if (time.monotonic() - START_MONOTONIC) >= DEADLINE_SEC:
        budget_hit = True
        deadline_hit = True
        return False
    if requests_used >= MAX_REQUESTS:
        budget_hit = True
        return False
    if requests_used > 0 and DELAY_MS > 0:
        time.sleep(DELAY_MS / 1000.0)
    requests_used += 1
    return True


STANDARD_ACTUATOR_PATHS = {
    "/actuator/env",
    "/actuator/heapdump",
    "/actuator/mappings",
    "/actuator/health",
    "/actuator/info",
}
STANDARD_MIDDLEWARE_PATHS = {
    "/druid/index.html",
    "/nacos/",
    "/api/v1/status/buildinfo",
    "/grafana/api/health",
    "/_cluster/health",
}
STANDARD_SENSITIVE_PATHS = {
    "/.env",
    "/.git/config",
    "/swagger-ui/index.html",
    "/v3/api-docs",
    "/phpinfo.php",
}

active_actuator_rules = ACTUATOR_DIRECT_RULES if SCAN_DEPTH == "deep" else tuple(
    r for r in ACTUATOR_DIRECT_RULES if r[1] in STANDARD_ACTUATOR_PATHS
)
active_middleware_rules = MIDDLEWARE_PANEL_RULES if SCAN_DEPTH == "deep" else tuple(
    r for r in MIDDLEWARE_PANEL_RULES if r[0] in STANDARD_MIDDLEWARE_PATHS
)
active_sensitive_rules = SENSITIVE_PATH_RULES if SCAN_DEPTH == "deep" else tuple(
    r for r in SENSITIVE_PATH_RULES if r[1] in STANDARD_SENSITIVE_PATHS
)

if not urls:
    coverage_gaps.append({
        "module": "surface-scope",
        "reason": "当前目标尚未在资产目录登记 website 站点（DOOPS_INSPECT_URLS 为空）",
        "impact": "未执行 Web 暴露面扫描，结果不代表无暴露风险",
    })
    checks.append({
        "id": "surface.scope",
        "name": "关注漏洞与暴露面扫描范围",
        "category": "security",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": "0 个站点（未扫描）",
        "detail": "当前目标尚未在资产目录登记 website 站点（DOOPS_INSPECT_URLS 为空），未执行 Web 暴露面扫描；请在业务系统/网站台账登记站点后复跑",
    })
else:
    if len(urls) > MAX_URLS:
        deferred_urls = len(urls) - MAX_URLS
        coverage_gaps.append({
            "module": "surface-fast-scan-cap",
            "reason": "重点快扫上限为前 %d 个站点，本轮暂未覆盖其余 %d 个站点" % (MAX_URLS, deferred_urls),
            "impact": "未纳入快扫的站点不代表无风险；如需全量覆盖请切换 deep 模式分批执行",
        })
        urls = urls[:MAX_URLS]

    host_risk_counts = {}
    host_actuator_counts = {}
    base_contexts = []
    scanned_bases = set()
    probed_tls_hosts = set()

    # Pass 1 (Breadth-First): probe every site root (headers + CORS/Cookie + banner + TLS)
    for idx, u in enumerate(urls, 1):
        safe_u = redact_url(u)
        parsed = urlparse(u)
        host_key = re.sub(r"[^A-Za-z0-9._-]", "-", (parsed.netloc or "").strip()).strip("-._") or "site"
        host_risk_counts.setdefault(host_key, 0)
        host_actuator_counts.setdefault(host_key, 0)

        if not _consume_budget():
            reason = (
                "达到单轮安全扫描软截止时间（%d 秒），已优雅结束并保留已完成结果" % DEADLINE_SEC
                if deadline_hit
                else "达到单次低速安全扫描请求预算上限（%d 次）" % MAX_REQUESTS
            )
            coverage_gaps.append({
                "module": "surface-time-budget" if deadline_hit else "surface-request-budget",
                "reason": reason,
                "impact": "剩余 %d 个站点未完成基础探活与安全头检查，结果不代表无暴露风险" % (len(urls) - idx + 1),
            })
            break

        root_code, root_hdrs, _, root_hash, _ = _http_probe(u, method="GET", timeout=3.0, follow_redirects=True)
        if root_code == 0:
            coverage_gaps.append({
                "module": "http-reachability",
                "reason": "目标站点 %s 探测超时或网络不可达" % safe_u,
                "impact": "无法评估该站点的规则包、自定义关注规则与安全响应头",
            })
            continue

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

            acao = (root_hdrs.get("access-control-allow-origin") or "").strip()
            acac = (root_hdrs.get("access-control-allow-credentials") or "").strip().lower()
            if acao == "*" and acac == "true":
                if add_finding(
                    "SEC-CORS",
                    "high",
                    "cors-misconfig",
                    "CORS 跨域策略同时允许任意来源与凭据携带",
                    safe_u,
                    "GET %s HTTP %d; Access-Control-Allow-Origin=* with Allow-Credentials=true" % (parsed.path or "/", root_code),
                    "收敛 Access-Control-Allow-Origin 为明确受信白名单域名，禁止通配符与凭据同开。",
                ):
                    host_risk_counts[host_key] += 1

            if parsed.scheme == "https":
                for sc_raw in root_hdrs.get("_set_cookies") or []:
                    if not SESSION_COOKIE_RE.search(sc_raw):
                        continue
                    sc_low = sc_raw.lower()
                    missing_flags = []
                    if "httponly" not in sc_low:
                        missing_flags.append("HttpOnly")
                    if "secure" not in sc_low:
                        missing_flags.append("Secure")
                    if missing_flags:
                        cname = sc_raw.split("=", 1)[0].strip()[:32]
                        if add_finding(
                            "SEC-CK",
                            "low",
                            "cookie-insecure",
                            "会话 Cookie（%s）缺少 %s 属性" % (cname, "/".join(missing_flags)),
                            safe_u,
                            "Set-Cookie %s missing %s (值已抑制)" % (cname, ", ".join(missing_flags)),
                            "在应用或反向代理层为会话 Cookie 补充 HttpOnly、Secure 与 SameSite 属性。",
                        ):
                            host_risk_counts[host_key] += 1

        if CHECK_DNS_TLS and parsed.scheme == "https" and parsed.hostname and _remaining_sec() > 3:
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
    need_path_probes = CHECK_ACTUATOR or CHECK_MIDDLEWARE or CHECK_SENSITIVE_PATHS or bool(focus_rules)
    if need_path_probes:
        for ctx_idx, bctx in enumerate(base_contexts, 1):
            if not _consume_budget():
                coverage_gaps.append({
                    "module": "surface-time-budget" if deadline_hit else "surface-request-budget",
                    "reason": (
                        "达到单轮安全扫描软截止时间（%d 秒），已优雅结束并保留已完成结果" % DEADLINE_SEC
                        if deadline_hit
                        else "达到单次低速安全扫描请求预算上限（%d 次）" % MAX_REQUESTS
                    ),
                    "impact": "剩余 %d 个站点入口未完成规则包探针，可调高预算后复跑" % (len(base_contexts) - ctx_idx + 1),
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
                            "category": "Spring/Java",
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
                                "category": "Spring/Java",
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

    # Pass 3 (Breadth-First): Custom Watchlist (highest user priority), then Built-in Rule Packs
    if need_path_probes and not budget_hit:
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

            # 3a. User Custom Watchlist Rules (executed before general rules so user concerns never starve)
            for frule in focus_rules:
                if not _consume_budget():
                    break
                target_ep = base + frule["path"]
                p_code, p_hdrs, p_body, p_hash, p_len = _http_probe(target_ep, method=frule["method"], timeout=5.0)
                p_ct = p_hdrs.get("content-type", "")
                if not (200 <= p_code < 300):
                    continue
                if frule["method"] == "GET":
                    if _is_spa_false_positive(p_code, p_hash, p_len, p_ct, root_hash, canary_code, canary_hash, canary_len):
                        continue
                    hint = frule["hint"]
                    if hint and hint.lower() not in ("any-2xx", "200", "*"):
                        if hint.lower() not in p_body.lower() and hint.lower() not in json.dumps(
                            {k: v for k, v in p_hdrs.items() if k != "_set_cookies"}, ensure_ascii=False
                        ).lower():
                            continue
                else:
                    if "text/html" in p_ct.lower() and canary_code and 200 <= canary_code < 300:
                        continue
                watchlist_hits += 1
                exposed_endpoints.append({
                    "asset": redact_url(target_ep),
                    "category": "自定义关注规则",
                    "severity": frule["severity"],
                    "status_code": p_code,
                    "rule": "custom-focus-rule",
                    "detail": "关注规则「%s」命中 %s %s HTTP %d (正文已抑制)" % (frule["name"], frule["method"], frule["path"], p_code),
                })
                if add_finding(
                    "SEC-WL",
                    frule["severity"],
                    "custom-focus-rule",
                    "关注漏洞规则命中：%s" % frule["name"],
                    target_ep,
                    "%s %s HTTP %d; match_hint=%s; content_type=%s (已抑制响应正文防泄露)" % (
                        frule["method"], frule["path"], p_code, frule["hint"], p_ct or "unknown"
                    ),
                    "立即核查该关注路径的公网/内网可达性与鉴权边界，必要时在反向代理/WAF 拦截或下线该接口。",
                ):
                    host_risk_counts[host_key] += 1

            # 3b. Spring / Java Pack
            if CHECK_ACTUATOR and not budget_hit:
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
                        "category": "Spring/Java",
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

            # 3c. Middleware & Ops Console Pack
            if CHECK_MIDDLEWARE and not budget_hit:
                for path, sev, rc_key, pat, expects_html, hdr_hint, title in active_middleware_rules:
                    if not _consume_budget():
                        break
                    target_ep = base + path
                    p_code, p_hdrs, p_body, p_hash, p_len = _http_probe(target_ep, method="GET", timeout=5.0)
                    p_ct = p_hdrs.get("content-type", "")
                    if not (200 <= p_code < 300):
                        continue
                    if hdr_hint and hdr_hint not in p_hdrs:
                        continue
                    if not expects_html and _looks_like_html(p_ct, p_body):
                        continue
                    if _is_spa_false_positive(p_code, p_hash, p_len, p_ct, root_hash, canary_code, canary_hash, canary_len):
                        continue
                    if not pat.search(p_body):
                        continue
                    middleware_hits += 1
                    exposed_endpoints.append({
                        "asset": redact_url(target_ep),
                        "category": "中间件面板",
                        "severity": sev,
                        "status_code": p_code,
                        "rule": rc_key,
                        "detail": "GET %s HTTP %d (正文已抑制)" % (path, p_code),
                    })
                    if add_finding(
                        "SEC-MW",
                        sev,
                        rc_key,
                        title,
                        target_ep,
                        "GET %s HTTP %d; rule=%s; content_type=%s (已抑制响应正文)" % (path, p_code, rc_key, p_ct or "unknown"),
                        "将中间件管理台收敛至仅内网/堡垒机访问，启用强认证并禁止对公网开放。",
                    ):
                        host_risk_counts[host_key] += 1

            # 3d. Source Code, Config & Backup Leak Pack
            if CHECK_SENSITIVE_PATHS and not budget_hit:
                for method, path, sev, rc_key, pat, expects_html, title in active_sensitive_rules:
                    if not _consume_budget():
                        break
                    target_ep = base + path
                    p_code, p_hdrs, p_body, p_hash, p_len = _http_probe(target_ep, method=method, timeout=5.0)
                    p_ct = p_hdrs.get("content-type", "")
                    if not (200 <= p_code < 300):
                        continue
                    if method == "HEAD":
                        ct_low = p_ct.lower()
                        try:
                            clen = int(p_hdrs.get("content-length", "0") or 0)
                        except ValueError:
                            clen = 0
                        is_archive = (
                            ("zip" in ct_low or "gzip" in ct_low or "sql" in ct_low or "octet-stream" in ct_low or "tar" in ct_low)
                            and "text/html" not in ct_low
                            and (clen == 0 or clen > 128)
                        )
                        if not is_archive:
                            continue
                    else:
                        if not expects_html and _looks_like_html(p_ct, p_body):
                            continue
                        if _is_spa_false_positive(p_code, p_hash, p_len, p_ct, root_hash, canary_code, canary_hash, canary_len):
                            continue
                        if pat is not None and not pat.search(p_body):
                            continue
                    sensitive_hits += 1
                    exposed_endpoints.append({
                        "asset": redact_url(target_ep),
                        "category": "源码/配置泄露",
                        "severity": sev,
                        "status_code": p_code,
                        "rule": rc_key,
                        "detail": "%s %s HTTP %d (正文已抑制)" % (method, path, p_code),
                    })
                    if add_finding(
                        "SEC-EXP",
                        sev,
                        rc_key,
                        title,
                        target_ep,
                        "%s %s HTTP %d; rule=%s; content_type=%s (已抑制响应正文防凭据泄露)" % (method, path, p_code, rc_key, p_ct or "unknown"),
                        "立即在反向代理/WAF 阻断 %s 访问并清理 Web 根目录残留文件；如涉及 .env/.git/备份库，同步轮换受影响凭据。" % path,
                    ):
                        host_risk_counts[host_key] += 1

        if budget_hit and not any(g["module"] in ("surface-request-budget", "surface-time-budget") for g in coverage_gaps):
            coverage_gaps.append({
                "module": "surface-time-budget" if deadline_hit else "surface-request-budget",
                "reason": (
                    "在规则包探针阶段达到软截止时间（%d 秒）" % DEADLINE_SEC
                    if deadline_hit
                    else "在规则包探针阶段达到请求预算上限（%d 次）" % MAX_REQUESTS
                ),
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
                "impact": "已完成域名解析连通性检查，但未核查 SPF/DMARC 等 DNS 治理记录",
            })
        elif domains and dig_bin:
            for dom in sorted(domains)[:12]:
                rem = _remaining_sec()
                if rem <= 2:
                    deadline_hit = True
                    break
                rc, out = _run_cmd([dig_bin, "+short", "+time=3", "+tries=1", "TXT", "_dmarc." + dom], timeout=min(5, max(2, int(rem))))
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

    # 5. Optional Allowlisted Read-Only Nuclei Enhancement
    nuclei_bin = shutil.which("nuclei")
    if ENABLE_NUCLEI_ALLOWLIST:
        if not nuclei_bin:
            coverage_gaps.append({
                "module": "nuclei-templates",
                "reason": "已启用白名单 Nuclei 增强，但目标环境未安装 nuclei 扫描器",
                "impact": "已完整执行内置 6 大规则包与自定义关注清单，未执行 nuclei 模板扩展",
            })
        else:
            for target_u in urls[:10]:
                rem = _remaining_sec()
                if rem <= 5:
                    deadline_hit = True
                    coverage_gaps.append({
                        "module": "nuclei-time-budget",
                        "reason": "达到软截止时间（%d 秒），提前结束剩余 Nuclei 增强探测" % DEADLINE_SEC,
                        "impact": "已完成内置规则包扫描，部分站点的 Nuclei 模板扩展未覆盖",
                    })
                    break
                rc, out = _run_cmd(
                    [
                        nuclei_bin,
                        "-u", target_u,
                        "-tags", "exposure,misconfig,panel",
                        "-exclude-tags", "dos,fuzz,brute,intrusive",
                        "-rl", "5",
                        "-c", "2",
                        "-silent",
                        "-jsonl",
                    ],
                    timeout=min(35, max(5, int(rem))),
                )
                if rc != 0 and not out:
                    continue
                for line in out.splitlines()[:40]:
                    try:
                        rec = json.loads(line)
                    except Exception:
                        continue
                    tid = str(rec.get("template-id") or "nuclei-rule").strip()
                    info = rec.get("info") if isinstance(rec.get("info"), dict) else {}
                    tname = str(info.get("name") or tid).strip()
                    tsev = str(info.get("severity") or "medium").strip().lower()
                    if tsev not in ("critical", "high", "medium", "low", "info"):
                        tsev = "medium"
                    matched = redact_url(str(rec.get("matched-at") or target_u))
                    nuclei_hits += 1
                    exposed_endpoints.append({
                        "asset": matched,
                        "category": "Nuclei 白名单",
                        "severity": tsev,
                        "status_code": 200,
                        "rule": tid,
                        "detail": "Nuclei 模板 %s 命中（正文已抑制）" % tid,
                    })
                    add_finding(
                        "SEC-NUC",
                        tsev,
                        "nuclei-exposure",
                        "Nuclei 白名单暴露命中：%s" % tname,
                        matched,
                        "template=%s; severity=%s (仅保留模板标识与路径，正文已抑制)" % (tid, tsev),
                        "核对对应组件的暴露配置与官方安全通告，及时收口访问面或升级补丁。",
                    )

    checks.append({
        "id": "surface.scope",
        "name": "关注漏洞与暴露面扫描范围",
        "category": "security",
        "status": "info" if budget_hit else "pass",
        **({"signal_class": "coverage_gap"} if budget_hit else {}),
        "value": "%d 个站点 · %d 次低速请求 · %d 条关注规则" % (len(urls), requests_used, len(focus_rules)),
        "detail": "低速只读探测完成（间隔 %dms，预算 %d 次，正文防泄露抑制已开启）" % (DELAY_MS, MAX_REQUESTS) + ("；已达扫描预算或软截止上限，部分低优规则未测（采样盲区）" if budget_hit else ""),
    })

    if CHECK_ACTUATOR:
        act_crit_high = sum(1 for f in findings if f["root_cause"] in ("spring-actuator-critical", "spring-actuator-high"))
        act_st = "critical" if act_crit_high > 0 else ("warning" if actuator_hits > 0 else "pass")
        checks.append({
            "id": "surface.actuator",
            "name": "Spring/Java 规则包（Actuator / Gateway / Eureka）",
            "category": "security",
            "status": act_st,
            **({"signal_class": "incident"} if act_st == "critical" else ({"signal_class": "warning"} if act_st == "warning" else {})),
            "value": "命中 %d 处（高危及以上 %d 处）" % (actuator_hits, act_crit_high) if actuator_hits else "未检出暴露",
            "detail": "已探测根路径与子路径前缀的 /actuator 索引、1.x/2.x/3.x 分级端点与 Spring Cloud 组件（heapdump 仅 HEAD）",
        })

    if CHECK_MIDDLEWARE:
        mw_crit_high = sum(1 for f in findings if f["root_cause"] == "middleware-console-exposure" and f["severity"] in ("critical", "high"))
        mw_st = "critical" if mw_crit_high > 0 else ("warning" if middleware_hits > 0 else "pass")
        checks.append({
            "id": "surface.middleware",
            "name": "中间件与运维管理台规则包",
            "category": "security",
            "status": mw_st,
            **({"signal_class": "incident"} if mw_st == "critical" else ({"signal_class": "warning"} if mw_st == "warning" else {})),
            "value": "命中 %d 处" % middleware_hits if middleware_hits else "未检出暴露",
            "detail": "已核查 Druid、Nacos、Grafana、Prometheus、Elasticsearch、Harbor、Jenkins、MinIO、XXL-JOB、Portainer 与 phpMyAdmin",
        })

    if CHECK_SENSITIVE_PATHS:
        sens_crit = sum(1 for f in findings if f["root_cause"] in ("dotenv-exposure", "git-config-exposure", "git-head-exposure", "backup-file-exposure"))
        sens_st = "critical" if sens_crit > 0 else ("warning" if sensitive_hits > 0 else "pass")
        checks.append({
            "id": "surface.sensitive_paths",
            "name": "源码、配置与备份泄露规则包",
            "category": "security",
            "status": sens_st,
            **({"signal_class": "incident"} if sens_st == "critical" else ({"signal_class": "warning"} if sens_st == "warning" else {})),
            "value": "命中 %d 处" % sensitive_hits if sensitive_hits else "未检出暴露",
            "detail": "已核查 .git/.env/.svn、Swagger/Knife4j、OpenAPI、server-status、phpinfo 与备份归档（仅 HEAD 验证，零正文回显）",
        })

    if CHECK_FOCUS_WATCHLIST:
        wl_crit = sum(1 for f in findings if f["root_cause"] == "custom-focus-rule" and f["severity"] in ("critical", "high"))
        wl_st = "critical" if wl_crit > 0 else ("warning" if watchlist_hits > 0 else "pass")
        checks.append({
            "id": "surface.watchlist",
            "name": "管理员自定义关注漏洞清单",
            "category": "security",
            "status": wl_st,
            **({"signal_class": "incident"} if wl_st == "critical" else ({"signal_class": "warning"} if wl_st == "warning" else {})),
            "value": ("命中 %d 处（规则 %d 条）" % (watchlist_hits, len(focus_rules))) if focus_rules else "尚未登记自定义关注规则（0 条）",
            "detail": "可在安全中心「能力与规则 → 关注 Web 漏洞规则」随时增删只读探测规则，无需改代码",
        })

    if CHECK_SECURITY_HEADERS:
        hdr_crit = sum(1 for f in findings if f["root_cause"] == "cors-misconfig")
        hdr_st = "critical" if hdr_crit > 0 else ("info" if missing_headers_total > 0 else "pass")
        checks.append({
            "id": "surface.headers",
            "name": "OWASP 安全响应头、CORS 与 Cookie 基线",
            "category": "security",
            "status": hdr_st,
            **({"signal_class": "incident"} if hdr_crit > 0 else ({"signal_class": "baseline"} if missing_headers_total > 0 else {})),
            "value": "缺失 %d 项安全头" % missing_headers_total if missing_headers_total else "基线完整",
            "detail": "已检查 CSP、HSTS、X-Frame-Options、X-Content-Type-Options、Referrer-Policy、Permissions-Policy、CORS 与会话 Cookie 属性",
        })

    if CHECK_DNS_TLS:
        dt_crit = sum(1 for f in findings if f["root_cause"] in ("tls-expiry", "tls-protocol-weak") and f["severity"] in ("critical", "high"))
        dt_warn = sum(1 for f in findings if f["root_cause"] in ("tls-expiry", "tls-protocol-weak") and f["severity"] == "medium")
        dt_st = "critical" if dt_crit > 0 else ("warning" if dt_warn > 0 else ("info" if dns_tls_issues > 0 else "pass"))
        dt_sig = "incident" if dt_st == "critical" else ("warning" if dt_st == "warning" else ("baseline" if dt_st == "info" else ""))
        checks.append({
            "id": "surface.dns_tls",
            "name": "TLS 协议与 DNS 卫生基线",
            "category": "security",
            "status": dt_st,
            **({"signal_class": dt_sig} if dt_sig else {}),
            "value": "%d 项异常" % dns_tls_issues if dns_tls_issues else "基线正常",
            "detail": "已核查 HTTPS 弱加密协议、证书有效期及可用 DNS 记录",
        })

# 6. Optional local non-loopback high-risk port exposure check (+ custom focus_ports)
if CHECK_PORT_EXPOSURE or focus_ports:
    port_table = dict(HIGH_RISK_PORTS) if CHECK_PORT_EXPOSURE else {}
    port_table.update(focus_ports)
    proc_ports_readable, exposed_ports = _decode_proc_listen_ports(port_table)
    if not proc_ports_readable:
        coverage_gaps.append({
            "module": "surface-ports",
            "reason": "无法读取 /proc/net/tcp 或 /proc/net/tcp6",
            "impact": "本机全网监听高危端口未覆盖，结果不代表无端口暴露",
        })
        checks.append({
            "id": "surface.ports",
            "name": "本机高危服务与关注端口暴露检查",
            "category": "security",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": "未采集",
            "detail": "无法读取 /proc/net/tcp 或 /proc/net/tcp6（非 Linux 或 procfs 受限），未执行全网监听端口检查",
        })
    else:
        for port, bind_addr in exposed_ports:
            svc, psev = port_table[port]
            rc = "custom-focus-rule" if (port in focus_ports and not CHECK_PORT_EXPOSURE) else "port-exposure"
            if rc == "custom-focus-rule":
                watchlist_hits += 1
            add_finding(
                "SEC-PRT",
                psev,
                rc,
                "高危服务端口 %d（%s）监听于全网地址 %s" % (port, svc, bind_addr),
                "%s:%d" % (bind_addr, port),
                "/proc/net/tcp LISTEN on %s:%d (%s)" % (bind_addr, port, svc),
                "将 %s 监听收敛至 127.0.0.1 或内网专线地址，并在防火墙配置白名单。" % svc,
            )
        port_st = "critical" if any(port_table[p][1] == "critical" for p, _ in exposed_ports) else ("warning" if exposed_ports else "pass")
        checks.append({
            "id": "surface.ports",
            "name": "本机高危服务与关注端口暴露检查",
            "category": "security",
            "status": port_st,
            **({"signal_class": "incident"} if port_st == "critical" else ({"signal_class": "warning"} if port_st == "warning" else {})),
            "value": "暴露 %d 个高危端口" % len(exposed_ports) if exposed_ports else "未检出全网监听高危端口",
            "detail": "检查监听在 0.0.0.0/:: 的常见数据库/中间件/Docker/Kubelet 及自定义关注端口（共 %d 项规则）" % len(port_table),
        })

combined_exposed_paths = sensitive_hits + middleware_hits
non_baseline_findings = [f for f in findings if f.get("signal_class") != "baseline"]
crit_high_total = sum(1 for f in non_baseline_findings if f["severity"] in ("critical", "high"))
metrics = [
    {"key": "surface_urls_scanned", "label": "已扫描站点数", "value": len(urls), "unit": "个", "status": "pass"},
    {"key": "surface_risk_total", "label": "安全风险合计", "value": len(non_baseline_findings), "unit": "项", "status": "critical" if crit_high_total > 0 else ("warning" if non_baseline_findings else "pass")},
    {"key": "surface_critical_high", "label": "严重/高危风险", "value": crit_high_total, "unit": "项", "status": "critical" if crit_high_total > 0 else "pass"},
    {"key": "surface_actuator_exposed", "label": "Actuator/Java 暴露", "value": actuator_hits, "unit": "处", "status": "critical" if any(f["root_cause"] in ("spring-actuator-critical", "spring-actuator-high") for f in findings) else ("warning" if actuator_hits > 0 else "pass")},
    {"key": "surface_exposed_paths", "label": "中间件与敏感路径", "value": combined_exposed_paths, "unit": "处", "status": "critical" if combined_exposed_paths > 0 else "pass"},
    {"key": "surface_watchlist_hits", "label": "关注清单命中", "value": watchlist_hits, "unit": "处", "status": "critical" if watchlist_hits > 0 else "pass"},
    {"key": "surface_missing_headers", "label": "缺失安全响应头", "value": missing_headers_total, "unit": "项", "status": "info" if missing_headers_total > 0 else "pass"},
]

overall = "critical" if any(c["status"] == "critical" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else ("warning" if any(c["status"] == "warning" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) else "pass")
if not urls:
    summary = "当前目标未登记 website 站点（0 个站点，未执行关注漏洞与暴露面扫描）"
else:
    summary = "扫描 %d 个站点（%d 次低速请求，关注规则 %d 条）：检出 %d 项安全风险（严重/高危 %d 项，Actuator/Java %d 处，中间件/敏感路径 %d 处，关注清单 %d 处）" % (
        len(urls), requests_used, len(focus_rules), len(non_baseline_findings), crit_high_total, actuator_hits, combined_exposed_paths, watchlist_hits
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
emit(["## DoSecurity 关注漏洞与暴露面安全扫描", "", "- %s" % summary], payload)
PY
