#!/usr/bin/env python3
"""DoSql standalone deterministic execution engine (plugin runtime).

Zero third-party Python dependencies. Reads managed database credentials ONLY
from 0600 DOOPS_CRED_FILE_* JSON files materialized by the DoOps Gateway,
never accepts plaintext passwords in CLI flags, enforces SQL read-only and
destructive-statement guards, supports MySQL/PostgreSQL/MongoDB via standard
database CLIs (mysql / psql / mongosh) with password passed via private env or
temporary 0600 defaults file, and redacts any secret values from output.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, quote, unquote, urlparse, urlunparse

READ_ONLY_PREFIXES = (
    "SELECT",
    "SHOW",
    "DESCRIBE",
    "DESC",
    "EXPLAIN",
    "WITH",
    "VALUES",
    "TABLE",
)

WRITE_KEYWORDS = {
    "INSERT",
    "UPDATE",
    "DELETE",
    "REPLACE",
    "MERGE",
    "UPSERT",
    "CREATE",
    "ALTER",
    "DROP",
    "TRUNCATE",
    "RENAME",
    "GRANT",
    "REVOKE",
    "SET",
    "LOCK",
    "UNLOCK",
    "CALL",
    "DO",
    "LOAD",
    "COPY",
    "VACUUM",
    "REINDEX",
    "CLUSTER",
    "COMMENT",
    "ANALYZE",
    "OPTIMIZE",
    "REPAIR",
    "FLUSH",
    "PURGE",
    "RESET",
    "KILL",
    "SHUTDOWN",
}

DESTRUCTIVE_RE = re.compile(
    r"\b(?:DROP\s+(?:DATABASE|SCHEMA|TABLE)|TRUNCATE\s+(?:TABLE\s+)?)\b",
    re.IGNORECASE,
)
UPDATE_DELETE_RE = re.compile(r"^\s*\(*\s*(UPDATE|DELETE)\b", re.IGNORECASE)
HAS_WHERE_RE = re.compile(r"\bWHERE\b", re.IGNORECASE)
DOLLAR_TAG_RE = re.compile(r"\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$")

MONGO_FORBIDDEN_RUNTIME_RE = re.compile(
    r"(?:\bprocess\s*(?:\.|\[\s*['\"`])|\brequire\s*\(|\bimport\s*\(|\bchild_process\b|\beval\s*\(|\bFunction\s*\(|\bload\s*\(|\brunProgram\s*\(|\bcat\s*\(|\bls\s*\()",
    re.IGNORECASE,
)
MONGO_WRITE_METHODS = (
    "insertOne",
    "insertMany",
    "insert",
    "updateOne",
    "updateMany",
    "update",
    "replaceOne",
    "findOneAndUpdate",
    "findOneAndReplace",
    "findOneAndDelete",
    "findAndModify",
    "save",
    "deleteOne",
    "deleteMany",
    "remove",
    "bulkWrite",
    "dropDatabase",
    "dropIndexes",
    "dropIndex",
    "dropAllUsersFromDatabase",
    "dropAllRolesFromDatabase",
    "dropUser",
    "drop",
    "createCollection",
    "createIndexes",
    "createIndex",
    "renameCollection",
    "createUser",
    "updateUser",
    "grantRolesToUser",
    "revokeRolesFromUser",
    "shutdownServer",
    "fsyncLock",
    "runCommand",
    "adminCommand",
    "auth",
)
MONGO_DESTRUCTIVE_METHODS = (
    "dropDatabase",
    "dropIndexes",
    "dropAllUsersFromDatabase",
    "dropAllRolesFromDatabase",
    "drop",
    "shutdownServer",
)
MONGO_WRITE_METHOD_RE = re.compile(
    r"(?:\.\s*|\[\s*['\"`])(" + "|".join(MONGO_WRITE_METHODS) + r")(?:['\"`]\s*\]|\b)\s*(?:\(|\[)",
)
MONGO_DESTRUCTIVE_METHOD_RE = re.compile(
    r"(?:\.\s*|\[\s*['\"`])(" + "|".join(MONGO_DESTRUCTIVE_METHODS) + r")(?:['\"`]\s*\]|\b)\s*\(",
)
MONGO_DESTRUCTIVE_CMD_RE = re.compile(
    r"\b(?:runCommand|adminCommand)\s*\([^)]*(?:['\"]?(?:dropDatabase|drop|shutdown)['\"]?\s*:)",
    re.IGNORECASE | re.DOTALL,
)
MONGO_UNFILTERED_MUTATION_RE = re.compile(
    r"(?:\.\s*|\[\s*['\"`])(deleteMany|remove|updateMany)(?:['\"`]\s*\]|\b)\s*\(\s*(?:\{\s*\}\s*(?:,|\))|\))",
)
MONGO_WRITE_STAGE_RE = re.compile(r"['\"]?\$(?:out|merge)['\"]?\s*:")


@dataclass
class DBTarget:
    engine: str
    host: str
    port: int
    user: str
    password: str
    database: str
    uri: str = ""
    source: str = ""

    def secret_values(self) -> list[str]:
        vals: list[str] = []
        if self.password and len(self.password) >= 4:
            vals.append(self.password)
            encoded = quote(self.password, safe="")
            if encoded and encoded not in vals:
                vals.append(encoded)
        if self.uri and "@" in self.uri:
            vals.append(self.uri)
        return vals


def redact_text(text: str, secrets: list[str]) -> str:
    out = text
    for sec in secrets:
        if sec:
            out = out.replace(sec, "...REDACTED")
    # Also scrub URI userinfo if any leaked
    out = re.sub(r"([a-z][a-z0-9+.-]*://)[^/@\s]+@", r"\1...REDACTED@", out, flags=re.IGNORECASE)
    return out


def _scan_sql_comments(sql: str) -> tuple[str, str | None]:
    """Strip --, #, and /* */ comments while preserving string literals and PG $tag$...$tag$ quotes.

    Returns (cleaned_sql, error_reason). Rejects MySQL executable comments (/*!...*/),
    nested block comments, and unterminated comments or dollar-quoted strings.
    """
    out: list[str] = []
    i, n = 0, len(sql)
    in_single = False
    in_double = False
    in_backtick = False
    dollar_tag: str | None = None
    while i < n:
        ch = sql[i]
        nxt = sql[i + 1] if i + 1 < n else ""
        if dollar_tag is not None:
            if sql.startswith(dollar_tag, i):
                out.append(dollar_tag)
                i += len(dollar_tag)
                dollar_tag = None
                continue
            out.append(ch)
            i += 1
            continue
        if in_single:
            out.append(ch)
            if ch == "\\" and i + 1 < n:
                out.append(nxt)
                i += 2
                continue
            if ch == "'":
                if nxt == "'":
                    out.append(nxt)
                    i += 2
                    continue
                in_single = False
            i += 1
            continue
        if in_double:
            out.append(ch)
            if ch == "\\" and i + 1 < n:
                out.append(nxt)
                i += 2
                continue
            if ch == '"':
                if nxt == '"':
                    out.append(nxt)
                    i += 2
                    continue
                in_double = False
            i += 1
            continue
        if in_backtick:
            out.append(ch)
            if ch == "`":
                if nxt == "`":
                    out.append(nxt)
                    i += 2
                    continue
                in_backtick = False
            i += 1
            continue
        if ch == "'":
            in_single = True
            out.append(ch)
            i += 1
        elif ch == '"':
            in_double = True
            out.append(ch)
            i += 1
        elif ch == "`":
            in_backtick = True
            out.append(ch)
            i += 1
        elif ch == "$":
            m = DOLLAR_TAG_RE.match(sql, i)
            if m:
                dollar_tag = m.group(0)
                out.append(dollar_tag)
                i += len(dollar_tag)
            else:
                out.append(ch)
                i += 1
        elif ch == "-" and nxt == "-":
            i += 2
            while i < n and sql[i] != "\n":
                i += 1
            out.append(" ")
        elif ch == "#":
            i += 1
            while i < n and sql[i] != "\n":
                i += 1
            out.append(" ")
        elif ch == "/" and nxt == "*":
            if i + 2 < n and sql[i + 2] == "!":
                return "", "unsafe_sql_comment: MySQL executable comments (/*!...*/) are forbidden"
            i += 2
            closed = False
            while i + 1 < n:
                if sql[i] == "/" and sql[i + 1] == "*":
                    return "", "unsafe_sql_comment: nested block comments are forbidden"
                if sql[i] == "*" and sql[i + 1] == "/":
                    i += 2
                    closed = True
                    break
                i += 1
            if not closed:
                return "", "unsafe_sql_comment: unterminated block comment"
            out.append(" ")
        else:
            out.append(ch)
            i += 1
    if dollar_tag is not None:
        return "", "invalid_sql: unterminated dollar-quoted string"
    return "".join(out), None


def strip_sql_comments(sql: str) -> str:
    """Strip --, #, and /* */ comments while preserving string literals and PG dollar quotes."""
    cleaned, _ = _scan_sql_comments(sql)
    return cleaned


def strip_sql_literals(sql: str) -> str:
    """Replace string literals, quoted identifiers, and PG dollar-quoted strings with spaces."""
    out: list[str] = []
    i, n = 0, len(sql)
    while i < n:
        ch = sql[i]
        nxt = sql[i + 1] if i + 1 < n else ""
        if ch == "'":
            out.append(" ")
            i += 1
            while i < n:
                if sql[i] == "\\" and i + 1 < n:
                    i += 2
                    continue
                if sql[i] == "'":
                    if i + 1 < n and sql[i + 1] == "'":
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
        elif ch == '"':
            out.append(" ")
            i += 1
            while i < n:
                if sql[i] == "\\" and i + 1 < n:
                    i += 2
                    continue
                if sql[i] == '"':
                    if i + 1 < n and sql[i + 1] == '"':
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
        elif ch == "`":
            out.append(" ")
            i += 1
            while i < n:
                if sql[i] == "`":
                    if i + 1 < n and sql[i + 1] == "`":
                        i += 2
                        continue
                    i += 1
                    break
                i += 1
        elif ch == "$":
            m = DOLLAR_TAG_RE.match(sql, i)
            if m:
                tag = m.group(0)
                out.append(" ")
                i += len(tag)
                end_idx = sql.find(tag, i)
                if end_idx == -1:
                    break
                i = end_idx + len(tag)
            else:
                out.append(ch)
                i += 1
        else:
            out.append(ch)
            i += 1
    return "".join(out)


def split_sql_statements(sql: str) -> list[str]:
    """Split SQL text into individual statements respecting quotes, dollar quotes, and comments."""
    cleaned = strip_sql_comments(sql)
    stmts: list[str] = []
    buf: list[str] = []
    in_single = False
    in_double = False
    in_backtick = False
    dollar_tag: str | None = None
    i, n = 0, len(cleaned)
    while i < n:
        ch = cleaned[i]
        nxt = cleaned[i + 1] if i + 1 < n else ""
        if dollar_tag is not None:
            if cleaned.startswith(dollar_tag, i):
                buf.append(dollar_tag)
                i += len(dollar_tag)
                dollar_tag = None
                continue
            buf.append(ch)
            i += 1
            continue
        if in_single:
            buf.append(ch)
            if ch == "\\" and i + 1 < n:
                buf.append(nxt)
                i += 2
                continue
            if ch == "'":
                if nxt == "'":
                    buf.append(nxt)
                    i += 2
                    continue
                in_single = False
            i += 1
            continue
        if in_double:
            buf.append(ch)
            if ch == "\\" and i + 1 < n:
                buf.append(nxt)
                i += 2
                continue
            if ch == '"':
                if nxt == '"':
                    buf.append(nxt)
                    i += 2
                    continue
                in_double = False
            i += 1
            continue
        if in_backtick:
            buf.append(ch)
            if ch == "`":
                if nxt == "`":
                    buf.append(nxt)
                    i += 2
                    continue
                in_backtick = False
            i += 1
            continue
        if ch == "'":
            in_single = True
            buf.append(ch)
        elif ch == '"':
            in_double = True
            buf.append(ch)
        elif ch == "`":
            in_backtick = True
            buf.append(ch)
        elif ch == "$":
            m = DOLLAR_TAG_RE.match(cleaned, i)
            if m:
                dollar_tag = m.group(0)
                buf.append(dollar_tag)
                i += len(dollar_tag)
                continue
            buf.append(ch)
        elif ch == ";":
            stmt = "".join(buf).strip()
            if stmt:
                stmts.append(stmt)
            buf = []
        else:
            buf.append(ch)
        i += 1
    tail = "".join(buf).strip()
    if tail:
        stmts.append(tail)
    return stmts


def _extract_with_subclauses(unquoted_stmt: str) -> list[str]:
    """Extract all CTE subquery bodies and the trailing main query from a WITH statement."""
    parts: list[str] = []
    m = re.match(r"^\s*\(*\s*WITH\b(?:\s+RECURSIVE\b)?", unquoted_stmt, re.IGNORECASE)
    if not m:
        return [unquoted_stmt]
    pos = m.end()
    n = len(unquoted_stmt)
    while pos < n:
        # Match CTE header: <name> [(col, ...)] AS [NOT MATERIALIZED | MATERIALIZED] (
        as_match = re.search(r"\bAS\s+(?:(?:NOT\s+)?MATERIALIZED\s+)?\(", unquoted_stmt[pos:], re.IGNORECASE)
        if not as_match:
            break
        open_idx = pos + as_match.end() - 1
        depth = 1
        j = open_idx + 1
        while j < n and depth > 0:
            if unquoted_stmt[j] == "(":
                depth += 1
            elif unquoted_stmt[j] == ")":
                depth -= 1
            j += 1
        body = unquoted_stmt[open_idx + 1 : j - 1].strip()
        if body:
            parts.append(body)
        pos = j
        while pos < n and unquoted_stmt[pos].isspace():
            pos += 1
        if pos < n and unquoted_stmt[pos] == ",":
            pos += 1
            continue
        break
    trailing = unquoted_stmt[pos:].strip()
    if trailing:
        parts.append(trailing)
    return parts


def _check_unquoted_mutation_safety(unquoted: str, idx: int) -> str | None:
    """Recursively verify that UPDATE/DELETE statements (including inside CTEs) carry a WHERE clause."""
    if DESTRUCTIVE_RE.search(unquoted):
        return f"destructive_blocked: statement #{idx} performs DROP/TRUNCATE (pass --allow-destructive only after explicit approval)"
    kw = first_sql_keyword(unquoted)
    if kw == "WITH":
        for sub in _extract_with_subclauses(unquoted):
            if err := _check_unquoted_mutation_safety(sub, idx):
                return err
        return None
    if UPDATE_DELETE_RE.search(unquoted) and not HAS_WHERE_RE.search(unquoted):
        return f"unsafe_mutation_blocked: statement #{idx} runs UPDATE/DELETE without a WHERE clause"
    return None


def first_sql_keyword(stmt: str) -> str:
    m = re.match(r"^\s*\(*\s*([A-Za-z_]+)", stmt)
    return m.group(1).upper() if m else ""


def validate_sql_policy(
    sql: str,
    *,
    read_only: bool,
    allow_destructive: bool = False,
) -> tuple[bool, str, list[str]]:
    """Validate SQL statements against DoSql read-only and safety guardrails."""
    cleaned, scan_err = _scan_sql_comments(sql)
    if scan_err:
        return False, scan_err, []
    stmts = split_sql_statements(cleaned)
    if not stmts:
        return False, "empty_sql: no executable SQL statements found", []
    for idx, stmt in enumerate(stmts, start=1):
        kw = first_sql_keyword(stmt)
        if not kw:
            return False, f"invalid_sql: statement #{idx} has no recognizable leading keyword", []
        unquoted = strip_sql_literals(stmt)
        if read_only:
            if kw not in READ_ONLY_PREFIXES:
                return False, f"readonly_violation: statement #{idx} starts with {kw!r}, not allowed in query mode", []
            # Guard against CTE wrapping write statements: WITH ... DELETE/UPDATE/INSERT
            if kw == "WITH":
                tokens = re.findall(r"\b[A-Za-z_]+\b", unquoted)
                for tok in tokens[1:]:
                    if tok.upper() in WRITE_KEYWORDS:
                        return False, f"readonly_violation: statement #{idx} CTE contains write keyword {tok.upper()!r}", []
            if re.search(r"\bINTO\s+(?:OUTFILE|DUMPFILE)\b", unquoted, re.IGNORECASE):
                return False, f"readonly_violation: statement #{idx} attempts file export via INTO OUTFILE/DUMPFILE", []
        else:
            if not allow_destructive:
                if err := _check_unquoted_mutation_safety(unquoted, idx):
                    return False, err, []
    return True, "", stmts


def _strip_js_comments(script: str) -> tuple[str, str | None]:
    """Strip // and /* */ JS comments while preserving single/double/backtick strings."""
    out: list[str] = []
    i, n = 0, len(script)
    quote_ch = ""
    while i < n:
        ch = script[i]
        nxt = script[i + 1] if i + 1 < n else ""
        if quote_ch:
            out.append(ch)
            if ch == "\\" and i + 1 < n:
                out.append(nxt)
                i += 2
                continue
            if ch == quote_ch:
                quote_ch = ""
            i += 1
            continue
        if ch in ("'", '"', "`"):
            quote_ch = ch
            out.append(ch)
            i += 1
        elif ch == "/" and nxt == "/":
            i += 2
            while i < n and script[i] != "\n":
                i += 1
            out.append(" ")
        elif ch == "/" and nxt == "*":
            i += 2
            closed = False
            while i + 1 < n:
                if script[i] == "*" and script[i + 1] == "/":
                    i += 2
                    closed = True
                    break
                i += 1
            if not closed:
                return "", "invalid_mongodb_script: unterminated block comment"
            out.append(" ")
        else:
            out.append(ch)
            i += 1
    return "".join(out), None


def validate_mongodb_policy(
    script: str,
    *,
    read_only: bool,
    allow_destructive: bool = False,
) -> tuple[bool, str, list[str]]:
    """Validate MongoDB mongosh script against read-only, destructive, and runtime-escape guardrails."""
    cleaned, err = _strip_js_comments(script or "")
    if err:
        return False, err, []
    stripped = cleaned.strip()
    if not stripped:
        return False, "empty_mongodb_script: no executable script found", []
    if m := MONGO_FORBIDDEN_RUNTIME_RE.search(stripped):
        return False, f"unsafe_mongodb_script: runtime/host access {m.group(0).strip()!r} is forbidden", []
    if read_only:
        if m := MONGO_WRITE_METHOD_RE.search(stripped):
            return False, f"readonly_violation: MongoDB write/admin method {m.group(1)!r} is not allowed in query mode", []
        if m := MONGO_WRITE_STAGE_RE.search(stripped):
            return False, f"readonly_violation: MongoDB aggregation stage {m.group(0).strip()!r} is not allowed in query mode", []
        return True, "", [stripped]
    if not allow_destructive:
        if m := MONGO_DESTRUCTIVE_METHOD_RE.search(stripped):
            return (
                False,
                f"destructive_blocked: MongoDB destructive operation {m.group(1)!r} blocked (pass --allow-destructive only after explicit approval)",
                [],
            )
        if m := MONGO_DESTRUCTIVE_CMD_RE.search(stripped):
            return (
                False,
                "destructive_blocked: MongoDB destructive admin/runCommand blocked (pass --allow-destructive only after explicit approval)",
                [],
            )
        if m := MONGO_UNFILTERED_MUTATION_RE.search(stripped):
            return (
                False,
                f"unsafe_mutation_blocked: MongoDB {m.group(1)!r} with an empty filter is blocked without --allow-destructive",
                [],
            )
    return True, "", [stripped]


def validate_policy(
    text: str,
    *,
    engine: str = "mysql",
    read_only: bool,
    allow_destructive: bool = False,
) -> tuple[bool, str, list[str]]:
    """Dispatch policy validation to MongoDB or SQL validator based on target engine."""
    if (engine or "").lower().strip() == "mongodb":
        return validate_mongodb_policy(text, read_only=read_only, allow_destructive=allow_destructive)
    return validate_sql_policy(text, read_only=read_only, allow_destructive=allow_destructive)


def detect_engine_from_scheme(scheme: str) -> str:
    s = (scheme or "").lower().strip()
    if s.startswith("mysql") or s.startswith("mariadb"):
        return "mysql"
    if s.startswith("postgres") or s.startswith("pg"):
        return "postgres"
    if s.startswith("mongo"):
        return "mongodb"
    return ""


def parse_credential_payload(data: dict[str, Any], engine_override: str = "auto", source: str = "") -> DBTarget:
    """Parse a DoOps database or opaqueSecret JSON payload into a DBTarget."""
    # Support nested {"data": {...}} wrapper if present
    if isinstance(data.get("data"), dict) and not any(
        k in data for k in ("connection_uri", "uri", "dsn", "url", "host", "DB_HOST")
    ):
        data = data["data"]

    def pick(*keys: str) -> str:
        for k in keys:
            v = data.get(k)
            if v is not None and str(v).strip():
                return str(v).strip()
        return ""

    uri = pick("connection_uri", "uri", "dsn", "url", "DATABASE_URL", "MONGODB_URI", "MYSQL_URI", "POSTGRES_URI")
    engine = engine_override.lower().strip() if engine_override and engine_override != "auto" else ""
    if not engine:
        engine = detect_engine_from_scheme(pick("engine", "dialect", "type", "driver"))

    host = pick("host", "hostname", "DB_HOST", "MYSQL_HOST", "PGHOST")
    port_raw = pick("port", "DB_PORT", "MYSQL_PORT", "PGPORT")
    user = pick("username", "user", "DB_USER", "MYSQL_USER", "PGUSER")
    password = pick("password", "passwd", "pwd", "DB_PASSWORD", "MYSQL_PASSWORD", "PGPASSWORD")
    database = pick("database", "db", "db_name", "dbname", "schema", "DB_NAME", "MYSQL_DATABASE", "PGDATABASE")

    if uri:
        parsed = urlparse(uri)
        if not engine:
            engine = detect_engine_from_scheme(parsed.scheme)
        if not host and parsed.hostname:
            host = parsed.hostname
        if not port_raw and parsed.port:
            port_raw = str(parsed.port)
        if not user and parsed.username:
            user = unquote(parsed.username)
        if not password and parsed.password:
            password = unquote(parsed.password)
        if not database and parsed.path and parsed.path.strip("/"):
            database = parsed.path.strip("/")

    if not engine:
        if port_raw == "5432":
            engine = "postgres"
        elif port_raw == "27017":
            engine = "mongodb"
        else:
            engine = "mysql"

    default_port = {"mysql": 3306, "postgres": 5432, "mongodb": 27017}.get(engine, 3306)
    try:
        port = int(port_raw) if port_raw else default_port
    except ValueError:
        port = default_port

    return DBTarget(
        engine=engine,
        host=host or "127.0.0.1",
        port=port,
        user=user,
        password=password,
        database=database,
        uri=uri,
        source=source,
    )


def load_credential_from_env(cred_env_key: str = "", engine_override: str = "auto") -> DBTarget | None:
    """Locate and read DOOPS_CRED_FILE_<KEY> (0600 file materialized by Gateway)."""
    candidates: list[tuple[str, str]] = []
    if cred_env_key:
        k = cred_env_key if cred_env_key.startswith("DOOPS_CRED_FILE_") else f"DOOPS_CRED_FILE_{cred_env_key}"
        val = os.environ.get(k, "").strip()
        if val:
            candidates.append((k, val))
    for k in ("DOOPS_CRED_FILE_DB", "DOOPS_CRED_FILE_DB_CREDENTIAL", "DOOPS_CRED_FILE_DATABASE"):
        val = os.environ.get(k, "").strip()
        if val and (k, val) not in candidates:
            candidates.append((k, val))
    for k, val in sorted(os.environ.items()):
        if k.startswith("DOOPS_CRED_FILE_") and val.strip() and (k, val.strip()) not in candidates:
            candidates.append((k, val.strip()))
    for env_name, file_path in candidates:
        p = Path(file_path)
        if not p.is_file():
            continue
        raw = p.read_text(encoding="utf-8").strip()
        if not raw:
            continue
        try:
            payload = json.loads(raw)
        except json.JSONDecodeError:
            payload = {"connection_uri": raw}
        if isinstance(payload, dict):
            return parse_credential_payload(payload, engine_override=engine_override, source=env_name)
    return None


def _sanitize_cnf_value(val: str) -> str:
    return (val or "").replace("\r", "").replace("\n", "")


def _run_mysql(target: DBTarget, sql: str, timeout: int) -> tuple[int, str, str]:
    cli = shutil.which("mysql") or shutil.which("mariadb")
    if not cli:
        return 127, "", "mysql_cli_missing: neither 'mysql' nor 'mariadb' client is installed on this Agent"
    fd, cfg_path = tempfile.mkstemp(prefix="dosql-my-", suffix=".cnf")
    try:
        os.chmod(cfg_path, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write("[client]\n")
            fh.write(f"host={_sanitize_cnf_value(target.host)}\n")
            fh.write(f"port={target.port}\n")
            if target.user:
                fh.write(f"user={_sanitize_cnf_value(target.user)}\n")
            if target.password:
                escaped = _sanitize_cnf_value(target.password).replace("\\", "\\\\").replace('"', '\\"')
                fh.write(f'password="{escaped}"\n')
        cmd = [cli, f"--defaults-extra-file={cfg_path}", "--batch", "--raw", "--default-character-set=utf8mb4"]
        if target.database:
            cmd.append(target.database)
        proc = subprocess.run(cmd, input=sql, capture_output=True, text=True, timeout=timeout)
        return proc.returncode, proc.stdout, proc.stderr
    finally:
        try:
            with open(cfg_path, "wb") as wf:
                wf.write(b"\x00" * 128)
        except OSError:
            pass
        try:
            os.unlink(cfg_path)
        except OSError:
            pass


def _run_postgres(target: DBTarget, sql: str, timeout: int) -> tuple[int, str, str]:
    cli = shutil.which("psql")
    if not cli:
        return 127, "", "psql_cli_missing: 'psql' client is not installed on this Agent"
    env = os.environ.copy()
    if target.password:
        env["PGPASSWORD"] = target.password
    cmd = [
        cli,
        "-h", target.host,
        "-p", str(target.port),
        "-v", "ON_ERROR_STOP=1",
        "-A", "-F", "\t",
    ]
    if target.user:
        cmd.extend(["-U", target.user])
    if target.database:
        cmd.extend(["-d", target.database])
    proc = subprocess.run(cmd, input=sql, capture_output=True, text=True, timeout=timeout, env=env)
    return proc.returncode, proc.stdout, proc.stderr


def _strip_mongodb_uri_userinfo(uri: str) -> tuple[str, str]:
    """Return (credential_free_uri, auth_source) without any userinfo or password in argv."""
    parsed = urlparse(uri)
    netloc = parsed.netloc
    if "@" in netloc:
        netloc = netloc.rsplit("@", 1)[1]
    qs = parse_qs(parsed.query, keep_blank_values=True)
    auth_source = ""
    if "authSource" in qs and qs["authSource"]:
        auth_source = str(qs["authSource"][0]).strip()
    safe_uri = urlunparse((parsed.scheme, netloc, parsed.path, parsed.params, parsed.query, ""))
    return safe_uri, auth_source


def _run_mongodb(target: DBTarget, script: str, timeout: int) -> tuple[int, str, str]:
    cli = shutil.which("mongosh") or shutil.which("mongo")
    if not cli:
        return 127, "", "mongosh_cli_missing: neither 'mongosh' nor 'mongo' client is installed on this Agent"
    env = os.environ.copy()
    auth_source = ""
    if target.uri:
        safe_uri, auth_source = _strip_mongodb_uri_userinfo(target.uri)
        cmd = [cli, "--quiet", safe_uri]
    else:
        cmd = [cli, "--quiet", "--host", target.host, "--port", str(target.port)]
        if target.database:
            cmd.append(target.database)

    eval_script = script
    if target.user and target.password:
        env["DOOPS_MONGOSH_USER"] = target.user
        env["DOOPS_MONGOSH_PWD"] = target.password
        env["DOOPS_MONGOSH_AUTH_DB"] = auth_source or target.database or "admin"
        # Authenticate inside mongosh reading private process env, then immediately delete
        # the env vars before evaluating the caller script; zero secrets ever appear in argv.
        auth_preamble = (
            "(function(){"
            "var __e=(typeof process!=='undefined'&&process.env)?process.env:null;"
            "var __u=__e?(__e.DOOPS_MONGOSH_USER||''):'';"
            "var __p=__e?(__e.DOOPS_MONGOSH_PWD||''):'';"
            "var __adb=__e?(__e.DOOPS_MONGOSH_AUTH_DB||'admin'):'admin';"
            "if(__e){delete __e.DOOPS_MONGOSH_USER;delete __e.DOOPS_MONGOSH_PWD;delete __e.DOOPS_MONGOSH_AUTH_DB;}"
            "if(__u&&__p){"
            "var __r=db.getSiblingDB(__adb).auth(__u,__p);"
            "if(!__r||(__r.ok!==undefined&&!__r.ok)){throw new Error('mongodb_auth_failed');}"
            "}"
            "})();\n"
        )
        eval_script = auth_preamble + script

    cmd.extend(["--eval", eval_script])
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env)
    return proc.returncode, proc.stdout, proc.stderr


def execute_raw(target: DBTarget, sql: str, timeout: int = 60) -> tuple[int, str, str]:
    if target.engine == "mysql":
        rc, out, err = _run_mysql(target, sql, timeout)
    elif target.engine == "postgres":
        rc, out, err = _run_postgres(target, sql, timeout)
    elif target.engine == "mongodb":
        rc, out, err = _run_mongodb(target, sql, timeout)
    else:
        return 2, "", f"unsupported_engine: {target.engine}"
    secrets = target.secret_values()
    return rc, redact_text(out, secrets), redact_text(err, secrets)


def truncate_rows(tsv_out: str, max_rows: int) -> tuple[str, int, bool]:
    lines = tsv_out.splitlines()
    if not lines:
        return "", 0, False
    # First line is header in mysql --batch / psql -A
    data_rows = max(0, len(lines) - 1)
    if max_rows > 0 and data_rows > max_rows:
        kept = lines[: max_rows + 1]
        return "\n".join(kept), data_rows, True
    return tsv_out, data_rows, False


def list_migration_files(directory: str) -> list[dict[str, str]]:
    p = Path(directory)
    if not p.is_dir():
        raise FileNotFoundError(f"migration directory not found: {directory}")
    files = sorted(f for f in p.iterdir() if f.is_file() and f.suffix.lower() == ".sql")
    entries: list[dict[str, str]] = []
    for f in files:
        content = f.read_text(encoding="utf-8")
        digest = hashlib.sha256(content.encode("utf-8")).hexdigest()
        entries.append({
            "version": f.name,
            "path": str(f),
            "sha256": digest,
            "bytes": str(len(content.encode("utf-8"))),
        })
    return entries


def run_migrate(
    target: DBTarget,
    directory: str,
    *,
    dry_run: bool,
    allow_destructive: bool,
    timeout: int,
) -> dict[str, Any]:
    files = list_migration_files(directory)
    if not files:
        return {"ok": True, "mode": "migrate", "dry_run": dry_run, "applied": [], "skipped": [], "message": "no .sql migration files found"}

    # Validate every file upfront before mutating anything
    plan: list[dict[str, Any]] = []
    for entry in files:
        sql = Path(entry["path"]).read_text(encoding="utf-8")
        ok, err, stmts = validate_sql_policy(sql, read_only=False, allow_destructive=allow_destructive)
        if not ok:
            return {"ok": False, "mode": "migrate", "error": f"{entry['version']}: {err}", "plan": plan}
        plan.append({
            "version": entry["version"],
            "sha256": entry["sha256"],
            "statements": len(stmts),
        })

    if dry_run:
        return {
            "ok": True,
            "mode": "migrate",
            "dry_run": True,
            "engine": target.engine,
            "database": target.database,
            "plan": plan,
        }

    # Ensure migration ledger table exists (MySQL / Postgres)
    if target.engine == "mysql":
        init_sql = (
            "CREATE TABLE IF NOT EXISTS _dosql_schema_migrations ("
            "version VARCHAR(255) NOT NULL PRIMARY KEY, "
            "checksum VARCHAR(64) NOT NULL, "
            "applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"
            ");"
        )
    elif target.engine == "postgres":
        init_sql = (
            "CREATE TABLE IF NOT EXISTS _dosql_schema_migrations ("
            "version VARCHAR(255) PRIMARY KEY, "
            "checksum VARCHAR(64) NOT NULL, "
            "applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()"
            ");"
        )
    else:
        return {"ok": False, "mode": "migrate", "error": f"migrate_unsupported_engine: {target.engine}"}

    rc, _, err = execute_raw(target, init_sql, timeout=timeout)
    if rc != 0:
        return {"ok": False, "mode": "migrate", "error": f"init_ledger_failed: {err.strip()}"}

    rc, out, err = execute_raw(target, "SELECT version, checksum FROM _dosql_schema_migrations ORDER BY version;", timeout=timeout)
    if rc != 0:
        return {"ok": False, "mode": "migrate", "error": f"read_ledger_failed: {err.strip()}"}

    applied_map: dict[str, str] = {}
    for line in out.splitlines()[1:]:
        parts = line.split("\t")
        if len(parts) >= 2:
            applied_map[parts[0].strip()] = parts[1].strip()

    applied_now: list[dict[str, Any]] = []
    skipped: list[str] = []
    for entry in files:
        ver = entry["version"]
        sha = entry["sha256"]
        if ver in applied_map:
            if applied_map[ver] != sha:
                return {
                    "ok": False,
                    "mode": "migrate",
                    "error": f"checksum_mismatch: {ver} recorded={applied_map[ver]} local={sha}",
                    "applied": applied_now,
                    "skipped": skipped,
                }
            skipped.append(ver)
            continue
        sql = Path(entry["path"]).read_text(encoding="utf-8")
        safe_ver = ver.replace("'", "''")
        wrapped = f"{sql.rstrip().rstrip(';')};\nINSERT INTO _dosql_schema_migrations (version, checksum) VALUES ('{safe_ver}', '{sha}');\n"
        t0 = time.monotonic()
        rc, _, err = execute_raw(target, wrapped, timeout=timeout)
        elapsed_ms = int((time.monotonic() - t0) * 1000)
        if rc != 0:
            return {
                "ok": False,
                "mode": "migrate",
                "error": f"migration_failed at {ver}: {err.strip()}",
                "applied": applied_now,
                "skipped": skipped,
            }
        applied_now.append({"version": ver, "sha256": sha, "duration_ms": elapsed_ms})

    return {
        "ok": True,
        "mode": "migrate",
        "dry_run": False,
        "engine": target.engine,
        "database": target.database,
        "applied": applied_now,
        "skipped": skipped,
    }


def _env_int_safe(name: str, default: int, lo: int, hi: int) -> int:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        return max(lo, min(hi, int(float(raw))))
    except Exception:
        return default


def _build_inspect_metrics(
    *,
    checked_total: int,
    connect_failed: int,
    latency_ms: int,
    risk_total: int,
    warn_ms: int,
) -> list[dict[str, Any]]:
    return [
        {
            "key": "db_risk_total",
            "label": "风险项合计",
            "value": risk_total,
            "unit": "项",
            "status": "critical" if risk_total >= 3 else ("warning" if risk_total >= 1 else "pass"),
        },
        {
            "key": "db_checked_total",
            "label": "核验库实例",
            "value": checked_total,
            "unit": "个",
            "status": "pass",
        },
        {
            "key": "db_latency_max_ms",
            "label": "最高响应延迟",
            "value": latency_ms,
            "unit": "ms",
            "status": "critical" if latency_ms >= 2000 else ("warning" if latency_ms >= warn_ms else "pass"),
        },
        {
            "key": "db_connect_failed",
            "label": "连通失败数",
            "value": connect_failed,
            "unit": "个",
            "status": "critical" if connect_failed >= 1 else "pass",
        },
    ]


def run_inspect(target: DBTarget | None, warn_ms: int, timeout: int) -> dict[str, Any]:
    """Emit a DoOps-compatible EvidenceEnvelope JSON for monitor runs."""
    now_iso = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    target_id = {
        "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
        "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
    }
    checks: list[dict[str, Any]] = []
    findings: list[dict[str, Any]] = []
    coverage_gaps: list[dict[str, Any]] = []
    resources: list[dict[str, Any]] = []

    if target is None:
        checks.append({
            "id": "dosql.credential_bound",
            "name": "数据库凭据绑定",
            "category": "config",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": "未绑定",
            "detail": "未传入 DOOPS_CRED_FILE_* 数据库凭据，跳过在线库探活；请在巡检参数中绑定 DB_CREDENTIAL。",
        })
        coverage_gaps.append({
            "module": "dosql-connectivity",
            "reason": "未传入 DOOPS_CRED_FILE_* 数据库凭据",
            "impact": "未执行在线数据库连通性与延迟体检",
        })
        return {
            "target": target_id,
            "status": "pass",
            "summary": "DoSql 巡检未绑定 DB_CREDENTIAL（覆盖缺口）",
            "collected_at": now_iso,
            "metrics": _build_inspect_metrics(
                checked_total=0, connect_failed=0, latency_ms=0, risk_total=0, warn_ms=warn_ms
            ),
            "checks": checks,
            "findings": findings,
            "resources": resources,
            "coverage_gaps": coverage_gaps,
        }

    probe_sql = {
        "mysql": "SELECT VERSION() AS version, DATABASE() AS current_db;",
        "postgres": "SELECT version() AS version, current_database() AS current_db;",
        "mongodb": "JSON.stringify({version: db.version(), current_db: db.getName()});",
    }.get(target.engine, "SELECT 1;")

    t0 = time.monotonic()
    rc, out, err = execute_raw(target, probe_sql, timeout=timeout)
    latency_ms = int((time.monotonic() - t0) * 1000)

    if rc != 0:
        detail = err.strip()[:400] or "connect failed"
        checks.append({
            "id": "dosql.connectivity",
            "name": "数据库连通性",
            "category": "availability",
            "status": "critical",
            "signal_class": "incident",
            "value": f"失败 (exit={rc})",
            "detail": detail,
        })
        findings.append({
            "id": "DOSQL-CONN-001",
            "severity": "critical",
            "signal_class": "incident",
            "root_cause": "db-connect-failed",
            "title": f"{target.engine} ({target.host}:{target.port}) 连通失败",
            "asset": f"{target.host}:{target.port}/{target.database or 'default'}",
            "evidence": detail,
            "recommendation": "核查目标数据库服务存活、网络策略、端口及受管凭据有效性。",
            "priority": "P1",
        })
        resources.append({
            "name": target.database or target.source or "default",
            "engine": target.engine,
            "host": f"{target.host}:{target.port}",
            "version": "-",
            "latency_ms": latency_ms,
            "status": "critical",
        })
        return {
            "target": target_id,
            "status": "critical",
            "summary": f"{target.engine} ({target.host}:{target.port}) 连通失败",
            "collected_at": now_iso,
            "metrics": _build_inspect_metrics(
                checked_total=1, connect_failed=1, latency_ms=latency_ms, risk_total=1, warn_ms=warn_ms
            ),
            "checks": checks,
            "findings": findings,
            "resources": resources,
            "coverage_gaps": coverage_gaps,
        }

    lines = [ln for ln in out.splitlines() if ln.strip()]
    version = "unknown"
    if target.engine == "mongodb" and lines:
        try:
            parsed_mongo = json.loads(lines[-1])
            if isinstance(parsed_mongo, dict) and parsed_mongo.get("version"):
                version = str(parsed_mongo["version"])
            else:
                version = lines[-1]
        except Exception:
            version = lines[-1]
    elif len(lines) >= 2:
        version = lines[1].split("\t")[0]
    elif lines:
        version = lines[0]

    lat_status = "warning" if latency_ms >= warn_ms else "pass"
    risk_total = 1 if lat_status != "pass" else 0
    check_entry: dict[str, Any] = {
        "id": "dosql.connectivity",
        "name": "数据库连通性与延迟",
        "category": "availability",
        "status": lat_status,
        "value": f"{latency_ms}ms",
        "threshold": f"< {warn_ms}ms",
        "detail": f"{target.engine} {version} ({target.host}:{target.port}/{target.database})",
    }
    if lat_status == "warning":
        check_entry["signal_class"] = "warning"
        findings.append({
            "id": "DOSQL-LAT-001",
            "severity": "medium",
            "signal_class": "warning",
            "root_cause": "db-high-latency",
            "title": f"{target.engine} ({target.host}:{target.port}) 探活延迟偏高（{latency_ms}ms）",
            "asset": f"{target.host}:{target.port}/{target.database or 'default'}",
            "evidence": f"latency_ms={latency_ms} threshold={warn_ms}ms",
            "recommendation": "排查数据库负载、连接池排队与网络链路抖动。",
            "priority": "P2",
        })
    checks.append(check_entry)
    resources.append({
        "name": target.database or target.source or "default",
        "engine": target.engine,
        "host": f"{target.host}:{target.port}",
        "version": version[:64],
        "latency_ms": latency_ms,
        "status": lat_status,
    })
    return {
        "target": target_id,
        "status": lat_status,
        "summary": f"{target.engine} ({target.host}:{target.port}/{target.database}) 在线，延迟 {latency_ms}ms",
        "collected_at": now_iso,
        "metrics": _build_inspect_metrics(
            checked_total=1, connect_failed=0, latency_ms=latency_ms, risk_total=risk_total, warn_ms=warn_ms
        ),
        "checks": checks,
        "findings": findings,
        "resources": resources,
        "coverage_gaps": coverage_gaps,
    }


def format_inspect_markdown(result: dict[str, Any]) -> str:
    payload = json.dumps(result, ensure_ascii=False, separators=(",", ":"))
    return (
        "## DoSql 数据库健康巡检\n\n"
        f"- **综合结论**：{result.get('status', 'pass')} — {result.get('summary', '')}\n\n"
        "```json\n"
        f"{payload}\n"
        "```\n"
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="DoSql plugin execution engine")
    parser.add_argument(
        "--mode",
        choices=["inspect", "explore", "query", "execute", "migrate", "schema_diff"],
        default="inspect",
    )
    parser.add_argument("--engine", default=os.environ.get("DOOPS_INPUT_ENGINE", "auto"))
    parser.add_argument("--cred-key", default="", help="Logical credential key (maps to DOOPS_CRED_FILE_<KEY>)")
    parser.add_argument("--sql", default="", help="Inline SQL statement(s)")
    parser.add_argument("--file", default="", help="Path to a .sql file")
    parser.add_argument("--dir", default="", help="Path to a SQL migrations directory")
    parser.add_argument("--dry-run", action="store_true", help="Plan only without writing to database")
    parser.add_argument("--allow-destructive", action="store_true", help="Explicitly allow DROP/TRUNCATE in execute/migrate")
    parser.add_argument("--max-rows", type=int, default=_env_int_safe("DOOPS_INPUT_MAX_ROWS", 200, 1, 2000))
    parser.add_argument("--warn-ms", type=int, default=_env_int_safe("DOOPS_INPUT_LATENCY_WARN_MS", 500, 50, 10000))
    parser.add_argument("--timeout", type=int, default=60)
    args = parser.parse_args(argv)

    target = load_credential_from_env(args.cred_key, engine_override=args.engine)

    if args.mode == "inspect":
        result = run_inspect(target, warn_ms=args.warn_ms, timeout=args.timeout)
        sys.stdout.write(format_inspect_markdown(result))
        return 0

    if target is None:
        print(json.dumps({
            "ok": False,
            "error": "missing_credential_file: no DOOPS_CRED_FILE_* credential materialized for this invocation",
        }, ensure_ascii=False))
        return 2

    if args.mode == "explore":
        explore_sql = {
            "mysql": "SHOW TABLES;",
            "postgres": "SELECT table_schema, table_name FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema') ORDER BY 1,2;",
            "mongodb": "JSON.stringify(db.getCollectionNames());",
        }.get(target.engine, "SHOW TABLES;")
        rc, out, err = execute_raw(target, explore_sql, timeout=args.timeout)
        trimmed, total_rows, truncated = truncate_rows(out, args.max_rows)
        print(json.dumps({
            "ok": rc == 0,
            "mode": "explore",
            "engine": target.engine,
            "database": target.database,
            "rows": total_rows,
            "truncated": truncated,
            "output": trimmed,
            "error": err.strip() if rc != 0 else "",
        }, ensure_ascii=False))
        return 0 if rc == 0 else 1

    if args.mode == "migrate":
        if not args.dir:
            print(json.dumps({"ok": False, "error": "--dir is required for --mode migrate"}, ensure_ascii=False))
            return 2
        res = run_migrate(
            target,
            args.dir,
            dry_run=args.dry_run,
            allow_destructive=args.allow_destructive,
            timeout=args.timeout,
        )
        print(json.dumps(res, ensure_ascii=False))
        return 0 if res.get("ok") else 1

    sql_text = args.sql
    if not sql_text and args.file:
        sql_text = Path(args.file).read_text(encoding="utf-8")

    if args.mode == "query":
        ok, err_msg, stmts = validate_policy(sql_text, engine=target.engine, read_only=True)
        if not ok:
            print(json.dumps({"ok": False, "mode": "query", "error": err_msg}, ensure_ascii=False))
            return 2
        t0 = time.monotonic()
        rc, out, err = execute_raw(target, sql_text, timeout=args.timeout)
        elapsed_ms = int((time.monotonic() - t0) * 1000)
        trimmed, total_rows, truncated = truncate_rows(out, args.max_rows)
        print(json.dumps({
            "ok": rc == 0,
            "mode": "query",
            "engine": target.engine,
            "database": target.database,
            "statements": len(stmts),
            "rows": total_rows,
            "truncated": truncated,
            "duration_ms": elapsed_ms,
            "output": trimmed,
            "error": err.strip() if rc != 0 else "",
        }, ensure_ascii=False))
        return 0 if rc == 0 else 1

    if args.mode == "execute":
        ok, err_msg, stmts = validate_policy(
            sql_text, engine=target.engine, read_only=False, allow_destructive=args.allow_destructive
        )
        if not ok:
            print(json.dumps({"ok": False, "mode": "execute", "error": err_msg}, ensure_ascii=False))
            return 2
        if args.dry_run:
            print(json.dumps({
                "ok": True,
                "mode": "execute",
                "dry_run": True,
                "engine": target.engine,
                "database": target.database,
                "statements": len(stmts),
            }, ensure_ascii=False))
            return 0
        t0 = time.monotonic()
        rc, out, err = execute_raw(target, sql_text, timeout=args.timeout)
        elapsed_ms = int((time.monotonic() - t0) * 1000)
        print(json.dumps({
            "ok": rc == 0,
            "mode": "execute",
            "dry_run": False,
            "engine": target.engine,
            "database": target.database,
            "statements": len(stmts),
            "duration_ms": elapsed_ms,
            "output": out.strip(),
            "error": err.strip() if rc != 0 else "",
        }, ensure_ascii=False))
        return 0 if rc == 0 else 1

    if args.mode == "schema_diff":
        if not args.file:
            print(json.dumps({"ok": False, "mode": "schema_diff", "error": "--file is required for --mode schema_diff"}, ensure_ascii=False))
            return 2
        desired_sql = Path(args.file).read_text(encoding="utf-8")
        desired_tables = sorted(set(re.findall(r"CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?[`\"]?([A-Za-z0-9_]+)[`\"]?", desired_sql, re.IGNORECASE)))
        rc, out, err = execute_raw(
            target,
            "SHOW TABLES;" if target.engine == "mysql" else "SELECT table_name FROM information_schema.tables WHERE table_schema='public';",
            timeout=args.timeout,
        )
        if rc != 0:
            print(json.dumps({"ok": False, "mode": "schema_diff", "error": err.strip()}, ensure_ascii=False))
            return 1
        existing_tables = sorted(ln.strip() for ln in out.splitlines()[1:] if ln.strip())
        missing = sorted(set(desired_tables) - set(existing_tables))
        extra = sorted(set(existing_tables) - set(desired_tables))
        print(json.dumps({
            "ok": True,
            "mode": "schema_diff",
            "engine": target.engine,
            "database": target.database,
            "desired_tables": desired_tables,
            "existing_tables": existing_tables,
            "missing_in_db": missing,
            "extra_in_db": extra,
        }, ensure_ascii=False))
        return 0

    return 2


if __name__ == "__main__":
    raise SystemExit(main())
