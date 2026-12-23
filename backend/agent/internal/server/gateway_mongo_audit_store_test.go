package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoAuditStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	if _, err := nilStore.StartAudit(AuditEvent{Action: ActionExec}); err == nil {
		t.Fatal("nil MongoGatewayStore StartAudit must fail closed")
	}
	if err := nilStore.FinishAudit(1, AuditFinish{Status: "success"}); err == nil {
		t.Fatal("nil MongoGatewayStore FinishAudit must fail closed")
	}
	if err := nilStore.FinishAudit(0, AuditFinish{Status: "success"}); err != nil {
		t.Fatalf("FinishAudit(0) must be a no-op, got %v", err)
	}
	if err := nilStore.FinishAudit(-1, AuditFinish{Status: "success"}); err == nil {
		t.Fatal("FinishAudit(-1) must reject invalid audit ID")
	}
	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.StartAudit(AuditEvent{Action: ActionExec}); err == nil {
		t.Fatal("uninitialized MongoGatewayStore StartAudit must fail closed")
	}
}

func TestGatewayMongoAuditPrepareStartAndFinishSanitization(t *testing.T) {
	started := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	doc, err := prepareMongoAuditStartDoc(42, AuditEvent{
		UserID:         "usr_1",
		Username:       "alice",
		Action:         ActionExec,
		Cluster:        "prod-east",
		Instance:       "app-node",
		Session:        "sess-1",
		CommandSummary: "kubectl get pods",
		StartedAt:      started,
	})
	if err != nil {
		t.Fatalf("prepareMongoAuditStartDoc: %v", err)
	}
	if doc.ID != 42 {
		t.Fatalf("doc.ID = %d, want 42", doc.ID)
	}
	raw, err := bson.MarshalExtJSON(doc.Doc, false, false)
	if err != nil {
		t.Fatalf("marshal start doc: %v", err)
	}
	text := string(raw)
	for _, want := range []string{`"kind":"audit_event"`, `"status":"running"`, `"id":42`, `"cluster":"prod-east"`, `"instance":"app-node"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("start doc missing %s: %s", want, text)
		}
	}

	finish, updateDoc, err := prepareMongoAuditFinishUpdate(AuditFinish{
		Error:    "upstream failed: Authorization: Bearer secret-canary-value",
		BytesIn:  128,
		BytesOut: 256,
		Model:    " deepseek ",
	})
	if err != nil {
		t.Fatalf("prepareMongoAuditFinishUpdate: %v", err)
	}
	if finish.Status != "error" {
		t.Fatalf("finish.Status = %q, want error when Error is non-empty", finish.Status)
	}
	updateRaw, err := bson.MarshalExtJSON(updateDoc, false, false)
	if err != nil {
		t.Fatalf("marshal update doc: %v", err)
	}
	if strings.Contains(string(updateRaw), "secret-canary-value") {
		t.Fatalf("finish update leaked secret canary: %s", updateRaw)
	}
}

func TestGatewayMongoAuditStoreStartAndFinishIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)

	id, err := store.StartAudit(AuditEvent{
		UserID:         "usr_mongo",
		Username:       "mongo-tester",
		Action:         ActionExec,
		Cluster:        "dev",
		Instance:       "local",
		Session:        "sess-mongo-audit",
		CommandSummary: "echo ok",
	})
	if err != nil {
		t.Fatalf("StartAudit: %v", err)
	}
	if id != 1 {
		t.Fatalf("first StartAudit ID = %d, want 1", id)
	}
	if err := store.FinishAudit(id, AuditFinish{
		Status:   "success",
		BytesIn:  7,
		BytesOut: 3,
	}); err != nil {
		t.Fatalf("FinishAudit: %v", err)
	}
	// Idempotent terminal finish succeeds, conflicting terminal state fails closed.
	if err := store.FinishAudit(id, AuditFinish{Status: "success"}); err != nil {
		t.Fatalf("idempotent FinishAudit: %v", err)
	}
	if err := store.FinishAudit(id, AuditFinish{Status: "error", Error: "late error"}); !errors.Is(err, errAuditTerminalConflict) {
		t.Fatalf("conflicting terminal FinishAudit err = %v, want errAuditTerminalConflict", err)
	}
}
