package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoTargetStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	now := time.Now().UTC()

	if err := nilStore.MarkAllAgentsOffline(); err == nil {
		t.Fatal("nil MongoGatewayStore MarkAllAgentsOffline must fail closed")
	}
	if _, err := nilStore.ListAgentStatus(); err == nil {
		t.Fatal("nil MongoGatewayStore ListAgentStatus must fail closed")
	}
	if _, err := nilStore.TargetHasActiveAgentEnrollment("prod", "main"); err == nil {
		t.Fatal("nil MongoGatewayStore TargetHasActiveAgentEnrollment must fail closed")
	}
	if err := nilStore.ConfirmAgentEnrollment("aen_1"); err == nil {
		t.Fatal("nil MongoGatewayStore ConfirmAgentEnrollment must fail closed")
	}
	if _, err := nilStore.VerifyAgentEnrollment("dga_aen_aen_1_secret", "prod", "main"); err == nil {
		t.Fatal("nil MongoGatewayStore VerifyAgentEnrollment must fail closed")
	}
	if err := nilStore.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "main"}); err == nil {
		t.Fatal("nil MongoGatewayStore MarkAgentOnline must fail closed")
	}
	if err := nilStore.MarkAgentOffline("prod", "main", 1, now); err == nil {
		t.Fatal("nil MongoGatewayStore MarkAgentOffline must fail closed")
	}
	if err := nilStore.TouchAgentsContext(context.Background(), []AgentHeartbeatUpdate{{Cluster: "prod", Instance: "main", Generation: 1, LastSeen: now}}); err == nil {
		t.Fatal("nil MongoGatewayStore TouchAgentsContext must fail closed")
	}
	if err := nilStore.RecordPlatformLoadSample(PlatformLoadSample{AtMs: now.UnixMilli()}); err == nil {
		t.Fatal("nil MongoGatewayStore RecordPlatformLoadSample must fail closed")
	}
	if nilStore.UserCanUseTarget("usr_1", "prod", "main") {
		t.Fatal("nil MongoGatewayStore UserCanUseTarget must return false")
	}
	if nilStore.UserIsPlatformAdmin("usr_1") {
		t.Fatal("nil MongoGatewayStore UserIsPlatformAdmin must return false")
	}

	emptyStore := &MongoGatewayStore{}
	if err := emptyStore.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "main"}); err == nil {
		t.Fatal("uninitialized MongoGatewayStore MarkAgentOnline must fail closed")
	}
	if emptyStore.UserCanUseTarget("usr_1", "prod", "main") {
		t.Fatal("uninitialized MongoGatewayStore UserCanUseTarget must return false")
	}
	if emptyStore.UserIsPlatformAdmin("usr_1") {
		t.Fatal("uninitialized MongoGatewayStore UserIsPlatformAdmin must return false")
	}
}

func TestGatewayMongoTargetDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	k8s := true

	statusDoc := buildMongoAgentStatusDoc(AgentStatus{
		Cluster:             "prod-east",
		Instance:            "app-node",
		TokenID:             "tok_1",
		Remote:              "10.0.0.10:443",
		ReleaseCommit:       "deadbeef",
		Status:              "online",
		Generation:          7,
		Mode:                "cluster",
		KubernetesAvailable: &k8s,
		ConnectedAt:         now,
		LastSeen:            now,
		UpdatedAt:           now,
	}, now)
	rawStatus, err := bson.MarshalExtJSON(statusDoc, false, false)
	if err != nil {
		t.Fatalf("marshal agent status doc: %v", err)
	}
	for _, want := range []string{`"kind":"agent_status"`, `"status":"online"`, `"cluster":"prod-east"`, `"instance":"app-node"`, `"generation":7`, `"kubernetes_available":true`} {
		if !strings.Contains(string(rawStatus), want) {
			t.Fatalf("agent status doc missing %s: %s", want, rawStatus)
		}
	}

	eventDoc := buildMongoAgentConnectionEventDoc("prod-east", "app-node", 7, "online", "deadbeef", "10.0.0.10:443", true, now)
	rawEvent, err := bson.MarshalExtJSON(eventDoc, false, false)
	if err != nil {
		t.Fatalf("marshal agent connection event doc: %v", err)
	}
	for _, want := range []string{`"kind":"agent_connection_event"`, `"event":"online"`, `"enrolled":true`} {
		if !strings.Contains(string(rawEvent), want) {
			t.Fatalf("agent connection event doc missing %s: %s", want, rawEvent)
		}
	}

	grantDoc := buildMongoTargetGrantDoc("usr_alice", "prod-east", "*", now)
	rawGrant, err := bson.MarshalExtJSON(grantDoc, false, false)
	if err != nil {
		t.Fatalf("marshal target grant doc: %v", err)
	}
	for _, want := range []string{`"kind":"grant"`, `"user_id":"usr_alice"`, `"cluster":"prod-east"`, `"instance":"*"`} {
		if !strings.Contains(string(rawGrant), want) {
			t.Fatalf("target grant doc missing %s: %s", want, rawGrant)
		}
	}

	loadUpdate := buildMongoPlatformLoadSampleUpdate(PlatformLoadSample{
		AtMs:           now.UnixMilli(),
		OnlineAgents:   3,
		BusyAgents:     1,
		ActiveOps:      4,
		QueuedOps:      2,
		ActiveSessions: 5,
		ResourceLocks:  1,
	}, now)
	rawLoad, err := bson.MarshalExtJSON(loadUpdate, false, false)
	if err != nil {
		t.Fatalf("marshal platform load update: %v", err)
	}
	for _, want := range []string{`"$max"`, `"kind":"platform_load_sample"`, `"sample.online_agents":3`, `"sample.resource_locks":1`} {
		if !strings.Contains(string(rawLoad), want) {
			t.Fatalf("platform load update missing %s: %s", want, rawLoad)
		}
	}
}

func TestGatewayMongoTargetStoreRoundTripIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed users and grants.
	usersCol := store.Collection("users")
	targetsCol := store.Collection("targets")
	if _, err := usersCol.InsertMany(ctx, []any{
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "admin", PasswordHash: "h", CreatedAt: now}, false, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_disabled_admin", Name: "disabled-admin", PasswordHash: "h", CreatedAt: now}, true, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_op", Name: "operator", PasswordHash: "h", CreatedAt: now}, false, false),
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := targetsCol.InsertOne(ctx, buildMongoTargetGrantDoc("usr_op", "prod", "*", now)); err != nil {
		t.Fatalf("seed grant: %v", err)
	}

	if !store.UserIsPlatformAdmin("usr_admin") {
		t.Fatal("expected active admin to be platform admin")
	}
	if store.UserIsPlatformAdmin("usr_disabled_admin") {
		t.Fatal("disabled admin must not be platform admin")
	}
	if store.UserIsPlatformAdmin("usr_op") {
		t.Fatal("operator must not be platform admin")
	}
	if !store.UserCanUseTarget("usr_admin", "any", "target") {
		t.Fatal("active admin must be able to use any target")
	}
	if store.UserCanUseTarget("usr_disabled_admin", "prod", "main") {
		t.Fatal("disabled admin must not be able to use targets")
	}
	if !store.UserCanUseTarget("usr_op", "prod", "main") {
		t.Fatal("operator with prod/* grant must access prod/main")
	}
	if store.UserCanUseTarget("usr_op", "staging", "main") {
		t.Fatal("operator without staging grant must be denied")
	}

	// Seed and verify enrollment lifecycle.
	plaintext := "dga_aen_aen_001122334455_syntheticsecretcanary"
	enrollDoc := buildMongoAgentEnrollmentDoc(mongoAgentEnrollmentRecord{
		ID:        "aen_001122334455",
		Cluster:   "prod",
		Instance:  "main",
		Prefix:    "dga_aen_aen_001122",
		Hash:      tokenFastHash(plaintext),
		CreatedAt: formatTime(now),
	}, now)
	if _, err := targetsCol.InsertOne(ctx, enrollDoc); err != nil {
		t.Fatalf("seed agent enrollment: %v", err)
	}
	hasEnroll, err := store.TargetHasActiveAgentEnrollment("prod", "main")
	if err != nil || hasEnroll {
		t.Fatalf("TargetHasActiveAgentEnrollment before confirm = (%v, %v), want (false, nil)", hasEnroll, err)
	}
	if _, err := store.VerifyAgentEnrollment(plaintext, "staging", "main"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("VerifyAgentEnrollment wrong target err = %v, want ErrUnauthorized", err)
	}
	if _, err := store.VerifyAgentEnrollment("dga_aen_aen_001122334455_wrongsecret", "prod", "main"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("VerifyAgentEnrollment wrong secret err = %v, want ErrUnauthorized", err)
	}
	verified, err := store.VerifyAgentEnrollment(plaintext, "prod", "main")
	if err != nil {
		t.Fatalf("VerifyAgentEnrollment: %v", err)
	}
	if verified.Enforced {
		t.Fatal("unconfirmed enrollment must not report Enforced=true")
	}
	if err := store.ConfirmAgentEnrollment(verified.ID); err != nil {
		t.Fatalf("ConfirmAgentEnrollment: %v", err)
	}
	hasEnrollAfter, err := store.TargetHasActiveAgentEnrollment("prod", "main")
	if err != nil || !hasEnrollAfter {
		t.Fatalf("TargetHasActiveAgentEnrollment after confirm = (%v, %v), want (true, nil)", hasEnrollAfter, err)
	}
	verifiedAfter, err := store.VerifyAgentEnrollment(plaintext, "prod", "main")
	if err != nil {
		t.Fatalf("VerifyAgentEnrollment after confirm: %v", err)
	}
	if !verifiedAfter.Enforced {
		t.Fatal("confirmed enrollment must report Enforced=true")
	}

	// Agent online / heartbeat / offline / mark-all-offline lifecycle.
	k8s := true
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:             "prod",
		Instance:            "main",
		TokenID:             "tok_agent",
		Remote:              "10.0.0.2:443",
		ReleaseCommit:       "commit_v1",
		Generation:          1,
		Mode:                "cluster",
		KubernetesAvailable: &k8s,
		resourceSync:        true,
		ConnectedAt:         now,
		LastSeen:            now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	// Empty ReleaseCommit on reconnect must preserve existing release_commit.
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "prod",
		Instance:    "main",
		TokenID:     "tok_agent",
		Remote:      "10.0.0.2:443",
		Generation:  2,
		Mode:        "cluster",
		ConnectedAt: now.Add(time.Second),
		LastSeen:    now.Add(time.Second),
	}); err != nil {
		t.Fatalf("MarkAgentOnline preserve release commit: %v", err)
	}
	statuses, err := store.ListAgentStatus()
	if err != nil {
		t.Fatalf("ListAgentStatus: %v", err)
	}
	if len(statuses) != 1 || statuses[0].Status != "online" || statuses[0].ReleaseCommit != "commit_v1" || statuses[0].Generation != 2 {
		t.Fatalf("unexpected agent statuses after reconnect: %+v", statuses)
	}

	heartbeatAt := now.Add(2 * time.Minute).UTC().Truncate(time.Second)
	if err := store.TouchAgentsContext(ctx, []AgentHeartbeatUpdate{
		{Cluster: "prod", Instance: "main", Generation: 99, LastSeen: now.Add(10 * time.Minute)},
		{Cluster: "prod", Instance: "main", Generation: 2, LastSeen: heartbeatAt},
	}); err != nil {
		t.Fatalf("TouchAgentsContext: %v", err)
	}
	statuses, err = store.ListAgentStatus()
	if err != nil {
		t.Fatalf("ListAgentStatus after heartbeat: %v", err)
	}
	if !statuses[0].LastSeen.Equal(heartbeatAt) {
		t.Fatalf("heartbeat mismatched generation must be ignored; got LastSeen=%v want=%v", statuses[0].LastSeen, heartbeatAt)
	}

	// Wrong generation MarkAgentOffline must be ignored.
	if err := store.MarkAgentOffline("prod", "main", 1, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("MarkAgentOffline stale gen: %v", err)
	}
	statuses, err = store.ListAgentStatus()
	if err != nil || statuses[0].Status != "online" {
		t.Fatalf("stale generation offline must leave agent online: statuses=%+v err=%v", statuses, err)
	}

	if err := store.MarkAgentOffline("prod", "main", 2, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("MarkAgentOffline current gen: %v", err)
	}
	statuses, err = store.ListAgentStatus()
	if err != nil || statuses[0].Status != "offline" {
		t.Fatalf("expected agent offline: statuses=%+v err=%v", statuses, err)
	}

	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "aux", Generation: 1, ConnectedAt: now, LastSeen: now}); err != nil {
		t.Fatalf("MarkAgentOnline aux: %v", err)
	}
	if err := store.MarkAllAgentsOffline(); err != nil {
		t.Fatalf("MarkAllAgentsOffline: %v", err)
	}
	statuses, err = store.ListAgentStatus()
	if err != nil {
		t.Fatalf("ListAgentStatus after MarkAllAgentsOffline: %v", err)
	}
	for _, st := range statuses {
		if st.Status != "offline" {
			t.Fatalf("expected all agents offline, got %+v", st)
		}
	}

	// RecordPlatformLoadSample $max upsert.
	atMs := now.Truncate(time.Minute).UnixMilli()
	if err := store.RecordPlatformLoadSample(PlatformLoadSample{
		AtMs:           atMs,
		OnlineAgents:   2,
		BusyAgents:     1,
		ActiveOps:      3,
		QueuedOps:      0,
		ActiveSessions: 4,
		ResourceLocks:  1,
	}); err != nil {
		t.Fatalf("RecordPlatformLoadSample 1: %v", err)
	}
	if err := store.RecordPlatformLoadSample(PlatformLoadSample{
		AtMs:           atMs,
		OnlineAgents:   1,
		BusyAgents:     3,
		ActiveOps:      2,
		QueuedOps:      5,
		ActiveSessions: 2,
		ResourceLocks:  2,
	}); err != nil {
		t.Fatalf("RecordPlatformLoadSample 2: %v", err)
	}
	var sampleDoc struct {
		Sample mongoPlatformLoadSampleRecord `bson:"sample"`
	}
	if err := store.Collection("observations").FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_load_sample"},
		{Key: "sample.at_ms", Value: atMs},
	}).Decode(&sampleDoc); err != nil {
		t.Fatalf("find platform_load_sample: %v", err)
	}
	if sampleDoc.Sample.OnlineAgents != 2 || sampleDoc.Sample.BusyAgents != 3 || sampleDoc.Sample.QueuedOps != 5 || sampleDoc.Sample.ActiveSessions != 4 {
		t.Fatalf("unexpected $max platform load sample: %+v", sampleDoc.Sample)
	}
}
