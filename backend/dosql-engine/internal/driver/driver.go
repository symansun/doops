package driver

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/dosql-engine/internal/cred"
	"github.com/user/doops/dosql-engine/internal/policy"
)

// ColumnMeta describes a result set column.
type ColumnMeta struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// QueryResult is the strongly typed JSON result of a read-only query.
type QueryResult struct {
	Engine           string       `json:"engine"`
	Database         string       `json:"database"`
	ReadOnlyEnforced bool         `json:"read_only_enforced"`
	DurationMs       int64        `json:"duration_ms"`
	Columns          []ColumnMeta `json:"columns,omitempty"`
	Rows             [][]any      `json:"rows"`
	RowCount         int          `json:"row_count"`
	Truncated        bool         `json:"truncated"`
}

// StatementExecResult records the outcome of one executed statement.
type StatementExecResult struct {
	Index        int   `json:"index"`
	RowsAffected int64 `json:"rows_affected"`
	DurationMs   int64 `json:"duration_ms"`
}

// ExecResult records a controlled write execution.
type ExecResult struct {
	Engine            string                `json:"engine"`
	Database          string                `json:"database"`
	StatementsCount   int                   `json:"statements"`
	TotalRowsAffected int64                 `json:"total_rows_affected"`
	DurationMs        int64                 `json:"duration_ms"`
	Results           []StatementExecResult `json:"results,omitempty"`
	Detail            any                   `json:"detail,omitempty"`
}

// TableInfo describes one discovered table or collection.
type TableInfo struct {
	Database string   `json:"database,omitempty"`
	Schema   string   `json:"schema,omitempty"`
	Name     string   `json:"name"`
	Comment  string   `json:"comment,omitempty"`
	RowsEst  int64    `json:"rows_est,omitempty"`
	Columns  []string `json:"columns,omitempty"`
	Score    int      `json:"score,omitempty"`
}

// ExploreOptions configures read-only exploration.
type ExploreOptions struct {
	Keywords []string
	MaxItems int
}

// ExploreResult summarizes databases and tables/collections on a target.
type ExploreResult struct {
	Engine           string      `json:"engine"`
	Database         string      `json:"database"`
	ReadOnlyEnforced bool        `json:"read_only_enforced"`
	Databases        []string    `json:"databases,omitempty"`
	Tables           []TableInfo `json:"tables"`
	TotalTables      int         `json:"total_tables"`
	Truncated        bool        `json:"truncated"`
	DurationMs       int64       `json:"duration_ms"`
}

// PingInfo carries basic connectivity & server metadata.
type PingInfo struct {
	Version    string
	CurrentDB  string
	LatencyMs  int64
	ActiveConn int64
}

// Engine is the unified protocol driver interface across MySQL, PostgreSQL, and MongoDB.
type Engine interface {
	Ping(ctx context.Context) (PingInfo, error)
	Explore(ctx context.Context, opts ExploreOptions) (ExploreResult, error)
	Query(ctx context.Context, sqlText string, maxRows int) (QueryResult, error)
	Execute(ctx context.Context, stmts []string) (ExecResult, error)
	ListTables(ctx context.Context) ([]string, error)
	LedgerState(ctx context.Context) (exists bool, applied map[string]string, err error)
	ApplyMigration(ctx context.Context, version, checksum string, stmts []string) (int64, error)
	Close() error
}

// MongoExecutor is implemented by the MongoDB driver for structured zero-eval commands.
type MongoExecutor interface {
	RunMongo(ctx context.Context, cmd policy.MongoCommand, maxRows int) (any, error)
}

// Open connects to the target database using the appropriate pure-Go driver.
func Open(ctx context.Context, target *cred.Target, effectiveDB string, timeout time.Duration) (Engine, error) {
	if target == nil {
		return nil, cred.ErrMissingCredential
	}
	switch cred.NormalizeEngine(target.Engine) {
	case "mysql":
		return openMySQL(ctx, target, effectiveDB, timeout)
	case "postgres":
		return openPostgres(ctx, target, effectiveDB, timeout)
	case "mongodb":
		return openMongo(ctx, target, effectiveDB, timeout)
	default:
		return nil, fmt.Errorf("%w: %s", cred.ErrUnsupportedEngine, target.Engine)
	}
}

func scanSQLRows(rows *sql.Rows, maxRows int) ([]ColumnMeta, [][]any, bool, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, false, err
	}
	cols := make([]ColumnMeta, len(colTypes))
	for i, ct := range colTypes {
		cols[i] = ColumnMeta{
			Name: ct.Name(),
			Type: ct.DatabaseTypeName(),
		}
	}

	result := make([][]any, 0)
	truncated := false
	for rows.Next() {
		if maxRows > 0 && len(result) >= maxRows {
			truncated = true
			break
		}
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, false, err
		}
		row := make([]any, len(cols))
		for i, v := range raw {
			row[i] = normalizeSQLValue(v)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	return cols, result, truncated, nil
}

func normalizeSQLValue(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []byte:
		if utf8.Valid(x) {
			return string(x)
		}
		return "base64:" + base64.StdEncoding.EncodeToString(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	default:
		return x
	}
}

func scoreKeywordMatch(keywords []string, fields ...string) int {
	if len(keywords) == 0 {
		return 1
	}
	score := 0
	for _, kw := range keywords {
		k := strings.ToLower(strings.TrimSpace(kw))
		if k == "" {
			continue
		}
		for idx, f := range fields {
			fl := strings.ToLower(f)
			if fl == "" {
				continue
			}
			if fl == k {
				if idx == 0 {
					score += 10
				} else {
					score += 5
				}
			} else if strings.Contains(fl, k) {
				if idx == 0 {
					score += 4
				} else {
					score += 2
				}
			}
		}
	}
	return score
}
