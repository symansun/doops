import argparse
import json
import re
import subprocess
import sys


PRIVATE_FIELD = (r"[\w.-]*(?:token|password|passwd|secret|credential|signature|api[_-]?key|"
                 r"private[_-]?key|authorization|cookie|client-key-data)|sig")

LOG_TARGET_KINDS = frozenset({
    "pod", "pods", "po",
    "deployment", "deployments", "deploy",
    "statefulset", "statefulsets", "sts",
    "daemonset", "daemonsets", "ds",
    "replicaset", "replicasets", "rs",
    "job", "jobs",
})


def resource_name(value):
    label = r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?"
    if len(value) > 253 or not re.fullmatch(rf"{label}(?:\.{label})*", value):
        raise argparse.ArgumentTypeError("expected a Kubernetes resource name")
    return value


def namespace(value):
    if "." in value or len(value) > 63:
        raise argparse.ArgumentTypeError("expected a namespace name")
    return resource_name(value)


def container_name(value):
    if "." in value or len(value) > 63:
        raise argparse.ArgumentTypeError("expected a Kubernetes container name")
    return resource_name(value)


def since_duration(value):
    if len(value) > 32 or not re.fullmatch(r"(?:[0-9]+[smh])+", value) or not re.search(r"[1-9]", value):
        raise argparse.ArgumentTypeError("expected a positive duration like 5m, 1h, or 1h30m")
    return value


def log_target(value):
    if not value or value.startswith("-"):
        raise argparse.ArgumentTypeError("expected a pod name or kind/name (e.g. pod/api-1 or deployment/api)")
    if "/" in value:
        kind, _, name = value.partition("/")
        if kind not in LOG_TARGET_KINDS or not name or "/" in name:
            raise argparse.ArgumentTypeError("unsupported log target kind; expected pod, deployment, statefulset, daemonset, replicaset, or job")
        resource_name(name)
        return value
    resource_name(value)
    return value


def public_stderr(raw):
    if isinstance(raw, (bytes, bytearray)):
        text = raw.decode("utf-8", errors="replace").strip()
    else:
        text = str(raw or "").strip()
    # Structured dumps and multiline private material may contain unlabelled values.
    private = re.search(
        rf"""(?im)-----BEGIN [\w ]*PRIVATE KEY-----|\b(?:values|manifest|notes|hooks|stringData)["']?\s*[:=]|"""
        rf"""\b(?:data|config|{PRIVATE_FIELD})["']?[ \t]*[:=][ \t]*(?:$|[{{\[|>])""", text)
    if private:
        text = text[:private.start()] + "[REDACTED]"
    text = re.sub(r"(?i)([a-z][a-z0-9+.-]*://)[^/\s@]+@", r"\1[REDACTED]@", text)
    text = re.sub(r"(?i)\b(?:bearer|basic)\s+\S+", "[REDACTED]", text)
    text = re.sub(rf"""(?im)\b({PRIVATE_FIELD})["']?[ \t]*[:=][ \t]*(?:"(?:\\.|[^"\\])*(?:"|$)|'(?:[^']|'')*(?:'|$)|[^\n]*)""",
                  r"\1=[REDACTED]", text)
    text = re.sub(rf"(?i)--({PRIVATE_FIELD})\s+\S+", r"--\1 [REDACTED]", text)
    return text[:2000]


def is_policy_denied(reason):
    return bool(re.search(r"\bblocked_command\b", reason or ""))


def exec_argv(tool, *args, timeout=25):
    try:
        result = subprocess.run(["/app/doops-shell", "--argv", tool, *args], capture_output=True, timeout=timeout)
        return result.returncode, result.stdout, result.stderr, False
    except OSError as error:
        sys.exit(f"cannot start /app/doops-shell: {error.strerror}")
    except subprocess.TimeoutExpired as error:
        return 124, (error.stdout or b""), (error.stderr or b""), True


def read_json(tool, *args, timeout=25):
    operation = " ".join((tool, *args[:2]))
    rc, stdout, stderr, timed_out = exec_argv(tool, *args, timeout=timeout)
    reason = public_stderr(stderr)
    if timed_out:
        detail = f": {reason}" if reason else ""
        print(f"{operation} failed: timed out after {timeout}s{detail}", file=sys.stderr)
        sys.exit(124)
    if rc:
        print(f"{operation} failed: {reason or 'no diagnostic on stderr'}", file=sys.stderr)
        sys.exit(rc if rc > 0 else 128 - rc)
    if reason:
        print(reason, file=sys.stderr)
    try:
        return json.loads(stdout)
    except (UnicodeError, ValueError):
        sys.exit(f"{operation} returned invalid JSON")


def report(collect):
    try:
        summary = collect()
    except (KeyError, TypeError, AttributeError, ValueError):
        # Exceptions from malformed native output can quote private data.
        sys.exit("unexpected diagnostic response structure")
    print(json.dumps(summary, ensure_ascii=False, separators=(",", ":")))
