package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/user/doops/dosql-engine/internal/dialect"
)

// Options controls SQL/MongoDB policy checks.
type Options struct {
	Engine           string
	ReadOnly         bool
	AllowDestructive bool
	AllowUnsafeDML   bool
}

var readOnlyLeading = map[string]bool{
	"SELECT":   true,
	"SHOW":     true,
	"DESCRIBE": true,
	"DESC":     true,
	"EXPLAIN":  true,
	"WITH":     true,
	"VALUES":   true,
	"TABLE":    true,
}

var writeKeywordsForbiddenInReadOnly = map[string]bool{
	"INSERT":     true,
	"UPDATE":     true,
	"DELETE":     true,
	"MERGE":      true,
	"REPLACE":    true,
	"UPSERT":     true,
	"CREATE":     true,
	"ALTER":      true,
	"DROP":       true,
	"TRUNCATE":   true,
	"RENAME":     true,
	"GRANT":      true,
	"REVOKE":     true,
	"CALL":       true,
	"DO":         true,
	"EXEC":       true,
	"EXECUTE":    true,
	"PREPARE":    true,
	"DEALLOCATE": true,
	"SET":        true,
	"LOCK":       true,
	"UNLOCK":     true,
	"COPY":       true,
	"LOAD":       true,
	"VACUUM":     true,
	"ANALYZE":    true,
	"REINDEX":    true,
	"CLUSTER":    true,
	"COMMENT":    true,
	"SECURITY":   true,
	"BEGIN":      true,
	"COMMIT":     true,
	"ROLLBACK":   true,
	"SAVEPOINT":  true,
	"FLUSH":      true,
	"RESET":      true,
	"KILL":       true,
	"SHUTDOWN":   true,
	"INSTALL":    true,
	"UNINSTALL":  true,
	"HANDLER":    true,
	"IMPORT":     true,
}

// ValidateSQL parses and checks SQL statements against DoSql safety guardrails.
func ValidateSQL(sql string, opts Options) ([]dialect.Statement, error) {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return nil, errors.New("policy_denied: empty SQL input")
	}
	stmts := dialect.SplitStatements(trimmed, opts.Engine)
	if len(stmts) == 0 {
		return nil, errors.New("policy_denied: no executable SQL statements found")
	}
	if opts.ReadOnly && len(stmts) > 1 {
		return nil, fmt.Errorf("policy_denied: read-only mode forbids stacked multi-statements (%d statements)", len(stmts))
	}

	for idx, stmt := range stmts {
		if err := validateSingleStatement(stmt, opts); err != nil {
			return nil, fmt.Errorf("statement[%d]: %w", idx+1, err)
		}
	}
	return stmts, nil
}

func validateSingleStatement(stmt dialect.Statement, opts Options) error {
	words := wordTokens(stmt.Tokens)
	if len(words) == 0 {
		return errors.New("policy_denied: empty SQL statement")
	}
	first := words[0]

	// Always forbid filesystem / OS command escape clauses in both read and write modes.
	if err := checkForbiddenEscapes(words); err != nil {
		return err
	}

	if opts.ReadOnly {
		if !readOnlyLeading[first] {
			return fmt.Errorf("policy_denied: statement starting with %q is forbidden in read-only mode", first)
		}
		// Reject any write/DDL/admin keyword anywhere in the statement (catches
		// PostgreSQL writable CTEs `WITH d AS (DELETE ... RETURNING *) SELECT ...`,
		// EXPLAIN ANALYZE DELETE ..., and MySQL executable comment injections).
		for i, w := range words {
			if i == 0 && w == "EXPLAIN" {
				continue
			}
			if writeKeywordsForbiddenInReadOnly[w] {
				return fmt.Errorf("policy_denied: keyword %q is forbidden in read-only mode", w)
			}
		}
		// Reject locking reads (FOR UPDATE / FOR SHARE / LOCK IN SHARE MODE).
		for i := 0; i < len(words)-1; i++ {
			if words[i] == "FOR" && (words[i+1] == "UPDATE" || words[i+1] == "SHARE" || words[i+1] == "NO") {
				return errors.New("policy_denied: locking read clause (FOR UPDATE/SHARE) is forbidden in read-only mode")
			}
		}
		// Reject SELECT ... INTO <table/var> which creates tables or mutates session vars.
		if hasSelectInto(words) {
			return errors.New("policy_denied: SELECT ... INTO is forbidden in read-only mode")
		}
		return nil
	}

	// Write mode guardrails.
	if !opts.AllowDestructive {
		if first == "DROP" || first == "TRUNCATE" {
			return fmt.Errorf("policy_denied: destructive statement %q requires --allow-destructive", first)
		}
		for _, w := range words {
			if w == "DROP" || w == "TRUNCATE" {
				// Allow ALTER TABLE ... DROP COLUMN only if explicitly allowed? Keep strict:
				// any DROP/TRUNCATE requires --allow-destructive.
				return fmt.Errorf("policy_denied: destructive keyword %q requires --allow-destructive", w)
			}
		}
	}

	if !opts.AllowUnsafeDML {
		if err := checkScopedDMLWhere(stmt.Tokens); err != nil {
			return err
		}
	}

	return nil
}

// checkScopedDMLWhere guarantees that every UPDATE or DELETE (both top-level
// and nested inside writable CTEs) carries a WHERE clause at its own
// parenthesis scope, so an outer SELECT ... WHERE cannot mask an unscoped CTE
// DELETE/UPDATE and string literals like 'WHERE' are ignored.
func checkScopedDMLWhere(tokens []dialect.Token) error {
	depth := 0
	for i, tok := range tokens {
		if tok.Kind == dialect.TokenSymbol {
			if tok.Value == "(" {
				depth++
			} else if tok.Value == ")" && depth > 0 {
				depth--
			}
			continue
		}
		if tok.Kind != dialect.TokenWord {
			continue
		}
		if tok.Upper != "DELETE" && tok.Upper != "UPDATE" {
			continue
		}
		// Ignore `ON DELETE` / `ON UPDATE` foreign-key clauses inside DDL.
		if i > 0 && tokens[i-1].Kind == dialect.TokenWord && tokens[i-1].Upper == "ON" {
			continue
		}
		// Ignore `FOR UPDATE` locking reads.
		if i > 0 && tokens[i-1].Kind == dialect.TokenWord && tokens[i-1].Upper == "FOR" {
			continue
		}
		// Scan forward within the same parenthesis scope for WHERE.
		subDepth := depth
		hasWhere := false
		for j := i + 1; j < len(tokens); j++ {
			t := tokens[j]
			if t.Kind == dialect.TokenSymbol {
				if t.Value == "(" {
					subDepth++
				} else if t.Value == ")" {
					if subDepth == depth {
						break
					}
					subDepth--
				}
				continue
			}
			if subDepth == depth && t.Kind == dialect.TokenWord && t.Upper == "WHERE" {
				hasWhere = true
				break
			}
		}
		if !hasWhere {
			return fmt.Errorf("policy_denied: %s without WHERE clause requires --allow-unsafe-dml", tok.Upper)
		}
	}
	return nil
}

func checkForbiddenEscapes(words []string) error {
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w == "LOAD_FILE" {
			return errors.New("policy_denied: LOAD_FILE() is forbidden")
		}
		if w == "INTO" && i+1 < len(words) && (words[i+1] == "OUTFILE" || words[i+1] == "DUMPFILE") {
			return fmt.Errorf("policy_denied: INTO %s is forbidden", words[i+1])
		}
		if w == "LOAD" && i+1 < len(words) && (words[i+1] == "DATA" || words[i+1] == "XML") {
			return fmt.Errorf("policy_denied: LOAD %s is forbidden", words[i+1])
		}
		if w == "COPY" {
			for j := i + 1; j < len(words); j++ {
				if words[j] == "PROGRAM" {
					return errors.New("policy_denied: COPY ... PROGRAM is forbidden")
				}
			}
		}
	}
	return nil
}

func hasSelectInto(words []string) bool {
	if len(words) == 0 {
		return false
	}
	for i, w := range words {
		if w == "INTO" {
			// Ignore column/table alias? "INTO" is a reserved keyword in SQL.
			if i > 0 {
				return true
			}
		}
	}
	return false
}

func wordTokens(tokens []dialect.Token) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if tok.Kind == dialect.TokenWord {
			out = append(out, tok.Upper)
		}
	}
	return out
}

// MongoCommand is the structured zero-eval command specification for MongoDB.
type MongoCommand struct {
	Op         string           `json:"op"`
	Collection string           `json:"collection,omitempty"`
	Filter     map[string]any   `json:"filter,omitempty"`
	Projection map[string]any   `json:"projection,omitempty"`
	Sort       map[string]any   `json:"sort,omitempty"`
	Limit      int64            `json:"limit,omitempty"`
	Pipeline   []map[string]any `json:"pipeline,omitempty"`
	Document   map[string]any   `json:"document,omitempty"`
	Update     map[string]any   `json:"update,omitempty"`
}

var mongoReadOps = map[string]bool{
	"listDatabases":   true,
	"listCollections": true,
	"find":            true,
	"count":           true,
	"aggregate":       true,
	"collStats":       true,
	"serverStatus":    true,
}

var mongoWriteOps = map[string]bool{
	"insertOne":  true,
	"updateOne":  true,
	"updateMany": true,
	"deleteOne":  true,
	"deleteMany": true,
}

// ParseAndValidateMongo parses a structured JSON MongoDB command and enforces
// read-only / destructive / unsafe-DML policies with zero JS eval.
func ParseAndValidateMongo(raw string, opts Options) (MongoCommand, error) {
	var cmd MongoCommand
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cmd); err != nil {
		return MongoCommand{}, fmt.Errorf("policy_denied: mongodb query must be a structured JSON command (e.g. {\"op\":\"find\",\"collection\":\"users\",\"filter\":{}}): %v", err)
	}
	cmd.Op = strings.TrimSpace(cmd.Op)
	cmd.Collection = strings.TrimSpace(cmd.Collection)

	if opts.ReadOnly {
		if !mongoReadOps[cmd.Op] {
			return MongoCommand{}, fmt.Errorf("policy_denied: mongodb op %q is forbidden in read-only mode", cmd.Op)
		}
		if cmd.Op == "aggregate" {
			for _, stage := range cmd.Pipeline {
				for k := range stage {
					if k == "$out" || k == "$merge" {
						return MongoCommand{}, fmt.Errorf("policy_denied: aggregate stage %q is forbidden in read-only mode", k)
					}
				}
			}
		}
	} else {
		if !mongoReadOps[cmd.Op] && !mongoWriteOps[cmd.Op] {
			return MongoCommand{}, fmt.Errorf("policy_denied: unsupported mongodb op %q", cmd.Op)
		}
		if (cmd.Op == "deleteMany" || cmd.Op == "updateMany") && len(cmd.Filter) == 0 && !opts.AllowUnsafeDML {
			return MongoCommand{}, fmt.Errorf("policy_denied: %s with empty filter requires --allow-unsafe-dml", cmd.Op)
		}
	}

	switch cmd.Op {
	case "find", "count", "aggregate", "collStats", "insertOne", "updateOne", "updateMany", "deleteOne", "deleteMany":
		if cmd.Collection == "" {
			return MongoCommand{}, fmt.Errorf("policy_denied: mongodb op %q requires collection", cmd.Op)
		}
	}
	return cmd, nil
}
