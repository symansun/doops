package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"slices"
	"sort"
	"strings"
	"testing"
)

type fakeMongoSourceCatalog struct {
	tables map[string]int64
}

func (c *fakeMongoSourceCatalog) openDB() *sql.DB {
	return sql.OpenDB(&fakeMongoSourceConnector{catalog: c})
}

type fakeMongoSourceConnector struct {
	catalog *fakeMongoSourceCatalog
}

func (c *fakeMongoSourceConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeMongoSourceConn{catalog: c.catalog}, nil
}

func (c *fakeMongoSourceConnector) Driver() driver.Driver { return nil }

type fakeMongoSourceConn struct {
	catalog *fakeMongoSourceCatalog
}

func (c *fakeMongoSourceConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *fakeMongoSourceConn) Close() error                        { return nil }
func (c *fakeMongoSourceConn) Begin() (driver.Tx, error)           { return &fakeMongoSourceTx{}, nil }
func (c *fakeMongoSourceConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &fakeMongoSourceTx{}, nil
}

func (c *fakeMongoSourceConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "information_schema.tables"):
		names := make([]string, 0, len(c.catalog.tables))
		for name := range c.catalog.tables {
			names = append(names, name)
		}
		sort.Strings(names)
		rows := make([][]driver.Value, 0, len(names))
		for _, name := range names {
			rows = append(rows, []driver.Value{name})
		}
		return &fakeMongoSourceRows{columns: []string{"table_name"}, rows: rows}, nil
	case strings.HasPrefix(query, "SELECT COUNT(*) FROM "):
		table := strings.TrimSpace(strings.TrimPrefix(query, "SELECT COUNT(*) FROM "))
		table = strings.Trim(table, "`")
		count := c.catalog.tables[table]
		return &fakeMongoSourceRows{
			columns: []string{"cnt"},
			rows:    [][]driver.Value{{count}},
		}, nil
	case strings.Contains(query, "information_schema.columns"):
		return &fakeMongoSourceRows{
			columns: []string{"column_name", "ordinal_position"},
			rows:    [][]driver.Value{{"id", int64(1)}},
		}, nil
	case strings.Contains(query, "information_schema.key_column_usage"):
		return &fakeMongoSourceRows{
			columns: []string{"column_name"},
			rows:    [][]driver.Value{{"id"}},
		}, nil
	default:
		return nil, driver.ErrSkip
	}
}

type fakeMongoSourceTx struct{}

func (t *fakeMongoSourceTx) Commit() error   { return nil }
func (t *fakeMongoSourceTx) Rollback() error { return nil }

type fakeMongoSourceRows struct {
	columns []string
	rows    [][]driver.Value
	index   int
}

func (r *fakeMongoSourceRows) Columns() []string { return r.columns }
func (r *fakeMongoSourceRows) Close() error      { return nil }
func (r *fakeMongoSourceRows) Next(dest []driver.Value) error {
	if r.index >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.index])
	r.index++
	return nil
}

func base74ActiveTablesMap() map[string]int64 {
	out := make(map[string]int64, len(gatewayMongoSourceMapping))
	for table := range gatewayMongoSourceMapping {
		out[table] = 0
	}
	return out
}

func TestGatewayMongoRetiredTableMapsAreDisjointAndValid(t *testing.T) {
	for table := range gatewayMongoRetiredEmptyTables {
		if _, active := gatewayMongoSourceMapping[table]; active {
			t.Errorf("table %s appears in both gatewayMongoSourceMapping and gatewayMongoRetiredEmptyTables", table)
		}
		if _, archived := gatewayMongoRetiredArchivedTables[table]; archived {
			t.Errorf("table %s appears in both gatewayMongoRetiredEmptyTables and gatewayMongoRetiredArchivedTables", table)
		}
	}
	for table, collection := range gatewayMongoRetiredArchivedTables {
		if _, active := gatewayMongoSourceMapping[table]; active {
			t.Errorf("table %s appears in both gatewayMongoSourceMapping and gatewayMongoRetiredArchivedTables", table)
		}
		if _, valid := gatewayMongoAggregateCollections[collection]; !valid {
			t.Errorf("archived retired table %s maps to unknown collection %s", table, collection)
		}
	}
	wantRetiredEmpty := []string{
		"git_repos",
		"inspection_items",
		"inspection_plans",
		"inspection_receipts",
		"inspection_runs",
		"inspection_scope",
		"personal_asset_records",
		"release_events",
		"release_tickets",
		"scheduler_issues",
		"scheduler_job_leases",
		"scheduler_jobs",
	}
	if len(gatewayMongoRetiredEmptyTables) != len(wantRetiredEmpty) {
		t.Fatalf("gatewayMongoRetiredEmptyTables count = %d, want %d", len(gatewayMongoRetiredEmptyTables), len(wantRetiredEmpty))
	}
	for _, table := range wantRetiredEmpty {
		if _, ok := gatewayMongoRetiredEmptyTables[table]; !ok {
			t.Errorf("gatewayMongoRetiredEmptyTables missing %s", table)
		}
	}
	if got := gatewayMongoRetiredArchivedTables["upgrade_operations"]; got != "audit_events" {
		t.Fatalf("upgrade_operations archive collection = %q, want audit_events", got)
	}
}

func TestGatewayMongoSourceTablesAcceptsUpgraded87TableProductionLayout(t *testing.T) {
	tables := base74ActiveTablesMap()
	for retired := range gatewayMongoRetiredEmptyTables {
		tables[retired] = 0
	}
	tables["upgrade_operations"] = 73
	if len(tables) != 87 {
		t.Fatalf("upgraded table inventory = %d, want 87", len(tables))
	}

	db := (&fakeMongoSourceCatalog{tables: tables}).openDB()
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()

	planned, retiredEmpty, err := gatewayMongoSourceTables(context.Background(), tx)
	if err != nil {
		t.Fatalf("gatewayMongoSourceTables failed on 87-table layout: %v", err)
	}
	if len(planned) != len(gatewayMongoSourceMapping)+len(gatewayMongoRetiredArchivedTables) {
		t.Fatalf("planned tables = %d, want %d", len(planned), len(gatewayMongoSourceMapping)+len(gatewayMongoRetiredArchivedTables))
	}
	var upgradePlanned *gatewayMongoSourceTable
	for i := range planned {
		if planned[i].name == "upgrade_operations" {
			upgradePlanned = &planned[i]
			break
		}
	}
	if upgradePlanned == nil || upgradePlanned.collection != "audit_events" {
		t.Fatalf("upgrade_operations planned = %+v, want collection audit_events", upgradePlanned)
	}
	wantSkipped := make([]string, 0, len(gatewayMongoRetiredEmptyTables))
	for retired := range gatewayMongoRetiredEmptyTables {
		wantSkipped = append(wantSkipped, retired)
	}
	sort.Strings(wantSkipped)
	if !slices.Equal(retiredEmpty, wantSkipped) {
		t.Fatalf("retiredEmpty = %v, want %v", retiredEmpty, wantSkipped)
	}
}

func TestGatewayMongoSourceTablesFailsClosedOnNonEmptyRetiredAndUnmappedTables(t *testing.T) {
	for retired := range gatewayMongoRetiredEmptyTables {
		t.Run("non_empty_"+retired, func(t *testing.T) {
			tables := base74ActiveTablesMap()
			tables[retired] = 1
			db := (&fakeMongoSourceCatalog{tables: tables}).openDB()
			defer db.Close()
			tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("begin tx: %v", err)
			}
			defer tx.Rollback()

			_, _, err = gatewayMongoSourceTables(context.Background(), tx)
			if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_retired_table_non_empty: "+retired+" rows=1") {
				t.Fatalf("err = %v, want gateway_mongodb_retired_table_non_empty for %s", err, retired)
			}
		})
	}

	for _, unmapped := range []string{"unknown_legacy_table", "inspection_items_extra", "upgrade_operations_bak"} {
		t.Run("unmapped_"+unmapped, func(t *testing.T) {
			tables := base74ActiveTablesMap()
			tables[unmapped] = 0
			db := (&fakeMongoSourceCatalog{tables: tables}).openDB()
			defer db.Close()
			tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("begin tx: %v", err)
			}
			defer tx.Rollback()

			_, _, err = gatewayMongoSourceTables(context.Background(), tx)
			if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_source_table_unmapped: "+unmapped) {
				t.Fatalf("err = %v, want gateway_mongodb_source_table_unmapped for %s", err, unmapped)
			}
		})
	}

	t.Run("missing_mapped_table", func(t *testing.T) {
		tables := base74ActiveTablesMap()
		delete(tables, "users")
		db := (&fakeMongoSourceCatalog{tables: tables}).openDB()
		defer db.Close()
		tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback()

		_, _, err = gatewayMongoSourceTables(context.Background(), tx)
		if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_source_table_count_mismatch") {
			t.Fatalf("err = %v, want gateway_mongodb_source_table_count_mismatch", err)
		}
	})
}

func TestGatewayMongoVerifyRejectsUnmappedReportTable(t *testing.T) {
	err := VerifyGatewayMongoMigration(context.Background(), &GatewayMongoMigrationReport{
		TableRows: map[string]int64{"unknown_table": 1},
	}, &MongoGatewayStore{})
	if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_verify_unmapped_table: unknown_table") {
		t.Fatalf("err = %v, want gateway_mongodb_verify_unmapped_table", err)
	}
}
