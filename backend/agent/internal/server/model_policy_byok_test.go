package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestModelPolicySharedToggleAndBYOKIsolation(t *testing.T) {
	f, settingsPath := modelLifecycleSetup(t, nil)

	// Create two non-admin users granted access to dev/local.
	userA, err := f.store.CreateUser("user-a")
	if err != nil {
		t.Fatalf("create user-a: %v", err)
	}
	userB, err := f.store.CreateUser("user-b")
	if err != nil {
		t.Fatalf("create user-b: %v", err)
	}
	for _, uid := range []string{userA.ID, userB.ID} {
		f.http(t, f.admin, http.MethodPost, "/v1/admin/grants",
			`{"user_id":"`+uid+`","cluster":"dev","instance":"local"}`, http.StatusOK)
	}
	tokA, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: userA.ID, Name: "tok-a"})
	if err != nil {
		t.Fatalf("token-a: %v", err)
	}
	tokB, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: userB.ID, Name: "tok-b"})
	if err != nil {
		t.Fatalf("token-b: %v", err)
	}

	const sharedCanary = "sk-synth-shared-canary-1111"
	const userACanary = "sk-synth-user-a-canary-2222"
	const userBCanary = "sk-synth-user-b-canary-3333"

	decodeJSON := func(raw []byte, dst any) {
		t.Helper()
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatalf("unmarshal %s: %v", string(raw), err)
		}
	}

	// 1. Admin creates and promotes a platform modelProvider bound to dev/local.
	var platRes CredentialResource
	decodeJSON(f.http(t, f.admin, http.MethodPost, "/v1/credentials",
		`{"name":"platform-shared-model","scope":"platform","type":"modelProvider"}`, http.StatusOK), &platRes)
	var platVer CredentialVersion
	decodeJSON(f.http(t, f.admin, http.MethodPut, "/v1/credentials/"+platRes.ID+"/payload",
		`{"model":"openai/shared-gpt","provider":{"openai":{"options":{"apiKey":"`+sharedCanary+`","baseURL":"https://models.example.test/v1"}}}}`,
		http.StatusOK), &platVer)
	var platGrant CredentialGrant
	decodeJSON(f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/grants",
		`{"scope":{"cluster":"dev","instance":"local","namespace":"default"}}`, http.StatusOK), &platGrant)
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/verify",
		modelVerifyBody(platVer.ID, "dev", "local"), http.StatusOK)
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/promote",
		`{"version_id":"`+platVer.ID+`"}`, http.StatusOK)

	// 2. Non-admin is forbidden from setting platform shared model or target model policy.
	f.http(t, tokA, http.MethodPut, "/v1/admin/model-policy",
		`{"shared_credential_id":"`+platRes.ID+`"}`, http.StatusForbidden)
	f.http(t, tokA, http.MethodPut, "/v1/admin/targets/model-policy",
		`{"cluster":"dev","instance":"local","use_platform_model":false}`, http.StatusForbidden)

	// 3. Admin designates platRes as the platform shared model.
	policyBody := f.http(t, f.admin, http.MethodPut, "/v1/admin/model-policy",
		`{"shared_credential_id":"`+platRes.ID+`"}`, http.StatusOK)
	if strings.Contains(string(policyBody), sharedCanary) {
		t.Fatalf("model-policy response leaked canary key")
	}
	var policy PlatformModelPolicy
	decodeJSON(policyBody, &policy)
	if !policy.SharedModelConfigured || policy.SharedCredentialID != platRes.ID {
		t.Fatalf("expected shared model configured to %s, got %+v", platRes.ID, policy)
	}

	// 4. Another target (dev/other) with default use_platform_model=true automatically resolves platform_shared.
	resolvedOther, err := f.store.ResolveEffectiveModelProvider(userA.ID, "dev", "other")
	if err != nil || resolvedOther == nil || resolvedOther.Source != modelSourcePlatform || resolvedOther.Resource.ID != platRes.ID {
		t.Fatalf("expected dev/other to inherit platform_shared, got %+v err=%v", resolvedOther, err)
	}

	// 5. Admin disables use_platform_model on dev/other -> no longer inherits platform shared token.
	f.http(t, f.admin, http.MethodPut, "/v1/admin/targets/model-policy",
		`{"cluster":"dev","instance":"other","use_platform_model":false}`, http.StatusOK)
	resolvedOtherDisabled, err := f.store.ResolveEffectiveModelProvider(userA.ID, "dev", "other")
	if err != nil || resolvedOtherDisabled != nil {
		t.Fatalf("expected dev/other to have no model when use_platform_model=false, got %+v err=%v", resolvedOtherDisabled, err)
	}

	// 6. Both User A and User B bind their OWN personal modelProvider to dev/local
	// alongside the existing platform modelProvider without conflict!
	bindPersonal := func(tok CreatedToken, name, model, canary string) CredentialResource {
		t.Helper()
		var res CredentialResource
		decodeJSON(f.http(t, tok, http.MethodPost, "/v1/credentials",
			`{"name":"`+name+`","scope":"personal","type":"modelProvider"}`, http.StatusOK), &res)
		var ver CredentialVersion
		decodeJSON(f.http(t, tok, http.MethodPut, "/v1/credentials/"+res.ID+"/payload",
			`{"model":"`+model+`","provider":{"openai":{"options":{"apiKey":"`+canary+`","baseURL":"https://byok.example.test/v1"}}}}`,
			http.StatusOK), &ver)
		var grant CredentialGrant
		decodeJSON(f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/grants",
			`{"scope":{"cluster":"dev","instance":"local","namespace":"default"}}`, http.StatusOK), &grant)
		f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/verify",
			modelVerifyBody(ver.ID, "dev", "local"), http.StatusOK)
		f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/promote",
			`{"version_id":"`+ver.ID+`"}`, http.StatusOK)
		return res
	}
	resA := bindPersonal(tokA, "user-a-byok", "openai/user-a-model", userACanary)
	resB := bindPersonal(tokB, "user-b-byok", "openai/user-b-model", userBCanary)

	// 7. Verify resolution priority: User A -> resA, User B -> resB, Admin -> target_platform.
	gotA, err := f.store.ResolveEffectiveModelProvider(userA.ID, "dev", "local")
	if err != nil || gotA == nil || gotA.Source != modelSourcePersonal || gotA.Resource.ID != resA.ID {
		t.Fatalf("user-a resolution = %+v err=%v", gotA, err)
	}
	gotB, err := f.store.ResolveEffectiveModelProvider(userB.ID, "dev", "local")
	if err != nil || gotB == nil || gotB.Source != modelSourcePersonal || gotB.Resource.ID != resB.ID {
		t.Fatalf("user-b resolution = %+v err=%v", gotB, err)
	}
	gotAdmin, err := f.store.ResolveEffectiveModelProvider("", "dev", "local")
	if err != nil || gotAdmin == nil || gotAdmin.Source != modelSourceTarget || gotAdmin.Resource.ID != platRes.ID {
		t.Fatalf("admin resolution = %+v err=%v", gotAdmin, err)
	}

	// 8. Verify settings.json contains isolated providers for platform, userA, and userB simultaneously.
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var parsedSettings struct {
		Model    string                    `json:"model"`
		Provider map[string]map[string]any `json:"provider"`
	}
	decodeJSON(rawSettings, &parsedSettings)
	prefixA := personalModelProviderPrefix(userA.ID)
	prefixB := personalModelProviderPrefix(userB.ID)
	if parsedSettings.Model != "openai/shared-gpt" {
		t.Fatalf("top-level target model was overwritten by BYOK: %q", parsedSettings.Model)
	}
	if parsedSettings.Provider["openai"] == nil || parsedSettings.Provider[prefixA+"openai"] == nil || parsedSettings.Provider[prefixB+"openai"] == nil {
		t.Fatalf("expected isolated provider slots in settings.json, got keys: %+v", parsedSettings.Provider)
	}

	// 9. Verify inspectDoagentModelChannelsForModel isolates user A's personal model cleanly.
	metaA := inspectDoagentModelChannelsForModel(prefixA + "openai/user-a-model")
	if metaA.status != "configured" || metaA.model != "openai/user-a-model" || metaA.provider != "openai" {
		t.Fatalf("personal metadata inspection failed: %+v", metaA)
	}

	// 10. Revoking User A's BYOK removes ONLY User A's slot; platform & User B remain intact.
	f.http(t, tokA, http.MethodPost, "/v1/credentials/"+resA.ID+"/revoke", `{}`, http.StatusOK)
	rawAfterRevokeA, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json after user-a revoke: %v", err)
	}
	if strings.Contains(string(rawAfterRevokeA), userACanary) {
		t.Fatalf("user-a canary survived revocation in settings.json")
	}
	if !strings.Contains(string(rawAfterRevokeA), sharedCanary) || !strings.Contains(string(rawAfterRevokeA), userBCanary) {
		t.Fatalf("revoking user-a damaged platform or user-b provider slots")
	}

	// 11. Verify /v1/targets exposes use_platform_model and reflects toggle cleanly.
	var targetList struct {
		Targets []struct {
			Cluster          string `json:"cluster"`
			Instance         string `json:"instance"`
			UsePlatformModel *bool  `json:"use_platform_model"`
		} `json:"targets"`
	}
	decodeJSON(f.http(t, f.admin, http.MethodGet, "/v1/targets", "", http.StatusOK), &targetList)
	if len(targetList.Targets) != 1 || targetList.Targets[0].UsePlatformModel == nil || !*targetList.Targets[0].UsePlatformModel {
		t.Fatalf("expected dev/local use_platform_model=true in /v1/targets, got %+v", targetList.Targets)
	}

	// 12. Revoking the platform shared model clears platform_model_policy automatically.
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/revoke", `{}`, http.StatusOK)
	afterPolicy, err := f.store.PlatformModelPolicy()
	if err != nil || afterPolicy.SharedModelConfigured || afterPolicy.SharedCredentialID != "" {
		t.Fatalf("expected platform_model_policy cleared after shared credential revoke, got %+v err=%v", afterPolicy, err)
	}
	// User B's BYOK slot STILL survives even when platform target model is revoked!
	rawAfterPlatRevoke, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json after platform revoke: %v", err)
	}
	if strings.Contains(string(rawAfterPlatRevoke), sharedCanary) {
		t.Fatalf("platform canary survived revocation")
	}
	if !strings.Contains(string(rawAfterPlatRevoke), userBCanary) {
		t.Fatalf("revoking platform model damaged user-b BYOK slot")
	}
	// Default target channel inspection now reports awaiting_model_provider (User C cannot ride on User B's BYOK!).
	targetStatus := inspectDoagentModelChannels()
	if targetStatus.status != "awaiting_model_provider" {
		t.Fatalf("expected target status awaiting_model_provider when only BYOK exists, got %+v", targetStatus)
	}

	// 13. Non-admin GET /v1/model-policy exposes only non-secret summary.
	nonAdminPolicy := f.http(t, tokB, http.MethodGet, "/v1/model-policy", "", http.StatusOK)
	if strings.Contains(string(nonAdminPolicy), "shared_credential_id") || strings.Contains(string(nonAdminPolicy), "shared_credential_name") || strings.Contains(string(nonAdminPolicy), userBCanary) {
		t.Fatalf("non-admin /v1/model-policy leaked admin id/name or secret: %s", string(nonAdminPolicy))
	}
}
