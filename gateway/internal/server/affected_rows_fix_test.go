package server

// INT-65: the three RowsAffected() sites that treated "changed no rows"
// as "the row is gone". This file runs the six idempotent-update contract
// cases against the real MongoDB Gateway store:
//
// Each pair is one success/wrong-error contract:
//   1. unarchiving an already-unarchived record succeeds and returns the record;
//   2. unarchiving a cluster/instance that does not exist still returns
//      ErrAgentStatusNotFound;
//   3. disabling an already-disabled user returns nil;
//   4. disabling a user id that does not exist still returns sql.ErrNoRows;
//   5. re-confirming the applied revision the heartbeat already wrote returns nil;
//   6. an agent that is really offline, or has no resource-state row, still
//      returns errResourceSyncDisconnected.

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func newAffectedRowsTestStore(t *testing.T) *testMongoStore {
	t.Helper()
	store := openTestGatewayStore(t)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// seedOfflineAgent writes one offline agent_status document, the state
// UnarchiveAgentStatus and the archive endpoint operate on.
func seedOfflineAgent(t *testing.T, store *testMongoStore, cluster, instance string, generation uint64) {
	t.Helper()
	if err := store.MarkAgentOnline(AgentStatus{Cluster: cluster, Instance: instance, Generation: generation}); err != nil {
		t.Fatalf("mark agent online: %v", err)
	}
	if err := store.MarkAgentOffline(cluster, instance, generation, time.Now().UTC()); err != nil {
		t.Fatalf("mark agent offline: %v", err)
	}
}

// Registration creates the state document. Simulate its first published revision.
func seedAgentResourceState(t *testing.T, store *testMongoStore, cluster, instance string, manifestRevision uint64) {
	t.Helper()
	res, err := store.Collection("assets").UpdateOne(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "agent_resource_state"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state.manifest_revision", Value: manifestRevision},
			{Key: "state.last_observed_at", Value: formatTime(time.Now().UTC())},
		}}},
	)
	if err != nil {
		t.Fatalf("seed agent_resource_state: %v", err)
	}
	if res.MatchedCount != 1 {
		t.Fatalf("seed agent_resource_state matched %d docs, want 1", res.MatchedCount)
	}
}

func readAppliedRevision(t *testing.T, store *testMongoStore, cluster, instance string) uint64 {
	t.Helper()
	var doc mongoAgentResourceStateDoc
	if err := store.Collection("assets").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "agent_resource_state"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}).Decode(&doc); err != nil {
		t.Fatalf("read applied_revision: %v", err)
	}
	return doc.State.AppliedRevision
}

// TestUnarchiveAgentStatusRepeatedCallSucceeds covers cases 1 and 2.
func TestUnarchiveAgentStatusRepeatedCallSucceeds(t *testing.T) {
	store := newAffectedRowsTestStore(t)
	seedOfflineAgent(t, store, "cluster-a", "agent-1", 3)

	// Never archived: the UPDATE matches the row and changes nothing. That is
	// the shape MySQL reports as 0 and the old code turned into a 404.
	agent, err := store.UnarchiveAgentStatus("cluster-a", "agent-1")
	if err != nil {
		t.Fatalf("unarchive a record that was never archived: %v", err)
	}
	if agent.Cluster != "cluster-a" || agent.Instance != "agent-1" || !agent.ArchivedAt.IsZero() {
		t.Fatalf("unarchive returned %+v, want the live unarchived record", agent)
	}

	if _, err := store.ArchiveAgentStatus("cluster-a", "agent-1", "actor", time.Now().UTC()); err != nil {
		t.Fatalf("archive agent: %v", err)
	}
	if _, err := store.UnarchiveAgentStatus("cluster-a", "agent-1"); err != nil {
		t.Fatalf("first unarchive after archive: %v", err)
	}
	agent, err = store.UnarchiveAgentStatus("cluster-a", "agent-1")
	if err != nil {
		t.Fatalf("repeat unarchive of an already-unarchived record: %v", err)
	}
	if !agent.ArchivedAt.IsZero() || agent.ArchivedBy != "" {
		t.Fatalf("repeat unarchive left archive marks: %+v", agent)
	}

	if _, err := store.UnarchiveAgentStatus("cluster-a", "missing"); !errors.Is(err, ErrAgentStatusNotFound) {
		t.Fatalf("unarchive of a missing instance = %v, want ErrAgentStatusNotFound", err)
	}
	if _, err := store.UnarchiveAgentStatus("missing", "agent-1"); !errors.Is(err, ErrAgentStatusNotFound) {
		t.Fatalf("unarchive in a missing cluster = %v, want ErrAgentStatusNotFound", err)
	}
}

// TestSetUserDisabledRepeatedCallSucceeds covers cases 3 and 4.
func TestSetUserDisabledRepeatedCallSucceeds(t *testing.T) {
	store := newAffectedRowsTestStore(t)
	user, err := store.CreateUser("operator")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := store.SetUserDisabled(user.ID, true); err != nil {
			t.Fatalf("disable pass %d: %v", i+1, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := store.SetUserDisabled(user.ID, false); err != nil {
			t.Fatalf("enable pass %d: %v", i+1, err)
		}
	}
	var userDoc mongoUserAggregateDoc
	if err := store.Collection("users").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.id", Value: user.ID},
	}).Decode(&userDoc); err != nil {
		t.Fatalf("read users.disabled: %v", err)
	}
	if userDoc.User.Disabled != 0 {
		t.Fatalf("users.disabled = %d after enabling, want 0", userDoc.User.Disabled)
	}
	if err := store.SetUserDisabled("no-such-user", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("disable of a missing user = %v, want sql.ErrNoRows", err)
	}
	if err := store.SetUserDisabled("no-such-user", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("enable of a missing user = %v, want sql.ErrNoRows", err)
	}
}

// TestSaveAgentResourceAppliedRepeatedRevisionSucceeds covers cases 5 and 6.
func TestSaveAgentResourceAppliedRepeatedRevisionSucceeds(t *testing.T) {
	store := newAffectedRowsTestStore(t)
	ctx := context.Background()
	seedOfflineAgent(t, store, "cluster-a", "agent-1", 5)
	agent := &GatewayAgent{Cluster: "cluster-a", Instance: "agent-1", Generation: 5}
	if err := store.MarkAgentOnline(AgentStatus{Cluster: agent.Cluster, Instance: agent.Instance, Generation: agent.Generation, ConnectedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("mark agent online: %v", err)
	}
	var agentDoc mongoTargetAggregateDoc
	if err := store.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: agent.Cluster},
		{Key: "target.instance", Value: agent.Instance},
	}).Decode(&agentDoc); err != nil {
		t.Fatalf("read connected_at: %v", err)
	}
	parsed, err := agentserver.ParseTime(agentDoc.Agent.ConnectedAt)
	if err != nil {
		t.Fatalf("parse connected_at %q: %v", agentDoc.Agent.ConnectedAt, err)
	}
	agent.ConnectedAt = parsed
	seedAgentResourceState(t, store, agent.Cluster, agent.Instance, 9)

	for i := 0; i < 2; i++ {
		if err := store.SaveAgentResourceApplied(ctx, agent, 9); err != nil {
			t.Fatalf("apply revision pass %d: %v", i+1, err)
		}
	}
	if applied := readAppliedRevision(t, store, agent.Cluster, agent.Instance); applied != 9 {
		t.Fatalf("applied_revision = %d, want 9", applied)
	}

	// A different revision that the manifest never offered is still a
	// disconnect: the predicate compares manifest_revision.
	if err := store.SaveAgentResourceApplied(ctx, agent, 10); !errors.Is(err, errResourceSyncDisconnected) {
		t.Fatalf("apply of an unseen revision = %v, want errResourceSyncDisconnected", err)
	}

	if _, err := store.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: agent.Cluster},
			{Key: "target.instance", Value: agent.Instance},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "offline"},
			{Key: "agent.status", Value: "offline"},
		}}},
	); err != nil {
		t.Fatalf("mark agent offline: %v", err)
	}
	if err := store.SaveAgentResourceApplied(ctx, agent, 9); !errors.Is(err, errResourceSyncDisconnected) {
		t.Fatalf("apply for an offline agent = %v, want errResourceSyncDisconnected", err)
	}

	now := time.Now().UTC()
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoAgentStatusDoc(AgentStatus{
		Cluster:     agent.Cluster,
		Instance:    "agent-2",
		Status:      "online",
		Generation:  1,
		ConnectedAt: agent.ConnectedAt,
		LastSeen:    now,
		UpdatedAt:   now,
	}, now)); err != nil {
		t.Fatalf("seed second online agent: %v", err)
	}
	stale := &GatewayAgent{Cluster: agent.Cluster, Instance: "agent-2", Generation: 1, ConnectedAt: agent.ConnectedAt}
	if err := store.SaveAgentResourceApplied(ctx, stale, 9); !errors.Is(err, errResourceSyncDisconnected) {
		t.Fatalf("apply without an agent_resource_state doc = %v, want errResourceSyncDisconnected", err)
	}
}
