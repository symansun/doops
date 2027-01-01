#!/usr/bin/env python3
"""Thin zero-credential stdio MCP Server packaged inside the DoSql plugin.

This long-lived MCP server NEVER receives or touches plaintext credentials or
static DOOPS_CRED_FILE_* files. Instead, every tool call accepts a managed
DoOps credential resource name (`credential`) and delegates execution through
the Agent's audited 0600 local Unix Domain Socket broker (`/skill-exec`),
which performs:
  - session ApplyMode enforcement (dosql-apply blocked in read-only sessions)
  - Gateway AuthorizeCredentialUse + per-call 0600 opaque lease
  - subprocess-only DOOPS_CRED_FILE_DB injection into dosql-engine
  - immediate zero-fill shred & multi-encoding output redaction
"""
from __future__ import annotations

import http.client
import json
import os
import re
import socket
import subprocess
import sys
from pathlib import Path
from typing import Any

SCRIPT_DIR = Path(__file__).resolve().parent.parent / "scripts"

SECRET_ARG_KEYS = {
    "password", "passwd", "pwd", "secret", "token", "connection_uri", "dsn", "uri", "url",
}
CRED_NAME_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{0,127}$")
SESSION_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")

TOOLS = [
    {
        "name": "explore",
        "description": "Read-only exploration of databases and tables/collections using a managed DoOps database credential name.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["credential"],
            "properties": {
                "credential": {"type": "string", "description": "Active DoOps managed credential name bound to this target (never a password/URI)."},
                "database": {"type": "string", "description": "Optional business database name for shared-instance credentials."},
                "keywords": {"type": "string", "description": "Optional comma-separated table/comment filter keywords."},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "max_rows": {"type": "integer", "minimum": 1, "maximum": 2000},
            },
        },
    },
    {
        "name": "query",
        "description": "Execute a strictly read-only SQL query (SELECT/SHOW/DESCRIBE/EXPLAIN) or structured MongoDB read command with engine-enforced read-only transaction.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["credential", "sql"],
            "properties": {
                "credential": {"type": "string", "description": "Active DoOps managed credential name bound to this target."},
                "sql": {"type": "string", "description": "Read-only SQL statement (or JSON command for MongoDB)."},
                "database": {"type": "string", "description": "Optional target database name for shared-instance credentials."},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "max_rows": {"type": "integer", "minimum": 1, "maximum": 2000},
            },
        },
    },
    {
        "name": "inspect_health",
        "description": "Run a read-only database connectivity, version, and latency health check.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "credential": {"type": "string", "description": "Optional active DoOps managed credential name bound to this target."},
                "database": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "warn_ms": {"type": "integer", "minimum": 50, "maximum": 10000},
            },
        },
    },
    {
        "name": "schema_diff",
        "description": "Compare CREATE TABLE definitions in a workspace SQL file against the live database (read-only).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["credential", "file"],
            "properties": {
                "credential": {"type": "string"},
                "file": {"type": "string", "description": "Relative or workspace-confined .sql schema file path."},
                "database": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
            },
        },
    },
    {
        "name": "migrate_plan",
        "description": "Validate a workspace SQL migrations directory with SHA-256 checksums and read-only ledger status (zero DDL).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["dir"],
            "properties": {
                "dir": {"type": "string", "description": "Workspace-confined migrations directory path."},
                "credential": {"type": "string", "description": "Optional managed credential name to compare against live ledger read-only."},
                "database": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "allow_destructive": {"type": "boolean"},
            },
        },
    },
    {
        "name": "execute",
        "description": "Execute controlled DML/DDL SQL statements with safety guardrails (requires --apply session).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["credential", "sql"],
            "properties": {
                "credential": {"type": "string"},
                "sql": {"type": "string"},
                "database": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "dry_run": {"type": "boolean"},
                "allow_destructive": {"type": "boolean"},
                "allow_unsafe_dml": {"type": "boolean"},
            },
        },
    },
    {
        "name": "migrate_apply",
        "description": "Apply versioned SQL migrations from a workspace directory and record SHA-256 checksums (requires --apply session).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["credential", "dir"],
            "properties": {
                "credential": {"type": "string"},
                "dir": {"type": "string"},
                "database": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "allow_destructive": {"type": "boolean"},
                "allow_unsafe_dml": {"type": "boolean"},
            },
        },
    },
]

APPLY_TOOLS = {"execute", "migrate_apply"}


class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: str, timeout: float = 150.0) -> None:
        super().__init__("doops.local", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


def _reject_secret_args(arguments: Any, path: str = "") -> str | None:
    if isinstance(arguments, dict):
        for k, v in arguments.items():
            kl = str(k).lower()
            if (
                kl in SECRET_ARG_KEYS
                or "password" in kl
                or "passwd" in kl
                or "secret" in kl
                or "token" in kl
                or "private_key" in kl
            ):
                return f"plaintext_secret_forbidden: argument {path + str(k)!r} is not allowed; pass managed DoOps credential name via 'credential'"
            if err := _reject_secret_args(v, f"{path}{k}."):
                return err
    elif isinstance(arguments, list):
        for idx, item in enumerate(arguments):
            if err := _reject_secret_args(item, f"{path}[{idx}]."):
                return err
    return None


def _resolve_bound_session_id() -> tuple[str | None, str | None]:
    """Derive the active DoOps session ID from cwd relative to workspace root,
    mirroring boundSessionFromWorkingDirectory() in k8s_mcp_stdio.go."""
    explicit = os.environ.get("DOOPS_SESSION_ID", "").strip()
    if explicit and SESSION_ID_RE.match(explicit):
        return explicit, None
    base_raw = os.environ.get("DOOPS_WORKSPACE_ROOT_BASE", "").strip() or "/root/ws"
    try:
        base = os.path.realpath(base_raw)
        cwd = os.path.realpath(os.getcwd())
        rel = os.path.relpath(cwd, base)
    except OSError as exc:
        return None, f"session_binding_unavailable: {exc}"
    if rel in ("", ".") or rel.startswith("..") or os.sep in rel or not SESSION_ID_RE.match(rel):
        return None, "session_binding_unavailable: MCP working directory is not a bound DoOps session workspace"
    return rel, None


def _clamp_int(val: Any, default: int, lo: int, hi: int) -> int:
    if val is None or val == "":
        return default
    try:
        return max(lo, min(hi, int(val)))
    except (TypeError, ValueError):
        return default


def _build_engine_invocation(name: str, arguments: dict[str, Any]) -> tuple[str, list[str], int, str | None]:
    engine = str(arguments.get("engine", "auto") or "auto").strip()
    database = str(arguments.get("database", "") or "").strip()
    max_rows = _clamp_int(arguments.get("max_rows"), 200, 1, 2000)
    warn_ms = _clamp_int(arguments.get("warn_ms"), 500, 50, 10000)
    allow_destructive = bool(arguments.get("allow_destructive", False))
    allow_unsafe_dml = bool(arguments.get("allow_unsafe_dml", False))

    script = "scripts/dosql-apply" if name in APPLY_TOOLS else "scripts/dosql-read"
    timeout_sec = 120 if name in APPLY_TOOLS else 60
    args: list[str] = ["--engine", engine, "--timeout", str(timeout_sec)]
    if database:
        args.extend(["--database", database])

    if name == "inspect_health":
        args = ["--mode", "inspect", "--warn-ms", str(warn_ms), *args]
    elif name == "explore":
        args = ["--mode", "explore", "--max-rows", str(max_rows), *args]
        kw = str(arguments.get("keywords", "") or "").strip()
        if kw:
            args.extend(["--keywords", kw])
    elif name == "query":
        sql = str(arguments.get("sql", "") or "")
        if not sql.strip():
            return "", [], 0, "sql is required"
        args = ["--mode", "query", "--sql", sql, "--max-rows", str(max_rows), *args]
    elif name == "schema_diff":
        file_path = str(arguments.get("file", "") or "").strip()
        if not file_path:
            return "", [], 0, "file is required"
        args = ["--mode", "schema_diff", "--file", file_path, *args]
    elif name == "migrate_plan":
        dir_path = str(arguments.get("dir", "") or "").strip()
        if not dir_path:
            return "", [], 0, "dir is required"
        args = ["--mode", "migrate_plan", "--dir", dir_path, "--dry-run", *args]
        if allow_destructive:
            args.append("--allow-destructive")
    elif name == "execute":
        sql = str(arguments.get("sql", "") or "")
        if not sql.strip():
            return "", [], 0, "sql is required"
        args = ["--mode", "execute", "--sql", sql, *args]
        if bool(arguments.get("dry_run", False)):
            args.append("--dry-run")
        if allow_destructive:
            args.append("--allow-destructive")
        if allow_unsafe_dml:
            args.append("--allow-unsafe-dml")
    elif name == "migrate_apply":
        dir_path = str(arguments.get("dir", "") or "").strip()
        if not dir_path:
            return "", [], 0, "dir is required"
        timeout_sec = 180
        args = ["--mode", "migrate_apply", "--dir", dir_path, "--engine", engine, "--timeout", "180"]
        if database:
            args.extend(["--database", database])
        if allow_destructive:
            args.append("--allow-destructive")
        if allow_unsafe_dml:
            args.append("--allow-unsafe-dml")
    else:
        return "", [], 0, f"unknown tool: {name}"

    return script, args, timeout_sec, None


def _call_local_broker(socket_path: str, session_id: str, script: str, args: list[str], credential: str, timeout_sec: int) -> tuple[dict[str, Any], bool]:
    req_body: dict[str, Any] = {
        "session_id": session_id,
        "skill": "dosql",
        "script": script,
        "args": args,
        "timeout_seconds": timeout_sec,
    }
    if credential:
        req_body["credentials"] = {"DB": credential}

    raw = json.dumps(req_body).encode("utf-8")
    conn = _UnixHTTPConnection(socket_path, timeout=float(timeout_sec + 35))
    try:
        conn.request("POST", "/skill-exec", body=raw, headers={"Content-Type": "application/json"})
        resp = conn.getresponse()
        body = resp.read(1 << 20).decode("utf-8", errors="replace").strip()
    except OSError as exc:
        return {"ok": False, "error": f"skill_exec_broker_unavailable: {exc}"}, True
    finally:
        conn.close()

    if resp.status != 200:
        return {"ok": False, "error": body or f"broker HTTP {resp.status}"}, True

    try:
        broker_resp = json.loads(body)
    except json.JSONDecodeError:
        return {"ok": False, "error": f"invalid broker response: {body[:400]}"}, True

    stdout = str(broker_resp.get("stdout", "") or "").strip()
    stderr = str(broker_resp.get("stderr", "") or "").strip()
    ok = bool(broker_resp.get("ok"))
    if stdout:
        try:
            parsed = json.loads(stdout)
            if isinstance(parsed, dict):
                return parsed, not ok
        except json.JSONDecodeError:
            pass
    return {
        "ok": ok,
        "exit_code": broker_resp.get("exit_code", 1),
        "stdout": stdout,
        "stderr": stderr,
    }, not ok


def _call_local_direct(script: str, args: list[str], timeout_sec: int) -> tuple[dict[str, Any], bool]:
    """Direct local fallback used ONLY when DOOPS_BROKER_SOCKET is unset
    (e.g. offline unit tests or standalone script evaluation)."""
    target = SCRIPT_DIR.parent / script
    proc = subprocess.run(
        [str(target), *args],
        capture_output=True,
        text=True,
        timeout=timeout_sec,
    )
    out = proc.stdout.strip()
    if out:
        try:
            parsed = json.loads(out)
            if isinstance(parsed, dict):
                return parsed, proc.returncode != 0
        except json.JSONDecodeError:
            pass
    return {
        "ok": proc.returncode == 0,
        "exit_code": proc.returncode,
        "stdout": out,
        "stderr": proc.stderr.strip(),
    }, proc.returncode != 0


def dispatch_tool(name: str, arguments: dict[str, Any]) -> tuple[dict[str, Any], bool]:
    if not isinstance(arguments, dict):
        return {"ok": False, "error": "arguments must be a JSON object"}, True
    if err := _reject_secret_args(arguments):
        return {"ok": False, "error": err}, True

    credential = str(arguments.get("credential", "") or "").strip()
    if credential:
        if not CRED_NAME_RE.match(credential):
            return {"ok": False, "error": f"invalid_credential_name: {credential!r} must be a lowercase DoOps managed credential name"}, True
    elif name not in ("inspect_health", "migrate_plan"):
        return {"ok": False, "error": "credential is required (pass a managed DoOps credential name, never plaintext)"}, True

    script, args, timeout_sec, build_err = _build_engine_invocation(name, arguments)
    if build_err:
        return {"ok": False, "error": build_err}, True

    broker_sock = os.environ.get("DOOPS_BROKER_SOCKET", "").strip()
    if broker_sock:
        session_id, sess_err = _resolve_bound_session_id()
        if sess_err or not session_id:
            return {"ok": False, "error": sess_err or "session_binding_unavailable"}, True
        return _call_local_broker(broker_sock, session_id, script, args, credential, timeout_sec)

    # Without broker socket, only allow direct fallback when no credential name
    # was requested or a pre-materialized DOOPS_CRED_FILE_* exists for local tests.
    has_cred_file = any(k.startswith("DOOPS_CRED_FILE_") and v.strip() for k, v in os.environ.items())
    if credential and not has_cred_file:
        return {"ok": False, "error": "skill_exec_broker_unavailable: DOOPS_BROKER_SOCKET is not configured"}, True
    return _call_local_direct(script, args, timeout_sec)


def handle_request(req: dict[str, Any]) -> dict[str, Any] | None:
    req_id = req.get("id")
    method = req.get("method", "")
    params = req.get("params") or {}
    if method == "notifications/initialized":
        return None
    if method == "initialize":
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "protocolVersion": "2024-11-05",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "dosql-plugin-mcp", "version": "2.0.0"},
            },
        }
    if method == "tools/list":
        return {"jsonrpc": "2.0", "id": req_id, "result": {"tools": TOOLS}}
    if method == "tools/call":
        tool_name = str(params.get("name", ""))
        tool_args = params.get("arguments") or {}
        payload, is_error = dispatch_tool(tool_name, tool_args)
        return {
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "isError": is_error,
                "content": [{"type": "text", "text": json.dumps(payload, ensure_ascii=False)}],
            },
        }
    if req_id is None:
        return None
    return {
        "jsonrpc": "2.0",
        "id": req_id,
        "error": {"code": -32601, "message": f"Method not found: {method}"},
    }


def main() -> int:
    for raw in sys.stdin:
        line = raw.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError:
            sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": None, "error": {"code": -32700, "message": "parse error"}}) + "\n")
            sys.stdout.flush()
            continue
        resp = handle_request(req)
        if resp is not None:
            sys.stdout.write(json.dumps(resp, ensure_ascii=False) + "\n")
            sys.stdout.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
