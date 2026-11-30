package dosqlir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestStructuralHashIgnoresDatabaseNameAndRowCount(t *testing.T) {
	a := &SchemaIR{
		Engine: "mysql", Database: "zhiyong_prod",
		Tables: []TableIR{{
			Name: "sys_menu", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4", EstimatedRows: 120,
			Columns: []ColumnIR{{Name: "id", Type: "bigint"}, {Name: "menu_code", Type: "varchar(64)"}},
		}},
	}
	b := &SchemaIR{
		Engine: "mysql", Database: "zhiyong_oilan",
		Tables: []TableIR{{
			Name: "sys_menu", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4", EstimatedRows: 99999,
			Columns: []ColumnIR{{Name: "id", Type: "bigint"}, {Name: "menu_code", Type: "varchar(64)"}},
		}},
	}
	if a.ComputeHash() == b.ComputeHash() {
		t.Fatal("legacy database-scoped SchemaHash should still distinguish database names")
	}
	if a.ComputeStructuralHash() != b.ComputeStructuralHash() {
		t.Fatalf("StructuralHash must match across different DB names: %s vs %s", a.ComputeStructuralHash(), b.ComputeStructuralHash())
	}
}

func TestMySQL57And80NormalizationAndViewTriggerPrimaryKeyDiff(t *testing.T) {
	current := &SchemaIR{
		Engine: "mysql", Database: "oilan_db",
		Tables: []TableIR{
			{
				Name: "users", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4", Collation: "utf8mb4_general_ci",
				Columns: []ColumnIR{
					{Name: "id", Type: "int(11)", Nullable: false, Extra: "auto_increment"},
					{Name: "age", Type: "tinyint(4)", Nullable: true},
					{Name: "email", Type: "varchar(255)", Nullable: true},
					{Name: "updated_at", Type: "timestamp", Nullable: true, Default: "CURRENT_TIMESTAMP()", Extra: "DEFAULT_GENERATED on update CURRENT_TIMESTAMP()"},
				},
				Indexes: []IndexIR{
					{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id"}},
				},
			},
			{Name: "v_active_users", Kind: "VIEW"},
		},
		Views: []ViewIR{
			{Name: "v_active_users", Definition: "SELECT id FROM users"},
		},
	}
	desired := &SchemaIR{
		Engine: "mysql", Database: "zyj_db",
		Tables: []TableIR{
			{
				Name: "users", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4", Collation: "utf8mb4_general_ci",
				Columns: []ColumnIR{
					{Name: "id", Type: "int", Nullable: false, Extra: "auto_increment"},
					{Name: "age", Type: "tinyint", Nullable: true},
					{Name: "email", Type: "varchar(64)", Nullable: true}, // narrowing!
					{Name: "updated_at", Type: "timestamp", Nullable: true, Default: "CURRENT_TIMESTAMP", Extra: "on update CURRENT_TIMESTAMP"},
				},
				Indexes: []IndexIR{
					{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id", "email"}}, // PK changed!
				},
			},
		},
		Views: []ViewIR{
			{Name: "v_active_users", Definition: "SELECT id, email FROM users"},
			{Name: "v_new_view", Definition: "SELECT id FROM users WHERE age > 18"},
		},
		Triggers: []TriggerIR{
			{Name: "trg_users_ins", Table: "users", Timing: "BEFORE", Event: "INSERT", Statement: "SET NEW.updated_at = NOW()"},
		},
	}

	d := CompareSchemasWithOptions(current, desired, DiffOptions{})
	if d.Identical {
		t.Fatal("expected changes for narrowing email, changed PK, modified view, added view, and added trigger")
	}
	kinds := map[ChangeKind]Change{}
	for _, c := range d.Changes {
		kinds[c.Kind] = c
		// MySQL 5.7 int(11)/tinyint(4)/CURRENT_TIMESTAMP() must NOT produce false-positive modify_column!
		if c.Kind == ChangeModifyColumn && (c.Object == "id" || c.Object == "age" || c.Object == "updated_at") {
			t.Fatalf("unexpected MySQL 5.7/8.0 false-positive column diff: %+v", c)
		}
		if c.Kind == ChangeAddTable && c.Table == "v_new_view" {
			t.Fatal("views must never be rendered as CREATE TABLE")
		}
	}
	if mc, ok := kinds[ChangeModifyColumn]; !ok || mc.Object != "email" || !mc.Destructive {
		t.Fatalf("expected destructive varchar(255)->varchar(64) narrowing, got %+v", kinds[ChangeModifyColumn])
	}
	if pk, ok := kinds[ChangeModifyPrimary]; !ok || !pk.Destructive {
		t.Fatalf("expected destructive PK modification, got %+v", kinds[ChangeModifyPrimary])
	}
	if mv, ok := kinds[ChangeModifyView]; !ok || !strings.Contains(mv.DDL, "CREATE OR REPLACE VIEW") {
		t.Fatalf("expected CREATE OR REPLACE VIEW, got %+v", kinds[ChangeModifyView])
	}
	if av, ok := kinds[ChangeAddView]; !ok || av.Table != "v_new_view" {
		t.Fatalf("expected ChangeAddView for v_new_view, got %+v", kinds[ChangeAddView])
	}
	if at, ok := kinds[ChangeAddTrigger]; !ok || at.Object != "trg_users_ins" {
		t.Fatalf("expected ChangeAddTrigger, got %+v", kinds[ChangeAddTrigger])
	}

	script := RenderSyncScript("test", &d, nil, true)
	if !strings.Contains(script, "-- [DESTRUCTIVE]") {
		t.Fatalf("expected destructive statements to be commented out in sync script:\n%s", script)
	}
}

func TestCompareMigrationsBehindAndDiverged(t *testing.T) {
	source := &MigrationLedgerIR{
		LedgerKind: "flyway", Table: "flyway_schema_history",
		Applied: []MigrationEntryIR{
			{Version: "1", Description: "init", Checksum: "111", Success: true},
			{Version: "2", Description: "add_menu", Checksum: "222", Success: true},
			{Version: "3", Description: "add_dict", Checksum: "333", Success: true},
		},
	}
	targetBehind := &MigrationLedgerIR{
		LedgerKind: "flyway", Table: "flyway_schema_history",
		Applied: []MigrationEntryIR{
			{Version: "1", Description: "init", Checksum: "111", Success: true},
		},
	}
	behind := CompareMigrations(targetBehind, source)
	if behind.Status != "behind" || len(behind.MissingInTarget) != 2 {
		t.Fatalf("expected behind with 2 missing migrations, got %+v", behind)
	}

	targetTampered := &MigrationLedgerIR{
		LedgerKind: "flyway", Table: "flyway_schema_history",
		Applied: []MigrationEntryIR{
			{Version: "1", Description: "init", Checksum: "111", Success: true},
			{Version: "2", Description: "add_menu", Checksum: "999_TAMPERED", Success: true},
			{Version: "3", Description: "add_dict", Checksum: "333", Success: true},
		},
	}
	div := CompareMigrations(targetTampered, source)
	if div.Status != "diverged" || len(div.ChecksumMismatches) != 1 || div.ChecksumMismatches[0].Version != "2" {
		t.Fatalf("expected diverged on checksum tamper V2, got %+v", div)
	}
}

// ---------- In-Memory Mock DataChunkReader for Distributed DataDiff Verification ----------

type memChunkReader struct {
	engine  string
	keyCols []string
	cols    []string
	rows    []map[string]string
}

func (m *memChunkReader) effectiveCols(reqCols, ignore []string) ([]string, []string) {
	ign := map[string]bool{}
	for _, c := range ignore {
		ign[c] = true
	}
	base := m.cols
	if len(reqCols) > 0 {
		base = reqCols
	}
	var eff, redacted []string
	for _, c := range base {
		if ign[c] {
			continue
		}
		eff = append(eff, c)
		if IsSensitiveColumnName(c) {
			redacted = append(redacted, c)
		}
	}
	return eff, redacted
}

func (m *memChunkReader) rowHash(cols []string, row map[string]string) string {
	vals := make([]string, len(cols))
	for i, c := range cols {
		vals[i] = row[c]
	}
	raw, _ := json.Marshal(vals)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (m *memChunkReader) keyHash(keyCols []string, row map[string]string) string {
	kv := map[string]string{}
	for _, k := range keyCols {
		kv[k] = row[k]
	}
	sum := sha256.Sum256([]byte(EncodeCompositeKey(keyCols, kv)))
	return hex.EncodeToString(sum[:])
}

func (m *memChunkReader) Probe(_ context.Context, req DataProbeRequest) (*DataProbeResult, error) {
	eff, red := m.effectiveCols(req.Columns, req.IgnoreColumns)
	kind := "string"
	if len(req.KeyColumns) > 1 {
		kind = "composite"
	}
	var minI, maxI *int64
	if len(req.KeyColumns) == 1 && len(m.rows) > 0 {
		allInt := true
		var lo, hi int64
		for i, r := range m.rows {
			v, err := strconv.ParseInt(r[req.KeyColumns[0]], 10, 64)
			if err != nil {
				allInt = false
				break
			}
			if i == 0 || v < lo {
				lo = v
			}
			if i == 0 || v > hi {
				hi = v
			}
		}
		if allInt {
			kind = "int"
			minI, maxI = &lo, &hi
		}
	}
	return &DataProbeResult{
		Engine: m.engine, Table: req.Table, RowCount: int64(len(m.rows)),
		KeyKind: kind, MinIntKey: minI, MaxIntKey: maxI,
		EffectiveCols: eff, RedactedColumns: red,
	}, nil
}

func (m *memChunkReader) matchChunk(ch *ChunkSpec, keyCols []string, row map[string]string) bool {
	if ch == nil {
		return true
	}
	if ch.Kind == "int_range" {
		v, err := strconv.ParseInt(row[keyCols[0]], 10, 64)
		return err == nil && v >= ch.LowInt && v < ch.HighInt
	}
	return strings.HasPrefix(m.keyHash(keyCols, row), ch.HashPrefix)
}

func (m *memChunkReader) ChunkChecksums(_ context.Context, req DataChunkChecksumsRequest) ([]ChunkChecksum, error) {
	out := make([]ChunkChecksum, 0, len(req.Chunks))
	for _, ch := range req.Chunks {
		var cnt int64
		var xorVal, sumVal uint64
		for _, r := range m.rows {
			if !m.matchChunk(&ch, req.KeyColumns, r) {
				continue
			}
			cnt++
			hHex := m.rowHash(req.Columns, r)
			v, _ := strconv.ParseUint(hHex, 16, 64)
			xorVal ^= v
			sumVal += v
		}
		out = append(out, ChunkChecksum{
			ID:      ch.ID,
			Count:   cnt,
			XorHash: fmt.Sprintf("%016x", xorVal),
			SumHash: fmt.Sprintf("%016x", sumVal),
		})
	}
	return out, nil
}

func (m *memChunkReader) KeyDigests(_ context.Context, req DataKeyDigestsRequest) ([]KeyDigest, error) {
	var out []KeyDigest
	for _, r := range m.rows {
		if !m.matchChunk(req.Chunk, req.KeyColumns, r) {
			continue
		}
		kv := map[string]string{}
		for _, k := range req.KeyColumns {
			kv[k] = r[k]
		}
		out = append(out, KeyDigest{
			Key:       EncodeCompositeKey(req.KeyColumns, kv),
			KeyValues: kv,
			RowHash:   m.rowHash(req.Columns, r),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *memChunkReader) FetchRowsByKeys(_ context.Context, req DataFetchRowsRequest) ([]KeyedRow, error) {
	wanted := map[string]bool{}
	for _, kv := range req.Keys {
		wanted[EncodeCompositeKey(req.KeyColumns, kv)] = true
	}
	var out []KeyedRow
	for _, r := range m.rows {
		kv := map[string]string{}
		for _, k := range req.KeyColumns {
			kv[k] = r[k]
		}
		key := EncodeCompositeKey(req.KeyColumns, kv)
		if !wanted[key] {
			continue
		}
		vals := map[string]string{}
		for _, c := range req.Columns {
			vals[c] = r[c]
		}
		out = append(out, KeyedRow{Key: key, KeyValues: kv, Values: vals})
	}
	return out, nil
}

func TestDistributedDataDiffCompositeNaturalKeyRedactionAndSafeUpsert(t *testing.T) {
	cols := []string{"id", "dict_type", "dict_code", "label", "api_secret", "updated_at"}
	src := &memChunkReader{
		engine: "mysql", keyCols: []string{"dict_type", "dict_code"}, cols: cols,
		rows: []map[string]string{
			{"id": "101", "dict_type": "course", "dict_code": "ai", "label": "人工智能", "api_secret": "CANARY_SECRET_1", "updated_at": "2026-01-01"},
			{"id": "102", "dict_type": "course", "dict_code": "math", "label": "高等数学(新版)", "api_secret": "CANARY_SECRET_2", "updated_at": "2026-01-02"},
			{"id": "103", "dict_type": "role", "dict_code": "teacher", "label": "教师", "api_secret": "CANARY_SECRET_3", "updated_at": "2026-01-03"},
		},
	}
	// Note: drifted auto-increment IDs & updated_at! `ai` matches once id/updated_at ignored;
	// `math` has value mismatch; `teacher` is missing; `legacy` is extra in target.
	dst := &memChunkReader{
		engine: "mysql", keyCols: []string{"dict_type", "dict_code"}, cols: cols,
		rows: []map[string]string{
			{"id": "901", "dict_type": "course", "dict_code": "ai", "label": "人工智能", "api_secret": "CANARY_SECRET_1", "updated_at": "2026-05-05"},
			{"id": "902", "dict_type": "course", "dict_code": "math", "label": "高等数学", "api_secret": "CANARY_SECRET_2", "updated_at": "2026-05-05"},
			{"id": "909", "dict_type": "role", "dict_code": "legacy", "label": "旧角色", "api_secret": "CANARY_SECRET_9", "updated_at": "2026-05-05"},
		},
	}

	dd, err := CompareTableData(context.Background(), src, dst, DataDiffOptions{
		Engine:         "mysql",
		Table:          "sys_dict",
		KeyColumns:     []string{"dict_type", "dict_code"},
		IgnoreColumns:  []string{"id", "updated_at"},
		GenerateFix:    true,
		IncludeDeletes: false,
	})
	if err != nil {
		t.Fatalf("CompareTableData: %v", err)
	}
	if dd.Strategy != "key_digest" || dd.MissingCount != 1 || dd.MismatchCount != 1 || dd.ExtraCount != 1 {
		t.Fatalf("unexpected composite diff summary: %+v", dd)
	}
	raw, _ := json.Marshal(dd)
	if strings.Contains(string(raw), "CANARY_SECRET_") {
		t.Fatalf("sensitive column leaked into DataDiff output: %s", string(raw))
	}
	for _, d := range dd.Diffs {
		if d.Kind == DataDiffExtraInTarget && d.FixSQL != "" {
			t.Fatalf("DELETE FixSQL must not be emitted when IncludeDeletes=false: %+v", d)
		}
		if d.Kind == DataDiffMissingInTarget && !strings.Contains(d.FixSQL, "ON DUPLICATE KEY UPDATE") {
			t.Fatalf("expected idempotent MySQL UPSERT, got %q", d.FixSQL)
		}
	}
}

func TestDistributedDataDiffKAryMerkleBisection(t *testing.T) {
	cols := []string{"id", "val"}
	var srcRows, dstRows []map[string]string
	for i := 1; i <= 120; i++ {
		s := fmt.Sprintf("v-%d", i)
		d := s
		if i == 77 {
			d = "v-77-drifted"
		}
		srcRows = append(srcRows, map[string]string{"id": strconv.Itoa(i), "val": s})
		if i != 42 {
			dstRows = append(dstRows, map[string]string{"id": strconv.Itoa(i), "val": d})
		}
	}
	src := &memChunkReader{engine: "postgres", keyCols: []string{"id"}, cols: cols, rows: srcRows}
	dst := &memChunkReader{engine: "postgres", keyCols: []string{"id"}, cols: cols, rows: dstRows}

	dd, err := CompareTableData(context.Background(), src, dst, DataDiffOptions{
		Engine:             "postgres",
		Table:              "app_config",
		KeyColumns:         []string{"id"},
		KeyDigestThreshold: 20, // Force Merkle bisection!
		BranchFactor:       4,
		LeafSize:           10,
		GenerateFix:        true,
	})
	if err != nil {
		t.Fatalf("CompareTableData merkle: %v", err)
	}
	if dd.Strategy != "merkle_int" || dd.MissingCount != 1 || dd.MismatchCount != 1 || dd.ChunksMatched == 0 {
		t.Fatalf("unexpected merkle diff result: %+v", dd)
	}
	if !strings.Contains(dd.Diffs[0].FixSQL, "ON CONFLICT") {
		t.Fatalf("expected PostgreSQL ON CONFLICT upsert, got %q", dd.Diffs[0].FixSQL)
	}
}
