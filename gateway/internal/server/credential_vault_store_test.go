package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoCredentialStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	payload := json.RawMessage(`{"data":{"token":"synthetic-canary"}}`)

	if _, err := nilStore.CreateCredentialAudited(CredentialCreateRequest{Name: "cred-a", Scope: CredentialScopePlatform, Type: agentserver.CredentialTypeOpaque, CreatedBy: "usr_1"}, 0); err == nil {
		t.Fatal("nil MongoGatewayStore CreateCredentialAudited must fail closed")
	}
	if _, err := nilStore.CredentialByID("cred_1"); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialByID must fail closed")
	}
	if _, err := nilStore.ListCredentials(CredentialListFilter{}); err == nil {
		t.Fatal("nil MongoGatewayStore ListCredentials must fail closed")
	}
	if _, err := nilStore.PutCredentialVersionAudited(CredentialVersionPutRequest{CredentialID: "cred_1", Payload: payload, CreatedBy: "usr_1"}, 0); err == nil {
		t.Fatal("nil MongoGatewayStore PutCredentialVersionAudited must fail closed")
	}
	if _, err := nilStore.CredentialVersionByID("cred_1", "credver_1"); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialVersionByID must fail closed")
	}
	if _, err := nilStore.CredentialVersionByState("cred_1", CredentialVersionActive); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialVersionByState must fail closed")
	}
	if _, err := nilStore.CredentialVersions("cred_1"); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialVersions must fail closed")
	}
	if _, err := nilStore.ActiveCredentialVersion("cred_1"); err == nil {
		t.Fatal("nil MongoGatewayStore ActiveCredentialVersion must fail closed")
	}
	if _, err := nilStore.ResolveCredentialPayload("cred_1", "credver_1"); err == nil {
		t.Fatal("nil MongoGatewayStore ResolveCredentialPayload must fail closed")
	}
	if err := nilStore.PromoteCredentialVersionAudited("cred_1", "credver_1", "usr_1", 0); err == nil {
		t.Fatal("nil MongoGatewayStore PromoteCredentialVersionAudited must fail closed")
	}
	if err := nilStore.validateUserTokenAuth(TokenAuth{Kind: TokenKindUser, TokenID: "tok_1", UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore validateUserTokenAuth must fail closed")
	}
	if _, err := nilStore.ListCredentialAccess("usr_1", "prod", "main"); err == nil {
		t.Fatal("nil MongoGatewayStore ListCredentialAccess must fail closed")
	}
	if _, err := nilStore.BeginCredentialRevocation("cred_1", "usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore BeginCredentialRevocation must fail closed")
	}
	if err := nilStore.FinalizeCredentialRevocationAudited("cred_1", 0); err == nil {
		t.Fatal("nil MongoGatewayStore FinalizeCredentialRevocationAudited must fail closed")
	}
	if _, err := nilStore.ForceFinalizeOfflineCredentialRevocation("cred_1", "reason", 0); err == nil {
		t.Fatal("nil MongoGatewayStore ForceFinalizeOfflineCredentialRevocation must fail closed")
	}
	if _, err := nilStore.ClearPlatformSharedModelIfMatches("cred_1", "usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore ClearPlatformSharedModelIfMatches must fail closed")
	}
	if _, err := nilStore.PlatformModelPolicy(); err == nil {
		t.Fatal("nil MongoGatewayStore PlatformModelPolicy must fail closed")
	}
	if _, err := nilStore.CreateCredentialGrantAudited(CredentialGrantCreateRequest{CredentialID: "cred_1", CreatedBy: "usr_1"}, 0); err == nil {
		t.Fatal("nil MongoGatewayStore CreateCredentialGrantAudited must fail closed")
	}
	if _, err := nilStore.BeginCredentialGrantRevocation("cred_1", "grant_1", "usr_1"); err == nil {
		t.Fatal("nil MongoGatewayStore BeginCredentialGrantRevocation must fail closed")
	}
	if _, err := nilStore.FinalizeCredentialGrantRevocation("cred_1", "grant_1", 0); err == nil {
		t.Fatal("nil MongoGatewayStore FinalizeCredentialGrantRevocation must fail closed")
	}
	if _, _, err := nilStore.ForceFinalizeOfflineCredentialGrantRevocation("cred_1", "grant_1", "reason", 0); err == nil {
		t.Fatal("nil MongoGatewayStore ForceFinalizeOfflineCredentialGrantRevocation must fail closed")
	}
	if _, err := nilStore.ActiveCredentialGrants("cred_1"); err == nil {
		t.Fatal("nil MongoGatewayStore ActiveCredentialGrants must fail closed")
	}
	if _, err := nilStore.CredentialGrants("cred_1"); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialGrants must fail closed")
	}
	if _, err := nilStore.CredentialGrantsForContext("cred_1", agentserver.CredentialGrantScope{Cluster: "prod", Instance: "main"}); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialGrantsForContext must fail closed")
	}
	if err := nilStore.RecordCredentialVerification(CredentialVerification{CredentialID: "cred_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore RecordCredentialVerification must fail closed")
	}
	if err := nilStore.RecordCredentialVerificationsAudited(nil, 0, AuditFinish{}); err == nil {
		t.Fatal("nil MongoGatewayStore RecordCredentialVerificationsAudited must fail closed")
	}
	if _, err := nilStore.CredentialVerifications("cred_1", "credver_1"); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialVerifications must fail closed")
	}
	if _, err := nilStore.AuthorizeCredentialUse(CredentialUseRequest{ActorID: "usr_1", CredentialID: "cred_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore AuthorizeCredentialUse must fail closed")
	}
	if _, err := nilStore.RecordCredentialMaterializationIntent(agentserver.CredentialMaterializeRequest{CredentialID: "cred_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore RecordCredentialMaterializationIntent must fail closed")
	}
	if err := nilStore.CompleteCredentialMaterialization("credmat_1", agentserver.CredentialMaterialization{}); err == nil {
		t.Fatal("nil MongoGatewayStore CompleteCredentialMaterialization must fail closed")
	}
	if err := nilStore.MarkCredentialMaterializationUnknown("credmat_1", "cat"); err == nil {
		t.Fatal("nil MongoGatewayStore MarkCredentialMaterializationUnknown must fail closed")
	}
	if err := nilStore.MarkCredentialMaterializationFailed(CredentialMaterializationRecord{ID: "credmat_1"}, "cat"); err == nil {
		t.Fatal("nil MongoGatewayStore MarkCredentialMaterializationFailed must fail closed")
	}
	if err := nilStore.MarkCredentialMaterializationCleaned(agentserver.CredentialMaterializeRequest{}); err == nil {
		t.Fatal("nil MongoGatewayStore MarkCredentialMaterializationCleaned must fail closed")
	}
	if err := nilStore.MarkCredentialMaterializationContextCleaned(agentserver.CredentialMaterializeRequest{}); err == nil {
		t.Fatal("nil MongoGatewayStore MarkCredentialMaterializationContextCleaned must fail closed")
	}
	if _, err := nilStore.CredentialMaterializations("cred_1", "", ""); err == nil {
		t.Fatal("nil MongoGatewayStore CredentialMaterializations must fail closed")
	}
	if _, err := nilStore.ResolveCredentialBundle("usr_1", "bundle"); err == nil {
		t.Fatal("nil MongoGatewayStore ResolveCredentialBundle must fail closed")
	}
	if _, err := nilStore.CreateCredentialBundleAudited(CredentialBundleCreateRequest{Name: "bundle", CreatedBy: "usr_1"}, 0); err == nil {
		t.Fatal("nil MongoGatewayStore CreateCredentialBundleAudited must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.CredentialByID("cred_1"); err == nil {
		t.Fatal("uninitialized MongoGatewayStore CredentialByID must fail closed")
	}
	if _, err := emptyStore.ResolveCredentialPayload("cred_1", "credver_1"); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ResolveCredentialPayload must fail closed")
	}
	if err := emptyStore.validateUserTokenAuth(TokenAuth{Kind: TokenKindUser, TokenID: "tok_1", UserID: "usr_1"}); err == nil {
		t.Fatal("uninitialized MongoGatewayStore validateUserTokenAuth must fail closed")
	}
	if _, err := emptyStore.AuthorizeCredentialUse(CredentialUseRequest{ActorID: "usr_1", CredentialID: "cred_1"}); err == nil {
		t.Fatal("uninitialized MongoGatewayStore AuthorizeCredentialUse must fail closed")
	}
}

func TestGatewayMongoCredentialDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	canaryPlain := "DOOPS_SYNTHETIC_CANARY_NEVER_STORE"

	credDoc := buildMongoCredentialDoc(CredentialResource{
		ID:        "cred_123",
		Name:      "registry-canary",
		Scope:     CredentialScopePersonal,
		OwnerID:   "usr_alice",
		Type:      agentserver.CredentialTypeOpaque,
		State:     CredentialStateActive,
		CreatedBy: "usr_alice",
		CreatedAt: now,
		UpdatedAt: now,
	})
	rawCred, err := bson.MarshalExtJSON(credDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential"`, `"name":"registry-canary"`, `"scope":"personal"`, `"owner_id":"usr_alice"`} {
		if !strings.Contains(string(rawCred), want) {
			t.Fatalf("credential doc missing %s: %s", want, rawCred)
		}
	}

	verDoc := buildMongoCredentialVersionDoc(CredentialVersion{
		ID:            "credver_456",
		CredentialID:  "cred_123",
		PayloadDigest: "sha256:abc",
		State:         CredentialVersionStaged,
		CreatedBy:     "usr_alice",
		CreatedAt:     now,
	}, "v2:opaque-ciphertext-envelope", now)
	rawVer, err := bson.MarshalExtJSON(verDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential version doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential_version"`, `"credential_id":"cred_123"`, `"payload_ciphertext":"v2:opaque-ciphertext-envelope"`, `"state":"staged"`} {
		if !strings.Contains(string(rawVer), want) {
			t.Fatalf("credential version doc missing %s: %s", want, rawVer)
		}
	}
	if strings.Contains(string(rawCred), canaryPlain) || strings.Contains(string(rawVer), canaryPlain) {
		t.Fatal("credential metadata docs must never contain plaintext payload material")
	}

	grantDoc := buildMongoCredentialGrantDoc(CredentialGrant{
		ID:           "credgrant_1",
		CredentialID: "cred_123",
		State:        CredentialStateActive,
		CreatedBy:    "usr_alice",
		CreatedAt:    now,
	}, `{"cluster":"prod-east","instance":"edge-a","use":"opaqueSecret"}`)
	rawGrant, err := bson.MarshalExtJSON(grantDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential grant doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential_grant"`, `"id":"credgrant_1"`, `"credential_id":"cred_123"`} {
		if !strings.Contains(string(rawGrant), want) {
			t.Fatalf("credential grant doc missing %s: %s", want, rawGrant)
		}
	}

	verifyDoc := buildMongoCredentialVerificationDoc(CredentialVerification{
		ID:           "credverify_1",
		CredentialID: "cred_123",
		VersionID:    "credver_456",
		GrantID:      "credgrant_1",
		Use:          agentserver.CredentialUseOpaqueSecret,
		Request:      agentserver.CredentialMaterializeRequest{Cluster: "prod-east", Instance: "edge-a", Scope: agentserver.CredentialGrantScope{Cluster: "prod-east", Instance: "edge-a", Namespace: "default", Use: agentserver.CredentialUseOpaqueSecret}},
		Status:       "verified",
		VerifiedAt:   now,
	}, `{"cluster":"prod-east","instance":"edge-a"}`, `{"status":"verified"}`)
	rawVerify, err := bson.MarshalExtJSON(verifyDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential verification doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential_verification"`, `"grant_id":"credgrant_1"`, `"status":"verified"`} {
		if !strings.Contains(string(rawVerify), want) {
			t.Fatalf("credential verification doc missing %s: %s", want, rawVerify)
		}
	}

	matDoc := buildMongoCredentialMaterializationDoc(CredentialMaterializationRecord{
		ID:           "credmat_1",
		CredentialID: "cred_123",
		VersionID:    "credver_456",
		GrantID:      "credgrant_1",
		Use:          agentserver.CredentialUseOpaqueSecret,
		ContextKey:   "ctx_1",
		Status:       "pending",
		CreatedAt:    now,
		UpdatedAt:    now,
	}, `{"cluster":"prod-east","instance":"edge-a"}`, `{}`)
	rawMat, err := bson.MarshalExtJSON(matDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential materialization doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential_materialization"`, `"id":"credmat_1"`, `"status":"pending"`} {
		if !strings.Contains(string(rawMat), want) {
			t.Fatalf("credential materialization doc missing %s: %s", want, rawMat)
		}
	}

	bundleDoc := buildMongoCredentialBundleDoc(CredentialBundle{
		ID:        "credbundle_1",
		Name:      "deploy-bundle",
		Scope:     CredentialScopePlatform,
		State:     CredentialStateActive,
		CreatedBy: "usr_admin",
		CreatedAt: now,
		UpdatedAt: now,
		Items:     []CredentialBundleItem{{CredentialID: "cred_123"}},
	})
	rawBundle, err := bson.MarshalExtJSON(bundleDoc, false, false)
	if err != nil {
		t.Fatalf("marshal credential bundle doc: %v", err)
	}
	for _, want := range []string{`"kind":"credential_bundle"`, `"name":"deploy-bundle"`, `"cred_123"`} {
		if !strings.Contains(string(rawBundle), want) {
			t.Fatalf("credential bundle doc missing %s: %s", want, rawBundle)
		}
	}
	for _, raw := range [][]byte{rawGrant, rawVerify, rawMat, rawBundle} {
		if strings.Contains(string(raw), canaryPlain) {
			t.Fatal("credential lifecycle docs must never contain plaintext canary material")
		}
	}
}

func TestGatewayMongoCredentialVersionLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	testKey := make([]byte, 32)
	for i := range testKey {
		testKey[i] = byte(i + 1)
	}
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", base64.StdEncoding.EncodeToString(testKey))

	// Seed users for permission isolation checks.
	if _, err := store.Collection("users").InsertMany(ctx, []any{
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "cred-admin", PasswordHash: "h", CreatedAt: now}, false, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_alice", Name: "cred-alice", PasswordHash: "h", CreatedAt: now}, false, false),
		buildMongoUserDoc(GatewayUser{ID: "usr_bob", Name: "cred-bob", PasswordHash: "h", CreatedAt: now}, false, false),
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}

	auditID, err := store.StartAudit(AuditEvent{
		UserID:   "usr_alice",
		Username: "cred-alice",
		Action:   ActionCredentialCreate,
	})
	if err != nil {
		t.Fatalf("StartAudit: %v", err)
	}

	aliceCred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "alice-opaque",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   "usr_alice",
		CreatedBy: "usr_alice",
	}, auditID)
	if err != nil {
		t.Fatalf("CreateCredentialAudited personal: %v", err)
	}
	platCred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "plat-opaque",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited platform: %v", err)
	}

	aliceList, err := store.ListCredentials(CredentialListFilter{ActorID: "usr_alice"})
	if err != nil {
		t.Fatalf("ListCredentials alice: %v", err)
	}
	if len(aliceList) != 1 || aliceList[0].ID != aliceCred.ID {
		t.Fatalf("unexpected alice personal credential list: %+v", aliceList)
	}
	bobList, err := store.ListCredentials(CredentialListFilter{ActorID: "usr_bob"})
	if err != nil {
		t.Fatalf("ListCredentials bob: %v", err)
	}
	if len(bobList) != 0 {
		t.Fatalf("bob must not see alice personal credentials: %+v", bobList)
	}

	v1Payload := json.RawMessage(`{"data":{"apiKey":"SYNTHETIC_CANARY_V1"}}`)
	if _, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: aliceCred.ID,
		Payload:      v1Payload,
		CreatedBy:    "usr_bob",
	}, 0); !errors.Is(err, ErrCredentialForbidden) {
		t.Fatalf("bob put version err = %v, want ErrCredentialForbidden", err)
	}

	v1, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: aliceCred.ID,
		Payload:      v1Payload,
		CreatedBy:    "usr_alice",
	}, 0)
	if err != nil || v1.State != CredentialVersionStaged {
		t.Fatalf("PutCredentialVersionAudited staged: v=%+v err=%v", v1, err)
	}

	resolved1, err := store.ResolveCredentialPayload(aliceCred.ID, v1.ID)
	if err != nil || string(resolved1) != string(v1Payload) {
		t.Fatalf("ResolveCredentialPayload v1 = (%s, %v), want %s", resolved1, err, v1Payload)
	}

	if err := store.PromoteCredentialVersionAudited(aliceCred.ID, v1.ID, "usr_bob", 0); !errors.Is(err, ErrCredentialForbidden) {
		t.Fatalf("bob promote err = %v, want ErrCredentialForbidden", err)
	}
	if err := store.PromoteCredentialVersionAudited(aliceCred.ID, v1.ID, "usr_alice", 0); err != nil {
		t.Fatalf("PromoteCredentialVersionAudited v1: %v", err)
	}

	active, err := store.ActiveCredentialVersion(aliceCred.ID)
	if err != nil || active.ID != v1.ID || active.State != CredentialVersionActive {
		t.Fatalf("ActiveCredentialVersion = (%+v, %v), want %s active", active, err, v1.ID)
	}

	// Rotate to v2 via staged + promote and verify v1 becomes superseded.
	v2Payload := json.RawMessage(`{"data":{"apiKey":"SYNTHETIC_CANARY_V2"}}`)
	v2, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: aliceCred.ID,
		Payload:      v2Payload,
		CreatedBy:    "usr_alice",
	}, 0)
	if err != nil {
		t.Fatalf("PutCredentialVersionAudited v2: %v", err)
	}
	if err := store.PromoteCredentialVersionAudited(aliceCred.ID, v2.ID, "usr_alice", 0); err != nil {
		t.Fatalf("PromoteCredentialVersionAudited v2: %v", err)
	}
	v1Reloaded, err := store.CredentialVersionByID(aliceCred.ID, v1.ID)
	if err != nil || v1Reloaded.State != CredentialVersionSuperseded {
		t.Fatalf("expected v1 superseded, got (%+v, %v)", v1Reloaded, err)
	}

	// Missing secret key must fail closed on encrypt & decrypt.
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "")
	if _, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: platCred.ID,
		Payload:      v1Payload,
		CreatedBy:    "usr_admin",
	}, 0); !errors.Is(err, ErrSecretKeyUnavailable) {
		t.Fatalf("missing key put err = %v, want ErrSecretKeyUnavailable", err)
	}
	if _, err := store.ResolveCredentialPayload(aliceCred.ID, v2.ID); !errors.Is(err, ErrSecretKeyUnavailable) {
		t.Fatalf("missing key resolve err = %v, want ErrSecretKeyUnavailable", err)
	}
}

func TestGatewayMongoCredentialFullLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	testKey := make([]byte, 32)
	for i := range testKey {
		testKey[i] = byte(i + 17)
	}
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", base64.StdEncoding.EncodeToString(testKey))

	if _, err := store.Collection("users").InsertMany(ctx, []any{
		buildMongoUserDoc(GatewayUser{ID: "usr_admin", Name: "cred-lc-admin", PasswordHash: "h", CreatedAt: now}, false, true),
		buildMongoUserDoc(GatewayUser{ID: "usr_op", Name: "cred-lc-op", PasswordHash: "h", CreatedAt: now}, false, false),
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoTargetGrantDoc("usr_op", "prod-east", "edge-a", now)); err != nil {
		t.Fatalf("seed target grant: %v", err)
	}

	cred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "prod-east-opaque-canary",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited: %v", err)
	}

	scope := agentserver.CredentialGrantScope{
		Cluster:   "prod-east",
		Instance:  "edge-a",
		Namespace: "default",
		Use:       agentserver.CredentialUseOpaqueSecret,
	}
	grant, err := store.CreateCredentialGrantAudited(CredentialGrantCreateRequest{
		CredentialID: cred.ID,
		Scope:        scope,
		CreatedBy:    "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialGrantAudited: %v", err)
	}

	payload := json.RawMessage(`{"data":{"token":"SYNTHETIC_LC_CANARY"}}`)
	staged, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: cred.ID,
		Payload:      payload,
		CreatedBy:    "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("PutCredentialVersionAudited: %v", err)
	}

	verifyReq := agentserver.CredentialMaterializeRequest{
		Cluster:        "prod-east",
		Instance:       "edge-a",
		CredentialID:   cred.ID,
		GrantID:        grant.ID,
		VersionID:      staged.ID,
		CredentialType: agentserver.CredentialTypeOpaque,
		Scope:          scope,
	}
	if err := store.RecordCredentialVerification(CredentialVerification{
		CredentialID: cred.ID,
		VersionID:    staged.ID,
		GrantID:      grant.ID,
		Use:          agentserver.CredentialUseOpaqueSecret,
		Request:      verifyReq,
		Evidence:     agentserver.CredentialMaterialization{CredentialID: cred.ID, GrantID: grant.ID, VersionID: staged.ID, Namespace: "default", Status: "verified"},
		Status:       "verified",
	}); err != nil {
		t.Fatalf("RecordCredentialVerification: %v", err)
	}
	vers, err := store.CredentialVerifications(cred.ID, staged.ID)
	if err != nil || len(vers) != 1 {
		t.Fatalf("CredentialVerifications = (%+v, %v), want 1", vers, err)
	}

	if err := store.PromoteCredentialVersionAudited(cred.ID, staged.ID, "usr_admin", 0); err != nil {
		t.Fatalf("PromoteCredentialVersionAudited: %v", err)
	}

	authUse, err := store.AuthorizeCredentialUse(CredentialUseRequest{
		ActorID:      "usr_op",
		CredentialID: cred.ID,
		Scope:        scope,
	})
	if err != nil || authUse.Version.ID != staged.ID || authUse.Grant.ID != grant.ID {
		t.Fatalf("AuthorizeCredentialUse = (%+v, %v)", authUse, err)
	}

	access, err := store.ListCredentialAccess("usr_op", "prod-east", "edge-a")
	if err != nil || len(access) != 1 {
		t.Fatalf("ListCredentialAccess = (%+v, %v), want 1", access, err)
	}

	intent, err := store.RecordCredentialMaterializationIntent(verifyReq)
	if err != nil {
		t.Fatalf("RecordCredentialMaterializationIntent: %v", err)
	}
	if err := store.CompleteCredentialMaterialization(intent.ID, agentserver.CredentialMaterialization{
		CredentialID: cred.ID,
		GrantID:      grant.ID,
		VersionID:    staged.ID,
		Namespace:    "default",
		Status:       "verified",
	}); err != nil {
		t.Fatalf("CompleteCredentialMaterialization: %v", err)
	}

	if _, err := store.BeginCredentialGrantRevocation(cred.ID, grant.ID, "usr_admin"); err != nil {
		t.Fatalf("BeginCredentialGrantRevocation: %v", err)
	}
	if _, err := store.FinalizeCredentialGrantRevocation(cred.ID, grant.ID, 0); !errors.Is(err, ErrCredentialCleanupPending) {
		t.Fatalf("FinalizeCredentialGrantRevocation before clean err = %v, want ErrCredentialCleanupPending", err)
	}
	if err := store.MarkCredentialMaterializationCleaned(verifyReq); err != nil {
		t.Fatalf("MarkCredentialMaterializationCleaned: %v", err)
	}
	revGrant, err := store.FinalizeCredentialGrantRevocation(cred.ID, grant.ID, 0)
	if err != nil || revGrant.State != CredentialStateRevoked {
		t.Fatalf("FinalizeCredentialGrantRevocation = (%+v, %v)", revGrant, err)
	}

	// Bundle create and resolve.
	bundle, err := store.CreateCredentialBundleAudited(CredentialBundleCreateRequest{
		Name:      "prod-east-bundle",
		Scope:     CredentialScopePlatform,
		CreatedBy: "usr_admin",
		Items:     []CredentialBundleItem{{CredentialID: cred.ID}},
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialBundleAudited: %v", err)
	}
	resolvedBundle, err := store.ResolveCredentialBundle("usr_op", bundle.Name)
	if err != nil || len(resolvedBundle.Items) != 1 || resolvedBundle.Items[0].CredentialID != cred.ID {
		t.Fatalf("ResolveCredentialBundle = (%+v, %v)", resolvedBundle, err)
	}

	// Force-offline resource revocation when a pending materialization exists.
	grant2, err := store.CreateCredentialGrantAudited(CredentialGrantCreateRequest{
		CredentialID: cred.ID,
		Scope:        scope,
		CreatedBy:    "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialGrantAudited grant2: %v", err)
	}
	intent2Req := verifyReq
	intent2Req.GrantID = grant2.ID
	if _, err := store.RecordCredentialMaterializationIntent(intent2Req); err != nil {
		t.Fatalf("RecordCredentialMaterializationIntent grant2: %v", err)
	}
	if _, err := store.BeginCredentialRevocation(cred.ID, "usr_admin"); err != nil {
		t.Fatalf("BeginCredentialRevocation: %v", err)
	}
	if err := store.FinalizeCredentialRevocationAudited(cred.ID, 0); !errors.Is(err, ErrCredentialCleanupPending) {
		t.Fatalf("FinalizeCredentialRevocationAudited err = %v, want ErrCredentialCleanupPending", err)
	}
	abandoned, err := store.ForceFinalizeOfflineCredentialRevocation(cred.ID, "target retired", 0)
	if err != nil || len(abandoned) != 1 || abandoned[0] != "prod-east/edge-a" {
		t.Fatalf("ForceFinalizeOfflineCredentialRevocation = (%v, %v), want [prod-east/edge-a]", abandoned, err)
	}
	reloadedCred, err := store.CredentialByID(cred.ID)
	if err != nil || reloadedCred.State != CredentialStateRevoked {
		t.Fatalf("expected revoked credential, got (%+v, %v)", reloadedCred, err)
	}
}
