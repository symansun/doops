package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// auditPurgeSeedRow is one audit_events fixture row. tail is the raw text so a
// row can carry invalid JSON, which the terminal CTE must treat as {}.
type auditPurgeSeedRow struct {
	action        string
	status        string
	correlationID string
	tail          string
	startedAtMs   int64
}

const auditPurgeSeedInsertSQL = `INSERT INTO audit_events
	(action, status, tail, started_at_ms, started_at, correlation_id, scope_json, command_summary, error, ended_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, '', '', '')`

// auditPurgeParitySeeds builds the fixture that exercises every protection
// rule: active states, an abandoned controller admission, an admission with an
// empty correlation, an admission whose terminal row is not terminal yet, and a
// receipt row.
func auditPurgeParitySeeds(cutoff time.Time) ([]auditPurgeSeedRow, []int) {
	old := cutoff.Add(-time.Hour).UnixMilli()
	fresh := cutoff.Add(time.Hour).UnixMilli()
	seeds := []auditPurgeSeedRow{
		{action: "exec", status: "success", tail: `{}`, startedAtMs: old},                                                                                     // 0: ordinary completed -> deleted
		{action: "exec", status: "running", tail: `{}`, startedAtMs: old},                                                                                     // 1: live -> kept
		{action: "exec", status: "outcome_unknown", tail: `{}`, startedAtMs: old},                                                                             // 2: unresolved -> kept
		{action: "exec", status: "executing", tail: `{}`, startedAtMs: old},                                                                                   // 3: live -> kept
		{action: "agent:upgrade", status: "accepted", correlationID: "corr-ok", tail: `{"result":{"job":"job-1"}}`, startedAtMs: old},                         // 4: replaced admission -> deleted
		{action: "agent:upgrade", status: "success", correlationID: "corr-ok", tail: `{"result":{"job":"job-1","outcome":"succeeded"}}`, startedAtMs: old},    // 5: terminal -> deleted
		{action: "agent:upgrade", status: "accepted", correlationID: "corr-orphan", tail: `{"result":{"job":"job-2"}}`, startedAtMs: old},                     // 6: no terminal -> kept
		{action: "agent:upgrade", status: "accepted", correlationID: "", tail: `{"result":{"job":"job-3"}}`, startedAtMs: old},                                // 7: empty correlation -> kept
		{action: "agent:upgrade", status: "success", correlationID: "", tail: `{"result":{"job":"job-3","outcome":"succeeded"}}`, startedAtMs: old},           // 8: terminal -> deleted
		{action: "agent:upgrade", status: "accepted", correlationID: "corr-pending", tail: `{"result":{"job":"job-4"}}`, startedAtMs: old},                    // 9: terminal outcome not terminal -> kept
		{action: "agent:upgrade", status: "success", correlationID: "corr-pending", tail: `{"result":{"job":"job-4","outcome":"unknown"}}`, startedAtMs: old}, // 10: ordinary status -> deleted
		{action: "audit:purge", status: "success", tail: `{}`, startedAtMs: old},                                                                              // 11: receipt -> kept
		{action: "exec", status: "success", tail: `{}`, startedAtMs: fresh},                                                                                   // 12: newer than cutoff -> kept
		{action: "exec", status: "success", tail: `not json`, startedAtMs: old},                                                                               // 13: invalid tail -> deleted
		{action: "exec", status: "accepted", correlationID: "", tail: `{}`, startedAtMs: old},                                                                 // 14: ordinary accepted -> deleted by batch
	}
	return seeds, []int{0, 4, 5, 8, 10, 13, 14}
}

func openAuditPurgeSQLiteStore(t *testing.T) *GatewayStore {
	t.Helper()
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open SQLite purge store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func auditPurgeInsertSeeds(t *testing.T, db *sql.DB, rows []auditPurgeSeedRow, marker string) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		res, err := db.Exec(auditPurgeSeedInsertSQL, row.action, row.status, row.tail, row.startedAtMs, formatTime(time.UnixMilli(row.startedAtMs)), row.correlationID, marker)
		if err != nil {
			t.Fatalf("insert audit seed: %v", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("audit seed id: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func auditPurgeAllIDs(t *testing.T, db *sql.DB) []int64 {
	t.Helper()
	rows, err := db.Query(`SELECT id FROM audit_events ORDER BY id`)
	if err != nil {
		t.Fatalf("list audit ids: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan audit id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list audit ids: %v", err)
	}
	return ids
}

func auditPurgeRemoved(before, after []int64) []int64 {
	keep := make(map[int64]bool, len(after))
	for _, id := range after {
		keep[id] = true
	}
	var removed []int64
	for _, id := range before {
		if !keep[id] {
			removed = append(removed, id)
		}
	}
	return removed
}

func auditPurgeSorted(ids []int64) []int64 {
	out := append([]int64(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

type auditPurgeReceiptRow struct {
	ID     int64
	Status string
	Error  string
	Tail   string
}

func auditPurgeReadReceipts(t *testing.T, store *GatewayStore) []auditPurgeReceiptRow {
	t.Helper()
	rows, err := store.db.Query("SELECT id, status, error, tail FROM audit_events WHERE action = 'audit:purge' ORDER BY id")
	if err != nil {
		t.Fatalf("list audit purge receipts: %v", err)
	}
	defer rows.Close()
	var receipts []auditPurgeReceiptRow
	for rows.Next() {
		var row auditPurgeReceiptRow
		if err := rows.Scan(&row.ID, &row.Status, &row.Error, &row.Tail); err != nil {
			t.Fatalf("scan audit purge receipt: %v", err)
		}
		receipts = append(receipts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list audit purge receipts: %v", err)
	}
	return receipts
}

func auditPurgeReadReceipt(t *testing.T, store *GatewayStore, id int64) auditPurgeReceiptRow {
	t.Helper()
	var row auditPurgeReceiptRow
	row.ID = id
	err := store.db.QueryRow("SELECT status, error, tail FROM audit_events WHERE id = ?", id).Scan(&row.Status, &row.Error, &row.Tail)
	if err != nil {
		t.Fatalf("read audit purge receipt %d: %v", id, err)
	}
	return row
}

func auditPurgeDecodeReceipt(t *testing.T, row auditPurgeReceiptRow) auditPurgeReceipt {
	t.Helper()
	var receipt auditPurgeReceipt
	if err := json.Unmarshal([]byte(row.Tail), &receipt); err != nil {
		t.Fatalf("decode receipt %d tail %q: %v", row.ID, row.Tail, err)
	}
	return receipt
}

func TestAuditPurgeRepeatEmptyReceipt(t *testing.T) {
	previousPause := auditPurgePause
	auditPurgePause = func() {}
	t.Cleanup(func() { auditPurgePause = previousPause })

	store := openAuditPurgeSQLiteStore(t)
	cutoff := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	first, err := store.PurgeExpiredAudit(cutoff)
	if err != nil {
		t.Fatalf("first empty purge: %v (result=%+v)", err, first)
	}
	second, err := store.PurgeExpiredAudit(cutoff)
	if err != nil {
		t.Fatalf("second empty purge: %v (result=%+v)", err, second)
	}
	if first.Deleted != 0 || second.Deleted != 0 {
		t.Fatalf("empty purge deleted rows: first=%+v second=%+v", first, second)
	}
	receipts := auditPurgeReadReceipts(t, store)
	if len(receipts) != 2 {
		t.Fatalf("got %d audit:purge receipts, want 2: %+v", len(receipts), receipts)
	}
	for _, row := range receipts {
		if row.Status != "success" || row.Error != "" {
			t.Fatalf("receipt %d status=%q error=%q, want success with no error", row.ID, row.Status, row.Error)
		}
		if decoded := auditPurgeDecodeReceipt(t, row); decoded.Deleted != 0 {
			t.Fatalf("receipt %d tail deleted=%d, want 0", row.ID, decoded.Deleted)
		}
	}
	if receipts[0].ID != first.ReceiptID || receipts[1].ID != second.ReceiptID {
		t.Fatalf("receipt ids %d,%d do not match results %d,%d", receipts[0].ID, receipts[1].ID, first.ReceiptID, second.ReceiptID)
	}
}

func TestAuditPurgeFailureReceipt(t *testing.T) {
	previousPause := auditPurgePause
	auditPurgePause = func() {}
	t.Cleanup(func() { auditPurgePause = previousPause })

	store := openAuditPurgeSQLiteStore(t)
	cutoff := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	const total = AuditPurgeBatchSize + 1
	rows := make([]auditPurgeSeedRow, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, auditPurgeSeedRow{
			action:      "exec",
			status:      "accepted",
			tail:        "{}",
			startedAtMs: cutoff.Add(-2*time.Hour).UnixMilli() + int64(i),
		})
	}
	ids := auditPurgeInsertSeeds(t, store.db, rows, "int58-failure")
	marker := ids[len(ids)-1]
	installAuditPurgeFailureTrigger(t, store, marker)

	result, err := store.PurgeExpiredAudit(cutoff)
	if err == nil {
		t.Fatalf("purge succeeded despite the injected failure (result=%+v)", result)
	}
	if !strings.Contains(err.Error(), "injected purge failure") {
		t.Fatalf("purge error lost the trigger cause: %v", err)
	}
	if result.Deleted != AuditPurgeBatchSize || result.Batches != 1 {
		t.Fatalf("purge result=%+v, want deleted=%d batches=1", result, AuditPurgeBatchSize)
	}
	receipt := auditPurgeReadReceipt(t, store, result.ReceiptID)
	if receipt.Status != "error" || receipt.Error != "audit_purge_failed" {
		t.Fatalf("receipt status=%q error=%q, want error/audit_purge_failed (err=%v tail=%s)", receipt.Status, receipt.Error, err, receipt.Tail)
	}
	decoded := auditPurgeDecodeReceipt(t, receipt)
	if decoded.Deleted != AuditPurgeBatchSize || decoded.Batches != 1 {
		t.Fatalf("receipt tail=%+v, want deleted=%d batches=1", decoded, AuditPurgeBatchSize)
	}
	var markerRows int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE id = ?", marker).Scan(&markerRows); err != nil {
		t.Fatalf("count failed-batch marker: %v", err)
	}
	if markerRows != 1 {
		t.Fatalf("failed batch removed marker row %d", marker)
	}
	var ordinary int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = 'exec'").Scan(&ordinary); err != nil {
		t.Fatalf("count remaining exec rows: %v", err)
	}
	if ordinary != 1 {
		t.Fatalf("got %d remaining exec rows, want 1 (only the marker)", ordinary)
	}
}

func installAuditPurgeFailureTrigger(t *testing.T, store *GatewayStore, marker int64) {
	t.Helper()
	name := "audit_purge_fail_second_batch"
	statement := fmt.Sprintf("CREATE TRIGGER %s BEFORE DELETE ON audit_events WHEN OLD.id = %d BEGIN SELECT RAISE(FAIL, 'injected purge failure'); END", name, marker)
	if _, err := store.db.Exec(statement); err != nil {
		t.Fatalf("install purge failure trigger: %v\n%s", err, statement)
	}
	t.Cleanup(func() {
		_, _ = store.db.Exec("DROP TRIGGER IF EXISTS " + name)
	})
}
