#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

MISSING=""
if ! command -v kubectl >/dev/null 2>&1; then
  MISSING="kubectl"
fi
if ! command -v python3 >/dev/null 2>&1; then
  if [ -n "$MISSING" ]; then
    MISSING="$MISSING, python3"
  else
    MISSING="python3"
  fi
fi

if [ -n "$MISSING" ]; then
  printf '## Kubernetes 集群巡检\n\n- **采集盲区**：缺少依赖（%s），未直采集群\n\n' "$MISSING"
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少依赖（%s），未直采 Kubernetes 集群","metrics":[],"checks":[{"id":"k8s.client","name":"采集依赖","category":"availability","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未找到 %s，无法执行 kubectl 采集"}],"coverage_gaps":[{"module":"k8s.client","reason":"缺少 %s","impact":"无法直采 Kubernetes 集群"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")" "$MISSING" "$MISSING" "$MISSING"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import json
import os
import re
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone

K8S_CLOCK_WARN_SEC = 30.0
K8S_CLOCK_CRIT_SEC = 60.0
K8S_POD_REF_WARN_SEC = 10.0
K8S_POD_REF_CRIT_SEC = 30.0
K8S_NODE_DISK_WARN_PCT = 80.0
K8S_NODE_DISK_CRIT_PCT = 90.0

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
    json_text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    body = "\n".join(intro)
    print(body + ("\n\n" if body else "") + "```json\n" + json_text + "\n```")

def kget(args, timeout=15):
    try:
        req_timeout = max(5, min(10, int(timeout) - 3))
        r = subprocess.run(["kubectl", "--request-timeout=%ds" % req_timeout] + args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        out = (r.stdout or b"").decode("utf-8", errors="replace")
        err = (r.stderr or b"").decode("utf-8", errors="replace")
        if r.returncode != 0:
            return None, err.strip() or f"exit {r.returncode}"
        return json.loads(out), ""
    except Exception as e:
        return None, str(e)

def krun(args, timeout=25):
    """kubectl 文本子命令（top 只支持表格输出）；失败返回 (None, 原因)。"""
    try:
        r = subprocess.run(["kubectl", "--request-timeout=10s"] + args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        out = (r.stdout or b"").decode("utf-8", errors="replace")
        err = (r.stderr or b"").decode("utf-8", errors="replace")
        if r.returncode != 0:
            return None, err.strip() or "exit %d" % r.returncode
        return out, ""
    except Exception as e:
        return None, str(e)

def parse_cpu_millicores(tok):
    if tok is None:
        return None
    tok = str(tok).strip()
    if not tok:
        return None
    if tok.endswith("n"):
        return int(round(float(tok[:-1]) / 1e6))
    if tok.endswith("u"):
        return int(round(float(tok[:-1]) / 1e3))
    if tok.endswith("m"):
        return int(round(float(tok[:-1])))
    return int(round(float(tok) * 1000))

def parse_mem_bytes(tok):
    if tok is None:
        return None
    tok = str(tok).strip()
    if not tok:
        return None
    units = (("Ki", 1024), ("Mi", 1024 ** 2), ("Gi", 1024 ** 3), ("Ti", 1024 ** 4), ("K", 1000), ("M", 1000 ** 2), ("G", 1000 ** 3), ("T", 1000 ** 4))
    for suf, mult in units:
        if tok.endswith(suf):
            return int(round(float(tok[:-len(suf)]) * mult))
    return int(float(tok))

def parse_quantity(tok):
    if tok is None:
        return None
    tok = str(tok).strip()
    if not tok:
        return None
    if tok.endswith("m"):
        return int(round(float(tok[:-1])))
    for suffix, multiplier in (
        ("Ki", 1024), ("Mi", 1024 ** 2), ("Gi", 1024 ** 3), ("Ti", 1024 ** 4),
        ("K", 1000), ("M", 1000 ** 2), ("G", 1000 ** 3), ("T", 1000 ** 4),
    ):
        if tok.endswith(suffix):
            return int(round(float(tok[:-len(suffix)]) * multiplier))
    try:
        return int(float(tok))
    except ValueError:
        return None

def _detect_own_namespace():
    ns_path = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
    try:
        with open(ns_path, "r", encoding="utf-8", errors="replace") as f:
            val = f.read().strip()
            if val:
                return val
    except OSError:
        pass
    return os.environ.get("POD_NAMESPACE", "").strip()

def _input_namespace():
    """声明的可选用量命名空间输入（DOOPS_INPUT_NAMESPACE）；非法值不参与采集，回退到默认范围。"""
    raw = os.environ.get("DOOPS_INPUT_NAMESPACE", "").strip()
    if not raw or len(raw) > 63:
        return ""
    # 与 Gateway 侧命名空间校验一致的 DNS-1123 label；该值只作为 kubectl -n 的单个 argv 传递。
    if not re.match(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$", raw):
        return ""
    return raw

def collect_usage(scope_ns=None, pod_ns=None, nodes_readable=True, allowed_nodes=None):
    """metrics-server 实时用量（kubectl top）。返回 (nodes, pods_agg, reason)；reason 说明缺哪一步。

    scope_ns 表示工作负载限定在自身命名空间；nodes_readable 表示具备只读节点权限，
    allowed_nodes 在多租户节点只读模式下收窄到本命名空间实际所在的宿主节点。
    pod_ns 是声明的命名空间输入：只把 Pod 用量限定到该命名空间，节点用量照常采集。
    """
    pod_scope_ns = pod_ns or scope_ns
    nodes_use = []
    if nodes_readable:
        out, err = krun(["top", "nodes", "--no-headers"])
        if out is None:
            if not scope_ns:
                return [], None, "kubectl top nodes 失败：%s（metrics-server 未安装或当前身份无权限）" % err
        else:
            for line in out.splitlines():
                parts = line.split()
                if len(parts) < 4:
                    continue
                if allowed_nodes is not None and parts[0] not in allowed_nodes:
                    continue
                try:
                    nodes_use.append({
                        "node": parts[0],
                        "cpu_millicores": parse_cpu_millicores(parts[1]),
                        "cpu_percent": float(parts[2].rstrip("%")) if len(parts) > 2 else None,
                        "memory_bytes": parse_mem_bytes(parts[3]),
                        "memory_percent": float(parts[4].rstrip("%")) if len(parts) > 4 else None,
                    })
                except ValueError:
                    continue
            if not nodes_use and not scope_ns:
                return [], None, "kubectl top nodes 输出无法解析（metrics-server 返回格式异常）"
    if pod_scope_ns:
        pout, perr = krun(["top", "pods", "-n", pod_scope_ns, "--no-headers"])
        if pout is None:
            return nodes_use, None, "kubectl top pods -n %s 失败：%s（metrics-server 未安装或当前身份无权限）" % (pod_scope_ns, perr)
    else:
        pout, perr = krun(["top", "pods", "-A", "--no-headers"])
        if pout is None:
            return nodes_use, None, "kubectl top pods 失败：%s（节点用量已采集，Pod 用量缺失）" % perr
    agg = {"with_usage": 0, "cpu_millicores": 0, "memory_bytes": 0, "pods": [], "namespace_usage": []}
    pod_rows = []
    namespace_rows = {}
    for line in pout.splitlines():
        parts = line.split()
        if pod_scope_ns:
            if len(parts) < 3:
                continue
            ns, pod_name, cpu_tok, mem_tok = pod_scope_ns, parts[0], parts[1], parts[2]
        else:
            if len(parts) < 4:
                continue
            ns, pod_name, cpu_tok, mem_tok = parts[0], parts[1], parts[2], parts[3]
        try:
            cpu_m = parse_cpu_millicores(cpu_tok)
            mem_b = parse_mem_bytes(mem_tok)
            agg["cpu_millicores"] += cpu_m
            agg["memory_bytes"] += mem_b
            agg["with_usage"] += 1
            pod_rows.append({
                "namespace": ns,
                "pod": pod_name,
                "cpu_millicores": cpu_m,
                "memory_bytes": mem_b,
            })
            row = namespace_rows.setdefault(ns, {"namespace": ns, "cpu_millicores": 0, "memory_bytes": 0, "pod_count": 0})
            row["cpu_millicores"] += cpu_m
            row["memory_bytes"] += mem_b
            row["pod_count"] += 1
        except ValueError:
            continue
    pod_rows.sort(key=lambda r: (r["cpu_millicores"], r["memory_bytes"]), reverse=True)
    agg["pods"] = pod_rows
    agg["namespace_usage"] = sorted(
        namespace_rows.values(),
        key=lambda r: (r["cpu_millicores"], r["memory_bytes"]),
        reverse=True,
    )
    return nodes_use, agg, ""

def _parse_rfc3339_epoch(raw):
    if not raw:
        return None
    s = str(raw).strip()
    m = re.match(r"^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$", s)
    if not m:
        return None
    base, frac, tz = m.group(1), m.group(2) or "0", m.group(3)
    frac = (frac + "000000")[:6]
    dt = datetime.strptime("%s.%s" % (base, frac), "%Y-%m-%dT%H:%M:%S.%f")
    offset_sec = 0
    if tz != "Z":
        sign = 1 if tz[0] == "+" else -1
        hh, mm = int(tz[1:3]), int(tz[4:6])
        offset_sec = sign * (hh * 3600 + mm * 60)
    return dt.replace(tzinfo=timezone.utc).timestamp() - offset_sec

def collect_node_clock_skew(ready_node_names, scoped_only):
    ref_epoch = None
    ref_raw = (os.environ.get("DOOPS_INPUT_REF_EPOCH_MS") or "").strip()
    if ref_raw.isdigit():
        ref_epoch = int(ref_raw) / 1000.0

    if scoped_only:
        if ref_epoch is None:
            return [], None, "pass", False, "", "命名空间受限视图未提供参考 UTC 输入，跳过节点时钟漂移检测"
        delta = round(time.time() - ref_epoch, 1)
        abs_d = abs(delta)
        st = "critical" if abs_d >= K8S_POD_REF_CRIT_SEC else ("warning" if abs_d >= K8S_POD_REF_WARN_SEC else "pass")
        return [], abs_d, st, st != "pass", "", "Pod 本地时钟相对传入参考 UTC 偏差 %+.1fs" % delta

    if ready_node_names is not None and not ready_node_names:
        return [], None, "pass", False, "", "当前无 Ready 节点，跳过节点时钟漂移比对"

    leases_doc, leases_err = kget(["get", "leases", "-n", "kube-node-lease", "-o", "json"])
    if leases_doc is None:
        return [], None, "info", False, leases_err, "kube-node-lease 读取受限，未检测节点时钟漂移（%s）" % (leases_err or "unavailable")

    entries = []
    for item in (leases_doc.get("items") or []):
        meta = item.get("metadata") or {}
        node_name = meta.get("name", "")
        if not node_name or (ready_node_names is not None and node_name not in ready_node_names):
            continue
        spec = item.get("spec") or {}
        renew_raw = spec.get("renewTime") or spec.get("acquireTime") or ""
        epoch = _parse_rfc3339_epoch(renew_raw)
        if epoch is not None:
            entries.append({"node": node_name, "renew_time": renew_raw, "epoch": epoch})

    if not entries:
        return [], None, "pass", False, "", "未发现可比对的 Ready 节点 Lease renewTime"

    sorted_epochs = sorted(e["epoch"] for e in entries)
    mid = len(sorted_epochs) // 2
    if len(sorted_epochs) % 2 == 1:
        median_epoch = sorted_epochs[mid]
    else:
        median_epoch = (sorted_epochs[mid - 1] + sorted_epochs[mid]) / 2.0
    peer_spread = round(sorted_epochs[-1] - sorted_epochs[0], 1) if len(sorted_epochs) >= 2 else 0.0

    rows = []
    for e in entries:
        peer_skew = round(e["epoch"] - median_epoch, 1)
        ref_skew = round(e["epoch"] - ref_epoch, 1) if ref_epoch is not None else None
        skew = ref_skew if ref_skew is not None else peer_skew
        if ref_skew is not None and abs(ref_skew) < K8S_CLOCK_WARN_SEC and abs(peer_skew) >= K8S_CLOCK_WARN_SEC:
            skew = peer_skew
        abs_s = abs(skew)
        st = "critical" if abs_s >= K8S_CLOCK_CRIT_SEC else ("warning" if abs_s >= K8S_CLOCK_WARN_SEC else "pass")
        rows.append({
            "node": e["node"],
            "renew_time": e["renew_time"],
            "skew_seconds": skew,
            "peer_skew_seconds": peer_skew,
            "status": st,
        })
    rows.sort(key=lambda r: (-abs(r["skew_seconds"]), r["node"]))
    max_row_abs = round(max(abs(r["skew_seconds"]) for r in rows), 1)
    max_abs_skew = round(max(max_row_abs, peer_spread), 1) if ref_epoch is None else max_row_abs
    drifted = [r for r in rows if r["status"] != "pass"]
    if drifted:
        clock_st = "critical" if any(r["status"] == "critical" for r in drifted) or (ref_epoch is None and peer_spread >= K8S_CLOCK_CRIT_SEC) else "warning"
    elif ref_epoch is None and peer_spread >= K8S_CLOCK_WARN_SEC:
        clock_st = "critical" if peer_spread >= K8S_CLOCK_CRIT_SEC else "warning"
    else:
        clock_st = "pass"
    if clock_st != "pass":
        briefs = ", ".join("%s(%+.1fs)" % (r["node"], r["skew_seconds"]) for r in (drifted or rows))
        if ref_epoch is not None:
            detail = "检测到 %d 个节点时钟漂移（最大 %.1fs，相对传入参考 UTC）：%s" % (len(drifted), max_abs_skew, briefs)
        else:
            other_side = [r["node"] for r in rows if r["status"] == "pass"]
            other_note = ("；另一侧节点：%s" % ", ".join(other_side)) if other_side else ""
            detail = "检测到集群节点间时钟漂移（最大差值 %.1fs，相对集群中位时钟）：%s%s" % (max_abs_skew, briefs, other_note)
    else:
        detail = "%d 个 Ready 节点时钟同步正常（节点间最大差值 %.1fs）" % (len(rows), max_abs_skew)
    return rows, max_abs_skew, clock_st, clock_st != "pass", "", detail

def _parse_kubelet_fs(fs_obj):
    """解析 kubelet /stats/summary 中的文件系统用量。

    优先使用 capacityBytes - availableBytes 作为真实已用空间：containerd/kubelet 的
    imageFs.usedBytes 仅统计容器镜像层，而 capacityBytes - availableBytes 与宿主机 df 一致，
    能真实反映本地卷、日志与容器写入导致的磁盘水位。
    """
    if not isinstance(fs_obj, dict):
        return None
    cap = fs_obj.get("capacityBytes")
    avail = fs_obj.get("availableBytes")
    used = fs_obj.get("usedBytes")
    if not isinstance(cap, (int, float)) or cap <= 0:
        return None
    cap_b = int(cap)
    if isinstance(avail, (int, float)) and avail >= 0:
        avail_b = min(cap_b, int(avail))
        used_b = max(0, cap_b - avail_b)
    elif isinstance(used, (int, float)) and used >= 0:
        used_b = min(cap_b, int(used))
        avail_b = max(0, cap_b - used_b)
    else:
        return None
    pct = round(used_b * 100.0 / cap_b, 1)
    inode_pct = None
    inodes_total = fs_obj.get("inodes")
    inodes_free = fs_obj.get("inodesFree")
    inodes_used = fs_obj.get("inodesUsed")
    if isinstance(inodes_total, (int, float)) and inodes_total > 0:
        if isinstance(inodes_free, (int, float)) and inodes_free >= 0:
            inode_pct = round(max(0.0, float(inodes_total) - float(inodes_free)) * 100.0 / float(inodes_total), 1)
        elif isinstance(inodes_used, (int, float)) and inodes_used >= 0:
            inode_pct = round(min(float(inodes_total), float(inodes_used)) * 100.0 / float(inodes_total), 1)
    return {
        "capacity_bytes": cap_b,
        "used_bytes": used_b,
        "available_bytes": avail_b,
        "used_percent": pct,
        "inode_percent": inode_pct,
    }


def _fetch_one_node_disk_summary(node_name):
    doc, err = kget(["get", "--raw", "/api/v1/nodes/%s/proxy/stats/summary" % node_name], timeout=12)
    if doc is None:
        return node_name, None, err or "stats/summary 不可达"
    if not isinstance(doc, dict) or not isinstance(doc.get("node"), dict):
        return node_name, None, "stats/summary 返回结构不含 node 字段"
    node_obj = doc["node"]
    root_fs = _parse_kubelet_fs(node_obj.get("fs"))
    image_fs = _parse_kubelet_fs((node_obj.get("runtime") or {}).get("imageFs"))
    if root_fs is None and image_fs is None:
        return node_name, None, "stats/summary 缺少 fs / imageFs 容量字段"
    candidates = []
    if root_fs is not None:
        candidates.append(("rootfs", root_fs))
    if image_fs is not None:
        candidates.append(("imagefs", image_fs))
    dom_kind, dom_fs = max(candidates, key=lambda kv: (kv[1]["used_percent"], kv[1]["capacity_bytes"]))
    inode_vals = [fs["inode_percent"] for _, fs in candidates if fs.get("inode_percent") is not None]
    return node_name, {
        "root_fs": root_fs,
        "image_fs": image_fs,
        "root_fs_percent": root_fs["used_percent"] if root_fs else None,
        "image_fs_percent": image_fs["used_percent"] if image_fs else None,
        "disk_max_percent": dom_fs["used_percent"],
        "disk_used_bytes": dom_fs["used_bytes"],
        "disk_capacity_bytes": dom_fs["capacity_bytes"],
        "disk_available_bytes": dom_fs["available_bytes"],
        "inode_max_percent": max(inode_vals) if inode_vals else None,
        "dominant_fs": dom_kind,
    }, ""


def collect_node_disk_summary(ready_node_names):
    """通过 Kubernetes kubelet Summary API 并发采集全部 Ready 节点的本地磁盘（rootFs + imageFs）。"""
    names = sorted(n for n in (ready_node_names or []) if n)
    if not names:
        return {}, {}
    disk_by_node = {}
    errors_by_node = {}
    max_workers = min(8, len(names))
    with ThreadPoolExecutor(max_workers=max_workers) as pool:
        futs = [pool.submit(_fetch_one_node_disk_summary, name) for name in names]
        for fut in as_completed(futs):
            try:
                node_name, info, err = fut.result()
            except Exception as e:
                errors_by_node["unknown"] = str(e)
                continue
            if info is not None:
                disk_by_node[node_name] = info
            else:
                errors_by_node[node_name] = err or "unavailable"
    return disk_by_node, errors_by_node


namespace_scoped = False
sa_ns = ""
scope_args = ["-A"]
nodes_doc, err = kget(["get", "nodes", "-o", "json"])
nodes_readable = nodes_doc is not None
namespaces_doc, namespaces_err = None, ""
pods_doc, pods_err = None, ""
namespace_count = 0
if nodes_doc is None and "forbidden" in err.lower():
    cand_ns = _detect_own_namespace()
    if cand_ns:
        scoped_pods_doc, scoped_pods_err = kget(["get", "pods", "-n", cand_ns, "-o", "json"])
        if scoped_pods_doc is not None:
            namespace_scoped = True
            sa_ns = cand_ns
            scope_args = ["-n", sa_ns]
            pods_doc, pods_err = scoped_pods_doc, scoped_pods_err
            namespace_count = 1

if nodes_doc is None and not namespace_scoped:
    safe_err = re.sub(r"://[^/@\s]*@", "://***@", str(err or ""))
    payload = {
        "target": _target_identity(),
        "status": "critical",
        "summary": f"无法连接 Kubernetes API：{safe_err}",
        "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        # API 不可达时拿不到任何真实数值：不输出指标，避免趋势曲线把「采不到」画成「节点数降为 0」。
        "metrics": [],
        "checks": [{"id": "k8s.apiserver", "name": "Kubernetes API 连通性", "category": "availability", "status": "critical", "signal_class": "incident", "value": "unreachable", "detail": safe_err}],
        "coverage_gaps": [],
    }
    finish(payload)
    emit(["## Kubernetes 集群巡检", "", "- 无法连接集群 API：`%s`" % safe_err], payload)
    raise SystemExit(0)

if nodes_readable:
    namespaces_doc, namespaces_err = kget(["get", "namespaces", "-o", "json"])
    pods_doc, pods_err = kget(["get", "pods", "-A", "-o", "json"])
    if pods_doc is None and "forbidden" in (pods_err or "").lower():
        # 多租户最小只读节点权限场景：已授予 nodes + nodes/proxy 只读但工作负载仍隔离在本命名空间。
        cand_ns = _detect_own_namespace()
        if cand_ns:
            scoped_pods_doc, scoped_pods_err = kget(["get", "pods", "-n", cand_ns, "-o", "json"])
            if scoped_pods_doc is not None:
                namespace_scoped = True
                sa_ns = cand_ns
                scope_args = ["-n", sa_ns]
                pods_doc, pods_err = scoped_pods_doc, scoped_pods_err
                namespaces_doc, namespaces_err = None, ""
                namespace_count = 1
    if not namespace_scoped:
        namespace_count = len((namespaces_doc or {}).get("items") or [])

pods = (pods_doc or {}).get("items") or []
hosted_nodes = sorted({
    ((p.get("spec") or {}).get("nodeName") or "").strip()
    for p in pods
    if ((p.get("spec") or {}).get("nodeName") or "").strip()
})

all_nodes = (nodes_doc or {}).get("items") or []
if nodes_readable and namespace_scoped:
    # 命名空间受限 + 只读节点权限模式下，仅纳管本命名空间 Pod 实际驻留的宿主节点，避免跨租户噪声。
    hosted_set = set(hosted_nodes)
    if hosted_set:
        nodes = [n for n in all_nodes if ((n.get("metadata") or {}).get("name") or "") in hosted_set]
    else:
        own_node = (os.environ.get("NODE_NAME") or os.environ.get("K8S_NODE_NAME") or "").strip()
        nodes = [n for n in all_nodes if own_node and ((n.get("metadata") or {}).get("name") or "") == own_node]
else:
    nodes = all_nodes

not_ready_nodes = []
ready_nodes = set()
pressured_nodes = []
node_capacity_cpu = 0
node_capacity_memory = 0
node_capacity_pods = 0
node_capacity_complete = bool(nodes_readable and nodes)
node_meta_rows = []
for n in nodes:
    meta = n.get("metadata") or {}
    spec = n.get("spec") or {}
    status_obj = n.get("status") or {}
    name = meta.get("name", "")
    conds = {c.get("type"): c.get("status") for c in (status_obj.get("conditions") or [])}
    is_ready = conds.get("Ready") == "True"
    if not is_ready:
        not_ready_nodes.append(name)
    elif name:
        ready_nodes.add(name)
    active_pressures = [key for key in ("MemoryPressure", "DiskPressure", "PIDPressure") if conds.get(key) == "True"]
    if active_pressures:
        pressured_nodes.append(name)
    alloc = status_obj.get("allocatable") or {}
    cpu = parse_cpu_millicores(alloc.get("cpu"))
    memory = parse_mem_bytes(alloc.get("memory"))
    pod_capacity = parse_quantity(alloc.get("pods"))
    if cpu is None or memory is None or pod_capacity is None:
        node_capacity_complete = False
    else:
        node_capacity_cpu += cpu
        node_capacity_memory += memory
        node_capacity_pods += pod_capacity
    internal_ip = ""
    for addr in (status_obj.get("addresses") or []):
        if addr.get("type") == "InternalIP" and addr.get("address"):
            internal_ip = str(addr.get("address")).strip()
            break
    labels = meta.get("labels") or {}
    roles = sorted({
        k.split("node-role.kubernetes.io/", 1)[1]
        for k in labels.keys()
        if isinstance(k, str) and k.startswith("node-role.kubernetes.io/") and k.split("node-role.kubernetes.io/", 1)[1]
    })
    node_info = status_obj.get("nodeInfo") or {}
    node_meta_rows.append({
        "name": name,
        "ip": internal_ip,
        "roles": roles,
        "ready": is_ready,
        "schedulable": not bool(spec.get("unschedulable")),
        "pressures": active_pressures,
        "kubelet_version": str(node_info.get("kubeletVersion") or ""),
        "os_image": str(node_info.get("osImage") or ""),
        "cpu_allocatable_millicores": cpu,
        "memory_allocatable_bytes": memory,
    })

bad_pods = []
pending_pods = 0
failed_pods = 0
pod_restart_total = 0
for p in pods:
    meta = p.get("metadata") or {}
    st = p.get("status") or {}
    phase = st.get("phase", "")
    restarts = sum(int(cs.get("restartCount") or 0) for cs in (st.get("containerStatuses") or []))
    pod_restart_total += restarts
    if phase == "Pending":
        pending_pods += 1
    elif phase == "Failed":
        failed_pods += 1
    reason = ""
    for cs in (st.get("containerStatuses") or []):
        w = (cs.get("state") or {}).get("waiting") or {}
        if w.get("reason"):
            reason = w.get("reason")
            break
        last_term = (cs.get("lastState") or {}).get("terminated") or {}
        if last_term.get("reason") == "OOMKilled" and int(cs.get("restartCount") or 0) > 0:
            reason = "OOMKilled"
            break
    if phase not in ("Running", "Succeeded") or restarts >= 5 or reason in ("CrashLoopBackOff", "OOMKilled", "ImagePullBackOff", "ErrImagePull"):
        bad_pods.append({"namespace": meta.get("namespace", ""), "pod": meta.get("name", ""), "phase": phase, "restarts": restarts, "reason": reason or phase, "status": "critical" if reason in ("CrashLoopBackOff", "OOMKilled") else "warning"})

wl_doc, wl_err = kget(["get", "deployments,statefulsets,daemonsets"] + scope_args + ["-o", "json"])
workloads = ((wl_doc or {}).get("items") or [])

def controller_inventory_row(w):
    meta = w.get("metadata") or {}
    spec = w.get("spec") or {}
    raw_status = w.get("status")
    status = raw_status if isinstance(raw_status, dict) else {}
    status_present = isinstance(raw_status, dict)
    kind = w.get("kind", "")

    def status_count(key):
        value = status.get(key)
        if value is not None:
            return value
        return 0 if status_present else None

    if kind == "DaemonSet":
        desired = status_count("desiredNumberScheduled")
        ready = status_count("numberReady")
        available = status.get("numberAvailable")
        updated = status_count("updatedNumberScheduled")
    else:
        desired = spec.get("replicas")
        if desired is None:
            desired = 1
        ready = status_count("readyReplicas")
        available = status.get("availableReplicas")
        updated = status_count("updatedReplicas")
    values = (desired, ready, updated)
    known = status_present and all(isinstance(value, (int, float)) for value in values)
    if desired == 0 and ready in (None, 0):
        health = "scaled-to-zero"
    elif not known:
        health = "unknown"
    elif ready < desired or (available is not None and available < desired):
        health = "warning"
    else:
        health = "healthy"
    return {
        "kind": kind,
        "namespace": meta.get("namespace", ""),
        "name": meta.get("name", ""),
        "desired": desired,
        "ready": ready,
        "available": available,
        "updated": updated,
        "status": health,
    }

workload_inventory = [controller_inventory_row(w) for w in workloads]
unready_wl = [
    {
        "kind": row["kind"],
        "namespace": row["namespace"],
        "name": row["name"],
        "ready": f'{row["ready"]}/{row["desired"]}',
        "status": "warning",
    }
    for row in workload_inventory
    if row["status"] == "warning"
]

pvc_doc, pvc_err = kget(["get", "pvc"] + scope_args + ["-o", "json"])
pvcs = ((pvc_doc or {}).get("items") or [])
unbound_pvcs = [f"{(x.get('metadata') or {}).get('namespace','')}/{(x.get('metadata') or {}).get('name','')}" for x in pvcs if (x.get("status") or {}).get("phase") != "Bound"]

ev_doc, ev_err = kget(["get", "events"] + scope_args + ["--field-selector", "type=Warning", "-o", "json"])
warn_events = len((ev_doc or {}).get("items") or [])

workload_extra_doc, workload_extra_err = kget(["get", "jobs,cronjobs"] + scope_args + ["-o", "json"])
workload_extra = (workload_extra_doc or {}).get("items") or []
services_doc, services_err = kget(["get", "services"] + scope_args + ["-o", "json"])
services = (services_doc or {}).get("items") or []
ingresses_doc, ingresses_err = kget(["get", "ingresses"] + scope_args + ["-o", "json"])
ingresses = (ingresses_doc or {}).get("items") or []
collection_errors = []
for resource, error in (
    ("Namespace", namespaces_err), ("Pod", pods_err), ("Controller", wl_err),
    ("PVC", pvc_err), ("Warning 事件", ev_err), ("Job/CronJob", workload_extra_err),
    ("Service", services_err), ("Ingress", ingresses_err),
):
    if error:
        collection_errors.append({"resource": resource, "detail": error})
extra_workload_counts = {}
for item in workload_extra:
    kind = item.get("kind", "")
    extra_workload_counts[kind] = extra_workload_counts.get(kind, 0) + 1

def batch_inventory_row(item):
    meta = item.get("metadata") or {}
    spec = item.get("spec") or {}
    status = item.get("status") or {}
    kind = item.get("kind", "")
    if kind == "Job":
        desired = spec.get("completions")
        ready = status.get("succeeded")
        available = status.get("active")
        updated = None
        if status.get("failed"):
            health = "failed"
        elif status.get("active"):
            health = "running"
        elif desired is not None and ready == desired:
            health = "healthy"
        elif status:
            health = "warning"
        else:
            health = "unknown"
    else:
        desired = None
        ready = None
        available = len(status.get("active") or [])
        updated = None
        if spec.get("suspend"):
            health = "suspended"
        elif status.get("lastScheduleTime"):
            health = "running" if available else "healthy"
        else:
            health = "unknown"
    return {
        "kind": kind,
        "namespace": meta.get("namespace", ""),
        "name": meta.get("name", ""),
        "desired": desired,
        "ready": ready,
        "available": available,
        "updated": updated,
        "status": health,
    }

batch_inventory = [batch_inventory_row(item) for item in workload_extra]

node_st = "critical" if not_ready_nodes else ("warning" if pressured_nodes else "pass")
pod_st = "critical" if any(x["status"] == "critical" for x in bad_pods) else ("warning" if bad_pods else "pass")
wl_st = "warning" if unready_wl else "pass"
pvc_st = "warning" if unbound_pvcs else "pass"
node_clock_rows, max_clock_skew_sec, clock_st, clock_drift_detected, _, clock_detail = collect_node_clock_skew(ready_nodes if nodes_readable else None, namespace_scoped)

# 节点本地磁盘（rootFs + imageFs）：通过 kubelet /stats/summary 并发直采全部 Ready 节点，无需 DaemonSet。
node_disk_map, node_disk_errors = collect_node_disk_summary(ready_nodes) if (nodes_readable and ready_nodes) else ({}, {})
peak_disk_node = ""
peak_disk_pct = None
max_inode_pct = None
disk_threshold_st = "pass"
disk_check_st = "pass"
if node_disk_map:
    peak_disk_node, peak_disk_info = max(
        node_disk_map.items(),
        key=lambda kv: (kv[1]["disk_max_percent"], kv[1]["disk_used_bytes"], kv[0]),
    )
    peak_disk_pct = peak_disk_info["disk_max_percent"]
    inode_candidates = [v["inode_max_percent"] for v in node_disk_map.values() if v.get("inode_max_percent") is not None]
    if inode_candidates:
        max_inode_pct = max(inode_candidates)
    if peak_disk_pct >= K8S_NODE_DISK_CRIT_PCT or (max_inode_pct is not None and max_inode_pct >= K8S_NODE_DISK_CRIT_PCT):
        disk_threshold_st = "critical"
    elif peak_disk_pct >= K8S_NODE_DISK_WARN_PCT or (max_inode_pct is not None and max_inode_pct >= K8S_NODE_DISK_WARN_PCT):
        disk_threshold_st = "warning"
    disk_check_st = disk_threshold_st
    if node_disk_errors and disk_check_st == "pass":
        disk_check_st = "warning"

multi_node_blindspot = (not nodes_readable) and len(hosted_nodes) > 1

# metrics-server 实时用量（k8s.metrics）：不可用时只记 check 原因，不改集群健康结论
# NAMESPACE 输入只收窄 Pod 用量；未提供时沿用既有范围（全集群或受限 RBAC 的自身命名空间）。
input_namespace = _input_namespace()
usage_pod_ns = input_namespace or (sa_ns if namespace_scoped else "")
scoped_node_names = {nm["name"] for nm in node_meta_rows} if (namespace_scoped and nodes_readable) else None
usage_nodes, usage_pods, usage_err = collect_usage(
    sa_ns if namespace_scoped else None,
    input_namespace or None,
    nodes_readable=nodes_readable,
    allowed_nodes=scoped_node_names,
)
bad_pod_keys = {(x.get("namespace", ""), x.get("pod", "")) for x in bad_pods}
namespace_status = {}
for pod in pods:
    meta = pod.get("metadata") or {}
    namespace = meta.get("namespace", "")
    state = namespace_status.setdefault(namespace, {"namespace": namespace, "pod_count": 0, "abnormal_pod_count": 0, "restart_count": 0})
    state["pod_count"] += 1
    restarts = sum(int(cs.get("restartCount") or 0) for cs in (pod.get("status") or {}).get("containerStatuses") or [])
    state["restart_count"] += restarts
    if (namespace, meta.get("name", "")) in bad_pod_keys:
        state["abnormal_pod_count"] += 1
namespace_usage = []
if usage_pods and usage_pods.get("namespace_usage"):
    for row in usage_pods["namespace_usage"]:
        merged = dict(row)
        merged.update(namespace_status.get(row["namespace"], {}))
        namespace_usage.append(merged)
    if not usage_pod_ns:
        seen_namespaces = {row["namespace"] for row in namespace_usage}
        for namespace, state in namespace_status.items():
            if namespace not in seen_namespaces:
                namespace_usage.append({**state, "cpu_millicores": None, "memory_bytes": None, "usage_status": "warning"})
else:
    for state in namespace_status.values():
        namespace_usage.append({**state, "cpu_millicores": None, "memory_bytes": None, "usage_status": "warning" if usage_err else "pass"})
for row in namespace_usage:
    row.setdefault("usage_status", "pass" if not usage_err else "warning")
    if node_capacity_complete and node_capacity_cpu > 0 and row.get("cpu_millicores") is not None:
        row["cpu_percent_of_allocatable"] = round(row["cpu_millicores"] / node_capacity_cpu * 100, 1)
    if node_capacity_complete and node_capacity_memory > 0 and row.get("memory_bytes") is not None:
        row["memory_percent_of_allocatable"] = round(row["memory_bytes"] / node_capacity_memory * 100, 1)
namespace_usage.sort(key=lambda x: (x.get("cpu_millicores") or 0, x.get("memory_bytes") or 0, x.get("pod_count") or 0), reverse=True)

SYSTEM_NAMESPACES = {
    "kube-system", "kube-public", "kube-node-lease", "default",
    "cert-manager", "logging", "monitoring", "ingress-nginx", "istio-system",
    "velero", "velero-system", "longhorn-system", "metallb-system", "rook-ceph",
    "kubevirt", "cdi", "dns-system", "cloudmonitor", "caas-system", "caas-terminal",
    "middleware-operator", "harbor-system", "heimdallr-system", "iris-system",
    "mystra-system", "sisyphus-system", "stellaris-system",
    "stellaris-workspace-cluster", "vela-system", "calico-system",
    "tigera-operator", "cilium-system", "cattle-system", "kubesphere-system",
}

def _is_system_namespace(name):
    n = (name or "").strip().lower()
    return (
        n in SYSTEM_NAMESPACES
        or n.startswith("kube-")
        or n.endswith("-system")
        or n.startswith("cloudservice-")
    )

# 节点全景清单（融合容量、状态、调度开关、运行 Pod 数、metrics-server 实时用量与 kubelet 本地磁盘）
pods_by_node = {}
for p in pods:
    node_name = ((p.get("spec") or {}).get("nodeName") or "").strip()
    if node_name:
        pods_by_node[node_name] = pods_by_node.get(node_name, 0) + 1
usage_node_map = {n.get("node"): n for n in (usage_nodes or []) if n.get("node")}
node_inventory = []
for nm in node_meta_rows:
    un = usage_node_map.get(nm["name"]) or {}
    dn = node_disk_map.get(nm["name"]) or {}
    row = dict(nm)
    row["pod_count"] = pods_by_node.get(nm["name"], 0)
    row["cpu_millicores"] = un.get("cpu_millicores")
    row["cpu_percent"] = un.get("cpu_percent")
    row["memory_bytes"] = un.get("memory_bytes")
    row["memory_percent"] = un.get("memory_percent")
    row["root_fs_percent"] = dn.get("root_fs_percent")
    row["image_fs_percent"] = dn.get("image_fs_percent")
    row["disk_max_percent"] = dn.get("disk_max_percent")
    row["disk_used_bytes"] = dn.get("disk_used_bytes")
    row["disk_capacity_bytes"] = dn.get("disk_capacity_bytes")
    row["inode_max_percent"] = dn.get("inode_max_percent")
    node_inventory.append(row)
node_inventory.sort(
    key=lambda r: (
        0 if not r.get("ready") else 1,
        -(r["disk_max_percent"] if r.get("disk_max_percent") is not None else -1.0),
        -(r["memory_percent"] if r.get("memory_percent") is not None else -1.0),
        r.get("name") or "",
    )
)

# 命名空间（项目）全景清单：覆盖全量命名空间（含 0 Pod 空置），按项目维度汇总工作负载、Pod、用量、Service、Ingress 域名与 PVC
ns_inv_map = {}
def _ensure_ns(name, phase="Active"):
    if not name:
        return None
    if name not in ns_inv_map:
        ns_inv_map[name] = {
            "namespace": name,
            "phase": phase or "Active",
            "deployments": 0,
            "statefulsets": 0,
            "daemonsets": 0,
            "jobs": 0,
            "cronjobs": 0,
            "unready_workloads": 0,
            "pod_count": 0,
            "ready_pod_count": 0,
            "abnormal_pod_count": 0,
            "critical_pod_count": 0,
            "restart_count": 0,
            "service_count": 0,
            "ingress_count": 0,
            "ingress_hosts": set(),
            "pvc_count": 0,
            "unbound_pvc_count": 0,
            "cpu_millicores": None,
            "memory_bytes": None,
            "cpu_percent_of_allocatable": None,
            "memory_percent_of_allocatable": None,
            "has_doops_agent": False,
        }
    elif phase:
        ns_inv_map[name]["phase"] = phase
    return ns_inv_map[name]

if namespace_scoped and sa_ns:
    _ensure_ns(sa_ns, "Active")
for ns_obj in ((namespaces_doc or {}).get("items") or []):
    nmeta = ns_obj.get("metadata") or {}
    nstatus = ns_obj.get("status") or {}
    _ensure_ns(nmeta.get("name", ""), nstatus.get("phase") or "Active")

bad_pod_status_map = {(x.get("namespace", ""), x.get("pod", "")): x.get("status", "warning") for x in bad_pods}
for p in pods:
    pmeta = p.get("metadata") or {}
    pst = p.get("status") or {}
    pns = pmeta.get("namespace", "")
    pname = pmeta.get("name", "")
    entry = _ensure_ns(pns)
    if entry is None:
        continue
    entry["pod_count"] += 1
    phase = pst.get("phase", "")
    cstatuses = pst.get("containerStatuses") or []
    is_pod_ready = (phase == "Running" and (not cstatuses or all(bool(cs.get("ready")) for cs in cstatuses))) or phase == "Succeeded"
    if is_pod_ready:
        entry["ready_pod_count"] += 1
    restarts = sum(int(cs.get("restartCount") or 0) for cs in cstatuses)
    entry["restart_count"] += restarts
    bad_st = bad_pod_status_map.get((pns, pname))
    if bad_st:
        entry["abnormal_pod_count"] += 1
        if bad_st == "critical":
            entry["critical_pod_count"] += 1
    if "doops-agent" in pname:
        entry["has_doops_agent"] = True

for w in workload_inventory:
    entry = _ensure_ns(w.get("namespace", ""))
    if entry is None:
        continue
    wk = w.get("kind", "")
    if wk == "Deployment":
        entry["deployments"] += 1
    elif wk == "StatefulSet":
        entry["statefulsets"] += 1
    elif wk == "DaemonSet":
        entry["daemonsets"] += 1
    if w.get("status") == "warning":
        entry["unready_workloads"] += 1

for b in batch_inventory:
    entry = _ensure_ns(b.get("namespace", ""))
    if entry is None:
        continue
    bk = b.get("kind", "")
    if bk == "Job":
        entry["jobs"] += 1
    elif bk == "CronJob":
        entry["cronjobs"] += 1

for s in services:
    entry = _ensure_ns(((s.get("metadata") or {}).get("namespace") or ""))
    if entry is not None:
        entry["service_count"] += 1

for ing in ingresses:
    entry = _ensure_ns(((ing.get("metadata") or {}).get("namespace") or ""))
    if entry is None:
        continue
    entry["ingress_count"] += 1
    for rule in ((ing.get("spec") or {}).get("rules") or []):
        host = str(rule.get("host") or "").strip().lower()
        if host:
            entry["ingress_hosts"].add(host)

for v in pvcs:
    entry = _ensure_ns(((v.get("metadata") or {}).get("namespace") or ""))
    if entry is None:
        continue
    entry["pvc_count"] += 1
    if (v.get("status") or {}).get("phase") != "Bound":
        entry["unbound_pvc_count"] += 1

for urow in namespace_usage:
    entry = _ensure_ns(urow.get("namespace", ""))
    if entry is None:
        continue
    if urow.get("cpu_millicores") is not None:
        entry["cpu_millicores"] = urow.get("cpu_millicores")
    if urow.get("memory_bytes") is not None:
        entry["memory_bytes"] = urow.get("memory_bytes")
    if urow.get("cpu_percent_of_allocatable") is not None:
        entry["cpu_percent_of_allocatable"] = urow.get("cpu_percent_of_allocatable")
    if urow.get("memory_percent_of_allocatable") is not None:
        entry["memory_percent_of_allocatable"] = urow.get("memory_percent_of_allocatable")

namespace_inventory = []
for entry in ns_inv_map.values():
    total_objs = (
        entry["pod_count"]
        + entry["deployments"]
        + entry["statefulsets"]
        + entry["daemonsets"]
        + entry["jobs"]
        + entry["cronjobs"]
        + entry["service_count"]
        + entry["ingress_count"]
        + entry["pvc_count"]
    )
    if _is_system_namespace(entry["namespace"]):
        category = "system"
    elif total_objs == 0:
        category = "empty"
    else:
        category = "project"
    if entry["critical_pod_count"] > 0:
        ns_st = "critical"
    elif entry["abnormal_pod_count"] > 0 or entry["unready_workloads"] > 0 or entry["unbound_pvc_count"] > 0:
        ns_st = "warning"
    elif category == "empty":
        ns_st = "empty"
    else:
        ns_st = "pass"
    namespace_inventory.append({
        "namespace": entry["namespace"],
        "phase": entry["phase"],
        "category": category,
        "status": ns_st,
        "deployments": entry["deployments"],
        "statefulsets": entry["statefulsets"],
        "daemonsets": entry["daemonsets"],
        "jobs": entry["jobs"],
        "cronjobs": entry["cronjobs"],
        "unready_workloads": entry["unready_workloads"],
        "pod_count": entry["pod_count"],
        "ready_pod_count": entry["ready_pod_count"],
        "abnormal_pod_count": entry["abnormal_pod_count"],
        "restart_count": entry["restart_count"],
        "service_count": entry["service_count"],
        "ingress_count": entry["ingress_count"],
        "ingress_hosts": sorted(entry["ingress_hosts"]),
        "pvc_count": entry["pvc_count"],
        "unbound_pvc_count": entry["unbound_pvc_count"],
        "cpu_millicores": entry["cpu_millicores"],
        "memory_bytes": entry["memory_bytes"],
        "cpu_percent_of_allocatable": entry["cpu_percent_of_allocatable"],
        "memory_percent_of_allocatable": entry["memory_percent_of_allocatable"],
        "has_doops_agent": entry["has_doops_agent"],
    })

_cat_rank = {"project": 0, "system": 1, "empty": 2}
_st_rank = {"critical": 0, "warning": 1, "pass": 2, "empty": 3}
namespace_inventory.sort(
    key=lambda r: (
        _cat_rank.get(r["category"], 9),
        _st_rank.get(r["status"], 9),
        -(r["cpu_millicores"] or 0),
        -(r["memory_bytes"] or 0),
        -(r["pod_count"] or 0),
        r["namespace"],
    )
)
usage_metrics = []
if usage_nodes:
    usage_metrics.append({"key": "k8s_node_cpu_millicores", "label": "节点 CPU 合计", "value": sum(n["cpu_millicores"] for n in usage_nodes), "unit": "m", "status": "pass"})
    usage_metrics.append({"key": "k8s_node_memory_bytes", "label": "节点内存合计", "value": sum(n["memory_bytes"] for n in usage_nodes), "unit": "B", "status": "pass"})
    if node_capacity_complete and node_capacity_cpu > 0:
        usage_metrics.append({"key": "node_cpu_pct", "label": "节点 CPU 使用率", "value": round(sum(n["cpu_millicores"] for n in usage_nodes) / node_capacity_cpu * 100, 1), "unit": "%", "status": "pass"})
    if node_capacity_complete and node_capacity_memory > 0:
        usage_metrics.append({"key": "node_mem_pct", "label": "节点内存使用率", "value": round(sum(n["memory_bytes"] for n in usage_nodes) / node_capacity_memory * 100, 1), "unit": "%", "status": "pass"})
if usage_pods:
    usage_metrics.append({"key": "k8s_pod_cpu_millicores", "label": "Pod CPU 合计", "value": usage_pods["cpu_millicores"], "unit": "m", "status": "pass"})
    usage_metrics.append({"key": "k8s_pod_memory_bytes", "label": "Pod 内存合计", "value": usage_pods["memory_bytes"], "unit": "B", "status": "pass"})
    usage_metrics.append({"key": "pod_usage", "label": "有用量的 Pod 数", "value": usage_pods["with_usage"], "unit": "", "status": "pass"})
    if node_capacity_complete and node_capacity_cpu > 0:
        usage_metrics.append({"key": "pod_cpu_pct", "label": "Pod CPU 占可分配量", "value": round(usage_pods["cpu_millicores"] / node_capacity_cpu * 100, 1), "unit": "%", "status": "pass"})
    if node_capacity_complete and node_capacity_memory > 0:
        usage_metrics.append({"key": "pod_mem_pct", "label": "Pod 内存占可分配量", "value": round(usage_pods["memory_bytes"] / node_capacity_memory * 100, 1), "unit": "%", "status": "pass"})
coverage_gaps = []
if usage_err:
    coverage_gaps.append({"module": "k8s.metrics", "reason": usage_err[:120], "impact": "Pod/节点实时 CPU 与内存用量未采集"})
    usage_chk = {"id": "k8s.metrics", "name": "metrics-server 实时用量", "category": "resource", "status": "info", "signal_class": "coverage_gap", "value": "unavailable", "detail": usage_err}
elif usage_pod_ns:
    usage_top = "；".join("%s CPU %dm、内存 %s" % (p["pod"], p["cpu_millicores"], p["memory_bytes"]) for p in (usage_pods or {}).get("pods", [])[:3])
    usage_chk = {"id": "k8s.metrics", "name": "metrics-server 实时用量", "category": "resource", "status": "pass", "value": "%d Pod（命名空间 %s，全部 Pod）" % ((usage_pods or {}).get("with_usage", 0), usage_pod_ns), "detail": usage_top or ("命名空间 %s 无有用量 Pod" % usage_pod_ns)}
else:
    usage_top = "；".join("%s CPU %dm/%s%%、内存 %s/%s%%" % (n["node"], n["cpu_millicores"], n["cpu_percent"] if n["cpu_percent"] is not None else "-", n["memory_bytes"], n["memory_percent"] if n["memory_percent"] is not None else "-") for n in usage_nodes[:3])
    usage_chk = {"id": "k8s.metrics", "name": "metrics-server 实时用量", "category": "resource", "status": "pass", "value": "%d 节点 / %d Pod" % (len(usage_nodes), (usage_pods or {}).get("with_usage", 0)), "detail": usage_top}

def _build_node_disk_check():
    if nodes_readable:
        if node_disk_map:
            ranked = sorted(
                node_disk_map.items(),
                key=lambda kv: (-kv[1]["disk_max_percent"], kv[0]),
            )
            parts = []
            for nname, info in ranked:
                fs_bits = []
                if info.get("image_fs_percent") is not None:
                    fs_bits.append("imageFs %.1f%%" % info["image_fs_percent"])
                if info.get("root_fs_percent") is not None:
                    fs_bits.append("rootFs %.1f%%" % info["root_fs_percent"])
                parts.append("%s %.1f%%(%s)" % (nname, info["disk_max_percent"], "/".join(fs_bits)))
            cov_suffix = "" if not node_disk_errors else (" · 已采 %d/%d 节点" % (len(node_disk_map), len(ready_nodes)))
            err_suffix = "" if not node_disk_errors else ("；未采节点：" + ", ".join("%s(%s)" % (k, v[:80]) for k, v in sorted(node_disk_errors.items())[:5]))
            inode_suffix = ("；最高 Inode %.1f%%" % max_inode_pct) if max_inode_pct is not None else ""
            if node_disk_errors:
                coverage_gaps.append({
                    "module": "k8s.node_disk",
                    "reason": "部分 Ready 节点 kubelet stats/summary 采集失败：%s" % ", ".join(sorted(node_disk_errors.keys())[:5]),
                    "impact": "未采集节点的本地磁盘与 Inode 水位未覆盖",
                })
            return {
                "id": "k8s.node_disk",
                "name": "节点本地磁盘水位",
                "category": "storage",
                "status": disk_check_st,
                **({"signal_class": "incident"} if disk_check_st == "critical" else ({"signal_class": "warning"} if disk_check_st == "warning" else {})),
                "value": "最高 %.1f%% (%s)%s" % (peak_disk_pct, peak_disk_node, cov_suffix),
                "detail": "已通过 kubelet stats/summary 采集 %d/%d 台 Ready 节点本地磁盘：%s%s%s" % (
                    len(node_disk_map), len(ready_nodes), "；".join(parts), inode_suffix, err_suffix
                ),
            }
        sample_err = next(iter(node_disk_errors.values()), "无 Ready 节点") if node_disk_errors else "当前无 Ready 节点"
        coverage_gaps.append({
            "module": "k8s.node_disk",
            "reason": "未能读取 kubelet /api/v1/nodes/<node>/proxy/stats/summary：%s" % sample_err[:120],
            "impact": "节点本地磁盘与 Inode 水位未采集",
        })
        return {
            "id": "k8s.node_disk",
            "name": "节点本地磁盘水位",
            "category": "storage",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": "未采集",
            "detail": "未能读取 kubelet /api/v1/nodes/<node>/proxy/stats/summary（需 nodes/proxy 只读权限或节点 kubelet 可达）：%s" % sample_err[:200],
        }
    if multi_node_blindspot:
        coverage_gaps.append({
            "module": "k8s.node_disk",
            "reason": "ServiceAccount 仅授权命名空间 %s，无 nodes/proxy 只读权限（%d 台宿主节点未采集）" % (sa_ns, len(hosted_nodes)),
            "impact": "宿主节点本地磁盘与压力未覆盖",
        })
        return {
            "id": "k8s.node_disk",
            "name": "节点本地磁盘水位",
            "category": "storage",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": "未采集（%d 节点盲区）" % len(hosted_nodes),
            "detail": "命名空间 %s 的 Pod 运行在 %d 台独立宿主节点（%s），当前 ServiceAccount 无 nodes 与 nodes/proxy 只读权限，无法采集各节点本地磁盘；建议授予最小只读 ClusterRole（nodes、nodes/proxy 的 get/list）或将宿主纳入主机 SSH 巡检" % (
                sa_ns, len(hosted_nodes), ", ".join(hosted_nodes)
            ),
        }
    return None

node_disk_chk = _build_node_disk_check()
checks = []
if namespace_scoped and nodes_readable:
    checks.extend([
        {
            "id": "k8s.scope",
            "name": "集群访问权限范围",
            "category": "availability",
            "status": "pass",
            "value": f"命名空间级 ({sa_ns}) + {len(nodes)} 宿主节点",
            "detail": f"工作负载限定在命名空间 {sa_ns}，已通过只读节点权限覆盖该命名空间运行的 {len(nodes)} 台宿主节点（{', '.join(nm['name'] for nm in node_meta_rows)}）的就绪、压力与本地磁盘水位",
        },
        {"id": "k8s.nodes", "name": "节点 Ready 状态", "category": "availability", "status": node_st, **({"signal_class": "incident"} if node_st == "critical" else ({"signal_class": "warning"} if node_st == "warning" else {})), "value": f"{len(nodes)-len(not_ready_nodes)}/{len(nodes)} Ready", "detail": "全部关联节点就绪" if not not_ready_nodes else "异常节点：" + ", ".join(not_ready_nodes)},
        {"id": "k8s.pressure", "name": "节点资源压力", "category": "resource", "status": "warning" if pressured_nodes else "pass", **({"signal_class": "warning"} if pressured_nodes else {}), "value": f"{len(pressured_nodes)} 个有压力", "detail": "未发现 Memory/Disk/PID 压力" if not pressured_nodes else "压力节点：" + ", ".join(pressured_nodes)},
    ])
elif namespace_scoped:
    if multi_node_blindspot:
        checks.append({
            "id": "k8s.scope",
            "name": "集群访问权限范围",
            "category": "availability",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": f"命名空间级 ({sa_ns}) · {len(hosted_nodes)} 节点盲区",
            "detail": f"当前 ServiceAccount 仅授权命名空间 {sa_ns}，工作负载分布于 {len(hosted_nodes)} 台宿主节点（{', '.join(hosted_nodes)}），但无 nodes 与 nodes/proxy 只读权限，无法监测各节点磁盘/内存/压力（单 Pod 本地 df 仅能看到 1 台宿主）；建议授予只读 nodes + nodes/proxy 权限或纳入 SSH 主机巡检",
        })
    else:
        checks.append({
            "id": "k8s.scope",
            "name": "集群访问权限范围",
            "category": "availability",
            "status": "pass",
            "value": f"命名空间级 ({sa_ns})",
            "detail": f"当前 ServiceAccount 仅授权命名空间 {sa_ns}，已自动降级为命名空间级巡检（跳过集群级 Node 列表）",
        })
else:
    checks.extend([
        {"id": "k8s.nodes", "name": "节点 Ready 状态", "category": "availability", "status": node_st, **({"signal_class": "incident"} if node_st == "critical" else ({"signal_class": "warning"} if node_st == "warning" else {})), "value": f"{len(nodes)-len(not_ready_nodes)}/{len(nodes)} Ready", "detail": "全部节点就绪" if not not_ready_nodes else "异常节点：" + ", ".join(not_ready_nodes)},
        {"id": "k8s.pressure", "name": "节点资源压力", "category": "resource", "status": "warning" if pressured_nodes else "pass", **({"signal_class": "warning"} if pressured_nodes else {}), "value": f"{len(pressured_nodes)} 个有压力", "detail": "未发现 Memory/Disk/PID 压力" if not pressured_nodes else "压力节点：" + ", ".join(pressured_nodes)},
    ])
if node_disk_chk is not None:
    checks.append(node_disk_chk)
bad_pod_detail = "未发现异常 Pod" if not bad_pods else ("发现 %d 个异常或高重启 Pod：" % len(bad_pods)) + "；".join(
    "%s/%s(%s, restarts=%d)" % (x.get("namespace", "-"), x.get("pod", "-"), x.get("reason") or x.get("phase") or "abnormal", int(x.get("restarts") or 0))
    for x in bad_pods[:8]
)
checks.extend([
    {"id": "k8s.pods", "name": "异常与高重启 Pod", "category": "workload", "status": pod_st, **({"signal_class": "incident"} if pod_st == "critical" else ({"signal_class": "warning"} if pod_st == "warning" else {})), "value": f"{len(bad_pods)}/{len(pods)} 异常", "detail": bad_pod_detail},
    {"id": "k8s.workloads", "name": "控制器副本就绪", "category": "workload", "status": wl_st, **({"signal_class": "warning"} if wl_st == "warning" else {}), "value": f"{len(unready_wl)} 个未就绪", "detail": "全部 Deployment/StatefulSet/DaemonSet 副本一致" if not unready_wl else f"{len(unready_wl)} 个控制器副本不足"},
    {"id": "k8s.pvc", "name": "PVC 绑定状态", "category": "storage", "status": pvc_st, **({"signal_class": "warning"} if pvc_st == "warning" else {}), "value": f"{len(unbound_pvcs)} 未绑定", "detail": "全部 PVC 已 Bound" if not unbound_pvcs else ", ".join(unbound_pvcs)},
    {"id": "k8s.events", "name": "Warning 事件数", "category": "events", "status": "warning" if warn_events > 20 else "pass", **({"signal_class": "warning"} if warn_events > 20 else {}), "value": str(warn_events), "detail": f"当前 Warning 事件 {warn_events} 条"},
    usage_chk,
])
if usage_pods is not None:
    ns_with_usage = len([x for x in namespace_usage if x.get("cpu_millicores") is not None or x.get("memory_bytes") is not None])
    checks.append({
        "id": "k8s.namespace_usage",
        "name": "Namespace 资源用量",
        "category": "resource",
        "status": "pass",
        "value": "聚合成功（%d 个命名空间）" % ns_with_usage,
        "detail": "已完成 %d 个命名空间的 CPU/内存与 Pod 状态聚合" % len(namespace_usage),
    })
else:
    checks.append({
        "id": "k8s.namespace_usage",
        "name": "Namespace 资源用量",
        "category": "resource",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": "未采集",
        "detail": usage_err,
    })
clock_is_gap = (not node_clock_rows and clock_st == "info" and max_clock_skew_sec is None)
if clock_is_gap:
    coverage_gaps.append({"module": "k8s.clock_sync", "reason": clock_detail[:120], "impact": "节点时钟漂移未采集"})
clock_val = (
    "未采集" if clock_is_gap else (
        ("%.1fs" % max_clock_skew_sec) if max_clock_skew_sec is not None else "正常"
    )
)
checks.append({
    "id": "k8s.clock_sync",
    "name": "节点时钟与 NTP 漂移",
    "category": "availability",
    "status": clock_st,
    **({"signal_class": "coverage_gap"} if clock_is_gap else ({"signal_class": "incident"} if clock_st == "critical" else ({"signal_class": "warning"} if clock_st == "warning" else {}))),
    "value": clock_val,
    "detail": clock_detail,
})
checks.append({
    "id": "k8s.asset_collection",
    "name": "集群资产采集完整性",
    "category": "availability",
    "status": "warning" if collection_errors else "pass",
    **({"signal_class": "warning"} if collection_errors else {}),
    "value": "%d 类资源采集失败" % len(collection_errors) if collection_errors else "全部资源类型已采集",
    "detail": "；".join("%s：%s" % (x["resource"], x["detail"]) for x in collection_errors) if collection_errors else ("已采集命名空间 %s 内工作负载、Pod、PVC、Service、Ingress 与 Warning 事件" % sa_ns if namespace_scoped else "节点、命名空间、工作负载、Pod、PVC、Service、Ingress 与 Warning 事件均已读取"),
})
overall = "pass"
for c in checks:
    if c.get("signal_class") in ("baseline", "coverage_gap") or c.get("status") == "info":
        continue
    if c.get("status") == "critical":
        overall = "critical"
        break
    if c.get("status") == "warning":
        overall = "warning"
if namespace_scoped and nodes_readable:
    summary = f"K8s 命名空间 {sa_ns}（覆盖 {len(nodes)} 台宿主节点）：{len(pods)} Pod（{len(bad_pods)} 异常），{len(unready_wl)} 控制器未就绪，{warn_events} 条 Warning 事件"
elif namespace_scoped:
    summary = f"K8s 命名空间 {sa_ns}（受限视图）：{len(pods)} Pod（{len(bad_pods)} 异常），{len(unready_wl)} 控制器未就绪，{warn_events} 条 Warning 事件"
else:
    summary = f"K8s 集群：{len(nodes)} 节点（{len(not_ready_nodes)} 异常），{len(pods)} Pod（{len(bad_pods)} 异常），{len(unready_wl)} 控制器未就绪，{warn_events} 条 Warning 事件"
if peak_disk_pct is not None and peak_disk_node:
    summary += f"，节点本地磁盘最高 {peak_disk_pct:.1f}%（{peak_disk_node}）"
elif multi_node_blindspot:
    summary += f"，跨 {len(hosted_nodes)} 台宿主节点但无节点只读权限"
if clock_drift_detected and max_clock_skew_sec is not None:
    drifted_cnt = sum(1 for r in node_clock_rows if r.get("status") != "pass")
    if drifted_cnt > 0:
        summary += f"，{drifted_cnt} 节点时钟漂移（最大 {max_clock_skew_sec:.1f}s）"
    else:
        summary += f"，时钟漂移 {max_clock_skew_sec:.1f}s"

series = []
seen_k8s_nodes = set()
# 节点、Pod、命名空间三类用量曲线全部输出，不设序列点预算，也不因命名空间模式丢弃节点曲线。
for n in usage_nodes:
    nid = re.sub(r"[^A-Za-z0-9._-]", "-", str(n.get("node") or "").strip()).strip("-._")
    if not nid or nid in seen_k8s_nodes:
        continue
    seen_k8s_nodes.add(nid)
    if n.get("cpu_millicores") is not None and n["cpu_millicores"] >= 0:
        series.append({"asset_type": "machine", "asset_id": nid, "origin": "k8s_top", "metric": "cpu", "device_id": "", "value": round(n["cpu_millicores"] / 1000.0, 4)})
    if n.get("memory_bytes") is not None and n["memory_bytes"] >= 0:
        series.append({"asset_type": "machine", "asset_id": nid, "origin": "k8s_top", "metric": "memory", "device_id": "", "value": n["memory_bytes"]})
seen_k8s_node_disks = set()
for raw_node, dinfo in sorted(node_disk_map.items()):
    nid = re.sub(r"[^A-Za-z0-9._-]", "-", str(raw_node or "").strip()).strip("-._")
    if not nid or nid in seen_k8s_node_disks:
        continue
    seen_k8s_node_disks.add(nid)
    for dev_path, fs_key in (("/rootfs", "root_fs"), ("/imagefs", "image_fs")):
        fs_obj = dinfo.get(fs_key)
        if not fs_obj:
            continue
        series.append({"asset_type": "machine", "asset_id": nid, "origin": "k8s_top", "metric": "storage_total", "device_id": dev_path, "value": fs_obj["capacity_bytes"]})
        series.append({"asset_type": "machine", "asset_id": nid, "origin": "k8s_top", "metric": "storage", "device_id": dev_path, "value": fs_obj["used_bytes"]})
        series.append({"asset_type": "machine", "asset_id": nid, "origin": "k8s_top", "metric": "storage_available", "device_id": dev_path, "value": fs_obj["available_bytes"]})
seen_k8s_pods = set()
for p in (usage_pods or {}).get("pods", []):
    ns = str(p.get("namespace") or "").strip()
    pid = re.sub(r"[^A-Za-z0-9._-]", "-", str(p.get("pod") or "").strip()).strip("-._")
    if not ns or not pid or (ns, pid) in seen_k8s_pods:
        continue
    seen_k8s_pods.add((ns, pid))
    if p.get("cpu_millicores") is not None and p["cpu_millicores"] >= 0:
        series.append({"asset_type": "app", "asset_id": pid, "namespace": ns, "origin": "k8s_top", "metric": "cpu", "device_id": "", "value": round(p["cpu_millicores"] / 1000.0, 4)})
    if p.get("memory_bytes") is not None and p["memory_bytes"] >= 0:
        series.append({"asset_type": "app", "asset_id": pid, "namespace": ns, "origin": "k8s_top", "metric": "memory", "device_id": "", "value": p["memory_bytes"]})
seen_k8s_ns = set()
for n in namespace_usage:
    ns = str(n.get("namespace") or "").strip()
    if not ns or ns in seen_k8s_ns:
        continue
    seen_k8s_ns.add(ns)
    if n.get("cpu_millicores") is not None and n["cpu_millicores"] >= 0:
        series.append({"asset_type": "namespace", "asset_id": ns, "namespace": ns, "origin": "k8s_top", "metric": "cpu", "device_id": "", "value": round(n["cpu_millicores"] / 1000.0, 4)})
    if n.get("memory_bytes") is not None and n["memory_bytes"] >= 0:
        series.append({"asset_type": "namespace", "asset_id": ns, "namespace": ns, "origin": "k8s_top", "metric": "memory", "device_id": "", "value": n["memory_bytes"]})

payload = {
    "target": _target_identity(),
    "status": overall,
    "summary": summary,
    "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "series": series,
    "metrics": [
        {"key": "k8s_nodes_total", "label": "节点总数", "value": len(nodes), "unit": "", "status": node_st},
        {"key": "node_bad", "label": "异常节点数", "value": len(not_ready_nodes), "unit": "", "status": node_st},
        {"key": "node_pressure", "label": "资源压力节点数", "value": len(pressured_nodes), "unit": "", "status": "warning" if pressured_nodes else "pass"},
        {"key": "k8s_pods_total", "label": "Pod 总数", "value": len(pods), "unit": "", "status": "pass"},
        {"key": "pod_bad", "label": "异常 Pod 数", "value": len(bad_pods), "unit": "", "status": pod_st},
        {"key": "pod_pending", "label": "Pending Pod 数", "value": pending_pods, "unit": "个", "status": "warning" if pending_pods else "pass"},
        {"key": "pod_fail", "label": "Failed Pod 数", "value": failed_pods, "unit": "个", "status": "warning" if failed_pods else "pass"},
        {"key": "pod_restart", "label": "Pod 累计重启数", "value": pod_restart_total, "unit": "次", "status": "warning" if pod_restart_total else "pass"},
        {"key": "ctl_total", "label": "控制器总数", "value": len(workloads), "unit": "个", "status": "pass"},
        {"key": "ctl_bad", "label": "未就绪控制器数", "value": len(unready_wl), "unit": "个", "status": wl_st},
        {"key": "event_warn", "label": "Warning 事件数", "value": warn_events, "unit": "", "status": "warning" if warn_events > 20 else "pass"},
    ],
    "checks": checks,
    "abnormal_pods": bad_pods,
    "workload_inventory": workload_inventory,
    "batch_inventory": batch_inventory,
    "unready_workloads": unready_wl,
    "node_usage": usage_nodes,
    "node_inventory": node_inventory,
    "hosted_nodes": hosted_nodes,
    "node_disk_peak_node": peak_disk_node,
    "node_disk_sampled_nodes": len(node_disk_map),
    "node_disk_total_nodes": len(nodes) if nodes_readable else len(hosted_nodes),
    "pod_usage": (usage_pods or {}).get("pods", []),
    "namespace_usage": namespace_usage,
    "namespace_inventory": namespace_inventory,
    "namespace_usage_status": "warning" if usage_err else "pass",
    "node_clock_skew": node_clock_rows,
    "coverage_gaps": coverage_gaps,
    "asset_inventory": {
        "namespaces": namespace_count if namespaces_doc is not None else None,
        "services": len(services) if services_doc is not None else None,
        "ingresses": len(ingresses) if ingresses_doc is not None else None,
        "jobs": extra_workload_counts.get("Job", 0) if workload_extra_doc is not None else None,
        "cronjobs": extra_workload_counts.get("CronJob", 0) if workload_extra_doc is not None else None,
        "pvcs": len(pvcs) if pvc_doc is not None else None,
        "bound_pvcs": sum(1 for x in pvcs if (x.get("status") or {}).get("phase") == "Bound") if pvc_doc is not None else None,
        "allocatable": {
            "cpu_millicores": node_capacity_cpu if node_capacity_complete else None,
            "memory_bytes": node_capacity_memory if node_capacity_complete else None,
            "pods": node_capacity_pods if node_capacity_complete else None,
        },
        "collection_errors": collection_errors,
    },
}
payload["metrics"].extend(usage_metrics)
if peak_disk_pct is not None:
    payload["metrics"].append({"key": "node_disk_max_pct", "label": "节点磁盘最高占比", "value": peak_disk_pct, "unit": "%", "status": disk_check_st})
    payload["metrics"].append({"key": "disk_percent", "label": "节点本地磁盘最高占比", "value": peak_disk_pct, "unit": "%", "status": disk_check_st})
    if max_inode_pct is not None:
        inode_st = "critical" if max_inode_pct >= K8S_NODE_DISK_CRIT_PCT else ("warning" if max_inode_pct >= K8S_NODE_DISK_WARN_PCT else "pass")
        payload["metrics"].append({"key": "node_disk_max_inode_pct", "label": "节点 Inode 最高占比", "value": max_inode_pct, "unit": "%", "status": inode_st})
if max_clock_skew_sec is not None:
    payload["metrics"].append({"key": "k8s_clock_skew_max_sec", "label": "节点最大时钟漂移", "value": max_clock_skew_sec, "unit": "s", "status": clock_st})
if usage_pods is not None:
    payload["metrics"].extend([
        {"key": "ns_usage", "label": "有用量命名空间", "value": len([x for x in namespace_usage if x.get("cpu_millicores") is not None or x.get("memory_bytes") is not None]), "unit": "个", "status": "pass"},
        {"key": "ns_cpu", "label": "命名空间 CPU 合计", "value": sum(x["cpu_millicores"] for x in namespace_usage if x.get("cpu_millicores") is not None), "unit": "m", "status": "pass"},
        {"key": "ns_mem", "label": "命名空间内存合计", "value": sum(x["memory_bytes"] for x in namespace_usage if x.get("memory_bytes") is not None), "unit": "B", "status": "pass"},
    ])
if namespaces_doc is not None:
    payload["metrics"].append({"key": "ns_total", "label": "命名空间总数", "value": namespace_count, "unit": "", "status": "pass"})
if services_doc is not None:
    payload["metrics"].append({"key": "svc_total", "label": "Service 总数", "value": len(services), "unit": "", "status": "pass"})
if ingresses_doc is not None:
    payload["metrics"].append({"key": "ing_total", "label": "Ingress 总数", "value": len(ingresses), "unit": "", "status": "pass"})
if workload_extra_doc is not None:
    payload["metrics"].extend([
        {"key": "k8s_jobs_total", "label": "Job 总数", "value": extra_workload_counts.get("Job", 0), "unit": "", "status": "pass"},
        {"key": "cron_total", "label": "CronJob 总数", "value": extra_workload_counts.get("CronJob", 0), "unit": "", "status": "pass"},
    ])
if pvc_doc is not None:
    payload["metrics"].extend([
        {"key": "k8s_pvcs_total", "label": "PVC 总数", "value": len(pvcs), "unit": "个", "status": "pass"},
        {"key": "pvc_bad", "label": "未绑定 PVC 数", "value": len(unbound_pvcs), "unit": "个", "status": pvc_st},
        {"key": "pvc_bound", "label": "已绑定 PVC", "value": sum(1 for x in pvcs if (x.get("status") or {}).get("phase") == "Bound"), "unit": "", "status": pvc_st},
    ])
if node_capacity_complete:
    payload["metrics"].extend([
        {"key": "node_cpu_cap", "label": "可分配 CPU", "value": node_capacity_cpu, "unit": "m", "status": "pass"},
        {"key": "node_mem_cap", "label": "可分配内存", "value": node_capacity_memory, "unit": "B", "status": "pass"},
        {"key": "k8s_allocatable_pods", "label": "可分配 Pod 容量", "value": node_capacity_pods, "unit": "", "status": "pass"},
    ])
finish(payload)
if usage_err:
    usage_line = "- 实时用量：未采集（%s）" % usage_err
elif namespace_scoped:
    usage_line = "- 实时用量：%d Pod 有用量数据，Pod CPU 合计 %dm、内存合计 %s" % ((usage_pods or {}).get("with_usage", 0), (usage_pods or {}).get("cpu_millicores", 0), (usage_pods or {}).get("memory_bytes", 0))
else:
    usage_line = "- 实时用量：%d 节点 / %d Pod 有用量数据，节点 CPU 合计 %dm、内存合计 %s" % (len(usage_nodes), (usage_pods or {}).get("with_usage", 0), sum(n["cpu_millicores"] for n in usage_nodes), sum(n["memory_bytes"] for n in usage_nodes))
disk_line = (
    "- 节点本地磁盘：最高 %.1f%%（%s，已采 %d/%d 台 Ready 节点）" % (peak_disk_pct, peak_disk_node, len(node_disk_map), len(ready_nodes))
    if peak_disk_pct is not None
    else ("- 节点本地磁盘：%s" % (node_disk_chk["detail"] if node_disk_chk else "未采集"))
)
emit(["## Kubernetes 集群巡检", "", "- %s" % summary, usage_line, disk_line, "- 时钟同步：%s" % clock_detail], payload)
PY
