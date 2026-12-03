#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 主机安全与合规治理巡检

- **综合结论**：warning — 缺少 python3，未能采集安全基线

```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"warning","summary":"缺少 python3，未采集主机安全基线","metrics":[],"checks":[{"id":"sec.python3","name":"采集依赖","category":"runtime","status":"warning","value":"missing","detail":"目标环境未检测到 python3"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import json
import os
import re
import shutil
import subprocess
from datetime import datetime, timezone

MAX_PAYLOAD_BYTES = 200 * 1024
HARD_CAP_BYTES = 256 * 1024

def _env_bool(name, default):
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")

CHECK_PROXY = _env_bool("DOOPS_INPUT_CHECK_PROXY", True)
CHECK_UPDATES = _env_bool("DOOPS_INPUT_CHECK_UPDATES", True)
SENSITIVITY = os.environ.get("DOOPS_INPUT_SENSITIVITY", "standard").strip().lower()
if SENSITIVITY not in ("standard", "strict"):
    SENSITIVITY = "standard"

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


def is_untrusted_exe(path):
    if not path:
        return False
    p = path.strip()
    is_del = p.endswith(" (deleted)")
    bp = p[:-10].strip() if is_del else p
    if bp.startswith(("/tmp/", "/var/tmp/", "/dev/shm/", "/run/shm/", "/memfd:")):
        return True
    if is_del:
        return not bp.startswith(("/usr/bin/", "/usr/sbin/", "/usr/lib/", "/bin/", "/sbin/"))
    if bp.startswith("/opt/") and not bp.startswith(TRUSTED_OPT_PREFIXES):
        if re.search(r"/(?:venv|\.venv|conda|miniconda\d*|anaconda\d*|env)/bin/(?:python[\d.]*|node|java)$", bp):
            return False
        return True
    return os.path.basename(bp.split(" ", 1)[0]).startswith(".")


def read_proc_extra(pid):
    out = {"exe": "", "vmlck_mib": 0.0, "anon_huge_mib": 0.0}
    if not str(pid).isdigit():
        return out
    try:
        out["exe"] = os.readlink(f"/proc/{pid}/exe")
    except Exception:
        pass
    try:
        with open(f"/proc/{pid}/status", "r", encoding="utf-8", errors="ignore") as f:
            for ln in f:
                if ln.startswith("VmLck:"):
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
PROXY_NAMES = (
    "clash", "mihomo", "v2ray", "xray", "sing-box",
    "frpc", "frps", "nps", "npc", "trojan", "ss-local", "shadowsocks", "ngrok",
)
PROXY_PORTS = {"1080", "3128", "7890", "7891", "8118", "10808", "20170"}

def target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }

def run_rc(cmd, timeout=8):
    try:
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        return r.returncode, r.stdout or ""
    except Exception:
        return 1, ""

def emit(intro, payload):
    text = json.dumps(payload, ensure_ascii=False, indent=2)
    if len(text.encode("utf-8")) > MAX_PAYLOAD_BYTES:
        payload["findings"] = (payload.get("findings") or [])[:40]
        text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    if len(text.encode("utf-8")) > HARD_CAP_BYTES:
        payload["findings"] = (payload.get("findings") or [])[:15]
        text = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    print("\n".join(intro) + "\n\n```json\n" + text + "\n```")

findings = []
mining_suspects = []
proxy_suspects = []
ssh_issues = []
pending_updates = 0
updates_note = ""

my_pid = str(os.getpid())
cpu_cores = os.cpu_count() or 2
high_cpu_thresh = 85.0 if cpu_cores <= 2 else 150.0
ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,comm=,%cpu=,rss=,etimes=,args="])
if ps_rc != 0 or not ps_out.strip():
    ps_rc, ps_out = run_rc(["ps", "-eo", "pid=,comm=,args="])
ps_note = "" if ps_rc == 0 else f"ps 执行失败（rc={ps_rc}）"

for line in ps_out.splitlines():
    stripped = line.strip()
    if not stripped:
        continue
    # Support both rich 6-column Linux ps (pid comm %cpu rss etimes args) and 3-column fallback
    parts6 = stripped.split(None, 5)
    cpu_pct = 0.0
    rss_mib = -1.0
    etimes = 0
    if len(parts6) >= 6:
        try:
            cpu_pct = float(parts6[2])
            rss_mib = round(float(parts6[3]) / 1024.0, 1)
            etimes = int(parts6[4])
            pid, comm, args = parts6[0], parts6[1], parts6[5]
        except ValueError:
            parts3 = stripped.split(None, 2)
            if len(parts3) < 2:
                continue
            pid, comm = parts3[0], parts3[1]
            args = parts3[2] if len(parts3) > 2 else comm
    else:
        parts3 = stripped.split(None, 2)
        if len(parts3) < 2:
            continue
        pid, comm = parts3[0], parts3[1]
        args = parts3[2] if len(parts3) > 2 else comm
    if pid == my_pid or "inspect.sh" in args:
        continue
    low = (comm + " " + args).lower()
    m_bin = MINER_BIN_RE.search(low)
    m_arg = MINER_ARG_RE.search(args)
    if m_bin or m_arg:
        hit_label = m_bin.group(2) if m_bin else (m_arg.group(0)[:48])
        reason = f"命中挖矿特征 {hit_label}" if m_bin else f"命中挖矿/载荷参数特征 {hit_label}"
        item = {"category": "mining", "severity": "critical", "pid": pid, "comm": comm, "reason": reason}
        mining_suspects.append(item)
        findings.append(item)
    elif cpu_pct >= high_cpu_thresh and etimes >= CPU_ANOMALY_MIN_ETIMES and rss_mib >= 0.0:
        extra = read_proc_extra(pid)
        exe_path = extra["exe"]
        vmlck_mib = extra["vmlck_mib"]
        anon_huge_mib = extra["anon_huge_mib"]
        untrusted = is_untrusted_exe(exe_path) or is_untrusted_exe(args.split()[0] if args else "")
        comm_l = comm.lower()
        if rss_mib <= CPU_LOW_MEM_MAX_MIB and comm_l not in BENIGN_CPU_COMMS:
            sev = "critical" if untrusted else "warning"
            item = {
                "category": "mining",
                "severity": sev,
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
                "severity": sev,
                "pid": pid,
                "comm": comm,
                "reason": f"CPU 高算力 + 大页/锁定内存行为异常（CPU {cpu_pct:.0f}% / VmLck {vmlck_mib:.0f} MiB，疑似 RandomX 挖矿）",
            }
            mining_suspects.append(item)
            findings.append(item)
    elif SENSITIVITY == "strict" and (args.startswith("/tmp/") or args.startswith("/dev/shm/") or " /tmp/." in args):
        item = {"category": "mining", "severity": "warning", "pid": pid, "comm": comm, "reason": "临时目录直接执行的进程（严格模式告警）"}
        mining_suspects.append(item)
        findings.append(item)

    if CHECK_PROXY:
        for kw in PROXY_NAMES:
            if re.search(rf"(^|[/\s_-]){re.escape(kw)}($|[/\s_.-])", low):
                item = {"category": "proxy", "severity": "critical", "pid": pid, "comm": comm, "reason": f"命中违规代理/穿透进程 {kw}"}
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
                    item = {"category": "mining", "severity": "critical", "pid": gpid, "comm": gproc, "reason": rsn}
                    mining_suspects.append(item)
                    findings.append(item)
                    seen_miner_pids.add(gpid)
    if gpu_high_low_cards and not gpu_miner_found:
        for idx, gname, gutil, gmem_u, gmem_t, gmem_pct in gpu_high_low_cards[:4]:
            item = {
                "category": "mining",
                "severity": "warning",
                "pid": "-",
                "comm": f"GPU{idx}",
                "reason": f"GPU{idx}({gname}) 算力 {gutil:.0f}% 但显存仅 {gmem_u:.0f}/{gmem_t:.0f} MiB ({gmem_pct:.1f}%)，符合 GPU 挖矿高算力低显存特征",
            }
            mining_suspects.append(item)
            findings.append(item)

# Residual known miner binary check on host/local staging directories (bounded, read-only).
residual_roots = []
if os.path.isdir("/proc/1/root/opt") and os.path.realpath("/proc/1/root") != "/":
    residual_roots = ["/proc/1/root/opt", "/proc/1/root/tmp", "/proc/1/root/var/tmp", "/proc/1/root/dev/shm"]
else:
    residual_roots = ["/opt", "/tmp", "/var/tmp", "/dev/shm"]
seen_res_paths = set()
for root_dir in residual_roots:
    if not os.path.isdir(root_dir):
        continue
    max_depth = 4 if root_dir.endswith("/opt") else 2
    stack = [(root_dir, 0)]
    scanned_dirs = 0
    while stack and len(seen_res_paths) < 8 and scanned_dirs < 120:
        cur_dir, depth = stack.pop()
        scanned_dirs += 1
        try:
            entries = list(os.scandir(cur_dir))[:120]
        except Exception:
            continue
        for ent in entries:
            if ent.is_file(follow_symlinks=False):
                if MINER_BIN_RE.search(ent.name):
                    disp = ent.path.replace("/proc/1/root", "") or ent.path
                    if disp not in seen_res_paths:
                        seen_res_paths.add(disp)
                        item = {"category": "mining", "severity": "warning", "pid": "-", "comm": ent.name[:48], "reason": f"磁盘残留疑似挖矿文件 {disp}"}
                        mining_suspects.append(item)
                        findings.append(item)
                        if len(seen_res_paths) >= 8:
                            break
            elif ent.is_dir(follow_symlinks=False) and depth + 1 < max_depth:
                if root_dir.endswith("/opt") and depth == 0 and ent.name.lower() in PROTECTED_OPT_DIRNAMES:
                    continue
                stack.append((ent.path, depth + 1))

if CHECK_PROXY:
    port_cmd = ["ss", "-tlnH"] if shutil.which("ss") else (["netstat", "-tln"] if shutil.which("netstat") else None)
    if port_cmd:
        prc, pout = run_rc(port_cmd)
        if prc == 0:
            seen_ports = set()
            for line in pout.splitlines():
                for m in re.findall(r":(\d+)\b", line):
                    if m in PROXY_PORTS and m not in seen_ports:
                        seen_ports.add(m)
                        item = {"category": "proxy", "severity": "warning", "pid": "-", "comm": "listener", "reason": f"常见代理端口 {m} 处于监听"}
                        proxy_suspects.append(item)
                        findings.append(item)

# SSH hardening baseline (strictly read-only).
sshd_cfg = "/etc/ssh/sshd_config"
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
                if key == "permitrootlogin" and val == "yes":
                    issue = {"category": "ssh", "severity": "warning", "pid": "-", "comm": "sshd", "reason": "PermitRootLogin 为 yes（建议改为 prohibit-password 或 no）"}
                    ssh_issues.append(issue)
                    findings.append(issue)
                elif SENSITIVITY == "strict" and key == "passwordauthentication" and val == "yes":
                    issue = {"category": "ssh", "severity": "warning", "pid": "-", "comm": "sshd", "reason": "PasswordAuthentication 为 yes（严格模式建议改用密钥认证）"}
                    ssh_issues.append(issue)
                    findings.append(issue)
    except Exception:
        pass

# Pending security updates (strictly read-only, bounded timeout).
if CHECK_UPDATES:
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

mining_st = "critical" if any(x["severity"] == "critical" for x in mining_suspects) else ("warning" if (mining_suspects or ps_note) else "pass")
proxy_st = "pass" if not CHECK_PROXY else ("critical" if any(x["severity"] == "critical" for x in proxy_suspects) else ("warning" if proxy_suspects else "pass"))
ssh_st = "warning" if ssh_issues else "pass"
upd_st = "pass" if not CHECK_UPDATES else ("critical" if pending_updates >= 50 else ("warning" if pending_updates >= 10 else "pass"))

risk_total = len(mining_suspects) + len(proxy_suspects) + len(ssh_issues) + (1 if upd_st in ("warning", "critical") else 0)
statuses = [mining_st, proxy_st, ssh_st, upd_st]
overall = "critical" if "critical" in statuses else ("warning" if "warning" in statuses else "pass")

summary = (
    f"共检出 {risk_total} 项安全风险（挖矿线索 {len(mining_suspects)}、代理线索 {len(proxy_suspects)}、SSH 基线 {len(ssh_issues)}、待更新包 {pending_updates}）"
    if risk_total > 0
    else f"主机安全基线通过（灵敏度：{SENSITIVITY}，待更新软件包 {pending_updates} 个）"
)

metrics = [
    {"key": "sec_risk_total", "label": "风险项合计", "value": risk_total, "unit": "项", "status": overall},
    {"key": "sec_mining_suspects", "label": "疑似挖矿进程", "value": len(mining_suspects), "unit": "个", "status": mining_st},
    {"key": "sec_proxy_suspects", "label": "违规代理线索", "value": len(proxy_suspects), "unit": "条", "status": proxy_st},
    {"key": "sec_ssh_issues", "label": "SSH 基线缺口", "value": len(ssh_issues), "unit": "项", "status": ssh_st},
    {"key": "sec_pending_updates", "label": "待更新软件包", "value": pending_updates, "unit": "个", "status": upd_st},
]

checks = [
    {"id": "sec.mining", "name": "挖矿与异常临时进程扫描", "category": "security", "status": mining_st, "value": f"{len(mining_suspects)} 个", "detail": ps_note or ("未发现挖矿或异常临时进程" if not mining_suspects else "; ".join(f"{x['comm']}(pid={x['pid']}): {x['reason']}" for x in mining_suspects[:6]))},
    {"id": "sec.proxy", "name": "违规代理与穿透检测", "category": "security", "status": proxy_st, "value": "已跳过" if not CHECK_PROXY else f"{len(proxy_suspects)} 条", "detail": "已按输入参数关闭代理检测" if not CHECK_PROXY else ("未发现违规代理进程或监听端口" if not proxy_suspects else "; ".join(x["reason"] for x in proxy_suspects[:6]))},
    {"id": "sec.ssh", "name": "SSH 加固配置基线", "category": "security", "status": ssh_st, "value": f"{len(ssh_issues)} 项缺口", "detail": "未发现 SSH 弱配置或未安装 sshd" if not ssh_issues else "; ".join(x["reason"] for x in ssh_issues)},
    {"id": "sec.updates", "name": "待更新系统补丁", "category": "security", "status": upd_st, "value": "已跳过" if not CHECK_UPDATES else f"{pending_updates} 个", "detail": "已按输入参数关闭补丁检查" if not CHECK_UPDATES else (updates_note or f"当前待更新软件包共 {pending_updates} 个")},
]

charts = [
    {
        "title": "安全风险分类计数",
        "type": "bar",
        "unit": "项",
        "series": [
            {"label": "挖矿线索", "value": len(mining_suspects), "status": mining_st},
            {"label": "违规代理", "value": len(proxy_suspects), "status": proxy_st},
            {"label": "SSH 基线", "value": len(ssh_issues), "status": ssh_st},
            {"label": "待更新包", "value": pending_updates, "status": upd_st},
        ],
    }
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
    },
    "metrics": metrics,
    "checks": checks,
    "charts": charts,
    "findings": findings[:60],
}

intro = [
    "## 主机安全与合规治理报告",
    "",
    f"- **综合状态**：`{overall}`",
    f"- **结论摘要**：{summary}",
    f"- **执行参数**：灵敏度 `{SENSITIVITY}` · 代理检测 `{'开启' if CHECK_PROXY else '关闭'}` · 补丁检查 `{'开启' if CHECK_UPDATES else '关闭'}`",
]
emit(intro, payload)
PY
