"""Offline behavioral tests for k8s diagnostic scripts (pod-logs, cluster-overview, workload-status)."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest

SCRIPTS = Path(__file__).resolve().parent
CANARY = "SYNTHETIC_K8S_SECRET_CANARY_98765"


def _make_harness(tmp_path, include_wrapper=True):
    """Copy scripts into an isolated temp root with a mock doops-shell wrapper."""
    installed = shutil.copytree(SCRIPTS, tmp_path / "scripts", ignore=shutil.ignore_patterns("__pycache__", "test_*.py"))
    wrapper = tmp_path / "mock-doops-shell"
    helper = installed / "_diagnostic.py"
    source = helper.read_text(encoding="utf-8")
    assert '["/app/doops-shell", "--argv", tool, *args]' in source
    helper.write_text(source.replace("/app/doops-shell", str(wrapper)), encoding="utf-8")

    if include_wrapper:
        wrapper.write_text(
            f"#!{sys.executable}\n"
            """
import json, os, re, sys
from pathlib import Path

assert len(sys.argv) >= 3 and sys.argv[1] == "--argv", f"expected --argv, got {sys.argv}"
argv = sys.argv[2:]
deny_raw = os.environ.get("MOCK_DENY_RULES", "")
if deny_raw:
    cmd_str = " ".join(argv)
    for rule in json.loads(deny_raw):
        if re.search(rule["match"], cmd_str):
            sys.stderr.write(f"blocked_command({rule['name']}): next: {rule['hint']}\\n")
            sys.exit(1)

with open("calls", "a", encoding="utf-8") as log:
    print(json.dumps(argv), file=log)

responses = json.loads(Path("responses").read_text(encoding="utf-8"))
for entry in responses:
    if entry["argv"] == argv:
        sys.stdout.write(entry.get("out", ""))
        sys.stderr.write(entry.get("err", ""))
        sys.exit(entry.get("code", 0))
sys.stderr.write(f"unexpected argv: {argv}\\n")
sys.exit(99)
""",
            encoding="utf-8",
        )
        wrapper.chmod(0o755)
    return installed


def _invoke(tmp_path, installed, script, args, responses=None, deny_rules=None):
    (tmp_path / "responses").write_text(json.dumps(responses or []), encoding="utf-8")
    calls_file = tmp_path / "calls"
    calls_file.write_text("", encoding="utf-8")
    env = {"PATH": str(tmp_path) + os.pathsep + os.defpath, "HOME": str(tmp_path)}
    if deny_rules:
        env["MOCK_DENY_RULES"] = json.dumps(deny_rules)
    result = subprocess.run(
        [sys.executable, "-B", str(installed / script), *args],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        timeout=10,
    )
    assert CANARY not in result.stdout + result.stderr
    calls = [json.loads(line) for line in calls_file.read_text(encoding="utf-8").splitlines() if line.strip()]
    return result, calls


@pytest.mark.parametrize(
    "bad_args",
    [
        ["-n", "apps", "--", "--help"],
        ["-n", "apps", "--", "--server=https://evil.invalid"],
        ["-n", "apps", "--", "--kubeconfig=/etc/shadow"],
        ["-n", "apps", "secret/db-credentials"],
        ["-n", "apps", "deployment/--all"],
        ["-n", "apps", "api-1", "-c", "--all-containers"],
        ["-n", "apps", "api-1", "--since", "--bad"],
        ["-n", "apps", "api-1", "--since", "0s"],
        ["-n", "apps", "api-1", "--grep", "["],
        ["-n", "-A", "api-1"],
    ],
)
def test_pod_logs_rejects_arg_injection_and_invalid_flags(tmp_path, bad_args):
    installed = _make_harness(tmp_path)
    result, calls = _invoke(tmp_path, installed, "pod-logs", bad_args)
    assert result.returncode == 2
    assert result.stdout == ""
    assert calls == []
    assert "Traceback" not in result.stderr


def test_pod_logs_fails_closed_when_doops_shell_missing(tmp_path):
    installed = _make_harness(tmp_path, include_wrapper=False)
    # Even if a raw kubectl binary exists on PATH, pod-logs must NOT fall back to it.
    fake_kubectl = tmp_path / "kubectl"
    fake_kubectl.write_text("#!/bin/sh\necho FALLBACK_LEAK\nexit 0\n", encoding="utf-8")
    fake_kubectl.chmod(0o755)
    result, _ = _invoke(tmp_path, installed, "pod-logs", ["-n", "apps", "pod/api-1"])
    assert result.returncode != 0
    assert result.stdout == ""
    assert "FALLBACK_LEAK" not in result.stdout + result.stderr
    assert "cannot start" in result.stderr


def test_pod_logs_passes_double_dash_and_collapses_lines(tmp_path):
    installed = _make_harness(tmp_path)
    expected_argv = ["kubectl", "logs", "--namespace", "apps", "--tail", "50", "--container", "app", "--since", "10m", "--", "pod/api-1"]
    result, calls = _invoke(
        tmp_path,
        installed,
        "pod-logs",
        ["-n", "apps", "pod/api-1", "-c", "app", "--tail", "50", "--since", "10m"],
        responses=[{"argv": expected_argv, "out": "line1\nline1\nline1\nline2\n", "err": "", "code": 0}],
    )
    assert result.returncode == 0
    assert calls == [expected_argv]
    data = json.loads(result.stdout)
    assert data["available"] is True
    assert data["previous"] is False
    assert data["lines"] == ["line1  [... repeated 3 times]", "line2"]


def test_pod_logs_redacts_stderr_exits_nonzero_and_does_not_retry_rbac_or_policy(tmp_path):
    installed = _make_harness(tmp_path)
    base_argv = ["kubectl", "logs", "--namespace", "apps", "--tail", "200", "--", "api-1"]
    # RBAC Forbidden with secrets in stderr: must exit non-zero, redact stderr, and NOT retry --previous.
    secret_err = (
        f"Error from server (Forbidden): pods \"api-1\" is forbidden\n"
        f"url=https://user:{CANARY}@k8s.invalid Authorization: Bearer {CANARY} password=\"{CANARY}\"\n"
    )
    result, calls = _invoke(
        tmp_path,
        installed,
        "pod-logs",
        ["-n", "apps", "api-1"],
        responses=[{"argv": base_argv, "out": "", "err": secret_err, "code": 1}],
    )
    assert result.returncode == 1
    assert result.stdout == ""
    assert calls == [base_argv]
    assert "Forbidden" in result.stderr
    assert "[REDACTED]" in result.stderr

    # Policy denial: must exit non-zero immediately without retrying --previous.
    result_deny, calls_deny = _invoke(
        tmp_path,
        installed,
        "pod-logs",
        ["-n", "apps", "api-1"],
        deny_rules=[{"name": "deny_logs", "match": r"^kubectl logs\b", "hint": "ask operator"}],
    )
    assert result_deny.returncode == 1
    assert result_deny.stdout == ""
    assert calls_deny == []
    assert "blocked_command(deny_logs)" in result_deny.stderr


def test_pod_logs_retries_previous_only_on_restart_or_empty_logs(tmp_path):
    installed = _make_harness(tmp_path)
    first_argv = ["kubectl", "logs", "--namespace", "apps", "--tail", "200", "--", "api-1"]
    prev_argv = ["kubectl", "logs", "--namespace", "apps", "--tail", "200", "--previous", "--", "api-1"]
    result, calls = _invoke(
        tmp_path,
        installed,
        "pod-logs",
        ["-n", "apps", "api-1"],
        responses=[
            {
                "argv": first_argv,
                "out": "",
                "err": 'Error from server (BadRequest): container "app" in pod "api-1" is waiting to start: CrashLoopBackOff',
                "code": 1,
            },
            {"argv": prev_argv, "out": "fatal: OOM\n", "err": "", "code": 0},
        ],
    )
    assert result.returncode == 0
    assert calls == [first_argv, prev_argv]
    data = json.loads(result.stdout)
    assert data["previous"] is True
    assert data["lines"] == ["fatal: OOM"]


def test_cluster_overview_fails_closed_when_doops_shell_missing(tmp_path):
    installed = _make_harness(tmp_path, include_wrapper=False)
    fake_kubectl = tmp_path / "kubectl"
    fake_kubectl.write_text('#!/bin/sh\necho \'{"items":[]}\'\n', encoding="utf-8")
    fake_kubectl.chmod(0o755)
    result, _ = _invoke(tmp_path, installed, "cluster-overview", ["-n", "apps"])
    assert result.returncode != 0
    assert result.stdout == ""
    assert "cannot start" in result.stderr


def test_cluster_overview_surfaces_helm_errors_and_redacts_secrets(tmp_path):
    installed = _make_harness(tmp_path)
    nodes_argv = ["kubectl", "get", "nodes", "--output", "json"]
    pods_argv = ["kubectl", "get", "pods", "--output", "json", "--namespace", "apps"]
    helm_argv = ["helm", "list", "--output", "json", "--namespace", "apps"]
    result, calls = _invoke(
        tmp_path,
        installed,
        "cluster-overview",
        ["-n", "apps"],
        responses=[
            {"argv": nodes_argv, "out": json.dumps({"items": []}), "err": "", "code": 0},
            {"argv": pods_argv, "out": json.dumps({"items": []}), "err": "", "code": 0},
            {
                "argv": helm_argv,
                "out": "",
                "err": f"Error: list: failed to list: secrets is forbidden token={CANARY}",
                "code": 1,
            },
        ],
    )
    assert result.returncode == 0
    assert calls == [nodes_argv, pods_argv, helm_argv]
    data = json.loads(result.stdout)
    assert data["helm_releases"] == []
    assert data["helm_status"] == "error"
    assert len(data["coverage_gaps"]) == 1
    gap = data["coverage_gaps"][0]
    assert gap["module"] == "helm_releases"
    assert "forbidden" in gap["reason"]
    assert "[REDACTED]" in gap["reason"]


def test_cluster_overview_exits_nonzero_on_helm_policy_denial(tmp_path):
    installed = _make_harness(tmp_path)
    nodes_argv = ["kubectl", "get", "nodes", "--output", "json"]
    pods_argv = ["kubectl", "get", "pods", "--output", "json", "--namespace", "apps"]
    result, calls = _invoke(
        tmp_path,
        installed,
        "cluster-overview",
        ["-n", "apps"],
        responses=[
            {"argv": nodes_argv, "out": json.dumps({"items": []}), "err": "", "code": 0},
            {"argv": pods_argv, "out": json.dumps({"items": []}), "err": "", "code": 0},
        ],
        deny_rules=[{"name": "deny_helm", "match": r"^helm list\b", "hint": "helm disabled by policy"}],
    )
    assert result.returncode == 1
    assert result.stdout == ""
    assert calls == [nodes_argv, pods_argv]
    assert "blocked_command(deny_helm)" in result.stderr


def test_cluster_overview_degrades_nodes_on_namespace_rbac_forbidden(tmp_path):
    installed = _make_harness(tmp_path)
    nodes_argv = ["kubectl", "get", "nodes", "--output", "json"]
    pods_argv = ["kubectl", "get", "pods", "--output", "json", "--namespace", "apps"]
    helm_argv = ["helm", "list", "--output", "json", "--namespace", "apps"]
    result, calls = _invoke(
        tmp_path,
        installed,
        "cluster-overview",
        ["-n", "apps"],
        responses=[
            {"argv": nodes_argv, "out": "", "err": 'Error from server (Forbidden): nodes is forbidden', "code": 1},
            {"argv": pods_argv, "out": json.dumps({"items": []}), "err": "", "code": 0},
            {"argv": helm_argv, "out": json.dumps([{"name": "web", "namespace": "apps", "revision": "3", "status": "deployed", "chart": "web-1.0", "app_version": "1.0"}]), "err": "", "code": 0},
        ],
    )
    assert result.returncode == 0
    assert calls == [nodes_argv, pods_argv, helm_argv]
    data = json.loads(result.stdout)
    assert data["nodes"] == []
    assert data["helm_status"] == "ok"
    assert data["helm_total"] == 1
    assert any(g["module"] == "nodes" for g in data["coverage_gaps"])


def test_workload_status_handles_omitted_replicas_and_null_container_statuses(tmp_path):
    installed = _make_harness(tmp_path)
    ns = ["--namespace", "apps", "--output", "json"]
    deploy_doc = {
        "kind": "Deployment",
        "metadata": {"name": "api", "namespace": "apps", "uid": "w1", "generation": 1},
        "spec": {"template": {"spec": {"initContainers": None, "containers": [{"name": "app", "image": "app:v1"}]}}},
        "status": {"observedGeneration": 1, "readyReplicas": 1, "updatedReplicas": 1},
    }
    rs_doc = {"items": [{"metadata": {"name": "api-rs", "namespace": "apps", "uid": "rs1", "ownerReferences": [{"kind": "Deployment", "uid": "w1", "controller": True}]}}]}
    pod_doc = {"items": [{"metadata": {"name": "api-p1", "namespace": "apps", "uid": "p1", "ownerReferences": [{"kind": "ReplicaSet", "uid": "rs1", "controller": True}]}, "status": {"phase": "Pending", "initContainerStatuses": None, "containerStatuses": None}}]}
    result, _ = _invoke(
        tmp_path,
        installed,
        "workload-status",
        ["-n", "apps", "deployment/api"],
        responses=[
            {"argv": ["kubectl", "get", "deployment", "api", *ns], "out": json.dumps(deploy_doc), "code": 0},
            {"argv": ["kubectl", "get", "replicasets", *ns], "out": json.dumps(rs_doc), "code": 0},
            {"argv": ["kubectl", "get", "pods", *ns], "out": json.dumps(pod_doc), "code": 0},
            {"argv": ["kubectl", "get", "events", "--field-selector", "type=Warning", *ns], "out": json.dumps({"items": []}), "code": 0},
        ],
    )
    assert result.returncode == 0
    data = json.loads(result.stdout)
    assert data["desired"] == 1
    assert data["pods"]["abnormalCount"] == 1
