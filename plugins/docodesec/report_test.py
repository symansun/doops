import hashlib
import json
import os
import shutil
import subprocess
import tempfile
from datetime import datetime, timedelta, timezone
from pathlib import Path


def fixture(batch, count=2):
    now = datetime.now(timezone.utc)

    def stamp(hours):
        return (now + timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")

    scope = dict(cluster="lab", instance="reports", tenant="demo", repo="project-a", branch="main", revision=3,
                 producer="offline-v1", policy="review-v1", stack="Java", source="synthetic")
    issues = [dict(id=hashlib.sha256(f"case-{index}".encode()).hexdigest(), kind="dependency", group="upgrade-a",
                   evidence=f"EV-{index}", location=f"module-{index}:12", severity="high", reachability="unknown", identity="stable")
              for index in range(count)]

    def run(number, rows):
        checks = dict(dependency="complete", config="complete", secret="complete")
        if number == 11:
            del checks["dependency"]
        commit = hashlib.sha256(f"batch-{number}".encode()).hexdigest()[:40]
        return dict(run_id=f"R{number}", commit=commit, generated_at=stamp(number - 14), valid_until=stamp(8),
                    rules="v1", coverage="partial" if number == 11 else "complete", checks=checks, count=len(rows), findings=rows)

    baseline = None
    reviews = {}
    current = run(batch, issues if batch in (10, 13) else [])
    if batch in (11, 12):
        baseline = run(10, issues)
        reviews[issues[0]["id"]] = dict(state="confirmed", version=5, based_on="R10", expires_at=None, fix=None, proof=None)
        reviews[issues[1]["id"]] = dict(state="risk_accepted", version=3, based_on="R10", expires_at=stamp(-1), fix=None, proof=None)
        if batch == 12:
            proof = dict(base_commit=baseline["commit"], fix_commit="c" * 40, head_commit=current["commit"], included=True, version=5)
            reviews[issues[0]["id"]].update(state="awaiting", fix=proof["fix_commit"], proof=proof)
    if batch == 13:
        baseline = run(12, [])
        reviews[issues[0]["id"]] = dict(state="closed", version=6, based_on="R12", expires_at=None, fix="c" * 40, proof=None)
    report = dict(schema="docodesec/v1", scope=scope.copy(), current=current, baseline=baseline,
                  review_revision=batch, reviewed_at=stamp(0), reviews=reviews)
    binding = dict(scope=scope, run_id=current["run_id"], baseline_id=baseline["run_id"] if baseline else None,
                   commit=current["commit"], valid_until=stamp(6))
    return binding, report


def publish(inbox, binding, report):
    data = json.dumps(report).encode()
    binding["sha256"] = hashlib.sha256(data).hexdigest()
    (inbox / "report.json").write_bytes(data)
    (inbox / "binding.json").write_text(json.dumps(binding))


def verify(directory):
    skill = directory / "skills/docodesec"
    inbox = directory / "docodesec-inbox"
    shutil.copytree(Path(__file__).parent, skill)
    env = dict(PATH=os.environ["PATH"], DOOPS_SKILL_DIR=str(skill), DOOPS_TARGET_CLUSTER="lab", DOOPS_TARGET_INSTANCE="reports")

    def inspect():
        output = subprocess.check_output(["python3", "-B", "-c", "import server; print(server.encode(server.snapshot()))"],
                                         cwd=skill / "mcp", env=env, text=True)
        assert "private-canary" not in output
        return json.loads(output)

    def task(**inputs):
        output = subprocess.check_output(["sh", skill / "scripts/inspect.sh"], env={**env, **inputs}, text=True)
        assert output.count("```json") == 1 and "private-canary" not in output
        return json.loads(output.split("```json\n")[1].split("\n```")[0])

    def call(arguments, name="closure_preview"):
        request = dict(jsonrpc="2.0", id=1, method="tools/call", params=dict(name=name, arguments=arguments))
        return json.loads(subprocess.check_output(["python3", "-I", skill / "mcp/server.py"], env=env,
                                                  text=True, input=json.dumps(request) + "\n"))

    def rejected():
        data = inspect()
        assert data["status"] == "critical" and data["coverage_gaps"] and not data["can_report_pass"]
        assert not data["resources"] and not data["metrics"]

    rejected()
    inbox.mkdir()
    binding, report = fixture(10)
    publish(inbox, binding, report)
    assert not task()["resources"]
    run = "run_1234567890abcdef"
    batch_dir = inbox / run
    batch_dir.mkdir()
    publish(batch_dir, binding, report)
    inputs = dict(DOOPS_RUN_ID=run, DOOPS_INPUT_REPOSITORY_VERSION="project-a@" + binding["commit"], DOOPS_INPUT_REPOSITORY_BRANCH="main")
    failed_task = task(**inputs)
    assert not failed_task["resources"] and not failed_task["delivery_complete"]
    assert failed_task["run_id"] == run and failed_task["repository_version"] == inputs["DOOPS_INPUT_REPOSITORY_VERSION"]
    original = (batch_dir / "report.json").read_bytes()
    binding["delivery_id"] = "run_0000000000000000"
    publish(batch_dir, binding, report)
    assert not task(**inputs)["resources"]
    binding["delivery_id"] = run
    publish(batch_dir, binding, report)
    assert not task(**{**inputs, "DOOPS_INPUT_REPOSITORY_BRANCH": "release/qa"})["delivery_complete"]
    delivered = task(**inputs)
    assert delivered["delivery_complete"] and delivered["run_id"] == run and "合成样例" in delivered["summary"]
    assert delivered["source_run_id"] == "R10" and delivered["sha256"] == hashlib.sha256(original).hexdigest()
    assert (batch_dir / "report.json").read_bytes() == original
    publish(batch_dir, {**binding, "run_id": "R11"}, report)
    assert not task(**inputs)["resources"]
    publish(batch_dir, binding, report)
    for invalid in ("project-b@" + binding["commit"], "project-a@" + "f" * 40, "project-a@main"):
        assert not task(DOOPS_RUN_ID=run, DOOPS_INPUT_REPOSITORY_VERSION=invalid)["resources"]
    for batch in (10, 11, 12, 13):
        binding, report = fixture(batch)
        publish(inbox, binding, report)
        data = inspect()
        rows = data["resources"]
        assert len(rows) == 2 and len(data["findings"]) == 1 and not data["can_report_pass"]
        assert rows == inspect()["resources"] and sum(row["closure_candidate"] for row in rows) == int(batch == 12)
        metrics = {entry["key"]: entry["value"] for entry in data["metrics"]}
        assert len(metrics) == 7 and metrics["verified_closed"] == 0 and metrics["repo_count"] == 1
        if batch in (11, 12):
            assert metrics["confirmed_open"] == metrics["pending_review"] == 1 and metrics["excluded_active"] == 0
            assert "已到期" in rows[1]["核销预览"]
        if batch == 11:
            assert data["observed_count"] is None and rows[0]["观察"] == "未知" and data["last_complete"]["run_id"] == "R10"
        if batch == 12:
            args = dict(vuln_id=rows[0]["finding_id"], sha256=binding["sha256"])
            assert json.loads(call(args)["result"]["content"][0]["text"])["detail"]["closure_candidate"]
            assert "result" in call(args, "finding_detail")
            assert "error" in call(args, "apply") and "error" in call(dict(args, path="/tmp"))
            assert "error" in call(dict(args, sha256="f" * 64))
            env["DOOPS_TARGET_INSTANCE"] = "other"
            assert "error" in call(args)
            rejected()
            env["DOOPS_TARGET_INSTANCE"] = "reports"
        if batch == 13:
            assert "再次出现" in rows[0]["核销预览"]
        print(data["run_id"], data["summary"])
    for mutation in ("rules", "expired", "ambiguous", "partial", "version", "ancestry", "no-proof", "same-commit"):
        binding, report = fixture(12)
        current = report["current"]
        review = next(iter(report["reviews"].values()))
        if mutation == "rules":
            current["rules"] = "other"
        if mutation == "expired":
            current["valid_until"] = report["reviewed_at"]
        if mutation == "ambiguous":
            report["baseline"]["findings"][0]["identity"] = "ambiguous"
        if mutation == "partial":
            current["checks"]["config"] = "failed"
        if mutation == "version":
            review["proof"]["version"] += 1
        if mutation == "ancestry":
            review["proof"]["included"] = False
        if mutation == "no-proof":
            review["proof"] = None
        if mutation == "same-commit":
            binding["commit"] = current["commit"] = review["proof"]["head_commit"] = report["baseline"]["commit"]
        publish(inbox, binding, report)
        data = inspect()
        assert not data["can_report_pass"] and not data["resources"][0]["closure_candidate"], mutation
    for mutation in ("scope", "duplicate", "count", "unexpected", "sha", "symlink", "invalid-json"):
        binding, report = fixture(10)
        rows = report["current"]["findings"]
        if mutation == "scope":
            report["scope"]["repo"] = "private-canary"
        if mutation == "duplicate":
            rows[1] = rows[0]
        if mutation == "count":
            report["current"]["count"] = True
        if mutation == "unexpected":
            rows[0]["raw"] = "private-canary"
        publish(inbox, binding, report)
        path = inbox / "report.json"
        if mutation == "sha":
            path.write_text("private-canary")
        if mutation == "invalid-json":
            (inbox / "binding.json").write_text('{"bad":0,"bad":1}')
        if mutation == "symlink":
            path.rename(inbox / "other")
            path.symlink_to(inbox / "other")
        rejected()
        path.unlink()
    publish(inbox, *fixture(10, 0))
    assert inspect()["can_report_pass"]
    binding, report = fixture(10, 81)
    rows = report["current"]["findings"]
    for index, row in enumerate(rows):
        row["group"] = f"group-{index % 41}"
    rows[1]["id"] = rows[0]["id"][:8] + rows[1]["id"][8:]
    publish(inbox, binding, report)
    data = inspect()
    assert len(data["resources"]) == 81 and len(data["findings"]) == 41
    assert len({row["vuln_id"] for row in data["resources"]}) == 81
    binding, report = fixture(12)
    report["baseline"] = None
    report["reviews"] = {}
    publish(inbox, binding, report)
    rejected()
    binding, report = fixture(10, 15)
    key = report["current"]["findings"][0]["id"]
    report["reviews"][key] = dict(state="risk_accepted", version=1, based_on="R10", expires_at=binding["valid_until"], fix=None, proof=None)
    publish(inbox, binding, report)
    data = inspect()
    assert data["exclusions"]["风险接受"] == 1 and len(data["resources"]) == 15 and "14 项" in data["findings"][0]["title"]
    publish(inbox, *fixture(10, 1000))
    rejected()
    print("拒绝无效输入、只读 MCP、零问题和 81 项全量检查通过")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temporary:
        verify(Path(temporary))
