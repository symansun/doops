package server

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// auditPurgeSeedRow is one audit_events fixture row. tail is the raw text so a
// row can carry invalid JSON, which the purge protection rules must tolerate.
type auditPurgeSeedRow struct {
	action        string
	status        string
	correlationID string
	tail          string
	startedAtMs   int64
}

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

func openAuditPurgeTestStore(t *testing.T) *testMongoStore {
	t.Helper()
	store := openTestGatewayStore(t)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func auditPurgeInsertSeeds(t *testing.T, store *testMongoStore, rows []auditPurgeSeedRow, marker string) []int64 {
	t.Helper()
	ctx := context.Background()
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		id, err := store.nextAuditEventID(ctx)
		if err != nil {
			t.Fatalf("audit seed id: %v", err)
		}
		startedText := formatTime(time.UnixMilli(row.startedAtMs).UTC())
		doc := bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "status", Value: row.status},
			{Key: "updated_at", Value: startedText},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: ""},
				{Key: "instance", Value: ""},
			}},
			{Key: "audit", Value: bson.D{
				{Key: "id", Value: id},
				{Key: "user_id", Value: ""},
				{Key: "username", Value: ""},
				{Key: "token_id", Value: ""},
				{Key: "token_name", Value: ""},
				{Key: "client_ip", Value: ""},
				{Key: "user_agent", Value: ""},
				{Key: "cluster", Value: ""},
				{Key: "instance", Value: ""},
				{Key: "credential_id", Value: ""},
				{Key: "credential_version_id", Value: ""},
				{Key: "credential_grant_id", Value: ""},
				{Key: "scope_json", Value: marker},
				{Key: "resource_version", Value: ""},
				{Key: "digest", Value: ""},
				{Key: "correlation_id", Value: row.correlationID},
				{Key: "action", Value: row.action},
				{Key: "session", Value: ""},
				{Key: "command_summary", Value: ""},
				{Key: "status", Value: row.status},
				{Key: "model", Value: ""},
				{Key: "error", Value: ""},
				{Key: "tail", Value: row.tail},
				{Key: "ended_at", Value: ""},
				{Key: "started_at_ms", Value: row.startedAtMs},
				{Key: "started_at", Value: startedText},
			}},
		}
		if _, err := store.Collection("audit_events").InsertOne(ctx, doc); err != nil {
			t.Fatalf("insert audit seed: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func auditPurgeAllIDs(t *testing.T, store *testMongoStore) []int64 {
	t.Helper()
	ctx := context.Background()
	cursor, err := store.Collection("audit_events").Find(
		ctx,
		bson.D{{Key: "kind", Value: "audit_event"}},
		options.Find().
			SetSort(bson.D{{Key: "audit.id", Value: 1}}).
			SetProjection(bson.D{{Key: "audit.id", Value: 1}}),
	)
	if err != nil {
		t.Fatalf("list audit ids: %v", err)
	}
	defer cursor.Close(ctx)
	var ids []int64
	for cursor.Next(ctx) {
		var doc struct {
			Audit struct {
				ID int64 `bson:"id"`
			} `bson:"audit"`
		}
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode audit id: %v", err)
		}
		ids = append(ids, doc.Audit.ID)
	}
	if err := cursor.Err(); err != nil {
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

func auditPurgeReadReceipts(t *testing.T, store *testMongoStore) []auditPurgeReceiptRow {
	t.Helper()
	ctx := context.Background()
	cursor, err := store.Collection("audit_events").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.action", Value: "audit:purge"},
		},
		options.Find().SetSort(bson.D{{Key: "audit.id", Value: 1}}),
	)
	if err != nil {
		t.Fatalf("list audit purge receipts: %v", err)
	}
	defer cursor.Close(ctx)
	var receipts []auditPurgeReceiptRow
	for cursor.Next(ctx) {
		var doc mongoAuditDoc
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode audit purge receipt: %v", err)
		}
		receipts = append(receipts, auditPurgeReceiptRow{
			ID:     doc.Audit.ID,
			Status: doc.Audit.Status,
			Error:  doc.Audit.Error,
			Tail:   doc.Audit.Tail,
		})
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("list audit purge receipts: %v", err)
	}
	return receipts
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

	store := openAuditPurgeTestStore(t)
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
