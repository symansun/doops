#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }
escj() { printf '%s' "${1:-}" | tr '\r\n\t' '   ' | sed 's/\\/\\\\/g; s/"/\\"/g'; }

# POSIX sh fallback when python3 is unavailable (older CentOS 7 / minimal Linux images).
if ! command -v python3 >/dev/null 2>&1; then
  ETC_ROOT="${DOOPS_SEC_ETC_ROOT:-/etc}"
  PROC_ROOT="${DOOPS_SEC_PROC_ROOT:-/proc}"
  HOST_NAME="$(hostname 2>/dev/null || printf 'unknown')"
  MINING_HITS=0
  PROC_HITS=0
  PRELOAD_HITS=0
  UID0_HITS=0
  PERSIST_HITS=0
  SSH_CRIT_HITS=0
  SSH_BASE_HITS=0
  SSH_HITS=0
  MINING_DETAIL=""
  PROC_DETAIL=""
  PERSIST_DETAIL=""
  SSH_DETAIL=""
  FINDINGS_JSON=""
  COVERAGE_GAPS_JSON='{"module":"runtime","reason":"目标主机未安装 python3，已降级 POSIX sh 模式","impact":"SSH 登录日志审计、容器与补丁基线未覆盖"}'
  join_lines() {
    sep="$1"
    awk -v sep="$sep" 'length($0)>0 { if (out != "") out = out sep $0; else out = $0 } END { printf "%s", out }'
  }
  append_finding() {
    if [ -n "$FINDINGS_JSON" ]; then
      FINDINGS_JSON="${FINDINGS_JSON},$1"
    else
      FINDINGS_JSON="$1"
    fi
  }
  append_gap() {
    COVERAGE_GAPS_JSON="${COVERAGE_GAPS_JSON},$1"
  }

  PS_OUT=""
  PS_OK=0
  if command -v ps >/dev/null 2>&1; then
    PS_OUT="$(ps -eo pid=,comm=,args= 2>/dev/null || true)"
    if [ -z "$PS_OUT" ]; then
      PS_OUT="$(ps -o pid,comm,args 2>/dev/null | sed '1d' || true)"
    fi
    if [ -n "$PS_OUT" ]; then
      PS_OK=1
    fi
  fi
  if [ "$PS_OK" -eq 1 ]; then
    M_LINE="$(printf '%s\n' "$PS_OUT" | grep -Eiv 'inspect\.sh' | grep -Ei '(^|[/[:space:]_.-])(xmrig|xmr-stak|minerd|cpuminer|ethminer|peakminer|kinsing|kdevtmpfsi|kworkerds|watchbog|c3pool|moneroocean|stratum\+|stratum2\+)' | head -n 3 || true)"
    if [ -n "$M_LINE" ]; then
      MINING_HITS="$(printf '%s\n' "$M_LINE" | wc -l | tr -d ' ')"
      MINING_DETAIL="$(printf '%s\n' "$M_LINE" | awk '{print $2 "(pid=" $1 ")"}' | join_lines ';')"
      append_finding "$(printf '{"category":"mining","root_cause":"mining","severity":"critical","signal_class":"incident","confidence":"confirmed","comm":"miner","reason":"检测到疑似挖矿进程：%s"}' "$(escj "$MINING_DETAIL")")"
    fi
    R_LINE="$(printf '%s\n' "$PS_OUT" | grep -Eiv 'inspect\.sh' | grep -Ei '(/dev/tcp/|bash -i|sh -i|nc -e|ncat -e|socat .*exec:|mkfifo /tmp/)' | head -n 3 || true)"
    if [ -n "$R_LINE" ]; then
      PROC_HITS="$(printf '%s\n' "$R_LINE" | wc -l | tr -d ' ')"
      PROC_DETAIL="$(printf '%s\n' "$R_LINE" | awk '{print $2 "(pid=" $1 ")"}' | join_lines ';')"
      append_finding "$(printf '{"category":"process","root_cause":"process","severity":"critical","signal_class":"incident","confidence":"confirmed","comm":"shell","reason":"检测到疑似反弹 Shell 进程：%s"}' "$(escj "$PROC_DETAIL")")"
    fi
  else
    append_gap '{"module":"process","reason":"ps 不可用或输出为空（POSIX sh / BusyBox 模式）","impact":"挖矿与异常进程检测未覆盖"}'
  fi

  if [ -f "$ETC_ROOT/ld.so.preload" ] && grep -Eqv '^[[:space:]]*(#|$)' "$ETC_ROOT/ld.so.preload" 2>/dev/null; then
    PRELOAD_HITS=1
    PERSIST_HITS=$((PERSIST_HITS + 1))
    PERSIST_DETAIL="${PERSIST_DETAIL}ld.so.preload非空; "
    append_finding '{"category":"persistence","root_cause":"persistence","severity":"critical","signal_class":"incident","confidence":"confirmed","comm":"ld.so.preload","reason":"/etc/ld.so.preload 非空，疑似动态库劫持 Rootkit"}'
  fi
  if [ -f "$ETC_ROOT/passwd" ]; then
    EXTRA_UID0="$(awk -F: '$3 == 0 && $1 != "root" {print $1}' "$ETC_ROOT/passwd" 2>/dev/null | join_lines ',' || true)"
    if [ -n "$EXTRA_UID0" ]; then
      UID0_HITS=1
      PERSIST_HITS=$((PERSIST_HITS + 1))
      UID0_CTX=""
      if [ "$PS_OK" -eq 1 ]; then
        FIRST_U="${EXTRA_UID0%%,*}"
        TAB_CHAR="$(printf '\t')"
        MATCH_PS="$(printf '%s\n' "$PS_OUT" | grep -Fiv -- 'inspect.sh' | grep -Fi -- "$FIRST_U" | head -n 2 | awk '{print $1 "\t" $2}' | while IFS="$TAB_CHAR" read -r mpid mcomm; do
          [ -z "$mpid" ] && continue
          mexe=""
          if [ -L "${PROC_ROOT}/${mpid}/exe" ] && command -v readlink >/dev/null 2>&1; then
            mexe="$(readlink "${PROC_ROOT}/${mpid}/exe" 2>/dev/null || true)"
          fi
          if [ -n "$mexe" ]; then
            printf '%s(pid=%s, exe=%s)\n' "$mcomm" "$mpid" "$mexe"
          else
            printf '%s(pid=%s)\n' "$mcomm" "$mpid"
          fi
        done | join_lines '; ' || true)"
        if [ -n "$MATCH_PS" ]; then
          UID0_CTX="关联进程: ${MATCH_PS}"
        fi
      fi
      UID0_HOME="$(awk -F: '$3 == 0 && $1 != "root" {print $1 ":" $6 ":" $7}' "$ETC_ROOT/passwd" 2>/dev/null | head -n 3 | join_lines ',' || true)"
      if [ -n "$UID0_HOME" ]; then
        UID0_CTX="${UID0_CTX:+${UID0_CTX}; }passwd=${UID0_HOME}"
      fi
      PERSIST_DETAIL="${PERSIST_DETAIL}发现非 root 特权账号 (UID=0)：${EXTRA_UID0}${UID0_CTX:+（${UID0_CTX}）}; "
      append_finding "$(printf '{"category":"persistence","root_cause":"persistence","severity":"medium","signal_class":"candidate","confidence":"suspicious","comm":"%s","title":"发现非 root 特权账号 (UID=0)：%s","reason":"发现非 root 特权账号 (UID=0)：%s","context":"%s"}' "$(escj "$EXTRA_UID0")" "$(escj "$EXTRA_UID0")" "$(escj "$EXTRA_UID0")" "$(escj "$UID0_CTX")")"
    fi
  fi
  if [ -f "$ETC_ROOT/ssh/sshd_config" ]; then
    if grep -Eiq '^[[:space:]]*PermitEmptyPasswords[[:space:]]+yes([[:space:]]|#|$)' "$ETC_ROOT/ssh/sshd_config" 2>/dev/null; then
      SSH_CRIT_HITS=1
      SSH_HITS=$((SSH_HITS + 1))
      SSH_DETAIL="${SSH_DETAIL}PermitEmptyPasswords=yes; "
      append_finding '{"category":"ssh","root_cause":"ssh","severity":"critical","signal_class":"incident","confidence":"confirmed","comm":"sshd","reason":"PermitEmptyPasswords 为 yes（严重高危，必须立即关闭）"}'
    fi
    if grep -Eiq '^[[:space:]]*PermitRootLogin[[:space:]]+yes([[:space:]]|#|$)' "$ETC_ROOT/ssh/sshd_config" 2>/dev/null; then
      SSH_BASE_HITS=1
      SSH_HITS=$((SSH_HITS + 1))
      SSH_DETAIL="${SSH_DETAIL}PermitRootLogin=yes; "
      append_finding '{"category":"ssh","root_cause":"ssh","severity":"low","signal_class":"baseline","confidence":"baseline","comm":"sshd","reason":"PermitRootLogin 为 yes（常规 SSH 基线建议改为 prohibit-password 或 no）"}'
    fi
  fi

  RISK_TOTAL=$((MINING_HITS + PROC_HITS + PRELOAD_HITS + SSH_CRIT_HITS))
  OVERALL="pass"
  if [ "$MINING_HITS" -gt 0 ] || [ "$PROC_HITS" -gt 0 ] || [ "$PRELOAD_HITS" -gt 0 ] || [ "$SSH_CRIT_HITS" -gt 0 ]; then
    OVERALL="critical"
  fi
  if [ "$PS_OK" -eq 0 ]; then
    M_ST="info"; M_SIG="coverage_gap"; M_VAL="未采集"; MINING_DETAIL="ps 不可用或输出为空，挖矿进程检测未覆盖（POSIX sh 模式）"
    P_ST="info"; P_SIG="coverage_gap"; P_VAL="未采集"; PROC_DETAIL="ps 不可用或输出为空，异常进程检测未覆盖（POSIX sh 模式）"
  else
    M_ST="pass"; M_SIG=""; [ "$MINING_HITS" -gt 0 ] && M_ST="critical" && M_SIG="incident"
    P_ST="pass"; P_SIG=""; [ "$PROC_HITS" -gt 0 ] && P_ST="critical" && P_SIG="incident"
    M_VAL="${MINING_HITS} 个"
    P_VAL="${PROC_HITS} 个"
  fi
  PE_ST="pass"; PE_SIG=""
  if [ "$PRELOAD_HITS" -gt 0 ]; then
    PE_ST="critical"; PE_SIG="incident"
  elif [ "$UID0_HITS" -gt 0 ]; then
    PE_ST="info"; PE_SIG="candidate"
  fi
  S_ST="pass"; S_SIG=""
  if [ "$SSH_CRIT_HITS" -gt 0 ]; then
    S_ST="critical"; S_SIG="incident"
  elif [ "$SSH_BASE_HITS" -gt 0 ]; then
    S_ST="info"; S_SIG="baseline"
  fi
  CONF_ST="pass"; [ "$RISK_TOTAL" -gt 0 ] && CONF_ST="critical"
  METRICS_JSON="$(printf '{"key":"sec_risk_total","label":"风险项合计","value":%d,"unit":"项","status":"%s"},{"key":"sec_confirmed_risks","label":"高确信风险","value":%d,"unit":"项","status":"%s"}' "$RISK_TOTAL" "$OVERALL" "$RISK_TOTAL" "$CONF_ST")"
  if [ "$PS_OK" -eq 1 ]; then
    METRICS_JSON="${METRICS_JSON},$(printf '{"key":"sec_mining_suspects","label":"疑似挖矿进程","value":%d,"unit":"个","status":"%s"},{"key":"sec_process_anomalies","label":"异常隐匿进程","value":%d,"unit":"个","status":"%s"}' "$MINING_HITS" "$M_ST" "$PROC_HITS" "$P_ST")"
  fi
  METRICS_JSON="${METRICS_JSON},$(printf '{"key":"sec_persistence_hits","label":"持久化后门线索","value":%d,"unit":"项","status":"%s"}' "$PERSIST_HITS" "$PE_ST")"
  SUMMARY="POSIX sh 降级模式完成核心安全采集（主机 ${HOST_NAME}，无 python3）：硬告警 ${RISK_TOTAL} 项，待 AI 研判线索 ${UID0_HITS} 项"

  cat <<MD
## 主机安全与合规治理报告（POSIX sh 降级模式）

- **综合状态**：\`${OVERALL}\`
- **结论摘要**：${SUMMARY}

\`\`\`json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"host":{"hostname":"%s"},"status":"%s","summary":"%s","runtime_mode":"posix_sh_fallback","metrics":[%s],"checks":[{"id":"sec.runtime","name":"安全巡检运行环境","category":"security","status":"info","signal_class":"coverage_gap","value":"POSIX sh 降级","detail":"目标主机未安装 python3，已降级为 POSIX sh 模式执行核心安全采集（日志审计、容器与补丁未覆盖）"},{"id":"sec.mining","name":"挖矿与异常临时进程扫描","category":"security","status":"%s","signal_class":"%s","value":"%s","detail":"%s"},{"id":"sec.process","name":"异常与隐匿进程扫描","category":"security","status":"%s","signal_class":"%s","value":"%s","detail":"%s"},{"id":"sec.persistence","name":"持久化与特权账号检查","category":"security","status":"%s","signal_class":"%s","value":"%d 项","detail":"%s"},{"id":"sec.ssh","name":"SSH 加固配置基线","category":"security","status":"%s","signal_class":"%s","value":"%d 项缺口","detail":"%s"}],"findings":[%s],"coverage_gaps":[%s]}\n' \
    "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")" \
    "$(escj "$HOST_NAME")" \
    "$OVERALL" "$(escj "$SUMMARY")" \
    "$METRICS_JSON" \
    "$M_ST" "$M_SIG" "$(escj "$M_VAL")" "$(escj "${MINING_DETAIL:-未发现挖矿特征（POSIX sh 模式）}")" \
    "$P_ST" "$P_SIG" "$(escj "$P_VAL")" "$(escj "${PROC_DETAIL:-未发现反弹 Shell 特征（POSIX sh 模式）}")" \
    "$PE_ST" "$PE_SIG" "$PERSIST_HITS" "$(escj "${PERSIST_DETAIL:-未发现 ld.so.preload 或额外 UID=0 账号}")" \
    "$S_ST" "$S_SIG" "$SSH_HITS" "$(escj "${SSH_DETAIL:-未发现 SSH 弱配置或未安装 sshd}")" \
    "$FINDINGS_JSON" \
    "$COVERAGE_GAPS_JSON"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import hashlib
import ipaddress
import json
import os
import re
import shutil
import subprocess
from collections import Counter
from datetime import datetime, timedelta, timezone

COMPACT_JSON_THRESHOLD_BYTES = 12 * 1024  # 超过 12 KiB 切换紧凑单行 JSON，兼顾 AI 工具 16 KiB 缓冲；不丢字段


def _env_bool(name, default):
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")


def _env_csv_set(name):
    raw = os.environ.get(name, "").strip()
    if not raw:
        return set()
    return {x.strip().lower() for x in raw.split(",") if x.strip()}


CHECK_PROXY = _env_bool("DOOPS_INPUT_CHECK_PROXY", True)
CHECK_UPDATES = _env_bool("DOOPS_INPUT_CHECK_UPDATES", True)
SENSITIVITY = os.environ.get("DOOPS_INPUT_SENSITIVITY", "standard").strip().lower()
if SENSITIVITY not in ("standard", "strict"):
    SENSITIVITY = "standard"
PROFILE = os.environ.get("DOOPS_INPUT_PROFILE", "standard").strip().lower()
if PROFILE not in ("quick", "standard"):
    PROFILE = "standard"

def _parse_plugin_allowlist(plugin_env, field_key, legacy_input_env):
    vals = set()
    raw_json = os.environ.get(plugin_env + "_JSON", "").strip()
    if raw_json:
        try:
            items = json.loads(raw_json)
            if isinstance(items, list):
                for item in items[:64]:
                    if isinstance(item, dict):
                        v = str(item.get(field_key) or "").strip().lower()
                        if v:
                            vals.add(v)
        except Exception:
            pass
    vals.update(_env_csv_set(plugin_env))
    vals.update(_env_csv_set(legacy_input_env))
    return vals


ALLOW_PROCS = _parse_plugin_allowlist("DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS", "comm", "DOOPS_INPUT_ALLOWLIST_PROCESSES")
ALLOW_PORTS = _parse_plugin_allowlist("DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS", "port", "DOOPS_INPUT_ALLOWLIST_PORTS")

# Overridable roots for deterministic read-only unit tests (default to real host roots).
PROC_ROOT = os.environ.get("DOOPS_SEC_PROC_ROOT", "/proc")
ETC_ROOT = os.environ.get("DOOPS_SEC_ETC_ROOT", "/etc")
VAR_ROOT = os.environ.get("DOOPS_SEC_VAR_ROOT", "/var")
ROOT_HOME = os.environ.get("DOOPS_SEC_ROOT_HOME", "/root")
OPT_ROOT = os.environ.get("DOOPS_SEC_OPT_ROOT", "/opt")
SYSTEMD_ROOTS = [
    p for p in os.environ.get(
        "DOOPS_SEC_SYSTEMD_ROOTS",
        "/etc/systemd/system:/usr/lib/systemd/system:/lib/systemd/system",
    ).split(":") if p
]
CHECK_DOCKER = _env_bool("DOOPS_SEC_CHECK_DOCKER", True)
SENSITIVE_EXPOSED_PORTS = {"3306", "5432", "6379", "2377", "7946", "9001", "9200", "15672", "27017", "3000"}
TUNNEL_CONFIG_DIRS = ("frp", "nps", "chisel", "cloudflared", "rathole")
TUNNEL_UNIT_RE = re.compile(
    r"^(?:frpc|frps|nps|npc|chisel|cloudflared|rathole|ew_for_linux)(?:[-_.].*)?\.(?:service|timer)$",
    re.IGNORECASE,
)

MINER_PATTERNS = (
    "xmrig", "xmr-stak", "xmrstak", "minerd", "cpuminer", "ethminer",
    "cgminer", "bfgminer", "ccminer", "t-rex", "nbminer", "gminer",
    "lolminer", "phoenixminer", "nanominer", "teamredminer", "srbminer",
    "bzminer", "rigel", "onezerominer", "dynexsolve", "aleo-prover",
    "peakminer", "kinsing", "kdevtmpfsi", "kthreaddk", "kworkerds",
    "watchbog", "c3pool", "moneroocean", "cryptonight", "coinhive",
    "minergate", "nicehash", "unmineable", "hellminer", "verusminer",
    "wildrig", "qubic-miner", "ore-miner",
)
MINER_BIN_RE = re.compile(
    r"(^|[/\s_.-])(" + "|".join(re.escape(x) for x in MINER_PATTERNS) + r")(?:[._-][0-9a-z_-]{1,24})?($|[/\s_.-])",
    re.IGNORECASE,
)
MINER_ARG_RE = re.compile(
    r"stratum2?\+(?:tcp|ssl)://|"
    r"--donate-level(?:=|\s)|--randomx|--rig-id(?:=|\s)|"
    r"--coin(?:=|\s+)(?:monero|xmr|eth|etc|rvn|ergo|kaspa|zephyr|aleo|pearl)\b|"
    r"--algo(?:rithm)?(?:=|\s+)(?:randomx|rx/|cn/|cryptonight|ethash|etchash|kawpow|pearlhash|autolykos2?|kheavyhash)\b|"
    r"\b(?:supportxmr|minexmr|xmrpool|c3pool|moneroocean|nanopool|f2pool|hashvault|herominers|2miners|poolin|antpool|viabtc|nicehash|unmineable|woolypooly|flexpool|ethermine)\.(?:com|org|net|io|me|cc|xyz)\b|"
    r"f0VMRg[A-Za-z0-9+/=]{20,}",
    re.IGNORECASE,
)

# Reverse shell & fileless dropper signatures (SigmaHQ / hw_toolkit distilled).
REVERSE_SHELL_RE = re.compile(
    r"(?:bash|sh|zsh|dash)\s+-i\s+.*(?:/dev/tcp/|/dev/udp/|>&\s*/dev/tcp/)|"
    r"/dev/tcp/\d{1,3}(?:\.\d{1,3}){3}/\d+|"
    r"\b(?:nc|ncat|netcat)\b[^|;\n]*\s+(?:-e|-c)\s+(?:/bin/)?(?:ba)?sh\b|"
    r"\bsocat\b[^|;\n]*\bexec:(?:/bin/)?(?:ba)?sh\b|"
    r"\bpython[23]?\s+-c\b[^\n]*\bsocket\b[^\n]*\bconnect\b[^\n]*\b(?:dup2|subprocess|pty\.spawn)\b|"
    r"\bperl\s+-e\b[^\n]*\bsocket\b[^\n]*\bexec\b|"
    r"\bmkfifo\s+/tmp/[^\s;]+[^\n]*\b(?:nc|ncat|telnet)\b",
    re.IGNORECASE,
)

# Kernel-thread names commonly spoofed by Linux malware / rootkits when running in userspace.
KERNEL_THREAD_SPOOF_RE = re.compile(
    r"^\[?(?:kworker|ksoftirqd|migration|kthreadd|rcu_sched|rcu_bh|kswapd|kauditd)(?:/\S+)?\]?$",
    re.IGNORECASE,
)

# Malicious downloader / fileless persistence patterns inside cron / rc.local.
CRON_MALICIOUS_RE = re.compile(
    r"(?:curl|wget)\s+[^#\n]*\|\s*(?:sudo\s+)?(?:ba|da|z)?sh\b|"
    r"base64\s+(?:-d|--decode)\s*[^#\n]*\|\s*(?:ba|da|z)?sh\b|"
    r"/dev/tcp/\d{1,3}(?:\.\d{1,3}){3}/\d+|"
    r"(?:/tmp|/dev/shm|/var/tmp)/\.[A-Za-z0-9._-]+",
    re.IGNORECASE,
)

GPU_MINER_UTIL_MIN = 85.0
GPU_MINER_MEM_MAX_PCT = 5.0
GPU_MINER_MEM_MAX_MIB = 512.0
CPU_LOW_MEM_MAX_MIB = 256.0
CPU_ANOMALY_MIN_ETIMES = 120
RANDOMX_LOCKED_MEM_MIN_MIB = 256.0

BENIGN_CPU_COMMS = {
    "cc1", "cc1plus", "gcc", "g++", "clang", "clang++", "ld", "lld", "as",
    "go", "compile", "link", "rustc", "cargo", "javac", "cmake", "make", "ninja",
    "gzip", "pigz", "zstd", "xz", "bzip2", "tar", "ffmpeg", "systemd", "kubelet",
    "kube-apiserver", "kube-controller", "kube-scheduler", "etcd", "containerd",
    "dockerd", "runc", "calico-node", "coredns", "prometheus", "nginx", "envoy",
}
BENIGN_LARGE_MEM_COMMS = {
    "mysqld", "mariadbd", "postgres", "redis-server", "mongod",
    "clickhouse-serv", "java", "beam.smp", "qemu-system-x86",
    "tritonserver", "ollama", "vllm", "minio",
}
TRUSTED_OPT_PREFIXES = (
    "/opt/conda/", "/opt/nvidia/", "/opt/cuda/", "/opt/venv/", "/opt/pytorch/",
    "/opt/tritonserver/", "/opt/vllm/", "/opt/ollama/", "/opt/intel/", "/opt/rocm/",
    "/opt/containerd/", "/opt/cni/", "/opt/google/", "/opt/aws/", "/opt/qcloud/",
    "/opt/aegis/", "/opt/java/", "/opt/jdk/", "/opt/node/", "/opt/go/", "/opt/python/",
)
PROTECTED_OPT_DIRNAMES = {
    "containerd", "cni", "nvidia", "cuda", "conda", "intel", "rocm", "google",
    "aws", "azure", "qcloud", "alibaba", "aegis", "tencent", "java", "jdk",
}
SYSTEM_BIN_PREFIXES = (
    "/usr/bin/", "/usr/sbin/", "/usr/lib/", "/usr/lib64/", "/usr/libexec/",
    "/bin/", "/sbin/", "/lib/", "/lib64/",
)
TEMP_EXEC_PREFIXES = ("/tmp/", "/var/tmp/", "/dev/shm/", "/run/shm/", "/memfd:")

PROXY_NAMES = (
    "clash", "mihomo", "v2ray", "xray", "sing-box",
    "frpc", "frps", "nps", "npc", "trojan", "ss-local", "shadowsocks", "ngrok",
    "chisel", "gost", "rathole", "cloudflared", "ew_for_linux",
)
PROXY_PORTS = {"1080", "3128", "7890", "7891", "8118", "10808", "20170"}
SUSPICIOUS_OUTBOUND_PORTS = {"3333", "4444", "5555", "14444", "45700"}


def is_untrusted_exe(path):
    if not path:
        return False
    p = path.strip()
    is_del = p.endswith(" (deleted)")
    bp = p[:-10].strip() if is_del else p
    if bp.startswith(TEMP_EXEC_PREFIXES):
        return True
    if is_del:
        return not bp.startswith(SYSTEM_BIN_PREFIXES)
    if bp.startswith("/opt/") and not bp.startswith(TRUSTED_OPT_PREFIXES):
        if re.search(r"/(?:venv|\.venv|conda|miniconda\d*|anaconda\d*|env)/bin/(?:python[\d.]*|node|java)$", bp):
            return False
        return True
    return os.path.basename(bp.split(" ", 1)[0]).startswith(".")


def read_proc_extra(pid):
    out = {"exe": "", "ppid": "", "vmlck_mib": 0.0, "anon_huge_mib": 0.0}
    if not str(pid).isdigit():
        return out
    pdir = os.path.join(PROC_ROOT, str(pid))
    try:
        out["exe"] = os.readlink(os.path.join(pdir, "exe"))
    except Exception:
        pass
    try:
        with open(os.path.join(pdir, "status"), "r", encoding="utf-8", errors="ignore") as f:
            for ln in f:
                if ln.startswith("PPid:"):
                    ps = ln.split()
                    if len(ps) >= 2:
                        out["ppid"] = ps[1]
                elif ln.startswith("VmLck:"):
                    ps = ln.split()
                    if len(ps) >= 2:
                        out["vmlck_mib"] = round(float(ps[1]) / 1024.0, 1)
                elif ln.startswith("AnonHugePages:"):
                    ps = ln.split()
                    if len(ps) >= 2:
                        out["anon_huge_mib"] = round(float(ps[1]) / 1024.0, 1)
    except Exception:
        pass
    return out


def target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }


def run_rc(cmd, timeout=8):
    # Use raw bytes + decode for Python 3.6 compatibility (avoid Py 3.7+ string-mode kwarg).
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=timeout)
        return r.returncode, (r.stdout or b"").decode("utf-8", errors="replace")
    except Exception:
        return 1, ""


def read_tail_lines(path, max_lines=4000, max_bytes=512 * 1024):
    if not os.path.isfile(path):
        return []
    try:
        size = os.path.getsize(path)
        with open(path, "rb") as f:
            if size > max_bytes:
                f.seek(size - max_bytes)
            chunk = f.read()
        lines = chunk.decode("utf-8", errors="ignore").splitlines()
        return lines[-max_lines:]
    except Exception:
        return []


def emit(intro, payload):
    """打印 Markdown 正文与完整 JSON 产物；超长载荷由存储层分片，不在此截断。"""
    compact_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    if len(compact_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES:
        text = compact_text
    else:
        pretty_text = json.dumps(payload, ensure_ascii=False, indent=2)
        text = compact_text if len(pretty_text.encode("utf-8")) > COMPACT_JSON_THRESHOLD_BYTES else pretty_text
    print("\n".join(intro) + "\n\n```json\n" + text + "\n```")


findings = []
mining_suspects = []
process_anomalies = []
persistence_hits = []
proxy_suspects = []
ssh_issues = []
auth_issues = []
perm_issues = []
pending_updates = 0
updates_note = ""
auth_fail_count = 0
auth_loopback_fail_count = 0
auth_stale_count = 0
auth_top_ips = []
auth_note = ""
selinux_mode = "unknown"
AUTH_WINDOW_HOURS = 24
SYSLOG_MONTHS = {
    "jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
    "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}


def is_loopback_peer(peer):
    """Return True for loopback IPv4/IPv6/IPv4-mapped peers (local IPC, not outbound C2)."""
    host = re.sub(r":\d+$", "", peer.strip()).strip("[]")
    if "%" in host:
        host = host.split("%", 1)[0]
    try:
        addr = ipaddress.ip_address(host)
    except ValueError:
        return False
    if addr.is_loopback:
        return True
    if isinstance(addr, ipaddress.IPv6Address) and addr.ipv4_mapped is not None:
        return addr.ipv4_mapped.is_loopback
    return False


def parse_auth_log_time(line, now_local):
    """Parse syslog ('Sep  2 11:57:21') or ISO-8601 prefix into naive local datetime, or None."""
    m_iso = re.match(r"^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:\.\d+)?(Z|[+-]\d{2}:?\d{2})?", line)
    if m_iso:
        base = m_iso.group(1).replace("T", " ")
        tz_raw = (m_iso.group(2) or "").replace(":", "")
        try:
            dt = datetime.strptime(base, "%Y-%m-%d %H:%M:%S")
        except ValueError:
            return None
        if tz_raw:
            if tz_raw == "Z":
                offset = timezone.utc
            else:
                sign = 1 if tz_raw[0] == "+" else -1
                offset = timezone(timedelta(hours=sign * int(tz_raw[1:3]), minutes=sign * int(tz_raw[3:5])))
            return dt.replace(tzinfo=offset).astimezone().replace(tzinfo=None)
        return dt
    m_sys = re.match(r"^([A-Za-z]{3})\s+(\d{1,2})\s+(\d{2}):(\d{2}):(\d{2})\b", line)
    if m_sys:
        month = SYSLOG_MONTHS.get(m_sys.group(1).lower())
        if not month:
            return None
        try:
            dt = datetime(
                now_local.year, month, int(m_sys.group(2)),
                int(m_sys.group(3)), int(m_sys.group(4)), int(m_sys.group(5)),
            )
        except ValueError:
            return None
        if dt > now_local + timedelta(hours=24):
            try:
                dt = dt.replace(year=now_local.year - 1)
            except ValueError:
                return None
        return dt
    return None

my_pid = str(os.getpid())
cpu_cores = os.cpu_count() or 2
high_cpu_thresh = 85.0 if cpu_cores <= 2 else 150.0
ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,ppid=,comm=,%cpu=,rss=,etimes=,args="])
has_ppid_col = True
if ps_rc != 0 or not ps_out.strip():
    has_ppid_col = False
    ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,comm=,%cpu=,rss=,etimes=,args="])
if ps_rc != 0 or not ps_out.strip():
    has_ppid_col = False
    ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,comm=,args="])
ps_note = "" if (ps_rc == 0 and ps_out.strip()) else (f"ps 执行失败（rc={ps_rc}）" if ps_rc != 0 else "ps 输出为空")

seen_proc_pids = set()
parsed_procs = []

for line in ps_out.splitlines():
    stripped = line.strip()
    if not stripped:
        continue
    pid, ppid, comm, args = "", "", "", ""
    cpu_pct, rss_mib, etimes = 0.0, -1.0, 0

    parsed = False
    if has_ppid_col:
        parts7 = stripped.split(None, 6)
        if len(parts7) >= 7:
            try:
                cpu_pct = float(parts7[3])
                rss_mib = round(float(parts7[4]) / 1024.0, 1)
                etimes = int(parts7[5])
                pid, ppid, comm, args = parts7[0], parts7[1], parts7[2], parts7[6]
                parsed = True
            except ValueError:
                parsed = False
    if not parsed:
        parts6 = stripped.split(None, 5)
        if len(parts6) >= 6:
            try:
                cpu_pct = float(parts6[2])
                rss_mib = round(float(parts6[3]) / 1024.0, 1)
                etimes = int(parts6[4])
                pid, comm, args = parts6[0], parts6[1], parts6[5]
                parsed = True
            except ValueError:
                parsed = False
    if not parsed:
        parts3 = stripped.split(None, 2)
        if len(parts3) < 2:
            continue
        pid, comm = parts3[0], parts3[1]
        args = parts3[2] if len(parts3) > 2 else comm

    if pid == my_pid or "inspect.sh" in args:
        continue
    parsed_procs.append((pid, comm, args))

    comm_l = comm.lower()
    is_allowlisted = comm_l in ALLOW_PROCS
    low = (comm + " " + args).lower()
    argv0 = args.split()[0] if args else ""

    # 1. Mining signature & behavioral checks (sec.mining)
    m_bin = MINER_BIN_RE.search(low)
    m_arg = MINER_ARG_RE.search(args)
    extra = None
    if m_bin or m_arg:
        hit_label = m_bin.group(2) if m_bin else m_arg.group(0)
        reason = f"命中挖矿特征 {hit_label}" if m_bin else f"命中挖矿/载荷参数特征 {hit_label}"
        item = {"category": "mining", "root_cause": "mining", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": pid, "comm": comm, "reason": reason}
        mining_suspects.append(item)
        findings.append(item)
    elif cpu_pct >= high_cpu_thresh and etimes >= CPU_ANOMALY_MIN_ETIMES and rss_mib >= 0.0 and not is_allowlisted:
        extra = read_proc_extra(pid)
        exe_path = extra["exe"]
        vmlck_mib = extra["vmlck_mib"]
        anon_huge_mib = extra["anon_huge_mib"]
        untrusted = is_untrusted_exe(exe_path) or is_untrusted_exe(argv0)
        if rss_mib <= CPU_LOW_MEM_MAX_MIB and comm_l not in BENIGN_CPU_COMMS:
            sev = "critical" if untrusted else "warning"
            item = {
                "category": "mining",
                "root_cause": "mining",
                "severity": sev,
                "signal_class": "incident" if sev == "critical" else "warning",
                "confidence": "confirmed" if untrusted else "suspicious",
                "pid": pid,
                "comm": comm,
                "reason": f"CPU 高算力低内存行为异常（CPU {cpu_pct:.0f}% / RSS {rss_mib:.0f} MiB，疑似伪装矿工或爆破程序）",
            }
            mining_suspects.append(item)
            findings.append(item)
        elif (vmlck_mib >= RANDOMX_LOCKED_MEM_MIN_MIB or anon_huge_mib >= 512.0) and comm_l not in BENIGN_LARGE_MEM_COMMS:
            sev = "critical" if untrusted else "warning"
            item = {
                "category": "mining",
                "root_cause": "mining",
                "severity": sev,
                "signal_class": "incident" if sev == "critical" else "warning",
                "confidence": "confirmed" if untrusted else "suspicious",
                "pid": pid,
                "comm": comm,
                "reason": f"CPU 高算力 + 大页/锁定内存行为异常（CPU {cpu_pct:.0f}% / VmLck {vmlck_mib:.0f} MiB，疑似 RandomX 挖矿）",
            }
            mining_suspects.append(item)
            findings.append(item)

    # 2. Anomaly & stealthy process checks (sec.process)
    if pid not in seen_proc_pids and not is_allowlisted:
        if REVERSE_SHELL_RE.search(args):
            seen_proc_pids.add(pid)
            item = {
                "category": "process",
                "root_cause": "process",
                "severity": "critical",
                "signal_class": "incident",
                "confidence": "confirmed",
                "pid": pid,
                "comm": comm,
                "reason": "命中反弹 Shell 命令行特征（/dev/tcp、nc -e 或交互式 Socket Shell）",
            }
            process_anomalies.append(item)
            findings.append(item)
        else:
            if extra is None:
                extra = read_proc_extra(pid)
            exe_path = extra["exe"]
            eff_ppid = ppid or extra["ppid"]
            if exe_path.endswith(" (deleted)"):
                base_del = exe_path[:-10].strip()
                if not base_del.startswith(SYSTEM_BIN_PREFIXES):
                    seen_proc_pids.add(pid)
                    item = {
                        "category": "process",
                        "root_cause": "process",
                        "severity": "critical",
                        "signal_class": "incident",
                        "confidence": "confirmed",
                        "pid": pid,
                        "comm": comm,
                        "reason": f"内存驻留已删除二进制文件（{base_del} (deleted)），疑似无文件木马/挖矿",
                    }
                    process_anomalies.append(item)
                    findings.append(item)
            elif KERNEL_THREAD_SPOOF_RE.match(comm) and eff_ppid not in ("", "0", "2") and (exe_path or (argv0 and not argv0.startswith("["))):
                seen_proc_pids.add(pid)
                item = {
                    "category": "process",
                    "root_cause": "process",
                    "severity": "critical",
                    "signal_class": "incident",
                    "confidence": "confirmed",
                    "pid": pid,
                    "comm": comm,
                    "reason": f"伪装内核线程名（PPID={eff_ppid}，实际路径 {exe_path or argv0}）",
                }
                process_anomalies.append(item)
                findings.append(item)
            elif (exe_path.startswith(TEMP_EXEC_PREFIXES) or argv0.startswith(TEMP_EXEC_PREFIXES)) and comm_l not in ("sh", "bash", "dash"):
                # Note: temporary executable launched directly from /tmp or /dev/shm.
                seen_proc_pids.add(pid)
                sev = "critical" if SENSITIVITY == "strict" else "warning"
                item = {
                    "category": "process",
                    "root_cause": "process",
                    "severity": sev,
                    "signal_class": "incident" if sev == "critical" else "warning",
                    "confidence": "suspicious",
                    "pid": pid,
                    "comm": comm,
                    "reason": f"从临时/内存目录直接执行（{exe_path or argv0}）",
                }
                process_anomalies.append(item)
                findings.append(item)

    # 3. Proxy / tunneling process checks (sec.proxy)
    if CHECK_PROXY and not is_allowlisted:
        for kw in PROXY_NAMES:
            if re.search(rf"(^|[/\s_-]){re.escape(kw)}($|[/\s_.-])", low):
                item = {"category": "proxy", "root_cause": "proxy", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": pid, "comm": comm, "reason": f"命中违规代理/穿透进程 {kw}"}
                proxy_suspects.append(item)
                findings.append(item)
                break

# GPU high-compute / tiny-VRAM miner signature + GPU process name check (strictly read-only).
nvsmi_prefix = None
if shutil.which("nvidia-smi"):
    nvsmi_prefix = ["nvidia-smi"]
elif shutil.which("nsenter") and os.path.isdir("/proc/1/ns"):
    rc_nv, _ = run_rc(["nsenter", "-t", "1", "-m", "--", "nvidia-smi", "-L"], timeout=4)
    if rc_nv == 0:
        nvsmi_prefix = ["nsenter", "-t", "1", "-m", "--", "nvidia-smi"]

if nvsmi_prefix:
    grc, gout = run_rc(
        nvsmi_prefix + ["--query-gpu=index,name,utilization.gpu,memory.used,memory.total", "--format=csv,noheader,nounits"],
        timeout=5,
    )
    gpu_high_low_cards = []
    if grc == 0 and gout.strip():
        for gline in gout.splitlines():
            cols = [c.strip() for c in gline.split(",")]
            if len(cols) < 5:
                continue
            try:
                gutil = float(cols[2])
                gmem_u = float(cols[3])
                gmem_t = float(cols[4])
            except ValueError:
                continue
            gmem_pct = (gmem_u / gmem_t) * 100.0 if gmem_t > 0 else 0.0
            if gutil >= GPU_MINER_UTIL_MIN and (gmem_pct <= GPU_MINER_MEM_MAX_PCT or gmem_u <= GPU_MINER_MEM_MAX_MIB):
                gpu_high_low_cards.append((cols[0], cols[1], gutil, gmem_u, gmem_t, gmem_pct))
    prc_gpu, pout_gpu = run_rc(
        nvsmi_prefix + ["--query-compute-apps=pid,process_name,used_gpu_memory", "--format=csv,noheader,nounits"],
        timeout=5,
    )
    seen_miner_pids = {x.get("pid") for x in mining_suspects}
    gpu_miner_found = False
    if prc_gpu == 0 and pout_gpu.strip():
        for pline in pout_gpu.splitlines():
            cols = [c.strip() for c in pline.split(",")]
            if len(cols) < 3:
                continue
            gpid, gproc = cols[0], os.path.basename(cols[1]) if cols[1] else "unknown"
            m_gpu = MINER_BIN_RE.search(cols[1]) or MINER_BIN_RE.search(gproc)
            gextra = read_proc_extra(gpid)
            gpu_untrusted = is_untrusted_exe(cols[1]) or is_untrusted_exe(gextra["exe"])
            if m_gpu or gpu_untrusted:
                gpu_miner_found = True
                if gpid not in seen_miner_pids:
                    rsn = f"GPU 计算进程命中挖矿特征 {m_gpu.group(2)}" if m_gpu else f"GPU 计算进程来自非信任/已删除路径（{gextra['exe'] or cols[1]}）"
                    item = {"category": "mining", "root_cause": "mining", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": gpid, "comm": gproc, "reason": rsn}
                    mining_suspects.append(item)
                    findings.append(item)
                    seen_miner_pids.add(gpid)
    if gpu_high_low_cards and not gpu_miner_found:
        for idx, gname, gutil, gmem_u, gmem_t, gmem_pct in gpu_high_low_cards:
            item = {
                "category": "mining",
                "root_cause": "mining",
                "severity": "warning",
                "signal_class": "warning",
                "confidence": "suspicious",
                "pid": "-",
                "comm": f"GPU{idx}",
                "reason": f"GPU{idx}({gname}) 算力 {gutil:.0f}% 但显存仅 {gmem_u:.0f}/{gmem_t:.0f} MiB ({gmem_pct:.1f}%)，符合 GPU 挖矿高算力低显存特征",
            }
            mining_suspects.append(item)
            findings.append(item)

# Residual known miner binary check on host/local staging directories (bounded, read-only).
residual_roots = []
if os.path.isdir("/proc/1/root/opt") and os.path.realpath("/proc/1/root") != "/" and PROC_ROOT == "/proc":
    residual_roots = ["/proc/1/root/opt", "/proc/1/root/tmp", "/proc/1/root/var/tmp", "/proc/1/root/dev/shm"]
elif PROC_ROOT == "/proc":
    residual_roots = ["/opt", "/tmp", "/var/tmp", "/dev/shm"]
seen_res_paths = set()
res_scanned = 0
RES_SCAN_CAP = 2000
for root_dir in residual_roots:
    if res_scanned >= RES_SCAN_CAP or not os.path.isdir(root_dir):
        continue
    max_depth = 4 if root_dir.endswith("/opt") else 2
    stack = [(root_dir, 0)]
    while stack and res_scanned < RES_SCAN_CAP:
        cur_dir, depth = stack.pop()
        try:
            entries = list(os.scandir(cur_dir))
        except Exception:
            continue
        for ent in entries:
            if res_scanned >= RES_SCAN_CAP:
                break
            res_scanned += 1
            if ent.is_file(follow_symlinks=False):
                if MINER_BIN_RE.search(ent.name):
                    disp = ent.path.replace("/proc/1/root", "") or ent.path
                    if disp not in seen_res_paths:
                        seen_res_paths.add(disp)
                        item = {"category": "mining", "root_cause": "mining", "severity": "warning", "signal_class": "warning", "confidence": "suspicious", "pid": "-", "comm": ent.name, "reason": f"磁盘残留疑似挖矿文件 {disp}"}
                        mining_suspects.append(item)
                        findings.append(item)
            elif ent.is_dir(follow_symlinks=False) and depth + 1 < max_depth:
                if root_dir.endswith("/opt") and depth == 0 and ent.name.lower() in PROTECTED_OPT_DIRNAMES:
                    continue
                stack.append((ent.path, depth + 1))

# 4. Persistence, backdoor & privileged accounts (sec.persistence)
def collect_local_non_loopback_ips():
    ips = []
    if shutil.which("ip"):
        irc, iout = run_rc(["ip", "-4", "-o", "addr", "show"], timeout=3)
        if irc == 0:
            for ln in iout.splitlines():
                m = re.search(r"inet\s+(\d+\.\d+\.\d+\.\d+)/", ln)
                if m:
                    ip_s = m.group(1)
                    try:
                        addr = ipaddress.ip_address(ip_s)
                        if not addr.is_loopback and ip_s not in ips:
                            ips.append(ip_s)
                    except ValueError:
                        pass
    return ips

local_ips = collect_local_non_loopback_ips()
is_private_only_host = bool(local_ips) and all(ipaddress.ip_address(x).is_private for x in local_ips)

uid0_accounts = []
passwd_path = os.path.join(ETC_ROOT, "passwd")
if os.path.isfile(passwd_path):
    try:
        with open(passwd_path, "r", encoding="utf-8", errors="ignore") as f:
            for ln in f:
                parts = ln.strip().split(":")
                if len(parts) >= 3 and parts[2] == "0":
                    uid0_accounts.append(parts[0])
                    if parts[0] != "root":
                        acct = parts[0]
                        acct_home = parts[5] if len(parts) > 5 else ""
                        acct_shell = parts[6] if len(parts) > 6 else ""
                        related_procs = []
                        if parsed_procs:
                            acct_l = acct.lower()
                            for ppid_m, pcomm_m, pargs_m in parsed_procs:
                                if acct_l in (pcomm_m + " " + pargs_m).lower():
                                    pexe_m = read_proc_extra(ppid_m)["exe"]
                                    entry_txt = f"{pcomm_m}(pid={ppid_m}, exe={pexe_m})" if pexe_m else f"{pcomm_m}(pid={ppid_m})"
                                    related_procs.append(entry_txt)
                                    if len(related_procs) >= 2:
                                        break
                        ctx_parts = []
                        if related_procs:
                            ctx_parts.append("关联进程: " + "; ".join(related_procs))
                        if acct_home or acct_shell:
                            ctx_parts.append(f"home={acct_home or '-'}, shell={acct_shell or '-'}")
                        ctx_str = "; ".join(ctx_parts)
                        item = {
                            "category": "persistence",
                            "root_cause": "persistence",
                            "severity": "medium",
                            "signal_class": "candidate",
                            "confidence": "suspicious",
                            "pid": "-",
                            "comm": acct,
                            "title": f"发现非 root 特权账号（UID=0）：{acct}",
                            "reason": f"发现非 root 特权账号（UID=0）：{acct}" + (f"（{ctx_str}）" if ctx_str else ""),
                            "context": ctx_str,
                        }
                        persistence_hits.append(item)
                        findings.append(item)
    except Exception:
        pass

preload_path = os.path.join(ETC_ROOT, "ld.so.preload")
if os.path.isfile(preload_path):
    try:
        with open(preload_path, "r", encoding="utf-8", errors="ignore") as f:
            preload_lines = [ln.strip() for ln in f if ln.strip() and not ln.strip().startswith("#")]
        if preload_lines:
            item = {"category": "persistence", "root_cause": "persistence", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": "-", "comm": "ld.so.preload", "reason": f"/etc/ld.so.preload 非空（{preload_lines[0][:64]}），疑似动态库劫持 Rootkit"}
            persistence_hits.append(item)
            findings.append(item)
    except Exception:
        pass

cron_candidates = [
    os.path.join(ETC_ROOT, "crontab"),
    os.path.join(ETC_ROOT, "rc.local"),
]
for dpath in (
    os.path.join(ETC_ROOT, "cron.d"),
    os.path.join(VAR_ROOT, "spool", "cron"),
    os.path.join(VAR_ROOT, "spool", "cron", "crontabs"),
):
    if os.path.isdir(dpath):
        try:
            for ent in sorted(os.scandir(dpath), key=lambda e: e.name):
                if ent.is_file(follow_symlinks=False):
                    cron_candidates.append(ent.path)
        except Exception:
            pass

cron_hasher = hashlib.sha256()
for cpath in cron_candidates[:60]:
    if not os.path.isfile(cpath):
        continue
    try:
        with open(cpath, "r", encoding="utf-8", errors="ignore") as f:
            content = f.read(65536)
        cron_hasher.update((os.path.basename(cpath) + "\n").encode("utf-8", errors="ignore"))
        for ln in content.splitlines():
            s_ln = ln.strip()
            if not s_ln or s_ln.startswith("#"):
                continue
            cron_hasher.update((s_ln + "\n").encode("utf-8", errors="ignore"))
            if CRON_MALICIOUS_RE.search(s_ln):
                item = {
                    "category": "persistence",
                    "root_cause": "persistence",
                    "severity": "critical",
                    "signal_class": "incident",
                    "confidence": "confirmed",
                    "pid": "-",
                    "comm": os.path.basename(cpath),
                    "reason": f"计划任务/启动项 {cpath} 含高危无文件下载或反弹执行特征",
                }
                persistence_hits.append(item)
                findings.append(item)
                break
    except Exception:
        pass
cron_digest = cron_hasher.hexdigest()[:16]

auth_keys_path = os.path.join(ROOT_HOME, ".ssh", "authorized_keys")
auth_keys_sha = ""
if os.path.isfile(auth_keys_path):
    try:
        with open(auth_keys_path, "r", encoding="utf-8", errors="ignore") as f:
            ak_lines = [ln.strip() for ln in f if ln.strip() and not ln.strip().startswith("#")]
        if ak_lines:
            auth_keys_sha = hashlib.sha256("\n".join(ak_lines).encode("utf-8", errors="ignore")).hexdigest()[:16]
            if any("command=" in ln.lower() for ln in ak_lines):
                item = {"category": "persistence", "root_cause": "persistence", "severity": "medium", "signal_class": "candidate", "confidence": "suspicious", "pid": "-", "comm": "authorized_keys", "reason": "root authorized_keys 包含 command= 强制命令项，需核查是否被植入后门"}
                persistence_hits.append(item)
                findings.append(item)
            elif len(ak_lines) > 15:
                item = {"category": "persistence", "root_cause": "persistence", "severity": "low", "signal_class": "baseline", "confidence": "baseline", "pid": "-", "comm": "authorized_keys", "reason": f"root authorized_keys 公钥数量偏多（{len(ak_lines)} 条），建议定期核验清理"}
                persistence_hits.append(item)
                findings.append(item)
    except Exception:
        pass

# 5. Listening ports baseline + proxy ports + suspicious outbound connections (sec.proxy)
listening_ports = set()
port_cmd = ["ss", "-tlnH"] if shutil.which("ss") else (["netstat", "-tln"] if shutil.which("netstat") else None)
if port_cmd:
    prc, pout = run_rc(port_cmd)
    if prc == 0:
        seen_ports = set()
        for line in pout.splitlines():
            cols = line.split()
            local_addr = cols[3] if len(cols) >= 4 else line
            for m in re.findall(r":(\d+)\b", local_addr):
                listening_ports.add(m)
                if CHECK_PROXY and m in PROXY_PORTS and m not in ALLOW_PORTS and m not in seen_ports:
                    seen_ports.add(m)
                    item = {"category": "proxy", "root_cause": "proxy", "severity": "warning", "signal_class": "warning", "confidence": "suspicious", "pid": "-", "comm": "listener", "reason": f"常见代理端口 {m} 处于监听"}
                    proxy_suspects.append(item)
                    findings.append(item)

if CHECK_PROXY and shutil.which("ss"):
    erc, eout = run_rc(["ss", "-tnH", "state", "established"], timeout=5)
    if erc == 0 and eout.strip():
        seen_out = set()
        for line in eout.splitlines():
            cols = line.split()
            if len(cols) < 4:
                continue
            peer = cols[3] if len(cols) == 4 else cols[4]
            m_peer = re.search(r":(\d+)$", peer)
            if not m_peer:
                continue
            dport = m_peer.group(1)
            if dport in SUSPICIOUS_OUTBOUND_PORTS and dport not in ALLOW_PORTS and not is_loopback_peer(peer) and peer not in seen_out:
                seen_out.add(peer)
                item = {"category": "proxy", "root_cause": "proxy", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": "-", "comm": "outbound", "reason": f"检测到疑似矿池/C2 高危端口外联（目标 {peer}）"}
                proxy_suspects.append(item)
                findings.append(item)

# 5b. Dormant/disabled tunnel configs & systemd units on disk (metadata only; never read contents/tokens).
if CHECK_PROXY:
    seen_tunnel_artifacts = set()
    for tdir in TUNNEL_CONFIG_DIRS:
        full_tdir = os.path.join(ETC_ROOT, tdir)
        if not os.path.isdir(full_tdir):
            continue
        try:
            entries = sorted(os.scandir(full_tdir), key=lambda e: e.name)[:10]
        except Exception:
            continue
        for ent in entries:
            if not ent.is_file(follow_symlinks=False):
                continue
            disp = ent.path
            if disp not in seen_tunnel_artifacts:
                seen_tunnel_artifacts.add(disp)
                item = {"category": "proxy", "root_cause": "proxy", "severity": "warning", "signal_class": "warning", "confidence": "suspicious", "pid": "-", "comm": tdir, "reason": f"发现残留或未启用的隧道配置文件（{disp}，未读取内容）"}
                proxy_suspects.append(item)
                findings.append(item)
    for sroot in SYSTEMD_ROOTS:
        for scan_dir in (sroot, os.path.join(sroot, "multi-user.target.wants")):
            if not os.path.isdir(scan_dir):
                continue
            try:
                entries = sorted(os.scandir(scan_dir), key=lambda e: e.name)
            except Exception:
                continue
            for ent in entries:
                if TUNNEL_UNIT_RE.match(ent.name) and ent.name not in seen_tunnel_artifacts:
                    seen_tunnel_artifacts.add(ent.name)
                    enabled_tag = "（开机自启）" if scan_dir.endswith("multi-user.target.wants") else ""
                    item = {"category": "proxy", "root_cause": "proxy", "severity": "warning", "signal_class": "warning", "confidence": "suspicious", "pid": "-", "comm": "systemd", "reason": f"发现穿透/代理相关 systemd 单元 {ent.name}{enabled_tag}"}
                    proxy_suspects.append(item)
                    findings.append(item)

# 6. SSH hardening baseline (strictly read-only).
sshd_cfg = os.path.join(ETC_ROOT, "ssh", "sshd_config")
if os.path.isfile(sshd_cfg):
    try:
        with open(sshd_cfg, "r", encoding="utf-8", errors="ignore") as f:
            for raw_line in f:
                line = raw_line.split("#", 1)[0].strip()
                if not line:
                    continue
                kv = line.split(None, 1)
                if len(kv) != 2:
                    continue
                key, val = kv[0].lower(), kv[1].strip().lower()
                if key == "permitemptypasswords" and val == "yes":
                    issue = {"category": "ssh", "root_cause": "ssh", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": "-", "comm": "sshd", "reason": "PermitEmptyPasswords 为 yes（严重高危，必须立即关闭）"}
                    ssh_issues.append(issue)
                    findings.append(issue)
                elif key == "permitrootlogin" and val == "yes":
                    issue = {"category": "ssh", "root_cause": "ssh", "severity": "low", "signal_class": "baseline", "confidence": "baseline", "pid": "-", "comm": "sshd", "reason": "PermitRootLogin 为 yes（常规基线建议改为 prohibit-password 或 no）"}
                    ssh_issues.append(issue)
                    findings.append(issue)
                elif SENSITIVITY == "strict" and key == "passwordauthentication" and val == "yes":
                    issue = {"category": "ssh", "root_cause": "ssh", "severity": "low", "signal_class": "baseline", "confidence": "baseline", "pid": "-", "comm": "sshd", "reason": "PasswordAuthentication 为 yes（严格模式建议改用密钥认证）"}
                    ssh_issues.append(issue)
                    findings.append(issue)
    except Exception:
        pass

# 7. SSH brute-force audit from auth log tail (bounded, skipped in quick profile).
if PROFILE != "quick":
    auth_log = None
    for cand in (os.path.join(VAR_ROOT, "log", "auth.log"), os.path.join(VAR_ROOT, "log", "secure")):
        if os.path.isfile(cand):
            auth_log = cand
            break
    if auth_log:
        ip_counter = Counter()
        fail_re = re.compile(r"(?:Failed password|Invalid user|authentication failure).*?(?:from|rhost=)\s*(\d{1,3}(?:\.\d{1,3}){3})")
        now_local = datetime.now()
        auth_cutoff = now_local - timedelta(hours=AUTH_WINDOW_HOURS)
        for ln in read_tail_lines(auth_log, max_lines=4000):
            if "sshd" not in ln:
                continue
            mf = fail_re.search(ln)
            if mf:
                ts = parse_auth_log_time(ln, now_local)
                if ts is not None and ts < auth_cutoff:
                    auth_stale_count += 1
                    continue
                auth_fail_count += 1
                src_ip = mf.group(1)
                if is_loopback_peer(src_ip):
                    auth_loopback_fail_count += 1
                ip_counter[src_ip] += 1
        auth_top_ips = [{"ip": ip, "count": cnt} for ip, cnt in ip_counter.most_common(3)]
        if auth_loopback_fail_count >= 20:
            issue = {"category": "auth", "root_cause": "auth", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": "-", "comm": "sshd", "reason": f"近 {AUTH_WINDOW_HOURS}h 回环地址高频 SSH 登录失败（{auth_loopback_fail_count} 次），疑似反向穿透隧道掩盖公网攻击源 IP（重点排查 frpc/nps/chisel/cloudflared）"}
            auth_issues.append(issue)
            findings.append(issue)
        if auth_fail_count >= 1000:
            top_str = ", ".join(f"{x['ip']}({x['count']}次)" for x in auth_top_ips)
            issue = {"category": "auth", "root_cause": "auth", "severity": "critical", "signal_class": "incident", "confidence": "confirmed", "pid": "-", "comm": "sshd", "reason": f"近 {AUTH_WINDOW_HOURS}h SSH 暴力破解高频告警（命中 {auth_fail_count} 次，Top 源 IP：{top_str}）"}
            auth_issues.append(issue)
            findings.append(issue)
        elif auth_fail_count >= 200:
            top_str = ", ".join(f"{x['ip']}({x['count']}次)" for x in auth_top_ips)
            issue = {"category": "auth", "root_cause": "auth", "severity": "warning", "signal_class": "warning", "confidence": "suspicious", "pid": "-", "comm": "sshd", "reason": f"近 {AUTH_WINDOW_HOURS}h SSH 登录失败偏高（命中 {auth_fail_count} 次，Top 源 IP：{top_str}）"}
            auth_issues.append(issue)
            findings.append(issue)
    else:
        auth_note = "未发现可读的 auth.log / secure 日志"

# 7b. Sensitive file permissions & Docker exposure / escape baseline (metadata only, skipped in quick profile).
docker_checked = False
if PROFILE != "quick":
    selinux_cfg = os.path.join(ETC_ROOT, "selinux", "config")
    if os.path.isfile(selinux_cfg):
        try:
            with open(selinux_cfg, "r", encoding="utf-8", errors="ignore") as f:
                for raw_line in f:
                    s_line = raw_line.split("#", 1)[0].strip().lower()
                    if s_line.startswith("selinux="):
                        selinux_mode = s_line.split("=", 1)[1].strip()
                        break
        except Exception:
            pass
    if SENSITIVITY == "strict" and selinux_mode == "disabled":
        issue = {"category": "permissions", "root_cause": "selinux", "severity": "low", "signal_class": "baseline", "confidence": "baseline", "pid": "-", "comm": "selinux", "reason": "SELinux 处于 disabled 状态（严格模式建议评估强制访问控制）"}
        perm_issues.append(issue)
        findings.append(issue)

    # World-writable /opt dirs & files (non-sticky, non-symlink, bounded scan, grouped by parent directory).
    if os.path.isdir(OPT_ROOT):
        opt_scanned = 0
        ww_dirs = []
        ww_files_by_dir = {}
        opt_root_norm = os.path.normpath(OPT_ROOT)
        stack = [(OPT_ROOT, 0)]
        while stack and opt_scanned < 500:
            cur_dir, depth = stack.pop()
            try:
                st_cur = os.lstat(cur_dir)
                opt_scanned += 1
                mode_cur = st_cur.st_mode & 0o7777
                if (mode_cur & 0o002) and not (mode_cur & 0o1000) and not os.path.islink(cur_dir):
                    ww_dirs.append((os.path.normpath(cur_dir), mode_cur))
            except Exception:
                continue
            if depth >= 2:
                continue
            try:
                entries = sorted(os.scandir(cur_dir), key=lambda e: e.name)
            except Exception:
                continue
            for ent in entries:
                if opt_scanned >= 500:
                    break
                if ent.is_symlink():
                    continue
                if depth == 0 and ent.name.lower() in PROTECTED_OPT_DIRNAMES:
                    continue
                if ent.is_dir(follow_symlinks=False):
                    stack.append((ent.path, depth + 1))
                elif ent.is_file(follow_symlinks=False):
                    opt_scanned += 1
                    try:
                        mode_f = ent.stat(follow_symlinks=False).st_mode & 0o7777
                        if (mode_f & 0o002) and not (mode_f & 0o1000):
                            parent_d = os.path.normpath(os.path.dirname(ent.path))
                            ww_files_by_dir.setdefault(parent_d, []).append((ent.name, mode_f))
                    except Exception:
                        pass

        # Emit /opt world-writable dirs as static baseline hygiene (never active incident critical).
        ww_dirs.sort(key=lambda pair: (0 if pair[0] == opt_root_norm else 1, pair[0]))
        for dpath, dmode in ww_dirs[:10]:
            sev = "medium" if dpath == opt_root_norm else "low"
            issue = {
                "category": "permissions",
                "root_cause": "fs-perm",
                "severity": sev,
                "signal_class": "baseline",
                "confidence": "baseline",
                "pid": "-",
                "comm": "fs-perm",
                "reason": f"目录存在全局可写权限（{oct(dmode)}）：{dpath}（建议复核后执行 chmod o-w {dpath}）",
            }
            perm_issues.append(issue)
            findings.append(issue)

        # Aggregate world-writable files per parent directory so unpacked vendor folders never flood alerts.
        grouped_file_dirs = sorted(ww_files_by_dir.items(), key=lambda kv: (-len(kv[1]), kv[0]))
        for pdir, flist in grouped_file_dirs[:10]:
            flist.sort(key=lambda pair: pair[0])
            modes_txt = "/".join(sorted({oct(m) for _, m in flist})[:3])
            if len(flist) == 1:
                fname, fmode = flist[0]
                fpath = os.path.join(pdir, fname)
                reason = f"文件存在全局可写权限（{oct(fmode)}）：{fpath}（建议复核后执行 chmod o-w {fpath}）"
            else:
                sample_names = "、".join(name for name, _ in flist[:5])
                if len(flist) > 5:
                    sample_names += f" 等共 {len(flist)} 项"
                reason = f"目录 {pdir} 下存在 {len(flist)} 个全局可写文件（{modes_txt}；示例：{sample_names}；建议复核后执行 chmod -R o-w {pdir}）"
            issue = {
                "category": "permissions",
                "root_cause": "fs-perm",
                "severity": "low",
                "signal_class": "baseline",
                "confidence": "baseline",
                "pid": "-",
                "comm": "fs-perm",
                "reason": reason,
            }
            perm_issues.append(issue)
            findings.append(issue)

    # World-readable tunnel configuration metadata (never read file contents).
    for tdir in TUNNEL_CONFIG_DIRS:
        full_tdir = os.path.join(ETC_ROOT, tdir)
        if not os.path.isdir(full_tdir):
            continue
        try:
            for ent in sorted(os.scandir(full_tdir), key=lambda e: e.name)[:10]:
                if not ent.is_file(follow_symlinks=False):
                    continue
                mode_t = ent.stat(follow_symlinks=False).st_mode & 0o7777
                if mode_t & 0o004:
                    issue = {"category": "permissions", "root_cause": "fs-perm", "severity": "low", "signal_class": "baseline", "confidence": "baseline", "pid": "-", "comm": "fs-perm", "reason": f"隧道配置存在全局可读权限（{oct(mode_t)}）：{ent.path}（建议收紧为 0600）"}
                    perm_issues.append(issue)
                    findings.append(issue)
        except Exception:
            pass

    # Docker RW docker.sock mounts & sensitive ports bound on 0.0.0.0 / :: (metadata only; never inspect env).
    if CHECK_DOCKER and shutil.which("docker"):
        drc, dout = run_rc(["docker", "ps", "-q"], timeout=4)
        if drc == 0 and dout.strip():
            docker_checked = True
            cids = [x.strip() for x in dout.splitlines() if x.strip()][:40]
            fmt = '{{.Name}}|{{.Config.Image}}|{{range .Mounts}}{{if eq .Destination "/var/run/docker.sock"}}sock_rw={{.RW}};{{end}}{{end}}|{{range $p,$b := .NetworkSettings.Ports}}{{range $b}}{{$p}}={{.HostIp}}:{{.HostPort}};{{end}}{{end}}'
            irc, iout = run_rc(["docker", "inspect", "--format", fmt] + cids, timeout=5)
            if irc == 0 and iout.strip():
                seen_docker_ports = set()
                for ln in iout.splitlines():
                    segs = ln.split("|")
                    if len(segs) < 3:
                        continue
                    cname = segs[0].lstrip("/")
                    if len(segs) >= 4:
                        cimage, mounts_meta, ports_meta = segs[1].strip(), segs[2], segs[3]
                    else:
                        cimage, mounts_meta, ports_meta = "", segs[1], segs[2]
                    # Skip DoOps's own agent containers from host security risk findings.
                    if "doops-agent-" in cname.lower():
                        continue
                    if "sock_rw=true;" in mounts_meta:
                        ctx = f"容器镜像: {cimage or 'unknown'}"
                        issue = {
                            "category": "permissions",
                            "root_cause": "docker-sock",
                            "severity": "medium",
                            "signal_class": "candidate",
                            "confidence": "suspicious",
                            "pid": "-",
                            "comm": cname or "docker",
                            "image": cimage,
                            "context": ctx,
                            "reason": f"容器 {cname} 以可写方式挂载 /var/run/docker.sock" + (f"（镜像 {cimage}）" if cimage else ""),
                        }
                        perm_issues.append(issue)
                        findings.append(issue)
                    for item_p in ports_meta.split(";"):
                        if "=" not in item_p:
                            continue
                        _, binding = item_p.split("=", 1)
                        if ":" not in binding:
                            continue
                        hip, hport = binding.rsplit(":", 1)
                        if hport in SENSITIVE_EXPOSED_PORTS and hip in ("", "0.0.0.0", "::"):
                            dedup_k = (cname, hport)
                            if dedup_k not in seen_docker_ports:
                                seen_docker_ports.add(dedup_k)
                                sig_cls = "baseline" if is_private_only_host else "warning"
                                p_sev = "low" if is_private_only_host else "high"
                                scope_tag = f"纯内网主机 {', '.join(local_ips[:2])}" if is_private_only_host else "可能暴露公网"
                                ctx = f"{scope_tag}; 容器镜像: {cimage or 'unknown'}"
                                issue = {
                                    "category": "permissions",
                                    "root_cause": "docker-port",
                                    "severity": p_sev,
                                    "signal_class": sig_cls,
                                    "confidence": "baseline" if is_private_only_host else "suspicious",
                                    "pid": "-",
                                    "comm": cname or "docker",
                                    "image": cimage,
                                    "context": ctx,
                                    "reason": f"容器 {cname} 将敏感管理/数据库端口 {hport} 暴露至 {hip or '0.0.0.0'}（{scope_tag}）",
                                }
                                perm_issues.append(issue)
                                findings.append(issue)

# 8. Pending security updates & core package baseline (strictly read-only, bounded timeout, skipped in quick profile).
effective_check_updates = CHECK_UPDATES and PROFILE != "quick"
packages = []
pkg_mgr = "unknown"
reboot_required = False
KEY_PKGS = (
    "openssl", "openssh-server", "openssh-client", "curl", "sudo", "nginx",
    "ca-certificates", "bash", "containerd.io", "docker-ce", "systemd",
    "glibc", "libc6", "polkit", "policykit-1", "python3", "redis", "grafana",
)
if effective_check_updates:
    reboot_required = os.path.exists("/var/run/reboot-required")
    if shutil.which("dpkg-query"):
        pkg_mgr = "dpkg/apt"
        _, pout = run_rc(["dpkg-query", "-W", "-f=${Package}\t${Version}\n"] + list(KEY_PKGS), timeout=8)
        for ln in pout.splitlines():
            parts = ln.split("\t", 1)
            if len(parts) == 2 and parts[0].strip() and parts[1].strip():
                packages.append({"package": parts[0].strip(), "version": parts[1].strip(), "manager": pkg_mgr})
    elif shutil.which("rpm"):
        pkg_mgr = "rpm"
        _, pout = run_rc(["rpm", "-q", "--qf", "%{NAME}\t%{VERSION}-%{RELEASE}\n"] + list(KEY_PKGS), timeout=8)
        for ln in pout.splitlines():
            if "not installed" in ln or "\t" not in ln:
                continue
            parts = ln.split("\t", 1)
            if len(parts) == 2 and parts[0].strip() and parts[1].strip():
                packages.append({"package": parts[0].strip(), "version": parts[1].strip(), "manager": pkg_mgr})
    elif shutil.which("apk"):
        pkg_mgr = "apk"
        prc, pout = run_rc(["apk", "info", "-v"], timeout=5)
        if prc == 0:
            for ln in pout.splitlines():
                for pkg in KEY_PKGS:
                    if ln.startswith(pkg + "-"):
                        packages.append({"package": pkg, "version": ln[len(pkg) + 1:], "manager": pkg_mgr})
                        break
    if shutil.which("apt-get"):
        rc, out = run_rc(["apt-get", "-s", "-o", "Debug::NoLocking=true", "upgrade"], timeout=10)
        if rc == 0:
            pending_updates = sum(1 for ln in out.splitlines() if ln.startswith("Inst "))
        else:
            updates_note = f"apt-get 模拟检查失败（rc={rc}）"
    elif shutil.which("dnf"):
        rc, out = run_rc(["dnf", "-q", "check-update", "--security"], timeout=10)
        if rc in (0, 100):
            pending_updates = sum(1 for ln in out.splitlines() if ln.strip() and not ln.startswith("Last metadata"))
        else:
            updates_note = f"dnf 安全更新检查失败（rc={rc}）"
    elif shutil.which("yum"):
        rc, out = run_rc(["yum", "-q", "check-update"], timeout=10)
        if rc in (0, 100):
            pending_updates = sum(1 for ln in out.splitlines() if ln.strip() and not ln.startswith("Loaded plugins"))
        else:
            updates_note = f"yum 更新检查失败（rc={rc}）"
    else:
        updates_note = "未检测到 apt-get / dnf / yum，跳过补丁统计"

def _bucket_check(items, enabled=True, force_warn=False):
    if not enabled:
        return "pass", ""
    if any(x.get("severity") == "critical" or x.get("signal_class") == "incident" for x in items):
        return "critical", "incident"
    if any(x.get("signal_class") == "warning" or (not x.get("signal_class") and x.get("severity") in ("high", "warning")) for x in items) or force_warn:
        return "warning", "warning"
    if any(x.get("signal_class") == "candidate" for x in items):
        return "info", "candidate"
    if any(x.get("signal_class") == "baseline" for x in items):
        return "info", "baseline"
    if items:
        return "info", "baseline"
    return "pass", ""

mining_st, mining_sig = _bucket_check(mining_suspects)
proc_st, proc_sig = _bucket_check(process_anomalies)
if ps_note:
    if not mining_suspects:
        mining_st, mining_sig = "info", "coverage_gap"
    if not process_anomalies:
        proc_st, proc_sig = "info", "coverage_gap"
persist_st, persist_sig = _bucket_check(persistence_hits)
proxy_st, proxy_sig = _bucket_check(proxy_suspects, enabled=CHECK_PROXY)
ssh_st, ssh_sig = _bucket_check(ssh_issues)
auth_st, auth_sig = _bucket_check(auth_issues, enabled=(PROFILE != "quick"))
perm_st, perm_sig = _bucket_check(perm_issues, enabled=(PROFILE != "quick"))
if effective_check_updates and updates_note:
    upd_st, upd_sig = "info", "coverage_gap"
elif effective_check_updates and pending_updates >= 10:
    upd_st, upd_sig = "info", "baseline"
else:
    upd_st, upd_sig = "pass", ""

coverage_gaps = []
if ps_note:
    coverage_gaps.append({"module": "process", "reason": ps_note, "impact": "进程入侵检测覆盖受限"})
if auth_note:
    coverage_gaps.append({"module": "auth_log", "reason": auth_note, "impact": "SSH 暴力破解日志未覆盖"})
if effective_check_updates and updates_note:
    coverage_gaps.append({"module": "updates", "reason": updates_note, "impact": "待更新安全补丁数未采集"})

confirmed_count = sum(
    1 for x in findings
    if x.get("signal_class") == "incident" or (not x.get("signal_class") and x.get("confidence") == "confirmed" and x.get("severity") in ("critical", "high"))
)
candidate_count = sum(1 for x in findings if x.get("signal_class") == "candidate")
baseline_count = sum(1 for x in findings if x.get("signal_class") == "baseline") + (1 if upd_sig == "baseline" else 0)
risk_total = sum(1 for x in findings if x.get("signal_class") not in ("baseline", "coverage_gap", "candidate"))
statuses = [mining_st, proc_st, persist_st, proxy_st, ssh_st, auth_st, perm_st]
overall = "critical" if "critical" in statuses else ("warning" if "warning" in statuses else "pass")

upd_summary_txt = "未采集" if (effective_check_updates and updates_note) else f"{pending_updates} 个"
summary = (
    f"硬告警 {confirmed_count} 项、待 AI 研判线索 {candidate_count} 项、基线记录 {baseline_count} 项（挖矿 {len(mining_suspects)}、异常进程 {len(process_anomalies)}、持久化线索 {len(persistence_hits)}、代理/外联 {len(proxy_suspects)}、SSH 爆破 {auth_fail_count} 次、待更新包 {upd_summary_txt}）"
    if (confirmed_count > 0 or candidate_count > 0 or overall != "pass")
    else f"主机未检出活跃安全威胁（模式：{PROFILE}/{SENSITIVITY}，基线记录 {baseline_count} 项，待更新包 {upd_summary_txt}）"
)

metrics = [
    {"key": "sec_risk_total", "label": "风险项合计", "value": risk_total, "unit": "项", "status": overall},
    {"key": "sec_confirmed_risks", "label": "高确信风险", "value": confirmed_count, "unit": "项", "status": "critical" if confirmed_count > 0 else "pass"},
]
if not ps_note or mining_suspects:
    metrics.append({"key": "sec_mining_suspects", "label": "疑似挖矿进程", "value": len(mining_suspects), "unit": "个", "status": mining_st})
if not ps_note or process_anomalies:
    metrics.append({"key": "sec_process_anomalies", "label": "异常隐匿进程", "value": len(process_anomalies), "unit": "个", "status": proc_st})
metrics.extend([
    {"key": "sec_persistence_hits", "label": "持久化后门线索", "value": len(persistence_hits), "unit": "项", "status": persist_st},
    {"key": "sec_proxy_suspects", "label": "违规代理/外联", "value": len(proxy_suspects), "unit": "条", "status": proxy_st},
    {"key": "sec_ssh_bruteforce", "label": "近期 SSH 爆破", "value": auth_fail_count, "unit": "次", "status": auth_st},
    {"key": "sec_perm_issues", "label": "文件/容器基线", "value": len(perm_issues), "unit": "项", "status": perm_st},
])
if effective_check_updates and not updates_note:
    metrics.append({"key": "sec_pending_updates", "label": "待更新软件包", "value": pending_updates, "unit": "个", "status": upd_st})

checks = [
    {"id": "sec.mining", "name": "挖矿与异常算力进程扫描", "category": "security", "status": mining_st, "signal_class": mining_sig, "value": "未采集" if (ps_note and not mining_suspects) else f"{len(mining_suspects)} 个", "detail": ps_note or ("未发现挖矿或异常算力进程" if not mining_suspects else "; ".join(f"{x['comm']}(pid={x['pid']}): {x['reason']}" for x in mining_suspects))},
    {"id": "sec.process", "name": "异常与隐匿进程扫描", "category": "security", "status": proc_st, "signal_class": proc_sig, "value": "未采集" if (ps_note and not process_anomalies) else f"{len(process_anomalies)} 个", "detail": ps_note or ("未发现反弹 Shell、(deleted) 内存驻留或伪装内核线程" if not process_anomalies else "; ".join(f"{x['comm']}(pid={x['pid']}): {x['reason']}" for x in process_anomalies))},
    {"id": "sec.persistence", "name": "持久化与特权账号检查", "category": "security", "status": persist_st, "signal_class": persist_sig, "value": f"{len(persistence_hits)} 项", "detail": "未发现额外 UID=0 账号、ld.so.preload 劫持或恶意计划任务" if not persistence_hits else "; ".join(x["reason"] for x in persistence_hits)},
    {"id": "sec.proxy", "name": "违规代理与高危外联检测", "category": "security", "status": proxy_st, "signal_class": proxy_sig, "value": "已跳过" if not CHECK_PROXY else f"{len(proxy_suspects)} 条", "detail": "已按输入参数关闭代理与外联检测" if not CHECK_PROXY else ("未发现违规代理进程、残留配置、代理端口或矿池/C2 外联" if not proxy_suspects else "; ".join(x["reason"] for x in proxy_suspects))},
    {"id": "sec.ssh", "name": "SSH 加固配置基线", "category": "security", "status": ssh_st, "signal_class": ssh_sig, "value": f"{len(ssh_issues)} 项缺口", "detail": "未发现 SSH 弱配置或未安装 sshd" if not ssh_issues else "; ".join(x["reason"] for x in ssh_issues)},
    {"id": "sec.auth", "name": "SSH 暴力破解审计", "category": "security", "status": auth_st, "signal_class": auth_sig, "value": "已跳过" if PROFILE == "quick" else f"{auth_fail_count} 次失败", "detail": "快速模式已跳过日志审计" if PROFILE == "quick" else (auth_note or (f"近 {AUTH_WINDOW_HOURS}h 记录 {auth_fail_count} 次失败尝试" + (f"（含回环 {auth_loopback_fail_count} 次，疑似隧道掩盖）" if auth_loopback_fail_count >= 20 else "") + (f"（Top IP：{', '.join(x['ip'] + '(' + str(x['count']) + ')' for x in auth_top_ips)}）" if auth_top_ips else "") + (f"；另有 {auth_stale_count} 条超过 {AUTH_WINDOW_HOURS}h 的历史记录未计入" if auth_stale_count else "")))},
    {"id": "sec.permissions", "name": "文件与容器安全基线", "category": "security", "status": perm_st, "signal_class": perm_sig, "value": "已跳过" if PROFILE == "quick" else f"{len(perm_issues)} 项", "detail": "快速模式已跳过文件与容器基线" if PROFILE == "quick" else ("; ".join(x["reason"] for x in perm_issues) if perm_issues else f"未发现 /opt 全局可写、隧道配置全局可读或高危容器挂载/暴露（SELinux={selinux_mode}，Docker检查={'已执行' if docker_checked else '未启用/无权限'}）")},
    {"id": "sec.updates", "name": "核心组件与待更新补丁", "category": "security", "status": upd_st, "signal_class": upd_sig, "value": "已跳过" if not effective_check_updates else ("未采集" if updates_note else (f"{pending_updates} 个" + ("（需重启）" if reboot_required else ""))), "detail": "已按输入参数关闭或快速模式跳过补丁检查" if not effective_check_updates else (updates_note or f"包管理器 {pkg_mgr} · 已盘点 {len(packages)} 个核心组件 · 待更新软件包 {pending_updates} 个" + (" · 存在 /var/run/reboot-required" if reboot_required else ""))},
]

charts = [
    {
        "title": "安全风险分类计数",
        "type": "bar",
        "unit": "项",
        "series": [
            {"label": "挖矿线索", "value": len(mining_suspects), "status": mining_st},
            {"label": "异常进程", "value": len(process_anomalies), "status": proc_st},
            {"label": "持久化后门", "value": len(persistence_hits), "status": persist_st},
            {"label": "代理与外联", "value": len(proxy_suspects), "status": proxy_st},
            {"label": "SSH 基线", "value": len(ssh_issues), "status": ssh_st},
            {"label": "文件/容器基线", "value": len(perm_issues), "status": perm_st},
            {"label": "待更新包", "value": pending_updates, "status": upd_st},
        ],
    }
]

baseline = {
    "listening_ports": sorted(listening_ports, key=lambda p: int(p) if p.isdigit() else 99999)[:64],
    "uid0_accounts": sorted(set(uid0_accounts)),
    "authorized_keys_sha256": auth_keys_sha,
    "cron_digest": cron_digest,
    "selinux": selinux_mode,
}

suspect_processes = [
    {"pid": str(x.get("pid") or "-"), "comm": str(x.get("comm") or ""), "category": str(x.get("category") or ""), "reason": str(x.get("reason") or ""), "status": str(x.get("severity") or "warning")}
    for x in (mining_suspects + process_anomalies + proxy_suspects)
]

payload = {
    "target": target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "applied_inputs": {
        "CHECK_PROXY": CHECK_PROXY,
        "CHECK_UPDATES": CHECK_UPDATES,
        "SENSITIVITY": SENSITIVITY,
        "PROFILE": PROFILE,
    },
    "package_manager": pkg_mgr,
    "reboot_required": reboot_required,
    "metrics": metrics,
    "checks": checks,
    "charts": charts,
    "findings": findings,
    "coverage_gaps": coverage_gaps,
    "packages": packages,
    "suspect_processes": suspect_processes,
    "baseline": baseline,
}

intro = [
    "## 主机网络安全与合规治理报告",
    "",
    f"- **综合状态**：`{overall}`",
    f"- **结论摘要**：{summary}",
    f"- **执行参数**：配置档 `{PROFILE}` · 灵敏度 `{SENSITIVITY}` · 代理/外联检测 `{'开启' if CHECK_PROXY else '关闭'}` · 补丁检查 `{'开启' if effective_check_updates else '关闭'}`",
]
emit(intro, payload)
PY
