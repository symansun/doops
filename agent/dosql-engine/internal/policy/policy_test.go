package policy

import "testing"

func TestValidateSQLReadOnlyBlocksBypassAttempts(t *testing.T) {
	allowed := []struct {
		name   string
		engine string
		sql    string
	}{
		{"simple select", "mysql", "SELECT id, name FROM users WHERE status = 'active' LIMIT 10;"},
		{"select with comment", "mysql", "-- header comment\n/* block */ SELECT COUNT(*) FROM orders"},
		{"cte select", "postgres", "WITH active AS (SELECT id FROM users WHERE active = true) SELECT * FROM active"},
		{"show tables", "mysql", "SHOW TABLES"},
		{"describe", "mysql", "DESC users"},
		{"explain select", "postgres", "EXPLAIN SELECT 1"},
		{"string containing delete keyword", "mysql", "SELECT 'DELETE FROM users' AS sample, 'DROP TABLE x' AS txt"},
		{"dollar quoted string in pg", "postgres", "SELECT $$DROP TABLE users; DELETE FROM orders$$ AS note"},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			stmts, err := ValidateSQL(tc.sql, Options{Engine: tc.engine, ReadOnly: true})
			if err != nil || len(stmts) != 1 {
				t.Fatalf("expected allowed, got stmts=%d err=%v", len(stmts), err)
			}
		})
	}

	denied := []struct {
		name   string
		engine string
		sql    string
	}{
		{"direct delete", "mysql", "DELETE FROM users WHERE id = 1"},
		{"stacked multi statement", "mysql", "SELECT 1; DROP TABLE users"},
		{"pg writable cte delete", "postgres", "WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d"},
		{"pg writable cte update", "postgres", "WITH u AS (UPDATE users SET role='admin' RETURNING *) SELECT * FROM u"},
		{"mysql executable comment drop", "mysql", "SELECT 1 /*!50000 ; DROP TABLE users */"},
		{"mysql executable comment insert", "mysql", "/*!50000 INSERT INTO audit VALUES (1) */"},
		{"into outfile", "mysql", "SELECT * FROM users INTO OUTFILE '/tmp/leak.txt'"},
		{"load_file", "mysql", "SELECT LOAD_FILE('/etc/passwd')"},
		{"select for update", "postgres", "SELECT * FROM accounts WHERE id = 1 FOR UPDATE"},
		{"select into table", "postgres", "SELECT * INTO backup_users FROM users"},
		{"explain analyze delete", "postgres", "EXPLAIN ANALYZE DELETE FROM users WHERE id = 1"},
		{"call procedure", "mysql", "CALL dangerous_proc()"},
		{"copy program", "postgres", "COPY users TO PROGRAM 'id'"},
	}
	for _, tc := range denied {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			if _, err := ValidateSQL(tc.sql, Options{Engine: tc.engine, ReadOnly: true}); err == nil {
				t.Fatalf("expected read-only policy to reject: %s", tc.sql)
			}
		})
	}
}

func TestValidateSQLWriteGuardrails(t *testing.T) {
	if _, err := ValidateSQL("UPDATE users SET active = 0", Options{Engine: "mysql", ReadOnly: false}); err == nil {
		t.Fatal("expected UPDATE without WHERE to be rejected by default")
	}
	if _, err := ValidateSQL("DELETE FROM users", Options{Engine: "postgres", ReadOnly: false}); err == nil {
		t.Fatal("expected DELETE without WHERE to be rejected by default")
	}
	if _, err := ValidateSQL("UPDATE users SET note = 'WHERE'", Options{Engine: "mysql", ReadOnly: false}); err == nil {
		t.Fatal("expected literal 'WHERE' not to satisfy WHERE guard")
	}
	if _, err := ValidateSQL("WITH d AS (DELETE FROM users) SELECT * FROM audit WHERE id = 1", Options{Engine: "postgres", ReadOnly: false}); err == nil {
		t.Fatal("expected unscoped CTE DELETE masked by outer WHERE to be rejected")
	}
	if _, err := ValidateSQL("WITH src AS (SELECT id FROM tmp) DELETE FROM users", Options{Engine: "postgres", ReadOnly: false}); err == nil {
		t.Fatal("expected CTE + unscoped DELETE to be rejected")
	}
	if _, err := ValidateSQL("WITH d AS (DELETE FROM users WHERE id = 5 RETURNING *) SELECT * FROM d", Options{Engine: "postgres", ReadOnly: false}); err != nil {
		t.Fatalf("expected scoped CTE DELETE to pass: %v", err)
	}
	if _, err := ValidateSQL("CREATE TABLE child (id INT, pid INT REFERENCES parent(id) ON DELETE CASCADE)", Options{Engine: "postgres", ReadOnly: false}); err != nil {
		t.Fatalf("expected ON DELETE CASCADE in DDL to pass: %v", err)
	}
	if _, err := ValidateSQL("DELETE FROM users WHERE id = 99", Options{Engine: "mysql", ReadOnly: false}); err != nil {
		t.Fatalf("expected scoped DELETE to pass: %v", err)
	}
	if _, err := ValidateSQL("DROP TABLE tmp_x", Options{Engine: "mysql", ReadOnly: false}); err == nil {
		t.Fatal("expected DROP TABLE to require --allow-destructive")
	}
	if _, err := ValidateSQL("DROP TABLE tmp_x", Options{Engine: "mysql", ReadOnly: false, AllowDestructive: true}); err != nil {
		t.Fatalf("expected DROP TABLE with --allow-destructive to pass: %v", err)
	}
	if _, err := ValidateSQL("COPY users TO PROGRAM 'sh'", Options{Engine: "postgres", ReadOnly: false, AllowDestructive: true, AllowUnsafeDML: true}); err == nil {
		t.Fatal("expected COPY TO PROGRAM to remain unconditionally forbidden")
	}
}

func TestParseAndValidateMongoPolicy(t *testing.T) {
	if _, err := ParseAndValidateMongo(`{"op":"find","collection":"users","filter":{"active":true}}`, Options{Engine: "mongodb", ReadOnly: true}); err != nil {
		t.Fatalf("expected readonly find to pass: %v", err)
	}
	if _, err := ParseAndValidateMongo(`{"op":"deleteOne","collection":"users","filter":{"_id":"1"}}`, Options{Engine: "mongodb", ReadOnly: true}); err == nil {
		t.Fatal("expected deleteOne to be blocked in readonly mode")
	}
	if _, err := ParseAndValidateMongo(`{"op":"aggregate","collection":"users","pipeline":[{"$match":{}},{"$out":"pwned"}]}`, Options{Engine: "mongodb", ReadOnly: true}); err == nil {
		t.Fatal("expected aggregate $out to be blocked in readonly mode")
	}
	if _, err := ParseAndValidateMongo(`{"op":"deleteMany","collection":"users","filter":{}}`, Options{Engine: "mongodb", ReadOnly: false}); err == nil {
		t.Fatal("expected deleteMany with empty filter to require --allow-unsafe-dml")
	}
}
