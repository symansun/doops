package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func testMachineLoginMAC(purpose, text string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if raw == "" {
		return "", ErrSecretKeyUnavailable
	}
	sum := sha256.Sum256([]byte(raw))
	derive := hmac.New(sha256.New, sum[:])
	derive.Write([]byte("doops/machine-login/v1/" + purpose))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// seedLegacyMachineLoginForTest inserts a historical Tier C machine_login row
// directly in test fixtures to verify read-only fallback, tenant isolation,
// and master-key rotation after runtime CSV login writes were retired.
func seedLegacyMachineLoginForTest(t *testing.T, s *testMongoStore, assetID, username, password, ownerID string) {
	t.Helper()
	ctx := context.Background()
	mac, err := testMachineLoginMAC("vault-key", "v1")
	if err != nil {
		t.Fatalf("machineLoginMAC: %v", err)
	}
	credsColl := s.Collection("credentials")
	if _, err := credsColl.UpdateOne(
		ctx,
		bson.D{{Key: "kind", Value: "inventory_machine_login_key"}},
		bson.D{{Key: "$setOnInsert", Value: mongoMachineLoginKeyDoc{
			ID:     "inventory_machine_login_key:singleton",
			Kind:   "inventory_machine_login_key",
			KeyMAC: mac,
		}}},
		options.UpdateOne().SetUpsert(true),
	); err != nil {
		t.Fatalf("seed inventory_machine_login_key: %v", err)
	}
	credID, versionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
	payload, err := json.Marshal(map[string]map[string]string{"data": {"username": username, "password": password}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := testMachineLoginMAC("payload/"+credID, string(payload))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := s.encryptSecretWithAAD(string(payload), machineLoginAAD(credID, versionID, digest, assetID, username))
	if err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := credsColl.InsertOne(ctx, mongoCredentialAggregateDoc{
		Kind:      "credential",
		Status:    string(CredentialStateActive),
		UpdatedAt: now,
		Credential: mongoCredentialRecord{
			ID:        credID,
			Name:      credID,
			Scope:     string(machineVaultScope),
			OwnerID:   ownerID,
			Type:      string(CredentialTypeOpaque),
			State:     string(CredentialStateActive),
			RevokedAt: "",
			CreatedBy: ownerID,
			CreatedAt: now,
			UpdatedAt: now,
		},
	}); err != nil {
		t.Fatalf("seed legacy credential: %v", err)
	}
	if _, err := credsColl.InsertOne(ctx, mongoCredentialAggregateDoc{
		Kind:      "credential_version",
		Status:    string(CredentialVersionActive),
		UpdatedAt: now,
		Version: mongoCredentialVersionRecord{
			ID:                versionID,
			CredentialID:      credID,
			PayloadCiphertext: ciphertext,
			PayloadDigest:     digest,
			State:             string(CredentialVersionActive),
			RevokedAt:         "",
			CreatedBy:         ownerID,
			CreatedAt:         now,
			PromotedAt:        now,
		},
	}); err != nil {
		t.Fatalf("seed legacy credential_version: %v", err)
	}
	if _, err := credsColl.InsertOne(ctx, mongoMachineLoginAccountDoc{
		ID:        "inventory_machine_login_account:" + assetID + ":" + username,
		Kind:      "inventory_machine_login_account",
		UpdatedAt: now,
		Account: mongoMachineLoginAccountRecord{
			AssetID:      assetID,
			Username:     username,
			CredentialID: credID,
			VersionID:    versionID,
		},
	}); err != nil {
		t.Fatalf("seed legacy inventory_machine_login_accounts: %v", err)
	}
}

func verifyLegacyMachineLoginPasswordForTest(s *testMongoStore, assetID, username, password string) (bool, error) {
	ctx := context.Background()
	credsColl := s.Collection("credentials")
	var acctDoc mongoMachineLoginAccountDoc
	err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_login_account"},
		{Key: "account.asset_id", Value: assetID},
		{Key: "account.username", Value: username},
	}).Decode(&acctDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var credDoc, verDoc mongoCredentialAggregateDoc
	if err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: acctDoc.Account.CredentialID},
		{Key: "credential.scope", Value: string(machineVaultScope)},
		{Key: "credential.type", Value: string(CredentialTypeOpaque)},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}).Decode(&credDoc); err != nil {
		return false, err
	}
	if err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: acctDoc.Account.VersionID},
		{Key: "version.credential_id", Value: credDoc.Credential.ID},
		{Key: "version.state", Value: string(CredentialVersionActive)},
	}).Decode(&verDoc); err != nil {
		return false, err
	}
	plain, err := s.decryptSecretWithAAD(
		verDoc.Version.PayloadCiphertext,
		machineLoginAAD(credDoc.Credential.ID, verDoc.Version.ID, verDoc.Version.PayloadDigest, assetID, username),
	)
	if err != nil {
		return false, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(plain), &payload); err != nil || payload.Data["username"] != username || payload.Data["password"] == "" {
		return false, ErrCredentialPayloadInvalid
	}
	return payload.Data["password"] == password, nil
}

func TestMachineLoginVaultVisibilityAndIsolation(t *testing.T) {
	f := newLoginImportFixture(t)
	m := machineInventoryInput{AssetID: "bound-host", Name: "Host", Kind: "physical", Cluster: "ops", Instance: "staging"}
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: m.Cluster, Instance: m.Instance}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "*", Instance: "*"}); err != nil {
		t.Fatal(err)
	}
	if before := f.save(t, "create", m, 0, 200); string(before.LoginAccounts) != "[]" {
		t.Fatal("admin should see an empty array for a new machine")
	}
	const password = "  synthetic-vault-pass  "
	seedLegacyMachineLoginForTest(t, f.store, "bound-host", "zeta", password, f.userID)
	seedLegacyMachineLoginForTest(t, f.store, "bound-host", "alpha", password, f.userID)
	ctx := context.Background()
	var acctDoc mongoMachineLoginAccountDoc
	if err := f.store.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_login_account"},
		{Key: "account.username", Value: "alpha"},
	}).Decode(&acctDoc); err != nil {
		t.Fatal(err)
	}
	var verDoc mongoCredentialAggregateDoc
	if err := f.store.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: acctDoc.Account.VersionID},
	}).Decode(&verDoc); err != nil {
		t.Fatal(err)
	}
	credID, versionID, digest, ciphertext := acctDoc.Account.CredentialID, acctDoc.Account.VersionID, verDoc.Version.PayloadDigest, verDoc.Version.PayloadCiphertext
	payload, err := f.store.decryptSecretWithAAD(ciphertext, machineLoginAAD(credID, versionID, digest, m.AssetID, "alpha"))
	if err != nil || validateCredentialPayload(CredentialTypeOpaque, []byte(payload)) != nil {
		t.Fatal("invalid encrypted opaque payload")
	}
	var login struct{ Data map[string]string }
	if json.Unmarshal([]byte(payload), &login) != nil || login.Data["password"] != password || login.Data["username"] != "alpha" || !strings.HasPrefix(ciphertext, "v2:") || strings.Contains(ciphertext, password) || digest == credentialPayloadDigest([]byte(payload)) || digest == credentialPayloadDigest([]byte(password)) {
		t.Fatal("password or digest storage invariant failed")
	}
	if plain, err := f.store.ResolveCredentialPayload(credID, versionID); !errors.Is(err, ErrCredentialVersionNotFound) || plain != nil {
		t.Fatal("generic payload resolution allowed")
	}
	for _, path := range []string{"", "/versions", "/grants", "/payload", "/revoke"} {
		method := http.MethodGet
		if path == "/grants" || path == "/payload" || path == "/revoke" {
			method = http.MethodPost
		}
		res := credentialHTTPRequest(t, f.server.Config.Handler, f.admin, method, "/v1/credentials/"+credID+path, nil)
		if res.Code != 404 {
			t.Fatalf("generic %s %s status = %d", method, path, res.Code)
		}
	}
	res := credentialHTTPRequest(t, f.server.Config.Handler, f.admin, http.MethodGet, "/v1/credentials", nil)
	if res.Code != 200 || strings.Contains(res.Body.String(), credID) {
		t.Fatal("generic credential list exposed machine login")
	}
	f.checkLoginImportCount(t, "credentials", bson.D{{Key: "kind", Value: "credential_grant"}}, 0)
	f.batch(t, "preview", "asset_id,kind,name\nbound-host,physical,Host\n", "duplicate")
	adminList := f.list(t, f.admin)
	if len(adminList) != 1 {
		t.Fatal("missing visible machine")
	}
	var accounts []map[string]string
	if err := json.Unmarshal(adminList[0].LoginAccounts, &accounts); err != nil || len(accounts) != 2 || len(accounts[0]) != 2 || len(accounts[1]) != 2 || accounts[0]["username"] != "alpha" || accounts[0]["credential_id"] != credID || accounts[1]["username"] != "zeta" || accounts[1]["credential_id"] == "" {
		t.Fatal("wrong admin login metadata")
	}
	if detail := f.save(t, "update", m, 1, 200); !bytes.Equal(detail.LoginAccounts, adminList[0].LoginAccounts) {
		t.Fatal("admin detail disagrees with list")
	}
	user := string(f.request(t, f.user, "GET", "", nil, 200))
	if !strings.Contains(user, m.AssetID) || strings.Contains(user, "login_accounts") || strings.Contains(user, credID) || strings.Contains(user, "alpha") {
		t.Fatal("target operator saw login metadata or lost target visibility")
	}
	for _, token := range []string{f.admin, f.user} {
		data := string(f.request(t, token, "GET", "", nil, 200))
		for _, secret := range []string{password, digest, ciphertext, versionID} {
			if strings.Contains(data, secret) {
				t.Fatal("vault secret in inventory response")
			}
		}
	}
}

func TestMachineLoginVaultKeyAndCiphertextFailuresOnReadonlyResolve(t *testing.T) {
	f := newLoginImportFixture(t)
	const key = "synthetic vault test key"
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", key)
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: "staging"}); err != nil {
		t.Fatal(err)
	}
	f.save(t, "create", machineInventoryInput{AssetID: "known", Name: "Known", Kind: "physical", Address: "192.0.2.20", Cluster: "ops", Instance: "staging"}, 0, 200)
	adminAuth, err := f.store.VerifyUserToken(f.admin)
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyMachineLoginForTest(t, f.store, "known", "ops", "synthetic-pass", adminAuth.UserID)

	resolved, err := f.store.resolveMachineLogin(adminAuth, "known", "ops")
	if err != nil || resolved.Password != "synthetic-pass" {
		t.Fatalf("resolveMachineLogin = (%+v, %v)", resolved, err)
	}

	for _, badKey := range []string{"", "different synthetic key"} {
		t.Setenv("DOOPS_GATEWAY_SECRET_KEY", badKey)
		if _, err := f.store.resolveMachineLogin(adminAuth, "known", "ops"); !errors.Is(err, ErrSecretKeyUnavailable) {
			t.Fatalf("bad key %q: expected ErrSecretKeyUnavailable, got %v", badKey, err)
		}
	}

	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", key)
	if _, err := f.store.Collection("credentials").UpdateMany(
		context.Background(),
		bson.D{{Key: "kind", Value: "credential_version"}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "version.payload_digest", Value: "tampered"}}}},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.resolveMachineLogin(adminAuth, "known", "ops"); err == nil {
		t.Fatal("tampered ciphertext digest unexpectedly resolved")
	}
}
