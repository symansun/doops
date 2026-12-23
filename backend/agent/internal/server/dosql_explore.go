package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
)

// dosql_explore.go implements the one-shot read-only "explore" operation for
// mcp_dosql_read so AI sessions can discover sibling databases, score matching
// tables/columns/comments by keywords, and fetch bounded redacted sample rows
// in a single tool round instead of dozens of serial schema queries.

const (
	doSQLExploreDefaultMaxTables  = 5
	doSQLExploreCapMaxTables      = 10
	doSQLExploreDefaultSampleRows = 1
	doSQLExploreCapSampleRows     = 3
	doSQLExploreMaxCellRunes      = 200
)

type doSQLExploreColumn struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Comment string `json:"comment,omitempty"`
}

type doSQLExploreTable struct {
	Schema     string               `json:"schema,omitempty"`
	Table      string               `json:"table"`
	Comment    string               `json:"comment,omitempty"`
	ApproxRows int64                `json:"approx_rows"`
	Score      int                  `json:"score,omitempty"`
	Columns    []doSQLExploreColumn `json:"columns"`
	SampleRows []map[string]string  `json:"sample_rows,omitempty"`
}

func handleDoSQLExplore(
	ctx context.Context,
	binding api.AgentCredentialBinding,
	target doSQLTarget,
	keywords []string,
	maxTables int,
	sampleRows int,
) (string, error) {
	if target.Engine != "postgres" && target.Engine != "mysql" {
		return "", fmt.Errorf("dosql_explore_unsupported_engine: explore currently supports mysql and postgres/kingbase (got %q); use inspect or query instead", target.Engine)
	}
	if maxTables <= 0 {
		maxTables = doSQLExploreDefaultMaxTables
	}
	if maxTables > doSQLExploreCapMaxTables {
		maxTables = doSQLExploreCapMaxTables
	}
	if sampleRows < 0 {
		sampleRows = 0
	}
	if sampleRows == 0 {
		sampleRows = doSQLExploreDefaultSampleRows
	}
	if sampleRows > doSQLExploreCapSampleRows {
		sampleRows = doSQLExploreCapSampleRows
	}

	normKW := make([]string, 0, len(keywords))
	seenKW := map[string]bool{}
	for _, raw := range keywords {
		for _, tok := range strings.Fields(strings.ToLower(strings.TrimSpace(raw))) {
			if tok != "" && !seenKW[tok] {
				seenKW[tok] = true
				normKW = append(normKW, tok)
			}
		}
	}

	db, err := openDoSQLDirectDB(doSQLDirectRequest{Target: target, ReadOnly: true})
	if err != nil {
		return "", doSQLFailure("dosql_connect_failed", err.Error())
	}
	defer db.Close()

	var databases []string
	var tables []doSQLExploreTable
	switch target.Engine {
	case "postgres":
		databases = listPostgresDatabases(ctx, db)
		tables, err = loadPostgresExploreTables(ctx, db)
	case "mysql":
		databases = listMySQLDatabases(ctx, db)
		tables, err = loadMySQLExploreTables(ctx, db, target.Database)
	}
	if err != nil {
		return "", doSQLFailure("dosql_explore_failed", err.Error())
	}

	totalTables := len(tables)
	scored := scoreExploreTables(tables, normKW)
	if len(scored) > maxTables {
		scored = scored[:maxTables]
	}
	for i := range scored {
		rows, sErr := fetchExploreSampleRows(ctx, db, target.Engine, scored[i].Schema, scored[i].Table, sampleRows)
		if sErr == nil && len(rows) > 0 {
			scored[i].SampleRows = rows
		}
	}

	payload := map[string]any{
		"mode":           "explore",
		"credential":     binding.Name,
		"engine":         target.Engine,
		"database":       target.Database,
		"keywords":       normKW,
		"databases":      databases,
		"total_tables":   totalTables,
		"matched_count":  len(scored),
		"matched_tables": scored,
	}
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func listPostgresDatabases(ctx context.Context, db *sql.DB) []string {
	rows, err := db.QueryContext(ctx, `SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname LIMIT 40`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil && strings.TrimSpace(name) != "" {
			out = append(out, strings.TrimSpace(name))
		}
	}
	return out
}

func listMySQLDatabases(ctx context.Context, db *sql.DB) []string {
	rows, err := db.QueryContext(ctx, `SHOW DATABASES`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			n := strings.TrimSpace(name)
			switch strings.ToLower(n) {
			case "", "information_schema", "performance_schema", "mysql", "sys":
				continue
			}
			out = append(out, n)
			if len(out) >= 40 {
				break
			}
		}
	}
	return out
}

func loadPostgresExploreTables(ctx context.Context, db *sql.DB) ([]doSQLExploreTable, error) {
	// Query user tables + comments + estimated row counts in one pass.
	tRows, err := db.QueryContext(ctx, `
SELECT n.nspname, c.relname, COALESCE(obj_description(c.oid, 'pg_class'), ''), GREATEST(COALESCE(c.reltuples::bigint, 0), 0)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'sys', 'sysmac', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%'
ORDER BY n.nspname, c.relname
LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()

	byKey := map[string]int{}
	tables := make([]doSQLExploreTable, 0)
	for tRows.Next() {
		var schema, name, comment string
		var approx int64
		if err := tRows.Scan(&schema, &name, &comment, &approx); err != nil {
			continue
		}
		key := schema + "." + name
		byKey[key] = len(tables)
		tables = append(tables, doSQLExploreTable{
			Schema:     schema,
			Table:      name,
			Comment:    truncateExploreText(comment, 160),
			ApproxRows: approx,
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}

	cRows, err := db.QueryContext(ctx, `
SELECT n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod), COALESCE(col_description(c.oid, a.attnum), '')
FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE a.attnum > 0 AND NOT a.attisdropped
  AND c.relkind IN ('r', 'p', 'v', 'm')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'sys', 'sysmac', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%'
ORDER BY n.nspname, c.relname, a.attnum
LIMIT 12000`)
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var schema, tbl, col, typ, comment string
			if cRows.Scan(&schema, &tbl, &col, &typ, &comment) != nil {
				continue
			}
			if idx, ok := byKey[schema+"."+tbl]; ok && len(tables[idx].Columns) < 60 {
				tables[idx].Columns = append(tables[idx].Columns, doSQLExploreColumn{
					Name:    col,
					Type:    typ,
					Comment: truncateExploreText(comment, 80),
				})
			}
		}
	}
	return tables, nil
}

func loadMySQLExploreTables(ctx context.Context, db *sql.DB, database string) ([]doSQLExploreTable, error) {
	tRows, err := db.QueryContext(ctx, `
SELECT TABLE_NAME, COALESCE(TABLE_COMMENT, ''), COALESCE(TABLE_ROWS, 0)
FROM information_schema.TABLES
WHERE TABLE_SCHEMA = ?
ORDER BY TABLE_NAME
LIMIT 500`, database)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()

	byName := map[string]int{}
	tables := make([]doSQLExploreTable, 0)
	for tRows.Next() {
		var name, comment string
		var approx int64
		if tRows.Scan(&name, &comment, &approx) != nil {
			continue
		}
		byName[name] = len(tables)
		tables = append(tables, doSQLExploreTable{
			Table:      name,
			Comment:    truncateExploreText(comment, 160),
			ApproxRows: approx,
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}

	cRows, err := db.QueryContext(ctx, `
SELECT TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, COALESCE(COLUMN_COMMENT, '')
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = ?
ORDER BY TABLE_NAME, ORDINAL_POSITION
LIMIT 12000`, database)
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var tbl, col, typ, comment string
			if cRows.Scan(&tbl, &col, &typ, &comment) != nil {
				continue
			}
			if idx, ok := byName[tbl]; ok && len(tables[idx].Columns) < 60 {
				tables[idx].Columns = append(tables[idx].Columns, doSQLExploreColumn{
					Name:    col,
					Type:    typ,
					Comment: truncateExploreText(comment, 80),
				})
			}
		}
	}
	return tables, nil
}

func scoreExploreTables(tables []doSQLExploreTable, keywords []string) []doSQLExploreTable {
	if len(keywords) == 0 {
		out := append([]doSQLExploreTable(nil), tables...)
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].ApproxRows != out[j].ApproxRows {
				return out[i].ApproxRows > out[j].ApproxRows
			}
			return out[i].Table < out[j].Table
		})
		return out
	}
	matched := make([]doSQLExploreTable, 0)
	for _, t := range tables {
		lowName := strings.ToLower(t.Table)
		lowComment := strings.ToLower(t.Comment)
		var colNames, colComments strings.Builder
		for _, c := range t.Columns {
			colNames.WriteString(strings.ToLower(c.Name))
			colNames.WriteByte(' ')
			colComments.WriteString(strings.ToLower(c.Comment))
			colComments.WriteByte(' ')
		}
		cNamesStr := colNames.String()
		cCommStr := colComments.String()

		score := 0
		hits := 0
		for _, kw := range keywords {
			hit := false
			if strings.Contains(lowName, kw) {
				score += 100
				hit = true
			}
			if strings.Contains(lowComment, kw) {
				score += 80
				hit = true
			}
			if strings.Contains(cNamesStr, kw) {
				score += 45
				hit = true
			}
			if strings.Contains(cCommStr, kw) {
				score += 35
				hit = true
			}
			if hit {
				hits++
			}
		}
		if hits == 0 {
			continue
		}
		score += hits * 60
		if t.ApproxRows > 0 {
			score += 15
		}
		t.Score = score
		matched = append(matched, t)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].Score != matched[j].Score {
			return matched[i].Score > matched[j].Score
		}
		if matched[i].ApproxRows != matched[j].ApproxRows {
			return matched[i].ApproxRows > matched[j].ApproxRows
		}
		return matched[i].Table < matched[j].Table
	})
	return matched
}

func quoteExploreIdentifier(engine, ident string) string {
	if engine == "mysql" {
		return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func fetchExploreSampleRows(ctx context.Context, db *sql.DB, engine, schema, table string, limit int) ([]map[string]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	qualified := quoteExploreIdentifier(engine, table)
	if engine == "postgres" && strings.TrimSpace(schema) != "" {
		qualified = quoteExploreIdentifier(engine, schema) + "." + qualified
	}
	q := fmt.Sprintf("SELECT * FROM %s LIMIT %d", qualified, limit)
	tx, err := db.BeginTx(ctx, doSQLTxOptions(engine, true))
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil || len(cols) == 0 {
		return nil, err
	}
	var out []map[string]string
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			break
		}
		rowMap := make(map[string]string, len(cols))
		for i, col := range cols {
			if credentialSecretLikeKey(col) || strings.EqualFold(col, "passwd") {
				rowMap[col] = "...REDACTED"
				continue
			}
			var val string
			switch v := raw[i].(type) {
			case nil:
				val = ""
			case []byte:
				val = string(v)
			default:
				val = fmt.Sprint(v)
			}
			rowMap[col] = redactSecretText(truncateExploreText(val, doSQLExploreMaxCellRunes))
		}
		out = append(out, rowMap)
	}
	return out, nil
}

func truncateExploreText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "..."
}
