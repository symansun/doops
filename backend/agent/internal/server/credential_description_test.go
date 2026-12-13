package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestCredentialHTTPDescriptionCreatePatchBoundaryAndAudit(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("d", 32))
	store := openCredentialTestStore(t)
	owner, ownerToken := createCredentialHTTPUser(t, store, "desc-owner", false)
	other, otherToken := createCredentialHTTPUser(t, store, "desc-other", false)
	admin, adminToken := createCredentialHTTPUser(t, store, "desc-admin", true)
	if err := store.GrantUser(owner.ID, ScopeGrant{Cluster: "prod", Instance: "node-a"}); err != nil {
		t.Fatalf("grant owner target: %v", err)
	}
	if err := store.GrantUser(other.ID, ScopeGrant{Cluster: "prod", Instance: "node-a"}); err != nil {
		t.Fatalf("grant other target: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	// Given valid description on create, When creating a personal credential, Then description persists in create, get, managed list, and target list.
	created := credentialHTTPRequest(t, mux, ownerToken, http.MethodPost, "/v1/credentials", map[string]any{
		"name":        "app-db-secret",
		"description": "  教务系统主库只读凭据  ",
		"scope":       "personal",
		"type":        "opaque",
	})
	if created.Code != http.StatusOK {
		t.Fatalf("create with description: HTTP %d: %s", created.Code, created.Body.String())
	}
	var cred CredentialResource
	if err := json.Unmarshal(created.Body.Bytes(), &cred); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if cred.Description != "教务系统主库只读凭据" {
		t.Fatalf("created description = %q, want trimmed value", cred.Description)
	}

	// Put synthetic canary payload and bind+activate so target view exposes the credential.
	const canary = "canary-secret-desc-never-exposed"
	if _, err := store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: cred.ID,
		Payload:      json.RawMessage(`{"data":{"PASSWORD":"` + canary + `"}}`),
		CreatedBy:    owner.ID,
		Activate:     true,
	}); err != nil {
		t.Fatalf("put active version: %v", err)
	}
	if _, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: cred.ID,
		Scope: CredentialGrantScope{
			Cluster:   "prod",
			Instance:  "node-a",
			Namespace: "ops",
			Use:       CredentialUseOpaqueSecret,
		},
		CreatedBy: owner.ID,
	}); err != nil {
		t.Fatalf("create grant: %v", err)
	}

	// Non-owner with target access can read target list and sees description, never payload.
	targetList := credentialHTTPRequest(t, mux, otherToken, http.MethodGet, "/v1/credentials?view=target&cluster=prod&instance=node-a", nil)
	if targetList.Code != http.StatusOK {
		t.Fatalf("target list: HTTP %d: %s", targetList.Code, targetList.Body.String())
	}
	if strings.Contains(targetList.Body.String(), canary) {
		t.Fatalf("target list leaked canary payload: %s", targetList.Body.String())
	}
	var targetPayload struct {
		Credentials []credentialTargetListEntry `json:"credentials"`
	}
	if err := json.Unmarshal(targetList.Body.Bytes(), &targetPayload); err != nil {
		t.Fatalf("decode target list: %v", err)
	}
	if len(targetPayload.Credentials) != 1 || targetPayload.Credentials[0].Description != "教务系统主库只读凭据" {
		t.Fatalf("unexpected target list entries: %#v", targetPayload.Credentials)
	}

	// Non-owner cannot PATCH description (403 Forbidden).
	deniedPatch := credentialHTTPRequest(t, mux, otherToken, http.MethodPatch, "/v1/credentials/"+cred.ID, map[string]any{
		"description": "越权修改",
	})
	if deniedPatch.Code != http.StatusForbidden {
		t.Fatalf("non-owner PATCH = HTTP %d, want 403: %s", deniedPatch.Code, deniedPatch.Body.String())
	}

	// Owner can PATCH description and durable audit records ActionCredentialMetadata.
	patched := credentialHTTPRequest(t, mux, ownerToken, http.MethodPatch, "/v1/credentials/"+cred.ID, map[string]any{
		"description": "教务系统主库与从库巡检账号",
	})
	if patched.Code != http.StatusOK {
		t.Fatalf("owner PATCH = HTTP %d: %s", patched.Code, patched.Body.String())
	}
	if strings.Contains(patched.Body.String(), canary) {
		t.Fatalf("PATCH response leaked canary payload: %s", patched.Body.String())
	}
	var patchedBody CredentialResource
	if err := json.Unmarshal(patched.Body.Bytes(), &patchedBody); err != nil {
		t.Fatalf("decode PATCH response: %v", err)
	}
	if patchedBody.Description != "教务系统主库与从库巡检账号" {
		t.Fatalf("patched description = %q", patchedBody.Description)
	}

	// Platform admin can also PATCH and clear description to empty string.
	cleared := credentialHTTPRequest(t, mux, adminToken, http.MethodPatch, "/v1/credentials/"+cred.ID, map[string]any{
		"description": "   ",
	})
	if cleared.Code != http.StatusOK {
		t.Fatalf("admin clear PATCH = HTTP %d: %s", cleared.Code, cleared.Body.String())
	}
	reloaded, err := store.CredentialByID(cred.ID)
	if err != nil {
		t.Fatalf("reload credential: %v", err)
	}
	if reloaded.Description != "" {
		t.Fatalf("reloaded description = %q, want empty", reloaded.Description)
	}

	// Invalid descriptions (>256 runes or control chars) are rejected with 400 credential_description_invalid.
	for name, bad := range map[string]string{
		"too_long":     strings.Repeat("备", 257),
		"newline":      "第一行\n第二行",
		"control_char": "bad\x00note",
	} {
		resp := credentialHTTPRequest(t, mux, ownerToken, http.MethodPatch, "/v1/credentials/"+cred.ID, map[string]any{
			"description": bad,
		})
		if resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), "credential_description_invalid") {
			t.Fatalf("%s PATCH = HTTP %d %q, want 400 credential_description_invalid", name, resp.Code, resp.Body.String())
		}
		createResp := credentialHTTPRequest(t, mux, ownerToken, http.MethodPost, "/v1/credentials", map[string]any{
			"name":        "bad-" + name,
			"description": bad,
			"scope":       "personal",
			"type":        "opaque",
		})
		if createResp.Code != http.StatusBadRequest || !strings.Contains(createResp.Body.String(), "credential_description_invalid") {
			t.Fatalf("%s POST = HTTP %d %q, want 400 credential_description_invalid", name, createResp.Code, createResp.Body.String())
		}
	}

	// Platform credential PATCH is denied to non-admin, allowed to admin.
	platCreate := credentialHTTPRequest(t, mux, adminToken, http.MethodPost, "/v1/credentials", map[string]any{
		"name":        "platform-cnb-token",
		"description": "平台代码仓库同步令牌",
		"scope":       "platform",
		"type":        "opaque",
	})
	if platCreate.Code != http.StatusOK {
		t.Fatalf("create platform cred: HTTP %d: %s", platCreate.Code, platCreate.Body.String())
	}
	var platCred CredentialResource
	if err := json.Unmarshal(platCreate.Body.Bytes(), &platCred); err != nil {
		t.Fatalf("decode platform cred: %v", err)
	}
	if resp := credentialHTTPRequest(t, mux, ownerToken, http.MethodPatch, "/v1/credentials/"+platCred.ID, map[string]any{
		"description": "越权修改平台凭据",
	}); resp.Code != http.StatusForbidden {
		t.Fatalf("non-admin platform PATCH = HTTP %d, want 403", resp.Code)
	}

	// Revoked credential rejects PATCH with 400 credential_revoked.
	if _, err := store.BeginCredentialRevocation(platCred.ID, admin.ID); err != nil {
		t.Fatalf("begin revocation: %v", err)
	}
	if err := store.FinalizeCredentialRevocation(platCred.ID); err != nil {
		t.Fatalf("finalize revocation: %v", err)
	}
	revokedPatch := credentialHTTPRequest(t, mux, adminToken, http.MethodPatch, "/v1/credentials/"+platCred.ID, map[string]any{
		"description": "吊销后修改",
	})
	if revokedPatch.Code != http.StatusBadRequest || !strings.Contains(revokedPatch.Body.String(), "credential_revoked") {
		t.Fatalf("revoked PATCH = HTTP %d %q, want 400 credential_revoked", revokedPatch.Code, revokedPatch.Body.String())
	}

	// Durable audit exists for metadata updates and never contains canary.
	audits, err := store.ListAuditFiltered(AuditFilter{Action: ActionCredentialMetadata, Limit: 20})
	if err != nil {
		t.Fatalf("list metadata audits: %v", err)
	}
	if len(audits) < 2 {
		t.Fatalf("expected at least 2 credential:metadata audit events, got %d", len(audits))
	}
	rawAudits, _ := json.Marshal(audits)
	if strings.Contains(string(rawAudits), canary) {
		t.Fatalf("audit log leaked canary payload: %s", rawAudits)
	}
}

func TestCredentialHTTPDescriptionPatchFailsClosedWhenAuditUnavailable(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("e", 32))
	store := openCredentialTestStore(t)
	owner, ownerToken := createCredentialHTTPUser(t, store, "audit-owner", false)
	cred, err := store.CreateCredential(CredentialCreateRequest{
		Name:        "audit-guarded",
		Description: "原始备注",
		Scope:       CredentialScopePersonal,
		Type:        CredentialTypeOpaque,
		OwnerID:     owner.ID,
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("create cred: %v", err)
	}
	// Make audit_events unwritable via trigger to prove fail-closed behavior.
	if _, err := store.db.Exec(`CREATE TRIGGER block_audit_insert BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit_down'); END;`); err != nil {
		t.Fatalf("create audit block trigger: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	resp := credentialHTTPRequest(t, mux, ownerToken, http.MethodPatch, "/v1/credentials/"+cred.ID, map[string]any{
		"description": "不应写入的新备注",
	})
	if resp.Code != http.StatusInternalServerError || !strings.Contains(resp.Body.String(), "credential_audit_unavailable") {
		t.Fatalf("PATCH with audit unavailable = HTTP %d %q, want 500 credential_audit_unavailable", resp.Code, resp.Body.String())
	}
	reloaded, err := store.CredentialByID(cred.ID)
	if err != nil {
		t.Fatalf("reload cred: %v", err)
	}
	if reloaded.Description != "原始备注" {
		t.Fatalf("description mutated despite audit failure: got %q", reloaded.Description)
	}
}

func TestCredentialDescriptionMongoCodecAndFailClosed(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	src := CredentialResource{
		ID:          "cred_mongo_desc_1",
		Name:        "cnb-org-token",
		Description: "组织仓库同步只读令牌",
		Scope:       CredentialScopePlatform,
		Type:        CredentialTypeOpaque,
		State:       CredentialStateActive,
		CreatedBy:   "usr_admin",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	raw, err := bson.Marshal(buildMongoCredentialDoc(src))
	if err != nil {
		t.Fatalf("marshal mongo credential doc: %v", err)
	}
	var decoded mongoCredentialAggregateDoc
	if err := bson.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal mongo credential doc: %v", err)
	}
	got := credentialResourceFromMongo(decoded.Credential)
	if got.Description != src.Description {
		t.Fatalf("mongo description round-trip = %q, want %q", got.Description, src.Description)
	}

	var nilMongo *MongoGatewayStore
	if _, err := updateCredentialDescriptionMongo(nilMongo, src.ID, "note", "usr_admin", 0); err == nil {
		t.Fatal("nil MongoGatewayStore updateCredentialDescriptionMongo must fail closed")
	}
}
