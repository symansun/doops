package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoCredentialStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	payload := json.RawMessage(`{"data":{"token":"synthetic-canary"}}`)

	if _, err := nilStore.CreateCredentialAudited(CredentialCreateRequest{Name: "cred-a", Scope: CredentialScopePlatform, Type: CredentialTypeOpaque, CreatedBy: "usr_1"}, 0); err == nil {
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
}

func TestGatewayMongoCredentialDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	canaryPlain := "DOOPS_SYNTHETIC_CANARY_NEVER_STORE"

	credDoc := buildMongoCredentialDoc(CredentialResource{
		ID:        "cred_123",
		Name:      "registry-canary",
		Scope:     CredentialScopePersonal,
		OwnerID:   "usr_alice",
		Type:      CredentialTypeOpaque,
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
		Type:      CredentialTypeOpaque,
		OwnerID:   "usr_alice",
		CreatedBy: "usr_alice",
	}, auditID)
	if err != nil {
		t.Fatalf("CreateCredentialAudited personal: %v", err)
	}
	platCred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "plat-opaque",
		Scope:     CredentialScopePlatform,
		Type:      CredentialTypeOpaque,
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
