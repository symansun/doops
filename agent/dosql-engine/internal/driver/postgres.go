package driver

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/user/doops/dosql-engine/internal/cred"
)

type postgresEngine struct {
	db      *sql.DB
	dbName  string
	timeout time.Duration
}

func openPostgres(ctx context.Context, target *cred.Target, effectiveDB string, timeout time.Duration) (Engine, error) {
	u := &url.URL{
		Scheme: "postgres",
		Host:   fmt.Sprintf("%s:%d", target.Host, target.Port),
		Path:   "/" + effectiveDB,
	}
	if target.User != "" {
		if target.Password != "" {
			u.User = url.UserPassword(target.User, target.Password)
		} else {
			u.User = url.User(target.User)
		}
	}
	q := url.Values{}
	q.Set("connect_timeout", fmt.Sprintf("%d", max(5, int(minDuration(timeout, 15*time.Second).Seconds()))))
	ssl := strings.ToLower(strings.TrimSpace(target.SSLMode))
	switch ssl {
	case "", "prefer", "preferred":
		q.Set("sslmode", "prefer")
	case "false", "disable", "disabled":
		q.Set("sslmode", "disable")
	case "true", "require", "required":
		q.Set("sslmode", "require")
	default:
		q.Set("sslmode", ssl)
	}
	u.RawQuery = q.Encode()

	db, err := sql.Open("pgx", u.String())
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
	return &postgresEngine{db: db, dbName: effectiveDB, timeout: timeout}, nil
}

func (p *postgresEngine) Close() error {
	return p.db.Close()
}

func (p *postgresEngine) Ping(ctx context.Context) (PingInfo, error) {
	start := time.Now()
	var version, currentDB string
	if err := p.db.QueryRowContext(ctx, "SELECT version(), current_database()").Scan(&version, &currentDB); err != nil {
		return PingInfo{}, err
	}
	var activeConn int64
	_ = p.db.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity").Scan(&activeConn)
	return PingInfo{
		Version:    version,
		CurrentDB:  currentDB,
		LatencyMs:  time.Since(start).Milliseconds(),
		ActiveConn: activeConn,
	}, nil
}

func (p *postgresEngine) withReadOnlyTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ms := int64(p.timeout.Milliseconds())
	if ms > 0 {
		// SET LOCAL statement_timeout applies safely to the current transaction only.
		_, _ = tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", ms))
	}
	return fn(tx)
}

func (p *postgresEngine) Query(ctx context.Context, sqlText string, maxRows int) (QueryResult, error) {
	start := time.Now()
	var out QueryResult
	out.Engine = "postgres"
	out.Database = p.dbName
	out.ReadOnlyEnforced = true
	out.Rows = [][]any{}

	err := p.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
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

func (p *postgresEngine) Explore(ctx context.Context, opts ExploreOptions) (ExploreResult, error) {
	start := time.Now()
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 200
	}
	res := ExploreResult{
		Engine:           "postgres",
		Database:         p.dbName,
		ReadOnlyEnforced: true,
		Tables:           []TableInfo{},
	}

	err := p.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		if dbRows, err := tx.QueryContext(ctx,
			`SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname`); err == nil {
			defer dbRows.Close()
			for dbRows.Next() {
				var name string
				if dbRows.Scan(&name) == nil && !cred.IsSystemOrDefaultDatabase("postgres", name) {
					res.Databases = append(res.Databases, name)
				}
			}
			sort.Strings(res.Databases)
		}

		q := `SELECT n.nspname, c.relname, COALESCE(obj_description(c.oid, 'pg_class'), ''), GREATEST(COALESCE(c.reltuples::bigint, 0), 0)
		      FROM pg_class c
		      JOIN pg_namespace n ON n.oid = c.relnamespace
		      WHERE c.relkind IN ('r','p','v','m')
		        AND n.nspname NOT IN ('pg_catalog','information_schema','pg_toast')
		      ORDER BY n.nspname, c.relname`
		rows, err := tx.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()

		var all []TableInfo
		for rows.Next() {
			var ti TableInfo
			if err := rows.Scan(&ti.Schema, &ti.Name, &ti.Comment, &ti.RowsEst); err != nil {
				return err
			}
			ti.Database = p.dbName
			ti.Score = scoreKeywordMatch(opts.Keywords, ti.Name, ti.Comment, ti.Schema)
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

func (p *postgresEngine) Execute(ctx context.Context, stmts []string) (ExecResult, error) {
	start := time.Now()
	res := ExecResult{
		Engine:          "postgres",
		Database:        p.dbName,
		StatementsCount: len(stmts),
		Results:         make([]StatementExecResult, 0, len(stmts)),
	}
	tx, err := p.db.BeginTx(ctx, nil)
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

func (p *postgresEngine) ListTables(ctx context.Context) ([]string, error) {
	var tables []string
	err := p.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT table_name FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema') ORDER BY table_name`)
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
func (p *postgresEngine) LedgerState(ctx context.Context) (bool, map[string]string, error) {
	applied := make(map[string]string)
	exists := false
	err := p.withReadOnlyTx(ctx, func(tx *sql.Tx) error {
		var cnt int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = '_dosql_schema_migrations'`).Scan(&cnt); err != nil {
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

func (p *postgresEngine) ApplyMigration(ctx context.Context, version, checksum string, stmts []string) (int64, error) {
	start := time.Now()
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	initSQL := `CREATE TABLE IF NOT EXISTS _dosql_schema_migrations (
		version VARCHAR(255) PRIMARY KEY,
		checksum VARCHAR(64) NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`
	if _, err := tx.ExecContext(ctx, initSQL); err != nil {
		return time.Since(start).Milliseconds(), fmt.Errorf("init_ledger_failed: %w", err)
	}
	for i, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return time.Since(start).Milliseconds(), fmt.Errorf("statement[%d]: %w", i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO _dosql_schema_migrations (version, checksum) VALUES ($1, $2)`,
		version, checksum); err != nil {
		return time.Since(start).Milliseconds(), fmt.Errorf("record_ledger_failed: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return time.Since(start).Milliseconds(), err
	}
	committed = true
	return time.Since(start).Milliseconds(), nil
}
