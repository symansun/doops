package driver

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/user/doops/dosql-engine/internal/cred"
)

type mysqlEngine struct {
	db      *sql.DB
	dbName  string
	timeout time.Duration
}

func openMySQL(ctx context.Context, target *cred.Target, effectiveDB string, timeout time.Duration) (Engine, error) {
	cfg := mysqldrv.NewConfig()
	cfg.User = target.User
	cfg.Passwd = target.Password
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%d", target.Host, target.Port)
	cfg.DBName = effectiveDB
	cfg.Timeout = minDuration(timeout, 15*time.Second)
	cfg.ReadTimeout = timeout
	cfg.WriteTimeout = timeout
	cfg.ParseTime = true
	cfg.AllowNativePasswords = true
	cfg.MultiStatements = false
	cfg.Params = map[string]string{
		"charset": "utf8mb4",
	}
	switch strings.ToLower(strings.TrimSpace(target.SSLMode)) {
	case "true", "require", "required", "verify-ca", "verify-full", "verify_ca", "verify_full":
		cfg.TLSConfig = "true"
	case "skip-verify", "skip_verify":
		cfg.TLSConfig = "skip-verify"
	case "preferred", "prefer":
		cfg.TLSConfig = "preferred"
	case "false", "disable", "disabled":
		cfg.TLSConfig = "false"
	}

	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(2 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &mysqlEngine{db: db, dbName: effectiveDB, timeout: timeout}, nil
}

func (m *mysqlEngine) Close() error {
	return m.db.Close()
}

func (m *mysqlEngine) Ping(ctx context.Context) (PingInfo, error) {
	start := time.Now()
	var version string
	var currentDB sql.NullString
	if err := m.db.QueryRowContext(ctx, "SELECT VERSION(), DATABASE()").Scan(&version, &currentDB); err != nil {
		return PingInfo{}, err
	}
	var activeConn int64
	var varName string
	_ = m.db.QueryRowContext(ctx, "SHOW STATUS LIKE 'Threads_connected'").Scan(&varName, &activeConn)
	return PingInfo{
		Version:    version,
		CurrentDB:  currentDB.String,
		LatencyMs:  time.Since(start).Milliseconds(),
		ActiveConn: activeConn,
	}, nil
}

func (m *mysqlEngine) withReadOnlyTx(ctx context.Context, fn func(*sql.Tx) error) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Enforce session-level read-only guard on MySQL / MariaDB.
	if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
		return fmt.Errorf("mysql_readonly_guard_failed: %w", err)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

func (m *mysqlEngine) Query(ctx context.Context, sqlText string, maxRows int) (QueryResult, error) {
	start := time.Now()
	var out QueryResult
	out.Engine = "mysql"
	out.Database = m.dbName
	out.ReadOnlyEnforced = true
	out.Rows = [][]any{}

	err := m.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sqlText)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, data, truncated, err := scanSQLRows(rows, maxRows)
		if err != nil {
			return err
		}
		out.Columns = cols
		out.Rows = data
		out.RowCount = len(data)
		out.Truncated = truncated
		return nil
	})
	out.DurationMs = time.Since(start).Milliseconds()
	return out, err
}

func (m *mysqlEngine) Explore(ctx context.Context, opts ExploreOptions) (ExploreResult, error) {
	start := time.Now()
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 200
	}
	res := ExploreResult{
		Engine:           "mysql",
		Database:         m.dbName,
		ReadOnlyEnforced: true,
		Tables:           []TableInfo{},
	}

	err := m.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		// Always list visible non-system databases so callers see instance layout.
		if dbRows, err := tx.QueryContext(ctx, "SHOW DATABASES"); err == nil {
			defer dbRows.Close()
			for dbRows.Next() {
				var name string
				if dbRows.Scan(&name) == nil && !cred.IsSystemOrDefaultDatabase("mysql", name) {
					res.Databases = append(res.Databases, name)
				}
			}
			sort.Strings(res.Databases)
		}

		// When bound to a default/empty DB, scan all non-system business databases in one information_schema query.
		var q string
		var args []any
		if cred.IsSystemOrDefaultDatabase("mysql", m.dbName) {
			q = `SELECT t.TABLE_SCHEMA, t.TABLE_NAME, COALESCE(t.TABLE_COMMENT, ''), COALESCE(t.TABLE_ROWS, 0)
			     FROM information_schema.TABLES t
			     WHERE t.TABLE_SCHEMA NOT IN ('mysql','information_schema','performance_schema','sys')
			     ORDER BY t.TABLE_SCHEMA, t.TABLE_NAME`
		} else {
			q = `SELECT t.TABLE_SCHEMA, t.TABLE_NAME, COALESCE(t.TABLE_COMMENT, ''), COALESCE(t.TABLE_ROWS, 0)
			     FROM information_schema.TABLES t
			     WHERE t.TABLE_SCHEMA = ?
			     ORDER BY t.TABLE_NAME`
			args = append(args, m.dbName)
		}

		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()

		var all []TableInfo
		for rows.Next() {
			var ti TableInfo
			if err := rows.Scan(&ti.Database, &ti.Name, &ti.Comment, &ti.RowsEst); err != nil {
				return err
			}
			ti.Schema = ti.Database
			ti.Score = scoreKeywordMatch(opts.Keywords, ti.Name, ti.Comment, ti.Database)
			if len(opts.Keywords) == 0 || ti.Score > 0 {
				all = append(all, ti)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}

		if len(opts.Keywords) > 0 {
			sort.Slice(all, func(i, j int) bool {
				if all[i].Score != all[j].Score {
					return all[i].Score > all[j].Score
				}
				if all[i].Database != all[j].Database {
					return all[i].Database < all[j].Database
				}
				return all[i].Name < all[j].Name
			})
		}

		res.TotalTables = len(all)
		if len(all) > maxItems {
			res.Truncated = true
			all = all[:maxItems]
		}
		res.Tables = all
		return nil
	})
	res.DurationMs = time.Since(start).Milliseconds()
	return res, err
}

func (m *mysqlEngine) Execute(ctx context.Context, stmts []string) (ExecResult, error) {
	start := time.Now()
	res := ExecResult{
		Engine:          "mysql",
		Database:        m.dbName,
		StatementsCount: len(stmts),
		Results:         make([]StatementExecResult, 0, len(stmts)),
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	for i, s := range stmts {
		t0 := time.Now()
		r, err := tx.ExecContext(ctx, s)
		if err != nil {
			res.DurationMs = time.Since(start).Milliseconds()
			return res, fmt.Errorf("statement[%d]: %w", i+1, err)
		}
		affected, _ := r.RowsAffected()
		res.TotalRowsAffected += affected
		res.Results = append(res.Results, StatementExecResult{
			Index:        i + 1,
			RowsAffected: affected,
			DurationMs:   time.Since(t0).Milliseconds(),
		})
	}
	if err := tx.Commit(); err != nil {
		res.DurationMs = time.Since(start).Milliseconds()
		return res, err
	}
	committed = true
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func (m *mysqlEngine) ListTables(ctx context.Context) ([]string, error) {
	var tables []string
	err := m.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			tables = append(tables, name)
		}
		return rows.Err()
	})
	return tables, err
}

// LedgerState implements SQL-08: strictly read-only inspection of migration ledger with zero DDL.
func (m *mysqlEngine) LedgerState(ctx context.Context) (bool, map[string]string, error) {
	applied := make(map[string]string)
	exists := false
	err := m.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		var cnt int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '_dosql_schema_migrations'`).Scan(&cnt); err != nil {
			return err
		}
		if cnt == 0 {
			return nil
		}
		exists = true
		rows, err := tx.QueryContext(ctx, `SELECT version, checksum FROM _dosql_schema_migrations ORDER BY version`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v, c string
			if err := rows.Scan(&v, &c); err != nil {
				return err
			}
			applied[v] = c
		}
		return rows.Err()
	})
	return exists, applied, err
}

func (m *mysqlEngine) ApplyMigration(ctx context.Context, version, checksum string, stmts []string) (int64, error) {
	start := time.Now()
	initSQL := `CREATE TABLE IF NOT EXISTS _dosql_schema_migrations (
		version VARCHAR(255) NOT NULL PRIMARY KEY,
		checksum VARCHAR(64) NOT NULL,
		applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`
	if _, err := m.db.ExecContext(ctx, initSQL); err != nil {
		return 0, fmt.Errorf("init_ledger_failed: %w", err)
	}
	for i, s := range stmts {
		if _, err := m.db.ExecContext(ctx, s); err != nil {
			return time.Since(start).Milliseconds(), fmt.Errorf("statement[%d]: %w", i+1, err)
		}
	}
	if _, err := m.db.ExecContext(ctx,
		`INSERT INTO _dosql_schema_migrations (version, checksum) VALUES (?, ?)`,
		version, checksum); err != nil {
		return time.Since(start).Milliseconds(), fmt.Errorf("record_ledger_failed: %w", err)
	}
	return time.Since(start).Milliseconds(), nil
}

func minDuration(a, b time.Duration) time.Duration {
	if a > 0 && a < b {
		return a
	}
	return b
}
