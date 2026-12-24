package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestOpenGatewayRuntimeStoreMongoFailClosed(t *testing.T) {
	ctx := context.Background()

	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", "relative/path")
	if _, err := OpenGatewayRuntimeStore(ctx, ""); err == nil || !strings.Contains(err.Error(), "gateway_data_dir_invalid") {
		t.Fatalf("expected gateway_data_dir_invalid, got %v", err)
	}

	t.Setenv("DOOPS_GATEWAY_STORE", "sqlite")
	if _, err := OpenGatewayRuntimeStore(ctx, ""); err == nil || !strings.Contains(err.Error(), "gateway_store_invalid") {
		t.Fatalf("expected gateway_store_invalid for sqlite, got %v", err)
	}
	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")

	dataDir := t.TempDir()
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", dataDir)
	t.Setenv(GatewayMongoURIEnv, "")
	t.Setenv(GatewayMongoDatabaseEnv, "doops_test")
	if _, err := OpenGatewayRuntimeStore(ctx, ""); err == nil || !strings.Contains(err.Error(), "gateway_mongodb_uri_missing") {
		t.Fatalf("expected gateway_mongodb_uri_missing, got %v", err)
	}

	t.Setenv(GatewayMongoURIEnv, "mongodb://127.0.0.1:27017/?replicaSet=rs0")
	if _, err := OpenGatewayRuntimeStore(ctx, ""); err == nil || !strings.Contains(err.Error(), "gateway_mongodb_tls_required") {
		t.Fatalf("expected gateway_mongodb_tls_required, got %v", err)
	}
}

func TestGatewayMongoRuntimeHTTPE2E(t *testing.T) {
	uri := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	if uri == "" {
		t.Skip("DOOPS_GATEWAY_MONGODB_TEST_URI is not set")
	}

	const dbName = "doops_gateway_runtime_e2e"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rawClient, err := mongo.Connect(options.Client().ApplyURI(uri).SetRetryWrites(true))
	if err != nil {
		t.Fatalf("connect raw Mongo client: %v", err)
	}
	_ = rawClient.Database(dbName).Drop(ctx)
	t.Cleanup(func() {
		_ = rawClient.Database(dbName).Drop(context.Background())
		_ = rawClient.Disconnect(context.Background())
	})

	dataDir := t.TempDir()
	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", dataDir)
	t.Setenv(GatewayMongoURIEnv, uri)
	t.Setenv(GatewayMongoDatabaseEnv, dbName)
	t.Setenv(secretKeyEnv, strings.Repeat("m", 32))

	store, err := OpenGatewayRuntimeStore(ctx, "")
	if err != nil {
		t.Fatalf("OpenGatewayRuntimeStore: %v", err)
	}
	defer func() {
		if closeErr := store.CloseStore(); closeErr != nil {
			t.Errorf("CloseStore: %v", closeErr)
		}
	}()
	if store.StoreBackend() != "mongodb" {
		t.Fatalf("StoreBackend = %q, want mongodb", store.StoreBackend())
	}
	if store.StoreDataDir() != dataDir {
		t.Fatalf("StoreDataDir = %q, want %q", store.StoreDataDir(), dataDir)
	}
	keyState, err := store.VerifySecretKey()
	if err != nil || keyState != GatewaySecretKeyReady {
		t.Fatalf("VerifySecretKey = (%v, %v), want GatewaySecretKeyReady", keyState, err)
	}

	hub := NewGatewayHubRuntime(store, GatewayHubOptions{
		AuditRetention:   24 * time.Hour,
		WebhookRetention: 24 * time.Hour,
	})
	defer hub.CloseTunnels()

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Unauthenticated access must fail closed with 401.
	resp, err := srv.Client().Get(srv.URL + "/v1/targets")
	if err != nil {
		t.Fatalf("GET /v1/targets: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /v1/targets status = %d, want 401", resp.StatusCode)
	}

	// 2. Seed admin and non-admin operator users, then log in over HTTP.
	adminPass := "AdminE2E!Pass99"
	opPass := "OperE2E!Pass99"
	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "admin-e2e", Password: adminPass})
	if err != nil {
		t.Fatalf("create admin user: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if _, err := store.CreateUserWithPassword(CreateUserRequest{Name: "operator-e2e", Password: opPass}); err != nil {
		t.Fatalf("create operator user: %v", err)
	}

	login := func(username, password string) string {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		r, err := srv.Client().Post(srv.URL+"/v1/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("login %s: %v", username, err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("login %s status = %d body=%s", username, r.StatusCode, raw)
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
			t.Fatalf("login %s decode: %v body=%s", username, err, raw)
		}
		return out.Token
	}

	adminToken := login("admin-e2e", adminPass)
	opToken := login("operator-e2e", opPass)

	doReq := func(method, path, token string, payload any) (int, []byte) {
		var bodyReader io.Reader
		if payload != nil {
			raw, _ := json.Marshal(payload)
			bodyReader = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, srv.URL+path, bodyReader)
		if err != nil {
			t.Fatalf("NewRequest %s %s: %v", method, path, err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		r, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		return r.StatusCode, raw
	}

	status, meBody := doReq(http.MethodGet, "/v1/auth/me", adminToken, nil)
	if status != http.StatusOK || !strings.Contains(string(meBody), "admin-e2e") {
		t.Fatalf("/v1/auth/me = (%d, %s)", status, meBody)
	}

	// 3. T2 synthetic credential lifecycle over HTTP with list isolation and redaction.
	const canarySecret = "SYNTHETIC_MONGO_E2E_CANARY_999"
	status, credBody := doReq(http.MethodPost, "/v1/credentials", adminToken, map[string]string{
		"name":  "canary-cred",
		"scope": "platform",
		"type":  "opaque",
	})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/credentials = (%d, %s)", status, credBody)
	}
	var createdCred CredentialResource
	if err := json.Unmarshal(credBody, &createdCred); err != nil || createdCred.ID == "" {
		t.Fatalf("decode created credential: %v body=%s", err, credBody)
	}

	status, verBody := doReq(http.MethodPut, "/v1/credentials/"+createdCred.ID+"/payload", adminToken, map[string]any{
		"data": map[string]string{"token": canarySecret},
	})
	if status != http.StatusOK {
		t.Fatalf("PUT payload = (%d, %s)", status, verBody)
	}
	if strings.Contains(string(verBody), canarySecret) {
		t.Fatalf("PUT payload leaked canary secret: %s", verBody)
	}

	// Non-admin operator without grants must not see the target-scoped credential.
	status, opListBody := doReq(http.MethodGet, "/v1/credentials", opToken, nil)
	if status != http.StatusOK || strings.Contains(string(opListBody), createdCred.ID) || strings.Contains(string(opListBody), canarySecret) {
		t.Fatalf("operator /v1/credentials isolation failed = (%d, %s)", status, opListBody)
	}

	// Admin sees credential metadata, never payload.
	status, adminListBody := doReq(http.MethodGet, "/v1/credentials", adminToken, nil)
	if status != http.StatusOK || !strings.Contains(string(adminListBody), createdCred.ID) || strings.Contains(string(adminListBody), canarySecret) {
		t.Fatalf("admin /v1/credentials = (%d, %s)", status, adminListBody)
	}

	// Revoke synthetic credential cleanly.
	status, revBody := doReq(http.MethodPost, "/v1/credentials/"+createdCred.ID+"/revoke", adminToken, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/credentials revoke = (%d, %s)", status, revBody)
	}

	// 4. Verify MongoDB audit records and secret redaction over HTTP.
	status, auditBody := doReq(http.MethodGet, "/v1/audit?limit=20", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/audit = (%d, %s)", status, auditBody)
	}
	if !strings.Contains(string(auditBody), "credential:create") || strings.Contains(string(auditBody), canarySecret) {
		t.Fatalf("GET /v1/audit unexpected body = %s", auditBody)
	}
}
