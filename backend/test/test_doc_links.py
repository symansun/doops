"""Structural checks for the self-contained operator Skill and authoritative docs.

These tests lock links, heading anchors, and size budgets, not wording. Rules are stated
once in the document that owns the topic (see Topic Ownership in AGENTS.md), so rephrasing
a rule must not fail CI.
"""

import re
from pathlib import Path
from urllib.parse import unquote


ROOT = Path(__file__).resolve().parents[2]
BACKEND = ROOT / "backend"
SKILL_DIR = ROOT / "skills" / "doops"
SKILL = SKILL_DIR / "SKILL.md"
SKILL_REFS_DIR = SKILL_DIR / "references"
SKILL_OPENAI_YAML = SKILL_DIR / "agents" / "openai.yaml"
DOCS = BACKEND / "docs"
AGENT_RULES = ROOT / "AGENTS.md"

# Guards against the Skill or its on-demand reference cards growing back into full manuals.
SKILL_MAX_BYTES = 12_000
REFERENCE_MAX_BYTES = 3_500

FENCED_BLOCK_RE = re.compile(r"(?s)```.*?```")
HEADING_RE = re.compile(r"^#{1,6}\s+(.+)$")
# `docs/NAME.md` mentions in prose or code spans, and relative markdown link targets with optional #anchor.
DOC_MENTION = re.compile(r"(?<![\w/.-])docs/([A-Za-z0-9_./-]+\.md)")
MD_LINK = re.compile(r"\]\(([^)#\s]+\.md)(?:#([^)\s]+))?\)")
SAME_DOC_ANCHOR = re.compile(r"\]\(#([^)\s]+)\)")


def _github_heading_slug(text: str) -> str:
    """Match GitHub Flavored Markdown heading slug rules (preserving consecutive hyphens)."""
    s = text.strip().lower()
    s = re.sub(r"`([^`]*)`", r"\1", s)
    s = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", s)
    # Strip punctuation while keeping word chars, CJK, whitespace, and hyphens.
    s = re.sub(r"[^\w\s\-\u4e00-\u9fff]", "", s)
    return s.replace(" ", "-")


def _heading_anchors(path: Path) -> set[str]:
    anchors: set[str] = set()
    seen: dict[str, int] = {}
    in_fence = False
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.strip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        m = HEADING_RE.match(line)
        if not m:
            continue
        base = _github_heading_slug(m.group(1))
        if not base:
            continue
        count = seen.get(base, 0)
        slug = base if count == 0 else f"{base}-{count}"
        seen[base] = count + 1
        anchors.add(slug)
    return anchors


def _strip_fences(text: str) -> str:
    return FENCED_BLOCK_RE.sub("", text)


def _check_skill_self_contained_links(path: Path) -> list[str]:
    """Validate links inside skills/doops/ strictly against the self-contained package root."""
    text = _strip_fences(path.read_text(encoding="utf-8"))
    errors: list[str] = []
    rel_src = path.relative_to(ROOT)

    for name in DOC_MENTION.findall(text):
        errors.append(f"{rel_src}: references legacy non-packaged docs/{name}")

    for target, raw_anchor in MD_LINK.findall(text):
        if target.startswith(("http://", "https://")):
            continue
        dest = (path.parent / target).resolve()
        try:
            dest.relative_to(SKILL_DIR.resolve())
        except ValueError:
            errors.append(f"{rel_src}: link escapes self-contained skills/doops/: {target}")
            continue
        if not dest.is_file():
            errors.append(f"{rel_src}: missing target {target}")
            continue
        if raw_anchor:
            anchor = unquote(raw_anchor).strip().lower()
            if anchor not in _heading_anchors(dest):
                errors.append(f"{rel_src}: missing anchor {target}#{raw_anchor}")

    own_anchors = _heading_anchors(path)
    for raw_anchor in SAME_DOC_ANCHOR.findall(text):
        anchor = unquote(raw_anchor).strip().lower()
        if anchor not in own_anchors:
            errors.append(f"{rel_src}: missing local anchor #{raw_anchor}")

    return errors


def _check_backend_doc_links(path: Path) -> list[str]:
    """Validate relative markdown file links and #anchors inside backend/docs/*.md."""
    text = _strip_fences(path.read_text(encoding="utf-8"))
    errors: list[str] = []
    rel_src = path.relative_to(ROOT)

    for target, raw_anchor in MD_LINK.findall(text):
        if target.startswith(("http://", "https://")):
            continue
        dest = (path.parent / target).resolve()
        if not dest.is_file():
            errors.append(f"{rel_src}: missing target {target}")
            continue
        if raw_anchor:
            anchor = unquote(raw_anchor).strip().lower()
            if anchor not in _heading_anchors(dest):
                errors.append(f"{rel_src}: missing anchor {target}#{raw_anchor}")

    return errors


def test_self_contained_skill_links_and_anchors():
    ref_files = sorted(SKILL_REFS_DIR.glob("*.md"))
    assert ref_files, "skills/doops/references/ must contain on-demand reference cards"
    assert SKILL_OPENAI_YAML.is_file() and SKILL_OPENAI_YAML.stat().st_size > 0
    errors = []
    for path in [SKILL, *ref_files]:
        errors.extend(_check_skill_self_contained_links(path))
    assert errors == []


def test_backend_docs_links_and_anchors():
    errors = []
    for path in sorted(DOCS.glob("*.md")):
        errors.extend(_check_backend_doc_links(path))
    assert errors == []


def test_topic_owner_documents_exist():
    rules = AGENT_RULES.read_text(encoding="utf-8")
    section = rules.split("## Topic Ownership", 1)[1].split("\n## ", 1)[0]
    owners = re.findall(r"`(backend/docs/[A-Za-z0-9_]+\.md)`", section)
    assert owners, "Topic Ownership table lists no documents"
    assert [owner for owner in owners if not (ROOT / owner).is_file()] == []


def test_skill_and_references_stay_within_size_budgets():
    assert SKILL.stat().st_size <= SKILL_MAX_BYTES
    for ref in sorted(SKILL_REFS_DIR.glob("*.md")):
        assert ref.stat().st_size <= REFERENCE_MAX_BYTES, (
            f"{ref.relative_to(ROOT)} exceeds {REFERENCE_MAX_BYTES} bytes ({ref.stat().st_size})"
        )
