package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"
)

// completedOnlyIndexes is what deleteCompletedAuditSQL removes from the shared
// audit purge fixture: expired ordinary rows plus upgrade rows whose terminal
// evidence exists in the same snapshot. Row 14 (accepted, no terminal row) is
// left for the batch statement, so it must survive this path.
var completedOnlyIndexes = []int{0, 4, 5, 8, 10, 13}

func auditDeleteSurvivors(t *testing.T, store *GatewayStore, ids []int64, indexes []int) {
	t.Helper()
	for _, index := range indexes {
		var count int
		if err := store.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE id = ?", ids[index]).Scan(&count); err != nil {
			t.Fatalf("count audit row %d: %v", ids[index], err)
		}
		if count != 1 {
			t.Fatalf("audit row %d (index %d) must survive, remaining=%d", ids[index], index, count)
		}
	}
}

func TestDeleteAuditBefore(t *testing.T) {
	store := openAuditPurgeSQLiteStore(t)
	cutoff := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	seeds, _ := auditPurgeParitySeeds(cutoff)

	ids := auditPurgeInsertSeeds(t, store.db, seeds, "int41-delete")
	count, err := store.DeleteAuditBefore(cutoff)
	if err != nil {
		t.Fatalf("DeleteAuditBefore: %v", err)
	}
	removed := auditPurgeSorted(auditPurgeRemoved(ids, auditPurgeAllIDs(t, store.db)))

	want := make([]int64, 0, len(completedOnlyIndexes))
	for _, index := range completedOnlyIndexes {
		want = append(want, ids[index])
	}
	want = auditPurgeSorted(want)

	if !reflect.DeepEqual(removed, want) {
		t.Fatalf("DeleteAuditBefore deleted %v, want %v", removed, want)
	}
	if count != int64(len(want)) {
		t.Fatalf("affected rows=%d, want %d", count, len(want))
	}
	// 1 running, 2 outcome_unknown, 3 executing are live or unresolved.
	auditDeleteSurvivors(t, store, ids, []int{1, 2, 3, 6, 7, 9, 11, 12, 14})
}

func TestAuditPurgeHTTP(t *testing.T) {
	previousPause := auditPurgePause
	auditPurgePause = func() {}
	t.Cleanup(func() { auditPurgePause = previousPause })

	store := openAuditPurgeSQLiteStore(t)
	cutoff := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	seeds, purgeIndexes := auditPurgeParitySeeds(cutoff)

	hub := NewGatewayHub(store, GatewayHubOptions{AgentLease: time.Minute, AllowOpenAgentRegistration: true})
	defer hub.CloseTunnels()
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()

	ids := auditPurgeInsertSeeds(t, store.db, seeds, "int41-http")
	admin, err := store.CreateUser("admin")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("grant admin: %v", err)
	}
	token, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: admin.ID, Name: "admin"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	request, err := http.NewRequest(http.MethodDelete, server.URL+"/v1/audit?before="+url.QueryEscape(cutoff.Format(time.RFC3339Nano)), nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token.Plaintext)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("HTTP purge: %v", err)
	}
	var payload auditPurgeResponse
	decodeErr := json.NewDecoder(response.Body).Decode(&payload)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("HTTP purge status=%d, want 200", response.StatusCode)
	}
	if decodeErr != nil {
		t.Fatalf("decode purge response: %v", decodeErr)
	}

	removed := auditPurgeSorted(auditPurgeRemoved(ids, auditPurgeAllIDs(t, store.db)))
	want := make([]int64, 0, len(purgeIndexes))
	for _, index := range purgeIndexes {
		want = append(want, ids[index])
	}
	want = auditPurgeSorted(want)

	if !reflect.DeepEqual(removed, want) {
		t.Fatalf("HTTP purge deleted %v, want %v", removed, want)
	}
	if payload.Deleted != int64(len(want)) {
		t.Fatalf("HTTP purge count=%d, want %d", payload.Deleted, len(want))
	}
	auditDeleteSurvivors(t, store, ids, []int{1, 2, 3, 6, 7, 9, 11, 12})
}
