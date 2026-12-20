package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackCLIHistoryToDirAndLoadVerify(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrations")
	historyJSON := []byte(`{
		"engine": "mysql",
		"records": [
			{"mode": "query", "kind": "read", "statement": "SELECT 1", "stmt_hash": "h0", "status": "succeeded"},
			{"mode": "dry_run", "kind": "dml", "statement": "UPDATE orders SET v2 = 9 WHERE id = 1", "stmt_hash": "hdry", "status": "succeeded"},
			{"mode": "backfill", "kind": "backfill", "statement": "BACKFILL orders SET v2 = 1 WHERE id > 0", "stmt_hash": "hbf", "status": "succeeded"},
			{"mode": "migrate", "kind": "ddl", "statement": "ALTER TABLE orders ADD COLUMN old_mig INT", "stmt_hash": "hmig", "status": "succeeded"},
			{"mode": "apply", "kind": "ddl", "statement": "ALTER TABLE orders ADD COLUMN v2 INT", "stmt_hash": "h1", "status": "succeeded"},
			{"mode": "apply", "kind": "ddl", "statement": "ALTER TABLE orders ADD COLUMN v2 INT", "stmt_hash": "h1", "status": "succeeded"},
			{"mode": "apply", "kind": "dml", "statement": "UPDATE orders SET v2 = 1 WHERE id = 1", "stmt_hash": "h2", "status": "succeeded"}
		]
	}`)

	path, count, err := packCLIHistoryToDir(dir, "add_v2", "", historyJSON)
	if err != nil || count != 2 || filepath.Base(path) != "V001__add_v2.sql" {
		t.Fatalf("pack failed: path=%s count=%d err=%v", path, count, err)
	}
	packedRaw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(packedRaw), "BACKFILL") || strings.Contains(string(packedRaw), "old_mig") || strings.Contains(string(packedRaw), "= 9") {
		t.Fatalf("CLI pack leaked non-apply statements:\n%s", string(packedRaw))
	}
	manifest, err := loadCLIMigrationDirJSON(dir, true)
	if err != nil || !strings.Contains(manifest, "V001__add_v2.sql") {
		t.Fatalf("loadCLIMigrationDirJSON failed: %s err=%v", manifest, err)
	}
	// Tampering fails dosql.sum check.
	if err := os.WriteFile(path, []byte("DROP TABLE orders;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCLIMigrationDirJSON(dir, false); err == nil || !strings.Contains(err.Error(), "dosql_migrate_sum_mismatch") {
		t.Fatalf("expected sum mismatch, got %v", err)
	}
}

func TestInitDoSQLProjectWorkspaceAndAutoDiscovery(t *testing.T) {
	proj := t.TempDir()
	created, skipped, err := initDoSQLProjectWorkspace(proj)
	if err != nil {
		t.Fatalf("initDoSQLProjectWorkspace failed: %v", err)
	}
	if len(created) != 5 || len(skipped) != 0 {
		t.Fatalf("first init expected 5 created / 0 skipped, got %d / %d", len(created), len(skipped))
	}

	policyPath := filepath.Join(proj, ".dosql", "policy.yaml")
	customPolicy := "schema: dosql.policy.v1\ndml:\n  forbid_truncate: error\n"
	if err := os.WriteFile(policyPath, []byte(customPolicy), 0644); err != nil {
		t.Fatal(err)
	}

	// Re-running init must be idempotent and never overwrite customized policy.yaml.
	created2, skipped2, err := initDoSQLProjectWorkspace(proj)
	if err != nil {
		t.Fatalf("second init failed: %v", err)
	}
	if len(created2) != 0 || len(skipped2) != 5 {
		t.Fatalf("second init expected 0 created / 5 skipped, got %d / %d", len(created2), len(skipped2))
	}
	gotPolicy, err := os.ReadFile(policyPath)
	if err != nil || string(gotPolicy) != customPolicy {
		t.Fatalf("second init overwrote policy.yaml: %q err=%v", string(gotPolicy), err)
	}

	// Auto-discovery resolves .dosql/policy.yaml and .dosql/migrations when in project dir.
	t.Chdir(proj)
	if got := resolveDefaultPolicyFile(""); got != filepath.FromSlash(".dosql/policy.yaml") {
		t.Fatalf("resolveDefaultPolicyFile(\"\") = %q", got)
	}
	if got := resolveDefaultPolicyFile("/custom/policy.yaml"); got != "/custom/policy.yaml" {
		t.Fatalf("explicit policy should win, got %q", got)
	}
	if got := resolveDefaultMigrationsDir(""); got != filepath.FromSlash(".dosql/migrations") {
		t.Fatalf("resolveDefaultMigrationsDir(\"\") = %q", got)
	}
	args := map[string]interface{}{}
	if err := attachSQLGovernanceArgs(args, "", "", "", "", nil, ""); err != nil {
		t.Fatalf("attachSQLGovernanceArgs auto-discovery failed: %v", err)
	}
	if args["sql_policy"] != customPolicy {
		t.Fatalf("expected auto-discovered policy in args, got %#v", args["sql_policy"])
	}

	// Offline CLI runSQLCommand --mode init works without --target.
	proj2 := t.TempDir()
	if err := runSQLCommand([]string{"--mode", "init", "--project-dir", proj2}, "", nil, nil, nil, false); err != nil {
		t.Fatalf("runSQLCommand --mode init failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proj2, ".dosql", "policy.yaml")); err != nil {
		t.Fatalf("runSQLCommand --mode init did not create policy.yaml: %v", err)
	}
}

// LOG-01, LOG-02, LOG-03, LOG-04, SK-06 regression tests.
func TestPackCLIHistoryIdempotencyDistinctOpsRollbackFilterAndSumStatus(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrations")
	history := []byte(`{
		"engine": "postgres",
		"records": [
			{"operation_id": "op_rb", "seq": 1, "mode": "apply", "kind": "dml", "statement": "UPDATE accounts SET bal = bal + 100", "stmt_hash": "hrb", "status": "succeeded", "committed": false},
			{"operation_id": "op_1", "seq": 1, "mode": "apply", "kind": "dml", "statement": "UPDATE accounts SET bal = bal + 10", "stmt_hash": "hinc", "status": "succeeded", "committed": true},
			{"operation_id": "op_2", "seq": 1, "mode": "apply", "kind": "dml", "statement": "UPDATE accounts SET bal = bal + 10", "stmt_hash": "hinc", "status": "succeeded", "committed": true}
		]
	}`)

	// LOG-01 + LOG-02: op_rb (committed=false) excluded; op_1 and op_2 (identical SQL, distinct ops) BOTH kept!
	path, count, err := packCLIHistoryToDir(dir, "inc_bal", "", history)
	if err != nil || count != 2 || filepath.Base(path) != "V001__inc_bal.sql" {
		t.Fatalf("LOG-01/02 violated: path=%s count=%d err=%v", path, count, err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "+ 100") || strings.Count(string(raw), "+ 10;") != 2 {
		t.Fatalf("unexpected packed SQL:\n%s", string(raw))
	}

	// LOG-03: Repeating pack on the exact same history range must NOT create V002.
	if _, _, err := packCLIHistoryToDir(dir, "inc_bal_again", "", history); err == nil || !strings.Contains(err.Error(), "dosql_pack_already_packed") {
		t.Fatalf("LOG-03 violated: expected dosql_pack_already_packed, got %v", err)
	}

	// LOG-04: Truncated history refuses to pack.
	truncHist := []byte(`{"engine":"postgres","truncated":true,"total":2500,"records":[{"operation_id":"op_3","seq":1,"mode":"apply","kind":"dml","statement":"DELETE FROM tmp WHERE id=1","status":"succeeded","committed":true}]}`)
	if _, _, err := packCLIHistoryToDir(dir, "trunc", "", truncHist); err == nil || !strings.Contains(err.Error(), "dosql_pack_history_truncated") {
		t.Fatalf("LOG-04 violated: expected dosql_pack_history_truncated, got %v", err)
	}

	// SK-06: Distinguish verified vs missing vs mismatch, and fail closed when requireSum=true.
	_, status, err := loadCLIMigrationDirJSONWithOptions(dir, false, true)
	if err != nil || status != "verified" {
		t.Fatalf("expected verified sum status, got status=%q err=%v", status, err)
	}
	if err := os.Remove(filepath.Join(dir, "dosql.sum")); err != nil {
		t.Fatal(err)
	}
	_, statusMissing, err := loadCLIMigrationDirJSONWithOptions(dir, false, false)
	if err != nil || statusMissing != "missing" {
		t.Fatalf("expected missing sum status without requireSum, got status=%q err=%v", statusMissing, err)
	}
	if _, _, err := loadCLIMigrationDirJSONWithOptions(dir, true, true); err == nil || !strings.Contains(err.Error(), "dosql_migrate_sum_missing") {
		t.Fatalf("SK-06 violated: expected dosql_migrate_sum_missing when requireSum=true, got %v", err)
	}
}
