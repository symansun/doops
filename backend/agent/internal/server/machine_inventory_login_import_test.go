package server

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const syntheticLogin = "synthetic-login-canary"

func newLoginImportFixture(t *testing.T) *machineFixture {
	t.Helper()
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "synthetic inventory test key")
	return newMachineFixture(t)
}

func (f *machineFixture) checkLoginImportCount(t *testing.T, collection string, filter bson.D, want int64) {
	t.Helper()
	got, err := f.store.Collection(collection).CountDocuments(context.Background(), filter)
	if err != nil || got != want {
		t.Fatalf("%s count(%v) = %d, want %d (%v)", collection, filter, got, want, err)
	}
}

func TestMachineInventoryLoginImportRetiredWith400AndHistoricalReceiptReadable(t *testing.T) {
	f := newLoginImportFixture(t)
	const csv = "asset_id,name,kind,username,password\nguest,Guest,vm,ops," + syntheticLogin + "\n"

	for _, action := range []string{"preview", "import"} {
		req := map[string]string{"action": action, "scope": machineLoginScope, "csv": csv}
		if action == "import" {
			req["preview_token"] = strings.Repeat("a", 64)
		}
		// Non-admin remains forbidden (403); admin receives 400 machine_login_import_retired.
		f.request(t, f.user, "POST", "", req, 403)
		data := f.request(t, f.admin, "POST", "", req, 400)
		if strings.Contains(string(data), syntheticLogin) || strings.Contains(string(data), inventoryBatchID(csv)) {
			t.Fatal("credential material or unkeyed CSV fingerprint leaked in response")
		}
		var failure doopsErrorResponse
		if err := json.Unmarshal(data, &failure); err != nil || failure.Code != "machine_login_import_retired" {
			t.Fatalf("action=%s: expected machine_login_import_retired, got %s", action, data)
		}
	}

	f.checkLoginImportCount(t, "assets", bson.D{{Key: "kind", Value: "inventory_machine"}}, 0)
	f.checkLoginImportCount(t, "assets", bson.D{{Key: "kind", Value: "inventory_import_attempt"}}, 0)
	f.checkLoginImportCount(t, "credentials", bson.D{{Key: "kind", Value: "inventory_machine_login_account"}}, 0)
	f.checkLoginImportCount(t, "credentials", bson.D{{Key: "kind", Value: "credential"}}, 0)

	events, err := f.store.ListAudit(100)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(events)
	if err != nil || strings.Contains(string(encoded), syntheticLogin) || strings.Contains(string(encoded), inventoryBatchID(csv)) {
		t.Fatal("credential material leaked into audit events")
	}

	// Historical receipts imported prior to retirement must remain readable via GET ?batch_id=...
	auditID, err := f.store.StartAudit(AuditEvent{Action: "inventory:machine:import", Session: "legacy-receipt"})
	if err != nil {
		t.Fatal(err)
	}
	expectedOne, existingZero := 1, 0
	historical := inventoryBatch{
		inventoryBatchContent: inventoryBatchContent{
			BatchID:   strings.Repeat("b", 64),
			AttemptID: auditID,
			Rows: []inventoryRowResult{{
				Line: 2, AssetID: "guest", Status: "imported", Code: "asset_imported",
				Message: "asset registered", CredentialStatus: "saved",
			}},
		},
		Scope: machineLoginScope,
		CredentialResult: inventoryCredentialResult{
			Status: "saved", Saved: 1, Expected: &expectedOne, Existing: &existingZero,
		},
	}
	rawReceipt, err := json.Marshal(historical)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Collection("assets").InsertOne(context.Background(), mongoInventoryImportAttemptDoc{
		ID:        "inventory_import_attempt:" + historical.BatchID + ":" + strconv.FormatInt(historical.AttemptID, 10),
		Kind:      "inventory_import_attempt",
		UpdatedAt: formatTime(time.Now().UTC()),
		Attempt: mongoInventoryImportAttemptRecord{
			BatchID:   historical.BatchID,
			AttemptID: historical.AttemptID,
			Receipt:   string(rawReceipt),
		},
	}); err != nil {
		t.Fatal(err)
	}

	query := fmt.Sprintf("?batch_id=%s&attempt_id=%d", historical.BatchID, historical.AttemptID)
	f.request(t, f.user, "GET", query, nil, 403)
	var readback inventoryBatch
	got := f.request(t, f.admin, "GET", query, nil, 200)
	if err := json.Unmarshal(got, &readback); err != nil || !reflect.DeepEqual(readback, historical) {
		t.Fatalf("historical receipt readback mismatch: got=%s", got)
	}
}
