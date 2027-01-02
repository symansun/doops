package agentserver

// selfUpgradeDockerControllerScript runs inside a short-lived sibling Docker
// container created on the host Docker Engine. It never runs inside the Agent
// container being replaced, talks directly to /var/run/docker.sock using the
// Python standard library (requiring no docker CLI inside the container),
// preserves the original container's mounts/network/env without ever logging or
// writing env payloads, verifies the replacement twice (container Running,
// pinned image ID, /app/doops-agent -version commit, and /health/ready Gateway
// tunnel readiness), writes a schemaVersion=1 durable receipt, and rolls back
// automatically to the retained backup container on any failure.
const selfUpgradeDockerControllerScript = `
import base64
import copy
import datetime
import fcntl
import http.client
import json
import os
import re
import shutil
import signal
import socket
import struct
import sys
import time
from pathlib import Path
from urllib.parse import quote, urlencode

DOCKER_SOCKET = os.environ.get("DOOPS_UPGRADE_DOCKER_SOCKET", "/var/run/docker.sock")
STATE_ROOT = Path(os.environ.get("DOOPS_UPGRADE_STATE_ROOT", "/var/lib/doops-docker-upgrades"))
DOCKER_AUTH_PATH = Path(os.environ.get("DOOPS_UPGRADE_DOCKER_AUTH", "/run/docker-auth/config.json"))
RECEIPT_CONTAINER_COPY = Path(os.environ.get("DOOPS_UPGRADE_RECEIPT_COPY", "/tmp/doops-upgrade-receipt.json"))

PHASE = os.environ["DOOPS_UPGRADE_PHASE"].strip()
OPERATION_ID = os.environ["DOOPS_UPGRADE_OPERATION_ID"].strip()
JOB_NAME = os.environ["DOOPS_UPGRADE_JOB"].strip()
CONTAINER = os.environ["DOOPS_UPGRADE_CONTAINER"].strip()
CLUSTER = os.environ["DOOPS_UPGRADE_CLUSTER"].strip()
INSTANCE = os.environ["DOOPS_UPGRADE_INSTANCE"].strip()
REQUESTED_IMAGE = os.environ["DOOPS_UPGRADE_IMAGE"].strip()
EXPECTED_COMMIT = os.environ.get("DOOPS_UPGRADE_EXPECTED_RELEASE_COMMIT", "").strip()
SOURCE_COMMIT = os.environ.get("DOOPS_UPGRADE_SOURCE_COMMIT", "").strip()
CI_URL = os.environ.get("DOOPS_UPGRADE_CI_URL", "").strip()
REQUESTER_ID = os.environ.get("DOOPS_UPGRADE_REQUESTER_ID", "").strip()
SESSION_ID = os.environ.get("DOOPS_UPGRADE_SESSION_ID", "").strip()
AUDIT_ID = os.environ.get("DOOPS_UPGRADE_AUDIT_ID", "0").strip() or "0"
ALLOW_MISSING_ROLLBACK = os.environ.get("DOOPS_UPGRADE_ALLOW_MISSING_ROLLBACK_BASELINE", "") == "1"

ROLLBACK_REVISION = int(os.environ.get("DOOPS_UPGRADE_REVISION", "0") or "0")
ROLLBACK_IMAGE_ID = os.environ.get("DOOPS_UPGRADE_ROLLBACK_IMAGE_ID", "").strip()
ROLLBACK_BACKUP_NAME = os.environ.get("DOOPS_UPGRADE_ROLLBACK_CONTAINER", "").strip()
ROLLBACK_BACKUP_ID = os.environ.get("DOOPS_UPGRADE_ROLLBACK_CONTAINER_ID", "").strip()

VERIFY_TIMEOUT_SEC = float(os.environ.get("DOOPS_UPGRADE_VERIFY_TIMEOUT_SEC", "120"))
STABILITY_DELAY_SEC = float(os.environ.get("DOOPS_UPGRADE_STABILITY_DELAY_SEC", "5"))
POLL_INTERVAL_SEC = float(os.environ.get("DOOPS_UPGRADE_POLL_INTERVAL_SEC", "2"))
DEADLINE_SEC = int(os.environ.get("DOOPS_UPGRADE_DEADLINE_SEC", "600" if PHASE == "preflight" else "1200"))

COMMIT_RE = re.compile(r"^[0-9a-f]{40}$")
DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
VERSION_RE = re.compile(r"^release=(\S+)\s+commit=([0-9a-f]{40})\s*$")


class ControllerError(RuntimeError):
    def __init__(self, category, message):
        self.category = category
        super().__init__(f"category={category} {message}")


class DockerAPIError(ControllerError):
    def __init__(self, method, path, status):
        self.status = status
        clean_path = path.split("?", 1)[0]
        super().__init__("docker_api_failed", f"docker api {method} {clean_path} HTTP {status}")


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path, timeout=120):
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self):
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def docker_request_raw(method, path, body=None, headers=None, timeout=120):
    conn = UnixHTTPConnection(DOCKER_SOCKET, timeout=timeout)
    try:
        req_headers = dict(headers or {})
        payload = None
        if body is not None:
            payload = json.dumps(body).encode("utf-8")
            req_headers.setdefault("Content-Type", "application/json")
        conn.request(method, path, payload, req_headers)
        resp = conn.getresponse()
        data = resp.read()
        if resp.status >= 400:
            # Never echo Docker error bodies: they may contain container config or env values.
            raise DockerAPIError(method, path, resp.status)
        return resp.status, data
    finally:
        conn.close()


def docker_api(method, path, body=None, headers=None, timeout=120):
    _, data = docker_request_raw(method, path, body=body, headers=headers, timeout=timeout)
    if not data:
        return None
    return json.loads(data.decode("utf-8"))


def demux_docker_stream(raw):
    if not raw:
        return b"", b""
    out = bytearray()
    err = bytearray()
    pos = 0
    total = len(raw)
    while pos + 8 <= total:
        stream_type = raw[pos]
        if stream_type not in (0, 1, 2) or raw[pos + 1:pos + 4] != b"\x00\x00\x00":
            return raw, b""
        frame_len = struct.unpack(">I", raw[pos + 4:pos + 8])[0]
        pos += 8
        if pos + frame_len > total:
            return raw, b""
        chunk = raw[pos:pos + frame_len]
        pos += frame_len
        if stream_type == 2:
            err.extend(chunk)
        else:
            out.extend(chunk)
    if pos != total:
        return raw, b""
    return bytes(out), bytes(err)


def sanitize_node_name(raw_name):
    cleaned = re.sub(r"[^A-Za-z0-9._-]+", "-", (raw_name or "").strip()).strip(".-_")
    if not cleaned:
        return "docker-host"
    return cleaned[:252]


def parse_image_ref(image):
    if "@sha256:" in image:
        repo, digest = image.rsplit("@", 1)
        return repo, "", digest
    colon = image.rfind(":")
    slash = image.rfind("/")
    if colon > slash:
        return image[:colon], image[colon + 1:], ""
    raise ControllerError("invalid_upgrade_request", "image must specify tag or digest")


def registry_host_for_image(repo):
    first = repo.split("/", 1)[0]
    if "." in first or ":" in first or first == "localhost":
        return first
    return "https://index.docker.io/v1/"


def registry_auth_header(repo):
    if not DOCKER_AUTH_PATH.is_file():
        return None
    try:
        cfg = json.loads(DOCKER_AUTH_PATH.read_text(encoding="utf-8"))
    except Exception:
        return None
    auths = cfg.get("auths") or {}
    host = registry_host_for_image(repo)
    candidates = [host, f"https://{host}", f"https://{host}/v1/", f"https://{host}/v2/"]
    entry = None
    for cand in candidates:
        if isinstance(auths.get(cand), dict) and auths[cand]:
            entry = auths[cand]
            break
    if not entry:
        return None
    auth_obj = {}
    if entry.get("username") or entry.get("password"):
        auth_obj["username"] = entry.get("username", "")
        auth_obj["password"] = entry.get("password", "")
    elif entry.get("auth"):
        try:
            decoded = base64.b64decode(entry["auth"]).decode("utf-8")
            user, _, pw = decoded.partition(":")
            auth_obj["username"] = user
            auth_obj["password"] = pw
        except Exception:
            return None
    if not auth_obj:
        return None
    return base64.b64encode(json.dumps(auth_obj).encode("utf-8")).decode("ascii")


def detect_host_info():
    info = docker_api("GET", "/info") or {}
    arch = (info.get("Architecture") or "x86_64").lower()
    if arch in ("aarch64", "arm64"):
        platform = "linux/arm64"
    else:
        platform = "linux/amd64"
    node = sanitize_node_name(info.get("Name") or "docker-host")
    return platform, node


def inspect_image_optional(ref):
    try:
        return docker_api("GET", "/images/%s/json" % quote(ref, safe=""))
    except DockerAPIError as exc:
        if exc.status == 404:
            return None
        raise


def pull_image(image, platform):
    repo, tag, digest = parse_image_ref(image)
    if digest:
        existing = inspect_image_optional(image)
        if existing is not None:
            return existing
    query = {"fromImage": repo, "tag": digest or tag, "platform": platform}
    headers = {}
    auth_val = registry_auth_header(repo)
    if auth_val:
        headers["X-Registry-Auth"] = auth_val
    _, data = docker_request_raw("POST", "/images/create?" + urlencode(query), headers=headers, timeout=300)
    for raw_line in data.splitlines():
        raw_line = raw_line.strip()
        if not raw_line:
            continue
        try:
            evt = json.loads(raw_line.decode("utf-8"))
        except Exception:
            continue
        if evt.get("error") or evt.get("errorDetail"):
            raise ControllerError("upgrade_image_pull_failed", "candidate image pull returned an error")
    info = inspect_image_optional(image)
    if info is None:
        raise ControllerError("upgrade_image_pull_failed", "pulled candidate image could not be inspected")
    return info


def resolve_runtime_digest(image, image_info):
    repo, _, digest = parse_image_ref(image)
    if DIGEST_RE.match(digest):
        return digest
    for rd in (image_info.get("RepoDigests") or []):
        if rd.startswith(repo + "@sha256:"):
            cand = rd.split("@", 1)[1]
            if DIGEST_RE.match(cand):
                return cand
    img_id = (image_info.get("Id") or "").strip()
    if DIGEST_RE.match(img_id):
        return img_id
    raise ControllerError("upgrade_image_digest_unresolved", "candidate image digest could not be resolved")


def resolve_pinned_image(image, image_info):
    repo, _, digest = parse_image_ref(image)
    if DIGEST_RE.match(digest):
        return f"{repo}@{digest}"
    for rd in (image_info.get("RepoDigests") or []):
        if rd.startswith(repo + "@sha256:"):
            cand = rd.split("@", 1)[1]
            if DIGEST_RE.match(cand):
                return f"{repo}@{cand}"
    return image


def extract_identity(config):
    env_map = {}
    for entry in (config.get("Env") or []):
        key, _, val = entry.partition("=")
        env_map[key] = val
    cmd = config.get("Cmd") or []
    result = {}
    for field in ("cluster", "instance"):
        val = env_map.get("DOOPS_GATEWAY_" + field.upper(), "").strip()
        for idx, arg in enumerate(cmd):
            if arg in ("-" + field, "--" + field) and idx + 1 < len(cmd):
                val = cmd[idx + 1].strip()
            elif arg.startswith("-" + field + "="):
                val = arg.split("=", 1)[1].strip()
            elif arg.startswith("--" + field + "="):
                val = arg.split("=", 1)[1].strip()
        result[field] = val
    return result


def extract_health_port(config):
    cmd = config.get("Cmd") or []
    port = "42222"
    for idx, arg in enumerate(cmd):
        if arg in ("-port", "--port") and idx + 1 < len(cmd):
            port = cmd[idx + 1].strip()
        elif arg.startswith("-port="):
            port = arg.split("=", 1)[1].strip()
        elif arg.startswith("--port="):
            port = arg.split("=", 1)[1].strip()
    if not port.isdigit() or not (1 <= int(port) <= 65535):
        raise ControllerError("invalid_agent_health_port", "agent health port is invalid")
    return port


def inspect_container(name_or_id):
    return docker_api("GET", "/containers/%s/json" % quote(name_or_id, safe=""))


def inspect_container_optional(name_or_id):
    try:
        return inspect_container(name_or_id)
    except DockerAPIError as exc:
        if exc.status == 404:
            return None
        raise


def exec_in_container(container_id, cmd):
    created = docker_api(
        "POST",
        "/containers/%s/exec" % quote(container_id, safe=""),
        {"AttachStdout": True, "AttachStderr": True, "Cmd": cmd},
    )
    exec_id = created["Id"]
    _, raw = docker_request_raw(
        "POST",
        "/exec/%s/start" % quote(exec_id, safe=""),
        {"Detach": False, "Tty": False},
        timeout=30,
    )
    stdout_b, stderr_b = demux_docker_stream(raw)
    status = docker_api("GET", "/exec/%s/json" % quote(exec_id, safe=""))
    exit_code = status.get("ExitCode")
    return exit_code, stdout_b.decode("utf-8", errors="replace").strip(), stderr_b.decode("utf-8", errors="replace").strip()


def parse_agent_version(text):
    match = VERSION_RE.match((text or "").strip())
    if not match:
        raise ControllerError("release_commit_unknown", "agent -version did not report a valid release commit")
    return match.group(1), match.group(2)


def probe_image_commit(image, image_info):
    probe_name = f"{JOB_NAME}-probe"
    existing = inspect_container_optional(probe_name)
    if existing is not None:
        docker_api("DELETE", "/containers/%s?force=1" % quote(existing["Id"], safe=""))
    created = docker_api(
        "POST",
        "/containers/create?" + urlencode({"name": probe_name}),
        {
            "Image": image,
            "Entrypoint": ["/app/doops-agent"],
            "Cmd": ["-version"],
            "HostConfig": {"NetworkMode": "none", "AutoRemove": False},
            "Labels": {"doops.sh/self-upgrade-probe": "true", "doops.sh/upgrade-operation-id": OPERATION_ID},
        },
    )
    probe_id = created["Id"]
    try:
        docker_api("POST", "/containers/%s/start" % quote(probe_id, safe=""))
        wait_res = docker_api("POST", "/containers/%s/wait" % quote(probe_id, safe=""), timeout=60)
        status_code = wait_res.get("StatusCode", 1)
        _, raw_logs = docker_request_raw(
            "GET",
            "/containers/%s/logs?stdout=1&stderr=1" % quote(probe_id, safe=""),
            timeout=30,
        )
        stdout_b, _ = demux_docker_stream(raw_logs)
        if status_code != 0:
            raise ControllerError("image_binary_provenance_mismatch", "candidate image -version probe exited non-zero")
        _, commit = parse_agent_version(stdout_b.decode("utf-8", errors="replace"))
    finally:
        try:
            docker_api("DELETE", "/containers/%s?force=1" % quote(probe_id, safe=""))
        except Exception:
            pass

    labels = (image_info.get("Config") or {}).get("Labels") or {}
    label_rev = (labels.get("org.opencontainers.image.revision") or "").strip()
    if label_rev and COMMIT_RE.match(label_rev) and label_rev != commit:
        raise ControllerError("image_provenance_mismatch", "image label revision disagrees with binary commit")
    if EXPECTED_COMMIT and commit != EXPECTED_COMMIT:
        raise ControllerError("upgrade_commit_mismatch", "candidate image commit does not match expected_release_commit")
    if SOURCE_COMMIT and commit != SOURCE_COMMIT:
        raise ControllerError("upgrade_commit_mismatch", "candidate image commit does not match source_commit")
    return commit


def resolve_baseline_image_and_digest(old_image_ref, old_image_id, old_image_info):
    if old_image_ref:
        try:
            pinned = resolve_pinned_image(old_image_ref, old_image_info)
            digest = resolve_runtime_digest(pinned, old_image_info)
            return pinned, digest
        except ControllerError:
            pass
    for rd in (old_image_info.get("RepoDigests") or []):
        if "@sha256:" in rd:
            cand = rd.split("@", 1)[1]
            if DIGEST_RE.match(cand):
                return rd, cand
    for rt in (old_image_info.get("RepoTags") or []):
        if rt and "<none>" not in rt and ":" in rt:
            digest = old_image_id if DIGEST_RE.match(old_image_id) else resolve_runtime_digest(rt, old_image_info)
            return rt, digest
    if DIGEST_RE.match(old_image_id):
        return old_image_ref or old_image_id, old_image_id
    raise ControllerError("rollback_baseline_image_unresolved", "current container baseline image digest could not be resolved")


def validate_target_container(original, require_baseline_image=True):
    if not original["State"].get("Running") or (original.get("HostConfig") or {}).get("AutoRemove"):
        raise ControllerError("docker_container_unrecoverable", "target container must be running and non-AutoRemove")
    labels = (original.get("Config") or {}).get("Labels") or {}
    if labels.get("com.docker.compose.project"):
        raise ControllerError("docker_compose_unsupported", "compose-managed containers require their compose controller")
    ident = extract_identity(original.get("Config") or {})
    if ident != {"cluster": CLUSTER, "instance": INSTANCE}:
        raise ControllerError("docker_identity_mismatch", "target container cluster/instance disagrees with Agent identity")
    for mount in (original.get("Mounts") or []):
        dest = (mount.get("Destination") or "").rstrip("/")
        if dest == "" or dest == "/app" or dest.startswith("/app/"):
            raise ControllerError("docker_mount_masks_release_artifact", "container mount masks /app release artifact")
    old_image_id = (original.get("Image") or "").strip()
    if require_baseline_image and not ALLOW_MISSING_ROLLBACK:
        if not old_image_id or inspect_image_optional(old_image_id) is None:
            raise ControllerError("rollback_baseline_image_unavailable", "current container baseline image is missing locally")
    return old_image_id


def build_replacement_config(original, image, image_info):
    cfg = copy.deepcopy(original.get("Config") or {})
    cfg["Image"] = image
    old_short = (original.get("Id") or "")[:12]
    if old_short and cfg.get("Hostname") == old_short:
        cfg.pop("Hostname", None)
    labels = dict(cfg.get("Labels") or {})
    labels.update(((image_info.get("Config") or {}).get("Labels") or {}))
    cfg["Labels"] = labels
    host_cfg = copy.deepcopy(original.get("HostConfig") or {})
    host_cfg["AutoRemove"] = False
    cfg["HostConfig"] = host_cfg

    networks = ((original.get("NetworkSettings") or {}).get("Networks") or {})
    endpoints = {}
    for net_name, net_cfg in networks.items():
        if net_name in ("bridge", "host", "none") or not isinstance(net_cfg, dict):
            continue
        ep = {}
        if net_cfg.get("Aliases"):
            ep["Aliases"] = [a for a in net_cfg["Aliases"] if a != old_short]
        if net_cfg.get("IPAMConfig"):
            ep["IPAMConfig"] = copy.deepcopy(net_cfg["IPAMConfig"])
        endpoints[net_name] = ep
    if endpoints:
        cfg["NetworkingConfig"] = {"EndpointsConfig": endpoints}
    return cfg


def atomic_write_json(path, payload):
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    os.chmod(path.parent, 0o700)
    tmp = path.parent / (path.name + ".tmp")
    tmp.write_text(json.dumps(payload, sort_keys=True) + "\n", encoding="utf-8")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def read_verified_store(container_dir):
    path = container_dir / "verified.json"
    if not path.is_file():
        return {"schemaVersion": 1, "release": CONTAINER, "workload": CONTAINER, "revisions": {}}
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        if isinstance(data, dict) and data.get("schemaVersion") == 1 and isinstance(data.get("revisions"), dict):
            return data
    except Exception:
        pass
    return {"schemaVersion": 1, "release": CONTAINER, "workload": CONTAINER, "revisions": {}}


def next_revision(store):
    revs = [int(k) for k in store.get("revisions", {}).keys() if str(k).isdigit()]
    return (max(revs) if revs else 0) + 1


def record_baseline(container_dir, original, baseline_image, baseline_digest, baseline_commit, node):
    store = read_verified_store(container_dir)
    revs = store["revisions"]
    existing_ids = [int(k) for k in revs.keys() if str(k).isdigit()]
    if existing_ids:
        cur_rev = max(existing_ids)
        cur_entry = revs[str(cur_rev)]
        if cur_entry.get("container_id") == original["Id"] and cur_entry.get("release_commit") == baseline_commit:
            return store, cur_rev
    rev = next_revision(store)
    revs[str(rev)] = {
        "image": baseline_image,
        "image_id": original["Image"],
        "runtime_digest": baseline_digest,
        "release_commit": baseline_commit,
        "container_id": original["Id"],
        "outcome": "succeeded",
        "phase": "baseline",
        "verification_stage": "baseline",
        "verified_at": utc_now(),
        "node": node,
    }
    atomic_write_json(container_dir / "verified.json", store)
    return store, rev


def verify_running_container(container_id, expected_image_id, expected_commit, health_port):
    deadline = time.monotonic() + VERIFY_TIMEOUT_SEC
    last_err = "replacement did not become ready before timeout"
    while time.monotonic() < deadline:
        cur = inspect_container_optional(container_id)
        if cur is None:
            raise ControllerError("replacement_missing", "replacement container disappeared during verification")
        state = cur.get("State") or {}
        if not state.get("Running"):
            raise ControllerError("replacement_exited", "replacement container exited before becoming ready")
        if cur.get("Image") != expected_image_id:
            raise ControllerError("running_artifact_mismatch", "running container image ID disagrees with expected image")
        started_at = state.get("StartedAt", "")
        restart_count = int(cur.get("RestartCount") or 0)
        rc, ver_out, _ = exec_in_container(container_id, ["/app/doops-agent", "-version"])
        if rc == 0:
            try:
                _, actual_commit = parse_agent_version(ver_out)
            except ControllerError as exc:
                last_err = str(exc)
            else:
                if actual_commit != expected_commit:
                    raise ControllerError("upgrade_commit_mismatch", "running container commit disagrees with expected commit")
                hc_rc, _, _ = exec_in_container(
                    container_id,
                    ["curl", "-fsS", "--max-time", "3", f"http://127.0.0.1:{health_port}/health/ready"],
                )
                if hc_rc == 0:
                    # Second verification pass confirms container stability across STABILITY_DELAY_SEC.
                    if STABILITY_DELAY_SEC > 0:
                        time.sleep(STABILITY_DELAY_SEC)
                    cur2 = inspect_container_optional(container_id)
                    if cur2 is None or not (cur2.get("State") or {}).get("Running"):
                        raise ControllerError("replacement_exited", "replacement container stopped during stability check")
                    if cur2.get("Image") != expected_image_id:
                        raise ControllerError("running_artifact_mismatch", "running container image changed during stability check")
                    if (cur2.get("State") or {}).get("StartedAt", "") != started_at or int(cur2.get("RestartCount") or 0) != restart_count:
                        raise ControllerError("replacement_restarted", "replacement container restarted during stability check")
                    hc_rc2, _, _ = exec_in_container(
                        container_id,
                        ["curl", "-fsS", "--max-time", "3", f"http://127.0.0.1:{health_port}/health/ready"],
                    )
                    if hc_rc2 != 0:
                        raise ControllerError("upgrade_readiness_failed", "replacement container lost readiness during stability check")
                    return actual_commit
                last_err = "agent /health/ready not yet 200"
        time.sleep(POLL_INTERVAL_SEC)
    raise ControllerError("upgrade_verification_timeout", last_err)


def prune_old_backups(keep_names):
    try:
        items = docker_api("GET", "/containers/json?all=1") or []
    except Exception:
        return
    prefix = f"/{CONTAINER}-rollback-"
    candidates = []
    for item in items:
        names = item.get("Names") or []
        if not any(n.startswith(prefix) for n in names):
            continue
        if item.get("State") == "running":
            continue
        short_names = [n.lstrip("/") for n in names]
        if any(n in keep_names for n in short_names):
            continue
        candidates.append((item.get("Created", 0), item["Id"]))
    candidates.sort(reverse=True)
    for _, cid in candidates[1:]:
        try:
            docker_api("DELETE", "/containers/%s" % quote(cid, safe=""))
        except Exception:
            pass


def prune_old_agent_images(keep_image_ids):
    """Best-effort cleanup of historical DoOps Agent images after a verified apply.

    Always preserves images referenced by any container (running or retained
    rollback backup), explicitly protected image IDs, and the two newest images
    from the same repository so the immediate rollback baseline stays available.
    """
    try:
        repo, _, _ = parse_image_ref(REQUESTED_IMAGE)
    except Exception:
        return
    protected = set(i for i in (keep_image_ids or ()) if i)
    try:
        for item in (docker_api("GET", "/containers/json?all=1") or []):
            img_id = item.get("ImageID") or ""
            if img_id:
                protected.add(img_id)
    except Exception:
        return
    try:
        images = docker_api("GET", "/images/json") or []
    except Exception:
        return
    repo_prefix = repo + ":"
    digest_prefix = repo + "@sha256:"
    candidates = []
    for img in images:
        img_id = img.get("Id") or ""
        if not img_id:
            continue
        tags = img.get("RepoTags") or []
        digests = img.get("RepoDigests") or []
        if not (
            any(t.startswith(repo_prefix) for t in tags if t)
            or any(d.startswith(digest_prefix) for d in digests if d)
        ):
            continue
        candidates.append((img.get("Created", 0), img_id))
    candidates.sort(reverse=True)
    for _, img_id in candidates[2:]:
        if img_id in protected:
            continue
        try:
            docker_api("DELETE", "/images/%s" % quote(img_id, safe=""))
        except Exception:
            pass


def write_receipt(container_dir, outcome, category="", rollback_outcome="", verification=None):
    receipt = {
        "schemaVersion": 1,
        "upgrade_operation_id": OPERATION_ID,
        "job": JOB_NAME,
        "phase": PHASE,
        "namespace": "docker",
        "release": CONTAINER,
        "workload": CONTAINER,
        "image": REQUESTED_IMAGE,
        "expected_release_commit": EXPECTED_COMMIT,
        "outcome": outcome,
        "category": category,
        "rollback_outcome": rollback_outcome,
        "requester_id": REQUESTER_ID,
        "session_id": SESSION_ID,
        "audit_id": AUDIT_ID,
        "source_commit": SOURCE_COMMIT,
        "ci_url": CI_URL,
        "verification": verification,
    }
    atomic_write_json(container_dir / "receipts" / f"{JOB_NAME}.json", receipt)
    atomic_write_json(RECEIPT_CONTAINER_COPY, receipt)
    return receipt


def make_verification(image, runtime_digest, release_commit, expected_commit, revision, container_id, node, stage):
    return {
        "upgrade_operation_id": OPERATION_ID,
        "job": JOB_NAME,
        "namespace": "docker",
        "release": CONTAINER,
        "workload": CONTAINER,
        "image": image,
        "release_commit": release_commit,
        "expected_release_commit": expected_commit,
        "outcome": "succeeded",
        "revision": revision,
        "verified_at": utc_now(),
        "podUID": container_id,
        "node": node,
        "runtimeDigest": runtime_digest,
        "verification_stage": stage,
    }


def restore_previous_container(old_id, backup_name, new_id):
    if new_id:
        cur_new = inspect_container_optional(new_id)
        if cur_new is not None:
            docker_api("DELETE", "/containers/%s?force=1" % quote(new_id, safe=""))
    old = inspect_container(old_id)
    if old.get("Name") != "/" + CONTAINER:
        docker_api("POST", "/containers/%s/rename?%s" % (quote(old_id, safe=""), urlencode({"name": CONTAINER})))
    if not (old.get("State") or {}).get("Running"):
        docker_api("POST", "/containers/%s/start" % quote(old_id, safe=""))


def check_docker_disk_space():
    min_free_bytes = int(os.environ.get("DOOPS_UPGRADE_MIN_FREE_BYTES", str(6 * 1024 * 1024 * 1024)))
    if min_free_bytes <= 0:
        return
    try:
        info = docker_api("GET", "/info") or {}
    except Exception:
        return
    root_dir = (info.get("DockerRootDir") or "").strip()
    if not root_dir or not os.path.exists(root_dir):
        return
    free_bytes = shutil.disk_usage(root_dir).free
    if free_bytes < min_free_bytes:
        free_gib = free_bytes / (1024 ** 3)
        min_gib = min_free_bytes / (1024 ** 3)
        raise ControllerError(
            "disk_space_insufficient",
            f"docker root {root_dir} has {free_gib:.1f} GiB free, below required {min_gib:.1f} GiB",
        )


def run_preflight(container_dir, platform, node):
    original = inspect_container(CONTAINER)
    validate_target_container(original)
    check_docker_disk_space()
    image_info = pull_image(REQUESTED_IMAGE, platform)
    resolve_runtime_digest(REQUESTED_IMAGE, image_info)
    probe_image_commit(REQUESTED_IMAGE, image_info)
    build_replacement_config(original, REQUESTED_IMAGE, image_info)
    extract_health_port(original.get("Config") or {})
    write_receipt(container_dir, outcome="succeeded")
    print(f"docker-self-upgrade preflight passed container={CONTAINER} image={REQUESTED_IMAGE} node={node}")


def run_apply(container_dir, platform, node):
    original = inspect_container(CONTAINER)
    old_image_id = validate_target_container(original)
    old_health_port = extract_health_port(original.get("Config") or {})
    old_rc, old_ver_out, _ = exec_in_container(original["Id"], ["/app/doops-agent", "-version"])
    if old_rc != 0:
        raise ControllerError("release_probe_failed", "cannot read baseline release commit from running container")
    _, old_commit = parse_agent_version(old_ver_out)
    old_image_ref = (original.get("Config") or {}).get("Image") or ""
    old_image_info = inspect_image_optional(old_image_id) or {}
    baseline_image, baseline_digest = resolve_baseline_image_and_digest(old_image_ref, old_image_id, old_image_info)

    image_info = pull_image(REQUESTED_IMAGE, platform)
    runtime_digest = resolve_runtime_digest(REQUESTED_IMAGE, image_info)
    pinned_image = resolve_pinned_image(REQUESTED_IMAGE, image_info)
    probe_image_commit(REQUESTED_IMAGE, image_info)
    new_cfg = build_replacement_config(original, REQUESTED_IMAGE, image_info)
    new_health_port = extract_health_port(new_cfg)

    store, baseline_rev = record_baseline(container_dir, original, baseline_image, baseline_digest, old_commit, node)

    op_suffix = JOB_NAME.split("-")[3] if len(JOB_NAME.split("-")) >= 4 else OPERATION_ID[:12]
    backup_name = f"{CONTAINER}-rollback-{op_suffix}"
    replacement_name = f"{CONTAINER}-replacement-{op_suffix}"

    state_file = container_dir / f"state-{JOB_NAME}.json"
    tx = {
        "old_id": original["Id"],
        "old_image_id": old_image_id,
        "old_commit": old_commit,
        "backup": backup_name,
        "replacement": replacement_name,
        "image": REQUESTED_IMAGE,
        "expected_release_commit": EXPECTED_COMMIT,
        "phase": "prepared",
    }
    atomic_write_json(state_file, tx)

    new_id = None
    try:
        for stale in (backup_name, replacement_name):
            stale_obj = inspect_container_optional(stale)
            if stale_obj is not None and not (stale_obj.get("State") or {}).get("Running"):
                docker_api("DELETE", "/containers/%s" % quote(stale_obj["Id"], safe=""))
        created = docker_api("POST", "/containers/create?" + urlencode({"name": replacement_name}), new_cfg)
        new_id = created["Id"]
        tx["new_id"] = new_id
        tx["phase"] = "replacing"
        atomic_write_json(state_file, tx)

        docker_api("POST", "/containers/%s/stop?t=30" % quote(original["Id"], safe=""))
        docker_api("POST", "/containers/%s/rename?%s" % (quote(original["Id"], safe=""), urlencode({"name": backup_name})))
        docker_api("POST", "/containers/%s/rename?%s" % (quote(new_id, safe=""), urlencode({"name": CONTAINER})))
        docker_api("POST", "/containers/%s/start" % quote(new_id, safe=""))

        verified_commit = verify_running_container(new_id, image_info["Id"], EXPECTED_COMMIT, new_health_port)

        store = read_verified_store(container_dir)
        new_rev = next_revision(store)
        verification = make_verification(
            REQUESTED_IMAGE, runtime_digest, verified_commit, EXPECTED_COMMIT, new_rev, new_id, node, "apply"
        )
        store["revisions"][str(new_rev)] = {
            "image": pinned_image,
            "requested_image": REQUESTED_IMAGE,
            "image_id": image_info["Id"],
            "runtime_digest": runtime_digest,
            "release_commit": verified_commit,
            "container_id": new_id,
            "backup_container": backup_name,
            "backup_container_id": original["Id"],
            "upgrade_operation_id": OPERATION_ID,
            "job": JOB_NAME,
            "phase": "apply",
            "outcome": "succeeded",
            "verification_stage": "apply",
            "verified_at": verification["verified_at"],
            "node": node,
        }
        # Also keep backup info on the baseline entry so explicit rollback can reuse it directly.
        if str(baseline_rev) in store["revisions"]:
            store["revisions"][str(baseline_rev)]["backup_container"] = backup_name
            store["revisions"][str(baseline_rev)]["backup_container_id"] = original["Id"]
        atomic_write_json(container_dir / "verified.json", store)

        tx["phase"] = "succeeded"
        atomic_write_json(state_file, tx)
        write_receipt(container_dir, outcome="succeeded", verification=verification)
        prune_old_backups({backup_name})
        prune_old_agent_images({image_info["Id"], old_image_id})
        print(f"self-upgrade complete image={REQUESTED_IMAGE} container={CONTAINER} id={new_id} revision={new_rev}")
    except BaseException as exc:
        fail_cat = exc.category if isinstance(exc, ControllerError) else "upgrade_apply_failed"
        rb_outcome = "failed"
        rb_verification = None
        try:
            restore_previous_container(original["Id"], backup_name, new_id)
            restored_commit = verify_running_container(original["Id"], old_image_id, old_commit, old_health_port)
            rb_outcome = "succeeded"
            rb_verification = make_verification(
                baseline_image, baseline_digest, restored_commit, old_commit, baseline_rev, original["Id"], node, "rollback"
            )
            tx["phase"] = "rolled_back"
            atomic_write_json(state_file, tx)
        except BaseException:
            rb_outcome = "failed"
            tx["phase"] = "rollback_failed"
            atomic_write_json(state_file, tx)
        write_receipt(
            container_dir,
            outcome="failed",
            category=fail_cat,
            rollback_outcome=rb_outcome,
            verification=rb_verification,
        )
        print(f"self-upgrade failed category={fail_cat} rollback_outcome={rb_outcome}", file=sys.stderr)
        sys.exit(1)


def run_rollback(container_dir, platform, node):
    current = inspect_container(CONTAINER)
    validate_target_container(current, require_baseline_image=False)
    cur_health_port = extract_health_port(current.get("Config") or {})

    op_suffix = JOB_NAME.split("-")[3] if len(JOB_NAME.split("-")) >= 4 else OPERATION_ID[:12]
    failed_name = f"{CONTAINER}-failed-{op_suffix}"
    replacement_name = f"{CONTAINER}-rollback-new-{op_suffix}"

    target_backup = None
    if ROLLBACK_BACKUP_ID:
        cand = inspect_container_optional(ROLLBACK_BACKUP_ID)
        if cand is not None and not (cand.get("State") or {}).get("Running"):
            if (not ROLLBACK_IMAGE_ID or cand.get("Image") == ROLLBACK_IMAGE_ID) and cand.get("Name") in (
                "/" + ROLLBACK_BACKUP_NAME, "/" + CONTAINER
            ):
                target_backup = cand

    image_info = inspect_image_optional(ROLLBACK_IMAGE_ID) if ROLLBACK_IMAGE_ID else None
    if image_info is None:
        image_info = pull_image(REQUESTED_IMAGE, platform)
    runtime_digest = resolve_runtime_digest(REQUESTED_IMAGE, image_info)
    target_image_id = image_info["Id"]

    recreated_id = None
    try:
        if target_backup is None:
            probe_image_commit(REQUESTED_IMAGE, image_info)
            rb_cfg = build_replacement_config(current, REQUESTED_IMAGE, image_info)
            rb_health_port = extract_health_port(rb_cfg)
            stale = inspect_container_optional(replacement_name)
            if stale is not None and not (stale.get("State") or {}).get("Running"):
                docker_api("DELETE", "/containers/%s" % quote(stale["Id"], safe=""))
            created = docker_api("POST", "/containers/create?" + urlencode({"name": replacement_name}), rb_cfg)
            recreated_id = created["Id"]
            restored_id = recreated_id
        else:
            rb_health_port = extract_health_port(target_backup.get("Config") or {})
            restored_id = target_backup["Id"]

        stale_failed = inspect_container_optional(failed_name)
        if stale_failed is not None and not (stale_failed.get("State") or {}).get("Running"):
            docker_api("DELETE", "/containers/%s" % quote(stale_failed["Id"], safe=""))

        docker_api("POST", "/containers/%s/stop?t=30" % quote(current["Id"], safe=""))
        docker_api("POST", "/containers/%s/rename?%s" % (quote(current["Id"], safe=""), urlencode({"name": failed_name})))
        docker_api("POST", "/containers/%s/rename?%s" % (quote(restored_id, safe=""), urlencode({"name": CONTAINER})))
        docker_api("POST", "/containers/%s/start" % quote(restored_id, safe=""))

        verified_commit = verify_running_container(restored_id, target_image_id, EXPECTED_COMMIT, rb_health_port)

        store = read_verified_store(container_dir)
        new_rev = next_revision(store)
        verification = make_verification(
            REQUESTED_IMAGE, runtime_digest, verified_commit, EXPECTED_COMMIT, new_rev, restored_id, node, "rollback"
        )
        store["revisions"][str(new_rev)] = {
            "image": REQUESTED_IMAGE,
            "image_id": target_image_id,
            "runtime_digest": runtime_digest,
            "release_commit": verified_commit,
            "container_id": restored_id,
            "upgrade_operation_id": OPERATION_ID,
            "job": JOB_NAME,
            "phase": "rollback",
            "outcome": "succeeded",
            "verification_stage": "rollback",
            "verified_at": verification["verified_at"],
            "node": node,
        }
        atomic_write_json(container_dir / "verified.json", store)
        write_receipt(container_dir, outcome="succeeded", verification=verification)
        print(f"self-upgrade rollback complete image={REQUESTED_IMAGE} container={CONTAINER} id={restored_id} revision={new_rev}")
    except BaseException as exc:
        fail_cat = exc.category if isinstance(exc, ControllerError) else "upgrade_rollback_failed"
        try:
            if recreated_id:
                if inspect_container_optional(recreated_id) is not None:
                    docker_api("DELETE", "/containers/%s?force=1" % quote(recreated_id, safe=""))
            elif target_backup is not None:
                tb = inspect_container_optional(target_backup["Id"])
                if tb is not None:
                    if (tb.get("State") or {}).get("Running"):
                        docker_api("POST", "/containers/%s/stop?t=15" % quote(tb["Id"], safe=""))
                    if tb.get("Name") == "/" + CONTAINER and ROLLBACK_BACKUP_NAME:
                        docker_api("POST", "/containers/%s/rename?%s" % (quote(tb["Id"], safe=""), urlencode({"name": ROLLBACK_BACKUP_NAME})))
            cur_after = inspect_container_optional(current["Id"])
            if cur_after is not None:
                if cur_after.get("Name") != "/" + CONTAINER:
                    docker_api("POST", "/containers/%s/rename?%s" % (quote(current["Id"], safe=""), urlencode({"name": CONTAINER})))
                if not (cur_after.get("State") or {}).get("Running"):
                    docker_api("POST", "/containers/%s/start" % quote(current["Id"], safe=""))
        except BaseException:
            pass
        write_receipt(container_dir, outcome="failed", category=fail_cat)
        print(f"self-upgrade rollback failed category={fail_cat}", file=sys.stderr)
        sys.exit(1)


def main():
    container_dir = STATE_ROOT / CONTAINER
    container_dir.mkdir(parents=True, mode=0o700, exist_ok=True)
    os.chmod(container_dir, 0o700)

    def on_deadline(_signum, _frame):
        raise ControllerError("upgrade_job_deadline_exceeded", "docker self-upgrade controller reached its deadline")

    if hasattr(signal, "SIGALRM") and DEADLINE_SEC > 0:
        signal.signal(signal.SIGALRM, on_deadline)
        signal.alarm(DEADLINE_SEC)

    lock_path = container_dir / "lock"
    lock_fd = os.open(str(lock_path), os.O_CREAT | os.O_APPEND | os.O_RDWR, 0o600)
    os.chmod(lock_path, 0o600)
    lock_file = os.fdopen(lock_fd, "a+")
    try:
        fcntl.flock(lock_file, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        write_receipt(container_dir, outcome="failed", category="upgrade_busy")
        print("category=upgrade_busy another docker self-upgrade controller holds the lock", file=sys.stderr)
        sys.exit(1)

    try:
        platform, node = detect_host_info()
        if PHASE == "preflight":
            run_preflight(container_dir, platform, node)
        elif PHASE == "apply":
            run_apply(container_dir, platform, node)
        elif PHASE == "rollback":
            run_rollback(container_dir, platform, node)
        else:
            raise ControllerError("invalid_upgrade_request", f"unknown docker upgrade phase {PHASE}")
    except SystemExit:
        raise
    except ControllerError as exc:
        write_receipt(container_dir, outcome="failed", category=exc.category)
        print(str(exc), file=sys.stderr)
        sys.exit(1)
    except Exception:
        write_receipt(container_dir, outcome="failed", category=f"upgrade_{PHASE}_failed")
        print(f"category=upgrade_{PHASE}_failed unexpected controller error", file=sys.stderr)
        sys.exit(1)
    finally:
        try:
            lock_file.close()
        except Exception:
            pass


if __name__ == "__main__":
    main()
`
