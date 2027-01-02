#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }
escj() { printf '%s' "${1:-}" | tr '\r\n\t' '   ' | sed 's/\\/\\\\/g; s/"/\\"/g'; }

# POSIX sh fallback when python3 is unavailable (older CentOS 7 / minimal Linux images).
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
RULES_DIR=""
case "${0:-}" in
  */*)
    _self_parent=${0%/*}
    _self_dir="$(CDPATH='' cd -- "${_self_parent:-/}" 2>/dev/null && pwd || true)"
    if [ -n "$_self_dir" ] && [ -d "$_self_dir/rules" ]; then
      RULES_DIR="$_self_dir/rules"
    fi
    ;;
esac

match_miner_builtin() {
  _cnt=0
  while IFS= read -r _line; do
    [ -z "$_line" ] && continue
    _low=" $(printf '%s' "$_line" | tr 'A-Z' 'a-z') "
    case "$_low" in
      *inspect.sh*|*fallback.sh*) continue ;;
    esac
    case "$_low" in
      *[/\ _.-]xmrig*|*[/\ _.-]xmr-stak*|*[/\ _.-]minerd*|*[/\ _.-]cpuminer*|*[/\ _.-]ethminer*|*[/\ _.-]peakminer*|*[/\ _.-]kinsing*|*[/\ _.-]kdevtmpfsi*|*[/\ _.-]kworkerds*|*[/\ _.-]watchbog*|*[/\ _.-]c3pool*|*[/\ _.-]moneroocean*|*[/\ _.-]stratum+*|*[/\ _.-]stratum2+*)
        printf '%s\n' "$_line"
        _cnt=$((_cnt + 1))
        [ "$_cnt" -ge 3 ] && break
        ;;
    esac
  done
}

match_shell_builtin() {
  _cnt=0
  while IFS= read -r _line; do
    [ -z "$_line" ] && continue
    _low="$(printf '%s' "$_line" | tr 'A-Z' 'a-z')"
    case "$_low" in
      *inspect.sh*|*fallback.sh*) continue ;;
    esac
    case "$_low" in
      */dev/tcp/*|*'bash -i'*|*'sh -i'*|*'nc -e'*|*'ncat -e'*|*'socat '*'exec:'*|*'mkfifo /tmp/'*)
        printf '%s\n' "$_line"
        _cnt=$((_cnt + 1))
        [ "$_cnt" -ge 3 ] && break
        ;;
    esac
  done
}

if [ "$PS_OK" -eq 1 ]; then
  if [ -n "$RULES_DIR" ] && [ -f "$RULES_DIR/miner_patterns.txt" ]; then
    M_LINE="$(printf '%s\n' "$PS_OUT" | grep -Eiv 'inspect\.sh|fallback\.sh' | grep -Eif "$RULES_DIR/miner_patterns.txt" | head -n 3 || true)"
  else
    M_LINE="$(printf '%s\n' "$PS_OUT" | match_miner_builtin || true)"
  fi
  if [ -n "$M_LINE" ]; then
    MINING_HITS="$(printf '%s\n' "$M_LINE" | wc -l | tr -d ' ')"
    MINING_DETAIL="$(printf '%s\n' "$M_LINE" | awk '{print $2 "(pid=" $1 ")"}' | join_lines ';')"
    append_finding "$(printf '{"category":"mining","root_cause":"mining","severity":"critical","signal_class":"incident","confidence":"confirmed","comm":"miner","reason":"检测到疑似挖矿进程：%s"}' "$(escj "$MINING_DETAIL")")"
  fi
  if [ -n "$RULES_DIR" ] && [ -f "$RULES_DIR/shell_patterns.txt" ]; then
    R_LINE="$(printf '%s\n' "$PS_OUT" | grep -Eiv 'inspect\.sh|fallback\.sh' | grep -Eif "$RULES_DIR/shell_patterns.txt" | head -n 3 || true)"
  else
    R_LINE="$(printf '%s\n' "$PS_OUT" | match_shell_builtin || true)"
  fi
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
