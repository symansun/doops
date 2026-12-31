"""Behavioral tests for the standalone DoSql plugin (engine, policy, MCP)."""
from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

PLUGIN_ROOT = Path(__file__).resolve().parent
SCRIPTS_DIR = PLUGIN_ROOT / "scripts"
MCP_SERVER = PLUGIN_ROOT / "mcp" / "server.py"
sys.path.insert(0, str(SCRIPTS_DIR))
import dosql_exec  # noqa: E402


def test_sql_splitter_handles_comments_and_quotes():
    sql = """
    -- leading comment with ; semicolon
    SELECT 'a;b' AS x, "c;d" AS y /* inline ; comment */;
    # hash comment
    SELECT 2;
    """
    stmts = dosql_exec.split_sql_statements(sql)
    assert len(stmts) == 2
    assert stmts[0].startswith("SELECT 'a;b'")
    assert stmts[1] == "SELECT 2"


@pytest.mark.parametrize("sql", [
    "SELECT 1",
    "SHOW TABLES",
    "DESCRIBE users",
    "EXPLAIN SELECT * FROM users WHERE id = 1",
    "WITH cte AS (SELECT id FROM users) SELECT * FROM cte",
])
def test_readonly_policy_allows_safe_queries(sql):
    ok, err, stmts = dosql_exec.validate_sql_policy(sql, read_only=True)
    assert ok, err
    assert len(stmts) == 1


@pytest.mark.parametrize("sql", [
    "INSERT INTO users VALUES (1)",
    "UPDATE users SET name='x' WHERE id=1",
    "DELETE FROM users WHERE id=1",
    "DROP TABLE users",
    "SELECT 1; DELETE FROM users WHERE id=1",
    "WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d",
    "SELECT * FROM users INTO OUTFILE '/tmp/x'",
])
def test_readonly_policy_blocks_writes_and_cte_escapes(sql):
    ok, err, _ = dosql_exec.validate_sql_policy(sql, read_only=True)
    assert not ok
    assert "readonly_violation" in err


def test_execute_policy_blocks_unsafe_mutations_by_default():
    ok, err, _ = dosql_exec.validate_sql_policy("UPDATE users SET active = 0", read_only=False)
    assert not ok and "unsafe_mutation_blocked" in err

    ok, err, _ = dosql_exec.validate_sql_policy("DELETE FROM users", read_only=False)
    assert not ok and "unsafe_mutation_blocked" in err

    ok, err, _ = dosql_exec.validate_sql_policy("DROP TABLE users", read_only=False)
    assert not ok and "destructive_blocked" in err

    ok, err, _ = dosql_exec.validate_sql_policy("TRUNCATE TABLE audit_log", read_only=False)
    assert not ok and "destructive_blocked" in err

    # Safe scoped mutation passes
    ok, err, stmts = dosql_exec.validate_sql_policy("UPDATE users SET active = 0 WHERE id = 42", read_only=False)
    assert ok and not err and len(stmts) == 1

    # Explicit opt-in allows destructive DDL
    ok, err, _ = dosql_exec.validate_sql_policy("DROP TABLE tmp_stage", read_only=False, allow_destructive=True)
    assert ok and not err


def test_credential_file_parsing_and_redaction(tmp_path, monkeypatch):
    canary = "SYNTHETIC_DB_PASS_99887766"
    cred_file = tmp_path / "cred.json"
    cred_file.write_text(json.dumps({
        "connection_uri": f"mysql://appuser:{canary}@10.0.0.5:3306/lab_test",
    }), encoding="utf-8")
    os.chmod(cred_file, 0o600)
    monkeypatch.setenv("DOOPS_CRED_FILE_DB", str(cred_file))

    target = dosql_exec.load_credential_from_env()
    assert target is not None
    assert target.engine == "mysql"
    assert target.host == "10.0.0.5"
    assert target.port == 3306
    assert target.user == "appuser"
    assert target.database == "lab_test"

    scrubbed = dosql_exec.redact_text(f"error connecting mysql://appuser:{canary}@10.0.0.5:3306/lab_test ({canary})", target.secret_values())
    assert canary not in scrubbed


def test_inspect_without_credential_reports_coverage_gap():
    res = dosql_exec.run_inspect(None, warn_ms=500, timeout=5)
    assert res["status"] == "pass"
    assert res["checks"][0]["signal_class"] == "coverage_gap"


def test_mcp_server_initialize_tools_and_secret_rejection(tmp_path):
    mig_dir = tmp_path / "migrations"
    mig_dir.mkdir()
    (mig_dir / "001_init.sql").write_text("CREATE TABLE demo (id INT PRIMARY KEY);\n", encoding="utf-8")

    requests = [
        {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}},
        {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
        {"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {
            "name": "query",
            "arguments": {"sql": "SELECT 1", "password": "SYNTHETIC_FORBIDDEN_PASSWORD"},
        }},
        {"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": {
            "name": "migrate_plan",
            "arguments": {"dir": str(mig_dir)},
        }},
    ]
    proc = subprocess.run(
        [sys.executable, str(MCP_SERVER)],
        input="\n".join(json.dumps(r) for r in requests) + "\n",
        capture_output=True,
        text=True,
        check=True,
    )
    responses = [json.loads(ln) for ln in proc.stdout.splitlines() if ln.strip()]
    assert len(responses) == 4
    assert responses[0]["result"]["serverInfo"]["name"] == "dosql-plugin-mcp"

    tool_names = {t["name"] for t in responses[1]["result"]["tools"]}
    assert tool_names == {"explore", "query", "inspect_health", "schema_diff", "migrate_plan", "execute", "migrate_apply"}

    # Plaintext password argument must be rejected
    assert responses[2]["result"]["isError"] is True
    assert "plaintext_secret_forbidden" in responses[2]["result"]["content"][0]["text"]

    # migrate_plan succeeds offline and returns SHA-256 checksum
    assert responses[3]["result"]["isError"] is False
    plan_payload = json.loads(responses[3]["result"]["content"][0]["text"])
    assert plan_payload["ok"] is True
    assert plan_payload["dry_run"] is True
    assert len(plan_payload["plan"]) == 1
    assert plan_payload["plan"][0]["version"] == "001_init.sql"
    assert len(plan_payload["plan"][0]["sha256"]) == 64
