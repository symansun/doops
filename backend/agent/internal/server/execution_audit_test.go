package server

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func openExecutionAuditTestStore(t *testing.T, _ ...string) *testMongoStore {
	t.Helper()
	store := openTestGatewayStore(t)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func startExecutionAuditTestEvent(t *testing.T, store *testMongoStore, event AuditEvent) int64 {
	t.Helper()
	id, err := store.StartAudit(event)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func executionAuditTestEvent(t *testing.T, store *testMongoStore, id int64) AuditEvent {
	t.Helper()
	events, err := store.ListAuditFiltered(AuditFilter{BeforeID: id + 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].ID != id {
		t.Fatalf("audit %d missing: %#v", id, events)
	}
	return events[0]
}

func executionAuditTestCount(t *testing.T, store *testMongoStore) int {
	t.Helper()
	count, err := store.Collection("audit_events").CountDocuments(
		context.Background(),
		bson.D{{Key: "kind", Value: "audit_event"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return int(count)
}

func TestExecutionAuditDispatchAndRecoverySurviveReopen(t *testing.T) {
	store := openTestGatewayStoreDedicated(t, "", "", false)
	t.Cleanup(func() { _ = store.Close() })
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	id := startExecutionAuditTestEvent(t, store, AuditEvent{
		UserID: "operator", TokenID: "operator-token", Cluster: "cluster-a",
		Instance: "agent-a", Action: ActionExec, Session: "repair-1",
		CommandSummary: "restart test workload", CorrelationID: "request-1",
		StartedAt: started,
	})
	running := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "running"})
	completed := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "success"})
	unknown := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "outcome_unknown"})
	before := executionAuditTestEvent(t, store, id)
	if err := store.MarkExecutionDispatched(id); err != nil {
		t.Fatal(err)
	}
	before.Status = "executing"
	if got := executionAuditTestEvent(t, store, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("dispatch changed audit evidence: %#v", got)
	}
	if _, err := store.Collection("audit_events").UpdateOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "audit_event"}, {Key: "audit.id", Value: id}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "audit.error", Value: "transport disconnected"},
			{Key: "audit.tail", Value: "partial output"},
			{Key: "audit.bytes_out", Value: int64(42)},
		}}},
	); err != nil {
		t.Fatal(err)
	}
	unknownBefore := executionAuditTestEvent(t, store, unknown)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = reopenTestGatewayStore(t, store, false)
	t.Cleanup(func() { _ = store.Close() })
	unresolved, err := store.UnresolvedExecutions("cluster-a", "agent-a")
	if err != nil || len(unresolved) != 1 || unresolved[0].ID != id || unresolved[0].Status != "executing" {
		t.Fatalf("dispatched execution did not persist: %#v, %v", unresolved, err)
	}
	recoveryStarted := time.Now().UTC()
	if err := store.RecoverInterruptedExecutions(); err != nil {
		t.Fatal(err)
	}
	recovered := executionAuditTestEvent(t, store, id)
	if recovered.Status != "outcome_unknown" || !strings.Contains(recovered.Error, "gateway restarted") ||
		!strings.Contains(recovered.Error, "transport disconnected") ||
		recovered.EndedAt.Before(recoveryStarted) || recovered.EndedAt.After(time.Now().UTC()) {
		t.Fatalf("incorrect recovery: %#v", recovered)
	}
	before.Status = recovered.Status
	before.Error = recovered.Error
	before.EndedAt = recovered.EndedAt
	before.Tail = "partial output"
	before.BytesOut = 42
	if !reflect.DeepEqual(recovered, before) {
		t.Fatalf("recovery changed original evidence: %#v", recovered)
	}
	if got := executionAuditTestEvent(t, store, running); got.Status != "error" ||
		got.Error != interruptedAdmissionError || got.EndedAt.IsZero() {
		t.Fatalf("undispatched audit changed: %#v", got)
	}
	if got := executionAuditTestEvent(t, store, completed); got.Status != "success" {
		t.Fatalf("completed audit changed: %#v", got)
	}
	if got := executionAuditTestEvent(t, store, unknown); !reflect.DeepEqual(got, unknownBefore) {
		t.Fatalf("previously unknown audit changed: %#v", got)
	}
	if err := store.RecoverInterruptedExecutions(); err != nil {
		t.Fatal(err)
	}
	if got := executionAuditTestEvent(t, store, id); !reflect.DeepEqual(got, recovered) {
		t.Fatalf("recovery is not idempotent: %#v", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = reopenTestGatewayStore(t, store, false)
	t.Cleanup(func() { _ = store.Close() })
	if got := executionAuditTestEvent(t, store, id); !reflect.DeepEqual(got, recovered) {
		t.Fatalf("recovery did not persist: %#v", got)
	}
	if executionAuditTestCount(t, store) != 4 {
		t.Fatal("dispatch or recovery replaced/duplicated audit events")
	}
}

func TestRecoverInterruptedMonitorRunsClosesOnlyStaleRows(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	oldStarted := now.Add(-monitorScheduleRunTimeout - time.Minute)
	recentStarted := now.Add(-monitorScheduleRunTimeout + time.Minute)
	schedDoc := buildMongoMonitorScheduleDoc(monitorScheduleRecord{
		ID:         "sched-recovery",
		Name:       "recovery",
		Enabled:    true,
		LastRunID:  "run-old",
		LastStatus: "running",
		CreatedAt:  formatTime(now),
		UpdatedAt:  formatTime(now),
	})
	if _, err := store.Collection("runs").InsertOne(ctx, schedDoc); err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct {
		id        string
		startedAt time.Time
	}{
		{id: "run-old", startedAt: oldStarted},
		{id: "run-recent", startedAt: recentStarted},
	} {
		runDoc := buildMongoMonitorRunDoc(monitorRunRecord{
			ID:          run.id,
			ScheduleID:  "sched-recovery",
			TriggerKind: "scheduled",
			Status:      "running",
			StartedAtMs: run.startedAt.UnixMilli(),
		}, run.startedAt)
		if _, err := store.Collection("runs").InsertOne(ctx, runDoc); err != nil {
			t.Fatal(err)
		}
	}

	recoveryStarted := time.Now().UTC().UnixMilli()
	if err := store.RecoverInterruptedExecutions(); err != nil {
		t.Fatal(err)
	}
	recoveryFinished := time.Now().UTC().UnixMilli()

	readRun := func(id string) monitorRunRecord {
		t.Helper()
		var doc mongoRunsAggregateDoc
		if err := store.Collection("runs").FindOne(
			ctx,
			bson.D{{Key: "kind", Value: "monitor_run"}, {Key: "run.id", Value: id}},
		).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		return doc.Run
	}
	oldRun := readRun("run-old")
	if oldRun.Status != "failed" || oldRun.FinishedAtMs < recoveryStarted || oldRun.FinishedAtMs > recoveryFinished ||
		oldRun.DurationMs != oldRun.FinishedAtMs-oldStarted.UnixMilli() || oldRun.Summary != interruptedMonitorRunSummary {
		t.Fatalf("stale monitor run was not recovered: status=%q finished=%d duration=%d summary=%q",
			oldRun.Status, oldRun.FinishedAtMs, oldRun.DurationMs, oldRun.Summary)
	}
	if recentRun := readRun("run-recent"); recentRun.Status != "running" {
		t.Fatalf("recent monitor run changed status to %q", recentRun.Status)
	}
	var sched mongoRunsAggregateDoc
	if err := store.Collection("runs").FindOne(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_schedule"}, {Key: "schedule.id", Value: "sched-recovery"}},
	).Decode(&sched); err != nil {
		t.Fatal(err)
	}
	if sched.Schedule.LastStatus != "failed" {
		t.Fatalf("schedule status = %q, want failed", sched.Schedule.LastStatus)
	}
	if err := store.RecoverInterruptedExecutions(); err != nil {
		t.Fatal(err)
	}
	oldRunAfter := readRun("run-old")
	if oldRunAfter.Status != "failed" || oldRunAfter.Summary != interruptedMonitorRunSummary {
		t.Fatalf("recovery was not idempotent: status=%q summary=%q", oldRunAfter.Status, oldRunAfter.Summary)
	}
}

func TestExecutionAuditRejectsInvalidTransitions(t *testing.T) {
	for _, status := range []string{"running", "executing", "outcome_unknown", "success", "error", "resolved_manually"} {
		t.Run(status, func(t *testing.T) {
			store := openExecutionAuditTestStore(t)
			id := startExecutionAuditTestEvent(t, store, AuditEvent{Status: status})
			if status != "running" {
				if err := store.MarkExecutionDispatched(id); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("dispatch %s error = %v", status, err)
				}
			}
			if status == "executing" {
				if err := store.MarkExecutionUncertain(id); err != nil {
					t.Fatalf("mark uncertain %s error = %v", status, err)
				}
			} else {
				if err := store.MarkExecutionUncertain(id); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("mark uncertain %s error = %v", status, err)
				}
			}
			wantStatus := status
			if status == "executing" {
				wantStatus = "outcome_unknown"
			}
			if got := executionAuditTestEvent(t, store, id); got.Status != wantStatus {
				t.Fatalf("rejected transition changed audit: %#v", got)
			}
			if executionAuditTestCount(t, store) != 1 {
				t.Fatal("rejected transition appended an event")
			}
		})
	}
	store := openExecutionAuditTestStore(t)
	for _, id := range []int64{-1, 0, 999} {
		if err := store.MarkExecutionDispatched(id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("dispatch nonexistent %d error = %v", id, err)
		}
		if err := store.MarkExecutionUncertain(id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("mark uncertain nonexistent %d error = %v", id, err)
		}
	}
	if executionAuditTestCount(t, store) != 0 {
		t.Fatal("invalid IDs created audit records")
	}
}

func TestExecutionAuditUnresolvedIncludesAllUnsafeStatesAndExactTargetPairs(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	for i := 0; i < 504; i++ {
		status := "executing"
		if i%2 == 1 {
			status = "outcome_unknown"
		}
		cluster, instance := "cluster-a", "agent-a"
		if i%4 >= 2 {
			cluster = "cluster-b"
		}
		if i%2 == 1 {
			instance = "agent-b"
		}
		startExecutionAuditTestEvent(t, store, AuditEvent{Status: status, Cluster: cluster, Instance: instance})
	}
	started := time.Now().UTC().Add(-time.Hour)
	ended := started.Add(time.Minute)
	quotedID := startExecutionAuditTestEvent(t, store, AuditEvent{
		Cluster: "cluster' OR 1=1 --", Instance: "agent'quoted",
		UserID: "operator", TokenID: "operator-token", Action: ActionAsk, Session: "session-1",
		CommandSummary: "inspect workload", StartedAt: started,
	})
	if err := store.MarkExecutionDispatched(quotedID); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(quotedID, AuditFinish{Status: "outcome_unknown", Error: "completion unavailable", EndedAt: ended}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"running", "success", "error", "resolved_manually"} {
		startExecutionAuditTestEvent(t, store, AuditEvent{Status: status, Cluster: "cluster-a", Instance: "agent-a"})
	}
	for _, tc := range []struct {
		name, cluster, instance string
		want                    int
	}{
		{"all", "", "", 505},
		{"cluster only does not filter", "cluster-a", "", 505},
		{"instance only does not filter", "", "agent-a", 505},
		{"executing target", "cluster-a", "agent-a", 126},
		{"unknown target", "cluster-b", "agent-b", 126},
		{"missing target", "absent", "absent", 0},
		{"SQL injection is a literal", "' OR 1=1 --", "agent-a", 0},
		{"quoted target", "cluster' OR 1=1 --", "agent'quoted", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, err := store.UnresolvedExecutions(tc.cluster, tc.instance)
			if err != nil || len(events) != tc.want {
				t.Fatalf("got %d events, want %d: %v", len(events), tc.want, err)
			}
			for i, event := range events {
				if event.Status != "executing" && event.Status != "outcome_unknown" {
					t.Fatalf("nonblocking event returned: %#v", event)
				}
				if i > 0 && events[i-1].ID <= event.ID {
					t.Fatal("events are not ordered by descending ID")
				}
				if tc.cluster != "" && tc.instance != "" &&
					(event.Cluster != tc.cluster || event.Instance != tc.instance) {
					t.Fatalf("incorrect target: %#v", event)
				}
				if event.ID == quotedID && (event.UserID != "operator" || event.TokenID != "operator-token" ||
					event.Action != ActionAsk || event.Session != "session-1" || event.CommandSummary != "inspect workload" ||
					event.Error != "completion unavailable" || !event.StartedAt.Equal(started) || !event.EndedAt.Equal(ended)) {
					t.Fatalf("admin display evidence missing: %#v", event)
				}
			}
		})
	}
}

func TestExecutionAuditUnknownRemainsBlockingAlongsideHistoricalManualRecords(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	unknownID := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "outcome_unknown", Cluster: "cluster-a", Instance: "agent-a"})
	manualID := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "resolved_manually", Cluster: "cluster-a", Instance: "agent-a"})

	unresolved, err := store.UnresolvedExecutions("cluster-a", "agent-a")
	if err != nil || len(unresolved) != 1 || unresolved[0].ID != unknownID || unresolved[0].Status != "outcome_unknown" {
		t.Fatalf("unknown execution was not retained as the blocker: %#v, %v", unresolved, err)
	}
	if got := executionAuditTestEvent(t, store, manualID); got.Status != "resolved_manually" {
		t.Fatalf("historical manual audit was not preserved for read-only access: %#v", got)
	}
}

func TestExecutionAuditFailedCompletionRemainsBlockingAndUnprunable(t *testing.T) {
	store := openTestGatewayStoreDedicated(t, "", "", false)
	t.Cleanup(func() { _ = store.Close() })
	id := startExecutionAuditTestEvent(t, store, AuditEvent{
		Cluster: "cluster-a", Instance: "agent-a", StartedAt: time.Now().Add(-24 * time.Hour),
	})
	if err := store.MarkExecutionDispatched(id); err != nil {
		t.Fatal(err)
	}
	setTestMongoCollectionValidator(t, store, "audit_events", bson.D{
		{Key: "$nor", Value: bson.A{
			bson.D{
				{Key: "kind", Value: "audit_event"},
				{Key: "audit.id", Value: id},
				{Key: "status", Value: "success"},
			},
		}},
	})
	err := store.FinishAudit(id, AuditFinish{Status: "success", Tail: strings.Repeat("t", 1024)})
	if err == nil {
		t.Fatal("expected completion audit failure, got nil")
	}
	clearTestMongoCollectionValidator(t, store, "audit_events")
	for _, want := range []string{"executing", "outcome_unknown"} {
		events, err := store.UnresolvedExecutions("cluster-a", "agent-a")
		if err != nil || len(events) != 1 || events[0].ID != id || events[0].Status != want {
			t.Fatalf("failed completion ceased blocking: %#v, %v", events, err)
		}
		if count, err := store.DeleteAuditBefore(time.Now()); err != nil || count != 0 {
			t.Fatalf("pruned %s execution: count=%d, error=%v", want, count, err)
		}
		if want == "executing" {
			before := executionAuditTestEvent(t, store, id)
			markedAt := time.Now().UTC()
			if err := store.MarkExecutionUncertain(id); err != nil {
				t.Fatal(err)
			}
			uncertain := executionAuditTestEvent(t, store, id)
			if uncertain.EndedAt.Before(markedAt) || uncertain.EndedAt.After(time.Now().UTC()) {
				t.Fatalf("missing uncertainty timestamp: %#v", uncertain)
			}
			before.Status = "outcome_unknown"
			before.Error = "execution owner no longer active; machine terminal evidence required"
			before.EndedAt = uncertain.EndedAt
			if !reflect.DeepEqual(uncertain, before) {
				t.Fatalf("incorrect orphan transition: %#v", uncertain)
			}
		}
	}
	uncertain := executionAuditTestEvent(t, store, id)
	if err := store.MarkExecutionUncertain(id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("repeated uncertainty transition error = %v", err)
	}
	if got := executionAuditTestEvent(t, store, id); !reflect.DeepEqual(got, uncertain) {
		t.Fatalf("repeated uncertainty changed original evidence: %#v", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = reopenTestGatewayStore(t, store, false)
	t.Cleanup(func() { _ = store.Close() })
	if got := executionAuditTestEvent(t, store, id); !reflect.DeepEqual(got, uncertain) {
		t.Fatalf("uncertain execution did not persist: %#v", got)
	}
	nonPurgeCount, err := store.Collection("audit_events").CountDocuments(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.action", Value: bson.D{{Key: "$ne", Value: "audit:purge"}}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if nonPurgeCount != 1 {
		t.Fatalf("uncertainty transition appended an audit event: count=%d", nonPurgeCount)
	}
}

func TestFinalizeExecutionDistinguishesAdmissionAndDispatch(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	admission := startExecutionAuditTestEvent(t, store, AuditEvent{Cluster: "cluster-a", Instance: "agent-a"})
	if err := store.FinalizeExecution(admission); err != nil {
		t.Fatal(err)
	}
	if got := executionAuditTestEvent(t, store, admission); got.Status != "error" ||
		got.Error != interruptedAdmissionError || got.EndedAt.IsZero() {
		t.Fatalf("admission audit was not finalized as a definitive error: %#v", got)
	}

	dispatched := startExecutionAuditTestEvent(t, store, AuditEvent{Cluster: "cluster-a", Instance: "agent-a"})
	if err := store.MarkExecutionDispatched(dispatched); err != nil {
		t.Fatal(err)
	}
	if err := store.FinalizeExecution(dispatched); err != nil {
		t.Fatal(err)
	}
	if got := executionAuditTestEvent(t, store, dispatched); got.Status != "outcome_unknown" ||
		got.EndedAt.IsZero() {
		t.Fatalf("dispatched audit was not finalized conservatively: %#v", got)
	}

	completed := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "success"})
	if err := store.FinalizeExecution(completed); err != nil {
		t.Fatal(err)
	}
	if got := executionAuditTestEvent(t, store, completed); got.Status != "success" {
		t.Fatalf("terminal audit was changed: %#v", got)
	}
}

func TestFinishAuditDoesNotOverwriteTerminalUncertainty(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	id := startExecutionAuditTestEvent(t, store, AuditEvent{Cluster: "cluster-a", Instance: "agent-a"})
	if err := store.MarkExecutionDispatched(id); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkExecutionUncertain(id); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAudit(id, AuditFinish{Status: "success", Tail: "late terminal evidence"}); !errors.Is(err, errAuditTerminalConflict) {
		t.Fatalf("late terminal evidence error = %v, want terminal conflict", err)
	}
	got := executionAuditTestEvent(t, store, id)
	if got.Status != "outcome_unknown" || got.Tail == "late terminal evidence" {
		t.Fatalf("late terminal evidence overwrote uncertainty: %#v", got)
	}
	if err := store.FinishAudit(id, AuditFinish{Status: "outcome_unknown", Tail: "late duplicate"}); err != nil {
		t.Fatalf("idempotent uncertainty write failed: %v", err)
	}
	got = executionAuditTestEvent(t, store, id)
	if got.Tail == "late duplicate" {
		t.Fatal("idempotent terminal write changed existing evidence")
	}
}

func TestExecutionAuditPruningNeverDeletesUnsafeStates(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	old := time.Now().Add(-48 * time.Hour)
	for _, status := range []string{"executing", "outcome_unknown", "running", "success", "error", "resolved_manually"} {
		startExecutionAuditTestEvent(t, store, AuditEvent{Status: status, StartedAt: old})
	}
	recent := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "success"})
	if count, err := store.DeleteAuditBefore(old.Add(time.Hour)); err != nil || count != 3 {
		t.Fatalf("pruning count=%d, error=%v, want 3 safe old events", count, err)
	}
	events, err := store.UnresolvedExecutions("", "")
	if err != nil || len(events) != 2 || events[0].Status != "outcome_unknown" || events[1].Status != "executing" {
		t.Fatalf("unsafe states lost during pruning: %#v, %v", events, err)
	}
	if got := executionAuditTestEvent(t, store, recent); got.Status != "success" {
		t.Fatalf("recent safe audit changed: %#v", got)
	}
	nonPurgeCount, err := store.Collection("audit_events").CountDocuments(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.action", Value: bson.D{{Key: "$ne", Value: "audit:purge"}}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if nonPurgeCount != 4 {
		t.Fatalf("pruning removed the wrong records: nonPurgeCount=%d, want 4", nonPurgeCount)
	}
}

func TestExecutionAuditClosedDatabaseFailsClosed(t *testing.T) {
	store := openExecutionAuditTestStore(t)
	id := startExecutionAuditTestEvent(t, store, AuditEvent{Status: "outcome_unknown"})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkExecutionDispatched(id); err == nil {
		t.Fatal("dispatch ignored closed database")
	}
	if err := store.MarkExecutionUncertain(id); err == nil {
		t.Fatal("uncertainty transition ignored closed database")
	}
	if err := store.RecoverInterruptedExecutions(); err == nil {
		t.Fatal("recovery ignored closed database")
	}
	if events, err := store.UnresolvedExecutions("", ""); err == nil || events != nil {
		t.Fatalf("closed database reported a blocker list: %#v, %v", events, err)
	}
	if _, err := store.DeleteAuditBefore(time.Now()); err == nil {
		t.Fatal("pruning ignored closed database")
	}
}
