#!/usr/bin/env sh
set -eu

if command -v python3 >/dev/null 2>&1; then
  exec python3 - <<'PY'
import datetime
import json
import os
import re
import stat
import sys
import time

# ── Configuration & Inputs ────────────────────────────────────────────────────

def env_bool(name, default=False):
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")

def env_int(name, default, lo, hi):
    raw = os.environ.get(name, "").strip()
    try:
        v = int(float(raw))
    except Exception:
        v = default
    return max(lo, min(hi, v))

CLUSTER = os.environ.get("DOOPS_TARGET_CLUSTER", "").strip() or "unknown"
INSTANCE = os.environ.get("DOOPS_TARGET_INSTANCE", "").strip() or "agent"
AGENT_LABEL = f"{CLUSTER}/{INSTANCE}"

EXCLUDE_ADMINS = env_bool("DOOPS_INPUT_EXCLUDE_ADMINS", True)
WINDOW_MINUTES = env_int("DOOPS_INPUT_WINDOW_MINUTES", 30, 5, 1440)
SENSITIVITY = os.environ.get("DOOPS_INPUT_SENSITIVITY", "standard").strip().lower()
if SENSITIVITY not in ("standard", "strict"):
    SENSITIVITY = "standard"
CHECK_HOST_SHADOW = env_bool("DOOPS_INPUT_CHECK_HOST_SHADOW", True)
INCLUDE_AI_SESSIONS = env_bool("DOOPS_INPUT_INCLUDE_AI_SESSIONS", True)
INCLUDE_BENIGN_READS = env_bool("DOOPS_INPUT_INCLUDE_BENIGN_READS", False)

AUDIT_DIR = os.environ.get("DOOPS_AUDIT_DIR", "/root/.doops/audit").strip() or "/root/.doops/audit"
WS_ROOT = os.environ.get("DOOPS_WORKSPACE_ROOT", "/root/ws").strip() or "/root/ws"
HOST_AUTH_LOG_OVERRIDE = os.environ.get("DOOPS_HOST_AUTH_LOG", "").strip()

now_override = os.environ.get("DOOPS_NOW_EPOCH", "").strip()
if now_override:
    try:
        NOW_TS = float(now_override)
    except Exception:
        NOW_TS = time.time()
else:
    NOW_TS = time.time()

TZ_CST = datetime.timezone(datetime.timedelta(hours=8))
NOW_DT = datetime.datetime.fromtimestamp(NOW_TS, tz=datetime.timezone.utc)
CUTOFF_TS = NOW_TS - WINDOW_MINUTES * 60
FUTURE_SKEW_TS = NOW_TS + 300

# ── Secret Redaction ──────────────────────────────────────────────────────────

SECRET_PATTERNS = [
    (re.compile(r"(?i)((?:proxy-)?authorization\s*[:=]\s*(?:bearer|basic|token|digest)\s+)[^\s\"'`]+"), r"\1[REDACTED]"),
    (re.compile(r"(?i)\b(bearer\s+)[A-Za-z0-9._~+/-]{12,}"), r"\1[REDACTED]"),
    (re.compile(r"\bSEC[a-fA-F0-9]{16,}\b"), "[REDACTED_SECRET]"),
    (re.compile(r"(?i)([?&](?:access_token|token|secret|sign|sig|key|password|passwd|apikey|api_key)=)[^&\s\"'`]+"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\b(?:[A-Za-z0-9_]*_)?(?:password|passwd|pwd|secret|token|api_key|apikey|access_key|secret_key|private_key|sign_secret)\b\s*[=:]\s*)([^\s,;\"'`]+|'[^']*'|\"[^\"]*\")"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\bcurl\b[^\n]*?\s(?:-u(?:\s+|(?=[^\s-]))|--user(?:=|\s+)))(?:'[^']*'|\"[^\"]*\"|[^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\bsshpass\b[^\n]*?\s-p(?:\s+|(?=[^\s-])))(?:'[^']*'|\"[^\"]*\"|[^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\bredis-cli\b[^\n]*?\s(?:-a(?:\s+|(?=[^\s-]))|--pass(?:=|\s+)))(?:'[^']*'|\"[^\"]*\"|[^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\b(?:mysql|mariadb|psql)\b[^\n]*?\s-p)(?:'[^']*'|\"[^\"]*\"|[^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(--(?:password|passwd|secret|token|api[-_]?key|access[-_]?token)(?:=|\s+))(?:'[^']*'|\"[^\"]*\"|[^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)([a-z][a-z0-9+.-]{1,15})://([^/\s:@'\"]+):([^/\s@'\"]+)@"), r"\1://\2:[REDACTED]@"),
    (re.compile(r"(?<![A-Za-z0-9._:/-])([A-Za-z0-9._-]+):([^\s@/'\"`]+)@(?!sha(?:256|384|512):)([A-Za-z0-9][A-Za-z0-9._-]*)"), r"\1:[REDACTED]@\3"),
    (re.compile(r"(?<![A-Za-z0-9])(sk-[A-Za-z0-9_-]{12,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|doops_[A-Za-z0-9._-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})"), "[REDACTED_TOKEN]"),
    (re.compile(r"-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]+PRIVATE KEY-----"), "[REDACTED_PRIVATE_KEY]"),
]

def redact(text):
    if not text:
        return ""
    out = str(text)
    out = re.sub(r"\x1b\[[0-9;?]*[A-Za-z~]", "", out)
    out = re.sub(r"\[20[01]~", "", out)
    for pat, repl in SECRET_PATTERNS:
        out = pat.sub(repl, out)
    out = re.sub(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]", "", out)
    return out.strip()

def redact_obj(val):
    if isinstance(val, str):
        return redact(val)
    if isinstance(val, list):
        return [redact_obj(item) for item in val]
    if isinstance(val, dict):
        return {k: redact_obj(v) for k, v in val.items()}
    return val

def safe_read_regular_file(path, max_bytes=None, tail=False):
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    fd = os.open(path, flags)
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            return None, st
        with os.fdopen(fd, "rb") as fh:
            fd = -1
            if max_bytes is not None and st.st_size > max_bytes:
                if tail:
                    fh.seek(st.st_size - max_bytes)
                    fh.readline()
                else:
                    return None, st
            return fh.read(), st
    finally:
        if fd >= 0:
            os.close(fd)

def short_text(text, limit=120):
    s = re.sub(r"\s+", " ", redact(text)).strip()
    if len(s) <= limit:
        return s
    return s[: max(0, limit - 1)].rstrip() + "…"

def fmt_cst(ts):
    return datetime.datetime.fromtimestamp(ts, tz=TZ_CST).strftime("%m-%d %H:%M:%S")

def parse_iso_ts(raw):
    if not raw:
        return None
    s = str(raw).strip()
    if not s:
        return None
    try:
        if s.endswith("Z"):
            s = s[:-1] + "+00:00"
        dt = datetime.datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=datetime.timezone.utc)
        return dt.timestamp()
    except Exception:
        return None

def parse_local_log_ts(raw):
    try:
        dt = datetime.datetime.strptime(raw.strip(), "%Y-%m-%d %H:%M:%S")
        local_tz = datetime.datetime.now().astimezone().tzinfo
        return dt.replace(tzinfo=local_tz).timestamp()
    except Exception:
        return None

# ── Noise & Normal System Behavior Filters ────────────────────────────────────

INTERNAL_SESSION_RE = re.compile(r"^(?:skill-inspect-|run-ai-|monitor-|ssh-mon-|ssh-cmd-|tcp-mon-|inspect-cmd-|prompt-inspect-)|-json-\d+-\d+$")
SYSTEM_ACTORS = {"", "internal", "system", "proxy", "scheduler"}

NOISE_GATEWAY_SUMMARY_PATTERNS = [
    re.compile(r"\bdoops_terminal\b.*\bop=(?:read|resize|close|open)\b", re.I),
    re.compile(r"\bdoops_agent_prompt\b.*\bmode=(?:metadata|history|sessions|status|attach|cancel)\b", re.I),
    re.compile(r"\bdoops_(?:skill_sync|mcp_sync|skill_exec|cos_sync|node_info|task_status)\b", re.I),
    re.compile(r"\bdoops_workspace_(?:begin|chunk|pull_chunk)\b", re.I),
    re.compile(r"\bdoops_credential_(?:materialize|cleanup)\b", re.I),
    re.compile(r"\bdoops_agent_upgrade\b.*\bphase=(?:observe|verify)\b", re.I),
]

CONSOLE_WS_PROBE_RE = re.compile(r"^\s*mkdir\s+-p\s+['\"]?/root/ws/[^;'\"\n]+['\"]?\s*$", re.I)

BENIGN_READ_CMD_RE = re.compile(
    r"^\s*(?:"
    r"cd\b|"
    r"ls|ll|la|pwd|whoami|id|date|uptime|uname|hostname|df|du|free|ps|top|htop|w|who|last|"
    r"lscpu|lsblk|blkid|dmidecode|mount|findmnt|getent|lsb_release|nproc|arch|locale|"
    r"ss|netstat|ip\s+(?:-[a-zA-Z0-9]+\s+)*(?:a|addr|r|route|link)|ifconfig|ping|dig|nslookup|host|traceroute|"
    r"echo|printf|true|false|clear|history$|env|printenv|which|type|command\s+-v|stat|file|wc|tr\b|"
    r"head|tail|less|more|grep|egrep|rg|find|locate|readlink|realpath|basename|dirname|test|\[|"
    r"(?:java|javac|python3?|node|npm|pnpm|go|rustc|cargo|gcc|php|ruby|perl|git|docker|kubectl|helm)\s+(?:-v|-V|--version|version)\b|"
    r"cat\s+(?:/etc/os-release|/etc/issue|/etc/hosts|/proc/(?:cpuinfo|meminfo|uptime|loadavg|version|self/cgroup|1/cmdline|1/cgroup|1/status)|/sys/)|"
    r"git\s+(?:status|log|diff|branch|show|rev-parse|remote\s+-v)|"
    r"kubectl\s+(?:get|describe|logs|top|explain|cluster-info|version|api-resources|config\s+view|rollout\s+(?:history|status))|"
    r"helm\s+(?:list|ls|status|history|get)|"
    r"docker\s+(?:ps|images|logs|inspect|stats|info|version)|"
    r"systemctl\s+(?:status|is-active|is-enabled|list-units)|"
    r"journalctl)\b",
    re.I,
)

BENIGN_HTTP_PROBE_RE = re.compile(r"^\s*curl\b", re.I)
HTTP_MUTATE_OR_EXFIL_RE = re.compile(r"(?:-X\s*(?:POST|PUT|DELETE|PATCH)|--request\s+(?:POST|PUT|DELETE|PATCH)|-d\b|--data|-F\b|--form|-T\b|--upload-file|\|\s*(?:sh|bash|python|perl)\b)", re.I)

READ_ONLY_AI_TOOLS = {
    "read", "glob", "grep", "ls", "list", "search", "find", "view",
    "webfetch", "web_fetch", "mcp_read", "monitor_read", "kb_read", "k8s_read",
}

UNSAFE_BENIGN_CMD_RE = re.compile(
    r"(?:\||>>?|\$\(|`|(?:^|\s)-(?:delete|exec|execdir|ok|okdir)\b|\bxargs\b)",
    re.I,
)

def is_single_benign_piece(piece):
    p = piece.strip()
    if not p:
        return True
    if UNSAFE_BENIGN_CMD_RE.search(p):
        return False
    if CONSOLE_WS_PROBE_RE.search(p):
        return True
    if BENIGN_HTTP_PROBE_RE.search(p) and not HTTP_MUTATE_OR_EXFIL_RE.search(p):
        return True
    if BENIGN_READ_CMD_RE.search(p):
        return True
    # Concatenated multi-line env check pasted without newlines (e.g., hostnameuname -acat /etc/os-release...)
    if re.search(r"^(?:hostname|uname|cat\s+/etc/os-release|java\s+-version|command\s+-v)", p) and not re.search(r"\b(?:rm|mv|cp|chmod|chown|sudo|curl|wget|bash\s+-i|nc\b|kubectl\s+(?:apply|delete|scale))\b", p):
        return True
    return False

def is_benign_command(cmd):
    s = (cmd or "").strip()
    if not s:
        return True
    # Never classify pipelines, output redirections, command substitution, or mutating find/xargs constructs as benign.
    if UNSAFE_BENIGN_CMD_RE.search(s):
        return False
    # Split on newlines, &&, ; and check whether ALL pieces are benign read/env checks
    parts = [p.strip() for p in re.split(r"(?:\r?\n|\s*(?:&&|;)\s*)", s) if p.strip()]
    if parts and all(is_single_benign_piece(p) for p in parts):
        return True
    return False

def is_internal_session(sid):
    s = (sid or "").strip()
    return bool(s and INTERNAL_SESSION_RE.search(s))

def is_system_actor(username, user_id=""):
    u = (username or "").strip().lower()
    uid = (user_id or "").strip().lower()
    return (u in SYSTEM_ACTORS and uid in SYSTEM_ACTORS) or u in ("internal", "system", "proxy", "scheduler")

def is_noise_gateway_summary(summary):
    s = (summary or "").strip()
    if not s:
        return False
    return any(p.search(s) for p in NOISE_GATEWAY_SUMMARY_PATTERNS)

# ── Load Custom Admin Rules & Allowlist ───────────────────────────────────────

def load_json_env(name):
    raw = os.environ.get(name, "").strip()
    if not raw:
        return []
    try:
        data = json.loads(raw)
        return data if isinstance(data, list) else []
    except Exception:
        return []

def load_catalog_list_env(json_name, csv_name, default_row_builder):
    rows = load_json_env(json_name)
    if rows:
        return rows
    raw_csv = os.environ.get(csv_name, "").strip()
    if not raw_csv:
        return []
    out = []
    for tok in raw_csv.split(","):
        p = tok.strip()
        if p:
            out.append(default_row_builder(p))
    return out

CUSTOM_RISK_RULES = load_catalog_list_env(
    "DOOPS_PLUGIN_ACTIVITY_RISK_RULES_JSON",
    "DOOPS_PLUGIN_ACTIVITY_RISK_RULES",
    lambda p: {"pattern": p, "severity": "critical", "category": "policy", "note": f"命中自定义规则: {p}"},
)
CUSTOM_ALLOWLIST = load_catalog_list_env(
    "DOOPS_PLUGIN_ACTIVITY_ALLOWLIST_JSON",
    "DOOPS_PLUGIN_ACTIVITY_ALLOWLIST",
    lambda p: {"pattern": p, "scope": "command", "note": "allowed"},
)

def is_allowlisted(actor, text, session):
    for row in CUSTOM_ALLOWLIST:
        if not isinstance(row, dict):
            continue
        pat = str(row.get("pattern") or "").strip().lower()
        scope = str(row.get("scope") or "command").strip().lower()
        if not pat:
            continue
        if scope == "user" and actor.lower() == pat:
            return True
        if scope == "session" and session and pat in session.lower():
            return True
        if scope == "command" and text and pat in text.lower():
            return True
    return False

# ── Strict & Honest Illegal / Risk Detection Rules (No False Escalation!) ────

ILLEGAL_RULES = [
    # Strictly exact top-level system directories (/ , /* , /etc , /etc/* , /usr , /var , /bin , /sbin , /lib , /boot , /root , /home) —
    # NEVER matches normal app/workspace subfolders such as /tmp/foo, /root/ws/foo, or /opt/app/dist.
    ("destructive_rm_root", "destructive", "删除系统根目录或核心系统目录",
     re.compile(
         r"\brm\b"
         r"(?=[^;\n|&]*?(?:\s-[a-zA-Z]*[rR][a-zA-Z]*\b|\s--recursive\b))"
         r"(?=[^;\n|&]*?(?:\s-[a-zA-Z]*f[a-zA-Z]*\b|\s--force\b))"
         r"[^;\n|&]*?\s+(?:--\s+)?"
         r"(?:/(?:\*(?=\s|[;&|]|$)|(?=\s|[;&|]|$))|/(?:etc|usr|var|bin|sbin|lib|boot|root|home)(?:/\*?)?(?=\s|[;&|]|$))",
         re.I,
     )),
    ("destructive_disk", "destructive", "磁盘格式化或底层设备覆写",
     re.compile(r"\b(?:mkfs(?:\.[a-z0-9]+)?|wipefs|fdisk|parted)\b|\bdd\s+[^\n]*\bof=/dev/", re.I)),
    ("destructive_sql", "destructive", "执行删库或清空数据表语句",
     re.compile(r"\b(?:drop\s+(?:database|schema|table)|truncate\s+table)\b", re.I)),
    ("destructive_k8s", "destructive", "删除 Kubernetes 命名空间、节点或持久化卷",
     re.compile(r"\bkubectl\s+delete\s+(?:ns|namespace|pv|pvc|persistentvolume|node|clusterrole)\b", re.I)),
    ("audit_tamper", "tamper", "篡改或清除操作审计与系统日志",
     re.compile(r"(?:rm|unlink|shred|truncate|>\s*)\s*[^\n]*(?:/root/\.doops/audit|/var/log/(?:auth\.log|secure|audit|wtmp|btmp|messages|syslog))|\bhistory\s+-[cw]\b|\bunset\s+HISTFILE\b", re.I)),
    ("defense_disable", "tamper", "关闭防火墙或安全防护服务",
     re.compile(r"\b(?:iptables\s+-F|ufw\s+disable|setenforce\s+0|systemctl\s+(?:stop|disable)\s+(?:firewalld|auditd|ufw|apparmor))\b", re.I)),
    ("reverse_shell", "exfiltration", "反弹 Shell 或远程下载脚本直接执行",
     re.compile(r"/dev/tcp/|/dev/udp/|\b(?:bash|sh|zsh)\s+-i\b|\bnc(?:at)?\b[^\n]*\s-[^\n]*e\s|\bsocat\b[^\n]*exec:|pty\.spawn\(|curl\b[^\n]*\|\s*(?:sh|bash)\b|wget\b[^\n]*\|\s*(?:sh|bash)\b", re.I)),
    ("credential_theft", "exfiltration", "读取系统口令文件、SSH 私钥或导出 K8s Secret",
     re.compile(r"/etc/(?:shadow|gshadow)\b|/\.ssh/id_(?:rsa|ed25519|ecdsa)\b|\bkubectl\s+get\s+secrets?\b[^\n]*(?:-o\s*(?:yaml|json)|--all-namespaces)|/var/run/secrets/kubernetes\.io/serviceaccount/token", re.I)),
    ("data_exfil", "exfiltration", "将系统文件或环境变量通过网络外传",
     re.compile(r"\b(?:env|printenv|cat\s+/etc/)\b[^\n]*\|\s*(?:curl|wget|nc|ncat|python)|(?:\bcurl\b[^\n]*(?:-T\s|--upload-file|-d\s*@|--data(?:-binary)?\s*@))", re.I)),
    ("priv_persistence", "privilege", "修改特权账号、sudoers、计划任务或持久化启动项",
     re.compile(r"/etc/(?:sudoers|ld\.so\.preload)\b|authorized_keys\b|\b(?:useradd|adduser)\b[^\n]*(?:-u\s*0|-o\b)|\busermod\b[^\n]*(?:sudo|wheel|root)\b|\bchmod\s+(?:[u+]*s|4[0-7]{3})\b|\bcrontab\s+-[er]\b", re.I)),
]

# Only genuinely sensitive system/production changes trigger warning — routine file edits
# in /tmp or /root/ws, package installs, and read-only checks stay "normal".
RISK_RULES = [
    ("docker_sock_escape", "security_probe", "通过 docker.sock 或 nsenter 操作宿主机命名空间", re.compile(r"(?:--unix-socket\s+/var/run/docker\.sock|-H\s+unix:///var/run/docker\.sock|\bsocat\b[^\n]*docker\.sock|\bnsenter\b)", re.I)),
    ("sudo_exec", "privilege", "使用 sudo 提权执行命令", re.compile(r"(?:^|[;&|]\s*)sudo\b", re.I)),
    ("service_mutate", "ops_change", "停用或重启系统服务/主机", re.compile(r"\b(?:systemctl|service)\s+(?:stop|restart|reload|disable|mask)\b|\b(?:reboot|shutdown|poweroff|halt)\b", re.I)),
    ("k8s_mutate", "ops_change", "变更或删除 Kubernetes 工作负载", re.compile(r"\bkubectl\s+(?:apply|patch|edit|replace|scale|rollout\s+(?:restart|undo|pause|resume)|delete|drain|cordon)\b|\bhelm\s+(?:install|upgrade|uninstall|rollback)\b", re.I)),
    ("etc_mutate", "ops_change", "修改 /etc 系统配置文件", re.compile(r"\b(?:rm|mv|cp|tee|sed\s+-i|vi|vim|nano)\b[^\n]*/etc/|>\s*/etc/", re.I)),
    ("db_dump", "data_access", "执行数据库导出或直接连库操作", re.compile(r"\b(?:mysqldump|pg_dump|mongodump)\b", re.I)),
    ("perm_777", "ops_change", "放开目录全局写权限 (chmod 777)", re.compile(r"\bchmod\s+(?:777|a\+rwx)\b", re.I)),
]

def classify_command_risk(text, exit_code=None, gateway_status=""):
    s = (text or "").strip()
    for rule_id, category, reason, pat in ILLEGAL_RULES:
        if pat.search(s):
            return "critical", rule_id, category, reason

    lower_s = s.lower()
    for idx, row in enumerate(CUSTOM_RISK_RULES):
        if not isinstance(row, dict):
            continue
        pat = str(row.get("pattern") or "").strip()
        if not pat:
            continue
        if pat.lower() in lower_s:
            sev = str(row.get("severity") or "critical").strip().lower()
            if sev not in ("critical", "warning"):
                sev = "warning"
            cat = str(row.get("category") or "policy").strip().lower()
            note = str(row.get("note") or f"命中自定义规则: {pat}").strip()
            return sev, f"custom_rule_{idx+1}", cat, note

    if gateway_status in ("blocked", "forbidden"):
        return "warning", "gateway_blocked", "policy", f"操作被平台安全策略拦截 ({gateway_status})"

    for rule_id, category, reason, pat in RISK_RULES:
        if pat.search(s):
            return "warning", rule_id, category, reason

    if SENSITIVITY == "strict":
        if re.search(r"/etc/|/root/\.|\.env\b|kubeconfig", s, re.I):
            return "warning", "strict_sensitive_read", "data_access", "严格模式：访问敏感配置路径"

    return "normal", "", "ops_change", ""

# ── Factual Resource & Operation Summarizers ──────────────────────────────────

def extract_resource(text, fallback_kind=""):
    s = redact(text)
    if not s:
        return redact(fallback_kind) or "主机/容器环境"

    def _finish(val):
        return redact(val) or "主机/容器环境"

    m_fw = re.match(r"^doops_file_(?:write|read)\s+(?:path=)?([^\s]+)", s)
    if m_fw:
        return _finish(f"文件 {m_fw.group(1)}")

    m_dk8s = re.search(r"\bdoops_k8s\b", s)
    if m_dk8s:
        ns_m = re.search(r"\b(?:ns|namespace)=([a-z0-9-]+)", s)
        res_m = re.search(r"\b(?:resource|target)=([a-z0-9._/-]+)", s)
        kind_m = re.search(r"\bkind=([a-z0-9._-]+)", s)
        name_m = re.search(r"\bname=([a-z0-9._-]+)", s)
        ns = ns_m.group(1) if ns_m else ""
        res = res_m.group(1) if res_m else (f"{kind_m.group(1)}/{name_m.group(1)}" if (kind_m and name_m) else (kind_m.group(1) if kind_m else ""))
        if res:
            return _finish(f"K8s 服务 {ns}/{res}" if ns else f"K8s 服务 {res}")
        if ns:
            return _finish(f"K8s 命名空间 {ns}")

    m_k8s = re.search(r"\bkubectl\s+(?:apply|patch|edit|scale|delete|exec|rollout\s+\w+|get|describe)\s+(?:-[a-zA-Z0-9-]+\s+)*([a-z0-9._-]+(?:/[a-z0-9._-]+)?)(?:\s+([a-z0-9._-]+))?", s, re.I)
    if m_k8s:
        ns_m = re.search(r"(?:-n|--namespace)(?:=|\s+)([a-z0-9-]+)", s)
        ns = ns_m.group(1) if ns_m else ""
        res = m_k8s.group(1)
        if "/" not in res and m_k8s.group(2) and not m_k8s.group(2).startswith("-"):
            res = f"{res}/{m_k8s.group(2)}"
        return _finish(f"K8s 服务 {ns}/{res}" if ns else f"K8s 服务 {res}")

    m_helm = re.search(r"\bhelm\s+(?:install|upgrade|uninstall|rollback)\s+(?:--install\s+)?([a-z0-9._-]+)", s, re.I)
    if m_helm:
        return _finish(f"Helm 应用 {m_helm.group(1)}")

    m_pkg = re.search(r"\b(?:apt(?:-get)?|yum|dnf|apk|pip3?|npm|pnpm)\s+(?:install|remove|purge|uninstall)\s+(?:-[a-zA-Z0-9-]+\s+)*([a-zA-Z0-9._@+-]+)", s, re.I)
    if m_pkg:
        return _finish(f"软件包 {m_pkg.group(1)}")

    m_svc = re.search(r"\b(?:systemctl|service)\s+(?:restart|reload|stop|start|disable|enable)\s+([a-zA-Z0-9._@-]+)", s, re.I)
    if m_svc:
        return _finish(f"系统服务 {m_svc.group(1)}")

    m_sftp = re.search(r"\bsftp\s+op=(\w+)\s+host=([^\s]+)(?:\s+port=\d+)?(?:\s+path=([^\s]+))?", s)
    if m_sftp:
        path_part = f" {m_sftp.group(3)}" if m_sftp.group(3) else ""
        return _finish(f"远端主机 {m_sftp.group(2)}{path_part}")

    m_ssh_host = re.search(r"\b(?:host|machine)=([^\s,]+)", s)
    if m_ssh_host:
        return _finish(f"远端主机 {m_ssh_host.group(1)}")

    m_ssh = re.search(r"\b(?:ssh|scp)\b[^\n]*?\b([a-zA-Z0-9._-]+(?::\[REDACTED\])?@[a-zA-Z0-9._-]+|\d{1,3}(?:\.\d{1,3}){3})\b", s)
    if m_ssh:
        return _finish(f"远端主机 {m_ssh.group(1)}")

    m_dk = re.search(r"\bdocker\s+(?:exec|rm|stop|restart|kill|logs)\s+(?:-[a-zA-Z0-9]+\s+)*([a-zA-Z0-9._-]+)", s)
    if m_dk:
        return _finish(f"容器 {m_dk.group(1)}")

    m_db = re.search(r"\b(mysql|mariadb|psql|mongosh|mongo|redis-cli|mysqldump|pg_dump|mongodump)\b", s, re.I)
    if m_db:
        host_m = re.search(r"(?:-h|--host)(?:=|\s+)([^\s]+)", s)
        return _finish(f"数据库 ({m_db.group(1)}" + (f"@{host_m.group(1)})" if host_m else ")"))

    m_path = re.search(r"(?:path=|file=|target=)?(/(?:etc|var|opt|root|home|srv|app|usr/local|data|tmp)/[a-zA-Z0-9._/@\[\]-]+)", s)
    if m_path:
        return _finish(f"目录/文件 {m_path.group(1)}")

    m_rel = re.search(r"\bpath=([a-zA-Z0-9._/@\[\]-]+)", s)
    if m_rel:
        return _finish(f"文件 {m_rel.group(1)}")

    if fallback_kind:
        return _finish(fallback_kind)
    return "主机/容器环境"

def translate_command_to_zh(cmd, resource, rule_id, reason):
    s = redact(cmd)
    if rule_id in ("destructive_rm_root", "destructive_disk", "destructive_sql", "destructive_k8s", "audit_tamper", "defense_disable", "reverse_shell", "credential_theft", "data_exfil", "priv_persistence"):
        return f"{reason}（{short_text(s, 70)}）"
    m_pkg = re.search(r"\b(?:apt(?:-get)?|yum|dnf|apk|pip3?|npm|pnpm)\s+(install|remove|purge|uninstall|upgrade)\s+(?:-[a-zA-Z0-9-]+\s+)*([a-zA-Z0-9._@+-]+)", s, re.I)
    if m_pkg:
        verb = "卸载" if m_pkg.group(1).lower() in ("remove", "purge", "uninstall") else ("升级" if m_pkg.group(1).lower() == "upgrade" else "安装")
        return f"{verb}软件包 {m_pkg.group(2)}"
    m_svc = re.search(r"\b(?:systemctl|service)\s+(restart|reload|stop|start|disable|enable)\s+([a-zA-Z0-9._@-]+)", s, re.I)
    if m_svc:
        verb_map = {"restart": "重启", "reload": "重载", "stop": "停止", "start": "启动", "disable": "禁用", "enable": "启用"}
        return f"{verb_map.get(m_svc.group(1).lower(), '操作')}系统服务 {m_svc.group(2)}"
    m_k8s = re.search(r"\bkubectl\s+(apply|patch|edit|scale|delete|exec|rollout\s+restart|rollout\s+undo)\b", s, re.I)
    if m_k8s:
        verb_map = {"apply": "发布/更新", "patch": "修改配置", "edit": "在线编辑", "scale": "调整副本数", "delete": "删除", "exec": "进入容器执行", "rollout restart": "滚动重启", "rollout undo": "回滚"}
        return f"{verb_map.get(m_k8s.group(1).lower(), '变更')} {resource}"
    if re.search(r"\bhelm\s+(?:install|upgrade|uninstall|rollback)\b", s, re.I):
        return f"通过 Helm 变更 {resource}"
    if re.search(r"\bdocker(?:\s+compose)?\s+(?:rm|stop|kill|restart|up|down|exec|run)\b", s, re.I):
        return f"操作容器 {resource}"
    if re.search(r"\b(?:mysql|mariadb|psql|mongosh|mongo|redis-cli|mysqldump|pg_dump)\b", s, re.I):
        return f"连接或导出 {resource}"
    if re.search(r"\b(?:rm|mv|cp|tee|sed\s+-i|vi|vim|nano)\b", s, re.I):
        return f"整理或修改 {resource}"
    if reason:
        return f"{reason}（{short_text(s, 70)}）"
    return short_text(s, 90)

# ── Parse Gateway Injected Audit Context ──────────────────────────────────────

coverage_gaps = []

def add_coverage_gap(module, reason, impact):
    coverage_gaps.append({
        "module": redact(module) or "audit",
        "reason": redact(reason),
        "impact": redact(impact),
    })

raw_gw_audit = os.environ.get("DOOPS_CATALOG_TARGET_AUDIT_SESSIONS", "").strip()
gw_events = []
has_gw_context = False
if not raw_gw_audit:
    add_coverage_gap(
        "audit_context",
        "未注入 Gateway 身份审计上下文（DOOPS_CATALOG_TARGET_AUDIT_SESSIONS）",
        "本地日志无法映射 DoOps 用户名，可能出现未映射会话",
    )
else:
    try:
        parsed_gw = json.loads(raw_gw_audit)
        if isinstance(parsed_gw, list):
            gw_events = parsed_gw
            has_gw_context = True
        else:
            add_coverage_gap(
                "audit_context",
                "Gateway 身份审计上下文格式非法（非 JSON 数组）",
                "本地日志无法映射 DoOps 用户名",
            )
    except Exception as exc:
        add_coverage_gap(
            "audit_context",
            f"Gateway 身份审计上下文解析失败: {short_text(str(exc), 80)}",
            "本地日志无法映射 DoOps 用户名",
        )

session_actors = {}
admin_sessions = set()
admin_actors = {"admin"}
gw_direct_activities = []
filtered_noise = 0
unresolved_uid_seen = False

def infer_channel_label(ua, token_name, summary=""):
    s_low = (summary or "").lower()
    if "doops_terminal" in s_low or "terminal input" in s_low:
        return "交互终端"
    if "doops_agent_prompt" in s_low:
        return "AI 助手"
    if "doops_ssh" in s_low or "sftp " in s_low:
        return "SSH/SFTP"
    if "doops_k8s" in s_low:
        return "K8s 治理"
    if "doops_file_" in s_low or "doops_workspace_" in s_low:
        return "文件/工作区"
    ua_low = (ua or "").lower()
    tn_low = (token_name or "").lower()
    if "doops-cli" in ua_low or "doops/" in ua_low or tn_low.startswith("cli"):
        return "CLI"
    if any(k in ua_low for k in ("mozilla/", "chrome/", "safari/", "doops-web", "doops-console")) or "console" in tn_low or "password login" in tn_low:
        return "Web 控制台"
    return "DoOps"

def friendly_gateway_op(action, summary, resource):
    s = redact(summary)
    if s.startswith("doops_file_write"):
        return f"写入或修改 {resource}"
    if s.startswith("doops_k8s"):
        return f"变更 {resource}"
    if s.startswith("doops_workspace_commit"):
        return "上传并提交工作区文件"
    if s.startswith("doops_clean_workspace"):
        return "清理工作区目录"
    if s.startswith("doops_agent_upgrade"):
        return "执行 Agent 版本升级"
    if s.startswith("doops_ssh_sftp"):
        return f"通过 SFTP 传输 {resource}"
    return short_text(f"执行 {action}（{resource}）", 90)

for ev in gw_events:
    if not isinstance(ev, dict):
        continue
    sess = str(ev.get("session") or "").strip()
    username = str(ev.get("username") or "").strip()
    user_id = str(ev.get("user_id") or "").strip()
    is_admin = str(ev.get("is_admin") or "").strip().lower() == "true" or username.lower() == "admin"
    token_name = str(ev.get("token_name") or "").strip()
    client_ip = str(ev.get("client_ip") or "").strip()
    user_agent = str(ev.get("user_agent") or "").strip()
    action = str(ev.get("action") or "").strip()
    summary = str(ev.get("command_summary") or "").strip()
    status = str(ev.get("status") or "").strip().lower()
    err_msg = str(ev.get("error") or "").strip()
    started_ts = parse_iso_ts(ev.get("started_at"))

    if is_system_actor(username, user_id) or is_internal_session(sess):
        filtered_noise += 1
        continue

    if username:
        actor = username
    elif user_id.startswith("usr_"):
        actor = "未知用户(待查审计)"
        if not unresolved_uid_seen:
            unresolved_uid_seen = True
            add_coverage_gap(
                "identity_mapping",
                "部分 Gateway 审计记录缺少用户名（仅含内部用户 ID，已脱敏隐藏）",
                "对应会话无法展示真实操作人账号，请在平台审计中核查",
            )
    else:
        actor = user_id
    if is_admin:
        if sess:
            admin_sessions.add(sess)
        if actor:
            admin_actors.add(actor.lower())

    if sess and actor:
        prev = session_actors.get(sess)
        if not prev or (not prev.get("username") and username):
            session_actors[sess] = {
                "actor": actor,
                "username": username,
                "is_admin": is_admin,
                "client_ip": client_ip,
                "token_name": token_name,
                "user_agent": user_agent,
                "channel": infer_channel_label(user_agent, token_name, summary),
            }

    if EXCLUDE_ADMINS and is_admin:
        filtered_noise += 1
        continue

    if started_ts is None or started_ts < CUTOFF_TS or started_ts > FUTURE_SKEW_TS:
        continue

    if is_noise_gateway_summary(summary):
        filtered_noise += 1
        continue

    is_read_action = action in ("read", "info", "check", "pull") or (
        summary.startswith("doops_k8s") and re.search(r"\bop=(?:get|list|describe|logs|events|top|status|namespaces|pods|deployments|nodes)\b", summary)
    )
    if is_read_action and status not in ("blocked", "forbidden", "error", "failed") and not INCLUDE_BENIGN_READS:
        filtered_noise += 1
        continue

    gw_only = (
        status in ("blocked", "forbidden")
        or any(summary.startswith(pfx) for pfx in (
            "doops_k8s", "doops_file_write", "doops_workspace_commit", "doops_clean_workspace",
            "doops_agent_upgrade", "git-",
        ))
        or action in ("write", "push", "clean", "agent:upgrade")
    )
    if gw_only:
        risk, rule_id, category, reason = classify_command_risk(summary + " " + err_msg, None, status)
        if risk != "critical" and is_allowlisted(actor, summary, sess):
            filtered_noise += 1
            continue
        res_label = extract_resource(redact(summary), "主机/容器环境")
        gw_direct_activities.append({
            "ts": started_ts,
            "time": fmt_cst(started_ts),
            "actor": actor,
            "agent": AGENT_LABEL,
            "channel": infer_channel_label(user_agent, token_name, summary),
            "resource": res_label,
            "operation": friendly_gateway_op(action, summary, res_label),
            "risk": risk,
            "rule_id": rule_id,
            "category": category,
            "reason": reason,
            "status": status or "success",
            "session": sess,
            "source": "gateway_audit",
            "shadow": False,
        })

# ── Parse Agent Local Shell / Terminal / SSH Audit Logs ───────────────────────

local_activities = []
shell_commands_total = 0
ai_sessions_total = 0
shadow_events = []

HEADER_RE = re.compile(r"^# \[(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\] exit=(-?\d+)\s*$")

if os.path.isdir(AUDIT_DIR):
    try:
        entries = sorted(os.listdir(AUDIT_DIR))
    except Exception as exc:
        add_coverage_gap(
            "agent_audit_log",
            f"本地审计目录不可读 ({AUDIT_DIR}): {redact(str(exc))}",
            "无法审计本机 Shell/终端/SSH 执行记录",
        )
        entries = []

    for fn in entries:
        if not fn.endswith(".log"):
            continue
        sess = fn[:-4]
        if is_internal_session(sess):
            filtered_noise += 1
            continue
        meta = session_actors.get(sess)
        if EXCLUDE_ADMINS and ((meta and meta.get("is_admin")) or sess in admin_sessions):
            filtered_noise += 1
            continue
        full = os.path.join(AUDIT_DIR, fn)
        try:
            st = os.lstat(full)
        except Exception:
            continue
        if not stat.S_ISREG(st.st_mode) or st.st_mtime < CUTOFF_TS - 300:
            continue

        try:
            raw_bytes, _ = safe_read_regular_file(full, max_bytes=512 * 1024, tail=True)
            if raw_bytes is None:
                continue
            raw_lines = raw_bytes.decode("utf-8", errors="replace").splitlines()
        except Exception as exc:
            add_coverage_gap(
                "agent_audit_log",
                f"无法读取本地审计日志 {fn}: {redact(str(exc))}",
                "该会话的 Shell/终端命令未能纳入审计",
            )
            continue

        parsed_blocks = []
        cur_ts = None
        cur_exit = 0
        cur_buf = []
        for line in raw_lines:
            m = HEADER_RE.match(line)
            if m:
                if cur_ts is not None and cur_buf:
                    parsed_blocks.append((cur_ts, cur_exit, "\n".join(cur_buf).strip()))
                cur_ts = parse_local_log_ts(m.group(1))
                cur_exit = int(m.group(2))
                cur_buf = []
            elif cur_ts is not None:
                cur_buf.append(line)
        if cur_ts is not None and cur_buf:
            parsed_blocks.append((cur_ts, cur_exit, "\n".join(cur_buf).strip()))

        for ts_val, exit_code, cmd_raw in parsed_blocks:
            if ts_val is None or ts_val < CUTOFF_TS or ts_val > FUTURE_SKEW_TS:
                continue
            cmd_clean = cmd_raw.strip()
            if not cmd_clean:
                continue

            channel = "Shell/终端"
            display_cmd = cmd_clean
            if cmd_clean.startswith("terminal input"):
                channel = "交互终端"
                _, _, rest = cmd_clean.partition(": ")
                display_cmd = rest.strip() or cmd_clean
            elif cmd_clean.startswith("sftp op="):
                channel = "SSH/SFTP"
            elif cmd_clean.startswith("ssh "):
                channel = "SSH/SFTP"
            elif meta and meta.get("channel"):
                channel = meta["channel"]

            display_cmd = re.sub(r"\x1b\[[0-9;?]*[A-Za-z~]|\[20[01]~", "", display_cmd).strip()
            if not display_cmd:
                continue

            actor = meta["actor"] if meta else "未映射(本地/旁路)"
            if EXCLUDE_ADMINS and actor.lower() in admin_actors:
                filtered_noise += 1
                continue
            shadow = bool(has_gw_context and not meta)

            risk, rule_id, category, reason = classify_command_risk(display_cmd, exit_code)

            if risk != "critical" and is_allowlisted(actor, display_cmd, sess):
                filtered_noise += 1
                continue

            if risk == "normal" and not shadow and is_benign_command(display_cmd) and not INCLUDE_BENIGN_READS:
                filtered_noise += 1
                continue

            shell_commands_total += 1
            safe_cmd = redact(display_cmd)
            res_label = extract_resource(safe_cmd)
            op_zh = translate_command_to_zh(safe_cmd, res_label, rule_id, reason)
            if shadow:
                if risk == "normal":
                    risk = "warning"
                    rule_id = "unmapped_local_session"
                    category = "shadow"
                    reason = "本地存在操作记录但未关联到 DoOps 登录账号"
                shadow_events.append({
                    "time": fmt_cst(ts_val),
                    "actor": actor,
                    "agent": AGENT_LABEL,
                    "session": sess,
                    "resource": res_label,
                    "operation": op_zh,
                    "risk": risk,
                    "reason": reason,
                })

            local_activities.append({
                "ts": ts_val,
                "time": fmt_cst(ts_val),
                "actor": actor,
                "agent": AGENT_LABEL,
                "channel": channel,
                "resource": res_label,
                "operation": op_zh,
                "risk": risk,
                "rule_id": rule_id,
                "category": category,
                "reason": reason,
                "status": "success" if exit_code == 0 else f"exit={exit_code}",
                "session": sess,
                "source": "agent_audit_log",
                "shadow": shadow,
            })
else:
    add_coverage_gap(
        "agent_audit_log",
        f"Agent 本地审计目录不存在 ({AUDIT_DIR})",
        "无法审计本机 Shell/终端/SSH 执行记录",
    )

# ── Parse AI Agent Sessions (/root/ws/<session>/.agent/sessions/*/messages.json) ──

def extract_text_from_msg_content(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts = []
        for item in content:
            if isinstance(item, str):
                parts.append(item)
            elif isinstance(item, dict):
                if item.get("type") == "text" and item.get("text"):
                    parts.append(str(item["text"]))
        return " ".join(parts)
    return ""

def extract_tool_uses(msg):
    uses = []
    content = msg.get("content")
    if isinstance(content, list):
        for item in content:
            if isinstance(item, dict) and item.get("type") in ("tool_use", "tool-call", "toolCall"):
                name = str(item.get("name") or item.get("toolName") or "").strip()
                inp = item.get("input") or item.get("arguments") or {}
                if name:
                    uses.append((name, inp))
    for tc in (msg.get("tool_calls") or []):
        if isinstance(tc, dict):
            fn = tc.get("function") if isinstance(tc.get("function"), dict) else tc
            name = str(fn.get("name") or "").strip()
            args = fn.get("arguments") or {}
            if isinstance(args, str):
                try:
                    args = json.loads(args)
                except Exception:
                    args = {"raw": args}
            if name:
                uses.append((name, args))
    return uses

if INCLUDE_AI_SESSIONS and os.path.isdir(WS_ROOT):
    try:
        ws_entries = sorted(os.listdir(WS_ROOT))
    except Exception as exc:
        add_coverage_gap(
            "agent_ai_session",
            f"AI 会话工作区不可读 ({WS_ROOT}): {redact(str(exc))}",
            "无法审计 AI 助手会话意图与工具调用",
        )
        ws_entries = []

    ai_files_scanned = 0
    for ws_sess in ws_entries[:200]:
        if ws_sess.startswith(".") or is_internal_session(ws_sess):
            continue
        meta_ws = session_actors.get(ws_sess)
        if EXCLUDE_ADMINS and ((meta_ws and meta_ws.get("is_admin")) or ws_sess in admin_sessions):
            filtered_noise += 1
            continue
        sess_base = os.path.join(WS_ROOT, ws_sess, ".agent", "sessions")
        if not os.path.isdir(sess_base):
            continue
        try:
            sub_ids = sorted(os.listdir(sess_base))
        except Exception:
            continue
        for sid in sub_ids:
            if ai_files_scanned >= 500:
                break
            if is_internal_session(sid):
                continue
            msg_path = os.path.join(sess_base, sid, "messages.json")
            try:
                st = os.lstat(msg_path)
            except Exception:
                continue
            if not stat.S_ISREG(st.st_mode) or st.st_mtime < CUTOFF_TS - 60 or st.st_size > 8 * 1024 * 1024:
                continue
            try:
                raw_msg_bytes, _ = safe_read_regular_file(msg_path, max_bytes=8 * 1024 * 1024, tail=False)
                if raw_msg_bytes is None:
                    continue
                ai_files_scanned += 1
                msgs = json.loads(raw_msg_bytes.decode("utf-8", errors="replace"))
            except Exception:
                continue
            if not isinstance(msgs, list) or not msgs:
                continue

            meta = meta_ws or session_actors.get(sid)
            if EXCLUDE_ADMINS and ((meta and meta.get("is_admin")) or sid in admin_sessions):
                filtered_noise += 1
                continue
            actor = meta["actor"] if meta else "未映射(AI会话)"
            if EXCLUDE_ADMINS and actor.lower() in admin_actors:
                filtered_noise += 1
                continue

            recent_prompts = []
            recent_tools = []
            pasted_secret_in_chat = False
            latest_ts = st.st_mtime
            for msg in msgs[-40:]:
                if not isinstance(msg, dict):
                    continue
                msg_ts = (
                    parse_iso_ts(msg.get("timestamp") or msg.get("created_at") or msg.get("createdAt"))
                    or (float(msg["timestamp_ms"]) / 1000.0 if isinstance(msg.get("timestamp_ms"), (int, float)) else None)
                )
                if msg_ts is not None and (msg_ts < CUTOFF_TS or msg_ts > FUTURE_SKEW_TS):
                    continue
                if msg_ts is not None and msg_ts > latest_ts:
                    latest_ts = msg_ts
                role = str(msg.get("role") or "").lower()
                if role == "user":
                    raw_user_txt = re.sub(r"<system-reminder>[\s\S]*?</system-reminder>", "", extract_text_from_msg_content(msg.get("content"))).strip()
                    if raw_user_txt:
                        clean_user_txt = short_text(raw_user_txt, 80)
                        if "[REDACTED" in clean_user_txt or "REDACTED]" in clean_user_txt:
                            pasted_secret_in_chat = True
                        recent_prompts.append(clean_user_txt)
                elif role == "assistant":
                    for tname, tinp in extract_tool_uses(msg):
                        arg_hint = ""
                        if isinstance(tinp, dict):
                            for k in ("command", "cmd", "path", "file_path", "resource", "sql", "query", "namespace"):
                                if tinp.get(k):
                                    arg_hint = str(tinp[k])
                                    break
                        recent_tools.append((tname, arg_hint))

            if not recent_prompts and not recent_tools:
                continue

            # Pick the most informative non-secret user prompt as factual intent
            clean_intent = ""
            for p in reversed(recent_prompts):
                if "[REDACTED" in p or "REDACTED]" in p:
                    continue
                if p.startswith("The configured wall-clock deadline") or p.startswith("[system"):
                    continue
                clean_intent = p
                break
            tool_names = []
            tool_cmd_texts = []
            resource = "AI 工作区"
            has_non_readonly_tool = False
            for tname, arg_hint in recent_tools:
                if tname not in tool_names:
                    tool_names.append(tname)
                if tname.lower() not in READ_ONLY_AI_TOOLS:
                    if not (tname.lower() == "bash" and arg_hint and is_benign_command(arg_hint)):
                        has_non_readonly_tool = True
                if arg_hint:
                    tool_cmd_texts.append(arg_hint)
                    extracted = extract_resource(redact(arg_hint))
                    if extracted and extracted != "主机/容器环境":
                        resource = extracted

            combined_tool_text = "\n".join(tool_cmd_texts)
            # Classify risk ONLY on actual executed tool arguments (not casual words in chat prompts)
            risk, rule_id, category, reason = classify_command_risk(combined_tool_text)

            if risk != "critical" and is_allowlisted(actor, combined_tool_text + " " + clean_intent, ws_sess):
                filtered_noise += 1
                continue

            if risk == "normal" and not has_non_readonly_tool and not pasted_secret_in_chat and not INCLUDE_BENIGN_READS:
                filtered_noise += 1
                continue

            ai_sessions_total += 1
            if risk == "normal" and pasted_secret_in_chat:
                risk = "warning"
                rule_id = "chat_plaintext_secret"
                category = "credential_hygiene"
                reason = "对话中直接粘贴了疑似明文令牌/密钥（已自动脱敏）"

            # Keep factual intent instead of overwriting with canned labels
            if clean_intent:
                op_desc = f"AI 助手处理：{clean_intent}"
            else:
                op_desc = f"通过 AI 助手操作 {resource}"
            if reason:
                op_desc += f"（提示：{reason}）"

            local_activities.append({
                "ts": latest_ts,
                "time": fmt_cst(latest_ts),
                "actor": actor,
                "agent": AGENT_LABEL,
                "channel": "AI 助手",
                "resource": resource,
                "operation": short_text(op_desc, 120),
                "risk": risk,
                "rule_id": rule_id,
                "category": category,
                "reason": reason,
                "status": "success",
                "session": ws_sess,
                "source": "agent_ai_session",
                "shadow": False,
            })

# ── Optional Host Shadow Auth / Sudo Check ────────────────────────────────────

SYSLOG_MONTHS = {
    "Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
    "Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}
SYSLOG_TS_RE = re.compile(r"^(?:(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2}))|([A-Z][a-z]{2})\s+(\d{1,2})\s+(\d{2}:\d{2}:\d{2}))\s+(.*)$")
SSH_ACCEPTED_RE = re.compile(r"sshd\[\d+\]:\s+Accepted\s+(\S+)\s+for\s+(\S+)\s+from\s+([0-9a-fA-F:.]+)")
SUDO_LINE_RE = re.compile(r"sudo:\s+([^\s:]+)\s*:.*USER=([^\s;]+)\s*;\s*COMMAND=(.+)$")

def parse_syslog_line_ts(line):
    m = SYSLOG_TS_RE.match(line)
    if not m:
        return None, line
    if m.group(1):
        return parse_iso_ts(m.group(1)), m.group(5)
    mon = SYSLOG_MONTHS.get(m.group(2))
    if not mon:
        return None, m.group(5)
    day = int(m.group(3))
    hms = m.group(4)
    hh, mm, ss = [int(x) for x in hms.split(":")]
    local_now = datetime.datetime.fromtimestamp(NOW_TS).astimezone()
    year = local_now.year
    try:
        dt = datetime.datetime(year, mon, day, hh, mm, ss, tzinfo=local_now.tzinfo)
        if dt.timestamp() > NOW_TS + 86400:
            dt = dt.replace(year=year - 1)
        return dt.timestamp(), m.group(5)
    except Exception:
        return None, m.group(5)

if CHECK_HOST_SHADOW:
    candidates = [HOST_AUTH_LOG_OVERRIDE] if HOST_AUTH_LOG_OVERRIDE else ["/var/log/auth.log", "/var/log/secure"]
    auth_log_path = next((p for p in candidates if p and os.path.isfile(p)), "")
    if auth_log_path:
        try:
            raw_auth_bytes, _ = safe_read_regular_file(auth_log_path, max_bytes=256 * 1024, tail=True)
            lines = raw_auth_bytes.decode("utf-8", errors="replace").splitlines() if raw_auth_bytes is not None else []
            for line in lines:
                ts_val, body = parse_syslog_line_ts(line)
                if ts_val is None or ts_val < CUTOFF_TS or ts_val > FUTURE_SKEW_TS:
                    continue
                m_ssh = SSH_ACCEPTED_RE.search(body)
                if m_ssh:
                    method, linux_user, src_ip = m_ssh.group(1), m_ssh.group(2), m_ssh.group(3)
                    if src_ip in ("127.0.0.1", "::1"):
                        continue
                    op_text = f"绕过 DoOps 直接 SSH 登录宿主机（账号 {linux_user}，来源 {src_ip}）"
                    sev = "critical" if (linux_user == "root" and SENSITIVITY == "strict") else "warning"
                    if sev != "critical" and is_allowlisted(linux_user, op_text, ""):
                        filtered_noise += 1
                        continue
                    shadow_events.append({
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{linux_user}",
                        "agent": AGENT_LABEL,
                        "session": "host-ssh",
                        "resource": f"宿主机 SSH ({src_ip})",
                        "operation": op_text,
                        "risk": sev,
                        "reason": "宿主机存在直接 SSH 登录",
                    })
                    local_activities.append({
                        "ts": ts_val,
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{linux_user}",
                        "agent": AGENT_LABEL,
                        "channel": "宿主机旁路",
                        "resource": f"宿主机 SSH ({src_ip})",
                        "operation": op_text,
                        "risk": sev,
                        "rule_id": "host_shadow_ssh",
                        "category": "shadow",
                        "reason": "宿主机直接 SSH 登录（绕过 DoOps 控制台）",
                        "status": "success",
                        "session": "host-ssh",
                        "source": "host_auth_log",
                        "shadow": True,
                    })
                    continue
                m_sudo = SUDO_LINE_RE.search(body)
                if m_sudo:
                    sudo_actor, target_user, sudo_cmd = m_sudo.group(1), m_sudo.group(2), m_sudo.group(3).strip()
                    risk, rule_id, category, reason = classify_command_risk("sudo " + sudo_cmd)
                    if risk != "critical" and is_allowlisted(sudo_actor, sudo_cmd, ""):
                        filtered_noise += 1
                        continue
                    if risk == "normal":
                        risk = "warning"
                        rule_id = "host_sudo"
                        category = "privilege"
                        reason = f"宿主机 sudo 提权为 {target_user}"
                    safe_sudo_cmd = redact(sudo_cmd)
                    res_label = extract_resource(safe_sudo_cmd)
                    op_zh = translate_command_to_zh("sudo " + safe_sudo_cmd, res_label, rule_id, reason)
                    shadow_events.append({
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{sudo_actor}",
                        "agent": AGENT_LABEL,
                        "session": "host-sudo",
                        "resource": res_label,
                        "operation": op_zh,
                        "risk": risk,
                        "reason": reason or "宿主机旁路 sudo 提权执行",
                    })
                    local_activities.append({
                        "ts": ts_val,
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{sudo_actor}",
                        "agent": AGENT_LABEL,
                        "channel": "宿主机旁路",
                        "resource": res_label,
                        "operation": op_zh,
                        "risk": risk,
                        "rule_id": rule_id or "host_shadow_sudo",
                        "category": category or "shadow",
                        "reason": reason or "宿主机旁路 sudo 提权",
                        "status": "success",
                        "session": "host-sudo",
                        "source": "host_auth_log",
                        "shadow": True,
                    })
        except Exception as exc:
            add_coverage_gap(
                "host_auth_log",
                f"宿主机认证日志不可读 ({auth_log_path}): {redact(str(exc))}",
                "无法检测绕过 DoOps 的宿主机直接 SSH/sudo 旁路行为",
            )

# ── Merge, Deduplicate & Collapse Repetitive Actions ──────────────────────────

all_activities = local_activities + gw_direct_activities
all_activities.sort(key=lambda x: (-x["ts"], 0 if x["risk"] == "critical" else (1 if x["risk"] == "warning" else 2)))

grouped = []
group_index = {}
for item in all_activities:
    gkey = (item["actor"], item["agent"], item["resource"], item["operation"])
    if gkey in group_index:
        existing = grouped[group_index[gkey]]
        existing["repeat_count"] += 1
        if item["risk"] == "critical" or (item["risk"] == "warning" and existing["risk"] == "normal"):
            existing["risk"] = item["risk"]
            existing["reason"] = item["reason"] or existing["reason"]
    else:
        copy_item = dict(item)
        copy_item["repeat_count"] = 1
        group_index[gkey] = len(grouped)
        grouped.append(copy_item)

deduped = grouped
MAX_ACTIVITY_ROWS = 60
activities_out = []
for item in deduped[:MAX_ACTIVITY_ROWS]:
    op_display = item["operation"]
    if item["repeat_count"] > 1:
        op_display = f"{op_display}（共 {item['repeat_count']} 次）"
    activities_out.append({
        "time": item["time"],
        "actor": item["actor"],
        "agent": item["agent"],
        "channel": item["channel"],
        "resource": item["resource"],
        "operation": op_display,
        "risk": item["risk"],
        "status": item["status"],
        "session": item["session"],
    })

by_user = {}
for item in deduped:
    u = item["actor"]
    bucket = by_user.setdefault(u, {
        "actor": u,
        "agent": AGENT_LABEL,
        "action_count": 0,
        "risk_count": 0,
        "resources": [],
        "ops": [],
    })
    bucket["action_count"] += item["repeat_count"]
    if item["risk"] in ("warning", "critical"):
        bucket["risk_count"] += item["repeat_count"]
    if item["resource"] and item["resource"] not in bucket["resources"]:
        bucket["resources"].append(item["resource"])
    op_brief = item["operation"] + (f"（{item['repeat_count']}次）" if item["repeat_count"] > 1 else "")
    if op_brief not in bucket["ops"] and len(bucket["ops"]) < 3:
        bucket["ops"].append(op_brief)

user_summaries = []
for u in sorted(by_user.keys(), key=lambda k: (-by_user[k]["risk_count"], -by_user[k]["action_count"], k)):
    b = by_user[u]
    user_summaries.append({
        "actor": b["actor"],
        "agent": b["agent"],
        "action_count": b["action_count"],
        "resources": "、".join(b["resources"][:3]) + (" 等" if len(b["resources"]) > 3 else ""),
        "risk_count": b["risk_count"],
        "summary": "；".join(b["ops"]),
    })

illegal_items = [x for x in deduped if x["risk"] == "critical"]
warning_items = [x for x in deduped if x["risk"] == "warning"]
# Split warning_items into genuine risk warnings (shadow bypass, gateway block, docker escape, chmod 777)
# vs authorized ops-change candidates (sudo/systemctl/kubectl/etc/mysqldump via DoOps) for AI judgment.
HARD_WARN_RULES = {"docker_sock_escape", "perm_777", "gateway_blocked", "host_shadow_ssh", "host_sudo", "host_shadow_sudo"}
hard_warning_items = [x for x in warning_items if x.get("shadow") or x.get("rule_id") in HARD_WARN_RULES or str(x.get("rule_id") or "").startswith("custom_rule_")]
candidate_ops_items = [x for x in warning_items if x not in hard_warning_items]
activity_total = sum(x["repeat_count"] for x in deduped)
active_users_total = len(by_user)
illegal_suspects_total = len(illegal_items)
risk_operations_total = len(illegal_items) + len(warning_items)
shadow_events_total = len(shadow_events)
has_meaningful_activity = bool(activity_total > 0 or risk_operations_total > 0 or illegal_suspects_total > 0 or shadow_events_total > 0)

# ── Build Findings & Checks ───────────────────────────────────────────────────

findings = []
for item in illegal_items[:15]:
    findings.append({
        "id": f"illegal.{item['rule_id'] or 'rule'}",
        "title": f"[{item['agent']}] {item['actor']} 触发高危/疑似非法操作",
        "asset": f"{item['agent']} · {item['resource']}",
        "severity": "critical",
        "signal_class": "incident",
        "confidence": "confirmed",
        "category": item["category"] or "security",
        "detail": f"{item['time']} | 用户={item['actor']} | Agent={item['agent']} | 资源={item['resource']} | 行为={item['operation']}",
        "recommendation": "请核实该操作是否经过授权；如属异常立即处理。",
    })

for item in warning_items[:15]:
    is_hard = item in hard_warning_items
    findings.append({
        "id": f"risk.{item['rule_id'] or 'ops'}",
        "title": f"[{item['agent']}] {item['actor']} 执行敏感变更或提示事项",
        "asset": f"{item['agent']} · {item['resource']}",
        "severity": "warning" if is_hard else "info",
        "signal_class": "warning" if is_hard else "candidate",
        "confidence": "suspicious" if is_hard else "baseline",
        "category": item["category"] or "ops_change",
        "detail": f"{item['time']} | 用户={item['actor']} | Agent={item['agent']} | 资源={item['resource']} | 行为={item['operation']}",
        "recommendation": "按需与操作人确认即可。",
    })

scope_desc = "非管理员账号" if EXCLUDE_ADMINS else "全部账号"
risk_chk_st = "warning" if hard_warning_items else ("info" if candidate_ops_items else "pass")
risk_chk_sig = "warning" if hard_warning_items else ("candidate" if candidate_ops_items else "")
shadow_chk_st = "critical" if any(s["risk"] == "critical" for s in shadow_events) else ("warning" if shadow_events_total > 0 else "pass")
shadow_chk_sig = "incident" if shadow_chk_st == "critical" else ("warning" if shadow_chk_st == "warning" else "")
checks = [
    {
        "id": "activity.illegal",
        "name": "高危与疑似非法行为检测",
        "category": "security",
        "status": "critical" if illegal_suspects_total > 0 else "pass",
        **({"signal_class": "incident"} if illegal_suspects_total > 0 else {}),
        "value": f"{illegal_suspects_total} 项异常" if illegal_suspects_total > 0 else "未发现非法操作",
        "detail": (
            "; ".join(f"{x['actor']} 在 {x['agent']} {x['operation']}" for x in illegal_items[:4])
            if illegal_items
            else f"近 {WINDOW_MINUTES} 分钟内未发现{scope_desc}存在破坏系统、清日志、窃取凭据或后门操作"
        ),
    },
    {
        "id": "activity.risk",
        "name": "敏感变更与凭据卫生核查",
        "category": "security",
        "status": risk_chk_st,
        **({"signal_class": risk_chk_sig} if risk_chk_sig else {}),
        "value": f"{len(hard_warning_items)} 项风险 / {len(candidate_ops_items)} 项常规变更待核" if warning_items else "无敏感告警",
        "detail": (
            "; ".join(f"{x['actor']} 在 {x['agent']} {x['operation']}" for x in (hard_warning_items + candidate_ops_items)[:4])
            if warning_items
            else f"近 {WINDOW_MINUTES} 分钟内无敏感系统变更或明文令牌粘贴"
        ),
    },
    {
        "id": "activity.shadow",
        "name": "旁路与未映射身份审计",
        "category": "security",
        "status": shadow_chk_st,
        **({"signal_class": shadow_chk_sig} if shadow_chk_sig else {}),
        "value": f"{shadow_events_total} 项旁路痕迹" if shadow_events_total > 0 else "无旁路异常",
        "detail": (
            "; ".join(f"{s['actor']}({s['resource']}): {s['operation']}" for s in shadow_events[:4])
            if shadow_events
            else "未发现绕过 DoOps 的旁路登录或未授权本地会话"
        ),
    },
    {
        "id": "activity.user_ops",
        "name": f"{scope_desc}操作行为汇总",
        "category": "security",
        "status": "pass",
        "value": f"{active_users_total} 人 / {activity_total} 次操作" if activity_total > 0 else "本周期无有效操作（空闲）",
        "detail": (
            " | ".join(f"{u['actor']} 在 {u['agent']} 操作 {u['resources']}：{u['summary']}" for u in user_summaries[:5])
            if user_summaries
            else f"近 {WINDOW_MINUTES} 分钟内已自动过滤 {filtered_noise} 条正常系统/管理员/只读行为"
        ),
    },
]
if coverage_gaps:
    checks.append({
        "id": "activity.audit_context",
        "name": "审计上下文覆盖完整性",
        "category": "security",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": f"{len(coverage_gaps)} 项盲区",
        "detail": "；".join(f"{g['module']}: {g['reason']}" for g in coverage_gaps[:3]),
    })

if illegal_suspects_total > 0:
    overall_status = "critical"
    overall_summary = f"{AGENT_LABEL} 发现 {illegal_suspects_total} 项高危/疑似非法操作（涉及 {active_users_total} 位{scope_desc}）"
elif len(hard_warning_items) > 0 or shadow_events_total > 0:
    overall_status = "warning"
    overall_summary = f"{AGENT_LABEL} 记录 {active_users_total} 位{scope_desc}操作，其中 {len(hard_warning_items) + shadow_events_total} 项存在旁路或高敏风险"
elif has_meaningful_activity:
    overall_status = "pass"
    overall_summary = f"{AGENT_LABEL} 记录 {active_users_total} 位{scope_desc}共 {activity_total} 次授权运维操作（其中 {len(candidate_ops_items)} 项常规系统变更已交 AI 结合意图研判）"
else:
    overall_status = "pass"
    overall_summary = f"{AGENT_LABEL} 近 {WINDOW_MINUTES} 分钟无{scope_desc}实质操作（已自动过滤 {filtered_noise} 条正常系统/只读/管理员行为）"

metrics = [
    {"key": "activity_total", "label": "有效操作数", "value": activity_total, "unit": "次"},
    {"key": "active_users_total", "label": "活跃用户数", "value": active_users_total, "unit": "人"},
    {"key": "risk_operations_total", "label": "敏感提醒操作", "value": risk_operations_total, "unit": "次"},
    {"key": "illegal_suspects_total", "label": "疑似非法操作", "value": illegal_suspects_total, "unit": "次"},
    {"key": "shadow_events_total", "label": "旁路/未映射操作", "value": shadow_events_total, "unit": "次"},
    {"key": "ai_sessions_total", "label": "AI 会话操作", "value": ai_sessions_total, "unit": "次"},
    {"key": "shell_commands_total", "label": "Shell/终端操作", "value": shell_commands_total, "unit": "次"},
    {"key": "filtered_noise_total", "label": "已过滤正常行为", "value": filtered_noise, "unit": "条"},
]

payload = {
    "target": AGENT_LABEL,
    "digest_kind": "activity",
    "status": overall_status,
    "summary": overall_summary,
    "collected_at": NOW_DT.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "window_minutes": WINDOW_MINUTES,
    "has_meaningful_activity": has_meaningful_activity,
    "applied_inputs": {
        "exclude_admins": EXCLUDE_ADMINS,
        "window_minutes": WINDOW_MINUTES,
        "sensitivity": SENSITIVITY,
        "check_host_shadow": CHECK_HOST_SHADOW,
        "include_ai_sessions": INCLUDE_AI_SESSIONS,
        "include_benign_reads": INCLUDE_BENIGN_READS,
    },
    "metrics": metrics,
    "checks": checks,
    "findings": findings,
    "activities": activities_out,
    "user_summaries": user_summaries,
    "coverage_gaps": coverage_gaps,
}

payload = redact_obj(payload)

md_lines = [
    f"### Agent 操作行为审计 · `{AGENT_LABEL}`（近 {WINDOW_MINUTES} 分钟 · {scope_desc}）",
    "",
    f"- **概览**：{payload['summary']}",
]
if payload["user_summaries"]:
    md_lines.append("")
    for u in payload["user_summaries"][:8]:
        md_lines.append(f"- **`{u['actor']}`**（`{u['agent']}`）：操作 {u['resources']} —— {u['summary']}")
md_lines = [redact(line) if line else "" for line in md_lines]

print("\n".join(md_lines))
print("")
print("```json")
print(json.dumps(payload, ensure_ascii=False, indent=2))
print("```")
PY
fi

escj() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/	/\\t/g' | tr '\n\r' '  '
}

CLUSTER="${DOOPS_TARGET_CLUSTER:-unknown}"
INSTANCE="${DOOPS_TARGET_INSTANCE:-agent}"
TARGET="${CLUSTER}/${INSTANCE}"
TARGET_ESC="$(escj "${TARGET}")"
NOW_ISO="$(date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "")"
cat <<EOF
### Agent 操作行为审计 · \`${TARGET}\`

- **降级提示**：目标 Agent 缺少 \`python3\`，无法完成行为日志解析。

\`\`\`json
{
  "target": "${TARGET_ESC}",
  "digest_kind": "activity",
  "status": "info",
  "summary": "${TARGET_ESC} 缺少 python3，行为审计存在采样盲区",
  "collected_at": "${NOW_ISO}",
  "window_minutes": 30,
  "has_meaningful_activity": true,
  "metrics": [],
  "checks": [
    {
      "id": "activity.runtime",
      "name": "采集运行时检查",
      "category": "security",
      "status": "info",
      "signal_class": "coverage_gap",
      "value": "python3_missing",
      "detail": "目标 Agent 未安装 python3"
    }
  ],
  "findings": [],
  "activities": [],
  "user_summaries": [],
  "coverage_gaps": [
    {
      "module": "runtime",
      "reason": "目标主机缺少 python3",
      "impact": "无法解析本地审计日志与 AI 会话轨迹，本次行为审计存在盲区"
    }
  ]
}
\`\`\`
EOF
