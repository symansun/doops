package server

import (
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestGatewaySchemaExportMatchesLiveStore guards that every table and column
// created by a live SQLite GatewayStore exists in the frozen schema snapshot
// testdata/gateway-sqlite-schema.sql.
func TestGatewaySchemaExportMatchesLiveStore(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open a live store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	live := store.readDB()

	export := openSQLiteSchemaExportDB(t)
	exportTables := make(map[string]bool)
	for _, table := range gatewaySchemaLiveTables(t, export) {
		exportTables[table] = true
	}
	liveTables := gatewaySchemaLiveTables(t, live)
	if len(liveTables) == 0 {
		t.Fatalf("the live store created no tables")
	}
	for _, table := range liveTables {
		if !exportTables[table] {
			t.Errorf("live table %s has no definition in the frozen export; re-capture testdata/gateway-sqlite-schema.sql from a live store", table)
			continue
		}
		want := sqliteColumnNames(t, export, table)
		got := sqliteColumnNames(t, live, table)
		if liveOnly := columnNameDifference(got, want); len(liveOnly) > 0 {
			t.Errorf("%s columns exist in the live store but not in the frozen export: %v; re-capture testdata/gateway-sqlite-schema.sql from a live store",
				table, liveOnly)
		}
	}
}

func openSQLiteSchemaExportDB(t *testing.T) *sql.DB {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "gateway-sqlite-schema.sql"))
	if err != nil {
		t.Fatalf("read testdata/gateway-sqlite-schema.sql: %v", err)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range strings.Split(string(raw), ";") {
		stmt = strings.TrimSpace(stmt)
		if !strings.HasPrefix(strings.ToUpper(stmt), "CREATE TABLE") {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("load frozen sqlite schema table: %v\n%s", err, stmt)
		}
	}
	return db
}

func sqliteColumnNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("pragma table_info(%s): %v", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan pragma table_info(%s): %v", table, err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pragma table_info(%s): %v", table, err)
	}
	sort.Strings(cols)
	return cols
}

func columnNameDifference(left, right []string) []string {
	rightSet := make(map[string]bool, len(right))
	for _, name := range right {
		rightSet[name] = true
	}
	var diff []string
	for _, name := range left {
		if !rightSet[name] {
			diff = append(diff, name)
		}
	}
	return diff
}

// gatewaySchemaLiveTables lists the tables a store built by migrate() holds.
// The sqlite_ internal tables are excluded.
func gatewaySchemaLiveTables(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		t.Fatalf("list the live store tables: %v", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan live table: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the live store tables: %v", err)
	}
	return tables
}
