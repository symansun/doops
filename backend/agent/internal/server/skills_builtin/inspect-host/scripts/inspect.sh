#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

# 无 python3 时的 POSIX sh 降级路径：在宿主机可读范围内采集真实 CPU/内存/磁盘/负载/主要进程（绝不伪造 0 值），
# 严格按阈值判定状态，用 runtime.python3 标明依赖缺口，避免把满盘或高负载掩盖为 pass。
if ! command -v python3 >/dev/null 2>&1; then
  PROC_ROOT="${DOOPS_HOST_PROC_ROOT:-/proc}"
  HOST=$(hostname 2>/dev/null || echo unknown)
  KERN=$(uname -sr 2>/dev/null || echo unknown)
  OS_INFO=""
  if [ -r /etc/os-release ]; then
    OS_INFO=$(sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | head -n 1 | tr -d '"' || true)
  elif [ -r /etc/redhat-release ]; then
    OS_INFO=$(head -n 1 /etc/redhat-release 2>/dev/null || true)
  fi
  [ -z "$OS_INFO" ] && OS_INFO="$KERN"
  esc() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | tr -d '\r\n'; }
  HOST_J=$(esc "$HOST")
  KERN_J=$(esc "$KERN")
  OS_J=$(esc "$OS_INFO")
  TRANSPORT="local_agent"
  SSH_STATUS="not_applicable"
  if [ -n "${DOOPS_MACHINE_ID:-}" ]; then
    TRANSPORT="managed_ssh"
    SSH_STATUS="connected"
  fi

  CPU_WARN="${DOOPS_INPUT_CPU_WARN:-80}"
  CPU_CRIT="${DOOPS_INPUT_CPU_CRIT:-90}"
  MEM_WARN="${DOOPS_INPUT_MEM_WARN:-80}"
  MEM_CRIT="${DOOPS_INPUT_MEM_CRIT:-90}"
  DISK_WARN="${DOOPS_INPUT_DISK_WARN:-85}"
  DISK_CRIT="${DOOPS_INPUT_DISK_CRIT:-95}"
  eval_thresh() {
    if command -v awk >/dev/null 2>&1; then
      awk -v v="$1" -v w="$2" -v c="$3" 'BEGIN { if (v+0 >= c+0) print "critical"; else if (v+0 >= w+0) print "warning"; else print "pass" }'
    else
      printf 'pass'
    fi
  }
  worse_st() {
    if [ "$1" = "critical" ] || [ "$2" = "critical" ]; then
      printf 'critical'
    elif [ "$1" = "warning" ] || [ "$2" = "warning" ]; then
      printf 'warning'
    else
      printf 'pass'
    fi
  }
  sig_for() {
    case "$1" in
      critical) printf 'incident' ;;
      warning) printf 'warning' ;;
      *) printf '' ;;
    esac
  }

  METRICS=""
  add_m() {
    if [ -n "$METRICS" ]; then
      METRICS="${METRICS},$1"
    else
      METRICS="$1"
    fi
  }
  CHECKS='{"id":"runtime.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"posix_fallback","detail":"未检测到 python3，已降级为 POSIX sh 模式采集基础 CPU/内存/磁盘/进程指标（建议安装 python3 以启用完整基线）"}'
  add_c() {
    CHECKS="${CHECKS},$1"
  }
  GAPS='{"module":"runtime","reason":"目标主机未安装 python3","impact":"仅采集基础资源指标，完整基线未覆盖"}'
  add_g() {
    GAPS="${GAPS},$1"
  }

  CORES=""
  if command -v nproc >/dev/null 2>&1; then
    CORES=$(nproc 2>/dev/null || true)
  elif [ -r "$PROC_ROOT/cpuinfo" ]; then
    CORES=$(grep -c '^processor' "$PROC_ROOT/cpuinfo" 2>/dev/null || true)
  fi
  case "$CORES" in
    ''|*[!0-9]*) CORES="" ;;
    0) CORES="" ;;
    *) add_m "{\"key\":\"cpu_total_cores\",\"label\":\"CPU 总核数\",\"value\":${CORES},\"unit\":\"核\",\"status\":\"pass\"}" ;;
  esac

  CPU_PCT=""
  CPU_ST="pass"
  if [ -r "$PROC_ROOT/stat" ] && command -v awk >/dev/null 2>&1; then
    S1=$(awk '/^cpu /{print $2+$3+$4+$5+$6+$7+$8, $5+$6; exit}' "$PROC_ROOT/stat" 2>/dev/null || true)
    sleep 0.3 2>/dev/null || sleep 1 2>/dev/null || true
    S2=$(awk '/^cpu /{print $2+$3+$4+$5+$6+$7+$8, $5+$6; exit}' "$PROC_ROOT/stat" 2>/dev/null || true)
    if [ -n "$S1" ] && [ -n "$S2" ]; then
      CPU_PCT=$(printf '%s %s\n' "$S1" "$S2" | awk '{dt=$3-$1; di=$4-$2; if (dt>0) printf "%.1f", (dt-di)*100.0/dt}' 2>/dev/null || true)
    fi
  fi
  if [ -n "$CPU_PCT" ]; then
    CPU_ST=$(eval_thresh "$CPU_PCT" "$CPU_WARN" "$CPU_CRIT")
    add_m "{\"key\":\"cpu_percent\",\"label\":\"CPU 使用率\",\"value\":${CPU_PCT},\"unit\":\"%\",\"status\":\"${CPU_ST}\"}"
  fi

  LOAD1=""
  LOAD_ST="pass"
  if [ -r "$PROC_ROOT/loadavg" ] && command -v awk >/dev/null 2>&1; then
    LOAD1=$(awk '{print $1}' "$PROC_ROOT/loadavg" 2>/dev/null || true)
  fi
  case "$LOAD1" in
    [0-9]*)
      if [ -n "$CORES" ] && command -v awk >/dev/null 2>&1; then
        LOAD_ST=$(awk -v l="$LOAD1" -v c="$CORES" 'BEGIN { if (l+0 >= c*4) print "critical"; else if (l+0 >= c*2) print "warning"; else print "pass" }')
      fi
      add_m "{\"key\":\"load_1m\",\"label\":\"1分钟负载\",\"value\":${LOAD1},\"unit\":\"\",\"status\":\"${LOAD_ST}\"}"
      ;;
    *) LOAD1="" ;;
  esac

  UPTIME_S=""
  if [ -r "$PROC_ROOT/uptime" ] && command -v awk >/dev/null 2>&1; then
    UPTIME_S=$(awk '{printf "%.0f", $1}' "$PROC_ROOT/uptime" 2>/dev/null || true)
  fi
  case "$UPTIME_S" in
    [0-9]*) add_m "{\"key\":\"uptime_seconds\",\"label\":\"运行时长\",\"value\":${UPTIME_S},\"unit\":\"s\",\"status\":\"pass\"}" ;;
  esac

  M_PCT=""
  MEM_ST="pass"
  if [ -r "$PROC_ROOT/meminfo" ] && command -v awk >/dev/null 2>&1; then
    MEM_LINE=$(awk '
      /^MemTotal:/ {t=$2}
      /^MemAvailable:/ {a=$2; ha=1}
      /^MemFree:/ {f=$2}
      /^Buffers:/ {b=$2}
      /^Cached:/ {c=$2}
      END {
        if (t > 0) {
          avail = ha ? a : (f + b + c)
          used = t - avail
          if (used < 0) used = 0
          printf "%.0f %.0f %.1f", used*1024, t*1024, used*100.0/t
        }
      }' "$PROC_ROOT/meminfo" 2>/dev/null || true)
    if [ -n "$MEM_LINE" ]; then
      M_USED=$(printf '%s' "$MEM_LINE" | awk '{print $1}')
      M_TOT=$(printf '%s' "$MEM_LINE" | awk '{print $2}')
      M_PCT=$(printf '%s' "$MEM_LINE" | awk '{print $3}')
      MEM_ST=$(eval_thresh "$M_PCT" "$MEM_WARN" "$MEM_CRIT")
      add_m "{\"key\":\"memory_used_bytes\",\"label\":\"已用内存\",\"value\":${M_USED},\"unit\":\"B\",\"status\":\"${MEM_ST}\"}"
      add_m "{\"key\":\"memory_total_bytes\",\"label\":\"内存总量\",\"value\":${M_TOT},\"unit\":\"B\",\"status\":\"pass\"}"
      add_m "{\"key\":\"memory_percent\",\"label\":\"内存使用率\",\"value\":${M_PCT},\"unit\":\"%\",\"status\":\"${MEM_ST}\"}"
    fi
  fi

  RES_ST=$(worse_st "$CPU_ST" "$MEM_ST")
  RES_ST=$(worse_st "$RES_ST" "$LOAD_ST")
  if [ -n "$CPU_PCT" ] || [ -n "$M_PCT" ] || [ -n "$LOAD1" ]; then
    RES_SIG=$(sig_for "$RES_ST")
    RES_SIG_JSON=""
    [ -n "$RES_SIG" ] && RES_SIG_JSON=",\"signal_class\":\"${RES_SIG}\""
    add_c "{\"id\":\"host.cpu_memory\",\"name\":\"CPU 与内存水位 (M2)\",\"category\":\"resource\",\"status\":\"${RES_ST}\"${RES_SIG_JSON},\"value\":\"CPU ${CPU_PCT:--}% / 内存 ${M_PCT:--}%\",\"detail\":\"POSIX sh 降级采集：${CORES:--} 核 · Load1m ${LOAD1:--} · CPU ${CPU_PCT:--}% · 内存 ${M_PCT:--}%\"}"
  fi

  D_PCT=""
  DISK_ST="pass"
  if command -v df >/dev/null 2>&1 && command -v awk >/dev/null 2>&1; then
    DISK_LINE=$(df -Pk / 2>/dev/null | awk 'NR==2 && $2+0>0 {printf "%.0f %.0f %.1f", $3*1024, $2*1024, $3*100.0/$2}' || true)
    if [ -n "$DISK_LINE" ]; then
      D_USED=$(printf '%s' "$DISK_LINE" | awk '{print $1}')
      D_TOT=$(printf '%s' "$DISK_LINE" | awk '{print $2}')
      D_PCT=$(printf '%s' "$DISK_LINE" | awk '{print $3}')
      DISK_ST=$(eval_thresh "$D_PCT" "$DISK_WARN" "$DISK_CRIT")
      add_m "{\"key\":\"disk_used_bytes\",\"label\":\"根分区已用\",\"value\":${D_USED},\"unit\":\"B\",\"status\":\"${DISK_ST}\"}"
      add_m "{\"key\":\"disk_total_bytes\",\"label\":\"根分区总量\",\"value\":${D_TOT},\"unit\":\"B\",\"status\":\"pass\"}"
      add_m "{\"key\":\"disk_percent\",\"label\":\"磁盘使用率\",\"value\":${D_PCT},\"unit\":\"%\",\"status\":\"${DISK_ST}\"}"
      DISK_SIG=$(sig_for "$DISK_ST")
      DISK_SIG_JSON=""
      [ -n "$DISK_SIG" ] && DISK_SIG_JSON=",\"signal_class\":\"${DISK_SIG}\""
      add_c "{\"id\":\"host.disk\",\"name\":\"磁盘容量（按卷去重）\",\"category\":\"resource\",\"status\":\"${DISK_ST}\"${DISK_SIG_JSON},\"value\":\"/ ${D_PCT}%\",\"detail\":\"POSIX sh 降级采集根分区 / 使用率 ${D_PCT}%（阈值 ${DISK_WARN}%/${DISK_CRIT}%）\"}"
    fi
  fi
  if [ -z "$D_PCT" ]; then
    add_c '{"id":"host.disk","name":"磁盘容量（按卷去重）","category":"resource","status":"info","signal_class":"coverage_gap","value":"未采集","detail":"df 不可用或输出为空，磁盘容量未采集（不按 0 静默通过）"}'
    add_g '{"module":"disk","reason":"df 不可用或输出为空","impact":"根分区磁盘使用率未采集"}'
  fi

  PROCS_JSON=""
  PROCS_MEM_JSON=""
  if command -v ps >/dev/null 2>&1 && command -v awk >/dev/null 2>&1 && command -v sort >/dev/null 2>&1; then
    PS_RAW=$(ps -eo pid=,pcpu=,pmem=,comm= 2>/dev/null || true)
    if [ -n "$PS_RAW" ]; then
      PROCS_JSON=$(printf '%s\n' "$PS_RAW" | sort -k2,2nr 2>/dev/null | awk '
        $1 ~ /^[0-9]+$/ {
          pid = $1 + 0; cpu = $2 + 0; mem = $3 + 0;
          $1 = ""; $2 = ""; $3 = "";
          sub(/^[[:space:]]+/, "");
          if ($0 == "" || $0 == "ps" || $0 == "sh" || $0 == "awk" || $0 == "sort") next;
          gsub(/\\/, "\\\\"); gsub(/"/, "\\\"");
          if (n > 0) printf ",";
          printf "{\"pid\":%d,\"comm\":\"%s\",\"cpu_percent\":%.1f,\"memory_percent\":%.1f,\"mem_pct\":%.1f}", pid, $0, cpu, mem, mem;
          n++;
          if (n >= 10) exit;
        }' || true)
      PROCS_MEM_JSON=$(printf '%s\n' "$PS_RAW" | sort -k3,3nr 2>/dev/null | awk '
        $1 ~ /^[0-9]+$/ {
          pid = $1 + 0; cpu = $2 + 0; mem = $3 + 0;
          $1 = ""; $2 = ""; $3 = "";
          sub(/^[[:space:]]+/, "");
          if ($0 == "" || $0 == "ps" || $0 == "sh" || $0 == "awk" || $0 == "sort") next;
          gsub(/\\/, "\\\\"); gsub(/"/, "\\\"");
          if (n > 0) printf ",";
          printf "{\"pid\":%d,\"comm\":\"%s\",\"cpu_percent\":%.1f,\"memory_percent\":%.1f,\"mem_pct\":%.1f}", pid, $0, cpu, mem, mem;
          n++;
          if (n >= 10) exit;
        }' || true)
    fi
  fi

  OVERALL=$(worse_st "$RES_ST" "$DISK_ST")
  SUMMARY="已降级为 POSIX sh 模式采集基础资源指标（缺少 python3，CPU ${CPU_PCT:--}% / 内存 ${M_PCT:--}% / 根分区 ${D_PCT:--}%）"
  SUMMARY_J=$(esc "$SUMMARY")

  printf '## 主机资源与安全基线巡检（%s）\n\n' "$HOST"
  printf -- '- **综合结论**：\140%s\140 — %s\n\n' "$OVERALL" "$SUMMARY"
  cat <<'MD'
```json
MD
  printf '{"transport":"%s","ssh":{"channel_status":"%s"},"target":{"cluster":%s,"instance":%s},"status":"%s","summary":"%s","host":{"hostname":"%s","os":"%s","kernel":"%s"},"metrics":[%s],"top_cpu_processes":[%s],"top_mem_processes":[%s],"checks":[%s],"coverage_gaps":[%s]}\n' \
    "$TRANSPORT" "$SSH_STATUS" \
    "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")" \
    "$OVERALL" "$SUMMARY_J" \
    "$HOST_J" "$OS_J" "$KERN_J" "$METRICS" "$PROCS_JSON" "$PROCS_MEM_JSON" "$CHECKS" "$GAPS"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import hashlib
import json
import os
import platform
import re
import shutil
import socket
import subprocess
import time
from datetime import datetime, timezone

def _env_float(name, default, lo, hi):
    raw = (os.environ.get(name) or "").strip()
    if not raw:
        return default
    try:
        v = float(raw)
        return max(lo, min(hi, v))
    except ValueError:
        return default

def _env_int(name, default, lo, hi):
    raw = (os.environ.get(name) or "").strip()
    if not raw:
        return default
    try:
        v = int(float(raw))
        return max(lo, min(hi, v))
    except ValueError:
        return default

CPU_WARN = _env_float("DOOPS_INPUT_CPU_WARN", 80.0, 40.0, 99.0)
CPU_CRIT = _env_float("DOOPS_INPUT_CPU_CRIT", 90.0, CPU_WARN, 100.0)
MEM_WARN = _env_float("DOOPS_INPUT_MEM_WARN", 80.0, 40.0, 99.0)
MEM_CRIT = _env_float("DOOPS_INPUT_MEM_CRIT", 90.0, MEM_WARN, 100.0)
DISK_WARN = _env_float("DOOPS_INPUT_DISK_WARN", 85.0, 40.0, 99.0)
DISK_CRIT = _env_float("DOOPS_INPUT_DISK_CRIT", 95.0, DISK_WARN, 100.0)
ZOMBIE_WARN = _env_int("DOOPS_INPUT_ZOMBIE_WARN", 5, 1, 500)
DISK_IO_WARN_MS = _env_float("DOOPS_INPUT_DISK_IO_WARN_MS", 50.0, 5.0, 5000.0)
DISK_IO_CRIT_MS = _env_float("DOOPS_INPUT_DISK_IO_CRIT_MS", 200.0, DISK_IO_WARN_MS, 10000.0)
NTP_OFFSET_WARN_MS, NTP_OFFSET_CRIT_MS = 500.0, 5000.0
CLOCK_REF_SKEW_WARN_MS, CLOCK_REF_SKEW_CRIT_MS = 10000.0, 30000.0
GPU_MEM_WARN = _env_float("DOOPS_INPUT_GPU_MEM_WARN", 92.0, 50.0, 99.0)
GPU_MEM_CRIT = _env_float("DOOPS_INPUT_GPU_MEM_CRIT", 98.0, GPU_MEM_WARN, 100.0)
GPU_TEMP_WARN = _env_float("DOOPS_INPUT_GPU_TEMP_WARN", 85.0, 50.0, 105.0)
GPU_TEMP_CRIT = _env_float("DOOPS_INPUT_GPU_TEMP_CRIT", 92.0, GPU_TEMP_WARN, 110.0)
GPU_MINER_UTIL_MIN = 85.0
GPU_MINER_MEM_MAX_PCT = 5.0
GPU_MINER_MEM_MAX_MIB = 512.0
GPU_MINER_PROC_RE = re.compile(
    r"(^|[/\s_.-])(peakminer|xmrig|xmr-stak|minerd|cpuminer|ethminer|cgminer|ccminer|t-rex|nbminer|gminer|"
    r"lolminer|phoenixminer|nanominer|teamredminer|srbminer|bzminer|rigel|onezerominer|dynexsolve|aleo-prover|"
    r"wildrig|hellminer|verusminer|qubic-miner|ore-miner|kdevtmpfsi|kinsing)(?:[._-][0-9a-z_-]{1,24})?($|[/\s_.-])",
    re.IGNORECASE,
)
GPU_TRUSTED_OPT_PREFIXES = (
    "/opt/conda/", "/opt/nvidia/", "/opt/cuda/", "/opt/venv/", "/opt/pytorch/",
    "/opt/tritonserver/", "/opt/vllm/", "/opt/ollama/", "/opt/intel/", "/opt/rocm/",
)


def _is_untrusted_gpu_path(path):
    if not path:
        return False
    p = path.strip()
    is_del = p.endswith(" (deleted)")
    bp = p[:-10].strip() if is_del else p
    if bp.startswith(("/tmp/", "/var/tmp/", "/dev/shm/", "/run/shm/", "/memfd:")):
        return True
    if is_del:
        return not bp.startswith(("/usr/bin/", "/usr/sbin/", "/usr/lib/", "/bin/", "/sbin/"))
    if bp.startswith("/opt/") and not bp.startswith(GPU_TRUSTED_OPT_PREFIXES):
        if re.search(r"/(?:venv|\.venv|conda|miniconda\d*|anaconda\d*|env)/bin/(?:python[\d.]*|node|java)$", bp):
            return False
        return True
    return os.path.basename(bp.split(" ", 1)[0]).startswith(".")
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

def read_text(path):
    try:
        with open(path, "r", encoding="utf-8", errors="ignore") as f:
            return f.read().strip()
    except Exception:
        return ""

def run_cmd(cmd, timeout=5):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=timeout)
        return (r.stdout or b"").decode("utf-8", errors="replace") if r.returncode == 0 else ""
    except Exception:
        return ""

def parse_os_release():
    if platform.system() == "Darwin":
        ver = run_cmd(["sw_vers", "-productVersion"]).strip()
        return ("macOS %s" % ver).strip()
    raw = read_text("/etc/os-release")
    for line in raw.splitlines():
        if line.startswith("PRETTY_NAME="):
            return line.split("=", 1)[1].strip().strip('"')
    return platform.platform()

def detect_view_scope():
    """区分宿主机原生视角、容器 hostPID=true 视角与纯容器隔离视角（用 /proc/self/cgroup 而非 /proc/1/cgroup）。"""
    in_container = (
        os.path.exists("/.dockerenv")
        or os.path.exists("/run/.containerenv")
        or os.path.exists("/var/run/secrets/kubernetes.io/serviceaccount")
        or os.path.isdir("/host/proc")
    )
    if not in_container and platform.system() == "Linux":
        cg = read_text("/proc/self/cgroup")
        if any(tok in cg for tok in ("docker", "kubepods", "containerd", "crio")):
            in_container = True
    if not in_container:
        return False, True, "宿主机原生视角"
    pid1_raw = ""
    try:
        with open("/proc/1/cmdline", "rb") as f:
            pid1_raw = f.read().decode("utf-8", errors="ignore")
    except Exception:
        pid1_raw = ""
    pid1_parts = [p for p in pid1_raw.split("\x00") if p]
    pid1_base = os.path.basename(pid1_parts[0]) if pid1_parts else ""
    pid1_joined = " ".join(pid1_parts)
    if pid1_base in ("systemd", "init") and "sandbox-entrypoint" not in pid1_joined and "doops-agent" not in pid1_joined:
        return True, True, "容器(hostPID=true，宿主机进程可见)"
    return True, False, "纯容器视角(未开hostPID，仅容器内进程可见)"


def detect_k8s_pod_scope():
    """识别当前是否运行在 Kubernetes Pod 内，并探测同命名空间 Pod 实际分布的宿主节点清单。

    单副本 Deployment Pod 内的 df / free / /proc 只能看到其驻留的 1 台宿主机；
    若同命名空间工作负载实际分布于多台独立节点，必须显式告警避免单机数据误导全集群水位。
    非 K8s 宿主机 / SSH 目标 / 独立 Docker 容器立即返回 False，无额外开销。
    """
    in_k8s = bool(os.environ.get("KUBERNETES_SERVICE_HOST")) or os.path.exists("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
    if not in_k8s:
        return False, "", "", []
    ns = read_text("/var/run/secrets/kubernetes.io/serviceaccount/namespace") or os.environ.get("POD_NAMESPACE", "").strip()
    own_node = (os.environ.get("NODE_NAME") or os.environ.get("K8S_NODE_NAME") or "").strip()
    peer_nodes = []
    if shutil.which("kubectl") and ns:
        raw = run_cmd(["kubectl", "--request-timeout=5s", "get", "pods", "-n", ns, "-o", "json"], timeout=8)
        if raw.strip():
            try:
                doc = json.loads(raw)
                pod_host = socket.gethostname()
                node_set = set()
                for p in (doc.get("items") or []):
                    pname = (p.get("metadata") or {}).get("name", "")
                    nname = ((p.get("spec") or {}).get("nodeName") or "").strip()
                    if nname:
                        node_set.add(nname)
                    if not own_node and pname == pod_host and nname:
                        own_node = nname
                peer_nodes = sorted(node_set)
            except Exception:
                pass
    if own_node and own_node not in peer_nodes:
        peer_nodes = sorted(set(peer_nodes + [own_node]))
    return True, ns, own_node, peer_nodes

def read_cpu_ticks():
    raw = read_text("/proc/stat")
    for line in raw.splitlines():
        if line.startswith("cpu "):
            parts = [int(x) for x in line.split()[1:9] if x.isdigit()]
            if len(parts) >= 4:
                total = sum(parts)
                idle = parts[3] + (parts[4] if len(parts) > 4 else 0)
                return total, idle
    return None

VIRTUAL_NET_PREFIXES = (
    "lo", "veth", "docker", "br-", "cni", "flannel", "cali",
    "virbr", "kube-ipvs", "kube-dummy", "nodelocaldns", "tunl",
    "cilium", "dummy", "lxc", "podman", "vxlan", "geneve",
    "gre", "gretap", "erspan", "ip_vti", "ip6_vti", "ip6gre", "ip6tnl", "sit", "teql",
)

def read_net_dev(prefer_host_ns=False):
    """读取网卡累计字节与错包计数；hostPID 容器优先读 /proc/1/net/dev 获取宿主机真实物理网卡。"""
    if platform.system() != "Linux":
        return None
    raw = ""
    if prefer_host_ns:
        raw = read_text("/proc/1/net/dev")
    if not raw:
        raw = read_text("/proc/net/dev")
    if not raw:
        return None
    stats = {}
    for line in raw.splitlines()[2:]:
        if ":" not in line:
            continue
        iface, rest = line.split(":", 1)
        iface = iface.strip()
        parts = rest.split()
        if len(parts) < 12:
            continue
        try:
            rx_bytes = int(parts[0])
            rx_errs = int(parts[2])
            rx_drop = int(parts[3])
            tx_bytes = int(parts[8])
            tx_errs = int(parts[10])
            tx_drop = int(parts[11])
        except ValueError:
            continue
        stats[iface] = (rx_bytes, tx_bytes, rx_errs + tx_errs, rx_drop + tx_drop)
    return stats

def collect_cpu_and_network(prefer_host_net=False):
    """在同一个 250ms 窗口内同时采样 CPU (/proc/stat) 与物理网卡 (/proc/net/dev)，避免叠加等待耗时。"""
    cores = os.cpu_count() or 1
    cpu_pct = None
    net_rows = []
    net_rx_bps = None
    net_tx_bps = None
    net_total_bps = None
    net_err_delta = 0
    net_note = ""

    if platform.system() == "Linux":
        t0 = read_cpu_ticks()
        n0 = read_net_dev(prefer_host_ns=prefer_host_net)
        ts0 = time.monotonic()
        time.sleep(0.25)
        ts1 = time.monotonic()
        t1 = read_cpu_ticks()
        n1 = read_net_dev(prefer_host_ns=prefer_host_net)
        dt_sec = max(0.05, ts1 - ts0)
        if t0 and t1 and t1[0] > t0[0]:
            dt = t1[0] - t0[0]
            di = max(0, t1[1] - t0[1])
            cpu_pct = round(max(0.0, min(100.0, ((dt - di) / dt) * 100.0)), 2)
        if n0 is not None and n1 is not None:
            non_lo = [k for k in n1.keys() if k != "lo" and k in n0]
            physical = [k for k in non_lo if not k.startswith(VIRTUAL_NET_PREFIXES)]
            selected = physical if physical else non_lo
            if not selected:
                net_note = "仅检测到 loopback 接口（lo）"
            else:
                rx_sum = 0.0
                tx_sum = 0.0
                for iface in sorted(selected):
                    r0, x0, e0, d0 = n0[iface]
                    r1, x1, e1, d1 = n1[iface]
                    rx_rate = round(max(0, r1 - r0) / dt_sec, 1)
                    tx_rate = round(max(0, x1 - x0) / dt_sec, 1)
                    errs = max(0, (e1 - e0) + (d1 - d0))
                    rx_sum += rx_rate
                    tx_sum += tx_rate
                    net_err_delta += errs
                    net_rows.append({
                        "interface": iface,
                        "rx_bytes_per_sec": rx_rate,
                        "tx_bytes_per_sec": tx_rate,
                        "errors_delta": errs,
                        "virtual": iface.startswith(VIRTUAL_NET_PREFIXES),
                    })
                net_rows.sort(key=lambda r: -(r["rx_bytes_per_sec"] + r["tx_bytes_per_sec"]))
                net_rx_bps = round(rx_sum, 1)
                net_tx_bps = round(tx_sum, 1)
                net_total_bps = round(rx_sum + tx_sum, 1)
        else:
            net_note = "/proc/net/dev 不可读"
    else:
        out = run_cmd(["ps", "-A", "-o", "%cpu="])
        vals = []
        for line in out.splitlines():
            try:
                vals.append(float(line.strip()))
            except ValueError:
                pass
        if vals:
            cpu_pct = round(min(100.0, sum(vals) / max(1, cores)), 2)
        net_note = "非 Linux 平台未采样 /proc/net/dev"
    load1 = None
    try:
        load1 = round(os.getloadavg()[0], 2)
    except Exception:
        pass
    return cores, cpu_pct, load1, (net_rows, net_rx_bps, net_tx_bps, net_total_bps, net_err_delta, net_note)

def collect_memory():
    extra = {
        "shared_bytes": 0,
        "avail_bytes": 0,
        "buff_cache_bytes": 0,
        "swap_total_bytes": 0,
        "swap_used_bytes": 0,
        "shared_pct": 0.0,
    }
    if platform.system() == "Linux":
        info = {}
        for line in read_text("/proc/meminfo").splitlines():
            if ":" in line:
                k, v = line.split(":", 1)
                toks = v.strip().split()
                if toks and toks[0].isdigit():
                    info[k.strip()] = int(toks[0]) * 1024
        total = info.get("MemTotal", 0)
        avail = info.get("MemAvailable", info.get("MemFree", 0))
        shared = info.get("Shmem", 0)
        buff_cache = info.get("Buffers", 0) + info.get("Cached", 0) + info.get("SReclaimable", 0)
        swap_total = info.get("SwapTotal", 0)
        swap_free = info.get("SwapFree", 0)
        swap_used = max(0, swap_total - swap_free)
        if total > 0:
            used = max(0, total - avail)
            pct = round((used / total) * 100.0, 2)
            extra.update({
                "shared_bytes": shared,
                "avail_bytes": avail,
                "buff_cache_bytes": buff_cache,
                "swap_total_bytes": swap_total,
                "swap_used_bytes": swap_used,
                "shared_pct": round((shared / total) * 100.0, 2),
            })
            return total, used, pct, info.get("Slab", 0), extra
    elif platform.system() == "Darwin":
        raw_total = run_cmd(["sysctl", "-n", "hw.memsize"]).strip()
        if raw_total.isdigit():
            total = int(raw_total)
            vm = run_cmd(["vm_stat"])
            page_size = 4096
            for line in vm.splitlines():
                if "page size of" in line:
                    for tok in line.split():
                        if tok.isdigit():
                            page_size = int(tok)
                            break
            pages = {}
            for line in vm.splitlines():
                if ":" in line:
                    k, v = line.split(":", 1)
                    v = v.strip().rstrip(".")
                    if v.isdigit():
                        pages[k.strip()] = int(v)
            used_pages = pages.get("Pages active", 0) + pages.get("Pages wired down", 0) + pages.get("Pages occupied by compressor", 0)
            used = min(total, used_pages * page_size)
            pct = round((used / total) * 100.0, 2) if total > 0 else 0.0
            extra["avail_bytes"] = max(0, total - used)
            return total, used, pct, 0, extra
    return 0, 0, None, 0, extra

def collect_mounts_dedup():
    """按设备/文件系统去重共享存储（spec 红线：同盘多挂载点不得重复累加）。

    去重优先级（每条都基于可核验的设备身份，禁止把 df 的 source 文本当设备唯一键：
    overlay 的 source 字面量都是 "overlay"，用文本判等会把任意第二个 overlay 误并入 /）：
      1. st_dev 相同的同一文件系统（bind mount / 同一设备多次挂载）
      2. source 是真实块设备路径（/dev/...）且完全相同
      3. 容量/用量三元组完全一致，且至少一侧 source 不是 /dev/ 块设备
         （容器 overlay 与其底层文件系统指向同一卷）
      4. 两侧 source 都不是 /dev/ 块设备，容量与已用都在 5% 容差内
         → 判为疑似同一底层文件系统，按较大者计一次并记入「去重不确定性」（不静默虚增）
    """
    out = run_cmd(["df", "-P", "-k"])
    skip_fs = {"tmpfs", "devtmpfs", "shm", "proc", "sysfs", "cgroup", "cgroup2", "devfs", "map", "squashfs", "nsfs", "iso9660", "romfs"}
    skip_mount_prefixes = (
        "/proc", "/sys", "/dev", "/run/secrets", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf",
        "/snap", "/host/snap",
        "/run/containerd", "/host/run/containerd",
        "/var/lib/containerd", "/host/var/lib/containerd",
        "/var/lib/docker/overlay2", "/host/var/lib/docker/overlay2",
        "/var/lib/kubelet/pods", "/host/var/lib/kubelet/pods",
    )
    mount_fstypes = {}
    if platform.system() == "Linux":
        for mline in read_text("/proc/mounts").splitlines():
            mp = mline.split()
            if len(mp) >= 3:
                mount_fstypes[mp[1].replace("\\040", " ")] = mp[2].lower()
    rows = []
    for line in out.splitlines()[1:]:
        parts = line.split()
        if len(parts) < 6:
            continue
        src, blk_s, used_s, avail_s, _cap, mnt = parts[0], parts[1], parts[2], parts[3], parts[4], " ".join(parts[5:])
        fstype = mount_fstypes.get(mnt, "")
        if src.lower() in skip_fs or fstype in skip_fs or any(mnt == p or mnt.startswith(p + "/") for p in skip_mount_prefixes):
            continue
        if not (blk_s.isdigit() and used_s.isdigit() and avail_s.isdigit()):
            continue
        tb = int(blk_s) * 1024
        ub = int(used_s) * 1024
        ab = int(avail_s) * 1024
        if tb <= 0:
            continue
        try:
            st_dev = os.stat(mnt).st_dev
        except Exception:
            st_dev = None
        rows.append({"src": src, "mnt": mnt, "tb": tb, "ub": ub, "ab": ab,
                     "pct": round((ub / tb) * 100.0, 2), "st_dev": st_dev})
    # 大容量优先成为代表卷：近似去重时保留较大的一份，避免把宿主根盘误判成小视图
    rows.sort(key=lambda r: r["tb"], reverse=True)

    def _is_dev(s):
        return s.startswith("/dev/")

    mounts = []
    seen_dev = {}
    seen_src = {}
    seen_triple = {}
    kept = []
    total_bytes = 0
    used_bytes = 0
    max_pct = 0.0
    worst_mount = "/"
    uncertain = []

    for r in rows:
        src, mnt, tb, ub, ab = r["src"], r["mnt"], r["tb"], r["ub"], r["ab"]
        pct, st_dev = r["pct"], r["st_dev"]
        dev_key = "dev:%s" % st_dev if st_dev is not None else None
        src_key = "src:%s" % src if src and src != "none" else None
        triple_key = "size:%d:%d:%d" % (tb, ub, ab)
        reason = None
        if dev_key and dev_key in seen_dev:
            reason = "同一文件系统（st_dev=%s 相同，已由 %s 计入）" % (st_dev, seen_dev[dev_key])
        elif src_key and _is_dev(src) and src_key in seen_src:
            reason = "同一块设备 %s（已由 %s 计入）" % (src, seen_src[src_key])
        elif triple_key in seen_triple and (not _is_dev(src) or not _is_dev(seen_triple[triple_key][1])):
            reason = "容量/用量完全一致且非块设备源，与 %s 视为同一卷" % seen_triple[triple_key][0]
        else:
            tol_ub = max(int(tb * 0.05), 64 * 1024 * 1024)
            for k in kept:
                # 只有至少一侧是非 /dev/ 虚拟源（overlay、virtiofs 等）才允许近似归并：
                # overlay 的 statfs 常报底层设备原始容量（如 65536KiB），而其 lowerdir 的
                # ext4 报可用容量（如 56037KiB），三元组不完全相等但确为同一卷（QA-01 D3）。
                # 两个真实块设备之间永不近似合并，避免把两块同容量盘误当一卷。
                if _is_dev(src) and _is_dev(k["src"]):
                    continue
                if abs(k["tb"] - tb) <= max(int(k["tb"] * 0.05), 64 * 1024 * 1024) and abs(k["ub"] - ub) <= tol_ub:
                    reason = "疑似同一底层文件系统（容量/已用差异 <=5%%，已由 %s 计入）" % k["mnt"]
                    uncertain.append("%s(t=%sGiB)≈%s(t=%sGiB)" % (mnt, round(tb / (1024 ** 3), 2), k["mnt"], round(k["tb"] / (1024 ** 3), 2)))
                    break
        if reason is None:
            if dev_key:
                seen_dev[dev_key] = mnt
            if src_key and _is_dev(src):
                seen_src[src_key] = mnt
            seen_triple.setdefault(triple_key, (mnt, src))
            kept.append({"src": src, "mnt": mnt, "tb": tb, "ub": ub})
            total_bytes += tb
            used_bytes += ub
        if pct >= max_pct:
            max_pct = pct
            worst_mount = mnt
        mounts.append({
            "mount": mnt,
            "source": src,
            "total_gib": round(tb / (1024 ** 3), 2),
            "used_gib": round(ub / (1024 ** 3), 2),
            "used_pct": pct,
            "shared_volume": reason is not None,
            "dedupe_reason": reason or "",
        })
    return mounts, total_bytes, used_bytes, round(max_pct, 2), worst_mount, uncertain

def collect_uptime():
    if platform.system() == "Linux":
        raw = read_text("/proc/uptime")
        if raw:
            try:
                return round(float(raw.split()[0]), 1)
            except ValueError:
                pass
    return None

def collect_processes():
    """返回 (总进程数, 僵尸数)；任一为 None 表示未能采集，调用方必须显式告警。"""
    out = run_cmd(["ps", "-eo", "stat="])
    if out.strip():
        lines = [ln.strip() for ln in out.splitlines() if ln.strip()]
        return len(lines), sum(1 for ln in lines if ln.startswith("Z"))
    fallback = run_cmd(["ps", "-ef"])
    if fallback.strip():
        lines = [ln for ln in fallback.splitlines()[1:] if ln.strip()]
        return len(lines), None
    return None, None

def collect_top_processes():
    """仅采集进程短名 comm（绝不采集命令行参数，避免泄漏凭据），排除巡检自身 PID，返回 (top_cpu, top_mem)。"""
    out = run_cmd(["ps", "-eo", "pid=,pcpu=,pmem=,comm="])
    if not out.strip():
        return [], []
    my_pid = os.getpid()
    parent_pid = os.getppid()
    rows = []
    for line in out.splitlines():
        parts = line.strip().split(None, 3)
        if len(parts) < 4:
            continue
        try:
            pid = int(parts[0])
            pcpu = round(float(parts[1]), 1)
            pmem = round(float(parts[2]), 1)
        except ValueError:
            continue
        if pid in (my_pid, parent_pid):
            continue
        comm = parts[3].strip()
        if not comm or comm == "ps":
            continue
        rows.append({"pid": pid, "cpu_percent": pcpu, "memory_percent": pmem, "mem_pct": pmem, "comm": comm})
    top_cpu = sorted(rows, key=lambda r: (-r["cpu_percent"], -r["memory_percent"]))
    top_mem = sorted(rows, key=lambda r: (-r["memory_percent"], -r["cpu_percent"]))
    return top_cpu, top_mem

def _parse_float_opt(raw):
    s = (raw or "").strip()
    if not s or s.upper() in ("N/A", "[N/A]", "NONE", "[NOT SUPPORTED]"):
        return None
    try:
        return float(s)
    except ValueError:
        return None

def collect_gpus(allow_host_nsenter=False):
    """探测 NVIDIA GPU 利用率/显存/温度/功耗/UUID/ECC；hostPID 容器可经只读 nsenter -t 1 -m 调用宿主 nvidia-smi；无 GPU 时返回空列表。"""
    query_ecc_args = [
        "--query-gpu=index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,uuid,ecc.errors.uncorrected.volatile.total",
        "--format=csv,noheader,nounits",
    ]
    query_args = [
        "--query-gpu=index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,uuid",
        "--format=csv,noheader,nounits",
    ]
    out = ""
    nvsmi = shutil.which("nvidia-smi")
    if not nvsmi:
        for cand in ("/usr/local/nvidia/bin/nvidia-smi", "/usr/bin/nvidia-smi"):
            if os.path.isfile(cand) and os.access(cand, os.X_OK):
                nvsmi = cand
                break
    if nvsmi:
        prefix = [nvsmi]
        out = run_cmd(prefix + query_ecc_args, timeout=5)
        if not out.strip():
            out = run_cmd(prefix + query_args, timeout=5)
    else:
        prefix = None
    if not out.strip() and allow_host_nsenter:
        nsenter = shutil.which("nsenter")
        if nsenter:
            prefix = [nsenter, "-t", "1", "-m", "--", "nvidia-smi"]
            out = run_cmd(prefix + query_ecc_args, timeout=5)
            if not out.strip():
                out = run_cmd(prefix + query_args, timeout=5)
    if not out.strip():
        return [], []
    gpus = []
    for line in out.splitlines():
        parts = [p.strip() for p in line.split(",")]
        if len(parts) < 6:
            continue
        idx = _parse_float_opt(parts[0])
        name = parts[1] if parts[1] else "NVIDIA GPU"
        util = _parse_float_opt(parts[2])
        mem_used = _parse_float_opt(parts[3])
        mem_total = _parse_float_opt(parts[4])
        temp = _parse_float_opt(parts[5])
        power = _parse_float_opt(parts[6]) if len(parts) > 6 else None
        raw_uuid = parts[7].strip() if len(parts) > 7 else ""
        ecc_raw = _parse_float_opt(parts[8]) if len(parts) > 8 else None
        uuid_ok = (
            len(raw_uuid) == 40
            and raw_uuid.startswith("GPU-")
            and all(raw_uuid[pos] == "-" for pos in (12, 17, 22, 27))
            and all(ch in "0123456789abcdef" for i, ch in enumerate(raw_uuid[4:]) if (i + 4) not in (12, 17, 22, 27))
        )
        gpu_uuid = raw_uuid if uuid_ok else ""
        mem_pct = round((mem_used / mem_total) * 100.0, 2) if (mem_used is not None and mem_total and mem_total > 0) else None
        gpu_row = {
            "index": int(idx) if idx is not None else len(gpus),
            "name": name,
            "util_pct": round(util, 1) if util is not None else None,
            "mem_used_mib": int(round(mem_used)) if mem_used is not None else None,
            "mem_total_mib": int(round(mem_total)) if mem_total is not None else None,
            "mem_pct": mem_pct,
            "temp_c": round(temp, 1) if temp is not None else None,
            "power_w": round(power, 1) if power is not None else None,
            "ecc_uncorrected": int(round(ecc_raw)) if ecc_raw is not None else 0,
        }
        if gpu_uuid:
            gpu_row["uuid"] = gpu_uuid
        gpus.append(gpu_row)
    gpu_procs = []
    if gpus and prefix:
        pout = run_cmd(prefix + ["--query-compute-apps=pid,process_name,used_gpu_memory", "--format=csv,noheader,nounits"], timeout=5)
        for pline in pout.splitlines():
            pcols = [c.strip() for c in pline.split(",")]
            if len(pcols) < 3:
                continue
            comm = os.path.basename(pcols[1]) if pcols[1] else "unknown"
            exe_path = ""
            if pcols[0].isdigit():
                try:
                    exe_path = os.readlink("/proc/%s/exe" % pcols[0])
                except Exception:
                    exe_path = ""
            gpu_procs.append({"pid": pcols[0], "comm": comm, "raw_path": pcols[1], "exe_path": exe_path, "used_mib": _parse_float_opt(pcols[2])})
    return gpus, gpu_procs


CONTAINER_BYTE_MULT = {
    "b": 1, "kb": 1000, "kib": 1024, "mb": 1000 ** 2, "mib": 1024 ** 2,
    "gb": 1000 ** 3, "gib": 1024 ** 3, "tb": 1000 ** 4, "tib": 1024 ** 4,
    "pb": 1000 ** 5, "pib": 1024 ** 5,
}

def _parse_container_pct(s):
    m = re.search(r"([0-9]+(?:\.[0-9]+)?)", str(s or ""))
    return round(float(m.group(1)), 2) if m else None

def _parse_container_bytes(s):
    m = re.match(r"\s*([0-9.]+)\s*([KMGTP]i?B|B)\s*$", str(s or ""), re.IGNORECASE)
    if not m:
        return None
    mult = CONTAINER_BYTE_MULT.get(m.group(2).lower())
    return int(float(m.group(1)) * mult) if mult else None

def collect_local_containers():
    """在非 K8s 宿主机存在可用 Docker / nerdctl / Podman 守护进程时只读采集运行容器水位；K8s Pod 或无运行时静默返回空。"""
    if os.environ.get("KUBERNETES_SERVICE_HOST"):
        return None, [], [], ""
    runtime = None
    running_hint = None
    for cand in ("docker", "nerdctl", "podman"):
        if not shutil.which(cand):
            continue
        try:
            r = subprocess.run([cand, "info", "--format", "{{.ContainersRunning}}"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=2)
            if r.returncode == 0:
                runtime = cand
                hint = (r.stdout or b"").decode("utf-8", errors="replace").strip()
                if hint.isdigit():
                    running_hint = int(hint)
                break
        except Exception:
            continue
    if not runtime:
        return None, [], [], ""
    if running_hint == 0:
        return runtime, [], [], ""
    try:
        r = subprocess.run([runtime, "stats", "--no-stream", "--format", "{{json .}}"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=4)
        stats_out = (r.stdout or b"").decode("utf-8", errors="replace")
        stats_err = (r.stderr or b"").decode("utf-8", errors="replace")
        if r.returncode != 0:
            err_msg = (stats_err or stats_out or ("stats exited %d" % r.returncode)).strip()
            return runtime, [], [], err_msg or ("stats exited %d" % r.returncode)
    except Exception as e:
        return runtime, [], [], str(e) or "stats exception"
    containers = []
    c_series = []
    seen = set()
    for line in stats_out.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            row = json.loads(line)
        except Exception:
            continue
        cpu = _parse_container_pct(row.get("CPUPerc"))
        mem_pct = _parse_container_pct(row.get("MemPerc"))
        used_bytes = limit_bytes = None
        mu = str(row.get("MemUsage") or "")
        if "/" in mu:
            left, right = mu.split("/", 1)
            used_bytes = _parse_container_bytes(left)
            limit_bytes = _parse_container_bytes(right)
        if mem_pct is None and used_bytes and limit_bytes:
            mem_pct = round(used_bytes * 100.0 / limit_bytes, 2)
        st = "critical" if (mem_pct is not None and mem_pct >= 92.0) else ("warning" if (mem_pct is not None and mem_pct >= 80.0) else "pass")
        cname = str(row.get("Name") or row.get("ID") or "").lstrip("/")
        containers.append({
            "name": cname,
            "cpu_percent": cpu,
            "mem_percent": mem_pct,
            "mem_usage": mu,
            "mem_limit_bytes": limit_bytes,
            "pids": str(row.get("PIDs") or ""),
            "status": st,
        })
        cid = re.sub(r"[^A-Za-z0-9._-]", "-", cname.strip()).strip("-._")
        if cid and cid not in seen:
            seen.add(cid)
            if cpu is not None and cpu >= 0:
                c_series.append({"asset_type": "container", "asset_id": cid, "origin": "container_stats", "metric": "cpu", "device_id": "", "value": round(cpu / 100.0, 4)})
            eff_used = used_bytes if (used_bytes is not None and used_bytes >= 0) else (round((mem_pct / 100.0) * limit_bytes) if (mem_pct is not None and mem_pct >= 0 and limit_bytes is not None and limit_bytes > 0) else None)
            if eff_used is not None:
                c_series.append({"asset_type": "container", "asset_id": cid, "origin": "container_stats", "metric": "memory", "device_id": "", "value": eff_used})
            if limit_bytes is not None and limit_bytes >= 0:
                c_series.append({"asset_type": "container", "asset_id": cid, "origin": "container_stats", "metric": "memory_limit", "device_id": "", "value": limit_bytes})
    return runtime, containers, c_series, ""

def fmt_bytes(n):
    """人类可读字节数（检查项 detail 用，不做单位换算精度承诺）。"""
    v = float(n)
    for unit in ("B", "KiB", "MiB", "GiB", "TiB"):
        if v < 1024 or unit == "TiB":
            return "%s%s" % (int(v) if unit == "B" else round(v, 2), unit)
        v /= 1024
    return "%dB" % n

# /proc/diskstats 只暴露计数器，虚拟设备与分区计数器会重复计量，必须显式排除（不猜容量）
VIRTUAL_DEV_PREFIXES = ("loop", "ram", "fd", "sr", "zram", "nbd", "dm-", "md", "drbd")

def _is_virtual_dev(name):
    return name.startswith(VIRTUAL_DEV_PREFIXES)

def _is_partition_name(name, names):
    """分区计数器是整盘计数的子集：sda1/sda、nvme0n1p1/nvme0n1、vda1/vda。"""
    for parent in names:
        if parent == name or not name.startswith(parent):
            continue
        rest = name[len(parent):]
        if rest.isdigit() or (rest[:1] == "p" and rest[1:].isdigit()):
            return True
    return False

def collect_disk_io():
    """返回 (per_device_rows, reason)；reason 非空表示未采到物理块设备计数器，调用方必须显式告警。

    字段口径（/proc/diskstats 第 4 段起）：读完成数、读扇区数、读耗时 ms、写完成数、写扇区数、写耗时 ms；
    扇区固定 512 字节。分区与虚拟设备在采集阶段排除，避免同一物理盘重复计量（红线 2 同源问题）。
    """
    if platform.system() != "Linux":
        return [], "/proc/diskstats 仅 Linux 内核提供，当前平台无块设备计数器，磁盘 I/O 与延迟未知（不按 0 静默通过）"
    raw = read_text("/proc/diskstats")
    if not raw:
        return [], "/proc/diskstats 不可读（容器未暴露 proc 或无权限），磁盘 I/O 与延迟未知（不按 0 静默通过）"
    rows = []
    for line in raw.splitlines():
        parts = line.split()
        if len(parts) < 14:
            continue
        try:
            reads, sectors_read, ms_read = int(parts[3]), int(parts[5]), int(parts[6])
            writes, sectors_written, ms_write = int(parts[7]), int(parts[9]), int(parts[10])
        except ValueError:
            continue
        ios = reads + writes
        rows.append({
            "device": parts[2],
            "reads": reads,
            "writes": writes,
            "read_bytes": sectors_read * 512,
            "write_bytes": sectors_written * 512,
            "latency_ms": round((ms_read + ms_write) / float(ios), 2) if ios > 0 else None,
        })
    names = set(r["device"] for r in rows)
    kept = [r for r in rows if not _is_virtual_dev(r["device"]) and not _is_partition_name(r["device"], names)]
    if not kept:
        return [], ("/proc/diskstats 只含虚拟设备或分区计数器（已排除 loop/ram/dm-/md-/sr/zram/nbd 与分区），"
                    "容器内看不到物理块设备，磁盘 I/O 与延迟未知（不按 0 静默通过）")
    kept.sort(key=lambda r: -(r["read_bytes"] + r["write_bytes"]))
    return kept, ""

DISK_DEVICE_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$")

def _read_kernel_ticks():
    """/proc/stat 汇总行：返回 (total, kernel)，kernel = system + irq + softirq。"""
    for line in read_text("/proc/stat").splitlines():
        if line.startswith("cpu "):
            vals = [int(x) for x in line.split()[1:] if x.isdigit()]
            if len(vals) >= 7:
                return sum(vals), vals[2] + vals[5] + vals[6]
    return None

def _read_disk_counters():
    """物理整盘的累计计数（读/写完成数、扇区数、耗时 ms），最多 16 块，排除虚拟设备与分区。"""
    rows = {}
    raw = read_text("/proc/diskstats")
    lines = [l.split() for l in raw.splitlines()]
    names = set(p[2] for p in lines if len(p) >= 14)
    for parts in lines:
        if len(parts) < 14:
            continue
        name = parts[2]
        if _is_virtual_dev(name) or _is_partition_name(name, names) or not DISK_DEVICE_RE.match(name):
            continue
        try:
            rows[name] = (parts[0] + ":" + parts[1], int(parts[3]), int(parts[7]), int(parts[5]), int(parts[9]), int(parts[6]), int(parts[10]))
        except ValueError:
            continue
    return rows

def collect_rate_series(slab_bytes):
    """在 250ms 窗口内两次采样，输出通用 series[]：每块物理盘的 IOPS / 吞吐 / 读写延迟，
    以及内核 CPU 核数与 Slab 内存（asset_type=kernel）。不可得的值不输出，不补 0。"""
    series = []
    if platform.system() != "Linux":
        return series
    k0, d0 = _read_kernel_ticks(), _read_disk_counters()
    t0 = time.monotonic()
    time.sleep(0.25)
    k1, d1 = _read_kernel_ticks(), _read_disk_counters()
    dt = max(0.05, time.monotonic() - t0)

    def add(asset_type, metric, value, device=""):
        series.append({"asset_type": asset_type, "asset_id": "", "origin": "agent_host",
                       "metric": metric, "device_id": device, "value": round(value, 3)})

    if k0 and k1 and k1[0] > k0[0] and k1[1] >= k0[1]:
        add("kernel", "cpu", (k1[1] - k0[1]) / float(k1[0] - k0[0]) * (os.cpu_count() or 1))
    if slab_bytes:
        add("kernel", "memory", float(slab_bytes))
    for name in sorted(d1):
        b, a = d0.get(name), d1[name]
        if not b or b[0] != a[0] or any(a[i] < b[i] for i in range(1, 7)):
            continue
        d_reads, d_writes = a[1] - b[1], a[2] - b[2]
        add("machine", "disk_read_iops", d_reads / dt, name)
        add("machine", "disk_write_iops", d_writes / dt, name)
        add("machine", "disk_read_bytes_per_second", (a[3] - b[3]) * 512 / dt, name)
        add("machine", "disk_write_bytes_per_second", (a[4] - b[4]) * 512 / dt, name)
        if d_reads > 0:
            add("machine", "disk_read_latency_ms", (a[5] - b[5]) / float(d_reads), name)
        if d_writes > 0:
            add("machine", "disk_write_latency_ms", (a[6] - b[6]) / float(d_writes), name)
    return series

def run_cmd_rc(cmd, timeout=3):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        return r.returncode, (r.stdout or b"").decode("utf-8", errors="replace"), (r.stderr or b"").decode("utf-8", errors="replace")
    except FileNotFoundError:
        return 127, "", "not_found"
    except Exception as e:
        return 1, "", str(e)

def _run_host_tool(cmd, allow_host_nsenter=False, timeout=3):
    rc, out, err = run_cmd_rc(cmd, timeout=timeout)
    if (rc == 127 or (rc != 0 and not out.strip())) and allow_host_nsenter:
        nsenter = shutil.which("nsenter")
        if nsenter:
            rc2, out2, err2 = run_cmd_rc([nsenter, "-t", "1", "-m", "-u", "-i", "-n", "--"] + cmd, timeout=timeout)
            if rc2 != 127:
                return rc2, out2, err2
    return rc, out, err

def _parse_timesync_offset_ms(raw):
    m = re.search(r"([+-]?\d+(?:\.\d+)?)\s*(us|ms|s)\b", raw or "", re.IGNORECASE)
    if not m:
        return None
    val = float(m.group(1))
    unit = m.group(2).lower()
    if unit == "us":
        return round(val / 1000.0, 3)
    if unit == "s":
        return round(val * 1000.0, 2)
    return round(val, 2)

def collect_clock_sync(allow_host_nsenter=False, in_container=False):
    host_epoch_ms = int(time.time() * 1000)
    host_utc = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    ref_skew_ms = None
    ref_raw = (os.environ.get("DOOPS_INPUT_REF_EPOCH_MS") or "").strip()
    if ref_raw.isdigit():
        ref_skew_ms = round(float(host_epoch_ms - int(ref_raw)), 1)

    source = ""
    synced = None
    offset_ms = None
    stratum = None
    ref_server = ""

    if platform.system() == "Linux":
        rc, out, _ = _run_host_tool(["chronyc", "-n", "tracking"], allow_host_nsenter)
        if rc == 0 and out.strip():
            source = "chrony"
            leap = ""
            for line in out.splitlines():
                if ":" not in line:
                    continue
                k, v = [x.strip() for x in line.split(":", 1)]
                kl = k.lower()
                if kl == "reference id":
                    ref_server = v
                elif kl == "stratum":
                    try:
                        stratum = int(v.split()[0])
                    except Exception:
                        pass
                elif kl == "system time":
                    m = re.search(r"([+-]?\d+(?:\.\d+)?)\s+seconds?\s+(fast|slow)", v, re.IGNORECASE)
                    if m:
                        sec = float(m.group(1))
                        offset_ms = round((-sec if m.group(2).lower() == "slow" else sec) * 1000.0, 2)
                elif kl == "last offset" and offset_ms is None:
                    m = re.search(r"([+-]?\d+(?:\.\d+)?)\s+seconds?", v, re.IGNORECASE)
                    if m:
                        offset_ms = round(float(m.group(1)) * 1000.0, 2)
                elif kl == "leap status":
                    leap = v
            synced = (leap.lower() != "not synchronised") and (stratum is None or stratum < 16)

        if not source:
            rc, out, _ = _run_host_tool(["timedatectl", "show", "-p", "NTPSynchronized", "-p", "NTP"], allow_host_nsenter)
            if rc == 0 and out.strip():
                kv = dict(line.split("=", 1) for line in out.splitlines() if "=" in line)
                if "NTPSynchronized" in kv:
                    source = "systemd-timesyncd"
                    synced = kv["NTPSynchronized"].strip().lower() == "yes"
            if not source:
                rc, out, _ = _run_host_tool(["timedatectl", "status"], allow_host_nsenter)
                if rc == 0 and out.strip():
                    for line in out.splitlines():
                        low = line.lower()
                        if "synchronized:" in low:
                            source = "systemd-timesyncd"
                            synced = line.split(":", 1)[1].strip().lower() == "yes"
                            break
            if source == "systemd-timesyncd":
                trc, tout, _ = _run_host_tool(["timedatectl", "timesync-status"], allow_host_nsenter)
                if trc == 0 and tout.strip():
                    for line in tout.splitlines():
                        if ":" not in line:
                            continue
                        k, v = [x.strip() for x in line.split(":", 1)]
                        if k.lower() == "offset" and offset_ms is None:
                            offset_ms = _parse_timesync_offset_ms(v)
                        elif k.lower() == "server" and not ref_server:
                            ref_server = v

        if not source:
            rc, out, _ = _run_host_tool(["ntpq", "-pn"], allow_host_nsenter)
            if rc == 0 and out.strip():
                peer_seen = False
                for line in out.splitlines():
                    s = line.rstrip()
                    if not s or s.startswith("remote") or s.startswith("="):
                        continue
                    parts = s.split()
                    if len(parts) >= 9 and parts[2].isdigit():
                        peer_seen = True
                        if s.startswith("*"):
                            source = "ntpd"
                            synced = True
                            stratum = int(parts[2])
                            ref_server = parts[0][1:]
                            try:
                                offset_ms = round(float(parts[-2]), 2)
                            except Exception:
                                pass
                            break
                if peer_seen and not source:
                    source = "ntpd"
                    synced = False

        if not source:
            rc, out, _ = _run_host_tool(["ntpstat"], allow_host_nsenter)
            if rc in (0, 1) and out.strip():
                source = "ntpd"
                synced = rc == 0
                m = re.search(r"within\s+(\d+(?:\.\d+)?)\s*ms", out, re.IGNORECASE)
                if m:
                    offset_ms = float(m.group(1))

        if not source and not in_container:
            rc, out, _ = _run_host_tool(["systemctl", "is-active", "chronyd", "chrony", "systemd-timesyncd", "ntpd", "ntp"], False)
            if rc != 127 and out.strip():
                lines = [x.strip().lower() for x in out.splitlines() if x.strip()]
                if lines and "active" not in lines:
                    source = "none"
                    synced = False

    if (offset_ms is not None and abs(offset_ms) >= NTP_OFFSET_CRIT_MS) or (ref_skew_ms is not None and abs(ref_skew_ms) >= CLOCK_REF_SKEW_CRIT_MS):
        status = "critical"
    elif (offset_ms is not None and abs(offset_ms) >= NTP_OFFSET_WARN_MS) or (ref_skew_ms is not None and abs(ref_skew_ms) >= CLOCK_REF_SKEW_WARN_MS) or synced is False:
        status = "warning"
    else:
        status = "pass"

    effective_offset_ms = None
    if ref_skew_ms is not None and abs(ref_skew_ms) >= CLOCK_REF_SKEW_WARN_MS:
        effective_offset_ms = round(max(abs(offset_ms or 0.0), abs(ref_skew_ms)), 2)
    elif offset_ms is not None:
        effective_offset_ms = round(abs(offset_ms), 2)
    elif ref_skew_ms is not None:
        effective_offset_ms = round(abs(ref_skew_ms), 2)

    return {
        "host_utc": host_utc,
        "source": source or ("ref_clock" if ref_skew_ms is not None else "unavailable"),
        "synced": synced,
        "offset_ms": offset_ms,
        "ref_skew_ms": ref_skew_ms,
        "effective_offset_ms": effective_offset_ms,
        "stratum": stratum,
        "server": ref_server,
        "status": status,
    }

def collect_sysctl():
    if platform.system() != "Linux":
        return []
    targets = [
        ("kernel.kptr_restrict", lambda v: v.isdigit() and int(v) >= 1, ">=1"),
        ("kernel.dmesg_restrict", lambda v: v.isdigit() and int(v) >= 1, ">=1"),
        ("kernel.randomize_va_space", lambda v: v == "2", "2"),
        ("fs.protected_hardlinks", lambda v: v == "1", "1"),
        ("fs.protected_symlinks", lambda v: v == "1", "1"),
        ("net.ipv4.tcp_syncookies", lambda v: v == "1", "1"),
    ]
    rows = []
    for key, ok_fn, expect in targets:
        p = "/proc/sys/" + key.replace(".", "/")
        val = read_text(p)
        if not val:
            continue
        rows.append({"param": key, "value": val, "expected": expect, "status": "pass" if ok_fn(val) else "warning"})
    return rows

def sha256_file(path):
    try:
        h = hashlib.sha256()
        with open(path, "rb") as f:
            h.update(f.read())
        return h.hexdigest()[:16]
    except Exception:
        return ""

hostname = socket.gethostname()
os_info = parse_os_release()
kernel_info = "%s %s" % (platform.system(), platform.release())
in_container, host_pid, view_scope = detect_view_scope()
in_k8s_pod, k8s_ns, k8s_own_node, k8s_peer_nodes = detect_k8s_pod_scope()
cores, cpu_pct, load1, net_info = collect_cpu_and_network(prefer_host_net=(in_container and host_pid))
net_rows, net_rx_bps, net_tx_bps, net_total_bps, net_err_delta, net_note = net_info
mem_total, mem_used, mem_pct, slab_bytes, mem_extra = collect_memory()
mounts, disk_total, disk_used, disk_pct, worst_mount, dedup_uncertain = collect_mounts_dedup()
uptime_sec = collect_uptime()
proc_total, zombies = collect_processes()
top_cpu_procs, top_mem_procs = collect_top_processes()
gpus, gpu_procs = collect_gpus(allow_host_nsenter=(in_container and host_pid))
clock_info = collect_clock_sync(allow_host_nsenter=(in_container and host_pid), in_container=in_container)
sysctl_rows = collect_sysctl()
rate_series = collect_rate_series(slab_bytes)

checks = []
coverage_gaps = []
def add_check(cid, name, cat, st, val, detail, signal_class=""):
    row = {"id": cid, "name": name, "category": cat, "status": st, "value": val, "detail": detail}
    if signal_class:
        row["signal_class"] = signal_class
    checks.append(row)

if uptime_sec is not None:
    up_st = "pass" if uptime_sec >= 300 else "warning"
    scope_note = "（%s，共享宿主内核 uptime）" % view_scope if in_container else ""
    add_check("host.uptime", "运行与重启 (M1)", "availability", up_st, "%ds" % int(uptime_sec), "运行时长 %d 秒%s" % (int(uptime_sec), scope_note), signal_class=("warning" if up_st == "warning" else ""))

missing_bits = []
if cpu_pct is None:
    missing_bits.append("CPU 使用率不可得")
if mem_pct is None:
    missing_bits.append("内存使用率不可得")
if load1 is None:
    missing_bits.append("1 分钟负载不可得")
cpu_st = "critical" if (cpu_pct or 0) >= CPU_CRIT else ("warning" if (cpu_pct or 0) >= CPU_WARN else "pass")
high_shared_prealloc = (
    mem_pct is not None
    and mem_pct >= MEM_WARN
    and mem_extra["shared_pct"] >= 50.0
    and (cpu_pct or 0) < CPU_WARN
)
if high_shared_prealloc:
    mem_st = "info"
else:
    mem_st = "critical" if (mem_pct or 0) >= MEM_CRIT else ("warning" if (mem_pct or 0) >= MEM_WARN else "pass")
res_st = "critical" if "critical" in (cpu_st, mem_st) else ("warning" if "warning" in (cpu_st, mem_st) else ("info" if high_shared_prealloc else "pass"))
res_sig = "incident" if res_st == "critical" else ("warning" if res_st == "warning" else ("candidate" if high_shared_prealloc else ""))
if missing_bits:
    coverage_gaps.append({"module": "cpu_memory", "reason": "、".join(missing_bits), "impact": "CPU、内存或负载指标未完整采集"})
    if res_st == "pass":
        res_st = "info"
        res_sig = "coverage_gap"
mem_ctx_detail = ""
if mem_extra["shared_bytes"] > 0 or mem_extra["swap_used_bytes"] > 0:
    mem_ctx_detail = "（共享内存 Shmem %s GiB/%.1f%% · 可用 %s GiB · Swap 已用 %s GiB）" % (
        round(mem_extra["shared_bytes"] / (1024 ** 3), 2),
        mem_extra["shared_pct"],
        round(mem_extra["avail_bytes"] / (1024 ** 3), 2),
        round(mem_extra["swap_used_bytes"] / (1024 ** 3), 2),
    )
add_check(
    "host.cpu_memory",
    "CPU 与内存水位 (M2)",
    "resource",
    res_st,
    "CPU %s%% / 内存 %s%%" % (cpu_pct if cpu_pct is not None else "-", mem_pct if mem_pct is not None else "-"),
    "%d 核 · Load1m %s · 内存 %s/%s GiB%s%s" % (
        cores,
        load1 if load1 is not None else "-",
        round(mem_used / (1024 ** 3), 2),
        round(mem_total / (1024 ** 3), 2),
        mem_ctx_detail,
        ("；" + "、".join(missing_bits)) if missing_bits else "",
    ),
    signal_class=res_sig,
)

unique_vols = sum(1 for m in mounts if not m["shared_volume"])
if mounts:
    disk_st = "critical" if disk_pct >= DISK_CRIT else ("warning" if disk_pct >= DISK_WARN else "pass")
    dedup_note = ""
    if dedup_uncertain:
        dedup_note = "；近似去重 %d 对：%s（容器内无法证明为同一底层设备，已按较大者计一次，不虚增容量）" % (len(dedup_uncertain), "，".join(dedup_uncertain))
        if disk_st == "pass":
            disk_st = "warning"
    add_check(
        "host.disk",
        "磁盘容量（按卷去重）",
        "resource",
        disk_st,
        "%s %s%%" % (worst_mount, disk_pct),
        "共 %d 个挂载点（去重后 %d 块独立卷），去重总容量 %s GiB，已用 %s GiB%s" % (len(mounts), unique_vols, round(disk_total / (1024 ** 3), 2), round(disk_used / (1024 ** 3), 2), dedup_note),
        signal_class=("incident" if disk_st == "critical" else ("warning" if disk_st == "warning" else "")),
    )
    if dedup_uncertain:
        add_check("host.disk_dedup", "磁盘去重不确定性", "resource", "warning", "%d 对" % len(dedup_uncertain), "以下挂载点容量/用量近似但无法证明为同一底层设备，已按较大者计一次：" + "，".join(dedup_uncertain), signal_class="warning")
else:
    disk_st = "warning"
    coverage_gaps.append({"module": "disk", "reason": "df 不可用或未采集到可去重的挂载点", "impact": "磁盘容量水位未知"})
    add_check("host.disk", "磁盘容量（按卷去重）", "resource", "warning", "未采集", "df 不可用或未采集到可去重的挂载点，磁盘容量未知（不按 0 静默通过）", signal_class="warning")

disk_io_rows, disk_io_missing = collect_disk_io()
io_reads = io_writes = io_read_bytes = io_write_bytes = None
io_lat = None
if disk_io_missing:
    disk_io_st = "warning"
    coverage_gaps.append({"module": "disk_io", "reason": disk_io_missing[:120], "impact": "物理块设备 I/O 延迟未采集"})
    add_check("host.disk_io", "磁盘 I/O 与延迟 (M6)", "resource", "warning", "未采集", disk_io_missing, signal_class="warning")
else:
    io_reads = sum(r["reads"] for r in disk_io_rows)
    io_writes = sum(r["writes"] for r in disk_io_rows)
    io_read_bytes = sum(r["read_bytes"] for r in disk_io_rows)
    io_write_bytes = sum(r["write_bytes"] for r in disk_io_rows)
    io_lats = [r["latency_ms"] for r in disk_io_rows if r["latency_ms"] is not None]
    io_lat = round(max(io_lats), 2) if io_lats else None
    disk_io_st = "critical" if (io_lat or 0) >= DISK_IO_CRIT_MS else ("warning" if (io_lat or 0) >= DISK_IO_WARN_MS else "pass")
    top_io = [
        "%s 读 %d 次/%s、写 %d 次/%s、平均延迟 %s ms" % (
            r["device"], r["reads"], fmt_bytes(r["read_bytes"]), r["writes"], fmt_bytes(r["write_bytes"]),
            r["latency_ms"] if r["latency_ms"] is not None else "-",
        )
        for r in disk_io_rows[:3]
    ]
    add_check(
        "host.disk_io",
        "磁盘 I/O 与延迟 (M6)",
        "resource",
        disk_io_st,
        "%d 个块设备 / 最高延迟 %s ms" % (len(disk_io_rows), io_lat if io_lat is not None else "-"),
        "物理块设备 %d 个（已排除虚拟设备与分区计数器）：%s" % (len(disk_io_rows), "；".join(top_io)),
        signal_class=("incident" if disk_io_st == "critical" else ("warning" if disk_io_st == "warning" else "")),
    )

if net_total_bps is not None:
    net_st = "warning" if net_err_delta > 0 else "pass"
    top_if = [
        "%s(收 %s/s, 发 %s/s%s)" % (
            r["interface"], fmt_bytes(r["rx_bytes_per_sec"]), fmt_bytes(r["tx_bytes_per_sec"]),
            ", 错/丢包+%d" % r["errors_delta"] if r["errors_delta"] > 0 else "",
        )
        for r in net_rows[:3]
    ]
    add_check(
        "host.network",
        "物理网卡吞吐 (M7)",
        "resource",
        net_st,
        "%s/s" % fmt_bytes(net_total_bps),
        "活跃网卡 %d 张（收 %s/s，发 %s/s）：%s" % (len(net_rows), fmt_bytes(net_rx_bps), fmt_bytes(net_tx_bps), "；".join(top_if)),
        signal_class=("warning" if net_st == "warning" else ""),
    )
elif net_note and platform.system() == "Linux":
    net_fallback_st = "pass" if "loopback" in net_note else "warning"
    if net_fallback_st != "pass":
        coverage_gaps.append({"module": "network", "reason": net_note, "impact": "物理网卡吞吐与错包未采集"})
    add_check("host.network", "物理网卡吞吐 (M7)", "resource", net_fallback_st, "无物理网卡" if "loopback" in net_note else "未采集", net_note, signal_class=("warning" if net_fallback_st == "warning" else ""))

gpu_avg_util = None
gpu_mem_pct = None
gpu_temp_max = None
gpu_st = "pass"
gpu_util_st = "pass"
if gpus:
    utils = [g["util_pct"] for g in gpus if g["util_pct"] is not None]
    temps = [g["temp_c"] for g in gpus if g["temp_c"] is not None]
    mem_used_sum = sum(g["mem_used_mib"] for g in gpus if g["mem_used_mib"] is not None and g["mem_total_mib"])
    mem_total_sum = sum(g["mem_total_mib"] for g in gpus if g["mem_used_mib"] is not None and g["mem_total_mib"])
    gpu_avg_util = round(sum(utils) / len(utils), 2) if utils else None
    gpu_mem_pct = round((mem_used_sum / float(mem_total_sum)) * 100.0, 2) if mem_total_sum > 0 else None
    gpu_temp_max = round(max(temps), 1) if temps else None
    gpu_miner_procs = [
        p for p in gpu_procs
        if GPU_MINER_PROC_RE.search(p.get("comm") or "")
        or GPU_MINER_PROC_RE.search(p.get("raw_path") or "")
        or _is_untrusted_gpu_path(p.get("raw_path") or "")
        or _is_untrusted_gpu_path(p.get("exe_path") or "")
    ]
    gpu_high_low = [
        g for g in gpus
        if (g["util_pct"] is not None and g["util_pct"] >= GPU_MINER_UTIL_MIN)
        and (
            (g["mem_pct"] is not None and g["mem_pct"] <= GPU_MINER_MEM_MAX_PCT)
            or (g["mem_used_mib"] is not None and g["mem_used_mib"] <= GPU_MINER_MEM_MAX_MIB)
        )
    ]
    if gpu_miner_procs:
        gpu_util_st = "critical"
    elif gpu_high_low:
        gpu_util_st = "warning"
    gpu_ecc_total = sum(int(g.get("ecc_uncorrected") or 0) for g in gpus)
    if (gpu_temp_max is not None and gpu_temp_max >= GPU_TEMP_CRIT) or (gpu_mem_pct is not None and gpu_mem_pct >= GPU_MEM_CRIT) or gpu_util_st == "critical" or gpu_ecc_total > 0:
        gpu_st = "critical"
    elif (gpu_temp_max is not None and gpu_temp_max >= GPU_TEMP_WARN) or (gpu_mem_pct is not None and gpu_mem_pct >= GPU_MEM_WARN) or gpu_util_st == "warning":
        gpu_st = "warning"
    gpu_briefs = [
        "GPU%d(%s): 算力 %s%%, 显存 %s/%s MiB, 温度 %s°C%s" % (
            g["index"], g["name"],
            g["util_pct"] if g["util_pct"] is not None else "-",
            g["mem_used_mib"] if g["mem_used_mib"] is not None else "-",
            g["mem_total_mib"] if g["mem_total_mib"] is not None else "-",
            g["temp_c"] if g["temp_c"] is not None else "-",
            (", ECC错误 %d" % g["ecc_uncorrected"]) if g.get("ecc_uncorrected") else "",
        )
        for g in gpus
    ]
    anomaly_note = ""
    if gpu_miner_procs:
        anomaly_note = "；疑似挖矿进程：" + ", ".join("%s(pid=%s)" % (p["comm"], p["pid"]) for p in gpu_miner_procs)
    elif gpu_high_low:
        anomaly_note = "；告警：检测到高算力低显存特征（算力≥85% 且显存≤5%/≤512 MiB，疑似 GPU 挖矿，请核查占卡进程）"
    if gpu_ecc_total > 0:
        anomaly_note += "；检测到 %d 次不可纠正 ECC 显存错误" % gpu_ecc_total
    add_check(
        "host.gpu",
        "GPU 算力与显存 (M8)",
        "resource",
        gpu_st,
        "%d 卡 · 均算力 %s%% · 显存 %s%%" % (len(gpus), gpu_avg_util if gpu_avg_util is not None else "-", gpu_mem_pct if gpu_mem_pct is not None else "-"),
        "最高温度 %s°C；%s%s" % (gpu_temp_max if gpu_temp_max is not None else "-", "；".join(gpu_briefs), anomaly_note),
        signal_class=("incident" if gpu_st == "critical" else ("warning" if gpu_st == "warning" else "")),
    )

container_runtime, containers, container_series, container_stats_err = collect_local_containers()
container_max_mem = None
if container_runtime:
    if container_stats_err:
        coverage_gaps.append({"module": "containers", "reason": "%s stats 采集失败：%s" % (container_runtime, container_stats_err[:120]), "impact": "单机运行容器内存与 CPU 水位未采集"})
        add_check(
            "host.containers",
            "单机容器运行时 (%s)" % container_runtime,
            "resource",
            "warning",
            "failed",
            "检测到容器运行时 %s，但容器 stats 采集失败（不按 0 伪造容器数）：%s" % (container_runtime, container_stats_err[:200]),
            signal_class="warning",
        )
    else:
        parsed_c = [c for c in containers if c.get("mem_percent") is not None]
        container_max_mem = max((c["mem_percent"] for c in parsed_c), default=None)
        crit_c = [c for c in parsed_c if c["mem_percent"] >= 92.0]
        warn_c = [c for c in parsed_c if c["mem_percent"] >= 80.0]
        c_st = "critical" if crit_c else ("warning" if warn_c else "pass")
        add_check(
            "host.containers",
            "单机容器运行时 (%s)" % container_runtime,
            "resource",
            c_st,
            "%d 个运行容器%s" % (len(containers), (" · 最高内存 %.1f%%" % container_max_mem) if container_max_mem is not None else ""),
            "检测到本机容器运行时 %s（共 %d 个运行中容器，告警 %d 个，严重 %d 个）" % (container_runtime, len(containers), len(warn_c), len(crit_c)),
            signal_class=("incident" if c_st == "critical" else ("warning" if c_st == "warning" else "")),
        )

if proc_total is None:
    proc_st = "warning"
    coverage_gaps.append({"module": "processes", "reason": "ps 不可用或输出为空", "impact": "进程总数与僵尸进程数未采集"})
    add_check("host.processes", "进程健康 (M3)", "security", "warning", "unknown", "ps 不可用或输出为空，进程数与僵尸数未能采集（不按 0 静默通过）", signal_class="warning")
elif zombies is None:
    proc_st = "warning"
    coverage_gaps.append({"module": "processes", "reason": "ps 不支持 stat 字段", "impact": "僵尸进程数未采集"})
    add_check("host.processes", "进程健康 (M3)", "security", "warning", "%d 进程 / 僵尸未知" % proc_total, "%d 个进程（%s）；ps 不支持 stat 字段，僵尸进程数未知" % (proc_total, view_scope), signal_class="warning")
else:
    proc_st = "warning" if zombies > ZOMBIE_WARN else "pass"
    add_check("host.processes", "进程健康 (M3)", "security", proc_st, "%d 进程 / %d 僵尸" % (proc_total, zombies), "总进程 %d，僵尸进程 %d（%s）" % (proc_total, zombies, view_scope), signal_class=("warning" if proc_st == "warning" else ""))

if sysctl_rows:
    failed_sys = [r for r in sysctl_rows if r["status"] != "pass"]
    sys_st = "info" if failed_sys else "pass"
    detail = "全部内核安全参数符合基线" if not failed_sys else "偏离项：" + ", ".join("%s=%s(期望%s)" % (r["param"], r["value"], r["expected"]) for r in failed_sys)
    add_check("host.sysctl", "内核参数合规 (M4)", "compliance", sys_st, "%d/%d 合规" % (len(sysctl_rows) - len(failed_sys), len(sysctl_rows)), detail, signal_class=("baseline" if failed_sys else ""))

acct_hashes = {p: sha256_file(p) for p in ("/etc/passwd", "/etc/group") if os.path.exists(p)}
if acct_hashes:
    add_check("host.auth_baseline", "账户文件基线 (M5)", "security", "pass", "%d 个指纹" % len(acct_hashes), ", ".join("%s:%s" % (k, v) for k, v in acct_hashes.items()))

clk_parts = []
if clock_info["synced"] is True:
    clk_parts.append("NTP 已同步（%s）" % clock_info["source"])
elif clock_info["synced"] is False:
    clk_parts.append("NTP 未同步（%s）" % clock_info["source"])
else:
    clk_parts.append("本地 NTP 状态未暴露（%s）" % clock_info["source"])
if clock_info["offset_ms"] is not None:
    clk_parts.append("NTP 偏移 %+0.2fms" % clock_info["offset_ms"])
if clock_info["ref_skew_ms"] is not None:
    clk_parts.append("相对传入参考 UTC 偏差 %+0.2fs" % (clock_info["ref_skew_ms"] / 1000.0))
if clock_info["server"]:
    clk_parts.append("参考源 %s" % clock_info["server"])
clk_val = (
    "%+0.2fs" % (clock_info["ref_skew_ms"] / 1000.0)
    if (clock_info["ref_skew_ms"] is not None and abs(clock_info["ref_skew_ms"]) >= CLOCK_REF_SKEW_WARN_MS)
    else ("%0.2fms" % clock_info["effective_offset_ms"] if clock_info["effective_offset_ms"] is not None else ("未同步" if clock_info["synced"] is False else "正常"))
)
clk_is_gap = (clock_info["source"] == "unavailable" and clock_info["status"] == "pass")
clk_st = "info" if clk_is_gap else clock_info["status"]
clk_sig = "incident" if clk_st == "critical" else ("warning" if clk_st == "warning" else ("coverage_gap" if clk_is_gap else ""))
if clk_is_gap:
    coverage_gaps.append({"module": "clock_sync", "reason": "未检测到 chronyc/timedatectl/ntpq", "impact": "NTP 偏移量未采集"})
add_check("host.clock_sync", "时钟与 NTP 同步 (M9)", "availability", clk_st, clk_val, "；".join(clk_parts), signal_class=clk_sig)

if in_k8s_pod:
    own_label = k8s_own_node or hostname
    if len(k8s_peer_nodes) > 1:
        uncovered = [n for n in k8s_peer_nodes if n != k8s_own_node]
        coverage_gaps.append({
            "module": "k8s_single_node_scope",
            "reason": "单 Pod Agent 仅覆盖 1/%d 节点（%s），未覆盖：%s" % (len(k8s_peer_nodes), own_label, ", ".join(uncovered)),
            "impact": "其余宿主节点资源请结合 inspect-k8s-cluster 或 SSH 巡检查看",
        })
        add_check(
            "host.k8s_single_node_scope",
            "K8s 单 Pod 宿主机范围",
            "availability",
            "info",
            "仅覆盖 1/%d 节点 (%s)" % (len(k8s_peer_nodes), own_label),
            "当前 Agent 运行于 K8s 单 Pod（命名空间 %s），本机 CPU/内存/磁盘仅反映所在节点 %s；同命名空间工作负载实际分布于 %d 台独立节点（未覆盖：%s），请结合 inspect-k8s-cluster（nodes/proxy 只读）或 SSH 主机巡检监测全部节点"
            % (k8s_ns or "-", own_label, len(k8s_peer_nodes), ", ".join(uncovered)),
            signal_class="coverage_gap",
        )
    else:
        add_check(
            "host.k8s_single_node_scope",
            "K8s 单 Pod 宿主机范围",
            "availability",
            "pass",
            "单 Pod 宿主视角 (%s)" % own_label,
            "当前 Agent 运行于 K8s Pod（命名空间 %s），本机 CPU/内存/磁盘仅反映所在单台宿主机；跨节点磁盘与压力请以 inspect-k8s-cluster 为准"
            % (k8s_ns or "-"),
        )

overall = "pass"
for c in checks:
    if c.get("signal_class") in ("baseline", "coverage_gap") or c["status"] == "info":
        continue
    if c["status"] == "critical":
        overall = "critical"
        break
    if c["status"] == "warning":
        overall = "warning"

warn_cnt = sum(1 for c in checks if c["status"] == "warning")
crit_cnt = sum(1 for c in checks if c["status"] == "critical")
pass_cnt = sum(1 for c in checks if c["status"] == "pass")
summary = "主机 %s（%s）：通过 %d 项" % (hostname, os_info, pass_cnt) + (", 告警 %d 项" % warn_cnt if warn_cnt else "") + (", 严重 %d 项" % crit_cnt if crit_cnt else "")

metrics = []
metrics.append({"key": "cpu_total_cores", "label": "CPU 逻辑核数", "value": cores, "unit": "", "status": "pass"})
if cpu_pct is not None:
    metrics.append({"key": "cpu_percent", "label": "CPU 使用率", "value": cpu_pct, "unit": "%", "status": cpu_st})
if mem_pct is not None:
    metrics.append({"key": "memory_percent", "label": "内存使用率", "value": mem_pct, "unit": "%", "status": mem_st})
if mounts:
    metrics.append({"key": "disk_percent", "label": "磁盘最高占比", "value": disk_pct, "unit": "%", "status": disk_st})
if load1 is not None:
    metrics.append({"key": "load_1m", "label": "1 分钟负载", "value": load1, "unit": "", "status": "pass"})
if uptime_sec is not None:
    metrics.append({"key": "uptime_seconds", "label": "运行时长", "value": uptime_sec, "unit": "s", "status": "pass"})
if clock_info["effective_offset_ms"] is not None:
    metrics.append({"key": "clock_offset_ms", "label": "时钟偏差绝对值", "value": clock_info["effective_offset_ms"], "unit": "ms", "status": clock_info["status"]})
if mem_total > 0:
    metrics.append({"key": "memory_total_bytes", "label": "内存总量", "value": mem_total, "unit": "B", "status": "pass"})
    metrics.append({"key": "memory_used_bytes", "label": "内存已用", "value": mem_used, "unit": "B", "status": mem_st})
    metrics.append({"key": "memory_shared_bytes", "label": "共享内存 (Shmem)", "value": mem_extra["shared_bytes"], "unit": "B", "status": "pass"})
    metrics.append({"key": "memory_available_bytes", "label": "可用内存", "value": mem_extra["avail_bytes"], "unit": "B", "status": "pass"})
    if mem_extra["swap_total_bytes"] > 0:
        metrics.append({"key": "swap_used_bytes", "label": "Swap 已用", "value": mem_extra["swap_used_bytes"], "unit": "B", "status": "pass"})
if disk_total > 0:
    metrics.append({"key": "disk_total_bytes", "label": "磁盘去重总量", "value": disk_total, "unit": "B", "status": "pass"})
    metrics.append({"key": "disk_used_bytes", "label": "磁盘去重已用", "value": disk_used, "unit": "B", "status": disk_st})
if proc_total is not None:
    metrics.append({"key": "process_count", "label": "进程总数", "value": proc_total, "unit": "", "status": proc_st})
if disk_io_rows:
    metrics.append({"key": "disk_io_reads", "label": "磁盘读次数", "value": io_reads, "unit": "", "status": "pass"})
    metrics.append({"key": "disk_io_writes", "label": "磁盘写次数", "value": io_writes, "unit": "", "status": "pass"})
    metrics.append({"key": "disk_io_read_bytes", "label": "磁盘读字节", "value": io_read_bytes, "unit": "B", "status": "pass"})
    metrics.append({"key": "disk_io_write_bytes", "label": "磁盘写字节", "value": io_write_bytes, "unit": "B", "status": "pass"})
    if io_lat is not None:
        metrics.append({"key": "disk_io_latency_ms", "label": "磁盘最高平均延迟", "value": io_lat, "unit": "ms", "status": disk_io_st})
if net_total_bps is not None:
    metrics.append({"key": "net_bytes_per_sec", "label": "网卡总吞吐", "value": net_total_bps, "unit": "B/s", "status": "warning" if net_err_delta > 0 else "pass"})
    metrics.append({"key": "net_rx_bytes_per_sec", "label": "网卡入流量", "value": net_rx_bps, "unit": "B/s", "status": "pass"})
    metrics.append({"key": "net_tx_bytes_per_sec", "label": "网卡出流量", "value": net_tx_bps, "unit": "B/s", "status": "pass"})
if gpus:
    metrics.append({"key": "gpu_count", "label": "GPU 数量", "value": len(gpus), "unit": "", "status": "pass"})
    if gpu_avg_util is not None:
        metrics.append({"key": "gpu_percent", "label": "GPU 平均利用率", "value": gpu_avg_util, "unit": "%", "status": gpu_util_st})
    if gpu_mem_pct is not None:
        gpu_mem_st = "critical" if gpu_mem_pct >= GPU_MEM_CRIT else ("warning" if gpu_mem_pct >= GPU_MEM_WARN else "pass")
        metrics.append({"key": "gpu_memory_percent", "label": "GPU 显存使用率", "value": gpu_mem_pct, "unit": "%", "status": gpu_mem_st})
    if gpu_temp_max is not None:
        gpu_temp_st = "critical" if gpu_temp_max >= GPU_TEMP_CRIT else ("warning" if gpu_temp_max >= GPU_TEMP_WARN else "pass")
        metrics.append({"key": "gpu_temp_max_c", "label": "GPU 最高温度", "value": gpu_temp_max, "unit": "°C", "status": gpu_temp_st})
if container_runtime and not container_stats_err:
    metrics.append({"key": "containers_running", "label": "单机运行容器数", "value": len(containers), "unit": "个", "status": "pass"})
    if container_max_mem is not None:
        metrics.append({"key": "container_max_mem_percent", "label": "容器最高内存占比", "value": container_max_mem, "unit": "%", "status": "critical" if container_max_mem >= 92.0 else ("warning" if container_max_mem >= 80.0 else "pass")})

chart_series = []
if cpu_pct is not None:
    chart_series.append({"label": "CPU", "value": cpu_pct, "status": cpu_st})
if mem_pct is not None:
    chart_series.append({"label": "内存", "value": mem_pct, "status": mem_st})
if mounts:
    chart_series.append({"label": "磁盘 (%s)" % worst_mount, "value": disk_pct, "status": disk_st})
if gpus:
    if gpu_avg_util is not None:
        chart_series.append({"label": "GPU 算力 (%d卡)" % len(gpus), "value": gpu_avg_util, "status": gpu_util_st})
    if gpu_mem_pct is not None:
        gpu_mem_st = "critical" if gpu_mem_pct >= GPU_MEM_CRIT else ("warning" if gpu_mem_pct >= GPU_MEM_WARN else "pass")
        chart_series.append({"label": "GPU 显存", "value": gpu_mem_pct, "status": gpu_mem_st})

series = []
if cpu_pct is not None and cores > 0:
    series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "cpu", "device_id": "", "value": round(cores * cpu_pct) / 100.0})
if mem_total > 0 and mem_used >= 0:
    series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "memory", "device_id": "", "value": mem_used})
wrote_nic = False
for nic in net_rows:
    iface = (nic.get("interface") or "").strip()
    if nic.get("virtual") or not re.match(r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$", iface):
        continue
    rx = nic.get("rx_bytes_per_sec")
    tx = nic.get("tx_bytes_per_sec")
    if rx is not None or tx is not None:
        bps = (rx if (rx is not None and rx >= 0) else 0.0) + (tx if (tx is not None and tx >= 0) else 0.0)
        series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "network", "device_id": iface, "value": round(bps, 1)})
        wrote_nic = True
if not wrote_nic and net_total_bps is not None and net_total_bps >= 0:
    series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "network", "device_id": "", "value": net_total_bps})
seen_series_mounts = set()
for m in mounts:
    if m.get("shared_volume") or not m.get("total_gib") or m["total_gib"] <= 0:
        continue
    clean_mnt = os.path.normpath((m.get("mount") or "").strip())
    if not clean_mnt.startswith("/") or clean_mnt in seen_series_mounts or any(ord(ch) < 32 or ord(ch) == 127 for ch in clean_mnt):
        continue
    seen_series_mounts.add(clean_mnt)
    tb = round(m["total_gib"] * (1024 ** 3))
    series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "storage_total", "device_id": clean_mnt, "value": tb})
    if m.get("used_gib") is not None and m["used_gib"] >= 0:
        ub = round(m["used_gib"] * (1024 ** 3))
        ab = max(0, tb - ub)
        series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "storage", "device_id": clean_mnt, "value": ub})
        series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "storage_available", "device_id": clean_mnt, "value": ab})
for g in gpus:
    guuid = (g.get("uuid") or "").strip()
    if g.get("util_pct") is not None and re.match(r"^GPU-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", guuid):
        series.append({"asset_type": "machine", "asset_id": "", "origin": "agent_host", "metric": "gpu", "device_id": guuid, "value": g["util_pct"]})
# 主机 series 优先保留，磁盘 IO 速率、容器与内核 series 一并输出。
series = series + rate_series + container_series

is_managed_ssh = bool((os.environ.get("DOOPS_MACHINE_ID") or "").strip())
payload = {
    "transport": "managed_ssh" if is_managed_ssh else "local_agent",
    "ssh": {"channel_status": "connected" if is_managed_ssh else "not_applicable"},
    "target": _target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "host": {
        "hostname": hostname,
        "os": os_info,
        "kernel": kernel_info,
        "cpu_cores": cores,
        "in_container": in_container,
        "host_pid": host_pid,
        "view_scope": view_scope,
        "disk_unique_volumes": unique_vols,
        "gpu_count": len(gpus),
        "memory_total_bytes": mem_total,
        "memory_used_bytes": mem_used,
        "memory_shared_bytes": mem_extra["shared_bytes"],
        "memory_available_bytes": mem_extra["avail_bytes"],
        "swap_total_bytes": mem_extra["swap_total_bytes"],
        "swap_used_bytes": mem_extra["swap_used_bytes"],
        "memory_shared_percent": mem_extra["shared_pct"],
        **(
            {
                "k8s_pod_scope": True,
                "k8s_namespace": k8s_ns,
                "k8s_node_name": k8s_own_node,
                "k8s_namespace_nodes": k8s_peer_nodes,
            }
            if in_k8s_pod
            else {}
        ),
    },
    "metrics": metrics,
    "series": series,
    "charts": [
        {
            "title": "主机核心资源水位",
            "type": "bar",
            "unit": "%",
            "max": 100,
            "series": chart_series,
        }
    ],
    "checks": checks,
    "coverage_gaps": coverage_gaps,
    "clock_sync": clock_info,
    "mounts": mounts,
    "sysctl": sysctl_rows,
    "disk_io": disk_io_rows,
    "network_interfaces": net_rows,
    "gpus": gpus,
    "gpu_processes": gpu_procs,
    "container_runtime": container_runtime,
    "containers": containers,
    "top_cpu_processes": top_cpu_procs,
    "top_mem_processes": top_mem_procs,
}
payload = finish(payload)

md_lines = [
    "## 主机资源与安全基线巡检（%s）" % hostname,
    "",
    "- **综合结论**：`%s` — %s" % (overall, summary),
    "- **系统信息**：%s / %s（%d 核 · %s）" % (os_info, kernel_info, cores, view_scope),
    "- **资源水位**：CPU `%s%%`（Load1m `%s`）· 内存 `%s%%`（%s/%s GiB）· 磁盘最高 `%s %s%%`（去重总容量 `%s GiB`）" % (
        cpu_pct if cpu_pct is not None else "-",
        load1 if load1 is not None else "-",
        mem_pct if mem_pct is not None else "-",
        round(mem_used / (1024 ** 3), 2),
        round(mem_total / (1024 ** 3), 2),
        worst_mount,
        disk_pct,
        round(disk_total / (1024 ** 3), 2),
    ),
    "- **磁盘 I/O**：%s" % (
        "未采集（%s）" % disk_io_missing if disk_io_missing else
        "%d 个物理块设备 · 读 %d 次/%s · 写 %d 次/%s · 最高平均延迟 %s ms" % (len(disk_io_rows), io_reads, fmt_bytes(io_read_bytes), io_writes, fmt_bytes(io_write_bytes), io_lat if io_lat is not None else "-")
    ),
]
if net_total_bps is not None:
    md_lines.append("- **网络吞吐**：总 `%s/s`（收 `%s/s` · 发 `%s/s` · %d 张活跃网卡）" % (fmt_bytes(net_total_bps), fmt_bytes(net_rx_bps), fmt_bytes(net_tx_bps), len(net_rows)))
if gpus:
    md_lines.append("- **NVIDIA GPU**：`%d` 卡 · 均算力 `%s%%` · 显存 `%s%%` · 最高温度 `%s°C`" % (
        len(gpus),
        gpu_avg_util if gpu_avg_util is not None else "-",
        gpu_mem_pct if gpu_mem_pct is not None else "-",
        gpu_temp_max if gpu_temp_max is not None else "-",
    ))
md_lines.append("- **时钟与 NTP**：`%s`（%s）" % (clk_val, "；".join(clk_parts)))
if in_k8s_pod:
    if len(k8s_peer_nodes) > 1:
        md_lines.append("- **K8s 宿主范围**：`info` (`coverage_gap`) — 当前为 K8s 单 Pod 视角（仅覆盖所在节点 `%s`，命名空间 `%s` 共分布于 %d 台节点，其余节点未由本机 df 覆盖）" % (k8s_own_node or hostname, k8s_ns or "-", len(k8s_peer_nodes)))
    else:
        md_lines.append("- **K8s 宿主范围**：K8s 单 Pod 宿主视角（所在节点 `%s`，命名空间 `%s`）" % (k8s_own_node or hostname, k8s_ns or "-"))
emit(md_lines, payload)
PY
