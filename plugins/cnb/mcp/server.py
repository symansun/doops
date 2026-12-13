#!/usr/bin/env python3
"""Standalone zero-dependency read-only stdio MCP Server for the CNB plugin.

Runs outside DoOps Core binaries; synced to <skills_root>/cnb/mcp/server.py.
Enforces zero plaintext secret inputs and read-only CNB OpenAPI access.
"""
from __future__ import annotations

import json
import os
import sys
from pathlib import Path
from typing import Any

SCRIPT_DIR = Path(__file__).resolve().parent.parent / "scripts"
sys.path.insert(0, str(SCRIPT_DIR))
import cnb_sync  # noqa: E402

SECRET_KEYS = {
    "token", "secret", "password", "passwd", "api_key", "apikey",
    "access_token", "authorization", "private_key",
}

TOOLS = [
    {
        "name": "org_info",
        "description": "Read-only query of a CNB organization's metadata, sub-group count, and visible repository count.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["org_slug"],
            "properties": {
                "org_slug": {"type": "string"},
                "base_url": {"type": "string"},
            },
        },
    },
    {
        "name": "list_subgroups",
        "description": "Read-only paginated list of sub-organizations under a CNB organization.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["org_slug"],
            "properties": {
                "org_slug": {"type": "string"},
                "base_url": {"type": "string"},
                "page": {"type": "integer", "minimum": 1, "maximum": 100},
                "page_size": {"type": "integer", "minimum": 1, "maximum": 100},
            },
        },
    },
    {
        "name": "list_org_repos",
        "description": "Read-only paginated list of visible repositories in a CNB organization (supports descendant=all|sub and status=active|archived).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["org_slug"],
            "properties": {
                "org_slug": {"type": "string"},
                "base_url": {"type": "string"},
                "descendant": {"type": "string", "enum": ["all", "sub", "grand"]},
                "status": {"type": "string", "enum": ["active", "archived"]},
                "page": {"type": "integer", "minimum": 1, "maximum": 100},
                "page_size": {"type": "integer", "minimum": 1, "maximum": 100},
            },
        },
    },
]


def _has_secret_arg(args: dict[str, Any]) -> bool:
    for k in args:
        if k.lower() in SECRET_KEYS:
            return True
    return False


def _load_runtime_token() -> str:
    tok, _ = cnb_sync.load_cnb_token()
    if tok:
        return tok
    return os.environ.get("CNB_TOKEN", "").strip()


def handle_tool_call(name: str, args: dict[str, Any]) -> dict[str, Any]:
    if _has_secret_arg(args):
        return {"isError": True, "content": [{"type": "text", "text": "Plaintext secret arguments are forbidden."}]}
    org_slug = str(args.get("org_slug") or "").strip().strip("/")
    if not org_slug:
        return {"isError": True, "content": [{"type": "text", "text": "org_slug is required"}]}
    _, _, api_base = cnb_sync.resolve_urls(str(args.get("base_url") or "cnb.cool"))
    token = _load_runtime_token()

    if name == "org_info":
        status, data, _, err = cnb_sync.cnb_get_json(api_base, f"/{org_slug}", None, token)
        if status != 200:
            return {"isError": True, "content": [{"type": "text", "text": f"HTTP {status}: {err}"}]}
        return {"content": [{"type": "text", "text": json.dumps(data, ensure_ascii=False)}]}

    if name == "list_subgroups":
        page = int(args.get("page") or 1)
        page_size = int(args.get("page_size") or 50)
        status, data, headers, err = cnb_sync.cnb_get_json(
            api_base, f"/{org_slug}/-/sub-groups", {"page": page, "page_size": page_size}, token
        )
        if status != 200:
            return {"isError": True, "content": [{"type": "text", "text": f"HTTP {status}: {err}"}]}
        out = {"total": headers.get("x-cnb-total"), "items": data or []}
        return {"content": [{"type": "text", "text": json.dumps(out, ensure_ascii=False)}]}

    if name == "list_org_repos":
        page = int(args.get("page") or 1)
        page_size = int(args.get("page_size") or 50)
        q: dict[str, Any] = {
            "page": page,
            "page_size": page_size,
            "descendant": str(args.get("descendant") or "all"),
        }
        if args.get("status"):
            q["status"] = str(args["status"])
        status, data, headers, err = cnb_sync.cnb_get_json(api_base, f"/{org_slug}/-/repos", q, token)
        if status != 200:
            return {"isError": True, "content": [{"type": "text", "text": f"HTTP {status}: {err}"}]}
        repos = []
        for r in (data or []):
            if isinstance(r, dict):
                repos.append(
                    {
                        "id": r.get("id"),
                        "name": r.get("name"),
                        "path": r.get("path"),
                        "web_url": r.get("web_url"),
                        "visibility_level": r.get("visibility_level"),
                        "freeze": r.get("freeze"),
                        "status": r.get("status"),
                        "updated_at": r.get("updated_at"),
                    }
                )
        out = {"total": headers.get("x-cnb-total"), "items": repos}
        return {"content": [{"type": "text", "text": json.dumps(out, ensure_ascii=False)}]}

    return {"isError": True, "content": [{"type": "text", "text": f"Unknown tool: {name}"}]}


def main() -> int:
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except Exception:
            continue
        req_id = req.get("id")
        method = req.get("method")
        params = req.get("params") or {}
        if method == "initialize":
            resp = {
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "protocolVersion": "2024-11-05",
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "cnb", "version": "1.0.0"},
                },
            }
        elif method == "notifications/initialized":
            continue
        elif method == "tools/list":
            resp = {"jsonrpc": "2.0", "id": req_id, "result": {"tools": TOOLS}}
        elif method == "tools/call":
            tool_name = str(params.get("name") or "")
            tool_args = params.get("arguments") or {}
            resp = {"jsonrpc": "2.0", "id": req_id, "result": handle_tool_call(tool_name, tool_args)}
        else:
            resp = {"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": f"Method not found: {method}"}}
        sys.stdout.write(json.dumps(resp, ensure_ascii=False) + "\n")
        sys.stdout.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
