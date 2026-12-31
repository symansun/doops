#!/usr/bin/env sh
set -eu

tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## 镜像与 Harbor 资产自动发现报告

- **综合结论**：info — 缺少 python3，未能执行镜像与 Harbor 扫描（覆盖缺口）

MD
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"info","summary":"缺少 python3，未完成镜像与 Harbor 发现","metrics":[],"checks":[{"id":"image.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，Harbor 与容器镜像均未采集"}],"registries":[],"projects":[],"repositories":[],"coverage_gaps":[{"module":"image-discovery","reason":"缺少 python3","impact":"Harbor 与容器镜像未采集"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

python3 - <<'PY'
import base64
import concurrent.futures
import gzip
import json
import os
import re
import shutil
import ssl
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone

def _env_float(name, default, lo, hi):
    raw = os.environ.get(name)
    if raw is None or raw.strip() == "":
        return default
    try:
        v = float(raw.strip())
        return max(lo, min(hi, v))
    except Exception:
        return default


def _env_int(name, default, lo, hi):
    raw = os.environ.get(name)
    if raw is None or raw.strip() == "":
        return default
    try:
        v = int(float(raw.strip()))
        return max(lo, min(hi, v))
    except Exception:
        return default


START_MONOTONIC = time.monotonic()
SOFT_BUDGET_SECONDS = _env_float("DOOPS_IMAGE_SCAN_BUDGET_SECONDS", 58.0, 5.0, 600.0)
ARTIFACT_SOFT_BYTES = 185 * 1024
ARTIFACT_HARD_BYTES = 215 * 1024
MAX_REPOS_PER_REGISTRY = _env_int("DOOPS_IMAGE_MAX_REPOS_PER_REGISTRY", 2000, 1, 20000)


def _env_bool(name, default):
    raw = os.environ.get(name)
    if raw is None or raw.strip() == "":
        return default
    return raw.strip().lower() in ("1", "true", "yes", "on")


SCAN_HARBOR = _env_bool("DOOPS_INPUT_SCAN_HARBOR", True)
SCAN_RUNTIME = _env_bool("DOOPS_INPUT_SCAN_RUNTIME", True)
MAX_TAGS_PER_REPO = _env_int("DOOPS_INPUT_MAX_TAGS_PER_REPO", 10, 1, 50)
ONLY_REGISTRY = (os.environ.get("DOOPS_INPUT_ONLY_REGISTRY") or "").strip().lower()


def now_iso():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def target_identity():
    return {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }


def sanitize_text(s, limit=180):
    if not s:
        return ""
    s = str(s)
    s = re.sub(r"://[^/\s@]+@", "://***@", s)
    s = re.sub(r"(?i)(authorization\s*[:=]\s*)(?:basic|bearer)\s+\S+", r"\1***", s)
    s = re.sub(r"(?i)(--?(?:password|passwd|pass|pwd|secret|token|api[-_]?key|access[-_]?key)[=\s]+)\S+", r"\1***", s)
    s = re.sub(r"(?i)\b((?:password|passwd|secret|token|apikey|api_key)\s*[=:]\s*)\S+", r"\1***", s)
    s = " ".join(s.split())
    return s[:limit] + ("..." if len(s) > limit else "")


def run_cmd(cmd, timeout=12):
    try:
        r = subprocess.run(
            cmd,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
        )
        return r.returncode, (r.stdout or ""), (r.stderr or "")
    except Exception as exc:
        return 1, "", sanitize_text(str(exc))


def normalize_host(raw):
    s = (raw or "").strip()
    if not s:
        return ""
    if "://" in s:
        p = urllib.parse.urlparse(s)
        s = p.netloc or ""
    s = s.split("/", 1)[0].strip().lower()
    if "@" in s:
        s = s.split("@", 1)[1]
    if s.endswith(":80"):
        s = s[:-3]
    elif s.endswith(":443"):
        s = s[:-4]
    return s


def normalize_endpoint_url(raw):
    s = (raw or "").strip().rstrip("/")
    if not s:
        return ""
    if "://" not in s:
        s = "https://" + s
    p = urllib.parse.urlparse(s)
    if p.scheme not in ("http", "https") or not p.hostname:
        return ""
    # Strip any userinfo defensively; credentials never travel in URLs.
    netloc = p.hostname
    if ":" in netloc and not netloc.startswith("["):
        netloc = f"[{netloc}]"
    if p.port:
        netloc = f"{netloc}:{p.port}"
    return f"{p.scheme}://{netloc}"


def load_managed_auth_headers():
    """
    Load registry auth entries solely from DoOps-managed local files:
      1. Gateway-delivered registry authfile (/root/.docker/config.json or $DOCKER_CONFIG/config.json)
      2. Ephemeral 0600 opaqueSecret file (DOOPS_CRED_FILE_HARBOR_CREDENTIAL)
    Returns (by_host: dict[str, str], default_header: str|None, sources_used: list[str]).
    Values are HTTP Authorization headers kept strictly in memory and NEVER printed or returned.
    """
    by_host = {}
    default_header = None
    sources_used = []

    def add_basic(host_key, user, secret):
        if not user or not secret:
            return None
        token = base64.b64encode(f"{user}:{secret}".encode("utf-8")).decode("ascii")
        hdr = f"Basic {token}"
        if host_key:
            hk = normalize_host(host_key)
            if hk:
                by_host[hk] = hdr
        return hdr

    # 1. Registry authfile materialized by Gateway (registry_authfile.go)
    auth_candidates = []
    custom_auth = os.environ.get("DOOPS_REGISTRY_AUTHFILE")
    if custom_auth:
        auth_candidates.append(custom_auth)
    docker_cfg = os.environ.get("DOCKER_CONFIG")
    if docker_cfg:
        auth_candidates.append(os.path.join(docker_cfg, "config.json"))
    auth_candidates.extend([
        "/root/.docker/config.json",
        os.path.expanduser("~/.docker/config.json"),
        "/root/.config/containers/auth.json",
    ])
    seen_paths = set()
    for path in auth_candidates:
        if not path or path in seen_paths or not os.path.isfile(path):
            continue
        seen_paths.add(path)
        try:
            with open(path, "r", encoding="utf-8") as fh:
                doc = json.load(fh)
            auths = doc.get("auths") if isinstance(doc, dict) else None
            if not isinstance(auths, dict):
                continue
            loaded_any = False
            for raw_server, entry in auths.items():
                if not isinstance(entry, dict):
                    continue
                hk = normalize_host(raw_server)
                if not hk:
                    continue
                auth_b64 = entry.get("auth")
                if isinstance(auth_b64, str) and auth_b64.strip():
                    by_host[hk] = f"Basic {auth_b64.strip()}"
                    loaded_any = True
                elif entry.get("username") and entry.get("password"):
                    add_basic(hk, str(entry["username"]), str(entry["password"]))
                    loaded_any = True
            if loaded_any:
                sources_used.append("registry_authfile")
        except Exception:
            continue

    # 2. Ephemeral 0600 opaqueSecret file materialized by Gateway (runtime_opaque_context.go)
    cred_file = (os.environ.get("DOOPS_CRED_FILE_HARBOR_CREDENTIAL") or "").strip()
    if cred_file and os.path.isfile(cred_file):
        try:
            with open(cred_file, "r", encoding="utf-8") as fh:
                data = json.load(fh)
            if isinstance(data, dict):
                lower_map = {str(k).lower(): str(v) for k, v in data.items() if v is not None}
                user = (
                    lower_map.get("username")
                    or lower_map.get("harbor_username")
                    or lower_map.get("robot_name")
                    or lower_map.get("user")
                    or ""
                )
                secret = (
                    lower_map.get("password")
                    or lower_map.get("harbor_password")
                    or lower_map.get("robot_secret")
                    or lower_map.get("token")
                    or lower_map.get("secret")
                    or ""
                )
                host_hint = (
                    lower_map.get("registry")
                    or lower_map.get("server")
                    or lower_map.get("harbor_url")
                    or lower_map.get("host")
                    or ""
                )
                hdr = add_basic(host_hint, user, secret)
                if hdr:
                    if not host_hint:
                        # Record unscoped credential presence without allowing it to
                        # be broadcast to arbitrary or cleartext hosts.
                        default_header = "UNSCOPED_DENIED"
                    else:
                        sources_used.append("opaque_credential")
        except Exception:
            pass

    return by_host, default_header, sources_used


AUTH_BY_HOST, AUTH_UNSCOPED_STATE, AUTH_SOURCES = load_managed_auth_headers()


def auth_header_for(registry_host, endpoint_url, allow_http_auth=False):
    """Return a Basic Auth header ONLY on explicit host match AND HTTPS (unless allow_http_auth)."""
    ep = (endpoint_url or "").strip().lower()
    if not ep.startswith("https://") and not (allow_http_auth and ep.startswith("http://")):
        return None
    for cand in (normalize_host(registry_host), normalize_host(endpoint_url)):
        if cand and cand in AUTH_BY_HOST:
            return AUTH_BY_HOST[cand]
        if cand and ":" in cand:
            bare = cand.split(":", 1)[0]
            if bare in AUTH_BY_HOST:
                return AUTH_BY_HOST[bare]
    return None


def http_get_json(url, auth_header=None, tls_insecure=False, timeout=6):
    headers = {"Accept": "application/json", "User-Agent": "doops-image-discovery/1.0"}
    if auth_header:
        # Defense in depth: never attach Authorization over cleartext http:// unless caller explicitly enabled it
        headers["Authorization"] = auth_header
    req = urllib.request.Request(url, headers=headers, method="GET")
    ctx = ssl._create_unverified_context() if (url.startswith("https://") and tls_insecure) else None
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=ctx) as resp:
            status = resp.status
            total = resp.headers.get("X-Total-Count")
            raw = resp.read(4 * 1024 * 1024)
            data = json.loads(raw.decode("utf-8", "replace")) if raw else None
            return status, data, total, None
    except urllib.error.HTTPError as he:
        try:
            he.close()
        except Exception:
            pass
        return he.code, None, None, f"HTTP {he.code}"
    except Exception as exc:
        return 0, None, None, sanitize_text(str(exc), 120)


def probe_harbor_systeminfo(endpoint_url, tls_insecure=False, timeout=4):
    ep = normalize_endpoint_url(endpoint_url)
    if not ep:
        return None
    status, data, _, err = http_get_json(ep + "/api/v2.0/systeminfo", tls_insecure=tls_insecure, timeout=timeout)
    if status == 200 and isinstance(data, dict) and data.get("harbor_version"):
        return {
            "endpoint_url": ep,
            "harbor_version": str(data.get("harbor_version") or "").strip(),
            "auth_mode": str(data.get("auth_mode") or "").strip(),
        }
    return None


def discover_sources():
    """
    Collect candidate Harbor sources from:
      1. Gateway-configured sources (DOOPS_IMAGE_REGISTRY_SOURCES)
      2. K8s cluster Harbor Service/Ingress/ConfigMap discovery
      3. CMDB machine ledger hints (DOOPS_IMAGE_MACHINE_HINTS)
    Deduplicated by canonical registry host.
    """
    sources_by_registry = {}

    def register_source(registry, endpoint_url, name="", provider="harbor", harbor_version="", tls_insecure=False, allow_http_auth=False, auto_discovered=True, source_origin="auto", credential_name=""):
        reg = normalize_host(registry) or normalize_host(endpoint_url)
        ep = normalize_endpoint_url(endpoint_url)
        if not reg or not ep:
            return
        if ONLY_REGISTRY and reg != ONLY_REGISTRY:
            return
        existing = sources_by_registry.get(reg)
        if existing:
            # Prefer configured metadata & faster in-cluster HTTPS endpoint if discovered
            if not existing.get("harbor_version") and harbor_version:
                existing["harbor_version"] = harbor_version
            if not existing.get("name") and name:
                existing["name"] = name
            if not existing.get("credential_name") and credential_name:
                existing["credential_name"] = credential_name
            if ".svc" in ep and ep.startswith("https://") and ".svc" not in existing.get("endpoint_url", ""):
                existing["endpoint_url"] = ep
            return
        sources_by_registry[reg] = {
            "registry": reg,
            "endpoint_url": ep,
            "name": name or reg,
            "provider": provider or "harbor",
            "harbor_version": harbor_version,
            "tls_insecure": bool(tls_insecure),
            "allow_http_auth": bool(allow_http_auth),
            "auto_discovered": bool(auto_discovered),
            "source_origin": source_origin,
            "credential_name": credential_name,
        }

    # 1. Configured sources injected by Gateway
    raw_cfg = os.environ.get("DOOPS_IMAGE_REGISTRY_SOURCES") or ""
    if raw_cfg.strip():
        try:
            items = json.loads(raw_cfg)
            if isinstance(items, list):
                for item in items:
                    if not isinstance(item, dict):
                        continue
                    reg = normalize_host(item.get("registry") or "")
                    ep = normalize_endpoint_url(item.get("endpoint_url") or item.get("registry") or "")
                    if reg and ep:
                        register_source(
                            registry=reg,
                            endpoint_url=ep,
                            name=str(item.get("name") or reg),
                            provider=str(item.get("provider") or "harbor"),
                            tls_insecure=bool(item.get("tls_insecure", False)),
                            allow_http_auth=bool(item.get("allow_http_auth", False)),
                            auto_discovered=bool(item.get("auto_discovered", False)),
                            source_origin="configured",
                            credential_name=str(item.get("credential_name") or ""),
                        )
        except Exception:
            pass

    # 2. K8s cluster Harbor auto-discovery
    if SCAN_HARBOR and shutil.which("kubectl"):
        rc, out, _ = run_cmd(["kubectl", "--request-timeout=6s", "get", "svc", "-A", "-o", "json"], timeout=10)
        if rc == 0 and out.strip():
            try:
                svcs = json.loads(out).get("items") or []
            except Exception:
                svcs = []
            harbor_ns_services = {}
            for svc in svcs:
                meta = svc.get("metadata") or {}
                ns = meta.get("namespace") or ""
                sname = meta.get("name") or ""
                labels = meta.get("labels") or {}
                if not ns or not sname:
                    continue
                is_core = (
                    sname == "harbor-core"
                    or sname.endswith("-harbor-core")
                    or (labels.get("app") == "harbor" and labels.get("component") == "core")
                )
                is_nginx = (
                    sname == "harbor"
                    or (labels.get("app") == "harbor" and labels.get("component") in ("nginx", "portal"))
                )
                if is_core:
                    harbor_ns_services[ns] = (sname, 1)
                elif is_nginx and ns not in harbor_ns_services:
                    harbor_ns_services[ns] = (sname, 2)

            for ns, (sname, _) in harbor_ns_services.items():
                # Prefer HTTPS first; unauthenticated http:// fallback is discovery-only (never receives Basic Auth)
                info = probe_harbor_systeminfo(f"https://{sname}.{ns}.svc", tls_insecure=False, timeout=4)
                if not info:
                    info = probe_harbor_systeminfo(f"http://{sname}.{ns}.svc", tls_insecure=False, timeout=4)
                if not info:
                    continue
                ext_host = ""
                # Try EXT_ENDPOINT from harbor-core ConfigMap
                rc_cm, out_cm, _ = run_cmd(
                    ["kubectl", "--request-timeout=4s", "-n", ns, "get", "cm", sname, "-o", "jsonpath={.data.EXT_ENDPOINT}"],
                    timeout=6,
                )
                if rc_cm == 0 and out_cm.strip():
                    ext_host = normalize_host(out_cm.strip())
                # Fallback to Ingress host in same namespace
                if not ext_host:
                    rc_ing, out_ing, _ = run_cmd(
                        ["kubectl", "--request-timeout=4s", "-n", ns, "get", "ingress", "-o", "json"],
                        timeout=6,
                    )
                    if rc_ing == 0 and out_ing.strip():
                        try:
                            ings = json.loads(out_ing).get("items") or []
                            for ing in ings:
                                for rule in (ing.get("spec") or {}).get("rules") or []:
                                    h = normalize_host(rule.get("host") or "")
                                    if h:
                                        ext_host = h
                                        break
                                if ext_host:
                                    break
                        except Exception:
                            pass
                canonical_reg = ext_host or f"{sname}.{ns}.svc"
                register_source(
                    registry=canonical_reg,
                    endpoint_url=info["endpoint_url"],
                    name=f"集群 Harbor ({canonical_reg})",
                    provider="harbor",
                    harbor_version=info["harbor_version"],
                    tls_insecure=False,
                    allow_http_auth=False,
                    auto_discovered=True,
                    source_origin=f"k8s:{ns}/{sname}",
                )

    # 3. CMDB machine ledger hints (e.g. registry-01 -> 198.51.100.212)
    raw_hints = os.environ.get("DOOPS_IMAGE_MACHINE_HINTS") or ""
    if SCAN_HARBOR and raw_hints.strip():
        try:
            hints = json.loads(raw_hints)
        except Exception:
            hints = []
        if isinstance(hints, list):
            for hint in hints[:16]:
                if not isinstance(hint, dict):
                    continue
                addr = str(hint.get("address") or "").strip()
                mname = str(hint.get("name") or "").strip()
                if not addr:
                    continue
                host = normalize_host(addr)
                if not host or host in sources_by_registry:
                    continue
                if ONLY_REGISTRY and host != ONLY_REGISTRY:
                    continue
                # Try HTTPS (verified TLS) then unauthenticated HTTP for public discovery only
                info = probe_harbor_systeminfo(f"https://{host}", tls_insecure=False, timeout=3)
                if not info:
                    info = probe_harbor_systeminfo(f"http://{host}", tls_insecure=False, timeout=3)
                if info:
                    register_source(
                        registry=host,
                        endpoint_url=info["endpoint_url"],
                        name=f"{mname} ({host})" if mname else host,
                        provider="harbor",
                        harbor_version=info["harbor_version"],
                        tls_insecure=False,
                        allow_http_auth=False,
                        auto_discovered=True,
                        source_origin="machine_hint",
                    )

    return list(sources_by_registry.values())


def parse_image_reference(raw_ref):
    """
    Parse an OCI/Docker image reference into (registry, project, repository, tag, digest, explicit_registry).
    """
    ref = (raw_ref or "").strip()
    if not ref:
        return None
    digest = ""
    if "@" in ref:
        ref, digest = ref.split("@", 1)
    # Split tag carefully (port colon vs tag colon)
    last_slash = ref.rfind("/")
    last_colon = ref.rfind(":")
    tag = ""
    if last_colon > last_slash:
        tag = ref[last_colon + 1 :]
        ref = ref[:last_colon]
    parts = [p for p in ref.split("/") if p]
    if not parts:
        return None
    first = parts[0]
    explicit_registry = ("." in first) or (":" in first) or (first == "localhost")
    if explicit_registry and len(parts) >= 2:
        registry = normalize_host(first)
        repo_parts = parts[1:]
    else:
        registry = ""
        repo_parts = parts
    if len(repo_parts) == 1:
        project = "library"
        repository = f"library/{repo_parts[0]}"
        image_name = repo_parts[0]
    else:
        project = repo_parts[0]
        repository = "/".join(repo_parts)
        image_name = "/".join(repo_parts[1:])
    if not tag and not digest:
        tag = "latest"
    return {
        "registry": registry,
        "explicit_registry": explicit_registry,
        "project": project,
        "repository": repository,
        "image_name": image_name,
        "tag": tag or digest,
        "digest": digest,
    }


def collect_runtime_images():
    """
    Scan K8s Pods and/or local Docker/nerdctl/podman containers for running images.
    Returns list of dicts: {registry, explicit_registry, project, repository, image_name, tag, digest, workload}.
    """
    observed = []
    if not SCAN_RUNTIME:
        return observed

    # 1. Kubernetes Pods
    if shutil.which("kubectl"):
        rc, out, _ = run_cmd(["kubectl", "--request-timeout=8s", "get", "pods", "-A", "-o", "json"], timeout=15)
        if rc == 0 and out.strip():
            try:
                pods = json.loads(out).get("items") or []
            except Exception:
                pods = []
            for pod in pods:
                meta = pod.get("metadata") or {}
                ns = meta.get("namespace") or "default"
                pod_name = meta.get("name") or ""
                owners = meta.get("ownerReferences") or []
                wk_kind = "Pod"
                wk_name = pod_name
                if owners and isinstance(owners, list):
                    o0 = owners[0]
                    if isinstance(o0, dict):
                        ok = str(o0.get("kind") or "")
                        on = str(o0.get("name") or "")
                        if ok == "ReplicaSet" and "-" in on:
                            wk_kind = "Deployment"
                            wk_name = on.rsplit("-", 1)[0]
                        elif ok and on:
                            wk_kind = ok
                            wk_name = on
                status = pod.get("status") or {}
                phase = str(status.get("phase") or "")
                if phase in ("Succeeded", "Failed"):
                    continue
                digest_by_container = {}
                for cs in (status.get("containerStatuses") or []) + (status.get("initContainerStatuses") or []):
                    cname = cs.get("name") or ""
                    img_id = str(cs.get("imageID") or "")
                    if "@sha256:" in img_id:
                        digest_by_container[cname] = "sha256:" + img_id.split("@sha256:", 1)[1][:64]
                spec = pod.get("spec") or {}
                for c in (spec.get("containers") or []) + (spec.get("initContainers") or []):
                    img_ref = c.get("image") or ""
                    parsed = parse_image_reference(img_ref)
                    if not parsed:
                        continue
                    cname = c.get("name") or ""
                    if not parsed["digest"] and cname in digest_by_container:
                        parsed["digest"] = digest_by_container[cname]
                    parsed["workload"] = {
                        "namespace": ns,
                        "kind": wk_kind,
                        "name": wk_name,
                        "tag": parsed["tag"],
                    }
                    observed.append(parsed)

    # 2. Local container runtimes (Docker / nerdctl / podman) when not solely K8s or on host
    for cli in ("docker", "nerdctl", "podman"):
        if not shutil.which(cli):
            continue
        rc, out, _ = run_cmd([cli, "ps", "--format", "{{.Names}}\t{{.Image}}"], timeout=6)
        if rc != 0 or not out.strip():
            continue
        for line in out.splitlines():
            parts = line.split("\t", 1)
            if len(parts) != 2:
                continue
            cname, img_ref = parts[0].strip(), parts[1].strip()
            parsed = parse_image_reference(img_ref)
            if not parsed:
                continue
            parsed["workload"] = {
                "namespace": cli,
                "kind": "Container",
                "name": cname,
                "tag": parsed["tag"],
            }
            observed.append(parsed)
        break

    return observed


def extract_vuln_summary(artifact):
    """
    Extract Trivy / Harbor v2.0 scan_overview vulnerability counts cleanly across Harbor v2.5 - v2.14.
    """
    crit = high = med = low = 0
    scan_status = "unscanned"
    overview = artifact.get("scan_overview")
    if not isinstance(overview, dict) or not overview:
        return crit, high, med, low, scan_status
    for _, report in overview.items():
        if not isinstance(report, dict):
            continue
        st = str(report.get("scan_status") or "").lower()
        if st in ("success", "finished"):
            scan_status = "scanned"
        elif st in ("error", "failed"):
            scan_status = "failed"
        elif st:
            scan_status = st
        summary = report.get("summary")
        if isinstance(summary, dict):
            nested = summary.get("summary") if isinstance(summary.get("summary"), dict) else summary
            if isinstance(nested, dict):
                crit += int(nested.get("Critical") or nested.get("critical") or 0)
                high += int(nested.get("High") or nested.get("high") or 0)
                med += int(nested.get("Medium") or nested.get("medium") or 0)
                low += int(nested.get("Low") or nested.get("low") or 0)
    return crit, high, med, low, scan_status


def scan_harbor_source(src):
    """
    Scan one Harbor source via Harbor v2.0 API.
    Returns (registry_summary_dict, projects_list, repositories_list, check_dict).
    """
    reg = src["registry"]
    ep = src["endpoint_url"]
    tls_insecure = bool(src.get("tls_insecure", False))
    allow_http_auth = bool(src.get("allow_http_auth", False))
    auth_hdr = auth_header_for(reg, ep, allow_http_auth=allow_http_auth)
    auth_used = bool(auth_hdr)
    auth_fallback = False

    # Verify /systeminfo if version not known yet
    harbor_version = src.get("harbor_version") or ""
    if not harbor_version:
        info = probe_harbor_systeminfo(ep, tls_insecure=tls_insecure, timeout=5)
        if info:
            harbor_version = info["harbor_version"]
        else:
            check = {
                "id": f"harbor.{reg}",
                "name": f"Harbor 连通性 ({reg})",
                "category": "registry",
                "status": "critical",
                "signal_class": "incident",
                "value": "不可达",
                "detail": f"无法访问 {ep}/api/v2.0/systeminfo，请核对网络或端点地址",
            }
            reg_out = {
                **src,
                "harbor_version": "",
                "scan_status": "error",
                "last_scan_error": f"无法访问 {ep}/api/v2.0/systeminfo",
                "project_count": 0,
                "repository_count": 0,
                "tag_count": 0,
                "authenticated": False,
            }
            return reg_out, [], [], check

    # Fetch all projects (paginated)
    projects_raw = []
    page = 1
    while page <= 20:
        url = f"{ep}/api/v2.0/projects?page={page}&page_size=100"
        st, data, _, err = http_get_json(url, auth_header=auth_hdr, tls_insecure=tls_insecure, timeout=8)
        if st == 401 and auth_hdr:
            # Auth failed; fallback to public projects and record warning.
            auth_hdr = None
            auth_fallback = True
            st, data, _, err = http_get_json(url, auth_header=None, tls_insecure=tls_insecure, timeout=8)
        if st != 200 or not isinstance(data, list):
            if page == 1:
                check = {
                    "id": f"harbor.{reg}",
                    "name": f"Harbor 项目发现 ({reg})",
                    "category": "registry",
                    "status": "critical",
                    "signal_class": "incident",
                    "value": err or f"HTTP {st}",
                    "detail": f"拉取 {reg} 项目列表失败：{err or st}",
                }
                reg_out = {
                    **src,
                    "harbor_version": harbor_version,
                    "scan_status": "error",
                    "last_scan_error": f"项目列表接口失败 ({err or st})",
                    "project_count": 0,
                    "repository_count": 0,
                    "tag_count": 0,
                    "authenticated": auth_used and not auth_fallback,
                }
                return reg_out, [], [], check
            break
        if not data:
            break
        projects_raw.extend(data)
        if len(data) < 100:
            break
        page += 1

    # Fetch repositories for each project
    repo_tasks = []
    projects_meta = {}
    for p in projects_raw:
        if not isinstance(p, dict):
            continue
        pname = str(p.get("name") or "").strip()
        if not pname:
            continue
        meta = p.get("metadata") if isinstance(p.get("metadata"), dict) else {}
        is_public = str(meta.get("public") or "").lower() == "true"
        projects_meta[pname] = {
            "registry": reg,
            "project": pname,
            "public": is_public,
            "visibility": "公开" if is_public else "私有",
            "repo_count_declared": int(p.get("repo_count") or 0),
        }

    def fetch_project_repos(pname):
        out = []
        pg = 1
        q_proj = urllib.parse.quote(pname, safe="")
        while pg <= 20:
            if time.monotonic() - START_MONOTONIC > SOFT_BUDGET_SECONDS:
                break
            url = f"{ep}/api/v2.0/projects/{q_proj}/repositories?page={pg}&page_size=100"
            st, data, _, _ = http_get_json(url, auth_header=auth_hdr, tls_insecure=tls_insecure, timeout=8)
            if st != 200 or not isinstance(data, list) or not data:
                break
            for r in data:
                if isinstance(r, dict) and r.get("name"):
                    out.append((pname, r))
            if len(data) < 100:
                break
            pg += 1
        return out

    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        futs = [pool.submit(fetch_project_repos, pn) for pn in sorted(projects_meta.keys())]
        for fut in concurrent.futures.as_completed(futs):
            try:
                repo_tasks.extend(fut.result())
            except Exception:
                pass

    repo_tasks.sort(key=lambda x: str(x[1].get("name") or ""))
    truncated_repos = False
    if len(repo_tasks) > MAX_REPOS_PER_REGISTRY:
        repo_tasks = repo_tasks[:MAX_REPOS_PER_REGISTRY]
        truncated_repos = True

    def fetch_repo_artifacts(item):
        pname, r = item
        full_repo = str(r.get("name") or "").strip()
        if full_repo.startswith(pname + "/"):
            sub_repo = full_repo[len(pname) + 1 :]
        else:
            sub_repo = full_repo
        p_meta = projects_meta.get(pname, {})
        artifact_count = int(r.get("artifact_count") or 0)
        pull_count = int(r.get("pull_count") or 0)
        updated_at = str(r.get("update_time") or r.get("creation_time") or "")

        tags_out = []
        total_size = 0
        latest_tag = ""
        latest_digest = ""
        latest_pushed = updated_at
        repo_vc = repo_vh = repo_vm = repo_vl = 0
        repo_vstatus = "unscanned"

        if time.monotonic() - START_MONOTONIC < SOFT_BUDGET_SECONDS and artifact_count > 0:
            q_proj = urllib.parse.quote(pname, safe="")
            # Harbor v2.0 requires double URL-encoding for slashes inside repository names.
            q_repo = urllib.parse.quote(urllib.parse.quote(sub_repo, safe=""), safe="")
            url = (
                f"{ep}/api/v2.0/projects/{q_proj}/repositories/{q_repo}/artifacts"
                f"?page=1&page_size={MAX_TAGS_PER_REPO}&with_tag=true&with_scan_overview=true"
            )
            st, arts, _, _ = http_get_json(url, auth_header=auth_hdr, tls_insecure=tls_insecure, timeout=8)
            if st == 200 and isinstance(arts, list):
                for art in arts:
                    if not isinstance(art, dict):
                        continue
                    digest = str(art.get("digest") or "")
                    size_bytes = int(art.get("size") or 0)
                    push_time = str(art.get("push_time") or "")
                    pull_time = str(art.get("pull_time") or "")
                    extra = art.get("extra_attrs") if isinstance(art.get("extra_attrs"), dict) else {}
                    arch = str(extra.get("architecture") or "")
                    os_name = str(extra.get("os") or "")
                    vc, vh, vm, vl, vst = extract_vuln_summary(art)
                    total_size += size_bytes
                    art_tags = art.get("tags")
                    if isinstance(art_tags, list) and art_tags:
                        for tg in art_tags:
                            if not isinstance(tg, dict):
                                continue
                            tname = str(tg.get("name") or "").strip()
                            if not tname:
                                continue
                            t_push = str(tg.get("push_time") or push_time)
                            t_pull = str(tg.get("pull_time") or pull_time)
                            tags_out.append({
                                "name": tname,
                                "digest": digest,
                                "size_bytes": size_bytes,
                                "pushed_at": t_push,
                                "pulled_at": t_pull,
                                "arch": arch,
                                "os": os_name,
                                "vuln_critical": vc,
                                "vuln_high": vh,
                                "vuln_medium": vm,
                                "vuln_low": vl,
                                "scan_status": vst,
                            })
                    elif digest:
                        tags_out.append({
                            "name": digest[:19],
                            "digest": digest,
                            "size_bytes": size_bytes,
                            "pushed_at": push_time,
                            "pulled_at": pull_time,
                            "arch": arch,
                            "os": os_name,
                            "vuln_critical": vc,
                            "vuln_high": vh,
                            "vuln_medium": vm,
                            "vuln_low": vl,
                            "scan_status": vst,
                        })

        tags_out.sort(key=lambda t: t.get("pushed_at") or "", reverse=True)
        if len(tags_out) > MAX_TAGS_PER_REPO:
            tags_out = tags_out[:MAX_TAGS_PER_REPO]
        if tags_out:
            top = tags_out[0]
            latest_tag = top["name"]
            latest_digest = top["digest"]
            latest_pushed = top["pushed_at"] or latest_pushed
            repo_vc = top["vuln_critical"]
            repo_vh = top["vuln_high"]
            repo_vm = top["vuln_medium"]
            repo_vl = top["vuln_low"]
            repo_vstatus = top["scan_status"]

        return {
            "registry": reg,
            "endpoint_url": ep,
            "project": pname,
            "repository": full_repo,
            "image_name": sub_repo,
            "project_public": bool(p_meta.get("public", True)),
            "source_kind": "harbor",
            "artifact_count": artifact_count,
            "pull_count": pull_count,
            "tag_count": len(tags_out) if tags_out else artifact_count,
            "latest_tag": latest_tag,
            "latest_digest": latest_digest,
            "latest_pushed_at": latest_pushed,
            "total_size_bytes": total_size,
            "vuln_critical": repo_vc,
            "vuln_high": repo_vh,
            "vuln_medium": repo_vm,
            "vuln_low": repo_vl,
            "vuln_status": repo_vstatus,
            "running_count": 0,
            "workloads": [],
            "tags": tags_out,
        }

    repos_out = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        futs = [pool.submit(fetch_repo_artifacts, it) for it in repo_tasks]
        for fut in concurrent.futures.as_completed(futs):
            try:
                repos_out.append(fut.result())
            except Exception:
                pass

    repos_out.sort(key=lambda r: (r["project"], r["image_name"]))
    total_tags = sum(int(r.get("tag_count") or 0) for r in repos_out)

    projects_out = []
    by_proj = {}
    for pname, pm in projects_meta.items():
        by_proj[pname] = {
            "registry": reg,
            "project": pname,
            "public": pm["public"],
            "visibility": pm["visibility"],
            "repository_count": 0,
            "tag_count": 0,
            "running_count": 0,
            "vuln_high_plus": 0,
        }
    for r in repos_out:
        pe = by_proj.get(r["project"])
        if pe:
            pe["repository_count"] += 1
            pe["tag_count"] += int(r.get("tag_count") or 0)
            pe["vuln_high_plus"] += int(r.get("vuln_critical") or 0) + int(r.get("vuln_high") or 0)
    projects_out = [by_proj[k] for k in sorted(by_proj.keys())]

    status = "pass"
    detail = f"Harbor {harbor_version}：发现 {len(projects_out)} 个项目、{len(repos_out)} 个镜像仓库、{total_tags} 个版本"
    if auth_fallback:
        status = "warning"
        detail += "（托管凭据认证返回 401，已降级仅扫描公开项目，请核对绑定凭据）"
    elif not auth_used:
        detail += "（未匹配到受管仓库凭据，仅采集公开项目）"
    if truncated_repos:
        status = "warning"
        detail += f"（单源仓库上限 {MAX_REPOS_PER_REGISTRY}，已截断）"

    check = {
        "id": f"harbor.{reg}",
        "name": f"Harbor 扫描 ({reg})",
        "category": "registry",
        "status": status,
        "value": f"{len(projects_out)} 项目 / {len(repos_out)} 镜像",
        "detail": detail,
    }
    reg_out = {
        **src,
        "harbor_version": harbor_version,
        "scan_status": "warning" if status == "warning" else "ok",
        "last_scan_error": "托管凭据认证返回 401，已降级公开扫描" if auth_fallback else "",
        "project_count": len(projects_out),
        "repository_count": len(repos_out),
        "tag_count": total_tags,
        "authenticated": auth_used and not auth_fallback,
    }
    return reg_out, projects_out, repos_out, check


# --- Execute Discovery ---
sources = discover_sources() if SCAN_HARBOR else []
registries_out = []
projects_out = []
repositories_out = []
checks = []
coverage_gaps = []

if AUTH_UNSCOPED_STATE == "UNSCOPED_DENIED":
    coverage_gaps.append({
        "module": "harbor-auth",
        "reason": "HARBOR_CREDENTIAL 未声明 registry/host 绑定主机，已拒绝向未匹配或明文主机广播 Basic Auth",
        "impact": "请在托管凭据 JSON 中显式指定 registry/host 字段后仅经 HTTPS 认证扫描私有项目",
    })

for src in sources:
    reg_out, projs, repos, chk = scan_harbor_source(src)
    registries_out.append(reg_out)
    projects_out.extend(projs)
    repositories_out.extend(repos)
    checks.append(chk)

# Build fast lookup for Harbor repos to associate running workloads
repo_index = {}
harbor_projects_by_name = {}
primary_k8s_harbor = ""
for reg in registries_out:
    if str(reg.get("source_origin") or "").startswith("k8s:") and not primary_k8s_harbor:
        primary_k8s_harbor = reg["registry"]
for r in repositories_out:
    repo_index[(r["registry"], r["repository"])] = r
    harbor_projects_by_name.setdefault(r["project"], set()).add(r["registry"])

# Collect running container images and cross-reference
runtime_items = collect_runtime_images()
runtime_only_index = {}

for item in runtime_items:
    reg = item["registry"]
    repo = item["repository"]
    proj = item["project"]
    wk = item["workload"]

    matched = None
    if reg and (reg, repo) in repo_index:
        matched = repo_index[(reg, repo)]
    elif not item["explicit_registry"]:
        # Unqualified image ref (e.g. k8s-deploy/app:v1) running against cluster default Harbor mirror
        if primary_k8s_harbor and (primary_k8s_harbor, repo) in repo_index:
            matched = repo_index[(primary_k8s_harbor, repo)]
        elif proj in harbor_projects_by_name:
            for cand_reg in sorted(harbor_projects_by_name[proj]):
                if (cand_reg, repo) in repo_index:
                    matched = repo_index[(cand_reg, repo)]
                    break
    if matched is not None:
        wk_key = (wk["namespace"], wk["kind"], wk["name"], wk["tag"])
        existing_keys = {(w["namespace"], w["kind"], w["name"], w["tag"]) for w in matched["workloads"]}
        if wk_key not in existing_keys and len(matched["workloads"]) < 40:
            matched["workloads"].append(wk)
        matched["running_count"] = len(matched["workloads"])
        continue

    # Not found in scanned Harbor sources -> record as runtime-discovered image
    eff_reg = reg or ("docker.io" if proj == "library" else "cluster-local")
    if ONLY_REGISTRY and eff_reg != ONLY_REGISTRY:
        continue
    rkey = (eff_reg, repo)
    rec = runtime_only_index.get(rkey)
    if rec is None:
        rec = {
            "registry": eff_reg,
            "endpoint_url": "",
            "project": proj,
            "repository": repo,
            "image_name": item["image_name"],
            "project_public": True,
            "source_kind": "runtime",
            "artifact_count": 0,
            "pull_count": 0,
            "tag_count": 0,
            "latest_tag": item["tag"],
            "latest_digest": item["digest"],
            "latest_pushed_at": "",
            "total_size_bytes": 0,
            "vuln_critical": 0,
            "vuln_high": 0,
            "vuln_medium": 0,
            "vuln_low": 0,
            "vuln_status": "unscanned",
            "running_count": 0,
            "workloads": [],
            "tags": [],
        }
        runtime_only_index[rkey] = rec
    wk_key = (wk["namespace"], wk["kind"], wk["name"], wk["tag"])
    existing_keys = {(w["namespace"], w["kind"], w["name"], w["tag"]) for w in rec["workloads"]}
    if wk_key not in existing_keys and len(rec["workloads"]) < 40:
        rec["workloads"].append(wk)
    rec["running_count"] = len(rec["workloads"])
    existing_tags = {t["name"] for t in rec["tags"]}
    if item["tag"] and item["tag"] not in existing_tags and len(rec["tags"]) < MAX_TAGS_PER_REPO:
        rec["tags"].append({
            "name": item["tag"],
            "digest": item["digest"],
            "size_bytes": 0,
            "pushed_at": "",
            "pulled_at": "",
            "arch": "",
            "os": "",
            "vuln_critical": 0,
            "vuln_high": 0,
            "vuln_medium": 0,
            "vuln_low": 0,
            "scan_status": "unscanned",
        })
    rec["tag_count"] = len(rec["tags"])

runtime_repos = sorted(runtime_only_index.values(), key=lambda r: (r["registry"], r["project"], r["image_name"]))
repositories_out.extend(runtime_repos)

# Update project running counts & include runtime-only projects
proj_map = {(p["registry"], p["project"]): p for p in projects_out}
for r in repositories_out:
    pk = (r["registry"], r["project"])
    if pk not in proj_map:
        proj_map[pk] = {
            "registry": r["registry"],
            "project": r["project"],
            "public": r["project_public"],
            "visibility": "运行发现" if r["source_kind"] == "runtime" else ("公开" if r["project_public"] else "私有"),
            "repository_count": 0,
            "tag_count": 0,
            "running_count": 0,
            "vuln_high_plus": 0,
        }
        projects_out.append(proj_map[pk])
    if r["source_kind"] == "runtime":
        proj_map[pk]["repository_count"] += 1
        proj_map[pk]["tag_count"] += int(r.get("tag_count") or 0)
    if int(r.get("running_count") or 0) > 0:
        proj_map[pk]["running_count"] += 1

projects_out.sort(key=lambda p: (p["registry"], p["project"]))
repositories_out.sort(key=lambda r: (r["registry"], r["project"], r["image_name"]))

if SCAN_RUNTIME:
    checks.append({
        "id": "runtime.images",
        "name": "集群/容器运行镜像发现",
        "category": "runtime",
        "status": "pass",
        "value": f"{len(runtime_items)} 容器引用",
        "detail": f"共扫描 {len(runtime_items)} 条运行容器镜像引用，新增 {len(runtime_repos)} 个非 Harbor 运行镜像",
    })

if not registries_out and not repositories_out:
    checks.append({
        "id": "image.discovery",
        "name": "镜像源自动发现",
        "category": "registry",
        "status": "info",
        "signal_class": "coverage_gap",
        "value": "未发现",
        "detail": "未在当前目标探测到 Harbor 服务或运行容器镜像，可在镜像台账手动登记 Harbor 源后重试",
    })
    coverage_gaps.append({
        "module": "image-discovery",
        "reason": "当前目标未发现 Harbor 实例或运行中容器镜像",
        "impact": "未采集到 Harbor 项目或运行态容器镜像",
    })

running_repos_total = sum(1 for r in repositories_out if int(r.get("running_count") or 0) > 0)
vuln_high_total = sum(int(r.get("vuln_critical") or 0) + int(r.get("vuln_high") or 0) for r in repositories_out)
running_vuln_crit_repos = [r for r in repositories_out if int(r.get("running_count") or 0) > 0 and int(r.get("vuln_critical") or 0) > 0]
running_vuln_crit_total = sum(int(r.get("vuln_critical") or 0) for r in running_vuln_crit_repos)
tags_total = sum(int(r.get("tag_count") or 0) for r in repositories_out)

if running_vuln_crit_repos:
    top_cve_repos = sorted(running_vuln_crit_repos, key=lambda r: (-int(r.get("vuln_critical") or 0), r["image_name"]))[:6]
    checks.append({
        "id": "image.running.cve",
        "name": "运行中容器镜像严重漏洞核查",
        "category": "security",
        "status": "warning",
        "signal_class": "warning",
        "value": f"{len(running_vuln_crit_repos)} 个运行镜像含 {running_vuln_crit_total} 个严重 CVE",
        "detail": "；".join(f"{r['registry']}/{r['project']}/{r['image_name']}(严重:{r['vuln_critical']}, 高危:{r.get('vuln_high',0)}, 运行实例:{r['running_count']})" for r in top_cve_repos),
    })

overall_status = "pass"
if any(c["status"] == "critical" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks):
    overall_status = "critical"
elif any(c["status"] == "warning" and c.get("signal_class") not in ("baseline", "coverage_gap") for c in checks) or running_vuln_crit_total > 0:
    overall_status = "warning"

summary = (
    f"发现 {len(registries_out)} 个 Harbor 源、{len(projects_out)} 个项目、"
    f"{len(repositories_out)} 个镜像仓库（共 {tags_total} 个版本，{running_repos_total} 个运行中，"
    f"高危/严重漏洞 {vuln_high_total} 项，其中运行中镜像严重漏洞 {running_vuln_crit_total} 项）"
)

metrics = [
    {"key": "image_registries_total", "label": "Harbor 源数量", "value": len(registries_out), "unit": "count", "status": "pass"},
    {"key": "image_projects_total", "label": "项目数量", "value": len(projects_out), "unit": "count", "status": "pass"},
    {"key": "image_repositories_total", "label": "镜像仓库数量", "value": len(repositories_out), "unit": "count", "status": "pass"},
    {"key": "image_tags_total", "label": "镜像版本数量", "value": tags_total, "unit": "count", "status": "pass"},
    {"key": "image_running_repos_total", "label": "运行中仓库数量", "value": running_repos_total, "unit": "count", "status": "pass"},
    {"key": "image_vuln_high_total", "label": "高危漏洞数量", "value": vuln_high_total, "unit": "count", "status": "warning" if running_vuln_crit_total > 0 else ("info" if vuln_high_total > 0 else "pass")},
]

top_projects = sorted(projects_out, key=lambda p: p["repository_count"], reverse=True)[:10]
charts = []
if top_projects:
    charts.append({
        "title": "各项目镜像仓库数量 Top 10",
        "type": "bar",
        "series": [{"label": f"{p['project']} ({p['registry']})", "value": p["repository_count"]} for p in top_projects],
    })

full_ledger_payload = {
    "scanned_at": now_iso(),
    "only_registry": ONLY_REGISTRY,
    "auth_sources": sorted(set(AUTH_SOURCES)),
    "registries": registries_out,
    "projects": projects_out,
    "repositories": repositories_out,
}

# Build display artifact JSON guaranteed to stay under ARTIFACT_HARD_BYTES so
# Gateway's 256 KiB artifact cap never truncates the JSON block.
display_repos = []
for r in repositories_out:
    display_repos.append(dict(r))

artifact = {
    "target": target_identity(),
    "collected_at": full_ledger_payload["scanned_at"],
    "scanned_at": full_ledger_payload["scanned_at"],
    "status": overall_status,
    "summary": summary,
    "auth_sources": full_ledger_payload["auth_sources"],
    "metrics": metrics,
    "checks": checks,
    "charts": charts,
    "registries": registries_out,
    "projects": projects_out,
    "repositories": display_repos,
    "coverage_gaps": coverage_gaps,
}

def encoded_len(obj):
    return len(json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8"))

needs_full_trailer = False
if encoded_len(artifact) > ARTIFACT_SOFT_BYTES:
    needs_full_trailer = True
    # Stage 1: trim tags[] inside display artifact to top 2 per repo
    for r in display_repos:
        if len(r.get("tags") or []) > 2:
            r["tags"] = r["tags"][:2]
        if len(r.get("workloads") or []) > 3:
            r["workloads"] = r["workloads"][:3]
if encoded_len(artifact) > ARTIFACT_SOFT_BYTES:
    # Stage 2: drop nested tags[]/workloads[] from display artifact (kept losslessly in trailer)
    for r in display_repos:
        r["tags"] = []
        r["workloads"] = []
if encoded_len(artifact) > ARTIFACT_HARD_BYTES:
    # Stage 3: cap display_repos list to 200 (full list is still in trailer)
    artifact["repositories_truncated_for_display"] = len(display_repos)
    artifact["repositories"] = display_repos[:200]

print("## 镜像与 Harbor 资产自动发现报告")
print()
print(f"- **综合结论**：{overall_status} — {summary}")
if registries_out:
    print("- **发现 Harbor 源**：" + "、".join(f"`{r['registry']}` ({r.get('harbor_version') or r['provider']})" for r in registries_out))
print()
print("```json")
print(json.dumps(artifact, ensure_ascii=False, separators=(",", ":")))
print("```")

if needs_full_trailer:
    gz = gzip.compress(json.dumps(full_ledger_payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8"), compresslevel=6)
    b64 = base64.b64encode(gz).decode("ascii")
    print(f"<!--DOOPS_IMAGE_LEDGER_GZ:{b64}-->")
PY
