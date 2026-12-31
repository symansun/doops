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
from pathlib import Path
from typing import Any
from urllib.parse import unquote, urlparse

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
    r"^\s*(?:DROP\s+(?:DATABASE|SCHEMA|TABLE)|TRUNCATE\s+(?:TABLE\s+)?)",
    re.IGNORECASE,
)
UPDATE_DELETE_RE = re.compile(r"^\s*(UPDATE|DELETE)\b", re.IGNORECASE)
HAS_WHERE_RE = re.compile(r"\bWHERE\b", re.IGNORECASE)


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


def strip_sql_comments(sql: str) -> str:
    """Strip --, #, and /* */ comments while preserving string literals."""
    out: list[str] = []
    i, n = 0, len(sql)
    in_single = False
    in_double = False
    in_backtick = False
    while i < n:
        ch = sql[i]
        nxt = sql[i + 1] if i + 1 < n else ""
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
                in_double = False
            i += 1
            continue
        if in_backtick:
            out.append(ch)
            if ch == "`":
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
            i += 2
            while i + 1 < n and not (sql[i] == "*" and sql[i + 1] == "/"):
                i += 1
            i += 2
            out.append(" ")
        else:
            out.append(ch)
            i += 1
    return "".join(out)


def split_sql_statements(sql: str) -> list[str]:
    """Split SQL text into individual statements respecting quotes and comments."""
    cleaned = strip_sql_comments(sql)
    stmts: list[str] = []
    buf: list[str] = []
    in_single = False
    in_double = False
    in_backtick = False
    i, n = 0, len(cleaned)
    while i < n:
        ch = cleaned[i]
        nxt = cleaned[i + 1] if i + 1 < n else ""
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
                in_double = False
            i += 1
            continue
        if in_backtick:
            buf.append(ch)
            if ch == "`":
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
    stmts = split_sql_statements(sql)
    if not stmts:
        return False, "empty_sql: no executable SQL statements found", []
    for idx, stmt in enumerate(stmts, start=1):
        kw = first_sql_keyword(stmt)
        if not kw:
            return False, f"invalid_sql: statement #{idx} has no recognizable leading keyword", []
        if read_only:
            if kw not in READ_ONLY_PREFIXES:
                return False, f"readonly_violation: statement #{idx} starts with {kw!r}, not allowed in query mode", []
            # Guard against CTE wrapping write statements: WITH ... DELETE/UPDATE/INSERT
            if kw == "WITH":
                tokens = re.findall(r"\b[A-Za-z_]+\b", re.sub(r"'[^']*'|\"[^\"]*\"", " ", stmt))
                for tok in tokens[1:]:
                    if tok.upper() in WRITE_KEYWORDS:
                        return False, f"readonly_violation: statement #{idx} CTE contains write keyword {tok.upper()!r}", []
            if re.search(r"\bINTO\s+(?:OUTFILE|DUMPFILE)\b", stmt, re.IGNORECASE):
                return False, f"readonly_violation: statement #{idx} attempts file export via INTO OUTFILE/DUMPFILE", []
        else:
            if not allow_destructive:
                if DESTRUCTIVE_RE.search(stmt):
                    return (
                        False,
                        f"destructive_blocked: statement #{idx} performs DROP/TRUNCATE (pass --allow-destructive only after explicit approval)",
                        [],
                    )
                if UPDATE_DELETE_RE.search(stmt) and not HAS_WHERE_RE.search(stmt):
                    return (
                        False,
                        f"unsafe_mutation_blocked: statement #{idx} runs UPDATE/DELETE without a WHERE clause",
                        [],
                    )
    return True, "", stmts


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


def _run_mysql(target: DBTarget, sql: str, timeout: int) -> tuple[int, str, str]:
    cli = shutil.which("mysql") or shutil.which("mariadb")
    if not cli:
        return 127, "", "mysql_cli_missing: neither 'mysql' nor 'mariadb' client is installed on this Agent"
    fd, cfg_path = tempfile.mkstemp(prefix="dosql-my-", suffix=".cnf")
    try:
        os.chmod(cfg_path, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write("[client]\n")
            fh.write(f"host={target.host}\n")
            fh.write(f"port={target.port}\n")
            if target.user:
                fh.write(f"user={target.user}\n")
            if target.password:
                escaped = target.password.replace("\\", "\\\\").replace('"', '\\"')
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


def _run_mongodb(target: DBTarget, script: str, timeout: int) -> tuple[int, str, str]:
    cli = shutil.which("mongosh") or shutil.which("mongo")
    if not cli:
        return 127, "", "mongosh_cli_missing: neither 'mongosh' nor 'mongo' client is installed on this Agent"
    env = os.environ.copy()
    if target.uri:
        cmd = [cli, "--quiet", target.uri, "--eval", script]
    else:
        cmd = [cli, "--quiet", "--host", target.host, "--port", str(target.port)]
        if target.user:
            cmd.extend(["--username", target.user])
        if target.password:
            env["DOOPS_MONGOSH_PWD"] = target.password
            cmd.extend(["--password", target.password])
        if target.database:
            cmd.append(target.database)
        cmd.extend(["--eval", script])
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


def run_inspect(target: DBTarget | None, warn_ms: int, timeout: int) -> dict[str, Any]:
    """Emit a DoOps-compatible EvidenceEnvelope JSON for monitor runs."""
    checks: list[dict[str, Any]] = []
    resources: list[dict[str, Any]] = []
    metrics: dict[str, float] = {
        "db_checked_total": 0,
        "db_connect_failed": 0,
        "db_latency_max_ms": 0,
        "db_risk_total": 0,
    }

    if target is None:
        checks.append({
            "id": "dosql.credential_bound",
            "name": "数据库凭据绑定",
            "status": "info",
            "signal_class": "coverage_gap",
            "value": "未绑定",
            "detail": "未传入 DOOPS_CRED_FILE_* 数据库凭据，跳过在线库探活；请在巡检参数中绑定 DB_CREDENTIAL。",
        })
        return {
            "status": "pass",
            "summary": "DoSql 巡检未绑定 DB_CREDENTIAL（覆盖缺口）",
            "metrics": metrics,
            "checks": checks,
            "resources": resources,
        }

    metrics["db_checked_total"] = 1
    probe_sql = {
        "mysql": "SELECT VERSION() AS version, DATABASE() AS current_db;",
        "postgres": "SELECT version() AS version, current_database() AS current_db;",
        "mongodb": "JSON.stringify({version: db.version(), current_db: db.getName()});",
    }.get(target.engine, "SELECT 1;")

    t0 = time.monotonic()
    rc, out, err = execute_raw(target, probe_sql, timeout=timeout)
    latency_ms = int((time.monotonic() - t0) * 1000)
    metrics["db_latency_max_ms"] = latency_ms

    if rc != 0:
        metrics["db_connect_failed"] = 1
        metrics["db_risk_total"] = 1
        checks.append({
            "id": "dosql.connectivity",
            "name": "数据库连通性",
            "status": "critical",
            "signal_class": "incident",
            "value": f"失败 (exit={rc})",
            "detail": err.strip()[:400] or "connect failed",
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
            "status": "critical",
            "summary": f"{target.engine} ({target.host}:{target.port}) 连通失败",
            "metrics": metrics,
            "checks": checks,
            "resources": resources,
        }

    lines = [ln for ln in out.splitlines() if ln.strip()]
    version = lines[1].split("\t")[0] if len(lines) >= 2 else (lines[0] if lines else "unknown")
    lat_status = "warning" if latency_ms >= warn_ms else "pass"
    if lat_status != "pass":
        metrics["db_risk_total"] += 1
    checks.append({
        "id": "dosql.connectivity",
        "name": "数据库连通性与延迟",
        "status": lat_status,
        "signal_class": "warning" if lat_status == "warning" else "incident",
        "value": f"{latency_ms}ms",
        "detail": f"{target.engine} {version} ({target.host}:{target.port}/{target.database})",
    })
    resources.append({
        "name": target.database or target.source or "default",
        "engine": target.engine,
        "host": f"{target.host}:{target.port}",
        "version": version[:64],
        "latency_ms": latency_ms,
        "status": lat_status,
    })
    return {
        "status": lat_status,
        "summary": f"{target.engine} ({target.host}:{target.port}/{target.database}) 在线，延迟 {latency_ms}ms",
        "metrics": metrics,
        "checks": checks,
        "resources": resources,
    }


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
    parser.add_argument("--max-rows", type=int, default=int(os.environ.get("DOOPS_INPUT_MAX_ROWS", "200") or "200"))
    parser.add_argument("--warn-ms", type=int, default=int(os.environ.get("DOOPS_INPUT_LATENCY_WARN_MS", "500") or "500"))
    parser.add_argument("--timeout", type=int, default=60)
    args = parser.parse_args(argv)

    target = load_credential_from_env(args.cred_key, engine_override=args.engine)

    if args.mode == "inspect":
        result = run_inspect(target, warn_ms=args.warn_ms, timeout=args.timeout)
        print(json.dumps(result, ensure_ascii=False))
        return 0 if result["status"] != "critical" else 1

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
        ok, err_msg, stmts = validate_sql_policy(sql_text, read_only=True)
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
        ok, err_msg, stmts = validate_sql_policy(
            sql_text, read_only=False, allow_destructive=args.allow_destructive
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
