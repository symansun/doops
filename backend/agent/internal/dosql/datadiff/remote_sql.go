package datadiff

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/user/doops/agent/internal/dosql/inspect"
	"github.com/user/doops/dosqlir"
)

const (
	maxKeyDigestsPerCall = 50000
	maxKeysPerFetchCall  = 500
)

var (
	safeIdentRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,127}$`)
	unsafeWhereRe    = regexp.MustCompile(`(?i)(;|--|\*/|/\*|\b(insert|update|delete|drop|alter|create|truncate|grant|revoke|exec|execute|call|union|into\s+outfile|load_file)\b)`)
	hexPrefixCheckRe = regexp.MustCompile(`^[0-9a-f]{1,8}$`)
)

// ValidateIdent enforces strict SQL identifier syntax to prevent injection in
// dynamically quoted table and column names.
func ValidateIdent(name string) error {
	if !safeIdentRe.MatchString(strings.TrimSpace(name)) {
		return fmt.Errorf("dosql_datadiff_invalid_ident: invalid SQL identifier %q", name)
	}
	return nil
}

// ValidateWherePredicate rejects multi-statement, comment, or mutating SQL in
// optional user-supplied row filter predicates.
func ValidateWherePredicate(where string) error {
	w := strings.TrimSpace(where)
	if w == "" {
		return nil
	}
	if len(w) > 500 || unsafeWhereRe.MatchString(w) {
		return fmt.Errorf("dosql_datadiff_invalid_where: unsafe or unsupported WHERE predicate")
	}
	return nil
}

// SQLChunkReader implements dosqlir.DataChunkReader against a local *sql.DB
// (MySQL, PostgreSQL, or SQLite). Agents run one SQLChunkReader per target so
// Gateway can coordinate distributed cross-target diffs with zero DB-to-DB network access.
type SQLChunkReader struct {
	DB       *sql.DB
	Engine   string
	Database string
}

func (r *SQLChunkReader) Probe(ctx context.Context, req dosqlir.DataProbeRequest) (*dosqlir.DataProbeResult, error) {
	if err := ValidateIdent(req.Table); err != nil {
		return nil, err
	}
	if err := ValidateWherePredicate(req.Where); err != nil {
		return nil, err
	}
	if len(req.KeyColumns) == 0 {
		return nil, fmt.Errorf("dosql_datadiff_invalid: key_columns is required")
	}
	for _, k := range req.KeyColumns {
		if err := ValidateIdent(k); err != nil {
			return nil, err
		}
	}

	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	allCols, colTypes, err := r.discoverTableColumns(ctx, eng, req.Table)
	if err != nil {
		return nil, err
	}

	ignoreSet := map[string]bool{}
	for _, c := range req.IgnoreColumns {
		ignoreSet[strings.TrimSpace(c)] = true
	}
	keySet := map[string]bool{}
	for _, k := range req.KeyColumns {
		keySet[k] = true
		delete(ignoreSet, k) // Never ignore a key column.
	}

	requested := req.Columns
	if len(requested) == 0 {
		requested = allCols
	}
	var effective, redacted []string
	seen := map[string]bool{}
	for _, c := range requested {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] || ignoreSet[c] {
			continue
		}
		if err := ValidateIdent(c); err != nil {
			return nil, err
		}
		seen[c] = true
		effective = append(effective, c)
		if dosqlir.IsSensitiveColumnName(c) {
			redacted = append(redacted, c)
		}
	}
	// Ensure all key columns are included in effective columns.
	for _, k := range req.KeyColumns {
		if !seen[k] {
			effective = append([]string{k}, effective...)
			seen[k] = true
		}
	}

	whereClause := ""
	if w := strings.TrimSpace(req.Where); w != "" {
		whereClause = " WHERE (" + w + ")"
	}
	var rowCount int64
	cntQuery := fmt.Sprintf("SELECT COUNT(*) FROM %s%s", quoteID(eng, req.Table), whereClause)
	if err := r.DB.QueryRowContext(ctx, cntQuery).Scan(&rowCount); err != nil {
		return nil, err
	}

	keyKind := "string"
	var minInt, maxInt *int64
	if len(req.KeyColumns) > 1 {
		keyKind = "composite"
	} else if len(req.KeyColumns) == 1 {
		kt := strings.ToLower(colTypes[req.KeyColumns[0]])
		if isIntegerColumnType(kt) {
			keyKind = "int"
			if rowCount > 0 {
				q := fmt.Sprintf("SELECT MIN(%s), MAX(%s) FROM %s%s",
					quoteID(eng, req.KeyColumns[0]), quoteID(eng, req.KeyColumns[0]), quoteID(eng, req.Table), whereClause)
				var lo, hi sql.NullInt64
				if err := r.DB.QueryRowContext(ctx, q).Scan(&lo, &hi); err == nil && lo.Valid && hi.Valid {
					v1, v2 := lo.Int64, hi.Int64
					minInt, maxInt = &v1, &v2
				} else {
					keyKind = "string"
				}
			}
		}
	}

	return &dosqlir.DataProbeResult{
		Engine:          eng,
		Table:           req.Table,
		RowCount:        rowCount,
		KeyKind:         keyKind,
		MinIntKey:       minInt,
		MaxIntKey:       maxInt,
		EffectiveCols:   effective,
		RedactedColumns: redacted,
	}, nil
}

func (r *SQLChunkReader) ChunkChecksums(ctx context.Context, req dosqlir.DataChunkChecksumsRequest) ([]dosqlir.ChunkChecksum, error) {
	if err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where); err != nil {
		return nil, err
	}
	if len(req.Chunks) == 0 || len(req.Chunks) > 64 {
		return nil, fmt.Errorf("dosql_datadiff_invalid: chunks must contain 1..64 entries")
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	out := make([]dosqlir.ChunkChecksum, 0, len(req.Chunks))
	for _, ch := range req.Chunks {
		cs, err := r.computeOneChunkChecksum(ctx, eng, req.Table, req.KeyColumns, req.Columns, req.Where, ch)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, nil
}

func (r *SQLChunkReader) computeOneChunkChecksum(ctx context.Context, eng, table string, keyCols, cols []string, where string, ch dosqlir.ChunkSpec) (dosqlir.ChunkChecksum, error) {
	chunkPred, args, err := buildChunkPredicate(eng, keyCols, ch, 1)
	if err != nil {
		return dosqlir.ChunkChecksum{}, err
	}
	fullWhere := combineWhere(where, chunkPred)

	switch eng {
	case "mysql":
		// Use JSON_ARRAY(...) to prevent delimiter collision when values contain '#'.
		// Combine COUNT(*) + BIT_XOR(hi64) + SUM(lo32) to prevent even-duplicate XOR cancellation.
		rowExpr := buildMySQLRowDigestExpr(cols)
		q := fmt.Sprintf(
			"SELECT COUNT(*), "+
				"COALESCE(BIT_XOR(CAST(CONV(SUBSTRING(%s, 1, 16), 16, 10) AS UNSIGNED)), 0), "+
				"COALESCE(CAST(SUM(CAST(CONV(SUBSTRING(%s, 17, 8), 16, 10) AS UNSIGNED)) AS CHAR), '0') "+
				"FROM %s%s",
			rowExpr, rowExpr, quoteID(eng, table), fullWhere,
		)
		var cnt int64
		var xorHash, sumHash string
		if err := r.DB.QueryRowContext(ctx, q, args...).Scan(&cnt, &xorHash, &sumHash); err != nil {
			return dosqlir.ChunkChecksum{}, err
		}
		return dosqlir.ChunkChecksum{ID: ch.ID, Count: cnt, XorHash: xorHash, SumHash: sumHash}, nil

	case "postgres":
		rowExpr := buildPostgresRowDigestExpr(cols)
		q := fmt.Sprintf(
			"SELECT COUNT(*), "+
				"COALESCE(BIT_XOR(('x' || substr(%s, 1, 16))::bit(64)::bigint), 0)::text, "+
				"COALESCE(SUM(('x' || substr(%s, 17, 8))::bit(32)::bigint), 0)::text "+
				"FROM %s%s",
			rowExpr, rowExpr, quoteID(eng, table), fullWhere,
		)
		var cnt int64
		var xorHash, sumHash string
		if err := r.DB.QueryRowContext(ctx, q, args...).Scan(&cnt, &xorHash, &sumHash); err != nil {
			return dosqlir.ChunkChecksum{}, err
		}
		return dosqlir.ChunkChecksum{ID: ch.ID, Count: cnt, XorHash: xorHash, SumHash: sumHash}, nil

	default:
		// Generic fallback (e.g., SQLite in local unit tests): hash rows in Go cleanly.
		digests, err := r.KeyDigests(ctx, dosqlir.DataKeyDigestsRequest{
			Table: table, KeyColumns: keyCols, Columns: cols, Where: where, Chunk: &ch,
		})
		if err != nil {
			return dosqlir.ChunkChecksum{}, err
		}
		var xorVal, sumVal uint64
		for _, d := range digests {
			v, _ := strconv.ParseUint(d.RowHash[:min(16, len(d.RowHash))], 16, 64)
			xorVal ^= v
			sumVal += v
		}
		return dosqlir.ChunkChecksum{
			ID:      ch.ID,
			Count:   int64(len(digests)),
			XorHash: fmt.Sprintf("%016x", xorVal),
			SumHash: fmt.Sprintf("%016x", sumVal),
		}, nil
	}
}

func (r *SQLChunkReader) KeyDigests(ctx context.Context, req dosqlir.DataKeyDigestsRequest) ([]dosqlir.KeyDigest, error) {
	if err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where); err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 || limit > maxKeyDigestsPerCall {
		limit = maxKeyDigestsPerCall
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))

	var chunkPred string
	var args []interface{}
	if req.Chunk != nil {
		var err error
		chunkPred, args, err = buildChunkPredicate(eng, req.KeyColumns, *req.Chunk, 1)
		if err != nil {
			return nil, err
		}
	}
	fullWhere := combineWhere(req.Where, chunkPred)

	if eng == "mysql" || eng == "postgres" {
		selectCols := make([]string, 0, len(req.KeyColumns)+1)
		for _, k := range req.KeyColumns {
			selectCols = append(selectCols, quoteID(eng, k))
		}
		orderCols := append([]string{}, selectCols...)
		if eng == "mysql" {
			selectCols = append(selectCols, buildMySQLRowDigestExpr(req.Columns))
		} else {
			selectCols = append(selectCols, buildPostgresRowDigestExpr(req.Columns))
		}
		q := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d",
			strings.Join(selectCols, ", "), quoteID(eng, req.Table), fullWhere, strings.Join(orderCols, ", "), limit)
		rows, err := r.DB.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []dosqlir.KeyDigest
		for rows.Next() {
			raw := make([]interface{}, len(req.KeyColumns)+1)
			ptrs := make([]interface{}, len(raw))
			for i := range raw {
				ptrs[i] = &raw[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, err
			}
			kv := make(map[string]string, len(req.KeyColumns))
			for i, k := range req.KeyColumns {
				kv[k] = cellString(raw[i])
			}
			rowHash := cellString(raw[len(req.KeyColumns)])
			out = append(out, dosqlir.KeyDigest{
				Key:       dosqlir.EncodeCompositeKey(req.KeyColumns, kv),
				KeyValues: kv,
				RowHash:   rowHash,
			})
		}
		return out, rows.Err()
	}

	// Generic SQLite fallback: fetch columns and hash in Go.
	allCols := uniqueMerge(req.KeyColumns, req.Columns)
	qCols := make([]string, len(allCols))
	for i, c := range allCols {
		qCols[i] = quoteID(eng, c)
	}
	orderCols := make([]string, len(req.KeyColumns))
	for i, k := range req.KeyColumns {
		orderCols[i] = quoteID(eng, k)
	}
	q := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d",
		strings.Join(qCols, ", "), quoteID(eng, req.Table), fullWhere, strings.Join(orderCols, ", "), limit)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dosqlir.KeyDigest
	for rows.Next() {
		raw := make([]interface{}, len(allCols))
		ptrs := make([]interface{}, len(raw))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		vals := make(map[string]string, len(allCols))
		for i, c := range allCols {
			vals[c] = cellString(raw[i])
		}
		kv := make(map[string]string, len(req.KeyColumns))
		for _, k := range req.KeyColumns {
			kv[k] = vals[k]
		}
		// Match hash-prefix filter in Go on SQLite.
		if req.Chunk != nil && req.Chunk.Kind == "hash_prefix" {
			kh := sha256.Sum256([]byte(dosqlir.EncodeCompositeKey(req.KeyColumns, kv)))
			if !strings.HasPrefix(hex.EncodeToString(kh[:]), req.Chunk.HashPrefix) {
				continue
			}
		}
		arr := make([]string, len(req.Columns))
		for i, c := range req.Columns {
			arr[i] = vals[c]
		}
		encoded, _ := json.Marshal(arr)
		sum := sha256.Sum256(encoded)
		out = append(out, dosqlir.KeyDigest{
			Key:       dosqlir.EncodeCompositeKey(req.KeyColumns, kv),
			KeyValues: kv,
			RowHash:   hex.EncodeToString(sum[:16]),
		})
	}
	return out, rows.Err()
}

func (r *SQLChunkReader) FetchRowsByKeys(ctx context.Context, req dosqlir.DataFetchRowsRequest) ([]dosqlir.KeyedRow, error) {
	if err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where); err != nil {
		return nil, err
	}
	if len(req.Keys) == 0 {
		return nil, nil
	}
	if len(req.Keys) > maxKeysPerFetchCall {
		return nil, fmt.Errorf("dosql_datadiff_too_many_keys: requested %d keys (max %d)", len(req.Keys), maxKeysPerFetchCall)
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	allCols := uniqueMerge(req.KeyColumns, req.Columns)
	qCols := make([]string, len(allCols))
	for i, c := range allCols {
		qCols[i] = quoteID(eng, c)
	}

	var orPreds []string
	var args []interface{}
	argIdx := 1
	for _, kv := range req.Keys {
		andPreds := make([]string, len(req.KeyColumns))
		for i, k := range req.KeyColumns {
			ph := "?"
			if eng == "postgres" {
				ph = fmt.Sprintf("$%d", argIdx)
			}
			argIdx++
			if eng == "postgres" {
				andPreds[i] = fmt.Sprintf("CAST(%s AS TEXT) = %s", quoteID(eng, k), ph)
			} else {
				andPreds[i] = fmt.Sprintf("%s = %s", quoteID(eng, k), ph)
			}
			args = append(args, kv[k])
		}
		orPreds = append(orPreds, "("+strings.Join(andPreds, " AND ")+")")
	}
	keyPred := "(" + strings.Join(orPreds, " OR ") + ")"
	fullWhere := combineWhere(req.Where, keyPred)

	q := fmt.Sprintf("SELECT %s FROM %s%s", strings.Join(qCols, ", "), quoteID(eng, req.Table), fullWhere)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []dosqlir.KeyedRow
	for rows.Next() {
		raw := make([]interface{}, len(allCols))
		ptrs := make([]interface{}, len(raw))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		kv := make(map[string]string, len(req.KeyColumns))
		vals := make(map[string]string, len(req.Columns))
		rawMap := make(map[string]string, len(allCols))
		for i, c := range allCols {
			rawMap[c] = cellString(raw[i])
		}
		for _, k := range req.KeyColumns {
			kv[k] = rawMap[k]
		}
		for _, c := range req.Columns {
			if dosqlir.IsSensitiveColumnName(c) {
				vals[c] = dosqlir.RedactedPlaceholder
			} else {
				vals[c] = rawMap[c]
			}
		}
		out = append(out, dosqlir.KeyedRow{
			Key:       dosqlir.EncodeCompositeKey(req.KeyColumns, kv),
			KeyValues: kv,
			Values:    vals,
		})
	}
	return out, rows.Err()
}

func (r *SQLChunkReader) validateCommon(table string, keyCols, cols []string, where string) error {
	if err := ValidateIdent(table); err != nil {
		return err
	}
	if err := ValidateWherePredicate(where); err != nil {
		return err
	}
	if len(keyCols) == 0 || len(cols) == 0 {
		return fmt.Errorf("dosql_datadiff_invalid: key_columns and columns are required")
	}
	for _, k := range keyCols {
		if err := ValidateIdent(k); err != nil {
			return err
		}
	}
	for _, c := range cols {
		if err := ValidateIdent(c); err != nil {
			return err
		}
	}
	return nil
}

func (r *SQLChunkReader) discoverTableColumns(ctx context.Context, eng, table string) ([]string, map[string]string, error) {
	types := map[string]string{}
	if eng == "mysql" || eng == "postgres" {
		ir, err := inspect.InspectSQL(ctx, r.DB, eng, r.Database, inspect.Options{Tables: []string{table}})
		if err != nil {
			return nil, nil, err
		}
		if len(ir.Tables) == 0 {
			return nil, nil, fmt.Errorf("dosql_datadiff_table_not_found: table %q not found in %s", table, r.Database)
		}
		cols := make([]string, 0, len(ir.Tables[0].Columns))
		for _, c := range ir.Tables[0].Columns {
			cols = append(cols, c.Name)
			types[c.Name] = c.Type
		}
		return cols, types, nil
	}
	// SQLite fallback (PRAGMA table_info)
	rows, err := r.DB.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", quoteID(eng, table)))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, nil, err
		}
		cols = append(cols, name)
		types[name] = ctype
	}
	if len(cols) == 0 {
		return nil, nil, fmt.Errorf("dosql_datadiff_table_not_found: table %q not found", table)
	}
	return cols, types, rows.Err()
}

func buildMySQLRowDigestExpr(cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = fmt.Sprintf("IFNULL(CAST(%s AS CHAR), '__DOSQL_NULL__')", quoteID("mysql", c))
	}
	return fmt.Sprintf("MD5(CAST(JSON_ARRAY(%s) AS CHAR))", strings.Join(parts, ", "))
}

func buildPostgresRowDigestExpr(cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '__DOSQL_NULL__')", quoteID("postgres", c))
	}
	return fmt.Sprintf("md5(json_build_array(%s)::text)", strings.Join(parts, ", "))
}

func buildChunkPredicate(eng string, keyCols []string, ch dosqlir.ChunkSpec, argOffset int) (string, []interface{}, error) {
	switch ch.Kind {
	case "int_range":
		if len(keyCols) != 1 {
			return "", nil, fmt.Errorf("dosql_datadiff_invalid_chunk: int_range requires single key column")
		}
		p1, p2 := "?", "?"
		if eng == "postgres" {
			p1 = fmt.Sprintf("$%d", argOffset)
			p2 = fmt.Sprintf("$%d", argOffset+1)
		}
		col := quoteID(eng, keyCols[0])
		return fmt.Sprintf("%s >= %s AND %s < %s", col, p1, col, p2), []interface{}{ch.LowInt, ch.HighInt}, nil

	case "hash_prefix":
		if !hexPrefixCheckRe.MatchString(ch.HashPrefix) {
			return "", nil, fmt.Errorf("dosql_datadiff_invalid_chunk: invalid hash prefix %q", ch.HashPrefix)
		}
		if eng == "mysql" {
			keyExpr := buildMySQLKeyHashExpr(keyCols)
			return fmt.Sprintf("SUBSTRING(%s, 1, %d) = ?", keyExpr, len(ch.HashPrefix)), []interface{}{ch.HashPrefix}, nil
		}
		if eng == "postgres" {
			keyExpr := buildPostgresKeyHashExpr(keyCols)
			return fmt.Sprintf("substr(%s, 1, %d) = $%d", keyExpr, len(ch.HashPrefix), argOffset), []interface{}{ch.HashPrefix}, nil
		}
		// SQLite filters hash_prefix in Go.
		return "", nil, nil
	default:
		return "", nil, fmt.Errorf("dosql_datadiff_invalid_chunk: unsupported chunk kind %q", ch.Kind)
	}
}

func buildMySQLKeyHashExpr(keyCols []string) string {
	parts := make([]string, len(keyCols))
	for i, k := range keyCols {
		parts[i] = fmt.Sprintf("IFNULL(CAST(%s AS CHAR), '__DOSQL_NULL__')", quoteID("mysql", k))
	}
	return fmt.Sprintf("MD5(CAST(JSON_ARRAY(%s) AS CHAR))", strings.Join(parts, ", "))
}

func buildPostgresKeyHashExpr(keyCols []string) string {
	parts := make([]string, len(keyCols))
	for i, k := range keyCols {
		parts[i] = fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '__DOSQL_NULL__')", quoteID("postgres", k))
	}
	return fmt.Sprintf("md5(json_build_array(%s)::text)", strings.Join(parts, ", "))
}

func combineWhere(userWhere, chunkPred string) string {
	uw := strings.TrimSpace(userWhere)
	cp := strings.TrimSpace(chunkPred)
	switch {
	case uw != "" && cp != "":
		return " WHERE (" + uw + ") AND (" + cp + ")"
	case uw != "":
		return " WHERE (" + uw + ")"
	case cp != "":
		return " WHERE (" + cp + ")"
	default:
		return ""
	}
}

func isIntegerColumnType(t string) bool {
	t = strings.ToLower(strings.TrimSpace(t))
	for _, prefix := range []string{"tinyint", "smallint", "mediumint", "int", "integer", "bigint", "serial", "bigserial", "smallserial"} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func uniqueMerge(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}
