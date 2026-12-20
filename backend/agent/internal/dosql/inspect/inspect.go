package inspect

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/user/doops/dosqlir"
)

// Type aliases preserve 100% compatibility with existing callers while sharing
// the canonical zero-dependency IR with Gateway, Agent, and CLI.
type (
	SchemaIR          = dosqlir.SchemaIR
	TableIR           = dosqlir.TableIR
	ColumnIR          = dosqlir.ColumnIR
	IndexIR           = dosqlir.IndexIR
	ForeignKeyIR      = dosqlir.ForeignKeyIR
	CheckConstraintIR = dosqlir.CheckConstraintIR
	ViewIR            = dosqlir.ViewIR
	TriggerIR         = dosqlir.TriggerIR
	MigrationLedgerIR = dosqlir.MigrationLedgerIR
	MigrationEntryIR  = dosqlir.MigrationEntryIR
)

type Options struct {
	Tables      []string
	SummaryOnly bool
}

// InspectSQL inspects MySQL or PostgreSQL schemas via batched catalog queries,
// including views, triggers, table/column collations, prefix indexes, and structural hashes.
func InspectSQL(ctx context.Context, db *sql.DB, engine, database string, opts Options) (*SchemaIR, error) {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql":
		return inspectMySQL(ctx, db, database, opts)
	case "postgres":
		return inspectPostgres(ctx, db, database, opts)
	default:
		return nil, fmt.Errorf("dosql_inspect_unsupported: engine %q is not yet supported for schema inspect", engine)
	}
}

func inspectMySQL(ctx context.Context, db *sql.DB, database string, opts Options) (*SchemaIR, error) {
	filter := toFilterSet(opts.Tables)
	var serverVersion string
	_ = db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&serverVersion)

	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_NAME, TABLE_TYPE, COALESCE(ENGINE,''), COALESCE(TABLE_COLLATION,''),
		       COALESCE(TABLE_ROWS, 0), COALESCE(TABLE_COMMENT,'')
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME`, database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tableMap := map[string]*TableIR{}
	var order []string
	for rows.Next() {
		var name, kind, eng, coll, comment string
		var est int64
		if err := rows.Scan(&name, &kind, &eng, &coll, &est, &comment); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[name] {
			continue
		}
		tKind := "TABLE"
		if strings.Contains(strings.ToUpper(kind), "VIEW") {
			tKind = "VIEW"
		}
		charset := ""
		if idx := strings.IndexByte(coll, '_'); idx > 0 {
			charset = coll[:idx]
		}
		tableMap[name] = &TableIR{
			Name: name, Kind: tKind, Engine: eng, Charset: charset, Collation: coll,
			EstimatedRows: est, Comment: comment,
		}
		order = append(order, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if !opts.SummaryOnly && len(order) > 0 {
		if err := loadMySQLColumns(ctx, db, database, tableMap); err != nil {
			return nil, err
		}
		if err := loadMySQLIndexes(ctx, db, database, tableMap); err != nil {
			return nil, err
		}
		if err := loadMySQLForeignKeys(ctx, db, database, tableMap); err != nil {
			return nil, err
		}
	}

	var views []ViewIR
	var triggers []TriggerIR
	if !opts.SummaryOnly {
		views, _ = loadMySQLViews(ctx, db, database, filter)
		triggers, _ = loadMySQLTriggers(ctx, db, database, filter)
	}

	ir := &SchemaIR{
		Engine:        "mysql",
		Database:      database,
		ServerVersion: strings.TrimSpace(serverVersion),
		TableCount:    len(order),
		Tables:        make([]TableIR, 0, len(order)),
		Views:         views,
		Triggers:      triggers,
	}
	for _, name := range order {
		ir.Tables = append(ir.Tables, *tableMap[name])
	}
	ir.SchemaHash = ir.ComputeHash()
	ir.StructuralHash = ir.ComputeStructuralHash()
	return ir, nil
}

func loadMySQLColumns(ctx context.Context, db *sql.DB, database string, tables map[string]*TableIR) error {
	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE,
		       COALESCE(COLUMN_DEFAULT,''), COALESCE(EXTRA,''), COALESCE(COLUMN_COMMENT,''),
		       COALESCE(CHARACTER_SET_NAME,''), COALESCE(COLLATION_NAME,''), COALESCE(GENERATION_EXPRESSION,'')
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, ORDINAL_POSITION`, database)
	if err != nil {
		// Graceful fallback for older MySQL/MariaDB lacking GENERATION_EXPRESSION.
		rows, err = db.QueryContext(ctx, `
			SELECT TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE,
			       COALESCE(COLUMN_DEFAULT,''), COALESCE(EXTRA,''), COALESCE(COLUMN_COMMENT,''),
			       COALESCE(CHARACTER_SET_NAME,''), COALESCE(COLLATION_NAME,''), ''
			FROM information_schema.COLUMNS
			WHERE TABLE_SCHEMA = ?
			ORDER BY TABLE_NAME, ORDINAL_POSITION`, database)
		if err != nil {
			return err
		}
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	for rows.Next() {
		var tbl, name, colType, nullable, def, extra, comment, charset, collation, genExpr string
		var err error
		if len(cols) >= 10 {
			err = rows.Scan(&tbl, &name, &colType, &nullable, &def, &extra, &comment, &charset, &collation, &genExpr)
		} else {
			err = rows.Scan(&tbl, &name, &colType, &nullable, &def, &extra, &comment)
		}
		if err != nil {
			return err
		}
		if t, ok := tables[tbl]; ok {
			t.Columns = append(t.Columns, ColumnIR{
				Name:           name,
				Type:           dosqlir.LowercaseOutsideSingleQuotes(colType),
				Nullable:       strings.EqualFold(nullable, "YES"),
				Default:        def,
				Extra:          extra,
				Charset:        charset,
				Collation:      collation,
				GenerationExpr: genExpr,
				Comment:        comment,
			})
		}
	}
	return rows.Err()
}

func loadMySQLIndexes(ctx context.Context, db *sql.DB, database string, tables map[string]*TableIR) error {
	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_NAME, INDEX_NAME, NON_UNIQUE, COALESCE(COLUMN_NAME,''),
		       COALESCE(INDEX_TYPE,''), COALESCE(SUB_PART, 0)
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`, database)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	type idxKey struct{ tbl, name string }
	idxMap := map[idxKey]*IndexIR{}
	var keys []idxKey
	for rows.Next() {
		var tbl, name, col, idxType string
		var nonUnique, subPart int
		var err error
		if len(cols) >= 6 {
			err = rows.Scan(&tbl, &name, &nonUnique, &col, &idxType, &subPart)
		} else {
			err = rows.Scan(&tbl, &name, &nonUnique, &col, &idxType)
		}
		if err != nil {
			return err
		}
		if _, ok := tables[tbl]; !ok {
			continue
		}
		k := idxKey{tbl, name}
		entry, seen := idxMap[k]
		if !seen {
			entry = &IndexIR{
				Name: name, Unique: nonUnique == 0, Primary: name == "PRIMARY", Type: idxType,
			}
			idxMap[k] = entry
			keys = append(keys, k)
		}
		if col != "" {
			entry.Columns = append(entry.Columns, col)
			if subPart > 0 {
				for len(entry.SubParts) < len(entry.Columns)-1 {
					entry.SubParts = append(entry.SubParts, 0)
				}
				entry.SubParts = append(entry.SubParts, subPart)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		tables[k.tbl].Indexes = append(tables[k.tbl].Indexes, *idxMap[k])
	}
	return nil
}

func loadMySQLForeignKeys(ctx context.Context, db *sql.DB, database string, tables map[string]*TableIR) error {
	rows, err := db.QueryContext(ctx, `
		SELECT kcu.TABLE_NAME, kcu.CONSTRAINT_NAME, kcu.COLUMN_NAME,
		       kcu.REFERENCED_TABLE_NAME, kcu.REFERENCED_COLUMN_NAME,
		       COALESCE(rc.UPDATE_RULE,''), COALESCE(rc.DELETE_RULE,'')
		FROM information_schema.KEY_COLUMN_USAGE kcu
		JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
		  ON rc.CONSTRAINT_SCHEMA = kcu.TABLE_SCHEMA AND rc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
		WHERE kcu.TABLE_SCHEMA = ? AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY kcu.TABLE_NAME, kcu.CONSTRAINT_NAME, kcu.ORDINAL_POSITION`, database)
	if err != nil {
		return err
	}
	defer rows.Close()
	type fkKey struct{ tbl, name string }
	fkMap := map[fkKey]*ForeignKeyIR{}
	var keys []fkKey
	for rows.Next() {
		var tbl, name, col, refTbl, refCol, onUpd, onDel string
		if err := rows.Scan(&tbl, &name, &col, &refTbl, &refCol, &onUpd, &onDel); err != nil {
			return err
		}
		if _, ok := tables[tbl]; !ok {
			continue
		}
		k := fkKey{tbl, name}
		entry, seen := fkMap[k]
		if !seen {
			entry = &ForeignKeyIR{Name: name, ReferencedTable: refTbl, OnUpdate: onUpd, OnDelete: onDel}
			fkMap[k] = entry
			keys = append(keys, k)
		}
		entry.Columns = append(entry.Columns, col)
		entry.ReferencedColumns = append(entry.ReferencedColumns, refCol)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		tables[k.tbl].ForeignKeys = append(tables[k.tbl].ForeignKeys, *fkMap[k])
	}
	return nil
}

func loadMySQLViews(ctx context.Context, db *sql.DB, database string, filter map[string]bool) ([]ViewIR, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_NAME, COALESCE(VIEW_DEFINITION,'')
		FROM information_schema.VIEWS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME`, database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ViewIR
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[name] {
			continue
		}
		// Strip schema-name qualifier in MySQL's rewritten VIEW_DEFINITION so identical
		// views across different DB names (e.g. `zhiyong_prod`.`users` vs `zhiyong_oilan`.`users`) match.
		cleanDef := strings.ReplaceAll(def, "`"+database+"`.", "")
		out = append(out, ViewIR{Name: name, Definition: cleanDef})
	}
	return out, rows.Err()
}

func loadMySQLTriggers(ctx context.Context, db *sql.DB, database string, filter map[string]bool) ([]TriggerIR, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT TRIGGER_NAME, EVENT_OBJECT_TABLE, ACTION_TIMING, EVENT_MANIPULATION, COALESCE(ACTION_STATEMENT,'')
		FROM information_schema.TRIGGERS
		WHERE TRIGGER_SCHEMA = ?
		ORDER BY TRIGGER_NAME`, database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriggerIR
	for rows.Next() {
		var name, tbl, timing, event, stmt string
		if err := rows.Scan(&name, &tbl, &timing, &event, &stmt); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[tbl] {
			continue
		}
		out = append(out, TriggerIR{Name: name, Table: tbl, Timing: timing, Event: event, Statement: stmt})
	}
	return out, rows.Err()
}

func inspectPostgres(ctx context.Context, db *sql.DB, database string, opts Options) (*SchemaIR, error) {
	filter := toFilterSet(opts.Tables)
	var serverVersion string
	_ = db.QueryRowContext(ctx, "SHOW server_version").Scan(&serverVersion)

	rows, err := db.QueryContext(ctx, `
		SELECT c.relname, c.relkind, COALESCE(c.reltuples::bigint, 0), COALESCE(obj_description(c.oid, 'pg_class'), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind IN ('r','p','v','m')
		ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tableMap := map[string]*TableIR{}
	var order []string
	for rows.Next() {
		var name, relkind, comment string
		var est int64
		if err := rows.Scan(&name, &relkind, &est, &comment); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[name] {
			continue
		}
		kind := "TABLE"
		if relkind == "v" || relkind == "m" {
			kind = "VIEW"
		}
		if est < 0 {
			est = 0
		}
		tableMap[name] = &TableIR{Name: name, Kind: kind, EstimatedRows: est, Comment: comment}
		order = append(order, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if !opts.SummaryOnly && len(order) > 0 {
		colRows, err := db.QueryContext(ctx, `
			SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
			       NOT a.attnotnull, COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
			       COALESCE(col_description(c.oid, a.attnum), '')
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
			LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
			WHERE n.nspname = current_schema() AND c.relkind IN ('r','p','v','m')
			ORDER BY c.relname, a.attnum`)
		if err != nil {
			return nil, err
		}
		defer colRows.Close()
		for colRows.Next() {
			var tbl, name, colType, def, comment string
			var nullable bool
			if err := colRows.Scan(&tbl, &name, &colType, &nullable, &def, &comment); err != nil {
				return nil, err
			}
			if t, ok := tableMap[tbl]; ok {
				t.Columns = append(t.Columns, ColumnIR{
					Name: name, Type: colType, Nullable: nullable, Default: def, Comment: comment,
				})
			}
		}
		if err := colRows.Err(); err != nil {
			return nil, err
		}
		if err := loadPostgresIndexes(ctx, db, tableMap); err != nil {
			return nil, err
		}
		if err := loadPostgresForeignKeys(ctx, db, tableMap); err != nil {
			return nil, err
		}
	}

	var views []ViewIR
	var triggers []TriggerIR
	if !opts.SummaryOnly {
		views, _ = loadPostgresViews(ctx, db, filter)
		triggers, _ = loadPostgresTriggers(ctx, db, filter)
	}

	ir := &SchemaIR{
		Engine:        "postgres",
		Database:      database,
		ServerVersion: strings.TrimSpace(serverVersion),
		TableCount:    len(order),
		Tables:        make([]TableIR, 0, len(order)),
		Views:         views,
		Triggers:      triggers,
	}
	for _, name := range order {
		ir.Tables = append(ir.Tables, *tableMap[name])
	}
	ir.SchemaHash = ir.ComputeHash()
	ir.StructuralHash = ir.ComputeStructuralHash()
	return ir, nil
}

func loadPostgresIndexes(ctx context.Context, db *sql.DB, tables map[string]*TableIR) error {
	rows, err := db.QueryContext(ctx, `
		SELECT t.relname, i.relname, ix.indisunique, ix.indisprimary,
		       COALESCE(a.attname, ''), COALESCE(am.amname, ''),
		       COALESCE(pg_get_expr(ix.indpred, ix.indrelid), ''),
		       COALESCE(pg_get_expr(ix.indexprs, ix.indrelid), '')
		FROM pg_index ix
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_am am ON am.oid = i.relam
		JOIN LATERAL unnest(ix.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
		LEFT JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum AND k.attnum > 0
		WHERE n.nspname = current_schema() AND t.relkind IN ('r','p')
		ORDER BY t.relname, i.relname, k.ord`)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	type idxKey struct{ tbl, name string }
	idxMap := map[idxKey]*IndexIR{}
	var keys []idxKey
	for rows.Next() {
		var tbl, name, col, amName, whereExpr, expr string
		var unique, primary bool
		var err error
		if len(cols) >= 8 {
			err = rows.Scan(&tbl, &name, &unique, &primary, &col, &amName, &whereExpr, &expr)
		} else {
			err = rows.Scan(&tbl, &name, &unique, &primary, &col, &amName)
		}
		if err != nil {
			return err
		}
		if _, ok := tables[tbl]; !ok {
			continue
		}
		k := idxKey{tbl, name}
		entry, seen := idxMap[k]
		if !seen {
			entry = &IndexIR{
				Name: name, Unique: unique, Primary: primary,
				Type: strings.ToUpper(amName), Where: whereExpr, Expression: expr,
			}
			idxMap[k] = entry
			keys = append(keys, k)
		}
		if col != "" {
			entry.Columns = append(entry.Columns, col)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		tables[k.tbl].Indexes = append(tables[k.tbl].Indexes, *idxMap[k])
	}
	return nil
}

func loadPostgresForeignKeys(ctx context.Context, db *sql.DB, tables map[string]*TableIR) error {
	rows, err := db.QueryContext(ctx, `
		SELECT src.relname, c.conname, la.attname, ref.relname, ra.attname,
		       c.confupdtype::text, c.confdeltype::text
		FROM pg_constraint c
		JOIN pg_class src ON src.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = src.relnamespace
		JOIN pg_class ref ON ref.oid = c.confrelid
		JOIN LATERAL unnest(c.conkey, c.confkey) WITH ORDINALITY AS cols(lattnum, rattnum, ord) ON true
		JOIN pg_attribute la ON la.attrelid = c.conrelid AND la.attnum = cols.lattnum
		JOIN pg_attribute ra ON ra.attrelid = c.confrelid AND ra.attnum = cols.rattnum
		WHERE n.nspname = current_schema() AND c.contype = 'f'
		ORDER BY src.relname, c.conname, cols.ord`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type fkKey struct{ tbl, name string }
	fkMap := map[fkKey]*ForeignKeyIR{}
	var keys []fkKey
	for rows.Next() {
		var tbl, name, col, refTbl, refCol, updCode, delCode string
		if err := rows.Scan(&tbl, &name, &col, &refTbl, &refCol, &updCode, &delCode); err != nil {
			return err
		}
		if _, ok := tables[tbl]; !ok {
			continue
		}
		k := fkKey{tbl, name}
		entry, seen := fkMap[k]
		if !seen {
			entry = &ForeignKeyIR{
				Name:            name,
				ReferencedTable: refTbl,
				OnUpdate:        pgFKActionName(updCode),
				OnDelete:        pgFKActionName(delCode),
			}
			fkMap[k] = entry
			keys = append(keys, k)
		}
		entry.Columns = append(entry.Columns, col)
		entry.ReferencedColumns = append(entry.ReferencedColumns, refCol)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		tables[k.tbl].ForeignKeys = append(tables[k.tbl].ForeignKeys, *fkMap[k])
	}
	return nil
}

func loadPostgresViews(ctx context.Context, db *sql.DB, filter map[string]bool) ([]ViewIR, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT viewname, COALESCE(definition, '')
		FROM pg_views
		WHERE schemaname = current_schema()
		ORDER BY viewname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ViewIR
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[name] {
			continue
		}
		out = append(out, ViewIR{Name: name, Definition: def})
	}
	return out, rows.Err()
}

func loadPostgresTriggers(ctx context.Context, db *sql.DB, filter map[string]bool) ([]TriggerIR, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT t.tgname, c.relname, pg_get_triggerdef(t.oid)
		FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND NOT t.tgisinternal
		ORDER BY t.tgname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriggerIR
	for rows.Next() {
		var name, tbl, def string
		if err := rows.Scan(&name, &tbl, &def); err != nil {
			return nil, err
		}
		if len(filter) > 0 && !filter[tbl] {
			continue
		}
		out = append(out, TriggerIR{Name: name, Table: tbl, Statement: def})
	}
	return out, rows.Err()
}

// InspectMigrationLedger probes standard schema migration history tables in read-only
// mode (DoSql, Flyway, Liquibase, golang-migrate, Alembic) so cross-environment diffs
// can immediately report behind/ahead/tampered migration versions.
func InspectMigrationLedger(ctx context.Context, db *sql.DB, engine, database string) *MigrationLedgerIR {
	eng := strings.ToLower(strings.TrimSpace(engine))
	if eng != "mysql" && eng != "postgres" && eng != "sqlite" {
		return &MigrationLedgerIR{LedgerKind: "none"}
	}
	existing := listTableNamesLower(ctx, db, eng, database)
	if len(existing) == 0 {
		return &MigrationLedgerIR{LedgerKind: "none"}
	}

	// 1. DoSql native ledger (_dosql_schema_history canonical, fallback to legacy dosql_schema_migrations)
	for _, cand := range []string{"_dosql_schema_history", "dosql_schema_migrations"} {
		if tbl, ok := existing[cand]; ok {
			if entries, err := queryDoSQLLedger(ctx, db, eng, tbl); err == nil {
				return &MigrationLedgerIR{LedgerKind: "dosql", Table: tbl, Applied: entries}
			}
		}
	}
	// 2. Flyway
	for _, cand := range []string{"flyway_schema_history", "schema_version"} {
		if tbl, ok := existing[cand]; ok {
			if entries, err := queryFlywayLedger(ctx, db, eng, tbl); err == nil {
				return &MigrationLedgerIR{LedgerKind: "flyway", Table: tbl, Applied: entries}
			}
		}
	}
	// 3. Liquibase
	if tbl, ok := existing["databasechangelog"]; ok {
		if entries, err := queryLiquibaseLedger(ctx, db, eng, tbl); err == nil {
			return &MigrationLedgerIR{LedgerKind: "liquibase", Table: tbl, Applied: entries}
		}
	}
	// 4. golang-migrate
	if tbl, ok := existing["schema_migrations"]; ok {
		if entries, err := queryGolangMigrateLedger(ctx, db, eng, tbl); err == nil {
			return &MigrationLedgerIR{LedgerKind: "golang_migrate", Table: tbl, Applied: entries}
		}
	}
	// 5. Alembic
	if tbl, ok := existing["alembic_version"]; ok {
		if entries, err := queryAlembicLedger(ctx, db, eng, tbl); err == nil {
			return &MigrationLedgerIR{LedgerKind: "alembic", Table: tbl, Applied: entries}
		}
	}
	return &MigrationLedgerIR{LedgerKind: "none"}
}

func listTableNamesLower(ctx context.Context, db *sql.DB, engine, database string) map[string]string {
	out := map[string]string{}
	var rows *sql.Rows
	var err error
	if engine == "mysql" {
		rows, err = db.QueryContext(ctx, `SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'`, database)
	} else if engine == "sqlite" {
		rows, err = db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	} else {
		rows, err = db.QueryContext(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = current_schema() AND c.relkind IN ('r','p')`)
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			out[strings.ToLower(name)] = name
		}
	}
	return out
}

func quoteLedgerTable(engine, name string) string {
	if engine == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func queryDoSQLLedger(ctx context.Context, db *sql.DB, engine, table string) ([]MigrationEntryIR, error) {
	q := fmt.Sprintf(`SELECT CAST(version AS CHAR), COALESCE(description,''), COALESCE(checksum,''), COALESCE(status,''), COALESCE(CAST(applied_at AS CHAR),'') FROM %s ORDER BY version ASC`, quoteLedgerTable(engine, table))
	if engine == "postgres" {
		q = fmt.Sprintf(`SELECT version::text, COALESCE(description,''), COALESCE(checksum,''), COALESCE(status,''), COALESCE(applied_at::text,'') FROM %s ORDER BY version ASC`, quoteLedgerTable(engine, table))
	} else if engine == "sqlite" {
		q = fmt.Sprintf(`SELECT CAST(version AS TEXT), COALESCE(description,''), COALESCE(checksum,''), COALESCE(status,''), COALESCE(CAST(applied_at AS TEXT),'') FROM %s ORDER BY version ASC`, quoteLedgerTable(engine, table))
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MigrationEntryIR
	for rows.Next() {
		var ver, desc, sum, status, at string
		if err := rows.Scan(&ver, &desc, &sum, &status, &at); err != nil {
			return nil, err
		}
		ok := strings.EqualFold(status, "applied") || strings.EqualFold(status, "succeeded") || strings.EqualFold(status, "baseline")
		out = append(out, MigrationEntryIR{Version: ver, Description: desc, Checksum: sum, Success: ok, InstalledOn: at})
	}
	return out, rows.Err()
}

func queryFlywayLedger(ctx context.Context, db *sql.DB, engine, table string) ([]MigrationEntryIR, error) {
	q := fmt.Sprintf(`SELECT COALESCE(CAST(version AS CHAR),''), COALESCE(description,''), COALESCE(CAST(checksum AS CHAR),''), success, COALESCE(CAST(installed_on AS CHAR),'') FROM %s WHERE version IS NOT NULL ORDER BY installed_rank ASC`, quoteLedgerTable(engine, table))
	if engine == "postgres" {
		q = fmt.Sprintf(`SELECT COALESCE(version::text,''), COALESCE(description,''), COALESCE(checksum::text,''), success, COALESCE(installed_on::text,'') FROM %s WHERE version IS NOT NULL ORDER BY installed_rank ASC`, quoteLedgerTable(engine, table))
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MigrationEntryIR
	for rows.Next() {
		var ver, desc, sum, at string
		var ok bool
		if err := rows.Scan(&ver, &desc, &sum, &ok, &at); err != nil {
			return nil, err
		}
		out = append(out, MigrationEntryIR{Version: ver, Description: desc, Checksum: sum, Success: ok, InstalledOn: at})
	}
	return out, rows.Err()
}

func queryLiquibaseLedger(ctx context.Context, db *sql.DB, engine, table string) ([]MigrationEntryIR, error) {
	q := fmt.Sprintf(`SELECT COALESCE(id,''), COALESCE(author,''), COALESCE(md5sum,''), COALESCE(exectype,''), COALESCE(CAST(dateexecuted AS CHAR),'') FROM %s ORDER BY orderexecuted ASC`, quoteLedgerTable(engine, table))
	if engine == "postgres" {
		q = fmt.Sprintf(`SELECT COALESCE(id,''), COALESCE(author,''), COALESCE(md5sum,''), COALESCE(exectype,''), COALESCE(dateexecuted::text,'') FROM %s ORDER BY orderexecuted ASC`, quoteLedgerTable(engine, table))
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MigrationEntryIR
	for rows.Next() {
		var id, author, sum, execType, at string
		if err := rows.Scan(&id, &author, &sum, &execType, &at); err != nil {
			return nil, err
		}
		ok := !strings.EqualFold(execType, "FAILED")
		out = append(out, MigrationEntryIR{Version: id, Description: author, Checksum: sum, Success: ok, InstalledOn: at})
	}
	return out, rows.Err()
}

func queryGolangMigrateLedger(ctx context.Context, db *sql.DB, engine, table string) ([]MigrationEntryIR, error) {
	q := fmt.Sprintf(`SELECT CAST(version AS CHAR), dirty FROM %s ORDER BY version ASC`, quoteLedgerTable(engine, table))
	if engine == "postgres" {
		q = fmt.Sprintf(`SELECT version::text, dirty FROM %s ORDER BY version ASC`, quoteLedgerTable(engine, table))
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MigrationEntryIR
	for rows.Next() {
		var ver string
		var dirty bool
		if err := rows.Scan(&ver, &dirty); err != nil {
			return nil, err
		}
		out = append(out, MigrationEntryIR{Version: ver, Success: !dirty})
	}
	return out, rows.Err()
}

func queryAlembicLedger(ctx context.Context, db *sql.DB, engine, table string) ([]MigrationEntryIR, error) {
	q := fmt.Sprintf(`SELECT version_num FROM %s`, quoteLedgerTable(engine, table))
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MigrationEntryIR
	for rows.Next() {
		var ver string
		if err := rows.Scan(&ver); err != nil {
			return nil, err
		}
		out = append(out, MigrationEntryIR{Version: ver, Success: true})
	}
	return out, rows.Err()
}

func pgFKActionName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "a":
		return "NO ACTION"
	case "r":
		return "RESTRICT"
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	default:
		return strings.ToUpper(strings.TrimSpace(code))
	}
}

func toFilterSet(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	return out
}
