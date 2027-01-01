#!/usr/bin/env python3
"""Compatibility shim forwarding legacy scripts/dosql_exec.py calls to
dosql-read (read-only modes) or dosql-apply (write modes) backed by the
standalone static Go protocol engine `dosql-engine`."""
from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
READ_ONLY_MODES = {"inspect", "inspect_health", "explore", "query", "schema_diff", "migrate_plan", "status", "self-check"}


def _parse_mode_and_dry_run(argv: list[str]) -> tuple[str, bool]:
    mode = "query"
    dry_run = False
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg == "--mode" and i + 1 < len(argv):
            mode = argv[i + 1].strip().lower()
            i += 2
            continue
        if arg.startswith("--mode="):
            mode = arg.split("=", 1)[1].strip().lower()
            i += 1
            continue
        if arg == "--dry-run":
            dry_run = True
        i += 1
    return mode, dry_run


def main(argv: list[str] | None = None) -> int:
    args = list(sys.argv[1:] if argv is None else argv)
    mode, dry_run = _parse_mode_and_dry_run(args)
    is_read_only = mode in READ_ONLY_MODES or (mode == "migrate" and dry_run)
    if not is_read_only and os.environ.get("DOOPS_SESSION_APPLY") == "0":
        sys.stdout.write(json.dumps({
            "ok": False,
            "error": "skill_exec_apply_required: write mode requires an --apply session",
        }) + "\n")
        return 2
    target = SCRIPT_DIR / ("dosql-read" if is_read_only else "dosql-apply")
    proc = subprocess.run([str(target), *args])
    return proc.returncode


if __name__ == "__main__":
    raise SystemExit(main())
