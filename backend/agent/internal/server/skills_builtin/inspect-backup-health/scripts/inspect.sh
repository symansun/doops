#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  # shellcheck disable=SC2016
  printf '## 备份健康与 RPO 新鲜度巡检\n\n- **综合结论**：`warning` — 缺少 python3，无法执行备份扫描\n\n```json\n'
  printf '{"target":{"cluster":%s,"instance":%s},"status":"warning","summary":"缺少 python3，无法执行备份健康巡检","metrics":[],"checks":[{"id":"runtime.python3","name":"采集依赖","category":"runtime","status":"warning","value":"missing","detail":"未检测到 python3，备份目录未扫描"}],"findings":[]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  printf '```\n'
  exit 0
fi

python3 - <<'PY'
import gzip
import json
import os
import shutil
import subprocess
import tarfile
import time
import zipfile
from datetime import datetime, timezone

def clean_env_id(val):
    if not val:
        return None
    for ch in val:
        if not (ch.isalnum() or ch in "_.:@/-"):
            return None
    return val

cluster = clean_env_id(os.environ.get("DOOPS_TARGET_CLUSTER", ""))
instance = clean_env_id(os.environ.get("DOOPS_TARGET_INSTANCE", ""))

raw_dirs = os.environ.get("DOOPS_INPUT_BACKUP_DIRS", "").strip()
if raw_dirs:
    candidate_dirs = [d.strip() for d in raw_dirs.split(",") if d.strip()]
else:
    candidate_dirs = ["/var/backups", "/data/backups", "/opt/backups", "/backup"]

def parse_float(name, default):
    try:
        v = float(os.environ.get(name, "").strip())
        return v if v > 0 else default
    except Exception:
        return default

rpo_warn_h = parse_float("DOOPS_INPUT_RPO_WARN_HOURS", 26.0)
rpo_crit_h = parse_float("DOOPS_INPUT_RPO_CRIT_HOURS", 72.0)

BACKUP_EXTS = (".sql", ".sql.gz", ".dump", ".bak", ".tar", ".tar.gz", ".tgz", ".gz", ".zip", ".xz", ".bz2", ".rdb", ".aof", ".bson")
now = time.time()
existing_dirs = []
files = []

for root in candidate_dirs:
    if not os.path.isdir(root):
        continue
    existing_dirs.append(root)
    try:
        for dirpath, dirnames, filenames in os.walk(root):
            # Cap depth to 3 levels to stay bounded on large mounts
            rel = os.path.relpath(dirpath, root)
            depth = 0 if rel == "." else rel.count(os.sep) + 1
            if depth >= 3:
                dirnames[:] = []
            for fname in filenames:
                low = fname.lower()
                if not low.endswith(BACKUP_EXTS):
                    continue
                fpath = os.path.join(dirpath, fname)
                try:
                    st = os.stat(fpath)
                    if not os.path.isfile(fpath):
                        continue
                    files.append((st.st_mtime, st.st_size, fpath))
                except OSError:
                    continue
    except OSError:
        continue

checks = []
metrics = []
findings = []

if not files:
    detail = f"已检查目录：{', '.join(candidate_dirs)}；存在目录：{', '.join(existing_dirs) if existing_dirs else '无'}，未发现备份文件（如使用外部云备份请配置 DOOPS_INPUT_BACKUP_DIRS 或核查定时备份任务）"
    checks.append({
        "id": "backup.discovery",
        "name": "备份目录发现",
        "category": "backup",
        "status": "warning",
        "value": "未发现本地备份",
        "detail": detail,
    })
    findings.append({
        "severity": "warning",
        "title": "未发现本地备份文件",
        "asset": existing_dirs[0] if existing_dirs else candidate_dirs[0],
        "evidence": detail,
    })
else:
    files.sort(key=lambda x: x[0], reverse=True)
    latest_mtime, latest_size, latest_path = files[0]
    age_hours = max(0.0, (now - latest_mtime) / 3600.0)
    size_mb = round(latest_size / (1024.0 * 1024.0), 2)

    checks.append({
        "id": "backup.discovery",
        "name": "备份目录发现",
        "category": "backup",
        "status": "pass",
        "value": f"{len(files)} 个文件",
        "detail": f"扫描目录 {', '.join(existing_dirs)} 共发现 {len(files)} 个备份文件，最新文件：{latest_path}",
    })

    if age_hours >= rpo_crit_h:
        rpo_status = "critical"
    elif age_hours >= rpo_warn_h:
        rpo_status = "warning"
    else:
        rpo_status = "pass"
    checks.append({
        "id": "backup.rpo_freshness",
        "name": "最新备份 RPO 新鲜度",
        "category": "backup",
        "status": rpo_status,
        "value": f"{age_hours:.1f}h",
        "detail": f"最新备份 {latest_path} 修改于 {datetime.fromtimestamp(latest_mtime, timezone.utc).strftime('%Y-%m-%d %H:%M UTC')}（距今 {age_hours:.1f}h，告警阈值 {rpo_warn_h:.0f}h / 严重阈值 {rpo_crit_h:.0f}h）",
    })
    if rpo_status != "pass":
        findings.append({
            "severity": rpo_status,
            "title": f"最新备份已超过 RPO 阈值（{age_hours:.1f}h）",
            "asset": latest_path,
            "evidence": f"最新备份距今 {age_hours:.1f} 小时，请检查备份定时任务与磁盘空间",
        })

    if latest_size < 100:
        size_status = "critical"
        size_detail = f"最新备份 {latest_path} 仅 {latest_size} 字节，疑似空备份或导出中断"
        findings.append({
            "severity": "critical",
            "title": "最新备份文件异常偏小或为空",
            "asset": latest_path,
            "evidence": size_detail,
        })
    else:
        size_status = "pass"
        size_detail = f"最新备份 {latest_path} 大小 {size_mb:.2f} MB（{latest_size} bytes）"
    checks.append({
        "id": "backup.size_sanity",
        "name": "最新备份体积校验",
        "category": "backup",
        "status": size_status,
        "value": f"{size_mb:.2f} MB",
        "detail": size_detail,
    })

    # Fast header/archive integrity check (read-only, bounded)
    low_latest = latest_path.lower()
    int_status = "pass"
    int_val = "通过"
    int_detail = f"文件 {latest_path} 读取正常"
    try:
        if low_latest.endswith((".tar.gz", ".tgz", ".tar")):
            with tarfile.open(latest_path, "r:*") as tf:
                first = tf.next()
                int_detail = f"tar 归档头校验通过（首个条目：{first.name if first else '空归档'}）"
        elif low_latest.endswith(".gz"):
            with gzip.open(latest_path, "rb") as gf:
                head = gf.read(64)
                if not head:
                    int_status = "critical"
                    int_val = "空压缩流"
                    int_detail = f"gzip 文件 {latest_path} 解压首块为空"
                else:
                    int_detail = "gzip 归档头与首块解压校验通过"
        elif low_latest.endswith(".zip"):
            with zipfile.ZipFile(latest_path, "r") as zf:
                names = zf.namelist()
                int_detail = f"zip 目录校验通过（包含 {len(names)} 个条目）"
        else:
            with open(latest_path, "rb") as fp:
                fp.read(64)
            int_detail = "非压缩备份文件可读性校验通过"
    except Exception as exc:
        int_status = "critical"
        int_val = "归档损坏"
        int_detail = f"备份归档校验失败：{type(exc).__name__}: {str(exc)[:120]}"
        findings.append({
            "severity": "critical",
            "title": "最新备份归档校验损坏",
            "asset": latest_path,
            "evidence": int_detail,
        })

    checks.append({
        "id": "backup.integrity",
        "name": "归档完整性快速校验",
        "category": "backup",
        "status": int_status,
        "value": int_val,
        "detail": int_detail,
    })

    metrics.extend([
        {"key": "backup_age_hours", "label": "最新备份距今", "value": round(age_hours, 2), "unit": "h", "status": rpo_status},
        {"key": "backup_file_count", "label": "有效备份文件数", "value": len(files), "unit": "个", "status": "pass"},
        {"key": "backup_latest_size_mb", "label": "最新备份体积", "value": size_mb, "unit": "MB", "status": size_status},
    ])

# Optional Velero cluster backup check (only when velero CLI is present)
if shutil.which("velero"):
    try:
        proc = subprocess.run(["velero", "backup", "get", "-o", "json"], capture_output=True, text=True, timeout=10)
        if proc.returncode == 0 and proc.stdout.strip():
            data = json.loads(proc.stdout)
            items = data.get("items") or []
            if items:
                latest_v = sorted(items, key=lambda it: (it.get("status") or {}).get("completionTimestamp", ""), reverse=True)[0]
                v_name = (latest_v.get("metadata") or {}).get("name", "unknown")
                v_phase = (latest_v.get("status") or {}).get("phase", "Unknown")
                v_status = "pass" if v_phase == "Completed" else ("warning" if v_phase == "PartiallyFailed" else "critical")
                checks.append({
                    "id": "backup.velero",
                    "name": "Velero 集群备份",
                    "category": "backup",
                    "status": v_status,
                    "value": v_phase,
                    "detail": f"最近 Velero 备份 {v_name} 状态为 {v_phase}",
                })
                if v_status != "pass":
                    findings.append({
                        "severity": v_status,
                        "title": f"Velero 集群备份异常（{v_phase}）",
                        "asset": f"velero/{v_name}",
                        "evidence": f"最近 Velero 备份 {v_name} 状态为 {v_phase}",
                    })
    except Exception:
        pass

statuses = [c["status"] for c in checks]
if "critical" in statuses:
    overall = "critical"
elif "warning" in statuses:
    overall = "warning"
else:
    overall = "pass"

summary = (
    f"备份健康巡检完成：状态 {overall}，共 {len(checks)} 项检查"
    + (f"，最新备份距今 {metrics[0]['value']}h" if metrics else "，未发现本地备份文件")
)

payload = {
    "target": {"cluster": cluster, "instance": instance},
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "metrics": metrics,
    "checks": checks,
    "findings": findings,
}

print(f"## 备份健康与 RPO 新鲜度巡检\n\n- **综合结论**：`{overall}` — {summary}\n")
print("```json")
print(json.dumps(payload, ensure_ascii=False))
print("```")
PY
