package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// seedLegacyMachineLoginForTest inserts a historical Tier C machine_login row
// directly in test fixtures to verify read-only fallback, tenant isolation,
// and master-key rotation after runtime CSV login writes were retired.
func seedLegacyMachineLoginForTest(t *testing.T, s *GatewayStore, tx *sql.Tx, assetID, username, password, ownerID string) {
	t.Helper()
	mac, err := s.machineLoginMAC("vault-key", "v1")
	if err != nil {
		t.Fatalf("machineLoginMAC: %v", err)
	}
	var existingMAC string
	if qErr := tx.QueryRow("SELECT key_mac FROM inventory_machine_login_key WHERE singleton=1").Scan(&existingMAC); errors.Is(qErr, sql.ErrNoRows) {
		if _, err := tx.Exec("INSERT INTO inventory_machine_login_key(singleton,key_mac) VALUES(1,?)", mac); err != nil {
			t.Fatalf("seed inventory_machine_login_key: %v", err)
		}
	} else if qErr != nil {
		t.Fatalf("query inventory_machine_login_key: %v", qErr)
	}
	credID, versionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
	payload, err := json.Marshal(map[string]map[string]string{"data": {"username": username, "password": password}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := s.machineLoginMAC("payload/"+credID, string(payload))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := s.encryptSecretWithAAD(string(payload), machineLoginAAD(credID, versionID, digest, assetID, username))
	if err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := tx.Exec("INSERT INTO credentials(id,name,scope,owner_id,type,state,revoked_at,created_by,created_at,updated_at) VALUES(?,?,?,?,'opaque','active','',?,?,?)",
		credID, credID, machineVaultScope, ownerID, ownerID, now, now); err != nil {
		t.Fatalf("seed legacy credential: %v", err)
	}
	if _, err := tx.Exec("INSERT INTO credential_versions(id,credential_id,payload_ciphertext,payload_digest,state,revoked_at,created_by,created_at,promoted_at) VALUES(?,?,?,?,'active','',?,?,?)",
		versionID, credID, ciphertext, digest, ownerID, now, now); err != nil {
		t.Fatalf("seed legacy credential_version: %v", err)
	}
	if _, err := tx.Exec("INSERT INTO inventory_machine_login_accounts(asset_id,username,credential_id,version_id) VALUES(?,?,?,?)",
		assetID, username, credID, versionID); err != nil {
		t.Fatalf("seed legacy inventory_machine_login_accounts: %v", err)
	}
}

func verifyLegacyMachineLoginPasswordForTest(s *GatewayStore, tx *sql.Tx, assetID, username, password string) (bool, error) {
	var credID, versionID, ciphertext, digest string
	err := tx.QueryRow(`SELECT c.id,v.id,v.payload_ciphertext,v.payload_digest
 FROM inventory_machine_login_accounts a
 LEFT JOIN credentials c ON c.id=a.credential_id AND c.scope=? AND c.type='opaque' AND c.state='active'
 LEFT JOIN credential_versions v ON v.id=a.version_id AND v.credential_id=c.id AND v.state='active'
 WHERE a.asset_id=? AND a.username=?`, machineVaultScope, assetID, username).Scan(&credID, &versionID, &ciphertext, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	plain, err := s.decryptSecretWithAAD(ciphertext, machineLoginAAD(credID, versionID, digest, assetID, username))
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
	tx, err := f.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyMachineLoginForTest(t, f.store, tx, "bound-host", "zeta", password, f.userID)
	seedLegacyMachineLoginForTest(t, f.store, tx, "bound-host", "alpha", password, f.userID)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var credID, versionID, digest, ciphertext string
	if err := f.store.db.QueryRow(`SELECT a.credential_id,a.version_id,v.payload_digest,v.payload_ciphertext
 FROM inventory_machine_login_accounts a JOIN credential_versions v ON v.id=a.version_id WHERE a.username='alpha'`).Scan(&credID, &versionID, &digest, &ciphertext); err != nil {
		t.Fatal(err)
	}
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
	f.checkLoginImportCount(t, `SELECT COUNT(*) FROM credential_grants`, 0)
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
	var adminUserID, adminTokenID string
	if err := f.store.db.QueryRow(`SELECT u.id, t.id FROM users u JOIN tokens t ON t.user_id=u.id WHERE u.is_admin=1 LIMIT 1`).Scan(&adminUserID, &adminTokenID); err != nil {
		t.Fatal(err)
	}
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: adminUserID, TokenID: adminTokenID}
	tx, err := f.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyMachineLoginForTest(t, f.store, tx, "known", "ops", "synthetic-pass", adminUserID)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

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
	f.exec(t, `UPDATE credential_versions SET payload_digest='tampered'`)
	if _, err := f.store.resolveMachineLogin(adminAuth, "known", "ops"); err == nil {
		t.Fatal("tampered ciphertext digest unexpectedly resolved")
	}
}
