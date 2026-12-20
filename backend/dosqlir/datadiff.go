package dosqlir

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type DataDiffKind string

const (
	DataDiffMissingInTarget DataDiffKind = "missing_in_target"
	DataDiffExtraInTarget   DataDiffKind = "extra_in_target"
	DataDiffValueMismatch   DataDiffKind = "value_mismatch"
)

const (
	DefaultKeyDigestThreshold = 20000
	DefaultMerkleBranchFactor = 16
	DefaultLeafRowLimit       = 500
	DefaultMaxRowDiffs        = 200
)

type RowDiff struct {
	Kind        DataDiffKind      `json:"kind"`
	Key         string            `json:"key"`
	KeyValues   map[string]string `json:"key_values,omitempty"`
	Source      map[string]string `json:"source,omitempty"`
	Target      map[string]string `json:"target,omitempty"`
	ChangedCols []string          `json:"changed_columns,omitempty"`
	Destructive bool              `json:"destructive,omitempty"`
	FixSQL      string            `json:"fix_sql,omitempty"`
}

type TableDataDiff struct {
	Engine             string    `json:"engine"`
	Table              string    `json:"table"`
	KeyColumns         []string  `json:"key_columns"`
	CompareColumns     []string  `json:"compare_columns"`
	IgnoredColumns     []string  `json:"ignored_columns,omitempty"`
	RedactedColumns    []string  `json:"redacted_columns,omitempty"`
	Strategy           string    `json:"strategy"` // key_digest | merkle_int | merkle_prefix
	SourceRows         int64     `json:"source_rows"`
	TargetRows         int64     `json:"target_rows"`
	ChunksChecked      int       `json:"chunks_checked"`
	ChunksMatched      int       `json:"chunks_matched"`
	ChunksDiffed       int       `json:"chunks_diffed"`
	Identical          bool      `json:"identical"`
	MissingCount       int       `json:"missing_count"`
	ExtraCount         int       `json:"extra_count"`
	MismatchCount      int       `json:"mismatch_count"`
	DiffCount          int       `json:"diff_count"`
	EmittedCount       int       `json:"emitted_count,omitempty"`
	OmittedCount       int       `json:"omitted_count,omitempty"`
	DeleteCount        int       `json:"delete_count,omitempty"`
	OmittedDeleteCount int       `json:"omitted_delete_count,omitempty"`
	Truncated          bool      `json:"truncated,omitempty"`
	Diffs              []RowDiff `json:"diffs"`
}

type DataDiffOptions struct {
	Engine             string
	Table              string
	KeyColumns         []string
	Columns            []string
	ColumnTypes        map[string]string
	IgnoreColumns      []string
	Where              string
	KeyDigestThreshold int64 // default 20000
	BranchFactor       int   // default 16
	LeafSize           int64 // default 500
	MaxDiffs           int   // default 200
	GenerateFix        bool
	IncludeDeletes     bool // default false: never emit DELETE unless explicitly requested
}

// ---------- Distributed ChunkReader Protocol (works over local SQL OR cross-target Agent RPC) ----------

type DataProbeRequest struct {
	Table         string   `json:"table"`
	KeyColumns    []string `json:"key_columns"`
	Columns       []string `json:"columns,omitempty"`
	IgnoreColumns []string `json:"ignore_columns,omitempty"`
	Where         string   `json:"where,omitempty"`
}

type DataProbeResult struct {
	Engine          string            `json:"engine"`
	Table           string            `json:"table"`
	RowCount        int64             `json:"row_count"`
	KeyKind         string            `json:"key_kind"` // int | string | composite
	MinIntKey       *int64            `json:"min_int_key,omitempty"`
	MaxIntKey       *int64            `json:"max_int_key,omitempty"`
	EffectiveCols   []string          `json:"effective_columns"`
	ColumnTypes     map[string]string `json:"column_types,omitempty"`
	RedactedColumns []string          `json:"redacted_columns,omitempty"`
}

type ChunkSpec struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // int_range | hash_prefix
	LowInt     int64  `json:"low_int,omitempty"`
	HighInt    int64  `json:"high_int,omitempty"` // exclusive
	HashPrefix string `json:"hash_prefix,omitempty"`
}

type DataChunkChecksumsRequest struct {
	Table      string      `json:"table"`
	KeyColumns []string    `json:"key_columns"`
	Columns    []string    `json:"columns"`
	Where      string      `json:"where,omitempty"`
	Chunks     []ChunkSpec `json:"chunks"`
}

type ChunkChecksum struct {
	ID      string `json:"id"`
	Count   int64  `json:"count"`
	XorHash string `json:"xor_hash"`
	SumHash string `json:"sum_hash,omitempty"`
}

type DataKeyDigestsRequest struct {
	Table      string     `json:"table"`
	KeyColumns []string   `json:"key_columns"`
	Columns    []string   `json:"columns"`
	Where      string     `json:"where,omitempty"`
	Chunk      *ChunkSpec `json:"chunk,omitempty"`
	Limit      int        `json:"limit,omitempty"`
}

type KeyDigest struct {
	Key       string            `json:"key"`
	KeyValues map[string]string `json:"key_values"`
	RowHash   string            `json:"row_hash"`
}

type DataFetchRowsRequest struct {
	Table      string              `json:"table"`
	KeyColumns []string            `json:"key_columns"`
	Columns    []string            `json:"columns"`
	Where      string              `json:"where,omitempty"`
	Keys       []map[string]string `json:"keys"`
}

type KeyedRow struct {
	Key       string            `json:"key"`
	KeyValues map[string]string `json:"key_values"`
	Values    map[string]string `json:"values"`
}

// DataChunkReader abstracts local SQL queries vs remote Agent RPC pushdowns so
// cross-target (network-isolated) and same-target comparisons run the exact same algorithm.
type DataChunkReader interface {
	Probe(ctx context.Context, req DataProbeRequest) (*DataProbeResult, error)
	ChunkChecksums(ctx context.Context, req DataChunkChecksumsRequest) ([]ChunkChecksum, error)
	KeyDigests(ctx context.Context, req DataKeyDigestsRequest) ([]KeyDigest, error)
	FetchRowsByKeys(ctx context.Context, req DataFetchRowsRequest) ([]KeyedRow, error)
}

const RedactedPlaceholder = "[REDACTED]"

var sensitiveColumnTokens = []string{
	"password", "passwd", "pwd_hash", "secret", "private_key", "priv_key",
	"api_key", "apikey", "access_key", "secret_key", "auth_token", "refresh_token",
	"access_token", "session_token", "jwt_secret", "client_secret", "salt",
}

// IsSensitiveColumnName returns true for credential/secret column names that must
// never be returned in plaintext across Gateway or emitted into Fix SQL.
func IsSensitiveColumnName(col string) bool {
	lower := strings.ToLower(strings.TrimSpace(col))
	if lower == "" {
		return false
	}
	if lower == "token" || lower == "pwd" || lower == "credential" || lower == "credentials" {
		return true
	}
	for _, tok := range sensitiveColumnTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// EncodeCompositeKey builds a deterministic canonical key string for single or multi-column keys.
func EncodeCompositeKey(keyCols []string, keyVals map[string]string) string {
	if len(keyCols) == 1 {
		return keyVals[keyCols[0]]
	}
	parts := make([]string, len(keyCols))
	for i, c := range keyCols {
		parts[i] = c + "=" + keyVals[c]
	}
	return strings.Join(parts, "|")
}

// CompareTableData executes an adaptive distributed table diff comparing `source`
// (desired reference) against `target` (environment being audited) with minimal network transfer.
func CompareTableData(ctx context.Context, source, target DataChunkReader, opts DataDiffOptions) (*TableDataDiff, error) {
	if strings.TrimSpace(opts.Table) == "" {
		return nil, fmt.Errorf("dosql_datadiff_invalid: table is required")
	}
	keyCols := normalizeUniqueList(opts.KeyColumns)
	if len(keyCols) == 0 {
		keyCols = []string{"id"}
	}
	if opts.KeyDigestThreshold <= 0 {
		opts.KeyDigestThreshold = DefaultKeyDigestThreshold
	}
	if opts.BranchFactor < 2 || opts.BranchFactor > 64 {
		opts.BranchFactor = DefaultMerkleBranchFactor
	}
	if opts.LeafSize <= 0 {
		opts.LeafSize = DefaultLeafRowLimit
	}
	if opts.MaxDiffs <= 0 {
		opts.MaxDiffs = DefaultMaxRowDiffs
	}

	probeReq := DataProbeRequest{
		Table:         opts.Table,
		KeyColumns:    keyCols,
		Columns:       normalizeUniqueList(opts.Columns),
		IgnoreColumns: normalizeUniqueList(opts.IgnoreColumns),
		Where:         strings.TrimSpace(opts.Where),
	}
	srcProbe, err := source.Probe(ctx, probeReq)
	if err != nil {
		return nil, fmt.Errorf("source probe failed: %w", err)
	}
	dstProbe, err := target.Probe(ctx, probeReq)
	if err != nil {
		return nil, fmt.Errorf("target probe failed: %w", err)
	}

	engine := strings.ToLower(strings.TrimSpace(opts.Engine))
	if engine == "" {
		engine = firstNonEmpty(srcProbe.Engine, dstProbe.Engine)
	}
	compareCols := intersectColumns(srcProbe.EffectiveCols, dstProbe.EffectiveCols)
	if len(compareCols) == 0 {
		return nil, fmt.Errorf("dosql_datadiff_no_common_columns: table %s has no common comparable columns", opts.Table)
	}
	redactedSet := map[string]bool{}
	for _, c := range append(srcProbe.RedactedColumns, dstProbe.RedactedColumns...) {
		redactedSet[c] = true
	}
	for _, c := range compareCols {
		if IsSensitiveColumnName(c) {
			redactedSet[c] = true
		}
	}
	redactedCols := sortedKeys(redactedSet)

	res := &TableDataDiff{
		Engine:          engine,
		Table:           opts.Table,
		KeyColumns:      keyCols,
		CompareColumns:  compareCols,
		IgnoredColumns:  normalizeUniqueList(opts.IgnoreColumns),
		RedactedColumns: redactedCols,
		SourceRows:      srcProbe.RowCount,
		TargetRows:      dstProbe.RowCount,
		Identical:       true,
		Diffs:           []RowDiff{},
	}
	if srcProbe.RowCount == 0 && dstProbe.RowCount == 0 {
		res.Strategy = "key_digest"
		return res, nil
	}

	var leafChunks []*ChunkSpec
	maxRows := srcProbe.RowCount
	if dstProbe.RowCount > maxRows {
		maxRows = dstProbe.RowCount
	}

	if maxRows <= opts.KeyDigestThreshold {
		res.Strategy = "key_digest"
		leafChunks = []*ChunkSpec{nil}
	} else if len(keyCols) == 1 && srcProbe.KeyKind == "int" && dstProbe.KeyKind == "int" &&
		(srcProbe.MinIntKey != nil || dstProbe.MinIntKey != nil) {
		res.Strategy = "merkle_int"
		minV, maxV := combinedIntBounds(srcProbe, dstProbe)
		var err error
		leafChunks, err = bisectIntMerkle(ctx, source, target, opts, keyCols, compareCols, minV, maxV, res)
		if err != nil {
			return nil, err
		}
	} else {
		res.Strategy = "merkle_prefix"
		var err error
		leafChunks, err = bisectHashPrefixMerkle(ctx, source, target, opts, keyCols, compareCols, res)
		if err != nil {
			return nil, err
		}
	}

	// For every mismatched leaf chunk (or whole table in 2-RTT mode), pull lightweight
	// (key, row_hash) digests, identify exact differing keys, then fetch ONLY differing rows.
	var (
		missingKeyVals  []map[string]string
		extraKeyVals    []map[string]string
		mismatchKeyVals []map[string]string
	)
	for _, chunk := range leafChunks {
		if len(missingKeyVals)+len(extraKeyVals)+len(mismatchKeyVals) >= opts.MaxDiffs {
			res.Truncated = true
			break
		}
		digReq := DataKeyDigestsRequest{
			Table:      opts.Table,
			KeyColumns: keyCols,
			Columns:    compareCols,
			Where:      strings.TrimSpace(opts.Where),
			Chunk:      chunk,
		}
		srcDigests, err := source.KeyDigests(ctx, digReq)
		if err != nil {
			return nil, fmt.Errorf("source key digests failed: %w", err)
		}
		dstDigests, err := target.KeyDigests(ctx, digReq)
		if err != nil {
			return nil, fmt.Errorf("target key digests failed: %w", err)
		}
		m, e, mm := diffKeyDigests(srcDigests, dstDigests)
		missingKeyVals = append(missingKeyVals, m...)
		extraKeyVals = append(extraKeyVals, e...)
		mismatchKeyVals = append(mismatchKeyVals, mm...)
	}

	res.MissingCount = len(missingKeyVals)
	res.ExtraCount = len(extraKeyVals)
	res.MismatchCount = len(mismatchKeyVals)
	res.DiffCount = res.MissingCount + res.ExtraCount + res.MismatchCount
	res.Identical = res.DiffCount == 0
	if res.Identical {
		return res, nil
	}

	// Cap fetched rows to opts.MaxDiffs while keeping deterministic priority:
	// missing -> mismatch -> extra.
	budget := opts.MaxDiffs
	take := func(in []map[string]string) []map[string]string {
		if len(in) <= budget {
			budget -= len(in)
			return in
		}
		res.Truncated = true
		out := in[:budget]
		budget = 0
		return out
	}
	fetchMissing := take(missingKeyVals)
	fetchMismatch := take(mismatchKeyVals)
	fetchExtra := take(extraKeyVals)

	srcKeysToFetch := append(append([]map[string]string{}, fetchMissing...), fetchMismatch...)
	dstKeysToFetch := append(append([]map[string]string{}, fetchMismatch...), fetchExtra...)

	srcRowMap := map[string]KeyedRow{}
	if len(srcKeysToFetch) > 0 {
		rows, err := source.FetchRowsByKeys(ctx, DataFetchRowsRequest{
			Table: opts.Table, KeyColumns: keyCols, Columns: compareCols, Where: strings.TrimSpace(opts.Where), Keys: srcKeysToFetch,
		})
		if err != nil {
			return nil, fmt.Errorf("source row fetch failed: %w", err)
		}
		for _, r := range rows {
			sanitizeRowValues(r.Values, redactedSet)
			srcRowMap[r.Key] = r
		}
	}
	dstRowMap := map[string]KeyedRow{}
	if len(dstKeysToFetch) > 0 {
		rows, err := target.FetchRowsByKeys(ctx, DataFetchRowsRequest{
			Table: opts.Table, KeyColumns: keyCols, Columns: compareCols, Where: strings.TrimSpace(opts.Where), Keys: dstKeysToFetch,
		})
		if err != nil {
			return nil, fmt.Errorf("target row fetch failed: %w", err)
		}
		for _, r := range rows {
			sanitizeRowValues(r.Values, redactedSet)
			dstRowMap[r.Key] = r
		}
	}

	colTypes := map[string]string{}
	for k, v := range dstProbe.ColumnTypes {
		if strings.TrimSpace(v) != "" {
			colTypes[k] = v
		}
	}
	for k, v := range srcProbe.ColumnTypes {
		if strings.TrimSpace(v) != "" {
			colTypes[k] = v
		}
	}
	for k, v := range opts.ColumnTypes {
		if strings.TrimSpace(v) != "" {
			colTypes[k] = v
		}
	}
	if len(keyCols) == 1 && colTypes[keyCols[0]] == "" {
		if srcProbe.KeyKind == "string" || dstProbe.KeyKind == "string" {
			colTypes[keyCols[0]] = "varchar"
		} else if srcProbe.KeyKind == "int" && dstProbe.KeyKind == "int" {
			colTypes[keyCols[0]] = "bigint"
		}
	}

	for _, kv := range fetchMissing {
		k := EncodeCompositeKey(keyCols, kv)
		row, ok := srcRowMap[k]
		if !ok {
			continue
		}
		d := RowDiff{
			Kind:      DataDiffMissingInTarget,
			Key:       k,
			KeyValues: kv,
			Source:    row.Values,
		}
		if opts.GenerateFix {
			d.FixSQL = renderUpsertSQL(engine, opts.Table, keyCols, compareCols, row.Values, redactedSet, colTypes)
		}
		res.Diffs = append(res.Diffs, d)
	}
	for _, kv := range fetchMismatch {
		k := EncodeCompositeKey(keyCols, kv)
		sr, sOk := srcRowMap[k]
		dr, dOk := dstRowMap[k]
		if !sOk || !dOk {
			continue
		}
		changed := diffRowColumns(compareCols, sr.Values, dr.Values)
		d := RowDiff{
			Kind:        DataDiffValueMismatch,
			Key:         k,
			KeyValues:   kv,
			Source:      sr.Values,
			Target:      dr.Values,
			ChangedCols: changed,
		}
		if opts.GenerateFix {
			d.FixSQL = renderUpsertSQL(engine, opts.Table, keyCols, compareCols, sr.Values, redactedSet, colTypes)
		}
		res.Diffs = append(res.Diffs, d)
	}
	for _, kv := range fetchExtra {
		k := EncodeCompositeKey(keyCols, kv)
		dr := dstRowMap[k]
		d := RowDiff{
			Kind:        DataDiffExtraInTarget,
			Key:         k,
			KeyValues:   kv,
			Target:      dr.Values,
			Destructive: true,
		}
		if opts.GenerateFix && opts.IncludeDeletes {
			d.FixSQL = renderDeleteSQL(engine, opts.Table, keyCols, kv, colTypes)
			res.DeleteCount++
		} else if opts.GenerateFix {
			res.OmittedDeleteCount++
		}
		res.Diffs = append(res.Diffs, d)
	}
	res.EmittedCount = len(res.Diffs)
	if res.DiffCount > res.EmittedCount {
		res.OmittedCount = res.DiffCount - res.EmittedCount
		res.Truncated = true
	}

	return res, nil
}

func bisectIntMerkle(
	ctx context.Context,
	source, target DataChunkReader,
	opts DataDiffOptions,
	keyCols, compareCols []string,
	minV, maxV int64,
	res *TableDataDiff,
) ([]*ChunkSpec, error) {
	queue := splitIntRange(minV, maxV+1, opts.BranchFactor)
	var leaves []*ChunkSpec
	for len(queue) > 0 {
		batch := queue
		if len(batch) > opts.BranchFactor {
			batch = queue[:opts.BranchFactor]
			queue = queue[opts.BranchFactor:]
		} else {
			queue = nil
		}
		req := DataChunkChecksumsRequest{
			Table: opts.Table, KeyColumns: keyCols, Columns: compareCols, Where: strings.TrimSpace(opts.Where), Chunks: batch,
		}
		srcSums, err := source.ChunkChecksums(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("source chunk checksums failed: %w", err)
		}
		dstSums, err := target.ChunkChecksums(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("target chunk checksums failed: %w", err)
		}
		srcByID := indexChunkSums(srcSums)
		dstByID := indexChunkSums(dstSums)
		for _, ch := range batch {
			res.ChunksChecked++
			sc := srcByID[ch.ID]
			dc := dstByID[ch.ID]
			if sc.Count == dc.Count && sc.XorHash == dc.XorHash && sc.SumHash == dc.SumHash {
				res.ChunksMatched++
				continue
			}
			res.ChunksDiffed++
			res.Identical = false
			span := ch.HighInt - ch.LowInt
			if span > opts.LeafSize && (sc.Count > opts.LeafSize || dc.Count > opts.LeafSize) {
				children := splitIntRange(ch.LowInt, ch.HighInt, opts.BranchFactor)
				queue = append(children, queue...)
			} else {
				cp := ch
				leaves = append(leaves, &cp)
			}
		}
	}
	return leaves, nil
}

func bisectHashPrefixMerkle(
	ctx context.Context,
	source, target DataChunkReader,
	opts DataDiffOptions,
	keyCols, compareCols []string,
	res *TableDataDiff,
) ([]*ChunkSpec, error) {
	const hexDigits = "0123456789abcdef"
	queue := make([]ChunkSpec, 0, 16)
	for i := 0; i < len(hexDigits); i++ {
		p := hexDigits[i : i+1]
		queue = append(queue, ChunkSpec{ID: "p:" + p, Kind: "hash_prefix", HashPrefix: p})
	}
	var leaves []*ChunkSpec
	for len(queue) > 0 {
		batch := queue
		if len(batch) > opts.BranchFactor {
			batch = queue[:opts.BranchFactor]
			queue = queue[opts.BranchFactor:]
		} else {
			queue = nil
		}
		req := DataChunkChecksumsRequest{
			Table: opts.Table, KeyColumns: keyCols, Columns: compareCols, Where: strings.TrimSpace(opts.Where), Chunks: batch,
		}
		srcSums, err := source.ChunkChecksums(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("source prefix checksums failed: %w", err)
		}
		dstSums, err := target.ChunkChecksums(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("target prefix checksums failed: %w", err)
		}
		srcByID := indexChunkSums(srcSums)
		dstByID := indexChunkSums(dstSums)
		for _, ch := range batch {
			res.ChunksChecked++
			sc := srcByID[ch.ID]
			dc := dstByID[ch.ID]
			if sc.Count == dc.Count && sc.XorHash == dc.XorHash && sc.SumHash == dc.SumHash {
				res.ChunksMatched++
				continue
			}
			res.ChunksDiffed++
			res.Identical = false
			// Max prefix depth 3 = 4096 buckets; sufficient for millions of rows while bounding RPC depth.
			if len(ch.HashPrefix) < 3 && (sc.Count > opts.LeafSize || dc.Count > opts.LeafSize) {
				children := make([]ChunkSpec, 0, 16)
				for i := 0; i < len(hexDigits); i++ {
					p := ch.HashPrefix + hexDigits[i:i+1]
					children = append(children, ChunkSpec{ID: "p:" + p, Kind: "hash_prefix", HashPrefix: p})
				}
				queue = append(children, queue...)
			} else {
				cp := ch
				leaves = append(leaves, &cp)
			}
		}
	}
	return leaves, nil
}

func splitIntRange(low, high int64, parts int) []ChunkSpec {
	if high <= low {
		return nil
	}
	span := high - low
	if int64(parts) > span {
		parts = int(span)
	}
	if parts < 1 {
		parts = 1
	}
	step := (span + int64(parts) - 1) / int64(parts)
	var out []ChunkSpec
	for cur := low; cur < high; cur += step {
		end := cur + step
		if end > high {
			end = high
		}
		out = append(out, ChunkSpec{
			ID:      fmt.Sprintf("i:%d:%d", cur, end),
			Kind:    "int_range",
			LowInt:  cur,
			HighInt: end,
		})
	}
	return out
}

func combinedIntBounds(src, dst *DataProbeResult) (int64, int64) {
	var minV, maxV int64
	init := false
	for _, p := range []*DataProbeResult{src, dst} {
		if p.MinIntKey != nil {
			if !init || *p.MinIntKey < minV {
				minV = *p.MinIntKey
			}
			if !init {
				maxV = *p.MaxIntKey
				init = true
			} else if p.MaxIntKey != nil && *p.MaxIntKey > maxV {
				maxV = *p.MaxIntKey
			}
		}
	}
	return minV, maxV
}

func indexChunkSums(list []ChunkChecksum) map[string]ChunkChecksum {
	m := make(map[string]ChunkChecksum, len(list))
	for _, item := range list {
		m[item.ID] = item
	}
	return m
}

func diffKeyDigests(src, dst []KeyDigest) (missing, extra, mismatch []map[string]string) {
	srcMap := make(map[string]KeyDigest, len(src))
	dstMap := make(map[string]KeyDigest, len(dst))
	for _, d := range src {
		srcMap[d.Key] = d
	}
	for _, d := range dst {
		dstMap[d.Key] = d
	}
	srcKeys := sortedKeys(srcMap)
	dstKeys := sortedKeys(dstMap)
	for _, k := range srcKeys {
		sd := srcMap[k]
		dd, ok := dstMap[k]
		if !ok {
			missing = append(missing, sd.KeyValues)
		} else if sd.RowHash != dd.RowHash {
			mismatch = append(mismatch, sd.KeyValues)
		}
	}
	for _, k := range dstKeys {
		if _, ok := srcMap[k]; !ok {
			extra = append(extra, dstMap[k].KeyValues)
		}
	}
	return missing, extra, mismatch
}

func sanitizeRowValues(vals map[string]string, redacted map[string]bool) {
	for col := range redacted {
		if _, ok := vals[col]; ok {
			vals[col] = RedactedPlaceholder
		}
	}
}

func diffRowColumns(cols []string, src, dst map[string]string) []string {
	var changed []string
	for _, c := range cols {
		if src[c] != dst[c] {
			changed = append(changed, c)
		}
	}
	return changed
}

func renderUpsertSQL(engine, table string, keyCols, cols []string, vals map[string]string, redacted map[string]bool, colTypes map[string]string) string {
	var safeCols []string
	for _, c := range cols {
		if redacted[c] {
			continue
		}
		safeCols = append(safeCols, c)
	}
	if len(safeCols) == 0 {
		return "-- skipped UPSERT: all columns are redacted"
	}
	keySet := map[string]bool{}
	for _, k := range keyCols {
		keySet[k] = true
	}
	colNames := make([]string, len(safeCols))
	valLiterals := make([]string, len(safeCols))
	var updatePairs []string
	for i, c := range safeCols {
		q := quoteIdent(engine, c)
		colNames[i] = q
		lit := sqlLiteralForType(engine, vals[c], colTypes[c])
		valLiterals[i] = lit
		if !keySet[c] {
			if engine == "mysql" {
				updatePairs = append(updatePairs, fmt.Sprintf("%s = VALUES(%s)", q, q))
			} else {
				updatePairs = append(updatePairs, fmt.Sprintf("%s = EXCLUDED.%s", q, q))
			}
		}
	}
	base := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(engine, table), strings.Join(colNames, ", "), strings.Join(valLiterals, ", "))
	if engine == "mysql" {
		if len(updatePairs) == 0 {
			return fmt.Sprintf("INSERT IGNORE INTO %s (%s) VALUES (%s);", quoteIdent(engine, table), strings.Join(colNames, ", "), strings.Join(valLiterals, ", "))
		}
		return base + " ON DUPLICATE KEY UPDATE " + strings.Join(updatePairs, ", ") + ";"
	}
	conflictCols := quoteJoin(engine, keyCols)
	if len(updatePairs) == 0 {
		return base + fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING;", conflictCols)
	}
	return base + fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s;", conflictCols, strings.Join(updatePairs, ", "))
}

func renderDeleteSQL(engine, table string, keyCols []string, keyVals map[string]string, colTypes map[string]string) string {
	preds := make([]string, len(keyCols))
	for i, k := range keyCols {
		preds[i] = fmt.Sprintf("%s = %s", quoteIdent(engine, k), sqlLiteralForType(engine, keyVals[k], colTypes[k]))
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s;", quoteIdent(engine, table), strings.Join(preds, " AND "))
}

func isNumericSQLColumnType(colType string) bool {
	t := strings.ToLower(strings.TrimSpace(colType))
	if t == "" {
		return false
	}
	for _, prefix := range []string{
		"tinyint", "smallint", "mediumint", "int", "integer", "bigint",
		"decimal", "numeric", "float", "double", "real", "serial", "bigserial", "smallserial", "number", "money",
	} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func isBooleanSQLColumnType(colType string) bool {
	t := strings.ToLower(strings.TrimSpace(colType))
	return t == "bool" || t == "boolean"
}

func hasLeadingZeroInteger(val string) bool {
	s := val
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	return len(s) > 1 && s[0] == '0'
}

func sqlLiteralForType(engine, val, colType string) string {
	if val == "__DOSQL_NULL__" {
		return "NULL"
	}
	ct := strings.TrimSpace(colType)
	if ct != "" {
		if isBooleanSQLColumnType(ct) {
			if strings.EqualFold(val, "true") || strings.EqualFold(val, "false") {
				return strings.ToUpper(val)
			}
		}
		if isNumericSQLColumnType(ct) && !hasLeadingZeroInteger(val) {
			if _, err := strconv.ParseInt(val, 10, 64); err == nil {
				return val
			}
			if _, err := strconv.ParseFloat(val, 64); err == nil && !strings.EqualFold(val, "nan") && !strings.ContainsAny(strings.ToLower(val), "inf") {
				return val
			}
		}
		// Non-numeric / text / char / varchar / date / uuid / enum: always quote!
		escaped := val
		if engine == "mysql" {
			escaped = strings.ReplaceAll(escaped, `\`, `\\`)
		}
		return "'" + strings.ReplaceAll(escaped, "'", "''") + "'"
	}
	// Fallback when ColumnTypes metadata is absent: never strip leading zeros (e.g. '00001').
	if !hasLeadingZeroInteger(val) {
		if _, err := strconv.ParseInt(val, 10, 64); err == nil {
			return val
		}
	}
	escaped := val
	if engine == "mysql" {
		escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	}
	return "'" + strings.ReplaceAll(escaped, "'", "''") + "'"
}

func normalizeUniqueList(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func intersectColumns(a, b []string) []string {
	bSet := map[string]bool{}
	for _, c := range b {
		bSet[c] = true
	}
	var out []string
	for _, c := range a {
		if bSet[c] {
			out = append(out, c)
		}
	}
	return out
}

// ParseSyncManifestJSON decodes a JSON representation of a cross-environment sync manifest.
type SyncManifest struct {
	ExcludeTables   []string            `json:"exclude_tables,omitempty" yaml:"exclude_tables,omitempty"`
	IgnoreComments  bool                `json:"ignore_comments,omitempty" yaml:"ignore_comments,omitempty"`
	IgnoreCollation bool                `json:"ignore_collation,omitempty" yaml:"ignore_collation,omitempty"`
	DataTables      []SyncDataTableSpec `json:"data_tables,omitempty" yaml:"data_tables,omitempty"`
}

type SyncDataTableSpec struct {
	Table         string   `json:"table" yaml:"table"`
	KeyColumns    []string `json:"key_columns" yaml:"key_columns"`
	Columns       []string `json:"columns,omitempty" yaml:"columns,omitempty"`
	IgnoreColumns []string `json:"ignore_columns,omitempty" yaml:"ignore_columns,omitempty"`
	Where         string   `json:"where,omitempty" yaml:"where,omitempty"`
}

func ParseSyncManifestJSON(raw []byte) (*SyncManifest, error) {
	var m SyncManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
