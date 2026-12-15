package datadiff

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/user/doops/dosqlir"
	_ "modernc.org/sqlite"
)

func openTestSQLite(t *testing.T, stmts ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	return db
}

func TestValidateIdentAndWhereRejectsInjection(t *testing.T) {
	if err := ValidateIdent("sys_menu"); err != nil {
		t.Fatalf("expected valid ident, got %v", err)
	}
	for _, bad := range []string{"", "users; DROP TABLE x", "a.b", "1abc", "col`name"} {
		if err := ValidateIdent(bad); err == nil {
			t.Fatalf("expected invalid ident %q to be rejected", bad)
		}
	}
	if err := ValidateWherePredicate("tenant_id = 1 AND enabled = 1"); err != nil {
		t.Fatalf("expected safe WHERE, got %v", err)
	}
	if err := ValidateWherePredicate("(status = 'active' OR status IN ('ready', 'done')) AND deleted_at IS NULL"); err != nil {
		t.Fatalf("expected structured WHERE to pass, got %v", err)
	}
	if err := ValidateWherePredicate("created_at BETWEEN '2026-01-01' AND '2026-12-31' AND score NOT BETWEEN 10 AND 20"); err != nil {
		t.Fatalf("expected BETWEEN WHERE to pass, got %v", err)
	}
	for _, bad := range []string{
		"1=1; DELETE FROM sys_menu",
		"status = 'a' UNION SELECT password FROM users",
		"1=1 -- comment",
		"1=1 /* block */",
		"status = 'a' OR EXISTS (SELECT 1 FROM sys_menu)",
		"tenant_id = SLEEP(5)",
		"1 = 1",
	} {
		if err := ValidateWherePredicate(bad); err == nil {
			t.Fatalf("expected unsafe WHERE %q to be rejected", bad)
		}
	}
}

func TestSQLChunkReaderCompositeKeyRedactionAndIgnoreColumns(t *testing.T) {
	ddl := `CREATE TABLE sys_menu (
		tenant_id TEXT NOT NULL,
		menu_code TEXT NOT NULL,
		title TEXT NOT NULL,
		api_secret TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (tenant_id, menu_code)
	)`
	srcDB := openTestSQLite(t, ddl,
		`INSERT INTO sys_menu VALUES ('t1','home','Home','CANARY_SECRET_ALPHA','2026-11-30')`,
		`INSERT INTO sys_menu VALUES ('t1','courses','Courses v2','CANARY_SECRET_BETA','2026-11-30')`,
		`INSERT INTO sys_menu VALUES ('t2','reports','Reports','CANARY_SECRET_GAMMA','2026-11-30')`,
	)
	dstDB := openTestSQLite(t, ddl,
		`INSERT INTO sys_menu VALUES ('t1','home','Home','CANARY_SECRET_ALPHA','2026-10-01')`,
		`INSERT INTO sys_menu VALUES ('t1','courses','Courses v1','CANARY_SECRET_BETA','2026-10-01')`,
		`INSERT INTO sys_menu VALUES ('t1','legacy','Legacy','CANARY_SECRET_OLD','2026-10-01')`,
	)

	src := &SQLChunkReader{DB: srcDB, Engine: "sqlite", Database: "src"}
	dst := &SQLChunkReader{DB: dstDB, Engine: "sqlite", Database: "dst"}

	res, err := dosqlir.CompareTableData(context.Background(), src, dst, dosqlir.DataDiffOptions{
		Engine:        "sqlite",
		Table:         "sys_menu",
		KeyColumns:    []string{"tenant_id", "menu_code"},
		IgnoreColumns: []string{"updated_at"},
		GenerateFix:   true,
	})
	if err != nil {
		t.Fatalf("CompareTableData failed: %v", err)
	}
	if res.Strategy != "key_digest" {
		t.Fatalf("expected key_digest strategy, got %q", res.Strategy)
	}
	if res.SourceRows != 3 || res.TargetRows != 3 {
		t.Fatalf("unexpected counts: src=%d dst=%d", res.SourceRows, res.TargetRows)
	}
	if res.MissingCount != 1 || res.MismatchCount != 1 || res.ExtraCount != 1 || res.DiffCount != 3 {
		t.Fatalf("unexpected diff counts: missing=%d mismatch=%d extra=%d total=%d",
			res.MissingCount, res.MismatchCount, res.ExtraCount, res.DiffCount)
	}
	if len(res.RedactedColumns) != 1 || res.RedactedColumns[0] != "api_secret" {
		t.Fatalf("expected api_secret redacted, got %+v", res.RedactedColumns)
	}
	var sqlParts []string
	for _, r := range res.Diffs {
		sqlParts = append(sqlParts, r.FixSQL)
		for k, v := range r.Source {
			if strings.Contains(v, "CANARY_SECRET_") {
				t.Fatalf("canary leaked in Source[%s]=%q", k, v)
			}
		}
		for k, v := range r.Target {
			if strings.Contains(v, "CANARY_SECRET_") {
				t.Fatalf("canary leaked in Target[%s]=%q", k, v)
			}
		}
	}
	joined := strings.Join(sqlParts, "\n")
	for _, canary := range []string{"CANARY_SECRET_ALPHA", "CANARY_SECRET_BETA", "CANARY_SECRET_GAMMA", "CANARY_SECRET_OLD"} {
		if strings.Contains(joined, canary) {
			t.Fatalf("sensitive canary %q leaked into FixSQL:\n%s", canary, joined)
		}
	}
	if strings.Contains(joined, "DELETE FROM") {
		t.Fatalf("DELETE must be omitted unless IncludeDeletes=true:\n%s", joined)
	}
}

func TestSQLChunkReaderMerkleBisectionIntAndStringKeys(t *testing.T) {
	ddl := `CREATE TABLE dict_items (id INTEGER PRIMARY KEY, code TEXT NOT NULL, label TEXT NOT NULL)`
	srcDB := openTestSQLite(t, ddl)
	dstDB := openTestSQLite(t, ddl)
	for i := 1; i <= 40; i++ {
		if _, err := srcDB.Exec(`INSERT INTO dict_items VALUES (?, ?, ?)`, i, fmt.Sprintf("k%02d", i), fmt.Sprintf("label-%d", i)); err != nil {
			t.Fatal(err)
		}
		if i == 17 {
			// missing in target
			continue
		}
		lbl := fmt.Sprintf("label-%d", i)
		if i == 29 {
			lbl = "stale-29"
		}
		if _, err := dstDB.Exec(`INSERT INTO dict_items VALUES (?, ?, ?)`, i, fmt.Sprintf("k%02d", i), lbl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dstDB.Exec(`INSERT INTO dict_items VALUES (41, 'k41', 'extra-row')`); err != nil {
		t.Fatal(err)
	}

	src := &SQLChunkReader{DB: srcDB, Engine: "sqlite", Database: "src"}
	dst := &SQLChunkReader{DB: dstDB, Engine: "sqlite", Database: "dst"}

	// Force Merkle bisection with KeyDigestThreshold = 8.
	res, err := dosqlir.CompareTableData(context.Background(), src, dst, dosqlir.DataDiffOptions{
		Engine:             "sqlite",
		Table:              "dict_items",
		KeyColumns:         []string{"id"},
		KeyDigestThreshold: 8,
		LeafSize:           6,
		BranchFactor:       4,
		GenerateFix:        true,
		IncludeDeletes:     true,
	})
	if err != nil {
		t.Fatalf("Merkle int CompareTableData failed: %v", err)
	}
	if res.Strategy != "merkle_int" {
		t.Fatalf("expected merkle_int strategy, got %q", res.Strategy)
	}
	if res.MissingCount != 1 || res.MismatchCount != 1 || res.ExtraCount != 1 || res.DiffCount != 3 {
		t.Fatalf("unexpected Merkle int diff counts: missing=%d mismatch=%d extra=%d total=%d",
			res.MissingCount, res.MismatchCount, res.ExtraCount, res.DiffCount)
	}
	foundDelete := false
	for _, d := range res.Diffs {
		if strings.Contains(d.FixSQL, "DELETE FROM") {
			foundDelete = true
		}
	}
	if !foundDelete {
		t.Fatalf("expected DELETE when IncludeDeletes=true, got %+v", res.Diffs)
	}

	// Also verify string-key hash-prefix Merkle bisection on the same tables!
	resStr, err := dosqlir.CompareTableData(context.Background(), src, dst, dosqlir.DataDiffOptions{
		Engine:             "sqlite",
		Table:              "dict_items",
		KeyColumns:         []string{"code"},
		KeyDigestThreshold: 8,
		LeafSize:           6,
		BranchFactor:       4,
	})
	if err != nil {
		t.Fatalf("Merkle string CompareTableData failed: %v", err)
	}
	if resStr.Strategy != "merkle_prefix" {
		t.Fatalf("expected merkle_prefix strategy for string key, got %q", resStr.Strategy)
	}
	if resStr.MissingCount != 1 || resStr.MismatchCount != 1 || resStr.ExtraCount != 1 {
		t.Fatalf("unexpected Merkle string diff counts: missing=%d mismatch=%d extra=%d",
			resStr.MissingCount, resStr.MismatchCount, resStr.ExtraCount)
	}
}
