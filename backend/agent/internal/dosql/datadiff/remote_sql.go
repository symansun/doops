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
	maxWhereClauseBytes  = 500
	maxWhereInItems      = 128
	identAllowedChars    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_$"
)

var (
	safeIdentRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,127}$`)
	hexPrefixCheckRe = regexp.MustCompile(`^[0-9a-f]{1,8}$`)
)

// ValidateIdent enforces strict SQL identifier syntax to prevent injection in
// dynamically quoted table and column names.
func ValidateIdent(name string) error {
	_, err := sanitizeIdent(name)
	return err
}

// sanitizeIdent validates and rebuilds a SQL identifier strictly from the
// static ASCII identifier alphabet so only provably safe identifier characters
// ever reach identifier quoting.
func sanitizeIdent(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if !safeIdentRe.MatchString(trimmed) {
		return "", fmt.Errorf("dosql_datadiff_invalid_ident: invalid SQL identifier %q", name)
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		idx := strings.IndexByte(identAllowedChars, trimmed[i])
		if idx < 0 {
			return "", fmt.Errorf("dosql_datadiff_invalid_ident: invalid SQL identifier %q", name)
		}
		b.WriteByte(identAllowedChars[idx])
	}
	return b.String(), nil
}

func sanitizeIdents(names []string) ([]string, error) {
	out := make([]string, len(names))
	for i, n := range names {
		clean, err := sanitizeIdent(n)
		if err != nil {
			return nil, err
		}
		out[i] = clean
	}
	return out, nil
}

// ValidateWherePredicate parses and validates an optional user-supplied row
// filter predicate, permitting only structured column-to-literal comparisons
// joined by AND/OR and rejecting subqueries, functions, comments, and multiple
// statements.
func ValidateWherePredicate(where string) error {
	_, _, err := compileSafeWherePredicate("mysql", where, 1)
	return err
}

type whereTokenKind int

const (
	wtEOF whereTokenKind = iota
	wtIdent
	wtString
	wtNumber
	wtOp
	wtLParen
	wtRParen
	wtComma
)

type whereToken struct {
	kind  whereTokenKind
	text  string
	value interface{}
}

func tokenizeWherePredicate(src string) ([]whereToken, error) {
	var tokens []whereToken
	i := 0
	for i < len(src) {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		// Reject SQL comments and statement terminators immediately.
		if c == ';' || (c == '-' && i+1 < len(src) && src[i+1] == '-') || (c == '/' && i+1 < len(src) && src[i+1] == '*') {
			return nil, fmt.Errorf("dosql_datadiff_invalid_where: unsafe or unsupported WHERE predicate")
		}
		switch c {
		case '(':
			tokens = append(tokens, whereToken{kind: wtLParen, text: "("})
			i++
		case ')':
			tokens = append(tokens, whereToken{kind: wtRParen, text: ")"})
			i++
		case ',':
			tokens = append(tokens, whereToken{kind: wtComma, text: ","})
			i++
		case '\'':
			i++
			var sb strings.Builder
			closed := false
			for i < len(src) {
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						sb.WriteByte('\'')
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				if src[i] == '\\' || src[i] == 0 {
					return nil, fmt.Errorf("dosql_datadiff_invalid_where: unsafe or unsupported WHERE predicate")
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("dosql_datadiff_invalid_where: unterminated string literal")
			}
			tokens = append(tokens, whereToken{kind: wtString, text: sb.String(), value: sb.String()})
		case '=', '!', '<', '>':
			if i+1 < len(src) {
				two := src[i : i+2]
				if two == "!=" || two == "<>" || two == "<=" || two == ">=" {
					tokens = append(tokens, whereToken{kind: wtOp, text: two})
					i += 2
					continue
				}
			}
			if c == '!' {
				return nil, fmt.Errorf("dosql_datadiff_invalid_where: unsafe operator")
			}
			tokens = append(tokens, whereToken{kind: wtOp, text: string(c)})
			i++
		default:
			if (c >= '0' && c <= '9') || (c == '-' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9') {
				start := i
				if c == '-' {
					i++
				}
				dots := 0
				for i < len(src) && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
					if src[i] == '.' {
						dots++
						if dots > 1 {
							return nil, fmt.Errorf("dosql_datadiff_invalid_where: invalid numeric literal")
						}
					}
					i++
				}
				numText := src[start:i]
				if dots == 0 {
					v, err := strconv.ParseInt(numText, 10, 64)
					if err != nil {
						return nil, fmt.Errorf("dosql_datadiff_invalid_where: invalid integer literal")
					}
					tokens = append(tokens, whereToken{kind: wtNumber, text: numText, value: v})
				} else {
					v, err := strconv.ParseFloat(numText, 64)
					if err != nil {
						return nil, fmt.Errorf("dosql_datadiff_invalid_where: invalid float literal")
					}
					tokens = append(tokens, whereToken{kind: wtNumber, text: numText, value: v})
				}
				continue
			}
			if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
				start := i
				for i < len(src) && strings.IndexByte(identAllowedChars, src[i]) >= 0 {
					i++
				}
				tokens = append(tokens, whereToken{kind: wtIdent, text: src[start:i]})
				continue
			}
			return nil, fmt.Errorf("dosql_datadiff_invalid_where: unsafe or unsupported WHERE predicate")
		}
	}
	tokens = append(tokens, whereToken{kind: wtEOF})
	return tokens, nil
}

type whereParser struct {
	eng    string
	tokens []whereToken
	pos    int
	argIdx int
	args   []interface{}
}

func (p *whereParser) peek() whereToken {
	if p.pos >= len(p.tokens) {
		return whereToken{kind: wtEOF}
	}
	return p.tokens[p.pos]
}

func (p *whereParser) next() whereToken {
	tok := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return tok
}

func (p *whereParser) placeholder(val interface{}) string {
	p.args = append(p.args, val)
	idx := p.argIdx
	p.argIdx++
	if p.eng == "postgres" {
		return fmt.Sprintf("$%d", idx)
	}
	return "?"
}

func (p *whereParser) parseOr() (string, error) {
	left, err := p.parseAnd()
	if err != nil {
		return "", err
	}
	for p.peek().kind == wtIdent && strings.EqualFold(p.peek().text, "OR") {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return "", err
		}
		left = "(" + left + " OR " + right + ")"
	}
	return left, nil
}

func (p *whereParser) parseAnd() (string, error) {
	left, err := p.parseAtom()
	if err != nil {
		return "", err
	}
	for p.peek().kind == wtIdent && strings.EqualFold(p.peek().text, "AND") {
		p.next()
		right, err := p.parseAtom()
		if err != nil {
			return "", err
		}
		left = "(" + left + " AND " + right + ")"
	}
	return left, nil
}

func (p *whereParser) parseLiteral() (interface{}, error) {
	tok := p.next()
	switch tok.kind {
	case wtString, wtNumber:
		return tok.value, nil
	case wtIdent:
		if strings.EqualFold(tok.text, "TRUE") {
			return true, nil
		}
		if strings.EqualFold(tok.text, "FALSE") {
			return false, nil
		}
	}
	return nil, fmt.Errorf("dosql_datadiff_invalid_where: expected literal value")
}

func (p *whereParser) parseAtom() (string, error) {
	if p.peek().kind == wtLParen {
		p.next()
		inner, err := p.parseOr()
		if err != nil {
			return "", err
		}
		if p.next().kind != wtRParen {
			return "", fmt.Errorf("dosql_datadiff_invalid_where: missing closing parenthesis")
		}
		return "(" + inner + ")", nil
	}
	colTok := p.next()
	if colTok.kind != wtIdent {
		return "", fmt.Errorf("dosql_datadiff_invalid_where: expected column identifier")
	}
	upperCol := strings.ToUpper(colTok.text)
	if upperCol == "AND" || upperCol == "OR" || upperCol == "NOT" || upperCol == "SELECT" || upperCol == "UNION" || upperCol == "EXISTS" {
		return "", fmt.Errorf("dosql_datadiff_invalid_where: disallowed keyword %q", colTok.text)
	}
	cleanCol, err := sanitizeIdent(colTok.text)
	if err != nil {
		return "", err
	}
	quotedCol := quoteID(p.eng, cleanCol)

	opTok := p.next()
	switch opTok.kind {
	case wtOp:
		var safeOp string
		switch opTok.text {
		case "=":
			safeOp = "="
		case "!=":
			safeOp = "!="
		case "<>":
			safeOp = "<>"
		case "<":
			safeOp = "<"
		case "<=":
			safeOp = "<="
		case ">":
			safeOp = ">"
		case ">=":
			safeOp = ">="
		default:
			return "", fmt.Errorf("dosql_datadiff_invalid_where: unsupported operator")
		}
		val, err := p.parseLiteral()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s %s", quotedCol, safeOp, p.placeholder(val)), nil
	case wtIdent:
		opWord := strings.ToUpper(opTok.text)
		switch opWord {
		case "IS":
			neg := false
			if p.peek().kind == wtIdent && strings.EqualFold(p.peek().text, "NOT") {
				p.next()
				neg = true
			}
			nullTok := p.next()
			if nullTok.kind != wtIdent || !strings.EqualFold(nullTok.text, "NULL") {
				return "", fmt.Errorf("dosql_datadiff_invalid_where: expected NULL after IS")
			}
			if neg {
				return quotedCol + " IS NOT NULL", nil
			}
			return quotedCol + " IS NULL", nil
		case "LIKE":
			val, err := p.parseLiteral()
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s LIKE %s", quotedCol, p.placeholder(val)), nil
		case "NOT":
			nextOp := p.next()
			if nextOp.kind != wtIdent {
				return "", fmt.Errorf("dosql_datadiff_invalid_where: expected LIKE, IN, or BETWEEN after NOT")
			}
			if strings.EqualFold(nextOp.text, "LIKE") {
				val, err := p.parseLiteral()
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s NOT LIKE %s", quotedCol, p.placeholder(val)), nil
			}
			if strings.EqualFold(nextOp.text, "IN") {
				return p.parseInList(quotedCol, true)
			}
			if strings.EqualFold(nextOp.text, "BETWEEN") {
				return p.parseBetween(quotedCol, true)
			}
			return "", fmt.Errorf("dosql_datadiff_invalid_where: expected LIKE, IN, or BETWEEN after NOT")
		case "IN":
			return p.parseInList(quotedCol, false)
		case "BETWEEN":
			return p.parseBetween(quotedCol, false)
		}
	}
	return "", fmt.Errorf("dosql_datadiff_invalid_where: unsupported WHERE expression")
}

func (p *whereParser) parseBetween(quotedCol string, negated bool) (string, error) {
	low, err := p.parseLiteral()
	if err != nil {
		return "", err
	}
	andTok := p.next()
	if andTok.kind != wtIdent || !strings.EqualFold(andTok.text, "AND") {
		return "", fmt.Errorf("dosql_datadiff_invalid_where: expected AND in BETWEEN predicate")
	}
	high, err := p.parseLiteral()
	if err != nil {
		return "", err
	}
	op := "BETWEEN"
	if negated {
		op = "NOT BETWEEN"
	}
	return fmt.Sprintf("%s %s %s AND %s", quotedCol, op, p.placeholder(low), p.placeholder(high)), nil
}

func (p *whereParser) parseInList(quotedCol string, negated bool) (string, error) {
	if p.next().kind != wtLParen {
		return "", fmt.Errorf("dosql_datadiff_invalid_where: expected '(' after IN")
	}
	var placeholders []string
	for {
		val, err := p.parseLiteral()
		if err != nil {
			return "", err
		}
		placeholders = append(placeholders, p.placeholder(val))
		if len(placeholders) > maxWhereInItems {
			return "", fmt.Errorf("dosql_datadiff_invalid_where: IN list too large")
		}
		if p.peek().kind == wtComma {
			p.next()
			continue
		}
		break
	}
	if p.next().kind != wtRParen {
		return "", fmt.Errorf("dosql_datadiff_invalid_where: expected ')' after IN list")
	}
	op := "IN"
	if negated {
		op = "NOT IN"
	}
	return fmt.Sprintf("%s %s (%s)", quotedCol, op, strings.Join(placeholders, ", ")), nil
}

// compileSafeWherePredicate parses a simple user WHERE filter into a strictly
// parameterized SQL clause and argument slice, preventing arbitrary SQL injection.
func compileSafeWherePredicate(eng, where string, argOffset int) (string, []interface{}, error) {
	w := strings.TrimSpace(where)
	if w == "" {
		return "", nil, nil
	}
	if len(w) > maxWhereClauseBytes {
		return "", nil, fmt.Errorf("dosql_datadiff_invalid_where: WHERE predicate exceeds %d bytes", maxWhereClauseBytes)
	}
	tokens, err := tokenizeWherePredicate(w)
	if err != nil {
		return "", nil, err
	}
	parser := &whereParser{eng: eng, tokens: tokens, argIdx: argOffset}
	clause, err := parser.parseOr()
	if err != nil {
		return "", nil, err
	}
	if parser.peek().kind != wtEOF {
		return "", nil, fmt.Errorf("dosql_datadiff_invalid_where: unexpected trailing tokens in WHERE predicate")
	}
	return clause, parser.args, nil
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
	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	table, err := sanitizeIdent(req.Table)
	if err != nil {
		return nil, err
	}
	userWhereSQL, userWhereArgs, err := compileSafeWherePredicate(eng, req.Where, 1)
	if err != nil {
		return nil, err
	}
	if len(req.KeyColumns) == 0 {
		return nil, fmt.Errorf("dosql_datadiff_invalid: key_columns is required")
	}
	keyCols, err := sanitizeIdents(req.KeyColumns)
	if err != nil {
		return nil, err
	}

	allCols, colTypes, err := r.discoverTableColumns(ctx, eng, table)
	if err != nil {
		return nil, err
	}

	ignoreSet := map[string]bool{}
	for _, c := range req.IgnoreColumns {
		ignoreSet[strings.TrimSpace(c)] = true
	}
	keySet := map[string]bool{}
	for _, k := range keyCols {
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
		cleanCol, err := sanitizeIdent(c)
		if err != nil {
			return nil, err
		}
		seen[cleanCol] = true
		effective = append(effective, cleanCol)
		if dosqlir.IsSensitiveColumnName(cleanCol) {
			redacted = append(redacted, cleanCol)
		}
	}
	// Ensure all key columns are included in effective columns.
	for _, k := range keyCols {
		if !seen[k] {
			effective = append([]string{k}, effective...)
			seen[k] = true
		}
	}

	whereClause := combineWhere(userWhereSQL, "")
	var rowCount int64
	cntQuery := fmt.Sprintf("SELECT COUNT(*) FROM %s%s", quoteID(eng, table), whereClause)
	if err := r.DB.QueryRowContext(ctx, cntQuery, userWhereArgs...).Scan(&rowCount); err != nil {
		return nil, err
	}

	keyKind := "string"
	var minInt, maxInt *int64
	if len(keyCols) > 1 {
		keyKind = "composite"
	} else if len(keyCols) == 1 {
		kt := strings.ToLower(colTypes[keyCols[0]])
		if isIntegerColumnType(kt) {
			keyKind = "int"
			if rowCount > 0 {
				q := fmt.Sprintf("SELECT MIN(%s), MAX(%s) FROM %s%s",
					quoteID(eng, keyCols[0]), quoteID(eng, keyCols[0]), quoteID(eng, table), whereClause)
				var lo, hi sql.NullInt64
				if err := r.DB.QueryRowContext(ctx, q, userWhereArgs...).Scan(&lo, &hi); err == nil && lo.Valid && hi.Valid {
					v1, v2 := lo.Int64, hi.Int64
					minInt, maxInt = &v1, &v2
				} else {
					keyKind = "string"
				}
			}
		}
	}

	effectiveColTypes := make(map[string]string, len(effective))
	for _, c := range effective {
		if t, ok := colTypes[c]; ok && strings.TrimSpace(t) != "" {
			effectiveColTypes[c] = t
		}
	}

	return &dosqlir.DataProbeResult{
		Engine:          eng,
		Table:           table,
		RowCount:        rowCount,
		KeyKind:         keyKind,
		MinIntKey:       minInt,
		MaxIntKey:       maxInt,
		EffectiveCols:   effective,
		ColumnTypes:     effectiveColTypes,
		RedactedColumns: redacted,
	}, nil
}

func (r *SQLChunkReader) ChunkChecksums(ctx context.Context, req dosqlir.DataChunkChecksumsRequest) ([]dosqlir.ChunkChecksum, error) {
	table, keyCols, cols, err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where)
	if err != nil {
		return nil, err
	}
	if len(req.Chunks) == 0 || len(req.Chunks) > 64 {
		return nil, fmt.Errorf("dosql_datadiff_invalid: chunks must contain 1..64 entries")
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	out := make([]dosqlir.ChunkChecksum, 0, len(req.Chunks))
	for _, ch := range req.Chunks {
		cs, err := r.computeOneChunkChecksum(ctx, eng, table, keyCols, cols, req.Where, ch)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, nil
}

func (r *SQLChunkReader) computeOneChunkChecksum(ctx context.Context, eng, table string, keyCols, cols []string, where string, ch dosqlir.ChunkSpec) (dosqlir.ChunkChecksum, error) {
	userWhereSQL, userWhereArgs, err := compileSafeWherePredicate(eng, where, 1)
	if err != nil {
		return dosqlir.ChunkChecksum{}, err
	}
	chunkPred, chunkArgs, err := buildChunkPredicate(eng, keyCols, ch, 1+len(userWhereArgs))
	if err != nil {
		return dosqlir.ChunkChecksum{}, err
	}
	args := append(userWhereArgs, chunkArgs...)
	fullWhere := combineWhere(userWhereSQL, chunkPred)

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
	table, keyCols, cols, err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where)
	if err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 || limit > maxKeyDigestsPerCall {
		limit = maxKeyDigestsPerCall
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))

	userWhereSQL, userWhereArgs, err := compileSafeWherePredicate(eng, req.Where, 1)
	if err != nil {
		return nil, err
	}
	var chunkPred string
	var chunkArgs []interface{}
	if req.Chunk != nil {
		chunkPred, chunkArgs, err = buildChunkPredicate(eng, keyCols, *req.Chunk, 1+len(userWhereArgs))
		if err != nil {
			return nil, err
		}
	}
	args := append(userWhereArgs, chunkArgs...)
	fullWhere := combineWhere(userWhereSQL, chunkPred)

	if eng == "mysql" || eng == "postgres" {
		var selectCols []string
		for _, k := range keyCols {
			selectCols = append(selectCols, quoteID(eng, k))
		}
		orderCols := append([]string{}, selectCols...)
		if eng == "mysql" {
			selectCols = append(selectCols, buildMySQLRowDigestExpr(cols))
		} else {
			selectCols = append(selectCols, buildPostgresRowDigestExpr(cols))
		}
		q := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d",
			strings.Join(selectCols, ", "), quoteID(eng, table), fullWhere, strings.Join(orderCols, ", "), limit)
		rows, err := r.DB.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []dosqlir.KeyDigest
		for rows.Next() {
			raw := append([]interface{}{nil}, make([]interface{}, len(keyCols))...)
			ptrs := make([]interface{}, len(raw))
			for i := range raw {
				ptrs[i] = &raw[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, err
			}
			kv := make(map[string]string, len(keyCols))
			for i, k := range keyCols {
				kv[k] = cellString(raw[i])
			}
			rowHash := cellString(raw[len(keyCols)])
			out = append(out, dosqlir.KeyDigest{
				Key:       dosqlir.EncodeCompositeKey(keyCols, kv),
				KeyValues: kv,
				RowHash:   rowHash,
			})
		}
		return out, rows.Err()
	}

	// Generic SQLite fallback: fetch columns and hash in Go.
	allCols := uniqueMerge(keyCols, cols)
	qCols := make([]string, len(allCols))
	for i, c := range allCols {
		qCols[i] = quoteID(eng, c)
	}
	orderCols := make([]string, len(keyCols))
	for i, k := range keyCols {
		orderCols[i] = quoteID(eng, k)
	}
	q := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d",
		strings.Join(qCols, ", "), quoteID(eng, table), fullWhere, strings.Join(orderCols, ", "), limit)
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
		kv := make(map[string]string, len(keyCols))
		for _, k := range keyCols {
			kv[k] = vals[k]
		}
		// Match hash-prefix filter in Go on SQLite.
		if req.Chunk != nil && req.Chunk.Kind == "hash_prefix" {
			kh := sha256.Sum256([]byte(dosqlir.EncodeCompositeKey(keyCols, kv)))
			if !strings.HasPrefix(hex.EncodeToString(kh[:]), req.Chunk.HashPrefix) {
				continue
			}
		}
		arr := make([]string, len(cols))
		for i, c := range cols {
			arr[i] = vals[c]
		}
		encoded, _ := json.Marshal(arr)
		sum := sha256.Sum256(encoded)
		out = append(out, dosqlir.KeyDigest{
			Key:       dosqlir.EncodeCompositeKey(keyCols, kv),
			KeyValues: kv,
			RowHash:   hex.EncodeToString(sum[:16]),
		})
	}
	return out, rows.Err()
}

func (r *SQLChunkReader) FetchRowsByKeys(ctx context.Context, req dosqlir.DataFetchRowsRequest) ([]dosqlir.KeyedRow, error) {
	table, keyCols, cols, err := r.validateCommon(req.Table, req.KeyColumns, req.Columns, req.Where)
	if err != nil {
		return nil, err
	}
	if len(req.Keys) == 0 {
		return nil, nil
	}
	if len(req.Keys) > maxKeysPerFetchCall {
		return nil, fmt.Errorf("dosql_datadiff_too_many_keys: requested %d keys (max %d)", len(req.Keys), maxKeysPerFetchCall)
	}
	eng := strings.ToLower(strings.TrimSpace(r.Engine))
	allCols := uniqueMerge(keyCols, cols)
	qCols := make([]string, len(allCols))
	for i, c := range allCols {
		qCols[i] = quoteID(eng, c)
	}

	userWhereSQL, args, err := compileSafeWherePredicate(eng, req.Where, 1)
	if err != nil {
		return nil, err
	}
	var orPreds []string
	argIdx := 1 + len(args)
	for _, kv := range req.Keys {
		andPreds := make([]string, len(keyCols))
		for i, k := range keyCols {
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
	fullWhere := combineWhere(userWhereSQL, keyPred)

	q := fmt.Sprintf("SELECT %s FROM %s%s", strings.Join(qCols, ", "), quoteID(eng, table), fullWhere)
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
		kv := make(map[string]string, len(keyCols))
		vals := make(map[string]string, len(cols))
		rawMap := make(map[string]string, len(allCols))
		for i, c := range allCols {
			rawMap[c] = cellString(raw[i])
		}
		for _, k := range keyCols {
			kv[k] = rawMap[k]
		}
		for _, c := range cols {
			if dosqlir.IsSensitiveColumnName(c) {
				vals[c] = dosqlir.RedactedPlaceholder
			} else {
				vals[c] = rawMap[c]
			}
		}
		out = append(out, dosqlir.KeyedRow{
			Key:       dosqlir.EncodeCompositeKey(keyCols, kv),
			KeyValues: kv,
			Values:    vals,
		})
	}
	return out, rows.Err()
}

func (r *SQLChunkReader) validateCommon(table string, keyCols, cols []string, where string) (string, []string, []string, error) {
	cleanTable, err := sanitizeIdent(table)
	if err != nil {
		return "", nil, nil, err
	}
	if err := ValidateWherePredicate(where); err != nil {
		return "", nil, nil, err
	}
	if len(keyCols) == 0 || len(cols) == 0 {
		return "", nil, nil, fmt.Errorf("dosql_datadiff_invalid: key_columns and columns are required")
	}
	cleanKeys, err := sanitizeIdents(keyCols)
	if err != nil {
		return "", nil, nil, err
	}
	cleanCols, err := sanitizeIdents(cols)
	if err != nil {
		return "", nil, nil, err
	}
	return cleanTable, cleanKeys, cleanCols, nil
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
	// SQLite fallback via parameterized table-valued pragma_table_info(?)
	rows, err := r.DB.QueryContext(ctx, "SELECT name, type FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name, ctype string
		if err := rows.Scan(&name, &ctype); err != nil {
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
