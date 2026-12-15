package backfill

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// Options configures a chunked primary-key cursor backfill/data-cleanup job so
// large tables can be updated in small transactions without long locks or
// replication lag spikes.
type Options struct {
	Engine       string
	Table        string
	KeyColumn    string
	SetClause    string // e.g. "status_v2 = status"
	WhereClause  string // optional extra filter, e.g. "status_v2 IS NULL"
	BatchSize    int64  // default 1000
	Throttle     time.Duration
	StartAfterID int64 // optional resume cursor
	DryRun       bool
}

type Result struct {
	Table         string `json:"table"`
	KeyColumn     string `json:"key_column"`
	Batches       int    `json:"batches"`
	TotalAffected int64  `json:"total_affected"`
	LastKey       int64  `json:"last_key"`
	MinKey        int64  `json:"min_key"`
	MaxKey        int64  `json:"max_key"`
	DryRun        bool   `json:"dry_run,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
}

func RunIntKeyBackfill(ctx context.Context, db *sql.DB, opts Options) (*Result, error) {
	if err := validateBackfillOptions(opts); err != nil {
		return nil, err
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 1000
	}
	started := time.Now()
	qBounds := fmt.Sprintf("SELECT MIN(%s), MAX(%s) FROM %s", quoteID(opts.Engine, opts.KeyColumn), quoteID(opts.Engine, opts.KeyColumn), quoteID(opts.Engine, opts.Table))
	var minK, maxK sql.NullInt64
	if err := db.QueryRowContext(ctx, qBounds).Scan(&minK, &maxK); err != nil {
		return nil, err
	}
	res := &Result{Table: opts.Table, KeyColumn: opts.KeyColumn, DryRun: opts.DryRun}
	if !minK.Valid || !maxK.Valid {
		res.DurationMS = time.Since(started).Milliseconds()
		return res, nil
	}
	res.MinKey = minK.Int64
	res.MaxKey = maxK.Int64

	var cursor int64
	hasLowerBound := false
	if opts.StartAfterID != 0 {
		cursor = opts.StartAfterID
		hasLowerBound = true
	} else if minK.Int64 > math.MinInt64 {
		cursor = minK.Int64 - 1
		hasLowerBound = true
	}

	p1, p2, p3 := "?", "?", "?"
	if opts.Engine == "postgres" {
		p1, p2, p3 = "$1", "$2", "$3"
	}
	qTable := quoteID(opts.Engine, opts.Table)
	qKey := quoteID(opts.Engine, opts.KeyColumn)
	extra := ""
	if strings.TrimSpace(opts.WhereClause) != "" {
		extra = " AND (" + strings.TrimSpace(opts.WhereClause) + ")"
	}
	// Resolve the upper key via keyset LIMIT so sparse/Snowflake integer keys
	// step by actual existing rows rather than spinning empty numeric ranges.
	batchUpperBoundedSQL := fmt.Sprintf(
		"SELECT MAX(_k) FROM (SELECT %s AS _k FROM %s WHERE %s > %s AND %s <= %s ORDER BY %s ASC LIMIT %s) AS _dosql_batch",
		qKey, qTable, qKey, p1, qKey, p2, qKey, p3,
	)
	batchUpperInitialSQL := fmt.Sprintf(
		"SELECT MAX(_k) FROM (SELECT %s AS _k FROM %s WHERE %s <= %s ORDER BY %s ASC LIMIT %s) AS _dosql_batch",
		qKey, qTable, qKey, p1, qKey, p2,
	)
	updateBoundedSQL := fmt.Sprintf("UPDATE %s SET %s WHERE %s > %s AND %s <= %s%s",
		qTable, strings.TrimSpace(opts.SetClause), qKey, p1, qKey, p2, extra)
	updateInitialSQL := fmt.Sprintf("UPDATE %s SET %s WHERE %s <= %s%s",
		qTable, strings.TrimSpace(opts.SetClause), qKey, p1, extra)

	for !hasLowerBound || cursor < maxK.Int64 {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		var upper sql.NullInt64
		var boundErr error
		if hasLowerBound {
			boundErr = db.QueryRowContext(ctx, batchUpperBoundedSQL, cursor, maxK.Int64, opts.BatchSize).Scan(&upper)
		} else {
			boundErr = db.QueryRowContext(ctx, batchUpperInitialSQL, maxK.Int64, opts.BatchSize).Scan(&upper)
		}
		if boundErr != nil {
			return res, fmt.Errorf("dosql_backfill_batch_bounds_failed: %w", boundErr)
		}
		if !upper.Valid {
			break
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return res, err
		}
		var outcome sql.Result
		if hasLowerBound {
			outcome, err = tx.ExecContext(ctx, updateBoundedSQL, cursor, upper.Int64)
		} else {
			outcome, err = tx.ExecContext(ctx, updateInitialSQL, upper.Int64)
		}
		if err != nil {
			_ = tx.Rollback()
			return res, fmt.Errorf("dosql_backfill_batch_failed (cursor=%d..%d): %w", cursor, upper.Int64, err)
		}
		affected, _ := outcome.RowsAffected()
		if opts.DryRun {
			_ = tx.Rollback()
		} else {
			if err := tx.Commit(); err != nil {
				return res, err
			}
		}
		res.Batches++
		res.TotalAffected += affected
		res.LastKey = upper.Int64
		cursor = upper.Int64
		hasLowerBound = true
		if opts.Throttle > 0 && cursor < maxK.Int64 {
			select {
			case <-ctx.Done():
				return res, ctx.Err()
			case <-time.After(opts.Throttle):
			}
		}
	}
	res.DurationMS = time.Since(started).Milliseconds()
	return res, nil
}

func quoteID(engine, name string) string {
	if engine == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var backfillForbiddenKeywords = map[string]bool{
	"SELECT": true, "UNION": true, "INTERSECT": true, "EXCEPT": true,
	"INSERT": true, "UPDATE": true, "DELETE": true, "REPLACE": true, "MERGE": true,
	"DROP": true, "ALTER": true, "CREATE": true, "TRUNCATE": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "EXEC": true, "EXECUTE": true, "CALL": true,
	"INTO": true, "OUTFILE": true, "DUMPFILE": true, "LOAD_FILE": true, "COPY": true,
	"ATTACH": true, "DETACH": true, "PRAGMA": true, "SET": true, "WITH": true,
	"SLEEP": true, "BENCHMARK": true, "PG_SLEEP": true, "WAITFOR": true,
	"RETURNING": true, "LIMIT": true, "OFFSET": true, "ORDER": true, "GROUP": true,
	"HAVING": true, "FOR": true, "LOCK": true,
}

var backfillForbiddenSetKeywords = map[string]bool{
	"WHERE": true, "FROM": true, "JOIN": true, "USING": true,
}

func validateBackfillOptions(opts Options) error {
	if err := validateBackfillIdentifier("table", opts.Table); err != nil {
		return err
	}
	if err := validateBackfillIdentifier("key_column", opts.KeyColumn); err != nil {
		return err
	}
	setClause := strings.TrimSpace(opts.SetClause)
	if setClause == "" {
		return fmt.Errorf("dosql_backfill_invalid: table, key_column, and set_clause are required")
	}
	if err := validateBackfillClause(opts.Engine, "set_clause", setClause, true); err != nil {
		return err
	}
	if whereClause := strings.TrimSpace(opts.WhereClause); whereClause != "" {
		if err := validateBackfillClause(opts.Engine, "where_clause", whereClause, false); err != nil {
			return err
		}
	}
	return nil
}

func validateBackfillIdentifier(field, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("dosql_backfill_invalid: table, key_column, and set_clause are required")
	}
	if len(name) > 256 {
		return fmt.Errorf("dosql_backfill_invalid: %s exceeds maximum length", field)
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return fmt.Errorf("dosql_backfill_invalid: %s contains disallowed control character", field)
		}
	}
	return nil
}

// validateBackfillClause verifies that a backfill SET or WHERE fragment stays
// strictly within a single assignment/predicate expression: no stacked
// statements, no SQL comments, no unbalanced or escaping parentheses, and no
// forbidden subquery/DML/DDL/clause-hijacking keywords. On MySQL, single-quoted
// literals are validated under both standard-SQL and backslash-escape rules so
// NO_BACKSLASH_ESCAPES mode differences cannot smuggle tokens out of a string.
func validateBackfillClause(engine, field, clause string, isSet bool) error {
	if len(clause) > 4096 {
		return fmt.Errorf("dosql_backfill_invalid: %s exceeds maximum length", field)
	}
	for i := 0; i < len(clause); i++ {
		c := clause[i]
		if c == 0 || (c < 0x20 && c != '\t' && c != '\n' && c != '\r') || c == 0x7f {
			return fmt.Errorf("dosql_backfill_invalid: %s contains disallowed control character", field)
		}
	}
	if err := scanBackfillClause(field, clause, isSet, false); err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(engine), "mysql") {
		if err := scanBackfillClause(field, clause, isSet, true); err != nil {
			return err
		}
	}
	return nil
}

func scanBackfillClause(field, s string, isSet, mysqlBackslashEscape bool) error {
	depth := 0
	hasTopLevelAssign := false
	n := len(s)
	for i := 0; i < n; {
		ch := s[i]
		// Single-quoted string literal.
		if ch == '\'' {
			i++
			closed := false
			for i < n {
				if mysqlBackslashEscape && s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == '\'' {
					if i+1 < n && s[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return fmt.Errorf("dosql_backfill_invalid: %s has unterminated string literal", field)
			}
			continue
		}
		// Quoted identifier (`...` or "...").
		if ch == '"' || ch == '`' {
			quote := ch
			i++
			closed := false
			for i < n {
				if s[i] == quote {
					if i+1 < n && s[i+1] == quote {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return fmt.Errorf("dosql_backfill_invalid: %s has unterminated quoted identifier", field)
			}
			continue
		}
		// Disallow SQL comments, statement terminators, and dollar-quoting / positional placeholders outside literals.
		if ch == ';' {
			return fmt.Errorf("dosql_backfill_invalid: %s must not contain semicolons", field)
		}
		if ch == '$' {
			return fmt.Errorf("dosql_backfill_invalid: %s must not contain dollar-quoted strings or positional placeholders", field)
		}
		if ch == '#' {
			return fmt.Errorf("dosql_backfill_invalid: %s must not contain SQL comments", field)
		}
		if ch == '-' && i+1 < n && s[i+1] == '-' {
			return fmt.Errorf("dosql_backfill_invalid: %s must not contain SQL comments", field)
		}
		if (ch == '/' && i+1 < n && s[i+1] == '*') || (ch == '*' && i+1 < n && s[i+1] == '/') {
			return fmt.Errorf("dosql_backfill_invalid: %s must not contain SQL comments", field)
		}
		// Parenthesis depth must never dip negative (prevents breaking out of AND (...)).
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			depth--
			if depth < 0 {
				return fmt.Errorf("dosql_backfill_invalid: %s has unbalanced parentheses", field)
			}
			i++
			continue
		}
		// Track top-level assignment '=' in SET clause (exclude !=, <=, >=, ==).
		if ch == '=' {
			prev := byte(0)
			if i > 0 {
				prev = s[i-1]
			}
			next := byte(0)
			if i+1 < n {
				next = s[i+1]
			}
			if depth == 0 && prev != '!' && prev != '<' && prev != '>' && prev != '=' && next != '=' {
				hasTopLevelAssign = true
			}
			i++
			continue
		}
		// Bare identifier / keyword token.
		if isIdentStart(ch) {
			start := i
			i++
			for i < n && isIdentPart(s[i]) {
				i++
			}
			upper := strings.ToUpper(s[start:i])
			if backfillForbiddenKeywords[upper] || (isSet && backfillForbiddenSetKeywords[upper]) {
				return fmt.Errorf("dosql_backfill_invalid: %s contains disallowed keyword %q", field, upper)
			}
			continue
		}
		i++
	}
	if depth != 0 {
		return fmt.Errorf("dosql_backfill_invalid: %s has unbalanced parentheses", field)
	}
	if isSet && !hasTopLevelAssign {
		return fmt.Errorf("dosql_backfill_invalid: %s must contain a column assignment", field)
	}
	return nil
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9') || c == '$'
}
