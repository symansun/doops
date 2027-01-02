package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPasswordLoginTokenRenewsOnAuthenticatedUse(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Ab123456"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.GrantUser(user.ID, ScopeGrant{Cluster: "*", Instance: "*"}); err != nil {
		t.Fatal(err)
	}
	ttl := 4 * time.Second
	hub := NewGatewayHub(store, GatewayHubOptions{LoginTokenTTL: ttl, LoginTokenMaxLifetime: 30 * time.Second})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/v1/auth/login", "application/json", strings.NewReader(`{"username":"alice","password":"Ab123456","name":"doops login"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d body=%s", resp.StatusCode, body)
	}
	var parsed gatewayLoginResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.ExpiresAt == nil {
		t.Fatal("password login must set expires_at")
	}
	originalExpiry := parsed.ExpiresAt.UTC()
	issuedVia, err := store.tokenIssuedVia(parsed.TokenID)
	if err != nil || issuedVia != tokenIssuedViaPasswordLogin {
		t.Fatalf("issued_via=%q err=%v", issuedVia, err)
	}

	// Call /me after the renewal lead but before the original expiry, based on
	// the token's own issued/expiry timestamps so slow bcrypt under -race cannot
	// eat the whole TTL before the sleep starts.
	renewAfter := time.Now().UTC()
	if parsed.IssuedAt != nil {
		renewAfter = parsed.IssuedAt.UTC().Add(loginTokenRenewLead(ttl) + 50*time.Millisecond)
	} else {
		renewAfter = originalExpiry.Add(-loginTokenRenewLead(ttl) + 50*time.Millisecond)
	}
	if wait := time.Until(renewAfter); wait > 0 {
		time.Sleep(wait)
	}
	if !time.Now().Before(originalExpiry) {
		t.Fatal("token already expired before the renewal request; increase LoginTokenTTL")
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+parsed.Token)
	me, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer me.Body.Close()
	if me.StatusCode != http.StatusOK {
		t.Fatalf("me status=%d", me.StatusCode)
	}
	var info gatewayCurrentTokenResponse
	if err := json.NewDecoder(me.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.ExpiresAt == nil || !info.ExpiresAt.After(originalExpiry) {
		t.Fatalf("active use must extend expires_at: original=%s renewed=%v", originalExpiry, info.ExpiresAt)
	}

	wait := time.Until(originalExpiry) + 150*time.Millisecond
	if wait > 0 {
		time.Sleep(wait)
	}
	if _, err := store.VerifyUserToken(parsed.Token); err != nil {
		t.Fatalf("token should still be valid after original expiry when renewed: %v", err)
	}
}

func TestPasswordLoginTokenExpiresWhenIdlePastTTL(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	if _, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Ab123456"}); err != nil {
		t.Fatal(err)
	}
	hub := NewGatewayHub(store, GatewayHubOptions{LoginTokenTTL: 200 * time.Millisecond, LoginTokenMaxLifetime: time.Second})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/v1/auth/login", "application/json", strings.NewReader(`{"username":"alice","password":"Ab123456"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var parsed gatewayLoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := store.VerifyUserToken(parsed.Token); err == nil {
		t.Fatal("idle token must expire after TTL")
	} else if code := authFailureCode(err); code != "gateway_auth_expired" {
		t.Fatalf("idle expiry code=%s err=%v", code, err)
	}
}

func TestPasswordLoginRenewalNeverExceedsMaxLifetime(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Ab123456"})
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC().Add(-89 * 24 * time.Hour)
	token, err := store.CreateToken(CreateTokenRequest{
		Kind: TokenKindUser, UserID: user.ID, Name: "doops login",
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		IssuedVia: tokenIssuedViaPasswordLogin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Collection("users").UpdateOne(
		context.Background(),
		bson.D{{Key: "kind", Value: "token"}, {Key: "token.id", Value: token.ID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "token.created_at", Value: formatTime(createdAt)}}}},
	); err != nil {
		t.Fatal(err)
	}
	auth, err := store.VerifyUserToken(token.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.MaybeRenewPasswordLoginToken(auth, DefaultLoginTokenTTL, DefaultLoginTokenMaxLifetime, now); err != nil {
		t.Fatal(err)
	}
	info, _, err := store.CurrentUserTokenInfo(auth)
	if err != nil {
		t.Fatal(err)
	}
	if info.ExpiresAt == nil {
		t.Fatal("renewed token must keep an expiry")
	}
	deadline := createdAt.Add(DefaultLoginTokenMaxLifetime)
	if info.ExpiresAt.After(deadline.Add(time.Second)) {
		t.Fatalf("expires_at %s exceeds created_at+90d %s", info.ExpiresAt, deadline)
	}
}

func TestAdminTokensAreNotRenewed(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Ab123456"})
	if err != nil {
		t.Fatal(err)
	}
	permanent, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: user.ID, Name: "automation"})
	if err != nil {
		t.Fatal(err)
	}
	expiring, err := store.CreateToken(CreateTokenRequest{
		Kind: TokenKindUser, UserID: user.ID, Name: "ci", ExpiresAt: time.Now().UTC().Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []CreatedToken{permanent, expiring} {
		auth, err := store.VerifyUserToken(tok.Plaintext)
		if err != nil {
			t.Fatal(err)
		}
		later := time.Now().UTC().Add(90 * time.Minute)
		if err := store.MaybeRenewPasswordLoginToken(auth, 4*time.Hour, 24*time.Hour, later); err != nil {
			t.Fatal(err)
		}
		info, _, err := store.CurrentUserTokenInfo(auth)
		if err != nil {
			t.Fatal(err)
		}
		if tok.ID == permanent.ID && info.ExpiresAt != nil {
			t.Fatalf("permanent admin token gained expiry: %v", info.ExpiresAt)
		}
		if tok.ID == expiring.ID {
			if info.ExpiresAt == nil || info.ExpiresAt.UTC().Sub(tok.ExpiresAt.UTC()) > time.Second || tok.ExpiresAt.UTC().Sub(info.ExpiresAt.UTC()) > time.Second {
				t.Fatalf("expiring admin token was renewed: before=%s after=%v", tok.ExpiresAt, info.ExpiresAt)
			}
		}
		via, err := store.tokenIssuedVia(tok.ID)
		if err != nil || via != "" {
			t.Fatalf("admin token issued_via=%q err=%v", via, err)
		}
	}
}

func TestPasswordLoginTokenCapRevokesOldest(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "alice", Password: "Ab123456"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < passwordLoginTokenCap; i++ {
		tok, err := store.CreateToken(CreateTokenRequest{
			Kind: TokenKindUser, UserID: user.ID, Name: "doops login",
			ExpiresAt: time.Now().UTC().Add(time.Hour),
			IssuedVia: tokenIssuedViaPasswordLogin,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tok.ID)
		time.Sleep(2 * time.Millisecond)
	}
	newest, err := store.CreateToken(CreateTokenRequest{
		Kind: TokenKindUser, UserID: user.ID, Name: "doops login",
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		IssuedVia: tokenIssuedViaPasswordLogin,
	})
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := store.RevokeExcessPasswordLoginTokens(user.ID, newest.ID, passwordLoginTokenCap, time.Now().UTC())
	if err != nil || revoked != 1 {
		t.Fatalf("revoked=%d err=%v", revoked, err)
	}
	if _, _, err := store.CurrentUserTokenInfo(TokenAuth{TokenID: ids[0], UserID: user.ID, Kind: TokenKindUser}); err == nil {
		t.Fatal("oldest password-login token should be revoked")
	}
	if _, _, err := store.CurrentUserTokenInfo(TokenAuth{TokenID: newest.ID, UserID: user.ID, Kind: TokenKindUser}); err != nil {
		t.Fatalf("newest token should remain: %v", err)
	}
}

func TestDefaultLoginTokenLifetimes(t *testing.T) {
	ttl, max := normalizeLoginTokenLifetimes(0, 0)
	if ttl != DefaultLoginTokenTTL || max != DefaultLoginTokenMaxLifetime {
		t.Fatalf("ttl=%s max=%s", ttl, max)
	}
	ttl, max = normalizeLoginTokenLifetimes(48*time.Hour, time.Hour)
	if ttl != 48*time.Hour || max != 48*time.Hour {
		t.Fatalf("max shorter than ttl should bump: ttl=%s max=%s", ttl, max)
	}
}

func TestAuthLogoutRevokesOnlyPasswordLoginToken(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "logout-user", Password: "Ab123456"})
	if err != nil {
		t.Fatal(err)
	}
	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	// 1. Login via password -> token MUST be revoked by POST /v1/auth/logout.
	loginReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"username":"logout-user","password":"Ab123456","name":"doops-console"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp gatewayLoginResponse
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", logoutRec.Code, logoutRec.Body.String())
	}
	var logoutResp gatewayLogoutResponse
	if err := json.Unmarshal(logoutRec.Body.Bytes(), &logoutResp); err != nil {
		t.Fatal(err)
	}
	if !logoutResp.OK || !logoutResp.Revoked || logoutResp.TokenID != loginResp.TokenID {
		t.Fatalf("unexpected password logout resp: %+v", logoutResp)
	}

	// Subsequent /v1/auth/me with the revoked password token MUST return 401.
	meAfterReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	meAfterReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	meAfterRec := httptest.NewRecorder()
	mux.ServeHTTP(meAfterRec, meAfterReq)
	if meAfterRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout revocation, got %d body=%s", meAfterRec.Code, meAfterRec.Body.String())
	}

	// 2. Imported / admin-minted PAT token (IssuedVia == "") MUST NOT be revoked on logout.
	pat, err := store.CreateToken(CreateTokenRequest{
		Kind:   TokenKindUser,
		UserID: user.ID,
		Name:   "ci-pat",
	})
	if err != nil {
		t.Fatal(err)
	}
	patLogoutReq := httptest.NewRequest(http.MethodPost, "/v1/auth/logout", nil)
	patLogoutReq.Header.Set("Authorization", "Bearer "+pat.Plaintext)
	patLogoutRec := httptest.NewRecorder()
	mux.ServeHTTP(patLogoutRec, patLogoutReq)
	if patLogoutRec.Code != http.StatusOK {
		t.Fatalf("pat logout status=%d body=%s", patLogoutRec.Code, patLogoutRec.Body.String())
	}
	var patLogoutResp gatewayLogoutResponse
	if err := json.Unmarshal(patLogoutRec.Body.Bytes(), &patLogoutResp); err != nil {
		t.Fatal(err)
	}
	if !patLogoutResp.OK || patLogoutResp.Revoked {
		t.Fatalf("PAT token must not be revoked on browser logout: %+v", patLogoutResp)
	}
	patMeReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	patMeReq.Header.Set("Authorization", "Bearer "+pat.Plaintext)
	patMeRec := httptest.NewRecorder()
	mux.ServeHTTP(patMeRec, patMeReq)
	if patMeRec.Code != http.StatusOK {
		t.Fatalf("PAT token must remain valid after logout, got %d body=%s", patMeRec.Code, patMeRec.Body.String())
	}
}

// tokenIssuedVia reads the provenance field the login flow writes. It is the
// assertion helper for the tests above; production never needs to read it back.
func (s *testMongoStore) tokenIssuedVia(id string) (string, error) {
	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: id},
	}).Decode(&doc)
	if err != nil {
		return "", err
	}
	return doc.Token.IssuedVia, nil
}
