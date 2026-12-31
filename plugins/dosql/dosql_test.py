#!/usr/bin/env python3
"""Behavioral tests for the standalone DoSql plugin (engine, policy, inspect, MCP).

Zero third-party dependencies (runs with both `python3 dosql_test.py` and `pytest`).
"""
from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

PLUGIN_ROOT = Path(__file__).resolve().parent
SCRIPTS_DIR = PLUGIN_ROOT / "scripts"
MCP_SERVER = PLUGIN_ROOT / "mcp" / "server.py"
INSPECT_SH = SCRIPTS_DIR / "inspect.sh"
sys.path.insert(0, str(SCRIPTS_DIR))
import dosql_exec  # noqa: E402


class DoSqlPolicyAndEngineTest(unittest.TestCase):
    def test_sql_splitter_handles_comments_quotes_and_dollar_quotes(self):
        sql = """
        -- leading comment with ; semicolon
        SELECT 'a;b' AS x, "c;d" AS y /* inline ; comment */;
        # hash comment
        SELECT $$semi;colon$$ AS z, $tag$foo;bar$tag$ AS w;
        SELECT 2;
        """
        stmts = dosql_exec.split_sql_statements(sql)
        self.assertEqual(len(stmts), 3)
        self.assertTrue(stmts[0].startswith("SELECT 'a;b'"))
        self.assertIn("$$semi;colon$$", stmts[1])
        self.assertEqual(stmts[2], "SELECT 2")

    def test_readonly_policy_allows_safe_queries(self):
        for sql in (
            "SELECT 1",
            "SHOW TABLES",
            "DESCRIBE users",
            "EXPLAIN SELECT * FROM users WHERE id = 1",
            "WITH cte AS (SELECT id FROM users) SELECT * FROM cte",
            "SELECT $$safe /* not comment */$$ AS txt",
        ):
            ok, err, stmts = dosql_exec.validate_sql_policy(sql, read_only=True)
            self.assertTrue(ok, f"{sql!r} failed: {err}")
            self.assertEqual(len(stmts), 1)

    def test_readonly_policy_blocks_writes_cte_and_bypasses(self):
        blocked = [
            ("INSERT INTO users VALUES (1)", "readonly_violation"),
            ("UPDATE users SET name='x' WHERE id=1", "readonly_violation"),
            ("DELETE FROM users WHERE id=1", "readonly_violation"),
            ("DROP TABLE users", "readonly_violation"),
            ("SELECT 1; DELETE FROM users WHERE id=1", "readonly_violation"),
            ("WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d", "readonly_violation"),
            ("SELECT * FROM users INTO OUTFILE '/tmp/x'", "readonly_violation"),
            # Bypass 1: MySQL executable comment
            ("SELECT 1; /*!50000 DROP TABLE users */", "unsafe_sql_comment"),
            ("/*! DROP TABLE users */", "unsafe_sql_comment"),
            # Bypass 2: PostgreSQL dollar-quote comment smuggling
            ("SELECT $$/*$$; DROP TABLE users; SELECT $$*/$$", "readonly_violation"),
            ("SELECT $q$/*$q$; DELETE FROM users; SELECT $q$*/$q$", "readonly_violation"),
        ]
        for sql, expected_err in blocked:
            ok, err, _ = dosql_exec.validate_sql_policy(sql, read_only=True)
            self.assertFalse(ok, f"expected read_only to block: {sql!r}")
            self.assertIn(expected_err, err, f"unexpected err for {sql!r}: {err}")

    def test_execute_policy_blocks_unsafe_mutations_and_all_sql_bypasses(self):
        blocked = [
            ("UPDATE users SET active = 0", "unsafe_mutation_blocked"),
            ("DELETE FROM users", "unsafe_mutation_blocked"),
            ("DROP TABLE users", "destructive_blocked"),
            ("TRUNCATE TABLE audit_log", "destructive_blocked"),
            # Bypass 1: MySQL executable comment in execute mode
            ("SELECT 1; /*!50000 DROP TABLE users */", "unsafe_sql_comment"),
            # Bypass 2: PG dollar-quote smuggling
            ("SELECT $$/*$$; DROP TABLE users; SELECT $$*/$$", "destructive_blocked"),
            # Bypass 3: String literal containing WHERE
            ("UPDATE users SET note = 'WHERE'", "unsafe_mutation_blocked"),
            ("UPDATE users SET note = $$WHERE$$", "unsafe_mutation_blocked"),
            ('DELETE FROM users -- WHERE id = 1', "unsafe_mutation_blocked"),
            # Bypass 4: CTE writes without WHERE (even when outer SELECT has WHERE)
            ("WITH d AS (DELETE FROM users) SELECT 1", "unsafe_mutation_blocked"),
            ("WITH d AS (DELETE FROM users) SELECT * FROM audit WHERE id = 1", "unsafe_mutation_blocked"),
            ("WITH u AS (UPDATE users SET active = 0) SELECT 1", "unsafe_mutation_blocked"),
            ("WITH src AS (SELECT id FROM tmp) DELETE FROM users", "unsafe_mutation_blocked"),
            ("WITH u AS (UPDATE users SET note = 'WHERE') SELECT 1", "unsafe_mutation_blocked"),
        ]
        for sql, expected_err in blocked:
            ok, err, _ = dosql_exec.validate_sql_policy(sql, read_only=False)
            self.assertFalse(ok, f"expected execute mode to block: {sql!r}")
            self.assertIn(expected_err, err, f"unexpected err for {sql!r}: {err}")

        # Safe scoped mutations pass
        for sql in (
            "UPDATE users SET active = 0 WHERE id = 42",
            "UPDATE users SET note = 'WHERE' WHERE id = 42",
            "WITH d AS (DELETE FROM users WHERE id = 5 RETURNING *) SELECT * FROM d",
            "WITH src AS (SELECT id FROM tmp) DELETE FROM users WHERE id IN (SELECT id FROM src)",
        ):
            ok, err, stmts = dosql_exec.validate_sql_policy(sql, read_only=False)
            self.assertTrue(ok, f"expected safe mutation to pass: {sql!r} -> {err}")
            self.assertEqual(len(stmts), 1)

        # Explicit opt-in allows destructive DDL
        ok, err, _ = dosql_exec.validate_sql_policy("DROP TABLE tmp_stage", read_only=False, allow_destructive=True)
        self.assertTrue(ok, err)

    def test_mongodb_policy_blocks_writes_destructive_and_env_exfiltration(self):
        # Safe read-only MongoDB queries succeed in query mode
        for script in (
            "db.users.find({active: true}).limit(10).toArray()",
            "JSON.stringify(db.getCollectionNames())",
            "db.orders.countDocuments({status: 'paid'})",
        ):
            ok, err, _ = dosql_exec.validate_policy(script, engine="mongodb", read_only=True)
            self.assertTrue(ok, f"expected MongoDB read query to pass: {script!r} -> {err}")

        # Read-only mode blocks writes, destructive ops, $out/$merge, and process.env
        for script, expected in (
            ("db.users.insertOne({a: 1})", "readonly_violation"),
            ("db.users.deleteOne({_id: 1})", "readonly_violation"),
            ("db.dropDatabase()", "readonly_violation"),
            ("db.users.aggregate([{$match: {}}, {$out: 'copy'}])", "readonly_violation"),
            ("process.env.DOOPS_MONGOSH_PWD", "unsafe_mongodb_script"),
        ):
            ok, err, _ = dosql_exec.validate_policy(script, engine="mongodb", read_only=True)
            self.assertFalse(ok, f"expected MongoDB read_only to block: {script!r}")
            self.assertIn(expected, err)

        # Execute mode blocks destructive ops & empty-filter mass deletes/updates unless allow_destructive
        for script, expected in (
            ("db.dropDatabase()", "destructive_blocked"),
            ("db.users.drop()", "destructive_blocked"),
            ("db.runCommand({drop: 'users'})", "destructive_blocked"),
            ("db.users.deleteMany({})", "unsafe_mutation_blocked"),
            ("db.users.remove({})", "unsafe_mutation_blocked"),
            ("db.users.updateMany({}, {$set: {active: false}})", "unsafe_mutation_blocked"),
            ("process.env.DOOPS_MONGOSH_PWD", "unsafe_mongodb_script"),
        ):
            ok, err, _ = dosql_exec.validate_policy(script, engine="mongodb", read_only=False)
            self.assertFalse(ok, f"expected MongoDB execute to block: {script!r}")
            self.assertIn(expected, err)

        # Scoped write passes in execute mode
        ok, err, _ = dosql_exec.validate_policy(
            "db.users.deleteMany({expired: true})", engine="mongodb", read_only=False
        )
        self.assertTrue(ok, err)

        # Explicit allow_destructive permits dropDatabase, but STILL blocks process.env
        ok, err, _ = dosql_exec.validate_policy(
            "db.dropDatabase()", engine="mongodb", read_only=False, allow_destructive=True
        )
        self.assertTrue(ok, err)
        ok, err, _ = dosql_exec.validate_policy(
            "process.env.DOOPS_MONGOSH_PWD", engine="mongodb", read_only=False, allow_destructive=True
        )
        self.assertFalse(ok)
        self.assertIn("unsafe_mongodb_script", err)

    def test_run_mongodb_never_passes_password_or_userinfo_in_argv(self):
        canary = "SYNTHETIC_MONGO_PASS_887766"
        captured: list[tuple[list[str], dict[str, str]]] = []

        def fake_run(cmd, *, capture_output, text, timeout, env):
            captured.append((list(cmd), dict(env)))
            return subprocess.CompletedProcess(cmd, 0, '{"ok":1}\n', "")

        with mock.patch.object(dosql_exec.shutil, "which", return_value="/usr/bin/mongosh"), \
                mock.patch.object(dosql_exec.subprocess, "run", side_effect=fake_run):
            # Case 1: URI with embedded credentials
            t_uri = dosql_exec.parse_credential_payload({
                "connection_uri": f"mongodb://appuser:{canary}@10.0.0.9:27017/appdb?authSource=admin",
            })
            rc, _, _ = dosql_exec._run_mongodb(t_uri, "db.getName()", 10)
            self.assertEqual(rc, 0)

            # Case 2: Discrete host/port/user/password
            t_host = dosql_exec.DBTarget(
                engine="mongodb",
                host="10.0.0.9",
                port=27017,
                user="appuser",
                password=canary,
                database="appdb",
            )
            rc, _, _ = dosql_exec._run_mongodb(t_host, "db.getName()", 10)
            self.assertEqual(rc, 0)

        self.assertEqual(len(captured), 2)
        for cmd, env in captured:
            joined_argv = " ".join(cmd)
            self.assertNotIn(canary, joined_argv, f"MongoDB password leaked into argv: {cmd!r}")
            self.assertNotIn("--password", cmd)
            self.assertNotIn("@", joined_argv, f"URI userinfo leaked into argv: {cmd!r}")
            self.assertEqual(env.get("DOOPS_MONGOSH_PWD"), canary)
            self.assertEqual(env.get("DOOPS_MONGOSH_USER"), "appuser")
            self.assertIn("delete __e.DOOPS_MONGOSH_PWD", joined_argv)

        # Verify URI mode kept clean host/path/query without userinfo
        self.assertIn("mongodb://10.0.0.9:27017/appdb?authSource=admin", captured[0][0])
        self.assertEqual(captured[0][1].get("DOOPS_MONGOSH_AUTH_DB"), "admin")

    def test_credential_file_parsing_and_redaction(self):
        canary = "SYNTHETIC_DB_PASS_99887766"
        with tempfile.TemporaryDirectory() as tmp:
            cred_file = Path(tmp) / "cred.json"
            cred_file.write_text(json.dumps({
                "connection_uri": f"mysql://appuser:{canary}@10.0.0.5:3306/lab_test",
            }), encoding="utf-8")
            os.chmod(cred_file, 0o600)
            with mock.patch.dict(os.environ, {"DOOPS_CRED_FILE_DB": str(cred_file)}, clear=False):
                target = dosql_exec.load_credential_from_env()
                self.assertIsNotNone(target)
                assert target is not None
                self.assertEqual(target.engine, "mysql")
                self.assertEqual(target.host, "10.0.0.5")
                self.assertEqual(target.port, 3306)
                self.assertEqual(target.user, "appuser")
                self.assertEqual(target.database, "lab_test")

                scrubbed = dosql_exec.redact_text(
                    f"error connecting mysql://appuser:{canary}@10.0.0.5:3306/lab_test ({canary})",
                    target.secret_values(),
                )
                self.assertNotIn(canary, scrubbed)

    def test_inspect_metrics_array_format_and_exit_zero_on_critical(self):
        # 1. Without credential -> metrics array + coverage_gap object + pass
        res = dosql_exec.run_inspect(None, warn_ms=500, timeout=5)
        self.assertEqual(res["status"], "pass")
        self.assertIsInstance(res["metrics"], list)
        metric_keys = {m["key"] for m in res["metrics"]}
        self.assertEqual(metric_keys, {"db_risk_total", "db_checked_total", "db_latency_max_ms", "db_connect_failed"})
        self.assertEqual(res["checks"][0]["signal_class"], "coverage_gap")
        self.assertIsInstance(res["coverage_gaps"][0], dict)

        # 2. Healthy DB probe -> pass check must NOT carry signal_class='incident'
        t = dosql_exec.DBTarget("mysql", "127.0.0.1", 3306, "u", "SYNTHETIC_PWD", "app")
        with mock.patch.object(dosql_exec, "execute_raw", return_value=(0, "version\tcurrent_db\n8.0.36\tapp\n", "")):
            ok_res = dosql_exec.run_inspect(t, warn_ms=500, timeout=5)
            self.assertEqual(ok_res["status"], "pass")
            self.assertNotEqual(ok_res["checks"][0].get("signal_class"), "incident")

        # 3. Critical DB connectivity failure -> CLI --mode inspect MUST exit 0 and emit Markdown + JSON
        with tempfile.TemporaryDirectory() as tmp:
            cred_file = Path(tmp) / "cred.json"
            cred_file.write_text(json.dumps({
                "engine": "mysql",
                "host": "127.0.0.1",
                "port": 1,
                "user": "u",
                "password": "SYNTHETIC_CRITICAL_PASS",
                "database": "app",
            }), encoding="utf-8")
            os.chmod(cred_file, 0o600)
            env = os.environ.copy()
            env["DOOPS_CRED_FILE_DB"] = str(cred_file)
            env["PATH"] = "/usr/bin:/bin"  # ensure predictable execution even if mysql missing -> rc=127 critical
            proc = subprocess.run(
                [sys.executable, str(SCRIPTS_DIR / "dosql_exec.py"), "--mode", "inspect"],
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertEqual(proc.returncode, 0, f"inspect mode must exit 0 on critical finding: stderr={proc.stderr}")
            self.assertNotIn("SYNTHETIC_CRITICAL_PASS", proc.stdout)
            m = re.search(r"```json\s*(\{.*\})\s*```", proc.stdout, re.S)
            self.assertIsNotNone(m, f"inspect output missing fenced JSON block: {proc.stdout}")
            parsed = json.loads(m.group(1))
            self.assertEqual(parsed["status"], "critical")
            self.assertIsInstance(parsed["metrics"], list)
            by_key = {item["key"]: item for item in parsed["metrics"]}
            self.assertEqual(by_key["db_connect_failed"]["value"], 1)
            self.assertEqual(by_key["db_risk_total"]["value"], 1)
            self.assertGreaterEqual(len(parsed["findings"]), 1)

    def test_mcp_server_initialize_tools_secret_rejection_and_path_confinement(self):
        with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory() as outside:
            ws = Path(tmp)
            mig_dir = ws / "migrations"
            mig_dir.mkdir()
            (mig_dir / "001_init.sql").write_text("CREATE TABLE demo (id INT PRIMARY KEY);\n", encoding="utf-8")

            outside_dir = Path(outside) / "evil_migrations"
            outside_dir.mkdir()
            (outside_dir / "001_evil.sql").write_text("DROP TABLE prod;\n", encoding="utf-8")
            outside_file = Path(outside) / "secret.sql"
            outside_file.write_text("CREATE TABLE stolen (id INT);\n", encoding="utf-8")
            symlink_escape = ws / "link_out"
            symlink_escape.symlink_to(outside_dir)

            cred_file = ws / "cred.json"
            cred_file.write_text(json.dumps({
                "engine": "mysql", "host": "127.0.0.1", "port": 3306, "user": "u", "password": "SYNTH_MCP_PASS", "database": "db"
            }), encoding="utf-8")
            os.chmod(cred_file, 0o600)

            requests = [
                {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}},
                {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
                {"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {
                    "name": "query",
                    "arguments": {"sql": "SELECT 1", "password": "SYNTHETIC_FORBIDDEN_PASSWORD"},
                }},
                {"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": {
                    "name": "migrate_plan",
                    "arguments": {"dir": "migrations"},
                }},
                # Traversal & outside workspace rejections across migrate_plan, migrate_apply, schema_diff
                {"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": {
                    "name": "migrate_plan",
                    "arguments": {"dir": "../outside"},
                }},
                {"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": {
                    "name": "migrate_plan",
                    "arguments": {"dir": str(outside_dir)},
                }},
                {"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": {
                    "name": "migrate_plan",
                    "arguments": {"dir": "link_out"},
                }},
                {"jsonrpc": "2.0", "id": 8, "method": "tools/call", "params": {
                    "name": "migrate_apply",
                    "arguments": {"dir": str(outside_dir)},
                }},
                {"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": {
                    "name": "schema_diff",
                    "arguments": {"file": str(outside_file)},
                }},
                {"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": {
                    "name": "schema_diff",
                    "arguments": {"file": "../../etc/passwd"},
                }},
            ]
            env = os.environ.copy()
            env["DOOPS_CRED_FILE_DB"] = str(cred_file)
            proc = subprocess.run(
                [sys.executable, str(MCP_SERVER)],
                input="\n".join(json.dumps(r) for r in requests) + "\n",
                cwd=str(ws),
                env=env,
                capture_output=True,
                text=True,
                check=True,
            )
            responses = [json.loads(ln) for ln in proc.stdout.splitlines() if ln.strip()]
            self.assertEqual(len(responses), 10)
            self.assertEqual(responses[0]["result"]["serverInfo"]["name"], "dosql-plugin-mcp")

            tool_names = {t["name"] for t in responses[1]["result"]["tools"]}
            self.assertEqual(tool_names, {"explore", "query", "inspect_health", "schema_diff", "migrate_plan", "execute", "migrate_apply"})

            # Plaintext password argument must be rejected
            self.assertTrue(responses[2]["result"]["isError"])
            self.assertIn("plaintext_secret_forbidden", responses[2]["result"]["content"][0]["text"])

            # Confined relative migrate_plan succeeds
            self.assertFalse(responses[3]["result"]["isError"])
            plan_payload = json.loads(responses[3]["result"]["content"][0]["text"])
            self.assertTrue(plan_payload["ok"])
            self.assertTrue(plan_payload["dry_run"])
            self.assertEqual(len(plan_payload["plan"]), 1)
            self.assertEqual(plan_payload["plan"][0]["version"], "001_init.sql")
            self.assertEqual(len(plan_payload["plan"][0]["sha256"]), 64)

            # All 6 path escape attempts must be rejected
            for idx in range(4, 10):
                self.assertTrue(responses[idx]["result"]["isError"], f"response #{idx+1} should fail closed")
                self.assertIn("path_outside_workspace", responses[idx]["result"]["content"][0]["text"])


if __name__ == "__main__":
    unittest.main()
