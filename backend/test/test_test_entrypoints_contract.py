"""Keep executable JavaScript test files connected to package test entrypoints."""

import json
import re
from collections import Counter
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
WEB_ROOT = ROOT / "web"
PACKAGE_JSON = WEB_ROOT / "package.json"
TEST_ROOTS = (WEB_ROOT / "lib", ROOT / "plugins", ROOT / "skills")
TEST_PATH = re.compile(r"(?<!\S)(?:lib|\.\./(?:plugins|skills))/[^\s]+\.test\.mjs")


def _declared_test_files() -> list[str]:
    package = json.loads(PACKAGE_JSON.read_text(encoding="utf-8"))
    declared: list[str] = []
    for name, command in package.get("scripts", {}).items():
        if name.startswith("test:"):
            for raw in TEST_PATH.findall(command):
                resolved = (WEB_ROOT / raw).resolve()
                declared.append(resolved.relative_to(ROOT).as_posix())
    return declared


def _repository_test_files() -> set[str]:
    files: set[str] = set()
    for root in TEST_ROOTS:
        if not root.is_dir():
            continue
        for path in root.rglob("*.test.mjs"):
            if "node_modules" not in path.parts:
                files.add(path.relative_to(ROOT).as_posix())
    return files


def test_every_javascript_test_file_is_declared_once_in_a_test_entrypoint():
    declared = _declared_test_files()
    declared_set = set(declared)
    repository = _repository_test_files()
    duplicates = sorted(
        path for path, count in Counter(declared).items() if count > 1
    )

    assert duplicates == [], (
        "JavaScript tests are declared more than once in package.json test:* scripts: "
        + ", ".join(duplicates)
    )
    assert repository - declared_set == set(), (
        "JavaScript tests are not reachable from package.json test:* scripts: "
        + ", ".join(sorted(repository - declared_set))
    )
    assert declared_set - repository == set(), (
        "package.json test:* scripts reference missing JavaScript tests: "
        + ", ".join(sorted(declared_set - repository))
    )
