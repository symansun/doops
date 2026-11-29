package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountPasswordChangeRevokesSessionsAndUpdatesLogin(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "self-service", Password: "{{SECRET_n5m2f9qk}}"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	body, _ := json.Marshal(accountPasswordRequest{CurrentPassword: "{{SECRET_n5m2f9qk}}", NewPassword: "{{SECRET_r8c4v6m2}}", ConfirmPassword: "{{SECRET_r8c4v6m2}}"})
	req := httptest.NewRequest(http.MethodPost, "/v1/account/password", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token.Plaintext)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("change password = HTTP %d %s", resp.Code, resp.Body.String())
	}
	if _, err := store.VerifyUserToken(token.Plaintext); err == nil {
		t.Fatal("password change must revoke the current token")
	}
	loginBody, _ := json.Marshal(gatewayLoginRequest{Username: user.Name, Password: "{{SECRET_r8c4v6m2}}"})
	loginReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login", bytes.NewReader(loginBody))
	loginResp := httptest.NewRecorder()
	mux.ServeHTTP(loginResp, loginReq)
	if loginResp.Code != http.StatusOK {
		t.Fatalf("new password login = HTTP %d %s", loginResp.Code, loginResp.Body.String())
	}
}

func TestAccountPasswordChangeRejectsWeakOrWrongPassword(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "self-service-errors", Password: "{{SECRET_n5m2f9qk}}"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	for _, test := range []struct {
		name string
		body accountPasswordRequest
		code int
	}{
		{"wrong current", accountPasswordRequest{CurrentPassword: "{{SECRET_wrong1}}", NewPassword: "{{SECRET_r8c4v6m2}}"}, http.StatusUnauthorized},
		{"weak new", accountPasswordRequest{CurrentPassword: "{{SECRET_n5m2f9qk}}", NewPassword: "weak"}, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, _ := json.Marshal(test.body)
			req := httptest.NewRequest(http.MethodPost, "/v1/account/password", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token.Plaintext)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)
			if resp.Code != test.code || strings.Contains(resp.Body.String(), test.body.CurrentPassword) {
				t.Fatalf("HTTP %d body %q, want %d without password", resp.Code, resp.Body.String(), test.code)
			}
		})
	}
}

func TestAccountDisableAndDeleteSelf(t *testing.T) {
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "self-close", Password: "{{SECRET_n5m2f9qk}}"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	disableReq := httptest.NewRequest(http.MethodPost, "/v1/account/disable", strings.NewReader(`{"disabled":true}`))
	disableReq.Header.Set("Authorization", "Bearer "+token.Plaintext)
	disableResp := httptest.NewRecorder()
	mux.ServeHTTP(disableResp, disableReq)
	if disableResp.Code != http.StatusOK {
		t.Fatalf("disable = HTTP %d %s", disableResp.Code, disableResp.Body.String())
	}
	if _, err := store.VerifyUserPassword(user.Name, "{{SECRET_n5m2f9qk}}"); err == nil {
		t.Fatal("disabled account must not authenticate")
	}

	deleteUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "self-delete", Password: "{{SECRET_n5m2f9qk}}"})
	if err != nil {
		t.Fatal(err)
	}
	deleteToken, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: deleteUser.ID})
	if err != nil {
		t.Fatal(err)
	}
	deleteReq := httptest.NewRequest(http.MethodDelete, "/v1/account", nil)
	deleteReq.Header.Set("Authorization", "Bearer "+deleteToken.Plaintext)
	deleteResp := httptest.NewRecorder()
	mux.ServeHTTP(deleteResp, deleteReq)
	if deleteResp.Code != http.StatusOK {
		t.Fatalf("delete = HTTP %d %s", deleteResp.Code, deleteResp.Body.String())
	}
	if _, err := store.FindUserByID(deleteUser.ID); err == nil {
		t.Fatal("deleted account remains")
	}
}
