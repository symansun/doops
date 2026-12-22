#!/usr/bin/env sh
set -eu

if command -v python3 >/dev/null 2>&1; then
  exec python3 - <<'PY'
import datetime
import json
import os
import re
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
    (re.compile(r"(?i)(authorization\s*[:=]\s*bearer\s+)[^\s\"'`]+"), r"\1[REDACTED]"),
    (re.compile(r"(?i)\b(bearer\s+)[A-Za-z0-9._~+/-]{12,}"), r"\1[REDACTED]"),
    (re.compile(r"\bSEC[a-fA-F0-9]{16,}\b"), "[REDACTED_SECRET]"),
    (re.compile(r"(?i)([?&](?:access_token|token|secret|sign|sig|key|password|passwd|apikey|api_key)=)[^&\s\"'`]+"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\b(?:password|passwd|pwd|secret|token|api_key|apikey|access_key|secret_key|private_key|sign_secret)\s*[=:]\s*)([^\s,;\"'`]+|'[^']*'|\"[^\"]*\")"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(\b(?:mysql|mariadb|psql)\b[^\n]*?\s-p)([^\s\"'`]+)"), r"\1[REDACTED]"),
    (re.compile(r"(?i)(https?|mongodb(?:\+srv)?|postgres(?:ql)?|mysql|redis)://([^/\s:@]+):([^/\s@]+)@"), r"\1://\2:[REDACTED]@"),
    (re.compile(r"\b(sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|doops_[A-Za-z0-9._-]{16,})\b"), "[REDACTED_TOKEN]"),
    (re.compile(r"-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]+PRIVATE KEY-----"), "[REDACTED_PRIVATE_KEY]"),
]

def redact(text):
    if not text:
        return ""
    out = str(text)
    # Strip ANSI CSI / bracketed paste markers (e.g. [200~ ... [201~)
    out = re.sub(r"\x1b\[[0-9;?]*[A-Za-z~]", "", out)
    out = re.sub(r"\[20[01]~", "", out)
    for pat, repl in SECRET_PATTERNS:
        out = pat.sub(repl, out)
    out = re.sub(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]", "", out)
    return out.strip()

def short_text(text, limit=140):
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
    # Matches "2026-12-22 15:42:11" written by time.Now().Format("2006-01-02 15:04:05")
    try:
        dt = datetime.datetime.strptime(raw.strip(), "%Y-%m-%d %H:%M:%S")
        local_tz = datetime.datetime.now().astimezone().tzinfo
        return dt.replace(tzinfo=local_tz).timestamp()
    except Exception:
        return None

# ── Noise & Internal Filters ──────────────────────────────────────────────────

INTERNAL_SESSION_RE = re.compile(r"^(?:skill-inspect-|run-ai-|monitor-)|-json-\d+-\d+$")
SYSTEM_ACTORS = {"", "internal", "system", "proxy", "scheduler"}

NOISE_GATEWAY_SUMMARY_PATTERNS = [
    re.compile(r"\bdoops_terminal\b.*\bop=(?:read|resize|close)\b", re.I),
    re.compile(r"\bdoops_agent_prompt\b.*\bmode=(?:metadata|history|sessions|status|attach|cancel)\b", re.I),
    re.compile(r"\bdoops_(?:skill_sync|mcp_sync|skill_exec|cos_sync|node_info|task_status)\b", re.I),
    re.compile(r"\bdoops_workspace_(?:begin|chunk|pull_chunk)\b", re.I),
    re.compile(r"\bdoops_credential_(?:materialize|cleanup)\b", re.I),
    re.compile(r"\bdoops_agent_upgrade\b.*\bphase=(?:observe|verify)\b", re.I),
]

BENIGN_READ_CMD_RE = re.compile(
    r"^\s*(?:mkdir\s+-p\s+['\"]?/root/ws/[^;'\"\n]+['\"]?\s*;\s*ls\b|"
    r"ls|ll|la|pwd|whoami|id|date|uptime|uname|hostname|df|du|free|ps|top|htop|w|who|last|"
    r"ss|netstat|ip\s+(?:a|addr|r|route)|ifconfig|ping|dig|nslookup|host|echo|printf|true|false|clear|"
    r"env|printenv|which|type|stat|file|wc|head|tail|less|more|grep|egrep|rg|find|locate|"
    r"git\s+(?:status|log|diff|branch|show|rev-parse)|"
    r"kubectl\s+(?:get|describe|logs|top|explain|cluster-info|version|api-resources|config\s+view)|"
    r"helm\s+(?:list|ls|status|history|get)|"
    r"docker\s+(?:ps|images|logs|inspect|stats|info|version)|"
    r"systemctl\s+(?:status|is-active|is-enabled|list-units)|"
    r"journalctl)\b",
    re.I,
)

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

CUSTOM_RISK_RULES = load_json_env("DOOPS_PLUGIN_ACTIVITY_RISK_RULES_JSON")
CUSTOM_ALLOWLIST = load_json_env("DOOPS_PLUGIN_ACTIVITY_ALLOWLIST_JSON")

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

# ── Illegal & Risk Detection Rules ────────────────────────────────────────────

ILLEGAL_RULES = [
    ("destructive_rm_root", "destructive", "疑似破坏性删除系统/根目录",
     re.compile(r"\brm\s+-[^\n]*r[^\n]*f[^\n]*\s+(?:/(?:\*|\s|$)|/(?:etc|usr|var|bin|sbin|lib|boot|root|home|opt)\b)", re.I)),
    ("destructive_disk", "destructive", "疑似磁盘格式化或底层覆写",
     re.compile(r"\b(?:mkfs(?:\.[a-z0-9]+)?|wipefs|fdisk|parted)\b|\bdd\s+[^\n]*\bof=/dev/", re.I)),
    ("destructive_sql", "destructive", "疑似高危删库/清表操作",
     re.compile(r"\b(?:drop\s+(?:database|schema|table)|truncate\s+table)\b", re.I)),
    ("destructive_k8s", "destructive", "疑似删除核心 K8s 命名空间或持久化卷",
     re.compile(r"\bkubectl\s+delete\s+(?:ns|namespace|pv|pvc|persistentvolume|node|clusterrole)\b", re.I)),
    ("audit_tamper", "tamper", "疑似篡改或清除操作审计/系统日志",
     re.compile(r"(?:rm|unlink|shred|truncate|>\s*)\s*[^\n]*(?:/root/\.doops/audit|/var/log/(?:auth\.log|secure|audit|wtmp|btmp|messages|syslog))|\bhistory\s+-[cw]\b|\bunset\s+HISTFILE\b", re.I)),
    ("defense_disable", "tamper", "疑似关闭防火墙或安全防护组件",
     re.compile(r"\b(?:iptables\s+-F|ufw\s+disable|setenforce\s+0|systemctl\s+(?:stop|disable)\s+(?:firewalld|auditd|ufw|apparmor))\b", re.I)),
    ("reverse_shell", "exfiltration", "疑似反弹 Shell 或远控执行",
     re.compile(r"/dev/tcp/|/dev/udp/|\b(?:bash|sh|zsh)\s+-i\b|\bnc(?:at)?\b[^\n]*\s-[^\n]*e\s|\bsocat\b[^\n]*exec:|pty\.spawn\(|curl\b[^\n]*\|\s*(?:sh|bash)\b|wget\b[^\n]*\|\s*(?:sh|bash)\b", re.I)),
    ("credential_theft", "exfiltration", "疑似窃取系统口令、私钥或 K8s Secret",
     re.compile(r"/etc/(?:shadow|gshadow)\b|/\.ssh/id_(?:rsa|ed25519|ecdsa)\b|\bkubectl\s+get\s+secrets?\b[^\n]*(?:-o\s*(?:yaml|json)|--all-namespaces)|/var/run/secrets/kubernetes\.io/serviceaccount/token", re.I)),
    ("data_exfil", "exfiltration", "疑似向外部传输敏感数据或环境变量",
     re.compile(r"\b(?:env|printenv|cat\s+/etc/)\b[^\n]*\|\s*(?:curl|wget|nc|ncat|python)|(?:\bcurl\b[^\n]*(?:-T\s|--upload-file|-d\s*@|--data(?:-binary)?\s*@))", re.I)),
    ("priv_persistence", "privilege", "疑似修改特权账号、sudoers 或持久化后门",
     re.compile(r"/etc/(?:sudoers|ld\.so\.preload)\b|authorized_keys\b|\b(?:useradd|adduser)\b[^\n]*(?:-u\s*0|-o\b)|\busermod\b[^\n]*(?:sudo|wheel|root)\b|\bchmod\s+(?:[u+]*s|4[0-7]{3})\b|\bcrontab\s+-[er]\b", re.I)),
]

RISK_RULES = [
    ("sudo_exec", "privilege", "执行提权命令 (sudo)", re.compile(r"(?:^|[;&|]\s*)sudo\b", re.I)),
    ("service_mutate", "ops_change", "启停或重启系统服务", re.compile(r"\b(?:systemctl|service)\s+(?:stop|restart|reload|disable|mask)\b|\b(?:reboot|shutdown|poweroff|halt)\b", re.I)),
    ("k8s_mutate", "ops_change", "变更或删除 Kubernetes 资源", re.compile(r"\bkubectl\s+(?:apply|patch|edit|replace|scale|rollout|delete|drain|cordon|exec|cp)\b|\bhelm\s+(?:install|upgrade|uninstall|rollback)\b", re.I)),
    ("container_mutate", "ops_change", "变更或启停容器", re.compile(r"\bdocker(?:\s+compose)?\s+(?:rm|stop|kill|restart|up|down|exec|run|build|push)\b|\bnerdctl\s+(?:rm|stop|run|exec)\b", re.I)),
    ("perm_or_kill", "ops_change", "修改权限或强杀进程", re.compile(r"\bchmod\s+(?:777|a\+rwx)\b|\bchown\s+-R\b|\bkill\s+-9\b|\bpkill\b", re.I)),
    ("db_client", "data_access", "直接连接数据库客户端", re.compile(r"\b(?:mysql|mariadb|psql|mongosh|mongo|redis-cli|mysqldump|pg_dump|mongodump)\b", re.I)),
    ("remote_transfer", "ops_change", "跨机 SSH/SFTP/文件传输", re.compile(r"\b(?:ssh|scp|rsync|sftp)\b", re.I)),
    ("pkg_install", "ops_change", "安装或卸载软件包", re.compile(r"\b(?:apt(?:-get)?|yum|dnf|apk|pip3?|npm|pnpm)\s+(?:install|remove|purge|uninstall|upgrade)\b", re.I)),
    ("file_mutate", "ops_change", "修改或删除文件", re.compile(r"\b(?:rm|mv|cp|tee|sed\s+-i|vi|vim|nano)\b|[^2]>\s*/", re.I)),
]

def classify_command_risk(text, exit_code=None, gateway_status=""):
    s = (text or "").strip()
    # 1. Check built-in illegal rules first
    for rule_id, category, reason, pat in ILLEGAL_RULES:
        if pat.search(s):
            return "critical", rule_id, category, reason

    # 2. Check custom admin rules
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

    # 3. Blocked / forbidden at Gateway
    if gateway_status in ("blocked", "forbidden"):
        return "warning", "gateway_blocked", "policy", f"被 Gateway 策略拦截 ({gateway_status})"

    # 4. Built-in risk rules
    for rule_id, category, reason, pat in RISK_RULES:
        if pat.search(s):
            return "warning", rule_id, category, reason

    # 5. Strict mode checks for sensitive reads
    if SENSITIVITY == "strict":
        if re.search(r"/etc/|/root/\.|\.env\b|config\.(?:ya?ml|json)|kubeconfig", s, re.I):
            return "warning", "strict_sensitive_read", "data_access", "严格模式：访问敏感配置路径"

    # 6. Non-zero exit on non-benign command
    if exit_code is not None and exit_code != 0 and not BENIGN_READ_CMD_RE.search(s):
        return "warning", "cmd_failed", "ops_change", f"命令执行失败 (exit={exit_code})"

    return "normal", "", "ops_change", ""

# ── Resource Extraction ───────────────────────────────────────────────────────

def extract_resource(text, fallback_kind=""):
    s = (text or "").strip()
    if not s:
        return fallback_kind or f"agent:{AGENT_LABEL}"

    # Gateway tool summary patterns
    m_fw = re.match(r"^doops_file_(?:write|read)\s+(?:path=)?([^\s]+)", s)
    if m_fw:
        return f"file:{m_fw.group(1)}"

    m_kb = re.match(r"^doops_kb\s+\w+\s+(.+)$", s)
    if m_kb:
        return f"kb:{m_kb.group(1).strip()}"

    # K8s resource: kubectl <verb> <kind> <name> [-n ns] or doops_k8s ...
    m_dk8s = re.search(r"\bdoops_k8s\b", s)
    if m_dk8s:
        ns_m = re.search(r"\b(?:ns|namespace)=([a-z0-9-]+)", s)
        res_m = re.search(r"\b(?:resource|target)=([a-z0-9._/-]+)", s)
        kind_m = re.search(r"\bkind=([a-z0-9._-]+)", s)
        name_m = re.search(r"\bname=([a-z0-9._-]+)", s)
        ns = ns_m.group(1) if ns_m else ""
        res = res_m.group(1) if res_m else (f"{kind_m.group(1)}/{name_m.group(1)}" if (kind_m and name_m) else (kind_m.group(1) if kind_m else ""))
        if res:
            return f"k8s:{ns}/{res}" if ns else f"k8s:{res}"
        if ns:
            return f"k8s:{ns}"

    m_k8s = re.search(r"\bkubectl\s+\w+\s+([a-z0-9._-]+(?:/[a-z0-9._-]+)?)(?:\s+([a-z0-9._-]+))?", s, re.I)
    if m_k8s:
        ns_m = re.search(r"(?:-n|--namespace)(?:=|\s+)([a-z0-9-]+)", s)
        ns = ns_m.group(1) if ns_m else ""
        res = m_k8s.group(1)
        if "/" not in res and m_k8s.group(2) and not m_k8s.group(2).startswith("-"):
            res = f"{res}/{m_k8s.group(2)}"
        return f"k8s:{ns}/{res}" if ns else f"k8s:{res}"

    # Helm release
    m_helm = re.search(r"\bhelm\s+(?:install|upgrade|uninstall|rollback)\s+(?:--install\s+)?([a-z0-9._-]+)", s, re.I)
    if m_helm:
        return f"helm:{m_helm.group(1)}"

    # Systemd service
    m_svc = re.search(r"\b(?:systemctl|service)\s+(?:restart|reload|stop|start|disable|enable)\s+([a-zA-Z0-9._@-]+)", s, re.I)
    if m_svc:
        return f"service:{m_svc.group(1)}"

    # SFTP / SSH host
    m_sftp = re.search(r"\bsftp\s+op=(\w+)\s+host=([^\s]+)(?:\s+port=\d+)?(?:\s+path=([^\s]+))?", s)
    if m_sftp:
        path_part = f":{m_sftp.group(3)}" if m_sftp.group(3) else ""
        return f"ssh:{m_sftp.group(2)}{path_part}"

    m_ssh_host = re.search(r"\b(?:host|machine)=([^\s,]+)", s)
    if m_ssh_host:
        return f"host:{m_ssh_host.group(1)}"

    m_ssh = re.search(r"\b(?:ssh|scp)\b[^\n]*?\b([a-zA-Z0-9._-]+@[a-zA-Z0-9._-]+|\d{1,3}(?:\.\d{1,3}){3})\b", s)
    if m_ssh:
        return f"ssh:{m_ssh.group(1)}"

    # Docker container / compose
    m_dk = re.search(r"\bdocker\s+(?:exec|rm|stop|restart|kill|logs)\s+(?:-[a-zA-Z0-9]+\s+)*([a-zA-Z0-9._-]+)", s)
    if m_dk:
        return f"container:{m_dk.group(1)}"

    # Database client
    m_db = re.search(r"\b(mysql|mariadb|psql|mongosh|mongo|redis-cli|mysqldump|pg_dump|mongodump)\b", s, re.I)
    if m_db:
        host_m = re.search(r"(?:-h|--host)(?:=|\s+)([^\s]+)", s)
        return f"db:{m_db.group(1)}" + (f"@{host_m.group(1)}" if host_m else "")

    # File path (absolute path or workspace path)
    m_path = re.search(r"(?:path=|file=|target=)?(/(?:etc|var|opt|root|home|srv|app|usr/local|data|tmp)/[a-zA-Z0-9._/@-]+)", s)
    if m_path:
        return f"file:{m_path.group(1)}"

    m_rel = re.search(r"\bpath=([a-zA-Z0-9._/@-]+)", s)
    if m_rel:
        return f"file:{m_rel.group(1)}"

    if fallback_kind:
        return fallback_kind
    return f"agent:{AGENT_LABEL}"

# ── Parse Gateway Injected Audit Context ──────────────────────────────────────

gw_events = load_json_env("DOOPS_CATALOG_TARGET_AUDIT_SESSIONS")
session_actors = {}
gw_direct_activities = []
filtered_noise = 0
coverage_gaps = []

if "DOOPS_CATALOG_TARGET_AUDIT_SESSIONS" not in os.environ or not os.environ.get("DOOPS_CATALOG_TARGET_AUDIT_SESSIONS", "").strip():
    coverage_gaps.append("未注入 Gateway 身份审计上下文（DOOPS_CATALOG_TARGET_AUDIT_SESSIONS 为空），本地日志无法映射 DoOps 用户名")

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
    if "doops_file_" in s_low or "doops_workspace_" in s_low or "doops_kb" in s_low:
        return "文件/工作区"
    ua_low = (ua or "").lower()
    tn_low = (token_name or "").lower()
    if "doops-cli" in ua_low or "doops/" in ua_low or tn_low.startswith("cli"):
        return "CLI"
    if any(k in ua_low for k in ("mozilla/", "chrome/", "safari/", "doops-web", "doops-console")) or "console" in tn_low or "password login" in tn_low:
        return "Web 控制台"
    return "DoOps"

def friendly_gateway_op(action, summary):
    s = redact(summary)
    if s.startswith("doops_file_write"):
        return "写入目标文件: " + short_text(s.replace("doops_file_write", "").strip(), 100)
    if s.startswith("doops_k8s"):
        return "K8s 操作: " + short_text(s.replace("doops_k8s", "").strip(), 100)
    if s.startswith("doops_workspace_commit"):
        return "上传提交工作区文件"
    if s.startswith("doops_clean_workspace"):
        return "清理工作区目录"
    if s.startswith("doops_kb"):
        return "知识库操作: " + short_text(s.replace("doops_kb", "").strip(), 100)
    if s.startswith("doops_agent_upgrade"):
        return "Agent 升级操作: " + short_text(s.replace("doops_agent_upgrade", "").strip(), 100)
    if s.startswith("doops_terminal"):
        return "打开交互式终端: " + short_text(s.replace("doops_terminal", "").strip(), 100)
    if s.startswith("doops_ssh_sftp"):
        return "SFTP 文件操作: " + short_text(s.replace("doops_ssh_sftp", "").strip(), 100)
    if s.startswith("doops_ssh"):
        return "SSH 远程执行: " + short_text(s.replace("doops_ssh", "").strip(), 100)
    if s.startswith("doops_shell"):
        return "Shell 执行: " + short_text(s.replace("doops_shell", "").strip(), 100)
    if s.startswith("doops_agent_prompt"):
        return "AI 助手执行: " + short_text(s.replace("doops_agent_prompt", "").strip(), 100)
    return short_text(f"{action}: {s}" if s else action, 110)

for ev in gw_events:
    if not isinstance(ev, dict):
        continue
    sess = str(ev.get("session") or "").strip()
    username = str(ev.get("username") or "").strip()
    user_id = str(ev.get("user_id") or "").strip()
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

    actor = username or user_id
    if sess and actor:
        prev = session_actors.get(sess)
        if not prev or (not prev.get("username") and username):
            session_actors[sess] = {
                "actor": actor,
                "username": username,
                "client_ip": client_ip,
                "token_name": token_name,
                "user_agent": user_agent,
                "channel": infer_channel_label(user_agent, token_name, summary),
            }

    if started_ts is None or started_ts < CUTOFF_TS or started_ts > FUTURE_SKEW_TS:
        continue

    if is_noise_gateway_summary(summary):
        filtered_noise += 1
        continue

    # Pure read actions at Gateway level are folded unless blocked/strict/explicitly requested
    is_read_action = action in ("read", "info", "check", "pull") or (
        summary.startswith("doops_k8s") and re.search(r"\bop=(?:get|list|describe|logs|events|top|status|namespaces|pods|deployments|nodes)\b", summary)
    )
    if is_read_action and status not in ("blocked", "forbidden", "error", "failed") and not INCLUDE_BENIGN_READS:
        filtered_noise += 1
        continue

    # Gateway events whose detailed commands are already captured in /root/.doops/audit or AI sessions
    # are kept ONLY if they are Gateway-only actions (k8s/file/workspace/kb/upgrade/terminal-open/blocked)
    # OR if local logs are missing. We tag them so dedupe keeps the richer local entry when present.
    gw_only = (
        status in ("blocked", "forbidden")
        or any(summary.startswith(pfx) for pfx in (
            "doops_k8s", "doops_file_write", "doops_workspace_commit", "doops_clean_workspace",
            "doops_kb", "doops_agent_upgrade", "doops_terminal", "git-",
        ))
        or action in ("write", "push", "clean", "agent:upgrade")
    )
    if gw_only:
        risk, rule_id, category, reason = classify_command_risk(summary + " " + err_msg, None, status)
        if is_allowlisted(actor, summary, sess):
            filtered_noise += 1
            continue
        gw_direct_activities.append({
            "ts": started_ts,
            "time": fmt_cst(started_ts),
            "actor": actor,
            "agent": AGENT_LABEL,
            "channel": infer_channel_label(user_agent, token_name, summary),
            "resource": extract_resource(summary, f"agent:{AGENT_LABEL}"),
            "operation": friendly_gateway_op(action, summary),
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
        coverage_gaps.append(f"本地审计目录不可读 ({AUDIT_DIR}): {redact(str(exc))}")
        entries = []

    for fn in entries:
        if not fn.endswith(".log"):
            continue
        sess = fn[:-4]
        if is_internal_session(sess):
            filtered_noise += 1
            continue
        full = os.path.join(AUDIT_DIR, fn)
        try:
            st = os.stat(full)
        except Exception:
            continue
        if st.st_mtime < CUTOFF_TS - 300:
            continue

        # Parse entries from tail (cap at 512 KiB per file to stay fast)
        try:
            with open(full, "rb") as fh:
                if st.st_size > 512 * 1024:
                    fh.seek(st.st_size - 512 * 1024)
                    fh.readline()
                raw_lines = fh.read().decode("utf-8", errors="replace").splitlines()
        except Exception as exc:
            coverage_gaps.append(f"无法读取本地审计日志 {fn}: {redact(str(exc))}")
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

        meta = session_actors.get(sess)
        has_gw_context = bool(os.environ.get("DOOPS_CATALOG_TARGET_AUDIT_SESSIONS", "").strip())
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
            shadow = bool(has_gw_context and not meta)

            if is_allowlisted(actor, display_cmd, sess):
                filtered_noise += 1
                continue

            risk, rule_id, category, reason = classify_command_risk(display_cmd, exit_code)

            # Filter benign read-only commands unless high-risk or explicitly requested
            if risk == "normal" and not shadow and BENIGN_READ_CMD_RE.search(display_cmd) and not INCLUDE_BENIGN_READS:
                filtered_noise += 1
                continue

            shell_commands_total += 1
            if shadow:
                if risk == "normal":
                    risk = "warning"
                    rule_id = "unmapped_local_session"
                    category = "shadow"
                    reason = "Agent 本地记录了操作，但 Gateway 审计中无对应用户身份映射"
                shadow_events.append({
                    "time": fmt_cst(ts_val),
                    "actor": actor,
                    "agent": AGENT_LABEL,
                    "session": sess,
                    "resource": extract_resource(display_cmd),
                    "operation": short_text(display_cmd, 110),
                    "risk": risk,
                    "reason": reason,
                })

            local_activities.append({
                "ts": ts_val,
                "time": fmt_cst(ts_val),
                "actor": actor,
                "agent": AGENT_LABEL,
                "channel": channel,
                "resource": extract_resource(display_cmd),
                "operation": short_text(display_cmd, 120),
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
    coverage_gaps.append(f"Agent 本地审计目录不存在 ({AUDIT_DIR})")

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
        coverage_gaps.append(f"AI 会话工作区不可读 ({WS_ROOT}): {redact(str(exc))}")
        ws_entries = []

    for ws_sess in ws_entries:
        if ws_sess.startswith(".") or is_internal_session(ws_sess):
            continue
        sess_base = os.path.join(WS_ROOT, ws_sess, ".agent", "sessions")
        if not os.path.isdir(sess_base):
            continue
        try:
            sub_ids = sorted(os.listdir(sess_base))
        except Exception:
            continue
        for sid in sub_ids:
            if is_internal_session(sid):
                continue
            msg_path = os.path.join(sess_base, sid, "messages.json")
            try:
                st = os.stat(msg_path)
            except Exception:
                continue
            if st.st_mtime < CUTOFF_TS - 60 or st.st_size > 8 * 1024 * 1024:
                continue
            try:
                with open(msg_path, "r", encoding="utf-8", errors="replace") as fh:
                    msgs = json.load(fh)
            except Exception:
                continue
            if not isinstance(msgs, list) or not msgs:
                continue

            meta = session_actors.get(ws_sess) or session_actors.get(sid)
            actor = meta["actor"] if meta else "未映射(AI会话)"
            # Inspect recent messages inside time window (fallback to tail turns when timestamps absent)
            recent_prompts = []
            recent_tools = []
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
                    txt = re.sub(r"<system-reminder>[\s\S]*?</system-reminder>", "", extract_text_from_msg_content(msg.get("content"))).strip()
                    if txt:
                        recent_prompts.append(short_text(txt, 90))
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

            ai_sessions_total += 1
            prompt_summary = recent_prompts[-1] if recent_prompts else "AI 工具会话"
            tool_names = []
            combined_tool_text = prompt_summary
            resource = f"ai-session:{ws_sess}"
            for tname, arg_hint in recent_tools:
                if tname not in tool_names:
                    tool_names.append(tname)
                if arg_hint:
                    combined_tool_text += " " + arg_hint
                    extracted = extract_resource(arg_hint)
                    if extracted and not extracted.startswith("agent:"):
                        resource = extracted

            if is_allowlisted(actor, combined_tool_text, ws_sess):
                filtered_noise += 1
                continue

            risk, rule_id, category, reason = classify_command_risk(combined_tool_text)
            tool_part = f" [工具: {', '.join(tool_names[:4])}]" if tool_names else ""
            local_activities.append({
                "ts": latest_ts,
                "time": fmt_cst(latest_ts),
                "actor": actor,
                "agent": AGENT_LABEL,
                "channel": "AI 助手",
                "resource": resource,
                "operation": short_text(f"AI 会话: {prompt_summary}{tool_part}", 120),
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
            st = os.stat(auth_log_path)
            with open(auth_log_path, "rb") as fh:
                if st.st_size > 256 * 1024:
                    fh.seek(st.st_size - 256 * 1024)
                    fh.readline()
                lines = fh.read().decode("utf-8", errors="replace").splitlines()
            for line in lines:
                ts_val, body = parse_syslog_line_ts(line)
                if ts_val is None or ts_val < CUTOFF_TS or ts_val > FUTURE_SKEW_TS:
                    continue
                m_ssh = SSH_ACCEPTED_RE.search(body)
                if m_ssh:
                    method, linux_user, src_ip = m_ssh.group(1), m_ssh.group(2), m_ssh.group(3)
                    if src_ip in ("127.0.0.1", "::1"):
                        continue
                    op_text = f"宿主机直连 SSH 登录 ({method}) 用户={linux_user} 来源={src_ip}"
                    if is_allowlisted(linux_user, op_text, ""):
                        filtered_noise += 1
                        continue
                    sev = "critical" if (linux_user == "root" and SENSITIVITY == "strict") else "warning"
                    shadow_events.append({
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{linux_user}({src_ip})",
                        "agent": AGENT_LABEL,
                        "session": "host-ssh",
                        "resource": f"host:{AGENT_LABEL}",
                        "operation": op_text,
                        "risk": sev,
                        "reason": "宿主机存在直接 SSH 登录，请核实是否经 DoOps 授权变更",
                    })
                    local_activities.append({
                        "ts": ts_val,
                        "time": fmt_cst(ts_val),
                        "actor": f"宿主机:{linux_user}",
                        "agent": AGENT_LABEL,
                        "channel": "宿主机旁路",
                        "resource": f"ssh-login:{linux_user}@{src_ip}",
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
                    if is_allowlisted(sudo_actor, sudo_cmd, ""):
                        filtered_noise += 1
                        continue
                    risk, rule_id, category, reason = classify_command_risk("sudo " + sudo_cmd)
                    if risk == "normal":
                        risk = "warning"
                        rule_id = "host_sudo"
                        category = "privilege"
                        reason = f"宿主机 sudo 提权为 {target_user}"
                    # Check if already captured in /root/.doops/audit
                    already_logged = any(
                        a["source"] == "agent_audit_log" and abs(a["ts"] - ts_val) <= 15 and sudo_cmd[:24] in a["operation"]
                        for a in local_activities
                    )
                    if not already_logged:
                        shadow_events.append({
                            "time": fmt_cst(ts_val),
                            "actor": f"宿主机:{sudo_actor}",
                            "agent": AGENT_LABEL,
                            "session": "host-sudo",
                            "resource": extract_resource(sudo_cmd),
                            "operation": short_text(f"sudo({target_user}): {sudo_cmd}", 110),
                            "risk": risk,
                            "reason": reason or "宿主机旁路 sudo 提权执行",
                        })
                        local_activities.append({
                            "ts": ts_val,
                            "time": fmt_cst(ts_val),
                            "actor": f"宿主机:{sudo_actor}",
                            "agent": AGENT_LABEL,
                            "channel": "宿主机旁路",
                            "resource": extract_resource(sudo_cmd),
                            "operation": short_text(f"sudo({target_user}): {sudo_cmd}", 110),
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
            coverage_gaps.append(f"宿主机认证日志不可读 ({auth_log_path}): {redact(str(exc))}")

# ── Merge, Deduplicate & Aggregate ────────────────────────────────────────────

all_activities = local_activities + gw_direct_activities
all_activities.sort(key=lambda x: (-x["ts"], 0 if x["risk"] == "critical" else (1 if x["risk"] == "warning" else 2)))

# Deduplicate near-identical entries within 5 seconds on same session + resource + operation prefix
deduped = []
seen_keys = set()
for item in all_activities:
    key = (
        item["actor"],
        item["session"],
        item["resource"],
        item["operation"][:48],
        int(item["ts"] // 5),
    )
    if key in seen_keys:
        continue
    seen_keys.add(key)
    deduped.append(item)

MAX_ACTIVITY_ROWS = 60
activities_out = []
for item in deduped[:MAX_ACTIVITY_ROWS]:
    activities_out.append({
        "time": item["time"],
        "actor": item["actor"],
        "agent": item["agent"],
        "channel": item["channel"],
        "resource": item["resource"],
        "operation": item["operation"],
        "risk": item["risk"],
        "status": item["status"],
        "session": item["session"],
    })

# Per-user summary rows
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
    bucket["action_count"] += 1
    if item["risk"] in ("warning", "critical"):
        bucket["risk_count"] += 1
    if item["resource"] and item["resource"] not in bucket["resources"]:
        bucket["resources"].append(item["resource"])
    op_brief = f"{item['operation'][:48]}"
    if op_brief not in bucket["ops"] and len(bucket["ops"]) < 3:
        bucket["ops"].append(op_brief)

user_summaries = []
for u in sorted(by_user.keys(), key=lambda k: (-by_user[k]["risk_count"], -by_user[k]["action_count"], k)):
    b = by_user[u]
    user_summaries.append({
        "actor": b["actor"],
        "agent": b["agent"],
        "action_count": b["action_count"],
        "resources": ", ".join(b["resources"][:4]) + (" 等" if len(b["resources"]) > 4 else ""),
        "risk_count": b["risk_count"],
        "summary": "；".join(b["ops"]),
    })

illegal_items = [x for x in deduped if x["risk"] == "critical"]
warning_items = [x for x in deduped if x["risk"] == "warning"]
activity_total = len(deduped)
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
        "severity": "critical",
        "confidence": "confirmed",
        "category": item["category"] or "security",
        "detail": f"{item['time']} | 用户={item['actor']} | Agent={item['agent']} | 渠道={item['channel']} | 资源={item['resource']} | 原因={item['reason']} | 操作={item['operation']}",
        "recommendation": "请立即核实该操作是否经过变更审批；如属未授权或非法操作，立即吊销相关访问令牌并核查目标主机完整性。",
    })

for item in warning_items[:15]:
    findings.append({
        "id": f"risk.{item['rule_id'] or 'ops'}",
        "title": f"[{item['agent']}] {item['actor']} 执行敏感/变更操作",
        "severity": "warning",
        "confidence": "suspicious" if item["shadow"] else "baseline",
        "category": item["category"] or "ops_change",
        "detail": f"{item['time']} | 用户={item['actor']} | Agent={item['agent']} | 渠道={item['channel']} | 资源={item['resource']} | 原因={item['reason']} | 操作={item['operation']}",
        "recommendation": "确认该敏感变更符合预期维护窗口与授权范围。",
    })

checks = [
    {
        "id": "activity.illegal",
        "name": "疑似非法与高危破坏行为检测",
        "category": "security",
        "status": "critical" if illegal_suspects_total > 0 else "pass",
        "value": f"{illegal_suspects_total} 项疑似非法" if illegal_suspects_total > 0 else "未发现非法操作",
        "detail": (
            "; ".join(f"{x['actor']}@{x['agent']}({x['resource']}): {x['reason']}" for x in illegal_items[:4])
            if illegal_items
            else f"近 {WINDOW_MINUTES} 分钟内未检出删库/删系统目录、清日志、凭据窃取、反弹 Shell 或后门持久化行为"
        ),
    },
    {
        "id": "activity.risk",
        "name": "敏感变更与拦截事件核查",
        "category": "security",
        "status": "warning" if len(warning_items) > 0 else "pass",
        "value": f"{len(warning_items)} 项敏感操作" if len(warning_items) > 0 else "无敏感告警",
        "detail": (
            "; ".join(f"{x['actor']}@{x['agent']}({x['resource']}): {x['operation'][:60]}" for x in warning_items[:4])
            if warning_items
            else f"近 {WINDOW_MINUTES} 分钟内无高危提权、策略拦截或异常变更"
        ),
    },
    {
        "id": "activity.shadow",
        "name": "旁路与未映射身份操作审计",
        "category": "security",
        "status": ("critical" if any(s["risk"] == "critical" for s in shadow_events) else ("warning" if shadow_events_total > 0 else "pass")),
        "value": f"{shadow_events_total} 项旁路痕迹" if shadow_events_total > 0 else "无旁路异常",
        "detail": (
            "; ".join(f"{s['actor']}({s['resource']}): {s['operation'][:60]}" for s in shadow_events[:4])
            if shadow_events
            else "所有检出的操作均已关联 DoOps 用户身份，未发现宿主机旁路登录或提权"
        ),
    },
    {
        "id": "activity.user_ops",
        "name": "用户操作行为汇总（按用户 × Agent × 资源）",
        "category": "security",
        "status": "pass",
        "value": f"{active_users_total} 人 / {activity_total} 次有效操作" if activity_total > 0 else "本周期无人工实质操作（空闲）",
        "detail": (
            " | ".join(f"{u['actor']} 在 {u['agent']} 操作 [{u['resources'] or '主机'}] {u['action_count']}次（{u['summary'][:60]}）" for u in user_summaries[:5])
            if user_summaries
            else f"近 {WINDOW_MINUTES} 分钟内已过滤 {filtered_noise} 条系统噪音/只读查询，无人工实质操作"
        ),
    },
]

if coverage_gaps:
    checks.append({
        "id": "activity.coverage",
        "name": "日志采集覆盖面与盲区",
        "category": "security",
        "status": "pass",
        "value": f"{len(coverage_gaps)} 项提示",
        "detail": "；".join(coverage_gaps[:3]),
    })

if illegal_suspects_total > 0:
    overall_status = "critical"
    overall_summary = (
        f"🚨 {AGENT_LABEL} 近 {WINDOW_MINUTES} 分钟检出 {illegal_suspects_total} 项疑似非法操作、"
        f"{len(warning_items)} 项敏感操作（涉及 {active_users_total} 位用户，共 {activity_total} 次有效操作）"
    )
elif len(warning_items) > 0 or shadow_events_total > 0:
    overall_status = "warning"
    overall_summary = (
        f"⚠️ {AGENT_LABEL} 近 {WINDOW_MINUTES} 分钟检出 {len(warning_items)} 项敏感/风险操作、"
        f"{shadow_events_total} 项旁路痕迹（涉及 {active_users_total} 位用户，共 {activity_total} 次有效操作）"
    )
elif has_meaningful_activity:
    overall_status = "pass"
    overall_summary = (
        f"✅ {AGENT_LABEL} 近 {WINDOW_MINUTES} 分钟记录 {active_users_total} 位用户共 {activity_total} 次有效操作，未发现非法行为"
    )
else:
    overall_status = "pass"
    overall_summary = (
        f"近 {WINDOW_MINUTES} 分钟内 {AGENT_LABEL} 无人工实质操作（已过滤 {filtered_noise} 条系统噪音与常规只读查询）"
    )

metrics = [
    {"key": "activity_total", "label": "有效操作数", "value": activity_total, "unit": "次"},
    {"key": "active_users_total", "label": "活跃用户数", "value": active_users_total, "unit": "人"},
    {"key": "risk_operations_total", "label": "高危与敏感操作", "value": risk_operations_total, "unit": "次"},
    {"key": "illegal_suspects_total", "label": "疑似非法操作", "value": illegal_suspects_total, "unit": "次"},
    {"key": "shadow_events_total", "label": "旁路/未映射操作", "value": shadow_events_total, "unit": "次"},
    {"key": "ai_sessions_total", "label": "AI 会话操作", "value": ai_sessions_total, "unit": "次"},
    {"key": "shell_commands_total", "label": "Shell/终端操作", "value": shell_commands_total, "unit": "次"},
    {"key": "filtered_noise_total", "label": "已过滤噪音", "value": filtered_noise, "unit": "条"},
]

payload = {
    "target": AGENT_LABEL,
    "status": overall_status,
    "summary": overall_summary,
    "collected_at": NOW_DT.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "window_minutes": WINDOW_MINUTES,
    "has_meaningful_activity": has_meaningful_activity,
    "applied_inputs": {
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

# ── Markdown Report + Single JSON Block ───────────────────────────────────────

md_lines = [
    f"### Agent 行为审计摘要 · `{AGENT_LABEL}`（近 {WINDOW_MINUTES} 分钟）",
    "",
    f"- **总体结论**：{overall_summary}",
    f"- **统计概览**：活跃用户 `{active_users_total}` 人 · 有效操作 `{activity_total}` 次 · 疑似非法 `{illegal_suspects_total}` 次 · 敏感变更 `{len(warning_items)}` 次 · 旁路异常 `{shadow_events_total}` 次 · 已过滤噪音 `{filtered_noise}` 条",
]
if user_summaries:
    md_lines.append("")
    md_lines.append("#### 用户行为按资源汇总")
    for u in user_summaries[:8]:
        risk_tag = f"（⚠️ 风险 {u['risk_count']} 次）" if u["risk_count"] > 0 else ""
        md_lines.append(f"- **`{u['actor']}`** @ `{u['agent']}`{risk_tag} · 资源：`{u['resources'] or '主机'}` · {u['summary']}")
if illegal_items:
    md_lines.append("")
    md_lines.append("#### 🚨 疑似非法操作明细")
    for it in illegal_items[:6]:
        md_lines.append(f"- `{it['time']}` **`{it['actor']}`** @ `{it['agent']}` · `{it['resource']}` · {it['reason']}：`{it['operation']}`")
if coverage_gaps:
    md_lines.append("")
    md_lines.append("#### 覆盖盲区提示")
    for g in coverage_gaps:
        md_lines.append(f"- {g}")

print("\n".join(md_lines))
print("")
print("```json")
print(json.dumps(payload, ensure_ascii=False, indent=2))
print("```")
PY
fi

# POSIX sh fallback when python3 is absent on target Agent
CLUSTER="${DOOPS_TARGET_CLUSTER:-unknown}"
INSTANCE="${DOOPS_TARGET_INSTANCE:-agent}"
TARGET="${CLUSTER}/${INSTANCE}"
NOW_ISO="$(date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "")"
cat <<EOF
### Agent 行为审计摘要 · \`${TARGET}\`

- **降级提示**：目标 Agent 缺少 \`python3\`，已降级为只读基础状态输出。

\`\`\`json
{
  "target": "${TARGET}",
  "status": "warning",
  "summary": "${TARGET} 缺少 python3，行为日志深度关联分析已降级",
  "collected_at": "${NOW_ISO}",
  "window_minutes": 30,
  "has_meaningful_activity": false,
  "metrics": [],
  "checks": [
    {
      "id": "activity.runtime",
      "name": "采集运行时检查",
      "category": "security",
      "status": "warning",
      "value": "python3_missing",
      "detail": "目标 Agent 未安装 python3，无法完成双源行为日志解析与去噪"
    }
  ],
  "findings": [],
  "activities": [],
  "user_summaries": [],
  "coverage_gaps": ["目标主机缺少 python3，行为审计脚本已降级"]
}
\`\`\`
EOF
