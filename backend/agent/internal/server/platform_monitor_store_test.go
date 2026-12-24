package server

import (
	"context"
	"testing"
	"time"
)

var (
	_ agentResourceAuditWriter = (*MongoGatewayStore)(nil)
	_ platformMonitorReader    = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoPlatformMonitorAndResourceAuditFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore
	now := time.Now().UTC()

	if ok, err := nilStore.RecordAgentResourceAudit(ctx, 1, "edge-a", "admin", 1, now, 2, []string{"deployment:doops/web"}); err == nil || ok {
		t.Fatalf("nil MongoGatewayStore RecordAgentResourceAudit = (%v, %v), want false + error", ok, err)
	}
	if _, err := nilStore.LoadPlatformMonitorData(ctx, platformMonitorQuery{FromMs: now.Add(-time.Hour).UnixMilli(), ToMs: now.UnixMilli(), IsAdmin: true}); err == nil {
		t.Fatal("nil MongoGatewayStore LoadPlatformMonitorData must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if ok, err := emptyStore.RecordAgentResourceAudit(ctx, 1, "edge-a", "admin", 1, now, 2, nil); err == nil || ok {
		t.Fatalf("empty MongoGatewayStore RecordAgentResourceAudit = (%v, %v), want false + error", ok, err)
	}
	if _, err := emptyStore.LoadPlatformMonitorData(ctx, platformMonitorQuery{FromMs: now.Add(-time.Hour).UnixMilli(), ToMs: now.UnixMilli(), IsAdmin: true}); err == nil {
		t.Fatal("empty MongoGatewayStore LoadPlatformMonitorData must fail closed")
	}
}

func TestGatewayMongoPlatformMonitorAndResourceAuditIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "pm-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.GrantUser(admin.ID, ScopeGrant{Cluster: "*", Instance: "*"}); err != nil {
		t.Fatalf("GrantUser admin: %v", err)
	}
	op, err := store.CreateUserWithPassword(CreateUserRequest{Name: "pm-operator", Password: "OperCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser op: %v", err)
	}

	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "prod-east",
		Instance:    "admin",
		Generation:  9,
		ConnectedAt: now,
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	if err := store.RecordPlatformLoadSample(PlatformLoadSample{
		AtMs:         now.UnixMilli(),
		OnlineAgents: 2,
		ActiveOps:    1,
	}); err != nil {
		t.Fatalf("RecordPlatformLoadSample: %v", err)
	}

	auditID, err := store.StartAudit(AuditEvent{
		UserID:         admin.ID,
		Username:       admin.Name,
		Cluster:        "prod-east",
		Instance:       "admin",
		Action:         ActionExec,
		CommandSummary: "kubectl get pods",
		StartedAt:      now,
	})
	if err != nil {
		t.Fatalf("StartAudit: %v", err)
	}
	recorded, err := store.RecordAgentResourceAudit(ctx, auditID, "prod-east", "admin", 9, now, 42, []string{"pod:doops/web"})
	if err != nil || !recorded {
		t.Fatalf("RecordAgentResourceAudit = (%v, %v), want (true, nil)", recorded, err)
	}
	mismatch, err := store.RecordAgentResourceAudit(ctx, auditID, "prod-east", "admin", 10, now, 42, []string{"pod:doops/web"})
	if err != nil || mismatch {
		t.Fatalf("RecordAgentResourceAudit stale generation = (%v, %v), want (false, nil)", mismatch, err)
	}
	if err := store.FinishAudit(auditID, AuditFinish{
		Status:      "success",
		Model:       "gpt-5",
		TotalTokens: 120,
		EndedAt:     now.Add(250 * time.Millisecond),
	}); err != nil {
		t.Fatalf("FinishAudit: %v", err)
	}

	events := []AuditEvent{{ID: auditID}}
	if err := store.LoadManifestAudit(ctx, events); err != nil {
		t.Fatalf("LoadManifestAudit: %v", err)
	}
	if events[0].ManifestRevision != 42 || len(events[0].ResourceRefs) != 1 || events[0].ResourceRefs[0] != "pod:doops/web" {
		t.Fatalf("LoadManifestAudit unexpected event: %+v", events[0])
	}

	adminData, err := store.LoadPlatformMonitorData(ctx, platformMonitorQuery{
		FromMs:             now.Add(-time.Minute).UnixMilli(),
		ToMs:               now.Add(time.Minute).UnixMilli(),
		UserID:             admin.ID,
		IsAdmin:            true,
		IncludeLoadSamples: true,
	})
	if err != nil {
		t.Fatalf("LoadPlatformMonitorData admin: %v", err)
	}
	if !adminData.AdminUsers[admin.ID] || adminData.UserNames[admin.ID] != "pm-admin" {
		t.Fatalf("unexpected admin user map: names=%v admins=%v", adminData.UserNames, adminData.AdminUsers)
	}
	if len(adminData.ConnectionEvents) == 0 || len(adminData.LoadSamples) == 0 || len(adminData.WindowEvents) != 1 {
		t.Fatalf("unexpected admin platform monitor counts: conn=%d load=%d win=%d",
			len(adminData.ConnectionEvents), len(adminData.LoadSamples), len(adminData.WindowEvents))
	}

	opData, err := store.LoadPlatformMonitorData(ctx, platformMonitorQuery{
		FromMs:  now.Add(-time.Minute).UnixMilli(),
		ToMs:    now.Add(time.Minute).UnixMilli(),
		UserID:  op.ID,
		IsAdmin: false,
	})
	if err != nil {
		t.Fatalf("LoadPlatformMonitorData op: %v", err)
	}
	if len(opData.WindowEvents) != 0 || len(opData.ConnectionEvents) != 0 || len(opData.LoadSamples) != 0 {
		t.Fatalf("ungranted operator leaked data: %+v", opData)
	}

	// Immutable agent:upgrade admission/polling receipts must not pollute RunningOps,
	// while real running exec calls and terminal upgrade failures remain visible.
	acceptedUpgradeID, err := store.StartAudit(AuditEvent{
		UserID: admin.ID, Username: admin.Name, Cluster: "prod-east", Instance: "admin",
		Action: ActionAgentUpgrade, Session: "upg-acc", CorrelationID: "upgrade_acc_1",
		Status: "accepted", CommandSummary: "doops_agent_upgrade phase=preflight", StartedAt: now,
	})
	if err != nil {
		t.Fatalf("StartAudit accepted upgrade: %v", err)
	}
	observingUpgradeID, err := store.StartAudit(AuditEvent{
		UserID: admin.ID, Username: admin.Name, Cluster: "prod-east", Instance: "admin",
		Action: ActionAgentUpgrade, Session: "upg-obs", CorrelationID: "upgrade_acc_1",
		Status: "observing", CommandSummary: "doops_agent_upgrade phase=observe", StartedAt: now,
	})
	if err != nil {
		t.Fatalf("StartAudit observing upgrade: %v", err)
	}
	failedUpgradeID, err := store.StartAudit(AuditEvent{
		UserID: admin.ID, Username: admin.Name, Cluster: "prod-east", Instance: "admin",
		Action: ActionAgentUpgrade, Session: "upg-err", CorrelationID: "upgrade_err_1",
		CommandSummary: "doops_agent_upgrade phase=apply", StartedAt: now,
	})
	if err != nil {
		t.Fatalf("StartAudit failed upgrade: %v", err)
	}
	if err := store.FinishAudit(failedUpgradeID, AuditFinish{Status: "error", Error: "upgrade_rollout_failed", EndedAt: now.Add(time.Second)}); err != nil {
		t.Fatalf("FinishAudit failed upgrade: %v", err)
	}
	liveExecID, err := store.StartAudit(AuditEvent{
		UserID: admin.ID, Username: admin.Name, Cluster: "prod-east", Instance: "admin",
		Action: ActionExec, Session: "live-1", CommandSummary: "kubectl get pods", StartedAt: now,
	})
	if err != nil {
		t.Fatalf("StartAudit live exec: %v", err)
	}

	afterData, err := store.LoadPlatformMonitorData(ctx, platformMonitorQuery{
		FromMs:  now.Add(-time.Minute).UnixMilli(),
		ToMs:    now.Add(time.Minute).UnixMilli(),
		UserID:  admin.ID,
		IsAdmin: true,
	})
	if err != nil {
		t.Fatalf("LoadPlatformMonitorData after upgrade events: %v", err)
	}
	if len(afterData.RunningOps) != 1 || afterData.RunningOps[0].ID != liveExecID {
		t.Fatalf("RunningOps = %+v, want only live exec %d (must exclude upgrade accepted=%d observing=%d)",
			afterData.RunningOps, liveExecID, acceptedUpgradeID, observingUpgradeID)
	}
	var sawFailedUpgrade, sawAcceptedUpgrade bool
	for _, ev := range afterData.WindowEvents {
		if ev.ID == failedUpgradeID {
			sawFailedUpgrade = true
		}
		if ev.ID == acceptedUpgradeID || ev.ID == observingUpgradeID {
			sawAcceptedUpgrade = true
		}
	}
	if !sawFailedUpgrade || sawAcceptedUpgrade {
		t.Fatalf("WindowEvents filter mismatch: sawFailed=%v sawAcceptedOrObserving=%v", sawFailedUpgrade, sawAcceptedUpgrade)
	}
}
