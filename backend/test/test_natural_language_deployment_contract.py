import re
from pathlib import Path

import yaml


ROOT = Path(__file__).resolve().parents[2]
BACKEND = ROOT / "backend"
CLI = ROOT / "client" / "cmd" / "doops" / "main.go"
CI_GUIDE = ROOT / "web" / "components" / "deploy" / "cicd-guide.tsx"


def _server_implementation():
    dirs = (ROOT / "gateway" / "internal" / "server", ROOT / "agent" / "pkg" / "agentserver")
    return "\n".join(
        path.read_text(encoding="utf-8")
        for d in dirs
        for path in sorted(d.glob("*.go"))
        if not path.name.endswith("_test.go")
    )


def test_cicd_guide_snippets_follow_token_stdin_and_pinned_image_hygiene():
    ci_guide = CI_GUIDE.read_text(encoding="utf-8")

    assert not re.search(
        r"doops add(?:(?!doops (?:-session [^\n]+ )?login).)*--token",
        ci_guide,
        re.DOTALL,
    )
    assert len(re.findall(r"doops -session [^\n]+ login", ci_guide)) == 3
    assert ci_guide.count("--token-stdin") == 3
    assert '--token "$DOOPS_API_KEY"' not in ci_guide
    assert "session.token" not in ci_guide
    assert "--apply" in ci_guide
    assert ci_guide.count("--credential") >= 4
    assert ci_guide.count("optional image") == 3
    assert "<IMAGE_VERSION>" not in ci_guide
    assert "curlimages/curl" not in ci_guide
    assert "image: alpine:3.22@sha256:<PINNED_ALPINE_DIGEST>" in ci_guide
    assert "backend/scripts/install.sh" in ci_guide
    assert "dry-run" not in ci_guide


def test_release_guidance_skills_have_valid_frontmatter():
    for name in ("image-build", "shell"):
        text = (ROOT / "skill" / "agent" / name / "SKILL.md").read_text()
        metadata = yaml.safe_load(text.split("---", 2)[1])
        assert metadata["name"] == name
        assert metadata["description"]
        assert metadata["requires"] == []


def test_apply_does_not_depend_on_workspace_commit_evidence():
    server = _server_implementation()
    cli = CLI.read_text(encoding="utf-8")

    assert "doagent_apply_workspace_commit_required" not in server
    assert "validateWorkspaceCommitBinding" not in server
    assert "validateBareWorkspaceCommitBinding" not in server
    assert "workspace_commit" not in cli
    assert "Current DoOps session_id" not in server
