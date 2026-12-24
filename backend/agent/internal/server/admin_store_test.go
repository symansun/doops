package server

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoAdminStoreFailClosedWhenUninitialized(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore

	if _, err := nilStore.startMutationAudit(AuditEvent{Action: ActionExec}); err == nil {
		t.Fatal("nil MongoGatewayStore startMutationAudit must fail closed")
	}
	if err := nilStore.LoadManifestAudit(ctx, []AuditEvent{{ID: 1}}); err == nil {
		t.Fatal("nil MongoGatewayStore LoadManifestAudit must fail closed")
	}
	if err := nilStore.SetUserAdmin("usr_1", true); err == nil {
		t.Fatal("nil MongoGatewayStore SetUserAdmin must fail closed")
	}
	if _, err := nilStore.CreateUserWithPassword(CreateUserRequest{Name: "alice"}); err == nil {
		t.Fatal("nil MongoGatewayStore CreateUserWithPassword must fail closed")
	}
	if _, err := nilStore.ListUsers(); err == nil {
		t.Fatal("nil MongoGatewayStore ListUsers must fail closed")
	}
	if _, err := nilStore.FindUserByID("usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore FindUserByID must fail closed")
	}
	if _, err := nilStore.FindUserByName("alice"); err == nil {
		t.Fatal("nil MongoGatewayStore FindUserByName must fail closed")
	}
	if _, err := nilStore.FindUserByNameAny("alice"); err == nil {
		t.Fatal("nil MongoGatewayStore FindUserByNameAny must fail closed")
	}
	if err := nilStore.SetUserDisabledByAdmin("adm_1", "usr_1", true); err == nil {
		t.Fatal("nil MongoGatewayStore SetUserDisabledByAdmin must fail closed")
	}
	if err := nilStore.DisableUserSelf("usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DisableUserSelf must fail closed")
	}
	if err := nilStore.DeleteUser("usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteUser must fail closed")
	}
	if err := nilStore.DeleteUserByAdmin("adm_1", "usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteUserByAdmin must fail closed")
	}
	if err := nilStore.SetUserPassword("usr_1", "Str0ngPass!Canary1"); err == nil {
		t.Fatal("nil MongoGatewayStore SetUserPassword must fail closed")
	}
	if err := nilStore.ChangeUserPassword("usr_1", "old", "Str0ngPass!Canary2"); err == nil {
		t.Fatal("nil MongoGatewayStore ChangeUserPassword must fail closed")
	}
	if _, err := nilStore.ListTokens(TokenKindUser); err == nil {
		t.Fatal("nil MongoGatewayStore ListTokens must fail closed")
	}
	if err := nilStore.GrantUser("usr_1", ScopeGrant{Cluster: "edge-a", Instance: "gateway"}); err == nil {
		t.Fatal("nil MongoGatewayStore GrantUser must fail closed")
	}
	if _, err := nilStore.ListGrants(""); err == nil {
		t.Fatal("nil MongoGatewayStore ListGrants must fail closed")
	}
	if err := nilStore.DeleteGrant(1); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteGrant must fail closed")
	}
	if _, err := nilStore.ArchiveAgentStatus("edge-a", "gateway", "adm_1", time.Now()); err == nil {
		t.Fatal("nil MongoGatewayStore ArchiveAgentStatus must fail closed")
	}
	if _, err := nilStore.UnarchiveAgentStatus("edge-a", "gateway"); err == nil {
		t.Fatal("nil MongoGatewayStore UnarchiveAgentStatus must fail closed")
	}
	if _, err := nilStore.DeleteOfflineAgentStatus("edge-a", "gateway"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteOfflineAgentStatus must fail closed")
	}
	if _, err := nilStore.CreateAgentInstance(ctx, AgentInstanceCreateRequest{}); err == nil {
		t.Fatal("nil MongoGatewayStore CreateAgentInstance must fail closed")
	}
	if _, err := nilStore.GetAgentInstance(ctx, "ai-1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetAgentInstance must fail closed")
	}
	if _, err := nilStore.ListAgentInstances(ctx); err == nil {
		t.Fatal("nil MongoGatewayStore ListAgentInstances must fail closed")
	}
	if _, err := nilStore.ListAgentAssignments(ctx, "ai-1"); err == nil {
		t.Fatal("nil MongoGatewayStore ListAgentAssignments must fail closed")
	}
	if _, err := nilStore.AssignAgentInstanceWithGrant(ctx, "ai-1", "usr_1", "operator", "adm_1"); err == nil {
		t.Fatal("nil MongoGatewayStore AssignAgentInstanceWithGrant must fail closed")
	}
	if err := nilStore.RevokeAgentInstanceAssignment(ctx, "ai-1", "usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore RevokeAgentInstanceAssignment must fail closed")
	}
	if _, err := nilStore.RequestDeleteAgentInstance(ctx, "ai-1", "cleanup"); err == nil {
		t.Fatal("nil MongoGatewayStore RequestDeleteAgentInstance must fail closed")
	}
	if _, _, err := nilStore.CreateWebhookEndpoint(ctx, WebhookCreateInput{}); err == nil {
		t.Fatal("nil MongoGatewayStore CreateWebhookEndpoint must fail closed")
	}
	if _, err := nilStore.GetWebhookEndpoint(ctx, "wh_1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetWebhookEndpoint must fail closed")
	}
	if _, err := nilStore.ListWebhookEndpoints(ctx); err == nil {
		t.Fatal("nil MongoGatewayStore ListWebhookEndpoints must fail closed")
	}
	if _, err := nilStore.UpdateWebhookEndpoint(ctx, "wh_1", WebhookUpdateInput{}); err == nil {
		t.Fatal("nil MongoGatewayStore UpdateWebhookEndpoint must fail closed")
	}
	if err := nilStore.DeleteWebhookEndpoint(ctx, "wh_1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeleteWebhookEndpoint must fail closed")
	}
	if _, err := nilStore.RotateWebhookSecret(ctx, "wh_1"); err == nil {
		t.Fatal("nil MongoGatewayStore RotateWebhookSecret must fail closed")
	}
	if _, _, err := nilStore.EnqueuePlatformEvent(ctx, PlatformEvent{}); err == nil {
		t.Fatal("nil MongoGatewayStore EnqueuePlatformEvent must fail closed")
	}
	if _, err := nilStore.EnqueueWebhookTestEvent(ctx, "wh_1", "adm_1"); err == nil {
		t.Fatal("nil MongoGatewayStore EnqueueWebhookTestEvent must fail closed")
	}
	if _, err := nilStore.ListWebhookDeliveries(ctx, "wh_1", 10); err == nil {
		t.Fatal("nil MongoGatewayStore ListWebhookDeliveries must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.ListUsers(); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ListUsers must fail closed")
	}
}

func TestGatewayMongoAdminDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	grantDoc := buildMongoTargetGrantDocWithID(42, "usr_canary", "edge-a", "gateway", now)
	rawGrant, err := bson.MarshalExtJSON(grantDoc, false, false)
	if err != nil {
		t.Fatalf("marshal grant doc: %v", err)
	}
	for _, want := range []string{`"kind":"grant"`, `"id":42`, `"user_id":"usr_canary"`, `"cluster":"edge-a"`, `"instance":"gateway"`} {
		if !strings.Contains(string(rawGrant), want) {
			t.Fatalf("grant doc missing %s: %s", want, rawGrant)
		}
	}

	aiDoc := buildMongoAgentInstanceDoc(AgentInstance{
		ID:              "ai-1",
		RequestID:       "req-1",
		Name:            "edge-a-agent",
		TenantID:        "edge-a",
		Cluster:         "edge-a",
		Instance:        "gateway",
		Namespace:       "doops-agents",
		GatewayURL:      "https://gateway.example.invalid",
		ImageRepository: "registry.example.invalid/doops/agent",
		ImageDigest:     "sha256:" + strings.Repeat("a", 64),
		SkillProfile:    "general-ops",
		SkillSlugs:      []string{"k8s"},
		Kubeconfig:      "serviceAccount",
		Status:          "pending",
		CreatedBy:       "adm_1",
		CreatedAt:       formatTime(now),
		UpdatedAt:       formatTime(now),
	})
	rawAI, err := bson.MarshalExtJSON(aiDoc, false, false)
	if err != nil {
		t.Fatalf("marshal agent instance doc: %v", err)
	}
	for _, want := range []string{`"kind":"agent_instance"`, `"id":"ai-1"`, `"cluster":"edge-a"`, `"instance":"gateway"`} {
		if !strings.Contains(string(rawAI), want) {
			t.Fatalf("agent instance doc missing %s: %s", want, rawAI)
		}
	}
}

func TestGatewayMongoAdminStoreIntegration(t *testing.T) {
	t.Setenv(secretKeyEnv, strings.Repeat("m", 32))
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{
		Name:     "admin-canary",
		Password: "InitCanary!Pass1",
	})
	if err != nil {
		t.Fatalf("CreateUserWithPassword admin: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if !store.UserIsPlatformAdmin(adminUser.ID) {
		t.Fatal("adminUser must be platform admin")
	}

	opUser, err := store.CreateUserWithPassword(CreateUserRequest{
		Name:     "operator-canary",
		Password: "InitCanary!Pass2",
	})
	if err != nil {
		t.Fatalf("CreateUserWithPassword operator: %v", err)
	}
	if err := store.SetUserDisabledByAdmin(adminUser.ID, adminUser.ID, true); !errors.Is(err, ErrCannotDisableSelf) {
		t.Fatalf("expected ErrCannotDisableSelf, got %v", err)
	}
	if err := store.DisableUserSelf(adminUser.ID); !errors.Is(err, ErrCannotDisableLastAdmin) {
		t.Fatalf("expected ErrCannotDisableLastAdmin, got %v", err)
	}
	if err := store.DeleteUserByAdmin(adminUser.ID, adminUser.ID); !errors.Is(err, ErrCannotDeleteSelf) {
		t.Fatalf("expected ErrCannotDeleteSelf, got %v", err)
	}

	tok, err := store.CreateToken(CreateTokenRequest{
		Kind:   TokenKindUser,
		UserID: opUser.ID,
		Name:   "canary-token",
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	tokens, err := store.ListTokens(TokenKindUser)
	if err != nil || len(tokens) != 1 || tokens[0].ID != tok.ID || tokens[0].Revoked {
		t.Fatalf("ListTokens = (%+v, %v)", tokens, err)
	}

	if err := store.ChangeUserPassword(opUser.ID, "InitCanary!Pass2", "NewCanary!Pass34"); err != nil {
		t.Fatalf("ChangeUserPassword: %v", err)
	}
	tokensAfterPass, err := store.ListTokens(TokenKindUser)
	if err != nil || len(tokensAfterPass) != 0 {
		t.Fatalf("expected password change to delete tokens, got (%+v, %v)", tokensAfterPass, err)
	}

	if err := store.GrantUser(opUser.ID, ScopeGrant{Cluster: "edge-a", Instance: "gateway"}); err != nil {
		t.Fatalf("GrantUser: %v", err)
	}
	// Repeating grant must stay idempotent.
	if err := store.GrantUser(opUser.ID, ScopeGrant{Cluster: "edge-a", Instance: "gateway"}); err != nil {
		t.Fatalf("GrantUser repeat: %v", err)
	}
	grants, err := store.ListGrants(opUser.ID)
	if err != nil || len(grants) != 1 || grants[0].ID <= 0 || grants[0].UserName != "operator-canary" {
		t.Fatalf("ListGrants = (%+v, %v)", grants, err)
	}

	// Mutation audit probe & manifest audit loading.
	auditID, err := store.startMutationAudit(AuditEvent{
		UserID:   adminUser.ID,
		Username: adminUser.Name,
		Action:   ActionAdmin,
		Cluster:  "edge-a",
		Instance: "gateway",
	})
	if err != nil || auditID <= 0 {
		t.Fatalf("startMutationAudit = (%d, %v)", auditID, err)
	}
	if _, err := store.Collection("audit_events").InsertOne(ctx, bson.D{
		{Key: "kind", Value: "agent_resource_audit"},
		{Key: "status", Value: "recorded"},
		{Key: "updated_at", Value: formatTime(time.Now().UTC())},
		{Key: "manifest", Value: bson.D{
			{Key: "audit_id", Value: auditID},
			{Key: "manifest_revision", Value: uint64(7)},
			{Key: "resource_refs", Value: []string{"deployment:doops/doops-gateway"}},
		}},
	}); err != nil {
		t.Fatalf("insert agent_resource_audit: %v", err)
	}
	events, err := store.ListAuditFiltered(AuditFilter{Cluster: "edge-a", Limit: 10})
	if err != nil || len(events) != 1 || events[0].Status != "running" {
		t.Fatalf("ListAuditFiltered = (%+v, %v)", events, err)
	}
	if err := store.LoadManifestAudit(ctx, events); err != nil {
		t.Fatalf("LoadManifestAudit: %v", err)
	}
	if events[0].ManifestRevision != 7 || len(events[0].ResourceRefs) != 1 {
		t.Fatalf("unexpected manifest audit: %+v", events[0])
	}

	// Agent status archive / unarchive / decommission.
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:       "edge-a",
		Instance:      "gateway",
		TokenID:       "tok_agent_canary",
		Remote:        "10.0.0.1",
		ReleaseCommit: "commit-1",
		Mode:          "k8s",
		Generation:    1,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	if _, err := store.ArchiveAgentStatus("edge-a", "gateway", adminUser.ID, time.Now()); !errors.Is(err, ErrAgentStatusOnline) {
		t.Fatalf("expected ErrAgentStatusOnline, got %v", err)
	}
	if err := store.MarkAgentOffline("edge-a", "gateway", 1, time.Now().UTC()); err != nil {
		t.Fatalf("MarkAgentOffline: %v", err)
	}
	archived, err := store.ArchiveAgentStatus("edge-a", "gateway", adminUser.ID, time.Now().UTC())
	if err != nil || archived.ArchivedAt.IsZero() {
		t.Fatalf("ArchiveAgentStatus = (%+v, %v)", archived, err)
	}
	unarchived, err := store.UnarchiveAgentStatus("edge-a", "gateway")
	if err != nil || !unarchived.ArchivedAt.IsZero() {
		t.Fatalf("UnarchiveAgentStatus = (%+v, %v)", unarchived, err)
	}
	decomm, err := store.DeleteOfflineAgentStatus("edge-a", "gateway")
	if err != nil || !decomm.Deleted || decomm.Remaining.UserGrants != 1 {
		t.Fatalf("DeleteOfflineAgentStatus = (%+v, %v)", decomm, err)
	}
	if err := store.DeleteGrant(grants[0].ID); err != nil {
		t.Fatalf("DeleteGrant: %v", err)
	}

	// Agent orchestration lifecycle.
	req := AgentInstanceCreateRequest{
		RequestID:       "req-mongo-admin-1",
		Name:            "edge-a-gw",
		TenantID:        "edge-a",
		Cluster:         "edge-a",
		Instance:        "gateway",
		Namespace:       "doops-agents",
		GatewayURL:      "https://gateway.example.invalid",
		ImageRepository: "registry.example.invalid/doops/agent",
		ImageDigest:     "sha256:" + strings.Repeat("b", 64),
		SkillProfile:    "general-ops",
		SkillSlugs:      []string{"k8s"},
		Kubeconfig:      "serviceAccount",
		CreatedBy:       adminUser.ID,
	}
	inst, err := store.CreateAgentInstance(ctx, req)
	if err != nil || inst.Status != "pending" {
		t.Fatalf("CreateAgentInstance = (%+v, %v)", inst, err)
	}
	instRetry, err := store.CreateAgentInstance(ctx, req)
	if err != nil || instRetry.ID != inst.ID {
		t.Fatalf("CreateAgentInstance idempotent retry = (%+v, %v)", instRetry, err)
	}
	if _, err := store.Collection("targets").UpdateOne(
		ctx,
		bson.D{{Key: "kind", Value: "agent_instance"}, {Key: "instance.id", Value: inst.ID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "status", Value: "ready"}, {Key: "instance.status", Value: "ready"}}}},
	); err != nil {
		t.Fatalf("set agent instance ready: %v", err)
	}
	assignment, err := store.AssignAgentInstanceWithGrant(ctx, inst.ID, opUser.ID, "operator", adminUser.ID)
	if err != nil || !assignment.GrantCreated {
		t.Fatalf("AssignAgentInstanceWithGrant = (%+v, %v)", assignment, err)
	}
	if !store.UserCanUseTarget(opUser.ID, "edge-a", "gateway") {
		t.Fatal("assigned user must be granted target access")
	}
	if err := store.RevokeAgentInstanceAssignment(ctx, inst.ID, opUser.ID); err != nil {
		t.Fatalf("RevokeAgentInstanceAssignment: %v", err)
	}
	if err := store.RevokeAgentInstanceAssignment(ctx, inst.ID, opUser.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows on second revoke, got %v", err)
	}
	if store.UserCanUseTarget(opUser.ID, "edge-a", "gateway") {
		t.Fatal("revoking assignment must remove assignment-created grant")
	}
	delInst, err := store.RequestDeleteAgentInstance(ctx, inst.ID, "cleanup")
	if err != nil || delInst.Status != "deleting" {
		t.Fatalf("RequestDeleteAgentInstance = (%+v, %v)", delInst, err)
	}

	// Delete operator fails due to historical assignment reference, then test disable/delete of a fresh user.
	if err := store.DeleteUserByAdmin(adminUser.ID, opUser.ID); !errors.Is(err, ErrUserHasReferencedResources) {
		t.Fatalf("expected ErrUserHasReferencedResources, got %v", err)
	}
	tempUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "temp-canary", Password: "InitCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUserWithPassword temp: %v", err)
	}
	if err := store.DeleteUserByAdmin(adminUser.ID, tempUser.ID); err != nil {
		t.Fatalf("DeleteUserByAdmin temp: %v", err)
	}
	if _, err := store.FindUserByID(tempUser.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for deleted temp user, got %v", err)
	}

	// Webhook management lifecycle (literal public IP skips DNS dependency).
	woken := false
	store.webhookWake = func() { woken = true }
	ep, secret, err := store.CreateWebhookEndpoint(ctx, WebhookCreateInput{
		Name:         "edge-a-alerts",
		URL:          "https://93.184.216.34/doops",
		ScopeCluster: "edge-a",
		EventTypes:   []string{"agent.connected", "execution.finished"},
		CreatedBy:    adminUser.ID,
	})
	if err != nil || secret == "" || ep.URLHost != "93.184.216.34" {
		t.Fatalf("CreateWebhookEndpoint = (%+v, len=%d, %v)", ep, len(secret), err)
	}
	rotated, err := store.RotateWebhookSecret(ctx, ep.ID)
	if err != nil || rotated == "" || rotated == secret {
		t.Fatalf("RotateWebhookSecret = (len=%d, %v)", len(rotated), err)
	}
	evID, err := store.EnqueueWebhookTestEvent(ctx, ep.ID, adminUser.ID)
	if err != nil || evID == "" || !woken {
		t.Fatalf("EnqueueWebhookTestEvent = (%q, woken=%v, %v)", evID, woken, err)
	}
	deliveries, err := store.ListWebhookDeliveries(ctx, ep.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "pending" {
		t.Fatalf("ListWebhookDeliveries = (%+v, %v)", deliveries, err)
	}
	disabled := false
	updatedEp, err := store.UpdateWebhookEndpoint(ctx, ep.ID, WebhookUpdateInput{Enabled: &disabled})
	if err != nil || updatedEp.Enabled {
		t.Fatalf("UpdateWebhookEndpoint disable = (%+v, %v)", updatedEp, err)
	}
	deliveriesAfterDisable, err := store.ListWebhookDeliveries(ctx, ep.ID, 10)
	if err != nil || len(deliveriesAfterDisable) != 1 || deliveriesAfterDisable[0].ErrorCategory != "endpoint_disabled" {
		t.Fatalf("ListWebhookDeliveries after disable = (%+v, %v)", deliveriesAfterDisable, err)
	}
	if err := store.DeleteWebhookEndpoint(ctx, ep.ID); err != nil {
		t.Fatalf("DeleteWebhookEndpoint: %v", err)
	}
	if _, err := store.GetWebhookEndpoint(ctx, ep.ID); !errors.Is(err, ErrWebhookNotFound) {
		t.Fatalf("expected ErrWebhookNotFound after delete, got %v", err)
	}
}
