package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoAuthStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	if _, err := nilStore.VerifyUserPassword("alice", "pw"); err == nil {
		t.Fatal("nil MongoGatewayStore VerifyUserPassword must fail closed")
	}
	if _, _, _, found := nilStore.lookupLoginAuditSubject("alice"); found {
		t.Fatal("nil MongoGatewayStore lookupLoginAuditSubject must return found=false")
	}
	if _, err := nilStore.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore CreateToken must fail closed")
	}
	if err := nilStore.RevokeToken("tok_1"); err == nil {
		t.Fatal("nil MongoGatewayStore RevokeToken must fail closed")
	}
	if _, err := nilStore.VerifyUserToken("tok"); err == nil {
		t.Fatal("nil MongoGatewayStore VerifyUserToken must fail closed")
	}
	if _, _, err := nilStore.CurrentUserTokenInfo(TokenAuth{Kind: TokenKindUser, TokenID: "tok_1", UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore CurrentUserTokenInfo must fail closed")
	}
	if err := nilStore.MaybeRenewPasswordLoginToken(TokenAuth{Kind: TokenKindUser, TokenID: "tok_1"}, time.Hour, time.Hour, time.Now()); err == nil {
		t.Fatal("nil MongoGatewayStore MaybeRenewPasswordLoginToken must fail closed")
	}
	if _, err := nilStore.RevokeExcessPasswordLoginTokens("usr_1", "tok_keep", 1, time.Now()); err == nil {
		t.Fatal("nil MongoGatewayStore RevokeExcessPasswordLoginTokens must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.VerifyUserToken("tok"); err == nil {
		t.Fatal("uninitialized MongoGatewayStore VerifyUserToken must fail closed")
	}
}

func TestGatewayMongoUserAndTokenDocBuilders(t *testing.T) {
	created := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	userDoc := buildMongoUserDoc(GatewayUser{
		ID:           "usr_alice",
		Name:         " alice ",
		PasswordHash: "$2a$10$hash",
		CreatedAt:    created,
	}, false, true)
	rawUser, err := bson.MarshalExtJSON(userDoc, false, false)
	if err != nil {
		t.Fatalf("marshal user doc: %v", err)
	}
	for _, want := range []string{`"kind":"user"`, `"status":"active"`, `"name":"alice"`, `"is_admin":1`} {
		if !strings.Contains(string(rawUser), want) {
			t.Fatalf("user doc missing %s: %s", want, rawUser)
		}
	}

	tokenDoc := buildMongoTokenDoc(CreateTokenRequest{
		Kind:      TokenKindUser,
		UserID:    "usr_alice",
		Name:      "web",
		IssuedVia: tokenIssuedViaPasswordLogin,
	}, "tok_123", "dgw_user_abcd", "sha256:deadbeef", "web", formatTime(created.Add(time.Hour)), created)
	rawToken, err := bson.MarshalExtJSON(tokenDoc, false, false)
	if err != nil {
		t.Fatalf("marshal token doc: %v", err)
	}
	for _, want := range []string{`"kind":"token"`, `"id":"tok_123"`, `"user_id":"usr_alice"`, `"issued_via":"` + tokenIssuedViaPasswordLogin + `"`} {
		if !strings.Contains(string(rawToken), want) {
			t.Fatalf("token doc missing %s: %s", want, rawToken)
		}
	}
}

func TestGatewayMongoAuthStoreRoundTripIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	hash, err := hashPassword("Str0ngPass!2026")
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	now := time.Now().UTC()
	userDoc := buildMongoUserDoc(GatewayUser{
		ID:           "usr_mongo_auth",
		Name:         "mongo-alice",
		PasswordHash: hash,
		CreatedAt:    now,
	}, false, true)
	if _, err := store.Collection("users").InsertOne(ctx, userDoc); err != nil {
		t.Fatalf("seed user doc: %v", err)
	}

	user, err := store.VerifyUserPassword("mongo-alice", "Str0ngPass!2026")
	if err != nil || user.ID != "usr_mongo_auth" {
		t.Fatalf("VerifyUserPassword = (%+v, %v)", user, err)
	}
	if _, err := store.VerifyUserPassword("mongo-alice", "wrong-pass"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong password err = %v, want ErrUnauthorized", err)
	}
	if uid, uname, disabled, found := store.lookupLoginAuditSubject("mongo-alice"); !found || disabled || uid != "usr_mongo_auth" || uname != "mongo-alice" {
		t.Fatalf("lookupLoginAuditSubject = (%q, %q, %v, %v)", uid, uname, disabled, found)
	}

	t1, err := store.CreateToken(CreateTokenRequest{
		UserID:    user.ID,
		Kind:      TokenKindUser,
		Name:      "login-1",
		ExpiresAt: now.Add(2 * time.Hour),
		IssuedVia: tokenIssuedViaPasswordLogin,
	})
	if err != nil {
		t.Fatalf("CreateToken t1: %v", err)
	}
	t2, err := store.CreateToken(CreateTokenRequest{
		UserID:    user.ID,
		Kind:      TokenKindUser,
		Name:      "login-2",
		ExpiresAt: now.Add(2 * time.Hour),
		IssuedVia: tokenIssuedViaPasswordLogin,
	})
	if err != nil {
		t.Fatalf("CreateToken t2: %v", err)
	}

	auth, err := store.VerifyUserToken(t2.Plaintext)
	if err != nil || auth.UserID != user.ID || auth.TokenID != t2.ID {
		t.Fatalf("VerifyUserToken = (%+v, %v)", auth, err)
	}
	info, isAdmin, err := store.CurrentUserTokenInfo(auth)
	if err != nil || !isAdmin || info.ID != t2.ID {
		t.Fatalf("CurrentUserTokenInfo = (%+v, %v, %v)", info, isAdmin, err)
	}
	store.TouchTokenUsage(t2.ID, "127.0.0.1", now)

	// Renew near expiry and trim excess tokens down to 1 keeping t2.
	if err := store.MaybeRenewPasswordLoginToken(auth, 2*time.Hour, 24*time.Hour, now.Add(110*time.Minute)); err != nil {
		t.Fatalf("MaybeRenewPasswordLoginToken: %v", err)
	}
	revokedCount, err := store.RevokeExcessPasswordLoginTokens(user.ID, t2.ID, 1, now)
	if err != nil || revokedCount != 1 {
		t.Fatalf("RevokeExcessPasswordLoginTokens = (%d, %v), want (1, nil)", revokedCount, err)
	}
	if _, err := store.VerifyUserToken(t1.Plaintext); err == nil {
		t.Fatal("evicted t1 must fail VerifyUserToken")
	}
	if err := store.RevokeToken(t2.ID); err != nil {
		t.Fatalf("RevokeToken t2: %v", err)
	}
	if _, err := store.VerifyUserToken(t2.Plaintext); err == nil {
		t.Fatal("revoked t2 must fail VerifyUserToken")
	}
}
