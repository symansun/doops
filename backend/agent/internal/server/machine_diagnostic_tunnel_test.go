package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// The reverse connection, enrollment, HTTP routes and MongoDB store are real.
// Only the Linux host's published evidence is a fixture.
func TestMachineDiagnosticsClaimedTunnel(t *testing.T) {
	f, file, at := machineDiagnosticFixture(t)
	ctx := context.Background()
	t.Setenv("DOOPS_AGENT_MACHINE_DIAGNOSTICS_ROOT", os.Getenv("DOOPS_MACHINE_DIAGNOSTICS_ROOT"))
	t.Setenv("DOOPS_MACHINE_DIAGNOSTICS_ROOT", "")
	if _, err := f.store.Collection("assets").DeleteMany(ctx, bson.D{{Key: "kind", Value: "machine_diagnostic_binding"}}); err != nil {
		t.Fatal(err)
	}
	reader := f.user(t, "diag-reader", ScopeGrant{Cluster: "east", Instance: "a"})
	admin := f.user(t, "diag-admin", ScopeGrant{Cluster: "east", Instance: "a"})
	adminAuth, err := f.store.VerifyUserToken(admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetUserAdmin(adminAuth.UserID, true); err != nil {
		t.Fatal(err)
	}
	const path = "/v1/assets/machine-diagnostics"
	const query = path + "?asset_id=host1&cluster=east&instance=a&range=1h"
	const refresh = `{"action":"refresh","asset_id":"host1","cluster":"east","instance":"a"}`
	fp := strings.Repeat("a", 64)
	bind := `{"action":"bind","asset_id":"host1","cluster":"east","instance":"a","host_sha256":"` + fp + `"}`
	f.http(t, reader, "POST", path, bind, 403)
	f.http(t, admin, "POST", path, bind, 409)
	enroll, err := f.store.CreateAgentEnrollment("east", "a")
	if err != nil {
		t.Fatal(err)
	}
	connect := func() *GatewayAgent {
		prior := f.hub.getAgent("east", "a")
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/v1/agent/connect?cluster=east&instance=a", http.Header{"Authorization": {"Bearer " + enroll.Plaintext}})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); NewGateway().ServeGatewayWebSocketConnWithReady(conn, "machine-diag", nil) }()
		t.Cleanup(func() { conn.Close(); <-done })
		requireEventually(t, 3*time.Second, func() bool { a := f.hub.getAgent("east", "a"); return a != nil && a != prior && a.TokenID == enroll.ID })
		return f.hub.getAgent("east", "a")
	}
	first := connect()
	f.http(t, admin, "POST", path, strings.Replace(bind, fp, strings.Repeat("c", 64), 1), 409)
	if body := f.http(t, admin, "GET", query, "", 200); !strings.Contains(string(body), "binding_missing") {
		t.Fatalf("bad fingerprint created a binding: %s", body)
	}
	// Two simultaneous confirmations produce exactly one binding and one successful audit.
	statuses := make(chan int, 2)
	for range 2 {
		go func() {
			req, _ := http.NewRequest("POST", f.server.URL+path, strings.NewReader(bind))
			req.Header.Set("Authorization", "Bearer "+admin.Plaintext)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				statuses <- 0
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	a, b := <-statuses, <-statuses
	if !(a == 200 && b == 409 || a == 409 && b == 200) {
		t.Fatalf("concurrent binding HTTP %d %d", a, b)
	}
	if body := f.http(t, reader, "POST", path, refresh, 200); !strings.Contains(string(body), `"new_sample":false`) {
		t.Fatalf("replayed evidence: %s", body)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var sample diagnosticSample
	if err = json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	publish := func(stamp int64) {
		sample.At = stamp
		data, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(filepath.Dir(file), strconv.FormatInt(stamp/60000%diagSlots, 10)+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// An older payload of the same minute may never replace newer evidence.
	publish(at - 1)
	f.http(t, reader, "POST", path, refresh, 409)
	publish(at)
	second := connect()
	if first.Generation >= second.Generation {
		t.Fatal("generation did not advance")
	}
	publish(time.Now().UnixMilli())
	f.http(t, reader, "POST", path, refresh, 200)
	if b := string(f.http(t, reader, "GET", query, "", 200)); !strings.Contains(b, `"generation":`+strconv.FormatUint(second.Generation, 10)) || strings.Contains(b, fp) {
		t.Fatalf("invalid sample provenance: %s", b)
	}
	if err = f.store.RevokeAgentEnrollment(enroll.ID); err != nil {
		t.Fatal(err)
	}
	f.http(t, reader, "POST", path, refresh, 409)
	readerAuth, err := f.store.VerifyUserToken(reader.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: readerAuth.UserID},
	}); err != nil {
		t.Fatal(err)
	}
	f.http(t, reader, "GET", query, "", 403)
	f.http(t, reader, "POST", path, refresh, 403)
	if err = f.store.MarkAgentOnline(AgentStatus{Cluster: "east", Instance: "b"}); err != nil {
		t.Fatal(err)
	}
	f.http(t, admin, "POST", "/v1/assets/machines", `{"action":"update","expected_revision":1,"machine":{"asset_id":"host1","name":"Host One","kind":"physical","cluster":"east","instance":"b"}}`, 200)
	n, err := f.store.Collection("assets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"machine_diagnostic_binding", "machine_diagnostic_sample"}}}},
	})
	if err != nil || n != 0 {
		t.Fatalf("rebind retained evidence: %d %v", n, err)
	}
	events, err := f.store.ListAuditFiltered(AuditFilter{Session: "machine-diagnostic", Status: "success", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	audited := 0
	for _, ev := range events {
		if strings.HasPrefix(ev.CommandSummary, "host1 generation=") {
			audited++
		}
	}
	if audited != 3 {
		t.Fatalf("missing successful audit %d", audited)
	}
}
