#!/usr/bin/env python3
"""Standalone zero-dependency stdio MCP Server packaged inside the DoSql plugin.

Exposes strictly separated read_tools (explore, query, inspect_health,
schema_diff, migrate_plan) and apply_tools (execute, migrate_apply).
Rejects any plaintext password/secret/token arguments; credentials are loaded
solely from Gateway-materialized 0600 DOOPS_CRED_FILE_* files.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path
from typing import Any

SCRIPT_DIR = Path(__file__).resolve().parent.parent / "scripts"
sys.path.insert(0, str(SCRIPT_DIR))
import dosql_exec  # noqa: E402

SECRET_ARG_KEYS = {
    "password", "passwd", "pwd", "secret", "token", "connection_uri", "dsn", "uri", "url",
}

TOOLS = [
    {
        "name": "explore",
        "description": "Read-only exploration of tables/collections in the target database using a materialized DOOPS_CRED_FILE_* credential.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "max_rows": {"type": "integer", "minimum": 1, "maximum": 2000},
            },
        },
    },
    {
        "name": "query",
        "description": "Execute a strictly read-only SQL query (SELECT/SHOW/DESCRIBE/EXPLAIN) with row cap and timeout.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["sql"],
            "properties": {
                "sql": {"type": "string"},
                "cred_key": {"type": "string"},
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
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "warn_ms": {"type": "integer", "minimum": 50, "maximum": 10000},
            },
        },
    },
    {
        "name": "schema_diff",
        "description": "Compare tables declared in a SQL schema file against the live database (read-only).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["file"],
            "properties": {
                "file": {"type": "string"},
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
            },
        },
    },
    {
        "name": "migrate_plan",
        "description": "Parse and validate a SQL migrations directory with SHA-256 checksums without writing to the database.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["dir"],
            "properties": {
                "dir": {"type": "string"},
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "allow_destructive": {"type": "boolean"},
            },
        },
    },
    {
        "name": "execute",
        "description": "Execute controlled DML/DDL SQL statements with safety policy guardrails (requires --apply).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["sql"],
            "properties": {
                "sql": {"type": "string"},
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "dry_run": {"type": "boolean"},
                "allow_destructive": {"type": "boolean"},
            },
        },
    },
    {
        "name": "migrate_apply",
        "description": "Apply versioned SQL migrations from a directory and record SHA-256 checksums in _dosql_schema_migrations (requires --apply).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["dir"],
            "properties": {
                "dir": {"type": "string"},
                "cred_key": {"type": "string"},
                "engine": {"type": "string", "enum": ["auto", "mysql", "postgres", "mongodb"]},
                "allow_destructive": {"type": "boolean"},
            },
        },
    },
]


def _reject_secret_args(arguments: dict[str, Any]) -> str | None:
    for k in arguments:
        if k.lower() in SECRET_ARG_KEYS:
            return f"plaintext_secret_forbidden: argument {k!r} is not allowed; bind a managed DoOps credential via DOOPS_CRED_FILE_*"
    return None


def dispatch_tool(name: str, arguments: dict[str, Any]) -> tuple[dict[str, Any], bool]:
    if not isinstance(arguments, dict):
        return {"ok": False, "error": "arguments must be a JSON object"}, True
    if err := _reject_secret_args(arguments):
        return {"ok": False, "error": err}, True

    cred_key = str(arguments.get("cred_key", "") or "")
    engine = str(arguments.get("engine", "auto") or "auto")
    max_rows = int(arguments.get("max_rows", 200) or 200)
    warn_ms = int(arguments.get("warn_ms", 500) or 500)
    allow_destructive = bool(arguments.get("allow_destructive", False))

    if name == "inspect_health":
        target = dosql_exec.load_credential_from_env(cred_key, engine_override=engine)
        res = dosql_exec.run_inspect(target, warn_ms=warn_ms, timeout=60)
        return res, res.get("status") == "critical"

    if name == "migrate_plan":
        dir_path = str(arguments.get("dir", "") or "").strip()
        if not dir_path:
            return {"ok": False, "error": "dir is required"}, True
        target = dosql_exec.load_credential_from_env(cred_key, engine_override=engine) or dosql_exec.DBTarget(
            engine=engine if engine != "auto" else "mysql",
            host="127.0.0.1",
            port=3306,
            user="",
            password="",
            database="",
        )
        res = dosql_exec.run_migrate(target, dir_path, dry_run=True, allow_destructive=allow_destructive, timeout=60)
        return res, not bool(res.get("ok"))

    target = dosql_exec.load_credential_from_env(cred_key, engine_override=engine)
    if target is None:
        return {"ok": False, "error": "missing_credential_file: no DOOPS_CRED_FILE_* materialized"}, True

    if name == "explore":
        sql = {
            "mysql": "SHOW TABLES;",
            "postgres": "SELECT table_schema, table_name FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema') ORDER BY 1,2;",
            "mongodb": "JSON.stringify(db.getCollectionNames());",
        }.get(target.engine, "SHOW TABLES;")
        rc, out, err = dosql_exec.execute_raw(target, sql, timeout=60)
        trimmed, rows, truncated = dosql_exec.truncate_rows(out, max_rows)
        return {
            "ok": rc == 0,
            "engine": target.engine,
            "database": target.database,
            "rows": rows,
            "truncated": truncated,
            "output": trimmed,
            "error": err.strip() if rc != 0 else "",
        }, rc != 0

    if name == "query":
        sql = str(arguments.get("sql", "") or "")
        ok, err_msg, stmts = dosql_exec.validate_sql_policy(sql, read_only=True)
        if not ok:
            return {"ok": False, "error": err_msg}, True
        rc, out, err = dosql_exec.execute_raw(target, sql, timeout=60)
        trimmed, rows, truncated = dosql_exec.truncate_rows(out, max_rows)
        return {
            "ok": rc == 0,
            "engine": target.engine,
            "database": target.database,
            "statements": len(stmts),
            "rows": rows,
            "truncated": truncated,
            "output": trimmed,
            "error": err.strip() if rc != 0 else "",
        }, rc != 0

    if name == "execute":
        sql = str(arguments.get("sql", "") or "")
        dry_run = bool(arguments.get("dry_run", False))
        ok, err_msg, stmts = dosql_exec.validate_sql_policy(sql, read_only=False, allow_destructive=allow_destructive)
        if not ok:
            return {"ok": False, "error": err_msg}, True
        if dry_run:
            return {"ok": True, "dry_run": True, "statements": len(stmts)}, False
        rc, out, err = dosql_exec.execute_raw(target, sql, timeout=120)
        return {
            "ok": rc == 0,
            "engine": target.engine,
            "database": target.database,
            "statements": len(stmts),
            "output": out.strip(),
            "error": err.strip() if rc != 0 else "",
        }, rc != 0

    if name == "migrate_apply":
        dir_path = str(arguments.get("dir", "") or "").strip()
        if not dir_path:
            return {"ok": False, "error": "dir is required"}, True
        res = dosql_exec.run_migrate(target, dir_path, dry_run=False, allow_destructive=allow_destructive, timeout=180)
        return res, not bool(res.get("ok"))

    if name == "schema_diff":
        file_path = str(arguments.get("file", "") or "").strip()
        if not file_path:
            return {"ok": False, "error": "file is required"}, True
        import io
        from contextlib import redirect_stdout
        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = dosql_exec.main(["--mode", "schema_diff", "--file", file_path, "--cred-key", cred_key, "--engine", engine])
        try:
            payload = json.loads(buf.getvalue() or "{}")
        except json.JSONDecodeError:
            payload = {"ok": False, "error": buf.getvalue().strip()}
        return payload, rc != 0

    return {"ok": False, "error": f"unknown tool: {name}"}, True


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
                "serverInfo": {"name": "dosql-plugin-mcp", "version": "1.0.0"},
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
            continue
        resp = handle_request(req)
        if resp is not None:
            sys.stdout.write(json.dumps(resp, ensure_ascii=False) + "\n")
            sys.stdout.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
