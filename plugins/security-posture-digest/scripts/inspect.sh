#!/usr/bin/env sh
set -eu

if command -v python3 >/dev/null 2>&1; then
  exec python3 - <<'PY'
import datetime
import json
import os
import re

CST = datetime.timezone(datetime.timedelta(hours=8))

def get_input_env(name, default=""):
    prefixed = os.environ.get(f"DOOPS_INPUT_{name}", "").strip()
    if prefixed != "":
        return prefixed
    bare = os.environ.get(name, "").strip()
    if bare != "":
        return bare
    return default

def env_int(name, default, lo=1, hi=1000):
    raw = get_input_env(name, "")
    if not raw:
        return default
    try:
        return max(lo, min(hi, int(float(raw))))
    except Exception:
        return default

def env_bool(name, default=False):
    raw = get_input_env(name, "").lower()
    if not raw:
        return default
    if raw in ("1", "true", "yes", "on"):
        return True
    if raw in ("0", "false", "no", "off"):
        return False
    return default

SECRET_RE = re.compile(
    r"(?i)("
    r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----"
    r"|(?:proxy-)?authorization\s*[:=]\s*(?:bearer|basic|token|digest)\s+[^\s\"'`]+"
    r"|\bbearer\s+[A-Za-z0-9._~+/-]{12,}"
    r"|\b(?:[A-Za-z0-9_]*_)?(?:access_token|token|password|passwd|secret|api_key|apikey|sign)\b\s*[=:]\s*(?:'[^']*'|\"[^\"]*\"|[^\s'\"&,;]{6,})"
    r"|[a-z][a-z0-9+.-]{1,15}://[^/\s:@'\"]+:[^/\s@'\"]+@"
    r"|\bSEC[0-9a-fA-F]{16,}\b"
    r"|(?<![A-Za-z0-9])(?:sk-[A-Za-z0-9_-]{12,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|doops_[A-Za-z0-9._-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})"
    r")"
)

def redact(text):
    if not text:
        return ""
    out = re.sub(r"\x1b\[[0-9;?]*[A-Za-z~]", "", str(text))
    return SECRET_RE.sub("[REDACTED]", out)

def redact_obj(val):
    if isinstance(val, str):
        return redact(val)
    if isinstance(val, list):
        return [redact_obj(item) for item in val]
    if isinstance(val, dict):
        return {k: redact_obj(v) for k, v in val.items()}
    return val

def short_text(text, limit=140):
    s = re.sub(r"\s+", " ", redact(text)).strip()
    if len(s) <= limit:
        return s
    return s[: limit - 1] + "…"

def fmt_ms_cst(ms):
    if not ms:
        return ""
    try:
        dt = datetime.datetime.fromtimestamp(float(ms) / 1000.0, tz=datetime.timezone.utc).astimezone(CST)
        return dt.strftime("%m-%d %H:%M")
    except Exception:
        return ""

now_override = os.environ.get("DOOPS_NOW_EPOCH", "").strip()
if now_override:
    try:
        NOW_DT = datetime.datetime.fromtimestamp(float(now_override), tz=datetime.timezone.utc)
    except Exception:
        NOW_DT = datetime.datetime.now(datetime.timezone.utc)
else:
    NOW_DT = datetime.datetime.now(datetime.timezone.utc)
NOW_MS = int(NOW_DT.timestamp() * 1000)

CLUSTER = os.environ.get("DOOPS_TARGET_CLUSTER", "").strip() or "default"
INSTANCE = os.environ.get("DOOPS_TARGET_INSTANCE", "").strip() or "agent"
AGENT_LABEL = f"{CLUSTER}/{INSTANCE}"

LOOKBACK_HOURS = env_int("LOOKBACK_HOURS", 24, 1, 24)
MIN_SEVERITY = (get_input_env("MIN_SEVERITY", "warning").lower() or "warning")
if MIN_SEVERITY not in ("warning", "critical"):
    MIN_SEVERITY = "warning"
INCLUDE_AUTH_EVENTS = env_bool("INCLUDE_AUTH_EVENTS", True)
AUTH_FAIL_THRESHOLD = env_int("AUTH_FAIL_THRESHOLD", 5, 1, 100)
LOOKBACK_CUTOFF_MS = NOW_MS - LOOKBACK_HOURS * 3600 * 1000

# Optional ignore allowlist
ignore_schedules = []
ignore_keywords = []
raw_ignore_json = os.environ.get("DOOPS_PLUGIN_SECURITY_IGNORE_FINDINGS_JSON", "").strip()
if raw_ignore_json:
    try:
        rows = json.loads(raw_ignore_json)
        if isinstance(rows, list):
            for row in rows:
                if not isinstance(row, dict):
                    continue
                pat = str(row.get("pattern") or "").strip().lower()
                sc = str(row.get("scope") or "keyword").strip().lower()
                if not pat:
                    continue
                if sc == "schedule":
                    ignore_schedules.append(pat)
                else:
                    ignore_keywords.append(pat)
    except Exception:
        pass
else:
    for tok in os.environ.get("DOOPS_PLUGIN_SECURITY_IGNORE_FINDINGS", "").strip().split(","):
        p = tok.strip().lower()
        if p:
            ignore_keywords.append(p)

def is_ignored_run(name, skills, text):
    sched_hay = f"{name} {' '.join(skills or [])}".lower()
    if any(p in sched_hay for p in ignore_schedules):
        return True
    full_hay = f"{sched_hay} {text}".lower()
    return any(p in full_hay for p in ignore_keywords)

raw_digest = os.environ.get("DOOPS_CATALOG_SECURITY_POSTURE_DIGEST", "").strip()
digest = {}
coverage_gaps = []
snapshot_ok = False
snapshot_error_code = ""
snapshot_gap_reason = ""
if raw_digest:
    try:
        parsed = json.loads(raw_digest)
        if isinstance(parsed, dict):
            digest = parsed
            snapshot_ok = True
        else:
            snapshot_error_code = "snapshot_invalid"
            snapshot_gap_reason = "安全态势快照格式非法（期望 JSON 对象）"
            coverage_gaps.append({
                "module": "security_posture_digest",
                "reason": snapshot_gap_reason,
                "impact": "无法评估四大安全支柱、鉴权异常与漏洞台账，本次结果存在采样盲区（不代表安全态势平稳）",
            })
    except Exception as exc:
        snapshot_error_code = "snapshot_invalid"
        snapshot_gap_reason = f"安全态势快照解析失败: {short_text(str(exc), 80)}"
        coverage_gaps.append({
            "module": "security_posture_digest",
            "reason": snapshot_gap_reason,
            "impact": "无法评估四大安全支柱、鉴权异常与漏洞台账，本次结果存在采样盲区（不代表安全态势平稳）",
        })
else:
    snapshot_error_code = "snapshot_missing"
    snapshot_gap_reason = "未收到 Gateway 注入的安全态势快照（DOOPS_CATALOG_SECURITY_POSTURE_DIGEST）"
    coverage_gaps.append({
        "module": "security_posture_digest",
        "reason": snapshot_gap_reason,
        "impact": "无法评估四大安全支柱、鉴权异常与漏洞台账，本次结果存在采样盲区（不代表安全态势平稳）",
    })

fleet_cluster = str(digest.get("cluster") or CLUSTER)
security_skills_total = int(digest.get("security_skills_total") or 0)
raw_pillars = digest.get("pillars") if isinstance(digest.get("pillars"), list) else []
raw_runs = digest.get("security_runs") if isinstance(digest.get("security_runs"), list) else []
auth_events = digest.get("auth_events") if isinstance(digest.get("auth_events"), dict) else {}

PILLAR_LABELS = {
    "surface": "暴露面与关注漏洞",
    "runtime": "主机与云原生运行态",
    "code": "代码与供应链安全",
    "defense": "边界防线与数据安全",
}

# Active threat indicators that justify immediate critical escalation (@all),
# separating urgent compromises/vulns from routine patch/permission hygiene.
ACTIVE_THREAT_RE = re.compile(
    r"(?i)(挖矿|矿机|木马|后门|反弹\s*shell|恶意进程|违规外联|勒索|入侵|暴力破解|暴破|未授权访问|"
    r"高危漏洞|严重漏洞|阻断级|rce|sql\s*注入|命令注入|凭据泄露|硬编码凭据|防火墙离线|webshell|cryptominer)"
)
ROUTINE_HYGIENE_RE = re.compile(
    r"(?i)(待更新软件包|核心组件与待更新补丁|全局可写权限|0o?777|内核参数|基线偏离|密码策略|待更新包)"
)

def calibrate_security_severity(run_status, concise_text):
    st = str(run_status or "warning").lower()
    if st == "failed":
        return "critical"
    if ACTIVE_THREAT_RE.search(concise_text or ""):
        return "critical"
    if st == "critical":
        # Routine patch/chmod hygiene should not trigger @all every few hours.
        if ROUTINE_HYGIENE_RE.search(concise_text or ""):
            return "warning"
        return "critical"
    return "warning"

pillar_map = {}
for p in raw_pillars:
    if not isinstance(p, dict):
        continue
    pid = str(p.get("pillar") or "defense").lower()
    pillar_map[pid] = {
        "pillar": pid,
        "label": str(p.get("label") or PILLAR_LABELS.get(pid, pid)),
        "enabled_skills": int(p.get("enabled_skills") or 0),
        "abnormal_runs": 0,
        "critical_count": 0,
        "warning_count": 0,
        "issues": [],
    }
for pid, label in PILLAR_LABELS.items():
    if pid not in pillar_map:
        pillar_map[pid] = {
            "pillar": pid,
            "label": label,
            "enabled_skills": 0,
            "abnormal_runs": 0,
            "critical_count": 0,
            "warning_count": 0,
            "issues": [],
        }

security_issues_out = []
findings = []
security_highlights = []
critical_threats_total = 0
warning_risks_total = 0

for run in raw_runs:
    if not isinstance(run, dict):
        continue
    fin_ms = int(run.get("finished_at_ms") or 0)
    if fin_ms and fin_ms < LOOKBACK_CUTOFF_MS:
        continue
    sched_name = short_text(run.get("schedule_name") or "", 64)
    skills = [str(s) for s in (run.get("skills") or []) if s]
    run_st = str(run.get("status") or "warning").lower()
    ai_level = str(run.get("ai_verdict_level") or "").strip().lower()
    ai_actionable_count = int(run.get("ai_actionable_count") or 0)
    ai_actionable = [short_text(x, 120) for x in (run.get("ai_actionable") or []) if str(x).strip()]
    ai_headline = short_text(run.get("ai_headline") or "", 130)
    top_issues = [short_text(x, 120) for x in (run.get("top_issues") or []) if str(x).strip()]
    verdict = short_text(run.get("ai_verdict") or "", 130)
    raw_sum = short_text(run.get("summary") or "", 120)
    concise = (
        "；".join(ai_actionable[:2])
        if ai_actionable
        else (ai_headline or ("；".join(top_issues[:2]) if top_issues else (verdict or raw_sum or "发现安全巡检异常")))
    )

    if is_ignored_run(sched_name, skills, concise):
        continue

    # Respect Stage-2 AI structured understanding first; fall back to heuristic calibration for legacy runs.
    if ai_level == "healthy" and ai_actionable_count == 0 and run_st != "failed":
        continue
    if run_st == "failed":
        sev = "critical"
    elif ai_level == "incident":
        sev = "critical"
    elif ai_level == "attention":
        sev = "warning"
    else:
        sev = calibrate_security_severity(run_st, concise + " " + verdict)
    if MIN_SEVERITY == "critical" and sev != "critical":
        continue

    pillar = str(run.get("pillar") or "defense").lower()
    if pillar not in pillar_map:
        pillar = "defense"
    plabel = pillar_map[pillar]["label"]
    pillar_map[pillar]["abnormal_runs"] += 1
    if sev == "critical":
        critical_threats_total += 1
        pillar_map[pillar]["critical_count"] += 1
    else:
        warning_risks_total += 1
        pillar_map[pillar]["warning_count"] += 1
    pillar_map[pillar]["issues"].append(f"{sched_name or ','.join(skills)}：{concise}")

    src_name = sched_name or ",".join(skills)
    fin_str = fmt_ms_cst(fin_ms)
    security_issues_out.append({
        "pillar": pillar,
        "pillar_label": plabel,
        "source": src_name,
        "severity": sev,
        "summary": concise,
        "updated_at": fin_str or "-",
    })
    findings.append({
        "id": f"security.{pillar}.{run.get('run_id') or len(findings)}",
        "title": f"[{plabel}] {src_name}",
        "asset": f"{plabel} · {src_name}",
        "severity": sev,
        "signal_class": "incident" if sev == "critical" else "warning",
        "confidence": "confirmed",
        "category": "security",
        "detail": concise,
        "recommendation": "高危威胁请优先核查并阻断；常规补丁与权限基线建议纳入近期维护窗口修补。",
    })
    security_highlights.append({
        "kind": f"pillar_{pillar}",
        "severity": sev,
        "target": f"{plabel} · {src_name}",
        "detail": concise,
    })

# Auth anomalies (login failures / rate limits / forbidden)
login_failed = int(auth_events.get("login_failed_count") or 0)
rate_limited = int(auth_events.get("rate_limited_count") or 0)
forbidden_cnt = int(auth_events.get("forbidden_count") or 0)
auth_anomalies_total = login_failed + rate_limited + forbidden_cnt
auth_triggered = False

if INCLUDE_AUTH_EVENTS and (rate_limited > 0 or auth_anomalies_total >= AUTH_FAIL_THRESHOLD):
    auth_sev = "critical" if (rate_limited > 0 or login_failed >= max(10, AUTH_FAIL_THRESHOLD * 2)) else "warning"
    if not (MIN_SEVERITY == "critical" and auth_sev != "critical"):
        auth_triggered = True
        parts = []
        if login_failed > 0:
            parts.append(f"登录失败 {login_failed} 次")
        if rate_limited > 0:
            parts.append(f"触发登录限流 {rate_limited} 次")
        if forbidden_cnt > 0:
            parts.append(f"越权拦截 {forbidden_cnt} 次")
        top_ips = [short_text(x, 40) for x in (auth_events.get("top_source_ips") or [])[:3]]
        top_actors = [short_text(x, 40) for x in (auth_events.get("top_actors") or [])[:3]]
        extra = []
        if top_ips:
            extra.append("主要来源 IP：" + "、".join(top_ips))
        if top_actors:
            extra.append("涉及账号：" + "、".join(top_actors))
        detail = "，".join(parts) + ("（" + "；".join(extra) + "）" if extra else "")
        if auth_sev == "critical":
            critical_threats_total += 1
            pillar_map["defense"]["critical_count"] += 1
        else:
            warning_risks_total += 1
            pillar_map["defense"]["warning_count"] += 1
        pillar_map["defense"]["abnormal_runs"] += 1
        pillar_map["defense"]["issues"].append(f"Gateway 认证审计：{detail}")
        security_issues_out.append({
            "pillar": "defense",
            "pillar_label": "平台鉴权防护",
            "source": "Gateway 认证审计",
            "severity": auth_sev,
            "summary": detail,
            "updated_at": "近 24h（全平台鉴权审计）",
        })
        findings.append({
            "id": "security.auth.anomalies",
            "title": "平台登录失败/越权访问异常",
            "asset": "Gateway 认证审计",
            "severity": auth_sev,
            "signal_class": "incident" if auth_sev == "critical" else "warning",
            "confidence": "confirmed",
            "category": "auth_security",
            "detail": detail,
            "recommendation": "核实高频来源 IP 是否为异常爆破或过期脚本，必要时封禁来源或重置对应账号口令。",
        })
        security_highlights.append({
            "kind": "auth_anomaly",
            "severity": auth_sev,
            "target": "平台登录与鉴权防护",
            "detail": detail,
        })

# Overdue vulnerabilities from unified vulnerability ledger
vuln_digest = digest.get("vulnerabilities") if isinstance(digest.get("vulnerabilities"), dict) else {}
vuln_open_total = int(vuln_digest.get("open_total") or 0)
vuln_open_high = int(vuln_digest.get("open_high_count") or 0)
vuln_overdue_total = int(vuln_digest.get("overdue_total") or 0)
vuln_overdue_high = int(vuln_digest.get("overdue_high_count") or 0)
vuln_top_overdue = [short_text(x, 100) for x in (vuln_digest.get("top_overdue") or [])[:3]]
vuln_triggered = False
if vuln_overdue_total > 0:
    vuln_sev = "critical" if vuln_overdue_high > 0 else "warning"
    if not (MIN_SEVERITY == "critical" and vuln_sev != "critical"):
        vuln_triggered = True
        detail = f"超期未关闭漏洞 {vuln_overdue_total} 项（其中严重/高危 {vuln_overdue_high} 项，待处理高危共 {vuln_open_high} 项）"
        if vuln_top_overdue:
            detail += "：" + "；".join(vuln_top_overdue)
        if vuln_sev == "critical":
            critical_threats_total += 1
            pillar_map["surface"]["critical_count"] += 1
        else:
            warning_risks_total += 1
            pillar_map["surface"]["warning_count"] += 1
        pillar_map["surface"]["abnormal_runs"] += 1
        pillar_map["surface"]["issues"].append(f"漏洞台账超期跟踪：{detail}")
        security_issues_out.append({
            "pillar": "surface",
            "pillar_label": "漏洞管理台账",
            "source": "漏洞台账超期跟踪",
            "severity": vuln_sev,
            "summary": detail,
            "updated_at": "实时",
        })
        findings.append({
            "id": "security.vuln.overdue",
            "title": "存在超期未关闭漏洞",
            "asset": "漏洞管理台账",
            "severity": vuln_sev,
            "signal_class": "incident" if vuln_sev == "critical" else "warning",
            "confidence": "confirmed",
            "category": "vulnerability_management",
            "detail": detail,
            "recommendation": "前往「安全中心 → 漏洞管理」推进超期高危漏洞整改并完成复测关闭，如确属误报请规范登记豁免理由。",
        })
        security_highlights.append({
            "kind": "vuln_overdue",
            "severity": vuln_sev,
            "target": "漏洞管理台账",
            "detail": detail,
        })

if not snapshot_ok:
    pillar_summaries = []
    abnormal_pillars_total = 0
    has_meaningful_activity = True
    checks = [
        {
            "id": "security.snapshot",
            "name": "安全态势快照输入",
            "category": "security",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": snapshot_error_code,
            "detail": snapshot_gap_reason,
        }
    ]
    overall_status = "info"
    overall_summary = f"{fleet_cluster} 安全态势监控存在采样盲区：{snapshot_gap_reason}（本次结果不代表安全态势平稳）"
    security_highlights = [
        {
            "kind": "coverage_gap",
            "severity": "info",
            "target": fleet_cluster,
            "detail": snapshot_gap_reason,
        }
    ]
    metrics = []
else:
    pillar_summaries = []
    abnormal_pillars_total = 0
    for pid in ("surface", "runtime", "code", "defense"):
        pm = pillar_map[pid]
        if pm["abnormal_runs"] > 0:
            abnormal_pillars_total += 1
        st = "critical" if pm["critical_count"] > 0 else ("warning" if pm["warning_count"] > 0 else "pass")
        pillar_summaries.append({
            "pillar": pid,
            "label": pm["label"],
            "enabled_skills": pm["enabled_skills"],
            "abnormal_runs": pm["abnormal_runs"],
            "status": st,
            "summary": "；".join(pm["issues"][:2]) if pm["issues"] else ("运行正常，未发现异常" if pm["enabled_skills"] > 0 else "暂未启用对应安全能力"),
        })

    has_meaningful_activity = bool(critical_threats_total > 0 or warning_risks_total > 0)

    checks = []
    for ps in pillar_summaries:
        if ps["abnormal_runs"] == 0 and ps["enabled_skills"] == 0:
            chk_status = "info"
            chk_signal = "coverage_gap"
        else:
            chk_status = ps["status"]
            chk_signal = "incident" if chk_status == "critical" else ("warning" if chk_status == "warning" else "")
        checks.append({
            "id": f"security.pillar.{ps['pillar']}",
            "name": ps["label"],
            "category": "security",
            "status": chk_status,
            **({"signal_class": chk_signal} if chk_signal else {}),
            "value": f"{ps['abnormal_runs']} 项异常" if ps["abnormal_runs"] > 0 else (f"{ps['enabled_skills']} 项能力正常" if ps["enabled_skills"] > 0 else "未接入"),
            "detail": ps["summary"],
        })
    auth_chk_status = "critical" if auth_triggered and any(f["id"] == "security.auth.anomalies" and f["severity"] == "critical" for f in findings) else ("warning" if auth_triggered else "pass")
    auth_chk_sig = "incident" if auth_chk_status == "critical" else ("warning" if auth_chk_status == "warning" else "")
    checks.append({
        "id": "security.auth",
        "name": "平台登录与越权防护",
        "category": "security",
        "status": auth_chk_status,
        **({"signal_class": auth_chk_sig} if auth_chk_sig else {}),
        "value": f"{auth_anomalies_total} 次异常" if auth_triggered else "无异常暴破",
        "detail": next((f["detail"] for f in findings if f["id"] == "security.auth.anomalies"), "近 24h（全平台鉴权审计）未发现高频登录失败或越权访问拦截"),
    })
    vuln_chk_status = "critical" if vuln_triggered and vuln_overdue_high > 0 else ("warning" if vuln_triggered else "pass")
    vuln_chk_sig = "incident" if vuln_chk_status == "critical" else ("warning" if vuln_chk_status == "warning" else "")
    checks.append({
        "id": "security.vuln",
        "name": "漏洞管理与超期跟踪",
        "category": "security",
        "status": vuln_chk_status,
        **({"signal_class": vuln_chk_sig} if vuln_chk_sig else {}),
        "value": f"超期 {vuln_overdue_total} 项" if vuln_overdue_total > 0 else (f"待处理 {vuln_open_total} 项" if vuln_open_total > 0 else "无待处理漏洞"),
        "detail": next((f["detail"] for f in findings if f["id"] == "security.vuln.overdue"), f"当前待处理漏洞 {vuln_open_total} 项（高危/严重 {vuln_open_high} 项），无超期未关闭项"),
    })

    if critical_threats_total > 0:
        overall_status = "critical"
        overall_summary = f"{fleet_cluster} 安全态势发现 {critical_threats_total} 项高危威胁" + (f"、{warning_risks_total} 项基线提醒" if warning_risks_total else "")
    elif warning_risks_total > 0:
        overall_status = "warning"
        overall_summary = f"{fleet_cluster} 安全态势提醒：{warning_risks_total} 项安全基线或待修补风险（无活跃高危入侵线索）"
    else:
        overall_status = "pass"
        overall_summary = f"{fleet_cluster} 安全态势整体平稳（已启用 {security_skills_total} 项安全能力，近 {LOOKBACK_HOURS} 小时无未恢复安全异常）"

    if has_meaningful_activity:
        sec_ctx = (
            f"集群 {fleet_cluster} 当前启用 {security_skills_total} 项安全能力，覆盖四大安全支柱；"
            f"近 {LOOKBACK_HOURS} 小时汇总到高危威胁 {critical_threats_total} 项、常规基线提醒 {warning_risks_total} 项。"
        )
        security_highlights.insert(0, {
            "kind": "security_overview",
            "severity": "info",
            "target": fleet_cluster,
            "detail": sec_ctx,
        })

    metrics = [
        {"key": "critical_threats_total", "label": "高危威胁项", "value": critical_threats_total, "unit": "项"},
        {"key": "warning_risks_total", "label": "安全基线提醒", "value": warning_risks_total, "unit": "项"},
        {"key": "abnormal_pillars_total", "label": "异常安全支柱", "value": abnormal_pillars_total, "unit": "个"},
        {"key": "auth_anomalies_total", "label": "鉴权异常次数", "value": auth_anomalies_total, "unit": "次"},
        {"key": "security_skills_total", "label": "已启用安全能力", "value": security_skills_total, "unit": "项"},
    ]

payload = redact_obj({
    "target": AGENT_LABEL,
    "cluster": fleet_cluster,
    "digest_kind": "security",
    "status": overall_status,
    "summary": overall_summary,
    "collected_at": NOW_DT.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "has_meaningful_activity": has_meaningful_activity,
    "applied_inputs": {
        "lookback_hours": LOOKBACK_HOURS,
        "min_severity": MIN_SEVERITY,
        "include_auth_events": INCLUDE_AUTH_EVENTS,
        "auth_fail_threshold": AUTH_FAIL_THRESHOLD,
    },
    "metrics": metrics,
    "checks": checks,
    "findings": findings[:20],
    "pillar_summaries": pillar_summaries,
    "security_issues": security_issues_out[:20],
    "security_highlights": security_highlights[:16],
    "coverage_gaps": coverage_gaps,
})

md_lines = [
    f"### 安全态势监控简报 · `{payload['cluster']}`",
    "",
    f"- **总览**：{payload['summary']}",
]
if payload["security_issues"]:
    md_lines.append("")
    for it in payload["security_issues"][:6]:
        md_lines.append(f"- [{it['pillar_label']}] {it['source']}：{it['summary']}")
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
CLUSTER_ESC="$(escj "${CLUSTER}")"
TARGET_ESC="$(escj "${TARGET}")"
NOW_ISO="$(date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "")"
cat <<EOF
### 安全态势监控简报 · \`${CLUSTER}\`

- **降级提示**：目标 Agent 缺少 \`python3\`，无法生成安全态势汇总。

\`\`\`json
{
  "target": "${TARGET_ESC}",
  "cluster": "${CLUSTER_ESC}",
  "digest_kind": "security",
  "status": "info",
  "summary": "${TARGET_ESC} 缺少 python3，安全态势监控存在采样盲区（不代表安全态势平稳）",
  "collected_at": "${NOW_ISO}",
  "has_meaningful_activity": true,
  "metrics": [],
  "checks": [
    {
      "id": "security.runtime",
      "name": "采集运行时检查",
      "category": "security",
      "status": "info",
      "signal_class": "coverage_gap",
      "value": "python3_missing",
      "detail": "目标 Agent 未安装 python3"
    }
  ],
  "findings": [],
  "pillar_summaries": [],
  "security_issues": [],
  "security_highlights": [],
  "coverage_gaps": [
    {
      "module": "runtime",
      "reason": "目标主机缺少 python3",
      "impact": "无法解析安全态势快照，本次结果存在采样盲区（不代表安全态势平稳）"
    }
  ]
}
\`\`\`
EOF
