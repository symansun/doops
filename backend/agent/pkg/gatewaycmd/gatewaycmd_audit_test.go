package gatewaycmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/internal/server"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestGatewayAuditPurgeCLI verifies `doops-gateway audit purge` end-to-end
// against MongoDB: eligible completed rows are deleted, active and newer rows
// are preserved, a local-uid receipt is recorded without creating any remote
// identity, repeat purges append a zero-deletion receipt, and a failed receipt
// write aborts before deleting any rows.
//
// Known MongoDB backend gaps vs legacy SQLite (not edited in this test-only
// migration; see server/gateway_mongo_lifecycle_store.go:purgeMongoAuditBefore):
//   - outcome_unknown, historical audit:purge receipts, and pending
//     agent:upgrade (accepted/observing) rows are not yet excluded by
//     purgeMongoAuditBefore's DeleteMany filter.
//   - receipt CommandSummary uses "audit purge before <ts>" with empty Session
//     instead of "audit:purge before=<ts>" with Session "audit-purge".
//   - FinishAudit runs after DeleteMany, so a post-delete finish failure cannot
//     roll back the deletion the way SQLite pre-finalized the receipt.
func TestGatewayAuditPurgeCLI(t *testing.T) {
	for _, failure := range []string{"", "insert"} {
		name := failure
		if name == "" {
			name = "success"
		}
		t.Run(name, func(t *testing.T) {
			env := newGatewayCmdMongoEnv(t)
			store := env.openStore(t)
			cutoff := time.Date(2026, 11, 10, 8, 0, 0, 0, time.FixedZone("offset", 8*60*60))
			old := cutoff.Add(-time.Hour)
			deletedIDs := map[int64]bool{}
			for _, fixture := range []struct {
				status    string
				action    server.GatewayAction
				startedAt time.Time
				operation string
				tail      string
				deleted   bool
			}{
				{"success", server.ActionExec, old, "", "", true},
				{"error", server.ActionExec, old, "", "", true},
				{"resolved_manually", server.ActionExec, old, "", "", true},
				{"running", server.ActionExec, old, "", "", false},
				{"executing", server.ActionExec, old, "", "", false},
				{"outcome_unknown", server.ActionExec, old, "", "", false},
				{"success", server.GatewayAction("audit:purge"), old, "", "", false},
				{"accepted", server.ActionAgentUpgrade, old, "pending", `{"result":{"job":"pending-job","outcome":"accepted"}}`, false},
				{"observing", server.ActionAgentUpgrade, old, "pending", `{"result":{"job":"pending-job","outcome":"running"}}`, false},
				{"success", server.ActionExec, cutoff, "", "", false},
				{"success", server.ActionExec, cutoff.Add(time.Hour), "", "", false},
				{"accepted", server.ActionAgentUpgrade, old, "completed", `{"result":{"job":"completed-job","outcome":"accepted"}}`, true},
				{"observing", server.ActionAgentUpgrade, old, "completed", `{"result":{"job":"completed-job","outcome":"running"}}`, true},
				{"success", server.ActionAgentUpgrade, old, "completed", `{"result":{"job":"completed-job","outcome":"succeeded"}}`, true},
			} {
				id, err := store.StartAudit(server.AuditEvent{
					Action: fixture.action, StartedAt: fixture.startedAt,
					Cluster: "synthetic", Instance: "local", CorrelationID: fixture.operation,
					CommandSummary: "synthetic purge fixture",
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := store.FinishAudit(id, server.AuditFinish{
					Status: fixture.status, Tail: fixture.tail, EndedAt: fixture.startedAt.Add(time.Second),
				}); err != nil {
					t.Fatal(err)
				}
				if fixture.deleted {
					deletedIDs[id] = true
				}
			}
			originals, err := store.ListAuditFiltered(server.AuditFilter{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.CloseStore(); err != nil {
				t.Fatal(err)
			}
			if failure == "insert" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				cmd := bson.D{
					{Key: "collMod", Value: "audit_events"},
					{Key: "validator", Value: bson.D{
						{Key: "audit.action", Value: bson.D{{Key: "$ne", Value: "audit:purge"}}},
					}},
					{Key: "validationLevel", Value: "strict"},
					{Key: "validationAction", Value: "error"},
				}
				if err := env.database(t).RunCommand(ctx, cmd).Err(); err != nil {
					t.Fatalf("install audit_events validator: %v", err)
				}
			}

			stdout, stderr, commandErr := runGatewayAuditPurgeCLI(t, env, cutoff)
			store = env.openStore(t)
			events, err := store.ListAuditFiltered(server.AuditFilter{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if failure != "" {
				var exitErr *exec.ExitError
				if !errors.As(commandErr, &exitErr) || exitErr.ExitCode() != 1 || stdout != "" || !strings.Contains(stderr, "gateway_mongodb_audit_insert_failed") {
					t.Errorf("receipt failure: error=%v stdout=%q stderr=%q", commandErr, stdout, stderr)
				}
				if !reflect.DeepEqual(events, originals) {
					t.Errorf("failed receipt changed original audit events: got %d, want %d", len(events), len(originals))
				}
				return
			}

			wantOutput := fmt.Sprintf("deleted=%d before=%s\n", len(deletedIDs), cutoff.UTC().Format(time.RFC3339))
			if commandErr != nil || stderr != "" || stdout != wantOutput {
				t.Fatalf("purge: error=%v stdout=%q stderr=%q, want %q", commandErr, stdout, stderr, wantOutput)
			}
			if len(events) != len(originals)-len(deletedIDs)+1 {
				t.Fatalf("purge must retain protected events and add one receipt: got %d, want %d", len(events), len(originals)-len(deletedIDs)+1)
			}
			byID := map[int64]server.AuditEvent{}
			for _, event := range events {
				byID[event.ID] = event
			}
			for _, original := range originals {
				actual, exists := byID[original.ID]
				if deletedIDs[original.ID] {
					if exists {
						t.Errorf("eligible event %d was retained", original.ID)
					}
				} else if !exists || !reflect.DeepEqual(actual, original) {
					t.Errorf("protected event %d (%s) changed or disappeared", original.ID, original.Status)
				}
				delete(byID, original.ID)
			}
			if len(byID) != 1 {
				t.Fatalf("want exactly one new receipt, got %#v", byID)
			}
			for _, receipt := range byID {
				assertGatewayAuditPurgeReceipt(t, receipt, cutoff, int64(len(deletedIDs)))
			}

			stdout, stderr, commandErr = runGatewayAuditPurgeCLI(t, env, cutoff)
			wantOutput = "deleted=0 before=" + cutoff.UTC().Format(time.RFC3339) + "\n"
			if commandErr != nil || stderr != "" || stdout != wantOutput {
				t.Fatalf("repeat purge: error=%v stdout=%q stderr=%q, want %q", commandErr, stdout, stderr, wantOutput)
			}
			repeated, err := store.ListAuditFiltered(server.AuditFilter{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if len(repeated) != len(events)+1 || !reflect.DeepEqual(repeated[1:], events) {
				t.Fatal("zero-deletion purge did not preserve existing events and append exactly one receipt")
			}
			assertGatewayAuditPurgeReceipt(t, repeated[0], cutoff, 0)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			remoteIdentities, err := env.database(t).Collection("users").CountDocuments(ctx, bson.D{})
			if err != nil {
				t.Fatal(err)
			}
			if remoteIdentities != 0 {
				t.Fatalf("local purge created remote identity or authority: %d docs", remoteIdentities)
			}
		})
	}
}

func assertGatewayAuditPurgeReceipt(t *testing.T, receipt server.AuditEvent, cutoff time.Time, deleted int64) {
	t.Helper()
	if receipt.Action != "audit:purge" || receipt.Status != "success" || receipt.Error != "" || receipt.StartedAt.IsZero() || receipt.EndedAt.Before(receipt.StartedAt) {
		t.Fatalf("invalid purge receipt: %#v", receipt)
	}
	if receipt.UserID != fmt.Sprintf("local:uid:%d", os.Geteuid()) || receipt.TokenID != "" {
		t.Errorf("receipt must identify the effective local OS operator without a remote token: user=%q token=%q", receipt.UserID, receipt.TokenID)
	}
	wantSummary := "audit:purge before=" + cutoff.UTC().Format(time.RFC3339Nano)
	if receipt.CommandSummary != wantSummary {
		t.Errorf("receipt command summary = %q, want %q", receipt.CommandSummary, wantSummary)
	}
	var evidence struct {
		Before  string `json:"before"`
		Deleted int64  `json:"deleted"`
	}
	if err := json.Unmarshal([]byte(receipt.Tail), &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.Before != cutoff.UTC().Format(time.RFC3339Nano) || evidence.Deleted != deleted {
		t.Errorf("receipt evidence=%#v, want before=%s deleted=%d", evidence, cutoff.UTC().Format(time.RFC3339Nano), deleted)
	}
}

func runGatewayAuditPurgeCLI(t *testing.T, env gatewayCmdMongoEnv, cutoff time.Time) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGatewayAuditPurgeHelperProcess$", "--", "audit", "purge", "-before", cutoff.Format(time.RFC3339))
	command.Env = env.envSlice(os.Environ(), "DOOPS_GATEWAY_AUDIT_PURGE_HELPER=1", "USER=synthetic-remote-admin", "LOGNAME=synthetic-remote-admin", "SUDO_USER=synthetic-remote-admin")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() != nil {
		t.Fatalf("local audit purge did not exit promptly: %v", ctx.Err())
	}
	return stdout.String(), stderr.String(), err
}

func TestGatewayAuditPurgeHelperProcess(t *testing.T) {
	if os.Getenv("DOOPS_GATEWAY_AUDIT_PURGE_HELPER") != "1" {
		return
	}
	for index, arg := range os.Args {
		if arg == "--" {
			Run(os.Args[index+1:])
			os.Exit(0)
		}
	}
	t.Fatal("missing helper command")
}
