#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

# 无 python3 时的 POSIX sh 降级路径：在宿主机可读范围内采集真实 CPU/内存/磁盘/负载/主要进程（绝不伪造 0 值），
# 严格按阈值判定状态，用 runtime.python3 标明依赖缺口，避免把满盘或高负载掩盖为 pass。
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
