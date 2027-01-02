"""Lock the GitHub tag-release contract.

The public repository line publishes CLI/Gateway release assets from a tag through
`.github/workflows/release.yml`; GitHub Releases is the only install/publish path.
These checks assert structure: gated by CI, immutable, verified after publishing, and
built with the same builder identity the release scripts require. Wording is not locked.
"""

import hashlib
import json
import os
import subprocess
import tarfile
from pathlib import Path

import yaml


ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github" / "workflows"
RELEASE = WORKFLOWS / "release.yml"
CI = WORKFLOWS / "ci.yml"
BUILD_CLI = ROOT / "backend" / "scripts" / "build-cli.sh"
VERIFY = ROOT / "backend" / "scripts" / "verify-published-cli-release.sh"
INSTALL = ROOT / "backend" / "scripts" / "install.sh"
PACKAGE_SKILL = ROOT / "backend" / "scripts" / "package-skill-release.sh"

# builder identity backend/scripts/build-cli.sh --all insists on
RELEASE_BUILDER = "1.26.12"

# artifacts backend/scripts/build-cli.sh --all publishes
RELEASE_ASSETS = (
    "checksums.txt",
    "doops-darwin-amd64",
    "doops-darwin-arm64",
    "doops-gateway-linux-amd64",
    "doops-linux-amd64",
    "doops-linux-arm64",
    "doops-skill.tar.gz",
    "doops-windows-amd64",
)


def load_workflow(path: Path):
    data = yaml.safe_load(path.read_text(encoding="utf-8"))
    return data


def triggers(data):
    # PyYAML resolves the YAML 1.1 key on to True.
    return data[True] if True in data else data["on"]


def steps_of(job):
    return job.get("steps", [])


def run_text(job):
    return "\n".join(str(step.get("run", "")) for step in steps_of(job))


def test_release_workflow_only_runs_for_tags_or_manual_dispatch():
    release = load_workflow(RELEASE)
    on = triggers(release)
    assert set(on) == {"push", "workflow_dispatch"}
    assert on["push"] == {"tags": ["v*"]}
    inputs = on["workflow_dispatch"]["inputs"]
    assert inputs["tag"]["required"] is True
    assert inputs["publish"]["type"] == "boolean"
    assert inputs["publish"]["default"] is False
    assert release["permissions"] == {"contents": "read"}
    assert release["concurrency"]["cancel-in-progress"] is False


def test_release_is_gated_by_the_reusable_ci_workflow():
    release = load_workflow(RELEASE)
    gate = release["jobs"]["gate"]
    assert gate["uses"] == "./.github/workflows/ci.yml"
    # A rejected tag fails in prepare; do not spend a full test run on it.
    needs = gate["needs"]
    assert needs == "prepare" or needs == ["prepare"]
    ci = load_workflow(CI)
    assert "workflow_call" in triggers(ci)
    # gitleaks scans full history on tag/dispatch events; only branch pushes and
    # pull requests carry a change range, so the release gate skips it.
    condition = ci["jobs"]["secret-scan"]["if"]
    assert "refs/tags/" in condition
    assert "github.event_name == 'pull_request'" in condition
    # The release contract tests themselves gate the release workflow.
    assert "contract-tests" in ci["jobs"]


def test_ci_checks_go_and_web_independently_without_weakening_release_gate():
    jobs = load_workflow(CI)["jobs"]
    go, web = jobs["test"], jobs["web"]
    assert "needs" not in go and "needs" not in web
    for job in (go, web):
        assert "if" not in job and "continue-on-error" not in job
    assert {step.get("working-directory") for step in steps_of(go)
            if step.get("run", "").startswith("go test ")} == {
        "agent", "gateway", "client", "client/protocol", "agent/dosql-engine", "gateway/tunnel-gateway",
    }
    assert "pnpm" not in run_text(go)
    commands = [step["run"] for step in steps_of(web) if "run" in step]
    assert [command for command in commands if command.startswith("pnpm ")] == [
        "pnpm install --frozen-lockfile",
        "pnpm test:gateway-policy",
        "pnpm test:console",        "pnpm exec tsc --noEmit",
        "pnpm build",
    ]
    for step in steps_of(web):
        assert "continue-on-error" not in step and "if" not in step
    dockerfile = (ROOT / "web" / "Dockerfile").read_text(encoding="utf-8")
    # pnpm is pinned once, in web/package.json's packageManager field. CI and the Web
    # image must activate that pin through corepack; a second hardcoded version
    # would let the two drift and hide a release-gate failure.
    package_manager = json.loads((ROOT / "web" / "package.json").read_text(encoding="utf-8"))["packageManager"]
    assert package_manager.startswith("pnpm@")
    assert "corepack enable" in commands
    for command in commands:
        if "corepack prepare pnpm@" in command:
            assert package_manager in command, command
    assert "RUN corepack enable\n" in dockerfile
    for line in dockerfile.splitlines():
        if "corepack prepare pnpm@" in line:
            assert package_manager in line, line
    assert "RUN pnpm install --frozen-lockfile\n" in dockerfile


def test_publish_requires_a_green_ci_and_stays_least_privileged():
    release = load_workflow(RELEASE)
    jobs = release["jobs"]
    assert jobs["build"]["needs"] == ["prepare", "gate"]
    publish = jobs["publish"]
    assert publish["needs"] == ["prepare", "build"]
    assert publish["permissions"] == {"contents": "write"}
    assert publish["if"] == "needs.prepare.outputs.publish == 'true'"
    runs = run_text(publish)
    assert "gh release view" in runs  # published releases are immutable
    assert "gh release create" in runs
    assert "--prerelease" in runs
    verify = jobs["verify"]
    assert verify["needs"] == ["prepare", "publish"]
    assert verify["permissions"] == {"contents": "read", "attestations": "read"}


def test_release_gate_tests_the_same_commit_as_the_asset_build():
    jobs = load_workflow(RELEASE)["jobs"]
    build_checkout = next(step for step in steps_of(jobs["build"])
                          if step.get("uses", "").startswith("actions/checkout@"))
    selected_commit = "${{ needs.prepare.outputs.commit }}"
    assert jobs["gate"]["with"]["source_commit"] == selected_commit
    assert build_checkout["with"]["ref"] == selected_commit

    ci = load_workflow(CI)
    source_input = triggers(ci)["workflow_call"]["inputs"]["source_commit"]
    assert source_input["required"] is True
    assert source_input["type"] == "string"
    checkouts = [step for job in ci["jobs"].values() for step in steps_of(job)
                 if step.get("uses", "").startswith("actions/checkout@")]
    assert checkouts
    # Release calls use the resolved tag SHA; standalone push/PR checks keep
    # their own event SHA instead of accidentally testing a default branch.
    for checkout in checkouts:
        assert checkout["with"]["ref"] == "${{ inputs.source_commit || github.sha }}"


def test_prepare_rejects_off_main_and_already_published_tags():
    runs = run_text(load_workflow(RELEASE)["jobs"]["prepare"])
    assert "refs/tags/" in runs
    assert "merge-base --is-ancestor" in runs
    assert "gh release view" in runs
    assert "GITHUB_OUTPUT" in runs


def test_build_uses_the_pinned_release_builder_and_verified_assets():
    build = load_workflow(RELEASE)["jobs"]["build"]
    setup_go = next(step for step in steps_of(build) if step.get("uses", "").startswith("actions/setup-go@"))
    assert setup_go["with"]["go-version"] == RELEASE_BUILDER
    runs = run_text(build)
    assert "backend/scripts/build-cli.sh --all" in runs
    assert "sha256sum --check --strict checksums.txt" in runs
    assert "doops.sh/cli-contract/v3" in runs
    upload = next(step for step in steps_of(build) if step.get("uses", "").startswith("actions/upload-artifact@"))
    assert upload["with"]["name"] == "release-assets"
    assert upload["with"]["if-no-files-found"] == "error"
    assert build["permissions"]["id-token"] == "write"
    assert any(step.get("uses", "").startswith("actions/attest-build-provenance@") for step in steps_of(build))


def test_verify_job_rechecks_the_published_release_and_installer():
    runs = run_text(load_workflow(RELEASE)["jobs"]["verify"])
    assert "DOOPS_RELEASE_ASSET_BASE=" in runs
    assert "backend/scripts/verify-published-cli-release.sh" in runs
    assert "gh attestation verify" in runs
    assert "backend/scripts/install.sh" in runs


def test_optional_downstream_cd_dispatch_runs_after_verify_with_zero_permissions():
    jobs = load_workflow(RELEASE)["jobs"]
    dispatch = jobs["dispatch_cd"]
    assert dispatch["needs"] == ["prepare", "verify"]
    assert dispatch["permissions"] == {}
    assert "needs.prepare.outputs.publish == 'true'" in dispatch["if"]
    assert "needs.prepare.outputs.prerelease == 'false'" in dispatch["if"]
    runs = run_text(dispatch)
    assert "CD_DISPATCH_URL" in runs
    assert "CD_DISPATCH_TOKEN" in runs
    assert "^https://" in runs
    assert "RELEASE_TAG" in runs
    assert "SOURCE_COMMIT" in runs
    assert "chmod 600" in runs
    assert "-K " in runs


def test_release_asset_names_match_the_build_script_contract():
    build_script = BUILD_CLI.read_text(encoding="utf-8")
    assert "checksums.txt" in build_script
    assert "doops-gateway" in build_script
    assert "doops-darwin" in build_script
    assert "doops-linux" in build_script
    assert "linux/amd64" in build_script
    for name in RELEASE_ASSETS:
        if name in ("checksums.txt", "doops-skill.tar.gz"):
            continue
        platform = name[len("doops-"):]
        if platform.startswith("gateway-"):
            platform = platform[len("gateway-"):]
        assert platform in build_script, name


def test_install_and_verify_scripts_use_github_release_assets_by_default():
    verify = VERIFY.read_text(encoding="utf-8")
    install = INSTALL.read_text(encoding="utf-8")
    for text in (verify, install):
        assert "DOOPS_RELEASE_ASSET_BASE" in text
    # GitHub Releases is the default; DOOPS_RELEASE_ASSET_BASE is the only mirror.
    assert 'GITHUB_RELEASE_ASSET_BASE="https://github.com/symansun/doops/releases/download"' in install
    assert 'RELEASE_ASSET_BASE="${DOOPS_RELEASE_ASSET_BASE:-${GITHUB_RELEASE_ASSET_BASE}}"' in install
    assert 'RELEASE_SOURCE="${RELEASE_ASSET_BASE}"' in install
    assert 'RELEASE_ASSET_BASE="${DOOPS_RELEASE_ASSET_BASE:-https://github.com/symansun/doops/releases/download}"' in verify


def test_build_packages_skill_bundle_and_checksums_it():
    build = load_workflow(RELEASE)["jobs"]["build"]
    runs = run_text(build)
    assert "backend/scripts/package-skill-release.sh" in runs
    package_step = next(
        step for step in steps_of(build)
        if "package-skill-release.sh" in str(step.get("run", ""))
    )
    assert package_step["env"]["DOOPS_SKILL_VERSION"] == "${{ needs.prepare.outputs.tag }}"
    assert package_step["env"]["DOOPS_SKILL_COMMIT"] == "${{ needs.prepare.outputs.commit }}"
    script = PACKAGE_SKILL.read_text(encoding="utf-8")
    assert "skills/SKILL.md" in script
    assert "backend/scripts/install.sh" in script
    assert "MANIFEST" in script
    assert "docs/*.md" not in script
    assert "doops-skill.tar.gz" in script
    assert "checksums.txt" in script
    verify_runs = run_text(load_workflow(RELEASE)["jobs"]["verify"])
    assert "doops-skill.tar.gz" in verify_runs
    assert "standalone-skill" in verify_runs
    assert 'bash "${standalone}/scripts/install.sh"' in verify_runs


def test_package_skill_release_script_builds_installer_layout(tmp_path):
    dist = tmp_path / "dist"
    dist.mkdir()
    (dist / "checksums.txt").write_text("a  doops-linux-amd64\n", encoding="utf-8")
    commit = "a" * 40
    env = {
        **dict(os.environ),
        "DOOPS_SKILL_VERSION": "v0.9.9-test",
        "DOOPS_SKILL_COMMIT": commit,
    }

    subprocess.run(["bash", str(PACKAGE_SKILL), str(dist)], env=env, check=True)
    subprocess.run(["bash", str(PACKAGE_SKILL), str(dist)], env=env, check=True)

    with tarfile.open(dist / "doops-skill.tar.gz", "r:gz") as archive:
        names = set(archive.getnames())
        manifest = archive.extractfile("MANIFEST").read().decode("utf-8")
        installer = archive.extractfile("scripts/install.sh").read().decode("utf-8")
    assert "MANIFEST" in names
    assert "skills/SKILL.md" in names
    assert "scripts/install.sh" in names
    assert not any(name == "docs" or name.startswith("docs/") for name in names)
    assert {name for name in names if name.endswith(".sql")} == set()

    assert "release=v0.9.9-test" in manifest
    assert f"commit={commit}" in manifest
    assert "contract=doops.sh/cli-contract/v3" in manifest
    # Packaged scripts/install.sh must be the real installer, not the 5-line repo wrapper.
    assert "stage_skill_bundle_archive" in installer
    assert "--from-dir" in installer
    assert 'exec bash "${ROOT_DIR}/backend/scripts/install.sh"' not in installer

    lines = (dist / "checksums.txt").read_text(encoding="utf-8").splitlines()
    assert lines[0] == "a  doops-linux-amd64"
    skill_lines = [line for line in lines if line.endswith("  doops-skill.tar.gz")]
    assert len(skill_lines) == 1


def test_unpacked_skill_bundle_installs_without_git_or_repo(tmp_path):
    dist = tmp_path / "dist"
    dist.mkdir()
    version = "v0.9.9-standalone"
    commit = "b" * 40

    platform = subprocess.run(
        ["bash", "-c", "uname -s | tr '[:upper:]' '[:lower:]'; uname -m"],
        check=True,
        text=True,
        capture_output=True,
    ).stdout.splitlines()
    arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[platform[1]]
    artifact_name = f"doops-{platform[0]}-{arch}"
    artifact = dist / artifact_name
    artifact.write_text(
        "#!/usr/bin/env bash\n"
        "set -euo pipefail\n"
        "case \"${1:-}\" in\n"
        "  version)\n"
        f"    printf 'release={version} commit={commit}\\n'\n"
        "    ;;\n"
        "  --contract)\n"
        "    printf 'doops.sh/cli-contract/v3\\n'\n"
        "    ;;\n"
        "  list)\n"
        "    ;;\n"
        "esac\n",
        encoding="utf-8",
    )
    artifact.chmod(0o755)
    cli_sha = hashlib.sha256(artifact.read_bytes()).hexdigest()
    (dist / "checksums.txt").write_text(f"{cli_sha}  {artifact_name}\n", encoding="utf-8")

    subprocess.run(
        ["bash", str(PACKAGE_SKILL), str(dist)],
        env={
            **dict(os.environ),
            "DOOPS_SKILL_VERSION": version,
            "DOOPS_SKILL_COMMIT": commit,
        },
        check=True,
    )
    skill_sha = hashlib.sha256((dist / "doops-skill.tar.gz").read_bytes()).hexdigest()

    standalone = tmp_path / "standalone-no-git"
    standalone.mkdir()
    with tarfile.open(dist / "doops-skill.tar.gz", "r:gz") as archive:
        archive.extractall(standalone)

    # Shadow git and curl so any accidental invocation fails loudly.
    fake_bin = tmp_path / "blocked-bin"
    fake_bin.mkdir()
    for tool in ("git", "curl"):
        stub = fake_bin / tool
        stub.write_text(f"#!/usr/bin/env bash\necho '{tool} must not be called' >&2\nexit 127\n", encoding="utf-8")
        stub.chmod(0o755)

    home = tmp_path / "home"
    project = tmp_path / "project"
    home.mkdir()
    project.mkdir()

    result = subprocess.run(
        [
            "bash",
            str(standalone / "scripts" / "install.sh"),
            "--version",
            version,
            "--project",
            str(project),
            "--from-dir",
            str(dist),
        ],
        cwd=standalone,
        env={
            **dict(os.environ),
            "HOME": str(home),
            "PATH": f"{fake_bin}:{os.environ['PATH']}",
        },
        text=True,
        capture_output=True,
        check=False,
    )

    assert result.returncode == 0, result.stdout + result.stderr
    assert (home / ".local" / "bin" / "doops").read_bytes() == artifact.read_bytes()
    assert (project / ".agent" / "skills" / "doops" / "SKILL.md").read_bytes() == (
        ROOT / "skill" / "doops" / "SKILL.md"
    ).read_bytes()
    assert not (project / ".agent" / "skills" / "doops" / "docs").exists()
    receipt = (home / ".local" / "share" / "doops" / "install.txt").read_text(encoding="utf-8")
    assert f"release={version}" in receipt
    assert f"skill_commit={commit}" in receipt
    assert "skill_artifact=doops-skill.tar.gz" in receipt
    assert f"skill_sha256={skill_sha}" in receipt
    assert f"source=dir:{dist.resolve()}" in receipt

    # Online standalone mode: sibling matching MANIFEST + skills/ is reused while curl
    # downloads only checksums.txt and the CLI binary (never git, never re-downloading tarball).
    online_bin = tmp_path / "online-bin"
    online_bin.mkdir()
    (online_bin / "git").write_text("#!/usr/bin/env bash\necho 'git forbidden' >&2\nexit 127\n", encoding="utf-8")
    (online_bin / "git").chmod(0o755)
    (online_bin / "curl").write_text(
        "#!/usr/bin/env bash\n"
        "set -euo pipefail\n"
        "out=''; url=''\n"
        "while [[ $# -gt 0 ]]; do\n"
        "  case \"$1\" in\n"
        "    --output) out=\"$2\"; shift 2 ;;\n"
        "    --*) shift ;;\n"
        "    *) url=\"$1\"; shift ;;\n"
        "  esac\n"
        "done\n"
        "name=\"${url##*/}\"\n"
        "if [[ \"$name\" == doops-skill.tar.gz ]]; then\n"
        "  echo 'standalone bundle should reuse local unpacked skills/' >&2\n"
        "  exit 99\n"
        "fi\n"
        "cp \"${DOOPS_TEST_DIST}/${name}\" \"${out}\"\n",
        encoding="utf-8",
    )
    (online_bin / "curl").chmod(0o755)

    online_home = tmp_path / "online-home"
    online_project = tmp_path / "online-project"
    online_home.mkdir()
    online_project.mkdir()
    online_res = subprocess.run(
        [
            "bash",
            str(standalone / "scripts" / "install.sh"),
            "--version",
            version,
            "--project",
            str(online_project),
        ],
        cwd=standalone,
        env={
            **dict(os.environ),
            "HOME": str(online_home),
            "DOOPS_TEST_DIST": str(dist),
            "PATH": f"{online_bin}:{os.environ['PATH']}",
        },
        text=True,
        capture_output=True,
        check=False,
    )
    assert online_res.returncode == 0, online_res.stdout + online_res.stderr
    assert (online_home / ".local" / "bin" / "doops").read_bytes() == artifact.read_bytes()
    assert (online_project / ".agent" / "skills" / "doops" / "SKILL.md").read_bytes() == (
        ROOT / "skill" / "doops" / "SKILL.md"
    ).read_bytes()
    online_receipt = (online_home / ".local" / "share" / "doops" / "install.txt").read_text(encoding="utf-8")
    assert "skill_artifact=doops-skill.tar.gz" in online_receipt
    assert f"skill_sha256={skill_sha}" in online_receipt
