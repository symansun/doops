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

def env_float(name, default, lo=1.0, hi=100.0):
    raw = get_input_env(name, "")
    if not raw:
        return default
    try:
        v = float(raw)
        return max(lo, min(hi, v))
    except Exception:
        return default

def env_int(name, default, lo=1, hi=168):
    raw = get_input_env(name, "")
    if not raw:
        return default
    try:
        v = int(float(raw))
        return max(lo, min(hi, v))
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

def fmt_iso_cst(raw):
    s = str(raw or "").strip()
    if not s:
        return ""
    try:
        if s.endswith("Z"):
            s = s[:-1] + "+00:00"
        dt = datetime.datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=datetime.timezone.utc)
        return dt.astimezone(CST).strftime("%m-%d %H:%M")
    except Exception:
        return s[:16]

def fmt_pct(val):
    if val is None:
        return "-"
    try:
        return f"{float(val):.1f}%"
    except Exception:
        return "-"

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

CPU_WARN = env_float("CPU_WARN_PCT", 80.0, 50.0, 99.0)
MEM_WARN = env_float("MEM_WARN_PCT", 85.0, 50.0, 99.0)
DISK_WARN = env_float("DISK_WARN_PCT", 85.0, 50.0, 99.0)
GPU_WARN = env_float("GPU_WARN_PCT", 90.0, 50.0, 99.0)
CPU_CRIT = min(98.0, CPU_WARN + 12.0)
MEM_CRIT = min(96.0, MEM_WARN + 10.0)
DISK_CRIT = min(95.0, DISK_WARN + 8.0)
GPU_CRIT = min(99.0, GPU_WARN + 8.0)

LOOKBACK_HOURS = env_int("LOOKBACK_HOURS", 6, 1, 24)
INCLUDE_SECURITY_RUNS = env_bool("INCLUDE_SECURITY_RUNS", False)
INCLUDE_OFFLINE_HOSTS = env_bool("INCLUDE_OFFLINE_HOSTS", False)
LOOKBACK_CUTOFF_MS = NOW_MS - LOOKBACK_HOURS * 3600 * 1000

# Parse optional ignore allowlist from plugin catalog schema.
ignore_asset_patterns = []
ignore_schedule_patterns = []
raw_ignore_json = os.environ.get("DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS_JSON", "").strip()
if raw_ignore_json:
    try:
        rows = json.loads(raw_ignore_json)
        if isinstance(rows, list):
            for row in rows:
                if not isinstance(row, dict):
                    continue
                pat = str(row.get("pattern") or "").strip().lower()
                sc = str(row.get("scope") or "asset").strip().lower()
                if not pat:
                    continue
                if sc == "schedule":
                    ignore_schedule_patterns.append(pat)
                else:
                    ignore_asset_patterns.append(pat)
    except Exception:
        pass
else:
    raw_ignore_csv = os.environ.get("DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS", "").strip()
    for tok in raw_ignore_csv.split(","):
        p = tok.strip().lower()
        if p:
            ignore_asset_patterns.append(p)

def is_ignored_asset(name, asset_id=""):
    hay = f"{name} {asset_id}".lower()
    return any(p in hay for p in ignore_asset_patterns)

def is_ignored_schedule(name, skills):
    hay = f"{name} {' '.join(skills or [])}".lower()
    return any(p in hay for p in ignore_schedule_patterns)

raw_digest = os.environ.get("DOOPS_CATALOG_FLEET_HEALTH_DIGEST", "").strip()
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
            snapshot_gap_reason = "集群健康快照格式非法（期望 JSON 对象）"
            coverage_gaps.append({
                "module": "fleet_health_digest",
                "reason": snapshot_gap_reason,
                "impact": "无法评估集群 Agent 在线态、资源高水位与近期巡检异常，本次结果存在采样盲区（不代表系统健康）",
            })
    except Exception as exc:
        snapshot_error_code = "snapshot_invalid"
        snapshot_gap_reason = f"集群健康快照解析失败: {short_text(str(exc), 80)}"
        coverage_gaps.append({
            "module": "fleet_health_digest",
            "reason": snapshot_gap_reason,
            "impact": "无法评估集群 Agent 在线态、资源高水位与近期巡检异常，本次结果存在采样盲区（不代表系统健康）",
        })
else:
    snapshot_error_code = "snapshot_missing"
    snapshot_gap_reason = "未收到 Gateway 注入的集群运维快照（DOOPS_CATALOG_FLEET_HEALTH_DIGEST）"
    coverage_gaps.append({
        "module": "fleet_health_digest",
        "reason": snapshot_gap_reason,
        "impact": "无法评估集群 Agent 在线态、资源高水位与近期巡检异常，本次结果存在采样盲区（不代表系统健康）",
    })

fleet_cluster = str(digest.get("cluster") or CLUSTER)
agents_info = digest.get("agents") if isinstance(digest.get("agents"), dict) else {}
overview = digest.get("overview") if isinstance(digest.get("overview"), dict) else {}
raw_hot = digest.get("hot_resources") if isinstance(digest.get("hot_resources"), list) else []
raw_alerts = digest.get("open_alerts") if isinstance(digest.get("open_alerts"), list) else []
raw_runs = digest.get("abnormal_runs") if isinstance(digest.get("abnormal_runs"), list) else []
raw_offline_hosts = digest.get("recent_offline_hosts") if isinstance(digest.get("recent_offline_hosts"), list) else []

online_agents = int(agents_info.get("online") or 0)
raw_offline_list = [a for a in (agents_info.get("offline_list") or []) if isinstance(a, dict)]
offline_agents_list = [
    a for a in raw_offline_list
    if not is_ignored_asset(str(a.get("instance") or ""), str(a.get("cluster") or ""))
]
ignored_offline_count = len(raw_offline_list) - len(offline_agents_list)
offline_agents_total = max(
    max(0, int(agents_info.get("offline") or 0) - ignored_offline_count),
    len(offline_agents_list),
)
monitored_assets_total = int(overview.get("total_assets") or 0)
peak_cpu_pct = round(float(overview.get("max_cpu_pct") or 0.0), 1)
peak_mem_pct = round(float(overview.get("max_mem_pct") or 0.0), 1)
peak_disk_pct = round(float(overview.get("max_disk_pct") or 0.0), 1)

# 1. Evaluate high-water resource hotspots against user thresholds.
hot_resources_out = []
critical_resource_count = 0
warning_resource_count = 0

def clean_asset_label(raw):
    s = str(raw or "").strip()
    if " · " in s:
        head, tail = s.split(" · ", 1)
        tail = tail.strip()
        if tail.endswith("Skill") or "巡检" in tail or "治理" in tail:
            s = head.strip()
    return s

for row in raw_hot:
    if not isinstance(row, dict):
        continue
    name = short_text(clean_asset_label(row.get("asset_name") or row.get("asset_id") or ""), 64)
    aid = short_text(row.get("asset_id") or "", 48)
    if not name or is_ignored_asset(name, aid):
        continue
    cpu = row.get("cpu_pct")
    mem = row.get("mem_pct")
    disk = row.get("disk_pct")
    gpu = row.get("gpu_pct")
    inst = short_text(row.get("instance") or "", 32)
    issue_sum = short_text(row.get("issue_summary") or "", 100)

    reasons = []
    level = "normal"
    if isinstance(mem, (int, float)) and mem >= MEM_WARN:
        reasons.append(f"内存 {mem:.1f}%")
        level = "critical" if mem >= MEM_CRIT else ("warning" if level == "normal" else level)
    if isinstance(disk, (int, float)) and disk >= DISK_WARN:
        reasons.append(f"磁盘 {disk:.1f}%")
        if disk >= DISK_CRIT:
            level = "critical"
        elif level == "normal":
            level = "warning"
    if isinstance(cpu, (int, float)) and cpu >= CPU_WARN:
        reasons.append(f"CPU {cpu:.1f}%")
        if cpu >= CPU_CRIT:
            level = "critical"
        elif level == "normal":
            level = "warning"
    if isinstance(gpu, (int, float)) and gpu >= GPU_WARN:
        reasons.append(f"GPU {gpu:.1f}%")
        if gpu >= GPU_CRIT:
            level = "critical"
        elif level == "normal":
            level = "warning"

    if not reasons:
        continue

    if level == "critical":
        critical_resource_count += 1
    else:
        warning_resource_count += 1

    detail_parts = list(reasons)
    if issue_sum and not any(r.split()[0] in issue_sum for r in reasons):
        detail_parts.append(issue_sum)

    hot_resources_out.append({
        "asset_name": name,
        "asset_id": aid,
        "instance": inst or "-",
        "cpu_pct": fmt_pct(cpu),
        "mem_pct": fmt_pct(mem),
        "disk_pct": fmt_pct(disk),
        "gpu_pct": fmt_pct(gpu),
        "level": level,
        "detail": "；".join(detail_parts),
        "sort_peak": max(
            float(mem) if isinstance(mem, (int, float)) else 0.0,
            float(disk) if isinstance(disk, (int, float)) else 0.0,
            float(cpu) if isinstance(cpu, (int, float)) else 0.0,
            float(gpu) if isinstance(gpu, (int, float)) else 0.0,
        ),
    })

hot_resources_out.sort(key=lambda x: (0 if x["level"] == "critical" else 1, -x["sort_peak"], x["asset_name"]))
for item in hot_resources_out:
    item.pop("sort_peak", None)
hot_resources_out = hot_resources_out[:15]

# 2. Evaluate open threshold alerts + recent abnormal inspections + optional offline hosts.
abnormal_issues_out = []
findings = []
health_highlights = []

# Agent offline issues (always critical)
for ag in offline_agents_list:
    ag_label = f"{ag.get('cluster') or fleet_cluster}/{ag.get('instance') or 'unknown'}"
    seen = fmt_iso_cst(ag.get("last_seen"))
    desc = f"Agent {ag_label} 当前离线" + (f"（最后心跳 {seen}）" if seen else "")
    abnormal_issues_out.append({
        "category": "Agent 在线",
        "source": ag_label,
        "status": "critical",
        "summary": desc,
        "updated_at": seen or "-",
    })
    findings.append({
        "id": f"agent.offline.{ag.get('instance') or 'unknown'}",
        "title": f"Agent 节点离线：{ag_label}",
        "asset": ag_label,
        "severity": "critical",
        "signal_class": "incident",
        "confidence": "confirmed",
        "category": "availability",
        "detail": desc,
        "recommendation": "检查该节点网络连通性、doops-agent 容器/Pod 状态与服务日志。",
    })
    health_highlights.append({
        "kind": "agent_offline",
        "severity": "critical",
        "target": ag_label,
        "detail": desc,
    })

# Resource hotspots into findings & highlights
for hr in hot_resources_out[:10]:
    sev = hr["level"]
    findings.append({
        "id": f"resource.hot.{hr['asset_id'] or hr['asset_name']}",
        "title": f"{hr['asset_name']} 资源水位偏高（{hr['detail']}）",
        "asset": hr["asset_name"],
        "severity": sev,
        "signal_class": "incident" if sev == "critical" else "warning",
        "confidence": "confirmed",
        "category": "resource",
        "detail": f"所属 Agent={hr['instance']} | CPU={hr['cpu_pct']} | 内存={hr['mem_pct']} | 磁盘={hr['disk_pct']}",
        "recommendation": "排查高占用进程、内存泄漏或磁盘日志/临时文件膨胀，及时扩容或清理。",
    })
    health_highlights.append({
        "kind": "resource_hot",
        "severity": sev,
        "target": hr["asset_name"],
        "detail": hr["detail"],
    })

# Open threshold alerts
open_alerts_active = []
for al in raw_alerts:
    if not isinstance(al, dict):
        continue
    aid = short_text(al.get("asset_id") or "", 48)
    inst = short_text(al.get("instance") or "", 32)
    if is_ignored_asset(aid, inst):
        continue
    metric = short_text(al.get("metric") or "metric", 32)
    thr = al.get("threshold")
    opened_ms = int(al.get("opened_ms") or 0)
    opened_str = fmt_ms_cst(opened_ms)
    sev = "warning"
    if opened_ms and (NOW_MS - opened_ms) >= 2 * 3600 * 1000:
        sev = "critical"
    summary_txt = f"{aid or inst} 指标 {metric} 持续超过阈值 {thr}"
    open_alerts_active.append(al)
    abnormal_issues_out.append({
        "category": "阈值告警",
        "source": f"{inst}/{aid}" if inst and aid else (aid or inst),
        "status": sev,
        "summary": summary_txt,
        "updated_at": opened_str or "-",
    })
    findings.append({
        "id": f"alert.{metric}.{aid or inst}",
        "title": f"实时阈值告警：{summary_txt}",
        "asset": f"{inst}/{aid}" if inst and aid else (aid or inst),
        "severity": sev,
        "signal_class": "incident" if sev == "critical" else "warning",
        "confidence": "confirmed",
        "category": "alert",
        "detail": f"触发时间 {opened_str or '近期'}，阈值 {thr}",
        "recommendation": "查看对应资产实时监控曲线并确认是否需要介入处理。",
    })
    health_highlights.append({
        "kind": "threshold_alert",
        "severity": sev,
        "target": aid or inst,
        "detail": summary_txt,
    })

# Recent abnormal inspection runs
SECURITY_KEYWORDS = ("security", "vuln", "cis", "baseline", "malware", "trivy", "cve", "secgate", "nbm", "waf", "安全", "防火墙", "漏洞", "暴露面")
def classify_run_category(sched_name, skills, run_cat=""):
    if str(run_cat or "").strip().lower() == "security":
        return "安全巡检", True
    joined = (sched_name + " " + " ".join(skills or [])).lower()
    if any(k in joined for k in SECURITY_KEYWORDS):
        return "安全巡检", True
    if "k8s" in joined or "kube" in joined or "集群" in joined:
        return "K8s 集群", False
    if "web" in joined or "site" in joined or "url" in joined or "网站" in joined or "dns" in joined:
        return "网站/服务", False
    if "db" in joined or "sql" in joined or "mongo" in joined or "redis" in joined or "数据库" in joined:
        return "数据库", False
    return "主机/基础设施", False

matched_abnormal_runs = []
for run in raw_runs:
    if not isinstance(run, dict):
        continue
    fin_ms = int(run.get("finished_at_ms") or 0)
    if fin_ms and fin_ms < LOOKBACK_CUTOFF_MS:
        continue
    sched_name = short_text(run.get("schedule_name") or "", 64)
    skills = [str(s) for s in (run.get("skills") or []) if s]
    if is_ignored_schedule(sched_name, skills):
        continue
    cat_label, is_sec = classify_run_category(sched_name, skills, run.get("category"))
    if is_sec and not INCLUDE_SECURITY_RUNS:
        continue
    status = str(run.get("status") or "warning").lower()
    crit_c = int(run.get("critical_count") or 0)
    warn_c = int(run.get("warning_count") or 0)
    off_c = int(run.get("offline_count") or 0)
    ai_level = str(run.get("ai_verdict_level") or "").strip().lower()
    ai_actionable_count = int(run.get("ai_actionable_count") or 0)
    ai_actionable = [short_text(x, 120) for x in (run.get("ai_actionable") or []) if str(x).strip()]
    ai_headline = short_text(run.get("ai_headline") or "", 130)
    # Respect Stage-2 AI understanding: if AI judged everything normal/baseline with zero actionable items and no offline/failed execution, suppress noise.
    if ai_level == "healthy" and ai_actionable_count == 0 and off_c == 0 and status != "failed":
        continue
    if status == "failed" or off_c > 0:
        sev = "critical"
    elif ai_level == "incident":
        sev = "critical"
    elif ai_level == "attention":
        sev = "warning"
    else:
        sev = "critical" if status in ("critical", "failed") else "warning"
    top_issues = [short_text(x, 120) for x in (run.get("top_issues") or []) if str(x).strip()]
    verdict = short_text(run.get("ai_verdict") or "", 130)
    raw_sum = short_text(run.get("summary") or "", 120)

    # Prefer structured AI understanding over raw counters.
    if ai_actionable:
        concise = "；".join(ai_actionable[:2])
    elif ai_headline:
        concise = ai_headline
    elif top_issues:
        concise = "；".join(top_issues[:2])
    elif verdict:
        concise = verdict
    else:
        concise = raw_sum or f"严重 {crit_c} 项、告警 {warn_c} 项"

    matched_abnormal_runs.append({
        "category": cat_label,
        "schedule_name": sched_name or ",".join(skills),
        "severity": sev,
        "critical_count": crit_c,
        "warning_count": warn_c,
        "offline_count": off_c,
        "concise": concise,
        "top_issues": top_issues[:3],
        "finished_str": fmt_ms_cst(fin_ms),
    })
    abnormal_issues_out.append({
        "category": cat_label,
        "source": sched_name or ",".join(skills),
        "status": sev,
        "summary": concise,
        "updated_at": fmt_ms_cst(fin_ms) or "-",
    })
    findings.append({
        "id": f"inspection.{run.get('run_id') or len(findings)}",
        "title": f"{cat_label}异常（{sched_name or ','.join(skills)}）",
        "asset": f"{cat_label} · {sched_name or ','.join(skills)}",
        "severity": sev,
        "signal_class": "incident" if sev == "critical" else "warning",
        "confidence": "confirmed",
        "category": "inspection",
        "detail": concise,
        "recommendation": "在控制台查看对应巡检明细并按优先级核查根因。",
    })
    health_highlights.append({
        "kind": "abnormal_inspection",
        "severity": sev,
        "target": f"{cat_label} · {sched_name or ','.join(skills)}",
        "detail": concise,
    })

# Optional recent offline remote hosts
offline_hosts_flagged = []
if INCLUDE_OFFLINE_HOSTS:
    for oh in raw_offline_hosts:
        if not isinstance(oh, dict):
            continue
        name = short_text(oh.get("asset_name") or oh.get("asset_id") or "", 64)
        aid = short_text(oh.get("asset_id") or "", 48)
        if not name or is_ignored_asset(name, aid):
            continue
        t_str = fmt_ms_cst(oh.get("collected_at_ms"))
        offline_hosts_flagged.append(oh)
        abnormal_issues_out.append({
            "category": "远端主机离线",
            "source": name,
            "status": "warning",
            "summary": f"{name} 近 24 小时探测不可达",
            "updated_at": t_str or "-",
        })
        findings.append({
            "id": f"host.offline.{aid or name}",
            "title": f"远端主机失联：{name}",
            "asset": name,
            "severity": "warning",
            "signal_class": "warning",
            "confidence": "confirmed",
            "category": "availability",
            "detail": f"近 24 小时探测不可达（最近探测 {t_str or '近期'}）",
            "recommendation": "核实该远端主机网络连通性、SSH/探针状态或确认是否已下线退役。",
        })
        health_highlights.append({
            "kind": "offline_host",
            "severity": "warning",
            "target": name,
            "detail": f"近 24 小时探测不可达（最近探测 {t_str or '近期'}）",
        })

# 3. Aggregate counters & overall status.
if not snapshot_ok:
    critical_issues_total = 0
    warning_issues_total = 0
    hot_resources_total = 0
    has_meaningful_activity = True
    checks = [
        {
            "id": "fleet.snapshot",
            "name": "集群运维快照输入",
            "category": "observability",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": snapshot_error_code,
            "detail": snapshot_gap_reason,
        }
    ]
    overall_status = "info"
    overall_summary = f"{fleet_cluster} 系统运维监控存在采样盲区：{snapshot_gap_reason}（本次结果不代表系统健康）"
    health_highlights = [
        {
            "kind": "coverage_gap",
            "severity": "info",
            "target": fleet_cluster,
            "detail": snapshot_gap_reason,
        }
    ]
    metrics = []
else:
    critical_issues_total = sum(1 for f in findings if f["severity"] == "critical")
    warning_issues_total = sum(1 for f in findings if f["severity"] == "warning")
    hot_resources_total = len(hot_resources_out)
    has_meaningful_activity = bool(
        offline_agents_total > 0
        or hot_resources_total > 0
        or len(open_alerts_active) > 0
        or len(matched_abnormal_runs) > 0
        or len(offline_hosts_flagged) > 0
    )

    agents_st = "critical" if offline_agents_total > 0 else "pass"
    res_st = "critical" if critical_resource_count > 0 else ("warning" if warning_resource_count > 0 else "pass")
    alerts_st = (
        "critical" if any(f["category"] == "alert" and f["severity"] == "critical" for f in findings)
        else ("warning" if open_alerts_active else "pass")
    )
    insp_st = (
        "critical" if any(r["severity"] == "critical" for r in matched_abnormal_runs)
        else ("warning" if matched_abnormal_runs else "pass")
    )

    def _sig(st):
        if st == "critical":
            return {"signal_class": "incident"}
        if st == "warning":
            return {"signal_class": "warning"}
        return {}

    checks = [
        {
            "id": "health.agents",
            "name": "Agent 节点在线状态",
            "category": "availability",
            "status": agents_st,
            **_sig(agents_st),
            "value": f"{online_agents} 在线 / {offline_agents_total} 离线" if offline_agents_total > 0 else f"全部 {online_agents} 个在线",
            "detail": (
                "离线节点：" + "、".join(f"{a.get('cluster')}/{a.get('instance')}" for a in offline_agents_list[:5])
                + (f" 等共 {offline_agents_total} 个" if offline_agents_total > len(offline_agents_list) else "")
                if offline_agents_total > 0
                else f"集群 {fleet_cluster} 共 {online_agents} 个 Agent 均在线正常"
            ),
        },
        {
            "id": "health.resources",
            "name": "主机与集群资源高水位",
            "category": "resource",
            "status": res_st,
            **_sig(res_st),
            "value": f"{hot_resources_total} 台高水位" if hot_resources_total > 0 else f"峰值 内存 {peak_mem_pct:.1f}% / 磁盘 {peak_disk_pct:.1f}%",
            "detail": (
                "；".join(f"{h['asset_name']}({h['detail']})" for h in hot_resources_out[:4])
                if hot_resources_out
                else f"已纳管 {monitored_assets_total} 台资产，CPU/内存/磁盘/GPU 均未超告警水位线"
            ),
        },
        {
            "id": "health.alerts",
            "name": "实时指标阈值告警",
            "category": "alert",
            "status": alerts_st,
            **_sig(alerts_st),
            "value": f"{len(open_alerts_active)} 条未恢复" if open_alerts_active else "无活跃告警",
            "detail": (
                "；".join(f["title"] for f in findings if f["category"] == "alert")[:180]
                if open_alerts_active
                else "当前无打开状态的阈值告警"
            ),
        },
        {
            "id": "health.inspections",
            "name": f"近 {LOOKBACK_HOURS} 小时巡检异常汇总",
            "category": "observability",
            "status": insp_st,
            **_sig(insp_st),
            "value": f"{len(matched_abnormal_runs)} 项异常计划" if matched_abnormal_runs else "近期巡检均正常",
            "detail": (
                "；".join(f"{r['schedule_name']}: {r['concise']}" for r in matched_abnormal_runs[:3])[:220]
                if matched_abnormal_runs
                else f"近 {LOOKBACK_HOURS} 小时内各类专项巡检均无未恢复异常"
            ),
        },
    ]
    if offline_hosts_flagged:
        checks.append({
            "id": "health.offline_hosts",
            "name": "近 24 小时失联远端主机",
            "category": "availability",
            "status": "warning",
            "signal_class": "warning",
            "value": f"{len(offline_hosts_flagged)} 台失联",
            "detail": "、".join(short_text(h.get("asset_name") or h.get("asset_id") or "", 48) for h in offline_hosts_flagged[:5]),
        })

    if offline_agents_total > 0 or critical_issues_total > 0:
        overall_status = "critical"
        parts = []
        if offline_agents_total > 0:
            parts.append(f"{offline_agents_total} 个 Agent 离线")
        if hot_resources_total > 0:
            parts.append(f"{hot_resources_total} 台资源高水位")
        if matched_abnormal_runs:
            parts.append(f"{len(matched_abnormal_runs)} 项巡检异常")
        if open_alerts_active:
            parts.append(f"{len(open_alerts_active)} 条阈值告警")
        overall_summary = f"{fleet_cluster} 系统运维发现严重异常：" + "、".join(parts)
    elif has_meaningful_activity:
        overall_status = "warning"
        parts = []
        if hot_resources_total > 0:
            parts.append(f"{hot_resources_total} 台资源接近水位线")
        if matched_abnormal_runs:
            parts.append(f"{len(matched_abnormal_runs)} 项巡检存在告警")
        if open_alerts_active:
            parts.append(f"{len(open_alerts_active)} 条阈值告警")
        if offline_hosts_flagged:
            parts.append(f"{len(offline_hosts_flagged)} 台远端主机失联")
        overall_summary = f"{fleet_cluster} 系统运维提醒：" + "、".join(parts)
    else:
        overall_status = "pass"
        overall_summary = f"{fleet_cluster} 系统整体运行平稳（{online_agents} 个 Agent 全部在线，{monitored_assets_total} 台资产资源与巡检均正常）"

    # Put fleet overview context as first highlight when active so AI knows full scale.
    if has_meaningful_activity:
        fleet_ctx = (
            f"集群 {fleet_cluster} 当前 {online_agents} 个 Agent 在线"
            + (f"、{offline_agents_total} 个离线" if offline_agents_total else "（全部在线）")
            + f"，纳管资产 {monitored_assets_total} 台，均值 CPU {float(overview.get('avg_cpu_pct') or 0):.1f}% / 内存 {float(overview.get('avg_mem_pct') or 0):.1f}% / 磁盘 {float(overview.get('avg_disk_pct') or 0):.1f}%。"
        )
        health_highlights.insert(0, {
            "kind": "fleet_overview",
            "severity": "info",
            "target": fleet_cluster,
            "detail": fleet_ctx,
        })

    metrics = [
        {"key": "offline_agents_total", "label": "离线 Agent", "value": offline_agents_total, "unit": "个"},
        {"key": "online_agents_total", "label": "在线 Agent", "value": online_agents, "unit": "个"},
        {"key": "hot_resources_total", "label": "资源高水位资产", "value": hot_resources_total, "unit": "台"},
        {"key": "critical_issues_total", "label": "严重异常项", "value": critical_issues_total, "unit": "项"},
        {"key": "warning_issues_total", "label": "需关注告警", "value": warning_issues_total, "unit": "项"},
        {"key": "peak_memory_percent", "label": "峰值内存", "value": peak_mem_pct, "unit": "%"},
        {"key": "peak_disk_percent", "label": "峰值磁盘", "value": peak_disk_pct, "unit": "%"},
        {"key": "peak_cpu_percent", "label": "峰值 CPU", "value": peak_cpu_pct, "unit": "%"},
        {"key": "monitored_assets_total", "label": "已纳管资产", "value": monitored_assets_total, "unit": "台"},
    ]

payload = redact_obj({
    "target": AGENT_LABEL,
    "cluster": fleet_cluster,
    "digest_kind": "health",
    "status": overall_status,
    "summary": overall_summary,
    "collected_at": NOW_DT.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "has_meaningful_activity": has_meaningful_activity,
    "applied_inputs": {
        "cpu_warn_pct": CPU_WARN,
        "mem_warn_pct": MEM_WARN,
        "disk_warn_pct": DISK_WARN,
        "gpu_warn_pct": GPU_WARN,
        "lookback_hours": LOOKBACK_HOURS,
        "include_security_runs": INCLUDE_SECURITY_RUNS,
        "include_offline_hosts": INCLUDE_OFFLINE_HOSTS,
    },
    "metrics": metrics,
    "checks": checks,
    "findings": findings[:20],
    "hot_resources": hot_resources_out,
    "abnormal_issues": abnormal_issues_out[:20],
    "health_highlights": health_highlights[:16],
    "coverage_gaps": coverage_gaps,
})

md_lines = [
    f"### 系统运维监控简报 · `{payload['cluster']}`",
    "",
    f"- **总览**：{payload['summary']}",
]
if payload["hot_resources"]:
    md_lines.append("")
    md_lines.append("**资源高水位热点**")
    for hr in payload["hot_resources"][:6]:
        md_lines.append(f"- `{hr['asset_name']}`（{hr['instance']}）：{hr['detail']}")
if matched_abnormal_runs:
    md_lines.append("")
    md_lines.append("**近期异常巡检**")
    for r in matched_abnormal_runs[:6]:
        md_lines.append(f"- [{r['category']}] {r['schedule_name']}：{r['concise']}")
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
### 系统运维监控简报 · \`${CLUSTER}\`

- **降级提示**：目标 Agent 缺少 \`python3\`，无法生成集群运维汇总。

\`\`\`json
{
  "target": "${TARGET_ESC}",
  "cluster": "${CLUSTER_ESC}",
  "digest_kind": "health",
  "status": "info",
  "summary": "${TARGET_ESC} 缺少 python3，系统运维监控存在采样盲区（不代表系统健康）",
  "collected_at": "${NOW_ISO}",
  "has_meaningful_activity": true,
  "metrics": [],
  "checks": [
    {
      "id": "health.runtime",
      "name": "采集运行时检查",
      "category": "observability",
      "status": "info",
      "signal_class": "coverage_gap",
      "value": "python3_missing",
      "detail": "目标 Agent 未安装 python3"
    }
  ],
  "findings": [],
  "hot_resources": [],
  "abnormal_issues": [],
  "health_highlights": [],
  "coverage_gaps": [
    {
      "module": "runtime",
      "reason": "目标主机缺少 python3",
      "impact": "无法解析集群运维快照，本次结果存在采样盲区（不代表系统健康）"
    }
  ]
}
\`\`\`
EOF
