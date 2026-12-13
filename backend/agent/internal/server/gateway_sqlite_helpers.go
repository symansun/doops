package server

import (
	"regexp"
	"strings"
)

// gatewayUpsert describes a SQLite INSERT ... ON CONFLICT statement.
type gatewayUpsert struct {
	insert    string
	target    []string
	doNothing bool
	set       []string
	where     string
}

func (upsert gatewayUpsert) sqliteSQL() string {
	query := strings.TrimSpace(upsert.insert) + " ON CONFLICT"
	if len(upsert.target) > 0 {
		query += "(" + strings.Join(upsert.target, ",") + ")"
	}
	if upsert.doNothing {
		return query + " DO NOTHING"
	}
	query += " DO UPDATE SET " + strings.Join(upsert.set, ", ")
	if upsert.where != "" {
		query += " WHERE " + upsert.where
	}
	return query
}

func gatewayUpsertSQL(upsert gatewayUpsert) string {
	return upsert.sqliteSQL()
}

var gatewayUpsertValuesTail = regexp.MustCompile(`(?is)(\bVALUES\s*)(\([^()]+\))\s*$`)

func gatewayUpsertBatchInsert(insert string, rowCount int) string {
	if rowCount <= 1 {
		return insert
	}
	trimmed := strings.TrimSpace(insert)
	loc := gatewayUpsertValuesTail.FindStringSubmatchIndex(trimmed)
	if loc == nil {
		return insert
	}
	tuple := trimmed[loc[4]:loc[5]]
	var b strings.Builder
	b.Grow(len(trimmed) + (len(tuple)+1)*(rowCount-1))
	b.WriteString(trimmed[:loc[4]])
	for i := 0; i < rowCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(tuple)
	}
	return b.String()
}

func gatewayUpsertBatchSQL(upsert gatewayUpsert, rowCount int) string {
	batched := upsert
	batched.insert = gatewayUpsertBatchInsert(upsert.insert, rowCount)
	return batched.sqliteSQL()
}

func gatewayConcatSQL(operands ...string) string {
	if len(operands) == 0 {
		panic("gatewayConcatSQL needs at least one operand")
	}
	return strings.Join(operands, " || ")
}

func gatewayEpochNowSQL() string { return "unixepoch()" }

func gatewayEpochSecondsSQL(expression string) string {
	return "CAST(strftime('%s', " + expression + ") AS INTEGER)"
}

func gatewayUseColumn() string { return "use" }

func gatewayKeyColumn() string { return "key" }

func gatewayInPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func gatewayExistingTableCountSQL(tableCount int) string {
	placeholders := gatewayInPlaceholders(tableCount)
	return "SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name IN (" + placeholders + ")"
}

func gatewayTableExistsSQL() string {
	return "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name = ?)"
}

func gatewayJSONEachValuesSQL(expression string) string {
	return "SELECT value FROM json_each(" + expression + ")"
}

func gatewayJSONEachKeysSQL(expression string) string {
	return "SELECT key FROM json_each(" + expression + ")"
}

func gatewayJSONObjectJoinSQL(table, expression, alias string) (from, key, kind string) {
	return table + ", json_each(" + expression + ") " + alias, alias + ".key", "json_extract(" + alias + ".value,'$.kind')"
}

func gatewayJSONOrderedArraySQL(expression, order string) string {
	return "json_group_array(" + expression + " ORDER BY " + order + ")"
}

func gatewayUpdateIgnoreSQL(tail string) string {
	return "UPDATE OR IGNORE " + tail
}

func gatewayNullSafeEqualsSQL(left, right string) string {
	return left + " IS " + right
}

func gatewayFilteredCountSQL(condition string) string {
	return "count(*) FILTER(WHERE " + condition + ")"
}

func gatewayScalarLeastSQL(a, b string) string {
	return "MIN(" + a + ", " + b + ")"
}

func gatewayScalarGreatestSQL(a, b string) string {
	return "MAX(" + a + ", " + b + ")"
}

func gatewaySQLiteWALCheckpointSQL() string {
	return "PRAGMA wal_checkpoint(TRUNCATE)"
}

func gatewayListBaseTablesSQL() string {
	return `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC`
}

func gatewayTableColumnsSQL(table string) string {
	return `PRAGMA table_info("` + strings.ReplaceAll(table, `"`, `""`) + `")`
}
