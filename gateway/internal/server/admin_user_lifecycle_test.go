package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAdminUserDisableLifecycleAndSafetyGuards(t *testing.T) {
	f := newAdminAuditFixture(t)
	if err := f.store.SetUserPassword(f.user.ID, "synthetic-user-pass-1"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	secondAdmin, err := f.store.CreateUserWithPassword(CreateUserRequest{
		Name:     "second-admin",
		Password: "synthetic-admin-pass-2",
	})
	if err != nil {
		t.Fatalf("create second admin: %v", err)
	}
	if err := f.store.SetUserAdmin(secondAdmin.ID, true); err != nil {
		t.Fatalf("promote second admin: %v", err)
	}

	// Issue a password-login token and an API key for the ordinary user.
	loginResp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/auth/login", map[string]any{
		"username": f.user.Name,
		"password": "synthetic-user-pass-1",
		"name":     "web-session",
	})
	if loginResp.Code != http.StatusOK {
		t.Fatalf("initial password login = HTTP %d: %s", loginResp.Code, loginResp.Body.String())
	}
	var loginBody struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(loginResp.Body.Bytes(), &loginBody); err != nil || loginBody.Token == "" {
		t.Fatalf("decode login token: %v %s", err, loginResp.Body.String())
	}
	apiKey, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: f.user.ID, Name: "api-key"})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}

	// Unauthenticated -> 401; non-admin -> 403; missing user -> 400; nonexistent -> 404.
	if resp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/admin/users/disable", map[string]any{"user_id": f.user.ID, "disabled": true}); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated disable = HTTP %d, want 401", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.userToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{"user_id": f.user.ID, "disabled": true}); resp.Code != http.StatusForbidden {
		t.Fatalf("non-admin disable = HTTP %d, want 403", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{"disabled": true}); resp.Code != http.StatusBadRequest {
		t.Fatalf("missing user_id disable = HTTP %d, want 400", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{"user_id": "usr_nonexistent000000000000", "disabled": true}); resp.Code != http.StatusNotFound {
		t.Fatalf("missing user disable = HTTP %d, want 404", resp.Code)
	}

	// Admin cannot disable self -> 409 Conflict.
	selfResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{
		"user_id":  f.adminAuth.UserID,
		"disabled": true,
	})
	if selfResp.Code != http.StatusConflict || !strings.Contains(selfResp.Body.String(), ErrCannotDisableSelf.Error()) {
		t.Fatalf("self disable = HTTP %d %q, want 409 %q", selfResp.Code, selfResp.Body.String(), ErrCannotDisableSelf.Error())
	}
	assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users/disable", http.MethodPost, "error", http.StatusConflict)

	// Admin CAN disable another admin when >= 2 active admins exist -> 200 OK.
	otherAdminResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{
		"user_id":  secondAdmin.ID,
		"disabled": true,
	})
	if otherAdminResp.Code != http.StatusOK {
		t.Fatalf("disable second admin = HTTP %d: %s", otherAdminResp.Code, otherAdminResp.Body.String())
	}

	// Now only f.adminAuth is an active admin: disabling the last active admin via store must fail closed.
	if err := f.store.SetUserDisabledByAdmin("usr_other_actor", f.adminAuth.UserID, true); !errors.Is(err, ErrCannotDisableLastAdmin) {
		t.Fatalf("disable last active admin = %v, want ErrCannotDisableLastAdmin", err)
	}

	// Admin CAN disable any ordinary user -> 200 OK (and idempotent repeat -> 200 OK).
	for i := 0; i < 2; i++ {
		resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{
			"user_id":  f.user.ID,
			"disabled": true,
		})
		if resp.Code != http.StatusOK {
			t.Fatalf("disable ordinary user attempt %d = HTTP %d: %s", i+1, resp.Code, resp.Body.String())
		}
	}
	assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users/disable", http.MethodPost, "success", http.StatusOK)

	// Immediately after disable: login token, API key, and /v1/auth/me must all be rejected with 401 gateway_auth_user_disabled.
	for name, tok := range map[string]string{
		"password_login_token": loginBody.Token,
		"api_key":              apiKey.Plaintext,
		"fixture_user_token":   f.userToken,
	} {
		meResp := credentialHTTPRequest(t, f.mux, tok, http.MethodGet, "/v1/auth/me", nil)
		if meResp.Code != http.StatusUnauthorized || !strings.Contains(meResp.Body.String(), "gateway_auth_user_disabled") {
			t.Fatalf("%s /v1/auth/me after disable = HTTP %d: %s", name, meResp.Code, meResp.Body.String())
		}
	}
	// New password login must be rejected with 401.
	reloginResp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/auth/login", map[string]any{
		"username": f.user.Name,
		"password": "synthetic-user-pass-1",
	})
	if reloginResp.Code != http.StatusUnauthorized || !strings.Contains(reloginResp.Body.String(), "gateway_login_invalid_credentials") {
		t.Fatalf("disabled user password login = HTTP %d: %s", reloginResp.Code, reloginResp.Body.String())
	}

	// Re-enabling by username (FindUserByNameAny) succeeds and restores login + token access.
	enableResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/disable", map[string]any{
		"user":     f.user.Name,
		"disabled": false,
	})
	if enableResp.Code != http.StatusOK {
		t.Fatalf("re-enable user by name = HTTP %d: %s", enableResp.Code, enableResp.Body.String())
	}
	if meResp := credentialHTTPRequest(t, f.mux, apiKey.Plaintext, http.MethodGet, "/v1/auth/me", nil); meResp.Code != http.StatusOK {
		t.Fatalf("api key /v1/auth/me after re-enable = HTTP %d: %s", meResp.Code, meResp.Body.String())
	}
	if reloginResp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/auth/login", map[string]any{
		"username": f.user.Name,
		"password": "synthetic-user-pass-1",
	}); reloginResp.Code != http.StatusOK {
		t.Fatalf("re-enabled user login = HTTP %d: %s", reloginResp.Code, reloginResp.Body.String())
	}
}

func TestAdminUserDeleteLifecycleAndInvariants(t *testing.T) {
	f := newAdminAuditFixture(t)
	if err := f.store.SetUserPassword(f.user.ID, "synthetic-delete-pass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	// Create a historical audit event for f.user to prove audit_events are preserved after deletion.
	auditID, err := f.store.StartAudit(AuditEvent{
		UserID:         f.user.ID,
		TokenID:        f.tokenID,
		Cluster:        "dev",
		Instance:       "node",
		Action:         "exec",
		Session:        "delete-preserve-check",
		CommandSummary: "echo historical-audit-retained",
	})
	if err != nil {
		t.Fatalf("start audit: %v", err)
	}
	if err := f.store.FinishAudit(auditID, AuditFinish{Status: "success", EndedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("finish audit: %v", err)
	}

	// 1. Auth & method & validation contract on both POST /v1/admin/users/delete and DELETE /v1/admin/users?id=...
	if resp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/admin/users/delete", map[string]any{"user_id": f.user.ID}); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST delete = HTTP %d, want 401", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, "", http.MethodDelete, "/v1/admin/users?id="+f.user.ID, nil); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated DELETE = HTTP %d, want 401", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.userToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{"user_id": f.user.ID}); resp.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST delete = HTTP %d, want 403", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.userToken, http.MethodDelete, "/v1/admin/users?id="+f.user.ID, nil); resp.Code != http.StatusForbidden {
		t.Fatalf("non-admin DELETE = HTTP %d, want 403", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodGet, "/v1/admin/users/delete", nil); resp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v1/admin/users/delete = HTTP %d, want 405", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{}); resp.Code != http.StatusBadRequest {
		t.Fatalf("empty POST delete = HTTP %d, want 400", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodDelete, "/v1/admin/users", nil); resp.Code != http.StatusBadRequest {
		t.Fatalf("missing id DELETE = HTTP %d, want 400", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{"user_id": "usr_missing000000000000000"}); resp.Code != http.StatusNotFound {
		t.Fatalf("missing user POST delete = HTTP %d, want 404", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodDelete, "/v1/admin/users?id=usr_missing000000000000000", nil); resp.Code != http.StatusNotFound {
		t.Fatalf("missing user DELETE = HTTP %d, want 404", resp.Code)
	}

	// 2. Self-delete -> 409 Conflict on both endpoints; user and tokens stay intact.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/v1/admin/users/delete", map[string]any{"user_id": f.adminAuth.UserID}},
		{http.MethodDelete, "/v1/admin/users?id=" + f.adminAuth.UserID, nil},
	} {
		resp := credentialHTTPRequest(t, f.mux, f.adminToken, tc.method, tc.path, tc.body)
		if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), ErrCannotDeleteSelf.Error()) {
			t.Fatalf("self delete %s %s = HTTP %d %q, want 409 %q", tc.method, tc.path, resp.Code, resp.Body.String(), ErrCannotDeleteSelf.Error())
		}
		assertAdminAudit(t, f.store, f.adminAuth, tc.path, tc.method, "error", http.StatusConflict)
	}

	// 3. Last active admin cannot be deleted (store-level invariant when actor != target).
	if err := f.store.DeleteUserByAdmin("usr_other_actor", f.adminAuth.UserID); !errors.Is(err, ErrCannotDeleteLastAdmin) {
		t.Fatalf("delete last active admin = %v, want ErrCannotDeleteLastAdmin", err)
	}

	// 4. Delete ordinary user via POST /v1/admin/users/delete -> 200 OK; tokens & grants removed; audit_events preserved.
	delResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{
		"user_id": f.user.ID,
	})
	if delResp.Code != http.StatusOK {
		t.Fatalf("POST delete user = HTTP %d: %s", delResp.Code, delResp.Body.String())
	}
	var delBody struct {
		UserID  string `json:"user_id"`
		Deleted bool   `json:"deleted"`
	}
	if err := json.Unmarshal(delResp.Body.Bytes(), &delBody); err != nil || delBody.UserID != f.user.ID || !delBody.Deleted {
		t.Fatalf("unexpected delete response: %s (%v)", delResp.Body.String(), err)
	}
	ev := assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users/delete", http.MethodPost, "success", http.StatusOK)
	if ev.Session != "admin-users-delete" || !strings.Contains(ev.CommandSummary, f.user.ID) {
		t.Fatalf("unexpected delete audit: session=%q summary=%s", ev.Session, ev.CommandSummary)
	}

	// Verify user row, tokens, and grants are gone; historical audit_events remain intact.
	if _, err := f.store.FindUserByID(f.user.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted user still exists: %v", err)
	}
	if grants, err := f.store.ListGrants(f.user.ID); err != nil || len(grants) != 0 {
		t.Fatalf("deleted user grants remain: %#v, %v", grants, err)
	}
	tokenCount, err := f.store.Collection("users").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.user_id", Value: f.user.ID},
	})
	if err != nil || tokenCount != 0 {
		t.Fatalf("deleted user tokens remain: count=%d err=%v", tokenCount, err)
	}
	auditCount, err := f.store.Collection("audit_events").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.id", Value: auditID},
		{Key: "audit.user_id", Value: f.user.ID},
	})
	if err != nil || auditCount != 1 {
		t.Fatalf("historical audit event was not preserved: count=%d err=%v", auditCount, err)
	}
	// Previously issued token & password login immediately fail.
	if meResp := credentialHTTPRequest(t, f.mux, f.userToken, http.MethodGet, "/v1/auth/me", nil); meResp.Code != http.StatusUnauthorized {
		t.Fatalf("deleted user token /v1/auth/me = HTTP %d, want 401", meResp.Code)
	}
	if loginResp := credentialHTTPRequest(t, f.mux, "", http.MethodPost, "/v1/auth/login", map[string]any{
		"username": f.user.Name,
		"password": "synthetic-delete-pass",
	}); loginResp.Code != http.StatusUnauthorized {
		t.Fatalf("deleted user login = HTTP %d, want 401", loginResp.Code)
	}

	// 5. Delete a second admin via DELETE /v1/admin/users?id=<user_id> when >= 2 active admins exist -> 200 OK.
	secondAdmin, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "removable-admin", Password: "synthetic-pass-3"})
	if err != nil {
		t.Fatalf("create second admin: %v", err)
	}
	if err := f.store.SetUserAdmin(secondAdmin.ID, true); err != nil {
		t.Fatalf("promote second admin: %v", err)
	}
	if _, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: secondAdmin.ID, Name: "second-admin-tok"}); err != nil {
		t.Fatalf("create second admin token: %v", err)
	}
	deleteQueryResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodDelete, "/v1/admin/users?id="+secondAdmin.ID, nil)
	if deleteQueryResp.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/admin/users?id= = HTTP %d: %s", deleteQueryResp.Code, deleteQueryResp.Body.String())
	}
	evQuery := assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users?id="+secondAdmin.ID, http.MethodDelete, "success", http.StatusOK)
	if evQuery.Session != "admin-users" || !strings.Contains(evQuery.CommandSummary, `"subject_user_id":"`+secondAdmin.ID+`"`) {
		t.Fatalf("unexpected DELETE /v1/admin/users audit: session=%q summary=%s", evQuery.Session, evQuery.CommandSummary)
	}

	// 6. Delete disabled user by username via POST /v1/admin/users/delete -> 200 OK.
	disabledUser, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "disabled-target", Password: "synthetic-pass-4"})
	if err != nil {
		t.Fatalf("create disabled user: %v", err)
	}
	if err := f.store.SetUserDisabled(disabledUser.ID, true); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	byNameResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{
		"user": disabledUser.Name,
	})
	if byNameResp.Code != http.StatusOK {
		t.Fatalf("delete disabled user by name = HTTP %d: %s", byNameResp.Code, byNameResp.Body.String())
	}
}

func TestAdminUserDeleteFailsClosedOnCredentialsAndReferencedResources(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("k", 32))
	f := newAdminAuditFixture(t)

	// Case A: user owns an active managed credential -> 409 user owns active credentials.
	credUser, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "cred-owner", Password: "synthetic-pass-a"})
	if err != nil {
		t.Fatalf("create cred owner: %v", err)
	}
	credTok, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: credUser.ID, Name: "cred-tok"})
	if err != nil {
		t.Fatalf("create cred token: %v", err)
	}
	createCredResp := credentialHTTPRequest(t, f.mux, credTok.Plaintext, http.MethodPost, "/v1/credentials", map[string]any{
		"name":  "owner-secret",
		"scope": "personal",
		"type":  "opaque",
	})
	if createCredResp.Code != http.StatusOK {
		t.Fatalf("create personal credential = HTTP %d: %s", createCredResp.Code, createCredResp.Body.String())
	}
	conflictResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{
		"user_id": credUser.ID,
	})
	if conflictResp.Code != http.StatusConflict || !strings.Contains(conflictResp.Body.String(), ErrUserHasActiveCredentials.Error()) {
		t.Fatalf("delete user with active credential = HTTP %d %q, want 409 %q", conflictResp.Code, conflictResp.Body.String(), ErrUserHasActiveCredentials.Error())
	}
	if _, err := f.store.FindUserByID(credUser.ID); err != nil {
		t.Fatalf("blocked delete should preserve user: %v", err)
	}

	// Case B: user only has a revoked credential (still referenced by credentials.created_by) -> 409 ErrUserHasReferencedResources.
	nowText := formatTime(time.Now().UTC())
	if _, err := f.store.Collection("credentials").UpdateMany(
		context.Background(),
		bson.D{{Key: "kind", Value: "credential"}, {Key: "credential.owner_id", Value: credUser.ID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: string(CredentialStateRevoked)},
			{Key: "updated_at", Value: nowText},
			{Key: "credential.state", Value: string(CredentialStateRevoked)},
			{Key: "credential.revoked_at", Value: nowText},
			{Key: "credential.updated_at", Value: nowText},
		}}},
	); err != nil {
		t.Fatalf("mark credential revoked: %v", err)
	}
	revokedRefResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users/delete", map[string]any{
		"user_id": credUser.ID,
	})
	if revokedRefResp.Code != http.StatusConflict || !strings.Contains(revokedRefResp.Body.String(), ErrUserHasReferencedResources.Error()) {
		t.Fatalf("delete user with historical credential FK = HTTP %d %q, want 409 %q", revokedRefResp.Code, revokedRefResp.Body.String(), ErrUserHasReferencedResources.Error())
	}

	// Verify audit unavailable fails closed without deleting an eligible user.
	cleanUser, err := f.store.CreateUserWithPassword(CreateUserRequest{Name: "clean-audit-check", Password: "synthetic-pass-d"})
	if err != nil {
		t.Fatalf("create clean user: %v", err)
	}
	setAuditEventsValidator(t, f.store, denyAuditPhaseValidator("INSERT", "audit_blocked"))
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/users/delete", bytes.NewReader([]byte(`{"user_id":"`+cleanUser.ID+`"}`)))
	req.Header.Set("Authorization", "Bearer "+f.adminToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("audit unavailable delete = HTTP %d, want 503", rec.Code)
	}
	if _, err := f.store.FindUserByID(cleanUser.ID); err != nil {
		t.Fatalf("audit unavailable must not delete user: %v", err)
	}
}

func TestAdminUserRoleMutationAndSafetyGuards(t *testing.T) {
	f := newAdminAuditFixture(t)

	// Unauthenticated -> 401; non-admin -> 403; missing user -> 400; nonexistent -> 404.
	if resp := credentialHTTPRequest(t, f.mux, "", http.MethodPatch, "/v1/admin/users", map[string]any{"user_id": f.user.ID, "is_admin": true}); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated role change = HTTP %d, want 401", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.userToken, http.MethodPatch, "/v1/admin/users", map[string]any{"user_id": f.user.ID, "is_admin": true}); resp.Code != http.StatusForbidden {
		t.Fatalf("non-admin role change = HTTP %d, want 403", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPatch, "/v1/admin/users", map[string]any{"is_admin": true}); resp.Code != http.StatusBadRequest {
		t.Fatalf("missing user_id role change = HTTP %d, want 400", resp.Code)
	}
	if resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPatch, "/v1/admin/users", map[string]any{"user_id": "usr_nonexistent000000000000", "is_admin": true}); resp.Code != http.StatusNotFound {
		t.Fatalf("missing user role change = HTTP %d, want 404", resp.Code)
	}

	// Admin cannot demote self -> 409 Conflict.
	selfResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPatch, "/v1/admin/users", map[string]any{
		"user_id":  f.adminAuth.UserID,
		"is_admin": false,
	})
	if selfResp.Code != http.StatusConflict || !strings.Contains(selfResp.Body.String(), "cannot demote current user") {
		t.Fatalf("self demote = HTTP %d %q, want 409 cannot demote current user", selfResp.Code, selfResp.Body.String())
	}
	assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users", http.MethodPatch, "error", http.StatusConflict)

	// Promote ordinary user -> 200 OK; user gains admin capability.
	promoteResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPatch, "/v1/admin/users", map[string]any{
		"user_id":  f.user.ID,
		"is_admin": true,
	})
	if promoteResp.Code != http.StatusOK {
		t.Fatalf("promote user = HTTP %d: %s", promoteResp.Code, promoteResp.Body.String())
	}
	if !f.store.UserIsPlatformAdmin(f.user.ID) {
		t.Fatalf("promoted user should be platform admin")
	}
	assertAdminAudit(t, f.store, f.adminAuth, "/v1/admin/users", http.MethodPatch, "success", http.StatusOK)

	// Demote promoted user while another active admin exists -> 200 OK.
	demoteResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPatch, "/v1/admin/users", map[string]any{
		"user_id":  f.user.ID,
		"is_admin": false,
	})
	if demoteResp.Code != http.StatusOK {
		t.Fatalf("demote user = HTTP %d: %s", demoteResp.Code, demoteResp.Body.String())
	}
	if f.store.UserIsPlatformAdmin(f.user.ID) {
		t.Fatalf("demoted user should no longer be platform admin")
	}
}

func TestAdminCreateUserGrantsNoTargetAccess(t *testing.T) {
	f := newAdminAuditFixture(t)

	// Ordinary user created via HTTP starts with zero grants and is not platform admin.
	resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users", map[string]any{
		"name":     "brand-new-operator",
		"password": "synthetic-new-user-pass",
	})
	if resp.Code != http.StatusOK && resp.Code != http.StatusCreated {
		t.Fatalf("create user = HTTP %d: %s", resp.Code, resp.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created user: %v %s", err, resp.Body.String())
	}
	if f.store.UserIsPlatformAdmin(created.ID) {
		t.Fatalf("new ordinary user %q must not be platform admin", created.ID)
	}
	if grants, err := f.store.ListGrants(created.ID); err != nil || len(grants) != 0 {
		t.Fatalf("new ordinary user must start with zero target grants, got (%+v, %v)", grants, err)
	}

	// Explicit admin=true creates a platform admin while still adding no implicit per-target grant rows.
	adminResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/users", map[string]any{
		"name":     "brand-new-admin",
		"password": "synthetic-new-admin-pass",
		"admin":    true,
	})
	if adminResp.Code != http.StatusOK && adminResp.Code != http.StatusCreated {
		t.Fatalf("create admin user = HTTP %d: %s", adminResp.Code, adminResp.Body.String())
	}
	var createdAdmin struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminResp.Body.Bytes(), &createdAdmin); err != nil || createdAdmin.ID == "" {
		t.Fatalf("decode created admin user: %v %s", err, adminResp.Body.String())
	}
	if !f.store.UserIsPlatformAdmin(createdAdmin.ID) {
		t.Fatalf("user created with admin=true must be platform admin")
	}
	if grants, err := f.store.ListGrants(createdAdmin.ID); err != nil || len(grants) != 0 {
		t.Fatalf("new admin user must not receive implicit target grants, got (%+v, %v)", grants, err)
	}
}
